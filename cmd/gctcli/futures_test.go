package main

import (
	"flag"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/gctrpc"
	"github.com/urfave/cli/v2"
)

var futuresCommandTests = []commandTest{
	{
		args:   "futures getmanagedposition --exchange=Binance --asset=futures --pair=BTC-USD --includeorderdetails --getfundingdata --includefundingentries --includepredictedrate",
		method: "GetManagedPosition",
		want: &gctrpc.GetManagedPositionRequest{
			Exchange: "Binance", Asset: "futures", Pair: btcUSD, IncludeFullOrderData: true, GetFundingPayments: true, IncludeFullFundingRates: true, IncludePredictedRate: true,
		},
	},
	{
		args:   "futures getallmanagedpositions --includeorderdetails --getfundingdata --includefundingentries --includepredictedrate",
		method: "GetAllManagedPositions",
		want:   &gctrpc.GetAllManagedPositionsRequest{IncludeFullOrderData: true, GetFundingPayments: true, IncludeFullFundingRates: true, IncludePredictedRate: true},
	},
	{
		args:   "futures getcollateral --exchange=Binance --asset=futures --calculateoffline --includebreakdown --includezerovalues",
		method: "GetCollateral",
		want:   &gctrpc.GetCollateralRequest{Exchange: "Binance", Asset: "futures", CalculateOffline: true, IncludeBreakdown: true, IncludeZeroValues: true},
	},
	{
		args:   "futures getfundingrates --exchange=Binance --asset=futures --pair=BTC-USD" + dateFlags + " --paymentcurrency=USDT --includepredicted --includepayments --respecthistorylimits",
		method: "GetFundingRates",
		want: &gctrpc.GetFundingRatesRequest{
			Exchange: "Binance", Asset: "futures", Pair: btcUSD, StartDate: startDate, EndDate: endDate, PaymentCurrency: "USDT",
			IncludePredicted: true, IncludePayments: true, RespectHistoryLimits: true,
		},
	},
	{
		args:   "futures getlatestfundingrate --exchange=Binance --asset=futures --pair=BTC-USD --includepredicted",
		method: "GetLatestFundingRate",
		want:   &gctrpc.GetLatestFundingRateRequest{Exchange: "Binance", Asset: "futures", Pair: btcUSD, IncludePredicted: true},
	},
	{
		args:   "futures getcollateralmode --exchange=Binance --asset=futures",
		method: "GetCollateralMode",
		want:   &gctrpc.GetCollateralModeRequest{Exchange: "Binance", Asset: "futures"},
	},
	{
		args:   "futures setcollateralmode --exchange=Binance --asset=futures --collateralmode=multi",
		method: "SetCollateralMode",
		want:   &gctrpc.SetCollateralModeRequest{Exchange: "Binance", Asset: "futures", CollateralMode: "multi"},
	},
	{
		args:   "futures setleverage --exchange=Binance --asset=futures --pair=BTC-USD --margintype=isolated --leverage=5 --orderside=buy",
		method: "SetLeverage",
		want:   &gctrpc.SetLeverageRequest{Exchange: "Binance", Asset: "futures", Pair: btcUSD, MarginType: "isolated", Leverage: 5, OrderSide: "buy"},
	},
	{
		args:   "futures getleverage --exchange=Binance --asset=futures --pair=BTC-USD --margintype=isolated --orderside=buy",
		method: "GetLeverage",
		want:   &gctrpc.GetLeverageRequest{Exchange: "Binance", Asset: "futures", Pair: btcUSD, MarginType: "isolated", OrderSide: "buy"},
	},
	{
		args:   "futures changepositionmargin --exchange=Binance --asset=futures --pair=BTC-USD --margintype=isolated --originalallocatedmargin=2 --newallocatedmargin=3 --marginside=buy",
		method: "ChangePositionMargin",
		want: &gctrpc.ChangePositionMarginRequest{
			Exchange: "Binance", Asset: "futures", Pair: btcUSD, MarginType: "isolated", OriginalAllocatedMargin: 2, NewAllocatedMargin: 3, MarginSide: "buy",
		},
	},
	{
		args:   "futures getfuturespositionsummary --exchange=Binance --asset=futures --pair=BTC-USD --underlyingpair=ETH-USDT",
		method: "GetFuturesPositionsSummary",
		want:   &gctrpc.GetFuturesPositionsSummaryRequest{Exchange: "Binance", Asset: "futures", Pair: btcUSD, UnderlyingPair: ethUSDT},
	},
	{
		args:   "futures getfuturepositionorders --exchange=Binance --asset=futures --pair=BTC-USD" + dateFlags + " --underlyingpair=ETH-USDT --respectorderhistorylimits --syncwithordermanager",
		method: "GetFuturesPositionsOrders",
		want: &gctrpc.GetFuturesPositionsOrdersRequest{
			Exchange: "Binance", Asset: "futures", Pair: btcUSD, UnderlyingPair: ethUSDT, StartDate: startDate, EndDate: endDate,
			RespectOrderHistoryLimits: true, SyncWithOrderManager: true,
		},
	},
	{
		args:   "futures setmargintype --exchange=Binance --asset=futures --pair=BTC-USD --margintype=isolated",
		method: "SetMarginType",
		want:   &gctrpc.SetMarginTypeRequest{Exchange: "Binance", Asset: "futures", Pair: btcUSD, MarginType: "isolated"},
	},
	{
		args:   "futures getopeninterest --exchange=Binance --asset=futures --pair=BTC-USD",
		method: "GetOpenInterest",
		want:   &gctrpc.GetOpenInterestRequest{Exchange: "Binance", Data: []*gctrpc.OpenInterestDataRequest{{Asset: "futures", Pair: btcUSD}}},
	},
}

func TestFuturesCommands(t *testing.T) {
	testCommands(t, futuresCommandTests)
}

func TestGetFuturePositionOrders(t *testing.T) {
	// pairDelimiter is a process-wide CLI setting, so these cases run sequentially.
	originalDelimiter := pairDelimiter
	pairDelimiter = "-"
	t.Cleanup(func() { pairDelimiter = originalDelimiter })

	for _, tc := range []struct {
		name       string
		start      string
		end        string
		parseValue string
		message    string
	}{
		{name: "invalid start", start: "invalid-start", end: "2020-01-02 00:00:00", parseValue: "invalid-start", message: "invalid time format for start:"},
		{name: "invalid end", start: "2020-01-01 00:00:00", end: "invalid-end", parseValue: "invalid-end", message: "invalid time format for end:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			flags := flag.NewFlagSet("getfuturepositionorders", flag.ContinueOnError)
			flags.String(assetFlagName, "futures", "")
			flags.String(pairFlagName, "BTC-USD", "")
			flags.String(startFlagName, "", "")
			flags.String(endFlagName, "", "")
			require.NoError(t, flags.Parse([]string{"--start=" + tc.start, "--end=" + tc.end}), "date flags must parse as strings")

			err := getFuturePositionOrders(cli.NewContext(nil, flags, nil))
			var parseErr *time.ParseError
			require.ErrorAs(t, err, &parseErr, "invalid dates must retain the underlying parse error")
			assert.Equal(t, tc.parseValue, parseErr.Value, "parse error should identify the invalid date")
			assert.ErrorContains(t, err, tc.message, "error should identify the date flag that failed")
		})
	}
}
