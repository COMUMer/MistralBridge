package bridge

import (
	"bytes"
	"strings"
)

const (
	dsmlNameToolCalls     = "tool_calls"
	dsmlNameFunctionCalls = "function_calls"
	dsmlNameCalls         = "calls"
	dsmlNameInvoke        = "invoke"
	dsmlNameParameter     = "parameter"
)

var dsmlTagNames = map[string]struct{}{
	dsmlNameToolCalls:     {},
	dsmlNameFunctionCalls: {},
	dsmlNameCalls:         {},
	dsmlNameInvoke:        {},
	dsmlNameParameter:     {},
}

var fullwidthDSMLBar = []byte("\xef\xbd\x9c") // U+FF5C FULLWIDTH VERTICAL LINE

type dsmlTag struct {
	Name        string
	Closing     bool
	SelfClosing bool
	Attrs       map[string]string
	Valid       bool
}

func isDSMLWrapperName(name string) bool {
	return name == dsmlNameToolCalls || name == dsmlNameFunctionCalls || name == dsmlNameCalls
}

func isTagSpace(b byte) bool {
	return b == ' ' || b == '\t'
}

func isTagNameChar(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_'
}

func lowerASCII(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}

func skipTagSpace(buf []byte, i int) int {
	for i < len(buf) && isTagSpace(buf[i]) {
		i++
	}
	return i
}

// dsmlBarAt reports whether i starts a DSML bar. State 0 means no bar, 1 means a
// complete bar, and 2 means the buffer ends in a partial fullwidth UTF-8 bar.
func dsmlBarAt(buf []byte, i int) (next int, state int) {
	if i >= len(buf) {
		return i, 2
	}
	if buf[i] == '|' {
		return i + 1, 1
	}
	rest := buf[i:]
	if bytes.HasPrefix(rest, fullwidthDSMLBar) {
		return i + len(fullwidthDSMLBar), 1
	}
	if bytes.HasPrefix(fullwidthDSMLBar, rest) {
		return i, 2
	}
	return i, 0
}

// dsmlBarsPrefix consumes one or two bars. State has the same meaning as
// dsmlBarAt; a count above two is invalid.
func dsmlBarsPrefix(buf []byte, i int) (next, count, state int) {
	count = 0
	for {
		if i >= len(buf) {
			if count == 0 {
				return i, 0, 0
			}
			return i, count, 2
		}
		n, s := dsmlBarAt(buf, i)
		if s == 0 {
			if count == 0 {
				return i, 0, 0
			}
			return i, count, 1
		}
		if s == 2 {
			if count == 0 {
				return i, 0, 2
			}
			return i, count, 2
		}
		count++
		if count > 2 {
			return i, count, 0
		}
		i = n
	}
}

func dsmlNamePrefixPossible(buf []byte, i int) bool {
	if i >= len(buf) {
		return true
	}
	start := i
	for i < len(buf) && isTagNameChar(buf[i]) {
		i++
	}
	token := strings.ToLower(string(buf[start:i]))
	if i == len(buf) {
		if token == "" {
			return true
		}
		for name := range dsmlTagNames {
			if strings.HasPrefix(name, token) {
				return true
			}
		}
		return false
	}
	if _, ok := dsmlTagNames[token]; !ok {
		return false
	}
	// An opening tag may have attributes after whitespace; a closing tag only
	// permits whitespace. Either way, immediately following name characters are
	// not a valid delimiter.
	return isTagSpace(buf[i]) || buf[i] == '>' || buf[i] == '/'
}

// dsmlTagPrefixPossible rejects ordinary text early while allowing incomplete
// DSML tags to span input chunks.
func dsmlTagPrefixPossible(buf []byte) bool {
	if len(buf) == 0 || buf[0] != '<' {
		return false
	}
	i := skipTagSpace(buf, 1)
	if i >= len(buf) {
		return true
	}
	if buf[i] == '/' {
		i++
		i = skipTagSpace(buf, i)
		if i >= len(buf) {
			return true
		}
	}
	if i < len(buf) {
		if _, state := dsmlBarAt(buf, i); state != 0 {
			var count int
			i, count, state = dsmlBarsPrefix(buf, i)
			if state == 2 {
				return true
			}
			if state != 1 || count < 1 || count > 2 {
				return false
			}
			i = skipTagSpace(buf, i)
			if i >= len(buf) {
				return true
			}
			for _, want := range []byte("dsml") {
				if i >= len(buf) {
					return true
				}
				if lowerASCII(buf[i]) != want {
					return false
				}
				i++
			}
			i = skipTagSpace(buf, i)
			if i >= len(buf) {
				return true
			}
			if _, state := dsmlBarAt(buf, i); state == 0 {
				return false
			}
			i, count, state = dsmlBarsPrefix(buf, i)
			if state == 2 {
				return true
			}
			if state != 1 || count < 1 || count > 2 {
				return false
			}
			i = skipTagSpace(buf, i)
			if i >= len(buf) {
				return true
			}
			return dsmlNamePrefixPossible(buf, i)
		}
	}
	return dsmlNamePrefixPossible(buf, i)
}

func dsmlTakeBars(buf []byte, i int) (next, count int, ok bool) {
	for count < 2 {
		n, state := dsmlBarAt(buf, i)
		if state != 1 {
			return i, count, count > 0
		}
		count++
		i = n
	}
	if i < len(buf) {
		if _, state := dsmlBarAt(buf, i); state != 0 {
			return i, count, false
		}
	}
	return i, count, true
}

func parseTagAttrs(raw []byte, start, end int) (map[string]string, bool) {
	attrs := map[string]string{}
	valid := true
	i := start
	for {
		i = skipTagSpace(raw, i)
		if i >= end {
			return attrs, valid
		}
		if raw[i] == '/' {
			valid = false
			i++
			continue
		}
		attrStart := i
		for i < end && (isTagNameChar(raw[i]) || raw[i] == '-' || raw[i] == ':') {
			i++
		}
		if attrStart == i {
			valid = false
			i++
			continue
		}
		name := strings.ToLower(string(raw[attrStart:i]))
		if _, exists := attrs[name]; exists {
			valid = false
		}
		i = skipTagSpace(raw, i)
		if i >= end || raw[i] != '=' {
			valid = false
			continue
		}
		i++
		i = skipTagSpace(raw, i)
		if i >= end || (raw[i] != '"' && raw[i] != '\'') {
			valid = false
			continue
		}
		quote := raw[i]
		i++
		var value strings.Builder
		closed := false
		for i < end {
			if raw[i] == '\\' && i+1 < end {
				value.WriteByte(raw[i+1])
				i += 2
				continue
			}
			if raw[i] == quote {
				i++
				closed = true
				break
			}
			value.WriteByte(raw[i])
			i++
		}
		if !closed {
			valid = false
		}
		attrs[name] = value.String()
	}
}

func parseDSMLTag(raw []byte) (dsmlTag, bool) {
	if len(raw) < 3 || raw[0] != '<' || raw[len(raw)-1] != '>' {
		return dsmlTag{}, false
	}
	end := len(raw) - 1
	i := skipTagSpace(raw, 1)
	closing := false
	if i < end && raw[i] == '/' {
		closing = true
		i++
		i = skipTagSpace(raw, i)
	}
	if i < end {
		if _, state := dsmlBarAt(raw, i); state != 0 {
			next, count, ok := dsmlTakeBars(raw, i)
			if !ok || count < 1 || count > 2 {
				return dsmlTag{}, false
			}
			i = skipTagSpace(raw, next)
			for _, want := range []byte("dsml") {
				if i >= end || lowerASCII(raw[i]) != want {
					return dsmlTag{}, false
				}
				i++
			}
			i = skipTagSpace(raw, i)
			if i >= end {
				return dsmlTag{}, false
			}
			next, count, ok = dsmlTakeBars(raw, i)
			if !ok || count < 1 || count > 2 {
				return dsmlTag{}, false
			}
			i = skipTagSpace(raw, next)
		}
	}
	nameStart := i
	for i < end && isTagNameChar(raw[i]) {
		i++
	}
	if nameStart == i {
		return dsmlTag{}, false
	}
	name := strings.ToLower(string(raw[nameStart:i]))
	if _, ok := dsmlTagNames[name]; !ok {
		return dsmlTag{}, false
	}
	tag := dsmlTag{Name: name, Closing: closing, Valid: true}
	if closing {
		i = skipTagSpace(raw, i)
		tag.Valid = i == end
		return tag, true
	}
	attrEnd := end
	last := end - 1
	for last >= i && isTagSpace(raw[last]) {
		last--
	}
	if last >= i && raw[last] == '/' {
		tag.SelfClosing = true
		attrEnd = last
	}
	attrs, valid := parseTagAttrs(raw, i, attrEnd)
	tag.Attrs = attrs
	tag.Valid = valid
	return tag, true
}
