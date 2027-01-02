package trade

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/database"
	"github.com/thrasher-corp/gocryptotrader/database/repository/exchange"
	sqltrade "github.com/thrasher-corp/gocryptotrader/database/repository/trade"
	"github.com/thrasher-corp/gocryptotrader/database/testhelpers"
	"github.com/thrasher-corp/gocryptotrader/exchange/stream"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
)

func TestMain(m *testing.M) {
	// The processor empties the buffer the tests read on each tick
	BufferProcessorIntervalTime = time.Hour
	os.Exit(m.Run())
}

func TestSetFeedEnabled(t *testing.T) {
	t.Parallel()
	for name, enabled := range map[string]bool{"on after a setup with it off": true, "off after a setup with it on": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			relay := stream.NewRelay(1)
			var tr Trade
			tr.Setup(!enabled, relay)
			tr.SetFeedEnabled(enabled)
			require.NoError(t, tr.Update(false, Data{TID: "1"}), "Update must not error")
			assert.Equal(t, enabled, len(relay.C) == 1, "Update should relay trades only while the feed is enabled")
		})
	}
}

// emptyBuffer returns the trades waiting to be saved, which the processor could otherwise save to a later test's database
func emptyBuffer() (waiting []Data) {
	processor.mutex.Lock()
	defer processor.mutex.Unlock()
	waiting, processor.buffer = processor.buffer, nil
	return waiting
}

func TestUpdate(t *testing.T) {
	// Not parallel, as it sets the database configuration and fills the trade buffer that every exchange shares
	require.NoError(t, database.DB.SetConfig(&database.Config{Enabled: true}), "SetConfig must not error")
	t.Cleanup(func() { assert.NoError(t, database.DB.SetConfig(&database.Config{}), "SetConfig should not error") })
	valid := Data{TID: "1", Timestamp: time.Now(), Exchange: "test!", CurrencyPair: currency.NewBTCUSD(), AssetType: asset.Spot, Price: 1, Amount: -1}
	const cannotSave, cannotRelay = "received invalid trade data", "channel buffer is full"
	for _, tc := range []struct {
		name                  string
		feed, save, relayFull bool
		trades                []Data
		errs                  []string
	}{
		{name: "feed and saving on", feed: true, save: true, trades: []Data{valid}},
		{name: "feed on, saving off", feed: true, trades: []Data{valid}},
		{name: "feed off, saving on", save: true, trades: []Data{valid}},
		{name: "feed and saving off", trades: []Data{valid}},
		{name: "a trade that cannot be saved", feed: true, save: true, trades: []Data{valid, {}}, errs: []string{cannotSave}},
		{name: "a full relay", feed: true, save: true, relayFull: true, trades: []Data{valid}, errs: []string{cannotRelay}},
		{name: "a trade that cannot be saved and a full relay", feed: true, save: true, relayFull: true, trades: []Data{valid, {}}, errs: []string{cannotSave, cannotRelay}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			relay := stream.NewRelay(1)
			if tc.relayFull {
				require.NoError(t, relay.Send(t.Context(), nil), "Send must not error")
			}
			var tr Trade
			tr.Setup(tc.feed, relay)
			given := slices.Clone(tc.trades)
			err := tr.Update(tc.save, given...)
			if tc.errs == nil {
				assert.NoError(t, err, "Update should not error")
			}
			for _, exp := range tc.errs {
				assert.ErrorContains(t, err, exp, "Update should report what it cannot save and what it cannot relay")
			}
			assert.Equal(t, tc.trades, given, "Update should not write to the trades it is given")

			relay.Close()
			relayed := (<-relay.C).Data
			if tc.feed && !tc.relayFull {
				assert.Equal(t, tc.trades, relayed, "Update should relay the trades as they are given, not as they are saved")
			} else {
				assert.Nil(t, relayed, "Update should relay trades only while the feed is on and the relay has room")
			}

			saved := emptyBuffer()
			if !tc.save {
				assert.Empty(t, saved, "Update should save trades only when asked to")
				return
			}
			require.Len(t, saved, 1, "Update must save the trade it can, whether or not it relays it")
			exp := valid
			exp.ID, exp.Amount, exp.Side = saved[0].ID, 1, order.Sell
			assert.Equal(t, exp, saved[0], "Update should save the trade as AddTradesToBuffer does")
		})
	}
}

func TestAddTradesToBuffer(t *testing.T) {
	// Not parallel, as it sets the database configuration and fills the trade buffer that every exchange shares
	t.Cleanup(func() { emptyBuffer() })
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
	emptyBuffer()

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

	emptyBuffer()

	for a, cp := range map[asset.Item]currency.Pair{
		asset.MarginFunding:       currency.NewPair(currency.GBP, currency.EMPTYCODE),
		asset.Margin:              currency.NewBTCUSD(),
		asset.Spot:                currency.NewBTCUSD(),
		asset.USDTMarginedFutures: currency.NewBTCUSDT(),
	} {
		t.Run(a.String()+" at a price of 0", func(t *testing.T) {
			err := AddTradesToBuffer(Data{Timestamp: time.Now(), Exchange: "test!", CurrencyPair: cp, AssetType: a, Amount: 1})
			assert.Equal(t, a == asset.MarginFunding, err == nil, "AddTradesToBuffer should take a price of 0 from margin funding alone")
			assert.Equal(t, a == asset.MarginFunding, len(emptyBuffer()) == 1, "AddTradesToBuffer should save the trade only if it takes it")
		})
	}

	t.Run("good trades beside bad ones", func(t *testing.T) {
		now, btcusd := time.Now(), currency.NewBTCUSD()
		err := AddTradesToBuffer(
			Data{Timestamp: now, Exchange: "test!", CurrencyPair: currency.NewPair(currency.GBP, currency.EMPTYCODE), AssetType: asset.MarginFunding, Amount: 1},
			Data{Timestamp: now, Exchange: "test!", CurrencyPair: btcusd, AssetType: asset.Spot, Price: 1, Amount: 1},
			Data{Timestamp: now, Exchange: "test!", CurrencyPair: btcusd, AssetType: asset.Spot, Amount: 1},
			Data{Timestamp: now, Exchange: "test!", CurrencyPair: btcusd, AssetType: asset.Spot, Price: 1},
			Data{Timestamp: now, Exchange: "test!", AssetType: asset.Spot, Price: 1, Amount: 1},
			Data{Timestamp: now, CurrencyPair: btcusd, AssetType: asset.Spot, Price: 1, Amount: 1},
			Data{Exchange: "test!", CurrencyPair: btcusd, AssetType: asset.Spot, Price: 1, Amount: 1},
			Data{Timestamp: now, Exchange: "test!", CurrencyPair: btcusd, AssetType: asset.Margin, Price: 1, Amount: 1},
		)
		assert.ErrorContains(t, err, "received invalid trade data", "AddTradesToBuffer should report the trades that lack a value")
		saved := emptyBuffer()
		require.Len(t, saved, 3, "AddTradesToBuffer must save the good trades alone, each checked by its own values")
		assert.Equal(t, [3]asset.Item{asset.MarginFunding, asset.Spot, asset.Margin}, [3]asset.Item{saved[0].AssetType, saved[1].AssetType, saved[2].AssetType}, "AddTradesToBuffer should save the good trades in order")
	})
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

	t.Run("sub-second intervals keep a candle per interval", func(t *testing.T) {
		t.Parallel()
		trades := []Data{
			{Timestamp: startDate.Add(120 * time.Millisecond), Exchange: "test!", CurrencyPair: cp, AssetType: asset.Spot, Price: 100, Amount: 1, Side: order.Buy},
			{Timestamp: startDate.Add(640 * time.Millisecond), Exchange: "test!", CurrencyPair: cp, AssetType: asset.Spot, Price: 110, Amount: 2, Side: order.Buy},
			{Timestamp: startDate.Add(690 * time.Millisecond), Exchange: "test!", CurrencyPair: cp, AssetType: asset.Spot, Price: 105, Amount: 3, Side: order.Sell},
		}
		candles, err := ConvertTradesToCandles(kline.HundredMilliseconds, trades...)
		require.NoError(t, err, "ConvertTradesToCandles must not error")
		expected := []kline.Candle{
			{Time: startDate.Add(100 * time.Millisecond), Open: 100, High: 100, Low: 100, Close: 100, Volume: 1},
			{Time: startDate.Add(600 * time.Millisecond), Open: 110, High: 110, Low: 105, Close: 105, Volume: 5},
		}
		require.Len(t, candles.Candles, len(expected), "ConvertTradesToCandles must return a candle per traded interval")
		for i := range candles.Candles {
			c := candles.Candles[i]
			c.Time = c.Time.UTC()
			assert.Equalf(t, expected[i], c, "candle %d should open at its own interval and hold only its trades", i)
		}
	})

	t.Run("undated and dated trades in two time zones", func(t *testing.T) {
		t.Parallel()
		aest := time.FixedZone("AEST", 10*60*60)
		trades := []Data{
			{Timestamp: startDate, Price: 100, Amount: 1},
			{Price: 50, Amount: 4},
			{Timestamp: startDate.In(aest), Price: 110, Amount: 2},
			{Timestamp: time.Time{}.In(aest), Price: 60, Amount: 5},
		}
		candles, err := ConvertTradesToCandles(kline.OneMin, trades...)
		require.NoError(t, err, "ConvertTradesToCandles must not error")
		assert.Equal(t, []kline.Candle{
			{Open: 50, High: 60, Low: 50, Close: 60, Volume: 9},
			{Time: startDate, Open: 100, High: 110, Low: 100, Close: 110, Volume: 3},
		}, candles.Candles, "each instant should have one candle, in UTC, and undated trades should stay undated")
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
	assert.ErrorIs(t, err, errInvalidArguments, "GetTradesInRange should refuse a query without arguments")
	now := time.Now()
	for _, tc := range []struct {
		missing, exchange, asset, base string
		start, end                     time.Time
	}{
		{missing: "exchange", asset: "spot", base: "BTC", start: now.Add(-time.Hour), end: now},
		{missing: "asset", exchange: "test!", base: "BTC", start: now.Add(-time.Hour), end: now},
		{missing: "base", exchange: "test!", asset: "spot", start: now.Add(-time.Hour), end: now},
		{missing: "start", exchange: "test!", asset: "spot", base: "BTC", end: now},
		{missing: "end", exchange: "test!", asset: "spot", base: "BTC", start: now.Add(-time.Hour)},
	} {
		t.Run("no "+tc.missing, func(t *testing.T) {
			t.Parallel()
			_, err := GetTradesInRange(tc.exchange, tc.asset, tc.base, "USD", tc.start, tc.end)
			assert.ErrorIsf(t, err, errInvalidArguments, "GetTradesInRange should refuse a query without its %s", tc.missing)
		})
	}
	for a, exp := range map[string]bool{"marginfunding": true, "MarginFunding": true, "margin": false, "spot": false} {
		t.Run(a+" without a quote", func(t *testing.T) {
			t.Parallel()
			_, err := GetTradesInRange("test!", a, currency.GBP.String(), "", time.Now().Add(-time.Hour), time.Now())
			if exp {
				assert.ErrorIs(t, err, database.ErrDatabaseNotConnected, "GetTradesInRange should look for a funding currency's trades without a quote")
			} else {
				assert.ErrorIs(t, err, errInvalidArguments, "GetTradesInRange should refuse a pair without a quote")
			}
		})
	}
}

func TestHasTradesInRanges(t *testing.T) {
	// Not parallel, as it connects the database that every package shares, which TestGetTradesInRange needs disconnected
	for a, exp := range map[asset.Item]error{asset.Spot: errInvalidArguments, asset.MarginFunding: database.ErrDatabaseNotConnected} {
		t.Run(a.String()+" without a quote or a connected database", func(t *testing.T) {
			err := HasTradesInRanges("test!", a.String(), "USD", "", new(kline.IntervalRangeHolder))
			assert.ErrorIs(t, err, exp, "HasTradesInRanges should need a quote for all but margin funding, and a connected database")
		})
	}

	for missing, args := range map[string][3]string{"exchange": {"", "spot", "BTC"}, "asset": {"test!", "", "BTC"}, "base": {"test!", "spot", ""}} {
		t.Run("no "+missing, func(t *testing.T) {
			err := HasTradesInRanges(args[0], args[1], args[2], "USD", new(kline.IntervalRangeHolder))
			assert.ErrorIsf(t, err, errInvalidArguments, "HasTradesInRanges should refuse a query without its %s", missing)
		})
	}

	testhelpers.MigrationDir = filepath.Join("..", "..", "database", "migrations")
	testhelpers.TempDir = t.TempDir()
	db, err := testhelpers.ConnectToDatabase(&database.Config{Driver: database.DBSQLite3, Database: "trades.db"})
	require.NoError(t, err, "ConnectToDatabase must not error")
	t.Cleanup(func() {
		database.DB.SetConnected(false)
		exchange.ResetExchangeCache()
		assert.NoError(t, testhelpers.CloseDatabase(db), "CloseDatabase should not error")
	})
	require.NoError(t, exchange.InsertMany([]exchange.Details{{Name: "test!"}, {Name: "other!"}}), "InsertMany must not error")
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, exp := range []Data{
		{Exchange: "test!", CurrencyPair: currency.NewPair(currency.USD, currency.EMPTYCODE), AssetType: asset.MarginFunding, Amount: 150, Side: order.Buy, Timestamp: start.Add(time.Minute)},
		{Exchange: "test!", CurrencyPair: currency.NewBTCUSD(), AssetType: asset.Spot, Price: 70000, Amount: 0.01, Side: order.Sell, Timestamp: start.Add(121 * time.Minute)},
	} {
		t.Run(exp.AssetType.String(), func(t *testing.T) {
			saved := []Data{exp, exp, exp, exp, exp}
			// Each of the others differs from the trade looked up in one field and comes an hour later
			others := saved[1:]
			others[0].Exchange, others[1].AssetType, others[2].CurrencyPair.Base, others[3].CurrencyPair.Quote = "other!", asset.Margin, currency.ETH, currency.USDT
			for i := range others {
				others[i].Timestamp = exp.Timestamp.Add(time.Hour)
			}
			require.NoError(t, SaveTradesToDatabase(saved...), "SaveTradesToDatabase must not error")

			end := start.Add(4 * time.Hour)
			base, quote := exp.CurrencyPair.Base, exp.CurrencyPair.Quote
			for _, in := range []struct{ assetType, base, quote string }{
				{exp.AssetType.String(), base.String(), quote.String()},
				{strings.ToUpper(exp.AssetType.String()), base.Lower().String(), quote.Lower().String()},
			} {
				ranges, err := kline.CalculateCandleDateRanges(start, end, kline.OneHour, 0)
				require.NoError(t, err, "CalculateCandleDateRanges must not error")
				require.NoErrorf(t, HasTradesInRanges(exp.Exchange, in.assetType, in.base, in.quote, ranges), "HasTradesInRanges must not error for %s", in)
				for hour := start; hour.Before(end); hour = hour.Add(time.Hour) {
					assert.Equalf(t, hour.Equal(exp.Timestamp.Truncate(time.Hour)), ranges.HasDataAtDate(hour), "the hour from %s should have data for %s only if the trade is in it", hour, in)
				}

				trades, err := GetTradesInRange(exp.Exchange, in.assetType, in.base, in.quote, start, end)
				require.NoErrorf(t, err, "GetTradesInRange must not error for %s", in)
				require.Lenf(t, trades, 1, "GetTradesInRange must return the trade alone for %s", in)
				exp.ID = trades[0].ID
				assert.Equalf(t, exp, trades[0], "GetTradesInRange should return the trade as saved for %s", in)
			}
		})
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
