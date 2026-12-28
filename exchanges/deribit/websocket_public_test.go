package deribit

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/database"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	"github.com/thrasher-corp/gocryptotrader/exchanges/trade"
	"github.com/thrasher-corp/gocryptotrader/types"
)

func TestWebsocketHandleOrderbook(t *testing.T) { //nolint:tparallel // Its limits can run out beside other tests, so only its cases run in parallel
	ex := newTestExchange(t)
	perp := currency.NewPairWithDelimiter("BTC", "PERPETUAL", currency.DashDelimiter)
	const channel = "book.BTC-PERPETUAL.100ms"

	// Trimmed from a live snapshot, then a change following it
	require.NoError(t, ex.wsHandleOrderbook(t.Context(), nil, channel, notification(channel, `{"timestamp":1792107433616,"type":"snapshot","change_id":178645851489,"instrument_name":"BTC-PERPETUAL","bids":[["new",82141.0,66900.0],["new",82140.5,10.0]],"asks":[["new",82141.5,59940.0],["new",82142.0,10.0]]}`)), "wsHandleOrderbook must not error for a snapshot")
	require.NoError(t, ex.wsHandleOrderbook(t.Context(), nil, channel, notification(channel, `{"timestamp":1792107433716,"type":"change","prev_change_id":178645851489,"change_id":178645851490,"instrument_name":"BTC-PERPETUAL","bids":[["delete",82140.5,0.0]],"asks":[["change",82141.5,50000.0],["new",82143.0,1000.0]]}`)), "wsHandleOrderbook must not error for a change following the snapshot")
	book, err := ex.Websocket.Orderbook.GetOrderbook(perp, asset.Futures)
	require.NoError(t, err, "GetOrderbook must not error")
	assert.Equal(t, orderbook.Levels{{Price: 82141, Amount: 66900}}, book.Bids, "wsHandleOrderbook should remove a deleted bid")
	assert.Equal(t, orderbook.Levels{{Price: 82141.5, Amount: 50000}, {Price: 82142, Amount: 10}, {Price: 82143, Amount: 1000}}, book.Asks, "wsHandleOrderbook should change and add asks")
	assert.Equal(t, int64(178645851490), book.LastUpdateID, "wsHandleOrderbook should record the change ID")
	assert.Equal(t, time.UnixMilli(1792107433716), book.LastUpdated, "wsHandleOrderbook should record the change time")
	assert.Equal(t, ex.Name, book.Exchange, "wsHandleOrderbook should load the book under the exchange's name")

	// A change with neither side moved still advances the change ID the next one follows
	require.NoError(t, ex.wsHandleOrderbook(t.Context(), nil, channel, notification(channel, `{"timestamp":1792107433816,"type":"change","prev_change_id":178645851490,"change_id":178645851491,"instrument_name":"BTC-PERPETUAL","bids":[],"asks":[]}`)), "wsHandleOrderbook must not error for an empty change")
	lastChangeID, err := ex.Websocket.Orderbook.LastUpdateID(perp, asset.Futures)
	require.NoError(t, err, "LastUpdateID must not error")
	assert.Equal(t, int64(178645851491), lastChangeID, "an empty change should advance the change ID")

	err = ex.wsHandleOrderbook(t.Context(), nil, channel, notification(channel, `{"timestamp":1792107433916,"type":"change","prev_change_id":178645851000,"change_id":178645851492,"instrument_name":"BTC-PERPETUAL","bids":[["new",82140.0,5.0]],"asks":[]}`))
	require.ErrorIs(t, err, errOrderbookOutOfSequence, "wsHandleOrderbook must reject a change that does not follow the last one applied")
	assert.ErrorContains(t, err, "BTC-PERPETUAL change 178645851492 follows 178645851000, not the last applied 178645851491", "wsHandleOrderbook should name the change it rejects")
	_, err = ex.Websocket.Orderbook.GetOrderbook(perp, asset.Futures)
	assert.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "wsHandleOrderbook should invalidate a book that missed a change")

	// A new snapshot recovers the book
	require.NoError(t, ex.wsHandleOrderbook(t.Context(), nil, channel, notification(channel, `{"timestamp":1792107434016,"type":"snapshot","change_id":178645851600,"instrument_name":"BTC-PERPETUAL","bids":[["new",82141.0,1.0]],"asks":[["new",82141.5,2.0]]}`)), "wsHandleOrderbook must not error for a new snapshot")
	book, err = ex.Websocket.Orderbook.GetOrderbook(perp, asset.Futures)
	require.NoError(t, err, "GetOrderbook must not error after a new snapshot")
	assert.Equal(t, int64(178645851600), book.LastUpdateID, "a new snapshot should replace the invalid book")

	// Run serially, as other's book below replaces ex's, both stored under the test's name
	t.Run("a change following one it missed", func(t *testing.T) {
		err := ex.wsHandleOrderbook(t.Context(), nil, channel, notification(channel, `{"timestamp":1792107434116,"type":"change","prev_change_id":178645851601,"change_id":178645851602,"instrument_name":"BTC-PERPETUAL","bids":[["new",82140.0,5.0]],"asks":[]}`))
		require.ErrorIs(t, err, errOrderbookOutOfSequence, "wsHandleOrderbook must reject a change following one it missed")
		assert.ErrorContains(t, err, "BTC-PERPETUAL change 178645851602 follows 178645851601, not the last applied 178645851600", "wsHandleOrderbook should name the change it rejects")
		_, err = ex.Websocket.Orderbook.GetOrderbook(perp, asset.Futures)
		assert.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "wsHandleOrderbook should invalidate a book that missed a change")
	})

	other := newTestExchange(t)
	err = other.wsHandleOrderbook(t.Context(), nil, "book.ETH-PERPETUAL.100ms", notification("book.ETH-PERPETUAL.100ms", `{"timestamp":1792107433716,"type":"change","prev_change_id":1,"change_id":2,"instrument_name":"ETH-PERPETUAL","bids":[["new",2500.0,1.0]],"asks":[]}`))
	require.ErrorIs(t, err, orderbook.ErrDepthNotFound, "wsHandleOrderbook must reject a change before any snapshot")
	assert.Equal(t, 1, strings.Count(err.Error(), orderbook.ErrDepthNotFound.Error()), "wsHandleOrderbook should report a missing book once, though it cannot be invalidated either")

	for _, bookType := range []string{"", "bogus", "Snapshot"} {
		t.Run("notification type "+subtestName(bookType), func(t *testing.T) {
			t.Parallel()
			err := newTestExchange(t).wsHandleOrderbook(t.Context(), nil, channel, notification(channel, `{"type":"`+bookType+`","instrument_name":"BTC-PERPETUAL","bids":[],"asks":[]}`))
			assert.ErrorIsf(t, err, errMalformedNotification, "wsHandleOrderbook should reject the unknown notification type %q", bookType)
		})
	}
	err = other.wsHandleOrderbook(t.Context(), nil, channel, notification(channel, `{"type":"snapshot","instrument_name":"BTC","bids":[],"asks":[]}`))
	assert.ErrorIs(t, err, errUnsupportedInstrumentFormat, "wsHandleOrderbook should reject an instrument it cannot resolve")
	err = other.wsHandleOrderbook(t.Context(), nil, channel, notification(channel, `{"type":"snapshot","instrument_name":"BTC-PERPETUAL","bids":[["new",1]],"asks":[]}`))
	assert.ErrorIs(t, err, errMalformedNotification, "wsHandleOrderbook should reject a malformed level")

	// Trimmed from a live grouped book, which every notification sends whole
	const grouped = "book.BTC-PERPETUAL.none.10.100ms"
	require.NoError(t, other.wsHandleOrderbook(t.Context(), nil, grouped, notification(grouped, `{"timestamp":1792107433899,"change_id":178645851772,"instrument_name":"BTC-PERPETUAL","bids":[[82141.0,66900.0],[82140.5,10.0]],"asks":[[82141.5,59940.0],[82142.0,10.0]]}`)), "wsHandleOrderbook must not error for a grouped book")
	book, err = other.Websocket.Orderbook.GetOrderbook(perp, asset.Futures)
	require.NoError(t, err, "GetOrderbook must not error for a grouped book")
	assert.Equal(t, orderbook.Levels{{Price: 82141, Amount: 66900}, {Price: 82140.5, Amount: 10}}, book.Bids, "wsHandleOrderbook should load a grouped book's bids")
	assert.Equal(t, orderbook.Levels{{Price: 82141.5, Amount: 59940}, {Price: 82142, Amount: 10}}, book.Asks, "wsHandleOrderbook should load a grouped book's asks")
	assert.Equal(t, int64(178645851772), book.LastUpdateID, "wsHandleOrderbook should record a grouped book's change ID")
	assert.Equal(t, time.UnixMilli(1792107433899), book.LastUpdated, "wsHandleOrderbook should record a grouped book's time")
	assert.Equal(t, other.Name, book.Exchange, "wsHandleOrderbook should load a grouped book under the exchange's name")
	err = other.wsHandleOrderbook(t.Context(), nil, grouped, notification(grouped, `{"instrument_name":"BTC","bids":[],"asks":[]}`))
	assert.ErrorIs(t, err, errUnsupportedInstrumentFormat, "wsHandleOrderbook should reject a grouped book's unresolved instrument")
	err = other.wsHandleOrderbook(t.Context(), nil, grouped, notification(grouped, `{"instrument_name":"BTC-PERPETUAL","bids":[[1]],"asks":[]}`))
	assert.ErrorIs(t, err, errMalformedNotification, "wsHandleOrderbook should reject a grouped book's malformed level")

	// The cases below run serially and in order on other, as each notification lands on the books the ones before it
	// left: the change applies to the snapshot before it, and each grouped book replaces the one before it.
	//
	// Trimmed from a live spot snapshot holding levels without an amount, then a change taking levels to no amount
	const spot = "book.ETH_USDC.100ms"
	ethUSDC := currency.NewPairWithDelimiter("ETH", "USDC", currency.UnderscoreDelimiter)
	t.Run("spot snapshot holding levels without an amount", func(t *testing.T) {
		require.NoError(t, other.wsHandleOrderbook(t.Context(), nil, spot, notification(spot, `{"timestamp":1793798720557,"type":"snapshot","change_id":10208598898,"instrument_name":"ETH_USDC","bids":[["new",2316.65,1.575089],["new",2316.6,3.695052],["new",2316.48,0.000306],["new",2308.83,0.0],["new",2308.74,0.0],["new",2308.72,0.081381]],"asks":[["new",2316.66,3.88491],["new",2316.83,0.865233],["new",2319.77,0.0],["new",2319.82,0.25],["new",2344.2,0.0],["new",2344.58,0.016901]]}`)), "wsHandleOrderbook must load a snapshot holding levels without an amount")
		book, err := other.Websocket.Orderbook.GetOrderbook(ethUSDC, asset.Spot)
		require.NoError(t, err, "GetOrderbook must not error for a snapshot holding levels without an amount")
		assert.Equal(t, orderbook.Levels{{Price: 2316.65, Amount: 1.575089}, {Price: 2316.6, Amount: 3.695052}, {Price: 2316.48, Amount: 0.000306}, {Price: 2308.72, Amount: 0.081381}}, book.Bids, "wsHandleOrderbook should leave out a snapshot's bids without an amount")
		assert.Equal(t, orderbook.Levels{{Price: 2316.66, Amount: 3.88491}, {Price: 2316.83, Amount: 0.865233}, {Price: 2319.82, Amount: 0.25}, {Price: 2344.58, Amount: 0.016901}}, book.Asks, "wsHandleOrderbook should leave out a snapshot's asks without an amount")
	})
	t.Run("spot change taking levels to no amount", func(t *testing.T) {
		require.NoError(t, other.wsHandleOrderbook(t.Context(), nil, spot, notification(spot, `{"timestamp":1793798720657,"type":"change","prev_change_id":10208598898,"change_id":10208598899,"instrument_name":"ETH_USDC","bids":[["change",2316.65,1.2],["change",2316.6,0.0]],"asks":[["change",2316.66,4.1],["change",2316.83,0.0],["change",2319.77,0.0]]}`)), "wsHandleOrderbook must not error for a change taking levels to no amount")
		book, err := other.Websocket.Orderbook.GetOrderbook(ethUSDC, asset.Spot)
		require.NoError(t, err, "GetOrderbook must not error after a change taking levels to no amount")
		assert.Equal(t, orderbook.Levels{{Price: 2316.65, Amount: 1.2}, {Price: 2316.48, Amount: 0.000306}, {Price: 2308.72, Amount: 0.081381}}, book.Bids, "a change should update a held bid and remove one taken to no amount")
		assert.Equal(t, orderbook.Levels{{Price: 2316.66, Amount: 4.1}, {Price: 2319.82, Amount: 0.25}, {Price: 2344.58, Amount: 0.016901}}, book.Asks, "a change should update a held ask and remove one taken to no amount, and one taking an ask not held to no amount should change nothing")
	})

	t.Run("combo snapshot quoted below zero", func(t *testing.T) {
		// A combo's spread can be quoted below zero, which a snapshot keeps
		const combo = "book.BTC-FS-25DEC26_PERP.100ms"
		comboAsset, comboPair, err := getAssetPairByInstrument("BTC-FS-25DEC26_PERP")
		require.NoError(t, err, "getAssetPairByInstrument must not error")
		require.NoError(t, other.wsHandleOrderbook(t.Context(), nil, combo, notification(combo, `{"timestamp":1793801669446,"type":"snapshot","change_id":181279219651,"instrument_name":"BTC-FS-25DEC26_PERP","bids":[["new",-2.5,1000.0],["new",-3.0,500.0]],"asks":[["new",-2.0,1000.0],["new",-1.5,200.0]]}`)), "wsHandleOrderbook must load a combo snapshot quoted below zero")
		book, err := other.Websocket.Orderbook.GetOrderbook(comboPair, comboAsset)
		require.NoError(t, err, "GetOrderbook must not error for a combo snapshot quoted below zero")
		assert.Equal(t, orderbook.Levels{{Price: -2.5, Amount: 1000}, {Price: -3, Amount: 500}}, book.Bids, "wsHandleOrderbook should keep a combo's bids below zero")
		assert.Equal(t, orderbook.Levels{{Price: -2, Amount: 1000}, {Price: -1.5, Amount: 200}}, book.Asks, "wsHandleOrderbook should keep a combo's asks below zero")
	})

	t.Run("combos quoted at a zero price", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		// Trimmed from live combo books. The cases run serially and in order, as each change lands on the book before it
		for _, tc := range []struct {
			name, instrument, interval, data string
			bids, asks                       orderbook.Levels
		}{
			{
				name: "snapshot with a zero ask", instrument: "XRP_USDC-CSR12-25DEC26-1d15_1d25", interval: "100ms",
				data: `"timestamp":1797949295034,"type":"snapshot","change_id":243122319497,"bids":[["new",-0.0005,50000.0],["new",-0.002,50000.0]],"asks":[["new",0.0,25000.0],["new",0.0015,25000.0]]`,
				bids: orderbook.Levels{{Price: -0.0005, Amount: 50000}, {Price: -0.002, Amount: 50000}},
				asks: orderbook.Levels{{Price: 0, Amount: 25000}, {Price: 0.0015, Amount: 25000}},
			},
			{
				name: "snapshot with a zero bid", instrument: "ETH-FS-25DEC26_PERP", interval: "100ms",
				data: `"timestamp":1797949295034,"type":"snapshot","change_id":146467600283,"bids":[["new",0.0,75000.0],["new",-0.1,500.0]],"asks":[["new",0.05,202166.0],["new",0.35,225000.0]]`,
				bids: orderbook.Levels{{Price: 0, Amount: 75000}, {Price: -0.1, Amount: 500}},
				asks: orderbook.Levels{{Price: 0.05, Amount: 202166}, {Price: 0.35, Amount: 225000}},
			},
			{
				name: "snapshot without a zero price", instrument: "BTC-CSR12-25DEC26-49000_51000", interval: "100ms",
				data: `"timestamp":1797949296035,"type":"snapshot","change_id":188419227701,"bids":[["new",-0.0001,46.0],["new",-0.0002,0.1]],"asks":[["new",0.0004,1.0]]`,
				bids: orderbook.Levels{{Price: -0.0001, Amount: 46}, {Price: -0.0002, Amount: 0.1}},
				asks: orderbook.Levels{{Price: 0.0004, Amount: 1}},
			},
			{
				name: "change adding a zero bid", instrument: "BTC-CSR12-25DEC26-49000_51000", interval: "100ms",
				data: `"timestamp":1797949301036,"type":"change","prev_change_id":188419227701,"change_id":188419236024,"bids":[["new",0.0,1.0],["change",-0.0001,45.0]],"asks":[]`,
				bids: orderbook.Levels{{Price: 0, Amount: 1}, {Price: -0.0001, Amount: 45}, {Price: -0.0002, Amount: 0.1}},
				asks: orderbook.Levels{{Price: 0.0004, Amount: 1}},
			},
			{
				name: "change deleting a zero bid", instrument: "BTC-CSR12-25DEC26-49000_51000", interval: "100ms",
				data: `"timestamp":1797949305236,"type":"change","prev_change_id":188419236024,"change_id":188419242280,"bids":[["delete",0.0,0.0],["change",-0.0001,46.0]],"asks":[]`,
				bids: orderbook.Levels{{Price: -0.0001, Amount: 46}, {Price: -0.0002, Amount: 0.1}},
				asks: orderbook.Levels{{Price: 0.0004, Amount: 1}},
			},
			{
				name: "grouped book with a zero bid", instrument: "ETH-FS-25DEC26_PERP", interval: "none.10.100ms",
				data: `"timestamp":1797950325034,"change_id":146468799230,"bids":[[0.0,75000.0],[-0.1,500.0]],"asks":[[0.05,200500.0],[0.3,600000.0]]`,
				bids: orderbook.Levels{{Price: 0, Amount: 75000}, {Price: -0.1, Amount: 500}},
				asks: orderbook.Levels{{Price: 0.05, Amount: 200500}, {Price: 0.3, Amount: 600000}},
			},
			{
				name: "grouped book with a zero ask", instrument: "BTC-FS-25DEC26_PERP", interval: "none.20.100ms",
				data: `"timestamp":1797950325032,"change_id":188420678994,"bids":[[-0.5,25000.0],[-1.0,60000.0]],"asks":[[0.0,3480800.0],[10.0,5000.0]]`,
				bids: orderbook.Levels{{Price: -0.5, Amount: 25000}, {Price: -1, Amount: 60000}},
				asks: orderbook.Levels{{Price: 0, Amount: 3480800}, {Price: 10, Amount: 5000}},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				a, pair, err := getAssetPairByInstrument(tc.instrument)
				require.NoError(t, err, "getAssetPairByInstrument must not error")
				bookChannel := "book." + tc.instrument + "." + tc.interval
				require.NoError(t, ex.wsHandleOrderbook(t.Context(), nil, bookChannel, notification(bookChannel, `{"instrument_name":"`+tc.instrument+`",`+tc.data+`}`)), "wsHandleOrderbook must not error for a combo quoted at a zero price")
				book, err := ex.Websocket.Orderbook.GetOrderbook(pair, a)
				require.NoError(t, err, "GetOrderbook must not error for a combo quoted at a zero price")
				assert.Equal(t, tc.bids, book.Bids, "wsHandleOrderbook should keep every bid a combo is quoted at")
				assert.Equal(t, tc.asks, book.Asks, "wsHandleOrderbook should keep every ask a combo is quoted at")
			})
		}
	})

	for a, pair := range refusalTestPairs(t) {
		for _, validated := range []bool{true, false} {
			for interval, data := range map[string]string{
				"100ms":         `"type":"snapshot","bids":[["new",1,10],["new",0,20]],"asks":[["new",2,30]]`,
				"none.10.100ms": `"bids":[[1,10],[0,20]],"asks":[[2,30]]`,
			} {
				t.Run(a.String()+" book."+interval+" with a zero bid, with validation "+strconv.FormatBool(validated), func(t *testing.T) {
					t.Parallel()
					ex := newTestExchange(t)
					ex.ValidateOrderbook = validated
					bookChannel := "book." + pair.String() + "." + interval
					err := ex.wsHandleOrderbook(t.Context(), nil, bookChannel, notification(bookChannel, `{"timestamp":1797949295034,"change_id":7,"instrument_name":"`+pair.String()+`",`+data+`}`))
					if validated && !a.IsMultiLeg() {
						assert.ErrorIs(t, err, orderbook.ErrPriceZero, "wsHandleOrderbook should refuse a zero price outside a combo")
						return
					}
					require.NoError(t, err, "wsHandleOrderbook must not error for a zero price of a combo, or when validation is off")
					book, err := ex.Websocket.Orderbook.GetOrderbook(pair, a)
					require.NoError(t, err, "GetOrderbook must not error for a book holding a zero price")
					assert.Equal(t, orderbook.Levels{{Price: 1, Amount: 10}, {Price: 0, Amount: 20}}, book.Bids, "wsHandleOrderbook should keep every bid it is sent")
				})
			}
		}
	}

	t.Run("snapshot out of order refused", func(t *testing.T) {
		// Leaving out the levels without an amount still leaves the book's other checks to refuse a snapshot
		err := other.wsHandleOrderbook(t.Context(), nil, "book.ETH-PERPETUAL.100ms", notification("book.ETH-PERPETUAL.100ms", `{"timestamp":1792107433716,"type":"snapshot","change_id":3,"instrument_name":"ETH-PERPETUAL","bids":[["new",2500.0,1.0],["new",2501.0,1.0]],"asks":[]}`))
		assert.ErrorContains(t, err, "pricing out of order", "wsHandleOrderbook should still refuse a snapshot whose levels are out of order")
	})
	t.Run("grouped book out of order refused", func(t *testing.T) {
		const groupedPerpetual = "book.ETH-PERPETUAL.none.10.100ms"
		err := other.wsHandleOrderbook(t.Context(), nil, groupedPerpetual, notification(groupedPerpetual, `{"timestamp":1792107433716,"change_id":3,"instrument_name":"ETH-PERPETUAL","bids":[[2500.0,1.0],[2501.0,1.0]],"asks":[]}`))
		assert.ErrorContains(t, err, "pricing out of order", "wsHandleOrderbook should refuse a grouped book whose levels are out of order")
	})

	// Trimmed from two live grouped spot books, which hold levels without an amount too, the second as its best ask
	const groupedSpot = "book.ETH_USDC.none.20.100ms"
	t.Run("grouped spot book holding a bid without an amount", func(t *testing.T) {
		require.NoError(t, other.wsHandleOrderbook(t.Context(), nil, groupedSpot, notification(groupedSpot, `{"timestamp":1793817519857,"change_id":10215517752,"instrument_name":"ETH_USDC","bids":[[2423.44,0.505779],[2422.87,0.000825],[2422.85,0.0],[2422.83,11.803021]],"asks":[[2423.45,0.54055],[2423.69,0.821693]]}`)), "wsHandleOrderbook must load a grouped book holding a bid without an amount")
		book, err := other.Websocket.Orderbook.GetOrderbook(ethUSDC, asset.Spot)
		require.NoError(t, err, "GetOrderbook must not error for a grouped book holding a bid without an amount")
		assert.Equal(t, orderbook.Levels{{Price: 2423.44, Amount: 0.505779}, {Price: 2422.87, Amount: 0.000825}, {Price: 2422.83, Amount: 11.803021}}, book.Bids, "wsHandleOrderbook should leave out a grouped book's bids without an amount")
		assert.Equal(t, orderbook.Levels{{Price: 2423.45, Amount: 0.54055}, {Price: 2423.69, Amount: 0.821693}}, book.Asks, "wsHandleOrderbook should load a grouped book's asks")
	})
	t.Run("grouped spot book whose best ask has no amount", func(t *testing.T) {
		require.NoError(t, other.wsHandleOrderbook(t.Context(), nil, groupedSpot, notification(groupedSpot, `{"timestamp":1793817533757,"change_id":10215522070,"instrument_name":"ETH_USDC","bids":[[2424.05,1.052],[2424.02,3.712841]],"asks":[[2424.06,0.0],[2424.27,3.40867],[2424.3,0.000568]]}`)), "wsHandleOrderbook must load a grouped book whose best ask has no amount")
		book, err := other.Websocket.Orderbook.GetOrderbook(ethUSDC, asset.Spot)
		require.NoError(t, err, "GetOrderbook must not error for a grouped book whose best ask has no amount")
		assert.Equal(t, orderbook.Levels{{Price: 2424.05, Amount: 1.052}, {Price: 2424.02, Amount: 3.712841}}, book.Bids, "wsHandleOrderbook should load the next grouped book's bids in place of the last")
		assert.Equal(t, orderbook.Levels{{Price: 2424.27, Amount: 3.40867}, {Price: 2424.3, Amount: 0.000568}}, book.Asks, "wsHandleOrderbook should leave out a grouped book's asks without an amount")
	})

	t.Run("grouped spot book holding levels without an amount on both sides", func(t *testing.T) {
		// Built from the first grouped book's bids and the second's asks, since a book can hold levels without an amount on
		// both sides at once, like the spot snapshot
		require.NoError(t, other.wsHandleOrderbook(t.Context(), nil, groupedSpot, notification(groupedSpot, `{"timestamp":1793817533857,"change_id":10215522071,"instrument_name":"ETH_USDC","bids":[[2423.44,0.505779],[2422.87,0.000825],[2422.85,0.0],[2422.83,11.803021]],"asks":[[2424.06,0.0],[2424.27,3.40867],[2424.3,0.000568]]}`)), "wsHandleOrderbook must load a grouped book holding levels without an amount on both sides")
		book, err := other.Websocket.Orderbook.GetOrderbook(ethUSDC, asset.Spot)
		require.NoError(t, err, "GetOrderbook must not error for a grouped book holding levels without an amount on both sides")
		assert.Equal(t, orderbook.Levels{{Price: 2423.44, Amount: 0.505779}, {Price: 2422.87, Amount: 0.000825}, {Price: 2422.83, Amount: 11.803021}}, book.Bids, "wsHandleOrderbook should leave out a grouped book's bids without an amount when its asks hold one too")
		assert.Equal(t, orderbook.Levels{{Price: 2424.27, Amount: 3.40867}, {Price: 2424.3, Amount: 0.000568}}, book.Asks, "wsHandleOrderbook should leave out a grouped book's asks without an amount when its bids hold one too")
	})

	t.Run("grouped spot book holding two bids without an amount", func(t *testing.T) {
		// Trimmed from a live grouped book holding two bids in a row without an amount
		require.NoError(t, other.wsHandleOrderbook(t.Context(), nil, groupedSpot, notification(groupedSpot, `{"timestamp":1793820982457,"change_id":10216572226,"instrument_name":"ETH_USDC","bids":[[2416.99,0.35074],[2416.54,0.619736],[2416.53,0.0],[2416.52,0.0],[2416.46,0.5]],"asks":[[2417.0,0.956544],[2417.6,0.001]]}`)), "wsHandleOrderbook must load a grouped book holding two bids without an amount")
		book, err := other.Websocket.Orderbook.GetOrderbook(ethUSDC, asset.Spot)
		require.NoError(t, err, "GetOrderbook must not error for a grouped book holding two bids without an amount")
		assert.Equal(t, orderbook.Levels{{Price: 2416.99, Amount: 0.35074}, {Price: 2416.54, Amount: 0.619736}, {Price: 2416.46, Amount: 0.5}}, book.Bids, "wsHandleOrderbook should leave out every bid without an amount in a grouped book")
		assert.Equal(t, orderbook.Levels{{Price: 2417, Amount: 0.956544}, {Price: 2417.6, Amount: 0.001}}, book.Asks, "wsHandleOrderbook should load a grouped book's asks beside bids without an amount")
	})

	t.Run("snapshot with small amounts and low prices kept", func(t *testing.T) {
		t.Parallel()
		spotExchange := newTestExchange(t)
		// Trimmed from a live spot snapshot, whose levels hold amounts as small as 0.00000001 and bids priced as low as 0.01
		const btcSpot = "book.BTC_USDC.100ms"
		require.NoError(t, spotExchange.wsHandleOrderbook(t.Context(), nil, btcSpot, notification(btcSpot, `{"timestamp":1793798720657,"type":"snapshot","change_id":10208598896,"instrument_name":"BTC_USDC","bids":[["new",78318.01,6.101e-5],["new",78316.67,7.71e-6],["new",75534.72,1.0e-8],["new",0.01,11282.6]],"asks":[["new",78318.02,0.00638699],["new",78469.95,1.0e-8]]}`)), "wsHandleOrderbook must load a snapshot holding small amounts and prices")
		book, err := spotExchange.Websocket.Orderbook.GetOrderbook(currency.NewPairWithDelimiter("BTC", "USDC", currency.UnderscoreDelimiter), asset.Spot)
		require.NoError(t, err, "GetOrderbook must not error for a snapshot holding small amounts and prices")
		assert.Equal(t, orderbook.Levels{{Price: 78318.01, Amount: 0.00006101}, {Price: 78316.67, Amount: 0.00000771}, {Price: 75534.72, Amount: 0.00000001}, {Price: 0.01, Amount: 11282.6}}, book.Bids, "wsHandleOrderbook should keep a snapshot's bids with small amounts or prices")
		assert.Equal(t, orderbook.Levels{{Price: 78318.02, Amount: 0.00638699}, {Price: 78469.95, Amount: 0.00000001}}, book.Asks, "wsHandleOrderbook should keep a snapshot's asks with small amounts")
	})

	for name, tc := range map[string]struct {
		interval      kline.Interval
		authenticated bool
	}{
		"100ms": {interval: kline.HundredMilliseconds},
		"agg2":  {interval: kline.ThousandMilliseconds},
		"raw":   {interval: kline.Raw, authenticated: true},
	} {
		t.Run("a change for a book at "+name+" a refused resubscription left invalid", func(t *testing.T) {
			t.Parallel()
			ex, venue := connectWebsocketTestExchange(t, true, subscription.List{{Enabled: true, Authenticated: tc.authenticated, Channel: subscription.OrderbookChannel, Asset: asset.Futures, Pairs: currency.Pairs{perp}, Interval: tc.interval}})
			bookChannel, subscribe, unsubscribe := "book.BTC-PERPETUAL."+name, "public/subscribe", "public/unsubscribe"
			if tc.authenticated {
				subscribe, unsubscribe = "private/subscribe", "private/unsubscribe"
			}
			conn, sub := subscriptionConnection(t, ex), heldSubscription(ex, bookChannel)
			require.NotNil(t, sub, "the manager must hold the book's subscription")
			require.NoError(t, ex.wsHandleOrderbook(t.Context(), conn, bookChannel, notification(bookChannel, `{"timestamp":1792107433616,"type":"snapshot","change_id":178645851489,"instrument_name":"BTC-PERPETUAL","bids":[["new",82141.0,66900.0]],"asks":[["new",82141.5,59940.0]]}`)), "wsHandleOrderbook must not error for a snapshot")
			venue.refuse(unsubscribe, 1)
			require.ErrorIs(t, ex.wsHandleOrderbook(t.Context(), conn, bookChannel, notification(bookChannel, `{"timestamp":1792107433716,"type":"change","prev_change_id":178645851490,"change_id":178645851491,"instrument_name":"BTC-PERPETUAL","bids":[["change",82141.0,10.0]],"asks":[]}`)), errOrderbookOutOfSequence, "wsHandleOrderbook must reject a change following one it missed")
			require.Eventually(t, func() bool {
				return len(venue.received(unsubscribe)) == 1 && sub.State() == subscription.SubscribedState
			}, 5*time.Second, 10*time.Millisecond, "a book Deribit did not unsubscribe must be left subscribed")
			require.ErrorIs(t, ex.wsHandleOrderbook(t.Context(), conn, bookChannel, notification(bookChannel, `{"timestamp":1792107433816,"type":"change","prev_change_id":178645851491,"change_id":178645851492,"instrument_name":"BTC-PERPETUAL","bids":[["change",82141.0,20.0]],"asks":[]}`)), orderbook.ErrOrderbookInvalid, "wsHandleOrderbook must reject a change for an invalid book")
			assert.Eventually(t, func() bool {
				return len(venue.received(unsubscribe)) == 2 && len(venue.received(subscribe)) == 2 && sub.State() == subscription.SubscribedState
			}, 5*time.Second, 10*time.Millisecond, "the next change should resubscribe a book left invalid")
		})
	}
}

func TestOrderbookChangeLevels(t *testing.T) {
	t.Parallel()
	levels := orderbookChangeLevels([]WebsocketOrderbookChange{
		{Action: "new", Price: -1, Amount: 4},
		{Action: "new", Price: 100, Amount: 1},
		{Action: "change", Price: 101, Amount: 2},
		{Action: bookDelete, Price: 102, Amount: 3},
	})
	assert.Equal(t, orderbook.Levels{{Price: -1, Amount: 4}, {Price: 100, Amount: 1}, {Price: 101, Amount: 2}, {Price: 102}}, levels, "orderbookChangeLevels should zero a deleted level's amount, which removes it")
	assert.Empty(t, orderbookChangeLevels(nil), "orderbookChangeLevels should return no levels for no changes")

	t.Run("a deleted level before another", func(t *testing.T) {
		t.Parallel()
		levels := orderbookChangeLevels([]WebsocketOrderbookChange{{Action: bookDelete, Price: -2, Amount: 5}, {Action: "new", Price: -1, Amount: 4}})
		assert.Equal(t, orderbook.Levels{{Price: -2}, {Price: -1, Amount: 4}}, levels, "orderbookChangeLevels should zero the deleted level's amount alone")
	})
}

func TestResubscribeChannel(t *testing.T) { //nolint:tparallel // Its limits can run out beside other tests, so only its cases run in parallel
	// Without a held subscription for the channel nothing is sent
	newTestExchange(t).resubscribeChannel(t.Context(), nil, "book.BTC-PERPETUAL.100ms")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked cases below check the recorded replies")
		}
		ex, conn, sub := subscribeLivePriceIndex(t)
		ex.resubscribeChannel(t.Context(), conn, sub.QualifiedChannel)
		assert.Eventually(t, func() bool {
			return sub.State() == subscription.SubscribedState && heldSubscription(ex, sub.QualifiedChannel) == sub
		}, 10*time.Second, 10*time.Millisecond, "resubscribeChannel should subscribe the channel again")
	})

	// The cases below need the mock's refusals and recordings, so their exchange helpers skip them in live mode
	t.Run("resubscribed", func(t *testing.T) {
		t.Parallel()
		ex, venue, conn, sub := newSubscribedTestExchange(t)
		ex.resubscribeChannel(t.Context(), conn, sub.QualifiedChannel)
		assert.Eventually(t, func() bool {
			return len(venue.receivedOn(subscriptionVenueConnection, "public/unsubscribe")) == 1 && len(venue.receivedOn(subscriptionVenueConnection, "public/subscribe")) == 2
		}, 5*time.Second, 10*time.Millisecond, "resubscribeChannel should unsubscribe and subscribe the channel again on its connection")
	})

	t.Run("unsubscribe refused", func(t *testing.T) {
		t.Parallel()
		ex, venue, conn, sub := newSubscribedTestExchange(t)
		venue.refuse("public/unsubscribe", 1)
		ex.resubscribeChannel(t.Context(), conn, sub.QualifiedChannel)
		assert.Eventually(t, func() bool {
			return len(venue.received("public/unsubscribe")) == 1 && sub.State() == subscription.SubscribedState
		}, 5*time.Second, 10*time.Millisecond, "a channel Deribit did not unsubscribe should be left subscribed")
		ex.resubscribeChannel(t.Context(), conn, sub.QualifiedChannel)
		assert.Eventually(t, func() bool {
			return len(venue.received("public/unsubscribe")) == 2 && len(venue.received("public/subscribe")) == 2
		}, 5*time.Second, 10*time.Millisecond, "the next change out of sequence should resubscribe a channel Deribit did not unsubscribe")
	})

	t.Run("subscribe refused", func(t *testing.T) {
		t.Parallel()
		ex, venue, conn, sub := newSubscribedTestExchange(t)
		venue.refuse("public/subscribe", 1)
		ex.resubscribeChannel(t.Context(), conn, sub.QualifiedChannel)
		assert.Eventually(t, func() bool {
			return len(venue.received("public/subscribe")) == 3 && sub.State() == subscription.SubscribedState
		}, 5*time.Second, 10*time.Millisecond, "a refused resubscription should be subscribed again")
		assert.Len(t, ex.Websocket.GetSubscriptions(), 1, "a refused resubscription should be held again")
	})

	t.Run("change during a resubscription", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, venue := newWebsocketTestExchange(t)
		conn := subscriptionConnection(t, ex)
		book := func(base string) *subscription.Subscription {
			return &subscription.Subscription{Channel: subscription.OrderbookChannel, Asset: asset.Futures, Pairs: currency.Pairs{currency.NewPairWithDelimiter(base, "PERPETUAL", currency.DashDelimiter)}, Interval: kline.HundredMilliseconds}
		}
		require.NoError(t, ex.Subscribe(t.Context(), conn, subscription.List{book("BTC"), book("ETH")}), "Subscribe must not error")
		btc, eth := heldSubscription(ex, "book.BTC-PERPETUAL.100ms"), heldSubscription(ex, "book.ETH-PERPETUAL.100ms")
		require.NotNil(t, btc, "Subscribe must hold the BTC-PERPETUAL book")
		require.NotNil(t, eth, "Subscribe must hold the ETH-PERPETUAL book")
		// A change the reader cannot apply arrives for another book while the resubscription waits for its answer
		venue.notifyBeforeNext("public/unsubscribe", notification("book.ETH-PERPETUAL.100ms", `{"timestamp":1792107433716,"type":"change","prev_change_id":1,"change_id":2,"instrument_name":"ETH-PERPETUAL","bids":[],"asks":[]}`))
		require.NoError(t, ex.resubscribe(t.Context(), conn, markedResubscribing(t, ex, btc)), "resubscribe must not wait out its answer while the reader resubscribes another book")
		assert.Eventually(t, func() bool {
			return len(venue.received("public/unsubscribe")) == 2 && len(venue.received("public/subscribe")) == 3 && eth.State() == subscription.SubscribedState
		}, 5*time.Second, 10*time.Millisecond, "the other book should be resubscribed once the resubscription under way is made")
		assert.Len(t, venue.receivedOn(subscriptionVenueConnection, "public/unsubscribe"), 2, "the reader should resubscribe the other book on the connection its change arrived on")
		assert.Len(t, venue.receivedOn(subscriptionVenueConnection, "public/subscribe"), 3, "the reader should subscribe the other book again on the connection its change arrived on")
	})

	t.Run("book on a second subscription connection", func(t *testing.T) {
		t.Parallel()
		// A first subscription connection full of index channels puts the book on a second one
		subs := make(subscription.List, 0, maximumChannelsPerConnection+1)
		for i := range maximumChannelsPerConnection {
			subs = append(subs, &subscription.Subscription{Enabled: true, Channel: ChannelPriceIndex, Params: map[string]any{"index_name": "index_" + strconv.Itoa(i)}})
		}
		subs = append(subs, &subscription.Subscription{Enabled: true, Channel: subscription.OrderbookChannel, Asset: asset.Futures, Pairs: currency.Pairs{currency.NewPairWithDelimiter("BTC", "PERPETUAL", currency.DashDelimiter)}, Interval: kline.HundredMilliseconds})
		ex, venue := connectWebsocketTestExchange(t, true, subs)
		const bookConnection, channel = subscriptionVenueConnection + 1, "book.BTC-PERPETUAL.100ms"
		require.Equal(t, bookConnection, venue.connectionCount(), "the manager must open a second subscription connection")
		subscribed := venue.receivedOn(bookConnection, "public/subscribe")
		require.Len(t, subscribed, 1, "the manager must subscribe the second subscription connection's channels in one request")
		require.JSONEq(t, `{"channels":["`+channel+`"]}`, string(subscribed[0].Params), "the manager must subscribe the book on the second subscription connection")
		// A change before any snapshot cannot be applied, so the book is resubscribed for a new snapshot
		venue.push(t, bookConnection, notification(channel, `{"timestamp":1792107433716,"type":"change","prev_change_id":1,"change_id":2,"instrument_name":"BTC-PERPETUAL","bids":[],"asks":[]}`))
		require.Eventually(t, func() bool {
			sub := heldSubscription(ex, channel)
			return len(venue.receivedOn(bookConnection, "public/subscribe")) == 2 && sub != nil && sub.State() == subscription.SubscribedState
		}, 5*time.Second, time.Millisecond, "the book must be resubscribed")
		assert.Len(t, venue.receivedOn(bookConnection, "public/unsubscribe"), 1, "the book should be unsubscribed on the connection its change arrived on")
		assert.Empty(t, venue.receivedOn(subscriptionVenueConnection, "public/unsubscribe"), "the book should not be resubscribed on another connection")
		assert.Len(t, venue.receivedOn(subscriptionVenueConnection, "public/subscribe"), 1, "the book should not be subscribed on another connection")
	})
}

func TestMarkResubscribing(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	const channel = "deribit_price_index.btc_usd"
	assert.Nil(t, ex.markResubscribing(channel), "markResubscribing should return nil without a held subscription")
	sub := &subscription.Subscription{Channel: ChannelPriceIndex, Params: map[string]any{"index_name": "btc_usd"}, QualifiedChannel: channel}
	sub.SetKey(subscription.QualifiedKey{Subscription: sub})
	require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(nil, sub), "AddSuccessfulSubscriptions must not error")
	assert.Same(t, sub, ex.markResubscribing(channel), "markResubscribing should return the held subscription")
	assert.Equal(t, subscription.ResubscribingState, sub.State(), "markResubscribing should mark the subscription as resubscribing")
	assert.Nil(t, ex.markResubscribing(channel), "markResubscribing should leave a subscription already resubscribing to that resubscription")
}

// markedResubscribing marks a held subscription as resubscribing, as a book change the reader cannot apply does, and
// returns it
func markedResubscribing(t *testing.T, ex *Exchange, sub *subscription.Subscription) *subscription.Subscription {
	t.Helper()
	require.Same(t, sub, ex.markResubscribing(sub.QualifiedChannel), "markResubscribing must mark the held subscription")
	return sub
}

// disconnectWebsocket disables an exchange's websocket and shuts its connections down; the connection monitor shuts a
// disabled websocket down itself at its next check, which may come first
func disconnectWebsocket(t *testing.T, ex *Exchange) {
	t.Helper()
	require.NoError(t, ex.Websocket.Disable(), "Disable must not error")
	if err := ex.Websocket.Shutdown(); err != nil {
		require.ErrorIs(t, err, websocket.ErrNotConnected, "Shutdown must only fail when the connection monitor has shut the connections down first")
	}
}

// newSubscribedTestExchange returns an exchange whose websocket the manager connects to a mock of Deribit's websocket
// and subscribes to an index channel, recording it against its connection as a flush expects, with the mock, the
// subscription connection and the subscription; any edits change the configuration the exchange is set up from
func newSubscribedTestExchange(t *testing.T, edits ...func(*config.Exchange)) (*Exchange, *websocketVenue, websocket.Connection, *subscription.Subscription) {
	t.Helper()
	ex, venue := connectWebsocketTestExchange(t, true, subscription.List{{Enabled: true, Channel: ChannelPriceIndex, Params: map[string]any{"index_name": "btc_usd"}}}, edits...)
	held := ex.Websocket.GetSubscriptions()
	require.Len(t, held, 1, "the manager must hold the subscription")
	conn := subscriptionConnection(t, ex)
	require.Same(t, held[0], conn.Subscriptions().Get(held[0]), "the manager must record the subscription against its connection")
	return ex, venue, conn, held[0]
}

// subscribeLivePriceIndex connects a websocket of the test's own subscribed to the btc_usd price index, a public channel,
// and returns its subscription connection and the subscription, as newSubscribedTestExchange does with the mock
func subscribeLivePriceIndex(t *testing.T) (*Exchange, websocket.Connection, *subscription.Subscription) {
	t.Helper()
	ex, _ := newDedicatedWebsocketTestExchange(t, subscription.List{{Enabled: true, Channel: ChannelPriceIndex, Params: map[string]any{"index_name": "btc_usd"}}})
	held := ex.Websocket.GetSubscriptions()
	require.Len(t, held, 1, "the manager must hold the subscription")
	conn := subscriptionConnection(t, ex)
	require.Same(t, held[0], conn.Subscriptions().Get(held[0]), "the manager must record the subscription against its connection")
	return ex, conn, held[0]
}

func TestResubscribe(t *testing.T) { //nolint:tparallel // Its limits can run out beside other tests, so only its cases run in parallel
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked cases below check the recorded replies")
		}
		ex, conn, sub := subscribeLivePriceIndex(t)
		require.NoError(t, ex.resubscribe(t.Context(), conn, markedResubscribing(t, ex, sub)), "resubscribe must not error")
		assert.Equal(t, subscription.SubscribedState, sub.State(), "resubscribe should leave the subscription subscribed")
		assert.Same(t, sub, heldSubscription(ex, sub.QualifiedChannel), "resubscribe should leave the subscription held")
		assert.Same(t, sub, conn.Subscriptions().Get(sub), "resubscribe should leave the subscription recorded against its connection")
	})

	// The cases below need the mock's refusals and recordings, so their exchange helpers skip them in live mode
	t.Run("resubscribed", func(t *testing.T) {
		t.Parallel()
		ex, venue, conn, sub := newSubscribedTestExchange(t)
		require.NoError(t, ex.resubscribe(t.Context(), conn, markedResubscribing(t, ex, sub)), "resubscribe must not error")
		assert.Len(t, venue.receivedOn(subscriptionVenueConnection, "public/unsubscribe"), 1, "resubscribe should unsubscribe the channel on its connection")
		assert.Len(t, venue.receivedOn(subscriptionVenueConnection, "public/subscribe"), 2, "resubscribe should subscribe the channel again on its connection")
		assert.Equal(t, subscription.SubscribedState, sub.State(), "resubscribe should leave the subscription subscribed")
		assert.Len(t, ex.Websocket.GetSubscriptions(), 1, "resubscribe should leave the subscription held")
		assert.Same(t, sub, conn.Subscriptions().Get(sub), "resubscribe should leave the subscription recorded against its connection")
	})

	t.Run("unsubscribe refused", func(t *testing.T) {
		t.Parallel()
		ex, venue, conn, sub := newSubscribedTestExchange(t)
		venue.refuse("public/unsubscribe", 1)
		assert.ErrorIs(t, ex.resubscribe(t.Context(), conn, markedResubscribing(t, ex, sub)), errUnacknowledgedSubscription, "resubscribe should return the refused unsubscribe")
		assert.Len(t, venue.received("public/subscribe"), 1, "resubscribe should not subscribe a channel it could not unsubscribe")
		assert.Equal(t, subscription.SubscribedState, sub.State(), "resubscribe should mark the subscription it could not unsubscribe as subscribed")
		assert.Len(t, ex.Websocket.GetSubscriptions(), 1, "resubscribe should leave the subscription it could not unsubscribe held")
		require.NoError(t, ex.resubscribe(t.Context(), conn, markedResubscribing(t, ex, sub)), "a later resubscription must not error")
		assert.Len(t, venue.received("public/subscribe"), 2, "a later resubscription should subscribe the channel again")
	})

	t.Run("subscribe refused", func(t *testing.T) {
		t.Parallel()
		ex, venue, conn, sub := newSubscribedTestExchange(t)
		venue.refuse("public/subscribe", 1)
		require.NoError(t, ex.resubscribe(t.Context(), conn, markedResubscribing(t, ex, sub)), "resubscribe must not error once a retried subscribe succeeds")
		assert.Len(t, venue.receivedOn(subscriptionVenueConnection, "public/subscribe"), 3, "resubscribe should retry the refused subscribe on its connection")
		assert.Equal(t, subscription.SubscribedState, sub.State(), "resubscribe should leave the subscription subscribed")
		assert.Len(t, ex.Websocket.GetSubscriptions(), 1, "resubscribe should hold the subscription again")
	})

	t.Run("subscribe not retried", func(t *testing.T) {
		t.Parallel()
		ex, venue, conn, sub := newSubscribedTestExchange(t)
		venue.refuse("public/subscribe", 1)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		err := ex.resubscribe(ctx, conn, markedResubscribing(t, ex, sub))
		assert.ErrorIs(t, err, errUnacknowledgedSubscription, "resubscribe should return the refused subscribe")
		assert.ErrorIs(t, err, context.Canceled, "resubscribe should return why the subscribe was not retried")
		assert.Len(t, venue.received("public/subscribe"), 2, "resubscribe should not retry the subscribe once the context ends")
		assert.Empty(t, ex.Websocket.GetSubscriptions(), "resubscribe should not hold a subscription Deribit refused")
		assert.Nil(t, conn.Subscriptions().Get(sub), "resubscribe should not leave a subscription Deribit refused recorded against its connection")
	})

	t.Run("removed meanwhile", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name   string
			remove func(context.Context, *Exchange, websocket.Connection, *subscription.Subscription) error
		}{
			{"unsubscribed", func(ctx context.Context, ex *Exchange, conn websocket.Connection, sub *subscription.Subscription) error {
				return ex.Unsubscribe(ctx, conn, subscription.List{sub})
			}},
			{"unsubscribed by an equal subscription", func(ctx context.Context, ex *Exchange, conn websocket.Connection, _ *subscription.Subscription) error {
				return ex.Unsubscribe(ctx, conn, subscription.List{{Channel: ChannelPriceIndex, Params: map[string]any{"index_name": "btc_usd"}}})
			}},
			{"flushed", func(ctx context.Context, ex *Exchange, _ websocket.Connection, _ *subscription.Subscription) error {
				ex.Features.Supports.WebsocketCapabilities.Subscribe = true
				ex.Features.Supports.WebsocketCapabilities.Unsubscribe = true
				ex.Features.Subscriptions = subscription.List{}
				return ex.Websocket.FlushChannels(ctx)
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, venue, conn, sub := newSubscribedTestExchange(t)
				markedResubscribing(t, ex, sub)
				require.NoError(t, tc.remove(t.Context(), ex, conn, sub), "removing a subscription resubscribing must not error")
				require.Empty(t, ex.Websocket.GetSubscriptions(), "removing a subscription resubscribing must leave none held")
				require.NoError(t, ex.resubscribe(t.Context(), conn, sub), "resubscribe must not error for a subscription removed meanwhile")
				assert.Len(t, venue.received("public/subscribe"), 1, "resubscribe should not subscribe a channel removed meanwhile again")
				assert.NotEqual(t, subscription.ResubscribingState, sub.State(), "resubscribe should not leave a subscription removed meanwhile marked as resubscribing")
				assert.Empty(t, ex.Websocket.GetSubscriptions(), "resubscribe should not hold a subscription removed meanwhile")
			})
		}
	})

	t.Run("connection gone", func(t *testing.T) {
		t.Parallel()
		ex, venue, conn, sub := newSubscribedTestExchange(t)
		markedResubscribing(t, ex, sub)
		disconnectWebsocket(t, ex)
		require.NoError(t, ex.resubscribe(t.Context(), conn, sub), "resubscribe must leave a connection that has gone to the manager's next connections")
		assert.Empty(t, venue.received("public/unsubscribe"), "resubscribe should send nothing for a connection that has gone")
		assert.Equal(t, subscription.SubscribedState, sub.State(), "resubscribe should mark a subscription it did not resubscribe as subscribed again")
		require.NoError(t, ex.Websocket.Enable(t.Context()), "Enable must connect the websocket again")
	})

	t.Run("held by another connection", func(t *testing.T) {
		t.Parallel()
		ex, venue, _, sub := newSubscribedTestExchange(t)
		// A resubscription started on a connection that has gone finds the subscription held, and marked as resubscribing,
		// by a connection still connected, whose own resubscription owns it
		require.NoError(t, ex.resubscribe(t.Context(), undialledConnection(t, ex), markedResubscribing(t, ex, sub)), "resubscribe must leave a connection that has gone to the manager's next connections")
		assert.Empty(t, venue.received("public/unsubscribe"), "resubscribe should send nothing for a connection that has gone")
		assert.Equal(t, subscription.ResubscribingState, sub.State(), "resubscribe should leave a subscription another connection holds to that connection's resubscription")
	})

	t.Run("unsubscribe unanswered", func(t *testing.T) {
		// A short response limit, so the unsubscribe whose answer the mock holds back times out quickly. It limits the
		// answers to the set-up's requests too, so the case runs before the parallel ones
		ex, venue, conn, sub := newSubscribedTestExchange(t, func(cfg *config.Exchange) { cfg.WebsocketResponseMaxLimit = time.Second })
		venue.holdNext(t, "public/unsubscribe")
		markedResubscribing(t, ex, sub)
		done := make(chan error, 1)
		go func() { done <- ex.resubscribe(t.Context(), conn, sub) }()
		assert.ErrorIs(t, resubscribed(t, ex, done), websocket.ErrSignatureTimeout, "resubscribe should return its unanswered unsubscribe")
		assert.Len(t, venue.received("public/subscribe"), 1, "resubscribe should not subscribe a channel it takes to be subscribed still")
		assert.Equal(t, subscription.SubscribedState, sub.State(), "resubscribe should mark the subscription it takes to be subscribed still as subscribed")
		assert.Same(t, sub, heldSubscription(ex, sub.QualifiedChannel), "resubscribe should leave the subscription it takes to be subscribed still held")
	})

	t.Run("unsubscribe not sent", func(t *testing.T) {
		t.Parallel()
		ex, venue := newUnauthenticatedWebsocketTestExchange(t)
		conn := subscriptionConnection(t, ex)
		sub := &subscription.Subscription{Channel: subscription.OrderbookChannel, Asset: asset.Futures, Pairs: currency.Pairs{currency.NewPairWithDelimiter("BTC", "PERPETUAL", currency.DashDelimiter)}, Interval: kline.Raw, Authenticated: true, QualifiedChannel: "book.BTC-PERPETUAL.raw"}
		sub.SetKey(subscription.QualifiedKey{Subscription: sub})
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, sub), "AddSuccessfulSubscriptions must not error")
		err := ex.resubscribe(t.Context(), conn, markedResubscribing(t, ex, sub))
		assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "resubscribe should return why its unsubscribe was not sent")
		assert.Empty(t, venue.received("private/unsubscribe"), "resubscribe should not send a private unsubscribe from an unauthenticated connection")
		assert.Equal(t, subscription.SubscribedState, sub.State(), "resubscribe should mark the subscription it could not unsubscribe as subscribed")
		assert.Same(t, sub, heldSubscription(ex, sub.QualifiedChannel), "resubscribe should leave the subscription it could not unsubscribe held")
	})

	t.Run("private", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, venue := newWebsocketTestExchange(t)
		conn := subscriptionConnection(t, ex)
		require.NoError(t, ex.Subscribe(t.Context(), conn, subscription.List{{Channel: subscription.OrderbookChannel, Asset: asset.Futures, Pairs: currency.Pairs{currency.NewPairWithDelimiter("BTC", "PERPETUAL", currency.DashDelimiter)}, Interval: kline.Raw, Authenticated: true}}), "Subscribe must not error")
		sub := heldSubscription(ex, "book.BTC-PERPETUAL.raw")
		require.NotNil(t, sub, "Subscribe must hold the raw book")
		require.NoError(t, ex.resubscribe(t.Context(), conn, markedResubscribing(t, ex, sub)), "resubscribe must not error")
		assert.Len(t, venue.receivedOn(subscriptionVenueConnection, "private/unsubscribe"), 1, "resubscribe should unsubscribe a private subscription through private/unsubscribe")
		assert.Len(t, venue.receivedOn(subscriptionVenueConnection, "private/subscribe"), 2, "resubscribe should subscribe a private subscription again through private/subscribe")
		assert.Empty(t, venue.received("public/unsubscribe"), "resubscribe should not unsubscribe a private subscription through public/unsubscribe")
		assert.Equal(t, subscription.SubscribedState, sub.State(), "resubscribe should leave the private subscription subscribed")
	})

	t.Run("held while resubscribing", func(t *testing.T) {
		t.Parallel()
		ex, venue, conn, sub := newSubscribedTestExchange(t)
		markedResubscribing(t, ex, sub)
		release := venue.holdNext(t, "public/subscribe")
		done := make(chan error, 1)
		go func() { done <- ex.resubscribe(t.Context(), conn, sub) }()
		require.Eventually(t, func() bool { return len(venue.received("public/subscribe")) == 2 }, 5*time.Second, time.Millisecond, "resubscribe must send its subscribe")
		assert.Same(t, sub, heldSubscription(ex, sub.QualifiedChannel), "resubscribe should hold the subscription while its subscribe is answered")
		assert.Equal(t, subscription.ResubscribingState, sub.State(), "resubscribe should leave the subscription marked as resubscribing until its subscribe is answered")
		release()
		require.NoError(t, resubscribed(t, ex, done), "resubscribe must not error")
		assert.Equal(t, subscription.SubscribedState, sub.State(), "resubscribe should leave the subscription subscribed")
	})

	t.Run("flushed while its subscribe is answered", func(t *testing.T) {
		t.Parallel()
		ex, venue, conn, sub := newSubscribedTestExchange(t)
		markedResubscribing(t, ex, sub)
		ex.Features.Supports.WebsocketCapabilities.Subscribe = true
		ex.Features.Supports.WebsocketCapabilities.Unsubscribe = true
		ex.Features.Subscriptions = subscription.List{}
		venue.delayNext("public/subscribe", 500*time.Millisecond)
		done := make(chan error, 1)
		go func() { done <- ex.resubscribe(t.Context(), conn, sub) }()
		require.Eventually(t, func() bool { return len(venue.received("public/subscribe")) == 2 }, 5*time.Second, time.Millisecond, "resubscribe must send its subscribe")
		require.NoError(t, ex.Websocket.FlushChannels(t.Context()), "FlushChannels must not error while a resubscription waits for its subscribe")
		assert.Empty(t, ex.Websocket.GetSubscriptions(), "FlushChannels should remove a subscription resubscribing")
		assert.Len(t, venue.receivedOn(subscriptionVenueConnection, "public/unsubscribe"), 2, "FlushChannels should unsubscribe the channel the resubscription subscribed")
		assert.Equal(t, subscription.UnsubscribedState, sub.State(), "FlushChannels should wait for the resubscription's subscribe, then leave the subscription unsubscribed")
		require.NoError(t, resubscribed(t, ex, done), "resubscribe must not error")
		assert.Empty(t, ex.Websocket.GetSubscriptions(), "resubscribe should not hold a subscription flushed meanwhile")
		assert.Equal(t, subscription.UnsubscribedState, sub.State(), "resubscribe should leave a subscription flushed meanwhile unsubscribed")
	})

	t.Run("subscribed meanwhile", func(t *testing.T) {
		t.Parallel()
		ex, venue, conn, sub := newSubscribedTestExchange(t)
		markedResubscribing(t, ex, sub)
		// The resubscription's subscribe is refused late, so the subscribe below is made around its retry
		venue.refuse("public/subscribe", 1)
		release := venue.holdNext(t, "public/subscribe")
		done := make(chan error, 1)
		go func() { done <- ex.resubscribe(t.Context(), conn, sub) }()
		require.Eventually(t, func() bool { return len(venue.received("public/subscribe")) == 2 }, 5*time.Second, time.Millisecond, "resubscribe must send its subscribe")
		release()
		// The websocket manager subscribes a subscription marked as resubscribing even though it is held, and checks for one
		// held outside subscriptionMtx. Subscribe checks again under it, so whichever of this subscribe and the retry comes
		// second finds the subscription subscribed
		err := ex.Websocket.SubscribeToChannels(t.Context(), conn, subscription.List{sub})
		assert.ErrorIs(t, err, subscription.ErrDuplicate, "SubscribeToChannels should refuse to hold the subscription twice")
		require.NoError(t, resubscribed(t, ex, done), "resubscribe must not error for a subscription subscribed meanwhile")
		assert.Equal(t, subscription.SubscribedState, sub.State(), "resubscribe should leave a subscription subscribed meanwhile subscribed")
		assert.Same(t, sub, heldSubscription(ex, sub.QualifiedChannel), "resubscribe should leave a subscription subscribed meanwhile held")
		assert.Len(t, venue.received("public/subscribe"), 3, "resubscribe should not subscribe a subscription subscribed meanwhile again")
	})

	t.Run("subscribed meanwhile, then stopped", func(t *testing.T) {
		t.Parallel()
		ex, venue, conn, sub := newSubscribedTestExchange(t)
		markedResubscribing(t, ex, sub)
		venue.refuse("public/subscribe", 1)
		release := venue.holdNext(t, "public/subscribe")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- ex.resubscribe(ctx, conn, sub) }()
		require.Eventually(t, func() bool { return len(venue.received("public/subscribe")) == 2 }, 5*time.Second, time.Millisecond, "resubscribe must send its subscribe")
		release()
		err := ex.Websocket.SubscribeToChannels(t.Context(), conn, subscription.List{sub})
		assert.ErrorIs(t, err, subscription.ErrDuplicate, "SubscribeToChannels should refuse to hold the subscription twice")
		// Stopped during its backoff, the resubscription would remove a subscription still resubscribing
		cancel()
		if err := resubscribed(t, ex, done); err != nil {
			assert.ErrorIs(t, err, context.Canceled, "resubscribe should only return why it stopped")
		}
		assert.Equal(t, subscription.SubscribedState, sub.State(), "resubscribe should leave a subscription subscribed meanwhile subscribed")
		assert.Same(t, sub, heldSubscription(ex, sub.QualifiedChannel), "resubscribe should not remove a subscription subscribed meanwhile")
	})

	t.Run("connection gone while its subscribe is retried", func(t *testing.T) {
		t.Parallel()
		ex, venue, conn, sub := newSubscribedTestExchange(t)
		markedResubscribing(t, ex, sub)
		// The connection goes before the retry, as it may during a retry's backoff, and the manager clears its stores
		disconnectWebsocket(t, ex)
		done := make(chan error, 1)
		go func() { done <- ex.subscribeAgain(t.Context(), conn, sub) }()
		assert.ErrorIs(t, resubscribed(t, ex, done), websocket.ErrNotConnected, "subscribeAgain should stop retrying once the connection has gone")
		assert.Len(t, venue.received("public/subscribe"), 1, "subscribeAgain should send nothing once the connection has gone")
		assert.Equal(t, subscription.UnsubscribedState, sub.State(), "subscribeAgain should leave a subscription whose connection has gone unsubscribed")
		require.NoError(t, ex.Websocket.Enable(t.Context()), "Enable must connect the websocket again")
	})

	t.Run("unsubscribed while its subscribe is retried", func(t *testing.T) {
		t.Parallel()
		ex, venue, conn, sub := newSubscribedTestExchange(t)
		markedResubscribing(t, ex, sub)
		venue.refuse("public/subscribe", 2)
		done := make(chan error, 1)
		go func() { done <- ex.resubscribe(t.Context(), conn, sub) }()
		require.Eventually(t, func() bool { return len(venue.received("public/subscribe")) >= 2 }, 5*time.Second, time.Millisecond, "resubscribe must send its subscribe")
		require.NoError(t, ex.Websocket.UnsubscribeChannels(t.Context(), conn, subscription.List{sub}), "UnsubscribeChannels must remove a subscription whose subscribe is retried")
		subscribes := len(venue.received("public/subscribe"))
		require.NoError(t, resubscribed(t, ex, done), "resubscribe must not error once its subscription is removed")
		assert.Len(t, venue.received("public/subscribe"), subscribes, "resubscribe should stop retrying the subscribe of a subscription removed meanwhile")
		assert.Empty(t, ex.Websocket.GetSubscriptions(), "resubscribe should not hold a subscription removed while its subscribe is retried")
		assert.Equal(t, subscription.UnsubscribedState, sub.State(), "resubscribe should leave a subscription removed meanwhile unsubscribed")
	})
}

// resubscribed returns the error of a resubscription running in the background, failing the test rather than leaving it
// to hang once the resubscription has run longer than its requests could on a connection using the exchange's response
// limit: an unsubscribe and a subscribe, then the subscribe until the attempts run out, each answered or timed out,
// with the backoff between them; the mock venue never asks for a request to be retried
func resubscribed(t *testing.T, ex *Exchange, done <-chan error) error {
	t.Helper()
	limit := time.Duration(maximumRequestAttempts+1)*ex.Config.WebsocketResponseMaxLimit + time.Duration(maximumRequestAttempts)*time.Second
	select {
	case err := <-done:
		return err
	case <-time.After(limit):
		require.FailNow(t, "the resubscription must return within "+limit.String())
		return nil
	}
}

func TestSubscribeAgain(t *testing.T) {
	t.Parallel()
	newSub := func() *subscription.Subscription {
		sub := &subscription.Subscription{Channel: ChannelPriceIndex, Params: map[string]any{"index_name": "btc_usd"}, QualifiedChannel: "deribit_price_index.btc_usd"}
		sub.SetKey(subscription.QualifiedKey{Subscription: sub})
		return sub
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	unconnected := newTestExchange(t)
	assert.ErrorIs(t, unconnected.subscribeAgain(ctx, undialledConnection(t, unconnected), newSub()), context.Canceled, "subscribeAgain should stop when the context ends")
	assert.ErrorIs(t, unconnected.subscribeAgain(t.Context(), undialledConnection(t, unconnected), newSub()), websocket.ErrNotConnected, "subscribeAgain should leave subscribing again to the manager's next connections")

	if !mockTests {
		return
	}
	// A resubscription leaves the subscription whose channel it unsubscribed held, marked as resubscribing
	held := func(t *testing.T, ex *Exchange, conn websocket.Connection) *subscription.Subscription {
		t.Helper()
		sub := newSub()
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, sub), "AddSuccessfulSubscriptions must not error")
		return markedResubscribing(t, ex, sub)
	}
	ex, venue := newWebsocketTestExchange(t)
	conn := subscriptionConnection(t, ex)
	retried := held(t, ex, conn)
	venue.refuse("public/subscribe", 1)
	require.NoError(t, ex.subscribeAgain(t.Context(), conn, retried), "subscribeAgain must not error once a subscribe succeeds")
	assert.Len(t, venue.receivedOn(subscriptionVenueConnection, "public/subscribe"), 2, "subscribeAgain should retry a refused subscribe on its connection")
	assert.Equal(t, subscription.SubscribedState, retried.State(), "subscribeAgain should leave the subscription subscribed")
	assert.Same(t, retried, heldSubscription(ex, retried.QualifiedChannel), "subscribeAgain should leave the subscription held")

	ex, venue = newWebsocketTestExchange(t)
	conn = subscriptionConnection(t, ex)
	refused := held(t, ex, conn)
	venue.refuse("public/subscribe", maximumRequestAttempts)
	assert.ErrorIs(t, ex.subscribeAgain(t.Context(), conn, refused), errUnacknowledgedSubscription, "subscribeAgain should return the last refusal")
	assert.Len(t, venue.received("public/subscribe"), maximumRequestAttempts-1, "subscribeAgain should stop retrying after the attempts a resubscription has left")
	assert.Empty(t, ex.Websocket.GetSubscriptions(), "subscribeAgain should remove a subscription Deribit refused")
	assert.Equal(t, subscription.UnsubscribedState, refused.State(), "subscribeAgain should leave a subscription Deribit refused unsubscribed")

	ex, venue = newWebsocketTestExchange(t)
	conn = subscriptionConnection(t, ex)
	stopped := held(t, ex, conn)
	assert.ErrorIs(t, ex.subscribeAgain(ctx, conn, stopped), context.Canceled, "subscribeAgain should stop when the context ends")
	assert.Empty(t, venue.received("public/subscribe"), "subscribeAgain should not subscribe once the context ends")
	assert.Empty(t, ex.Websocket.GetSubscriptions(), "subscribeAgain should remove a subscription it stops retrying")

	ex, venue = newWebsocketTestExchange(t)
	conn = subscriptionConnection(t, ex)
	assert.NoError(t, ex.subscribeAgain(t.Context(), conn, newSub()), "subscribeAgain should stop for a subscription no longer held")
	assert.Empty(t, venue.received("public/subscribe"), "subscribeAgain should not subscribe a subscription no longer held")
	replacement := held(t, ex, conn)
	assert.ErrorIs(t, ex.subscribeAgain(ctx, conn, newSub()), context.Canceled, "subscribeAgain should stop when the context ends")
	assert.Same(t, replacement, heldSubscription(ex, replacement.QualifiedChannel), "subscribeAgain should leave a subscription held in place of its own")

	ex, venue = newWebsocketTestExchange(t)
	assert.ErrorIs(t, ex.subscribeAgain(t.Context(), undialledConnection(t, ex), held(t, ex, subscriptionConnection(t, ex))), websocket.ErrNotConnected, "subscribeAgain should leave a connection that has gone to the manager's next connections")
	assert.Empty(t, venue.received("public/subscribe"), "subscribeAgain should send nothing for a connection that has gone")
}

func TestRemoveUnsubscribed(t *testing.T) {
	t.Parallel()
	if !mockTests {
		t.Skip("the test holds subscriptions the live connection has not subscribed; live tests share Deribit's websocket")
	}
	ex, _ := newWebsocketTestExchange(t)
	conn, gone := subscriptionConnection(t, ex), undialledConnection(t, ex)
	resubscribing := func(t *testing.T, held bool) *subscription.Subscription {
		t.Helper()
		sub := &subscription.Subscription{Channel: ChannelPriceIndex, Params: map[string]any{"index_name": "btc_usd"}, QualifiedChannel: "deribit_price_index.btc_usd"}
		sub.SetKey(subscription.QualifiedKey{Subscription: sub})
		if held {
			require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, sub), "AddSuccessfulSubscriptions must not error")
		}
		require.NoError(t, sub.SetState(subscription.ResubscribingState), "SetState must not error")
		return sub
	}

	sub := resubscribing(t, true)
	// The manager records the subscriptions it subscribes against their connection
	require.NoError(t, conn.Subscriptions().Add(sub), "Add must not error")
	unrelated := &subscription.Subscription{Channel: ChannelPriceIndex, Params: map[string]any{"index_name": "eth_usd"}, QualifiedChannel: "deribit_price_index.eth_usd"}
	unrelated.SetKey(subscription.QualifiedKey{Subscription: unrelated})
	require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, unrelated), "AddSuccessfulSubscriptions must not error")
	require.NoError(t, conn.Subscriptions().Add(unrelated), "Add must not error")
	require.NoError(t, ex.removeUnsubscribed(conn, sub), "removeUnsubscribed must not error")
	assert.Nil(t, heldSubscription(ex, sub.QualifiedChannel), "removeUnsubscribed should remove a subscription still resubscribing")
	assert.Nil(t, conn.Subscriptions().Get(sub), "removeUnsubscribed should remove the subscription from its connection's subscriptions, which the manager counts")
	assert.Equal(t, subscription.UnsubscribedState, sub.State(), "removeUnsubscribed should leave the subscription it removes unsubscribed")
	assert.Same(t, unrelated, heldSubscription(ex, unrelated.QualifiedChannel), "removeUnsubscribed should leave unrelated subscriptions held")
	assert.Same(t, unrelated, conn.Subscriptions().Get(unrelated), "removeUnsubscribed should leave unrelated subscriptions recorded against the connection")
	assert.Equal(t, subscription.SubscribedState, unrelated.State(), "removeUnsubscribed should leave unrelated subscriptions subscribed")
	require.NoError(t, ex.Websocket.RemoveSubscriptions(conn, unrelated), "RemoveSubscriptions must not error")
	require.NoError(t, conn.Subscriptions().Remove(unrelated), "Remove must not error")

	unrecorded := resubscribing(t, true)
	require.NoError(t, ex.removeUnsubscribed(conn, unrecorded), "removeUnsubscribed must not error for a subscription its connection's subscriptions leave out")
	assert.Nil(t, heldSubscription(ex, unrecorded.QualifiedChannel), "removeUnsubscribed should remove a subscription its connection's subscriptions leave out")

	// A second subscription connection's subscription is removed from that connection's subscriptions
	second := undialledConnection(t, ex)
	require.NoError(t, ex.WebsocketConnect(t.Context(), second), "WebsocketConnect must dial a second subscription connection")
	require.NoError(t, ex.Websocket.TrackTestConnection(WebsocketSubscriptionConnection, second), "TrackTestConnection must not error")
	onSecond := &subscription.Subscription{Channel: ChannelPriceIndex, Params: map[string]any{"index_name": "btc_usd"}, QualifiedChannel: "deribit_price_index.btc_usd"}
	onSecond.SetKey(subscription.QualifiedKey{Subscription: onSecond})
	require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(second, onSecond), "AddSuccessfulSubscriptions must not error")
	require.NoError(t, second.Subscriptions().Add(onSecond), "Add must not error")
	require.NoError(t, onSecond.SetState(subscription.ResubscribingState), "SetState must not error")
	require.NoError(t, ex.removeUnsubscribed(second, onSecond), "removeUnsubscribed must not error on a second subscription connection")
	assert.Nil(t, second.Subscriptions().Get(onSecond), "removeUnsubscribed should remove the subscription from its own connection's subscriptions")
	assert.Nil(t, heldSubscription(ex, onSecond.QualifiedChannel), "removeUnsubscribed should remove a second subscription connection's subscription")

	orphan := resubscribing(t, false)
	require.NoError(t, ex.removeUnsubscribed(gone, orphan), "removeUnsubscribed must not error once its connection has gone")
	assert.Equal(t, subscription.UnsubscribedState, orphan.State(), "removeUnsubscribed should mark a subscription its connection no longer holds as unsubscribed")
	require.NoError(t, orphan.SetState(subscription.SubscribedState), "SetState must not error")
	require.NoError(t, ex.removeUnsubscribed(gone, orphan), "removeUnsubscribed must not error once its connection has gone")
	assert.Equal(t, subscription.SubscribedState, orphan.State(), "removeUnsubscribed should leave a subscription no longer resubscribing as it is")

	replaced := resubscribing(t, false)
	other := resubscribing(t, true)
	require.NoError(t, ex.removeUnsubscribed(gone, replaced), "removeUnsubscribed must not error once its connection has gone")
	assert.Equal(t, subscription.UnsubscribedState, replaced.State(), "removeUnsubscribed should mark a subscription another is held in place of as unsubscribed")
	assert.Equal(t, subscription.ResubscribingState, other.State(), "removeUnsubscribed should leave the subscription held in its place alone")
	require.NoError(t, ex.Websocket.RemoveSubscriptions(conn, other), "RemoveSubscriptions must not error")

	held := resubscribing(t, true)
	require.NoError(t, ex.removeUnsubscribed(gone, held), "removeUnsubscribed must not error once its connection has gone")
	assert.Same(t, held, heldSubscription(ex, held.QualifiedChannel), "removeUnsubscribed should leave a subscription a connection still connected holds")
	assert.Equal(t, subscription.ResubscribingState, held.State(), "removeUnsubscribed should leave a subscription a connection still connected holds to that connection's resubscription")

	require.NoError(t, held.SetState(subscription.SubscribedState), "SetState must not error")
	require.NoError(t, ex.removeUnsubscribed(conn, held), "removeUnsubscribed must not error for a subscription subscribed meanwhile")
	assert.Same(t, held, heldSubscription(ex, held.QualifiedChannel), "removeUnsubscribed should not remove a subscription subscribed meanwhile")
	assert.Equal(t, subscription.SubscribedState, held.State(), "removeUnsubscribed should leave a subscription subscribed meanwhile subscribed")
}

func TestMarkUnheld(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		state subscription.State
		held  string
		mark  subscription.State
		exp   subscription.State
		err   error
	}{
		{name: "resubscribing and held by no connection", state: subscription.ResubscribingState, mark: subscription.UnsubscribedState, exp: subscription.UnsubscribedState},
		{name: "resubscribing and left subscribed", state: subscription.ResubscribingState, mark: subscription.SubscribedState, exp: subscription.SubscribedState},
		{name: "another held in its place", state: subscription.ResubscribingState, held: "another", mark: subscription.UnsubscribedState, exp: subscription.UnsubscribedState},
		{name: "held again by a later connection", state: subscription.ResubscribingState, held: "itself", mark: subscription.UnsubscribedState, exp: subscription.ResubscribingState},
		{name: "subscribed meanwhile", state: subscription.SubscribedState, mark: subscription.UnsubscribedState, exp: subscription.SubscribedState},
		{name: "unsubscribed meanwhile", state: subscription.UnsubscribedState, mark: subscription.SubscribedState, exp: subscription.UnsubscribedState},
		{name: "the state it is in", state: subscription.ResubscribingState, mark: subscription.ResubscribingState, exp: subscription.ResubscribingState, err: subscription.ErrInStateAlready},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTestExchange(t)
			newSub := func() *subscription.Subscription {
				sub := &subscription.Subscription{Channel: ChannelPlatformState, QualifiedChannel: ChannelPlatformState}
				sub.SetKey(subscription.QualifiedKey{Subscription: sub})
				return sub
			}
			sub := newSub()
			switch tc.held {
			case "itself":
				require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(nil, sub), "AddSuccessfulSubscriptions must not error")
			case "another":
				require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(nil, newSub()), "AddSuccessfulSubscriptions must not error")
			}
			if sub.State() != tc.state {
				require.NoError(t, sub.SetState(tc.state), "SetState must not error")
			}
			assert.ErrorIs(t, ex.markUnheld(sub, tc.mark), tc.err, "markUnheld should return the error of a state the subscription cannot take")
			assert.Equal(t, tc.exp, sub.State(), "markUnheld should mark only a resubscribing subscription that no connection holds")
		})
	}
}

func TestChangeChannel(t *testing.T) {
	t.Parallel()
	priceIndex := func() *subscription.Subscription {
		sub := &subscription.Subscription{Channel: ChannelPriceIndex, Params: map[string]any{"index_name": "btc_usd"}, QualifiedChannel: "deribit_price_index.btc_usd"}
		sub.SetKey(subscription.QualifiedKey{Subscription: sub})
		return sub
	}

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		// A websocket of its own, as the shared one's channels belong to the tests that subscribe them
		ex, _ := newDedicatedWebsocketTestExchange(t, nil)
		conn, sub := subscriptionConnection(t, ex), priceIndex()
		require.NoError(t, ex.changeChannel(t.Context(), conn, true, sub), "changeChannel must subscribe the channel")
		require.NoError(t, ex.changeChannel(t.Context(), conn, false, sub), "changeChannel must unsubscribe the channel")
		assert.Nil(t, ex.Websocket.GetSubscription(subscription.QualifiedKey{Subscription: sub}), "changeChannel should not store the subscription")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		for _, tc := range []struct {
			name      string
			subscribe bool
			private   bool
			refused   bool
			cancelled bool
			method    string
			err       error
		}{
			{name: "subscribe", subscribe: true, method: "public/subscribe"},
			{name: "unsubscribe", method: "public/unsubscribe"},
			{name: "private subscribe", subscribe: true, private: true, method: "private/subscribe"},
			{name: "private unsubscribe", private: true, method: "private/unsubscribe"},
			{name: "subscribe refused", subscribe: true, refused: true, method: "public/subscribe", err: errUnacknowledgedSubscription},
			{name: "unsubscribe refused", refused: true, method: "public/unsubscribe", err: errUnacknowledgedSubscription},
			{name: "context cancelled", subscribe: true, cancelled: true, method: "public/subscribe"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, venue := newWebsocketTestExchange(t)
				sub := priceIndex()
				sub.Authenticated = tc.private
				if tc.refused {
					venue.refuse(tc.method, 1)
				}
				ctx := t.Context()
				if tc.cancelled {
					var cancel context.CancelFunc
					ctx, cancel = context.WithCancel(ctx)
					cancel()
				}
				assert.ErrorIsf(t, ex.changeChannel(ctx, subscriptionConnection(t, ex), tc.subscribe, sub), tc.err, "changeChannel should return whether Deribit acknowledged the channel for %s", tc.name)
				requests := venue.received(tc.method)
				if assert.Lenf(t, requests, 1, "changeChannel should send %s for %s", tc.method, tc.name) {
					assert.JSONEqf(t, `{"channels":["deribit_price_index.btc_usd"]}`, string(requests[0].Params), "changeChannel should send the subscription's channel for %s", tc.name)
					assert.Equalf(t, subscriptionVenueConnection, requests[0].connection, "changeChannel should send its request over the connection given for %s", tc.name)
				}
				assert.Nilf(t, ex.Websocket.GetSubscription(subscription.QualifiedKey{Subscription: sub}), "changeChannel should neither store nor remove the subscription for %s", tc.name)
			})
		}

		ex, venue := newWebsocketTestExchange(t)
		err := ex.changeChannel(t.Context(), undialledConnection(t, ex), true, priceIndex())
		assert.ErrorIs(t, err, websocket.ErrNotConnected, "changeChannel should return the failure of a connection that is not connected")
		assert.Empty(t, venue.received("public/subscribe"), "changeChannel should send nothing over a connection that is not connected")
	})
}

func TestOnConnection(t *testing.T) {
	t.Parallel()
	if !mockTests {
		t.Skip("the test disconnects its websocket; live tests share Deribit's websocket")
	}
	ex, _ := newWebsocketTestExchange(t)
	conn := subscriptionConnection(t, ex)
	newSub := func() *subscription.Subscription {
		sub := &subscription.Subscription{Channel: ChannelPlatformState, QualifiedChannel: ChannelPlatformState}
		sub.SetKey(subscription.QualifiedKey{Subscription: sub})
		return sub
	}
	sub := newSub()
	var changes int
	change := func() error {
		changes++
		return nil
	}
	require.NoError(t, sub.SetState(subscription.ResubscribingState), "SetState must not error")
	assert.ErrorIs(t, ex.onConnection(conn, sub, change), errNoLongerResubscribing, "onConnection should not make a change to a subscription it does not hold")
	assert.Equal(t, subscription.UnsubscribedState, sub.State(), "onConnection should mark a subscription resubscribing it no longer holds as unsubscribed")
	assert.NotErrorIs(t, ex.onConnection(conn, sub, change), subscription.ErrInStateAlready, "onConnection should leave a subscription it no longer holds that is unsubscribed already as it is")
	require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, sub), "AddSuccessfulSubscriptions must not error")
	assert.ErrorIs(t, ex.onConnection(conn, sub, change), errNoLongerResubscribing, "onConnection should not make a change to a subscription subscribed again meanwhile")
	assert.Equal(t, subscription.SubscribedState, sub.State(), "onConnection should leave a subscription subscribed again meanwhile subscribed")
	require.NoError(t, sub.SetState(subscription.UnsubscribingState), "SetState must not error")
	assert.ErrorIs(t, ex.onConnection(conn, sub, change), errNoLongerResubscribing, "onConnection should not make a change to a held subscription in any other state than resubscribing")
	require.NoError(t, sub.SetState(subscription.ResubscribingState), "SetState must not error")
	replaced := newSub()
	require.NoError(t, replaced.SetState(subscription.ResubscribingState), "SetState must not error")
	assert.ErrorIs(t, ex.onConnection(conn, replaced, change), errNoLongerResubscribing, "onConnection should not make a change to a subscription another is held in place of")
	assert.Zero(t, changes, "onConnection should make no change to a subscription it does not hold or that is not resubscribing")
	assert.ErrorIs(t, ex.onConnection(undialledConnection(t, ex), sub, change), websocket.ErrNotConnected, "onConnection should not make a change on a connection that is not connected")
	require.NoError(t, ex.onConnection(conn, sub, change), "onConnection must make a change on its connection")
	assert.Equal(t, 1, changes, "onConnection should make the change once")
	var subscriptionLocked bool
	require.NoError(t, ex.onConnection(conn, sub, func() error {
		if subscriptionLocked = !ex.subscriptionMtx.TryLock(); !subscriptionLocked {
			ex.subscriptionMtx.Unlock()
		}
		return nil
	}), "onConnection must make a change on its connection")
	assert.True(t, subscriptionLocked, "onConnection should hold other subscription changes back while it makes a change")
	errChange := errors.New("change failed")
	assert.ErrorIs(t, ex.onConnection(conn, sub, func() error { return errChange }), errChange, "onConnection should return the change's error")

	disconnectWebsocket(t, ex)
	assert.ErrorIs(t, ex.onConnection(conn, sub, change), websocket.ErrNotConnected, "onConnection should not make a change once its connection has gone")
	assert.Equal(t, 1, changes, "onConnection should make no change once its connection has gone")
	require.NoError(t, ex.Websocket.Enable(t.Context()), "Enable must connect the websocket again")
	assert.ErrorIs(t, ex.onConnection(conn, sub, change), websocket.ErrNotConnected, "onConnection should not make a change on a connection the manager has replaced")
	assert.Equal(t, 1, changes, "onConnection should make no change on a connection the manager has replaced")
}

func TestWebsocketOrderbookChangeUnmarshalJSON(t *testing.T) { //nolint:tparallel // Its malformed changes decode serially into the change decoded before them
	t.Parallel()
	var change WebsocketOrderbookChange
	require.NoError(t, json.Unmarshal([]byte(`["delete",5041.94,0]`), &change), "Unmarshal must not error")
	assert.Equal(t, WebsocketOrderbookChange{Action: bookDelete, Price: 5041.94}, change, "UnmarshalJSON should decode an [action, price, amount] tuple")
	// The cases decode in order into the change the tuple above filled, so a decoder that keeps what it held fails
	for _, input := range []string{`["new",1]`, `[1,2,3]`, `["new","1",2]`, `["new",1,"2"]`, `{}`} {
		t.Run(subtestName(input), func(t *testing.T) {
			assert.ErrorIsf(t, json.Unmarshal([]byte(input), &change), errInvalidTuple, "UnmarshalJSON should reject %s", input)
		})
	}
}

// TestWebsocketHandleTicker covers the ticker channel for each instrument kind, which
// defaultSubscriptions subscribes for every asset. min_price and max_price are the bounds an order
// is clamped to rather than the day's range, and implied_bid and implied_ask are null outside
// combos, so reading them for an option recorded a zero book
func TestWebsocketHandleTicker(t *testing.T) { //nolint:tparallel // Its tickers run serially on one exchange, so a ticker that keeps fields of the one before fails
	t.Parallel()
	// The cases run serially and in order on ex, so a handler that carries a field from one ticker to the next fails.
	//
	// Each trimmed from GET /api/v2/public/ticker, which serves what the ticker channel pushes
	ex := newTestExchange(t)
	for _, tc := range []struct {
		instrument string
		a          asset.Item
		data       string
		want       ticker.Price
	}{
		{
			instrument: "ETH-30OCT26-3200-C", a: asset.Options,
			data: `"timestamp":1789024540294,"last_price":0.0135,"mark_price":0.0131,"index_price":2474.47,"best_bid_price":0.0125,"best_bid_amount":1611.0,"best_ask_price":0.0135,"best_ask_amount":643.0,"implied_bid":null,"implied_ask":null,"min_price":0.0001,"max_price":0.042,"stats":{"high":0.0165,"low":0.0135,"volume":2740.0,"volume_usd":110475.0}`,
			want: ticker.Price{Bid: 0.0125, BidSize: 1611, Ask: 0.0135, AskSize: 643, Last: 0.0135, Close: 0.0135, High: 0.0165, Low: 0.0135, BaseVolume: 2740, MarkPrice: 0.0131, IndexPrice: 2474.47, LastUpdated: time.UnixMilli(1789024540294)},
		},
		{
			// A combo's own book is priced apart from the one implied off its legs, and the sizes
			// served are its own book's
			instrument: "BTC-PCAL-18SEP26_11SEP26-75000", a: asset.OptionCombo,
			data: `"timestamp":1789024540975,"last_price":0.0084,"mark_price":0.0086,"index_price":78179.34,"best_bid_price":0.0081,"best_bid_amount":30.0,"best_ask_price":0.0089,"best_ask_amount":15.0,"implied_bid":0.008,"implied_ask":0.0092,"min_price":-0.0064,"max_price":0.0235,"stats":{"high":0.0084,"low":0.008,"volume":0.2,"volume_usd":0.0}`,
			want: ticker.Price{Bid: 0.0081, BidSize: 30, Ask: 0.0089, AskSize: 15, Last: 0.0084, Close: 0.0084, High: 0.0084, Low: 0.008, BaseVolume: 0.2, MarkPrice: 0.0086, IndexPrice: 78179.34, LastUpdated: time.UnixMilli(1789024540975)},
		},
		{
			instrument: "BTC-FS-25SEP26_10SEP26", a: asset.FutureCombo,
			data: `"timestamp":1789024541973,"last_price":null,"mark_price":119.68,"index_price":78178.92,"best_bid_price":83.0,"best_bid_amount":1.0E+5,"best_ask_price":139.0,"best_ask_amount":1.0E+5,"implied_bid":100.0,"implied_ask":130.0,"min_price":-197.0,"max_price":436.0,"stats":{"high":null,"low":null,"volume":0.0,"volume_usd":0.0,"volume_notional":0.0}`,
			want: ticker.Price{Bid: 83, BidSize: 1e5, Ask: 139, AskSize: 1e5, MarkPrice: 119.68, IndexPrice: 78178.92, LastUpdated: time.UnixMilli(1789024541973)},
		},
		{
			instrument: "BTC-PERPETUAL", a: asset.Futures,
			data: `"timestamp":1789024543036,"last_price":78187.0,"mark_price":78187.9,"index_price":78178.92,"best_bid_price":78186.5,"best_bid_amount":25070.0,"best_ask_price":78187.0,"best_ask_amount":5.77E+4,"implied_bid":null,"implied_ask":null,"min_price":77015.0,"max_price":79361.0,"stats":{"high":79779.5,"low":77728.0,"volume":4652.02138044,"volume_usd":366626080.0,"volume_notional":366626080.0}`,
			want: ticker.Price{Bid: 78186.5, BidSize: 25070, Ask: 78187, AskSize: 57700, Last: 78187, Close: 78187, High: 79779.5, Low: 77728, BaseVolume: 4652.02138044, QuoteVolume: 366626080, MarkPrice: 78187.9, IndexPrice: 78178.92, LastUpdated: time.UnixMilli(1789024543036)},
		},
		{
			instrument: "BTC_USDC", a: asset.Spot,
			data: `"timestamp":1789024542984,"last_price":78223.0,"mark_price":78178.92,"index_price":78178.92,"best_bid_price":78140.0,"best_bid_amount":0.0462,"best_ask_price":78249.0,"best_ask_amount":0.04,"implied_bid":null,"implied_ask":null,"min_price":76615.0,"max_price":79743.0,"stats":{"high":79755.0,"low":77785.0,"volume":8.6814,"volume_usd":682942.62,"volume_notional":682976.9009}`,
			want: ticker.Price{Bid: 78140, BidSize: 0.0462, Ask: 78249, AskSize: 0.04, Last: 78223, Close: 78223, High: 79755, Low: 77785, BaseVolume: 8.6814, QuoteVolume: 682976.9009, MarkPrice: 78178.92, IndexPrice: 78178.92, LastUpdated: time.UnixMilli(1789024542984)},
		},
		{
			// An option without bids
			instrument: "BTC-25DEC26-84000-C", a: asset.Options,
			data: `"timestamp":1797907272369,"last_price":0.0001,"mark_price":0.0,"index_price":45500.67,"best_bid_price":0.0,"best_bid_amount":0.0,"best_ask_price":0.0001,"best_ask_amount":5.0,"min_price":0.0001,"max_price":0.015,"stats":{"high":null,"low":null,"volume":0.0,"volume_usd":0.0}`,
			want: ticker.Price{Ask: 0.0001, AskSize: 5, Last: 0.0001, Close: 0.0001, IndexPrice: 45500.67, LastUpdated: time.UnixMilli(1797907272369)},
		},
	} {
		t.Run(tc.a.String()+" "+tc.instrument, func(t *testing.T) {
			payload := `{"params":{"channel":"ticker.` + tc.instrument + `.100ms","data":{"instrument_name":"` + tc.instrument + `",` + tc.data + `}},"method":"subscription","jsonrpc":"2.0"}`
			require.NoErrorf(t, ex.wsHandleData(t.Context(), nil, []byte(payload)), "wsHandleData must not error for %s", tc.instrument)

			p, err := currency.NewPairFromString(tc.instrument)
			require.NoErrorf(t, err, "NewPairFromString must not error for %s", tc.instrument)
			tc.want.ExchangeName, tc.want.Pair, tc.want.AssetType = ex.Name, p, tc.a
			select {
			case msg := <-ex.Websocket.DataHandler.C:
				got, ok := msg.Data.(*ticker.Price)
				require.Truef(t, ok, "the ticker handler must send a ticker price for %s", tc.instrument)
				assert.Equalf(t, &tc.want, got, "the %s ticker should take its book, last price and range from the fields UpdateTicker reads", tc.a)
			default:
				require.Failf(t, "no ticker price sent", "the ticker handler must send a ticker price for %s", tc.instrument)
			}
			stored, err := ticker.GetTicker(ex.Name, p, tc.a)
			require.NoErrorf(t, err, "GetTicker must not error for %s", tc.instrument)
			assert.Equalf(t, &tc.want, stored, "the ticker handler should store the ticker it relays for %s", tc.instrument)
			assertNothingRelayed(t, ex)
		})
	}

	for _, tc := range []struct {
		name, instrument, data string
		err                    error
	}{
		{name: "an instrument it cannot resolve", instrument: "BTC", data: `{"instrument_name":"BTC","timestamp":1789024543036}`, err: errUnsupportedInstrumentFormat},
		{name: "a malformed ticker", instrument: "BTC-PERPETUAL", data: `{"instrument_name":"BTC-PERPETUAL","last_price":"high"}`, err: errMalformedNotification},
		{name: "a ticker the store refuses", instrument: "BTC-PERPETUAL", data: `{"instrument_name":"BTC-PERPETUAL","best_bid_price":78187,"best_ask_price":78187}`, err: ticker.ErrBidEqualsAsk},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ex.wsHandleTicker(t.Context(), notification("ticker."+tc.instrument+".100ms", tc.data))
			assert.ErrorIsf(t, err, tc.err, "wsHandleTicker should reject %s", tc.name)
			assertNothingRelayed(t, ex)
		})
	}
}

func TestWebsocketHandleQuote(t *testing.T) {
	t.Parallel()
	// Trimmed from a live quote.BTC-PERPETUAL notification
	const channel = "quote.BTC-PERPETUAL"
	const quote = `{"timestamp":1792107433899,"instrument_name":"BTC-PERPETUAL","best_ask_price":82141.5,"best_bid_price":82141.0,"best_ask_amount":59940.0,"best_bid_amount":6.69e4}`
	perp := currency.NewPairWithDelimiter("BTC", "PERPETUAL", currency.DashDelimiter)

	t.Run("no stored ticker", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		require.NoError(t, ex.wsHandleNotification(t.Context(), nil, channel, notification(channel, quote)), "wsHandleNotification must not error for a quote")
		exp := &ticker.Price{ExchangeName: ex.Name, Pair: perp, AssetType: asset.Futures, Bid: 82141, BidSize: 66900, Ask: 82141.5, AskSize: 59940, LastUpdated: time.UnixMilli(1792107433899)}
		assert.Equal(t, exp, relayed(t, ex), "wsHandleQuote should relay the quote as a ticker")
		stored, err := ticker.GetTicker(ex.Name, perp, asset.Futures)
		require.NoError(t, err, "GetTicker must not error")
		assert.Equal(t, exp, stored, "wsHandleQuote should store the quote as a ticker")
	})

	t.Run("stored ticker", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		// The ticker channel's BTC-PERPETUAL ticker of TestWebsocketHandleTicker, with an open interest
		require.NoError(t, ticker.ProcessTicker(&ticker.Price{
			ExchangeName: ex.Name,
			Pair:         perp,
			AssetType:    asset.Futures,
			Bid:          78186.5,
			BidSize:      25070,
			Ask:          78187,
			AskSize:      57700,
			Last:         78187,
			Close:        78187,
			High:         79779.5,
			Low:          77728,
			BaseVolume:   4652.02138044,
			QuoteVolume:  366626080,
			MarkPrice:    78187.9,
			IndexPrice:   78178.92,
			OpenInterest: 863084480,
			LastUpdated:  time.UnixMilli(1789024543036),
		}), "ProcessTicker must not error")
		require.NoError(t, ex.wsHandleNotification(t.Context(), nil, channel, notification(channel, quote)), "wsHandleNotification must not error for a quote")
		exp := &ticker.Price{
			ExchangeName: ex.Name,
			Pair:         perp,
			AssetType:    asset.Futures,
			Bid:          82141,
			BidSize:      66900,
			Ask:          82141.5,
			AskSize:      59940,
			Last:         78187,
			Close:        78187,
			High:         79779.5,
			Low:          77728,
			BaseVolume:   4652.02138044,
			QuoteVolume:  366626080,
			MarkPrice:    78187.9,
			IndexPrice:   78178.92,
			OpenInterest: 863084480,
			LastUpdated:  time.UnixMilli(1792107433899),
		}
		assert.Equal(t, exp, relayed(t, ex), "wsHandleQuote should relay the stored ticker with the quote merged onto it")
		stored, err := ticker.GetTicker(ex.Name, perp, asset.Futures)
		require.NoError(t, err, "GetTicker must not error")
		assert.Equal(t, exp, stored, "wsHandleQuote should keep the stored ticker's other fields")
	})

	t.Run("an option's quote, whose prices and amounts have fractions", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		const channel = "quote.BTC-25DEC26-45000-C"
		require.NoError(t, ex.wsHandleQuote(t.Context(), notification(channel, `{"timestamp":1792107433899,"instrument_name":"BTC-25DEC26-45000-C","best_ask_price":0.0415,"best_bid_price":0.041,"best_ask_amount":0.3,"best_bid_amount":12.5}`)), "wsHandleQuote must not error")
		exp := &ticker.Price{ExchangeName: ex.Name, Pair: currency.NewPairWithDelimiter("BTC", "25DEC26-45000-C", currency.DashDelimiter), AssetType: asset.Options, Bid: 0.041, BidSize: 12.5, Ask: 0.0415, AskSize: 0.3, LastUpdated: time.UnixMilli(1792107433899)}
		assert.Equal(t, exp, relayed(t, ex), "wsHandleQuote should keep the quote's fractions")
	})

	for name, tc := range map[string]struct {
		quote string
		exp   ticker.Price
	}{
		"no bids left": {quote: `"best_ask_price":82141.5,"best_bid_price":0.0,"best_ask_amount":59940.0,"best_bid_amount":0.0`, exp: ticker.Price{Ask: 82141.5, AskSize: 59940}},
		"no asks left": {quote: `"best_ask_price":0.0,"best_bid_price":82141.0,"best_ask_amount":0.0,"best_bid_amount":66900.0`, exp: ticker.Price{Bid: 82141, BidSize: 66900}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := newTestExchange(t)
			require.NoError(t, ticker.ProcessTicker(&ticker.Price{ExchangeName: ex.Name, Pair: perp, AssetType: asset.Futures, Bid: 78186.5, BidSize: 25070, Ask: 78187, AskSize: 57700, Last: 78187, LastUpdated: time.UnixMilli(1789024543036)}), "ProcessTicker must not error")
			require.NoError(t, ex.wsHandleQuote(t.Context(), notification(channel, `{"timestamp":1792107433899,"instrument_name":"BTC-PERPETUAL",`+tc.quote+`}`)), "wsHandleQuote must not error")
			tc.exp.ExchangeName, tc.exp.Pair, tc.exp.AssetType, tc.exp.Last, tc.exp.LastUpdated = ex.Name, perp, asset.Futures, 78187, time.UnixMilli(1792107433899)
			assert.Equal(t, &tc.exp, relayed(t, ex), "wsHandleQuote should clear the side Deribit no longer quotes")
			stored, err := ticker.GetTicker(ex.Name, perp, asset.Futures)
			require.NoError(t, err, "GetTicker must not error")
			assert.Equal(t, &tc.exp, stored, "wsHandleQuote should store the ticker without the side Deribit no longer quotes")
		})
	}

	t.Run("errors", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		assert.ErrorIs(t, ex.wsHandleQuote(t.Context(), notification(channel, `[]`)), errMalformedNotification, "wsHandleQuote should reject a malformed quote")
		assert.ErrorIs(t, ex.wsHandleQuote(t.Context(), notification("quote.BTC", `{"instrument_name":"BTC"}`)), errUnsupportedInstrumentFormat, "wsHandleQuote should reject an instrument it cannot resolve")
		err := ex.wsHandleQuote(t.Context(), notification(channel, `{"timestamp":1792107433899,"instrument_name":"BTC-PERPETUAL","best_ask_price":82141.0,"best_bid_price":82141.0,"best_ask_amount":1.0,"best_bid_amount":1.0}`))
		assert.ErrorIs(t, err, ticker.ErrBidEqualsAsk, "wsHandleQuote should return a ticker the store refuses")
		_, err = ticker.GetTicker(ex.Name, perp, asset.Futures)
		assert.ErrorIs(t, err, ticker.ErrTickerNotFound, "wsHandleQuote should not store a ticker the store refuses")
		assertNothingRelayed(t, ex)
	})
}

// TestWebsocketHandleIncrementalTicker covers incremental_ticker, where Deribit sends one snapshot and then
// only the fields that moved: part of stats or none of it, an explicit 0 for a book side that
// empties, and a null for a range that empties. Built afresh, the first change zeroed every volume
// and the day's range, since the store overwrites a pair wholesale
func TestWebsocketHandleIncrementalTicker(t *testing.T) {
	t.Parallel()
	send := func(t *testing.T, ex *Exchange, instrument, data string) error {
		t.Helper()
		return ex.wsHandleData(t.Context(), nil, notification("incremental_ticker."+instrument, `{"instrument_name":"`+instrument+`",`+data+`}`))
	}
	// relay sends an instrument's consecutive messages and returns what the last of them relays
	relay := func(t *testing.T, ex *Exchange, instrument string, messages ...string) any {
		t.Helper()
		var last any
		for _, data := range messages {
			require.NoErrorf(t, send(t, ex, instrument, data), "wsHandleData must not error for %s", data)
			last = relayed(t, ex)
		}
		return last
	}

	perp := currency.NewPairWithDelimiter("BTC", "PERPETUAL", currency.DashDelimiter)
	ethBTC := currency.NewPairWithDelimiter("ETH", "BTC", currency.UnderscoreDelimiter)
	const (
		perpSnapshot     = `"timestamp":1789023748046,"type":"snapshot","stats":{"high":79779.5,"low":77728.0,"price_change":-1.1276,"volume":4662.27109873,"volume_usd":367468920.0,"volume_notional":367468920.0},"index_price":78291.88,"last_price":78301.0,"min_price":77129.0,"max_price":79479.0,"mark_price":78304.05,"best_ask_price":78301.5,"best_bid_price":78301.0,"best_ask_amount":573260.0,"best_bid_amount":163420.0`
		perpChange       = `"timestamp":1789023748464,"type":"change","stats":{"volume":4662.27109873,"volume_usd":367468920.0,"volume_notional":367468920.0},"index_price":78293.92,"last_price":7.83e4,"min_price":77131.0,"max_price":79481.0,"mark_price":78306.09,"best_ask_price":78300.5,"best_bid_price":7.83e4,"best_ask_amount":66980.0,"best_bid_amount":190.0`
		perpWithoutStats = `"timestamp":1789023748827,"type":"change","min_price":77130.5,"max_price":79480.5,"mark_price":78305.55,"best_ask_amount":64270.0,"best_bid_amount":530.0`
		ethBTCSnapshot   = `"timestamp":1797901147039,"type":"snapshot","state":"open","stats":{"high":0.0333,"low":0.0324,"volume":231.1139,"price_change":-0.3021,"volume_usd":345775.19,"volume_notional":7.63449652},"index_price":0.032978,"last_price":0.033,"min_price":0.0323,"max_price":0.0337,"mark_price":0.032978,"best_ask_price":0.033,"best_bid_price":0.0329,"best_ask_amount":22.8727,"best_bid_amount":1.3515`
	)
	perpTicker := ticker.Price{Pair: perp, AssetType: asset.Futures, Bid: 78300, BidSize: 530, Ask: 78300.5, AskSize: 64270, Last: 78300, Close: 78300, High: 79779.5, Low: 77728, BaseVolume: 4662.27109873, QuoteVolume: 367468920, MarkPrice: 78305.55, IndexPrice: 78293.92, LastUpdated: time.UnixMilli(1789023748827)}
	// Each case's messages are consecutive ones of its instrument's channel, each change merging onto the ticker before it
	for _, tc := range []struct {
		name, instrument string
		messages         []string
		exp              ticker.Price
	}{
		{
			name: "a snapshot", instrument: "BTC-PERPETUAL",
			messages: []string{perpSnapshot},
			exp:      ticker.Price{Pair: perp, AssetType: asset.Futures, Bid: 78301, BidSize: 163420, Ask: 78301.5, AskSize: 573260, Last: 78301, Close: 78301, High: 79779.5, Low: 77728, BaseVolume: 4662.27109873, QuoteVolume: 367468920, MarkPrice: 78304.05, IndexPrice: 78291.88, LastUpdated: time.UnixMilli(1789023748046)},
		},
		{
			name: "a change with part of the stats", instrument: "BTC-PERPETUAL",
			messages: []string{perpSnapshot, perpChange},
			exp:      ticker.Price{Pair: perp, AssetType: asset.Futures, Bid: 78300, BidSize: 190, Ask: 78300.5, AskSize: 66980, Last: 78300, Close: 78300, High: 79779.5, Low: 77728, BaseVolume: 4662.27109873, QuoteVolume: 367468920, MarkPrice: 78306.09, IndexPrice: 78293.92, LastUpdated: time.UnixMilli(1789023748464)},
		},
		{
			name: "a change without the stats", instrument: "BTC-PERPETUAL",
			messages: []string{perpSnapshot, perpChange, perpWithoutStats},
			exp:      perpTicker,
		},
		{
			name: "a change of the best prices alone, which keep their amounts", instrument: "BTC-PERPETUAL",
			messages: []string{perpSnapshot, `"timestamp":1789023748464,"type":"change","best_ask_price":78302.0,"best_bid_price":78301.5`},
			exp:      ticker.Price{Pair: perp, AssetType: asset.Futures, Bid: 78301.5, BidSize: 163420, Ask: 78302, AskSize: 573260, Last: 78301, Close: 78301, High: 79779.5, Low: 77728, BaseVolume: 4662.27109873, QuoteVolume: 367468920, MarkPrice: 78304.05, IndexPrice: 78291.88, LastUpdated: time.UnixMilli(1789023748464)},
		},
		{
			name: "a bid sent as 0 as the only bid is pulled", instrument: "BTC-10SEP26-78000-P",
			messages: []string{
				`"timestamp":1789026089754,"type":"snapshot","stats":{"high":0.0055,"low":0.0001,"price_change":-95.6522,"volume":55.9,"volume_usd":8221.17},"index_price":77955.54,"last_price":0.0001,"min_price":0.0001,"max_price":0.0225,"mark_price":0.0009,"best_ask_price":0.0014,"best_bid_price":0.0001,"best_ask_amount":16.0,"best_bid_amount":16.0`,
				`"timestamp":1789026091615,"type":"change","best_bid_price":0.0,"best_bid_amount":0.0`,
			},
			exp: ticker.Price{Pair: currency.NewPairWithDelimiter("BTC", "10SEP26-78000-P", currency.DashDelimiter), AssetType: asset.Options, Ask: 0.0014, AskSize: 16, Last: 0.0001, Close: 0.0001, High: 0.0055, Low: 0.0001, BaseVolume: 55.9, MarkPrice: 0.0009, IndexPrice: 77955.54, LastUpdated: time.UnixMilli(1789026091615)},
		},
		{
			name: "a range sent as null as the only trade leaves the 24 hour window", instrument: "ETH-25DEC26-1200-P",
			messages: []string{
				`"timestamp":1789109461717,"type":"snapshot","state":"open","stats":{"high":0.0034,"low":0.0034,"price_change":0.0,"volume":2.0,"volume_usd":16.86},"index_price":2466.06,"last_price":0.0034,"open_interest":6764.0,"mark_price":0.0035,"best_ask_price":0.0038,"best_bid_price":0.0033,"best_ask_amount":30.0,"best_bid_amount":117.0`,
				`"timestamp":1789110000494,"type":"change","stats":{"high":null,"low":null,"price_change":null,"volume":0.0,"volume_usd":0.0},"greeks":{"vega":0.67225,"theta":-0.23727,"rho":-0.17539},"index_price":2466.01,"estimated_delivery_price":2466.01,"bid_iv":73.23,"underlying_price":2491.08`,
			},
			exp: ticker.Price{Pair: currency.NewPairWithDelimiter("ETH", "25DEC26-1200-P", currency.DashDelimiter), AssetType: asset.Options, Bid: 0.0033, BidSize: 117, Ask: 0.0038, AskSize: 30, Last: 0.0034, Close: 0.0034, MarkPrice: 0.0035, IndexPrice: 2466.01, OpenInterest: 6764, LastUpdated: time.UnixMilli(1789110000494)},
		},
		{
			name: "a spot snapshot, whose quote volume is its notional volume", instrument: "ETH_BTC",
			messages: []string{ethBTCSnapshot},
			exp:      ticker.Price{Pair: ethBTC, AssetType: asset.Spot, Bid: 0.0329, BidSize: 1.3515, Ask: 0.033, AskSize: 22.8727, Last: 0.033, Close: 0.033, High: 0.0333, Low: 0.0324, BaseVolume: 231.1139, QuoteVolume: 7.63449652, MarkPrice: 0.032978, IndexPrice: 0.032978, LastUpdated: time.UnixMilli(1797901147039)},
		},
		{
			// Deribit sends another snapshot while nothing trades, trimmed of its stats and last price
			name: "a second snapshot, replacing the first", instrument: "ETH_BTC",
			messages: []string{ethBTCSnapshot, `"timestamp":1797901190038,"type":"snapshot","state":"open","index_price":0.03298,"min_price":0.0323,"max_price":0.0337,"mark_price":0.03298,"best_ask_price":0.033,"best_bid_price":0.0329,"best_ask_amount":22.8727,"best_bid_amount":1.3515`},
			exp:      ticker.Price{Pair: ethBTC, AssetType: asset.Spot, Bid: 0.0329, BidSize: 1.3515, Ask: 0.033, AskSize: 22.8727, MarkPrice: 0.03298, IndexPrice: 0.03298, LastUpdated: time.UnixMilli(1797901190038)},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTestExchange(t)
			tc.exp.ExchangeName = ex.Name
			assert.Equalf(t, &tc.exp, relay(t, ex, tc.instrument, tc.messages...), "wsHandleData should relay the whole ticker after %s", tc.name)
			stored, err := ticker.GetTicker(ex.Name, tc.exp.Pair, tc.exp.AssetType)
			require.NoError(t, err, "GetTicker must not error")
			assert.Equalf(t, &tc.exp, stored, "wsHandleData should store the whole ticker after %s", tc.name)
		})
	}

	t.Run("a change after an older ticker is stored", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		relay(t, ex, "BTC-PERPETUAL", perpSnapshot, perpChange, perpWithoutStats)
		// The data handler's consumer writes the store behind the reader, so an older ticker there must
		// not be what the next change merges onto
		require.NoError(t, ticker.ProcessTicker(&ticker.Price{ExchangeName: ex.Name, Pair: perp, AssetType: asset.Futures, Last: 78200, BaseVolume: 1}), "ProcessTicker must not error")
		exp := perpTicker
		exp.ExchangeName, exp.IndexPrice, exp.LastUpdated = ex.Name, 78290.5, time.UnixMilli(1789023749000)
		assert.Equal(t, &exp, relay(t, ex, "BTC-PERPETUAL", `"timestamp":1789023749000,"type":"change","index_price":78290.5`), "a change should merge onto the ticker last sent rather than replace it or read the store")
	})
	t.Run("a change after another instrument's messages", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		relay(t, ex, "BTC-PERPETUAL", perpSnapshot, perpChange, perpWithoutStats)
		relay(t, ex, "ETH_BTC", ethBTCSnapshot)
		exp := perpTicker
		exp.ExchangeName, exp.IndexPrice, exp.LastUpdated = ex.Name, 78290.6, time.UnixMilli(1789023749100)
		assert.Equal(t, &exp, relay(t, ex, "BTC-PERPETUAL", `"timestamp":1789023749100,"type":"change","index_price":78290.6`), "a change should merge onto its own instrument's ticker")
	})
	t.Run("a change after a snapshot the store refuses", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		require.ErrorIs(t, send(t, ex, "ETH-PERPETUAL", `"type":"snapshot","best_bid_price":2474,"best_ask_price":2474`), ticker.ErrBidEqualsAsk, "wsHandleData must reject a ticker the store refuses")
		assertNothingRelayed(t, ex)
		exp := &ticker.Price{ExchangeName: ex.Name, Pair: currency.NewPairWithDelimiter("ETH", "PERPETUAL", currency.DashDelimiter), AssetType: asset.Futures, Bid: 2474, Ask: 2474.05, LastUpdated: time.UnixMilli(1789023748900)}
		assert.Equal(t, exp, relay(t, ex, "ETH-PERPETUAL", `"timestamp":1789023748900,"type":"change","best_ask_price":2474.05`), "a change should merge onto a snapshot the store refused, which Deribit does not send again")
	})

	for _, tc := range []struct {
		name, instrument, data string
		err                    error
	}{
		{name: "a change with no snapshot before it to merge onto", instrument: "ETH-PERPETUAL", data: `"timestamp":1789023748827,"type":"change","mark_price":2474.47`, err: errNoTickerSnapshot},
		{name: "an instrument it cannot resolve", instrument: "ETH", data: `"type":"snapshot"`, err: errUnsupportedInstrumentFormat},
		{name: "a malformed ticker", instrument: "ETH-PERPETUAL", data: `"type":"snapshot","mark_price":"high"`, err: errMalformedNotification},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTestExchange(t)
			assert.ErrorIsf(t, send(t, ex, tc.instrument, tc.data), tc.err, "wsHandleData should reject %s", tc.name)
			assertNothingRelayed(t, ex)
			require.Truef(t, ex.incrementalTickersMtx.TryLock(), "wsHandleData must not keep the tickers locked after %s", tc.name)
			ex.incrementalTickersMtx.Unlock()
		})
	}
}

func TestWebsocketIncrementalTickerUnmarshal(t *testing.T) {
	t.Parallel()
	testReplyFields(t, map[string]WebsocketIncrementalTickerStats{
		`"volume_delayed":0.25`:           {VolumeDelayed: new(0.25)},
		`"volume_delayed_notional":20.5`:  {VolumeDelayedNotional: new(20.5)},
		`"volume_delayed_usd":21.75`:      {VolumeDelayedUSD: new(21.75)},
		`"volume_realtime":0.75`:          {VolumeRealtime: new(0.75)},
		`"volume_realtime_notional":60.5`: {VolumeRealtimeNotional: new(60.5)},
		`"volume_realtime_usd":62.25`:     {VolumeRealtimeUSD: new(62.25)},
	})
	testReplyFields(t, map[string]WebsocketIncrementalTicker{
		`"current_funding":0.0001`: {CurrentFunding: new(0.0001)},
		`"delivery_price":30001.5`: {DeliveryPrice: new(30001.5)},
		`"funding_8h":0.0002`:      {Funding8Hour: new(0.0002)},
		`"interest_value":0.0003`:  {InterestValue: new(0.0003)},
	})
	// A live snapshot from incremental_ticker.BTC-12SEP26-80000-C: the first message on the channel
	// carries the whole ticker
	const snapshot = `
{
  "timestamp": 1789101556714,
  "type": "snapshot",
  "state": "open",
  "stats": {"high": 0.0065, "low": 0.0008, "price_change": -80.0, "volume": 906.5, "volume_usd": 118930.6},
  "greeks": {"delta": 0.0924, "gamma": 8.0e-5, "vega": 7.13308, "theta": -90.84534, "rho": 0.21957},
  "index_price": 77086.35,
  "instrument_name": "BTC-12SEP26-80000-C",
  "last_price": 0.0013,
  "settlement_price": 0.00515494,
  "min_price": 0.0001,
  "max_price": 0.0215,
  "open_interest": 696.4,
  "mark_price": 0.0012,
  "interest_rate": 0.0,
  "estimated_delivery_price": 77086.35,
  "best_ask_price": 0.0014,
  "best_bid_price": 0.001,
  "mark_iv": 49.45,
  "bid_iv": 47.47,
  "ask_iv": 51.77,
  "underlying_price": 77092.18,
  "underlying_index": "BTC-12SEP26",
  "best_ask_amount": 106.5,
  "best_bid_amount": 38.0
}
`

	var x WebsocketIncrementalTicker
	require.NoError(t, json.Unmarshal([]byte(snapshot), &x), "Unmarshal must not error")
	exp := WebsocketIncrementalTicker{
		Type:           "snapshot",
		Timestamp:      types.Time(time.UnixMilli(1789101556714)),
		InstrumentName: "BTC-12SEP26-80000-C",
		Stats: WebsocketIncrementalTickerStats{
			High:        new(0.0065),
			Low:         new(0.0008),
			PriceChange: new(-80.0),
			Volume:      new(906.5),
			VolumeUSD:   new(118930.6),
		},
		Greeks: WebsocketIncrementalTickerGreeks{
			Delta: new(0.0924),
			Gamma: new(8.0e-5),
			Rho:   new(0.21957),
			Theta: new(-90.84534),
			Vega:  new(7.13308),
		},
		State:                  new("open"),
		UnderlyingIndex:        new("BTC-12SEP26"),
		BestBidPrice:           new(0.001),
		BestBidAmount:          new(38.0),
		BestAskPrice:           new(0.0014),
		BestAskAmount:          new(106.5),
		LastPrice:              new(0.0013),
		MarkPrice:              new(0.0012),
		IndexPrice:             new(77086.35),
		MinPrice:               new(0.0001),
		MaxPrice:               new(0.0215),
		EstimatedDeliveryPrice: new(77086.35),
		SettlementPrice:        new(0.00515494),
		UnderlyingPrice:        new(77092.18),
		OpenInterest:           new(696.4),
		BidImpliedVolatility:   new(47.47),
		AskImpliedVolatility:   new(51.77),
		MarkImpliedVolatility:  new(49.45),
		InterestRate:           new(0.0),
	}
	assert.Equal(t, exp, x, "WebsocketIncrementalTicker should unmarshal a snapshot correctly")

	// A live change from incremental_ticker.BTC-10SEP26-78000-P as its only bid was pulled: the side
	// arrives as an explicit 0, and everything that did not move is left out
	const change = `
{
  "type": "change",
  "timestamp": 1789026091615,
  "instrument_name": "BTC-10SEP26-78000-P",
  "best_bid_price": 0.0,
  "best_bid_amount": 0.0
}
`

	x = WebsocketIncrementalTicker{}
	require.NoError(t, json.Unmarshal([]byte(change), &x), "Unmarshal must not error")
	exp = WebsocketIncrementalTicker{
		Type:           "change",
		Timestamp:      types.Time(time.UnixMilli(1789026091615)),
		InstrumentName: "BTC-10SEP26-78000-P",
		BestBidPrice:   new(0.0),
		BestBidAmount:  new(0.0),
	}
	assert.Equal(t, exp, x, "WebsocketIncrementalTicker should leave every field a change omits nil")

	// A live snapshot from incremental_ticker.BTC-FS-30OCT26_2OCT26. A combo nobody has traded sends
	// its last price and range as null, which read as nil, and a spread can be priced below zero
	const combo = `
{
  "timestamp": 1789100704971,
  "type": "snapshot",
  "state": "open",
  "stats": {"high": null, "low": null, "price_change": null, "volume": 0.0, "volume_usd": 0.0, "volume_notional": 0.0},
  "index_price": 77061.95,
  "instrument_name": "BTC-FS-30OCT26_2OCT26",
  "last_price": null,
  "min_price": -56.0,
  "max_price": 579.0,
  "mark_price": 261.58,
  "combo_state": "active",
  "best_ask_price": 310.0,
  "best_bid_price": 220.0,
  "implied_ask": 282.5,
  "implied_bid": 247.5,
  "best_ask_amount": 3.0e5,
  "best_bid_amount": 3.25e5
}
`

	x = WebsocketIncrementalTicker{}
	require.NoError(t, json.Unmarshal([]byte(combo), &x), "Unmarshal must not error")
	exp = WebsocketIncrementalTicker{
		Type:           "snapshot",
		Timestamp:      types.Time(time.UnixMilli(1789100704971)),
		InstrumentName: "BTC-FS-30OCT26_2OCT26",
		Stats: WebsocketIncrementalTickerStats{
			Volume:         new(0.0),
			VolumeUSD:      new(0.0),
			VolumeNotional: new(0.0),
		},
		State:         new("open"),
		ComboState:    new("active"),
		BestBidPrice:  new(220.0),
		BestBidAmount: new(3.25e5),
		BestAskPrice:  new(310.0),
		BestAskAmount: new(3.0e5),
		MarkPrice:     new(261.58),
		IndexPrice:    new(77061.95),
		MinPrice:      new(-56.0),
		MaxPrice:      new(579.0),
		ImpliedBid:    new(247.5),
		ImpliedAsk:    new(282.5),
	}
	assert.Equal(t, exp, x, "WebsocketIncrementalTicker should read a null as nil")
}

func TestWebsocketIncrementalTickerTickerPrice(t *testing.T) {
	t.Parallel()
	pair := currency.NewPairWithDelimiter("BTC", "PERPETUAL", currency.DashDelimiter)
	state := &WebsocketIncrementalTicker{
		Timestamp:     types.Time(time.UnixMilli(1789023748046)),
		Stats:         WebsocketIncrementalTickerStats{High: new(79779.5), Low: new(77728.0), Volume: new(4662.27109873), VolumeUSD: new(367468920.0), VolumeNotional: new(367468920.0)},
		BestBidPrice:  new(78301.0),
		BestBidAmount: new(163420.0),
		LastPrice:     new(78301.0),
		MarkPrice:     new(78304.05),
		IndexPrice:    new(78291.88),
		OpenInterest:  new(863084480.0),
	}
	exp := &ticker.Price{
		ExchangeName: "Deribit",
		Pair:         pair,
		AssetType:    asset.Futures,
		LastUpdated:  time.UnixMilli(1789023748046),
		Bid:          78301,
		BidSize:      163420,
		Last:         78301,
		Close:        78301,
		High:         79779.5,
		Low:          77728,
		BaseVolume:   4662.27109873,
		QuoteVolume:  367468920,
		MarkPrice:    78304.05,
		IndexPrice:   78291.88,
		OpenInterest: 863084480,
	}
	assert.Equal(t, exp, state.tickerPrice("Deribit", pair, asset.Futures), "tickerPrice should map the merged state, leaving the ask the state lacks at zero")
	t.Run("an open interest with a fraction", func(t *testing.T) {
		t.Parallel()
		state := &WebsocketIncrementalTicker{OpenInterest: new(696.4)}
		assert.Equal(t, 696.4, state.tickerPrice("Deribit", pair, asset.Options).OpenInterest, "tickerPrice should keep the open interest's fraction")
	})
}

// Not parallel: its saving cases enable the process-wide trade database
func TestWebsocketHandleTrades(t *testing.T) {
	// Trimmed from live trades.BTC-PERPETUAL.100ms, trades.option.BTC.100ms and trades.option.any.100ms notifications
	const trades = `[{"timestamp":1792107442821,"price":82143.5,"direction":"buy","index_price":82119.59,"instrument_name":"BTC-PERPETUAL","trade_seq":306494199,"amount":10.0,"mark_price":82142.62,"tick_direction":0,"starbase_match_id":236633583815503872,"trade_id":"452873170","contracts":1.0,"starbase_timestamp":1792107442821580489},{"timestamp":1792107567601,"iv":41.34,"price":0.026,"direction":"sell","index_price":82119.46,"instrument_name":"BTC-16OCT26-80000-C","trade_seq":42,"amount":1.0,"mark_price":0.02624559,"tick_direction":2,"trade_id":"452873286","contracts":1.0},{"timestamp":1797901197850,"iv":59.83,"price":7.1e3,"direction":"buy","index_price":44998.73,"instrument_name":"BTC_USDC-26MAR27-48000-P","trade_seq":135,"amount":0.02,"mark_price":7120.9232662,"tick_direction":0,"starbase_match_id":260934353708658688,"trade_id":"USDC-194268288","contracts":0.02,"starbase_timestamp":1797901197850436133}]`
	perp := currency.NewPairWithDelimiter("BTC", "PERPETUAL", currency.DashDelimiter)
	option, err := currency.NewPairFromString("BTC-16OCT26-80000-C")
	require.NoError(t, err, "NewPairFromString must not error")
	linearOption, err := currency.NewPairFromString("BTC_USDC-26MAR27-48000-P")
	require.NoError(t, err, "NewPairFromString must not error for a linear option")

	ex := newTestExchange(t)
	ex.SetTradeFeedStatus(true)
	ex.SetSaveTradeDataStatus(false)
	require.NoError(t, ex.wsHandleTrades(t.Context(), notification("trades.future.BTC.100ms", trades)), "wsHandleTrades must not error")
	exp := []trade.Data{
		{TID: "452873170", Exchange: ex.Name, CurrencyPair: perp, AssetType: asset.Futures, Side: order.Buy, Price: 82143.5, Amount: 10, Timestamp: time.UnixMilli(1792107442821)},
		{TID: "452873286", Exchange: ex.Name, CurrencyPair: option, AssetType: asset.Options, Side: order.Sell, Price: 0.026, Amount: 1, Timestamp: time.UnixMilli(1792107567601)},
		{TID: "USDC-194268288", Exchange: ex.Name, CurrencyPair: linearOption, AssetType: asset.Options, Side: order.Buy, Price: 7100, Amount: 0.02, Timestamp: time.UnixMilli(1797901197850)},
	}
	for i := range exp {
		result := relayed(t, ex)
		t.Run(exp[i].TID, func(t *testing.T) {
			assert.Equalf(t, exp[i], result, "wsHandleTrades should relay trade %d", i)
		})
	}

	// A trade that cannot be converted is reported, and the rest still relayed
	err = ex.wsHandleTrades(t.Context(), notification("trades.future.any.100ms", `[{"instrument_name":"BTC","direction":"buy"},{"instrument_name":"BTC-PERPETUAL","direction":"sideways"},{"instrument_name":"BTC-PERPETUAL","direction":"sell","trade_id":"1","price":1,"amount":2,"timestamp":1792107442821}]`))
	assert.ErrorIs(t, err, errUnsupportedInstrumentFormat, "wsHandleTrades should report a trade whose instrument cannot be resolved")
	assert.ErrorIs(t, err, order.ErrSideIsInvalid, "wsHandleTrades should report a trade whose direction cannot be converted")
	assert.Equal(t, trade.Data{TID: "1", Exchange: ex.Name, CurrencyPair: perp, AssetType: asset.Futures, Side: order.Sell, Price: 1, Amount: 2, Timestamp: time.UnixMilli(1792107442821)}, relayed(t, ex), "wsHandleTrades should relay the trades it converts")
	assertNothingRelayed(t, ex)
	assert.ErrorIs(t, ex.wsHandleTrades(t.Context(), notification("trades.future.any.100ms", `{}`)), errMalformedNotification, "wsHandleTrades should reject malformed trades")

	disabled := newTestExchange(t)
	disabled.SetTradeFeedStatus(false)
	disabled.SetSaveTradeDataStatus(false)
	require.NoError(t, disabled.wsHandleTrades(t.Context(), notification("trades.future.BTC.100ms", trades)), "wsHandleTrades must not error with the trade feed off")
	assertNothingRelayed(t, disabled)
	t.Run("malformed, neither relayed nor saved", func(t *testing.T) {
		assert.NoError(t, disabled.wsHandleTrades(t.Context(), notification("trades.future.BTC.100ms", `{}`)), "wsHandleTrades should not decode trades it neither relays nor saves")
	})

	// The trade buffer holds trades for the process-wide database, so it is off while trades that could be saved are
	// passed on, and its configuration is put back once the test ends
	if previous := database.DB.GetConfig(); previous != nil {
		t.Cleanup(func() {
			assert.NoError(t, database.DB.SetConfig(previous), "SetConfig should put the database's configuration back")
		})
	}
	require.NoError(t, database.DB.SetConfig(new(database.Config)), "SetConfig must disable the database")
	t.Run("saved without a database", func(t *testing.T) {
		saving := newTestExchange(t)
		saving.SetTradeFeedStatus(false)
		saving.SetSaveTradeDataStatus(true)
		require.NoError(t, saving.wsHandleTrades(t.Context(), notification("trades.future.BTC.100ms", trades)), "wsHandleTrades must not error saving trades with the trade feed off")
		assertNothingRelayed(t, saving)
		assert.ErrorIs(t, saving.wsHandleTrades(t.Context(), notification("trades.future.BTC.100ms", `{}`)), errMalformedNotification, "wsHandleTrades should reject malformed trades it would save")
	})

	// With a database enabled the trade buffer refuses a trade without an amount or a time or, as a combo's may be, at a zero
	// price, and its refusal prints the trade passed to it
	combo, err := currency.NewPairFromString("ETH-FS-25DEC26_PERP")
	require.NoError(t, err, "NewPairFromString must not error for a combo")
	require.NoError(t, database.DB.SetConfig(&database.Config{Enabled: true}), "SetConfig must enable the database")
	for _, tc := range []struct {
		name       string
		tradeFeed  bool
		saveTrades bool
	}{
		{name: "saved with the trade feed off", saveTrades: true},
		{name: "saved with the trade feed on", tradeFeed: true, saveTrades: true},
		{name: "not saved", tradeFeed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ex := newTestExchange(t)
			ex.SetTradeFeedStatus(tc.tradeFeed)
			ex.SetSaveTradeDataStatus(tc.saveTrades)
			err := ex.wsHandleTrades(t.Context(), notification("trades.future.BTC.100ms", `[{"instrument_name":"BTC-PERPETUAL","direction":"buy","trade_id":"1","price":1,"timestamp":1792107442821},{"instrument_name":"ETH-FS-25DEC26_PERP","direction":"sell","trade_id":"ETH-2","price":0.0,"amount":493.0,"timestamp":1792107442822},{"instrument_name":"BTC-16OCT26-80000-C","direction":"sell","trade_id":"3","price":0.026,"amount":0.1}]`))
			if !tc.saveTrades {
				assert.NoError(t, err, "wsHandleTrades should not save trades with trade saving off")
			}
			exp := []trade.Data{
				{TID: "1", Exchange: ex.Name, CurrencyPair: perp, AssetType: asset.Futures, Side: order.Buy, Price: 1, Timestamp: time.UnixMilli(1792107442821)},
				{TID: "ETH-2", Exchange: ex.Name, CurrencyPair: combo, AssetType: asset.FutureCombo, Side: order.Sell, Amount: 493, Timestamp: time.UnixMilli(1792107442822)},
				{TID: "3", Exchange: ex.Name, CurrencyPair: option, AssetType: asset.Options, Side: order.Sell, Price: 0.026, Amount: 0.1},
			}
			if tc.saveTrades {
				var refused error
				for i := range exp {
					refused = common.AppendError(refused, fmt.Errorf("%s received invalid trade data: %+v", ex.Name, exp[i]))
				}
				assert.EqualError(t, err, refused.Error(), "wsHandleTrades should pass the whole of every trade to the trade buffer, in order")
			}
			if tc.tradeFeed {
				assert.Equal(t, []any{exp[0], exp[1], exp[2]}, []any{relayed(t, ex), relayed(t, ex), relayed(t, ex)}, "wsHandleTrades should relay every trade, in order, whether or not it is saved")
			}
			assertNothingRelayed(t, ex)
		})
	}
}

func TestWebsocketHandleCandle(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	const channel = "chart.trades.BTC-PERPETUAL.1"
	require.NoError(t, ex.wsHandleCandle(t.Context(), channel, notification(channel, `{"close":82143.0,"high":82149.5,"low":82143.0,"open":82145.0,"tick":1792107420000,"cost":64330.0,"volume":0.78312766}`)), "wsHandleCandle must not error")
	exp := kline.Item{
		Pair:     currency.NewPairWithDelimiter("BTC", "PERPETUAL", currency.DashDelimiter),
		Asset:    asset.Futures,
		Exchange: ex.Name,
		Interval: kline.OneMin,
		Candles: []kline.Candle{{
			Time:        time.UnixMilli(1792107420000),
			Open:        82145,
			High:        82149.5,
			Low:         82143,
			Close:       82143,
			Volume:      0.78312766,
			QuoteVolume: 64330,
		}},
	}
	assert.Equal(t, exp, relayed(t, ex), "wsHandleCandle should relay the candle, its cost as the quote volume, with the interval its channel's resolution names")
	t.Run("a candle closing between its low and its high", func(t *testing.T) {
		t.Parallel()
		between := newTestExchange(t)
		require.NoError(t, between.wsHandleCandle(t.Context(), channel, notification(channel, `{"close":44818.0,"high":44824.0,"low":44809.5,"open":44814.0,"tick":1797901860000,"cost":354790.0,"volume":7.91610229}`)), "wsHandleCandle must not error")
		item := exp
		item.Exchange = between.Name
		item.Candles = []kline.Candle{{Time: time.UnixMilli(1797901860000), Open: 44814, High: 44824, Low: 44809.5, Close: 44818, Volume: 7.91610229, QuoteVolume: 354790}}
		assert.Equal(t, item, relayed(t, between), "wsHandleCandle should relay each of the candle's prices in its place")
	})
	t.Run("a linear perpetual's candle, whose prices and cost have fractions", func(t *testing.T) {
		t.Parallel()
		linear := newTestExchange(t)
		const channel = "chart.trades.XRP_USDC-PERPETUAL.1"
		require.NoError(t, linear.wsHandleCandle(t.Context(), channel, notification(channel, `{"close":2.3145,"high":2.3151,"low":2.3137,"open":2.3139,"tick":1797901860000,"cost":4629.5,"volume":2000.5}`)), "wsHandleCandle must not error")
		item := exp
		item.Exchange, item.Pair = linear.Name, currency.NewPairWithDelimiter("XRP", "USDC-PERPETUAL", currency.UnderscoreDelimiter)
		item.Candles = []kline.Candle{{Time: time.UnixMilli(1797901860000), Open: 2.3139, High: 2.3151, Low: 2.3137, Close: 2.3145, Volume: 2000.5, QuoteVolume: 4629.5}}
		assert.Equal(t, item, relayed(t, linear), "wsHandleCandle should keep the candle's fractions")
	})

	// The refused channels run serially on ex, so a refusal that leaves something behind for the next fails
	for channel, expErr := range map[string]error{
		"chart.trades":                      errMalformedNotification,
		"chart.trades.BTC-PERPETUAL":        errMalformedNotification,
		"chart.trades.BTC-PERPETUAL.2":      kline.ErrUnsupportedInterval,
		"chart.trades.BTC-PERPETUAL.weekly": kline.ErrInvalidInterval,
		"chart.trades.BTC.1":                errUnsupportedInstrumentFormat,
	} {
		t.Run(channel, func(t *testing.T) {
			assert.ErrorIsf(t, ex.wsHandleCandle(t.Context(), channel, notification(channel, `{}`)), expErr, "wsHandleCandle should reject channel %s", channel)
			assertNothingRelayed(t, ex)
		})
	}
	assert.ErrorIs(t, ex.wsHandleCandle(t.Context(), channel, notification(channel, `[]`)), errMalformedNotification, "wsHandleCandle should reject a malformed candle")
	assertNothingRelayed(t, ex)
}

func TestResolutionToInterval(t *testing.T) {
	t.Parallel()
	for resolution, exp := range map[string]kline.Interval{
		"1": kline.OneMin, "3": kline.ThreeMin, "5": kline.FiveMin, "10": kline.TenMin, "15": kline.FifteenMin, "30": kline.ThirtyMin,
		"60": kline.OneHour, "120": kline.TwoHour, "180": kline.ThreeHour, "360": kline.SixHour, "720": kline.TwelveHour, "1D": kline.OneDay,
	} {
		t.Run(subtestName(resolution), func(t *testing.T) {
			t.Parallel()
			interval, err := resolutionToInterval(resolution)
			require.NoErrorf(t, err, "resolutionToInterval must not error for %s", resolution)
			assert.Equalf(t, exp, interval, "resolutionToInterval should convert %s", resolution)
		})
	}
	_, err := resolutionToInterval("2")
	assert.ErrorIs(t, err, kline.ErrUnsupportedInterval, "resolutionToInterval should reject a resolution Deribit does not serve")
	_, err = resolutionToInterval("1W")
	assert.ErrorIs(t, err, kline.ErrInvalidInterval, "resolutionToInterval should reject a resolution that is not a number of minutes")
}

func TestWebsocketHandlePerpetual(t *testing.T) { //nolint:tparallel // Its cases run serially on one exchange
	t.Parallel()
	ex := newTestExchange(t)
	// The cases run serially on ex, so each reads its own relay, and a refusal that leaves something behind for the next
	// fails
	for _, tc := range []struct{ channel, instrument string }{
		{channel: "perpetual.BTC-PERPETUAL.100ms", instrument: "BTC-PERPETUAL"},
		{channel: "perpetual.ETH_USDC-PERPETUAL.raw", instrument: "ETH_USDC-PERPETUAL"},
		{channel: "perpetual.BTC-PERPETUAL.agg2", instrument: "BTC-PERPETUAL"},
	} {
		t.Run(tc.channel, func(t *testing.T) {
			exp := &WebsocketPerpetualInterest{InstrumentName: tc.instrument, Timestamp: types.Time(time.UnixMilli(1792107433899)), IndexPrice: 82119.87, Interest: 3.70194509563518e-05}
			assertRelayedConcurrently(t, ex, exp, "wsHandlePerpetual should relay the interest rate with the perpetual its channel names", func(ctx context.Context) error {
				// Trimmed from a live perpetual.BTC-PERPETUAL.100ms notification
				return ex.wsHandlePerpetual(ctx, tc.channel, notification(tc.channel, `{"index_price":82119.87,"interest":3.70194509563518e-05,"timestamp":1792107433899}`))
			})
		})
	}
	for _, channel := range []string{"perpetual", "perpetual.BTC-PERPETUAL", "perpetual..100ms", "perpetual.BTC-PERPETUAL.100ms.", "perpetual.BTC-PERPETUAL.100ms.raw", "ticker.BTC-PERPETUAL.100ms"} {
		t.Run(channel, func(t *testing.T) {
			err := ex.wsHandlePerpetual(t.Context(), channel, notification(channel, `{}`))
			assert.ErrorIsf(t, err, errMalformedNotification, "wsHandlePerpetual should reject channel %s", channel)
			assert.ErrorContainsf(t, err, channel, "wsHandlePerpetual should name the channel %s it rejects", channel)
			assertNothingRelayed(t, ex)
		})
	}
	t.Run("malformed data", func(t *testing.T) {
		const channel = "perpetual.BTC-PERPETUAL.100ms"
		assert.ErrorIs(t, ex.wsHandlePerpetual(t.Context(), channel, notification(channel, `[]`)), errMalformedNotification, "wsHandlePerpetual should reject a malformed interest rate")
		assertNothingRelayed(t, ex)
	})
}

func TestWebsocketHandlePriceRanking(t *testing.T) { //nolint:tparallel // Its cases run serially on one exchange
	t.Parallel()
	ex := newTestExchange(t)
	// The cases run serially on ex, so each reads its own relay, and a refusal that leaves something behind for the next
	// fails
	for _, tc := range []struct{ channel, index string }{
		{channel: "deribit_price_ranking.btc_usd", index: "btc_usd"},
		{channel: "deribit_price_ranking.eth_usdc", index: "eth_usdc"},
		{channel: "deribit_price_ranking.drbfix-btc_usdc", index: "drbfix-btc_usdc"},
	} {
		t.Run(tc.channel, func(t *testing.T) {
			exp := &WebsocketPriceRankings{
				IndexName: tc.index,
				Components: []WebsocketPriceRanking{
					{Identifier: "binance", Timestamp: types.Time(time.UnixMilli(1792107431589)), OriginalPrice: 82134.55, Price: 82134.55},
					{Identifier: "coinbase", Enabled: true, Timestamp: types.Time(time.UnixMilli(1792107433000)), OriginalPrice: 82120.08, Price: 82120.08, Weight: 20},
				},
			}
			assertRelayedConcurrently(t, ex, exp, "wsHandlePriceRanking should relay the component exchanges' prices with the index its channel names", func(ctx context.Context) error {
				// Trimmed from a live deribit_price_ranking.btc_usd notification
				return ex.wsHandlePriceRanking(ctx, tc.channel, notification(tc.channel, `[{"enabled":false,"timestamp":1792107431589,"identifier":"binance","price":82134.55,"weight":0.0,"original_price":82134.55},{"enabled":true,"timestamp":1792107433000,"identifier":"coinbase","price":82120.08,"weight":20.0,"original_price":82120.08}]`))
			})
		})
	}
	for _, channel := range []string{"deribit_price_ranking", "deribit_price_ranking.", "deribit_price_ranking.btc_usd.", "deribit_price_ranking.btc_usd.100ms", "deribit_price_index.btc_usd"} {
		t.Run(channel, func(t *testing.T) {
			err := ex.wsHandlePriceRanking(t.Context(), channel, notification(channel, `[]`))
			assert.ErrorIsf(t, err, errMalformedNotification, "wsHandlePriceRanking should reject channel %s", channel)
			assert.ErrorContainsf(t, err, channel, "wsHandlePriceRanking should name the channel %s it rejects", channel)
			assertNothingRelayed(t, ex)
		})
	}
	t.Run("malformed data", func(t *testing.T) {
		const channel = "deribit_price_ranking.btc_usd"
		assert.ErrorIs(t, ex.wsHandlePriceRanking(t.Context(), channel, notification(channel, `{}`)), errMalformedNotification, "wsHandlePriceRanking should reject malformed prices")
		assertNothingRelayed(t, ex)
	})
}

func TestWebsocketHandleEstimatedExpirationPrice(t *testing.T) { //nolint:tparallel // Its cases run serially on one exchange
	t.Parallel()
	ex := newTestExchange(t)
	// The cases run serially on ex, so each reads its own relay, and a refusal that leaves something behind for the next
	// fails
	for _, tc := range []struct{ channel, index string }{
		{channel: "estimated_expiration_price.btc_usd", index: "btc_usd"},
		{channel: "estimated_expiration_price.eth_usdc", index: "eth_usdc"},
		{channel: "estimated_expiration_price.drbfix-btc_usdc", index: "drbfix-btc_usdc"},
	} {
		t.Run(tc.channel, func(t *testing.T) {
			exp := &WebsocketEstimatedExpirationPrice{IndexName: tc.index, Timestamp: types.Time(time.UnixMilli(1792107436016)), TimeToExpiry: types.DurationSeconds(30164 * time.Second), Price: 82119.57}
			assertRelayedConcurrently(t, ex, exp, "wsHandleEstimatedExpirationPrice should relay the price with the index its channel names", func(ctx context.Context) error {
				// Trimmed from a live estimated_expiration_price.btc_usd notification
				return ex.wsHandleEstimatedExpirationPrice(ctx, tc.channel, notification(tc.channel, `{"seconds":30164,"timestamp":1792107436016,"price":82119.57,"is_estimated":false}`))
			})
		})
	}
	for _, channel := range []string{"estimated_expiration_price", "estimated_expiration_price.", "estimated_expiration_price.btc_usd.", "estimated_expiration_price.btc_usd.100ms", "deribit_price_index.btc_usd"} {
		t.Run(channel, func(t *testing.T) {
			err := ex.wsHandleEstimatedExpirationPrice(t.Context(), channel, notification(channel, `{}`))
			assert.ErrorIsf(t, err, errMalformedNotification, "wsHandleEstimatedExpirationPrice should reject channel %s", channel)
			assert.ErrorContainsf(t, err, channel, "wsHandleEstimatedExpirationPrice should name the channel %s it rejects", channel)
			assertNothingRelayed(t, ex)
		})
	}
	t.Run("malformed data", func(t *testing.T) {
		const channel = "estimated_expiration_price.btc_usd"
		assert.ErrorIs(t, ex.wsHandleEstimatedExpirationPrice(t.Context(), channel, notification(channel, `[]`)), errMalformedNotification, "wsHandleEstimatedExpirationPrice should reject a malformed price")
		assertNothingRelayed(t, ex)
	})
}

func TestChannelParams(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		channel     string
		channelName string
		count       int
		exp         []string
	}{
		{name: "one parameter", channel: "deribit_price_ranking.btc_usd", channelName: ChannelPriceRanking, count: 1, exp: []string{"btc_usd"}},
		{name: "two parameters", channel: "perpetual.BTC-PERPETUAL.100ms", channelName: ChannelPerpetual, count: 2, exp: []string{"BTC-PERPETUAL", "100ms"}},
		{name: "three parameters", channel: "trades.future.BTC.100ms", channelName: ChannelTrades, count: 3, exp: []string{"future", "BTC", "100ms"}},
		{name: "a channel name with a dot", channel: "chart.trades.BTC-PERPETUAL.1", channelName: ChannelChartTrades, count: 2, exp: []string{"BTC-PERPETUAL", "1"}},
		{name: "the channel alone", channel: "deribit_price_ranking", channelName: ChannelPriceRanking, count: 1},
		{name: "an empty parameter", channel: "deribit_price_ranking.", channelName: ChannelPriceRanking, count: 1},
		{name: "an empty first parameter", channel: "perpetual..100ms", channelName: ChannelPerpetual, count: 2},
		{name: "an empty last parameter", channel: "perpetual.BTC-PERPETUAL.", channelName: ChannelPerpetual, count: 2},
		{name: "an empty middle parameter", channel: "trades.future..100ms", channelName: ChannelTrades, count: 3},
		{name: "a trailing dot after the last parameter", channel: "perpetual.BTC-PERPETUAL.100ms.", channelName: ChannelPerpetual, count: 2},
		{name: "a doubled dot between parameters", channel: "perpetual.BTC-PERPETUAL..100ms", channelName: ChannelPerpetual, count: 2},
		{name: "too few parameters", channel: "perpetual.BTC-PERPETUAL", channelName: ChannelPerpetual, count: 2},
		{name: "too many parameters", channel: "deribit_price_ranking.btc_usd.100ms", channelName: ChannelPriceRanking, count: 1},
		{name: "another channel", channel: "deribit_price_index.btc_usd", channelName: ChannelPriceRanking, count: 1},
		{name: "a longer channel name", channel: "deribit_price_rankings.btc_usd", channelName: ChannelPriceRanking, count: 1},
		{name: "another channel containing the channel name", channel: "user.trades.BTC-PERPETUAL.raw", channelName: ChannelTrades, count: 2},
		{name: "another channel sharing the channel name's first part", channel: "user.trades.BTC-PERPETUAL.raw", channelName: ChannelUserOrders, count: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params, err := channelParams(tc.channel, tc.channelName, tc.count)
			if tc.exp == nil {
				assert.ErrorIsf(t, err, errMalformedNotification, "channelParams should reject %s", tc.channel)
				assert.ErrorContainsf(t, err, tc.channel, "channelParams should name the channel %s it rejects", tc.channel)
				return
			}
			require.NoErrorf(t, err, "channelParams must not error for %s", tc.channel)
			assert.Equalf(t, tc.exp, params, "channelParams should return the parameters %s names", tc.channel)
		})
	}
}
