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
	"fmt"
	"sort"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apiextensionsv1alpha1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1alpha1"
	clientset "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset"
	v1informers "k8s.io/apiextensions-apiserver/pkg/client/informers/externalversions/apiextensions/v1"
	v1alpha1informers "k8s.io/apiextensions-apiserver/pkg/client/informers/externalversions/apiextensions/v1alpha1"
	v1listers "k8s.io/apiextensions-apiserver/pkg/client/listers/apiextensions/v1"
	v1alpha1listers "k8s.io/apiextensions-apiserver/pkg/client/listers/apiextensions/v1alpha1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/apimachinery/pkg/util/wait"
	serverstorage "k8s.io/apiserver/pkg/server/storage"
	coordinationv1informers "k8s.io/client-go/informers/coordination/v1"
	coordinationv1listers "k8s.io/client-go/listers/coordination/v1"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/util/workqueue"
	"k8s.io/klog/v2"
)

const (
	identityLeaseComponentLabelKey = "apiserver.kubernetes.io/identity"
	syncKey                        = "sync"
)

type LocalPoolInfo interface {
	DefaultPoolName() string
	HasPool(pool string) bool
	PoolRequiresEncryption(pool string) bool
	IsResourceEncrypted(resource schema.GroupResource) bool
	StoragePoolTracker() *serverstorage.StoragePoolTracker
}

type Controller struct {
	crdClient     clientset.Interface
	crdLister     v1listers.CustomResourceDefinitionLister
	crdSynced     cache.InformerSynced
	bindingLister v1alpha1listers.CustomResourceStorageBindingLister
	bindingSynced cache.InformerSynced
	leaseLister   coordinationv1listers.LeaseLister
	leaseSynced   cache.InformerSynced
	localPools    LocalPoolInfo
	apiServerID   string
	now           func() time.Time
	queue         workqueue.TypedRateLimitingInterface[string]
}

func NewController(
	bindingInformer v1alpha1informers.CustomResourceStorageBindingInformer,
	crdInformer v1informers.CustomResourceDefinitionInformer,
	leaseInformer coordinationv1informers.LeaseInformer,
	crdClient clientset.Interface,
	localPools LocalPoolInfo,
	apiServerID string,
) *Controller {
	c := &Controller{
		crdClient:     crdClient,
		crdLister:     crdInformer.Lister(),
		crdSynced:     crdInformer.Informer().HasSynced,
		bindingLister: bindingInformer.Lister(),
		bindingSynced: bindingInformer.Informer().HasSynced,
		localPools:    localPools,
		apiServerID:   apiServerID,
		now:           time.Now,
		queue: workqueue.NewTypedRateLimitingQueueWithConfig(
			workqueue.DefaultTypedControllerRateLimiter[string](),
			workqueue.TypedRateLimitingQueueConfig[string]{Name: "storage_pool_binding"},
		),
	}

	enqueue := func(_ interface{}) {
		c.queue.Add(syncKey)
	}
	enqueueUpdate := func(_, _ interface{}) {
		c.queue.Add(syncKey)
	}

	bindingInformer.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    enqueue,
		UpdateFunc: enqueueUpdate,
		DeleteFunc: enqueue,
	})
	crdInformer.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    enqueue,
		UpdateFunc: enqueueUpdate,
		DeleteFunc: enqueue,
	})
	if leaseInformer != nil {
		c.leaseLister = leaseInformer.Lister()
		c.leaseSynced = leaseInformer.Informer().HasSynced
		leaseInformer.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
			AddFunc:    c.onLeaseEvent,
			UpdateFunc: func(_, newObj interface{}) { c.onLeaseEvent(newObj) },
			DeleteFunc: c.onLeaseEvent,
		})
	}
	return c
}

func (c *Controller) onLeaseEvent(obj interface{}) {
	lease, ok := obj.(*coordinationv1.Lease)
	if !ok {
		tombstone, ok := obj.(cache.DeletedFinalStateUnknown)
		if !ok {
			return
		}
		lease, ok = tombstone.Obj.(*coordinationv1.Lease)
		if !ok {
			return
		}
	}
	if lease.Namespace != metav1.NamespaceSystem {
		return
	}
	if _, ok := lease.Labels[identityLeaseComponentLabelKey]; !ok {
		return
	}
	c.queue.Add(syncKey)
}

func (c *Controller) Run(ctx context.Context) {
	defer utilruntime.HandleCrash()
	defer c.queue.ShutDown()

	syncs := []cache.InformerSynced{c.bindingSynced, c.crdSynced}
	if c.leaseSynced != nil {
		syncs = append(syncs, c.leaseSynced)
	}
	if !cache.WaitForCacheSync(ctx.Done(), syncs...) {
		return
	}

	go wait.UntilWithContext(ctx, func(ctx context.Context) {
		c.queue.Add(syncKey)
	}, 5*time.Second)

	go wait.UntilWithContext(ctx, c.runWorker, time.Second)
	<-ctx.Done()
}

func (c *Controller) runWorker(ctx context.Context) {
	for c.processNextWorkItem(ctx) {
	}
}

func (c *Controller) processNextWorkItem(ctx context.Context) bool {
	key, quit := c.queue.Get()
	if quit {
		return false
	}
	defer c.queue.Done(key)

	if err := c.reconcile(ctx); err != nil {
		utilruntime.HandleError(fmt.Errorf("storage binding reconciliation failed: %w", err))
		c.queue.AddRateLimited(key)
		return true
	}
	c.queue.Forget(key)
	return true
}

func (c *Controller) ResolveInitialPool(group, plural string) string {
	if c == nil || !c.bindingSynced() {
		return ""
	}
	bindings, err := c.bindingLister.List(labels.Everything())
	if err != nil || len(bindings) == 0 {
		return ""
	}
	winner := selectBindingForCRD(bindings, group, plural)
	if winner == nil {
		return ""
	}
	if !isConditionTrue(winner.Status.Conditions, apiextensionsv1alpha1.CustomResourceStorageBindingConditionPoolAvailable) {
		availCond := c.computePoolAvailableCondition(winner)
		if availCond.Status != metav1.ConditionTrue {
			return ""
		}
	}
	if c.localPools != nil && c.localPools.PoolRequiresEncryption(winner.Spec.PoolName) &&
		!c.localPools.IsResourceEncrypted(schema.GroupResource{Group: group, Resource: plural}) {
		return ""
	}
	return winner.Spec.PoolName
}

func (c *Controller) reconcile(ctx context.Context) error {
	bindings, err := c.bindingLister.List(labels.Everything())
	if err != nil {
		return err
	}
	crds, err := c.crdLister.List(labels.Everything())
	if err != nil {
		return err
	}

	sort.Slice(bindings, func(i, j int) bool { return bindings[i].Name < bindings[j].Name })
	sort.Slice(crds, func(i, j int) bool { return crds[i].Name < crds[j].Name })

	poolAvailableConds := make(map[string]metav1.Condition, len(bindings))
	for _, b := range bindings {
		poolAvailableConds[b.Name] = c.computePoolAvailableCondition(b)
	}

	effectiveCRDStatus := make(map[string]*apiextensionsv1.CustomResourceDefinitionStorageStatus, len(crds))
	winnersByCRD := make(map[string]*apiextensionsv1alpha1.CustomResourceStorageBinding, len(crds))

	var firstErr error
	for _, crd := range crds {
		effectiveCRDStatus[crd.Name] = crd.Status.Storage.DeepCopy()
		winner := selectBindingForCRD(bindings, crd.Spec.Group, crd.Spec.Names.Plural)
		winnersByCRD[crd.Name] = winner

		if crd.Status.Storage == nil || crd.Status.Storage.Phase != apiextensionsv1.CustomResourceDefinitionStoragePhasePending {
			continue
		}

		desiredPool := crd.Status.Storage.Pool
		shouldUpdate := false

		if winner == nil {
			if crd.Status.Storage.Pool != "" {
				desiredPool = ""
				shouldUpdate = true
			}
		} else if poolAvailableConds[winner.Name].Status == metav1.ConditionTrue {
			gr := schema.GroupResource{Group: crd.Spec.Group, Resource: crd.Spec.Names.Plural}
			if c.localPools == nil || !c.localPools.PoolRequiresEncryption(winner.Spec.PoolName) || c.localPools.IsResourceEncrypted(gr) {
				if crd.Status.Storage.Pool != winner.Spec.PoolName {
					desiredPool = winner.Spec.PoolName
					shouldUpdate = true
				}
			}
		}

		if shouldUpdate {
			updated := crd.DeepCopy()
			updated.Status.Storage.Pool = desiredPool
			res, err := c.crdClient.ApiextensionsV1().CustomResourceDefinitions().UpdateStatus(ctx, updated, metav1.UpdateOptions{})
			if err != nil {
				klog.V(4).InfoS("Failed to update pending CRD storage pool", "crd", crd.Name, "pool", desiredPool, "err", err)
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			effectiveCRDStatus[crd.Name] = res.Status.Storage.DeepCopy()
		}
	}

	defaultPool := ""
	if c.localPools != nil {
		defaultPool = c.localPools.DefaultPoolName()
	}

	for _, b := range bindings {
		poolAvail := poolAvailableConds[b.Name]
		applied := c.computeAppliedCondition(b, poolAvail, crds, effectiveCRDStatus, winnersByCRD, defaultPool)
		if err := c.updateBindingStatus(ctx, b, poolAvail, applied); err != nil {
			if firstErr == nil {
				firstErr = err
			}
		}
	}

	return firstErr
}

func (c *Controller) computePoolAvailableCondition(b *apiextensionsv1alpha1.CustomResourceStorageBinding) metav1.Condition {
	poolName := b.Spec.PoolName
	now := metav1.NewTime(c.now())

	liveLeases := c.liveAPIServerLeases()
	if len(liveLeases) == 0 {
		return c.computeLocalPoolAvailableCondition(b, now)
	}

	var expectedPrefix, expectedClusterID string
	for i, lease := range liveLeases {
		raw := lease.Annotations[serverstorage.AnnotationStoragePools]
		pools, err := serverstorage.ParsePublishedStoragePools(raw)
		if err != nil {
			return metav1.Condition{
				Type:               apiextensionsv1alpha1.CustomResourceStorageBindingConditionPoolAvailable,
				Status:             metav1.ConditionFalse,
				ObservedGeneration: b.Generation,
				LastTransitionTime: now,
				Reason:             apiextensionsv1alpha1.PoolAvailableReasonConfigMismatch,
				Message:            fmt.Sprintf("invalid storage pool annotation on %s: %v", lease.Name, err),
			}
		}
		info, ok := pools[poolName]
		if !ok {
			return metav1.Condition{
				Type:               apiextensionsv1alpha1.CustomResourceStorageBindingConditionPoolAvailable,
				Status:             metav1.ConditionFalse,
				ObservedGeneration: b.Generation,
				LastTransitionTime: now,
				Reason:             apiextensionsv1alpha1.PoolAvailableReasonNotConfigured,
				Message:            fmt.Sprintf("pool %q is not configured on %s", poolName, lease.Name),
			}
		}
		if info.ClusterID == "" {
			return metav1.Condition{
				Type:               apiextensionsv1alpha1.CustomResourceStorageBindingConditionPoolAvailable,
				Status:             metav1.ConditionFalse,
				ObservedGeneration: b.Generation,
				LastTransitionTime: now,
				Reason:             apiextensionsv1alpha1.PoolAvailableReasonConfigMismatch,
				Message:            fmt.Sprintf("pool %q cluster ID is unavailable on %s", poolName, lease.Name),
			}
		}
		if i == 0 {
			expectedPrefix = info.Prefix
			expectedClusterID = info.ClusterID
			continue
		}
		if info.Prefix != expectedPrefix {
			return metav1.Condition{
				Type:               apiextensionsv1alpha1.CustomResourceStorageBindingConditionPoolAvailable,
				Status:             metav1.ConditionFalse,
				ObservedGeneration: b.Generation,
				LastTransitionTime: now,
				Reason:             apiextensionsv1alpha1.PoolAvailableReasonConfigMismatch,
				Message:            fmt.Sprintf("pool %q prefix mismatch on %s", poolName, lease.Name),
			}
		}
		if info.ClusterID != expectedClusterID {
			return metav1.Condition{
				Type:               apiextensionsv1alpha1.CustomResourceStorageBindingConditionPoolAvailable,
				Status:             metav1.ConditionFalse,
				ObservedGeneration: b.Generation,
				LastTransitionTime: now,
				Reason:             apiextensionsv1alpha1.PoolAvailableReasonConfigMismatch,
				Message:            fmt.Sprintf("pool %q etcd cluster ID mismatch on %s", poolName, lease.Name),
			}
		}
	}

	return metav1.Condition{
		Type:               apiextensionsv1alpha1.CustomResourceStorageBindingConditionPoolAvailable,
		Status:             metav1.ConditionTrue,
		ObservedGeneration: b.Generation,
		LastTransitionTime: now,
		Reason:             apiextensionsv1alpha1.PoolAvailableReasonAvailable,
		Message:            fmt.Sprintf("pool %q is available on all apiservers", poolName),
	}
}

func (c *Controller) computeLocalPoolAvailableCondition(b *apiextensionsv1alpha1.CustomResourceStorageBinding, now metav1.Time) metav1.Condition {
	poolName := b.Spec.PoolName
	serverName := c.apiServerID
	if serverName == "" {
		serverName = "local-apiserver"
	}
	if c.localPools == nil || !c.localPools.HasPool(poolName) {
		return metav1.Condition{
			Type:               apiextensionsv1alpha1.CustomResourceStorageBindingConditionPoolAvailable,
			Status:             metav1.ConditionFalse,
			ObservedGeneration: b.Generation,
			LastTransitionTime: now,
			Reason:             apiextensionsv1alpha1.PoolAvailableReasonNotConfigured,
			Message:            fmt.Sprintf("pool %q is not configured on %s", poolName, serverName),
		}
	}
	if tracker := c.localPools.StoragePoolTracker(); tracker != nil {
		tracker.RefreshOnce(context.Background())
		published := tracker.PublishedPools()
		if info, ok := published[poolName]; !ok || info.ClusterID == "" {
			return metav1.Condition{
				Type:               apiextensionsv1alpha1.CustomResourceStorageBindingConditionPoolAvailable,
				Status:             metav1.ConditionFalse,
				ObservedGeneration: b.Generation,
				LastTransitionTime: now,
				Reason:             apiextensionsv1alpha1.PoolAvailableReasonConfigMismatch,
				Message:            fmt.Sprintf("pool %q cluster ID is unavailable on %s", poolName, serverName),
			}
		}
	}
	return metav1.Condition{
		Type:               apiextensionsv1alpha1.CustomResourceStorageBindingConditionPoolAvailable,
		Status:             metav1.ConditionTrue,
		ObservedGeneration: b.Generation,
		LastTransitionTime: now,
		Reason:             apiextensionsv1alpha1.PoolAvailableReasonAvailable,
		Message:            fmt.Sprintf("pool %q is available", poolName),
	}
}

func (c *Controller) liveAPIServerLeases() []*coordinationv1.Lease {
	if c.leaseLister == nil {
		return nil
	}
	all, err := c.leaseLister.Leases(metav1.NamespaceSystem).List(labels.Everything())
	if err != nil {
		return nil
	}
	now := c.now()
	var live []*coordinationv1.Lease
	for _, l := range all {
		if _, ok := l.Labels[identityLeaseComponentLabelKey]; !ok {
			continue
		}
		if l.Spec.RenewTime == nil {
			continue
		}
		dur := 3600 * time.Second
		if l.Spec.LeaseDurationSeconds != nil && *l.Spec.LeaseDurationSeconds > 0 {
			dur = time.Duration(*l.Spec.LeaseDurationSeconds) * time.Second
		}
		if now.After(l.Spec.RenewTime.Time.Add(dur)) {
			continue
		}
		live = append(live, l)
	}
	sort.Slice(live, func(i, j int) bool { return live[i].Name < live[j].Name })
	return live
}

func (c *Controller) computeAppliedCondition(
	b *apiextensionsv1alpha1.CustomResourceStorageBinding,
	poolAvail metav1.Condition,
	crds []*apiextensionsv1.CustomResourceDefinition,
	effectiveStatus map[string]*apiextensionsv1.CustomResourceDefinitionStorageStatus,
	winnersByCRD map[string]*apiextensionsv1alpha1.CustomResourceStorageBinding,
	defaultPool string,
) metav1.Condition {
	now := metav1.NewTime(c.now())
	for _, crd := range crds {
		if !bindingMatchesCRD(b, crd.Spec.Group, crd.Spec.Names.Plural) {
			continue
		}
		st := effectiveStatus[crd.Name]
		phase := apiextensionsv1.CustomResourceDefinitionStoragePhaseBound
		pool := ""
		if st != nil {
			pool = st.Pool
			if st.Phase != "" {
				phase = st.Phase
			}
		}

		if pool == b.Spec.PoolName || (phase == apiextensionsv1.CustomResourceDefinitionStoragePhaseBound && pool == "" && defaultPool != "" && b.Spec.PoolName == defaultPool) {
			continue
		}

		if phase == apiextensionsv1.CustomResourceDefinitionStoragePhaseBound {
			displayPool := pool
			if displayPool == "" {
				displayPool = defaultPool
				if displayPool == "" {
					displayPool = "default"
				}
			}
			return metav1.Condition{
				Type:               apiextensionsv1alpha1.CustomResourceStorageBindingConditionApplied,
				Status:             metav1.ConditionFalse,
				ObservedGeneration: b.Generation,
				LastTransitionTime: now,
				Reason:             apiextensionsv1alpha1.AppliedReasonAlreadyBound,
				Message:            fmt.Sprintf("%s is already bound to pool %q", crd.Name, displayPool),
			}
		}

		if poolAvail.Status != metav1.ConditionTrue {
			return metav1.Condition{
				Type:               apiextensionsv1alpha1.CustomResourceStorageBindingConditionApplied,
				Status:             metav1.ConditionFalse,
				ObservedGeneration: b.Generation,
				LastTransitionTime: now,
				Reason:             apiextensionsv1alpha1.AppliedReasonPoolNotAvailable,
				Message:            fmt.Sprintf("pool %q is not available for %s", b.Spec.PoolName, crd.Name),
			}
		}

		gr := schema.GroupResource{Group: crd.Spec.Group, Resource: crd.Spec.Names.Plural}
		if c.localPools != nil && c.localPools.PoolRequiresEncryption(b.Spec.PoolName) && !c.localPools.IsResourceEncrypted(gr) {
			return metav1.Condition{
				Type:               apiextensionsv1alpha1.CustomResourceStorageBindingConditionApplied,
				Status:             metav1.ConditionFalse,
				ObservedGeneration: b.Generation,
				LastTransitionTime: now,
				Reason:             apiextensionsv1alpha1.AppliedReasonEncryptionRequired,
				Message:            fmt.Sprintf("%s requires encryption to use pool %q", crd.Name, b.Spec.PoolName),
			}
		}

		if winner := winnersByCRD[crd.Name]; winner != nil && winner.Name != b.Name {
			return metav1.Condition{
				Type:               apiextensionsv1alpha1.CustomResourceStorageBindingConditionApplied,
				Status:             metav1.ConditionFalse,
				ObservedGeneration: b.Generation,
				LastTransitionTime: now,
				Reason:             apiextensionsv1alpha1.AppliedReasonBindingConflict,
				Message:            fmt.Sprintf("%s is matched by higher-precedence binding %q", crd.Name, winner.Name),
			}
		}
	}

	return metav1.Condition{
		Type:               apiextensionsv1alpha1.CustomResourceStorageBindingConditionApplied,
		Status:             metav1.ConditionTrue,
		ObservedGeneration: b.Generation,
		LastTransitionTime: now,
		Reason:             apiextensionsv1alpha1.AppliedReasonApplied,
		Message:            "binding applied to all matching custom resource definitions",
	}
}

func (c *Controller) updateBindingStatus(ctx context.Context, b *apiextensionsv1alpha1.CustomResourceStorageBinding, conds ...metav1.Condition) error {
	updated := b.DeepCopy()
	for _, cond := range conds {
		setCondition(&updated.Status.Conditions, cond)
	}
	if apiequality.Semantic.DeepEqual(b.Status.Conditions, updated.Status.Conditions) {
		return nil
	}
	_, err := c.crdClient.ApiextensionsV1alpha1().CustomResourceStorageBindings().UpdateStatus(ctx, updated, metav1.UpdateOptions{})
	return err
}

func setCondition(conditions *[]metav1.Condition, cond metav1.Condition) {
	for i := range *conditions {
		if (*conditions)[i].Type == cond.Type {
			if (*conditions)[i].Status == cond.Status {
				cond.LastTransitionTime = (*conditions)[i].LastTransitionTime
			}
			(*conditions)[i] = cond
			return
		}
	}
	*conditions = append(*conditions, cond)
}

func isConditionTrue(conditions []metav1.Condition, condType string) bool {
	for _, c := range conditions {
		if c.Type == condType {
			return c.Status == metav1.ConditionTrue
		}
	}
	return false
}

func bindingMatchesCRD(b *apiextensionsv1alpha1.CustomResourceStorageBinding, group, plural string) bool {
	if b.Spec.Match.Group != group {
		return false
	}
	return b.Spec.Match.Resource == "" || b.Spec.Match.Resource == plural
}

func selectBindingForCRD(bindings []*apiextensionsv1alpha1.CustomResourceStorageBinding, group, plural string) *apiextensionsv1alpha1.CustomResourceStorageBinding {
	var best *apiextensionsv1alpha1.CustomResourceStorageBinding
	for _, b := range bindings {
		if !bindingMatchesCRD(b, group, plural) {
			continue
		}
		if best == nil || bindingTakesPrecedence(b, best) {
			best = b
		}
	}
	return best
}

func bindingTakesPrecedence(a, b *apiextensionsv1alpha1.CustomResourceStorageBinding) bool {
	aSpecific := a.Spec.Match.Resource != ""
	bSpecific := b.Spec.Match.Resource != ""
	if aSpecific != bSpecific {
		return aSpecific
	}
	if !a.CreationTimestamp.Equal(&b.CreationTimestamp) {
		return a.CreationTimestamp.Before(&b.CreationTimestamp)
	}
	return a.Name < b.Name
}
