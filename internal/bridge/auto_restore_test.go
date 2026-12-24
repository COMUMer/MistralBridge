package bridge

import (
	"testing"
	"time"
)

func TestRestoreAutoDisabledKeys(t *testing.T) {
	isolatedState(t)
	future := time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)
	past := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	state.Keys = []apiKey{
		{
			ID: "auto-reset", Enabled: false, AutoDisabled: true,
			Quotas: &keyQuotas{
				Vibe:   keyQuota{Available: true, HasLimit: boolRef(true), Limit: 100, UsedPercent: 100, Remaining: 0, ResetAt: past},
				Studio: keyQuota{Available: true, HasLimit: boolRef(true), Limit: 20, UsedPercent: 100, Remaining: 0, ResetAt: future},
			},
		},
		{
			ID: "manual", Enabled: false, AutoDisabled: false,
			Quotas: &keyQuotas{
				Vibe:   keyQuota{Available: true, HasLimit: boolRef(true), Limit: 100, UsedPercent: 0, Remaining: 100, ResetAt: future},
				Studio: keyQuota{Available: true, HasLimit: boolRef(true), Limit: 20, UsedPercent: 100, Remaining: 0, ResetAt: future},
			},
		},
		{
			ID: "still-exhausted", Enabled: false, AutoDisabled: true,
			Quotas: &keyQuotas{
				Vibe:   keyQuota{Available: true, HasLimit: boolRef(true), Limit: 100, UsedPercent: 100, Remaining: 0, ResetAt: future},
				Studio: keyQuota{Available: true, HasLimit: boolRef(true), Limit: 20, UsedPercent: 100, Remaining: 0, ResetAt: future},
			},
		},
	}
	if err := restoreAutoDisabledKeys(time.Now()); err != nil {
		t.Fatal(err)
	}
	keys := currentState().Keys
	if !keys[0].Enabled || keys[0].AutoDisabled {
		t.Fatalf("reset period did not restore auto-disabled key: %+v", keys[0])
	}
	if keys[1].Enabled || keys[1].AutoDisabled {
		t.Fatalf("manually disabled key was auto-enabled: %+v", keys[1])
	}
	if keys[2].Enabled || !keys[2].AutoDisabled {
		t.Fatalf("exhausted future quota was restored early: %+v", keys[2])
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
