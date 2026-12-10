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

package dropfieldcoverage

import (
	"testing"

	"k8s.io/apimachinery/pkg/api/operation"
	"k8s.io/utils/ptr"
)

func TestDropFieldCoverageEndToEnd(t *testing.T) {
	ctx := t.Context()
	optsOff := map[string]bool{"SharedGate": false, "ItemGate": false}
	optsOn := map[string]bool{"SharedGate": true, "ItemGate": true}
	statusOptsOn := map[string]bool{"SharedGate": true, "ItemGate": false}

	// 1. Create with gates disabled: drops spec.sharedX, spec.items[*].flag, spec.atomicItems[*].flag.
	createDrop := &Widget{
		Spec: WidgetSpec{
			SharedX:     ptr.To("v1"),
			Items:       []WidgetItem{{Name: "a", Flag: ptr.To(true)}},
			AtomicItems: []WidgetItem{{Name: "b", Flag: ptr.To(true)}},
		},
	}
	localSchemeBuilder.DropDisabledFields(operation.Operation{Type: operation.Create, Options: optsOff}, createDrop, nil)
	if createDrop.Spec.SharedX != nil || createDrop.Spec.Items[0].Flag != nil || createDrop.Spec.AtomicItems[0].Flag != nil {
		t.Fatal("expected disabled fields dropped on create")
	}

	// 2. Create with gates enabled: preserves all fields.
	createKeep := &Widget{
		Spec: WidgetSpec{
			SharedX:     ptr.To("v1"),
			Items:       []WidgetItem{{Name: "a", Flag: ptr.To(true)}},
			AtomicItems: []WidgetItem{{Name: "b", Flag: ptr.To(true)}},
		},
	}
	localSchemeBuilder.DropDisabledFields(operation.Operation{Type: operation.Create, Options: optsOn}, createKeep, nil)
	if createKeep.Spec.SharedX == nil || createKeep.Spec.Items[0].Flag == nil || createKeep.Spec.AtomicItems[0].Flag == nil {
		t.Fatal("expected enabled fields preserved on create")
	}

	// 3. Update with gates off + in use: preserves spec.sharedX & spec.items[a].flag,
	// rejects mutating spec.sharedX via +k8s:ifDisabled(SharedGate)=+k8s:immutable.
	oldSpecInUse := &Widget{
		Spec: WidgetSpec{
			SharedX: ptr.To("v1"),
			Items:   []WidgetItem{{Name: "a", Flag: ptr.To(true)}},
		},
	}
	updateMutate := &Widget{
		Spec: WidgetSpec{
			SharedX: ptr.To("v2"),
			Items:   []WidgetItem{{Name: "a", Flag: ptr.To(true)}},
		},
	}
	localSchemeBuilder.DropDisabledFields(operation.Operation{Type: operation.Update, Options: optsOff}, updateMutate, oldSpecInUse)
	if updateMutate.Spec.SharedX == nil || *updateMutate.Spec.SharedX != "v2" || updateMutate.Spec.Items[0].Flag == nil {
		t.Fatal("expected in-use fields preserved on update")
	}
	if errs := localSchemeBuilder.ValidateUpdate(ctx, optsOff, updateMutate, oldSpecInUse); len(errs) == 0 {
		t.Fatal("expected immutable error when mutating in-use spec.sharedX with SharedGate off")
	}

	// 4. Status subresource scenarios: drop when unused, preserve in use, reject immutable mutation when off,
	// and allow update when /status sets SharedGate=true.
	statusOpOff := operation.Operation{Type: operation.Update, Request: operation.Request{Subresources: []string{"status"}}, Options: optsOff}
	statusOpOn := operation.Operation{Type: operation.Update, Request: operation.Request{Subresources: []string{"status"}}, Options: statusOptsOn}

	statusDrop := &Widget{Status: WidgetStatus{SharedX: ptr.To("ready")}}
	localSchemeBuilder.DropDisabledFields(statusOpOff, statusDrop, &Widget{})
	if statusDrop.Status.SharedX != nil {
		t.Fatal("expected status.sharedX dropped when unused and SharedGate off")
	}

	statusKeep := &Widget{Status: WidgetStatus{SharedX: ptr.To("ready")}}
	localSchemeBuilder.DropDisabledFields(statusOpOn, statusKeep, &Widget{})
	if statusKeep.Status.SharedX == nil {
		t.Fatal("expected status.sharedX kept when SharedGate enabled")
	}

	oldStatusInUse := &Widget{Status: WidgetStatus{SharedX: ptr.To("ready")}}
	statusMutate := &Widget{Status: WidgetStatus{SharedX: ptr.To("done")}}
	localSchemeBuilder.DropDisabledFields(statusOpOff, statusMutate, oldStatusInUse)
	if statusMutate.Status.SharedX == nil {
		t.Fatal("expected in-use status.sharedX preserved")
	}
	if errs := localSchemeBuilder.ValidateUpdate(ctx, optsOff, statusMutate, oldStatusInUse, "status"); len(errs) == 0 {
		t.Fatal("expected immutable error on /status when SharedGate off")
	}
	// Shared spec/status in-use pass when /status sets SharedGate=true:
	if errs := localSchemeBuilder.ValidateUpdate(ctx, statusOptsOn, statusMutate, oldStatusInUse, "status"); len(errs) != 0 {
		t.Fatalf("expected /status mutation allowed when SharedGate=true on /status, got: %v", errs)
	}

	// Cover declared list-map uniqueness rule on spec.items[*].
	dupItems := &Widget{
		Spec: WidgetSpec{
			Items: []WidgetItem{{Name: "dup"}, {Name: "dup"}},
		},
	}
	if errs := localSchemeBuilder.Validate(ctx, optsOff, dupItems); len(errs) == 0 {
		t.Fatal("expected duplicate map item key error")
	}
}
