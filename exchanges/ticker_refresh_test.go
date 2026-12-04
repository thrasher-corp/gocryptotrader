package exchange_test

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/currency"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/binance"
	"github.com/thrasher-corp/gocryptotrader/exchanges/bitfinex"
	"github.com/thrasher-corp/gocryptotrader/exchanges/btcmarkets"
	"github.com/thrasher-corp/gocryptotrader/exchanges/bybit"
	"github.com/thrasher-corp/gocryptotrader/exchanges/hitbtc"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kucoin"
	"github.com/thrasher-corp/gocryptotrader/exchanges/lbank"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
)

type tickerMockTransport func(*http.Request) (*http.Response, error)

func (r tickerMockTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return r(req)
}

func TestRESTTickerRefreshAvailablePairs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, path, response string
		exchange             exchange.IBotExchange
		quote                currency.Code
	}{
		{"Binance", "/ticker/24hr", `[{"symbol":"DOGEUSDT","lastPrice":"3"},{"symbol":"ETHUSDT","lastPrice":"2"},{"symbol":"BTCUSDT","lastPrice":"1"}]`, new(binance.Exchange), currency.USDT},
		{"Bitfinex", "/v2/tickers", `[["tDOGE:USD",2,1,4,1,0,0,3,1,4,2],["tETHUSD",1,1,3,1,0,0,2,1,3,1],["tBTCUSD",0.5,1,1.5,1,0,0,1,1,2,0.5]]`, new(bitfinex.Exchange), currency.USD},
		{"BTC Markets", "/v3/markets/tickers", `[{"marketId":"DOGE-AUD","lastPrice":"3"},{"marketId":"ETH-AUD","lastPrice":"2"},{"marketId":"BTC-AUD","lastPrice":"1"}]`, new(btcmarkets.Exchange), currency.AUD},
		{"Bybit", "/market/tickers", `{"retCode":0,"result":{"category":"spot","list":[{"symbol":"DOGEUSDT","lastPrice":"3"},{"symbol":"ETHUSDT","lastPrice":"2"},{"symbol":"BTCUSDT","lastPrice":"1"}]}}`, new(bybit.Exchange), currency.USDT},
		{"HitBTC", "/api/2/public/ticker", `[{"symbol":"DOGEUSDT","last":"3"},{"symbol":"ETHUSDT","last":"2"},{"symbol":"BTCUSDT","last":"1"}]`, new(hitbtc.Exchange), currency.USDT},
		{"KuCoin", "/v1/market/allTickers", `{"code":"200000","data":{"ticker":[{"symbol":"DOGE-USDT","last":"3"},{"symbol":"ETH-USDT","last":"2"},{"symbol":"BTC-USDT","last":"1"}]}}`, new(kucoin.Exchange), currency.USDT},
		{"LBank", "/v2/ticker/24hr.do", `{"result":"true","data":[{"symbol":"doge_usdt","ticker":{"latest":3}},{"symbol":"eth_usdt","ticker":{"latest":2}},{"symbol":"btc_usdt","ticker":{"latest":1}}]}`, new(lbank.Exchange), currency.USDT},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := tc.exchange
			require.NoError(t, testexch.Setup(ex), "Setup must not error")
			base := ex.GetBase()
			base.Name = t.Name()
			btc := currency.NewPair(currency.BTC, tc.quote)
			eth := currency.NewPair(currency.ETH, tc.quote)
			require.NoError(t, base.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{btc}, true), "the enabled pair must be stored")
			require.NoError(t, base.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{btc, eth}, false), "the available pairs must be stored")
			require.NoError(t, base.SetHTTPClient(&http.Client{Transport: tickerMockTransport(func(req *http.Request) (*http.Response, error) {
				assert.Equal(t, http.MethodGet, req.Method, "ticker refresh should use GET")
				response := tc.response
				path := tc.path
				if tc.name == "LBank" {
					assert.Equal(t, "all", req.URL.Query().Get("symbol"), "ticker refresh should request every market from the endpoint")
					if strings.HasSuffix(req.URL.Path, "/v2/etfTicker/24hr.do") {
						path = "/v2/etfTicker/24hr.do"
						response = `{"result":"true","data":[]}`
					}
				}
				assert.True(t, strings.HasSuffix(req.URL.Path, path), "ticker refresh should use the expected endpoint")
				if tc.name == "BTC Markets" {
					assert.ElementsMatch(t, []string{"BTC-AUD", "ETH-AUD"}, req.URL.Query()["marketId"], "the request should include both available markets")
				}
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Request: req, Body: io.NopCloser(strings.NewReader(response))}, nil
			})}), "the mock HTTP client must install")

			require.NoError(t, ex.UpdateTickers(t.Context(), asset.Spot), "UpdateTickers must not error")
			stored, err := ticker.GetExchangeTickers(ex.GetName())
			require.NoError(t, err, "the exchange ticker cache must be readable")
			actual := make(map[*currency.Item]float64, len(stored))
			for _, price := range stored {
				actual[price.Pair.Base.Item] = price.Last
			}
			assert.Equal(t, map[*currency.Item]float64{btc.Base.Item: 1, eth.Base.Item: 2}, actual, "the cache should contain both available pairs and exclude the unlisted reply")
		})
	}
}
