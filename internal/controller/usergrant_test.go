package controller

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	zv1 "github.com/Apo-Z/zitadel-operator/api/v1alpha1"
	"github.com/Apo-Z/zitadel-operator/internal/zitadel"
)

// fakeGrants is the user grant part of fakeZitadel.
type fakeGrants struct {
	users  []zitadel.User
	grants map[string]*fakeGrant
}

type fakeGrant struct {
	project string
	zitadel.UserGrant
}

func (f *fakeZitadel) FindUsersByEmail(_ context.Context, _, email string) ([]zitadel.User, error) {
	var out []zitadel.User
	for _, u := range f.access.users {
		if strings.EqualFold(u.Email, email) {
			out = append(out, u)
		}
	}
	return out, nil
}

func (f *fakeZitadel) FindUsersByUsername(_ context.Context, _, username string) ([]zitadel.User, error) {
	var out []zitadel.User
	for _, u := range f.access.users {
		if u.Username == username {
			out = append(out, u)
		}
	}
	return out, nil
}

func (f *fakeZitadel) ListUserGrants(_ context.Context, _, projectID string) ([]zitadel.UserGrant, error) {
	var out []zitadel.UserGrant
	for _, g := range f.access.grants {
		if g.project == projectID {
			out = append(out, g.UserGrant)
		}
	}
	return out, nil
}

func (f *fakeZitadel) checkRoles(projectID string, roles []string) error {
	for _, r := range roles {
		if _, ok := f.projects[projectID].roles[r]; !ok {
			return &zitadel.Error{HTTPStatus: 400, Code: 9, Message: "Errors.Project.Role.NotFound"}
		}
	}
	return nil
}

func (f *fakeZitadel) AddUserGrant(_ context.Context, _, projectID, userID string, roles []string) (string, error) {
	f.track("AddUserGrant")
	if err := f.checkRoles(projectID, roles); err != nil {
		return "", err
	}
	id := f.id("grant-")
	if f.access.grants == nil {
		f.access.grants = map[string]*fakeGrant{}
	}
	f.access.grants[id] = &fakeGrant{projectID, zitadel.UserGrant{ID: id, UserID: userID, RoleKeys: roles}}
	return id, nil
}

func (f *fakeZitadel) UpdateUserGrant(_ context.Context, _, _, grantID string, roles []string) error {
	f.track("UpdateUserGrant")
	g, ok := f.access.grants[grantID]
	if !ok {
		return notFound()
	}
	if err := f.checkRoles(g.project, roles); err != nil {
		return err
	}
	g.RoleKeys = roles
	return nil
}

func (f *fakeZitadel) ReactivateUserGrant(_ context.Context, _, _, grantID string) error {
	f.access.grants[grantID].State = ""
	return nil
}

func (f *fakeZitadel) RemoveUserGrant(_ context.Context, _, _, grantID string) error {
	if _, ok := f.access.grants[grantID]; !ok {
		return notFound()
	}
	delete(f.access.grants, grantID)
	return nil
}

// roles returns the granted roles by user ID ("" when the user has no grant).
func (f *fakeZitadel) rolesOf(userID string) string {
	for _, g := range f.access.grants {
		if g.UserID == userID {
			roles := slices.Clone(g.RoleKeys)
			slices.Sort(roles)
			return strings.Join(roles, ",")
		}
	}
	return ""
}

func newGrant(users ...zv1.GrantedUser) *zv1.ZitadelUserGrant {
	return &zv1.ZitadelUserGrant{
		ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: ns},
		Spec:       zv1.ZitadelUserGrantSpec{ProjectRef: zv1.LocalObjectReference{Name: "shop"}, Users: users},
	}
}

func grantEnv(t *testing.T, objs ...client.Object) (*env, *ZitadelUserGrantReconciler) {
	e := newEnv(t, append([]client.Object{newProject()}, objs...)...)
	e.z.access.users = []zitadel.User{
		{ID: "u-alice", Username: "alice", Email: "Alice@example.com", EmailVerified: true},
		{ID: "u-bob", Username: "bob", Email: "bob@example.com", EmailVerified: true},
		{ID: "u-eve", Username: "eve", Email: "carol@example.com"}, // unverified address of someone else
		{ID: "u-bot", Username: "bot"},
	}
	return e, &ZitadelUserGrantReconciler{Client: e.c, Clients: e.z}
}

func (e *env) updateGrant(change func(*zv1.ZitadelUserGrant)) {
	e.t.Helper()
	var g zv1.ZitadelUserGrant
	e.get(&g, ns, "shop")
	change(&g)
	if err := e.c.Update(e.ctx, &g); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) grantCondition(name string) metav1.Condition {
	e.t.Helper()
	var g zv1.ZitadelUserGrant
	e.get(&g, ns, name)
	return *ready(g.Status.Conditions)
}

func TestUserGrantLifecycle(t *testing.T) {
	e, r := grantEnv(t, newGrant(
		zv1.GrantedUser{Email: "alice@example.com", Roles: []string{"user", "admin"}},
		zv1.GrantedUser{Username: "bot", Roles: []string{"user"}},
	))

	// Waits for the project.
	if res := e.reconcile(r, ns, "shop"); res.RequeueAfter == 0 || e.grantCondition("shop").Reason != ReasonProjectNotReady {
		t.Fatalf("expected ProjectNotReady, got %+v", e.grantCondition("shop"))
	}
	e.reconcile(e.proj, ns, "shop")
	var proj zv1.ZitadelProject
	e.get(&proj, ns, "shop")

	// Grants made by hand: bob's is never touched, the bot's is adopted and reactivated.
	if _, err := e.z.AddUserGrant(e.ctx, "", proj.Status.ProjectID, "u-bob", []string{"admin"}); err != nil {
		t.Fatal(err)
	}
	id, _ := e.z.AddUserGrant(e.ctx, "", proj.Status.ProjectID, "u-bot", []string{"admin"})
	e.z.access.grants[id].State = zitadel.UserGrantInactive

	e.reconcile(r, ns, "shop")
	if c := e.grantCondition("shop"); c.Status != metav1.ConditionTrue {
		t.Fatalf("not ready: %+v", c)
	}
	if a, b, bot := e.z.rolesOf("u-alice"), e.z.rolesOf("u-bob"), e.z.rolesOf("u-bot"); a != "admin,user" || b != "admin" || bot != "user" {
		t.Fatalf("unexpected roles alice=%q bob=%q bot=%q", a, b, bot)
	}
	if e.z.access.grants[id].State != "" {
		t.Fatal("grant not reactivated")
	}

	// Steady state.
	adds, updates := e.z.calls["AddUserGrant"], e.z.calls["UpdateUserGrant"]
	e.reconcile(r, ns, "shop")
	if e.z.calls["AddUserGrant"] != adds || e.z.calls["UpdateUserGrant"] != updates {
		t.Fatalf("unexpected calls %v", e.z.calls)
	}

	// Changed roles, removed user. The removal is not delayed by an invalid role.
	e.updateGrant(func(g *zv1.ZitadelUserGrant) {
		g.Spec.Users = []zv1.GrantedUser{{Email: "alice@example.com", Roles: []string{"nope"}}}
	})
	if _, err := r.Reconcile(e.ctx, reqFor("shop")); err == nil {
		t.Fatal("expected an error for an unknown role")
	}
	if e.z.rolesOf("u-bot") != "" || e.z.rolesOf("u-alice") != "admin,user" {
		t.Fatalf("unexpected roles bot=%q alice=%q", e.z.rolesOf("u-bot"), e.z.rolesOf("u-alice"))
	}
	e.updateGrant(func(g *zv1.ZitadelUserGrant) { g.Spec.Users[0].Roles = []string{"user"} })
	e.reconcile(r, ns, "shop")
	if e.z.rolesOf("u-alice") != "user" {
		t.Fatalf("unexpected roles %q", e.z.rolesOf("u-alice"))
	}

	// Deletion only removes the managed grants.
	var g zv1.ZitadelUserGrant
	e.get(&g, ns, "shop")
	if err := e.c.Delete(e.ctx, &g); err != nil {
		t.Fatal(err)
	}
	e.reconcile(r, ns, "shop")
	if e.z.rolesOf("u-alice") != "" || e.z.rolesOf("u-bob") != "admin" {
		t.Fatalf("unexpected roles alice=%q bob=%q", e.z.rolesOf("u-alice"), e.z.rolesOf("u-bob"))
	}
	if err := e.c.Get(e.ctx, client.ObjectKeyFromObject(&g), &g); !apierrors.IsNotFound(err) {
		t.Fatalf("finalizer not removed: %v", err)
	}
}

func TestUserGrantMissingAndUnverifiedUsers(t *testing.T) {
	e, r := grantEnv(t, newGrant(
		zv1.GrantedUser{Email: "carol@example.com", Roles: []string{"admin"}},
		zv1.GrantedUser{Email: "alice@example.com", Roles: []string{"user"}},
	))
	e.reconcile(e.proj, ns, "shop")

	// Eve registered with Carol's address: no role. Alice is not blocked.
	res := e.reconcile(r, ns, "shop")
	c := e.grantCondition("shop")
	if c.Reason != ReasonUserNotFound || !strings.Contains(c.Message, "carol@example.com") || res.RequeueAfter != userRequeue {
		t.Fatalf("unexpected condition %+v, requeue %s", c, res.RequeueAfter)
	}
	if e.z.rolesOf("u-eve") != "" || e.z.rolesOf("u-alice") != "user" {
		t.Fatalf("unexpected roles eve=%q alice=%q", e.z.rolesOf("u-eve"), e.z.rolesOf("u-alice"))
	}

	// Carol registers.
	e.z.access.users = append(e.z.access.users, zitadel.User{ID: "u-carol", Email: "carol@example.com", EmailVerified: true})
	e.reconcile(r, ns, "shop")
	if c := e.grantCondition("shop"); c.Status != metav1.ConditionTrue || e.z.rolesOf("u-carol") != "admin" || e.z.rolesOf("u-eve") != "" {
		t.Fatalf("unexpected condition %+v, carol=%q eve=%q", c, e.z.rolesOf("u-carol"), e.z.rolesOf("u-eve"))
	}

	// Her address is not verified any more: she keeps her role while she is listed.
	e.z.access.users[len(e.z.access.users)-1].EmailVerified = false
	e.reconcile(r, ns, "shop")
	if e.z.rolesOf("u-carol") != "admin" {
		t.Fatal("grant removed while the user is still listed")
	}
	// The address now belongs to another account: the role follows it.
	e.z.access.users = append(e.z.access.users, zitadel.User{ID: "u-carol2", Email: "carol@example.com", EmailVerified: true})
	e.reconcile(r, ns, "shop")
	if e.z.rolesOf("u-carol") != "" || e.z.rolesOf("u-carol2") != "admin" {
		t.Fatalf("unexpected roles carol=%q carol2=%q", e.z.rolesOf("u-carol"), e.z.rolesOf("u-carol2"))
	}
}

func TestUserGrantInvalid(t *testing.T) {
	second := newGrant(zv1.GrantedUser{Username: "bob", Roles: []string{"user"}})
	second.Name = "another"
	second.CreationTimestamp = metav1.NewTime(time.Now())
	first := newGrant(
		zv1.GrantedUser{Email: "alice@example.com", Roles: []string{"user"}},
		zv1.GrantedUser{Username: "alice", Roles: []string{"admin"}},
	)
	first.CreationTimestamp = metav1.NewTime(time.Now().Add(-time.Hour))
	e, r := grantEnv(t, first, second)
	e.reconcile(e.proj, ns, "shop")

	e.reconcile(r, ns, "another")
	if c := e.grantCondition("another"); c.Reason != ReasonInvalidSpec || !strings.Contains(c.Message, `"shop"`) {
		t.Fatalf("second grant on the project accepted: %+v", c)
	}
	e.reconcile(r, ns, "shop")
	if c := e.grantCondition("shop"); c.Reason != ReasonInvalidSpec || !strings.Contains(c.Message, "same user") {
		t.Fatalf("user listed twice accepted: %+v", c)
	}
	if len(e.z.access.grants) != 0 {
		t.Fatalf("unexpected grants %v", e.z.access.grants)
	}
}

func TestUserGrantRetain(t *testing.T) {
	g := newGrant(zv1.GrantedUser{Username: "bob", Roles: []string{"user"}})
	g.Spec.DeletionPolicy = zv1.DeletionPolicyRetain
	e, r := grantEnv(t, g)
	e.reconcile(e.proj, ns, "shop")
	e.reconcile(r, ns, "shop")
	e.get(g, ns, "shop")
	if err := e.c.Delete(e.ctx, g); err != nil {
		t.Fatal(err)
	}
	e.reconcile(r, ns, "shop")
	if e.z.rolesOf("u-bob") != "user" {
		t.Fatal("grant removed despite Retain")
	}
}
