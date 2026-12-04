package zitadel

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestUserGrantRequests(t *testing.T) {
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if r.Header.Get("x-zitadel-orgid") != "o1" {
			t.Errorf("%s: bad organization %q", r.URL.Path, r.Header.Get("x-zitadel-orgid"))
		}
		calls = append(calls, r.Method+" "+r.URL.Path+" "+string(b))
		switch r.URL.Path {
		case "/management/v1/users/_search":
			// More than asked for: the client must filter.
			_, _ = w.Write([]byte(`{"result":[
				{"id":"u1","userName":"alice","human":{"email":{"email":"Alice@example.com","isEmailVerified":true}}},
				{"id":"u2","userName":"alice2","human":{"email":{"email":"notalice@example.com"}}},
				{"id":"u3","userName":"bot","machine":{"name":"bot"}}]}`))
		case "/management/v1/users/grants/_search":
			var in struct{ Query struct{ Offset string } }
			_ = json.Unmarshal(b, &in)
			n := userGrantPageSize
			if in.Query.Offset != "0" {
				n = 2
			}
			var grants []UserGrant
			for i := range n {
				grants = append(grants, UserGrant{ID: fmt.Sprintf("g%s-%d", in.Query.Offset, i), UserID: "u", RoleKeys: []string{"admin"}})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"result": grants})
		default:
			_, _ = w.Write([]byte(`{"userGrantId":"g1"}`))
		}
	}))
	defer srv.Close()
	c, err := NewClient(Config{Issuer: srv.URL, Credentials: []byte("pat")})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	users, err := c.FindUsersByEmail(ctx, "o1", "alice@EXAMPLE.com")
	if err != nil || len(users) != 1 || users[0] != (User{ID: "u1", Username: "alice", Email: "Alice@example.com", EmailVerified: true}) {
		t.Fatalf("FindUsersByEmail: %+v %v", users, err)
	}
	users, err = c.FindUsersByUsername(ctx, "o1", "bot")
	if err != nil || len(users) != 1 || users[0].ID != "u3" {
		t.Fatalf("FindUsersByUsername: %+v %v", users, err)
	}
	grants, err := c.ListUserGrants(ctx, "o1", "p1")
	if err != nil || len(grants) != userGrantPageSize+2 {
		t.Fatalf("ListUserGrants: %d %v", len(grants), err)
	}
	if id, err := c.AddUserGrant(ctx, "o1", "p1", "u1", []string{"admin"}); err != nil || id != "g1" {
		t.Fatalf("AddUserGrant: %v %v", id, err)
	}
	for _, err := range []error{
		c.UpdateUserGrant(ctx, "o1", "u1", "g1", []string{"user"}),
		c.ReactivateUserGrant(ctx, "o1", "u1", "g1"),
		c.RemoveUserGrant(ctx, "o1", "u1", "g1"),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	got := strings.Join(calls[len(calls)-4:], "\n")
	want := `POST /management/v1/users/u1/grants {"projectId":"p1","roleKeys":["admin"]}
PUT /management/v1/users/u1/grants/g1 {"roleKeys":["user"]}
POST /management/v1/users/u1/grants/g1/_reactivate {}
DELETE /management/v1/users/u1/grants/g1 `
	if got != want {
		t.Fatalf("unexpected requests:\n%s", got)
	}
}
