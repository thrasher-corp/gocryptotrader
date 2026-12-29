package exchange

import (
	"cmp"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/binance"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	testutils "github.com/thrasher-corp/gocryptotrader/internal/testing/utils"
)

func TestCheckNullEntries(t *testing.T) {
	t.Parallel()

	t.Run("nulls skipped", func(t *testing.T) {
		t.Parallel()
		e := new(binance.Exchange)
		require.NoError(t, Setup(e), "Setup must not error")
		var pushes []string
		relayed := CheckNullEntries(t, e, func(push []byte) error {
			pushes = append(pushes, string(push))
			return e.Websocket.DataHandler.Send(t.Context(), "entries")
		}, `{"data":[[1],[2]],"id":1}`)
		assert.Equal(t, "entries", relayed, "CheckNullEntries should return what the push relays")
		assert.Equal(t, []string{`{"data":[[1],[2]],"id":1}`, `{"data":[null,[1],[2],null],"id":1}`, `{"data":[],"id":1}`, `{"data":[null],"id":1}`}, pushes, "CheckNullEntries should send the push, nulls beside its entries, no entries and a null alone")
	})

	const besideEntries, alone = "nulls beside its entries should not change", "a null alone should be handled as one with no entries"
	refuse := func(refused string) func(context.Context, *binance.Exchange, []byte) error {
		return func(ctx context.Context, e *binance.Exchange, push []byte) error {
			if err := e.Websocket.DataHandler.Send(ctx, "entries"); err != nil || string(push) != refused {
				return err
			}
			return errors.New("refused")
		}
	}
	for _, tc := range []struct {
		name     string
		push     string
		handle   func(ctx context.Context, e *binance.Exchange, push []byte) error
		failures []string
	}{
		{name: "brackets outside its list", push: `{"data":[1],"message":"[live]"}`, handle: refuse(""), failures: []string{"push must have no brackets outside its outermost list"}},
		{name: "push refused", handle: refuse(`[1]`), failures: []string{"handle must not error"}},
		{name: "nulls beside entries refused", handle: refuse(`[null,1,null]`), failures: []string{besideEntries}},
		{name: "null alone refused", handle: refuse(`[null]`), failures: []string{alone}},
		{name: "push not relayed", handle: func(context.Context, *binance.Exchange, []byte) error { return nil }, failures: []string{"handle must relay the push once"}},
		{name: "push relayed twice", handle: func(ctx context.Context, e *binance.Exchange, _ []byte) error {
			return errors.Join(e.Websocket.DataHandler.Send(ctx, "entries"), e.Websocket.DataHandler.Send(ctx, "entries"))
		}, failures: []string{"handle must relay the push once"}},
		{name: "push relayed empty", handle: func(ctx context.Context, e *binance.Exchange, _ []byte) error {
			return e.Websocket.DataHandler.Send(ctx, "")
		}, failures: []string{"push must relay its entries"}},
		{name: "nulls relayed", handle: func(ctx context.Context, e *binance.Exchange, push []byte) error {
			return e.Websocket.DataHandler.Send(ctx, push)
		}, failures: []string{besideEntries, alone}},
		{name: "nulls change the order book", handle: func(ctx context.Context, e *binance.Exchange, push []byte) error {
			return e.Websocket.Orderbook.LoadSnapshot(ctx, &orderbook.Book{Exchange: "TestCheckNullEntries", Pair: currency.NewBTCUSD(), Asset: asset.Spot, Bids: orderbook.Levels{{Price: 1, Amount: float64(len(push))}}, LastUpdated: time.Unix(1, 0)})
		}, failures: []string{besideEntries, alone}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := new(binance.Exchange)
			require.NoError(t, Setup(e), "Setup must not error")
			failures := testutils.RecordFailures(t, func(tb testing.TB) {
				tb.Helper()
				CheckNullEntries(tb, e, func(push []byte) error { return tc.handle(t.Context(), e, push) }, cmp.Or(tc.push, `[1]`))
			})
			require.Len(t, failures, len(tc.failures), "CheckNullEntries must report the expected number of failures")
			for i, failure := range tc.failures {
				assert.Contains(t, failures[i], failure, "CheckNullEntries should report what is wrong")
			}
		})
	}
}
