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
	"time"

	"sigs.k8s.io/structured-merge-diff/v7/fieldpath"

	"k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apiserver/pkg/registry/generic"
	genericregistry "k8s.io/apiserver/pkg/registry/generic/registry"
	"k8s.io/apiserver/pkg/registry/rest"
)

type REST struct {
	*genericregistry.Store
}

func NewREST(scheme *runtime.Scheme, optsGetter generic.RESTOptionsGetter) (*REST, error) {
	s := NewStrategy(scheme)
	store := &genericregistry.Store{
		NewFunc:                   func() runtime.Object { return &apiextensions.CustomResourceStorageBinding{} },
		NewListFunc:               func() runtime.Object { return &apiextensions.CustomResourceStorageBindingList{} },
		PredicateFunc:             MatchCustomResourceStorageBinding,
		DefaultQualifiedResource:  apiextensions.Resource("customresourcestoragebindings"),
		SingularQualifiedResource: apiextensions.Resource("customresourcestoragebinding"),

		CreateStrategy:      s,
		UpdateStrategy:      s,
		DeleteStrategy:      s,
		ResetFieldsStrategy: s,

		TableConvertor: &tableConvertor{},
	}
	options := &generic.StoreOptions{RESTOptions: optsGetter, AttrFunc: GetAttrs}
	if err := store.CompleteWithOptions(options); err != nil {
		return nil, err
	}
	return &REST{store}, nil
}

func NewStatusREST(scheme *runtime.Scheme, restStorage *REST) *StatusREST {
	statusStore := *restStorage.Store
	statusStore.CreateStrategy = nil
	statusStore.DeleteStrategy = nil
	s := NewStatusStrategy(scheme)
	statusStore.UpdateStrategy = s
	statusStore.ResetFieldsStrategy = s
	return &StatusREST{store: &statusStore}
}

type StatusREST struct {
	store *genericregistry.Store
}

var _ = rest.Patcher(&StatusREST{})

func (r *StatusREST) New() runtime.Object {
	return &apiextensions.CustomResourceStorageBinding{}
}

func (r *StatusREST) Destroy() {}

func (r *StatusREST) Get(ctx context.Context, name string, options *metav1.GetOptions) (runtime.Object, error) {
	return r.store.Get(ctx, name, options)
}

func (r *StatusREST) Update(ctx context.Context, name string, objInfo rest.UpdatedObjectInfo, createValidation rest.ValidateObjectFunc, updateValidation rest.ValidateObjectUpdateFunc, forceAllowCreate bool, options *metav1.UpdateOptions) (runtime.Object, bool, error) {
	return r.store.Update(ctx, name, objInfo, createValidation, updateValidation, false, options)
}

func (r *StatusREST) GetResetFields() map[fieldpath.APIVersion]*fieldpath.Set {
	return r.store.GetResetFields()
}

type tableConvertor struct{}

func (c *tableConvertor) ConvertToTable(ctx context.Context, obj runtime.Object, tableOpts runtime.Object) (*metav1.Table, error) {
	table := &metav1.Table{}
	if opt, _ := tableOpts.(*metav1.TableOptions); opt == nil || !opt.NoHeaders {
		table.ColumnDefinitions = []metav1.TableColumnDefinition{
			{Name: "Name", Type: "string", Format: "name"},
			{Name: "Group", Type: "string"},
			{Name: "Resource", Type: "string"},
			{Name: "Pool", Type: "string"},
			{Name: "Available", Type: "string"},
			{Name: "Applied", Type: "string"},
			{Name: "Created At", Type: "date"},
		}
	}
	addRow := func(b *apiextensions.CustomResourceStorageBinding) {
		resource := b.Spec.Match.Resource
		if resource == "" {
			resource = "*"
		}
		table.Rows = append(table.Rows, metav1.TableRow{
			Object: runtime.RawExtension{Object: b},
			Cells: []interface{}{
				b.Name,
				b.Spec.Match.Group,
				resource,
				b.Spec.PoolName,
				conditionStatus(b.Status.Conditions, apiextensions.CustomResourceStorageBindingConditionPoolAvailable),
				conditionStatus(b.Status.Conditions, apiextensions.CustomResourceStorageBindingConditionApplied),
				b.CreationTimestamp.Time.UTC().Format(time.RFC3339),
			},
		})
	}
	switch {
	case meta.IsListType(obj):
		_ = meta.EachListItem(obj, func(item runtime.Object) error {
			if b, ok := item.(*apiextensions.CustomResourceStorageBinding); ok {
				addRow(b)
			}
			return nil
		})
	default:
		if b, ok := obj.(*apiextensions.CustomResourceStorageBinding); ok {
			addRow(b)
		}
	}
	if l, err := meta.ListAccessor(obj); err == nil {
		table.ResourceVersion = l.GetResourceVersion()
		table.Continue = l.GetContinue()
		table.RemainingItemCount = l.GetRemainingItemCount()
	} else if m, err := meta.CommonAccessor(obj); err == nil {
		table.ResourceVersion = m.GetResourceVersion()
	}
	return table, nil
}

func conditionStatus(conditions []metav1.Condition, condType string) string {
	for _, c := range conditions {
		if c.Type == condType {
			return string(c.Status)
		}
	}
	return "Unknown"
}
