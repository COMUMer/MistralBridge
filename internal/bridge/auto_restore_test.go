package bridge

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func quotaRestoreState(t *testing.T) {
	t.Helper()
	isolatedState(t)
	now := time.Now().UTC()
	past := now.Add(-time.Hour).Format(time.RFC3339)
	future := now.Add(24 * time.Hour).Format(time.RFC3339)
	state.Keys = []apiKey{{
		ID: "auto", Enabled: false, AutoDisabled: true,
		Quotas: &keyQuotas{
			Vibe:   keyQuota{Available: true, HasLimit: boolRef(true), Limit: 100, UsedPercent: 100, Remaining: 0, ResetAt: past},
			Studio: keyQuota{Available: true, HasLimit: boolRef(true), Limit: 20, UsedPercent: 100, Remaining: 0, ResetAt: future},
		},
	}}
}

func mockQuotaRestoreHost(budgetCalls *atomic.Int32, fail bool) {
	hostCall = func(method string, payload any) (json.RawMessage, error) {
		if method != "host.http.do" {
			return nil, errors.New("unexpected host method")
		}
		request, _ := payload.(upstreamRequest)
		if strings.HasSuffix(request.URL, "/billing/budget") {
			budgetCalls.Add(1)
		}
		if fail {
			return nil, errors.New("network failure")
		}
		body := `{}`
		switch {
		case strings.HasSuffix(request.URL, "/billing/budget"):
			body = `{"vibe_budget":{"initial_budget":200,"usage_percentage":25,"currency":"EUR","reset_at":"2027-01-01T00:00:00Z"},"api_budget":{"initial_budget":20,"usage_percentage":50,"currency":"EUR","reset_at":"2027-01-01T00:00:00Z"}}`
		case strings.HasSuffix(request.URL, "/billing/subscription"):
			body = `{"plan_name":"PRO"}`
		}
		return json.Marshal(upstreamResponse{StatusCode: http.StatusOK, Body: []byte(body)})
	}
}

func TestAutoRestoreDueResetChecksQuotaBeforeEnabling(t *testing.T) {
	quotaRestoreState(t)
	var budgetCalls atomic.Int32
	mockQuotaRestoreHost(&budgetCalls, false)
	checkDueAutoDisabledKeys(time.Now(), map[string]time.Time{})
	if budgetCalls.Load() != 1 {
		t.Fatalf("budget calls=%d, want 1", budgetCalls.Load())
	}
	key := currentState().Keys[0]
	if !key.Enabled || key.AutoDisabled {
		t.Fatalf("confirmed quota did not re-enable key: %+v", key)
	}
}

func TestAutoRestoreCheckFailureKeepsCredentialDisabled(t *testing.T) {
	quotaRestoreState(t)
	var budgetCalls atomic.Int32
	mockQuotaRestoreHost(&budgetCalls, true)
	now := time.Now()
	attempts := make(map[string]time.Time)
	checkDueAutoDisabledKeys(now, attempts)
	if budgetCalls.Load() != 1 {
		t.Fatalf("budget calls=%d, want 1", budgetCalls.Load())
	}
	key := currentState().Keys[0]
	if key.Enabled || !key.AutoDisabled {
		t.Fatalf("failed quota check re-enabled key: %+v", key)
	}
	checkDueAutoDisabledKeys(now.Add(time.Minute), attempts)
	if budgetCalls.Load() != 1 {
		t.Fatalf("retry was not throttled: calls=%d", budgetCalls.Load())
	}
	checkDueAutoDisabledKeys(now.Add(autoRestoreCheckInterval+time.Second), attempts)
	if budgetCalls.Load() != 2 {
		t.Fatalf("throttled retry did not run: calls=%d", budgetCalls.Load())
	}
	key = currentState().Keys[0]
	if key.Enabled || !key.AutoDisabled {
		t.Fatalf("failed retry re-enabled key: %+v", key)
	}
}

func TestAutoRestoreWaitsAfterResetDelay(t *testing.T) {
	isolatedState(t)
	now := time.Now().UTC()
	reset := now.Add(-time.Minute).Format(time.RFC3339)
	state.Keys = []apiKey{{
		ID: "auto", Enabled: false, AutoDisabled: true,
		Quotas: &keyQuotas{
			Vibe:   keyQuota{Available: true, HasLimit: boolRef(true), Limit: 100, UsedPercent: 100, Remaining: 0, ResetAt: reset},
			Studio: keyQuota{Available: true, HasLimit: boolRef(true), Limit: 20, UsedPercent: 100, Remaining: 0, ResetAt: time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)},
		},
	}}
	var budgetCalls atomic.Int32
	mockQuotaRestoreHost(&budgetCalls, false)
	checkDueAutoDisabledKeys(now, map[string]time.Time{})
	if budgetCalls.Load() != 0 {
		t.Fatalf("quota checked before reset delay elapsed: calls=%d", budgetCalls.Load())
	}
	checkDueAutoDisabledKeys(now.Add(autoRestoreResetDelay), map[string]time.Time{})
	if budgetCalls.Load() != 1 {
		t.Fatalf("quota was not checked after reset delay: calls=%d", budgetCalls.Load())
	}
	key := currentState().Keys[0]
	if !key.Enabled || key.AutoDisabled {
		t.Fatalf("confirmed quota after reset delay did not re-enable key: %+v", key)
	}
}

func TestAutoRestoreFutureResetDoesNotCheck(t *testing.T) {
	isolatedState(t)
	state.Keys = []apiKey{{
		ID: "auto", Enabled: false, AutoDisabled: true,
		Quotas: &keyQuotas{
			Vibe:   keyQuota{Available: true, HasLimit: boolRef(true), Limit: 100, UsedPercent: 100, Remaining: 0, ResetAt: time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)},
			Studio: keyQuota{Available: true, HasLimit: boolRef(true), Limit: 20, UsedPercent: 100, Remaining: 0, ResetAt: time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)},
		},
	}}
	var budgetCalls atomic.Int32
	mockQuotaRestoreHost(&budgetCalls, false)
	checkDueAutoDisabledKeys(time.Now(), make(map[string]time.Time))
	if budgetCalls.Load() != 0 {
		t.Fatalf("future reset triggered quota check: calls=%d", budgetCalls.Load())
	}
	key := currentState().Keys[0]
	if key.Enabled || !key.AutoDisabled {
		t.Fatalf("future reset changed key state: %+v", key)
	}
}

func TestManualToggleClearsAutoDisabled(t *testing.T) {
	isolatedState(t)
	state.Keys = []apiKey{{ID: "key", Enabled: false, AutoDisabled: true}}
	response := managementCall(t, "PATCH", "/keys/toggle", `{"id":"key","enabled":true}`)
	if response.StatusCode != 200 {
		t.Fatalf("toggle status=%d body=%s", response.StatusCode, response.Body)
	}
	key := currentState().Keys[0]
	if !key.Enabled || key.AutoDisabled {
		t.Fatalf("manual enable did not clear auto-disabled marker: %+v", key)
	}
}
