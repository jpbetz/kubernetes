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
	"encoding/base64"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sync"
	"testing"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"

	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apiextensionsv1alpha1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1alpha1"
	apiextensionsclient "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/dynamic"
	clientset "k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2/ktesting"
	kubeapiservertesting "k8s.io/kubernetes/cmd/kube-apiserver/app/testing"
	"k8s.io/kubernetes/test/integration/framework"
)

func startSecondaryEtcd(t *testing.T) (string, func()) {
	t.Helper()
	logger, _ := ktesting.NewTestContext(t)
	url, stopFn, err := framework.RunCustomEtcd(logger, "storage_pool_etcd", nil)
	if err != nil {
		t.Fatalf("failed to start secondary etcd: %v", err)
	}
	var once sync.Once
	stop := func() { once.Do(stopFn) }
	t.Cleanup(stop)
	return url, stop
}

func newEtcdClient(t *testing.T, endpoint string) *clientv3.Client {
	t.Helper()
	c, err := clientv3.New(clientv3.Config{
		Endpoints:   []string{endpoint},
		DialTimeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("failed to create etcd client for %s: %v", endpoint, err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func writeStoragePoolConfigFile(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "etcd-storage-config.yaml")
	if err := os.WriteFile(p, []byte(content), 0600); err != nil {
		t.Fatalf("failed to write storage config: %v", err)
	}
	return p
}

func makePoolCRD(group, plural, singular, kind, listKind string) *apiextensionsv1.CustomResourceDefinition {
	return &apiextensionsv1.CustomResourceDefinition{
		ObjectMeta: metav1.ObjectMeta{
			Name: plural + "." + group,
		},
		Spec: apiextensionsv1.CustomResourceDefinitionSpec{
			Group: group,
			Scope: apiextensionsv1.ClusterScoped,
			Names: apiextensionsv1.CustomResourceDefinitionNames{
				Plural:   plural,
				Singular: singular,
				Kind:     kind,
				ListKind: listKind,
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
									Type: "object",
									Properties: map[string]apiextensionsv1.JSONSchemaProps{
										"data": {Type: "string"},
									},
								},
							},
						},
					},
				},
			},
		},
	}
}

func waitForCRDEstablished(t *testing.T, client apiextensionsclient.Interface, name string) *apiextensionsv1.CustomResourceDefinition {
	t.Helper()
	var crd *apiextensionsv1.CustomResourceDefinition
	err := wait.PollUntilContextTimeout(context.Background(), 100*time.Millisecond, 30*time.Second, true, func(ctx context.Context) (bool, error) {
		var err error
		crd, err = client.ApiextensionsV1().CustomResourceDefinitions().Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return false, nil
		}
		for _, cond := range crd.Status.Conditions {
			if cond.Type == apiextensionsv1.Established && cond.Status == apiextensionsv1.ConditionTrue {
				return true, nil
			}
		}
		return false, nil
	})
	if err != nil {
		t.Fatalf("timed out waiting for CRD %s to be Established: %v", name, err)
	}
	return crd
}

func waitForBindingCondition(t *testing.T, client apiextensionsclient.Interface, name, condType string, status metav1.ConditionStatus, reason string) *apiextensionsv1alpha1.CustomResourceStorageBinding {
	t.Helper()
	var binding *apiextensionsv1alpha1.CustomResourceStorageBinding
	err := wait.PollUntilContextTimeout(context.Background(), 100*time.Millisecond, 30*time.Second, true, func(ctx context.Context) (bool, error) {
		var err error
		binding, err = client.ApiextensionsV1alpha1().CustomResourceStorageBindings().Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return false, nil
		}
		for _, c := range binding.Status.Conditions {
			if c.Type == condType && c.Status == status && (reason == "" || c.Reason == reason) {
				return true, nil
			}
		}
		return false, nil
	})
	if err != nil {
		t.Fatalf("timed out waiting for binding %s condition %s=%s (reason=%s); last=%+v err=%v", name, condType, status, reason, binding, err)
	}
	return binding
}

func waitForCRDStorage(t *testing.T, client apiextensionsclient.Interface, name, pool string, phase apiextensionsv1.CustomResourceDefinitionStoragePhase) *apiextensionsv1.CustomResourceDefinition {
	t.Helper()
	var crd *apiextensionsv1.CustomResourceDefinition
	err := wait.PollUntilContextTimeout(context.Background(), 100*time.Millisecond, 30*time.Second, true, func(ctx context.Context) (bool, error) {
		var err error
		crd, err = client.ApiextensionsV1().CustomResourceDefinitions().Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return false, nil
		}
		return crd.Status.Storage != nil && crd.Status.Storage.Pool == pool && crd.Status.Storage.Phase == phase, nil
	})
	if err != nil {
		t.Fatalf("timed out waiting for CRD %s storage pool=%q phase=%q; last=%+v err=%v", name, pool, phase, crd, err)
	}
	return crd
}

func newCR(group, kind, name, data string) *unstructured.Unstructured {
	return &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": group + "/v1",
			"kind":       kind,
			"metadata":   map[string]any{"name": name},
			"spec":       map[string]any{"data": data},
		},
	}
}

func checkHealthEndpoint(t *testing.T, cfg *rest.Config, path string) int {
	t.Helper()
	transport, err := rest.TransportFor(cfg)
	if err != nil {
		t.Fatalf("failed to create transport: %v", err)
	}
	httpClient := &http.Client{Transport: transport, Timeout: 10 * time.Second}
	resp, err := httpClient.Get(cfg.Host + path)
	if err != nil {
		t.Fatalf("GET %s failed: %v", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	return resp.StatusCode
}

func TestStoragePoolsCRDBindingLifecycle(t *testing.T) {
	mainStorageCfg := framework.SharedEtcd()
	mainEtcdURL := mainStorageCfg.Transport.ServerList[0]
	secondaryEtcdURL, _ := startSecondaryEtcd(t)

	mainPrefix := mainStorageCfg.Prefix
	ephemeralPrefix := fmt.Sprintf("/ephemeral-%d", time.Now().UnixNano())

	cfgPath := writeStoragePoolConfigFile(t, fmt.Sprintf(`apiVersion: apiserver.config.k8s.io/v1alpha1
kind: EtcdStorageConfiguration
defaultPool: default
pools:
  - name: default
    etcd:
      servers: [%q]
      prefix: %q
  - name: ephemeral
    etcd:
      servers: [%q]
      prefix: %q
overrides:
  - pool: ephemeral
    resources: ["/events", "events.k8s.io/events"]
`, mainEtcdURL, mainPrefix, secondaryEtcdURL, ephemeralPrefix))

	server, err := kubeapiservertesting.StartTestServer(t, nil, []string{
		"--feature-gates=CustomResourceStoragePools=true",
		"--runtime-config=apiextensions.k8s.io/v1alpha1=true",
		"--etcd-storage-config=" + cfgPath,
	}, mainStorageCfg)
	if err != nil {
		t.Fatalf("failed to start apiserver: %v", err)
	}
	defer server.TearDownFn()

	ctx := context.Background()
	kubeClient := clientset.NewForConfigOrDie(server.ClientConfig)
	apiextClient := apiextensionsclient.NewForConfigOrDie(server.ClientConfig)
	dynClient := dynamic.NewForConfigOrDie(server.ClientConfig)

	mainEtcd := newEtcdClient(t, mainEtcdURL)
	secondaryEtcd := newEtcdClient(t, secondaryEtcdURL)

	_, err = kubeClient.CoreV1().Events("default").Create(ctx, &corev1.Event{
		ObjectMeta: metav1.ObjectMeta{Name: "pool-test-event", Namespace: "default"},
		InvolvedObject: corev1.ObjectReference{
			Kind:      "Pod",
			Namespace: "default",
			Name:      "test-pod",
		},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("failed to create event: %v", err)
	}
	evResp, err := secondaryEtcd.Get(ctx, ephemeralPrefix+"/events/default/pool-test-event")
	if err != nil || len(evResp.Kvs) != 1 {
		t.Fatalf("expected event in secondary etcd, got err=%v count=%d", err, len(evResp.Kvs))
	}

	_, err = apiextClient.ApiextensionsV1alpha1().CustomResourceStorageBindings().Create(ctx, &apiextensionsv1alpha1.CustomResourceStorageBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "bind-before"},
		Spec: apiextensionsv1alpha1.CustomResourceStorageBindingSpec{
			Match:    apiextensionsv1alpha1.CustomResourceStorageMatch{Group: "before.example.com", Resource: "widgets"},
			PoolName: "ephemeral",
		},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("failed to create binding: %v", err)
	}
	waitForBindingCondition(t, apiextClient, "bind-before", apiextensionsv1alpha1.CustomResourceStorageBindingConditionPoolAvailable, metav1.ConditionTrue, "")

	beforeCRD, err := apiextClient.ApiextensionsV1().CustomResourceDefinitions().Create(ctx, makePoolCRD("before.example.com", "widgets", "widget", "Widget", "WidgetList"), metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("failed to create before CRD: %v", err)
	}
	if beforeCRD.Status.Storage == nil || beforeCRD.Status.Storage.Pool != "ephemeral" || beforeCRD.Status.Storage.Phase != apiextensionsv1.CustomResourceDefinitionStoragePhasePending {
		t.Fatalf("expected initial storage {ephemeral, Pending}, got %+v", beforeCRD.Status.Storage)
	}
	waitForCRDEstablished(t, apiextClient, "widgets.before.example.com")

	beforeGVR := schema.GroupVersionResource{Group: "before.example.com", Version: "v1", Resource: "widgets"}
	_, err = dynClient.Resource(beforeGVR).Create(ctx, newCR("before.example.com", "Widget", "w-dry", "dry"), metav1.CreateOptions{DryRun: []string{metav1.DryRunAll}})
	if err != nil {
		t.Fatalf("dry-run create failed: %v", err)
	}
	beforeCRD, _ = apiextClient.ApiextensionsV1().CustomResourceDefinitions().Get(ctx, "widgets.before.example.com", metav1.GetOptions{})
	if beforeCRD.Status.Storage.Phase != apiextensionsv1.CustomResourceDefinitionStoragePhasePending {
		t.Fatalf("expected Pending after dry-run, got %+v", beforeCRD.Status.Storage)
	}

	_, err = dynClient.Resource(beforeGVR).Create(ctx, newCR("before.example.com", "Widget", "w1", "hello"), metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("first create failed: %v", err)
	}
	waitForCRDStorage(t, apiextClient, "widgets.before.example.com", "ephemeral", apiextensionsv1.CustomResourceDefinitionStoragePhaseBound)

	secKey := ephemeralPrefix + "/before.example.com/widgets/w1"
	secResp, err := secondaryEtcd.Get(ctx, secKey)
	if err != nil || len(secResp.Kvs) != 1 {
		t.Fatalf("expected CR at %s in secondary etcd, got err=%v count=%d", secKey, err, len(secResp.Kvs))
	}
	mainResp, err := mainEtcd.Get(ctx, path.Join("/", mainPrefix, "before.example.com/widgets/w1"))
	if err != nil || len(mainResp.Kvs) != 0 {
		t.Fatalf("expected CR absent from main etcd, got err=%v count=%d", err, len(mainResp.Kvs))
	}

	_, err = apiextClient.ApiextensionsV1().CustomResourceDefinitions().Create(ctx, makePoolCRD("after.example.com", "gadgets", "gadget", "Gadget", "GadgetList"), metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("failed to create after CRD: %v", err)
	}
	waitForCRDEstablished(t, apiextClient, "gadgets.after.example.com")
	waitForCRDStorage(t, apiextClient, "gadgets.after.example.com", "", apiextensionsv1.CustomResourceDefinitionStoragePhasePending)

	_, err = apiextClient.ApiextensionsV1alpha1().CustomResourceStorageBindings().Create(ctx, &apiextensionsv1alpha1.CustomResourceStorageBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "bind-after"},
		Spec: apiextensionsv1alpha1.CustomResourceStorageBindingSpec{
			Match:    apiextensionsv1alpha1.CustomResourceStorageMatch{Group: "after.example.com"},
			PoolName: "ephemeral",
		},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("failed to create bind-after: %v", err)
	}
	waitForCRDStorage(t, apiextClient, "gadgets.after.example.com", "ephemeral", apiextensionsv1.CustomResourceDefinitionStoragePhasePending)
	waitForBindingCondition(t, apiextClient, "bind-after", apiextensionsv1alpha1.CustomResourceStorageBindingConditionApplied, metav1.ConditionTrue, "")

	afterGVR := schema.GroupVersionResource{Group: "after.example.com", Version: "v1", Resource: "gadgets"}
	_, err = dynClient.Resource(afterGVR).Create(ctx, newCR("after.example.com", "Gadget", "g1", "world"), metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("failed to create gadget: %v", err)
	}
	waitForCRDStorage(t, apiextClient, "gadgets.after.example.com", "ephemeral", apiextensionsv1.CustomResourceDefinitionStoragePhaseBound)
	secResp, err = secondaryEtcd.Get(ctx, ephemeralPrefix+"/after.example.com/gadgets/g1")
	if err != nil || len(secResp.Kvs) != 1 {
		t.Fatalf("expected gadget in secondary etcd, got err=%v count=%d", err, len(secResp.Kvs))
	}

	_, err = apiextClient.ApiextensionsV1().CustomResourceDefinitions().Create(ctx, makePoolCRD("late.example.com", "things", "thing", "Thing", "ThingList"), metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("failed to create late CRD: %v", err)
	}
	waitForCRDEstablished(t, apiextClient, "things.late.example.com")

	lateGVR := schema.GroupVersionResource{Group: "late.example.com", Version: "v1", Resource: "things"}
	_, err = dynClient.Resource(lateGVR).Create(ctx, newCR("late.example.com", "Thing", "t1", "first"), metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("failed to create thing: %v", err)
	}
	waitForCRDStorage(t, apiextClient, "things.late.example.com", "", apiextensionsv1.CustomResourceDefinitionStoragePhaseBound)

	_, err = apiextClient.ApiextensionsV1alpha1().CustomResourceStorageBindings().Create(ctx, &apiextensionsv1alpha1.CustomResourceStorageBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "bind-late"},
		Spec: apiextensionsv1alpha1.CustomResourceStorageBindingSpec{
			Match:    apiextensionsv1alpha1.CustomResourceStorageMatch{Group: "late.example.com", Resource: "things"},
			PoolName: "ephemeral",
		},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("failed to create bind-late: %v", err)
	}
	waitForBindingCondition(t, apiextClient, "bind-late", apiextensionsv1alpha1.CustomResourceStorageBindingConditionApplied, metav1.ConditionFalse, apiextensionsv1alpha1.AppliedReasonAlreadyBound)
	mainResp, err = mainEtcd.Get(ctx, path.Join("/", mainPrefix, "late.example.com/things/t1"))
	if err != nil || len(mainResp.Kvs) != 1 {
		t.Fatalf("expected late thing in main etcd, got err=%v count=%d", err, len(mainResp.Kvs))
	}
}

func TestStoragePoolsMultiAPIServerAndMissingPool(t *testing.T) {
	mainStorageCfg := framework.SharedEtcd()
	mainEtcdURL := mainStorageCfg.Transport.ServerList[0]
	secondaryEtcdURL, _ := startSecondaryEtcd(t)

	mainPrefix := mainStorageCfg.Prefix
	ephemeralPrefix := fmt.Sprintf("/ephemeral-ha-%d", time.Now().UnixNano())

	fullCfgPath := writeStoragePoolConfigFile(t, fmt.Sprintf(`apiVersion: apiserver.config.k8s.io/v1alpha1
kind: EtcdStorageConfiguration
defaultPool: default
pools:
  - name: default
    etcd:
      servers: [%q]
      prefix: %q
  - name: ephemeral
    etcd:
      servers: [%q]
      prefix: %q
`, mainEtcdURL, mainPrefix, secondaryEtcdURL, ephemeralPrefix))

	serverA, err := kubeapiservertesting.StartTestServer(t, nil, []string{
		"--feature-gates=CustomResourceStoragePools=true",
		"--runtime-config=apiextensions.k8s.io/v1alpha1=true",
		"--etcd-storage-config=" + fullCfgPath,
	}, mainStorageCfg)
	if err != nil {
		t.Fatalf("failed to start serverA: %v", err)
	}
	defer serverA.TearDownFn()

	serverB, err := kubeapiservertesting.StartTestServer(t, nil, []string{
		"--feature-gates=CustomResourceStoragePools=true",
		"--runtime-config=apiextensions.k8s.io/v1alpha1=true",
		"--etcd-storage-config=" + fullCfgPath,
	}, mainStorageCfg)
	if err != nil {
		t.Fatalf("failed to start serverB: %v", err)
	}
	defer serverB.TearDownFn()

	ctx := context.Background()
	apiextA := apiextensionsclient.NewForConfigOrDie(serverA.ClientConfig)
	dynA := dynamic.NewForConfigOrDie(serverA.ClientConfig)
	dynB := dynamic.NewForConfigOrDie(serverB.ClientConfig)
	secondaryEtcd := newEtcdClient(t, secondaryEtcdURL)

	_, err = apiextA.ApiextensionsV1alpha1().CustomResourceStorageBindings().Create(ctx, &apiextensionsv1alpha1.CustomResourceStorageBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "ha-binding"},
		Spec: apiextensionsv1alpha1.CustomResourceStorageBindingSpec{
			Match:    apiextensionsv1alpha1.CustomResourceStorageMatch{Group: "ha.example.com", Resource: "items"},
			PoolName: "ephemeral",
		},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("failed to create ha-binding: %v", err)
	}
	waitForBindingCondition(t, apiextA, "ha-binding", apiextensionsv1alpha1.CustomResourceStorageBindingConditionPoolAvailable, metav1.ConditionTrue, "")

	_, err = apiextA.ApiextensionsV1().CustomResourceDefinitions().Create(ctx, makePoolCRD("ha.example.com", "items", "item", "Item", "ItemList"), metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("failed to create ha CRD: %v", err)
	}
	waitForCRDEstablished(t, apiextA, "items.ha.example.com")
	waitForCRDStorage(t, apiextA, "items.ha.example.com", "ephemeral", apiextensionsv1.CustomResourceDefinitionStoragePhasePending)

	haGVR := schema.GroupVersionResource{Group: "ha.example.com", Version: "v1", Resource: "items"}
	var wg sync.WaitGroup
	errCh := make(chan error, 6)
	for i := 0; i < 3; i++ {
		idx := i
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, err := dynA.Resource(haGVR).Create(ctx, newCR("ha.example.com", "Item", fmt.Sprintf("from-a-%d", idx), "a"), metav1.CreateOptions{})
			errCh <- err
		}()
		go func() {
			defer wg.Done()
			_, err := dynB.Resource(haGVR).Create(ctx, newCR("ha.example.com", "Item", fmt.Sprintf("from-b-%d", idx), "b"), metav1.CreateOptions{})
			errCh <- err
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		if err != nil {
			t.Fatalf("concurrent create failed: %v", err)
		}
	}

	waitForCRDStorage(t, apiextA, "items.ha.example.com", "ephemeral", apiextensionsv1.CustomResourceDefinitionStoragePhaseBound)
	resp, err := secondaryEtcd.Get(ctx, ephemeralPrefix+"/ha.example.com/items/", clientv3.WithPrefix())
	if err != nil || len(resp.Kvs) != 6 {
		t.Fatalf("expected all 6 concurrent CRs in secondary etcd, got err=%v count=%d", err, len(resp.Kvs))
	}

	missingCfgPath := writeStoragePoolConfigFile(t, fmt.Sprintf(`apiVersion: apiserver.config.k8s.io/v1alpha1
kind: EtcdStorageConfiguration
defaultPool: default
pools:
  - name: default
    etcd:
      servers: [%q]
      prefix: %q
`, mainEtcdURL, mainPrefix))

	serverC, err := kubeapiservertesting.StartTestServer(t, nil, []string{
		"--feature-gates=CustomResourceStoragePools=true",
		"--runtime-config=apiextensions.k8s.io/v1alpha1=true",
		"--etcd-storage-config=" + missingCfgPath,
	}, mainStorageCfg)
	if err != nil {
		t.Fatalf("failed to start serverC: %v", err)
	}
	defer serverC.TearDownFn()

	waitForBindingCondition(t, apiextA, "ha-binding", apiextensionsv1alpha1.CustomResourceStorageBindingConditionPoolAvailable, metav1.ConditionFalse, apiextensionsv1alpha1.PoolAvailableReasonNotConfigured)

	dynC := dynamic.NewForConfigOrDie(serverC.ClientConfig)
	err = wait.PollUntilContextTimeout(ctx, 100*time.Millisecond, 10*time.Second, true, func(ctx context.Context) (bool, error) {
		_, err := dynC.Resource(haGVR).List(ctx, metav1.ListOptions{})
		if apierrors.IsServiceUnavailable(err) {
			return true, nil
		}
		return false, nil
	})
	if err != nil {
		t.Fatalf("expected 503 from serverC missing ephemeral pool: %v", err)
	}
}

func TestStoragePoolsExcludeFromHealthChecks(t *testing.T) {
	mainStorageCfg := framework.SharedEtcd()
	mainEtcdURL := mainStorageCfg.Transport.ServerList[0]
	secondaryEtcdURL, stopSecondary := startSecondaryEtcd(t)

	cfgPath := writeStoragePoolConfigFile(t, fmt.Sprintf(`apiVersion: apiserver.config.k8s.io/v1alpha1
kind: EtcdStorageConfiguration
defaultPool: default
pools:
  - name: default
    etcd:
      servers: [%q]
      prefix: %q
  - name: ephemeral
    excludeFromHealthChecks: true
    etcd:
      servers: [%q]
      prefix: /ephemeral-health
`, mainEtcdURL, mainStorageCfg.Prefix, secondaryEtcdURL))

	server, err := kubeapiservertesting.StartTestServer(t, nil, []string{
		"--feature-gates=CustomResourceStoragePools=true",
		"--runtime-config=apiextensions.k8s.io/v1alpha1=true",
		"--etcd-storage-config=" + cfgPath,
	}, mainStorageCfg)
	if err != nil {
		t.Fatalf("failed to start apiserver: %v", err)
	}
	defer server.TearDownFn()

	if code := checkHealthEndpoint(t, server.ClientConfig, "/livez"); code != http.StatusOK {
		t.Fatalf("expected /livez 200 before stopping secondary etcd, got %d", code)
	}
	if code := checkHealthEndpoint(t, server.ClientConfig, "/readyz"); code != http.StatusOK {
		t.Fatalf("expected /readyz 200 before stopping secondary etcd, got %d", code)
	}

	stopSecondary()

	if code := checkHealthEndpoint(t, server.ClientConfig, "/livez"); code != http.StatusOK {
		t.Fatalf("expected /livez 200 after stopping excluded pool etcd, got %d", code)
	}
	if code := checkHealthEndpoint(t, server.ClientConfig, "/readyz"); code != http.StatusOK {
		t.Fatalf("expected /readyz 200 after stopping excluded pool etcd, got %d", code)
	}
}

func TestStoragePoolsRequireEncryption(t *testing.T) {
	mainStorageCfg := framework.SharedEtcd()
	mainEtcdURL := mainStorageCfg.Transport.ServerList[0]
	secureEtcdURL, _ := startSecondaryEtcd(t)

	securePrefix := fmt.Sprintf("/secure-%d", time.Now().UnixNano())
	cfgPath := writeStoragePoolConfigFile(t, fmt.Sprintf(`apiVersion: apiserver.config.k8s.io/v1alpha1
kind: EtcdStorageConfiguration
defaultPool: default
pools:
  - name: default
    etcd:
      servers: [%q]
      prefix: %q
  - name: secure
    requireEncryption: true
    etcd:
      servers: [%q]
      prefix: %q
`, mainEtcdURL, mainStorageCfg.Prefix, secureEtcdURL, securePrefix))

	keySecret := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))
	encCfgPath := filepath.Join(t.TempDir(), "encryption-config.yaml")
	encYAML := fmt.Sprintf(`apiVersion: apiserver.config.k8s.io/v1
kind: EncryptionConfiguration
resources:
  - resources:
      - encryptedwidgets.enc.example.com
    providers:
      - aescbc:
          keys:
            - name: key1
              secret: %s
      - identity: {}
`, keySecret)
	if err := os.WriteFile(encCfgPath, []byte(encYAML), 0600); err != nil {
		t.Fatalf("failed to write encryption config: %v", err)
	}

	server, err := kubeapiservertesting.StartTestServer(t, nil, []string{
		"--feature-gates=CustomResourceStoragePools=true",
		"--runtime-config=apiextensions.k8s.io/v1alpha1=true",
		"--etcd-storage-config=" + cfgPath,
		"--encryption-provider-config=" + encCfgPath,
	}, mainStorageCfg)
	if err != nil {
		t.Fatalf("failed to start apiserver: %v", err)
	}
	defer server.TearDownFn()

	ctx := context.Background()
	apiextClient := apiextensionsclient.NewForConfigOrDie(server.ClientConfig)
	dynClient := dynamic.NewForConfigOrDie(server.ClientConfig)
	secureEtcd := newEtcdClient(t, secureEtcdURL)

	_, err = apiextClient.ApiextensionsV1().CustomResourceDefinitions().Create(ctx, makePoolCRD("enc.example.com", "plainwidgets", "plainwidget", "PlainWidget", "PlainWidgetList"), metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	waitForCRDEstablished(t, apiextClient, "plainwidgets.enc.example.com")

	_, err = apiextClient.ApiextensionsV1alpha1().CustomResourceStorageBindings().Create(ctx, &apiextensionsv1alpha1.CustomResourceStorageBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "bind-plain"},
		Spec: apiextensionsv1alpha1.CustomResourceStorageBindingSpec{
			Match:    apiextensionsv1alpha1.CustomResourceStorageMatch{Group: "enc.example.com", Resource: "plainwidgets"},
			PoolName: "secure",
		},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	waitForBindingCondition(t, apiextClient, "bind-plain", apiextensionsv1alpha1.CustomResourceStorageBindingConditionApplied, metav1.ConditionFalse, apiextensionsv1alpha1.AppliedReasonEncryptionRequired)

	_, err = apiextClient.ApiextensionsV1().CustomResourceDefinitions().Create(ctx, makePoolCRD("enc.example.com", "encryptedwidgets", "encryptedwidget", "EncryptedWidget", "EncryptedWidgetList"), metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	waitForCRDEstablished(t, apiextClient, "encryptedwidgets.enc.example.com")

	_, err = apiextClient.ApiextensionsV1alpha1().CustomResourceStorageBindings().Create(ctx, &apiextensionsv1alpha1.CustomResourceStorageBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "bind-encrypted"},
		Spec: apiextensionsv1alpha1.CustomResourceStorageBindingSpec{
			Match:    apiextensionsv1alpha1.CustomResourceStorageMatch{Group: "enc.example.com", Resource: "encryptedwidgets"},
			PoolName: "secure",
		},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	waitForBindingCondition(t, apiextClient, "bind-encrypted", apiextensionsv1alpha1.CustomResourceStorageBindingConditionApplied, metav1.ConditionTrue, "")
	waitForCRDStorage(t, apiextClient, "encryptedwidgets.enc.example.com", "secure", apiextensionsv1.CustomResourceDefinitionStoragePhasePending)

	encGVR := schema.GroupVersionResource{Group: "enc.example.com", Version: "v1", Resource: "encryptedwidgets"}
	_, err = dynClient.Resource(encGVR).Create(ctx, newCR("enc.example.com", "EncryptedWidget", "secret-1", "topsecret"), metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("failed to create encrypted CR: %v", err)
	}
	waitForCRDStorage(t, apiextClient, "encryptedwidgets.enc.example.com", "secure", apiextensionsv1.CustomResourceDefinitionStoragePhaseBound)

	resp, err := secureEtcd.Get(ctx, securePrefix+"/enc.example.com/encryptedwidgets/secret-1")
	if err != nil || len(resp.Kvs) != 1 {
		t.Fatalf("expected encrypted CR in secure etcd, got err=%v count=%d", err, len(resp.Kvs))
	}
	if !bytes.HasPrefix(resp.Kvs[0].Value, []byte("k8s:enc:aescbc:v1:")) {
		t.Fatalf("expected aescbc encrypted prefix, got %q", string(resp.Kvs[0].Value[:min(30, len(resp.Kvs[0].Value))]))
	}
}

func TestStoragePoolsFeatureGateToggle(t *testing.T) {
	mainStorageCfg := framework.SharedEtcd()
	mainEtcdURL := mainStorageCfg.Transport.ServerList[0]
	secondaryEtcdURL, _ := startSecondaryEtcd(t)

	mainPrefix := mainStorageCfg.Prefix
	ephemeralPrefix := fmt.Sprintf("/ephemeral-toggle-%d", time.Now().UnixNano())
	cfgPath := writeStoragePoolConfigFile(t, fmt.Sprintf(`apiVersion: apiserver.config.k8s.io/v1alpha1
kind: EtcdStorageConfiguration
defaultPool: default
pools:
  - name: default
    etcd:
      servers: [%q]
      prefix: %q
  - name: ephemeral
    etcd:
      servers: [%q]
      prefix: %q
`, mainEtcdURL, mainPrefix, secondaryEtcdURL, ephemeralPrefix))

	ctx := context.Background()
	boundGVR := schema.GroupVersionResource{Group: "toggle.example.com", Version: "v1", Resource: "boundwidgets"}
	pendingGVR := schema.GroupVersionResource{Group: "toggle.example.com", Version: "v1", Resource: "pendingwidgets"}

	server1, err := kubeapiservertesting.StartTestServer(t, nil, []string{
		"--feature-gates=CustomResourceStoragePools=true",
		"--runtime-config=apiextensions.k8s.io/v1alpha1=true",
		"--etcd-storage-config=" + cfgPath,
	}, mainStorageCfg)
	if err != nil {
		t.Fatalf("failed to start server1: %v", err)
	}
	apiext1 := apiextensionsclient.NewForConfigOrDie(server1.ClientConfig)
	dyn1 := dynamic.NewForConfigOrDie(server1.ClientConfig)

	_, err = apiext1.ApiextensionsV1alpha1().CustomResourceStorageBindings().Create(ctx, &apiextensionsv1alpha1.CustomResourceStorageBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "toggle-binding"},
		Spec: apiextensionsv1alpha1.CustomResourceStorageBindingSpec{
			Match:    apiextensionsv1alpha1.CustomResourceStorageMatch{Group: "toggle.example.com"},
			PoolName: "ephemeral",
		},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	waitForBindingCondition(t, apiext1, "toggle-binding", apiextensionsv1alpha1.CustomResourceStorageBindingConditionPoolAvailable, metav1.ConditionTrue, "")

	_, err = apiext1.ApiextensionsV1().CustomResourceDefinitions().Create(ctx, makePoolCRD("toggle.example.com", "boundwidgets", "boundwidget", "BoundWidget", "BoundWidgetList"), metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = apiext1.ApiextensionsV1().CustomResourceDefinitions().Create(ctx, makePoolCRD("toggle.example.com", "pendingwidgets", "pendingwidget", "PendingWidget", "PendingWidgetList"), metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	waitForCRDEstablished(t, apiext1, "boundwidgets.toggle.example.com")
	waitForCRDEstablished(t, apiext1, "pendingwidgets.toggle.example.com")
	waitForCRDStorage(t, apiext1, "pendingwidgets.toggle.example.com", "ephemeral", apiextensionsv1.CustomResourceDefinitionStoragePhasePending)

	_, err = dyn1.Resource(boundGVR).Create(ctx, newCR("toggle.example.com", "BoundWidget", "bw1", "persisted"), metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	waitForCRDStorage(t, apiext1, "boundwidgets.toggle.example.com", "ephemeral", apiextensionsv1.CustomResourceDefinitionStoragePhaseBound)
	server1.TearDownFn()

	server2, err := kubeapiservertesting.StartTestServer(t, nil, []string{
		"--feature-gates=CustomResourceStoragePools=false",
	}, mainStorageCfg)
	if err != nil {
		t.Fatalf("failed to start server2: %v", err)
	}
	apiext2 := apiextensionsclient.NewForConfigOrDie(server2.ClientConfig)
	dyn2 := dynamic.NewForConfigOrDie(server2.ClientConfig)

	if _, err := dyn2.Resource(boundGVR).List(ctx, metav1.ListOptions{}); !apierrors.IsServiceUnavailable(err) {
		t.Fatalf("expected 503 for Bound non-default CRD with feature disabled, got %v", err)
	}

	_, err = dyn2.Resource(pendingGVR).Create(ctx, newCR("toggle.example.com", "PendingWidget", "pw1", "defaulted"), metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("expected Pending CRD to bind to default pool with feature disabled, got %v", err)
	}
	waitForCRDStorage(t, apiext2, "pendingwidgets.toggle.example.com", "", apiextensionsv1.CustomResourceDefinitionStoragePhaseBound)
	server2.TearDownFn()

	server3, err := kubeapiservertesting.StartTestServer(t, nil, []string{
		"--feature-gates=CustomResourceStoragePools=true",
		"--runtime-config=apiextensions.k8s.io/v1alpha1=true",
		"--etcd-storage-config=" + cfgPath,
	}, mainStorageCfg)
	if err != nil {
		t.Fatalf("failed to start server3: %v", err)
	}
	defer server3.TearDownFn()

	dyn3 := dynamic.NewForConfigOrDie(server3.ClientConfig)
	got, err := dyn3.Resource(boundGVR).Get(ctx, "bw1", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("expected bound CR to be served again after re-enabling feature, got %v", err)
	}
	if got.GetName() != "bw1" {
		t.Fatalf("unexpected object: %+v", got)
	}
}
