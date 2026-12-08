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

package options

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/pflag"

	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/runtime/serializer"
	genericfeatures "k8s.io/apiserver/pkg/features"
	"k8s.io/apiserver/pkg/server"
	serverstorage "k8s.io/apiserver/pkg/server/storage"
	"k8s.io/apiserver/pkg/storage/storagebackend"
	storagevalue "k8s.io/apiserver/pkg/storage/value"
	"k8s.io/apiserver/pkg/storage/value/encrypt/identity"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	featuregatetesting "k8s.io/component-base/featuregate/testing"
)

func writeTempConfig(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "etcd-storage-config.yaml")
	if err := os.WriteFile(p, []byte(content), 0600); err != nil {
		t.Fatalf("failed to write temp config: %v", err)
	}
	return p
}

const validStorageConfigYAML = `apiVersion: apiserver.config.k8s.io/v1alpha1
kind: EtcdStorageConfiguration
defaultPool: default
pools:
  - name: default
    etcd:
      servers: ["http://127.0.0.1:2379"]
      prefix: /registry
  - name: ephemeral
    requireEncryption: false
    excludeFromHealthChecks: true
    etcd:
      servers: ["http://127.0.0.1:2389"]
      prefix: /ephemeral
      compactionInterval: 10m
      healthcheckTimeout: 3s
      readycheckTimeout: 4s
      dbMetricPollInterval: 1m
      leaseReuseDurationSeconds: 30
overrides:
  - pool: ephemeral
    resources: ["/events", "events.k8s.io/events"]
`

func TestEtcdStorageConfigLoadAndComplete(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, genericfeatures.CustomResourceStoragePools, true)

	cfgPath := writeTempConfig(t, validStorageConfigYAML)
	opts := NewEtcdOptions(storagebackend.NewDefaultConfig("/registry", nil))
	fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
	opts.AddFlags(fs)
	if err := fs.Parse([]string{
		"--etcd-storage-config=" + cfgPath,
		"--storage-media-type=application/json",
		"--etcd-count-metric-poll-period=2m",
	}); err != nil {
		t.Fatalf("unexpected parse error: %v", err)
	}

	if errs := opts.Validate(); len(errs) != 0 {
		t.Fatalf("unexpected validation errors: %v", errs)
	}
	if err := opts.Complete(); err != nil {
		t.Fatalf("unexpected Complete error: %v", err)
	}

	if opts.DefaultPoolName != "default" {
		t.Fatalf("expected default pool 'default', got %q", opts.DefaultPoolName)
	}
	if len(opts.StoragePools) != 2 {
		t.Fatalf("expected 2 pools, got %d", len(opts.StoragePools))
	}
	if opts.StorageConfig.PoolName != "default" || opts.StorageConfig.Prefix != "/registry" {
		t.Fatalf("unexpected default StorageConfig: %+v", opts.StorageConfig)
	}
	eph := opts.StoragePools["ephemeral"]
	if !eph.ExcludeFromHealthChecks || eph.StorageConfig.Prefix != "/ephemeral" ||
		eph.StorageConfig.CompactionInterval != 10*time.Minute ||
		eph.StorageConfig.HealthcheckTimeout != 3*time.Second ||
		eph.StorageConfig.ReadycheckTimeout != 4*time.Second ||
		eph.StorageConfig.DBMetricPollInterval != time.Minute ||
		eph.StorageConfig.LeaseManagerConfig.ReuseDurationSeconds != 30 {
		t.Fatalf("unexpected ephemeral pool config: %+v", eph)
	}
	if opts.PoolOverrides[schema.GroupResource{Resource: "events"}] != "ephemeral" ||
		opts.PoolOverrides[schema.GroupResource{Group: "events.k8s.io", Resource: "events"}] != "ephemeral" {
		t.Fatalf("unexpected pool overrides: %+v", opts.PoolOverrides)
	}
}

func TestEtcdStorageConfigFeatureGateDisabled(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, genericfeatures.CustomResourceStoragePools, false)

	cfgPath := writeTempConfig(t, validStorageConfigYAML)
	opts := NewEtcdOptions(storagebackend.NewDefaultConfig("/registry", nil))
	opts.EtcdStorageConfigFile = cfgPath

	errs := opts.Validate()
	if len(errs) == 0 || !strings.Contains(errs[0].Error(), "CustomResourceStoragePools") {
		t.Fatalf("expected feature gate error, got: %v", errs)
	}
}

func TestEtcdStorageConfigConflictingFlags(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, genericfeatures.CustomResourceStoragePools, true)
	cfgPath := writeTempConfig(t, validStorageConfigYAML)

	cases := []struct {
		flag string
	}{
		{"--etcd-servers=http://127.0.0.1:2379"},
		{"--etcd-servers-overrides=/events#http://127.0.0.1:2389"},
		{"--etcd-prefix=/registry"},
		{"--etcd-keyfile=/tmp/key"},
		{"--etcd-certfile=/tmp/cert"},
		{"--etcd-cafile=/tmp/ca"},
		{"--etcd-compaction-interval=5m"},
		{"--etcd-healthcheck-timeout=2s"},
		{"--etcd-readycheck-timeout=2s"},
		{"--etcd-db-metric-poll-interval=30s"},
		{"--storage-backend=etcd3"},
		{"--lease-reuse-duration-seconds=60"},
	}

	for _, tc := range cases {
		t.Run(tc.flag, func(t *testing.T) {
			opts := NewEtcdOptions(storagebackend.NewDefaultConfig("/registry", nil))
			fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
			opts.AddFlags(fs)
			if err := fs.Parse([]string{"--etcd-storage-config=" + cfgPath, tc.flag}); err != nil {
				t.Fatalf("parse error: %v", err)
			}
			errs := opts.Validate()
			if len(errs) == 0 {
				t.Fatalf("expected conflict error for %s", tc.flag)
			}
			flagName := strings.Split(strings.TrimPrefix(tc.flag, "--"), "=")[0]
			found := false
			for _, err := range errs {
				if strings.Contains(err.Error(), "--"+flagName) {
					found = true
				}
			}
			if !found {
				t.Fatalf("expected error mentioning --%s, got %v", flagName, errs)
			}
		})
	}
}

func TestEtcdStorageConfigValidationErrors(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, genericfeatures.CustomResourceStoragePools, true)

	cases := []struct {
		name    string
		yaml    string
		wantErr string
	}{
		{
			name: "missing pools",
			yaml: `apiVersion: apiserver.config.k8s.io/v1alpha1
kind: EtcdStorageConfiguration
defaultPool: default
pools: []
`,
			wantErr: "at least one pool",
		},
		{
			name: "unknown default pool",
			yaml: `apiVersion: apiserver.config.k8s.io/v1alpha1
kind: EtcdStorageConfiguration
defaultPool: missing
pools:
  - name: default
    etcd:
      servers: ["http://127.0.0.1:2379"]
`,
			wantErr: "defaultPool",
		},
		{
			name: "duplicate pool name",
			yaml: `apiVersion: apiserver.config.k8s.io/v1alpha1
kind: EtcdStorageConfiguration
defaultPool: default
pools:
  - name: default
    etcd:
      servers: ["http://127.0.0.1:2379"]
  - name: default
    etcd:
      servers: ["http://127.0.0.1:2389"]
`,
			wantErr: "Duplicate value",
		},
		{
			name: "mismatched tls cert and key",
			yaml: `apiVersion: apiserver.config.k8s.io/v1alpha1
kind: EtcdStorageConfiguration
defaultPool: default
pools:
  - name: default
    etcd:
      servers: ["https://127.0.0.1:2379"]
      tls:
        certFile: /tmp/cert
`,
			wantErr: "certFile and keyFile",
		},
		{
			name: "override unknown pool",
			yaml: `apiVersion: apiserver.config.k8s.io/v1alpha1
kind: EtcdStorageConfiguration
defaultPool: default
pools:
  - name: default
    etcd:
      servers: ["http://127.0.0.1:2379"]
overrides:
  - pool: nope
    resources: ["/events"]
`,
			wantErr: "must reference a configured pool",
		},
		{
			name: "duplicate override resource",
			yaml: `apiVersion: apiserver.config.k8s.io/v1alpha1
kind: EtcdStorageConfiguration
defaultPool: default
pools:
  - name: default
    etcd:
      servers: ["http://127.0.0.1:2379"]
overrides:
  - pool: default
    resources: ["/events", "/events"]
`,
			wantErr: "Duplicate value",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfgPath := writeTempConfig(t, tc.yaml)
			opts := NewEtcdOptions(storagebackend.NewDefaultConfig("/registry", nil))
			opts.EtcdStorageConfigFile = cfgPath
			errs := opts.Validate()
			if len(errs) == 0 || !strings.Contains(errs[0].Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got %v", tc.wantErr, errs)
			}
		})
	}
}

func TestStoragePoolHealthEndpointsExclusion(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, genericfeatures.CustomResourceStoragePools, true)

	cfgPath := writeTempConfig(t, validStorageConfigYAML)
	opts := NewEtcdOptions(storagebackend.NewDefaultConfig("/registry", nil))
	opts.EtcdStorageConfigFile = cfgPath
	if err := opts.Complete(); err != nil {
		t.Fatalf("Complete failed: %v", err)
	}

	c := server.NewConfig(serializer.CodecFactory{})
	if err := opts.addEtcdHealthEndpoint(c); err != nil {
		t.Fatalf("addEtcdHealthEndpoint failed: %v", err)
	}

	healthNames := map[string]bool{}
	for _, hc := range c.HealthzChecks {
		healthNames[hc.Name()] = true
	}
	readyNames := map[string]bool{}
	for _, rc := range c.ReadyzChecks {
		readyNames[rc.Name()] = true
	}

	if !healthNames["etcd"] || !readyNames["etcd-readiness"] {
		t.Fatalf("expected default pool health/ready checks, got health=%v ready=%v", healthNames, readyNames)
	}
	if healthNames["etcd-pool-ephemeral"] || readyNames["etcd-pool-readiness-ephemeral"] {
		t.Fatalf("expected excluded pool to be omitted from health/ready checks, got health=%v ready=%v", healthNames, readyNames)
	}
}

type fakeEncryptTransformer struct{}

func (fakeEncryptTransformer) TransformFromStorage(ctx context.Context, data []byte, dataCtx storagevalue.Context) ([]byte, bool, error) {
	return data, false, nil
}
func (fakeEncryptTransformer) TransformToStorage(ctx context.Context, data []byte, dataCtx storagevalue.Context) ([]byte, error) {
	return data, nil
}

type fakeResourceTransformers map[schema.GroupResource]storagevalue.Transformer

func (f fakeResourceTransformers) TransformerForResource(resource schema.GroupResource) storagevalue.Transformer {
	if t, ok := f[resource]; ok {
		return t
	}
	return identity.NewEncryptCheckTransformer()
}

func TestStoragePoolRequireEncryption(t *testing.T) {
	opts := NewEtcdOptions(storagebackend.NewDefaultConfig("/registry", nil))
	opts.DefaultPoolName = "default"
	opts.StoragePools = map[string]serverstorage.StoragePool{
		"default": {Name: "default"},
		"secure":  {Name: "secure", RequireEncryption: true},
	}
	opts.PoolOverrides = map[schema.GroupResource]string{
		{Resource: "secrets"}: "secure",
	}

	if err := opts.validatePoolEncryptionRequirements(nil); err == nil {
		t.Fatalf("expected error when no encryption is configured for secure pool override")
	}

	unencrypted := fakeResourceTransformers{}
	if err := opts.validatePoolEncryptionRequirements(unencrypted); err == nil {
		t.Fatalf("expected error when identity transformer is used for secure pool override")
	}

	encrypted := fakeResourceTransformers{
		{Resource: "secrets"}: fakeEncryptTransformer{},
	}
	if err := opts.validatePoolEncryptionRequirements(encrypted); err != nil {
		t.Fatalf("unexpected error when resource is encrypted: %v", err)
	}
}

func TestValidateCohabitatingPools(t *testing.T) {
	defaultPool := serverstorage.StoragePool{
		Name:          "default",
		StorageConfig: storagebackend.Config{Prefix: "/registry", PoolName: "default"},
	}
	ephemeralPool := serverstorage.StoragePool{
		Name:          "ephemeral",
		StorageConfig: storagebackend.Config{Prefix: "/ephemeral", PoolName: "ephemeral"},
	}

	sf := serverstorage.NewDefaultStorageFactory(defaultPool.StorageConfig, "", nil, nil, nil, nil)
	sf.AddCohabitatingResources(
		schema.GroupResource{Resource: "events"},
		schema.GroupResource{Group: "events.k8s.io", Resource: "events"},
	)
	sf.SetStoragePool(schema.GroupResource{Resource: "events"}, ephemeralPool)
	if err := sf.ValidateCohabitatingPools(); err == nil {
		t.Fatalf("expected error when cohabitating resources use different pools")
	}

	sf.SetStoragePool(schema.GroupResource{Group: "events.k8s.io", Resource: "events"}, ephemeralPool)
	if err := sf.ValidateCohabitatingPools(); err != nil {
		t.Fatalf("unexpected error when cohabitating resources share the same pool: %v", err)
	}
}
