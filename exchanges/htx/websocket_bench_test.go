package htx

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
)

func BenchmarkWebsocketSubscriptionKeyLookup(b *testing.B) {
	for _, count := range []int{16, 400, 2660} {
		for _, indexed := range []bool{false, true} {
			b.Run(fmt.Sprintf("subscriptions=%d/indexed=%t", count, indexed), func(b *testing.B) {
				store := subscription.NewStore()
				for i := range count {
					sub := &subscription.Subscription{QualifiedChannel: fmt.Sprintf("market.%d.detail", i)}
					sub.SetKey(wsSubscriptionKey{ExactKey: &subscription.ExactKey{Subscription: sub}})
					require.NoError(b, store.Add(sub), "benchmark subscriptions must register")
				}
				query := wsSubscriptionKey{ExactKey: &subscription.ExactKey{Subscription: &subscription.Subscription{QualifiedChannel: fmt.Sprintf("market.%d.detail", count-1)}}}
				var lookup any = query
				if !indexed {
					lookup = struct{ subscription.MatchableKey }{query}
				}
				for b.Loop() {
					store.Get(lookup)
				}
			})
		}
	}
}
