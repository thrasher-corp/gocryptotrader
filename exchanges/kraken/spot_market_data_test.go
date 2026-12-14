package kraken

import (
	"maps"
	"net/http"
	"net/url"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/types"
)

func TestGetCurrentServerTime(t *testing.T) {
	t.Parallel()
	result, err := e.GetCurrentServerTime(t.Context())
	require.NoError(t, err, "GetCurrentServerTime must not error")
	if mockTests && !e.HTTPRecording {
		exp := &ServerTimeResponse{
			UnixTime: types.Time(time.Unix(1791504602, 0)),
			RFC1123:  "Fri, 09 Oct 26 00:10:02 +0000",
		}
		assert.Equal(t, exp, result, "GetCurrentServerTime should decode every field")
		return
	}
	assert.NotZero(t, result.UnixTime, "GetCurrentServerTime should return a time")
}

func TestGetSystemStatus(t *testing.T) {
	t.Parallel()
	result, err := e.GetSystemStatus(t.Context())
	require.NoError(t, err, "GetSystemStatus must not error")
	if mockTests && !e.HTTPRecording {
		exp := &SystemStatusResponse{
			Status:    "cancel_only",
			Timestamp: time.Date(2026, 5, 8, 14, 28, 0, 0, time.UTC),
			UpcomingMaintenance: []MaintenanceEvent{
				{
					EventID:           21,
					Title:             "Scheduled Maintenance - Website",
					ExpectedStart:     time.Date(2026, 5, 11, 9, 0, 0, 0, time.UTC),
					ExpectedEnd:       time.Date(2026, 5, 11, 10, 0, 0, 0, time.UTC),
					TimeToStart:       types.DurationSeconds(1740 * time.Second),
					Phase:             "approaching_30m",
					AffectedServices:  []string{"spot_trading"},
					OrderSubmission:   "allowed",
					RecommendedAction: "reduce_activity",
					CancelBefore:      time.Date(2026, 5, 11, 8, 55, 0, 0, time.UTC),
					SourceURL:         "https://status.kraken.com/incidents/b7k2r9wqmn41",
				},
			},
			Emergency: []EmergencyEvent{
				{
					EventID:          4821,
					Title:            "Elevated API error rates",
					IncidentStatus:   "identified",
					Impact:           "critical",
					AffectedServices: []string{"spot_ws", "spot_rest", "spot_fix"},
					StartedAt:        time.Date(2026, 5, 8, 14, 23, 11, 0, time.UTC),
					NextSteps: []EmergencyNextStep{
						{
							AppliesTo:  []string{"spot_trading"},
							Type:       "expected_restart",
							ExpectedAt: time.Date(2026, 5, 8, 14, 30, 0, 0, time.UTC),
						},
					},
					SourceURL: "https://stspg.io/c378t4f7rh0n",
				},
			},
		}
		assert.Equal(t, exp, result, "GetSystemStatus should decode every field")
		return
	}
	assert.NotEmpty(t, result.Status, "GetSystemStatus should return a status")
}

func TestGetMaintenanceSchedule(t *testing.T) {
	t.Parallel()
	result, err := e.GetMaintenanceSchedule(t.Context())
	require.NoError(t, err, "GetMaintenanceSchedule must not error")
	if !mockTests || e.HTTPRecording {
		return
	}
	exp := &MaintenanceScheduleResponse{
		Events: []MaintenanceEvent{
			{
				EventID:           21,
				Title:             "Scheduled Maintenance - Website",
				ExpectedStart:     time.Date(2026, 5, 11, 9, 0, 0, 0, time.UTC),
				ExpectedEnd:       time.Date(2026, 5, 11, 10, 0, 0, 0, time.UTC),
				TimeToStart:       types.DurationSeconds(1740 * time.Second),
				Phase:             "approaching_30m",
				AffectedServices:  []string{"spot_trading"},
				OrderSubmission:   "allowed",
				RecommendedAction: "reduce_activity",
				CancelBefore:      time.Date(2026, 5, 11, 8, 55, 0, 0, time.UTC),
				SourceURL:         "https://status.kraken.com/incidents/b7k2r9wqmn41",
			},
			{
				EventID:           34,
				Title:             "REST API infrastructure upgrade",
				ExpectedStart:     time.Date(2026, 5, 14, 2, 0, 0, 0, time.UTC),
				ExpectedEnd:       time.Date(2026, 5, 14, 2, 30, 0, 0, time.UTC),
				TimeToStart:       types.DurationSeconds(236940 * time.Second),
				Phase:             "announced",
				AffectedServices:  []string{"spot_rest", "spot_ws"},
				OrderSubmission:   "allowed",
				RecommendedAction: "continue",
				CancelBefore:      time.Date(2026, 5, 14, 1, 55, 0, 0, time.UTC),
				SourceURL:         "https://status.kraken.com/incidents/d3f8h1xpqv62",
			},
		},
	}
	assert.Equal(t, exp, result, "GetMaintenanceSchedule should decode every field")
}

func TestGetAssets(t *testing.T) {
	t.Parallel()
	_, err := e.GetAssets(t.Context(), &AssetsRequest{Assets: []currency.Code{currency.EMPTYCODE}})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetAssets must reject an empty asset")

	result, err := e.GetAssets(t.Context(), &AssetsRequest{Assets: []currency.Code{currency.XBT, currency.ETH}})
	require.NoError(t, err, "GetAssets must not error")
	exp := map[string]AssetInfoResponse{
		"XETH": {AssetClass: "currency", AlternativeName: "ETH", Decimals: 10, DisplayDecimals: 5, CollateralValue: 0.99, Status: "enabled", MarginRate: 0.02},
		"XXBT": {AssetClass: "currency", AlternativeName: "XBT", Decimals: 10, DisplayDecimals: 5, CollateralValue: 0.99, Status: "enabled", MarginRate: 0.01},
	}
	if mockTests && !e.HTTPRecording {
		assert.Equal(t, exp, result, "GetAssets should decode every field")
	} else {
		assert.Len(t, result, 2, "GetAssets should return the requested assets")
	}

	result, err = e.GetAssets(t.Context(), &AssetsRequest{Assets: []currency.Code{currency.XBT}, AssetClass: "currency", DisplayNames: true})
	require.NoError(t, err, "GetAssets must not error with display names")
	require.Contains(t, result, "BTC", "GetAssets must key the asset by its display name")
	assert.Equal(t, "XBT", result["BTC"].AlternativeName, "GetAssets should keep the alternative name")

	t.Run("xStock", func(t *testing.T) {
		t.Parallel()
		result, err := e.GetAssets(t.Context(), &AssetsRequest{Assets: []currency.Code{currency.NewCode("AAPLx")}, AssetClass: "tokenized_asset"})
		require.NoError(t, err, "GetAssets must not error for an xStock")
		require.Contains(t, result, "AAPLx", "GetAssets must key the xStock by its name")
		if mockTests && !e.HTTPRecording {
			exp := AssetInfoResponse{AssetClass: "tokenized_asset", AlternativeName: "AAPLx", Decimals: 8, DisplayDecimals: 8, CollateralValue: 0.8, Status: "enabled", MarginRate: 0.02, TokenMultiplier: 1.0038023030588032, MaximumCollateralBalanceUSDValue: 250000}
			assert.Equal(t, exp, result["AAPLx"], "GetAssets should decode every field of an xStock")
			return
		}
		assert.Positive(t, result["AAPLx"].TokenMultiplier.Float64(), "GetAssets should return the xStock's token multiplier")
	})
}

func TestGetAssetPairs(t *testing.T) {
	t.Parallel()
	_, err := e.GetAssetPairs(t.Context(), &AssetPairsRequest{Pairs: currency.Pairs{currency.EMPTYPAIR}})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetAssetPairs must reject an empty pair")

	result, err := e.GetAssetPairs(t.Context(), &AssetPairsRequest{Pairs: currency.Pairs{spotTestPair}})
	require.NoError(t, err, "GetAssetPairs must not error")
	require.Contains(t, result, "XXBTZUSD", "GetAssetPairs must key the pair by its internal name")
	if mockTests && !e.HTTPRecording {
		exp := AssetPairResponse{
			AlternativeName:    "XBTUSD",
			WebsocketName:      "XBT/USD",
			BaseAssetClass:     "currency",
			Base:               currency.XXBT,
			QuoteAssetClass:    "currency",
			Quote:              currency.ZUSD,
			ExecutionVenue:     "international",
			Lot:                "unit",
			PairDecimals:       1,
			CostDecimals:       5,
			LotDecimals:        8,
			LotMultiplier:      1,
			LeverageBuy:        []uint64{2, 3, 4, 5},
			LeverageSell:       []uint64{2, 3, 4},
			FeeVolumeCurrency:  currency.ZUSD,
			MarginCall:         80,
			MarginStop:         40,
			OrderMinimum:       0.00005,
			CostMinimum:        0.5,
			TickSize:           0.1,
			Status:             "online",
			LongPositionLimit:  350,
			ShortPositionLimit: 250,
		}
		assert.Equal(t, exp, result["XXBTZUSD"], "GetAssetPairs should decode every field")
	}

	result, err = e.GetAssetPairs(t.Context(), &AssetPairsRequest{
		Pairs:           currency.Pairs{spotTestPair},
		BaseAssetClass:  "currency",
		Info:            "info",
		CountryCode:     "GB",
		ExecutionVenues: []string{"international"},
		DisplayNames:    true,
	})
	require.NoError(t, err, "GetAssetPairs must not error with every parameter")
	require.Contains(t, result, "BTC/USD", "GetAssetPairs must key the pair by its display name")
	assert.Equal(t, currency.BTC, result["BTC/USD"].Base, "GetAssetPairs should name the base by its display name")
	assert.Equal(t, "XBT/USD", result["BTC/USD"].WebsocketName, "GetAssetPairs should keep the websocket name")

	result, err = e.GetAssetPairs(t.Context(), &AssetPairsRequest{Pairs: currency.Pairs{spotTestPair}, Info: "margin"})
	require.NoError(t, err, "GetAssetPairs must not error for margin info")
	require.Contains(t, result, "XXBTZUSD", "GetAssetPairs must return the margin info's pair")
	if mockTests && !e.HTTPRecording {
		assert.Equal(t, AssetPairResponse{MarginCall: 80, MarginLevel: 40}, result["XXBTZUSD"], "GetAssetPairs should decode the margin info")
		return
	}
	assert.NotZero(t, result["XXBTZUSD"].MarginLevel, "GetAssetPairs should return the margin info's stop-out level")
}

func TestGetTickerInformation(t *testing.T) {
	t.Parallel()
	_, err := e.GetTickerInformation(t.Context(), &TickerInformationRequest{Pairs: currency.Pairs{currency.EMPTYPAIR}})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetTickerInformation must reject an empty pair")

	t.Run("pair names", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name      string
			pairNames []string
			err       error
		}{
			{"empty name", []string{""}, currency.ErrCurrencyPairEmpty},
			{"empty first name", []string{"", "AAPLxUSD"}, currency.ErrCurrencyPairEmpty},
			{"empty middle name", []string{"AAPLxUSD", "", "TSLAxUSD"}, currency.ErrCurrencyPairEmpty},
			{"empty last name", []string{"AAPLxUSD", ""}, currency.ErrCurrencyPairEmpty},
			{"blank name", []string{"\t \r"}, currency.ErrCurrencyPairEmpty},
			{"blank first name", []string{"\t", "AAPLxUSD"}, currency.ErrCurrencyPairEmpty},
			{"blank middle name", []string{"AAPLxUSD", " ", "TSLAxUSD"}, currency.ErrCurrencyPairEmpty},
			{"blank last name", []string{"AAPLxUSD", "\r"}, currency.ErrCurrencyPairEmpty},
			{"space name", []string{" "}, currency.ErrCurrencyPairEmpty},
			{"tab name", []string{"\t"}, currency.ErrCurrencyPairEmpty},
			{"line feed name", []string{"\n"}, currency.ErrCurrencyPairEmpty},
			{"vertical tab name", []string{"\v"}, currency.ErrCurrencyPairEmpty},
			{"form feed name", []string{"\f"}, currency.ErrCurrencyPairEmpty},
			{"carriage return name", []string{"\r"}, currency.ErrCurrencyPairEmpty},
			{"name holding two names", []string{"TSLAxUSD,NVDAxUSD"}, errPairNameComma},
			{"name holding three names", []string{"TSLAxUSD,NVDAxUSD,AAPLxUSD"}, errPairNameComma},
			{"name with a leading comma", []string{",AAPLxUSD"}, errPairNameComma},
			{"middle name holding two names", []string{"AAPLxUSD", "TSLAxUSD,NVDAxUSD", "SPYxUSD"}, errPairNameComma},
			{"last name with a trailing comma", []string{"AAPLxUSD", "TSLAxUSD,"}, errPairNameComma},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				for _, variant := range []struct {
					name    string
					request TickerInformationRequest
				}{
					{"no asset class", TickerInformationRequest{}},
					{"tokenised asset class", TickerInformationRequest{AssetClass: "tokenized_asset"}},
					{"tokenised asset class with display names", TickerInformationRequest{AssetClass: "tokenized_asset", DisplayNames: true}},
					{"tokenised asset class with an empty pair list", TickerInformationRequest{AssetClass: "tokenized_asset", Pairs: currency.Pairs{}}},
				} {
					t.Run(variant.name, func(t *testing.T) {
						t.Parallel()
						req := variant.request
						req.PairNames = tc.pairNames
						_, err := e.GetTickerInformation(t.Context(), &req)
						assert.ErrorIs(t, err, tc.err, "GetTickerInformation should reject the pair names")
					})
				}
			})
		}
		for _, tc := range []struct {
			name      string
			pairs     currency.Pairs
			pairNames []string
		}{
			{"XBTUSD with pair names", currency.Pairs{spotTestPair}, []string{"XBTUSD"}},
			{"XBT with pair names", currency.Pairs{{Base: currency.XBT}}, []string{"XBTUSD"}},
			{"USD with pair names", currency.Pairs{{Quote: currency.USD}}, []string{"XBTUSD"}},
			{"empty pair with pair names", currency.Pairs{currency.EMPTYPAIR}, []string{"XBTUSD"}},
			{"pairs led by an empty pair with pair names", currency.Pairs{currency.EMPTYPAIR, spotTestPair}, []string{"XBTUSD"}},
			{"pairs ending with an empty pair with pair names", currency.Pairs{spotTestPair, currency.EMPTYPAIR}, []string{"XBTUSD"}},
			{"pair with two pair names", currency.Pairs{spotTestPair}, []string{"XBTUSD", "ETHUSD"}},
			{"pair with an empty name", currency.Pairs{spotTestPair}, []string{""}},
			{"pair with a name holding two names", currency.Pairs{spotTestPair}, []string{"TSLAxUSD,NVDAxUSD"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				_, err := e.GetTickerInformation(t.Context(), &TickerInformationRequest{Pairs: tc.pairs, PairNames: tc.pairNames})
				assert.ErrorIs(t, err, errPairNameConflict, "GetTickerInformation should reject pairs together with pair names")
			})
		}
		for _, tc := range []struct {
			name    string
			request *TickerInformationRequest
			asks    map[string]float64
		}{
			{"pair name", &TickerInformationRequest{PairNames: []string{"XBTUSD"}}, map[string]float64{"XXBTZUSD": 81720.1}},
			{"pair name with an empty pair list", &TickerInformationRequest{Pairs: currency.Pairs{}, PairNames: []string{"XBTUSD"}}, map[string]float64{"XXBTZUSD": 81720.1}},
			{"pair with an empty pair name list", &TickerInformationRequest{Pairs: currency.Pairs{spotTestPair}, PairNames: []string{}}, map[string]float64{"XXBTZUSD": 81720.1}},
			{"pair name with display names", &TickerInformationRequest{PairNames: []string{"XBTUSD"}, AssetClass: "forex", DisplayNames: true}, map[string]float64{"BTC/USD": 81720.1}},
			{"xStock names", &TickerInformationRequest{PairNames: []string{"TSLAxUSD", "AAPLxUSD", "NVDAxUSD"}, AssetClass: "tokenized_asset"}, map[string]float64{"TSLAxUSD": 347.5, "AAPLxUSD": 342.38, "NVDAxUSD": 125.53}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				result, err := e.GetTickerInformation(t.Context(), tc.request)
				require.NoError(t, err, "GetTickerInformation must not error with pair names")
				if mockTests && !e.HTTPRecording {
					asks := make(map[string]float64, len(result))
					for name, ticker := range result {
						asks[name] = ticker.Ask.Price.Float64()
					}
					assert.Equal(t, tc.asks, asks, "GetTickerInformation should return the recorded asks")
					return
				}
				for name := range tc.asks {
					assert.Containsf(t, result, name, "GetTickerInformation should return the ticker of %s", name)
				}
				assert.Len(t, result, len(tc.asks), "GetTickerInformation should return only the tickers asked for")
			})
		}
		for _, tc := range []struct {
			name      string
			pairs     currency.Pairs
			pairNames []string
		}{
			{"empty pair list alone", currency.Pairs{}, nil},
			{"empty pair name list alone", nil, []string{}},
			{"empty pair and pair name lists", currency.Pairs{}, []string{}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				// DisplayNames, as the recorded listing of every pair was asked for with it
				result, err := e.GetTickerInformation(t.Context(), &TickerInformationRequest{Pairs: tc.pairs, PairNames: tc.pairNames, DisplayNames: true})
				require.NoError(t, err, "GetTickerInformation must treat empty lists as unset")
				if mockTests && !e.HTTPRecording {
					assert.ElementsMatch(t, []string{"AI/USD", "BTC/USD", "BTC/USD:BTNL", "DOGE/USD", "ETH/BTC", "SOL/USD"}, slices.Collect(maps.Keys(result)), "GetTickerInformation should return every recorded ticker")
					return
				}
				assert.Greater(t, len(result), 1, "GetTickerInformation should return every pair's ticker")
			})
		}

		t.Run("padded names", func(t *testing.T) {
			t.Parallel()
			var requests atomic.Int32
			ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				assert.Equal(t, "/0/public/Ticker", r.URL.Path, "request path should match")
				assert.Equal(t, url.Values{"pair": {"\t AAPLx/USD \t, TSLAxUSD"}, "asset_class": {"tokenized_asset"}}, r.URL.Query(), "GetTickerInformation should send padded names as given")
				_, _ = w.Write([]byte(`{"error":[],"result":{}}`))
			})
			_, err := ex.GetTickerInformation(t.Context(), &TickerInformationRequest{PairNames: []string{"\t AAPLx/USD \t", " TSLAxUSD"}, AssetClass: "tokenized_asset"})
			require.NoError(t, err, "GetTickerInformation must not error for padded names")
			assert.Equal(t, int32(1), requests.Load(), "GetTickerInformation should send one request")
		})
	})

	t.Run("two pairs", func(t *testing.T) {
		t.Parallel()
		result, err := e.GetTickerInformation(t.Context(), &TickerInformationRequest{Pairs: currency.Pairs{spotTestPair, currency.NewPair(currency.ETH, currency.USD)}})
		require.NoError(t, err, "GetTickerInformation must not error for two pairs")
		assert.Len(t, result, 2, "GetTickerInformation should return only the two pairs' tickers")
		assert.Contains(t, result, "XXBTZUSD", "GetTickerInformation should return the first pair's ticker")
		assert.Contains(t, result, "XETHZUSD", "GetTickerInformation should return the second pair's ticker")
	})

	result, err := e.GetTickerInformation(t.Context(), &TickerInformationRequest{Pairs: currency.Pairs{spotTestPair}})
	require.NoError(t, err, "GetTickerInformation must not error")
	require.Contains(t, result, "XXBTZUSD", "GetTickerInformation must key the ticker by its internal pair name")
	if mockTests && !e.HTTPRecording {
		exp := TickerInformationResponse{
			Ask:                        TickerLevel{Price: 81720.1, WholeLotVolume: 1, LotVolume: 1},
			Bid:                        TickerLevel{Price: 81720, WholeLotVolume: 2, LotVolume: 2},
			LastTradeClosed:            TickerLastTrade{Price: 81720.1, LotVolume: 0.00029992},
			Volume:                     TickerValues{Today: 3.5524723, Last24Hours: 4011.48934847},
			VolumeWeightedAveragePrice: TickerValues{Today: 81717.59466, Last24Hours: 81876.00203},
			NumberOfTrades:             TickerTradeCounts{Today: 1115, Last24Hours: 196973},
			Low:                        TickerValues{Today: 81656.4, Last24Hours: 80328.6},
			High:                       TickerValues{Today: 81771.5, Last24Hours: 83467.7},
			OpeningPrice:               81683.8,
		}
		assert.Equal(t, exp, result["XXBTZUSD"], "GetTickerInformation should decode every field")
	} else {
		assert.Positive(t, result["XXBTZUSD"].Ask.Price.Float64(), "GetTickerInformation should return an ask")
	}

	result, err = e.GetTickerInformation(t.Context(), &TickerInformationRequest{Pairs: currency.Pairs{spotTestPair}, AssetClass: "forex", DisplayNames: true})
	require.NoError(t, err, "GetTickerInformation must not error with display names")
	assert.Contains(t, result, "BTC/USD", "GetTickerInformation should key the ticker by its display name")
}

func TestGetOHLCData(t *testing.T) {
	t.Parallel()
	_, err := e.GetOHLCData(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetOHLCData must reject a nil request")
	_, err = e.GetOHLCData(t.Context(), &OHLCDataRequest{})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetOHLCData must reject an empty pair")
	_, err = e.GetOHLCData(t.Context(), &OHLCDataRequest{Pair: spotTestPair, Interval: kline.TwoHour})
	require.ErrorIs(t, err, kline.ErrUnsupportedInterval, "GetOHLCData must reject an unsupported interval")

	t.Run("pair with a pair name", func(t *testing.T) {
		t.Parallel()
		_, err := e.GetOHLCData(t.Context(), &OHLCDataRequest{Pair: spotTestPair, PairName: "AAPLxUSD"})
		assert.ErrorIs(t, err, errPairNameConflict, "GetOHLCData should reject a pair together with a pair name")
	})
	t.Run("pair name", func(t *testing.T) {
		t.Parallel()
		result, err := e.GetOHLCData(t.Context(), &OHLCDataRequest{PairName: "AAPLxUSD", AssetClass: "tokenized_asset", Interval: kline.OneDay, Since: time.Unix(1796688000, 0)})
		require.NoError(t, err, "GetOHLCData must not error with a pair name")
		if mockTests && !e.HTTPRecording {
			exp := &OHLCDataResponse{
				Candles: map[string][]Candle{
					"AAPLxUSD": {
						{Time: types.Time(time.Unix(1796688000, 0)), Open: 348.49, High: 354.33, Low: 347.68, Close: 352.57, VolumeWeightedAveragePrice: 351.28, Volume: 3702.897591, TradeCount: 1186},
						{Time: types.Time(time.Unix(1796774400, 0)), Open: 352.66, High: 353.74, Low: 348.14, Close: 349.91, VolumeWeightedAveragePrice: 351.31, Volume: 4032.939929, TradeCount: 1580},
						{Time: types.Time(time.Unix(1796860800, 0)), Open: 349.69, High: 351.39, Low: 341.17, Close: 341.17, VolumeWeightedAveragePrice: 345.36, Volume: 3769.723272, TradeCount: 1203},
					},
				},
				Last: types.Time(time.Unix(1796860800, 0)),
			}
			assert.Equal(t, exp, result, "GetOHLCData should decode the recorded candles")
			return
		}
		assert.NotEmpty(t, result.Candles["AAPLxUSD"], "GetOHLCData should return the named pair's candles")
	})

	result, err := e.GetOHLCData(t.Context(), &OHLCDataRequest{Pair: spotTestPair, Interval: kline.OneDay, Since: time.Unix(1791400000, 0)})
	require.NoError(t, err, "GetOHLCData must not error")
	if mockTests && !e.HTTPRecording {
		exp := &OHLCDataResponse{
			Candles: map[string][]Candle{
				"XXBTZUSD": {
					{Time: types.Time(time.Unix(1791417600, 0)), Open: 83276.1, High: 83467.7, Low: 80328.6, Close: 81683.8, VolumeWeightedAveragePrice: 81878.5, Volume: 4015.12325849, TradeCount: 196775},
					{Time: types.Time(time.Unix(1791504000, 0)), Open: 81683.8, High: 81771.5, Low: 81656.4, Close: 81723.4, VolumeWeightedAveragePrice: 81717.5, Volume: 3.55298125, TradeCount: 1117},
				},
			},
			Last: types.Time(time.Unix(1791417600, 0)),
		}
		assert.Equal(t, exp, result, "GetOHLCData should decode every field")
		return
	}
	assert.NotEmpty(t, result.Candles, "GetOHLCData should return candles")
}

func TestGetOrderBook(t *testing.T) {
	t.Parallel()
	_, err := e.GetOrderBook(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetOrderBook must reject a nil request")
	_, err = e.GetOrderBook(t.Context(), &OrderBookRequest{})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetOrderBook must reject an empty pair")
	_, err = e.GetOrderBook(t.Context(), &OrderBookRequest{Pair: spotTestPair, Count: 501})
	require.ErrorIs(t, err, errInvalidCount, "GetOrderBook must reject a count above 500")

	t.Run("pair with a pair name", func(t *testing.T) {
		t.Parallel()
		_, err := e.GetOrderBook(t.Context(), &OrderBookRequest{Pair: spotTestPair, PairName: "AAPLxUSD"})
		assert.ErrorIs(t, err, errPairNameConflict, "GetOrderBook should reject a pair together with a pair name")
	})
	t.Run("pair name", func(t *testing.T) {
		t.Parallel()
		result, err := e.GetOrderBook(t.Context(), &OrderBookRequest{PairName: "AAPLxUSD", AssetClass: "tokenized_asset", Count: 1})
		require.NoError(t, err, "GetOrderBook must not error with a pair name")
		if mockTests && !e.HTTPRecording {
			exp := map[string]OrderBookResponse{
				"AAPLxUSD": {
					Asks: []OrderBookLevel{{Price: 341.42, Volume: 2.929089, Timestamp: types.Time(time.Unix(1796935812, 0))}},
					Bids: []OrderBookLevel{{Price: 341.31, Volume: 2.929833, Timestamp: types.Time(time.Unix(1796935815, 0))}},
				},
			}
			assert.Equal(t, exp, result, "GetOrderBook should decode the recorded book")
			return
		}
		assert.Contains(t, result, "AAPLxUSD", "GetOrderBook should key the book by the pair name")
	})

	result, err := e.GetOrderBook(t.Context(), &OrderBookRequest{Pair: spotTestPair, Count: 2})
	require.NoError(t, err, "GetOrderBook must not error")
	require.Contains(t, result, "XXBTZUSD", "GetOrderBook must key the book by its internal pair name")
	if mockTests && !e.HTTPRecording {
		exp := OrderBookResponse{
			Asks: []OrderBookLevel{
				{Price: 81720.1, Volume: 0.021, Timestamp: types.Time(time.Unix(1791504605, 0))},
				{Price: 81720.2, Volume: 0.025, Timestamp: types.Time(time.Unix(1791504603, 0))},
			},
			Bids: []OrderBookLevel{
				{Price: 81720, Volume: 0.345, Timestamp: types.Time(time.Unix(1791504605, 0))},
				{Price: 81719.7, Volume: 0.001, Timestamp: types.Time(time.Unix(1791504597, 0))},
			},
		}
		assert.Equal(t, exp, result["XXBTZUSD"], "GetOrderBook should decode every field")
		return
	}
	assert.Len(t, result["XXBTZUSD"].Asks, 2, "GetOrderBook should return the requested number of asks")
}

func TestGetLevel3OrderBook(t *testing.T) {
	t.Parallel()
	_, err := e.GetLevel3OrderBook(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetLevel3OrderBook must reject a nil request")
	_, err = e.GetLevel3OrderBook(t.Context(), &Level3OrderBookRequest{})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetLevel3OrderBook must reject an empty pair")
	// Serial, as the GetLevel3OrderBook calls after the loop would otherwise run before these cases
	for _, pair := range partialTestPairs {
		t.Run(pair.String(), func(t *testing.T) {
			_, err = e.GetLevel3OrderBook(t.Context(), &Level3OrderBookRequest{Pair: pair})
			require.ErrorIsf(t, err, currency.ErrCurrencyPairEmpty, "GetLevel3OrderBook must reject %q, which lacks a base or a quote", pair)
		})
	}
	_, err = e.GetLevel3OrderBook(t.Context(), &Level3OrderBookRequest{Pair: spotTestPair, Depth: 11})
	require.ErrorIs(t, err, errInvalidDepth, "GetLevel3OrderBook must reject an undocumented depth")
	_, err = e.GetLevel3OrderBook(t.Context(), &Level3OrderBookRequest{Pair: spotTestPair, Depth: 10, FullBook: true})
	require.ErrorIs(t, err, errInvalidDepth, "GetLevel3OrderBook must reject a depth with the full book")
	t.Run("pair with a pair name", func(t *testing.T) {
		t.Parallel()
		_, err := e.GetLevel3OrderBook(t.Context(), &Level3OrderBookRequest{Pair: spotTestPair, PairName: "AAPLxUSD"})
		assert.ErrorIs(t, err, errPairNameConflict, "GetLevel3OrderBook should reject a pair together with a pair name")
	})
	t.Run("pair name", func(t *testing.T) {
		t.Parallel()
		ex := newTradingRequestServer(t, "/0/private/Level3", `{"pair":"AAPLxUSD","depth":10}`, `{"error":[],"result":{"pair":"AAPLxUSD","bids":[],"asks":[]}}`)
		result, err := ex.GetLevel3OrderBook(t.Context(), &Level3OrderBookRequest{PairName: "AAPLxUSD", Depth: 10})
		require.NoError(t, err, "GetLevel3OrderBook must not error with a pair name")
		assert.Equal(t, &Level3OrderBookResponse{Pair: "AAPLxUSD", Bids: []Level3Order{}, Asks: []Level3Order{}}, result, "GetLevel3OrderBook should decode the reply")
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetLevel3OrderBook(t.Context(), &Level3OrderBookRequest{Pair: spotTestPair, Depth: 10})
	require.NoError(t, err, "GetLevel3OrderBook must not error")
	if mockTests && !e.HTTPRecording {
		exp := &Level3OrderBookResponse{
			Pair: "XBTUSD",
			Bids: []Level3Order{
				{Price: 81720, Quantity: 0.296658, OrderID: "O5KJU4-IEQTM-NDMS6W", Timestamp: types.Time(time.Unix(0, 1791504605594292000))},
				{Price: 81719.7, Quantity: 0.139174, OrderID: "OERRY6-MXYER-6EQKNY", Timestamp: types.Time(time.Unix(0, 1791504597396903000))},
			},
			Asks: []Level3Order{
				{Price: 81720.1, Quantity: 0.00278335, OrderID: "ORAWGV-N5L4J-LBA3WH", Timestamp: types.Time(time.Unix(0, 1791504605499456000))},
			},
		}
		assert.Equal(t, exp, result, "GetLevel3OrderBook should decode every field")
		return
	}
	assert.NotEmpty(t, result.Bids, "GetLevel3OrderBook should return bids")
}

func TestGetGroupedOrderBook(t *testing.T) {
	t.Parallel()
	_, err := e.GetGroupedOrderBook(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetGroupedOrderBook must reject a nil request")
	_, err = e.GetGroupedOrderBook(t.Context(), &GroupedOrderBookRequest{})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetGroupedOrderBook must reject an empty pair")
	// Serial, as the GetGroupedOrderBook calls after the loop would otherwise run before these cases
	for _, pair := range partialTestPairs {
		t.Run(pair.String(), func(t *testing.T) {
			_, err = e.GetGroupedOrderBook(t.Context(), &GroupedOrderBookRequest{Pair: pair})
			require.ErrorIsf(t, err, currency.ErrCurrencyPairEmpty, "GetGroupedOrderBook must reject %q, which lacks a base or a quote", pair)
		})
	}
	_, err = e.GetGroupedOrderBook(t.Context(), &GroupedOrderBookRequest{Pair: spotTestPair, Depth: 11})
	require.ErrorIs(t, err, errInvalidDepth, "GetGroupedOrderBook must reject an undocumented depth")
	_, err = e.GetGroupedOrderBook(t.Context(), &GroupedOrderBookRequest{Pair: spotTestPair, Grouping: 2})
	require.ErrorIs(t, err, errInvalidGrouping, "GetGroupedOrderBook must reject an undocumented grouping")

	t.Run("pair with a pair name", func(t *testing.T) {
		t.Parallel()
		_, err := e.GetGroupedOrderBook(t.Context(), &GroupedOrderBookRequest{Pair: spotTestPair, PairName: "AAPLxUSD"})
		assert.ErrorIs(t, err, errPairNameConflict, "GetGroupedOrderBook should reject a pair together with a pair name")
	})
	t.Run("pair name", func(t *testing.T) {
		t.Parallel()
		result, err := e.GetGroupedOrderBook(t.Context(), &GroupedOrderBookRequest{PairName: "AAPLxUSD", AssetClass: "tokenized_asset"})
		require.NoError(t, err, "GetGroupedOrderBook must not error with a pair name")
		if mockTests && !e.HTTPRecording {
			exp := &GroupedOrderBookResponse{
				Pair:     "AAPLxUSD",
				Grouping: 1,
				Bids: []GroupedOrderLevel{
					{Price: 340.96355, Quantity: 1.466415},
					{Price: 340.9237, Quantity: 3.666446},
					{Price: 340.81412, Quantity: 7.335204},
					{Price: 340.76431, Quantity: 0.574475},
					{Price: 340.69458, Quantity: 1.3909},
				},
				Asks: []GroupedOrderLevel{
					{Price: 341.05321, Quantity: 1.466062},
					{Price: 341.0831, Quantity: 3.664812},
					{Price: 341.09306, Quantity: 0.574475},
					{Price: 341.17276, Quantity: 7.327699},
					{Price: 341.30227, Quantity: 14.649977},
				},
			}
			assert.Equal(t, exp, result, "GetGroupedOrderBook should decode the recorded book")
			return
		}
		assert.Equal(t, "AAPLxUSD", result.Pair, "GetGroupedOrderBook should return the pair name's book")
		assert.NotEmpty(t, result.Bids, "GetGroupedOrderBook should return bids")
		assert.NotEmpty(t, result.Asks, "GetGroupedOrderBook should return asks")
	})
	for _, tc := range []struct {
		name  string
		req   *GroupedOrderBookRequest
		query url.Values
	}{
		{name: "pair with an asset class", req: &GroupedOrderBookRequest{Pair: spotTestPair, AssetClass: "forex"}, query: url.Values{"pair": {"XBTUSD"}, "asset_class": {"forex"}}},
		{name: "pair name with a synthetic pair class", req: &GroupedOrderBookRequest{PairName: "KSM/USDT", AssetClass: "synthetic_pair"}, query: url.Values{"pair": {"KSM/USDT"}, "asset_class": {"synthetic_pair"}}},
		{name: "depth alone", req: &GroupedOrderBookRequest{Pair: spotTestPair, Depth: 25}, query: url.Values{"pair": {"XBTUSD"}, "depth": {"25"}}},
		{name: "grouping alone", req: &GroupedOrderBookRequest{Pair: spotTestPair, Grouping: 5}, query: url.Values{"pair": {"XBTUSD"}, "grouping": {"5"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/0/public/GroupedBook", r.URL.Path, "request path should match")
				assert.Equal(t, tc.query, r.URL.Query(), "request query should match")
				_, _ = w.Write([]byte(`{"error":[],"result":{"pair":"XBTUSD","grouping":1,"bids":[],"asks":[]}}`))
			})
			_, err := ex.GetGroupedOrderBook(t.Context(), tc.req)
			assert.NoError(t, err, "GetGroupedOrderBook should not error")
		})
	}

	result, err := e.GetGroupedOrderBook(t.Context(), &GroupedOrderBookRequest{Pair: spotTestPair, Depth: 10, Grouping: 1000})
	require.NoError(t, err, "GetGroupedOrderBook must not error")
	if mockTests && !e.HTTPRecording {
		exp := &GroupedOrderBookResponse{
			Pair:     "XBTUSD",
			Grouping: 1000,
			Bids:     []GroupedOrderLevel{{Price: 81700, Quantity: 19.76152972}, {Price: 81600, Quantity: 65.47726206}},
			Asks:     []GroupedOrderLevel{{Price: 81800, Quantity: 70.45672131}, {Price: 81900, Quantity: 62.58250439}},
		}
		assert.Equal(t, exp, result, "GetGroupedOrderBook should decode every field")
		return
	}
	assert.Equal(t, uint64(1000), result.Grouping, "GetGroupedOrderBook should return the requested grouping")
}

func TestGetTrades(t *testing.T) {
	t.Parallel()
	_, err := e.GetTrades(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetTrades must reject a nil request")
	_, err = e.GetTrades(t.Context(), &RecentTradesRequest{})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetTrades must reject an empty pair")
	_, err = e.GetTrades(t.Context(), &RecentTradesRequest{Pair: spotTestPair, Count: 1001})
	require.ErrorIs(t, err, errInvalidCount, "GetTrades must reject a count above 1000")

	t.Run("pair with a pair name", func(t *testing.T) {
		t.Parallel()
		_, err := e.GetTrades(t.Context(), &RecentTradesRequest{Pair: spotTestPair, PairName: "AAPLxUSD"})
		assert.ErrorIs(t, err, errPairNameConflict, "GetTrades should reject a pair together with a pair name")
	})
	t.Run("pair name", func(t *testing.T) {
		t.Parallel()
		result, err := e.GetTrades(t.Context(), &RecentTradesRequest{PairName: "AAPLxUSD", AssetClass: "tokenized_asset", Count: 2})
		require.NoError(t, err, "GetTrades must not error with a pair name")
		if mockTests && !e.HTTPRecording {
			exp := &RecentTradesResponse{
				Trades: map[string][]RecentTrade{
					"AAPLxUSD": {
						{Price: 341.3, Volume: 0.141795, Time: types.Time(time.Unix(1796935808, 583278000)), Side: "s", OrderType: "l", TradeID: 114217},
						{Price: 341.17, Volume: 0.228164, Time: types.Time(time.Unix(1796935809, 60400500)), Side: "b", OrderType: "l", TradeID: 114218},
					},
				},
				Last: types.Time(time.Unix(0, 1796935809060400568)),
			}
			assert.Equal(t, exp, result, "GetTrades should decode the recorded trades")
			return
		}
		assert.Contains(t, result.Trades, "AAPLxUSD", "GetTrades should key the trades by the pair name")
	})

	result, err := e.GetTrades(t.Context(), &RecentTradesRequest{Pair: spotTestPair, Since: time.Unix(1791504600, 0), Count: 2})
	require.NoError(t, err, "GetTrades must not error")
	if mockTests && !e.HTTPRecording {
		exp := &RecentTradesResponse{
			Trades: map[string][]RecentTrade{
				"XXBTZUSD": {
					{Price: 81720.1, Volume: 0.00029992, Time: types.Time(time.Unix(1791504601, 92063400)), Side: "b", OrderType: "l", TradeID: 110760685},
					{Price: 81723.4, Volume: 0.00005006, Time: types.Time(time.Unix(1791504605, 893529400)), Side: "s", OrderType: "m", TradeID: 110760687},
				},
			},
			Last: types.Time(time.Unix(0, 1791504605893529482)),
		}
		assert.Equal(t, exp, result, "GetTrades should decode every field")
		return
	}
	assert.NotEmpty(t, result.Trades, "GetTrades should return trades")
}

func TestGetRecentSpreads(t *testing.T) {
	t.Parallel()
	_, err := e.GetRecentSpreads(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetRecentSpreads must reject a nil request")
	_, err = e.GetRecentSpreads(t.Context(), &RecentSpreadsRequest{})
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetRecentSpreads must reject an empty pair")

	t.Run("pair with a pair name", func(t *testing.T) {
		t.Parallel()
		_, err := e.GetRecentSpreads(t.Context(), &RecentSpreadsRequest{Pair: spotTestPair, PairName: "AAPLxUSD"})
		assert.ErrorIs(t, err, errPairNameConflict, "GetRecentSpreads should reject a pair together with a pair name")
	})
	t.Run("pair name", func(t *testing.T) {
		t.Parallel()
		result, err := e.GetRecentSpreads(t.Context(), &RecentSpreadsRequest{PairName: "AAPLxUSD", AssetClass: "tokenized_asset", Since: time.Unix(1796935834, 0)})
		require.NoError(t, err, "GetRecentSpreads must not error with a pair name")
		if mockTests && !e.HTTPRecording {
			exp := &RecentSpreadsResponse{
				Spreads: map[string][]Spread{
					"AAPLxUSD": {
						{Time: types.Time(time.Unix(1796935834, 0)), Bid: 341.33, Ask: 341.42},
						{Time: types.Time(time.Unix(1796935834, 0)), Bid: 341.39, Ask: 341.42},
						{Time: types.Time(time.Unix(1796935835, 0)), Bid: 341.36, Ask: 341.42},
						{Time: types.Time(time.Unix(1796935835, 0)), Bid: 341.34, Ask: 341.42},
						{Time: types.Time(time.Unix(1796935835, 0)), Bid: 341.35, Ask: 341.42},
						{Time: types.Time(time.Unix(1796935835, 0)), Bid: 341.36, Ask: 341.42},
						{Time: types.Time(time.Unix(1796935836, 0)), Bid: 341.4, Ask: 341.42},
						{Time: types.Time(time.Unix(1796935836, 0)), Bid: 341.4, Ask: 341.46},
						{Time: types.Time(time.Unix(1796935836, 0)), Bid: 341.36, Ask: 341.46},
						{Time: types.Time(time.Unix(1796935836, 0)), Bid: 341.37, Ask: 341.46},
						{Time: types.Time(time.Unix(1796935836, 0)), Bid: 341.42, Ask: 341.46},
						{Time: types.Time(time.Unix(1796935836, 0)), Bid: 341.42, Ask: 341.45},
					},
				},
				Last: types.Time(time.Unix(1796935836, 0)),
			}
			assert.Equal(t, exp, result, "GetRecentSpreads should decode the recorded spreads")
			return
		}
		assert.Contains(t, result.Spreads, "AAPLxUSD", "GetRecentSpreads should key the spreads by the pair name")
	})

	result, err := e.GetRecentSpreads(t.Context(), &RecentSpreadsRequest{Pair: spotTestPair, Since: time.Unix(1791504000, 0)})
	require.NoError(t, err, "GetRecentSpreads must not error")
	if mockTests && !e.HTTPRecording {
		exp := &RecentSpreadsResponse{
			Spreads: map[string][]Spread{
				"XXBTZUSD": {
					{Time: types.Time(time.Unix(1791504435, 0)), Bid: 81694.1, Ask: 81697.2},
					{Time: types.Time(time.Unix(1791504446, 0)), Bid: 81688.7, Ask: 81691},
				},
			},
			Last: types.Time(time.Unix(1791504446, 0)),
		}
		assert.Equal(t, exp, result, "GetRecentSpreads should decode every field")
		return
	}
	assert.NotEmpty(t, result.Spreads, "GetRecentSpreads should return spreads")
}

func TestUnmarshalFixedArray(t *testing.T) {
	t.Parallel()
	var level OrderBookLevel
	fields := []any{&level.Price, &level.Volume, &level.Timestamp}
	require.NoError(t, unmarshalFixedArray([]byte(`["81720.10000","0.021",1791504605]`), fields), "unmarshalFixedArray must not error for one element per field")
	assert.Equal(t, OrderBookLevel{Price: 81720.1, Volume: 0.021, Timestamp: types.Time(time.Unix(1791504605, 0))}, level, "unmarshalFixedArray should decode each element into its field")
	assert.ErrorIs(t, unmarshalFixedArray([]byte(`["81720.10000","0.021"]`), fields), errUnexpectedLength, "unmarshalFixedArray should reject a short array")
	assert.ErrorIs(t, unmarshalFixedArray([]byte(`["81720.10000","0.021",1791504605,1]`), fields), errUnexpectedLength, "unmarshalFixedArray should reject a long array")
	assert.Error(t, unmarshalFixedArray([]byte(`{"price":"81720.10000"}`), fields[:1]), "unmarshalFixedArray should reject an object")
	assert.Error(t, unmarshalFixedArray([]byte(`[{}]`), fields[:1]), "unmarshalFixedArray should reject an element its field cannot hold")
}

func TestFixedArrayUnmarshalJSON(t *testing.T) {
	t.Parallel()
	var level TickerLevel
	require.NoError(t, level.UnmarshalJSON([]byte(`["81720.10000","1","1.000"]`)), "TickerLevel.UnmarshalJSON must not error")
	assert.Equal(t, TickerLevel{Price: 81720.1, WholeLotVolume: 1, LotVolume: 1}, level, "TickerLevel.UnmarshalJSON should decode each element")
	assert.ErrorIs(t, level.UnmarshalJSON([]byte(`[]`)), errUnexpectedLength, "TickerLevel.UnmarshalJSON should reject an empty array")

	var lastTrade TickerLastTrade
	require.NoError(t, lastTrade.UnmarshalJSON([]byte(`["81720.10000","0.00029992"]`)), "TickerLastTrade.UnmarshalJSON must not error")
	assert.Equal(t, TickerLastTrade{Price: 81720.1, LotVolume: 0.00029992}, lastTrade, "TickerLastTrade.UnmarshalJSON should decode each element")
	assert.ErrorIs(t, lastTrade.UnmarshalJSON([]byte(`[]`)), errUnexpectedLength, "TickerLastTrade.UnmarshalJSON should reject an empty array")

	var values TickerValues
	require.NoError(t, values.UnmarshalJSON([]byte(`["3.55247230","4011.48934847"]`)), "TickerValues.UnmarshalJSON must not error")
	assert.Equal(t, TickerValues{Today: 3.5524723, Last24Hours: 4011.48934847}, values, "TickerValues.UnmarshalJSON should decode each element")
	assert.ErrorIs(t, values.UnmarshalJSON([]byte(`[]`)), errUnexpectedLength, "TickerValues.UnmarshalJSON should reject an empty array")

	var counts TickerTradeCounts
	require.NoError(t, counts.UnmarshalJSON([]byte(`[1115,196973]`)), "TickerTradeCounts.UnmarshalJSON must not error")
	assert.Equal(t, TickerTradeCounts{Today: 1115, Last24Hours: 196973}, counts, "TickerTradeCounts.UnmarshalJSON should decode each element")
	assert.ErrorIs(t, counts.UnmarshalJSON([]byte(`[]`)), errUnexpectedLength, "TickerTradeCounts.UnmarshalJSON should reject an empty array")

	var candle Candle
	require.NoError(t, candle.UnmarshalJSON([]byte(`[1791417600,"83276.1","83467.7","80328.6","81683.8","81878.5","4015.12325849",196775]`)), "Candle.UnmarshalJSON must not error")
	exp := Candle{
		Time:                       types.Time(time.Unix(1791417600, 0)),
		Open:                       83276.1,
		High:                       83467.7,
		Low:                        80328.6,
		Close:                      81683.8,
		VolumeWeightedAveragePrice: 81878.5,
		Volume:                     4015.12325849,
		TradeCount:                 196775,
	}
	assert.Equal(t, exp, candle, "Candle.UnmarshalJSON should decode each element")
	assert.ErrorIs(t, candle.UnmarshalJSON([]byte(`[]`)), errUnexpectedLength, "Candle.UnmarshalJSON should reject an empty array")

	var bookLevel OrderBookLevel
	require.NoError(t, bookLevel.UnmarshalJSON([]byte(`["81720.10000","0.021",1791504605]`)), "OrderBookLevel.UnmarshalJSON must not error")
	assert.Equal(t, OrderBookLevel{Price: 81720.1, Volume: 0.021, Timestamp: types.Time(time.Unix(1791504605, 0))}, bookLevel, "OrderBookLevel.UnmarshalJSON should decode each element")
	assert.ErrorIs(t, bookLevel.UnmarshalJSON([]byte(`[]`)), errUnexpectedLength, "OrderBookLevel.UnmarshalJSON should reject an empty array")

	var trade RecentTrade
	require.NoError(t, trade.UnmarshalJSON([]byte(`["81720.10000","0.00029992",1791504601.0920634,"b","l","",110760685]`)), "RecentTrade.UnmarshalJSON must not error")
	assert.Equal(t, RecentTrade{Price: 81720.1, Volume: 0.00029992, Time: types.Time(time.Unix(1791504601, 92063400)), Side: "b", OrderType: "l", TradeID: 110760685}, trade, "RecentTrade.UnmarshalJSON should decode each element")
	assert.ErrorIs(t, trade.UnmarshalJSON([]byte(`[]`)), errUnexpectedLength, "RecentTrade.UnmarshalJSON should reject an empty array")

	var spread Spread
	require.NoError(t, spread.UnmarshalJSON([]byte(`[1791504435,"81694.10000","81697.20000"]`)), "Spread.UnmarshalJSON must not error for a whole spread")
	assert.Equal(t, Spread{Time: types.Time(time.Unix(1791504435, 0)), Bid: 81694.1, Ask: 81697.2}, spread, "Spread.UnmarshalJSON should decode each element")
	assert.ErrorIs(t, spread.UnmarshalJSON([]byte(`[1791504435,"81694.10000"]`)), errUnexpectedLength, "Spread.UnmarshalJSON should reject a short array")
	assert.ErrorIs(t, spread.UnmarshalJSON([]byte(`[1791504435,"81694.10000","81697.20000","1"]`)), errUnexpectedLength, "Spread.UnmarshalJSON should reject a long array")
}

func TestPairKeyedResponseUnmarshalJSON(t *testing.T) { //nolint:tparallel // the cases decode into the responses above in order
	t.Parallel()
	var ohlc OHLCDataResponse
	require.NoError(t, ohlc.UnmarshalJSON([]byte(`{"XXBTZUSD":[[1791417600,"83276.1","83467.7","80328.6","81683.8","81878.5","4015.12325849",196775]],"last":1791417600}`)), "OHLCDataResponse.UnmarshalJSON must not error")
	expOHLC := OHLCDataResponse{
		Candles: map[string][]Candle{"XXBTZUSD": {{
			Time:                       types.Time(time.Unix(1791417600, 0)),
			Open:                       83276.1,
			High:                       83467.7,
			Low:                        80328.6,
			Close:                      81683.8,
			VolumeWeightedAveragePrice: 81878.5,
			Volume:                     4015.12325849,
			TradeCount:                 196775,
		}}},
		Last: types.Time(time.Unix(1791417600, 0)),
	}
	assert.Equal(t, expOHLC, ohlc, "OHLCDataResponse.UnmarshalJSON should key the candles by pair beside the last time")

	var trades RecentTradesResponse
	require.NoError(t, trades.UnmarshalJSON([]byte(`{"XXBTZUSD":[["81720.10000","0.00029992",1791504601.0920634,"b","l","",110760685]],"last":"1791504605893529482"}`)), "RecentTradesResponse.UnmarshalJSON must not error")
	expTrades := RecentTradesResponse{
		Trades: map[string][]RecentTrade{"XXBTZUSD": {{Price: 81720.1, Volume: 0.00029992, Time: types.Time(time.Unix(1791504601, 92063400)), Side: "b", OrderType: "l", TradeID: 110760685}}},
		Last:   types.Time(time.Unix(0, 1791504605893529482)),
	}
	assert.Equal(t, expTrades, trades, "RecentTradesResponse.UnmarshalJSON should key the trades by pair beside the last time")

	var spreads RecentSpreadsResponse
	require.NoError(t, spreads.UnmarshalJSON([]byte(`{"XXBTZUSD":[[1791504435,"81694.10000","81697.20000"]],"last":1791504446}`)), "RecentSpreadsResponse.UnmarshalJSON must not error")
	expSpreads := RecentSpreadsResponse{
		Spreads: map[string][]Spread{"XXBTZUSD": {{Time: types.Time(time.Unix(1791504435, 0)), Bid: 81694.1, Ask: 81697.2}}},
		Last:    types.Time(time.Unix(1791504446, 0)),
	}
	assert.Equal(t, expSpreads, spreads, "RecentSpreadsResponse.UnmarshalJSON should key the spreads by pair beside the last time")

	// The cases decode into the ohlc, trades and spreads decoded above, in order, so each also checks that a call keeps
	// nothing from the last
	for _, data := range []string{`[]`, `{"last":"soon"}`, `{"XXBTZUSD":{}}`} {
		t.Run(data, func(t *testing.T) {
			assert.Errorf(t, ohlc.UnmarshalJSON([]byte(data)), "OHLCDataResponse.UnmarshalJSON should reject %s", data)
			assert.Errorf(t, trades.UnmarshalJSON([]byte(data)), "RecentTradesResponse.UnmarshalJSON should reject %s", data)
			assert.Errorf(t, spreads.UnmarshalJSON([]byte(data)), "RecentSpreadsResponse.UnmarshalJSON should reject %s", data)
		})
	}
}

func TestSpotPairParams(t *testing.T) {
	t.Parallel()
	_, err := e.spotPairParams(currency.EMPTYPAIR, "", "", false)
	assert.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "spotPairParams should reject an empty pair")
	// Serial, as the spotPairParams calls after the loop would otherwise run before these cases
	for _, pair := range partialTestPairs {
		t.Run(pair.String(), func(t *testing.T) {
			_, err = e.spotPairParams(pair, "", "", false)
			assert.ErrorIsf(t, err, currency.ErrCurrencyPairEmpty, "spotPairParams should reject %q, which lacks a base or a quote", pair)
		})
	}
	params, err := e.spotPairParams(spotTestPair, "", "", false)
	require.NoError(t, err, "spotPairParams must not error")
	assert.Equal(t, url.Values{"pair": {"XBTUSD"}}, params, "spotPairParams should set the pair")
	params, err = e.spotPairParams(spotTestPair, "", "tokenized_asset", true)
	require.NoError(t, err, "spotPairParams must not error with an asset class and display names")
	assert.Equal(t, url.Values{"pair": {"XBTUSD"}, "asset_class": {"tokenized_asset"}, "assetVersion": {"1"}}, params, "spotPairParams should set the asset class and ask for display names")
	for _, tc := range []struct {
		name, pairName, assetClass string
		displayNames               bool
		expected                   url.Values
	}{
		{"xStock", "AAPLxUSD", "tokenized_asset", false, url.Values{"pair": {"AAPLxUSD"}, "asset_class": {"tokenized_asset"}}},
		{"synthetic pair with display names", "KSM/USDT", "synthetic_pair", true, url.Values{"pair": {"KSM/USDT"}, "asset_class": {"synthetic_pair"}, "assetVersion": {"1"}}},
		{"pair name without an asset class", "XBTUSD", "", false, url.Values{"pair": {"XBTUSD"}}},
		{"display name without an asset class", "BTC/USD", "", false, url.Values{"pair": {"BTC/USD"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params, err := e.spotPairParams(currency.EMPTYPAIR, tc.pairName, tc.assetClass, tc.displayNames)
			require.NoError(t, err, "spotPairParams must not error with a pair name")
			assert.Equal(t, tc.expected, params, "spotPairParams should send the pair name as given")
		})
	}
	for _, pair := range append([]currency.Pair{spotTestPair}, partialTestPairs...) {
		t.Run(pair.String()+" with a pair name", func(t *testing.T) {
			t.Parallel()
			_, err := e.spotPairParams(pair, "AAPLxUSD", "tokenized_asset", false)
			assert.ErrorIsf(t, err, errPairNameConflict, "spotPairParams should reject %q together with a pair name", pair)
		})
	}
	t.Run("pair with its own pair name", func(t *testing.T) {
		t.Parallel()
		_, err := e.spotPairParams(spotTestPair, "XBTUSD", "", false)
		assert.ErrorIs(t, err, errPairNameConflict, "spotPairParams should reject a pair together with its own pair name")
	})
	t.Run("pair name without a pair format", func(t *testing.T) {
		t.Parallel()
		params, err := new(Exchange).spotPairParams(currency.EMPTYPAIR, "AAPLxUSD", "", false)
		require.NoError(t, err, "spotPairParams must not need a pair format to send a pair name")
		assert.Equal(t, url.Values{"pair": {"AAPLxUSD"}}, params, "spotPairParams should send the pair name as given")
	})
	t.Run("pair without a pair format", func(t *testing.T) {
		t.Parallel()
		_, err := new(Exchange).spotPairParams(spotTestPair, "", "", false)
		assert.ErrorIs(t, err, currency.ErrPairManagerNotInitialised, "spotPairParams should return the error formatting the pair")
	})
}

func TestSpotPairSymbol(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, pairName, exp string
		pair                currency.Pair
	}{
		{name: "pair", pair: spotTestPair, exp: "XBTUSD"},
		{name: "xStock pair name", pairName: "AAPLxUSD", exp: "AAPLxUSD"},
		{name: "pair name beside an empty pair with a delimiter", pair: currency.EMPTYPAIR.Format(currency.PairFormat{Delimiter: "/"}), pairName: "AAPLxUSD", exp: "AAPLxUSD"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			symbol, err := e.spotPairSymbol(tc.pair, tc.pairName)
			require.NoError(t, err, "spotPairSymbol must not error")
			assert.Equal(t, tc.exp, symbol, "spotPairSymbol should return the pair Kraken takes")
		})
	}
	t.Run("empty pair", func(t *testing.T) {
		t.Parallel()
		_, err := e.spotPairSymbol(currency.EMPTYPAIR, "")
		assert.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "spotPairSymbol should reject an empty pair")
	})
	for _, pair := range partialTestPairs {
		t.Run(pair.String(), func(t *testing.T) {
			t.Parallel()
			_, err := e.spotPairSymbol(pair, "")
			assert.ErrorIsf(t, err, currency.ErrCurrencyPairEmpty, "spotPairSymbol should reject %q, which lacks a base or a quote", pair)
		})
	}
	for _, pair := range append([]currency.Pair{spotTestPair}, partialTestPairs...) {
		t.Run(pair.String()+" with a pair name", func(t *testing.T) {
			t.Parallel()
			_, err := e.spotPairSymbol(pair, "AAPLxUSD")
			assert.ErrorIsf(t, err, errPairNameConflict, "spotPairSymbol should reject %q together with a pair name", pair)
		})
	}
	t.Run("pair with its own symbol as a pair name", func(t *testing.T) {
		t.Parallel()
		_, err := e.spotPairSymbol(spotTestPair, "XBTUSD")
		assert.ErrorIs(t, err, errPairNameConflict, "spotPairSymbol should reject a pair together with its own symbol as a pair name")
	})
	t.Run("pair name without a pair format", func(t *testing.T) {
		t.Parallel()
		symbol, err := new(Exchange).spotPairSymbol(currency.EMPTYPAIR, "AAPLxUSD")
		require.NoError(t, err, "spotPairSymbol must not need a pair format to send a pair name")
		assert.Equal(t, "AAPLxUSD", symbol, "spotPairSymbol should send the pair name as given")
	})
	t.Run("pair without a pair format", func(t *testing.T) {
		t.Parallel()
		_, err := new(Exchange).spotPairSymbol(spotTestPair, "")
		assert.ErrorIs(t, err, currency.ErrPairManagerNotInitialised, "spotPairSymbol should return the error formatting the pair")
	})
}

func TestFormatSpotPairs(t *testing.T) { //nolint:tparallel // serial cases run before the later calls of the same method
	t.Parallel()
	_, err := e.formatSpotPairs(currency.Pairs{spotTestPair, currency.EMPTYPAIR})
	assert.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "formatSpotPairs should reject an empty pair")
	// Serial, as the formatSpotPairs calls after the loop would otherwise run before these cases
	for _, pair := range partialTestPairs {
		t.Run(pair.String(), func(t *testing.T) {
			_, err = e.formatSpotPairs(currency.Pairs{spotTestPair, pair})
			assert.ErrorIsf(t, err, currency.ErrCurrencyPairEmpty, "formatSpotPairs should reject %q, which lacks a base or a quote", pair)
		})
	}
	symbols, err := e.formatSpotPairs(currency.Pairs{spotTestPair, currency.NewPairWithDelimiter("ETH", "XBT", currency.UnderscoreDelimiter)})
	require.NoError(t, err, "formatSpotPairs must not error")
	assert.Equal(t, "XBTUSD,ETHXBT", symbols, "formatSpotPairs should join the pairs' alternative names")
	symbols, err = e.formatSpotPairs(nil)
	require.NoError(t, err, "formatSpotPairs must not error without pairs")
	assert.Empty(t, symbols, "formatSpotPairs should return nothing without pairs")
}
