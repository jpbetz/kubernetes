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
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/operation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/test/coverage"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/apimachinery/pkg/util/validation/field"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/apiserver/pkg/registry/rest"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"k8s.io/component-base/featuregate"
	featuregatetesting "k8s.io/component-base/featuregate/testing"
	"k8s.io/kubernetes/pkg/api/legacyscheme"
)

var fixedTestCreationTime = metav1.Unix(1700000000, 0)

// FeatureGatedFieldCase describes one feature-gated field so
// VerifyFeatureGatedField can exercise create/update dropping, in-use
// preservation, disabled immutability, subresource routing, strategy wiring,
// and all served API versions with minimal test boilerplate.
type FeatureGatedFieldCase struct {
	// Name identifies this test case in subtest output. Defaults to FeatureGate.
	Name string

	// FeatureGate is the feature gate (and declarative option name) gating the
	// field. Required.
	FeatureGate featuregate.Feature

	// OptionEnabled, when true, tests +k8s:ifEnabled(Gate)=+k8s:dropField
	// (drops when the gate is true). By default (false), dropping occurs when
	// the gate is disabled (+k8s:ifDisabled).
	OptionEnabled bool

	// Strategy is the REST strategy under test. Must implement
	// rest.RESTCreateStrategy and/or rest.RESTUpdateStrategy, and
	// rest.DeclarativeDropFieldsStrategy unless AllowManualDrop is true.
	Strategy any

	// NewBase returns a valid base object without the gated field set. Required.
	NewBase func() runtime.Object

	// SetField sets the gated field on obj to a valid non-zero value. Required.
	SetField func(obj runtime.Object)

	// MutateField updates the gated field on obj (already populated by SetField)
	// to a different valid value. Required when Immutable is true.
	MutateField func(obj runtime.Object)

	// SetRelatedInUse optionally sets a related field on obj that activates
	// shared in-use detection in the strategy for Subresources (for example,
	// setting spec.x on oldObj so /status allows setting and mutating status.x
	// while the feature gate is off).
	SetRelatedInUse func(obj runtime.Object)

	// Immutable indicates that mutating an in-use field on update while the
	// feature gate is in its dropping state must fail validation.
	Immutable bool

	// SkipInUseCheck skips the update in-use preservation and immutability checks
	// (useful for fields inside listType=atomic lists or create-only types).
	SkipInUseCheck bool

	// SkipCreate skips create scenarios even when Strategy implements
	// rest.RESTCreateStrategy.
	SkipCreate bool

	// Subresources names the target subresource path components (for example,
	// []string{"status"}). Empty tests the root "/" resource.
	Subresources []string

	// APIVersions restricts testing to these API versions (for example,
	// apiVersions from zz_generated.validations.main_test.go). When empty, all
	// served versions registered on Scheme for the object's GroupKind are tested.
	APIVersions []string

	// OmittedVersions lists API versions where this field does not exist and
	// should be skipped.
	OmittedVersions sets.Set[string]

	// ExpectErrorOnImmutableField optionally requires the validation failure
	// field path to contain this substring when Immutable rejects a mutation.
	ExpectErrorOnImmutableField string

	// ExtraFeatureGates configures additional feature gates required for the
	// base object or gated field to validate.
	ExtraFeatureGates featuregatetesting.FeatureOverrides

	// AllowManualDrop allows testing strategies that drop fields manually in
	// PrepareForCreate/PrepareForUpdate instead of implementing
	// rest.DeclarativeDropFieldsStrategy.
	AllowManualDrop bool

	// Ctx provides an optional base context. Missing RequestInfo or Namespace
	// fields are populated automatically per version.
	Ctx context.Context

	// Scheme overrides legacyscheme.Scheme (primarily for unit tests).
	Scheme *runtime.Scheme

	// FeatureGateRegistry overrides utilfeature.DefaultFeatureGate (primarily for
	// unit tests).
	FeatureGateRegistry featuregate.FeatureGate
}

// VerifyFeatureGatedField verifies a feature-gated field across every served
// API version, create and update dropping, in-use preservation, optional
// immutability, shared cross-subresource in-use handling, and declarative
// coverage registration.
func VerifyFeatureGatedField(t *testing.T, tc FeatureGatedFieldCase) {
	t.Helper()
	name := tc.Name
	if name == "" {
		name = string(tc.FeatureGate)
	}
	t.Run(name, func(t *testing.T) {
		t.Helper()
		runFeatureGatedFieldChecks(t, tc, func(subName string, fn func(testing.TB)) {
			t.Run(subName, func(t *testing.T) {
				t.Helper()
				fn(t)
			})
		})
	})
}

type subtestRunner func(name string, fn func(testing.TB))

func runFeatureGatedFieldChecks(tb testing.TB, tc FeatureGatedFieldCase, runSubtest subtestRunner) {
	tb.Helper()

	if tc.FeatureGate == "" {
		tb.Fatal("FeatureGate is required")
		return
	}
	if tc.Strategy == nil {
		tb.Fatal("Strategy is required")
		return
	}
	if tc.NewBase == nil || tc.SetField == nil {
		tb.Fatal("NewBase and SetField are required")
		return
	}
	if tc.Immutable && tc.MutateField == nil {
		tb.Fatal("MutateField is required when Immutable is true")
		return
	}

	createStrategy, hasCreate := tc.Strategy.(rest.RESTCreateStrategy)
	updateStrategy, hasUpdate := tc.Strategy.(rest.RESTUpdateStrategy)
	if !hasCreate && !hasUpdate {
		tb.Fatalf("Strategy %T must implement rest.RESTCreateStrategy and/or rest.RESTUpdateStrategy", tc.Strategy)
		return
	}
	if !tc.AllowManualDrop {
		if _, ok := tc.Strategy.(rest.DeclarativeDropFieldsStrategy); !ok {
			tb.Fatalf("Strategy %T must implement rest.DeclarativeDropFieldsStrategy (embed rest.DeclarativeFieldDropper)", tc.Strategy)
			return
		}
	}

	probeBase := tc.NewBase()
	probeSet := probeBase.DeepCopyObject()
	tc.SetField(probeSet)
	if apiequality.Semantic.DeepEqual(probeBase, probeSet) {
		tb.Fatal("SetField did not modify the object returned by NewBase")
		return
	}
	if tc.MutateField != nil {
		probeMut := probeSet.DeepCopyObject()
		tc.MutateField(probeMut)
		if apiequality.Semantic.DeepEqual(probeSet, probeMut) {
			tb.Fatal("MutateField did not modify the object populated by SetField")
			return
		}
	}

	scheme := tc.Scheme
	if scheme == nil {
		scheme = legacyscheme.Scheme
	}
	fg := tc.FeatureGateRegistry
	if fg == nil {
		fg = utilfeature.DefaultFeatureGate
	}
	if len(tc.ExtraFeatureGates) > 0 {
		featuregatetesting.SetFeatureGatesDuringTest(tb, fg, tc.ExtraFeatureGates)
	}

	gvks, _, err := scheme.ObjectKinds(probeBase)
	if err != nil || len(gvks) == 0 {
		tb.Fatalf("failed to resolve GroupKind for %T: %v", probeBase, err)
		return
	}
	gk := gvks[0].GroupKind()

	targetGVKs, err := resolveTargetGVKs(scheme, gk, tc.APIVersions)
	if err != nil {
		tb.Fatal(err)
		return
	}

	nsScoped := true
	if hasCreate {
		nsScoped = createStrategy.NamespaceScoped()
	} else {
		nsScoped = updateStrategy.NamespaceScoped()
	}

	droppingState := tc.OptionEnabled
	keepingState := !tc.OptionEnabled
	subresourcePath := operation.Request{Subresources: tc.Subresources}.SubresourcePath()

	for _, gvk := range targetGVKs {
		if tc.OmittedVersions.Has(gvk.Version) {
			continue
		}
		runSubtest(gvk.String(), func(t testing.TB) {
			t.Helper()

			if !tc.AllowManualDrop {
				if !scheme.HasDropFields(gvk) {
					t.Errorf("%s is missing DropFields registration (missing +k8s:dropField tag or codegen)", gvk)
					return
				}
				if !slices.Contains(scheme.DropFieldOptions(gvk), string(tc.FeatureGate)) {
					t.Errorf("%s DropFieldOptions %v do not reference option %q", gvk, scheme.DropFieldOptions(gvk), tc.FeatureGate)
					return
				}
			}

			if hasCreate && !tc.SkipCreate && len(tc.Subresources) == 0 {
				verifyCreateForGVK(t, tc, scheme, fg, createStrategy, gvk, nsScoped, keepingState, droppingState)
			}
			if hasUpdate {
				verifyUpdateForGVK(t, tc, scheme, fg, updateStrategy, gvk, nsScoped, subresourcePath, keepingState, droppingState)
			}
		})
	}
}

func resolveTargetGVKs(scheme *runtime.Scheme, gk schema.GroupKind, apiVersions []string) ([]schema.GroupVersionKind, error) {
	if len(apiVersions) > 0 {
		out := make([]schema.GroupVersionKind, 0, len(apiVersions))
		for _, v := range apiVersions {
			gvk := schema.GroupVersionKind{Group: gk.Group, Version: v, Kind: gk.Kind}
			if skippedEquivalenceGroupVersions.Has(gvk.GroupVersion().String()) {
				continue
			}
			out = append(out, gvk)
		}
		sort.Slice(out, func(i, j int) bool { return out[i].String() < out[j].String() })
		return out, nil
	}

	gvs := scheme.VersionsForGroupKind(gk)
	var out []schema.GroupVersionKind
	for _, gv := range gvs {
		if gv.Version == runtime.APIVersionInternal || skippedEquivalenceGroupVersions.Has(gv.String()) {
			continue
		}
		out = append(out, gv.WithKind(gk.Kind))
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no served API versions found for GroupKind %s", gk)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].String() < out[j].String() })
	return out, nil
}

func verifyCreateForGVK(
	t testing.TB,
	tc FeatureGatedFieldCase,
	scheme *runtime.Scheme,
	fg featuregate.FeatureGate,
	strategy rest.RESTCreateStrategy,
	gvk schema.GroupVersionKind,
	nsScoped, keepingState, droppingState bool,
) {
	t.Helper()

	base, _ := cloneWithValidMeta(tc.NewBase(), nil, nsScoped)
	withField := base.DeepCopyObject()
	tc.SetField(withField)

	// Baseline with field unset and gate in dropping state.
	featuregatetesting.SetFeatureGateDuringTest(t, fg, tc.FeatureGate, droppingState)
	baselineCtx := buildRequestCtx(tc.Ctx, gvk, nil, "create", nsScoped, base)
	baseline := base.DeepCopyObject()
	if err := rest.BeforeCreate(strategy, baselineCtx, baseline); err != nil {
		t.Fatalf("create baseline failed: %v", err)
		return
	}

	// Gate in dropping state: field must be dropped so result matches baseline.
	disabledCtx := buildRequestCtx(tc.Ctx, gvk, nil, "create", nsScoped, withField)
	disabledObj := withField.DeepCopyObject()
	if err := rest.BeforeCreate(strategy, disabledCtx, disabledObj); err != nil {
		t.Errorf("create with %s=%v failed: %v", tc.FeatureGate, droppingState, err)
	} else if diff := cmp.Diff(baseline, disabledObj); diff != "" {
		t.Errorf("create with %s=%v did not drop gated field (-want baseline, +got):\n%s", tc.FeatureGate, droppingState, diff)
	}
	observeDropOnVersioned(t, scheme, fg, strategy, disabledCtx, gvk, "/", operation.Create, withField, nil, nil)

	// Gate in keeping state: field must be retained and differ from baseline.
	featuregatetesting.SetFeatureGateDuringTest(t, fg, tc.FeatureGate, keepingState)
	enabledCtx := buildRequestCtx(tc.Ctx, gvk, nil, "create", nsScoped, withField)
	enabledObj := withField.DeepCopyObject()
	if err := rest.BeforeCreate(strategy, enabledCtx, enabledObj); err != nil {
		t.Errorf("create with %s=%v failed: %v", tc.FeatureGate, keepingState, err)
	} else if apiequality.Semantic.DeepEqual(baseline, enabledObj) {
		t.Errorf("create with %s=%v unexpectedly dropped gated field", tc.FeatureGate, keepingState)
	}
	observeDropOnVersioned(t, scheme, fg, strategy, enabledCtx, gvk, "/", operation.Create, withField, nil, nil)

	// Subresource isolation: running drop on /status must not drop a root spec field.
	verifyOppositeSubresourceIsolation(t, scheme, fg, strategy, enabledCtx, gvk, []string{"status"}, withField)
}

func verifyUpdateForGVK(
	t testing.TB,
	tc FeatureGatedFieldCase,
	scheme *runtime.Scheme,
	fg featuregate.FeatureGate,
	strategy rest.RESTUpdateStrategy,
	gvk schema.GroupVersionKind,
	nsScoped bool,
	subresourcePath string,
	keepingState, droppingState bool,
) {
	t.Helper()

	base, oldBase := cloneWithValidMeta(tc.NewBase(), tc.NewBase(), nsScoped)
	withField := base.DeepCopyObject()
	tc.SetField(withField)
	oldWithField := oldBase.DeepCopyObject()
	tc.SetField(oldWithField)

	var withMutated runtime.Object
	if tc.MutateField != nil {
		withMutated = withField.DeepCopyObject()
		tc.MutateField(withMutated)
	}

	// Baseline update with field unset and gate in dropping state.
	featuregatetesting.SetFeatureGateDuringTest(t, fg, tc.FeatureGate, droppingState)
	baselineCtx := buildRequestCtx(tc.Ctx, gvk, tc.Subresources, "update", nsScoped, base)
	baseline := base.DeepCopyObject()
	if err := rest.BeforeUpdate(strategy, baselineCtx, baseline, oldBase.DeepCopyObject()); err != nil {
		t.Fatalf("update baseline failed: %v", err)
		return
	}

	// 1. Gate in dropping state + unused in oldObj -> newly added field must be dropped.
	disabledCtx := buildRequestCtx(tc.Ctx, gvk, tc.Subresources, "update", nsScoped, withField)
	disabledNew := withField.DeepCopyObject()
	if err := rest.BeforeUpdate(strategy, disabledCtx, disabledNew, oldBase.DeepCopyObject()); err != nil {
		t.Errorf("update (%s) with %s=%v and unused oldObj failed: %v", subresourcePath, tc.FeatureGate, droppingState, err)
	} else if diff := cmp.Diff(baseline, disabledNew); diff != "" {
		t.Errorf("update (%s) with %s=%v did not drop newly added field (-want baseline, +got):\n%s", subresourcePath, tc.FeatureGate, droppingState, diff)
	}
	observeDropOnVersioned(t, scheme, fg, strategy, disabledCtx, gvk, subresourcePath, operation.Update, withField, oldBase, nil)

	// 2. Gate in keeping state -> setting field succeeds and keeps value.
	featuregatetesting.SetFeatureGateDuringTest(t, fg, tc.FeatureGate, keepingState)
	enabledCtx := buildRequestCtx(tc.Ctx, gvk, tc.Subresources, "update", nsScoped, withField)
	enabledNew := withField.DeepCopyObject()
	if err := rest.BeforeUpdate(strategy, enabledCtx, enabledNew, oldBase.DeepCopyObject()); err != nil {
		t.Errorf("update (%s) with %s=%v failed: %v", subresourcePath, tc.FeatureGate, keepingState, err)
	} else if apiequality.Semantic.DeepEqual(baseline, enabledNew) {
		t.Errorf("update (%s) with %s=%v unexpectedly dropped field", subresourcePath, tc.FeatureGate, keepingState)
	}
	observeDropOnVersioned(t, scheme, fg, strategy, enabledCtx, gvk, subresourcePath, operation.Update, withField, oldBase, nil)

	if withMutated != nil {
		mutatedEnabled := withMutated.DeepCopyObject()
		if err := rest.BeforeUpdate(strategy, enabledCtx, mutatedEnabled, oldWithField.DeepCopyObject()); err != nil {
			t.Errorf("update (%s) mutating field with %s=%v failed: %v", subresourcePath, tc.FeatureGate, keepingState, err)
		} else if apiequality.Semantic.DeepEqual(enabledNew, mutatedEnabled) {
			t.Errorf("update (%s) mutating field with %s=%v did not retain mutated value", subresourcePath, tc.FeatureGate, keepingState)
		}
	}

	if tc.SkipInUseCheck {
		return
	}

	// 3. Gate in dropping state + already in use in oldObj -> field preserved.
	featuregatetesting.SetFeatureGateDuringTest(t, fg, tc.FeatureGate, droppingState)
	inUseCtx := buildRequestCtx(tc.Ctx, gvk, tc.Subresources, "update", nsScoped, withField)
	preservedNew := withField.DeepCopyObject()
	if err := rest.BeforeUpdate(strategy, inUseCtx, preservedNew, oldWithField.DeepCopyObject()); err != nil {
		t.Errorf("update (%s) with %s=%v and in-use oldObj failed: %v", subresourcePath, tc.FeatureGate, droppingState, err)
	} else if apiequality.Semantic.DeepEqual(baseline, preservedNew) {
		t.Errorf("update (%s) with %s=%v dropped already in-use field", subresourcePath, tc.FeatureGate, droppingState)
	}
	observeDropOnVersioned(t, scheme, fg, strategy, inUseCtx, gvk, subresourcePath, operation.Update, withField, oldWithField, nil)

	// 4. Gate in dropping state + in-use mutation -> rejected if Immutable, otherwise allowed.
	if withMutated != nil {
		mutCtx := buildRequestCtx(tc.Ctx, gvk, tc.Subresources, "update", nsScoped, withMutated)
		mutAttempt := withMutated.DeepCopyObject()
		mutErr := rest.BeforeUpdate(strategy, mutCtx, mutAttempt, oldWithField.DeepCopyObject())

		opts := resolveDropOptions(scheme, fg, gvk, strategy, mutCtx, withMutated, oldWithField)
		valErrs := rest.ValidateUpdate(mutCtx, mutAttempt, oldWithField.DeepCopyObject(), strategy)
		if tc.Immutable {
			if !apierrors.IsInvalid(mutErr) {
				t.Errorf("update (%s) mutating in-use field with %s=%v: expected Invalid error (immutable), got %v", subresourcePath, tc.FeatureGate, droppingState, mutErr)
			} else if tc.ExpectErrorOnImmutableField != "" && !hasImmutableStatusCause(mutErr, tc.ExpectErrorOnImmutableField) {
				t.Errorf("update (%s) immutable error did not mention %q: %v", subresourcePath, tc.ExpectErrorOnImmutableField, mutErr)
			} else if !hasImmutableValidationErr(valErrs) {
				t.Errorf("update (%s) expected immutable validation error when gate=%v, got: %v", subresourcePath, droppingState, valErrs)
			}
			// Run validation on dropped versioned object so coverage records immutable rejection.
			if _, vOld, ok := convertPairToVersion(t, scheme, gvk, mutAttempt, oldWithField); ok {
				coverage.RecordObservedDropFieldValidation(gvk, subresourcePath, opts, operation.Update, vOld, valErrs)
			}
		} else {
			if mutErr != nil {
				t.Errorf("update (%s) mutating mutable in-use field with %s=%v failed: %v", subresourcePath, tc.FeatureGate, droppingState, mutErr)
			} else if apiequality.Semantic.DeepEqual(preservedNew, mutAttempt) {
				t.Errorf("update (%s) mutating mutable in-use field with %s=%v did not preserve new value", subresourcePath, tc.FeatureGate, droppingState)
			}
		}
	}

	// 5. Shared cross-subresource in-use check (e.g. spec.x in use unlocks /status writes).
	if tc.SetRelatedInUse != nil {
		relatedBase := base.DeepCopyObject()
		tc.SetRelatedInUse(relatedBase)
		relatedOld := oldBase.DeepCopyObject()
		tc.SetRelatedInUse(relatedOld)

		relCtx := buildRequestCtx(tc.Ctx, gvk, tc.Subresources, "update", nsScoped, relatedBase)
		relBaseline := relatedBase.DeepCopyObject()
		if err := rest.BeforeUpdate(strategy, relCtx, relBaseline, relatedOld.DeepCopyObject()); err != nil {
			t.Fatalf("related in-use baseline failed: %v", err)
			return
		}

		relatedWithField := relatedBase.DeepCopyObject()
		tc.SetField(relatedWithField)
		gotNew := relatedWithField.DeepCopyObject()
		if err := rest.BeforeUpdate(strategy, relCtx, gotNew, relatedOld.DeepCopyObject()); err != nil {
			t.Errorf("update (%s) with related field in use failed: %v", subresourcePath, err)
		} else if apiequality.Semantic.DeepEqual(relBaseline, gotNew) {
			t.Errorf("update (%s) dropped field even though related field was in use", subresourcePath)
		}

		if withMutated != nil {
			relatedOldWithField := relatedOld.DeepCopyObject()
			tc.SetField(relatedOldWithField)
			relatedMutated := relatedWithField.DeepCopyObject()
			tc.MutateField(relatedMutated)
			gotMut := relatedMutated.DeepCopyObject()
			if err := rest.BeforeUpdate(strategy, relCtx, gotMut, relatedOldWithField); err != nil {
				t.Errorf("update (%s) mutating field with related field in use failed: %v", subresourcePath, err)
			} else if apiequality.Semantic.DeepEqual(gotNew, gotMut) {
				t.Errorf("update (%s) mutating field with related field in use did not keep mutated value", subresourcePath)
			}
		}
	}
}

func hasImmutableValidationErr(errs field.ErrorList) bool {
	for _, e := range errs {
		if e.Type != field.ErrorTypeInvalid {
			continue
		}
		if e.Origin == "immutable" || strings.Contains(strings.ToLower(e.Detail), "immutable") {
			return true
		}
	}
	return false
}

func observeDropOnVersioned(
	t testing.TB,
	scheme *runtime.Scheme,
	fg featuregate.FeatureGate,
	strategy any,
	ctx context.Context,
	gvk schema.GroupVersionKind,
	subresource string,
	opType operation.Type,
	internalObj, internalOld runtime.Object,
	errs field.ErrorList,
) {
	t.Helper()
	if !scheme.HasDropFields(gvk) {
		return
	}
	vObj, vOld, ok := convertPairToVersion(t, scheme, gvk, internalObj, internalOld)
	if !ok {
		return
	}
	opts := resolveDropOptions(scheme, fg, gvk, strategy, ctx, internalObj, internalOld)
	var subSlice []string
	if trimmed := strings.TrimPrefix(subresource, "/"); trimmed != "" {
		subSlice = strings.Split(trimmed, "/")
	}
	op := operation.Operation{
		Type:    opType,
		Request: operation.Request{Subresources: subSlice},
		Options: opts,
	}
	obs := coverage.BeginDropFieldObservation(gvk, subresource, opts, opType, vObj, vOld)
	scheme.DropFields(op, vObj, vOld)
	obs.Finish(vObj, errs)
}

func verifyOppositeSubresourceIsolation(
	t testing.TB,
	scheme *runtime.Scheme,
	fg featuregate.FeatureGate,
	strategy any,
	ctx context.Context,
	gvk schema.GroupVersionKind,
	otherSubresources []string,
	internalObj runtime.Object,
) {
	t.Helper()
	if !scheme.HasDropFields(gvk) {
		return
	}
	vObj, _, ok := convertPairToVersion(t, scheme, gvk, internalObj, nil)
	if !ok {
		return
	}
	before := vObj.DeepCopyObject()
	opts := resolveDropOptions(scheme, fg, gvk, strategy, ctx, internalObj, nil)
	op := operation.Operation{
		Type:    operation.Update,
		Request: operation.Request{Subresources: otherSubresources},
		Options: opts,
	}
	scheme.DropFields(op, vObj, nil)
	if !apiequality.Semantic.DeepEqual(before, vObj) {
		t.Errorf("DropFields for subresource %v unexpectedly modified root field on %s", otherSubresources, gvk)
	}
}

func convertPairToVersion(t testing.TB, scheme *runtime.Scheme, gvk schema.GroupVersionKind, obj, oldObj runtime.Object) (runtime.Object, runtime.Object, bool) {
	t.Helper()
	vObj, err := scheme.UnsafeConvertToVersion(obj.DeepCopyObject(), gvk.GroupVersion())
	if err != nil {
		t.Errorf("failed to convert %T to %s: %v", obj, gvk.GroupVersion(), err)
		return nil, nil, false
	}
	var vOld runtime.Object
	if oldObj != nil {
		vOld, err = scheme.UnsafeConvertToVersion(oldObj.DeepCopyObject(), gvk.GroupVersion())
		if err != nil {
			t.Errorf("failed to convert oldObj %T to %s: %v", oldObj, gvk.GroupVersion(), err)
			return nil, nil, false
		}
	}
	return vObj, vOld, true
}

func resolveDropOptions(scheme *runtime.Scheme, fg featuregate.FeatureGate, gvk schema.GroupVersionKind, strategy any, ctx context.Context, obj, oldObj runtime.Object) map[string]bool {
	var configOptions map[string]bool
	if dvs, ok := strategy.(rest.DeclarativeValidationStrategy); ok {
		configOptions = dvs.DeclarativeValidationConfig(ctx, obj, oldObj).Options
	}
	registered := scheme.DropFieldOptions(gvk)
	options := maps.Clone(configOptions)
	if len(registered) == 0 {
		return options
	}
	if options == nil {
		options = make(map[string]bool, len(registered))
	}
	for _, opt := range registered {
		if _, explicitlySet := options[opt]; !explicitlySet {
			options[opt] = fg.Enabled(featuregate.Feature(opt))
		}
	}
	return options
}

func cloneWithValidMeta(obj, oldObj runtime.Object, nsScoped bool) (runtime.Object, runtime.Object) {
	out := obj.DeepCopyObject()
	var oldOut runtime.Object
	if oldObj != nil {
		oldOut = oldObj.DeepCopyObject()
	}

	m, err := meta.Accessor(out)
	if err != nil {
		return out, oldOut
	}
	if m.GetName() == "" && m.GetGenerateName() == "" {
		m.SetName("test-object")
	}
	if m.GetUID() == "" {
		m.SetUID("test-uid")
	}
	if ts := m.GetCreationTimestamp(); ts.IsZero() {
		m.SetCreationTimestamp(fixedTestCreationTime)
	}
	if m.GetGeneration() == 0 {
		m.SetGeneration(1)
	}
	if m.GetResourceVersion() == "" {
		m.SetResourceVersion("1")
	}
	if nsScoped {
		if m.GetNamespace() == "" {
			m.SetNamespace(metav1.NamespaceDefault)
		}
	} else {
		m.SetNamespace("")
	}

	if oldOut != nil {
		if om, err := meta.Accessor(oldOut); err == nil {
			om.SetName(m.GetName())
			om.SetNamespace(m.GetNamespace())
			om.SetUID(m.GetUID())
			om.SetCreationTimestamp(m.GetCreationTimestamp())
			om.SetGeneration(m.GetGeneration())
			om.SetResourceVersion(m.GetResourceVersion())
		}
	}
	return out, oldOut
}

func buildRequestCtx(base context.Context, gvk schema.GroupVersionKind, subresources []string, verb string, nsScoped bool, obj runtime.Object) context.Context {
	ctx := base
	if ctx == nil {
		ctx = genericapirequest.NewDefaultContext()
	}
	ri := genericapirequest.RequestInfo{}
	if existing, ok := genericapirequest.RequestInfoFrom(ctx); ok && existing != nil {
		ri = *existing
	}
	ri.APIGroup = gvk.Group
	ri.APIVersion = gvk.Version
	ri.Subresource = strings.Join(subresources, "/")
	ri.Verb = verb
	ri.IsResourceRequest = true
	if ri.Resource == "" {
		ri.Resource = strings.ToLower(gvk.Kind) + "s"
	}
	if nsScoped {
		ns := metav1.NamespaceDefault
		if m, err := meta.Accessor(obj); err == nil && m.GetNamespace() != "" {
			ns = m.GetNamespace()
		}
		ri.Namespace = ns
		ctx = genericapirequest.WithNamespace(ctx, ns)
	} else {
		ri.Namespace = ""
		ctx = genericapirequest.WithNamespace(ctx, "")
	}
	return genericapirequest.WithRequestInfo(ctx, &ri)
}

func hasImmutableStatusCause(err error, fieldSubstr string) bool {
	var statusErr *apierrors.StatusError
	if !errors.As(err, &statusErr) || statusErr.Status().Details == nil {
		return false
	}
	for _, c := range statusErr.Status().Details.Causes {
		if strings.Contains(c.Field, fieldSubstr) {
			return true
		}
	}
	return false
}
