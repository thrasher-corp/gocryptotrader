package gate

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
)

// BenchmarkWebsocketHandleData handles the public channels that push most often, written as Gate writes them
func BenchmarkWebsocketHandleData(b *testing.B) {
	levels := func(format string, first, step float64) string {
		text := make([]string, 50)
		for i := range text {
			text[i] = fmt.Sprintf(format, first+step*float64(i))
		}
		return "[" + strings.Join(text, ",") + "]"
	}
	book := `{"t":1757377580046,"full":true,"s":"ob.BTC_USDT.50","u":1000,"b":` + levels(`["%.1f","0.5"]`, 95000, -0.5) + `,"a":` + levels(`["%.1f","0.5"]`, 95000.5, 0.5) + `}`
	for _, tc := range []struct {
		channel, event, result string
		asset                  asset.Item
	}{
		{spotOrderbookV2, "snapshot", book, asset.Spot},
		{spotOrderbookV2, "update", `{"t":1757377580073,"s":"ob.BTC_USDT.50","u":1000,"U":1001,"b":[["95000.0","0.6"],["94999.5","0.3"]],"a":[["95000.5","0.4"]]}`, asset.Spot}, // Leaves the update ID as it was, so that the next applies too
		{spotTickerChannel, "update", `{"currency_pair":"BTC_USDT","last":"95000.1","lowest_ask":"95000.5","highest_bid":"95000.0","change_percentage":"1.25","base_volume":"1234.5","quote_volume":"117277500.0","high_24h":"96000.0","low_24h":"93500.0"}`, asset.Spot},
		{spotTradesChannel, "update", `{"id":987654321,"create_time":1757377580,"create_time_ms":"1757377580120.0","side":"buy","currency_pair":"BTC_USDT","amount":"0.05","price":"95000.5"}`, asset.Spot},
		{spotOrderbookTickerChannel, "update", `{"t":1757377580160,"u":48733182,"s":"BTC_USDT","b":"95000.0","B":"0.5","a":"95000.5","A":"0.4"}`, asset.Spot},
		{futuresTickersChannel, "update", `[{"contract":"BTC_USDT","last":"95000.5","change_percentage":"1.2","funding_rate":"0.0001","mark_price":"95001.0","index_price":"95000.2","total_size":"500000","volume_24h_quote":"95000000","volume_24h_settle":"95000000","volume_24h_base":"1000","low_24h":"93500.0","high_24h":"96000.0"}]`, asset.USDTMarginedFutures},
		{futuresTradesChannel, "update", `[{"size":15,"id":987654322,"create_time_ms":1757377580210,"price":"95000.5","contract":"BTC_USDT"}]`, asset.USDTMarginedFutures},
		{futuresOrderbookChannel, "all", `{"t":1757377580046,"contract":"BTC_USDT","id":1000,"bids":` + levels(`{"p":"%.1f","s":10}`, 95000, -0.5) + `,"asks":` + levels(`{"p":"%.1f","s":10}`, 95000.5, 0.5) + `}`, asset.USDTMarginedFutures},
	} {
		b.Run(tc.channel+" "+tc.event, func(b *testing.B) {
			ex := new(Exchange)
			require.NoError(b, testexch.Setup(ex), "Setup must not error")
			ex.Name, ex.ValidateOrderbook = b.Name(), true
			require.NoError(b, ex.WebsocketHandleSpotData(b.Context(), nil, []byte(`{"channel":"spot.obu","event":"snapshot","result":`+book+`}`)), "WebsocketHandleSpotData must load the book the updates change")
			<-ex.Websocket.DataHandler.C
			payload := []byte(`{"time":1757377580,"time_ms":1757377580046,"channel":"` + tc.channel + `","event":"` + tc.event + `","result":` + tc.result + `}`)
			handle := func() {
				var err error
				if tc.asset == asset.Spot {
					err = ex.WebsocketHandleSpotData(b.Context(), nil, payload)
				} else {
					err = ex.WebsocketHandleFuturesData(b.Context(), nil, payload, tc.asset)
				}
				if err != nil {
					b.Fatal(err)
				}
				if len(ex.Websocket.DataHandler.C) == 0 {
					b.Fatal("the handler must relay the message")
				}
				for len(ex.Websocket.DataHandler.C) != 0 {
					<-ex.Websocket.DataHandler.C
				}
			}
			handle() // Creates the book or ticker before updates to it are timed
			b.ReportAllocs()
			for b.Loop() {
				handle()
			}
		})
	}
}
