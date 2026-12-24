package bridge

import (
	"bytes"
	"encoding/json"
	"sort"
	"strconv"
)

const (
	dsmlMaxRecoveredCalls = 64
	dsmlMaxPendingBytes   = 512 * 1024
)

var dsmlResponseFields = []string{"content", "reasoning_content", "reasoning"}

type dsmlFieldFlush struct {
	name string
	text string
}

type dsmlFieldEvent struct {
	name   string
	input  string
	output string
}

type dsmlChoiceState struct {
	fields       map[string]*dsmlFieldScanner
	pending      []dsmlToolCall
	pendingBytes int
	native       bool
	finished     bool
	sawInvoke    bool
	orphanCloser bool
}

type dsmlReadyCalls struct {
	calls        []dsmlToolCall
	native       bool
	flushed      []dsmlFieldFlush
	sawInvoke    bool
	orphanCloser bool
}

type dsmlStreamRepair struct {
	allowedTools map[string]struct{}
	canRecover   bool
	choices      map[int]*dsmlChoiceState
	usedIDs      map[string]struct{}
	envelope     map[string]json.RawMessage
	idSource     func() string
	// retryPending asks the relay for one more upstream attempt because the
	// model leaked DSML evidence without leaving a recoverable call.
	retryPending bool
}

func newDSMLStreamRepair(config *dsmlRepairConfig, upstreamModel string, requestBody []byte) *dsmlStreamRepair {
	if !dsmlRepairEnabled(config, upstreamModel) {
		return nil
	}
	tools, canRecover := dsmlAllowedTools(requestBody)
	return &dsmlStreamRepair{
		allowedTools: tools,
		canRecover:   canRecover,
		choices:      map[int]*dsmlChoiceState{},
		usedIDs:      map[string]struct{}{},
		envelope:     map[string]json.RawMessage{},
		idSource:     newMistralToolCallID,
	}
}

func (r *dsmlStreamRepair) choiceState(index int) *dsmlChoiceState {
	state := r.choices[index]
	if state == nil {
		state = &dsmlChoiceState{fields: map[string]*dsmlFieldScanner{}}
		r.choices[index] = state
	}
	return state
}

func (r *dsmlStreamRepair) fieldScanner(state *dsmlChoiceState, name string) *dsmlFieldScanner {
	if state.fields == nil {
		state.fields = map[string]*dsmlFieldScanner{}
	}
	scanner := state.fields[name]
	if scanner == nil {
		scanner = newDSMLFieldScanner(r.allowedTools, r.canRecover)
		state.fields[name] = scanner
	}
	return scanner
}

func (r *dsmlStreamRepair) addCalls(state *dsmlChoiceState, calls []dsmlToolCall) {
	for _, call := range calls {
		if len(state.pending) >= dsmlMaxRecoveredCalls || state.pendingBytes+len(call.Arguments) > dsmlMaxPendingBytes {
			continue
		}
		state.pending = append(state.pending, call)
		state.pendingBytes += len(call.Arguments)
	}
}

func (r *dsmlStreamRepair) finishState(state *dsmlChoiceState) dsmlReadyCalls {
	var ready dsmlReadyCalls
	if state.fields != nil {
		for _, name := range dsmlResponseFields {
			scanner := state.fields[name]
			if scanner == nil {
				continue
			}
			if text := scanner.finish(); text != "" {
				ready.flushed = append(ready.flushed, dsmlFieldFlush{name: name, text: text})
			}
		}
	}
	state.fields = nil
	ready.native = state.native
	ready.sawInvoke = state.sawInvoke
	ready.orphanCloser = state.orphanCloser
	if !state.native && len(state.pending) > 0 {
		ready.calls = state.pending
	}
	state.pending = nil
	state.pendingBytes = 0
	state.finished = true
	return ready
}

func (r *dsmlStreamRepair) processFields(state *dsmlChoiceState, delta map[string]json.RawMessage) []dsmlFieldEvent {
	if delta == nil {
		return nil
	}
	var results []dsmlFieldEvent
	for _, name := range dsmlResponseFields {
		raw, ok := delta[name]
		if !ok {
			continue
		}
		input, ok := dsmlJSONString(raw)
		if !ok {
			continue
		}
		result := dsmlFieldEvent{name: name, input: input, output: input}
		if input != "" {
			scanner := r.fieldScanner(state, name)
			output, calls := scanner.feed(input)
			result.output = output
			r.addCalls(state, calls)
			if scanner.sawInvoke {
				state.sawInvoke = true
			}
			if scanner.orphanCloser {
				state.orphanCloser = true
			}
		}
		results = append(results, result)
	}
	return results
}

func dsmlJSONString(raw json.RawMessage) (string, bool) {
	var value string
	if len(raw) == 0 || json.Unmarshal(raw, &value) != nil {
		return "", false
	}
	return value, true
}

func dsmlChoiceIndex(choice map[string]json.RawMessage, fallback int) int {
	if raw, ok := choice["index"]; ok {
		var index int
		if json.Unmarshal(raw, &index) == nil {
			return index
		}
	}
	return fallback
}

func dsmlHasNativeToolCalls(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return false
	}
	var calls []json.RawMessage
	if json.Unmarshal(trimmed, &calls) == nil {
		return len(calls) > 0
	}
	return true
}

func dsmlFinishReason(choice map[string]json.RawMessage) (string, bool) {
	raw, ok := choice["finish_reason"]
	if !ok {
		return "", false
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", false
	}
	var reason string
	if json.Unmarshal(trimmed, &reason) != nil {
		return "", false
	}
	return reason, true
}

func (r *dsmlStreamRepair) cacheEnvelope(root map[string]json.RawMessage) {
	if r.envelope == nil {
		r.envelope = map[string]json.RawMessage{}
	}
	for key, value := range root {
		if key == "choices" || key == "usage" {
			continue
		}
		r.envelope[key] = append(json.RawMessage(nil), value...)
	}
}

func (r *dsmlStreamRepair) makeFrame(choiceIndex int, fieldName, text string) []byte {
	delta := map[string]json.RawMessage{}
	if fieldName != "" {
		encoded, err := json.Marshal(text)
		if err != nil {
			return nil
		}
		delta[fieldName] = encoded
	}
	return r.makeDeltaFrame(choiceIndex, delta)
}

func (r *dsmlStreamRepair) makeDeltaFrame(choiceIndex int, delta map[string]json.RawMessage) []byte {
	base := make(map[string]json.RawMessage, len(r.envelope)+1)
	for key, value := range r.envelope {
		base[key] = append(json.RawMessage(nil), value...)
	}
	if _, ok := base["object"]; !ok {
		base["object"] = json.RawMessage(`"chat.completion.chunk"`)
	}
	deltaRaw, err := json.Marshal(delta)
	if err != nil {
		return nil
	}
	choice := map[string]json.RawMessage{
		"index":         json.RawMessage(strconv.Itoa(choiceIndex)),
		"delta":         deltaRaw,
		"finish_reason": json.RawMessage("null"),
	}
	choicesRaw, err := json.Marshal([]map[string]json.RawMessage{choice})
	if err != nil {
		return nil
	}
	base["choices"] = choicesRaw
	encoded, err := json.Marshal(base)
	if err != nil {
		return nil
	}
	frame := make([]byte, 0, len(encoded)+9)
	frame = append(frame, "data: "...)
	frame = append(frame, encoded...)
	frame = append(frame, '\n', '\n')
	return frame
}

func validMistralToolCallID(value string) bool {
	if len(value) != 9 {
		return false
	}
	for i := 0; i < len(value); i++ {
		b := value[i]
		if b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' {
			continue
		}
		return false
	}
	return true
}

func (r *dsmlStreamRepair) nextToolCallID() string {
	for attempt := 0; attempt < 32; attempt++ {
		id := ""
		// The source is consulted once per generated call. A collision with a
		// native or earlier generated ID falls back to fresh random IDs.
		if attempt == 0 && r.idSource != nil {
			id = r.idSource()
		}
		if !validMistralToolCallID(id) {
			id = newMistralToolCallID()
		}
		if _, exists := r.usedIDs[id]; exists {
			continue
		}
		r.usedIDs[id] = struct{}{}
		return id
	}
	return ""
}

func (r *dsmlStreamRepair) reserveNativeToolCallIDs(raw json.RawMessage) {
	var calls []struct {
		ID string `json:"id"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &calls) != nil {
		return
	}
	for _, call := range calls {
		if call.ID != "" {
			r.usedIDs[call.ID] = struct{}{}
		}
	}
}

type dsmlStreamToolCall struct {
	Index    int                `json:"index"`
	ID       string             `json:"id"`
	Type     string             `json:"type"`
	Function dsmlStreamFunction `json:"function"`
}

type dsmlStreamFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

func (r *dsmlStreamRepair) callFrames(choiceIndex int, calls []dsmlToolCall) [][]byte {
	frames := make([][]byte, 0, len(calls))
	for i, call := range calls {
		id := r.nextToolCallID()
		if id == "" {
			continue
		}
		encoded, err := json.Marshal([]dsmlStreamToolCall{{
			Index:    i,
			ID:       id,
			Type:     "function",
			Function: dsmlStreamFunction{Name: call.Name, Arguments: call.Arguments},
		}})
		if err != nil {
			continue
		}
		frame := r.makeDeltaFrame(choiceIndex, map[string]json.RawMessage{"tool_calls": encoded})
		if len(frame) > 0 {
			frames = append(frames, frame)
		}
	}
	return frames
}

func (r *dsmlStreamRepair) textFrames(choiceIndex int, flush []dsmlFieldFlush, results []dsmlFieldEvent) [][]byte {
	combined := map[string]string{}
	for _, item := range results {
		if item.output != "" {
			combined[item.name] += item.output
		}
	}
	// A fallback buffer can only exist for a block that opened after any text
	// produced in the current event, so it follows that event's output.
	for _, item := range flush {
		if item.text != "" {
			combined[item.name] += item.text
		}
	}
	var frames [][]byte
	for _, name := range dsmlResponseFields {
		if text := combined[name]; text != "" {
			if frame := r.makeFrame(choiceIndex, name, text); len(frame) > 0 {
				frames = append(frames, frame)
			}
		}
	}
	return frames
}

func setCleanedFieldValues(delta map[string]json.RawMessage, results []dsmlFieldEvent) error {
	if delta == nil {
		return nil
	}
	for _, item := range results {
		if item.output == item.input {
			continue
		}
		if item.output == "" {
			delete(delta, item.name)
			continue
		}
		encoded, err := json.Marshal(item.output)
		if err != nil {
			return err
		}
		delta[item.name] = encoded
	}
	return nil
}

func removeFieldValues(delta map[string]json.RawMessage, results []dsmlFieldEvent) {
	if delta == nil {
		return
	}
	for _, item := range results {
		delete(delta, item.name)
	}
}

func (r *dsmlStreamRepair) ProcessRoot(root map[string]json.RawMessage) ([][]byte, error) {
	r.cacheEnvelope(root)
	rawChoices, ok := root["choices"]
	if !ok {
		return nil, nil
	}
	var choices []json.RawMessage
	if err := json.Unmarshal(rawChoices, &choices); err != nil {
		return nil, err
	}
	// Reserve native IDs before any recovered call can be emitted in this
	// event, including native calls in a sibling choice.
	for _, rawChoice := range choices {
		var choice map[string]json.RawMessage
		if json.Unmarshal(rawChoice, &choice) != nil || choice == nil {
			continue
		}
		rawDelta, ok := choice["delta"]
		if !ok {
			continue
		}
		var delta map[string]json.RawMessage
		if json.Unmarshal(rawDelta, &delta) != nil || delta == nil {
			continue
		}
		r.reserveNativeToolCallIDs(delta["tool_calls"])
	}
	var extras [][]byte
	for pos, rawChoice := range choices {
		var choice map[string]json.RawMessage
		if json.Unmarshal(rawChoice, &choice) != nil || choice == nil {
			continue
		}
		index := dsmlChoiceIndex(choice, pos)
		state := r.choiceState(index)
		if state.finished {
			continue
		}
		var delta map[string]json.RawMessage
		if rawDelta, exists := choice["delta"]; exists {
			if json.Unmarshal(rawDelta, &delta) != nil {
				delta = nil
			}
		}
		if delta != nil && dsmlHasNativeToolCalls(delta["tool_calls"]) {
			state.native = true
		}
		results := r.processFields(state, delta)
		finishReason, finishing := dsmlFinishReason(choice)
		if !finishing {
			if err := setCleanedFieldValues(delta, results); err != nil {
				return nil, err
			}
			if delta != nil {
				encoded, err := json.Marshal(delta)
				if err != nil {
					return nil, err
				}
				choice["delta"] = encoded
			}
			encoded, err := json.Marshal(choice)
			if err != nil {
				return nil, err
			}
			choices[pos] = encoded
			continue
		}

		ready := r.finishState(state)
		callFrames := r.callFrames(index, ready.calls)
		if len(callFrames) > 0 || len(ready.flushed) > 0 {
			removeFieldValues(delta, results)
			extras = append(extras, r.textFrames(index, ready.flushed, results)...)
		} else if err := setCleanedFieldValues(delta, results); err != nil {
			return nil, err
		}
		extras = append(extras, callFrames...)
		if (ready.native || len(callFrames) > 0) && (finishReason == "stop" || finishReason == "") {
			choice["finish_reason"] = json.RawMessage(`"tool_calls"`)
		}
		// A stop after leaked DSML evidence is not a real stop: the model meant
		// to call a tool but the call did not survive. Ask the relay to retry.
		if !ready.native && len(callFrames) == 0 && (ready.sawInvoke || ready.orphanCloser) &&
			(finishReason == "stop" || finishReason == "") {
			r.retryPending = true
		}
		if delta != nil {
			encoded, err := json.Marshal(delta)
			if err != nil {
				return nil, err
			}
			choice["delta"] = encoded
		}
		encoded, err := json.Marshal(choice)
		if err != nil {
			return nil, err
		}
		choices[pos] = encoded
	}
	encodedChoices, err := json.Marshal(choices)
	if err != nil {
		return nil, err
	}
	root["choices"] = encodedChoices
	return extras, nil
}

func (r *dsmlStreamRepair) FinishAll() [][]byte {
	indexes := make([]int, 0, len(r.choices))
	for index := range r.choices {
		indexes = append(indexes, index)
	}
	sort.Ints(indexes)
	var frames [][]byte
	for _, index := range indexes {
		state := r.choices[index]
		if state.finished {
			continue
		}
		ready := r.finishState(state)
		if !ready.native && len(ready.calls) == 0 && (ready.sawInvoke || ready.orphanCloser) {
			r.retryPending = true
		}
		frames = append(frames, r.textFrames(index, ready.flushed, nil)...)
		frames = append(frames, r.callFrames(index, ready.calls)...)
	}
	return frames
}

// takeRetryPending reports whether the last finish decision asked for a retry,
// clearing the flag so one decision triggers one retry.
func (r *dsmlStreamRepair) takeRetryPending() bool {
	if r == nil || !r.retryPending {
		return false
	}
	r.retryPending = false
	return true
}

// normalizeSSELineWithRepair is the streaming counterpart used by relayStream.
// It preserves non-data frames and returns any synthetic frames before the
// original data frame.
func normalizeSSELineWithRepair(line []byte, repair *dsmlStreamRepair) ([][]byte, error) {
	trimmed := bytes.TrimSuffix(line, []byte("\n"))
	trimmed = bytes.TrimSuffix(trimmed, []byte("\r"))
	if !bytes.HasPrefix(trimmed, []byte("data:")) {
		return [][]byte{line}, nil
	}
	data := bytes.TrimSpace(trimmed[len("data:"):])
	if len(data) == 0 {
		return [][]byte{line}, nil
	}
	if bytes.Equal(data, []byte("[DONE]")) {
		if repair == nil {
			return [][]byte{line}, nil
		}
		frames := repair.FinishAll()
		return append(frames, line), nil
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(data, &root); err != nil {
		return nil, err
	}
	if err := normalizeChoices(root, true); err != nil {
		return nil, err
	}
	var extras [][]byte
	if repair != nil {
		var err error
		extras, err = repair.ProcessRoot(root)
		if err != nil {
			return nil, err
		}
	}
	encoded, err := json.Marshal(root)
	if err != nil {
		return nil, err
	}
	primary := append(append([]byte("data: "), encoded...), '\n')
	frames := make([][]byte, 0, len(extras)+1)
	frames = append(frames, extras...)
	frames = append(frames, primary)
	return frames, nil
}
