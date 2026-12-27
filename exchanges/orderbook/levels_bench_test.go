package orderbook

import "testing"

func BenchmarkLoad(b *testing.B) {
	ts := Levels{}
	for b.Loop() {
		ts.load(ask)
	}
}

func BenchmarkUpdateByID(b *testing.B) {
	asks := Levels{}
	asksSnapshot := Levels{
		{Price: 1, Amount: 1, ID: 1},
		{Price: 3, Amount: 1, ID: 3},
		{Price: 5, Amount: 1, ID: 5},
		{Price: 7, Amount: 1, ID: 7},
		{Price: 9, Amount: 1, ID: 9},
		{Price: 11, Amount: 1, ID: 11},
	}
	asks.load(asksSnapshot)

	for b.Loop() {
		err := asks.updateByID(asksSnapshot)
		if err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDeleteByID(b *testing.B) {
	asks := Levels{}
	asksSnapshot := Levels{
		{Price: 1, Amount: 1, ID: 1},
		{Price: 3, Amount: 1, ID: 3},
		{Price: 5, Amount: 1, ID: 5},
		{Price: 7, Amount: 1, ID: 7},
		{Price: 9, Amount: 1, ID: 9},
		{Price: 11, Amount: 1, ID: 11},
	}
	asks.load(asksSnapshot)

	for b.Loop() {
		err := asks.deleteByID(asksSnapshot, false)
		if err != nil {
			b.Fatal(err)
		}
		asks.load(asksSnapshot) // reset
	}
}

func BenchmarkRetrieve(b *testing.B) {
	asks := Levels{}
	asksSnapshot := Levels{
		{Price: 1, Amount: 1, ID: 1},
		{Price: 3, Amount: 1, ID: 3},
		{Price: 5, Amount: 1, ID: 5},
		{Price: 7, Amount: 1, ID: 7},
		{Price: 9, Amount: 1, ID: 9},
		{Price: 11, Amount: 1, ID: 11},
	}
	asks.load(asksSnapshot)

	for b.Loop() {
		_ = asks.retrieve(6)
	}
}

func BenchmarkUpdateInsertByPrice(b *testing.B) {
	for _, tc := range []struct {
		name    string
		book    Levels
		updates Levels
	}{
		{name: "amend", book: ask, updates: Levels{{Price: 1337, Amount: 2}, {Price: 1337, Amount: 1}}},
		{name: "insert and delete", book: ask, updates: Levels{{Price: 1337.5, Amount: 2}, {Price: 1337.5, Amount: 0}}},
		{name: "1000 levels", book: newAsks(0, 1000), updates: Levels{
			{Price: 1338, Amount: 2},   // top of book
			{Price: 1600, Amount: 3},   // quarter depth
			{Price: 1838, Amount: 4},   // mid book
			{Price: 2100.5, Amount: 2}, // deep insert
			{Price: 2100.5, Amount: 0}, // deep delete
			{Price: 2337, Amount: 5},   // tail
		}},
		{name: "insert and delete at 20000 levels", book: newAsks(0, 20000), updates: Levels{{Price: 1337.5, Amount: 2}, {Price: 1337.5, Amount: 0}}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			a := askLevels{}
			a.load(tc.book)
			a.updateInsertByPrice(tc.updates, 0) // Grows the book for an insert before updates are timed
			b.ReportAllocs()
			for b.Loop() {
				a.updateInsertByPrice(tc.updates, 0)
			}
		})
	}
}

func BenchmarkUpdateInsertByID(b *testing.B) {
	for _, tc := range []struct {
		name    string
		book    Levels
		compare comparison
	}{
		{name: "asks", compare: askCompare, book: Levels{
			{Price: 1, Amount: 1, ID: 1},
			{Price: 3, Amount: 1, ID: 3},
			{Price: 5, Amount: 1, ID: 5},
			{Price: 7, Amount: 1, ID: 7},
			{Price: 9, Amount: 1, ID: 9},
			{Price: 11, Amount: 1, ID: 11},
		}},
		{name: "bids", compare: bidCompare, book: Levels{
			{Price: 0.5, Amount: 2, ID: 0},
			{Price: 1, Amount: 2, ID: 1},
			{Price: 3, Amount: 2, ID: 3},
			{Price: 12, Amount: 2, ID: 5},
			{Price: 7, Amount: 2, ID: 7},
			{Price: 9, Amount: 2, ID: 9},
			{Price: 11, Amount: 2, ID: 11},
		}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			levels := Levels{}
			levels.load(tc.book)
			b.ReportAllocs()
			for b.Loop() {
				if err := levels.updateInsertByID(tc.book, tc.compare); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
