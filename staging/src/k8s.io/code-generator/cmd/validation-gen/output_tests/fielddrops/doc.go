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

// Package fielddrops is the genFeatureGate generator fixture for field dropping.
// It exercises the emitted drop, in-use, and registration code over a range of
// shapes: a direct pointer leaf, a value-typed (string) leaf, the same gate
// reached through two sub-types (multi-leaf in-use), and a status-scope leaf.
// Generated code is gate-agnostic (it conditions on op.HasOption(gate-name)), so
// the test drives it by populating operation options directly.
//
// +k8s:validation-gen=TypesWithField=TypeMeta
// +k8s:validation-gen-scheme-registry=k8s.io/code-generator/cmd/validation-gen/testscheme.Scheme
// +k8s:validation-gen-nolint
package fielddrops

import "k8s.io/code-generator/cmd/validation-gen/testscheme"

var localSchemeBuilder = testscheme.New()
