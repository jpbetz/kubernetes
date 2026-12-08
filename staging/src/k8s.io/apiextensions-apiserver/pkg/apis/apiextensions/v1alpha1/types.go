/*
Copyright 2026 The Kubernetes Authors.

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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	CustomResourceStorageBindingConditionPoolAvailable = "PoolAvailable"
	CustomResourceStorageBindingConditionApplied       = "Applied"

	PoolAvailableReasonAvailable      = "PoolAvailable"
	PoolAvailableReasonNotConfigured  = "PoolNotConfigured"
	PoolAvailableReasonConfigMismatch = "PoolConfigMismatch"

	AppliedReasonApplied            = "Applied"
	AppliedReasonAlreadyBound       = "AlreadyBound"
	AppliedReasonEncryptionRequired = "EncryptionRequired"
	AppliedReasonPoolNotAvailable   = "PoolNotAvailable"
	AppliedReasonBindingConflict    = "BindingConflict"
)

// +genclient
// +genclient:nonNamespaced
// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +k8s:prerelease-lifecycle-gen:introduced=1.38

type CustomResourceStorageBinding struct {
	metav1.TypeMeta `json:",inline"`
	// +optional
	metav1.ObjectMeta `json:"metadata,omitempty" protobuf:"bytes,1,opt,name=metadata"`

	Spec CustomResourceStorageBindingSpec `json:"spec" protobuf:"bytes,2,opt,name=spec"`
	// +optional
	Status CustomResourceStorageBindingStatus `json:"status,omitempty" protobuf:"bytes,3,opt,name=status"`
}

type CustomResourceStorageBindingSpec struct {
	Match    CustomResourceStorageMatch `json:"match" protobuf:"bytes,1,opt,name=match"`
	PoolName string                     `json:"poolName" protobuf:"bytes,2,opt,name=poolName"`
}

type CustomResourceStorageMatch struct {
	Group string `json:"group" protobuf:"bytes,1,opt,name=group"`
	// +optional
	Resource string `json:"resource,omitempty" protobuf:"bytes,2,opt,name=resource"`
}

type CustomResourceStorageBindingStatus struct {
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty" protobuf:"bytes,1,rep,name=conditions"`
}

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object
// +k8s:prerelease-lifecycle-gen:introduced=1.38

type CustomResourceStorageBindingList struct {
	metav1.TypeMeta `json:",inline"`
	// +optional
	metav1.ListMeta `json:"metadata,omitempty" protobuf:"bytes,1,opt,name=metadata"`

	Items []CustomResourceStorageBinding `json:"items" protobuf:"bytes,2,rep,name=items"`
}
