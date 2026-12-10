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

package coverage

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/api/operation"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

func resetDropCoverageForTest() {
	rulesMu.Lock()
	defer rulesMu.Unlock()
	declaredDropFields = map[dropRuleKey]declaredDropMeta{}
	observedDropFields = map[dropRuleKey]sets.Set[DropFieldOutcome]{}
}

type sampleEmbedded struct {
	Promoted *string `json:"promoted,omitempty"`
}

type sampleItem struct {
	Name  string  `json:"name"`
	Extra *string `json:"extra,omitempty"`
}

type sampleSpec struct {
	sampleEmbedded
	Feature *string               `json:"feature,omitempty"`
	Items   []sampleItem          `json:"items,omitempty"`
	Named   map[string]sampleItem `json:"named,omitempty"`
}

type sampleStatus struct {
	Feature *string `json:"feature,omitempty"`
}

type sampleObj struct {
	Spec   sampleSpec
	Status sampleStatus
}

func TestDropFieldCoverageLifecycle(t *testing.T) {
	resetDropCoverageForTest()
	t.Cleanup(resetDropCoverageForTest)

	gvk := schema.GroupVersionKind{Group: "example.k8s.io", Version: "v1", Kind: "Widget"}
	opts := []DropFieldOption{{Option: "MyGate", Enabled: false}}
	RegisterDeclaredDropFields(gvk, FieldDropRules{
		"Spec.feature": {{
			Subresource: "/",
			Options:     opts,
			Immutable:   true,
		}},
		"Spec.items[*].extra": {{
			Subresource: "/",
			Options:     opts,
		}},
		"Spec.named[*].extra": {{
			Subresource: "/",
			Options:     opts,
		}},
		"Spec.promoted": {{
			Subresource:        "/",
			Options:            []DropFieldOption{{Option: "AtomicGate", Enabled: false}},
			AtomicListAncestor: true,
		}},
		"Status.feature": {{
			Subresource: "/status",
			Options:     opts,
		}},
	})

	err := AssertDropFieldCoverage()
	if err == nil {
		t.Fatal("expected uncovered drop-field error before tests run")
	}
	if !strings.Contains(err.Error(), "immutable-rejected") {
		t.Fatalf("expected missing immutable-rejected outcome, got: %v", err)
	}

	sPtr := func(s string) *string { return &s }

	// 1. Dropped when disabled and not in oldObj.
	obj := &sampleObj{
		Spec: sampleSpec{
			sampleEmbedded: sampleEmbedded{Promoted: sPtr("p")},
			Feature:        sPtr("f"),
			Items:          []sampleItem{{Name: "a", Extra: sPtr("e")}},
			Named:          map[string]sampleItem{"k": {Name: "k", Extra: sPtr("e")}},
		},
	}
	obs := BeginDropFieldObservation(gvk, "/", map[string]bool{"MyGate": false, "AtomicGate": false}, operation.Create, obj, nil)
	obj.Spec.Feature = nil
	obj.Spec.Items[0].Extra = nil
	obj.Spec.Named["k"] = sampleItem{Name: "k", Extra: nil}
	obj.Spec.Promoted = nil
	obs.Finish(obj, nil)

	// 2. Kept when enabled.
	objEnabled := &sampleObj{
		Spec: sampleSpec{
			sampleEmbedded: sampleEmbedded{Promoted: sPtr("p")},
			Feature:        sPtr("f"),
			Items:          []sampleItem{{Name: "a", Extra: sPtr("e")}},
			Named:          map[string]sampleItem{"k": {Name: "k", Extra: sPtr("e")}},
		},
	}
	obs = BeginDropFieldObservation(gvk, "/", map[string]bool{"MyGate": true, "AtomicGate": true}, operation.Create, objEnabled, nil)
	obs.Finish(objEnabled, nil)

	// Coverage must still fail because PreservedInUse & ImmutableRejected have not run.
	if err := AssertDropFieldCoverage(); err == nil {
		t.Fatal("expected missing preserved-in-use and immutable-rejected errors")
	}

	// 3. Preserved in use + immutable rejected on update.
	oldObj := &sampleObj{
		Spec: sampleSpec{
			Feature: sPtr("old"),
			Items:   []sampleItem{{Name: "a", Extra: sPtr("old-e")}},
			Named:   map[string]sampleItem{"k": {Name: "k", Extra: sPtr("old-e")}},
		},
	}
	inUseObj := &sampleObj{
		Spec: sampleSpec{
			Feature: sPtr("new"),
			Items:   []sampleItem{{Name: "a", Extra: sPtr("old-e")}},
			Named:   map[string]sampleItem{"k": {Name: "k", Extra: sPtr("old-e")}},
		},
	}
	disabledOpts := map[string]bool{"MyGate": false, "AtomicGate": false}
	obs = BeginDropFieldObservation(gvk, "/", disabledOpts, operation.Update, inUseObj, oldObj)
	// Fields kept because in use; validation rejects Spec.feature mutation.
	obs.Finish(inUseObj, nil)
	RecordObservedDropFieldValidation(gvk, "/", disabledOpts, operation.Update, oldObj, field.ErrorList{
		field.Invalid(field.NewPath("Spec", "feature"), "new", "immutable").WithOrigin("immutable"),
	})

	// 4. Status subresource scenarios.
	statusDrop := &sampleObj{Status: sampleStatus{Feature: sPtr("s")}}
	obs = BeginDropFieldObservation(gvk, "/status", map[string]bool{"MyGate": false}, operation.Update, statusDrop, &sampleObj{})
	statusDrop.Status.Feature = nil
	obs.Finish(statusDrop, nil)

	statusKeep := &sampleObj{Status: sampleStatus{Feature: sPtr("s")}}
	obs = BeginDropFieldObservation(gvk, "/status", map[string]bool{"MyGate": true}, operation.Update, statusKeep, &sampleObj{})
	obs.Finish(statusKeep, nil)

	statusInUse := &sampleObj{Status: sampleStatus{Feature: sPtr("s")}}
	obs = BeginDropFieldObservation(gvk, "/status", map[string]bool{"MyGate": false}, operation.Update, statusInUse, &sampleObj{Status: sampleStatus{Feature: sPtr("s")}})
	obs.Finish(statusInUse, nil)

	if err := AssertDropFieldCoverage(); err != nil {
		t.Fatalf("expected all drop-field rules covered, got: %v", err)
	}
	if err := AssertDeclarativeCoverage(); err != nil {
		t.Fatalf("expected AssertDeclarativeCoverage to pass, got: %v", err)
	}
}

func TestNoOpDropDoesNotSatisfyCoverage(t *testing.T) {
	resetDropCoverageForTest()
	t.Cleanup(resetDropCoverageForTest)

	gvk := schema.GroupVersionKind{Group: "example.k8s.io", Version: "v1", Kind: "Widget"}
	opts := []DropFieldOption{{Option: "MyGate", Enabled: false}}
	RegisterDeclaredDropFields(gvk, FieldDropRules{
		"Spec.feature": {{
			Subresource: "/",
			Options:     opts,
		}},
	})

	// Test passes an unset field (nil) when gate is off: must NOT count as dropped!
	objNil := &sampleObj{}
	obs := BeginDropFieldObservation(gvk, "/", map[string]bool{"MyGate": false}, operation.Create, objNil, nil)
	obs.Finish(objNil, nil)

	// Test passes a set field when gate is off, and nothing drops it: must NOT count as dropped or preserved-in-use!
	s := "kept-by-bug"
	objNotDropped := &sampleObj{Spec: sampleSpec{Feature: &s}}
	obs = BeginDropFieldObservation(gvk, "/", map[string]bool{"MyGate": false}, operation.Update, objNotDropped, &sampleObj{})
	obs.Finish(objNotDropped, nil)

	err := AssertDropFieldCoverage()
	if err == nil {
		t.Fatal("expected coverage to fail when field was never actually dropped or preserved from oldObj")
	}
	if !strings.Contains(err.Error(), "dropped") || !strings.Contains(err.Error(), "preserved-in-use") {
		t.Fatalf("expected missing dropped and preserved-in-use, got: %v", err)
	}
}
