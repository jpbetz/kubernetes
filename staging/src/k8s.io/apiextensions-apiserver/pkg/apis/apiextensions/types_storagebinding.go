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

package apiextensions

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

type CustomResourceStorageBinding struct {
	metav1.TypeMeta
	metav1.ObjectMeta

	Spec   CustomResourceStorageBindingSpec
	Status CustomResourceStorageBindingStatus
}

type CustomResourceStorageBindingSpec struct {
	Match    CustomResourceStorageMatch
	PoolName string
}

type CustomResourceStorageMatch struct {
	Group    string
	Resource string
}

type CustomResourceStorageBindingStatus struct {
	Conditions []metav1.Condition
}

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

type CustomResourceStorageBindingList struct {
	metav1.TypeMeta
	metav1.ListMeta

	Items []CustomResourceStorageBinding
}
