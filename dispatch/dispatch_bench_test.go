package dispatch

import (
	"testing"
	"time"
	"uuid"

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

// BenchmarkRelayer relays each job to a subscriber with room to receive it, as one waiting to read would be
func BenchmarkRelayer(b *testing.B) {
	d := NewDispatcher()
	require.NoError(b, d.start(1, DefaultJobsLimit), "start must not error")
	b.Cleanup(func() { assert.NoError(b, d.stop(), "stop should not error") })
	id, err := d.getNewID(uuid.NewV4)
	require.NoError(b, err, "getNewID must not error")
	ready := make(chan any, 1)
	d.routesMtx.Lock()
	d.routes[id] = []chan any{ready}
	d.routesMtx.Unlock()
	data := new(int)
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	b.ReportAllocs()
	for b.Loop() {
		if err := d.publish(id, data); err != nil {
			b.Fatal(err)
		}
		deadline.Reset(5 * time.Second)
		select {
		case <-ready:
		case <-deadline.C:
			require.Fail(b, "relayer must relay each job within 5 seconds")
		}
	}
}
