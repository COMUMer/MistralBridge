package bridge

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// CPA owns selection, credential weights, retry policy and error cooldowns.
// Managed files reference the existing plugin key store without duplicating keys.
var nativeAuthEnabled atomic.Bool
var nativeAuthRoot atomic.Value // resolved CPA auth directory, independent of plugin data override
var nativeSyncMu sync.Mutex
var nativeEditMu sync.Mutex
var nativeMetadata sync.Map // bridge key ID -> immutable CPA metadata snapshot

type nativeAuthData struct {
	Provider    string
	ID          string
	FileName    string
	Label       string
	Prefix      string
	ProxyURL    string
	Disabled    bool
	StorageJSON []byte
	Metadata    map[string]any
	Attributes  map[string]string
}

type nativeAuthRequest struct {
	Provider     string
	FileName     string
	RawJSON      []byte
	AuthID       string
	AuthProvider string
	StorageJSON  []byte
	Metadata     map[string]any
	Attributes   map[string]string
	Host         struct{ AuthDir string }
}

func nativeAuthFile(keyID string) string {
	sum := sha256.Sum256([]byte(keyID))
	return pluginID + "-" + hex.EncodeToString(sum[:16]) + ".json"
}

func authDocument(raw []byte, metadata map[string]any) (map[string]any, error) {
	doc := make(map[string]any)
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &doc); err != nil || doc == nil {
			return nil, errors.New("invalid Mistral auth JSON")
		}
	}
	for name, value := range metadata {
		doc[name] = value
	}
	return doc, nil
}

func authString(doc map[string]any, name string) string { value, _ := doc[name].(string); return value }
func authBool(doc map[string]any, name string) bool     { value, _ := doc[name].(bool); return value }

func parseNativeAuth(raw []byte) ([]byte, error) {
	var req nativeAuthRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	if req.Provider != pluginID {
		return okEnvelope(map[string]bool{"Handled": false})
	}
	configureDataDirectory(req.Host.AuthDir)
	configureNativeAuthRoot(req.Host.AuthDir)
	doc, err := authDocument(req.RawJSON, nil)
	if err != nil {
		return nil, err
	}
	if authString(doc, "type") != pluginID {
		return okEnvelope(map[string]bool{"Handled": false})
	}
	disabled := authBool(doc, "disabled")
	label := authString(doc, "label")
	if id := authString(doc, "bridge_key_id"); id != "" {
		key, exists := getNativeKey(id)
		if !exists {
			disabled = true
		}
		if label == "" {
			label = key.Label
		}
		nativeMetadata.Store(id, doc)
	} else if strings.TrimSpace(authString(doc, "api_key")) == "" {
		return nil, errors.New("Mistral auth requires bridge_key_id or api_key")
	}
	// CPA exposes attributes.api_key as AccountInfo().account, which panels
	// prefer over Label. Declare the credential kind without a fake key/account.
	attributes := map[string]string{"auth_kind": "apikey"}
	// Do not set base_url/compat_name: those select CPA's native compat executor.
	for _, name := range []string{"priority", "weight"} {
		if value, exists := doc[name]; exists {
			attributes[name] = fmt.Sprint(value)
			if number, ok := value.(float64); ok {
				attributes[name] = strconv.FormatFloat(number, 'f', -1, 64)
			}
		}
	}
	if excluded, ok := doc["excluded_models"].([]any); ok {
		var names []string
		for _, value := range excluded {
			if name, ok := value.(string); ok {
				names = append(names, name)
			}
		}
		attributes["excluded_models"] = strings.Join(names, ",")
	}
	data := nativeAuthData{Provider: pluginID, FileName: req.FileName, Label: label, Prefix: authString(doc, "prefix"), ProxyURL: authString(doc, "proxy_url"), Disabled: disabled, StorageJSON: req.RawJSON, Metadata: doc, Attributes: attributes}
	return okEnvelope(map[string]any{"Handled": true, "Auth": data})
}

func getNativeKey(id string) (apiKey, bool) {
	loadState()
	stateMu.RLock()
	defer stateMu.RUnlock()
	for _, key := range state.Keys {
		if key.ID == id {
			return key, true
		}
	}
	return apiKey{}, false
}

func selectedNativeKey(req rpcExecutorRequest) (apiKey, error) {
	if req.AuthID == "" || req.AuthProvider != pluginID {
		return apiKey{}, &statusError{503, "CPA did not select a Mistral credential; synchronize native credentials first"}
	}
	doc, err := authDocument(req.StorageJSON, req.AuthMetadata)
	if err != nil {
		return apiKey{}, &statusError{401, err.Error()}
	}
	if authBool(doc, "disabled") {
		return apiKey{}, &statusError{401, "Selected Mistral credential is disabled"}
	}
	if id := authString(doc, "bridge_key_id"); id != "" {
		key, exists := getNativeKey(id)
		if !exists {
			return apiKey{}, &statusError{401, "Selected Mistral credential is no longer available"}
		}
		proxyURL := authString(doc, "proxy_url")
		key.NativeProxyURL = &proxyURL
		return key, nil
	}
	key := apiKey{ID: req.AuthID, Secret: strings.TrimSpace(authString(doc, "api_key")), Label: authString(doc, "label"), BaseURL: authString(doc, "mistral_base_url"), Enabled: true, Channel: authString(doc, "channel"), Source: authString(doc, "source")}
	if key.Secret == "" {
		return apiKey{}, &statusError{401, "Selected Mistral credential has no API key"}
	}
	proxyURL := authString(doc, "proxy_url")
	key.NativeProxyURL = &proxyURL
	return key, nil
}

func nativeModels(raw []byte) ([]byte, error) {
	var req nativeAuthRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	configureDataDirectory(req.Host.AuthDir)
	configureNativeAuthRoot(req.Host.AuthDir)
	models := make([]map[string]any, 0)
	if req.AuthProvider != pluginID {
		return okEnvelope(map[string]any{"Provider": pluginID, "Models": models})
	}
	key, err := selectedNativeKey(rpcExecutorRequest{AuthID: req.AuthID, AuthProvider: req.AuthProvider, StorageJSON: req.StorageJSON, AuthMetadata: req.Metadata})
	if err == nil {
		loadState()
		stateMu.RLock()
		for _, model := range state.Models {
			if model.Enabled && (model.KeyID == "" || model.KeyID == key.ID) {
				models = append(models, modelInfo(model))
			}
		}
		stateMu.RUnlock()
	}
	return okEnvelope(map[string]any{"Provider": pluginID, "Models": models})
}

func refreshNativeAuth(raw []byte) ([]byte, error) {
	var req nativeAuthRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	if req.Attributes == nil {
		req.Attributes = make(map[string]string)
	}
	req.Attributes["auth_kind"] = "apikey"
	// Explicitly clear the legacy marker; CPA merges omitted attributes from
	// the existing runtime credential when applying a refresh.
	if req.Attributes["api_key"] == "plugin-managed" {
		req.Attributes["api_key"] = ""
	}
	return okEnvelope(map[string]any{"Auth": nativeAuthData{Provider: pluginID, ID: req.AuthID, StorageJSON: req.StorageJSON, Metadata: req.Metadata, Attributes: req.Attributes}})
}

// Called only outside state locks: host.auth.save may re-enter auth.parse and
// model.for_auth synchronously. Preserve all host-owned metadata on every save.
func syncNativeAuths(before *pluginState, force bool) error {
	return syncNativeAuthsFiltered(before, force, nil, true)
}

// Most console mutations affect one key or some credentials. Read and write
// only those reference files instead of every CPA credential; model
// availability changes still touch all files so CPA notices the new revision.
func syncNativeAuthsAfterMutation(before *pluginState) error {
	if !nativeAuthEnabled.Load() {
		return nil
	}
	if before == nil {
		return syncNativeAuths(nil, false)
	}
	current := currentState()
	previous := make(map[string]apiKey, len(before.Keys))
	for _, key := range before.Keys {
		previous[key.ID] = key
	}
	only := make(map[string]bool)
	removed := false
	currentIDs := make(map[string]bool, len(current.Keys))
	for _, key := range current.Keys {
		currentIDs[key.ID] = true
		old, exists := previous[key.ID]
		if !exists {
			only[key.ID] = true
			continue
		}
		if nativeKeySettingsChanged(old, key) || nativeKeyProxyChanged(*before, current, old, key) {
			only[key.ID] = true
		}
	}
	for id := range previous {
		if !currentIDs[id] {
			removed = true
			break
		}
	}
	if nativeModelRevision(before.Models) != nativeModelRevision(current.Models) {
		return syncNativeAuthsFiltered(before, false, nil, removed)
	}
	if len(only) > 0 {
		return syncNativeAuthsFiltered(before, false, only, removed)
	}
	if removed {
		return syncNativeAuthsFiltered(before, false, map[string]bool{}, true)
	}
	return nil
}

func nativeKeySettingsChanged(old, current apiKey) bool {
	return old.Label != current.Label || old.Priority != current.Priority || old.Enabled != current.Enabled || old.ProxyMode != current.ProxyMode || old.ProxyID != current.ProxyID
}

func nativeKeyProxyChanged(before, current pluginState, old, next apiKey) bool {
	oldProxy, oldErr := configuredKeyProxy(before, old)
	newProxy, newErr := configuredKeyProxy(current, next)
	return (oldErr == nil) != (newErr == nil) || oldProxy != newProxy
}

func configureNativeAuthRoot(authDir string) {
	authDir = strings.TrimSpace(authDir)
	if authDir == "" {
		return
	}
	nativeAuthRoot.Store(authDir)
	nativeAuthEnabled.Store(true)
}

// nativeReferenceFiles returns this plugin's deterministic reference files.
// They live in the local CPA auth directory, so a directory scan is enough to
// read them without one host RPC per credential. host.auth.list remains a
// fallback when the auth directory is not known yet or does not exist.
func nativeReferenceFiles() (map[string]string, error) {
	files := make(map[string]string)
	if root, _ := nativeAuthRoot.Load().(string); root != "" {
		entries, err := os.ReadDir(root)
		if err == nil {
			for _, entry := range entries {
				name := entry.Name()
				if !entry.IsDir() && strings.HasPrefix(name, pluginID+"-") && strings.HasSuffix(name, ".json") {
					files[name] = ""
				}
			}
			return files, nil
		}
		if !os.IsNotExist(err) {
			return nil, err
		}
		// The configured directory may not be created yet, or a stale root may
		// point at the wrong path. Fall back to CPA's view before treating every
		// persisted reference as missing.
	}
	raw, err := hostCall("host.auth.list", map[string]any{})
	if err != nil {
		return nil, fmt.Errorf("list CPA credentials: %w", err)
	}
	var listing struct {
		Files []struct {
			Name      string `json:"name"`
			AuthIndex string `json:"auth_index"`
		} `json:"files"`
	}
	if err := json.Unmarshal(raw, &listing); err != nil {
		return nil, err
	}
	for _, file := range listing.Files {
		if strings.HasPrefix(file.Name, pluginID+"-") && strings.HasSuffix(file.Name, ".json") {
			files[file.Name] = file.AuthIndex
		}
	}
	return files, nil
}

func syncNativeAuthsFiltered(before *pluginState, force bool, only map[string]bool, removeStale bool) error {
	if !nativeAuthEnabled.Load() {
		return nil
	}
	nativeSyncMu.Lock()
	defer nativeSyncMu.Unlock()
	snapshot := currentState()
	files, err := nativeReferenceFiles()
	if err != nil {
		return err
	}
	previous := make(map[string]apiKey)
	if before != nil {
		for _, key := range before.Keys {
			previous[key.ID] = key
		}
	}
	revision := nativeModelRevision(snapshot.Models)
	currentNames := make(map[string]bool, len(snapshot.Keys))
	for _, key := range snapshot.Keys {
		currentNames[nativeAuthFile(key.ID)] = true
		if only != nil && !only[key.ID] {
			continue
		}
		if err := syncNativeAuthKey(snapshot, previous, files, key, force, revision); err != nil {
			return err
		}
	}
	if !removeStale {
		return nil
	}
	// Only remove files bearing our ownership marker and deterministic name.
	for name, index := range files {
		if currentNames[name] || !strings.HasPrefix(name, pluginID+"-") {
			continue
		}
		doc, err := readNativeFile(name, index)
		if err != nil {
			return err
		}
		id := authString(doc, "bridge_key_id")
		if !authBool(doc, "bridge_managed") || name != nativeAuthFile(id) {
			continue
		}
		doc["disabled"] = true
		encoded, _ := json.Marshal(doc)
		saved, err := hostCall("host.auth.save", map[string]any{"name": name, "json": json.RawMessage(encoded)})
		if err != nil {
			return err
		}
		var result struct {
			Path string `json:"path"`
		}
		if err := json.Unmarshal(saved, &result); err != nil {
			return err
		}
		// The host has already disabled it; its file watcher handles removal.
		if result.Path != "" && filepath.Base(result.Path) == name {
			if err := os.Remove(result.Path); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
		nativeMetadata.Delete(id)
	}
	return nil
}

func syncNativeAuthKey(snapshot pluginState, previous map[string]apiKey, files map[string]string, key apiKey, force bool, revision string) error {
	name := nativeAuthFile(key.ID)
	index, existing := files[name]
	doc := map[string]any{"type": pluginID, "bridge_managed": true, "bridge_key_id": key.ID, "label": key.Label, "priority": key.Priority, "disabled": !key.Enabled}
	original := []byte(nil)
	if existing {
		loaded, err := readNativeFile(name, index)
		if err != nil {
			return err
		}
		if authString(loaded, "bridge_key_id") != key.ID || !authBool(loaded, "bridge_managed") {
			return fmt.Errorf("CPA credential filename collision: %s", name)
		}
		doc = loaded
		original, _ = json.Marshal(loaded)
		if old, ok := previous[key.ID]; ok {
			if old.Label != key.Label {
				doc["label"] = key.Label
			}
			if old.Priority != key.Priority {
				doc["priority"] = key.Priority
			}
			if old.Enabled != key.Enabled {
				doc["disabled"] = !key.Enabled
			}
		}
	}
	old, hadOld := previous[key.ID]
	if _, err := syncNativeKeyProxy(doc, key, snapshot, old, hadOld, existing); err != nil {
		return err
	}
	// A revision change makes CPA refresh model eligibility, including bindings.
	doc["bridge_models_revision"] = revision
	encoded, _ := json.Marshal(doc)
	if existing && !force && bytes.Equal(original, encoded) {
		nativeMetadata.Store(key.ID, doc)
		return nil
	}
	if _, err := hostCall("host.auth.save", map[string]any{"name": name, "json": json.RawMessage(encoded)}); err != nil {
		return fmt.Errorf("save CPA credential %s: %w", name, err)
	}
	nativeMetadata.Store(key.ID, doc)
	return nil
}

func readNativeAuth(index string) (map[string]any, error) {
	raw, err := hostCall("host.auth.get", map[string]string{"auth_index": index})
	if err != nil {
		return nil, err
	}
	var result struct {
		JSON json.RawMessage `json:"json"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, err
	}
	return authDocument(result.JSON, nil)
}

func readNativeFile(name, index string) (map[string]any, error) {
	if index != "" {
		return readNativeAuth(index)
	}
	// Static model registration can run before CPA loads its persisted auths.
	// Preserve the physical document even when it has no runtime index yet.
	root, _ := nativeAuthRoot.Load().(string)
	if root == "" || filepath.Base(name) != name {
		return nil, errors.New("CPA auth directory unavailable")
	}
	raw, err := os.ReadFile(filepath.Join(root, name))
	if err != nil {
		return nil, err
	}
	return authDocument(raw, nil)
}

func nativeEnabled(key apiKey) bool {
	if value, ok := nativeMetadata.Load(key.ID); ok {
		if disabled, exists := value.(map[string]any)["disabled"].(bool); exists {
			return !disabled
		}
	}
	return key.Enabled
}

// Explicit console edits also work when CPA's value differs from the legacy
// plugin snapshot. Unrelated edits do not rewrite CPA's scheduling policy.
func nativeEditBaseline(before *pluginState, body []byte, toggle bool) {
	var input struct {
		ID        string   `json:"id"`
		IDs       []string `json:"ids"`
		Enabled   *bool    `json:"enabled"`
		Priority  *int     `json:"priority"`
		ProxyMode *string  `json:"proxy_mode"`
	}
	if json.Unmarshal(body, &input) != nil {
		return
	}
	selected := make(map[string]bool, len(input.IDs)+1)
	if input.ID != "" {
		selected[input.ID] = true
	}
	for _, id := range input.IDs {
		if id != "" {
			selected[id] = true
		}
	}
	for i := range before.Keys {
		if !selected[before.Keys[i].ID] {
			continue
		}
		if input.ProxyMode != nil {
			before.Keys[i].ProxyMode = "explicit-edit"
		}
		if input.Enabled != nil {
			before.Keys[i].Enabled = !*input.Enabled
		} else if toggle {
			before.Keys[i].Enabled = nativeEnabled(before.Keys[i])
		}
		if input.Priority != nil {
			before.Keys[i].Priority = *input.Priority + 1
		}
	}
}

func nativePriority(key apiKey) int {
	if value, ok := nativeMetadata.Load(key.ID); ok {
		if priority, err := strconv.Atoi(fmt.Sprint(value.(map[string]any)["priority"])); err == nil {
			return priority
		}
	}
	return key.Priority
}

func nativeManagementError(err error) ([]byte, error) {
	return managementJSONStatus(http.StatusServiceUnavailable, map[string]string{"error": "CPA 凭证同步失败，请重试保存或同步；已保存的插件配置保留：" + err.Error()})
}
