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

package testing

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/api/operation"
	"k8s.io/apimachinery/pkg/api/validate"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/conversion"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/test/coverage"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/apiserver/pkg/registry/rest"
	"k8s.io/apiserver/pkg/storage/names"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"k8s.io/component-base/featuregate"
	"k8s.io/utils/ptr"
)

const testDropFieldGate featuregate.Feature = "TestAPITestingDropFieldGate"

func init() {
	if _, ok := utilfeature.DefaultMutableFeatureGate.GetAll()[testDropFieldGate]; !ok {
		if err := utilfeature.DefaultMutableFeatureGate.Add(map[featuregate.Feature]featuregate.FeatureSpec{
			testDropFieldGate: {Default: false, PreRelease: featuregate.Alpha},
		}); err != nil {
			panic(err)
		}
	}
}

type widgetSpec struct {
	SharedX *string `json:"sharedX,omitempty"`
}

type widgetStatus struct {
	SharedX *string `json:"sharedX,omitempty"`
}

type widget struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              widgetSpec   `json:"spec,omitempty"`
	Status            widgetStatus `json:"status,omitempty"`
}

func (w *widget) DeepCopyObject() runtime.Object {
	if w == nil {
		return nil
	}
	out := new(widget)
	*out = *w
	out.ObjectMeta = *w.ObjectMeta.DeepCopy()
	if w.Spec.SharedX != nil {
		out.Spec.SharedX = ptr.To(*w.Spec.SharedX)
	}
	if w.Status.SharedX != nil {
		out.Status.SharedX = ptr.To(*w.Status.SharedX)
	}
	return out
}

type widgetV1 struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              widgetSpec   `json:"spec,omitempty"`
	Status            widgetStatus `json:"status,omitempty"`
}

func (w *widgetV1) DeepCopyObject() runtime.Object {
	if w == nil {
		return nil
	}
	out := new(widgetV1)
	*out = *w
	out.ObjectMeta = *w.ObjectMeta.DeepCopy()
	if w.Spec.SharedX != nil {
		out.Spec.SharedX = ptr.To(*w.Spec.SharedX)
	}
	if w.Status.SharedX != nil {
		out.Status.SharedX = ptr.To(*w.Status.SharedX)
	}
	return out
}

type widgetV1Beta1 struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              widgetSpec   `json:"spec,omitempty"`
	Status            widgetStatus `json:"status,omitempty"`
}

func (w *widgetV1Beta1) DeepCopyObject() runtime.Object {
	if w == nil {
		return nil
	}
	out := new(widgetV1Beta1)
	*out = *w
	out.ObjectMeta = *w.ObjectMeta.DeepCopy()
	if w.Spec.SharedX != nil {
		out.Spec.SharedX = ptr.To(*w.Spec.SharedX)
	}
	if w.Status.SharedX != nil {
		out.Status.SharedX = ptr.To(*w.Status.SharedX)
	}
	return out
}

type widgetBehavior struct {
	omitV1Beta1Drop    bool
	dontDrop           bool
	dropEvenWhenInUse  bool
	skipImmutableCheck bool
}

func registerWidgetScheme(t *testing.T, group string, behavior widgetBehavior) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	internalGV := schema.GroupVersion{Group: group, Version: runtime.APIVersionInternal}
	v1GV := schema.GroupVersion{Group: group, Version: "v1"}
	v1beta1GV := schema.GroupVersion{Group: group, Version: "v1beta1"}

	s.AddKnownTypeWithName(internalGV.WithKind("Widget"), &widget{})
	s.AddKnownTypeWithName(v1GV.WithKind("Widget"), &widgetV1{})
	s.AddKnownTypeWithName(v1beta1GV.WithKind("Widget"), &widgetV1Beta1{})

	copySpecStatus := func(inMeta *metav1.ObjectMeta, inSpec *widgetSpec, inStatus *widgetStatus, outMeta *metav1.ObjectMeta, outSpec *widgetSpec, outStatus *widgetStatus) {
		*outMeta = *inMeta.DeepCopy()
		if inSpec.SharedX != nil {
			outSpec.SharedX = ptr.To(*inSpec.SharedX)
		} else {
			outSpec.SharedX = nil
		}
		if inStatus.SharedX != nil {
			outStatus.SharedX = ptr.To(*inStatus.SharedX)
		} else {
			outStatus.SharedX = nil
		}
	}
	mustConv := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	mustConv(s.AddConversionFunc((*widget)(nil), (*widgetV1)(nil), func(a, b interface{}, _ conversion.Scope) error {
		in, out := a.(*widget), b.(*widgetV1)
		copySpecStatus(&in.ObjectMeta, &in.Spec, &in.Status, &out.ObjectMeta, &out.Spec, &out.Status)
		return nil
	}))
	mustConv(s.AddConversionFunc((*widgetV1)(nil), (*widget)(nil), func(a, b interface{}, _ conversion.Scope) error {
		in, out := a.(*widgetV1), b.(*widget)
		copySpecStatus(&in.ObjectMeta, &in.Spec, &in.Status, &out.ObjectMeta, &out.Spec, &out.Status)
		return nil
	}))
	mustConv(s.AddConversionFunc((*widget)(nil), (*widgetV1Beta1)(nil), func(a, b interface{}, _ conversion.Scope) error {
		in, out := a.(*widget), b.(*widgetV1Beta1)
		copySpecStatus(&in.ObjectMeta, &in.Spec, &in.Status, &out.ObjectMeta, &out.Spec, &out.Status)
		return nil
	}))
	mustConv(s.AddConversionFunc((*widgetV1Beta1)(nil), (*widget)(nil), func(a, b interface{}, _ conversion.Scope) error {
		in, out := a.(*widgetV1Beta1), b.(*widget)
		copySpecStatus(&in.ObjectMeta, &in.Spec, &in.Status, &out.ObjectMeta, &out.Spec, &out.Status)
		return nil
	}))

	gateName := string(testDropFieldGate)
	applyDrop := func(op operation.Operation, spec, oldSpec *widgetSpec, status, oldStatus *widgetStatus) {
		if behavior.dontDrop {
			return
		}
		on, defined := op.HasOption(gateName)
		shouldDrop := defined && !on
		switch op.Request.SubresourcePath() {
		case "/":
			if shouldDrop && (behavior.dropEvenWhenInUse || oldSpec == nil || oldSpec.SharedX == nil) {
				spec.SharedX = nil
			}
		case "/status":
			if shouldDrop && (behavior.dropEvenWhenInUse || oldStatus == nil || oldStatus.SharedX == nil) {
				status.SharedX = nil
			}
		}
	}
	ptrChanged := func(a, b *string) bool {
		if a == nil && b == nil {
			return false
		}
		if a == nil || b == nil {
			return true
		}
		return *a != *b
	}
	applyValidate := func(ctx context.Context, op operation.Operation, spec, oldSpec *widgetSpec, status, oldStatus *widgetStatus) field.ErrorList {
		if op.Type != operation.Update || behavior.skipImmutableCheck {
			return nil
		}
		var errs field.ErrorList
		switch op.Request.SubresourcePath() {
		case "/":
			if ptrChanged(spec.SharedX, oldSpec.SharedX) {
				if e := validate.IfOption(ctx, op, field.NewPath("spec", "sharedX"), spec.SharedX, oldSpec.SharedX, gateName, false, validate.Immutable); len(e) > 0 {
					errs = append(errs, e...)
				}
			}
		case "/status":
			if ptrChanged(status.SharedX, oldStatus.SharedX) {
				if e := validate.IfOption(ctx, op, field.NewPath("status", "sharedX"), status.SharedX, oldStatus.SharedX, gateName, false, validate.Immutable); len(e) > 0 {
					errs = append(errs, e...)
				}
			}
		}
		return errs
	}

	s.AddDropFieldFuncs((*widgetV1)(nil), []string{gateName}, func(op operation.Operation, obj, oldObj interface{}) {
		w := obj.(*widgetV1)
		var oldSpec *widgetSpec
		var oldStatus *widgetStatus
		if ow, ok := oldObj.(*widgetV1); ok && ow != nil {
			oldSpec = &ow.Spec
			oldStatus = &ow.Status
		}
		applyDrop(op, &w.Spec, oldSpec, &w.Status, oldStatus)
	})
	s.AddValidationFunc((*widgetV1)(nil), func(ctx context.Context, op operation.Operation, obj, oldObj interface{}) field.ErrorList {
		w := obj.(*widgetV1)
		if oldObj == nil {
			return nil
		}
		ow := oldObj.(*widgetV1)
		return applyValidate(ctx, op, &w.Spec, &ow.Spec, &w.Status, &ow.Status)
	})

	if !behavior.omitV1Beta1Drop {
		s.AddDropFieldFuncs((*widgetV1Beta1)(nil), []string{gateName}, func(op operation.Operation, obj, oldObj interface{}) {
			w := obj.(*widgetV1Beta1)
			var oldSpec *widgetSpec
			var oldStatus *widgetStatus
			if ow, ok := oldObj.(*widgetV1Beta1); ok && ow != nil {
				oldSpec = &ow.Spec
				oldStatus = &ow.Status
			}
			applyDrop(op, &w.Spec, oldSpec, &w.Status, oldStatus)
		})
	}
	s.AddValidationFunc((*widgetV1Beta1)(nil), func(ctx context.Context, op operation.Operation, obj, oldObj interface{}) field.ErrorList {
		w := obj.(*widgetV1Beta1)
		if oldObj == nil {
			return nil
		}
		ow := oldObj.(*widgetV1Beta1)
		return applyValidate(ctx, op, &w.Spec, &ow.Spec, &w.Status, &ow.Status)
	})

	return s
}

type widgetRootStrategy struct {
	*runtime.Scheme
	rest.DeclarativeValidation
	rest.DeclarativeFieldDropper
	names.NameGenerator
}

func (widgetRootStrategy) NamespaceScoped() bool                         { return true }
func (widgetRootStrategy) AllowCreateOnUpdate(context.Context) bool      { return false }
func (widgetRootStrategy) AllowUnconditionalUpdate(context.Context) bool { return false }
func (widgetRootStrategy) Canonicalize(runtime.Object)                   {}
func (widgetRootStrategy) WarningsOnCreate(context.Context, runtime.Object) []string {
	return nil
}
func (widgetRootStrategy) WarningsOnUpdate(context.Context, runtime.Object, runtime.Object) []string {
	return nil
}
func (widgetRootStrategy) PrepareForCreate(_ context.Context, obj runtime.Object) {
	obj.(*widget).Status = widgetStatus{}
}
func (widgetRootStrategy) PrepareForUpdate(_ context.Context, obj, old runtime.Object) {
	obj.(*widget).Status = old.(*widget).Status
}
func (widgetRootStrategy) Validate(context.Context, runtime.Object) field.ErrorList { return nil }
func (widgetRootStrategy) ValidateUpdate(context.Context, runtime.Object, runtime.Object) field.ErrorList {
	return nil
}
func (widgetRootStrategy) DeclarativeValidationConfig(context.Context, runtime.Object, runtime.Object) rest.DeclarativeValidationConfig {
	return rest.DeclarativeValidationConfig{
		Options: map[string]bool{
			string(testDropFieldGate): utilfeature.DefaultFeatureGate.Enabled(testDropFieldGate),
		},
	}
}

type widgetStatusStrategy struct {
	widgetRootStrategy
}

func (widgetStatusStrategy) PrepareForUpdate(_ context.Context, obj, old runtime.Object) {
	obj.(*widget).Spec = old.(*widget).Spec
}
func (widgetStatusStrategy) ValidateUpdate(context.Context, runtime.Object, runtime.Object) field.ErrorList {
	return nil
}
func (widgetStatusStrategy) DeclarativeValidationConfig(_ context.Context, _, oldObj runtime.Object) rest.DeclarativeValidationConfig {
	enabled := utilfeature.DefaultFeatureGate.Enabled(testDropFieldGate)
	// Simulate shared spec+status in-use detection: when spec.sharedX is set on
	// oldObj, allow /status writes to status.sharedX even while the gate is off.
	// Note that when only status.sharedX is in use, we keep Options[gate]=false
	// here if we want status.sharedX locked against direct mutation until spec
	// also opts in (or enable for both depending on API policy). Here, unlock
	// when spec.sharedX is in use to showcase cross-subresource unlocking.
	if oldW, ok := oldObj.(*widget); ok && oldW != nil && oldW.Spec.SharedX != nil {
		enabled = true
	}
	return rest.DeclarativeValidationConfig{
		Options: map[string]bool{
			string(testDropFieldGate): enabled,
		},
	}
}

type strategyWithoutDropper struct {
	rest.DeclarativeValidation
	names.NameGenerator
}

func (strategyWithoutDropper) NamespaceScoped() bool                         { return true }
func (strategyWithoutDropper) AllowCreateOnUpdate(context.Context) bool      { return false }
func (strategyWithoutDropper) AllowUnconditionalUpdate(context.Context) bool { return false }
func (strategyWithoutDropper) Canonicalize(runtime.Object)                   {}
func (strategyWithoutDropper) WarningsOnCreate(context.Context, runtime.Object) []string {
	return nil
}
func (strategyWithoutDropper) WarningsOnUpdate(context.Context, runtime.Object, runtime.Object) []string {
	return nil
}
func (strategyWithoutDropper) PrepareForCreate(context.Context, runtime.Object) {}
func (strategyWithoutDropper) PrepareForUpdate(context.Context, runtime.Object, runtime.Object) {
}
func (strategyWithoutDropper) Validate(context.Context, runtime.Object) field.ErrorList { return nil }
func (strategyWithoutDropper) ValidateUpdate(context.Context, runtime.Object, runtime.Object) field.ErrorList {
	return nil
}

func TestVerifyFeatureGatedFieldEndToEndAndCoverage(t *testing.T) {
	group := "widget-e2e.example.k8s.io"
	scheme := registerWidgetScheme(t, group, widgetBehavior{})
	rootStrat := widgetRootStrategy{
		Scheme:                  scheme,
		DeclarativeValidation:   rest.DeclarativeValidation{Scheme: scheme},
		DeclarativeFieldDropper: rest.DeclarativeFieldDropper{Scheme: scheme},
		NameGenerator:           names.SimpleNameGenerator,
	}
	statusStrat := widgetStatusStrategy{widgetRootStrategy: rootStrat}

	for _, ver := range []string{"v1", "v1beta1"} {
		gvk := schema.GroupVersionKind{Group: group, Version: ver, Kind: "Widget"}
		coverage.RegisterDeclaredDropFields(gvk, coverage.FieldDropRules{
			"spec.sharedX": {{
				Subresource: "/",
				Options:     []coverage.DropFieldOption{{Option: string(testDropFieldGate), Enabled: false}},
				Immutable:   true,
			}},
			"status.sharedX": {{
				Subresource: "/status",
				Options:     []coverage.DropFieldOption{{Option: string(testDropFieldGate), Enabled: false}},
				Immutable:   true,
			}},
		})
	}

	VerifyFeatureGatedField(t, FeatureGatedFieldCase{
		Name:                        "spec.sharedX",
		FeatureGate:                 testDropFieldGate,
		Scheme:                      scheme,
		Strategy:                    rootStrat,
		NewBase:                     func() runtime.Object { return &widget{} },
		SetField:                    func(obj runtime.Object) { obj.(*widget).Spec.SharedX = ptr.To("v1") },
		MutateField:                 func(obj runtime.Object) { obj.(*widget).Spec.SharedX = ptr.To("v2") },
		Immutable:                   true,
		ExpectErrorOnImmutableField: "spec.sharedX",
	})

	VerifyFeatureGatedField(t, FeatureGatedFieldCase{
		Name:                        "status.sharedX",
		FeatureGate:                 testDropFieldGate,
		Subresources:                []string{"status"},
		Scheme:                      scheme,
		Strategy:                    statusStrat,
		NewBase:                     func() runtime.Object { return &widget{} },
		SetField:                    func(obj runtime.Object) { obj.(*widget).Status.SharedX = ptr.To("ready") },
		MutateField:                 func(obj runtime.Object) { obj.(*widget).Status.SharedX = ptr.To("done") },
		SetRelatedInUse:             func(obj runtime.Object) { obj.(*widget).Spec.SharedX = ptr.To("v1") },
		Immutable:                   true,
		ExpectErrorOnImmutableField: "status.sharedX",
	})

	if err := coverage.AssertDropFieldCoverage(); err != nil {
		t.Fatalf("expected all widget drop-field coverage satisfied, got: %v", err)
	}
}

type recordingTB struct {
	testing.TB
	errors   []string
	cleanups []func()
}

func (r *recordingTB) Helper() {}
func (r *recordingTB) Errorf(format string, args ...any) {
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}
func (r *recordingTB) Fatalf(format string, args ...any) {
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}
func (r *recordingTB) Error(args ...any) { r.errors = append(r.errors, fmt.Sprint(args...)) }
func (r *recordingTB) Fatal(args ...any) { r.errors = append(r.errors, fmt.Sprint(args...)) }
func (r *recordingTB) Cleanup(fn func()) { r.cleanups = append(r.cleanups, fn) }
func (r *recordingTB) Failed() bool      { return len(r.errors) > 0 }
func (r *recordingTB) runCleanups() {
	for i := len(r.cleanups) - 1; i >= 0; i-- {
		r.cleanups[i]()
	}
}

func TestVerifyFeatureGatedFieldCatchesBugs(t *testing.T) {
	runExpectFailure := func(t *testing.T, tc FeatureGatedFieldCase, wantSubstr string) {
		t.Helper()
		rec := &recordingTB{TB: t}
		runFeatureGatedFieldChecks(rec, tc, func(name string, fn func(testing.TB)) {
			fn(rec)
		})
		rec.runCleanups()
		if len(rec.errors) == 0 {
			t.Fatalf("expected failure containing %q, but check passed", wantSubstr)
		}
		joined := strings.Join(rec.errors, "\n")
		if !strings.Contains(joined, wantSubstr) {
			t.Fatalf("expected failure mentioning %q, got:\n%s", wantSubstr, joined)
		}
	}

	negGroup := "widget-neg.example.k8s.io"
	t.Run("rejects strategy without DeclarativeFieldDropper", func(t *testing.T) {
		scheme := registerWidgetScheme(t, negGroup, widgetBehavior{})
		runExpectFailure(t, FeatureGatedFieldCase{
			FeatureGate: testDropFieldGate,
			Scheme:      scheme,
			Strategy: strategyWithoutDropper{
				DeclarativeValidation: rest.DeclarativeValidation{Scheme: scheme},
				NameGenerator:         names.SimpleNameGenerator,
			},
			NewBase:  func() runtime.Object { return &widget{} },
			SetField: func(obj runtime.Object) { obj.(*widget).Spec.SharedX = ptr.To("v1") },
		}, "DeclarativeDropFieldsStrategy")
	})

	t.Run("rejects missing dropfields on older version unless omitted", func(t *testing.T) {
		scheme := registerWidgetScheme(t, negGroup, widgetBehavior{omitV1Beta1Drop: true})
		strat := widgetRootStrategy{
			Scheme:                  scheme,
			DeclarativeValidation:   rest.DeclarativeValidation{Scheme: scheme},
			DeclarativeFieldDropper: rest.DeclarativeFieldDropper{Scheme: scheme},
			NameGenerator:           names.SimpleNameGenerator,
		}
		tc := FeatureGatedFieldCase{
			FeatureGate: testDropFieldGate,
			Scheme:      scheme,
			Strategy:    strat,
			NewBase:     func() runtime.Object { return &widget{} },
			SetField:    func(obj runtime.Object) { obj.(*widget).Spec.SharedX = ptr.To("v1") },
			MutateField: func(obj runtime.Object) { obj.(*widget).Spec.SharedX = ptr.To("v2") },
			Immutable:   true,
		}
		runExpectFailure(t, tc, "missing DropFields registration")

		// Explicitly omitting v1beta1 succeeds.
		tc.OmittedVersions = sets.New("v1beta1")
		VerifyFeatureGatedField(t, tc)
	})

	t.Run("rejects broken field dropper that fails to wipe", func(t *testing.T) {
		scheme := registerWidgetScheme(t, negGroup, widgetBehavior{dontDrop: true})
		strat := widgetRootStrategy{
			Scheme:                  scheme,
			DeclarativeValidation:   rest.DeclarativeValidation{Scheme: scheme},
			DeclarativeFieldDropper: rest.DeclarativeFieldDropper{Scheme: scheme},
			NameGenerator:           names.SimpleNameGenerator,
		}
		runExpectFailure(t, FeatureGatedFieldCase{
			FeatureGate: testDropFieldGate,
			Scheme:      scheme,
			Strategy:    strat,
			NewBase:     func() runtime.Object { return &widget{} },
			SetField:    func(obj runtime.Object) { obj.(*widget).Spec.SharedX = ptr.To("v1") },
		}, "did not drop gated field")
	})

	t.Run("rejects dropper that wipes in-use oldObj value on mutable field", func(t *testing.T) {
		scheme := registerWidgetScheme(t, negGroup, widgetBehavior{dropEvenWhenInUse: true, skipImmutableCheck: true})
		strat := widgetRootStrategy{
			Scheme:                  scheme,
			DeclarativeValidation:   rest.DeclarativeValidation{Scheme: scheme},
			DeclarativeFieldDropper: rest.DeclarativeFieldDropper{Scheme: scheme},
			NameGenerator:           names.SimpleNameGenerator,
		}
		runExpectFailure(t, FeatureGatedFieldCase{
			FeatureGate: testDropFieldGate,
			Scheme:      scheme,
			Strategy:    strat,
			NewBase:     func() runtime.Object { return &widget{} },
			SetField:    func(obj runtime.Object) { obj.(*widget).Spec.SharedX = ptr.To("v1") },
		}, "dropped already in-use field")
	})

	t.Run("rejects broken cross-subresource in-use unlocking on /status", func(t *testing.T) {
		scheme := registerWidgetScheme(t, negGroup, widgetBehavior{})
		rootStrat := widgetRootStrategy{
			Scheme:                  scheme,
			DeclarativeValidation:   rest.DeclarativeValidation{Scheme: scheme},
			DeclarativeFieldDropper: rest.DeclarativeFieldDropper{Scheme: scheme},
			NameGenerator:           names.SimpleNameGenerator,
		}
		// Uses rootStrat instead of statusStrat, so spec.sharedX does NOT unlock /status.
		runExpectFailure(t, FeatureGatedFieldCase{
			FeatureGate:     testDropFieldGate,
			Subresources:    []string{"status"},
			Scheme:          scheme,
			Strategy:        rootStrat,
			NewBase:         func() runtime.Object { return &widget{} },
			SetField:        func(obj runtime.Object) { obj.(*widget).Status.SharedX = ptr.To("ready") },
			MutateField:     func(obj runtime.Object) { obj.(*widget).Status.SharedX = ptr.To("done") },
			SetRelatedInUse: func(obj runtime.Object) { obj.(*widget).Spec.SharedX = ptr.To("v1") },
			Immutable:       true,
		}, "dropped field even though related field was in use")
	})

	t.Run("rejects missing immutability enforcement", func(t *testing.T) {
		scheme := registerWidgetScheme(t, negGroup, widgetBehavior{skipImmutableCheck: true})
		strat := widgetRootStrategy{
			Scheme:                  scheme,
			DeclarativeValidation:   rest.DeclarativeValidation{Scheme: scheme},
			DeclarativeFieldDropper: rest.DeclarativeFieldDropper{Scheme: scheme},
			NameGenerator:           names.SimpleNameGenerator,
		}
		runExpectFailure(t, FeatureGatedFieldCase{
			FeatureGate: testDropFieldGate,
			Scheme:      scheme,
			Strategy:    strat,
			NewBase:     func() runtime.Object { return &widget{} },
			SetField:    func(obj runtime.Object) { obj.(*widget).Spec.SharedX = ptr.To("v1") },
			MutateField: func(obj runtime.Object) { obj.(*widget).Spec.SharedX = ptr.To("v2") },
			Immutable:   true,
		}, "expected Invalid error")
	})
}
