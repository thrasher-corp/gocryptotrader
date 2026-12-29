package websocket

import (
	"bytes"
	"compress/gzip"
	"context"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	testsubs "github.com/thrasher-corp/gocryptotrader/internal/testing/subscriptions"
	mockws "github.com/thrasher-corp/gocryptotrader/internal/testing/websocket"
)

func TestMatchReturnResponses(t *testing.T) {
	t.Parallel()

	t.Run("managed retirement releases pending matches", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			retired := make(chan struct{})
			conn := &connection{shutdown: retired, readerStopped: retired, cancel: func() { close(retired) }, Match: NewMatch(), ResponseMaxLimit: time.Hour}
			conn.setConnectedStatus(true)
			missing, err := conn.MatchReturnResponses(t.Context(), "pending", 1)
			require.NoError(t, err, "a live socket must accept a match")
			confirmed, err := conn.MatchReturnResponses(t.Context(), "confirmed", 1)
			require.NoError(t, err, "a live socket must accept another match")
			require.NoError(t, conn.RequireMatchWithData("confirmed", []byte("ack")), "reply must be routed before retirement")
			partial, err := conn.MatchReturnResponses(t.Context(), "partial", 2)
			require.NoError(t, err, "a live socket must accept a match for two replies")
			require.NoError(t, conn.RequireMatchWithData("partial", []byte("received")), "the first reply must be routed before retirement")
			require.NoError(t, conn.Shutdown(), "managed socket must retire")
			synctest.Wait()
			require.Len(t, missing, 1, "retirement must release a pending match before its timeout")
			assert.ErrorIs(t, (<-missing).Err, ErrNotConnected, "a pending match should report retirement")
			assert.False(t, conn.IncomingWithData("pending", nil), "retirement should remove the pending match")
			require.Len(t, confirmed, 1, "a delivered reply must survive retirement")
			reply := <-confirmed
			require.NoError(t, reply.Err, "retirement must preserve a matched reply")
			assert.Equal(t, [][]byte{[]byte("ack")}, reply.Responses, "the matched reply should reach its caller")
			require.Len(t, partial, 1, "retirement must release a partly answered match")
			reply = <-partial
			assert.ErrorIs(t, reply.Err, ErrNotConnected, "an incomplete match should report retirement")
			assert.Equal(t, [][]byte{[]byte("received")}, reply.Responses, "the caller should retain replies received before retirement")
			_, err = conn.MatchReturnResponses(t.Context(), "late", 1)
			assert.ErrorIs(t, err, ErrNotConnected, "a retired socket should reject new matches")
		})
	})

	conn := connection{Match: NewMatch()}
	_, err := conn.MatchReturnResponses(t.Context(), nil, 0)
	require.ErrorIs(t, err, errInvalidBufferSize)

	ch, err := conn.MatchReturnResponses(t.Context(), nil, 1)
	require.NoError(t, err)

	require.ErrorIs(t, (<-ch).Err, ErrSignatureTimeout)
	conn.ResponseMaxLimit = time.Second

	ch, err = conn.MatchReturnResponses(t.Context(), nil, 1)
	require.NoError(t, err)

	exp := []byte("test")
	require.True(t, conn.Match.IncomingWithData(nil, exp))
	resp := <-ch
	require.NoError(t, resp.Err)
	require.NotEmpty(t, resp.Responses, "must have response data")
	assert.Equal(t, exp, resp.Responses[0])
}

func TestWithWriteAdmission(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                     string
		managed, reject, written bool
	}{
		{name: "managed accepts", managed: true, written: true},
		{name: "managed rejects", managed: true, reject: true},
		{name: "legacy write", reject: true, written: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			conn := &connection{}
			conn.setConnectedStatus(true)
			if tc.managed {
				conn.cancel = func() {}
			}
			var checked, written bool
			ctx := WithWriteAdmission(t.Context(), func() error {
				checked = true
				if tc.reject {
					return ErrNotConnected
				}
				return nil
			})
			err := conn.writeToConn(ctx, request.Unset, func() error {
				written = true
				return nil
			})
			if tc.written {
				assert.NoError(t, err, "an admitted write should proceed")
			} else {
				assert.ErrorIs(t, err, ErrNotConnected, "a rejected write should return the admission error")
			}
			assert.Equal(t, tc.managed, checked, "only managed connections should run the admission check")
			assert.Equal(t, tc.written, written, "only admitted requests should write")
		})
	}
}

func TestWebsocketConnectionRequireMatchWithData(t *testing.T) {
	t.Parallel()
	ws := connection{Match: NewMatch()}
	err := ws.RequireMatchWithData(0, nil)
	require.ErrorIs(t, err, ErrSignatureNotMatched)

	ch, err := ws.Match.Set(0, 1)
	require.NoError(t, err)

	err = ws.RequireMatchWithData(0, []byte("test"))
	require.NoError(t, err)
	require.Len(t, ch, 1, "must have one item in channel")
	assert.Equal(t, []byte("test"), <-ch)
}

func TestIncomingWithData(t *testing.T) {
	t.Parallel()
	ws := connection{Match: NewMatch()}
	require.False(t, ws.IncomingWithData(0, nil))

	ch, err := ws.Match.Set(0, 1)
	require.NoError(t, err)

	require.True(t, ws.IncomingWithData(0, []byte("test")))
	require.Len(t, ch, 1, "must have one item in channel")
	assert.Equal(t, []byte("test"), <-ch)
}

func TestConnectionDone(t *testing.T) {
	t.Parallel()
	conn := &connection{shutdown: make(chan struct{})}
	conn.cancel = func() { close(conn.shutdown) }
	done := conn.Done()
	select {
	case <-done:
		require.FailNow(t, "the socket's retirement signal must remain open before shutdown")
	default:
	}
	require.NoError(t, conn.Shutdown(), "Shutdown must retire the socket")
	select {
	case <-done:
	default:
		assert.Fail(t, "the retirement signal should close on shutdown")
	}
}

func TestConnectionSubscriptions(t *testing.T) {
	t.Parallel()
	ws := &connection{}
	require.Nil(t, ws.Subscriptions())
	ws.subscriptions = subscription.NewStore()
	require.NotNil(t, ws.Subscriptions())
	testsubs.EqualLists(t, ws.subscriptions.List(), ws.Subscriptions().List())
}

func TestDialNilDialer(t *testing.T) {
	t.Parallel()
	err := (&connection{}).Dial(t.Context(), nil, nil, nil)
	assert.ErrorIs(t, err, common.ErrNilPointer, "Dial should error on a nil dialer")
}

func TestDialHandshakeTimeout(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		// the server accepts connections but never answers a request, so only the handshake timeout can end the dial
		mock, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
		}))
		wc := &connection{URL: "ws" + mock.URL[len("http"):] + "/ws"}

		start := time.Now()
		err := wc.Dial(t.Context(), dialer, nil, nil)
		require.ErrorIs(t, err, os.ErrDeadlineExceeded, "Dial must time out when the upgrade is never answered")
		assert.Equal(t, 45*time.Second, time.Since(start), "Dial should give up after the default handshake timeout")
		assert.Zero(t, dialer.HandshakeTimeout, "Dial should not set a handshake timeout on the caller's dialer")

		wc.ProxyURL = "http://proxy.invalid"
		dialer.HandshakeTimeout = time.Second
		var dialled []string
		dial := dialer.NetDialContext
		dialer.NetDialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			dialled = append(dialled, addr)
			return dial(ctx, network, addr)
		}
		start = time.Now()
		err = wc.Dial(t.Context(), dialer, nil, nil)
		require.ErrorIs(t, err, os.ErrDeadlineExceeded, "Dial must time out when the proxy never answers")
		assert.Equal(t, time.Second, time.Since(start), "Dial should use the handshake timeout set on the dialer")
		assert.Nil(t, dialer.Proxy, "Dial should not set a proxy on the caller's dialer")
		assert.Equal(t, []string{"proxy.invalid:80"}, dialled, "Dial should connect through the configured proxy")
	})
}

func TestTrafficCheckInterval(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                                       string
		configured, heartbeat, peerHeartbeat, want time.Duration
		requestOnly                                bool
	}{
		{name: "subscribed route without a heartbeat", configured: time.Minute},
		{name: "periodic probe on quiet request route", configured: time.Second, heartbeat: 20 * time.Second, requestOnly: true, want: 40 * time.Second},
		{name: "server heartbeat on quiet request route", configured: time.Second, peerHeartbeat: 20 * time.Second, requestOnly: true, want: 40 * time.Second},
		{name: "server heartbeat slower than local probe", configured: time.Second, heartbeat: 2 * time.Second, peerHeartbeat: 5 * time.Second, want: 10 * time.Second},
		{name: "local probe slower than server heartbeat", configured: time.Second, heartbeat: 5 * time.Second, peerHeartbeat: 2 * time.Second, want: 10 * time.Second},
		{name: "longer configured interval", configured: time.Minute, heartbeat: 20 * time.Second, want: time.Minute},
		{name: "request only without heartbeat", configured: time.Minute, requestOnly: true},
		{name: "no configured timeout", heartbeat: time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := &connection{}
			c.probeInterval.Store(int64(tc.heartbeat))
			got := c.trafficCheckInterval(&ConnectionSetup{SubscriptionsNotRequired: tc.requestOnly, PeerHeartbeatInterval: tc.peerHeartbeat}, tc.configured)
			assert.Equal(t, tc.want, got, "the interval should reflect the setup's expected inbound traffic")
		})
	}
}

func TestObserveControlTraffic(t *testing.T) {
	t.Parallel()
	c := &connection{Traffic: make(chan struct{}, 1)}
	var received []string
	handle := c.observeControlTraffic(func(message string) error {
		received = append(received, message)
		return errDastardlyReason
	})
	require.ErrorIs(t, handle("first"), errDastardlyReason, "the control handler error must propagate")
	require.ErrorIs(t, handle("second"), errDastardlyReason, "a pending signal must allow subsequent control frames through")
	assert.Equal(t, []string{"first", "second"}, received, "the existing handler should receive both payloads")
	assert.True(t, signalReceived(c.Traffic), "control frames should count towards liveness")
}

func TestConnectionMonitorTraffic(t *testing.T) {
	t.Parallel()
	for _, stop := range []bool{false, true} {
		name := "quiet socket reports a fault"
		if stop {
			name = "retired socket releases its monitor"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				c := &connection{Traffic: make(chan struct{}, 1), shutdown: make(chan struct{}), readMessageErrors: make(chan error, 1)}
				c.setConnectedStatus(true)
				c.Traffic <- struct{}{}
				done := make(chan struct{})
				go func() {
					c.monitorTraffic(time.Second)
					close(done)
				}()
				time.Sleep(time.Second)
				synctest.Wait()
				assert.True(t, c.IsConnected(), "recent traffic should keep the socket connected")
				if stop {
					close(c.shutdown)
				}
				time.Sleep(time.Second)
				synctest.Wait()
				select {
				case <-done:
				default:
					require.FailNow(t, "the traffic monitor must exit")
				}
				if stop {
					assert.Empty(t, c.readMessageErrors, "retirement should suppress fault reporting")
					return
				}
				require.Len(t, c.readMessageErrors, 1, "the quiet socket must report a fault")
				err := <-c.readMessageErrors
				assert.ErrorIs(t, err, errTrafficTimeout, "the fault should identify the idle timeout")
				assert.ErrorIs(t, err, errConnectionFault, "the fault should trigger connection recovery")
			})
		})
	}
}

func TestReportConnectionFault(t *testing.T) {
	t.Parallel()
	t.Run("legacy socket only signals its manager", func(t *testing.T) {
		t.Parallel()
		c := &connection{readMessageErrors: make(chan error, 1)}
		c.setConnectedStatus(true)
		c.reportConnectionFault(errDastardlyReason)
		require.Len(t, c.readMessageErrors, 1, "the shared monitor must receive the read fault")
		assert.ErrorIs(t, <-c.readMessageErrors, errDastardlyReason, "the notification should retain the read error")
		assert.Nil(t, c.fault.Load(), "legacy sockets should leave recovery to the shared monitor")
	})

	t.Run("managed socket keeps its first fault and requests recovery once", func(t *testing.T) {
		t.Parallel()
		c := &connection{URL: "wss://example.invalid/private?token=test-token", readMessageErrors: make(chan error, 1), cancel: func() {}}
		c.setConnectedStatus(true)
		c.reportConnectionFault(errDastardlyReason)
		c.reportConnectionFault(errTrafficTimeout)
		require.Len(t, c.readMessageErrors, 1, "concurrent fault sources must report once")
		err := <-c.readMessageErrors
		require.NotNil(t, c.fault.Load(), "the managed socket must retain its first fault for recovery")
		assert.ErrorIs(t, *c.fault.Load(), errDastardlyReason, "the recovery scan should see the original fault")
		assert.ErrorIs(t, err, errConnectionFault, "a failed socket should request recovery")
		assert.ErrorIs(t, err, errDastardlyReason, "the fault should preserve the original cause")
		assert.NotContains(t, err.Error(), "test-token", "fault reporting should omit URL credentials")
		assert.False(t, c.IsConnected(), "the failed socket should stop accepting requests")
		c.readMessageErrors <- errDastardlyReason
		c.setConnectedStatus(true)
		c.reportConnectionFault(errTrafficTimeout)
		assert.False(t, c.IsConnected(), "a full notification channel should still leave the socket available for the recovery scan")
	})
}

func BenchmarkParseBinaryResponse(b *testing.B) {
	b.Run("gzip", func(b *testing.B) {
		payload := []byte(`{"ch":"market.btcusdt.depth.step0","ts":1700000000000,"tick":{"bids":[` + strings.Repeat(`[50000.12,1.2345],`, 64) + `[49900.0,0.5]]}}`)
		var compressed bytes.Buffer
		gw := gzip.NewWriter(&compressed)
		_, err := gw.Write(payload)
		require.NoError(b, err, "gzip Write must not error")
		require.NoError(b, gw.Close(), "gzip Close must not error")
		frame := compressed.Bytes()
		b.ReportAllocs()
		for b.Loop() {
			if _, err := parseBinaryResponse(frame); err != nil {
				b.Fatal(err)
			}
		}
	})
}
