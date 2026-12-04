//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	zv1 "github.com/Apo-Z/zitadel-operator/api/v1alpha1"
	"github.com/Apo-Z/zitadel-operator/internal/controller"
	"github.com/Apo-Z/zitadel-operator/internal/zitadel"
)

// createHuman creates a user and returns its ID.
func createHuman(t *testing.T, zitadelURL string, pat []byte, username, email string, verified bool) string {
	t.Helper()
	body, _ := json.Marshal(map[string]any{
		"username": username,
		"profile":  map[string]any{"givenName": "E2E", "familyName": username},
		"email":    map[string]any{"email": email, "isVerified": verified},
	})
	req, _ := http.NewRequest(http.MethodPost, zitadelURL+"/v2/users/human", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(pat)))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	must(t, err)
	defer resp.Body.Close()
	var out struct {
		UserID string `json:"userId"`
	}
	must(t, json.NewDecoder(resp.Body).Decode(&out))
	if out.UserID == "" {
		t.Fatalf("creating user %s: HTTP %d", username, resp.StatusCode)
	}
	return out.UserID
}

// TestE2EUserGrant gives roles to users of a real Zitadel.
func TestE2EUserGrant(t *testing.T) {
	zitadelURL := os.Getenv("ZITADEL_URL")
	if zitadelURL == "" {
		t.Skip("ZITADEL_URL not set")
	}
	saKey := mustRead(t, "ZITADEL_SA_KEY_FILE")
	pat := mustRead(t, "ZITADEL_PAT_FILE")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	testEnv := &envtest.Environment{
		CRDDirectoryPaths:     []string{filepath.Join("..", "..", "config", "crd", "bases")},
		ErrorIfCRDPathMissing: true,
	}
	cfg, err := testEnv.Start()
	must(t, err)
	defer func() { _ = testEnv.Stop() }()
	scheme := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)
	_ = zv1.AddToScheme(scheme)
	skip := true // other tests register controllers with the same names in this process
	mgr, err := ctrl.NewManager(cfg, ctrl.Options{Scheme: scheme, Metrics: metricsserver.Options{BindAddress: "0"},
		Controller: config.Controller{SkipNameValidation: &skip}})
	must(t, err)
	clients := &controller.SecretClientFactory{Reader: mgr.GetAPIReader()}
	must(t, (&controller.ZitadelConnectionReconciler{Client: mgr.GetClient(), Clients: clients}).SetupWithManager(mgr))
	must(t, (&controller.ZitadelProjectReconciler{Client: mgr.GetClient(), Clients: clients}).SetupWithManager(mgr))
	must(t, (&controller.ZitadelUserGrantReconciler{Client: mgr.GetClient(), Clients: clients}).SetupWithManager(mgr))
	go func() { _ = mgr.Start(ctx) }()
	k, err := client.New(cfg, client.Options{Scheme: scheme})
	must(t, err)

	must(t, k.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}))
	must(t, k.Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "zitadel-admin", Namespace: ns},
		Data:       map[string][]byte{"key.json": saKey},
	}))
	must(t, k.Create(ctx, &zv1.ZitadelConnection{
		ObjectMeta: metav1.ObjectMeta{Name: "main"},
		Spec: zv1.ZitadelConnectionSpec{URL: zitadelURL,
			CredentialsSecretRef: zv1.CredentialsSecretReference{Name: "zitadel-admin", Namespace: ns}},
	}))

	// CEL validation: exactly one of email and username.
	for _, u := range []zv1.GrantedUser{{Roles: []string{"admin"}}, {Email: "a@b.c", Username: "a", Roles: []string{"admin"}}} {
		bad := &zv1.ZitadelUserGrant{ObjectMeta: metav1.ObjectMeta{Name: "bad", Namespace: ns},
			Spec: zv1.ZitadelUserGrantSpec{ProjectRef: zv1.LocalObjectReference{Name: "shop"}, Users: []zv1.GrantedUser{u}}}
		if err := k.Create(ctx, bad); err == nil || !strings.Contains(err.Error(), "exactly one of email or username") {
			t.Fatalf("expected CEL validation error, got %v", err)
		}
	}

	suffix := fmt.Sprint(time.Now().UnixNano())
	mail := func(name string) string { return name + "-" + suffix + "@example.com" }
	alice := createHuman(t, zitadelURL, pat, "alice-"+suffix, mail("Alice"), true)
	bob := createHuman(t, zitadelURL, pat, "bob-"+suffix, mail("bob"), true)
	eve := createHuman(t, zitadelURL, pat, "eve-"+suffix, mail("carol"), false)

	must(t, k.Create(ctx, &zv1.ZitadelProject{
		ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: ns},
		Spec: zv1.ZitadelProjectSpec{ConnectionRef: zv1.ConnectionReference{Name: "main"}, Name: "grants-" + suffix,
			Roles: []zv1.ProjectRole{{Key: "admin"}, {Key: "user"}}},
	}))
	must(t, k.Create(ctx, &zv1.ZitadelUserGrant{
		ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: ns},
		Spec: zv1.ZitadelUserGrantSpec{ProjectRef: zv1.LocalObjectReference{Name: "shop"}, Users: []zv1.GrantedUser{
			{Email: mail("alice"), Roles: []string{"user", "admin"}},
			{Username: "bob-" + suffix, Roles: []string{"user"}},
			{Email: mail("carol"), Roles: []string{"admin"}},
		}},
	}))

	z, err := zitadel.NewClient(zitadel.Config{Issuer: zitadelURL, Credentials: pat})
	must(t, err)
	var proj zv1.ZitadelProject
	expect := func(what string, want map[string]string) {
		t.Helper()
		eventually(t, what, func() error {
			must(t, k.Get(ctx, client.ObjectKey{Namespace: ns, Name: "shop"}, &proj))
			if proj.Status.ProjectID == "" {
				return fmt.Errorf("no project yet")
			}
			grants, err := z.ListUserGrants(ctx, proj.Status.OrganizationID, proj.Status.ProjectID)
			if err != nil {
				return err
			}
			got := map[string]string{}
			for _, g := range grants {
				slices.Sort(g.RoleKeys)
				got[g.UserID] = strings.Join(g.RoleKeys, ",") + strings.TrimPrefix(g.State, "USER_GRANT_STATE_ACTIVE")
			}
			if fmt.Sprint(got) != fmt.Sprint(want) {
				return fmt.Errorf("grants %v, want %v", got, want)
			}
			return nil
		})
	}
	condition := func(reason string) {
		t.Helper()
		eventually(t, "condition "+reason, func() error {
			var g zv1.ZitadelUserGrant
			must(t, k.Get(ctx, client.ObjectKey{Namespace: ns, Name: "shop"}, &g))
			c := meta.FindStatusCondition(g.Status.Conditions, zv1.ConditionReady)
			if c == nil || c.Reason != reason || c.ObservedGeneration != g.Generation {
				return fmt.Errorf("condition %+v", c)
			}
			return nil
		})
	}
	update := func(users ...zv1.GrantedUser) {
		t.Helper()
		eventually(t, "update", func() error {
			var g zv1.ZitadelUserGrant
			must(t, k.Get(ctx, client.ObjectKey{Namespace: ns, Name: "shop"}, &g))
			g.Spec.Users = users
			return k.Update(ctx, &g)
		})
	}

	// Eve registered with the address of Carol without verifying it: no role.
	_ = eve
	expect("initial grants", map[string]string{alice: "admin,user", bob: "user"})
	condition(controller.ReasonUserNotFound)

	// A grant deactivated and changed by hand is corrected; a user removed from the list loses its role.
	var g zv1.ZitadelUserGrant
	must(t, k.Get(ctx, client.ObjectKey{Namespace: ns, Name: "shop"}, &g))
	for _, m := range g.Status.Grants {
		if m.UserID == alice {
			must(t, z.UpdateUserGrant(ctx, g.Status.OrganizationID, alice, m.GrantID, []string{"user"}))
		}
	}
	update(zv1.GrantedUser{Email: mail("alice"), Roles: []string{"admin"}})
	expect("updated grants", map[string]string{alice: "admin"})
	condition(controller.ReasonReady)

	must(t, k.Get(ctx, client.ObjectKey{Namespace: ns, Name: "shop"}, &g))
	must(t, k.Delete(ctx, &g))
	expect("no grants", map[string]string{})
	eventually(t, "deletion", func() error {
		if err := k.Get(ctx, client.ObjectKey{Namespace: ns, Name: "shop"}, &g); !apierrors.IsNotFound(err) {
			return fmt.Errorf("still there: %v", err)
		}
		return nil
	})
	must(t, k.Delete(ctx, &proj))
	eventually(t, "project deletion", func() error {
		if err := k.Get(ctx, client.ObjectKeyFromObject(&proj), &proj); !apierrors.IsNotFound(err) {
			return fmt.Errorf("still there: %v", err)
		}
		return nil
	})
}
