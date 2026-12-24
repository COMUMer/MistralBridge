package bridge

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"
)

func dsmlTools(names ...string) map[string]any {
	tools := make([]any, 0, len(names))
	for _, name := range names {
		tools = append(tools, map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":       name,
				"parameters": map[string]any{"type": "object"},
			},
		})
	}
	return map[string]any{"tools": tools}
}

func dsmlRequestBody(t *testing.T, names ...string) []byte {
	t.Helper()
	body := map[string]any{
		"model":    "deepseek-v4-1-flash-1017",
		"messages": []any{map[string]any{"role": "user", "content": "test"}},
	}
	for key, value := range dsmlTools(names...) {
		body[key] = value
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func dsmlTestRepair(t *testing.T, names ...string) *dsmlStreamRepair {
	t.Helper()
	repair := newDSMLStreamRepair(
		&dsmlRepairConfig{Enabled: true, Models: []string{"deepseek-v4-1-flash-1017"}},
		"deepseek-v4-1-flash-1017",
		dsmlRequestBody(t, names...),
	)
	if repair == nil {
		t.Fatal("repair must be enabled for the configured upstream model")
	}
	return repair
}

func dsmlTestScanner(canRecover bool, names ...string) *dsmlFieldScanner {
	allowed := map[string]struct{}{}
	for _, name := range names {
		allowed[name] = struct{}{}
	}
	return newDSMLFieldScanner(allowed, canRecover)
}

func feedDSML(t *testing.T, scanner *dsmlFieldScanner, chunks ...string) (string, []dsmlToolCall) {
	t.Helper()
	var out strings.Builder
	var calls []dsmlToolCall
	for _, chunk := range chunks {
		text, more := scanner.feed(chunk)
		out.WriteString(text)
		calls = append(calls, more...)
	}
	out.WriteString(scanner.finish())
	return out.String(), calls
}

func byteChunks(value string) []string {
	chunks := make([]string, 0, len(value))
	for i := 0; i < len(value); i++ {
		chunks = append(chunks, value[i:i+1])
	}
	return chunks
}

func decodeDSMLArguments(t *testing.T, arguments string) map[string]json.RawMessage {
	t.Helper()
	var args map[string]json.RawMessage
	if err := json.Unmarshal([]byte(arguments), &args); err != nil {
		t.Fatalf("arguments is not a JSON object string: %q: %v", arguments, err)
	}
	return args
}

func TestDSMLFieldRepairCompleteCall(t *testing.T) {
	scanner := dsmlTestScanner(true, "read")
	input := `查看 <｜DSML｜tool_calls><｜DSML｜invoke name="read"><｜DSML｜parameter name="path" string="true">/tmp/a.txt</｜DSML｜parameter><｜DSML｜parameter name="options" string="false">{"a":1,"count":9007199254740993}</｜DSML｜parameter></｜DSML｜invoke></｜DSML｜tool_calls> 完成`
	output, calls := feedDSML(t, scanner, input)
	if output != "查看  完成" {
		t.Fatalf("content = %q, want %q", output, "查看  完成")
	}
	if len(calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(calls))
	}
	if calls[0].Name != "read" {
		t.Fatalf("name = %q", calls[0].Name)
	}
	args := decodeDSMLArguments(t, calls[0].Arguments)
	if string(args["path"]) != `"/tmp/a.txt"` {
		t.Fatalf("path argument = %s", args["path"])
	}
	var options struct {
		A     int    `json:"a"`
		Count uint64 `json:"count"`
	}
	if err := json.Unmarshal(args["options"], &options); err != nil {
		t.Fatal(err)
	}
	if options.A != 1 || options.Count != 9007199254740993 {
		t.Fatalf("options = %+v", options)
	}
}

func TestDSMLFieldRepairTagVariants(t *testing.T) {
	markers := []string{"｜DSML｜", "｜｜DSML｜｜", "||DSML||", "|DSML|", " | DSML | ", "|| DSML ||"}
	for _, marker := range markers {
		t.Run(marker, func(t *testing.T) {
			input := "前" +
				"<" + marker + "tool_calls>" +
				"<" + marker + "invoke name=\"read\">" +
				"<" + marker + "parameter name=\"path\" string=\"true\">a</" + marker + "parameter>" +
				"</" + marker + "invoke>" +
				"</" + marker + "tool_calls>后"
			output, calls := feedDSML(t, dsmlTestScanner(true, "read"), byteChunks(input)...)
			if output != "前后" {
				t.Fatalf("content = %q", output)
			}
			if len(calls) != 1 || calls[0].Name != "read" {
				t.Fatalf("calls = %#v", calls)
			}
			args := decodeDSMLArguments(t, calls[0].Arguments)
			if string(args["path"]) != `"a"` {
				t.Fatalf("path = %s", args["path"])
			}
		})
	}
}

func TestDSMLFieldRepairMissingWrapperAndMultipleCalls(t *testing.T) {
	input := `A<｜DSML｜invoke name="read"><｜DSML｜parameter name="path" string="true">one</｜DSML｜parameter></｜DSML｜invoke>` +
		`<｜DSML｜invoke name="write"><｜DSML｜parameter name="path" string="true">two</｜DSML｜parameter></｜DSML｜invoke>B`
	output, calls := feedDSML(t, dsmlTestScanner(true, "read", "write"), input)
	if output != "AB" {
		t.Fatalf("content = %q", output)
	}
	if len(calls) != 2 || calls[0].Name != "read" || calls[1].Name != "write" {
		t.Fatalf("calls = %#v", calls)
	}
}

func TestDSMLFieldRepairIncompleteAndOrphanTags(t *testing.T) {
	orphan := `前缀 </parameter></invoke></calls> 后缀`
	output, calls := feedDSML(t, dsmlTestScanner(true, "read"), orphan)
	if output != "前缀  后缀" || len(calls) != 0 {
		t.Fatalf("orphan output = %q calls = %#v", output, calls)
	}
	incomplete := `前缀 <｜DSML｜invoke name="read"><｜DSML｜parameter name="path" string="true">unfinished`
	output, calls = feedDSML(t, dsmlTestScanner(true, "read"), incomplete)
	if output != "前缀 unfinished" || len(calls) != 0 {
		t.Fatalf("incomplete output = %q calls = %#v", output, calls)
	}
	if strings.Contains(output, "DSML") || strings.Contains(output, "</") {
		t.Fatalf("incomplete output leaked markup: %q", output)
	}
	partial := `前缀 <｜DSM`
	output, calls = feedDSML(t, dsmlTestScanner(true, "read"), byteChunks(partial)...)
	if output != "前缀 " || len(calls) != 0 {
		t.Fatalf("partial output = %q calls = %#v", output, calls)
	}
}

func TestDSMLFieldRepairCodeIsUntouched(t *testing.T) {
	call := `<｜DSML｜invoke name="read"><｜DSML｜parameter name="path" string="true">x</｜DSML｜parameter></｜DSML｜invoke>`
	fenced := "前言\n```text\n" + call + "\n```\n后记"
	output, calls := feedDSML(t, dsmlTestScanner(true, "read"), byteChunks(fenced)...)
	if output != fenced || len(calls) != 0 {
		t.Fatalf("fenced output = %q calls = %#v", output, calls)
	}
	tildeFenced := "前言\n~~~\n" + call + "\n~~~\n后记"
	output, calls = feedDSML(t, dsmlTestScanner(true, "read"), byteChunks(tildeFenced)...)
	if output != tildeFenced || len(calls) != 0 {
		t.Fatalf("tilde fenced output = %q calls = %#v", output, calls)
	}
	inline := "前言 `" + call + "` 后记"
	output, calls = feedDSML(t, dsmlTestScanner(true, "read"), byteChunks(inline)...)
	if output != inline || len(calls) != 0 {
		t.Fatalf("inline output = %q calls = %#v", output, calls)
	}
	mixed := "```\n" + call + "\n```\n" + call
	output, calls = feedDSML(t, dsmlTestScanner(true, "read"), byteChunks(mixed)...)
	if len(calls) != 1 {
		t.Fatalf("calls after code = %#v", calls)
	}
	if !strings.HasPrefix(output, "```\n"+call+"\n```\n") {
		t.Fatalf("code block was modified: %q", output)
	}
}

func TestDSMLFieldRepairValidationAndIdempotence(t *testing.T) {
	cases := []struct {
		name  string
		input string
	}{
		{
			name:  "unknown tool",
			input: `<｜DSML｜invoke name="missing"><｜DSML｜parameter name="a" string="true">b</｜DSML｜parameter></｜DSML｜invoke>`,
		},
		{
			name:  "bad json",
			input: `<｜DSML｜invoke name="read"><｜DSML｜parameter name="a" string="false">{bad</｜DSML｜parameter></｜DSML｜invoke>`,
		},
		{
			name:  "duplicate parameter",
			input: `<｜DSML｜invoke name="read"><｜DSML｜parameter name="a" string="true">1</｜DSML｜parameter><｜DSML｜parameter name="a" string="true">2</｜DSML｜parameter></｜DSML｜invoke>`,
		},
		{
			name:  "missing name",
			input: `<｜DSML｜invoke><｜DSML｜parameter name="a" string="true">1</｜DSML｜parameter></｜DSML｜invoke>`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			output, calls := feedDSML(t, dsmlTestScanner(true, "read"), tc.input)
			if len(calls) != 0 {
				t.Fatalf("unexpected calls: %#v", calls)
			}
			if strings.Contains(output, "DSML") || strings.Contains(output, "invoke") || strings.Contains(output, "parameter") {
				t.Fatalf("markup leaked: %q", output)
			}
		})
	}

	input := `调用<｜DSML｜invoke name="read"><｜DSML｜parameter name="a" string="true">v</｜DSML｜parameter></｜DSML｜invoke>结束`
	output, calls := feedDSML(t, dsmlTestScanner(true, "read"), byteChunks(input)...)
	if len(calls) != 1 || output != "调用结束" {
		t.Fatalf("first repair output = %q calls = %#v", output, calls)
	}
	second, secondCalls := feedDSML(t, dsmlTestScanner(true, "read"), output)
	if second != output || len(secondCalls) != 0 {
		t.Fatalf("repair is not idempotent: %q %#v", second, secondCalls)
	}
}

func TestDSMLFieldRepairNoToolsAndChoiceNone(t *testing.T) {
	scanner := dsmlTestScanner(false, "read")
	input := `<｜DSML｜invoke name="read"><｜DSML｜parameter name="a" string="true">v</｜DSML｜parameter></｜DSML｜invoke>`
	output, calls := feedDSML(t, scanner, input)
	if len(calls) != 0 || output != "" {
		t.Fatalf("no-tool repair output = %q calls = %#v", output, calls)
	}
	body := dsmlRequestBody(t, "read")
	var request map[string]any
	if err := json.Unmarshal(body, &request); err != nil {
		t.Fatal(err)
	}
	request["tool_choice"] = "none"
	raw, _ := json.Marshal(request)
	if repair := newDSMLStreamRepair(&dsmlRepairConfig{Enabled: true, Models: []string{"deepseek-v4-1-flash-1017"}}, "deepseek-v4-1-flash-1017", raw); repair == nil {
		t.Fatal("cleanup-only repair must still be active")
	} else if repair.canRecover {
		t.Fatal("tool_choice=none must disable recovery")
	}
}

func TestDSMLFieldRepairBufferLimit(t *testing.T) {
	large := strings.Repeat("x", dsmlMaxInvokeByte+1)
	input := `<｜DSML｜invoke name="read"><｜DSML｜parameter name="a" string="true">` + large + `</｜DSML｜parameter></｜DSML｜invoke>`
	output, calls := feedDSML(t, dsmlTestScanner(true, "read"), input)
	if len(calls) != 0 {
		t.Fatalf("oversized invoke must not produce a call: %#v", calls)
	}
	if output != "" {
		t.Fatalf("oversized block leaked content: %q", output)
	}
}

func TestDSMLConfigManagementAndGating(t *testing.T) {
	isolatedState(t)
	response := managementCall(t, "GET", "/state", "")
	if response.StatusCode != http.StatusOK {
		t.Fatal(string(response.Body))
	}
	var snapshot map[string]json.RawMessage
	if err := json.Unmarshal(response.Body, &snapshot); err != nil {
		t.Fatal(err)
	}
	var config dsmlRepairConfig
	if err := json.Unmarshal(snapshot["dsml_repair"], &config); err != nil || config.Enabled || len(config.Models) != 0 {
		t.Fatalf("default dsml config = %+v err=%v", config, err)
	}
	response = managementCall(t, "PATCH", "/dsml-repair", `{"enabled":true,"models":["deepseek-v4-1-flash-1017"]}`)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("update failed: %d %s", response.StatusCode, response.Body)
	}
	if err := json.Unmarshal(response.Body, &config); err != nil || !config.Enabled || len(config.Models) != 1 {
		t.Fatalf("updated dsml config = %+v err=%v", config, err)
	}
	if !dsmlRepairEnabled(currentState().DSMLRepair, "deepseek-v4-1-flash-1017") {
		t.Fatal("configured model was not enabled")
	}
	if dsmlRepairEnabled(currentState().DSMLRepair, "mistral-large") {
		t.Fatal("non-DeepSeek model must not be enabled")
	}
	response = managementCall(t, "PATCH", "/dsml-repair", `{"enabled":true,"models":["mistral-large"]}`)
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("non-DeepSeek model accepted: %d %s", response.StatusCode, response.Body)
	}
	response = managementCall(t, "PATCH", "/dsml-repair", `{"enabled":true,"models":[]}`)
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("enabled empty whitelist accepted: %d %s", response.StatusCode, response.Body)
	}
	response = managementCall(t, "PATCH", "/dsml-repair", `{"enabled":true,"models":["deepseek-v4-1-flash-1017"],"extra":true}`)
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("unknown field accepted: %d %s", response.StatusCode, response.Body)
	}
	if !dsmlRepairEnabled(currentState().DSMLRepair, "deepseek-v4-1-flash-1017") {
		t.Fatal("rejected updates must not change the saved configuration")
	}

	// Reset the in-memory state and reload from disk to verify persistence.
	stateMu.Lock()
	state = pluginState{}
	stateMu.Unlock()
	stateLoaded = false
	loadState()
	loaded := currentState().DSMLRepair
	if loaded == nil || !loaded.Enabled || len(loaded.Models) != 1 || loaded.Models[0] != "deepseek-v4-1-flash-1017" {
		t.Fatalf("dsml configuration did not survive reload: %+v", loaded)
	}

	if repair := newDSMLStreamRepair(&dsmlRepairConfig{}, "deepseek-v4-1-flash-1017", dsmlRequestBody(t, "read")); repair != nil {
		t.Fatal("disabled repair was created")
	}
	if repair := newDSMLStreamRepair(&dsmlRepairConfig{Enabled: true, Models: []string{"deepseek-v4-1-flash-1017"}}, "mistral-large", dsmlRequestBody(t, "read")); repair != nil {
		t.Fatal("non-target model repair was created")
	}
	if repair := newDSMLStreamRepair(&dsmlRepairConfig{Enabled: true, Models: []string{"mistral-large"}}, "mistral-large", dsmlRequestBody(t, "read")); repair != nil {
		t.Fatal("non-DeepSeek repair was created")
	}
}

func TestDSMLStreamFinishAndOrdering(t *testing.T) {
	repair := dsmlTestRepair(t, "read")
	event := func(choice map[string]any) []byte {
		raw, err := json.Marshal(map[string]any{
			"id":      "chatcmpl-test",
			"object":  "chat.completion.chunk",
			"created": 1,
			"model":   "deepseek-v4-1-flash-1017",
			"choices": []any{choice},
		})
		if err != nil {
			t.Fatal(err)
		}
		return []byte("data: " + string(raw) + "\n")
	}
	content := event(map[string]any{
		"index":         0,
		"delta":         map[string]any{"content": `前<｜DSML｜invoke name="read"><｜DSML｜parameter name="a" string="true">v</｜DSML｜parameter></｜DSML｜invoke>后`},
		"finish_reason": nil,
	})
	frames, err := normalizeSSELineWithRepair(content, repair)
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) != 1 {
		t.Fatalf("content frames = %d", len(frames))
	}
	if !strings.Contains(string(frames[0]), `"content":"前后"`) {
		t.Fatalf("cleaned content = %s", frames[0])
	}
	finish := event(map[string]any{
		"index":         0,
		"delta":         map[string]any{},
		"finish_reason": "stop",
	})
	frames, err = normalizeSSELineWithRepair(finish, repair)
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) != 2 {
		t.Fatalf("finish frames = %d", len(frames))
	}
	callFrame := frames[0]
	finishFrame := frames[1]
	var callRoot struct {
		Choices []struct {
			Delta struct {
				ToolCalls []struct {
					Index    int    `json:"index"`
					ID       string `json:"id"`
					Type     string `json:"type"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"delta"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(bytesTrimSSE(callFrame), &callRoot); err != nil {
		t.Fatal(err)
	}
	if len(callRoot.Choices) != 1 || len(callRoot.Choices[0].Delta.ToolCalls) != 1 {
		t.Fatalf("call frame = %s", callFrame)
	}
	call := callRoot.Choices[0].Delta.ToolCalls[0]
	if call.Index != 0 || call.Type != "function" || call.Function.Name != "read" {
		t.Fatalf("call = %+v", call)
	}
	if !regexp.MustCompile(`^[A-Za-z0-9]{9}$`).MatchString(call.ID) {
		t.Fatalf("tool call id = %q", call.ID)
	}
	if string(decodeDSMLArguments(t, call.Function.Arguments)["a"]) != `"v"` {
		t.Fatalf("arguments = %s", call.Function.Arguments)
	}
	if !strings.Contains(string(finishFrame), `"finish_reason":"tool_calls"`) {
		t.Fatalf("finish frame = %s", finishFrame)
	}
	usage := []byte(`data: {"id":"chatcmpl-test","object":"chat.completion.chunk","created":1,"model":"deepseek-v4-1-flash-1017","choices":[],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}` + "\n")
	usageFrames, err := normalizeSSELineWithRepair(usage, repair)
	if err != nil {
		t.Fatal(err)
	}
	if len(usageFrames) != 1 || !strings.Contains(string(usageFrames[0]), `"usage"`) {
		t.Fatalf("usage frames = %#v", usageFrames)
	}
	done, err := normalizeSSELineWithRepair([]byte("data: [DONE]\n"), repair)
	if err != nil {
		t.Fatal(err)
	}
	if len(done) != 1 || string(done[0]) != "data: [DONE]\n" {
		t.Fatalf("done frames = %#v", done)
	}
}

func bytesTrimSSE(frame []byte) []byte {
	trimmed := strings.TrimSpace(string(frame))
	trimmed = strings.TrimPrefix(trimmed, "data:")
	return []byte(strings.TrimSpace(trimmed))
}

func TestDSMLStreamNativeToolCallsWin(t *testing.T) {
	repair := dsmlTestRepair(t, "read")
	content := []byte("data: " + `{"id":"x","object":"chat.completion.chunk","created":1,"model":"deepseek-v4-1-flash-1017","choices":[{"index":0,"delta":{"content":"<｜DSML｜invoke name=\"read\"><｜DSML｜parameter name=\"a\" string=\"true\">v</｜DSML｜parameter></｜DSML｜invoke>"},"finish_reason":null}]}` + "\n")
	if _, err := normalizeSSELineWithRepair(content, repair); err != nil {
		t.Fatal(err)
	}
	native := []byte("data: " + `{"id":"x","object":"chat.completion.chunk","created":1,"model":"deepseek-v4-1-flash-1017","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"Ab12Cd34E","type":"function","function":{"name":"read","arguments":"{\"a\":\"v\"}"}}]},"finish_reason":null}]}` + "\n")
	if _, err := normalizeSSELineWithRepair(native, repair); err != nil {
		t.Fatal(err)
	}
	finish := []byte("data: " + `{"id":"x","object":"chat.completion.chunk","created":1,"model":"deepseek-v4-1-flash-1017","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n")
	frames, err := normalizeSSELineWithRepair(finish, repair)
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) != 1 {
		t.Fatalf("finish frames = %d, want only the finish frame", len(frames))
	}
	if !strings.Contains(string(frames[0]), `"finish_reason":"tool_calls"`) {
		t.Fatalf("finish reason was not corrected: %s", frames[0])
	}
}

func TestDSMLStreamFinishAllOnDone(t *testing.T) {
	repair := dsmlTestRepair(t, "read")
	content := []byte("data: " + `{"id":"x","object":"chat.completion.chunk","created":1,"model":"deepseek-v4-1-flash-1017","choices":[{"index":0,"delta":{"content":"<｜DSML｜invoke name=\"read\"><｜DSML｜parameter name=\"a\" string=\"true\">v</｜DSML｜parameter></｜DSML｜invoke>"},"finish_reason":null}]}` + "\n")
	if _, err := normalizeSSELineWithRepair(content, repair); err != nil {
		t.Fatal(err)
	}
	frames, err := normalizeSSELineWithRepair([]byte("data: [DONE]\n"), repair)
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) != 2 || string(frames[1]) != "data: [DONE]\n" {
		t.Fatalf("done frames = %d %#v", len(frames), frames)
	}
	if !strings.Contains(string(frames[0]), `"tool_calls"`) {
		t.Fatalf("call frame missing before DONE: %s", frames[0])
	}
}

func TestDSMLStreamMultipleChoices(t *testing.T) {
	repair := dsmlTestRepair(t, "read")
	first := []byte("data: " + `{"id":"x","object":"chat.completion.chunk","created":1,"model":"deepseek-v4-1-flash-1017","choices":[{"index":0,"delta":{"content":"<｜DSML｜invoke name=\"read\"><｜DSML｜parameter name=\"a\" string=\"true\">zero</｜DSML｜parameter></｜DSML｜invoke>"},"finish_reason":null},{"index":1,"delta":{"content":"one"},"finish_reason":null}]}` + "\n")
	if _, err := normalizeSSELineWithRepair(first, repair); err != nil {
		t.Fatal(err)
	}
	finishZero := []byte("data: " + `{"id":"x","object":"chat.completion.chunk","created":1,"model":"deepseek-v4-1-flash-1017","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n")
	frames, err := normalizeSSELineWithRepair(finishZero, repair)
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) != 2 {
		t.Fatalf("choice 0 finish frames = %d", len(frames))
	}
	if !strings.Contains(string(frames[0]), `"index":0`) {
		t.Fatalf("choice 0 call frame index: %s", frames[0])
	}
	finishOne := []byte("data: " + `{"id":"x","object":"chat.completion.chunk","created":1,"model":"deepseek-v4-1-flash-1017","choices":[{"index":1,"delta":{},"finish_reason":"stop"}]}` + "\n")
	frames, err = normalizeSSELineWithRepair(finishOne, repair)
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) != 1 || !strings.Contains(string(frames[0]), `"finish_reason":"stop"`) {
		t.Fatalf("choice 1 finish = %#v", frames)
	}
}

func TestDSMLStreamNoDSMLUnchanged(t *testing.T) {
	repair := dsmlTestRepair(t, "read")
	line := []byte("data: " + `{"id":"x","object":"chat.completion.chunk","created":1,"model":"deepseek-v4-1-flash-1017","choices":[{"index":0,"delta":{"content":"plain ` + "`code`" + ` text"},"finish_reason":null}]}` + "\n")
	original, err := normalizeSSELine(line)
	if err != nil {
		t.Fatal(err)
	}
	frames, err := normalizeSSELineWithRepair(line, repair)
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) != 1 || string(frames[0]) != string(original) {
		t.Fatalf("no-DSML output changed:\n got %q\nwant %q", frames, original)
	}
}

func TestDSMLFieldNoDSMLUnchanged(t *testing.T) {
	input := "普通文本 with `inline` and\n```go\nfmt.Println(\"x\")\n```\n结束"
	output, calls := feedDSML(t, dsmlTestScanner(true, "read"), byteChunks(input)...)
	if output != input || len(calls) != 0 {
		t.Fatalf("unchanged input was modified: %q %#v", output, calls)
	}
}

// Keep the helper referenced so an accidental removal of the tool metadata
// check is caught by the compiler as well as by behavior tests.
func TestDSMLAllowedToolNameValidation(t *testing.T) {
	body := []byte(`{"tools":[{"type":"function","function":{"name":"read"}},{"type":"function","function":{"name":"write"}}]}`)
	names, ok := dsmlAllowedTools(body)
	if !ok || len(names) != 2 {
		t.Fatalf("names = %#v, ok=%v", names, ok)
	}
	if _, ok := dsmlAllowedTools([]byte(`{"tools":[]}`)); ok {
		t.Fatal("empty tools must not enable recovery")
	}
	if _, ok := dsmlAllowedTools([]byte(`{"tool_choice":"none","tools":[{"type":"function","function":{"name":"read"}}]}`)); ok {
		t.Fatal("tool_choice=none must disable recovery")
	}
	for _, choice := range []string{
		`"auto"`,
		`"required"`,
		`{"type":"function","function":{"name":"read"}}`,
	} {
		body := []byte(`{"tool_choice":` + choice + `,"tools":[{"type":"function","function":{"name":"read"}}]}`)
		if names, ok := dsmlAllowedTools(body); !ok || len(names) != 1 {
			t.Fatalf("tool_choice %s should keep recovery enabled: %#v", choice, names)
		}
	}
}

func TestDSMLFieldRepairMultilineBareAndEmptyParameters(t *testing.T) {
	input := `前<invoke name="read"><parameter name="text" string="true">第一行
第二行</parameter></invoke>后`
	output, calls := feedDSML(t, dsmlTestScanner(true, "read"), byteChunks(input)...)
	if output != "前后" || len(calls) != 1 {
		t.Fatalf("output = %q calls = %#v", output, calls)
	}
	if string(decodeDSMLArguments(t, calls[0].Arguments)["text"]) != "\"第一行\\n第二行\"" {
		t.Fatalf("multiline argument = %s", calls[0].Arguments)
	}

	empty := `<tool_calls><invoke name="read"></invoke></tool_calls>`
	output, calls = feedDSML(t, dsmlTestScanner(true, "read"), empty)
	if output != "" || len(calls) != 1 || calls[0].Arguments != "{}" {
		t.Fatalf("empty invoke output = %q calls = %#v", output, calls)
	}
}

func TestDSMLStreamReasoningAndNativeBeforeDSML(t *testing.T) {
	repair := dsmlTestRepair(t, "read")
	makeLine := func(fields map[string]any, finish any, native []any) []byte {
		delta := map[string]any{}
		for key, value := range fields {
			delta[key] = value
		}
		if native != nil {
			delta["tool_calls"] = native
		}
		raw, err := json.Marshal(map[string]any{
			"id":      "r1",
			"object":  "chat.completion.chunk",
			"created": 1,
			"model":   "deepseek-v4-1-flash-1017",
			"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return []byte("data: " + string(raw) + "\n")
	}
	reasoning := makeLine(map[string]any{"reasoning_content": `<｜DSML｜invoke name="read"><｜DSML｜parameter name="a" string="true">r</｜DSML｜parameter></｜DSML｜invoke>`}, nil, nil)
	frames, err := normalizeSSELineWithRepair(reasoning, repair)
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) != 1 || strings.Contains(string(frames[0]), "DSML") {
		t.Fatalf("reasoning frames = %#v", frames)
	}
	native := []any{map[string]any{"index": 0, "id": "Native123", "type": "function", "function": map[string]any{"name": "read", "arguments": `{"a":"r"}`}}}
	if _, err := normalizeSSELineWithRepair(makeLine(map[string]any{}, nil, native), repair); err != nil {
		t.Fatal(err)
	}
	finish := makeLine(map[string]any{}, "stop", nil)
	frames, err = normalizeSSELineWithRepair(finish, repair)
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) != 1 || !strings.Contains(string(frames[0]), `"finish_reason":"tool_calls"`) {
		t.Fatalf("native finish = %#v", frames)
	}

	// Native calls arriving before the DSML block must also prevent recovery.
	repair2 := dsmlTestRepair(t, "read")
	if _, err := normalizeSSELineWithRepair(makeLine(map[string]any{}, nil, native), repair2); err != nil {
		t.Fatal(err)
	}
	if _, err := normalizeSSELineWithRepair(makeLine(map[string]any{"content": `<｜DSML｜invoke name="read"><｜DSML｜parameter name="a" string="true">r</｜DSML｜parameter></｜DSML｜invoke>`}, nil, nil), repair2); err != nil {
		t.Fatal(err)
	}
	frames, err = normalizeSSELineWithRepair(finish, repair2)
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) != 1 || !strings.Contains(string(frames[0]), `"finish_reason":"tool_calls"`) {
		t.Fatalf("native-before-DSML finish = %#v", frames)
	}
}

func TestDSMLFieldRepairFunctionCallsAndJSONArray(t *testing.T) {
	input := `<｜DSML｜function_calls><｜DSML｜invoke name="read">` +
		`<｜DSML｜parameter name="items" string="false">[1,{"a":2}]</｜DSML｜parameter>` +
		`<｜DSML｜parameter name="text">plain</｜DSML｜parameter>` +
		`</｜DSML｜invoke></｜DSML｜function_calls>`
	output, calls := feedDSML(t, dsmlTestScanner(true, "read"), byteChunks(input)...)
	if output != "" || len(calls) != 1 {
		t.Fatalf("output = %q calls = %#v", output, calls)
	}
	args := decodeDSMLArguments(t, calls[0].Arguments)
	if string(args["items"]) != `[1,{"a":2}]` {
		t.Fatalf("array argument = %s", args["items"])
	}
	if string(args["text"]) != `"plain"` {
		t.Fatalf("missing string attribute must default to string: %s", args["text"])
	}
}

func TestDSMLStreamReportedOrphanTail(t *testing.T) {
	repair := dsmlTestRepair(t, "read")
	content := "枚举收据/发票/报价 PDF 视图源码，确认未转义 `{!!`。 </parameter>\n</invoke>\n</calls>"
	raw, err := json.Marshal(map[string]any{
		"id":      "orphan",
		"object":  "chat.completion.chunk",
		"created": 1,
		"model":   "deepseek-v4-1-flash-1017",
		"choices": []any{map[string]any{
			"index":         0,
			"delta":         map[string]any{"content": content},
			"finish_reason": nil,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	frames, err := normalizeSSELineWithRepair([]byte("data: "+string(raw)+"\n"), repair)
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) != 1 {
		t.Fatalf("frames = %d", len(frames))
	}
	text := string(frames[0])
	if strings.Contains(text, "</parameter>") || strings.Contains(text, "</invoke>") || strings.Contains(text, "</calls>") {
		t.Fatalf("orphan DSML tags leaked: %s", text)
	}
	if !strings.Contains(text, "`{!!`") || !strings.Contains(text, "枚举收据/发票/报价 PDF 视图源码") {
		t.Fatalf("ordinary content changed: %s", text)
	}
	finishRaw, _ := json.Marshal(map[string]any{
		"id":      "orphan",
		"object":  "chat.completion.chunk",
		"created": 1,
		"model":   "deepseek-v4-1-flash-1017",
		"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}},
	})
	frames, err = normalizeSSELineWithRepair([]byte("data: "+string(finishRaw)+"\n"), repair)
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) != 1 || !strings.Contains(string(frames[0]), `"finish_reason":"stop"`) {
		t.Fatalf("orphan tail must not generate calls: %#v", frames)
	}
}

func TestDSMLStreamMultipleCallIndexes(t *testing.T) {
	repair := dsmlTestRepair(t, "read", "write")
	content := []byte("data: " + `{"id":"m","object":"chat.completion.chunk","created":1,"model":"deepseek-v4-1-flash-1017","choices":[{"index":0,"delta":{"content":"<｜DSML｜invoke name=\"read\"><｜DSML｜parameter name=\"a\" string=\"true\">1</｜DSML｜parameter></｜DSML｜invoke><｜DSML｜invoke name=\"write\"><｜DSML｜parameter name=\"a\" string=\"true\">2</｜DSML｜parameter></｜DSML｜invoke>"},"finish_reason":null}]}` + "\n")
	if _, err := normalizeSSELineWithRepair(content, repair); err != nil {
		t.Fatal(err)
	}
	finish := []byte("data: " + `{"id":"m","object":"chat.completion.chunk","created":1,"model":"deepseek-v4-1-flash-1017","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n")
	frames, err := normalizeSSELineWithRepair(finish, repair)
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) != 3 {
		t.Fatalf("multiple call frames = %d", len(frames))
	}
	for i := 0; i < 2; i++ {
		root := struct {
			Choices []struct {
				Delta struct {
					ToolCalls []struct {
						Index    int    `json:"index"`
						ID       string `json:"id"`
						Function struct {
							Name string `json:"name"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
		}{}
		if err := json.Unmarshal(bytesTrimSSE(frames[i]), &root); err != nil {
			t.Fatal(err)
		}
		if len(root.Choices) != 1 || len(root.Choices[0].Delta.ToolCalls) != 1 {
			t.Fatalf("frame %d = %s", i, frames[i])
		}
		call := root.Choices[0].Delta.ToolCalls[0]
		if call.Index != i || call.ID == "" {
			t.Fatalf("frame %d call = %+v", i, call)
		}
		wantName := []string{"read", "write"}[i]
		if call.Function.Name != wantName {
			t.Fatalf("frame %d name = %q", i, call.Function.Name)
		}
	}
}

func TestDSMLFieldRepairAmbiguousClosers(t *testing.T) {
	cases := []struct {
		name  string
		input string
	}{
		{
			name:  "text_value_embedded_closer",
			input: `<｜DSML｜invoke name="write"><｜DSML｜parameter name="content" string="true">line </｜DSML｜parameter> rest</｜DSML｜parameter></｜DSML｜invoke>`,
		},
		{
			name:  "json_value_embedded_closer",
			input: `<｜DSML｜invoke name="read"><｜DSML｜parameter name="options" string="false">{"x":"</parameter>"}</｜DSML｜parameter></｜DSML｜invoke>`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			output, calls := feedDSML(t, dsmlTestScanner(true, "read", "write"), byteChunks(tc.input)...)
			if len(calls) != 0 {
				t.Fatalf("ambiguous parameter text must not produce a truncated call: %#v", calls)
			}
			if strings.Contains(output, "<") || strings.Contains(output, "DSML") {
				t.Fatalf("ambiguous DSML markup leaked: %q", output)
			}
		})
	}
}

func TestDSMLFieldRepairMissingAndSelfClosingParameters(t *testing.T) {
	noCalls := []struct {
		name  string
		input string
	}{
		{"missing_parameter_close_before_invoke", `<invoke name="read"><parameter name="a" string="true">x</invoke>`},
		{"missing_parameter_close_before_wrapper", `<tool_calls><invoke name="read"><parameter name="a" string="true">x</tool_calls>`},
		{"stray_parameter_close", `<invoke name="read"><parameter name="a" string="true">x</parameter></parameter></invoke>`},
	}
	for _, tc := range noCalls {
		t.Run(tc.name, func(t *testing.T) {
			output, calls := feedDSML(t, dsmlTestScanner(true, "read"), byteChunks(tc.input)...)
			if len(calls) != 0 {
				t.Fatalf("malformed parameters must not produce a call: %#v", calls)
			}
			if strings.Contains(output, "<") || strings.Contains(output, "DSML") || strings.Contains(output, "invoke") || strings.Contains(output, "parameter") {
				t.Fatalf("malformed DSML markup leaked: %q", output)
			}
		})
	}

	t.Run("self_closing_parameter", func(t *testing.T) {
		input := `<tool_calls><invoke name="read"><parameter name="a" string="true" /></invoke></tool_calls>`
		output, calls := feedDSML(t, dsmlTestScanner(true, "read"), byteChunks(input)...)
		if output != "" || len(calls) != 1 {
			t.Fatalf("output = %q calls = %#v", output, calls)
		}
		if string(decodeDSMLArguments(t, calls[0].Arguments)["a"]) != `""` {
			t.Fatalf("arguments = %s", calls[0].Arguments)
		}
	})

	t.Run("self_closing_invoke", func(t *testing.T) {
		output, calls := feedDSML(t, dsmlTestScanner(true, "read"), `<invoke name="read"/>`)
		if output != "" || len(calls) != 1 || calls[0].Arguments != "{}" {
			t.Fatalf("output = %q calls = %#v", output, calls)
		}
	})

	t.Run("nested_literal_open", func(t *testing.T) {
		input := `<invoke name="read"><parameter name="code" string="true">call <invoke name</parameter></invoke>`
		output, calls := feedDSML(t, dsmlTestScanner(true, "read"), byteChunks(input)...)
		if output != "" || len(calls) != 1 {
			t.Fatalf("output = %q calls = %#v", output, calls)
		}
		var code string
		if err := json.Unmarshal(decodeDSMLArguments(t, calls[0].Arguments)["code"], &code); err != nil || code != "call <invoke name" {
			t.Fatalf("arguments = %s", calls[0].Arguments)
		}
	})
}

func TestDSMLInvokeParameterLimit(t *testing.T) {
	build := func(count int) string {
		var input strings.Builder
		input.WriteString(`<tool_calls><invoke name="read">`)
		for i := 0; i < count; i++ {
			fmt.Fprintf(&input, `<parameter name="p%d" string="true"/>`, i)
		}
		input.WriteString(`</invoke></tool_calls>`)
		return input.String()
	}
	if output, calls := feedDSML(t, dsmlTestScanner(true, "read"), build(dsmlMaxInvokeParams)); output != "" || len(calls) != 1 {
		t.Fatalf("at limit: output = %q calls = %d", output, len(calls))
	}
	if output, calls := feedDSML(t, dsmlTestScanner(true, "read"), build(dsmlMaxInvokeParams+1)); output != "" || len(calls) != 0 {
		t.Fatalf("over limit: output = %q calls = %d", output, len(calls))
	}
}

func TestDSMLFieldRepairMalformedOpeningTagDoesNotLeak(t *testing.T) {
	input := `<｜DSML｜invoke name="read"
<｜DSML｜parameter name="a" string="true">v</｜DSML｜parameter>
</｜DSML｜invoke>`
	output, calls := feedDSML(t, dsmlTestScanner(true, "read"), byteChunks(input)...)
	if len(calls) != 0 {
		t.Fatalf("malformed opening tag must not produce a call: %#v", calls)
	}
	if strings.Contains(output, "<") || strings.Contains(output, "DSML") || strings.Contains(output, "invoke name") {
		t.Fatalf("malformed opening tag leaked: %q", output)
	}
}

func TestDSMLFieldRepairTagBufferOverflowInvalidatesInvoke(t *testing.T) {
	input := `<invoke name="read"><parameter name="a" string="true">` +
		`<invoke name="read" ` + strings.Repeat("x", dsmlMaxTagBytes+64) + `>` +
		`</parameter></invoke>`
	output, calls := feedDSML(t, dsmlTestScanner(true, "read"), input)
	if len(calls) != 0 {
		t.Fatalf("overlong tag must invalidate the enclosing invoke: %#v", calls)
	}
	if strings.Contains(output, "<") || strings.Contains(output, "DSML") {
		t.Fatalf("overlong tag leaked: %q", output)
	}
}

func TestDSMLFieldRepairSanitizesIncompleteFallback(t *testing.T) {
	input := `<invoke name="write"><parameter name="content" string="true">call <invoke name="x">`
	output, calls := feedDSML(t, dsmlTestScanner(true, "write"), input)
	if len(calls) != 0 {
		t.Fatalf("incomplete block must not produce a call: %#v", calls)
	}
	if !strings.Contains(output, "call") || strings.Contains(output, "<") || strings.Contains(output, "invoke") {
		t.Fatalf("fallback must retain text while stripping DSML tags: %q", output)
	}
}

func TestDSMLStreamFinishWithFallbackPreservesTextOrder(t *testing.T) {
	repair := dsmlTestRepair(t, "read")
	raw, err := json.Marshal(map[string]any{
		"id":      "finish-fallback",
		"object":  "chat.completion.chunk",
		"created": 1,
		"model":   "deepseek-v4-1-flash-1017",
		"choices": []any{map[string]any{
			"index":         0,
			"delta":         map[string]any{"content": `A<invoke name="read"><parameter name="a" string="true">unfinished`},
			"finish_reason": "stop",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	frames, err := normalizeSSELineWithRepair([]byte("data: "+string(raw)+"\n"), repair)
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) != 2 {
		t.Fatalf("frames = %d", len(frames))
	}
	if !strings.Contains(string(frames[0]), `"content":"Aunfinished"`) {
		t.Fatalf("fallback order is wrong: %s", frames[0])
	}
	if !strings.Contains(string(frames[1]), `"finish_reason":"stop"`) {
		t.Fatalf("finish frame = %s", frames[1])
	}
}

func TestDSMLWhitelistCaseInsensitive(t *testing.T) {
	config := &dsmlRepairConfig{Enabled: true, Models: []string{"DeepSeek-V4"}}
	normalized, err := normalizeDSMLRepairConfig(*config)
	if err != nil {
		t.Fatal(err)
	}
	if !dsmlRepairEnabled(&normalized, "deepseek-v4") {
		t.Fatal("whitelist matching must be case-insensitive")
	}
	if !dsmlRepairEnabled(&normalized, "DEEPSEEK-V4") {
		t.Fatal("upstream model prefix matching must be case-insensitive")
	}
	deduped, err := normalizeDSMLRepairConfig(dsmlRepairConfig{Enabled: true, Models: []string{"DeepSeek-V4", "deepseek-v4"}})
	if err != nil || len(deduped.Models) != 1 {
		t.Fatalf("case-insensitive duplicate models must be deduplicated: %#v err=%v", deduped.Models, err)
	}
}

func TestDSMLGeneratedIDsAvoidNativeAndGeneratedDuplicates(t *testing.T) {
	repair := dsmlTestRepair(t, "read")
	repair.idSource = func() string { return "Native123" }
	raw, err := json.Marshal(map[string]any{
		"id":      "ids",
		"object":  "chat.completion.chunk",
		"created": 1,
		"model":   "deepseek-v4-1-flash-1017",
		"choices": []any{
			map[string]any{
				"index":         0,
				"delta":         map[string]any{"content": `<invoke name="read"><parameter name="a" string="true">v</parameter></invoke>`},
				"finish_reason": "stop",
			},
			map[string]any{
				"index": 1,
				"delta": map[string]any{"tool_calls": []any{map[string]any{
					"index": 0, "id": "Native123", "type": "function",
					"function": map[string]any{"name": "read", "arguments": "{}"},
				}}},
				"finish_reason": nil,
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	frames, err := normalizeSSELineWithRepair([]byte("data: "+string(raw)+"\n"), repair)
	if err != nil {
		t.Fatal(err)
	}
	ids := dsmlFrameToolCallIDs(t, frames[:len(frames)-1])
	if len(ids) != 1 || ids[0] == "Native123" || !regexp.MustCompile(`^[A-Za-z0-9]{9}$`).MatchString(ids[0]) {
		t.Fatalf("generated ids = %#v, frames = %#v", ids, frames)
	}

	repair2 := dsmlTestRepair(t, "read")
	repair2.idSource = func() string { return "Dupe12345" }
	contentRaw, err := json.Marshal(map[string]any{
		"id":      "dupes",
		"object":  "chat.completion.chunk",
		"created": 1,
		"model":   "deepseek-v4-1-flash-1017",
		"choices": []any{map[string]any{
			"index": 0,
			"delta": map[string]any{"content": `<invoke name="read"><parameter name="a" string="true">1</parameter></invoke><invoke name="read"><parameter name="a" string="true">2</parameter></invoke>`},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := normalizeSSELineWithRepair([]byte("data: "+string(contentRaw)+"\n"), repair2); err != nil {
		t.Fatal(err)
	}
	finishRaw, err := json.Marshal(map[string]any{
		"id":      "dupes",
		"object":  "chat.completion.chunk",
		"created": 1,
		"model":   "deepseek-v4-1-flash-1017",
		"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	frames, err = normalizeSSELineWithRepair([]byte("data: "+string(finishRaw)+"\n"), repair2)
	if err != nil {
		t.Fatal(err)
	}
	ids = dsmlFrameToolCallIDs(t, frames[:len(frames)-1])
	if len(ids) != 2 || ids[0] == ids[1] {
		t.Fatalf("generated ids must be unique: %#v", ids)
	}
}

func dsmlFrameToolCallIDs(t *testing.T, frames [][]byte) []string {
	t.Helper()
	var ids []string
	for _, frame := range frames {
		var root struct {
			Choices []struct {
				Delta struct {
					ToolCalls []struct {
						ID string `json:"id"`
					} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if err := json.Unmarshal(bytesTrimSSE(frame), &root); err != nil {
			t.Fatalf("invalid SSE frame %q: %v", frame, err)
		}
		for _, choice := range root.Choices {
			for _, call := range choice.Delta.ToolCalls {
				ids = append(ids, call.ID)
			}
		}
	}
	return ids
}

func TestDSMLStreamFinishReasonLengthAndContentFilter(t *testing.T) {
	for _, reason := range []string{"length", "content_filter"} {
		t.Run(reason, func(t *testing.T) {
			repair := dsmlTestRepair(t, "read")
			rawContent, err := json.Marshal(map[string]any{
				"id":      "reasons",
				"object":  "chat.completion.chunk",
				"created": 1,
				"model":   "deepseek-v4-1-flash-1017",
				"choices": []any{map[string]any{
					"index":         0,
					"delta":         map[string]any{"content": `<invoke name="read"><parameter name="a" string="true">v</parameter></invoke>`},
					"finish_reason": nil,
				}},
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := normalizeSSELineWithRepair([]byte("data: "+string(rawContent)+"\n"), repair); err != nil {
				t.Fatal(err)
			}
			rawFinish, err := json.Marshal(map[string]any{
				"id":      "reasons",
				"object":  "chat.completion.chunk",
				"created": 1,
				"model":   "deepseek-v4-1-flash-1017",
				"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": reason}},
			})
			if err != nil {
				t.Fatal(err)
			}
			frames, err := normalizeSSELineWithRepair([]byte("data: "+string(rawFinish)+"\n"), repair)
			if err != nil {
				t.Fatal(err)
			}
			if len(frames) != 2 || !strings.Contains(string(frames[0]), `"tool_calls"`) || !strings.Contains(string(frames[1]), `"finish_reason":"`+reason+`"`) {
				t.Fatalf("finish reason %q was not preserved: %#v", reason, frames)
			}
		})
	}
}

func TestDSMLStreamTwoChoicesWithCalls(t *testing.T) {
	repair := dsmlTestRepair(t, "read", "write")
	raw, err := json.Marshal(map[string]any{
		"id":      "two-choices",
		"object":  "chat.completion.chunk",
		"created": 1,
		"model":   "deepseek-v4-1-flash-1017",
		"choices": []any{
			map[string]any{
				"index":         0,
				"delta":         map[string]any{"content": `<invoke name="read"><parameter name="a" string="true">1</parameter></invoke>`},
				"finish_reason": "stop",
			},
			map[string]any{
				"index":         1,
				"delta":         map[string]any{"content": `<invoke name="write"><parameter name="a" string="true">2</parameter></invoke>`},
				"finish_reason": "stop",
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	frames, err := normalizeSSELineWithRepair([]byte("data: "+string(raw)+"\n"), repair)
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) != 3 {
		t.Fatalf("frames = %d", len(frames))
	}
	for i, wantName := range []string{"read", "write"} {
		var root struct {
			Choices []struct {
				Index int `json:"index"`
				Delta struct {
					ToolCalls []struct {
						ID       string `json:"id"`
						Function struct {
							Name string `json:"name"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if err := json.Unmarshal(bytesTrimSSE(frames[i]), &root); err != nil {
			t.Fatal(err)
		}
		if len(root.Choices) != 1 || root.Choices[0].Index != i || len(root.Choices[0].Delta.ToolCalls) != 1 {
			t.Fatalf("call frame %d = %s", i, frames[i])
		}
		call := root.Choices[0].Delta.ToolCalls[0]
		if call.Function.Name != wantName || !regexp.MustCompile(`^[A-Za-z0-9]{9}$`).MatchString(call.ID) {
			t.Fatalf("call frame %d = %+v", i, call)
		}
	}
	var finish struct {
		Choices []struct {
			Index        int    `json:"index"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(bytesTrimSSE(frames[2]), &finish); err != nil {
		t.Fatal(err)
	}
	if len(finish.Choices) != 2 {
		t.Fatalf("finish frame = %s", frames[2])
	}
	for i, choice := range finish.Choices {
		if choice.Index != i || choice.FinishReason != "tool_calls" {
			t.Fatalf("finish choice %d = %+v", i, choice)
		}
	}
}

func TestDSMLRelayStreamIntegration(t *testing.T) {
	isolatedState(t)
	repair := dsmlTestRepair(t, "read")
	line := func(choice map[string]any) string {
		raw, err := json.Marshal(map[string]any{
			"id":      "integration",
			"object":  "chat.completion.chunk",
			"created": 1,
			"model":   "deepseek-v4-1-flash-1017",
			"choices": []any{choice},
		})
		if err != nil {
			t.Fatal(err)
		}
		return "data: " + string(raw) + "\n\n"
	}
	stream := line(map[string]any{
		"index":         0,
		"delta":         map[string]any{"content": `前<｜DSML｜invoke name="read"><｜DSML｜parameter name="a" string="true">v`},
		"finish_reason": nil,
	}) + line(map[string]any{
		"index":         0,
		"delta":         map[string]any{"content": `</｜DSML｜parameter></｜DSML｜invoke>后`},
		"finish_reason": nil,
	}) + line(map[string]any{
		"index":         0,
		"delta":         map[string]any{},
		"finish_reason": "stop",
	}) + `data: {"id":"integration","object":"chat.completion.chunk","created":1,"model":"deepseek-v4-1-flash-1017","choices":[],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}` + "\n\n" + "data: [DONE]\n\n"

	var emitted []byte
	hostCall = func(method string, payload any) (json.RawMessage, error) {
		switch method {
		case "host.stream.emit":
			emitted = append(emitted, payload.(map[string]any)["payload"].([]byte)...)
		case "host.stream.close":
		default:
			t.Fatalf("unexpected host call: %s", method)
		}
		return json.RawMessage(`{"ok":true}`), nil
	}
	req := rpcExecutorRequest{Model: "deepseek-v4-1-flash-1017", Stream: true, StreamID: "client"}
	trace := newRequestTrace(req)
	reader := &dsmlChunkedReader{data: []byte(stream), chunkSize: 7}
	relayStream(req, upstreamStreamResponse{StatusCode: http.StatusOK, StreamID: "client", reader: reader, cleanup: func() {}}, trace, repair, nil)

	text := string(emitted)
	if strings.Contains(text, "｜DSML｜") || strings.Contains(text, "</invoke>") || strings.Contains(text, "</parameter>") {
		t.Fatalf("stream leaked DSML markup: %s", text)
	}
	callPos := strings.Index(text, `"tool_calls"`)
	finishPos := strings.Index(text, `"finish_reason":"tool_calls"`)
	usagePos := strings.Index(text, `"usage"`)
	donePos := strings.Index(text, "data: [DONE]")
	if callPos < 0 || finishPos < 0 || usagePos < 0 || donePos < 0 || !(callPos < finishPos && finishPos < usagePos && usagePos < donePos) {
		t.Fatalf("frame order is wrong: call=%d finish=%d usage=%d done=%d\n%s", callPos, finishPos, usagePos, donePos, text)
	}
	if !strings.Contains(text, `"content":"前"`) || !strings.Contains(text, `"content":"后"`) {
		t.Fatalf("stream content was not preserved: %s", text)
	}
}

func dsmlSSELine(t *testing.T, content string, finish any) string {
	t.Helper()
	delta := map[string]any{}
	if content != "" {
		delta["content"] = content
	}
	raw, err := json.Marshal(map[string]any{
		"id":      "retry",
		"object":  "chat.completion.chunk",
		"created": 1,
		"model":   "deepseek-v4-1-flash-1017",
		"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return "data: " + string(raw) + "\n\n"
}

// dsmlHostBridge scripts the host stream callbacks so relayStream can open a
// second upstream attempt without any network access.
type dsmlHostBridge struct {
	t       *testing.T
	scripts []string
	queues  map[string][][]byte
	next    int
	emitted bytes.Buffer
	errors  []string
}

func newDSMLHostBridge(t *testing.T, scripts ...string) *dsmlHostBridge {
	t.Helper()
	bridge := &dsmlHostBridge{t: t, scripts: scripts, queues: map[string][][]byte{}}
	bridge.queues["stream-0"] = [][]byte{[]byte(scripts[0])}
	hostCall = bridge.call
	return bridge
}

func (b *dsmlHostBridge) call(method string, payload any) (json.RawMessage, error) {
	switch method {
	case "host.http.do_stream":
		index := b.next
		b.next++
		if index+1 >= len(b.scripts) {
			b.t.Fatalf("unexpected extra upstream stream")
		}
		id := fmt.Sprintf("stream-%d", index+1)
		b.queues[id] = [][]byte{[]byte(b.scripts[index+1])}
		return json.RawMessage(fmt.Sprintf(`{"status_code":200,"stream_id":%q}`, id)), nil
	case "host.http.stream_read":
		fields, _ := payload.(map[string]any)
		id, _ := fields["stream_id"].(string)
		queue := b.queues[id]
		if len(queue) == 0 {
			return json.RawMessage(`{"done":true}`), nil
		}
		chunk := queue[0]
		b.queues[id] = queue[1:]
		raw, _ := json.Marshal(map[string]any{"payload": chunk})
		return raw, nil
	case "host.http.stream_close", "host.stream.close":
		return json.RawMessage(`{}`), nil
	case "host.stream.emit":
		fields, _ := payload.(map[string]any)
		if frame, ok := fields["payload"].([]byte); ok {
			b.emitted.Write(frame)
		} else if message, ok := fields["error"].(string); ok {
			b.errors = append(b.errors, message)
		}
		return json.RawMessage(`{}`), nil
	}
	b.t.Fatalf("unexpected host call: %s", method)
	return nil, nil
}

func TestDSMLRelayRetriesOrphanTail(t *testing.T) {
	isolatedState(t)
	repair := dsmlTestRepair(t, "read")
	req := rpcExecutorRequest{Model: "deepseek-v4-1-flash-1017", Stream: true, StreamID: "client", HostCallbackID: "cb"}
	first := dsmlSSELine(t, "枚举收据/发票/报价 PDF 视图源码，确认未转义 `{!!`。 </|DSML|parameter>", nil) +
		dsmlSSELine(t, "</|DSML|invoke>", nil) +
		dsmlSSELine(t, "</|DSML|calls>", nil) +
		dsmlSSELine(t, "", "stop")
	second := dsmlSSELine(t, `<|DSML|calls><|DSML|invoke name="read"><|DSML|parameter name="path" string="true">/tmp/a</|DSML|parameter></|DSML|invoke></|DSML|calls>`, nil) +
		dsmlSSELine(t, "", "stop")
	bridge := newDSMLHostBridge(t, first, second)

	body := dsmlRequestBody(t, "read")
	retry := &streamRetry{
		request: upstreamRequest{URL: "https://api.mistral.ai/v1/chat/completions", HostCallbackID: "cb"},
		body:    body, config: &dsmlRepairConfig{Enabled: true, Models: []string{"deepseek-v4-1-flash-1017"}},
		model: "deepseek-v4-1-flash-1017",
	}
	trace := newRequestTrace(req)
	relayStream(req, upstreamStreamResponse{StatusCode: http.StatusOK, StreamID: "stream-0"}, trace, repair, retry)

	text := bridge.emitted.String()
	if bridge.next != 1 {
		t.Fatalf("upstream attempts = %d, want 1 retry", bridge.next)
	}
	if !strings.Contains(text, `"tool_calls"`) || !strings.Contains(text, `"finish_reason":"tool_calls"`) {
		t.Fatalf("retry did not recover a tool call: %s", text)
	}
	if strings.Contains(text, `"finish_reason":"stop"`) {
		t.Fatalf("orphan tail must not end the turn: %s", text)
	}
	if strings.Contains(text, "DSML") {
		t.Fatalf("recovered stream leaked DSML markup: %s", text)
	}
	if len(bridge.errors) != 0 {
		t.Fatalf("unexpected stream error: %v", bridge.errors)
	}
}

func TestDSMLRelayRetryExhaustedEndsWithError(t *testing.T) {
	isolatedState(t)
	repair := dsmlTestRepair(t, "read")
	req := rpcExecutorRequest{Model: "deepseek-v4-1-flash-1017", Stream: true, StreamID: "client", HostCallbackID: "cb"}
	orphan := func() string {
		return dsmlSSELine(t, "前缀 </|DSML|parameter>", nil) +
			dsmlSSELine(t, "</|DSML|invoke>", nil) +
			dsmlSSELine(t, "", "stop")
	}
	bridge := newDSMLHostBridge(t, orphan(), orphan())

	body := dsmlRequestBody(t, "read")
	retry := &streamRetry{
		request: upstreamRequest{URL: "https://api.mistral.ai/v1/chat/completions", HostCallbackID: "cb"},
		body:    body, config: &dsmlRepairConfig{Enabled: true, Models: []string{"deepseek-v4-1-flash-1017"}},
		model: "deepseek-v4-1-flash-1017",
	}
	trace := newRequestTrace(req)
	relayStream(req, upstreamStreamResponse{StatusCode: http.StatusOK, StreamID: "stream-0"}, trace, repair, retry)

	text := bridge.emitted.String()
	if bridge.next != 1 {
		t.Fatalf("upstream attempts = %d, want exactly one retry", bridge.next)
	}
	if strings.Contains(text, `"finish_reason":"stop"`) || strings.Contains(text, `"finish_reason":"tool_calls"`) {
		t.Fatalf("exhausted retry must not send a terminal finish frame: %s", text)
	}
	if len(bridge.errors) != 1 || bridge.errors[0] != dsmlUnrecoverableMessage {
		t.Fatalf("stream errors = %v", bridge.errors)
	}
}

func TestDSMLRelayRetriesTruncatedStream(t *testing.T) {
	isolatedState(t)
	repair := dsmlTestRepair(t, "read")
	req := rpcExecutorRequest{Model: "deepseek-v4-1-flash-1017", Stream: true, StreamID: "client", HostCallbackID: "cb"}
	// The first attempt ends without any finish_reason: the upstream closed mid-turn.
	first := dsmlSSELine(t, "前半", nil)
	second := dsmlSSELine(t, `<|DSML|invoke name="read"><|DSML|parameter name="path" string="true">/tmp/a</|DSML|parameter></|DSML|invoke>`, nil) +
		dsmlSSELine(t, "", "stop")
	bridge := newDSMLHostBridge(t, first, second)

	body := dsmlRequestBody(t, "read")
	retry := &streamRetry{
		request: upstreamRequest{URL: "https://api.mistral.ai/v1/chat/completions", HostCallbackID: "cb"},
		body:    body, config: &dsmlRepairConfig{Enabled: true, Models: []string{"deepseek-v4-1-flash-1017"}},
		model: "deepseek-v4-1-flash-1017",
	}
	trace := newRequestTrace(req)
	relayStream(req, upstreamStreamResponse{StatusCode: http.StatusOK, StreamID: "stream-0"}, trace, repair, retry)

	text := bridge.emitted.String()
	if bridge.next != 1 {
		t.Fatalf("upstream attempts = %d, want one retry", bridge.next)
	}
	if !strings.Contains(text, `"finish_reason":"tool_calls"`) || !strings.Contains(text, `"tool_calls"`) {
		t.Fatalf("truncated stream was not recovered: %s", text)
	}
	if strings.Contains(text, `"finish_reason":"stop"`) {
		t.Fatalf("truncated stream must not end the turn: %s", text)
	}
	if !strings.Contains(text, "前半") {
		t.Fatalf("text before the truncation was dropped: %s", text)
	}
	if len(bridge.errors) != 0 {
		t.Fatalf("unexpected stream error: %v", bridge.errors)
	}
}

type dsmlChunkedReader struct {
	data      []byte
	offset    int
	chunkSize int
}

func (r *dsmlChunkedReader) Read(p []byte) (int, error) {
	if r.offset >= len(r.data) {
		return 0, io.EOF
	}
	limit := len(p)
	if r.chunkSize > 0 && r.chunkSize < limit {
		limit = r.chunkSize
	}
	remaining := len(r.data) - r.offset
	if remaining < limit {
		limit = remaining
	}
	n := copy(p[:limit], r.data[r.offset:r.offset+limit])
	r.offset += n
	return n, nil
}

func (r *dsmlChunkedReader) Close() error {
	return nil
}
