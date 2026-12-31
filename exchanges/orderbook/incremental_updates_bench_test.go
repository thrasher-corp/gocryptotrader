package orderbook

import (
	"strings"
	"testing"
	"time"
)

func BenchmarkProcessUpdate(b *testing.B) {
	b.Run("update or insert and delete", func(b *testing.B) {
		depth := NewDepth(id)
		if err := depth.LoadSnapshot(newSnapshot(256)); err != nil {
			b.Fatal(err)
		}

		updateTime := time.Unix(1, 0)
		updateOrInsertUpdate := &Update{
			UpdateTime: updateTime,
			Asks:       Levels{{Price: 1465.5, Amount: 2, ID: 1000}},
			Action:     UpdateOrInsertAction,
		}
		deleteUpdate := &Update{
			UpdateTime: updateTime,
			Asks:       Levels{{ID: 1000}},
			Action:     DeleteAction,
		}
		// The first insert grows the levels once, so it comes before b.Loop to keep that out of B/op
		if err := depth.ProcessUpdate(updateOrInsertUpdate); err != nil {
			b.Fatal(err)
		}
		if err := depth.ProcessUpdate(deleteUpdate); err != nil {
			b.Fatal(err)
		}
		b.ReportAllocs()
		for b.Loop() {
			if err := depth.ProcessUpdate(updateOrInsertUpdate); err != nil {
				b.Fatal(err)
			}
			if err := depth.ProcessUpdate(deleteUpdate); err != nil {
				b.Fatal(err)
			}
		}
	})

	for _, name := range []string{"validated 1000 levels", "validated 1000 levels without IDs"} {
		b.Run(name, func(b *testing.B) {
			d := NewDepth(id)
			snap := newSnapshot(1000)
			if strings.HasSuffix(name, "without IDs") {
				for i := range snap.Bids {
					snap.Bids[i].ID, snap.Asks[i].ID = 0, 0
				}
			}
			snap.ValidateOrderbook = true
			d.AssignOptions(snap)
			if err := d.LoadSnapshot(snap); err != nil {
				b.Fatal(err)
			}
			u := &Update{
				UpdateTime: time.Unix(1, 0),
				Bids:       Levels{{Price: 1337, Amount: 2}, {Price: 837, Amount: 3}},
				Asks:       Levels{{Price: 1338, Amount: 2}, {Price: 1838, Amount: 3}},
			}
			b.ReportAllocs()
			for b.Loop() {
				if err := d.ProcessUpdate(u); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
