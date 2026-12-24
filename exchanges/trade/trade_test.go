package trade

import (
	"strconv"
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

	at := time.Date(2026, 11, 6, 1, 34, 23, 335152000, time.UTC)
	stored := func(side string) sqltrade.Data {
		return sqltrade.Data{ID: uuid.NewV4().String(), Timestamp: at, Exchange: "hello", Base: "BTC", Quote: "USD", AssetType: "spot", Price: 2774.25, Amount: 4, Side: side}
	}
	for _, tc := range []struct {
		name, side string
		exp        order.Side
	}{
		{"buy stored upper-case", "BUY", order.Buy},
		{"sell stored lower-case", "sell", order.Sell},
		{"unknown side stored upper-case", "UNKNOWN", order.UnknownSide},
		{"unknown side stored lower-case", "unknown", order.UnknownSide},
		{"unknown side stored as no side", "", order.UnknownSide},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			row := stored(tc.side)
			trades, err := SQLDataToTrade(row)
			require.NoErrorf(t, err, "SQLDataToTrade must not error for stored side %q", tc.side)
			id, err := uuid.Parse(row.ID)
			require.NoError(t, err, "the stored ID must parse")
			exp := []Data{{ID: id, Timestamp: at, Exchange: "hello", CurrencyPair: currency.NewBTCUSD(), AssetType: asset.Spot, Price: 2774.25, Amount: 4, Side: tc.exp}}
			assert.Equalf(t, exp, trades, "SQLDataToTrade should read a trade stored with side %q back whole, with side %s", tc.side, tc.exp)
		})
	}
	t.Run("batch of trades stored with different sides", func(t *testing.T) {
		t.Parallel()
		sides := []struct {
			stored string
			exp    order.Side
		}{{"BUY", order.Buy}, {"", order.UnknownSide}, {"SELL", order.Sell}, {"", order.UnknownSide}, {"ANY", order.AnySide}, {"", order.UnknownSide}, {"UNKNOWN", order.UnknownSide}}
		rows := make([]sqltrade.Data, len(sides))
		exp := make([]Data, len(sides))
		for i, s := range sides {
			id := uuid.NewV4()
			ts := at.Add(time.Duration(i) * time.Second)
			price := 2774.25 + float64(i)
			rows[i] = sqltrade.Data{ID: id.String(), Timestamp: ts, Exchange: "hello", Base: "BTC", Quote: "USD", AssetType: "spot", Price: price, Amount: 4, Side: s.stored}
			exp[i] = Data{ID: id, Timestamp: ts, Exchange: "hello", CurrencyPair: currency.NewBTCUSD(), AssetType: asset.Spot, Price: price, Amount: 4, Side: s.exp}
		}
		trades, err := SQLDataToTrade(rows...)
		require.NoError(t, err, "SQLDataToTrade must not error for a batch of stored sides")
		assert.Equal(t, exp, trades, "SQLDataToTrade should read each trade of a batch back whole, with its own side")
	})
	for _, side := range []order.Side{order.Buy, order.Sell, order.AnySide, order.UnknownSide} {
		t.Run("trade saved with side "+side.String(), func(t *testing.T) {
			t.Parallel()
			saved := Data{Timestamp: at, Exchange: "hello", CurrencyPair: currency.NewBTCUSD(), AssetType: asset.Spot, Price: 2774.25, Amount: 4, Side: side}
			rows := tradeToSQLData(saved)
			require.Len(t, rows, 1, "tradeToSQLData must store one row")
			trades, err := SQLDataToTrade(rows...)
			require.NoErrorf(t, err, "SQLDataToTrade must not error for a trade saved with side %s", side)
			saved.ID, err = uuid.Parse(rows[0].ID)
			require.NoError(t, err, "the stored ID must parse")
			assert.Equalf(t, []Data{saved}, trades, "SQLDataToTrade should read back a trade saved with side %s whole", side)
		})
	}
	t.Run("stored side it cannot read", func(t *testing.T) {
		t.Parallel()
		_, err := SQLDataToTrade(stored("HOLD"))
		assert.ErrorIs(t, err, order.ErrSideIsInvalid, "SQLDataToTrade should reject a stored side it cannot read")
	})
}

func TestStoredSide(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		stored string
		exp    order.Side
	}{
		{"", order.UnknownSide},
		{"UNKNOWN", order.UnknownSide},
		{"unknown", order.UnknownSide},
		{"BUY", order.Buy},
		{"sell", order.Sell},
		{"BID", order.Bid},
		{"ASK", order.Ask},
		{"LONG", order.Long},
		{"SHORT", order.Short},
		{"ANY", order.AnySide},
	} {
		t.Run(strconv.Quote(tc.stored), func(t *testing.T) {
			t.Parallel()
			got, err := storedSide(tc.stored)
			require.NoError(t, err, "storedSide must not error for a side trades are stored with")
			assert.Equal(t, tc.exp, got, "storedSide should return the stored side")
		})
	}
	t.Run("a side it cannot read", func(t *testing.T) {
		t.Parallel()
		_, err := storedSide("HOLD")
		assert.ErrorIs(t, err, order.ErrSideIsInvalid, "storedSide should reject a side it cannot read")
		assert.ErrorContains(t, err, "HOLD", "storedSide should name the side it cannot read")
	})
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
