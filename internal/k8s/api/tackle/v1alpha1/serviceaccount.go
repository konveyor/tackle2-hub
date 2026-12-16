/*
Copyright 2019 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package v1alpha1

import (
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ServiceAccountSpec defines the desired state of ServiceAccount.
type ServiceAccountSpec struct {
	// ID is the database ID for the seeded service account.
	// Must be in the range reserved for CR-defined service accounts.
	// IDs below 100 are reserved for those seeded by the hub and
	// IDs of 1000 and above are reserved for those created using the API.
	// The id is immutable. Changing it would declare a different
	// service account. The (new) account must be declared by a new
	// resource so that the account declared by this one is deleted.
	// +kubebuilder:validation:Maximum=999
	// +kubebuilder:validation:Minimum=100
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="id is immutable"
	ID uint `json:"id"`
	// Description of the service account.
	// +optional
	Description string `json:"description,omitempty"`
	// Roles are the names of the roles granted to the service account.
	// +optional
	Roles []string `json:"roles,omitempty"`
	// TokenSecret is the name of the Secret created (in the hub namespace)
	// to contain a generated API key token. The token is stored using the
	// TOKEN key. When not specified, neither a token nor a Secret is generated.
	// Must be a valid Secret name (DNS-1123 subdomain).
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$`
	// +optional
	TokenSecret string `json:"tokenSecret,omitempty"`
}

// ServiceAccountStatus defines the observed state of ServiceAccount.
type ServiceAccountStatus struct {
	// The most recent generation observed by the controller.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// TokenID is the id of the generated token.
	// +optional
	TokenID uint `json:"tokenId,omitempty"`
	// TokenSecret is the name of the generated Secret.
	// +optional
	TokenSecret string `json:"tokenSecret,omitempty"`
	// Resource conditions.
	Conditions []meta.Condition `json:"conditions,omitempty"`
}

// ServiceAccount defines a (hub) service account.
// The resource name is the service account name (eg: "discovery.service").
// +genclient
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +k8s:openapi-gen=true
// +kubebuilder:storageversion
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=hubsa
type ServiceAccount struct {
	meta.TypeMeta   `json:",inline"`
	meta.ObjectMeta `json:"metadata,omitempty"`
	// Spec defines the desired state of the resource.
	Spec ServiceAccountSpec `json:"spec"`
	// Status defines the observed state of the resource.
	Status ServiceAccountStatus `json:"status,omitempty"`
}

// Reconciled returns true when the resource has been reconciled.
func (r *ServiceAccount) Reconciled() (b bool) {
	return r.Generation == r.Status.ObservedGeneration
}

// Ready returns true when resource has the ready condition.
func (r *ServiceAccount) Ready() (ready bool) {
	for _, cnd := range r.Status.Conditions {
		if cnd.Type == Ready.Type && cnd.Status == meta.ConditionTrue {
			ready = true
			break
		}
	}
	return
}

// ServiceAccountList contains a list of ServiceAccount.
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
type ServiceAccountList struct {
	meta.TypeMeta `json:",inline"`
	meta.ListMeta `json:"metadata,omitempty"`
	Items         []ServiceAccount `json:"items"`
}

func init() {
	SchemeBuilder.Register(&ServiceAccount{}, &ServiceAccountList{})
}
