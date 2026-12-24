package websocket

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	testsubs "github.com/thrasher-corp/gocryptotrader/internal/testing/subscriptions"
	mockws "github.com/thrasher-corp/gocryptotrader/internal/testing/websocket"
	"github.com/thrasher-corp/gocryptotrader/log"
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

// sendTimedRequest is a request that carries the time it is sent
type sendTimedRequest struct {
	RequestID int64     `json:"reqid"`
	SentAt    time.Time `json:"sentAt"`
}

// StampSendTime returns a copy of the request carrying the time it is sent
func (r *sendTimedRequest) StampSendTime(t time.Time) any {
	stamped := *r
	stamped.SentAt = t
	return &stamped
}

// unmarshalableSendTimedRequest is a request that carries the time it is sent and cannot be marshalled
type unmarshalableSendTimedRequest struct {
	RequestID int64    `json:"reqid"`
	Updates   chan int `json:"updates"`
}

// StampSendTime returns the request, which cannot be marshalled whatever its send time
func (r *unmarshalableSendTimedRequest) StampSendTime(time.Time) any {
	return r
}

func TestSendTimeStamper(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		mock, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler) }))
		const wait = time.Second
		wc := &connection{
			URL:              "ws" + mock.URL[len("http"):] + "/ws",
			ResponseMaxLimit: time.Minute,
			Match:            NewMatch(),
			RateLimit:        request.NewWeightedRateLimitByDuration(wait),
		}
		require.NoError(t, wc.Dial(t.Context(), dialer, http.Header{}, nil), "Dial must not error")
		// the bubble waits for every goroutine, including the reader below and the mock server's handler, which only
		// return once the connection closes
		t.Cleanup(func() { assert.NoError(t, wc.Shutdown(), "Shutdown should not error") })
		echoes := make(chan sendTimedRequest, 3)
		go func() {
			for {
				resp := wc.ReadMessage()
				if resp.Raw == nil {
					return
				}
				var echoed sendTimedRequest
				if assert.NoError(t, json.Unmarshal(resp.Raw, &echoed), "echoed request should decode") {
					wc.Match.IncomingWithData(echoed.RequestID, resp.Raw)
					echoes <- echoed
				}
			}
		}()

		// The first request takes the rate limit's only token, so each later one waits a second for the next
		first := &sendTimedRequest{RequestID: 1}
		_, err := wc.SendMessageReturnResponse(t.Context(), request.Unset, first.RequestID, first)
		require.NoError(t, err, "SendMessageReturnResponse must not error")
		second := &sendTimedRequest{RequestID: 2}
		_, err = wc.SendMessageReturnResponse(t.Context(), request.Unset, second.RequestID, second)
		require.NoError(t, err, "SendMessageReturnResponse must not error")
		third := &sendTimedRequest{RequestID: 3}
		require.NoError(t, wc.SendJSONMessage(t.Context(), request.Unset, third), "SendJSONMessage must not error")

		// The rate limit has no token to spare, so only a payload refused before its rate limit wait fails to marshal
		_, err = wc.SendMessageReturnResponse(request.WithDelayNotAllowed(t.Context()), request.Unset, int64(4), &unmarshalableSendTimedRequest{RequestID: 4})
		assert.ErrorContains(t, err, "error marshaling json", "SendMessageReturnResponse should refuse a payload it cannot marshal before its rate limit wait")

		// Every echo is read before the bubble ends, since the mock server sleeps before each one and the bubble's time
		// stops once this function returns
		sent := make(map[int64]time.Time, 3)
		for range 3 {
			echoed := <-echoes
			sent[echoed.RequestID] = echoed.SentAt
		}
		assert.WithinDuration(t, sent[1].Add(wait), sent[2], time.Millisecond, "SendMessageReturnResponse should send a payload stamped once its rate limit wait is over")
		assert.WithinDuration(t, sent[2].Add(wait), sent[3], time.Millisecond, "SendJSONMessage should send a payload stamped once its rate limit wait is over")
		assert.Equal(t, &sendTimedRequest{RequestID: 2}, second, "SendMessageReturnResponse should leave the payload it was given unchanged")
		assert.Equal(t, &sendTimedRequest{RequestID: 3}, third, "SendJSONMessage should leave the payload it was given unchanged")
	})
}

func TestConnectionWriteMessage(t *testing.T) {
	// Not parallel: the verbose cases set the process-wide log config and log hook
	type frame struct {
		messageType int
		data        []byte
	}
	frames := make(chan frame, 1)
	stopped, handled := make(chan struct{}), make(chan struct{})
	mock, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(handled)
		c, err := new(gws.Upgrader).Upgrade(w, r, nil)
		if !assert.NoError(t, err, "Upgrade should not error") {
			return
		}
		defer c.Close()
		for {
			messageType, data, err := c.ReadMessage()
			if err != nil {
				return
			}
			select {
			case frames <- frame{messageType, data}:
			case <-stopped:
				return
			}
		}
	}))
	// The server does not wait for a handler whose connection it upgraded, so one waiting on a frame nothing receives
	// would outlive the test
	t.Cleanup(func() { close(stopped) })
	streamURL := "ws" + mock.URL[len("http"):] + "/ws"
	exchangeName := t.Name()
	wc := &connection{ExchangeName: exchangeName, URL: streamURL + "?listenKey=placeholder", Match: NewMatch()}
	require.NoError(t, wc.Dial(t.Context(), dialer, http.Header{}, nil), "Dial must not error")
	t.Cleanup(func() {
		if wc.IsConnected() {
			assert.NoError(t, wc.Shutdown(), "Shutdown should not error")
		}
	})
	received := func(t *testing.T) frame {
		t.Helper()
		select {
		case f := <-frames:
			return f
		case <-time.After(time.Minute):
			require.FailNow(t, "the server must receive the message written")
			return frame{}
		}
	}

	type logEntry struct{ header, subLogger, message string }
	var logMu sync.Mutex
	var logged []logEntry
	require.NoError(t, log.SetGlobalLogConfig(log.GenDefaultSettings()), "SetGlobalLogConfig must not error")
	require.NoError(t, log.SetupGlobalLogger(t.Name(), false), "SetupGlobalLogger must not error")
	log.SetCustomLogHook(func(header, subLogger string, a ...any) bool {
		logMu.Lock()
		logged = append(logged, logEntry{header, subLogger, fmt.Sprint(a...)})
		logMu.Unlock()
		return true
	})
	t.Cleanup(func() {
		log.SetCustomLogHook(nil)
		assert.NoError(t, log.SetGlobalLogConfig(&log.Config{}), "SetGlobalLogConfig should not error")
	})
	logs := func() []logEntry {
		logMu.Lock()
		defer logMu.Unlock()
		return slices.Clone(logged)
	}

	for _, tc := range []struct {
		name           string
		messageType    int
		data           []byte
		verbose        bool
		verboseRequest bool
	}{
		{name: "text", messageType: gws.TextMessage, data: []byte(`{"op":"ping"}`)},
		{name: "binary", messageType: gws.BinaryMessage, data: []byte{0x00, 0xff, 0x10}},
		{name: "verbose connection", messageType: gws.TextMessage, data: []byte(`{"op":"subscribe"}`), verbose: true},
		{name: "verbose request", messageType: gws.TextMessage, data: []byte(`{"op":"unsubscribe"}`), verboseRequest: true},
	} {
		// The cases share the connection and the log, so they run in order
		t.Run(tc.name, func(t *testing.T) {
			before := len(logs())
			wc.Verbose = tc.verbose
			ctx := t.Context()
			if tc.verboseRequest {
				ctx = request.WithVerbose(ctx)
			}
			want := frame{tc.messageType, slices.Clone(tc.data)}
			require.NoError(t, wc.writeMessage(ctx, tc.messageType, tc.data), "writeMessage must not error")
			assert.Equal(t, want, received(t), "writeMessage should write the message as given")
			written := logs()[before:]
			if tc.verbose || tc.verboseRequest {
				assert.Equal(t, []logEntry{{"[DEBUG]", "WEBSOCKET", exchangeName + " " + streamURL + ": Sending message: " + string(want.data)}}, written, "writeMessage should log a verbose write's message as text to the websocket logger, naming the connection's URL without its query")
			} else {
				assert.Empty(t, written, "writeMessage should not log a write that is not verbose")
			}
		})
	}

	t.Run("closed connection", func(t *testing.T) {
		require.NoError(t, wc.Shutdown(), "Shutdown must not error")
		assert.Error(t, wc.writeMessage(t.Context(), gws.TextMessage, []byte(`{"op":"ping"}`)), "writeMessage should return the error of a write to a closed connection")
		select {
		case <-handled:
		case <-time.After(time.Minute):
			require.FailNow(t, "the server must stop reading once the connection closes")
		}
		assert.Empty(t, frames, "writeMessage should write each message once")
	})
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
