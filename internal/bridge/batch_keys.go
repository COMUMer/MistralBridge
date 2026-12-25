package bridge

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

const (
	batchKeyLabelAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	batchKeyLabelLength   = 6
	maxBatchKeyAdd        = 500
)

// addKeysBatch accepts one API Key per line, generates a random display name
// for every new credential, and skips blank, repeated, or already-existing
// keys (same secret and base URL).
func addKeysBatch(body []byte) ([]byte, error) {
	var input struct {
		Keys string `json:"keys"`
	}
	if json.Unmarshal(body, &input) != nil {
		return managementJSONStatus(400, map[string]string{"error": "凭证参数无效"})
	}
	secrets := parseBatchKeySecrets(input.Keys)
	if len(secrets) == 0 {
		return managementJSONStatus(400, map[string]string{"error": "请输入至少一个 API Key"})
	}
	if len(secrets) > maxBatchKeyAdd {
		return managementJSONStatus(400, map[string]string{"error": fmt.Sprintf("一次最多添加 %d 个凭证", maxBatchKeyAdd)})
	}
	added := make([]apiKey, 0, len(secrets))
	skipped := 0
	err := mutateState(func(s *pluginState) error {
		existing := make(map[string]bool, len(s.Keys))
		for _, key := range s.Keys {
			base := strings.TrimRight(strings.TrimSpace(key.BaseURL), "/")
			if base == "" {
				base = defaultBaseURL
			}
			existing[key.Secret+"\x00"+base] = true
		}
		seen := make(map[string]bool, len(secrets))
		now := time.Now().UTC()
		for _, secret := range secrets {
			identity := secret + "\x00" + defaultBaseURL
			if seen[secret] || existing[identity] {
				seen[secret] = true
				skipped++
				continue
			}
			seen[secret] = true
			existing[identity] = true
			key := apiKey{
				ID:        randomID(),
				Label:     nextBatchKeyLabel(s),
				Secret:    secret,
				BaseURL:   defaultBaseURL,
				Enabled:   true,
				Priority:  0,
				Channel:   "auto",
				CreatedAt: now,
			}
			s.Keys = append(s.Keys, key)
			added = append(added, key)
		}
		return nil
	})
	if err != nil {
		return mutationError(err)
	}
	settings := currentState()
	keys := make([]safeKey, 0, len(added))
	for _, key := range added {
		keys = append(keys, publicKeyFromState(settings, key))
	}
	return managementJSON(map[string]any{
		"added":   len(added),
		"skipped": skipped,
		"keys":    keys,
	})
}

func parseBatchKeySecrets(raw string) []string {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	raw = strings.ReplaceAll(raw, "\r", "\n")
	lines := strings.Split(raw, "\n")
	secrets := make([]string, 0, len(lines))
	for _, line := range lines {
		secret := strings.TrimSpace(strings.TrimPrefix(line, "\ufeff"))
		if secret != "" {
			secrets = append(secrets, secret)
		}
	}
	return secrets
}

func batchKeyLabel() string {
	var raw [batchKeyLabelLength]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "Key-" + randomID()[:batchKeyLabelLength]
	}
	var b strings.Builder
	b.Grow(len("Key-") + batchKeyLabelLength)
	b.WriteString("Key-")
	for _, value := range raw {
		b.WriteByte(batchKeyLabelAlphabet[int(value)%len(batchKeyLabelAlphabet)])
	}
	return b.String()
}

func nextBatchKeyLabel(s *pluginState) string {
	for attempt := 0; attempt < 8; attempt++ {
		label := batchKeyLabel()
		exists := false
		for i := range s.Keys {
			if s.Keys[i].Label == label {
				exists = true
				break
			}
		}
		if !exists {
			return label
		}
	}
	return "Key-" + randomID()
}
