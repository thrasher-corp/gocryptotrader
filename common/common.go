package common

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unsafe"

	"github.com/thrasher-corp/gocryptotrader/common/file"
	"github.com/thrasher-corp/gocryptotrader/log"
)

const (
	// SimpleTimeFormatWithTimezone a common, but non-implemented time format in golang
	SimpleTimeFormatWithTimezone = time.DateTime + " MST"
	defaultTimeout               = time.Second * 15
)

// Strings representing the full lower, upper case English character alphabet and base-10 numbers for generating a random string.
const (
	SmallLetters     = "abcdefghijklmnopqrstuvwxyz"
	CapitalLetters   = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	NumberCharacters = "0123456789"
)

// symbolDelimiterRemover strips the underscore, hyphen and slash delimiters APIs write between a symbol's parts
var symbolDelimiterRemover = strings.NewReplacer("_", "", "-", "", "/", "")

// emailRX represents email address matching pattern
var emailRX = regexp.MustCompile("^[a-zA-Z0-9.!#$%&'*+\\/=?^_`{|}~-]+@[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?(?:\\.[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?)*$")

// Vars for common.go operations
var (
	_HTTPClient       *http.Client
	_HTTPUserAgent    string
	m                 sync.RWMutex
	zeroValueUnix     = time.Unix(0, 0)
	lastUnixMilliTime = time.UnixMilli(math.MaxInt64).Add(time.Millisecond - time.Nanosecond)
	lastUnixNanoTime  = time.Unix(0, math.MaxInt64)
)

// Public common Errors
var (
	ErrExchangeNameNotSet        = errors.New("exchange name not set")
	ErrNotYetImplemented         = errors.New("not yet implemented")
	ErrFunctionNotSupported      = errors.New("unsupported wrapper function")
	ErrAddressIsEmptyOrInvalid   = errors.New("address is empty or invalid")
	ErrUnsupportedCryptocurrency = errors.New("unsupported cryptocurrency") // TODO: Remove me, used because of an import cycle if we use the currency package
	ErrDateUnset                 = errors.New("date unset")
	ErrStartAfterEnd             = errors.New("start date after end date")
	ErrStartEqualsEnd            = errors.New("start date equals end date")
	ErrStartAfterTimeNow         = errors.New("start date is after current time")
	ErrNilPointer                = errors.New("nil pointer")
	ErrEmptyParams               = errors.New("empty parameters")
	ErrParameterRequired         = errors.New("parameter is required")
	ErrInvalidPeriod             = errors.New("invalid period")
	ErrCannotCalculateOffline    = errors.New("cannot calculate offline, unsupported")
	ErrNoResponse                = errors.New("no response")
	ErrInvalidResponse           = errors.New("invalid response")
	ErrTypeAssertFailure         = errors.New("type assert failure")
	ErrNoResults                 = errors.New("no results found")
	ErrUnknownError              = errors.New("unknown error")
	ErrGettingField              = errors.New("error getting field")
	ErrSettingField              = errors.New("error setting field")
	ErrParsingWSField            = errors.New("error parsing websocket field")
	ErrMalformedData             = errors.New("malformed data")
	ErrFatal                     = errors.New("fatal error")
	ErrTimeBeforeUnixEpoch       = errors.New("time before the Unix epoch")
	ErrTimeTooLate               = errors.New("time later than a request param can hold")
)

var (
	errCannotSetInvalidTimeout = errors.New("cannot set new HTTP client with timeout that is equal or less than 0")
	errUserAgentInvalid        = errors.New("cannot set invalid user agent")
	errHTTPClientInvalid       = errors.New("custom http client cannot be nil")
)

// NilGuard returns an ErrNilPointer with the type of the first nil argument
func NilGuard(ptrs ...any) (errs error) {
	for _, p := range ptrs {
		/* 	Internally interfaces contain a type and a value address
		Obviously can't compare to nil, since the types won't match, so we look into the interface
		eface is the internal representation of any; e(mpty-inter)face
		See: https://cs.opensource.google/go/go/+/refs/tags/go1.24.1:src/runtime/runtime2.go;l=184-187
		We optimise here by converting to [2]uintptr and just checking the address, instead of casting to a local eface type
		*/
		if (*[2]uintptr)(unsafe.Pointer(&p))[1] == 0 {
			errs = AppendError(errs, fmt.Errorf("%w: %T", ErrNilPointer, p))
		}
	}
	return errs
}

// MatchesEmailPattern ensures that the string is an email address by regexp check
func MatchesEmailPattern(value string) bool {
	if len(value) < 3 || len(value) > 254 {
		return false
	}
	return emailRX.MatchString(value)
}

// SetHTTPClientWithTimeout sets a new *http.Client with different timeout
// settings
func SetHTTPClientWithTimeout(t time.Duration) error {
	if t <= 0 {
		return errCannotSetInvalidTimeout
	}
	m.Lock()
	_HTTPClient = NewHTTPClientWithTimeout(t)
	m.Unlock()
	return nil
}

// SetHTTPUserAgent sets the user agent which will be used for all common HTTP
// requests.
func SetHTTPUserAgent(agent string) error {
	if agent == "" {
		return errUserAgentInvalid
	}
	m.Lock()
	_HTTPUserAgent = agent
	m.Unlock()
	return nil
}

// SetHTTPClient sets a custom HTTP client.
func SetHTTPClient(client *http.Client) error {
	if client == nil {
		return errHTTPClientInvalid
	}
	m.Lock()
	_HTTPClient = client
	m.Unlock()
	return nil
}

// NewHTTPClientWithTimeout initialises a new HTTP client and its underlying
// transport IdleConnTimeout with the specified timeout duration
func NewHTTPClientWithTimeout(t time.Duration) *http.Client {
	tr := &http.Transport{
		// Added IdleConnTimeout to reduce the time of idle connections which
		// could potentially slow macOS reconnection when there is a sudden
		// network disconnection/issue
		IdleConnTimeout: t,
		Proxy:           http.ProxyFromEnvironment,
	}
	h := &http.Client{
		Transport: tr,
		Timeout:   t,
	}
	return h
}

// SliceDifference returns the elements that are in slice1 or slice2 but not in both
func SliceDifference[T comparable](slice1, slice2 []T) []T {
	diff := make([]T, 0, len(slice1)+len(slice2))
	for x := range slice1 {
		if !slices.Contains(slice2, slice1[x]) {
			diff = append(diff, slice1[x])
			continue
		}
	}
	for x := range slice2 {
		if !slices.Contains(slice1, slice2[x]) {
			diff = append(diff, slice2[x])
		}
	}
	return slices.Clip(diff)
}

// StringSliceContains returns whether case sensitive needle is contained within haystack
func StringSliceContains(haystack []string, needle string) bool {
	return slices.ContainsFunc(haystack, func(s string) bool {
		return strings.Contains(s, needle)
	})
}

// StringSliceCompareInsensitive returns whether case insensitive needle exists within haystack
func StringSliceCompareInsensitive(haystack []string, needle string) bool {
	return slices.ContainsFunc(haystack, func(s string) bool {
		return strings.EqualFold(s, needle)
	})
}

// StringSliceContainsInsensitive returns whether case insensitive needle is contained within haystack
func StringSliceContainsInsensitive(haystack []string, needle string) bool {
	needleUpper := strings.ToUpper(needle)
	return slices.ContainsFunc(haystack, func(s string) bool {
		return strings.Contains(strings.ToUpper(s), needleUpper)
	})
}

// EqualFoldIgnoringDelimiters reports whether two symbols match ignoring case, surrounding spaces and any underscore,
// hyphen or slash, such as BTC_USDT and btc-usdt
func EqualFoldIgnoringDelimiters(a, b string) bool {
	return strings.EqualFold(symbolDelimiterRemover.Replace(strings.TrimSpace(a)), symbolDelimiterRemover.Replace(strings.TrimSpace(b)))
}

// IsEnabled takes in a boolean param and returns a string if it is enabled
// or disabled
func IsEnabled(isEnabled bool) string {
	if isEnabled {
		return "Enabled"
	}
	return "Disabled"
}

// IsValidCryptoAddress validates your cryptocurrency address string using the
// regexp package // Validation issues occurring because "3" is contained in
// litecoin and Bitcoin addresses - non-fatal
func IsValidCryptoAddress(address, crypto string) error {
	var matched bool
	var err error

	switch strings.ToLower(crypto) {
	case "btc":
		matched, err = regexp.MatchString("^(bc1|[13])[a-zA-HJ-NP-Z0-9]{25,90}$", address)
	case "ltc":
		matched, err = regexp.MatchString("^[L3M][a-km-zA-HJ-NP-Z1-9]{25,34}$", address)
	case "eth":
		matched, err = regexp.MatchString("^0x[0-9a-fA-F]{40}$", address)
	default:
		return fmt.Errorf("%w: %q", ErrUnsupportedCryptocurrency, crypto)
	}

	if err != nil {
		return err
	}

	if !matched {
		return fmt.Errorf("%w: %q", ErrAddressIsEmptyOrInvalid, address)
	}

	return nil
}

// YesOrNo returns a boolean variable to check if input is "y" or "yes"
func YesOrNo(input string) bool {
	if strings.EqualFold(input, "y") || strings.EqualFold(input, "yes") {
		return true
	}
	return false
}

// SendHTTPRequest sends a request using the http package and returns the body
// contents
func SendHTTPRequest(ctx context.Context, method, urlPath string, headers map[string]string, body io.Reader, verbose bool) ([]byte, error) {
	method = strings.ToUpper(method)

	if method != http.MethodOptions && method != http.MethodGet &&
		method != http.MethodHead && method != http.MethodPost &&
		method != http.MethodPut && method != http.MethodDelete &&
		method != http.MethodTrace && method != http.MethodConnect {
		return nil, errors.New("invalid HTTP method specified")
	}

	req, err := http.NewRequestWithContext(ctx, method, urlPath, body)
	if err != nil {
		return nil, urlErrorWithOrigin(err)
	}

	for k, v := range headers {
		req.Header.Add(k, v)
	}

	if verbose {
		// Callers authenticate in the path, query, headers or body, so none of their values are logged
		log.Debugf(log.Global, "Request type: %s", method)
		log.Debugf(log.Global, "Request host: %s", URLOrigin(urlPath))
		log.Debugf(log.Global, "Request headers: %s", slices.Sorted(maps.Keys(req.Header)))
	}

	m.RLock()
	if _HTTPUserAgent != "" && req.Header.Get("User-Agent") == "" {
		req.Header.Add("User-Agent", _HTTPUserAgent)
	}

	if _HTTPClient == nil {
		m.RUnlock()
		m.Lock()
		// Set *http.Client with default timeout if not populated.
		_HTTPClient = NewHTTPClientWithTimeout(defaultTimeout)
		m.Unlock()
		m.RLock()
	}

	resp, err := _HTTPClient.Do(req)
	m.RUnlock()
	if err != nil {
		return nil, urlErrorWithOrigin(err)
	}
	defer resp.Body.Close()

	contents, err := io.ReadAll(resp.Body)

	if verbose {
		log.Debugf(log.Global, "HTTP status: %s, Code: %v",
			resp.Status,
			resp.StatusCode)
		log.Debugf(log.Global, "Raw response: %s", string(contents))
	}

	return contents, err
}

// urlErrorWithOrigin returns an HTTP client's error with its request URL cut down to its origin
func urlErrorWithOrigin(err error) error {
	var urlErr *url.Error
	if !errors.As(err, &urlErr) {
		return err
	}
	return &url.Error{Op: urlErr.Op, URL: URLOrigin(urlErr.URL), Err: urlErr.Err}
}

// InvalidURL is what URLOrigin returns for an address whose origin it cannot tell
const InvalidURL = "invalid URL"

// ErrInvalidURL says what an address needs for URLOrigin to tell its origin
var ErrInvalidURL = errors.New("it must be a URL with a scheme and host; special characters such as /, ? and # in its user and password must be escaped, and so must any @ after its host")

// URLOrigin returns the scheme and host of a URL, for logs, errors and replies that must not carry the credentials its
// other parts can hold, and nothing for an empty address. It returns InvalidURL for one without a scheme and host, or
// with an unescaped @ after its host, as an unescaped /, ? or # in a user or password ends the host early.
func URLOrigin(address string) string {
	if address == "" {
		return ""
	}
	u, err := url.Parse(address)
	if err != nil || u.Scheme == "" || u.Host == "" || strings.Contains(u.EscapedPath()+u.RawQuery+u.EscapedFragment(), "@") {
		return InvalidURL
	}
	return (&url.URL{Scheme: u.Scheme, Host: u.Host}).String()
}

// EncodeURLValues concatenates url values onto a url string and returns a
// string
func EncodeURLValues(urlPath string, values url.Values) string {
	u := urlPath
	if len(values) > 0 {
		u += "?" + values.Encode()
	}
	return u
}

// ExtractHostOrDefault extracts the hostname from an address string.
// If the host is empty, it defaults to "localhost".
func ExtractHostOrDefault(address string) string {
	host, _, _ := net.SplitHostPort(address)
	if host == "" {
		return "localhost"
	}
	return host
}

// ExtractPortOrDefault returns the port from an address string.
// If the port is empty, it defaults to 80.
func ExtractPortOrDefault(host string) int {
	_, port, _ := net.SplitHostPort(host)
	if port == "" {
		return 80
	}
	portInt, _ := strconv.Atoi(port)
	return portInt
}

// GetExecutablePath returns the executables launch path
func GetExecutablePath() (string, error) {
	ex, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.Dir(ex), nil
}

// GetDefaultDataDir returns the default data directory
// Windows - C:\Users\%USER%\AppData\Roaming\GoCryptoTrader
// Linux/Unix or OSX - $HOME/.gocryptotrader
func GetDefaultDataDir(env string) string {
	if env == "windows" {
		return filepath.Join(os.Getenv("APPDATA"), "GoCryptoTrader")
	}

	usr, err := user.Current()
	if err == nil {
		return filepath.Join(usr.HomeDir, ".gocryptotrader")
	}

	dir, err := os.UserHomeDir()
	if err != nil {
		log.Warnln(log.Global, "Environment variable unset, defaulting to current directory")
		dir = "."
	}
	return filepath.Join(dir, ".gocryptotrader")
}

// CreateDir creates a directory based on the supplied parameter
func CreateDir(dir string) error {
	_, err := os.Stat(dir)
	if !os.IsNotExist(err) {
		return nil
	}

	log.Warnf(log.Global, "Directory %s does not exist.. creating.\n", dir)
	return os.MkdirAll(dir, file.DefaultPermissionOctal)
}

// ChangePermission lists all the directories and files in an array
func ChangePermission(directory string) error {
	// Rooted so a symlink swapped in mid-walk cannot redirect the chmod outside the directory
	root, err := os.OpenRoot(directory)
	if err != nil {
		return err
	}
	defer root.Close()
	return fs.WalkDir(root.FS(), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Mode().Perm() != file.DefaultPermissionOctal {
			return root.Chmod(path, file.DefaultPermissionOctal)
		}
		return nil
	})
}

// AddPaddingOnUpperCase adds padding to a string when detecting an upper case letter. If
// there are multiple upper case items like `ThisIsHTTPExample`, it will only
// pad between like this `This Is HTTP Example`.
func AddPaddingOnUpperCase(s string) string {
	if s == "" {
		return ""
	}
	var result []string
	left := 0
	for x := range s {
		if x == 0 {
			continue
		}

		if unicode.IsUpper(rune(s[x])) {
			if !unicode.IsUpper(rune(s[x-1])) {
				result = append(result, s[left:x])
				left = x
			}
		} else if x > 1 && unicode.IsUpper(rune(s[x-1])) {
			if s[left:x-1] == "" {
				continue
			}
			result = append(result, s[left:x-1])
			left = x - 1
		}
	}
	result = append(result, s[left:])
	return strings.Join(result, " ")
}

// fmtError holds a formatted msg and the errors which formatted it
type fmtError struct {
	errs []error
	msg  string
}

// multiError holds errors as a slice
type multiError struct {
	errs []error
}

type unwrappable interface {
	Unwrap() []error
	Error() string
}

// AppendError appends an error to a list of exesting errors
// Either argument may be:
// * A vanilla error
// * An error implementing Unwrap() []error e.g. fmt.Errorf("%w: %w")
// * nil
// The result will be an error which may be a multiError if multipleErrors were found
func AppendError(original, incoming error) error {
	if incoming == nil {
		return original
	}
	if original == nil {
		return incoming
	}
	if u, ok := incoming.(unwrappable); ok {
		incoming = &fmtError{
			errs: u.Unwrap(),
			msg:  u.Error(),
		}
	}
	switch v := original.(type) {
	case *multiError:
		v.errs = append(v.errs, incoming)
		return v
	case unwrappable:
		original = &fmtError{
			errs: v.Unwrap(),
			msg:  v.Error(),
		}
	}
	return &multiError{
		errs: append([]error{original}, incoming),
	}
}

func (e *fmtError) Error() string {
	return e.msg
}

func (e *fmtError) Unwrap() []error {
	return e.errs
}

// Error displays all errors comma separated
func (e *multiError) Error() string {
	allErrors := make([]string, len(e.errs))
	for x := range e.errs {
		allErrors[x] = e.errs[x].Error()
	}
	return strings.Join(allErrors, ", ")
}

// Unwrap returns all of the errors in the multiError
func (e *multiError) Unwrap() []error {
	errs := make([]error, 0, len(e.errs))
	for _, e := range e.errs {
		switch v := e.(type) {
		case unwrappable:
			errs = append(errs, unwrapDeep(v)...)
		default:
			errs = append(errs, v)
		}
	}
	return errs
}

// unwrapDeep walks down a stack of nested fmt.Errorf("%w: %w") errors
// This is necessary since fmt.wrapErrors doesn't flatten the error slices
func unwrapDeep(err unwrappable) []error {
	var n []error
	for _, e := range err.Unwrap() {
		if u, ok := e.(unwrappable); ok {
			n = append(n, u.Unwrap()...)
		} else {
			n = append(n, e)
		}
	}
	return n
}

// ExcludeError returns a new error excluding any errors matching excl
// For a standard error it will either return the error unchanged or nil
// For an error which implements Unwrap() []error it will remove any errors matching excl and return the remaining errors or nil
// Any non-error messages and formatting from fmt.Errorf will be lost; This function is written for conditions
func ExcludeError(err, excl error) error {
	if u, ok := err.(unwrappable); ok {
		var n error
		for _, e := range unwrapDeep(u) {
			if !errors.Is(e, excl) {
				n = AppendError(n, e)
			}
		}
		return n
	}
	if errors.Is(err, excl) {
		return nil
	}
	return err
}

// ErrorCollector allows collecting a stream of errors from concurrent go routines
type ErrorCollector struct {
	errs error
	wg   sync.WaitGroup
	m    sync.Mutex
}

// Collect waits for the internal wait group to be done and returns an error collection
// State is reset after each Collect, so successive calls are okay
func (e *ErrorCollector) Collect() (errs error) {
	e.wg.Wait()
	e.m.Lock()
	defer func() { e.errs = nil; e.m.Unlock() }()
	return e.errs
}

// Go runs a function in a goroutine and collects any error it returns
func (e *ErrorCollector) Go(f func() error) {
	if err := NilGuard(f); err != nil {
		panic(err)
	}
	e.wg.Go(func() {
		if err := f(); err != nil {
			e.m.Lock()
			e.errs = AppendError(e.errs, err)
			e.m.Unlock()
		}
	})
}

// StartEndTimeCheck provides some basic checks which occur
// frequently in the codebase
func StartEndTimeCheck(start, end time.Time) error {
	if start.IsZero() || start.Equal(zeroValueUnix) {
		return fmt.Errorf("start %w", ErrDateUnset)
	}
	if end.IsZero() || end.Equal(zeroValueUnix) {
		return fmt.Errorf("end %w", ErrDateUnset)
	}
	if start.After(end) {
		return ErrStartAfterEnd
	}
	if start.Equal(end) {
		return ErrStartEqualsEnd
	}
	if start.After(time.Now()) {
		return ErrStartAfterTimeNow
	}

	return nil
}

// StartEndTimeCheckSkipZero checks a time range with StartEndTimeCheck when both its start and end are set, and returns
// nil when either is zero, for requests whose start and end are optional
func StartEndTimeCheckSkipZero(start, end time.Time) error {
	if start.IsZero() || end.IsZero() {
		return nil
	}
	return StartEndTimeCheck(start, end)
}

// UnixMilliParam returns a time as the Unix milliseconds an unsigned request param takes: zero for the zero time,
// which an omitempty param leaves unsent, and an error for a time before 1970 or after the last millisecond an int64
// holds, which would wrap
func UnixMilliParam(t time.Time) (uint64, error) {
	if t.IsZero() {
		return 0, nil
	}
	if t.Before(zeroValueUnix) {
		return 0, fmt.Errorf("%w: %s", ErrTimeBeforeUnixEpoch, t)
	}
	if t.After(lastUnixMilliTime) {
		return 0, fmt.Errorf("%w: %s", ErrTimeTooLate, t)
	}
	return uint64(t.UnixMilli()), nil
}

// UnixNanoParam returns a time as the Unix nanoseconds an unsigned request param takes: zero for the zero time, which
// an omitempty param leaves unsent, and an error for a time before 1970 or after 2262-04-11T23:47:16.854775807Z, the
// last nanosecond an int64 holds, which would wrap
func UnixNanoParam(t time.Time) (uint64, error) {
	if t.IsZero() {
		return 0, nil
	}
	if t.Before(zeroValueUnix) {
		return 0, fmt.Errorf("%w: %s", ErrTimeBeforeUnixEpoch, t)
	}
	if t.After(lastUnixNanoTime) {
		return 0, fmt.Errorf("%w: %s", ErrTimeTooLate, t)
	}
	return uint64(t.UnixNano()), nil
}

// SetTimeWindowParams checks a request's optional start and end times and sets each under its param name, converted by
// toParam, such as UnixMilliParam. The zero time is left unset, and a window it refuses sets neither
func SetTimeWindowParams(params url.Values, startName string, start time.Time, endName string, end time.Time, toParam func(time.Time) (uint64, error)) error {
	if err := StartEndTimeCheckSkipZero(start, end); err != nil {
		return err
	}
	startParam, err := toParam(start)
	if err != nil {
		return err
	}
	endParam, err := toParam(end)
	if err != nil {
		return err
	}
	if !start.IsZero() {
		params.Set(startName, strconv.FormatUint(startParam, 10))
	}
	if !end.IsZero() {
		params.Set(endName, strconv.FormatUint(endParam, 10))
	}
	return nil
}

// GenerateRandomString generates a random string provided a length and list of Character types { SmallLetters, CapitalLetters, NumberCharacters}.
// if no characters are provided, the function uses a NumberCharacters(string of numeric characters).
func GenerateRandomString(length uint, characters ...string) (string, error) {
	if length == 0 {
		return "", errors.New("invalid length, length must be non-zero positive integer")
	}
	b := make([]byte, length)
	chars := strings.ReplaceAll(strings.Join(characters, ""), " ", "")
	if chars == "" && len(characters) != 0 {
		return "", errors.New("invalid characters, character must not be empty")
	} else if chars == "" {
		chars = NumberCharacters
	}
	for i := range b {
		nBig, err := rand.Int(rand.Reader, big.NewInt(int64(len(chars))))
		if err != nil {
			return "", err
		}
		n := nBig.Int64()
		b[i] = chars[n]
	}
	return string(b), nil
}

// GetTypeAssertError returns additional information for when an assertion failure
// occurs.
// fieldDescription is an optional way to return what the affected field was for
func GetTypeAssertError(required string, received any, fieldDescription ...string) error {
	var description string
	if len(fieldDescription) > 0 {
		description = " for: " + strings.Join(fieldDescription, ", ")
	}
	return fmt.Errorf("%w from %T to %s%s", ErrTypeAssertFailure, received, required, description)
}

// Batch takes a slice type and converts it into a slice of containing slices of length batchSize, and any remainder in the final batch
// batchSize <= 0 will return the entire input slice in one batch
func Batch[S ~[]E, E any](blobs S, batchSize int) []S {
	if len(blobs) == 0 {
		return []S{}
	}
	blobs = slices.Clone(blobs)
	if batchSize <= 0 {
		return []S{blobs}
	}
	return slices.Collect(slices.Chunk(blobs, batchSize))
}

// SortStrings takes a slice of fmt.Stringer implementers and returns a new ascending sorted slice
func SortStrings[S ~[]E, E fmt.Stringer](x S) S {
	n := slices.Clone(x)
	slices.SortFunc(n, func(a, b E) int {
		return strings.Compare(a.String(), b.String())
	})
	return n
}

// Counter is a thread-safe counter.
type Counter struct {
	n atomic.Int64 // private so you can't use counter as a value type
}

// IncrementAndGet returns the next count after incrementing.
func (c *Counter) IncrementAndGet() int64 {
	newID := c.n.Add(1)
	// Handle overflow by resetting the counter to 1 if it becomes negative
	if newID < 0 {
		c.n.Store(1)
		return 1
	}
	return newID
}

// SetIfZero sets the value of p to def if p is the zero value for its type and returns true if it was set
func SetIfZero[T comparable](p *T, def T) bool {
	var zero T
	if *p != zero {
		return false
	}
	*p = def
	return true
}

// contextKeys is replaced rather than appended to, so FreezeContext can read it without a lock on every message
var (
	contextKeys   atomic.Pointer[[]any]
	contextKeysMu sync.Mutex
)

// RegisterContextKey registers a key to be captured by FreezeContext
func RegisterContextKey(key any) {
	contextKeysMu.Lock()
	defer contextKeysMu.Unlock()
	var keys []any
	if p := contextKeys.Load(); p != nil {
		keys = *p
	}
	if !slices.Contains(keys, key) {
		keys = append(slices.Clip(keys), key)
		contextKeys.Store(&keys)
	}
}

// FrozenContext holds captured context values
type FrozenContext map[any]any

// FreezeContext captures values from the context for registered keys
// It returns nil when the context holds none of them
func FreezeContext(ctx context.Context) FrozenContext {
	keys := contextKeys.Load()
	if keys == nil {
		return nil
	}
	var values FrozenContext
	for _, key := range *keys {
		if val := ctx.Value(key); val != nil {
			if values == nil {
				values = make(FrozenContext, len(*keys))
			}
			values[key] = val
		}
	}
	return values
}

// ThawContext creates a new context from the frozen context using context.Background() as parent
func ThawContext(fc FrozenContext) context.Context {
	return MergeContext(context.Background(), fc)
}

// MergeContext adds the frozen values to an existing context
func MergeContext(ctx context.Context, fc FrozenContext) context.Context {
	if fc == nil && ctx != nil {
		return ctx
	}
	return &mergedContext{Context: ctx, frozen: fc}
}

// mergedContext is a context that has merged values from a frozen context and a parent context.
// frozen values are stored in FrozenContext instead of nested context.WithValue because of the performance of calling WithValue N+ times on messages being frozen
type mergedContext struct {
	context.Context //nolint:containedctx // mergedContext implements context.Context
	frozen          FrozenContext
}

func (m *mergedContext) Value(key any) any {
	if val, ok := m.frozen[key]; ok {
		return val
	}
	return m.Context.Value(key)
}

// Seen is a generic set-like type that tracks whether items of type T have been seen before.
// It is not safe for concurrent use without external synchronisation.
type Seen[T comparable] map[T]bool

// CheckAndRecord reports whether item has been seen before, and records it if not.
// An entry stored as false counts as unseen.
// When sharing a Seen instance, callers must synchronise the entire CheckAndRecord call and any direct map access.
func (s Seen[T]) CheckAndRecord(item T) bool {
	if s[item] {
		return true
	}
	s[item] = true
	return false
}
