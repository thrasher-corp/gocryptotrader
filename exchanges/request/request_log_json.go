package request

import (
	"bytes"
	"encoding/json/jsontext" //nolint:depguard // Unquote/quote helpers and token offsets are unavailable through the backend-switching JSON wrapper.
	"errors"
	"math"
	"strconv"
)

var (
	errInvalidJSONLogBody = errors.New("invalid JSON log body")
	errInvalidJSONSyntax  = errors.New("invalid JSON syntax")
	redactedJSONValue     = []byte(`"[REDACTED]"`)
	redactedJSONString    = []byte(`"[REDACTED]"`)
)

// maxJSONDocumentLogDepth limits how deeply JSON documents held in string values are redacted; a document nested
// deeper is redacted whole.
const maxJSONDocumentLogDepth = 8

const (
	jsonStateDone byte = iota
	jsonStateObjFirst
	jsonStateObjKey
	jsonStateObjVal
	jsonStateObjAfter
	jsonStateArrFirst
	jsonStateArrNext
	jsonStateArrAfter
)

var (
	jsonHexTable    [256]int8
	jsonSafeStrChar [256]byte
)

func init() {
	for i := range jsonHexTable {
		switch {
		case i >= '0' && i <= '9':
			jsonHexTable[i] = int8(i - '0')
		case i >= 'a' && i <= 'f':
			jsonHexTable[i] = int8(i - 'a' + 10)
		case i >= 'A' && i <= 'F':
			jsonHexTable[i] = int8(i - 'A' + 10)
		default:
			jsonHexTable[i] = -1
		}
	}
	for i := 0x20; i < 0x80; i++ {
		if i != '"' && i != '\\' {
			jsonSafeStrChar[i] = 1
		}
	}
}

// redactJSONBody replaces sensitive values without reserialising public data.
// Every token is validated, including those inside a value being redacted.
func redactJSONBody(payload []byte) ([]byte, error) {
	redacted, _, err := redactJSONDocument(payload, maxJSONDocumentLogDepth)
	return redacted, err
}

// redactJSONDocument redacts a JSON document and reports whether it changed. A string value holding a JSON document,
// such as a request a venue echoes in an error, has that document redacted too, up to depth documents deep.
func redactJSONDocument(payload []byte, depth int) (redacted []byte, changed bool, err error) {
	n := len(payload)
	i := skipJSONSpace(payload, 0)
	if i >= n {
		return nil, false, errInvalidJSONLogBody
	}

	var stackBuf [64]byte
	stack := append(stackBuf[:0], jsonStateDone)
	var output []byte
	var copyFrom int
	rootParsed := false

	for {
		i = skipJSONSpace(payload, i)
		if i >= n {
			if len(stack) != 1 || !rootParsed {
				return nil, false, errInvalidJSONSyntax
			}
			if output == nil {
				return payload, false, nil
			}
			return append(output, payload[copyFrom:]...), true, nil
		}

		cur := stack[len(stack)-1]
		if cur == jsonStateDone && rootParsed {
			return nil, false, errInvalidJSONLogBody
		}

		c := payload[i]
		switch cur {
		case jsonStateObjFirst, jsonStateObjKey:
			if c == '}' && cur == jsonStateObjFirst {
				i++
				stack, rootParsed = popJSONState(stack, rootParsed)
				continue
			}
			if c != '"' {
				return nil, false, errInvalidJSONSyntax
			}
			keyStart := i
			keyEnd, hasSpecial, ok := scanJSONString(payload, i)
			if !ok {
				return nil, false, errInvalidJSONSyntax
			}
			i = keyEnd
			var sensitive bool
			if !hasSpecial {
				sensitive = isSensitiveLogKeyBytes(payload[keyStart+1 : keyEnd-1])
			} else {
				unquoted, _ := jsontext.AppendUnquote(nil, payload[keyStart:keyEnd])
				sensitive = isSensitiveLogKey(string(unquoted))
			}
			if i < n && payload[i] == ':' {
				i++
				if i >= n || payload[i] <= ' ' {
					i = skipJSONSpace(payload, i)
				}
			} else {
				i = skipJSONSpace(payload, i)
				if i >= n || payload[i] != ':' {
					return nil, false, errInvalidJSONSyntax
				}
				i = skipJSONSpace(payload, i+1)
			}
			if i >= n {
				return nil, false, errInvalidJSONSyntax
			}
			if sensitive {
				valEnd, ok := skipJSONValue(payload, i)
				if !ok {
					return nil, false, errInvalidJSONSyntax
				}
				if output == nil {
					output = make([]byte, 0, len(payload))
				}
				output = append(output, payload[copyFrom:i]...)
				output = append(output, redactedJSONValue...)
				copyFrom = valEnd
				i = valEnd
				stack[len(stack)-1] = jsonStateObjAfter
				continue
			}
			// Parse the object field's value directly without another outer-loop dispatch.
			vc := payload[i]
			switch vc {
			case '"':
				strStart := i
				strEnd, vSpecial, ok := scanJSONString(payload, i)
				if !ok {
					return nil, false, errInvalidJSONSyntax
				}
				i = strEnd
				first := payload[strStart+1]
				if first == '{' || first == '[' || first == '\\' || first == ' ' {
					if replacement, strChanged := redactJSONStringValueChecked(payload[strStart:strEnd], vSpecial, depth); strChanged {
						if output == nil {
							output = make([]byte, 0, len(payload))
						}
						output = append(output, payload[copyFrom:strStart]...)
						output = append(output, replacement...)
						copyFrom = strEnd
					}
				}
				stack[len(stack)-1] = jsonStateObjAfter
			case '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
				numEnd, hasExp, ok := scanJSONNumber(payload, i)
				if !ok {
					return nil, false, errInvalidJSONSyntax
				}
				if hasExp || numEnd-i > 308 {
					f, err := strconv.ParseFloat(string(payload[i:numEnd]), 64)
					if (err != nil && !errors.Is(err, strconv.ErrRange)) || math.IsInf(f, 0) {
						return nil, false, err
					}
				}
				i = numEnd
				stack[len(stack)-1] = jsonStateObjAfter
			case '{':
				i++
				stack[len(stack)-1] = jsonStateObjAfter
				stack = append(stack, jsonStateObjFirst)
			case '[':
				i++
				stack[len(stack)-1] = jsonStateObjAfter
				stack = append(stack, jsonStateArrFirst)
			case 't':
				if i+4 > n || payload[i+1] != 'r' || payload[i+2] != 'u' || payload[i+3] != 'e' {
					return nil, false, errInvalidJSONSyntax
				}
				i += 4
				stack[len(stack)-1] = jsonStateObjAfter
			case 'f':
				if i+5 > n || payload[i+1] != 'a' || payload[i+2] != 'l' || payload[i+3] != 's' || payload[i+4] != 'e' {
					return nil, false, errInvalidJSONSyntax
				}
				i += 5
				stack[len(stack)-1] = jsonStateObjAfter
			case 'n':
				if i+4 > n || payload[i+1] != 'u' || payload[i+2] != 'l' || payload[i+3] != 'l' {
					return nil, false, errInvalidJSONSyntax
				}
				i += 4
				stack[len(stack)-1] = jsonStateObjAfter
			default:
				return nil, false, errInvalidJSONSyntax
			}
			continue

		case jsonStateObjAfter:
			switch c {
			case ',':
				i++
				stack[len(stack)-1] = jsonStateObjKey
			case '}':
				i++
				stack, rootParsed = popJSONState(stack, rootParsed)
			default:
				return nil, false, errInvalidJSONSyntax
			}
			continue

		case jsonStateArrAfter:
			switch c {
			case ',':
				i++
				stack[len(stack)-1] = jsonStateArrNext
			case ']':
				i++
				stack, rootParsed = popJSONState(stack, rootParsed)
			default:
				return nil, false, errInvalidJSONSyntax
			}
			continue
		}

		// Otherwise we are expecting a JSON value (root, jsonStateArrFirst, jsonStateArrNext).
		switch c {
		case '{':
			i++
			stack = append(stack, jsonStateObjFirst)
		case '[':
			i++
			stack = append(stack, jsonStateArrFirst)
		case '"':
			strStart := i
			strEnd, hasSpecial, ok := scanJSONString(payload, i)
			if !ok {
				return nil, false, errInvalidJSONSyntax
			}
			i = strEnd
			first := payload[strStart+1]
			if first == '{' || first == '[' || first == '\\' || first == ' ' {
				if replacement, strChanged := redactJSONStringValueChecked(payload[strStart:strEnd], hasSpecial, depth); strChanged {
					if output == nil {
						output = make([]byte, 0, len(payload))
					}
					output = append(output, payload[copyFrom:strStart]...)
					output = append(output, replacement...)
					copyFrom = strEnd
				}
			}
			stack, rootParsed = finishJSONArrayValue(stack, rootParsed)
		case 't':
			if i+4 > n || payload[i+1] != 'r' || payload[i+2] != 'u' || payload[i+3] != 'e' {
				return nil, false, errInvalidJSONSyntax
			}
			i += 4
			stack, rootParsed = finishJSONArrayValue(stack, rootParsed)
		case 'f':
			if i+5 > n || payload[i+1] != 'a' || payload[i+2] != 'l' || payload[i+3] != 's' || payload[i+4] != 'e' {
				return nil, false, errInvalidJSONSyntax
			}
			i += 5
			stack, rootParsed = finishJSONArrayValue(stack, rootParsed)
		case 'n':
			if i+4 > n || payload[i+1] != 'u' || payload[i+2] != 'l' || payload[i+3] != 'l' {
				return nil, false, errInvalidJSONSyntax
			}
			i += 4
			stack, rootParsed = finishJSONArrayValue(stack, rootParsed)
		case '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
			numEnd, hasExp, ok := scanJSONNumber(payload, i)
			if !ok {
				return nil, false, errInvalidJSONSyntax
			}
			if hasExp || numEnd-i > 308 {
				f, err := strconv.ParseFloat(string(payload[i:numEnd]), 64)
				if (err != nil && !errors.Is(err, strconv.ErrRange)) || math.IsInf(f, 0) {
					return nil, false, err
				}
			}
			i = numEnd
			stack, rootParsed = finishJSONArrayValue(stack, rootParsed)
		case ']':
			if cur != jsonStateArrFirst {
				return nil, false, errInvalidJSONSyntax
			}
			i++
			stack, rootParsed = popJSONState(stack, rootParsed)
		default:
			return nil, false, errInvalidJSONSyntax
		}
	}
}

func popJSONState(stack []byte, rootParsed bool) ([]byte, bool) {
	stack = stack[:len(stack)-1]
	switch {
	case len(stack) <= 1:
		return stack, true
	case stack[len(stack)-1] == jsonStateObjVal:
		stack[len(stack)-1] = jsonStateObjAfter
	case stack[len(stack)-1] != jsonStateObjAfter:
		stack[len(stack)-1] = jsonStateArrAfter
	}
	return stack, rootParsed
}

func finishJSONArrayValue(stack []byte, rootParsed bool) ([]byte, bool) {
	if len(stack) <= 1 {
		return stack, true
	}
	stack[len(stack)-1] = jsonStateArrAfter
	return stack, rootParsed
}

func skipJSONSpace(b []byte, i int) int {
	if i < len(b) && b[i] > ' ' {
		return i
	}
	for i < len(b) {
		switch b[i] {
		case ' ', '\t', '\r', '\n':
			i++
		default:
			return i
		}
	}
	return i
}

func scanJSONString(b []byte, i int) (end int, hasSpecial, ok bool) {
	i++ // skip opening '"'
	n := len(b)
	start := i
	for i+4 <= n {
		if jsonSafeStrChar[b[i]]&jsonSafeStrChar[b[i+1]]&jsonSafeStrChar[b[i+2]]&jsonSafeStrChar[b[i+3]] != 0 {
			i += 4
			continue
		}
		break
	}
	for i < n && jsonSafeStrChar[b[i]] != 0 {
		i++
	}
	if i < n && b[i] == '"' {
		return i + 1, false, true
	}
	return scanJSONStringSlow(b, start, i)
}

//go:noinline
func scanJSONStringSlow(b []byte, start, i int) (end int, hasSpecial, ok bool) {
	n := len(b)
	hasSpecial = i > start
	for i < n {
		if jsonSafeStrChar[b[i]] != 0 {
			i++
			continue
		}
		c := b[i]
		if c == '"' {
			return i + 1, hasSpecial, true
		}
		if c < 0x20 {
			return 0, false, false
		}
		if c == '\\' {
			hasSpecial = true
			i++
			if i >= n {
				return 0, false, false
			}
			switch b[i] {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
				i++
			case 'u':
				if i+4 >= n ||
					jsonHexTable[b[i+1]] < 0 ||
					jsonHexTable[b[i+2]] < 0 ||
					jsonHexTable[b[i+3]] < 0 ||
					jsonHexTable[b[i+4]] < 0 {
					return 0, false, false
				}
				i += 5
			default:
				return 0, false, false
			}
			continue
		}
		// Non-ASCII byte (>= 0x80): allowed under AllowInvalidUTF8(true).
		hasSpecial = true
		i++
	}
	return 0, false, false
}

func scanJSONNumber(b []byte, i int) (end int, hasExp, ok bool) {
	n := len(b)
	if i < n && b[i] == '-' {
		i++
		if i >= n {
			return 0, false, false
		}
	}
	switch {
	case b[i] == '0':
		i++
		if i < n && b[i] >= '0' && b[i] <= '9' {
			return 0, false, false
		}
	case b[i] >= '1' && b[i] <= '9':
		i++
		for i < n && b[i] >= '0' && b[i] <= '9' {
			i++
		}
	default:
		return 0, false, false
	}
	if i < n && b[i] == '.' {
		i++
		if i >= n || b[i] < '0' || b[i] > '9' {
			return 0, false, false
		}
		i++
		for i < n && b[i] >= '0' && b[i] <= '9' {
			i++
		}
	}
	if i < n && (b[i] == 'e' || b[i] == 'E') {
		hasExp = true
		i++
		if i < n && (b[i] == '+' || b[i] == '-') {
			i++
		}
		if i >= n || b[i] < '0' || b[i] > '9' {
			return 0, false, false
		}
		i++
		for i < n && b[i] >= '0' && b[i] <= '9' {
			i++
		}
	}
	return i, hasExp, true
}

// skipJSONValue validates one complete JSON value starting at start (including nested containers and
// float64 overflow checks) and returns the byte offset immediately after it.
func skipJSONValue(b []byte, start int) (int, bool) {
	n := len(b)
	if start >= n {
		return 0, false
	}
	switch b[start] {
	case '"':
		end, _, ok := scanJSONString(b, start)
		return end, ok
	case 't':
		if start+4 <= n && b[start+1] == 'r' && b[start+2] == 'u' && b[start+3] == 'e' {
			return start + 4, true
		}
		return 0, false
	case 'f':
		if start+5 <= n && b[start+1] == 'a' && b[start+2] == 'l' && b[start+3] == 's' && b[start+4] == 'e' {
			return start + 5, true
		}
		return 0, false
	case 'n':
		if start+4 <= n && b[start+1] == 'u' && b[start+2] == 'l' && b[start+3] == 'l' {
			return start + 4, true
		}
		return 0, false
	case '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		end, hasExp, ok := scanJSONNumber(b, start)
		if !ok {
			return 0, false
		}
		if hasExp || end-start > 308 {
			f, err := strconv.ParseFloat(string(b[start:end]), 64)
			if (err != nil && !errors.Is(err, strconv.ErrRange)) || math.IsInf(f, 0) {
				return 0, false
			}
		}
		return end, true
	case '{', '[':
		var stackBuf [64]byte
		stack := stackBuf[:0]
		if b[start] == '{' {
			stack = append(stack, jsonStateObjFirst)
		} else {
			stack = append(stack, jsonStateArrFirst)
		}
		i := start + 1
		for {
			i = skipJSONSpace(b, i)
			if i >= n {
				return 0, false
			}
			c := b[i]
			switch stack[len(stack)-1] {
			case jsonStateObjFirst:
				if c == '}' {
					i++
					stack = stack[:len(stack)-1]
					if len(stack) == 0 {
						return i, true
					}
					if stack[len(stack)-1] == jsonStateObjVal {
						stack[len(stack)-1] = jsonStateObjAfter
					} else {
						stack[len(stack)-1] = jsonStateArrAfter
					}
					continue
				}
				fallthrough
			case jsonStateObjKey:
				if c != '"' {
					return 0, false
				}
				end, _, ok := scanJSONString(b, i)
				if !ok {
					return 0, false
				}
				i = skipJSONSpace(b, end)
				if i >= n || b[i] != ':' {
					return 0, false
				}
				i++
				stack[len(stack)-1] = jsonStateObjVal
			case jsonStateObjAfter:
				switch c {
				case ',':
					i++
					stack[len(stack)-1] = jsonStateObjKey
				case '}':
					i++
					stack = stack[:len(stack)-1]
					if len(stack) == 0 {
						return i, true
					}
					if stack[len(stack)-1] == jsonStateObjVal {
						stack[len(stack)-1] = jsonStateObjAfter
					} else {
						stack[len(stack)-1] = jsonStateArrAfter
					}
				default:
					return 0, false
				}
			case jsonStateArrAfter:
				switch c {
				case ',':
					i++
					stack[len(stack)-1] = jsonStateArrNext
				case ']':
					i++
					stack = stack[:len(stack)-1]
					if len(stack) == 0 {
						return i, true
					}
					if stack[len(stack)-1] == jsonStateObjVal {
						stack[len(stack)-1] = jsonStateObjAfter
					} else {
						stack[len(stack)-1] = jsonStateArrAfter
					}
				default:
					return 0, false
				}
			default:
				switch c {
				case '{':
					i++
					stack = append(stack, jsonStateObjFirst)
				case '[':
					i++
					stack = append(stack, jsonStateArrFirst)
				case '"':
					end, _, ok := scanJSONString(b, i)
					if !ok {
						return 0, false
					}
					i = end
					if stack[len(stack)-1] == jsonStateObjVal {
						stack[len(stack)-1] = jsonStateObjAfter
					} else {
						stack[len(stack)-1] = jsonStateArrAfter
					}
				case 't':
					if i+4 > n || b[i+1] != 'r' || b[i+2] != 'u' || b[i+3] != 'e' {
						return 0, false
					}
					i += 4
					if stack[len(stack)-1] == jsonStateObjVal {
						stack[len(stack)-1] = jsonStateObjAfter
					} else {
						stack[len(stack)-1] = jsonStateArrAfter
					}
				case 'f':
					if i+5 > n || b[i+1] != 'a' || b[i+2] != 'l' || b[i+3] != 's' || b[i+4] != 'e' {
						return 0, false
					}
					i += 5
					if stack[len(stack)-1] == jsonStateObjVal {
						stack[len(stack)-1] = jsonStateObjAfter
					} else {
						stack[len(stack)-1] = jsonStateArrAfter
					}
				case 'n':
					if i+4 > n || b[i+1] != 'u' || b[i+2] != 'l' || b[i+3] != 'l' {
						return 0, false
					}
					i += 4
					if stack[len(stack)-1] == jsonStateObjVal {
						stack[len(stack)-1] = jsonStateObjAfter
					} else {
						stack[len(stack)-1] = jsonStateArrAfter
					}
				case '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
					end, hasExp, ok := scanJSONNumber(b, i)
					if !ok {
						return 0, false
					}
					if hasExp || end-i > 308 {
						f, err := strconv.ParseFloat(string(b[i:end]), 64)
						if (err != nil && !errors.Is(err, strconv.ErrRange)) || math.IsInf(f, 0) {
							return 0, false
						}
					}
					i = end
					if stack[len(stack)-1] == jsonStateObjVal {
						stack[len(stack)-1] = jsonStateObjAfter
					} else {
						stack[len(stack)-1] = jsonStateArrAfter
					}
				case ']':
					if stack[len(stack)-1] != jsonStateArrFirst {
						return 0, false
					}
					i++
					stack = stack[:len(stack)-1]
					if len(stack) == 0 {
						return i, true
					}
					if stack[len(stack)-1] == jsonStateObjVal {
						stack[len(stack)-1] = jsonStateObjAfter
					} else {
						stack[len(stack)-1] = jsonStateArrAfter
					}
				case '}':
					return 0, false
				default:
					return 0, false
				}
			}
		}
	default:
		return 0, false
	}
}

// redactJSONStringValue returns a JSON string value holding a JSON document with the document's sensitive values
// redacted, and reports whether it changed. A document that cannot be read, or that is nested deeper than depth allows,
// is redacted whole, as it may still hold credentials.
func redactJSONStringValue(value []byte, depth int) ([]byte, bool) {
	return redactJSONStringValueChecked(value, true, depth)
}

func redactJSONStringValueChecked(value []byte, hasSpecial bool, depth int) ([]byte, bool) {
	if !hasSpecial {
		// Fast path for plain ASCII strings with no escapes: inspect leading ASCII whitespace without stripping it.
		inner := value[1 : len(value)-1]
		start := skipJSONSpace(inner, 0)
		if start >= len(inner) || (inner[start] != '{' && inner[start] != '[') {
			return nil, false
		}
		return redactJSONDocumentString(inner, depth)
	}
	text := bytes.TrimLeft(value[1:], " ")
	if text[0] != '{' && text[0] != '[' && text[0] != '\\' {
		return nil, false
	}
	// Invalid UTF-8 unquotes to the replacement character, as the document's reader would see it.
	document, _ := jsontext.AppendUnquote(nil, value)
	trimmed := bytes.TrimLeft(document, " \t\r\n")
	if len(trimmed) == 0 || (trimmed[0] != '{' && trimmed[0] != '[') {
		return nil, false
	}
	return redactJSONDocumentString(document, depth)
}

func redactJSONDocumentString(trimmed []byte, depth int) ([]byte, bool) {
	if depth == 0 {
		return redactedJSONString, true
	}
	redacted, changed, err := redactJSONDocument(trimmed, depth-1)
	if err != nil {
		return redactedJSONString, true
	}
	if !changed {
		return nil, false
	}
	// Quoting fails only on invalid UTF-8, which unquoting has already replaced
	quoted, _ := jsontext.AppendQuote(nil, redacted)
	return quoted, true
}

// skipJSONLogValue consumes one sensitive value, including nested containers.
// Unlike Decoder.SkipValue, it also rejects numbers that overflow float64,
// preserving the previous unmarshalling behaviour even for redacted values.
func skipJSONLogValue(decoder *jsontext.Decoder) error {
	parentDepth := decoder.StackDepth()
	for {
		token, err := decoder.ReadToken()
		if err != nil {
			return err
		}
		if token.Kind() == '0' {
			if _, err := token.Float(); err != nil {
				return err
			}
		}
		// A scalar finishes after one token; a container finishes at its closing token.
		if decoder.StackDepth() == parentDepth {
			return nil
		}
	}
}
