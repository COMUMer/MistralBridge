package bridge

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestParseBudgetLimitsAndWindows(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	raw := []byte(`{
		"initial_budget": 300,
		"usage_percentage": 42.5,
		"currency": "EUR",
		"reset_at": "2027-01-01T00:00:00Z",
		"payg_enabled": true,
		"included": true,
		"windows": [
			{"name":"month","counts_for":"customer","amount":300,"used":127.5,"usage_percentage":42.5,"included":true,"resets_at":"2027-01-01T00:00:00Z"},
			{"name":"week","counts_for":"customer","amount":90,"used":10,"usage_percentage":11.1,"included":true,"resets_at":"2026-12-28T00:00:00Z"},
			{"name":"week","counts_for":"user","amount":100,"used":40,"usage_percentage":40,"included":true,"resets_at":"2026-12-28T00:00:00Z"},
			{"name":"5h","counts_for":"user","amount":20,"used":5,"usage_percentage":25,"included":true,"resets_at":"2026-12-24T20:00:00Z"}
		]
	}`)
	quota := parseBudget(raw, "chat", "PRO", false, now)
	if !quota.Available || quota.Limit != 300 || quota.UsedPercent != 42.5 || quota.Used != 127.5 || quota.Remaining != 172.5 || !quota.PayAsYouGo || quota.ResetAt != "2027-01-01T00:00:00Z" {
		t.Fatalf("monthly quota = %+v", quota)
	}
	if len(quota.Windows) != 2 {
		t.Fatalf("windows = %+v", quota.Windows)
	}
	week := quota.Windows[0]
	if week.Name != "week" || week.CountsFor != "user" || week.Limit != 100 || week.Used != 40 || week.Remaining != 60 || week.UsedPercent != 40 || week.ResetAt != "2026-12-28T00:00:00Z" {
		t.Fatalf("weekly window = %+v", week)
	}
	fiveHours := quota.Windows[1]
	if fiveHours.Name != "5h" || fiveHours.Limit != 20 || fiveHours.Used != 5 || fiveHours.Remaining != 15 || fiveHours.ResetAt != "2026-12-24T20:00:00Z" {
		t.Fatalf("5h window = %+v", fiveHours)
	}

	fallback := parseBudget([]byte(`{
		"currency": "USD",
		"windows": [
			{"name":"month","counts_for":"customer","amount":12.5,"used":2.5,"usage_percentage":20,"included":true,"resets_at":"2027-01-01T00:00:00Z"}
		]
	}`), "api", "", false, now)
	if !fallback.Available || fallback.Limit != 12.5 || fallback.Used != 2.5 || fallback.Remaining != 10 || fallback.Currency != "USD" || fallback.ResetAt != "2027-01-01T00:00:00Z" || len(fallback.Windows) != 0 {
		t.Fatalf("month fallback = %+v", fallback)
	}

	null := parseBudget([]byte(`null`), "chat", "", false, now)
	if null.Available || null.Error == "" {
		t.Fatalf("null budget = %+v", null)
	}
}

func TestParseBudgetWindowsWithoutAmounts(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	quota := parseBudget([]byte(`{
		"initial_budget": 300,
		"usage_percentage": 10,
		"currency": "USD",
		"reset_at": "2027-01-22T00:00:00Z",
		"windows": [
			{"name":"week","counts_for":"user","usage_percentage":40,"resets_at":"2026-12-28T00:00:00Z"},
			{"name":"5h","counts_for":"user","usage_percentage":100,"resets_at":"2026-12-24T20:00:00Z"},
			{"name":"day","counts_for":"user","usage_percentage":5}
		]
	}`), "chat", "PRO", false, now)
	if !quota.Available || len(quota.Windows) != 3 {
		t.Fatalf("windows without amounts = %+v", quota)
	}
	week := quota.Windows[0]
	if week.Name != "week" || week.HasLimit || week.Limit != 0 || week.UsedPercent != 40 || week.ResetAt != "2026-12-28T00:00:00Z" {
		t.Fatalf("weekly window without amount = %+v", week)
	}
	if quota.Windows[1].Name != "5h" || quota.Windows[1].HasLimit || !quotaPeriodExhausted(quota.Windows[1].HasLimit, quota.Windows[1].Remaining, quota.Windows[1].UsedPercent) {
		t.Fatalf("5h window without amount = %+v", quota.Windows[1])
	}
	key := apiKey{ID: "one", Channel: "vibe", Source: "chat", Quotas: &keyQuotas{Vibe: quota}}
	check := evaluateQuotaCheckChannel(key, "vibe")
	if check.Usable || !check.OverLimit || len(check.Periods) != 4 || check.Periods[1].HasLimit || !check.Periods[2].Exhausted {
		t.Fatalf("quota check without amounts = %+v", check)
	}

	percentOnly := parseBudget([]byte(`{
		"windows": [
			{"name":"month","counts_for":"user","usage_percentage":0.5,"resets_at":"2027-01-22T00:00:00Z"},
			{"name":"week","counts_for":"user","usage_percentage":0.2,"resets_at":"2026-12-31T00:00:00Z"}
		]
	}`), "chat", "PRO", false, now)
	if !percentOnly.Available || keyQuotaHasLimit(percentOnly) || percentOnly.UsedPercent != 0.5 || percentOnly.ResetAt != "2027-01-22T00:00:00Z" || len(percentOnly.Windows) != 1 {
		t.Fatalf("percent-only month window = %+v", percentOnly)
	}
	if week := percentOnly.Windows[0]; week.Name != "week" || week.HasLimit || week.UsedPercent != 0.2 || week.ResetAt != "2026-12-31T00:00:00Z" {
		t.Fatalf("percent-only week window = %+v", week)
	}
	percentCheck := evaluateQuotaCheck(apiKey{ID: "two", Channel: "vibe", Source: "chat", Quotas: &keyQuotas{Vibe: percentOnly}})
	if !percentCheck.Usable || percentCheck.OverLimit || len(percentCheck.Periods) != 2 || percentCheck.Periods[0].HasLimit || percentCheck.Periods[1].HasLimit {
		t.Fatalf("percent-only quota check = %+v", percentCheck)
	}

	topLevelPercent := parseBudget([]byte(`{"usage_percentage":2.5,"reset_at":"2027-01-22T00:00:00Z"}`), "chat", "PRO", false, now)
	if !topLevelPercent.Available || keyQuotaHasLimit(topLevelPercent) || topLevelPercent.UsedPercent != 2.5 || topLevelPercent.ResetAt != "2027-01-22T00:00:00Z" {
		t.Fatalf("top-level percent-only quota = %+v", topLevelPercent)
	}
}

func TestBatchQuotaRefreshParallelAndCache(t *testing.T) {
	isolatedState(t)
	const count = 16
	keys := make([]apiKey, 0, count)
	for i := 0; i < count; i++ {
		keys = append(keys, apiKey{ID: fmt.Sprintf("key-%02d", i), Secret: fmt.Sprintf("secret-%02d", i), Enabled: true, BaseURL: defaultBaseURL})
	}
	state.Keys = keys
	var inFlight, maxInFlight, calls atomic.Int32
	hostCall = func(method string, payload any) (json.RawMessage, error) {
		if method != "host.http.do" {
			return nil, fmt.Errorf("unexpected host method %s", method)
		}
		req := payload.(upstreamRequest)
		if req.HostCallbackID != "batch-context" {
			return nil, fmt.Errorf("lost callback context")
		}
		current := inFlight.Add(1)
		defer inFlight.Add(-1)
		for {
			old := maxInFlight.Load()
			if current <= old || maxInFlight.CompareAndSwap(old, current) {
				break
			}
		}
		calls.Add(1)
		time.Sleep(5 * time.Millisecond)
		body := `{"plan_type":"api","plan_name":"PRO"}`
		if strings.HasSuffix(req.URL, "budget") {
			body = `{"vibe_budget":{"initial_budget":200,"usage_percentage":25,"currency":"EUR","reset_at":"2027-01-01T00:00:00Z","windows":[{"name":"week","counts_for":"user","amount":100,"used":40,"usage_percentage":40,"resets_at":"2026-12-28T00:00:00Z"}]},"api_budget":{"initial_budget":20,"usage_percentage":50,"currency":"EUR","windows":[{"name":"week","counts_for":"user","amount":10,"used":2,"usage_percentage":20,"resets_at":"2026-12-28T00:00:00Z"}]}}`
		}
		if strings.HasSuffix(req.URL, "subscription") {
			body = `{"plan_name":"PRO","vibe_payg_enabled":true}`
		}
		return json.Marshal(upstreamResponse{StatusCode: http.StatusOK, Body: []byte(body)})
	}
	input := []byte(`{"force":true}`)
	raw, err := json.Marshal(managementRequest{Method: http.MethodPost, Path: pluginRoutePrefix + "/keys/quota/refresh", Body: input, HostCallbackID: "batch-context"})
	if err != nil {
		t.Fatal(err)
	}
	reply, err := HandleMethod("management.handle", raw)
	if err != nil {
		t.Fatal(err)
	}
	var env envelope
	if err := json.Unmarshal(reply, &env); err != nil || !env.OK {
		t.Fatalf("response = %s, %v", reply, err)
	}
	var result managementResponse
	if err := json.Unmarshal(env.Result, &result); err != nil || result.StatusCode != http.StatusOK {
		t.Fatalf("management response = %s, %v", reply, err)
	}
	var payload struct {
		Keys   []safeKey             `json:"keys"`
		Errors []quotaRefreshFailure `json:"errors"`
	}
	if err := json.Unmarshal(result.Body, &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Keys) != count || len(payload.Errors) != 0 {
		t.Fatalf("batch response keys=%d errors=%+v body=%s", len(payload.Keys), payload.Errors, result.Body)
	}
	if calls.Load() != count*3 {
		t.Fatalf("batch calls = %d, want %d", calls.Load(), count*3)
	}
	if maxInFlight.Load() <= 1 || maxInFlight.Load() > quotaRefreshWorkers {
		t.Fatalf("max in-flight = %d, workers = %d", maxInFlight.Load(), quotaRefreshWorkers)
	}
	for _, key := range payload.Keys {
		if key.Quotas == nil || !key.Quotas.Vibe.Available || len(key.Quotas.Vibe.Windows) != 1 || key.Quotas.Vibe.Windows[0].Name != "week" || key.Quotas.Vibe.Windows[0].Remaining != 60 || key.Quotas.Vibe.Windows[0].Limit != 100 {
			t.Fatalf("key quota = %+v", key)
		}
		if len(key.Quotas.Studio.Windows) != 1 || key.Quotas.Studio.Windows[0].Remaining != 8 {
			t.Fatalf("studio quota = %+v", key.Quotas.Studio)
		}
	}
	before := calls.Load()
	response := managementCall(t, "POST", "/keys/quota/refresh", `{}`)
	if response.StatusCode != http.StatusOK || calls.Load() != before {
		t.Fatalf("cached batch refreshed upstream again: status=%d calls=%d before=%d", response.StatusCode, calls.Load(), before)
	}
	var cachedPayload struct {
		Keys []safeKey `json:"keys"`
	}
	if err := json.Unmarshal(response.Body, &cachedPayload); err != nil || len(cachedPayload.Keys) != count {
		t.Fatalf("cached response = %s, %v", response.Body, err)
	}
}

func TestBatchQuotaRefreshHonorsIDsAndIgnoresUnknown(t *testing.T) {
	isolatedState(t)
	state.Keys = []apiKey{{ID: "one", Secret: "secret-one", Enabled: true, BaseURL: defaultBaseURL}, {ID: "two", Secret: "secret-two", Enabled: true, BaseURL: defaultBaseURL}}
	var calls atomic.Int32
	hostCall = func(method string, payload any) (json.RawMessage, error) {
		if method == "host.http.do" {
			calls.Add(1)
			body := `{"plan_type":"chat"}`
			if strings.HasSuffix(payload.(upstreamRequest).URL, "budget") {
				body = `{"vibe_budget":{"initial_budget":10,"usage_percentage":10},"api_budget":null}`
			}
			return json.Marshal(upstreamResponse{StatusCode: http.StatusOK, Body: []byte(body)})
		}
		return nil, fmt.Errorf("unexpected host method %s", method)
	}
	response := managementCall(t, "POST", "/keys/quota/refresh", `{"ids":["one"],"force":true}`)
	if response.StatusCode != http.StatusOK || calls.Load() != 3 {
		t.Fatalf("filtered batch: status=%d calls=%d body=%s", response.StatusCode, calls.Load(), response.Body)
	}
	var payload struct {
		Keys []safeKey `json:"keys"`
	}
	if err := json.Unmarshal(response.Body, &payload); err != nil || len(payload.Keys) != 1 || payload.Keys[0].ID != "one" {
		t.Fatalf("filtered response = %s, %v", response.Body, err)
	}
	response = managementCall(t, "POST", "/keys/quota/refresh", `{"ids":["missing"],"force":true}`)
	if response.StatusCode != http.StatusOK || calls.Load() != 3 {
		t.Fatalf("unknown id should be ignored, got %s", response.Body)
	}
	if err := json.Unmarshal(response.Body, &payload); err != nil || len(payload.Keys) != 0 {
		t.Fatalf("unknown id response = %s, %v", response.Body, err)
	}
}
