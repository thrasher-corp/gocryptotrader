package report

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/backtester/config"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventhandlers/portfolio"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventhandlers/portfolio/compliance"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventhandlers/portfolio/holdings"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventhandlers/statistics"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventtypes/event"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventtypes/fill"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventtypes/kline"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventtypes/order"
	"github.com/thrasher-corp/gocryptotrader/backtester/eventtypes/signal"
	"github.com/thrasher-corp/gocryptotrader/backtester/funding"
	"github.com/thrasher-corp/gocryptotrader/common/key"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/futures"
	gctkline "github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	gctorder "github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/types/decimal"
)

const testExchange = "binance"

func TestGenerateReport(t *testing.T) {
	t.Parallel()
	e := testExchange
	a := asset.Spot
	p := currency.NewBTCUSDT()
	d := Data{
		Config: &config.Config{
			StrategySettings: config.StrategySettings{
				DisableUSDTracking: true,
			},
		},
		OutputPath:   t.TempDir(),
		TemplatePath: "tpl.gohtml",
		OriginalCandles: []*gctkline.Item{
			{
				Candles: []gctkline.Candle{
					{
						Time:             time.Now(),
						Open:             1337,
						High:             1337,
						Low:              1337,
						Close:            1337,
						Volume:           1337,
						ValidationIssues: "hello world!",
					},
				},
			},
		},
		EnhancedCandles: []EnhancedKline{
			{
				Exchange:  e,
				Asset:     a,
				Pair:      p,
				Interval:  gctkline.OneHour,
				Watermark: "Binance - SPOT - BTC-USDT",
				Candles: []DetailedCandle{
					{
						UnixMilli:      time.Date(2020, 12, 12, 0, 0, 0, 0, time.UTC).UnixMilli(),
						Open:           1337,
						High:           1339,
						Low:            1336,
						Close:          1338,
						Volume:         3,
						VolumeColour:   "rgba(47, 194, 27, 0.8)",
						MadeOrder:      true,
						OrderDirection: gctorder.Buy,
						OrderAmount:    decimal.NewFromInt(1337),
						Shape:          "arrowUp",
						Text:           "hi",
						Position:       "aboveBar",
						Colour:         "green",
						PurchasePrice:  50,
					},
					{
						UnixMilli:      time.Date(2020, 12, 12, 1, 0, 0, 0, time.UTC).UnixMilli(),
						Open:           1332,
						High:           1332,
						Low:            1330,
						Close:          1331,
						Volume:         2,
						MadeOrder:      true,
						OrderDirection: gctorder.Buy,
						OrderAmount:    decimal.NewFromInt(1337),
						Shape:          "arrowUp",
						Text:           "hi",
						Position:       "aboveBar",
						Colour:         "green",
						PurchasePrice:  50,
						VolumeColour:   "rgba(252, 3, 3, 0.8)",
					},
					{
						UnixMilli:      time.Date(2020, 12, 12, 2, 0, 0, 0, time.UTC).UnixMilli(),
						Open:           1337,
						High:           1339,
						Low:            1336,
						Close:          1338,
						Volume:         3,
						MadeOrder:      true,
						OrderDirection: gctorder.Buy,
						OrderAmount:    decimal.NewFromInt(1337),
						Shape:          "arrowUp",
						Text:           "hi",
						Position:       "aboveBar",
						Colour:         "green",
						PurchasePrice:  50,
						VolumeColour:   "rgba(47, 194, 27, 0.8)",
					},
					{
						UnixMilli:      time.Date(2020, 12, 12, 3, 0, 0, 0, time.UTC).UnixMilli(),
						Open:           1337,
						High:           1339,
						Low:            1336,
						Close:          1338,
						Volume:         3,
						MadeOrder:      true,
						OrderDirection: gctorder.Buy,
						OrderAmount:    decimal.NewFromInt(1337),
						Shape:          "arrowUp",
						Text:           "hi",
						Position:       "aboveBar",
						Colour:         "green",
						PurchasePrice:  50,
						VolumeColour:   "rgba(252, 3, 3, 0.8)",
					},
					{
						UnixMilli:    time.Date(2020, 12, 12, 4, 0, 0, 0, time.UTC).UnixMilli(),
						Open:         1337,
						High:         1339,
						Low:          1336,
						Close:        1338,
						Volume:       3,
						VolumeColour: "rgba(47, 194, 27, 0.8)",
					},
				},
			},
			{
				Exchange:  "Bitstamp",
				Asset:     a,
				Pair:      currency.NewBTCUSD(),
				Interval:  gctkline.OneDay,
				Watermark: "BITSTAMP - SPOT - BTC-USD - 1d",
				Candles: []DetailedCandle{
					{
						UnixMilli:      time.Date(2020, 12, 12, 0, 0, 0, 0, time.UTC).UnixMilli(),
						Open:           1337,
						High:           1339,
						Low:            1336,
						Close:          1338,
						Volume:         3,
						MadeOrder:      true,
						OrderDirection: gctorder.Buy,
						OrderAmount:    decimal.NewFromInt(1337),
						Shape:          "arrowUp",
						Text:           "hi",
						Position:       "aboveBar",
						Colour:         "green",
						PurchasePrice:  50,
						VolumeColour:   "rgba(47, 194, 27, 0.8)",
					},
					{
						UnixMilli:      time.Date(2020, 12, 12, 1, 0, 0, 0, time.UTC).UnixMilli(),
						Open:           1332,
						High:           1332,
						Low:            1330,
						Close:          1331,
						Volume:         2,
						MadeOrder:      true,
						OrderDirection: gctorder.Buy,
						OrderAmount:    decimal.NewFromInt(1337),
						Shape:          "arrowUp",
						Text:           "hi",
						Position:       "aboveBar",
						Colour:         "green",
						PurchasePrice:  50,
						VolumeColour:   "rgba(252, 3, 3, 0.8)",
					},
					{
						UnixMilli:      time.Date(2020, 12, 12, 2, 0, 0, 0, time.UTC).UnixMilli(),
						Open:           1337,
						High:           1339,
						Low:            1336,
						Close:          1338,
						Volume:         3,
						MadeOrder:      true,
						OrderDirection: gctorder.Buy,
						OrderAmount:    decimal.NewFromInt(1337),
						Shape:          "arrowUp",
						Text:           "hi",
						Position:       "aboveBar",
						Colour:         "green",
						PurchasePrice:  50,
						VolumeColour:   "rgba(47, 194, 27, 0.8)",
					},
					{
						UnixMilli:      time.Date(2020, 12, 12, 3, 0, 0, 0, time.UTC).UnixMilli(),
						Open:           1337,
						High:           1339,
						Low:            1336,
						Close:          1338,
						Volume:         3,
						MadeOrder:      true,
						OrderDirection: gctorder.Buy,
						OrderAmount:    decimal.NewFromInt(1337),
						Shape:          "arrowUp",
						Text:           "hi",
						Position:       "aboveBar",
						Colour:         "green",
						PurchasePrice:  50,
						VolumeColour:   "rgba(252, 3, 3, 0.8)",
					},
					{
						UnixMilli:    time.Date(2020, 12, 12, 4, 0, 0, 0, time.UTC).UnixMilli(),
						Open:         1337,
						High:         1339,
						Low:          1336,
						Close:        1338,
						Volume:       3,
						VolumeColour: "rgba(47, 194, 27, 0.8)",
					},
				},
			},
		},
		Statistics: &statistics.Statistic{
			FundingStatistics: &statistics.FundingStatistics{
				Report: &funding.Report{
					DisableUSDTracking: true,
				},
				Items: []statistics.FundingItemStatistics{
					{
						ReportItem: &funding.ReportItem{Snapshots: []funding.ItemSnapshot{{Time: time.Now()}}},
					},
				},
				TotalUSDStatistics: &statistics.TotalFundingStatistics{},
			},
			StrategyName: "testStrat",
			RiskFreeRate: decimal.MustFromFloat(0.03),
			ExchangeAssetPairStatistics: map[key.ExchangeAssetPair]*statistics.CurrencyPairStatistic{
				{
					Base:     p.Base.Item,
					Quote:    p.Quote.Item,
					Asset:    a,
					Exchange: e,
				}: {
					LowestClosePrice:         statistics.ValueAtTime{Value: decimal.NewFromInt(100)},
					HighestClosePrice:        statistics.ValueAtTime{Value: decimal.NewFromInt(200)},
					MarketMovement:           decimal.NewFromInt(100),
					StrategyMovement:         decimal.NewFromInt(100),
					CompoundAnnualGrowthRate: decimal.NewFromInt(1),
					BuyOrders:                1,
					SellOrders:               1,
					ArithmeticRatios:         &statistics.Ratios{},
					GeometricRatios:          &statistics.Ratios{},
				},
			},
			TotalBuyOrders:  1337,
			TotalSellOrders: 1330,
			TotalOrders:     200,
			BiggestDrawdown: &statistics.FinalResultsHolder{
				Exchange: e,
				Asset:    a,
				Pair:     p,
				MaxDrawdown: statistics.Swing{
					Highest: statistics.ValueAtTime{
						Time:  time.Now(),
						Value: decimal.NewFromInt(1337),
					},
					Lowest: statistics.ValueAtTime{
						Time:  time.Now(),
						Value: decimal.NewFromInt(137),
					},
					DrawdownPercent: decimal.NewFromInt(100),
				},
				MarketMovement:   decimal.NewFromInt(1377),
				StrategyMovement: decimal.NewFromInt(1377),
			},
			BestStrategyResults: &statistics.FinalResultsHolder{
				Exchange: e,
				Asset:    a,
				Pair:     p,
				MaxDrawdown: statistics.Swing{
					Highest: statistics.ValueAtTime{
						Time:  time.Now(),
						Value: decimal.NewFromInt(1337),
					},
					Lowest: statistics.ValueAtTime{
						Time:  time.Now(),
						Value: decimal.NewFromInt(137),
					},
					DrawdownPercent: decimal.NewFromInt(100),
				},
				MarketMovement:   decimal.NewFromInt(1337),
				StrategyMovement: decimal.NewFromInt(1337),
			},
			BestMarketMovement: &statistics.FinalResultsHolder{
				Exchange: e,
				Asset:    a,
				Pair:     p,
				MaxDrawdown: statistics.Swing{
					Highest: statistics.ValueAtTime{
						Time:  time.Now(),
						Value: decimal.NewFromInt(1337),
					},
					Lowest: statistics.ValueAtTime{
						Time:  time.Now(),
						Value: decimal.NewFromInt(137),
					},
					DrawdownPercent: decimal.NewFromInt(100),
				},
				MarketMovement:   decimal.NewFromInt(1337),
				StrategyMovement: decimal.NewFromInt(1337),
			},
		},
	}
	if err := d.GenerateReport(); err != nil {
		t.Error(err)
	}

	t.Run("the events table", func(t *testing.T) {
		t.Parallel()
		d.OutputPath = t.TempDir()
		base := func(hour int, reasons ...string) *event.Base {
			return &event.Base{Time: time.Date(2020, 12, 12, hour, 0, 0, 0, time.UTC), Reasons: reasons}
		}
		candle := statistics.DataAtOffset{ // as a liquidation leaves it: its order has another number, another time and another pair's price
			Offset:     1,
			Time:       base(3).Time,
			ClosePrice: decimal.NewFromInt(3),
			DataEvent:  &kline.Kline{Base: base(4), Close: decimal.MustFromFloat(1338.12345678)},
			OrderEvent: &order.Order{Base: base(3), ClosePrice: decimal.NewFromInt(3), LiquidatingPosition: true},
			Holdings:   holdings.Holding{BaseSize: decimal.NewFromInt(1), QuoteSize: decimal.NewFromInt(2), TotalValue: decimal.NewFromInt(3), CommittedFunds: decimal.NewFromInt(4)},
		}
		signalled, position, liquidation := candle, candle, candle
		signalled.SignalEvent = &signal.Signal{Base: base(5, "waiting"), ClosePrice: decimal.NewFromInt(5), Direction: gctorder.DoNothing}
		filled := signalled
		filled.FillEvent = &fill.Fill{Base: base(6, "waiting", "bought"), ClosePrice: decimal.NewFromInt(6), Direction: gctorder.Buy}
		liquidation.DataEvent = nil
		position.Time = base(5).Time
		position.PNL = &portfolio.PNLSummary{CollateralCurrency: currency.USDC, Result: futures.PNLResult{
			Exposure: decimal.NewFromInt(5), Direction: gctorder.Long, UnrealisedPNL: decimal.NewFromInt(6), RealisedPNL: decimal.NewFromInt(7),
		}}
		liquidated := position
		liquidated.FillEvent = &fill.Fill{Base: base(7, "liquidated"), ClosePrice: decimal.NewFromInt(8), Direction: gctorder.Short}
		d.Statistics.ExchangeAssetPairStatistics[key.NewExchangeAssetPair(e, a, p)].Events = []statistics.DataAtOffset{{DataEvent: &kline.Kline{Base: base(2)}}, candle, liquidation, signalled, filled}
		d.Statistics.ExchangeAssetPairStatistics[key.NewExchangeAssetPair(e, asset.Futures, p)] = &statistics.CurrencyPairStatistic{Events: []statistics.DataAtOffset{candle, liquidation, position, liquidated}}
		require.NoError(t, d.GenerateReport(), "GenerateReport must not error")
		files, err := filepath.Glob(filepath.Join(d.OutputPath, "*.html"))
		require.NoError(t, err, "Glob must not error")
		require.Len(t, files, 1, "GenerateReport must write one report")
		page, err := os.ReadFile(files[0])
		require.NoError(t, err, "ReadFile must not error")
		_, table, ok := strings.Cut(string(page), `id="events"`)
		require.True(t, ok, "the report must have an events table")
		rows := regexp.MustCompile(`(?s)<tr>.*?</tr>`).FindAllString(table, -1)
		for i := range rows {
			rows[i] = strings.Join(strings.Fields(rows[i]), " ")
		}
		assert.Equal(t, []string{
			"<tr> <th>Date</th> <th>Price</th> <th>Action</th> <th>Event Details</th> <th>BTC Funds</th> <th>USDT Funds</th> <th>Total value in USDT</th> <th>Committed funds in USDT</th> </tr>",
			"<tr> <td>2020-12-12 02:00:00 &#43;0000 UTC</td> <td>0 USDT</td> <td></td> <td></td> <td>0 BTC</td> <td>0 USDT</td> <td>0 USDT</td> <td>0 USDT</td> </tr>",
			"<tr> <td>2020-12-12 04:00:00 &#43;0000 UTC</td> <td>1,338.12345678 USDT</td> <td></td> <td></td> <td>1 BTC</td> <td>2 USDT</td> <td>3 USDT</td> <td>4 USDT</td> </tr>",
			"<tr> <td>2020-12-12 03:00:00 &#43;0000 UTC</td> <td></td> <td></td> <td></td> <td>1 BTC</td> <td>2 USDT</td> <td>3 USDT</td> <td>4 USDT</td> </tr>",
			"<tr> <td>2020-12-12 05:00:00 &#43;0000 UTC</td> <td>5 USDT</td> <td>DO NOTHING</td> <td> <ul> <li>waiting</li> </ul> </td> <td>1 BTC</td> <td>2 USDT</td> <td>3 USDT</td> <td>4 USDT</td> </tr>",
			"<tr> <td><b>2020-12-12 06:00:00 &#43;0000 UTC</b></td> <td>6 USDT</td> <td>BUY</td> <td> <ul> <li>waiting</li> <li>bought</li> </ul> </td> <td>1 BTC</td> <td>2 USDT</td> <td>3 USDT</td> <td>4 USDT</td> </tr>",
			"<tr> <th>Date</th> <th>Price</th> <th>Action</th> <th>Event Details</th> <th>Holdings</th> <th>Position Direction</th> <th>Unrealised PNL</th> <th>Realised PNL</th> </tr>",
			"<tr> <td>2020-12-12 04:00:00 &#43;0000 UTC</td> <td>1,338.12345678 </td> <td></td> <td></td> <td>0 BTC-USDT</td> <td>N/A</td> <td>0</td> <td>0</td> </tr>",
			"<tr> <td>2020-12-12 03:00:00 &#43;0000 UTC</td> <td></td> <td></td> <td></td> <td>0 BTC-USDT</td> <td>N/A</td> <td>0</td> <td>0</td> </tr>",
			"<tr> <td>2020-12-12 04:00:00 &#43;0000 UTC</td> <td>1,338.12345678 USDC</td> <td></td> <td></td> <td>5 BTC-USDT</td> <td>LONG</td> <td>6 USDC</td> <td>7 USDC</td> </tr>",
			"<tr> <td><b>2020-12-12 07:00:00 &#43;0000 UTC</b></td> <td>8 USDC</td> <td>SHORT</td> <td> <ul> <li>liquidated</li> </ul> </td> <td>5 BTC-USDT</td> <td>LONG</td> <td>6 USDC</td> <td>7 USDC</td> </tr>",
		}, rows, "each row should have a cell for each heading")
	})
}

func TestEnhanceCandles(t *testing.T) {
	t.Parallel()
	tt := time.Now()
	var d Data
	err := d.enhanceCandles()
	assert.ErrorIs(t, err, errNoCandles)

	err = d.SetKlineData(&gctkline.Item{})
	assert.NoError(t, err)

	err = d.enhanceCandles()
	assert.ErrorIs(t, err, errStatisticsUnset)

	d.Statistics = &statistics.Statistic{}
	err = d.enhanceCandles()
	assert.NoError(t, err)

	d.Statistics.ExchangeAssetPairStatistics = make(map[key.ExchangeAssetPair]*statistics.CurrencyPairStatistic)
	d.Statistics.ExchangeAssetPairStatistics[key.NewExchangeAssetPair(testExchange, asset.Spot, currency.NewBTCUSDT())] = &statistics.CurrencyPairStatistic{}

	err = d.SetKlineData(&gctkline.Item{
		Exchange: testExchange,
		Pair:     currency.NewBTCUSDT(),
		Asset:    asset.Spot,
		Interval: gctkline.OneDay,
		Candles: []gctkline.Candle{
			{
				Time:   tt,
				Open:   1336,
				High:   1338,
				Low:    1336,
				Close:  1337,
				Volume: 1337,
			},
		},
	})
	assert.NoError(t, err)

	err = d.enhanceCandles()
	assert.NoError(t, err)

	err = d.SetKlineData(&gctkline.Item{
		Exchange: testExchange,
		Pair:     currency.NewBTCUSDT(),
		Asset:    asset.Spot,
		Interval: gctkline.OneDay,
		Candles: []gctkline.Candle{
			{
				Time:   tt,
				Open:   1336,
				High:   1338,
				Low:    1336,
				Close:  1336,
				Volume: 1337,
			},
			{
				Time:   tt,
				Open:   1336,
				High:   1338,
				Low:    1336,
				Close:  1335,
				Volume: 1337,
			},
		},
	})
	assert.NoError(t, err)

	err = d.enhanceCandles()
	assert.NoError(t, err)

	d.Statistics.ExchangeAssetPairStatistics[key.NewExchangeAssetPair(testExchange, asset.Spot, currency.NewBTCUSDT())].FinalOrders = compliance.Snapshot{
		Orders: []compliance.SnapshotOrder{
			{
				ClosePrice:          decimal.NewFromInt(1335),
				VolumeAdjustedPrice: decimal.NewFromInt(1337),
				SlippageRate:        decimal.NewFromInt(1),
				CostBasis:           decimal.NewFromInt(1337),
				Order:               nil,
			},
		},
		Timestamp: tt,
	}
	err = d.enhanceCandles()
	assert.NoError(t, err)

	d.Statistics.ExchangeAssetPairStatistics[key.NewExchangeAssetPair(testExchange, asset.Spot, currency.NewBTCUSDT())].FinalOrders = compliance.Snapshot{
		Orders: []compliance.SnapshotOrder{
			{
				ClosePrice:          decimal.NewFromInt(1335),
				VolumeAdjustedPrice: decimal.NewFromInt(1337),
				SlippageRate:        decimal.NewFromInt(1),
				CostBasis:           decimal.NewFromInt(1337),
				Order: &gctorder.Detail{
					Date: tt,
					Side: gctorder.Buy,
				},
			},
		},
		Timestamp: tt,
	}
	err = d.enhanceCandles()
	assert.NoError(t, err)

	d.Statistics.ExchangeAssetPairStatistics[key.NewExchangeAssetPair(testExchange, asset.Spot, currency.NewBTCUSDT())].FinalOrders = compliance.Snapshot{
		Orders: []compliance.SnapshotOrder{
			{
				ClosePrice:          decimal.NewFromInt(1335),
				VolumeAdjustedPrice: decimal.NewFromInt(1337),
				SlippageRate:        decimal.NewFromInt(1),
				CostBasis:           decimal.NewFromInt(1337),
				Order: &gctorder.Detail{
					Date: tt,
					Side: gctorder.Sell,
				},
			},
		},
		Timestamp: tt,
	}
	err = d.enhanceCandles()
	assert.NoError(t, err)

	if len(d.EnhancedCandles) == 0 {
		t.Error("expected enhanced candles")
	}

	for _, tc := range []struct {
		name            string
		unsignalled     int          // events without a signal, as where a linked event wasn't raised
		prices, charted [][4]float64 // open, high, low and close
	}{
		{"candles without data take the close before them", 1, [][4]float64{{4, 5, 1, 2}, {}, {}, {4, 5, 1, 3}, {}}, [][4]float64{{4, 5, 1, 2}, {2, 2, 2, 2}, {2, 2, 2, 2}, {4, 5, 1, 3}, {3, 3, 3, 3}}},
		{"a candle that has prices keeps them, even with a close of 0", 0, [][4]float64{{4, 5, 1, 2}, {0, 5, 1, 0}}, [][4]float64{{4, 5, 1, 2}, {0, 5, 1, 0}}},
		{"the first candle has no close before it", 0, [][4]float64{{}, {}, {4, 5, 1, 2}}, [][4]float64{{}, {}, {4, 5, 1, 2}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cp := currency.NewBTCUSDT()
			item := &gctkline.Item{Exchange: testExchange, Pair: cp, Asset: asset.Spot}
			events := make([]statistics.DataAtOffset, tc.unsignalled+len(tc.prices))
			for i, ohlc := range tc.prices {
				candle := gctkline.Candle{Time: tt.Add(time.Duration(i) * time.Hour), Open: ohlc[0], High: ohlc[1], Low: ohlc[2], Close: ohlc[3]}
				item.Candles = append(item.Candles, candle)
				// the chart should ignore a signal that says there is no data, as a linked one can be filed with another candle than its own
				base := &event.Base{Time: candle.Time}
				events[tc.unsignalled+i] = statistics.DataAtOffset{DataEvent: &kline.Kline{Base: base}, SignalEvent: &signal.Signal{Base: base, Direction: gctorder.MissingData}}
			}
			d := Data{
				OriginalCandles: []*gctkline.Item{{Exchange: testExchange, Pair: currency.NewBTCUSD(), Asset: asset.Spot}, item}, // a pair without statistics has no chart
				Statistics: &statistics.Statistic{ExchangeAssetPairStatistics: map[key.ExchangeAssetPair]*statistics.CurrencyPairStatistic{
					key.NewExchangeAssetPair(testExchange, asset.Spot, cp): {Events: events},
				}},
			}
			require.NoError(t, d.enhanceCandles(), "enhanceCandles must not error")
			require.Len(t, d.EnhancedCandles, 1, "the pair must have a chart")
			require.Len(t, d.EnhancedCandles[0].Candles, len(tc.charted), "every candle must be charted")
			for i, expected := range tc.charted {
				candle, label := &d.EnhancedCandles[0].Candles[i], ""
				if i > 0 && tc.prices[i] == [4]float64{} {
					label = gctorder.MissingData.String()
				}
				assert.Equalf(t, expected, [4]float64{candle.Open, candle.High, candle.Low, candle.Close}, "candle %d should be charted at the expected prices", i)
				assert.Equalf(t, label, candle.Text, "candle %d should be labelled only when it takes the close before it", i)
			}
		})
	}
}

func TestUpdateItem(t *testing.T) {
	t.Parallel()
	d := Data{}
	tt := time.Now()
	err := d.SetKlineData(&gctkline.Item{
		Candles: []gctkline.Candle{
			{
				Time: tt,
			},
		},
	})
	assert.NoError(t, err)

	if len(d.OriginalCandles) != 1 {
		t.Fatal("expected Original Candles len of 1")
	}
	if len(d.OriginalCandles[0].Candles) != 1 {
		t.Error("expected one candle")
	}
	err = d.SetKlineData(&gctkline.Item{
		Candles: []gctkline.Candle{
			{
				Time: tt,
			},
		},
	})
	assert.NoError(t, err)

	if len(d.OriginalCandles[0].Candles) != 1 {
		t.Error("expected one candle")
	}

	err = d.SetKlineData(&gctkline.Item{
		Candles: []gctkline.Candle{
			{
				Time: tt.Add(gctkline.OneMin.Duration()),
			},
		},
	})
	assert.NoError(t, err)

	if len(d.OriginalCandles[0].Candles) != 2 {
		t.Error("expected two candles")
	}
}

func TestCopyCloseFromPreviousEvent(t *testing.T) {
	t.Parallel()
	d := DetailedCandle{}
	d.copyCloseFromPreviousEvent(&EnhancedKline{
		Candles: []DetailedCandle{
			{
				Close: 1337,
			},
		},
	})
	if d.Close != 1337 {
		t.Error("expected 1337")
	}
}

func TestUseDarkMode(t *testing.T) {
	t.Parallel()
	d := Data{}
	d.UseDarkMode(true)
	if !d.UseDarkTheme {
		t.Error("expected true")
	}
}
