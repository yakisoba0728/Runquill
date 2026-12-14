package app

import (
	"slices"
	"strings"
	"time"
)

// Every incident kind has a rule: whether Runquill reports it, how severe it
// is, which channels receive it, how long a repeat waits and the thresholds
// its detector uses. The built-in rules follow RUNQUILL_NOTIFY_*, so a manager
// without saved rules behaves as before.

const (
	alertThresholdAfter        = "after"        // queue_stalled: how long the oldest job waits
	alertThresholdFor          = "for"          // how long a condition lasts before it opens an incident
	alertThresholdWindow       = "window"       // launch_failing: the failures in a row happen within it
	alertThresholdCount        = "count"        // launch_failing: failures in a row
	alertThresholdRatio        = "ratio"        // capacity_saturated: slots in use; github_rate_low: requests left
	alertThresholdFactor       = "factor"       // backup_stale: multiple of the backup interval
	alertThresholdRepositories = "repositories" // job_conclusion: the repositories reported
)

// alertThresholdNames lists the thresholds each kind reads, in a fixed order.
var alertThresholdNames = map[string][]string{
	incidentQueueStalled:      {alertThresholdAfter},
	incidentGitHubUnreachable: {alertThresholdFor},
	incidentLaunchFailing:     {alertThresholdCount, alertThresholdWindow},
	incidentCapacitySaturated: {alertThresholdRatio, alertThresholdFor},
	incidentWarmTargetUnmet:   {alertThresholdFor},
	incidentGitHubRateLow:     {alertThresholdRatio},
	incidentBackupStale:       {alertThresholdFactor},
	incidentJobConclusion:     {alertThresholdRepositories},
}

// alertKindRule is one kind's rule as detectors and the notifier read it.
type alertKindRule struct {
	Enabled  bool
	Severity string
	// Channels lists the channels that receive the kind, RUNQUILL_NOTIFY_URL as 0;
	// empty sends to every channel whose own filter passes.
	Channels []int64
	Cooldown time.Duration

	After, For, Window time.Duration
	Count              int
	Ratio, Factor      float64
	// Repositories are lowercase owner/name.
	Repositories []string
}

// builtinAlertRule is kind's rule before the panel changes it.
func builtinAlertRule(kind string, cfg notifyConfig) alertKindRule {
	rule := alertKindRule{Enabled: true, Severity: incidentKinds[kind].severity, Cooldown: cfg.Cooldown}
	switch kind {
	case incidentQueueStalled:
		rule.After = cfg.StallAfter
	case incidentGitHubUnreachable:
		rule.For = githubAlertAfter
	case incidentLaunchFailing:
		rule.Count, rule.Window = 3, 10*time.Minute
	case incidentCapacitySaturated:
		rule.Ratio, rule.For = 0.9, 15*time.Minute
	case incidentWarmTargetUnmet:
		rule.For = 10 * time.Minute
	case incidentGitHubRateLow:
		rule.Ratio = 0.1
	case incidentBackupStale:
		rule.Factor = 2
	case incidentJobConclusion, incidentAudit:
		// Both can be frequent, so they report only once chosen.
		rule.Enabled = false
	}
	return rule
}

// alertRuleSet is the rules in force. It is replaced whole, never changed.
type alertRuleSet struct {
	kinds map[string]alertKindRule
	users []alertCompiledRule
	// maintenance are the weekly maintenance windows.
	maintenance []compiledMaintenance
	// longest is the longest cooldown, after which a cooldown stamp can be forgotten.
	longest time.Duration
	// doc and revision are the saved settings the set was built from.
	doc      alertDocument
	revision int64
}

func newAlertRuleSet(kinds map[string]alertKindRule) *alertRuleSet {
	set := &alertRuleSet{kinds: kinds}
	for _, rule := range kinds {
		set.longest = max(set.longest, rule.Cooldown)
	}
	return set
}

func builtinAlertRules(cfg notifyConfig) *alertRuleSet {
	kinds := make(map[string]alertKindRule, len(incidentKindNames))
	for _, kind := range incidentKindNames {
		kinds[kind] = builtinAlertRule(kind, cfg)
	}
	return newAlertRuleSet(kinds)
}

// ruleFor returns the rule that routes msg: its user rule for a rule event.
// A user rule removed since its event was raised routes like the built-in rule.
func (n *notifier) ruleFor(msg notifyMessage) alertKindRule {
	if msg.Kind == incidentRule {
		if rule, ok := n.rules.Load().userRule(msg.Rule); ok {
			return rule.kindRule()
		}
	}
	return n.rule(msg.Kind)
}

// rule returns kind's rule in force.
func (n *notifier) rule(kind string) alertKindRule {
	if rule, ok := n.rules.Load().kinds[kind]; ok {
		return rule
	}
	return alertKindRule{Enabled: true, Severity: severityInfo, Cooldown: n.cfg.Cooldown}
}

// sendsTo reports whether the rule lets channel receive its kind.
func (r alertKindRule) sendsTo(channel int64) bool {
	return len(r.Channels) == 0 || slices.Contains(r.Channels, channel)
}

// reports reports whether job_conclusion covers repository.
func (r alertKindRule) reports(repository string) bool {
	return slices.Contains(r.Repositories, strings.ToLower(repository))
}
