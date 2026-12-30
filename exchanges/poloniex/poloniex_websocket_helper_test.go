package poloniex

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"

	gws "github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	mockws "github.com/thrasher-corp/gocryptotrader/internal/testing/websocket"
)

// newTestExchange returns an exchange with a name of its own, as the orderbook store is global
func newTestExchange(t *testing.T) *Exchange {
	t.Helper()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Test instance Setup must not error")
	ex.Name = t.Name()
	return ex
}

// mockRequest is a request that a mock venue receives
type mockRequest struct {
	ID string `json:"id"`
	SubscriptionPayload
}

// acceptance returns Poloniex's reply to a request for symbols that it knows
func acceptance(operation, channel string, symbols ...string) string {
	return fmt.Sprintf(`{"event":%q,"channel":%q,"symbols":[%s]}`, operation, channel, `"`+strings.Join(symbols, `","`)+`"`)
}

// connectMockVenue connects the websocket that messageFilter names to an in-memory venue, which sends back the frames that
// answer returns for each request. The returned function sends more, once the venue has had a request.
func connectMockVenue(t *testing.T, ex *Exchange, messageFilter string, answer func(*mockRequest) []string) (conn websocket.Connection, push func(frames ...string)) {
	t.Helper()
	conn, err := ex.Websocket.CreateTestConnection(messageFilter)
	require.NoError(t, err, "CreateTestConnection must not error")
	var venue *gws.Conn
	push = func(frames ...string) {
		for _, frame := range frames {
			assert.NoError(t, venue.WriteMessage(gws.TextMessage, []byte(frame)), "WriteMessage should not error")
		}
	}
	server, dialer := mockws.NewTestServer(t, mockws.CurryWsMockUpgrader(t, func(tb testing.TB, message []byte, c *gws.Conn) error {
		tb.Helper()
		venue = c
		if requests := ex.requestsOn(conn); !assert.False(tb, requests.sendMtx.TryLock(), "a request should hold its connection's send lock while unanswered") {
			requests.sendMtx.Unlock()
		}
		var request *mockRequest
		if err := json.Unmarshal(message, &request); err != nil {
			return err
		}
		push(answer(request)...)
		return nil
	}))
	conn.SetURL("ws" + server.URL[len("http"):])
	require.NoError(t, conn.Dial(t.Context(), dialer, nil, nil), "Dial must not error")
	require.NoError(t, ex.Websocket.TrackTestConnection(messageFilter, conn), "TrackTestConnection must not error")
	handler := ex.wsHandleData
	if messageFilter == connFuturesPublic || messageFilter == connFuturesPrivate {
		handler = ex.wsFuturesHandleData
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel() // A connection can outlive the context it was made with
	ex.Websocket.Wg.Add(1)
	go ex.Websocket.Reader(ctx, conn, handler)
	t.Cleanup(func() {
		assert.NoError(t, conn.Shutdown(), "Shutdown should not error")
		ex.Websocket.Wg.Wait()
		// An orderbook refresh or a manager's monitor still waiting when the fake clock stops would abort the package
		synctest.Sleep(orderbookRefreshDelay + config.DefaultConnectionMonitorDelay)
	})
	return conn, push
}

func TestSetupWebsocketSupportsMultiConnectionManagement(t *testing.T) {
	server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler)
	}))
	server.Start()

	e := new(Exchange)
	require.NoError(t, testexch.Setup(e), "Test instance Setup must not error")

	wsURL := "ws" + strings.TrimPrefix(server.URL, "http")
	err := e.Websocket.SetAllConnectionURLs(wsURL)
	require.NoError(t, err, "SetAllConnectionURLs must not error for Poloniex")

	testexch.SetupWebsocket(t, e)
	t.Cleanup(func() {
		if e.Websocket.IsConnected() {
			assert.NoError(t, e.Websocket.Shutdown(), "Websocket shutdown should not error")
		}
	})

	assert.Empty(t, e.Features.Subscriptions, "Features.Subscriptions should be cleared by SetupWebsocket")
	assert.True(t, e.Websocket.IsConnected(), "Websocket manager should be connected after SetupWebsocket")

	for _, messageFilter := range []string{connSpotPublic, connSpotPrivate, connFuturesPublic, connFuturesPrivate} {
		conn, connErr := e.Websocket.GetConnection(messageFilter)
		require.NoErrorf(t, connErr, "GetConnection must not error for message filter %s", messageFilter)
		assert.Equalf(t, wsURL, conn.GetURL(), "Connection URL should be redirected for message filter %s", messageFilter)
		assert.Emptyf(t, conn.Subscriptions().List(), "Connection subscriptions should remain empty for message filter %s", messageFilter)
	}
}
