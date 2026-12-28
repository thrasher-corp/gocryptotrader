package orderbook

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
)

func newSnapshot(length int) *Book {
	return &Book{
		Bids:         newBids(length),
		Asks:         newAsks(length, length),
		LastUpdated:  time.Now(),
		LastPushed:   time.Now(),
		LastUpdateID: 1,
	}
}

func newBids(length int) Levels {
	bids := make(Levels, length)
	for i := range length {
		bids[i] = Level{Price: 1337 - float64(i), Amount: 1, ID: int64(i + 1)}
	}
	return bids
}

func newAsks(idOffset, length int) Levels {
	asks := make(Levels, length)
	for i := range length {
		asks[i] = Level{Price: 1338 + float64(i), Amount: 1, ID: int64(i + 1 + idOffset)}
	}
	return asks
}

func TestProcessUpdate(t *testing.T) {
	t.Parallel()
	d := NewDepth(id)
	require.NoError(t, d.LoadSnapshot(newSnapshot(69)))
	assert.ErrorIs(t, d.ProcessUpdate(&Update{}), ErrEmptyUpdate)
	assert.ErrorIs(t, d.ProcessUpdate(&Update{AllowEmpty: true}), ErrEmptyUpdate, "exercise validation error return from last ProcessUpdate call which invalidates the orderbook")
	require.NoError(t, d.LoadSnapshot(newSnapshot(20)))
	assert.NoError(t, d.ProcessUpdate(&Update{UpdateTime: time.Now(), Asks: Levels{{Price: 1337.5, Amount: 69420, ID: 69420}}, SkipOutOfOrderLastUpdateID: true}))
	ob, err := d.Retrieve()
	require.NoError(t, err)
	assert.NotEqual(t, int64(69420), ob.Asks[0].ID, "Update above should skip insertion")
	d.options.restSnapshot = true // Simulate the snapshot has been loaded from REST
	err = d.ProcessUpdate(&Update{UpdateTime: time.Now(), Asks: Levels{{Price: 1337.5, Amount: 69420, ID: 69420}}})
	assert.ErrorIs(t, err, errRESTSnapshot)

	require.NoError(t, d.LoadSnapshot(newSnapshot(20)))
	err = d.ProcessUpdate(&Update{Asks: Levels{{Price: 1337.5, Amount: 69420, ID: 69420}}})
	assert.ErrorIs(t, err, ErrLastUpdatedNotSet)

	require.NoError(t, d.LoadSnapshot(newSnapshot(20)))
	err = d.ProcessUpdate(&Update{Action: ActionType(1), UpdateTime: time.Now(), Asks: Levels{{Price: 1337.5, Amount: 69420, ID: 69420}}})
	assert.ErrorIs(t, err, errInvalidAction, "ProcessUpdate should reject the retired insert action value")

	require.NoError(t, d.LoadSnapshot(newSnapshot(20)))
	d.validateOrderbook = true
	d.askLevels.Levels[0].Amount = 0
	err = d.ProcessUpdate(&Update{UpdateTime: time.Now(), Asks: Levels{{Price: 1337.5, Amount: 69420, ID: 69420}}})
	assert.ErrorIs(t, err, errAmountInvalid)

	require.NoError(t, d.LoadSnapshot(newSnapshot(20)))
	err = d.ProcessUpdate(&Update{UpdateTime: time.Now(), Asks: Levels{{Price: 1337.5, Amount: 69420, ID: 69420}}})
	require.NoError(t, err)

	require.NoError(t, d.LoadSnapshot(newSnapshot(20)))
	err = d.ProcessUpdate(&Update{UpdateTime: time.Now(), Asks: Levels{{Price: 1337.5, Amount: 69420, ID: 69420}}, ExpectedChecksum: 1337})
	require.ErrorIs(t, err, errChecksumGeneratorUnset)

	require.NoError(t, d.LoadSnapshot(newSnapshot(20)))
	err = d.ProcessUpdate(&Update{UpdateTime: time.Now(), Asks: Levels{{Price: 1337.5, Amount: 69420, ID: 69420}}, ExpectedChecksum: 1337, GenerateChecksum: func(*Book) uint32 { return 1336 }})
	require.ErrorIs(t, err, errChecksumMismatch)

	require.NoError(t, d.LoadSnapshot(newSnapshot(20)))
	err = d.ProcessUpdate(&Update{UpdateTime: time.Now(), Asks: Levels{{Price: 1337.5, Amount: 69420, ID: 69420}}, ExpectedChecksum: 1337, GenerateChecksum: func(*Book) uint32 { return 1337 }})
	require.NoError(t, err)

	require.NoError(t, d.LoadSnapshot(newSnapshot(20)))
	d.askLevels.Levels[0].Amount = 0
	d.validateOrderbook = false // Disable verification
	err = d.ProcessUpdate(&Update{UpdateTime: time.Now(), Asks: Levels{{Price: 1337.5, Amount: 69420, ID: 69420}}, ExpectedChecksum: 1337, GenerateChecksum: func(*Book) uint32 { return 1337 }})
	require.NoError(t, err, "must not error when ValidateOrderbook is false")

	for _, a := range asset.Supported() {
		t.Run(a.String()+" at a zero price", func(t *testing.T) {
			t.Parallel()
			below, above := Level{Price: -1, Amount: 1}, Level{Price: 1, Amount: 1}
			newDepth := func(t *testing.T, bids, asks Levels) *Depth {
				t.Helper()
				d := NewDepth(id)
				d.AssignOptions(&Book{Exchange: "TestExchange", Pair: currency.NewBTCUSD(), Asset: a, ValidateOrderbook: true})
				require.NoError(t, d.LoadSnapshot(&Book{Bids: bids, Asks: asks, LastUpdated: time.Now()}), "LoadSnapshot must not error")
				return d
			}

			if a != asset.FutureCombo && a != asset.OptionCombo && a != asset.Spread {
				for side, u := range map[string]*Update{"bid": {Bids: Levels{{Amount: 2}}}, "ask": {Asks: Levels{{Amount: 2}}}} {
					t.Run("insert "+side, func(t *testing.T) {
						t.Parallel()
						u.UpdateTime = time.Now()
						d := newDepth(t, Levels{below}, Levels{above})
						assert.ErrorIsf(t, d.ProcessUpdate(u), ErrPriceZero, "ProcessUpdate should refuse a zero %s for %s", side, a)
						assert.Falsef(t, d.IsValid(), "ProcessUpdate should invalidate a %s book given a zero %s", a, side)
					})
				}
				return
			}

			for _, tc := range []struct {
				name             string
				bids, asks       Levels
				update           Update
				expBids, expAsks Levels
			}{
				{name: "insert bid", bids: Levels{below}, asks: Levels{above}, update: Update{Bids: Levels{{Amount: 2}}}, expBids: Levels{{Amount: 2}, below}, expAsks: Levels{above}},
				{name: "insert ask", bids: Levels{below}, asks: Levels{above}, update: Update{Asks: Levels{{Amount: 2}}}, expBids: Levels{below}, expAsks: Levels{{Amount: 2}, above}},
				{name: "amend bid", bids: Levels{{Amount: 2}, below}, asks: Levels{above}, update: Update{Bids: Levels{{Amount: 3}}}, expBids: Levels{{Amount: 3}, below}, expAsks: Levels{above}},
				{name: "move bid to asks", bids: Levels{{Amount: 2}, below}, asks: Levels{above}, update: Update{Bids: Levels{{}}, Asks: Levels{{Amount: 4}}}, expBids: Levels{below}, expAsks: Levels{{Amount: 4}, above}},
				{name: "delete ask", bids: Levels{below}, asks: Levels{{Amount: 2}, above}, update: Update{Asks: Levels{{}}}, expBids: Levels{below}, expAsks: Levels{above}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					tc.update.UpdateTime = time.Now()
					d := newDepth(t, tc.bids, tc.asks)
					require.NoErrorf(t, d.ProcessUpdate(&tc.update), "ProcessUpdate must accept a zero price for %s", a)
					b, err := d.Retrieve()
					require.NoError(t, err, "Retrieve must not error")
					assert.Equal(t, tc.expBids, b.Bids, "bids should be correct after the update")
					assert.Equal(t, tc.expAsks, b.Asks, "asks should be correct after the update")
				})
			}
		})
	}
}

func TestUpdate(t *testing.T) {
	t.Parallel()
	d := NewDepth(id)

	require.NoError(t, d.LoadSnapshot(newSnapshot(20)))
	err := d.update(&Update{})
	assert.ErrorIs(t, err, errInvalidAction, "update should error correctly")

	err = d.update(&Update{Action: ActionType(1)})
	assert.ErrorIs(t, err, errInvalidAction, "Depth.update should reject the retired insert action value")

	err = d.update(&Update{Action: UpdateAction, UpdateTime: time.Now(), Asks: Levels{{Price: 1338, Amount: 69420, ID: 69420}}})
	assert.ErrorIs(t, err, errUpdateFailed, "update should error correctly")
	assert.ErrorContains(t, err, "Update")
	err = d.update(&Update{Action: UpdateAction, UpdateTime: time.Now(), Asks: Levels{{Price: 1338, Amount: 69420, ID: 21}}})
	assert.NoError(t, err, "update should not error")
	ob, err := d.Retrieve()
	require.NoError(t, err)
	assert.Equal(t, 69420.0, ob.Asks[0].Amount, "First ask amount should be correct")

	require.NoError(t, d.LoadSnapshot(newSnapshot(20)))
	err = d.update(&Update{Action: DeleteAction, UpdateTime: time.Now(), Asks: Levels{{Price: 1338, Amount: 1, ID: 69420}}})
	assert.ErrorIs(t, err, errDeleteFailed, "update should error correctly")
	assert.ErrorContains(t, err, "Delete")
	err = d.update(&Update{Action: DeleteAction, UpdateTime: time.Now(), Asks: Levels{{ID: 21}}})
	assert.NoError(t, err, "update should not error")
	ob, err = d.Retrieve()
	require.NoError(t, err)
	assert.NotEqual(t, 21, ob.Asks[0].ID, "Ask element should be deleted")
	assert.Len(t, ob.Asks, 19, "Asks length should be correct")

	require.NoError(t, d.LoadSnapshot(newSnapshot(20)))
	err = d.update(&Update{Action: UpdateOrInsertAction, UpdateTime: time.Now(), Asks: Levels{{Price: 1338, Amount: 0, ID: 21}}})
	assert.ErrorIs(t, err, errUpdateFailed, "update should error correctly")
	assert.ErrorContains(t, err, "UpdateOrInsert")
	err = d.update(&Update{Action: UpdateOrInsertAction, UpdateTime: time.Now(), Asks: Levels{{Price: 1337.5, Amount: 1, ID: 69420}}})
	assert.NoError(t, err, "update should not error")
	ob, err = d.Retrieve()
	require.NoError(t, err)
	assert.Equal(t, int64(69420), ob.Asks[0].ID, "First ask ID should be correct")
}

func TestUpdateBidAskByID(t *testing.T) {
	t.Parallel()
	d := NewDepth(id)
	err := d.LoadSnapshot(&Book{Bids: Levels{{Price: 1337, Amount: 1, ID: 1}}, Asks: Levels{{Price: 1337, Amount: 10, ID: 2}}, LastUpdated: time.Now(), LastPushed: time.Now()})
	assert.NoError(t, err, "LoadSnapshot should not error")

	updates := &Update{
		Bids: Levels{{Price: 1337, Amount: 2, ID: 1}},
		Asks: Levels{{Price: 1337, Amount: 2, ID: 2}},
	}

	err = d.updateBidAskByID(updates)
	assert.ErrorIs(t, err, ErrLastUpdatedNotSet, "UpdateBidAskByID should error correctly")

	updates.UpdateTime = time.Now()
	err = d.updateBidAskByID(updates)
	assert.NoError(t, err, "UpdateBidAskByID should not error")

	ob, err := d.Retrieve()
	assert.NoError(t, err, "Retrieve should not error")
	assert.Equal(t, 2.0, ob.Asks[0].Amount, "First ask amount should be correct")
	assert.Equal(t, 2.0, ob.Bids[0].Amount, "First bid amount should be correct")

	updates = &Update{
		Bids:       Levels{{Price: 1337, Amount: 2, ID: 666}},
		UpdateTime: time.Now(),
	}
	// random unmatching IDs
	err = d.updateBidAskByID(updates)
	assert.ErrorIs(t, err, errIDCannotBeMatched, "UpdateBidAskByID should error correctly")

	updates = &Update{
		Asks:       Levels{{Price: 1337, Amount: 2, ID: 69}},
		UpdateTime: time.Now(),
	}
	err = d.updateBidAskByID(updates)
	assert.ErrorIs(t, err, errIDCannotBeMatched, "UpdateBidAskByID should error correctly")
}

func TestDelete(t *testing.T) {
	t.Parallel()
	d := NewDepth(id)
	err := d.LoadSnapshot(&Book{Bids: Levels{{Price: 1337, Amount: 1, ID: 1}}, Asks: Levels{{Price: 1337, Amount: 10, ID: 2}}, LastUpdated: time.Now(), LastPushed: time.Now()})
	assert.NoError(t, err, "LoadSnapshot should not error")

	updates := &Update{
		Bids: Levels{{Price: 1337, Amount: 2, ID: 1}},
		Asks: Levels{{Price: 1337, Amount: 2, ID: 2}},
	}

	err = d.delete(updates, false)
	assert.ErrorIs(t, err, ErrLastUpdatedNotSet, "delete should error correctly")

	updates.UpdateTime = time.Now()
	err = d.delete(updates, false)
	assert.NoError(t, err, "delete should not error")

	ob, err := d.Retrieve()
	assert.NoError(t, err, "Retrieve should not error")
	assert.Empty(t, ob.Asks, "Asks should be empty")
	assert.Empty(t, ob.Bids, "Bids should be empty")

	updates = &Update{
		Bids:       Levels{{Price: 1337, Amount: 2, ID: 1}},
		UpdateTime: time.Now(),
	}
	err = d.delete(updates, false)
	assert.ErrorIs(t, err, errIDCannotBeMatched, "delete should error correctly")

	updates = &Update{
		Asks:       Levels{{Price: 1337, Amount: 2, ID: 2}},
		UpdateTime: time.Now(),
	}
	err = d.delete(updates, false)
	assert.ErrorIs(t, err, errIDCannotBeMatched, "delete should error correctly")

	updates = &Update{
		Asks:       Levels{{Price: 1337, Amount: 2, ID: 2}},
		UpdateTime: time.Now(),
	}
	err = d.delete(updates, true)
	assert.NoError(t, err, "delete should not error")
}

func TestUpdateOrInsert(t *testing.T) {
	t.Parallel()
	d := NewDepth(id)
	err := d.LoadSnapshot(&Book{Bids: Levels{{Price: 1337, Amount: 1, ID: 1}}, Asks: Levels{{Price: 1337, Amount: 10, ID: 2}}, LastUpdated: time.Now(), LastPushed: time.Now()})
	assert.NoError(t, err, "LoadSnapshot should not error")

	updates := &Update{
		Bids: Levels{{Price: 1338, Amount: 0, ID: 3}},
		Asks: Levels{{Price: 1336, Amount: 2, ID: 4}},
	}
	err = d.updateOrInsert(updates)
	assert.ErrorIs(t, err, ErrLastUpdatedNotSet, "updateOrInsert should error correctly")

	updates.UpdateTime = time.Now()
	err = d.updateOrInsert(updates)
	assert.ErrorIs(t, err, errAmountCannotBeLessOrEqualToZero, "updateOrInsert should error correctly")

	err = d.LoadSnapshot(&Book{Bids: Levels{{Price: 1337, Amount: 1, ID: 1}}, Asks: Levels{{Price: 1337, Amount: 10, ID: 2}}, LastUpdated: time.Now(), LastPushed: time.Now()})
	assert.NoError(t, err, "LoadSnapshot should not error")

	updates = &Update{
		Bids:       Levels{{Price: 1338, Amount: 2, ID: 3}},
		Asks:       Levels{{Price: 1336, Amount: 0, ID: 4}},
		UpdateTime: time.Now(),
	}
	err = d.updateOrInsert(updates)
	assert.ErrorIs(t, err, errAmountCannotBeLessOrEqualToZero, "updateOrInsert should error correctly")

	err = d.LoadSnapshot(&Book{Bids: Levels{{Price: 1337, Amount: 1, ID: 1}}, Asks: Levels{{Price: 1337, Amount: 10, ID: 2}}, LastUpdated: time.Now(), LastPushed: time.Now()})
	assert.NoError(t, err, "LoadSnapshot should not error")

	updates = &Update{
		Bids:       Levels{{Price: 1338, Amount: 2, ID: 3}},
		Asks:       Levels{{Price: 1336, Amount: 2, ID: 4}},
		UpdateTime: time.Now(),
	}
	err = d.updateOrInsert(updates)
	assert.NoError(t, err, "updateOrInsert should not error")

	ob, err := d.Retrieve()
	assert.NoError(t, err, "Retrieve should not error")
	assert.Len(t, ob.Asks, 2, "Should have correct Asks")
	assert.Len(t, ob.Bids, 2, "Should have correct Bids")
}

func TestUpdateBidAskByPrice(t *testing.T) {
	t.Parallel()
	d := NewDepth(id)
	err := d.LoadSnapshot(&Book{Bids: Levels{{Price: 1337, Amount: 1, ID: 1}}, Asks: Levels{{Price: 1338, Amount: 10, ID: 2}}, LastUpdated: time.Now(), LastPushed: time.Now()})
	assert.NoError(t, err, "LoadSnapshot should not error")

	err = d.updateBidAskByPrice(&Update{})
	assert.ErrorIs(t, err, ErrLastUpdatedNotSet, "UpdateBidAskByPrice should error correctly")

	err = d.updateBidAskByPrice(&Update{UpdateTime: time.Now()})
	assert.NoError(t, err, "UpdateBidAskByPrice should not error")

	updates := &Update{
		Bids:       Levels{{Price: 1337, Amount: 2, ID: 1}},
		Asks:       Levels{{Price: 1338, Amount: 3, ID: 2}},
		UpdateID:   1,
		UpdateTime: time.Now(),
	}
	err = d.updateBidAskByPrice(updates)
	assert.NoError(t, err, "UpdateBidAskByPrice should not error")

	ob, err := d.Retrieve()
	assert.NoError(t, err, "Retrieve should not error")
	assert.Equal(t, 3.0, ob.Asks[0].Amount, "Asks amount should be correct")
	assert.Equal(t, 2.0, ob.Bids[0].Amount, "Bids amount should be correct")

	updates = &Update{
		Bids:       Levels{{Price: 1337, Amount: 0, ID: 1}},
		Asks:       Levels{{Price: 1338, Amount: 0, ID: 2}},
		UpdateID:   2,
		UpdateTime: time.Now(),
	}
	err = d.updateBidAskByPrice(updates)
	assert.NoError(t, err, "UpdateBidAskByPrice should not error")

	askLen, err := d.GetAskLength()
	assert.NoError(t, err, "GetAskLength should not error")
	assert.Zero(t, askLen, "Ask Length should be correct")

	bidLen, err := d.GetBidLength()
	assert.NoError(t, err, "GetBidLength should not error")
	assert.Zero(t, bidLen, "Bid Length should be correct")
}

func TestString(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		action   ActionType
		expected string
	}{
		{action: UpdateAction, expected: "Update"},
		{action: UpdateOrInsertAction, expected: "UpdateOrInsert"},
		{action: DeleteAction, expected: "Delete"},
		{action: UnknownAction, expected: "Unknown"},
		{action: ActionType(1), expected: "Unknown(1)"},
		{action: ActionType(69), expected: "Unknown(69)"},
	} {
		t.Run(tc.expected, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.expected, tc.action.String(), "ActionType.String should return the correct value")
		})
	}
}

func TestActionTypeValues(t *testing.T) {
	t.Parallel()
	assert.Equal(t, UpdateOrInsertAction, ActionType(2), "UpdateOrInsertAction should preserve its numeric value")
	assert.Equal(t, UpdateAction, ActionType(3), "UpdateAction should preserve its numeric value")
	assert.Equal(t, DeleteAction, ActionType(4), "DeleteAction should preserve its numeric value")
}
