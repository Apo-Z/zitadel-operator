package zitadel

import (
	"context"
	"fmt"
	"net/http"
	"strings"
)

// User is a human or machine user.
type User struct {
	ID       string
	Username string
	// Email and EmailVerified are empty for machine users.
	Email         string
	EmailVerified bool
	// Machine is true for machine users (service accounts).
	Machine bool
}

// UserGrant gives a user roles on a project.
type UserGrant struct {
	ID       string   `json:"id"`
	UserID   string   `json:"userId"`
	RoleKeys []string `json:"roleKeys"`
	State    string   `json:"state"`
}

// UserGrantInactive is the state of a deactivated grant.
const UserGrantInactive = "USER_GRANT_STATE_INACTIVE"

// userGrantPageSize is the page size used to list grants (the maximum by default).
const userGrantPageSize = 1000

// UserGrantAPI is the part of the API used to give users roles on projects.
type UserGrantAPI interface {
	// FindUsersByEmail returns the users of the organization with this address
	// (case-insensitive), verified or not.
	FindUsersByEmail(ctx context.Context, orgID, email string) ([]User, error)
	FindUsersByUsername(ctx context.Context, orgID, username string) ([]User, error)
	ListUserGrants(ctx context.Context, orgID, projectID string) ([]UserGrant, error)
	AddUserGrant(ctx context.Context, orgID, projectID, userID string, roles []string) (string, error)
	UpdateUserGrant(ctx context.Context, orgID, userID, grantID string, roles []string) error
	ReactivateUserGrant(ctx context.Context, orgID, userID, grantID string) error
	RemoveUserGrant(ctx context.Context, orgID, userID, grantID string) error
}

func (c *Client) findUsers(ctx context.Context, orgID string, query map[string]any) ([]User, error) {
	var out struct {
		Result []struct {
			ID       string `json:"id"`
			UserName string `json:"userName"`
			Human    struct {
				Email struct {
					Email           string `json:"email"`
					IsEmailVerified bool   `json:"isEmailVerified"`
				} `json:"email"`
			} `json:"human"`
			Machine *struct{} `json:"machine"`
		} `json:"result"`
	}
	in := map[string]any{"query": map[string]any{"limit": 100}, "queries": []any{query}}
	if err := c.do(ctx, http.MethodPost, "/management/v1/users/_search", orgID, in, &out); err != nil {
		return nil, err
	}
	users := make([]User, 0, len(out.Result))
	for _, u := range out.Result {
		users = append(users, User{ID: u.ID, Username: u.UserName, Email: u.Human.Email.Email,
			EmailVerified: u.Human.Email.IsEmailVerified, Machine: u.Machine != nil})
	}
	return users, nil
}

// FindUsersByEmail implements UserGrantAPI.
func (c *Client) FindUsersByEmail(ctx context.Context, orgID, email string) ([]User, error) {
	users, err := c.findUsers(ctx, orgID, map[string]any{
		"emailQuery": map[string]any{"emailAddress": email, "method": "TEXT_QUERY_METHOD_EQUALS_IGNORE_CASE"},
	})
	return filterUsers(users, func(u User) bool { return strings.EqualFold(u.Email, email) }), err
}

// FindUsersByUsername implements UserGrantAPI.
func (c *Client) FindUsersByUsername(ctx context.Context, orgID, username string) ([]User, error) {
	users, err := c.findUsers(ctx, orgID, map[string]any{
		"userNameQuery": map[string]any{"userName": username, "method": "TEXT_QUERY_METHOD_EQUALS"},
	})
	return filterUsers(users, func(u User) bool { return u.Username == username }), err
}

// filterUsers never trusts the search alone: roles are given to what it returns.
func filterUsers(users []User, keep func(User) bool) []User {
	var out []User
	for _, u := range users {
		if keep(u) {
			out = append(out, u)
		}
	}
	return out
}

// ListUserGrants lists the grants of a project.
func (c *Client) ListUserGrants(ctx context.Context, orgID, projectID string) ([]UserGrant, error) {
	var grants []UserGrant
	for {
		var out struct {
			Result []UserGrant `json:"result"`
		}
		in := map[string]any{
			"query":   map[string]any{"offset": fmt.Sprint(len(grants)), "limit": userGrantPageSize, "asc": true},
			"queries": []any{map[string]any{"projectIdQuery": map[string]any{"projectId": projectID}}},
		}
		if err := c.do(ctx, http.MethodPost, "/management/v1/users/grants/_search", orgID, in, &out); err != nil {
			return nil, err
		}
		grants = append(grants, out.Result...)
		if len(out.Result) < userGrantPageSize {
			return grants, nil
		}
	}
}

// AddUserGrant gives a user roles on a project and returns the grant ID.
func (c *Client) AddUserGrant(ctx context.Context, orgID, projectID, userID string, roles []string) (string, error) {
	var out struct {
		ID string `json:"userGrantId"`
	}
	in := map[string]any{"projectId": projectID, "roleKeys": roles}
	if err := c.do(ctx, http.MethodPost, p("/management/v1/users/%s/grants", userID), orgID, in, &out); err != nil {
		return "", err
	}
	return out.ID, nil
}

// UpdateUserGrant replaces the roles of a grant.
func (c *Client) UpdateUserGrant(ctx context.Context, orgID, userID, grantID string, roles []string) error {
	in := map[string]any{"roleKeys": roles}
	return c.do(ctx, http.MethodPut, p("/management/v1/users/%s/grants/%s", userID, grantID), orgID, in, nil)
}

// ReactivateUserGrant activates a deactivated grant.
func (c *Client) ReactivateUserGrant(ctx context.Context, orgID, userID, grantID string) error {
	return c.do(ctx, http.MethodPost, p("/management/v1/users/%s/grants/%s/_reactivate", userID, grantID), orgID, map[string]any{}, nil)
}

// RemoveUserGrant removes a grant.
func (c *Client) RemoveUserGrant(ctx context.Context, orgID, userID, grantID string) error {
	return c.do(ctx, http.MethodDelete, p("/management/v1/users/%s/grants/%s", userID, grantID), orgID, nil, nil)
}
