package atc

import "time"

const (
	ComponentScheduler                  = "scheduler"
	ComponentBuildTracker               = "tracker"
	ComponentLidarScanner               = "scanner"
	ComponentBuildReaper                = "reaper"
	ComponentSyslogDrainer              = "drainer"
	ComponentCollectorAccessTokens      = "collector_access_tokens"
	ComponentCollectorArtifacts         = "collector_artifacts"
	ComponentCollectorBuilds            = "collector_builds"
	ComponentCollectorCheckSessions     = "collector_check_sessions"
	ComponentCollectorChecks            = "collector_checks"
	ComponentCollectorContainers        = "collector_containers"
	ComponentCollectorResourceCacheUses = "collector_resource_cache_uses"
	ComponentCollectorResourceCaches    = "collector_resource_caches"
	ComponentCollectorTaskCaches        = "collector_task_caches"
	ComponentCollectorResourceConfigs   = "collector_resource_configs"
	ComponentCollectorVolumes           = "collector_volumes"
	ComponentCollectorWorkers           = "collector_workers"
	ComponentCollectorPipelines         = "collector_pipelines"
	ComponentPipelinePauser             = "pipeline_pauser"
	ComponentBeingWatchedBuildMarker    = "being_watched_build_marker"
	ComponentSigningKeyLifecycler       = "signing_key_lifecycler"
	ComponentMTLSLifecycler             = "mtls_lifecycler"
)

var (
	// These components control starting and running builds
	ComponentsRuntime = [...]string{
		ComponentBuildTracker,
		ComponentLidarScanner,
		ComponentScheduler,
	}

	// These components GC data in the database, and artifacts (containers, volumes) on Workers.
	ComponentsGarbageCollection = [...]string{
		ComponentBuildReaper,
		ComponentCollectorArtifacts,
		ComponentCollectorBuilds,
		ComponentCollectorCheckSessions,
		ComponentCollectorChecks,
		ComponentCollectorContainers,
		ComponentCollectorResourceCacheUses,
		ComponentCollectorResourceCaches,
		ComponentCollectorTaskCaches,
		ComponentCollectorResourceConfigs,
		ComponentCollectorVolumes,
		ComponentCollectorWorkers,
		ComponentCollectorPipelines,
		ComponentPipelinePauser,
	}
)

type Component struct {
	Name     string        `json:"name"`
	Interval time.Duration `json:"interval"`
	LastRan  time.Time     `json:"last_ran"`
	Paused   bool          `json:"paused"`
}
