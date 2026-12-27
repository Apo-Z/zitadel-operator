//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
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

// tokenResponse is the answer of the token endpoint.
type tokenResponse struct {
	AccessToken string `json:"access_token"`
	Error       string `json:"error"`
}

func requestToken(t *testing.T, zitadelURL string, form url.Values, clientID, secret string) tokenResponse {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, zitadelURL+"/oauth/v2/token", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if clientID != "" {
		req.SetBasicAuth(url.QueryEscape(clientID), url.QueryEscape(secret))
	}
	resp, err := http.DefaultClient.Do(req)
	must(t, err)
	defer resp.Body.Close()
	var out tokenResponse
	must(t, json.NewDecoder(resp.Body).Decode(&out))
	return out
}

// clientCredentials asks a token the way svcauth.TokenSource of the socle does:
// without the roles scope, the token carries no role.
func clientCredentials(t *testing.T, zitadelURL, clientID, secret, projectID string) tokenResponse {
	t.Helper()
	form := url.Values{"grant_type": {"client_credentials"},
		"scope": {"openid urn:zitadel:iam:org:project:id:" + projectID + ":aud urn:zitadel:iam:org:projects:roles"}}
	return requestToken(t, zitadelURL, form, clientID, secret)
}

// jwtProfile asks a token with the JSON key of a machine user.
func jwtProfile(t *testing.T, zitadelURL string, keyJSON []byte) tokenResponse {
	t.Helper()
	var key struct {
		KeyID  string `json:"keyId"`
		Key    string `json:"key"`
		UserID string `json:"userId"`
	}
	must(t, json.Unmarshal(keyJSON, &key))
	priv, err := jwt.ParseRSAPrivateKeyFromPEM([]byte(key.Key))
	must(t, err)
	now := time.Now()
	assertion := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.RegisteredClaims{
		Issuer: key.UserID, Subject: key.UserID, Audience: jwt.ClaimStrings{zitadelURL},
		IssuedAt: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(now.Add(time.Hour)),
	})
	assertion.Header["kid"] = key.KeyID
	signed, err := assertion.SignedString(priv)
	must(t, err)
	form := url.Values{"grant_type": {"urn:ietf:params:oauth:grant-type:jwt-bearer"}, "assertion": {signed}, "scope": {"openid"}}
	return requestToken(t, zitadelURL, form, "", "")
}

// TestE2EMachineUser creates service accounts in a real Zitadel and uses their credentials.
func TestE2EMachineUser(t *testing.T) {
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
	skip := true
	mgr, err := ctrl.NewManager(cfg, ctrl.Options{Scheme: scheme, Metrics: metricsserver.Options{BindAddress: "0"},
		Controller: config.Controller{SkipNameValidation: &skip}})
	must(t, err)
	clients := &controller.SecretClientFactory{Reader: mgr.GetAPIReader()}
	must(t, (&controller.ZitadelConnectionReconciler{Client: mgr.GetClient(), Clients: clients}).SetupWithManager(mgr))
	must(t, (&controller.ZitadelProjectReconciler{Client: mgr.GetClient(), Clients: clients}).SetupWithManager(mgr))
	must(t, (&controller.ZitadelUserGrantReconciler{Client: mgr.GetClient(), Clients: clients}).SetupWithManager(mgr))
	must(t, (&controller.ZitadelMachineUserReconciler{Client: mgr.GetClient(), APIReader: mgr.GetAPIReader(), Clients: clients}).SetupWithManager(mgr))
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

	suffix := fmt.Sprint(time.Now().UnixNano())
	username := "orders-" + suffix
	must(t, k.Create(ctx, &zv1.ZitadelProject{
		ObjectMeta: metav1.ObjectMeta{Name: "billing", Namespace: ns},
		Spec: zv1.ZitadelProjectSpec{ConnectionRef: zv1.ConnectionReference{Name: "main"}, Name: "billing-" + suffix,
			Roles: []zv1.ProjectRole{{Key: "invoices.read"}, {Key: "invoices.write"}}},
	}))
	must(t, k.Create(ctx, &zv1.ZitadelMachineUser{
		ObjectMeta: metav1.ObjectMeta{Name: "orders", Namespace: ns},
		Spec:       zv1.ZitadelMachineUserSpec{ConnectionRef: zv1.ConnectionReference{Name: "main"}, Username: username},
	}))
	must(t, k.Create(ctx, &zv1.ZitadelUserGrant{
		ObjectMeta: metav1.ObjectMeta{Name: "billing", Namespace: ns},
		Spec: zv1.ZitadelUserGrantSpec{ProjectRef: zv1.LocalObjectReference{Name: "billing"},
			Users: []zv1.GrantedUser{{Username: username, Roles: []string{"invoices.read"}}}},
	}))

	var proj zv1.ZitadelProject
	var mu zv1.ZitadelMachineUser
	eventually(t, "project", func() error {
		must(t, k.Get(ctx, client.ObjectKey{Namespace: ns, Name: "billing"}, &proj))
		return isReady(proj.Status.Conditions)
	})
	readyMachine := func(what string, check func(map[string][]byte) error) map[string][]byte {
		t.Helper()
		var data map[string][]byte
		eventually(t, what, func() error {
			must(t, k.Get(ctx, client.ObjectKey{Namespace: ns, Name: "orders"}, &mu))
			if err := isReady(mu.Status.Conditions); err != nil {
				return err
			}
			if c := meta.FindStatusCondition(mu.Status.Conditions, zv1.ConditionReady); c.ObservedGeneration != mu.Generation {
				return fmt.Errorf("generation %d not observed", mu.Generation)
			}
			var s corev1.Secret
			if err := k.Get(ctx, client.ObjectKey{Namespace: ns, Name: "orders"}, &s); err != nil {
				return err
			}
			data = s.Data
			return check(data)
		})
		return data
	}
	eventually(t, "grant", func() error {
		var g zv1.ZitadelUserGrant
		must(t, k.Get(ctx, client.ObjectKey{Namespace: ns, Name: "billing"}, &g))
		return isReady(g.Status.Conditions)
	})

	// Client credentials: a JWT for the project, with the granted role.
	data := readyMachine("machine user", func(d map[string][]byte) error {
		if len(d["CLIENT_SECRET"]) == 0 {
			return fmt.Errorf("no client secret yet")
		}
		return nil
	})
	if string(data["CLIENT_ID"]) != username || string(data["TOKEN_URL"]) != zitadelURL+"/oauth/v2/token" {
		t.Fatalf("unexpected secret keys %q %q", data["CLIENT_ID"], data["TOKEN_URL"])
	}
	var tok tokenResponse
	eventually(t, "token with role", func() error {
		tok = clientCredentials(t, zitadelURL, username, string(data["CLIENT_SECRET"]), proj.Status.ProjectID)
		if tok.AccessToken == "" {
			return fmt.Errorf("token error %q", tok.Error)
		}
		claims := jwt.MapClaims{}
		if _, _, err := jwt.NewParser().ParseUnverified(tok.AccessToken, claims); err != nil {
			return fmt.Errorf("access token is not a JWT: %w", err)
		}
		aud, _ := claims.GetAudience()
		if !slices.Contains(aud, proj.Status.ProjectID) {
			return fmt.Errorf("audience %v without project %s", aud, proj.Status.ProjectID)
		}
		// The key read by svcauth.Roles of the socle.
		roles, _ := claims["urn:zitadel:iam:org:project:"+proj.Status.ProjectID+":roles"].(map[string]any)
		if _, ok := roles["invoices.read"]; !ok || len(roles) != 1 {
			return fmt.Errorf("roles claim missing in %v", claims)
		}
		return nil
	})

	// Rotation: the previous secret stops working.
	old := string(data["CLIENT_SECRET"])
	eventually(t, "rotate", func() error {
		must(t, k.Get(ctx, client.ObjectKey{Namespace: ns, Name: "orders"}, &mu))
		mu.Annotations = map[string]string{zv1.AnnotationRotateSecret: "1"}
		return k.Update(ctx, &mu)
	})
	data = readyMachine("rotated secret", func(d map[string][]byte) error {
		if string(d["CLIENT_SECRET"]) == old {
			return fmt.Errorf("not rotated yet")
		}
		return nil
	})
	if tok := clientCredentials(t, zitadelURL, username, old, proj.Status.ProjectID); tok.AccessToken != "" {
		t.Fatal("previous client secret still works")
	}
	if tok := clientCredentials(t, zitadelURL, username, string(data["CLIENT_SECRET"]), proj.Status.ProjectID); tok.AccessToken == "" {
		t.Fatalf("new client secret refused: %q", tok.Error)
	}

	// A JSON key instead: it works, the client secret is revoked.
	secret := string(data["CLIENT_SECRET"])
	eventually(t, "switch to key", func() error {
		must(t, k.Get(ctx, client.ObjectKey{Namespace: ns, Name: "orders"}, &mu))
		mu.Spec.Credentials = zv1.MachineCredentialsKey
		return k.Update(ctx, &mu)
	})
	data = readyMachine("key", func(d map[string][]byte) error {
		if len(d["key.json"]) == 0 {
			return fmt.Errorf("no key yet")
		}
		return nil
	})
	if tok := jwtProfile(t, zitadelURL, data["key.json"]); tok.AccessToken == "" {
		t.Fatalf("JSON key refused: %q", tok.Error)
	}
	if tok := clientCredentials(t, zitadelURL, username, secret, proj.Status.ProjectID); tok.AccessToken != "" {
		t.Fatal("client secret still works after switching to a key")
	}

	// A machine user made by hand is never taken over.
	adminPAT := strings.TrimSpace(string(pat))
	handmade := "handmade-" + suffix
	adminCall(t, zitadelURL, adminPAT, http.MethodPost, "/management/v1/users/machine",
		map[string]any{"userName": handmade, "name": handmade})
	must(t, k.Create(ctx, &zv1.ZitadelMachineUser{
		ObjectMeta: metav1.ObjectMeta{Name: "thief", Namespace: ns},
		Spec:       zv1.ZitadelMachineUserSpec{ConnectionRef: zv1.ConnectionReference{Name: "main"}, Username: handmade},
	}))
	eventually(t, "conflict", func() error {
		var thief zv1.ZitadelMachineUser
		must(t, k.Get(ctx, client.ObjectKey{Namespace: ns, Name: "thief"}, &thief))
		if c := meta.FindStatusCondition(thief.Status.Conditions, zv1.ConditionReady); c == nil || c.Reason != controller.ReasonUserConflict {
			return fmt.Errorf("condition %+v", c)
		}
		return nil
	})
	if err := k.Get(ctx, client.ObjectKey{Namespace: ns, Name: "thief"}, &corev1.Secret{}); !apierrors.IsNotFound(err) {
		t.Fatalf("a Secret was written for a user made by hand: %v", err)
	}

	// Deletion removes the user from Zitadel.
	userID := mu.Status.UserID
	must(t, k.Get(ctx, client.ObjectKey{Namespace: ns, Name: "orders"}, &mu))
	must(t, k.Delete(ctx, &mu))
	z, err := zitadel.NewClient(zitadel.Config{Issuer: zitadelURL, Credentials: pat})
	must(t, err)
	eventually(t, "user deletion", func() error {
		if _, err := z.GetMachineUser(ctx, mu.Status.OrganizationID, userID); !zitadel.IsNotFound(err) {
			return fmt.Errorf("still there: %v", err)
		}
		return nil
	})
}
