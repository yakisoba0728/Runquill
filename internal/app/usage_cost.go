package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/yakisoba0728/Runquill/internal/route"
)

// Usage costs turn recorded runner time into money at rates the operator sets.
// Runner time is the only unit the usage statistics keep (provisioning to
// cleanup, per job), so rates are per runner-hour, with an optional per-pool
// override for pools of different sizes. GitHubMinute is what the same runner
// time would have cost on GitHub-hosted runners; Runquill ships no prices, so
// the operator copies them from GitHub's pricing page.
//
// Costs are computed when usage is read, not stored, so a changed rate applies
// to every day in the range, including past ones.
type usageCost struct {
	Currency     string                   `json:"currency"`
	RunnerHour   *float64                 `json:"runner_hour,omitempty"`
	GitHubMinute *float64                 `json:"github_minute,omitempty"`
	Pools        map[string]usagePoolCost `json:"pools,omitempty"`
	// DailyBudget and MonthlyBudget are runner costs per UTC day and month
	// that the cost_budget alert reports once passed.
	DailyBudget   *float64 `json:"daily_budget,omitempty"`
	MonthlyBudget *float64 `json:"monthly_budget,omitempty"`
}

// usagePoolCost overrides the default rates for one worker pool; an absent
// rate falls back to the default.
type usagePoolCost struct {
	RunnerHour   *float64 `json:"runner_hour,omitempty"`
	GitHubMinute *float64 `json:"github_minute,omitempty"`
}

const (
	usageCostEnv      = "RUNQUILL_USAGE_COST"
	usageCostMaxRate  = 1_000_000
	usageCostMaxPools = 64
	// usageCostMaxBudget bounds the budgets, which are in the currency, not per hour.
	usageCostMaxBudget = 1_000_000_000_000
	// usageCostPrecision is the decimal places amounts are rounded to; clients
	// round again to the currency's own minor unit when they show them.
	usageCostPrecision = 4
)

var currencyCode = regexp.MustCompile(`^[A-Z]{3}$`)

// Literals, so the panel translates them (TestPanelServerMessagesHaveTranslations).
var (
	errUsageCostCurrency = errors.New("Enter a three-letter currency code, such as USD or KRW.")
	errUsageCostRate     = errors.New("Enter cost rates from 0 to 1000000.")
	errUsageCostPools    = errors.New("Enter cost rates for at most 64 worker pools, named with lowercase letters, digits and hyphens.")
	errUsageCostBudget   = errors.New("Enter budgets above 0, with a runner-hour rate to price runner time against them.")
)

// normalize validates the rates and returns the canonical form: an upper-case
// currency and no pool without a rate. Settings without any rate are nil, so
// usage reads them as unset.
func (c *usageCost) normalize() (*usageCost, error) {
	if c == nil {
		return nil, nil
	}
	rate := func(value *float64) error {
		if value != nil && (math.IsNaN(*value) || *value < 0 || *value > usageCostMaxRate) {
			return errUsageCostRate
		}
		return nil
	}
	out := &usageCost{Currency: strings.ToUpper(strings.TrimSpace(c.Currency)), RunnerHour: c.RunnerHour, GitHubMinute: c.GitHubMinute,
		DailyBudget: c.DailyBudget, MonthlyBudget: c.MonthlyBudget}
	if err := errors.Join(rate(c.RunnerHour), rate(c.GitHubMinute)); err != nil {
		return nil, errUsageCostRate
	}
	for _, budget := range []*float64{c.DailyBudget, c.MonthlyBudget} {
		if budget != nil && (math.IsNaN(*budget) || *budget <= 0 || *budget > usageCostMaxBudget) {
			return nil, errUsageCostBudget
		}
	}
	if len(c.Pools) > usageCostMaxPools {
		return nil, errUsageCostPools
	}
	for name, pool := range c.Pools {
		if !route.ValidPoolName(name) {
			return nil, errUsageCostPools
		}
		if err := errors.Join(rate(pool.RunnerHour), rate(pool.GitHubMinute)); err != nil {
			return nil, errUsageCostRate
		}
		if pool.RunnerHour == nil && pool.GitHubMinute == nil {
			continue
		}
		if out.Pools == nil {
			out.Pools = make(map[string]usagePoolCost)
		}
		out.Pools[name] = pool
	}
	if own, _ := out.prices(); !own && (out.DailyBudget != nil || out.MonthlyBudget != nil) {
		return nil, errUsageCostBudget
	}
	if out.RunnerHour == nil && out.GitHubMinute == nil && out.Pools == nil {
		return nil, nil
	}
	if !currencyCode.MatchString(out.Currency) {
		return nil, errUsageCostCurrency
	}
	return out, nil
}

// parseUsageCostEnv reads RUNQUILL_USAGE_COST, a JSON object such as
// {"currency":"USD","runner_hour":0.05,"github_minute":0.008,"pools":{"gpu":{"runner_hour":1.2}}}.
func parseUsageCostEnv(raw string) (*usageCost, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	var cost usageCost
	if err := decoder.Decode(&cost); err != nil || decoder.More() {
		return nil, fmt.Errorf("%s must be one JSON object with currency, runner_hour, github_minute, pools, daily_budget and monthly_budget", usageCostEnv)
	}
	normalized, err := cost.normalize()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", usageCostEnv, err)
	}
	return normalized, nil
}

// rates returns the runner-hour and GitHub per-minute rates for a pool; nil
// means the time has no rate. Usage reads pool "" when no pools are
// configured, which is the default pool.
func (c *usageCost) rates(pool string) (runnerHour, githubMinute *float64) {
	if c == nil {
		return nil, nil
	}
	runnerHour, githubMinute = c.RunnerHour, c.GitHubMinute
	if pool == "" {
		pool = defaultWorkerPool
	}
	if override, ok := c.Pools[pool]; ok {
		if override.RunnerHour != nil {
			runnerHour = override.RunnerHour
		}
		if override.GitHubMinute != nil {
			githubMinute = override.GitHubMinute
		}
	}
	return runnerHour, githubMinute
}

// prices reports whether any rate of the kind is set, so a total of that kind can be shown.
func (c *usageCost) prices() (own, github bool) {
	if c == nil {
		return false, false
	}
	own, github = c.RunnerHour != nil, c.GitHubMinute != nil
	for _, pool := range c.Pools {
		own = own || pool.RunnerHour != nil
		github = github || pool.GitHubMinute != nil
	}
	return own, github
}

// usageAmount sums the cost of runner seconds that have a rate and counts the
// seconds that do not.
type usageAmount struct {
	amount   float64
	priced   int64
	unpriced int64
}

// add prices quantity, the runner seconds expressed in the rate's unit.
func (a *usageAmount) add(seconds int64, quantity float64, rate *float64) {
	if seconds <= 0 {
		return
	}
	if rate == nil {
		a.unpriced += seconds
		return
	}
	a.priced += seconds
	a.amount += quantity * *rate
}

func (a *usageAmount) merge(other usageAmount) {
	a.amount += other.amount
	a.priced += other.priced
	a.unpriced += other.unpriced
}

// value is the rounded amount, absent when no runner time had a rate but some
// had none, and whether part of the runner time had no rate.
func (a usageAmount) value() (*float64, bool) {
	if a.priced == 0 && a.unpriced > 0 {
		return nil, true
	}
	scale := math.Pow10(usageCostPrecision)
	amount := math.Round(a.amount*scale) / scale
	return &amount, a.unpriced > 0
}

// price adds the cost of runner seconds that ran in pool; githubMinutes is
// the same time in the whole minutes GitHub bills.
func (t *usageTotals) price(c *usageCost, pool string, seconds int64, githubMinutes float64) {
	runnerHour, githubMinute := c.rates(pool)
	t.own.add(seconds, float64(seconds)/3600, runnerHour)
	t.github.add(seconds, githubMinutes, githubMinute)
}

// finishCost fills the cost fields when rates are set. Savings need both
// amounts in full: a partial amount would understate one side.
func (t *usageTotals) finishCost(c *usageCost) {
	own, github := c.prices()
	if own {
		t.Cost, t.CostPartial = t.own.value()
	}
	if github {
		t.GitHubCost, t.GitHubCostPartial = t.github.value()
	}
	if t.Cost != nil && t.GitHubCost != nil && !t.CostPartial && !t.GitHubCostPartial {
		savings := math.Round((*t.GitHubCost-*t.Cost)*math.Pow10(usageCostPrecision)) / math.Pow10(usageCostPrecision)
		t.Savings = &savings
	}
}

// currencyDigits is the ISO 4217 minor unit of the currencies that do not use
// two decimal places; the remote CLI rounds amounts to it as the panel's
// Intl.NumberFormat does.
var currencyDigits = map[string]int{
	"BIF": 0, "CLP": 0, "DJF": 0, "GNF": 0, "ISK": 0, "JPY": 0, "KMF": 0, "KRW": 0, "PYG": 0,
	"RWF": 0, "UGX": 0, "UYI": 0, "VND": 0, "VUV": 0, "XAF": 0, "XOF": 0, "XPF": 0,
	"BHD": 3, "IQD": 3, "JOD": 3, "KWD": 3, "LYD": 3, "OMR": 3, "TND": 3,
}

// formatMoney prints an amount with the currency's minor unit, such as 12.30 for USD.
func formatMoney(amount float64, currency string) string {
	digits, ok := currencyDigits[currency]
	if !ok {
		digits = 2
	}
	text := strconv.FormatFloat(amount, 'f', digits, 64)
	if strings.Trim(text, "-0.") == "" {
		return strings.TrimPrefix(text, "-")
	}
	return text
}

// usageCostSummary describes a rate change for the audit trail.
func usageCostSummary(old, next *usageCost) string {
	describe := func(c *usageCost) string {
		if c == nil {
			return "unset"
		}
		rate := func(name string, value *float64) string {
			if value == nil {
				return ""
			}
			return " " + name + "=" + strconv.FormatFloat(*value, 'f', -1, 64)
		}
		text := c.Currency + rate("runner_hour", c.RunnerHour) + rate("github_minute", c.GitHubMinute) +
			rate("daily_budget", c.DailyBudget) + rate("monthly_budget", c.MonthlyBudget)
		for _, name := range slices.Sorted(maps.Keys(c.Pools)) {
			pool := c.Pools[name]
			text += " " + name + ":" + strings.TrimSpace(rate("runner_hour", pool.RunnerHour)+rate("github_minute", pool.GitHubMinute))
		}
		return text
	}
	summary := describe(old) + " -> " + describe(next)
	if runes := []rune(summary); len(runes) > settingsSummaryLimit {
		summary = string(runes[:settingsSummaryLimit-1]) + "…"
	}
	return summary
}

func (p *panelState) usageCost() *usageCost {
	if p == nil || p.operations == nil {
		return nil
	}
	return p.operations.current.Load().policy.UsageCost
}

type usageCostResponse struct {
	Cost *usageCost `json:"cost"`
}

// saveUsageCost replaces the cost rates, which live in the saved operation
// settings so queue backups carry them. PUT /api/settings keeps them as they are.
func (a *panelAccess) saveUsageCost(w http.ResponseWriter, r *http.Request, user panelIdentity, ops *operations) {
	var body *usageCost
	if !decodePanelJSONLimit(w, r, &body, 16<<10) {
		return
	}
	cost, err := body.normalize()
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if !ops.updates.TryLock() {
		http.Error(w, "Another settings update is in progress. Try again shortly.", http.StatusConflict)
		return
	}
	defer ops.updates.Unlock()
	old := ops.current.Load()
	next := *old
	next.policy.UsageCost = cost
	next.policy.Revision++
	payload, err := ops.encodeOverrides(next.policy)
	if err != nil {
		http.Error(w, "Could not save operation settings.", http.StatusServiceUnavailable)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	err = a.change(ctx, user, "usage_cost.update", usageCostSummary(old.policy.UsageCost, cost), func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `INSERT INTO operation_settings (id, revision, policy) VALUES (1, ?, ?)
		  ON CONFLICT(id) DO UPDATE SET revision=excluded.revision, policy=excluded.policy WHERE operation_settings.revision=?`,
			next.policy.Revision, string(payload), old.policy.Revision)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err == nil && count == 0 {
			return errSettingConflict
		}
		return err
	})
	switch {
	case errors.Is(err, errSettingConflict):
		http.Error(w, err.Error(), http.StatusConflict)
	case panelPermissionsChanged(w, err):
	case err != nil:
		http.Error(w, "Could not save operation settings.", http.StatusServiceUnavailable)
	default:
		ops.publish(old, &next)
		panelJSON(w, http.StatusOK, usageCostResponse{cost})
	}
}
