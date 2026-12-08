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

package apiserver

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// +k8s:deepcopy-gen:interfaces=k8s.io/apimachinery/pkg/runtime.Object

type EtcdStorageConfiguration struct {
	metav1.TypeMeta

	DefaultPool string
	Pools       []EtcdStoragePool
	Overrides   []EtcdStorageOverride
}

type EtcdStoragePool struct {
	Name                    string
	RequireEncryption       bool
	ExcludeFromHealthChecks bool
	Etcd                    EtcdPoolConfig
}

type EtcdPoolConfig struct {
	Servers                   []string
	Prefix                    string
	TLS                       *EtcdTLSConfig
	CompactionInterval        *metav1.Duration
	HealthcheckTimeout        *metav1.Duration
	ReadycheckTimeout         *metav1.Duration
	DBMetricPollInterval      *metav1.Duration
	LeaseReuseDurationSeconds *int64
}

type EtcdTLSConfig struct {
	CAFile   string
	CertFile string
	KeyFile  string
}

type EtcdStorageOverride struct {
	Pool      string
	Resources []string
}
