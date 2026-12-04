package controller

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	zv1 "github.com/Apo-Z/zitadel-operator/api/v1alpha1"
	"github.com/Apo-Z/zitadel-operator/internal/zitadel"
)

// userRequeue is how often users that do not exist yet are looked up.
const userRequeue = time.Minute

// ZitadelUserGrantReconciler reconciles ZitadelUserGrant objects.
type ZitadelUserGrantReconciler struct {
	client.Client
	Clients ClientFactory
}

// +kubebuilder:rbac:groups=zitadel.zitadel-operator.io,resources=zitadelusergrants,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=zitadel.zitadel-operator.io,resources=zitadelusergrants/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=zitadel.zitadel-operator.io,resources=zitadelusergrants/finalizers,verbs=update

// Reconcile implements reconcile.Reconciler.
func (r *ZitadelUserGrantReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var grant zv1.ZitadelUserGrant
	if err := r.Get(ctx, req.NamespacedName, &grant); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	if !grant.DeletionTimestamp.IsZero() {
		if !controllerutil.ContainsFinalizer(&grant, zv1.Finalizer) {
			return ctrl.Result{}, nil
		}
		if err := r.release(ctx, &grant); err != nil {
			return handleWriteError(err)
		}
		controllerutil.RemoveFinalizer(&grant, zv1.Finalizer)
		if err := r.Update(ctx, &grant); err != nil {
			return handleWriteError(err)
		}
		return ctrl.Result{}, nil
	}
	if controllerutil.AddFinalizer(&grant, zv1.Finalizer) {
		if err := r.Update(ctx, &grant); err != nil {
			return handleWriteError(err)
		}
	}

	err := r.reconcile(ctx, &grant)
	if err == nil {
		grant.Status.ObservedGeneration = grant.Generation
	}
	result, err := resultFor(&grant.Status.Conditions, grant.Generation, err,
		fmt.Sprintf("Roles granted to %d user(s)", len(grant.Status.Grants)))
	if uerr := r.Status().Update(ctx, &grant); uerr != nil {
		return handleWriteError(uerr)
	}
	return result, err
}

// userKey identifies a listed user in the status.
func userKey(u zv1.GrantedUser) string {
	if u.Email != "" {
		return "email:" + strings.ToLower(u.Email)
	}
	return "username:" + u.Username
}

func (r *ZitadelUserGrantReconciler) reconcile(ctx context.Context, grant *zv1.ZitadelUserGrant) error {
	if err := r.checkSingle(ctx, grant); err != nil {
		return err
	}
	t, err := projectTarget(ctx, r.Client, grant.Namespace, grant.Spec.ProjectRef.Name)
	if err != nil {
		return err
	}
	api, err := r.Clients.ForConnection(ctx, t.conn)
	if err != nil {
		return newError(ReasonConnectionError, err)
	}

	st := &grant.Status
	if st.ProjectID != "" && (st.ProjectID != t.projectID || st.ConnectionName != t.conn.Name) {
		// Another project: nothing is left behind on the previous one.
		if err := r.release(ctx, grant); err != nil {
			return zitadelError("leaving the previous project", err)
		}
	}
	st.ProjectID, st.OrganizationID, st.ConnectionName = t.projectID, t.orgID, t.conn.Name

	users, missing, err := resolveUsers(ctx, api, t.orgID, grant.Spec.Users)
	if err != nil {
		return err
	}
	// Roles are taken back first: an error on another user must not delay it.
	if err := revokeUnlisted(ctx, api, grant, users, missing); err != nil {
		return err
	}
	if err := grantRoles(ctx, api, grant, users); err != nil {
		return err
	}
	if len(missing) > 0 {
		return &reconcileError{reason: ReasonUserNotFound, requeueAfter: userRequeue,
			err: fmt.Errorf("users not found in the organization, or without a verified email: %s", strings.Join(missing, ", "))}
	}
	return nil
}

// checkSingle refuses a second ZitadelUserGrant on a project: each would undo the other.
func (r *ZitadelUserGrantReconciler) checkSingle(ctx context.Context, grant *zv1.ZitadelUserGrant) error {
	var all zv1.ZitadelUserGrantList
	if err := r.List(ctx, &all, client.InNamespace(grant.Namespace)); err != nil {
		return err
	}
	for i := range all.Items {
		o := &all.Items[i]
		if o.Name == grant.Name || o.Spec.ProjectRef.Name != grant.Spec.ProjectRef.Name || !o.DeletionTimestamp.IsZero() {
			continue
		}
		if o.CreationTimestamp.Before(&grant.CreationTimestamp) ||
			(o.CreationTimestamp.Equal(&grant.CreationTimestamp) && o.Name < grant.Name) {
			return newError(ReasonInvalidSpec, fmt.Errorf("project %q is already handled by ZitadelUserGrant %q: list the users there",
				grant.Spec.ProjectRef.Name, o.Name))
		}
	}
	return nil
}

// resolvedUser is a listed user found in Zitadel.
type resolvedUser struct {
	key   string
	id    string
	roles []string
}

// resolveUsers finds the listed users; missing are the keys of those not found.
func resolveUsers(ctx context.Context, api zitadel.API, orgID string, listed []zv1.GrantedUser) (users []resolvedUser, missing []string, err error) {
	seen := map[string]string{}
	for _, u := range listed {
		key := userKey(u)
		var found []zitadel.User
		if u.Email != "" {
			if found, err = api.FindUsersByEmail(ctx, orgID, u.Email); err == nil {
				found = slices.DeleteFunc(found, func(f zitadel.User) bool { return !f.EmailVerified })
			}
		} else {
			found, err = api.FindUsersByUsername(ctx, orgID, u.Username)
		}
		switch {
		case err != nil:
			return nil, nil, zitadelError("searching "+key, err)
		case len(found) == 0:
			missing = append(missing, key)
			continue
		case len(found) > 1:
			return nil, nil, newError(ReasonInvalidSpec, fmt.Errorf("%s matches %d users: use the username", key, len(found)))
		}
		id := found[0].ID
		if other, ok := seen[id]; ok {
			return nil, nil, newError(ReasonInvalidSpec, fmt.Errorf("%s and %s are the same user", other, key))
		}
		seen[id] = key
		roles := slices.Clone(u.Roles)
		slices.Sort(roles)
		users = append(users, resolvedUser{key: key, id: id, roles: slices.Compact(roles)})
	}
	return users, missing, nil
}

// revokeUnlisted removes the managed grants of users no longer listed. The grant of a
// listed user that is not found any more (e.g. email being changed) is kept.
func revokeUnlisted(ctx context.Context, api zitadel.API, grant *zv1.ZitadelUserGrant, users []resolvedUser, missing []string) error {
	st := &grant.Status
	for _, m := range slices.Clone(st.Grants) {
		if slices.Contains(missing, m.User) || slices.ContainsFunc(users, func(u resolvedUser) bool { return u.id == m.UserID }) {
			continue
		}
		if err := api.RemoveUserGrant(ctx, st.OrganizationID, m.UserID, m.GrantID); err != nil && !zitadel.IsNotFound(err) {
			return zitadelError("removing the roles of "+m.User, err)
		}
		log.FromContext(ctx).Info("removed user grant", "user", m.User, "projectID", st.ProjectID)
		st.Grants = slices.DeleteFunc(st.Grants, func(g zv1.ManagedUserGrant) bool { return g.UserID == m.UserID })
	}
	return nil
}

func grantRoles(ctx context.Context, api zitadel.API, grant *zv1.ZitadelUserGrant, users []resolvedUser) error {
	if len(users) == 0 {
		return nil
	}
	st := &grant.Status
	existing, err := api.ListUserGrants(ctx, st.OrganizationID, st.ProjectID)
	if err != nil {
		return zitadelError("listing user grants", err)
	}
	for _, u := range users {
		i := slices.IndexFunc(existing, func(g zitadel.UserGrant) bool { return g.UserID == u.id })
		var id string
		if i < 0 {
			id, err = api.AddUserGrant(ctx, st.OrganizationID, st.ProjectID, u.id, u.roles)
			if zitadel.IsAlreadyExists(err) {
				// The list is eventually consistent.
				return waitError(ReasonZitadelError, "the grant of %s exists but is not listed yet", u.key)
			}
			if err != nil {
				return zitadelError("granting roles to "+u.key, err)
			}
			log.FromContext(ctx).Info("granted roles", "user", u.key, "roles", u.roles, "projectID", st.ProjectID)
		} else {
			id = existing[i].ID
		}
		// Recorded at once: the grant is managed even if the rest fails.
		st.Grants = slices.DeleteFunc(st.Grants, func(g zv1.ManagedUserGrant) bool { return g.UserID == u.id })
		st.Grants = append(st.Grants, zv1.ManagedUserGrant{User: u.key, UserID: u.id, GrantID: id})
		if i < 0 {
			continue
		}

		current := slices.Clone(existing[i].RoleKeys)
		slices.Sort(current)
		if !slices.Equal(current, u.roles) {
			if err := api.UpdateUserGrant(ctx, st.OrganizationID, u.id, id, u.roles); err != nil {
				return zitadelError("updating the roles of "+u.key, err)
			}
			log.FromContext(ctx).Info("updated roles", "user", u.key, "from", current, "to", u.roles, "projectID", st.ProjectID)
		}
		if existing[i].State == zitadel.UserGrantInactive {
			if err := api.ReactivateUserGrant(ctx, st.OrganizationID, u.id, id); err != nil {
				return zitadelError("reactivating the grant of "+u.key, err)
			}
		}
	}
	slices.SortFunc(st.Grants, func(a, b zv1.ManagedUserGrant) int { return strings.Compare(a.User, b.User) })
	return nil
}

// release removes the managed grants from Zitadel (unless the policy is Retain) and
// forgets them.
func (r *ZitadelUserGrantReconciler) release(ctx context.Context, grant *zv1.ZitadelUserGrant) error {
	st := &grant.Status
	if grant.Spec.DeletionPolicy != zv1.DeletionPolicyRetain && len(st.Grants) > 0 {
		var conn zv1.ZitadelConnection
		err := r.Get(ctx, types.NamespacedName{Name: st.ConnectionName}, &conn)
		switch {
		case apierrors.IsNotFound(err):
			log.FromContext(ctx).Info("connection not found, cannot remove user grants from Zitadel", "connection", st.ConnectionName)
		case err != nil:
			return err
		default:
			api, err := r.Clients.ForConnection(ctx, &conn)
			if err != nil {
				return err
			}
			for _, m := range st.Grants {
				// Not found: removed by hand, or with the project or the user.
				if err := api.RemoveUserGrant(ctx, st.OrganizationID, m.UserID, m.GrantID); err != nil && !zitadel.IsNotFound(err) {
					return fmt.Errorf("removing the roles of %s: %w", m.User, err)
				}
			}
		}
	}
	st.Grants = nil
	return nil
}

// SetupWithManager registers the controller.
func (r *ZitadelUserGrantReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&zv1.ZitadelUserGrant{}).
		Watches(&zv1.ZitadelProject{}, handler.EnqueueRequestsFromMapFunc(r.grantsForProject)).
		Named("zitadelusergrant").
		Complete(r)
}

func (r *ZitadelUserGrantReconciler) grantsForProject(ctx context.Context, o client.Object) []reconcile.Request {
	var grants zv1.ZitadelUserGrantList
	if err := r.List(ctx, &grants, client.InNamespace(o.GetNamespace())); err != nil {
		return nil
	}
	var reqs []reconcile.Request
	for i := range grants.Items {
		if grants.Items[i].Spec.ProjectRef.Name == o.GetName() {
			reqs = append(reqs, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&grants.Items[i])})
		}
	}
	return reqs
}
