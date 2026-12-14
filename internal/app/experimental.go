package app

import (
	"log/slog"
	"os"
	"strings"
	"sync"
)

// experimentalFeature is a setting whose feature is covered only by unit tests with recorded or fake engine
// output and has not been verified in a real environment. The docs mark the same features.
type experimentalFeature struct {
	Name    string // what the setting turns on
	Setting string // the environment setting, as NAME=VALUE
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

// experimentalLogged holds the settings already warned about, so a process warns about each one once.
var experimentalLogged sync.Map

// warnExperimental logs a warning for each experimental feature the environment turns on, once per process.
func warnExperimental(manager bool) {
	logExperimental(slog.Default(), &experimentalLogged, os.Getenv, manager)
}

func logExperimental(logger *slog.Logger, logged *sync.Map, getenv func(string) string, manager bool) {
	for _, feature := range experimentalFeatures(getenv, manager) {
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
