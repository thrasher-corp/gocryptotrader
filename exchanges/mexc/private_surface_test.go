package mexc

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/common/crypto"
	"github.com/thrasher-corp/gocryptotrader/core"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	"github.com/thrasher-corp/gocryptotrader/portfolio/withdraw"
)

// newPrivateTestExchange builds an isolated Exchange whose spot and futures REST endpoints point at a local
// httptest server returning recorded (fixture) MEXC responses, so the private response mapping is exercised without
// live keys. The credentials are dummy; the spot handlers ignore the signature, which futuresHandler checks
func newPrivateTestExchange(t *testing.T, handler http.HandlerFunc) *Exchange {
	t.Helper()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	ex.SetCredentials(&accounts.Credentials{Key: "test-key", Secret: "test-secret"})
	// The limiters are shared by every instance and the server is local, so a test exchange does not
	// draw on the budget the other tests wait on.
	require.NoError(t, ex.Requester.DisableRateLimiter(), "DisableRateLimiter must not error")
	// Code asking again until a reply changes can run until go test's timeout, so past this bound the venue refuses
	// the request and fails the test; code that returns on the refusal then fails promptly
	const requestLimit = 100
	var requests atomic.Int32
	srv := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) > requestLimit {
			t.Errorf("the test venue received more than %d requests, the last for %s", requestLimit, r.URL)
			http.Error(w, "request limit reached", http.StatusBadRequest)
			return
		}
		handler(w, r)
	}))
	require.NoError(t, ex.SetHTTPClient(srv.Client()), "SetHTTPClient must not error")
	b := ex.GetBase()
	b.SkipAuthCheck = true
	require.NoError(t, b.API.Endpoints.SetRunningURL(exchange.RestSpot.String(), srv.URL), "SetRunningURL must not error")
	require.NoError(t, b.API.Endpoints.SetRunningURL(exchange.RestFutures.String(), srv.URL), "SetRunningURL must not error")
	require.NoError(t, ex.setEnabledPairs(spotTradablePair), "setEnabledPairs must not error")
	return ex
}

// liveAccess states what a test needs to run against the venue when built with -tags mock_test_off
type liveAccess uint8

const (
	// livePublic tests call public endpoints only and run live without credentials
	livePublic liveAccess = iota
	// liveReadOnly tests read account data and run live once credentials are set
	liveReadOnly
	// liveManipulatesOrders tests place, cancel or withdraw and also need canManipulateRealOrders
	liveManipulatesOrders
	// liveUnavailable tests replay recorded replies only, since they name records, such as order IDs, which no live
	// account holds
	liveUnavailable
)

// testExchangeFor returns the exchange a private test runs against. In mock mode it is an isolated
// instance serving the handler's recorded responses, so the test can assert the exact payload and
// values. Built with -tags mock_test_off it is the live instance, skipped unless the access the test
// needs is configured; a live test asserts the shape of the venue's response rather than the recorded
// values.
func testExchangeFor(t *testing.T, handler http.HandlerFunc, access liveAccess) *Exchange {
	t.Helper()
	if mockTests {
		return newPrivateTestExchange(t, handler)
	}
	switch access {
	case liveReadOnly:
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	case liveManipulatesOrders:
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	case liveUnavailable:
		t.Skip("the test names records which only its recorded replies hold")
	}
	return e
}

// countRequests returns a handler counting the requests it passes to handler, and the count
func countRequests(handler http.HandlerFunc) (http.HandlerFunc, *atomic.Int32) {
	requests := new(atomic.Int32)
	return func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		handler(w, r)
	}, requests
}

// countCatalogueReads returns a handler counting the futures contract catalogue reads it passes to handler, and the
// count. A read naming a symbol fails the test, as the catalogue is read whole to learn every contract it needs at once
func countCatalogueReads(t *testing.T, handler http.HandlerFunc) (http.HandlerFunc, *atomic.Int32) {
	t.Helper()
	reads := new(atomic.Int32)
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/contract/detail/country" {
			reads.Add(1)
			if r.URL.RawQuery != "" {
				t.Errorf("the contract catalogue should be read whole, not for %s", r.URL.RawQuery)
			}
		}
		handler(w, r)
	}, reads
}

// newRefusingTestExchange returns an isolated exchange whose venue refuses every request, and the count of the
// requests sent to it, for a test of a request refused before anything is sent. It runs in mock mode only, since a
// regression would send the request to the live venue
func newRefusingTestExchange(t *testing.T) (*Exchange, *atomic.Int32) {
	t.Helper()
	handler, requests := countRequests(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "nothing should be sent", http.StatusTeapot)
	})
	return testExchangeFor(t, handler, liveUnavailable), requests
}

// liveExchange returns the live instance for a test's live case, which runs only when built with -tags mock_test_off,
// and then only with the access it needs
func liveExchange(t *testing.T, access liveAccess) *Exchange {
	t.Helper()
	if mockTests {
		t.Skip("live cases run only with -tags mock_test_off")
	}
	return testExchangeFor(t, nil, access)
}

// skipUnlessMarketMaker skips a live case of an endpoint MEXC serves only to market maker accounts, unless the test
// account is one
func skipUnlessMarketMaker(t *testing.T) {
	t.Helper()
	if !marketMakerAccount {
		t.Skip("MEXC serves this endpoint only to market maker accounts")
	}
}

// skipWithoutSubAccount skips a live case of an endpoint MEXC serves only to a master account about one of its
// sub-accounts, unless the test settings name one
func skipWithoutSubAccount(t *testing.T) {
	t.Helper()
	if liveSubAccount == "" {
		t.Skip("MEXC serves this endpoint only to a master account, about a sub-account liveSubAccount names")
	}
}

// liveRestingBuyPrice is a BTC_USDT price far below the market, so a live post-only buy at it rests unfilled, or is
// refused by the venue's price limits
const liveRestingBuyPrice = 1000

// futuresFirstMeritsCode is the lowest of MEXC's futures error codes for a request refused on its merits; the codes
// below it refuse the request itself
const futuresFirstMeritsCode = 2000

var (
	errRequestRefused  = errors.New("the venue refused the request itself")
	errUnexpectedOrder = errors.New("the venue returned another order")
	futuresRefusalCode = regexp.MustCompile(`code (\d+):`)
)

// answeredOnMerits returns nil for a live futures request the venue took, or refused on its merits, as it refuses an
// order or position the account doesn't hold. The venue's codes below 2000 refuse the request itself: one it couldn't
// read, authenticate, authorise or verify, one over the rate limit, or one naming no account, contract or valid amount.
// A batch's errors, joined, are answered on their merits only when each is
func answeredOnMerits(err error) error {
	var joined interface{ Unwrap() []error }
	switch {
	case err == nil:
		return nil
	case errors.As(err, &joined):
		for _, part := range joined.Unwrap() {
			if partErr := answeredOnMerits(part); partErr != nil {
				if errors.Is(partErr, errRequestRefused) {
					return fmt.Errorf("%w: %w", errRequestRefused, err)
				}
				return err
			}
		}
		return nil
	case errors.Is(err, errFuturesRequestFailed):
		matches := futuresRefusalCode.FindAllStringSubmatch(err.Error(), -1)
		if len(matches) == 0 {
			return fmt.Errorf("%w: %w", errRequestRefused, err)
		}
		for _, match := range matches {
			if code, convErr := strconv.ParseUint(match[1], 10, 64); convErr != nil || code < futuresFirstMeritsCode {
				return fmt.Errorf("%w: %w", errRequestRefused, err)
			}
		}
		return nil
	default:
		return err
	}
}

// outcomeOnMerits reports whether an order's error code in a batch reply is a success or a refusal on its merits
func outcomeOnMerits(code uint64) bool {
	return code == 0 || code >= futuresFirstMeritsCode
}

// refusedAsAbsentOrder reports whether the venue refused a request for naming an order it does not hold, which MEXC
// codes 2040, and for nothing else
func refusedAsAbsentOrder(err error) bool {
	if errors.Is(err, errFuturesRequestFailed) {
		matches := futuresRefusalCode.FindAllStringSubmatch(err.Error(), -1)
		return len(matches) == 1 && matches[0][1] == "2040"
	}
	return false
}

func TestRefusedAsAbsentOrder(t *testing.T) {
	t.Parallel()
	refused := func(text string) error { return fmt.Errorf("%w: %s", errFuturesRequestFailed, text) }
	for name, tc := range map[string]struct {
		err    error
		absent bool
	}{
		"order not held":         {refused("code 2040: Order does not exist"), true},
		"another merits refusal": {refused("code 2001: Order direction error"), false},
		"a request refusal":      {refused("code 602: Confirming signature failed"), false},
		"two codes":              {refused("code 2040: Order does not exist, code 602: unsigned"), false},
		"no code":                {refused("Order does not exist"), false},
		"a longer code":          {refused("code 20400: refused"), false},
		"not from the venue":     {errors.New("code 2040: Order does not exist"), false},
		"no error":               {nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.absent, refusedAsAbsentOrder(tc.err), "only the venue's refusal of an order it does not hold should report the order absent")
		})
	}
}

func TestAnsweredOnMerits(t *testing.T) {
	t.Parallel()
	refused := func(text string) error { return fmt.Errorf("%w: %s", errFuturesRequestFailed, text) }
	coded := errors.New("decoding: code 2040: unexpected end")
	wrappedCoded := fmt.Errorf("decoding %w: code 2040: unexpected end", io.ErrUnexpectedEOF)
	for name, tc := range map[string]struct {
		err error
		// exp is an error the result wraps, or nil for a request answered on its merits
		exp error
	}{
		"taken":                          {nil, nil},
		"order not held":                 {refused("code 2040: Order does not exist"), nil},
		"batch order not held":           {refused("order 1: code 2040: order not exist"), nil},
		"position not held":              {refused("code 2009: Position is nonexistent or closed"), nil},
		"lowest merits code":             {refused("code 2000: refused"), nil},
		"unsigned":                       {refused("code 602: Confirming signature failed"), errRequestRefused},
		"parameter error":                {refused("code 600: Parameter error"), errRequestRefused},
		"no contract":                    {refused("code 1001: Contract does not exist"), errRequestRefused},
		"highest request code":           {refused("code 1999: refused"), errRequestRefused},
		"refusal coded 0":                {refused("code 0: unsuccessful envelope"), errRequestRefused},
		"no code":                        {refused("refused"), errRequestRefused},
		"oversized code":                 {refused("code 99999999999999999999: refused"), errRequestRefused},
		"a request code after a merit":   {refused("order 1: code 2040: order not exist, order 2: code 602: unsigned"), errRequestRefused},
		"batch refused on its merits":    {common.AppendError(refused("order 1: code 2040: order not exist"), refused("order 2: code 2041: cancelled")), nil},
		"batch with a request refusal":   {common.AppendError(refused("order 1: code 2040: order not exist"), refused("code 602: unsigned")), errRequestRefused},
		"batch with an error of its own": {common.AppendError(refused("order 1: code 2040: order not exist"), errCancelOutcomeMissing), errCancelOutcomeMissing},
		"not from the venue":             {io.ErrUnexpectedEOF, io.ErrUnexpectedEOF},
		"not from the venue, coded":      {coded, coded},
		"wrapping another error, coded":  {wrappedCoded, wrappedCoded},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := answeredOnMerits(tc.err)
			switch {
			case tc.exp == nil:
				assert.NoError(t, err, "a request the venue took or refused on its merits should be answered")
			case errors.Is(tc.err, errFuturesRequestFailed):
				assert.ErrorIs(t, err, tc.exp, "a request the venue didn't answer on its merits should be reported")
				assert.ErrorIs(t, err, tc.err, "the venue's own error should be kept")
			default:
				assert.Same(t, tc.err, err, "an error not from the venue should be returned as it is")
			}
		})
	}
}

// futuresExamplePositionID is the position MEXC's documentation examples name, which the live cases change only once
// skipIfExamplePositionHeld finds the account doesn't hold it
const futuresExamplePositionID = 1109973831

// skipIfExamplePositionHeld skips a live case naming the documentation's example position when the account holds that
// position, which the case would change
func skipIfExamplePositionHeld(t *testing.T, ex *Exchange) {
	t.Helper()
	id := strconv.FormatUint(futuresExamplePositionID, 10)
	positions, err := ex.GetFuturesOpenPositions(t.Context(), currency.EMPTYPAIR, id)
	require.NoError(t, err, "GetFuturesOpenPositions must not error")
	if slices.ContainsFunc(positions, func(p *FuturesPositionResponse) bool { return p != nil && p.PositionID.Is(futuresExamplePositionID) }) {
		t.Skipf("the account holds position %s, which this would change", id)
	}
}

func TestSkipIfExamplePositionHeld(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		positions string
		skipped   bool
	}{
		"no position held":                       {positions: `[]`},
		"another position held":                  {positions: `[{"positionId":1109973832}]`},
		"example position held":                  {positions: `[{"positionId":1109973831}]`, skipped: true},
		"example position held, zero-padded":     {positions: `[{"positionId":"01109973831"}]`, skipped: true},
		"example position held, partly closed":   {positions: `[{"positionId":1109973831,"state":1,"holdVol":3,"closeVol":2}]`, skipped: true},
		"example position after another held":    {positions: `[{"positionId":1109973832},{"positionId":1109973831}]`, skipped: true},
		"null entry before the example position": {positions: `[null,{"positionId":1109973831}]`, skipped: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
				method: http.MethodGet,
				path:   "private/position/open_positions",
				query:  "positionId=1109973831",
				data:   tc.positions,
			}), liveUnavailable)
			reached := false
			// Serial: the case reads reached as soon as this returns
			t.Run("guarded case", func(t *testing.T) {
				skipIfExamplePositionHeld(t, ex)
				reached = true
			})
			assert.Equalf(t, !tc.skipped, reached, "the guarded case should run only while the example position is not held, here with %s", name)
		})
	}
}

// futuresOrderFinishedStates are the states of an order that no longer rests: filled, cancelled and invalid
var futuresOrderFinishedStates = []uint8{FuturesOrderStateFilled, FuturesOrderStateCancelled, FuturesOrderStateInvalid}

// skipIfOrderOpen skips a live case naming an order by ID when the account holds that order unfinished, which the case
// would change
func skipIfOrderOpen(t *testing.T, ex *Exchange, orderID uint64) {
	t.Helper()
	id := strconv.FormatUint(orderID, 10)
	o, err := ex.GetFuturesOrder(t.Context(), id)
	held, err := heldUnfinished(id, o, err)
	require.NoError(t, err, "GetFuturesOrder must read the order or report the venue does not hold it")
	if held {
		t.Skipf("the account holds order %s unfinished, which this would change", id)
	}
}

// heldUnfinished reports whether a read of the order id names found the account holding it unfinished. A read the venue
// refused, other than as an order it does not hold, or one returning another order, is an error, as the order may be
// held
func heldUnfinished(id string, o *FuturesOrderResponse, err error) (bool, error) {
	switch {
	case refusedAsAbsentOrder(err):
		return false, nil
	case err != nil:
		return false, err
	case o == nil:
		return false, nil
	case o.OrderID.String() != id:
		return false, fmt.Errorf("%w: order %s read back as %s", errUnexpectedOrder, id, o.OrderID)
	}
	return !slices.Contains(futuresOrderFinishedStates, o.State), nil
}

func TestHeldUnfinished(t *testing.T) {
	t.Parallel()
	const id = "739204819784386560"
	read := func(state uint8) *FuturesOrderResponse { return &FuturesOrderResponse{OrderID: id, State: state} }
	refused := fmt.Errorf("%w: code 2001: refused", errFuturesRequestFailed)
	for name, tc := range map[string]struct {
		order *FuturesOrderResponse
		err   error
		held  bool
		exp   error
	}{
		"pending":                {order: read(FuturesOrderStatePending), held: true},
		"unfilled":               {order: read(FuturesOrderStateUnfilled), held: true},
		"filled":                 {order: read(FuturesOrderStateFilled)},
		"cancelled":              {order: read(FuturesOrderStateCancelled)},
		"invalid":                {order: read(FuturesOrderStateInvalid)},
		"no state":               {order: read(0), held: true},
		"unknown state":          {order: read(6), held: true},
		"nothing returned":       {},
		"not held":               {err: fmt.Errorf("%w: code 2040: Order does not exist", errFuturesRequestFailed)},
		"read refused otherwise": {err: refused, exp: refused},
		"read failed":            {err: io.ErrUnexpectedEOF, exp: io.ErrUnexpectedEOF},
		"another order":          {order: &FuturesOrderResponse{OrderID: "1", State: FuturesOrderStateCancelled}, exp: errUnexpectedOrder},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			held, err := heldUnfinished(id, tc.order, tc.err)
			require.ErrorIs(t, err, tc.exp, "heldUnfinished must report a read that cannot show the order absent or finished")
			assert.Equal(t, tc.held, held, "only an order read back unfinished should be held")
		})
	}
}

// skipIfOrdersOpen skips a live case naming a plan, take-profit and stop-loss or trailing order by ID while the account
// holds open orders of that kind, any of which the case could change. The venue lists such orders only by page, so
// the case does not look for the one it names
func skipIfOrdersOpen(t *testing.T, ex *Exchange, kind string, open func(*FuturesOpenOrderCountsResponse) uint64) {
	t.Helper()
	counts, err := ex.GetFuturesOpenOrderCounts(t.Context())
	require.NoError(t, err, "GetFuturesOpenOrderCounts must not error")
	require.NotNil(t, counts, "GetFuturesOpenOrderCounts must return the counts")
	if open(counts) > 0 {
		t.Skipf("the account holds open %s orders, which this could change", kind)
	}
}

// absentGroupName returns a self-trade prevention group name made up for a live case and checked to name no group
// the account holds, so that changing or deleting it changes nothing
func absentGroupName(t *testing.T, ex *Exchange) string {
	t.Helper()
	name := "gct" + strconv.FormatInt(time.Now().UnixNano(), 36)
	groups, err := ex.GetFuturesSelfTradePreventionGroups(t.Context(), "")
	require.NoError(t, err, "GetFuturesSelfTradePreventionGroups must list the account's groups")
	require.False(t, slices.ContainsFunc(groups, func(g *FuturesSelfTradePreventionGroupResponse) bool { return g != nil && g.GroupName == name }),
		"the made-up group name must name no group the account holds")
	return name
}

// assertLiveOrdersGone checks that the orders a live case placed rest no longer once it cancelled them, whichever
// cancel took them first, as a parallel live cancel-all may
func assertLiveOrdersGone(ctx context.Context, t *testing.T, ex *Exchange, orderIDs ...uint64) {
	t.Helper()
	for _, id := range orderIDs {
		o, err := ex.GetFuturesOrder(ctx, strconv.FormatUint(id, 10))
		assert.Truef(t, futuresOrderGone(o, err), "order %d should no longer rest once cancelled: read back %v, %v", id, o, err)
	}
}

// futuresOrderGone reports whether an order read back after its cancel no longer rests: the venue refused the read as
// one for an order it does not hold, or returned the order filled, cancelled or invalid
func futuresOrderGone(o *FuturesOrderResponse, err error) bool {
	if err != nil {
		return refusedAsAbsentOrder(err)
	}
	return o != nil && slices.Contains(futuresOrderFinishedStates, o.State)
}

func TestFuturesOrderGone(t *testing.T) {
	t.Parallel()
	read := func(state uint8) *FuturesOrderResponse {
		return &FuturesOrderResponse{OrderID: "739113577038255616", State: state}
	}
	for name, tc := range map[string]struct {
		order *FuturesOrderResponse
		err   error
		gone  bool
	}{
		"filled":                 {order: read(FuturesOrderStateFilled), gone: true},
		"cancelled":              {order: read(FuturesOrderStateCancelled), gone: true},
		"invalid":                {order: read(FuturesOrderStateInvalid), gone: true},
		"pending":                {order: read(FuturesOrderStatePending)},
		"unfilled":               {order: read(FuturesOrderStateUnfilled)},
		"no state":               {order: read(0)},
		"unknown state":          {order: read(6)},
		"not held":               {err: fmt.Errorf("%w: code 2040: Order does not exist", errFuturesRequestFailed), gone: true},
		"read refused otherwise": {err: fmt.Errorf("%w: code 2001: refused", errFuturesRequestFailed)},
		"read failed":            {err: io.ErrUnexpectedEOF},
		"nothing returned":       {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.gone, futuresOrderGone(tc.order, tc.err), "only an order the venue no longer holds, or holds finished, should be gone")
		})
	}
}

// futuresRoute is a recorded futures reply to a request. A route serves the requests of its method and path which carry
// its query and its body, where it names them
type futuresRoute struct {
	method string
	// path follows /api/v1/
	path string
	// query is the request's encoded query
	query string
	// body is the request's JSON body, compared as JSON
	body string
	// data is the reply's data member; a reply without one carries none
	data string
}

// matches reports whether the route serves a request
func (f *futuresRoute) matches(t *testing.T, r *http.Request, body []byte) bool {
	t.Helper()
	if r.Method != f.method || r.URL.Path != "/api/v1/"+f.path || (f.query != "" && r.URL.RawQuery != f.query) {
		return false
	}
	if f.body == "" {
		return true
	}
	// The handler runs off the test's goroutine, where a require would not stop the test
	want, err := exactJSON([]byte(f.body))
	if !assert.NoError(t, err, "the route's body should be JSON") {
		return false
	}
	got, err := exactJSON(body)
	return err == nil && reflect.DeepEqual(want, got)
}

// exactNumber is a JSON number held as its exact rational value
type exactNumber string

// exactJSON decodes JSON as unmarshalling into an any does, but keeps each number exact: as float64s, order IDs above
// 2^53 such as 739206374277809664 and 739206374277809665 compare equal
func exactJSON(data []byte) (any, error) {
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		return nil, err
	}
	switch v.(type) {
	case map[string]any:
		var members map[string]json.RawMessage
		if err := json.Unmarshal(data, &members); err != nil {
			return nil, err
		}
		object := make(map[string]any, len(members))
		for name, member := range members {
			var err error
			if object[name], err = exactJSON(member); err != nil {
				return nil, err
			}
		}
		return object, nil
	case []any:
		var elements []json.RawMessage
		if err := json.Unmarshal(data, &elements); err != nil {
			return nil, err
		}
		list := make([]any, len(elements))
		for i, element := range elements {
			var err error
			if list[i], err = exactJSON(element); err != nil {
				return nil, err
			}
		}
		return list, nil
	case float64:
		n, _ := new(big.Rat).SetString(string(bytes.TrimSpace(data))) // every JSON number is a valid rational
		return exactNumber(n.RatString()), nil
	}
	return v, nil
}

// futuresHandler serves recorded futures replies and reports a request no route serves. It checks each private
// request's signature as the venue verifies it: a hex HMAC-SHA256 of the API key, the request time and the query, or
// the body of a POST
func futuresHandler(t *testing.T, routes ...futuresRoute) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if !assert.NoError(t, err, "reading the request body should not error") {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		i := slices.IndexFunc(routes, func(f futuresRoute) bool { return f.matches(t, r, body) })
		if i == -1 {
			t.Errorf("unexpected request %s %s %s", r.Method, r.URL, body)
			http.Error(w, "unexpected request", http.StatusNotFound)
			return
		}
		if strings.HasPrefix(routes[i].path, "private/") {
			signed := r.URL.RawQuery
			if r.Method == http.MethodPost {
				signed = string(body)
			}
			mac, err := crypto.GetHMAC(crypto.HashSHA256, []byte("test-key"+r.Header.Get("Request-Time")+signed), []byte("test-secret"))
			assert.NoError(t, err, "GetHMAC should not error")
			assert.Equalf(t, "test-key", r.Header.Get("ApiKey"), "%s should carry the API key", routes[i].path)
			assert.Equalf(t, hex.EncodeToString(mac), r.Header.Get("Signature"), "%s should be signed over the key, the request time and its parameters", routes[i].path)
		}
		reply := `{"success":true,"code":0}`
		if routes[i].data != "" {
			reply = `{"success":true,"code":0,"data":` + routes[i].data + `}`
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(reply))
	}
}

// jsonHandler routes on the request path suffix and writes the matching recorded body.
func jsonHandler(t *testing.T, bySuffix map[string]string) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		for suffix, body := range bySuffix {
			if strings.HasSuffix(r.URL.Path, suffix) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(body))
				return
			}
		}
		t.Errorf("unexpected request path %q", r.URL.Path)
		http.Error(w, "unexpected path", http.StatusNotFound)
	}
}

func TestFuturesRouteMatches(t *testing.T) {
	t.Parallel()
	route := &futuresRoute{method: http.MethodPost, path: "private/planorder/cancel", body: `[{"symbol":"BTC_USDT","orderId":739206374277809664}]`}
	for name, tc := range map[string]struct {
		body string
		exp  bool
	}{
		"identical body":            {`[{"symbol":"BTC_USDT","orderId":739206374277809664}]`, true},
		"reordered with spaces":     {`[ { "orderId" : 739206374277809664, "symbol" : "BTC_USDT" } ]`, true},
		"order ID in exponent form": {`[{"symbol":"BTC_USDT","orderId":7.39206374277809664e17}]`, true},
		"next order ID":             {`[{"symbol":"BTC_USDT","orderId":739206374277809665}]`, false},
		"quoted order ID":           {`[{"symbol":"BTC_USDT","orderId":"739206374277809664"}]`, false},
		"extra member":              {`[{"symbol":"BTC_USDT","orderId":739206374277809664,"x":1}]`, false},
		"truncated body":            {`[{"symbol":"BTC_USDT","orderId":739206374277809664`, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/private/planorder/cancel", http.NoBody)
			assert.Equalf(t, tc.exp, route.matches(t, r, []byte(tc.body)), "matching %s should report %t", tc.body, tc.exp)
		})
	}
}

// TestGetAccountFundingHistoryDepositTimestamp stamps the deposit at insertTime, not confirmTimes.
// confirmTimes is a confirmation counter ("241"): decoding it as a timestamp failed to parse or
// stamped the record at the zero time.
func TestGetAccountFundingHistoryDepositTimestamp(t *testing.T) {
	t.Parallel()
	const insertTime = 1704067200000 // 2024-01-01T00:00:00Z
	ex := testExchangeFor(t, jsonHandler(t, map[string]string{
		"capital/deposit/hisrec": `[{"amount":"1.5","coin":"USDT","network":"TRC20","status":5,` +
			`"address":"addr","txId":"txhash","confirmTimes":"241","insertTime":1704067200000}]`,
		"capital/withdraw/history": `[]`,
	}), liveReadOnly)
	result, err := ex.GetAccountFundingHistory(t.Context())
	require.NoError(t, err, "GetAccountFundingHistory must not error on a counter-valued confirmTimes")
	if !mockTests {
		for i := range result {
			assert.Falsef(t, result[i].Timestamp.IsZero(), "record %d should carry a timestamp", i)
			assert.NotEmptyf(t, result[i].Currency, "record %d should carry a currency", i)
		}
		return
	}
	require.Len(t, result, 1, "the single deposit must be relayed")
	assert.Equal(t, int64(insertTime), result[0].Timestamp.UnixMilli(), "Timestamp should come from insertTime")
	assert.Equal(t, "txhash", result[0].TransferID, "TransferID should be the txId")
}

// TestGetOrderHistoryPairAndTimestamps fills the pair and the order's real timestamps, and parses the
// MEXC-specific IMMEDIATE_OR_CANCEL type instead of failing the whole query.
func TestGetOrderHistoryPairAndTimestamps(t *testing.T) {
	t.Parallel()
	const (
		created = 1704067200000
		updated = 1704067260000
	)
	ex := testExchangeFor(t, jsonHandler(t, map[string]string{
		"allOrders": `[{"symbol":"BTCUSDT","orderId":"111","price":"50000","origQty":"0.5",` +
			`"executedQty":"0.2","cummulativeQuoteQty":"10000","type":"IMMEDIATE_OR_CANCEL",` +
			`"side":"BUY","status":"PARTIALLY_FILLED","time":1704067200000,"updateTime":1704067260000}]`,
	}), liveReadOnly)
	orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{
		AssetType: asset.Spot,
		Pairs:     currency.Pairs{spotTradablePair},
		Side:      order.AnySide,
		Type:      order.AnyType,
	})
	require.NoError(t, err, "GetOrderHistory must not error on an IMMEDIATE_OR_CANCEL order")
	if !mockTests {
		for i := range orders {
			assert.Truef(t, orders[i].Pair.Equal(spotTradablePair), "order %s should carry the requested pair", orders[i].OrderID)
			assert.Falsef(t, orders[i].Date.IsZero(), "order %s should carry its creation time", orders[i].OrderID)
		}
		return
	}
	require.Len(t, orders, 1, "the single order must be relayed")
	assert.Equal(t, spotTradablePair, orders[0].Pair, "the pair should be filled in")
	assert.False(t, orders[0].Date.IsZero(), "the creation time should be set")
	assert.Equal(t, int64(created), orders[0].Date.UnixMilli(), "Date should come from time")
	assert.Equal(t, int64(updated), orders[0].LastUpdated.UnixMilli(), "LastUpdated should come from updateTime")
	assert.Equal(t, order.ImmediateOrCancel, orders[0].TimeInForce, "the IOC time-in-force should be preserved")
}

// TestUpdateAccountBalancesArithmetic reports free/locked as Total=free+locked, Hold=locked,
// Free=free. Free was left unset, so available balance read as zero.
func TestUpdateAccountBalancesArithmetic(t *testing.T) {
	t.Parallel()
	ex := testExchangeFor(t, jsonHandler(t, map[string]string{
		"account": `{"accountType":"SPOT","canTrade":true,"balances":[{"asset":"USDT","free":"10","locked":"3"}]}`,
	}), liveReadOnly)
	subAccounts, err := ex.UpdateAccountBalances(t.Context(), asset.Spot)
	require.NoError(t, err, "UpdateAccountBalances must not error")
	require.Len(t, subAccounts, 1, "one sub-account must be returned")
	if !mockTests {
		for code, bal := range subAccounts[0].Balances {
			assert.InDeltaf(t, bal.Free+bal.Hold, bal.Total, 1e-9, "%s Total should be free + locked", code)
		}
		return
	}
	bal := subAccounts[0].Balances[currency.USDT]
	assert.Equal(t, 13.0, bal.Total, "Total should be free + locked")
	assert.Equal(t, 3.0, bal.Hold, "Hold should be locked")
	assert.Equal(t, 10.0, bal.Free, "Free should be the available (free) balance")
}

// TestCancelOrderFormatsSymbol sends the delimiter-free symbol the exchange expects: a cancel for a pair
// carrying a delimiter must not put that delimiter on the wire.
func TestCancelOrderFormatsSymbol(t *testing.T) {
	t.Parallel()
	var sentSymbol string
	ex := testExchangeFor(t, func(w http.ResponseWriter, r *http.Request) {
		sentSymbol = r.URL.Query().Get("symbol")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"symbol":"BTCUSDT","orderId":"111"}`))
	}, liveManipulatesOrders)
	err := ex.CancelOrder(t.Context(), &order.Cancel{
		OrderID:   "111",
		AssetType: asset.Spot,
		Pair:      currency.NewPairWithDelimiter("BTC", "USDT", "-"),
	})
	if !mockTests {
		// No such order exists, so the venue refuses the cancel; it must refuse the order, not the symbol.
		if err != nil {
			assert.NotContains(t, err.Error(), "Invalid symbol", "the venue should accept the symbol the cancel sends")
		}
		return
	}
	require.NoError(t, err, "CancelOrder must not error")
	assert.Equal(t, "BTCUSDT", sentSymbol, "the cancel should send the delimiter-free symbol")
}

// TestCancelAllOrdersNoOrderID is a symbol-wide cancel: it must not require an order id
// (StandardCancel is not used on the symbol-wide path).
func TestCancelAllOrdersNoOrderID(t *testing.T) {
	t.Parallel()
	ex := testExchangeFor(t, jsonHandler(t, map[string]string{
		"openOrders": `[]`,
	}), liveManipulatesOrders)
	_, err := ex.CancelAllOrders(t.Context(), &order.Cancel{
		AssetType: asset.Spot,
		Pair:      spotTradablePair,
	})
	require.NotErrorIs(t, err, order.ErrOrderIDNotSet, "a symbol-wide cancel must not demand an order id")
	require.NoError(t, err, "the symbol-wide cancel must proceed")
}

// TestGetFeeByTypeReturnsAmount returns the absolute fee (rate * price * quantity), not the bare
// rate.
func TestGetFeeByTypeReturnsAmount(t *testing.T) {
	t.Parallel()
	ex := testExchangeFor(t, jsonHandler(t, map[string]string{
		"tradeFee": `{"code":0,"data":{"makerCommission":0.001,"takerCommission":0.002}}`,
	}), liveReadOnly)
	taker, err := ex.GetFeeByType(t.Context(), &exchange.FeeBuilder{
		FeeType:       exchange.CryptocurrencyTradeFee,
		Pair:          spotTradablePair,
		PurchasePrice: 50000,
		Amount:        0.5,
	})
	require.NoError(t, err, "GetFeeByType must not error")
	if !mockTests {
		// The account's rate is unknown here, but the fee on a 25000 quote order is at most a few percent of it.
		assert.GreaterOrEqual(t, taker, 0.0, "the fee should not be negative")
		assert.Less(t, taker, 25000*0.05, "the fee should be an amount on the order, not a rate scaled wrongly")
		return
	}
	assert.InDelta(t, 50.0, taker, 1e-9, "taker fee should be rate * price * quantity")
}

// TestGetFeeByTypeFormatsPair pins the symbol the authenticated fee request puts on the wire: MEXC
// rejects the delimited config-format pair a caller gets from GetEnabledPairs.
func TestGetFeeByTypeFormatsPair(t *testing.T) {
	t.Parallel()
	var got url.Values
	ex := testExchangeFor(t, func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Query()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"data":{"makerCommission":0.001,"takerCommission":0.002}}`))
	}, liveReadOnly)
	_, err := ex.GetFeeByType(t.Context(), &exchange.FeeBuilder{
		FeeType:       exchange.CryptocurrencyTradeFee,
		Pair:          currency.NewPairWithDelimiter("BTC", "USDT", currency.DashDelimiter),
		PurchasePrice: 50000,
		Amount:        0.5,
	})
	// Live, the venue answers a config-format symbol with an error, so no error is the assertion there.
	require.NoError(t, err, "GetFeeByType must not error")
	if !mockTests {
		return
	}
	assert.Equal(t, "BTCUSDT", got.Get("symbol"), "the fee request should send the exchange-format symbol, not the config-format pair")
}

// TestOrderTypeStringPostOnlyAndTIF maps a limit order's time-in-force into MEXC's order type field:
// post-only is LIMIT_MAKER and a limit IOC/FOK must not degrade to a plain LIMIT.
func TestOrderTypeStringPostOnlyAndTIF(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		typ  order.Type
		tif  order.TimeInForce
		want string
	}{
		{"limit post-only is LIMIT_MAKER", order.Limit, order.PostOnly, typeLimitMaker},
		{"limit IOC is preserved", order.Limit, order.ImmediateOrCancel, typeImmediateOrCancel},
		{"limit FOK is preserved", order.Limit, order.FillOrKill, typeFillOrKill},
		{"plain limit stays LIMIT", order.Limit, order.GoodTillCancel, typeLimit},
		{"market IOC is a plain MARKET", order.Market, order.ImmediateOrCancel, typeMarket},
		{"plain market stays MARKET", order.Market, order.UnknownTIF, typeMarket},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := e.OrderTypeStringFromOrderTypeAndTimeInForce(tc.typ, tc.tif)
			require.NoError(t, err, "mapping must not error")
			assert.Equal(t, tc.want, got, "order type string mismatch")
		})
	}
}

// TestStringToOrderTypeAndTimeInForceIOC asserts the reverse mapping recognises MEXC's own order
// types (the generic parser rejects them).
func TestStringToOrderTypeAndTimeInForceIOC(t *testing.T) {
	t.Parallel()
	oType, tif, err := e.StringToOrderTypeAndTimeInForce(typeImmediateOrCancel)
	require.NoError(t, err, "IMMEDIATE_OR_CANCEL must be recognised")
	assert.Equal(t, order.ImmediateOrCancel, tif, "time-in-force should be IOC")
	assert.Equal(t, order.Limit, oType, "IMMEDIATE_OR_CANCEL is a limit order type on MEXC")
}

// TestActiveOrdersLastUpdatedFallback covers the LastUpdated timestamp for open orders. MEXC returns
// updateTime:null on an open (still-working) order; without a fallback LastUpdated was stamped at the
// zero time. The fallback uses the creation time (time) when updateTime is empty, and keeps
// updateTime when it is present.
func TestActiveOrdersLastUpdatedFallback(t *testing.T) {
	t.Parallel()
	const (
		created = 1704067200000 // 2024-01-01T00:00:00Z
		updated = 1704067260000 // 2024-01-01T00:01:00Z
	)
	ex := testExchangeFor(t, jsonHandler(t, map[string]string{
		// First order is open: updateTime is null. Second order carries a real updateTime.
		"openOrders": `[{"symbol":"BTCUSDT","orderId":"111","price":"50000","origQty":"0.5",` +
			`"executedQty":"0","cummulativeQuoteQty":"0","type":"LIMIT","side":"BUY",` +
			`"status":"NEW","time":1704067200000,"updateTime":null},` +
			`{"symbol":"BTCUSDT","orderId":"222","price":"50000","origQty":"0.5",` +
			`"executedQty":"0.2","cummulativeQuoteQty":"10000","type":"LIMIT","side":"BUY",` +
			`"status":"PARTIALLY_FILLED","time":1704067200000,"updateTime":1704067260000}]`,
	}), liveReadOnly)
	orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{
		AssetType: asset.Spot,
		Pairs:     currency.Pairs{spotTradablePair},
		Side:      order.AnySide,
		Type:      order.AnyType,
	})
	require.NoError(t, err, "GetActiveOrders must not error")
	if !mockTests {
		for i := range orders {
			assert.Falsef(t, orders[i].LastUpdated.IsZero(), "order %s should carry a last updated time", orders[i].OrderID)
		}
		return
	}
	require.Len(t, orders, 2, "both open orders must be relayed")

	// Fallback case: updateTime was null, so LastUpdated must fall back to the creation time.
	assert.False(t, orders[0].LastUpdated.IsZero(), "LastUpdated should not be the zero time when updateTime is null")
	assert.Equal(t, int64(created), orders[0].LastUpdated.UnixMilli(), "LastUpdated should fall back to time (creation) when updateTime is empty")

	// Positive case: a real updateTime must still be used verbatim (existing behaviour preserved).
	assert.Equal(t, int64(updated), orders[1].LastUpdated.UnixMilli(), "LastUpdated should come from updateTime when it is present")
}

// TestOrderTypeStringMarketTimeInForce covers the forward mapping of a market order's time-in-force. A
// market order never rests, so IOC (and no time-in-force) is a plain MARKET; all-or-nothing has no
// market equivalent on MEXC, so a market FOK is rejected rather than silently sent.
func TestOrderTypeStringMarketTimeInForce(t *testing.T) {
	t.Parallel()
	got, err := e.OrderTypeStringFromOrderTypeAndTimeInForce(order.Market, order.ImmediateOrCancel)
	require.NoError(t, err, "a market IOC order must map without error")
	assert.Equal(t, typeMarket, got, "a market IOC order should be sent as a plain MARKET")

	got, err = e.OrderTypeStringFromOrderTypeAndTimeInForce(order.Market, order.UnknownTIF)
	require.NoError(t, err, "a plain market order must map without error")
	assert.Equal(t, typeMarket, got, "a market order without a time-in-force should be a plain MARKET")

	_, err = e.OrderTypeStringFromOrderTypeAndTimeInForce(order.Market, order.FillOrKill)
	require.ErrorIs(t, err, order.ErrUnsupportedTimeInForce, "a market FOK order has no MEXC equivalent and must be rejected")
}

// TestOrderTypeStringHonoursCombinedTimeInForce keeps a post-only flag carried with GTC, and rejects a
// constraint MEXC cannot express instead of sending a plain LIMIT, LIMIT_MAKER or MARKET without it.
func TestOrderTypeStringHonoursCombinedTimeInForce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		typ  order.Type
		tif  order.TimeInForce
		want string
		err  error
	}{
		{order.Limit, order.GoodTillCancel | order.PostOnly, typeLimitMaker, nil},
		{order.Limit, order.GoodTillDay, "", order.ErrUnsupportedTimeInForce},
		{order.Limit, order.GoodTillCrossing, "", order.ErrUnsupportedTimeInForce},
		{order.Limit, order.GoodTillDay | order.PostOnly, "", order.ErrUnsupportedTimeInForce},
		{order.Market, order.PostOnly, "", order.ErrUnsupportedTimeInForce},
	} {
		got, err := e.OrderTypeStringFromOrderTypeAndTimeInForce(tc.typ, tc.tif)
		require.ErrorIsf(t, err, tc.err, "%s with %s must map as expected", tc.typ, tc.tif)
		assert.Equalf(t, tc.want, got, "%s with %s should map to %q", tc.typ, tc.tif, tc.want)
	}
}

// TestGetOrderInfoTriggerPrice asserts a stop order's trigger price (stopPrice) is reported on the
// domain order.
func TestGetOrderInfoTriggerPrice(t *testing.T) {
	t.Parallel()
	ex := testExchangeFor(t, jsonHandler(t, map[string]string{
		"order": `{"symbol":"BTCUSDT","orderId":"1","price":"19000","origQty":"1","executedQty":"0",` +
			`"type":"STOP_LIMIT","side":"SELL","status":"NEW","stopPrice":"18000","time":1704067200000}`,
	}), liveReadOnly)
	orderID := "1"
	if !mockTests {
		history, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{
			AssetType: asset.Spot, Pairs: currency.Pairs{spotTradablePair}, Side: order.AnySide, Type: order.AnyType,
		})
		require.NoError(t, err, "GetOrderHistory must not error")
		if len(history) == 0 {
			t.Skipf("the account has no %s order to look up", spotTradablePair)
		}
		orderID = history[0].OrderID
	}
	detail, err := ex.GetOrderInfo(t.Context(), orderID, spotTradablePair, asset.Spot)
	require.NoError(t, err, "GetOrderInfo must not error")
	if !mockTests {
		assert.Equal(t, orderID, detail.OrderID, "the order looked up should be returned")
		assert.True(t, detail.Pair.Equal(spotTradablePair), "the order should carry its pair")
		return
	}
	assert.Equal(t, 18000.0, detail.TriggerPrice, "TriggerPrice should carry the stop price")
	assert.Equal(t, order.StopLimit, detail.Type, "a STOP_LIMIT order should map to StopLimit")
}

// TestGetOrderHistoryMultiPair asserts GetOrderHistory queries every requested pair, not only the
// first, and rejects an empty pair set instead of querying across all symbols.
func TestGetOrderHistoryMultiPair(t *testing.T) {
	t.Parallel()
	ex := testExchangeFor(t, func(w http.ResponseWriter, r *http.Request) {
		symbol := r.URL.Query().Get("symbol")
		// The mock reflects the requested symbol so the order id identifies which pair was queried;
		// it is a test double, not a live response.
		_, _ = w.Write([]byte(`[{"symbol":"` + symbol + `","orderId":"` + symbol + `-1","price":"1","origQty":"1","executedQty":"0","type":"LIMIT","side":"BUY","status":"NEW","time":1704067200000}]`)) //nolint:gosec // test mock reflecting the request
	}, liveReadOnly)
	btc := currency.NewBTCUSDT()
	eth := currency.NewPair(currency.ETH, currency.USDT)

	_, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType})
	require.ErrorIs(t, err, currency.ErrCurrencyPairsEmpty, "an empty pair set must be rejected")

	orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: currency.Pairs{btc, eth}, Side: order.AnySide, Type: order.AnyType})
	require.NoError(t, err, "GetOrderHistory must not error")
	if !mockTests {
		for i := range orders {
			assert.Truef(t, orders[i].Pair.Equal(btc) || orders[i].Pair.Equal(eth), "order %s should belong to a requested pair", orders[i].OrderID)
		}
		return
	}
	require.Len(t, orders, 2, "one order per requested pair must be returned")
	ids := []string{orders[0].OrderID, orders[1].OrderID}
	assert.Contains(t, ids, "BTCUSDT-1", "the BTCUSDT pair should be queried")
	assert.Contains(t, ids, "ETHUSDT-1", "the ETHUSDT pair should be queried, not only the first pair")
}

// TestOrderListingsValidateAndFilter asserts both spot order listings honour the request contract:
// an unvalidatable request is rejected, and the returned orders are the filtered set the caller
// asked for rather than everything the venue returned.
func TestOrderListingsValidateAndFilter(t *testing.T) {
	t.Parallel()
	btc := currency.NewBTCUSDT()
	body := `[` +
		`{"symbol":"BTCUSDT","orderId":"buy-limit","price":"1","origQty":"1","executedQty":"0","type":"LIMIT","side":"BUY","status":"NEW","time":1704067200000},` +
		`{"symbol":"BTCUSDT","orderId":"sell-limit","price":"1","origQty":"1","executedQty":"0","type":"LIMIT","side":"SELL","status":"NEW","time":1704067200000},` +
		`{"symbol":"BTCUSDT","orderId":"buy-market","price":"1","origQty":"1","executedQty":"0","type":"MARKET","side":"BUY","status":"NEW","time":1704067200000}` +
		`]`
	for _, tc := range []struct {
		name string
		call func(*Exchange, *order.MultiOrderRequest) (order.FilteredOrders, error)
	}{
		{"GetActiveOrders", func(e *Exchange, r *order.MultiOrderRequest) (order.FilteredOrders, error) {
			return e.GetActiveOrders(t.Context(), r)
		}},
		{"GetOrderHistory", func(e *Exchange, r *order.MultiOrderRequest) (order.FilteredOrders, error) {
			return e.GetOrderHistory(t.Context(), r)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := testExchangeFor(t, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(body))
			}, liveReadOnly)
			if mockTests {
				require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{btc}, false), "storing available pairs must not error")
				require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{btc}, true), "storing enabled pairs must not error")
			}

			_, err := tc.call(ex, &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: currency.Pairs{btc}})
			require.ErrorIs(t, err, order.ErrSideIsInvalid, "a request with no side must be rejected")

			orders, err := tc.call(ex, &order.MultiOrderRequest{
				AssetType: asset.Spot, Pairs: currency.Pairs{btc}, Side: order.Buy, Type: order.Limit,
			})
			require.NoError(t, err, "the listing must not error")
			if !mockTests {
				for i := range orders {
					assert.Equalf(t, order.Buy, orders[i].Side, "order %s should be a buy", orders[i].OrderID)
					assert.Equalf(t, order.Limit, orders[i].Type, "order %s should be a limit order", orders[i].OrderID)
				}
				return
			}
			require.Len(t, orders, 1, "only the buy limit order matches the request")
			assert.Equal(t, "buy-limit", orders[0].OrderID, "the returned order should be the one the request asked for")
		})
	}
}

// TestWithdrawCryptocurrencyFunds sends a crypto withdrawal through the current withdraw endpoint,
// which names the network netWork and carries the destination tag as memo.
func TestWithdrawCryptocurrencyFunds(t *testing.T) {
	t.Parallel()
	var got url.Values
	var path string
	ex := testExchangeFor(t, func(w http.ResponseWriter, r *http.Request) {
		path, got = r.URL.Path, r.URL.Query()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"7213fea8e94b4a5593d507237e5a555b"}`))
	}, liveManipulatesOrders)
	_, err := ex.WithdrawCryptocurrencyFunds(t.Context(), &withdraw.Request{Exchange: ex.Name, Type: withdraw.Crypto})
	assert.Error(t, err, "an invalid withdrawal request should be rejected before it is sent")
	if !mockTests {
		// A negative amount keeps a live run from moving funds: the request is refused on its amount alone.
		_, err := ex.WithdrawCryptocurrencyFunds(t.Context(), &withdraw.Request{
			Exchange: ex.Name,
			Currency: currency.BTC,
			Amount:   -0.1,
			Type:     withdraw.Crypto,
			Crypto:   withdraw.CryptoRequest{Address: core.BitcoinDonationAddress, Chain: "BTC"},
		})
		assert.ErrorContains(t, err, withdraw.ErrStrAmountMustBeGreaterThanZero, "a negative withdrawal should be refused on its amount")
		return
	}
	resp, err := ex.WithdrawCryptocurrencyFunds(t.Context(), &withdraw.Request{
		Exchange:      ex.Name,
		Currency:      currency.USDT,
		Amount:        12.5,
		Type:          withdraw.Crypto,
		ClientOrderID: "w1",
		Description:   "rent",
		Crypto:        withdraw.CryptoRequest{Address: "TXYZ", AddressTag: "42", Chain: "TRX"},
	})
	require.NoError(t, err, "WithdrawCryptocurrencyFunds must not error")
	assert.Equal(t, "7213fea8e94b4a5593d507237e5a555b", resp.ID, "ID should be the withdrawal id the venue returned")
	assert.True(t, strings.HasSuffix(path, "/capital/withdraw"), "the withdrawal should go to the current withdraw endpoint")
	for field, want := range map[string]string{
		"coin":            "USDT",
		"address":         "TXYZ",
		"amount":          "12.5",
		"netWork":         "TRX",
		"memo":            "42",
		"withdrawOrderId": "w1",
		"remark":          "rent",
	} {
		assert.Equalf(t, want, got.Get(field), "%s should carry the request field", field)
	}
	assert.Empty(t, got.Get("network"), "the legacy network parameter should not be sent")
}

// TestGetAvailableTransferChains lists a currency's withdraw networks by their netWork value, the one
// the withdraw endpoint takes, rather than the display name in network.
func TestGetAvailableTransferChains(t *testing.T) {
	t.Parallel()
	ex := testExchangeFor(t, jsonHandler(t, map[string]string{
		"capital/config/getall": `[{"coin":"USDT","name":"TetherUS","networkList":[` +
			`{"coin":"USDT","network":"Tron(TRC20)","netWork":"TRX"},{"coin":"USDT","network":"Ethereum(ERC20)","netWork":"ETH"}]},` +
			`{"coin":"USDTX","name":"Other","networkList":[{"coin":"USDTX","network":"BNB Smart Chain(BEP20)","netWork":"BSC"}]}]`,
	}), liveReadOnly)
	chains, err := ex.GetAvailableTransferChains(t.Context(), currency.NewCode("usdt"))
	require.NoError(t, err, "GetAvailableTransferChains must not error")
	if mockTests {
		assert.Equal(t, []string{"TRX", "ETH"}, chains, "the chains should be the netWork values of the matching coin only")
	} else {
		assert.NotEmpty(t, chains, "USDT should have withdraw networks")
		for _, chain := range chains {
			assert.NotContains(t, chain, "(", "a chain should be the netWork identifier, not the display name")
		}
	}

	chains, err = ex.GetAvailableTransferChains(t.Context(), currency.NewCode("NOPE"))
	require.NoError(t, err, "GetAvailableTransferChains must not error for an unlisted coin")
	assert.Empty(t, chains, "an unlisted coin should have no chains")

	_, err = ex.GetAvailableTransferChains(t.Context(), currency.EMPTYCODE)
	assert.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "an empty currency should be rejected")
}

// TestUpdateOrderExecutionLimitsPercentPriceBySide loads the PERCENT_PRICE_BY_SIDE band as ratios to
// the last price: a buy may be priced up to lastPrice*(1+bidMultiplierUp) and a sell down to
// lastPrice*(1-askMultiplierDown).
func TestUpdateOrderExecutionLimitsPercentPriceBySide(t *testing.T) {
	t.Parallel()
	ex := testExchangeFor(t, jsonHandler(t, map[string]string{
		"exchangeInfo": `{"symbols":[{"symbol":"LIMBANDUSDT","status":"1","baseAsset":"LIMBAND","baseAssetPrecision":2,` +
			`"quoteAsset":"USDT","quotePrecision":4,"quoteAssetPrecision":4,"orderTypes":["LIMIT","MARKET"],"isSpotTradingAllowed":true,` +
			`"quoteAmountPrecision":"1","baseSizePrecision":"0","maxQuoteAmount":"2000000","quoteAmountPrecisionMarket":"1","maxQuoteAmountMarket":"100000",` +
			`"filters":[{"filterType":"PERCENT_PRICE_BY_SIDE","bidMultiplierUp":"0.2","askMultiplierDown":"0.1"}]},` +
			`{"symbol":"LIMNONEUSDT","status":"1","baseAsset":"LIMNONE","baseAssetPrecision":2,"quoteAsset":"USDT","quotePrecision":4,` +
			`"quoteAssetPrecision":4,"orderTypes":["LIMIT"],"isSpotTradingAllowed":true,"quoteAmountPrecision":"1","filters":[]}]}`,
	}), livePublic)
	require.NoError(t, ex.UpdateOrderExecutionLimits(t.Context(), asset.Spot), "UpdateOrderExecutionLimits must not error")
	if !mockTests {
		// Every spot symbol carries the band live, so the traded pair must have one inside (0, 1) and above 1.
		l, err := ex.GetOrderExecutionLimits(asset.Spot, spotTradablePair)
		require.NoError(t, err, "GetOrderExecutionLimits must not error")
		assert.Greater(t, l.MultiplierUp, 1.0, "MultiplierUp should be 1+bidMultiplierUp")
		assert.Greater(t, l.MultiplierDown, 0.0, "MultiplierDown should be 1-askMultiplierDown")
		assert.Less(t, l.MultiplierDown, 1.0, "MultiplierDown should be 1-askMultiplierDown")
		return
	}

	banded, err := ex.GetOrderExecutionLimits(asset.Spot, currency.NewPair(currency.NewCode("LIMBAND"), currency.USDT))
	require.NoError(t, err, "GetOrderExecutionLimits must not error")
	assert.InDelta(t, 1.2, banded.MultiplierUp, 1e-12, "MultiplierUp should be 1+bidMultiplierUp")
	assert.InDelta(t, 0.9, banded.MultiplierDown, 1e-12, "MultiplierDown should be 1-askMultiplierDown")

	unbanded, err := ex.GetOrderExecutionLimits(asset.Spot, currency.NewPair(currency.NewCode("LIMNONE"), currency.USDT))
	require.NoError(t, err, "GetOrderExecutionLimits must not error")
	assert.Zero(t, unbanded.MultiplierUp, "a symbol without the filter should carry no upper band")
	assert.Zero(t, unbanded.MultiplierDown, "a symbol without the filter should carry no lower band")
}

// TestWithdrawalHistoryReportsVenueIDs reports a withdrawal under the id the withdraw endpoint returns, with its
// fee, network and transaction hash. The first record is MEXC's documented example, whose txId is null while the
// hash is already known; the second carries txId as the hash plus an output index; the third has only txId, which
// is reported as sent; the fourth, an internal transfer, has neither.
func TestWithdrawalHistoryReportsVenueIDs(t *testing.T) {
	t.Parallel()
	ex := testExchangeFor(t, jsonHandler(t, map[string]string{
		"capital/withdraw/history": `[{"id":"bb17a2d452684f00a523c015d512a341","txId":null,"coin":"EOS","network":"EOS","address":"zzqqqqqqqqqq",` +
			`"amount":"10","transferType":0,"status":3,"transactionFee":"0","confirmNo":null,"applyTime":1665300874000,"remark":"",` +
			`"memo":"MX10086","transHash":"0x0ced593b8b5adc9f600334d0d7335456a7ed772ea5547beda7ffc4f33a065c","updateTime":1712134082000},` +
			`{"id":"adcd1c8322154de691b815eedcd10c42","txId":"0xc8c918cd69b2246db493ef6225a72ffdc664f15b08da3e25c6879b271d05e9d0:0",` +
			`"coin":"USDC","network":"MATIC","address":"0xeE6C7a415995312ED52c53a0f8f03e165e0A5D62","amount":"2","transferType":0,` +
			`"status":7,"transactionFee":"1","applyTime":1664882739000,` +
			`"transHash":"0xc8c918cd69b2246db493ef6225a72ffdc664f15b08da3e25c6879b271d05e9d0","updateTime":1664882799000},` +
			`{"id":"f41a7c5e0b8d4e2f9a6c3b1d5e7f9a2c","txId":"b3c1e9d7a5f3e1c9b7a5f3e1c9d7b5a3f1e9c7b5a3d1f9e7c5b3a1d9f7e5c3b1:1",` +
			`"coin":"USDT","network":"TRX","address":"TXYZ","amount":"20","transferType":0,"status":7,"transactionFee":"0.125",` +
			`"applyTime":1664882739000,"updateTime":1664882799000},` +
			`{"id":"9c2d4e6f8a0b1c3d5e7f9a1b3c5d7e9f","txId":null,"coin":"USDT","network":"TRX","address":"someone@example.com",` +
			`"amount":"5","transferType":1,"status":7,"transactionFee":"0","applyTime":1664882739000,"updateTime":1664882799000}]`,
		"capital/deposit/hisrec": `[]`,
	}), liveReadOnly)
	history, err := ex.GetWithdrawalsHistory(t.Context(), currency.EMPTYCODE, asset.Spot)
	require.NoError(t, err, "GetWithdrawalsHistory must not error")
	funding, err := ex.GetAccountFundingHistory(t.Context())
	require.NoError(t, err, "GetAccountFundingHistory must not error")
	if !mockTests {
		for i := range history {
			assert.NotEmptyf(t, history[i].TransferID, "withdrawal %d should carry its id", i)
		}
		return
	}
	require.Len(t, history, 4, "every withdrawal must be returned")
	assert.Equal(t, "bb17a2d452684f00a523c015d512a341", history[0].TransferID, "TransferID should be the withdrawal id, not its txId")
	assert.Equal(t, "0x0ced593b8b5adc9f600334d0d7335456a7ed772ea5547beda7ffc4f33a065c", history[0].CryptoTxID, "CryptoTxID should be the hash while txId is null")
	assert.Equal(t, "EOS", history[0].CryptoChain, "CryptoChain should be the network")
	assert.Equal(t, "adcd1c8322154de691b815eedcd10c42", history[1].TransferID, "TransferID should be the withdrawal id")
	assert.Equal(t, "0xc8c918cd69b2246db493ef6225a72ffdc664f15b08da3e25c6879b271d05e9d0", history[1].CryptoTxID, "CryptoTxID should be the bare hash")
	assert.Equal(t, 1.0, history[1].Fee, "Fee should be the transaction fee")
	assert.Equal(t, "b3c1e9d7a5f3e1c9b7a5f3e1c9d7b5a3f1e9c7b5a3d1f9e7c5b3a1d9f7e5c3b1:1", history[2].CryptoTxID, "CryptoTxID should fall back to txId as sent")
	assert.Equal(t, 0.125, history[2].Fee, "Fee should keep a fractional transaction fee")
	assert.Empty(t, history[3].CryptoTxID, "CryptoTxID should stay empty when neither hash is sent")
	require.Len(t, funding, 4, "every withdrawal must be in the funding history")
	for i := range funding {
		assert.Equalf(t, history[i].TransferID, funding[i].TransferID, "funding record %d should carry the withdrawal id", i)
		assert.Equalf(t, history[i].CryptoTxID, funding[i].CryptoTxID, "funding record %d should carry the hash", i)
		assert.Equalf(t, history[i].Fee, funding[i].Fee, "funding record %d should carry the fee", i)
		assert.Equalf(t, history[i].CryptoChain, funding[i].CryptoChain, "funding record %d should carry the network", i)
	}
}
