package bridge

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func TestEvaluateQuotaCheck(t *testing.T) {
	quota := keyQuota{
		Kind: "chat", Available: true, Limit: 200, Used: 50, Remaining: 150, UsedPercent: 25, Currency: "EUR",
		ResetAt: "2027-01-01T00:00:00Z", PayAsYouGo: true,
		Windows: []keyQuotaWindow{{Name: "week", HasLimit: true, Limit: 100, Used: 40, Remaining: 60, UsedPercent: 40, ResetAt: "2026-12-28T00:00:00Z"}},
	}
	key := apiKey{ID: "one", Channel: "vibe", Source: "chat", Quotas: &keyQuotas{
		Vibe:   quota,
		Studio: keyQuota{Kind: "api", Available: true, Limit: 20, Used: 15, Remaining: 5, UsedPercent: 75, Currency: "EUR"},
	}}

	got := evaluateQuotaCheck(key)
	if !got.Available || !got.Usable || got.OverLimit || got.Channel != "vibe" || got.Currency != "EUR" || !got.PayAsYouGo {
		t.Fatalf("usable check = %+v", got)
	}
	if len(got.Periods) != 2 || got.Periods[0].Name != "month" || got.Periods[1].Name != "week" || got.Periods[0].Exhausted || got.Periods[1].Exhausted {
		t.Fatalf("usable periods = %+v", got.Periods)
	}

	quota.Windows[0].Used, quota.Windows[0].UsedPercent, quota.Windows[0].Remaining = 100, 100, 0
	got = evaluateQuotaCheckChannel(key, "vibe")
	if !got.Available || got.Usable || !got.OverLimit || !got.Periods[1].Exhausted || got.Periods[0].Exhausted {
		t.Fatalf("weekly exhausted check = %+v", got)
	}

	key.Quotas.Vibe.Windows[0].Used, key.Quotas.Vibe.Windows[0].UsedPercent, key.Quotas.Vibe.Windows[0].Remaining = 40, 40, 60
	key.Quotas.Vibe.Used, key.Quotas.Vibe.UsedPercent, key.Quotas.Vibe.Remaining = 200, 100, 0
	got = evaluateQuotaCheckChannel(key, "vibe")
	if !got.OverLimit || got.Usable || !got.Periods[0].Exhausted || got.Periods[1].Exhausted {
		t.Fatalf("monthly exhausted check = %+v", got)
	}

	key.Quotas.Vibe.Error = "额度暂不可用（HTTP 429）"
	got = evaluateQuotaCheckChannel(key, "vibe")
	if got.Available || got.Usable || got.OverLimit || got.Error != key.Quotas.Vibe.Error || len(got.Periods) != 0 {
		t.Fatalf("refresh error check = %+v", got)
	}

	studio := apiKey{ID: "two", Channel: "studio", Source: "chat", Quotas: &keyQuotas{
		Vibe:   keyQuota{Available: true, Limit: 10, Remaining: 10},
		Studio: keyQuota{Available: true, Limit: 20, UsedPercent: 100, Remaining: 0, Currency: "EUR"},
	}}
	got = evaluateQuotaCheckChannel(studio, "studio")
	if got.Channel != "studio" || !got.OverLimit || got.Usable || !got.Periods[0].Exhausted {
		t.Fatalf("studio exhausted check = %+v", got)
	}

	unknown := apiKey{ID: "three", Quotas: &keyQuotas{Vibe: keyQuota{Available: true, Limit: 10, Remaining: 10}}}
	got = evaluateQuotaCheck(unknown)
	if got.Available || got.Usable || got.Error == "" || len(got.Periods) != 0 {
		t.Fatalf("unknown channel check = %+v", got)
	}
}

func TestQuotaCheckEndpoint(t *testing.T) {
	isolatedState(t)
	state.Keys = []apiKey{{ID: "one", Label: "One", Secret: "secret", Enabled: true, Source: "chat", Channel: "studio"}}
	var calls atomic.Int32
	var exhausted atomic.Bool
	hostCall = func(method string, payload any) (json.RawMessage, error) {
		if method != "host.http.do" {
			return nil, &statusError{Status: 500, Message: "unexpected host method"}
		}
		calls.Add(1)
		request := payload.(upstreamRequest)
		body := `{"plan_type":"chat","plan_name":"PRO"}`
		switch {
		case strings.HasSuffix(request.URL, "/billing/budget"):
			if exhausted.Load() {
				body = `{"vibe_budget":{"initial_budget":200,"usage_percentage":100,"currency":"EUR","reset_at":"2027-01-01T00:00:00Z"},"api_budget":{"initial_budget":20,"usage_percentage":100,"currency":"EUR","reset_at":"2027-01-01T00:00:00Z","windows":[{"name":"week","counts_for":"user","usage_percentage":100,"resets_at":"2026-12-28T00:00:00Z"}]}}`
			} else {
				body = `{"vibe_budget":{"initial_budget":200,"usage_percentage":25,"currency":"EUR","reset_at":"2027-01-01T00:00:00Z"},"api_budget":{"initial_budget":20,"usage_percentage":50,"currency":"EUR","reset_at":"2027-01-01T00:00:00Z","windows":[{"name":"week","counts_for":"user","usage_percentage":50,"resets_at":"2026-12-28T00:00:00Z"}]}}`
			}
		case strings.HasSuffix(request.URL, "/billing/subscription"):
			body = `{"plan_name":"PRO","payg_enabled":true,"vibe_payg_enabled":true}`
		}
		return json.Marshal(upstreamResponse{StatusCode: http.StatusOK, Body: []byte(body)})
	}

	check := func() (quotaCheckResult, safeKey, int) {
		response := managementCall(t, "POST", "/keys/quota/check", `{"id":"one"}`)
		var payload struct {
			Check quotaCheckResult `json:"check"`
			Key   safeKey          `json:"key"`
		}
		if err := json.Unmarshal(response.Body, &payload); err != nil {
			t.Fatalf("quota check response %s: %v", response.Body, err)
		}
		return payload.Check, payload.Key, response.StatusCode
	}

	result, key, status := check()
	if status != http.StatusOK || !result.Usable || result.OverLimit || len(result.Periods) != 2 || result.Periods[1].HasLimit || calls.Load() != 3 {
		t.Fatalf("usable endpoint result=%+v key=%+v status=%d calls=%d", result, key, status, calls.Load())
	}
	if result.Channel != "studio" || key.Quotas == nil || len(key.Quotas.Studio.Windows) != 1 || key.Quotas.Studio.Windows[0].HasLimit || key.Quotas.Studio.PayAsYouGo != true {
		t.Fatalf("refreshed key quota = %+v check=%+v", key.Quotas, result)
	}

	exhausted.Store(true)
	result, key, status = check()
	if status != http.StatusOK || result.Usable || !result.OverLimit || !result.PayAsYouGo || calls.Load() != 6 {
		t.Fatalf("exhausted endpoint result=%+v status=%d calls=%d", result, status, calls.Load())
	}
	if len(result.Periods) != 2 || !result.Periods[0].Exhausted || !result.Periods[1].Exhausted {
		t.Fatalf("exhausted periods = %+v", result.Periods)
	}
	if state.Keys[0].Enabled || !state.Keys[0].AutoDisabled || key.Enabled || !key.AutoDisabled {
		t.Fatalf("credential with both pools exhausted was not disabled automatically: state=%+v key=%+v", state.Keys[0], key)
	}

	exhausted.Store(false)
	result, key, status = check()
	if status != http.StatusOK || !result.Usable || result.OverLimit || !key.Enabled || key.AutoDisabled {
		t.Fatalf("recovered endpoint result=%+v key=%+v status=%d", result, key, status)
	}
	if !state.Keys[0].Enabled || state.Keys[0].AutoDisabled {
		t.Fatalf("credential was not re-enabled after quota recovery: %+v", state.Keys[0])
	}

	response := managementCall(t, "POST", "/keys/quota/check", `{}`)
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("missing id status=%d body=%s", response.StatusCode, response.Body)
	}
}
