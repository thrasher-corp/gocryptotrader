package orderbook

import (
	stdmath "math"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var ask = Levels{
	{Price: 1337, Amount: 1},
	{Price: 1338, Amount: 1},
	{Price: 1339, Amount: 1},
	{Price: 1340, Amount: 1},
	{Price: 1341, Amount: 1},
	{Price: 1342, Amount: 1},
	{Price: 1343, Amount: 1},
	{Price: 1344, Amount: 1},
	{Price: 1345, Amount: 1},
	{Price: 1346, Amount: 1},
	{Price: 1347, Amount: 1},
	{Price: 1348, Amount: 1},
	{Price: 1349, Amount: 1},
	{Price: 1350, Amount: 1},
	{Price: 1351, Amount: 1},
	{Price: 1352, Amount: 1},
	{Price: 1353, Amount: 1},
	{Price: 1354, Amount: 1},
	{Price: 1355, Amount: 1},
	{Price: 1356, Amount: 1},
}

var bid = Levels{
	{Price: 1336, Amount: 1},
	{Price: 1335, Amount: 1},
	{Price: 1334, Amount: 1},
	{Price: 1333, Amount: 1},
	{Price: 1332, Amount: 1},
	{Price: 1331, Amount: 1},
	{Price: 1330, Amount: 1},
	{Price: 1329, Amount: 1},
	{Price: 1328, Amount: 1},
	{Price: 1327, Amount: 1},
	{Price: 1326, Amount: 1},
	{Price: 1325, Amount: 1},
	{Price: 1324, Amount: 1},
	{Price: 1323, Amount: 1},
	{Price: 1322, Amount: 1},
	{Price: 1321, Amount: 1},
	{Price: 1320, Amount: 1},
	{Price: 1319, Amount: 1},
	{Price: 1318, Amount: 1},
	{Price: 1317, Amount: 1},
}

func (l Levels) display(t *testing.T) {
	t.Helper()
	for x := range l {
		t.Logf("Level: %+v %p", l[x], &l[x])
	}
}

func TestLoad(t *testing.T) {
	list := askLevels{}
	Check(t, list, 0, 0, 0)

	list.load(Levels{
		{Price: 1, Amount: 1},
		{Price: 3, Amount: 1},
		{Price: 5, Amount: 1},
		{Price: 7, Amount: 1},
		{Price: 9, Amount: 1},
		{Price: 11, Amount: 1},
	})

	Check(t, list, 6, 36, 6)

	list.load(Levels{
		{Price: 1, Amount: 1},
		{Price: 3, Amount: 1},
		{Price: 5, Amount: 1},
	})

	Check(t, list, 3, 9, 3)

	list.load(Levels{
		{Price: 1, Amount: 1},
		{Price: 3, Amount: 1},
		{Price: 5, Amount: 1},
		{Price: 7, Amount: 1},
	})

	Check(t, list, 4, 16, 4)

	// purge entire list
	list.load(nil)
	Check(t, list, 0, 0, 0)
}

func TestUpdateInsertByPrice(t *testing.T) {
	t.Parallel()
	a := askLevels{}
	asksSnapshot := Levels{
		{Price: 1, Amount: 1},
		{Price: 3, Amount: 1},
		{Price: 5, Amount: 1},
		{Price: 7, Amount: 1},
		{Price: 9, Amount: 1},
		{Price: 11, Amount: 1},
	}
	a.load(asksSnapshot)

	// Update one instance with matching price
	a.updateInsertByPrice(Levels{{Price: 1, Amount: 2}}, 0)

	Check(t, a, 7, 37, 6)

	// Insert at head
	a.updateInsertByPrice(Levels{
		{Price: 0.5, Amount: 2},
	}, 0)

	Check(t, a, 9, 38, 7)

	// Insert at tail
	a.updateInsertByPrice(Levels{
		{Price: 12, Amount: 2},
	}, 0)

	Check(t, a, 11, 62, 8)

	// Insert between price and up to and beyond max allowable depth level
	a.updateInsertByPrice(Levels{
		{Price: 11.5, Amount: 2},
		{Price: 10.5, Amount: 2},
		{Price: 13, Amount: 2},
	}, 10)

	Check(t, a, 15, 106, 10)

	// delete at tail
	a.updateInsertByPrice(Levels{{Price: 12, Amount: 0}}, 0)

	Check(t, a, 13, 82, 9)

	// delete at mid
	a.updateInsertByPrice(Levels{{Price: 7, Amount: 0}}, 0)

	Check(t, a, 12, 75, 8)

	// delete at head
	a.updateInsertByPrice(Levels{{Price: 0.5, Amount: 0}}, 0)

	Check(t, a, 10, 74, 7)

	// purge if liquidity plunges to zero
	a.load(nil)

	// rebuild everything again
	a.updateInsertByPrice(Levels{
		{Price: 1, Amount: 1},
		{Price: 3, Amount: 1},
		{Price: 5, Amount: 1},
		{Price: 7, Amount: 1},
		{Price: 9, Amount: 1},
		{Price: 11, Amount: 1},
	}, 0)

	Check(t, a, 6, 36, 6)

	b := bidLevels{}
	bidsSnapshot := Levels{
		{Price: 11, Amount: 1},
		{Price: 9, Amount: 1},
		{Price: 7, Amount: 1},
		{Price: 5, Amount: 1},
		{Price: 3, Amount: 1},
		{Price: 1, Amount: 1},
	}
	b.load(bidsSnapshot)

	// Update one instance with matching price
	b.updateInsertByPrice(Levels{{Price: 11, Amount: 2}}, 0)

	Check(t, b, 7, 47, 6)

	// Insert at head
	b.updateInsertByPrice(Levels{{Price: 12, Amount: 2}}, 0)

	Check(t, b, 9, 71, 7)

	// Insert at tail
	b.updateInsertByPrice(Levels{{Price: 0.5, Amount: 2}}, 0)

	Check(t, b, 11, 72, 8)

	// Insert between price and up to and beyond max allowable depth level
	b.updateInsertByPrice(Levels{
		{Price: 11.5, Amount: 2},
		{Price: 10.5, Amount: 2},
		{Price: 13, Amount: 2},
	}, 10)

	Check(t, b, 15, 141, 10)

	// Insert between price and up to and beyond max allowable depth level
	b.updateInsertByPrice(Levels{{Price: 1, Amount: 0}}, 0)

	Check(t, b, 14, 140, 9)

	// delete at mid
	b.updateInsertByPrice(Levels{{Price: 10.5, Amount: 0}}, 0)

	Check(t, b, 12, 119, 8)

	// delete at head
	b.updateInsertByPrice(Levels{{Price: 13, Amount: 0}}, 0)

	Check(t, b, 10, 93, 7)

	// purge if liquidity plunges to zero
	b.load(nil)

	// rebuild everything again
	b.updateInsertByPrice(Levels{
		{Price: 1, Amount: 1},
		{Price: 3, Amount: 1},
		{Price: 5, Amount: 1},
		{Price: 7, Amount: 1},
		{Price: 9, Amount: 1},
		{Price: 11, Amount: 1},
	}, 0)

	Check(t, b, 6, 36, 6)

	t.Run("deep book", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name      string
			ascending bool
		}{
			{name: "ascending prices", ascending: true},
			{name: "descending prices", ascending: false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				book := make(Levels, 64)
				for i := range book {
					book[i] = Level{Price: float64(i + 1), Amount: 1}
				}
				if !tc.ascending {
					slices.Reverse(book)
				}
				at := func(price float64) int {
					return slices.IndexFunc(book, func(l Level) bool { return l.Price == price })
				}
				exp := slices.Clone(book)
				exp[at(41)].Amount, exp[at(41)].StrAmount = 5, "5"
				exp[0].Amount = 9
				insertAt := at(30) + 1
				if !tc.ascending {
					insertAt = at(31) + 1
				}
				exp = slices.Insert(exp, insertAt, Level{Price: 30.5, Amount: 2})
				exp = slices.DeleteFunc(exp, func(l Level) bool { return l.Price == 51 })

				levels := slices.Clone(book)
				levels.updateInsertByPrice(Levels{
					{Price: 41, Amount: 5, StrAmount: "5"}, // amends a level below the top of the book
					{Price: book[0].Price, Amount: 9},      // amends the best level
					{Price: 30.5, Amount: 2},               // inserts below the top of the book
					{Price: 51, Amount: 0},                 // deletes below the top of the book
					{Price: 70, Amount: 0},                 // deletes a price beyond the book
					{Price: 0.5, Amount: 0},                // deletes a price before the book
				}, 0, tc.ascending)
				assert.Equal(t, exp, levels, "updateInsertByPrice should apply updates across the book")

				levels.updateInsertByPrice(Levels{{Price: stdmath.NaN(), Amount: 1}}, 0, tc.ascending)
				require.Len(t, levels, len(exp)+1, "updateInsertByPrice must insert a NaN priced level")
				require.True(t, stdmath.IsNaN(levels[len(levels)-1].Price), "updateInsertByPrice must append a NaN priced level")
				worst := levels[len(levels)-2].Price
				levels.updateInsertByPrice(Levels{{Price: worst, Amount: 7}}, 0, tc.ascending)
				require.Len(t, levels, len(exp)+1, "updateInsertByPrice must amend the level before a NaN priced one rather than insert it again")
				assert.Equal(t, 7.0, levels[len(levels)-2].Amount, "updateInsertByPrice should amend the level before a NaN priced one")

				// The NaN priced level sits where the search first halves the book
				levels = slices.Insert(slices.Clone(book), 36, Level{Price: stdmath.NaN(), Amount: 1})
				levels.updateInsertByPrice(Levels{{Price: book[50].Price, Amount: 8}}, 0, tc.ascending)
				require.Len(t, levels, len(book)+1, "updateInsertByPrice must amend a level beyond a NaN priced one rather than insert it again")
				assert.Equal(t, 8.0, levels[51].Amount, "updateInsertByPrice should amend the level beyond a NaN priced one")
			})
		}
	})

	t.Run("order count", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			side      string
			ascending bool
			levels    Levels
			updated   int
		}{
			{"ask", true, Levels{{Price: 1, Amount: 1, OrderCount: 1}, {Price: 3, Amount: 1, OrderCount: 2}}, 1},
			{"bid", false, Levels{{Price: 3, Amount: 1, OrderCount: 2}, {Price: 1, Amount: 1, OrderCount: 1}}, 0},
		} {
			t.Run(tc.side, func(t *testing.T) {
				t.Parallel()
				l := slices.Clone(tc.levels)
				// The counts update one book in turn, so each also checks that an update replaces the count before it
				for _, count := range []int64{5, 0, 4} {
					t.Run(strconv.FormatInt(count, 10), func(t *testing.T) {
						l.updateInsertByPrice(Levels{{Price: 3, Amount: 2, OrderCount: count}}, 0, tc.ascending)
						exp := slices.Clone(tc.levels)
						exp[tc.updated] = Level{Price: 3, Amount: 2, OrderCount: count}
						assert.Equalf(t, exp, l, "an updated %s level should take the update's order count of %d", tc.side, count)
					})
				}
			})
		}
	})
}

func TestSearchPrice(t *testing.T) {
	t.Parallel()
	asks := make(Levels, 20)
	for i := range asks {
		asks[i] = Level{Price: float64(i + 1)}
	}
	bids := slices.Clone(asks)
	slices.Reverse(bids)
	nan := Level{Price: stdmath.NaN()}
	for _, tc := range []struct {
		name      string
		levels    Levels
		price     float64
		ascending bool
		exp       int
	}{
		{name: "empty book", price: 1, ascending: true},
		{name: "ask before the book", levels: asks, price: 0.5, ascending: true},
		{name: "best ask", levels: asks, price: 1, ascending: true},
		{name: "ask near the top", levels: asks, price: 5, ascending: true, exp: 4},
		{name: "ask between the scanned and searched levels", levels: asks, price: 8.5, ascending: true, exp: 8},
		{name: "first searched ask", levels: asks, price: 9, ascending: true, exp: 8},
		{name: "deep ask", levels: asks, price: 15, ascending: true, exp: 14},
		{name: "new deep ask", levels: asks, price: 15.5, ascending: true, exp: 15},
		{name: "first of five asks at one price", levels: slices.Concat(asks[:8], slices.Repeat(asks[8:9], 5)), price: 9, ascending: true, exp: 8},
		{name: "ask beyond the book", levels: asks, price: 25, ascending: true, exp: 20},
		{name: "ask beyond a book as long as the scan", levels: asks[:topOfBookScan], price: 25, ascending: true, exp: topOfBookScan},
		{name: "NaN ask", levels: asks, price: stdmath.NaN(), ascending: true, exp: 20},
		{name: "ask after a NaN priced best level", levels: slices.Insert(slices.Clone(asks), 0, nan), price: 1, ascending: true, exp: 1},
		{name: "ask before a NaN priced level near the top", levels: slices.Insert(slices.Clone(asks), 3, nan), price: 3, ascending: true, exp: 2},
		{name: "ask after a NaN priced level near the top", levels: slices.Insert(slices.Clone(asks), 3, nan), price: 4, ascending: true, exp: 4},
		{name: "ask before a NaN priced deep level", levels: slices.Insert(slices.Clone(asks), 10, nan), price: 10, ascending: true, exp: 9},
		{name: "ask after a NaN priced deep level", levels: slices.Insert(slices.Clone(asks), 10, nan), price: 11, ascending: true, exp: 11},
		{name: "new ask after a NaN priced deep level", levels: slices.Insert(slices.Clone(asks), 10, nan), price: 10.5, ascending: true, exp: 11},
		{name: "ask beyond a NaN priced last level", levels: append(slices.Clone(asks), nan), price: 25, ascending: true, exp: 21},
		{name: "last ask before a NaN priced last level", levels: append(slices.Clone(asks), nan), price: 20, ascending: true, exp: 19},
		{name: "bid before the book", levels: bids, price: 25},
		{name: "best bid", levels: bids, price: 20},
		{name: "deep bid", levels: bids, price: 5, exp: 15},
		{name: "new deep bid", levels: bids, price: 5.5, exp: 15},
		{name: "bid beyond the book", levels: bids, price: 0.5, exp: 20},
		{name: "NaN bid", levels: bids, price: stdmath.NaN(), exp: 20},
		{name: "bid after a NaN priced deep level", levels: slices.Insert(slices.Clone(bids), 10, nan), price: 10, exp: 11},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, tc.levels.searchPrice(tc.price, tc.ascending), "searchPrice should return the expected index")
		})
	}
}

func TestAtOrBeyond(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		level     float64
		price     float64
		ascending bool
		exp       bool
	}{
		{name: "ask beyond price", level: 5, price: 4, ascending: true, exp: true},
		{name: "ask at price", level: 5, price: 5, ascending: true, exp: true},
		{name: "ask better than price", level: 5, price: 6, ascending: true},
		{name: "bid beyond price", level: 5, price: 6, exp: true},
		{name: "bid at price", level: 5, price: 5, exp: true},
		{name: "bid better than price", level: 5, price: 4},
		{name: "NaN ask level", level: stdmath.NaN(), price: 5, ascending: true, exp: true},
		{name: "NaN bid level", level: stdmath.NaN(), price: 5, exp: true},
		{name: "NaN price", level: 5, price: stdmath.NaN(), exp: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			lvl := Level{Price: tc.level}
			assert.Equal(t, tc.exp, lvl.atOrBeyond(tc.price, tc.ascending), "atOrBeyond should report whether the level is at or beyond the price")
		})
	}
}

func TestUpdateByID(t *testing.T) {
	a := askLevels{}
	asksSnapshot := Levels{
		{Price: 1, Amount: 1, ID: 1},
		{Price: 3, Amount: 1, ID: 3},
		{Price: 5, Amount: 1, ID: 5},
		{Price: 7, Amount: 1, ID: 7},
		{Price: 9, Amount: 1, ID: 9},
		{Price: 11, Amount: 1, ID: 11},
	}
	a.load(asksSnapshot)

	err := a.updateByID(Levels{
		{Price: 1, Amount: 1, ID: 1},
		{Price: 3, Amount: 1, ID: 3},
		{Price: 5, Amount: 1, ID: 5},
		{Price: 7, Amount: 1, ID: 7},
		{Price: 9, Amount: 1, ID: 9},
		{Price: 11, Amount: 1, ID: 11},
	})
	if err != nil {
		t.Fatal(err)
	}

	Check(t, a, 6, 36, 6)

	err = a.updateByID(Levels{
		{Price: 11, Amount: 1, ID: 1337},
	})
	require.ErrorIs(t, err, errIDCannotBeMatched)

	err = a.updateByID(Levels{ // Amount-only update
		{Price: 0, Amount: 1337, ID: 3},
	})
	require.NoError(t, err)

	if got := a.retrieve(2); len(got) != 2 || got[1].Price == 0 {
		t.Fatal("price should not be replaced with zero")
	}

	if got := a.retrieve(3); len(got) != 3 || got[1].Amount != 1337 {
		t.Fatal("unexpected value for update")
	}

	if got := a.retrieve(1000); len(got) != 6 {
		t.Fatal("unexpected value for update")
	}
}

func TestDeleteByID(t *testing.T) {
	a := askLevels{}
	asksSnapshot := Levels{
		{Price: 1, Amount: 1, ID: 1},
		{Price: 3, Amount: 1, ID: 3},
		{Price: 5, Amount: 1, ID: 5},
		{Price: 7, Amount: 1, ID: 7},
		{Price: 9, Amount: 1, ID: 9},
		{Price: 11, Amount: 1, ID: 11},
	}
	a.load(asksSnapshot)

	// Delete at head
	err := a.deleteByID(Levels{{Price: 1, Amount: 1, ID: 1}}, false)
	if err != nil {
		t.Fatal(err)
	}

	Check(t, a, 5, 35, 5)

	// Delete at tail
	err = a.deleteByID(Levels{{Price: 1, Amount: 1, ID: 11}}, false)
	if err != nil {
		t.Fatal(err)
	}

	Check(t, a, 4, 24, 4)

	// Delete in middle
	err = a.deleteByID(Levels{{Price: 1, Amount: 1, ID: 5}}, false)
	if err != nil {
		t.Fatal(err)
	}

	Check(t, a, 3, 19, 3)

	// Intentional error
	err = a.deleteByID(Levels{{Price: 11, Amount: 1, ID: 1337}}, false)
	require.ErrorIs(t, err, errIDCannotBeMatched)

	// Error bypass
	err = a.deleteByID(Levels{{Price: 11, Amount: 1, ID: 1337}}, true)
	if err != nil {
		t.Fatal(err)
	}
}

func TestUpdateInsertByID(t *testing.T) {
	t.Parallel()
	t.Run("order count", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			side    string
			compare comparison
			levels  Levels
			updated int
		}{
			{"ask", askCompare, Levels{{Price: 1, Amount: 1, ID: 1, OrderCount: 1}, {Price: 3, Amount: 1, ID: 3, OrderCount: 2}}, 1},
			{"bid", bidCompare, Levels{{Price: 3, Amount: 1, ID: 3, OrderCount: 2}, {Price: 1, Amount: 1, ID: 1, OrderCount: 1}}, 0},
		} {
			t.Run(tc.side, func(t *testing.T) {
				t.Parallel()
				l := slices.Clone(tc.levels)
				// The counts update one book in turn, so each also checks that an update replaces the count before it
				for _, count := range []int64{5, 0, 4} {
					require.NoErrorf(t, l.updateInsertByID(Levels{{Price: 3, Amount: 2, ID: 3, OrderCount: count}}, tc.compare), "updateInsertByID must not error for order count %d", count)
					exp := slices.Clone(tc.levels)
					exp[tc.updated] = Level{Price: 3, Amount: 2, ID: 3, OrderCount: count}
					assert.Equalf(t, exp, l, "updateInsertByID should replace the amount and order count %d of the level at an unchanged price", count)
				}
			})
		}
	})
}

func TestUpdateInsertByIDAsk(t *testing.T) {
	t.Parallel()
	a := askLevels{}
	asksSnapshot := Levels{
		{Price: 1, Amount: 1, ID: 1},
		{Price: 3, Amount: 1, ID: 3},
		{Price: 5, Amount: 1, ID: 5},
		{Price: 7, Amount: 1, ID: 7},
		{Price: 9, Amount: 1, ID: 9},
		{Price: 11, Amount: 1, ID: 11},
	}
	a.load(asksSnapshot)

	// Update one instance with matching ID
	err := a.updateInsertByID(Levels{{Price: 1, Amount: 2, ID: 1}})
	if err != nil {
		t.Fatal(err)
	}

	Check(t, a, 7, 37, 6)

	// Reset
	a.load(asksSnapshot)

	// Update all instances with matching ID in order
	err = a.updateInsertByID(Levels{
		{Price: 1, Amount: 2, ID: 1},
		{Price: 3, Amount: 2, ID: 3},
		{Price: 5, Amount: 2, ID: 5},
		{Price: 7, Amount: 2, ID: 7},
		{Price: 9, Amount: 2, ID: 9},
		{Price: 11, Amount: 2, ID: 11},
	})
	if err != nil {
		t.Fatal(err)
	}

	Check(t, a, 12, 72, 6)

	// Update all instances with matching ID in backwards
	err = a.updateInsertByID(Levels{
		{Price: 11, Amount: 2, ID: 11},
		{Price: 9, Amount: 2, ID: 9},
		{Price: 7, Amount: 2, ID: 7},
		{Price: 5, Amount: 2, ID: 5},
		{Price: 3, Amount: 2, ID: 3},
		{Price: 1, Amount: 2, ID: 1},
	})
	if err != nil {
		t.Fatal(err)
	}

	Check(t, a, 12, 72, 6)

	// Update all instances with matching ID all over the ship
	err = a.updateInsertByID(Levels{
		{Price: 11, Amount: 2, ID: 11},
		{Price: 3, Amount: 2, ID: 3},
		{Price: 7, Amount: 2, ID: 7},
		{Price: 9, Amount: 2, ID: 9},
		{Price: 1, Amount: 2, ID: 1},
		{Price: 5, Amount: 2, ID: 5},
	})
	if err != nil {
		t.Fatal(err)
	}

	Check(t, a, 12, 72, 6)

	// Update all instances move one before ID in middle
	err = a.updateInsertByID(Levels{
		{Price: 1, Amount: 2, ID: 1},
		{Price: 3, Amount: 2, ID: 3},
		{Price: 2, Amount: 2, ID: 5},
		{Price: 7, Amount: 2, ID: 7},
		{Price: 9, Amount: 2, ID: 9},
		{Price: 11, Amount: 2, ID: 11},
	})
	if err != nil {
		t.Fatal(err)
	}

	Check(t, a, 12, 66, 6)

	// Update all instances move one before ID at head
	err = a.updateInsertByID(Levels{
		{Price: 1, Amount: 2, ID: 1},
		{Price: 3, Amount: 2, ID: 3},
		{Price: .5, Amount: 2, ID: 5},
		{Price: 7, Amount: 2, ID: 7},
		{Price: 9, Amount: 2, ID: 9},
		{Price: 11, Amount: 2, ID: 11},
	})
	if err != nil {
		t.Fatal(err)
	}

	Check(t, a, 12, 63, 6)

	// Reset
	a.load(asksSnapshot)

	// Update all instances move one after ID
	err = a.updateInsertByID(Levels{
		{Price: 1, Amount: 2, ID: 1},
		{Price: 3, Amount: 2, ID: 3},
		{Price: 8, Amount: 2, ID: 5},
		{Price: 7, Amount: 2, ID: 7},
		{Price: 9, Amount: 2, ID: 9},
		{Price: 11, Amount: 2, ID: 11},
	})
	if err != nil {
		t.Fatal(err)
	}

	Check(t, a, 12, 78, 6)

	// Reset
	a.load(asksSnapshot)

	// Update all instances move one after ID to tail
	err = a.updateInsertByID(Levels{
		{Price: 1, Amount: 2, ID: 1},
		{Price: 3, Amount: 2, ID: 3},
		{Price: 12, Amount: 2, ID: 5},
		{Price: 7, Amount: 2, ID: 7},
		{Price: 9, Amount: 2, ID: 9},
		{Price: 11, Amount: 2, ID: 11},
	})
	if err != nil {
		t.Fatal(err)
	}

	Check(t, a, 12, 86, 6)

	// Update all instances then pop new instance
	err = a.updateInsertByID(Levels{
		{Price: 1, Amount: 2, ID: 1},
		{Price: 3, Amount: 2, ID: 3},
		{Price: 12, Amount: 2, ID: 5},
		{Price: 7, Amount: 2, ID: 7},
		{Price: 9, Amount: 2, ID: 9},
		{Price: 11, Amount: 2, ID: 11},
		{Price: 10, Amount: 2, ID: 10},
	})
	if err != nil {
		t.Fatal(err)
	}

	Check(t, a, 14, 106, 7)

	// Reset
	a.load(asksSnapshot)

	// Update all instances pop at head
	err = a.updateInsertByID(Levels{
		{Price: 0.5, Amount: 2, ID: 0},
		{Price: 1, Amount: 2, ID: 1},
		{Price: 3, Amount: 2, ID: 3},
		{Price: 12, Amount: 2, ID: 5},
		{Price: 7, Amount: 2, ID: 7},
		{Price: 9, Amount: 2, ID: 9},
		{Price: 11, Amount: 2, ID: 11},
	})
	if err != nil {
		t.Fatal(err)
	}

	Check(t, a, 14, 87, 7)

	// bookmark head and move to mid
	err = a.updateInsertByID(Levels{{Price: 7.5, Amount: 2, ID: 0}})
	if err != nil {
		t.Fatal(err)
	}

	Check(t, a, 14, 101, 7)

	// bookmark head and move to tail
	err = a.updateInsertByID(Levels{{Price: 12.5, Amount: 2, ID: 1}})
	if err != nil {
		t.Fatal(err)
	}

	Check(t, a, 14, 124, 7)

	// move tail location to head
	err = a.updateInsertByID(Levels{{Price: 2.5, Amount: 2, ID: 1}})
	if err != nil {
		t.Fatal(err)
	}

	Check(t, a, 14, 104, 7)

	// move tail location to mid
	err = a.updateInsertByID(Levels{{Price: 8, Amount: 2, ID: 5}})
	if err != nil {
		t.Fatal(err)
	}

	Check(t, a, 14, 96, 7)

	// insert at tail dont match
	err = a.updateInsertByID(Levels{{Price: 30, Amount: 2, ID: 1234}})
	if err != nil {
		t.Fatal(err)
	}

	Check(t, a, 16, 156, 8)

	// insert between last and 2nd last
	err = a.updateInsertByID(Levels{{Price: 12, Amount: 2, ID: 12345}})
	if err != nil {
		t.Fatal(err)
	}

	Check(t, a, 18, 180, 9)

	// readjust at end
	err = a.updateInsertByID(Levels{{Price: 29, Amount: 3, ID: 1234}})
	if err != nil {
		t.Fatal(err)
	}

	Check(t, a, 19, 207, 9)

	// readjust further and decrease price past tail
	err = a.updateInsertByID(Levels{{Price: 31, Amount: 3, ID: 1234}})
	if err != nil {
		t.Fatal(err)
	}

	Check(t, a, 19, 213, 9)

	// purge
	a.load(nil)

	// insert with no liquidity and jumbled
	err = a.updateInsertByID(Levels{
		{Price: 11, Amount: 2, ID: 11},
		{Price: 9, Amount: 2, ID: 9},
		{Price: 7, Amount: 2, ID: 7},
		{Price: 0.5, Amount: 2, ID: 0},
		{Price: 12, Amount: 2, ID: 5},
		{Price: 1, Amount: 2, ID: 1},
		{Price: 3, Amount: 2, ID: 3},
	})
	if err != nil {
		t.Fatal(err)
	}

	Check(t, a, 14, 87, 7)

	t.Run("order count", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			side    string
			compare comparison
			levels  Levels
			updated int
		}{
			{"ask", askCompare, Levels{{Price: 1, Amount: 1, ID: 1, OrderCount: 1}, {Price: 3, Amount: 1, ID: 3, OrderCount: 2}}, 1},
			{"bid", bidCompare, Levels{{Price: 3, Amount: 1, ID: 3, OrderCount: 2}, {Price: 1, Amount: 1, ID: 1, OrderCount: 1}}, 0},
		} {
			t.Run(tc.side, func(t *testing.T) {
				t.Parallel()
				l := slices.Clone(tc.levels)
				// The counts update one book in turn, so each also checks that an update replaces the count before it
				for _, count := range []int64{5, 0, 4} {
					t.Run(strconv.FormatInt(count, 10), func(t *testing.T) {
						require.NoErrorf(t, l.updateInsertByID(Levels{{Price: 3, Amount: 2, ID: 3, OrderCount: count}}, tc.compare), "updateInsertByID must not error for a %s level", tc.side)
						exp := slices.Clone(tc.levels)
						exp[tc.updated] = Level{Price: 3, Amount: 2, ID: 3, OrderCount: count}
						assert.Equalf(t, exp, l, "an updated %s level should take the update's order count of %d", tc.side, count)
					})
				}
			})
		}
	})
}

func TestUpdateInsertByIDBids(t *testing.T) {
	b := bidLevels{}
	bidsSnapshot := Levels{
		{Price: 11, Amount: 1, ID: 11},
		{Price: 9, Amount: 1, ID: 9},
		{Price: 7, Amount: 1, ID: 7},
		{Price: 5, Amount: 1, ID: 5},
		{Price: 3, Amount: 1, ID: 3},
		{Price: 1, Amount: 1, ID: 1},
	}
	b.load(bidsSnapshot)

	// Update one instance with matching ID
	err := b.updateInsertByID(Levels{{Price: 1, Amount: 2, ID: 1}})
	if err != nil {
		t.Fatal(err)
	}

	Check(t, b, 7, 37, 6)

	// Reset
	b.load(bidsSnapshot)

	// Update all instances with matching ID in order
	err = b.updateInsertByID(Levels{
		{Price: 1, Amount: 2, ID: 1},
		{Price: 3, Amount: 2, ID: 3},
		{Price: 5, Amount: 2, ID: 5},
		{Price: 7, Amount: 2, ID: 7},
		{Price: 9, Amount: 2, ID: 9},
		{Price: 11, Amount: 2, ID: 11},
	})
	if err != nil {
		t.Fatal(err)
	}

	Check(t, b, 12, 72, 6)

	// Update all instances with matching ID in backwards
	err = b.updateInsertByID(Levels{
		{Price: 11, Amount: 2, ID: 11},
		{Price: 9, Amount: 2, ID: 9},
		{Price: 7, Amount: 2, ID: 7},
		{Price: 5, Amount: 2, ID: 5},
		{Price: 3, Amount: 2, ID: 3},
		{Price: 1, Amount: 2, ID: 1},
	})
	if err != nil {
		t.Fatal(err)
	}

	Check(t, b, 12, 72, 6)

	// Update all instances with matching ID all over the ship
	err = b.updateInsertByID(Levels{
		{Price: 11, Amount: 2, ID: 11},
		{Price: 3, Amount: 2, ID: 3},
		{Price: 7, Amount: 2, ID: 7},
		{Price: 9, Amount: 2, ID: 9},
		{Price: 1, Amount: 2, ID: 1},
		{Price: 5, Amount: 2, ID: 5},
	})
	if err != nil {
		t.Fatal(err)
	}

	Check(t, b, 12, 72, 6)

	// Update all instances move one before ID in middle
	err = b.updateInsertByID(Levels{
		{Price: 1, Amount: 2, ID: 1},
		{Price: 3, Amount: 2, ID: 3},
		{Price: 2, Amount: 2, ID: 5},
		{Price: 7, Amount: 2, ID: 7},
		{Price: 9, Amount: 2, ID: 9},
		{Price: 11, Amount: 2, ID: 11},
	})
	if err != nil {
		t.Fatal(err)
	}

	Check(t, b, 12, 66, 6)

	// Update all instances move one before ID at head
	err = b.updateInsertByID(Levels{
		{Price: 1, Amount: 2, ID: 1},
		{Price: 3, Amount: 2, ID: 3},
		{Price: .5, Amount: 2, ID: 5},
		{Price: 7, Amount: 2, ID: 7},
		{Price: 9, Amount: 2, ID: 9},
		{Price: 11, Amount: 2, ID: 11},
	})
	if err != nil {
		t.Fatal(err)
	}

	Check(t, b, 12, 63, 6)

	// Reset
	b.load(bidsSnapshot)

	// Update all instances move one after ID
	err = b.updateInsertByID(Levels{
		{Price: 1, Amount: 2, ID: 1},
		{Price: 3, Amount: 2, ID: 3},
		{Price: 8, Amount: 2, ID: 5},
		{Price: 7, Amount: 2, ID: 7},
		{Price: 9, Amount: 2, ID: 9},
		{Price: 11, Amount: 2, ID: 11},
	})
	if err != nil {
		t.Fatal(err)
	}

	Check(t, b, 12, 78, 6)

	// Reset
	b.load(bidsSnapshot)

	// Update all instances move one after ID to tail
	err = b.updateInsertByID(Levels{
		{Price: 1, Amount: 2, ID: 1},
		{Price: 3, Amount: 2, ID: 3},
		{Price: 12, Amount: 2, ID: 5},
		{Price: 7, Amount: 2, ID: 7},
		{Price: 9, Amount: 2, ID: 9},
		{Price: 11, Amount: 2, ID: 11},
	})
	if err != nil {
		t.Fatal(err)
	}

	Check(t, b, 12, 86, 6)

	// Update all instances then pop new instance
	err = b.updateInsertByID(Levels{
		{Price: 1, Amount: 2, ID: 1},
		{Price: 3, Amount: 2, ID: 3},
		{Price: 12, Amount: 2, ID: 5},
		{Price: 7, Amount: 2, ID: 7},
		{Price: 9, Amount: 2, ID: 9},
		{Price: 11, Amount: 2, ID: 11},
		{Price: 10, Amount: 2, ID: 10},
	})
	if err != nil {
		t.Fatal(err)
	}

	Check(t, b, 14, 106, 7)

	// Reset
	b.load(bidsSnapshot)

	// Update all instances pop at tail
	err = b.updateInsertByID(Levels{
		{Price: 0.5, Amount: 2, ID: 0},
		{Price: 1, Amount: 2, ID: 1},
		{Price: 3, Amount: 2, ID: 3},
		{Price: 12, Amount: 2, ID: 5},
		{Price: 7, Amount: 2, ID: 7},
		{Price: 9, Amount: 2, ID: 9},
		{Price: 11, Amount: 2, ID: 11},
	})
	if err != nil {
		t.Fatal(err)
	}

	Check(t, b, 14, 87, 7)

	// bookmark head and move to mid
	err = b.updateInsertByID(Levels{{Price: 9.5, Amount: 2, ID: 5}})
	if err != nil {
		t.Fatal(err)
	}

	Check(t, b, 14, 82, 7)

	// bookmark head and move to tail
	err = b.updateInsertByID(Levels{{Price: 0.25, Amount: 2, ID: 11}})
	if err != nil {
		t.Fatal(err)
	}

	Check(t, b, 14, 60.5, 7)

	// move tail location to head
	err = b.updateInsertByID(Levels{{Price: 10, Amount: 2, ID: 11}})
	if err != nil {
		t.Fatal(err)
	}

	Check(t, b, 14, 80, 7)

	// move tail location to mid
	err = b.updateInsertByID(Levels{{Price: 7.5, Amount: 2, ID: 0}})
	if err != nil {
		t.Fatal(err)
	}

	Check(t, b, 14, 94, 7)

	// insert at head dont match
	err = b.updateInsertByID(Levels{{Price: 30, Amount: 2, ID: 1234}})
	if err != nil {
		t.Fatal(err)
	}

	Check(t, b, 16, 154, 8)

	// insert between last and 2nd last
	err = b.updateInsertByID(Levels{{Price: 1.5, Amount: 2, ID: 12345}})
	if err != nil {
		t.Fatal(err)
	}
	Check(t, b, 18, 157, 9)

	// readjust at end
	err = b.updateInsertByID(Levels{{Price: 1, Amount: 3, ID: 1}})
	if err != nil {
		t.Fatal(err)
	}
	Check(t, b, 19, 158, 9)

	// readjust further and decrease price past tail
	err = b.updateInsertByID(Levels{{Price: .9, Amount: 3, ID: 1}})
	if err != nil {
		t.Fatal(err)
	}
	Check(t, b, 19, 157.7, 9)

	// purge
	b.load(nil)

	// insert with no liquidity and jumbled
	err = b.updateInsertByID(Levels{
		{Price: 0.5, Amount: 2, ID: 0},
		{Price: 1, Amount: 2, ID: 1},
		{Price: 3, Amount: 2, ID: 3},
		{Price: 12, Amount: 2, ID: 5},
		{Price: 7, Amount: 2, ID: 7},
		{Price: 9, Amount: 2, ID: 9},
		{Price: 11, Amount: 2, ID: 11},
	})
	if err != nil {
		t.Fatal(err)
	}

	Check(t, b, 14, 87, 7)
}

// check checks depth values after an update has taken place
func Check(t *testing.T, depth any, liquidity, value float64, expectedLen int) {
	t.Helper()
	b, isBid := depth.(bidLevels)
	a, isAsk := depth.(askLevels)

	var l Levels
	switch {
	case isBid:
		l = b.Levels
	case isAsk:
		l = a.Levels
	default:
		t.Fatal("value passed in is not of type bids or asks")
	}

	liquidityTotal, valueTotal := l.amount()
	if liquidityTotal != liquidity {
		l.display(t)
		t.Fatalf("mismatched liquidity expecting %v but received %v", liquidity, liquidityTotal)
	}

	if valueTotal != value {
		l.display(t)
		t.Fatalf("mismatched total value expecting %v but received %v", value, valueTotal)
	}

	if len(l) != expectedLen {
		l.display(t)
		t.Fatalf("mismatched expected length count expecting %v but received %v", expectedLen, len(l))
	}

	if len(l) == 0 {
		return
	}

	var price float64
	for x := range l {
		switch {
		case price == 0:
			price = l[x].Price
		case isBid && price < l[x].Price:
			l.display(t)
			t.Fatal("Bid pricing out of order should be descending")
		case isAsk && price > l[x].Price:
			l.display(t)
			t.Fatal("Ask pricing out of order should be ascending")
		default:
			price = l[x].Price
		}
	}
}

func TestAmount(t *testing.T) {
	a := askLevels{}
	askSnapshot := Levels{
		{Price: 1, Amount: 1, ID: 1},
		{Price: 3, Amount: 1, ID: 3},
		{Price: 5, Amount: 1, ID: 5},
		{Price: 7, Amount: 1, ID: 7},
		{Price: 9, Amount: 1, ID: 9},
		{Price: 11, Amount: 1, ID: 11},
	}
	a.load(askSnapshot)

	liquidity, value := a.amount()
	if liquidity != 6 {
		t.Fatalf("incorrect liquidity calculation expected 6 but received %f", liquidity)
	}

	if value != 36 {
		t.Fatalf("incorrect value calculation expected 36 but received %f", value)
	}
}

func TestGetMovementByBaseAmount(t *testing.T) {
	t.Parallel()
	cases := []struct {
		Name            string
		BaseAmount      float64
		ReferencePrice  float64
		BidLiquidity    Levels
		ExpectedNominal float64
		ExpectedImpact  float64
		ExpectedCost    float64
		ExpectedError   error
	}{
		{
			Name:          "no amount",
			ExpectedError: errBaseAmountInvalid,
		},
		{
			Name:          "no reference price",
			BaseAmount:    1,
			ExpectedError: errInvalidReferencePrice,
		},
		{
			Name:           "not enough liquidity to service quote amount",
			BaseAmount:     1,
			ReferencePrice: 1000,
			ExpectedError:  errNoLiquidity,
		},
		{
			Name:            "thrasher test",
			BidLiquidity:    Levels{{Price: 10000, Amount: 2}, {Price: 9900, Amount: 7}, {Price: 9800, Amount: 3}},
			BaseAmount:      10,
			ReferencePrice:  10000,
			ExpectedNominal: 0.8999999999999999,
			ExpectedImpact:  2,
			ExpectedCost:    900,
		},
		{
			Name:            "consume first level",
			BidLiquidity:    Levels{{Price: 10000, Amount: 2}, {Price: 9900, Amount: 7}, {Price: 9800, Amount: 3}},
			BaseAmount:      2,
			ReferencePrice:  10000,
			ExpectedNominal: 0,
			ExpectedImpact:  1,
			ExpectedCost:    0,
		},
		{
			Name:            "consume most of first level",
			BidLiquidity:    Levels{{Price: 10000, Amount: 2}, {Price: 9900, Amount: 7}, {Price: 9800, Amount: 3}},
			BaseAmount:      1.5,
			ReferencePrice:  10000,
			ExpectedNominal: 0,
			ExpectedImpact:  0,
			ExpectedCost:    0,
		},
		{
			Name:            "consume full liquidity",
			BidLiquidity:    Levels{{Price: 10000, Amount: 2}, {Price: 9900, Amount: 7}, {Price: 9800, Amount: 3}},
			BaseAmount:      12,
			ReferencePrice:  10000,
			ExpectedNominal: 1.0833333333333395,
			ExpectedImpact:  FullLiquidityExhaustedPercentage,
			ExpectedCost:    1300,
		},
	}

	for _, tt := range cases {
		t.Run(tt.Name, func(t *testing.T) {
			t.Parallel()
			depth := NewDepth(id)
			err := depth.LoadSnapshot(&Book{Bids: tt.BidLiquidity, LastUpdated: time.Now(), LastPushed: time.Now(), RestSnapshot: true})
			if err != nil {
				t.Fatal(err)
			}
			movement, err := depth.bidLevels.getMovementByBase(tt.BaseAmount, tt.ReferencePrice, false)
			require.ErrorIs(t, err, tt.ExpectedError)

			if movement == nil {
				return
			}
			if movement.NominalPercentage != tt.ExpectedNominal {
				t.Fatalf("nominal received: '%v' but expected: '%v'",
					movement.NominalPercentage, tt.ExpectedNominal)
			}

			if movement.ImpactPercentage != tt.ExpectedImpact {
				t.Fatalf("impact received: '%v' but expected: '%v'",
					movement.ImpactPercentage, tt.ExpectedImpact)
			}

			if movement.SlippageCost != tt.ExpectedCost {
				t.Fatalf("cost received: '%v' but expected: '%v'",
					movement.SlippageCost, tt.ExpectedCost)
			}
		})
	}
}

func assertMovement(tb testing.TB, expected, movement *Movement) {
	tb.Helper()
	assert.InDelta(tb, expected.Sold, movement.Sold, accuracy10dp, "Sold should be correct")
	assert.InDelta(tb, expected.Purchased, movement.Purchased, accuracy10dp, "Purchased should be correct")
	assert.InDelta(tb, expected.AverageOrderCost, movement.AverageOrderCost, accuracy10dp, "AverageOrderCost should be correct")
	assert.InDelta(tb, expected.StartPrice, movement.StartPrice, accuracy10dp, "StartPrice should be correct")
	assert.InDelta(tb, expected.EndPrice, movement.EndPrice, accuracy10dp, "EndPrice should be correct")
	assert.InDelta(tb, expected.NominalPercentage, movement.NominalPercentage, accuracy10dp, "NominalPercentage should be correct")
	assert.Equal(tb, expected.FullBookSideConsumed, movement.FullBookSideConsumed, "FullBookSideConsumed should be correct")
}

func TestLevelAmountAtTarget(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                  string
		level                 Level
		target, amount, value float64
		exp                   float64
	}{
		{name: "part of a bid", level: Level{Price: 0.5, Amount: 3}, target: 1, amount: 2, value: 3, exp: 2},
		{name: "part of an ask", level: Level{Price: 3, Amount: 3}, target: 2, amount: 4, value: 6, exp: 2},
		{name: "part of a bid at a negative price", level: Level{Price: -1, Amount: 3}, target: 1, amount: 2, value: 4, exp: 1},
		{name: "no more of a bid than it holds", level: Level{Price: 0.5, Amount: 1.5}, target: 1, amount: 2, value: 3, exp: 1.5},
		{name: "no more of an ask than it holds", level: Level{Price: 3, Amount: 1.5}, target: 2, amount: 4, value: 6, exp: 1.5},
		{name: "none of a bid once the average is past the target", level: Level{Price: 0.5, Amount: 3}, target: 1, amount: 2, value: 1.5},
		{name: "none of an ask once the average is past the target", level: Level{Price: 3, Amount: 3}, target: 2, amount: 4, value: 9},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.InDelta(t, tc.exp, tc.level.amountAtTarget(tc.target, tc.amount, tc.value), accuracy10dp, "amountAtTarget should return what brings the average cost to the target")
		})
	}
}

func TestHitBidsByNominalSlippage(t *testing.T) {
	t.Parallel()
	cases := []struct {
		Name            string
		NominalSlippage float64
		ReferencePrice  float64
		BidLiquidity    Levels
		ExpectedShift   *Movement
		ExpectedError   error
	}{
		{
			Name:            "invalid slippage",
			NominalSlippage: -1,
			ExpectedError:   errInvalidNominalSlippage,
		},
		{
			Name:            "invalid slippage - larger than 100%",
			NominalSlippage: 101,
			ExpectedError:   errInvalidSlippageCannotExceed100,
		},
		{
			Name:            "no reference price",
			NominalSlippage: 1,
			ExpectedError:   errInvalidReferencePrice,
		},
		{
			Name:            "no liquidity to service quote amount",
			NominalSlippage: 1,
			ReferencePrice:  1000,
			ExpectedError:   errNoLiquidity,
		},
		{
			Name:            "thrasher test",
			BidLiquidity:    Levels{{Price: 10000, Amount: 2}, {Price: 9900, Amount: 7}, {Price: 9800, Amount: 3}},
			NominalSlippage: 1,
			ReferencePrice:  10000,
			ExpectedShift: &Movement{
				Sold:              11,
				Purchased:         108900,
				AverageOrderCost:  9900,
				NominalPercentage: 1,
				StartPrice:        10000,
				EndPrice:          9800,
			},
		},
		{
			Name:            "consume first level - take one amount out of second",
			BidLiquidity:    Levels{{Price: 10000, Amount: 2}, {Price: 9900, Amount: 7}, {Price: 9800, Amount: 3}},
			NominalSlippage: 0.33333333333334,
			ReferencePrice:  10000,
			ExpectedShift: &Movement{
				Sold:              3.0000000000000275,
				Purchased:         29900.00000000027,
				AverageOrderCost:  9966.666666666664,
				NominalPercentage: 0.33333333333334,
				StartPrice:        10000,
				EndPrice:          9900,
			},
		},
		{
			Name:            "consume full liquidity",
			BidLiquidity:    Levels{{Price: 10000, Amount: 2}, {Price: 9900, Amount: 7}, {Price: 9800, Amount: 3}},
			NominalSlippage: 10,
			ReferencePrice:  10000,
			ExpectedShift: &Movement{
				Sold:                 12,
				Purchased:            118700,
				AverageOrderCost:     9891.666666666666,
				NominalPercentage:    1.0833333333333395,
				StartPrice:           10000,
				EndPrice:             9800,
				FullBookSideConsumed: true,
			},
		},
		{
			Name:            "scotts lovely slippery slippage requirements",
			BidLiquidity:    Levels{{Price: 10000, Amount: 2}, {Price: 9900, Amount: 7}, {Price: 9800, Amount: 3}},
			NominalSlippage: 0.00000000000000000000000000000000000000000000000000000000000000000000000000000000001,
			ReferencePrice:  10000,
			ExpectedShift: &Movement{
				Sold:             2,
				Purchased:        20000,
				AverageOrderCost: 10000,
				StartPrice:       10000,
				EndPrice:         10000,
			},
		},
		{
			Name:            "best bid further away than the slippage",
			BidLiquidity:    Levels{{Price: 9900, Amount: 2}, {Price: 9800, Amount: 3}},
			NominalSlippage: 0.5,
			ReferencePrice:  10000,
			ExpectedError:   errNoLiquidity,
		},
		{
			Name:            "best bid a price step past the slippage limit",
			BidLiquidity:    Levels{{Price: 1484999999, Amount: 2}},
			NominalSlippage: 1,
			ReferencePrice:  1500000000,
			ExpectedError:   errNoLiquidity,
		},
		{
			Name:            "best bid just past the slippage limit of a small reference price",
			BidLiquidity:    Levels{{Price: 0.0000009899999999, Amount: 2}},
			NominalSlippage: 1,
			ReferencePrice:  0.000001,
			ExpectedError:   errNoLiquidity,
		},
		{
			Name:           "best bid below the reference price without slippage",
			BidLiquidity:   Levels{{Price: 9900, Amount: 2}},
			ReferencePrice: 10000,
			ExpectedError:  errNoLiquidity,
		},
		{
			Name:            "best bid of zero further away than the slippage",
			BidLiquidity:    Levels{{Price: 0, Amount: 2}, {Price: -1, Amount: 3}},
			NominalSlippage: 1,
			ReferencePrice:  0.5,
			ExpectedError:   errNoLiquidity,
		},
		{
			Name:            "best bid of zero within the slippage",
			BidLiquidity:    Levels{{Price: 0, Amount: 2}, {Price: -1, Amount: 3}},
			NominalSlippage: 100,
			ReferencePrice:  0.5,
			ExpectedShift: &Movement{
				Sold:              2,
				NominalPercentage: 100,
				StartPrice:        0.5,
			},
		},
		{
			Name:            "bid past the slippage limit taken whole while the average stays within it",
			BidLiquidity:    Levels{{Price: 1, Amount: 9}, {Price: 0.5, Amount: 1}},
			NominalSlippage: 10,
			ReferencePrice:  1,
			ExpectedShift: &Movement{
				Sold:                 10,
				Purchased:            9.5,
				AverageOrderCost:     0.95,
				NominalPercentage:    5,
				StartPrice:           1,
				EndPrice:             0.5,
				FullBookSideConsumed: true,
			},
		},
		{
			Name:            "part of a bid past the slippage limit, behind less than one unit",
			BidLiquidity:    Levels{{Price: 1, Amount: 0.5}, {Price: 0.5, Amount: 0.5}},
			NominalSlippage: 10,
			ReferencePrice:  1,
			ExpectedShift: &Movement{
				Sold:              0.625,
				Purchased:         0.5625,
				AverageOrderCost:  0.9,
				NominalPercentage: 10,
				StartPrice:        1,
				EndPrice:          0.5,
			},
		},
		{
			Name:            "part of a zero bid past the slippage limit",
			BidLiquidity:    Levels{{Price: 2, Amount: 1}, {Price: 0, Amount: 5}},
			NominalSlippage: 10,
			ReferencePrice:  1,
			ExpectedShift: &Movement{
				Sold:              20.0 / 9,
				Purchased:         2,
				AverageOrderCost:  0.9,
				NominalPercentage: 10,
				StartPrice:        1,
			},
		},
		{
			Name:            "best bid at the slippage limit, which rounding puts past it",
			BidLiquidity:    Levels{{Price: 0.7, Amount: 5}, {Price: 0.6, Amount: 5}},
			NominalSlippage: 30,
			ReferencePrice:  1,
			ExpectedShift: &Movement{
				Sold:              5,
				Purchased:         3.5,
				AverageOrderCost:  0.7,
				NominalPercentage: 30,
				StartPrice:        1,
				EndPrice:          0.6,
			},
		},
		{
			Name:            "best bid at a slippage limit that rounds to more than its price",
			BidLiquidity:    Levels{{Price: 0.82, Amount: 5}},
			NominalSlippage: 18,
			ReferencePrice:  1,
			ExpectedShift: &Movement{
				Sold:                 5,
				Purchased:            4.1,
				AverageOrderCost:     0.82,
				NominalPercentage:    18,
				StartPrice:           1,
				EndPrice:             0.82,
				FullBookSideConsumed: true,
			},
		},
		{
			Name:            "best bid within the slippage limit, which rounding puts past it",
			BidLiquidity:    Levels{{Price: 0.7000000000000001, Amount: 25}},
			NominalSlippage: 30,
			ReferencePrice:  1,
			ExpectedShift: &Movement{
				Sold:                 25,
				Purchased:            17.5,
				AverageOrderCost:     0.7,
				NominalPercentage:    30,
				StartPrice:           1,
				EndPrice:             0.7,
				FullBookSideConsumed: true,
			},
		},
		{
			Name:            "best bid no further past the slippage limit than rounding is allowed",
			BidLiquidity:    Levels{{Price: 0.9899999999995, Amount: 5}},
			NominalSlippage: 1,
			ReferencePrice:  1,
			ExpectedShift: &Movement{
				Sold:                 5,
				Purchased:            4.95,
				AverageOrderCost:     0.99,
				NominalPercentage:    1,
				StartPrice:           1,
				EndPrice:             0.99,
				FullBookSideConsumed: true,
			},
		},
		{
			Name:            "best bid at a slippage limit of almost the whole price",
			BidLiquidity:    Levels{{Price: 0.00001, Amount: 5}},
			NominalSlippage: 99.999,
			ReferencePrice:  1,
			ExpectedShift: &Movement{
				Sold:                 5,
				Purchased:            0.00005,
				AverageOrderCost:     0.00001,
				NominalPercentage:    99.999,
				StartPrice:           1,
				EndPrice:             0.00001,
				FullBookSideConsumed: true,
			},
		},
		{
			Name:            "bid at the slippage limit behind a sliver, which rounding puts past it",
			BidLiquidity:    Levels{{Price: 1, Amount: 1e-13}, {Price: 0.7, Amount: 1e4}},
			NominalSlippage: 30,
			ReferencePrice:  1,
			ExpectedShift: &Movement{
				Sold:                 1e4,
				Purchased:            7e3,
				AverageOrderCost:     0.7,
				NominalPercentage:    30,
				StartPrice:           1,
				EndPrice:             0.7,
				FullBookSideConsumed: true,
			},
		},
		{
			Name:            "all of a bid past the slippage limit, and no more than it holds",
			BidLiquidity:    Levels{{Price: 125, Amount: 1e6}, {Price: 115, Amount: 7e6}, {Price: 110, Amount: 1e6}},
			NominalSlippage: 7,
			ReferencePrice:  125,
			ExpectedShift: &Movement{
				Sold:              8e6,
				Purchased:         9.3e8,
				AverageOrderCost:  116.25,
				NominalPercentage: 7,
				StartPrice:        125,
				EndPrice:          115,
			},
		},
	}

	for _, tt := range cases {
		t.Run(tt.Name, func(t *testing.T) {
			t.Parallel()
			depth := NewDepth(id)
			err := depth.LoadSnapshot(&Book{Bids: tt.BidLiquidity, LastUpdated: time.Now(), LastPushed: time.Now(), RestSnapshot: true})
			assert.NoError(t, err, "LoadSnapshot should not error")

			base, err := depth.bidLevels.hitBidsByNominalSlippage(tt.NominalSlippage, tt.ReferencePrice)
			if tt.ExpectedError != nil {
				assert.ErrorIs(t, err, tt.ExpectedError, "Should error correctly")
			} else {
				require.NoError(t, err, "hitBidsByNominalSlippage must not error")
				assertMovement(t, tt.ExpectedShift, base)
			}
		})
	}
}

// IsEqual is a tester function for comparison.
func (m *Movement) IsEqual(that *Movement) bool {
	if m == nil || that == nil {
		return m == nil && that == nil
	}
	return m.FullBookSideConsumed == that.FullBookSideConsumed &&
		m.Sold == that.Sold &&
		m.Purchased == that.Purchased &&
		m.NominalPercentage == that.NominalPercentage &&
		m.ImpactPercentage == that.ImpactPercentage &&
		m.EndPrice == that.EndPrice &&
		m.StartPrice == that.StartPrice &&
		m.AverageOrderCost == that.AverageOrderCost
}

func TestGetBaseAmountFromImpact(t *testing.T) {
	t.Parallel()
	cases := []struct {
		Name           string
		ImpactSlippage float64
		ReferencePrice float64
		BidLiquidity   Levels
		ExpectedShift  *Movement
		ExpectedError  error
	}{
		{
			Name:          "invalid slippage",
			ExpectedError: errInvalidImpactSlippage,
		},
		{
			Name:           "invalid slippage - exceed 100%",
			ImpactSlippage: 101,
			ExpectedError:  errInvalidSlippageCannotExceed100,
		},
		{
			Name:           "no reference price",
			ImpactSlippage: 1,
			ExpectedError:  errInvalidReferencePrice,
		},
		{
			Name:           "no liquidity",
			ImpactSlippage: 1,
			ReferencePrice: 10000,
			ExpectedError:  errNoLiquidity,
		},
		{
			Name:           "thrasher test",
			BidLiquidity:   Levels{{Price: 10000, Amount: 2}, {Price: 9900, Amount: 7}, {Price: 9800, Amount: 3}},
			ImpactSlippage: 1,
			ReferencePrice: 10000,
			ExpectedShift: &Movement{
				Sold:             2,
				Purchased:        20000,
				ImpactPercentage: 1,
				AverageOrderCost: 10000,
				StartPrice:       10000,
				EndPrice:         9900,
			},
		},
		{
			Name:           "consume first level and second level",
			BidLiquidity:   Levels{{Price: 10000, Amount: 2}, {Price: 9900, Amount: 7}, {Price: 9800, Amount: 3}},
			ImpactSlippage: 2,
			ReferencePrice: 10000,
			ExpectedShift: &Movement{
				Sold:             9,
				Purchased:        89300,
				AverageOrderCost: 9922.222222222223,
				ImpactPercentage: 2,
				StartPrice:       10000,
				EndPrice:         9800,
			},
		},
		{
			Name:           "consume full liquidity",
			BidLiquidity:   Levels{{Price: 10000, Amount: 2}, {Price: 9900, Amount: 7}, {Price: 9800, Amount: 3}},
			ImpactSlippage: 10,
			ReferencePrice: 10000,
			ExpectedShift: &Movement{
				Sold:                 12,
				Purchased:            118700,
				ImpactPercentage:     FullLiquidityExhaustedPercentage,
				AverageOrderCost:     9891.666666666666,
				StartPrice:           10000,
				EndPrice:             9800,
				FullBookSideConsumed: true,
			},
		},
	}

	for _, tt := range cases {
		t.Run(tt.Name, func(t *testing.T) {
			t.Parallel()
			depth := NewDepth(id)
			err := depth.LoadSnapshot(&Book{Bids: tt.BidLiquidity, LastUpdated: time.Now(), LastPushed: time.Now(), RestSnapshot: true})
			if err != nil {
				t.Fatal(err)
			}
			base, err := depth.bidLevels.hitBidsByImpactSlippage(tt.ImpactSlippage, tt.ReferencePrice)
			require.ErrorIs(t, err, tt.ExpectedError)

			if !base.IsEqual(tt.ExpectedShift) {
				t.Fatalf("%s quote received: '%+v' but expected: '%+v'",
					tt.Name, base, tt.ExpectedShift)
			}
		})
	}
}

func TestGetMovementByQuoteAmount(t *testing.T) {
	t.Parallel()
	cases := []struct {
		Name            string
		QuoteAmount     float64
		ReferencePrice  float64
		AskLiquidity    Levels
		ExpectedNominal float64
		ExpectedImpact  float64
		ExpectedCost    float64
		ExpectedError   error
	}{
		{
			Name:          "no amount",
			ExpectedError: errQuoteAmountInvalid,
		},
		{
			Name:          "no reference price",
			QuoteAmount:   1,
			ExpectedError: errInvalidReferencePrice,
		},
		{
			Name:           "not enough liquidity to service quote amount",
			QuoteAmount:    1,
			ReferencePrice: 1000,
			ExpectedError:  errNoLiquidity,
		},
		{
			Name:            "thrasher test",
			AskLiquidity:    Levels{{Price: 10000, Amount: 2}, {Price: 10100, Amount: 7}, {Price: 10200, Amount: 3}},
			QuoteAmount:     100900,
			ReferencePrice:  10000,
			ExpectedNominal: 0.8999999999999999,
			ExpectedImpact:  2,
			ExpectedCost:    900,
		},
		{
			Name:            "consume first level",
			AskLiquidity:    Levels{{Price: 10000, Amount: 2}, {Price: 10100, Amount: 7}, {Price: 10200, Amount: 3}},
			QuoteAmount:     20000,
			ReferencePrice:  10000,
			ExpectedNominal: 0,
			ExpectedImpact:  1,
			ExpectedCost:    0,
		},
		{
			Name:            "consume most of first level",
			AskLiquidity:    Levels{{Price: 10000, Amount: 2}, {Price: 10100, Amount: 7}, {Price: 10200, Amount: 3}},
			QuoteAmount:     15000,
			ReferencePrice:  10000,
			ExpectedNominal: 0,
			ExpectedImpact:  0,
			ExpectedCost:    0,
		},
		{
			Name:            "consume full liquidity",
			AskLiquidity:    Levels{{Price: 10000, Amount: 2}, {Price: 10100, Amount: 7}, {Price: 10200, Amount: 3}},
			QuoteAmount:     121300,
			ReferencePrice:  10000,
			ExpectedNominal: 1.0833333333333395,
			ExpectedImpact:  FullLiquidityExhaustedPercentage,
			ExpectedCost:    1300,
		},
	}

	for _, tt := range cases {
		t.Run(tt.Name, func(t *testing.T) {
			t.Parallel()
			depth := NewDepth(id)
			err := depth.LoadSnapshot(&Book{Asks: tt.AskLiquidity, LastUpdated: time.Now(), LastPushed: time.Now(), RestSnapshot: true})
			if err != nil {
				t.Fatal(err)
			}
			movement, err := depth.askLevels.getMovementByQuotation(tt.QuoteAmount, tt.ReferencePrice, false)
			require.ErrorIs(t, err, tt.ExpectedError)

			if movement == nil {
				return
			}
			if movement.NominalPercentage != tt.ExpectedNominal {
				t.Fatalf("nominal received: '%v' but expected: '%v'",
					movement.NominalPercentage, tt.ExpectedNominal)
			}

			if movement.ImpactPercentage != tt.ExpectedImpact {
				t.Fatalf("impact received: '%v' but expected: '%v'",
					movement.ImpactPercentage, tt.ExpectedImpact)
			}

			if movement.SlippageCost != tt.ExpectedCost {
				t.Fatalf("cost received: '%v' but expected: '%v'",
					movement.SlippageCost, tt.ExpectedCost)
			}
		})
	}
}

func TestLiftAsksByNominalSlippage(t *testing.T) {
	t.Parallel()
	cases := []struct {
		Name            string
		NominalSlippage float64
		ReferencePrice  float64
		AskLiquidity    Levels
		ExpectedShift   *Movement
		ExpectedError   error
	}{
		{
			Name:            "invalid slippage",
			NominalSlippage: -1,
			ExpectedError:   errInvalidNominalSlippage,
		},
		{
			Name:            "no reference price",
			NominalSlippage: 1,
			ExpectedError:   errInvalidReferencePrice,
		},
		{
			Name:            "no liquidity",
			NominalSlippage: 1,
			ReferencePrice:  10000,
			ExpectedError:   errNoLiquidity,
		},
		{
			Name:            "consume first level - one amount on second level",
			AskLiquidity:    Levels{{Price: 10000, Amount: 2}, {Price: 10100, Amount: 7}, {Price: 10200, Amount: 3}},
			NominalSlippage: 0.33333333333334,
			ReferencePrice:  10000,
			ExpectedShift: &Movement{
				Sold:              30100.000000000276, // <- expected rounding issue
				Purchased:         3.0000000000000275,
				AverageOrderCost:  10033.333333333333333333333333333,
				NominalPercentage: 0.33333333333334,
				StartPrice:        10000,
				EndPrice:          10100,
			},
		},
		{
			Name:            "last level total agg meeting 1 percent nominally",
			AskLiquidity:    Levels{{Price: 10000, Amount: 2}, {Price: 10100, Amount: 7}, {Price: 10200, Amount: 3}},
			NominalSlippage: 1,
			ReferencePrice:  10000,
			ExpectedShift: &Movement{
				Sold:              111100,
				Purchased:         11,
				AverageOrderCost:  10100,
				NominalPercentage: 1,
				StartPrice:        10000,
				EndPrice:          10200,
			},
		},
		{
			Name:            "take full second level",
			AskLiquidity:    Levels{{Price: 10000, Amount: 2}, {Price: 10100, Amount: 7}, {Price: 10200, Amount: 3}},
			NominalSlippage: 0.7777777777777738,
			ReferencePrice:  10000,
			ExpectedShift: &Movement{
				Sold:              90700,
				Purchased:         9,
				AverageOrderCost:  10077.777777777777,
				NominalPercentage: 0.7777777777777738,
				StartPrice:        10000,
				EndPrice:          10100,
			},
		},
		{
			Name:            "consume full liquidity",
			AskLiquidity:    Levels{{Price: 10000, Amount: 2}, {Price: 10100, Amount: 7}, {Price: 10200, Amount: 3}},
			NominalSlippage: 10,
			ReferencePrice:  10000,
			ExpectedShift: &Movement{
				Sold:                 121300,
				Purchased:            12,
				AverageOrderCost:     10108.333333333334,
				NominalPercentage:    1.0833333333333395,
				StartPrice:           10000,
				EndPrice:             10200,
				FullBookSideConsumed: true,
			},
		},
		{
			Name:            "scotts lovely slippery slippage requirements",
			AskLiquidity:    Levels{{Price: 10000, Amount: 2}, {Price: 10100, Amount: 7}, {Price: 10200, Amount: 3}},
			NominalSlippage: 0.00000000000000000000000000000000000000000000000000000000000000000000000000000000001,
			ReferencePrice:  10000,
			ExpectedShift: &Movement{
				Sold:             20000,
				Purchased:        2,
				AverageOrderCost: 10000,
				StartPrice:       10000,
				EndPrice:         10000,
			},
		},
		{
			Name:            "best ask further away than the slippage",
			AskLiquidity:    Levels{{Price: 10100, Amount: 2}, {Price: 10200, Amount: 3}},
			NominalSlippage: 0.5,
			ReferencePrice:  10000,
			ExpectedError:   errNoLiquidity,
		},
		{
			Name:            "best ask a price step past the slippage limit",
			AskLiquidity:    Levels{{Price: 1515000001, Amount: 2}},
			NominalSlippage: 1,
			ReferencePrice:  1500000000,
			ExpectedError:   errNoLiquidity,
		},
		{
			Name:            "best ask just past the slippage limit of a small reference price",
			AskLiquidity:    Levels{{Price: 0.0000010100000001, Amount: 2}},
			NominalSlippage: 1,
			ReferencePrice:  0.000001,
			ExpectedError:   errNoLiquidity,
		},
		{
			Name:            "best ask just past a slippage limit far above the reference price",
			AskLiquidity:    Levels{{Price: 101.0000000001, Amount: 2}},
			NominalSlippage: 10000,
			ReferencePrice:  1,
			ExpectedError:   errNoLiquidity,
		},
		{
			Name:           "best ask above the reference price without slippage",
			AskLiquidity:   Levels{{Price: 10100, Amount: 2}},
			ReferencePrice: 10000,
			ExpectedError:  errNoLiquidity,
		},
		{
			Name:            "best ask of zero below the reference price",
			AskLiquidity:    Levels{{Price: 0, Amount: 2}, {Price: 1, Amount: 2}},
			NominalSlippage: 1,
			ReferencePrice:  0.5,
			ExpectedShift: &Movement{
				Sold:                 2,
				Purchased:            4,
				AverageOrderCost:     0.5,
				StartPrice:           0.5,
				EndPrice:             1,
				FullBookSideConsumed: true,
			},
		},
		{
			Name:            "part of an ask past the slippage limit, behind less than one unit",
			AskLiquidity:    Levels{{Price: 1, Amount: 0.5}, {Price: 1.5, Amount: 0.5}},
			NominalSlippage: 10,
			ReferencePrice:  1,
			ExpectedShift: &Movement{
				Sold:              0.6875,
				Purchased:         0.625,
				AverageOrderCost:  1.1,
				NominalPercentage: 10,
				StartPrice:        1,
				EndPrice:          1.5,
			},
		},
		{
			Name:            "part of an ask past the slippage limit, behind one at zero",
			AskLiquidity:    Levels{{Price: 0, Amount: 1}, {Price: 2, Amount: 5}},
			NominalSlippage: 10,
			ReferencePrice:  1,
			ExpectedShift: &Movement{
				Sold:              22.0 / 9,
				Purchased:         20.0 / 9,
				AverageOrderCost:  1.1,
				NominalPercentage: 10,
				StartPrice:        1,
				EndPrice:          2,
			},
		},
		{
			Name:            "best ask at the slippage limit, which rounding puts past it",
			AskLiquidity:    Levels{{Price: 1.1, Amount: 5}, {Price: 1.2, Amount: 5}},
			NominalSlippage: 10,
			ReferencePrice:  1,
			ExpectedShift: &Movement{
				Sold:              5.5,
				Purchased:         5,
				AverageOrderCost:  1.1,
				NominalPercentage: 10,
				StartPrice:        1,
				EndPrice:          1.2,
			},
		},
		{
			Name:            "best ask at a slippage limit that rounds to less than its price",
			AskLiquidity:    Levels{{Price: 1.36, Amount: 5}},
			NominalSlippage: 36,
			ReferencePrice:  1,
			ExpectedShift: &Movement{
				Sold:                 6.8,
				Purchased:            5,
				AverageOrderCost:     1.36,
				NominalPercentage:    36,
				StartPrice:           1,
				EndPrice:             1.36,
				FullBookSideConsumed: true,
			},
		},
		{
			Name:            "best ask within the slippage limit, which rounding puts past it",
			AskLiquidity:    Levels{{Price: 1.3399999999999999, Amount: 25}},
			NominalSlippage: 34,
			ReferencePrice:  1,
			ExpectedShift: &Movement{
				Sold:                 33.5,
				Purchased:            25,
				AverageOrderCost:     1.34,
				NominalPercentage:    34,
				StartPrice:           1,
				EndPrice:             1.34,
				FullBookSideConsumed: true,
			},
		},
		{
			Name:            "best ask no further past the slippage limit than rounding is allowed",
			AskLiquidity:    Levels{{Price: 1.0100000000005, Amount: 5}},
			NominalSlippage: 1,
			ReferencePrice:  1,
			ExpectedShift: &Movement{
				Sold:                 5.05,
				Purchased:            5,
				AverageOrderCost:     1.01,
				NominalPercentage:    1,
				StartPrice:           1,
				EndPrice:             1.01,
				FullBookSideConsumed: true,
			},
		},
		{
			Name:            "ask at the slippage limit behind a sliver at zero, which rounding puts past it",
			AskLiquidity:    Levels{{Price: 0, Amount: 1e-13}, {Price: 1.1, Amount: 1e4}},
			NominalSlippage: 10,
			ReferencePrice:  1,
			ExpectedShift: &Movement{
				Sold:                 1.1e4,
				Purchased:            1e4,
				AverageOrderCost:     1.1,
				NominalPercentage:    10,
				StartPrice:           1,
				EndPrice:             1.1,
				FullBookSideConsumed: true,
			},
		},
		{
			Name:            "all of an ask past the slippage limit, and no more than it holds",
			AskLiquidity:    Levels{{Price: 475, Amount: 1e6}, {Price: 513, Amount: 7e6}, {Price: 520, Amount: 1e6}},
			NominalSlippage: 7,
			ReferencePrice:  475,
			ExpectedShift: &Movement{
				Sold:              4.066e9,
				Purchased:         8e6,
				AverageOrderCost:  508.25,
				NominalPercentage: 7,
				StartPrice:        475,
				EndPrice:          513,
			},
		},
	}

	for _, tt := range cases {
		t.Run(tt.Name, func(t *testing.T) {
			t.Parallel()
			depth := NewDepth(id)
			err := depth.LoadSnapshot(&Book{Asks: tt.AskLiquidity, LastUpdated: time.Now(), LastPushed: time.Now(), RestSnapshot: true})
			assert.NoError(t, err, "LoadSnapshot should not error")

			quote, err := depth.askLevels.liftAsksByNominalSlippage(tt.NominalSlippage, tt.ReferencePrice)
			if tt.ExpectedError != nil {
				assert.ErrorIs(t, err, tt.ExpectedError, "Should error correctly")
			} else {
				require.NoError(t, err, "liftAsksByNominalSlippage must not error")
				assertMovement(t, tt.ExpectedShift, quote)
			}
		})
	}
}

func TestGetQuoteAmountFromImpact(t *testing.T) {
	t.Parallel()
	cases := []struct {
		Name           string
		ImpactSlippage float64
		ReferencePrice float64
		AskLiquidity   Levels
		ExpectedShift  *Movement
		ExpectedError  error
	}{
		{
			Name:           "invalid slippage",
			ImpactSlippage: -1,
			ExpectedError:  errInvalidImpactSlippage,
		},
		{
			Name:           "no reference price",
			ImpactSlippage: 1,
			ExpectedError:  errInvalidReferencePrice,
		},
		{
			Name:           "no liquidity",
			ImpactSlippage: 1,
			ReferencePrice: 1000,
			ExpectedError:  errNoLiquidity,
		},
		{
			Name:           "thrasher test",
			AskLiquidity:   Levels{{Price: 10000, Amount: 2}, {Price: 10100, Amount: 7}, {Price: 10200, Amount: 3}},
			ImpactSlippage: 1,
			ReferencePrice: 10000,
			ExpectedShift: &Movement{
				Sold:             20000,
				Purchased:        2,
				AverageOrderCost: 10000,
				ImpactPercentage: 1,
				StartPrice:       10000,
				EndPrice:         10100,
			},
		},
		{
			Name:           "consume first level and second level",
			AskLiquidity:   Levels{{Price: 10000, Amount: 2}, {Price: 10100, Amount: 7}, {Price: 10200, Amount: 3}},
			ImpactSlippage: 2,
			ReferencePrice: 10000,
			ExpectedShift: &Movement{
				Sold:             90700,
				Purchased:        9,
				AverageOrderCost: 10077.777777777777777777777777778,
				ImpactPercentage: 2,
				StartPrice:       10000,
				EndPrice:         10200,
			},
		},
		{
			Name:           "consume full liquidity",
			AskLiquidity:   Levels{{Price: 10000, Amount: 2}, {Price: 10100, Amount: 7}, {Price: 10200, Amount: 3}},
			ImpactSlippage: 10,
			ReferencePrice: 10000,
			ExpectedShift: &Movement{
				Sold:                 121300,
				Purchased:            12,
				AverageOrderCost:     10108.333333333333333333333333333,
				ImpactPercentage:     FullLiquidityExhaustedPercentage,
				StartPrice:           10000,
				EndPrice:             10200,
				FullBookSideConsumed: true,
			},
		},
	}

	for _, tt := range cases {
		t.Run(tt.Name, func(t *testing.T) {
			t.Parallel()
			depth := NewDepth(id)
			err := depth.LoadSnapshot(&Book{Asks: tt.AskLiquidity, LastUpdated: time.Now(), LastPushed: time.Now(), RestSnapshot: true})
			assert.NoError(t, err, "LoadSnapshot should not error")

			quote, err := depth.askLevels.liftAsksByImpactSlippage(tt.ImpactSlippage, tt.ReferencePrice)
			if tt.ExpectedError != nil {
				assert.ErrorIs(t, err, tt.ExpectedError, "Should error correctly")
			} else {
				assertMovement(t, tt.ExpectedShift, quote)
			}
		})
	}
}

func TestGetHeadPrice(t *testing.T) {
	t.Parallel()
	depth := NewDepth(id)
	_, err := depth.bidLevels.getHeadPriceNoLock()
	require.ErrorIs(t, err, errNoLiquidity)
	_, err = depth.askLevels.getHeadPriceNoLock()
	require.ErrorIs(t, err, errNoLiquidity)

	err = depth.LoadSnapshot(&Book{Bids: bid, Asks: ask, LastUpdated: time.Now(), LastPushed: time.Now(), RestSnapshot: true})
	require.NoError(t, err, "LoadSnapshot must not error")

	val, err := depth.bidLevels.getHeadPriceNoLock()
	require.NoError(t, err)

	if val != 1336 {
		t.Fatal("unexpected value")
	}

	val, err = depth.askLevels.getHeadPriceNoLock()
	require.NoError(t, err)

	if val != 1337 {
		t.Fatal("unexpected value", val)
	}
}

func TestFinalizeFields(t *testing.T) {
	m := &Movement{}
	_, err := m.finalizeFields(0, 0, 0, 0, false)
	assert.ErrorIs(t, err, errInvalidCost, "finalizeFields should error when cost is invalid")

	_, err = m.finalizeFields(1, 0, 0, 0, false)
	assert.ErrorIs(t, err, errInvalidAmount, "finalizeFields should error when amount is invalid")

	_, err = m.finalizeFields(1, 1, 0, 0, false)
	assert.ErrorIs(t, err, errInvalidHeadPrice, "finalizeFields should error correctly with bad head price")

	// Test slippage as per https://en.wikipedia.org/wiki/Slippage_(finance)
	mov, err := m.finalizeFields(20000*151.11585, 20000, 151.08, 0, false)
	assert.NoError(t, err, "finalizeFields should not error")
	assert.InDelta(t, 717.0, mov.SlippageCost, 0.000000001, "SlippageCost should be correct")
}
