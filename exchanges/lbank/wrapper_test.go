package lbank

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/common/key"
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/order/limits"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/deposit"
	"github.com/thrasher-corp/gocryptotrader/exchanges/fundingrate"
	"github.com/thrasher-corp/gocryptotrader/exchanges/futures"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/margin"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	"github.com/thrasher-corp/gocryptotrader/exchanges/trade"
	"github.com/thrasher-corp/gocryptotrader/portfolio/withdraw"
	"github.com/thrasher-corp/gocryptotrader/types"
)

// newTestExchangeConfig returns a copy of LBank's test configuration
func newTestExchangeConfig(t *testing.T) *config.Exchange {
	t.Helper()
	raw, err := testExchangeConfig()
	require.NoError(t, err, "testExchangeConfig must not error")
	exchCfg := new(config.Exchange)
	require.NoError(t, json.Unmarshal(raw, exchCfg), "Unmarshal must decode the test configuration")
	return exchCfg
}

func TestSetDefaults(t *testing.T) {
	t.Parallel()
	// Instances carrying limiters of their own would together exceed LBank's limits
	t.Run("rate limits shared across instances", func(t *testing.T) {
		t.Parallel()
		first, second := new(Exchange), new(Exchange)
		first.SetDefaults()
		second.SetDefaults()
		firstLimits := first.Requester.GetRateLimiterDefinitions()
		secondLimits := second.Requester.GetRateLimiterDefinitions()
		require.Len(t, firstLimits, len(rateLimits), "SetDefaults must install every endpoint limit")
		require.Len(t, secondLimits, len(rateLimits), "SetDefaults must install every endpoint limit")
		for epl, limiter := range firstLimits {
			assert.Truef(t, limiter.SharesBudgetWith(secondLimits[epl]), "Endpoint limit %d should draw on the same budget in both instances", epl)
		}
	})
}

func TestSetup(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		secret string
		exp    bool
	}{
		{name: "HmacSHA256 secret", secret: "093F44F700FC48F17DDB67390C895CE5", exp: true},
		{name: "unparsable RSA secret", secret: "MII!!not a key", exp: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			exch := newTestExchangeConfig(t)
			exch.API.AuthenticatedSupport = true
			exch.API.AuthenticatedWebsocketSupport = true
			exch.API.Credentials.Key = testAPIKey
			exch.API.Credentials.Secret = tc.secret
			ex := new(Exchange)
			ex.SetDefaults()
			ex.Websocket = sharedtestvalues.NewTestWebsocket()
			ex.Accounts = accounts.MustNewAccounts(ex.GetBase())
			require.NoError(t, ex.Setup(exch), "Setup must not error")
			assert.Equal(t, tc.exp, ex.API.AuthenticatedSupport, "Setup should keep authentication only for a secret it can sign with")
			assert.Equal(t, tc.exp, ex.API.AuthenticatedWebsocketSupport, "Setup should keep websocket authentication only for a secret it can sign with")
		})
	}

	t.Run("disabled exchange", func(t *testing.T) {
		t.Parallel()
		exch := newTestExchangeConfig(t)
		exch.Enabled = false
		ex := new(Exchange)
		ex.SetDefaults()
		require.NoError(t, ex.Setup(exch), "Setup must not error for a disabled exchange")
		assert.False(t, ex.IsEnabled(), "Setup should disable the exchange")
	})

	// Only a configuration enabling the contracts enables them, as they are off by default
	for _, tc := range []struct {
		name  string
		pairs string
		exp   error
	}{
		{
			name:  "configuration saved before contracts were supported",
			pairs: `{"requestFormat":{"delimiter":"_"},"configFormat":{"delimiter":"_"},"useGlobalFormat":true,"pairs":{"spot":{"assetEnabled":true,"enabled":"btc_usdt","available":"btc_usdt"}}}`,
			exp:   asset.ErrNotEnabled,
		},
		{
			name:  "contracts disabled with a pair enabled",
			pairs: `{"pairs":{"spot":{"assetEnabled":true,"enabled":"btc_usdt","available":"btc_usdt"},"usdtmarginedfutures":{"assetEnabled":false,"enabled":"BTC-USDT","available":"BTC-USDT"}}}`,
			exp:   asset.ErrNotEnabled,
		},
		{
			name:  "contracts enabled",
			pairs: `{"pairs":{"spot":{"assetEnabled":true,"enabled":"btc_usdt","available":"btc_usdt"},"usdtmarginedfutures":{"assetEnabled":true,"enabled":"BTC-USDT","available":"BTC-USDT"}}}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			exch := newTestExchangeConfig(t)
			exch.CurrencyPairs = new(currency.PairsManager)
			require.NoError(t, json.Unmarshal([]byte(tc.pairs), exch.CurrencyPairs), "Unmarshal must decode the configured pairs")
			ex := new(Exchange)
			ex.SetDefaults()
			ex.Websocket = sharedtestvalues.NewTestWebsocket()
			ex.Accounts = accounts.MustNewAccounts(ex.GetBase())
			require.NoError(t, ex.Setup(exch), "Setup must not error")
			assert.ErrorIs(t, ex.CurrencyPairs.IsAssetEnabled(asset.USDTMarginedFutures), tc.exp, "Setup should enable the contracts only when the configuration does")
			assert.ErrorIs(t, exch.CurrencyPairs.IsAssetEnabled(asset.USDTMarginedFutures), tc.exp, "Setup should store the contracts in the configuration as set up")
		})
	}
}

func TestFetchTradablePairs(t *testing.T) { //nolint:tparallel // Cases share the package exchange and run in order
	t.Parallel()
	t.Run("unsupported asset", func(t *testing.T) {
		_, err := e.FetchTradablePairs(t.Context(), asset.Margin)
		require.ErrorIs(t, err, asset.ErrNotSupported, "FetchTradablePairs must reject an asset LBank doesn't trade")
	})

	var spot currency.Pairs
	checkSpot := func(t *testing.T) {
		t.Helper()
		if mockTests {
			exp := currency.Pairs{
				currency.NewPairWithDelimiter("btc", "usdt", currency.UnderscoreDelimiter),
				currency.NewPairWithDelimiter("eth", "usdt", currency.UnderscoreDelimiter),
				currency.NewPairWithDelimiter("btc3l", "usdt", currency.UnderscoreDelimiter),
			}
			assert.Equal(t, exp, spot, "FetchTradablePairs should return every spot pair")
			return
		}
		assert.True(t, spot.Contains(currency.NewBTCUSDT(), false), "FetchTradablePairs should return BTC-USDT spot")
	}
	t.Run("spot", func(t *testing.T) {
		var err error
		spot, err = e.FetchTradablePairs(t.Context(), asset.Spot)
		require.NoError(t, err, "FetchTradablePairs must not error for spot")
		checkSpot(t)
	})

	t.Run("contracts", func(t *testing.T) {
		contracts, err := e.FetchTradablePairs(t.Context(), asset.USDTMarginedFutures)
		require.NoError(t, err, "FetchTradablePairs must not error for contracts")
		if mockTests {
			exp := currency.Pairs{currency.NewPair(currency.NewCode("BTC"), currency.NewCode("USDT")), currency.NewPair(currency.NewCode("ETH"), currency.NewCode("USDT"))}
			assert.Equal(t, exp, contracts, "FetchTradablePairs should return every contract's pair")
			return
		}
		assert.True(t, contracts.Contains(currency.NewBTCUSDT(), false), "FetchTradablePairs should return the BTC-USDT contract")
	})

	t.Run("spot pairs after the contracts", checkSpot)
}

func TestUpdateTradablePairs(t *testing.T) {
	t.Parallel()
	for _, contractsEnabled := range []bool{false, true} {
		t.Run("contracts enabled "+strconv.FormatBool(contractsEnabled), func(t *testing.T) {
			t.Parallel()
			ex := newTestExchange(t)
			for _, p := range []*currency.PairsManager{&ex.CurrencyPairs, ex.Config.CurrencyPairs} {
				require.NoError(t, p.SetAssetEnabled(asset.USDTMarginedFutures, contractsEnabled), "SetAssetEnabled must not error")
			}
			require.NoError(t, ex.UpdateTradablePairs(t.Context()), "UpdateTradablePairs must not error")
			spot, err := ex.GetAvailablePairs(asset.Spot)
			require.NoError(t, err, "GetAvailablePairs must not error for spot")
			contracts, err := ex.GetAvailablePairs(asset.USDTMarginedFutures)
			require.NoError(t, err, "GetAvailablePairs must not error for contracts")
			if mockTests {
				assert.Len(t, spot, 3, "UpdateTradablePairs should store every spot pair")
				assert.Len(t, contracts, 2, "UpdateTradablePairs should store every contract's pair")
			}
			assert.True(t, spot.Contains(spotTestPair, true), "UpdateTradablePairs should store BTC-USDT spot")
			assert.True(t, contracts.Contains(futuresTestPair, true), "UpdateTradablePairs should store the BTC-USDT contract")
			var exp error
			if !contractsEnabled {
				exp = asset.ErrNotEnabled
			}
			assert.ErrorIs(t, ex.CurrencyPairs.IsAssetEnabled(asset.USDTMarginedFutures), exp, "UpdateTradablePairs should leave the contracts enabled or disabled")
			assert.ErrorIs(t, ex.Config.CurrencyPairs.IsAssetEnabled(asset.USDTMarginedFutures), exp, "UpdateTradablePairs should leave the configuration's contracts enabled or disabled")
		})
	}

	// A disabled asset whose pairs fail to load, as the contracts' do while LBank's contract API is down, keeps the pairs
	// it has without failing the update, while an enabled asset's failure fails it
	for _, tc := range []struct {
		name   string
		status int
		body   string
		err    error
	}{
		{name: "contract instruments refused", status: http.StatusForbidden, body: "Forbidden", err: request.ErrBadStatus},
		{name: "no contract instruments", status: http.StatusOK, body: `{"data":[],"error_code":0,"msg":"Success","result":"true","success":true}`, err: currency.ErrCurrencyPairsEmpty},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, contractsEnabled := range []bool{false, true} {
				t.Run("contracts enabled "+strconv.FormatBool(contractsEnabled), func(t *testing.T) {
					t.Parallel()
					var instrumentRequests atomic.Int64
					ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						switch r.URL.Path {
						case "/v2/currencyPairs.do":
							writeResponse(t, w, `{"result":"true","data":["btc_usdt","eth_usdt"],"error_code":0,"ts":1}`)
						case "/cfd/openApi/v1/pub/instrument":
							instrumentRequests.Add(1)
							w.WriteHeader(tc.status)
							writeResponse(t, w, tc.body)
						default:
							assert.Failf(t, "the test server should receive only pair requests", "not %s %s", r.Method, r.URL.Path)
							http.NotFound(w, r)
						}
					}))
					require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.USDTMarginedFutures, contractsEnabled), "SetAssetEnabled must not error")
					before, err := ex.GetAvailablePairs(asset.USDTMarginedFutures)
					require.NoError(t, err, "GetAvailablePairs must not error for contracts")

					err = ex.UpdateTradablePairs(t.Context())
					assert.Positive(t, instrumentRequests.Load(), "UpdateTradablePairs should request the contracts' instruments")
					if contractsEnabled {
						require.ErrorIs(t, err, tc.err, "UpdateTradablePairs must report an enabled asset's failure")
						return
					}
					require.NoError(t, err, "UpdateTradablePairs must not error when only a disabled asset fails")
					spot, err := ex.GetAvailablePairs(asset.Spot)
					require.NoError(t, err, "GetAvailablePairs must not error for spot")
					assert.Equal(t, currency.Pairs{spotTestPair, currency.NewPairWithDelimiter("eth", "usdt", currency.UnderscoreDelimiter)}, spot, "UpdateTradablePairs should store the spot pairs")
					contracts, err := ex.GetAvailablePairs(asset.USDTMarginedFutures)
					require.NoError(t, err, "GetAvailablePairs must not error for contracts")
					assert.Equal(t, before, contracts, "UpdateTradablePairs should keep the contracts' pairs")
				})
			}
		})
	}
}

func TestUpdateTickers(t *testing.T) { //nolint:tparallel // Cases share one exchange and run in order, before its stored tickers are checked
	t.Parallel()
	ex := newTestExchange(t)
	t.Run("unsupported asset", func(t *testing.T) {
		require.ErrorIs(t, ex.UpdateTickers(t.Context(), asset.Margin), asset.ErrNotSupported, "UpdateTickers must reject an asset LBank doesn't trade")
	})

	for _, a := range ex.GetAssetTypes(true) {
		t.Run(a.String(), func(t *testing.T) {
			require.NoErrorf(t, ex.UpdateTickers(t.Context(), a), "UpdateTickers must not error for %s", a)
		})
	}
	spot, err := ticker.GetTicker(ex.Name, spotTestPair, asset.Spot)
	require.NoError(t, err, "UpdateTickers must store the spot ticker")
	contract, err := ticker.GetTicker(ex.Name, futuresTestPair, asset.USDTMarginedFutures)
	require.NoError(t, err, "UpdateTickers must store the contract ticker")
	if !mockTests {
		assert.Positive(t, spot.Last, "UpdateTickers should store a spot price")
		assert.Positive(t, contract.Last, "UpdateTickers should store a contract price")
		return
	}
	exp := &ticker.Price{
		ExchangeName: ex.Name, Pair: spot.Pair, AssetType: asset.Spot,
		Last: 80796.78, High: 81092.52, Low: 79270.99, BaseVolume: 2863.0684, QuoteVolume: 230249026.95, PercentChange24Hour: 0.04,
		LastUpdated: time.UnixMilli(1792890784417),
	}
	assert.Equal(t, exp, spot, "UpdateTickers should store the spot ticker")
	assert.True(t, spot.Pair.Equal(spotTestPair), "UpdateTickers should store the enabled spot pair's ticker")
	exp = &ticker.Price{
		ExchangeName: ex.Name, Pair: contract.Pair, AssetType: asset.USDTMarginedFutures,
		Last: 80766, High: 81073.2, Low: 79195.9, Open24Hour: 80710, BaseVolume: 3718.8446, QuoteVolume: 298925536.6276579,
		MarkPrice: 80766, IndexPrice: 80796.6, LastUpdated: time.Unix(1792890789, 0),
	}
	assert.Equal(t, exp, contract, "UpdateTickers should store the contract ticker")
	assert.True(t, contract.Pair.Equal(futuresTestPair), "UpdateTickers should store the enabled contract's ticker")
}

func TestUpdateTicker(t *testing.T) { //nolint:tparallel // Cases share one exchange and run in order
	t.Parallel()
	ex := newTestExchange(t)
	t.Run("empty pair", func(t *testing.T) {
		_, err := ex.UpdateTicker(t.Context(), currency.EMPTYPAIR, asset.Spot)
		require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "UpdateTicker must require a pair")
	})

	t.Run("unsupported asset", func(t *testing.T) {
		_, err := ex.UpdateTicker(t.Context(), spotTestPair, asset.Margin)
		require.ErrorIs(t, err, asset.ErrNotSupported, "UpdateTicker must reject an asset LBank doesn't trade")
	})

	t.Run("spot", func(t *testing.T) {
		result, err := ex.UpdateTicker(t.Context(), spotTestPair, asset.Spot)
		require.NoError(t, err, "UpdateTicker must not error for spot")
		if mockTests {
			exp := &ticker.Price{
				ExchangeName: ex.Name, Pair: spotTestPair, AssetType: asset.Spot,
				Last: 80796.78, High: 81092.52, Low: 79270.99, BaseVolume: 2863.0685, QuoteVolume: 230249030.18, PercentChange24Hour: 0.04,
				LastUpdated: time.UnixMilli(1792890786820),
			}
			assert.Equal(t, exp, result, "UpdateTicker should return the spot ticker")
		} else {
			assert.Positive(t, result.Last, "UpdateTicker should return a spot price")
		}
	})

	// The standard ticker endpoint refuses a leveraged token, which UpdateTicker then asks its own endpoint for
	t.Run("leveraged token", func(t *testing.T) {
		leveraged := currency.NewPairWithDelimiter("btc3l", "usdt", currency.UnderscoreDelimiter)
		result, err := ex.UpdateTicker(t.Context(), leveraged, asset.Spot)
		require.NoError(t, err, "UpdateTicker must not error for a leveraged token")
		if mockTests {
			exp := &ticker.Price{
				ExchangeName: ex.Name, Pair: leveraged, AssetType: asset.Spot,
				Last: 2.678543, High: 2.721474, Low: 2.536929, BaseVolume: 112529.32, QuoteVolume: 300017.7961, PercentChange24Hour: 0.03,
				LastUpdated: time.UnixMilli(1792890787880),
			}
			assert.Equal(t, exp, result, "UpdateTicker should return the leveraged token's ticker")
		} else {
			assert.Positive(t, result.Last, "UpdateTicker should return the leveraged token's price")
		}
	})

	t.Run("contract", func(t *testing.T) {
		result, err := ex.UpdateTicker(t.Context(), futuresTestPair, asset.USDTMarginedFutures)
		require.NoError(t, err, "UpdateTicker must not error for a contract")
		if mockTests {
			exp := &ticker.Price{
				ExchangeName: ex.Name, Pair: futuresTestPair, AssetType: asset.USDTMarginedFutures,
				Last: 80766, High: 81073.2, Low: 79195.9, Open24Hour: 80710, BaseVolume: 3718.8446, QuoteVolume: 298925536.6276579,
				MarkPrice: 80766, IndexPrice: 80796.6, LastUpdated: time.Unix(1792890789, 0),
			}
			assert.Equal(t, exp, result, "UpdateTicker should return the contract ticker")
		} else {
			assert.Positive(t, result.Last, "UpdateTicker should return a contract price")
		}
	})

	t.Run("unlisted contract", func(t *testing.T) {
		_, err := ex.UpdateTicker(t.Context(), currency.NewPair(currency.NewCode("NOPE"), currency.USDT), asset.USDTMarginedFutures)
		assert.ErrorIs(t, err, ticker.ErrTickerNotFound, "UpdateTicker should report a contract LBank doesn't list")
	})
}

func TestUpdateOrderbook(t *testing.T) { //nolint:tparallel // Cases share one exchange and run in order
	t.Parallel()
	ex := newTestExchange(t)
	t.Run("empty pair", func(t *testing.T) {
		_, err := ex.UpdateOrderbook(t.Context(), currency.EMPTYPAIR, asset.Spot)
		require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "UpdateOrderbook must require a pair")
	})

	t.Run("unsupported asset", func(t *testing.T) {
		_, err := ex.UpdateOrderbook(t.Context(), spotTestPair, asset.Options)
		require.ErrorIs(t, err, asset.ErrNotSupported, "UpdateOrderbook must reject an asset LBank doesn't trade")
	})

	t.Run("spot", func(t *testing.T) {
		result, err := ex.UpdateOrderbook(t.Context(), spotTestPair, asset.Spot)
		require.NoError(t, err, "UpdateOrderbook must not error for spot")
		if mockTests {
			require.Len(t, result.Asks, orderbookDepth, "UpdateOrderbook must store every ask level fetched")
			require.Len(t, result.Bids, orderbookDepth, "UpdateOrderbook must store every bid level fetched")
			require.NotZero(t, result.InsertedAt, "UpdateOrderbook must record when the book was stored")
			result.Asks, result.Bids, result.InsertedAt = result.Asks[:1], result.Bids[:1], time.Time{}
			exp := &orderbook.Book{
				Exchange: ex.Name, Pair: spotTestPair, Asset: asset.Spot,
				Asks:              orderbook.Levels{{Price: 80966.61, Amount: 2.50266}},
				Bids:              orderbook.Levels{{Price: 80966.6, Amount: 6.19313}},
				LastUpdated:       time.UnixMilli(1792897789848),
				ValidateOrderbook: true,
				RestSnapshot:      true,
			}
			assert.Equal(t, exp, result, "UpdateOrderbook should store the spot book")
		} else {
			assert.NotEmpty(t, result.Asks, "UpdateOrderbook should store asks")
		}
	})

	t.Run("contract", func(t *testing.T) {
		result, err := ex.UpdateOrderbook(t.Context(), futuresTestPair, asset.USDTMarginedFutures)
		require.NoError(t, err, "UpdateOrderbook must not error for a contract")
		require.NotZero(t, result.LastUpdated, "UpdateOrderbook must date the contract book")
		require.NotZero(t, result.InsertedAt, "UpdateOrderbook must record when the book was stored")
		if !mockTests {
			assert.NotEmpty(t, result.Asks, "UpdateOrderbook should store asks")
			return
		}
		require.Len(t, result.Asks, orderbookDepth, "UpdateOrderbook must store every contract ask level fetched")
		require.Len(t, result.Bids, orderbookDepth, "UpdateOrderbook must store every contract bid level fetched")
		result.Asks, result.Bids, result.LastUpdated, result.InsertedAt = result.Asks[:1], result.Bids[:1], time.Time{}, time.Time{}
		exp := &orderbook.Book{
			Exchange: ex.Name, Pair: futuresTestPair, Asset: asset.USDTMarginedFutures,
			Asks:              orderbook.Levels{{Price: 80940, Amount: 10.3864, OrderCount: 1}},
			Bids:              orderbook.Levels{{Price: 80939.9, Amount: 14.7768, OrderCount: 2}},
			ValidateOrderbook: true,
			RestSnapshot:      true,
		}
		assert.Equal(t, exp, result, "UpdateOrderbook should store the contract book")
	})
}

func TestUpdateAccountBalances(t *testing.T) { //nolint:tparallel // Cases share the package exchange and run in order
	t.Parallel()
	t.Run("contracts", func(t *testing.T) {
		_, err := e.UpdateAccountBalances(t.Context(), asset.USDTMarginedFutures)
		require.ErrorIs(t, err, asset.ErrNotSupported, "UpdateAccountBalances must reject an asset LBank has no balances for")
	})

	t.Run("spot", func(t *testing.T) {
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.UpdateAccountBalances(t.Context(), asset.Spot)
		require.NoError(t, err, "UpdateAccountBalances must not error")
		if !mockTests {
			assert.NotEmpty(t, result, "UpdateAccountBalances should return the account's balances")
			return
		}
		require.Len(t, result, 1, "UpdateAccountBalances must return the spot account")
		for c, b := range result[0].Balances {
			require.NotZerof(t, b.UpdatedAt, "UpdateAccountBalances must date the %s balance", c)
			b.UpdatedAt = time.Time{}
			result[0].Balances[c] = b
		}
		usdt, btc, eth := currency.NewCode("usdt"), currency.NewCode("btc"), currency.NewCode("eth")
		exp := accounts.SubAccounts{{
			AssetType: asset.Spot,
			Balances: accounts.CurrencyBalances{
				usdt: {Currency: usdt, Total: 1000, Free: 1000},
				btc:  {Currency: btc, Total: 0.012, Hold: 0.002, Free: 0.01},
				eth:  {Currency: eth, Total: 0.1, Free: 0.1},
			},
		}}
		assert.Equal(t, exp, result, "UpdateAccountBalances should return every balance")
	})
}

func TestGetAccountFundingHistory(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetAccountFundingHistory(t.Context())
	require.NoError(t, err, "GetAccountFundingHistory must not error")
	if !mockTests {
		assert.NotNil(t, result, "GetAccountFundingHistory should return the account's history")
		return
	}
	exp := []exchange.FundingHistory{
		{
			ExchangeName: e.Name, Status: "successful", TransferID: "081e4e9351dd0274922168da5f2d14ea6c495b1c3b440244f4a6dd9fe196bf2b",
			Timestamp: time.UnixMilli(1649012310000), Currency: "usdt", Amount: 9, TransferType: "deposit",
			CryptoToAddress: "TYASr5UV6HEcXatwdFQfmLVUqQQQMUxHLS", CryptoTxID: "081e4e9351dd0274922168da5f2d14ea6c495b1c3b440244f4a6dd9fe196bf2b", CryptoChain: "trc20",
		},
		{
			ExchangeName: e.Name, Status: "completed", TransferID: "1902194", Timestamp: time.UnixMilli(1649014002000), Currency: "usdt",
			Amount: 2, Fee: 1, TransferType: "withdrawal", CryptoToAddress: "TBjrW5JHDyPZjFc5nrRMhRWUDaJmhGhmD6",
			CryptoTxID: "47eeee2763ad49b8817524dacfa7d092fb58f8b0ab7e5d25473314df1a793c3d", CryptoChain: "trc20",
		},
	}
	assert.Equal(t, exp, result, "GetAccountFundingHistory should return the deposits and withdrawals")
}

func TestGetWithdrawalsHistory(t *testing.T) { //nolint:tparallel // Cases share the package exchange and run in order
	t.Parallel()
	t.Run("contracts", func(t *testing.T) {
		_, err := e.GetWithdrawalsHistory(t.Context(), currency.USDT, asset.USDTMarginedFutures)
		require.ErrorIs(t, err, asset.ErrNotSupported, "GetWithdrawalsHistory must reject an asset other than spot")
	})

	t.Run("spot", func(t *testing.T) {
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetWithdrawalsHistory(t.Context(), currency.USDT, asset.Spot)
		require.NoError(t, err, "GetWithdrawalsHistory must not error")
		if !mockTests {
			assert.NotNil(t, result, "GetWithdrawalsHistory should return the account's withdrawals")
			return
		}
		exp := []exchange.WithdrawalHistory{{
			Status: "completed", TransferID: "1902194", Timestamp: time.UnixMilli(1649014002000), Currency: "usdt", Amount: 2, Fee: 1,
			TransferType: "withdrawal", CryptoToAddress: "TBjrW5JHDyPZjFc5nrRMhRWUDaJmhGhmD6",
			CryptoTxID: "47eeee2763ad49b8817524dacfa7d092fb58f8b0ab7e5d25473314df1a793c3d", CryptoChain: "trc20",
		}}
		assert.Equal(t, exp, result, "GetWithdrawalsHistory should return the coin's withdrawals")
	})
}

func TestDepositStatus(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		status string
		exp    string
	}{
		{name: "applying", status: "1", exp: "applying"},
		{name: "successful", status: "2", exp: "successful"},
		{name: "failed", status: "3", exp: "failed"},
		{name: "cancelled", status: "4", exp: "cancelled"},
		{name: "transfer", status: "5", exp: "transfer"},
		{name: "undocumented", status: "9", exp: "9"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, depositStatus(tc.status), "depositStatus should describe status %s", tc.status)
		})
	}
}

func TestWithdrawalStatus(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		status string
		exp    string
	}{
		{name: "applying", status: "1", exp: "applying"},
		{name: "cancelled", status: "2", exp: "cancelled"},
		{name: "failed", status: "3", exp: "failed"},
		{name: "completed", status: "4", exp: "completed"},
		{name: "undocumented", status: "5", exp: "5"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, withdrawalStatus(tc.status), "withdrawalStatus should describe status %s", tc.status)
		})
	}
}

func TestGetRecentTrades(t *testing.T) { //nolint:tparallel // Cases share the package exchange and run in order
	t.Parallel()
	t.Run("contracts", func(t *testing.T) {
		_, err := e.GetRecentTrades(t.Context(), futuresTestPair, asset.USDTMarginedFutures)
		require.ErrorIs(t, err, asset.ErrNotSupported, "GetRecentTrades must reject contracts, whose trades LBank doesn't serve")
	})

	t.Run("spot", func(t *testing.T) {
		result, err := e.GetRecentTrades(t.Context(), spotTestPair, asset.Spot)
		require.NoError(t, err, "GetRecentTrades must not error")
		if !mockTests {
			assert.NotEmpty(t, result, "GetRecentTrades should return trades")
			return
		}
		require.Len(t, result, maxTradesSize, "GetRecentTrades must return every trade fetched")
		assert.True(t, slices.IsSortedFunc(result, func(a, b trade.Data) int { return a.Timestamp.Compare(b.Timestamp) }), "GetRecentTrades should return the trades oldest first")
		exp := trade.Data{
			Exchange: e.Name, TID: "49d0ef5069d3470490167f6dd00e7799", CurrencyPair: spotTestPair, AssetType: asset.Spot, Side: order.Buy, Price: 80940.84,
			Amount: 0.00002, Timestamp: time.UnixMilli(1792897604196),
		}
		assert.Equal(t, exp, result[0], "GetRecentTrades should return the oldest trade first")
	})
}

func TestTradeData(t *testing.T) {
	t.Parallel()
	// LBank marks a trade at the ask, where the buyer took liquidity, with isBuyerMaker
	for _, tc := range []struct {
		name string
		in   TradeResponse
		exp  trade.Data
	}{
		{
			name: "trade at the ask",
			in:   TradeResponse{ID: "4f9ff15a834f4fec8b9e77393e01b9c0", Price: 80966.9, Quantity: 0.00328, Time: types.Time(time.UnixMilli(1792897777298)), IsBuyerMaker: true},
			exp: trade.Data{
				Exchange: e.Name, TID: "4f9ff15a834f4fec8b9e77393e01b9c0", CurrencyPair: spotTestPair, AssetType: asset.Spot, Side: order.Buy, Price: 80966.9,
				Amount: 0.00328, Timestamp: time.UnixMilli(1792897777298),
			},
		},
		{
			name: "trade at the bid",
			in:   TradeResponse{ID: "1356e49b40fa4c0993da1ac2794721d0", Price: 80966.61, Quantity: 0.00021, Time: types.Time(time.UnixMilli(1792897776502))},
			exp: trade.Data{
				Exchange: e.Name, TID: "1356e49b40fa4c0993da1ac2794721d0", CurrencyPair: spotTestPair, AssetType: asset.Spot, Side: order.Sell, Price: 80966.61,
				Amount: 0.00021, Timestamp: time.UnixMilli(1792897776502),
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, e.tradeData(&tc.in, spotTestPair), "tradeData should map trade %s", tc.in.ID)
		})
	}
}

// historicTradesVenue serves trades the way LBank's trades endpoint does: up to size trades strictly after the time
// given, oldest first. It refuses a time it was already asked for, so a pager that stops advancing fails rather than
// hangs
type historicTradesVenue struct {
	mu     sync.Mutex
	trades []TradeResponse
	asked  map[string]bool
	times  []int64
}

func (v *historicTradesVenue) handler(t *testing.T) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		after, err := strconv.ParseInt(r.URL.Query().Get("time"), 10, 64)
		if !assert.NoError(t, err, "the pager should ask for trades after a time in milliseconds") {
			http.Error(w, "bad time", http.StatusBadRequest)
			return
		}
		size, err := strconv.Atoi(r.URL.Query().Get("size"))
		if !assert.NoError(t, err, "the pager should send a size") {
			http.Error(w, "bad size", http.StatusBadRequest)
			return
		}
		v.mu.Lock()
		defer v.mu.Unlock()
		if v.asked == nil {
			v.asked = make(map[string]bool)
		}
		if v.asked[r.URL.Query().Get("time")] {
			assert.Failf(t, "repeated page", "the pager asked for the trades after %d again", after)
			http.Error(w, "repeated page", http.StatusBadRequest)
			return
		}
		v.asked[r.URL.Query().Get("time")] = true
		v.times = append(v.times, after)
		page := make([]string, 0, size)
		for i := range v.trades {
			if v.trades[i].Time.Time().UnixMilli() <= after {
				continue
			}
			if len(page) == size {
				break
			}
			page = append(page, fmt.Sprintf(`{"quoteQty":%v,"price":%v,"qty":%v,"id":%q,"time":%d,"isBuyerMaker":%v}`,
				v.trades[i].QuoteQuantity, v.trades[i].Price, v.trades[i].Quantity, v.trades[i].ID, v.trades[i].Time.Time().UnixMilli(), v.trades[i].IsBuyerMaker))
		}
		writeResponse(t, w, `{"result":"true","data":[`+strings.Join(page, ",")+`],"error_code":0}`)
	}
}

// historicTrades returns a trade a millisecond from the start for each count, the trades at one millisecond sharing it.
// The trades at one millisecond share a price too, and prices repeat every ten milliseconds, so only their IDs tell trades
// apart
func historicTrades(start time.Time, counts ...int) []TradeResponse {
	var trades []TradeResponse
	for ms, count := range counts {
		for range count {
			price := float64(ms%10 + 1)
			trades = append(trades, TradeResponse{
				ID:            strconv.Itoa(len(trades)),
				Price:         price,
				Quantity:      0.5,
				QuoteQuantity: price / 2,
				Time:          types.Time(start.Add(time.Duration(ms) * time.Millisecond)),
				IsBuyerMaker:  len(trades)%2 == 0,
			})
		}
	}
	return trades
}

func TestGetHistoricTrades(t *testing.T) {
	t.Parallel()
	start := time.UnixMilli(1792884094000)
	t.Run("start after the end", func(t *testing.T) {
		t.Parallel()
		_, err := e.GetHistoricTrades(t.Context(), spotTestPair, asset.Spot, start, start.Add(-time.Minute))
		require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetHistoricTrades must reject a start after the end")
	})

	t.Run("contracts", func(t *testing.T) {
		t.Parallel()
		_, err := e.GetHistoricTrades(t.Context(), futuresTestPair, asset.USDTMarginedFutures, start, start.Add(time.Minute))
		require.ErrorIs(t, err, asset.ErrNotSupported, "GetHistoricTrades must reject contracts, whose trades LBank doesn't serve")
	})

	t.Run("pages", func(t *testing.T) {
		t.Parallel()
		// A trade before the start, 499 trades, 3 sharing the millisecond the first full page ends on, 600 more, and a
		// trade after the end
		counts := append([]int{1}, make([]int, 1102)...)
		for i := 1; i < len(counts); i++ {
			counts[i] = 1
		}
		counts[500] = 3
		venue := &historicTradesVenue{trades: historicTrades(start.Add(-time.Millisecond), counts...)}
		ex := newTestServerExchange(t, venue.handler(t))
		end := start.Add(time.Duration(len(counts)-3) * time.Millisecond)
		result, err := ex.GetHistoricTrades(t.Context(), spotTestPair, asset.Spot, start, end)
		require.NoError(t, err, "GetHistoricTrades must not error")
		// Trade IDs are compared, since a diff of a thousand trades takes testify minutes to print; tradeData's mapping is
		// covered by TestGetRecentTrades
		var exp []string
		for i := range venue.trades {
			tm := venue.trades[i].Time.Time()
			if tm.Before(start) || tm.After(end) {
				continue
			}
			exp = append(exp, venue.trades[i].ID)
		}
		got := make([]string, len(result))
		for i := range result {
			got[i] = result[i].TID
		}
		assert.Equal(t, exp, got, "GetHistoricTrades should return every trade in the range once, oldest first")
		assert.Equal(t, ex.tradeData(&venue.trades[1], spotTestPair), result[0], "GetHistoricTrades should return the first trade in the range first")
		assert.Equal(t, start.Add(-time.Millisecond).UnixMilli(), venue.times[0], "GetHistoricTrades should ask from a millisecond before the start")
		assert.Len(t, venue.times, 3, "GetHistoricTrades should stop once a page passes the end")
	})

	t.Run("crowded millisecond", func(t *testing.T) {
		t.Parallel()
		venue := &historicTradesVenue{trades: historicTrades(start, maxTradesSize+1)}
		ex := newTestServerExchange(t, venue.handler(t))
		_, err := ex.GetHistoricTrades(t.Context(), spotTestPair, asset.Spot, start, start.Add(time.Minute))
		assert.ErrorIs(t, err, errHistoryPageFull, "GetHistoricTrades should report a millisecond holding more trades than a page")
	})

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("The mock can't match a request for the last five minutes")
		}
		result, err := e.GetHistoricTrades(t.Context(), spotTestPair, asset.Spot, time.Now().Add(-time.Minute*5), time.Now())
		require.NoError(t, err, "GetHistoricTrades must not error")
		assert.NotNil(t, result, "GetHistoricTrades should return trades")
	})
}

func TestSubmitOrder(t *testing.T) {
	t.Parallel()
	t.Run("contracts", func(t *testing.T) {
		_, err := e.SubmitOrder(t.Context(), &order.Submit{Exchange: e.Name, Pair: futuresTestPair, AssetType: asset.USDTMarginedFutures, Side: order.Buy, Type: order.Limit, Price: 1, Amount: 1})
		require.ErrorIs(t, err, asset.ErrNotSupported, "SubmitOrder must reject contracts, which LBank's API doesn't trade")
	})

	t.Run("unsupported time in force", func(t *testing.T) {
		_, err := e.SubmitOrder(t.Context(), &order.Submit{Exchange: e.Name, Pair: spotTestPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Price: 1, Amount: 1, TimeInForce: order.GoodTillTime})
		require.ErrorIs(t, err, order.ErrUnsupportedTimeInForce, "SubmitOrder must reject a time in force LBank doesn't offer")
	})

	t.Run("market buy without a quote amount", func(t *testing.T) {
		_, err := e.SubmitOrder(t.Context(), &order.Submit{Exchange: e.Name, Pair: spotTestPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Market, Amount: 1})
		require.ErrorIs(t, err, order.ErrAmountMustBeSet, "SubmitOrder must require a market buy's quote amount")
	})

	t.Run("live", func(t *testing.T) {
		if mockTests {
			t.Skip("The live order is priced from the market, which the mock does not record")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		req := liveTestOrderRequest(t)
		result, err := e.SubmitOrder(t.Context(), &order.Submit{Exchange: e.Name, Pair: spotTestPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Price: req.Price, Amount: req.Amount})
		require.NoError(t, err, "SubmitOrder must not error")
		require.NotEmpty(t, result.OrderID, "SubmitOrder must return the order's ID")
		cancelLiveTestOrderOnCleanup(t, result.OrderID)
		assert.Equal(t, order.New, result.Status, "SubmitOrder should return the order's status")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("These orders could fill, so live tests place only the order priced away from the market")
		}
		for _, tc := range []struct {
			name    string
			submit  *order.Submit
			orderID string
		}{
			{name: "limit buy", orderID: "0cf8a3de-4597-4296-af45-be7abaa06b01", submit: &order.Submit{Side: order.Buy, Type: order.Limit, Price: 50000, Amount: 0.001, ClientOrderID: "gct-limit"}},
			{name: "post only sell", orderID: "0cf8a3de-4597-4296-af45-be7abaa06b02", submit: &order.Submit{Side: order.Sell, Type: order.Limit, TimeInForce: order.PostOnly, Price: 90000, Amount: 0.002}},
			{name: "immediate or cancel buy", orderID: "0cf8a3de-4597-4296-af45-be7abaa06b03", submit: &order.Submit{Side: order.Buy, Type: order.Limit, TimeInForce: order.ImmediateOrCancel, Price: 80000, Amount: 0.001}},
			{name: "fill or kill sell", orderID: "0cf8a3de-4597-4296-af45-be7abaa06b04", submit: &order.Submit{Side: order.Sell, Type: order.Limit, TimeInForce: order.FillOrKill, Price: 81000, Amount: 0.001}},
			{name: "market buy", orderID: "0cf8a3de-4597-4296-af45-be7abaa06b05", submit: &order.Submit{Side: order.Buy, Type: order.Market, QuoteAmount: 100}},
			{name: "market sell", orderID: "0cf8a3de-4597-4296-af45-be7abaa06b06", submit: &order.Submit{Side: order.Sell, Type: order.Market, Amount: 0.001}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				tc.submit.Exchange, tc.submit.Pair, tc.submit.AssetType = e.Name, spotTestPair, asset.Spot
				exp := &order.SubmitResponse{
					Exchange: e.Name, Type: tc.submit.Type, Side: tc.submit.Side, Pair: spotTestPair, AssetType: asset.Spot,
					TimeInForce: tc.submit.TimeInForce, Price: tc.submit.Price, Amount: tc.submit.Amount, QuoteAmount: tc.submit.QuoteAmount,
					ClientOrderID: tc.submit.ClientOrderID, Status: order.New, OrderID: tc.orderID,
				}
				result, err := e.SubmitOrder(t.Context(), tc.submit)
				require.NoError(t, err, "SubmitOrder must not error")
				require.NotZero(t, result.Date, "SubmitOrder must date the order")
				require.NotZero(t, result.LastUpdated, "SubmitOrder must date the order")
				result.Date, result.LastUpdated = time.Time{}, time.Time{}
				assert.Equal(t, exp, result, "SubmitOrder should return the placed order")
			})
		}
	})

	t.Run("unsupported options", func(t *testing.T) {
		t.Parallel()
		var placed atomic.Int64
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v2/supplement/create_order.do" {
				http.Error(w, "unexpected path", http.StatusNotFound)
				return
			}
			placed.Add(1)
			writeResponse(t, w, `{"result":true,"data":{"symbol":"btc_usdt","order_id":"0cf8a3de-4597-4296-af45-be7abaa06b07","custom_id":""},"error_code":0,"ts":1772335196000}`)
		}))
		// Each order type LBank takes, under each name a side can take
		sides := []order.Side{order.Buy, order.Bid, order.Long, order.Sell, order.Ask, order.Short}
		orders := make([]order.Submit, 0, 5*len(sides))
		for _, side := range sides {
			market := order.Submit{Side: side, Type: order.Market, Amount: 0.001}
			if side.IsLong() {
				market = order.Submit{Side: side, Type: order.Market, QuoteAmount: 100}
			}
			orders = append(orders, market)
			for _, tif := range []order.TimeInForce{order.UnknownTIF, order.PostOnly, order.ImmediateOrCancel, order.FillOrKill} {
				orders = append(orders, order.Submit{Side: side, Type: order.Limit, TimeInForce: tif, Price: 50000, Amount: 0.001})
			}
		}
		type refusal struct {
			name   string
			submit order.Submit
			err    error
		}
		// check submits each of those orders asking for an option, one at a time, as each compares the count of orders
		// the one test server placed before and after it
		check := func(t *testing.T, tc refusal) {
			t.Helper()
			for _, o := range orders {
				name := o.Side.String() + " " + o.Type.String()
				if o.TimeInForce != order.UnknownTIF {
					name += " " + o.TimeInForce.String()
				}
				t.Run(strings.ToLower(name), func(t *testing.T) {
					s := tc.submit
					s.Exchange, s.Pair, s.AssetType = ex.Name, spotTestPair, asset.Spot
					s.Side, s.Type, s.TimeInForce, s.Price, s.Amount, s.QuoteAmount = o.Side, o.Type, o.TimeInForce, o.Price, o.Amount, o.QuoteAmount
					exp := &order.SubmitResponse{
						Exchange: s.Exchange, Type: s.Type, Side: s.Side, Pair: s.Pair, AssetType: s.AssetType, TimeInForce: s.TimeInForce,
						Leverage: s.Leverage, Price: s.Price, Amount: s.Amount, QuoteAmount: s.QuoteAmount, MarginType: s.MarginType,
						Status: order.New, OrderID: "0cf8a3de-4597-4296-af45-be7abaa06b07",
					}
					before := placed.Load()
					result, err := ex.SubmitOrder(t.Context(), &s)
					if tc.err != nil {
						assert.ErrorIsf(t, err, tc.err, "SubmitOrder should refuse %s for a %s %s %q order rather than place it without", tc.name, s.Side, s.Type, s.TimeInForce)
						assert.Equalf(t, before, placed.Load(), "SubmitOrder should place no %s %s %q order asking for %s", s.Side, s.Type, s.TimeInForce, tc.name)
						return
					}
					require.NoErrorf(t, err, "SubmitOrder must place a %s %s %q order asking for %s", s.Side, s.Type, s.TimeInForce, tc.name)
					assert.Equalf(t, before+1, placed.Load(), "SubmitOrder should place a %s %s %q order asking for %s", s.Side, s.Type, s.TimeInForce, tc.name)
					require.NotZerof(t, result.Date, "SubmitOrder must date a %s %s %q order asking for %s", s.Side, s.Type, s.TimeInForce, tc.name)
					require.NotZerof(t, result.LastUpdated, "SubmitOrder must date a %s %s %q order asking for %s", s.Side, s.Type, s.TimeInForce, tc.name)
					result.Date, result.LastUpdated = time.Time{}, time.Time{}
					assert.Equalf(t, exp, result, "SubmitOrder should report a %s %s %q order asking for %s as new, with its terms", s.Side, s.Type, s.TimeInForce, tc.name)
				})
			}
		}
		for _, tc := range []refusal{
			{name: "isolated margin", submit: order.Submit{MarginType: margin.Isolated}, err: margin.ErrMarginTypeUnsupported},
			{name: "cross margin", submit: order.Submit{MarginType: margin.Multi}, err: margin.ErrMarginTypeUnsupported},
			{name: "spot isolated margin", submit: order.Submit{MarginType: margin.SpotIsolated}, err: margin.ErrMarginTypeUnsupported},
			{name: "an unknown margin type", submit: order.Submit{MarginType: margin.Unknown}, err: margin.ErrMarginTypeUnsupported},
			{name: "an undefined margin type", submit: order.Submit{MarginType: margin.Type(1 << 7)}, err: margin.ErrMarginTypeUnsupported},
			{name: "a leverage of 2", submit: order.Submit{Leverage: 2}, err: order.ErrSubmitLeverageNotSupported},
			{name: "a leverage of 0.5", submit: order.Submit{Leverage: 0.5}, err: order.ErrSubmitLeverageNotSupported},
			{name: "a leverage of 0.25", submit: order.Submit{Leverage: 0.25}, err: order.ErrSubmitLeverageNotSupported},
			{name: "a leverage of -1", submit: order.Submit{Leverage: -1}, err: order.ErrSubmitLeverageNotSupported},
			{name: "a leverage of 1.5", submit: order.Submit{Leverage: 1.5}, err: order.ErrSubmitLeverageNotSupported},
			{name: "cash with a leverage of 3", submit: order.Submit{MarginType: margin.NoMargin, Leverage: 3}, err: order.ErrSubmitLeverageNotSupported},
			{name: "cross margin with a leverage of 1", submit: order.Submit{MarginType: margin.Multi, Leverage: 1}, err: margin.ErrMarginTypeUnsupported},
			{name: "a risk management mode", submit: order.Submit{RiskManagementModes: order.RiskManagementModes{Mode: "full"}}, err: order.ErrUnsupportedOrderType},
			{name: "cash with a stop loss", submit: order.Submit{MarginType: margin.NoMargin, RiskManagementModes: order.RiskManagementModes{StopLoss: order.RiskManagement{Price: 40000}}}, err: order.ErrUnsupportedOrderType},
			{name: "a leverage of 1 with a stop loss", submit: order.Submit{Leverage: 1, RiskManagementModes: order.RiskManagementModes{StopLoss: order.RiskManagement{Price: 40000}}}, err: order.ErrUnsupportedOrderType},
			{name: "cash and isolated margin at once", submit: order.Submit{MarginType: margin.NoMargin | margin.Isolated}, err: margin.ErrMarginTypeUnsupported},
			// A cash order without leverage is the order LBank places
			{name: "cash", submit: order.Submit{MarginType: margin.NoMargin}},
			{name: "a leverage of 1", submit: order.Submit{Leverage: 1}},
			{name: "cash with a leverage of 1", submit: order.Submit{MarginType: margin.NoMargin, Leverage: 1}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				check(t, tc)
			})
		}
		// Each field of a take profit, stop loss or stop entry asks for one, set alone
		for _, kind := range []struct {
			name string
			of   func(*order.RiskManagementModes) *order.RiskManagement
		}{
			{name: "take profit", of: func(m *order.RiskManagementModes) *order.RiskManagement { return &m.TakeProfit }},
			{name: "stop loss", of: func(m *order.RiskManagementModes) *order.RiskManagement { return &m.StopLoss }},
			{name: "stop entry", of: func(m *order.RiskManagementModes) *order.RiskManagement { return &m.StopEntry }},
		} {
			for _, field := range []struct {
				name string
				set  func(*order.RiskManagement)
			}{
				{name: "enabled flag", set: func(r *order.RiskManagement) { r.Enabled = true }},
				{name: "trigger price type", set: func(r *order.RiskManagement) { r.TriggerPriceType = order.MarkPrice }},
				{name: "price", set: func(r *order.RiskManagement) { r.Price = 70000 }},
				{name: "limit price", set: func(r *order.RiskManagement) { r.LimitPrice = 69000 }},
				{name: "order type", set: func(r *order.RiskManagement) { r.OrderType = order.Market }},
			} {
				var modes order.RiskManagementModes
				field.set(kind.of(&modes))
				tc := refusal{name: "a " + kind.name + "'s " + field.name, submit: order.Submit{RiskManagementModes: modes}, err: order.ErrUnsupportedOrderType}
				t.Run(tc.name, func(t *testing.T) {
					check(t, tc)
				})
			}
		}
	})

	t.Run("placed orders keep their terms", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name   string
			submit *order.Submit
		}{
			{name: "immediate or cancel market sell with a reference price", submit: &order.Submit{Side: order.Sell, Type: order.Market, TimeInForce: order.ImmediateOrCancel, Price: 92325, Amount: 0.001, ClientID: "desk-17", ClientOrderID: "gct-market-sell"}},
			{name: "immediate or cancel market bid with a reference price", submit: &order.Submit{Side: order.Bid, Type: order.Market, TimeInForce: order.ImmediateOrCancel, Price: 92325, QuoteAmount: 100, ClientID: "desk-17", ClientOrderID: "gct-market-bid"}},
			{name: "good till cancel cash limit bid", submit: &order.Submit{Side: order.Bid, Type: order.Limit, TimeInForce: order.GoodTillCancel, Price: 50000, Amount: 0.001, MarginType: margin.NoMargin, Leverage: 1, ClientID: "desk-17", ClientOrderID: "gct-limit"}},
			{name: "good till cancel post only limit ask", submit: &order.Submit{Side: order.Ask, Type: order.Limit, TimeInForce: order.GoodTillCancel | order.PostOnly, Price: 90000, Amount: 0.002}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				clientOrderID := tc.submit.ClientOrderID
				ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path != "/v2/supplement/create_order.do" {
						http.Error(w, "unexpected path", http.StatusNotFound)
						return
					}
					if assert.NoError(t, r.ParseForm(), "the request body should parse as a form") {
						assert.Equal(t, clientOrderID, r.PostForm.Get("custom_id"), "SubmitOrder should send the caller's client order ID")
					}
					// LBank's reply echoes the custom ID the order was placed with
					writeResponse(t, w, `{"result":true,"data":{"symbol":"btc_usdt","order_id":"0cf8a3de-4597-4296-af45-be7abaa06b08","custom_id":"`+clientOrderID+`"},"error_code":0,"ts":1772335196000}`)
				}))
				tc.submit.Exchange, tc.submit.Pair, tc.submit.AssetType = strings.ToLower(ex.Name), currency.NewBTCUSDT(), asset.Spot
				want := *tc.submit
				exp := &order.SubmitResponse{
					Exchange: want.Exchange, Type: want.Type, Side: want.Side, Pair: want.Pair, AssetType: want.AssetType,
					TimeInForce: want.TimeInForce, Leverage: want.Leverage, Price: want.Price, Amount: want.Amount, QuoteAmount: want.QuoteAmount,
					ClientID: want.ClientID, ClientOrderID: want.ClientOrderID, MarginType: want.MarginType,
					Status: order.New, OrderID: "0cf8a3de-4597-4296-af45-be7abaa06b08",
				}
				start := time.Now()
				result, err := ex.SubmitOrder(t.Context(), tc.submit)
				end := time.Now()
				require.NoError(t, err, "SubmitOrder must not error")
				assert.Equal(t, want, *tc.submit, "SubmitOrder should leave the caller's order unchanged")
				assert.WithinRange(t, result.Date, start, end, "SubmitOrder should date the order when it is placed")
				assert.WithinRange(t, result.LastUpdated, start, end, "SubmitOrder should date the order's last update when it is placed")
				result.Date, result.LastUpdated = time.Time{}, time.Time{}
				assert.Equal(t, exp, result, "SubmitOrder should return the placed order with the caller's terms")
			})
		}
	})

	t.Run("reply without an order ID", func(t *testing.T) {
		t.Parallel()
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v2/supplement/create_order.do" {
				http.Error(w, "unexpected path", http.StatusNotFound)
				return
			}
			writeResponse(t, w, `{"result":true,"data":{"symbol":"btc_usdt","order_id":"","custom_id":""},"error_code":0,"ts":1772335196000}`)
		}))
		for _, tc := range []struct {
			name   string
			submit *order.Submit
		}{
			{name: "limit buy", submit: &order.Submit{Side: order.Buy, Type: order.Limit, Price: 50000, Amount: 0.001}},
			{name: "market buy", submit: &order.Submit{Side: order.Buy, Type: order.Market, QuoteAmount: 100}},
			{name: "market sell", submit: &order.Submit{Side: order.Sell, Type: order.Market, Amount: 0.001}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				tc.submit.Exchange, tc.submit.Pair, tc.submit.AssetType = ex.Name, spotTestPair, asset.Spot
				result, err := ex.SubmitOrder(t.Context(), tc.submit)
				assert.ErrorIs(t, err, order.ErrOrderIDNotSet, "SubmitOrder should report a reply without the order's ID")
				assert.Nil(t, result, "SubmitOrder should return no order for a reply without its ID")
			})
		}
	})
}

func TestOrderTypeString(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		side      order.Side
		orderType order.Type
		tif       order.TimeInForce
		exp       string
		err       error
	}{
		{name: "limit buy", side: order.Buy, orderType: order.Limit, exp: "buy"},
		{name: "good till cancel limit sell", side: order.Sell, orderType: order.Limit, tif: order.GoodTillCancel, exp: "sell"},
		{name: "post only limit bid", side: order.Bid, orderType: order.Limit, tif: order.PostOnly, exp: "buy_maker"},
		{name: "good till cancel post only limit ask", side: order.Ask, orderType: order.Limit, tif: order.GoodTillCancel | order.PostOnly, exp: "sell_maker"},
		{name: "immediate or cancel limit buy", side: order.Buy, orderType: order.Limit, tif: order.ImmediateOrCancel, exp: "buy_ioc"},
		{name: "fill or kill limit sell", side: order.Sell, orderType: order.Limit, tif: order.FillOrKill, exp: "sell_fok"},
		{name: "market buy", side: order.Buy, orderType: order.Market, exp: "buy_market"},
		{name: "immediate or cancel market sell", side: order.Sell, orderType: order.Market, tif: order.ImmediateOrCancel, exp: "sell_market"},
		{name: "fill or kill market buy", side: order.Buy, orderType: order.Market, tif: order.FillOrKill, err: order.ErrUnsupportedTimeInForce},
		{name: "immediate or cancel post only limit buy", side: order.Buy, orderType: order.Limit, tif: order.ImmediateOrCancel | order.PostOnly, err: order.ErrUnsupportedTimeInForce},
		{name: "good till day limit buy", side: order.Buy, orderType: order.Limit, tif: order.GoodTillDay, err: order.ErrUnsupportedTimeInForce},
		{name: "stop limit buy", side: order.Buy, orderType: order.StopLimit, err: order.ErrUnsupportedOrderType},
		{name: "limit order of any side", side: order.AnySide, orderType: order.Limit, err: order.ErrSideIsInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := orderTypeString(tc.side, tc.orderType, tc.tif)
			if tc.err != nil {
				assert.ErrorIsf(t, err, tc.err, "orderTypeString should reject a %s %s %s order", tc.side, tc.orderType, tc.tif)
				return
			}
			require.NoErrorf(t, err, "orderTypeString must not error for a %s %s %s order", tc.side, tc.orderType, tc.tif)
			assert.Equalf(t, tc.exp, got, "orderTypeString should map a %s %s %s order", tc.side, tc.orderType, tc.tif)
		})
	}
}

func TestParseOrderType(t *testing.T) {
	t.Parallel()
	type parsed struct {
		side      order.Side
		orderType order.Type
		tif       order.TimeInForce
	}
	for in, exp := range map[string]parsed{
		"buy":         {side: order.Buy, orderType: order.Limit, tif: order.GoodTillCancel},
		"sell":        {side: order.Sell, orderType: order.Limit, tif: order.GoodTillCancel},
		"buy_market":  {side: order.Buy, orderType: order.Market},
		"sell_market": {side: order.Sell, orderType: order.Market},
		"buy_maker":   {side: order.Buy, orderType: order.Limit, tif: order.PostOnly},
		"sell_maker":  {side: order.Sell, orderType: order.Limit, tif: order.PostOnly},
		"buy_ioc":     {side: order.Buy, orderType: order.Limit, tif: order.ImmediateOrCancel},
		"sell_fok":    {side: order.Sell, orderType: order.Limit, tif: order.FillOrKill},
	} {
		t.Run(in, func(t *testing.T) {
			t.Parallel()
			side, orderType, tif, err := parseOrderType(in)
			require.NoErrorf(t, err, "parseOrderType must not error for %q", in)
			assert.Equalf(t, exp, parsed{side: side, orderType: orderType, tif: tif}, "parseOrderType should parse %q", in)
		})
	}
	for in, exp := range map[string]error{
		"":          order.ErrSideIsInvalid,
		"hold":      order.ErrSideIsInvalid,
		"long_ioc":  order.ErrSideIsInvalid,
		"BUY":       order.ErrSideIsInvalid,
		"buy_stop":  order.ErrUnsupportedOrderType,
		"sell_post": order.ErrUnsupportedOrderType,
	} {
		t.Run("invalid "+cmp.Or(in, "empty"), func(t *testing.T) {
			t.Parallel()
			_, _, _, err := parseOrderType(in)
			assert.ErrorIsf(t, err, exp, "parseOrderType should reject %q", in)
		})
	}
}

func TestOrderStatus(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		status int64
		exp    order.Status
	}{
		{name: "cancelled", status: -1, exp: order.Cancelled},
		{name: "open", status: 0, exp: order.Active},
		{name: "partially filled", status: 1, exp: order.PartiallyFilled},
		{name: "filled", status: 2, exp: order.Filled},
		{name: "partially filled and cancelled", status: 3, exp: order.PartiallyFilledCancelled},
		{name: "cancelling", status: 4, exp: order.PendingCancel},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := orderStatus(tc.status)
			require.NoErrorf(t, err, "orderStatus must not error for %d", tc.status)
			assert.Equalf(t, tc.exp, got, "orderStatus should map %d", tc.status)
		})
	}

	t.Run("undocumented", func(t *testing.T) {
		t.Parallel()
		_, err := orderStatus(5)
		assert.ErrorIs(t, err, order.ErrUnsupportedStatusType, "orderStatus should reject a status LBank doesn't document")
	})
}

func TestCancellationStatus(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		status int64
		exp    order.Status
	}{
		{name: "cancelled", status: -1, exp: order.Cancelled},
		{name: "open", status: 0, exp: order.PendingCancel},
		{name: "partially filled", status: 1, exp: order.PendingCancel},
		{name: "filled", status: 2, exp: order.Filled},
		{name: "partially filled and cancelled", status: 3, exp: order.PartiallyFilledCancelled},
		{name: "cancelling", status: 4, exp: order.PendingCancel},
		{name: "undocumented", status: 5, exp: order.PendingCancel},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, cancellationStatus(tc.status), "cancellationStatus should report the order's status after a cancellation LBank accepted")
		})
	}
}

func TestOrderDetail(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		in   OrderResponse
		exp  *order.Detail
	}{
		{
			name: "partly filled limit order",
			in: OrderResponse{
				OrderID: "1", ClientOrderID: "c1", Type: "sell_ioc", Price: 100, OriginalQuantity: 2, OriginalQuoteOrderQuantity: 200,
				ExecutedQuantity: 0.5, CumulativeQuoteQuantity: 50.5, Status: 1, CreateTime: types.Time(time.UnixMilli(1)), UpdateTime: types.Time(time.UnixMilli(2)),
			},
			exp: &order.Detail{
				Exchange: e.Name, OrderID: "1", ClientOrderID: "c1", Pair: spotTestPair, AssetType: asset.Spot, Side: order.Sell, Type: order.Limit,
				TimeInForce: order.ImmediateOrCancel, Status: order.PartiallyFilled, Price: 100, Amount: 2, QuoteAmount: 200, ExecutedAmount: 0.5,
				RemainingAmount: 1.5, ExecutedQuoteAmount: 50.5, AverageExecutedPrice: 101, Date: time.UnixMilli(1), LastUpdated: time.UnixMilli(2),
			},
		},
		{
			name: "filled market buy of a quote amount",
			in:   OrderResponse{OrderID: "2", Type: "buy_market", OriginalQuoteOrderQuantity: 100, ExecutedQuantity: 0.00125, CumulativeQuoteQuantity: 100, Status: 2},
			exp: &order.Detail{
				Exchange: e.Name, OrderID: "2", Pair: spotTestPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Market, Status: order.Filled,
				QuoteAmount: 100, ExecutedAmount: 0.00125, ExecutedQuoteAmount: 100, AverageExecutedPrice: 80000,
			},
		},
		{
			name: "unfilled order",
			in:   OrderResponse{OrderID: "3", Type: "buy", Price: 10, OriginalQuantity: 1, Status: 0},
			exp: &order.Detail{
				Exchange: e.Name, OrderID: "3", Pair: spotTestPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit,
				TimeInForce: order.GoodTillCancel, Status: order.Active, Price: 10, Amount: 1, RemainingAmount: 1,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := e.orderDetail(&tc.in, spotTestPair)
			require.NoErrorf(t, err, "orderDetail must not error for a %s", tc.name)
			assert.Equalf(t, tc.exp, got, "orderDetail should map a %s", tc.name)
		})
	}

	t.Run("unmappable order type", func(t *testing.T) {
		t.Parallel()
		_, err := e.orderDetail(&OrderResponse{Type: "hold"}, spotTestPair)
		assert.ErrorIs(t, err, order.ErrSideIsInvalid, "orderDetail should reject an order type it can't map")
	})

	t.Run("unmappable status", func(t *testing.T) {
		t.Parallel()
		_, err := e.orderDetail(&OrderResponse{Type: "buy", Status: 7}, spotTestPair)
		assert.ErrorIs(t, err, order.ErrUnsupportedStatusType, "orderDetail should reject a status it can't map")
	})
}

func TestModifyOrder(t *testing.T) {
	t.Parallel()
	_, err := e.ModifyOrder(t.Context(), &order.Modify{})
	assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "ModifyOrder should report LBank can't modify orders")
}

func TestCancelOrder(t *testing.T) { //nolint:tparallel // Cases share the package exchange and run in order
	t.Parallel()
	t.Run("nil request", func(t *testing.T) {
		require.ErrorIs(t, e.CancelOrder(t.Context(), nil), order.ErrCancelOrderIsNil, "CancelOrder must reject a nil request")
	})

	t.Run("no pair", func(t *testing.T) {
		require.ErrorIs(t, e.CancelOrder(t.Context(), &order.Cancel{AssetType: asset.Spot, OrderID: "1"}), order.ErrPairIsEmpty, "CancelOrder must require a pair")
	})

	t.Run("contracts", func(t *testing.T) {
		require.ErrorIs(t, e.CancelOrder(t.Context(), &order.Cancel{Pair: futuresTestPair, AssetType: asset.USDTMarginedFutures, OrderID: "1"}), asset.ErrNotSupported, "CancelOrder must reject contracts")
	})

	t.Run("no order ID", func(t *testing.T) {
		require.ErrorIs(t, e.CancelOrder(t.Context(), &order.Cancel{Pair: spotTestPair, AssetType: asset.Spot}), order.ErrOrderIDNotSet, "CancelOrder must require an order ID or client order ID")
	})

	t.Run("by order ID", func(t *testing.T) {
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		if !mockTests {
			placed := placeLiveTestOrder(t)
			assert.NoError(t, e.CancelOrder(t.Context(), &order.Cancel{Pair: spotTestPair, AssetType: asset.Spot, OrderID: placed.OrderID}), "CancelOrder should cancel by order ID")
			return
		}
		assert.NoError(t, e.CancelOrder(t.Context(), &order.Cancel{Pair: spotTestPair, AssetType: asset.Spot, OrderID: "fc2e51b9-2e6e-4949-a5f3-35a4f10c0554"}), "CancelOrder should cancel by order ID")
	})

	t.Run("by client order ID", func(t *testing.T) {
		if !mockTests || e.HTTPRecording {
			t.Skip("The live test order carries no client order ID")
		}
		assert.NoError(t, e.CancelOrder(t.Context(), &order.Cancel{Pair: spotTestPair, AssetType: asset.Spot, ClientOrderID: "4b11c4ac-d54a-4bb5-86f9-06322174a036"}), "CancelOrder should cancel by client order ID")
	})
}

func TestCancelBatchOrders(t *testing.T) {
	t.Parallel()
	_, err := e.CancelBatchOrders(t.Context(), []order.Cancel{{Pair: spotTestPair, AssetType: asset.Spot, OrderID: "1"}})
	assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "CancelBatchOrders should report LBank can't cancel orders by ID in a batch")
}

// roundTripFunc is an http.RoundTripper made from a function
type roundTripFunc func(*http.Request) (*http.Response, error)

// RoundTrip calls the function
func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

// TestCancelAllOrders runs serially, as live it cancels every open order on the pair and must finish before the
// parallel tests place theirs; its cases with a stand-in venue share nothing and run in parallel
func TestCancelAllOrders(t *testing.T) { //nolint:tparallel // The live case runs serially, the cases with a stand-in venue in parallel
	t.Run("no pair", func(t *testing.T) {
		t.Parallel()
		_, err := e.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.Spot})
		require.ErrorIs(t, err, order.ErrPairIsEmpty, "CancelAllOrders must require a pair")
	})
	t.Run("contracts", func(t *testing.T) {
		t.Parallel()
		_, err := e.CancelAllOrders(t.Context(), &order.Cancel{Pair: futuresTestPair, AssetType: asset.USDTMarginedFutures})
		require.ErrorIs(t, err, asset.ErrNotSupported, "CancelAllOrders must reject contracts")
	})
	t.Run("every open order on the pair", func(t *testing.T) {
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		if !mockTests {
			placed := placeLiveTestOrder(t)
			result, err := e.CancelAllOrders(t.Context(), &order.Cancel{Pair: spotTestPair, AssetType: asset.Spot})
			require.NoError(t, err, "CancelAllOrders must not error")
			t.Logf("CancelAllOrders reported the test's order %s", result.Status[placed.OrderID])
			assert.Contains(t, []string{order.PendingCancel.String(), order.Cancelled.String()}, result.Status[placed.OrderID], "CancelAllOrders should report the test's order cancelled or its cancellation pending")
			return
		}
		result, err := e.CancelAllOrders(t.Context(), &order.Cancel{Pair: spotTestPair, AssetType: asset.Spot})
		require.NoError(t, err, "CancelAllOrders must not error")
		exp := order.CancelAllResponse{Status: map[string]string{
			"fc2e51b9-2e6e-4949-a5f3-35a4f10c0554": order.PendingCancel.String(),
			"2539cee7-a0de-4caa-bbbe-993d39bc8efb": order.PendingCancel.String(),
		}}
		assert.Equal(t, exp, result, "CancelAllOrders should report each order LBank's reply gives open as pending cancellation")
	})

	// The pair's open orders, of each side and type LBank lists; the venue refuses to cancel one listed before others
	const open = `[{"symbol":"btc_usdt","orderId":"buy","type":"buy","price":"1","origQty":"1","status":0},` +
		`{"symbol":"btc_usdt","orderId":"refused","type":"sell_fok","price":"2","origQty":"1","status":0},` +
		`{"symbol":"btc_usdt","orderId":"sell","type":"sell","price":"2","origQty":"1","status":0},` +
		`{"symbol":"btc_usdt","orderId":"buy-market","type":"buy_market","price":"5","origQuoteOrderQty":"5","status":0},` +
		`{"symbol":"btc_usdt","orderId":"sell-market","type":"sell_market","origQty":"1","status":1,"executedQty":"0.5"},` +
		`{"symbol":"btc_usdt","orderId":"buy-maker","type":"buy_maker","price":"1","origQty":"1","status":0},` +
		`{"symbol":"btc_usdt","orderId":"sell-ioc","type":"sell_ioc","price":"2","origQty":"1","status":0}]`
	everyOrder := []string{"buy", "refused", "sell", "buy-market", "sell-market", "buy-maker", "sell-ioc"}
	const ethOrderID = "0cf8a3de-4597-4296-af45-be7abaa06b08"
	// replyStatus holds the status LBank's cancellation replies give each order, absent for some, and reported the
	// status CancelAllOrders reports for it, which is final only where the reply's status ends the order
	replyStatus := map[string]string{"buy": `,"status":-1`, "sell": `,"status":4`, "buy-market": `,"status":0`, "sell-market": `,"status":3`, "buy-maker": `,"status":1`}
	reported := map[string]string{
		"buy": order.Cancelled.String(), "refused": order.PendingCancel.String(), "sell": order.PendingCancel.String(),
		"buy-market": order.PendingCancel.String(), "sell-market": order.PartiallyFilledCancelled.String(),
		"buy-maker": order.PendingCancel.String(), "sell-ioc": order.PendingCancel.String(), ethOrderID: order.PendingCancel.String(),
	}
	cancelledOrders := make([]string, len(everyOrder))
	for i, id := range everyOrder {
		cancelledOrders[i] = `{"orderId":"` + id + `"` + replyStatus[id] + `}`
	}
	// newVenue returns an exchange whose venue lists those orders for btc_usdt and another for eth_usdt, and a function
	// returning the cancellations it was sent. onCancel runs as each cancellation arrives, and the venue refuses it when
	// onCancel returns true
	newVenue := func(t *testing.T, refuseListing bool, onCancel func() bool) (ex *Exchange, sent func() []string) {
		t.Helper()
		var mu sync.Mutex
		var requests []string
		ex = newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !assert.NoError(t, r.ParseForm(), "the request should carry a form") {
				http.Error(w, "bad form", http.StatusBadRequest)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			switch r.URL.Path {
			case "/v2/supplement/orders_info_no_deal.do":
				switch {
				case refuseListing:
					writeResponse(t, w, `{"result":"false","error_code":10006,"msg":"Customer authentication failed","ts":1772335196000}`)
				case r.PostForm.Get("symbol") == "btc_usdt":
					writeResponse(t, w, `{"result":true,"data":{"total":1,"page_length":200,"current_page":1,"orders":`+open+`},"error_code":0,"ts":1772335196000}`)
				default:
					writeResponse(t, w, `{"result":true,"data":{"total":1,"page_length":200,"current_page":1,"orders":[{"symbol":"eth_usdt","orderId":"`+ethOrderID+`","type":"buy","price":"1","origQty":"1","status":0}]},"error_code":0,"ts":1772335196000}`)
				}
			case "/v2/supplement/cancel_order_by_symbol.do":
				requests = append(requests, "pair "+r.PostForm.Get("symbol"))
				if r.PostForm.Get("symbol") != "btc_usdt" {
					writeResponse(t, w, `{"result":"true","data":[{"orderId":"`+ethOrderID+`"}],"error_code":0,"ts":1772335196000}`)
					return
				}
				writeResponse(t, w, `{"result":"true","data":[`+strings.Join(cancelledOrders, ",")+`],"error_code":0,"ts":1772335196000}`)
			case "/v2/supplement/cancel_order.do":
				id := r.PostForm.Get("orderId")
				requests = append(requests, "order "+id+" "+r.PostForm.Get("symbol"))
				refuse := onCancel != nil && onCancel()
				if refuse || id == "refused" {
					writeResponse(t, w, `{"result":"false","error_code":10025,"msg":"Order does not exist","ts":1772335196000}`)
					return
				}
				writeResponse(t, w, `{"result":true,"data":{"orderId":"cancelled"`+replyStatus[id]+`},"error_code":0,"ts":1772335196000}`)
			default:
				http.Error(w, "unexpected path", http.StatusNotFound)
			}
		}))
		// A second enabled pair with an order of its own, so a cancellation reaching past the named pair shows
		pairs := currency.Pairs{spotTestPair, currency.NewPairWithDelimiter("eth", "usdt", currency.UnderscoreDelimiter)}
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, pairs, false), "StorePairs must not error for the available pairs")
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, pairs, true), "StorePairs must not error for the enabled pairs")
		return ex, func() []string {
			mu.Lock()
			defer mu.Unlock()
			return slices.Clone(requests)
		}
	}
	buys := []string{"buy", "buy-market", "buy-maker"}
	sells := []string{"refused", "sell", "sell-market", "sell-ioc"}
	limitOrders := []string{"buy", "refused", "sell", "buy-maker", "sell-ioc"}
	t.Run("side and type", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			side order.Side
			kind order.Type
			sent []string
			ids  []string
		}{
			{name: "every order", sent: []string{"pair btc_usdt"}, ids: everyOrder},
			{name: "any side and type", side: order.AnySide, kind: order.AnyType, sent: []string{"pair btc_usdt"}, ids: everyOrder},
			{name: "any side", side: order.AnySide, sent: []string{"pair btc_usdt"}, ids: everyOrder},
			{name: "any type", kind: order.AnyType, sent: []string{"pair btc_usdt"}, ids: everyOrder},
			{name: "buys", side: order.Buy, ids: buys},
			{name: "bids", side: order.Bid, ids: buys},
			{name: "longs", side: order.Long, ids: buys},
			{name: "buys of any type", side: order.Buy, kind: order.AnyType, ids: buys},
			{name: "sells", side: order.Sell, ids: sells},
			{name: "asks", side: order.Ask, ids: sells},
			{name: "shorts", side: order.Short, ids: sells},
			{name: "limit orders", kind: order.Limit, ids: limitOrders},
			{name: "limit orders of any side", side: order.AnySide, kind: order.Limit, ids: limitOrders},
			{name: "market orders", kind: order.Market, ids: []string{"buy-market", "sell-market"}},
			{name: "limit buys", side: order.Buy, kind: order.Limit, ids: []string{"buy", "buy-maker"}},
			{name: "limit bids", side: order.Bid, kind: order.Limit, ids: []string{"buy", "buy-maker"}},
			{name: "market sells", side: order.Sell, kind: order.Market, ids: []string{"sell-market"}},
			{name: "market shorts", side: order.Short, kind: order.Market, ids: []string{"sell-market"}},
			{name: "stop orders", kind: order.Stop},
			{name: "stop limit orders", kind: order.StopLimit},
			{name: "stop market orders", kind: order.StopMarket},
			{name: "take profit market orders", kind: order.TakeProfitMarket},
			{name: "trailing stop limit orders", kind: order.TrailingStopLimit},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, sent := newVenue(t, false, nil)
				result, err := ex.CancelAllOrders(t.Context(), &order.Cancel{Pair: spotTestPair, AssetType: asset.Spot, Side: tc.side, Type: tc.kind})
				require.NoError(t, err, "CancelAllOrders must not error")
				exp := order.CancelAllResponse{Status: make(map[string]string, len(tc.ids))}
				expSent := tc.sent
				for _, id := range tc.ids {
					exp.Status[id] = reported[id]
					if tc.sent == nil {
						expSent = append(expSent, "order "+id+" btc_usdt")
					}
				}
				assert.Equal(t, expSent, sent(), "CancelAllOrders should cancel exactly the pair's orders of the side and type asked for")
				if _, ok := exp.Status["refused"]; ok && tc.sent == nil {
					refused := result.Status["refused"]
					assert.Contains(t, refused, "Order does not exist", "CancelAllOrders should report the order LBank refused to cancel with LBank's message")
					assert.Contains(t, refused, "10025", "CancelAllOrders should report the order LBank refused to cancel with LBank's error code")
					_, err := ex.CancelExistingOrder(t.Context(), &OrderReferenceRequest{Pair: spotTestPair, OrderID: "refused"})
					require.ErrorIs(t, err, errRequestFailed, "CancelExistingOrder must report LBank's refusal to cancel the order")
					exp.Status["refused"] = err.Error()
				}
				assert.Equal(t, exp, result, "CancelAllOrders should report each order it cancelled")
			})
		}
	})

	t.Run("invalid side", func(t *testing.T) {
		t.Parallel()
		var requests atomic.Int64
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			requests.Add(1)
			http.Error(w, "unexpected request", http.StatusNotFound)
		}))
		_, err := ex.CancelAllOrders(t.Context(), &order.Cancel{Pair: spotTestPair, AssetType: asset.Spot, Side: order.ClosePosition})
		require.ErrorIs(t, err, order.ErrSideIsInvalid, "CancelAllOrders must refuse a side that is neither a buy nor a sell")
		assert.Zero(t, requests.Load(), "CancelAllOrders should send nothing for a side it refuses")
	})

	t.Run("listing refused", func(t *testing.T) {
		t.Parallel()
		ex, sent := newVenue(t, true, nil)
		_, err := ex.CancelAllOrders(t.Context(), &order.Cancel{Pair: spotTestPair, AssetType: asset.Spot, Side: order.Buy})
		require.ErrorIs(t, err, errRequestFailed, "CancelAllOrders must report a refused listing of the open orders")
		assert.Empty(t, sent(), "CancelAllOrders should cancel nothing without the open orders")
	})

	t.Run("pair cancellation refused", func(t *testing.T) {
		t.Parallel()
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v2/supplement/cancel_order_by_symbol.do" {
				http.Error(w, "unexpected path", http.StatusNotFound)
				return
			}
			writeResponse(t, w, `{"result":"false","error_code":10006,"msg":"Customer authentication failed","ts":1772335196000}`)
		}))
		result, err := ex.CancelAllOrders(t.Context(), &order.Cancel{Pair: spotTestPair, AssetType: asset.Spot})
		require.ErrorIs(t, err, errRequestFailed, "CancelAllOrders must report a refused cancellation of the pair's orders")
		assert.Empty(t, result.Status, "CancelAllOrders should report no order cancelled when LBank refuses the pair's cancellation")
	})

	t.Run("another pair", func(t *testing.T) {
		t.Parallel()
		ethPair := currency.NewPairWithDelimiter("eth", "usdt", currency.UnderscoreDelimiter)
		for _, tc := range []struct {
			name string
			side order.Side
			sent string
		}{
			{name: "every order", sent: "pair eth_usdt"},
			{name: "buys", side: order.Buy, sent: "order " + ethOrderID + " eth_usdt"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, sent := newVenue(t, false, nil)
				result, err := ex.CancelAllOrders(t.Context(), &order.Cancel{Pair: ethPair, AssetType: asset.Spot, Side: tc.side})
				require.NoError(t, err, "CancelAllOrders must not error cancelling on eth_usdt")
				assert.Equal(t, []string{tc.sent}, sent(), "CancelAllOrders should cancel on the pair asked for")
				exp := order.CancelAllResponse{Status: map[string]string{ethOrderID: reported[ethOrderID]}}
				assert.Equal(t, exp, result, "CancelAllOrders should report the order it cancelled on eth_usdt")
			})
		}
	})

	t.Run("cancellation failing in transport", func(t *testing.T) {
		t.Parallel()
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v2/supplement/orders_info_no_deal.do":
				writeResponse(t, w, `{"result":true,"data":{"total":1,"page_length":200,"current_page":1,"orders":[{"symbol":"btc_usdt","orderId":"buy","type":"buy","price":"1","origQty":"1","status":0}]},"error_code":0,"ts":1772335196000}`)
			case "/v2/supplement/cancel_order.do":
				http.Error(w, "bad request", http.StatusBadRequest)
			default:
				http.Error(w, "unexpected path", http.StatusNotFound)
			}
		}))
		result, err := ex.CancelAllOrders(t.Context(), &order.Cancel{Pair: spotTestPair, AssetType: asset.Spot, Side: order.Buy})
		require.NoError(t, err, "CancelAllOrders must not error when one of its cancellations fails")
		_, cancelErr := ex.CancelExistingOrder(t.Context(), &OrderReferenceRequest{Pair: spotTestPair, OrderID: "buy"})
		require.Error(t, cancelErr, "CancelExistingOrder must report the failed request")
		assert.Equal(t, order.CancelAllResponse{Status: map[string]string{"buy": cancelErr.Error()}}, result, "CancelAllOrders should report a cancellation failing in transport with its error")
	})

	t.Run("context ended", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		ex, sent := newVenue(t, false, func() bool { cancel(); return false })
		result, err := ex.CancelAllOrders(ctx, &order.Cancel{Pair: spotTestPair, AssetType: asset.Spot, Side: order.Buy})
		require.ErrorIs(t, err, context.Canceled, "CancelAllOrders must stop once its context ends")
		assert.Equal(t, []string{"order buy btc_usdt"}, sent(), "CancelAllOrders should send no cancellation after its context ends")
		assert.Len(t, result.Status, 1, "CancelAllOrders should report the cancellation it sent")
		assert.NotEmpty(t, result.Status["buy"], "CancelAllOrders should report the outcome of the cancellation it sent")
	})

	t.Run("context ended after an acknowledged cancellation", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var mu sync.Mutex
		var cancelled []string
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v2/supplement/orders_info_no_deal.do":
				writeResponse(t, w, `{"result":true,"data":{"total":1,"page_length":200,"current_page":1,"orders":`+
					`[{"symbol":"btc_usdt","orderId":"buy","type":"buy","price":"1","origQty":"1","status":0},`+
					`{"symbol":"btc_usdt","orderId":"buy-maker","type":"buy_maker","price":"1","origQty":"1","status":0}]},"error_code":0,"ts":1772335196000}`)
			case "/v2/supplement/cancel_order.do":
				if !assert.NoError(t, r.ParseForm(), "the request should carry a form") {
					http.Error(w, "bad form", http.StatusBadRequest)
					return
				}
				mu.Lock()
				cancelled = append(cancelled, r.PostForm.Get("orderId"))
				mu.Unlock()
				writeResponse(t, w, `{"result":true,"data":{"orderId":"cancelled","status":-1},"error_code":0,"ts":1772335196000}`)
			default:
				http.Error(w, "unexpected path", http.StatusNotFound)
			}
		}), func(base http.RoundTripper) http.RoundTripper {
			// Ending the context only once the acknowledgement has been read in full leaves the first cancellation
			// succeeded whichever way the client's goroutines run
			return roundTripFunc(func(r *http.Request) (*http.Response, error) {
				resp, err := base.RoundTrip(r)
				if err != nil || r.URL.Path != "/v2/supplement/cancel_order.do" {
					return resp, err
				}
				body, err := io.ReadAll(resp.Body)
				if closeErr := resp.Body.Close(); err == nil {
					err = closeErr
				}
				resp.Body = io.NopCloser(bytes.NewReader(body))
				cancel()
				return resp, err
			})
		})
		result, err := ex.CancelAllOrders(ctx, &order.Cancel{Pair: spotTestPair, AssetType: asset.Spot, Side: order.Buy})
		require.ErrorIs(t, err, context.Canceled, "CancelAllOrders must stop once its context ends")
		mu.Lock()
		defer mu.Unlock()
		assert.Equal(t, []string{"buy"}, cancelled, "CancelAllOrders should send no cancellation after its context ends")
		assert.Equal(t, order.CancelAllResponse{Status: map[string]string{"buy": order.Cancelled.String()}}, result, "CancelAllOrders should report the cancellation LBank acknowledged")
	})

	t.Run("context ended during a later cancellation", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var cancellations int
		ex, sent := newVenue(t, false, func() bool {
			cancellations++
			if cancellations < 2 {
				return false
			}
			cancel()
			return true
		})
		result, err := ex.CancelAllOrders(ctx, &order.Cancel{Pair: spotTestPair, AssetType: asset.Spot, Side: order.Buy})
		require.ErrorIs(t, err, context.Canceled, "CancelAllOrders must stop once its context ends")
		assert.Equal(t, []string{"order buy btc_usdt", "order buy-market btc_usdt"}, sent(), "CancelAllOrders should send no cancellation after its context ends")
		require.Len(t, result.Status, 2, "CancelAllOrders must report both cancellations it sent")
		assert.Equal(t, order.Cancelled.String(), result.Status["buy"], "CancelAllOrders should report the cancellation LBank acknowledged")
		assert.NotEmpty(t, result.Status["buy-market"], "CancelAllOrders should report why the unanswered cancellation failed")
		assert.NotEqual(t, order.Cancelled.String(), result.Status["buy-market"], "CancelAllOrders should not report an unanswered cancellation as cancelled")
	})

	t.Run("context ended during the last cancellation", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		ex, sent := newVenue(t, false, func() bool { cancel(); return true })
		result, err := ex.CancelAllOrders(ctx, &order.Cancel{Pair: spotTestPair, AssetType: asset.Spot, Side: order.Sell, Type: order.Market})
		require.ErrorIs(t, err, context.Canceled, "CancelAllOrders must report a context ended during its last cancellation")
		assert.Equal(t, []string{"order sell-market btc_usdt"}, sent(), "CancelAllOrders should cancel the one matching order")
		assert.Len(t, result.Status, 1, "CancelAllOrders should report the cancellation it sent")
		assert.NotEmpty(t, result.Status["sell-market"], "CancelAllOrders should report why the unanswered cancellation failed")
		assert.NotEqual(t, order.Cancelled.String(), result.Status["sell-market"], "CancelAllOrders should not report an unanswered cancellation as cancelled")
	})
}

func TestGetServerTime(t *testing.T) { //nolint:tparallel // Cases share the package exchange and run in order
	t.Parallel()
	t.Run("unsupported asset", func(t *testing.T) {
		_, err := e.GetServerTime(t.Context(), asset.Margin)
		require.ErrorIs(t, err, asset.ErrNotSupported, "GetServerTime must reject an asset LBank doesn't trade")
	})

	for a, exp := range map[asset.Item]time.Time{asset.Spot: time.UnixMilli(1792890784108), asset.USDTMarginedFutures: time.UnixMilli(1792890789640)} {
		t.Run(a.String(), func(t *testing.T) {
			result, err := e.GetServerTime(t.Context(), a)
			require.NoErrorf(t, err, "GetServerTime must not error for %s", a)
			if mockTests {
				assert.Equalf(t, exp, result, "GetServerTime should return the %s server time", a)
				return
			}
			assert.WithinDurationf(t, time.Now(), result, time.Minute, "GetServerTime should return the current %s server time", a)
		})
	}
}

func TestGetOrderInfo(t *testing.T) { //nolint:tparallel // Cases share the package exchange and run in order
	t.Parallel()
	t.Run("contracts", func(t *testing.T) {
		_, err := e.GetOrderInfo(t.Context(), "1", futuresTestPair, asset.USDTMarginedFutures)
		require.ErrorIs(t, err, asset.ErrNotSupported, "GetOrderInfo must reject contracts")
	})

	t.Run("no order ID", func(t *testing.T) {
		_, err := e.GetOrderInfo(t.Context(), "", spotTestPair, asset.Spot)
		require.ErrorIs(t, err, order.ErrOrderIDNotSet, "GetOrderInfo must require an order ID")
	})

	t.Run("no pair", func(t *testing.T) {
		_, err := e.GetOrderInfo(t.Context(), "1", currency.EMPTYPAIR, asset.Spot)
		require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetOrderInfo must require the order's pair")
	})

	t.Run("order ID", func(t *testing.T) {
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		if !mockTests {
			_, err := e.GetOrderInfo(t.Context(), "fc2e51b9-2e6e-4949-a5f3-35a4f10c0554", spotTestPair, asset.Spot)
			assert.Error(t, err, "GetOrderInfo should report an order the account doesn't hold")
			return
		}
		result, err := e.GetOrderInfo(t.Context(), "fc2e51b9-2e6e-4949-a5f3-35a4f10c0554", spotTestPair, asset.Spot)
		require.NoError(t, err, "GetOrderInfo must not error")
		exp := &order.Detail{
			Exchange: e.Name, OrderID: "fc2e51b9-2e6e-4949-a5f3-35a4f10c0554", ClientOrderID: "4b11c4ac-d54a-4bb5-86f9-06322174a036", Pair: spotTestPair,
			AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, TimeInForce: order.PostOnly, Status: order.PartiallyFilledCancelled,
			Price: 51000, Amount: 0.001, QuoteAmount: 51, ExecutedAmount: 0.0004, ExecutedQuoteAmount: 20.4, Date: time.UnixMilli(1772335196123),
			LastUpdated: time.UnixMilli(1772335197000),
		}
		require.InDelta(t, 0.0006, result.RemainingAmount, 1e-12, "GetOrderInfo must return the amount left")
		require.InDelta(t, 51000, result.AverageExecutedPrice, 1e-9, "GetOrderInfo must return the average price")
		result.RemainingAmount, result.AverageExecutedPrice = 0, 0
		assert.Equal(t, exp, result, "GetOrderInfo should return the order in any state")
	})
}

func TestGetDepositAddress(t *testing.T) {
	t.Parallel()
	t.Run("no coin", func(t *testing.T) {
		_, err := e.GetDepositAddress(t.Context(), currency.EMPTYCODE, "", "trc20")
		require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetDepositAddress must require a coin")
	})

	t.Run("chain given", func(t *testing.T) {
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetDepositAddress(t.Context(), currency.USDT, "", "trc20")
		require.NoError(t, err, "GetDepositAddress must not error")
		if !mockTests {
			assert.NotEmpty(t, result.Address, "GetDepositAddress should return an address")
			return
		}
		assert.Equal(t, &deposit.Address{Address: "TDxtabCC8iQwaxUUrPcE4WL2jArGAfvQ5A", Chain: "trc20"}, result, "GetDepositAddress should return the chain's address")
	})

	t.Run("default chain", func(t *testing.T) {
		if !mockTests {
			t.Skip("The XRP address and memo expected are the mock's, not the live account's")
		}
		result, err := e.GetDepositAddress(t.Context(), currency.XRP, "", "")
		require.NoError(t, err, "GetDepositAddress must not error on the default chain")
		assert.Equal(t, &deposit.Address{Address: "rLbKJjgXNjTGLFrEXbF5yBuWR3XWHF5nMa", Tag: "107824"}, result, "GetDepositAddress should return the address and its memo as the tag")
	})

	t.Run("no address", func(t *testing.T) {
		t.Parallel()
		empty := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			writeResponse(t, w, `{"result":true,"data":{"address":"","memo":null,"coin":"usdt"},"error_code":0}`)
		}))
		_, err := empty.GetDepositAddress(t.Context(), currency.USDT, "", "")
		assert.ErrorIs(t, err, deposit.ErrAddressNotFound, "GetDepositAddress should report a coin without an address")
	})
}

func TestWithdrawCryptocurrencyFunds(t *testing.T) {
	t.Parallel()
	t.Run("invalid request", func(t *testing.T) {
		t.Parallel()
		_, err := e.WithdrawCryptocurrencyFunds(t.Context(), &withdraw.Request{Exchange: e.Name, Type: withdraw.Crypto, Currency: currency.USDT, Amount: 10})
		require.Error(t, err, "WithdrawCryptocurrencyFunds must validate the request")
	})

	// A withdrawal cannot be undone, so the live case sends less than LBank's minimum to no address
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("The mock records no reply to a request built to be refused")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		// The fee is looked up first, so a lookup LBank refuses fails here rather than passing as the withdrawal's refusal,
		// and a zero fee, which WithdrawCryptocurrencyFunds would look up again, is sent as one LBank must refuse
		fee, err := e.networkWithdrawalFee(t.Context(), currency.USDT, "trc20", liveWithdrawalAmount)
		require.NoError(t, err, "networkWithdrawalFee must not error")
		if fee == 0 {
			fee = liveWithdrawalAmount
		}
		_, err = e.WithdrawCryptocurrencyFunds(t.Context(), &withdraw.Request{
			Exchange: e.Name,
			Type:     withdraw.Crypto,
			Currency: currency.USDT,
			Amount:   liveWithdrawalAmount,
			Crypto:   withdraw.CryptoRequest{Address: liveMalformedAddress, Chain: "trc20", FeeAmount: fee},
		})
		requireRefusedOnMerits(t, err, "WithdrawCryptocurrencyFunds", withdrawalRefusalCodes)
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("A withdrawal LBank accepts moves funds off LBank, which a live test cannot undo")
		}
		newRequest := func() *withdraw.Request {
			return &withdraw.Request{
				Exchange:    e.Name,
				Type:        withdraw.Crypto,
				Currency:    currency.USDT,
				Amount:      10,
				Description: "gct",
				Crypto:      withdraw.CryptoRequest{Address: "TDxtabCC8iQwaxUUrPcE4WL2jArGAfvQ5A", Chain: "trc20"},
			}
		}
		t.Run("fee looked up", func(t *testing.T) {
			result, err := e.WithdrawCryptocurrencyFunds(t.Context(), newRequest())
			require.NoError(t, err, "WithdrawCryptocurrencyFunds must not error")
			assert.Equal(t, &withdraw.ExchangeResponse{ID: "1900378"}, result, "WithdrawCryptocurrencyFunds should return the withdrawal's ID")
		})
		t.Run("fee and client ID given", func(t *testing.T) {
			req := newRequest()
			req.Crypto.FeeAmount, req.ClientOrderID = 1.5, "gct-withdrawal-1"
			result, err := e.WithdrawCryptocurrencyFunds(t.Context(), req)
			require.NoError(t, err, "WithdrawCryptocurrencyFunds must not error with a fee")
			assert.Equal(t, &withdraw.ExchangeResponse{ID: "1900377"}, result, "WithdrawCryptocurrencyFunds should send the fee and client ID given")
		})
		t.Run("chain without a fee", func(t *testing.T) {
			req := newRequest()
			req.Crypto.Chain, req.ClientOrderID = "bep20", "gct-withdrawal-1"
			_, err := e.WithdrawCryptocurrencyFunds(t.Context(), req)
			assert.ErrorIs(t, err, currency.ErrCurrencyNotFound, "WithdrawCryptocurrencyFunds should report a chain it finds no fee for")
		})
	})
}

func TestNetworkWithdrawalFee(t *testing.T) { //nolint:tparallel // Cases share the package exchange and run in order
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	for _, tc := range []struct {
		name  string
		coin  currency.Code
		chain string
		exp   float64
	}{
		{name: "USDT on its default chain", coin: currency.USDT, exp: 1.5},
		{name: "USDT on a chain named in upper case", coin: currency.USDT, chain: "TRC20", exp: 1.5},
		{name: "USDT on another chain", coin: currency.USDT, chain: "erc20", exp: 1.1},
		{name: "DOGE on its default chain", coin: currency.DOGE, exp: 9.7059},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := e.networkWithdrawalFee(t.Context(), tc.coin, tc.chain, 100)
			require.NoErrorf(t, err, "networkWithdrawalFee must not error for %s on %q", tc.coin, tc.chain)
			if mockTests {
				assert.InDeltaf(t, tc.exp, got, 1e-12, "networkWithdrawalFee should return the fee of %s on %q", tc.coin, tc.chain)
			}
		})
	}

	t.Run("coin without chains", func(t *testing.T) {
		_, err := e.networkWithdrawalFee(t.Context(), currency.BTC, "", 1)
		assert.ErrorIs(t, err, currency.ErrCurrencyNotFound, "networkWithdrawalFee should report a coin the account has no chains for")
	})
}

func TestWithdrawalFee(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		feeType uint64
		exp     float64
	}{
		{name: "unset fee type", feeType: 0, exp: 2},
		{name: "fixed fee", feeType: 1, exp: 2},
		{name: "fee rate", feeType: 2, exp: 0.5},
		{name: "fixed fee and fee rate", feeType: 3, exp: 2.5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.InDeltaf(t, tc.exp, withdrawalFee(tc.feeType, 2, 0.005, 100), 1e-12, "withdrawalFee should charge fee type %d", tc.feeType)
		})
	}
}

func TestWithdrawFiatFunds(t *testing.T) {
	t.Parallel()
	_, err := e.WithdrawFiatFunds(t.Context(), &withdraw.Request{})
	assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "WithdrawFiatFunds should report LBank can't withdraw fiat")
}

func TestWithdrawFiatFundsToInternationalBank(t *testing.T) {
	t.Parallel()
	_, err := e.WithdrawFiatFundsToInternationalBank(t.Context(), &withdraw.Request{})
	assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "WithdrawFiatFundsToInternationalBank should report LBank can't withdraw fiat")
}

func TestGetActiveOrders(t *testing.T) { //nolint:tparallel // Cases share the package exchange and run in order
	t.Parallel()
	t.Run("contracts", func(t *testing.T) {
		_, err := e.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.USDTMarginedFutures, Side: order.AnySide, Type: order.AnyType})
		require.ErrorIs(t, err, asset.ErrNotSupported, "GetActiveOrders must reject contracts")
	})

	// Without pairs the enabled pairs are listed, BTC-USDT alone in the test config
	t.Run("enabled pairs", func(t *testing.T) {
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType})
		require.NoError(t, err, "GetActiveOrders must not error")
		if !mockTests {
			assert.NotNil(t, result, "GetActiveOrders should return the open orders")
			return
		}
		exp := order.FilteredOrders{
			{
				Exchange: e.Name, OrderID: "11f0e0a7-eac3-436b-b2d3-779c4f910e31", ClientOrderID: "8e145780-033c-4f59-8cdc-c2e75856db65", Pair: spotTestPair,
				AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, TimeInForce: order.GoodTillCancel, Status: order.Active, Price: 50000, Amount: 0.01,
				QuoteAmount: 500, RemainingAmount: 0.01, Date: time.UnixMilli(1772335195111), LastUpdated: time.UnixMilli(1772335196000),
			},
			{
				Exchange: e.Name, OrderID: "46e9dbe6-688b-4337-b7b8-e91cfb3e2cd5", Pair: spotTestPair, AssetType: asset.Spot, Side: order.Sell, Type: order.Limit,
				TimeInForce: order.FillOrKill, Status: order.PartiallyFilled, Price: 100000, Amount: 0.01, QuoteAmount: 1000, ExecutedAmount: 0.003,
				RemainingAmount: 0.007, ExecutedQuoteAmount: 300, AverageExecutedPrice: 100000, Date: time.UnixMilli(1772335195222), LastUpdated: time.UnixMilli(1772335199000),
			},
		}
		assert.Equal(t, exp, result, "GetActiveOrders should return the open orders")
	})
}

func TestGetOrderHistory(t *testing.T) { //nolint:tparallel // Cases share the package exchange and run in order
	t.Parallel()
	t.Run("contracts", func(t *testing.T) {
		_, err := e.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.USDTMarginedFutures, Side: order.AnySide, Type: order.AnyType})
		require.ErrorIs(t, err, asset.ErrNotSupported, "GetOrderHistory must reject contracts")
	})

	t.Run("spot pair", func(t *testing.T) {
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType, Pairs: currency.Pairs{spotTestPair}})
		require.NoError(t, err, "GetOrderHistory must not error")
		if !mockTests {
			assert.NotNil(t, result, "GetOrderHistory should return the order history")
			return
		}
		exp := order.FilteredOrders{
			{
				Exchange: e.Name, OrderID: "2539cee7-a0de-4caa-bbbe-993d39bc8efb", Pair: spotTestPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit,
				TimeInForce: order.GoodTillCancel, Status: order.Cancelled, Price: 51000, Amount: 0.01, QuoteAmount: 510, RemainingAmount: 0.01,
				Date: time.UnixMilli(1772335195333), LastUpdated: time.UnixMilli(1772335196000),
			},
			{
				Exchange: e.Name, OrderID: "5ca490f9-eede-45c7-82fe-89b6beb3fd7b", Pair: spotTestPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Market,
				Status: order.Filled, QuoteAmount: 100, ExecutedAmount: 0.00125, ExecutedQuoteAmount: 100, AverageExecutedPrice: 80000,
				Date: time.UnixMilli(1772335195444), LastUpdated: time.UnixMilli(1772335197000),
			},
		}
		assert.Equal(t, exp, result, "GetOrderHistory should return the cancelled and filled orders")
	})
}

func TestListOrders(t *testing.T) {
	t.Parallel()
	// orders returns a page of open limit orders whose IDs carry the page's prefix. Their sides and times change out of
	// step, so a pager that sorts orders rather than keeping the venue's order fails
	orders := func(prefix string, count int) []OrderResponse {
		resp := make([]OrderResponse, count)
		for i := range resp {
			side := "buy"
			if i%3 == 0 {
				side = "sell"
			}
			at := types.Time(time.UnixMilli(int64(i % 2)))
			resp[i] = OrderResponse{OrderID: prefix + strconv.Itoa(i), Type: side, Price: 1, OriginalQuantity: 1, CreateTime: at, UpdateTime: at}
		}
		return resp
	}
	// ids returns the IDs of pages of orders, in order
	ids := func(pages ...[]OrderResponse) []string {
		var resp []string
		for _, p := range pages {
			for i := range p {
				resp = append(resp, p[i].OrderID)
			}
		}
		return resp
	}
	ethPair := currency.NewPairWithDelimiter("eth", "usdt", currency.UnderscoreDelimiter)
	for _, tc := range []struct {
		name string
		page func(n uint64) *OrdersPageResponse
		// pages is the number of pages each pair should be asked for, and exp the IDs of the orders each should return,
		// before the venue prefixes them with the pair
		pages int
		exp   []string
		err   error
	}{
		{
			name: "short page",
			page: func(n uint64) *OrdersPageResponse {
				if n == 1 {
					return &OrdersPageResponse{Orders: orders("a", maxOrdersPageLength)}
				}
				return &OrdersPageResponse{Orders: orders("b", 3)}
			},
			pages: 2, exp: ids(orders("a", maxOrdersPageLength), orders("b", 3)),
		},
		{
			name: "last page by total",
			page: func(uint64) *OrdersPageResponse {
				return &OrdersPageResponse{Total: 1, Orders: orders("a", maxOrdersPageLength)}
			},
			pages: 1, exp: ids(orders("a", maxOrdersPageLength)),
		},
		{
			name: "last of several pages by total",
			page: func(n uint64) *OrdersPageResponse {
				if n < 3 {
					return &OrdersPageResponse{Total: 3, Orders: orders(strconv.FormatUint(n, 10)+"-", maxOrdersPageLength)}
				}
				return &OrdersPageResponse{Total: 3, Orders: orders("3-", 1)}
			},
			pages: 3, exp: ids(orders("1-", maxOrdersPageLength), orders("2-", maxOrdersPageLength), orders("3-", 1)),
		},
		{
			name: "full last page by total",
			page: func(n uint64) *OrdersPageResponse {
				return &OrdersPageResponse{Total: 2, Orders: orders(strconv.FormatUint(n, 10)+"-", maxOrdersPageLength)}
			},
			pages: 2, exp: ids(orders("1-", maxOrdersPageLength), orders("2-", maxOrdersPageLength)),
		},
		{
			name: "empty page",
			page: func(n uint64) *OrdersPageResponse {
				if n == 1 {
					return &OrdersPageResponse{Orders: orders("a", maxOrdersPageLength)}
				}
				return &OrdersPageResponse{}
			},
			pages: 2, exp: ids(orders("a", maxOrdersPageLength)),
		},
		{
			name:  "repeated page",
			page:  func(uint64) *OrdersPageResponse { return &OrdersPageResponse{Orders: orders("a", maxOrdersPageLength)} },
			pages: 2, exp: ids(orders("a", maxOrdersPageLength)),
		},
		{
			name: "endless pages",
			page: func(n uint64) *OrdersPageResponse {
				return &OrdersPageResponse{Orders: orders(strconv.FormatUint(n, 10)+"-", maxOrdersPageLength)}
			},
			pages: maxOrderPages, err: errHistoryPageLimit,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			asked := make(map[string][]uint64)
			list := func(_ context.Context, req *OrdersPageRequest) (*OrdersPageResponse, error) {
				assert.Equal(t, uint64(maxOrdersPageLength), req.PageLength, "listOrders should ask for full pages")
				asked[req.Pair.String()] = append(asked[req.Pair.String()], req.CurrentPage)
				if len(asked[req.Pair.String()]) > maxOrderPages {
					// Refused, so a pager no longer stopped by its page limit fails rather than pages forever
					return nil, errRequestFailed
				}
				resp := tc.page(req.CurrentPage)
				// Each pair's order IDs carry the pair, so a pager returning one pair's orders for another fails
				for i := range resp.Orders {
					resp.Orders[i].OrderID = req.Pair.String() + "/" + resp.Orders[i].OrderID
				}
				return resp, nil
			}
			pairs := currency.Pairs{spotTestPair, ethPair}
			if tc.err != nil {
				pairs = pairs[:1]
			}
			result, err := e.listOrders(t.Context(), pairs, list)
			if tc.err != nil {
				require.ErrorIs(t, err, tc.err, "listOrders must stop paging at the page limit")
				assert.Len(t, asked[spotTestPair.String()], tc.pages, "listOrders should ask for pages up to the limit")
				return
			}
			require.NoError(t, err, "listOrders must not error")
			expPages := make([]uint64, tc.pages)
			for i := range expPages {
				expPages[i] = uint64(i) + 1
			}
			exp := map[string][]uint64{spotTestPair.String(): expPages, ethPair.String(): expPages}
			assert.Equal(t, exp, asked, "listOrders should page each pair from the first page")
			var expOrders []string
			for _, pair := range pairs {
				for _, id := range tc.exp {
					expOrders = append(expOrders, pair.String()+" "+pair.String()+"/"+id)
				}
			}
			got := make([]string, len(result))
			for i := range result {
				got[i] = result[i].Pair.String() + " " + result[i].OrderID
			}
			assert.Equal(t, expOrders, got, "listOrders should return each pair's orders once, in the order of their pages")
		})
	}

	t.Run("each pair's own page total", func(t *testing.T) {
		t.Parallel()
		totals := map[string]uint64{spotTestPair.String(): 2, ethPair.String(): 3}
		asked := make(map[string][]uint64)
		list := func(_ context.Context, req *OrdersPageRequest) (*OrdersPageResponse, error) {
			asked[req.Pair.String()] = append(asked[req.Pair.String()], req.CurrentPage)
			total := totals[req.Pair.String()]
			if req.CurrentPage > total {
				return nil, errRequestFailed
			}
			return &OrdersPageResponse{Total: total, Orders: orders(req.Pair.String()+"/"+strconv.FormatUint(req.CurrentPage, 10)+"-", maxOrdersPageLength)}, nil
		}
		result, err := e.listOrders(t.Context(), currency.Pairs{spotTestPair, ethPair}, list)
		require.NoError(t, err, "listOrders must not error")
		exp := map[string][]uint64{spotTestPair.String(): {1, 2}, ethPair.String(): {1, 2, 3}}
		assert.Equal(t, exp, asked, "listOrders should end each pair's listing at its own page total")
		assert.Len(t, result, 5*maxOrdersPageLength, "listOrders should return every page of each pair's orders")
	})

	// Not parallel, so it runs before the endless listing rather than holding its 200,000 orders at the same time
	t.Run("last page at the page limit", func(t *testing.T) {
		var asked uint64
		list := func(_ context.Context, req *OrdersPageRequest) (*OrdersPageResponse, error) {
			asked++
			if req.CurrentPage > maxOrderPages {
				return nil, errRequestFailed
			}
			return &OrdersPageResponse{Total: maxOrderPages, Orders: orders(strconv.FormatUint(req.CurrentPage, 10)+"-", maxOrdersPageLength)}, nil
		}
		result, err := e.listOrders(t.Context(), currency.Pairs{spotTestPair}, list)
		require.NoError(t, err, "listOrders must return a listing whose last page is the page limit")
		assert.Equal(t, uint64(maxOrderPages), asked, "listOrders should ask for every page up to the limit")
		require.Len(t, result, maxOrderPages*maxOrdersPageLength, "listOrders must return every order of a listing ending at the page limit")
		exp := strconv.Itoa(maxOrderPages) + "-" + strconv.Itoa(maxOrdersPageLength-1)
		assert.Equal(t, exp, result[len(result)-1].OrderID, "listOrders should return the last page's orders last")
	})

	t.Run("listing refused", func(t *testing.T) {
		t.Parallel()
		listErr := func(context.Context, *OrdersPageRequest) (*OrdersPageResponse, error) { return nil, errRequestFailed }
		_, err := e.listOrders(t.Context(), currency.Pairs{spotTestPair}, listErr)
		assert.ErrorIs(t, err, errRequestFailed, "listOrders should return a listing's error")
	})

	t.Run("order it can't map", func(t *testing.T) {
		t.Parallel()
		badOrder := func(context.Context, *OrdersPageRequest) (*OrdersPageResponse, error) {
			return &OrdersPageResponse{Orders: []OrderResponse{{OrderID: "1", Type: "hold"}}}, nil
		}
		_, err := e.listOrders(t.Context(), currency.Pairs{spotTestPair}, badOrder)
		assert.ErrorIs(t, err, order.ErrSideIsInvalid, "listOrders should return an order it can't map as an error")
	})
}

func TestGetFeeByType(t *testing.T) {
	t.Parallel()
	t.Run("nil fee builder", func(t *testing.T) {
		_, err := e.GetFeeByType(t.Context(), nil)
		require.ErrorIs(t, err, common.ErrNilPointer, "GetFeeByType must reject a nil fee builder")
	})

	for _, tc := range []struct {
		name    string
		builder *exchange.FeeBuilder
		exp     float64
	}{
		{name: "offline trade", builder: &exchange.FeeBuilder{FeeType: exchange.OfflineTradeFee, Pair: spotTestPair, PurchasePrice: 50000, Amount: 0.01}, exp: 0.5},
		{name: "taker trade", builder: &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Pair: spotTestPair, PurchasePrice: 50000, Amount: 0.01}, exp: 0.5},
		{name: "maker trade", builder: &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Pair: spotTestPair, IsMaker: true, PurchasePrice: 50000, Amount: 0.01}, exp: 0.4},
		{name: "withdrawal", builder: &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyWithdrawalFee, Pair: spotTestPair, Amount: 1}, exp: 0.00005},
		{name: "bank deposit", builder: &exchange.FeeBuilder{FeeType: exchange.InternationalBankDepositFee, Amount: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := e.GetFeeByType(t.Context(), tc.builder)
			require.NoErrorf(t, err, "GetFeeByType must not error for a %s", tc.name)
			if mockTests {
				assert.InDeltaf(t, tc.exp, got, 1e-12, "GetFeeByType should return the fee of a %s", tc.name)
			} else {
				assert.GreaterOrEqualf(t, got, 0.0, "GetFeeByType should return the fee of a %s", tc.name)
			}
		})
	}

	// Without credentials a trade's fee is the standard rate
	t.Run("trade without credentials", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, setupTestExchange(ex), "setupTestExchange must not error")
		got, err := ex.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Pair: spotTestPair, IsMaker: true, PurchasePrice: 50000, Amount: 0.01})
		require.NoError(t, err, "GetFeeByType must not error without credentials")
		assert.InDelta(t, 0.5, got, 1e-12, "GetFeeByType should charge the standard rate without credentials")
	})
}

func TestGetAvailableTransferChains(t *testing.T) { //nolint:tparallel // Cases share the package exchange and run in order
	t.Parallel()
	t.Run("no coin", func(t *testing.T) {
		_, err := e.GetAvailableTransferChains(t.Context(), currency.EMPTYCODE)
		require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetAvailableTransferChains must require a coin")
	})

	t.Run("coin", func(t *testing.T) {
		result, err := e.GetAvailableTransferChains(t.Context(), currency.USDT)
		require.NoError(t, err, "GetAvailableTransferChains must not error")
		if mockTests {
			assert.Equal(t, []string{"trc20", "erc20", "omni"}, result, "GetAvailableTransferChains should return every chain LBank lists for the coin")
			return
		}
		assert.Contains(t, result, "trc20", "GetAvailableTransferChains should return the coin's chains")
	})
}

func TestValidateAPICredentials(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	assert.NoError(t, e.ValidateAPICredentials(t.Context(), asset.Spot), "ValidateAPICredentials should accept working credentials")
}

func TestGetHistoricCandles(t *testing.T) { //nolint:tparallel // Cases share the package exchange and run in order
	t.Parallel()
	start := time.Unix(1792800000, 0)
	t.Run("contracts", func(t *testing.T) {
		_, err := e.GetHistoricCandles(t.Context(), futuresTestPair, asset.USDTMarginedFutures, kline.OneHour, start, start.Add(6*time.Hour))
		require.ErrorIs(t, err, asset.ErrNotSupported, "GetHistoricCandles must reject contracts, whose candles LBank doesn't serve")
	})

	// These candles are long settled, so the live venue returns the same ones
	t.Run("hour candles", func(t *testing.T) {
		result, err := e.GetHistoricCandles(t.Context(), spotTestPair, asset.Spot, kline.OneHour, start, start.Add(6*time.Hour))
		require.NoError(t, err, "GetHistoricCandles must not error")
		exp := &kline.Item{
			Exchange: e.Name, Pair: spotTestPair, Asset: asset.Spot, Interval: kline.OneHour,
			Candles: []kline.Candle{
				{Time: start, Open: 81189.8, High: 81211.94, Low: 80608.01, Close: 80622.55, Volume: 195.01898},
				{Time: start.Add(time.Hour), Open: 80622.55, High: 80962.64, Low: 80620.45, Close: 80932.06, Volume: 80.85023},
				{Time: start.Add(2 * time.Hour), Open: 80932.06, High: 80992.09, Low: 80845.76, Close: 80990.93, Volume: 42.19741},
				{Time: start.Add(3 * time.Hour), Open: 80990.93, High: 81090.86, Low: 80848.43, Close: 80971.68, Volume: 90.46431},
				{Time: start.Add(4 * time.Hour), Open: 80971.68, High: 81092.52, Low: 80841.71, Close: 80880.94, Volume: 90.22035},
				{Time: start.Add(5 * time.Hour), Open: 80880.94, High: 80889.36, Low: 80726.48, Close: 80770.51, Volume: 205.79895},
			},
		}
		assert.Equal(t, exp, result, "GetHistoricCandles should return the window's candles")
	})

	// LBank's day candles start at midnight UTC+8, so UTC day candles are built from 4 hour candles
	t.Run("day candles", func(t *testing.T) {
		dayStart := time.Unix(1792627200, 0)
		result, err := e.GetHistoricCandles(t.Context(), spotTestPair, asset.Spot, kline.OneDay, dayStart, dayStart.Add(48*time.Hour))
		require.NoError(t, err, "GetHistoricCandles must not error for day candles")
		assert.Equal(t, expDayCandles(dayStart), result, "GetHistoricCandles should build UTC day candles")
	})
}

// expDayCandles returns the UTC day candles of BTC-USDT built from the 4 hour candles the fixtures record from the day
// given
func expDayCandles(start time.Time) *kline.Item {
	return &kline.Item{
		Exchange: e.Name, Pair: spotTestPair, Asset: asset.Spot, Interval: kline.OneDay,
		Candles: []kline.Candle{
			{Time: start, Open: 84096.12, High: 84375.88, Low: 80941.53, Close: 81416.8, Volume: 913.88683 + 784.74756 + 766.37354 + 1131.02148 + 767.52199 + 271.31405},
			{Time: start.Add(24 * time.Hour), Open: 81416.8, High: 82052.3, Low: 80520.54, Close: 81189.8, Volume: 708.54744 + 347.2973 + 422.73095 + 1323.01356 + 501.55758 + 621.80753},
		},
	}
}

func TestGetHistoricCandlesExtended(t *testing.T) {
	t.Parallel()
	start := time.Unix(1792627200, 0)
	t.Run("contracts", func(t *testing.T) {
		t.Parallel()
		_, err := e.GetHistoricCandlesExtended(t.Context(), futuresTestPair, asset.USDTMarginedFutures, kline.OneDay, start, start.Add(48*time.Hour))
		require.ErrorIs(t, err, asset.ErrNotSupported, "GetHistoricCandlesExtended must reject contracts, whose candles LBank doesn't serve")
	})

	t.Run("UTC day candles", func(t *testing.T) {
		t.Parallel()
		result, err := e.GetHistoricCandlesExtended(t.Context(), spotTestPair, asset.Spot, kline.OneDay, start, start.Add(48*time.Hour))
		require.NoError(t, err, "GetHistoricCandlesExtended must not error")
		assert.Equal(t, expDayCandles(start), result, "GetHistoricCandlesExtended should build UTC day candles")
	})

	t.Run("ranges", func(t *testing.T) {
		t.Parallel()
		var mu sync.Mutex
		var asked []string
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			mu.Lock()
			asked = append(asked, q.Get("time")+"/"+q.Get("size"))
			mu.Unlock()
			from, err := strconv.ParseInt(q.Get("time"), 10, 64)
			if !assert.NoError(t, err, "GetHistoricCandlesExtended should send a start in seconds") {
				http.Error(w, "bad time", http.StatusBadRequest)
				return
			}
			size, err := strconv.Atoi(q.Get("size"))
			if !assert.NoError(t, err, "GetHistoricCandlesExtended should send a size") {
				http.Error(w, "bad size", http.StatusBadRequest)
				return
			}
			candles := make([]string, size)
			for i := range candles {
				candles[i] = fmt.Sprintf("[%d,1,2,0.5,1.5,%d]", from+int64(i)*3600, i+1)
			}
			writeResponse(t, w, `{"result":"true","data":[`+strings.Join(candles, ",")+`],"error_code":0}`)
		}))
		ex.Features.Enabled.Kline.GlobalResultLimit = 3
		hourStart := time.Unix(1792800000, 0)
		result, err := ex.GetHistoricCandlesExtended(t.Context(), spotTestPair, asset.Spot, kline.OneHour, hourStart, hourStart.Add(7*time.Hour))
		require.NoError(t, err, "GetHistoricCandlesExtended must not error")
		assert.Equal(t, []string{"1792800000/3", "1792810800/3", "1792821600/1"}, asked, "GetHistoricCandlesExtended should ask for each range's candles alone")
		exp := &kline.Item{Exchange: ex.Name, Pair: spotTestPair, Asset: asset.Spot, Interval: kline.OneHour}
		for i, volume := range []float64{1, 2, 3, 1, 2, 3, 1} {
			exp.Candles = append(exp.Candles, kline.Candle{Time: hourStart.Add(time.Duration(i) * time.Hour), Open: 1, High: 2, Low: 0.5, Close: 1.5, Volume: volume})
		}
		assert.Equal(t, exp, result, "GetHistoricCandlesExtended should join the ranges' candles")
	})
}

func TestGetFuturesContractDetails(t *testing.T) { //nolint:tparallel // Cases share the package exchange and run in order
	t.Parallel()
	t.Run("spot", func(t *testing.T) {
		_, err := e.GetFuturesContractDetails(t.Context(), asset.Spot)
		require.ErrorIs(t, err, futures.ErrNotFuturesAsset, "GetFuturesContractDetails must reject spot")
	})

	t.Run("coin margined futures", func(t *testing.T) {
		_, err := e.GetFuturesContractDetails(t.Context(), asset.CoinMarginedFutures)
		require.ErrorIs(t, err, asset.ErrNotSupported, "GetFuturesContractDetails must reject coin margined futures, which LBank doesn't list")
	})

	t.Run("USDT margined futures", func(t *testing.T) {
		result, err := e.GetFuturesContractDetails(t.Context(), asset.USDTMarginedFutures)
		require.NoError(t, err, "GetFuturesContractDetails must not error")
		if !mockTests {
			assert.NotEmpty(t, result, "GetFuturesContractDetails should return contracts")
			return
		}
		usdt := currency.NewCode("USDT")
		btc := currency.NewPair(currency.NewCode("BTC"), usdt)
		eth := currency.NewPair(currency.NewCode("ETH"), usdt)
		exp := []futures.Contract{
			{
				Exchange: e.Name, Name: btc, Underlying: btc, Asset: asset.USDTMarginedFutures, IsActive: true, Type: futures.Perpetual,
				SettlementType: futures.Linear, SettlementCurrency: usdt, MarginCurrency: usdt, Multiplier: 1, MaxLeverage: 200,
			},
			{
				Exchange: e.Name, Name: eth, Underlying: eth, Asset: asset.USDTMarginedFutures, IsActive: true, Type: futures.Perpetual,
				SettlementType: futures.Linear, SettlementCurrency: usdt, MarginCurrency: usdt, Multiplier: 1, MaxLeverage: 200,
			},
		}
		assert.Equal(t, exp, result, "GetFuturesContractDetails should return every perpetual contract")
	})
}

func TestGetLatestFundingRates(t *testing.T) {
	t.Parallel()
	t.Run("nil request", func(t *testing.T) {
		_, err := e.GetLatestFundingRates(t.Context(), nil)
		require.ErrorIs(t, err, common.ErrNilPointer, "GetLatestFundingRates must reject a nil request")
	})

	t.Run("spot", func(t *testing.T) {
		_, err := e.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.Spot})
		require.ErrorIs(t, err, asset.ErrNotSupported, "GetLatestFundingRates must reject spot")
	})

	t.Run("unlisted contract", func(t *testing.T) {
		_, err := e.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.USDTMarginedFutures, Pair: currency.NewPair(currency.NewCode("NOPE"), currency.USDT)})
		require.ErrorIs(t, err, currency.ErrCurrencyNotFound, "GetLatestFundingRates must report a contract LBank doesn't list")
	})

	// Without a pair the enabled contracts' rates are returned, BTC-USDT alone in the test config
	for _, tc := range []struct {
		name string
		pair currency.Pair
	}{
		{name: "contract", pair: futuresTestPair},
		{name: "enabled contracts", pair: currency.EMPTYPAIR},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := e.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.USDTMarginedFutures, Pair: tc.pair})
			require.NoErrorf(t, err, "GetLatestFundingRates must not error for %q", tc.pair)
			require.Lenf(t, result, 1, "GetLatestFundingRates must return a rate for %q", tc.pair)
			require.NotZerof(t, result[0].TimeChecked, "GetLatestFundingRates must record when it checked the rate for %q", tc.pair)
			if !mockTests {
				assert.Truef(t, result[0].TimeOfNextRate.After(result[0].LatestRate.Time), "GetLatestFundingRates should return a rate before the next for %q", tc.pair)
				return
			}
			result[0].TimeChecked = time.Time{}
			exp := []fundingrate.LatestRateResponse{{
				Exchange: e.Name, Asset: asset.USDTMarginedFutures, Pair: futuresTestPair,
				LatestRate:     fundingrate.Rate{Time: time.UnixMilli(1792886400000), Rate: mustPreciseNumber(t, "0.00009783").Decimal()},
				TimeOfNextRate: time.UnixMilli(1792915200000),
			}}
			assert.Equalf(t, exp, result, "GetLatestFundingRates should return the rate set an interval before the next for %q", tc.pair)
		})
	}

	t.Run("contract without a rate", func(t *testing.T) {
		t.Parallel()
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/cfd/openApi/v1/pub/marketData" {
				http.Error(w, "unexpected path", http.StatusNotFound)
				return
			}
			// LBank sends a rate of zero as "0" or "0.0", and leaves the rates out for a contract it has none for
			writeResponse(t, w, `{"data":[{"symbol":"BTCUSDT","fundingRate":"0","positionFeeRate":"0","positionFeeTime":28800,"nextFeeTime":1792915200000},`+
				`{"symbol":"ETHUSDT","positionFeeTime":28800,"nextFeeTime":1792915200000},`+
				`{"symbol":"SOLUSDT","fundingRate":"-0.0001","positionFeeRate":"-0.0001","positionFeeTime":14400,"nextFeeTime":1792915200000},`+
				`{"symbol":"XRPUSDT","fundingRate":"0.0","positionFeeRate":"0.0","positionFeeTime":28800,"nextFeeTime":1792915200000}],"error_code":0,"msg":"Success","result":"true","success":true}`)
		}))
		contractFormat := currency.PairFormat{Uppercase: true, Delimiter: currency.DashDelimiter}
		ethPair := currency.NewPair(currency.ETH, currency.USDT).Format(contractFormat)
		solPair := currency.NewPair(currency.SOL, currency.USDT).Format(contractFormat)
		xrpPair := currency.NewPair(currency.XRP, currency.USDT).Format(contractFormat)
		dogePair := currency.NewPair(currency.DOGE, currency.USDT).Format(contractFormat)
		pairs := currency.Pairs{futuresTestPair, ethPair, solPair, xrpPair}
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.USDTMarginedFutures, slices.Concat(pairs, currency.Pairs{dogePair}), false), "StorePairs must not error for the available contracts")
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.USDTMarginedFutures, pairs, true), "StorePairs must not error for the enabled contracts")
		// These cases share one exchange, whose enabled contracts the last cases change, so they run in order
		t.Run("rate left out", func(t *testing.T) {
			_, err := ex.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.USDTMarginedFutures, Pair: ethPair})
			assert.ErrorIs(t, err, fundingrate.ErrNoFundingRatesFound, "GetLatestFundingRates should report a contract LBank sends no rate for")
		})

		t.Run("contract missing from the reply", func(t *testing.T) {
			_, err := ex.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.USDTMarginedFutures, Pair: dogePair})
			assert.ErrorIs(t, err, currency.ErrCurrencyNotFound, "GetLatestFundingRates should report a contract missing from LBank's reply as not found")
		})

		rates := map[currency.Pair]string{futuresTestPair: "0", solPair: "-0.0001", xrpPair: "0.0"}
		for pair, rate := range rates {
			t.Run(pair.String()+" rate", func(t *testing.T) {
				result, err := ex.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.USDTMarginedFutures, Pair: pair})
				require.NoErrorf(t, err, "GetLatestFundingRates must not error for %q", pair)
				require.Lenf(t, result, 1, "GetLatestFundingRates must return one rate for %q", pair)
				assert.Equalf(t, pair, result[0].Pair, "GetLatestFundingRates should return the contract asked for, %q", pair)
				assert.Equalf(t, mustPreciseNumber(t, rate).Decimal(), result[0].LatestRate.Rate, "GetLatestFundingRates should return the rate LBank sends for %q", pair)
			})
		}

		t.Run("enabled contracts", func(t *testing.T) {
			result, err := ex.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.USDTMarginedFutures})
			require.NoError(t, err, "GetLatestFundingRates must not error for the enabled contracts")
			require.Len(t, result, 3, "GetLatestFundingRates must return only the rates LBank sends")
			for i := range result {
				assert.Equalf(t, mustPreciseNumber(t, rates[result[i].Pair]).Decimal(), result[i].LatestRate.Rate, "GetLatestFundingRates should return the rate LBank sends for %q", result[i].Pair)
			}
			assert.Equal(t, currency.Pairs{futuresTestPair, solPair, xrpPair}, currency.Pairs{result[0].Pair, result[1].Pair, result[2].Pair}, "GetLatestFundingRates should return the contracts LBank sends a rate for")
		})

		for _, enabled := range []currency.Pair{ethPair, dogePair} {
			t.Run(enabled.String()+" enabled alone", func(t *testing.T) {
				require.NoErrorf(t, ex.CurrencyPairs.StorePairs(asset.USDTMarginedFutures, currency.Pairs{enabled}, true), "StorePairs must not error enabling %q alone", enabled)
				result, err := ex.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.USDTMarginedFutures})
				require.NoErrorf(t, err, "GetLatestFundingRates must not error with %q, which LBank sends no rate for, enabled alone", enabled)
				assert.Emptyf(t, result, "GetLatestFundingRates should return no rates with %q, which LBank sends no rate for, enabled alone", enabled)
			})
		}
	})
}

func TestIsPerpetualFutureCurrency(t *testing.T) {
	t.Parallel()
	for a, exp := range map[asset.Item]bool{asset.USDTMarginedFutures: true, asset.Spot: false, asset.CoinMarginedFutures: false} {
		t.Run(a.String(), func(t *testing.T) {
			t.Parallel()
			got, err := e.IsPerpetualFutureCurrency(a, futuresTestPair)
			require.NoErrorf(t, err, "IsPerpetualFutureCurrency must not error for %s", a)
			assert.Equalf(t, exp, got, "IsPerpetualFutureCurrency should report whether %s is perpetual", a)
		})
	}
}

func TestUpdateOrderExecutionLimits(t *testing.T) { //nolint:tparallel // Cases share one exchange and run in order
	t.Parallel()
	ex := newTestExchange(t)
	t.Run("unsupported asset", func(t *testing.T) {
		require.ErrorIs(t, ex.UpdateOrderExecutionLimits(t.Context(), asset.Margin), asset.ErrNotSupported, "UpdateOrderExecutionLimits must reject an asset LBank doesn't trade")
	})

	for a, exp := range map[asset.Item]limits.MinMaxLevel{
		asset.Spot: {
			Key: key.NewExchangeAssetPair(ex.Name, asset.Spot, spotTestPair), PriceStepIncrementSize: 0.01, AmountStepIncrementSize: 0.00001,
			MinimumBaseAmount: 0.00001, MinNotional: 1,
		},
		asset.USDTMarginedFutures: {
			Key: key.NewExchangeAssetPair(ex.Name, asset.USDTMarginedFutures, futuresTestPair), PriceStepIncrementSize: 0.1, AmountStepIncrementSize: 0.0001,
			MinimumBaseAmount: 0.0001, MaximumBaseAmount: 150, MinNotional: 1,
		},
	} {
		t.Run(a.String(), func(t *testing.T) {
			require.NoErrorf(t, ex.UpdateOrderExecutionLimits(t.Context(), a), "UpdateOrderExecutionLimits must not error for %s", a)
			got, err := limits.GetOrderExecutionLimits(exp.Key)
			require.NoErrorf(t, err, "UpdateOrderExecutionLimits must store the %s limits", a)
			if !mockTests {
				assert.Positivef(t, got.PriceStepIncrementSize, "UpdateOrderExecutionLimits should store the %s price step", a)
				return
			}
			require.NotZerof(t, got.UpdatedAt, "UpdateOrderExecutionLimits must date the %s limits", a)
			got.UpdatedAt = time.Time{}
			assert.Equalf(t, exp, got, "UpdateOrderExecutionLimits should store the %s limits", a)
		})
	}
}

func TestGetCurrencyTradeURL(t *testing.T) {
	t.Parallel()
	t.Run("empty pair", func(t *testing.T) {
		t.Parallel()
		_, err := e.GetCurrencyTradeURL(t.Context(), asset.Spot, currency.EMPTYPAIR)
		require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetCurrencyTradeURL must require a pair")
	})

	t.Run("unsupported asset", func(t *testing.T) {
		t.Parallel()
		_, err := e.GetCurrencyTradeURL(t.Context(), asset.Margin, spotTestPair)
		require.ErrorIs(t, err, asset.ErrNotSupported, "GetCurrencyTradeURL must reject an asset LBank doesn't trade")
	})

	for a, exp := range map[asset.Item]string{asset.Spot: "https://www.lbank.com/trade/btc_usdt", asset.USDTMarginedFutures: "https://www.lbank.com/futures/btcusdt"} {
		t.Run(a.String(), func(t *testing.T) {
			t.Parallel()
			pair := spotTestPair
			if a == asset.USDTMarginedFutures {
				pair = futuresTestPair
			}
			got, err := e.GetCurrencyTradeURL(t.Context(), a, pair)
			require.NoErrorf(t, err, "GetCurrencyTradeURL must not error for %s", a)
			assert.Equalf(t, exp, got, "GetCurrencyTradeURL should return the %s trade page", a)
		})
	}
}

func TestCheckSpot(t *testing.T) {
	t.Parallel()
	t.Run("spot", func(t *testing.T) {
		t.Parallel()
		assert.NoError(t, checkSpot(asset.Spot), "checkSpot should accept spot")
	})

	t.Run("contracts", func(t *testing.T) {
		t.Parallel()
		assert.ErrorIs(t, checkSpot(asset.USDTMarginedFutures), asset.ErrNotSupported, "checkSpot should reject contracts")
	})
}
