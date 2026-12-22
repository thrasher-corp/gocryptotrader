package orderbookmanager

import (
	"context"
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/common/key"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/stream"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	gctlog "github.com/thrasher-corp/gocryptotrader/log"
)

var (
	itemArray = [][]orderbook.Level{
		{{Price: 1000, Amount: 1, ID: 1000}},
		{{Price: 2000, Amount: 1, ID: 2000}},
		{{Price: 3000, Amount: 1, ID: 3000}},
		{{Price: 3000, Amount: 2, ID: 4000}},
		{{Price: 4000, Amount: 0, ID: 6000}},
		{{Price: 5000, Amount: 1, ID: 5000}},
	}
	offset = common.Counter{}
)

const exchangeName = "exchangeTest"

// getExclusivePair returns a currency pair with a unique ID for testing as books are centralised and changes will affect other tests
func getExclusivePair() (currency.Pair, error) {
	return currency.NewPairFromStrings(currency.BTC.String(), currency.USDT.String()+strconv.FormatInt(offset.IncrementAndGet(), 10))
}

func createSnapshot(ctx context.Context, pair currency.Pair) (holder *Orderbook, asks, bids orderbook.Levels, err error) {
	asks = orderbook.Levels{{Price: 4000, Amount: 1, ID: 6}}
	bids = orderbook.Levels{{Price: 4000, Amount: 1, ID: 6}}

	book := &orderbook.Book{
		Exchange:          exchangeName,
		Asks:              asks,
		Bids:              bids,
		Asset:             asset.Spot,
		Pair:              pair,
		PriceDuplication:  true,
		LastUpdated:       time.Now(),
		LastUpdateID:      69420,
		ValidateOrderbook: true,
	}

	newBook := make(map[key.PairAsset]*orderbook.Depth)

	relay := stream.NewRelay(10)
	go func() { // reader
		for {
			select {
			case <-ctx.Done():
				return
			case _, ok := <-relay.C:
				if !ok {
					return
				}
			}
		}
	}()
	holder = &Orderbook{
		exchangeName: exchangeName,
		dataHandler:  relay,
		ob:           newBook,
	}
	err = holder.LoadSnapshot(ctx, book)
	return holder, asks, bids, err
}

// BenchmarkUpdatePerformance benchmarks applying orderbook updates directly.
func BenchmarkUpdatePerformance(b *testing.B) {
	cp, err := getExclusivePair()
	require.NoError(b, err, "getExclusivePair must not error")

	obl, asks, bids, err := createSnapshot(b.Context(), cp)
	require.NoError(b, err, "createSnapshot must not error")
	// A relay of its own, as createSnapshot's reader drains the original
	obl.dataHandler = stream.NewRelay(1)

	update := &orderbook.Update{
		Bids:       bids,
		Asks:       asks,
		Pair:       cp,
		UpdateTime: time.Now(),
		Asset:      asset.Spot,
	}

	for b.Loop() {
		randomIndex := rand.IntN(4) //nolint:gosec // no need to import crypto/rand for testing
		update.Asks = itemArray[randomIndex]
		update.Bids = itemArray[randomIndex]
		require.NoError(b, obl.Update(b.Context(), update), "Update must not error")
		if !relayed(obl.dataHandler, 1) {
			b.Fatal("Update must relay the book")
		}
	}
}

func TestUpdatesAppliedImmediately(t *testing.T) {
	t.Parallel()
	cp, err := getExclusivePair()
	require.NoError(t, err)

	holder, _, _, err := createSnapshot(t.Context(), cp)
	require.NoError(t, err)

	for i := range itemArray {
		asks := itemArray[i]
		bids := itemArray[i]
		err = holder.Update(t.Context(), &orderbook.Update{
			Bids:       bids,
			Asks:       asks,
			Pair:       cp,
			UpdateTime: time.Now(),
			Asset:      asset.Spot,
		})
		require.NoError(t, err)
	}

	book := holder.ob[key.PairAsset{Base: cp.Base.Item, Quote: cp.Quote.Item, Asset: asset.Spot}]
	askLen, err := book.GetAskLength()
	require.NoError(t, err)
	assert.Equal(t, 4, askLen)

	bidLen, err := book.GetBidLength()
	require.NoError(t, err)
	assert.Equal(t, 4, bidLen)
}

// TestInsertWithIDs logic test
func TestInsertWithIDs(t *testing.T) {
	t.Parallel()
	cp, err := getExclusivePair()
	require.NoError(t, err)

	holder, _, _, err := createSnapshot(t.Context(), cp)
	require.NoError(t, err)

	for i := range itemArray {
		asks := itemArray[i]
		if asks[0].Amount <= 0 {
			continue
		}
		bids := itemArray[i]
		err = holder.Update(t.Context(), &orderbook.Update{
			Bids:       bids,
			Asks:       asks,
			Pair:       cp,
			UpdateTime: time.Now(),
			Asset:      asset.Spot,
			Action:     orderbook.UpdateOrInsertAction,
		})
		require.NoError(t, err)
	}

	book := holder.ob[key.PairAsset{Base: cp.Base.Item, Quote: cp.Quote.Item, Asset: asset.Spot}]
	askLen, err := book.GetAskLength()
	require.NoError(t, err)
	assert.Equal(t, 6, askLen)

	bidLen, err := book.GetBidLength()
	require.NoError(t, err)
	assert.Equal(t, 6, bidLen)

	err = holder.Update(t.Context(), &orderbook.Update{
		UpdateTime: time.Now(),
		Asset:      asset.Spot,
		Pair:       cp,
	})
	assert.ErrorIs(t, err, orderbook.ErrEmptyUpdate)
}

func TestUpdatesAppliedInArrivalOrder(t *testing.T) {
	t.Parallel()
	cp, err := getExclusivePair()
	require.NoError(t, err, "getExclusivePair must not error")

	holder, _, _, err := createSnapshot(t.Context(), cp)
	require.NoError(t, err, "createSnapshot must not error")

	now := time.Now()
	// The higher ID and later time arrive first, so sorting by either would apply them last.
	for _, update := range []*orderbook.Update{
		{Pair: cp, Asset: asset.Spot, UpdateID: 69422, UpdateTime: now.Add(time.Second), Asks: orderbook.Levels{{Price: 4000, Amount: 3}}},
		{Pair: cp, Asset: asset.Spot, UpdateID: 69421, UpdateTime: now, Asks: orderbook.Levels{{Price: 4000, Amount: 2}}},
	} {
		require.NoError(t, holder.Update(t.Context(), update), "Update must not error")
	}

	book, err := holder.GetOrderbook(cp, asset.Spot)
	require.NoError(t, err, "GetOrderbook must not error")
	require.Len(t, book.Asks, 1, "GetOrderbook must return one ask level")
	assert.Equal(t, 2.0, book.Asks[0].Amount, "Update should apply updates in arrival order")
}

func TestOrderbookLastUpdateID(t *testing.T) {
	t.Parallel()
	cp, err := getExclusivePair()
	require.NoError(t, err)

	holder, _, _, err := createSnapshot(t.Context(), cp)
	require.NoError(t, err)

	assert.Equal(t, 1000., itemArray[0][0].Price)

	// this update invalidates the book
	err = holder.Update(t.Context(), &orderbook.Update{
		Asks:             orderbook.Levels{{Price: 999999}},
		Pair:             cp,
		UpdateID:         -1,
		Asset:            asset.Spot,
		UpdateTime:       time.Now(),
		ExpectedChecksum: 1337,
		GenerateChecksum: func(*orderbook.Book) uint32 { return 1336 },
	})
	require.ErrorIs(t, err, orderbook.ErrOrderbookInvalid)

	cp, err = getExclusivePair()
	require.NoError(t, err)

	holder, _, _, err = createSnapshot(t.Context(), cp)
	require.NoError(t, err)

	for i := range itemArray {
		asks := itemArray[i]
		err = holder.Update(t.Context(), &orderbook.Update{
			Asks:                       asks,
			Pair:                       cp,
			UpdateID:                   int64(i) + 1 + 69420,
			Asset:                      asset.Spot,
			UpdateTime:                 time.Now(),
			SkipOutOfOrderLastUpdateID: true,
			ExpectedChecksum:           1337,
			GenerateChecksum:           func(*orderbook.Book) uint32 { return 1337 },
		})
		require.NoError(t, err)
	}

	// out of order
	err = holder.Update(t.Context(), &orderbook.Update{
		Asks:                       orderbook.Levels{{Price: 999999}},
		Pair:                       cp,
		UpdateID:                   1,
		Asset:                      asset.Spot,
		SkipOutOfOrderLastUpdateID: true,
	})
	require.NoError(t, err, "Out of sequence Update must not error")

	ob, err := holder.GetOrderbook(cp, asset.Spot)
	require.NoError(t, err, "GetOrderbook must not error")
	assert.Equal(t, int64(len(itemArray)+69420), ob.LastUpdateID, "Out of sequence Update should not change LastUpdateID")
}

// TestRunUpdateWithoutSnapshot logic test
func TestRunUpdateWithoutSnapshot(t *testing.T) {
	t.Parallel()
	cp, err := getExclusivePair()
	require.NoError(t, err)

	var holder Orderbook
	asks := []orderbook.Level{{Price: 4000, Amount: 1, ID: 8}}
	bids := []orderbook.Level{{Price: 5999, Amount: 1, ID: 8}, {Price: 4000, Amount: 1, ID: 9}}
	holder.exchangeName = exchangeName
	err = holder.Update(t.Context(), &orderbook.Update{
		Bids:       bids,
		Asks:       asks,
		Pair:       cp,
		UpdateTime: time.Now(),
		Asset:      asset.Spot,
	})
	require.ErrorIs(t, err, orderbook.ErrDepthNotFound)
}

// TestRunUpdateWithoutAnyUpdates logic test
func TestRunUpdateWithoutAnyUpdates(t *testing.T) {
	t.Parallel()
	cp, err := getExclusivePair()
	require.NoError(t, err)

	holder, _, _, err := createSnapshot(t.Context(), cp)
	require.NoError(t, err)

	holder.exchangeName = exchangeName
	err = holder.Update(t.Context(), &orderbook.Update{
		Bids:       orderbook.Levels{},
		Asks:       orderbook.Levels{},
		Pair:       cp,
		UpdateTime: time.Now(),
		Asset:      asset.Spot,
	})
	require.ErrorIs(t, err, orderbook.ErrEmptyUpdate)
}

func TestUpdateDepth(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name          string
		allowEmpty    bool
		updateID      int64
		relayFull     bool
		wantUpdateID  int64
		wantRelayLen  int
		wantErr       error
		wantLastIDErr error
	}{
		{name: "valid", allowEmpty: true, updateID: 69421, wantUpdateID: 69421, wantRelayLen: 1},
		{name: "invalid", wantErr: orderbook.ErrEmptyUpdate, wantLastIDErr: orderbook.ErrOrderbookInvalid},
		{name: "relay full", allowEmpty: true, updateID: 69421, relayFull: true, wantUpdateID: 69421, wantRelayLen: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cp, err := getExclusivePair()
			require.NoError(t, err, "getExclusivePair must not error")
			relay := stream.NewRelay(1)
			obl := &Orderbook{exchangeName: exchangeName, ob: make(map[key.PairAsset]*orderbook.Depth), dataHandler: relay}
			err = obl.LoadSnapshot(t.Context(), &orderbook.Book{
				Exchange:     exchangeName,
				Pair:         cp,
				Asset:        asset.Spot,
				LastUpdated:  time.Now(),
				LastUpdateID: 69420,
			})
			require.NoError(t, err, "LoadSnapshot must not error")
			<-relay.C

			bookKey := key.PairAsset{Base: cp.Base.Item, Quote: cp.Quote.Item, Asset: asset.Spot}
			depth := obl.ob[bookKey]
			require.NotNil(t, depth, "LoadSnapshot must install an orderbook depth")
			delete(obl.ob, bookKey)
			if tc.relayFull {
				require.NoError(t, relay.Send(t.Context(), "full"), "Send must not error while filling the relay")
			}

			err = obl.updateDepth(t.Context(), depth, &orderbook.Update{
				Pair:       cp,
				Asset:      asset.Spot,
				AllowEmpty: tc.allowEmpty,
				UpdateID:   tc.updateID,
				UpdateTime: time.Now(),
			})
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr, "updateDepth must return the expected error")
			} else {
				require.NoError(t, err, "updateDepth must not error")
			}

			lastUpdateID, err := depth.LastUpdateID()
			if tc.wantLastIDErr != nil {
				require.ErrorIs(t, err, tc.wantLastIDErr, "LastUpdateID must return the expected depth error")
			} else {
				require.NoError(t, err, "LastUpdateID must not error")
				assert.Equal(t, tc.wantUpdateID, lastUpdateID, "updateDepth should leave the expected update ID")
			}
			assert.Len(t, relay.C, tc.wantRelayLen, "updateDepth should leave the expected relayed-update count")
		})
	}
}

func TestRelayContext(t *testing.T) {
	type contextKey string
	const ctxKey contextKey = "orderbook-manager-test"
	common.RegisterContextKey(ctxKey)
	ctx := context.WithValue(t.Context(), ctxKey, "value")
	pair, err := getExclusivePair()
	require.NoError(t, err, "getExclusivePair must not error")
	relay := stream.NewRelay(2)
	manager := &Orderbook{exchangeName: exchangeName, ob: make(map[key.PairAsset]*orderbook.Depth), dataHandler: relay}

	err = manager.LoadSnapshot(ctx, &orderbook.Book{
		Exchange:    exchangeName,
		Pair:        pair,
		Asset:       asset.Spot,
		LastUpdated: time.Now(),
	})
	require.NoError(t, err, "LoadSnapshot must not error")
	snapshotPayload := <-relay.C
	assert.Equal(t, "value", snapshotPayload.Ctx[ctxKey], "LoadSnapshot should relay the caller context")

	err = manager.Update(ctx, &orderbook.Update{
		Pair:       pair,
		Asset:      asset.Spot,
		AllowEmpty: true,
		UpdateTime: time.Now(),
	})
	require.NoError(t, err, "Update must not error")
	updatePayload := <-relay.C
	assert.Equal(t, "value", updatePayload.Ctx[ctxKey], "Update should relay the caller context")
}

// TestRunSnapshotWithNoData logic test
func TestRunSnapshotWithNoData(t *testing.T) {
	t.Parallel()
	cp, err := getExclusivePair()
	require.NoError(t, err)

	var obl Orderbook
	obl.ob = make(map[key.PairAsset]*orderbook.Depth)
	obl.dataHandler = stream.NewRelay(1)
	var snapShot1 orderbook.Book
	snapShot1.Asset = asset.Spot
	snapShot1.Pair = cp
	snapShot1.Exchange = "test"
	obl.exchangeName = "test"
	snapShot1.LastUpdated = time.Now()
	require.NoError(t, obl.LoadSnapshot(t.Context(), &snapShot1))
}

// TestLoadSnapshot logic test
func TestLoadSnapshot(t *testing.T) {
	t.Parallel()
	cp, err := getExclusivePair()
	require.NoError(t, err)

	var obl Orderbook
	obl.dataHandler = stream.NewRelay(100)
	obl.ob = make(map[key.PairAsset]*orderbook.Depth)

	err = obl.LoadSnapshot(t.Context(), &orderbook.Book{Asks: orderbook.Levels{{Amount: 1}}, ValidateOrderbook: true})
	require.ErrorIs(t, err, orderbook.ErrPriceZero)

	err = obl.LoadSnapshot(t.Context(), &orderbook.Book{Asks: orderbook.Levels{{Amount: 1}}})
	require.ErrorIs(t, err, common.ErrExchangeNameNotSet)

	err = obl.LoadSnapshot(t.Context(), &orderbook.Book{Asks: orderbook.Levels{{Amount: 1}}, Exchange: "test", Pair: cp, Asset: asset.Spot})
	require.ErrorIs(t, err, orderbook.ErrLastUpdatedNotSet)

	var snapShot1 orderbook.Book
	snapShot1.Exchange = "SnapshotWithOverride"
	asks := []orderbook.Level{{Price: 4000, Amount: 1, ID: 8}}
	bids := []orderbook.Level{{Price: 4000, Amount: 1, ID: 9}}
	snapShot1.Asks = asks
	snapShot1.Bids = bids
	snapShot1.Asset = asset.Spot
	snapShot1.Pair = cp
	snapShot1.LastUpdated = time.Now()
	require.NoError(t, obl.LoadSnapshot(t.Context(), &snapShot1))
	bookKey := key.PairAsset{Base: cp.Base.Item, Quote: cp.Quote.Item, Asset: asset.Spot}
	existingDepth := obl.ob[bookKey]
	require.NotNil(t, existingDepth, "LoadSnapshot must install an orderbook depth")
	snapShot1.LastUpdateID = 1
	snapShot1.LastUpdated = time.Now()
	require.NoError(t, obl.LoadSnapshot(t.Context(), &snapShot1), "LoadSnapshot must not error for an existing depth")
	assert.Same(t, existingDepth, obl.ob[bookKey], "LoadSnapshot should reuse an existing depth")

	obl.dataHandler = stream.NewRelay(1)
	require.NoError(t, obl.dataHandler.Send(t.Context(), "full"), "Send must not error while filling the relay")
	snapShot1.LastUpdateID = 2
	snapShot1.LastUpdated = time.Now()
	require.NoError(t, obl.LoadSnapshot(t.Context(), &snapShot1), "LoadSnapshot must not error when the relay is full")
	lastUpdateID, err := existingDepth.LastUpdateID()
	require.NoError(t, err, "LastUpdateID must not error after a snapshot the relay could not take")
	assert.Equal(t, int64(2), lastUpdateID, "LoadSnapshot should load the snapshot when the relay is full")
}

// logLine is a line the global logger was given, with its level's header
type logLine struct {
	header, message string
}

// captureLogs sets the global logger up with its default headers and hands every line it is given to the returned
// function, which returns and forgets the lines given so far, until the test ends. The logger and its hook are
// process-wide, so a caller must not run in parallel
func captureLogs(t *testing.T) func() []logLine {
	t.Helper()
	var mu sync.Mutex
	var logged []logLine
	require.NoError(t, gctlog.SetGlobalLogConfig(gctlog.GenDefaultSettings()), "SetGlobalLogConfig must not error")
	require.NoError(t, gctlog.SetupGlobalLogger(t.Name(), false), "SetupGlobalLogger must not error")
	gctlog.SetCustomLogHook(func(header, _ string, a ...any) bool {
		mu.Lock()
		logged = append(logged, logLine{header: header, message: fmt.Sprint(a...)})
		mu.Unlock()
		return true
	})
	t.Cleanup(func() {
		gctlog.SetCustomLogHook(nil)
		assert.NoError(t, gctlog.SetGlobalLogConfig(&gctlog.Config{}), "SetGlobalLogConfig should not error")
	})
	return func() []logLine {
		mu.Lock()
		defer mu.Unlock()
		lines := logged
		logged = nil
		return lines
	}
}

func TestRelay(t *testing.T) {
	// Not parallel: the log hook and log config are process-wide
	logged := captureLogs(t)
	errorHeader := gctlog.GenDefaultSettings().AdvancedSettings.Headers.Error
	// A synchronisation another test started may still be logging, so only lines naming this test's exchange count
	relayLogged := func() (lines []logLine) {
		for _, line := range logged() {
			if strings.Contains(line.message, "TestRelay") {
				lines = append(lines, line)
			}
		}
		return lines
	}
	for _, a := range []asset.Item{asset.Spot, asset.Margin} {
		cp, err := getExclusivePair()
		require.NoError(t, err, "getExclusivePair must not error")
		depth, err := orderbook.DeployDepth("TestRelay", cp, a)
		require.NoError(t, err, "DeployDepth must not error")
		for _, verbose := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s book, verbose %v", a, verbose), func(t *testing.T) {
				obl := &Orderbook{exchangeName: "TestRelay", dataHandler: stream.NewRelay(1), verbose: verbose}
				logged()
				obl.relay(t.Context(), depth)
				require.Len(t, obl.dataHandler.C, 1, "relay must send the depth to an empty relay")
				payload := <-obl.dataHandler.C
				assert.Same(t, depth, payload.Data, "relay should send the depth")
				assert.Empty(t, relayLogged(), "relay should not log a book it sends")

				require.NoError(t, obl.dataHandler.Send(t.Context(), "full"), "Send must not error while filling the relay")
				refusal := obl.dataHandler.Send(t.Context(), depth)
				require.Error(t, refusal, "Send must error once the relay is full")
				obl.relay(t.Context(), depth)
				require.Len(t, obl.dataHandler.C, 1, "relay must leave a full relay as it was")
				payload = <-obl.dataHandler.C
				assert.Equal(t, "full", payload.Data, "relay should not replace what a full relay holds")
				exp := []logLine{{
					header:  errorHeader,
					message: fmt.Sprintf("TestRelay websocket orderbook manager: failed to relay orderbook for %s %s: %s", cp, a, refusal),
				}}
				assert.Equal(t, exp, relayLogged(), "relay should log the book a full relay drops once, at ERROR, naming its pair and asset")
			})
		}
	}
}

func TestLoadSnapshotConcurrentDepthStability(t *testing.T) {
	t.Parallel()

	cp, err := getExclusivePair()
	require.NoError(t, err, "getExclusivePair must not error")

	const snapshotCount = 16
	obl := Orderbook{
		dataHandler:  stream.NewRelay(snapshotCount),
		exchangeName: exchangeName,
		ob:           make(map[key.PairAsset]*orderbook.Depth),
	}
	bookKey := key.PairAsset{Base: cp.Base.Item, Quote: cp.Quote.Item, Asset: asset.Spot}
	start := make(chan struct{})
	errs := make([]error, snapshotCount)
	depths := make([]*orderbook.Depth, snapshotCount)
	var wg sync.WaitGroup
	for i := range snapshotCount {
		wg.Go(func() {
			<-start
			errs[i] = obl.LoadSnapshot(t.Context(), &orderbook.Book{
				Exchange:     exchangeName,
				Pair:         cp,
				Asset:        asset.Spot,
				LastUpdated:  time.Unix(int64(i+1), 0),
				LastUpdateID: int64(i + 1),
			})
			obl.m.RLock()
			depths[i] = obl.ob[bookKey]
			obl.m.RUnlock()
		})
	}
	close(start)
	wg.Wait()

	require.NotNil(t, depths[0], "LoadSnapshot must retain an orderbook depth")
	for i := range snapshotCount {
		require.NoErrorf(t, errs[i], "LoadSnapshot must not error for concurrent snapshot %d", i)
		assert.Samef(t, depths[0], depths[i], "LoadSnapshot should retain one depth for concurrent snapshot %d", i)
	}
	require.Len(t, obl.ob, 1, "LoadSnapshot must retain one orderbook entry")
}

// TestInsertingSnapShots logic test
func TestInsertingSnapShots(t *testing.T) {
	t.Parallel()
	cp, err := getExclusivePair()
	require.NoError(t, err)

	var holder Orderbook
	holder.dataHandler = stream.NewRelay(100)
	holder.ob = make(map[key.PairAsset]*orderbook.Depth)
	var snapShot1 orderbook.Book
	snapShot1.Exchange = "WSORDERBOOKTEST1"
	asks := []orderbook.Level{
		{Price: 6000, Amount: 1, ID: 1},
		{Price: 6001, Amount: 0.5, ID: 2},
		{Price: 6002, Amount: 2, ID: 3},
		{Price: 6003, Amount: 3, ID: 4},
		{Price: 6004, Amount: 5, ID: 5},
		{Price: 6005, Amount: 2, ID: 6},
		{Price: 6006, Amount: 1.5, ID: 7},
		{Price: 6007, Amount: 0.5, ID: 8},
		{Price: 6008, Amount: 23, ID: 9},
		{Price: 6009, Amount: 9, ID: 10},
		{Price: 6010, Amount: 7, ID: 11},
	}

	bids := []orderbook.Level{
		{Price: 5999, Amount: 1, ID: 12},
		{Price: 5998, Amount: 0.5, ID: 13},
		{Price: 5997, Amount: 2, ID: 14},
		{Price: 5996, Amount: 3, ID: 15},
		{Price: 5995, Amount: 5, ID: 16},
		{Price: 5994, Amount: 2, ID: 17},
		{Price: 5993, Amount: 1.5, ID: 18},
		{Price: 5992, Amount: 0.5, ID: 19},
		{Price: 5991, Amount: 23, ID: 20},
		{Price: 5990, Amount: 9, ID: 21},
		{Price: 5989, Amount: 7, ID: 22},
	}

	snapShot1.Asks = asks
	snapShot1.Bids = bids
	snapShot1.Asset = asset.Spot
	snapShot1.Pair = cp
	snapShot1.LastUpdated = time.Now()
	require.NoError(t, holder.LoadSnapshot(t.Context(), &snapShot1))

	var snapShot2 orderbook.Book
	snapShot2.Exchange = "WSORDERBOOKTEST2"
	asks = []orderbook.Level{
		{Price: 51, Amount: 1, ID: 1},
		{Price: 52, Amount: 0.5, ID: 2},
		{Price: 53, Amount: 2, ID: 3},
		{Price: 54, Amount: 3, ID: 4},
		{Price: 55, Amount: 5, ID: 5},
		{Price: 56, Amount: 2, ID: 6},
		{Price: 57, Amount: 1.5, ID: 7},
		{Price: 58, Amount: 0.5, ID: 8},
		{Price: 59, Amount: 23, ID: 9},
		{Price: 50, Amount: 9, ID: 10},
		{Price: 60, Amount: 7, ID: 11},
	}

	bids = []orderbook.Level{
		{Price: 49, Amount: 1, ID: 12},
		{Price: 48, Amount: 0.5, ID: 13},
		{Price: 47, Amount: 2, ID: 14},
		{Price: 46, Amount: 3, ID: 15},
		{Price: 45, Amount: 5, ID: 16},
		{Price: 44, Amount: 2, ID: 17},
		{Price: 43, Amount: 1.5, ID: 18},
		{Price: 42, Amount: 0.5, ID: 19},
		{Price: 41, Amount: 23, ID: 20},
		{Price: 40, Amount: 9, ID: 21},
		{Price: 39, Amount: 7, ID: 22},
	}

	snapShot2.Asks = asks
	snapShot2.Asks.SortAsks()
	snapShot2.Bids = bids
	snapShot2.Bids.SortBids()
	snapShot2.Asset = asset.Spot
	snapShot2.Pair, err = getExclusivePair()
	require.NoError(t, err)

	snapShot2.LastUpdated = time.Now()
	require.NoError(t, holder.LoadSnapshot(t.Context(), &snapShot2))

	var snapShot3 orderbook.Book
	snapShot3.Exchange = "WSORDERBOOKTEST3"
	asks = []orderbook.Level{
		{Price: 511, Amount: 1, ID: 1},
		{Price: 52, Amount: 0.5, ID: 2},
		{Price: 53, Amount: 2, ID: 3},
		{Price: 54, Amount: 3, ID: 4},
		{Price: 55, Amount: 5, ID: 5},
		{Price: 56, Amount: 2, ID: 6},
		{Price: 57, Amount: 1.5, ID: 7},
		{Price: 58, Amount: 0.5, ID: 8},
		{Price: 59, Amount: 23, ID: 9},
		{Price: 50, Amount: 9, ID: 10},
		{Price: 60, Amount: 7, ID: 11},
	}

	bids = []orderbook.Level{
		{Price: 49, Amount: 1, ID: 12},
		{Price: 48, Amount: 0.5, ID: 13},
		{Price: 47, Amount: 2, ID: 14},
		{Price: 46, Amount: 3, ID: 15},
		{Price: 45, Amount: 5, ID: 16},
		{Price: 44, Amount: 2, ID: 17},
		{Price: 43, Amount: 1.5, ID: 18},
		{Price: 42, Amount: 0.5, ID: 19},
		{Price: 41, Amount: 23, ID: 20},
		{Price: 40, Amount: 9, ID: 21},
		{Price: 39, Amount: 7, ID: 22},
	}

	snapShot3.Asks = asks
	snapShot3.Asks.SortAsks()
	snapShot3.Bids = bids
	snapShot3.Bids.SortBids()
	snapShot3.Asset = asset.Futures
	snapShot3.Pair, err = getExclusivePair()
	require.NoError(t, err)

	snapShot3.LastUpdated = time.Now()
	require.NoError(t, holder.LoadSnapshot(t.Context(), &snapShot3))

	ob, err := holder.GetOrderbook(snapShot1.Pair, snapShot1.Asset)
	require.NoError(t, err)
	assert.Equal(t, snapShot1.Asks[0], ob.Asks[0])

	ob, err = holder.GetOrderbook(snapShot2.Pair, snapShot2.Asset)
	require.NoError(t, err)
	assert.Equal(t, snapShot2.Asks[0], ob.Asks[0])

	ob, err = holder.GetOrderbook(snapShot3.Pair, snapShot3.Asset)
	require.NoError(t, err)
	assert.Equal(t, snapShot3.Asks[0], ob.Asks[0])
}

func TestGetOrderbook(t *testing.T) {
	t.Parallel()
	cp, err := getExclusivePair()
	require.NoError(t, err)

	holder, _, _, err := createSnapshot(t.Context(), cp)
	require.NoError(t, err)

	_, err = holder.GetOrderbook(currency.EMPTYPAIR, asset.Spot)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)

	_, err = holder.GetOrderbook(cp, 0)
	require.ErrorIs(t, err, asset.ErrInvalidAsset)

	_, err = holder.GetOrderbook(cp, asset.Futures)
	require.ErrorIs(t, err, orderbook.ErrDepthNotFound)

	ob, err := holder.GetOrderbook(cp, asset.Spot)
	require.NoError(t, err)

	managedBook := holder.ob[key.PairAsset{Base: cp.Base.Item, Quote: cp.Quote.Item, Asset: asset.Spot}]
	b, err := managedBook.Retrieve()
	require.NoError(t, err)

	askLen, err := managedBook.GetAskLength()
	require.NoError(t, err)

	bidLen, err := managedBook.GetBidLength()
	require.NoError(t, err)

	assert.Equal(t, askLen, len(ob.Asks), "ask length mismatch")
	assert.Equal(t, bidLen, len(ob.Bids), "bid length mismatch")
	assert.Equal(t, b.Asset, ob.Asset, "asset mismatch")
	assert.Equal(t, b.Exchange, ob.Exchange, "exchange name mismatch")
	assert.Equal(t, b.LastUpdateID, ob.LastUpdateID, "last update ID mismatch")
	assert.Equal(t, b.PriceDuplication, ob.PriceDuplication, "price duplication mismatch")
	assert.Equal(t, b.Pair, ob.Pair, "pair mismatch")
}

func TestLastUpdateID(t *testing.T) {
	t.Parallel()
	cp, err := getExclusivePair()
	require.NoError(t, err)

	holder, _, _, err := createSnapshot(t.Context(), cp)
	require.NoError(t, err)

	_, err = holder.LastUpdateID(currency.EMPTYPAIR, asset.Spot)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)

	_, err = holder.LastUpdateID(cp, 0)
	require.ErrorIs(t, err, asset.ErrInvalidAsset)

	_, err = holder.LastUpdateID(cp, asset.FutureCombo)
	require.ErrorIs(t, err, orderbook.ErrDepthNotFound)

	ob, err := holder.LastUpdateID(cp, asset.Spot)
	require.NoError(t, err)
	require.Equal(t, int64(69420), ob)
}

func TestSetup(t *testing.T) {
	t.Parallel()
	w := Orderbook{}
	err := w.Setup("", nil, false)
	require.ErrorIs(t, err, common.ErrNilPointer)

	err = w.Setup("test", stream.NewRelay(1), true)
	require.NoError(t, err)

	require.Equal(t, "test", w.exchangeName)
	require.True(t, w.verbose)
}

func TestInvalidateOrderbook(t *testing.T) {
	t.Parallel()
	cp, err := getExclusivePair()
	require.NoError(t, err)

	w := &Orderbook{}
	err = w.Setup("test", stream.NewRelay(2), false)
	require.NoError(t, err)

	var snapShot1 orderbook.Book
	snapShot1.Exchange = "Snapshot"
	asks := []orderbook.Level{{Price: 4000, Amount: 1, ID: 8}}
	bids := []orderbook.Level{{Price: 4000, Amount: 1, ID: 9}}
	snapShot1.Asks = asks
	snapShot1.Bids = bids
	snapShot1.Asset = asset.Spot
	snapShot1.Pair = cp
	snapShot1.LastUpdated = time.Now()

	err = w.InvalidateOrderbook(cp, asset.Spot)
	if err == nil {
		t.Fatal("book not loaded error cannot be nil")
	}

	_, err = w.GetOrderbook(cp, asset.Spot)
	require.ErrorIs(t, err, orderbook.ErrDepthNotFound)

	require.NoError(t, w.LoadSnapshot(t.Context(), &snapShot1))
	require.NoError(t, w.InvalidateOrderbook(cp, asset.Spot))

	_, err = w.GetOrderbook(cp, asset.Spot)
	require.ErrorIs(t, err, errOrderbookInvalidated)
}

func TestOrderbookPublishedUpdateID(t *testing.T) {
	t.Parallel()
	o := &Orderbook{}
	require.NoError(t, o.Setup(uniqueTestExchange(t), stream.NewRelay(1), false), "Setup must not error")
	pair := currency.NewBTCUSDT()
	_, err := o.publishedUpdateID(pair, asset.Spot)
	assert.ErrorIs(t, err, orderbook.ErrOrderbookNotFound, "publishedUpdateID should error before any book is published")

	book := &orderbook.Book{
		Exchange:     o.exchangeName,
		Pair:         pair,
		Asset:        asset.Spot,
		Bids:         orderbook.Levels{{Price: 1, Amount: 1}},
		Asks:         orderbook.Levels{{Price: 2, Amount: 1}},
		LastUpdated:  time.Now(),
		LastUpdateID: 1336,
	}
	require.NoError(t, book.Process(), "Process must not error")
	_, err = o.LastUpdateID(pair, asset.Spot)
	require.ErrorIs(t, err, orderbook.ErrDepthNotFound, "LastUpdateID must not find a book the manager did not load")
	lastUpdateID, err := o.publishedUpdateID(pair, asset.Spot)
	require.NoError(t, err, "publishedUpdateID must not error for a book published outside the manager")
	assert.Equal(t, int64(1336), lastUpdateID, "publishedUpdateID should return the published book's update ID")

	depth, err := orderbook.GetDepth(o.exchangeName, pair, asset.Spot)
	require.NoError(t, err, "GetDepth must not error")
	require.ErrorIs(t, depth.Invalidate(errOrderbookInvalidated), orderbook.ErrOrderbookInvalid, "Invalidate must invalidate the book")
	_, err = o.publishedUpdateID(pair, asset.Spot)
	assert.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "publishedUpdateID should error for an invalid book")
}

func TestInvalidateWebsocketOrderbooks(t *testing.T) {
	t.Parallel()
	streamed, err := getExclusivePair()
	require.NoError(t, err, "getExclusivePair must not error")
	replaced, err := getExclusivePair()
	require.NoError(t, err, "getExclusivePair must not error")
	o := &Orderbook{}
	require.NoError(t, o.Setup(exchangeName, stream.NewRelay(4), false), "Setup must not error")
	for _, p := range []currency.Pair{streamed, replaced} {
		require.NoError(t, o.LoadSnapshot(t.Context(), &orderbook.Book{Exchange: exchangeName, Pair: p, Asset: asset.Spot, Bids: orderbook.Levels{{Price: 1, Amount: 1}}, LastUpdated: time.Now()}), "LoadSnapshot must not error")
	}
	require.NoError(t, (&orderbook.Book{Exchange: exchangeName, Pair: replaced, Asset: asset.Spot, Bids: orderbook.Levels{{Price: 2, Amount: 1}}, LastUpdated: time.Now()}).Process(), "Process must store the REST snapshot")
	o.InvalidateWebsocketOrderbooks()
	_, err = o.GetOrderbook(streamed, asset.Spot)
	assert.ErrorIs(t, err, errWebsocketShutdown, "InvalidateWebsocketOrderbooks should invalidate a book the websocket loaded")
	got, err := o.GetOrderbook(replaced, asset.Spot)
	require.NoError(t, err, "InvalidateWebsocketOrderbooks must leave a REST snapshot valid")
	assert.Equal(t, orderbook.Levels{{Price: 2, Amount: 1}}, got.Bids, "InvalidateWebsocketOrderbooks should leave the REST snapshot's bids")
}
