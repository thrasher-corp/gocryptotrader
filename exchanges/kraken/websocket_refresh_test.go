package kraken

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/stream"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
)

// spotBalancesServer serves Get Extended Balance's reply to the refreshes the balances channel starts, counting them
type spotBalancesServer struct {
	mu    sync.Mutex
	reads int
	// replies answers the first reads in turn, and reply the reads after them
	replies []string
	reply   string
}

func (s *spotBalancesServer) handle(t *testing.T) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		if !assert.Equal(t, "/0/private/BalanceEx", r.URL.Path, "only the extended balances should be read") {
			http.Error(w, "unexpected request", http.StatusNotFound)
			return
		}
		s.mu.Lock()
		s.reads++
		reply := s.reply
		if len(s.replies) > 0 {
			reply, s.replies = s.replies[0], s.replies[1:]
		}
		s.mu.Unlock()
		_, err := w.Write([]byte(reply))
		assert.NoError(t, err, "Write should not error")
	}
}

func (s *spotBalancesServer) setReply(reply string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reply = reply
}

func (s *spotBalancesServer) readCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reads
}

// assertStoredSpotBalances waits for the stored spot balances to be exp, as balances refresh in the background
func assertStoredSpotBalances(t *testing.T, ex *Exchange, exp accounts.CurrencyBalances, msg string) {
	t.Helper()
	assert.EventuallyWithT(t, func(c *assert.CollectT) {
		got, err := ex.Accounts.CurrencyBalances(ex.GetDefaultCredentials(), asset.Spot)
		if !assert.NoError(c, err, "CurrencyBalances should not error") {
			return
		}
		for code, b := range got {
			b.UpdatedAt = time.Time{}
			got[code] = b
		}
		assert.Equal(c, exp, got, msg)
	}, testWaitTimeout, time.Millisecond, msg)
}

// spotLedgerWithdrawal is a balances channel update reporting a withdrawal that leaves 1 BTC
var spotLedgerWithdrawal = &wsChannelMessage{Type: "update", Data: json.RawMessage(`[{"ledger_id":"L4UESK-KG3EQ-UFO4T5","type":"withdrawal","asset":"BTC","asset_class":"currency","wallet_type":"spot","wallet_id":"main","amount":-0.2,"fee":0,"balance":1,"timestamp":"2023-09-22T10:33:05.709993Z"}]`)}

// useConnectedRefreshers has an exchange's REST refreshes carry on as they do while its websocket is connected
func useConnectedRefreshers(ex *Exchange) {
	connected := func() bool { return true }
	ex.spotBalances.active, ex.spotOrders.active = connected, connected
}

// readingSpotOrders reports whether any account's refresher of finished spot orders is running
func readingSpotOrders(ex *Exchange) bool {
	ex.spotOrders.mu.Lock()
	defer ex.spotOrders.mu.Unlock()
	for _, r := range ex.spotOrders.accounts {
		r.mu.Lock()
		running := r.running
		r.mu.Unlock()
		if running {
			return true
		}
	}
	return false
}

func TestWebsocketRefresher(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var calls [][]string
	started, release := make(chan struct{}, 1), make(chan struct{})
	r := &wsRefresher{interval: time.Millisecond}
	refresh := func(_ context.Context, keys []string) []string {
		mu.Lock()
		calls = append(calls, keys)
		first := len(calls) == 1
		mu.Unlock()
		if first {
			started <- struct{}{}
			<-release
		}
		return nil
	}
	callCount := func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(calls)
	}
	r.refresh(t.Context(), refresh, "a")
	select {
	case <-started:
	case <-time.After(testWaitTimeout):
		require.FailNow(t, "the refresh must start")
	}
	// Keys asked for while a refresh runs wait for the next, which takes them together
	for _, k := range []string{"b", "c", "b"} {
		r.refresh(t.Context(), refresh, k)
	}
	assert.Never(t, func() bool { return callCount() > 1 }, 50*time.Millisecond, time.Millisecond, "a refresh should not start while another runs")
	close(release)
	assert.Eventually(t, func() bool { return callCount() == 2 }, testWaitTimeout, time.Millisecond, "the keys asked for during a refresh should be refreshed once more")
	assert.Never(t, func() bool { return callCount() > 2 }, 50*time.Millisecond, time.Millisecond, "a refresh with nothing pending should start no other")
	mu.Lock()
	assert.Equal(t, [][]string{{"a"}, {"b", "c"}}, calls, "each refresh should take the keys pending once each")
	mu.Unlock()
	assert.Eventually(t, func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return !r.running
	}, testWaitTimeout, time.Millisecond, "the refresher should stop once nothing is pending")

	t.Run("unsettled keys refreshed for their attempts", func(t *testing.T) {
		t.Parallel()
		var mu sync.Mutex
		attempts := make(map[string]int)
		r := &wsRefresher{interval: time.Millisecond}
		// Settles nothing, as REST still lagging the websocket would
		refresh := func(_ context.Context, keys []string) []string {
			mu.Lock()
			defer mu.Unlock()
			for _, k := range keys {
				attempts[k]++
			}
			return keys
		}
		attemptsOf := func(k string) int {
			mu.Lock()
			defer mu.Unlock()
			return attempts[k]
		}
		idle := func() bool {
			r.mu.Lock()
			defer r.mu.Unlock()
			return !r.running
		}
		r.refresh(t.Context(), refresh, "a")
		require.Eventually(t, idle, testWaitTimeout, time.Millisecond, "the refresher must stop once a key has had its attempts")
		assert.Equal(t, wsRefreshAttempts, attemptsOf("a"), "an unsettled key should be refreshed wsRefreshAttempts times")

		// A key asked for again has its attempts afresh
		r.refresh(t.Context(), refresh, "a")
		require.Eventually(t, idle, testWaitTimeout, time.Millisecond, "the refresher must stop once a key has had its attempts")
		assert.Equal(t, 2*wsRefreshAttempts, attemptsOf("a"), "a key asked for again should have its attempts afresh")

		// So does a key asked for again while it waits for another attempt, as a run leaves a key refreshed twice
		r.mu.Lock()
		r.running, r.pending = true, map[string]int{"b": 2}
		r.mu.Unlock()
		r.refresh(t.Context(), refresh, "b")
		go r.run(t.Context(), refresh, time.Millisecond)
		require.Eventually(t, idle, testWaitTimeout, time.Millisecond, "the refresher must stop once a key has had its attempts")
		assert.Equal(t, wsRefreshAttempts, attemptsOf("b"), "a key asked for again while it waits for another attempt should have its attempts afresh")

		// And a key asked for again while it is being refreshed
		started, resume := make(chan struct{}), make(chan struct{})
		var once sync.Once
		blocking := func(ctx context.Context, keys []string) []string {
			once.Do(func() {
				close(started)
				<-resume
			})
			return refresh(ctx, keys)
		}
		r.refresh(t.Context(), blocking, "c")
		select {
		case <-started:
		case <-time.After(testWaitTimeout):
			require.FailNow(t, "the refresh must start")
		}
		r.refresh(t.Context(), blocking, "c")
		close(resume)
		require.Eventually(t, idle, testWaitTimeout, time.Millisecond, "the refresher must stop once a key has had its attempts")
		assert.Equal(t, 1+wsRefreshAttempts, attemptsOf("c"), "a key asked for again while it is being refreshed should have its attempts afresh")
	})

	t.Run("settled keys passed over within the retention", func(t *testing.T) {
		t.Parallel()
		var mu sync.Mutex
		var calls [][]string
		started, release := make(chan struct{}, 1), make(chan struct{})
		r := &wsRefresher{interval: time.Millisecond, settledRetention: time.Hour}
		refresh := func(_ context.Context, keys []string) []string {
			mu.Lock()
			calls = append(calls, keys)
			first := len(calls) == 1
			mu.Unlock()
			if first {
				started <- struct{}{}
				<-release
			}
			return nil
		}
		callCount := func() int {
			mu.Lock()
			defer mu.Unlock()
			return len(calls)
		}
		idle := func() bool {
			r.mu.Lock()
			defer r.mu.Unlock()
			return !r.running
		}
		r.refresh(t.Context(), refresh, "a")
		select {
		case <-started:
		case <-time.After(testWaitTimeout):
			require.FailNow(t, "the refresh must start")
		}
		// Asked for again while it is being settled, the key has its answer once settled
		r.refresh(t.Context(), refresh, "a")
		close(release)
		require.Eventually(t, idle, testWaitTimeout, time.Millisecond, "the refresher must stop once the key is settled")
		assert.Equal(t, 1, callCount(), "a key asked for again while it was being settled should not be refreshed again")

		r.refresh(t.Context(), refresh, "a")
		assert.Never(t, func() bool { return callCount() > 1 }, 20*time.Millisecond, time.Millisecond, "a key settled within the retention should be passed over")
		r.mu.Lock()
		r.settled["a"] = time.Now().Add(-2 * time.Hour)
		r.mu.Unlock()
		r.refresh(t.Context(), refresh, "a")
		assert.Eventually(t, func() bool { return callCount() == 2 }, testWaitTimeout, time.Millisecond, "a key settled before the retention should be refreshed again")
	})

	t.Run("stops once the websocket disconnects", func(t *testing.T) {
		t.Parallel()
		var mu sync.Mutex
		calls := 0
		connected := false
		r := &wsRefresher{interval: time.Millisecond, active: func() bool {
			mu.Lock()
			defer mu.Unlock()
			return connected
		}}
		refresh := func(_ context.Context, keys []string) []string {
			mu.Lock()
			defer mu.Unlock()
			calls++
			return keys
		}
		callCount := func() int {
			mu.Lock()
			defer mu.Unlock()
			return calls
		}
		r.refresh(t.Context(), refresh, "a")
		require.Eventually(t, func() bool {
			r.mu.Lock()
			defer r.mu.Unlock()
			return !r.running
		}, testWaitTimeout, time.Millisecond, "the refresher must stop once the websocket has disconnected")
		assert.Equal(t, 1, callCount(), "a refresh should be made once while the websocket is disconnected, for the message that started it")
		r.mu.Lock()
		assert.Empty(t, r.pending, "the refresher should drop the keys pending when it stops")
		r.mu.Unlock()

		// A message on a new connection starts a refresh again
		mu.Lock()
		connected = true
		mu.Unlock()
		r.refresh(t.Context(), refresh, "a")
		assert.Eventually(t, func() bool { return callCount() == 1+wsRefreshAttempts }, testWaitTimeout, time.Millisecond, "a refresh should be made again while the websocket is connected")
	})
}

type refreshTestKey struct{}

// refreshRecorder records the refreshes a refresher makes: the keys and context of each, and when each was made. Each
// refresh waits for gate when it is set, and returns as unsettled the keys unsettle returns for the refresh's number,
// counting from 1, settling every key when unsettle is nil
type refreshRecorder struct {
	mu       sync.Mutex
	keys     [][]string
	contexts []context.Context
	times    []time.Time
	gate     chan struct{}
	unsettle func(n int, keys []string) []string
}

func (rec *refreshRecorder) refresh(ctx context.Context, keys []string) []string {
	if rec.gate != nil {
		<-rec.gate
	}
	rec.mu.Lock()
	rec.keys = append(rec.keys, keys)
	rec.contexts = append(rec.contexts, ctx)
	rec.times = append(rec.times, time.Now())
	n := len(rec.keys)
	rec.mu.Unlock()
	if rec.unsettle == nil {
		return nil
	}
	return rec.unsettle(n, keys)
}

func (rec *refreshRecorder) made() (keys [][]string, times []time.Time) {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return slices.Clone(rec.keys), slices.Clone(rec.times)
}

// lockFree reports whether nothing holds a refresher's lock, without waiting for it
func lockFree(r *wsRefresher) bool {
	if !r.mu.TryLock() {
		return false
	}
	r.mu.Unlock()
	return true
}

// refresherState copies a refresher's maps under its lock, as a run goes on changing them once the lock is released.
// It is called with no run started or after synctest.Wait, when nothing should hold the lock, and takes it without
// waiting, as a mutex wait is not durable, so a lock left held would hang the bubble
func refresherState(t *testing.T, r *wsRefresher) (running bool, pending map[string]int, settled map[string]time.Time) {
	t.Helper()
	if !assert.True(t, r.mu.TryLock(), "nothing should hold the refresher's lock between its refreshes") {
		return false, nil, nil
	}
	defer r.mu.Unlock()
	return r.running, maps.Clone(r.pending), maps.Clone(r.settled)
}

// askAgain asks for keys while a run refreshes them, as a refresh call made then does. It takes the lock without
// waiting, as a mutex wait is not durable, so a run holding the lock while it refreshes would hang the bubble
func askAgain(t *testing.T, r *wsRefresher, keys ...string) {
	t.Helper()
	if !assert.True(t, r.mu.TryLock(), "run should release the refresher's lock while it refreshes") {
		return
	}
	defer r.mu.Unlock()
	for _, k := range keys {
		r.pending[k] = 0
	}
}

func TestWebsocketRefresherRefresh(t *testing.T) {
	t.Parallel()
	// Not parallel, so that it fails the test before the bubbles below start: a mutex wait is not durable, so a lock left
	// held would hang them until the binary's timeout
	if !t.Run("the refresher's lock released by every call and for its run, on the real clock", func(t *testing.T) {
		r := &wsRefresher{interval: time.Millisecond}
		refreshed, release := make(chan bool, 1), make(chan struct{})
		releaseRefresh := sync.OnceFunc(func() { close(release) })
		t.Cleanup(releaseRefresh)
		var once sync.Once
		refresh := func(context.Context, []string) []string {
			free := lockFree(r)
			once.Do(func() {
				refreshed <- free
				select {
				case <-release:
				case <-time.After(testWaitTimeout):
				}
			})
			return nil
		}
		r.refresh(t.Context(), refresh)
		require.True(t, lockFree(r), "refresh must release the refresher's lock without a key to refresh")
		r.refresh(t.Context(), refresh, "a")
		select {
		case free := <-refreshed:
			require.True(t, free, "run must release the refresher's lock while it refreshes")
		case <-time.After(testWaitTimeout):
			require.FailNow(t, "refresh must release the refresher's lock for its run to refresh")
		}
		r.refresh(t.Context(), refresh, "b")
		free := lockFree(r)
		releaseRefresh()
		require.True(t, free, "refresh must release the refresher's lock while a run refreshes")
		require.Eventually(t, func() bool {
			if !r.mu.TryLock() {
				return false
			}
			defer r.mu.Unlock()
			return !r.running
		}, testWaitTimeout, time.Millisecond, "the run must stop once nothing is pending")
	}) {
		t.FailNow()
	}
	t.Run("a refresh started for the keys asked for", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			rec := new(refreshRecorder)
			r := &wsRefresher{interval: time.Second}
			start := time.Now()
			r.refresh(t.Context(), rec.refresh, "b", "a")
			synctest.Wait()
			keys, times := rec.made()
			assert.Equal(t, [][]string{{"a", "b"}}, keys, "refresh should start a refresh of the keys asked for")
			assert.Equal(t, []time.Time{start}, times, "refresh should start the refresh at once")
			running, pending, _ := refresherState(t, r)
			assert.True(t, running, "refresh should record the refresh it started as running until it ends")
			assert.Empty(t, pending, "the refresh started should take the keys asked for")
			// A bubble cannot end while the run sleeps
			time.Sleep(time.Hour)
		})
	})
	t.Run("keys asked for at once refreshed together without an interval", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			rec := new(refreshRecorder)
			r := new(wsRefresher)
			r.refresh(t.Context(), rec.refresh, "b", "a")
			time.Sleep(time.Hour)
			keys, _ := rec.made()
			assert.Equal(t, [][]string{{"a", "b"}}, keys, "refresh should refresh the keys asked for at once in one refresh")
		})
	})
	t.Run("keys asked for during a refresh left to it", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			rec := new(refreshRecorder)
			r := &wsRefresher{interval: time.Second, running: true}
			r.refresh(t.Context(), rec.refresh, "b", "a", "b")
			synctest.Wait()
			keys, _ := rec.made()
			assert.Empty(t, keys, "refresh should start no refresh while another runs")
			_, pending, _ := refresherState(t, r)
			assert.Equal(t, map[string]int{"a": 0, "b": 0}, pending, "refresh should leave each key asked for pending once, for the refresh running")
			// Lets a run started in error stop, as a bubble cannot end while it sleeps
			time.Sleep(time.Hour)
		})
	})
	t.Run("a key asked for after a settled key while a run waits its interval left to that run", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			rec := new(refreshRecorder)
			r := &wsRefresher{interval: time.Second, settledRetention: time.Minute}
			start := time.Now()
			r.refresh(t.Context(), rec.refresh, "a")
			synctest.Wait()
			r.refresh(t.Context(), rec.refresh, "a")
			running, _, _ := refresherState(t, r)
			assert.True(t, running, "refresh should leave the run waiting its interval recorded as running when asked for a settled key")
			r.refresh(t.Context(), rec.refresh, "b")
			time.Sleep(time.Hour)
			keys, times := rec.made()
			assert.Equal(t, [][]string{{"a"}, {"b"}}, keys, "refresh should leave the key asked for after a settled key to the run waiting its interval")
			assert.Equal(t, []time.Time{start, start.Add(time.Second)}, times, "the run waiting its interval should refresh the key asked for after a settled key an interval after its last refresh")
		})
	})
	for _, tc := range []struct {
		name      string
		retention time.Duration
	}{
		{"a key asked for again has its attempts afresh", 0},
		{"a key asked for again has its attempts afresh within a retention", time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := &wsRefresher{interval: time.Second, running: true, settledRetention: tc.retention, pending: map[string]int{"a": 3, "b": 2, "c": wsRefreshAttempts - 1}}
				r.refresh(t.Context(), new(refreshRecorder).refresh, "a", "c")
				synctest.Wait()
				_, pending, _ := refresherState(t, r)
				assert.Equal(t, map[string]int{"a": 0, "b": 2, "c": 0}, pending, "refresh should start the attempts of a key asked for again afresh, even before its last, leaving the others'")
				// Lets a run started in error stop, as a bubble cannot end while it sleeps
				time.Sleep(time.Hour)
			})
		})
	}
	t.Run("settled keys passed over within the retention", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			// A bubble's clock starts on a whole second, which would hide a time cut to one
			time.Sleep(123456789 * time.Nanosecond)
			now := time.Now()
			r := &wsRefresher{interval: time.Second, running: true, settledRetention: time.Hour, settled: map[string]time.Time{
				"a": now.Add(-time.Hour),
				"b": now.Add(-time.Hour - time.Nanosecond),
				"c": now.Add(-2 * time.Hour),
			}}
			r.refresh(t.Context(), new(refreshRecorder).refresh, "a", "b", "d")
			synctest.Wait()
			_, pending, settled := refresherState(t, r)
			assert.Equal(t, map[string]int{"b": 0, "d": 0}, pending, "refresh should pass over a key settled within the retention, and ask for a key settled before it")
			assert.Equal(t, map[string]time.Time{"a": now.Add(-time.Hour)}, settled, "refresh should forget the keys settled before the retention")
			// Lets a run started in error stop, as a bubble cannot end while it sleeps
			time.Sleep(time.Hour)
		})
	})
	t.Run("a key settled before a retention shorter than the interval asked for", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			r := &wsRefresher{interval: time.Second, running: true, settledRetention: 500 * time.Millisecond, settled: map[string]time.Time{"a": time.Now().Add(-750 * time.Millisecond)}}
			r.refresh(t.Context(), new(refreshRecorder).refresh, "a")
			synctest.Wait()
			_, pending, settled := refresherState(t, r)
			assert.Equal(t, map[string]int{"a": 0}, pending, "refresh should ask for a key settled before the retention, though within the interval")
			assert.Empty(t, settled, "refresh should forget a key settled before the retention")
			// Lets a run started in error stop, as a bubble cannot end while it sleeps
			time.Sleep(time.Hour)
		})
	})
	for _, tc := range []struct {
		name string
		keys []string
	}{
		{"a key not settled refreshed while others are kept settled", []string{"new"}},
		{"a key not settled refreshed beside a key asked for again while kept settled", []string{"old", "new"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				now := time.Now()
				rec := new(refreshRecorder)
				r := &wsRefresher{interval: time.Second, settledRetention: time.Minute, settled: map[string]time.Time{"old": now, "stale": now.Add(-2 * time.Minute)}}
				r.refresh(t.Context(), rec.refresh, tc.keys...)
				synctest.Wait()
				keys, _ := rec.made()
				assert.Equal(t, [][]string{{"new"}}, keys, "refresh should start a refresh of the key not settled alone, whatever else is settled or asked for")
				_, _, settled := refresherState(t, r)
				assert.Equal(t, map[string]time.Time{"old": now, "new": now}, settled, "refresh should forget every key settled before the retention, asked for or not, and keep those settled within it")
				// A bubble cannot end while the run sleeps
				time.Sleep(time.Hour)
			})
		})
	}
	for _, tc := range []struct {
		name string
		keys []string
	}{
		{"no refresh started without a key", nil},
		{"no refresh started for a key settled within the retention", []string{"a"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				rec := new(refreshRecorder)
				r := &wsRefresher{interval: time.Second, settledRetention: time.Hour, settled: map[string]time.Time{"a": time.Now()}}
				r.refresh(t.Context(), rec.refresh, tc.keys...)
				// Read at once, as a run started without a key would stop before synctest.Wait returned
				running, pending, _ := refresherState(t, r)
				assert.False(t, running, "refresh should start no run without a key to refresh")
				assert.Empty(t, pending, "refresh should hold no key pending without a key to refresh")
				synctest.Wait()
				keys, _ := rec.made()
				assert.Empty(t, keys, "refresh should start no refresh without a key to refresh")
				// Lets a run started in error stop, as a bubble cannot end while it sleeps
				time.Sleep(time.Hour)
			})
		})
	}
	t.Run("the refresh outlives the context of the message that started it", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			rec := &refreshRecorder{gate: make(chan struct{})}
			r := &wsRefresher{interval: time.Second}
			ctx, cancel := context.WithCancel(context.WithValue(t.Context(), refreshTestKey{}, "message"))
			r.refresh(ctx, rec.refresh, "a")
			cancel()
			close(rec.gate)
			// A bubble cannot end while the run sleeps
			time.Sleep(time.Hour)
			rec.mu.Lock()
			contexts := rec.contexts
			rec.mu.Unlock()
			require.Len(t, contexts, 1, "refresh must start a refresh")
			assert.NoError(t, contexts[0].Err(), "the refresh should run on once the context of the message that started it has ended")
			assert.Equal(t, "message", contexts[0].Value(refreshTestKey{}), "the refresh should keep the values of the context of the message that started it")
		})
	})
	for _, tc := range []struct {
		name          string
		interval, exp time.Duration
	}{
		{"refreshes the interval apart", time.Second, time.Second},
		{"refreshes an interval longer than wsRefreshInterval apart", 2 * wsRefreshInterval, 2 * wsRefreshInterval},
		{"refreshes wsRefreshInterval apart without an interval", 0, wsRefreshInterval},
		{"refreshes an interval shorter than a millisecond apart", 500 * time.Microsecond, 500 * time.Microsecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				rec := &refreshRecorder{unsettle: func(n int, keys []string) []string {
					if n == 1 {
						return keys
					}
					return nil
				}}
				r := &wsRefresher{interval: tc.interval}
				start := time.Now()
				r.refresh(t.Context(), rec.refresh, "a")
				time.Sleep(time.Hour)
				_, times := rec.made()
				assert.Equal(t, []time.Time{start, start.Add(tc.exp)}, times, "refresh should start a run that refreshes the refresher's interval apart")
			})
		})
	}
}

func TestWebsocketRefresherRun(t *testing.T) {
	t.Parallel()
	// Not parallel, so that it fails the test before the bubbles below start: a mutex wait is not durable, so a run left
	// waiting on the refresher's lock would hang them until the binary's timeout
	if !t.Run("a key refreshed twice, on the real clock", func(t *testing.T) {
		r := &wsRefresher{running: true, pending: map[string]int{"a": 0}}
		rec := &refreshRecorder{unsettle: func(n int, keys []string) []string {
			if n == 1 {
				return keys
			}
			return nil
		}}
		done := make(chan struct{})
		go func() {
			defer close(done)
			r.run(t.Context(), rec.refresh, time.Millisecond)
		}()
		select {
		case <-done:
		case <-time.After(testWaitTimeout):
			require.FailNow(t, "run must stop once nothing is pending")
		}
		keys, _ := rec.made()
		assert.Equal(t, [][]string{{"a"}, {"a"}}, keys, "run should refresh again a key a refresh left unsettled")
	}) {
		t.FailNow()
	}
	t.Run("nothing pending", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			rec := new(refreshRecorder)
			r := &wsRefresher{running: true, pending: map[string]int{}}
			start := time.Now()
			r.run(t.Context(), rec.refresh, time.Hour)
			keys, _ := rec.made()
			assert.Empty(t, keys, "run should refresh nothing with nothing pending")
			assert.Zero(t, time.Since(start), "run should return at once with nothing pending")
			assert.False(t, r.running, "run should record that it has stopped")
		})
	})
	t.Run("the pending keys refreshed once each, in order", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			rec := new(refreshRecorder)
			r := &wsRefresher{running: true, pending: map[string]int{"f": 0, "c": 0, "a": 0, "e": 0, "b": 0, "d": 0}}
			start := time.Now()
			r.run(context.WithValue(t.Context(), refreshTestKey{}, "run"), rec.refresh, time.Second)
			keys, times := rec.made()
			assert.Equal(t, [][]string{{"a", "b", "c", "d", "e", "f"}}, keys, "run should refresh each pending key once, in order")
			assert.Equal(t, []time.Time{start}, times, "run should refresh at once")
			require.Len(t, rec.contexts, 1, "run must refresh once")
			assert.Equal(t, "run", rec.contexts[0].Value(refreshTestKey{}), "run should refresh with its context")
			assert.Equal(t, time.Second, time.Since(start), "run should wait an interval after a refresh before stopping with nothing pending")
			assert.False(t, r.running, "run should record that it has stopped")
			assert.Empty(t, r.pending, "run should leave nothing pending")
			assert.Nil(t, r.settled, "run should record no settled key without a retention")
		})
	})
	for _, tc := range []struct {
		name      string
		refreshes int
	}{
		{"the refresher's lock released while refreshing", 1},
		{"the refresher's lock released while refreshing again", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := &wsRefresher{running: true, pending: map[string]int{"a": 0}}
				var free []bool
				r.run(t.Context(), func(_ context.Context, keys []string) []string {
					free = append(free, lockFree(r))
					if len(free) < tc.refreshes {
						return keys
					}
					return nil
				}, time.Second)
				assert.Equal(t, slices.Repeat([]bool{true}, tc.refreshes), free, "run should release the refresher's lock while it refreshes, as a refresh call made meanwhile takes it")
			})
		})
	}
	t.Run("the interval run is given waited", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			r := &wsRefresher{interval: time.Minute, running: true, settledRetention: time.Second, pending: map[string]int{"a": 0}}
			start := time.Now()
			r.run(t.Context(), new(refreshRecorder).refresh, time.Second)
			assert.Equal(t, time.Second, time.Since(start), "run should wait the interval it is given")
			assert.Equal(t, map[string]time.Time{"a": start}, r.settled, "run should record a key settled for a retention no longer than the interval")
		})
	})
	t.Run("a slow refresh", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			// A bubble's clock starts on a whole second, which would hide a time cut to one
			time.Sleep(123456789 * time.Nanosecond)
			r := &wsRefresher{running: true, settledRetention: time.Minute, pending: map[string]int{"a": 0}}
			start := time.Now()
			r.run(t.Context(), func(context.Context, []string) []string {
				time.Sleep(2 * time.Second)
				return nil
			}, time.Second)
			assert.Equal(t, map[string]time.Time{"a": start.Add(2 * time.Second)}, r.settled, "run should record a key settled when its refresh returns")
			assert.Equal(t, 3*time.Second, time.Since(start), "run should wait a whole interval after a refresh returns")
		})
	})
	for _, tc := range []struct {
		name      string
		attempts  int
		active    func() bool
		retention time.Duration
		exp       int
	}{
		{name: "an unsettled key refreshed wsRefreshAttempts times", exp: wsRefreshAttempts},
		{name: "an unsettled key's earlier refreshes counted", attempts: 3, exp: wsRefreshAttempts - 3},
		{name: "an unsettled key refreshed while the websocket is active", active: func() bool { return true }, exp: wsRefreshAttempts},
		{name: "an unsettled key refreshed once after the websocket has disconnected", active: func() bool { return false }, exp: 1},
		{name: "an unsettled key refreshed once after the websocket has disconnected, with a retention", active: func() bool { return false }, retention: time.Minute, exp: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				// Settles nothing, as REST lagging the websocket would, until a run has refreshed twice as often as it may,
				// so that a run that would never stop ends
				rec := &refreshRecorder{unsettle: func(n int, keys []string) []string {
					if n < 2*wsRefreshAttempts {
						return keys
					}
					return nil
				}}
				r := &wsRefresher{running: true, pending: map[string]int{"a": tc.attempts}, active: tc.active, settledRetention: tc.retention}
				start := time.Now()
				r.run(context.WithValue(t.Context(), refreshTestKey{}, "run"), rec.refresh, time.Second)
				expTimes := make([]time.Time, tc.exp)
				for i := range expTimes {
					expTimes[i] = start.Add(time.Duration(i) * time.Second)
				}
				keys, times := rec.made()
				assert.Equal(t, slices.Repeat([][]string{{"a"}}, tc.exp), keys, "run should refresh an unsettled key until it has had its attempts, or the websocket has disconnected")
				assert.Equal(t, expTimes, times, "run should refresh an interval apart")
				for i, ctx := range rec.contexts {
					assert.Equalf(t, "run", ctx.Value(refreshTestKey{}), "run should make refresh %d with its context", i+1)
				}
				assert.Equal(t, time.Duration(tc.exp)*time.Second, time.Since(start), "run should stop an interval after its last refresh")
				assert.False(t, r.running, "run should record that it has stopped")
				assert.Empty(t, r.pending, "run should leave nothing pending once it stops")
			})
		})
	}
	t.Run("the websocket disconnecting during a refresh", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			connected := true
			r := &wsRefresher{running: true, pending: map[string]int{"a": 0}, active: func() bool { return connected }}
			rec := &refreshRecorder{unsettle: func(n int, keys []string) []string {
				connected = false
				if n < 2*wsRefreshAttempts {
					return keys
				}
				return nil
			}}
			r.run(t.Context(), rec.refresh, time.Second)
			keys, _ := rec.made()
			assert.Equal(t, [][]string{{"a"}}, keys, "run should stop refreshing once the websocket disconnects during a refresh")
		})
	})
	t.Run("the websocket disconnecting between refreshes", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			r := &wsRefresher{running: true, pending: map[string]int{"a": 0}, active: func() bool { return time.Since(start) < time.Second/2 }}
			rec := &refreshRecorder{unsettle: func(n int, keys []string) []string {
				if n < 2*wsRefreshAttempts {
					return keys
				}
				return nil
			}}
			r.run(t.Context(), rec.refresh, time.Second)
			keys, _ := rec.made()
			assert.Equal(t, [][]string{{"a"}}, keys, "run should stop refreshing once the websocket disconnects while it waits to refresh again")
		})
	})
	t.Run("the keys settled within the retention kept when the websocket disconnects with a key unsettled", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			settledAt := time.Now().Add(-time.Second)
			r := &wsRefresher{running: true, settledRetention: time.Minute, pending: map[string]int{"a": 0}, settled: map[string]time.Time{"b": settledAt}, active: func() bool { return false }}
			rec := &refreshRecorder{unsettle: func(_ int, keys []string) []string { return keys }}
			r.run(t.Context(), rec.refresh, time.Second)
			keys, _ := rec.made()
			assert.Equal(t, [][]string{{"a"}}, keys, "run should stop refreshing once the websocket has disconnected")
			assert.Empty(t, r.pending, "run should leave nothing pending once it stops")
			assert.Equal(t, map[string]time.Time{"b": settledAt}, r.settled, "run should keep the keys settled within the retention when the websocket disconnects with a key unsettled")
		})
	})
	t.Run("every key a refresh leaves unsettled refreshed again", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			rec := &refreshRecorder{unsettle: func(n int, keys []string) []string {
				if n == 1 {
					return keys
				}
				return nil
			}}
			r := &wsRefresher{running: true, settledRetention: time.Hour, pending: map[string]int{"a": 0, "b": 0}}
			r.run(t.Context(), rec.refresh, time.Second)
			keys, _ := rec.made()
			assert.Equal(t, [][]string{{"a", "b"}, {"a", "b"}}, keys, "run should refresh again every key a refresh left unsettled")
		})
	})
	t.Run("each key refreshed for its own attempts", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			rec := &refreshRecorder{unsettle: func(n int, keys []string) []string {
				if n < 2*wsRefreshAttempts {
					return keys
				}
				return nil
			}}
			r := &wsRefresher{running: true, pending: map[string]int{"new": 0, "old": wsRefreshAttempts - 1, "other": 0}}
			r.run(t.Context(), rec.refresh, time.Second)
			keys, _ := rec.made()
			assert.Equal(t, append([][]string{{"new", "old", "other"}}, slices.Repeat([][]string{{"new", "other"}}, wsRefreshAttempts-1)...), keys, "run should refresh each unsettled key until it has had its own attempts")
		})
	})
	t.Run("settled keys recorded for the retention", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			rec := &refreshRecorder{unsettle: func(n int, _ []string) []string {
				if n == 1 {
					return []string{"b"}
				}
				return nil
			}}
			r := &wsRefresher{running: true, settledRetention: time.Hour, pending: map[string]int{"a": 0, "b": 0}}
			start := time.Now()
			r.run(t.Context(), rec.refresh, time.Second)
			keys, _ := rec.made()
			assert.Equal(t, [][]string{{"a", "b"}, {"b"}}, keys, "run should refresh again the key a refresh left unsettled alone")
			assert.Equal(t, map[string]time.Time{"a": start, "b": start.Add(time.Second)}, r.settled, "run should record when each key was settled")
		})
	})
	t.Run("the keys a refresh leaves unsettled refreshed again wherever they fall in it", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			rec := &refreshRecorder{unsettle: func(n int, _ []string) []string {
				if n == 1 {
					return []string{"a", "c"}
				}
				return nil
			}}
			r := &wsRefresher{running: true, pending: map[string]int{"a": 0, "b": 0, "c": 0}}
			r.run(t.Context(), rec.refresh, time.Second)
			keys, _ := rec.made()
			assert.Equal(t, [][]string{{"a", "b", "c"}, {"a", "c"}}, keys, "run should refresh again the keys a refresh left unsettled, and no other")
		})
	})
	t.Run("a key whose attempts ran out not recorded settled", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			rec := &refreshRecorder{unsettle: func(_ int, keys []string) []string { return keys }}
			r := &wsRefresher{running: true, settledRetention: time.Hour, pending: map[string]int{"a": wsRefreshAttempts - 1}}
			r.run(t.Context(), rec.refresh, time.Second)
			keys, _ := rec.made()
			assert.Equal(t, [][]string{{"a"}}, keys, "run should refresh a key on its last attempt once")
			assert.Empty(t, r.settled, "run should not record as settled a key whose attempts ran out unsettled, so a later report reads it again")
		})
	})
	for _, tc := range []struct {
		name      string
		retention time.Duration
		exp       [][]string
	}{
		{"a key asked for again while being settled has its answer within a retention", time.Hour, [][]string{{"a"}}},
		{"a key asked for again while being settled has its answer within a retention shorter than the interval", time.Millisecond, [][]string{{"a"}}},
		{"a key asked for again while being settled refreshed again without a retention", 0, [][]string{{"a"}, {"a"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := &wsRefresher{running: true, settledRetention: tc.retention, pending: map[string]int{"a": 0}}
				rec := &refreshRecorder{unsettle: func(n int, keys []string) []string {
					if n == 1 {
						askAgain(t, r, keys...)
					}
					return nil
				}}
				r.run(t.Context(), rec.refresh, time.Second)
				keys, _ := rec.made()
				assert.Equal(t, tc.exp, keys, "run should refresh a key asked for again while it was being settled only without a retention")
				assert.Empty(t, r.pending, "run should leave nothing pending")
			})
		})
	}
	for _, tc := range []struct {
		name     string
		attempts int
	}{
		{"a key asked for again while left unsettled keeps its fresh attempts", 3},
		{"a key asked for again while left unsettled on its last attempt keeps its fresh attempts", wsRefreshAttempts - 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := &wsRefresher{running: true, pending: map[string]int{"a": tc.attempts}}
				rec := &refreshRecorder{unsettle: func(n int, keys []string) []string {
					if n == 1 {
						askAgain(t, r, keys...)
					}
					if n < 2*wsRefreshAttempts {
						return keys
					}
					return nil
				}}
				r.run(t.Context(), rec.refresh, time.Second)
				keys, _ := rec.made()
				assert.Equal(t, slices.Repeat([][]string{{"a"}}, 1+wsRefreshAttempts), keys, "run should give a key asked for again while it was being refreshed its attempts afresh")
			})
		})
	}
}

func TestAccountRefreshersRefresh(t *testing.T) {
	t.Parallel()
	first, second := &accounts.Credentials{Key: "key", Secret: "first"}, &accounts.Credentials{Key: "key", Secret: "second"}
	// refreshed has a refresher's refreshes record the secret each is signed with and its keys
	refreshed := func(got map[string][]string, mu *sync.Mutex, unsettled int) func(context.Context, []string) []string {
		return func(ctx context.Context, keys []string) []string {
			mu.Lock()
			defer mu.Unlock()
			store, ok := ctx.Value(accounts.ContextCredentialsFlag).(*accounts.ContextCredentialsStore)
			if !assert.True(t, ok, "a refresh should be given its account's credentials") {
				return nil
			}
			secret := store.Get().Secret
			got[secret] = append(got[secret], strings.Join(keys, ","))
			if len(got[secret]) <= unsettled {
				return keys
			}
			return nil
		}
	}

	t.Run("each account's keys refreshed with its credentials", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var mu sync.Mutex
			got := make(map[string][]string)
			r := &accountRefreshers{interval: time.Second}
			// A context's own credentials, such as those the first message or request came with, give way to the account's
			ctx := accounts.DeployCredentialsToContext(t.Context(), second)
			r.refresh(ctx, first, refreshed(got, &mu, 1), "a")
			r.refresh(ctx, second, refreshed(got, &mu, 1), "b")
			synctest.Wait()
			// Asked for between an account's refreshes, a key waits for the next one with the key still unsettled
			r.refresh(ctx, first, refreshed(got, &mu, 1), "c")
			time.Sleep(3 * time.Second)
			synctest.Wait()
			mu.Lock()
			defer mu.Unlock()
			assert.Equal(t, map[string][]string{"first": {"a", "a,c"}, "second": {"b", "b"}}, got, "refresh should refresh each account's keys apart, with its credentials")
		})
	})

	t.Run("accounts' refreshers sharing the settings", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var mu sync.Mutex
			got := make(map[string][]string)
			r := &accountRefreshers{interval: time.Second, settledRetention: time.Minute, active: func() bool { return false }}
			// While the websocket is not active an unsettled key is not refreshed again, and a settled one is remembered
			r.refresh(t.Context(), first, refreshed(got, &mu, 1), "a")
			r.refresh(t.Context(), second, refreshed(got, &mu, 0), "b")
			time.Sleep(time.Minute - time.Second)
			r.refresh(t.Context(), second, refreshed(got, &mu, 0), "b")
			time.Sleep(3 * time.Second)
			synctest.Wait()
			mu.Lock()
			defer mu.Unlock()
			assert.Equal(t, map[string][]string{"first": {"a"}, "second": {"b"}}, got, "refresh should give each account's refresher the interval, retention and activity")
		})
	})
}

func TestRefresherWiring(t *testing.T) { //nolint:tparallel // the cases call into ex, which the checks after them read too
	t.Parallel()
	ex := newTestExchange(t)
	// Serial, as the cases call into ex, whose refreshers the checks after the loop read too
	for name, active := range map[string]func() bool{"spot balances": ex.spotBalances.active, "spot orders": ex.spotOrders.active} {
		t.Run(name, func(t *testing.T) {
			require.NotNilf(t, active, "the %s refresher must follow the websocket's connection", name)
			assert.Equalf(t, ex.websocketActive(), active(), "the %s refresher should report the websocket's connection", name)
		})
	}
	assert.Equal(t, spotOrderReadRetention, ex.spotOrders.settledRetention, "the spot orders refresher should read a finished order once")
	assert.Zero(t, ex.spotBalances.settledRetention, "the spot balances refresher should refresh whenever asked")
}

func TestSaveSpotBalances(t *testing.T) {
	t.Parallel()
	ex := newHTTPTestExchange(t, func(http.ResponseWriter, *http.Request) {
		assert.Fail(t, "saveSpotBalances should make no request")
	})
	balances := func(total float64) accounts.SubAccounts {
		return accounts.SubAccounts{{AssetType: asset.Spot, Balances: accounts.CurrencyBalances{currency.USD: {Total: total, Free: total}}}}
	}
	require.NoError(t, ex.saveSpotBalances(t.Context(), 2, balances(100)), "saveSpotBalances must not error")
	// A read requested before the stored one finished after it, so it is older and is not stored
	require.NoError(t, ex.saveSpotBalances(t.Context(), 1, balances(50)), "saveSpotBalances must not error for an older read")
	b, err := ex.Accounts.GetBalance("", ex.GetDefaultCredentials(), asset.Spot, currency.USD)
	require.NoError(t, err, "GetBalance must not error")
	assert.Equal(t, 100.0, b.Total, "saveSpotBalances should not store a read requested before the stored one")
	require.NoError(t, ex.saveSpotBalances(t.Context(), 3, balances(75)), "saveSpotBalances must not error for a newer read")
	b, err = ex.Accounts.GetBalance("", ex.GetDefaultCredentials(), asset.Spot, currency.USD)
	require.NoError(t, err, "GetBalance must not error")
	assert.Equal(t, 75.0, b.Total, "saveSpotBalances should store a read requested after the stored one")

	unsupported := accounts.SubAccounts{{AssetType: asset.Empty, Balances: accounts.CurrencyBalances{currency.USD: {Total: 25, Free: 25}}}}
	assert.ErrorIs(t, ex.saveSpotBalances(t.Context(), 5, unsupported), asset.ErrNotSupported, "saveSpotBalances should return the error saving the read")
	require.NoError(t, ex.saveSpotBalances(t.Context(), 4, balances(60)), "saveSpotBalances must not error for a read requested before one it could not save")
	b, err = ex.Accounts.GetBalance("", ex.GetDefaultCredentials(), asset.Spot, currency.USD)
	require.NoError(t, err, "GetBalance must not error")
	assert.Equal(t, 60.0, b.Total, "saveSpotBalances should not count a read it could not save as stored")
	require.NoError(t, ex.saveSpotBalances(t.Context(), 4, balances(65)), "saveSpotBalances must not error for a read numbered as the stored one")
	b, err = ex.Accounts.GetBalance("", ex.GetDefaultCredentials(), asset.Spot, currency.USD)
	require.NoError(t, err, "GetBalance must not error")
	assert.Equal(t, 65.0, b.Total, "saveSpotBalances should store a read numbered as the stored one")

	t.Run("an older read after another account's", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		useTestCredentials(ex)
		other := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "other-key", Secret: testSecret})
		require.NoError(t, ex.saveSpotBalances(t.Context(), 2, balances(100)), "saveSpotBalances must not error")
		require.NoError(t, ex.saveSpotBalances(other, 3, balances(10)), "saveSpotBalances must not error for another account")
		require.NoError(t, ex.saveSpotBalances(t.Context(), 1, balances(50)), "saveSpotBalances must not error for an older read")
		b, err := ex.Accounts.GetBalance("", ex.GetDefaultCredentials(), asset.Spot, currency.USD)
		require.NoError(t, err, "GetBalance must not error")
		assert.Equal(t, 100.0, b.Total, "saveSpotBalances should not store a read older than the account's stored one, whichever account was stored last")
	})

	noCreds := newTestExchange(t)
	noCreds.SkipAuthCheck = false
	sharedtestvalues.SetTestCredentials(noCreds, &accounts.Credentials{})
	assert.ErrorIs(t, noCreds.saveSpotBalances(t.Context(), 1, balances(100)), exchange.ErrCredentialsAreEmpty, "saveSpotBalances should reject missing credentials")
}

func TestRefreshSpotBalances(t *testing.T) {
	t.Parallel()

	t.Run("failed reads retried while the websocket is connected", func(t *testing.T) {
		t.Parallel()
		var mu sync.Mutex
		reads := 0
		ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "/0/private/BalanceEx", r.URL.Path, "only the extended balances should be read")
			mu.Lock()
			reads++
			mu.Unlock()
			_, err := w.Write([]byte(`{"error":["EService:Unavailable"]}`))
			assert.NoError(t, err, "Write should not error")
		})
		seedTestAssetNames(ex)
		ex.spotBalances.interval = time.Millisecond
		useConnectedRefreshers(ex)
		readCount := func() int {
			mu.Lock()
			defer mu.Unlock()
			return reads
		}
		require.NoError(t, ex.wsProcessBalances(t.Context(), &wsChannelMessage{Type: wsTypeSnapshot, Data: json.RawMessage(`[]`)}), "wsProcessBalances must not error")
		assert.Eventually(t, func() bool { return readCount() == wsRefreshAttempts }, testWaitTimeout, time.Millisecond, "a failing refresh should be retried until it has had its attempts")
		assert.Never(t, func() bool { return readCount() > wsRefreshAttempts }, 50*time.Millisecond, time.Millisecond, "a failing refresh should stop after its attempts")
		require.Eventually(t, func() bool {
			ex.spotBalances.mu.Lock()
			defer ex.spotBalances.mu.Unlock()
			return !ex.spotBalances.running
		}, testWaitTimeout, time.Millisecond, "the refresher must stop once the refresh has had its attempts")

		// The exchange's own websocket is not connected, so a failed refresh is not made again
		ex.spotBalances.mu.Lock()
		ex.spotBalances.active = ex.websocketActive
		ex.spotBalances.mu.Unlock()
		require.NoError(t, ex.wsProcessBalances(t.Context(), &wsChannelMessage{Type: wsTypeSnapshot, Data: json.RawMessage(`[]`)}), "wsProcessBalances must not error")
		assert.Eventually(t, func() bool { return readCount() == wsRefreshAttempts+1 }, testWaitTimeout, time.Millisecond, "a balances message should start a refresh")
		assert.Never(t, func() bool { return readCount() > wsRefreshAttempts+1 }, 50*time.Millisecond, time.Millisecond, "a refresh should not be made again once the websocket has disconnected")
	})

	t.Run("ledger update read twice and a snapshot once", func(t *testing.T) {
		t.Parallel()
		server := &spotBalancesServer{
			// REST answers the read made at once with the balance from before the withdrawal the ledger update reports
			replies: []string{`{"error":[],"result":{"XXBT":{"balance":"1.2","hold_trade":"0"}}}`},
			reply:   `{"error":[],"result":{"XXBT":{"balance":"1","hold_trade":"0"}}}`,
		}
		ex := newHTTPTestExchange(t, server.handle(t))
		seedTestAssetNames(ex)
		ex.spotBalances.interval = time.Millisecond
		useConnectedRefreshers(ex)
		require.NoError(t, ex.wsProcessBalances(t.Context(), spotLedgerWithdrawal), "wsProcessBalances must not error")
		assertStoredSpotBalances(t, ex, accounts.CurrencyBalances{
			currency.XBT: {Currency: currency.XBT, Total: 1, Free: 1, AvailableWithoutBorrow: 1},
		}, "a refresh after a ledger update should read the balances once more, as REST can lag the update")
		assert.Never(t, func() bool { return server.readCount() > 2 }, 100*time.Millisecond, time.Millisecond, "a ledger update should cost two reads")

		// A snapshot is the balances as they are, so its refresh reads them once
		snapshot := &wsChannelMessage{Type: wsTypeSnapshot, Data: json.RawMessage(`[]`)}
		require.NoError(t, ex.wsProcessBalances(t.Context(), snapshot), "wsProcessBalances must not error")
		assert.Eventually(t, func() bool { return server.readCount() == 3 }, testWaitTimeout, time.Millisecond, "a snapshot should start a refresh")
		assert.Never(t, func() bool { return server.readCount() > 3 }, 100*time.Millisecond, time.Millisecond, "a snapshot should cost one read")
	})

	t.Run("failed read not counted as confirming a ledger update", func(t *testing.T) {
		t.Parallel()
		server := &spotBalancesServer{
			// The read made at once fails, and the read retrying it answers with the balance from before the withdrawal
			replies: []string{`{"error":["EService:Unavailable"]}`, `{"error":[],"result":{"XXBT":{"balance":"1.2","hold_trade":"0"}}}`},
			reply:   `{"error":[],"result":{"XXBT":{"balance":"1","hold_trade":"0"}}}`,
		}
		ex := newHTTPTestExchange(t, server.handle(t))
		seedTestAssetNames(ex)
		ex.spotBalances.interval = time.Millisecond
		useConnectedRefreshers(ex)
		require.NoError(t, ex.wsProcessBalances(t.Context(), spotLedgerWithdrawal), "wsProcessBalances must not error")
		assertStoredSpotBalances(t, ex, accounts.CurrencyBalances{
			currency.XBT: {Currency: currency.XBT, Total: 1, Free: 1, AvailableWithoutBorrow: 1},
		}, "a failed read should not stand in for the read confirming a ledger update")
		assert.Never(t, func() bool { return server.readCount() > 3 }, 50*time.Millisecond, time.Millisecond, "a ledger update should cost its failed read and two reads")
	})

	t.Run("read in flight not counted as confirming a ledger update", func(t *testing.T) {
		t.Parallel()
		server := &spotBalancesServer{
			// The read in flight when the ledger update arrives, and the read after it, answer with the balance from
			// before the withdrawal
			replies: []string{`{"error":[],"result":{"XXBT":{"balance":"1.2","hold_trade":"0"}}}`, `{"error":[],"result":{"XXBT":{"balance":"1.2","hold_trade":"0"}}}`},
			reply:   `{"error":[],"result":{"XXBT":{"balance":"1","hold_trade":"0"}}}`,
		}
		firstRead, resume := make(chan struct{}), make(chan struct{})
		var requests atomic.Int32
		handle := server.handle(t)
		ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			if requests.Add(1) == 1 {
				close(firstRead)
				<-resume
			}
			handle(w, r)
		})
		var resumeOnce sync.Once
		resumeReads := func() { resumeOnce.Do(func() { close(resume) }) }
		// Cleanups run last first, so a held read is let go before the server closes
		t.Cleanup(resumeReads)
		seedTestAssetNames(ex)
		ex.spotBalances.interval = time.Millisecond
		useConnectedRefreshers(ex)
		require.NoError(t, ex.wsProcessBalances(t.Context(), &wsChannelMessage{Type: wsTypeSnapshot, Data: json.RawMessage(`[]`)}), "wsProcessBalances must not error")
		select {
		case <-firstRead:
		case <-time.After(testWaitTimeout):
			require.FailNow(t, "a snapshot must start a refresh")
		}
		require.NoError(t, ex.wsProcessBalances(t.Context(), spotLedgerWithdrawal), "wsProcessBalances must not error")
		resumeReads()
		assertStoredSpotBalances(t, ex, accounts.CurrencyBalances{
			currency.XBT: {Currency: currency.XBT, Total: 1, Free: 1, AvailableWithoutBorrow: 1},
		}, "a read started before a ledger update should not stand in for the reads after it")
		assert.Never(t, func() bool { return server.readCount() > 3 }, 50*time.Millisecond, time.Millisecond, "a ledger update during a read should cost two reads after it")
	})
}

func TestWebsocketActive(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	assert.False(t, ex.websocketActive(), "websocketActive should report a websocket not connected inactive")
	refuse := connectHeldWebsocket(t, ex)
	// The manager is connecting until its last connection connects, while the connections before it stream messages
	assert.True(t, ex.websocketActive(), "websocketActive should report a websocket still connecting active")
	refuse()
	assert.False(t, ex.websocketActive(), "websocketActive should report a websocket that failed to connect inactive")

	connected := newTestExchange(t)
	seedTestAssetNames(connected)
	connectTestWebsocket(t, connected, wsPublicConnection, func(testing.TB, []byte, *gws.Conn) error { return nil })
	assert.True(t, connected.websocketActive(), "websocketActive should report a connected websocket active")
	require.NoError(t, connected.Websocket.Shutdown(), "Shutdown must not error")
	assert.False(t, connected.websocketActive(), "websocketActive should report a websocket shut down inactive")
}

// finishedSpotOrdersServer serves Query Orders Info's replies, one for each read a test expects, recording the orders
// each read asks for
type finishedSpotOrdersServer struct {
	mu      sync.Mutex
	replies []string
	reads   [][]string
	// hold, when set, holds every reply until it is closed, each read being recorded first
	hold chan struct{}
	// assetPairs are Asset Pairs' replies, one for each request, which hold leaves alone
	assetPairs []string
}

func (s *finishedSpotOrdersServer) handle(t *testing.T) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		if r.URL.Path == "/0/public/AssetPairs" && len(s.assetPairs) != 0 {
			_, _ = w.Write([]byte(s.assetPairs[0]))
			s.assetPairs = s.assetPairs[1:]
			s.mu.Unlock()
			return
		}
		s.mu.Unlock()
		if !assert.Equal(t, "/0/private/QueryOrders", r.URL.Path, "only orders should be read") {
			http.Error(w, "unexpected request", http.StatusNotFound)
			return
		}
		var body struct {
			OrderIDs string `json:"txid"`
		}
		assert.NoError(t, json.Unmarshal([]byte(tradingRequestBody(t, r)), &body), "Unmarshal should not error")
		s.mu.Lock()
		s.reads = append(s.reads, strings.Split(body.OrderIDs, ","))
		reply := permissionDeniedReply
		if assert.NotEmpty(t, s.replies, "orders should be read no more often than the test expects") {
			reply, s.replies = s.replies[0], s.replies[1:]
		}
		s.mu.Unlock()
		if s.hold != nil {
			select {
			case <-s.hold:
			case <-r.Context().Done():
				return
			}
		}
		_, err := w.Write([]byte(reply))
		assert.NoError(t, err, "Write should not error")
	}
}

func (s *finishedSpotOrdersServer) readOrders() [][]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.reads)
}

// allReads waits until ex has no order left to read, and returns the orders each read asked for
func (s *finishedSpotOrdersServer) allReads(t *testing.T, ex *Exchange) [][]string {
	t.Helper()
	require.Eventually(t, func() bool { return !readingSpotOrders(ex) }, testWaitTimeout, time.Millisecond, "the reads of the orders must end")
	return s.readOrders()
}

// finishedSpotOrderID is the order the finished spot order tests read
const finishedSpotOrderID = "OK4GJX-KSTLS-7DZZO5"

// permissionDeniedReply ends a read, as GCT does not repeat one that the API key may not make
const permissionDeniedReply = `{"error":["EGeneral:Permission denied"]}`

// queryOrdersReply returns Query Orders Info's reply for finishedSpotOrderID, an order of 10 XBT/USD bought at 26599.9,
// with its status, executed volume and fee. Kraken gives a close time only for an order that has finished, and an
// average price of 0 for an order of which nothing executed
func queryOrdersReply(t *testing.T, status string, executed, fee float64) string {
	t.Helper()
	averagePrice := "26599.9"
	if executed == 0 {
		averagePrice = "0"
	}
	info := map[string]any{
		"status": status, "opentm": 1695378785.7, "vol": "10", "vol_exec": fmt.Sprint(executed), "cost": fmt.Sprint(executed * 26599.9),
		"fee": fmt.Sprint(fee), "price": averagePrice, "descr": map[string]any{"pair": "XBTUSD", "type": "buy", "ordertype": "limit", "price": "26599.9"},
	}
	if status == "closed" || status == "canceled" || status == "expired" {
		info["closetm"] = 1695378786.7
	}
	b, err := json.Marshal(map[string]any{"error": []string{}, "result": map[string]any{finishedSpotOrderID: info}})
	require.NoError(t, err, "Marshal must not error")
	return string(b)
}

// finishedOrdersReply returns Query Orders Info's reply holding orders, each given as its ID and Kraken's JSON for it
func finishedOrdersReply(orders ...[2]string) string {
	entries := make([]string, len(orders))
	for i, o := range orders {
		entries[i] = fmt.Sprintf("%q:%s", o[0], o[1])
	}
	return `{"error":[],"result":{` + strings.Join(entries, ",") + `}}`
}

// recordedSpotOrders returns the spot orders testdata/http.json records in Query Orders Info and Get Closed Orders
// replies, by order ID, each as Kraken sent it
func recordedSpotOrders(t *testing.T) map[string]json.RawMessage {
	t.Helper()
	m, err := recordings()
	require.NoError(t, err, "testdata/http.json must load")
	orders := make(map[string]json.RawMessage)
	for _, path := range []string{"/0/private/QueryOrders", "/0/private/ClosedOrders"} {
		for _, r := range m.Routes[path][http.MethodPost] {
			var reply struct {
				Result map[string]json.RawMessage `json:"result"`
			}
			require.NoErrorf(t, json.Unmarshal(r.Data, &reply), "the reply recorded for %s must decode", path)
			result := reply.Result
			if closed, ok := result["closed"]; ok {
				result = nil
				require.NoErrorf(t, json.Unmarshal(closed, &result), "the closed orders recorded for %s must decode", path)
			}
			for id, info := range result {
				if _, ok := orders[id]; !ok {
					orders[id] = info
				}
			}
		}
	}
	return orders
}

func TestFinishSpotOrder(t *testing.T) {
	t.Parallel()
	const orderID = finishedSpotOrderID
	server := &finishedSpotOrdersServer{replies: []string{
		// REST can still report the order open after the websocket reported it filled
		queryOrdersReply(t, "open", 6, 0.2),
		queryOrdersReply(t, "closed", 10, 0.6916),
	}, hold: make(chan struct{})}
	ex := newHTTPTestExchange(t, server.handle(t))
	// The reads are held until the updates the executions relay are checked, as the read starts as soon as they are
	// processed. Cleanups run last first, so a held read is let go before the server closes
	release := sync.OnceFunc(func() { close(server.hold) })
	t.Cleanup(release)
	seedTestAssetNames(ex)
	ex.spotOrders.interval = time.Millisecond
	useConnectedRefreshers(ex)

	// The order as the order store holds it once placed, which merges each update relayed for it
	stored := &order.Detail{Exchange: ex.Name, AssetType: asset.Spot, OrderID: orderID, Pair: spotTestPair, Side: order.Buy, Type: order.Limit, Status: order.New, Amount: 10, Price: 26599.9}
	var read *order.Detail
	merge := func() {
		for _, payload := range relayed(ex) {
			if d, ok := payload.(*order.Detail); ok {
				require.NoError(t, stored.UpdateOrderFromDetail(d), "UpdateOrderFromDetail must not error")
				if d.Fee != 0 {
					read = d
				}
			}
		}
	}
	// The last fill reports the order filled, and the filled event reports it again
	msg := &wsChannelMessage{Data: json.RawMessage(`[{"order_id":"` + orderID + `","exec_id":"TGBB7L-HT5LX-J3BZ4A","exec_type":"trade","trade_id":62887576,"symbol":"BTC/USD","side":"buy","last_qty":6,"last_price":26599.9,"liquidity_ind":"t","cost":159599.4,"order_type":"limit","timestamp":"2023-09-22T10:33:05.709993Z","order_status":"filled","cum_qty":10,"cum_cost":265999,"avg_price":26599.9,"fees":[{"asset":"USD","qty":0.4916}]},` +
		`{"order_id":"` + orderID + `","exec_type":"filled","order_status":"filled","cum_qty":10,"timestamp":"2023-09-22T10:33:05.709994Z"}]`)}
	require.NoError(t, ex.wsProcessExecutions(t.Context(), msg), "wsProcessExecutions must not error")
	merge()
	assert.Zero(t, stored.Fee, "a trade event should leave the fee to the read when an earlier fill was not reported")
	release()
	assert.Eventually(t, func() bool { return len(server.readOrders()) == 2 }, testWaitTimeout, time.Millisecond, "the order should be read again while REST reports it open")
	assert.Eventually(t, func() bool {
		merge()
		return stored.Fee != 0
	}, testWaitTimeout, time.Millisecond, "the read should relay the order's fee")
	assert.Equal(t, [][]string{{orderID}, {orderID}}, server.allReads(t, ex), "an order reported finished twice should be read once, and again only while REST reports it open")
	assert.Equal(t, order.Filled, stored.Status, "the order should be stored filled")
	assert.Equal(t, 0.6916, stored.Fee, "the order should be stored with the fee Kraken reports for the whole order")
	assert.Equal(t, 10.0, stored.ExecutedAmount, "the order should be stored filled in full")
	require.NotNil(t, read, "the read must relay the order")
	assert.Equal(t, currency.USD, read.FeeAsset, "the read should relay the quote currency as the order's fee currency")

	t.Run("finished after a fill by a report leaving out what filled", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name, event, status string
		}{
			{"cancellation", "canceled", "canceled"},
			{"expiry", "expired", "expired"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				server := &finishedSpotOrdersServer{replies: []string{queryOrdersReply(t, tc.status, 4, 0.2766)}}
				ex := newHTTPTestExchange(t, server.handle(t))
				seedTestAssetNames(ex)
				ex.spotOrders.interval = time.Millisecond
				useConnectedRefreshers(ex)
				stored := &order.Detail{Exchange: ex.Name, AssetType: asset.Spot, OrderID: orderID, Pair: spotTestPair, Side: order.Buy, Type: order.Limit, Status: order.New, Amount: 10, Price: 26599.9}
				merge := func() {
					for _, payload := range relayed(ex) {
						if d, ok := payload.(*order.Detail); ok {
							require.NoError(t, stored.UpdateOrderFromDetail(d), "UpdateOrderFromDetail must not error")
						}
					}
				}
				msg := &wsChannelMessage{Data: json.RawMessage(`[{"order_id":"` + orderID + `","exec_id":"TGBB7L-HT5LX-J3BZ4A","exec_type":"trade","trade_id":62887576,"symbol":"BTC/USD","side":"buy","last_qty":3,"last_price":26599.9,"liquidity_ind":"t","cost":79799.7,"order_type":"limit","timestamp":"2023-09-22T10:33:05.709993Z","order_status":"partially_filled","cum_qty":4,"cum_cost":106399.6,"avg_price":26599.9,"fees":[{"asset":"USD","qty":0.2074}]},` +
					`{"order_id":"` + orderID + `","exec_type":"` + tc.event + `","order_status":"` + tc.status + `","timestamp":"2023-09-22T10:33:06Z"}]`)}
				require.NoError(t, ex.wsProcessExecutions(t.Context(), msg), "wsProcessExecutions must not error")
				assert.Eventually(t, func() bool {
					merge()
					return stored.Fee != 0
				}, testWaitTimeout, time.Millisecond, "the read should relay the order's fee")
				assert.Equal(t, [][]string{{orderID}}, server.allReads(t, ex), "the order should be read once")
				assert.Equal(t, 0.2766, stored.Fee, "the order should be stored with the fee Kraken reports for the whole order")
				assert.Equal(t, 4.0, stored.ExecutedAmount, "the order should be stored with what of it filled")
			})
		}
	})

	t.Run("read again after a failed read", func(t *testing.T) {
		t.Parallel()
		server := &finishedSpotOrdersServer{replies: []string{`{"error":["EService:Unavailable"]}`, queryOrdersReply(t, "closed", 10, 0.6916)}}
		ex := newHTTPTestExchange(t, server.handle(t))
		seedTestAssetNames(ex)
		ex.spotOrders.interval = time.Millisecond
		useConnectedRefreshers(ex)
		msg := &wsChannelMessage{Data: json.RawMessage(`[{"order_id":"` + orderID + `","exec_type":"filled","order_status":"filled","cum_qty":10,"timestamp":"2023-09-22T10:33:05.709993Z"}]`)}
		require.NoError(t, ex.wsProcessExecutions(t.Context(), msg), "wsProcessExecutions must not error")
		var fee float64
		assert.Eventually(t, func() bool {
			for _, payload := range relayed(ex) {
				if d, ok := payload.(*order.Detail); ok && d.Fee != 0 {
					fee = d.Fee
				}
			}
			return fee != 0
		}, testWaitTimeout, time.Millisecond, "an order whose read failed should be read again")
		assert.Equal(t, 0.6916, fee, "the read made after a failed one should relay the order's fee")
		assert.Len(t, server.allReads(t, ex), 2, "the order should be read once more after a failed read")
	})

	t.Run("read once when reported finished twice", func(t *testing.T) {
		t.Parallel()
		server := &finishedSpotOrdersServer{replies: []string{queryOrdersReply(t, "closed", 10, 0.6916), queryOrdersReply(t, "closed", 10, 0.6916)}}
		ex := newHTTPTestExchange(t, server.handle(t))
		seedTestAssetNames(ex)
		ex.spotOrders.interval = time.Millisecond
		useConnectedRefreshers(ex)
		finished := func(execType string) *wsChannelMessage {
			return &wsChannelMessage{Data: json.RawMessage(`[{"order_id":"` + orderID + `","exec_type":"` + execType + `","order_status":"filled","cum_qty":10,"timestamp":"2023-09-22T10:33:05.709993Z"}]`)}
		}
		require.NoError(t, ex.wsProcessExecutions(t.Context(), finished("trade")), "wsProcessExecutions must not error")
		assert.Len(t, server.allReads(t, ex), 1, "the finished order should be read")
		// The filled event can follow the last fill once the order has already been read
		require.NoError(t, ex.wsProcessExecutions(t.Context(), finished("filled")), "wsProcessExecutions must not error")
		assert.False(t, readingSpotOrders(ex), "an order reported finished again should start no read")
		assert.Len(t, server.readOrders(), 1, "an order reported finished again should not be read again")
	})

	t.Run("read only when finished after fills", func(t *testing.T) {
		t.Parallel()
		server := &finishedSpotOrdersServer{replies: []string{permissionDeniedReply}}
		ex := newHTTPTestExchange(t, server.handle(t))
		seedTestAssetNames(ex)
		ex.spotOrders.interval = time.Millisecond
		useConnectedRefreshers(ex)
		// Serial, as the executions share ex in order and the checks after them count the reads they started together
		for _, tc := range []struct {
			name, execution string
		}{
			{"cancellation without fills", `{"order_id":"OK4GJX-KSTLS-7DZZO5","exec_type":"canceled","order_status":"canceled","cum_qty":0,"timestamp":"2023-09-22T10:33:06Z"}`},
			{"expiry without fills", `{"order_id":"OZJW0T-MIQ3C-5NATAU","exec_type":"expired","order_status":"expired","cum_qty":0,"timestamp":"2023-09-22T10:33:06Z"}`},
			{"partial fill", `{"order_id":"OAIYAU-LGI3M-PFM5VW","exec_type":"trade","order_status":"partially_filled","cum_qty":4,"last_qty":4,"timestamp":"2023-09-22T10:33:06Z"}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				require.NoError(t, ex.wsProcessExecutions(t.Context(), &wsChannelMessage{Data: json.RawMessage(`[` + tc.execution + `]`)}), "wsProcessExecutions must not error")
			})
		}
		ex.spotOrders.mu.Lock()
		assert.Empty(t, ex.spotOrders.accounts, "an order finished without fills, or still open, should not be read")
		ex.spotOrders.mu.Unlock()
		assert.Zero(t, ex.finishedSpotOrders.Len(), "an order finished without fills, or still open, should not be remembered")

		require.NoError(t, ex.wsProcessExecutions(t.Context(), &wsChannelMessage{Data: json.RawMessage(`[{"order_id":"OAIYAU-LGI3M-PFM5VW","exec_type":"canceled","order_status":"canceled","cum_qty":4,"timestamp":"2023-09-22T10:33:07Z"}]`)}), "wsProcessExecutions must not error")
		assert.Equal(t, [][]string{{"OAIYAU-LGI3M-PFM5VW"}}, server.allReads(t, ex), "an order cancelled after fills should be read")
		assert.True(t, ex.finishedSpotOrders.Contains("OAIYAU-LGI3M-PFM5VW"), "an order cancelled after fills should be remembered")
	})

	t.Run("read when a snapshot lists its fills alone", func(t *testing.T) {
		t.Parallel()
		ex := newKeylessTestExchange(t)
		partlyFilled := &WebsocketExecution{OrderID: orderID, ExecutionType: "trade", OrderStatus: "partially_filled"}
		assert.True(t, ex.finishSpotOrder(partlyFilled, true), "an order that a snapshot lists by its fills alone should be read")
		assert.False(t, ex.finishSpotOrder(partlyFilled, false), "an order reported partly filled should not be read otherwise")
		assert.Zero(t, ex.finishedSpotOrders.Len(), "an order reported partly filled should not be remembered")
		filled := &WebsocketExecution{OrderID: orderID, ExecutionType: "trade", OrderStatus: "filled"}
		assert.True(t, ex.finishSpotOrder(filled, true), "an order that a snapshot lists by its fills alone should be read once filled too")
		assert.True(t, ex.finishedSpotOrders.Contains(orderID), "an order reported filled should be remembered")
		assert.False(t, ex.finishSpotOrder(&WebsocketExecution{ExecutionType: "trade", OrderStatus: "filled"}, true), "a fill without an order ID should have nothing read")
		assert.Equal(t, uint64(1), ex.finishedSpotOrders.Len(), "a fill without an order ID should not be remembered")
	})
}

func TestRefreshSpotOrders(t *testing.T) {
	t.Parallel()

	t.Run("two accounts' orders", func(t *testing.T) {
		t.Parallel()
		var mu sync.Mutex
		var reads []string
		held := make(chan struct{})
		ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				OrderIDs string `json:"txid"`
			}
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&body), "Decode should not error")
			mu.Lock()
			reads = append(reads, r.Header.Get("API-Key")+" "+body.OrderIDs)
			mu.Unlock()
			// The first account's read runs while the second account's order is asked for
			select {
			case <-held:
			case <-r.Context().Done():
			}
			_, _ = w.Write([]byte(queryOrdersReply(t, "canceled", 4, 0.2766)))
		})
		release := sync.OnceFunc(func() { close(held) })
		t.Cleanup(release)
		read := func(exp ...string) func() bool {
			return func() bool {
				mu.Lock()
				defer mu.Unlock()
				return slices.Equal(exp, reads)
			}
		}
		seedTestAssetNames(ex)
		ex.spotOrders.interval = time.Millisecond
		ex.refreshSpotOrders(t.Context(), "O1")
		assert.Eventually(t, read("test-key O1"), testWaitTimeout, time.Millisecond, "refreshSpotOrders should read the exchange's own account's order with its key")
		ex.refreshSpotOrders(accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "other-key", Secret: testSecret}), "O2")
		assert.Eventually(t, read("test-key O1", "other-key O2"), testWaitTimeout, time.Millisecond, "refreshSpotOrders should read another account's order with that account's key")
		release()
		require.Eventually(t, func() bool { return !readingSpotOrders(ex) }, testWaitTimeout, time.Millisecond, "the reads of both orders must end")
		assert.True(t, read("test-key O1", "other-key O2")(), "refreshSpotOrders should read each account's order once")
	})

	t.Run("credentials are missing", func(t *testing.T) {
		t.Parallel()
		ex := newKeylessTestExchange(t)
		ex.refreshSpotOrders(t.Context(), "O1")
		assert.Empty(t, ex.spotOrders.accounts, "refreshSpotOrders should ask for no read it cannot sign")
	})

	t.Run("no order to read", func(t *testing.T) {
		t.Parallel()
		ex := newHTTPTestExchange(t, func(http.ResponseWriter, *http.Request) { assert.Fail(t, "no request should be sent") })
		ex.refreshSpotOrders(t.Context())
		assert.Empty(t, ex.spotOrders.accounts, "refreshSpotOrders should hold no refresher for an account without an order to read")
	})

	t.Run("read again when REST leaves the order out", func(t *testing.T) {
		t.Parallel()
		// REST can leave out an order the websocket has just reported
		server := &finishedSpotOrdersServer{replies: []string{`{"error":[],"result":{}}`, queryOrdersReply(t, "closed", 10, 0.6916)}}
		ex := newHTTPTestExchange(t, server.handle(t))
		seedTestAssetNames(ex)
		ex.spotOrders.interval = time.Millisecond
		useConnectedRefreshers(ex)
		ex.refreshSpotOrders(t.Context(), finishedSpotOrderID)
		var fee float64
		assert.Eventually(t, func() bool {
			for _, payload := range relayed(ex) {
				if d, ok := payload.(*order.Detail); ok && d.Fee != 0 {
					fee = d.Fee
				}
			}
			return fee != 0
		}, testWaitTimeout, time.Millisecond, "an order REST left out should be read again")
		assert.Equal(t, 0.6916, fee, "the read made after REST left the order out should relay its fee")
		assert.Len(t, server.allReads(t, ex), 2, "the order should be read once more after REST left it out")
	})

	t.Run("read again when the relay is full", func(t *testing.T) {
		t.Parallel()
		server := &finishedSpotOrdersServer{replies: []string{queryOrdersReply(t, "closed", 10, 0.6916), queryOrdersReply(t, "closed", 10, 0.6916)}}
		// The second read waits until the test has emptied the relay the first read's relay found full
		secondRead, resume := make(chan struct{}), make(chan struct{})
		var requests atomic.Int32
		handle := server.handle(t)
		ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			if requests.Add(1) == 2 {
				close(secondRead)
				<-resume
			}
			handle(w, r)
		})
		resumeReads := sync.OnceFunc(func() { close(resume) })
		// Cleanups run last first, so a held read is let go before the server closes
		t.Cleanup(resumeReads)
		seedTestAssetNames(ex)
		ex.spotOrders.interval = time.Millisecond
		useConnectedRefreshers(ex)
		fillRelay(t, ex)
		ex.refreshSpotOrders(t.Context(), finishedSpotOrderID)
		awaitClosed(t, secondRead, "an order whose relay failed must be read again")
		relayed(ex)
		resumeReads()
		var fee float64
		assert.Eventually(t, func() bool {
			for _, payload := range relayed(ex) {
				if d, ok := payload.(*order.Detail); ok && d.Fee != 0 {
					fee = d.Fee
				}
			}
			return fee != 0
		}, testWaitTimeout, time.Millisecond, "an order whose relay failed should be read and relayed again")
		assert.Equal(t, 0.6916, fee, "the order should be relayed with its fee once the relay has room")
		assert.Len(t, server.allReads(t, ex), 2, "the order should be read once more after its relay failed")
	})

	t.Run("orders finishing during a read share the next request", func(t *testing.T) {
		t.Parallel()
		server := &finishedSpotOrdersServer{replies: []string{queryOrdersReply(t, "closed", 10, 0.6916), permissionDeniedReply}, hold: make(chan struct{})}
		ex := newHTTPTestExchange(t, server.handle(t))
		// Cleanups run last first, so a held read is let go before the server closes
		release := sync.OnceFunc(func() { close(server.hold) })
		t.Cleanup(release)
		seedTestAssetNames(ex)
		ex.spotOrders.interval = time.Millisecond
		useConnectedRefreshers(ex)
		ex.refreshSpotOrders(t.Context(), finishedSpotOrderID)
		// Orders finishing while a read is held wait for the next read
		require.Eventually(t, func() bool { return len(server.readOrders()) == 1 }, testWaitTimeout, time.Millisecond, "the first order must be read")
		ex.refreshSpotOrders(t.Context(), "OZJW0T-MIQ3C-5NATAU")
		ex.refreshSpotOrders(t.Context(), "OAIYAU-LGI3M-PFM5VW")
		release()
		assert.Equal(t, [][]string{{finishedSpotOrderID}, {"OAIYAU-LGI3M-PFM5VW", "OZJW0T-MIQ3C-5NATAU"}}, server.allReads(t, ex), "the orders finished during a read should be read in one request, in order")
	})
}

func TestReadFinishedSpotOrders(t *testing.T) {
	t.Parallel()
	const (
		closedBuy  = `{"status":"closed","opentm":1695378785.7,"closetm":1695378786.7,"vol":"10","vol_exec":"10","cost":"265999","fee":"0.6916","price":"26599.9","descr":{"pair":"XBTUSD","type":"buy","ordertype":"limit","price":"26599.9"}}`
		closedSell = `{"status":"closed","opentm":1695378790.1,"closetm":1695378791.3,"vol":"2","vol_exec":"2","cost":"53220","fee":"0.1384","price":"26610.0","descr":{"pair":"XBTUSD","type":"sell","ordertype":"limit","price":"26610.0"}}`
		openBuy    = `{"status":"open","opentm":1695378785.7,"vol":"10","vol_exec":"0","cost":"0","fee":"0","price":"0","descr":{"pair":"XBTUSD","type":"buy","ordertype":"limit","price":"26599.9"}}`
	)
	t.Run("a finished order relayed with its totals", func(t *testing.T) {
		t.Parallel()
		server := &finishedSpotOrdersServer{replies: []string{queryOrdersReply(t, "closed", 10, 0.6916)}}
		ex := newHTTPTestExchange(t, server.handle(t))
		assert.Empty(t, ex.readFinishedSpotOrders(t.Context(), []string{finishedSpotOrderID}), "readFinishedSpotOrders should settle an order REST reports closed")
		assert.Equal(t, [][]string{{finishedSpotOrderID}}, server.readOrders(), "readFinishedSpotOrders should read the order once")
		closed := time.UnixMilli(1695378786700)
		assert.Equal(t, []any{&order.Detail{
			Exchange:             ex.Name,
			AssetType:            asset.Spot,
			OrderID:              finishedSpotOrderID,
			Pair:                 wsTestPair,
			Side:                 order.Buy,
			Type:                 order.Limit,
			Status:               order.Filled,
			Price:                26599.9,
			AverageExecutedPrice: 26599.9,
			Amount:               10,
			ExecutedAmount:       10,
			Cost:                 265999,
			CostAsset:            currency.USD,
			Fee:                  0.6916,
			FeeAsset:             currency.USD,
			Date:                 time.UnixMilli(1695378785700),
			CloseTime:            closed,
			LastUpdated:          closed,
		}}, relayed(ex), "readFinishedSpotOrders should relay the order with the totals REST reports")
	})
	t.Run("a partly filled sell of another quote currency relayed with its totals", func(t *testing.T) {
		t.Parallel()
		const orderID = "OQCLML-BW3P3-BUCMWZ"
		server := &finishedSpotOrdersServer{replies: []string{finishedOrdersReply([2]string{orderID, `{"cl_ord_id":"my-order","status":"canceled","opentm":1695378785.7,"closetm":1695378786.7,"vol":"10","vol_exec":"4","cost":"96042","fee":"0.25","price":"24010.5","oflags":"fciq","descr":{"pair":"XBTEUR","type":"sell","ordertype":"limit","price":"24000.0"}}`})}}
		ex := newHTTPTestExchange(t, server.handle(t))
		assert.Empty(t, ex.readFinishedSpotOrders(t.Context(), []string{orderID}), "readFinishedSpotOrders should settle an order REST reports cancelled")
		closed := time.UnixMilli(1695378786700)
		assert.Equal(t, []any{&order.Detail{
			Exchange:             ex.Name,
			AssetType:            asset.Spot,
			OrderID:              orderID,
			ClientOrderID:        "my-order",
			Pair:                 currency.NewPairWithDelimiter("XBT", "EUR", "_"),
			Side:                 order.Sell,
			Type:                 order.Limit,
			Status:               order.PartiallyFilledCancelled,
			Price:                24000,
			AverageExecutedPrice: 24010.5,
			Amount:               10,
			ExecutedAmount:       4,
			RemainingAmount:      6,
			Cost:                 96042,
			CostAsset:            currency.EUR,
			Fee:                  0.25,
			FeeAsset:             currency.EUR,
			Date:                 time.UnixMilli(1695378785700),
			CloseTime:            closed,
			LastUpdated:          closed,
		}}, relayed(ex), "readFinishedSpotOrders should relay a partly filled order with the totals REST reports, under its own order ID")
		assert.True(t, ex.finishedSpotOrders.Contains(orderID), "readFinishedSpotOrders should remember an order by its order ID")
	})
	for _, tc := range []struct {
		status        string
		executed, fee float64
		settled       bool
		expStatus     order.Status
	}{
		{"pending", 0, 0, false, order.UnknownStatus},
		{"open", 4, 0.2766, false, order.UnknownStatus},
		{"closed", 10, 0.2766, true, order.Filled},
		{"closed", 10, 0, true, order.Filled},
		{"canceled", 4, 0.2766, true, order.PartiallyFilledCancelled},
		{"canceled", 0, 0, true, order.Cancelled},
		{"expired", 4, 0.2766, true, order.Expired},
		{"expired", 0, 0, true, order.Expired},
	} {
		t.Run(fmt.Sprintf("an order REST reports %s with %v of 10 filled for a fee of %v", tc.status, tc.executed, tc.fee), func(t *testing.T) {
			t.Parallel()
			server := &finishedSpotOrdersServer{replies: []string{queryOrdersReply(t, tc.status, tc.executed, tc.fee)}}
			ex := newHTTPTestExchange(t, server.handle(t))
			unsettled := ex.readFinishedSpotOrders(t.Context(), []string{finishedSpotOrderID})
			payloads := relayed(ex)
			assert.Equalf(t, tc.settled, ex.finishedSpotOrders.Contains(finishedSpotOrderID), "readFinishedSpotOrders should remember an order REST reports %s only if that settles it", tc.status)
			if !tc.settled {
				assert.Equalf(t, []string{finishedSpotOrderID}, unsettled, "readFinishedSpotOrders should read again an order REST reports %s", tc.status)
				assert.Emptyf(t, payloads, "readFinishedSpotOrders should relay nothing of an order REST reports %s", tc.status)
				return
			}
			assert.Emptyf(t, unsettled, "readFinishedSpotOrders should settle an order REST reports %s", tc.status)
			require.Lenf(t, payloads, 1, "readFinishedSpotOrders must relay an order REST reports %s", tc.status)
			d, ok := payloads[0].(*order.Detail)
			require.Truef(t, ok, "readFinishedSpotOrders must relay an order detail, not %T", payloads[0])
			assert.Equalf(t, tc.expStatus, d.Status, "readFinishedSpotOrders should relay the status of an order REST reports %s", tc.status)
			assert.Equalf(t, tc.executed, d.ExecutedAmount, "readFinishedSpotOrders should relay what filled of an order REST reports %s", tc.status)
			assert.Equalf(t, tc.fee, d.Fee, "readFinishedSpotOrders should relay the fee of an order REST reports %s", tc.status)
		})
	}
	t.Run("an order the API key may not query", func(t *testing.T) {
		t.Parallel()
		server := &finishedSpotOrdersServer{replies: []string{permissionDeniedReply}}
		ex := newHTTPTestExchange(t, server.handle(t))
		assert.Empty(t, ex.readFinishedSpotOrders(t.Context(), []string{finishedSpotOrderID}), "readFinishedSpotOrders should not read again an order Kraken would refuse every time")
		assert.Equal(t, [][]string{{finishedSpotOrderID}}, server.readOrders(), "readFinishedSpotOrders should read the order once")
		assert.Empty(t, relayed(ex), "readFinishedSpotOrders should relay nothing of an order it cannot read")
	})
	t.Run("an order REST reports without a status read again", func(t *testing.T) {
		t.Parallel()
		server := &finishedSpotOrdersServer{replies: []string{finishedOrdersReply([2]string{finishedSpotOrderID, `{"opentm":1695378785.7,"vol":"10","vol_exec":"0","cost":"0","fee":"0","price":"0","descr":{"pair":"XBTUSD","type":"buy","ordertype":"limit","price":"26599.9"}}`})}}
		ex := newHTTPTestExchange(t, server.handle(t))
		assert.Equal(t, []string{finishedSpotOrderID}, ex.readFinishedSpotOrders(t.Context(), []string{finishedSpotOrderID}), "readFinishedSpotOrders should read again an order REST reports without a status, as one it reports unfinished")
		assert.Empty(t, relayed(ex), "readFinishedSpotOrders should relay nothing of an order REST reports without a status")
	})
	t.Run("a finished order without a close time", func(t *testing.T) {
		t.Parallel()
		server := &finishedSpotOrdersServer{replies: []string{finishedOrdersReply([2]string{finishedSpotOrderID, `{"status":"closed","opentm":1695378785.7,"vol":"10","vol_exec":"10","cost":"265999","fee":"0.6916","price":"26599.9","descr":{"pair":"XBTUSD","type":"buy","ordertype":"limit","price":"26599.9"}}`})}}
		ex := newHTTPTestExchange(t, server.handle(t))
		assert.Empty(t, ex.readFinishedSpotOrders(t.Context(), []string{finishedSpotOrderID}), "readFinishedSpotOrders should settle an order REST reports closed")
		payloads := relayed(ex)
		require.Len(t, payloads, 1, "readFinishedSpotOrders must relay the order REST reports closed")
		d, ok := payloads[0].(*order.Detail)
		require.Truef(t, ok, "readFinishedSpotOrders must relay an order detail, not %T", payloads[0])
		assert.Zero(t, d.CloseTime, "readFinishedSpotOrders should relay no close time for an order REST gives none")
		assert.Zero(t, d.LastUpdated, "readFinishedSpotOrders should relay no update time for an order REST gives no close time")
	})
	t.Run("a finished order relayed though the subscribed key has since been replaced and revoked", func(t *testing.T) {
		t.Parallel()
		reply := queryOrdersReply(t, "closed", 10, 0.6916)
		ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			body := reply
			if r.Header.Get("API-Key") == "subscribed-key" {
				body = `{"error":["EAPI:Invalid key"]}`
			}
			_, err := w.Write([]byte(body))
			assert.NoError(t, err, "Write should not error")
		})
		ctx := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "subscribed-key", Secret: testSecret})
		assert.Empty(t, ex.readFinishedSpotOrders(ctx, []string{finishedSpotOrderID}), "readFinishedSpotOrders should settle an order the configured key reads")
		assert.Len(t, relayed(ex), 1, "readFinishedSpotOrders should relay an order the configured key reads")
	})
	t.Run("recorded finished orders relayed with their totals", func(t *testing.T) {
		t.Parallel()
		recorded := recordedSpotOrders(t)
		// A market sell charged in the base currency, an expiry with nothing filled, a margin take profit limit cancelled
		// after a fill, and a post-only iceberg charged in the base currency
		ids := []string{"OONG6B-IWSS3-9K3G5D", "OYGVH6-M8JNT-0PI3GN", "O37652-RJWRT-IMO74O", "OMMDB2-FSB6Z-7W3HPO"}
		orders := make([][2]string, len(ids))
		for i, id := range ids {
			info, ok := recorded[id]
			require.Truef(t, ok, "testdata/http.json must record order %s", id)
			orders[i] = [2]string{id, string(info)}
		}
		server := &finishedSpotOrdersServer{replies: []string{finishedOrdersReply(orders...)}}
		ex := newHTTPTestExchange(t, server.handle(t))
		assert.Empty(t, ex.readFinishedSpotOrders(t.Context(), ids), "readFinishedSpotOrders should settle every recorded finished order")
		assert.Equal(t, [][]string{ids}, server.readOrders(), "readFinishedSpotOrders should read the recorded orders in one request")
		assert.EqualValues(t, len(ids), ex.finishedSpotOrders.Len(), "readFinishedSpotOrders should remember every recorded finished order")
		xbtGBP, ethUSD := currency.NewPairWithDelimiter("XBT", "GBP", "_"), currency.NewPairWithDelimiter("ETH", "USD", "_")
		assert.Equal(t, []any{
			&order.Detail{
				Exchange:             ex.Name,
				AssetType:            asset.Spot,
				OrderID:              "OONG6B-IWSS3-9K3G5D",
				Pair:                 wsTestPair,
				Side:                 order.Sell,
				Type:                 order.Market,
				Status:               order.Filled,
				TimeInForce:          order.ImmediateOrCancel,
				AverageExecutedPrice: 81330,
				Amount:               0.015,
				ExecutedAmount:       0.015,
				Cost:                 1219.95,
				CostAsset:            currency.USD,
				Fee:                  3.17187,
				FeeAsset:             currency.USD,
				Date:                 time.UnixMicro(1791505810660300),
				CloseTime:            time.UnixMicro(1791505810663100),
				LastUpdated:          time.UnixMicro(1791505810663100),
			},
			&order.Detail{
				Exchange:        ex.Name,
				AssetType:       asset.Spot,
				OrderID:         "OYGVH6-M8JNT-0PI3GN",
				Pair:            ethUSD,
				Side:            order.Sell,
				Type:            order.Limit,
				Status:          order.Expired,
				TimeInForce:     order.GoodTillTime,
				Price:           2900,
				Amount:          1.5,
				RemainingAmount: 1.5,
				CostAsset:       currency.USD,
				FeeAsset:        currency.USD,
				Date:            time.UnixMilli(1791490000250),
				CloseTime:       time.UnixMicro(1791504000000400),
				LastUpdated:     time.UnixMicro(1791504000000400),
			},
			&order.Detail{
				Exchange:             ex.Name,
				AssetType:            asset.Spot,
				OrderID:              "O37652-RJWRT-IMO74O",
				Pair:                 xbtGBP,
				Side:                 order.Sell,
				Type:                 order.TakeProfit | order.Limit,
				Status:               order.PartiallyFilledCancelled,
				TimeInForce:          order.GoodTillTime,
				ReduceOnly:           true,
				Price:                27740,
				TriggerPrice:         27743,
				AverageExecutedPrice: 27742.5,
				Amount:               0.001,
				ExecutedAmount:       0.0004,
				RemainingAmount:      0.0006,
				Cost:                 11.097,
				CostAsset:            currency.GBP,
				Fee:                  0.02885,
				FeeAsset:             currency.GBP,
				Date:                 time.UnixMicro(1688148493770800),
				CloseTime:            time.UnixMicro(1688148610048200),
				LastUpdated:          time.UnixMicro(1688148610048200),
			},
			&order.Detail{
				Exchange:             ex.Name,
				AssetType:            asset.Spot,
				OrderID:              "OMMDB2-FSB6Z-7W3HPO",
				ClientOrderID:        "arb-20240509-00010",
				Pair:                 wsTestPair,
				Side:                 order.Buy,
				Type:                 order.Limit,
				Status:               order.Filled,
				TimeInForce:          order.GoodTillCancel | order.PostOnly,
				Price:                30000,
				AverageExecutedPrice: 29998,
				Amount:               0.25,
				ExecutedAmount:       0.25,
				Cost:                 7499.5,
				CostAsset:            currency.USD,
				Fee:                  7.4995,
				FeeAsset:             currency.USD,
				Date:                 time.UnixMicro(1688592012231700),
				CloseTime:            time.UnixMicro(1688592012233500),
				LastUpdated:          time.UnixMicro(1688592012233500),
			},
		}, relayed(ex), "readFinishedSpotOrders should relay each recorded order under its own order ID with the totals Kraken reports, in the quote currency")
	})
	t.Run("a recorded take profit limit order relayed with its trigger and limit prices", func(t *testing.T) {
		t.Parallel()
		const orderID = "OXVZKC-2J609-ZTQOBP"
		info, ok := recordedSpotOrders(t)[orderID]
		require.Truef(t, ok, "testdata/http.json must record order %s", orderID)
		server := &finishedSpotOrdersServer{replies: []string{finishedOrdersReply([2]string{orderID, string(info)})}}
		ex := newHTTPTestExchange(t, server.handle(t))
		assert.Empty(t, ex.readFinishedSpotOrders(t.Context(), []string{orderID}), "readFinishedSpotOrders should settle an order REST reports cancelled")
		closed := time.UnixMicro(1791463950771800)
		assert.Equal(t, []any{&order.Detail{
			Exchange:             ex.Name,
			AssetType:            asset.Spot,
			OrderID:              orderID,
			Pair:                 currency.NewPairWithDelimiter("XBT", "GBP", "_"),
			Side:                 order.Sell,
			Type:                 order.TakeProfit | order.Limit,
			Status:               order.PartiallyFilledCancelled,
			TimeInForce:          order.GoodTillCancel,
			Price:                61900,
			TriggerPrice:         62000,
			AverageExecutedPrice: 61900,
			Amount:               0.5,
			ExecutedAmount:       0.25,
			RemainingAmount:      0.25,
			Cost:                 15475,
			CostAsset:            currency.GBP,
			Fee:                  40.235,
			FeeAsset:             currency.GBP,
			Date:                 time.UnixMicro(1791450011002100),
			CloseTime:            closed,
			LastUpdated:          closed,
		}}, relayed(ex), "readFinishedSpotOrders should relay the trigger and limit prices the order's description gives")
	})
	t.Run("a margin order reducing no position relayed with the cost Kraken reports", func(t *testing.T) {
		t.Parallel()
		// Fills of 0.001 at 60000.1 and 0.002 at 60000 cost 180.0001, an average price of 60000.0 at the pair's precision
		server := &finishedSpotOrdersServer{replies: []string{finishedOrdersReply([2]string{finishedSpotOrderID, `{"status":"closed","opentm":1695378785.7,"closetm":1695378786.7,"vol":"0.003","vol_exec":"0.003","cost":"180.00010","fee":"0.36","price":"60000.0","margin":true,"reduce_only":false,"descr":{"pair":"XBTUSD","type":"buy","ordertype":"limit","price":"60000.1","leverage":"2:1"}}`})}}
		ex := newHTTPTestExchange(t, server.handle(t))
		assert.Empty(t, ex.readFinishedSpotOrders(t.Context(), []string{finishedSpotOrderID}), "readFinishedSpotOrders should settle an order REST reports closed")
		closed := time.UnixMilli(1695378786700)
		assert.Equal(t, []any{&order.Detail{
			Exchange:             ex.Name,
			AssetType:            asset.Spot,
			OrderID:              finishedSpotOrderID,
			Pair:                 wsTestPair,
			Side:                 order.Buy,
			Type:                 order.Limit,
			Status:               order.Filled,
			Price:                60000.1,
			AverageExecutedPrice: 60000,
			Amount:               0.003,
			ExecutedAmount:       0.003,
			Cost:                 180.0001,
			CostAsset:            currency.USD,
			Fee:                  0.36,
			FeeAsset:             currency.USD,
			Date:                 time.UnixMilli(1695378785700),
			CloseTime:            closed,
			LastUpdated:          closed,
		}}, relayed(ex), "readFinishedSpotOrders should relay a margin order reducing no position as not reduce-only, with the cost Kraken reports")
	})
	t.Run("orders settled and unsettled by one read", func(t *testing.T) {
		t.Parallel()
		reply := `{"error":[],"result":{` +
			`"OZJW0T-MIQ3C-5NATAU":{"status":"open","vol":"10","vol_exec":"0","descr":{"pair":"XBTUSD","type":"buy","ordertype":"limit","price":"26599.9"}},` +
			`"` + finishedSpotOrderID + `":{"status":"closed","vol":"10","vol_exec":"10","descr":{"pair":"XBTUSD","type":"buy","ordertype":"limit","price":"26599.9"}}}}`
		server := &finishedSpotOrdersServer{replies: []string{reply}}
		ex := newHTTPTestExchange(t, server.handle(t))
		unsettled := ex.readFinishedSpotOrders(t.Context(), []string{"OZJW0T-MIQ3C-5NATAU", finishedSpotOrderID, "OAIYAU-LGI3M-PFM5VW"})
		assert.Equal(t, []string{"OZJW0T-MIQ3C-5NATAU", "OAIYAU-LGI3M-PFM5VW"}, unsettled, "readFinishedSpotOrders should read again the orders REST reports open or leaves out, in order")
		assert.Equal(t, [][]string{{"OZJW0T-MIQ3C-5NATAU", finishedSpotOrderID, "OAIYAU-LGI3M-PFM5VW"}}, server.readOrders(), "readFinishedSpotOrders should read the orders in one request")
		payloads := relayed(ex)
		require.Len(t, payloads, 1, "readFinishedSpotOrders must relay the order REST reports closed alone")
		d, ok := payloads[0].(*order.Detail)
		require.Truef(t, ok, "readFinishedSpotOrders must relay an order detail, not %T", payloads[0])
		assert.Equal(t, finishedSpotOrderID, d.OrderID, "readFinishedSpotOrders should relay the order REST reports closed")
	})
	t.Run("every finished order of a read relayed", func(t *testing.T) {
		t.Parallel()
		server := &finishedSpotOrdersServer{replies: []string{finishedOrdersReply(
			[2]string{"OZJW0T-MIQ3C-5NATAU", closedSell},
			[2]string{"OCHUNK-00001-AAAAAA", openBuy},
			[2]string{finishedSpotOrderID, closedBuy},
		)}}
		ex := newHTTPTestExchange(t, server.handle(t))
		unsettled := ex.readFinishedSpotOrders(t.Context(), []string{"OZJW0T-MIQ3C-5NATAU", "OCHUNK-00001-AAAAAA", finishedSpotOrderID})
		assert.Equal(t, []string{"OCHUNK-00001-AAAAAA"}, unsettled, "readFinishedSpotOrders should read again the order REST reports open alone")
		payloads := relayed(ex)
		ids, sides := make([]string, 0, len(payloads)), make([]order.Side, 0, len(payloads))
		for _, p := range payloads {
			d, ok := p.(*order.Detail)
			require.Truef(t, ok, "readFinishedSpotOrders must relay order details, not %T", p)
			ids, sides = append(ids, d.OrderID), append(sides, d.Side)
		}
		assert.Equal(t, []string{"OZJW0T-MIQ3C-5NATAU", finishedSpotOrderID}, ids, "readFinishedSpotOrders should relay every finished order of a read, in the order asked for")
		assert.Equal(t, []order.Side{order.Sell, order.Buy}, sides, "readFinishedSpotOrders should relay each finished order's side")
	})
	for _, tc := range []struct {
		name, info string
		assetPairs []string
		exp        []string
	}{
		{name: "an order of a type it cannot convert", info: `{"status":"closed","vol":"10","vol_exec":"10","descr":{"pair":"XBTUSD","type":"buy","ordertype":"moon","price":"26599.9"}}`, exp: []string{finishedSpotOrderID + " " + wsTestPair.String()}},
		{name: "an order on a pair no longer listed", info: strings.ReplaceAll(closedBuy, "XBTUSD", "MATICUSD"), assetPairs: []string{ordersUnavailableAssetPairs}, exp: []string{"OZJW0T-MIQ3C-5NATAU " + ordersUnlistedPair.String(), finishedSpotOrderID + " " + wsTestPair.String()}},
	} {
		t.Run(tc.name+" read once beside the orders after it", func(t *testing.T) {
			t.Parallel()
			server := &finishedSpotOrdersServer{replies: []string{finishedOrdersReply([2]string{"OZJW0T-MIQ3C-5NATAU", tc.info}, [2]string{finishedSpotOrderID, closedBuy})}, assetPairs: tc.assetPairs}
			ex := newHTTPTestExchange(t, server.handle(t))
			assert.Emptyf(t, ex.readFinishedSpotOrders(t.Context(), []string{"OZJW0T-MIQ3C-5NATAU", finishedSpotOrderID}), "readFinishedSpotOrders should not read again %s", tc.name)
			assert.Equalf(t, [][]string{{"OZJW0T-MIQ3C-5NATAU", finishedSpotOrderID}}, server.readOrders(), "readFinishedSpotOrders should read the orders once beside %s", tc.name)
			payloads := relayed(ex)
			orders := make([]string, len(payloads))
			for i, p := range payloads {
				d, ok := p.(*order.Detail)
				require.Truef(t, ok, "readFinishedSpotOrders must relay order details, not %T", p)
				orders[i] = d.OrderID + " " + d.Pair.String()
			}
			assert.Equalf(t, tc.exp, orders, "readFinishedSpotOrders should relay each order it can convert, with its pair, beside %s", tc.name)
		})
	}
	for _, tc := range []struct {
		name string
		n    int
		// failFirst fails the first read and answers the second with its order closed, where the second read otherwise
		// fails and the first leaves out every order
		failFirst bool
		// found has each read answer with the orders at these positions closed, leaving out the others
		found []int
		// cancelOnly has the orders found be on a pair missing from the available pairs, looked up once
		cancelOnly bool
	}{
		{name: "no orders"},
		{name: "49 orders", n: 49},
		{name: "50 orders", n: 50},
		{name: "51 orders, the second read failing", n: 51},
		{name: "51 orders, the first read failing", n: 51, failFirst: true},
		{name: "51 orders, each read finding one", n: 51, found: []int{0, 50}},
		{name: "51 orders, each read finding one on a cancel only pair", n: 51, found: []int{0, 50}, cancelOnly: true},
		{name: "2 orders, the first left out", n: 2, found: []int{1}},
	} {
		t.Run(tc.name+" read 50 at a time", func(t *testing.T) {
			t.Parallel()
			ids := make([]string, tc.n)
			for i := range ids {
				ids[i] = fmt.Sprintf("OCHUNK-%05d-AAAAAA", i)
			}
			exp := slices.Clone(ids)
			var expReads [][]string
			for chunk := range slices.Chunk(exp, 50) {
				expReads = append(expReads, chunk)
			}
			replies, expUnsettled, expRelayed := []string{`{"error":[],"result":{}}`, `{"error":["EGeneral:Internal error"]}`}, exp, []string(nil)
			info, assetPairs := closedBuy, []string(nil)
			if tc.cancelOnly {
				info, assetPairs = strings.ReplaceAll(closedBuy, "XBTUSD", "WAVESUSD"), []string{ordersUnavailableAssetPairs}
			}
			switch {
			case tc.failFirst:
				replies = []string{`{"error":["EService:Unavailable"]}`, strings.ReplaceAll(queryOrdersReply(t, "closed", 10, 0.6916), finishedSpotOrderID, exp[50])}
				expUnsettled, expRelayed = exp[:50], exp[50:]
			case tc.found != nil:
				replies, expUnsettled = make([]string, 0, len(expReads)), nil
				for i, chunk := range expReads {
					var orders [][2]string
					for j, id := range chunk {
						if slices.Contains(tc.found, 50*i+j) {
							orders, expRelayed = append(orders, [2]string{id, info}), append(expRelayed, id)
							continue
						}
						expUnsettled = append(expUnsettled, id)
					}
					replies = append(replies, finishedOrdersReply(orders...))
				}
			}
			server := &finishedSpotOrdersServer{replies: replies, assetPairs: assetPairs}
			ex := newHTTPTestExchange(t, server.handle(t))
			unsettled := ex.readFinishedSpotOrders(t.Context(), ids)
			assert.Equal(t, expReads, server.readOrders(), "readFinishedSpotOrders should read up to 50 orders a request, in order")
			if len(expUnsettled) == 0 {
				assert.Empty(t, unsettled, "readFinishedSpotOrders should have nothing to read again without orders")
			} else {
				assert.Equal(t, expUnsettled, unsettled, "readFinishedSpotOrders should read again, in order, the orders a read leaves out and those of a failed read")
			}
			var relayedIDs []string
			for _, p := range relayed(ex) {
				d, ok := p.(*order.Detail)
				require.Truef(t, ok, "readFinishedSpotOrders must relay order details, not %T", p)
				relayedIDs = append(relayedIDs, d.OrderID)
			}
			assert.Equal(t, expRelayed, relayedIDs, "readFinishedSpotOrders should relay the finished orders of the reads that succeed")
		})
	}
	t.Run("an order on a cancel only pair read again until its pair is looked up", func(t *testing.T) {
		t.Parallel()
		const cancelOnlyID = "OZJW0T-MIQ3C-5NATAU"
		cancelOnly := [2]string{cancelOnlyID, strings.ReplaceAll(closedBuy, "XBTUSD", "WAVESUSD")}
		server := &finishedSpotOrdersServer{
			replies:    []string{finishedOrdersReply(cancelOnly, [2]string{finishedSpotOrderID, closedBuy}), finishedOrdersReply(cancelOnly), finishedOrdersReply(cancelOnly)},
			assetPairs: []string{`{"error":["EQuery:Unknown asset pair"]}`, "Bad Gateway", ordersUnavailableAssetPairs},
		}
		ex := newHTTPTestExchange(t, server.handle(t))
		assert.Equal(t, []string{cancelOnlyID}, ex.readFinishedSpotOrders(t.Context(), []string{cancelOnlyID, finishedSpotOrderID}), "readFinishedSpotOrders should read again only the order whose pair it could not look up")
		assert.Equal(t, []string{cancelOnlyID}, ex.readFinishedSpotOrders(t.Context(), []string{cancelOnlyID}), "readFinishedSpotOrders should read the order again after a lookup it cannot decode")
		assert.Empty(t, ex.readFinishedSpotOrders(t.Context(), []string{cancelOnlyID}), "readFinishedSpotOrders should settle the order once its pair is looked up")
		payloads := relayed(ex)
		orders := make([]string, len(payloads))
		for i, p := range payloads {
			d, ok := p.(*order.Detail)
			require.Truef(t, ok, "readFinishedSpotOrders must relay order details, not %T", p)
			orders[i] = d.OrderID + " " + d.Pair.String()
		}
		assert.Equal(t, []string{finishedSpotOrderID + " " + wsTestPair.String(), cancelOnlyID + " " + ordersCancelOnlyPair.String()}, orders, "readFinishedSpotOrders should relay each order once, with its pair")
	})
	t.Run("an order whose relay fails read again", func(t *testing.T) {
		t.Parallel()
		server := &finishedSpotOrdersServer{replies: []string{queryOrdersReply(t, "closed", 10, 0.6916)}}
		ex := newHTTPTestExchange(t, server.handle(t))
		ex.Websocket.DataHandler = stream.NewRelay(1)
		require.NoError(t, ex.Websocket.DataHandler.Send(t.Context(), "filler"), "Send must not error")
		assert.Equal(t, []string{finishedSpotOrderID}, ex.readFinishedSpotOrders(t.Context(), []string{finishedSpotOrderID}), "readFinishedSpotOrders should read again an order it could not relay")
		assert.Equal(t, []any{"filler"}, relayed(ex), "readFinishedSpotOrders should relay nothing to a full relay")
	})
	t.Run("the orders after a failed relay read again", func(t *testing.T) {
		t.Parallel()
		server := &finishedSpotOrdersServer{replies: []string{finishedOrdersReply(
			[2]string{finishedSpotOrderID, closedBuy},
			[2]string{"OZJW0T-MIQ3C-5NATAU", closedSell},
			[2]string{"OAIYAU-LGI3M-PFM5VW", closedBuy},
		)}}
		ex := newHTTPTestExchange(t, server.handle(t))
		ex.Websocket.DataHandler = stream.NewRelay(1)
		unsettled := ex.readFinishedSpotOrders(t.Context(), []string{finishedSpotOrderID, "OZJW0T-MIQ3C-5NATAU", "OAIYAU-LGI3M-PFM5VW"})
		assert.Equal(t, []string{"OZJW0T-MIQ3C-5NATAU", "OAIYAU-LGI3M-PFM5VW"}, unsettled, "readFinishedSpotOrders should read again, in order, each order it could not relay, and none it relayed")
		payloads := relayed(ex)
		require.Len(t, payloads, 1, "readFinishedSpotOrders must relay the order the relay had room for")
		d, ok := payloads[0].(*order.Detail)
		require.Truef(t, ok, "readFinishedSpotOrders must relay an order detail, not %T", payloads[0])
		assert.Equal(t, finishedSpotOrderID, d.OrderID, "readFinishedSpotOrders should relay the first order")
	})
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("The recorded responses hold no orders read by ID alone, so local servers answer readFinishedSpotOrders in mock tests")
		}
		ex := newTestExchange(t)
		sharedtestvalues.SkipTestIfCredentialsUnset(t, ex)
		closed, err := ex.GetClosedOrders(t.Context(), nil)
		require.NoError(t, err, "GetClosedOrders must not error")
		var orderID string
		for id, info := range closed.Closed {
			if _, err := ex.MatchSymbolWithAvailablePairs(info.Description.Pair, asset.Spot, false); err == nil {
				orderID = id
				break
			}
		}
		if orderID == "" {
			t.Skip("The account holds no closed spot order of an available pair to read")
		}
		assert.Empty(t, ex.readFinishedSpotOrders(t.Context(), []string{orderID}), "readFinishedSpotOrders should settle a closed order")
		payloads := relayed(ex)
		require.Len(t, payloads, 1, "readFinishedSpotOrders must relay the closed order")
		d, ok := payloads[0].(*order.Detail)
		require.Truef(t, ok, "readFinishedSpotOrders must relay an order detail, not %T", payloads[0])
		assert.Equal(t, orderID, d.OrderID, "readFinishedSpotOrders should relay the order read")
		assert.Truef(t, d.Status.IsInactive(), "readFinishedSpotOrders should relay the order as finished, not %s", d.Status)
	})
}

func TestQueryFinishedSpotOrders(t *testing.T) {
	t.Parallel()
	const (
		subscribed, configured = "subscribed-key", "test-key"
		invalid                = `{"error":["EAPI:Invalid key"]}`
		denied                 = `{"error":["EGeneral:Permission denied"]}`
		unknown                = `{"error":["EOrder:Unknown order"]}`
		unavailable            = `{"error":["EService:Unavailable"]}`
		none                   = `{"error":[],"result":{}}`
	)
	for _, tc := range []struct {
		name, key string
		// replies are Kraken's to the reads of each key, the finished order unless given and a 503 when empty, asked the keys
		// two reads of the orders should use, and errs what their errors should hold
		replies     map[string]string
		asked, errs []string
		// refused is whether the errors should show that no key is left to read them with, and unconfigured whether the
		// websocket was connected with credentials in its context alone
		refused, unconfigured bool
	}{
		{name: "the subscribed key, still valid", key: subscribed, asked: []string{subscribed, subscribed}},
		{name: "the subscribed key, its request failing", key: subscribed, replies: map[string]string{subscribed: ""}, asked: []string{subscribed, configured, subscribed, configured}},
		{name: "the subscribed key, since deleted", key: subscribed, replies: map[string]string{subscribed: invalid}, asked: []string{subscribed, configured, configured}},
		{name: "the subscribed key, since deleted, the one configured another account's", key: subscribed, replies: map[string]string{subscribed: invalid, configured: unknown}, asked: []string{subscribed, configured, configured}, errs: []string{"EAPI:Invalid key", "EOrder:Unknown order"}},
		{name: "the subscribed key, since deleted, the one configured without the permission", key: subscribed, replies: map[string]string{subscribed: invalid, configured: denied}, asked: []string{subscribed, configured, configured}, errs: []string{"EAPI:Invalid key", "EGeneral:Permission denied"}},
		{name: "the subscribed key without the permission, the one configured finding none", key: subscribed, replies: map[string]string{subscribed: denied, configured: none}, asked: []string{subscribed, configured, subscribed, configured}, errs: []string{"EGeneral:Permission denied", order.ErrOrderNotFound.Error()}},
		{name: "the subscribed key, refused for another reason", key: subscribed, replies: map[string]string{subscribed: unavailable}, asked: []string{subscribed, subscribed}, errs: []string{"EService:Unavailable"}},
		{name: "the configured key, since deleted", key: configured, replies: map[string]string{configured: invalid}, asked: []string{configured, configured}, errs: []string{"EAPI:Invalid key"}, refused: true},
		{name: "the subscribed key, since deleted, with none configured", key: subscribed, replies: map[string]string{subscribed: invalid}, asked: []string{subscribed}, errs: []string{"EAPI:Invalid key"}, refused: true, unconfigured: true},
		{name: "the configured key without the permission", key: configured, replies: map[string]string{configured: denied}, asked: []string{configured, configured}, errs: []string{"EGeneral:Permission denied"}, refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var asked []string
			finished := queryOrdersReply(t, "closed", 10, 0.6916)
			ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				k := r.Header.Get("API-Key")
				mu.Lock()
				asked = append(asked, k)
				mu.Unlock()
				body, ok := tc.replies[k]
				switch {
				case !ok:
					body = finished
				case body == "":
					w.WriteHeader(http.StatusServiceUnavailable)
				}
				_, err := w.Write([]byte(body))
				assert.NoError(t, err, "Write should not error")
			})
			if tc.unconfigured {
				ex.SetCredentials(nil)
			}
			creds := &accounts.Credentials{Key: tc.key, Secret: testSecret}
			ctx := accounts.DeployCredentialsToContext(t.Context(), creds)
			for range 2 {
				orders, err := ex.queryFinishedSpotOrders(ctx, []string{finishedSpotOrderID})
				if len(tc.errs) == 0 {
					require.NoError(t, err, "queryFinishedSpotOrders must not error once a key reads the orders")
					assert.Contains(t, orders, finishedSpotOrderID, "queryFinishedSpotOrders should return the orders a key reads")
					continue
				}
				assert.Empty(t, orders, "queryFinishedSpotOrders should return no orders when no key reads them")
				for _, e := range tc.errs {
					assert.ErrorContains(t, err, e, "queryFinishedSpotOrders should report each key's failure")
				}
				if tc.refused {
					assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "queryFinishedSpotOrders should return the refusal when no other key is configured")
				} else {
					assert.NotErrorIs(t, err, request.ErrAuthRequestFailed, "queryFinishedSpotOrders should return no refusal while another key is configured")
				}
			}
			_, err := ex.queryFinishedSpotOrders(accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "another-key", Secret: testSecret}), []string{finishedSpotOrderID})
			require.NoError(t, err, "queryFinishedSpotOrders must not error for another account's valid key")
			ex.SetCredentials(creds)
			_, err = ex.queryFinishedSpotOrders(ctx, []string{finishedSpotOrderID})
			_, failing := tc.replies[tc.key]
			assert.Equal(t, failing, err != nil, "queryFinishedSpotOrders should return the failure of the configured key alone")
			mu.Lock()
			defer mu.Unlock()
			assert.Equal(t, append(tc.asked, "another-key", tc.key), asked, "queryFinishedSpotOrders should use the configured key only once another fails, and repeat an invalid one only when configured")
		})
	}
}

func TestSpotExecutionFinishedAfterFills(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		execution WebsocketExecution
		exp       bool
	}{
		{"filled event", WebsocketExecution{ExecutionType: "filled"}, true},
		{"trade filling the order", WebsocketExecution{ExecutionType: "trade", OrderStatus: "filled"}, true},
		{"trade partly filling the order", WebsocketExecution{ExecutionType: "trade", OrderStatus: "partially_filled", CumulativeQuantity: 4}, false},
		{"cancellation after fills", WebsocketExecution{ExecutionType: "canceled", OrderStatus: "canceled", CumulativeQuantity: 4}, true},
		{"cancellation reporting its fills", WebsocketExecution{ExecutionType: "canceled", OrderStatus: "canceled", CumulativeQuantity: 4, CumulativeQuantityReported: true}, true},
		{"cancellation reporting nothing filled", WebsocketExecution{ExecutionType: "canceled", OrderStatus: "canceled", CumulativeQuantityReported: true}, false},
		{"cancellation leaving out what filled, by its event", WebsocketExecution{ExecutionType: "canceled"}, true},
		{"cancellation leaving out what filled, by its status", WebsocketExecution{OrderStatus: "canceled"}, true},
		{"expiry after fills", WebsocketExecution{ExecutionType: "expired", CumulativeQuantity: 0.0001}, true},
		{"expiry reporting nothing filled", WebsocketExecution{OrderStatus: "expired", CumulativeQuantityReported: true}, false},
		{"expiry leaving out what filled", WebsocketExecution{OrderStatus: "expired"}, true},
		{"new order", WebsocketExecution{ExecutionType: "new", OrderStatus: "new"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, spotExecutionFinishedAfterFills(&tc.execution), "spotExecutionFinishedAfterFills should report whether the order finished after fills, or may have")
		})
	}
}
