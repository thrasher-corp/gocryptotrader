package binance

import (
	"context"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/order/limits"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/types"
)

func TestPortfolioMarginSymbolParam(t *testing.T) {
	t.Parallel()
	delivery := currency.NewPair(currency.NewCode("BTCUSDT"), currency.NewCode("261225"))
	for _, tc := range []struct {
		name string
		pair currency.Pair
		a    asset.Item
		exp  url.Values
	}{
		{name: "no symbol", a: asset.USDTMarginedFutures, exp: url.Values{}},
		{name: "USDⓈ-M perpetual", pair: currency.NewBTCUSDT(), a: asset.USDTMarginedFutures, exp: url.Values{"symbol": {"BTCUSDT"}}},
		{name: "USDⓈ-M perpetual with an underscore", pair: currency.NewPairWithDelimiter("BTC", "USDT", currency.UnderscoreDelimiter), a: asset.USDTMarginedFutures, exp: url.Values{"symbol": {"BTCUSDT"}}},
		{name: "USDⓈ-M delivery contract", pair: delivery, a: asset.USDTMarginedFutures, exp: url.Values{"symbol": {"BTCUSDT_261225"}}},
		{name: "USDⓈ-M delivery contract with a dash", pair: currency.NewPairWithDelimiter("BTCUSDT", "261225", currency.DashDelimiter), a: asset.USDTMarginedFutures, exp: url.Values{"symbol": {"BTCUSDT_261225"}}},
		{name: "COIN-M perpetual", pair: currency.NewPairWithDelimiter("BTCUSD", "PERP", currency.UnderscoreDelimiter), a: asset.CoinMarginedFutures, exp: url.Values{"symbol": {"BTCUSD_PERP"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params := url.Values{}
			require.NoError(t, e.portfolioMarginSymbolParam(params, tc.pair, tc.a), "portfolioMarginSymbolParam must not error")
			assert.Equal(t, tc.exp, params, "portfolioMarginSymbolParam should set the symbol as Binance writes it")
		})
	}

	// A USDⓈ-M perpetual's symbol is the same formatted as spot, so only a delivery contract shows a method passing the
	// wrong asset
	t.Run("USDⓈ-M methods send a delivery contract's symbol", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name  string
			reply string
			call  func(context.Context, *Exchange) (any, error)
		}{
			{"ChangePortfolioMarginUSDTMarginedInitialLeverage", `{}`, func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.ChangePortfolioMarginUSDTMarginedInitialLeverage(ctx, delivery, 2)
			}},
			{"GetPortfolioMarginUSDTMarginedIncomeHistory", `[]`, func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.GetPortfolioMarginUSDTMarginedIncomeHistory(ctx, &PortfolioMarginIncomeHistoryRequest{Symbol: delivery})
			}},
			{"GetPortfolioMarginUSDTMarginedUserCommissionRate", `{}`, func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.GetPortfolioMarginUSDTMarginedUserCommissionRate(ctx, delivery)
			}},
			{"GetPortfolioMarginUSDTMarginedTradingQuantitativeRulesIndicator", `{}`, func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.GetPortfolioMarginUSDTMarginedTradingQuantitativeRulesIndicator(ctx, delivery)
			}},
			{"GetPortfolioMarginUSDTMarginedPositionInformation", `[]`, func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.GetPortfolioMarginUSDTMarginedPositionInformation(ctx, delivery)
			}},
			{"GetPortfolioMarginUSDTMarginedNotionalAndLeverageBrackets", `[]`, func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.GetPortfolioMarginUSDTMarginedNotionalAndLeverageBrackets(ctx, delivery)
			}},
			{"CancelAllPortfolioMarginUSDTMarginedOrders", `{"code":200,"msg":"success"}`, func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.CancelAllPortfolioMarginUSDTMarginedOrders(ctx, delivery)
			}},
			{"GetPortfolioMarginUSDTMarginedOrder", `{}`, func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.GetPortfolioMarginUSDTMarginedOrder(ctx, delivery, 73, "")
			}},
			{"NewPortfolioMarginUSDTMarginedOrder", `{}`, func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.NewPortfolioMarginUSDTMarginedOrder(ctx, &PortfolioMarginUSDTMarginedOrderRequest{Symbol: delivery, Side: order.Buy, OrderType: "LIMIT", TimeInForce: "GTC", Price: 100, Quantity: 1})
			}},
			{"CancelPortfolioMarginUSDTMarginedOrder", `{}`, func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.CancelPortfolioMarginUSDTMarginedOrder(ctx, delivery, 73, "")
			}},
			{"GetAllPortfolioMarginUSDTMarginedOpenOrders", `[]`, func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.GetAllPortfolioMarginUSDTMarginedOpenOrders(ctx, delivery)
			}},
			{"GetAllPortfolioMarginUSDTMarginedOrders", `[]`, func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.GetAllPortfolioMarginUSDTMarginedOrders(ctx, &PortfolioMarginUSDTMarginedOrdersRequest{Symbol: delivery})
			}},
			{"GetPortfolioMarginUSDTMarginedOpenOrder", `{}`, func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.GetPortfolioMarginUSDTMarginedOpenOrder(ctx, delivery, 73, "")
			}},
			{"GetUsersPortfolioMarginUSDTMarginedForceOrders", `[]`, func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.GetUsersPortfolioMarginUSDTMarginedForceOrders(ctx, &PortfolioMarginForceOrdersRequest{Symbol: delivery})
			}},
			{"GetPortfolioMarginUSDTMarginedAccountTradeList", `[]`, func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.GetPortfolioMarginUSDTMarginedAccountTradeList(ctx, &PortfolioMarginUSDTMarginedAccountTradeListRequest{Symbol: delivery})
			}},
			{"GetPortfolioMarginUSDTMarginedPositionAutoDeleveragingQuantileEstimation", `[]`, func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.GetPortfolioMarginUSDTMarginedPositionAutoDeleveragingQuantileEstimation(ctx, delivery)
			}},
			{"NewPortfolioMarginUSDTMarginedAlgoOrder", `{}`, func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.NewPortfolioMarginUSDTMarginedAlgoOrder(ctx, &PortfolioMarginUSDTMarginedAlgoOrderRequest{Symbol: delivery, Side: order.Buy, AlgoType: "CONDITIONAL", OrderType: "STOP_MARKET", TriggerPrice: 100, Quantity: 1})
			}},
			{"CancelAllPortfolioMarginUSDTMarginedAlgoOpenOrders", `{"code":200,"msg":"success"}`, func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.CancelAllPortfolioMarginUSDTMarginedAlgoOpenOrders(ctx, delivery)
			}},
			{"GetPortfolioMarginUSDTMarginedOpenAlgoOrders", `[]`, func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.GetPortfolioMarginUSDTMarginedOpenAlgoOrders(ctx, delivery, "", 0)
			}},
			{"GetPortfolioMarginUSDTMarginedAlgoOrderHistory", `[]`, func(ctx context.Context, ex *Exchange) (any, error) {
				return ex.GetPortfolioMarginUSDTMarginedAlgoOrderHistory(ctx, &PortfolioMarginAlgoOrderHistoryRequest{Symbol: delivery})
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var requests atomic.Int32
				ex := newPortfolioMarginTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					assert.Equal(t, "BTCUSDT_261225", r.URL.Query().Get("symbol"), "the request should send the delivery contract's symbol")
					_, err := w.Write([]byte(tc.reply))
					assert.NoError(t, err, "Write should not error")
				})
				_, err := tc.call(t.Context(), ex)
				require.NoError(t, err, "the method must not error")
				assert.Equal(t, int32(1), requests.Load(), "the method should send one request")
			})
		}
	})
}

func TestGetPortfolioMarginAccountBalance(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	for _, tc := range []struct {
		name string
		ccy  currency.Code
		exp  []AccountBalanceResponse
	}{
		{name: "allAssets", ccy: currency.EMPTYCODE, exp: []AccountBalanceResponse{
			{
				Asset:                     currency.USDT,
				TotalWalletBalance:        139.22469206,
				CrossMarginAsset:          103,
				CrossMarginBorrowed:       10,
				CrossMarginFree:           100,
				CrossMarginInterest:       0.72469206,
				CrossMarginLocked:         3,
				USDTMarginedWalletBalance: 12.5,
				USDTMarginedUnrealisedPNL: 23.72469206,
				CoinMarginedWalletBalance: 23.72469206,
				CoinMarginedUnrealisedPNL: -1.25,
				UpdateTime:                types.Time(time.UnixMilli(1617939110373)),
				NegativeBalance:           0.5,
			},
		}},
		{name: "asset", ccy: currency.BTC, exp: []AccountBalanceResponse{
			{
				Asset:                     currency.BTC,
				TotalWalletBalance:        0.31,
				CrossMarginBorrowed:       0.01,
				CrossMarginFree:           0.2,
				CrossMarginInterest:       0.0001,
				CrossMarginLocked:         0.05,
				USDTMarginedWalletBalance: 0.04,
				USDTMarginedUnrealisedPNL: 0.002,
				CoinMarginedWalletBalance: 0.02,
				CoinMarginedUnrealisedPNL: -0.001,
				UpdateTime:                types.Time(time.UnixMilli(1617939110373)),
				NegativeBalance:           0.003,
			},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.GetPortfolioMarginAccountBalance(t.Context(), tc.ccy)
			require.NoError(t, err, "GetPortfolioMarginAccountBalance must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "GetPortfolioMarginAccountBalance should decode every field")
				return
			}
			assert.NotEmpty(t, result, "GetPortfolioMarginAccountBalance should return balances")
		})
	}
}

func TestGetPortfolioMarginAccountInformation(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetPortfolioMarginAccountInformation(t.Context())
	require.NoError(t, err, "GetPortfolioMarginAccountInformation must not error")
	if mockTests && !e.HTTPRecording {
		exp := &PortfolioMarginAccountInformationResponse{
			UniMMR:                   5167.92171923,
			AccountEquity:            73.47428058,
			ActualEquity:             122607.35137903,
			AccountInitialMargin:     23.72469206,
			AccountMaintenanceMargin: 23.72469206,
			AccountStatus:            "NORMAL",
			VirtualMaxWithdrawAmount: 1627523.32459208,
			TotalAvailableBalance:    49.75,
			TotalMarginOpenLoss:      1.5,
			UpdateTime:               types.Time(time.UnixMilli(1657707212154)),
		}
		assert.Equal(t, exp, result, "GetPortfolioMarginAccountInformation should decode every field")
		return
	}
	assert.NotEmpty(t, result.AccountStatus, "GetPortfolioMarginAccountInformation should return an account status")
}

func TestPortfolioMarginBNBTransfer(t *testing.T) {
	t.Parallel()
	_, err := e.PortfolioMarginBNBTransfer(t.Context(), 0, "TO_UM")
	require.ErrorIs(t, err, limits.ErrAmountBelowMin, "PortfolioMarginBNBTransfer must reject a zero amount")
	_, err = e.PortfolioMarginBNBTransfer(t.Context(), 0.0001, "")
	require.ErrorIs(t, err, errTransferSideRequired, "PortfolioMarginBNBTransfer must reject an empty transfer side")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.PortfolioMarginBNBTransfer(t.Context(), 0.0001, "TO_UM")
	require.NoError(t, err, "PortfolioMarginBNBTransfer must not error")
	if mockTests && !e.HTTPRecording {
		exp := &PortfolioMarginTransactionResponse{
			TransactionID: 100000001,
		}
		assert.Equal(t, exp, result, "PortfolioMarginBNBTransfer should decode every field")
		return
	}
	assert.NotZero(t, result.TransactionID, "PortfolioMarginBNBTransfer should return a transaction ID")
}

func TestPortfolioMarginTransferBNB(t *testing.T) {
	t.Parallel()
	for _, route := range []struct {
		name  string
		ePath exchange.URL
		path  string
		limit request.EndpointLimit
	}{
		{"portfolio margin", exchange.RestFuturesSupplementary, "/papi/v1/bnb-transfer", portfolioMarginBNBTransferRate},
		{"portfolio margin pro", exchange.RestSpotSupplementary, "/sapi/v1/portfolio/bnb-transfer", transferBNBRate},
	} {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				name         string
				amount       float64
				transferSide BNBTransferSide
				err          error
			}{
				{"zero amount", 0, BNBTransferSideToUSDTMargined, limits.ErrAmountBelowMin},
				{"negative amount", -0.0001, BNBTransferSideToUSDTMargined, limits.ErrAmountBelowMin},
				{"empty transfer side", 0.0001, "", errTransferSideRequired},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					result, err := e.portfolioMarginTransferBNB(t.Context(), route.ePath, route.path, tc.amount, tc.transferSide, route.limit)
					require.ErrorIs(t, err, tc.err, "portfolioMarginTransferBNB must return the expected error")
					assert.Nil(t, result, "portfolioMarginTransferBNB should return no transfer")
				})
			}
			for _, tc := range []struct {
				name         string
				amount       float64
				transferSide BNBTransferSide
				params       url.Values
			}{
				{"into USDⓈ-M futures", 0.0001, BNBTransferSideToUSDTMargined, url.Values{"amount": {"0.0001"}, "transferSide": {"TO_UM"}}},
				{"out of USDⓈ-M futures", 1.5, BNBTransferSideFromUSDTMargined, url.Values{"amount": {"1.5"}, "transferSide": {"FROM_UM"}}},
				{"out of USDⓈ-M futures to eight decimals", 1.23456789, BNBTransferSideFromUSDTMargined, url.Values{"amount": {"1.23456789"}, "transferSide": {"FROM_UM"}}},
				{"the smallest BNB amount", 0.00000001, BNBTransferSideToUSDTMargined, url.Values{"amount": {"0.00000001"}, "transferSide": {"TO_UM"}}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					ex, sent := newSupplementaryRequestExchange(t, supplementaryRequest{route.ePath, http.MethodPost, route.path, tc.params, route.limit, `{"tranId":100000001}`})
					result, err := ex.portfolioMarginTransferBNB(t.Context(), route.ePath, route.path, tc.amount, tc.transferSide, route.limit)
					require.NoError(t, err, "portfolioMarginTransferBNB must not error")
					assert.Equal(t, &PortfolioMarginTransactionResponse{TransactionID: 100000001}, result, "portfolioMarginTransferBNB should decode the transfer")
					assert.Equal(t, 1, sent(), "portfolioMarginTransferBNB should send one request")
				})
			}
			t.Run("mocked or live", func(t *testing.T) {
				t.Parallel()
				sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
				result, err := e.portfolioMarginTransferBNB(t.Context(), route.ePath, route.path, 0.0001, BNBTransferSideToUSDTMargined, route.limit)
				require.NoError(t, err, "portfolioMarginTransferBNB must not error")
				if mockTests && !e.HTTPRecording {
					assert.Equal(t, &PortfolioMarginTransactionResponse{TransactionID: 100000001}, result, "portfolioMarginTransferBNB should decode every field")
					return
				}
				assert.NotZero(t, result.TransactionID, "portfolioMarginTransferBNB should return a transaction ID")
			})
		})
	}
}

func TestGetPortfolioMarginAutoRepayFuturesStatus(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetPortfolioMarginAutoRepayFuturesStatus(t.Context())
	require.NoError(t, err, "GetPortfolioMarginAutoRepayFuturesStatus must not error")
	if mockTests && !e.HTTPRecording {
		exp := &PortfolioMarginAutoRepayFuturesStatusResponse{
			AutoRepay: true,
		}
		assert.Equal(t, exp, result, "GetPortfolioMarginAutoRepayFuturesStatus should decode every field")
		return
	}
	assert.NotNil(t, result, "GetPortfolioMarginAutoRepayFuturesStatus should return a status")
}

func TestChangePortfolioMarginAutoRepayFuturesStatus(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.ChangePortfolioMarginAutoRepayFuturesStatus(t.Context(), false)
	require.NoError(t, err, "ChangePortfolioMarginAutoRepayFuturesStatus must not error")
	if mockTests && !e.HTTPRecording {
		exp := &PortfolioMarginMessageResponse{
			Message: "success",
		}
		assert.Equal(t, exp, result, "ChangePortfolioMarginAutoRepayFuturesStatus should decode every field")
		return
	}
	assert.Equal(t, "success", result.Message, "ChangePortfolioMarginAutoRepayFuturesStatus should report success")
}

func TestPortfolioMarginChangeAutoRepayFuturesStatus(t *testing.T) {
	t.Parallel()
	for _, route := range []struct {
		name  string
		ePath exchange.URL
		path  string
		limit request.EndpointLimit
	}{
		{"portfolio margin", exchange.RestFuturesSupplementary, "/papi/v1/repay-futures-switch", portfolioMarginChangeAutoRepayFuturesStatusRate},
		{"portfolio margin pro", exchange.RestSpotSupplementary, "/sapi/v1/portfolio/repay-futures-switch", changeAutoRepayFuturesStatusRate},
	} {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				name      string
				autoRepay bool
				params    url.Values
			}{
				{"turned on", true, url.Values{"autoRepay": {"true"}}},
				{"turned off", false, url.Values{"autoRepay": {"false"}}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					ex, sent := newSupplementaryRequestExchange(t, supplementaryRequest{route.ePath, http.MethodPost, route.path, tc.params, route.limit, `{"msg":"success"}`})
					result, err := ex.portfolioMarginChangeAutoRepayFuturesStatus(t.Context(), route.ePath, route.path, tc.autoRepay, route.limit)
					require.NoError(t, err, "portfolioMarginChangeAutoRepayFuturesStatus must not error")
					assert.Equal(t, &PortfolioMarginMessageResponse{Message: "success"}, result, "portfolioMarginChangeAutoRepayFuturesStatus should decode the reply")
					assert.Equal(t, 1, sent(), "portfolioMarginChangeAutoRepayFuturesStatus should send one request")
				})
			}
			t.Run("mocked or live", func(t *testing.T) {
				t.Parallel()
				sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
				result, err := e.portfolioMarginChangeAutoRepayFuturesStatus(t.Context(), route.ePath, route.path, false, route.limit)
				require.NoError(t, err, "portfolioMarginChangeAutoRepayFuturesStatus must not error")
				if mockTests && !e.HTTPRecording {
					assert.Equal(t, &PortfolioMarginMessageResponse{Message: "success"}, result, "portfolioMarginChangeAutoRepayFuturesStatus should decode every field")
					return
				}
				assert.Equal(t, "success", result.Message, "portfolioMarginChangeAutoRepayFuturesStatus should report success")
			})
		})
	}
}

func TestChangePortfolioMarginCoinMarginedInitialLeverage(t *testing.T) {
	t.Parallel()
	_, err := e.ChangePortfolioMarginCoinMarginedInitialLeverage(t.Context(), currency.EMPTYPAIR, 29)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "ChangePortfolioMarginCoinMarginedInitialLeverage must reject an empty symbol")
	_, err = e.ChangePortfolioMarginCoinMarginedInitialLeverage(t.Context(), currency.NewPairWithDelimiter("BTCUSD", "PERP", currency.UnderscoreDelimiter), 0)
	require.ErrorIs(t, err, errLeverageRequired, "ChangePortfolioMarginCoinMarginedInitialLeverage must reject a zero leverage")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	ensureTradablePairs(t)
	result, err := e.ChangePortfolioMarginCoinMarginedInitialLeverage(t.Context(), coinmTradablePair, 29)
	require.NoError(t, err, "ChangePortfolioMarginCoinMarginedInitialLeverage must not error")
	if mockTests && !e.HTTPRecording {
		exp := &PortfolioMarginCoinMarginedInitialLeverageResponse{
			Leverage:    29,
			MaxQuantity: 1000,
			Symbol:      "BTCUSD_PERP",
		}
		assert.Equal(t, exp, result, "ChangePortfolioMarginCoinMarginedInitialLeverage should decode every field")
		return
	}
	assert.Equal(t, uint64(29), result.Leverage, "ChangePortfolioMarginCoinMarginedInitialLeverage should return the new leverage")
}

func TestGetPortfolioMarginCoinMarginedCurrentPositionMode(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetPortfolioMarginCoinMarginedCurrentPositionMode(t.Context())
	require.NoError(t, err, "GetPortfolioMarginCoinMarginedCurrentPositionMode must not error")
	if mockTests && !e.HTTPRecording {
		exp := &PortfolioMarginPositionModeResponse{
			DualSidePosition: true,
		}
		assert.Equal(t, exp, result, "GetPortfolioMarginCoinMarginedCurrentPositionMode should decode every field")
		return
	}
	assert.NotNil(t, result, "GetPortfolioMarginCoinMarginedCurrentPositionMode should return a position mode")
}

func TestChangePortfolioMarginCoinMarginedPositionMode(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.ChangePortfolioMarginCoinMarginedPositionMode(t.Context(), true)
	require.NoError(t, err, "ChangePortfolioMarginCoinMarginedPositionMode must not error")
	if mockTests && !e.HTTPRecording {
		exp := &SuccessResponse{
			Code:    200,
			Message: "success",
		}
		assert.Equal(t, exp, result, "ChangePortfolioMarginCoinMarginedPositionMode should decode every field")
		return
	}
	assert.Equal(t, "success", result.Message, "ChangePortfolioMarginCoinMarginedPositionMode should report success")
}

func TestChangePortfolioMarginUSDTMarginedInitialLeverage(t *testing.T) {
	t.Parallel()
	_, err := e.ChangePortfolioMarginUSDTMarginedInitialLeverage(t.Context(), currency.EMPTYPAIR, 29)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "ChangePortfolioMarginUSDTMarginedInitialLeverage must reject an empty symbol")
	_, err = e.ChangePortfolioMarginUSDTMarginedInitialLeverage(t.Context(), currency.NewBTCUSDT(), 0)
	require.ErrorIs(t, err, errLeverageRequired, "ChangePortfolioMarginUSDTMarginedInitialLeverage must reject a zero leverage")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	ensureTradablePairs(t)
	result, err := e.ChangePortfolioMarginUSDTMarginedInitialLeverage(t.Context(), usdtmTradablePair, 29)
	require.NoError(t, err, "ChangePortfolioMarginUSDTMarginedInitialLeverage must not error")
	if mockTests && !e.HTTPRecording {
		exp := &PortfolioMarginUSDTMarginedInitialLeverageResponse{
			Leverage:         29,
			MaxNotionalValue: 1000000,
			Symbol:           "BTCUSDT",
		}
		assert.Equal(t, exp, result, "ChangePortfolioMarginUSDTMarginedInitialLeverage should decode every field")
		return
	}
	assert.Equal(t, uint64(29), result.Leverage, "ChangePortfolioMarginUSDTMarginedInitialLeverage should return the new leverage")
}

func TestPortfolioMarginLeverageParams(t *testing.T) {
	t.Parallel()
	cmPair := currency.NewPairWithDelimiter("BTCUSD", "PERP", currency.UnderscoreDelimiter)
	for _, tc := range []struct {
		name     string
		symbol   currency.Pair
		a        asset.Item
		leverage uint64
		exp      url.Values
		err      error
	}{
		{name: "empty symbol", a: asset.USDTMarginedFutures, leverage: 29, err: currency.ErrCurrencyPairEmpty},
		{name: "zero leverage", symbol: cmPair, a: asset.CoinMarginedFutures, err: errLeverageRequired},
		{name: "asset without a pair format", symbol: currency.NewBTCUSDT(), a: asset.Futures, leverage: 29, err: currency.ErrAssetNotFound},
		{name: "COIN-M perpetual", symbol: cmPair, a: asset.CoinMarginedFutures, leverage: 29, exp: url.Values{"symbol": {"BTCUSD_PERP"}, "leverage": {"29"}}},
		{name: "USDⓈ-M perpetual", symbol: currency.NewBTCUSDT(), a: asset.USDTMarginedFutures, leverage: 29, exp: url.Values{"symbol": {"BTCUSDT"}, "leverage": {"29"}}},
		{name: "leverage of one", symbol: currency.NewBTCUSDT(), a: asset.USDTMarginedFutures, leverage: 1, exp: url.Values{"symbol": {"BTCUSDT"}, "leverage": {"1"}}},
		{name: "USDⓈ-M delivery contract", symbol: currency.NewPair(currency.NewCode("BTCUSDT"), currency.NewCode("261225")), a: asset.USDTMarginedFutures, leverage: 125, exp: url.Values{"symbol": {"BTCUSDT_261225"}, "leverage": {"125"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params, err := e.portfolioMarginLeverageParams(tc.symbol, tc.a, tc.leverage)
			require.ErrorIs(t, err, tc.err, "portfolioMarginLeverageParams must return the expected error")
			assert.Equal(t, tc.exp, params, "portfolioMarginLeverageParams should return the expected parameters")
		})
	}
}

func TestGetPortfolioMarginUSDTMarginedCurrentPositionMode(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetPortfolioMarginUSDTMarginedCurrentPositionMode(t.Context())
	require.NoError(t, err, "GetPortfolioMarginUSDTMarginedCurrentPositionMode must not error")
	if mockTests && !e.HTTPRecording {
		exp := &PortfolioMarginPositionModeResponse{
			DualSidePosition: true,
		}
		assert.Equal(t, exp, result, "GetPortfolioMarginUSDTMarginedCurrentPositionMode should decode every field")
		return
	}
	assert.NotNil(t, result, "GetPortfolioMarginUSDTMarginedCurrentPositionMode should return a position mode")
}

func TestChangePortfolioMarginUSDTMarginedPositionMode(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.ChangePortfolioMarginUSDTMarginedPositionMode(t.Context(), true)
	require.NoError(t, err, "ChangePortfolioMarginUSDTMarginedPositionMode must not error")
	if mockTests && !e.HTTPRecording {
		exp := &SuccessResponse{
			Code:    200,
			Message: "success",
		}
		assert.Equal(t, exp, result, "ChangePortfolioMarginUSDTMarginedPositionMode should decode every field")
		return
	}
	assert.Equal(t, "success", result.Message, "ChangePortfolioMarginUSDTMarginedPositionMode should report success")
}

func TestPortfolioMarginChangePositionMode(t *testing.T) {
	t.Parallel()
	for _, route := range []struct {
		name string
		path string
	}{
		{"COIN-M", "/papi/v1/cm/positionSide/dual"},
		{"USDⓈ-M", "/papi/v1/um/positionSide/dual"},
	} {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				name             string
				dualSidePosition bool
				params           url.Values
			}{
				{"hedge mode", true, url.Values{"dualSidePosition": {"true"}}},
				{"one-way mode", false, url.Values{"dualSidePosition": {"false"}}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					ex, sent := newSupplementaryRequestExchange(t, supplementaryRequest{exchange.RestFuturesSupplementary, http.MethodPost, route.path, tc.params, portfolioMarginDefaultRate, `{"code":200,"msg":"success"}`})
					result, err := ex.portfolioMarginChangePositionMode(t.Context(), route.path, tc.dualSidePosition)
					require.NoError(t, err, "portfolioMarginChangePositionMode must not error")
					assert.Equal(t, &SuccessResponse{Code: 200, Message: "success"}, result, "portfolioMarginChangePositionMode should decode the reply")
					assert.Equal(t, 1, sent(), "portfolioMarginChangePositionMode should send one request")
				})
			}
			t.Run("mocked or live", func(t *testing.T) {
				t.Parallel()
				sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
				result, err := e.portfolioMarginChangePositionMode(t.Context(), route.path, true)
				require.NoError(t, err, "portfolioMarginChangePositionMode must not error")
				if mockTests && !e.HTTPRecording {
					assert.Equal(t, &SuccessResponse{Code: 200, Message: "success"}, result, "portfolioMarginChangePositionMode should decode every field")
					return
				}
				assert.Equal(t, "success", result.Message, "portfolioMarginChangePositionMode should report success")
			})
		})
	}
}

func TestGetPortfolioMarginCoinMarginedNotionalAndLeverageBrackets(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ensureTradablePairs(t)
	result, err := e.GetPortfolioMarginCoinMarginedNotionalAndLeverageBrackets(t.Context(), coinmTradablePair)
	require.NoError(t, err, "GetPortfolioMarginCoinMarginedNotionalAndLeverageBrackets must not error")
	if mockTests && !e.HTTPRecording {
		exp := []PortfolioMarginCoinMarginedNotionalAndLeverageResponse{
			{
				Symbol: "BTCUSD_PERP",
				Brackets: []PortfolioMarginCoinMarginedNotionalBracket{
					{
						Bracket:                1,
						InitialLeverage:        125,
						QuantityCap:            50,
						MaintenanceMarginRatio: 0.004,
					},
					{
						Bracket:                2,
						InitialLeverage:        100,
						QuantityCap:            100,
						QuantityFloor:          50,
						MaintenanceMarginRatio: 0.005,
						Cumulative:             0.05,
					},
				},
			},
		}
		assert.Equal(t, exp, result, "GetPortfolioMarginCoinMarginedNotionalAndLeverageBrackets should decode every field")
		return
	}
	assert.NotEmpty(t, result, "GetPortfolioMarginCoinMarginedNotionalAndLeverageBrackets should return brackets")
}

func TestPortfolioMarginFundAutoCollection(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.PortfolioMarginFundAutoCollection(t.Context())
	require.NoError(t, err, "PortfolioMarginFundAutoCollection must not error")
	if mockTests && !e.HTTPRecording {
		exp := &PortfolioMarginMessageResponse{
			Message: "success",
		}
		assert.Equal(t, exp, result, "PortfolioMarginFundAutoCollection should decode every field")
		return
	}
	assert.Equal(t, "success", result.Message, "PortfolioMarginFundAutoCollection should report success")
}

func TestPortfolioMarginFundCollectionByAsset(t *testing.T) {
	t.Parallel()
	_, err := e.PortfolioMarginFundCollectionByAsset(t.Context(), currency.EMPTYCODE)
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "PortfolioMarginFundCollectionByAsset must reject an empty asset")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.PortfolioMarginFundCollectionByAsset(t.Context(), currency.ETH)
	require.NoError(t, err, "PortfolioMarginFundCollectionByAsset must not error")
	if mockTests && !e.HTTPRecording {
		exp := &PortfolioMarginMessageResponse{
			Message: "success",
		}
		assert.Equal(t, exp, result, "PortfolioMarginFundCollectionByAsset should decode every field")
		return
	}
	assert.Equal(t, "success", result.Message, "PortfolioMarginFundCollectionByAsset should report success")
}

func TestRequestFundCollectionByAsset(t *testing.T) {
	t.Parallel()
	for _, route := range []struct {
		name       string
		ePath      exchange.URL
		host, path string
		limit      request.EndpointLimit
		recorded   currency.Code
	}{
		{"portfolio margin", exchange.RestFuturesSupplementary, "papi.test", "/papi/v1/asset-collection", portfolioMarginFundCollectionByAssetRate, currency.ETH},
		{"portfolio margin pro", exchange.RestSpotSupplementary, "sapi.test", "/sapi/v1/portfolio/asset-collection", fundCollectionByAssetRate, currency.LTC},
	} {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			t.Run("empty asset", func(t *testing.T) {
				t.Parallel()
				ex, sent := newExactRequestsExchange(t)
				result, err := ex.requestFundCollectionByAsset(t.Context(), route.ePath, route.path, currency.EMPTYCODE, route.limit)
				require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "requestFundCollectionByAsset must reject an empty asset")
				assert.Nil(t, result, "requestFundCollectionByAsset should return no message")
				assert.Zero(t, sent(), "requestFundCollectionByAsset should send nothing")
			})
			for _, tc := range []struct {
				name  string
				asset currency.Code
				sent  string
			}{
				{"asset in upper case", currency.USDT, "USDT"},
				{"asset in lower case", currency.NewCode("1000shib"), "1000SHIB"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					ex, sent := newExactRequestsExchange(t, exactRequest{"signed POST " + route.host + route.path + "?asset=" + tc.sent, `{"msg":"success"}`})
					limitRequestsTo(t, ex, route.limit)
					result, err := ex.requestFundCollectionByAsset(t.Context(), route.ePath, route.path, tc.asset, route.limit)
					require.NoError(t, err, "requestFundCollectionByAsset must not error")
					assert.Equal(t, &PortfolioMarginMessageResponse{Message: "success"}, result, "requestFundCollectionByAsset should return Binance's message")
					assert.Equal(t, 1, sent(), "requestFundCollectionByAsset should send one request")
				})
			}
			t.Run("a collection refused for its timestamp", func(t *testing.T) {
				t.Parallel()
				ex, _ := newExactRequestsExchange(t, exactRequest{"signed POST " + route.host + route.path + "?asset=USDT", `{"code":-1021,"msg":"Timestamp for this request is outside of the recvWindow."}`})
				result, err := ex.requestFundCollectionByAsset(t.Context(), route.ePath, route.path, currency.USDT, route.limit)
				var apiErr *APIError
				require.ErrorAs(t, err, &apiErr, "requestFundCollectionByAsset must return the refusal")
				assert.Equal(t, &APIError{Code: -1021, Message: "Timestamp for this request is outside of the recvWindow."}, apiErr, "requestFundCollectionByAsset should return the refusal as sent")
				assert.ErrorIs(t, err, request.ErrBadStatus, "requestFundCollectionByAsset should return the refusal's HTTP status")
				assert.Nil(t, result, "requestFundCollectionByAsset should return no message")
			})
			t.Run("mocked or live", func(t *testing.T) {
				t.Parallel()
				sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
				result, err := e.requestFundCollectionByAsset(t.Context(), route.ePath, route.path, route.recorded, route.limit)
				require.NoError(t, err, "requestFundCollectionByAsset must not error")
				if mockTests && !e.HTTPRecording {
					assert.Equal(t, &PortfolioMarginMessageResponse{Message: "success"}, result, "requestFundCollectionByAsset should decode every field")
					return
				}
				assert.Equal(t, "success", result.Message, "requestFundCollectionByAsset should report success")
			})
		})
	}
}

func TestGetPortfolioMarginCoinMarginedAccountDetail(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetPortfolioMarginCoinMarginedAccountDetail(t.Context())
	require.NoError(t, err, "GetPortfolioMarginCoinMarginedAccountDetail must not error")
	if mockTests && !e.HTTPRecording {
		exp := &PortfolioMarginCoinMarginedAccountDetailResponse{
			Assets: []PortfolioMarginAccountDetailAsset{
				{
					Asset:                  currency.BTC,
					CrossWalletBalance:     0.00241969,
					CrossUnrealisedPNL:     0.00000123,
					MaintenanceMargin:      0.00000456,
					InitialMargin:          0.0005,
					PositionInitialMargin:  0.0004,
					OpenOrderInitialMargin: 0.0001,
					UpdateTime:             types.Time(time.UnixMilli(1625474304765)),
				},
			},
			Positions: []PortfolioMarginCoinMarginedAccountDetailPosition{
				{
					Symbol:                 "BTCUSD_PERP",
					PositionAmount:         1,
					InitialMargin:          0.0005,
					MaintenanceMargin:      0.00000456,
					UnrealisedProfit:       0.00000123,
					PositionInitialMargin:  0.0004,
					OpenOrderInitialMargin: 0.0001,
					Leverage:               125,
					PositionSide:           "BOTH",
					EntryPrice:             9975.12,
					MaxQuantity:            50,
					UpdateTime:             types.Time(time.UnixMilli(1625474304765)),
				},
			},
		}
		assert.Equal(t, exp, result, "GetPortfolioMarginCoinMarginedAccountDetail should decode every field")
		return
	}
	assert.NotNil(t, result, "GetPortfolioMarginCoinMarginedAccountDetail should return account details")
}

func TestGetPortfolioMarginCoinMarginedIncomeHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetPortfolioMarginCoinMarginedIncomeHistory(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetPortfolioMarginCoinMarginedIncomeHistory must reject a nil request")
	startTime, endTime := getTime()
	_, err = e.GetPortfolioMarginCoinMarginedIncomeHistory(t.Context(), &PortfolioMarginIncomeHistoryRequest{StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetPortfolioMarginCoinMarginedIncomeHistory must reject a start time after the end time")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ensureTradablePairs(t)
	result, err := e.GetPortfolioMarginCoinMarginedIncomeHistory(t.Context(), &PortfolioMarginIncomeHistoryRequest{Symbol: coinmTradablePair, IncomeType: "REALIZED_PNL", StartTime: startTime, EndTime: endTime, Limit: 10})
	require.NoError(t, err, "GetPortfolioMarginCoinMarginedIncomeHistory must not error")
	if mockTests && !e.HTTPRecording {
		exp := []IncomeItemResponse{
			{
				Symbol:        "BTCUSD_PERP",
				IncomeType:    "REALIZED_PNL",
				Income:        -0.00000375,
				Asset:         currency.BTC,
				Info:          "REALIZED_PNL",
				Time:          types.Time(time.Unix(1744110000, 0)),
				TransactionID: "9689322392",
				TradeID:       "2059192",
			},
		}
		assert.Equal(t, exp, result, "GetPortfolioMarginCoinMarginedIncomeHistory should decode every field")
		return
	}
	assert.NotNil(t, result, "GetPortfolioMarginCoinMarginedIncomeHistory should return income records")
}

func TestGetPortfolioMarginMarginBorrowOrLoanInterestHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetPortfolioMarginMarginBorrowOrLoanInterestHistory(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetPortfolioMarginMarginBorrowOrLoanInterestHistory must reject a nil request")
	startTime, endTime := getTime()
	_, err = e.GetPortfolioMarginMarginBorrowOrLoanInterestHistory(t.Context(), &PortfolioMarginMarginInterestHistoryRequest{StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetPortfolioMarginMarginBorrowOrLoanInterestHistory must reject a start time after the end time")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetPortfolioMarginMarginBorrowOrLoanInterestHistory(t.Context(), &PortfolioMarginMarginInterestHistoryRequest{Asset: currency.ETH, StartTime: startTime, EndTime: endTime, Current: 10, Size: 1, Archived: true})
	require.NoError(t, err, "GetPortfolioMarginMarginBorrowOrLoanInterestHistory must not error")
	if mockTests && !e.HTTPRecording {
		exp := &PortfolioMarginMarginInterestHistoryResponse{
			Rows: []PortfolioMarginMarginInterest{
				{
					TransactionID:       1352286576452864800,
					InterestAccuredTime: types.Time(time.Unix(1744110000, 0)),
					Asset:               currency.ETH,
					RawAsset:            currency.ETH,
					Principal:           45.3313,
					Interest:            0.00024995,
					InterestRate:        0.00013233,
					Type:                "ON_BORROW",
				},
			},
			Total: 1,
		}
		assert.Equal(t, exp, result, "GetPortfolioMarginMarginBorrowOrLoanInterestHistory should decode every field")
		return
	}
	assert.NotNil(t, result, "GetPortfolioMarginMarginBorrowOrLoanInterestHistory should return interest records")
}

func TestGetPortfolioMarginUSDTMarginedAccountDetail(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetPortfolioMarginUSDTMarginedAccountDetail(t.Context())
	require.NoError(t, err, "GetPortfolioMarginUSDTMarginedAccountDetail must not error")
	if mockTests && !e.HTTPRecording {
		exp := &PortfolioMarginUSDTMarginedAccountDetailResponse{
			Assets: []PortfolioMarginAccountDetailAsset{
				{
					Asset:                  currency.USDT,
					CrossWalletBalance:     23.72469206,
					CrossUnrealisedPNL:     1.25,
					MaintenanceMargin:      0.42,
					InitialMargin:          10.5,
					PositionInitialMargin:  10,
					OpenOrderInitialMargin: 0.5,
					UpdateTime:             types.Time(time.UnixMilli(1625474304765)),
				},
			},
			Positions: []PortfolioMarginUSDTMarginedAccountDetailPosition{
				{
					Symbol:                 "BTCUSDT",
					InitialMargin:          10.5,
					MaintenanceMargin:      0.42,
					UnrealisedProfit:       1.25,
					PositionInitialMargin:  10,
					OpenOrderInitialMargin: 0.5,
					Leverage:               100,
					EntryPrice:             62000.5,
					MaxNotional:            250000,
					BidNotional:            50,
					AskNotional:            25,
					PositionSide:           "BOTH",
					PositionAmount:         0.017,
					UpdateTime:             types.Time(time.UnixMilli(1625474304765)),
				},
			},
		}
		assert.Equal(t, exp, result, "GetPortfolioMarginUSDTMarginedAccountDetail should decode every field")
		return
	}
	assert.NotNil(t, result, "GetPortfolioMarginUSDTMarginedAccountDetail should return account details")
}

func TestGetPortfolioMarginUSDTMarginedIncomeHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetPortfolioMarginUSDTMarginedIncomeHistory(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetPortfolioMarginUSDTMarginedIncomeHistory must reject a nil request")
	startTime, endTime := getTime()
	_, err = e.GetPortfolioMarginUSDTMarginedIncomeHistory(t.Context(), &PortfolioMarginIncomeHistoryRequest{StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetPortfolioMarginUSDTMarginedIncomeHistory must reject a start time after the end time")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ensureTradablePairs(t)
	result, err := e.GetPortfolioMarginUSDTMarginedIncomeHistory(t.Context(), &PortfolioMarginIncomeHistoryRequest{Symbol: usdtmTradablePair, IncomeType: "COMMISSION", StartTime: startTime, EndTime: endTime, Limit: 10})
	require.NoError(t, err, "GetPortfolioMarginUSDTMarginedIncomeHistory must not error")
	if mockTests && !e.HTTPRecording {
		exp := []IncomeItemResponse{
			{
				Symbol:        "BTCUSDT",
				IncomeType:    "COMMISSION",
				Income:        -0.01,
				Asset:         currency.USDT,
				Info:          "COMMISSION",
				Time:          types.Time(time.Unix(1744110000, 0)),
				TransactionID: "9689322393",
				TradeID:       "2059193",
			},
		}
		assert.Equal(t, exp, result, "GetPortfolioMarginUSDTMarginedIncomeHistory should decode every field")
		return
	}
	assert.NotNil(t, result, "GetPortfolioMarginUSDTMarginedIncomeHistory should return income records")
}

func TestPortfolioMarginIncomeHistory(t *testing.T) {
	t.Parallel()
	startTime, endTime := time.UnixMilli(1744103854944), time.UnixMilli(1744190254944)
	for _, route := range []struct {
		name                   string
		path                   string
		a                      asset.Item
		limit                  request.EndpointLimit
		pair, delivery         currency.Pair
		symbol, deliverySymbol string
		incomeType             IncomeType
		reply                  string
		exp                    []IncomeItemResponse
	}{
		{
			name: "COIN-M", path: "/papi/v1/cm/income", a: asset.CoinMarginedFutures, limit: portfolioMarginGetCoinMarginedIncomeHistoryRate,
			pair: currency.NewPairWithDelimiter("BTCUSD", "PERP", currency.UnderscoreDelimiter), symbol: "BTCUSD_PERP",
			delivery: currency.NewPair(currency.NewCode("BTCUSD"), currency.NewCode("261225")), deliverySymbol: "BTCUSD_261225",
			incomeType: IncomeTypeRealisedPNL,
			reply:      `[{"symbol":"BTCUSD_PERP","incomeType":"REALIZED_PNL","income":"-0.00000375","asset":"BTC","info":"REALIZED_PNL","time":1744110000000,"tranId":"9689322392","tradeId":"2059192"}]`,
			exp:        []IncomeItemResponse{{Symbol: "BTCUSD_PERP", IncomeType: IncomeTypeRealisedPNL, Income: -0.00000375, Asset: currency.BTC, Info: "REALIZED_PNL", Time: types.Time(time.Unix(1744110000, 0)), TransactionID: "9689322392", TradeID: "2059192"}},
		},
		{
			name: "USDⓈ-M", path: "/papi/v1/um/income", a: asset.USDTMarginedFutures, limit: portfolioMarginGetUSDTMarginedIncomeHistoryRate,
			pair: currency.NewBTCUSDT(), symbol: "BTCUSDT",
			delivery: currency.NewPair(currency.NewCode("BTCUSDT"), currency.NewCode("261225")), deliverySymbol: "BTCUSDT_261225",
			incomeType: IncomeTypeCommission,
			reply:      `[{"symbol":"BTCUSDT","incomeType":"COMMISSION","income":"-0.01000000","asset":"USDT","info":"COMMISSION","time":1744110000000,"tranId":"9689322393","tradeId":"2059193"}]`,
			exp:        []IncomeItemResponse{{Symbol: "BTCUSDT", IncomeType: IncomeTypeCommission, Income: -0.01, Asset: currency.USDT, Info: "COMMISSION", Time: types.Time(time.Unix(1744110000, 0)), TransactionID: "9689322393", TradeID: "2059193"}},
		},
	} {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				name string
				a    asset.Item
				arg  *PortfolioMarginIncomeHistoryRequest
				err  error
			}{
				{"nil request", route.a, nil, common.ErrNilPointer},
				{"start after end", route.a, &PortfolioMarginIncomeHistoryRequest{Symbol: route.pair, StartTime: endTime, EndTime: startTime}, common.ErrStartAfterEnd},
				{"asset without a pair format", asset.Futures, &PortfolioMarginIncomeHistoryRequest{Symbol: route.pair}, currency.ErrAssetNotFound},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					result, err := e.portfolioMarginIncomeHistory(t.Context(), route.path, tc.a, tc.arg, route.limit)
					require.ErrorIs(t, err, tc.err, "portfolioMarginIncomeHistory must return the expected error")
					assert.Nil(t, result, "portfolioMarginIncomeHistory should return no income records")
				})
			}
			for _, tc := range []struct {
				name   string
				arg    *PortfolioMarginIncomeHistoryRequest
				params url.Values
			}{
				{"no filter", &PortfolioMarginIncomeHistoryRequest{}, url.Values{}},
				{
					"every parameter",
					&PortfolioMarginIncomeHistoryRequest{Symbol: route.pair, IncomeType: route.incomeType, StartTime: startTime, EndTime: endTime, Limit: 10},
					url.Values{"symbol": {route.symbol}, "incomeType": {string(route.incomeType)}, "startTime": {"1744103854944"}, "endTime": {"1744190254944"}, "limit": {"10"}},
				},
				{"delivery contract", &PortfolioMarginIncomeHistoryRequest{Symbol: route.delivery}, url.Values{"symbol": {route.deliverySymbol}}},
				{"start time alone", &PortfolioMarginIncomeHistoryRequest{StartTime: startTime}, url.Values{"startTime": {"1744103854944"}}},
				{"end time alone", &PortfolioMarginIncomeHistoryRequest{EndTime: endTime}, url.Values{"endTime": {"1744190254944"}}},
				{"income type alone", &PortfolioMarginIncomeHistoryRequest{IncomeType: route.incomeType}, url.Values{"incomeType": {string(route.incomeType)}}},
				{"limit alone", &PortfolioMarginIncomeHistoryRequest{Limit: 100}, url.Values{"limit": {"100"}}},
				{"limit of one", &PortfolioMarginIncomeHistoryRequest{Limit: 1}, url.Values{"limit": {"1"}}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					requested := tc.params.Get("symbol")
					reply, exp := route.reply, route.exp
					if requested != "" {
						reply = strings.Replace(reply, `"symbol":"`+route.symbol+`"`, `"symbol":"`+requested+`"`, 1)
						exp = []IncomeItemResponse{route.exp[0]}
						exp[0].Symbol = requested
					}
					ex, sent := newSupplementaryRequestExchange(t, supplementaryRequest{exchange.RestFuturesSupplementary, http.MethodGet, route.path, tc.params, route.limit, reply})
					result, err := ex.portfolioMarginIncomeHistory(t.Context(), route.path, route.a, tc.arg, route.limit)
					require.NoError(t, err, "portfolioMarginIncomeHistory must not error")
					assert.Equal(t, exp, result, "portfolioMarginIncomeHistory should decode the income records")
					assert.Equal(t, 1, sent(), "portfolioMarginIncomeHistory should send one request")
					if requested != "" {
						for i := range result {
							assert.Equalf(t, requested, result[i].Symbol, "portfolioMarginIncomeHistory should return income record %d of the symbol asked for", i)
						}
					}
				})
			}
			t.Run("mocked or live", func(t *testing.T) {
				t.Parallel()
				sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
				ensureTradablePairs(t)
				start, end := getTime()
				result, err := e.portfolioMarginIncomeHistory(t.Context(), route.path, route.a, &PortfolioMarginIncomeHistoryRequest{Symbol: assetToTradablePairMap[route.a], IncomeType: route.incomeType, StartTime: start, EndTime: end, Limit: 10}, route.limit)
				require.NoError(t, err, "portfolioMarginIncomeHistory must not error")
				if mockTests && !e.HTTPRecording {
					assert.Equal(t, route.exp, result, "portfolioMarginIncomeHistory should decode every field")
					return
				}
				assert.NotNil(t, result, "portfolioMarginIncomeHistory should return income records")
			})
		})
	}
}

func TestGetPortfolioMarginCoinMarginedUserCommissionRate(t *testing.T) {
	t.Parallel()
	_, err := e.GetPortfolioMarginCoinMarginedUserCommissionRate(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetPortfolioMarginCoinMarginedUserCommissionRate must reject an empty symbol")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ensureTradablePairs(t)
	result, err := e.GetPortfolioMarginCoinMarginedUserCommissionRate(t.Context(), coinmTradablePair)
	require.NoError(t, err, "GetPortfolioMarginCoinMarginedUserCommissionRate must not error")
	if mockTests && !e.HTTPRecording {
		exp := &PortfolioMarginCommissionRateResponse{
			Symbol:              "BTCUSD_PERP",
			MakerCommissionRate: 0.00015,
			TakerCommissionRate: 0.0004,
		}
		assert.Equal(t, exp, result, "GetPortfolioMarginCoinMarginedUserCommissionRate should decode every field")
		return
	}
	assert.NotEmpty(t, result.Symbol, "GetPortfolioMarginCoinMarginedUserCommissionRate should return the symbol")
}

func TestGetPortfolioMarginUSDTMarginedUserCommissionRate(t *testing.T) {
	t.Parallel()
	_, err := e.GetPortfolioMarginUSDTMarginedUserCommissionRate(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetPortfolioMarginUSDTMarginedUserCommissionRate must reject an empty symbol")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ensureTradablePairs(t)
	result, err := e.GetPortfolioMarginUSDTMarginedUserCommissionRate(t.Context(), usdtmTradablePair)
	require.NoError(t, err, "GetPortfolioMarginUSDTMarginedUserCommissionRate must not error")
	if mockTests && !e.HTTPRecording {
		exp := &PortfolioMarginCommissionRateResponse{
			Symbol:              "BTCUSDT",
			MakerCommissionRate: 0.0002,
			TakerCommissionRate: 0.0004,
		}
		assert.Equal(t, exp, result, "GetPortfolioMarginUSDTMarginedUserCommissionRate should decode every field")
		return
	}
	assert.NotEmpty(t, result.Symbol, "GetPortfolioMarginUSDTMarginedUserCommissionRate should return the symbol")
}

func TestPortfolioMarginUserCommissionRate(t *testing.T) {
	t.Parallel()
	for _, route := range []struct {
		name                   string
		path                   string
		a                      asset.Item
		limit                  request.EndpointLimit
		pair, delivery         currency.Pair
		symbol, deliverySymbol string
		reply                  string
		exp                    *PortfolioMarginCommissionRateResponse
	}{
		{
			name: "COIN-M", path: "/papi/v1/cm/commissionRate", a: asset.CoinMarginedFutures, limit: portfolioMarginGetCoinMarginedUserCommissionRate,
			pair: currency.NewPairWithDelimiter("BTCUSD", "PERP", currency.UnderscoreDelimiter), symbol: "BTCUSD_PERP",
			delivery: currency.NewPair(currency.NewCode("BTCUSD"), currency.NewCode("261225")), deliverySymbol: "BTCUSD_261225",
			reply: `{"symbol":"BTCUSD_PERP","makerCommissionRate":"0.00015","takerCommissionRate":"0.00040"}`,
			exp:   &PortfolioMarginCommissionRateResponse{Symbol: "BTCUSD_PERP", MakerCommissionRate: 0.00015, TakerCommissionRate: 0.0004},
		},
		{
			name: "USDⓈ-M", path: "/papi/v1/um/commissionRate", a: asset.USDTMarginedFutures, limit: portfolioMarginGetUSDTMarginedUserCommissionRate,
			pair: currency.NewBTCUSDT(), symbol: "BTCUSDT",
			delivery: currency.NewPair(currency.NewCode("BTCUSDT"), currency.NewCode("261225")), deliverySymbol: "BTCUSDT_261225",
			reply: `{"symbol":"BTCUSDT","makerCommissionRate":"0.0002","takerCommissionRate":"0.0004"}`,
			exp:   &PortfolioMarginCommissionRateResponse{Symbol: "BTCUSDT", MakerCommissionRate: 0.0002, TakerCommissionRate: 0.0004},
		},
	} {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				name   string
				symbol currency.Pair
				a      asset.Item
				err    error
			}{
				{"empty symbol", currency.EMPTYPAIR, route.a, currency.ErrCurrencyPairEmpty},
				{"asset without a pair format", route.pair, asset.Futures, currency.ErrAssetNotFound},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					result, err := e.portfolioMarginUserCommissionRate(t.Context(), route.path, tc.symbol, tc.a, route.limit)
					require.ErrorIs(t, err, tc.err, "portfolioMarginUserCommissionRate must return the expected error")
					assert.Nil(t, result, "portfolioMarginUserCommissionRate should return no commission rates")
				})
			}
			for _, tc := range []struct {
				name   string
				symbol currency.Pair
				params url.Values
			}{
				{"perpetual", route.pair, url.Values{"symbol": {route.symbol}}},
				{"delivery contract", route.delivery, url.Values{"symbol": {route.deliverySymbol}}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					ex, sent := newSupplementaryRequestExchange(t, supplementaryRequest{exchange.RestFuturesSupplementary, http.MethodGet, route.path, tc.params, route.limit, route.reply})
					result, err := ex.portfolioMarginUserCommissionRate(t.Context(), route.path, tc.symbol, route.a, route.limit)
					require.NoError(t, err, "portfolioMarginUserCommissionRate must not error")
					assert.Equal(t, route.exp, result, "portfolioMarginUserCommissionRate should decode the commission rates")
					assert.Equal(t, 1, sent(), "portfolioMarginUserCommissionRate should send one request")
				})
			}
			t.Run("mocked or live", func(t *testing.T) {
				t.Parallel()
				sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
				ensureTradablePairs(t)
				result, err := e.portfolioMarginUserCommissionRate(t.Context(), route.path, assetToTradablePairMap[route.a], route.a, route.limit)
				require.NoError(t, err, "portfolioMarginUserCommissionRate must not error")
				if mockTests && !e.HTTPRecording {
					assert.Equal(t, route.exp, result, "portfolioMarginUserCommissionRate should decode every field")
					return
				}
				assert.NotEmpty(t, result.Symbol, "portfolioMarginUserCommissionRate should return the symbol")
			})
		})
	}
}

func TestGetPortfolioMarginMarginMaxBorrow(t *testing.T) {
	t.Parallel()
	_, err := e.GetPortfolioMarginMarginMaxBorrow(t.Context(), currency.EMPTYCODE)
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetPortfolioMarginMarginMaxBorrow must reject an empty asset")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetPortfolioMarginMarginMaxBorrow(t.Context(), currency.ETH)
	require.NoError(t, err, "GetPortfolioMarginMarginMaxBorrow must not error")
	if mockTests && !e.HTTPRecording {
		exp := &PortfolioMarginMarginMaxBorrowResponse{
			Amount:      1.69248805,
			BorrowLimit: 60,
		}
		assert.Equal(t, exp, result, "GetPortfolioMarginMarginMaxBorrow should decode every field")
		return
	}
	assert.NotNil(t, result, "GetPortfolioMarginMarginMaxBorrow should return borrow limits")
}

func TestGetPortfolioMarginUSDTMarginedTradingQuantitativeRulesIndicator(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetPortfolioMarginUSDTMarginedTradingQuantitativeRulesIndicator(t.Context(), currency.EMPTYPAIR)
	require.NoError(t, err, "GetPortfolioMarginUSDTMarginedTradingQuantitativeRulesIndicator must not error")
	if mockTests && !e.HTTPRecording {
		exp := &PortfolioMarginTradingQuantitativeRulesIndicatorsResponse{
			Indicators: map[string][]PortfolioMarginTradingIndicator{
				"ACCOUNT": {
					{
						IsLocked:           true,
						PlannedRecoverTime: types.Time(time.Unix(1644919865, 0)),
						Indicator:          "TMV",
						Value:              10,
						TriggerValue:       1,
					},
				},
				"BTCUSDT": {
					{
						IsLocked:           true,
						PlannedRecoverTime: types.Time(time.Unix(1545741270, 0)),
						Indicator:          "UFR",
						Value:              0.05,
						TriggerValue:       0.995,
					},
				},
			},
			UpdateTime: types.Time(time.UnixMilli(1644913304748)),
		}
		assert.Equal(t, exp, result, "GetPortfolioMarginUSDTMarginedTradingQuantitativeRulesIndicator should decode every field")
		return
	}
	assert.NotNil(t, result, "GetPortfolioMarginUSDTMarginedTradingQuantitativeRulesIndicator should return indicators")
}

func TestGetPortfolioMarginCoinMarginedPositionInformation(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	for _, tc := range []struct {
		name        string
		marginAsset currency.Code
		pair        currency.Code
		exp         []PortfolioMarginCoinMarginedPositionInformationResponse
	}{
		{name: "marginAsset", marginAsset: currency.ETH, exp: []PortfolioMarginCoinMarginedPositionInformationResponse{
			{
				Symbol:           "ETHUSD_PERP",
				PositionAmount:   10,
				EntryPrice:       1580.5,
				MarkPrice:        1590.25,
				UnrealisedProfit: 0.00038801,
				LiquidationPrice: 1201.75,
				Leverage:         20,
				PositionSide:     "LONG",
				UpdateTime:       types.Time(time.UnixMilli(1627026881327)),
				MaxQuantity:      1000,
				NotionalValue:    0.06288319,
			},
		}},
		{name: "pair", pair: currency.NewCode("BTCUSD"), exp: []PortfolioMarginCoinMarginedPositionInformationResponse{
			{
				Symbol:           "BTCUSD_201225",
				PositionAmount:   1,
				EntryPrice:       11707.70000003,
				MarkPrice:        11788.66626667,
				UnrealisedProfit: 0.00005866,
				LiquidationPrice: 11667.63509587,
				Leverage:         125,
				PositionSide:     "BOTH",
				UpdateTime:       types.Time(time.UnixMilli(1627026881327)),
				MaxQuantity:      50,
				NotionalValue:    0.00084827,
			},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.GetPortfolioMarginCoinMarginedPositionInformation(t.Context(), tc.marginAsset, tc.pair)
			require.NoError(t, err, "GetPortfolioMarginCoinMarginedPositionInformation must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "GetPortfolioMarginCoinMarginedPositionInformation should decode every field")
				return
			}
			assert.NotNil(t, result, "GetPortfolioMarginCoinMarginedPositionInformation should return positions")
		})
	}
}

func TestGetPortfolioMarginMarginLoanRecord(t *testing.T) {
	t.Parallel()
	_, err := e.GetPortfolioMarginMarginLoanRecord(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetPortfolioMarginMarginLoanRecord must reject a nil request")
	_, err = e.GetPortfolioMarginMarginLoanRecord(t.Context(), &PortfolioMarginMarginLoanRepayRecordRequest{TransactionID: 1})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetPortfolioMarginMarginLoanRecord must reject an empty asset")
	_, err = e.GetPortfolioMarginMarginLoanRecord(t.Context(), &PortfolioMarginMarginLoanRepayRecordRequest{Asset: currency.ETH})
	require.ErrorIs(t, err, errStartTimeRequired, "GetPortfolioMarginMarginLoanRecord must reject a request without a transaction ID or start time")
	startTime, endTime := getTime()
	_, err = e.GetPortfolioMarginMarginLoanRecord(t.Context(), &PortfolioMarginMarginLoanRepayRecordRequest{Asset: currency.ETH, StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetPortfolioMarginMarginLoanRecord must reject a start time after the end time")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetPortfolioMarginMarginLoanRecord(t.Context(), &PortfolioMarginMarginLoanRepayRecordRequest{Asset: currency.ETH, TransactionID: 12807067523, StartTime: startTime, EndTime: endTime, Current: 10, Size: 1, Archived: true})
	require.NoError(t, err, "GetPortfolioMarginMarginLoanRecord must not error")
	if mockTests && !e.HTTPRecording {
		exp := &PortfolioMarginMarginLoanRecordResponse{
			Rows: []PortfolioMarginMarginLoanRecord{
				{
					TransactionID: 12807067523,
					Asset:         currency.ETH,
					Principal:     0.84624403,
					Timestamp:     types.Time(time.Unix(1744110000, 0)),
					Status:        "CONFIRMED",
				},
			},
			Total: 1,
		}
		assert.Equal(t, exp, result, "GetPortfolioMarginMarginLoanRecord should decode every field")
		return
	}
	assert.NotNil(t, result, "GetPortfolioMarginMarginLoanRecord should return loan records")
}

func TestGetPortfolioMarginMarginMaxWithdrawal(t *testing.T) {
	t.Parallel()
	_, err := e.GetPortfolioMarginMarginMaxWithdrawal(t.Context(), currency.EMPTYCODE)
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetPortfolioMarginMarginMaxWithdrawal must reject an empty asset")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetPortfolioMarginMarginMaxWithdrawal(t.Context(), currency.BTC)
	require.NoError(t, err, "GetPortfolioMarginMarginMaxWithdrawal must not error")
	if mockTests && !e.HTTPRecording {
		exp := &PortfolioMarginMarginMaxWithdrawResponse{
			Amount: 60,
		}
		assert.Equal(t, exp, result, "GetPortfolioMarginMarginMaxWithdrawal should decode every field")
		return
	}
	assert.NotNil(t, result, "GetPortfolioMarginMarginMaxWithdrawal should return an amount")
}

func TestGetPortfolioMarginMarginRepayRecord(t *testing.T) {
	t.Parallel()
	_, err := e.GetPortfolioMarginMarginRepayRecord(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetPortfolioMarginMarginRepayRecord must reject a nil request")
	_, err = e.GetPortfolioMarginMarginRepayRecord(t.Context(), &PortfolioMarginMarginLoanRepayRecordRequest{TransactionID: 1})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetPortfolioMarginMarginRepayRecord must reject an empty asset")
	_, err = e.GetPortfolioMarginMarginRepayRecord(t.Context(), &PortfolioMarginMarginLoanRepayRecordRequest{Asset: currency.ETH})
	require.ErrorIs(t, err, errStartTimeRequired, "GetPortfolioMarginMarginRepayRecord must reject a request without a transaction ID or start time")
	startTime, endTime := getTime()
	_, err = e.GetPortfolioMarginMarginRepayRecord(t.Context(), &PortfolioMarginMarginLoanRepayRecordRequest{Asset: currency.ETH, StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetPortfolioMarginMarginRepayRecord must reject a start time after the end time")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetPortfolioMarginMarginRepayRecord(t.Context(), &PortfolioMarginMarginLoanRepayRecordRequest{Asset: currency.ETH, TransactionID: 2970933056, StartTime: startTime, EndTime: endTime, Current: 10, Size: 1, Archived: true})
	require.NoError(t, err, "GetPortfolioMarginMarginRepayRecord must not error")
	if mockTests && !e.HTTPRecording {
		exp := &PortfolioMarginMarginRepayRecordResponse{
			Rows: []PortfolioMarginMarginRepayRecord{
				{
					Amount:        14,
					Asset:         currency.ETH,
					Interest:      0.01866667,
					Principal:     13.98133333,
					Status:        "CONFIRMED",
					Timestamp:     types.Time(time.Unix(1744110000, 0)),
					TransactionID: 2970933056,
				},
			},
			Total: 1,
		}
		assert.Equal(t, exp, result, "GetPortfolioMarginMarginRepayRecord should decode every field")
		return
	}
	assert.NotNil(t, result, "GetPortfolioMarginMarginRepayRecord should return repay records")
}

func TestPortfolioMarginLoanRepayRecordParams(t *testing.T) {
	t.Parallel()
	startTime, endTime := time.UnixMilli(1744103854944), time.UnixMilli(1744190254944)
	for _, tc := range []struct {
		name string
		arg  *PortfolioMarginMarginLoanRepayRecordRequest
		exp  url.Values
		err  error
	}{
		{name: "nil request", err: common.ErrNilPointer},
		{name: "empty asset", arg: &PortfolioMarginMarginLoanRepayRecordRequest{TransactionID: 12807067523}, err: currency.ErrCurrencyCodeEmpty},
		{name: "neither transaction ID nor start time", arg: &PortfolioMarginMarginLoanRepayRecordRequest{Asset: currency.ETH, EndTime: endTime}, err: errStartTimeRequired},
		{name: "start after end", arg: &PortfolioMarginMarginLoanRepayRecordRequest{Asset: currency.ETH, StartTime: endTime, EndTime: startTime}, err: common.ErrStartAfterEnd},
		{name: "transaction ID alone", arg: &PortfolioMarginMarginLoanRepayRecordRequest{Asset: currency.ETH, TransactionID: 12807067523}, exp: url.Values{"asset": {"ETH"}, "txId": {"12807067523"}}},
		{name: "start time alone", arg: &PortfolioMarginMarginLoanRepayRecordRequest{Asset: currency.ETH, StartTime: startTime}, exp: url.Values{"asset": {"ETH"}, "startTime": {"1744103854944"}}},
		{name: "transaction ID up to an end time", arg: &PortfolioMarginMarginLoanRepayRecordRequest{Asset: currency.ETH, TransactionID: 2970933056, EndTime: endTime}, exp: url.Values{"asset": {"ETH"}, "txId": {"2970933056"}, "endTime": {"1744190254944"}}},
		{name: "lower-case asset", arg: &PortfolioMarginMarginLoanRepayRecordRequest{Asset: currency.NewCode("eth"), TransactionID: 12807067523}, exp: url.Values{"asset": {"ETH"}, "txId": {"12807067523"}}},
		{name: "current page of a transaction", arg: &PortfolioMarginMarginLoanRepayRecordRequest{Asset: currency.ETH, TransactionID: 12807067523, Current: 2}, exp: url.Values{"asset": {"ETH"}, "txId": {"12807067523"}, "current": {"2"}}},
		{name: "first page of a transaction", arg: &PortfolioMarginMarginLoanRepayRecordRequest{Asset: currency.ETH, TransactionID: 12807067523, Current: 1}, exp: url.Values{"asset": {"ETH"}, "txId": {"12807067523"}, "current": {"1"}}},
		{name: "smallest transaction ID", arg: &PortfolioMarginMarginLoanRepayRecordRequest{Asset: currency.ETH, TransactionID: 1}, exp: url.Values{"asset": {"ETH"}, "txId": {"1"}}},
		{name: "page size from a start time", arg: &PortfolioMarginMarginLoanRepayRecordRequest{Asset: currency.ETH, StartTime: startTime, Size: 100}, exp: url.Values{"asset": {"ETH"}, "startTime": {"1744103854944"}, "size": {"100"}}},
		{name: "archived records from a start time", arg: &PortfolioMarginMarginLoanRepayRecordRequest{Asset: currency.ETH, StartTime: startTime, Archived: true}, exp: url.Values{"asset": {"ETH"}, "startTime": {"1744103854944"}, "archived": {"true"}}},
		{name: "archived records of a transaction", arg: &PortfolioMarginMarginLoanRepayRecordRequest{Asset: currency.ETH, TransactionID: 12807067523, Archived: true}, exp: url.Values{"asset": {"ETH"}, "txId": {"12807067523"}, "archived": {"true"}}},
		{name: "first page from a start time", arg: &PortfolioMarginMarginLoanRepayRecordRequest{Asset: currency.ETH, StartTime: startTime, Current: 1}, exp: url.Values{"asset": {"ETH"}, "startTime": {"1744103854944"}, "current": {"1"}}},
		{
			name: "every parameter",
			arg:  &PortfolioMarginMarginLoanRepayRecordRequest{Asset: currency.ETH, TransactionID: 12807067523, StartTime: startTime, EndTime: endTime, Current: 10, Size: 1, Archived: true},
			exp:  url.Values{"asset": {"ETH"}, "txId": {"12807067523"}, "startTime": {"1744103854944"}, "endTime": {"1744190254944"}, "current": {"10"}, "size": {"1"}, "archived": {"true"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params, err := portfolioMarginLoanRepayRecordParams(tc.arg)
			require.ErrorIs(t, err, tc.err, "portfolioMarginLoanRepayRecordParams must return the expected error")
			assert.Equal(t, tc.exp, params, "portfolioMarginLoanRepayRecordParams should return the expected parameters")
		})
	}
}

func TestGetPortfolioMarginNegativeBalanceInterestHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetPortfolioMarginNegativeBalanceInterestHistory(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetPortfolioMarginNegativeBalanceInterestHistory must reject a nil request")
	startTime, endTime := getTime()
	_, err = e.GetPortfolioMarginNegativeBalanceInterestHistory(t.Context(), &PortfolioMarginNegativeBalanceInterestHistoryRequest{StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetPortfolioMarginNegativeBalanceInterestHistory must reject a start time after the end time")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetPortfolioMarginNegativeBalanceInterestHistory(t.Context(), &PortfolioMarginNegativeBalanceInterestHistoryRequest{Asset: currency.ETH, StartTime: startTime, EndTime: endTime, Size: 10})
	require.NoError(t, err, "GetPortfolioMarginNegativeBalanceInterestHistory must not error")
	if mockTests && !e.HTTPRecording {
		exp := []PortfolioMarginNegativeBalanceInterestResponse{
			{
				Asset:               currency.ETH,
				Interest:            24.444,
				InterestAccuredTime: types.Time(time.Unix(1744110000, 0)),
				InterestRate:        0.0001164,
				Principal:           210000,
			},
		}
		assert.Equal(t, exp, result, "GetPortfolioMarginNegativeBalanceInterestHistory should decode every field")
		return
	}
	assert.NotNil(t, result, "GetPortfolioMarginNegativeBalanceInterestHistory should return interest records")
}

func TestPortfolioMarginNegativeBalanceInterestHistoryParams(t *testing.T) {
	t.Parallel()
	startTime, endTime := time.UnixMilli(1744103854944), time.UnixMilli(1744190254944)
	for _, tc := range []struct {
		name string
		arg  *PortfolioMarginNegativeBalanceInterestHistoryRequest
		exp  url.Values
		err  error
	}{
		{name: "nil request", err: common.ErrNilPointer},
		{name: "start after end", arg: &PortfolioMarginNegativeBalanceInterestHistoryRequest{Asset: currency.ETH, StartTime: endTime, EndTime: startTime}, err: common.ErrStartAfterEnd},
		{name: "no filter", arg: &PortfolioMarginNegativeBalanceInterestHistoryRequest{}, exp: url.Values{}},
		{name: "lower-case asset", arg: &PortfolioMarginNegativeBalanceInterestHistoryRequest{Asset: currency.NewCode("usdt")}, exp: url.Values{"asset": {"USDT"}}},
		{name: "size alone", arg: &PortfolioMarginNegativeBalanceInterestHistoryRequest{Size: 10}, exp: url.Values{"size": {"10"}}},
		{name: "size of one", arg: &PortfolioMarginNegativeBalanceInterestHistoryRequest{Size: 1}, exp: url.Values{"size": {"1"}}},
		{name: "size of 20", arg: &PortfolioMarginNegativeBalanceInterestHistoryRequest{Size: 20}, exp: url.Values{"size": {"20"}}},
		{name: "start time alone", arg: &PortfolioMarginNegativeBalanceInterestHistoryRequest{StartTime: startTime}, exp: url.Values{"startTime": {"1744103854944"}}},
		{name: "end time alone", arg: &PortfolioMarginNegativeBalanceInterestHistoryRequest{EndTime: endTime}, exp: url.Values{"endTime": {"1744190254944"}}},
		{
			name: "every parameter",
			arg:  &PortfolioMarginNegativeBalanceInterestHistoryRequest{Asset: currency.ETH, StartTime: startTime, EndTime: endTime, Size: 10},
			exp:  url.Values{"asset": {"ETH"}, "startTime": {"1744103854944"}, "endTime": {"1744190254944"}, "size": {"10"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params, err := portfolioMarginNegativeBalanceInterestHistoryParams(tc.arg)
			require.ErrorIs(t, err, tc.err, "portfolioMarginNegativeBalanceInterestHistoryParams must return the expected error")
			assert.Equal(t, tc.exp, params, "portfolioMarginNegativeBalanceInterestHistoryParams should return the expected parameters")
		})
	}
}

func TestGetPortfolioMarginUSDTMarginedPositionInformation(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ensureTradablePairs(t)
	result, err := e.GetPortfolioMarginUSDTMarginedPositionInformation(t.Context(), usdtmTradablePair)
	require.NoError(t, err, "GetPortfolioMarginUSDTMarginedPositionInformation must not error")
	if mockTests && !e.HTTPRecording {
		exp := []PortfolioMarginUSDTMarginedPositionInformationResponse{
			{
				EntryPrice:       62000.5,
				Leverage:         10,
				MarkPrice:        62500.1,
				MaxNotionalValue: 20000000,
				PositionAmount:   0.01,
				Notional:         625.001,
				Symbol:           "BTCUSDT",
				UnrealisedProfit: 4.996,
				LiquidationPrice: 6170.20509059,
				PositionSide:     "BOTH",
				UpdateTime:       types.Time(time.UnixMilli(1625474304765)),
			},
		}
		assert.Equal(t, exp, result, "GetPortfolioMarginUSDTMarginedPositionInformation should decode every field")
		return
	}
	assert.NotNil(t, result, "GetPortfolioMarginUSDTMarginedPositionInformation should return positions")
}

func TestGetPortfolioMarginUserNegativeBalanceAutoExchangeRecord(t *testing.T) {
	t.Parallel()
	startTime, endTime := getTime()
	_, err := e.GetPortfolioMarginUserNegativeBalanceAutoExchangeRecord(t.Context(), time.Time{}, endTime)
	require.ErrorIs(t, err, common.ErrDateUnset, "GetPortfolioMarginUserNegativeBalanceAutoExchangeRecord must reject an unset start time")
	_, err = e.GetPortfolioMarginUserNegativeBalanceAutoExchangeRecord(t.Context(), startTime, time.Time{})
	require.ErrorIs(t, err, common.ErrDateUnset, "GetPortfolioMarginUserNegativeBalanceAutoExchangeRecord must reject an unset end time")
	_, err = e.GetPortfolioMarginUserNegativeBalanceAutoExchangeRecord(t.Context(), endTime, startTime)
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetPortfolioMarginUserNegativeBalanceAutoExchangeRecord must reject a start time after the end time")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetPortfolioMarginUserNegativeBalanceAutoExchangeRecord(t.Context(), startTime, endTime)
	require.NoError(t, err, "GetPortfolioMarginUserNegativeBalanceAutoExchangeRecord must not error")
	if mockTests && !e.HTTPRecording {
		exp := &PortfolioMarginNegativeBalanceExchangeRecordResponse{
			Total: 1,
			Rows: []PortfolioMarginNegativeBalanceExchangeRecord{
				{
					StartTime: types.Time(time.Unix(1744110000, 0)),
					EndTime:   types.Time(time.UnixMilli(1744110201338)),
					Details: []PortfolioMarginNegativeBalanceExchangeDetail{
						{
							Asset:                currency.ETH,
							NegativeBalance:      1.10264488,
							NegativeMaxThreshold: 5,
						},
					},
				},
			},
		}
		assert.Equal(t, exp, result, "GetPortfolioMarginUserNegativeBalanceAutoExchangeRecord should decode every field")
		return
	}
	assert.NotNil(t, result, "GetPortfolioMarginUserNegativeBalanceAutoExchangeRecord should return records")
}

func TestGetPortfolioMarginUserRateLimits(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetPortfolioMarginUserRateLimits(t.Context())
	require.NoError(t, err, "GetPortfolioMarginUserRateLimits must not error")
	if mockTests && !e.HTTPRecording {
		exp := []PortfolioMarginRateLimitResponse{
			{
				RateLimitType:  "ORDERS",
				Interval:       "MINUTE",
				IntervalNumber: 1,
				Limit:          1200,
			},
		}
		assert.Equal(t, exp, result, "GetPortfolioMarginUserRateLimits should decode every field")
		return
	}
	assert.NotEmpty(t, result, "GetPortfolioMarginUserRateLimits should return rate limits")
}

func TestPortfolioMarginRepayFuturesNegativeBalance(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.PortfolioMarginRepayFuturesNegativeBalance(t.Context())
	require.NoError(t, err, "PortfolioMarginRepayFuturesNegativeBalance must not error")
	if mockTests && !e.HTTPRecording {
		exp := &PortfolioMarginMessageResponse{
			Message: "success",
		}
		assert.Equal(t, exp, result, "PortfolioMarginRepayFuturesNegativeBalance should decode every field")
		return
	}
	assert.Equal(t, "success", result.Message, "PortfolioMarginRepayFuturesNegativeBalance should report success")
}

func TestGetPortfolioMarginUSDTMarginedNotionalAndLeverageBrackets(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ensureTradablePairs(t)
	result, err := e.GetPortfolioMarginUSDTMarginedNotionalAndLeverageBrackets(t.Context(), usdtmTradablePair)
	require.NoError(t, err, "GetPortfolioMarginUSDTMarginedNotionalAndLeverageBrackets must not error")
	if mockTests && !e.HTTPRecording {
		exp := []PortfolioMarginUSDTMarginedNotionalAndLeverageResponse{
			{
				Symbol:              "BTCUSDT",
				NotionalCoefficient: 1.5,
				Brackets: []PortfolioMarginUSDTMarginedNotionalBracket{
					{
						Bracket:                1,
						InitialLeverage:        75,
						NotionalCap:            10000,
						MaintenanceMarginRatio: 0.0065,
					},
					{
						Bracket:                2,
						InitialLeverage:        50,
						NotionalCap:            50000,
						NotionalFloor:          10000,
						MaintenanceMarginRatio: 0.01,
						Cumulative:             35,
					},
				},
			},
		}
		assert.Equal(t, exp, result, "GetPortfolioMarginUSDTMarginedNotionalAndLeverageBrackets should decode every field")
		return
	}
	assert.NotEmpty(t, result, "GetPortfolioMarginUSDTMarginedNotionalAndLeverageBrackets should return brackets")
}

func TestCancelAllPortfolioMarginCoinMarginedOrders(t *testing.T) {
	t.Parallel()
	_, err := e.CancelAllPortfolioMarginCoinMarginedOrders(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "CancelAllPortfolioMarginCoinMarginedOrders must reject an empty symbol")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	ensureTradablePairs(t)
	result, err := e.CancelAllPortfolioMarginCoinMarginedOrders(t.Context(), coinmTradablePair)
	require.NoError(t, err, "CancelAllPortfolioMarginCoinMarginedOrders must not error")
	if mockTests && !e.HTTPRecording {
		exp := &SuccessResponse{
			Code:    200,
			Message: "The operation of cancel all open order is done.",
		}
		assert.Equal(t, exp, result, "CancelAllPortfolioMarginCoinMarginedOrders should decode every field")
		return
	}
	assert.NotEmpty(t, result.Message, "CancelAllPortfolioMarginCoinMarginedOrders should return a message")
}

func TestCancelAllPortfolioMarginUSDTMarginedOrders(t *testing.T) {
	t.Parallel()
	_, err := e.CancelAllPortfolioMarginUSDTMarginedOrders(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "CancelAllPortfolioMarginUSDTMarginedOrders must reject an empty symbol")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	ensureTradablePairs(t)
	result, err := e.CancelAllPortfolioMarginUSDTMarginedOrders(t.Context(), usdtmTradablePair)
	require.NoError(t, err, "CancelAllPortfolioMarginUSDTMarginedOrders must not error")
	if mockTests && !e.HTTPRecording {
		exp := &SuccessResponse{
			Code:    200,
			Message: "The operation of cancel all open order is done.",
		}
		assert.Equal(t, exp, result, "CancelAllPortfolioMarginUSDTMarginedOrders should decode every field")
		return
	}
	assert.NotEmpty(t, result.Message, "CancelAllPortfolioMarginUSDTMarginedOrders should return a message")
}

func TestPortfolioMarginCancelAllOpenOrders(t *testing.T) {
	t.Parallel()
	cmPair := currency.NewPairWithDelimiter("BTCUSD", "PERP", currency.UnderscoreDelimiter)
	for _, route := range []struct {
		name                   string
		path                   string
		a                      asset.Item
		pair, delivery         currency.Pair
		symbol, deliverySymbol string
	}{
		{"COIN-M orders", "/papi/v1/cm/allOpenOrders", asset.CoinMarginedFutures, cmPair, currency.NewPair(currency.NewCode("BTCUSD"), currency.NewCode("261225")), "BTCUSD_PERP", "BTCUSD_261225"},
		{"USDⓈ-M orders", "/papi/v1/um/allOpenOrders", asset.USDTMarginedFutures, currency.NewBTCUSDT(), currency.NewPair(currency.NewCode("BTCUSDT"), currency.NewCode("261225")), "BTCUSDT", "BTCUSDT_261225"},
		{"COIN-M algo orders", "/papi/v1/cm/algo/allOpenOrders", asset.CoinMarginedFutures, cmPair, currency.NewPair(currency.NewCode("BTCUSD"), currency.NewCode("261225")), "BTCUSD_PERP", "BTCUSD_261225"},
		{"USDⓈ-M algo orders", "/papi/v1/um/algo/allOpenOrders", asset.USDTMarginedFutures, currency.NewBTCUSDT(), currency.NewPair(currency.NewCode("BTCUSDT"), currency.NewCode("261225")), "BTCUSDT", "BTCUSDT_261225"},
	} {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				name   string
				symbol currency.Pair
				a      asset.Item
				err    error
			}{
				{"empty symbol", currency.EMPTYPAIR, route.a, currency.ErrCurrencyPairEmpty},
				{"asset without a pair format", route.pair, asset.Futures, currency.ErrAssetNotFound},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					result, err := e.portfolioMarginCancelAllOpenOrders(t.Context(), route.path, tc.symbol, tc.a)
					require.ErrorIs(t, err, tc.err, "portfolioMarginCancelAllOpenOrders must return the expected error")
					assert.Nil(t, result, "portfolioMarginCancelAllOpenOrders should return no cancellation")
				})
			}
			for _, tc := range []struct {
				name   string
				symbol currency.Pair
				params url.Values
			}{
				{"perpetual", route.pair, url.Values{"symbol": {route.symbol}}},
				{"delivery contract", route.delivery, url.Values{"symbol": {route.deliverySymbol}}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					ex, sent := newSupplementaryRequestExchange(t, supplementaryRequest{exchange.RestFuturesSupplementary, http.MethodDelete, route.path, tc.params, portfolioMarginDefaultRate, `{"code":200,"msg":"The operation of cancel all open order is done."}`})
					result, err := ex.portfolioMarginCancelAllOpenOrders(t.Context(), route.path, tc.symbol, route.a)
					require.NoError(t, err, "portfolioMarginCancelAllOpenOrders must not error")
					assert.Equal(t, &SuccessResponse{Code: 200, Message: "The operation of cancel all open order is done."}, result, "portfolioMarginCancelAllOpenOrders should decode the cancellation")
					assert.Equal(t, 1, sent(), "portfolioMarginCancelAllOpenOrders should send one request")
				})
			}
			t.Run("a symbol Binance does not list", func(t *testing.T) {
				t.Parallel()
				ex, _ := newSupplementaryRequestExchange(t, supplementaryRequest{exchange.RestFuturesSupplementary, http.MethodDelete, route.path, url.Values{"symbol": {route.symbol}}, portfolioMarginDefaultRate, `{"code":-1121,"msg":"Invalid symbol."}`})
				result, err := ex.portfolioMarginCancelAllOpenOrders(t.Context(), route.path, route.pair, route.a)
				var apiErr *APIError
				require.ErrorAs(t, err, &apiErr, "portfolioMarginCancelAllOpenOrders must return the refusal")
				assert.Equal(t, &APIError{Code: -1121, Message: "Invalid symbol."}, apiErr, "portfolioMarginCancelAllOpenOrders should return the refusal as sent")
				assert.ErrorIs(t, err, currency.ErrPairNotFound, "portfolioMarginCancelAllOpenOrders should report the symbol as not found")
				assert.ErrorIs(t, err, request.ErrBadStatus, "portfolioMarginCancelAllOpenOrders should return the refusal's HTTP status")
				assert.Nil(t, result, "portfolioMarginCancelAllOpenOrders should return no cancellation")
			})
			t.Run("mocked or live", func(t *testing.T) {
				t.Parallel()
				sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
				ensureTradablePairs(t)
				result, err := e.portfolioMarginCancelAllOpenOrders(t.Context(), route.path, assetToTradablePairMap[route.a], route.a)
				require.NoError(t, err, "portfolioMarginCancelAllOpenOrders must not error")
				if mockTests && !e.HTTPRecording {
					assert.Equal(t, &SuccessResponse{Code: 200, Message: "The operation of cancel all open order is done."}, result, "portfolioMarginCancelAllOpenOrders should decode every field")
					return
				}
				assert.NotEmpty(t, result.Message, "portfolioMarginCancelAllOpenOrders should return a message")
			})
		})
	}
}

func TestGetPortfolioMarginCoinMarginedOrder(t *testing.T) {
	t.Parallel()
	_, err := e.GetPortfolioMarginCoinMarginedOrder(t.Context(), currency.EMPTYPAIR, 1234, "")
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetPortfolioMarginCoinMarginedOrder must reject an empty symbol")
	_, err = e.GetPortfolioMarginCoinMarginedOrder(t.Context(), currency.NewPairWithDelimiter("BTCUSD", "PERP", currency.UnderscoreDelimiter), 0, "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "GetPortfolioMarginCoinMarginedOrder must reject a request without an order ID")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ensureTradablePairs(t)
	result, err := e.GetPortfolioMarginCoinMarginedOrder(t.Context(), coinmTradablePair, 1234, "")
	require.NoError(t, err, "GetPortfolioMarginCoinMarginedOrder must not error")
	if mockTests && !e.HTTPRecording {
		exp := &PortfolioMarginCoinMarginedOrderDetailResponse{
			AveragePrice:     9500.5,
			ClientOrderID:    "abc",
			CumulativeBase:   0.01052576,
			ExecutedQuantity: 1,
			OrderID:          1234,
			OriginalQuantity: 2,
			OriginalType:     "LIMIT",
			Price:            9500.5,
			ReduceOnly:       true,
			Side:             "BUY",
			Status:           "PARTIALLY_FILLED",
			Symbol:           "BTCUSD_PERP",
			Pair:             "BTCUSD",
			PositionSide:     "BOTH",
			Time:             types.Time(time.UnixMilli(1579276756075)),
			TimeInForce:      "GTC",
			Type:             "LIMIT",
			UpdateTime:       types.Time(time.UnixMilli(1579276756075)),
		}
		assert.Equal(t, exp, result, "GetPortfolioMarginCoinMarginedOrder should decode every field")
		return
	}
	assert.NotZero(t, result.OrderID, "GetPortfolioMarginCoinMarginedOrder should return the order ID")
}

func TestPortfolioMarginOrderParams(t *testing.T) {
	t.Parallel()
	cmPair := currency.NewPairWithDelimiter("BTCUSD", "PERP", currency.UnderscoreDelimiter)
	for _, tc := range []struct {
		name              string
		symbol            currency.Pair
		a                 asset.Item
		orderID           uint64
		origClientOrderID string
		exp               url.Values
		err               error
	}{
		{name: "empty symbol", a: asset.CoinMarginedFutures, orderID: 73, err: currency.ErrCurrencyPairEmpty},
		{name: "neither order ID nor client order ID", symbol: cmPair, a: asset.CoinMarginedFutures, err: order.ErrOrderIDNotSet},
		{name: "asset without a pair format", symbol: cmPair, a: asset.Futures, orderID: 73, err: currency.ErrAssetNotFound},
		{name: "COIN-M order by its order ID", symbol: cmPair, a: asset.CoinMarginedFutures, orderID: 73, exp: url.Values{"symbol": {"BTCUSD_PERP"}, "orderId": {"73"}}},
		{name: "USDⓈ-M order by its client order ID", symbol: currency.NewBTCUSDT(), a: asset.USDTMarginedFutures, origClientOrderID: "gct-um-1", exp: url.Values{"symbol": {"BTCUSDT"}, "origClientOrderId": {"gct-um-1"}}},
		{
			name: "margin order by both IDs", symbol: currency.NewBTCUSDT(), a: asset.Margin, orderID: 12434, origClientOrderID: "ZwfQzuDIGpceVhKW5DvCmO",
			exp: url.Values{"symbol": {"BTCUSDT"}, "orderId": {"12434"}, "origClientOrderId": {"ZwfQzuDIGpceVhKW5DvCmO"}},
		},
		{
			name: "USDⓈ-M delivery contract order by its order ID", symbol: currency.NewPair(currency.NewCode("BTCUSDT"), currency.NewCode("261225")), a: asset.USDTMarginedFutures, orderID: 73,
			exp: url.Values{"symbol": {"BTCUSDT_261225"}, "orderId": {"73"}},
		},
		{name: "largest order ID", symbol: currency.NewBTCUSDT(), a: asset.USDTMarginedFutures, orderID: math.MaxUint64, exp: url.Values{"symbol": {"BTCUSDT"}, "orderId": {"18446744073709551615"}}},
		{name: "smallest order ID", symbol: currency.NewBTCUSDT(), a: asset.USDTMarginedFutures, orderID: 1, exp: url.Values{"symbol": {"BTCUSDT"}, "orderId": {"1"}}},
		{name: "margin order by its client order ID", symbol: currency.NewBTCUSDT(), a: asset.Margin, origClientOrderID: "ZwfQzuDIGpceVhKW5DvCmO", exp: url.Values{"symbol": {"BTCUSDT"}, "origClientOrderId": {"ZwfQzuDIGpceVhKW5DvCmO"}}},
		{
			name: "COIN-M delivery contract order by its order ID", symbol: currency.NewPair(currency.NewCode("BTCUSD"), currency.NewCode("261225")), a: asset.CoinMarginedFutures, orderID: 73,
			exp: url.Values{"symbol": {"BTCUSD_261225"}, "orderId": {"73"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params, err := e.portfolioMarginOrderParams(tc.symbol, tc.a, tc.orderID, tc.origClientOrderID)
			require.ErrorIs(t, err, tc.err, "portfolioMarginOrderParams must return the expected error")
			assert.Equal(t, tc.exp, params, "portfolioMarginOrderParams should return the expected parameters")
		})
	}
}

func TestNewPortfolioMarginCoinMarginedOrder(t *testing.T) {
	t.Parallel()
	_, err := e.NewPortfolioMarginCoinMarginedOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "NewPortfolioMarginCoinMarginedOrder must reject a nil request")
	arg := &PortfolioMarginCoinMarginedOrderRequest{ReduceOnly: true}
	_, err = e.NewPortfolioMarginCoinMarginedOrder(t.Context(), arg)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "NewPortfolioMarginCoinMarginedOrder must reject an empty symbol")
	arg.Symbol = currency.NewPairWithDelimiter("BTCUSD", "PERP", currency.UnderscoreDelimiter)
	_, err = e.NewPortfolioMarginCoinMarginedOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrSideIsInvalid, "NewPortfolioMarginCoinMarginedOrder must reject an invalid side")
	arg.Side = order.Buy
	_, err = e.NewPortfolioMarginCoinMarginedOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrTypeIsInvalid, "NewPortfolioMarginCoinMarginedOrder must reject an empty order type")
	arg.OrderType = "LIMIT"
	arg.Price = 9500
	arg.PriceMatch = "OPPONENT"
	_, err = e.NewPortfolioMarginCoinMarginedOrder(t.Context(), arg)
	require.ErrorIs(t, err, errPriceMatchWithPrice, "NewPortfolioMarginCoinMarginedOrder must reject a price with priceMatch")

	t.Run("negative quantity", func(t *testing.T) {
		t.Parallel()
		ex, sent := newExactRequestsExchange(t, exactRequest{"signed POST papi.test/papi/v1/cm/order?quantity=-2&side=SELL&symbol=BTCUSD_PERP&type=MARKET", `{"code":-1100,"msg":"Illegal characters found in a parameter."}`})
		_, err := ex.NewPortfolioMarginCoinMarginedOrder(t.Context(), &PortfolioMarginCoinMarginedOrderRequest{Symbol: testCoinMarginedFuturesPair, Side: order.Sell, OrderType: "MARKET", Quantity: -2})
		assert.ErrorIs(t, err, errAPIResponse, "NewPortfolioMarginCoinMarginedOrder should return the refusal")
		assert.Equal(t, 1, sent(), "NewPortfolioMarginCoinMarginedOrder should send it for Binance to refuse")
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	ensureTradablePairs(t)
	for _, tc := range []struct {
		name string
		arg  *PortfolioMarginCoinMarginedOrderRequest
		exp  *PortfolioMarginCoinMarginedOrderResponse
	}{
		{
			name: "price",
			arg:  &PortfolioMarginCoinMarginedOrderRequest{Symbol: coinmTradablePair, Side: order.Buy, PositionSide: "BOTH", OrderType: "LIMIT", TimeInForce: "GTC", Quantity: 2, ReduceOnly: true, Price: 9500, NewClientOrderID: "testOrder", NewOrderResponseType: "RESULT"},
			exp: &PortfolioMarginCoinMarginedOrderResponse{
				ClientOrderID:      "testOrder",
				CumulativeQuantity: 1,
				ExecutedQuantity:   1,
				OrderID:            22542179,
				OriginalQuantity:   2,
				Price:              9500,
				ReduceOnly:         true,
				Side:               "BUY",
				PositionSide:       "BOTH",
				Status:             "PARTIALLY_FILLED",
				Symbol:             "BTCUSD_PERP",
				Pair:               "BTCUSD",
				TimeInForce:        "GTC",
				Type:               "LIMIT",
				UpdateTime:         types.Time(time.UnixMilli(1566818724722)),
			},
		},
		{
			name: "priceMatch",
			arg:  &PortfolioMarginCoinMarginedOrderRequest{Symbol: coinmTradablePair, Side: order.Sell, OrderType: "LIMIT", TimeInForce: "GTC", Quantity: 2, PriceMatch: "OPPONENT"},
			exp: &PortfolioMarginCoinMarginedOrderResponse{
				ClientOrderID:      "x-priceMatch",
				CumulativeQuantity: 1,
				ExecutedQuantity:   1,
				OrderID:            22542180,
				OriginalQuantity:   2,
				Price:              9499.9,
				Side:               "SELL",
				PositionSide:       "BOTH",
				Status:             "PARTIALLY_FILLED",
				Symbol:             "BTCUSD_PERP",
				Pair:               "BTCUSD",
				TimeInForce:        "GTC",
				Type:               "LIMIT",
				UpdateTime:         types.Time(time.UnixMilli(1566818724722)),
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.NewPortfolioMarginCoinMarginedOrder(t.Context(), tc.arg)
			require.NoError(t, err, "NewPortfolioMarginCoinMarginedOrder must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "NewPortfolioMarginCoinMarginedOrder should decode every field")
				return
			}
			assert.NotZero(t, result.OrderID, "NewPortfolioMarginCoinMarginedOrder should return an order ID")
		})
	}
}

func TestPortfolioMarginNewFuturesOrderParams(t *testing.T) {
	t.Parallel()
	cmPair := currency.NewPairWithDelimiter("BTCUSD", "PERP", currency.UnderscoreDelimiter)
	for _, tc := range []struct {
		name       string
		symbol     currency.Pair
		a          asset.Item
		side       order.Side
		orderType  string
		price      float64
		priceMatch string
		exp        url.Values
		err        error
	}{
		{name: "empty symbol", a: asset.CoinMarginedFutures, side: order.Buy, orderType: "LIMIT", price: 75000.5, err: currency.ErrCurrencyPairEmpty},
		{name: "unknown side", symbol: cmPair, a: asset.CoinMarginedFutures, orderType: "LIMIT", price: 75000.5, err: order.ErrSideIsInvalid},
		{name: "position side in place of an order side", symbol: cmPair, a: asset.CoinMarginedFutures, side: order.Long, orderType: "LIMIT", price: 75000.5, err: order.ErrSideIsInvalid},
		{name: "empty order type", symbol: cmPair, a: asset.CoinMarginedFutures, side: order.Buy, price: 75000.5, err: order.ErrTypeIsInvalid},
		{name: "price with price match", symbol: currency.NewBTCUSDT(), a: asset.USDTMarginedFutures, side: order.Sell, orderType: "LIMIT", price: 75000.5, priceMatch: "QUEUE", err: errPriceMatchWithPrice},
		{name: "asset without a pair format", symbol: cmPair, a: asset.Futures, side: order.Buy, orderType: "LIMIT", price: 75000.5, err: currency.ErrAssetNotFound},
		{
			name: "COIN-M limit order", symbol: cmPair, a: asset.CoinMarginedFutures, side: order.Buy, orderType: "LIMIT", price: 75000.5,
			exp: url.Values{"symbol": {"BTCUSD_PERP"}, "side": {"BUY"}, "type": {"LIMIT"}, "price": {"75000.5"}},
		},
		{
			name: "USDⓈ-M price in cents", symbol: currency.NewPair(currency.ETH, currency.USDT), a: asset.USDTMarginedFutures, side: order.Buy, orderType: "LIMIT", price: 2716.47,
			exp: url.Values{"symbol": {"ETHUSDT"}, "side": {"BUY"}, "type": {"LIMIT"}, "price": {"2716.47"}},
		},
		{
			name: "USDⓈ-M price a tick under the largest", symbol: currency.NewBTCUSDT(), a: asset.USDTMarginedFutures, side: order.Sell, orderType: "LIMIT", price: 4529763.9,
			exp: url.Values{"symbol": {"BTCUSDT"}, "side": {"SELL"}, "type": {"LIMIT"}, "price": {"4529763.9"}},
		},
		{
			name: "USDⓈ-M limit order matching the queue", symbol: currency.NewBTCUSDT(), a: asset.USDTMarginedFutures, side: order.Sell, orderType: "LIMIT", priceMatch: "QUEUE",
			exp: url.Values{"symbol": {"BTCUSDT"}, "side": {"SELL"}, "type": {"LIMIT"}, "priceMatch": {"QUEUE"}},
		},
		{
			name: "USDⓈ-M market order on a delivery contract", symbol: currency.NewPair(currency.NewCode("BTCUSDT"), currency.NewCode("261225")), a: asset.USDTMarginedFutures, side: order.Buy, orderType: "MARKET",
			exp: url.Values{"symbol": {"BTCUSDT_261225"}, "side": {"BUY"}, "type": {"MARKET"}},
		},
		{
			name: "USDⓈ-M price below a cent", symbol: currency.NewPair(currency.VTHO, currency.USDT), a: asset.USDTMarginedFutures, side: order.Buy, orderType: "LIMIT", price: 0.0007297,
			exp: url.Values{"symbol": {"VTHOUSDT"}, "side": {"BUY"}, "type": {"LIMIT"}, "price": {"0.0007297"}},
		},
		{name: "USDⓈ-M price match with a negative price", symbol: currency.NewBTCUSDT(), a: asset.USDTMarginedFutures, side: order.Sell, orderType: "LIMIT", price: -1, priceMatch: "QUEUE", err: errPriceMatchWithPrice},
		{
			name: "COIN-M negative price", symbol: cmPair, a: asset.CoinMarginedFutures, side: order.Buy, orderType: "LIMIT", price: -75000.5,
			exp: url.Values{"symbol": {"BTCUSD_PERP"}, "side": {"BUY"}, "type": {"LIMIT"}, "price": {"-75000.5"}},
		},
		{
			name: "COIN-M limit order matching the opponent", symbol: cmPair, a: asset.CoinMarginedFutures, side: order.Sell, orderType: "LIMIT", priceMatch: "OPPONENT",
			exp: url.Values{"symbol": {"BTCUSD_PERP"}, "side": {"SELL"}, "type": {"LIMIT"}, "priceMatch": {"OPPONENT"}},
		},
		{
			name: "COIN-M limit order on a delivery contract", symbol: currency.NewPair(currency.NewCode("BTCUSD"), currency.NewCode("261225")), a: asset.CoinMarginedFutures, side: order.Buy, orderType: "LIMIT", price: 75000.5,
			exp: url.Values{"symbol": {"BTCUSD_261225"}, "side": {"BUY"}, "type": {"LIMIT"}, "price": {"75000.5"}},
		},
		{
			name: "USDⓈ-M stop market order without a price", symbol: currency.NewBTCUSDT(), a: asset.USDTMarginedFutures, side: order.Sell, orderType: "STOP_MARKET",
			exp: url.Values{"symbol": {"BTCUSDT"}, "side": {"SELL"}, "type": {"STOP_MARKET"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params, err := e.portfolioMarginNewFuturesOrderParams(tc.symbol, tc.a, tc.side, tc.orderType, tc.price, tc.priceMatch)
			require.ErrorIs(t, err, tc.err, "portfolioMarginNewFuturesOrderParams must return the expected error")
			assert.Equal(t, tc.exp, params, "portfolioMarginNewFuturesOrderParams should return the expected parameters")
		})
	}
}

func TestPortfolioMarginOrderSide(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		side order.Side
		exp  string
		err  error
	}{
		{side: order.Buy, exp: "BUY"},
		{side: order.Sell, exp: "SELL"},
		{side: order.UnknownSide, err: order.ErrSideIsInvalid},
		{side: order.Bid, err: order.ErrSideIsInvalid},
		{side: order.Ask, err: order.ErrSideIsInvalid},
		{side: order.Long, err: order.ErrSideIsInvalid},
		{side: order.Short, err: order.ErrSideIsInvalid},
		{side: order.AnySide, err: order.ErrSideIsInvalid},
	} {
		t.Run(tc.side.String(), func(t *testing.T) {
			t.Parallel()
			side, err := portfolioMarginOrderSide(tc.side)
			require.ErrorIs(t, err, tc.err, "portfolioMarginOrderSide must return the expected error")
			assert.Equal(t, tc.exp, side, "portfolioMarginOrderSide should return the side as Binance writes it")
		})
	}
}

func TestCancelPortfolioMarginCoinMarginedOrder(t *testing.T) {
	t.Parallel()
	_, err := e.CancelPortfolioMarginCoinMarginedOrder(t.Context(), currency.EMPTYPAIR, 21321312, "")
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "CancelPortfolioMarginCoinMarginedOrder must reject an empty symbol")
	_, err = e.CancelPortfolioMarginCoinMarginedOrder(t.Context(), currency.NewPairWithDelimiter("BTCUSD", "PERP", currency.UnderscoreDelimiter), 0, "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "CancelPortfolioMarginCoinMarginedOrder must reject a request without an order ID")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	ensureTradablePairs(t)
	result, err := e.CancelPortfolioMarginCoinMarginedOrder(t.Context(), coinmTradablePair, 21321312, "myOrder1")
	require.NoError(t, err, "CancelPortfolioMarginCoinMarginedOrder must not error")
	if mockTests && !e.HTTPRecording {
		exp := &PortfolioMarginCoinMarginedOrderResponse{
			ClientOrderID:      "myOrder1",
			CumulativeQuantity: 1,
			ExecutedQuantity:   1,
			OrderID:            21321312,
			OriginalQuantity:   2,
			Price:              9500,
			ReduceOnly:         true,
			Side:               "BUY",
			PositionSide:       "BOTH",
			Status:             "CANCELED",
			Symbol:             "BTCUSD_PERP",
			Pair:               "BTCUSD",
			TimeInForce:        "GTC",
			Type:               "LIMIT",
			UpdateTime:         types.Time(time.UnixMilli(1571110484038)),
		}
		assert.Equal(t, exp, result, "CancelPortfolioMarginCoinMarginedOrder should decode every field")
		return
	}
	assert.NotZero(t, result.OrderID, "CancelPortfolioMarginCoinMarginedOrder should return the order ID")
}

func TestCancelAllPortfolioMarginMarginOpenOrdersBySymbol(t *testing.T) {
	t.Parallel()
	_, err := e.CancelAllPortfolioMarginMarginOpenOrdersBySymbol(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "CancelAllPortfolioMarginMarginOpenOrdersBySymbol must reject an empty symbol")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	ensureTradablePairs(t)
	result, err := e.CancelAllPortfolioMarginMarginOpenOrdersBySymbol(t.Context(), marginTradablePair)
	require.NoError(t, err, "CancelAllPortfolioMarginMarginOpenOrdersBySymbol must not error")
	if mockTests && !e.HTTPRecording {
		exp := []PortfolioMarginCancelledMarginOrderResponse{
			{
				Symbol:                  "BTCUSDT",
				OriginalClientOrderID:   "E6APeyTJvkMvLMYMqu1KQ4",
				OrderID:                 11,
				OrderListID:             -1,
				ClientOrderID:           "pXLV6Hz6mprAcVYpVMTGgx",
				Price:                   61000,
				OriginalQuantity:        0.02,
				ExecutedQuantity:        0.005,
				CumulativeQuoteQuantity: 305,
				Status:                  "CANCELED",
				TimeInForce:             "GTC",
				Type:                    "LIMIT",
				Side:                    "BUY",
			},
			{
				Symbol:            "BTCUSDT",
				OrderListID:       1929,
				ContingencyType:   "OCO",
				ListStatusType:    "ALL_DONE",
				ListOrderStatus:   "ALL_DONE",
				ListClientOrderID: "2inzWQdDvZLHbbAmAozX2N",
				TransactionTime:   types.Time(time.UnixMilli(1585230948299)),
				Orders: []PortfolioMarginMarginOneCancelsTheOtherOrderLeg{
					{
						Symbol:        "BTCUSDT",
						OrderID:       20,
						ClientOrderID: "CwOOIPHSmYywx6jZX77TdL",
					},
					{
						Symbol:        "BTCUSDT",
						OrderID:       21,
						ClientOrderID: "461cPg51vQjV3zIMOXNz39",
					},
				},
				OrderReports: []PortfolioMarginCancelledMarginOrderReport{
					{
						Symbol:                  "BTCUSDT",
						OriginalClientOrderID:   "CwOOIPHSmYywx6jZX77TdL",
						OrderID:                 20,
						OrderListID:             1929,
						ClientOrderID:           "pXLV6Hz6mprAcVYpVMTGgy",
						Price:                   59000,
						OriginalQuantity:        0.02,
						ExecutedQuantity:        0.001,
						CumulativeQuoteQuantity: 59,
						Status:                  "CANCELED",
						TimeInForce:             "GTC",
						Type:                    "STOP_LOSS_LIMIT",
						Side:                    "SELL",
						StopPrice:               59100,
						IcebergQuantity:         0.01,
					},
				},
			},
		}
		assert.Equal(t, exp, result, "CancelAllPortfolioMarginMarginOpenOrdersBySymbol should decode every field")
		return
	}
	assert.NotNil(t, result, "CancelAllPortfolioMarginMarginOpenOrdersBySymbol should return the cancelled orders")
}

func TestGetPortfolioMarginMarginAccountOneCancelsTheOtherOrder(t *testing.T) {
	t.Parallel()
	_, err := e.GetPortfolioMarginMarginAccountOneCancelsTheOtherOrder(t.Context(), 0, "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "GetPortfolioMarginMarginAccountOneCancelsTheOtherOrder must reject a request without an order list ID")

	testRequestFields(t, exactRequest{"signed GET papi.test/papi/v1/margin/orderList?orderListId=27", "{}"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.GetPortfolioMarginMarginAccountOneCancelsTheOtherOrder(ctx, 27, "")
	})
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetPortfolioMarginMarginAccountOneCancelsTheOtherOrder(t.Context(), 0, "123421-abcde")
	require.NoError(t, err, "GetPortfolioMarginMarginAccountOneCancelsTheOtherOrder must not error")
	if mockTests && !e.HTTPRecording {
		exp := &PortfolioMarginMarginOneCancelsTheOtherOrderResponse{
			OrderListID:       27,
			ContingencyType:   "OCO",
			ListStatusType:    "EXEC_STARTED",
			ListOrderStatus:   "EXECUTING",
			ListClientOrderID: "h2USkA5YQpaXHPIrkd96xE",
			TransactionTime:   types.Time(time.UnixMilli(1565245656253)),
			Symbol:            "BTCUSDT",
			Orders: []PortfolioMarginMarginOneCancelsTheOtherOrderLeg{
				{
					Symbol:        "BTCUSDT",
					OrderID:       4,
					ClientOrderID: "qD1gy3kc3Gx0rihm9Y3xwS",
				},
				{
					Symbol:        "BTCUSDT",
					OrderID:       5,
					ClientOrderID: "ARzZ9I00CPM8i3NhmU9Ega",
				},
			},
		}
		assert.Equal(t, exp, result, "GetPortfolioMarginMarginAccountOneCancelsTheOtherOrder should decode every field")
		return
	}
	assert.NotZero(t, result.OrderListID, "GetPortfolioMarginMarginAccountOneCancelsTheOtherOrder should return the order list ID")
}

func TestCancelPortfolioMarginMarginAccountOneCancelsTheOtherOrders(t *testing.T) {
	t.Parallel()
	_, err := e.CancelPortfolioMarginMarginAccountOneCancelsTheOtherOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "CancelPortfolioMarginMarginAccountOneCancelsTheOtherOrders must reject a nil request")
	_, err = e.CancelPortfolioMarginMarginAccountOneCancelsTheOtherOrders(t.Context(), &PortfolioMarginCancelMarginOneCancelsTheOtherOrderRequest{OrderListID: 1929})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "CancelPortfolioMarginMarginAccountOneCancelsTheOtherOrders must reject an empty symbol")
	_, err = e.CancelPortfolioMarginMarginAccountOneCancelsTheOtherOrders(t.Context(), &PortfolioMarginCancelMarginOneCancelsTheOtherOrderRequest{Symbol: currency.NewBTCUSDT()})
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "CancelPortfolioMarginMarginAccountOneCancelsTheOtherOrders must reject a request without an order list ID")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	ensureTradablePairs(t)
	result, err := e.CancelPortfolioMarginMarginAccountOneCancelsTheOtherOrders(t.Context(), &PortfolioMarginCancelMarginOneCancelsTheOtherOrderRequest{Symbol: marginTradablePair, OrderListID: 1929, ListClientOrderID: "C3wyj4WVEktd7u9aVBRXcN", NewClientOrderID: "cancelMyList"})
	require.NoError(t, err, "CancelPortfolioMarginMarginAccountOneCancelsTheOtherOrders must not error")
	if mockTests && !e.HTTPRecording {
		exp := &PortfolioMarginCancelMarginOneCancelsTheOtherOrderResponse{
			OrderListID:       1929,
			ContingencyType:   "OCO",
			ListStatusType:    "ALL_DONE",
			ListOrderStatus:   "ALL_DONE",
			ListClientOrderID: "C3wyj4WVEktd7u9aVBRXcN",
			TransactionTime:   types.Time(time.UnixMilli(1574040868128)),
			Symbol:            "BTCUSDT",
			Orders: []PortfolioMarginMarginOneCancelsTheOtherOrderLeg{
				{
					Symbol:        "BTCUSDT",
					OrderID:       2,
					ClientOrderID: "pO9ufTiFGg3nw2fOdgeOXa",
				},
				{
					Symbol:        "BTCUSDT",
					OrderID:       3,
					ClientOrderID: "TXOvglzXuaubXAaENpaRCB",
				},
			},
			OrderReports: []PortfolioMarginCancelMarginOneCancelsTheOtherOrderReport{
				{
					Symbol:                  "BTCUSDT",
					OriginalClientOrderID:   "pO9ufTiFGg3nw2fOdgeOXa",
					OrderID:                 2,
					OrderListID:             1929,
					ClientOrderID:           "unfWT8ig8i0uj6lPuYLez6",
					Price:                   59000,
					OriginalQuantity:        0.02,
					ExecutedQuantity:        0.002,
					CumulativeQuoteQuantity: 118,
					Status:                  "CANCELED",
					TimeInForce:             "GTC",
					Type:                    "STOP_LOSS_LIMIT",
					Side:                    "SELL",
					StopPrice:               59100,
				},
			},
		}
		assert.Equal(t, exp, result, "CancelPortfolioMarginMarginAccountOneCancelsTheOtherOrders should decode every field")
		return
	}
	assert.NotZero(t, result.OrderListID, "CancelPortfolioMarginMarginAccountOneCancelsTheOtherOrders should return the order list ID")
}

func TestGetPortfolioMarginMarginAccountOrder(t *testing.T) {
	t.Parallel()
	_, err := e.GetPortfolioMarginMarginAccountOrder(t.Context(), currency.EMPTYPAIR, 12434, "")
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetPortfolioMarginMarginAccountOrder must reject an empty symbol")
	_, err = e.GetPortfolioMarginMarginAccountOrder(t.Context(), currency.NewBTCUSDT(), 0, "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "GetPortfolioMarginMarginAccountOrder must reject a request without an order ID")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ensureTradablePairs(t)
	result, err := e.GetPortfolioMarginMarginAccountOrder(t.Context(), marginTradablePair, 12434, "")
	require.NoError(t, err, "GetPortfolioMarginMarginAccountOrder must not error")
	if mockTests && !e.HTTPRecording {
		exp := &PortfolioMarginMarginOrderResponse{
			ClientOrderID:           "ZwfQzuDIGpceVhKW5DvCmO",
			CumulativeQuoteQuantity: 1500.5,
			ExecutedQuantity:        0.025,
			IcebergQuantity:         0.01,
			IsWorking:               true,
			OrderID:                 12434,
			OriginalQuantity:        0.3,
			Price:                   60020,
			Side:                    "SELL",
			Status:                  "PARTIALLY_FILLED",
			StopPrice:               60000,
			Symbol:                  "BTCUSDT",
			Time:                    types.Time(time.UnixMilli(1562133008725)),
			TimeInForce:             "GTC",
			Type:                    "STOP_LOSS_LIMIT",
			UpdateTime:              types.Time(time.UnixMilli(1562133008725)),
			AccountID:               152950866,
			SelfTradePreventionMode: "EXPIRE_TAKER",
			PreventedMatchID:        1,
			PreventedQuantity:       0.002,
		}
		assert.Equal(t, exp, result, "GetPortfolioMarginMarginAccountOrder should decode every field")
		return
	}
	assert.NotZero(t, result.OrderID, "GetPortfolioMarginMarginAccountOrder should return the order ID")
}

func TestNewPortfolioMarginMarginOrder(t *testing.T) {
	t.Parallel()
	_, err := e.NewPortfolioMarginMarginOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "NewPortfolioMarginMarginOrder must reject a nil request")
	arg := &PortfolioMarginMarginOrderRequest{TimeInForce: "GTC"}
	_, err = e.NewPortfolioMarginMarginOrder(t.Context(), arg)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "NewPortfolioMarginMarginOrder must reject an empty symbol")
	arg.Symbol = currency.NewBTCUSDT()
	_, err = e.NewPortfolioMarginMarginOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrSideIsInvalid, "NewPortfolioMarginMarginOrder must reject an invalid side")
	arg.Side = order.Sell
	_, err = e.NewPortfolioMarginMarginOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrTypeIsInvalid, "NewPortfolioMarginMarginOrder must reject an empty order type")

	t.Run("negative values", func(t *testing.T) {
		t.Parallel()
		ex, sent := newExactRequestsExchange(t, exactRequest{"signed POST papi.test/papi/v1/margin/order?icebergQty=-0.0005&price=-60000&quantity=-0.001&quoteOrderQty=-100&side=SELL&stopPrice=-60100&symbol=BTCUSDT&type=STOP_LOSS_LIMIT", `{"code":-1100,"msg":"Illegal characters found in a parameter."}`})
		_, err := ex.NewPortfolioMarginMarginOrder(t.Context(), &PortfolioMarginMarginOrderRequest{Symbol: currency.NewBTCUSDT(), Side: order.Sell, OrderType: "STOP_LOSS_LIMIT", Quantity: -0.001, QuoteOrderQuantity: -100, Price: -60000, StopPrice: -60100, IcebergQuantity: -0.0005})
		assert.ErrorIs(t, err, errAPIResponse, "NewPortfolioMarginMarginOrder should return the refusal")
		assert.Equal(t, 1, sent(), "NewPortfolioMarginMarginOrder should send the values for Binance to refuse")
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	ensureTradablePairs(t)
	autoRepayAtCancel := false
	for _, tc := range []struct {
		name string
		arg  *PortfolioMarginMarginOrderRequest
		exp  *PortfolioMarginNewMarginOrderResponse
	}{
		{
			name: "stopLossLimit",
			arg:  &PortfolioMarginMarginOrderRequest{Symbol: marginTradablePair, Side: order.Sell, OrderType: "STOP_LOSS_LIMIT", Quantity: 0.001, Price: 60000, StopPrice: 60100, NewClientOrderID: "6gCrw2kRUAF9CvJDGP16IP", NewOrderResponseType: "FULL", IcebergQuantity: 0.0005, SideEffectType: "MARGIN_BUY", TimeInForce: "GTC", SelfTradePreventionMode: "EXPIRE_TAKER", AutoRepayAtCancel: &autoRepayAtCancel},
			exp: &PortfolioMarginNewMarginOrderResponse{
				Symbol:                "BTCUSDT",
				OrderID:               28,
				ClientOrderID:         "6gCrw2kRUAF9CvJDGP16IP",
				TransactTime:          types.Time(time.UnixMilli(1507725176595)),
				Price:                 60000,
				OriginalQuantity:      0.001,
				Status:                "NEW",
				TimeInForce:           "GTC",
				Type:                  "STOP_LOSS_LIMIT",
				Side:                  "SELL",
				MarginBuyBorrowAmount: 0.001,
				MarginBuyBorrowAsset:  currency.BTC,
				Fills:                 []PortfolioMarginMarginOrderFill{},
			},
		},
		{
			name: "marketQuoteQuantity",
			arg:  &PortfolioMarginMarginOrderRequest{Symbol: marginTradablePair, Side: order.Buy, OrderType: "MARKET", QuoteOrderQuantity: 100, NewOrderResponseType: "FULL"},
			exp: &PortfolioMarginNewMarginOrderResponse{
				Symbol:                  "BTCUSDT",
				OrderID:                 29,
				ClientOrderID:           "8xH4F9NkTRjQ1Rz2bR6l3P",
				TransactTime:            types.Time(time.UnixMilli(1507725176596)),
				OriginalQuantity:        0.00166,
				ExecutedQuantity:        0.00166,
				CumulativeQuoteQuantity: 100,
				Status:                  "FILLED",
				TimeInForce:             "GTC",
				Type:                    "MARKET",
				Side:                    "BUY",
				Fills: []PortfolioMarginMarginOrderFill{
					{
						Price:           60240.96,
						Quantity:        0.00166,
						Commission:      0.00000166,
						CommissionAsset: currency.BTC,
					},
				},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.NewPortfolioMarginMarginOrder(t.Context(), tc.arg)
			require.NoError(t, err, "NewPortfolioMarginMarginOrder must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "NewPortfolioMarginMarginOrder should decode every field")
				return
			}
			assert.NotZero(t, result.OrderID, "NewPortfolioMarginMarginOrder should return an order ID")
		})
	}
}

func TestPortfolioMarginCancelMarginAccountOrder(t *testing.T) {
	t.Parallel()
	_, err := e.PortfolioMarginCancelMarginAccountOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "PortfolioMarginCancelMarginAccountOrder must reject a nil request")
	_, err = e.PortfolioMarginCancelMarginAccountOrder(t.Context(), &PortfolioMarginCancelMarginOrderRequest{OrderID: 12314})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "PortfolioMarginCancelMarginAccountOrder must reject an empty symbol")
	_, err = e.PortfolioMarginCancelMarginAccountOrder(t.Context(), &PortfolioMarginCancelMarginOrderRequest{Symbol: currency.NewBTCUSDT()})
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "PortfolioMarginCancelMarginAccountOrder must reject a request without an order ID")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	ensureTradablePairs(t)
	result, err := e.PortfolioMarginCancelMarginAccountOrder(t.Context(), &PortfolioMarginCancelMarginOrderRequest{Symbol: marginTradablePair, OrderID: 12314, NewClientOrderID: "cancelMyOrder1"})
	require.NoError(t, err, "PortfolioMarginCancelMarginAccountOrder must not error")
	if mockTests && !e.HTTPRecording {
		exp := &PortfolioMarginCancelMarginOrderResponse{
			Symbol:                  "BTCUSDT",
			OrderID:                 12314,
			OriginalClientOrderID:   "myOrder1",
			ClientOrderID:           "cancelMyOrder1",
			Price:                   60000,
			OriginalQuantity:        0.01,
			ExecutedQuantity:        0.008,
			CumulativeQuoteQuantity: 480,
			Status:                  "CANCELED",
			TimeInForce:             "GTC",
			Type:                    "LIMIT",
			Side:                    "SELL",
		}
		assert.Equal(t, exp, result, "PortfolioMarginCancelMarginAccountOrder should decode every field")
		return
	}
	assert.NotZero(t, result.OrderID, "PortfolioMarginCancelMarginAccountOrder should return the order ID")
}

func TestGetPortfolioMarginUSDTMarginedOrder(t *testing.T) {
	t.Parallel()
	_, err := e.GetPortfolioMarginUSDTMarginedOrder(t.Context(), currency.EMPTYPAIR, 1234, "")
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetPortfolioMarginUSDTMarginedOrder must reject an empty symbol")
	_, err = e.GetPortfolioMarginUSDTMarginedOrder(t.Context(), currency.NewBTCUSDT(), 0, "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "GetPortfolioMarginUSDTMarginedOrder must reject a request without an order ID")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ensureTradablePairs(t)
	result, err := e.GetPortfolioMarginUSDTMarginedOrder(t.Context(), usdtmTradablePair, 1234, "")
	require.NoError(t, err, "GetPortfolioMarginUSDTMarginedOrder must not error")
	if mockTests && !e.HTTPRecording {
		exp := &PortfolioMarginUSDTMarginedOrderDetailResponse{
			AveragePrice:            62000.5,
			ClientOrderID:           "abc",
			CumulativeQuote:         620.005,
			ExecutedQuantity:        0.01,
			OrderID:                 1234,
			OriginalQuantity:        0.02,
			OriginalType:            "LIMIT",
			Price:                   62000.5,
			ReduceOnly:              true,
			Side:                    "BUY",
			PositionSide:            "BOTH",
			Status:                  "PARTIALLY_FILLED",
			Symbol:                  "BTCUSDT",
			Time:                    types.Time(time.UnixMilli(1579276756075)),
			TimeInForce:             "GTD",
			Type:                    "LIMIT",
			UpdateTime:              types.Time(time.UnixMilli(1579276756075)),
			SelfTradePreventionMode: "EXPIRE_MAKER",
			GoodTillDate:            types.Time(time.Unix(1693207680, 0)),
			PriceMatch:              "QUEUE",
		}
		assert.Equal(t, exp, result, "GetPortfolioMarginUSDTMarginedOrder should decode every field")
		return
	}
	assert.NotZero(t, result.OrderID, "GetPortfolioMarginUSDTMarginedOrder should return the order ID")
}

func TestNewPortfolioMarginUSDTMarginedOrder(t *testing.T) {
	t.Parallel()
	_, err := e.NewPortfolioMarginUSDTMarginedOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "NewPortfolioMarginUSDTMarginedOrder must reject a nil request")
	arg := &PortfolioMarginUSDTMarginedOrderRequest{ReduceOnly: true}
	_, err = e.NewPortfolioMarginUSDTMarginedOrder(t.Context(), arg)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "NewPortfolioMarginUSDTMarginedOrder must reject an empty symbol")
	arg.Symbol = currency.NewBTCUSDT()
	_, err = e.NewPortfolioMarginUSDTMarginedOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrSideIsInvalid, "NewPortfolioMarginUSDTMarginedOrder must reject an invalid side")
	arg.Side = order.Buy
	_, err = e.NewPortfolioMarginUSDTMarginedOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrTypeIsInvalid, "NewPortfolioMarginUSDTMarginedOrder must reject an empty order type")
	arg.OrderType = "LIMIT"
	arg.Price = 62000.5
	arg.PriceMatch = "QUEUE"
	_, err = e.NewPortfolioMarginUSDTMarginedOrder(t.Context(), arg)
	require.ErrorIs(t, err, errPriceMatchWithPrice, "NewPortfolioMarginUSDTMarginedOrder must reject a price with priceMatch")
	arg.PriceMatch = ""
	arg.TimeInForce = "GTD"
	_, err = e.NewPortfolioMarginUSDTMarginedOrder(t.Context(), arg)
	require.ErrorIs(t, err, common.ErrDateUnset, "NewPortfolioMarginUSDTMarginedOrder must reject a GTD order without a good till date")

	t.Run("negative quantity", func(t *testing.T) {
		t.Parallel()
		ex, sent := newExactRequestsExchange(t, exactRequest{"signed POST papi.test/papi/v1/um/order?quantity=-0.02&side=SELL&symbol=BTCUSDT&type=MARKET", `{"code":-1100,"msg":"Illegal characters found in a parameter."}`})
		_, err := ex.NewPortfolioMarginUSDTMarginedOrder(t.Context(), &PortfolioMarginUSDTMarginedOrderRequest{Symbol: currency.NewBTCUSDT(), Side: order.Sell, OrderType: "MARKET", Quantity: -0.02})
		assert.ErrorIs(t, err, errAPIResponse, "NewPortfolioMarginUSDTMarginedOrder should return the refusal")
		assert.Equal(t, 1, sent(), "NewPortfolioMarginUSDTMarginedOrder should send it for Binance to refuse")
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	ensureTradablePairs(t)
	for _, tc := range []struct {
		name string
		arg  *PortfolioMarginUSDTMarginedOrderRequest
		exp  *PortfolioMarginUSDTMarginedOrderResponse
	}{
		{
			name: "goodTillDate",
			arg:  &PortfolioMarginUSDTMarginedOrderRequest{Symbol: usdtmTradablePair, Side: order.Buy, PositionSide: "BOTH", OrderType: "LIMIT", TimeInForce: "GTD", Quantity: 0.02, ReduceOnly: true, Price: 62000.5, NewClientOrderID: "testOrder", NewOrderResponseType: "RESULT", SelfTradePreventionMode: "EXPIRE_MAKER", GoodTillDate: time.UnixMilli(1693207680000)},
			exp: &PortfolioMarginUSDTMarginedOrderResponse{
				ClientOrderID:           "testOrder",
				CumulativeQuantity:      0.01,
				ExecutedQuantity:        0.01,
				OrderID:                 22542179,
				OriginalQuantity:        0.02,
				Price:                   62000.5,
				ReduceOnly:              true,
				Side:                    "BUY",
				PositionSide:            "BOTH",
				Status:                  "PARTIALLY_FILLED",
				Symbol:                  "BTCUSDT",
				TimeInForce:             "GTD",
				Type:                    "LIMIT",
				SelfTradePreventionMode: "EXPIRE_MAKER",
				GoodTillDate:            types.Time(time.Unix(1693207680, 0)),
				UpdateTime:              types.Time(time.UnixMilli(1566818724722)),
				PriceMatch:              "NONE",
			},
		},
		{
			name: "priceMatch",
			arg:  &PortfolioMarginUSDTMarginedOrderRequest{Symbol: usdtmTradablePair, Side: order.Sell, OrderType: "LIMIT", TimeInForce: "GTC", Quantity: 0.02, PriceMatch: "QUEUE"},
			exp: &PortfolioMarginUSDTMarginedOrderResponse{
				ClientOrderID:           "x-priceMatch",
				CumulativeQuantity:      0.01,
				ExecutedQuantity:        0.01,
				OrderID:                 22542180,
				OriginalQuantity:        0.02,
				Price:                   62001.1,
				ReduceOnly:              true,
				Side:                    "SELL",
				PositionSide:            "BOTH",
				Status:                  "PARTIALLY_FILLED",
				Symbol:                  "BTCUSDT",
				TimeInForce:             "GTC",
				Type:                    "LIMIT",
				SelfTradePreventionMode: "EXPIRE_MAKER",
				UpdateTime:              types.Time(time.UnixMilli(1566818724722)),
				PriceMatch:              "QUEUE",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.NewPortfolioMarginUSDTMarginedOrder(t.Context(), tc.arg)
			require.NoError(t, err, "NewPortfolioMarginUSDTMarginedOrder must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "NewPortfolioMarginUSDTMarginedOrder should decode every field")
				return
			}
			assert.NotZero(t, result.OrderID, "NewPortfolioMarginUSDTMarginedOrder should return an order ID")
		})
	}
}

func TestCancelPortfolioMarginUSDTMarginedOrder(t *testing.T) {
	t.Parallel()
	_, err := e.CancelPortfolioMarginUSDTMarginedOrder(t.Context(), currency.EMPTYPAIR, 1234132, "")
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "CancelPortfolioMarginUSDTMarginedOrder must reject an empty symbol")
	_, err = e.CancelPortfolioMarginUSDTMarginedOrder(t.Context(), currency.NewBTCUSDT(), 0, "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "CancelPortfolioMarginUSDTMarginedOrder must reject a request without an order ID")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	ensureTradablePairs(t)
	result, err := e.CancelPortfolioMarginUSDTMarginedOrder(t.Context(), usdtmTradablePair, 1234132, "myOrder1")
	require.NoError(t, err, "CancelPortfolioMarginUSDTMarginedOrder must not error")
	if mockTests && !e.HTTPRecording {
		exp := &PortfolioMarginUSDTMarginedOrderResponse{
			ClientOrderID:           "myOrder1",
			CumulativeQuantity:      0.01,
			ExecutedQuantity:        0.01,
			OrderID:                 1234132,
			OriginalQuantity:        0.02,
			Price:                   62000.5,
			ReduceOnly:              true,
			Side:                    "BUY",
			PositionSide:            "BOTH",
			Status:                  "CANCELED",
			Symbol:                  "BTCUSDT",
			TimeInForce:             "GTD",
			Type:                    "LIMIT",
			SelfTradePreventionMode: "EXPIRE_MAKER",
			GoodTillDate:            types.Time(time.Unix(1693207680, 0)),
			UpdateTime:              types.Time(time.UnixMilli(1571110484038)),
			PriceMatch:              "NONE",
		}
		assert.Equal(t, exp, result, "CancelPortfolioMarginUSDTMarginedOrder should decode every field")
		return
	}
	assert.NotZero(t, result.OrderID, "CancelPortfolioMarginUSDTMarginedOrder should return the order ID")
}

func TestGetPortfolioMarginCoinMarginedAccountTradeList(t *testing.T) {
	t.Parallel()
	cmSymbol := currency.NewPairWithDelimiter("BTCUSD", "PERP", currency.UnderscoreDelimiter)
	startTime, endTime := getTime()
	_, err := e.GetPortfolioMarginCoinMarginedAccountTradeList(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetPortfolioMarginCoinMarginedAccountTradeList must reject a nil request")
	_, err = e.GetPortfolioMarginCoinMarginedAccountTradeList(t.Context(), &PortfolioMarginCoinMarginedAccountTradeListRequest{})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetPortfolioMarginCoinMarginedAccountTradeList must reject a request without a symbol or pair")
	_, err = e.GetPortfolioMarginCoinMarginedAccountTradeList(t.Context(), &PortfolioMarginCoinMarginedAccountTradeListRequest{Symbol: cmSymbol, Pair: currency.NewCode("BTCUSD")})
	require.ErrorIs(t, err, errSymbolWithPair, "GetPortfolioMarginCoinMarginedAccountTradeList must reject a symbol with a pair")
	_, err = e.GetPortfolioMarginCoinMarginedAccountTradeList(t.Context(), &PortfolioMarginCoinMarginedAccountTradeListRequest{Pair: currency.NewCode("BTCUSD"), FromID: 6})
	require.ErrorIs(t, err, errFromIDWithPair, "GetPortfolioMarginCoinMarginedAccountTradeList must reject fromId with a pair")
	_, err = e.GetPortfolioMarginCoinMarginedAccountTradeList(t.Context(), &PortfolioMarginCoinMarginedAccountTradeListRequest{Symbol: cmSymbol, FromID: 6, StartTime: startTime})
	require.ErrorIs(t, err, errFromIDWithTimeRange, "GetPortfolioMarginCoinMarginedAccountTradeList must reject fromId with a time range")
	_, err = e.GetPortfolioMarginCoinMarginedAccountTradeList(t.Context(), &PortfolioMarginCoinMarginedAccountTradeListRequest{Symbol: cmSymbol, StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetPortfolioMarginCoinMarginedAccountTradeList must reject a start time after the end time")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ensureTradablePairs(t)
	for _, tc := range []struct {
		name string
		arg  *PortfolioMarginCoinMarginedAccountTradeListRequest
		exp  []PortfolioMarginCoinMarginedAccountTradeResponse
	}{
		{name: "symbol", arg: &PortfolioMarginCoinMarginedAccountTradeListRequest{Symbol: coinmTradablePair, StartTime: startTime, EndTime: endTime, Limit: 10}, exp: []PortfolioMarginCoinMarginedAccountTradeResponse{
			{
				Symbol:              "BTCUSD_PERP",
				ID:                  6,
				OrderID:             28,
				Pair:                "BTCUSD",
				Side:                "BUY",
				Price:               8800,
				QuantityInContracts: 1,
				RealisedPNL:         0.0001,
				MarginAsset:         currency.BTC,
				BaseQuantity:        0.01136364,
				Commission:          0.00000454,
				CommissionAsset:     currency.BTC,
				Time:                types.Time(time.UnixMilli(1590743483586)),
				PositionSide:        "BOTH",
				Buyer:               true,
				Maker:               true,
			},
		}},
		{name: "pair", arg: &PortfolioMarginCoinMarginedAccountTradeListRequest{Pair: currency.NewCode("BTCUSD")}, exp: []PortfolioMarginCoinMarginedAccountTradeResponse{
			{
				Symbol:              "BTCUSD_250926",
				ID:                  7,
				OrderID:             29,
				Pair:                "BTCUSD",
				Side:                "BUY",
				Price:               8800,
				QuantityInContracts: 1,
				RealisedPNL:         0.0001,
				MarginAsset:         currency.BTC,
				BaseQuantity:        0.01136364,
				Commission:          0.00000454,
				CommissionAsset:     currency.BTC,
				Time:                types.Time(time.UnixMilli(1590743483586)),
				PositionSide:        "BOTH",
				Buyer:               true,
				Maker:               true,
			},
		}},
		{name: "fromID", arg: &PortfolioMarginCoinMarginedAccountTradeListRequest{Symbol: coinmTradablePair, FromID: 6}, exp: []PortfolioMarginCoinMarginedAccountTradeResponse{
			{
				Symbol:              "BTCUSD_PERP",
				ID:                  6,
				OrderID:             28,
				Pair:                "BTCUSD",
				Side:                "BUY",
				Price:               8800,
				QuantityInContracts: 1,
				RealisedPNL:         0.0001,
				MarginAsset:         currency.BTC,
				BaseQuantity:        0.01136364,
				Commission:          0.00000454,
				CommissionAsset:     currency.BTC,
				Time:                types.Time(time.UnixMilli(1590743483586)),
				PositionSide:        "BOTH",
				Buyer:               true,
				Maker:               true,
			},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.GetPortfolioMarginCoinMarginedAccountTradeList(t.Context(), tc.arg)
			require.NoError(t, err, "GetPortfolioMarginCoinMarginedAccountTradeList must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "GetPortfolioMarginCoinMarginedAccountTradeList should decode every field")
				return
			}
			assert.NotNil(t, result, "GetPortfolioMarginCoinMarginedAccountTradeList should return trades")
		})
	}
}

func TestGetPortfolioMarginCoinMarginedPositionAutoDeleveragingQuantileEstimation(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ensureTradablePairs(t)
	result, err := e.GetPortfolioMarginCoinMarginedPositionAutoDeleveragingQuantileEstimation(t.Context(), coinmTradablePair)
	require.NoError(t, err, "GetPortfolioMarginCoinMarginedPositionAutoDeleveragingQuantileEstimation must not error")
	if mockTests && !e.HTTPRecording {
		exp := []PortfolioMarginCoinMarginedAutoDeleveragingQuantileEstimationResponse{
			{
				Symbol: "BTCUSD_PERP",
				AutoDeleveragingQuantile: PortfolioMarginCoinMarginedAutoDeleveragingQuantile{
					Long:  3,
					Short: 3,
					Hedge: 1,
				},
			},
			{
				Symbol: "BTCUSD_250926",
				AutoDeleveragingQuantile: PortfolioMarginCoinMarginedAutoDeleveragingQuantile{
					Long:  1,
					Short: 2,
					Both:  4,
				},
			},
		}
		assert.Equal(t, exp, result, "GetPortfolioMarginCoinMarginedPositionAutoDeleveragingQuantileEstimation should decode every field")
		return
	}
	assert.NotNil(t, result, "GetPortfolioMarginCoinMarginedPositionAutoDeleveragingQuantileEstimation should return quantiles")
}

func TestPortfolioMarginMarginAccountBorrow(t *testing.T) {
	t.Parallel()
	_, err := e.PortfolioMarginMarginAccountBorrow(t.Context(), currency.EMPTYCODE, 0.001)
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "PortfolioMarginMarginAccountBorrow must reject an empty asset")
	_, err = e.PortfolioMarginMarginAccountBorrow(t.Context(), currency.USDT, 0)
	require.ErrorIs(t, err, limits.ErrAmountBelowMin, "PortfolioMarginMarginAccountBorrow must reject a zero amount")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.PortfolioMarginMarginAccountBorrow(t.Context(), currency.USDT, 0.001)
	require.NoError(t, err, "PortfolioMarginMarginAccountBorrow must not error")
	if mockTests && !e.HTTPRecording {
		exp := &PortfolioMarginTransactionResponse{
			TransactionID: 100000001,
		}
		assert.Equal(t, exp, result, "PortfolioMarginMarginAccountBorrow should decode every field")
		return
	}
	assert.NotZero(t, result.TransactionID, "PortfolioMarginMarginAccountBorrow should return a transaction ID")
}

func TestPortfolioMarginMarginAccountNewOneCancelsTheOtherOrder(t *testing.T) {
	t.Parallel()
	_, err := e.PortfolioMarginMarginAccountNewOneCancelsTheOtherOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "PortfolioMarginMarginAccountNewOneCancelsTheOtherOrder must reject a nil request")
	arg := &PortfolioMarginMarginOneCancelsTheOtherOrderRequest{ListClientOrderID: "JYVpp3F0f5CAG15DhtrqLp"}
	_, err = e.PortfolioMarginMarginAccountNewOneCancelsTheOtherOrder(t.Context(), arg)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "PortfolioMarginMarginAccountNewOneCancelsTheOtherOrder must reject an empty symbol")
	arg.Symbol = currency.NewBTCUSDT()
	_, err = e.PortfolioMarginMarginAccountNewOneCancelsTheOtherOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrSideIsInvalid, "PortfolioMarginMarginAccountNewOneCancelsTheOtherOrder must reject an invalid side")
	arg.Side = order.Sell
	_, err = e.PortfolioMarginMarginAccountNewOneCancelsTheOtherOrder(t.Context(), arg)
	require.ErrorIs(t, err, limits.ErrAmountBelowMin, "PortfolioMarginMarginAccountNewOneCancelsTheOtherOrder must reject a zero quantity")
	arg.Quantity, arg.StopPrice = 0.1, 60000
	_, err = e.PortfolioMarginMarginAccountNewOneCancelsTheOtherOrder(t.Context(), arg)
	require.ErrorIs(t, err, limits.ErrPriceBelowMin, "PortfolioMarginMarginAccountNewOneCancelsTheOtherOrder must reject a zero price")
	arg.Price, arg.StopPrice = 70000, 0
	_, err = e.PortfolioMarginMarginAccountNewOneCancelsTheOtherOrder(t.Context(), arg)
	require.ErrorIs(t, err, limits.ErrPriceBelowMin, "PortfolioMarginMarginAccountNewOneCancelsTheOtherOrder must reject a zero stop price")
	arg.StopPrice = 60000
	arg.StopLimitPrice = 59900
	_, err = e.PortfolioMarginMarginAccountNewOneCancelsTheOtherOrder(t.Context(), arg)
	require.ErrorIs(t, err, errStopLimitTimeInForceRequired, "PortfolioMarginMarginAccountNewOneCancelsTheOtherOrder must reject a stop limit price without a time in force")

	t.Run("negative values", func(t *testing.T) {
		t.Parallel()
		ex, sent := newExactRequestsExchange(t, exactRequest{"signed POST papi.test/papi/v1/margin/order/oco?limitIcebergQty=-0.01&price=70000&quantity=0.1&side=SELL&stopIcebergQty=-0.02&stopLimitPrice=-59900&stopLimitTimeInForce=GTC&stopPrice=60000&symbol=BTCUSDT", `{"code":-1100,"msg":"Illegal characters found in a parameter."}`})
		_, err := ex.PortfolioMarginMarginAccountNewOneCancelsTheOtherOrder(t.Context(), &PortfolioMarginMarginOneCancelsTheOtherOrderRequest{Symbol: currency.NewBTCUSDT(), Side: order.Sell, Quantity: 0.1, Price: 70000, StopPrice: 60000, LimitIcebergQuantity: -0.01, StopLimitPrice: -59900, StopIcebergQuantity: -0.02, StopLimitTimeInForce: "GTC"})
		assert.ErrorIs(t, err, errAPIResponse, "PortfolioMarginMarginAccountNewOneCancelsTheOtherOrder should return the refusal")
		assert.Equal(t, 1, sent(), "PortfolioMarginMarginAccountNewOneCancelsTheOtherOrder should send the values for Binance to refuse")
	})

	t.Run("without a stop limit price", func(t *testing.T) {
		t.Parallel()
		ex, sent := newExactRequestsExchange(t, exactRequest{"signed POST papi.test/papi/v1/margin/order/oco?price=70000&quantity=0.1&side=SELL&stopPrice=60000&symbol=BTCUSDT", `{"orderListId":1}`})
		result, err := ex.PortfolioMarginMarginAccountNewOneCancelsTheOtherOrder(t.Context(), &PortfolioMarginMarginOneCancelsTheOtherOrderRequest{Symbol: currency.NewBTCUSDT(), Side: order.Sell, Quantity: 0.1, Price: 70000, StopPrice: 60000})
		require.NoError(t, err, "PortfolioMarginMarginAccountNewOneCancelsTheOtherOrder must not require a time in force")
		assert.Equal(t, uint64(1), result.OrderListID, "PortfolioMarginMarginAccountNewOneCancelsTheOtherOrder should return the order list")
		assert.Equal(t, 1, sent(), "PortfolioMarginMarginAccountNewOneCancelsTheOtherOrder should place the order list")
	})

	t.Run("negative stop limit price without a time in force", func(t *testing.T) {
		t.Parallel()
		ex, _ := newExactRequestsExchange(t)
		_, err := ex.PortfolioMarginMarginAccountNewOneCancelsTheOtherOrder(t.Context(), &PortfolioMarginMarginOneCancelsTheOtherOrderRequest{Symbol: currency.NewBTCUSDT(), Side: order.Sell, Quantity: 0.1, Price: 70000, StopPrice: 60000, StopLimitPrice: -59900})
		assert.ErrorIs(t, err, errStopLimitTimeInForceRequired, "PortfolioMarginMarginAccountNewOneCancelsTheOtherOrder should require its time in force as for any other")
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	ensureTradablePairs(t)
	result, err := e.PortfolioMarginMarginAccountNewOneCancelsTheOtherOrder(t.Context(), &PortfolioMarginMarginOneCancelsTheOtherOrderRequest{
		Symbol:               marginTradablePair,
		ListClientOrderID:    "JYVpp3F0f5CAG15DhtrqLp",
		Side:                 order.Sell,
		Quantity:             0.1,
		LimitClientOrderID:   "Kk7sqHb9J6mJWTMDVW7Vos",
		Price:                70000,
		LimitIcebergQuantity: 0.01,
		StopClientOrderID:    "xTXKaGYd4bluPVp78IVRvl",
		StopPrice:            60000,
		StopLimitPrice:       59900,
		StopIcebergQuantity:  0.01,
		StopLimitTimeInForce: "GTC",
		NewOrderResponseType: "RESULT",
		SideEffectType:       "MARGIN_BUY",
	})
	require.NoError(t, err, "PortfolioMarginMarginAccountNewOneCancelsTheOtherOrder must not error")
	if mockTests && !e.HTTPRecording {
		exp := &PortfolioMarginNewMarginOneCancelsTheOtherOrderResponse{
			OrderListID:       1,
			ContingencyType:   "OCO",
			ListStatusType:    "EXEC_STARTED",
			ListOrderStatus:   "EXECUTING",
			ListClientOrderID: "JYVpp3F0f5CAG15DhtrqLp",
			TransactionTime:   types.Time(time.UnixMilli(1563417480525)),
			Symbol:            "BTCUSDT",
			Orders: []PortfolioMarginMarginOneCancelsTheOtherOrderLeg{
				{
					Symbol:        "BTCUSDT",
					OrderID:       2,
					ClientOrderID: "xTXKaGYd4bluPVp78IVRvl",
				},
				{
					Symbol:        "BTCUSDT",
					OrderID:       3,
					ClientOrderID: "Kk7sqHb9J6mJWTMDVW7Vos",
				},
			},
			MarginBuyBorrowAmount: 0.1,
			MarginBuyBorrowAsset:  currency.BTC,
			OrderReports: []PortfolioMarginNewMarginOneCancelsTheOtherOrderReport{
				{
					Symbol:                  "BTCUSDT",
					OrderID:                 2,
					OrderListID:             1,
					ClientOrderID:           "xTXKaGYd4bluPVp78IVRvl",
					TransactTime:            types.Time(time.UnixMilli(1563417480525)),
					Price:                   59900,
					OriginalQuantity:        0.1,
					ExecutedQuantity:        0.01,
					CumulativeQuoteQuantity: 599,
					Status:                  "PARTIALLY_FILLED",
					TimeInForce:             "GTC",
					Type:                    "STOP_LOSS_LIMIT",
					Side:                    "SELL",
					StopPrice:               60000,
				},
			},
		}
		assert.Equal(t, exp, result, "PortfolioMarginMarginAccountNewOneCancelsTheOtherOrder should decode every field")
		return
	}
	assert.NotZero(t, result.OrderListID, "PortfolioMarginMarginAccountNewOneCancelsTheOtherOrder should return an order list ID")
}

func TestPortfolioMarginMarginAccountRepay(t *testing.T) {
	t.Parallel()
	_, err := e.PortfolioMarginMarginAccountRepay(t.Context(), currency.EMPTYCODE, 0.001)
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "PortfolioMarginMarginAccountRepay must reject an empty asset")
	_, err = e.PortfolioMarginMarginAccountRepay(t.Context(), currency.USDT, 0)
	require.ErrorIs(t, err, limits.ErrAmountBelowMin, "PortfolioMarginMarginAccountRepay must reject a zero amount")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.PortfolioMarginMarginAccountRepay(t.Context(), currency.USDT, 0.001)
	require.NoError(t, err, "PortfolioMarginMarginAccountRepay must not error")
	if mockTests && !e.HTTPRecording {
		exp := &PortfolioMarginTransactionResponse{
			TransactionID: 100000002,
		}
		assert.Equal(t, exp, result, "PortfolioMarginMarginAccountRepay should decode every field")
		return
	}
	assert.NotZero(t, result.TransactionID, "PortfolioMarginMarginAccountRepay should return a transaction ID")
}

func TestPortfolioMarginMarginAccountBorrowRepay(t *testing.T) {
	t.Parallel()
	for _, route := range []struct {
		name          string
		path          string
		transactionID uint64
	}{
		{"borrow", "/papi/v1/marginLoan", 100000001},
		{"repay", "/papi/v1/repayLoan", 100000002},
	} {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				name   string
				ccy    currency.Code
				amount float64
				err    error
			}{
				{"empty asset", currency.EMPTYCODE, 0.001, currency.ErrCurrencyCodeEmpty},
				{"zero amount", currency.USDT, 0, limits.ErrAmountBelowMin},
				{"negative amount", currency.USDT, -0.001, limits.ErrAmountBelowMin},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					result, err := e.portfolioMarginMarginAccountBorrowRepay(t.Context(), route.path, tc.ccy, tc.amount)
					require.ErrorIs(t, err, tc.err, "portfolioMarginMarginAccountBorrowRepay must return the expected error")
					assert.Nil(t, result, "portfolioMarginMarginAccountBorrowRepay should return no transaction")
				})
			}
			for _, tc := range []struct {
				name   string
				ccy    currency.Code
				amount float64
				params url.Values
			}{
				{"USDT", currency.USDT, 0.001, url.Values{"asset": {"USDT"}, "amount": {"0.001"}}},
				{"lower-case asset", currency.NewCode("usdt"), 25, url.Values{"asset": {"USDT"}, "amount": {"25"}}},
				{"the smallest BTC amount", currency.BTC, 0.00000001, url.Values{"asset": {"BTC"}, "amount": {"0.00000001"}}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					ex, sent := newSupplementaryRequestExchange(t, supplementaryRequest{exchange.RestFuturesSupplementary, http.MethodPost, route.path, tc.params, portfolioMarginMarginAccountLoanAndRepayRate, `{"tranId":100000001}`})
					result, err := ex.portfolioMarginMarginAccountBorrowRepay(t.Context(), route.path, tc.ccy, tc.amount)
					require.NoError(t, err, "portfolioMarginMarginAccountBorrowRepay must not error")
					assert.Equal(t, &PortfolioMarginTransactionResponse{TransactionID: 100000001}, result, "portfolioMarginMarginAccountBorrowRepay should decode the transaction")
					assert.Equal(t, 1, sent(), "portfolioMarginMarginAccountBorrowRepay should send one request")
				})
			}
			t.Run("mocked or live", func(t *testing.T) {
				t.Parallel()
				sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
				result, err := e.portfolioMarginMarginAccountBorrowRepay(t.Context(), route.path, currency.USDT, 0.001)
				require.NoError(t, err, "portfolioMarginMarginAccountBorrowRepay must not error")
				if mockTests && !e.HTTPRecording {
					assert.Equal(t, &PortfolioMarginTransactionResponse{TransactionID: route.transactionID}, result, "portfolioMarginMarginAccountBorrowRepay should decode every field")
					return
				}
				assert.NotZero(t, result.TransactionID, "portfolioMarginMarginAccountBorrowRepay should return a transaction ID")
			})
		})
	}
}

func TestGetPortfolioMarginMarginAccountTradeList(t *testing.T) {
	t.Parallel()
	_, err := e.GetPortfolioMarginMarginAccountTradeList(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetPortfolioMarginMarginAccountTradeList must reject a nil request")
	_, err = e.GetPortfolioMarginMarginAccountTradeList(t.Context(), &PortfolioMarginMarginTradeListRequest{})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetPortfolioMarginMarginAccountTradeList must reject an empty symbol")
	startTime, endTime := getTime()
	_, err = e.GetPortfolioMarginMarginAccountTradeList(t.Context(), &PortfolioMarginMarginTradeListRequest{Symbol: currency.NewBTCUSDT(), StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetPortfolioMarginMarginAccountTradeList must reject a start time after the end time")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ensureTradablePairs(t)
	result, err := e.GetPortfolioMarginMarginAccountTradeList(t.Context(), &PortfolioMarginMarginTradeListRequest{Symbol: marginTradablePair, OrderID: 39324, StartTime: startTime, EndTime: endTime, FromID: 1, Limit: 10})
	require.NoError(t, err, "GetPortfolioMarginMarginAccountTradeList must not error")
	if mockTests && !e.HTTPRecording {
		exp := []PortfolioMarginMarginTradeResponse{
			{
				Commission:      0.00006,
				CommissionAsset: currency.BTC,
				ID:              34,
				IsBestMatch:     true,
				IsBuyer:         true,
				IsMaker:         true,
				OrderID:         39324,
				Price:           62000.5,
				Quantity:        0.003,
				Symbol:          "BTCUSDT",
				Time:            types.Time(time.Unix(1744110000, 0)),
			},
		}
		assert.Equal(t, exp, result, "GetPortfolioMarginMarginAccountTradeList should decode every field")
		return
	}
	assert.NotNil(t, result, "GetPortfolioMarginMarginAccountTradeList should return trades")
}

func TestGetAllPortfolioMarginCoinMarginedOrders(t *testing.T) {
	t.Parallel()
	_, err := e.GetAllPortfolioMarginCoinMarginedOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetAllPortfolioMarginCoinMarginedOrders must reject a nil request")
	_, err = e.GetAllPortfolioMarginCoinMarginedOrders(t.Context(), &PortfolioMarginCoinMarginedOrdersRequest{Limit: 20})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetAllPortfolioMarginCoinMarginedOrders must reject a request without a symbol or pair")
	startTime, endTime := getTime()
	_, err = e.GetAllPortfolioMarginCoinMarginedOrders(t.Context(), &PortfolioMarginCoinMarginedOrdersRequest{Pair: currency.NewCode("BTCUSD"), StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetAllPortfolioMarginCoinMarginedOrders must reject a start time after the end time")

	testRequestFields(t, exactRequest{"signed GET papi.test/papi/v1/cm/allOrders?limit=20&orderId=1234&symbol=BTCUSD_PERP", "[]"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.GetAllPortfolioMarginCoinMarginedOrders(ctx, &PortfolioMarginCoinMarginedOrdersRequest{Symbol: testCoinMarginedFuturesPair, OrderID: 1234, Limit: 20})
	})
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ensureTradablePairs(t)
	result, err := e.GetAllPortfolioMarginCoinMarginedOrders(t.Context(), &PortfolioMarginCoinMarginedOrdersRequest{Symbol: coinmTradablePair, Pair: currency.NewCode("BTCUSD"), StartTime: startTime, EndTime: endTime, Limit: 20})
	require.NoError(t, err, "GetAllPortfolioMarginCoinMarginedOrders must not error")
	if mockTests && !e.HTTPRecording {
		exp := []PortfolioMarginCoinMarginedOrderDetailResponse{
			{
				AveragePrice:     9500.5,
				ClientOrderID:    "abc",
				CumulativeBase:   0.01052576,
				ExecutedQuantity: 1,
				OrderID:          1234,
				OriginalQuantity: 2,
				OriginalType:     "LIMIT",
				Price:            9500.5,
				ReduceOnly:       true,
				Side:             "BUY",
				Status:           "PARTIALLY_FILLED",
				Symbol:           "BTCUSD_PERP",
				Pair:             "BTCUSD",
				PositionSide:     "BOTH",
				Time:             types.Time(time.UnixMilli(1579276756075)),
				TimeInForce:      "GTC",
				Type:             "LIMIT",
				UpdateTime:       types.Time(time.UnixMilli(1579276756075)),
			},
		}
		assert.Equal(t, exp, result, "GetAllPortfolioMarginCoinMarginedOrders should decode every field")
		return
	}
	assert.NotNil(t, result, "GetAllPortfolioMarginCoinMarginedOrders should return orders")
}

func TestGetAllPortfolioMarginCoinMarginedOpenOrders(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ensureTradablePairs(t)
	result, err := e.GetAllPortfolioMarginCoinMarginedOpenOrders(t.Context(), coinmTradablePair, currency.NewCode("BTCUSD"))
	require.NoError(t, err, "GetAllPortfolioMarginCoinMarginedOpenOrders must not error")
	if mockTests && !e.HTTPRecording {
		exp := []PortfolioMarginCoinMarginedOrderDetailResponse{
			{
				AveragePrice:     9500.5,
				ClientOrderID:    "abc",
				CumulativeBase:   0.01052576,
				ExecutedQuantity: 1,
				OrderID:          1234,
				OriginalQuantity: 2,
				OriginalType:     "LIMIT",
				Price:            9500.5,
				ReduceOnly:       true,
				Side:             "BUY",
				Status:           "PARTIALLY_FILLED",
				Symbol:           "BTCUSD_PERP",
				Pair:             "BTCUSD",
				PositionSide:     "BOTH",
				Time:             types.Time(time.UnixMilli(1579276756075)),
				TimeInForce:      "GTC",
				Type:             "LIMIT",
				UpdateTime:       types.Time(time.UnixMilli(1579276756075)),
			},
		}
		assert.Equal(t, exp, result, "GetAllPortfolioMarginCoinMarginedOpenOrders should decode every field")
		return
	}
	assert.NotNil(t, result, "GetAllPortfolioMarginCoinMarginedOpenOrders should return orders")
}

func TestGetAllPortfolioMarginUSDTMarginedOpenOrders(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ensureTradablePairs(t)
	result, err := e.GetAllPortfolioMarginUSDTMarginedOpenOrders(t.Context(), usdtmTradablePair)
	require.NoError(t, err, "GetAllPortfolioMarginUSDTMarginedOpenOrders must not error")
	if mockTests && !e.HTTPRecording {
		exp := []PortfolioMarginUSDTMarginedOrderDetailResponse{
			{
				AveragePrice:            62000.5,
				ClientOrderID:           "abc",
				CumulativeQuote:         620.005,
				ExecutedQuantity:        0.01,
				OrderID:                 1234,
				OriginalQuantity:        0.02,
				OriginalType:            "LIMIT",
				Price:                   62000.5,
				ReduceOnly:              true,
				Side:                    "BUY",
				PositionSide:            "BOTH",
				Status:                  "PARTIALLY_FILLED",
				Symbol:                  "BTCUSDT",
				Time:                    types.Time(time.UnixMilli(1579276756075)),
				TimeInForce:             "GTD",
				Type:                    "LIMIT",
				UpdateTime:              types.Time(time.UnixMilli(1579276756075)),
				SelfTradePreventionMode: "EXPIRE_MAKER",
				GoodTillDate:            types.Time(time.Unix(1693207680, 0)),
				PriceMatch:              "QUEUE",
			},
		}
		assert.Equal(t, exp, result, "GetAllPortfolioMarginUSDTMarginedOpenOrders should decode every field")
		return
	}
	assert.NotNil(t, result, "GetAllPortfolioMarginUSDTMarginedOpenOrders should return orders")
}

func TestGetAllPortfolioMarginMarginAccountOrders(t *testing.T) {
	t.Parallel()
	_, err := e.GetAllPortfolioMarginMarginAccountOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetAllPortfolioMarginMarginAccountOrders must reject a nil request")
	_, err = e.GetAllPortfolioMarginMarginAccountOrders(t.Context(), &PortfolioMarginMarginOrdersRequest{Limit: 10})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetAllPortfolioMarginMarginAccountOrders must reject an empty symbol")
	startTime, endTime := getTime()
	_, err = e.GetAllPortfolioMarginMarginAccountOrders(t.Context(), &PortfolioMarginMarginOrdersRequest{Symbol: currency.NewBTCUSDT(), StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetAllPortfolioMarginMarginAccountOrders must reject a start time after the end time")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ensureTradablePairs(t)
	result, err := e.GetAllPortfolioMarginMarginAccountOrders(t.Context(), &PortfolioMarginMarginOrdersRequest{Symbol: marginTradablePair, OrderID: 1234, StartTime: startTime, EndTime: endTime, Limit: 10})
	require.NoError(t, err, "GetAllPortfolioMarginMarginAccountOrders must not error")
	if mockTests && !e.HTTPRecording {
		exp := []PortfolioMarginMarginOrderResponse{
			{
				ClientOrderID:           "ZwfQzuDIGpceVhKW5DvCmO",
				CumulativeQuoteQuantity: 1500.5,
				ExecutedQuantity:        0.025,
				IcebergQuantity:         0.01,
				IsWorking:               true,
				OrderID:                 12434,
				OriginalQuantity:        0.3,
				Price:                   60020,
				Side:                    "SELL",
				Status:                  "PARTIALLY_FILLED",
				StopPrice:               60000,
				Symbol:                  "BTCUSDT",
				Time:                    types.Time(time.UnixMilli(1562133008725)),
				TimeInForce:             "GTC",
				Type:                    "STOP_LOSS_LIMIT",
				UpdateTime:              types.Time(time.UnixMilli(1562133008725)),
				AccountID:               152950866,
				SelfTradePreventionMode: "EXPIRE_TAKER",
				PreventedMatchID:        1,
				PreventedQuantity:       0.002,
			},
		}
		assert.Equal(t, exp, result, "GetAllPortfolioMarginMarginAccountOrders should decode every field")
		return
	}
	assert.NotNil(t, result, "GetAllPortfolioMarginMarginAccountOrders should return orders")
}

func TestGetAllPortfolioMarginUSDTMarginedOrders(t *testing.T) {
	t.Parallel()
	_, err := e.GetAllPortfolioMarginUSDTMarginedOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetAllPortfolioMarginUSDTMarginedOrders must reject a nil request")
	_, err = e.GetAllPortfolioMarginUSDTMarginedOrders(t.Context(), &PortfolioMarginUSDTMarginedOrdersRequest{Limit: 100})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetAllPortfolioMarginUSDTMarginedOrders must reject an empty symbol")
	startTime, endTime := getTime()
	_, err = e.GetAllPortfolioMarginUSDTMarginedOrders(t.Context(), &PortfolioMarginUSDTMarginedOrdersRequest{Symbol: currency.NewBTCUSDT(), StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetAllPortfolioMarginUSDTMarginedOrders must reject a start time after the end time")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ensureTradablePairs(t)
	result, err := e.GetAllPortfolioMarginUSDTMarginedOrders(t.Context(), &PortfolioMarginUSDTMarginedOrdersRequest{Symbol: usdtmTradablePair, OrderID: 1, StartTime: startTime, EndTime: endTime, Limit: 100})
	require.NoError(t, err, "GetAllPortfolioMarginUSDTMarginedOrders must not error")
	if mockTests && !e.HTTPRecording {
		exp := []PortfolioMarginUSDTMarginedOrderDetailResponse{
			{
				AveragePrice:            62000.5,
				ClientOrderID:           "abc",
				CumulativeQuote:         620.005,
				ExecutedQuantity:        0.01,
				OrderID:                 1234,
				OriginalQuantity:        0.02,
				OriginalType:            "LIMIT",
				Price:                   62000.5,
				ReduceOnly:              true,
				Side:                    "BUY",
				PositionSide:            "BOTH",
				Status:                  "PARTIALLY_FILLED",
				Symbol:                  "BTCUSDT",
				Time:                    types.Time(time.UnixMilli(1579276756075)),
				TimeInForce:             "GTD",
				Type:                    "LIMIT",
				UpdateTime:              types.Time(time.UnixMilli(1579276756075)),
				SelfTradePreventionMode: "EXPIRE_MAKER",
				GoodTillDate:            types.Time(time.Unix(1693207680, 0)),
				PriceMatch:              "QUEUE",
			},
		}
		assert.Equal(t, exp, result, "GetAllPortfolioMarginUSDTMarginedOrders should decode every field")
		return
	}
	assert.NotNil(t, result, "GetAllPortfolioMarginUSDTMarginedOrders should return orders")
}

func TestPortfolioMarginOrdersParams(t *testing.T) {
	t.Parallel()
	startTime, endTime := time.UnixMilli(1744103854944), time.UnixMilli(1744190254944)
	for _, tc := range []struct {
		name       string
		symbol     currency.Pair
		a          asset.Item
		orderID    uint64
		start, end time.Time
		limit      uint64
		exp        url.Values
		err        error
	}{
		{name: "empty symbol", a: asset.Margin, limit: 10, err: currency.ErrCurrencyPairEmpty},
		{name: "start after end", symbol: currency.NewBTCUSDT(), a: asset.Margin, start: endTime, end: startTime, err: common.ErrStartAfterEnd},
		{name: "asset without a pair format", symbol: currency.NewBTCUSDT(), a: asset.Futures, err: currency.ErrAssetNotFound},
		{name: "margin symbol alone", symbol: currency.NewBTCUSDT(), a: asset.Margin, exp: url.Values{"symbol": {"BTCUSDT"}}},
		{
			name: "margin every parameter", symbol: currency.NewBTCUSDT(), a: asset.Margin, orderID: 1234, start: startTime, end: endTime, limit: 10,
			exp: url.Values{"symbol": {"BTCUSDT"}, "orderId": {"1234"}, "startTime": {"1744103854944"}, "endTime": {"1744190254944"}, "limit": {"10"}},
		},
		{
			name: "USDⓈ-M delivery contract from an order ID", symbol: currency.NewPair(currency.NewCode("BTCUSDT"), currency.NewCode("261225")), a: asset.USDTMarginedFutures, orderID: 1234,
			exp: url.Values{"symbol": {"BTCUSDT_261225"}, "orderId": {"1234"}},
		},
		{name: "USDⓈ-M limit alone", symbol: currency.NewBTCUSDT(), a: asset.USDTMarginedFutures, limit: 10, exp: url.Values{"symbol": {"BTCUSDT"}, "limit": {"10"}}},
		{name: "USDⓈ-M from the first order ID", symbol: currency.NewBTCUSDT(), a: asset.USDTMarginedFutures, orderID: 1, exp: url.Values{"symbol": {"BTCUSDT"}, "orderId": {"1"}}},
		{name: "USDⓈ-M limit of one", symbol: currency.NewBTCUSDT(), a: asset.USDTMarginedFutures, limit: 1, exp: url.Values{"symbol": {"BTCUSDT"}, "limit": {"1"}}},
		{name: "USDⓈ-M start time alone", symbol: currency.NewBTCUSDT(), a: asset.USDTMarginedFutures, start: startTime, exp: url.Values{"symbol": {"BTCUSDT"}, "startTime": {"1744103854944"}}},
		{name: "USDⓈ-M end time alone", symbol: currency.NewBTCUSDT(), a: asset.USDTMarginedFutures, end: endTime, exp: url.Values{"symbol": {"BTCUSDT"}, "endTime": {"1744190254944"}}},
		{name: "USDⓈ-M from an order ID above 32 bits", symbol: currency.NewBTCUSDT(), a: asset.USDTMarginedFutures, orderID: 6071832819, exp: url.Values{"symbol": {"BTCUSDT"}, "orderId": {"6071832819"}}},
		{name: "USDⓈ-M limit of 500", symbol: currency.NewBTCUSDT(), a: asset.USDTMarginedFutures, limit: 500, exp: url.Values{"symbol": {"BTCUSDT"}, "limit": {"500"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params, err := e.portfolioMarginOrdersParams(tc.symbol, tc.a, tc.orderID, tc.start, tc.end, tc.limit)
			require.ErrorIs(t, err, tc.err, "portfolioMarginOrdersParams must return the expected error")
			assert.Equal(t, tc.exp, params, "portfolioMarginOrdersParams should return the expected parameters")
		})
	}
}

func TestGetPortfolioMarginCoinMarginedOpenOrder(t *testing.T) {
	t.Parallel()
	_, err := e.GetPortfolioMarginCoinMarginedOpenOrder(t.Context(), currency.EMPTYPAIR, 1234, "")
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetPortfolioMarginCoinMarginedOpenOrder must reject an empty symbol")
	_, err = e.GetPortfolioMarginCoinMarginedOpenOrder(t.Context(), currency.NewPairWithDelimiter("BTCUSD", "PERP", currency.UnderscoreDelimiter), 0, "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "GetPortfolioMarginCoinMarginedOpenOrder must reject a request without an order ID")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ensureTradablePairs(t)
	result, err := e.GetPortfolioMarginCoinMarginedOpenOrder(t.Context(), coinmTradablePair, 1234, "")
	require.NoError(t, err, "GetPortfolioMarginCoinMarginedOpenOrder must not error")
	if mockTests && !e.HTTPRecording {
		exp := []PortfolioMarginCoinMarginedOrderDetailResponse{
			{
				AveragePrice:     9500.5,
				ClientOrderID:    "abc",
				CumulativeBase:   0.01052576,
				ExecutedQuantity: 1,
				OrderID:          1234,
				OriginalQuantity: 2,
				OriginalType:     "LIMIT",
				Price:            9500.5,
				ReduceOnly:       true,
				Side:             "BUY",
				Status:           "PARTIALLY_FILLED",
				Symbol:           "BTCUSD_PERP",
				Pair:             "BTCUSD",
				PositionSide:     "BOTH",
				Time:             types.Time(time.UnixMilli(1579276756075)),
				TimeInForce:      "GTC",
				Type:             "LIMIT",
				UpdateTime:       types.Time(time.UnixMilli(1579276756075)),
			},
		}
		assert.Equal(t, exp, result, "GetPortfolioMarginCoinMarginedOpenOrder should decode every field")
		return
	}
	assert.NotEmpty(t, result, "GetPortfolioMarginCoinMarginedOpenOrder should return the order")
}

func TestGetPortfolioMarginCurrentMarginOpenOrders(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ensureTradablePairs(t)
	result, err := e.GetPortfolioMarginCurrentMarginOpenOrders(t.Context(), marginTradablePair)
	require.NoError(t, err, "GetPortfolioMarginCurrentMarginOpenOrders must not error")
	if mockTests && !e.HTTPRecording {
		exp := []PortfolioMarginMarginOrderResponse{
			{
				ClientOrderID:           "ZwfQzuDIGpceVhKW5DvCmO",
				CumulativeQuoteQuantity: 1500.5,
				ExecutedQuantity:        0.025,
				IcebergQuantity:         0.01,
				IsWorking:               true,
				OrderID:                 12434,
				OriginalQuantity:        0.3,
				Price:                   60020,
				Side:                    "SELL",
				Status:                  "PARTIALLY_FILLED",
				StopPrice:               60000,
				Symbol:                  "BTCUSDT",
				Time:                    types.Time(time.UnixMilli(1562133008725)),
				TimeInForce:             "GTC",
				Type:                    "STOP_LOSS_LIMIT",
				UpdateTime:              types.Time(time.UnixMilli(1562133008725)),
				AccountID:               152950866,
				SelfTradePreventionMode: "EXPIRE_TAKER",
				PreventedMatchID:        1,
				PreventedQuantity:       0.002,
			},
		}
		assert.Equal(t, exp, result, "GetPortfolioMarginCurrentMarginOpenOrders should decode every field")
		return
	}
	assert.NotNil(t, result, "GetPortfolioMarginCurrentMarginOpenOrders should return orders")
}

func TestGetPortfolioMarginUSDTMarginedOpenOrder(t *testing.T) {
	t.Parallel()
	_, err := e.GetPortfolioMarginUSDTMarginedOpenOrder(t.Context(), currency.EMPTYPAIR, 1234, "")
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetPortfolioMarginUSDTMarginedOpenOrder must reject an empty symbol")
	_, err = e.GetPortfolioMarginUSDTMarginedOpenOrder(t.Context(), currency.NewBTCUSDT(), 0, "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "GetPortfolioMarginUSDTMarginedOpenOrder must reject a request without an order ID")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ensureTradablePairs(t)
	result, err := e.GetPortfolioMarginUSDTMarginedOpenOrder(t.Context(), usdtmTradablePair, 1234, "")
	require.NoError(t, err, "GetPortfolioMarginUSDTMarginedOpenOrder must not error")
	if mockTests && !e.HTTPRecording {
		exp := &PortfolioMarginUSDTMarginedOrderDetailResponse{
			AveragePrice:            62000.5,
			ClientOrderID:           "abc",
			CumulativeQuote:         620.005,
			ExecutedQuantity:        0.01,
			OrderID:                 1234,
			OriginalQuantity:        0.02,
			OriginalType:            "LIMIT",
			Price:                   62000.5,
			ReduceOnly:              true,
			Side:                    "BUY",
			PositionSide:            "BOTH",
			Status:                  "PARTIALLY_FILLED",
			Symbol:                  "BTCUSDT",
			Time:                    types.Time(time.UnixMilli(1579276756075)),
			TimeInForce:             "GTD",
			Type:                    "LIMIT",
			UpdateTime:              types.Time(time.UnixMilli(1579276756075)),
			SelfTradePreventionMode: "EXPIRE_MAKER",
			GoodTillDate:            types.Time(time.Unix(1693207680, 0)),
			PriceMatch:              "QUEUE",
		}
		assert.Equal(t, exp, result, "GetPortfolioMarginUSDTMarginedOpenOrder should decode every field")
		return
	}
	assert.NotZero(t, result.OrderID, "GetPortfolioMarginUSDTMarginedOpenOrder should return the order ID")
}

func TestGetPortfolioMarginMarginAccountAllOneCancelsTheOtherOrders(t *testing.T) {
	t.Parallel()
	_, err := e.GetPortfolioMarginMarginAccountAllOneCancelsTheOtherOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetPortfolioMarginMarginAccountAllOneCancelsTheOtherOrders must reject a nil request")
	startTime, endTime := getTime()
	_, err = e.GetPortfolioMarginMarginAccountAllOneCancelsTheOtherOrders(t.Context(), &PortfolioMarginMarginAllOneCancelsTheOtherOrdersRequest{StartTime: endTime, EndTime: startTime, FromID: 1, Limit: 100})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetPortfolioMarginMarginAccountAllOneCancelsTheOtherOrders must reject a start time after the end time")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetPortfolioMarginMarginAccountAllOneCancelsTheOtherOrders(t.Context(), &PortfolioMarginMarginAllOneCancelsTheOtherOrdersRequest{StartTime: startTime, EndTime: endTime, FromID: 1, Limit: 100})
	require.NoError(t, err, "GetPortfolioMarginMarginAccountAllOneCancelsTheOtherOrders must not error")
	if mockTests && !e.HTTPRecording {
		exp := []PortfolioMarginMarginOneCancelsTheOtherOrderResponse{
			{
				OrderListID:       27,
				ContingencyType:   "OCO",
				ListStatusType:    "EXEC_STARTED",
				ListOrderStatus:   "EXECUTING",
				ListClientOrderID: "h2USkA5YQpaXHPIrkd96xE",
				TransactionTime:   types.Time(time.UnixMilli(1565245656253)),
				Symbol:            "BTCUSDT",
				Orders: []PortfolioMarginMarginOneCancelsTheOtherOrderLeg{
					{
						Symbol:        "BTCUSDT",
						OrderID:       4,
						ClientOrderID: "qD1gy3kc3Gx0rihm9Y3xwS",
					},
					{
						Symbol:        "BTCUSDT",
						OrderID:       5,
						ClientOrderID: "ARzZ9I00CPM8i3NhmU9Ega",
					},
				},
			},
		}
		assert.Equal(t, exp, result, "GetPortfolioMarginMarginAccountAllOneCancelsTheOtherOrders should decode every field")
		return
	}
	assert.NotNil(t, result, "GetPortfolioMarginMarginAccountAllOneCancelsTheOtherOrders should return order lists")
}

func TestGetPortfolioMarginMarginAccountsOpenOneCancelsTheOtherOrders(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetPortfolioMarginMarginAccountsOpenOneCancelsTheOtherOrders(t.Context())
	require.NoError(t, err, "GetPortfolioMarginMarginAccountsOpenOneCancelsTheOtherOrders must not error")
	if mockTests && !e.HTTPRecording {
		exp := []PortfolioMarginMarginOneCancelsTheOtherOrderResponse{
			{
				OrderListID:       31,
				ContingencyType:   "OCO",
				ListStatusType:    "EXEC_STARTED",
				ListOrderStatus:   "EXECUTING",
				ListClientOrderID: "h2USkA5YQpaXHPIrkd96xE",
				TransactionTime:   types.Time(time.UnixMilli(1565245656253)),
				Symbol:            "BTCUSDT",
				Orders: []PortfolioMarginMarginOneCancelsTheOtherOrderLeg{
					{
						Symbol:        "BTCUSDT",
						OrderID:       4,
						ClientOrderID: "qD1gy3kc3Gx0rihm9Y3xwS",
					},
					{
						Symbol:        "BTCUSDT",
						OrderID:       5,
						ClientOrderID: "ARzZ9I00CPM8i3NhmU9Ega",
					},
				},
			},
		}
		assert.Equal(t, exp, result, "GetPortfolioMarginMarginAccountsOpenOneCancelsTheOtherOrders should decode every field")
		return
	}
	assert.NotNil(t, result, "GetPortfolioMarginMarginAccountsOpenOneCancelsTheOtherOrders should return order lists")
}

func TestGetUsersPortfolioMarginCoinMarginedForceOrders(t *testing.T) {
	t.Parallel()
	_, err := e.GetUsersPortfolioMarginCoinMarginedForceOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetUsersPortfolioMarginCoinMarginedForceOrders must reject a nil request")
	startTime, endTime := getTime()
	_, err = e.GetUsersPortfolioMarginCoinMarginedForceOrders(t.Context(), &PortfolioMarginForceOrdersRequest{StartTime: endTime, EndTime: startTime, Limit: 10})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetUsersPortfolioMarginCoinMarginedForceOrders must reject a start time after the end time")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ensureTradablePairs(t)
	result, err := e.GetUsersPortfolioMarginCoinMarginedForceOrders(t.Context(), &PortfolioMarginForceOrdersRequest{Symbol: coinmTradablePair, AutoCloseType: "ADL", StartTime: startTime, EndTime: endTime, Limit: 10})
	require.NoError(t, err, "GetUsersPortfolioMarginCoinMarginedForceOrders must not error")
	if mockTests && !e.HTTPRecording {
		exp := []PortfolioMarginCoinMarginedForceOrderResponse{
			{
				OrderID:          165123080,
				Symbol:           "BTCUSD_PERP",
				Pair:             "BTCUSD",
				Status:           "FILLED",
				ClientOrderID:    "adl_autoclose",
				Price:            11326.9,
				AveragePrice:     11326.9,
				OriginalQuantity: 1,
				ExecutedQuantity: 1,
				CumulativeBase:   0.00882854,
				TimeInForce:      "IOC",
				Type:             "LIMIT",
				ReduceOnly:       true,
				Side:             "SELL",
				PositionSide:     "BOTH",
				OriginalType:     "LIMIT",
				Time:             types.Time(time.UnixMilli(1596542005019)),
				UpdateTime:       types.Time(time.UnixMilli(1596542005050)),
			},
		}
		assert.Equal(t, exp, result, "GetUsersPortfolioMarginCoinMarginedForceOrders should decode every field")
		return
	}
	assert.NotNil(t, result, "GetUsersPortfolioMarginCoinMarginedForceOrders should return orders")
}

func TestGetUsersPortfolioMarginMarginForceOrders(t *testing.T) {
	t.Parallel()
	_, err := e.GetUsersPortfolioMarginMarginForceOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetUsersPortfolioMarginMarginForceOrders must reject a nil request")
	startTime, endTime := getTime()
	_, err = e.GetUsersPortfolioMarginMarginForceOrders(t.Context(), &PortfolioMarginMarginForceOrdersRequest{StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetUsersPortfolioMarginMarginForceOrders must reject a start time after the end time")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetUsersPortfolioMarginMarginForceOrders(t.Context(), &PortfolioMarginMarginForceOrdersRequest{StartTime: startTime, EndTime: endTime, Current: 1, Size: 5})
	require.NoError(t, err, "GetUsersPortfolioMarginMarginForceOrders must not error")
	if mockTests && !e.HTTPRecording {
		exp := &PortfolioMarginMarginForceOrderResponse{
			Rows: []PortfolioMarginMarginForceOrder{
				{
					AveragePrice:     0.00388359,
					ExecutedQuantity: 31.39,
					OrderID:          180015097,
					Price:            0.0038811,
					Quantity:         31.39,
					Side:             "SELL",
					Symbol:           "BNBBTC",
					TimeInForce:      "GTC",
					UpdatedTime:      types.Time(time.UnixMilli(1558941374745)),
				},
			},
			Total: 1,
		}
		assert.Equal(t, exp, result, "GetUsersPortfolioMarginMarginForceOrders should decode every field")
		return
	}
	assert.NotNil(t, result, "GetUsersPortfolioMarginMarginForceOrders should return orders")
}

func TestGetUsersPortfolioMarginUSDTMarginedForceOrders(t *testing.T) {
	t.Parallel()
	_, err := e.GetUsersPortfolioMarginUSDTMarginedForceOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetUsersPortfolioMarginUSDTMarginedForceOrders must reject a nil request")
	startTime, endTime := getTime()
	_, err = e.GetUsersPortfolioMarginUSDTMarginedForceOrders(t.Context(), &PortfolioMarginForceOrdersRequest{StartTime: endTime, EndTime: startTime, Limit: 10})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetUsersPortfolioMarginUSDTMarginedForceOrders must reject a start time after the end time")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ensureTradablePairs(t)
	result, err := e.GetUsersPortfolioMarginUSDTMarginedForceOrders(t.Context(), &PortfolioMarginForceOrdersRequest{Symbol: usdtmTradablePair, AutoCloseType: "LIQUIDATION", StartTime: startTime, EndTime: endTime, Limit: 10})
	require.NoError(t, err, "GetUsersPortfolioMarginUSDTMarginedForceOrders must not error")
	if mockTests && !e.HTTPRecording {
		exp := []PortfolioMarginUSDTMarginedForceOrderResponse{
			{
				OrderID:          6071832819,
				Symbol:           "BTCUSDT",
				Status:           "FILLED",
				ClientOrderID:    "autoclose-1596107620040000020",
				Price:            10871.09,
				AveragePrice:     10913.21,
				OriginalQuantity: 0.001,
				ExecutedQuantity: 0.001,
				CumulativeQuote:  10.91321,
				TimeInForce:      "IOC",
				Type:             "LIMIT",
				ReduceOnly:       true,
				Side:             "SELL",
				PositionSide:     "BOTH",
				OriginalType:     "LIMIT",
				Time:             types.Time(time.UnixMilli(1596107620044)),
				UpdateTime:       types.Time(time.UnixMilli(1596107620087)),
			},
		}
		assert.Equal(t, exp, result, "GetUsersPortfolioMarginUSDTMarginedForceOrders should decode every field")
		return
	}
	assert.NotNil(t, result, "GetUsersPortfolioMarginUSDTMarginedForceOrders should return orders")
}

func TestPortfolioMarginForceOrdersParams(t *testing.T) {
	t.Parallel()
	startTime, endTime := time.UnixMilli(1744103854944), time.UnixMilli(1744190254944)
	cmWith, cmWithout := portfolioMarginGetUserCoinMarginedForceOrdersWithSymbolRate, portfolioMarginGetUserCoinMarginedForceOrdersWithoutSymbolRate
	umWith, umWithout := portfolioMarginGetUserUSDTMarginedForceOrdersWithSymbolRate, portfolioMarginGetUserUSDTMarginedForceOrdersWithoutSymbolRate
	for _, tc := range []struct {
		name                      string
		arg                       *PortfolioMarginForceOrdersRequest
		a                         asset.Item
		withSymbol, withoutSymbol request.EndpointLimit
		exp                       url.Values
		expLimit                  request.EndpointLimit
		err                       error
	}{
		{name: "nil request", a: asset.CoinMarginedFutures, withSymbol: cmWith, withoutSymbol: cmWithout, err: common.ErrNilPointer},
		{name: "start after end", arg: &PortfolioMarginForceOrdersRequest{StartTime: endTime, EndTime: startTime, Limit: 10}, a: asset.CoinMarginedFutures, withSymbol: cmWith, withoutSymbol: cmWithout, err: common.ErrStartAfterEnd},
		{name: "asset without a pair format", arg: &PortfolioMarginForceOrdersRequest{Symbol: currency.NewBTCUSDT()}, a: asset.Futures, withSymbol: umWith, withoutSymbol: umWithout, err: currency.ErrAssetNotFound},
		{name: "COIN-M every symbol", arg: &PortfolioMarginForceOrdersRequest{}, a: asset.CoinMarginedFutures, withSymbol: cmWith, withoutSymbol: cmWithout, exp: url.Values{}, expLimit: cmWithout},
		{
			name: "COIN-M symbol with every parameter",
			arg:  &PortfolioMarginForceOrdersRequest{Symbol: currency.NewPairWithDelimiter("BTCUSD", "PERP", currency.UnderscoreDelimiter), AutoCloseType: AutoCloseTypeAutoDeleveraging, StartTime: startTime, EndTime: endTime, Limit: 10},
			a:    asset.CoinMarginedFutures, withSymbol: cmWith, withoutSymbol: cmWithout,
			exp:      url.Values{"symbol": {"BTCUSD_PERP"}, "autoCloseType": {"ADL"}, "startTime": {"1744103854944"}, "endTime": {"1744190254944"}, "limit": {"10"}},
			expLimit: cmWith,
		},
		{
			name: "USDⓈ-M every symbol's liquidations", arg: &PortfolioMarginForceOrdersRequest{AutoCloseType: AutoCloseTypeLiquidation}, a: asset.USDTMarginedFutures, withSymbol: umWith, withoutSymbol: umWithout,
			exp: url.Values{"autoCloseType": {"LIQUIDATION"}}, expLimit: umWithout,
		},
		{
			name: "USDⓈ-M delivery contract", arg: &PortfolioMarginForceOrdersRequest{Symbol: currency.NewPair(currency.NewCode("BTCUSDT"), currency.NewCode("261225"))}, a: asset.USDTMarginedFutures, withSymbol: umWith, withoutSymbol: umWithout,
			exp: url.Values{"symbol": {"BTCUSDT_261225"}}, expLimit: umWith,
		},
		{name: "USDⓈ-M limit alone", arg: &PortfolioMarginForceOrdersRequest{Limit: 10}, a: asset.USDTMarginedFutures, withSymbol: umWith, withoutSymbol: umWithout, exp: url.Values{"limit": {"10"}}, expLimit: umWithout},
		{name: "USDⓈ-M limit of one", arg: &PortfolioMarginForceOrdersRequest{Limit: 1}, a: asset.USDTMarginedFutures, withSymbol: umWith, withoutSymbol: umWithout, exp: url.Values{"limit": {"1"}}, expLimit: umWithout},
		{name: "USDⓈ-M start time alone", arg: &PortfolioMarginForceOrdersRequest{StartTime: startTime}, a: asset.USDTMarginedFutures, withSymbol: umWith, withoutSymbol: umWithout, exp: url.Values{"startTime": {"1744103854944"}}, expLimit: umWithout},
		{name: "USDⓈ-M end time alone", arg: &PortfolioMarginForceOrdersRequest{EndTime: endTime}, a: asset.USDTMarginedFutures, withSymbol: umWith, withoutSymbol: umWithout, exp: url.Values{"endTime": {"1744190254944"}}, expLimit: umWithout},
		{name: "USDⓈ-M limit of 50", arg: &PortfolioMarginForceOrdersRequest{Limit: 50}, a: asset.USDTMarginedFutures, withSymbol: umWith, withoutSymbol: umWithout, exp: url.Values{"limit": {"50"}}, expLimit: umWithout},
		{
			name: "COIN-M delivery contract", arg: &PortfolioMarginForceOrdersRequest{Symbol: currency.NewPair(currency.NewCode("BTCUSD"), currency.NewCode("261225"))}, a: asset.CoinMarginedFutures, withSymbol: cmWith, withoutSymbol: cmWithout,
			exp: url.Values{"symbol": {"BTCUSD_261225"}}, expLimit: cmWith,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params, limit, err := e.portfolioMarginForceOrdersParams(tc.arg, tc.a, tc.withSymbol, tc.withoutSymbol)
			require.ErrorIs(t, err, tc.err, "portfolioMarginForceOrdersParams must return the expected error")
			assert.Equal(t, tc.exp, params, "portfolioMarginForceOrdersParams should return the expected parameters")
			assert.Equal(t, tc.expLimit, limit, "portfolioMarginForceOrdersParams should return the weight of a query with or without a symbol")
		})
	}
}

func TestGetPortfolioMarginUSDTMarginedAccountTradeList(t *testing.T) {
	t.Parallel()
	startTime, endTime := getTime()
	_, err := e.GetPortfolioMarginUSDTMarginedAccountTradeList(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetPortfolioMarginUSDTMarginedAccountTradeList must reject a nil request")
	_, err = e.GetPortfolioMarginUSDTMarginedAccountTradeList(t.Context(), &PortfolioMarginUSDTMarginedAccountTradeListRequest{StartTime: startTime, EndTime: endTime})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetPortfolioMarginUSDTMarginedAccountTradeList must reject an empty symbol")
	_, err = e.GetPortfolioMarginUSDTMarginedAccountTradeList(t.Context(), &PortfolioMarginUSDTMarginedAccountTradeListRequest{Symbol: currency.NewBTCUSDT(), FromID: 1, EndTime: endTime})
	require.ErrorIs(t, err, errFromIDWithTimeRange, "GetPortfolioMarginUSDTMarginedAccountTradeList must reject fromId with a time range")
	_, err = e.GetPortfolioMarginUSDTMarginedAccountTradeList(t.Context(), &PortfolioMarginUSDTMarginedAccountTradeListRequest{Symbol: currency.NewBTCUSDT(), StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetPortfolioMarginUSDTMarginedAccountTradeList must reject a start time after the end time")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ensureTradablePairs(t)
	for _, tc := range []struct {
		name string
		arg  *PortfolioMarginUSDTMarginedAccountTradeListRequest
		exp  []PortfolioMarginUSDTMarginedAccountTradeResponse
	}{
		{name: "timeRange", arg: &PortfolioMarginUSDTMarginedAccountTradeListRequest{Symbol: usdtmTradablePair, StartTime: startTime, EndTime: endTime, Limit: 10}, exp: []PortfolioMarginUSDTMarginedAccountTradeResponse{
			{
				Symbol:          "BTCUSDT",
				ID:              67880589,
				OrderID:         270093109,
				Side:            "BUY",
				Price:           28511,
				Quantity:        0.01,
				RealisedPNL:     2.585,
				QuoteQuantity:   285.11,
				Commission:      0.114044,
				CommissionAsset: currency.USDT,
				Time:            types.Time(time.UnixMilli(1680688557875)),
				Buyer:           true,
				Maker:           true,
				PositionSide:    "BOTH",
			},
		}},
		{name: "fromID", arg: &PortfolioMarginUSDTMarginedAccountTradeListRequest{Symbol: usdtmTradablePair, FromID: 67880589}, exp: []PortfolioMarginUSDTMarginedAccountTradeResponse{
			{
				Symbol:          "BTCUSDT",
				ID:              67880589,
				OrderID:         270093109,
				Side:            "BUY",
				Price:           28511,
				Quantity:        0.01,
				RealisedPNL:     2.585,
				QuoteQuantity:   285.11,
				Commission:      0.114044,
				CommissionAsset: currency.USDT,
				Time:            types.Time(time.UnixMilli(1680688557875)),
				Buyer:           true,
				Maker:           true,
				PositionSide:    "BOTH",
			},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.GetPortfolioMarginUSDTMarginedAccountTradeList(t.Context(), tc.arg)
			require.NoError(t, err, "GetPortfolioMarginUSDTMarginedAccountTradeList must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "GetPortfolioMarginUSDTMarginedAccountTradeList should decode every field")
				return
			}
			assert.NotNil(t, result, "GetPortfolioMarginUSDTMarginedAccountTradeList should return trades")
		})
	}
}

func TestGetPortfolioMarginUSDTMarginedPositionAutoDeleveragingQuantileEstimation(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ensureTradablePairs(t)
	result, err := e.GetPortfolioMarginUSDTMarginedPositionAutoDeleveragingQuantileEstimation(t.Context(), usdtmTradablePair)
	require.NoError(t, err, "GetPortfolioMarginUSDTMarginedPositionAutoDeleveragingQuantileEstimation must not error")
	if mockTests && !e.HTTPRecording {
		exp := []PortfolioMarginUSDTMarginedAutoDeleveragingQuantileEstimationResponse{
			{
				Symbol: "BTCUSDT",
				AutoDeleveragingQuantile: PortfolioMarginUSDTMarginedAutoDeleveragingQuantile{
					Long:  3,
					Short: 3,
					Both:  2,
				},
			},
		}
		assert.Equal(t, exp, result, "GetPortfolioMarginUSDTMarginedPositionAutoDeleveragingQuantileEstimation should decode every field")
		return
	}
	assert.NotNil(t, result, "GetPortfolioMarginUSDTMarginedPositionAutoDeleveragingQuantileEstimation should return quantiles")
}

// newStalledRequestExchange returns an exchange whose portfolio margin requests reach a test server that holds the
// first one until the client gives up on it and refuses any later one, with the count of requests the server received
func newStalledRequestExchange(t *testing.T, method, path string) (*Exchange, *atomic.Int64) {
	t.Helper()
	requests := new(atomic.Int64)
	ex := newTestServerExchange(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, method, r.Method, "the stalled request should use its endpoint's method")
		assert.Equal(t, path, r.URL.Path, "the stalled request should reach its endpoint")
		// The server notices the client giving up, which ends the request's context, only once the body is read
		_, err := io.Copy(io.Discard, r.Body)
		assert.NoError(t, err, "reading the request body should not error")
		if requests.Add(1) == 1 {
			select {
			case <-r.Context().Done():
			case <-time.After(10 * time.Second):
			}
			return
		}
		w.WriteHeader(http.StatusBadRequest)
	})
	serverURL, err := ex.API.Endpoints.GetURL(exchange.RestSpotSupplementary)
	require.NoError(t, err, "GetURL must not error")
	require.NoError(t, ex.API.Endpoints.SetRunningURL(exchange.RestFuturesSupplementary.String(), serverURL), "SetRunningURL must not error")
	require.NoError(t, ex.SetHTTPClientTimeout(2*time.Second), "SetHTTPClientTimeout must not error")
	return ex, requests
}

func TestNewPortfolioMarginUSDTMarginedAlgoOrder(t *testing.T) {
	t.Parallel()
	_, err := e.NewPortfolioMarginUSDTMarginedAlgoOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "NewPortfolioMarginUSDTMarginedAlgoOrder must reject a nil request")
	arg := &PortfolioMarginUSDTMarginedAlgoOrderRequest{TriggerPrice: 74000}
	_, err = e.NewPortfolioMarginUSDTMarginedAlgoOrder(t.Context(), arg)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "NewPortfolioMarginUSDTMarginedAlgoOrder must reject an empty symbol")
	arg.Symbol = currency.NewBTCUSDT()
	_, err = e.NewPortfolioMarginUSDTMarginedAlgoOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrSideIsInvalid, "NewPortfolioMarginUSDTMarginedAlgoOrder must reject an invalid side")
	arg.Side = order.Sell
	_, err = e.NewPortfolioMarginUSDTMarginedAlgoOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrTypeIsInvalid, "NewPortfolioMarginUSDTMarginedAlgoOrder must reject an empty order type")
	arg.OrderType = "TAKE_PROFIT"
	arg.Price = 75000
	arg.PriceMatch = "QUEUE"
	_, err = e.NewPortfolioMarginUSDTMarginedAlgoOrder(t.Context(), arg)
	require.ErrorIs(t, err, errPriceMatchWithPrice, "NewPortfolioMarginUSDTMarginedAlgoOrder must reject a price with priceMatch")
	arg.PriceMatch = ""
	_, err = e.NewPortfolioMarginUSDTMarginedAlgoOrder(t.Context(), arg)
	require.ErrorIs(t, err, errAlgoTypeRequired, "NewPortfolioMarginUSDTMarginedAlgoOrder must reject an empty algo type")
	arg.AlgoType = "CONDITIONAL"
	arg.TimeInForce = "GTD"
	_, err = e.NewPortfolioMarginUSDTMarginedAlgoOrder(t.Context(), arg)
	require.ErrorIs(t, err, common.ErrDateUnset, "NewPortfolioMarginUSDTMarginedAlgoOrder must reject a GTD order without a good till date")
	arg.TimeInForce = ""
	arg.ClosePosition = true
	arg.Quantity = 0.01
	_, err = e.NewPortfolioMarginUSDTMarginedAlgoOrder(t.Context(), arg)
	require.ErrorIs(t, err, errClosePositionConflict, "NewPortfolioMarginUSDTMarginedAlgoOrder must reject closePosition with a quantity")
	arg.Quantity = 0
	arg.ReduceOnly = true
	_, err = e.NewPortfolioMarginUSDTMarginedAlgoOrder(t.Context(), arg)
	require.ErrorIs(t, err, errClosePositionConflict, "NewPortfolioMarginUSDTMarginedAlgoOrder must reject closePosition with reduceOnly")

	testRequestFields(t, exactRequest{"signed POST papi.test/papi/v1/um/algo/order?algoType=CONDITIONAL&quantity=0.01&reduceOnly=true&side=SELL&symbol=BTCUSDT&triggerPrice=75000&type=STOP_MARKET", "{}"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.NewPortfolioMarginUSDTMarginedAlgoOrder(ctx, &PortfolioMarginUSDTMarginedAlgoOrderRequest{AlgoType: "CONDITIONAL", Symbol: currency.NewBTCUSDT(), Side: order.Sell, OrderType: "STOP_MARKET", Quantity: 0.01, TriggerPrice: 75000, ReduceOnly: true})
	})
	t.Run("negative values", func(t *testing.T) {
		t.Parallel()
		ex, sent := newExactRequestsExchange(t, exactRequest{"signed POST papi.test/papi/v1/um/algo/order?activatePrice=-76000&algoType=CONDITIONAL&callbackRate=-1&quantity=-0.01&side=SELL&symbol=BTCUSDT&triggerPrice=-74000&type=TRAILING_STOP_MARKET", `{"code":-1100,"msg":"Illegal characters found in a parameter."}`})
		_, err := ex.NewPortfolioMarginUSDTMarginedAlgoOrder(t.Context(), &PortfolioMarginUSDTMarginedAlgoOrderRequest{AlgoType: "CONDITIONAL", Symbol: currency.NewBTCUSDT(), Side: order.Sell, OrderType: "TRAILING_STOP_MARKET", Quantity: -0.01, TriggerPrice: -74000, ActivatePrice: -76000, CallbackRate: -1})
		assert.ErrorIs(t, err, errAPIResponse, "NewPortfolioMarginUSDTMarginedAlgoOrder should return the refusal")
		assert.Equal(t, 1, sent(), "NewPortfolioMarginUSDTMarginedAlgoOrder should send the values for Binance to refuse")
	})

	t.Run("closePosition with a negative quantity", func(t *testing.T) {
		t.Parallel()
		ex, _ := newExactRequestsExchange(t)
		_, err := ex.NewPortfolioMarginUSDTMarginedAlgoOrder(t.Context(), &PortfolioMarginUSDTMarginedAlgoOrderRequest{AlgoType: "CONDITIONAL", Symbol: currency.NewBTCUSDT(), Side: order.Sell, OrderType: "TAKE_PROFIT_MARKET", TriggerPrice: 75000, ClosePosition: true, Quantity: -0.01})
		assert.ErrorIs(t, err, errClosePositionConflict, "NewPortfolioMarginUSDTMarginedAlgoOrder should refuse them together")
	})

	t.Run("timed-out order is sent once", func(t *testing.T) {
		t.Parallel()
		ex, requests := newStalledRequestExchange(t, http.MethodPost, "/papi/v1/um/algo/order")
		_, err := ex.NewPortfolioMarginUSDTMarginedAlgoOrder(t.Context(), &PortfolioMarginUSDTMarginedAlgoOrderRequest{AlgoType: "CONDITIONAL", Symbol: currency.NewBTCUSDT(), Side: order.Sell, OrderType: "STOP_MARKET", TriggerPrice: 60000, ClosePosition: true})
		assert.ErrorIs(t, err, context.DeadlineExceeded, "NewPortfolioMarginUSDTMarginedAlgoOrder should return the timeout")
		assert.Equal(t, int64(1), requests.Load(), "NewPortfolioMarginUSDTMarginedAlgoOrder should send a timed-out order once")
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	ensureTradablePairs(t)
	for _, tc := range []struct {
		name string
		arg  *PortfolioMarginUSDTMarginedAlgoOrderRequest
		exp  *PortfolioMarginAlgoOrderResponse
	}{
		{
			name: "takeProfit",
			arg:  &PortfolioMarginUSDTMarginedAlgoOrderRequest{AlgoType: "CONDITIONAL", Symbol: usdtmTradablePair, Side: order.Sell, PositionSide: "BOTH", OrderType: "TAKE_PROFIT", TimeInForce: "GTD", Quantity: 0.01, Price: 75000, TriggerPrice: 74000, WorkingType: "MARK_PRICE", PriceProtect: true, ReduceOnly: true, ClientAlgoID: "tpOrder1", NewOrderResponseType: "ACK", SelfTradePreventionMode: "EXPIRE_MAKER", GoodTillDate: time.UnixMilli(1750500000000)},
			exp: &PortfolioMarginAlgoOrderResponse{
				AlgoID:                  2146760,
				ClientAlgoID:            "tpOrder1",
				AlgoType:                "CONDITIONAL",
				OrderType:               "TAKE_PROFIT",
				Symbol:                  "BTCUSDT",
				Side:                    "SELL",
				PositionSide:            "BOTH",
				TimeInForce:             "GTD",
				Quantity:                0.01,
				AlgoStatus:              "NEW",
				TriggerPrice:            74000,
				Price:                   75000,
				SelfTradePreventionMode: "EXPIRE_MAKER",
				WorkingType:             "MARK_PRICE",
				PriceMatch:              "NONE",
				PriceProtect:            true,
				ReduceOnly:              true,
				CreateTime:              types.Time(time.UnixMilli(1750485492076)),
				UpdateTime:              types.Time(time.UnixMilli(1750485492076)),
				GoodTillDate:            types.Time(time.Unix(1750500000, 0)),
			},
		},
		{
			name: "trailingStopMarket",
			arg:  &PortfolioMarginUSDTMarginedAlgoOrderRequest{AlgoType: "CONDITIONAL", Symbol: usdtmTradablePair, Side: order.Sell, OrderType: "TRAILING_STOP_MARKET", Quantity: 0.01, ActivatePrice: 76000, CallbackRate: 1},
			exp: &PortfolioMarginAlgoOrderResponse{
				AlgoID:                  2146761,
				ClientAlgoID:            "trailOrder1",
				AlgoType:                "CONDITIONAL",
				OrderType:               "TRAILING_STOP_MARKET",
				Symbol:                  "BTCUSDT",
				Side:                    "SELL",
				PositionSide:            "BOTH",
				TimeInForce:             "GTC",
				Quantity:                0.01,
				AlgoStatus:              "NEW",
				SelfTradePreventionMode: "EXPIRE_MAKER",
				WorkingType:             "CONTRACT_PRICE",
				PriceMatch:              "NONE",
				ActivatePrice:           76000,
				CallbackRate:            1,
				CreateTime:              types.Time(time.UnixMilli(1750485492076)),
				UpdateTime:              types.Time(time.UnixMilli(1750485492076)),
			},
		},
		{
			name: "closePosition",
			arg:  &PortfolioMarginUSDTMarginedAlgoOrderRequest{AlgoType: "CONDITIONAL", Symbol: usdtmTradablePair, Side: order.Sell, OrderType: "STOP_MARKET", TriggerPrice: 60000, ClosePosition: true},
			exp: &PortfolioMarginAlgoOrderResponse{
				AlgoID:                  2146762,
				ClientAlgoID:            "stopOrder1",
				AlgoType:                "CONDITIONAL",
				OrderType:               "STOP_MARKET",
				Symbol:                  "BTCUSDT",
				Side:                    "SELL",
				PositionSide:            "BOTH",
				TimeInForce:             "GTC",
				AlgoStatus:              "TRIGGERED",
				TriggerPrice:            60000,
				SelfTradePreventionMode: "EXPIRE_MAKER",
				WorkingType:             "CONTRACT_PRICE",
				PriceMatch:              "NONE",
				ClosePosition:           true,
				CreateTime:              types.Time(time.UnixMilli(1750485492076)),
				UpdateTime:              types.Time(time.UnixMilli(1750485492076)),
				TriggerTime:             types.Time(time.UnixMilli(1750485492100)),
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.NewPortfolioMarginUSDTMarginedAlgoOrder(t.Context(), tc.arg)
			require.NoError(t, err, "NewPortfolioMarginUSDTMarginedAlgoOrder must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "NewPortfolioMarginUSDTMarginedAlgoOrder should decode every field")
				return
			}
			assert.NotZero(t, result.AlgoID, "NewPortfolioMarginUSDTMarginedAlgoOrder should return an algo ID")
		})
	}
}

func TestCancelPortfolioMarginUSDTMarginedAlgoOrder(t *testing.T) {
	t.Parallel()
	_, err := e.CancelPortfolioMarginUSDTMarginedAlgoOrder(t.Context(), 0, "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "CancelPortfolioMarginUSDTMarginedAlgoOrder must reject a request without an algo ID")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.CancelPortfolioMarginUSDTMarginedAlgoOrder(t.Context(), 2146760, "tpOrder1")
	require.NoError(t, err, "CancelPortfolioMarginUSDTMarginedAlgoOrder must not error")
	if mockTests && !e.HTTPRecording {
		exp := &CancelPortfolioMarginAlgoOrderResponse{
			Complete: true,
		}
		assert.Equal(t, exp, result, "CancelPortfolioMarginUSDTMarginedAlgoOrder should decode every field")
		return
	}
	assert.True(t, result.Complete, "CancelPortfolioMarginUSDTMarginedAlgoOrder should complete")
}

func TestCancelAllPortfolioMarginUSDTMarginedAlgoOpenOrders(t *testing.T) {
	t.Parallel()
	_, err := e.CancelAllPortfolioMarginUSDTMarginedAlgoOpenOrders(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "CancelAllPortfolioMarginUSDTMarginedAlgoOpenOrders must reject an empty symbol")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.CancelAllPortfolioMarginUSDTMarginedAlgoOpenOrders(t.Context(), currency.NewBTCUSDT())
	require.NoError(t, err, "CancelAllPortfolioMarginUSDTMarginedAlgoOpenOrders must not error")
	if mockTests && !e.HTTPRecording {
		assert.Equal(t, &SuccessResponse{Code: 200, Message: "The operation of cancel all open order is done."}, result, "CancelAllPortfolioMarginUSDTMarginedAlgoOpenOrders should decode every field")
	}
}

// umAlgoOrderDetail is the UM algo order the algo order fixtures return
func umAlgoOrderDetail() PortfolioMarginAlgoOrderDetailResponse {
	return PortfolioMarginAlgoOrderDetailResponse{
		AlgoID:                  2146760,
		ClientAlgoID:            "6B2I9XVcJpCjqPAJ4YoFX7",
		AlgoType:                "CONDITIONAL",
		OrderType:               "TAKE_PROFIT",
		Symbol:                  "BTCUSDT",
		Side:                    "SELL",
		PositionSide:            "LONG",
		TimeInForce:             "GTD",
		Quantity:                0.01,
		AlgoStatus:              "TRIGGERED",
		TriggerPrice:            75000,
		Price:                   74990,
		SelfTradePreventionMode: "EXPIRE_MAKER",
		WorkingType:             "MARK_PRICE",
		PriceMatch:              "OPPONENT",
		ClosePosition:           true,
		PriceProtect:            true,
		ReduceOnly:              true,
		CreateTime:              types.Time(time.UnixMilli(1750485492076)),
		UpdateTime:              types.Time(time.UnixMilli(1750514545091)),
		TriggerTime:             types.Time(time.UnixMilli(1750514545000)),
		GoodTillDate:            types.Time(time.UnixMilli(1750600000000)),
		ActualOrderID:           "8389765564",
		ActualPrice:             75000.5,
	}
}

// newPortfolioMarginTestExchange returns a test server exchange whose Portfolio Margin endpoint has a host of its own,
// as every endpoint shares the server, so that a request sent to another endpoint fails the test
func newPortfolioMarginTestExchange(t *testing.T, handler http.HandlerFunc) *Exchange {
	t.Helper()
	ex := newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "papi.test", r.Host, "the request should be sent to the Portfolio Margin endpoint")
		handler(w, r)
	})
	require.NoError(t, ex.API.Endpoints.SetRunningURL(exchange.RestFuturesSupplementary.String(), "http://papi.test"), "SetRunningURL must not error")
	return ex
}

// newRateLimitedTestExchange returns a Portfolio Margin test exchange whose rate limits but usable are exhausted for an
// hour, so a request drawing on any other fails at once under a shorter deadline
func newRateLimitedTestExchange(t *testing.T, usable request.EndpointLimit, handler http.HandlerFunc) *Exchange {
	t.Helper()
	ex := newPortfolioMarginTestExchange(t, handler)
	require.NoError(t, ex.EnableRateLimiter(), "EnableRateLimiter must not error")
	exhausted := request.NewRateLimitWithWeight(time.Hour, 1, 1)
	require.NoError(t, exhausted.RateLimit(t.Context()), "RateLimit must take the limiter's only token")
	definitions := ex.Requester.GetRateLimiterDefinitions()
	require.Contains(t, definitions, usable, "the usable limit must be defined")
	for epl := range definitions {
		if epl != usable {
			definitions[epl] = exhausted
		}
	}
	return ex
}

// unsignedQuery returns a request's query without recvWindow, signature and timestamp, so tests compare the order parameters alone
func unsignedQuery(r *http.Request) url.Values {
	query := r.URL.Query()
	for _, signed := range []string{"recvWindow", "signature", "timestamp"} {
		query.Del(signed)
	}
	return query
}

// supplementaryRequest is the request a test expects on the spot or portfolio margin supplementary endpoint: its
// method, path and parameters other than recvWindow, signature and timestamp, the rate limit it draws on and the reply
type supplementaryRequest struct {
	ePath        exchange.URL
	method, path string
	params       url.Values
	limit        request.EndpointLimit
	reply        string
}

// newSupplementaryRequestExchange returns a test exchange whose every request must be want, sent to its endpoint's own
// host, and a function reporting how many were sent. Its limiter holds only the rate limit want draws on, so a request
// drawing on another fails before it is sent, and a reply holding a Binance error code is sent with a 400 status
func newSupplementaryRequestExchange(t *testing.T, want supplementaryRequest) (ex *Exchange, sent func() int) {
	t.Helper()
	hosts := map[exchange.URL]string{exchange.RestSpotSupplementary: "sapi.test", exchange.RestFuturesSupplementary: "papi.test"}
	require.Contains(t, hosts, want.ePath, "the expected request's endpoint must have a test host")
	var count atomic.Int32
	ex = newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		assert.Equal(t, hosts[want.ePath], r.Host, "the request should reach its endpoint's host")
		assert.Equal(t, want.method+" "+want.path, r.Method+" "+r.URL.Path, "the request should use its method and path")
		assert.Equal(t, want.params, unsignedQuery(r), "the request should carry exactly its parameters")
		if strings.HasPrefix(want.reply, `{"code":-`) {
			w.WriteHeader(http.StatusBadRequest)
		}
		_, err := w.Write([]byte(want.reply))
		assert.NoError(t, err, "Write should not error")
	})
	for u, host := range hosts {
		require.NoErrorf(t, ex.API.Endpoints.SetRunningURL(u.String(), "http://"+host), "SetRunningURL must not error for %s", u)
	}
	limitRequestsTo(t, ex, want.limit)
	return ex, func() int { return int(count.Load()) }
}

// testPortfolioMarginAlgoOrderRequests checks the IDs an algo order lookup sends, which its reply cannot show as
// Binance returns the same order for either ID
func testPortfolioMarginAlgoOrderRequests(t *testing.T, path string, get func(*Exchange, context.Context, uint64, string) (*PortfolioMarginAlgoOrderDetailResponse, error)) {
	t.Helper()
	for _, tc := range []struct {
		name         string
		algoID       uint64
		clientAlgoID string
		exp          url.Values
	}{
		{name: "algo ID", algoID: 3560321, exp: url.Values{"algoId": {"3560321"}}},
		{name: "largest algo ID", algoID: math.MaxUint64, exp: url.Values{"algoId": {"18446744073709551615"}}},
		{name: "client algo ID in mixed case with a colon", clientAlgoID: "Gct:algo-1", exp: url.Values{"clientAlgoId": {"Gct:algo-1"}}},
		{name: "client algo ID of digits", clientAlgoID: "0073", exp: url.Values{"clientAlgoId": {"0073"}}},
		{name: "client algo ID like a wrapper algo order ID", clientAlgoID: algoOrderIDPrefix + "0073", exp: url.Values{"clientAlgoId": {algoOrderIDPrefix + "0073"}}},
		{name: "client algo ID with a slash", clientAlgoID: "Desk/A:B", exp: url.Values{"clientAlgoId": {"Desk/A:B"}}},
		{name: "both IDs", algoID: 3560321, clientAlgoID: "Gct:algo-1", exp: url.Values{"algoId": {"3560321"}, "clientAlgoId": {"Gct:algo-1"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var requests atomic.Int32
			ex := newPortfolioMarginTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				assert.Equal(t, path, r.URL.Path, "the lookup should request the algo order path")
				assert.Equal(t, tc.exp, unsignedQuery(r), "the lookup should send the IDs asked for")
				_, err := w.Write([]byte(`{"algoId":3560321}`))
				assert.NoError(t, err, "Write should not error")
			})
			result, err := get(ex, t.Context(), tc.algoID, tc.clientAlgoID)
			require.NoError(t, err, "the lookup must not error")
			assert.Equal(t, &PortfolioMarginAlgoOrderDetailResponse{AlgoID: 3560321}, result, "the lookup should return the venue's order")
			assert.Equal(t, int32(1), requests.Load(), "the lookup should send one request")
		})
	}
}

// testPortfolioMarginOpenAlgoOrderRequests checks the parameters an open algo orders query sends and the rate limit it
// draws on, which differs with the symbol as Binance charges a query of every symbol more
func testPortfolioMarginOpenAlgoOrderRequests(t *testing.T, path string, pair currency.Pair, symbol string, everySymbolRate request.EndpointLimit, get func(*Exchange, context.Context, currency.Pair, AlgoType, uint64) ([]PortfolioMarginAlgoOrderResponse, error)) {
	t.Helper()
	for _, tc := range []struct {
		name     string
		pair     currency.Pair
		algoType AlgoType
		algoID   uint64
		exp      url.Values
		rate     request.EndpointLimit
	}{
		{name: "symbol", pair: pair, exp: url.Values{"symbol": {symbol}}, rate: portfolioMarginDefaultRate},
		{name: "symbol narrowed by type", pair: pair, algoType: "CONDITIONAL", exp: url.Values{"symbol": {symbol}, "algoType": {"CONDITIONAL"}}, rate: portfolioMarginDefaultRate},
		{name: "symbol narrowed by a type Binance adds later", pair: pair, algoType: AlgoType("NEW_VALUE"), exp: url.Values{"symbol": {symbol}, "algoType": {"NEW_VALUE"}}, rate: portfolioMarginDefaultRate},
		{name: "symbol narrowed by the largest ID", pair: pair, algoID: math.MaxUint64, exp: url.Values{"symbol": {symbol}, "algoId": {"18446744073709551615"}}, rate: portfolioMarginDefaultRate},
		{name: "symbol narrowed by type and ID", pair: pair, algoType: "CONDITIONAL", algoID: 3560321, exp: url.Values{"symbol": {symbol}, "algoType": {"CONDITIONAL"}, "algoId": {"3560321"}}, rate: portfolioMarginDefaultRate},
		{name: "every symbol", exp: url.Values{}, rate: everySymbolRate},
		{name: "every symbol given a formatted empty pair", pair: currency.EMPTYPAIR.Format(currency.PairFormat{Delimiter: currency.DashDelimiter}), exp: url.Values{}, rate: everySymbolRate},
		{name: "every symbol narrowed by type", algoType: "CONDITIONAL", exp: url.Values{"algoType": {"CONDITIONAL"}}, rate: everySymbolRate},
		{name: "every symbol narrowed by a type Binance adds later", algoType: AlgoType("NEW_VALUE"), exp: url.Values{"algoType": {"NEW_VALUE"}}, rate: everySymbolRate},
		{name: "every symbol narrowed by a type Binance adds later in mixed case", algoType: AlgoType("New_Value"), exp: url.Values{"algoType": {"New_Value"}}, rate: everySymbolRate},
		{name: "every symbol narrowed by the smallest ID", algoID: 1, exp: url.Values{"algoId": {"1"}}, rate: everySymbolRate},
		{name: "every symbol narrowed by the largest ID", algoID: math.MaxUint64, exp: url.Values{"algoId": {"18446744073709551615"}}, rate: everySymbolRate},
		{name: "every symbol narrowed by type and ID", algoType: "CONDITIONAL", algoID: 3560321, exp: url.Values{"algoType": {"CONDITIONAL"}, "algoId": {"3560321"}}, rate: everySymbolRate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var requests atomic.Int32
			ex := newRateLimitedTestExchange(t, tc.rate, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				assert.Equal(t, path, r.URL.Path, "the query should request the open algo orders path")
				assert.Equal(t, tc.exp, unsignedQuery(r), "the query should send the symbol and filters asked for")
				_, err := w.Write([]byte(`[{"algoId":3560321}]`))
				assert.NoError(t, err, "Write should not error")
			})
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			result, err := get(ex, ctx, tc.pair, tc.algoType, tc.algoID)
			require.NoError(t, err, "the query must not error drawing on the expected limit")
			assert.Equal(t, []PortfolioMarginAlgoOrderResponse{{AlgoID: 3560321}}, result, "the query should return the venue's orders")
			assert.Equal(t, int32(1), requests.Load(), "the query should send one request")
		})
	}
}

func TestGetPortfolioMarginUSDTMarginedAlgoOrder(t *testing.T) {
	t.Parallel()
	_, err := e.GetPortfolioMarginUSDTMarginedAlgoOrder(t.Context(), 0, "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "GetPortfolioMarginUSDTMarginedAlgoOrder must reject a request without an algo ID")

	t.Run("sends the IDs asked for", func(t *testing.T) {
		t.Parallel()
		testPortfolioMarginAlgoOrderRequests(t, "/papi/v1/um/algo/algoOrder", (*Exchange).GetPortfolioMarginUSDTMarginedAlgoOrder)
	})

	t.Run("returns the order", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetPortfolioMarginUSDTMarginedAlgoOrder(t.Context(), 2146760, "")
		require.NoError(t, err, "GetPortfolioMarginUSDTMarginedAlgoOrder must not error")
		if mockTests && !e.HTTPRecording {
			exp := umAlgoOrderDetail()
			assert.Equal(t, &exp, result, "GetPortfolioMarginUSDTMarginedAlgoOrder should decode every field")
		}
	})
}

func TestGetPortfolioMarginUSDTMarginedOpenAlgoOrders(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		contract string
		pair     currency.Pair
		symbol   string
	}{
		{contract: "perpetual", pair: currency.NewBTCUSDT(), symbol: "BTCUSDT"},
		{contract: "delivery contract", pair: currency.NewPair(currency.NewCode("BTCUSDT"), currency.NewCode("261225")), symbol: "BTCUSDT_261225"},
	} {
		t.Run("sends the symbol and filters asked for under the expected rate limit for a "+tc.contract, func(t *testing.T) {
			t.Parallel()
			testPortfolioMarginOpenAlgoOrderRequests(t, "/papi/v1/um/algo/openAlgoOrders", tc.pair, tc.symbol, portfolioMarginAllUSDTMarginedOpenAlgoOrdersWithoutSymbolRate, (*Exchange).GetPortfolioMarginUSDTMarginedOpenAlgoOrders)
		})
	}

	t.Run("returns the open orders", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetPortfolioMarginUSDTMarginedOpenAlgoOrders(t.Context(), currency.NewBTCUSDT(), "CONDITIONAL", 2146760)
		require.NoError(t, err, "GetPortfolioMarginUSDTMarginedOpenAlgoOrders must not error")
		if mockTests && !e.HTTPRecording {
			exp := []PortfolioMarginAlgoOrderResponse{{
				AlgoID:                  2146760,
				ClientAlgoID:            "6B2I9XVcJpCjqPAJ4YoFX7",
				AlgoType:                "CONDITIONAL",
				OrderType:               "TAKE_PROFIT",
				Symbol:                  "BTCUSDT",
				Side:                    "SELL",
				PositionSide:            "LONG",
				TimeInForce:             "GTD",
				Quantity:                0.01,
				AlgoStatus:              "NEW",
				TriggerPrice:            75000,
				Price:                   74990,
				SelfTradePreventionMode: "EXPIRE_MAKER",
				WorkingType:             "MARK_PRICE",
				PriceMatch:              "OPPONENT",
				ClosePosition:           true,
				PriceProtect:            true,
				ReduceOnly:              true,
				CreateTime:              types.Time(time.UnixMilli(1750485492076)),
				UpdateTime:              types.Time(time.UnixMilli(1750485492080)),
				TriggerTime:             types.Time(time.UnixMilli(1750514545000)),
				GoodTillDate:            types.Time(time.UnixMilli(1750600000000)),
			}}
			assert.Equal(t, exp, result, "GetPortfolioMarginUSDTMarginedOpenAlgoOrders should decode every field")
		}
	})
}

func TestGetPortfolioMarginUSDTMarginedAlgoOrderHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetPortfolioMarginUSDTMarginedAlgoOrderHistory(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetPortfolioMarginUSDTMarginedAlgoOrderHistory must reject a nil request")
	_, err = e.GetPortfolioMarginUSDTMarginedAlgoOrderHistory(t.Context(), &PortfolioMarginAlgoOrderHistoryRequest{})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetPortfolioMarginUSDTMarginedAlgoOrderHistory must reject an empty symbol")
	startTime, endTime := getTime()
	_, err = e.GetPortfolioMarginUSDTMarginedAlgoOrderHistory(t.Context(), &PortfolioMarginAlgoOrderHistoryRequest{Symbol: currency.NewBTCUSDT(), StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetPortfolioMarginUSDTMarginedAlgoOrderHistory must reject a start time after the end time")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetPortfolioMarginUSDTMarginedAlgoOrderHistory(t.Context(), &PortfolioMarginAlgoOrderHistoryRequest{Symbol: currency.NewBTCUSDT(), AlgoID: 2146760, StartTime: startTime, EndTime: endTime, Limit: 10})
	require.NoError(t, err, "GetPortfolioMarginUSDTMarginedAlgoOrderHistory must not error")
	if mockTests && !e.HTTPRecording {
		assert.Equal(t, []PortfolioMarginAlgoOrderDetailResponse{umAlgoOrderDetail()}, result, "GetPortfolioMarginUSDTMarginedAlgoOrderHistory should decode every field")
	}
}

func TestNewPortfolioMarginCoinMarginedAlgoOrder(t *testing.T) {
	t.Parallel()
	_, err := e.NewPortfolioMarginCoinMarginedAlgoOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "NewPortfolioMarginCoinMarginedAlgoOrder must reject a nil request")
	arg := &PortfolioMarginCoinMarginedAlgoOrderRequest{TriggerPrice: 74000}
	_, err = e.NewPortfolioMarginCoinMarginedAlgoOrder(t.Context(), arg)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "NewPortfolioMarginCoinMarginedAlgoOrder must reject an empty symbol")
	arg.Symbol = currency.NewPairWithDelimiter("BTCUSD", "PERP", currency.UnderscoreDelimiter)
	_, err = e.NewPortfolioMarginCoinMarginedAlgoOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrSideIsInvalid, "NewPortfolioMarginCoinMarginedAlgoOrder must reject an invalid side")
	arg.Side = order.Sell
	_, err = e.NewPortfolioMarginCoinMarginedAlgoOrder(t.Context(), arg)
	require.ErrorIs(t, err, order.ErrTypeIsInvalid, "NewPortfolioMarginCoinMarginedAlgoOrder must reject an empty order type")
	arg.OrderType = "TAKE_PROFIT"
	arg.Price = 75000
	arg.PriceMatch = "QUEUE"
	_, err = e.NewPortfolioMarginCoinMarginedAlgoOrder(t.Context(), arg)
	require.ErrorIs(t, err, errPriceMatchWithPrice, "NewPortfolioMarginCoinMarginedAlgoOrder must reject a price with priceMatch")
	arg.PriceMatch = ""
	_, err = e.NewPortfolioMarginCoinMarginedAlgoOrder(t.Context(), arg)
	require.ErrorIs(t, err, errAlgoTypeRequired, "NewPortfolioMarginCoinMarginedAlgoOrder must reject an empty algo type")
	arg.AlgoType = "CONDITIONAL"
	arg.ClosePosition = true
	arg.Quantity = 2
	_, err = e.NewPortfolioMarginCoinMarginedAlgoOrder(t.Context(), arg)
	require.ErrorIs(t, err, errClosePositionConflict, "NewPortfolioMarginCoinMarginedAlgoOrder must reject closePosition with a quantity")
	arg.Quantity = 0
	arg.ReduceOnly = true
	_, err = e.NewPortfolioMarginCoinMarginedAlgoOrder(t.Context(), arg)
	require.ErrorIs(t, err, errClosePositionConflict, "NewPortfolioMarginCoinMarginedAlgoOrder must reject closePosition with reduceOnly")

	testRequestFields(t, exactRequest{"signed POST papi.test/papi/v1/cm/algo/order?algoType=CONDITIONAL&quantity=2&reduceOnly=true&side=SELL&symbol=BTCUSD_PERP&triggerPrice=75000&type=STOP_MARKET", "{}"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.NewPortfolioMarginCoinMarginedAlgoOrder(ctx, &PortfolioMarginCoinMarginedAlgoOrderRequest{AlgoType: "CONDITIONAL", Symbol: testCoinMarginedFuturesPair, Side: order.Sell, OrderType: "STOP_MARKET", Quantity: 2, TriggerPrice: 75000, ReduceOnly: true})
	})
	t.Run("negative values", func(t *testing.T) {
		t.Parallel()
		ex, sent := newExactRequestsExchange(t, exactRequest{"signed POST papi.test/papi/v1/cm/algo/order?activatePrice=-76000&algoType=CONDITIONAL&callbackRate=-1&quantity=-2&side=SELL&symbol=BTCUSD_PERP&triggerPrice=-74000&type=TRAILING_STOP_MARKET", `{"code":-1100,"msg":"Illegal characters found in a parameter."}`})
		_, err := ex.NewPortfolioMarginCoinMarginedAlgoOrder(t.Context(), &PortfolioMarginCoinMarginedAlgoOrderRequest{AlgoType: "CONDITIONAL", Symbol: testCoinMarginedFuturesPair, Side: order.Sell, OrderType: "TRAILING_STOP_MARKET", Quantity: -2, TriggerPrice: -74000, ActivatePrice: -76000, CallbackRate: -1})
		assert.ErrorIs(t, err, errAPIResponse, "NewPortfolioMarginCoinMarginedAlgoOrder should return the refusal")
		assert.Equal(t, 1, sent(), "NewPortfolioMarginCoinMarginedAlgoOrder should send the values for Binance to refuse")
	})

	t.Run("closePosition with a negative quantity", func(t *testing.T) {
		t.Parallel()
		ex, _ := newExactRequestsExchange(t)
		_, err := ex.NewPortfolioMarginCoinMarginedAlgoOrder(t.Context(), &PortfolioMarginCoinMarginedAlgoOrderRequest{AlgoType: "CONDITIONAL", Symbol: testCoinMarginedFuturesPair, Side: order.Sell, OrderType: "TAKE_PROFIT_MARKET", TriggerPrice: 75000, ClosePosition: true, Quantity: -2})
		assert.ErrorIs(t, err, errClosePositionConflict, "NewPortfolioMarginCoinMarginedAlgoOrder should refuse them together")
	})

	t.Run("timed-out order is sent once", func(t *testing.T) {
		t.Parallel()
		ex, requests := newStalledRequestExchange(t, http.MethodPost, "/papi/v1/cm/algo/order")
		_, err := ex.NewPortfolioMarginCoinMarginedAlgoOrder(t.Context(), &PortfolioMarginCoinMarginedAlgoOrderRequest{AlgoType: "CONDITIONAL", Symbol: currency.NewPairWithDelimiter("BTCUSD", "PERP", currency.UnderscoreDelimiter), Side: order.Sell, OrderType: "STOP_MARKET", TriggerPrice: 60000, ClosePosition: true})
		assert.ErrorIs(t, err, context.DeadlineExceeded, "NewPortfolioMarginCoinMarginedAlgoOrder should return the timeout")
		assert.Equal(t, int64(1), requests.Load(), "NewPortfolioMarginCoinMarginedAlgoOrder should send a timed-out order once")
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	ensureTradablePairs(t)
	for _, tc := range []struct {
		name string
		arg  *PortfolioMarginCoinMarginedAlgoOrderRequest
		exp  *PortfolioMarginAlgoOrderResponse
	}{
		{
			name: "takeProfit",
			arg:  &PortfolioMarginCoinMarginedAlgoOrderRequest{AlgoType: "CONDITIONAL", Symbol: coinmTradablePair, Side: order.Sell, PositionSide: "BOTH", OrderType: "TAKE_PROFIT", TimeInForce: "GTC", Quantity: 2, Price: 75000, TriggerPrice: 74000, WorkingType: "MARK_PRICE", PriceProtect: true, ReduceOnly: true, ClientAlgoID: "tpOrder1", NewOrderResponseType: "ACK", SelfTradePreventionMode: "EXPIRE_MAKER"},
			exp: &PortfolioMarginAlgoOrderResponse{
				AlgoID:                  3560301,
				ClientAlgoID:            "tpOrder1",
				AlgoType:                "CONDITIONAL",
				OrderType:               "TAKE_PROFIT",
				Symbol:                  "BTCUSD_PERP",
				Side:                    "SELL",
				PositionSide:            "BOTH",
				TimeInForce:             "GTC",
				Quantity:                2,
				AlgoStatus:              "NEW",
				TriggerPrice:            74000,
				Price:                   75000,
				SelfTradePreventionMode: "EXPIRE_MAKER",
				WorkingType:             "MARK_PRICE",
				PriceMatch:              "NONE",
				PriceProtect:            true,
				ReduceOnly:              true,
				CreateTime:              types.Time(time.UnixMilli(1797400800120)),
				UpdateTime:              types.Time(time.UnixMilli(1797400800120)),
			},
		},
		{
			name: "trailingStopMarket",
			arg:  &PortfolioMarginCoinMarginedAlgoOrderRequest{AlgoType: "CONDITIONAL", Symbol: coinmTradablePair, Side: order.Buy, OrderType: "TRAILING_STOP_MARKET", Quantity: 1, ActivatePrice: 60000, CallbackRate: 2},
			exp: &PortfolioMarginAlgoOrderResponse{
				AlgoID:                  3560302,
				ClientAlgoID:            "trailOrder1",
				AlgoType:                "CONDITIONAL",
				OrderType:               "TRAILING_STOP_MARKET",
				Symbol:                  "BTCUSD_PERP",
				Side:                    "BUY",
				PositionSide:            "BOTH",
				TimeInForce:             "GTC",
				Quantity:                1,
				AlgoStatus:              "NEW",
				SelfTradePreventionMode: "NONE",
				WorkingType:             "CONTRACT_PRICE",
				PriceMatch:              "NONE",
				ActivatePrice:           60000,
				CallbackRate:            2,
				CreateTime:              types.Time(time.UnixMilli(1797400800120)),
				UpdateTime:              types.Time(time.UnixMilli(1797400800120)),
			},
		},
		{
			name: "closePosition",
			arg:  &PortfolioMarginCoinMarginedAlgoOrderRequest{AlgoType: "CONDITIONAL", Symbol: coinmTradablePair, Side: order.Sell, OrderType: "STOP_MARKET", TriggerPrice: 60000, ClosePosition: true},
			exp: &PortfolioMarginAlgoOrderResponse{
				AlgoID:                  3560303,
				ClientAlgoID:            "stopOrder1",
				AlgoType:                "CONDITIONAL",
				OrderType:               "STOP_MARKET",
				Symbol:                  "BTCUSD_PERP",
				Side:                    "SELL",
				PositionSide:            "BOTH",
				TimeInForce:             "GTC",
				AlgoStatus:              "TRIGGERED",
				TriggerPrice:            60000,
				SelfTradePreventionMode: "EXPIRE_MAKER",
				WorkingType:             "CONTRACT_PRICE",
				PriceMatch:              "NONE",
				ClosePosition:           true,
				CreateTime:              types.Time(time.UnixMilli(1797400800120)),
				UpdateTime:              types.Time(time.UnixMilli(1797400800120)),
				TriggerTime:             types.Time(time.UnixMilli(1797400800150)),
			},
		},
		{
			name: "priceMatch",
			arg:  &PortfolioMarginCoinMarginedAlgoOrderRequest{AlgoType: "CONDITIONAL", Symbol: coinmTradablePair, Side: order.Buy, OrderType: "STOP", Quantity: 1, TriggerPrice: 62000, PriceMatch: "QUEUE"},
			exp: &PortfolioMarginAlgoOrderResponse{
				AlgoID:                  3560304,
				ClientAlgoID:            "queueStop1",
				AlgoType:                "CONDITIONAL",
				OrderType:               "STOP",
				Symbol:                  "BTCUSD_PERP",
				Side:                    "BUY",
				PositionSide:            "BOTH",
				TimeInForce:             "GTC",
				Quantity:                1,
				AlgoStatus:              "NEW",
				TriggerPrice:            62000,
				SelfTradePreventionMode: "NONE",
				WorkingType:             "CONTRACT_PRICE",
				PriceMatch:              "QUEUE",
				CreateTime:              types.Time(time.UnixMilli(1797400800120)),
				UpdateTime:              types.Time(time.UnixMilli(1797400800120)),
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.NewPortfolioMarginCoinMarginedAlgoOrder(t.Context(), tc.arg)
			require.NoError(t, err, "NewPortfolioMarginCoinMarginedAlgoOrder must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "NewPortfolioMarginCoinMarginedAlgoOrder should decode every field")
				return
			}
			assert.NotZero(t, result.AlgoID, "NewPortfolioMarginCoinMarginedAlgoOrder should return an algo ID")
		})
	}
}

func TestCancelPortfolioMarginCoinMarginedAlgoOrder(t *testing.T) {
	t.Parallel()
	_, err := e.CancelPortfolioMarginCoinMarginedAlgoOrder(t.Context(), 0, "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "CancelPortfolioMarginCoinMarginedAlgoOrder must reject a request without an algo ID")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.CancelPortfolioMarginCoinMarginedAlgoOrder(t.Context(), 3560301, "tpOrder1")
	require.NoError(t, err, "CancelPortfolioMarginCoinMarginedAlgoOrder must not error")
	if mockTests && !e.HTTPRecording {
		assert.Equal(t, &CancelPortfolioMarginAlgoOrderResponse{Complete: true}, result, "CancelPortfolioMarginCoinMarginedAlgoOrder should decode every field")
		return
	}
	assert.True(t, result.Complete, "CancelPortfolioMarginCoinMarginedAlgoOrder should complete")
}

func TestCancelAllPortfolioMarginCoinMarginedAlgoOpenOrders(t *testing.T) {
	t.Parallel()
	_, err := e.CancelAllPortfolioMarginCoinMarginedAlgoOpenOrders(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "CancelAllPortfolioMarginCoinMarginedAlgoOpenOrders must reject an empty symbol")

	t.Run("cancels the algo orders alone", func(t *testing.T) {
		t.Parallel()
		ex := newTradingTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, http.MethodDelete, r.Method, "the request should delete orders")
			assert.Equal(t, "/papi/v1/cm/algo/allOpenOrders", r.URL.Path, "the request should cancel the open algo orders rather than the regular ones")
			_, err := w.Write([]byte(`{"code":200,"msg":"The operation of cancel all open order is done."}`))
			assert.NoError(t, err, "Write should not error")
		})
		_, err := ex.CancelAllPortfolioMarginCoinMarginedAlgoOpenOrders(t.Context(), currency.NewPairWithDelimiter("BTCUSD", "PERP", currency.UnderscoreDelimiter))
		require.NoError(t, err, "CancelAllPortfolioMarginCoinMarginedAlgoOpenOrders must not error")
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	ensureTradablePairs(t)
	result, err := e.CancelAllPortfolioMarginCoinMarginedAlgoOpenOrders(t.Context(), coinmTradablePair)
	require.NoError(t, err, "CancelAllPortfolioMarginCoinMarginedAlgoOpenOrders must not error")
	if mockTests && !e.HTTPRecording {
		assert.Equal(t, &SuccessResponse{Code: 200, Message: "The operation of cancel all open order is done."}, result, "CancelAllPortfolioMarginCoinMarginedAlgoOpenOrders should decode every field")
	}
}

// cmAlgoOrderOpen is the open CM algo order the open algo order fixtures return
func cmAlgoOrderOpen() PortfolioMarginAlgoOrderResponse {
	return PortfolioMarginAlgoOrderResponse{
		AlgoID:                  3560321,
		ClientAlgoID:            "9fKq2RwZcM4sLxJ7bN1pDe",
		AlgoType:                "CONDITIONAL",
		OrderType:               "STOP",
		Symbol:                  "BTCUSD_PERP",
		Side:                    "BUY",
		PositionSide:            "SHORT",
		TimeInForce:             "GTC",
		Quantity:                3,
		AlgoStatus:              "NEW",
		TriggerPrice:            61000,
		SelfTradePreventionMode: "EXPIRE_TAKER",
		WorkingType:             "MARK_PRICE",
		PriceMatch:              "QUEUE",
		PriceProtect:            true,
		CreateTime:              types.Time(time.UnixMilli(1797400800120)),
		UpdateTime:              types.Time(time.UnixMilli(1797400800125)),
	}
}

// cmAlgoOrderTriggered is the CM algo order the order and history fixtures return once its trigger placed an order
func cmAlgoOrderTriggered() PortfolioMarginAlgoOrderDetailResponse {
	exp := PortfolioMarginAlgoOrderDetailResponse{
		PortfolioMarginAlgoOrderResponse: cmAlgoOrderOpen(),
		ActualOrderID:                    "132904817",
		ActualPrice:                      61049.9,
	}
	exp.AlgoStatus = "TRIGGERED"
	exp.UpdateTime = types.Time(time.UnixMilli(1797487200533))
	exp.TriggerTime = types.Time(time.UnixMilli(1797487200500))
	return exp
}

func TestGetPortfolioMarginCoinMarginedAlgoOrder(t *testing.T) {
	t.Parallel()
	_, err := e.GetPortfolioMarginCoinMarginedAlgoOrder(t.Context(), 0, "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "GetPortfolioMarginCoinMarginedAlgoOrder must reject a request without an algo ID")

	t.Run("sends the IDs asked for", func(t *testing.T) {
		t.Parallel()
		testPortfolioMarginAlgoOrderRequests(t, "/papi/v1/cm/algo/algoOrder", (*Exchange).GetPortfolioMarginCoinMarginedAlgoOrder)
	})

	t.Run("returns the order", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetPortfolioMarginCoinMarginedAlgoOrder(t.Context(), 3560321, "")
		require.NoError(t, err, "GetPortfolioMarginCoinMarginedAlgoOrder must not error")
		if mockTests && !e.HTTPRecording {
			exp := cmAlgoOrderTriggered()
			assert.Equal(t, &exp, result, "GetPortfolioMarginCoinMarginedAlgoOrder should decode every field")
		}
	})
}

func TestGetPortfolioMarginCoinMarginedOpenAlgoOrders(t *testing.T) {
	t.Parallel()
	t.Run("sends the symbol and filters asked for under the expected rate limit", func(t *testing.T) {
		t.Parallel()
		testPortfolioMarginOpenAlgoOrderRequests(t, "/papi/v1/cm/algo/openAlgoOrders", currency.NewPairWithDelimiter("BTCUSD", "PERP", currency.UnderscoreDelimiter), "BTCUSD_PERP", portfolioMarginAllCoinMarginedOpenAlgoOrdersWithoutSymbolRate, (*Exchange).GetPortfolioMarginCoinMarginedOpenAlgoOrders)
	})

	t.Run("returns the open orders", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ensureTradablePairs(t)
		for _, tc := range []struct {
			name     string
			symbol   currency.Pair
			algoType AlgoType
			algoID   uint64
			exp      []PortfolioMarginAlgoOrderResponse
		}{
			{name: "symbol", symbol: coinmTradablePair, algoType: "CONDITIONAL", algoID: 3560321, exp: []PortfolioMarginAlgoOrderResponse{cmAlgoOrderOpen()}},
			{
				name: "every symbol",
				exp: []PortfolioMarginAlgoOrderResponse{cmAlgoOrderOpen(), {
					AlgoID:                  1201876,
					ClientAlgoID:            "ethStop1",
					AlgoType:                "CONDITIONAL",
					OrderType:               "STOP_MARKET",
					Symbol:                  "ETHUSD_PERP",
					Side:                    "SELL",
					PositionSide:            "BOTH",
					TimeInForce:             "GTC",
					Quantity:                10,
					AlgoStatus:              "NEW",
					TriggerPrice:            2900,
					SelfTradePreventionMode: "NONE",
					WorkingType:             "CONTRACT_PRICE",
					PriceMatch:              "NONE",
					CreateTime:              types.Time(time.UnixMilli(1797400800120)),
					UpdateTime:              types.Time(time.UnixMilli(1797400800125)),
				}},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				result, err := e.GetPortfolioMarginCoinMarginedOpenAlgoOrders(t.Context(), tc.symbol, tc.algoType, tc.algoID)
				require.NoError(t, err, "GetPortfolioMarginCoinMarginedOpenAlgoOrders must not error")
				if mockTests && !e.HTTPRecording {
					assert.Equal(t, tc.exp, result, "GetPortfolioMarginCoinMarginedOpenAlgoOrders should decode every field")
				}
			})
		}
	})
}

func TestGetPortfolioMarginCoinMarginedAlgoOrderHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetPortfolioMarginCoinMarginedAlgoOrderHistory(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetPortfolioMarginCoinMarginedAlgoOrderHistory must reject a nil request")
	_, err = e.GetPortfolioMarginCoinMarginedAlgoOrderHistory(t.Context(), &PortfolioMarginAlgoOrderHistoryRequest{})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetPortfolioMarginCoinMarginedAlgoOrderHistory must reject an empty symbol")
	startTime, endTime := getTime()
	_, err = e.GetPortfolioMarginCoinMarginedAlgoOrderHistory(t.Context(), &PortfolioMarginAlgoOrderHistoryRequest{Symbol: currency.NewPairWithDelimiter("BTCUSD", "PERP", currency.UnderscoreDelimiter), StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetPortfolioMarginCoinMarginedAlgoOrderHistory must reject a start time after the end time")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ensureTradablePairs(t)
	result, err := e.GetPortfolioMarginCoinMarginedAlgoOrderHistory(t.Context(), &PortfolioMarginAlgoOrderHistoryRequest{Symbol: coinmTradablePair, AlgoID: 3560321, StartTime: startTime, EndTime: endTime, Limit: 10})
	require.NoError(t, err, "GetPortfolioMarginCoinMarginedAlgoOrderHistory must not error")
	if mockTests && !e.HTTPRecording {
		assert.Equal(t, []PortfolioMarginAlgoOrderDetailResponse{cmAlgoOrderTriggered()}, result, "GetPortfolioMarginCoinMarginedAlgoOrderHistory should decode every field")
	}
}

func TestPortfolioMarginAlgoOrderIDParams(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		algoID       uint64
		clientAlgoID string
		exp          url.Values
		err          error
	}{
		{name: "no ID", err: order.ErrOrderIDNotSet},
		{name: "algo ID", algoID: 3560301, exp: url.Values{"algoId": {"3560301"}}},
		{name: "client algo ID", clientAlgoID: "tpOrder1", exp: url.Values{"clientAlgoId": {"tpOrder1"}}},
		{name: "both IDs", algoID: 3560301, clientAlgoID: "tpOrder1", exp: url.Values{"algoId": {"3560301"}, "clientAlgoId": {"tpOrder1"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params, err := portfolioMarginAlgoOrderIDParams(tc.algoID, tc.clientAlgoID)
			require.ErrorIs(t, err, tc.err, "portfolioMarginAlgoOrderIDParams must return the expected error")
			assert.Equal(t, tc.exp, params, "portfolioMarginAlgoOrderIDParams should return the expected parameters")
		})
	}
}

func TestPortfolioMarginAlgoOrderHistoryParams(t *testing.T) {
	t.Parallel()
	cmPair := currency.NewPairWithDelimiter("BTCUSD", "PERP", currency.UnderscoreDelimiter)
	startTime, endTime := time.UnixMilli(1744103854944), time.UnixMilli(1744190254944)
	for _, tc := range []struct {
		name string
		arg  *PortfolioMarginAlgoOrderHistoryRequest
		a    asset.Item
		exp  url.Values
		err  error
	}{
		{name: "nil request", a: asset.CoinMarginedFutures, err: common.ErrNilPointer},
		{name: "empty symbol", arg: &PortfolioMarginAlgoOrderHistoryRequest{AlgoID: 3560321}, a: asset.CoinMarginedFutures, err: currency.ErrCurrencyPairEmpty},
		{name: "start after end", arg: &PortfolioMarginAlgoOrderHistoryRequest{Symbol: cmPair, StartTime: endTime, EndTime: startTime}, a: asset.CoinMarginedFutures, err: common.ErrStartAfterEnd},
		{name: "symbol alone", arg: &PortfolioMarginAlgoOrderHistoryRequest{Symbol: cmPair}, a: asset.CoinMarginedFutures, exp: url.Values{"symbol": {"BTCUSD_PERP"}}},
		{name: "start time alone", arg: &PortfolioMarginAlgoOrderHistoryRequest{Symbol: cmPair, StartTime: startTime}, a: asset.CoinMarginedFutures, exp: url.Values{"symbol": {"BTCUSD_PERP"}, "startTime": {"1744103854944"}}},
		{
			name: "CM every parameter",
			arg:  &PortfolioMarginAlgoOrderHistoryRequest{Symbol: cmPair, AlgoID: 3560321, StartTime: startTime, EndTime: endTime, Limit: 1000},
			a:    asset.CoinMarginedFutures,
			exp:  url.Values{"symbol": {"BTCUSD_PERP"}, "algoId": {"3560321"}, "startTime": {"1744103854944"}, "endTime": {"1744190254944"}, "limit": {"1000"}},
		},
		{
			name: "UM every parameter",
			arg:  &PortfolioMarginAlgoOrderHistoryRequest{Symbol: currency.NewBTCUSDT(), AlgoID: 2146760, StartTime: startTime, EndTime: endTime, Limit: 10},
			a:    asset.USDTMarginedFutures,
			exp:  url.Values{"symbol": {"BTCUSDT"}, "algoId": {"2146760"}, "startTime": {"1744103854944"}, "endTime": {"1744190254944"}, "limit": {"10"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params, err := e.portfolioMarginAlgoOrderHistoryParams(tc.arg, tc.a)
			require.ErrorIs(t, err, tc.err, "portfolioMarginAlgoOrderHistoryParams must return the expected error")
			assert.Equal(t, tc.exp, params, "portfolioMarginAlgoOrderHistoryParams should return the expected parameters")
		})
	}
}
