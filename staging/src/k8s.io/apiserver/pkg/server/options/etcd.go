/*
Copyright 2016 The Kubernetes Authors.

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

package options

import (
	"context"
	"fmt"
	"net/http"
	goruntime "runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"weak"

	"github.com/spf13/pflag"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/apimachinery/pkg/util/wait"
	apiserverload "k8s.io/apiserver/pkg/apis/apiserver/load"
	apiservervalidation "k8s.io/apiserver/pkg/apis/apiserver/validation"
	genericfeatures "k8s.io/apiserver/pkg/features"
	"k8s.io/apiserver/pkg/registry/generic"
	genericregistry "k8s.io/apiserver/pkg/registry/generic/registry"
	"k8s.io/apiserver/pkg/server"
	"k8s.io/apiserver/pkg/server/healthz"
	"k8s.io/apiserver/pkg/server/options/encryptionconfig"
	encryptionconfigcontroller "k8s.io/apiserver/pkg/server/options/encryptionconfig/controller"
	encryptionconfigmetrics "k8s.io/apiserver/pkg/server/options/encryptionconfig/metrics"
	serverstorage "k8s.io/apiserver/pkg/server/storage"
	"k8s.io/apiserver/pkg/storage/etcd3"
	"k8s.io/apiserver/pkg/storage/etcd3/metrics"
	"k8s.io/apiserver/pkg/storage/storagebackend"
	storagefactory "k8s.io/apiserver/pkg/storage/storagebackend/factory"
	storagevalue "k8s.io/apiserver/pkg/storage/value"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"k8s.io/klog/v2"
)

type EtcdOptions struct {
	StorageConfig                           storagebackend.Config
	EncryptionProviderConfigFilepath        string
	EncryptionProviderConfigAutomaticReload bool

	EtcdServersOverrides  []string
	EtcdStorageConfigFile string
	DefaultPoolName       string
	StoragePools          map[string]serverstorage.StoragePool
	PoolOverrides         map[schema.GroupResource]string

	// To enable protobuf as storage format, it is enough
	// to set it to "application/vnd.kubernetes.protobuf".
	DefaultStorageMediaType string
	DeleteCollectionWorkers int
	EnableGarbageCollection bool

	// Set EnableWatchCache to false to disable all watch caches
	EnableWatchCache bool
	// WatchCacheSizes represents override to a given resource
	WatchCacheSizes []string

	// SkipHealthEndpoints, when true, causes the Apply methods to not set up health endpoints.
	// This allows multiple invocations of the Apply methods without duplication of said endpoints.
	SkipHealthEndpoints bool
}

var etcdFlagSets sync.Map

func recordEtcdFlagSet(s *EtcdOptions, fs *pflag.FlagSet) {
	wp := weak.Make(s)
	etcdFlagSets.Store(wp, fs)
	goruntime.AddCleanup(s, func(k weak.Pointer[EtcdOptions]) {
		etcdFlagSets.Delete(k)
	}, wp)
}

func getEtcdFlagSet(s *EtcdOptions) *pflag.FlagSet {
	if v, ok := etcdFlagSets.Load(weak.Make(s)); ok {
		if fs, ok := v.(*pflag.FlagSet); ok {
			return fs
		}
	}
	return nil
}

var storageTypes = sets.NewString(
	storagebackend.StorageTypeETCD3,
)

func NewEtcdOptions(backendConfig *storagebackend.Config) *EtcdOptions {
	options := &EtcdOptions{
		StorageConfig:           *backendConfig,
		DefaultStorageMediaType: "application/json",
		DeleteCollectionWorkers: 1,
		EnableGarbageCollection: true,
		EnableWatchCache:        true,
	}
	options.StorageConfig.CountMetricPollPeriod = time.Minute
	return options
}

var conflictingEtcdFlags = []string{
	"etcd-servers",
	"etcd-servers-overrides",
	"etcd-prefix",
	"etcd-keyfile",
	"etcd-certfile",
	"etcd-cafile",
	"etcd-compaction-interval",
	"etcd-healthcheck-timeout",
	"etcd-readycheck-timeout",
	"etcd-db-metric-poll-interval",
	"storage-backend",
	"lease-reuse-duration-seconds",
}

func (s *EtcdOptions) Complete() error {
	if s == nil || s.EtcdStorageConfigFile == "" || len(s.StoragePools) > 0 {
		return nil
	}
	cfg, err := apiserverload.LoadEtcdStorageConfigurationFromFile(s.EtcdStorageConfigFile)
	if err != nil {
		return fmt.Errorf("failed to load --etcd-storage-config %q: %w", s.EtcdStorageConfigFile, err)
	}

	pools := make(map[string]serverstorage.StoragePool, len(cfg.Pools))
	for _, p := range cfg.Pools {
		sc := s.StorageConfig
		sc.Type = storagebackend.StorageTypeETCD3
		sc.Prefix = p.Etcd.Prefix
		sc.Transport.ServerList = append([]string(nil), p.Etcd.Servers...)
		sc.Transport.TrustedCAFile = ""
		sc.Transport.CertFile = ""
		sc.Transport.KeyFile = ""
		if p.Etcd.TLS != nil {
			sc.Transport.TrustedCAFile = p.Etcd.TLS.CAFile
			sc.Transport.CertFile = p.Etcd.TLS.CertFile
			sc.Transport.KeyFile = p.Etcd.TLS.KeyFile
		}
		if p.Etcd.CompactionInterval != nil {
			sc.CompactionInterval = p.Etcd.CompactionInterval.Duration
		}
		if p.Etcd.HealthcheckTimeout != nil {
			sc.HealthcheckTimeout = p.Etcd.HealthcheckTimeout.Duration
		}
		if p.Etcd.ReadycheckTimeout != nil {
			sc.ReadycheckTimeout = p.Etcd.ReadycheckTimeout.Duration
		}
		if p.Etcd.DBMetricPollInterval != nil {
			sc.DBMetricPollInterval = p.Etcd.DBMetricPollInterval.Duration
		}
		sc.LeaseManagerConfig = etcd3.NewDefaultLeaseManagerConfig()
		if p.Etcd.LeaseReuseDurationSeconds != nil {
			sc.LeaseManagerConfig.ReuseDurationSeconds = *p.Etcd.LeaseReuseDurationSeconds
		}
		sc.PoolName = p.Name
		sc.RequireEncryption = p.RequireEncryption

		pools[p.Name] = serverstorage.StoragePool{
			Name:                    p.Name,
			StorageConfig:           sc,
			RequireEncryption:       p.RequireEncryption,
			ExcludeFromHealthChecks: p.ExcludeFromHealthChecks,
		}
	}

	overrides := make(map[schema.GroupResource]string)
	for _, o := range cfg.Overrides {
		for _, res := range o.Resources {
			gr, err := apiservervalidation.ParseEtcdStorageOverrideResource(res)
			if err != nil {
				return err
			}
			overrides[gr] = o.Pool
		}
	}

	s.DefaultPoolName = cfg.DefaultPool
	s.StoragePools = pools
	s.PoolOverrides = overrides
	s.StorageConfig = pools[cfg.DefaultPool].StorageConfig
	return nil
}

func (s *EtcdOptions) SetPoolTransportHooks(egressLookup storagebackend.TransportConfig) {
	if s == nil {
		return
	}
	for name, pool := range s.StoragePools {
		pool.StorageConfig.Transport.EgressLookup = egressLookup.EgressLookup
		pool.StorageConfig.Transport.TracerProvider = egressLookup.TracerProvider
		pool.StorageConfig.EventsHistoryWindow = s.StorageConfig.EventsHistoryWindow
		s.StoragePools[name] = pool
	}
}

var storageMediaTypes = sets.New(
	runtime.ContentTypeJSON,
	runtime.ContentTypeYAML,
	runtime.ContentTypeProtobuf,
)

func (s *EtcdOptions) Validate() []error {
	if s == nil {
		return nil
	}

	allErrors := []error{}
	if s.EtcdStorageConfigFile != "" {
		if !utilfeature.DefaultFeatureGate.Enabled(genericfeatures.CustomResourceStoragePools) {
			allErrors = append(allErrors, fmt.Errorf("--etcd-storage-config requires the %s feature gate to be enabled", genericfeatures.CustomResourceStoragePools))
		}
		allErrors = append(allErrors, s.validateConflictingEtcdFlags()...)
		if _, err := apiserverload.LoadEtcdStorageConfigurationFromFile(s.EtcdStorageConfigFile); err != nil {
			allErrors = append(allErrors, fmt.Errorf("--etcd-storage-config invalid: %w", err))
		}
	} else if len(s.StoragePools) > 0 {
		if !utilfeature.DefaultFeatureGate.Enabled(genericfeatures.CustomResourceStoragePools) {
			allErrors = append(allErrors, fmt.Errorf("storage pools require the %s feature gate to be enabled", genericfeatures.CustomResourceStoragePools))
		}
		if _, ok := s.StoragePools[s.DefaultPoolName]; !ok {
			allErrors = append(allErrors, fmt.Errorf("default storage pool %q is not configured", s.DefaultPoolName))
		}
	} else {
		if len(s.StorageConfig.Transport.ServerList) == 0 {
			allErrors = append(allErrors, fmt.Errorf("--etcd-servers must be specified"))
		}

		if s.StorageConfig.Type != storagebackend.StorageTypeUnset && !storageTypes.Has(s.StorageConfig.Type) {
			allErrors = append(allErrors, fmt.Errorf("--storage-backend invalid, allowed values: %s. If not specified, it will default to 'etcd3'", strings.Join(storageTypes.List(), ", ")))
		}

		if _, err := ParseEtcdServersOverrides(s.EtcdServersOverrides); err != nil {
			allErrors = append(allErrors, err)
		}
	}

	if len(s.EncryptionProviderConfigFilepath) == 0 && s.EncryptionProviderConfigAutomaticReload {
		allErrors = append(allErrors, fmt.Errorf("--encryption-provider-config-automatic-reload must be set with --encryption-provider-config"))
	}

	if s.DefaultStorageMediaType != "" && !storageMediaTypes.Has(s.DefaultStorageMediaType) {
		allErrors = append(allErrors, fmt.Errorf("--storage-media-type %q invalid, allowed values: %s", s.DefaultStorageMediaType, strings.Join(sets.List(storageMediaTypes), ", ")))
	}

	return allErrors
}

func (s *EtcdOptions) validateConflictingEtcdFlags() []error {
	var errs []error
	if fs := getEtcdFlagSet(s); fs != nil {
		for _, name := range conflictingEtcdFlags {
			if f := fs.Lookup(name); f != nil && f.Changed {
				errs = append(errs, fmt.Errorf("--%s cannot be used together with --etcd-storage-config", name))
			}
		}
		return errs
	}
	if len(s.StorageConfig.Transport.ServerList) > 0 && len(s.StoragePools) == 0 {
		errs = append(errs, fmt.Errorf("--etcd-servers cannot be used together with --etcd-storage-config"))
	}
	if len(s.EtcdServersOverrides) > 0 {
		errs = append(errs, fmt.Errorf("--etcd-servers-overrides cannot be used together with --etcd-storage-config"))
	}
	if len(s.StoragePools) == 0 {
		defaults := storagebackend.NewDefaultConfig("", nil)
		if s.StorageConfig.Prefix != "" && s.StorageConfig.Prefix != "/registry" {
			errs = append(errs, fmt.Errorf("--etcd-prefix cannot be used together with --etcd-storage-config"))
		}
		if s.StorageConfig.Transport.KeyFile != "" {
			errs = append(errs, fmt.Errorf("--etcd-keyfile cannot be used together with --etcd-storage-config"))
		}
		if s.StorageConfig.Transport.CertFile != "" {
			errs = append(errs, fmt.Errorf("--etcd-certfile cannot be used together with --etcd-storage-config"))
		}
		if s.StorageConfig.Transport.TrustedCAFile != "" {
			errs = append(errs, fmt.Errorf("--etcd-cafile cannot be used together with --etcd-storage-config"))
		}
		if s.StorageConfig.Type != "" && s.StorageConfig.Type != defaults.Type {
			errs = append(errs, fmt.Errorf("--storage-backend cannot be used together with --etcd-storage-config"))
		}
		if s.StorageConfig.CompactionInterval != 0 && s.StorageConfig.CompactionInterval != defaults.CompactionInterval {
			errs = append(errs, fmt.Errorf("--etcd-compaction-interval cannot be used together with --etcd-storage-config"))
		}
		if s.StorageConfig.HealthcheckTimeout != 0 && s.StorageConfig.HealthcheckTimeout != defaults.HealthcheckTimeout {
			errs = append(errs, fmt.Errorf("--etcd-healthcheck-timeout cannot be used together with --etcd-storage-config"))
		}
		if s.StorageConfig.ReadycheckTimeout != 0 && s.StorageConfig.ReadycheckTimeout != defaults.ReadycheckTimeout {
			errs = append(errs, fmt.Errorf("--etcd-readycheck-timeout cannot be used together with --etcd-storage-config"))
		}
		if s.StorageConfig.DBMetricPollInterval != 0 && s.StorageConfig.DBMetricPollInterval != defaults.DBMetricPollInterval {
			errs = append(errs, fmt.Errorf("--etcd-db-metric-poll-interval cannot be used together with --etcd-storage-config"))
		}
		if s.StorageConfig.LeaseManagerConfig.ReuseDurationSeconds != 0 && s.StorageConfig.LeaseManagerConfig.ReuseDurationSeconds != defaults.LeaseManagerConfig.ReuseDurationSeconds {
			errs = append(errs, fmt.Errorf("--lease-reuse-duration-seconds cannot be used together with --etcd-storage-config"))
		}
	}
	return errs
}

// AddFlags adds flags related to etcd storage for a specific APIServer to the specified FlagSet
func (s *EtcdOptions) AddFlags(fs *pflag.FlagSet) {
	if s == nil {
		return
	}
	recordEtcdFlagSet(s, fs)

	fs.StringVar(&s.EtcdStorageConfigFile, "etcd-storage-config", s.EtcdStorageConfigFile,
		"The file containing structured etcd storage pool configuration (EtcdStorageConfiguration). Mutually exclusive with individual --etcd-* flags.")

	fs.StringSliceVar(&s.EtcdServersOverrides, "etcd-servers-overrides", s.EtcdServersOverrides, ""+
		"Per-resource etcd servers overrides, comma separated. The individual override "+
		"format: group/resource#servers, where servers are URLs, semicolon separated. "+
		"Note that this applies only to resources compiled into this server binary. "+
		`e.g. "/pods#http://etcd4:2379;http://etcd5:2379,/events#http://etcd6:2379"`)

	fs.StringVar(&s.DefaultStorageMediaType, "storage-media-type", s.DefaultStorageMediaType, ""+
		"The media type to use to store objects in storage. "+
		"Some resources or storage backends may only support a specific media type and will ignore this setting. "+
		"Supported media types: [application/json, application/yaml, application/vnd.kubernetes.protobuf]")
	fs.IntVar(&s.DeleteCollectionWorkers, "delete-collection-workers", s.DeleteCollectionWorkers,
		"Number of workers spawned for DeleteCollection call. These are used to speed up namespace cleanup.")

	fs.BoolVar(&s.EnableGarbageCollection, "enable-garbage-collector", s.EnableGarbageCollection, ""+
		"Enables the generic garbage collector. MUST be synced with the corresponding flag "+
		"of the kube-controller-manager.")

	fs.BoolVar(&s.EnableWatchCache, "watch-cache", s.EnableWatchCache,
		"Enable watch caching in the apiserver")

	defaultWatchCacheSize := 100
	fs.IntVar(&defaultWatchCacheSize, "default-watch-cache-size", defaultWatchCacheSize,
		"Default watch cache size. If zero, watch cache will be disabled for resources that do not have a default watch size set.")

	fs.MarkDeprecated("default-watch-cache-size",
		"Watch caches are sized automatically. This flag is no-op and it will be removed in a future version.")

	fs.StringSliceVar(&s.WatchCacheSizes, "watch-cache-sizes", s.WatchCacheSizes, ""+
		"Watch cache size settings for some resources (pods, nodes, etc.), comma separated. "+
		"The individual setting format: resource[.group]#size, where resource is lowercase plural (no version), "+
		"group is omitted for resources of apiVersion v1 (the legacy core API) and included for others, "+
		"and size is a number. This option is only meaningful for resources built into the apiserver, "+
		"not ones defined by CRDs or aggregated from external servers, and is only consulted if the "+
		"watch-cache is enabled. The only meaningful size setting to supply here is zero, which means to "+
		"disable watch caching for the associated resource; all non-zero values are equivalent and mean "+
		"to not disable watch caching for that resource")

	fs.StringVar(&s.StorageConfig.Type, "storage-backend", s.StorageConfig.Type,
		"The storage backend for persistence. Options: 'etcd3' (default).")

	fs.StringSliceVar(&s.StorageConfig.Transport.ServerList, "etcd-servers", s.StorageConfig.Transport.ServerList,
		"List of etcd servers to connect with (scheme://ip:port), comma separated.")

	fs.StringVar(&s.StorageConfig.Prefix, "etcd-prefix", s.StorageConfig.Prefix,
		"The prefix to prepend to all resource paths in etcd.")

	fs.StringVar(&s.StorageConfig.Transport.KeyFile, "etcd-keyfile", s.StorageConfig.Transport.KeyFile,
		"SSL key file used to secure etcd communication.")

	fs.StringVar(&s.StorageConfig.Transport.CertFile, "etcd-certfile", s.StorageConfig.Transport.CertFile,
		"SSL certification file used to secure etcd communication.")

	fs.StringVar(&s.StorageConfig.Transport.TrustedCAFile, "etcd-cafile", s.StorageConfig.Transport.TrustedCAFile,
		"SSL Certificate Authority file used to secure etcd communication.")

	fs.StringVar(&s.EncryptionProviderConfigFilepath, "encryption-provider-config", s.EncryptionProviderConfigFilepath,
		"The file containing configuration for encryption providers to be used for storing secrets in etcd")

	fs.BoolVar(&s.EncryptionProviderConfigAutomaticReload, "encryption-provider-config-automatic-reload", s.EncryptionProviderConfigAutomaticReload,
		"Determines if the file set by --encryption-provider-config should be automatically reloaded if the disk contents change. "+
			"Setting this to true disables the ability to uniquely identify distinct KMS plugins via the API server healthz endpoints.")

	fs.DurationVar(&s.StorageConfig.CompactionInterval, "etcd-compaction-interval", s.StorageConfig.CompactionInterval,
		"The interval of compaction requests. If 0, the compaction request from apiserver is disabled.")

	fs.DurationVar(&s.StorageConfig.CountMetricPollPeriod, "etcd-count-metric-poll-period", s.StorageConfig.CountMetricPollPeriod, ""+
		"Frequency of polling etcd for number of resources per type. 0 disables the metric collection.")

	fs.DurationVar(&s.StorageConfig.DBMetricPollInterval, "etcd-db-metric-poll-interval", s.StorageConfig.DBMetricPollInterval,
		"The interval of requests to poll etcd and update metric. 0 disables the metric collection")

	fs.DurationVar(&s.StorageConfig.HealthcheckTimeout, "etcd-healthcheck-timeout", s.StorageConfig.HealthcheckTimeout,
		"The timeout to use when checking etcd health.")

	fs.DurationVar(&s.StorageConfig.ReadycheckTimeout, "etcd-readycheck-timeout", s.StorageConfig.ReadycheckTimeout,
		"The timeout to use when checking etcd readiness")

	fs.Int64Var(&s.StorageConfig.LeaseManagerConfig.ReuseDurationSeconds, "lease-reuse-duration-seconds", s.StorageConfig.LeaseManagerConfig.ReuseDurationSeconds,
		"The time in seconds that each lease is reused. A lower value could avoid large number of objects reusing the same lease. Notice that a too small value may cause performance problems at storage layer.")
}

// ApplyTo mutates the provided server.Config.  It must never mutate the receiver (EtcdOptions).
func (s *EtcdOptions) ApplyTo(c *server.Config) error {
	if s == nil {
		return nil
	}

	storageConfigCopy := s.StorageConfig
	if storageConfigCopy.StorageObjectCountTracker == nil {
		storageConfigCopy.StorageObjectCountTracker = c.StorageObjectCountTracker
	}

	return s.ApplyWithStorageFactoryTo(&SimpleStorageFactory{StorageConfig: storageConfigCopy}, c)
}

// ApplyWithStorageFactoryTo mutates the provided server.Config.  It must never mutate the receiver (EtcdOptions).
func (s *EtcdOptions) ApplyWithStorageFactoryTo(factory serverstorage.StorageFactory, c *server.Config) error {
	if s == nil {
		return nil
	}

	if !s.SkipHealthEndpoints {
		if err := s.addEtcdHealthEndpoint(c); err != nil {
			return err
		}
	}

	// setup encryption
	if err := s.maybeApplyResourceTransformers(c); err != nil {
		return err
	}

	if err := s.validatePoolEncryptionRequirements(c.ResourceTransformers); err != nil {
		return err
	}

	monitorCache, err := newMonitorCache(factory, c.DrainedNotify())
	if err != nil {
		return err
	}
	metrics.SetStorageMonitorGetter(monitorCache.get)

	c.RESTOptionsGetter = s.CreateRESTOptionsGetter(factory, c.ResourceTransformers)
	return nil
}

type monitorCache struct {
	mu          sync.RWMutex
	initialized bool
	closed      bool
	monitors    []metrics.Monitor
	factory     serverstorage.StorageFactory
	stopCh      <-chan struct{}
}

var createMonitor = storagefactory.CreateMonitor

func newMonitorCache(factory serverstorage.StorageFactory, stopCh <-chan struct{}) (*monitorCache, error) {
	if stopCh == nil {
		return nil, fmt.Errorf("stopCh is required for monitor cache cleanup")
	}
	cache := &monitorCache{
		factory: factory,
		stopCh:  stopCh,
	}
	return cache, nil
}

func (c *monitorCache) get() ([]metrics.Monitor, error) {
	// Fast path: check if already initialized with read lock
	c.mu.RLock()
	if c.closed {
		c.mu.RUnlock()
		return nil, fmt.Errorf("monitor cache is closed")
	}
	if c.initialized {
		result := c.monitors
		c.mu.RUnlock()
		return result, nil
	}
	c.mu.RUnlock()

	// Slow path: initialize with write lock
	return c.initialize()
}

func (c *monitorCache) initialize() ([]metrics.Monitor, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.closed {
		return nil, fmt.Errorf("monitor cache is closed")
	}
	if c.initialized {
		return c.monitors, nil
	}

	var monitors []metrics.Monitor
	for _, cfg := range c.factory.Configs() {
		m, err := createMonitor(cfg)
		if err != nil {
			for _, already := range monitors {
				already.Close() //nolint:errcheck
			}
			return nil, err
		}
		monitors = append(monitors, m)
	}
	c.monitors = monitors
	c.initialized = true

	go func() {
		<-c.stopCh
		c.close()
	}()

	return c.monitors, nil
}

func (c *monitorCache) close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	c.closed = true
	for _, m := range c.monitors {
		m.Close() //nolint:errcheck
	}
	c.monitors = nil
}

func (s *EtcdOptions) CreateRESTOptionsGetter(factory serverstorage.StorageFactory, resourceTransformers storagevalue.ResourceTransformers) generic.RESTOptionsGetter {
	if resourceTransformers != nil {
		factory = &transformerStorageFactory{
			delegate:             factory,
			resourceTransformers: resourceTransformers,
		}
	}
	return &StorageFactoryRestOptionsFactory{Options: *s, StorageFactory: factory}
}

func (s *EtcdOptions) maybeApplyResourceTransformers(c *server.Config) (err error) {
	if c.ResourceTransformers != nil {
		return nil
	}
	if len(s.EncryptionProviderConfigFilepath) == 0 {
		return nil
	}

	ctxServer := wait.ContextForChannel(c.DrainedNotify())
	ctxTransformers, closeTransformers := context.WithCancel(ctxServer)
	defer func() {
		// in case of error, we want to close partially initialized (if any) transformers
		if err != nil {
			closeTransformers()
		}
	}()

	encryptionConfiguration, err := encryptionconfig.LoadEncryptionConfig(ctxTransformers, s.EncryptionProviderConfigFilepath, s.EncryptionProviderConfigAutomaticReload, c.APIServerID)
	if err != nil {
		return err
	}
	encryptionconfigmetrics.RecordEncryptionConfigLastConfigInfo(c.APIServerID, encryptionConfiguration.EncryptionFileContentHash)

	if s.EncryptionProviderConfigAutomaticReload {
		// with reload=true we will always have 1 health check
		if len(encryptionConfiguration.HealthChecks) != 1 {
			return fmt.Errorf("failed to start kms encryption config hot reload controller. only 1 health check should be available when reload is enabled")
		}

		// Here the dynamic transformers take ownership of the transformers and their cancellation.
		dynamicTransformers := encryptionconfig.NewDynamicTransformers(encryptionConfiguration.Transformers, encryptionConfiguration.HealthChecks[0], closeTransformers, encryptionConfiguration.KMSCloseGracePeriod)

		// add post start hook to start hot reload controller
		// adding this hook here will ensure that it gets configured exactly once
		err = c.AddPostStartHook(
			"start-encryption-provider-config-automatic-reload",
			func(_ server.PostStartHookContext) error {
				dynamicEncryptionConfigController := encryptionconfigcontroller.NewDynamicEncryptionConfiguration(
					"encryption-provider-config-automatic-reload-controller",
					s.EncryptionProviderConfigFilepath,
					dynamicTransformers,
					encryptionConfiguration.EncryptionFileContentHash,
					c.APIServerID,
				)

				go dynamicEncryptionConfigController.Run(ctxServer)

				return nil
			},
		)
		if err != nil {
			return fmt.Errorf("failed to add post start hook for kms encryption config hot reload controller: %w", err)
		}

		c.ResourceTransformers = dynamicTransformers
		if !s.SkipHealthEndpoints {
			addHealthChecksWithoutLivez(c, dynamicTransformers)
		}
	} else {
		c.ResourceTransformers = encryptionconfig.StaticTransformers(encryptionConfiguration.Transformers)
		if !s.SkipHealthEndpoints {
			addHealthChecksWithoutLivez(c, encryptionConfiguration.HealthChecks...)
		}
	}

	return nil
}

func addHealthChecksWithoutLivez(c *server.Config, healthChecks ...healthz.HealthChecker) {
	c.HealthzChecks = append(c.HealthzChecks, healthChecks...)
	c.ReadyzChecks = append(c.ReadyzChecks, healthChecks...)
}

func (s *EtcdOptions) validatePoolEncryptionRequirements(transformers storagevalue.ResourceTransformers) error {
	for gr, poolName := range s.PoolOverrides {
		pool, ok := s.StoragePools[poolName]
		if !ok || !pool.RequireEncryption {
			continue
		}
		if !storagevalue.IsResourceEncrypted(transformers, gr) {
			return fmt.Errorf("resource %s is assigned to storage pool %q which requires encryption, but no encryption provider is configured for it", gr, poolName)
		}
	}
	return nil
}

func (s *EtcdOptions) addEtcdHealthEndpoint(c *server.Config) error {
	if len(s.StoragePools) > 0 {
		return s.addStoragePoolHealthEndpoints(c)
	}
	healthCheck, err := storagefactory.CreateHealthCheck(s.StorageConfig, c.DrainedNotify())
	if err != nil {
		return err
	}
	c.AddHealthChecks(healthz.NamedGroupedCheck("etcd", "etcd", func(r *http.Request) error {
		return healthCheck()
	}))

	readyCheck, err := storagefactory.CreateReadyCheck(s.StorageConfig, c.DrainedNotify())
	if err != nil {
		return err
	}
	c.AddReadyzChecks(healthz.NamedGroupedCheck("etcd-readiness", "etcd-readiness", func(r *http.Request) error {
		return readyCheck()
	}))

	if len(s.EtcdServersOverrides) != 0 {
		// multi overrides servers may in different order
		// example: ["apps/deployments#s2.example.com;s1.example.com","apps/replicasets#s1.example.com;s2.example.com"]
		overrides, err := ParseEtcdServersOverrides(s.EtcdServersOverrides)
		if err != nil {
			return err
		}
		// multi overrides may point to the same servers
		// example: ["apps/deployments#s1.example.com;s2.example.com","apps/replicasets#s1.example.com;s2.example.com"]
		serversSets := sets.NewString()
		for _, override := range overrides {
			sortedServers := make([]string, len(override.Servers))
			// use a copied slice to avoid modifying the original slice for client in SetEtcdLocation
			copy(sortedServers, override.Servers)
			sort.Strings(sortedServers)
			serversKeyStr := strings.Join(sortedServers, ";")
			if serversSets.Has(serversKeyStr) {
				continue
			}
			serversSets.Insert(serversKeyStr)

			sc := s.StorageConfig
			sc.Transport.ServerList = override.Servers

			healthCheck, err := storagefactory.CreateHealthCheck(sc, c.DrainedNotify())
			if err != nil {
				return err
			}
			c.AddHealthChecks(healthz.NamedGroupedCheck(fmt.Sprintf("etcd-override-%d", len(serversSets)-1), "etcd", func(r *http.Request) error {
				return healthCheck()
			}))

			readyCheck, err := storagefactory.CreateReadyCheck(sc, c.DrainedNotify())
			if err != nil {
				return err
			}
			c.AddReadyzChecks(healthz.NamedGroupedCheck(fmt.Sprintf("etcd-override-readiness-%d", len(serversSets)-1), "etcd-readiness", func(r *http.Request) error {
				return readyCheck()
			}))
		}
	}
	return nil
}

func (s *EtcdOptions) addStoragePoolHealthEndpoints(c *server.Config) error {
	poolNames := make([]string, 0, len(s.StoragePools))
	for name := range s.StoragePools {
		poolNames = append(poolNames, name)
	}
	sort.Strings(poolNames)

	for _, name := range poolNames {
		pool := s.StoragePools[name]
		poolName := name
		healthCheck, err := storagefactory.CreateHealthCheck(pool.StorageConfig, c.DrainedNotify())
		if err != nil {
			return err
		}

		if pool.ExcludeFromHealthChecks {
			interval := pool.StorageConfig.HealthcheckTimeout
			if interval < 5*time.Second {
				interval = 5 * time.Second
			}
			go wait.Until(func() {
				metrics.RecordStoragePoolHealth(poolName, healthCheck() == nil)
			}, interval, c.DrainedNotify())
			continue
		}

		readyCheck, err := storagefactory.CreateReadyCheck(pool.StorageConfig, c.DrainedNotify())
		if err != nil {
			return err
		}

		healthName := "etcd-pool-" + poolName
		readyName := "etcd-pool-readiness-" + poolName
		if poolName == s.DefaultPoolName {
			healthName = "etcd"
			readyName = "etcd-readiness"
		}

		c.AddHealthChecks(healthz.NamedGroupedCheck(healthName, "etcd", func(r *http.Request) error {
			err := healthCheck()
			metrics.RecordStoragePoolHealth(poolName, err == nil)
			return err
		}))
		c.AddReadyzChecks(healthz.NamedGroupedCheck(readyName, "etcd-readiness", func(r *http.Request) error {
			err := readyCheck()
			metrics.RecordStoragePoolHealth(poolName, err == nil)
			return err
		}))
	}
	return nil
}

type StorageFactoryRestOptionsFactory struct {
	Options        EtcdOptions
	StorageFactory serverstorage.StorageFactory
}

func (f *StorageFactoryRestOptionsFactory) GetRESTOptions(resource schema.GroupResource, example runtime.Object) (generic.RESTOptions, error) {
	storageConfig, err := f.StorageFactory.NewConfig(resource, example)
	if err != nil {
		return generic.RESTOptions{}, fmt.Errorf("unable to find storage destination for %v, due to %v", resource, err.Error())
	}
	if storageConfig.RequireEncryption && !storagevalue.TransformerEncryptsOnWrite(storageConfig.Transformer) {
		return generic.RESTOptions{}, fmt.Errorf("resource %s cannot be stored in pool %q without encryption", resource, storageConfig.PoolName)
	}

	ret := generic.RESTOptions{
		StorageConfig:             storageConfig,
		Decorator:                 generic.UndecoratedStorage,
		DeleteCollectionWorkers:   f.Options.DeleteCollectionWorkers,
		EnableGarbageCollection:   f.Options.EnableGarbageCollection,
		ResourcePrefix:            f.StorageFactory.ResourcePrefix(resource),
		CountMetricPollPeriod:     f.Options.StorageConfig.CountMetricPollPeriod,
		StorageObjectCountTracker: f.Options.StorageConfig.StorageObjectCountTracker,
	}

	if ret.StorageObjectCountTracker == nil {
		ret.StorageObjectCountTracker = storageConfig.StorageObjectCountTracker
	}

	if f.Options.EnableWatchCache {
		sizes, err := ParseWatchCacheSizes(f.Options.WatchCacheSizes)
		if err != nil {
			return generic.RESTOptions{}, err
		}
		size, ok := sizes[resource]
		if ok && size > 0 {
			klog.Warningf("Dropping watch-cache-size for %v - watchCache size is now dynamic", resource)
		}
		if ok && size <= 0 {
			klog.V(3).InfoS("Not using watch cache", "resource", resource)
			ret.Decorator = generic.UndecoratedStorage
		} else {
			klog.V(3).InfoS("Using watch cache", "resource", resource)
			ret.Decorator = genericregistry.StorageWithCacher()
		}
	}

	return ret, nil
}

// ParseWatchCacheSizes turns a list of cache size values into a map of group resources
// to requested sizes.
func ParseWatchCacheSizes(cacheSizes []string) (map[schema.GroupResource]int, error) {
	watchCacheSizes := make(map[schema.GroupResource]int)
	for _, c := range cacheSizes {
		tokens := strings.Split(c, "#")
		if len(tokens) != 2 {
			return nil, fmt.Errorf("invalid value of watch cache size: %s", c)
		}

		size, err := strconv.Atoi(tokens[1])
		if err != nil {
			return nil, fmt.Errorf("invalid size of watch cache size: %s", c)
		}
		if size < 0 {
			return nil, fmt.Errorf("watch cache size cannot be negative: %s", c)
		}
		watchCacheSizes[schema.ParseGroupResource(tokens[0])] = size
	}
	return watchCacheSizes, nil
}

// WriteWatchCacheSizes turns a map of cache size values into a list of string specifications.
func WriteWatchCacheSizes(watchCacheSizes map[schema.GroupResource]int) ([]string, error) {
	var cacheSizes []string

	for resource, size := range watchCacheSizes {
		if size < 0 {
			return nil, fmt.Errorf("watch cache size cannot be negative for resource %s", resource)
		}
		cacheSizes = append(cacheSizes, fmt.Sprintf("%s#%d", resource.String(), size))
	}
	return cacheSizes, nil
}

var _ serverstorage.StorageFactory = &SimpleStorageFactory{}

// SimpleStorageFactory provides a StorageFactory implementation that should be used when different
// resources essentially share the same storage config (as defined by the given storagebackend.Config).
// It assumes the resources are stored at a path that is purely based on the schema.GroupResource.
// Users that need flexibility and per resource overrides should use DefaultStorageFactory instead.
type SimpleStorageFactory struct {
	StorageConfig storagebackend.Config
}

func (s *SimpleStorageFactory) NewConfig(resource schema.GroupResource, example runtime.Object) (*storagebackend.ConfigForResource, error) {
	return s.StorageConfig.ForResource(resource), nil
}

func (s *SimpleStorageFactory) ResourcePrefix(resource schema.GroupResource) string {
	return resource.Group + "/" + resource.Resource
}

func (s *SimpleStorageFactory) Configs() []storagebackend.Config {
	return serverstorage.Configs(s.StorageConfig)
}

func (s *SimpleStorageFactory) Backends() []serverstorage.Backend {
	// nothing should ever call this method but we still provide a functional implementation
	return serverstorage.Backends(s.StorageConfig)
}

var _ serverstorage.StorageFactory = &transformerStorageFactory{}

type transformerStorageFactory struct {
	delegate             serverstorage.StorageFactory
	resourceTransformers storagevalue.ResourceTransformers
}

func (t *transformerStorageFactory) NewConfig(resource schema.GroupResource, example runtime.Object) (*storagebackend.ConfigForResource, error) {
	config, err := t.delegate.NewConfig(resource, example)
	if err != nil {
		return nil, err
	}

	configCopy := *config
	resourceConfig := configCopy.Config
	resourceConfig.Transformer = t.resourceTransformers.TransformerForResource(resource)
	configCopy.Config = resourceConfig

	return &configCopy, nil
}

func (t *transformerStorageFactory) ResourcePrefix(resource schema.GroupResource) string {
	return t.delegate.ResourcePrefix(resource)
}

func (t *transformerStorageFactory) Configs() []storagebackend.Config {
	return t.delegate.Configs()
}

func (t *transformerStorageFactory) Backends() []serverstorage.Backend {
	return t.delegate.Backends()
}

type EtcdServerOverride struct {
	GroupResource schema.GroupResource
	Servers       []string
}

var errOverridesInvalid = fmt.Errorf("--etcd-servers-overrides invalid, must be of format: group/resource#servers, where servers are URLs, semicolon separated")

func ParseEtcdServersOverrides(etcdServersOverrides []string) ([]EtcdServerOverride, error) {
	var overrides []EtcdServerOverride
	for _, override := range etcdServersOverrides {
		tokens := strings.Split(override, "#")
		if len(tokens) != 2 {
			return nil, errOverridesInvalid
		}
		apiresource := strings.Split(tokens[0], "/")
		if len(apiresource) != 2 {
			return nil, errOverridesInvalid
		}
		servers := strings.Split(tokens[1], ";")
		for _, server := range servers {
			if len(server) == 0 {
				return nil, errOverridesInvalid
			}
		}
		overrides = append(overrides, EtcdServerOverride{
			GroupResource: schema.GroupResource{Group: apiresource[0], Resource: apiresource[1]},
			Servers:       servers,
		})
	}
	return overrides, nil
}
