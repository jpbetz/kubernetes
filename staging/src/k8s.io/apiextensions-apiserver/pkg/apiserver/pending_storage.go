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
	"context"
	"strconv"
	"sync"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/apiserver/pkg/registry/generic"
	"k8s.io/apiserver/pkg/storage"
	"k8s.io/apiserver/pkg/storage/storagebackend"
	"k8s.io/apiserver/pkg/storage/storagebackend/factory"
	"k8s.io/client-go/tools/cache"
)

type pendingRESTOptionsGetter struct {
	delegate          generic.RESTOptionsGetter
	listRV            uint64
	gvk               schema.GroupVersionKind
	bindAndGetStorage func(ctx context.Context) (storage.Interface, error)
}

func (g pendingRESTOptionsGetter) GetRESTOptions(resource schema.GroupResource, example runtime.Object) (generic.RESTOptions, error) {
	opts, err := g.delegate.GetRESTOptions(resource, example)
	if err != nil {
		return opts, err
	}
	opts.CountMetricPollPeriod = 0
	opts.Decorator = func(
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
		s := &pendingBackendStorage{
			versioner:         storage.APIObjectVersioner{},
			listRV:            g.listRV,
			gvk:               g.gvk,
			newFunc:           newFunc,
			bindAndGetStorage: g.bindAndGetStorage,
			watches:           map[*pendingWatch]struct{}{},
		}
		return s, s.closeWatches, nil
	}
	return opts, nil
}

type pendingBackendStorage struct {
	versioner         storage.Versioner
	listRV            uint64
	gvk               schema.GroupVersionKind
	newFunc           func() runtime.Object
	bindAndGetStorage func(ctx context.Context) (storage.Interface, error)

	mu      sync.Mutex
	closed  bool
	watches map[*pendingWatch]struct{}
}

var _ storage.Interface = &pendingBackendStorage{}

func (p *pendingBackendStorage) Versioner() storage.Versioner {
	return p.versioner
}

func (p *pendingBackendStorage) Create(ctx context.Context, key string, obj, out runtime.Object, ttl uint64) error {
	realStorage, err := p.bindAndGetStorage(ctx)
	if err != nil {
		return err
	}
	p.closeWatches()
	return realStorage.Create(ctx, key, obj, out, ttl)
}

func (p *pendingBackendStorage) Delete(ctx context.Context, key string, out runtime.Object, preconditions *storage.Preconditions, validateDeletion storage.ValidateObjectFunc, cachedExistingObject runtime.Object, opts storage.DeleteOptions) error {
	return storage.NewKeyNotFoundError(key, 0)
}

func (p *pendingBackendStorage) Watch(ctx context.Context, key string, opts storage.ListOptions) (watch.Interface, error) {
	w := &pendingWatch{
		parent: p,
		ch:     make(chan watch.Event, 1),
	}

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		close(w.ch)
		return w, nil
	}
	p.watches[w] = struct{}{}
	p.mu.Unlock()

	if opts.SendInitialEvents != nil && *opts.SendInitialEvents {
		bookmark := &unstructured.Unstructured{}
		bookmark.SetGroupVersionKind(p.gvk)
		bookmark.SetResourceVersion(strconv.FormatUint(p.listRV, 10))
		bookmark.SetAnnotations(map[string]string{
			metav1.InitialEventsAnnotationKey: "true",
		})
		w.ch <- watch.Event{Type: watch.Bookmark, Object: bookmark}
	}

	go func() {
		<-ctx.Done()
		w.Stop()
	}()

	return w, nil
}

func (p *pendingBackendStorage) Get(ctx context.Context, key string, opts storage.GetOptions, objPtr runtime.Object) error {
	if opts.IgnoreNotFound {
		return nil
	}
	return storage.NewKeyNotFoundError(key, 0)
}

func (p *pendingBackendStorage) GetList(ctx context.Context, key string, opts storage.ListOptions, listObj runtime.Object) error {
	return p.versioner.UpdateList(listObj, p.listRV, "", nil)
}

func (p *pendingBackendStorage) GuaranteedUpdate(ctx context.Context, key string, destination runtime.Object, ignoreNotFound bool, preconditions *storage.Preconditions, tryUpdate storage.UpdateFunc, cachedExistingObject runtime.Object) error {
	if !ignoreNotFound {
		return storage.NewKeyNotFoundError(key, 0)
	}
	current := p.newFunc()
	if err := preconditions.Check(key, current); err != nil {
		return err
	}
	updated, ttlPtr, err := tryUpdate(current, storage.ResponseMeta{})
	if err != nil {
		return err
	}
	realStorage, err := p.bindAndGetStorage(ctx)
	if err != nil {
		return err
	}
	p.closeWatches()
	var ttl uint64
	if ttlPtr != nil {
		ttl = *ttlPtr
	}
	err = realStorage.Create(ctx, key, updated, destination, ttl)
	if storage.IsExist(err) {
		return realStorage.GuaranteedUpdate(ctx, key, destination, ignoreNotFound, preconditions, tryUpdate, cachedExistingObject)
	}
	return err
}

func (p *pendingBackendStorage) Stats(ctx context.Context) (storage.Stats, error) {
	return storage.Stats{}, nil
}

func (p *pendingBackendStorage) ReadinessCheck() error {
	return nil
}

func (p *pendingBackendStorage) RequestWatchProgress(ctx context.Context) error {
	return nil
}

func (p *pendingBackendStorage) GetCurrentResourceVersion(ctx context.Context) (uint64, error) {
	return p.listRV, nil
}

func (p *pendingBackendStorage) EnableResourceSizeEstimation(storage.KeysFunc) error {
	return nil
}

func (p *pendingBackendStorage) CompactRevision() int64 {
	return 0
}

func (p *pendingBackendStorage) closeWatches() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	watches := make([]*pendingWatch, 0, len(p.watches))
	for w := range p.watches {
		watches = append(watches, w)
	}
	p.watches = nil
	p.mu.Unlock()

	for _, w := range watches {
		w.closeChan()
	}
}

type pendingWatch struct {
	parent *pendingBackendStorage
	ch     chan watch.Event
	once   sync.Once
}

func (w *pendingWatch) Stop() {
	w.parent.mu.Lock()
	delete(w.parent.watches, w)
	w.parent.mu.Unlock()
	w.closeChan()
}

func (w *pendingWatch) closeChan() {
	w.once.Do(func() {
		close(w.ch)
	})
}

func (w *pendingWatch) ResultChan() <-chan watch.Event {
	return w.ch
}
