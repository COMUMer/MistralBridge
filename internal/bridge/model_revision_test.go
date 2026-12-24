package bridge

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testImagePruning(enabled bool, limit int) *imagePruningConfig {
	return &imagePruningConfig{Enabled: enabled, Limit: limit, Strategy: "batch", BatchSize: 1}
}

func cloneTestMappings(models []modelMapping) []modelMapping {
	cloned := make([]modelMapping, len(models))
	for i, model := range models {
		cloned[i] = model
		if model.ImagePruning != nil {
			config := *model.ImagePruning
			cloned[i].ImagePruning = &config
		}
	}
	return cloned
}

func TestModelRevisionsIgnoreUnpublishedFields(t *testing.T) {
	base := []modelMapping{
		{ID: "m1", ClientModel: "alpha", UpstreamModel: "upstream-a", ThinkingMap: "high=medium", ImagePruning: testImagePruning(false, 20), KeyID: "key-a", Enabled: true},
		{ID: "m2", ClientModel: "beta", UpstreamModel: "upstream-b", KeyID: "key-b", Enabled: true},
		{ID: "m3", ClientModel: "gamma", UpstreamModel: "upstream-c", ThinkingMap: "low=minimal", KeyID: "key-c", Enabled: false},
	}
	updated := cloneTestMappings(base)
	updated[0].ID = "renamed-id"
	updated[0].UpstreamModel = "upstream-a2"
	updated[0].ThinkingMap = "low=minimal"
	updated[0].ImagePruning = testImagePruning(true, 5)
	updated[1].ID = "another-id"
	updated[1].UpstreamModel = "upstream-b2"
	updated[1].ThinkingMap = "high=high"
	updated[2].UpstreamModel = "upstream-c2"
	updated[2].ThinkingMap = "high=medium"
	updated[2].ImagePruning = testImagePruning(true, 3)

	if got, want := modelRevision(updated), modelRevision(base); got != want {
		t.Fatalf("upstream-only edits changed modelRevision: %s != %s", got, want)
	}
	if got, want := nativeModelRevision(updated), nativeModelRevision(base); got != want {
		t.Fatalf("upstream-only edits changed nativeModelRevision: %s != %s", got, want)
	}
}

func TestNativeModelRevisionTracksKeyBinding(t *testing.T) {
	base := []modelMapping{
		{ID: "m1", ClientModel: "alpha", UpstreamModel: "upstream", KeyID: "key-a", Enabled: true},
		{ID: "m2", ClientModel: "beta", UpstreamModel: "upstream", KeyID: "", Enabled: true},
	}
	rebound := cloneTestMappings(base)
	rebound[0].KeyID = "key-b"
	if modelRevision(rebound) != modelRevision(base) {
		t.Fatal("key binding changed the CPA-visible catalog revision")
	}
	if nativeModelRevision(rebound) == nativeModelRevision(base) {
		t.Fatal("key binding did not change nativeModelRevision")
	}
	bound := cloneTestMappings(base)
	bound[1].KeyID = "key-a"
	if modelRevision(bound) != modelRevision(base) {
		t.Fatal("binding an unbound model changed the CPA-visible catalog revision")
	}
	if nativeModelRevision(bound) == nativeModelRevision(base) {
		t.Fatal("binding an unbound model did not change nativeModelRevision")
	}
	cleared := cloneTestMappings(rebound)
	cleared[0].KeyID = ""
	if nativeModelRevision(cleared) == nativeModelRevision(rebound) {
		t.Fatal("clearing a key binding did not change nativeModelRevision")
	}
}

func TestModelRevisionsTrackClientModelAndEnabled(t *testing.T) {
	base := []modelMapping{
		{ID: "m1", ClientModel: "alpha", UpstreamModel: "upstream", Enabled: true},
		{ID: "m2", ClientModel: "beta", UpstreamModel: "upstream", Enabled: true},
		{ID: "m3", ClientModel: "gamma", UpstreamModel: "upstream", Enabled: false},
	}
	renamed := cloneTestMappings(base)
	renamed[0].ClientModel = "alpha-renamed"
	if modelRevision(renamed) == modelRevision(base) || nativeModelRevision(renamed) == nativeModelRevision(base) {
		t.Fatal("client model rename did not change both revisions")
	}
	disabled := cloneTestMappings(base)
	disabled[1].Enabled = false
	if modelRevision(disabled) == modelRevision(base) || nativeModelRevision(disabled) == nativeModelRevision(base) {
		t.Fatal("disabling an enabled model did not change both revisions")
	}
	enabled := cloneTestMappings(base)
	enabled[2].Enabled = true
	if modelRevision(enabled) == modelRevision(base) || nativeModelRevision(enabled) == nativeModelRevision(base) {
		t.Fatal("enabling a disabled model did not change both revisions")
	}
}

func TestDisabledMappingEditsDoNotAffectRevisions(t *testing.T) {
	base := []modelMapping{
		{ID: "m1", ClientModel: "alpha", UpstreamModel: "upstream", KeyID: "key-a", Enabled: true},
		{ID: "m2", ClientModel: "beta", UpstreamModel: "upstream", KeyID: "key-b", Enabled: false},
	}
	edited := cloneTestMappings(base)
	edited[1].ID = "renamed-id"
	edited[1].ClientModel = "beta-renamed"
	edited[1].UpstreamModel = "upstream-2"
	edited[1].ThinkingMap = "high=medium"
	edited[1].ImagePruning = testImagePruning(true, 6)
	edited[1].KeyID = "key-c"
	if got, want := modelRevision(edited), modelRevision(base); got != want {
		t.Fatalf("editing a disabled mapping changed modelRevision: %s != %s", got, want)
	}
	if got, want := nativeModelRevision(edited), nativeModelRevision(base); got != want {
		t.Fatalf("editing a disabled mapping changed nativeModelRevision: %s != %s", got, want)
	}
	enabled := cloneTestMappings(edited)
	enabled[1].Enabled = true
	if modelRevision(enabled) == modelRevision(base) {
		t.Fatal("enabling the edited mapping did not change modelRevision")
	}
	if nativeModelRevision(enabled) == nativeModelRevision(base) {
		t.Fatal("enabling the edited mapping did not change nativeModelRevision")
	}
	// Disabling and re-enabling the same mapping round-trips to the original view.
	roundTrip := cloneTestMappings(base)
	roundTrip[0].Enabled = false
	roundTrip[0].Enabled = true
	if modelRevision(roundTrip) != modelRevision(base) || nativeModelRevision(roundTrip) != nativeModelRevision(base) {
		t.Fatal("toggle round-trip changed revisions")
	}
}

func TestModelRevisionsRespectStateOrder(t *testing.T) {
	forward := []modelMapping{
		{ClientModel: "alpha", KeyID: "key-a", Enabled: true},
		{ClientModel: "beta", KeyID: "key-b", Enabled: true},
	}
	reversed := []modelMapping{forward[1], forward[0]}
	if modelRevision(forward) == modelRevision(reversed) {
		t.Fatal("reordering mappings did not change modelRevision")
	}
	if nativeModelRevision(forward) == nativeModelRevision(reversed) {
		t.Fatal("reordering mappings did not change nativeModelRevision")
	}
}

func TestStaticModelsSkipsUnchangedNativeReferences(t *testing.T) {
	isolatedState(t)
	t.Cleanup(func() {
		nativeAuthEnabled.Store(false)
		nativeAuthRoot.Store("")
	})
	authDir := t.TempDir()
	state.Keys = []apiKey{{ID: "key-one", Label: "Primary", Secret: "must-not-export", Priority: 3, Enabled: true}}
	state.Models = []modelMapping{{ID: "m1", ClientModel: "alias", UpstreamModel: "upstream", ThinkingMap: "high=medium", KeyID: "key-one", Enabled: true}}

	var saves []string
	hostCall = func(method string, payload any) (json.RawMessage, error) {
		encoded, _ := json.Marshal(payload)
		var input struct {
			Name      string          `json:"name"`
			JSON      json.RawMessage `json:"json"`
			AuthIndex string          `json:"auth_index"`
		}
		_ = json.Unmarshal(encoded, &input)
		switch method {
		case "host.auth.list":
			// Fallback for callers that have not resolved the auth directory yet.
			rows := make([]map[string]string, 0)
			entries, err := os.ReadDir(authDir)
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range entries {
				rows = append(rows, map[string]string{"name": entry.Name(), "auth_index": entry.Name()})
			}
			return json.Marshal(map[string]any{"files": rows})
		case "host.auth.get":
			raw, err := os.ReadFile(filepath.Join(authDir, input.AuthIndex))
			if err != nil {
				return nil, err
			}
			return json.Marshal(map[string]json.RawMessage{"json": raw})
		case "host.auth.save":
			saves = append(saves, input.Name)
			path := filepath.Join(authDir, input.Name)
			if err := os.WriteFile(path, input.JSON, 0600); err != nil {
				t.Fatal(err)
			}
			return json.Marshal(map[string]string{"path": path})
		default:
			t.Fatalf("unexpected host callback %s", method)
			return nil, nil
		}
	}
	request := func() []byte {
		raw, _ := json.Marshal(map[string]any{"Host": map[string]string{"AuthDir": authDir}})
		return raw
	}

	// First registration may bootstrap the reference file.
	if _, err := staticModels(request()); err != nil {
		t.Fatal(err)
	}
	name := nativeAuthFile("key-one")
	path := filepath.Join(authDir, name)
	created, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("staticModels did not create the initial reference file: %v", err)
	}
	if len(saves) != 1 || saves[0] != name {
		t.Fatalf("initial staticModels saves = %v", saves)
	}
	if strings.Contains(string(created), "must-not-export") {
		t.Fatal("reference file exported the private API key")
	}

	// A registration with an unchanged model view must not rewrite the file.
	saves = nil
	if _, err := staticModels(request()); err != nil {
		t.Fatal(err)
	}
	if len(saves) != 0 {
		t.Fatalf("staticModels rewrote an unchanged reference file: %v", saves)
	}
	unchanged, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(unchanged, created) {
		t.Fatal("unchanged reference file was modified")
	}

	// Per-auth model availability changed: CPA needs the new revision.
	saves = nil
	state.Models[0].KeyID = ""
	if _, err := staticModels(request()); err != nil {
		t.Fatal(err)
	}
	if len(saves) != 1 || saves[0] != name {
		t.Fatalf("key binding change was not published: saves=%v", saves)
	}

	// Upstream-only edits remain invisible to CPA and must not rewrite files.
	saves = nil
	state.Models[0].UpstreamModel = "upstream-two"
	if _, err := staticModels(request()); err != nil {
		t.Fatal(err)
	}
	if len(saves) != 0 {
		t.Fatalf("upstream-only edit rewrote reference files: %v", saves)
	}
}
