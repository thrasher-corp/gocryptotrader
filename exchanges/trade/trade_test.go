package trade

import (
	"os"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"
	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/database"
	sqltrade "github.com/thrasher-corp/gocryptotrader/database/repository/trade"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
)

func TestMain(m *testing.M) {
	// The processor empties the buffer the tests read on each tick
	BufferProcessorIntervalTime = time.Hour
	os.Exit(m.Run())
}

func TestAddTradesToBuffer(t *testing.T) {
	t.Parallel()
	processor.mutex.Lock()
	processor.bufferProcessorInterval = BufferProcessorIntervalTime
	processor.mutex.Unlock()
	dbConf := database.Config{
		Enabled:  true,
		Driver:   database.DBSQLite3,
		Host:     "localhost",
		Database: "./rpctestdb",
	}
	var wg sync.WaitGroup
	wg.Add(1)
	processor.setup(&wg)
	wg.Wait()
	err := database.DB.SetConfig(&dbConf)
	if err != nil {
		t.Error(err)
	}
	err = AddTradesToBuffer([]Data{
		{
			Timestamp:    time.Now(),
			Exchange:     "test!",
			CurrencyPair: currency.NewBTCUSD(),
			AssetType:    asset.Spot,
			Price:        1337,
			Amount:       1337,
			Side:         order.Buy,
		},
	}...)
	if err != nil {
		t.Error(err)
	}
	if !processor.started.Load() {
		t.Error("expected the processor to have started")
	}

	err = AddTradesToBuffer([]Data{
		{
			Timestamp:    time.Now(),
			Exchange:     "test!",
			CurrencyPair: currency.NewBTCUSD(),
			AssetType:    asset.Spot,
			Price:        0,
			Amount:       0,
			Side:         order.Buy,
		},
	}...)
	if err == nil {
		t.Error("expected error")
	}
	processor.mutex.Lock()
	processor.buffer = nil
	processor.mutex.Unlock()

	err = AddTradesToBuffer([]Data{
		{
			Timestamp:    time.Now(),
			Exchange:     "test!",
			CurrencyPair: currency.NewBTCUSD(),
			AssetType:    asset.Spot,
			Price:        -1,
			Amount:       -1,
		},
	}...)
	if err != nil {
		t.Error(err)
	}
	processor.mutex.Lock()
	if processor.buffer[0].Amount != 1 {
		t.Error("expected positive amount")
	}
	if processor.buffer[0].Side != order.Sell {
		t.Error("expected unknown side")
	}
	processor.mutex.Unlock()

	t.Run("prices by asset", func(t *testing.T) {
		t.Parallel()
		spread := currency.NewPairWithDelimiter("BTC-USDT", "BTC-USDT-SWAP", "_")
		combo := currency.NewPairWithDelimiter("BTC", "FS-27DEC24_PERP", currency.DashDelimiter)
		at := time.UnixMilli(1795413500000)
		trade := func(a asset.Item, pair currency.Pair, price, amount float64, side order.Side) Data {
			return Data{TID: "1", Timestamp: at, Exchange: "test!", CurrencyPair: pair, AssetType: a, Price: price, Amount: amount, Side: side}
		}
		for _, tc := range []struct {
			name    string
			in      Data
			exp     Data
			refused bool
		}{
			{"negative spread price keeps its sign and side", trade(asset.Spread, spread, -46, 2, order.Buy), trade(asset.Spread, spread, -46, 2, order.Buy), false},
			{"zero spread price", trade(asset.Spread, spread, 0, 2, order.Sell), trade(asset.Spread, spread, 0, 2, order.Sell), false},
			{"negative future combo price keeps its sign and side", trade(asset.FutureCombo, combo, -5, 1, order.Buy), trade(asset.FutureCombo, combo, -5, 1, order.Buy), false},
			{"zero option combo price", trade(asset.OptionCombo, combo, 0, 1, order.Sell), trade(asset.OptionCombo, combo, 0, 1, order.Sell), false},
			{"negative spread amount is a sell", trade(asset.Spread, spread, -3, -1, order.UnknownSide), trade(asset.Spread, spread, -3, 1, order.Sell), false},
			{"negative spot price is a sell at its magnitude", trade(asset.Spot, currency.NewBTCUSD(), -50, 1, order.UnknownSide), trade(asset.Spot, currency.NewBTCUSD(), 50, 1, order.Sell), false},
			{"negative perpetual swap price is a sell at its magnitude", trade(asset.PerpetualSwap, currency.NewBTCUSD(), -50, 1, order.Buy), trade(asset.PerpetualSwap, currency.NewBTCUSD(), 50, 1, order.Sell), false},
			{"zero spot price is refused", trade(asset.Spot, currency.NewBTCUSD(), 0, 1, order.Buy), Data{}, true},
		} {
			// The rows share the package's trade buffer, so they run in turn
			t.Run(tc.name, func(t *testing.T) {
				processor.mutex.Lock()
				processor.buffer = nil
				processor.mutex.Unlock()
				err := AddTradesToBuffer(tc.in)
				processor.mutex.Lock()
				buffered := slices.Clone(processor.buffer)
				processor.mutex.Unlock()
				if tc.refused {
					assert.ErrorContains(t, err, "received invalid trade data", "AddTradesToBuffer should refuse the trade")
					assert.Empty(t, buffered, "AddTradesToBuffer should buffer nothing it refuses")
					return
				}
				require.NoError(t, err, "AddTradesToBuffer must accept the trade")
				require.Len(t, buffered, 1, "AddTradesToBuffer must buffer the trade")
				assert.NotEqual(t, uuid.Nil(), buffered[0].ID, "the buffered trade should be given an ID")
				buffered[0].ID = uuid.Nil()
				assert.Equal(t, tc.exp, buffered[0], "AddTradesToBuffer should buffer the trade's price and side by its asset's convention")
			})
		}
	})
}

func TestBufferedTrades(t *testing.T) {
	// Serial, as it replaces the trade buffer the package's parallel tests share
	processor.mutex.Lock()
	held := processor.buffer
	processor.buffer = []Data{{TID: "1"}, {TID: "2"}}
	processor.mutex.Unlock()
	t.Cleanup(func() {
		processor.mutex.Lock()
		processor.buffer = held
		processor.mutex.Unlock()
	})
	buffered := BufferedTrades()
	assert.Equal(t, []Data{{TID: "1"}, {TID: "2"}}, buffered, "BufferedTrades should return the buffered trades")
	buffered[0].TID = "3"
	assert.Equal(t, []Data{{TID: "1"}, {TID: "2"}}, BufferedTrades(), "BufferedTrades should return a copy of the buffer")
}

func TestSQLDataToTrade(t *testing.T) {
	t.Parallel()
	uuiderino := uuid.NewV4()
	data, err := SQLDataToTrade(sqltrade.Data{
		ID:        uuiderino.String(),
		Timestamp: time.Time{},
		Exchange:  "hello",
		Base:      currency.BTC.String(),
		Quote:     currency.USD.String(),
		AssetType: "spot",
		Price:     1337,
		Amount:    1337,
		Side:      "buy",
	})
	require.NoError(t, err, "SQLDataToTrade must not error")
	require.Len(t, data, 1, "SQLDataToTrade must return one trade")
	assert.Equal(t, uuiderino, data[0].ID, "ID should decode")
	assert.Equal(t, order.Buy, data[0].Side, "Side should decode")
	assert.Equal(t, "BTCUSD", data[0].CurrencyPair.String(), "CurrencyPair should decode")
	assert.Equal(t, asset.Spot, data[0].AssetType, "AssetType should decode")

	_, err = SQLDataToTrade(sqltrade.Data{
		ID:        "not-a-uuid",
		Exchange:  "hello",
		Base:      currency.BTC.String(),
		Quote:     currency.USD.String(),
		AssetType: "spot",
		Side:      "buy",
	})
	assert.ErrorIs(t, err, errInvalidTradeID, "SQLDataToTrade should reject a malformed stored ID")
	assert.ErrorContains(t, err, `"not-a-uuid"`, "error should name the offending ID")
}

func TestTradeToSQLData(t *testing.T) {
	t.Parallel()
	cp := currency.NewBTCUSD()
	sqlData := tradeToSQLData(Data{
		Timestamp:    time.Now(),
		Exchange:     "test!",
		CurrencyPair: cp,
		AssetType:    asset.Spot,
		Price:        1337,
		Amount:       1337,
		Side:         order.Buy,
	})
	if len(sqlData) != 1 {
		t.Fatal("unexpected result")
	}
	if sqlData[0].Base != cp.Base.String() {
		t.Errorf("expected \"BTC\", got %v", sqlData[0].Base)
	}
	if sqlData[0].AssetType != asset.Spot.String() {
		t.Error("expected spot")
	}
}

func TestConvertTradesToCandles(t *testing.T) {
	t.Parallel()
	cp := currency.NewBTCUSD()
	startDate := time.Date(2020, 1, 1, 1, 0, 0, 0, time.UTC)
	candles, err := ConvertTradesToCandles(kline.FifteenSecond, []Data{
		{
			Timestamp:    startDate,
			Exchange:     "test!",
			CurrencyPair: cp,
			AssetType:    asset.Spot,
			Price:        1337,
			Amount:       1337,
			Side:         order.Buy,
		},
		{
			Timestamp:    startDate.Add(time.Second),
			Exchange:     "test!",
			CurrencyPair: cp,
			AssetType:    asset.Spot,
			Price:        1337,
			Amount:       1337,
			Side:         order.Buy,
		},
		{
			Timestamp:    startDate.Add(time.Minute),
			Exchange:     "test!",
			CurrencyPair: cp,
			AssetType:    asset.Spot,
			Price:        -1337,
			Amount:       -1337,
			Side:         order.Buy,
		},
	}...)
	if err != nil {
		t.Fatal(err)
	}
	if len(candles.Candles) != 2 {
		t.Fatal("unexpected candle amount")
	}
	if candles.Interval != kline.FifteenSecond {
		t.Error("expected fifteen seconds")
	}

	t.Run("candles are in time order", func(t *testing.T) {
		t.Parallel()
		trades := make([]Data, 24)
		for i := range trades {
			trades[i] = Data{Timestamp: startDate.Add(time.Duration(i) * time.Hour), Exchange: "test!", CurrencyPair: cp, AssetType: asset.Spot, Price: 1, Amount: 1, Side: order.Buy}
		}
		candles, err := ConvertTradesToCandles(kline.OneHour, trades...)
		require.NoError(t, err, "ConvertTradesToCandles must not error")
		require.Len(t, candles.Candles, len(trades), "ConvertTradesToCandles must return a candle per hour")
		for i := range candles.Candles {
			assert.Truef(t, candles.Candles[i].Time.Equal(trades[i].Timestamp), "candle %d should be for %s", i, trades[i].Timestamp)
		}
	})
}

func TestClassifyOHLCV(t *testing.T) {
	t.Parallel()
	startDate := time.Date(2020, 1, 1, 1, 0, 0, 0, time.UTC)
	tests := []struct {
		name     string
		trades   []Data
		expected kline.Candle
	}{
		{
			name: "positive prices out of order",
			trades: []Data{
				{Timestamp: startDate.Add(2 * time.Second), Price: 90, Amount: 3},
				{Timestamp: startDate, Price: 100, Amount: 0.5},
				{Timestamp: startDate.Add(time.Second), Price: 110, Amount: 2},
			},
			expected: kline.Candle{Time: startDate, Open: 100, High: 110, Low: 90, Close: 90, Volume: 5.5},
		},
		{
			name: "every trade negative",
			trades: []Data{
				{Timestamp: startDate, Price: -100, Amount: -1},
				{Timestamp: startDate.Add(time.Second), Price: -110, Amount: -2},
				{Timestamp: startDate.Add(2 * time.Second), Price: -90, Amount: -3},
			},
			expected: kline.Candle{Time: startDate, Open: -100, High: -90, Low: -110, Close: -90, Volume: 6},
		},
		{
			name: "mixed sign prices",
			trades: []Data{
				{Timestamp: startDate, Price: -100, Amount: 1},
				{Timestamp: startDate.Add(time.Second), Price: 50, Amount: -2},
				{Timestamp: startDate.Add(2 * time.Second), Price: -75, Amount: 3},
			},
			expected: kline.Candle{Time: startDate, Open: -100, High: 50, Low: -100, Close: -75, Volume: 6},
		},
		{
			name: "mixed sign prices starting positive",
			trades: []Data{
				{Timestamp: startDate, Price: 10, Amount: 1},
				{Timestamp: startDate.Add(time.Second), Price: -30, Amount: 2},
				{Timestamp: startDate.Add(2 * time.Second), Price: -20, Amount: 3},
			},
			expected: kline.Candle{Time: startDate, Open: 10, High: 10, Low: -30, Close: -20, Volume: 6},
		},
		{
			name: "zero price between positive prices",
			trades: []Data{
				{Timestamp: startDate, Price: 10, Amount: 1},
				{Timestamp: startDate.Add(time.Second), Price: 0, Amount: 2},
				{Timestamp: startDate.Add(2 * time.Second), Price: 5, Amount: 3},
			},
			expected: kline.Candle{Time: startDate, Open: 10, High: 10, Low: 0, Close: 5, Volume: 6},
		},
		{
			name: "zero price opening before negative prices",
			trades: []Data{
				{Timestamp: startDate, Price: 0, Amount: 1},
				{Timestamp: startDate.Add(time.Second), Price: -45.3, Amount: 2},
				{Timestamp: startDate.Add(2 * time.Second), Price: -42, Amount: 3},
			},
			expected: kline.Candle{Time: startDate, Open: 0, High: 0, Low: -45.3, Close: -42, Volume: 6},
		},
		{
			name: "zero price closing after negative prices",
			trades: []Data{
				{Timestamp: startDate, Price: -45.3, Amount: 1},
				{Timestamp: startDate.Add(time.Second), Price: -42, Amount: 2},
				{Timestamp: startDate.Add(2 * time.Second), Price: 0, Amount: 3},
			},
			expected: kline.Candle{Time: startDate, Open: -45.3, High: 0, Low: -45.3, Close: 0, Volume: 6},
		},
		{
			name: "every trade at zero price",
			trades: []Data{
				{Timestamp: startDate, Price: 0, Amount: 1},
				{Timestamp: startDate.Add(time.Second), Price: 0, Amount: 2},
			},
			expected: kline.Candle{Time: startDate, Open: 0, High: 0, Low: 0, Close: 0, Volume: 3},
		},
		{
			name:     "single negative trade",
			trades:   []Data{{Timestamp: startDate, Price: -45.3, Amount: -2}},
			expected: kline.Candle{Time: startDate, Open: -45.3, High: -45.3, Low: -45.3, Close: -45.3, Volume: 2},
		},
		{
			name: "negative trades listed newest first",
			trades: []Data{
				{Timestamp: startDate.Add(time.Second), Price: -45.3, Amount: 2},
				{Timestamp: startDate, Price: -42, Amount: 1},
			},
			expected: kline.Candle{Time: startDate, Open: -42, High: -42, Low: -45.3, Close: -45.3, Volume: 3},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			candles, err := ConvertTradesToCandles(kline.FifteenSecond, tt.trades...)
			require.NoError(t, err, "ConvertTradesToCandles must not error")
			require.Len(t, candles.Candles, 1, "trades in one interval must produce one candle")
			c := candles.Candles[0]
			c.Time = c.Time.UTC()
			assert.Equal(t, tt.expected, c, "candle should keep signed prices and total absolute amounts")
		})
	}
}

func TestShutdown(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) { //nolint:thelper,nolintlint // false positive
		var p Processor
		p.mutex.Lock()
		p.bufferProcessorInterval = time.Millisecond
		p.mutex.Unlock()
		var wg sync.WaitGroup
		wg.Add(1)
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			p.Run(&wg)
		}()
		// a failed assertion would otherwise leave Run working, which panics the bubble and aborts the package; the
		// bound stops a processor that never returns from hanging the test until it times out
		defer func() {
			select {
			case <-stopped:
			case <-time.After(time.Minute):
			}
		}()
		wg.Wait()
		assert.True(t, p.started.Load(), "Run should report the processor started")
		// returns once the processor has drained an empty buffer and stopped its ticker
		synctest.Sleep(20 * time.Millisecond)
		assert.False(t, p.started.Load(), "Run should report the processor stopped")
	})
}

func TestFilterTradesByTime(t *testing.T) {
	t.Parallel()
	trades := []Data{
		{
			Exchange:  "test",
			Timestamp: time.Now().Add(-time.Second),
		},
	}
	trades = FilterTradesByTime(trades, time.Now().Add(-time.Minute), time.Now())
	if len(trades) != 1 {
		t.Error("failed to filter")
	}
	trades = FilterTradesByTime(trades, time.Now().Add(-time.Millisecond), time.Now())
	if len(trades) != 0 {
		t.Error("failed to filter")
	}
}

func TestSaveTradesToDatabase(t *testing.T) {
	t.Parallel()
	err := SaveTradesToDatabase(Data{})
	if err != nil && err.Error() != "exchange name/uuid not set, cannot insert" {
		t.Error(err)
	}
}

func TestGetTradesInRange(t *testing.T) {
	t.Parallel()
	_, err := GetTradesInRange("", "", "", "", time.Time{}, time.Time{})
	if err != nil && err.Error() != "invalid arguments received" {
		t.Error(err)
	}
}

func TestSortByDate(t *testing.T) {
	t.Parallel()
	base := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	trades := []Data{
		{
			TID:       "later",
			Timestamp: base.Add(time.Hour),
		},
		{
			TID:       "equal first",
			Timestamp: base,
		},
		{
			TID:       "earliest",
			Timestamp: base.Add(-time.Hour),
		},
		{
			TID:       "equal second",
			Timestamp: base,
		},
	}
	SortByDate(trades)

	got := make([]time.Time, len(trades))
	for i := range trades {
		got[i] = trades[i].Timestamp
	}
	assert.Equal(t, []time.Time{base.Add(-time.Hour), base, base, base.Add(time.Hour)}, got,
		"SortByDate should order oldest first")

	assert.NotPanics(t, func() { SortByDate(nil) }, "SortByDate should accept a nil slice")
}
