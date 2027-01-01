package bitfinex

import (
	"context"
	"math"
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/types"
)

// liveFundingOffer is an offer to provide funding at a daily rate far above the market's, so it is not taken while a
// live test holds it
func liveFundingOffer() *SubmitFundingOfferRequest {
	return &SubmitFundingOfferRequest{Type: FundingOfferTypeLimit, Symbol: "fUSD", Amount: 150, Rate: 0.01, Period: 2}
}

// liveFundingOffersMu keeps CancelAllFundingOffers' live case, which cancels every offer in its currency, from running
// while another live case holds a liveFundingOffer
var liveFundingOffersMu sync.Mutex

// lockLiveFundingOffers holds liveFundingOffersMu until a live test ends
func lockLiveFundingOffers(t *testing.T) {
	t.Helper()
	liveFundingOffersMu.Lock()
	t.Cleanup(liveFundingOffersMu.Unlock)
}

// liveKeepFundingRequest returns a request toggling whether one of the account's taken credits or loans is kept,
// skipping a live test when it has neither
func liveKeepFundingRequest(t *testing.T) *KeepFundingRequest {
	t.Helper()
	credits, err := e.GetFundingCredits(t.Context(), "")
	require.NoError(t, err, "GetFundingCredits must not error")
	loans, err := e.GetFundingLoans(t.Context(), "")
	require.NoError(t, err, "GetFundingLoans must not error")
	for _, taken := range []struct {
		fundingType string
		records     []FundingCreditResponse
	}{{KeepFundingTypeCredit, credits}, {KeepFundingTypeLoan, loans}} {
		for i := range taken.records {
			// Only funding the account borrows can be kept
			if taken.records[i].Side <= 0 {
				return &KeepFundingRequest{Type: taken.fundingType, IDs: []uint64{taken.records[i].ID}}
			}
		}
	}
	t.Skip("The account has taken no funding to keep")
	return nil
}

func TestOptionalFundingSymbolPath(t *testing.T) {
	t.Parallel()
	// Serial, as optionalFundingSymbolPath is called again after these cases
	for _, tc := range []struct {
		name, symbol, suffix, exp string
	}{
		{name: "no symbol or suffix", exp: "auth/r/funding/offers"},
		{name: "suffix", suffix: "/hist", exp: "auth/r/funding/offers/hist"},
		{name: "symbol", symbol: "fUSD", exp: "auth/r/funding/offers/fUSD"},
		{name: "symbol and suffix", symbol: "fUSD", suffix: "/hist", exp: "auth/r/funding/offers/fUSD/hist"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, err := optionalFundingSymbolPath("auth/r/funding/offers", tc.symbol, tc.suffix)
			require.NoErrorf(t, err, "optionalFundingSymbolPath must not error for symbol %q", tc.symbol)
			assert.Equalf(t, tc.exp, path, "optionalFundingSymbolPath should place symbol %q before suffix %q", tc.symbol, tc.suffix)
		})
	}
	for _, symbol := range []string{"f", "tBTCUSD", "USD"} {
		t.Run("refuses "+symbol, func(t *testing.T) {
			t.Parallel()
			_, err := optionalFundingSymbolPath("auth/r/funding/offers", symbol, "")
			assert.ErrorIsf(t, err, errFundingSymbolRequired, "optionalFundingSymbolPath should refuse symbol %q", symbol)
		})
	}
}

// TestOptionalFundingSymbolEndpoints checks the endpoints taking an optional funding currency request every
// currency's path without one, which the recorded fixtures, made with a currency, do not cover
func TestOptionalFundingSymbolEndpoints(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var paths []string
	ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		_, err := w.Write([]byte(`[]`))
		assert.NoError(t, err, "Writing the response should not error")
	}))
	_, err := ex.GetActiveFundingOffers(t.Context(), "")
	require.NoError(t, err, "GetActiveFundingOffers must not error")
	_, err = ex.GetFundingOffersHistory(t.Context(), &FundingOffersHistoryRequest{})
	require.NoError(t, err, "GetFundingOffersHistory must not error")
	_, err = ex.GetFundingLoans(t.Context(), "")
	require.NoError(t, err, "GetFundingLoans must not error")
	_, err = ex.GetFundingLoansHistory(t.Context(), &FundingLoansHistoryRequest{})
	require.NoError(t, err, "GetFundingLoansHistory must not error")
	_, err = ex.GetFundingCredits(t.Context(), "")
	require.NoError(t, err, "GetFundingCredits must not error")
	_, err = ex.GetFundingCreditsHistory(t.Context(), &FundingCreditsHistoryRequest{})
	require.NoError(t, err, "GetFundingCreditsHistory must not error")
	_, err = ex.GetAccountFundingTrades(t.Context(), &AccountFundingTradesRequest{})
	require.NoError(t, err, "GetAccountFundingTrades must not error")
	mu.Lock()
	defer mu.Unlock()
	exp := []string{
		"/v2/auth/r/funding/offers",
		"/v2/auth/r/funding/offers/hist",
		"/v2/auth/r/funding/loans",
		"/v2/auth/r/funding/loans/hist",
		"/v2/auth/r/funding/credits",
		"/v2/auth/r/funding/credits/hist",
		"/v2/auth/r/funding/trades/hist",
	}
	assert.Equal(t, exp, paths, "An empty symbol should request every currency's path")
}

func TestGetActiveFundingOffers(t *testing.T) {
	t.Parallel()
	// The cases share e in order, so each also checks that a call keeps nothing from the last
	for _, symbol := range []string{"f", "tBTCUSD", "USD"} {
		t.Run(symbol, func(t *testing.T) {
			_, err := e.GetActiveFundingOffers(t.Context(), symbol)
			assert.ErrorIsf(t, err, errFundingSymbolRequired, "GetActiveFundingOffers should refuse symbol %q", symbol)
		})
	}

	symbol := "fETH"
	if !mockTests {
		symbol = ""
	}
	t.Run("the account's active funding offers", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetActiveFundingOffers(t.Context(), symbol)
		require.NoError(t, err, "GetActiveFundingOffers must not error")
		if mockTests {
			exp := []FundingOfferResponse{{
				ID:             652606505,
				Symbol:         "fETH",
				CreatedAt:      types.Time(time.UnixMilli(1574000611000)),
				UpdatedAt:      types.Time(time.UnixMilli(1574000611000)),
				Amount:         0.29797676,
				OriginalAmount: 0.29797676,
				Type:           FundingOfferTypeLimit,
				Status:         "ACTIVE",
				Rate:           0.0002,
				Period:         2,
			}}
			assert.Equal(t, exp, result, "GetActiveFundingOffers should decode every field")
		} else {
			for i := range result {
				assert.Truef(t, isFundingSymbol(result[i].Symbol), "GetActiveFundingOffers should return offer %d's funding currency", i)
			}
		}
	})

	_, err := newUnavailableServerExchange(t).GetActiveFundingOffers(t.Context(), symbol)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetActiveFundingOffers should return the request failure")
}

func TestSubmitFundingOffer(t *testing.T) { //nolint:tparallel // The subtests share e in order, and the local cases reuse the input the account case selects
	t.Parallel()
	_, err := e.SubmitFundingOffer(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "SubmitFundingOffer must reject a nil request")
	// The cases share e in order, so each also checks that a call keeps nothing from the last
	for _, offerType := range []string{"", OrderTypeMarket, "limit"} {
		t.Run("type "+subtestName(offerType), func(t *testing.T) {
			_, err = e.SubmitFundingOffer(t.Context(), &SubmitFundingOfferRequest{Type: offerType, Symbol: "fUSD", Amount: 150, Rate: 0.0002, Period: 2})
			require.ErrorIsf(t, err, errInvalidFundingOfferType, "SubmitFundingOffer must refuse type %q", offerType)
		})
	}
	_, err = e.SubmitFundingOffer(t.Context(), &SubmitFundingOfferRequest{Type: FundingOfferTypeFlashReturnRateDeltaVariable, Symbol: "fUSD", Amount: 150, Rate: -0.0001, Period: 2})
	require.ErrorIs(t, err, errInvalidFundingOfferRate, "SubmitFundingOffer must refuse a negative FRRDELTAVAR offset")
	// The cases share e in order, so each also checks that a call keeps nothing from the last
	for _, symbol := range []string{"", "tBTCUSD", "USD"} {
		t.Run("symbol "+subtestName(symbol), func(t *testing.T) {
			_, err = e.SubmitFundingOffer(t.Context(), &SubmitFundingOfferRequest{Type: FundingOfferTypeLimit, Symbol: symbol, Amount: 150, Rate: 0.0002, Period: 2})
			require.ErrorIsf(t, err, errFundingSymbolRequired, "SubmitFundingOffer must refuse symbol %q", symbol)
		})
	}
	_, err = e.SubmitFundingOffer(t.Context(), &SubmitFundingOfferRequest{Type: FundingOfferTypeLimit, Symbol: "fUSD", Rate: 0.0002, Period: 2})
	require.ErrorIs(t, err, errInvalidAmount, "SubmitFundingOffer must refuse a zero amount")
	// The cases share e in order, so each also checks that a call keeps nothing from the last
	for _, period := range []uint64{0, 1} {
		t.Run("period "+strconv.FormatUint(period, 10), func(t *testing.T) {
			_, err = e.SubmitFundingOffer(t.Context(), &SubmitFundingOfferRequest{Type: FundingOfferTypeLimit, Symbol: "fUSD", Amount: 150, Rate: 0.0002, Period: period})
			require.ErrorIsf(t, err, errInvalidFundingOfferPeriod, "SubmitFundingOffer must refuse period %d", period)
		})
	}

	// A zero rate offers at the flash return rate, so it must be sent rather than left out, and FRRDELTAFIX takes a
	// negative offset
	ex := newRequestCheckExchange(t, http.StatusOK, `[1568713496510,"fon-req",null,null,[604366339,"fUSD"],null,"SUCCESS",null]`,
		`POST /v2/auth/w/funding/offer/submit {"type":"FRRDELTAVAR","symbol":"fUSD","amount":"150","rate":"0","period":30,"flags":64}`,
		`POST /v2/auth/w/funding/offer/submit {"type":"FRRDELTAFIX","symbol":"fUSD","amount":"-150","rate":"-0.0001","period":2}`,
	)
	_, err = ex.SubmitFundingOffer(t.Context(), &SubmitFundingOfferRequest{Type: FundingOfferTypeFlashReturnRateDeltaVariable, Symbol: "fUSD", Amount: 150, Period: 30, Flags: FundingOfferFlagHidden})
	require.NoError(t, err, "SubmitFundingOffer must not error for a flash return rate offer")
	_, err = ex.SubmitFundingOffer(t.Context(), &SubmitFundingOfferRequest{Type: FundingOfferTypeFlashReturnRateDeltaFixed, Symbol: "fUSD", Amount: -150, Rate: -0.0001, Period: 2})
	require.NoError(t, err, "SubmitFundingOffer must not error for a negative FRRDELTAFIX offset")

	req := &SubmitFundingOfferRequest{Type: FundingOfferTypeLimit, Symbol: "fUSD", Amount: 50, Rate: 0.00002, Period: 2}
	// Serial, as the local cases after it reuse the request it selects
	t.Run("a funding offer for the account", func(t *testing.T) {
		if !mockTests || e.HTTPRecording {
			sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
			lockLiveFundingOffers(t)
			req = liveFundingOffer()
		}
		result, err := e.SubmitFundingOffer(t.Context(), req)
		require.NoError(t, err, "SubmitFundingOffer must not error")
		if mockTests && !e.HTTPRecording {
			exp := &Notification[FundingOfferResponse]{
				Time: types.Time(time.UnixMilli(1568713496510)),
				Type: "fon-req",
				Data: FundingOfferResponse{
					ID:             604366339,
					Symbol:         "fUSD",
					CreatedAt:      types.Time(time.UnixMilli(1568713496502)),
					UpdatedAt:      types.Time(time.UnixMilli(1568713496502)),
					Amount:         50,
					OriginalAmount: 50,
					Type:           FundingOfferTypeLimit,
					Status:         "ACTIVE",
					Rate:           0.00002,
					Period:         2,
				},
				Status: NotificationStatusSuccess,
				Text:   "Submitting funding offer of 50.0 USD at 0.002000 for 2 days.",
			}
			assert.Equal(t, exp, result, "SubmitFundingOffer should decode every field")
		} else {
			assert.NotZero(t, result.Data.ID, "SubmitFundingOffer should return the offer's ID")
			_, err = e.CancelFundingOffer(t.Context(), result.Data.ID)
			assert.NoError(t, err, "CancelFundingOffer should cancel the offer submitted")
		}
	})

	_, err = newResponseServerExchange(t, `null`).SubmitFundingOffer(t.Context(), req)
	assert.ErrorIs(t, err, common.ErrNoResponse, "SubmitFundingOffer should error for a null response")
	_, err = newUnavailableServerExchange(t).SubmitFundingOffer(t.Context(), req)
	assert.ErrorIs(t, err, request.ErrBadStatus, "SubmitFundingOffer should return the request failure")
}

func TestSubmitFundingOfferRequestBody(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		req  SubmitFundingOfferRequest
		exp  submitFundingOfferBody
	}{
		{
			name: "limit",
			req:  SubmitFundingOfferRequest{Type: FundingOfferTypeLimit, Symbol: "fUSD", Amount: 150, Rate: 0.0002, Period: 2},
			exp:  submitFundingOfferBody{Type: "LIMIT", Symbol: "fUSD", Amount: "150", Rate: "0.0002", Period: 2},
		},
		{
			name: "flash return rate",
			req:  SubmitFundingOfferRequest{Type: FundingOfferTypeFlashReturnRateDeltaVariable, Symbol: "fUSD", Amount: 150, Period: 30, Flags: FundingOfferFlagHidden},
			exp:  submitFundingOfferBody{Type: "FRRDELTAVAR", Symbol: "fUSD", Amount: "150", Rate: "0", Period: 30, Flags: FundingOfferFlagHidden},
		},
		{
			name: "negative fixed offset",
			req:  SubmitFundingOfferRequest{Type: FundingOfferTypeFlashReturnRateDeltaFixed, Symbol: "fUSD", Amount: -150, Rate: -0.0001, Period: 2},
			exp:  submitFundingOfferBody{Type: "FRRDELTAFIX", Symbol: "fUSD", Amount: "-150", Rate: "-0.0001", Period: 2},
		},
		{
			name: "variable offset for the longest period",
			req:  SubmitFundingOfferRequest{Type: FundingOfferTypeFlashReturnRateDeltaVariable, Symbol: "fUSD", Amount: 150.75, Rate: 0.0002, Period: 120},
			exp:  submitFundingOfferBody{Type: "FRRDELTAVAR", Symbol: "fUSD", Amount: "150.75", Rate: "0.0002", Period: 120},
		},
		{
			name: "positive fixed offset",
			req:  SubmitFundingOfferRequest{Type: FundingOfferTypeFlashReturnRateDeltaFixed, Symbol: "fUSD", Amount: 150, Rate: 0.0001, Period: 2},
			exp:  submitFundingOfferBody{Type: "FRRDELTAFIX", Symbol: "fUSD", Amount: "150", Rate: "0.0001", Period: 2},
		},
		{
			name: "a fraction of a coin",
			req:  SubmitFundingOfferRequest{Type: FundingOfferTypeLimit, Symbol: "fBTC", Amount: 0.00125, Rate: 0.0002, Period: 2},
			exp:  submitFundingOfferBody{Type: "LIMIT", Symbol: "fBTC", Amount: "0.00125", Rate: "0.0002", Period: 2},
		},
		{
			name: "a negative fixed offset on an offer",
			req:  SubmitFundingOfferRequest{Type: FundingOfferTypeFlashReturnRateDeltaFixed, Symbol: "fUSD", Amount: 150, Rate: -0.0001, Period: 2},
			exp:  submitFundingOfferBody{Type: "FRRDELTAFIX", Symbol: "fUSD", Amount: "150", Rate: "-0.0001", Period: 2},
		},
		{
			name: "a positive fixed offset on a bid",
			req:  SubmitFundingOfferRequest{Type: FundingOfferTypeFlashReturnRateDeltaFixed, Symbol: "fUSD", Amount: -150, Rate: 0.0001, Period: 2},
			exp:  submitFundingOfferBody{Type: "FRRDELTAFIX", Symbol: "fUSD", Amount: "-150", Rate: "0.0001", Period: 2},
		},
		{
			name: "a variable offset on a bid",
			req:  SubmitFundingOfferRequest{Type: FundingOfferTypeFlashReturnRateDeltaVariable, Symbol: "fUSD", Amount: -150, Rate: 0.0002, Period: 2},
			exp:  submitFundingOfferBody{Type: "FRRDELTAVAR", Symbol: "fUSD", Amount: "-150", Rate: "0.0002", Period: 2},
		},
		{
			name: "a limit bid",
			req:  SubmitFundingOfferRequest{Type: FundingOfferTypeLimit, Symbol: "fUSD", Amount: -57.9, Rate: 0.0002, Period: 2},
			exp:  submitFundingOfferBody{Type: "LIMIT", Symbol: "fUSD", Amount: "-57.9", Rate: "0.0002", Period: 2},
		},
		{
			name: "eight decimal places",
			req:  SubmitFundingOfferRequest{Type: FundingOfferTypeLimit, Symbol: "fUSD", Amount: 50.70511182, Rate: 0.00024799, Period: 2},
			exp:  submitFundingOfferBody{Type: "LIMIT", Symbol: "fUSD", Amount: "50.70511182", Rate: "0.00024799", Period: 2},
		},
		{
			name: "every digit of an amount and a rate",
			req:  SubmitFundingOfferRequest{Type: FundingOfferTypeLimit, Symbol: "fUSD", Amount: 1234567.1234567892, Rate: 0.000012345678912345678, Period: 2},
			exp:  submitFundingOfferBody{Type: "LIMIT", Symbol: "fUSD", Amount: "1234567.1234567892", Rate: "0.000012345678912345678", Period: 2},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := tc.req.body()
			require.NoError(t, err, "body must not error")
			assert.Equal(t, &tc.exp, got, "body should send the offer's fields")
		})
	}
	for _, tc := range []struct {
		name string
		req  SubmitFundingOfferRequest
		err  error
	}{
		{name: "no type", req: SubmitFundingOfferRequest{Symbol: "fUSD", Amount: 150, Rate: 0.0002, Period: 2}, err: errInvalidFundingOfferType},
		{name: "an order type", req: SubmitFundingOfferRequest{Type: OrderTypeMarket, Symbol: "fUSD", Amount: 150, Rate: 0.0002, Period: 2}, err: errInvalidFundingOfferType},
		{name: "an exchange order type", req: SubmitFundingOfferRequest{Type: ExchangeOrderTypePrefix + OrderTypeLimit, Symbol: "fUSD", Amount: 150, Rate: 0.0002, Period: 2}, err: errInvalidFundingOfferType},
		{name: "a negative variable offset", req: SubmitFundingOfferRequest{Type: FundingOfferTypeFlashReturnRateDeltaVariable, Symbol: "fUSD", Amount: 150, Rate: -0.0001, Period: 2}, err: errInvalidFundingOfferRate},
		{name: "a rate that is not a number", req: SubmitFundingOfferRequest{Type: FundingOfferTypeLimit, Symbol: "fUSD", Amount: 150, Rate: math.NaN(), Period: 2}, err: errInvalidFundingOfferRate},
		{name: "a variable offset that is not a number", req: SubmitFundingOfferRequest{Type: FundingOfferTypeFlashReturnRateDeltaVariable, Symbol: "fUSD", Amount: 150, Rate: math.NaN(), Period: 2}, err: errInvalidFundingOfferRate},
		{name: "a fixed offset that is not a number", req: SubmitFundingOfferRequest{Type: FundingOfferTypeFlashReturnRateDeltaFixed, Symbol: "fUSD", Amount: 150, Rate: math.NaN(), Period: 2}, err: errInvalidFundingOfferRate},
		{name: "a positive infinite variable offset", req: SubmitFundingOfferRequest{Type: FundingOfferTypeFlashReturnRateDeltaVariable, Symbol: "fUSD", Amount: 150, Rate: math.Inf(1), Period: 2}, err: errInvalidFundingOfferRate},
		{name: "a negative infinite rate", req: SubmitFundingOfferRequest{Type: FundingOfferTypeFlashReturnRateDeltaFixed, Symbol: "fUSD", Amount: 150, Rate: math.Inf(-1), Period: 2}, err: errInvalidFundingOfferRate},
		{name: "a positive infinite rate", req: SubmitFundingOfferRequest{Type: FundingOfferTypeLimit, Symbol: "fUSD", Amount: 150, Rate: math.Inf(1), Period: 2}, err: errInvalidFundingOfferRate},
		{name: "a trading pair", req: SubmitFundingOfferRequest{Type: FundingOfferTypeLimit, Symbol: "tBTCUSD", Amount: 150, Rate: 0.0002, Period: 2}, err: errFundingSymbolRequired},
		{name: "a funding prefix alone", req: SubmitFundingOfferRequest{Type: FundingOfferTypeLimit, Symbol: "f", Amount: 150, Rate: 0.0002, Period: 2}, err: errFundingSymbolRequired},
		{name: "a zero amount", req: SubmitFundingOfferRequest{Type: FundingOfferTypeLimit, Symbol: "fUSD", Rate: 0.0002, Period: 2}, err: errInvalidAmount},
		{name: "an amount that is not a number", req: SubmitFundingOfferRequest{Type: FundingOfferTypeLimit, Symbol: "fUSD", Amount: math.NaN(), Rate: 0.0002, Period: 2}, err: errInvalidAmount},
		{name: "a positive infinite amount", req: SubmitFundingOfferRequest{Type: FundingOfferTypeLimit, Symbol: "fUSD", Amount: math.Inf(1), Rate: 0.0002, Period: 2}, err: errInvalidAmount},
		{name: "a negative infinite amount", req: SubmitFundingOfferRequest{Type: FundingOfferTypeLimit, Symbol: "fUSD", Amount: math.Inf(-1), Rate: 0.0002, Period: 2}, err: errInvalidAmount},
		{name: "a zero day period", req: SubmitFundingOfferRequest{Type: FundingOfferTypeLimit, Symbol: "fUSD", Amount: 150, Rate: 0.0002}, err: errInvalidFundingOfferPeriod},
		{name: "a one day period", req: SubmitFundingOfferRequest{Type: FundingOfferTypeLimit, Symbol: "fUSD", Amount: 150, Rate: 0.0002, Period: 1}, err: errInvalidFundingOfferPeriod},
		{name: "a 121 day period", req: SubmitFundingOfferRequest{Type: FundingOfferTypeLimit, Symbol: "fUSD", Amount: 150, Rate: 0.0002, Period: 121}, err: errInvalidFundingOfferPeriod},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := tc.req.body()
			assert.ErrorIsf(t, err, tc.err, "body should refuse %s", tc.name)
		})
	}
}

func TestCancelFundingOffer(t *testing.T) {
	t.Parallel()
	_, err := e.CancelFundingOffer(t.Context(), 0)
	require.ErrorIs(t, err, errFundingOfferIDRequired, "CancelFundingOffer must require an offer ID")

	t.Run("an offer cancelled", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("The recorded offer is not the account's, so Bitfinex would refuse to cancel it")
		}
		result, err := e.CancelFundingOffer(t.Context(), 604393839)
		require.NoError(t, err, "CancelFundingOffer must not error")
		exp := &Notification[FundingOfferResponse]{
			Time: types.Time(time.UnixMilli(1568716652310)),
			Type: "foc-req",
			Data: FundingOfferResponse{
				ID:             604393839,
				Symbol:         "fUSD",
				CreatedAt:      types.Time(time.UnixMilli(1568716545000)),
				UpdatedAt:      types.Time(time.UnixMilli(1568716545000)),
				Amount:         50,
				OriginalAmount: 50,
				Type:           FundingOfferTypeLimit,
				Status:         "ACTIVE",
				Rate:           0.06,
				Period:         2,
			},
			Status: NotificationStatusSuccess,
		}
		assert.Equal(t, exp, result, "CancelFundingOffer should decode every field")
	})
	// Bitfinex's page for cancelling an offer gives no reply for one it does not know, so its refusal is checked only to
	// be on its merits
	t.Run("an offer Bitfinex does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex := e
		if mockTests {
			ex = newRequestCheckExchange(t, http.StatusInternalServerError, unknownOfferRefusal, `POST /v2/auth/w/funding/offer/cancel {"id":4503599627370496}`)
		}
		_, err := ex.CancelFundingOffer(t.Context(), liveForeignID)
		requireRefusedOnMerits(t, err, "CancelFundingOffer")
	})

	_, err = newResponseServerExchange(t, `null`).CancelFundingOffer(t.Context(), 604393839)
	assert.ErrorIs(t, err, common.ErrNoResponse, "CancelFundingOffer should error for a null response")
	_, err = newUnavailableServerExchange(t).CancelFundingOffer(t.Context(), 604393839)
	assert.ErrorIs(t, err, request.ErrBadStatus, "CancelFundingOffer should return the request failure")
}

func TestCancelAllFundingOffers(t *testing.T) {
	t.Parallel()
	_, err := newResponseServerExchange(t, `null`).CancelAllFundingOffers(t.Context(), currency.USD)
	assert.ErrorIs(t, err, common.ErrNoResponse, "CancelAllFundingOffers should error for a null response")
	_, err = newUnavailableServerExchange(t).CancelAllFundingOffers(t.Context(), currency.USD)
	assert.ErrorIs(t, err, request.ErrBadStatus, "CancelAllFundingOffers should return the request failure")

	t.Run("one currency's offers, then every currency's", func(t *testing.T) {
		t.Parallel()
		ex := newRequestCheckExchange(t, http.StatusOK, `[1573911972518,"foc_all-req",null,null,null,null,"SUCCESS","All (8) submitted for cancellation; waiting for confirmation."]`,
			`POST /v2/auth/w/funding/offer/cancel/all {"currency":"USD"}`,
			`POST /v2/auth/w/funding/offer/cancel/all {}`,
		)
		for _, c := range []currency.Code{currency.NewCode("usd"), currency.EMPTYCODE} {
			_, err := ex.CancelAllFundingOffers(t.Context(), c)
			assert.NoErrorf(t, err, "CancelAllFundingOffers should not error for currency %q", c)
		}
	})

	t.Run("live", func(t *testing.T) {
		if mockTests {
			t.Skip("The mock serves the documented cancellation, which the cases below check and a recording would overwrite")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		lockLiveFundingOffers(t)
		symbol := liveFundingOffer().Symbol
		active, err := e.GetActiveFundingOffers(t.Context(), symbol)
		require.NoError(t, err, "GetActiveFundingOffers must not error")
		if len(active) != 0 {
			t.Skipf("The account has %s offers, which CancelAllFundingOffers would cancel", symbol)
		}
		funding, err := pairFromSymbol(symbol)
		require.NoError(t, err, "pairFromSymbol must not error")
		result, err := e.CancelAllFundingOffers(t.Context(), funding.Base)
		require.NoError(t, err, "CancelAllFundingOffers must not error")
		assert.Equal(t, "foc_all-req", result.Type, "CancelAllFundingOffers should return its request's notification")
	})

	if mockTests && !e.HTTPRecording {
		exp := &Notification[json.RawMessage]{
			Time:   types.Time(time.UnixMilli(1573911972518)),
			Type:   "foc_all-req",
			Status: NotificationStatusSuccess,
			Text:   "All (8) submitted for cancellation; waiting for confirmation.",
		}
		// An empty currency is left out, cancelling the offers in every currency
		// The cases share e in order, so each also checks that a call keeps nothing from the last
		for _, c := range []currency.Code{currency.USD, currency.EMPTYCODE} {
			t.Run(subtestName(c.String()), func(t *testing.T) {
				result, err := e.CancelAllFundingOffers(t.Context(), c)
				require.NoErrorf(t, err, "CancelAllFundingOffers must not error for currency %q", c)
				assert.Equalf(t, exp, result, "CancelAllFundingOffers should decode every field for currency %q", c)
			})
		}
	}
}

func TestFundingClose(t *testing.T) {
	t.Parallel()
	_, err := e.FundingClose(t.Context(), 0)
	require.ErrorIs(t, err, errFundingLoanOrCreditIDRequired, "FundingClose must require a loan or credit ID")

	// FundingClose returns funding taken, which a test cannot undo, so the live case names funding no account holds
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("The mock records no reply to a request built to be refused")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		_, err := e.FundingClose(t.Context(), liveForeignID)
		requireRefusedOnMerits(t, err, "FundingClose")
	})

	if mockTests && !e.HTTPRecording {
		result, err := e.FundingClose(t.Context(), 2995368)
		require.NoError(t, err, "FundingClose must not error")
		exp := &Notification[json.RawMessage]{
			Time:   types.Time(time.UnixMilli(1574075056449)),
			Type:   "fr-req",
			Status: NotificationStatusSuccess,
		}
		assert.Equal(t, exp, result, "FundingClose should decode every field")
	}

	_, err = newResponseServerExchange(t, `null`).FundingClose(t.Context(), 2995368)
	assert.ErrorIs(t, err, common.ErrNoResponse, "FundingClose should error for a null response")
	_, err = newUnavailableServerExchange(t).FundingClose(t.Context(), 2995368)
	assert.ErrorIs(t, err, request.ErrBadStatus, "FundingClose should return the request failure")
}

func TestFundingAutoRenew(t *testing.T) {
	t.Parallel()
	_, err := e.FundingAutoRenew(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "FundingAutoRenew must reject a nil request")
	_, err = e.FundingAutoRenew(t.Context(), &FundingAutoRenewRequest{Activate: true})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "FundingAutoRenew must require a currency")

	// Status 0 deactivates auto-renew, so it must be sent rather than left out
	for body, req := range map[string]*FundingAutoRenewRequest{
		`{"status":0,"currency":"USD"}`:                                            {Currency: currency.USD},
		`{"status":1,"currency":"USD","amount":"100","rate":"0.0002","period":30}`: {Activate: true, Currency: currency.USD.Lower(), Amount: 100, Rate: 0.0002, Period: 30},
		`{"status":0,"currency":"USD","amount":"100"}`:                             {Currency: currency.USD, Amount: 100},
		`{"status":1,"currency":"USD","rate":"0.0002"}`:                            {Activate: true, Currency: currency.USD, Rate: 0.0002},
		`{"status":1,"currency":"USD","period":30}`:                                {Activate: true, Currency: currency.USD, Period: 30},
		`{"status":0,"currency":"USD","amount":"1234567.1234567892"}`:              {Currency: currency.USD, Amount: 1234567.1234567892},
		`{"status":0,"currency":"USD","rate":"0.000012345678912345678"}`:           {Currency: currency.USD, Rate: 0.000012345678912345678},
	} {
		t.Run(body, func(t *testing.T) {
			t.Parallel()
			ex := newRequestCheckExchange(t, http.StatusOK, `[1574075756185,"fa-req",null,null,["USD",30,0.0002,100],null,"SUCCESS",null]`, "POST /v2/auth/w/funding/auto "+body)
			_, err := ex.FundingAutoRenew(t.Context(), req)
			assert.NoErrorf(t, err, "FundingAutoRenew should not error for %+v", req)
		})
	}

	// FundingAutoRenew changes a setting no endpoint reads back for a test to restore, so the live case names a currency
	// Bitfinex lists nowhere, which it may refuse, or take and then turn off again
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("The mock records no reply to a currency Bitfinex does not list")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		result, err := e.FundingAutoRenew(t.Context(), &FundingAutoRenewRequest{Activate: true, Currency: liveUnlistedCurrency, Amount: 50, Period: 2})
		if err != nil {
			requireRefusedOnMerits(t, err, "FundingAutoRenew")
			return
		}
		t.Cleanup(func() {
			_, err := e.FundingAutoRenew(context.WithoutCancel(t.Context()), &FundingAutoRenewRequest{Currency: liveUnlistedCurrency})
			assert.NoError(t, err, "FundingAutoRenew should turn off the setting it applied")
		})
		assert.Equal(t, liveUnlistedCurrency, result.Data.Currency, "FundingAutoRenew should apply the setting to the currency named")
	})

	if mockTests && !e.HTTPRecording {
		result, err := e.FundingAutoRenew(t.Context(), &FundingAutoRenewRequest{Activate: true, Currency: currency.UST, Amount: 350, Period: 2})
		require.NoError(t, err, "FundingAutoRenew must not error")
		exp := &Notification[FundingAutoRenewSettingsResponse]{
			Time:   types.Time(time.UnixMilli(1574075756185)),
			Type:   "fa-req",
			Data:   FundingAutoRenewSettingsResponse{Currency: currency.UST, Period: 2, Threshold: 350},
			Status: NotificationStatusSuccess,
			Text:   "Auto-renew of UST offers activated at FRR for 2 days periods",
		}
		assert.Equal(t, exp, result, "FundingAutoRenew should decode every field")
	}

	_, err = newResponseServerExchange(t, `null`).FundingAutoRenew(t.Context(), &FundingAutoRenewRequest{Currency: currency.UST})
	assert.ErrorIs(t, err, common.ErrNoResponse, "FundingAutoRenew should error for a null response")
	_, err = newUnavailableServerExchange(t).FundingAutoRenew(t.Context(), &FundingAutoRenewRequest{Currency: currency.UST})
	assert.ErrorIs(t, err, request.ErrBadStatus, "FundingAutoRenew should return the request failure")
}

func TestKeepFunding(t *testing.T) {
	t.Parallel()
	_, err := e.KeepFunding(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "KeepFunding must reject a nil request")
	// The cases share e in order, so each also checks that a call keeps nothing from the last
	for _, fundingType := range []string{"", "offer", "Credit"} {
		t.Run(subtestName(fundingType), func(t *testing.T) {
			_, err = e.KeepFunding(t.Context(), &KeepFundingRequest{Type: fundingType, IDs: []uint64{1}})
			require.ErrorIsf(t, err, errInvalidKeepFundingType, "KeepFunding must refuse type %q", fundingType)
		})
	}

	// Changes sends 1 to keep and 0 to stop keeping
	for body, req := range map[string]*KeepFundingRequest{
		`{"type":"loan","id":[1,2],"changes":{"1":1,"2":0}}`: {Type: KeepFundingTypeLoan, IDs: []uint64{1, 2}, Changes: map[uint64]bool{1: true, 2: false}},
		`{"type":"loan","id":[1,2]}`:                         {Type: KeepFundingTypeLoan, IDs: []uint64{1, 2}},
		`{"type":"loan","changes":{"2":0}}`:                  {Type: KeepFundingTypeLoan, Changes: map[uint64]bool{2: false}},
	} {
		t.Run(body, func(t *testing.T) {
			t.Parallel()
			_, err := newRequestCheckExchange(t, http.StatusOK, `[1573914639029,"fk-req",null,null,null,null,"SUCCESS","Loan updated"]`, "POST /v2/auth/w/funding/keep "+body).KeepFunding(t.Context(), req)
			assert.NoError(t, err, "KeepFunding should not error")
		})
	}

	req := &KeepFundingRequest{Type: KeepFundingTypeCredit, IDs: []uint64{26222883}, Changes: map[uint64]bool{26222883: true}}
	// Serial, as the local cases after it reuse the request it selects
	t.Run("funding of the account's", func(t *testing.T) {
		if !mockTests || e.HTTPRecording {
			sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
			req = liveKeepFundingRequest(t)
		}
		result, err := e.KeepFunding(t.Context(), req)
		require.NoError(t, err, "KeepFunding must not error")
		if mockTests && !e.HTTPRecording {
			exp := &Notification[json.RawMessage]{
				Time:   types.Time(time.UnixMilli(1573914639029)),
				Type:   "fk-req",
				Status: NotificationStatusSuccess,
				Text:   "Credit updated",
			}
			assert.Equal(t, exp, result, "KeepFunding should decode every field")
		} else {
			// Toggling the funding again restores it
			_, err = e.KeepFunding(t.Context(), req)
			assert.NoError(t, err, "KeepFunding should toggle the funding back")
		}
	})

	_, err = newResponseServerExchange(t, `null`).KeepFunding(t.Context(), req)
	assert.ErrorIs(t, err, common.ErrNoResponse, "KeepFunding should error for a null response")
	_, err = newUnavailableServerExchange(t).KeepFunding(t.Context(), req)
	assert.ErrorIs(t, err, request.ErrBadStatus, "KeepFunding should return the request failure")
}

func TestGetFundingOffersHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetFundingOffersHistory(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetFundingOffersHistory must reject a nil request")
	_, err = e.GetFundingOffersHistory(t.Context(), &FundingOffersHistoryRequest{Symbol: "tBTCUSD"})
	require.ErrorIs(t, err, errFundingSymbolRequired, "GetFundingOffersHistory must refuse a trading pair")
	_, err = e.GetFundingOffersHistory(t.Context(), &FundingOffersHistoryRequest{Start: time.UnixMilli(1574100000000), End: time.UnixMilli(1574000000000)})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetFundingOffersHistory must refuse a reversed window")

	req := &FundingOffersHistoryRequest{Symbol: "fUSD", Start: time.UnixMilli(1574000000000), End: time.UnixMilli(1574100000000), Limit: 25}
	if !mockTests {
		req = &FundingOffersHistoryRequest{Start: time.Now().AddDate(0, -1, 0), End: time.Now(), Limit: 25}
	}
	t.Run("the account's funding offer history", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetFundingOffersHistory(t.Context(), req)
		require.NoError(t, err, "GetFundingOffersHistory must not error")
		if mockTests {
			exp := []FundingOfferResponse{{
				ID:             653170899,
				Symbol:         "fUSD",
				CreatedAt:      types.Time(time.UnixMilli(1574072620000)),
				UpdatedAt:      types.Time(time.UnixMilli(1574072620000)),
				OriginalAmount: -57.9,
				Status:         "EXECUTED at 0.0368% (57.9)",
				Rate:           0.000369,
				Period:         2,
			}}
			assert.Equal(t, exp, result, "GetFundingOffersHistory should decode every field")
		} else {
			for i := range result {
				assert.Truef(t, isFundingSymbol(result[i].Symbol), "GetFundingOffersHistory should return offer %d's funding currency", i)
			}
		}
	})

	_, err = newUnavailableServerExchange(t).GetFundingOffersHistory(t.Context(), req)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetFundingOffersHistory should return the request failure")
}

func TestGetFundingLoans(t *testing.T) {
	t.Parallel()
	// The cases share e in order, so each also checks that a call keeps nothing from the last
	for _, symbol := range []string{"f", "tBTCUSD", "USD"} {
		t.Run(symbol, func(t *testing.T) {
			_, err := e.GetFundingLoans(t.Context(), symbol)
			assert.ErrorIsf(t, err, errFundingSymbolRequired, "GetFundingLoans should refuse symbol %q", symbol)
		})
	}

	symbol := "fUST"
	if !mockTests {
		symbol = ""
	}
	t.Run("the account's funding loans", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetFundingLoans(t.Context(), symbol)
		require.NoError(t, err, "GetFundingLoans must not error")
		if mockTests {
			exp := []FundingCreditResponse{{
				ID:           2995368,
				Symbol:       "fUST",
				CreatedAt:    types.Time(time.UnixMilli(1574077517000)),
				UpdatedAt:    types.Time(time.UnixMilli(1574077517000)),
				Amount:       100,
				Status:       "ACTIVE",
				RateType:     "FIXED",
				Rate:         0.0024,
				Period:       2,
				OpenedAt:     types.Time(time.UnixMilli(1574077517000)),
				LastPayoutAt: types.Time(time.UnixMilli(1574077517000)),
			}}
			assert.Equal(t, exp, result, "GetFundingLoans should decode every field")
		} else {
			for i := range result {
				assert.Truef(t, isFundingSymbol(result[i].Symbol), "GetFundingLoans should return loan %d's funding currency", i)
			}
		}
	})

	_, err := newUnavailableServerExchange(t).GetFundingLoans(t.Context(), symbol)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetFundingLoans should return the request failure")
}

func TestGetFundingLoansHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetFundingLoansHistory(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetFundingLoansHistory must reject a nil request")
	_, err = e.GetFundingLoansHistory(t.Context(), &FundingLoansHistoryRequest{Symbol: "tBTCUSD"})
	require.ErrorIs(t, err, errFundingSymbolRequired, "GetFundingLoansHistory must refuse a trading pair")
	_, err = e.GetFundingLoansHistory(t.Context(), &FundingLoansHistoryRequest{Start: time.UnixMilli(1702700000000), End: time.UnixMilli(1702600000000)})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetFundingLoansHistory must refuse a reversed window")

	req := &FundingLoansHistoryRequest{Symbol: "fUST", Start: time.UnixMilli(1702600000000), End: time.UnixMilli(1702700000000), Limit: 25}
	if !mockTests {
		// The history covers the last 3 days only
		req = &FundingLoansHistoryRequest{Start: time.Now().Add(-48 * time.Hour), End: time.Now(), Limit: 25}
	}
	t.Run("the account's funding loan history", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetFundingLoansHistory(t.Context(), req)
		require.NoError(t, err, "GetFundingLoansHistory must not error")
		if mockTests {
			exp := []FundingCreditResponse{{
				ID:           3027653,
				Symbol:       "fUST",
				Side:         -1,
				CreatedAt:    types.Time(time.UnixMilli(1702649922000)),
				UpdatedAt:    types.Time(time.UnixMilli(1702649922000)),
				Amount:       402.10731456,
				Status:       "CLOSED",
				Period:       2,
				OpenedAt:     types.Time(time.UnixMilli(1702649922000)),
				LastPayoutAt: types.Time(time.UnixMilli(1702649958000)),
			}}
			assert.Equal(t, exp, result, "GetFundingLoansHistory should decode every field")
		} else {
			for i := range result {
				assert.Truef(t, isFundingSymbol(result[i].Symbol), "GetFundingLoansHistory should return loan %d's funding currency", i)
			}
		}
	})

	_, err = newUnavailableServerExchange(t).GetFundingLoansHistory(t.Context(), req)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetFundingLoansHistory should return the request failure")
}

func TestGetFundingCredits(t *testing.T) {
	t.Parallel()
	// The cases share e in order, so each also checks that a call keeps nothing from the last
	for _, symbol := range []string{"f", "tBTCUSD", "USD"} {
		t.Run(symbol, func(t *testing.T) {
			_, err := e.GetFundingCredits(t.Context(), symbol)
			assert.ErrorIsf(t, err, errFundingSymbolRequired, "GetFundingCredits should refuse symbol %q", symbol)
		})
	}

	symbol := "fUST"
	if !mockTests {
		symbol = ""
	}
	t.Run("the account's funding credits", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetFundingCredits(t.Context(), symbol)
		require.NoError(t, err, "GetFundingCredits must not error")
		if mockTests {
			exp := []FundingCreditResponse{{
				ID:           26222883,
				Symbol:       "fUST",
				Side:         1,
				CreatedAt:    types.Time(time.UnixMilli(1574013661000)),
				UpdatedAt:    types.Time(time.UnixMilli(1574079687000)),
				Amount:       350,
				Status:       "ACTIVE",
				RateType:     "FIXED",
				Rate:         0.0024,
				Period:       2,
				OpenedAt:     types.Time(time.UnixMilli(1574013661000)),
				LastPayoutAt: types.Time(time.UnixMilli(1574078487000)),
				PositionPair: "tBTCUST",
			}}
			assert.Equal(t, exp, result, "GetFundingCredits should decode every field")
		} else {
			for i := range result {
				assert.Truef(t, isFundingSymbol(result[i].Symbol), "GetFundingCredits should return credit %d's funding currency", i)
			}
		}
	})

	_, err := newUnavailableServerExchange(t).GetFundingCredits(t.Context(), symbol)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetFundingCredits should return the request failure")
}

func TestGetFundingCreditsHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetFundingCreditsHistory(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetFundingCreditsHistory must reject a nil request")
	_, err = e.GetFundingCreditsHistory(t.Context(), &FundingCreditsHistoryRequest{Symbol: "tBTCUSD"})
	require.ErrorIs(t, err, errFundingSymbolRequired, "GetFundingCreditsHistory must refuse a trading pair")
	_, err = e.GetFundingCreditsHistory(t.Context(), &FundingCreditsHistoryRequest{Start: time.UnixMilli(1574500000000), End: time.UnixMilli(1574200000000)})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetFundingCreditsHistory must refuse a reversed window")

	req := &FundingCreditsHistoryRequest{Symbol: "fUSD", Start: time.UnixMilli(1574200000000), End: time.UnixMilli(1574500000000), Limit: 25}
	if !mockTests {
		// The history covers the last 3 days only
		req = &FundingCreditsHistoryRequest{Start: time.Now().Add(-48 * time.Hour), End: time.Now(), Limit: 25}
	}
	t.Run("the account's funding credit history", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetFundingCreditsHistory(t.Context(), req)
		require.NoError(t, err, "GetFundingCreditsHistory must not error")
		if mockTests {
			exp := []FundingCreditResponse{{
				ID:           171988300,
				Symbol:       "fUSD",
				Side:         1,
				CreatedAt:    types.Time(time.UnixMilli(1574230085000)),
				UpdatedAt:    types.Time(time.UnixMilli(1574402835000)),
				Amount:       50.70511182,
				Status:       "CLOSED (expired)",
				RateType:     "FIXED",
				Rate:         0.00024799,
				Period:       2,
				OpenedAt:     types.Time(time.UnixMilli(1574230085000)),
				LastPayoutAt: types.Time(time.UnixMilli(1574403364000)),
				PositionPair: "tEOSUSD",
			}}
			assert.Equal(t, exp, result, "GetFundingCreditsHistory should decode every field")
		} else {
			for i := range result {
				assert.Truef(t, isFundingSymbol(result[i].Symbol), "GetFundingCreditsHistory should return credit %d's funding currency", i)
			}
		}
	})

	_, err = newUnavailableServerExchange(t).GetFundingCreditsHistory(t.Context(), req)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetFundingCreditsHistory should return the request failure")
}

func TestGetAccountFundingTrades(t *testing.T) {
	t.Parallel()
	_, err := e.GetAccountFundingTrades(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetAccountFundingTrades must reject a nil request")
	_, err = e.GetAccountFundingTrades(t.Context(), &AccountFundingTradesRequest{Symbol: "tBTCUSD"})
	require.ErrorIs(t, err, errFundingSymbolRequired, "GetAccountFundingTrades must refuse a trading pair")
	_, err = e.GetAccountFundingTrades(t.Context(), &AccountFundingTradesRequest{Start: time.UnixMilli(1574100000000), End: time.UnixMilli(1574000000000)})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetAccountFundingTrades must refuse a reversed window")

	req := &AccountFundingTradesRequest{Symbol: "fUST", Start: time.UnixMilli(1574000000000), End: time.UnixMilli(1574100000000), Limit: 25}
	if !mockTests {
		req = &AccountFundingTradesRequest{Start: time.Now().AddDate(0, -1, 0), End: time.Now(), Limit: 25}
	}
	t.Run("the account's funding trades", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetAccountFundingTrades(t.Context(), req)
		require.NoError(t, err, "GetAccountFundingTrades must not error")
		if mockTests {
			exp := []AccountFundingTradeResponse{{
				ID:        636040,
				Symbol:    "fUST",
				CreatedAt: types.Time(time.UnixMilli(1574077528000)),
				OfferID:   41237922,
				Amount:    -100,
				Rate:      0.0024,
				Period:    2,
			}}
			assert.Equal(t, exp, result, "GetAccountFundingTrades should decode every field")
		} else {
			for i := range result {
				assert.Truef(t, isFundingSymbol(result[i].Symbol), "GetAccountFundingTrades should return trade %d's funding currency", i)
			}
		}
	})

	_, err = newUnavailableServerExchange(t).GetAccountFundingTrades(t.Context(), req)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetAccountFundingTrades should return the request failure")
}

func TestGetFundingInfo(t *testing.T) {
	t.Parallel()
	// The cases share e in order, so each also checks that a call keeps nothing from the last
	for _, symbol := range []string{"", "f", "tBTCUSD", "USD"} {
		t.Run(subtestName(symbol), func(t *testing.T) {
			_, err := e.GetFundingInfo(t.Context(), symbol)
			assert.ErrorIsf(t, err, errFundingSymbolRequired, "GetFundingInfo should refuse symbol %q", symbol)
		})
	}

	symbol := "fUST"
	if !mockTests {
		symbol = "fUSD"
	}
	t.Run("the account's funding info", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetFundingInfo(t.Context(), symbol)
		require.NoError(t, err, "GetFundingInfo must not error")
		if mockTests {
			exp := &FundingInfoResponse{
				Key:    "sym",
				Symbol: "fUST",
				Info: FundingInfo{
					YieldLoan:    0.0024,
					YieldLend:    0.0024,
					DurationLoan: 1.9522164351851852,
					DurationLend: 1.4818560606060607,
				},
			}
			assert.Equal(t, exp, result, "GetFundingInfo should decode every field")
		} else {
			assert.Equal(t, symbol, result.Symbol, "GetFundingInfo should return the currency's funding info")
		}
	})

	_, err := newResponseServerExchange(t, `null`).GetFundingInfo(t.Context(), symbol)
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetFundingInfo should error for a null response")
	_, err = newUnavailableServerExchange(t).GetFundingInfo(t.Context(), symbol)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetFundingInfo should return the request failure")
}

// TestFundingAutoRenewSettingsResponseUnmarshalJSON decodes an array with a distinct value at every tagged position,
// so a field tagged with the wrong position or type cannot pass on a null or zero element
func TestFundingAutoRenewSettingsResponseUnmarshalJSON(t *testing.T) {
	t.Parallel()
	testTupleDecode(t, "every position", `["UST",1001,2.5,3.5]`,
		FundingAutoRenewSettingsResponse{Currency: currency.UST, Period: 1001, Rate: 2.5, Threshold: 3.5})
	testTupleRefusesObject[FundingAutoRenewSettingsResponse](t)
}
