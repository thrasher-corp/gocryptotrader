package poloniex

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	"github.com/thrasher-corp/gocryptotrader/exchanges/trade"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
)

type websocketHandler func(*Exchange, context.Context, websocket.Connection, []byte) error

// testNullEntries checks a push's null entries on an exchange with credentials and its trade and fills feeds on, and
// returns what the push relays
func testNullEntries(t *testing.T, handle websocketHandler, push string) any {
	t.Helper()
	ex := new(Exchange)
	require.NoError(t, testexch.SetupWithConfig(ex, func(c *config.Exchange) {
		c.Features.Enabled.TradeFeed, c.Features.Enabled.FillsFeed = true, true
	}), "Setup must not error")
	ex.Name = t.Name() // Tickers and order books are stored by exchange name, which other tests share
	ctx := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "test", Secret: "test"})
	return testexch.CheckNullEntries(t, ex, func(push []byte) error { return handle(ex, ctx, nil, push) }, push)
}

// testTradeSettings checks that a push's trade is relayed only while the trade feed is on, and saved only while saving is
// on. The trade has no price, so saving it errors
func testTradeSettings(t *testing.T, handle websocketHandler, push string) {
	t.Helper()
	for _, feed := range []bool{false, true} {
		for _, save := range []bool{false, true} {
			t.Run(fmt.Sprintf("feed %t saving %t", feed, save), func(t *testing.T) {
				t.Parallel()
				ex := new(Exchange)
				require.NoError(t, testexch.SetupWithConfig(ex, func(c *config.Exchange) {
					c.Features.Enabled.TradeFeed, c.Features.Enabled.SaveTradeData = feed, save
				}), "Setup must not error")
				err := handle(ex, t.Context(), nil, []byte(push))
				if save {
					assert.ErrorContains(t, err, "invalid trade data", "a trade without a price should be refused while saving is on")
				} else {
					assert.NoError(t, err, "a trade should not be checked for saving while saving is off")
				}
				assert.Equal(t, feed, len(ex.Websocket.DataHandler.C) == 1, "trade should be relayed only while the trade feed is on")
			})
		}
	}
}

func TestProcessBalance(t *testing.T) {
	t.Parallel()

	t.Run("null entries", func(t *testing.T) {
		t.Parallel()
		testNullEntries(t, (*Exchange).wsHandleData, `{"channel":"balances","data":[{"changeTime":1657312008411,"accountId":"1234","accountType":"SPOT","eventType":"place_order","available":"9999999983.668","currency":"BTC","id":60018450912695040,"userId":12345,"hold":"16.332","ts":1657312008443}]}`)
	})

	t.Run("balance saved", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		creds := &accounts.Credentials{Key: "test", Secret: "test"}
		ctx := accounts.DeployCredentialsToContext(t.Context(), creds)
		require.NoError(t, ex.wsHandleData(ctx, nil, []byte(`{"channel":"balances","data":[null,{"accountId":"1234","accountType":"SPOT","available":"5","currency":"BTC","hold":"1","ts":1657312008443},null]}`)), "wsHandleData must not error")
		balance, err := ex.Accounts.GetBalance("1234", creds, asset.Spot, currency.BTC)
		require.NoError(t, err, "GetBalance must not error")
		assert.Equal(t, accounts.Balance{Currency: currency.BTC, Total: 6, Hold: 1, Free: 5, UpdatedAt: time.UnixMilli(1657312008443)}, balance, "processBalance should save the balance beside a null")
	})
}

func TestProcessBooks(t *testing.T) {
	t.Parallel()
	testNullEntries(t, (*Exchange).wsHandleData, `{"channel":"book","data":[{"symbol":"BTC_USDC","createTime":1694469187686,"asks":[["25157.24","0.444294"]],"bids":[["25148.8","0.00692"]],"id":598273384,"ts":1694469187733}]}`)
}

func TestProcessTicker(t *testing.T) {
	t.Parallel()

	t.Run("null entries", func(t *testing.T) {
		t.Parallel()
		exp := []ticker.Price{{
			ExchangeName: t.Name(),
			Pair:         currency.NewPairWithDelimiter("BTC", "USDT", "_"),
			AssetType:    asset.Spot,
			Open:         78000,
			High:         79000,
			Low:          78000,
			Close:        78616.33,
			Last:         78616.33,
			BaseVolume:   6454.56,
			QuoteVolume:  507434304,
			MarkPrice:    78616,
			LastUpdated:  time.UnixMilli(1788926190000),
		}}
		relayed := testNullEntries(t, (*Exchange).wsHandleData, `{"channel":"ticker","data":[{"symbol":"BTC_USDT","open":"78000","close":"78616.33","high":"79000","low":"78000","quantity":"6454.56","amount":"507434304","markPrice":"78616","ts":1788926190000}]}`)
		assert.Equal(t, exp, relayed, "processTicker should relay the ticker")
	})

	t.Run("no entries", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		require.NoError(t, ex.processTicker(t.Context(), &SubscriptionResponse{Data: []byte(`[]`)}), "processTicker must not error")
		assert.Empty(t, ex.Websocket.DataHandler.C, "processTicker should not relay an empty batch")
	})
}

func TestProcessTrades(t *testing.T) {
	t.Parallel()

	t.Run("null entries", func(t *testing.T) {
		t.Parallel()
		pair := currency.NewPairWithDelimiter("BTC", "USDC", "_")
		exp := []trade.Data{
			{TID: "71076055", Exchange: t.Name(), CurrencyPair: pair, AssetType: asset.Spot, Side: order.Sell, Price: 25153.02, Amount: 0.0021, Timestamp: time.UnixMilli(1694469183673)},
			{TID: "71076056", Exchange: t.Name(), CurrencyPair: pair, AssetType: asset.Spot, Side: order.Buy, Price: 25153.05, Amount: 0.004, Timestamp: time.UnixMilli(1694469183674)},
		}
		relayed := testNullEntries(t, (*Exchange).wsHandleData, `{"channel":"trades","data":[{"symbol":"BTC_USDC","amount":"52.821342","quantity":"0.0021","takerSide":"sell","createTime":1694469183664,"price":"25153.02","id":"71076055","ts":1694469183673},{"symbol":"BTC_USDC","amount":"100.6122","quantity":"0.004","takerSide":"buy","createTime":1694469183665,"price":"25153.05","id":"71076056","ts":1694469183674}]}`)
		assert.Equal(t, exp, relayed, "processTrades should relay the trades")
	})

	t.Run("trade settings", func(t *testing.T) {
		t.Parallel()
		testTradeSettings(t, (*Exchange).wsHandleData, `{"channel":"trades","data":[{"symbol":"BTC_USDC","quantity":"0.0021","takerSide":"sell","price":"0","id":"71076055","ts":1694469183673}]}`)
	})
}

func TestProcessCandlestickData(t *testing.T) {
	t.Parallel()
	exp := []kline.Item{{
		Pair:     currency.NewPairWithDelimiter("BTC", "USDT", "_"),
		Exchange: t.Name(),
		Asset:    asset.Spot,
		Interval: kline.FiveMin,
		Candles: []kline.Candle{{
			Time:   time.UnixMilli(1694469000000),
			Open:   25143.19,
			Close:  25144.55,
			High:   25148.58,
			Low:    25138.76,
			Volume: 0.860454,
		}},
	}}
	relayed := testNullEntries(t, (*Exchange).wsHandleData, `{"channel":"candles_minute_5","data":[{"symbol":"BTC_USDT","open":"25143.19","high":"25148.58","low":"25138.76","close":"25144.55","quantity":"0.860454","amount":"21635.20983974","tradeCount":20,"startTime":1694469000000,"closeTime":1694469299999,"ts":1694469049867}]}`)
	assert.Equal(t, exp, relayed, "processCandlestickData should relay the candle with its channel's interval")
}
