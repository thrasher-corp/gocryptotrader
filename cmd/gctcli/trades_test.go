package main

import (
	"testing"
	"time"

	"github.com/thrasher-corp/gocryptotrader/gctrpc"
	"google.golang.org/protobuf/proto"
)

var tradeCommandTests = []commandTest{
	{
		args:   "trade setexchangetradeprocessing --exchange=Binance --status",
		method: "SetExchangeTradeProcessing",
		want:   &gctrpc.SetExchangeTradeProcessingRequest{Exchange: "Binance", Status: true},
	},
	{
		args:   "trade getrecent --exchange=Binance --asset=spot --pair=BTC-USD",
		method: "GetRecentTrades",
		want:   &gctrpc.GetSavedTradesRequest{Exchange: "Binance", Pair: btcUSD, AssetType: "spot"},
	},
	{
		args:    "trade gethistoric --exchange=Binance --asset=spot --pair=BTC-USD" + dateFlags,
		method:  "GetHistoricTrades",
		want:    &gctrpc.GetSavedTradesRequest{Exchange: "Binance", Pair: btcUSD, AssetType: "spot", Start: startDate, End: endDate},
		replies: []proto.Message{&gctrpc.SavedTradesResponse{Trades: []*gctrpc.SavedTrades{{Timestamp: startDate}}}, &gctrpc.SavedTradesResponse{}},
		prints:  []string{"Processed 1 trades"},
	},
	{
		args:   "trade getsaved --exchange=Binance --asset=spot --pair=BTC-USD" + dateFlags,
		method: "GetSavedTrades",
		want:   &gctrpc.GetSavedTradesRequest{Exchange: "Binance", Pair: btcUSD, AssetType: "spot", Start: startDate, End: endDate},
	},
	{
		args:         "trade findmissingsavedtradeintervals --exchange=Binance --asset=spot --pair=BTC-USD" + dateFlags,
		method:       "FindMissingSavedTradeIntervals",
		want:         &gctrpc.FindMissingTradePeriodsRequest{ExchangeName: "Binance", Pair: btcUSD, AssetType: "spot", Start: startDate, End: endDate},
		serverChecks: []string{"start after end"},
	},
	{
		args:   "trade convertsavedtradestocandles --exchange=Binance --asset=spot --pair=BTC-USD" + dateFlags + " --interval=60 --sync --force",
		method: "ConvertTradesToCandles",
		want:   &gctrpc.ConvertTradesToCandlesRequest{Exchange: "Binance", Pair: btcUSD, AssetType: "spot", Start: startDate, End: endDate, TimeInterval: int64(time.Minute), Sync: true, Force: true},
	},
}

func TestTradeCommand(t *testing.T) {
	testCommands(t, tradeCommandTests)
}
