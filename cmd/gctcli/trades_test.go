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
		name:   "trade setexchangetradeprocessing turned off",
		args:   "trade setexchangetradeprocessing --exchange=Binance --status=false",
		method: "SetExchangeTradeProcessing",
		want:   &gctrpc.SetExchangeTradeProcessingRequest{Exchange: "Binance"},
	},
	{
		args:   "trade getrecent --exchange=Binance --asset=spot --pair=BTC-USD",
		method: "GetRecentTrades",
		want:   &gctrpc.GetSavedTradesRequest{Exchange: "Binance", Pair: btcUSD, AssetType: "spot"},
	},
}

func TestTradeCommand(t *testing.T) {
	testCommands(t, tradeCommandTests)
}

var findMissingSavedTradeIntervalsTests = []commandTest{
	{
		args:         "trade findmissingsavedtradeintervals --exchange=Binance --asset=spot --pair=BTC-USD" + dateFlags,
		method:       "FindMissingSavedTradeIntervals",
		want:         &gctrpc.FindMissingTradePeriodsRequest{ExchangeName: "Binance", Pair: btcUSD, AssetType: "spot", Start: startDate, End: endDate},
		serverChecks: []string{"start after end"},
	},
}

func TestFindMissingSavedTradeIntervals(t *testing.T) {
	testCommands(t, findMissingSavedTradeIntervalsTests)
}

var getSavedTradesTests = []commandTest{
	{
		args:   "trade getsaved --exchange=Binance --asset=spot --pair=BTC-USD" + dateFlags,
		method: "GetSavedTrades",
		want:   &gctrpc.GetSavedTradesRequest{Exchange: "Binance", Pair: btcUSD, AssetType: "spot", Start: startDate, End: endDate},
	},
}

func TestGetSavedTrades(t *testing.T) {
	testCommands(t, getSavedTradesTests)
}

var getHistoricTradesTests = []commandTest{
	{
		args:   "trade gethistoric --exchange=Binance --asset=spot --pair=BTC-USD" + dateFlags,
		method: "GetHistoricTrades",
		want:   &gctrpc.GetSavedTradesRequest{Exchange: "Binance", Pair: btcUSD, AssetType: "spot", Start: startDate, End: endDate},
		replies: []proto.Message{
			&gctrpc.SavedTradesResponse{Trades: []*gctrpc.SavedTrades{{Timestamp: startDate}}},
			&gctrpc.SavedTradesResponse{Trades: []*gctrpc.SavedTrades{{Timestamp: "2026-01-01 17:05:00 UTC"}, {Timestamp: "2026-01-01 17:55:00 UTC"}}},
			&gctrpc.SavedTradesResponse{Trades: []*gctrpc.SavedTrades{{Timestamp: "2026-01-01 18:05:00 UTC"}, {Timestamp: "2026-01-01 18:30:00 UTC"}, {Timestamp: "2026-01-01 18:55:00 UTC"}}},
			&gctrpc.SavedTradesResponse{Trades: []*gctrpc.SavedTrades{{Timestamp: endDate}}},
			&gctrpc.SavedTradesResponse{},
		},
		prints: []string{
			"from " + startDate + " to " + endDate,
			"Processed 1 trades between " + startDate + " and " + startDate,
			"Processed 2 trades between 2026-01-01 17:05:00 UTC and 2026-01-01 17:55:00 UTC",
			"Processed 3 trades between 2026-01-01 18:05:00 UTC and 2026-01-01 18:55:00 UTC",
			"Processed 1 trades between " + endDate + " and " + endDate,
			"Trade retrieval complete!",
		},
	},
}

func TestGetHistoricTrades(t *testing.T) {
	testCommands(t, getHistoricTradesTests)
}

var convertSavedTradesToCandlesTests = []commandTest{
	{
		args:   "trade convertsavedtradestocandles --exchange=Binance --asset=spot --pair=BTC-USD" + dateFlags + " --interval=60 --sync --force",
		method: "ConvertTradesToCandles",
		want:   &gctrpc.ConvertTradesToCandlesRequest{Exchange: "Binance", Pair: btcUSD, AssetType: "spot", Start: startDate, End: endDate, TimeInterval: int64(time.Minute), Sync: true, Force: true},
		needs:  map[string]string{"--sync": "without sync"},
	},
	{
		name:   "trade convertsavedtradestocandles without force",
		args:   "trade convertsavedtradestocandles --exchange=Binance --asset=spot --pair=BTC-USD" + dateFlags + " --interval=60 --sync",
		method: "ConvertTradesToCandles",
		want:   &gctrpc.ConvertTradesToCandlesRequest{Exchange: "Binance", Pair: btcUSD, AssetType: "spot", Start: startDate, End: endDate, TimeInterval: int64(time.Minute), Sync: true},
	},
}

func TestConvertSavedTradesToCandles(t *testing.T) {
	testCommands(t, convertSavedTradesToCandlesTests)
}
