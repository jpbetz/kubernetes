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

package load

import (
	"fmt"
	"os"

	"k8s.io/apimachinery/pkg/runtime"
	api "k8s.io/apiserver/pkg/apis/apiserver"
	"k8s.io/apiserver/pkg/apis/apiserver/validation"
)

func LoadEtcdStorageConfigurationFromFile(file string) (*api.EtcdStorageConfiguration, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	return LoadEtcdStorageConfigurationFromData(data)
}

func LoadEtcdStorageConfigurationFromData(data []byte) (*api.EtcdStorageConfiguration, error) {
	if len(data) == 0 {
		return nil, fmt.Errorf("etcd storage configuration is empty")
	}
	decodedObj, err := runtime.Decode(codecs.UniversalDecoder(), data)
	if err != nil {
		return nil, err
	}
	cfg, ok := decodedObj.(*api.EtcdStorageConfiguration)
	if !ok {
		return nil, fmt.Errorf("expected EtcdStorageConfiguration, got %T", decodedObj)
	}
	if errs := validation.ValidateEtcdStorageConfiguration(cfg); len(errs) > 0 {
		return nil, errs.ToAggregate()
	}
	return cfg, nil
}
