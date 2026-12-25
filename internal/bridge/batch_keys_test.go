package bridge

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestAddKeysBatchGeneratesNamesAndSkipsDuplicates(t *testing.T) {
	isolatedState(t)
	state.Keys = []apiKey{{
		ID: "existing", Label: "Existing", Secret: "existing-secret", BaseURL: defaultBaseURL, Enabled: true,
	}}
	body, err := json.Marshal(map[string]string{
		"keys": "  new-one  \n\nnew-two\r\nexisting-secret\nnew-one\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	response := managementCall(t, "POST", "/keys/batch", string(body))
	if response.StatusCode != 200 {
		t.Fatalf("batch add status=%d body=%s", response.StatusCode, response.Body)
	}
	var payload struct {
		Added   int       `json:"added"`
		Skipped int       `json:"skipped"`
		Keys    []safeKey `json:"keys"`
	}
	if err := json.Unmarshal(response.Body, &payload); err != nil {
		t.Fatalf("decode response: %v body=%s", err, response.Body)
	}
	if payload.Added != 2 || payload.Skipped != 2 || len(payload.Keys) != 2 {
		t.Fatalf("payload=%+v", payload)
	}
	keys := currentState().Keys
	if len(keys) != 3 {
		t.Fatalf("state keys=%d, want 3", len(keys))
	}
	labels := make(map[string]bool, len(keys))
	for _, key := range keys {
		if key.Label == "" || labels[key.Label] {
			t.Fatalf("missing or duplicate random label: %q", key.Label)
		}
		labels[key.Label] = true
	}
	added := keys[1:]
	for i, key := range added {
		if key.Secret != []string{"new-one", "new-two"}[i] {
			t.Fatalf("added[%d].Secret=%q", i, key.Secret)
		}
		if !strings.HasPrefix(key.Label, "Key-") || len(key.Label) <= len("Key-") {
			t.Fatalf("random label=%q", key.Label)
		}
		if !key.Enabled || key.AutoDisabled || key.BaseURL != defaultBaseURL || key.Channel != "auto" {
			t.Fatalf("new key defaults=%+v", key)
		}
		if payload.Keys[i].Label != key.Label || payload.Keys[i].Masked == "" {
			t.Fatalf("response key[%d]=%+v", i, payload.Keys[i])
		}
	}
}

func TestAddKeysBatchValidation(t *testing.T) {
	isolatedState(t)
	empty := managementCall(t, "POST", "/keys/batch", `{"keys":" \n\r\n "}`)
	if empty.StatusCode != 400 || len(currentState().Keys) != 0 {
		t.Fatalf("empty batch status=%d body=%s", empty.StatusCode, empty.Body)
	}
	var lines strings.Builder
	for i := 0; i <= maxBatchKeyAdd; i++ {
		fmt.Fprintf(&lines, "key-%d\n", i)
	}
	body, _ := json.Marshal(map[string]string{"keys": lines.String()})
	tooMany := managementCall(t, "POST", "/keys/batch", string(body))
	if tooMany.StatusCode != 400 || len(currentState().Keys) != 0 {
		t.Fatalf("oversized batch status=%d body=%s", tooMany.StatusCode, tooMany.Body)
	}
}
