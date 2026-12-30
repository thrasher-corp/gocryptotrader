package poloniex

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	"github.com/thrasher-corp/gocryptotrader/exchanges/trade"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
)

func TestProcessFuturesAccountData(t *testing.T) {
	t.Parallel()
	exp := []accounts.Change{{
		AssetType: asset.Futures,
		Balance:   accounts.Balance{Currency: currency.USDT, Total: 9600, Free: 9600, UpdatedAt: time.UnixMilli(1725329576649)},
	}}
	relayed := testNullEntries(t, (*Exchange).wsFuturesHandleData, `{"channel":"account","data":[{"state":"NORMAL","eq":"9600","details":[null,{"ccy":"USDT","eq":"9600","avail":"9600","trdHold":"0","uTime":1725329576649},null],"uTime":1725329576649,"ts":1725329576659},{"details":[null]}]}`)
	assert.Equal(t, exp, relayed, "processFuturesAccountData should relay the balance beside null details")
}

func TestProcessFuturesTradeFills(t *testing.T) {
	t.Parallel()
	testNullEntries(t, (*Exchange).wsFuturesHandleData, `{"channel":"trade","data":[{"symbol":"BTC_USDT_PERP","side":"BUY","ordId":"353849510130364416","clOrdId":"polo353849510130364416","role":"TAKER","trdId":"48","feeCcy":"USDT","feeAmt":"0.259996","deductCcy":"","deductAmt":"0","fpx":"64999","fqty":"1","uTime":1725330697559,"ts":1725330697579}]}`)
}

func TestProcessFuturesOrders(t *testing.T) {
	t.Parallel()
	testNullEntries(t, (*Exchange).wsFuturesHandleData, `{"channel":"orders","data":[{"symbol":"BTC_USDT_PERP","side":"BUY","type":"LIMIT","mgnMode":"CROSS","timeInForce":"GTC","clOrdId":"polo353849510130364416","sz":"1","px":"64999","reduceOnly":false,"posSide":"BOTH","ordId":"353849510130364416","state":"NEW","avgPx":"0","execQty":"0","execAmt":"0","feeCcy":"","feeAmt":"0","cTime":1725330697421,"uTime":1725330697421,"ts":1725330697451}]}`)
}

func TestProcessFuturesFundingRate(t *testing.T) {
	t.Parallel()
	testNullEntries(t, (*Exchange).wsFuturesHandleData, `{"channel":"funding_rate","data":[{"ts":1718874420000,"s":"BTC_USDT_PERP","nFR":"0.000003","fR":"0.000619","fT":1718874000000,"nFT":1718874900000}]}`)
}

func TestProcessFuturesMarkAndIndexPriceCandlesticks(t *testing.T) {
	t.Parallel()
	testNullEntries(t, (*Exchange).wsFuturesHandleData, `{"channel":"mark_price_candles_minute_1","data":[["BTC_USDT_PERP","57800.17","57815.95","57809.65","57800.17",1725264900000,1725264959999,1725264919140]]}`)
}

func TestProcessFuturesOrderbook(t *testing.T) {
	t.Parallel()
	testNullEntries(t, (*Exchange).wsFuturesHandleData, `{"channel":"book","data":[{"asks":[["87854.92","9"]],"bids":[["87851.73","1"]],"id":3206990058,"ts":1765921966039,"s":"BTC_USDT_PERP","cT":1765921965951}]}`)
}

func TestProcessFuturesOrderbookLevel2(t *testing.T) {
	t.Parallel()
	testNullEntries(t, (*Exchange).wsFuturesHandleData, `{"channel":"book_lv2","action":"snapshot","data":[{"asks":[["87845.63","1"]],"bids":[["87843.2","1"]],"lid":3206980818,"id":3206980819,"ts":1765921828543,"s":"BTC_USDT_PERP","cT":1765921827839}]}`)
}

func TestProcessFuturesTickers(t *testing.T) {
	t.Parallel()

	t.Run("null entries", func(t *testing.T) {
		t.Parallel()
		exp := []ticker.Price{{
			ExchangeName: t.Name(),
			Pair:         currency.NewPairWithDelimiter("BTC", "USDT_PERP", "_"),
			AssetType:    asset.Futures,
			Open:         78318.68,
			High:         79700,
			Low:          77626.67,
			Close:        78850.77,
			Last:         78850.77,
			QuoteVolume:  6100138.7169,
			MarkPrice:    78849.1,
			LastUpdated:  time.UnixMilli(1788926190000),
		}}
		relayed := testNullEntries(t, (*Exchange).wsFuturesHandleData, `{"channel":"tickers","data":[{"s":"BTC_USDT_PERP","o":"78318.68","c":"78850.77","h":"79700","l":"77626.67","qty":"77706","amt":"6100138.7169","mPx":"78849.1","ts":1788926190000}]}`)
		assert.Equal(t, exp, relayed, "processFuturesTickers should relay the ticker, with no base volume as qty counts contracts")
	})

	t.Run("no entries", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		require.NoError(t, ex.processFuturesTickers(t.Context(), []byte(`[]`)), "processFuturesTickers must not error")
		assert.Empty(t, ex.Websocket.DataHandler.C, "processFuturesTickers should not relay an empty batch")
	})
}

func TestProcessFuturesTrades(t *testing.T) {
	t.Parallel()

	t.Run("null entries", func(t *testing.T) {
		t.Parallel()
		pair := currency.NewPairWithDelimiter("BTC", "USDT_PERP", "_")
		exp := []trade.Data{
			{TID: "291", Exchange: t.Name(), CurrencyPair: pair, AssetType: asset.Futures, Side: order.Buy, Price: 46100, Amount: 1, Timestamp: time.UnixMilli(1718871802534)},
			{TID: "292", Exchange: t.Name(), CurrencyPair: pair, AssetType: asset.Futures, Side: order.Sell, Price: 46099, Amount: 3, Timestamp: time.UnixMilli(1718871802535)},
		}
		relayed := testNullEntries(t, (*Exchange).wsFuturesHandleData, `{"channel":"trades","data":[{"id":291,"ts":1718871802553,"s":"BTC_USDT_PERP","px":"46100","qty":"1","amt":"461","side":"buy","cT":1718871802534},{"id":292,"ts":1718871802554,"s":"BTC_USDT_PERP","px":"46099","qty":"3","amt":"1382.97","side":"sell","cT":1718871802535}]}`)
		assert.Equal(t, exp, relayed, "processFuturesTrades should relay the trades")
	})

	t.Run("trade settings", func(t *testing.T) {
		t.Parallel()
		testTradeSettings(t, (*Exchange).wsFuturesHandleData, `{"channel":"trades","data":[{"id":291,"ts":1718871802553,"s":"BTC_USDT_PERP","px":"0","qty":"1","side":"buy"}]}`)
	})
}

func TestProcessFuturesCandlesticks(t *testing.T) {
	t.Parallel()
	testNullEntries(t, (*Exchange).wsFuturesHandleData, `{"channel":"candles_minute_1","data":[["BTC_USDT_PERP","91883.46","91958.73","91883.46","91958.73","367.68438","4",2,1741243200000,1741243259999,1741243218348]]}`)
}
