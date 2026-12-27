package ticker

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/common/key"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/dispatch"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
)

func TestMain(m *testing.M) {
	err := dispatch.Start(1, dispatch.DefaultJobsLimit)
	if err != nil {
		log.Fatal(err)
	}

	cpyMux = service.mux

	os.Exit(m.Run())
}

var cpyMux *dispatch.Mux

func TestSubscribeTicker(t *testing.T) {
	_, err := SubscribeTicker("", currency.EMPTYPAIR, asset.Empty)
	if err == nil {
		t.Error("error cannot be nil")
	}

	p := currency.NewBTCUSD()

	// force error
	service.mux = nil
	err = ProcessTicker(&Price{
		Pair:         p,
		ExchangeName: "subscribetest",
		AssetType:    asset.Spot,
	})
	if err == nil {
		t.Error("error cannot be nil")
	}

	sillyP := p
	sillyP.Base = currency.GALA_NEO
	err = ProcessTicker(&Price{
		Pair:         sillyP,
		ExchangeName: "subscribetest",
		AssetType:    asset.Spot,
	})
	if err == nil {
		t.Error("error cannot be nil")
	}

	sillyP.Quote = currency.AAA
	err = ProcessTicker(&Price{
		Pair:         sillyP,
		ExchangeName: "subscribetest",
		AssetType:    asset.Spot,
	})
	if err == nil {
		t.Error("error cannot be nil")
	}

	err = ProcessTicker(&Price{
		Pair:         sillyP,
		ExchangeName: "subscribetest",
		AssetType:    asset.DownsideProfitContract,
	})
	if err == nil {
		t.Error("error cannot be nil")
	}
	// reinstate mux
	service.mux = cpyMux

	err = ProcessTicker(&Price{
		Pair:         p,
		ExchangeName: "subscribetest",
		AssetType:    asset.Spot,
	})
	if err != nil {
		t.Fatal(err)
	}

	_, err = SubscribeTicker("subscribetest", p, asset.Spot)
	if err != nil {
		t.Error("cannot subscribe to ticker", err)
	}
}

func TestSubscribeToExchangeTickers(t *testing.T) {
	_, err := SubscribeToExchangeTickers("")
	if err == nil {
		t.Error("error cannot be nil")
	}

	p := currency.NewBTCUSD()

	err = ProcessTicker(&Price{
		Pair:         p,
		ExchangeName: "subscribeExchangeTest",
		AssetType:    asset.Spot,
	})
	if err != nil {
		t.Error(err)
	}

	_, err = SubscribeToExchangeTickers("subscribeExchangeTest")
	if err != nil {
		t.Error("error cannot be nil", err)
	}
}

func TestGetTicker(t *testing.T) {
	newPair, err := currency.NewPairFromStrings("BTC", "USD")
	if err != nil {
		t.Fatal(err)
	}
	priceStruct := Price{
		Pair:         newPair,
		Last:         1200,
		High:         1298,
		Low:          1148,
		Bid:          1195,
		Ask:          1220,
		BaseVolume:   5,
		ExchangeName: "bitfinex",
		AssetType:    asset.Spot,
	}

	err = ProcessTicker(&priceStruct)
	if err != nil {
		t.Fatal("ProcessTicker error", err)
	}

	tickerPrice, err := GetTicker("bitfinex", newPair, asset.Spot)
	if err != nil {
		t.Errorf("Ticker GetTicker init error: %s", err)
	}
	if !tickerPrice.Pair.Equal(newPair) {
		t.Error("ticker tickerPrice.CurrencyPair value is incorrect")
	}

	_, err = GetTicker("blah", newPair, asset.Spot)
	if err == nil {
		t.Fatal("TestGetTicker returned nil error on invalid exchange")
	}

	newPair.Base = currency.ETH
	_, err = GetTicker("bitfinex", newPair, asset.Spot)
	if err == nil {
		t.Fatal("TestGetTicker returned ticker for invalid first currency")
	}

	btcltcPair, err := currency.NewPairFromStrings("BTC", "LTC")
	if err != nil {
		t.Fatal(err)
	}

	_, err = GetTicker("bitfinex", btcltcPair, asset.Spot)
	if err == nil {
		t.Fatal("TestGetTicker returned ticker for invalid second currency")
	}

	priceStruct.Pair.Base = currency.ETH
	priceStruct.AssetType = asset.DownsideProfitContract
	err = ProcessTicker(&priceStruct)
	if err != nil {
		t.Fatal("ProcessTicker error", err)
	}

	_, err = GetTicker("bitfinex", newPair, asset.DownsideProfitContract)
	if err != nil {
		t.Errorf("Ticker GetTicker init error: %s", err)
	}

	_, err = GetTicker("bitfinex", newPair, asset.UpsideProfitContract)
	if err == nil {
		t.Error("Ticker GetTicker error cannot be nil")
	}

	priceStruct.AssetType = asset.UpsideProfitContract
	err = ProcessTicker(&priceStruct)
	if err != nil {
		t.Fatal("ProcessTicker error", err)
	}

	// process update again
	err = ProcessTicker(&priceStruct)
	if err != nil {
		t.Fatal("ProcessTicker error", err)
	}
}

func TestFindLast(t *testing.T) {
	cp := currency.NewPair(currency.BTC, currency.XRP)
	_, err := FindLast(cp, asset.Spot)
	assert.ErrorIs(t, err, ErrTickerNotFound)

	err = service.update(&Price{Last: 0, ExchangeName: "testerinos", Pair: cp, AssetType: asset.Spot})
	require.NoError(t, err, "service update must not error")

	_, err = FindLast(cp, asset.Spot)
	assert.ErrorIs(t, err, errInvalidTicker)

	err = service.update(&Price{Last: 1337, ExchangeName: "testerinos", Pair: cp, AssetType: asset.Spot})
	require.NoError(t, err, "service update must not error")

	last, err := FindLast(cp, asset.Spot)
	assert.NoError(t, err)
	assert.Equal(t, 1337.0, last)
}

func TestProcessTicker(t *testing.T) { // non-appending function to tickers
	exchName := "bitstamp"
	newPair, err := currency.NewPairFromStrings("BTC", "USD")
	if err != nil {
		t.Fatal(err)
	}

	priceStruct := Price{
		Last:       1200,
		High:       1298,
		Low:        1148,
		Bid:        1195,
		Ask:        1220,
		BaseVolume: 5,
	}

	err = ProcessTicker(&priceStruct)
	if err == nil {
		t.Fatal("empty exchange should throw an err")
	}

	priceStruct.ExchangeName = exchName

	// test for empty pair
	err = ProcessTicker(&priceStruct)
	if err == nil {
		t.Fatal("empty pair should throw an err")
	}

	// test for empty asset type
	priceStruct.Pair = newPair
	err = ProcessTicker(&priceStruct)
	if err == nil {
		t.Fatal("ProcessTicker error cannot be nil")
	}
	priceStruct.AssetType = asset.Spot
	// now process a valid ticker
	err = ProcessTicker(&priceStruct)
	if err != nil {
		t.Fatal("ProcessTicker error", err)
	}
	result, err := GetTicker(exchName, newPair, asset.Spot)
	if err != nil {
		t.Fatal("TestProcessTicker failed to create and return a new ticker")
	}
	if !result.Pair.Equal(newPair) {
		t.Fatal("TestProcessTicker pair mismatch")
	}

	err = ProcessTicker(&Price{
		ExchangeName: "Bitfinex",
		Pair:         currency.NewBTCUSD(),
		AssetType:    asset.Margin,
		Bid:          1337,
		Ask:          1337,
	})
	assert.ErrorIs(t, err, ErrBidEqualsAsk, "ProcessTicker should error locked market")

	err = ProcessTicker(&Price{
		ExchangeName: "Bitfinex",
		Pair:         currency.NewBTCUSD(),
		AssetType:    asset.Margin,
		Bid:          1338,
		Ask:          1336,
	})
	assert.ErrorIs(t, err, errBidGreaterThanAsk)

	err = ProcessTicker(&Price{
		ExchangeName: "Bitfinex",
		Pair:         currency.NewBTCUSD(),
		AssetType:    asset.MarginFunding,
		Bid:          1338,
		Ask:          1336,
	})
	assert.NoError(t, err)

	// now test for processing a pair with a different quote currency
	newPair, err = currency.NewPairFromStrings("BTC", "AUD")
	if err != nil {
		t.Fatal(err)
	}

	priceStruct.Pair = newPair
	err = ProcessTicker(&priceStruct)
	if err != nil {
		t.Fatal("ProcessTicker error", err)
	}
	_, err = GetTicker(exchName, newPair, asset.Spot)
	if err != nil {
		t.Fatal("TestProcessTicker failed to create and return a new ticker")
	}
	_, err = GetTicker(exchName, newPair, asset.Spot)
	if err != nil {
		t.Fatal("TestProcessTicker failed to return an existing ticker")
	}

	// now test for processing a pair which has a different base currency
	newPair, err = currency.NewPairFromStrings("LTC", "AUD")
	if err != nil {
		t.Fatal(err)
	}

	priceStruct.Pair = newPair
	err = ProcessTicker(&priceStruct)
	if err != nil {
		t.Fatal("ProcessTicker error", err)
	}
	_, err = GetTicker(exchName, newPair, asset.Spot)
	if err != nil {
		t.Fatal("TestProcessTicker failed to create and return a new ticker")
	}
	_, err = GetTicker(exchName, newPair, asset.Spot)
	if err != nil {
		t.Fatal("TestProcessTicker failed to return an existing ticker")
	}

	type quick struct {
		Name string
		P    currency.Pair
		TP   Price
	}

	var testArray []quick

	var wg sync.WaitGroup
	var sm sync.Mutex

	var catastrophicFailure bool
	for range 500 {
		if catastrophicFailure {
			break
		}

		wg.Go(func() {
			//nolint:gosec // no need to import crypto/rand for testing
			newName := "Exchange" + strconv.FormatInt(rand.Int64(), 10)
			newPairs, err := currency.NewPairFromStrings("BTC"+strconv.FormatInt(rand.Int64(), 10), //nolint:gosec // no need to import crypto/rand for testing
				"USD"+strconv.FormatInt(rand.Int64(), 10)) //nolint:gosec // no need to import crypto/rand for testing
			if err != nil {
				log.Fatal(err)
			}

			tp := Price{
				Pair:         newPairs,
				Last:         rand.Float64(), //nolint:gosec // no need to import crypto/rand for testing
				ExchangeName: newName,
				AssetType:    asset.Spot,
			}

			sm.Lock()
			err = ProcessTicker(&tp)
			if err != nil {
				t.Error(err)
				catastrophicFailure = true
				return
			}

			testArray = append(testArray, quick{Name: newName, P: newPairs, TP: tp})
			sm.Unlock()
		})
	}

	if catastrophicFailure {
		t.Fatal("ProcessTicker error")
	}

	wg.Wait()

	var e common.ErrorCollector
	for _, test := range testArray {
		e.Go(func() error {
			result, err := GetTicker(test.Name, test.P, asset.Spot)
			if err != nil {
				return fmt.Errorf("TestProcessTicker failed to retrieve new ticker: %w", err)
			}

			if result.Last != test.TP.Last {
				return errors.New("TestProcessTicker failed bad values")
			}
			return nil
		})
	}
	require.NoError(t, e.Collect())
}

func TestProcessBatch(t *testing.T) {
	t.Parallel()

	processed, err := ProcessBatch(nil)
	require.NoError(t, err, "ProcessBatch must not error for empty input")
	assert.Empty(t, processed, "empty input should produce no tickers")

	exchName := strings.ReplaceAll(t.Name(), "/", "-")
	pairOne := currency.NewBTCUSD()
	pairTwo := currency.NewPair(currency.ETH, currency.USD)
	processed, err = ProcessBatch([]Price{
		{
			ExchangeName: exchName,
			Pair:         pairOne,
			AssetType:    asset.Spot,
			Last:         100,
		},
		{
			ExchangeName: exchName,
			Pair:         pairTwo,
			AssetType:    asset.Spot,
			Last:         200,
		},
	})
	require.NoError(t, err, "ProcessBatch must not error for valid ticker batches")
	require.Len(t, processed, 2, "ProcessBatch must return both valid tickers")

	_, err = GetTicker(exchName, pairOne, asset.Spot)
	require.NoError(t, err, "GetTicker must not error after ProcessBatch stores the first ticker")
	_, err = GetTicker(exchName, pairTwo, asset.Spot)
	require.NoError(t, err, "GetTicker must not error after ProcessBatch stores the second ticker")

	pairThree := currency.NewPair(currency.LTC, currency.USD)
	processed, err = ProcessBatch([]Price{
		{
			Pair:      pairOne,
			AssetType: asset.Spot,
			Last:      1,
		},
		{
			ExchangeName: exchName,
			Pair:         pairTwo,
			AssetType:    asset.Spot,
			Bid:          2,
			Ask:          1,
		},
		{
			ExchangeName: exchName,
			Pair:         pairThree,
			AssetType:    asset.Spot,
			Last:         300,
		},
	})
	assert.ErrorIs(t, err, common.ErrExchangeNameNotSet, "ProcessBatch should retain the first batch error")
	assert.ErrorIs(t, err, errBidGreaterThanAsk, "ProcessBatch should combine subsequent batch errors")
	require.Len(t, processed, 1, "ProcessBatch must return only the valid ticker")
	assert.Equal(t, pairThree, processed[0].Pair, "ProcessBatch should return the successful ticker")
	_, err = GetTicker(exchName, pairThree, asset.Spot)
	require.NoError(t, err, "ProcessBatch must continue processing valid entries after errors")

	processed, err = ProcessBatch([]Price{
		{ExchangeName: exchName, Pair: pairOne, AssetType: asset.Spot, Last: 400},
		{ExchangeName: exchName, Pair: pairOne, AssetType: asset.Spot, Last: 500},
	})
	require.NoError(t, err, "ProcessBatch must update repeated pairs in order")
	require.Len(t, processed, 2, "ProcessBatch must return both updates for a repeated pair")
	assert.Equal(t, 400.0, processed[0].Last, "first processed ticker should retain its value")
	assert.Equal(t, 500.0, processed[1].Last, "second processed ticker should retain its value")
	stored, err := GetTicker(exchName, pairOne, asset.Spot)
	require.NoError(t, err, "GetTicker must find the repeated pair")
	assert.Equal(t, 500.0, stored.Last, "the last update in the batch should remain in the store")

	t.Run("dispatch failure", func(t *testing.T) {
		t.Parallel()
		pipe, err := SubscribeTicker(exchName, pairTwo, asset.Spot)
		require.NoError(t, err, "the later ticker must have a subscriber")
		t.Cleanup(func() {
			assert.NoError(t, pipe.Release(), "the subscriber should be released")
		})

		mapKey := key.NewExchangeAssetPair(strings.ToLower(exchName), asset.Spot, pairOne)
		service.mu.Lock()
		badTicker := service.Tickers[mapKey]
		originalAssociations := badTicker.Assoc
		badTicker.Assoc = []uuid.UUID{uuid.Nil()}
		service.mu.Unlock()
		t.Cleanup(func() {
			service.mu.Lock()
			badTicker.Assoc = originalAssociations
			service.mu.Unlock()
		})

		processed, err := ProcessBatch([]Price{
			{ExchangeName: exchName, Pair: pairOne, AssetType: asset.Spot, Last: 600},
			{ExchangeName: exchName, Pair: pairTwo, AssetType: asset.Spot, Last: 700},
		})
		require.ErrorContains(t, err, "id not set", "the failed publication must be reported")
		require.Len(t, processed, 1, "the failed publication must be omitted")
		assert.Equal(t, pairTwo, processed[0].Pair, "a later ticker should still succeed")
		select {
		case data := <-pipe.Channel():
			published, ok := data.(*Price)
			require.True(t, ok, "the subscriber must receive a ticker")
			assert.Equal(t, 700.0, published.Last, "the later ticker should be published")
		case <-time.After(time.Second):
			t.Fatal("the later ticker was not published")
		}
	})
}

// BenchmarkProcessBatch updates 50 tickers of one exchange in a batch, as a websocket message carrying many tickers does
func BenchmarkProcessBatch(b *testing.B) {
	// A service of its own keeps the batch's tickers out of the package's service, and its dispatcher, which is not
	// running, publishes nothing, so that subscribers earlier tests leave on the package's dispatcher can neither fill its
	// job queue nor allocate in its workers while the batch is measured
	saved := service
	service = &Service{
		Tickers:  make(map[key.ExchangeAssetPair]*Ticker),
		Exchange: make(map[string]uuid.UUID),
		mux:      dispatch.GetNewMux(dispatch.NewDispatcher()),
	}
	b.Cleanup(func() { service = saved })
	var codes currency.BaseCodes // Keeps the batch's currencies out of the shared currency storage
	batch := make([]Price, 50)
	for i := range batch {
		batch[i] = Price{
			ExchangeName: "BenchmarkProcessBatch",
			Pair:         currency.NewPair(codes.Register("PB"+strconv.Itoa(i), currency.Unset), currency.USDT),
			AssetType:    asset.Spot,
			Bid:          1,
			Ask:          2,
			Last:         1.5,
			LastUpdated:  time.Unix(1, 0),
		}
	}
	processed, err := ProcessBatch(batch)
	require.NoError(b, err, "ProcessBatch must store the batch's tickers")
	require.Len(b, processed, len(batch), "ProcessBatch must process every ticker in the batch")
	for b.Loop() {
		if _, err := ProcessBatch(batch); err != nil {
			b.Fatal(err)
		}
	}
}

func TestValidateTicker(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		price   *Price
		wantErr error
	}{
		{name: "nil", wantErr: errNilTickerPrice},
		{name: "missing exchange", price: &Price{Pair: currency.NewBTCUSD(), AssetType: asset.Spot}, wantErr: common.ErrExchangeNameNotSet},
		{name: "missing pair", price: &Price{ExchangeName: "test", AssetType: asset.Spot}, wantErr: errPairNotSet},
		{name: "locked book", price: &Price{ExchangeName: "test", Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Bid: 1, Ask: 1}, wantErr: ErrBidEqualsAsk},
		{name: "crossed book", price: &Price{ExchangeName: "test", Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Bid: 2, Ask: 1}, wantErr: errBidGreaterThanAsk},
		{name: "missing asset", price: &Price{ExchangeName: "test", Pair: currency.NewBTCUSD()}, wantErr: errAssetTypeNotSet},
		{name: "Bitfinex funding exception", price: &Price{ExchangeName: "Bitfinex", Pair: currency.NewBTCUSD(), AssetType: asset.MarginFunding, Bid: 2, Ask: 1}},
		{name: "valid", price: &Price{ExchangeName: "test", Pair: currency.NewBTCUSD(), AssetType: asset.Spot}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := validateTicker(tc.price)
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr, "validation must return the expected error")
				return
			}
			require.NoError(t, err, "a valid ticker must pass validation")
			assert.False(t, tc.price.LastUpdated.IsZero(), "validation should set the receipt time")
		})
	}
}

// TestServiceUpdate is not parallel, as other tests publish through the package's dispatcher, whose pooled channels can
// hand one test's update to another test's subscriber
func TestServiceUpdate(t *testing.T) {
	p := &Price{ExchangeName: t.Name(), Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Last: 1}
	exchange := strings.ToLower(p.ExchangeName)
	type route struct {
		name string
		id   uuid.UUID
	}
	tickerRoute := func(_ *Service, tick *Ticker) route { return route{name: "ticker's ID", id: tick.Main} }
	exchangeRoute := func(s *Service, _ *Ticker) route { return route{name: "exchange's ID", id: s.Exchange[exchange]} }
	test := t
	// published creates a ticker on a service of its own, subscribes to the routes given and expects the ticker's next
	// update on each. Cases calling it subscribe and publish for themselves, so a case that -run or -skip leaves out leaves
	// no update unread for the dispatcher's pooled channels to hand to a later subscriber. The subscribers stay until the
	// test ends, so in a whole run the no-mux case follows a service that has published with its subscriber still attached
	published := func(t *testing.T, routes ...func(*Service, *Ticker) route) {
		t.Helper()
		s := &Service{Tickers: make(map[key.ExchangeAssetPair]*Ticker), Exchange: make(map[string]uuid.UUID), mux: cpyMux}
		require.NoError(t, s.update(p), "update must create a ticker")
		tick := s.Tickers[key.NewExchangeAssetPair(exchange, asset.Spot, p.Pair)]
		require.NotNil(t, tick, "update must store a new ticker")
		require.NotEqual(t, s.Exchange[exchange], tick.Main, "update must give a new ticker an ID of its own")
		subscribed := make([]route, len(routes))
		pipes := make([]dispatch.Pipe, len(routes))
		for i, routeOf := range routes {
			r := routeOf(s, tick)
			pipe, err := cpyMux.Subscribe(r.id)
			require.NoErrorf(t, err, "Subscribe must not error for the %s", r.name)
			test.Cleanup(func() {
				assert.NoErrorf(test, pipe.Release(), "the subscriber to the %s should be released", r.name)
			})
			subscribed[i], pipes[i] = r, pipe
		}

		update := *p
		update.Last = 2
		require.NoError(t, s.update(&update), "update must update an existing ticker")
		for i, r := range subscribed {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			data, err := pipes[i].Wait[*Price](ctx)
			cancel()
			require.NoErrorf(t, err, "update must publish the updated ticker to the %s", r.name)
			assert.Samef(t, &update, data, "update should publish the updated ticker to the %s", r.name)
		}
	}

	t.Run("ticker's ID", func(t *testing.T) { published(t, tickerRoute) })

	t.Run("no mux", func(t *testing.T) {
		noMux := &Service{Tickers: make(map[key.ExchangeAssetPair]*Ticker), Exchange: make(map[string]uuid.UUID)}
		assert.ErrorIs(t, noMux.update(p), common.ErrNilPointer, "update should report a ticker it cannot store")
		noMux.Tickers[key.NewExchangeAssetPair(exchange, asset.Spot, p.Pair)] = new(Ticker)
		assert.ErrorIs(t, noMux.update(p), common.ErrNilPointer, "update should report a ticker it cannot publish")
	})

	t.Run("exchange's ID", func(t *testing.T) { published(t, exchangeRoute) })

	t.Run("ticker's and exchange's IDs", func(t *testing.T) { published(t, tickerRoute, exchangeRoute) })
}

func TestServiceStore(t *testing.T) {
	t.Parallel()
	newService := func(mux *dispatch.Mux) *Service {
		return &Service{Tickers: make(map[key.ExchangeAssetPair]*Ticker), Exchange: make(map[string]uuid.UUID), mux: mux}
	}
	store := func(s *Service, p *Price, ids []uuid.UUID) ([]uuid.UUID, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.store(p, ids)
	}

	t.Run("publishes updates to the ticker's exchange and pair IDs", func(t *testing.T) {
		t.Parallel()
		subscribed, err := cpyMux.GetID()
		require.NoError(t, err, "GetID must not error")
		pipe, err := cpyMux.Subscribe(subscribed)
		require.NoError(t, err, "Subscribe must not error")
		t.Cleanup(func() { assert.NoError(t, pipe.Release(), "Release should not error") })
		s := newService(cpyMux)
		p := &Price{ExchangeName: t.Name(), Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Last: 100}
		ids, err := store(s, p, nil)
		require.NoError(t, err, "store must create a ticker")
		assert.Empty(t, ids, "a newly created ticker should not publish")

		tick := s.Tickers[key.NewExchangeAssetPair(strings.ToLower(t.Name()), asset.Spot, p.Pair)]
		require.NotNil(t, tick, "store must keep a new ticker")
		p.Last = 200
		ids, err = store(s, p, nil)
		require.NoError(t, err, "store must update an existing ticker")
		assert.Equal(t, []uuid.UUID{s.Exchange[strings.ToLower(t.Name())], tick.Main}, ids, "store should publish to the ticker's exchange and pair IDs")
		assert.Equal(t, 200.0, tick.Last, "store should retain the updated price")

		var buf [2]uuid.UUID
		ids, err = store(s, p, buf[:0])
		require.NoError(t, err, "store must update an existing ticker")
		require.Len(t, ids, 2, "store must append the ticker's exchange and pair IDs")
		assert.Same(t, &buf[0], &ids[0], "store should append to a slice with room for the IDs")

		associated := uuid.NewV4()
		tick.Assoc = append(slices.Clone(tick.Assoc), associated)
		ids, err = store(s, p, buf[:0])
		require.NoError(t, err, "store must update an existing ticker")
		assert.Equal(t, []uuid.UUID{s.Exchange[strings.ToLower(t.Name())], associated, tick.Main}, ids, "store should publish to the ticker's current associations")
	})

	t.Run("publishes nothing with nothing subscribed", func(t *testing.T) {
		t.Parallel()
		s := newService(dispatch.GetNewMux(dispatch.NewDispatcher()))
		p := &Price{ExchangeName: t.Name(), Pair: currency.NewBTCUSD(), AssetType: asset.Spot}
		for last := range 2 {
			p.Last = float64(last)
			ids, err := store(s, p, nil)
			require.NoError(t, err, "store must not error")
			assert.Empty(t, ids, "store should return no IDs to publish to")
		}
		assert.Equal(t, 1.0, s.Tickers[key.NewExchangeAssetPair(strings.ToLower(t.Name()), asset.Spot, p.Pair)].Last, "store should retain the updated price")
	})

	t.Run("exchange names in any case share a ticker", func(t *testing.T) {
		t.Parallel()
		s := newService(dispatch.GetNewMux(nil))
		_, err := store(s, &Price{ExchangeName: "MixedCase", Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Last: 1}, nil)
		require.NoError(t, err, "store must create a ticker")
		_, err = store(s, &Price{ExchangeName: "MIXEDCASE", Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Last: 2}, nil)
		require.NoError(t, err, "store must update the ticker")
		require.Len(t, s.Tickers, 1, "store must key tickers by the lower case exchange name")
		assert.Equal(t, 2.0, s.Tickers[key.NewExchangeAssetPair("mixedcase", asset.Spot, currency.NewBTCUSD())].Last, "store should update the shared ticker")
		assert.Equal(t, map[string]string{"MixedCase": "mixedcase", "MIXEDCASE": "mixedcase"}, s.lowerNames, "store should remember each exchange name's lower case form")
	})

	t.Run("ID allocation failure", func(t *testing.T) {
		t.Parallel()
		_, err := store(newService(nil), &Price{ExchangeName: t.Name(), Pair: currency.NewBTCUSD(), AssetType: asset.Spot}, nil)
		assert.ErrorIs(t, err, common.ErrNilPointer, "store should report an ID allocation failure")
	})
}

func TestGetAssociation(t *testing.T) {
	_, err := service.getAssociations("")
	assert.ErrorIs(t, err, common.ErrExchangeNameNotSet)

	service.mux = nil

	_, err = service.getAssociations("getassociation")
	if err == nil {
		t.Error("error cannot be nil")
	}

	service.mux = cpyMux
}

func TestGetExchangeTickersPublic(t *testing.T) {
	_, err := GetExchangeTickers("")
	assert.ErrorIs(t, err, common.ErrExchangeNameNotSet)
}

func TestGetExchangeTickers(t *testing.T) {
	t.Parallel()
	s := Service{
		Tickers:  make(map[key.ExchangeAssetPair]*Ticker),
		Exchange: make(map[string]uuid.UUID),
	}

	_, err := s.getExchangeTickers("")
	assert.ErrorIs(t, err, common.ErrExchangeNameNotSet)

	_, err = s.getExchangeTickers("test")
	assert.ErrorIs(t, err, errExchangeNotFound)

	s.Tickers[key.NewExchangeAssetPair("test", asset.Spot, currency.NewPair(currency.XBT, currency.DOGE))] = &Ticker{
		Pair:         currency.NewPair(currency.XBT, currency.DOGE),
		ExchangeName: "test",
		AssetType:    asset.Futures,
		OpenInterest: 1337,
	}
	s.Exchange["test"] = uuid.NewV4()

	resp, err := s.getExchangeTickers("test")
	assert.NoError(t, err)
	if len(resp) != 1 {
		t.Fatal("unexpected length")
	}
	assert.Equal(t, 1337.0, resp[0].OpenInterest)
}

func BenchmarkProcessTicker(b *testing.B) {
	s := &Service{
		Tickers:  make(map[key.ExchangeAssetPair]*Ticker),
		Exchange: make(map[string]uuid.UUID),
		mux:      dispatch.GetNewMux(dispatch.NewDispatcher()),
	}
	p := &Price{
		ExchangeName: "Binance",
		Pair:         currency.NewBTCUSDT(),
		AssetType:    asset.Spot,
		Bid:          50000,
		Ask:          50001,
		Last:         50000.5,
		LastUpdated:  time.Unix(1, 0),
	}
	require.NoError(b, s.update(p), "update must create a ticker")
	b.ReportAllocs()
	for b.Loop() {
		if err := validateTicker(p); err != nil {
			b.Fatal(err)
		}
		if err := s.update(p); err != nil {
			b.Fatal(err)
		}
	}
}
