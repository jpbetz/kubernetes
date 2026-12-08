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
	"fmt"
	"net/url"
	"strings"

	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/sets"
	apimachineryvalidation "k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/apiserver/pkg/apis/apiserver"
)

func ValidateEtcdStorageConfiguration(config *apiserver.EtcdStorageConfiguration) field.ErrorList {
	allErrs := field.ErrorList{}
	if config == nil {
		return append(allErrs, field.Required(field.NewPath(""), "configuration is required"))
	}

	poolsPath := field.NewPath("pools")
	if len(config.Pools) == 0 {
		allErrs = append(allErrs, field.Required(poolsPath, "at least one pool must be configured"))
	}

	poolNames := sets.New[string]()
	for i, pool := range config.Pools {
		p := poolsPath.Index(i)
		if pool.Name == "" {
			allErrs = append(allErrs, field.Required(p.Child("name"), "pool name is required"))
		} else {
			for _, msg := range apimachineryvalidation.IsDNS1123Label(pool.Name) {
				allErrs = append(allErrs, field.Invalid(p.Child("name"), pool.Name, msg))
			}
			if poolNames.Has(pool.Name) {
				allErrs = append(allErrs, field.Duplicate(p.Child("name"), pool.Name))
			}
			poolNames.Insert(pool.Name)
		}
		allErrs = append(allErrs, validateEtcdPoolConfig(p.Child("etcd"), &pool.Etcd)...)
	}

	defaultPoolPath := field.NewPath("defaultPool")
	if config.DefaultPool == "" {
		allErrs = append(allErrs, field.Required(defaultPoolPath, "defaultPool is required"))
	} else if !poolNames.Has(config.DefaultPool) {
		allErrs = append(allErrs, field.Invalid(defaultPoolPath, config.DefaultPool, "must reference a configured pool"))
	}

	overridesPath := field.NewPath("overrides")
	seenResources := sets.New[schema.GroupResource]()
	for i, override := range config.Overrides {
		o := overridesPath.Index(i)
		if override.Pool == "" {
			allErrs = append(allErrs, field.Required(o.Child("pool"), "pool is required"))
		} else if !poolNames.Has(override.Pool) {
			allErrs = append(allErrs, field.Invalid(o.Child("pool"), override.Pool, "must reference a configured pool"))
		}
		if len(override.Resources) == 0 {
			allErrs = append(allErrs, field.Required(o.Child("resources"), "at least one resource must be specified"))
		}
		for j, res := range override.Resources {
			rPath := o.Child("resources").Index(j)
			gr, err := ParseEtcdStorageOverrideResource(res)
			if err != nil {
				allErrs = append(allErrs, field.Invalid(rPath, res, err.Error()))
				continue
			}
			if seenResources.Has(gr) {
				allErrs = append(allErrs, field.Duplicate(rPath, res))
			}
			seenResources.Insert(gr)
		}
	}

	return allErrs
}

func validateEtcdPoolConfig(fldPath *field.Path, cfg *apiserver.EtcdPoolConfig) field.ErrorList {
	allErrs := field.ErrorList{}
	if len(cfg.Servers) == 0 {
		allErrs = append(allErrs, field.Required(fldPath.Child("servers"), "at least one server must be specified"))
	}
	for i, s := range cfg.Servers {
		if s == "" {
			allErrs = append(allErrs, field.Required(fldPath.Child("servers").Index(i), "server URL must not be empty"))
			continue
		}
		u, err := url.ParseRequestURI(s)
		if err != nil || u.Scheme == "" || (u.Host == "" && u.Path == "") {
			allErrs = append(allErrs, field.Invalid(fldPath.Child("servers").Index(i), s, "must be a valid URL with scheme and host"))
		}
	}

	if cfg.TLS != nil {
		tlsPath := fldPath.Child("tls")
		if (cfg.TLS.CertFile == "") != (cfg.TLS.KeyFile == "") {
			allErrs = append(allErrs, field.Invalid(tlsPath, "", "certFile and keyFile must both be set or both be empty"))
		}
	}

	if cfg.CompactionInterval != nil && cfg.CompactionInterval.Duration < 0 {
		allErrs = append(allErrs, field.Invalid(fldPath.Child("compactionInterval"), cfg.CompactionInterval.Duration, "must be non-negative"))
	}
	if cfg.HealthcheckTimeout != nil && cfg.HealthcheckTimeout.Duration <= 0 {
		allErrs = append(allErrs, field.Invalid(fldPath.Child("healthcheckTimeout"), cfg.HealthcheckTimeout.Duration, "must be positive"))
	}
	if cfg.ReadycheckTimeout != nil && cfg.ReadycheckTimeout.Duration <= 0 {
		allErrs = append(allErrs, field.Invalid(fldPath.Child("readycheckTimeout"), cfg.ReadycheckTimeout.Duration, "must be positive"))
	}
	if cfg.DBMetricPollInterval != nil && cfg.DBMetricPollInterval.Duration < 0 {
		allErrs = append(allErrs, field.Invalid(fldPath.Child("dbMetricPollInterval"), cfg.DBMetricPollInterval.Duration, "must be non-negative"))
	}
	if cfg.LeaseReuseDurationSeconds != nil && *cfg.LeaseReuseDurationSeconds < 0 {
		allErrs = append(allErrs, field.Invalid(fldPath.Child("leaseReuseDurationSeconds"), *cfg.LeaseReuseDurationSeconds, "must be non-negative"))
	}

	return allErrs
}

func ParseEtcdStorageOverrideResource(resource string) (schema.GroupResource, error) {
	parts := strings.Split(resource, "/")
	if len(parts) != 2 || parts[1] == "" {
		return schema.GroupResource{}, fmt.Errorf("must be of format group/resource")
	}
	return schema.GroupResource{Group: parts[0], Resource: parts[1]}, nil
}
