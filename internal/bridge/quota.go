package bridge

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	quotaCacheTTL       = 5 * time.Minute
	quotaRefreshWorkers = 12
	quotaMonthlyUnknown = "上游未提供可用的月度预算"
)

type keyQuotaWindow struct {
	Name        string  `json:"name"`
	CountsFor   string  `json:"counts_for,omitempty"`
	HasLimit    bool    `json:"has_limit,omitempty"`
	Limit       float64 `json:"limit"`
	Used        float64 `json:"used"`
	Remaining   float64 `json:"remaining"`
	UsedPercent float64 `json:"used_percent"`
	ResetAt     string  `json:"reset_at,omitempty"`
}

type keyQuota struct {
	Plan        string           `json:"plan,omitempty"`
	Kind        string           `json:"kind,omitempty"`
	Available   bool             `json:"available"`
	HasLimit    *bool            `json:"has_limit,omitempty"`
	Limit       float64          `json:"limit"`
	Used        float64          `json:"used"`
	Remaining   float64          `json:"remaining"`
	UsedPercent float64          `json:"used_percent"`
	Currency    string           `json:"currency,omitempty"`
	ResetAt     string           `json:"reset_at,omitempty"`
	Windows     []keyQuotaWindow `json:"windows,omitempty"`
	PayAsYouGo  bool             `json:"pay_as_you_go"`
	UpdatedAt   time.Time        `json:"updated_at"`
	Error       string           `json:"error,omitempty"`
}

type keyQuotas struct {
	Vibe      keyQuota  `json:"vibe"`
	Studio    keyQuota  `json:"studio"`
	UpdatedAt time.Time `json:"updated_at"`
}

func keySource(key apiKey) string {
	if key.Source != "" {
		return key.Source
	}
	if key.Quota != nil {
		return key.Quota.Kind
	}
	return ""
}

func configuredChannel(key apiKey) string {
	if key.Channel == "vibe" || key.Channel == "studio" {
		return key.Channel
	}
	switch keySource(key) {
	case "chat":
		return "vibe"
	case "api":
		return "studio"
	}
	return ""
}

func keyQuotaUsable(key keyQuota, now time.Time) bool {
	if !key.Available {
		return false
	}
	if keyQuotaPeriodExhausted(keyQuotaHasLimit(key), key.Remaining, key.UsedPercent, key.ResetAt, now) {
		return false
	}
	for _, window := range key.Windows {
		if keyQuotaPeriodExhausted(window.HasLimit, window.Remaining, window.UsedPercent, window.ResetAt, now) {
			return false
		}
	}
	return true
}

func keyQuotaPeriodExhausted(hasLimit bool, remaining, usedPercent float64, resetAt string, now time.Time) bool {
	if quotaPeriodExhausted(hasLimit, remaining, usedPercent) {
		if reset, err := time.Parse(time.RFC3339, resetAt); err == nil && !reset.After(now) {
			return false
		}
		return true
	}
	return false
}

func keyQuotaExhausted(key keyQuota, now time.Time) bool {
	if !key.Available || key.Error != "" {
		return false
	}
	if keyQuotaPeriodExhausted(keyQuotaHasLimit(key), key.Remaining, key.UsedPercent, key.ResetAt, now) {
		return true
	}
	for _, window := range key.Windows {
		if keyQuotaPeriodExhausted(window.HasLimit, window.Remaining, window.UsedPercent, window.ResetAt, now) {
			return true
		}
	}
	return false
}

func bothQuotaPoolsExhausted(quotas *keyQuotas, now time.Time) bool {
	if quotas == nil {
		return false
	}
	return keyQuotaExhausted(quotas.Vibe, now) && keyQuotaExhausted(quotas.Studio, now)
}

// activeChannel uses the preferred channel while it is usable and otherwise
// falls back to the other pool. Explicit channel choices act as preferences;
// only an explicit Studio preference no longer prevents a Vibe fallback.
func activeChannel(key apiKey) string {
	preferred := configuredChannel(key)
	if preferred == "" {
		return ""
	}
	if key.Quotas == nil {
		return preferred
	}
	now := time.Now()
	if preferred == "vibe" {
		if keyQuotaUsable(key.Quotas.Vibe, now) {
			return "vibe"
		}
		if keyQuotaUsable(key.Quotas.Studio, now) {
			return "studio"
		}
	} else {
		if keyQuotaUsable(key.Quotas.Studio, now) {
			return "studio"
		}
		if keyQuotaUsable(key.Quotas.Vibe, now) {
			return "vibe"
		}
	}
	return preferred
}

func selectedQuota(key apiKey) *keyQuota {
	if key.Quotas != nil {
		switch activeChannel(key) {
		case "vibe":
			return &key.Quotas.Vibe
		case "studio":
			return &key.Quotas.Studio
		}
	}
	if key.Quota != nil && ((activeChannel(key) == "vibe" && key.Quota.Kind == "chat") || (activeChannel(key) == "studio" && key.Quota.Kind == "api")) {
		return key.Quota
	}
	return nil
}

func migrateKeyQuota(key *apiKey) {
	if key.Source == "" {
		key.Source = keySource(*key)
	}
	if key.Quotas == nil && key.Quota != nil {
		key.Quotas = &keyQuotas{Vibe: keyQuota{Kind: "chat"}, Studio: keyQuota{Kind: "api"}}
		if key.Quota.Kind == "chat" {
			key.Quotas.Vibe = *key.Quota
		} else if key.Quota.Kind == "api" {
			key.Quotas.Studio = *key.Quota
		}
	}
}

// Coalesce concurrent refreshes per credential without holding the state lock during HTTP.
var quotaLocks sync.Map

func refreshQuota(body []byte, callbackID string) ([]byte, error) {
	var input struct {
		ID    string `json:"id"`
		Force bool   `json:"force"`
	}
	if json.Unmarshal(body, &input) != nil || input.ID == "" {
		return managementJSONStatus(400, map[string]string{"error": "请选择凭证"})
	}
	key, err := refreshKeyQuotas(input.ID, input.Force, callbackID)
	if err != nil {
		return mutationError(err)
	}
	return managementJSON(publicKey(key))
}

type quotaPeriodCheck struct {
	Name        string  `json:"name"`
	HasLimit    bool    `json:"has_limit,omitempty"`
	Limit       float64 `json:"limit"`
	Used        float64 `json:"used"`
	Remaining   float64 `json:"remaining"`
	UsedPercent float64 `json:"used_percent"`
	ResetAt     string  `json:"reset_at,omitempty"`
	Exhausted   bool    `json:"exhausted"`
}

type quotaCheckResult struct {
	ID         string             `json:"id"`
	Channel    string             `json:"channel"`
	Currency   string             `json:"currency,omitempty"`
	Available  bool               `json:"available"`
	Usable     bool               `json:"usable"`
	OverLimit  bool               `json:"over_limit"`
	PayAsYouGo bool               `json:"pay_as_you_go"`
	Error      string             `json:"error,omitempty"`
	Periods    []quotaPeriodCheck `json:"periods"`
}

func keyQuotaHasLimit(quota keyQuota) bool {
	if quota.HasLimit != nil {
		return *quota.HasLimit
	}
	// Older persisted states always stored a limit, including an explicit zero.
	return true
}

func boolRef(value bool) *bool {
	return &value
}

func quotaPeriodExhausted(hasLimit bool, remaining, usedPercent float64) bool {
	return usedPercent >= 100 || (hasLimit && remaining <= 0)
}

func evaluateQuotaCheck(key apiKey) quotaCheckResult {
	return evaluateQuotaCheckChannel(key, activeChannel(key))
}

func evaluateQuotaCheckChannel(key apiKey, channel string) quotaCheckResult {
	result := quotaCheckResult{ID: key.ID, Channel: channel, Periods: []quotaPeriodCheck{}}
	if result.Channel == "" {
		result.Error = "尚未识别凭证来源，请选择使用渠道"
		return result
	}
	if key.Quotas == nil {
		result.Error = "尚未获取额度"
		return result
	}
	var quota *keyQuota
	if channel == "vibe" {
		quota = &key.Quotas.Vibe
	} else {
		quota = &key.Quotas.Studio
	}
	result.Currency = quota.Currency
	result.PayAsYouGo = quota.PayAsYouGo
	if quota.Error != "" {
		result.Error = quota.Error
		return result
	}
	if !quota.Available {
		result.Error = quotaMonthlyUnknown
		return result
	}
	result.Available = true
	monthlyHasLimit := keyQuotaHasLimit(*quota)
	periods := make([]quotaPeriodCheck, 0, 1+len(quota.Windows))
	periods = append(periods, quotaPeriodCheck{
		Name: "month", HasLimit: monthlyHasLimit, Limit: quota.Limit, Used: quota.Used, Remaining: quota.Remaining,
		UsedPercent: quota.UsedPercent, ResetAt: quota.ResetAt,
		Exhausted: quotaPeriodExhausted(monthlyHasLimit, quota.Remaining, quota.UsedPercent),
	})
	for _, window := range quota.Windows {
		periods = append(periods, quotaPeriodCheck{
			Name: window.Name, HasLimit: window.HasLimit, Limit: window.Limit, Used: window.Used, Remaining: window.Remaining,
			UsedPercent: window.UsedPercent, ResetAt: window.ResetAt,
			Exhausted: quotaPeriodExhausted(window.HasLimit, window.Remaining, window.UsedPercent),
		})
	}
	result.Periods = periods
	for _, period := range periods {
		if period.Exhausted {
			result.OverLimit = true
			break
		}
	}
	result.Usable = !result.OverLimit
	return result
}

// A request through an auto-channel Vibe key refreshes stale quota data before
// choosing the pool. The refresh is cached by quotaCacheTTL and serialized by
// the per-key quota lock, so it adds at most one check per key per TTL.
func refreshAutoQuotaForRequest(key apiKey, callbackID string) apiKey {
	if configuredChannel(key) == "" || key.Quotas == nil {
		return key
	}
	if _, exists := getNativeKey(key.ID); !exists {
		return key
	}
	if time.Since(key.Quotas.UpdatedAt) < quotaCacheTTL {
		return key
	}
	refreshed, err := refreshKeyQuotas(key.ID, false, callbackID)
	if err != nil {
		return key
	}
	key.Quotas = refreshed.Quotas
	key.Quota = refreshed.Quota
	key.Enabled = refreshed.Enabled
	if refreshed.Source != "" {
		key.Source = refreshed.Source
	}
	return key
}

// checkKeyQuota refreshes one credential and reports whether its active pool
// has any monthly or inner-window limit exhausted.
func checkKeyQuota(body []byte, callbackID string) ([]byte, error) {
	var input struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(body, &input) != nil || strings.TrimSpace(input.ID) == "" {
		return managementJSONStatus(http.StatusBadRequest, map[string]string{"error": "请选择凭证"})
	}
	key, err := refreshKeyQuotas(input.ID, true, callbackID)
	if err != nil {
		return mutationError(err)
	}
	return managementJSON(map[string]any{"check": evaluateQuotaCheck(key), "key": publicKey(key)})
}

type quotaRefreshFailure struct {
	ID    string `json:"id"`
	Error string `json:"error"`
}

// refreshQuotasBatch refreshes many credentials with bounded concurrency. The
// console still uses the single-key endpoint for one-card refreshes; native
// quota providers share refreshKeyQuotas' per-key lock and five-minute cache.
func refreshQuotasBatch(body []byte, callbackID string) ([]byte, error) {
	var input struct {
		IDs   []string `json:"ids"`
		Force bool     `json:"force"`
	}
	if len(bytes.TrimSpace(body)) > 0 && json.Unmarshal(body, &input) != nil {
		return managementJSONStatus(http.StatusBadRequest, map[string]string{"error": "额度刷新参数无效"})
	}
	snapshot := currentState()
	wanted := make(map[string]bool, len(input.IDs))
	for _, id := range input.IDs {
		if id != "" {
			wanted[id] = true
		}
	}
	ids := make([]string, 0, len(snapshot.Keys))
	for _, key := range snapshot.Keys {
		if len(wanted) == 0 || wanted[key.ID] {
			ids = append(ids, key.ID)
		}
	}
	if len(ids) == 0 {
		return managementJSON(map[string]any{"keys": []safeKey{}})
	}
	workers := min(quotaRefreshWorkers, len(ids))
	jobs := make(chan string, len(ids))
	for _, id := range ids {
		jobs <- id
	}
	close(jobs)
	type result struct {
		id  string
		key apiKey
		err error
	}
	results := make(chan result, len(ids))
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for id := range jobs {
				key, err := refreshKeyQuotas(id, input.Force, callbackID)
				results <- result{id: id, key: key, err: err}
			}
		}()
	}
	wg.Wait()
	close(results)
	refreshed := make(map[string]apiKey, len(ids))
	failures := make([]quotaRefreshFailure, 0)
	for result := range results {
		if result.err != nil {
			failures = append(failures, quotaRefreshFailure{ID: result.id, Error: result.err.Error()})
			continue
		}
		refreshed[result.id] = result.key
	}
	settings := currentState()
	keys := make([]safeKey, 0, len(refreshed))
	for _, id := range ids {
		if key, ok := refreshed[id]; ok {
			keys = append(keys, publicKeyFromState(settings, key))
		}
	}
	response := map[string]any{"keys": keys}
	if len(failures) > 0 {
		response["errors"] = failures
	}
	return managementJSON(response)
}

// Both the plugin console and CPA's quota provider share persistence and cache.
func refreshKeyQuotas(id string, force bool, callbackID string, nativeProxy ...string) (apiKey, error) {
	lock, _ := quotaLocks.LoadOrStore(id, &sync.Mutex{})
	mutex := lock.(*sync.Mutex)
	mutex.Lock()
	defer mutex.Unlock()
	key, ok := getKey(id)
	if !ok {
		return apiKey{}, &statusError{Status: 404, Message: "凭证不存在"}
	}
	if key.Quotas != nil && time.Since(key.Quotas.UpdatedAt) < quotaCacheTTL && !force {
		return key, nil
	}
	if len(nativeProxy) > 0 {
		key.NativeProxyURL = &nativeProxy[0]
	}
	quotas, source, err := fetchKeyQuotas(key, callbackID)
	if err != nil {
		quotas.Vibe.Error, quotas.Studio.Error = err.Error(), err.Error()
	}
	// Keep each pool's last successful value and timestamp independently.
	merge := func(fresh keyQuota, old *keyQuota) keyQuota {
		if fresh.Error != "" && !fresh.Available && old != nil && old.Available {
			previous := *old
			previous.Error = fresh.Error
			return previous
		}
		return fresh
	}
	if key.Quotas != nil {
		quotas.Vibe = merge(quotas.Vibe, &key.Quotas.Vibe)
		quotas.Studio = merge(quotas.Studio, &key.Quotas.Studio)
	} else if key.Quota != nil {
		if key.Quota.Kind == "chat" {
			quotas.Vibe = merge(quotas.Vibe, key.Quota)
		} else if key.Quota.Kind == "api" {
			quotas.Studio = merge(quotas.Studio, key.Quota)
		}
	}
	before := currentState()
	disabled := false
	if err := mutateState(func(s *pluginState) error {
		for i := range s.Keys {
			if s.Keys[i].ID == key.ID {
				if s.Keys[i].Secret != key.Secret || s.Keys[i].BaseURL != key.BaseURL {
					return &statusError{409, "凭证已更新，请重新刷新额度"}
				}
				if source != "" {
					s.Keys[i].Source = source
				} else if s.Keys[i].Source == "" {
					s.Keys[i].Source = keySource(key)
				}
				s.Keys[i].Quotas = &quotas
				s.Keys[i].Quota = selectedQuota(s.Keys[i])
				now := time.Now()
				if bothQuotaPoolsExhausted(s.Keys[i].Quotas, now) {
					if s.Keys[i].Enabled {
						s.Keys[i].Enabled = false
						s.Keys[i].AutoDisabled = true
						disabled = true
					}
				} else if s.Keys[i].AutoDisabled && (freshQuotaUsable(s.Keys[i].Quotas.Vibe, now) || freshQuotaUsable(s.Keys[i].Quotas.Studio, now)) {
					s.Keys[i].Enabled = true
					s.Keys[i].AutoDisabled = false
					disabled = true
				}
				key = s.Keys[i]
				return nil
			}
		}
		return &statusError{404, "凭证已删除"}
	}); err != nil {
		return apiKey{}, err
	}
	if disabled && nativeAuthEnabled.Load() {
		nativeEditMu.Lock()
		syncErr := syncNativeAuthsAfterMutation(&before)
		nativeEditMu.Unlock()
		if syncErr != nil {
			return apiKey{}, syncErr
		}
	}
	return key, nil
}

func quotaJSON(endpoint string, key apiKey, callbackID string, result any) error {
	proxyURL, err := credentialProxyURL(currentState(), key)
	if err != nil {
		return err
	}
	raw, err := doUpstreamHTTP(nil, upstreamRequest{Method: http.MethodGet, URL: endpoint, Headers: http.Header{"Authorization": {"Bearer " + key.Secret}, "Accept": {"application/json"}}, HostCallbackID: callbackID}, proxyURL)
	if err != nil {
		return fmt.Errorf("额度服务暂时无法连接")
	}
	var response upstreamResponse
	if json.Unmarshal(raw, &response) != nil {
		return fmt.Errorf("额度响应无效")
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("额度暂不可用（HTTP %d）", response.StatusCode)
	}
	if json.Unmarshal(response.Body, result) != nil {
		return fmt.Errorf("额度数据格式无效")
	}
	return nil
}

func fetchQuota(key apiKey, callbackID string) (keyQuota, error) {
	quotas, source, err := fetchKeyQuotas(key, callbackID)
	key.Quotas = &quotas
	if source != "" {
		key.Source = source
	}
	quota := selectedQuota(key)
	if quota == nil {
		if err != nil {
			return keyQuota{}, err
		}
		return keyQuota{}, fmt.Errorf("尚未识别凭证来源，请选择使用渠道")
	}
	if err == nil && quota.Error != "" {
		err = fmt.Errorf("%s", quota.Error)
	}
	return *quota, err
}

func fetchKeyQuotas(key apiKey, callbackID string) (keyQuotas, string, error) {
	proxyURL, proxyErr := credentialProxyURL(currentState(), key)
	key.NativeProxyURL = &proxyURL
	now := time.Now().UTC()
	quotas := keyQuotas{UpdatedAt: now, Vibe: keyQuota{Kind: "chat", UpdatedAt: now}, Studio: keyQuota{Kind: "api", UpdatedAt: now}}
	if proxyErr != nil {
		return quotas, "", proxyErr
	}
	base := strings.TrimRight(key.BaseURL, "/")
	if base == "" {
		base = defaultBaseURL
	}
	parsed, err := url.Parse(base)
	if err != nil || (parsed.Host != "api.mistral.ai" && parsed.Host != "api.eu.mistral.ai" && parsed.Host != "api.us.mistral.ai") || parsed.Scheme != "https" {
		return quotas, "", fmt.Errorf("此 API 地址未提供 Mistral 官方额度查询")
	}
	var identity struct {
		Kind string `json:"plan_type"`
		Name string `json:"plan_name"`
	}
	// Billing is useful even when the console identity service is unavailable.
	source := ""
	if quotaJSON("https://console.mistral.ai/api/vibe/whoami", key, callbackID, &identity) == nil {
		source = strings.ToLower(strings.TrimSpace(identity.Kind))
	}
	var budget map[string]json.RawMessage
	if err := quotaJSON(base+"/billing/budget", key, callbackID, &budget); err != nil {
		return quotas, source, err
	}
	var subscription struct {
		Plan     string `json:"plan_name"`
		Payg     bool   `json:"payg_enabled"`
		VibePayg bool   `json:"vibe_payg_enabled"`
	}
	_ = quotaJSON(base+"/billing/subscription", key, callbackID, &subscription)
	plan := subscription.Plan
	if plan == "" {
		plan = identity.Name
	}
	quotas.Vibe = parseBudget(budget["vibe_budget"], "chat", plan, subscription.VibePayg, now)
	quotas.Studio = parseBudget(budget["api_budget"], "api", plan, subscription.Payg, now)
	return quotas, source, nil
}

type budgetWindowDetail struct {
	Name            string   `json:"name"`
	CountsFor       string   `json:"counts_for"`
	Amount          *float64 `json:"amount"`
	Used            *float64 `json:"used"`
	UsagePercentage *float64 `json:"usage_percentage"`
	ResetsAt        string   `json:"resets_at"`
}

func parseBudget(raw json.RawMessage, kind, plan string, payg bool, now time.Time) keyQuota {
	quota := keyQuota{Kind: kind, Plan: plan, PayAsYouGo: payg, UpdatedAt: now}
	var detail struct {
		Limit      *float64             `json:"initial_budget"`
		Percentage *float64             `json:"usage_percentage"`
		Currency   string               `json:"currency"`
		ResetAt    string               `json:"reset_at"`
		Payg       *bool                `json:"payg_enabled"`
		Windows    []budgetWindowDetail `json:"windows"`
	}
	if json.Unmarshal(raw, &detail) != nil {
		quota.Error = quotaMonthlyUnknown
		return quota
	}
	if detail.Payg != nil {
		quota.PayAsYouGo = *detail.Payg
	}
	quota.Currency = strings.TrimSpace(detail.Currency)
	if detail.Limit != nil && detail.Percentage != nil && *detail.Limit >= 0 {
		quota.Available = true
		quota.HasLimit = boolRef(true)
		quota.Limit = *detail.Limit
		quota.UsedPercent = max(0, *detail.Percentage)
		quota.Used = quota.Limit * quota.UsedPercent / 100
		quota.Remaining = max(0, quota.Limit-quota.Used)
		quota.ResetAt = detail.ResetAt
	} else if detail.Percentage != nil {
		// The account may expose only a percentage without a numeric budget.
		quota.Available = true
		quota.HasLimit = boolRef(false)
		quota.UsedPercent = max(0, *detail.Percentage)
		quota.ResetAt = detail.ResetAt
	}
	windows := make([]keyQuotaWindow, 0, len(detail.Windows))
	indexes := make(map[string]int, len(detail.Windows))
	scores := make(map[string]int, len(detail.Windows))
	for _, win := range detail.Windows {
		name := strings.ToLower(strings.TrimSpace(win.Name))
		if name == "" {
			continue
		}
		if name == "month" || name == "member_month" {
			if win.ResetsAt != "" && (quota.ResetAt == "" || !quota.Available) {
				quota.ResetAt = win.ResetsAt
			}
			if !quota.Available {
				var monthPercent *float64
				if win.UsagePercentage != nil {
					value := max(0, *win.UsagePercentage)
					monthPercent = &value
				} else if win.Amount != nil && *win.Amount > 0 && win.Used != nil {
					value := max(0, *win.Used / *win.Amount * 100)
					monthPercent = &value
				}
				monthAmount := win.Amount
				if monthAmount == nil {
					monthAmount = detail.Limit
				}
				if monthPercent != nil {
					quota.Available = true
					quota.UsedPercent = *monthPercent
					if monthAmount != nil && *monthAmount >= 0 {
						quota.HasLimit = boolRef(true)
						quota.Limit = *monthAmount
						quota.Used = quota.Limit * quota.UsedPercent / 100
						if win.Used != nil {
							quota.Used = max(0, *win.Used)
						}
						quota.Remaining = max(0, quota.Limit-quota.Used)
					} else {
						quota.HasLimit = boolRef(false)
					}
				}
			}
			continue
		}
		if win.Amount != nil && *win.Amount < 0 {
			continue
		}
		hasLimit := win.Amount != nil
		var usedPercent float64
		if win.UsagePercentage != nil {
			usedPercent = max(0, *win.UsagePercentage)
		} else if hasLimit && *win.Amount > 0 && win.Used != nil {
			usedPercent = max(0, *win.Used / *win.Amount * 100)
		} else {
			continue
		}
		var limit, used, remaining float64
		if hasLimit {
			limit = *win.Amount
			used = limit * usedPercent / 100
			if win.Used != nil {
				used = max(0, *win.Used)
			}
			remaining = max(0, limit-used)
		}
		window := keyQuotaWindow{
			Name:        name,
			CountsFor:   strings.TrimSpace(win.CountsFor),
			HasLimit:    hasLimit,
			Limit:       limit,
			Used:        used,
			Remaining:   remaining,
			UsedPercent: usedPercent,
			ResetAt:     win.ResetsAt,
		}
		score := windowPreference(window.CountsFor)
		if index, exists := indexes[name]; exists {
			if score > scores[name] || (score == scores[name] && !windows[index].HasLimit && window.HasLimit) {
				windows[index] = window
				scores[name] = score
			}
			continue
		}
		indexes[name] = len(windows)
		scores[name] = score
		windows = append(windows, window)
	}
	quota.Windows = windows
	if !quota.Available {
		quota.Error = quotaMonthlyUnknown
	}
	return quota
}

// Mistral may expose the same window for several scopes. A key's own usage is
// the most relevant display, followed by its seat and then the organization.
func windowPreference(countsFor string) int {
	switch strings.ToLower(strings.TrimSpace(countsFor)) {
	case "user":
		return 3
	case "member":
		return 2
	case "customer":
		return 1
	default:
		return 0
	}
}
