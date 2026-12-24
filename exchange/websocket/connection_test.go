package websocket

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	testsubs "github.com/thrasher-corp/gocryptotrader/internal/testing/subscriptions"
	mockws "github.com/thrasher-corp/gocryptotrader/internal/testing/websocket"
)

func TestMatchReturnResponses(t *testing.T) {
	t.Parallel()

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

func TestConnectionFaultErrorError(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  error
		exp  string
	}{
		{name: "fault alone", err: errConnectionFault, exp: "connection fault"},
		{name: "read error", err: fmt.Errorf("%w: %w (%q)", io.ErrUnexpectedEOF, errConnectionFault, "wss://example.com/ws"), exp: `unexpected EOF: connection fault ("wss://example.com/ws")`},
		{name: "read timeout", err: fmt.Errorf("%w: %w (%q)", &net.OpError{Op: "read", Net: "tcp", Err: os.ErrDeadlineExceeded}, errConnectionFault, "wss://example.com/ws"), exp: `read tcp: i/o timeout: connection fault ("wss://example.com/ws")`},
		{name: "read on a closed connection", err: fmt.Errorf("%w: %w (%q)", &net.OpError{Op: "read", Net: "tcp", Err: net.ErrClosed}, errConnectionFault, "wss://example.com/ws"), exp: `read tcp: use of closed network connection: connection fault ("wss://example.com/ws")`},
		{name: "peer closed normally", err: fmt.Errorf("%w: %w (%q)", &gws.CloseError{Code: gws.CloseNormalClosure, Text: "bye"}, errConnectionFault, "wss://example.com/ws"), exp: `websocket: close 1000 (normal): bye: connection fault ("wss://example.com/ws")`},
		{name: "peer closed normally without a reason", err: fmt.Errorf("%w: %w (%q)", &gws.CloseError{Code: gws.CloseNormalClosure}, errConnectionFault, "wss://example.com/ws"), exp: `websocket: close 1000 (normal): connection fault ("wss://example.com/ws")`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fault := &connectionFaultError{connection: &connection{URL: "wss://example.com/ws"}, err: tc.err}
			assert.Equal(t, tc.exp, fault.Error(), "Error should return the text of the error it holds alone")
		})
	}
}

func TestConnectionFaultErrorUnwrap(t *testing.T) {
	t.Parallel()
	timeout := &net.OpError{Op: "read", Net: "tcp", Err: os.ErrDeadlineExceeded}
	closed := &net.OpError{Op: "read", Net: "tcp", Err: net.ErrClosed}
	normalClose := &gws.CloseError{Code: gws.CloseNormalClosure, Text: "bye"}
	for _, tc := range []struct {
		name  string
		err   error
		chain []error
		op    *net.OpError
	}{
		{name: "fault alone", err: errConnectionFault, chain: []error{errConnectionFault}},
		{name: "read error", err: fmt.Errorf("%w: %w (%q)", io.ErrUnexpectedEOF, errConnectionFault, "wss://example.com/ws"), chain: []error{io.ErrUnexpectedEOF, errConnectionFault}},
		{name: "read timeout", err: fmt.Errorf("%w: %w (%q)", timeout, errConnectionFault, "wss://example.com/ws"), chain: []error{os.ErrDeadlineExceeded, errConnectionFault}, op: timeout},
		{name: "read on a closed connection", err: fmt.Errorf("%w: %w (%q)", closed, errConnectionFault, "wss://example.com/ws"), chain: []error{net.ErrClosed, errConnectionFault}, op: closed},
		{name: "peer closed normally", err: fmt.Errorf("%w: %w (%q)", normalClose, errConnectionFault, "wss://example.com/ws"), chain: []error{normalClose, errConnectionFault}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fault := &connectionFaultError{connection: &connection{URL: "wss://example.com/ws"}, err: tc.err}
			assert.Same(t, tc.err, fault.Unwrap(), "Unwrap should return the error it holds")
			for _, target := range tc.chain {
				assert.ErrorIsf(t, fault, target, "the fault should match %v through Unwrap", target)
			}
			var op *net.OpError
			if tc.op == nil {
				assert.NotErrorAs(t, fault, &op, "the fault should hold no network operation error")
				return
			}
			require.ErrorAs(t, fault, &op, "the fault must hold the network operation error through Unwrap")
			assert.Same(t, tc.op, op, "the fault should hold the network operation error it was given")
		})
	}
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
