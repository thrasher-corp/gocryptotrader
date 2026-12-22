package main

import (
	"testing"

	"github.com/thrasher-corp/gocryptotrader/gctrpc"
)

var currencyStateManagementCommandTests = []commandTest{
	{
		args:   "currencystate getall --exchange=Binance",
		method: "CurrencyStateGetAll",
		want:   &gctrpc.CurrencyStateGetAllRequest{Exchange: "Binance"},
	},
	{
		args:         "currencystate withdraw --exchange=Binance --asset=spot --code=BTC",
		method:       "CurrencyStateWithdraw",
		want:         &gctrpc.CurrencyStateWithdrawRequest{Exchange: "Binance", Code: "BTC", Asset: "spot"},
		serverChecks: []string{"asset"},
	},
	{
		args:         "currencystate deposit --exchange=Binance --asset=spot --code=BTC",
		method:       "CurrencyStateDeposit",
		want:         &gctrpc.CurrencyStateDepositRequest{Exchange: "Binance", Code: "BTC", Asset: "spot"},
		serverChecks: []string{"asset"},
	},
	{
		args:         "currencystate trade --exchange=Binance --asset=spot --code=BTC",
		method:       "CurrencyStateTrading",
		want:         &gctrpc.CurrencyStateTradingRequest{Exchange: "Binance", Code: "BTC", Asset: "spot"},
		serverChecks: []string{"asset"},
	},
	{
		args:         "currencystate tradepair --exchange=Binance --asset=spot --pair=BTC-USD",
		method:       "CurrencyStateTradingPair",
		want:         &gctrpc.CurrencyStateTradingPairRequest{Exchange: "Binance", Pair: "BTC-USD", Asset: "spot"},
		serverChecks: []string{"asset", "pair"},
	},
}

func TestCurrencyStateManagementCommand(t *testing.T) {
	testCommands(t, currencyStateManagementCommandTests)
}
