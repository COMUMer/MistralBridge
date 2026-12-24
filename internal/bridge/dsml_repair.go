package bridge

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

const (
	maxDSMLRepairModels = 64
	maxDSMLModelLength  = 200
)

// dsmlRepairConfig only affects streaming responses. It is stored in the plugin
// state instead of CPA's ConfigFields so the existing management page remains
// the single configuration surface.
type dsmlRepairConfig struct {
	Enabled bool     `json:"enabled"`
	Models  []string `json:"models"`
}

func cloneDSMLRepair(config *dsmlRepairConfig) *dsmlRepairConfig {
	if config == nil {
		return nil
	}
	return &dsmlRepairConfig{
		Enabled: config.Enabled,
		Models:  append([]string{}, config.Models...),
	}
}

func publicDSMLRepair(config *dsmlRepairConfig) *dsmlRepairConfig {
	if config == nil {
		return &dsmlRepairConfig{Enabled: false, Models: []string{}}
	}
	return cloneDSMLRepair(config)
}

func isDeepSeekModelName(model string) bool {
	model = strings.ToLower(strings.TrimSpace(model))
	return strings.HasPrefix(model, "deepseek")
}

func dsmlRepairEnabled(config *dsmlRepairConfig, upstreamModel string) bool {
	if config == nil || !config.Enabled || !isDeepSeekModelName(upstreamModel) {
		return false
	}
	upstreamModel = strings.TrimSpace(upstreamModel)
	for _, model := range config.Models {
		if strings.EqualFold(strings.TrimSpace(model), upstreamModel) {
			return true
		}
	}
	return false
}

func normalizeDSMLRepairConfig(config dsmlRepairConfig) (dsmlRepairConfig, error) {
	out := dsmlRepairConfig{Enabled: config.Enabled, Models: []string{}}
	seen := map[string]bool{}
	for _, raw := range config.Models {
		model := strings.TrimSpace(raw)
		if model == "" {
			continue
		}
		if len(model) > maxDSMLModelLength {
			return dsmlRepairConfig{}, fmt.Errorf("DSML 修复模型名称过长（最多 %d 字节）", maxDSMLModelLength)
		}
		if !isDeepSeekModelName(model) {
			return dsmlRepairConfig{}, fmt.Errorf("DSML 修复仅支持 DeepSeek 模型：%s", model)
		}
		key := strings.ToLower(model)
		if seen[key] {
			continue
		}
		seen[key] = true
		if len(out.Models) >= maxDSMLRepairModels {
			return dsmlRepairConfig{}, fmt.Errorf("最多配置 %d 个 DSML 修复模型", maxDSMLRepairModels)
		}
		out.Models = append(out.Models, model)
	}
	if out.Enabled && len(out.Models) == 0 {
		return dsmlRepairConfig{}, errors.New("启用 DSML 修复时必须填写目标上游模型")
	}
	return out, nil
}

func updateDSMLRepair(raw []byte) ([]byte, error) {
	var input struct {
		Enabled *bool     `json:"enabled"`
		Models  *[]string `json:"models"`
	}
	if len(raw) > 1024*1024 || decodeEditJSON(raw, &input) != nil || (input.Enabled == nil && input.Models == nil) {
		return managementJSONStatus(http.StatusBadRequest, map[string]string{"error": "请提供 DSML 修复开关或模型列表"})
	}
	err := mutateState(func(state *pluginState) error {
		current := publicDSMLRepair(state.DSMLRepair)
		if input.Enabled != nil {
			current.Enabled = *input.Enabled
		}
		if input.Models != nil {
			current.Models = append([]string{}, (*input.Models)...)
		}
		normalized, err := normalizeDSMLRepairConfig(*current)
		if err != nil {
			return &statusError{Status: http.StatusBadRequest, Message: err.Error()}
		}
		state.DSMLRepair = &normalized
		return nil
	})
	if err != nil {
		var e *statusError
		if errors.As(err, &e) {
			return managementJSONStatus(e.Status, map[string]string{"error": e.Message})
		}
		return mutationError(err)
	}
	return managementJSON(publicDSMLRepair(currentState().DSMLRepair))
}

// dsmlAllowedTools extracts the function names declared in the final upstream
// request. Tools rewritten by request editing are intentionally honored.
func dsmlAllowedTools(body []byte) (map[string]struct{}, bool) {
	var request struct {
		Tools      json.RawMessage `json:"tools"`
		ToolChoice json.RawMessage `json:"tool_choice"`
	}
	if len(body) == 0 || json.Unmarshal(body, &request) != nil {
		return nil, false
	}
	if len(request.ToolChoice) > 0 {
		var choice string
		if json.Unmarshal(request.ToolChoice, &choice) == nil && strings.EqualFold(strings.TrimSpace(choice), "none") {
			return nil, false
		}
	}
	if len(request.Tools) == 0 {
		return nil, false
	}
	var tools []struct {
		Type     string `json:"type"`
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	}
	if json.Unmarshal(request.Tools, &tools) != nil || len(tools) == 0 {
		return nil, false
	}
	names := make(map[string]struct{}, len(tools))
	for _, tool := range tools {
		name := strings.TrimSpace(tool.Function.Name)
		if name == "" {
			continue
		}
		if tool.Type != "" && tool.Type != "function" {
			continue
		}
		names[name] = struct{}{}
	}
	return names, len(names) > 0
}

const mistralToolCallIDAlphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

// newMistralToolCallID returns the nine alphanumeric characters required by
// Mistral. Generated calls are new tool calls; native IDs are never rewritten.
func newMistralToolCallID() string {
	var random [9]byte
	if _, err := rand.Read(random[:]); err != nil {
		// crypto/rand failure is extraordinarily rare. The fallback still has
		// the required shape and is made unique by the caller's collision set.
		for i := range random {
			random[i] = byte(i * 17)
		}
	}
	out := make([]byte, len(random))
	for i, value := range random {
		out[i] = mistralToolCallIDAlphabet[int(value)%len(mistralToolCallIDAlphabet)]
	}
	return string(out)
}
