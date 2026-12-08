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

package storagebinding

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apiextensionsv1alpha1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1alpha1"
	fakeclient "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset/fake"
	v1listers "k8s.io/apiextensions-apiserver/pkg/client/listers/apiextensions/v1"
	v1alpha1listers "k8s.io/apiextensions-apiserver/pkg/client/listers/apiextensions/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	serverstorage "k8s.io/apiserver/pkg/server/storage"
	coordinationv1listers "k8s.io/client-go/listers/coordination/v1"
	"k8s.io/client-go/tools/cache"
	"k8s.io/utils/ptr"
)

type fakeLocalPools struct {
	defaultPool       string
	pools             map[string]bool
	requireEncryption map[string]bool
	encrypted         map[schema.GroupResource]bool
}

func (f *fakeLocalPools) DefaultPoolName() string                               { return f.defaultPool }
func (f *fakeLocalPools) HasPool(pool string) bool                              { return f.pools[pool] }
func (f *fakeLocalPools) PoolRequiresEncryption(pool string) bool               { return f.requireEncryption[pool] }
func (f *fakeLocalPools) IsResourceEncrypted(gr schema.GroupResource) bool      { return f.encrypted[gr] }
func (f *fakeLocalPools) StoragePoolTracker() *serverstorage.StoragePoolTracker { return nil }

func makeAPIServerLease(name string, renewTime time.Time, pools map[string]serverstorage.PublishedStoragePool) *coordinationv1.Lease {
	ann := map[string]string{}
	if pools != nil {
		raw, _ := json.Marshal(pools)
		ann[serverstorage.AnnotationStoragePools] = string(raw)
	}
	return &coordinationv1.Lease{
		ObjectMeta: metav1.ObjectMeta{
			Name:        name,
			Namespace:   metav1.NamespaceSystem,
			Labels:      map[string]string{identityLeaseComponentLabelKey: "kube-apiserver"},
			Annotations: ann,
		},
		Spec: coordinationv1.LeaseSpec{
			LeaseDurationSeconds: ptr.To[int32](3600),
			RenewTime:            &metav1.MicroTime{Time: renewTime},
		},
	}
}

func makeControllerForTest(t *testing.T, crds []*apiextensionsv1.CustomResourceDefinition, bindings []*apiextensionsv1alpha1.CustomResourceStorageBinding, leases []*coordinationv1.Lease, localPools LocalPoolInfo) (*Controller, *fakeclient.Clientset) {
	t.Helper()
	var objs []runtime.Object
	crdIndexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{})
	for _, crd := range crds {
		objs = append(objs, crd.DeepCopy())
		if err := crdIndexer.Add(crd.DeepCopy()); err != nil {
			t.Fatal(err)
		}
	}
	bindingIndexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{})
	for _, b := range bindings {
		objs = append(objs, b.DeepCopy())
		if err := bindingIndexer.Add(b.DeepCopy()); err != nil {
			t.Fatal(err)
		}
	}
	leaseIndexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc})
	for _, l := range leases {
		if err := leaseIndexer.Add(l.DeepCopy()); err != nil {
			t.Fatal(err)
		}
	}

	client := fakeclient.NewSimpleClientset(objs...)
	c := &Controller{
		crdClient:     client,
		crdLister:     v1listers.NewCustomResourceDefinitionLister(crdIndexer),
		crdSynced:     func() bool { return true },
		bindingLister: v1alpha1listers.NewCustomResourceStorageBindingLister(bindingIndexer),
		bindingSynced: func() bool { return true },
		leaseLister:   coordinationv1listers.NewLeaseLister(leaseIndexer),
		leaseSynced:   func() bool { return true },
		localPools:    localPools,
		apiServerID:   "apiserver-1",
		now:           func() time.Time { return time.Unix(1000, 0) },
	}
	return c, client
}

func findCondition(conditions []metav1.Condition, condType string) *metav1.Condition {
	for i := range conditions {
		if conditions[i].Type == condType {
			return &conditions[i]
		}
	}
	return nil
}

func TestControllerPoolAvailableAndPendingReconcile(t *testing.T) {
	now := time.Unix(1000, 0)
	pools := map[string]serverstorage.PublishedStoragePool{
		"default":   {Prefix: "/registry", ClusterID: "111", Default: true},
		"ephemeral": {Prefix: "/ephemeral", ClusterID: "222"},
	}

	crd := &apiextensionsv1.CustomResourceDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: "widgets.example.com"},
		Spec: apiextensionsv1.CustomResourceDefinitionSpec{
			Group: "example.com",
			Names: apiextensionsv1.CustomResourceDefinitionNames{Plural: "widgets", Kind: "Widget"},
		},
		Status: apiextensionsv1.CustomResourceDefinitionStatus{
			Storage: &apiextensionsv1.CustomResourceDefinitionStorageStatus{
				Phase: apiextensionsv1.CustomResourceDefinitionStoragePhasePending,
			},
		},
	}
	binding := &apiextensionsv1alpha1.CustomResourceStorageBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "bind-widgets"},
		Spec: apiextensionsv1alpha1.CustomResourceStorageBindingSpec{
			Match:    apiextensionsv1alpha1.CustomResourceStorageMatch{Group: "example.com", Resource: "widgets"},
			PoolName: "ephemeral",
		},
	}
	leases := []*coordinationv1.Lease{
		makeAPIServerLease("kube-apiserver-1", now, pools),
		makeAPIServerLease("kube-apiserver-2", now, pools),
	}

	c, client := makeControllerForTest(t, []*apiextensionsv1.CustomResourceDefinition{crd}, []*apiextensionsv1alpha1.CustomResourceStorageBinding{binding}, leases, &fakeLocalPools{
		defaultPool: "default",
		pools:       map[string]bool{"default": true, "ephemeral": true},
	})

	if err := c.reconcile(context.Background()); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}

	gotCRD, err := client.ApiextensionsV1().CustomResourceDefinitions().Get(context.Background(), "widgets.example.com", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if gotCRD.Status.Storage.Pool != "ephemeral" || gotCRD.Status.Storage.Phase != apiextensionsv1.CustomResourceDefinitionStoragePhasePending {
		t.Fatalf("expected Pending CRD to move to ephemeral, got %+v", gotCRD.Status.Storage)
	}

	gotBinding, err := client.ApiextensionsV1alpha1().CustomResourceStorageBindings().Get(context.Background(), "bind-widgets", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	avail := findCondition(gotBinding.Status.Conditions, apiextensionsv1alpha1.CustomResourceStorageBindingConditionPoolAvailable)
	applied := findCondition(gotBinding.Status.Conditions, apiextensionsv1alpha1.CustomResourceStorageBindingConditionApplied)
	if avail == nil || avail.Status != metav1.ConditionTrue {
		t.Fatalf("expected PoolAvailable=True, got %+v", avail)
	}
	if applied == nil || applied.Status != metav1.ConditionTrue {
		t.Fatalf("expected Applied=True, got %+v", applied)
	}
}

func TestControllerPoolNotConfiguredAndMismatch(t *testing.T) {
	now := time.Unix(1000, 0)
	binding := &apiextensionsv1alpha1.CustomResourceStorageBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "bind-widgets"},
		Spec: apiextensionsv1alpha1.CustomResourceStorageBindingSpec{
			Match:    apiextensionsv1alpha1.CustomResourceStorageMatch{Group: "example.com"},
			PoolName: "ephemeral",
		},
	}
	crd := &apiextensionsv1.CustomResourceDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: "widgets.example.com"},
		Spec: apiextensionsv1.CustomResourceDefinitionSpec{
			Group: "example.com",
			Names: apiextensionsv1.CustomResourceDefinitionNames{Plural: "widgets", Kind: "Widget"},
		},
		Status: apiextensionsv1.CustomResourceDefinitionStatus{
			Storage: &apiextensionsv1.CustomResourceDefinitionStorageStatus{
				Phase: apiextensionsv1.CustomResourceDefinitionStoragePhasePending,
			},
		},
	}

	t.Run("missing on one apiserver", func(t *testing.T) {
		leases := []*coordinationv1.Lease{
			makeAPIServerLease("kube-apiserver-1", now, map[string]serverstorage.PublishedStoragePool{
				"default":   {Prefix: "/registry", ClusterID: "111", Default: true},
				"ephemeral": {Prefix: "/ephemeral", ClusterID: "222"},
			}),
			makeAPIServerLease("kube-apiserver-2", now, map[string]serverstorage.PublishedStoragePool{
				"default": {Prefix: "/registry", ClusterID: "111", Default: true},
			}),
		}
		c, client := makeControllerForTest(t, []*apiextensionsv1.CustomResourceDefinition{crd}, []*apiextensionsv1alpha1.CustomResourceStorageBinding{binding}, leases, nil)
		if err := c.reconcile(context.Background()); err != nil {
			t.Fatal(err)
		}
		gotCRD, _ := client.ApiextensionsV1().CustomResourceDefinitions().Get(context.Background(), "widgets.example.com", metav1.GetOptions{})
		if gotCRD.Status.Storage.Pool != "" {
			t.Fatalf("expected Pending CRD not to move when PoolAvailable=False, got %+v", gotCRD.Status.Storage)
		}
		gotB, _ := client.ApiextensionsV1alpha1().CustomResourceStorageBindings().Get(context.Background(), "bind-widgets", metav1.GetOptions{})
		avail := findCondition(gotB.Status.Conditions, apiextensionsv1alpha1.CustomResourceStorageBindingConditionPoolAvailable)
		if avail == nil || avail.Status != metav1.ConditionFalse || avail.Reason != apiextensionsv1alpha1.PoolAvailableReasonNotConfigured {
			t.Fatalf("expected PoolAvailable=False/PoolNotConfigured, got %+v", avail)
		}
		applied := findCondition(gotB.Status.Conditions, apiextensionsv1alpha1.CustomResourceStorageBindingConditionApplied)
		if applied == nil || applied.Status != metav1.ConditionFalse || applied.Reason != apiextensionsv1alpha1.AppliedReasonPoolNotAvailable {
			t.Fatalf("expected Applied=False/PoolNotAvailable, got %+v", applied)
		}
	})

	t.Run("cluster ID mismatch", func(t *testing.T) {
		leases := []*coordinationv1.Lease{
			makeAPIServerLease("kube-apiserver-1", now, map[string]serverstorage.PublishedStoragePool{
				"ephemeral": {Prefix: "/ephemeral", ClusterID: "222"},
			}),
			makeAPIServerLease("kube-apiserver-2", now, map[string]serverstorage.PublishedStoragePool{
				"ephemeral": {Prefix: "/ephemeral", ClusterID: "999"},
			}),
		}
		c, client := makeControllerForTest(t, []*apiextensionsv1.CustomResourceDefinition{crd}, []*apiextensionsv1alpha1.CustomResourceStorageBinding{binding}, leases, nil)
		if err := c.reconcile(context.Background()); err != nil {
			t.Fatal(err)
		}
		gotB, _ := client.ApiextensionsV1alpha1().CustomResourceStorageBindings().Get(context.Background(), "bind-widgets", metav1.GetOptions{})
		avail := findCondition(gotB.Status.Conditions, apiextensionsv1alpha1.CustomResourceStorageBindingConditionPoolAvailable)
		if avail == nil || avail.Status != metav1.ConditionFalse || avail.Reason != apiextensionsv1alpha1.PoolAvailableReasonConfigMismatch {
			t.Fatalf("expected PoolAvailable=False/PoolConfigMismatch, got %+v", avail)
		}
	})
}

func TestControllerAlreadyBoundAndRequireEncryption(t *testing.T) {
	now := time.Unix(1000, 0)
	leases := []*coordinationv1.Lease{
		makeAPIServerLease("kube-apiserver-1", now, map[string]serverstorage.PublishedStoragePool{
			"default":   {Prefix: "/registry", ClusterID: "111", Default: true},
			"ephemeral": {Prefix: "/ephemeral", ClusterID: "222"},
			"secure":    {Prefix: "/secure", ClusterID: "333"},
		}),
	}

	boundCRD := &apiextensionsv1.CustomResourceDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: "widgets.example.com"},
		Spec: apiextensionsv1.CustomResourceDefinitionSpec{
			Group: "example.com",
			Names: apiextensionsv1.CustomResourceDefinitionNames{Plural: "widgets", Kind: "Widget"},
		},
		Status: apiextensionsv1.CustomResourceDefinitionStatus{
			Storage: &apiextensionsv1.CustomResourceDefinitionStorageStatus{
				Pool:  "",
				Phase: apiextensionsv1.CustomResourceDefinitionStoragePhaseBound,
			},
		},
	}
	unencryptedCRD := &apiextensionsv1.CustomResourceDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: "secrets.secure.example.com"},
		Spec: apiextensionsv1.CustomResourceDefinitionSpec{
			Group: "secure.example.com",
			Names: apiextensionsv1.CustomResourceDefinitionNames{Plural: "secrets", Kind: "Secret"},
		},
		Status: apiextensionsv1.CustomResourceDefinitionStatus{
			Storage: &apiextensionsv1.CustomResourceDefinitionStorageStatus{
				Phase: apiextensionsv1.CustomResourceDefinitionStoragePhasePending,
			},
		},
	}

	bindings := []*apiextensionsv1alpha1.CustomResourceStorageBinding{
		{
			ObjectMeta: metav1.ObjectMeta{Name: "bind-bound"},
			Spec: apiextensionsv1alpha1.CustomResourceStorageBindingSpec{
				Match:    apiextensionsv1alpha1.CustomResourceStorageMatch{Group: "example.com", Resource: "widgets"},
				PoolName: "ephemeral",
			},
		},
		{
			ObjectMeta: metav1.ObjectMeta{Name: "bind-secure"},
			Spec: apiextensionsv1alpha1.CustomResourceStorageBindingSpec{
				Match:    apiextensionsv1alpha1.CustomResourceStorageMatch{Group: "secure.example.com", Resource: "secrets"},
				PoolName: "secure",
			},
		},
	}

	localPools := &fakeLocalPools{
		defaultPool:       "default",
		pools:             map[string]bool{"default": true, "ephemeral": true, "secure": true},
		requireEncryption: map[string]bool{"secure": true},
		encrypted:         map[schema.GroupResource]bool{},
	}

	c, client := makeControllerForTest(t, []*apiextensionsv1.CustomResourceDefinition{boundCRD, unencryptedCRD}, bindings, leases, localPools)
	if err := c.reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}

	bBound, _ := client.ApiextensionsV1alpha1().CustomResourceStorageBindings().Get(context.Background(), "bind-bound", metav1.GetOptions{})
	applied := findCondition(bBound.Status.Conditions, apiextensionsv1alpha1.CustomResourceStorageBindingConditionApplied)
	if applied == nil || applied.Status != metav1.ConditionFalse || applied.Reason != apiextensionsv1alpha1.AppliedReasonAlreadyBound {
		t.Fatalf("expected Applied=False/AlreadyBound, got %+v", applied)
	}

	bSecure, _ := client.ApiextensionsV1alpha1().CustomResourceStorageBindings().Get(context.Background(), "bind-secure", metav1.GetOptions{})
	appliedSec := findCondition(bSecure.Status.Conditions, apiextensionsv1alpha1.CustomResourceStorageBindingConditionApplied)
	if appliedSec == nil || appliedSec.Status != metav1.ConditionFalse || appliedSec.Reason != apiextensionsv1alpha1.AppliedReasonEncryptionRequired {
		t.Fatalf("expected Applied=False/EncryptionRequired, got %+v", appliedSec)
	}

	gotUnenc, _ := client.ApiextensionsV1().CustomResourceDefinitions().Get(context.Background(), "secrets.secure.example.com", metav1.GetOptions{})
	if gotUnenc.Status.Storage.Pool != "" {
		t.Fatalf("expected unencrypted CRD not to move to requireEncryption pool, got %+v", gotUnenc.Status.Storage)
	}
}
