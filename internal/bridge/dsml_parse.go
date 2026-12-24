package bridge

import (
	"encoding/json"
	"strings"
)

const (
	dsmlMaxTagBytes      = 8192
	dsmlMaxInvokeByte    = 256 * 1024
	dsmlMaxFallbackBytes = 256 * 1024
	dsmlMaxInvokeParams  = 128
)

type dsmlToolCall struct {
	Name      string
	Arguments string
}

type dsmlScanMode uint8

const (
	dsmlModeText dsmlScanMode = iota
	dsmlModeWrapper
	dsmlModeInvoke
	dsmlModeParameter
)

type codeGuardMode uint8

const (
	codeGuardNormal codeGuardMode = iota
	codeGuardFence
	codeGuardInline
)

// dsmlCodeGuard shields fenced and inline Markdown code from DSML parsing. It
// tracks delimiter runs by length only; all text bytes are emitted as soon as
// they arrive, so a pathological run cannot grow a buffer.
type dsmlCodeGuard struct {
	mode        codeGuardMode
	fenceChar   byte
	fenceLen    int
	inlineTicks int
	runChar     byte
	runLen      int
}

func (g *dsmlCodeGuard) inCode() bool {
	return g.mode != codeGuardNormal
}

func (g *dsmlCodeGuard) finishRun() {
	if g.runLen == 0 {
		return
	}
	if g.runChar == '`' {
		if g.runLen >= 3 {
			g.mode = codeGuardFence
			g.fenceChar = '`'
			g.fenceLen = g.runLen
		} else {
			g.mode = codeGuardInline
			g.inlineTicks = g.runLen
		}
	} else if g.runChar == '~' && g.runLen >= 3 {
		g.mode = codeGuardFence
		g.fenceChar = '~'
		g.fenceLen = g.runLen
	}
	g.runLen = 0
}

// consumeByte updates the Markdown state for one already-emitted byte.
func (g *dsmlCodeGuard) consumeByte(b byte) {
	switch g.mode {
	case codeGuardNormal:
		if g.runLen > 0 {
			if b == g.runChar {
				g.runLen++
				return
			}
			g.finishRun()
			g.consumeByte(b)
			return
		}
		if b == '`' || b == '~' {
			g.runChar = b
			g.runLen = 1
			return
		}
	case codeGuardFence:
		if b == g.fenceChar {
			g.runLen++
			return
		}
		closed := g.runLen >= g.fenceLen
		g.runLen = 0
		if closed {
			g.mode = codeGuardNormal
			g.consumeByte(b)
		}
	case codeGuardInline:
		if b == '`' {
			g.runLen++
			return
		}
		closed := g.runLen > 0 && g.runLen == g.inlineTicks
		g.runLen = 0
		if closed {
			g.mode = codeGuardNormal
			g.inlineTicks = 0
			g.consumeByte(b)
			return
		}
		if b == '\n' {
			g.mode = codeGuardNormal
			g.inlineTicks = 0
		}
	}
}

// resolvePending settles a delimiter run before a possible DSML "<".
func (g *dsmlCodeGuard) resolvePending() {
	switch g.mode {
	case codeGuardNormal:
		g.finishRun()
	case codeGuardFence:
		if g.runLen >= g.fenceLen {
			g.mode = codeGuardNormal
		}
		g.runLen = 0
	case codeGuardInline:
		if g.runLen == g.inlineTicks {
			g.mode = codeGuardNormal
			g.inlineTicks = 0
		}
		g.runLen = 0
	}
}

type dsmlParamState struct {
	name        string
	stringValue bool
	value       strings.Builder
}

type dsmlInvokeState struct {
	parent        dsmlScanMode
	name          string
	valid         bool
	params        []dsmlParamState
	currentParam  int
	paramNames    map[string]bool
	totalBytes    int
	fallbackStart int
}

type dsmlFieldScanner struct {
	guard        dsmlCodeGuard
	mode         dsmlScanMode
	invoke       *dsmlInvokeState
	allowedTools map[string]struct{}
	canRecover   bool
	// sawInvoke records a leaked invoke opening; orphanCloser records a closing
	// tag that arrived without its opening. Both are evidence that the model
	// meant to call a tool, so the relay can retry instead of ending the turn.
	sawInvoke    bool
	orphanCloser bool

	scanningTag          bool
	discardTag           bool
	tagBuf               []byte
	tagQuote             byte
	tagEscaped           bool
	fallback             []byte
	wrapperFallbackStart int
}

func newDSMLFieldScanner(allowedTools map[string]struct{}, canRecover bool) *dsmlFieldScanner {
	return &dsmlFieldScanner{
		mode:         dsmlModeText,
		allowedTools: allowedTools,
		canRecover:   canRecover,
	}
}

func isDSMLWhitespaceByte(b byte) bool {
	return b == ' ' || b == '\t' || b == '\r' || b == '\n'
}

func (fs *dsmlFieldScanner) currentParam() *dsmlParamState {
	if fs.invoke == nil || fs.mode != dsmlModeParameter || fs.invoke.currentParam < 0 || fs.invoke.currentParam >= len(fs.invoke.params) {
		return nil
	}
	return &fs.invoke.params[fs.invoke.currentParam]
}

func (fs *dsmlFieldScanner) appendParam(raw []byte) {
	param := fs.currentParam()
	if param == nil {
		return
	}
	invoke := fs.invoke
	if len(raw) == 0 {
		return
	}
	if invoke.totalBytes+len(raw) > dsmlMaxInvokeByte {
		invoke.valid = false
		return
	}
	param.value.Write(raw)
	invoke.totalBytes += len(raw)
}

func (fs *dsmlFieldScanner) appendFallback(raw []byte) {
	if len(raw) == 0 || len(fs.fallback) >= dsmlMaxFallbackBytes {
		return
	}
	if remaining := dsmlMaxFallbackBytes - len(fs.fallback); len(raw) > remaining {
		raw = raw[:remaining]
	}
	fs.fallback = append(fs.fallback, raw...)
}

func (fs *dsmlFieldScanner) truncateFallback(start int) {
	if start < 0 {
		start = 0
	}
	if start > len(fs.fallback) {
		start = len(fs.fallback)
	}
	fs.fallback = fs.fallback[:start]
}

func (fs *dsmlFieldScanner) startTag() {
	fs.scanningTag = true
	fs.discardTag = false
	fs.tagBuf = append(fs.tagBuf[:0], '<')
	fs.tagQuote = 0
	fs.tagEscaped = false
}

func (fs *dsmlFieldScanner) releaseLiteral(raw []byte, out *strings.Builder) {
	if len(raw) == 0 {
		return
	}
	switch fs.mode {
	case dsmlModeText:
		for _, b := range raw {
			out.WriteByte(b)
			fs.guard.consumeByte(b)
		}
	case dsmlModeParameter:
		fs.appendParam(raw)
		fs.appendFallback(raw)
	default:
		if fs.mode == dsmlModeInvoke && fs.invoke != nil {
			for _, b := range raw {
				if !isDSMLWhitespaceByte(b) {
					fs.invoke.valid = false
					break
				}
			}
		}
		fs.appendFallback(raw)
	}
}

func (fs *dsmlFieldScanner) startInvoke(tag dsmlTag) {
	fs.sawInvoke = true
	name := ""
	if tag.Attrs != nil {
		name = strings.TrimSpace(tag.Attrs["name"])
	}
	invoke := &dsmlInvokeState{
		parent:        fs.mode,
		name:          name,
		valid:         tag.Valid && name != "",
		currentParam:  -1,
		paramNames:    map[string]bool{},
		fallbackStart: len(fs.fallback),
	}
	fs.invoke = invoke
	fs.mode = dsmlModeInvoke
}

func (fs *dsmlFieldScanner) startParameter(tag dsmlTag) {
	invoke := fs.invoke
	if invoke == nil {
		return
	}
	if len(invoke.params) >= dsmlMaxInvokeParams {
		invoke.valid = false
		invoke.currentParam = -1
		if !tag.SelfClosing {
			fs.mode = dsmlModeParameter
		}
		return
	}
	if !tag.Valid {
		invoke.valid = false
	}
	name := ""
	if tag.Attrs != nil {
		name = tag.Attrs["name"]
	}
	if name == "" {
		invoke.valid = false
	}
	stringValue := true
	if raw, ok := tag.Attrs["string"]; ok {
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "", "true":
		case "false":
			stringValue = false
		default:
			invoke.valid = false
		}
	}
	invoke.params = append(invoke.params, dsmlParamState{name: name, stringValue: stringValue})
	invoke.currentParam = len(invoke.params) - 1
	if tag.SelfClosing {
		fs.closeParameter()
		return
	}
	fs.mode = dsmlModeParameter
}

func (fs *dsmlFieldScanner) closeParameter() {
	invoke := fs.invoke
	if invoke == nil {
		fs.mode = dsmlModeInvoke
		return
	}
	if invoke.currentParam < 0 || invoke.currentParam >= len(invoke.params) {
		invoke.valid = false
		fs.mode = dsmlModeInvoke
		return
	}
	param := &invoke.params[invoke.currentParam]
	if param.name == "" {
		invoke.valid = false
	} else if invoke.paramNames[param.name] {
		invoke.valid = false
	} else {
		invoke.paramNames[param.name] = true
	}
	invoke.currentParam = -1
	fs.mode = dsmlModeInvoke
}

func (fs *dsmlFieldScanner) abortInvoke() {
	invoke := fs.invoke
	if invoke == nil {
		fs.mode = dsmlModeText
		return
	}
	invoke.valid = false
	parent := invoke.parent
	fs.truncateFallback(invoke.fallbackStart)
	fs.invoke = nil
	fs.mode = parent
}

func (fs *dsmlFieldScanner) finishInvoke(calls *[]dsmlToolCall) {
	invoke := fs.invoke
	if invoke == nil {
		fs.mode = dsmlModeText
		return
	}
	if invoke.valid && fs.canRecover {
		if _, ok := fs.allowedTools[invoke.name]; ok {
			if arguments, valid := dsmlArguments(invoke); valid {
				*calls = append(*calls, dsmlToolCall{Name: invoke.name, Arguments: arguments})
			}
		}
	}
	parent := invoke.parent
	fs.truncateFallback(invoke.fallbackStart)
	fs.invoke = nil
	fs.mode = parent
}

func dsmlArguments(invoke *dsmlInvokeState) (string, bool) {
	if !invoke.valid {
		return "", false
	}
	arguments := make(map[string]json.RawMessage, len(invoke.params))
	seen := make(map[string]bool, len(invoke.params))
	for i := range invoke.params {
		param := &invoke.params[i]
		if param.name == "" || seen[param.name] {
			return "", false
		}
		seen[param.name] = true
		if param.stringValue {
			encoded, err := json.Marshal(param.value.String())
			if err != nil {
				return "", false
			}
			arguments[param.name] = encoded
			continue
		}
		trimmed := []byte(strings.TrimSpace(param.value.String()))
		if len(trimmed) == 0 || !json.Valid(trimmed) {
			return "", false
		}
		arguments[param.name] = json.RawMessage(trimmed)
	}
	encoded, err := json.Marshal(arguments)
	if err != nil {
		return "", false
	}
	return string(encoded), true
}

func (fs *dsmlFieldScanner) handleTag(tag dsmlTag, raw []byte, calls *[]dsmlToolCall) {
	if fs.mode == dsmlModeParameter {
		if tag.Closing {
			switch {
			case tag.Name == dsmlNameParameter:
				fs.closeParameter()
				return
			case tag.Name == dsmlNameInvoke:
				fs.abortInvoke()
				return
			case isDSMLWrapperName(tag.Name):
				parentWrapper := fs.invoke != nil && fs.invoke.parent == dsmlModeWrapper
				fs.abortInvoke()
				if parentWrapper {
					fs.truncateFallback(fs.wrapperFallbackStart)
				}
				fs.mode = dsmlModeText
				return
			}
		}
		fs.appendParam(raw)
		fs.appendFallback(raw)
		return
	}
	if fs.mode == dsmlModeText {
		if tag.Closing {
			fs.orphanCloser = true
			return
		}
		switch tag.Name {
		case dsmlNameToolCalls, dsmlNameFunctionCalls, dsmlNameCalls:
			if tag.SelfClosing {
				return
			}
			fs.wrapperFallbackStart = len(fs.fallback)
			fs.mode = dsmlModeWrapper
		case dsmlNameInvoke:
			fs.startInvoke(tag)
			if tag.SelfClosing {
				fs.finishInvoke(calls)
			}
		}
		return
	}
	if fs.mode == dsmlModeWrapper {
		if tag.Closing {
			if isDSMLWrapperName(tag.Name) {
				fs.truncateFallback(fs.wrapperFallbackStart)
				fs.mode = dsmlModeText
			}
			return
		}
		if tag.Name == dsmlNameInvoke {
			fs.startInvoke(tag)
			if tag.SelfClosing {
				fs.finishInvoke(calls)
			}
		}
		return
	}
	if fs.mode == dsmlModeInvoke {
		if tag.Closing {
			switch {
			case tag.Name == dsmlNameInvoke:
				fs.finishInvoke(calls)
			case tag.Name == dsmlNameParameter:
				if fs.invoke != nil {
					fs.invoke.valid = false
				}
			case isDSMLWrapperName(tag.Name):
				if fs.invoke != nil && fs.invoke.parent == dsmlModeWrapper {
					fs.abortInvoke()
					fs.truncateFallback(fs.wrapperFallbackStart)
					fs.mode = dsmlModeText
				}
			}
			return
		}
		switch tag.Name {
		case dsmlNameParameter:
			fs.startParameter(tag)
		case dsmlNameInvoke, dsmlNameToolCalls, dsmlNameFunctionCalls, dsmlNameCalls:
			if fs.invoke != nil {
				fs.invoke.valid = false
			}
		}
	}
}

func (fs *dsmlFieldScanner) releaseTag(out *strings.Builder) {
	raw := fs.tagBuf
	fs.scanningTag = false
	fs.tagQuote = 0
	fs.tagEscaped = false
	if len(raw) > 1 && raw[len(raw)-1] == '<' {
		fs.releaseLiteral(raw[:len(raw)-1], out)
		fs.tagBuf = append(fs.tagBuf[:0], '<')
		fs.scanningTag = true
		return
	}
	fs.releaseLiteral(raw, out)
	fs.tagBuf = fs.tagBuf[:0]
}

func (fs *dsmlFieldScanner) appendTagByte(b byte, out *strings.Builder, calls *[]dsmlToolCall) {
	if fs.discardTag {
		if fs.tagQuote != 0 {
			if fs.tagEscaped {
				fs.tagEscaped = false
			} else if b == '\\' {
				fs.tagEscaped = true
			} else if b == fs.tagQuote {
				fs.tagQuote = 0
			}
		} else if b == '"' || b == '\'' {
			fs.tagQuote = b
		} else if b == '>' {
			fs.discardTag = false
		}
		return
	}
	if b == '<' && fs.tagQuote == 0 {
		raw := fs.tagBuf
		fs.scanningTag = false
		fs.tagBuf = fs.tagBuf[:0]
		fs.tagQuote = 0
		fs.tagEscaped = false
		// Inside a parameter value a literal "<" prefix is content (for
		// example DSML shown in code). Elsewhere it is a malformed tag
		// candidate; drop it rather than leaking a partial DSML opening.
		if fs.mode == dsmlModeParameter {
			fs.releaseLiteral(raw, out)
		}
		fs.startTag()
		return
	}
	fs.tagBuf = append(fs.tagBuf, b)
	complete := false
	if fs.tagQuote != 0 {
		if fs.tagEscaped {
			fs.tagEscaped = false
		} else if b == '\\' {
			fs.tagEscaped = true
		} else if b == fs.tagQuote {
			fs.tagQuote = 0
		}
	} else if b == '"' || b == '\'' {
		fs.tagQuote = b
	} else if b == '>' {
		complete = true
	}
	if complete {
		raw := fs.tagBuf
		fs.scanningTag = false
		fs.tagBuf = fs.tagBuf[:0]
		fs.tagQuote = 0
		fs.tagEscaped = false
		if tag, recognized := parseDSMLTag(raw); recognized {
			fs.handleTag(tag, raw, calls)
		} else {
			fs.releaseLiteral(raw, out)
		}
		return
	}
	if len(fs.tagBuf) > dsmlMaxTagBytes {
		// Drop an overlong potential tag instead of growing an unbounded buffer.
		// If one is active, abandon the enclosing invoke so the truncated tag
		// cannot yield a call with silently missing parameters.
		if fs.invoke != nil {
			fs.invoke.valid = false
		}
		fs.scanningTag = false
		fs.discardTag = true
		fs.tagBuf = fs.tagBuf[:0]
		return
	}
	if !dsmlTagPrefixPossible(fs.tagBuf) {
		fs.releaseTag(out)
	}
}

func (fs *dsmlFieldScanner) feed(text string) (string, []dsmlToolCall) {
	var out strings.Builder
	var calls []dsmlToolCall
	for i := 0; i < len(text); i++ {
		b := text[i]
		if fs.discardTag {
			fs.appendTagByte(b, &out, &calls)
			continue
		}
		if fs.scanningTag {
			fs.appendTagByte(b, &out, &calls)
			continue
		}
		if fs.mode == dsmlModeText {
			if b == '<' {
				fs.guard.resolvePending()
				if fs.guard.inCode() {
					out.WriteByte(b)
					fs.guard.consumeByte(b)
					continue
				}
				fs.startTag()
				continue
			}
			out.WriteByte(b)
			fs.guard.consumeByte(b)
			continue
		}
		if b == '<' {
			fs.startTag()
			continue
		}
		if fs.mode == dsmlModeParameter {
			fs.appendParam([]byte{b})
		}
		if fs.mode == dsmlModeInvoke && fs.invoke != nil && !isDSMLWhitespaceByte(b) {
			fs.invoke.valid = false
		}
		fs.appendFallback([]byte{b})
	}
	return out.String(), calls
}

func (fs *dsmlFieldScanner) finish() string {
	raw := fs.finishRaw()
	if raw == "" {
		return ""
	}
	return sanitizeDSMLFallback(raw)
}

func (fs *dsmlFieldScanner) finishRaw() string {
	if fs.scanningTag || fs.discardTag {
		fs.scanningTag = false
		fs.discardTag = false
		fs.tagBuf = fs.tagBuf[:0]
		fs.tagQuote = 0
		fs.tagEscaped = false
	}
	fs.guard.resolvePending()
	text := ""
	if fs.mode != dsmlModeText {
		text = string(fs.fallback)
	}
	fs.fallback = nil
	return text
}

// sanitizeDSMLFallback removes recognizable DSML structure from the text of
// an unfinished block. Re-scanning is bounded; each pass can only expose
// another literal tag layer.
func sanitizeDSMLFallback(text string) string {
	for pass := 0; pass < 4; pass++ {
		scanner := newDSMLFieldScanner(nil, false)
		out, _ := scanner.feed(text)
		cleaned := out + scanner.finishRaw()
		if cleaned == text {
			return cleaned
		}
		text = cleaned
	}
	return text
}
