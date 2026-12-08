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
	"k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1alpha1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	genericregistry "k8s.io/apiserver/pkg/registry/generic"
	serverstorage "k8s.io/apiserver/pkg/server/storage"
)

type StoragePoolRESTOptionsGetter interface {
	genericregistry.RESTOptionsGetter
	GetRESTOptionsForPool(pool string, resource schema.GroupResource, example runtime.Object) (genericregistry.RESTOptions, error)
	GetPendingRESTOptions(resource schema.GroupResource, example runtime.Object) (genericregistry.RESTOptions, error)
	DefaultPoolName() string
	HasPool(pool string) bool
	PoolRequiresEncryption(pool string) bool
	IsResourceEncrypted(resource schema.GroupResource) bool
	StoragePoolTracker() *serverstorage.StoragePoolTracker
}

type v1alpha1RESTOptionsGetter struct {
	delegate genericregistry.RESTOptionsGetter
}

func (g v1alpha1RESTOptionsGetter) GetRESTOptions(resource schema.GroupResource, example runtime.Object) (genericregistry.RESTOptions, error) {
	opts, err := g.delegate.GetRESTOptions(resource, example)
	if err != nil {
		return opts, err
	}
	scCopy := *opts.StorageConfig
	scCopy.Codec = Codecs.LegacyCodec(v1alpha1.SchemeGroupVersion)
	scCopy.EncodeVersioner = v1alpha1.SchemeGroupVersion
	opts.StorageConfig = &scCopy
	return opts, nil
}
