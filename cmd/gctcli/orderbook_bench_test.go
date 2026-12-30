package main

import (
	"fmt"
	"testing"
	"time"

	"github.com/thrasher-corp/gocryptotrader/gctrpc"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func BenchmarkOrderbookRendering(b *testing.B) {
	for _, stringValues := range []bool{false, true} {
		book := &gctrpc.OrderbookResponse{
			Pair:        &gctrpc.CurrencyPair{Base: "BTC", Quote: "USD"},
			LastUpdated: timestamppb.New(time.Unix(1_700_000_000, 123_456_789)),
		}
		for i := range 100 {
			book.Bids = append(book.Bids, &gctrpc.OrderbookItem{Price: 60000 - float64(i), Amount: 0.125})
			book.Asks = append(book.Asks, &gctrpc.OrderbookItem{Price: 60001 + float64(i), Amount: 0.25})
			if stringValues {
				book.Bids[i].StrPrice = fmt.Sprintf("%.8f", book.Bids[i].Price)
				book.Bids[i].StrAmount = "0.12500000"
				book.Asks[i].StrPrice = fmt.Sprintf("%.8f", book.Asks[i].Price)
				book.Asks[i].StrAmount = "0.25000000"
			}
		}
		for _, depth := range []int{10, 50, 100} {
			for _, exchangeStyle := range []bool{false, true} {
				b.Run(fmt.Sprintf("strings=%t/depth=%d/exchangeStyle=%t", stringValues, depth, exchangeStyle), func(b *testing.B) {
					var writer orderbookCountingWriter
					b.ReportAllocs()
					for b.Loop() {
						if err := renderOrderbook(&writer, book, exchangeStyle, depth); err != nil {
							b.Fatal(err)
						}
					}
					b.ReportMetric(float64(writer.writes)/float64(b.N), "writes/frame")
				})
			}
		}
	}
}
