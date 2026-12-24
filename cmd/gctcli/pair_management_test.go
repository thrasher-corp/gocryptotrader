package main

import (
	"testing"

	"github.com/thrasher-corp/gocryptotrader/gctrpc"
)

var exchangePairManagerCommandTests = []commandTest{
	{
		args:   "pair get --exchange=Binance --asset=spot",
		method: "GetExchangePairs",
		want:   &gctrpc.GetExchangePairsRequest{Exchange: "Binance", Asset: "spot"},
	},
	{
		args:   "pair disableasset --exchange=Binance --asset=spot",
		method: "SetExchangeAsset",
		want:   &gctrpc.SetExchangeAssetRequest{Exchange: "Binance", Asset: "spot"},
	},
	{
		args:   "pair enableasset --exchange=Binance --asset=spot",
		method: "SetExchangeAsset",
		want:   &gctrpc.SetExchangeAssetRequest{Exchange: "Binance", Asset: "spot", Enable: true},
	},
	{
		args:   "pair disable --exchange=Binance --asset=spot --pairs=BTC-USD,ETH-USDT",
		method: "SetExchangePair",
		want:   &gctrpc.SetExchangePairRequest{Exchange: "Binance", AssetType: "spot", Pairs: []*gctrpc.CurrencyPair{btcUSD, ethUSDT}},
	},
	{
		args:   "pair enable --exchange=Binance --asset=spot --pairs=BTC-USD,ETH-USDT",
		method: "SetExchangePair",
		want:   &gctrpc.SetExchangePairRequest{Exchange: "Binance", AssetType: "spot", Pairs: []*gctrpc.CurrencyPair{btcUSD, ethUSDT}, Enable: true},
	},
	{
		args:   "pair enableall --exchange=Binance",
		method: "SetAllExchangePairs",
		want:   &gctrpc.SetExchangeAllPairsRequest{Exchange: "Binance", Enable: true},
	},
	{
		args:   "pair disableall --exchange=Binance",
		method: "SetAllExchangePairs",
		want:   &gctrpc.SetExchangeAllPairsRequest{Exchange: "Binance"},
	},
	{
		args:   "pair update --exchange=Binance",
		method: "UpdateExchangeSupportedPairs",
		want:   &gctrpc.UpdateExchangeSupportedPairsRequest{Exchange: "Binance"},
	},
	{
		args:   "pair getassets --exchange=Binance",
		method: "GetExchangeAssets",
		want:   &gctrpc.GetExchangeAssetsRequest{Exchange: "Binance"},
	},
}

func TestExchangePairManagerCommand(t *testing.T) {
	testCommands(t, exchangePairManagerCommandTests)
}
