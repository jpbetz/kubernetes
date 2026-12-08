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

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

type EtcdStorageConfiguration struct {
	metav1.TypeMeta `json:",inline"`

	DefaultPool string            `json:"defaultPool"`
	Pools       []EtcdStoragePool `json:"pools"`
	// +optional
	Overrides []EtcdStorageOverride `json:"overrides,omitempty"`
}

type EtcdStoragePool struct {
	Name string `json:"name"`
	// +optional
	RequireEncryption bool `json:"requireEncryption,omitempty"`
	// +optional
	ExcludeFromHealthChecks bool           `json:"excludeFromHealthChecks,omitempty"`
	Etcd                    EtcdPoolConfig `json:"etcd"`
}

type EtcdPoolConfig struct {
	Servers []string `json:"servers"`
	// +optional
	Prefix string `json:"prefix,omitempty"`
	// +optional
	TLS *EtcdTLSConfig `json:"tls,omitempty"`
	// +optional
	CompactionInterval *metav1.Duration `json:"compactionInterval,omitempty"`
	// +optional
	HealthcheckTimeout *metav1.Duration `json:"healthcheckTimeout,omitempty"`
	// +optional
	ReadycheckTimeout *metav1.Duration `json:"readycheckTimeout,omitempty"`
	// +optional
	DBMetricPollInterval *metav1.Duration `json:"dbMetricPollInterval,omitempty"`
	// +optional
	LeaseReuseDurationSeconds *int64 `json:"leaseReuseDurationSeconds,omitempty"`
}

type EtcdTLSConfig struct {
	// +optional
	CAFile string `json:"caFile,omitempty"`
	// +optional
	CertFile string `json:"certFile,omitempty"`
	// +optional
	KeyFile string `json:"keyFile,omitempty"`
}

type EtcdStorageOverride struct {
	Pool      string   `json:"pool"`
	Resources []string `json:"resources"`
}
