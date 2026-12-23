package common

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common/file"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
)

func TestSendHTTPRequest(t *testing.T) {
	// t.Parallel() not used to maintain code coverage for assigning the default
	// HTTPClient.
	methodPost := "pOst"
	methodGet := "GeT"
	methodDelete := "dEleTe"
	methodGarbage := "ding"

	headers := make(map[string]string)
	headers["Content-Type"] = "application/x-www-form-urlencoded"

	type received struct{ method, userAgent string }
	var (
		mu       sync.Mutex
		requests []received
	)
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		requests = append(requests, received{method: r.Method, userAgent: r.Header.Get("User-Agent")})
	}))
	t.Cleanup(server.Close)

	_, err := SendHTTPRequest(t.Context(),
		methodGarbage, server.URL, headers,
		strings.NewReader(""), true,
	)
	if err == nil {
		t.Error("Expected error 'invalid HTTP method specified'")
	}
	_, err = SendHTTPRequest(t.Context(),
		methodPost, server.URL, headers,
		strings.NewReader(""), true,
	)
	if err != nil {
		t.Error(err)
	}
	_, err = SendHTTPRequest(t.Context(),
		methodGet, server.URL, headers,
		strings.NewReader(""), true,
	)
	if err != nil {
		t.Error(err)
	}

	err = SetHTTPUserAgent("GCTbot/1337.69 (+http://www.lol.com/)")
	require.NoError(t, err)

	_, err = SendHTTPRequest(t.Context(),
		methodDelete, server.URL, headers,
		strings.NewReader(""), true,
	)
	if err != nil {
		t.Error(err)
	}
	_, err = SendHTTPRequest(t.Context(),
		methodGet, ":missingprotocolscheme", headers,
		strings.NewReader(""), true,
	)
	if err == nil {
		t.Error("Common HTTPRequest accepted missing protocol")
	}
	_, err = SendHTTPRequest(t.Context(),
		methodGet, "test://unsupportedprotocolscheme", headers,
		strings.NewReader(""), true,
	)
	if err == nil {
		t.Error("Common HTTPRequest accepted invalid protocol")
	}

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, requests, 3, "the server must receive the three valid requests")
	assert.Equal(t, http.MethodPost, requests[0].method, "the first request should be a POST")
	assert.Equal(t, http.MethodGet, requests[1].method, "the second request should be a GET")
	assert.Equal(t, http.MethodDelete, requests[2].method, "the third request should be a DELETE")
	assert.Equal(t, "GCTbot/1337.69 (+http://www.lol.com/)", requests[2].userAgent, "the request after SetHTTPUserAgent should carry its user agent")
}

func TestSetHTTPClientWithTimeout(t *testing.T) {
	t.Parallel()
	err := SetHTTPClientWithTimeout(-0)
	require.ErrorIs(t, err, errCannotSetInvalidTimeout)

	err = SetHTTPClientWithTimeout(time.Second * 15)
	require.NoError(t, err)
}

func TestSetHTTPUserAgent(t *testing.T) {
	t.Parallel()
	err := SetHTTPUserAgent("")
	require.ErrorIs(t, err, errUserAgentInvalid)

	err = SetHTTPUserAgent("testy test")
	require.NoError(t, err)
}

func TestSetHTTPClient(t *testing.T) {
	t.Parallel()
	err := SetHTTPClient(nil)
	require.ErrorIs(t, err, errHTTPClientInvalid)

	err = SetHTTPClient(new(http.Client))
	require.NoError(t, err)
}

func TestIsEnabled(t *testing.T) {
	t.Parallel()
	expected := "Enabled"
	actual := IsEnabled(true)
	if actual != expected {
		t.Errorf("Expected %s. Actual %s", expected, actual)
	}

	expected = "Disabled"
	actual = IsEnabled(false)
	if actual != expected {
		t.Errorf("Expected %s. Actual %s", expected, actual)
	}
}

func TestIsValidCryptoAddress(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, addr, code string
		err              error
	}{
		{"Valid BTC legacy", "1Mz7153HMuxXTuR2R1t78mGSdzaAtNbBWX", "bTC", nil},
		{"Valid BTC bech32", "bc1qw508d6qejxtdg4y5r3zarvaly0c5xw7kv8f3t4", "bTC", nil},
		{"Invalid BTC (too long)", "an84characterslonghumanreadablepartthatcontainsthenumber1andtheexcludedcharactersbio1569pvx", "bTC", ErrAddressIsEmptyOrInvalid},
		{"Valid BTC bech32 (longer)", "bc1qc7slrfxkknqcq2jevvvkdgvrt8080852dfjewde450xdlk4ugp7szw5tk9", "bTC", nil},
		{"Invalid BTC (starts with 0)", "0Mz7153HMuxXTuR2R1t78mGSdzaAtNbBWX", "bTC", ErrAddressIsEmptyOrInvalid},
		{"Invalid LTC (BTC address)", "1Mz7153HMuxXTuR2R1t78mGSdzaAtNbBWX", "lTc", ErrAddressIsEmptyOrInvalid},
		{"Valid LTC", "3CDJNfdWX8m2NwuGUV3nhXHXEeLygMXoAj", "lTc", nil},
		{"Invalid LTC (starts with N)", "NCDJNfdWX8m2NwuGUV3nhXHXEeLygMXoAj", "lTc", ErrAddressIsEmptyOrInvalid},
		{"Valid ETH", "0xb794f5ea0ba39494ce839613fffba74279579268", "eth", nil},
		{"Valid ETH (EIP-55 mixed case)", "0x5aAeb6053F3E94C9b9A09f33669435E7Ef1BeAed", "eth", nil},
		{"Valid ETH (upper case)", "0x52908400098527886E0F7030069857D2E4169EE7", "eth", nil},
		{"Invalid ETH (starts with xx)", "xxb794f5ea0ba39494ce839613fffba74279579268", "eth", ErrAddressIsEmptyOrInvalid},
		{"Invalid ETH (non-hex character)", "0xg794f5ea0ba39494ce839613fffba74279579268", "eth", ErrAddressIsEmptyOrInvalid},
		{"Invalid ETH (39 hex characters)", "0xb794f5ea0ba39494ce839613fffba7427957926", "eth", ErrAddressIsEmptyOrInvalid},
		{"Invalid ETH (41 hex characters)", "0xb794f5ea0ba39494ce839613fffba742795792680", "eth", ErrAddressIsEmptyOrInvalid},
		{"Invalid ETH (42 hex characters)", "0xb794f5ea0ba39494ce839613fffba7427957926800", "eth", ErrAddressIsEmptyOrInvalid},
		{"Invalid ETH (upper-case non-hex character)", "0xb794f5ea0ba39494ce839613fffba7427957926G", "eth", ErrAddressIsEmptyOrInvalid},
		{"Invalid ETH (no 0x prefix)", "b794f5ea0ba39494ce839613fffba74279579268", "eth", ErrAddressIsEmptyOrInvalid},
		{"Invalid ETH (ethereum: URI prefix)", "ethereum:0xb794f5ea0ba39494ce839613fffba74279579268", "eth", ErrAddressIsEmptyOrInvalid},
		{"Unsupported crypto", "xxb794f5ea0ba39494ce839613fffba74279579268", "wif", ErrUnsupportedCryptocurrency},
		{"Empty address", "", "btc", ErrAddressIsEmptyOrInvalid},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.ErrorIs(t, IsValidCryptoAddress(tc.addr, tc.code), tc.err)
		})
	}
}

func TestSliceDifference(t *testing.T) {
	t.Parallel()

	assert.ElementsMatch(t, []string{"world", "go"}, SliceDifference([]string{"hello", "world"}, []string{"hello", "go"}))
	assert.ElementsMatch(t, []int64{1, 2, 5, 6}, SliceDifference([]int64{1, 2, 3, 4}, []int64{3, 4, 5, 6}))
	assert.ElementsMatch(t, []float64{1.1, 4.4}, SliceDifference([]float64{1.1, 2.2, 3.3}, []float64{2.2, 3.3, 4.4}))
	type mixedType struct {
		A string
		B int
	}
	assert.ElementsMatch(t, []mixedType{{"A", 1}, {"D", 4}}, SliceDifference([]mixedType{{"A", 1}, {"B", 2}, {"C", 3}}, []mixedType{{"B", 2}, {"C", 3}, {"D", 4}}))
	assert.ElementsMatch(t, []int{1, 2, 3}, SliceDifference([]int{}, []int{1, 2, 3}))
	assert.ElementsMatch(t, []int{1, 2, 3}, SliceDifference([]int{1, 2, 3}, []int{}))
	assert.Empty(t, SliceDifference([]int{}, []int{}))
}

func TestStringSliceContains(t *testing.T) {
	t.Parallel()
	originalHaystack := []string{"hello", "world", "USDT", "Contains", "string"}
	assert.True(t, StringSliceContains(originalHaystack, "USD"), "Should contain 'USD'")
	assert.False(t, StringSliceContains(originalHaystack, "thing"), "Should not contain 'thing'")
}

func TestStringSliceCompareInsensitive(t *testing.T) {
	t.Parallel()
	originalHaystack := []string{"hello", "WoRld", "USDT", "Contains", "string"}
	assert.False(t, StringSliceCompareInsensitive(originalHaystack, "USD"), "Should not contain 'USD'")
	assert.True(t, StringSliceCompareInsensitive(originalHaystack, "WORLD"), "Should find 'WoRld'")
}

func TestStringSliceContainsInsensitive(t *testing.T) {
	t.Parallel()
	originalHaystack := []string{"bLa", "BrO", "sUp"}
	assert.True(t, StringSliceContainsInsensitive(originalHaystack, "Bla"), "Should contain 'Bla'")
	assert.False(t, StringSliceContainsInsensitive(originalHaystack, "ning"), "Should not contain 'ning'")
}

func TestYesOrNo(t *testing.T) {
	t.Parallel()
	if !YesOrNo("y") {
		t.Error("Common YesOrNo Error.")
	}
	if !YesOrNo("yes") {
		t.Error("Common YesOrNo Error.")
	}
	if YesOrNo("ding") {
		t.Error("Common YesOrNo Error.")
	}
}

func TestEncodeURLValues(t *testing.T) {
	t.Parallel()
	urlstring := "https://www.test.com"
	expectedOutput := `https://www.test.com?env=TEST%2FDATABASE&format=json`
	values := url.Values{}
	values.Set("format", "json")
	values.Set("env", "TEST/DATABASE")

	output := EncodeURLValues(urlstring, values)
	if output != expectedOutput {
		t.Error("common EncodeURLValues error")
	}
}

func TestExtractHostOrDefault(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "localhost", ExtractHostOrDefault("localhost:1337"))
	assert.Equal(t, "localhost", ExtractHostOrDefault(":1337"))
	assert.Equal(t, "192.168.1.100", ExtractHostOrDefault("192.168.1.100:1337"))
}

func TestExtractPortOrDefault(t *testing.T) {
	t.Parallel()

	assert.Equal(t, 1337, ExtractPortOrDefault("localhost:1337"))
	assert.Equal(t, 80, ExtractPortOrDefault("localhost"))
}

func TestGetExecutablePath(t *testing.T) {
	t.Parallel()
	if _, err := GetExecutablePath(); err != nil {
		t.Errorf("Common GetExecutablePath. Error: %s", err)
	}
}

func TestGetDefaultDataDir(t *testing.T) {
	switch runtime.GOOS {
	case "windows":
		dir, ok := os.LookupEnv("APPDATA")
		if !ok {
			t.Fatal("APPDATA is not set")
		}
		dir = filepath.Join(dir, "GoCryptoTrader")
		actualOutput := GetDefaultDataDir(runtime.GOOS)
		if actualOutput != dir {
			t.Fatalf("Unexpected result. Got: %v Expected: %v", actualOutput, dir)
		}
	default:
		var dir string
		usr, err := user.Current()
		if err == nil {
			dir = usr.HomeDir
		} else {
			var err error
			dir, err = os.UserHomeDir()
			if err != nil {
				dir = "."
			}
		}
		dir = filepath.Join(dir, ".gocryptotrader")
		actualOutput := GetDefaultDataDir(runtime.GOOS)
		if actualOutput != dir {
			t.Fatalf("Unexpected result. Got: %v Expected: %v", actualOutput, dir)
		}
	}
}

func TestCreateDir(t *testing.T) {
	switch runtime.GOOS {
	case "windows":
		// test for looking up an invalid directory
		err := CreateDir("")
		if err == nil {
			t.Fatal("expected err due to invalid path, but got nil")
		}

		// test for a directory that exists
		dir, ok := os.LookupEnv("TEMP")
		if !ok {
			t.Fatal("LookupEnv failed. TEMP is not set")
		}
		err = CreateDir(dir)
		if err != nil {
			t.Fatalf("CreateDir failed. Err: %v", err)
		}

		// test for creating a directory
		dir, ok = os.LookupEnv("APPDATA")
		if !ok {
			t.Fatal("LookupEnv failed. APPDATA is not set")
		}
		dir = filepath.Join(dir, "GoCryptoTrader", "TestFileASDFG")
		err = CreateDir(dir)
		if err != nil {
			t.Fatalf("CreateDir failed. Err: %v", err)
		}
		err = os.Remove(dir)
		if err != nil {
			t.Fatalf("Failed to remove file. Err: %v", err)
		}
	default:
		err := CreateDir("")
		if err == nil {
			t.Fatal("expected err due to invalid path, but got nil")
		}

		dir := "/home"
		err = CreateDir(dir)
		if err != nil {
			t.Fatalf("CreateDir failed. Err: %v", err)
		}
		var ok bool
		dir, ok = os.LookupEnv("HOME")
		if !ok {
			t.Fatal("LookupEnv of HOME failed")
		}
		dir = filepath.Join(dir, ".gocryptotrader", "TestFileASFG")
		err = CreateDir(dir)
		if err != nil {
			t.Errorf("CreateDir failed. Err: %s", err)
		}
		err = os.Remove(dir)
		if err != nil {
			t.Fatalf("Failed to remove file. Err: %v", err)
		}
	}
}

func TestChangePermission(t *testing.T) {
	t.Parallel()
	testDir := filepath.Join(os.TempDir(), "TestFileASDFGHJ")
	switch runtime.GOOS {
	case "windows":
		err := ChangePermission("*")
		if err == nil {
			t.Fatal("expected an error on non-existent path")
		}
		err = os.Mkdir(testDir, 0o777)
		if err != nil {
			t.Fatalf("Mkdir failed. Err: %v", err)
		}
		err = ChangePermission(testDir)
		if err != nil {
			t.Fatalf("ChangePerm was unsuccessful. Err: %v", err)
		}
		_, err = os.Stat(testDir)
		if err != nil {
			t.Fatalf("os.Stat failed. Err: %v", err)
		}
		err = os.Remove(testDir)
		if err != nil {
			t.Fatalf("os.Remove failed. Err: %v", err)
		}
	default:
		err := ChangePermission("")
		if err == nil {
			t.Fatal("expected an error on non-existent path")
		}
		err = os.Mkdir(testDir, 0o777)
		if err != nil {
			t.Fatalf("Mkdir failed. Err: %v", err)
		}
		err = ChangePermission(testDir)
		if err != nil {
			t.Fatalf("ChangePerm was unsuccessful. Err: %v", err)
		}
		var a os.FileInfo
		a, err = os.Stat(testDir)
		if err != nil {
			t.Fatalf("os.Stat failed. Err: %v", err)
		}
		if a.Mode().Perm() != file.DefaultPermissionOctal {
			t.Fatalf("expected file permissions differ. expecting file.DefaultPermissionOctal got %#o", a.Mode().Perm())
		}
		err = os.Remove(testDir)
		if err != nil {
			t.Fatalf("os.Remove failed. Err: %v", err)
		}
	}
}

func TestChangePermissionSymlinks(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation requires elevated privileges on Windows")
	}
	tempDir := t.TempDir()
	target := filepath.Join(tempDir, "target")
	require.NoError(t, os.Mkdir(target, 0o750), "Mkdir must not error")
	require.NoError(t, os.WriteFile(filepath.Join(target, "a.txt"), []byte("hello"), 0o600), "WriteFile must not error")
	require.NoError(t, os.Symlink("a.txt", filepath.Join(target, "inner.txt")), "Symlink must not error")
	require.NoError(t, ChangePermission(target), "ChangePermission must not error for a symlink resolving inside the tree")

	outside := filepath.Join(tempDir, "outside.txt")
	require.NoError(t, os.WriteFile(outside, []byte("secret"), 0o600), "WriteFile must not error")
	require.NoError(t, os.Symlink(outside, filepath.Join(target, "escape.txt")), "Symlink must not error")
	assert.ErrorContains(t, ChangePermission(target), "escapes from parent", "ChangePermission should reject a symlink resolving outside the tree")

	fi, err := os.Stat(outside)
	require.NoError(t, err, "Stat must not error")
	assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm(), "the file outside the tree should keep its permissions")
}

func TestAddPaddingOnUpperCase(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		Supplied string
		Expected string
	}{
		{
			// empty
		},
		{
			Supplied: "ExpectedHTTPRainbow",
			Expected: "Expected HTTP Rainbow",
		},
		{
			Supplied: "SmellyCatSmellsBad",
			Expected: "Smelly Cat Smells Bad",
		},
		{
			Supplied: "Gronk",
			Expected: "Gronk",
		},
	}

	for x := range testCases {
		if received := AddPaddingOnUpperCase(testCases[x].Supplied); received != testCases[x].Expected {
			t.Fatalf("received '%v' but expected '%v'", received, testCases[x].Expected)
		}
	}
}

func TestErrors(t *testing.T) {
	t.Parallel()

	e1 := errors.New("inconsistent gravity")
	e2 := errors.New("barely marginal interest in your story")
	e3 := errors.New("error making dinner")
	e4 := errors.New("inconsistent gravy")
	e5 := errors.New("add vodka")

	// Nil tests
	assert.NoError(t, AppendError(nil, nil), "Append nil to nil should nil")
	assert.Same(t, AppendError(e1, nil), e1, "Append nil to e1 should e1")
	assert.Same(t, AppendError(nil, e2), e2, "Append e2 to nil should e2")

	// Vanilla error tests
	err := AppendError(AppendError(AppendError(nil, e1), e2), e1)
	assert.ErrorContains(t, err, "inconsistent gravity, barely marginal interest in your story, inconsistent gravity", "Should format consistently")
	assert.ErrorIs(t, err, e1, "Should have inconsistent gravity")
	assert.ErrorIs(t, err, e2, "Should be bored by your witty tales")

	err = ExcludeError(err, e2)
	assert.ErrorIs(t, err, e1, "Should still be bored")
	assert.NotErrorIs(t, err, e2, "Should not be an e2")
	me, ok := err.(*multiError)
	if assert.True(t, ok, "Should be a multiError") {
		assert.Len(t, me.errs, 2, "Should only have 2 errors")
	}
	err = ExcludeError(err, e1)
	assert.NoError(t, err, "Error should be empty")
	err = ExcludeError(err, e1)
	assert.NoError(t, err, "Excluding a nil error should be okay")

	// Wrapped error tests
	err = fmt.Errorf("%w: %w", e3, fmt.Errorf("%w: %w", e4, e5))
	assert.ErrorIs(t, ExcludeError(err, e4), e3, "Excluding e4 should retain e3")
	assert.ErrorIs(t, ExcludeError(err, e4), e5, "Excluding e4 should retain the vanilla co-wrapped e5")
	assert.NotErrorIs(t, ExcludeError(err, e4), e4, "e4 should be excluded")
	assert.ErrorIs(t, ExcludeError(err, e5), e3, "Excluding e5 should retain e3")
	assert.ErrorIs(t, ExcludeError(err, e5), e4, "Excluding e5 should retain the vanilla co-wrapped e4")
	assert.NotErrorIs(t, ExcludeError(err, e5), e5, "e5 should be excluded")

	// Hybrid tests
	err = AppendError(fmt.Errorf("%w: %w", e4, e5), e3)
	assert.ErrorIs(t, ExcludeError(err, e4), e3, "Excluding e4 should retain e3")
	assert.ErrorIs(t, ExcludeError(err, e4), e5, "Excluding e4 should retain the vanilla co-wrapped e5")
	assert.NotErrorIs(t, ExcludeError(err, e4), e4, "e4 should be excluded")
	assert.ErrorIs(t, ExcludeError(err, e5), e3, "Excluding e5 should retain e3")
	assert.ErrorIs(t, ExcludeError(err, e5), e4, "Excluding e5 should retain the vanilla co-wrapped e4")
	assert.NotErrorIs(t, ExcludeError(err, e5), e5, "e4 should be excluded")

	// Formatting retention
	err = AppendError(e1, fmt.Errorf("%w: Run out of %q: %w", e3, "sausages", e5))
	assert.ErrorIs(t, err, e1, "Should be an e1")
	assert.ErrorIs(t, err, e3, "Should be an e3")
	assert.ErrorIs(t, err, e5, "Should be an e5")
	assert.ErrorContains(t, err, "sausages", "Should know about secret sausages")
}

func TestParseStartEndDate(t *testing.T) {
	t.Parallel()
	pt := time.Date(1999, 1, 1, 0, 0, 0, 0, time.Local)
	ft := time.Date(2222, 1, 1, 0, 0, 0, 0, time.Local)
	et := time.Date(2020, 1, 1, 1, 0, 0, 0, time.Local)
	nt := time.Time{}

	err := StartEndTimeCheck(nt, nt)
	assert.ErrorIs(t, err, ErrDateUnset)

	err = StartEndTimeCheck(et, nt)
	assert.ErrorIs(t, err, ErrDateUnset)

	err = StartEndTimeCheck(et, zeroValueUnix)
	assert.ErrorIs(t, err, ErrDateUnset)

	err = StartEndTimeCheck(zeroValueUnix, et)
	assert.ErrorIs(t, err, ErrDateUnset)

	err = StartEndTimeCheck(et, et)
	assert.ErrorIs(t, err, ErrStartEqualsEnd)

	err = StartEndTimeCheck(et, pt)
	assert.ErrorIs(t, err, ErrStartAfterEnd)

	err = StartEndTimeCheck(ft, ft.Add(time.Hour))
	assert.ErrorIs(t, err, ErrStartAfterTimeNow)

	err = StartEndTimeCheck(pt, et)
	assert.NoError(t, err)
}

func TestStartEndTimeCheckSkipZero(t *testing.T) {
	t.Parallel()
	past := time.Date(1999, 1, 1, 0, 0, 0, 0, time.UTC)
	start := time.Date(2020, 1, 1, 1, 0, 0, 0, time.UTC)
	future := time.Date(2222, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name       string
		start, end time.Time
		err        error
	}{
		{name: "both unset", start: time.Time{}, end: time.Time{}},
		{name: "start unset", start: time.Time{}, end: start},
		{name: "end unset", start: start, end: time.Time{}},
		{name: "start unset and end in the future", start: time.Time{}, end: future},
		{name: "start in the future and end unset", start: future, end: time.Time{}},
		{name: "start before end", start: past, end: start},
		{name: "start after end", start: start, end: past, err: ErrStartAfterEnd},
		{name: "start equals end", start: start, end: start, err: ErrStartEqualsEnd},
		{name: "start after the current time", start: future, end: future.Add(time.Hour), err: ErrStartAfterTimeNow},
		{name: "start at the Unix epoch is checked", start: zeroValueUnix, end: start, err: ErrDateUnset},
		{name: "end at the Unix epoch is checked", start: start, end: zeroValueUnix, err: ErrDateUnset},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := StartEndTimeCheckSkipZero(tc.start, tc.end)
			if tc.err == nil {
				assert.NoError(t, err, "StartEndTimeCheckSkipZero should not error")
				return
			}
			assert.ErrorIs(t, err, tc.err, "StartEndTimeCheckSkipZero should return the expected error")
		})
	}
}

func TestGetAssertError(t *testing.T) {
	err := GetTypeAssertError("*[]string", float64(0))
	if err.Error() != "type assert failure from float64 to *[]string" {
		t.Fatal(err)
	}

	err = GetTypeAssertError("<nil>", nil)
	if err.Error() != "type assert failure from <nil> to <nil>" {
		t.Fatal(err)
	}

	err = GetTypeAssertError("bruh", struct{}{})
	require.ErrorIs(t, err, ErrTypeAssertFailure)

	err = GetTypeAssertError("string", struct{}{})
	if err.Error() != "type assert failure from struct {} to string" {
		t.Errorf("unexpected error message: %v", err)
	}

	err = GetTypeAssertError("string", struct{}{}, "bidSize")
	if err.Error() != "type assert failure from struct {} to string for: bidSize" {
		t.Errorf("unexpected error message: %v", err)
	}
}

func TestMatchesEmailPattern(t *testing.T) {
	success := MatchesEmailPattern("someone semail")
	if success {
		t.Error("MatchesEmailPattern() unexpected test validation result")
	}
	success = MatchesEmailPattern("someone esemail@gmail")
	if success {
		t.Error("MatchesEmailPattern() unexpected test validation result")
	}
	success = MatchesEmailPattern("123@gmail")
	if !success {
		t.Error("MatchesEmailPattern() unexpected test validation result")
	}
	success = MatchesEmailPattern("someonesemail@email.com")
	if !success {
		t.Error("MatchesEmailPattern() unexpected test validation result")
	}
}

func TestUnixMilliParam(t *testing.T) {
	t.Parallel()
	west := time.FixedZone("UTC-5", -5*60*60)
	for _, tc := range []struct {
		name string
		t    time.Time
		exp  uint64
		err  error
	}{
		{name: "zero time"},
		{name: "after the epoch", t: time.UnixMilli(1700000000123), exp: 1700000000123},
		{name: "before the epoch", t: time.UnixMilli(-1), err: ErrTimeBeforeUnixEpoch},
		{name: "the epoch", t: time.Unix(0, 0)},
		{name: "the epoch in a zone west of UTC", t: time.Unix(0, 0).In(west)},
		{name: "a nanosecond before the epoch", t: time.Unix(0, -1), err: ErrTimeBeforeUnixEpoch},
		{name: "a nanosecond after the epoch", t: time.Unix(0, 1)},
		{name: "the zero time in a zone west of UTC", t: time.Time{}.In(west)},
		{name: "a nanosecond after the zero time", t: time.Time{}.Add(time.Nanosecond), err: ErrTimeBeforeUnixEpoch},
		{name: "the last millisecond an int64 holds", t: time.UnixMilli(math.MaxInt64), exp: math.MaxInt64},
		{name: "the end of the last millisecond an int64 holds", t: time.UnixMilli(math.MaxInt64).Add(time.Millisecond - time.Nanosecond), exp: math.MaxInt64},
		{name: "after the last millisecond an int64 holds", t: time.UnixMilli(math.MaxInt64).Add(time.Millisecond), err: ErrTimeTooLate},
		{name: "so long before the epoch its milliseconds would wrap", t: time.Date(-300000000, 1, 1, 0, 0, 0, 0, time.UTC), err: ErrTimeBeforeUnixEpoch},
		{name: "so long after the epoch its milliseconds would wrap to zero", t: time.Unix(18446744073709551, 616000000), err: ErrTimeTooLate},
		{name: "a millisecond after its milliseconds wrap to zero", t: time.Unix(18446744073709551, 617000000), err: ErrTimeTooLate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := UnixMilliParam(tc.t)
			require.ErrorIsf(t, err, tc.err, "UnixMilliParam must return the expected error for %s", tc.t)
			assert.Equalf(t, tc.exp, got, "UnixMilliParam should give %s in Unix milliseconds", tc.t)
		})
	}
}

func TestUnixNanoParam(t *testing.T) {
	t.Parallel()
	west := time.FixedZone("UTC-5", -5*60*60)
	for _, tc := range []struct {
		name string
		t    time.Time
		exp  uint64
		err  error
	}{
		{name: "zero time"},
		{name: "after the epoch", t: time.Unix(0, 1700000000123456789), exp: 1700000000123456789},
		{name: "before the epoch", t: time.Unix(0, -1), err: ErrTimeBeforeUnixEpoch},
		{name: "the epoch", t: time.Unix(0, 0)},
		{name: "the epoch in a zone west of UTC", t: time.Unix(0, 0).In(west)},
		{name: "a nanosecond after the epoch", t: time.Unix(0, 1), exp: 1},
		{name: "the zero time in a zone west of UTC", t: time.Time{}.In(west)},
		{name: "a nanosecond after the zero time", t: time.Time{}.Add(time.Nanosecond), err: ErrTimeBeforeUnixEpoch},
		{name: "the last nanosecond an int64 holds", t: time.Unix(0, math.MaxInt64), exp: math.MaxInt64},
		{name: "after the last nanosecond an int64 holds", t: time.Unix(0, math.MaxInt64).Add(time.Nanosecond), err: ErrTimeTooLate},
		{name: "after the last millisecond an int64 holds", t: time.UnixMilli(math.MaxInt64).Add(time.Millisecond), err: ErrTimeTooLate},
		{name: "so long after the epoch its nanoseconds would wrap to zero", t: time.Unix(18446744073, 709551616), err: ErrTimeTooLate},
		{name: "so long after the epoch its milliseconds would wrap to zero", t: time.Unix(18446744073709551, 616000000), err: ErrTimeTooLate},
		{name: "a year an int64 of nanoseconds wraps", t: time.Date(2600, 1, 1, 0, 0, 0, 0, time.UTC), err: ErrTimeTooLate},
		{name: "a year before the first an int64 of nanoseconds holds", t: time.Date(1600, 1, 1, 0, 0, 0, 0, time.UTC), err: ErrTimeBeforeUnixEpoch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := UnixNanoParam(tc.t)
			require.ErrorIsf(t, err, tc.err, "UnixNanoParam must return the expected error for %s", tc.t)
			assert.Equalf(t, tc.exp, got, "UnixNanoParam should give %s in Unix nanoseconds", tc.t)
		})
	}
}

func TestGenerateRandomString(t *testing.T) {
	t.Parallel()
	sample, err := GenerateRandomString(5, NumberCharacters)
	if err != nil {
		t.Errorf("GenerateRandomString()  %v", err)
	}
	value, err := strconv.Atoi(sample)
	if len(sample) != 5 || err != nil || value < 0 {
		t.Error("GenerateRandomString() unexpected test validation result")
	}
	sample, err = GenerateRandomString(5)
	if err != nil {
		t.Errorf("GenerateRandomString()  %v", err)
	}
	values, err := strconv.ParseInt(sample, 10, 64)
	if len(sample) != 5 || err != nil || values < 0 {
		t.Error("GenerateRandomString() unexpected test validation result")
	}
	_, err = GenerateRandomString(1, "")
	if err == nil {
		t.Errorf("GenerateRandomString() expecting %s, but found %v", "invalid characters, character must not be empty", err)
	}
	sample, err = GenerateRandomString(0, "")
	if err != nil && !strings.Contains(err.Error(), "invalid length") {
		t.Errorf("GenerateRandomString()  %v", err)
	}
	if sample != "" {
		t.Error("GenerateRandomString() unexpected test validation result")
	}
}

func TestErrorCollector(t *testing.T) {
	var e ErrorCollector
	require.Panics(t, func() { e.Go(nil) }, "Go with nil function must panic")
	for i := range 4 {
		e.Go(func() error {
			if i%2 == 0 {
				return errors.New("collected error")
			}
			return nil
		})
	}
	v := e.Collect()
	errs, ok := v.(*multiError)
	require.True(t, ok, "Must return a multiError")
	assert.Len(t, errs.Unwrap(), 2, "Should have 2 errors")
	assert.NoError(t, e.Collect(), "should return nil when a previous collection emptied the errors")
}

// TestBatch ensures the Batch function does not regress into common behavioural faults if implementation changes
func TestBatch(t *testing.T) {
	s := []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
	b := Batch(s, 3)
	require.Len(t, b, 4)
	assert.Len(t, b[0], 3)
	assert.Len(t, b[3], 1)

	b[0][0] = 42
	assert.Equal(t, 1, s[0], "Changing the batches should not change the source")

	require.NotPanics(t, func() { Batch(s, -1) }, "Must not panic on negative batch size")
	done := make(chan any, 1)
	go func() { done <- Batch(s, 0) }()
	require.Eventually(t, func() bool { return len(done) > 0 }, time.Second, time.Millisecond, "Batch 0 must not hang")

	for _, i := range []int{-1, 0, 50} {
		b = Batch(s, i)
		require.Lenf(t, b, 1, "A batch size of %v must produce a single batch", i)
		assert.Lenf(t, b[0], len(s), "A batch size of %v should produce a single batch", i)
	}
}

type A int

func (a A) String() string {
	return strconv.Itoa(int(a))
}

func TestSortStrings(t *testing.T) {
	assert.Equal(t, []A{1, 2, 5, 6}, SortStrings([]A{6, 2, 5, 1}))
}

func TestCounter(t *testing.T) {
	t.Parallel()
	c := Counter{}
	c.n.Store(-5)
	require.Equal(t, int64(1), c.IncrementAndGet(), "Adding to a negative Counter must reset to zero and then increment")
	require.Equal(t, int64(2), c.IncrementAndGet())
}

func BenchmarkCounter(b *testing.B) {
	c := Counter{}
	for b.Loop() {
		c.IncrementAndGet()
	}
}

func TestNilGuard(t *testing.T) {
	t.Parallel()
	err := NilGuard((*int)(nil))
	assert.ErrorIs(t, err, ErrNilPointer)
	assert.ErrorContains(t, err, "*int")

	s := "normal input"
	err = NilGuard(&s, 2, &[]int{4, 5, 6}, []int{1, 2, 3}, new(A))
	assert.NoError(t, err)

	err = NilGuard(&s, nil, (*int)(nil))
	assert.ErrorIs(t, err, ErrNilPointer)
	assert.ErrorContains(t, err, "*int")
	var mErr *multiError
	require.ErrorAs(t, err, &mErr, "err must be a multiError")
	assert.Len(t, mErr.Unwrap(), 2, "Should get 2 errors back")

	assert.ErrorIs(t, NilGuard(nil), ErrNilPointer, "Unusual input of an untyped nil should still error correctly")

	err = NilGuard()
	require.NoError(t, err, "NilGuard with no arguments must not error")
}

func TestSetIfZero(t *testing.T) {
	t.Parallel()
	s := "hello"
	changed := SetIfZero(&s, "world")
	assert.False(t, changed, "SetIfZero should not change a non-zero value")
	assert.Equal(t, "hello", s, "SetIfZero should not change a non-zero value")
	s = ""
	changed = SetIfZero(&s, "world")
	assert.True(t, changed, "SetIfZero should change a zero value")
	assert.Equal(t, "world", s, "SetIfZero should change a zero value")
}

func TestSeenCheckAndRecord(t *testing.T) {
	t.Parallel()
	seen := make(Seen[string])
	for _, tc := range []struct {
		item     string
		expected bool
		length   int
	}{
		{item: "first", length: 1},
		{item: "first", expected: true, length: 1},
		{item: "second", length: 2},
		{item: "", length: 3},
		{item: "", expected: true, length: 3},
		{item: "first", expected: true, length: 3},
	} {
		assert.Equalf(t, tc.expected, seen.CheckAndRecord(tc.item), "CheckAndRecord should report whether %q was already seen", tc.item)
		assert.Truef(t, seen[tc.item], "CheckAndRecord should mark %q as seen", tc.item)
		assert.Len(t, seen, tc.length, "CheckAndRecord should add only new items")
	}
}

func TestSeenCheckAndRecordExistingEntries(t *testing.T) {
	t.Parallel()
	seen := Seen[int]{1: true, 2: false}
	assert.True(t, seen.CheckAndRecord(1), "CheckAndRecord should recognise an entry already marked seen")
	assert.False(t, seen.CheckAndRecord(2), "CheckAndRecord should treat an entry marked false as unseen")
	assert.True(t, seen.CheckAndRecord(2), "CheckAndRecord should mark an existing false entry as seen")
	assert.Equal(t, Seen[int]{1: true, 2: true}, seen, "CheckAndRecord should preserve unrelated entries")
}

func TestSeenCheckAndRecordStructKeys(t *testing.T) {
	t.Parallel()
	type key struct {
		name string
		id   int
	}
	seen := make(Seen[key])
	assert.False(t, seen.CheckAndRecord(key{name: "first", id: 1}), "CheckAndRecord should record a new struct key")
	assert.True(t, seen.CheckAndRecord(key{name: "first", id: 1}), "CheckAndRecord should recognise an equal struct value")
	assert.False(t, seen.CheckAndRecord(key{name: "first", id: 2}), "CheckAndRecord should distinguish different struct fields")
	assert.False(t, seen.CheckAndRecord(key{}), "CheckAndRecord should record a zero-value struct key")
	assert.True(t, seen.CheckAndRecord(key{}), "CheckAndRecord should recognise a repeated zero-value struct key")
	assert.Len(t, seen, 3, "CheckAndRecord should retain each distinct struct key")
}

// TestRegisterContextKey runs serially, as it replaces the package's registered keys
func TestRegisterContextKey(t *testing.T) {
	keys := contextKeys.Load()
	t.Cleanup(func() { contextKeys.Store(keys) })
	type key string
	k := key("TestRegisterContextKey")
	// The cases run in turn on the package's registered keys, so each case also covers what earlier registrations left
	contextKeys.Store(nil)
	RegisterContextKey(k)
	before := contextKeys.Load()
	require.NotNil(t, before, "RegisterContextKey must publish the keys")

	t.Run("new key", func(t *testing.T) {
		assert.Contains(t, *before, k, "RegisterContextKey should publish the key")
	})

	t.Run("key already registered", func(t *testing.T) {
		RegisterContextKey(k)
		assert.Same(t, before, contextKeys.Load(), "RegisterContextKey should not republish a key it already holds")
	})

	t.Run("another key", func(t *testing.T) {
		other := key("TestRegisterContextKeyOther")
		RegisterContextKey(other)
		after := contextKeys.Load()
		assert.Contains(t, *after, other, "RegisterContextKey should publish a new key")
		assert.NotContains(t, *before, other, "RegisterContextKey should leave keys already published unchanged")
	})
}

// TestFreezeContext runs serially, as it replaces the package's registered keys
func TestFreezeContext(t *testing.T) {
	keys := contextKeys.Load()
	t.Cleanup(func() { contextKeys.Store(keys) })
	type key string
	k := key("TestFreezeContext")
	withValue := context.WithValue(context.Background(), k, "value")

	// The cases run in turn on the package's registered keys, changed between them, so each case also covers what
	// earlier calls left on them
	contextKeys.Store(nil)
	t.Run("no key registered", func(t *testing.T) {
		assert.Nil(t, FreezeContext(withValue), "FreezeContext should return nil when no key is registered")
	})

	RegisterContextKey(k)
	t.Run("context without the registered key", func(t *testing.T) {
		assert.Nil(t, FreezeContext(context.Background()), "FreezeContext should return nil when the context holds no registered key")
	})

	t.Run("context with the registered key", func(t *testing.T) {
		assert.Equal(t, FrozenContext{k: "value"}, FreezeContext(withValue), "FreezeContext should capture the registered key's value")
	})
}

// The context benchmarks store their results here, so that what they return is allocated as it is for their callers,
// which pass it on
var (
	benchmarkFrozenContextSink FrozenContext
	benchmarkContextSink       any
)

// BenchmarkFreezeContext freezes a context without and with a value for the registered key, as relaying each websocket
// message does
func BenchmarkFreezeContext(b *testing.B) {
	keys := contextKeys.Load()
	b.Cleanup(func() { contextKeys.Store(keys) })
	type key string
	k := key("BenchmarkFreezeContext")
	contextKeys.Store(nil)
	RegisterContextKey(k)
	for _, tc := range []struct {
		name  string
		value any
	}{
		{name: "registered key absent"},
		{name: "registered key present", value: "value"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			ctx := context.Background()
			if tc.value != nil {
				ctx = context.WithValue(ctx, k, tc.value)
			}
			for b.Loop() {
				benchmarkFrozenContextSink = FreezeContext(ctx)
			}
		})
	}
}

func TestThawContext(t *testing.T) { //nolint:tparallel // The cases run in turn, so the frozen values case catches a thaw that reuses the context it returned for nothing frozen
	t.Parallel()
	type key string

	t.Run("nothing frozen", func(t *testing.T) {
		assert.Equal(t, context.Background(), ThawContext(nil), "ThawContext should return the background context for nothing frozen")
	})

	t.Run("frozen values", func(t *testing.T) {
		assert.Equal(t, "value", ThawContext(FrozenContext{key("k"): "value"}).Value(key("k")), "ThawContext should restore frozen values")
	})
}

func TestMergeContext(t *testing.T) { //nolint:tparallel // The cases run in turn, as most merge into the same parent
	t.Parallel()
	type key string
	parent := context.WithValue(context.Background(), key("parent"), "parent value")

	t.Run("nothing frozen", func(t *testing.T) {
		assert.Same(t, parent, MergeContext(parent, nil), "MergeContext should return the parent when nothing is frozen")
	})

	t.Run("nil parent", func(t *testing.T) {
		var nilParent context.Context
		assert.IsType(t, &mergedContext{}, MergeContext(nilParent, nil), "MergeContext should still wrap a nil parent")
	})

	t.Run("typed-nil parent", func(t *testing.T) {
		var typedNilParent *mergedContext
		assert.Same(t, typedNilParent, MergeContext(typedNilParent, nil), "MergeContext should return a typed-nil parent when nothing is frozen")
	})

	t.Run("values frozen after merging", func(t *testing.T) {
		empty := FrozenContext{}
		mergedEmpty := MergeContext(parent, empty)
		empty[key("later")] = "later value"
		assert.Equal(t, "later value", mergedEmpty.Value(key("later")), "MergeContext should observe values added to a frozen context after merging")
	})

	t.Run("frozen and parent values", func(t *testing.T) {
		merged := MergeContext(parent, FrozenContext{key("frozen"): "frozen value"})
		assert.Equal(t, "frozen value", merged.Value(key("frozen")), "MergeContext should expose frozen values")
		assert.Equal(t, "parent value", merged.Value(key("parent")), "MergeContext should fall back to the parent's values")
	})
}

// BenchmarkMergeContext merges nothing and a frozen value into a context, as thawing a buffered orderbook update's
// context does
func BenchmarkMergeContext(b *testing.B) {
	type key string
	for _, tc := range []struct {
		name   string
		frozen FrozenContext
	}{
		{name: "nothing frozen"},
		{name: "frozen value", frozen: FrozenContext{key("k"): "value"}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			for b.Loop() {
				benchmarkContextSink = MergeContext(context.Background(), tc.frozen)
			}
		})
	}
}

func TestContextFunctions(t *testing.T) {
	t.Parallel()

	type key string
	const k1 key = "key1"
	const k2 key = "key2"
	const k3 key = "key3"

	RegisterContextKey(k1)
	RegisterContextKey(k2)

	ctx := context.WithValue(context.Background(), k1, "value1")
	ctx = context.WithValue(ctx, k2, "value2")
	ctx = context.WithValue(ctx, k3, "value3") // Not registered

	frozen := FreezeContext(ctx)

	assert.Equal(t, "value1", frozen[k1], "should have captured k1")
	assert.Equal(t, "value2", frozen[k2], "should have captured k2")
	assert.Zero(t, frozen[k3], "k3 should not be captured")

	thawed := ThawContext(frozen)
	assert.Equal(t, "value1", thawed.Value(k1), "should have k1 after thaw")
	assert.Equal(t, "value2", thawed.Value(k2), "should have k2 after thaw")
	assert.Nil(t, thawed.Value(k3), "Thawed context should not have k3")

	ctx2 := context.WithValue(context.Background(), k3, "value3_new")
	merged := MergeContext(ctx2, frozen)
	assert.Equal(t, "value1", merged.Value(k1), "should have k1 from frozen")
	assert.Equal(t, "value2", merged.Value(k2), "should have k2 from frozen")
	assert.Equal(t, "value3_new", merged.Value(k3), "should have k3 from parent")
}

func TestObjectOrArrayUnmarshalJSON(t *testing.T) {
	t.Parallel()
	held := func(n, capacity int) ObjectOrArray[map[string]string] {
		h := make(ObjectOrArray[map[string]string], n, capacity)
		for i := range h {
			h[i] = map[string]string{"held": strconv.Itoa(i + 1)}
		}
		return h
	}
	for _, decoder := range []struct {
		name   string
		decode func([]byte, *ObjectOrArray[map[string]string]) error
	}{
		{name: "Unmarshal", decode: func(data []byte, o *ObjectOrArray[map[string]string]) error { return json.Unmarshal(data, o) }},
		{name: "UnmarshalJSON", decode: func(data []byte, o *ObjectOrArray[map[string]string]) error { return o.UnmarshalJSON(data) }},
	} {
		for _, tc := range []struct {
			name     string
			input    string
			held     int
			capacity int // of the slice decoded into, which is nil when this is 0
			exp      ObjectOrArray[map[string]string]
		}{
			{name: "array", input: `[{"symbol":"BTCUSDT","price":"73716.55000000"},{"symbol":"ETHUSDT","price":"2713.26000000"}]`, exp: ObjectOrArray[map[string]string]{{"symbol": "BTCUSDT", "price": "73716.55000000"}, {"symbol": "ETHUSDT", "price": "2713.26000000"}}},
			{name: "array after whitespace", input: " \t\r\n[{\"symbol\":\"BTCUSDT\"},{\"symbol\":\"ETHUSDT\"}]", exp: ObjectOrArray[map[string]string]{{"symbol": "BTCUSDT"}, {"symbol": "ETHUSDT"}}},
			{name: "array between whitespace", input: " \t\r\n[{\"symbol\":\"BTCUSDT\"},{\"symbol\":\"ETHUSDT\"}] \t\r\n", exp: ObjectOrArray[map[string]string]{{"symbol": "BTCUSDT"}, {"symbol": "ETHUSDT"}}},
			{name: "object", input: ` {"symbol":"BTCUSDT","price":"73716.55000000"}`, exp: ObjectOrArray[map[string]string]{{"symbol": "BTCUSDT", "price": "73716.55000000"}}},
			{name: "object after whitespace", input: " \t\r\n{\"symbol\":\"BTCUSDT\"}", exp: ObjectOrArray[map[string]string]{{"symbol": "BTCUSDT"}}},
			{name: "object before whitespace", input: "{\"symbol\":\"BTCUSDT\"} \t\r\n", exp: ObjectOrArray[map[string]string]{{"symbol": "BTCUSDT"}}},
			{name: "object between whitespace", input: " \t\r\n{\"symbol\":\"BTCUSDT\"} \t\r\n", exp: ObjectOrArray[map[string]string]{{"symbol": "BTCUSDT"}}},
			{name: "object with whitespace inside", input: "{ \t\r\n\"symbol\" : \"BTCUSDT\" \t\r\n}", exp: ObjectOrArray[map[string]string]{{"symbol": "BTCUSDT"}}},
			{name: "empty object", input: `{}`, exp: ObjectOrArray[map[string]string]{{}}},
			{name: "empty array", input: `[]`, exp: ObjectOrArray[map[string]string]{}},
			{name: "empty array with whitespace inside", input: "[ \t\r\n]", exp: ObjectOrArray[map[string]string]{}},
			{name: "null", input: `null`},
			{name: "null between whitespace", input: " \t\r\nnull \t\r\n"},
			{name: "array into an empty slice", input: `[{"symbol":"BTCUSDT"},{"symbol":"ETHUSDT"}]`, capacity: 4, exp: ObjectOrArray[map[string]string]{{"symbol": "BTCUSDT"}, {"symbol": "ETHUSDT"}}},
			{name: "array into a slice holding elements", input: `[{"symbol":"BTCUSDT"}]`, held: 2, capacity: 4, exp: ObjectOrArray[map[string]string]{{"symbol": "BTCUSDT"}}},
			{name: "array into a slice holding as many elements", input: `[{"symbol":"BTCUSDT"},{"symbol":"ETHUSDT"}]`, held: 2, capacity: 4, exp: ObjectOrArray[map[string]string]{{"symbol": "BTCUSDT"}, {"symbol": "ETHUSDT"}}},
			{name: "array into a slice holding fewer elements", input: `[{"symbol":"BTCUSDT"},{"symbol":"ETHUSDT"}]`, held: 1, capacity: 4, exp: ObjectOrArray[map[string]string]{{"symbol": "BTCUSDT"}, {"symbol": "ETHUSDT"}}},
			{name: "array into a full slice holding fewer elements", input: `[{"symbol":"BTCUSDT"},{"symbol":"ETHUSDT"}]`, held: 1, capacity: 1, exp: ObjectOrArray[map[string]string]{{"symbol": "BTCUSDT"}, {"symbol": "ETHUSDT"}}},
			{name: "object into a slice holding elements", input: `{"symbol":"BTCUSDT"}`, held: 2, capacity: 4, exp: ObjectOrArray[map[string]string]{{"symbol": "BTCUSDT"}}},
			{name: "empty array into a slice holding elements", input: `[]`, held: 2, capacity: 4, exp: ObjectOrArray[map[string]string]{}},
			{name: "null into a slice holding elements", input: `null`, held: 2, capacity: 4},
		} {
			t.Run(decoder.name+" given "+tc.name, func(t *testing.T) {
				t.Parallel()
				var result ObjectOrArray[map[string]string]
				if tc.capacity > 0 {
					result = held(tc.held, tc.capacity)
				}
				prior := result
				require.NoError(t, decoder.decode([]byte(tc.input), &result), "decoding must not error")
				assert.Equal(t, tc.exp, result, "decoding should return the expected slice")
				if tc.capacity == 0 {
					return
				}
				assert.Equal(t, held(tc.held, tc.capacity), prior, "decoding should leave the elements the slice held unchanged")
				prior = append(prior, map[string]string{"appended": "prior"})
				result = append(result, map[string]string{"appended": "result"})
				assert.Equal(t, append(held(tc.held, tc.capacity), map[string]string{"appended": "prior"}), prior, "growing the result should leave the grown slice decoded into unchanged")
				assert.Equal(t, append(slices.Clone(tc.exp), map[string]string{"appended": "result"}), result, "growing the slice decoded into should leave the grown result unchanged")
			})
		}
		for _, tc := range []struct {
			name  string
			input string
		}{
			{name: "malformed object", input: `{"symbol":1}`},
			{name: "malformed array element", input: `[{"symbol":1}]`},
			{name: "malformed first array element", input: `[{"symbol":1},{"symbol":"ETHUSDT"}]`},
			{name: "malformed second array element", input: `[{"symbol":"BTCUSDT"},{"symbol":1}]`},
			{name: "neither an object nor an array", input: `"BTCUSDT"`},
			{name: "empty input", input: ``},
			{name: "object after a vertical tab", input: "\v{\"symbol\":\"BTCUSDT\"}"},
			{name: "object after a no-break space", input: "\u00a0{\"symbol\":\"BTCUSDT\"}"},
			{name: "array after a no-break space", input: "\u00a0[{\"symbol\":\"BTCUSDT\"}]"},
			{name: "null after a no-break space", input: "\u00a0null"},
		} {
			t.Run(decoder.name+" given "+tc.name, func(t *testing.T) {
				t.Parallel()
				var fresh ObjectOrArray[map[string]string]
				assert.Error(t, decoder.decode([]byte(tc.input), &fresh), "decoding should error into a nil slice")
				assert.Nil(t, fresh, "decoding should leave a nil slice nil when it fails")
				filled := held(2, 4)
				assert.Error(t, decoder.decode([]byte(tc.input), &filled), "decoding should error into a slice holding elements")
				assert.Equal(t, held(2, 4), filled, "decoding should leave the slice as it was when it fails")
			})
		}
	}
	// Only a direct call passes UnmarshalJSON data after the value: Unmarshal refuses such data itself, and with sonic
	// can replace the slice first
	for _, tc := range []struct {
		name  string
		input string
	}{
		{name: "object followed by another value", input: `{"symbol":"BTCUSDT"} {"symbol":"ETHUSDT"}`},
		{name: "object followed by a no-break space", input: "{\"symbol\":\"BTCUSDT\"}\u00a0"},
		{name: "array followed by another value", input: `[{"symbol":"BTCUSDT"}] []`},
		{name: "array followed by a no-break space", input: "[{\"symbol\":\"BTCUSDT\"}]\u00a0"},
		{name: "null followed by another value", input: `null []`},
		{name: "null followed by a no-break space", input: "null\u00a0"},
	} {
		t.Run("UnmarshalJSON given "+tc.name, func(t *testing.T) {
			t.Parallel()
			filled := held(2, 4)
			assert.Error(t, filled.UnmarshalJSON([]byte(tc.input)), "UnmarshalJSON should refuse data after the value")
			assert.Equal(t, held(2, 4), filled, "UnmarshalJSON should leave the slice as it was when it fails")
		})
	}
}
