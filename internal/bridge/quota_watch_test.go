package bridge

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func watchQuota(limit, used, remaining, usedPercent float64, resetAt string) keyQuota {
	return keyQuota{
		Kind:        "chat",
		Available:   true,
		HasLimit:    boolRef(true),
		Limit:       limit,
		Used:        used,
		Remaining:   remaining,
		UsedPercent: usedPercent,
		ResetAt:     resetAt,
	}
}

func TestQuotaPollLevels(t *testing.T) {
	now := time.Now().UTC()
	future := now.Add(24 * time.Hour).Format(time.RFC3339)
	past := now.Add(-time.Hour).Format(time.RFC3339)
	healthy := &keyQuotas{
		Vibe:   watchQuota(100, 20, 80, 20, future),
		Studio: watchQuota(20, 10, 10, 50, future),
	}
	if got := quotaPollLevel(healthy, now); got != quotaPollHealthy {
		t.Fatalf("healthy level=%d", got)
	}
	low := &keyQuotas{Vibe: watchQuota(100, 91, 9, 91, future), Studio: healthy.Studio}
	if got := quotaPollLevel(low, now); got != quotaPollLow {
		t.Fatalf("low level=%d", got)
	}
	lowRemaining := &keyQuotas{Vibe: watchQuota(100, 96, 4, 96, future), Studio: healthy.Studio}
	if got := quotaPollLevel(lowRemaining, now); got != quotaPollLow && got != quotaPollCritical {
		t.Fatalf("remaining threshold level=%d", got)
	}
	critical := &keyQuotas{Vibe: watchQuota(100, 99, 1, 99, future), Studio: healthy.Studio}
	if got := quotaPollLevel(critical, now); got != quotaPollCritical {
		t.Fatalf("critical level=%d", got)
	}
	reset := &keyQuotas{Vibe: watchQuota(100, 100, 0, 100, past), Studio: healthy.Studio}
	if got := quotaPollLevel(reset, now); got != quotaPollHealthy {
		t.Fatalf("reset period level=%d", got)
	}
	window := watchQuota(100, 20, 80, 20, future)
	window.Windows = []keyQuotaWindow{{Name: "week", HasLimit: true, Limit: 50, Used: 48, Remaining: 2, UsedPercent: 96, ResetAt: future}}
	if got := quotaPollLevel(&keyQuotas{Vibe: window, Studio: healthy.Studio}, now); got != quotaPollLow {
		t.Fatalf("window low level=%d", got)
	}
	if quotaPollInterval(quotaPollHealthy, false) != quotaPollHealthyInterval ||
		quotaPollInterval(quotaPollHealthy, true) != quotaPollHealthyIdleInterval ||
		quotaPollInterval(quotaPollLow, false) != quotaPollLowInterval ||
		quotaPollInterval(quotaPollLow, true) != quotaPollLowIdleInterval ||
		quotaPollInterval(quotaPollCritical, false) != quotaPollCriticalInterval ||
		quotaPollInterval(quotaPollCritical, true) != quotaPollCriticalIdleInterval {
		t.Fatal("unexpected poll intervals")
	}
}

func watchKey(id string, usedPercent, remaining float64, updatedAt time.Time, resetAt string) apiKey {
	return apiKey{
		ID: id, Enabled: true,
		Quotas: &keyQuotas{
			Vibe:      watchQuota(100, usedPercent, remaining, usedPercent, resetAt),
			Studio:    watchQuota(20, 0, 20, 0, resetAt),
			UpdatedAt: updatedAt,
		},
	}
}

func monitorDue(m *quotaMonitor, key apiKey, now time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.dueLocked(key, now)
}

func TestQuotaMonitorAdaptiveDue(t *testing.T) {
	now := time.Now().UTC()
	future := now.Add(24 * time.Hour).Format(time.RFC3339)
	m := newQuotaMonitor()
	m.noteUsage("healthy", now.Add(-5*time.Minute))
	if monitorDue(m, watchKey("healthy", 20, 80, now.Add(-29*time.Minute), future), now) {
		t.Fatal("healthy active key checked too early")
	}
	if !monitorDue(m, watchKey("healthy", 20, 80, now.Add(-31*time.Minute), future), now) {
		t.Fatal("healthy active key not due after 30 minutes")
	}
	m.noteUsage("idle", now.Add(-2*time.Hour))
	if monitorDue(m, watchKey("idle", 20, 80, now.Add(-31*time.Minute), future), now) {
		t.Fatal("idle healthy key checked at active interval")
	}
	if !monitorDue(m, watchKey("idle", 20, 80, now.Add(-61*time.Minute), future), now) {
		t.Fatal("idle healthy key not due after 60 minutes")
	}
	m.noteUsage("low", now)
	if !monitorDue(m, watchKey("low", 92, 8, now.Add(-6*time.Minute), future), now) {
		t.Fatal("low active key not due after 5 minutes")
	}
	if monitorDue(m, watchKey("low", 92, 8, now.Add(-4*time.Minute), future), now) {
		t.Fatal("low active key checked too early")
	}
	m.noteUsage("low-idle", now.Add(-2*time.Hour))
	if monitorDue(m, watchKey("low-idle", 92, 8, now.Add(-6*time.Minute), future), now) {
		t.Fatal("idle low key checked at active interval")
	}
	if !monitorDue(m, watchKey("low-idle", 92, 8, now.Add(-16*time.Minute), future), now) {
		t.Fatal("idle low key not due after 15 minutes")
	}
	m.noteUsage("critical", now)
	if !monitorDue(m, watchKey("critical", 99, 1, now.Add(-3*time.Minute), future), now) {
		t.Fatal("critical active key not due after 2 minutes")
	}
	if monitorDue(m, watchKey("critical", 99, 1, now.Add(-1*time.Minute), future), now) {
		t.Fatal("critical active key checked too early")
	}
	m.noteUsage("critical-idle", now.Add(-2*time.Hour))
	if monitorDue(m, watchKey("critical-idle", 99, 1, now.Add(-3*time.Minute), future), now) {
		t.Fatal("idle critical key checked at active interval")
	}
	if !monitorDue(m, watchKey("critical-idle", 99, 1, now.Add(-6*time.Minute), future), now) {
		t.Fatal("idle critical key not due after 5 minutes")
	}
}

func TestQuotaMonitorBackoffAndResetTrigger(t *testing.T) {
	now := time.Now().UTC()
	future := now.Add(24 * time.Hour).Format(time.RFC3339)
	m := newQuotaMonitor()
	key := watchKey("failed", 20, 80, now, future)
	m.noteUsage("failed", now)
	for i, backoff := range quotaPollErrorBackoff {
		m.failures["failed"] = i + 1
		m.lastAttempt["failed"] = now.Add(time.Second)
		if monitorDue(m, key, now.Add(backoff-time.Second)) {
			t.Fatalf("failure %d checked before backoff %s", i+1, backoff)
		}
		if !monitorDue(m, key, now.Add(backoff)) {
			t.Fatalf("failure %d not checked at backoff %s", i+1, backoff)
		}
	}
	refreshed := watchKey("failed", 20, 80, now.Add(2*time.Minute), future)
	if monitorDue(m, refreshed, now.Add(2*time.Minute)) {
		t.Fatal("externally refreshed key stayed in error backoff")
	}
	failedStart := watchKey("failed-start", 20, 80, now, future)
	failedStart.Quotas.Vibe.Error = "quota unavailable"
	failedStart.Quotas.Studio.Error = "quota unavailable"
	m.noteUsage("failed-start", now)
	if monitorDue(m, failedStart, now.Add(4*time.Minute)) {
		t.Fatal("failed cached quota checked before initial backoff")
	}
	if !monitorDue(m, failedStart, now.Add(5*time.Minute)) {
		t.Fatal("failed cached quota not checked at initial backoff")
	}
	resetAt := now.Add(-4 * time.Minute).Format(time.RFC3339)
	resetKey := watchKey("reset", 100, 0, now.Add(-3*time.Minute), resetAt)
	m.noteUsage("reset", now)
	if !monitorDue(m, resetKey, now) {
		t.Fatal("post-reset check was not triggered")
	}
	freshResetKey := watchKey("reset", 100, 0, now.Add(-30*time.Second), resetAt)
	if monitorDue(m, freshResetKey, now) {
		t.Fatal("post-reset check triggered with a snapshot newer than reset delay")
	}
}

func TestQuotaMonitorCheckLaunchesDueCredential(t *testing.T) {
	isolatedState(t)
	now := time.Now().UTC()
	future := now.Add(24 * time.Hour).Format(time.RFC3339)
	state.Keys = []apiKey{watchKey("auto", 20, 80, now.Add(-31*time.Minute), future)}
	var budgetCalls atomic.Int32
	mockQuotaRestoreHost(&budgetCalls, false)
	m := newQuotaMonitor()
	m.noteUsage("auto", now.Add(-5*time.Minute))
	m.check(currentState(), now)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		m.mu.Lock()
		idle := len(m.inFlight) == 0
		m.mu.Unlock()
		if idle {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if budgetCalls.Load() != 1 {
		t.Fatalf("monitor did not launch due quota check: calls=%d", budgetCalls.Load())
	}
	select {
	case <-m.wake:
	default:
		t.Fatal("completed monitor query did not wake the queue for refill")
	}
}

func TestQuotaWatchForceCheckIsAsyncAndThrottled(t *testing.T) {
	isolatedState(t)
	original := quotaWatch
	quotaWatch = newQuotaMonitor()
	t.Cleanup(func() { quotaWatch = original })
	state.Keys = []apiKey{{ID: "key", Enabled: true, Secret: "secret", Channel: "auto", Source: "chat"}}
	state.Models = []modelMapping{{ClientModel: "alias", UpstreamModel: "upstream", Enabled: true}}
	var budgetCalls atomic.Int32
	hostCall = func(method string, payload any) (json.RawMessage, error) {
		if method != "host.http.do" {
			return nil, &statusError{Status: 500, Message: "unexpected host method"}
		}
		request := payload.(upstreamRequest)
		body := `{}`
		if strings.HasSuffix(request.URL, "/billing/budget") {
			budgetCalls.Add(1)
			body = `{"vibe_budget":{"initial_budget":100,"usage_percentage":25,"reset_at":"2027-01-01T00:00:00Z"},"api_budget":{"initial_budget":20,"usage_percentage":25,"reset_at":"2027-01-01T00:00:00Z"}}`
		} else if strings.HasSuffix(request.URL, "/billing/subscription") {
			body = `{"plan_name":"PRO"}`
		}
		return json.Marshal(upstreamResponse{StatusCode: http.StatusOK, Body: []byte(body)})
	}
	m := quotaWatch
	m.requestVerification("key", time.Now())
	m.requestVerification("key", time.Now())
	if budgetCalls.Load() != 0 {
		t.Fatalf("trigger performed synchronous budget request: calls=%d", budgetCalls.Load())
	}
	m.check(currentState(), time.Now())
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		m.mu.Lock()
		idle := len(m.inFlight) == 0
		m.mu.Unlock()
		if idle {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if budgetCalls.Load() != 1 {
		t.Fatalf("async error verification budget calls=%d, want 1", budgetCalls.Load())
	}
}

func TestShouldVerifyQuotaAfterUpstreamError(t *testing.T) {
	cases := []struct {
		status int
		body   string
		want   bool
	}{
		{http.StatusTooManyRequests, `{}`, true},
		{http.StatusPaymentRequired, `{}`, true},
		{http.StatusBadRequest, `{"message":"monthly limit reached"}`, true},
		{http.StatusForbidden, `{"message":"insufficient quota"}`, true},
		{http.StatusInternalServerError, `{"message":"internal error"}`, false},
		{http.StatusBadRequest, `{"message":"invalid model"}`, false},
		{http.StatusOK, `{"message":"quota"}`, false},
	}
	for _, tc := range cases {
		if got := shouldVerifyQuotaAfterUpstreamError(tc.status, []byte(tc.body)); got != tc.want {
			t.Fatalf("status=%d body=%s got=%v want=%v", tc.status, tc.body, got, tc.want)
		}
	}
}

func TestUpstreamQuotaErrorTriggersCredentialVerification(t *testing.T) {
	isolatedState(t)
	original := quotaWatch
	quotaWatch = newQuotaMonitor()
	t.Cleanup(func() { quotaWatch = original })
	future := time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)
	state.Keys = []apiKey{{
		ID: "key", Secret: "secret", Channel: "auto", Source: "chat", Enabled: true,
		Quotas: &keyQuotas{
			Vibe:      watchQuota(100, 0, 100, 0, future),
			Studio:    watchQuota(20, 0, 20, 0, future),
			UpdatedAt: time.Now().UTC(),
		},
	}}
	state.Models = []modelMapping{{ClientModel: "alias", UpstreamModel: "upstream", Enabled: true}}
	var budgetCalls atomic.Int32
	hostCall = func(method string, payload any) (json.RawMessage, error) {
		if method != "host.http.do" {
			return nil, &statusError{Status: 500, Message: "unexpected host method"}
		}
		request := payload.(upstreamRequest)
		if strings.HasSuffix(request.URL, "/chat/completions") {
			return json.Marshal(upstreamResponse{StatusCode: http.StatusTooManyRequests, Body: []byte(`{"message":"quota exhausted"}`)})
		}
		body := `{}`
		if strings.HasSuffix(request.URL, "/billing/budget") {
			budgetCalls.Add(1)
			body = `{"vibe_budget":{"initial_budget":100,"usage_percentage":100,"reset_at":"2027-01-01T00:00:00Z"},"api_budget":{"initial_budget":20,"usage_percentage":100,"reset_at":"2027-01-01T00:00:00Z"}}`
		} else if strings.HasSuffix(request.URL, "/billing/subscription") {
			body = `{"plan_name":"PRO"}`
		}
		return json.Marshal(upstreamResponse{StatusCode: http.StatusOK, Body: []byte(body)})
	}
	request := rpcExecutorRequest{Model: "alias", Payload: []byte(`{"messages":[]}`)}
	if _, _, err := performCompletion(context.Background(), testNativeRequest(request), newRequestTrace(request)); err == nil {
		t.Fatal("expected upstream 429 error")
	}
	quotaWatch.mu.Lock()
	pending := quotaWatch.pending["key"]
	quotaWatch.mu.Unlock()
	if !pending {
		t.Fatal("upstream 429 did not queue quota verification")
	}
	quotaWatch.check(currentState(), time.Now())
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		key := currentState().Keys[0]
		quotaWatch.mu.Lock()
		idle := len(quotaWatch.inFlight) == 0
		quotaWatch.mu.Unlock()
		if !key.Enabled && key.AutoDisabled && idle {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	key := currentState().Keys[0]
	if budgetCalls.Load() != 1 {
		t.Fatalf("quota verification budget calls=%d, want 1", budgetCalls.Load())
	}
	if key.Enabled || !key.AutoDisabled {
		t.Fatalf("quota confirmation did not disable exhausted credential: %+v", key)
	}
}

func TestNonQuotaUpstreamErrorDoesNotVerify(t *testing.T) {
	isolatedState(t)
	original := quotaWatch
	quotaWatch = newQuotaMonitor()
	t.Cleanup(func() { quotaWatch = original })
	future := time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)
	state.Keys = []apiKey{{
		ID: "key", Secret: "secret", Channel: "auto", Source: "chat", Enabled: true,
		Quotas: &keyQuotas{
			Vibe:      watchQuota(100, 0, 100, 0, future),
			Studio:    watchQuota(20, 0, 20, 0, future),
			UpdatedAt: time.Now().UTC(),
		},
	}}
	state.Models = []modelMapping{{ClientModel: "alias", UpstreamModel: "upstream", Enabled: true}}
	var budgetCalls atomic.Int32
	hostCall = func(method string, payload any) (json.RawMessage, error) {
		if method != "host.http.do" {
			return nil, &statusError{Status: 500, Message: "unexpected host method"}
		}
		request := payload.(upstreamRequest)
		if strings.HasSuffix(request.URL, "/chat/completions") {
			return json.Marshal(upstreamResponse{StatusCode: http.StatusInternalServerError, Body: []byte(`{"message":"internal error"}`)})
		}
		if strings.HasSuffix(request.URL, "/billing/budget") {
			budgetCalls.Add(1)
		}
		return json.Marshal(upstreamResponse{StatusCode: http.StatusOK, Body: []byte(`{}`)})
	}
	request := rpcExecutorRequest{Model: "alias", Payload: []byte(`{"messages":[]}`)}
	if _, _, err := performCompletion(context.Background(), testNativeRequest(request), newRequestTrace(request)); err == nil {
		t.Fatal("expected upstream 500 error")
	}
	time.Sleep(150 * time.Millisecond)
	if budgetCalls.Load() != 0 {
		t.Fatalf("non-quota error triggered quota verification: calls=%d", budgetCalls.Load())
	}
	quotaWatch.mu.Lock()
	pending := quotaWatch.pending["key"]
	quotaWatch.mu.Unlock()
	if pending {
		t.Fatal("non-quota error queued quota verification")
	}
	if key := currentState().Keys[0]; !key.Enabled || key.AutoDisabled {
		t.Fatalf("non-quota error changed credential state: %+v", key)
	}
}
