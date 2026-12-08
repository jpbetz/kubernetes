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

package customresourcestoragebinding

import (
	"context"
	"testing"

	"k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	"k8s.io/apiextensions-apiserver/pkg/registry/customresourcedefinition"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/apiserver/pkg/endpoints/request"
	genericfeatures "k8s.io/apiserver/pkg/features"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	featuregatetesting "k8s.io/component-base/featuregate/testing"
)

func TestBindingValidationAndImmutability(t *testing.T) {
	scheme := runtime.NewScheme()
	s := NewStrategy(scheme)
	ctx := context.Background()

	valid := &apiextensions.CustomResourceStorageBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "my-binding"},
		Spec: apiextensions.CustomResourceStorageBindingSpec{
			Match:    apiextensions.CustomResourceStorageMatch{Group: "example.com", Resource: "widgets"},
			PoolName: "ephemeral",
		},
	}
	if errs := s.Validate(ctx, valid); len(errs) != 0 {
		t.Fatalf("unexpected validation errors: %v", errs)
	}

	groupOnly := valid.DeepCopy()
	groupOnly.Spec.Match.Resource = ""
	if errs := s.Validate(ctx, groupOnly); len(errs) != 0 {
		t.Fatalf("unexpected validation errors for group-wide binding: %v", errs)
	}

	invalidCases := []*apiextensions.CustomResourceStorageBinding{
		{
			ObjectMeta: metav1.ObjectMeta{Name: "missing-group"},
			Spec:       apiextensions.CustomResourceStorageBindingSpec{PoolName: "ephemeral"},
		},
		{
			ObjectMeta: metav1.ObjectMeta{Name: "missing-pool"},
			Spec: apiextensions.CustomResourceStorageBindingSpec{
				Match: apiextensions.CustomResourceStorageMatch{Group: "example.com"},
			},
		},
		{
			ObjectMeta: metav1.ObjectMeta{Name: "bad-pool"},
			Spec: apiextensions.CustomResourceStorageBindingSpec{
				Match:    apiextensions.CustomResourceStorageMatch{Group: "example.com"},
				PoolName: "BAD_POOL",
			},
		},
	}
	for _, tc := range invalidCases {
		if errs := s.Validate(ctx, tc); len(errs) == 0 {
			t.Fatalf("expected validation error for %s", tc.Name)
		}
	}

	oldObj := valid.DeepCopy()
	oldObj.ResourceVersion = "1"
	newObj := oldObj.DeepCopy()
	newObj.Spec.PoolName = "other"
	if errs := s.ValidateUpdate(ctx, newObj, oldObj); len(errs) == 0 {
		t.Fatalf("expected immutability error on spec.poolName change")
	}

	newObj2 := oldObj.DeepCopy()
	newObj2.Spec.Match.Resource = "gadgets"
	if errs := s.ValidateUpdate(ctx, newObj2, oldObj); len(errs) == 0 {
		t.Fatalf("expected immutability error on spec.match change")
	}
}

func TestCRDStorageStatusOwnershipAndTransitions(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, genericfeatures.CustomResourceStoragePools, true)

	scheme := runtime.NewScheme()
	crdStrat := customresourcedefinition.NewStrategyWithInitialPoolResolver(scheme, func(group, plural string) string {
		if group == "example.com" && plural == "widgets" {
			return "ephemeral"
		}
		return ""
	})

	crd := &apiextensions.CustomResourceDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: "widgets.example.com"},
		Spec: apiextensions.CustomResourceDefinitionSpec{
			Group: "example.com",
			Names: apiextensions.CustomResourceDefinitionNames{Plural: "widgets", Kind: "Widget"},
		},
	}
	crdStrat.PrepareForCreate(context.Background(), crd)
	if crd.Status.Storage == nil || crd.Status.Storage.Pool != "ephemeral" || crd.Status.Storage.Phase != apiextensions.CustomResourceDefinitionStoragePhasePending {
		t.Fatalf("expected Pending storage with pool 'ephemeral', got %+v", crd.Status.Storage)
	}

	statusStrat := customresourcedefinition.NewStatusStrategy(scheme)
	crd.ResourceVersion = "1"

	userCtx := request.WithUser(context.Background(), &user.DefaultInfo{Name: "alice"})
	tampered := crd.DeepCopy()
	tampered.Status.Storage = &apiextensions.CustomResourceDefinitionStorageStatus{
		Pool:  "default",
		Phase: apiextensions.CustomResourceDefinitionStoragePhaseBound,
	}
	statusStrat.PrepareForUpdate(userCtx, tampered, crd)
	if tampered.Status.Storage.Pool != "ephemeral" || tampered.Status.Storage.Phase != apiextensions.CustomResourceDefinitionStoragePhasePending {
		t.Fatalf("expected non-apiserver user storage status mutation to be ignored, got %+v", tampered.Status.Storage)
	}

	apiserverCtx := request.WithUser(context.Background(), &user.DefaultInfo{Name: user.APIServerUser})
	bound := crd.DeepCopy()
	bound.Status.Storage = &apiextensions.CustomResourceDefinitionStorageStatus{
		Pool:  "ephemeral",
		Phase: apiextensions.CustomResourceDefinitionStoragePhaseBound,
	}
	statusStrat.PrepareForUpdate(apiserverCtx, bound, crd)
	if bound.Status.Storage.Phase != apiextensions.CustomResourceDefinitionStoragePhaseBound {
		t.Fatalf("expected apiserver user to bind CRD storage, got %+v", bound.Status.Storage)
	}
	if errs := statusStrat.ValidateUpdate(apiserverCtx, bound, crd); len(errs) != 0 {
		t.Fatalf("unexpected validation error for Pending -> Bound: %v", errs)
	}

	rebound := bound.DeepCopy()
	rebound.Status.Storage.Pool = "other"
	if errs := statusStrat.ValidateUpdate(apiserverCtx, rebound, bound); len(errs) == 0 {
		t.Fatalf("expected validation error when mutating Bound storage pool")
	}

	cleared := bound.DeepCopy()
	cleared.Status.Storage = nil
	if errs := statusStrat.ValidateUpdate(apiserverCtx, cleared, bound); len(errs) == 0 {
		t.Fatalf("expected validation error when clearing status.storage")
	}
}
