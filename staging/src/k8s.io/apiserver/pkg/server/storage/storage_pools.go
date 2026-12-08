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

package storage

import (
	"context"
	"encoding/json"
	"strconv"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/apiserver/pkg/storage/storagebackend"
	storagefactory "k8s.io/apiserver/pkg/storage/storagebackend/factory"
)

const AnnotationStoragePools = "apiserver.kubernetes.io/storage-pools"

type StoragePool struct {
	Name                    string
	StorageConfig           storagebackend.Config
	RequireEncryption       bool
	ExcludeFromHealthChecks bool
}

type PublishedStoragePool struct {
	Prefix    string `json:"prefix"`
	ClusterID string `json:"clusterID,omitempty"`
	Default   bool   `json:"default,omitempty"`
}

type StoragePoolTracker struct {
	defaultPool string
	pools       map[string]StoragePool

	mu         sync.RWMutex
	clusterIDs map[string]string
}

func NewStoragePoolTracker(defaultPool string, pools map[string]StoragePool) *StoragePoolTracker {
	copied := make(map[string]StoragePool, len(pools))
	for k, v := range pools {
		copied[k] = v
	}
	return &StoragePoolTracker{
		defaultPool: defaultPool,
		pools:       copied,
		clusterIDs:  make(map[string]string, len(pools)),
	}
}

func (t *StoragePoolTracker) RefreshOnce(ctx context.Context) bool {
	if t == nil || len(t.pools) == 0 {
		return true
	}
	allResolved := true
	for name, pool := range t.pools {
		t.mu.RLock()
		_, ok := t.clusterIDs[name]
		t.mu.RUnlock()
		if ok {
			continue
		}
		probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		id, err := storagefactory.GetClusterID(probeCtx, pool.StorageConfig)
		cancel()
		if err != nil {
			allResolved = false
			continue
		}
		t.mu.Lock()
		t.clusterIDs[name] = strconv.FormatUint(id, 10)
		t.mu.Unlock()
	}
	return allResolved
}

func (t *StoragePoolTracker) Start(stopCh <-chan struct{}) {
	if t == nil || len(t.pools) == 0 {
		return
	}
	ctx := wait.ContextForChannel(stopCh)
	go wait.UntilWithContext(ctx, func(ctx context.Context) {
		t.RefreshOnce(ctx)
	}, 2*time.Second)
}

func (t *StoragePoolTracker) PublishedPools() map[string]PublishedStoragePool {
	if t == nil || len(t.pools) == 0 {
		return nil
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	out := make(map[string]PublishedStoragePool, len(t.pools))
	for name, pool := range t.pools {
		out[name] = PublishedStoragePool{
			Prefix:    pool.StorageConfig.Prefix,
			ClusterID: t.clusterIDs[name],
			Default:   name == t.defaultPool,
		}
	}
	return out
}

func (t *StoragePoolTracker) PublishedPoolsAnnotation(ctx context.Context) (string, error) {
	if t == nil || len(t.pools) == 0 {
		return "", nil
	}
	t.RefreshOnce(ctx)
	data, err := json.Marshal(t.PublishedPools())
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func ParsePublishedStoragePools(raw string) (map[string]PublishedStoragePool, error) {
	if raw == "" {
		return nil, nil
	}
	var pools map[string]PublishedStoragePool
	if err := json.Unmarshal([]byte(raw), &pools); err != nil {
		return nil, err
	}
	return pools, nil
}
