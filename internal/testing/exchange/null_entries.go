package exchange

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
)

// CheckNullEntries checks that a websocket push is handled the same with a null on each side of its entries as without,
// and with a null alone the same as with no entries. A push's entries are those of its outermost list, which must hold
// all of its brackets. The push must relay its entries once, and CheckNullEntries returns what it relays
func CheckNullEntries(tb testing.TB, e exchange.IBotExchange, handle func(push []byte) error, push string) any {
	tb.Helper()
	first, last := strings.Index(push, "[")+1, strings.LastIndex(push, "]")
	require.True(tb, json.Valid([]byte(push[first-1:last+1])), "push must have no brackets outside its outermost list")
	type outcome struct {
		relayed []any
		err     error
	}
	handleEntries := func(entries string) (o outcome) {
		o.err = handle([]byte(push[:first] + entries + push[last:]))
		for c := e.GetBase().Websocket.DataHandler.C; len(c) != 0; {
			data := (<-c).Data
			if depth, ok := data.(*orderbook.Depth); ok { // Every push for a pair relays the same depth, so compare its books
				book, err := depth.Retrieve()
				require.NoError(tb, err, "Retrieve must not error")
				book.InsertedAt = time.Time{}
				data = book
			}
			o.relayed = append(o.relayed, data)
		}
		return o
	}
	exp := handleEntries(push[first:last])
	require.NoError(tb, exp.err, "handle must not error")
	require.Len(tb, exp.relayed, 1, "handle must relay the push once")
	require.NotEmpty(tb, exp.relayed[0], "push must relay its entries")
	assert.Equal(tb, exp, handleEntries("null,"+push[first:last]+",null"), "nulls beside its entries should not change how a push is handled")
	assert.Equal(tb, handleEntries(""), handleEntries("null"), "a push with a null alone should be handled as one with no entries")
	return exp.relayed[0]
}
