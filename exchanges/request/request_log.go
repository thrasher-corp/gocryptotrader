package request

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"

	"github.com/thrasher-corp/gocryptotrader/encoding/json"
)

const redactedPlaceholder = "[REDACTED]"

var (
	redactedHeaderValues     = []string{redactedPlaceholder}
	redactedPlaceholderBytes = []byte(redactedPlaceholder)
	redactedInvalidJSONBody  = []byte("[REDACTED INVALID JSON BODY]")
	redactedNonFormBody      = []byte("[REDACTED NON-FORM BODY]")
)

func headerValuesForLog(name string, values []string) []string {
	if isSensitiveLogKey(name) {
		return redactedHeaderValues
	}
	return values
}

// isSensitiveLogKey matches name suffixes rather than substrings, so OK-ACCESS-KEY, X-BAPI-SIGN and listenKey are
// caught while KC-API-KEY-VERSION, SignatureMethod and signTimestamp stay readable. BTSE sends its API key as btse-api,
// and Bitstamp's v2 authentication sends it as X-Auth.
func isSensitiveLogKey(name string) bool {
	n := len(name)
	if n < 3 {
		return false
	}
	last := name[n-1]
	if last < 0x80 {
		if last >= 'A' && last <= 'Z' {
			last += 'a' - 'A'
		}
		// Fast reject: if the final ASCII byte cannot end any sensitive keyword,
		// avoid scanning the rest of the key entirely.
		switch last {
		case 'y', 'g', 'a', 'r', 'd', 'n', 'e', 't', 'i', 'h':
		default:
			return false
		}
	}
	// None of the suffixes span a separator, so only normalise the final segment when a separator is present.
	separator := -1
	hasNonASCII := false
	for i := n - 1; i >= 0; i-- {
		c := name[i]
		if c == '-' || c == '_' {
			separator = i
			break
		}
		if c >= 0x80 {
			hasNonASCII = true
		}
	}
	seg := name[separator+1:]
	if hasNonASCII {
		return isSensitiveLogLower(strings.ToLower(seg), separator >= 0)
	}
	if separator >= 0 {
		if len(seg) > 13 {
			return false
		}
		return matchSensitiveExactASCII(seg, last)
	}
	return matchSensitiveSuffixASCII(seg, last)
}

func isSensitiveLogKeyBytes(name []byte) bool {
	n := len(name)
	if n < 3 {
		return false
	}
	last := name[n-1]
	if last < 0x80 {
		if last >= 'A' && last <= 'Z' {
			last += 'a' - 'A'
		}
		// Fast reject: if the final ASCII byte cannot end any sensitive keyword,
		// avoid scanning the rest of the key entirely.
		switch last {
		case 'y', 'g', 'a', 'r', 'd', 'n', 'e', 't', 'i', 'h':
		default:
			return false
		}
	}
	separator := -1
	hasNonASCII := false
	for i := n - 1; i >= 0; i-- {
		c := name[i]
		if c == '-' || c == '_' {
			separator = i
			break
		}
		if c >= 0x80 {
			hasNonASCII = true
		}
	}
	seg := name[separator+1:]
	if hasNonASCII {
		return isSensitiveLogLower(strings.ToLower(string(seg)), separator >= 0)
	}
	if separator >= 0 {
		if len(seg) > 13 {
			return false
		}
		return matchSensitiveExactASCIIBytes(seg, last)
	}
	return matchSensitiveSuffixASCIIBytes(seg, last)
}

func isSensitiveLogLower(seg string, hasSeparator bool) bool {
	if hasSeparator {
		return isSensitiveExact(seg)
	}
	return isSensitiveSuffix(seg)
}

func isSensitiveExact(seg string) bool {
	switch seg {
	case "key", "keyid", "sig", "sign", "signature", "authent", "authorization",
		"passphrase", "password", "secret", "token", "cookie", "tfa", "user", "api", "auth":
		return true
	default:
		return false
	}
}

func isSensitiveSuffix(seg string) bool {
	n := len(seg)
	if n < 3 {
		return false
	}
	switch seg[n-1] {
	case 'y':
		return strings.HasSuffix(seg, "key")
	case 'g':
		return strings.HasSuffix(seg, "sig")
	case 'a':
		return strings.HasSuffix(seg, "tfa")
	case 'r':
		return strings.HasSuffix(seg, "user")
	case 'd':
		return strings.HasSuffix(seg, "keyid") || strings.HasSuffix(seg, "password")
	case 'n':
		return strings.HasSuffix(seg, "sign") || strings.HasSuffix(seg, "token") || strings.HasSuffix(seg, "authorization")
	case 'e':
		return strings.HasSuffix(seg, "cookie") || strings.HasSuffix(seg, "signature") || strings.HasSuffix(seg, "passphrase")
	case 't':
		return strings.HasSuffix(seg, "secret") || strings.HasSuffix(seg, "authent")
	default:
		return false
	}
}

func matchSensitiveExactASCII(seg string, last byte) bool {
	switch last {
	case 'y':
		return len(seg) == 3 && equalFoldASCIIString(seg, "key")
	case 'g':
		return len(seg) == 3 && equalFoldASCIIString(seg, "sig")
	case 'a':
		return len(seg) == 3 && equalFoldASCIIString(seg, "tfa")
	case 'r':
		return len(seg) == 4 && equalFoldASCIIString(seg, "user")
	case 'd':
		return (len(seg) == 5 && equalFoldASCIIString(seg, "keyid")) ||
			(len(seg) == 8 && equalFoldASCIIString(seg, "password"))
	case 'n':
		return (len(seg) == 4 && equalFoldASCIIString(seg, "sign")) ||
			(len(seg) == 5 && equalFoldASCIIString(seg, "token")) ||
			(len(seg) == 13 && equalFoldASCIIString(seg, "authorization"))
	case 'e':
		return (len(seg) == 6 && equalFoldASCIIString(seg, "cookie")) ||
			(len(seg) == 9 && equalFoldASCIIString(seg, "signature")) ||
			(len(seg) == 10 && equalFoldASCIIString(seg, "passphrase"))
	case 't':
		return (len(seg) == 6 && equalFoldASCIIString(seg, "secret")) ||
			(len(seg) == 7 && equalFoldASCIIString(seg, "authent"))
	case 'i':
		return len(seg) == 3 && equalFoldASCIIString(seg, "api")
	case 'h':
		return len(seg) == 4 && equalFoldASCIIString(seg, "auth")
	default:
		return false
	}
}

func matchSensitiveSuffixASCII(seg string, last byte) bool {
	n := len(seg)
	switch last {
	case 'y':
		return n >= 3 && equalFoldASCIIString(seg[n-3:], "key")
	case 'g':
		return n >= 3 && equalFoldASCIIString(seg[n-3:], "sig")
	case 'a':
		return n >= 3 && equalFoldASCIIString(seg[n-3:], "tfa")
	case 'r':
		return n >= 4 && equalFoldASCIIString(seg[n-4:], "user")
	case 'd':
		return (n >= 5 && equalFoldASCIIString(seg[n-5:], "keyid")) ||
			(n >= 8 && equalFoldASCIIString(seg[n-8:], "password"))
	case 'n':
		return (n >= 4 && equalFoldASCIIString(seg[n-4:], "sign")) ||
			(n >= 5 && equalFoldASCIIString(seg[n-5:], "token")) ||
			(n >= 13 && equalFoldASCIIString(seg[n-13:], "authorization"))
	case 'e':
		return (n >= 6 && equalFoldASCIIString(seg[n-6:], "cookie")) ||
			(n >= 9 && equalFoldASCIIString(seg[n-9:], "signature")) ||
			(n >= 10 && equalFoldASCIIString(seg[n-10:], "passphrase"))
	case 't':
		return (n >= 6 && equalFoldASCIIString(seg[n-6:], "secret")) ||
			(n >= 7 && equalFoldASCIIString(seg[n-7:], "authent"))
	default:
		return false
	}
}

func matchSensitiveExactASCIIBytes(seg []byte, last byte) bool {
	switch last {
	case 'y':
		return len(seg) == 3 && equalFoldASCIIBytes(seg, "key")
	case 'g':
		return len(seg) == 3 && equalFoldASCIIBytes(seg, "sig")
	case 'a':
		return len(seg) == 3 && equalFoldASCIIBytes(seg, "tfa")
	case 'r':
		return len(seg) == 4 && equalFoldASCIIBytes(seg, "user")
	case 'd':
		return (len(seg) == 5 && equalFoldASCIIBytes(seg, "keyid")) ||
			(len(seg) == 8 && equalFoldASCIIBytes(seg, "password"))
	case 'n':
		return (len(seg) == 4 && equalFoldASCIIBytes(seg, "sign")) ||
			(len(seg) == 5 && equalFoldASCIIBytes(seg, "token")) ||
			(len(seg) == 13 && equalFoldASCIIBytes(seg, "authorization"))
	case 'e':
		return (len(seg) == 6 && equalFoldASCIIBytes(seg, "cookie")) ||
			(len(seg) == 9 && equalFoldASCIIBytes(seg, "signature")) ||
			(len(seg) == 10 && equalFoldASCIIBytes(seg, "passphrase"))
	case 't':
		return (len(seg) == 6 && equalFoldASCIIBytes(seg, "secret")) ||
			(len(seg) == 7 && equalFoldASCIIBytes(seg, "authent"))
	case 'i':
		return len(seg) == 3 && equalFoldASCIIBytes(seg, "api")
	case 'h':
		return len(seg) == 4 && equalFoldASCIIBytes(seg, "auth")
	default:
		return false
	}
}

func matchSensitiveSuffixASCIIBytes(seg []byte, last byte) bool {
	n := len(seg)
	switch last {
	case 'y':
		return n >= 3 && equalFoldASCIIBytes(seg[n-3:], "key")
	case 'g':
		return n >= 3 && equalFoldASCIIBytes(seg[n-3:], "sig")
	case 'a':
		return n >= 3 && equalFoldASCIIBytes(seg[n-3:], "tfa")
	case 'r':
		return n >= 4 && equalFoldASCIIBytes(seg[n-4:], "user")
	case 'd':
		return (n >= 5 && equalFoldASCIIBytes(seg[n-5:], "keyid")) ||
			(n >= 8 && equalFoldASCIIBytes(seg[n-8:], "password"))
	case 'n':
		return (n >= 4 && equalFoldASCIIBytes(seg[n-4:], "sign")) ||
			(n >= 5 && equalFoldASCIIBytes(seg[n-5:], "token")) ||
			(n >= 13 && equalFoldASCIIBytes(seg[n-13:], "authorization"))
	case 'e':
		return (n >= 6 && equalFoldASCIIBytes(seg[n-6:], "cookie")) ||
			(n >= 9 && equalFoldASCIIBytes(seg[n-9:], "signature")) ||
			(n >= 10 && equalFoldASCIIBytes(seg[n-10:], "passphrase"))
	case 't':
		return (n >= 6 && equalFoldASCIIBytes(seg[n-6:], "secret")) ||
			(n >= 7 && equalFoldASCIIBytes(seg[n-7:], "authent"))
	default:
		return false
	}
}

func equalFoldASCIIString(s, lowerTarget string) bool {
	if len(s) != len(lowerTarget) {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if c >= 0x80 {
			return strings.EqualFold(s, lowerTarget)
		}
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lowerTarget[i] {
			return false
		}
	}
	return true
}

func equalFoldASCIIBytes(b []byte, lowerTarget string) bool {
	if len(b) != len(lowerTarget) {
		return false
	}
	for i := range b {
		c := b[i]
		if c >= 0x80 {
			return strings.EqualFold(string(b), lowerTarget)
		}
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lowerTarget[i] {
			return false
		}
	}
	return true
}

func isSensitiveQueryNameBytes(name []byte) bool {
	if bytes.ContainsAny(name, "%+") {
		unescaped, err := url.QueryUnescape(string(name))
		return err != nil || isSensitiveLogKey(unescaped)
	}
	return isSensitiveLogKeyBytes(name)
}

// redactEncodedValues keeps field order and non-sensitive values so a redacted query or form body still reads like the request that was sent.
func redactEncodedValues(encoded string) string {
	var redacted strings.Builder
	if !appendRedactedEncoded(&redacted, encoded) {
		return encoded
	}
	return redacted.String()
}

func appendRedactedEncoded(dst *strings.Builder, encoded string) bool {
	var copied, pos int
	for pos < len(encoded) {
		relAmp := strings.IndexByte(encoded[pos:], '&')
		var field string
		var nextPos int
		if relAmp < 0 {
			field = encoded[pos:]
			nextPos = len(encoded)
		} else {
			field = encoded[pos : pos+relAmp]
			nextPos = pos + relAmp + 1
		}
		if eq := strings.IndexByte(field, '='); eq >= 0 {
			name := field[:eq]
			sensitive := isSensitiveLogKey(name)
			if strings.ContainsAny(name, "%+") {
				unescaped, err := url.QueryUnescape(name)
				sensitive = err != nil || isSensitiveLogKey(unescaped)
			}
			if sensitive {
				if copied == 0 {
					dst.Grow(len(encoded))
				}
				dst.WriteString(encoded[copied : pos+eq+1])
				dst.WriteString(redactedPlaceholder)
				copied = nextPos
				if relAmp >= 0 {
					copied-- // keep '&' separator intact
				}
			}
		}
		pos = nextPos
	}
	if copied == 0 {
		return false
	}
	dst.WriteString(encoded[copied:])
	return true
}

func redactEncodedBytes(payload []byte) []byte {
	var out []byte
	var copied, pos int
	for pos < len(payload) {
		relAmp := bytes.IndexByte(payload[pos:], '&')
		var field []byte
		var nextPos int
		if relAmp < 0 {
			field = payload[pos:]
			nextPos = len(payload)
		} else {
			field = payload[pos : pos+relAmp]
			nextPos = pos + relAmp + 1
		}
		if eq := bytes.IndexByte(field, '='); eq >= 0 {
			if isSensitiveQueryNameBytes(field[:eq]) {
				if copied == 0 {
					out = make([]byte, 0, len(payload))
				}
				out = append(out, payload[copied:pos+eq+1]...)
				out = append(out, redactedPlaceholderBytes...)
				copied = pos + len(field)
			}
		}
		pos = nextPos
	}
	if copied == 0 {
		return payload
	}
	return append(out, payload[copied:]...)
}

func pathForLog(path string) string {
	base, query, ok := strings.Cut(path, "?")
	if !ok {
		return path
	}
	var b strings.Builder
	copied := -1
	pos := 0
	for pos < len(query) {
		relAmp := strings.IndexByte(query[pos:], '&')
		var field string
		var nextPos int
		if relAmp < 0 {
			field = query[pos:]
			nextPos = len(query)
		} else {
			field = query[pos : pos+relAmp]
			nextPos = pos + relAmp + 1
		}
		if eq := strings.IndexByte(field, '='); eq >= 0 {
			name := field[:eq]
			sensitive := isSensitiveLogKey(name)
			if strings.ContainsAny(name, "%+") {
				unescaped, err := url.QueryUnescape(name)
				sensitive = err != nil || isSensitiveLogKey(unescaped)
			}
			if sensitive {
				if copied < 0 {
					prefixLen := len(base) + 1 + pos + eq + 1
					b.Grow(prefixLen + len(query) - nextPos + len(redactedPlaceholder))
					b.WriteString(base)
					b.WriteByte('?')
					copied = 0
				}
				b.WriteString(query[copied : pos+eq+1])
				b.WriteString(redactedPlaceholder)
				copied = pos + len(field)
			}
		}
		pos = nextPos
	}
	if copied < 0 {
		return path
	}
	b.WriteString(query[copied:])
	return b.String()
}

func isFormEncoded(contentType string) bool {
	mediaType, _, _ := strings.Cut(contentType, ";")
	mediaType = strings.TrimSpace(mediaType)
	return mediaType == "" || strings.EqualFold(mediaType, "application/x-www-form-urlencoded")
}

func isJSONEncoded(contentType string) bool {
	mediaType, _, _ := strings.Cut(contentType, ";")
	mediaType = strings.TrimSpace(mediaType)
	if len(mediaType) < 5 {
		return false
	}
	if strings.EqualFold(mediaType, "application/json") {
		return true
	}
	return strings.EqualFold(mediaType[len(mediaType)-5:], "+json")
}

func bodyForLog(payload []byte, contentType string) []byte {
	if len(payload) == 0 {
		return payload
	}
	if isJSONEncoded(contentType) {
		if redacted, err := redactJSONBody(payload); err == nil {
			return redacted
		}
		return redactedInvalidJSONBody
	}
	trimmed := bytes.TrimSpace(payload)
	looksLikeJSON := len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[')
	if contentType != "" && isFormEncoded(contentType) {
		// Redact as a form first because that is how the receiver interprets it,
		// then as JSON when the body also has that shape.
		redacted := redactEncodedBytes(payload)
		if looksLikeJSON {
			if filtered, err := redactJSONBody(redacted); err == nil {
				return filtered
			}
			// A JSON-shaped body the JSON pass cannot read may still carry credentials.
			return redactedInvalidJSONBody
		}
		return redacted
	}
	if looksLikeJSON || json.Valid(payload) {
		if redacted, err := redactJSONBody(payload); err == nil {
			return redacted
		}
		return redactedInvalidJSONBody
	}
	if isFormEncoded(contentType) {
		return redactEncodedBytes(payload)
	}
	return redactedNonFormBody
}

type replayReader struct {
	io.Reader
	terminalErr error
}

func (r replayReader) Read(payload []byte) (int, error) {
	n, err := r.Reader.Read(payload)
	if errors.Is(err, io.EOF) {
		return n, r.terminalErr
	}
	return n, err
}

func dumpRequestForLog(req *http.Request, contentType string) ([]byte, error) {
	clone := req.Clone(req.Context())
	// The sensitive-key suffixes must cover every credential-bearing header
	// sent by exchange adapters because the dump includes their headers.
	for name, values := range clone.Header {
		clone.Header[name] = headerValuesForLog(name, values)
	}
	if req.URL != nil {
		requestURL := *req.URL
		requestURL.RawQuery = redactEncodedValues(requestURL.RawQuery)
		clone.URL = &requestURL
	}
	if req.Body != nil && req.Body != http.NoBody {
		body := req.Body
		if req.GetBody != nil {
			var err error
			body, err = req.GetBody()
			if err != nil {
				return nil, err
			}
		}
		payload, err := io.ReadAll(body)
		if closeErr := body.Close(); err == nil {
			err = closeErr
		}
		if req.GetBody == nil {
			// The reader is not replayable, so restore what the debug dump consumed.
			// A close failure is surfaced as the terminal read error; HTTP/2 may handle
			// that differently from the original Close failure.
			var restored io.Reader = bytes.NewReader(payload)
			if err != nil {
				restored = replayReader{Reader: restored, terminalErr: err}
			}
			req.Body = io.NopCloser(restored)
		}
		if err != nil {
			return nil, err
		}
		payload = bodyForLog(payload, contentType)
		clone.Body = io.NopCloser(bytes.NewReader(payload))
		clone.ContentLength = int64(len(payload))
	}
	return httputil.DumpRequestOut(clone, true)
}

// urlErrorForLog redacts the request URL that http.Client.Do embeds in its errors without mutating the original.
func urlErrorForLog(err error) error {
	return urlErrorForLogDepth(err, maxURLErrorLogDepth)
}

// maxURLErrorLogDepth prevents a cyclic error chain from exhausting the stack.
const maxURLErrorLogDepth = 8

var errTruncatedErrorChain = errors.New("error chain truncated for logging")

func urlErrorForLogDepth(err error, depth int) error {
	if depth == 0 {
		return errTruncatedErrorChain
	}
	urlErr, ok := err.(*url.Error)
	if !ok || urlErr == nil {
		return err
	}
	return &url.Error{Op: urlErr.Op, URL: pathForLog(urlErr.URL), Err: urlErrorForLogDepth(urlErr.Err, depth-1)}
}
