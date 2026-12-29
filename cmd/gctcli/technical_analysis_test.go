package main

import (
	"strings"
	"testing"
	"time"

	"github.com/thrasher-corp/gocryptotrader/gctrpc"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// analysisTest adds the flags and request fields which every algorithm takes to the algorithm's own
func analysisTest(algorithm, flags string, want *gctrpc.GetTechnicalAnalysisRequest) commandTest {
	want.Exchange, want.AssetType, want.Pair = "Binance", "spot", &gctrpc.CurrencyPair{Base: "BTC", Quote: "USD"}
	want.AlgorithmType, want.Interval = strings.ToUpper(algorithm), int64(time.Minute)
	want.Start, want.End = timestamppb.New(startTime), timestamppb.New(endTime)
	return commandTest{
		args:   "technicalanalysis " + algorithm + " --exchange=Binance --asset=spot --pair=BTC-USD" + dateFlags + " --granularity=60" + flags,
		method: "GetTechnicalAnalysis",
		want:   want,
	}
}

var getTecnicalAnalysisTests = []commandTest{
	analysisTest("twap", "", &gctrpc.GetTechnicalAnalysisRequest{}),
	analysisTest("vwap", "", &gctrpc.GetTechnicalAnalysisRequest{}),
	analysisTest("obv", "", &gctrpc.GetTechnicalAnalysisRequest{}),
	analysisTest("atr", " --period=7", &gctrpc.GetTechnicalAnalysisRequest{Period: 7}),
	analysisTest("sma", " --period=7", &gctrpc.GetTechnicalAnalysisRequest{Period: 7}),
	analysisTest("ema", " --period=7", &gctrpc.GetTechnicalAnalysisRequest{Period: 7}),
	analysisTest("mfi", " --period=7", &gctrpc.GetTechnicalAnalysisRequest{Period: 7}),
	analysisTest("rsi", " --period=7", &gctrpc.GetTechnicalAnalysisRequest{Period: 7}),
}

func TestGetTecnicalAnalysis(t *testing.T) {
	testCommands(t, getTecnicalAnalysisTests)
}

var getBollingerBandsTests = []commandTest{
	analysisTest("bbands", " --period=7 --stddevup=2.5 --stddevdown=3.5 --movingaveragetype=ema", &gctrpc.GetTechnicalAnalysisRequest{
		Period: 7, StandardDeviationUp: 2.5, StandardDeviationDown: 3.5, MovingAverageType: 1,
	}),
}

func TestGetBollingerBands(t *testing.T) {
	testCommands(t, getBollingerBandsTests)
}

var getMACDTests = []commandTest{
	analysisTest("macd", " --period=7 --fastperiod=8 --slowperiod=9", &gctrpc.GetTechnicalAnalysisRequest{Period: 7, FastPeriod: 8, SlowPeriod: 9}),
}

func TestGetMACD(t *testing.T) {
	testCommands(t, getMACDTests)
}

var getCocoTests = []commandTest{
	analysisTest("coco", " --period=7 --comparisonexchange=OKX --comparisonpair=ETH-USDT --comparisonasset=margin", &gctrpc.GetTechnicalAnalysisRequest{
		Period: 7, OtherExchange: "OKX", OtherPair: &gctrpc.CurrencyPair{Base: "ETH", Quote: "USDT"}, OtherAssetType: "margin",
	}),
	{
		name:   "technicalanalysis coco without a comparison exchange or asset",
		args:   "technicalanalysis coco --exchange=Binance --asset=spot --pair=BTC-USD" + dateFlags + " --comparisonpair=ETH-USDT",
		method: "GetTechnicalAnalysis",
		want: &gctrpc.GetTechnicalAnalysisRequest{
			Exchange: "Binance", AssetType: "spot", Pair: &gctrpc.CurrencyPair{Base: "BTC", Quote: "USD"}, OtherPair: &gctrpc.CurrencyPair{Base: "ETH", Quote: "USDT"},
			AlgorithmType: "COCO", Interval: int64(24 * time.Hour), Start: timestamppb.New(startTime), End: timestamppb.New(endTime), Period: 9,
		},
	},
}

func TestGetCoco(t *testing.T) {
	testCommands(t, getCocoTests)
}
