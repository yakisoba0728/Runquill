package app

import (
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
)

// experimentalFeature is a setting whose feature is covered only by unit tests with recorded or fake engine
// output and has not been verified in a real environment. The docs mark the same features.
type experimentalFeature struct {
	Name    string // what the setting turns on
	Setting string // the environment setting, as NAME=VALUE, or the worker pool setting
}

func (f experimentalFeature) String() string {
	return f.Name + " (" + f.Setting + ") is experimental and not verified in a real environment"
}

// experimentalFeatures returns the experimental features getenv turns on. Only the manager runs the elastic
// loop, so an outbound worker passes manager=false.
func experimentalFeatures(getenv func(string) string, manager bool) []experimentalFeature {
	var features []experimentalFeature
	if manager && elasticMode(strings.TrimSpace(getenv("RUNQUILL_ELASTIC"))) == elasticApply {
		features = append(features, experimentalFeature{"elastic limit apply mode", "RUNQUILL_ELASTIC=apply"})
	}
	// selectContainerEngine matches the value exactly.
	if getenv("RUNQUILL_CONTAINER_ENGINE") == "podman" {
		features = append(features, experimentalFeature{"Podman container engine", "RUNQUILL_CONTAINER_ENGINE=podman"})
	}
	return features
}

// experimentalEgress is a worker pool's egress allowlist, from RUNQUILL_WORKER_POOLS or the panel.
func experimentalEgress(pool string) []experimentalFeature {
	return []experimentalFeature{{"runner egress allowlist", fmt.Sprintf("worker pool %q egress", pool)}}
}

// experimentalPoolFeatures returns the experimental settings of the worker pools.
func experimentalPoolFeatures(pools workerPools) []experimentalFeature {
	var features []experimentalFeature
	for _, name := range slices.Sorted(maps.Keys(pools)) {
		if pools[name].Egress != nil {
			features = append(features, experimentalEgress(name)...)
		}
	}
	return features
}

// experimentalLogged holds the settings already warned about, so a process warns about each one once.
var experimentalLogged sync.Map

// warnExperimental logs a warning for each experimental feature the environment turns on, once per process.
func warnExperimental(manager bool) {
	logExperimental(slog.Default(), &experimentalLogged, os.Getenv, manager)
}

// warnExperimentalPools logs a warning for each experimental pool setting, once per process: at start and
// when the panel saves a pool that turns one on.
func warnExperimentalPools(pools workerPools) {
	logExperimentalFeatures(slog.Default(), &experimentalLogged, experimentalPoolFeatures(pools))
}

func logExperimental(logger *slog.Logger, logged *sync.Map, getenv func(string) string, manager bool) {
	logExperimentalFeatures(logger, logged, experimentalFeatures(getenv, manager))
}

func logExperimentalFeatures(logger *slog.Logger, logged *sync.Map, features []experimentalFeature) {
	for _, feature := range features {
		if _, done := logged.LoadOrStore(feature.Setting, true); !done {
			logger.Warn("experimental feature enabled; it has not been verified in a real environment",
				"feature", feature.Name, "setting", feature.Setting)
		}
	}
}

// checkExperimentalSettings lists the experimental features the manager's environment turns on as doctor warnings.
func checkExperimentalSettings(getenv func(string) string, warn func(string)) {
	for _, feature := range experimentalFeatures(getenv, true) {
		warn(feature.String())
	}
}

// checkExperimentalPools lists the experimental worker pool settings as doctor warnings.
func checkExperimentalPools(pools workerPools, warn func(string)) {
	for _, feature := range experimentalPoolFeatures(pools) {
		warn(feature.String())
	}
}
