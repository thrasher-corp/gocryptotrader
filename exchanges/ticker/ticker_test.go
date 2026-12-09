package ticker

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"os"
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

func TestProcessRESTBatch(t *testing.T) {
	t.Parallel()
	exchange := t.Name()
	enabled := currency.NewBTCUSD()
	disabled := currency.NewPair(currency.ETH, currency.USD)
	for _, pair := range []currency.Pair{enabled, disabled} {
		require.NoError(t, ProcessTicker(&Price{ExchangeName: exchange, Pair: pair, AssetType: asset.Spot, Last: 1}), "the initial ticker must be cached")
	}
	pipe, err := SubscribeToExchangeTickers(exchange)
	require.NoError(t, err, "the exchange ticker stream must subscribe")
	t.Cleanup(func() { assert.NoError(t, pipe.Release(), "the ticker stream should be released") })
	batch := []Price{
		{ExchangeName: exchange, Pair: disabled, AssetType: asset.Spot, Last: 2},
		{ExchangeName: exchange, Pair: enabled, AssetType: asset.Spot, Last: 3},
	}

	// A publication to this invalid route fails if the disabled ticker is sent to the dispatcher.
	mapKey := key.NewExchangeAssetPair(strings.ToLower(exchange), asset.Spot, disabled)
	service.mu.Lock()
	service.Tickers[mapKey].Assoc = []uuid.UUID{uuid.Nil()}
	service.mu.Unlock()

	require.NoError(t, ProcessRESTBatch(batch, currency.Pairs{enabled}), "the refresh must succeed without publishing the disabled pair")
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	select {
	case data := <-pipe.Channel():
		published, ok := data.(*Price)
		require.True(t, ok, "the subscriber must receive a ticker")
		assert.Equal(t, enabled, published.Pair, "the stream should receive the enabled pair")
		for _, want := range batch {
			got, err := GetTicker(exchange, want.Pair, asset.Spot)
			require.NoError(t, err, "the batch ticker must be stored by the time a notification arrives")
			assert.Equal(t, want.Last, got.Last, "the cache should reflect the latest value")
		}
	case <-ctx.Done():
		t.Fatal("the enabled ticker must be published before the deadline")
	}
}

func TestProcessRESTBatchInvalidQuotes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		bid  float64
		err  error
	}{
		{name: "locked", bid: 2, err: ErrBidEqualsAsk},
		{name: "crossed", bid: 3, err: errBidGreaterThanAsk},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			exchange := t.Name()
			valid := currency.NewBTCUSD()
			invalid := currency.NewPair(currency.ETH, currency.USD)
			batch := []Price{
				{ExchangeName: exchange, Pair: invalid, AssetType: asset.Spot, Last: 2, Bid: tc.bid, Ask: 2},
				{ExchangeName: exchange, Pair: valid, AssetType: asset.Spot, Last: 3},
			}
			require.NoError(t, ProcessRESTBatch(batch, currency.Pairs{valid}), "a disabled pair's invalid quote must not fail the refresh")
			_, err := GetTicker(exchange, invalid, asset.Spot)
			assert.ErrorIs(t, err, ErrTickerNotFound, "the invalid quote should stay out of the cache")

			batch[1].Last = 4
			assert.ErrorIs(t, ProcessRESTBatch(batch, currency.Pairs{valid, invalid}), tc.err, "an enabled pair's invalid quote should be reported")
			stored, err := GetTicker(exchange, valid, asset.Spot)
			require.NoError(t, err, "the later valid quote must still be cached")
			assert.Equal(t, 4.0, stored.Last, "the cache should reflect the later valid quote")
		})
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

func TestServiceStore(t *testing.T) {
	t.Parallel()
	s := &Service{
		Tickers:  make(map[key.ExchangeAssetPair]*Ticker),
		Exchange: make(map[string]uuid.UUID),
		mux:      dispatch.GetNewMux(nil),
	}
	p := &Price{ExchangeName: t.Name(), Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Last: 100}
	s.mu.Lock()
	ids, err := s.store(p, true)
	s.mu.Unlock()
	require.NoError(t, err, "store must create a ticker")
	assert.Empty(t, ids, "a newly created ticker should not publish")

	p.Last = 200
	s.mu.Lock()
	ids, err = s.store(p, true)
	s.mu.Unlock()
	require.NoError(t, err, "store must update an existing ticker")
	require.Len(t, ids, 2, "an existing ticker must publish to its exchange and pair IDs")
	mapKey := key.NewExchangeAssetPair(strings.ToLower(t.Name()), asset.Spot, p.Pair)
	assert.Equal(t, 200.0, s.Tickers[mapKey].Last, "store should retain the updated price")

	failed := &Service{Tickers: make(map[key.ExchangeAssetPair]*Ticker), Exchange: make(map[string]uuid.UUID)}
	failed.mu.Lock()
	_, err = failed.store(p, true)
	failed.mu.Unlock()
	assert.ErrorIs(t, err, common.ErrNilPointer, "store should report an ID allocation failure")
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
