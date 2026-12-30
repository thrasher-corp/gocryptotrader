package engine

import (
	"strconv"
	"sync"
	"testing"
	"time"
	"uuid"

	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common/key"
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
)

// BenchmarkWebsocketDataHandler handles a 1000 level websocket orderbook with and without sync update events logged;
// the process logger stays disabled, so the logged case prepares each summary line without writing it
func BenchmarkWebsocketDataHandler(b *testing.B) {
	b.Run("orderbook", func(b *testing.B) {
		pair := currency.NewBTCUSDT()
		bids := make(orderbook.Levels, 1000)
		asks := make(orderbook.Levels, 1000)
		for i := range 1000 {
			bids[i] = orderbook.Level{Price: 50000 - float64(i), Amount: 1}
			asks[i] = orderbook.Level{Price: 50001 + float64(i), Amount: 1}
		}
		snapshot := &orderbook.Book{Exchange: "Binance", Pair: pair, Asset: asset.Spot, LastUpdated: time.Unix(1, 0), Bids: bids, Asks: asks}
		d := orderbook.NewDepth(uuid.NewV4())
		d.AssignOptions(snapshot)
		require.NoError(b, d.LoadSnapshot(snapshot), "LoadSnapshot must not error")

		for _, logged := range []bool{false, true} {
			b.Run("LogSyncUpdateEvents="+strconv.FormatBool(logged), func(b *testing.B) {
				syncer, err := SetupSyncManager(&config.SyncManagerConfig{
					SynchronizeOrderbook: true,
					LogSyncUpdateEvents:  logged,
					FiatDisplayCurrency:  currency.USD,
					PairFormatDisplay:    &currency.EMPTYFORMAT,
				}, NewExchangeManager(), &config.RemoteControlConfig{}, false)
				require.NoError(b, err, "SetupSyncManager must not error")
				syncer.started.Store(true)
				syncer.initSyncStarted.Store(true)
				agent := &currencyPairSyncAgent{trackers: make([]*syncBase, SyncItemTrade+1), locks: make([]sync.Mutex, SyncItemTrade+1)}
				agent.trackers[SyncItemOrderbook] = &syncBase{HaveData: true, IsUsingWebsocket: true}
				syncer.currencyPairs[key.NewExchangeAssetPair("Binance", asset.Spot, pair)] = agent
				m := &WebsocketRoutineManager{syncer: syncer}
				b.ReportAllocs()
				for b.Loop() {
					if err := m.websocketDataHandler("Binance", d); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	})
}
