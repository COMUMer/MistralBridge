package bridge

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestAutoVibeFallbackSelection(t *testing.T) {
	future := time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)
	past := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	key := apiKey{ID: "one", Channel: "auto", Source: "chat", Quotas: &keyQuotas{
		Vibe:   keyQuota{Available: true, HasLimit: boolRef(true), Limit: 100, UsedPercent: 20, Remaining: 80, ResetAt: future},
		Studio: keyQuota{Available: true, HasLimit: boolRef(true), Limit: 20, UsedPercent: 0, Remaining: 20, ResetAt: future},
	}}
	if got := activeChannel(key); got != "vibe" {
		t.Fatalf("usable Vibe active channel = %q", got)
	}

	key.Quotas.Vibe.Windows = []keyQuotaWindow{{Name: "week", HasLimit: true, Limit: 50, UsedPercent: 100, Remaining: 0, ResetAt: future}}
	if got := activeChannel(key); got != "studio" {
		t.Fatalf("exhausted weekly Vibe active channel = %q", got)
	}
	if got := publicKeyFromState(currentState(), key).ActiveChannel; got != "studio" {
		t.Fatalf("published fallback active channel = %q", got)
	}

	key.Quotas.Vibe.Windows[0].ResetAt = past
	if got := activeChannel(key); got != "vibe" {
		t.Fatalf("reset weekly window active channel = %q", got)
	}

	key.Quotas.Vibe.Windows = nil
	key.Quotas.Vibe.UsedPercent, key.Quotas.Vibe.Remaining = 100, 0
	if got := activeChannel(key); got != "studio" {
		t.Fatalf("exhausted monthly Vibe active channel = %q", got)
	}

	key.Quotas.Vibe.Available = false
	if got := activeChannel(key); got != "studio" {
		t.Fatalf("unavailable Vibe active channel = %q", got)
	}

	key.Channel = "vibe"
	if got := activeChannel(key); got != "studio" {
		t.Fatalf("explicit Vibe fallback channel = %q", got)
	}
	key.Channel = "studio"
	if got := activeChannel(key); got != "studio" {
		t.Fatalf("preferred Studio with Vibe unavailable = %q", got)
	}
	key.Quotas.Vibe.Available, key.Quotas.Vibe.UsedPercent, key.Quotas.Vibe.Remaining = true, 20, 80
	key.Quotas.Studio.UsedPercent, key.Quotas.Studio.Remaining = 100, 0
	if got := activeChannel(key); got != "vibe" {
		t.Fatalf("exhausted Studio fallback channel = %q", got)
	}
	key.Channel, key.Source = "auto", "api"
	if got := activeChannel(key); got != "vibe" {
		t.Fatalf("Studio-created key fallback channel = %q", got)
	}
	key.Channel, key.Source = "auto", "chat"
	key.Quotas = nil
	if got := activeChannel(key); got != "vibe" {
		t.Fatalf("unknown Vibe quota active channel = %q", got)
	}
}

func TestAutoVibeFallbackChangesCompletionChannel(t *testing.T) {
	isolatedState(t)
	future := time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)
	state.Keys = []apiKey{{ID: "key", Secret: "secret", Channel: "auto", Source: "chat", Enabled: true, Quotas: &keyQuotas{
		Vibe: keyQuota{
			Kind: "chat", Available: true, HasLimit: boolRef(true), Limit: 100, Used: 20, Remaining: 80, UsedPercent: 20, ResetAt: future,
			Windows: []keyQuotaWindow{{Name: "week", HasLimit: true, Limit: 50, Used: 50, Remaining: 0, UsedPercent: 100, ResetAt: future}},
		},
		Studio:    keyQuota{Kind: "api", Available: true, HasLimit: boolRef(true), Limit: 20, Used: 0, Remaining: 20, UsedPercent: 0, ResetAt: future},
		UpdatedAt: time.Now().UTC(),
	}}}
	state.Models = []modelMapping{{ClientModel: "alias", UpstreamModel: "upstream", Enabled: true}}
	var metadata map[string]any
	hostCall = func(method string, payload any) (json.RawMessage, error) {
		request := payload.(upstreamRequest)
		if method != "host.http.do" || !strings.HasSuffix(request.URL, "/chat/completions") {
			return nil, fmt.Errorf("unexpected upstream request %s %s", method, request.URL)
		}
		var body struct {
			Metadata map[string]any `json:"metadata"`
		}
		if err := json.Unmarshal(request.Body, &body); err != nil {
			return nil, err
		}
		metadata = body.Metadata
		return json.Marshal(upstreamResponse{StatusCode: 200, Body: []byte(`{"choices":[{"message":{"content":"ok"}}]}`)})
	}

	request := rpcExecutorRequest{Model: "alias", Payload: []byte(`{"messages":[],"metadata":{"user_id":"preserved"}}`)}
	if _, _, err := performCompletion(context.Background(), testNativeRequest(request), newRequestTrace(request)); err != nil {
		t.Fatal(err)
	}
	if _, exists := metadata["call_source"]; exists || metadata["user_id"] != "preserved" {
		t.Fatalf("exhausted Vibe did not fall back to Studio: %+v", metadata)
	}

	state.Keys[0].Quotas.Vibe.Windows[0].UsedPercent = 40
	state.Keys[0].Quotas.Vibe.Windows[0].Remaining = 30
	if _, _, err := performCompletion(context.Background(), testNativeRequest(request), newRequestTrace(request)); err != nil {
		t.Fatal(err)
	}
	if metadata["call_source"] != "vibe_code" {
		t.Fatalf("recovered Vibe did not switch back: %+v", metadata)
	}

	state.Keys[0].Channel = "vibe"
	state.Keys[0].Quotas.Vibe.Windows[0].UsedPercent = 100
	state.Keys[0].Quotas.Vibe.Windows[0].Remaining = 0
	if _, _, err := performCompletion(context.Background(), testNativeRequest(request), newRequestTrace(request)); err != nil {
		t.Fatal(err)
	}
	if _, exists := metadata["call_source"]; exists {
		t.Fatalf("explicit Vibe did not fall back to Studio: %+v", metadata)
	}

	state.Keys[0].Channel = "studio"
	state.Keys[0].Quotas.Vibe.Windows[0].UsedPercent = 40
	state.Keys[0].Quotas.Vibe.Windows[0].Remaining = 30
	if _, _, err := performCompletion(context.Background(), testNativeRequest(request), newRequestTrace(request)); err != nil {
		t.Fatal(err)
	}
	if _, exists := metadata["call_source"]; exists {
		t.Fatalf("explicit Studio did not remain fixed: %+v", metadata)
	}

	state.Keys[0].Quotas.Studio.UsedPercent = 100
	state.Keys[0].Quotas.Studio.Remaining = 0
	if _, _, err := performCompletion(context.Background(), testNativeRequest(request), newRequestTrace(request)); err != nil {
		t.Fatal(err)
	}
	if metadata["call_source"] != "vibe_code" {
		t.Fatalf("exhausted Studio did not fall back to Vibe: %+v", metadata)
	}

	state.Keys[0].Quotas.Vibe.UsedPercent = 100
	state.Keys[0].Quotas.Vibe.Remaining = 0
	state.Keys[0].Quotas.Vibe.Windows[0].UsedPercent = 100
	state.Keys[0].Quotas.Vibe.Windows[0].Remaining = 0
	if _, _, err := performCompletion(context.Background(), testNativeRequest(request), newRequestTrace(request)); err == nil {
		t.Fatal("both exhausted pools still sent an upstream request")
	}
}

func TestAutoFallbackRefreshesStaleQuotaBeforeRequest(t *testing.T) {
	isolatedState(t)
	future := time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)
	state.Keys = []apiKey{{ID: "key", Secret: "secret", Channel: "vibe", Source: "chat", Enabled: true, Quotas: &keyQuotas{
		Vibe:      keyQuota{Kind: "chat", Available: true, HasLimit: boolRef(true), Limit: 100, Used: 0, Remaining: 100, UsedPercent: 0, ResetAt: future, UpdatedAt: time.Now().Add(-time.Hour).UTC()},
		Studio:    keyQuota{Kind: "api", Available: true, HasLimit: boolRef(true), Limit: 20, Used: 0, Remaining: 20, UsedPercent: 0, ResetAt: future},
		UpdatedAt: time.Now().Add(-time.Hour).UTC(),
	}}}
	state.Models = []modelMapping{{ClientModel: "alias", UpstreamModel: "upstream", Enabled: true}}
	var metadata map[string]any
	hostCall = func(method string, payload any) (json.RawMessage, error) {
		if method != "host.http.do" {
			return nil, fmt.Errorf("unexpected host method %s", method)
		}
		request := payload.(upstreamRequest)
		body := ""
		switch {
		case strings.HasSuffix(request.URL, "/chat/completions"):
			var completion struct {
				Metadata map[string]any `json:"metadata"`
			}
			if err := json.Unmarshal(request.Body, &completion); err != nil {
				return nil, err
			}
			metadata = completion.Metadata
			return json.Marshal(upstreamResponse{StatusCode: 200, Body: []byte(`{"choices":[{"message":{"content":"ok"}}]}`)})
		case strings.HasSuffix(request.URL, "/billing/budget"):
			body = `{"vibe_budget":{"initial_budget":100,"usage_percentage":100,"currency":"EUR","reset_at":"` + future + `","windows":[{"name":"week","usage_percentage":100,"resets_at":"` + future + `"}]},"api_budget":{"initial_budget":20,"usage_percentage":10}}`
		case strings.HasSuffix(request.URL, "/billing/subscription"):
			body = `{"plan_name":"PRO","vibe_payg_enabled":false}`
		case strings.HasSuffix(request.URL, "/whoami"):
			body = `{"plan_type":"chat","plan_name":"PRO"}`
		default:
			return nil, fmt.Errorf("unexpected upstream URL %s", request.URL)
		}
		return json.Marshal(upstreamResponse{StatusCode: 200, Body: []byte(body)})
	}

	request := rpcExecutorRequest{Model: "alias", Payload: []byte(`{"messages":[],"metadata":{"user_id":"preserved"}}`)}
	if _, _, err := performCompletion(context.Background(), testNativeRequest(request), newRequestTrace(request)); err != nil {
		t.Fatal(err)
	}
	if _, exists := metadata["call_source"]; exists {
		t.Fatalf("stale quota refresh did not switch to Studio: %+v", metadata)
	}
	if time.Since(state.Keys[0].Quotas.UpdatedAt) >= time.Minute {
		t.Fatalf("stale quota was not refreshed: %v", state.Keys[0].Quotas.UpdatedAt)
	}
}
