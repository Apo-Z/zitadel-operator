package controller

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	zv1 "github.com/Apo-Z/zitadel-operator/api/v1alpha1"
	"github.com/Apo-Z/zitadel-operator/internal/zitadel"
)

// MetadataOwner is the user metadata key naming the ZitadelMachineUser
// ("<namespace>/<name>") a machine user was created for.
const MetadataOwner = "zitadel-operator.owner"

// MachineSecretData is the data available to the templates of a machine user Secret.
type MachineSecretData struct {
	ClientID       string
	ClientSecret   string
	KeyJSON        string
	Issuer         string
	TokenURL       string
	UserID         string
	Username       string
	OrganizationID string
}

// ZitadelMachineUserReconciler reconciles ZitadelMachineUser objects.
type ZitadelMachineUserReconciler struct {
	client.Client
	// APIReader reads Secrets without the cache.
	APIReader client.Reader
	Clients   ClientFactory
}

// +kubebuilder:rbac:groups=zitadel.zitadel-operator.io,resources=zitadelmachineusers,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=zitadel.zitadel-operator.io,resources=zitadelmachineusers/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=zitadel.zitadel-operator.io,resources=zitadelmachineusers/finalizers,verbs=update

// Reconcile implements reconcile.Reconciler.
func (r *ZitadelMachineUserReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var mu zv1.ZitadelMachineUser
	if err := r.Get(ctx, req.NamespacedName, &mu); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !mu.DeletionTimestamp.IsZero() {
		if err := r.finalize(ctx, &mu); err != nil {
			return handleWriteError(err)
		}
		return ctrl.Result{}, nil
	}
	if controllerutil.AddFinalizer(&mu, zv1.Finalizer) {
		if err := r.Update(ctx, &mu); err != nil {
			return handleWriteError(err)
		}
	}

	err := r.reconcile(ctx, &mu)
	if err == nil {
		mu.Status.ObservedGeneration = mu.Generation
	}
	result, err := resultFor(&mu.Status.Conditions, mu.Generation, err,
		fmt.Sprintf("Machine user %s is ready, credentials in Secret %s", username(&mu), mu.Status.SecretName))
	if uerr := r.Status().Update(ctx, &mu); uerr != nil {
		return handleWriteError(uerr)
	}
	return result, err
}

func username(mu *zv1.ZitadelMachineUser) string {
	return orDefault(mu.Spec.Username, mu.Name)
}

func ownerOf(mu *zv1.ZitadelMachineUser) string {
	return mu.Namespace + "/" + mu.Name
}

func desiredMachine(mu *zv1.ZitadelMachineUser) zitadel.MachineUserSettings {
	tokenType := "ACCESS_TOKEN_TYPE_JWT"
	if mu.Spec.AccessTokenType == zv1.AccessTokenTypeBearer {
		tokenType = "ACCESS_TOKEN_TYPE_BEARER"
	}
	return zitadel.MachineUserSettings{
		Name:            orDefault(mu.Spec.Name, username(mu)),
		Description:     mu.Spec.Description,
		AccessTokenType: tokenType,
	}
}

func machineCredentials(mu *zv1.ZitadelMachineUser) zv1.MachineCredentials {
	return orDefault(mu.Spec.Credentials, zv1.MachineCredentialsClientSecret)
}

func (r *ZitadelMachineUserReconciler) reconcile(ctx context.Context, mu *zv1.ZitadelMachineUser) error {
	logger := log.FromContext(ctx)
	if _, err := renderTemplate(mu.Spec.Secret.Template, MachineSecretData{}); err != nil {
		return newError(ReasonInvalidSpec, err)
	}
	conn, err := getConnection(ctx, r.Client, mu.Spec.ConnectionRef.Name, mu.Namespace)
	if err != nil {
		return err
	}
	orgID := mu.Spec.OrganizationID
	if orgID == "" {
		if orgID, err = defaultOrganization(conn); err != nil {
			return err
		}
	}
	api, err := r.Clients.ForConnection(ctx, conn)
	if err != nil {
		return newError(ReasonConnectionError, err)
	}

	st := &mu.Status
	if st.UserID != "" && (st.OrganizationID != orgID || st.ConnectionName != conn.Name) {
		logger.Info("machine user target changed, deleting the previous user", "userID", st.UserID)
		if mu.Spec.DeletionPolicy != zv1.DeletionPolicyRetain {
			if err := api.DeleteUser(ctx, st.OrganizationID, st.UserID); err != nil && !zitadel.IsNotFound(err) {
				logger.Error(err, "could not delete previous machine user, ignoring")
			}
		}
		st.UserID, st.KeyID, st.Credentials = "", "", ""
	}
	st.OrganizationID, st.ConnectionName = orgID, conn.Name

	name, desired := username(mu), desiredMachine(mu)
	var current *zitadel.MachineUser
	if st.UserID != "" {
		current, err = api.GetMachineUser(ctx, orgID, st.UserID)
		if zitadel.IsNotFound(err) {
			logger.Info("machine user disappeared from Zitadel, recreating it", "userID", st.UserID)
			current, err = nil, nil
			st.UserID, st.KeyID, st.Credentials = "", "", ""
		}
		if err != nil {
			return zitadelError("getting machine user", err)
		}
	}
	if current == nil {
		if current, err = r.adopt(ctx, api, mu, orgID, name); err != nil {
			return err
		}
	}

	fresh := false
	if current == nil {
		id, err := api.CreateMachineUser(ctx, orgID, name, desired)
		if err != nil {
			return zitadelError("creating machine user", err)
		}
		logger.Info("created machine user", "userID", id, "username", name)
		st.UserID, fresh = id, true
	} else {
		st.UserID = current.ID
		if current.Username != name {
			if err := api.RenameUser(ctx, orgID, current.ID, name); err != nil {
				return zitadelError("renaming machine user", err)
			}
		}
		if current.MachineUserSettings != desired {
			if err := api.UpdateMachineUser(ctx, orgID, current.ID, desired); err != nil {
				return zitadelError("updating machine user", err)
			}
			logger.Info("updated machine user", "userID", current.ID)
		}
	}
	// Set on every pass: a failure right after the creation is repaired, and the
	// user can be adopted again if the object is recreated (e.g. cluster rebuild).
	owner, err := api.GetUserMetadata(ctx, orgID, st.UserID, MetadataOwner)
	if err != nil {
		return zitadelError("reading machine user metadata", err)
	}
	if owner != ownerOf(mu) {
		if err := api.SetUserMetadata(ctx, orgID, st.UserID, MetadataOwner, ownerOf(mu)); err != nil {
			return zitadelError("writing machine user metadata", err)
		}
	}
	return r.reconcileSecret(ctx, api, mu, conn, name, fresh)
}

// adopt returns the existing user named username if it was created for mu.
func (r *ZitadelMachineUserReconciler) adopt(ctx context.Context, api zitadel.API, mu *zv1.ZitadelMachineUser,
	orgID, username string) (*zitadel.MachineUser, error) {
	users, err := api.FindUsersByUsername(ctx, orgID, username)
	if err != nil {
		return nil, zitadelError("searching machine user", err)
	}
	if len(users) == 0 {
		return nil, nil
	}
	u := users[0]
	if !u.Machine {
		return nil, newError(ReasonUserConflict, fmt.Errorf("username %q is taken by a human user", username))
	}
	owner, err := api.GetUserMetadata(ctx, orgID, u.ID, MetadataOwner)
	if err != nil {
		return nil, zitadelError("reading machine user metadata", err)
	}
	if owner == "" {
		return nil, newError(ReasonUserConflict,
			fmt.Errorf("machine user %q already exists and was not created by the operator: choose another username", username))
	}
	if owner != ownerOf(mu) {
		return nil, newError(ReasonUserConflict,
			fmt.Errorf("machine user %q already exists and belongs to %s: choose another username", username, owner))
	}
	current, err := api.GetMachineUser(ctx, orgID, u.ID)
	if err != nil {
		return nil, zitadelError("getting machine user", err)
	}
	log.FromContext(ctx).Info("adopting existing machine user", "userID", u.ID)
	return current, nil
}

func (r *ZitadelMachineUserReconciler) reconcileSecret(ctx context.Context, api zitadel.API, mu *zv1.ZitadelMachineUser,
	conn *zv1.ZitadelConnection, name string, fresh bool) error {
	logger := log.FromContext(ctx)
	st := &mu.Status

	secretName := orDefault(mu.Spec.Secret.Name, mu.Name)
	if st.SecretName != "" && st.SecretName != secretName {
		var old corev1.Secret
		err := r.APIReader.Get(ctx, types.NamespacedName{Namespace: mu.Namespace, Name: st.SecretName}, &old)
		if err == nil && metav1.IsControlledBy(&old, mu) {
			if err := r.Delete(ctx, &old); client.IgnoreNotFound(err) != nil {
				return err
			}
		}
	}

	issuer := issuerOf(conn)
	data := MachineSecretData{
		ClientID:       name,
		Issuer:         issuer,
		TokenURL:       issuer + "/oauth/v2/token",
		UserID:         st.UserID,
		Username:       name,
		OrganizationID: st.OrganizationID,
	}
	creds := machineCredentials(mu)
	hash := hashJSON(struct {
		Template    map[string]string
		Data        MachineSecretData
		Credentials zv1.MachineCredentials
		Rotate      string
	}{mu.Spec.Secret.Template, data, creds, mu.Annotations[zv1.AnnotationRotateSecret]})

	secret := &corev1.Secret{}
	err := r.APIReader.Get(ctx, types.NamespacedName{Namespace: mu.Namespace, Name: secretName}, secret)
	exists := err == nil
	if err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	if exists && !metav1.IsControlledBy(secret, mu) {
		return newError(ReasonSecretConflict,
			fmt.Errorf("secret %q already exists and is not owned by this ZitadelMachineUser", secretName))
	}
	if !exists {
		secret = &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: mu.Namespace}}
	}

	previous, oldKeyID := st.Credentials, ""
	if !exists || fresh || secret.Annotations[AnnotationConfigHash] != hash {
		switch creds {
		case zv1.MachineCredentialsClientSecret:
			s, err := api.GenerateMachineSecret(ctx, st.OrganizationID, st.UserID)
			if err != nil {
				return zitadelError("generating client secret", err)
			}
			logger.Info("generated a new client secret", "userID", st.UserID)
			data.ClientSecret = s.ClientSecret
			if s.ClientID != "" {
				data.ClientID = s.ClientID
			}
			oldKeyID, st.KeyID = st.KeyID, ""
		case zv1.MachineCredentialsKey:
			key, err := api.AddMachineKey(ctx, st.OrganizationID, st.UserID)
			if err != nil {
				return zitadelError("generating machine key", err)
			}
			logger.Info("generated a new machine key", "userID", st.UserID, "keyID", key.ID)
			data.KeyJSON = string(key.JSON)
			oldKeyID, st.KeyID = st.KeyID, key.ID
		}
		st.Credentials = creds
		var rendered map[string][]byte
		if len(mu.Spec.Secret.Template) == 0 {
			rendered = defaultMachineSecret(data)
		} else if rendered, err = renderTemplate(mu.Spec.Secret.Template, data); err != nil {
			return newError(ReasonInvalidSpec, err)
		}
		secret.Data = rendered
	}

	secret.Type = corev1.SecretTypeOpaque
	secret.Labels = map[string]string{}
	for k, v := range mu.Spec.Secret.Labels {
		secret.Labels[k] = v
	}
	secret.Labels[ManagedByLabel] = ManagedByValue
	secret.Annotations = map[string]string{}
	for k, v := range mu.Spec.Secret.Annotations {
		secret.Annotations[k] = v
	}
	secret.Annotations[AnnotationConfigHash] = hash
	if err := controllerutil.SetControllerReference(mu, secret, r.Scheme()); err != nil {
		return err
	}
	if exists {
		err = r.Update(ctx, secret)
	} else {
		err = r.Create(ctx, secret)
	}
	if err != nil {
		return fmt.Errorf("writing secret %q: %w", secretName, err)
	}
	st.SecretName = secretName

	// The previous credentials are revoked once the new ones are written.
	if oldKeyID != "" && oldKeyID != st.KeyID {
		if err := api.RemoveMachineKey(ctx, st.OrganizationID, st.UserID, oldKeyID); err != nil && !zitadel.IsNotFound(err) {
			logger.Error(err, "could not remove previous machine key", "keyID", oldKeyID)
		}
	}
	if previous == zv1.MachineCredentialsClientSecret && st.Credentials == zv1.MachineCredentialsKey {
		if err := api.RemoveMachineSecret(ctx, st.OrganizationID, st.UserID); err != nil && !zitadel.IsNotFound(err) {
			logger.Error(err, "could not remove previous client secret")
		}
	}
	return nil
}

func defaultMachineSecret(d MachineSecretData) map[string][]byte {
	out := map[string][]byte{
		"CLIENT_ID":       []byte(d.ClientID),
		"ISSUER":          []byte(d.Issuer),
		"TOKEN_URL":       []byte(d.TokenURL),
		"USER_ID":         []byte(d.UserID),
		"USERNAME":        []byte(d.Username),
		"ORGANIZATION_ID": []byte(d.OrganizationID),
	}
	if d.ClientSecret != "" {
		out["CLIENT_SECRET"] = []byte(d.ClientSecret)
	}
	if d.KeyJSON != "" {
		out["key.json"] = []byte(d.KeyJSON)
	}
	return out
}

func (r *ZitadelMachineUserReconciler) finalize(ctx context.Context, mu *zv1.ZitadelMachineUser) error {
	logger := log.FromContext(ctx)
	if !controllerutil.ContainsFinalizer(mu, zv1.Finalizer) {
		return nil
	}
	st := mu.Status
	if mu.Spec.DeletionPolicy != zv1.DeletionPolicyRetain && st.UserID != "" && st.ConnectionName != "" {
		var conn zv1.ZitadelConnection
		err := r.Get(ctx, types.NamespacedName{Name: st.ConnectionName}, &conn)
		switch {
		case apierrors.IsNotFound(err):
			logger.Info("connection not found, cannot delete machine user from Zitadel", "connection", st.ConnectionName)
		case err != nil:
			return err
		default:
			api, err := r.Clients.ForConnection(ctx, &conn)
			if err != nil {
				return err
			}
			if err := api.DeleteUser(ctx, st.OrganizationID, st.UserID); err != nil && !zitadel.IsNotFound(err) {
				return fmt.Errorf("deleting machine user %s: %w", st.UserID, err)
			}
			logger.Info("deleted machine user from Zitadel", "userID", st.UserID)
		}
	}
	controllerutil.RemoveFinalizer(mu, zv1.Finalizer)
	return r.Update(ctx, mu)
}

// SetupWithManager registers the controller.
func (r *ZitadelMachineUserReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&zv1.ZitadelMachineUser{}).
		Owns(&corev1.Secret{}).
		Named("zitadelmachineuser").
		Complete(r)
}
