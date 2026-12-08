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

package validation

import (
	"k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apimachineryvalidation "k8s.io/apimachinery/pkg/api/validation"
	utilvalidation "k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

func ValidateCustomResourceStorageBinding(obj *apiextensions.CustomResourceStorageBinding) field.ErrorList {
	allErrs := apimachineryvalidation.ValidateObjectMeta(&obj.ObjectMeta, false, apimachineryvalidation.NameIsDNSSubdomain, field.NewPath("metadata"))
	allErrs = append(allErrs, validateCustomResourceStorageBindingSpec(&obj.Spec, field.NewPath("spec"))...)
	return allErrs
}

func validateCustomResourceStorageBindingSpec(spec *apiextensions.CustomResourceStorageBindingSpec, fldPath *field.Path) field.ErrorList {
	allErrs := field.ErrorList{}
	matchPath := fldPath.Child("match")
	if spec.Match.Group == "" {
		allErrs = append(allErrs, field.Required(matchPath.Child("group"), "group is required"))
	} else {
		for _, msg := range utilvalidation.IsDNS1123Subdomain(spec.Match.Group) {
			allErrs = append(allErrs, field.Invalid(matchPath.Child("group"), spec.Match.Group, msg))
		}
	}
	if spec.Match.Resource != "" {
		for _, msg := range utilvalidation.IsDNS1035Label(spec.Match.Resource) {
			allErrs = append(allErrs, field.Invalid(matchPath.Child("resource"), spec.Match.Resource, msg))
		}
	}
	if spec.PoolName == "" {
		allErrs = append(allErrs, field.Required(fldPath.Child("poolName"), "poolName is required"))
	} else {
		for _, msg := range utilvalidation.IsDNS1123Label(spec.PoolName) {
			allErrs = append(allErrs, field.Invalid(fldPath.Child("poolName"), spec.PoolName, msg))
		}
	}
	return allErrs
}

func ValidateCustomResourceStorageBindingUpdate(newObj, oldObj *apiextensions.CustomResourceStorageBinding) field.ErrorList {
	allErrs := apimachineryvalidation.ValidateObjectMetaUpdate(&newObj.ObjectMeta, &oldObj.ObjectMeta, field.NewPath("metadata"))
	if !apiequality.Semantic.DeepEqual(newObj.Spec, oldObj.Spec) {
		allErrs = append(allErrs, field.Invalid(field.NewPath("spec"), newObj.Spec, "field is immutable"))
	}
	return allErrs
}

func ValidateCustomResourceStorageBindingStatusUpdate(newObj, oldObj *apiextensions.CustomResourceStorageBinding) field.ErrorList {
	return apimachineryvalidation.ValidateObjectMetaUpdate(&newObj.ObjectMeta, &oldObj.ObjectMeta, field.NewPath("metadata"))
}

func validateCustomResourceDefinitionStorageStatus(storage *apiextensions.CustomResourceDefinitionStorageStatus, fldPath *field.Path) field.ErrorList {
	if storage == nil {
		return nil
	}
	allErrs := field.ErrorList{}
	if storage.Pool != "" {
		for _, msg := range utilvalidation.IsDNS1123Label(storage.Pool) {
			allErrs = append(allErrs, field.Invalid(fldPath.Child("pool"), storage.Pool, msg))
		}
	}
	switch storage.Phase {
	case apiextensions.CustomResourceDefinitionStoragePhasePending, apiextensions.CustomResourceDefinitionStoragePhaseBound:
	default:
		allErrs = append(allErrs, field.NotSupported(fldPath.Child("phase"), storage.Phase, []string{
			string(apiextensions.CustomResourceDefinitionStoragePhasePending),
			string(apiextensions.CustomResourceDefinitionStoragePhaseBound),
		}))
	}
	return allErrs
}

func validateCustomResourceDefinitionStorageStatusUpdate(newStorage, oldStorage *apiextensions.CustomResourceDefinitionStorageStatus, fldPath *field.Path) field.ErrorList {
	allErrs := validateCustomResourceDefinitionStorageStatus(newStorage, fldPath)
	if oldStorage == nil {
		return allErrs
	}
	if newStorage == nil {
		return append(allErrs, field.Invalid(fldPath, newStorage, "cannot be cleared once set"))
	}
	if oldStorage.Phase == apiextensions.CustomResourceDefinitionStoragePhaseBound && !apiequality.Semantic.DeepEqual(newStorage, oldStorage) {
		return append(allErrs, field.Invalid(fldPath, newStorage, "storage pool and phase are immutable once Bound"))
	}
	return allErrs
}
