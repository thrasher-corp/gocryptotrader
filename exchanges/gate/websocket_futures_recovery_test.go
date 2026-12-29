package gate

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	mockws "github.com/thrasher-corp/gocryptotrader/internal/testing/websocket"
)

func TestFuturesAccountSubscriptionRecovery(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, refusedLogin, unavailableLabel string
		refuseSignatureOn                    string
		withdraw, usdtStartsReady            bool
	}{
		{name: "refused spot login", refusedLogin: "spot.login"},
		{name: "refused futures login", refusedLogin: "futures.login"},
		{name: "account lookup outage alone"},
		{name: "unfunded BTC settlement", unavailableLabel: "USER_NOT_FOUND", usdtStartsReady: true},
		{name: "key lacks futures account access", unavailableLabel: "FORBIDDEN"},
		{name: "warm account with a refused channel signature", refusedLogin: "futures.login", refuseSignatureOn: "both"},
		{name: "only the USDT channel signature is refused", refuseSignatureOn: "/usdt"},
		{name: "only the BTC channel signature is refused", refuseSignatureOn: "/btc"},
		{name: "disable and re-enable private feeds", withdraw: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			venue := &futuresRecoveryVenue{
				refusedLogin: tc.refusedLogin, refuseSignatureOn: tc.refuseSignatureOn, unavailableLabel: tc.unavailableLabel,
				seen: map[string]map[string]int{"20011": {}, "20012": {}},
			}
			if tc.usdtStartsReady || tc.refuseSignatureOn != "" {
				venue.usdtReady.Store(true)
			}
			if tc.refuseSignatureOn != "" {
				venue.btcReady.Store(true)
			}
			ex := venue.setupExchange(t)
			err := ex.Websocket.Connect(t.Context())
			if tc.refusedLogin != "" {
				require.ErrorContains(t, err, "REFUSED", "Connect must report the login refusal")
			}
			if tc.unavailableLabel != "" {
				require.NoError(t, err, "an unavailable futures account must not fail Connect")
				require.True(t, ex.Websocket.CanUseAuthenticatedEndpoints(), "healthy authenticated routes must remain ready")
				_, err := ex.Websocket.GetConnection(futuresAccountFilter(asset.CoinMarginedFutures))
				require.ErrorIs(t, err, websocket.ErrNotConnected, "the unavailable BTC account must not have a socket")
				_, err = ex.Websocket.GetConnection(futuresAccountFilter(asset.USDTMarginedFutures))
				if tc.usdtStartsReady {
					require.NoError(t, err, "the available USDT account must have a socket")
				} else {
					require.ErrorIs(t, err, websocket.ErrNotConnected, "the unavailable USDT account must not have a socket")
				}

				atConnect := venue.lookups.Load()
				require.Eventually(t, func() bool { return venue.lookups.Load() > atConnect }, 5*time.Second, 10*time.Millisecond, "the monitor must keep trying the account lookup")
				require.NoError(t, ex.Websocket.FlushChannels(t.Context()), "an unavailable futures account must not fail a channel refresh")
				assert.True(t, ex.Websocket.CanUseAuthenticatedEndpoints(), "a refresh during account lookup should preserve authentication readiness")
			}
			public := make(map[asset.Item]websocket.Connection)
			for _, a := range []asset.Item{asset.Spot, asset.USDTMarginedFutures, asset.CoinMarginedFutures} {
				conn, err := ex.Websocket.GetConnection(a)
				require.NoError(t, err, "the public connection must survive the outage")
				public[a] = conn
			}
			require.Eventually(t, func() bool {
				select {
				case data := <-ex.Websocket.DataHandler.C:
					_, ok := data.Data.([]ticker.Price)
					return ok
				default:
					return false
				}
			}, 2*time.Second, time.Millisecond, "a public futures ticker must arrive during the outage")

			expected := []string{futuresOrdersChannel, futuresUserTradesChannel, futuresLiquidatesChannel, futuresAutoDeleveragesChannel, futuresAutoPositionCloseChannel, futuresBalancesChannel, futuresReduceRiskLimitsChannel}
			if tc.withdraw {
				ex.Websocket.SetAuthenticatedWebsocketSupport(false)
				require.NoError(t, ex.Websocket.FlushChannels(t.Context()), "disabling before a private dial must release pending work")
				atDisable := venue.lookups.Load()
				assert.Never(t, func() bool { return venue.lookups.Load() != atDisable }, initialFuturesAccountRetry+300*time.Millisecond, 50*time.Millisecond, "the monitor should stop account lookups while support is disabled")
				venue.usdtReady.Store(true)
				ex.Websocket.SetAuthenticatedWebsocketSupport(true)
				require.NoError(t, ex.Websocket.FlushChannels(t.Context()), "re-enabling must schedule missing account IDs without failing the refresh")
			}
			if tc.refuseSignatureOn != "" {
				require.ErrorIs(t, err, request.ErrAuthRequestFailed, "Connect must identify the refused signature")
				require.ErrorContains(t, err, "authentication fail", "Connect must preserve the refused subscription error")
				require.False(t, ex.Websocket.CanUseAuthenticatedEndpoints(), "the refused signature must prevent authenticated use")

				accountSockets := make(map[asset.Item]websocket.Connection)
				paths := map[asset.Item]string{asset.USDTMarginedFutures: "/usdt", asset.CoinMarginedFutures: "/btc"}
				for a := range paths {
					conn, err := ex.Websocket.GetConnection(futuresAccountFilter(a))
					require.NoErrorf(t, err, "%s account channels must have a socket", a)
					accountSockets[a] = conn
				}
				pairs, err := ex.GetEnabledPairs(asset.USDTMarginedFutures)
				require.NoError(t, err, "enabled pairs must be available")
				require.NotEmpty(t, pairs, "the account must have an enabled pair")
				available, err := ex.GetAvailablePairs(asset.USDTMarginedFutures)
				require.NoError(t, err, "listed pairs must be available")
				other := available.Remove(pairs[0])
				require.NotEmpty(t, other, "another contract must be available")
				require.NoError(t, ex.CurrencyPairs.StorePairs(asset.USDTMarginedFutures, currency.Pairs{other[0]}, true), "the first contract must change")
				require.ErrorContains(t, ex.Websocket.FlushChannels(t.Context()), "failed to authenticate", "the refused signature must remain pending")
				for a, original := range accountSockets {
					current, err := ex.Websocket.GetConnection(futuresAccountFilter(a))
					require.NoErrorf(t, err, "a pair change must keep the %s account socket open", a)
					assert.Samef(t, original, current, "the %s account socket should be unchanged", a)
					want := len(expected)
					if tc.refuseSignatureOn == "both" || tc.refuseSignatureOn == paths[a] {
						want--
					}
					assert.Equalf(t, want, current.Subscriptions().Len(), "all accepted %s channels should remain active", a)
					for _, sub := range current.Subscriptions().List() {
						assert.Emptyf(t, sub.Pairs, "%s should not report a stale contract", sub.Channel)
					}
				}
				assert.False(t, ex.Websocket.CanUseAuthenticatedEndpoints(), "the outstanding signature should still block authenticated use")
			} else {
				venue.usdtReady.Store(true)
				require.Eventually(t, func() bool {
					venue.mu.Lock()
					defer venue.mu.Unlock()
					return len(venue.seen["20011"]) == len(expected) && len(venue.seen["20012"]) == 0
				}, 8*time.Second, 10*time.Millisecond, "USDT must recover independently of BTC and the refused login")
			}
			venue.btcReady.Store(true)
			venue.loginReady.Store(true)
			require.Eventually(t, func() bool {
				venue.mu.Lock()
				defer venue.mu.Unlock()
				return len(venue.seen["20011"]) == len(expected) && len(venue.seen["20012"]) == len(expected) && ex.Websocket.CanUseAuthenticatedEndpoints()
			}, 12*time.Second, 10*time.Millisecond, "BTC and authenticated requests must recover")
			venue.mu.Lock()
			for id, channels := range venue.seen {
				for _, ch := range expected {
					assert.Equalf(t, 1, channels[ch], "%s should subscribe to %s once", id, ch)
				}
			}
			venue.mu.Unlock()
			for a, original := range public {
				current, err := ex.Websocket.GetConnection(a)
				require.NoError(t, err, "public connection must still be available")
				assert.Same(t, original, current, "recovery should preserve the original public connection")
				if a != asset.Spot {
					var channels []string
					for _, sub := range current.Subscriptions().List() {
						channels = append(channels, sub.Channel)
					}
					assert.Contains(t, channels, futuresPositionsChannel, "positions should use the original socket")
					assert.Contains(t, channels, futuresAutoOrdersChannel, "autoorders should use the original socket")
				}
			}
			if tc.withdraw {
				ex.Websocket.SetAuthenticatedWebsocketSupport(false)
				err := ex.Websocket.FlushChannels(t.Context())
				require.NoError(t, err, "withdrawal must release the recovered accounts cleanly")
				for _, a := range []asset.Item{asset.CoinMarginedFutures, asset.USDTMarginedFutures} {
					_, err := ex.Websocket.GetConnection(futuresAccountFilter(a))
					assert.ErrorIs(t, err, websocket.ErrNotConnected, "the private socket should be released")
					got, err := ex.Websocket.GetConnection(a)
					require.NoError(t, err, "the original public socket must remain available")
					assert.Same(t, public[a], got, "withdrawing access should preserve public connections")
				}
			}
		})
	}

	t.Run("credentials Gate refuses keep the public feeds", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name            string
			stored, request *accounts.Credentials
		}{
			{name: "no stored keys", stored: &accounts.Credentials{}},
			{name: "stored key without its secret", stored: &accounts.Credentials{Key: "mock-api-key"}},
			{name: "stored placeholder secret", stored: &accounts.Credentials{Key: "mock-api-key", Secret: config.DefaultAPISecret}},
			{name: "request key without its secret", request: &accounts.Credentials{Key: "mock-api-key"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				venue := &futuresRecoveryVenue{seen: map[string]map[string]int{"20011": {}, "20012": {}}}
				venue.usdtReady.Store(true)
				venue.btcReady.Store(true)
				ex := venue.setupExchange(t)
				ex.prepareFuturesUserIDs(t.Context())
				lookups := venue.lookups.Load()
				ctx := t.Context()
				if tc.stored != nil {
					ex.SetCredentials(tc.stored)
				}
				if tc.request != nil {
					ctx = accounts.DeployCredentialsToContext(ctx, tc.request)
				}
				// Logins fail locally without a usable secret, so only a subscription failure is ruled out
				assert.NotErrorIs(t, ex.Websocket.Connect(ctx), websocket.ErrSubscriptionFailure, "Connect should not fail subscription generation")
				for _, a := range []asset.Item{asset.Spot, asset.USDTMarginedFutures, asset.CoinMarginedFutures} {
					_, err := ex.Websocket.GetConnection(a)
					assert.NoErrorf(t, err, "%s public connection should survive unusable credentials", a)
				}
				assert.Never(t, func() bool {
					for _, a := range []asset.Item{asset.USDTMarginedFutures, asset.CoinMarginedFutures} {
						if _, err := ex.Websocket.GetConnection(futuresAccountFilter(a)); err == nil {
							return true
						}
					}
					return venue.lookups.Load() != lookups
				}, 300*time.Millisecond, 10*time.Millisecond, "no account socket or account lookup should follow unusable credentials")
			})
		}
	})
}

// futuresRecoveryVenue controls the account and login outages independently and records each signed channel on the wire.
func TestMixedFuturesSignatureRecovery(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, path string
		asset      asset.Item
	}{
		{name: "coin margined market", path: "/btc", asset: asset.CoinMarginedFutures},
		{name: "USDT margined market and API", path: "/usdt", asset: asset.USDTMarginedFutures},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			venue := &futuresRecoveryVenue{
				refuseMarketSignatureOn: tc.path,
				seen:                    map[string]map[string]int{"20011": {}, "20012": {}},
			}
			venue.usdtReady.Store(true)
			venue.btcReady.Store(true)
			ex := venue.setupExchange(t)
			require.ErrorIs(t, ex.Websocket.Connect(t.Context()), request.ErrAuthRequestFailed, "the rejected signed market request must be reported")
			public, err := ex.Websocket.GetConnection(tc.asset)
			require.NoError(t, err, "public market socket must remain connected")
			assert.True(t, ex.Websocket.CanUseAuthenticatedEndpoints(), "a signed market channel refusal should not invalidate successful login")
			atConnect := venue.marketRefusals.Load()
			require.Positive(t, atConnect, "the venue must receive refused signed requests")
			require.Eventually(t, func() bool {
				return venue.marketRefusals.Load() > atConnect
			}, 3*time.Second, 10*time.Millisecond, "monitor must retry refused signed market channels")
			venue.loginReady.Store(true)
			require.Eventually(t, func() bool {
				var positions, autoorders bool
				for _, sub := range public.Subscriptions().List() {
					if sub.Channel == futuresPositionsChannel {
						positions = true
					}
					if sub.Channel == futuresAutoOrdersChannel {
						autoorders = true
					}
				}
				return positions && autoorders
			}, 5*time.Second, 10*time.Millisecond, "both signed channels must recover on the existing market socket")
			for _, sub := range public.Subscriptions().List() {
				if sub.Channel == futuresPositionsChannel || sub.Channel == futuresAutoOrdersChannel {
					assert.True(t, sub.Authenticated, "signed channels should be marked authenticated")
				}
			}
			current, err := ex.Websocket.GetConnection(tc.asset)
			require.NoError(t, err, "public route must remain connected")
			assert.Same(t, public, current, "recovering signed channels should not replace the public socket")
			assert.True(t, ex.Websocket.CanUseAuthenticatedEndpoints(), "authenticated API readiness should be retained")
		})
	}
}

func TestOptionsAccountSubscriptionRecovery(t *testing.T) {
	t.Parallel()
	for _, refusedLogin := range []string{"", "spot.login"} {
		name := "account lookup alone"
		if refusedLogin != "" {
			name = "account lookup and spot login refused"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			venue := &futuresRecoveryVenue{
				refusedLogin: refusedLogin, unavailableLabel: "FORBIDDEN", options: true,
				seen: map[string]map[string]int{"20011": {}, "20012": {}, "30001": {}},
			}
			venue.usdtReady.Store(true)
			venue.btcReady.Store(true)
			ex := venue.setupExchange(t)
			err := ex.Websocket.Connect(t.Context())
			if refusedLogin == "" {
				require.NoError(t, err, "unavailable options account must not fail Connect")
			} else {
				require.ErrorContains(t, err, "REFUSED", "Connect must report the spot login failure")
			}
			public := make(map[asset.Item]websocket.Connection)
			for _, a := range []asset.Item{asset.Spot, asset.USDTMarginedFutures, asset.CoinMarginedFutures, asset.Options} {
				conn, err := ex.Websocket.GetConnection(a)
				require.NoError(t, err, "public socket must survive the options account refusal")
				public[a] = conn
			}
			require.NotZero(t, venue.optionLookups.Load(), "Connect must attempt the private account lookup")
			venue.optionsReady.Store(true)
			venue.loginReady.Store(true)
			require.Eventually(t, func() bool {
				venue.mu.Lock()
				defer venue.mu.Unlock()
				return venue.seen["30001"][optionsUserTradesChannel] > 0 && venue.seen["30001"][optionsBalancesChannel] > 0
			}, 5*time.Second, 10*time.Millisecond, "monitor must recover both signed options channels")
			for a, original := range public {
				conn, err := ex.Websocket.GetConnection(a)
				require.NoError(t, err, "public socket must remain tracked")
				assert.Same(t, original, conn, "recovery should preserve the public socket")
			}
		})
	}
}

type futuresRecoveryVenue struct {
	refusedLogin, unavailableLabel  string
	refuseSignatureOn               string
	refuseMarketSignatureOn         string
	marketRefusals                  atomic.Int64
	options                         bool
	optionsReady                    atomic.Bool
	optionLookups                   atomic.Int64
	usdtReady, btcReady, loginReady atomic.Bool
	lookups                         atomic.Int64
	mu                              sync.Mutex
	seen                            map[string]map[string]int
}

func (v *futuresRecoveryVenue) setupExchange(t *testing.T) *Exchange {
	t.Helper()
	rest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v.lookups.Add(1)
		switch r.URL.Path {
		case "/api/v4/options/accounts":
			v.optionLookups.Add(1)
			if v.optionsReady.Load() {
				_, _ = w.Write([]byte(`{"user":30001}`))
				return
			}
		case "/api/v4/futures/usdt/accounts":
			if v.usdtReady.Load() {
				_, _ = w.Write([]byte(`{"user":20011}`))
				return
			}
		case "/api/v4/futures/btc/accounts":
			if v.btcReady.Load() {
				_, _ = w.Write([]byte(`{"user":20012}`))
				return
			}
		default:
			t.Errorf("unexpected futures account request %s", r.URL.Path)
		}
		if v.unavailableLabel == "" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if v.unavailableLabel == "FORBIDDEN" {
			w.WriteHeader(http.StatusForbidden)
		} else {
			w.WriteHeader(http.StatusBadRequest)
		}
		assert.NoError(t, json.NewEncoder(w).Encode(errorReply{Label: v.unavailableLabel}), "writing the missing account reply should succeed")
	}))
	t.Cleanup(rest.Close)

	ws := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mockws.WsMockUpgrader(t, w, r, func(tb testing.TB, msg []byte, conn *gws.Conn) error {
			tb.Helper()
			return v.handleWebsocket(tb, r.URL.Path, msg, conn)
		})
	}))
	t.Cleanup(ws.Close)
	wsURL := "ws" + strings.TrimPrefix(ws.URL, "http")
	ex := new(Exchange)
	require.NoError(t, testexch.SetupWithConfig(ex, func(cfg *config.Exchange) {
		cfg.ConnectionMonitorDelay = 100 * time.Millisecond
		cfg.API.Endpoints = map[string]string{
			exchange.RestSpot.String():              rest.URL + "/api/v4/",
			exchange.WebsocketSpot.String():         wsURL + "/spot",
			exchange.WebsocketUSDTMargined.String(): wsURL + "/usdt",
			exchange.WebsocketCoinMargined.String(): wsURL + "/btc",
			exchange.WebsocketOptions.String():      wsURL + "/options",
		}
		for a, pairStore := range cfg.CurrencyPairs.Pairs {
			pairStore.AssetEnabled = a == asset.Spot || a == asset.USDTMarginedFutures || a == asset.CoinMarginedFutures || (v.options && a == asset.Options)
		}
	}), "Gate must register the configured websockets")
	ex.Name = t.Name()
	ex.API.AuthenticatedSupport = true
	ex.API.AuthenticatedWebsocketSupport = true
	ex.SetCredentials(&accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret"})
	ex.Websocket.SetAuthenticatedWebsocketSupport(true)
	require.NoError(t, ex.SetHTTPClient(rest.Client()), "mock HTTP client must be set")
	t.Cleanup(func() {
		assert.NoError(t, ex.Websocket.Disable(), "websocket monitor should be disabled")
		done := make(chan error, 1)
		go func() { done <- ex.Websocket.Shutdown() }()
		select {
		case err := <-done:
			if err != nil {
				assert.ErrorIs(t, err, websocket.ErrNotConnected, "shutdown should release every connection")
			}
		case <-time.After(3 * time.Second):
			t.Error("websocket shutdown timed out")
		}
	})
	return ex
}

func (v *futuresRecoveryVenue) handleWebsocket(tb testing.TB, path string, msg []byte, conn *gws.Conn) error {
	tb.Helper()
	var req struct {
		wsAPIRequest
		Auth *WebsocketAuthInput `json:"auth"`
	}
	if err := json.Unmarshal(msg, &req); err != nil {
		return err
	}
	if req.Event == "api" {
		if err := json.Unmarshal(req.RawPayload, &req.Payload); err != nil {
			return err
		}
		if req.Channel == v.refusedLogin && !v.loginReady.Load() {
			return writeWsAPIResponse(conn, &req.wsAPIRequest, false, nil, json.RawMessage(`{"label":"REFUSED","message":"try again"}`))
		}
		return writeWsAPIResponse(conn, &req.wsAPIRequest, false, json.RawMessage(`{"uid":"10001"}`), nil)
	}
	if req.Event != subscribeEvent && req.Event != unsubscribeEvent {
		return nil
	}
	var payload []string
	if err := json.Unmarshal(req.RawPayload, &payload); err != nil {
		return err
	}
	switch req.Channel {
	case optionsUserTradesChannel, optionsBalancesChannel:
		if assert.NotNil(tb, req.Auth, "private options messages should be signed") {
			assert.Equal(tb, "mock-api-key", req.Auth.Key, "the signature should identify the configured credential")
			assert.NotEmpty(tb, req.Auth.Sign, "the private message should be signed")
		}
		assert.Equal(tb, "/options", path, "options account should use the options endpoint")
		if req.Channel == optionsBalancesChannel {
			assert.Equal(tb, []string{"30001"}, payload, "balances should select the options account")
		} else if assert.Len(tb, payload, 2, "user trades should select an account and contract") {
			assert.Equal(tb, "30001", payload[0], "user trades should select the options account")
			assert.Equal(tb, "XRP_USDT-20260313-1.5-C", payload[1], "user trades should select the configured option contract")
		}
	case futuresOrdersChannel, futuresUserTradesChannel, futuresLiquidatesChannel, futuresAutoDeleveragesChannel,
		futuresAutoPositionCloseChannel, futuresBalancesChannel, futuresReduceRiskLimitsChannel, futuresPositionsChannel, futuresAutoOrdersChannel:
		if assert.NotNil(tb, req.Auth, "private subscriptions and cancellations should carry a signature") {
			assert.Equal(tb, "mock-api-key", req.Auth.Key, "the signature should identify the configured credential")
			assert.NotEmpty(tb, req.Auth.Sign, "the private message should be signed")
		}
		if req.Channel != futuresPositionsChannel && req.Channel != futuresAutoOrdersChannel {
			want := []string{map[string]string{"/usdt": "20011", "/btc": "20012"}[path]}
			if req.Channel != futuresBalancesChannel {
				want = append(want, "!all")
			}
			assert.Equalf(tb, want, payload, "%s %s should cover the entire settlement", req.Event, req.Channel)
		}
	}
	if v.refuseMarketSignatureOn == path && req.Event == subscribeEvent &&
		(req.Channel == futuresPositionsChannel || req.Channel == futuresAutoOrdersChannel) && !v.loginReady.Load() {
		v.marketRefusals.Add(1)
		return conn.WriteJSON(map[string]any{"id": req.ID, "channel": req.Channel, "event": req.Event, "error": map[string]any{"code": 4, "message": "authentication fail"}})
	}
	if (v.refuseSignatureOn == "both" || v.refuseSignatureOn == path) && req.Event == subscribeEvent && req.Channel == futuresUserTradesChannel && !v.loginReady.Load() {
		return conn.WriteJSON(map[string]any{"id": req.ID, "channel": req.Channel, "event": req.Event, "error": map[string]any{"code": 4, "message": "authentication fail"}})
	}
	if req.Event == subscribeEvent && len(payload) != 0 {
		v.mu.Lock()
		if channels := v.seen[payload[0]]; channels != nil {
			wantPath := "/usdt"
			switch payload[0] {
			case "20012":
				wantPath = "/btc"
			case "30001":
				wantPath = "/options"
			}
			assert.Equal(tb, wantPath, path, "the account ID should belong to the socket's settlement")
			channels[req.Channel]++
		}
		v.mu.Unlock()
	}
	if err := conn.WriteJSON(map[string]any{"time": req.Time, "id": req.ID, "channel": req.Channel, "event": req.Event, "result": map[string]string{"status": "success"}}); err != nil {
		return err
	}
	if req.Event == subscribeEvent && req.Channel == futuresTickersChannel {
		return conn.WriteMessage(gws.TextMessage, []byte(`{"time":1541659086,"event":"update","channel":"futures.tickers","result":[{"contract":"BTC_USDT","last":"100","mark_price":"100","volume_24h_base":"2","volume_24h_quote":"200","high_24h":"110","low_24h":"90"}]}`))
	}
	return nil
}
