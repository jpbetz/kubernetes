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

package fielddrops

import (
	"testing"

	"k8s.io/apimachinery/pkg/api/operation"
	"k8s.io/utils/ptr"
)

// op builds a create operation with all four gates defined; the passed gates are
// enabled (true) and the rest are disabled (false).
func op(enabled ...string) operation.Operation {
	opts := map[string]bool{
		"MultiLeafGate":   false,
		"PointerLeafGate": false,
		"StatusGate":      false,
		"ValueLeafGate":   false,
	}
	for _, g := range enabled {
		opts[g] = true
	}
	return operation.Operation{Type: operation.Create, Options: opts}
}

// fullRoot returns a Root with every droppable field set.
func fullRoot() *Root {
	return &Root{
		Spec: RootSpec{
			Priority: ptr.To(true),
			Mode:     "fast",
			Requests: []Request{
				{
					Name:        "r0",
					Tolerations: []Toleration{{Key: "a"}},
					Exactly:     &Exactly{Tolerations: []Toleration{{Key: "b"}}},
				},
			},
			NamedRequests: map[string]Exactly{
				"m0": {Tolerations: []Toleration{{Key: "c"}}},
			},
		},
		Status: RootStatus{Allocation: &Allocation{Device: "d"}},
	}
}

func multiLeafSet(r *Root) bool {
	for _, req := range r.Spec.Requests {
		if len(req.Tolerations) > 0 {
			return true
		}
		if req.Exactly != nil && len(req.Exactly.Tolerations) > 0 {
			return true
		}
	}
	for _, ex := range r.Spec.NamedRequests {
		if len(ex.Tolerations) > 0 {
			return true
		}
	}
	return false
}

// TestDropMultiLeaf covers dropping across slice-of-struct, pointer-to-struct,
// and map-of-struct: fields are kept when the option is present and cleared
// when absent.
func TestDropMultiLeaf(t *testing.T) {
	cases := []struct {
		name    string
		options []string
		wantSet bool
	}{
		{name: "option present keeps", options: []string{"MultiLeafGate"}, wantSet: true},
		{name: "option absent drops", options: nil, wantSet: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			obj := fullRoot()
			DropDisabledFields_Root(op(tc.options...), obj, nil)
			if got := multiLeafSet(obj); got != tc.wantSet {
				t.Fatalf("tolerations present=%v, want %v", got, tc.wantSet)
			}
		})
	}
}

// TestDropRespectsOldObj verifies per-field in-use preservation: when a gate is
// disabled, fields already set in oldObj are preserved while newly set fields on
// the same or other gates are still wiped.
func TestDropRespectsOldObj(t *testing.T) {
	oldObj := &Root{
		Spec: RootSpec{
			Priority: ptr.To(true),
			Requests: []Request{
				{
					Name:    "r0",
					Exactly: &Exactly{Tolerations: []Toleration{{Key: "old"}}},
				},
			},
		},
	}
	newObj := fullRoot()
	updateOp := op()
	updateOp.Type = operation.Update
	DropDisabledFields_Root(updateOp, newObj, oldObj)

	if newObj.Spec.Priority == nil {
		t.Fatal("expected Priority kept when set in oldObj")
	}
	if newObj.Spec.Mode != "" {
		t.Fatalf("expected Mode wiped when unset in oldObj, got %q", newObj.Spec.Mode)
	}
	if len(newObj.Spec.Requests[0].Tolerations) != 0 {
		t.Fatal("expected Requests[0].Tolerations wiped when unset in oldObj, even though Exactly.Tolerations was set")
	}
	if len(newObj.Spec.Requests[0].Exactly.Tolerations) == 0 {
		t.Fatal("expected Requests[0].Exactly.Tolerations kept when set in oldObj")
	}
	if len(newObj.Spec.NamedRequests["m0"].Tolerations) != 0 {
		t.Fatal("expected NamedRequests[m0].Tolerations wiped when unset in oldObj")
	}
}

// TestDropValueLeaf exercises a value-typed (string) leaf, cleared to "".
func TestDropValueLeaf(t *testing.T) {
	obj := fullRoot()
	DropDisabledFields_Root(op(), obj, nil)
	if obj.Spec.Mode != "" {
		t.Fatalf("Mode=%q, want cleared", obj.Spec.Mode)
	}
	kept := fullRoot()
	DropDisabledFields_Root(op("ValueLeafGate"), kept, nil)
	if kept.Spec.Mode != "fast" {
		t.Fatalf("Mode=%q, want kept", kept.Spec.Mode)
	}
}

// TestDropPointerLeaf exercises a direct pointer leaf.
func TestDropPointerLeaf(t *testing.T) {
	obj := fullRoot()
	DropDisabledFields_Root(op(), obj, nil)
	if obj.Spec.Priority != nil {
		t.Fatal("expected Priority dropped when its option is absent")
	}
	kept := fullRoot()
	DropDisabledFields_Root(op("PointerLeafGate"), kept, nil)
	if kept.Spec.Priority == nil {
		t.Fatal("expected Priority kept when its option is present")
	}
}

// TestDropStatusScope confirms status-scope partitioning: the status leaf is
// dropped by DropDisabledStatusFields_Root, and the spec entry never touches it.
func TestDropStatusScope(t *testing.T) {
	dropped := fullRoot()
	DropDisabledStatusFields_Root(op(), dropped, nil)
	if dropped.Status.Allocation != nil {
		t.Fatal("status entry should drop Allocation when its option is absent")
	}

	kept := fullRoot()
	DropDisabledStatusFields_Root(op("StatusGate"), kept, nil)
	if kept.Status.Allocation == nil {
		t.Fatal("status entry should keep Allocation when its option is present")
	}

	specOnly := fullRoot()
	DropDisabledFields_Root(op(), specOnly, nil)
	if specOnly.Status.Allocation == nil {
		t.Fatal("spec entry must not touch status fields")
	}
}
