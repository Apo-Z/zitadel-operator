package zitadel

import (
	"context"
	"net/http"
)

// MachineUser is a machine user (service account).
type MachineUser struct {
	ID       string
	Username string
	MachineUserSettings
}

// MachineUserSettings are the mutable settings of a machine user. AccessTokenType
// uses the API names (ACCESS_TOKEN_TYPE_BEARER, ACCESS_TOKEN_TYPE_JWT).
type MachineUserSettings struct {
	Name            string `json:"name"`
	Description     string `json:"description"`
	AccessTokenType string `json:"accessTokenType"`
}

// MachineSecret is a client secret generated for a machine user.
type MachineSecret struct {
	ClientID     string `json:"clientId"`
	ClientSecret string `json:"clientSecret"`
}

// MachineUserAPI is the part of the API used to manage machine users.
type MachineUserAPI interface {
	// GetMachineUser returns a not found error if the user does not exist or is
	// not a machine user.
	GetMachineUser(ctx context.Context, orgID, userID string) (*MachineUser, error)
	CreateMachineUser(ctx context.Context, orgID, username string, settings MachineUserSettings) (string, error)
	UpdateMachineUser(ctx context.Context, orgID, userID string, settings MachineUserSettings) error
	RenameUser(ctx context.Context, orgID, userID, username string) error
	DeleteUser(ctx context.Context, orgID, userID string) error

	GenerateMachineSecret(ctx context.Context, orgID, userID string) (*MachineSecret, error)
	RemoveMachineSecret(ctx context.Context, orgID, userID string) error
	AddMachineKey(ctx context.Context, orgID, userID string) (*AppKey, error)
	RemoveMachineKey(ctx context.Context, orgID, userID, keyID string) error

	// GetUserMetadata returns "" when the key is not set.
	GetUserMetadata(ctx context.Context, orgID, userID, key string) (string, error)
	SetUserMetadata(ctx context.Context, orgID, userID, key, value string) error
}

// GetMachineUser implements MachineUserAPI.
func (c *Client) GetMachineUser(ctx context.Context, orgID, userID string) (*MachineUser, error) {
	var out struct {
		User struct {
			ID       string               `json:"id"`
			UserName string               `json:"userName"`
			Machine  *MachineUserSettings `json:"machine"`
		} `json:"user"`
	}
	if err := c.do(ctx, http.MethodGet, p("/management/v1/users/%s", userID), orgID, nil, &out); err != nil {
		return nil, err
	}
	if out.User.Machine == nil {
		return nil, &Error{HTTPStatus: http.StatusNotFound, Code: codeNotFound, Message: "not a machine user"}
	}
	return &MachineUser{ID: out.User.ID, Username: out.User.UserName, MachineUserSettings: *out.User.Machine}, nil
}

// CreateMachineUser creates a machine user and returns its ID.
func (c *Client) CreateMachineUser(ctx context.Context, orgID, username string, s MachineUserSettings) (string, error) {
	var out struct {
		UserID string `json:"userId"`
	}
	in := map[string]any{"userName": username, "name": s.Name, "description": s.Description, "accessTokenType": s.AccessTokenType}
	if err := c.do(ctx, http.MethodPost, "/management/v1/users/machine", orgID, in, &out); err != nil {
		return "", err
	}
	return out.UserID, nil
}

// UpdateMachineUser replaces the settings of a machine user.
func (c *Client) UpdateMachineUser(ctx context.Context, orgID, userID string, s MachineUserSettings) error {
	return c.do(ctx, http.MethodPut, p("/management/v1/users/%s/machine", userID), orgID, s, nil)
}

// RenameUser changes the username of a user.
func (c *Client) RenameUser(ctx context.Context, orgID, userID, username string) error {
	return c.do(ctx, http.MethodPut, p("/management/v1/users/%s/username", userID), orgID, map[string]any{"userName": username}, nil)
}

// DeleteUser deletes a user.
func (c *Client) DeleteUser(ctx context.Context, orgID, userID string) error {
	return c.do(ctx, http.MethodDelete, p("/management/v1/users/%s", userID), orgID, nil, nil)
}

// GenerateMachineSecret generates a new client secret; the previous one stops working.
func (c *Client) GenerateMachineSecret(ctx context.Context, orgID, userID string) (*MachineSecret, error) {
	var out MachineSecret
	if err := c.do(ctx, http.MethodPut, p("/management/v1/users/%s/secret", userID), orgID, map[string]any{}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RemoveMachineSecret removes the client secret of a machine user.
func (c *Client) RemoveMachineSecret(ctx context.Context, orgID, userID string) error {
	return c.do(ctx, http.MethodDelete, p("/management/v1/users/%s/secret", userID), orgID, nil, nil)
}

// AddMachineKey generates a JSON key for a machine user.
func (c *Client) AddMachineKey(ctx context.Context, orgID, userID string) (*AppKey, error) {
	var out struct {
		ID         string `json:"keyId"`
		KeyDetails []byte `json:"keyDetails"`
	}
	in := map[string]any{"type": "KEY_TYPE_JSON"}
	if err := c.do(ctx, http.MethodPost, p("/management/v1/users/%s/keys", userID), orgID, in, &out); err != nil {
		return nil, err
	}
	return &AppKey{ID: out.ID, JSON: out.KeyDetails}, nil
}

// RemoveMachineKey deletes a key of a machine user.
func (c *Client) RemoveMachineKey(ctx context.Context, orgID, userID, keyID string) error {
	return c.do(ctx, http.MethodDelete, p("/management/v1/users/%s/keys/%s", userID, keyID), orgID, nil, nil)
}

// GetUserMetadata implements MachineUserAPI.
func (c *Client) GetUserMetadata(ctx context.Context, orgID, userID, key string) (string, error) {
	var out struct {
		Metadata struct {
			Value []byte `json:"value"`
		} `json:"metadata"`
	}
	err := c.do(ctx, http.MethodGet, p("/management/v1/users/%s/metadata/%s", userID, key), orgID, nil, &out)
	if IsNotFound(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return string(out.Metadata.Value), nil
}

// SetUserMetadata sets a metadata key of a user.
func (c *Client) SetUserMetadata(ctx context.Context, orgID, userID, key, value string) error {
	return c.do(ctx, http.MethodPost, p("/management/v1/users/%s/metadata/%s", userID, key), orgID,
		map[string]any{"value": []byte(value)}, nil)
}
