package common

import (
	"context"
	"testing"
)

func BenchmarkCounter(b *testing.B) {
	c := Counter{}
	for b.Loop() {
		c.IncrementAndGet()
	}
}

// The context benchmarks store their results here, so that what they return is allocated as it is for their callers,
// which pass it on
var (
	benchmarkFrozenContextSink FrozenContext
	benchmarkContextSink       any
)

// BenchmarkFreezeContext freezes a context without and with a value for the registered key, as relaying each websocket
// message does
func BenchmarkFreezeContext(b *testing.B) {
	keys := contextKeys.Load()
	b.Cleanup(func() { contextKeys.Store(keys) })
	type key string
	k := key("BenchmarkFreezeContext")
	contextKeys.Store(nil)
	RegisterContextKey(k)
	for _, tc := range []struct {
		name  string
		value any
	}{
		{name: "registered key absent"},
		{name: "registered key present", value: "value"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			ctx := context.Background()
			if tc.value != nil {
				ctx = context.WithValue(ctx, k, tc.value)
			}
			for b.Loop() {
				benchmarkFrozenContextSink = FreezeContext(ctx)
			}
		})
	}
}

// BenchmarkMergeContext merges nothing and a frozen value into a context, as thawing a buffered orderbook update's
// context does
func BenchmarkMergeContext(b *testing.B) {
	type key string
	for _, tc := range []struct {
		name   string
		frozen FrozenContext
	}{
		{name: "nothing frozen"},
		{name: "frozen value", frozen: FrozenContext{key("k"): "value"}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			for b.Loop() {
				benchmarkContextSink = MergeContext(context.Background(), tc.frozen)
			}
		})
	}
}
