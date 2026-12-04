package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// GrantedUser gives a user roles on the project.
// +kubebuilder:validation:XValidation:rule="has(self.email) != has(self.username)",message="exactly one of email or username must be set"
type GrantedUser struct {
	// Email of the user (case-insensitive). Only a verified address matches: anyone
	// could otherwise register with the address of someone else and get the roles.
	// +kubebuilder:validation:MinLength=1
	// +optional
	Email string `json:"email,omitempty"`
	// Username of the user, e.g. for a service account.
	// +kubebuilder:validation:MinLength=1
	// +optional
	Username string `json:"username,omitempty"`
	// Roles are the keys of the project roles: exactly these roles are granted.
	// +kubebuilder:validation:MinItems=1
	// +listType=set
	Roles []string `json:"roles"`
}

// ZitadelUserGrantSpec defines the desired state of ZitadelUserGrant.
type ZitadelUserGrantSpec struct {
	// ProjectRef references a ZitadelProject in the same namespace. A project is
	// handled by a single ZitadelUserGrant (the oldest one).
	ProjectRef LocalObjectReference `json:"projectRef"`

	// Users of the organization of the project, with their roles. A user that does
	// not exist yet gets them once created. An existing grant of a listed user is
	// adopted. Users removed from this list lose their roles; grants of users that
	// were never listed are left untouched.
	// +listType=atomic
	// +optional
	Users []GrantedUser `json:"users,omitempty"`

	// DeletionPolicy defines what happens in Zitadel when this object is deleted:
	// Delete removes the roles of the listed users.
	// +kubebuilder:default=Delete
	// +optional
	DeletionPolicy DeletionPolicy `json:"deletionPolicy,omitempty"`
}

// ManagedUserGrant is a user grant handled by the operator.
type ManagedUserGrant struct {
	// User as listed in the spec: "email:<address>" or "username:<name>".
	User string `json:"user"`
	// UserID in Zitadel.
	UserID string `json:"userId"`
	// GrantID in Zitadel.
	GrantID string `json:"grantId"`
}

// ZitadelUserGrantStatus defines the observed state of ZitadelUserGrant.
type ZitadelUserGrantStatus struct {
	// ProjectID in Zitadel.
	// +optional
	ProjectID string `json:"projectId,omitempty"`
	// OrganizationID owning the project.
	// +optional
	OrganizationID string `json:"organizationId,omitempty"`
	// ConnectionName used for the grants (used for cleanup).
	// +optional
	ConnectionName string `json:"connectionName,omitempty"`
	// Grants handled by the operator.
	// +listType=atomic
	// +optional
	Grants []ManagedUserGrant `json:"grants,omitempty"`
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=zgrant,categories=zitadel
// +kubebuilder:printcolumn:name="Project",type=string,JSONPath=`.spec.projectRef.name`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Message",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].message`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// ZitadelUserGrant gives users roles on a project.
type ZitadelUserGrant struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ZitadelUserGrantSpec   `json:"spec,omitempty"`
	Status ZitadelUserGrantStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// ZitadelUserGrantList contains a list of ZitadelUserGrant.
type ZitadelUserGrantList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ZitadelUserGrant `json:"items"`
}

func init() {
	SchemeBuilder.Register(&ZitadelUserGrant{}, &ZitadelUserGrantList{})
}
