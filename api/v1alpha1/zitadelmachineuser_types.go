package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// AccessTokenType is the type of the access tokens issued to a machine user.
// +kubebuilder:validation:Enum=JWT;Bearer
type AccessTokenType string

// Access token types.
const (
	AccessTokenTypeJWT    AccessTokenType = "JWT"
	AccessTokenTypeBearer AccessTokenType = "Bearer"
)

// MachineCredentials is the kind of credentials generated for a machine user.
// +kubebuilder:validation:Enum=ClientSecret;Key
type MachineCredentials string

// Machine user credentials.
const (
	// MachineCredentialsClientSecret is a client secret (client_credentials grant).
	MachineCredentialsClientSecret MachineCredentials = "ClientSecret"
	// MachineCredentialsKey is a JSON key (JWT profile grant).
	MachineCredentialsKey MachineCredentials = "Key"
)

// MachineUserSecretSpec configures the Secret generated for the machine user.
type MachineUserSecretSpec struct {
	// Name of the Secret, created in the namespace of the ZitadelMachineUser.
	// Defaults to metadata.name of the ZitadelMachineUser.
	// +optional
	Name string `json:"name,omitempty"`

	// Template maps Secret keys to Go templates. Available fields:
	// .ClientID .ClientSecret .KeyJSON .Issuer .TokenURL .UserID .Username .OrganizationID.
	// When empty the default keys are used: CLIENT_ID, CLIENT_SECRET (or key.json),
	// ISSUER, TOKEN_URL, USER_ID, USERNAME and ORGANIZATION_ID.
	// +optional
	Template map[string]string `json:"template,omitempty"`

	// Labels added to the Secret.
	// +optional
	Labels map[string]string `json:"labels,omitempty"`
	// Annotations added to the Secret (e.g. reloader annotations).
	// +optional
	Annotations map[string]string `json:"annotations,omitempty"`
}

// ZitadelMachineUserSpec defines the desired state of ZitadelMachineUser.
type ZitadelMachineUserSpec struct {
	// ConnectionRef references the ZitadelConnection to use.
	ConnectionRef ConnectionReference `json:"connectionRef"`

	// OrganizationID overrides the organization of the connection.
	// +optional
	OrganizationID string `json:"organizationId,omitempty"`

	// Username of the machine user, also its client ID. Defaults to metadata.name.
	// An existing user with this name is only adopted if it was created for this
	// object (same namespace and name): a user made by hand or for another object
	// is never taken over.
	// +kubebuilder:validation:MinLength=1
	// +optional
	Username string `json:"username,omitempty"`

	// Name displayed in Zitadel. Defaults to the username.
	// +optional
	Name string `json:"name,omitempty"`

	// Description of the machine user.
	// +optional
	Description string `json:"description,omitempty"`

	// AccessTokenType of the tokens issued to the user. JWT tokens can be verified
	// without calling Zitadel.
	// +kubebuilder:default=JWT
	// +optional
	AccessTokenType AccessTokenType `json:"accessTokenType,omitempty"`

	// Credentials generated for the user and written to the Secret: a client
	// secret (client_credentials grant) or a JSON key (JWT profile grant).
	// +kubebuilder:default=ClientSecret
	// +optional
	Credentials MachineCredentials `json:"credentials,omitempty"`

	// Secret configures the generated Secret.
	// +optional
	Secret MachineUserSecretSpec `json:"secret,omitempty"`

	// DeletionPolicy defines what happens in Zitadel when this object is deleted.
	// +kubebuilder:default=Delete
	// +optional
	DeletionPolicy DeletionPolicy `json:"deletionPolicy,omitempty"`
}

// ZitadelMachineUserStatus defines the observed state of ZitadelMachineUser.
type ZitadelMachineUserStatus struct {
	// UserID in Zitadel.
	// +optional
	UserID string `json:"userId,omitempty"`
	// OrganizationID of the user.
	// +optional
	OrganizationID string `json:"organizationId,omitempty"`
	// ConnectionName used for the user (used for cleanup).
	// +optional
	ConnectionName string `json:"connectionName,omitempty"`
	// Credentials currently issued.
	// +optional
	Credentials MachineCredentials `json:"credentials,omitempty"`
	// KeyID of the current key (credentials Key).
	// +optional
	KeyID string `json:"keyId,omitempty"`
	// SecretName of the generated Secret.
	// +optional
	SecretName string `json:"secretName,omitempty"`
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=zmachine,categories=zitadel
// +kubebuilder:printcolumn:name="User ID",type=string,JSONPath=`.status.userId`
// +kubebuilder:printcolumn:name="Secret",type=string,JSONPath=`.status.secretName`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// ZitadelMachineUser is a service account of Zitadel (machine user) whose
// credentials are written to a Secret. Give it roles with a ZitadelUserGrant
// (by username) in the namespace of the project.
type ZitadelMachineUser struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ZitadelMachineUserSpec   `json:"spec,omitempty"`
	Status ZitadelMachineUserStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// ZitadelMachineUserList contains a list of ZitadelMachineUser.
type ZitadelMachineUserList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ZitadelMachineUser `json:"items"`
}

func init() {
	SchemeBuilder.Register(&ZitadelMachineUser{}, &ZitadelMachineUserList{})
}
