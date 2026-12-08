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

package apiserver

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	fakeclient "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset/fake"
	informers "k8s.io/apiextensions-apiserver/pkg/client/informers/externalversions"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/apiserver/pkg/endpoints/request"
	genericfeatures "k8s.io/apiserver/pkg/features"
	"k8s.io/apiserver/pkg/registry/generic"
	serverstorage "k8s.io/apiserver/pkg/server/storage"
	"k8s.io/apiserver/pkg/storage"
	"k8s.io/apiserver/pkg/storage/storagebackend"
	"k8s.io/apiserver/pkg/storage/storagebackend/factory"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	clienttesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/cache"
	featuregatetesting "k8s.io/component-base/featuregate/testing"
)

type memStorage struct {
	mu      sync.Mutex
	objects map[string][]byte
	codec   runtime.Codec
	ops     int
}

func (m *memStorage) Versioner() storage.Versioner { return storage.APIObjectVersioner{} }

func (m *memStorage) Create(ctx context.Context, key string, obj, out runtime.Object, ttl uint64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ops++
	if _, exists := m.objects[key]; exists {
		return storage.NewKeyExistsError(key, 0)
	}
	_ = m.Versioner().UpdateObject(obj, 1)
	data, err := runtime.Encode(m.codec, obj)
	if err != nil {
		return err
	}
	m.objects[key] = data
	if out != nil {
		_, _, err = m.codec.Decode(data, nil, out)
		return err
	}
	return nil
}

func (m *memStorage) Delete(ctx context.Context, key string, out runtime.Object, preconditions *storage.Preconditions, validateDeletion storage.ValidateObjectFunc, cachedExistingObject runtime.Object, opts storage.DeleteOptions) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ops++
	data, ok := m.objects[key]
	if !ok {
		return storage.NewKeyNotFoundError(key, 0)
	}
	if out != nil {
		_, _, _ = m.codec.Decode(data, nil, out)
	}
	delete(m.objects, key)
	return nil
}

func (m *memStorage) Watch(ctx context.Context, key string, opts storage.ListOptions) (watch.Interface, error) {
	m.mu.Lock()
	m.ops++
	m.mu.Unlock()
	return watch.NewEmptyWatch(), nil
}

func (m *memStorage) Get(ctx context.Context, key string, opts storage.GetOptions, objPtr runtime.Object) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ops++
	data, ok := m.objects[key]
	if !ok {
		if opts.IgnoreNotFound {
			return nil
		}
		return storage.NewKeyNotFoundError(key, 0)
	}
	_, _, err := m.codec.Decode(data, nil, objPtr)
	return err
}

func (m *memStorage) GetList(ctx context.Context, key string, opts storage.ListOptions, listObj runtime.Object) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ops++
	return m.Versioner().UpdateList(listObj, 1, "", nil)
}

func (m *memStorage) GuaranteedUpdate(ctx context.Context, key string, destination runtime.Object, ignoreNotFound bool, preconditions *storage.Preconditions, tryUpdate storage.UpdateFunc, cachedExistingObject runtime.Object) error {
	return storage.NewKeyNotFoundError(key, 0)
}

func (m *memStorage) Stats(ctx context.Context) (storage.Stats, error) { return storage.Stats{}, nil }
func (m *memStorage) ReadinessCheck() error                            { return nil }
func (m *memStorage) RequestWatchProgress(ctx context.Context) error   { return nil }
func (m *memStorage) GetCurrentResourceVersion(ctx context.Context) (uint64, error) {
	return 1, nil
}
func (m *memStorage) EnableResourceSizeEstimation(storage.KeysFunc) error { return nil }
func (m *memStorage) CompactRevision() int64                              { return 0 }

type fakePoolRESTOptionsGetter struct {
	defaultPool       string
	stores            map[string]*memStorage
	requireEncryption map[string]bool
	encrypted         map[schema.GroupResource]bool
}

var _ StoragePoolRESTOptionsGetter = &fakePoolRESTOptionsGetter{}

func (f *fakePoolRESTOptionsGetter) optsFor(pool string, resource schema.GroupResource) generic.RESTOptions {
	store := f.stores[pool]
	return generic.RESTOptions{
		StorageConfig: &storagebackend.ConfigForResource{
			Config:        storagebackend.Config{Codec: unstructured.UnstructuredJSONScheme, PoolName: pool},
			GroupResource: resource,
		},
		ResourcePrefix: resource.Group + "/" + resource.Resource,
		Decorator: func(
			config *storagebackend.ConfigForResource,
			resourcePrefix string,
			cacheKeyFunc generic.CacheKeyFunc,
			reverseKeyFunc storage.ReverseKeyFunc,
			newFunc func() runtime.Object,
			newListFunc func() runtime.Object,
			getAttrsFunc storage.AttrFunc,
			trigger storage.IndexerFuncs,
			indexers *cache.Indexers,
		) (storage.Interface, factory.DestroyFunc, error) {
			store.codec = config.Codec
			return store, func() {}, nil
		},
	}
}

func (f *fakePoolRESTOptionsGetter) GetRESTOptions(resource schema.GroupResource, example runtime.Object) (generic.RESTOptions, error) {
	return f.optsFor(f.defaultPool, resource), nil
}

func (f *fakePoolRESTOptionsGetter) GetPendingRESTOptions(resource schema.GroupResource, example runtime.Object) (generic.RESTOptions, error) {
	return f.optsFor(f.defaultPool, resource), nil
}

func (f *fakePoolRESTOptionsGetter) GetRESTOptionsForPool(pool string, resource schema.GroupResource, example runtime.Object) (generic.RESTOptions, error) {
	if pool == "" {
		pool = f.defaultPool
	}
	return f.optsFor(pool, resource), nil
}

func (f *fakePoolRESTOptionsGetter) DefaultPoolName() string { return f.defaultPool }
func (f *fakePoolRESTOptionsGetter) HasPool(pool string) bool {
	if pool == "" {
		return true
	}
	_, ok := f.stores[pool]
	return ok
}
func (f *fakePoolRESTOptionsGetter) PoolRequiresEncryption(pool string) bool {
	return f.requireEncryption[pool]
}
func (f *fakePoolRESTOptionsGetter) IsResourceEncrypted(gr schema.GroupResource) bool {
	return f.encrypted[gr]
}
func (f *fakePoolRESTOptionsGetter) StoragePoolTracker() *serverstorage.StoragePoolTracker {
	return nil
}

func makeTestCRD(pool string, phase apiextensionsv1.CustomResourceDefinitionStoragePhase) *apiextensionsv1.CustomResourceDefinition {
	crd := &apiextensionsv1.CustomResourceDefinition{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "widgets.example.com",
			UID:             types.UID("crd-uid-1"),
			ResourceVersion: "10",
		},
		Spec: apiextensionsv1.CustomResourceDefinitionSpec{
			Group:      "example.com",
			Scope:      apiextensionsv1.ClusterScoped,
			Conversion: &apiextensionsv1.CustomResourceConversion{Strategy: apiextensionsv1.NoneConverter},
			Names: apiextensionsv1.CustomResourceDefinitionNames{
				Plural:   "widgets",
				Singular: "widget",
				Kind:     "Widget",
				ListKind: "WidgetList",
			},
			Versions: []apiextensionsv1.CustomResourceDefinitionVersion{
				{
					Name:    "v1",
					Served:  true,
					Storage: true,
					Schema: &apiextensionsv1.CustomResourceValidation{
						OpenAPIV3Schema: &apiextensionsv1.JSONSchemaProps{
							Type: "object",
							Properties: map[string]apiextensionsv1.JSONSchemaProps{
								"spec": {
									Type:     "object",
									Required: []string{"requiredField"},
									Properties: map[string]apiextensionsv1.JSONSchemaProps{
										"requiredField": {Type: "string"},
									},
								},
							},
						},
					},
				},
			},
		},
		Status: apiextensionsv1.CustomResourceDefinitionStatus{
			AcceptedNames: apiextensionsv1.CustomResourceDefinitionNames{
				Plural:   "widgets",
				Singular: "widget",
				Kind:     "Widget",
				ListKind: "WidgetList",
			},
			Conditions: []apiextensionsv1.CustomResourceDefinitionCondition{
				{Type: apiextensionsv1.NamesAccepted, Status: apiextensionsv1.ConditionTrue},
				{Type: apiextensionsv1.Established, Status: apiextensionsv1.ConditionTrue, LastTransitionTime: metav1.NewTime(time.Now().Add(-time.Minute))},
			},
		},
	}
	if phase != "" {
		crd.Status.Storage = &apiextensionsv1.CustomResourceDefinitionStorageStatus{
			Pool:  pool,
			Phase: phase,
		}
	}
	return crd
}

func newTestCRDHandler(t *testing.T, crd *apiextensionsv1.CustomResourceDefinition, poolGetter *fakePoolRESTOptionsGetter) (*crdHandler, *fakeclient.Clientset) {
	t.Helper()
	client := fakeclient.NewSimpleClientset(crd)
	factory := informers.NewSharedInformerFactory(client, 0)
	crdInformer := factory.Apiextensions().V1().CustomResourceDefinitions()
	if err := crdInformer.Informer().GetIndexer().Add(crd.DeepCopy()); err != nil {
		t.Fatal(err)
	}
	h, err := NewCustomResourceDefinitionHandler(
		nil, nil, crdInformer, http.NotFoundHandler(), poolGetter, nil, nil, nil, nil, 1, nil, time.Minute, time.Minute, nil, 0,
	)
	if err != nil {
		t.Fatal(err)
	}
	h.SetCRDClient(client.ApiextensionsV1())
	return h, client
}

func doCRDRequest(h http.Handler, method, path string, ri *request.RequestInfo, body []byte) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req = req.WithContext(request.WithRequestInfo(req.Context(), ri))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestPendingCRDServingAndFirstCreateBinding(t *testing.T) {
	featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, genericfeatures.CustomResourceStoragePools, true)

	defaultStore := &memStorage{objects: map[string][]byte{}}
	ephemeralStore := &memStorage{objects: map[string][]byte{}}
	poolGetter := &fakePoolRESTOptionsGetter{
		defaultPool: "default",
		stores: map[string]*memStorage{
			"default":   defaultStore,
			"ephemeral": ephemeralStore,
		},
	}

	crd := makeTestCRD("ephemeral", apiextensionsv1.CustomResourceDefinitionStoragePhasePending)
	h, client := newTestCRDHandler(t, crd, poolGetter)

	listRec := doCRDRequest(h, "GET", "/apis/example.com/v1/widgets", &request.RequestInfo{
		IsResourceRequest: true, Verb: "list", APIGroup: "example.com", APIVersion: "v1", Resource: "widgets",
	}, nil)
	if listRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on Pending LIST, got %d: %s", listRec.Code, listRec.Body.String())
	}
	if defaultStore.ops != 0 || ephemeralStore.ops != 0 {
		t.Fatalf("expected 0 storage ops while Pending, got default=%d ephemeral=%d", defaultStore.ops, ephemeralStore.ops)
	}

	getRec := doCRDRequest(h, "GET", "/apis/example.com/v1/widgets/w1", &request.RequestInfo{
		IsResourceRequest: true, Verb: "get", APIGroup: "example.com", APIVersion: "v1", Resource: "widgets", Name: "w1",
	}, nil)
	if getRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on Pending GET, got %d", getRec.Code)
	}

	invalidBody := []byte(`{"apiVersion":"example.com/v1","kind":"Widget","metadata":{"name":"bad"},"spec":{}}`)
	invalidRec := doCRDRequest(h, "POST", "/apis/example.com/v1/widgets", &request.RequestInfo{
		IsResourceRequest: true, Verb: "create", APIGroup: "example.com", APIVersion: "v1", Resource: "widgets",
	}, invalidBody)
	if invalidRec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 on invalid create, got %d: %s", invalidRec.Code, invalidRec.Body.String())
	}
	gotCRD, _ := client.ApiextensionsV1().CustomResourceDefinitions().Get(context.Background(), "widgets.example.com", metav1.GetOptions{})
	if gotCRD.Status.Storage.Phase != apiextensionsv1.CustomResourceDefinitionStoragePhasePending {
		t.Fatalf("expected CRD to stay Pending after failed validation, got %+v", gotCRD.Status.Storage)
	}

	validBody := []byte(`{"apiVersion":"example.com/v1","kind":"Widget","metadata":{"name":"w1"},"spec":{"requiredField":"ok"}}`)
	dryRunRec := doCRDRequest(h, "POST", "/apis/example.com/v1/widgets?dryRun=All", &request.RequestInfo{
		IsResourceRequest: true, Verb: "create", APIGroup: "example.com", APIVersion: "v1", Resource: "widgets",
	}, validBody)
	if dryRunRec.Code != http.StatusCreated {
		t.Fatalf("expected 201 on dry-run create, got %d: %s", dryRunRec.Code, dryRunRec.Body.String())
	}
	gotCRD, _ = client.ApiextensionsV1().CustomResourceDefinitions().Get(context.Background(), "widgets.example.com", metav1.GetOptions{})
	if gotCRD.Status.Storage.Phase != apiextensionsv1.CustomResourceDefinitionStoragePhasePending {
		t.Fatalf("expected CRD to stay Pending after dry-run create, got %+v", gotCRD.Status.Storage)
	}
	if defaultStore.ops != 0 || ephemeralStore.ops != 0 {
		t.Fatalf("expected 0 storage ops after dry-run, got default=%d ephemeral=%d", defaultStore.ops, ephemeralStore.ops)
	}

	conflictOnce := true
	client.PrependReactor("update", "customresourcedefinitions", func(action clienttesting.Action) (bool, runtime.Object, error) {
		if conflictOnce {
			conflictOnce = false
			return true, nil, apierrors.NewConflict(schema.GroupResource{Group: apiextensionsv1.GroupName, Resource: "customresourcedefinitions"}, "widgets.example.com", nil)
		}
		return false, nil, nil
	})

	createRec := doCRDRequest(h, "POST", "/apis/example.com/v1/widgets", &request.RequestInfo{
		IsResourceRequest: true, Verb: "create", APIGroup: "example.com", APIVersion: "v1", Resource: "widgets",
	}, validBody)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("expected 201 on first real create, got %d: %s", createRec.Code, createRec.Body.String())
	}

	gotCRD, _ = client.ApiextensionsV1().CustomResourceDefinitions().Get(context.Background(), "widgets.example.com", metav1.GetOptions{})
	if gotCRD.Status.Storage.Phase != apiextensionsv1.CustomResourceDefinitionStoragePhaseBound || gotCRD.Status.Storage.Pool != "ephemeral" {
		t.Fatalf("expected CRD to be Bound to ephemeral, got %+v", gotCRD.Status.Storage)
	}
	if len(ephemeralStore.objects) != 1 || len(defaultStore.objects) != 0 {
		t.Fatalf("expected object in ephemeral store only, got default=%d ephemeral=%d", len(defaultStore.objects), len(ephemeralStore.objects))
	}

	var createdObj map[string]any
	if err := json.Unmarshal(createRec.Body.Bytes(), &createdObj); err != nil {
		t.Fatalf("invalid json response: %v", err)
	}
}

func TestMissingPoolAndFeatureDisabledBehavior(t *testing.T) {
	t.Run("missing pool returns 503 and stays Pending", func(t *testing.T) {
		featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, genericfeatures.CustomResourceStoragePools, true)
		poolGetter := &fakePoolRESTOptionsGetter{
			defaultPool: "default",
			stores:      map[string]*memStorage{"default": {objects: map[string][]byte{}}},
		}
		crd := makeTestCRD("missing-pool", apiextensionsv1.CustomResourceDefinitionStoragePhasePending)
		h, client := newTestCRDHandler(t, crd, poolGetter)

		validBody := []byte(`{"apiVersion":"example.com/v1","kind":"Widget","metadata":{"name":"w1"},"spec":{"requiredField":"ok"}}`)
		rec := doCRDRequest(h, "POST", "/apis/example.com/v1/widgets", &request.RequestInfo{
			IsResourceRequest: true, Verb: "create", APIGroup: "example.com", APIVersion: "v1", Resource: "widgets",
		}, validBody)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 for missing pool, got %d: %s", rec.Code, rec.Body.String())
		}
		gotCRD, _ := client.ApiextensionsV1().CustomResourceDefinitions().Get(context.Background(), "widgets.example.com", metav1.GetOptions{})
		if gotCRD.Status.Storage.Phase != apiextensionsv1.CustomResourceDefinitionStoragePhasePending {
			t.Fatalf("expected CRD to remain Pending after 503, got %+v", gotCRD.Status.Storage)
		}
	})

	t.Run("feature disabled binds Pending to default pool", func(t *testing.T) {
		featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, genericfeatures.CustomResourceStoragePools, false)
		defaultStore := &memStorage{objects: map[string][]byte{}}
		poolGetter := &fakePoolRESTOptionsGetter{
			defaultPool: "default",
			stores:      map[string]*memStorage{"default": defaultStore},
		}
		crd := makeTestCRD("ephemeral", apiextensionsv1.CustomResourceDefinitionStoragePhasePending)
		h, client := newTestCRDHandler(t, crd, poolGetter)

		validBody := []byte(`{"apiVersion":"example.com/v1","kind":"Widget","metadata":{"name":"w1"},"spec":{"requiredField":"ok"}}`)
		rec := doCRDRequest(h, "POST", "/apis/example.com/v1/widgets", &request.RequestInfo{
			IsResourceRequest: true, Verb: "create", APIGroup: "example.com", APIVersion: "v1", Resource: "widgets",
		}, validBody)
		if rec.Code != http.StatusCreated {
			t.Fatalf("expected 201 when feature disabled binds Pending to default, got %d: %s", rec.Code, rec.Body.String())
		}
		gotCRD, _ := client.ApiextensionsV1().CustomResourceDefinitions().Get(context.Background(), "widgets.example.com", metav1.GetOptions{})
		if gotCRD.Status.Storage.Phase != apiextensionsv1.CustomResourceDefinitionStoragePhaseBound || gotCRD.Status.Storage.Pool != "" {
			t.Fatalf("expected Pending CRD to bind to default pool when feature disabled, got %+v", gotCRD.Status.Storage)
		}
		if len(defaultStore.objects) != 1 {
			t.Fatalf("expected object in default store, got %d", len(defaultStore.objects))
		}
	})

	t.Run("feature disabled returns 503 for Bound non-default CRD", func(t *testing.T) {
		featuregatetesting.SetFeatureGateDuringTest(t, utilfeature.DefaultFeatureGate, genericfeatures.CustomResourceStoragePools, false)
		poolGetter := &fakePoolRESTOptionsGetter{
			defaultPool: "default",
			stores:      map[string]*memStorage{"default": {objects: map[string][]byte{}}},
		}
		crd := makeTestCRD("ephemeral", apiextensionsv1.CustomResourceDefinitionStoragePhaseBound)
		h, _ := newTestCRDHandler(t, crd, poolGetter)

		rec := doCRDRequest(h, "GET", "/apis/example.com/v1/widgets", &request.RequestInfo{
			IsResourceRequest: true, Verb: "list", APIGroup: "example.com", APIVersion: "v1", Resource: "widgets",
		}, nil)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 for Bound non-default CRD when feature disabled, got %d: %s", rec.Code, rec.Body.String())
		}
	})
}
