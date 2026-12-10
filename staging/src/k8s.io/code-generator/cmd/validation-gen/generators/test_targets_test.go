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

package generators

import (
	"bytes"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/code-generator/cmd/validation-gen/validators"
	"k8s.io/gengo/v2/generator"
	"k8s.io/gengo/v2/namer"
	"k8s.io/gengo/v2/types"
)

func TestFilterReportsDropFields(t *testing.T) {
	reports := []*report{{
		Group:   "example.k8s.io",
		Version: "v1",
		Kind:    "Widget",
		Rules: fieldRules{
			"spec.foo": {{ErrorType: "FieldValueInvalid", Origin: "immutable"}},
		},
		DropRules: fieldDropRules{
			"spec.foo": {{
				Subresource: "/",
				Options:     []validators.DropOption{{Option: "MyGate", Enabled: false}},
				Immutable:   true,
			}},
			"status.bar": {{
				Subresource: "/status",
				Options:     []validators.DropOption{{Option: "OtherGate", Enabled: false}},
			}},
		},
	}}

	allowlist := []allowlistEntry{{
		APIVersion: "example.k8s.io/v1",
		Kind:       "Widget",
		Path:       "status.bar",
		ErrorType:  "DropField",
		Origin:     "OtherGate",
		Reason:     "intentionally excluded",
	}}

	got := filterReports(reports, allowlist)
	if len(got) != 1 {
		t.Fatalf("expected 1 report, got %d", len(got))
	}
	if _, ok := got[0].DropRules["status.bar"]; ok {
		t.Fatal("expected status.bar to be filtered out by DropField allowlist entry")
	}
	if len(got[0].DropRules["spec.foo"]) != 1 {
		t.Fatalf("expected spec.foo drop rule retained, got %v", got[0].DropRules["spec.foo"])
	}
	if len(got[0].Rules["spec.foo"]) != 1 {
		t.Fatalf("expected validation rule retained when ErrorType is DropField, got %v", got[0].Rules["spec.foo"])
	}
}

func TestCollectImmutableOptionSets(t *testing.T) {
	optFn := func(name string, enabled bool, inner validators.FunctionGen) validators.FunctionGen {
		tag := "ifDisabled"
		if enabled {
			tag = "ifEnabled"
		}
		fn := validators.Function(tag, validators.DefaultFlags, types.Name{}, name, enabled, validators.WrapperFunction{Function: inner})
		return fn
	}
	immLeaf := validators.Function("immutable", validators.ShortCircuit, types.Name{}).
		WithEmits(validators.Emission{Type: field.ErrorTypeInvalid, Origin: "immutable"})
	alphaImm := immLeaf.WithStabilityLevel(validators.ValidationStabilityLevelAlpha)

	ch := &childNode{
		fieldValidations: validators.Validations{
			Functions: []validators.FunctionGen{
				optFn("SharedGate", false, immLeaf),
				optFn("AlphaGate", false, alphaImm),
			},
		},
	}

	got := collectImmutableOptionSets(ch)
	if len(got) != 1 {
		t.Fatalf("expected 1 non-alpha immutable option set, got %v", got)
	}
	if !isDropOptionSubset(got[0], []validators.DropOption{{Option: "SharedGate", Enabled: false}}) {
		t.Fatalf("expected SharedGate=false to match immutable set, got %v", got[0])
	}
	if isDropOptionSubset(got[0], []validators.DropOption{{Option: "SharedGate", Enabled: true}}) {
		t.Fatal("expected SharedGate=true not to match ifDisabled(SharedGate) immutable set")
	}
}

func TestEmitRegisterDeclaredDropFields(t *testing.T) {
	rep := &report{
		Group:   "example.k8s.io",
		Version: "v1",
		Kind:    "Widget",
		DropRules: fieldDropRules{
			"spec.foo": {{
				Subresource: "/",
				Options:     []validators.DropOption{{Option: "SharedGate", Enabled: false}},
				Immutable:   true,
			}},
		},
	}

	gen := newCoverageTestGen("example/pkg", "zz_generated.validations_coverage_test.go", []*report{rep}, false, nil)
	ctx := &generator.Context{
		Namers:   namer.NameSystems{"raw": gen.(*coverageTestGen).Namers(nil)["raw"]},
		Universe: types.Universe{},
	}
	var buf bytes.Buffer
	if err := gen.Init(ctx, &buf); err != nil {
		t.Fatalf("Init failed: %v", err)
	}
	out := buf.String()
	for _, want := range []string{
		"RegisterDeclaredDropFields(",
		`Subresource: "/"`,
		`Option: "SharedGate", Enabled: false`,
		"Immutable: true",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected generated output to contain %q, got:\n%s", want, out)
		}
	}
}
