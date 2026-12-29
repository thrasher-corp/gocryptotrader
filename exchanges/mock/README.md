# GoCryptoTrader package Mock

<img src="../../common/gctlogo.png" alt="GoCryptoTrader logo" width="350px" height="350px" hspace="70">

[![Build Status](https://github.com/thrasher-corp/gocryptotrader/actions/workflows/tests.yml/badge.svg?branch=master)](https://github.com/thrasher-corp/gocryptotrader/actions/workflows/tests.yml)
[![Software License](https://img.shields.io/badge/License-MIT-orange.svg?style=flat-square)](https://github.com/thrasher-corp/gocryptotrader/blob/master/LICENSE)
[![GoDoc](https://godoc.org/github.com/thrasher-corp/gocryptotrader?status.svg)](https://godoc.org/github.com/thrasher-corp/gocryptotrader/exchanges/mock)
[![Coverage Status](https://codecov.io/gh/thrasher-corp/gocryptotrader/graph/badge.svg?token=41784B23TS)](https://codecov.io/gh/thrasher-corp/gocryptotrader)

This mock package is part of the GoCryptoTrader codebase.

## This is still in active development

You can track ideas, planned features and what's in progress on our [GoCryptoTrader Kanban board](https://github.com/orgs/thrasher-corp/projects/3).

Join our slack to discuss all things related to GoCryptoTrader! [GoCryptoTrader Slack](https://join.slack.com/t/gocryptotrader/shared_invite/zt-38z8abs3l-gH8AAOk8XND6DP5NfCiG_g)

## Mock Testing Suite

## Current Features for mock

+ REST recording service
+ REST mock response server

### How to enable

+ Any exchange with mock testing will be enabled by default. This is done using build tags which are highlighted in the examples below via `//go:build mock_test_off`. To disable and run live endpoint testing parse `-tags=mock_test_off` as a go test param.

## Mock test setup

+ Your exchange's main test file declares the exchange and the test settings, as the exchange template generator writes them:

```go
// Please supply your own credentials here to do authenticated endpoint testing.
var apiCredentials = &accounts.Credentials{
    Key:    "",
    Secret: "",
}

const canManipulateRealOrders = false

var e *Exchange
```

+ Move its `TestMain`, and the imports only it uses, into two additional test files, one for each build. Examples are below:

### file one - your_current_exchange_name_live_test.go

```go
//go:build mock_test_off

// This will build if build tag mock_test_off is parsed and will do live testing
// using all tests in (exchange)_test.go
package your_current_exchange_name

import (
    "log"
    "os"
    "testing"

    "github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
    testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
)

var mockTests = false

func TestMain(m *testing.M) {
    e = new(Exchange)
    if err := testexch.Setup(e); err != nil {
        log.Fatalf("your_current_exchange_name Setup error: %s", err)
    }
    if apiCredentials.Key != "" && apiCredentials.Secret != "" {
        e.API.AuthenticatedSupport = true
        e.API.AuthenticatedWebsocketSupport = true // If your exchange has a websocket
        e.Websocket.SetCanUseAuthenticatedEndpoints(true) // If your exchange has a websocket
        e.SetCredentials(apiCredentials)
    }
    log.Printf(sharedtestvalues.LiveTesting, e.Name)
    os.Exit(m.Run())
}
```

### file two - your_current_exchange_name_mock_test.go

```go
//go:build !mock_test_off

// This will build if build tag mock_test_off is not parsed and will try to mock
// all tests in _test.go
package your_current_exchange_name

import (
    "log"
    "os"
    "testing"

    testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
)

var mockTests = true

func TestMain(m *testing.M) {
    e = new(Exchange)
    if err := testexch.Setup(e); err != nil {
        log.Fatalf("your_current_exchange_name Setup error: %s", err)
    }
    if err := testexch.MockHTTPInstance(e); err != nil {
        log.Fatalf("your_current_exchange_name MockHTTPInstance error: %s", err)
    }
    os.Exit(m.Run())
}
```

+ If your exchange's REST URLs share a path after the host, such as Bitstamp's `/api`, pass it to `testexch.MockHTTPInstance` too: `testexch.MockHTTPInstance(e, "api")`.

## Mock test storage

+ `testexch.MockHTTPInstance` serves the responses recorded in `testdata/http.json` in your exchange's package. Create it with the following formatting:

```json
{
    "routes": {
    }
}
```

## Recording a test result

+ Once the files `your_current_exchange_name_mock_test.go` and `your_current_exchange_name_live_test.go` along with the JSON file `testdata/http.json` are created, go through each test you want to record and add these lines for the exchange it uses, before its guard and any request

```go
func TestDummyTest(t *testing.T) {
    e.Verbose = true // This will show you some fancy debug output
    e.HTTPRecording = true // This will record the request and response payloads
    require.NoError(t, e.API.Endpoints.SetRunningURL(exchange.RestSpot.String(), apiURL)) // This will overwrite the current mock url at localhost
    require.NoError(t, e.API.Endpoints.SetRunningURL(exchange.RestSpotSupplementary.String(), secondAPIURL)) // Do the same for each other endpoint the test sends requests to
    require.NoError(t, e.SetHTTPClient(common.NewHTTPClientWithTimeout(exchange.DefaultHTTPTimeout))) // This will ensure that a real HTTPClient is used to record
    require.NoError(t, e.EnableRateLimiter()) // This will re-enable the rate limits the exchange defines, which testexch.MockHTTPInstance turns off
    // The test's own code follows, such as a SkipLiveTestIfCredentialsUnset call
    _, err := e.SomeExchangeEndpointFunction(t.Context())
    require.NoError(t, err)
}
```

+ These lines change the exchange every test shares, so run only the test you are recording, such as with `go test -run '^TestDummyTest$'`
+ This will store the request and results in the freshly created `testdata/http.json`, when the package's directory is named after your exchange in lower case, as that is where the recorder looks for it
+ `e.Verbose` turns on verbose logging for every test that uses the exchange, including tests running in parallel. To log one call's requests instead, leave `e.Verbose` off and wrap that call's context with `request.WithVerbose`, such as `request.WithVerbose(t.Context())` in the example above. It applies only to requests sent with that context, or a context derived from it

## Validating

+ To check if the recording was successful, comment out the lines added for recording apart from `Verbose`, then re-run the test.

```go
func TestDummyTest(t *testing.T) {
    e.Verbose = true // This will show you some fancy debug output
    // e.HTTPRecording = true // This will record the request and response payloads
    // require.NoError(t, e.API.Endpoints.SetRunningURL(exchange.RestSpot.String(), apiURL)) // This will overwrite the current mock url at localhost
    // require.NoError(t, e.API.Endpoints.SetRunningURL(exchange.RestSpotSupplementary.String(), secondAPIURL)) // Do the same for each other endpoint the test sends requests to
    // require.NoError(t, e.SetHTTPClient(common.NewHTTPClientWithTimeout(exchange.DefaultHTTPTimeout))) // This will ensure that a real HTTPClient is used to record
    // require.NoError(t, e.EnableRateLimiter()) // This will re-enable the rate limits the exchange defines, which testexch.MockHTTPInstance turns off
    // The test's own code follows, such as a SkipLiveTestIfCredentialsUnset call
    _, err := e.SomeExchangeEndpointFunction(t.Context())
    require.NoError(t, err)
}
```

+ The payload should be the same.

## Considerations

+ Some functions require timestamps. Mock tests _must_ match the same request structure, so `time.Now()` will cause problems for mock testing.
  + To address this, use the boolean variable `mockTests` to create a consistent date. An example is below.

```go
    startTime := time.Now().Add(-time.Hour * 1)
    endTime := time.Now()
    if mockTests {
        startTime = time.Date(2020, 9, 1, 0, 0, 0, 0, time.UTC)
        endTime = time.Date(2020, 9, 2, 0, 0, 0, 0, time.UTC)
    }
```

+ `testexch.MockHTTPInstance` skips the credential check, so authenticated endpoints can run against recorded responses. Guard them with `sharedtestvalues.SkipLiveTestIfCredentialsUnset`, passing `canManipulateRealOrders` for endpoints which change the account: it skips a live test without API keys, or with that flag false. See an example below

```go
    sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
```

+ Recording sends real requests, so the recording lines must set `HTTPRecording` on the exchange passed to `SkipLiveTestIfCredentialsUnset` before the test calls it. The helper then skips the test as in a live run: without valid API keys on that exchange, or without `canManipulateRealOrders` where the test passes it. File two doesn't install `apiCredentials`, so with the repository's test config the helper skips while recording unless the test gives that exchange valid keys

+ Recording as above runs in the mock build, so a subtest that runs only when mocked, because its request would change the account, must skip while recording too: `if !mockTests || e.HTTPRecording {`

+ Recording blanks credentials such as API keys, signatures and passphrases in headers, query parameters and bodies whose `Content-Type` is exactly `application/x-www-form-urlencoded`, and replay ignores those values when matching requests. In JSON request bodies and responses, and in the JSON that Gemini's `X-Gemini-Payload` and Bitfinex's `X-Bfx-Payload` request headers carry, a credential field's string reads `redacted`, its number 0 and its non-empty list or object null, and the websocket tokens and subscribe keys some endpoints return read `redacted` too. When recording JSON, a field named just `key`, which venues also use for currencies and stored files, isn't treated as a credential, nor is a name ending in `keys`, such as Bitstamp's `revoked_api_keys`, so recordings of Gate's sub-account key replies and Bitstamp's revoke-all reply keep their API keys. Check the whole recording, including request paths, for API keys before committing it

## Donations

<img src="../../docs/assets/donate.png" alt="Donate to GoCryptoTrader" hspace="70">

If this framework helped you in any way, or you would like to support the developers working on it, please donate Bitcoin to:

`bc1qk0jareu4jytc0cfrhr5wgshsq8282awpavfahc`
