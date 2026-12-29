package orderbook

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
	t.Run("a book that has passed validation", func(t *testing.T) {
		t.Parallel()
		// validated returns a depth holding levels without IDs that an update by price has left valid
		validated := func(t *testing.T, options *Book) *Depth {
			t.Helper()
			options.ValidateOrderbook = true
			d := NewDepth(id)
			d.AssignOptions(options)
			require.NoError(t, d.LoadSnapshot(&Book{
				Bids:        Levels{{Price: 2, Amount: 1, Period: 1, StrPrice: "2", StrAmount: "1"}, {Price: 1, Amount: 1, Period: 1, StrPrice: "1", StrAmount: "1"}},
				Asks:        Levels{{Price: 3, Amount: 1, Period: 1, StrPrice: "3", StrAmount: "1"}, {Price: 4, Amount: 1, Period: 1, StrPrice: "4", StrAmount: "1"}},
				LastUpdated: time.Now(),
			}), "LoadSnapshot must not error")
			require.NoError(t, d.ProcessUpdate(&Update{UpdateTime: time.Now(), Bids: Levels{{Price: 2, Amount: 5, Period: 1, StrPrice: "2", StrAmount: "5"}}}), "ProcessUpdate must not error")
			require.True(t, d.validated, "ProcessUpdate must record that the levels are valid")
			return d
		}
		for side, update := range map[string]*Update{
			"bids": {UpdateTime: time.Now(), AllowEmpty: true, Bids: Levels{{Price: 2}, {Price: 1}}},
			"asks": {UpdateTime: time.Now(), AllowEmpty: true, Asks: Levels{{Price: 3}, {Price: 4}}},
		} {
			t.Run("is checked whole again without "+side, func(t *testing.T) {
				t.Parallel()
				d := validated(t, new(Book))
				require.NoError(t, d.ProcessUpdate(update), "ProcessUpdate must not error")
				assert.False(t, d.validated, "ProcessUpdate should not check levels alone, which only a book with both sides uses")
			})
		}
		for _, tc := range []struct {
			name    string
			options Book
			level   Level
			err     error
		}{
			{"takes a valid level", Book{}, Level{Price: 1.5, Amount: 1}, nil},
			{"deletes a level", Book{}, Level{Price: 1}, nil},
			{"refuses a zero price", Book{}, Level{Amount: 1}, ErrPriceZero},
			{"refuses a price that is not a number", Book{}, Level{Price: math.NaN(), Amount: 1}, errPriceNaN},
			{"refuses a funding rate without a period", Book{IsFundingRate: true}, Level{Price: 1.5, Amount: 1}, errPeriodUnset},
			{"refuses a level without its checksum text", Book{ChecksumStringRequired: true}, Level{Price: 1.5, Amount: 1}, errChecksumStringNotSet},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				for _, side := range []func(*Update, Levels){func(u *Update, l Levels) { u.Bids = l }, func(u *Update, l Levels) { u.Asks = l }} {
					d := validated(t, &tc.options)
					u := &Update{UpdateTime: time.Now()}
					side(u, Levels{tc.level})
					assert.ErrorIs(t, d.ProcessUpdate(u), tc.err, "ProcessUpdate should validate the level it is given")
				}
			})
		}

		t.Run("still has its checksum compared", func(t *testing.T) {
			t.Parallel()
			d := validated(t, new(Book))
			assert.ErrorIs(t, d.ProcessUpdate(&Update{UpdateTime: time.Now(), Bids: Levels{{Price: 1, Amount: 2}}, ExpectedChecksum: 1, GenerateChecksum: func(*Book) uint32 { return 2 }}), errChecksumMismatch, "ProcessUpdate should compare the checksum of a book it need not check whole")
		})

		t.Run("is validated again once its options change", func(t *testing.T) {
			t.Parallel()
			d := validated(t, &Book{})
			d.AssignOptions(&Book{ValidateOrderbook: true, IDAlignment: true})
			d.bidLevels.Levels[0].ID = 1
			assert.ErrorIs(t, d.ProcessUpdate(&Update{UpdateTime: time.Now(), Bids: Levels{{Price: 1, Amount: 2}}}), errIDOutOfOrder, "ProcessUpdate should validate the levels under the new options")
		})

		t.Run("is validated again once a snapshot replaces it", func(t *testing.T) {
			t.Parallel()
			d := validated(t, &Book{})
			require.NoError(t, d.LoadSnapshot(&Book{Bids: Levels{{Price: 1, Amount: 1}, {Price: 2, Amount: 1}}, Asks: Levels{{Price: 3, Amount: 1}}, LastUpdated: time.Now()}), "LoadSnapshot must not error")
			assert.ErrorIs(t, d.ProcessUpdate(&Update{UpdateTime: time.Now(), Asks: Levels{{Price: 3, Amount: 2}}}), errPriceOutOfOrder, "ProcessUpdate should validate the snapshot's levels")
		})
	})

	for side, tc := range map[string]struct {
		book            *Book
		change, removal *Update
	}{
		"bids": {
			book:    &Book{Bids: Levels{{Price: 3, Amount: 1, ID: 5}, {Price: 2, Amount: 1, ID: 7}, {Price: 1, Amount: 1, ID: 5}}, Asks: Levels{{Price: 4, Amount: 1}}, LastUpdated: time.Now()},
			change:  &Update{UpdateTime: time.Now(), Bids: Levels{{Price: 3, Amount: 2}}},
			removal: &Update{UpdateTime: time.Now(), Bids: Levels{{Price: 2}}},
		},
		"asks": {
			book:    &Book{Bids: Levels{{Price: 1, Amount: 1}}, Asks: Levels{{Price: 2, Amount: 1, ID: 5}, {Price: 3, Amount: 1, ID: 7}, {Price: 4, Amount: 1, ID: 5}}, LastUpdated: time.Now()},
			change:  &Update{UpdateTime: time.Now(), Asks: Levels{{Price: 2, Amount: 2}}},
			removal: &Update{UpdateTime: time.Now(), Asks: Levels{{Price: 3}}},
		},
	} {
		t.Run("deleting a level can leave two "+side+" beside each other that share an ID", func(t *testing.T) {
			t.Parallel()
			d := NewDepth(id)
			d.AssignOptions(&Book{ValidateOrderbook: true})
			require.NoError(t, d.LoadSnapshot(tc.book), "LoadSnapshot must not error")
			require.NoError(t, d.ProcessUpdate(tc.change), "ProcessUpdate must accept levels whose neighbours have other IDs")
			assert.ErrorIs(t, d.ProcessUpdate(tc.removal), errIDDuplication, "ProcessUpdate should compare the IDs of levels a deletion brings together")
		})
	}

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
}

func TestValidAlone(t *testing.T) {
	t.Parallel()
	valid := Level{Price: 1, Amount: 1}
	for _, tc := range []struct {
		name    string
		options options
		levels  Levels
		exp     bool
	}{
		{"no levels", options{}, nil, true},
		{"valid levels", options{}, Levels{valid, valid}, true},
		{"deletions, whatever else they hold", options{}, Levels{{ID: 1}, {Amount: -1, ID: 1}}, true},
		{"an ID", options{}, Levels{valid, {Price: 1, Amount: 1, ID: 1}}, false},
		{"a negative ID", options{}, Levels{valid, {Price: 1, Amount: 1, ID: -1}}, false},
		{"an ID before a valid level", options{}, Levels{{Price: 1, Amount: 1, ID: 1}, valid}, false},
		{"a zero price", options{}, Levels{valid, {Amount: 1}}, false},
		{"a zero price before a valid level", options{}, Levels{{Amount: 1}, valid}, false},
		{"a zero price after a deletion", options{}, Levels{{Price: 1}, {Amount: 1}}, false},
		{"an ID before a deletion", options{}, Levels{{Price: 1, Amount: 1, ID: 1}, {Price: 1}}, false},
		{"a funding rate without a period", options{isFundingRate: true}, Levels{valid}, false},
		{"a level without its checksum text", options{checksumStringRequired: true}, Levels{valid}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := &Depth{options: tc.options}
			assert.Equal(t, tc.exp, d.validAlone(tc.levels), "validAlone should report whether every level is valid without its neighbours")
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
