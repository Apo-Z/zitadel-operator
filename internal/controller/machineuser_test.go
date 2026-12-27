package controller

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	zv1 "github.com/Apo-Z/zitadel-operator/api/v1alpha1"
	"github.com/Apo-Z/zitadel-operator/internal/zitadel"
)

// fakeMachine is a machine user of fakeZitadel.
type fakeMachine struct {
	user   zitadel.MachineUser
	secret string
	keys   map[string]bool
	meta   map[string]string
}

func (f *fakeZitadel) machine(userID string) (*fakeMachine, error) {
	m, ok := f.machines[userID]
	if !ok {
		return nil, notFound()
	}
	return m, nil
}

func (f *fakeZitadel) GetMachineUser(_ context.Context, _, userID string) (*zitadel.MachineUser, error) {
	m, err := f.machine(userID)
	if err != nil {
		return nil, err
	}
	u := m.user
	return &u, nil
}

func (f *fakeZitadel) CreateMachineUser(_ context.Context, _, username string, s zitadel.MachineUserSettings) (string, error) {
	f.track("CreateMachineUser")
	for _, u := range f.access.users {
		if u.Username == username {
			return "", &zitadel.Error{HTTPStatus: 409, Code: 6, Message: "Errors.User.AlreadyExists"}
		}
	}
	id := f.id("machine-")
	if f.machines == nil {
		f.machines = map[string]*fakeMachine{}
	}
	f.machines[id] = &fakeMachine{user: zitadel.MachineUser{ID: id, Username: username, MachineUserSettings: s},
		keys: map[string]bool{}, meta: map[string]string{}}
	f.access.users = append(f.access.users, zitadel.User{ID: id, Username: username, Machine: true})
	return id, nil
}

func (f *fakeZitadel) UpdateMachineUser(_ context.Context, _, userID string, s zitadel.MachineUserSettings) error {
	f.track("UpdateMachineUser")
	m, err := f.machine(userID)
	if err != nil {
		return err
	}
	m.user.MachineUserSettings = s
	return nil
}

func (f *fakeZitadel) RenameUser(_ context.Context, _, userID, username string) error {
	m, err := f.machine(userID)
	if err != nil {
		return err
	}
	m.user.Username = username
	for i := range f.access.users {
		if f.access.users[i].ID == userID {
			f.access.users[i].Username = username
		}
	}
	return nil
}

func (f *fakeZitadel) DeleteUser(_ context.Context, _, userID string) error {
	f.track("DeleteUser")
	delete(f.machines, userID)
	for i, u := range f.access.users {
		if u.ID == userID {
			f.access.users = append(f.access.users[:i], f.access.users[i+1:]...)
			return nil
		}
	}
	return notFound()
}

func (f *fakeZitadel) GenerateMachineSecret(_ context.Context, _, userID string) (*zitadel.MachineSecret, error) {
	f.track("GenerateMachineSecret")
	m, err := f.machine(userID)
	if err != nil {
		return nil, err
	}
	m.secret = f.id("secret-")
	return &zitadel.MachineSecret{ClientID: m.user.Username, ClientSecret: m.secret}, nil
}

func (f *fakeZitadel) RemoveMachineSecret(_ context.Context, _, userID string) error {
	m, err := f.machine(userID)
	if err != nil {
		return err
	}
	m.secret = ""
	return nil
}

func (f *fakeZitadel) AddMachineKey(_ context.Context, _, userID string) (*zitadel.AppKey, error) {
	f.track("AddMachineKey")
	m, err := f.machine(userID)
	if err != nil {
		return nil, err
	}
	id := f.id("mkey-")
	m.keys[id] = true
	return &zitadel.AppKey{ID: id, JSON: []byte(`{"keyId":"` + id + `"}`)}, nil
}

func (f *fakeZitadel) RemoveMachineKey(_ context.Context, _, userID, keyID string) error {
	m, err := f.machine(userID)
	if err != nil {
		return err
	}
	delete(m.keys, keyID)
	return nil
}

func (f *fakeZitadel) GetUserMetadata(_ context.Context, _, userID, key string) (string, error) {
	m, err := f.machine(userID)
	if err != nil {
		return "", err
	}
	return m.meta[key], nil
}

func (f *fakeZitadel) SetUserMetadata(_ context.Context, _, userID, key, value string) error {
	m, err := f.machine(userID)
	if err != nil {
		return err
	}
	m.meta[key] = value
	return nil
}

func newMachineUser(name string) *zv1.ZitadelMachineUser {
	return &zv1.ZitadelMachineUser{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Spec:       zv1.ZitadelMachineUserSpec{ConnectionRef: zv1.ConnectionReference{Name: "main"}},
	}
}

func machineEnv(t *testing.T, objs ...client.Object) (*env, *ZitadelMachineUserReconciler) {
	e := newEnv(t, objs...)
	return e, &ZitadelMachineUserReconciler{Client: e.c, APIReader: e.c, Clients: e.z}
}

func (e *env) machineUser(name string) *zv1.ZitadelMachineUser {
	e.t.Helper()
	var mu zv1.ZitadelMachineUser
	e.get(&mu, ns, name)
	return &mu
}

func (e *env) updateMachineUser(name string, change func(*zv1.ZitadelMachineUser)) {
	e.t.Helper()
	mu := e.machineUser(name)
	change(mu)
	if err := e.c.Update(e.ctx, mu); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) secretData(name string) map[string]string {
	e.t.Helper()
	var s corev1.Secret
	e.get(&s, ns, name)
	out := map[string]string{}
	for k, v := range s.Data {
		out[k] = string(v)
	}
	return out
}

func TestMachineUserLifecycle(t *testing.T) {
	mu := newMachineUser("orders")
	mu.Spec.Description = "Orders service"
	e, r := machineEnv(t, mu)

	e.reconcile(r, ns, "orders")
	got := e.machineUser("orders")
	if c := ready(got.Status.Conditions); c.Status != metav1.ConditionTrue {
		t.Fatalf("not ready: %+v", c)
	}
	m := e.z.machines[got.Status.UserID]
	if m == nil || m.user.Username != "orders" || m.user.Name != "orders" || m.user.AccessTokenType != "ACCESS_TOKEN_TYPE_JWT" ||
		m.user.Description != "Orders service" {
		t.Fatalf("unexpected machine user %+v", m)
	}
	if m.meta[MetadataOwner] != ns+"/orders" {
		t.Fatalf("owner metadata %q", m.meta[MetadataOwner])
	}
	data := e.secretData("orders")
	if data["CLIENT_ID"] != "orders" || data["CLIENT_SECRET"] != m.secret || data["USER_ID"] != got.Status.UserID ||
		data["TOKEN_URL"] != "https://auth.example.com/oauth/v2/token" || data["ISSUER"] != "https://auth.example.com" {
		t.Fatalf("unexpected secret %v", data)
	}

	// Steady state.
	e.reconcile(r, ns, "orders")
	if e.z.calls["GenerateMachineSecret"] != 1 || e.z.calls["UpdateMachineUser"] != 0 || e.z.calls["CreateMachineUser"] != 1 {
		t.Fatalf("unexpected calls %v", e.z.calls)
	}

	// Drift in Zitadel is corrected; settings changes are applied.
	m.user.AccessTokenType = "ACCESS_TOKEN_TYPE_BEARER"
	e.updateMachineUser("orders", func(mu *zv1.ZitadelMachineUser) { mu.Spec.Name = "Orders" })
	e.reconcile(r, ns, "orders")
	if m.user.AccessTokenType != "ACCESS_TOKEN_TYPE_JWT" || m.user.Name != "Orders" || e.z.calls["GenerateMachineSecret"] != 1 {
		t.Fatalf("unexpected machine user %+v, calls %v", m.user, e.z.calls)
	}

	// Rotation.
	old := m.secret
	e.updateMachineUser("orders", func(mu *zv1.ZitadelMachineUser) {
		mu.Annotations = map[string]string{zv1.AnnotationRotateSecret: "1"}
	})
	e.reconcile(r, ns, "orders")
	if m.secret == old || e.secretData("orders")["CLIENT_SECRET"] != m.secret {
		t.Fatal("client secret not rotated")
	}

	// Switching to a key revokes the client secret; a key rotation revokes the previous key.
	e.updateMachineUser("orders", func(mu *zv1.ZitadelMachineUser) { mu.Spec.Credentials = zv1.MachineCredentialsKey })
	e.reconcile(r, ns, "orders")
	data = e.secretData("orders")
	firstKey := e.machineUser("orders").Status.KeyID
	if m.secret != "" || data["CLIENT_SECRET"] != "" || !strings.Contains(data["key.json"], firstKey) || len(m.keys) != 1 {
		t.Fatalf("unexpected state secret=%q data=%v keys=%v", m.secret, data, m.keys)
	}
	e.updateMachineUser("orders", func(mu *zv1.ZitadelMachineUser) { mu.Annotations[zv1.AnnotationRotateSecret] = "2" })
	e.reconcile(r, ns, "orders")
	if k := e.machineUser("orders").Status.KeyID; k == firstKey || len(m.keys) != 1 || !m.keys[k] {
		t.Fatalf("key not rotated: %v", m.keys)
	}

	// A user deleted in Zitadel is recreated.
	delete(e.z.machines, got.Status.UserID)
	e.z.access.users = nil
	e.reconcile(r, ns, "orders")
	if e.z.calls["CreateMachineUser"] != 2 || len(e.z.machines) != 1 {
		t.Fatalf("machine user not recreated: %v", e.z.calls)
	}

	// Deletion removes the user from Zitadel.
	if err := e.c.Delete(e.ctx, e.machineUser("orders")); err != nil {
		t.Fatal(err)
	}
	e.reconcile(r, ns, "orders")
	if len(e.z.machines) != 0 {
		t.Fatal("machine user not deleted")
	}
	if err := e.c.Get(e.ctx, client.ObjectKey{Namespace: ns, Name: "orders"}, &zv1.ZitadelMachineUser{}); !apierrors.IsNotFound(err) {
		t.Fatalf("finalizer not removed: %v", err)
	}
}

func TestMachineUserNeverTakesOverOtherUsers(t *testing.T) {
	e, r := machineEnv(t, newMachineUser("iam-admin"), newMachineUser("alice"))
	// A machine user made by hand and a human user.
	id, err := e.z.CreateMachineUser(e.ctx, "", "iam-admin", zitadel.MachineUserSettings{Name: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	e.z.access.users = append(e.z.access.users, zitadel.User{ID: "u-alice", Username: "alice", Email: "alice@example.com"})

	for _, name := range []string{"iam-admin", "alice"} {
		e.reconcile(r, ns, name)
		if c := ready(e.machineUser(name).Status.Conditions); c.Reason != ReasonUserConflict {
			t.Fatalf("%s: expected UserConflict, got %+v", name, c)
		}
	}
	if e.z.calls["GenerateMachineSecret"] != 0 || e.z.machines[id].meta[MetadataOwner] != "" || e.z.machines[id].user.Name != "admin" {
		t.Fatalf("existing user touched: calls %v, %+v", e.z.calls, e.z.machines[id])
	}

	// The same name in another namespace is refused too.
	e.z.machines[id].meta[MetadataOwner] = "other/iam-admin"
	e.reconcile(r, ns, "iam-admin")
	if c := ready(e.machineUser("iam-admin").Status.Conditions); c.Reason != ReasonUserConflict || !strings.Contains(c.Message, "other/iam-admin") {
		t.Fatalf("expected UserConflict, got %+v", c)
	}
}

func TestMachineUserAdoptsItsOwnUser(t *testing.T) {
	// The object was recreated (e.g. after a cluster rebuild): its status is empty.
	mu := newMachineUser("orders")
	mu.Spec.Username = "svc-orders"
	mu.Spec.DeletionPolicy = zv1.DeletionPolicyRetain
	e, r := machineEnv(t, mu)
	id, _ := e.z.CreateMachineUser(e.ctx, "", "svc-orders", zitadel.MachineUserSettings{Name: "svc-orders", AccessTokenType: "ACCESS_TOKEN_TYPE_JWT"})
	e.z.machines[id].meta[MetadataOwner] = ns + "/orders"

	e.reconcile(r, ns, "orders")
	got := e.machineUser("orders")
	if c := ready(got.Status.Conditions); c.Status != metav1.ConditionTrue || got.Status.UserID != id || e.z.calls["CreateMachineUser"] != 1 {
		t.Fatalf("not adopted: %+v %v", c, e.z.calls)
	}
	if e.secretData("orders")["CLIENT_ID"] != "svc-orders" {
		t.Fatal("unexpected client ID")
	}

	// Retain keeps the user.
	if err := e.c.Delete(e.ctx, got); err != nil {
		t.Fatal(err)
	}
	e.reconcile(r, ns, "orders")
	if e.z.machines[id] == nil {
		t.Fatal("retained machine user deleted")
	}
}

func TestMachineUserSecretTemplate(t *testing.T) {
	mu := newMachineUser("orders")
	mu.Spec.Secret = zv1.MachineUserSecretSpec{
		Name: "orders-svcauth",
		Template: map[string]string{
			"ZITADEL_CLIENT_ID":     "{{ .ClientID }}",
			"ZITADEL_CLIENT_SECRET": "{{ .ClientSecret }}",
			"ZITADEL_ISSUER":        "{{ .Issuer }}",
		},
		Annotations: map[string]string{"reloader.stakater.com/match": "true"},
	}
	e, r := machineEnv(t, mu)
	e.reconcile(r, ns, "orders")
	data := e.secretData("orders-svcauth")
	if len(data) != 3 || data["ZITADEL_CLIENT_ID"] != "orders" || data["ZITADEL_CLIENT_SECRET"] == "" || data["ZITADEL_ISSUER"] != "https://auth.example.com" {
		t.Fatalf("unexpected secret %v", data)
	}

	// Renaming the Secret deletes the old one.
	e.updateMachineUser("orders", func(mu *zv1.ZitadelMachineUser) { mu.Spec.Secret.Name = "orders-creds" })
	e.reconcile(r, ns, "orders")
	if err := e.c.Get(e.ctx, client.ObjectKey{Namespace: ns, Name: "orders-svcauth"}, &corev1.Secret{}); !apierrors.IsNotFound(err) {
		t.Fatalf("old secret not deleted: %v", err)
	}
	if e.secretData("orders-creds")["ZITADEL_CLIENT_SECRET"] == "" {
		t.Fatal("no client secret in the new Secret")
	}

	e.updateMachineUser("orders", func(mu *zv1.ZitadelMachineUser) { mu.Spec.Secret.Template = map[string]string{"x": "{{ .Nope }}"} })
	e.reconcile(r, ns, "orders")
	if c := ready(e.machineUser("orders").Status.Conditions); c.Reason != ReasonInvalidSpec {
		t.Fatalf("expected InvalidSpec, got %+v", c)
	}
}

func TestMachineUserGrantedByUsername(t *testing.T) {
	// The roles of a machine user on a project come from a ZitadelUserGrant.
	e, r := grantEnv(t, newGrant(zv1.GrantedUser{Username: "orders", Roles: []string{"user"}}), newMachineUser("orders"))
	e.reconcile(e.proj, ns, "shop")
	m := &ZitadelMachineUserReconciler{Client: e.c, APIReader: e.c, Clients: e.z}
	e.reconcile(m, ns, "orders")
	e.reconcile(r, ns, "shop")
	if roles := e.z.rolesOf(e.machineUser("orders").Status.UserID); roles != "user" {
		t.Fatalf("unexpected roles %q", roles)
	}
}
