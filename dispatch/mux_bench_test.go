package dispatch

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func BenchmarkSubscribe(b *testing.B) {
	d := NewDispatcher()
	err := d.start(DefaultMaxWorkers, DefaultJobsLimit)
	require.NoError(b, err, "start must not error")
	// Each sample starts more relayers, which would otherwise stay blocked for the run
	b.Cleanup(func() { assert.NoError(b, d.stop(), "stop should not error") })
	mux := GetNewMux(d)
	newID, err := mux.GetID()
	require.NoError(b, err, "GetID must not error")

	// Unsubscribing keeps the subscriber slice a steady length, as its growth moves B/op between runs
	for b.Loop() {
		pipe, err := mux.Subscribe(newID)
		if err != nil {
			b.Error(err)
			continue
		}
		if err := pipe.Release(); err != nil {
			b.Error(err)
		}
	}
}
