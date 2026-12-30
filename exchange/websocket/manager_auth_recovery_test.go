package websocket

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	mockws "github.com/thrasher-corp/gocryptotrader/internal/testing/websocket"
)

func TestAuthenticationRecoveryIntegration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                string
		mixed               bool
		dialFailure         bool
		disabled            bool
		disableAfterFailure bool
		permanent           bool
		remoteClose         bool
		signedSubscription  bool
		removeChannels      bool
		timerDriven         bool
		mixedBatch          bool
		requestOnly         bool
		unmarkedPrivate     bool
		blockedAuth         bool
		disableDuringAuth   bool
		flushPending        bool
		blockedGeneration   bool
	}{
		{name: "private login recovers"},
		{name: "disable during subscription generation suppresses private recovery", mixed: true, blockedGeneration: true, disableDuringAuth: true},
		{name: "blocked authentication never advertises availability", mixed: true, blockedAuth: true},
		{name: "disable during authentication suppresses private recovery", mixed: true, blockedAuth: true, disableDuringAuth: true},
		{name: "flush while authentication pending preserves public", mixed: true, removeChannels: true, flushPending: true},
		{name: "unmarked mixed private subscriptions wait for login", mixed: true, unmarkedPrivate: true},
		{name: "mixed batches authenticate independently", mixed: true, mixedBatch: true},
		{name: "request-only connection recovers", requestOnly: true},
		{name: "monitor retries private login", timerDriven: true},
		{name: "private refusal and remote close preserve public", remoteClose: true},
		{name: "refused signed subscription and remote close preserve public", remoteClose: true, signedSubscription: true},
		{name: "removed private channels stay removed", removeChannels: true},
		{name: "private dial recovers", dialFailure: true},
		{name: "mixed login recovers on public connection", mixed: true},
		{name: "permanent private refusal preserves public", permanent: true},
		{name: "permanent mixed refusal preserves public", mixed: true, permanent: true},
		{name: "configuration disables private attempts", disabled: true},
		{name: "explicit disable stops pending retries", disableAfterFailure: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server, dialer := mockws.NewTestServer(t, mockws.CurryWsMockUpgrader(t, func(_ testing.TB, _ []byte, conn *gws.Conn) error {
				return conn.Close()
			}))
			manager := NewManager()

			setup := newDefaultSetup()
			setup.UseMultiConnectionManagement = true
			setup.Features.Unsubscribe = tc.flushPending
			setup.ExchangeConfig.ConnectionMonitorDelay = time.Hour
			if tc.timerDriven {
				setup.ExchangeConfig.ConnectionMonitorDelay = 10 * time.Millisecond
			}
			setup.ExchangeConfig.WebsocketTrafficTimeout = time.Hour
			setup.ExchangeConfig.API.AuthenticatedWebsocketSupport = !tc.disabled
			require.NoError(t, manager.Setup(setup), "manager setup must succeed")
			if tc.mixedBatch {
				manager.MaxSubscriptionsPerConnection = 1
			}
			// Recovery is driven synchronously so retry counts do not depend on timer scheduling.
			if !tc.timerDriven {
				manager.connectionMonitorRunning.Store(true)
			}
			t.Cleanup(func() {
				if !tc.timerDriven {
					manager.connectionMonitorRunning.Store(false)
				}
				cleanupManagerMonitors(t, manager)
			})
			entered, release := make(chan struct{}), make(chan struct{})
			var enteredOnce sync.Once
			t.Cleanup(func() {
				select {
				case <-release:
				default:
					close(release)
				}
			})
			var removed atomic.Bool
			var publicDials, privateDials, logins, publicSubscriptions, privateSubscriptions atomic.Int64
			subscribe := func(_ context.Context, conn Connection, subs subscription.List) error {
				for _, sub := range subs {
					if sub.Channel == "orders" {
						privateSubscriptions.Add(1)
					} else {
						publicSubscriptions.Add(1)
					}
				}
				return manager.AddSuccessfulSubscriptions(conn, subs...)
			}
			var firstRequestSocket Connection
			authenticate := func(ctx context.Context, conn Connection) error {
				attempt := logins.Add(1)
				if tc.requestOnly {
					if attempt == 1 {
						firstRequestSocket = conn
					} else {
						assert.NotSame(t, firstRequestSocket, conn, "retry should log in on a replacement request socket")
					}
				}
				if tc.blockedAuth && attempt == 2 {
					manager.SetCanUseAuthenticatedEndpoints(true)
					close(entered)
					<-release
				}
				if tc.remoteClose && attempt == 1 {
					require.NoError(t, conn.SendRawMessage(ctx, 0, gws.TextMessage, []byte("login")), "login request must reach refusing server")
					require.Eventually(t, func() bool { return len(manager.ReadMessageErrors) > 0 }, time.Second, time.Millisecond, "remote close must reach manager reader")
				}
				if attempt == 1 || tc.permanent {
					manager.SetCanUseAuthenticatedEndpoints(false)
					return errDastardlyReason
				}
				manager.SetCanUseAuthenticatedEndpoints(true)
				return nil
			}
			publicSetup := &ConnectionSetup{
				URL:           "ws" + strings.TrimPrefix(server.URL, "http"),
				MessageFilter: "public",
				Connector: func(ctx context.Context, conn Connection) error {
					publicDials.Add(1)
					return conn.Dial(ctx, dialer, nil, nil)
				},
				GenerateSubscriptions: func(context.Context) (subscription.List, error) {
					subs := subscription.List{{Channel: "ticker"}}
					if tc.mixed && manager.CanGenerateAuthenticatedSubscriptions() && !removed.Load() {
						subs = append(subs, &subscription.Subscription{Channel: "orders", Authenticated: !tc.unmarkedPrivate})
					}
					if tc.blockedGeneration && logins.Load() >= 2 {
						enteredOnce.Do(func() { close(entered) })
						<-release
					}
					return subs, nil
				},
				Subscriber: subscribe,
				Unsubscriber: func(_ context.Context, _ Connection, subs subscription.List) error {
					assert.Empty(t, subs, "pending authentication should not remove public subscriptions")
					return nil
				},
				Handler: func(context.Context, Connection, []byte) error { return nil },
			}
			if tc.mixed {
				publicSetup.Authenticate = authenticate
			}
			require.NoError(t, manager.SetupNewConnection(publicSetup), "public registration must succeed")
			if !tc.mixed {
				privateSetup := *publicSetup
				privateSetup.MessageFilter = "private"
				privateSetup.Authenticated = true
				privateSetup.Authenticate = authenticate
				if tc.signedSubscription {
					privateSetup.Authenticate = nil
					privateSetup.Subscriber = func(ctx context.Context, conn Connection, subs subscription.List) error {
						if privateDials.Load() == 1 {
							return request.ErrAuthRequestFailed
						}
						return subscribe(ctx, conn, subs)
					}
				}
				if tc.requestOnly {
					privateSetup.Authenticated = false
					privateSetup.SubscriptionsNotRequired = true
				}
				privateSetup.Connector = func(ctx context.Context, conn Connection) error {
					attempt := privateDials.Add(1)
					if tc.dialFailure && attempt == 1 {
						return errDastardlyReason
					}
					return conn.Dial(ctx, dialer, nil, nil)
				}
				privateSetup.GenerateSubscriptions = func(context.Context) (subscription.List, error) {
					if tc.requestOnly || !manager.CanGenerateAuthenticatedSubscriptions() || removed.Load() {
						return nil, nil
					}
					return subscription.List{{Channel: "orders", Authenticated: true}}, nil
				}
				require.NoError(t, manager.SetupNewConnection(&privateSetup), "private registration must succeed")
			}
			err := manager.Connect(t.Context())
			switch {
			case tc.disabled:
				require.NoError(t, err, "public connection must succeed with auth disabled")
			case tc.signedSubscription:
				require.ErrorIs(t, err, request.ErrAuthRequestFailed, "the refused signature must remain visible")
				private, err := manager.GetConnection("private")
				require.NoError(t, err, "private socket must still be tracked")
				require.NoError(t, private.SendRawMessage(t.Context(), 0, gws.TextMessage, []byte("close")), "venue must receive the close trigger")
				require.Eventually(t, func() bool { return len(manager.ReadMessageErrors) > 0 }, time.Second, time.Millisecond, "remote close must reach the connection monitor")
			default:
				require.ErrorIs(t, err, errDastardlyReason, "initial attempt must expose private failure")
			}
			if tc.mixedBatch {
				assert.EqualValues(t, 2, logins.Load(), "second physical connection should attempt authentication after first fails")
				assert.EqualValues(t, 1, privateSubscriptions.Load(), "authenticated second connection should subscribe privately")
			}
			if !tc.mixedBatch && !tc.timerDriven {
				assert.Zero(t, privateSubscriptions.Load(), "failed initial login should never subscribe to private channels")
			}
			public, err := manager.GetConnection("public")
			require.NoError(t, err, "public connection must survive private failure")
			if tc.remoteClose {
				timer := time.NewTimer(time.Hour)
				defer timer.Stop()
				require.False(t, manager.observeConnection(t.Context(), timer), "stale private fault must not stop monitor")
			}
			if tc.removeChannels {
				removed.Store(true)
			}
			if tc.disableAfterFailure {
				manager.SetAuthenticatedWebsocketSupport(false)
			}
			if tc.flushPending {
				require.ErrorIs(t, manager.FlushChannels(t.Context()), errFailedToAuthenticate, "pending authentication must remain visible to flush caller")
				assert.Zero(t, privateSubscriptions.Load(), "flush should not send pending private subscriptions")
			}
			initialLogins, initialPrivateDials := logins.Load(), privateDials.Load()
			switch {
			case tc.blockedAuth || tc.blockedGeneration:
				done := make(chan error, 1)
				go func() { done <- manager.retryAuthentication(t.Context()) }()
				select {
				case <-entered:
				case <-time.After(3 * time.Second):
					require.FailNow(t, "retry must reach the blocked callback")
				}
				assert.False(t, manager.CanUseAuthenticatedEndpoints(), "pending recovery should never advertise authenticated availability")
				assert.False(t, manager.CanUseAuthenticatedWebsocketForWrapper(), "pending recovery should preserve wrapper REST routing")
				if tc.disableDuringAuth {
					manager.SetAuthenticatedWebsocketSupport(false)
				}
				close(release)
				select {
				case retryErr := <-done:
					if tc.disableDuringAuth {
						require.ErrorIs(t, retryErr, errFailedToAuthenticate, "disabling support during recovery must report the cancelled login")
					} else {
						require.NoError(t, retryErr, "successful authentication must finish recovery")
					}
				case <-time.After(3 * time.Second):
					require.FailNow(t, "retry must finish after the callback is released")
				}
				if tc.disableDuringAuth {
					assert.False(t, manager.CanUseAuthenticatedEndpoints(), "explicit disable should remain effective after callback completion")
					require.NoError(t, manager.retryAuthentication(t.Context()), "disabled authentication must suppress later retries")
					assert.EqualValues(t, 2, logins.Load(), "disabled authentication should prevent further login attempts")
				}
			case tc.timerDriven:
				require.Eventually(t, func() bool { return privateSubscriptions.Load() == 1 }, 3*time.Second, time.Millisecond, "connection monitor must restore private subscriptions")
			default:
				for range 3 {
					err = manager.retryAuthentication(t.Context())
					if tc.permanent {
						require.ErrorIs(t, err, errDastardlyReason, "permanent refusal must remain visible")
						require.ErrorIs(t, err, errFailedToAuthenticate, "permanent refusal must report the failed login")
					}
				}
			}
			currentPublic, err := manager.GetConnection("public")
			require.NoError(t, err, "public connection must remain available")
			assert.Same(t, public, currentPublic, "recovery should retain the public physical connection")
			expectedPublicDials := int64(1)
			if tc.mixedBatch {
				expectedPublicDials = 2
			}
			assert.Equal(t, expectedPublicDials, publicDials.Load(), "recovery should not redial public streams")
			assert.EqualValues(t, 1, publicSubscriptions.Load(), "recovery should not duplicate public subscriptions")
			switch {
			case tc.disableDuringAuth:
				assert.Equal(t, 1, public.Subscriptions().Len(), "disabled recovery should retain only the public subscription on its connection")
				assert.Zero(t, privateSubscriptions.Load(), "disable during recovery should prevent subsequent private subscriptions")
			case tc.disabled || tc.disableAfterFailure:
				if tc.disabled {
					assert.Zero(t, initialLogins, "configured-disabled authentication should never log in")
					assert.Zero(t, initialPrivateDials, "configured-disabled authentication should never dial privately")
				}
				assert.Equal(t, initialLogins, logins.Load(), "disabled authentication should not retry login")
				assert.Equal(t, initialPrivateDials, privateDials.Load(), "disabled authentication should not retry private dial")
				assert.Zero(t, privateSubscriptions.Load(), "disabled authentication should not subscribe privately")
			case tc.requestOnly:
				assert.GreaterOrEqual(t, logins.Load(), int64(2), "request-only login should recover")
				private, err := manager.GetConnection("private")
				require.NoError(t, err, "request-only private connection must recover")
				assert.Zero(t, private.Subscriptions().Len(), "request-only connection should own no subscriptions")
				for _, ws := range manager.snapshotConnectionManager() {
					if ws.setup.MessageFilter == "private" {
						assert.Len(t, manager.snapshotManagedConnections(ws), 1, "request-only recovery should track one authenticated connection")
					}
				}
				assert.Equal(t, initialPrivateDials+1, privateDials.Load(), "request-only recovery should replace the failed socket")
				assert.True(t, manager.CanUseAuthenticatedEndpoints(), "request-only recovery should restore authenticated use")
			case tc.removeChannels:
				assert.Zero(t, privateSubscriptions.Load(), "recovery should not restore removed channels")
			case tc.permanent:
				assert.Zero(t, privateSubscriptions.Load(), "refused authentication should not subscribe privately")
				assert.Greater(t, logins.Load(), int64(1), "private login should remain retryable")
			default:
				assert.EqualValues(t, 1, privateSubscriptions.Load(), "successful recovery should subscribe privately exactly once")
				filter := "private"
				expected := 1
				if tc.mixed {
					filter, expected = "public", 2
					if tc.mixedBatch {
						expected = 1
					}
				}
				private, err := manager.GetConnection(filter)
				require.NoError(t, err, "recovered private connection must be available")
				assert.Equal(t, expected, private.Subscriptions().Len(), "physical connection should own its recovered subscriptions")
				assert.Eventually(t, manager.CanUseAuthenticatedEndpoints, 3*time.Second, time.Millisecond, "successful recovery should restore authenticated use")
			}
		})
	}

	t.Run("deferred private generation is retried quietly until its channels are available", func(t *testing.T) {
		t.Parallel()
		server, dialer := mockws.NewTestServer(t, mockws.CurryWsMockUpgrader(t, func(testing.TB, []byte, *gws.Conn) error { return nil }))
		manager := newHandDrivenRecoveryManager(t)
		var available, readyDuringGeneration atomic.Bool
		var generations atomic.Int64
		for _, filter := range []string{"public", "account"} {
			require.NoError(t, manager.SetupNewConnection(&ConnectionSetup{
				URL:           "ws" + strings.TrimPrefix(server.URL, "http") + "/" + filter,
				MessageFilter: filter,
				Authenticated: filter == "account",
				Connector:     func(ctx context.Context, conn Connection) error { return conn.Dial(ctx, dialer, nil, nil) },
				GenerateSubscriptions: func(context.Context) (subscription.List, error) {
					if filter == "public" {
						return subscription.List{{Channel: "ticker"}}, nil
					}
					generations.Add(1)
					readyDuringGeneration.Store(manager.CanUseAuthenticatedEndpoints())
					if !available.Load() {
						return nil, fmt.Errorf("account lookup: %w", ErrSubscriptionDeferred)
					}
					return subscription.List{{Channel: "orders", Authenticated: true}}, nil
				},
				Subscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
					return manager.AddSuccessfulSubscriptions(conn, subs...)
				},
				Unsubscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
					return manager.RemoveSubscriptions(conn, subs...)
				},
				Handler: func(context.Context, Connection, []byte) error { return nil },
			}), "connection registration must succeed")
		}
		require.NoError(t, manager.Connect(t.Context()), "a deferred private generation must not fail Connect")
		_, err := manager.GetConnection("account")
		require.ErrorIs(t, err, ErrNotConnected, "a deferred private setup must not dial")
		assert.True(t, manager.CanUseAuthenticatedEndpoints(), "a deferred private generation should leave authenticated use available")
		require.NoError(t, manager.FlushChannels(t.Context()), "a deferred private generation must not fail a flush")
		require.NoError(t, manager.retryAuthentication(t.Context()), "the monitor must retry a deferred generation without reporting an error")
		assert.True(t, readyDuringGeneration.Load(), "retrying a deferred generation should not withdraw authenticated use")
		available.Store(true)
		require.NoError(t, manager.retryAuthentication(t.Context()), "the monitor must subscribe once the private channels are available")
		require.NotNil(t, manager.GetSubscription(&subscription.Subscription{Channel: "orders"}), "the private channels must be subscribed once available")
		retried := generations.Load()
		require.NoError(t, manager.retryAuthentication(t.Context()), "an idle retry must not error")
		assert.Equal(t, retried, generations.Load(), "a recovered setup should not be regenerated on later ticks")
	})

	t.Run("signed subscription refused on an open socket during a refresh is retried", func(t *testing.T) {
		t.Parallel()
		server, dialer := mockws.NewTestServer(t, mockws.CurryWsMockUpgrader(t, func(testing.TB, []byte, *gws.Conn) error { return nil }))
		manager := newHandDrivenRecoveryManager(t)
		var refreshed, refused atomic.Bool
		require.NoError(t, manager.SetupNewConnection(&ConnectionSetup{
			URL:           "ws" + strings.TrimPrefix(server.URL, "http") + "/account",
			MessageFilter: "account",
			Authenticated: true,
			Connector:     func(ctx context.Context, conn Connection) error { return conn.Dial(ctx, dialer, nil, nil) },
			GenerateSubscriptions: func(context.Context) (subscription.List, error) {
				subs := subscription.List{{Channel: "BTC orders", Authenticated: true}}
				if refreshed.Load() {
					subs = append(subs, &subscription.Subscription{Channel: "ETH orders", Authenticated: true})
				}
				return subs, nil
			},
			Subscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
				if refused.Load() {
					return fmt.Errorf("orders: %w", request.ErrAuthRequestFailed)
				}
				return manager.AddSuccessfulSubscriptions(conn, subs...)
			},
			Unsubscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
				return manager.RemoveSubscriptions(conn, subs...)
			},
			Handler: func(context.Context, Connection, []byte) error { return nil },
		}), "connection registration must succeed")
		require.NoError(t, manager.Connect(t.Context()), "Connect must subscribe the first private channel")
		socket, err := manager.GetConnection("account")
		require.NoError(t, err, "private socket must be connected")
		refreshed.Store(true)
		refused.Store(true)
		err = manager.FlushChannels(t.Context())
		require.ErrorIs(t, err, request.ErrAuthRequestFailed, "FlushChannels must report the refused signature")
		require.ErrorIs(t, err, errFailedToAuthenticate, "a refused signature must be reported as a failed authentication")
		assert.False(t, manager.CanUseAuthenticatedEndpoints(), "a refused signature should withdraw authenticated use until it is retried")
		refused.Store(false)
		require.NoError(t, manager.retryAuthentication(t.Context()), "the monitor must subscribe the refused channel once the venue accepts it")
		eth := &subscription.Subscription{Channel: "ETH orders"}
		assert.NotNil(t, manager.GetSubscription(eth), "the retry should subscribe the refused channel")
		assert.NotNil(t, socket.Subscriptions().Get(eth), "the retry should subscribe the refused channel on the open socket")
		assert.True(t, manager.CanUseAuthenticatedEndpoints(), "a successful retry should restore authenticated use")
		current, err := manager.GetConnection("account")
		require.NoError(t, err, "private socket must stay connected")
		assert.Same(t, socket, current, "the retry should keep the open socket")
	})

	t.Run("request socket recovers after refusal or a later disconnect", func(t *testing.T) {
		t.Parallel()
		for _, afterRetry := range []bool{false, true} {
			t.Run(fmt.Sprintf("after a successful retry=%t", afterRetry), func(t *testing.T) {
				t.Parallel()
				venue := &pathClosingVenue{}
				server, dialer := mockws.NewTestServer(t, http.HandlerFunc(venue.serve))
				manager := newHandDrivenRecoveryManager(t)
				var logins atomic.Int64
				for _, filter := range []string{"public", "request"} {
					setup := &ConnectionSetup{
						URL:                      "ws" + strings.TrimPrefix(server.URL, "http") + "/" + filter,
						MessageFilter:            filter,
						SubscriptionsNotRequired: filter == "request",
						Connector:                func(ctx context.Context, conn Connection) error { return conn.Dial(ctx, dialer, nil, nil) },
						Handler:                  func(context.Context, Connection, []byte) error { return nil },
						GenerateSubscriptions: func(context.Context) (subscription.List, error) {
							return subscription.List{{Channel: "ticker"}}, nil
						},
						Subscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
							return manager.AddSuccessfulSubscriptions(conn, subs...)
						},
						Unsubscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
							return manager.RemoveSubscriptions(conn, subs...)
						},
					}
					if filter == "request" {
						setup.Authenticate = func(context.Context, Connection) error {
							if logins.Add(1) == 1 {
								return errDastardlyReason
							}
							return nil
						}
					}
					require.NoError(t, manager.SetupNewConnection(setup), "connection registration must succeed")
				}
				require.ErrorIs(t, manager.Connect(t.Context()), errFailedToAuthenticate, "Connect must report the refused request login")
				_, err := manager.GetConnection("request")
				require.ErrorIs(t, err, ErrNotConnected, "a refused request socket must have no route")
				var original Connection
				if afterRetry {
					require.NoError(t, manager.retryAuthentication(t.Context()), "first retry must log in")
					original, err = manager.GetConnection("request")
					require.NoError(t, err, "the authenticated request socket must be available before the drop")
					require.Eventually(t, func() bool { return venue.open("/request") == 2 }, 3*time.Second, time.Millisecond, "venue must observe the refused socket and its replacement")
					venue.drop("/request")
					require.Eventually(t, func() bool { return len(manager.ReadMessageErrors) == 1 }, 3*time.Second, time.Millisecond, "dropped socket's fault must be queued")
					timer := time.NewTimer(time.Hour)
					defer timer.Stop()
					require.False(t, manager.observeConnection(t.Context(), timer), "monitor must keep running")
				}
				require.NoError(t, manager.retryAuthentication(t.Context()), "recovery must succeed")
				replacement, err := manager.GetConnection("request")
				require.NoError(t, err, "request route must be available after recovery")
				if afterRetry {
					assert.NotSame(t, original, replacement, "lost request socket should be replaced")
				}
				assert.GreaterOrEqual(t, logins.Load(), int64(2), "replacement should log in")
				assert.True(t, manager.CanUseAuthenticatedEndpoints(), "authenticated use should be restored")
			})
		}
	})

	t.Run("successful login advertises authenticated use once connected", func(t *testing.T) {
		t.Parallel()
		server, dialer := mockws.NewTestServer(t, mockws.CurryWsMockUpgrader(t, func(testing.TB, []byte, *gws.Conn) error { return nil }))
		manager := newHandDrivenRecoveryManager(t)
		var loggedIn, duringGeneration, duringLogin, duringSubscribe atomic.Bool
		require.NoError(t, manager.SetupNewConnection(&ConnectionSetup{
			URL:           "ws" + strings.TrimPrefix(server.URL, "http"),
			MessageFilter: "mixed",
			Connector:     func(ctx context.Context, conn Connection) error { return conn.Dial(ctx, dialer, nil, nil) },
			Authenticate: func(context.Context, Connection) error {
				loggedIn.Store(true)
				duringLogin.Store(manager.CanUseAuthenticatedEndpoints())
				return nil
			},
			GenerateSubscriptions: func(context.Context) (subscription.List, error) {
				duringGeneration.Store(manager.CanUseAuthenticatedEndpoints())
				return subscription.List{{Channel: "ticker"}, {Channel: "orders", Authenticated: true}}, nil
			},
			Subscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
				duringSubscribe.Store(manager.CanUseAuthenticatedEndpoints())
				return manager.AddSuccessfulSubscriptions(conn, subs...)
			},
			Unsubscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
				return manager.RemoveSubscriptions(conn, subs...)
			},
			Handler: func(context.Context, Connection, []byte) error { return nil },
		}), "connection registration must succeed")
		require.NoError(t, manager.Connect(t.Context()), "Connect must succeed")
		require.True(t, loggedIn.Load(), "Connect must log in")
		assert.False(t, duringGeneration.Load(), "authenticated use should not be advertised while generating subscriptions")
		assert.False(t, duringLogin.Load(), "authenticated use should not be advertised while logging in")
		assert.False(t, duringSubscribe.Load(), "authenticated use should not be advertised while subscribing")
		assert.True(t, manager.CanUseAuthenticatedEndpoints(), "a successful login should advertise authenticated use once connected")
		manager.SetCanUseAuthenticatedEndpoints(false)
		require.NoError(t, manager.retryAuthentication(t.Context()), "an idle retry must not error")
		assert.True(t, manager.CanUseAuthenticatedEndpoints(), "an idle retry should recompute authenticated use")
	})

	t.Run("reconnect after a rolled-back login restores authenticated use", func(t *testing.T) {
		t.Parallel()
		server, dialer := mockws.NewTestServer(t, mockws.CurryWsMockUpgrader(t, func(testing.TB, []byte, *gws.Conn) error { return nil }))
		manager := newHandDrivenRecoveryManager(t)
		var logins atomic.Int64
		require.NoError(t, manager.SetupNewConnection(&ConnectionSetup{
			URL:           "ws" + strings.TrimPrefix(server.URL, "http"),
			MessageFilter: "private",
			Connector:     func(ctx context.Context, conn Connection) error { return conn.Dial(ctx, dialer, nil, nil) },
			Authenticate: func(context.Context, Connection) error {
				if logins.Add(1) == 1 {
					return errDastardlyReason
				}
				return nil
			},
			GenerateSubscriptions: func(context.Context) (subscription.List, error) {
				return subscription.List{{Channel: "orders", Authenticated: true}}, nil
			},
			Subscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
				return manager.AddSuccessfulSubscriptions(conn, subs...)
			},
			Unsubscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
				return manager.RemoveSubscriptions(conn, subs...)
			},
			Handler: func(context.Context, Connection, []byte) error { return nil },
		}), "connection registration must succeed")
		require.ErrorIs(t, manager.Connect(t.Context()), errDastardlyReason, "a refused login on the only connection must roll Connect back")
		require.NoError(t, manager.Connect(t.Context()), "reconnect must succeed")
		assert.True(t, manager.CanUseAuthenticatedEndpoints(), "a reconnect after a rolled-back login should restore authenticated use")
		assert.NoError(t, manager.FlushChannels(t.Context()), "flush should not report the rolled-back login")
	})

	for _, tc := range []struct {
		name                                  string
		markedPrivate, duringFlush, wantReady bool
	}{
		{name: "refused private setup during a flush withdraws authenticated use", markedPrivate: true, duringFlush: true},
		{name: "refused private channels at connect hold back authenticated use"},
		{name: "refused private channels during a flush preserve authenticated use", duringFlush: true, wantReady: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server, dialer := mockws.NewTestServer(t, mockws.CurryWsMockUpgrader(t, func(testing.TB, []byte, *gws.Conn) error { return nil }))
			manager := newHandDrivenRecoveryManager(t)
			privateWanted, refuseDial := !tc.duringFlush, true
			for _, filter := range []string{"public", "account", "trade"} {
				setup := &ConnectionSetup{
					URL:           "ws" + strings.TrimPrefix(server.URL, "http") + "/" + filter,
					MessageFilter: filter,
					Authenticated: filter == "trade" || (filter == "account" && tc.markedPrivate),
					Connector: func(ctx context.Context, conn Connection) error {
						if filter == "account" && refuseDial {
							return errDastardlyReason
						}
						return conn.Dial(ctx, dialer, nil, nil)
					},
					GenerateSubscriptions: func(context.Context) (subscription.List, error) {
						switch filter {
						case "public":
							return subscription.List{{Channel: "ticker"}}, nil
						case "trade":
							return subscription.List{{Channel: "trade", Authenticated: true}}, nil
						}
						if privateWanted {
							return subscription.List{{Channel: "orders", Authenticated: true}}, nil
						}
						return nil, nil
					},
					Subscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
						return manager.AddSuccessfulSubscriptions(conn, subs...)
					},
					Unsubscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
						return manager.RemoveSubscriptions(conn, subs...)
					},
					Handler: func(context.Context, Connection, []byte) error { return nil },
				}
				if filter != "public" {
					setup.Authenticate = func(context.Context, Connection) error { return nil }
				}
				require.NoError(t, manager.SetupNewConnection(setup), "connection registration must succeed")
			}
			err := manager.Connect(t.Context())
			if tc.duringFlush {
				require.NoError(t, err, "initial connection must succeed")
				require.True(t, manager.CanUseAuthenticatedEndpoints(), "the trade socket must be ready before the flush")
				privateWanted = true
				err = manager.FlushChannels(t.Context())
			}
			require.ErrorIs(t, err, errDastardlyReason, "the refused account dial must be reported")
			assert.Equal(t, tc.wantReady, manager.CanUseAuthenticatedEndpoints(), "unexpected readiness after refusal")
			public, err := manager.GetConnection("public")
			require.NoError(t, err, "the public stream must survive")
			trade, err := manager.GetConnection("trade")
			require.NoError(t, err, "the trade socket must connect independently")

			require.ErrorIs(t, manager.retryAuthentication(t.Context()), errDastardlyReason, "the monitor must retry the missing account socket")
			assert.Equal(t, tc.wantReady, manager.CanUseAuthenticatedEndpoints(), "another refusal should preserve readiness")
			refuseDial = false
			require.NoError(t, manager.retryAuthentication(t.Context()), "the account socket must recover")
			assert.True(t, manager.CanUseAuthenticatedEndpoints(), "all sockets should be ready")
			account, err := manager.GetConnection("account")
			require.NoError(t, err, "the account socket must be available")
			assert.NotNil(t, account.Subscriptions().Get(&subscription.Subscription{Channel: "orders"}), "the orders channel should be subscribed")
			for filter, original := range map[string]Connection{"public": public, "trade": trade} {
				current, err := manager.GetConnection(filter)
				require.NoErrorf(t, err, "%s must remain connected", filter)
				assert.Samef(t, original, current, "%s should not be redialled", filter)
			}
		})
	}

	t.Run("faults queued behind a pending login's fault", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name             string
			drops            []string
			publicReconnects bool
		}{
			{name: "public socket fault reconnects", drops: []string{"mixed-a", "public"}, publicReconnects: true},
			{name: "second pending socket fault keeps public socket", drops: []string{"mixed-a", "mixed-b"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				venue := &pathClosingVenue{}
				server, dialer := mockws.NewTestServer(t, http.HandlerFunc(venue.serve))
				manager := newHandDrivenRecoveryManager(t)
				var publicDials atomic.Int64
				names := []string{"public", "mixed-a", "mixed-b", "mixed-c"}
				for _, name := range names {
					setup := &ConnectionSetup{
						URL:           "ws" + strings.TrimPrefix(server.URL, "http") + "/" + name,
						MessageFilter: name,
						Connector: func(ctx context.Context, conn Connection) error {
							if name == "public" {
								publicDials.Add(1)
							}
							return conn.Dial(ctx, dialer, nil, nil)
						},
						GenerateSubscriptions: func(context.Context) (subscription.List, error) {
							subs := subscription.List{{Channel: name}}
							if name != "public" && manager.CanGenerateAuthenticatedSubscriptions() {
								subs = append(subs, &subscription.Subscription{Channel: name + "-orders", Authenticated: true})
							}
							return subs, nil
						},
						Subscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
							return manager.AddSuccessfulSubscriptions(conn, subs...)
						},
						Unsubscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
							return manager.RemoveSubscriptions(conn, subs...)
						},
						Handler: func(context.Context, Connection, []byte) error { return nil },
					}
					if name != "public" {
						setup.Authenticate = func(context.Context, Connection) error { return errDastardlyReason }
					}
					require.NoError(t, manager.SetupNewConnection(setup), "connection registration must succeed")
				}
				require.ErrorIs(t, manager.Connect(t.Context()), errDastardlyReason, "Connect must report the refused logins")
				require.Eventually(t, func() bool {
					return venue.open("/public") == 1 && venue.open("/mixed-a") == 1 && venue.open("/mixed-b") == 1 && venue.open("/mixed-c") == 1
				}, 3*time.Second, time.Millisecond, "venue must hold every socket")
				public, err := manager.GetConnection("public")
				require.NoError(t, err, "public connection must be available")
				untouched, err := manager.GetConnection("mixed-c")
				require.NoError(t, err, "untouched pending connection must be available")
				second, err := manager.GetConnection(tc.drops[1])
				require.NoError(t, err, "second dropped connection must be available")
				venue.drop("/" + tc.drops[0])
				require.Eventually(t, func() bool { return len(manager.ReadMessageErrors) == 1 }, 3*time.Second, time.Millisecond, "first fault must be queued")
				secondSocket, ok := second.(*connection)
				require.True(t, ok, "second dropped connection must be a managed socket")
				venue.drop("/" + tc.drops[1])
				require.Eventually(t, func() bool { return !secondSocket.IsConnected() }, 3*time.Second, time.Millisecond, "second socket must close while the first fault holds the channel")
				timer := time.NewTimer(time.Hour)
				defer timer.Stop()
				require.False(t, manager.observeConnection(t.Context(), timer), "monitor must keep running")
				current, err := manager.GetConnection("public")
				require.NoError(t, err, "public setup must have a connection")
				currentSocket, ok := current.(*connection)
				require.True(t, ok, "public connection must be a managed socket")
				assert.True(t, currentSocket.IsConnected(), "public setup should be connected")
				if tc.publicReconnects {
					assert.EqualValues(t, 2, publicDials.Load(), "dropped public socket should be redialled")
					return
				}
				assert.Same(t, public, current, "healthy public socket should be kept")
				assert.EqualValues(t, 1, publicDials.Load(), "healthy public socket should not be redialled")
				for _, name := range tc.drops {
					_, err := manager.GetConnection(name)
					assert.ErrorIsf(t, err, ErrNotConnected, "dropped pending socket %s should be removed", name)
				}
				kept, err := manager.GetConnection("mixed-c")
				require.NoError(t, err, "untouched pending setup must keep its connection")
				assert.Same(t, untouched, kept, "untouched pending socket should be kept")
			})
		}
	})

	t.Run("dropping the last socket while its login is pending disconnects", func(t *testing.T) {
		t.Parallel()
		for _, swept := range []bool{false, true} {
			t.Run(fmt.Sprintf("last socket removed by the sweep=%t", swept), func(t *testing.T) {
				t.Parallel()
				venue := &pathClosingVenue{}
				server, dialer := mockws.NewTestServer(t, http.HandlerFunc(venue.serve))
				manager := newHandDrivenRecoveryManager(t)
				var dials atomic.Int64
				for _, filter := range []string{"mixed", "second"} {
					if filter == "second" && !swept {
						continue
					}
					require.NoError(t, manager.SetupNewConnection(&ConnectionSetup{
						URL:           "ws" + strings.TrimPrefix(server.URL, "http") + "/" + filter,
						MessageFilter: filter,
						Connector: func(ctx context.Context, conn Connection) error {
							dials.Add(1)
							return conn.Dial(ctx, dialer, nil, nil)
						},
						Authenticate: func(context.Context, Connection) error { return errDastardlyReason },
						GenerateSubscriptions: func(context.Context) (subscription.List, error) {
							return subscription.List{{Channel: filter + "-ticker"}, {Channel: filter + "-orders", Authenticated: true}}, nil
						},
						Subscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
							return manager.AddSuccessfulSubscriptions(conn, subs...)
						},
						Unsubscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
							return manager.RemoveSubscriptions(conn, subs...)
						},
						Handler: func(context.Context, Connection, []byte) error { return nil },
					}), "connection registration must succeed")
				}
				require.ErrorIs(t, manager.Connect(t.Context()), errFailedToAuthenticate, "Connect must report the refused login")
				require.Eventually(t, func() bool { return venue.open("/mixed") == 1 }, 3*time.Second, time.Millisecond, "venue must hold the mixed socket")
				venue.drop("/mixed")
				require.Eventually(t, func() bool { return len(manager.ReadMessageErrors) == 1 }, 3*time.Second, time.Millisecond, "dropped socket's fault must be queued")
				if swept {
					second, err := manager.GetConnection("second")
					require.NoError(t, err, "second pending socket must be tracked")
					secondSocket, ok := second.(*connection)
					require.True(t, ok, "second pending connection must be a managed socket")
					require.Eventually(t, func() bool { return venue.open("/second") == 1 }, 3*time.Second, time.Millisecond, "venue must hold the second socket")
					venue.drop("/second")
					require.Eventually(t, func() bool { return !secondSocket.IsConnected() }, 3*time.Second, time.Millisecond, "second socket must close behind the queued fault")
				}
				connectDials := dials.Load()
				timer := time.NewTimer(time.Hour)
				defer timer.Stop()
				require.False(t, manager.observeConnection(t.Context(), timer), "monitor must keep running")
				assert.False(t, manager.IsConnected(), "a manager with no connections left should be disconnected")
				assert.Equal(t, connectDials, dials.Load(), "redialling after a refused login should wait for the next tick")
				tick := time.NewTimer(0)
				defer tick.Stop()
				require.False(t, manager.observeConnection(t.Context(), tick), "monitor must keep running")
				assert.Greater(t, dials.Load(), connectDials, "the next tick should redial")
			})
		}
	})

	t.Run("fault from a socket a flush retired leaves the manager connected", func(t *testing.T) {
		t.Parallel()
		venue := &pathClosingVenue{}
		server, dialer := mockws.NewTestServer(t, http.HandlerFunc(venue.serve))
		manager := newHandDrivenRecoveryManager(t)
		var retired atomic.Bool
		require.NoError(t, manager.SetupNewConnection(&ConnectionSetup{
			URL:           "ws" + strings.TrimPrefix(server.URL, "http") + "/public",
			MessageFilter: "public",
			Connector:     func(ctx context.Context, conn Connection) error { return conn.Dial(ctx, dialer, nil, nil) },
			GenerateSubscriptions: func(context.Context) (subscription.List, error) {
				if retired.Load() {
					return nil, nil
				}
				return subscription.List{{Channel: "ticker"}}, nil
			},
			Subscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
				return manager.AddSuccessfulSubscriptions(conn, subs...)
			},
			Unsubscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
				return manager.RemoveSubscriptions(conn, subs...)
			},
			Handler: func(context.Context, Connection, []byte) error { return nil },
		}), "connection registration must succeed")
		require.NoError(t, manager.Connect(t.Context()), "Connect must succeed")
		require.Eventually(t, func() bool { return venue.open("/public") == 1 }, 3*time.Second, time.Millisecond, "venue must hold the public socket")
		venue.drop("/public")
		require.Eventually(t, func() bool { return len(manager.ReadMessageErrors) == 1 }, 3*time.Second, time.Millisecond, "dropped socket's fault must be queued")
		retired.Store(true)
		require.NoError(t, manager.FlushChannels(t.Context()), "FlushChannels must retire the socket")
		shutdownC := manager.ShutdownC
		timer := time.NewTimer(time.Hour)
		defer timer.Stop()
		require.False(t, manager.observeConnection(t.Context(), timer), "monitor must keep running")
		assert.True(t, manager.IsConnected(), "a retired socket's fault should leave the manager connected")
		assert.Equal(t, shutdownC, manager.ShutdownC, "a retired socket's fault should not cycle the connection")
	})

	t.Run("fault queued behind a pending login's fault from the same setup reconnects", func(t *testing.T) {
		t.Parallel()
		venue := &pathClosingVenue{}
		server, dialer := mockws.NewTestServer(t, http.HandlerFunc(venue.serve))
		manager := newHandDrivenRecoveryManager(t)
		manager.MaxSubscriptionsPerConnection = 1
		var dials, logins atomic.Int64
		require.NoError(t, manager.SetupNewConnection(&ConnectionSetup{
			URL:           "ws" + strings.TrimPrefix(server.URL, "http") + "/mixed",
			MessageFilter: "mixed",
			Connector: func(ctx context.Context, conn Connection) error {
				dials.Add(1)
				return conn.Dial(ctx, dialer, nil, nil)
			},
			Authenticate: func(context.Context, Connection) error {
				if logins.Add(1) == 1 {
					return errDastardlyReason
				}
				return nil
			},
			GenerateSubscriptions: func(context.Context) (subscription.List, error) {
				return subscription.List{{Channel: "first"}, {Channel: "second"}, {Channel: "orders", Authenticated: true}}, nil
			},
			Subscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
				return manager.AddSuccessfulSubscriptions(conn, subs...)
			},
			Unsubscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
				return manager.RemoveSubscriptions(conn, subs...)
			},
			Handler: func(context.Context, Connection, []byte) error { return nil },
		}), "connection registration must succeed")
		require.ErrorIs(t, manager.Connect(t.Context()), errDastardlyReason, "Connect must report the refused login")
		require.Eventually(t, func() bool { return venue.open("/mixed") == 3 }, 3*time.Second, time.Millisecond, "venue must hold every socket")
		connections := manager.snapshotManagedConnections(manager.snapshotConnectionManager()[0])
		require.Len(t, connections, 3, "each subscription must have its own socket")
		pending, ok := connections[0].(*connection)
		require.True(t, ok, "pending connection must be a managed socket")
		healthy, ok := connections[1].(*connection)
		require.True(t, ok, "healthy connection must be a managed socket")
		venue.dropPeer(pending)
		require.Eventually(t, func() bool { return len(manager.ReadMessageErrors) == 1 }, 3*time.Second, time.Millisecond, "pending socket's fault must be queued")
		venue.dropPeer(healthy)
		require.Eventually(t, func() bool { return !healthy.IsConnected() }, 3*time.Second, time.Millisecond, "healthy socket must close while the pending socket's fault holds the channel")
		timer := time.NewTimer(time.Hour)
		defer timer.Stop()
		require.False(t, manager.observeConnection(t.Context(), timer), "monitor must keep running")
		assert.EqualValues(t, 6, dials.Load(), "every socket of the setup should be redialled")
		for _, conn := range manager.snapshotManagedConnections(manager.snapshotConnectionManager()[0]) {
			socket, ok := conn.(*connection)
			require.True(t, ok, "connection must be a managed socket")
			assert.True(t, socket.IsConnected(), "setup's sockets should be connected")
		}
	})

	t.Run("dropped pending socket reports its outage and recovery", func(t *testing.T) {
		t.Parallel()
		venue := &pathClosingVenue{}
		server, dialer := mockws.NewTestServer(t, http.HandlerFunc(venue.serve))
		manager := newHandDrivenRecoveryManager(t)
		for _, filter := range []string{"public", "mixed"} {
			setup := &ConnectionSetup{
				URL:           "ws" + strings.TrimPrefix(server.URL, "http") + "/" + filter,
				MessageFilter: filter,
				Connector:     func(ctx context.Context, conn Connection) error { return conn.Dial(ctx, dialer, nil, nil) },
				GenerateSubscriptions: func(context.Context) (subscription.List, error) {
					return subscription.List{{Channel: filter + "-book"}, {Channel: filter + "-orders", Authenticated: true}}, nil
				},
				Subscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
					return manager.AddSuccessfulSubscriptions(conn, subs...)
				},
				Unsubscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
					return manager.RemoveSubscriptions(conn, subs...)
				},
				Handler: func(context.Context, Connection, []byte) error { return nil },
			}
			if filter == "mixed" {
				setup.Authenticate = func(context.Context, Connection) error { return errDastardlyReason }
			}
			require.NoError(t, manager.SetupNewConnection(setup), "connection registration must succeed")
		}
		require.ErrorIs(t, manager.Connect(t.Context()), errDastardlyReason, "Connect must report the refused login")
		require.Eventually(t, func() bool { return venue.open("/mixed") == 1 }, 3*time.Second, time.Millisecond, "venue must hold the mixed socket")
		require.Empty(t, manager.DataHandler.C, "Connect must report no outage")
		venue.drop("/mixed")
		require.Eventually(t, func() bool { return len(manager.ReadMessageErrors) == 1 }, 3*time.Second, time.Millisecond, "dropped socket's fault must be queued")
		timer := time.NewTimer(time.Hour)
		defer timer.Stop()
		require.False(t, manager.observeConnection(t.Context(), timer), "monitor must keep running")
		require.Len(t, manager.DataHandler.C, 1, "dropped socket's outage must be reported")
		lost := requireConnectionReport[ConnectionLost](t, manager)
		assert.Equal(t, "mixed", lost.MessageFilter, "outage should name the dropped setup")
		require.Len(t, lost.Subscriptions, 1, "outage must list the dropped socket's subscriptions")
		assert.Equal(t, "mixed-book", lost.Subscriptions[0].Channel, "outage should list the public channel the socket carried")
		assert.ErrorIs(t, lost.Err, errConnectionFault, "outage should carry the socket's fault")
		require.ErrorIs(t, manager.retryAuthentication(t.Context()), errDastardlyReason, "retry must report the refused login")
		require.Len(t, manager.DataHandler.C, 1, "recovery must report the setup restored")
		restored := requireConnectionReport[ConnectionRestored](t, manager)
		assert.Equal(t, "mixed", restored.MessageFilter, "restoration should name the recovered setup")
		require.Len(t, restored.Subscriptions, 1, "restoration must list the setup's subscriptions")
		assert.Equal(t, "mixed-book", restored.Subscriptions[0].Channel, "restoration should list the recovered public channel")
	})

	t.Run("private setup recovered after an outage reports its restoration", func(t *testing.T) {
		t.Parallel()
		venue := &pathClosingVenue{}
		server, dialer := mockws.NewTestServer(t, http.HandlerFunc(venue.serve))
		manager := newHandDrivenRecoveryManager(t)
		var logins atomic.Int64
		for _, filter := range []string{"public", "account"} {
			setup := &ConnectionSetup{
				URL:           "ws" + strings.TrimPrefix(server.URL, "http") + "/" + filter,
				MessageFilter: filter,
				Authenticated: filter == "account",
				Connector:     func(ctx context.Context, conn Connection) error { return conn.Dial(ctx, dialer, nil, nil) },
				GenerateSubscriptions: func(context.Context) (subscription.List, error) {
					return subscription.List{{Channel: filter + "-feed", Authenticated: filter == "account"}}, nil
				},
				Subscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
					return manager.AddSuccessfulSubscriptions(conn, subs...)
				},
				Unsubscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
					return manager.RemoveSubscriptions(conn, subs...)
				},
				Handler: func(context.Context, Connection, []byte) error { return nil },
			}
			if filter == "account" {
				setup.Authenticate = func(context.Context, Connection) error {
					if logins.Add(1) == 2 {
						return errDastardlyReason
					}
					return nil
				}
			}
			require.NoError(t, manager.SetupNewConnection(setup), "connection registration must succeed")
		}
		require.NoError(t, manager.Connect(t.Context()), "Connect must succeed")
		require.Eventually(t, func() bool { return venue.open("/public") == 1 }, 3*time.Second, time.Millisecond, "venue must hold the public socket")
		venue.drop("/public")
		require.Eventually(t, func() bool { return len(manager.ReadMessageErrors) == 1 }, 3*time.Second, time.Millisecond, "dropped socket's fault must be queued")
		timer := time.NewTimer(time.Hour)
		defer timer.Stop()
		require.False(t, manager.observeConnection(t.Context(), timer), "monitor must keep running after reconnecting")
		reports := func() (lost, restored []any) {
			for len(manager.DataHandler.C) != 0 {
				switch report := (<-manager.DataHandler.C).Data.(type) {
				case ConnectionLost:
					lost = append(lost, report.MessageFilter)
				case ConnectionRestored:
					restored = append(restored, report.MessageFilter)
				}
			}
			return lost, restored
		}
		lost, restored := reports()
		require.ElementsMatch(t, []any{"public", "account"}, lost, "outage must be reported for both setups")
		require.Equal(t, []any{"public"}, restored, "only the public setup must be restored before the private login recovers")
		require.NoError(t, manager.retryAuthentication(t.Context()), "recovery must log in")
		_, err := manager.GetConnection("account")
		require.NoError(t, err, "private setup must be reconnected")
		lost, restored = reports()
		assert.Empty(t, lost, "recovery should report no outage")
		assert.Equal(t, []any{"account"}, restored, "recovery should report the private setup restored")
	})

	t.Run("request-only setup is restored once its login recovers", func(t *testing.T) {
		t.Parallel()
		venue := &pathClosingVenue{}
		server, dialer := mockws.NewTestServer(t, http.HandlerFunc(venue.serve))
		manager := newHandDrivenRecoveryManager(t)
		var logins atomic.Int64
		for _, filter := range []string{"public", "request"} {
			setup := &ConnectionSetup{
				URL:                      "ws" + strings.TrimPrefix(server.URL, "http") + "/" + filter,
				MessageFilter:            filter,
				SubscriptionsNotRequired: filter == "request",
				Connector:                func(ctx context.Context, conn Connection) error { return conn.Dial(ctx, dialer, nil, nil) },
				GenerateSubscriptions: func(context.Context) (subscription.List, error) {
					return subscription.List{{Channel: "ticker"}}, nil
				},
				Subscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
					return manager.AddSuccessfulSubscriptions(conn, subs...)
				},
				Unsubscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
					return manager.RemoveSubscriptions(conn, subs...)
				},
				Handler: func(context.Context, Connection, []byte) error { return nil },
			}
			if filter == "request" {
				setup.Authenticate = func(context.Context, Connection) error {
					if attempt := logins.Add(1); attempt == 2 || attempt == 3 {
						return errDastardlyReason
					}
					return nil
				}
			}
			require.NoError(t, manager.SetupNewConnection(setup), "connection registration must succeed")
		}
		require.NoError(t, manager.Connect(t.Context()), "Connect must succeed")
		require.Eventually(t, func() bool { return venue.open("/request") == 1 }, 3*time.Second, time.Millisecond, "venue must hold the request socket")
		venue.drop("/request")
		require.Eventually(t, func() bool { return len(manager.ReadMessageErrors) == 1 }, 3*time.Second, time.Millisecond, "dropped socket's fault must be queued")
		timer := time.NewTimer(time.Hour)
		defer timer.Stop()
		require.False(t, manager.observeConnection(t.Context(), timer), "monitor must keep running after reconnecting")
		restoredSetups := func() (restored []any) {
			for len(manager.DataHandler.C) != 0 {
				if report, ok := (<-manager.DataHandler.C).Data.(ConnectionRestored); ok {
					restored = append(restored, report.MessageFilter)
				}
			}
			return restored
		}
		assert.Equal(t, []any{"public"}, restoredSetups(), "reconnect should restore only the setup that serves")
		require.ErrorIs(t, manager.retryAuthentication(t.Context()), errDastardlyReason, "retry must report the refused login")
		assert.Empty(t, restoredSetups(), "a refused retry should report no restoration")
		require.NoError(t, manager.retryAuthentication(t.Context()), "retry must log in")
		assert.Equal(t, []any{"request"}, restoredSetups(), "login recovery should restore the request setup")
	})

	t.Run("disabling support during a pending login returns the setup to public use", func(t *testing.T) {
		t.Parallel()
		for _, drop := range []string{"none", "before recovery runs", "after recovery is abandoned"} {
			t.Run("socket dropped "+drop, func(t *testing.T) {
				t.Parallel()
				venue := &pathClosingVenue{}
				server, dialer := mockws.NewTestServer(t, http.HandlerFunc(venue.serve))
				manager := newHandDrivenRecoveryManager(t)
				var logins atomic.Int64
				var grown atomic.Bool
				require.NoError(t, manager.SetupNewConnection(&ConnectionSetup{
					URL:           "ws" + strings.TrimPrefix(server.URL, "http") + "/mixed",
					MessageFilter: "mixed",
					Connector:     func(ctx context.Context, conn Connection) error { return conn.Dial(ctx, dialer, nil, nil) },
					Authenticate: func(context.Context, Connection) error {
						logins.Add(1)
						return errDastardlyReason
					},
					GenerateSubscriptions: func(context.Context) (subscription.List, error) {
						subs := subscription.List{{Channel: "public"}}
						if grown.Load() {
							subs = append(subs, &subscription.Subscription{Channel: "public-added"})
						}
						if manager.CanGenerateAuthenticatedSubscriptions() {
							subs = append(subs, &subscription.Subscription{Channel: "orders", Authenticated: true})
						}
						return subs, nil
					},
					Subscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
						return manager.AddSuccessfulSubscriptions(conn, subs...)
					},
					Unsubscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
						return manager.RemoveSubscriptions(conn, subs...)
					},
					Handler: func(context.Context, Connection, []byte) error { return nil },
				}), "connection registration must succeed")
				require.ErrorIs(t, manager.Connect(t.Context()), errDastardlyReason, "Connect must report the refused login")
				require.Eventually(t, func() bool { return venue.open("/mixed") == 1 }, 3*time.Second, time.Millisecond, "venue must hold the socket")
				manager.SetAuthenticatedWebsocketSupport(false)
				grown.Store(true)
				dropSocket := func() {
					venue.drop("/mixed")
					require.Eventually(t, func() bool { return len(manager.ReadMessageErrors) == 1 }, 3*time.Second, time.Millisecond, "dropped socket's fault must be queued")
					timer := time.NewTimer(time.Hour)
					defer timer.Stop()
					require.False(t, manager.observeConnection(t.Context(), timer), "monitor must keep running")
				}
				if drop == "before recovery runs" {
					dropSocket()
				}
				require.NoError(t, manager.retryAuthentication(t.Context()), "recovery must return the setup to public use")
				assert.False(t, manager.CanAttemptAuthentication(), "abandoned recovery should no longer attempt login")
				for _, ws := range manager.snapshotConnectionManager() {
					assert.False(t, ws.retryAuthentication.Load(), "abandoned recovery should clear active retry state")
				}
				if drop == "after recovery is abandoned" {
					dropSocket()
				}
				conn, err := manager.GetConnection("mixed")
				require.NoError(t, err, "setup must have a connection")
				socket, ok := conn.(*connection)
				require.True(t, ok, "setup's connection must be a managed socket")
				assert.True(t, socket.IsConnected(), "setup's connection should be live")
				for _, channel := range []string{"public", "public-added"} {
					assert.NotNilf(t, manager.GetSubscription(&subscription.Subscription{Channel: channel}), "%s should be subscribed", channel)
				}
				assert.Nil(t, manager.GetSubscription(&subscription.Subscription{Channel: "orders"}), "private subscription should stay absent")
				assert.EqualValues(t, 1, logins.Load(), "no login should be attempted once support is disabled")
				require.NoError(t, manager.FlushChannels(t.Context()), "flush must not report a login once support is disabled")
			})
		}
	})

	t.Run("partial generation warning does not stop recovery", func(t *testing.T) {
		t.Parallel()
		server, dialer := mockws.NewTestServer(t, mockws.CurryWsMockUpgrader(t, func(testing.TB, []byte, *gws.Conn) error { return nil }))
		manager := newHandDrivenRecoveryManager(t)
		var logins atomic.Int64
		for _, filter := range []string{"public", "mixed"} {
			setup := &ConnectionSetup{
				URL:           "ws" + strings.TrimPrefix(server.URL, "http"),
				MessageFilter: filter,
				Connector:     func(ctx context.Context, conn Connection) error { return conn.Dial(ctx, dialer, nil, nil) },
				GenerateSubscriptions: func(context.Context) (subscription.List, error) {
					return subscription.List{{Channel: "candles"}}, nil
				},
				Subscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
					return manager.AddSuccessfulSubscriptions(conn, subs...)
				},
				Unsubscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
					return manager.RemoveSubscriptions(conn, subs...)
				},
				Handler: func(context.Context, Connection, []byte) error { return nil },
			}
			if filter == "mixed" {
				setup.Authenticate = func(context.Context, Connection) error {
					if logins.Add(1) == 1 {
						return errDastardlyReason
					}
					return nil
				}
				setup.GenerateSubscriptions = func(context.Context) (subscription.List, error) {
					subs := subscription.List{{Channel: "ticker"}}
					if manager.CanGenerateAuthenticatedSubscriptions() {
						subs = append(subs, &subscription.Subscription{Channel: "orders", Authenticated: true})
					}
					return subs, fmt.Errorf("%w: optional channel unavailable", ErrSubscriptionPartial)
				}
			}
			require.NoError(t, manager.SetupNewConnection(setup), "connection registration must succeed")
		}
		err := manager.Connect(t.Context())
		require.ErrorIs(t, err, errDastardlyReason, "Connect must report the refused login")
		require.ErrorIs(t, err, ErrSubscriptionPartial, "Connect must report the partial generation")
		assert.NotNil(t, manager.GetSubscription(&subscription.Subscription{Channel: "ticker"}), "public channel should survive the refused login")
		require.ErrorIs(t, manager.retryAuthentication(t.Context()), ErrSubscriptionPartial, "recovery must report the partial generation")
		assert.EqualValues(t, 2, logins.Load(), "recovery should log in again")
		for _, channel := range []string{"ticker", "orders"} {
			assert.NotNilf(t, manager.GetSubscription(&subscription.Subscription{Channel: channel}), "%s should be subscribed after recovery", channel)
		}
		assert.True(t, manager.CanUseAuthenticatedEndpoints(), "recovery should restore authenticated use")
	})
}

// newHandDrivenRecoveryManager returns a managed websocket whose connection monitor the test drives by hand.
func newHandDrivenRecoveryManager(t *testing.T) *Manager {
	t.Helper()
	manager := NewManager()
	setup := newDefaultSetup()
	setup.UseMultiConnectionManagement = true
	setup.ExchangeConfig.ConnectionMonitorDelay = time.Hour
	setup.ExchangeConfig.WebsocketTrafficTimeout = time.Hour
	require.NoError(t, manager.Setup(setup), "manager setup must succeed")
	manager.connectionMonitorRunning.Store(true)
	t.Cleanup(func() {
		manager.connectionMonitorRunning.Store(false)
		cleanupManagerMonitors(t, manager)
	})
	return manager
}

// pathClosingVenue keeps every upgraded socket open until the test drops the sockets of a path from the server side.
type pathClosingVenue struct {
	mu    sync.Mutex
	conns map[string][]*gws.Conn
}

func (v *pathClosingVenue) serve(w http.ResponseWriter, r *http.Request) {
	conn, err := (&gws.Upgrader{}).Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer func() { _ = conn.Close() }()
	v.mu.Lock()
	if v.conns == nil {
		v.conns = make(map[string][]*gws.Conn)
	}
	v.conns[r.URL.Path] = append(v.conns[r.URL.Path], conn)
	v.mu.Unlock()
	for {
		if _, _, err := conn.ReadMessage(); err != nil {
			return
		}
	}
}

func (v *pathClosingVenue) open(path string) int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return len(v.conns[path])
}

// dropPeer closes the server side of a client socket, found by its address.
func (v *pathClosingVenue) dropPeer(client *connection) {
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, conns := range v.conns {
		for _, conn := range conns {
			if conn.RemoteAddr().String() == client.Connection.LocalAddr().String() {
				_ = conn.Close()
			}
		}
	}
}

func (v *pathClosingVenue) drop(path string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, conn := range v.conns[path] {
		_ = conn.Close()
	}
	delete(v.conns, path)
}

func TestRetryAuthentication(t *testing.T) {
	t.Parallel()
	for _, queuedLogin := range []bool{false, true} {
		t.Run(fmt.Sprintf("support disabled before next setup/queued login=%t", queuedLogin), func(t *testing.T) {
			t.Parallel()
			m := NewManager()
			m.useMultiConnectionManagement = true
			m.SetAuthenticatedWebsocketSupport(true)
			m.setState(connectedState)
			first := &websocket{setup: &ConnectionSetup{GenerateSubscriptions: func(context.Context) (subscription.List, error) {
				m.SetAuthenticatedWebsocketSupport(false)
				return nil, errDastardlyReason
			}}}
			next := &websocket{setup: &ConnectionSetup{}}
			if queuedLogin {
				conn := &connection{}
				m.trackConnection(conn, next)
				next.pendingAuthentication = map[Connection]bool{conn: true}
			}
			first.retryAuthentication.Store(true)
			next.retryAuthentication.Store(true)
			m.connectionManager = []*websocket{first, next}
			err := m.retryAuthentication(t.Context())
			require.ErrorIs(t, err, errDastardlyReason, "retry must preserve the first setup's generation error")
			assert.ErrorIs(t, err, errFailedToAuthenticate, "retry should report the disabled login on the next setup")
		})
	}
	t.Run("authenticated readiness after a failed retry", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name              string
			withPublicChannel bool
			dialFailure       bool
			noAuthenticate    bool
			maxSubscriptions  int
			loginsOnConnect   int
			generateErr       error
			refusedChannel    string
			ready             bool
		}{
			{name: "channel refused on a private socket", refusedChannel: "positions", ready: true},
			{name: "first channel refused after a failed dial", dialFailure: true, refusedChannel: "orders", ready: true},
			{name: "subscriber error without a separate login keeps recovery pending", dialFailure: true, noAuthenticate: true, refusedChannel: "positions"},
			{name: "channel refused on a shared socket", withPublicChannel: true, refusedChannel: "positions", ready: true},
			{name: "channel refused on the second of two sockets", maxSubscriptions: 1, refusedChannel: "positions", ready: true},
			{name: "channel refused before the next socket is dialled", maxSubscriptions: 1, refusedChannel: "orders"},
			{name: "generation failed with one of two sockets logged in", maxSubscriptions: 1, loginsOnConnect: 1, generateErr: errDastardlyReason},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				server, dialer := mockws.NewTestServer(t, mockws.CurryWsMockUpgrader(t, func(testing.TB, []byte, *gws.Conn) error { return nil }))
				m := newHandDrivenRecoveryManager(t)
				connecting := true
				var sockets int
				var refusedChannel string
				var generateErr error
				account := &ConnectionSetup{
					URL:              "ws" + strings.TrimPrefix(server.URL, "http") + "/account",
					MessageFilter:    "account",
					Authenticated:    !tc.withPublicChannel,
					MaxSubscriptions: tc.maxSubscriptions,
					Connector: func(ctx context.Context, conn Connection) error {
						if connecting && tc.dialFailure {
							return errDastardlyReason
						}
						sockets++
						return conn.Dial(ctx, dialer, nil, nil)
					},
					Authenticate: func(context.Context, Connection) error {
						if connecting && sockets > tc.loginsOnConnect {
							return request.ErrAuthRequestFailed
						}
						return nil
					},
					GenerateSubscriptions: func(context.Context) (subscription.List, error) {
						subs := subscription.List{{Channel: "orders", Authenticated: true}, {Channel: "positions", Authenticated: true}}
						if tc.withPublicChannel {
							subs = append(subscription.List{{Channel: "book"}}, subs...)
						}
						return subs, generateErr
					},
					Subscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
						for _, s := range subs {
							if s.Channel == refusedChannel {
								return errDastardlyReason
							}
							if err := m.AddSuccessfulSubscriptions(conn, s); err != nil {
								return err
							}
						}
						return nil
					},
					Unsubscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
						return m.RemoveSubscriptions(conn, subs...)
					},
					Handler: func(context.Context, Connection, []byte) error { return nil },
				}
				require.NoError(t, m.SetupNewConnection(&ConnectionSetup{
					URL:           "ws" + strings.TrimPrefix(server.URL, "http") + "/public",
					MessageFilter: "public",
					Connector:     func(ctx context.Context, conn Connection) error { return conn.Dial(ctx, dialer, nil, nil) },
					GenerateSubscriptions: func(context.Context) (subscription.List, error) {
						return subscription.List{{Channel: "ticker"}}, nil
					},
					Subscriber:   account.Subscriber,
					Unsubscriber: account.Unsubscriber,
					Handler:      account.Handler,
				}), "public registration must succeed")
				if tc.noAuthenticate {
					account.Authenticate = nil
				}
				require.NoError(t, m.SetupNewConnection(account), "account registration must succeed")
				if tc.dialFailure {
					require.ErrorIs(t, m.Connect(t.Context()), ErrNotConnected, "Connect must report the failed private dial")
				} else {
					require.ErrorIs(t, m.Connect(t.Context()), request.ErrAuthRequestFailed, "Connect must report the refused login")
				}
				require.False(t, m.CanUseAuthenticatedEndpoints(), "a missing login must withhold authenticated use")

				connecting = false
				generateErr = tc.generateErr
				refusedChannel = tc.refusedChannel
				for range 2 {
					require.ErrorIs(t, m.retryAuthentication(t.Context()), errDastardlyReason, "each retry must return its error")
					assert.Equal(t, tc.ready, m.CanUseAuthenticatedEndpoints(), "a failed retry should allow authenticated use only after all required logins succeed")
				}

				generateErr = nil
				refusedChannel = ""
				require.NoError(t, m.retryAuthentication(t.Context()), "the next retry must finish the recovery")
				assert.True(t, m.CanUseAuthenticatedEndpoints(), "a finished recovery should allow authenticated use")
				for _, name := range []string{"orders", "positions"} {
					assert.NotNilf(t, m.GetSubscription(&subscription.Subscription{Channel: name}), "%s should be subscribed", name)
				}
			})
		}
	})
}

func TestLoggedIn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		connected        []bool
		lastAwaitsLogin  bool
		noAuthenticate   bool
		disabled         bool
		maxSubscriptions int
		setupLimit       int
		want             bool
	}{
		{name: "no socket"},
		{name: "one socket without a limit", connected: []bool{true}, want: true},
		{name: "one socket exactly full", connected: []bool{true}, maxSubscriptions: 3, want: true},
		{name: "last socket partly full", connected: []bool{true, true}, maxSubscriptions: 2, want: true},
		{name: "last socket missing", connected: []bool{true}, maxSubscriptions: 2},
		{name: "setup limit overrides manager limit", connected: []bool{true}, maxSubscriptions: 3, setupLimit: 2},
		{name: "total capacity exceeds the integer range", connected: []bool{true, true}, maxSubscriptions: math.MaxInt, want: true},
		{name: "only socket closed", connected: []bool{false}},
		{name: "one of three sockets closed", connected: []bool{true, false, true}},
		{name: "one of two logins outstanding", connected: []bool{true, true}, lastAwaitsLogin: true},
		{name: "setup without Authenticate", connected: []bool{true}, noAuthenticate: true},
		{name: "authentication disabled", connected: []bool{true}, disabled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := NewManager()
			m.useMultiConnectionManagement = true
			m.SetAuthenticatedWebsocketSupport(!tc.disabled)
			m.MaxSubscriptionsPerConnection = tc.maxSubscriptions
			ws := &websocket{setup: &ConnectionSetup{MaxSubscriptions: tc.setupLimit}, pendingAuthentication: make(map[Connection]bool)}
			if !tc.noAuthenticate {
				ws.setup.Authenticate = func(context.Context, Connection) error { return nil }
			}
			for i, connected := range tc.connected {
				conn := &connection{}
				conn.setConnectedStatus(connected)
				m.trackConnection(conn, ws)
				if tc.lastAwaitsLogin && i == len(tc.connected)-1 {
					ws.pendingAuthentication[conn] = true
				}
			}
			subs := subscription.List{{Channel: "orders"}, {Channel: "positions"}, {Channel: "balances"}}
			m.m.Lock()
			ready := m.loggedIn(ws, subs)
			m.m.Unlock()
			assert.Equal(t, tc.want, ready, "loggedIn should report whether only channels are left to retry")
		})
	}
}

func TestAwaitingAuthentication(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                                string
		private, login, queued, retry, want bool
	}{
		{name: "refused login on this socket", login: true, queued: true, retry: true, want: true},
		{name: "refused login on another socket", private: true, login: true, retry: true},
		{name: "private signed subscriptions pending", private: true, retry: true, want: true},
		{name: "private subscriptions recovered", private: true},
		{name: "public socket", retry: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			conn := &connection{}
			ws := &websocket{setup: &ConnectionSetup{Authenticated: tc.private}, pendingAuthentication: map[Connection]bool{conn: tc.queued}}
			if tc.login {
				ws.setup.Authenticate = func(context.Context, Connection) error { return nil }
			}
			ws.retryAuthentication.Store(tc.retry)
			assert.Equal(t, tc.want, ws.awaitingAuthentication(conn), "only sockets awaiting authentication should be recovered independently")
		})
	}
}

func TestRemoveFailedAuthenticationConnection(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		reason    error
		shared    bool // another socket of the setup is also awaiting a login
		faulty    bool // closing the socket and releasing one of its subscriptions both fail
		downSince time.Time
		reported  bool
	}{
		{name: "last socket lost", reason: errDastardlyReason, reported: true},
		{name: "socket lost beside another", reason: errDastardlyReason, shared: true},
		{name: "last socket lost during a reported outage", reason: errDastardlyReason, downSince: time.Unix(1, 0)},
		{name: "last socket released"},
		{name: "last socket released with errors", faulty: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := NewManager()
			ws := &websocket{
				setup:                 &ConnectionSetup{URL: "wss://private", MessageFilter: "private"},
				subscriptions:         subscription.NewStore(),
				pendingAuthentication: make(map[Connection]bool),
				downSince:             tc.downSince,
			}
			ws.retryAuthentication.Store(true)
			add := func(channel string) *fakeConnection {
				sub := &subscription.Subscription{Channel: channel}
				conn := &fakeConnection{subscriptions: subscription.NewStore()}
				require.NoError(t, conn.subscriptions.Add(sub), "the socket must hold its subscription")
				require.NoError(t, ws.subscriptions.Add(sub), "the setup must hold the socket's subscription")
				m.trackConnection(conn, ws)
				ws.pendingAuthentication[conn] = true
				return conn
			}
			failed := add("orders")
			held := failed.subscriptions.List()
			managed, pending := map[Connection]*websocket{}, map[Connection]bool{}
			var others []Connection
			var subs subscription.List
			if tc.shared {
				other := add("balances")
				managed[other], pending[other] = ws, true
				others, subs = []Connection{other}, other.subscriptions.List()
			}
			if tc.faulty {
				failed.shutdownErr = errConnectionFault
				require.NoError(t, failed.subscriptions.Add(&subscription.Subscription{Channel: "fills"}), "the socket must hold a subscription its setup does not")
			}

			err := m.removeFailedAuthenticationConnection(t.Context(), ws, failed, tc.reason)
			if tc.faulty {
				assert.ErrorIs(t, err, errConnectionFault, "a failed shutdown should be returned")
				assert.ErrorIs(t, err, subscription.ErrNotFound, "a failed release should be returned")
			} else {
				assert.NoError(t, err, "removal should succeed")
			}
			assert.True(t, failed.shutdownCalled, "Shutdown should be called on the socket")
			assert.Zero(t, failed.subscriptions.Len(), "the socket should hold no subscriptions")
			assert.ElementsMatch(t, others, ws.connections, "the setup should keep only its other sockets")
			assert.Equal(t, managed, m.connections, "the manager should forget only the failed socket")
			assert.Equal(t, pending, ws.pendingAuthentication, "the setup's other sockets should still await a login")
			assert.True(t, ws.retryAuthentication.Load(), "the setup should still be due a retry")
			assert.ElementsMatch(t, subs, ws.subscriptions.List(), "the setup should keep only its other sockets' subscriptions")
			if !tc.reported {
				assert.Empty(t, m.DataHandler.C, "no outage should be reported")
				assert.Equal(t, tc.downSince, ws.downSince, "the start of an outage should not change")
				return
			}
			assert.WithinDuration(t, time.Now(), ws.downSince, time.Minute, "the outage should start now")
			require.Len(t, m.DataHandler.C, 1, "the outage must be reported")
			lost := requireConnectionReport[ConnectionLost](t, m)
			assert.Equal(t, ConnectionLost{URL: "wss://private", MessageFilter: "private", Subscriptions: held, Err: tc.reason}, lost, "the report should describe the lost socket")
		})
	}
}

func TestSweepClosedConnections(t *testing.T) {
	t.Parallel()
	m := NewManager()
	ws := &websocket{setup: &ConnectionSetup{}, subscriptions: subscription.NewStore()}
	m.connectionManager = []*websocket{ws}
	pending := &connection{subscriptions: subscription.NewStore()}
	healthy := &connection{}
	healthy.setConnectedStatus(true)
	ws.pendingAuthentication = map[Connection]bool{pending: true}
	m.trackConnection(pending, ws)
	m.trackConnection(healthy, ws)
	closed, err := m.sweepClosedConnections(t.Context())
	require.NoError(t, err, "sweep must handle the pending socket")
	assert.False(t, closed, "a lost pending login should allow healthy sockets to continue")
	assert.Equal(t, []Connection{healthy}, m.snapshotManagedConnections(ws), "sweep should retain the healthy socket")
	healthy.setConnectedStatus(false)
	closed, err = m.sweepClosedConnections(t.Context())
	require.NoError(t, err, "sweep must inspect a closed socket")
	assert.True(t, closed, "an ordinary closed socket should trigger reconnection")

	t.Run("setup's last pending socket reports its outage", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name   string
			signed bool
		}{
			{name: "refused login"},
			{name: "refused signed subscription", signed: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				m := NewManager()
				ws := &websocket{setup: &ConnectionSetup{MessageFilter: "pending", Authenticated: tc.signed}, subscriptions: subscription.NewStore()}
				m.connectionManager = []*websocket{ws}
				pending := &connection{subscriptions: subscription.NewStore()}
				if tc.signed {
					ws.retryAuthentication.Store(true)
				} else {
					ws.pendingAuthentication = map[Connection]bool{pending: true}
				}
				m.trackConnection(pending, ws)
				closed, err := m.sweepClosedConnections(t.Context())
				require.NoError(t, err, "sweep must handle the pending socket")
				assert.False(t, closed, "a lost socket awaiting authentication should not count as an ordinary closure")
				require.Len(t, m.DataHandler.C, 1, "sweep must report the outage")
				lost := requireConnectionReport[ConnectionLost](t, m)
				assert.Equal(t, "pending", lost.MessageFilter, "outage should name the swept setup")
				assert.ErrorIs(t, lost.Err, errConnectionFault, "outage should carry a connection fault")
			})
		}
	})
}

func TestAbandonAuthenticationRecovery(t *testing.T) {
	t.Parallel()
	m := NewManager()
	ws := &websocket{setup: &ConnectionSetup{GenerateSubscriptions: func(context.Context) (subscription.List, error) {
		return nil, errDastardlyReason
	}}, pendingAuthentication: map[Connection]bool{&connection{}: true}}
	ws.retryAuthentication.Store(true)
	m.connectionManager = []*websocket{ws}
	require.ErrorIs(t, m.abandonAuthenticationRecovery(t.Context()), errDastardlyReason, "abandoning recovery must report public subscription generation errors")
	assert.False(t, ws.retryAuthentication.Load(), "the private retry should be cleared")
	assert.Empty(t, ws.pendingAuthentication, "pending logins should be released")

	t.Run("disabled healthy private setup", func(t *testing.T) {
		t.Parallel()
		for _, refuse := range []bool{false, true} {
			t.Run(fmt.Sprintf("refused unsubscribe=%t", refuse), func(t *testing.T) {
				t.Parallel()
				manager := newHandDrivenRecoveryManager(t)
				url, dialer, _ := newConnectionCountingServer(t)
				for _, filter := range []string{"public", "private"} {
					require.NoError(t, manager.SetupNewConnection(&ConnectionSetup{
						URL:           url,
						MessageFilter: filter,
						Authenticated: filter == "private",
						Connector:     func(ctx context.Context, conn Connection) error { return conn.Dial(ctx, dialer, nil, nil) },
						GenerateSubscriptions: func(context.Context) (subscription.List, error) {
							return subscription.List{{Channel: filter, Authenticated: filter == "private"}}, nil
						},
						Subscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
							return manager.AddSuccessfulSubscriptions(conn, subs...)
						},
						Unsubscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
							if filter == "private" && refuse {
								return errDastardlyReason
							}
							return manager.RemoveSubscriptions(conn, subs...)
						},
						Handler: func(context.Context, Connection, []byte) error { return nil },
					}), "setup must register")
				}
				require.NoError(t, manager.Connect(t.Context()), "both setups must connect")
				public, err := manager.GetConnection("public")
				require.NoError(t, err, "public connection must exist")
				private, err := manager.GetConnection("private")
				require.NoError(t, err, "private connection must exist")
				manager.SetAuthenticatedWebsocketSupport(false)
				err = manager.retryAuthentication(t.Context())
				if refuse {
					require.ErrorIs(t, err, errDastardlyReason, "monitor must report refused unsubscribe")
				} else {
					require.NoError(t, err, "monitor must release private setup")
				}
				_, err = manager.GetConnection("private")
				assert.ErrorIs(t, err, ErrNotConnected, "disabled private connection should be released without a flush")
				privateSocket, ok := private.(*connection)
				require.True(t, ok, "private connection must use a managed socket")
				assert.False(t, privateSocket.IsConnected(), "private physical socket should close")
				assert.Nil(t, manager.GetSubscription(&subscription.Subscription{Channel: "private", Authenticated: true}), "private subscription should be removed")
				current, err := manager.GetConnection("public")
				require.NoError(t, err, "public connection must survive")
				assert.Same(t, public, current, "monitor should preserve healthy public socket")
				require.NoError(t, manager.retryAuthentication(t.Context()), "later monitor tick must not repeat unsubscribe")
			})
		}
	})
}

func TestAuthenticatePendingConnections(t *testing.T) {
	t.Parallel()
	m := NewManager()
	m.useMultiConnectionManagement = true
	m.SetAuthenticatedWebsocketSupport(true)
	tracked, stale := &connection{}, &connection{}
	refused := true
	ws := &websocket{
		setup: &ConnectionSetup{Authenticate: func(_ context.Context, conn Connection) error {
			assert.Same(t, tracked, conn, "only tracked sockets should be logged in")
			if refused {
				return errDastardlyReason
			}
			return nil
		}},
		pendingAuthentication: map[Connection]bool{tracked: false, stale: true},
	}
	m.trackConnection(tracked, ws)
	require.ErrorIs(t, m.authenticatePendingConnections(t.Context(), ws), errDastardlyReason, "refused deferred login must be reported")
	assert.Equal(t, map[Connection]bool{tracked: true}, ws.pendingAuthentication, "only the refused tracked socket should await recovery")
	refused = false
	require.NoError(t, m.authenticatePendingConnections(t.Context(), ws), "previously refused login must recover")
	assert.Empty(t, ws.pendingAuthentication, "logged-in sockets should no longer await authentication")
}

// A direct signed refusal can arrive concurrently with the monitor's generation.
// It must withdraw private-only authentication immediately and remain queued after
// a successful earlier retry, while mixed routes retain successful login readiness.
func TestSubscribeToChannelsAuthenticationRetry(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		private, login bool
	}{
		{name: "private signed setup", private: true},
		{name: "mixed signed setup"},
		{name: "mixed setup with login", login: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server, dialer := mockws.NewTestServer(t, mockws.CurryWsMockUpgrader(t, func(testing.TB, []byte, *gws.Conn) error { return nil }))
			manager := newHandDrivenRecoveryManager(t)
			var wanted, refused, generations, logins atomic.Int64
			var blockGeneration atomic.Bool
			entered, release := make(chan struct{}), make(chan struct{})
			var releaseOnce sync.Once
			t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
			setup := &ConnectionSetup{
				URL:           "ws" + strings.TrimPrefix(server.URL, "http"),
				MessageFilter: "route",
				Authenticated: tc.private,
				Connector:     func(ctx context.Context, conn Connection) error { return conn.Dial(ctx, dialer, nil, nil) },
				GenerateSubscriptions: func(context.Context) (subscription.List, error) {
					generations.Add(1)
					subs := subscription.List{{Channel: "initial", Authenticated: tc.private}}
					for i := int64(1); i <= wanted.Load(); i++ {
						subs = append(subs, &subscription.Subscription{Channel: fmt.Sprintf("signed %d", i), Authenticated: true})
					}
					if blockGeneration.Swap(false) {
						close(entered)
						<-release
					}
					return subs, nil
				},
				Subscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
					if n := refused.Load(); n != 0 {
						for _, s := range subs {
							if s.Channel == fmt.Sprintf("signed %d", n) {
								return request.ErrAuthRequestFailed
							}
						}
					}
					return manager.AddSuccessfulSubscriptions(conn, subs...)
				},
				Unsubscriber: func(_ context.Context, conn Connection, subs subscription.List) error {
					return manager.RemoveSubscriptions(conn, subs...)
				},
				Handler: func(context.Context, Connection, []byte) error { return nil },
			}
			if tc.login {
				setup.Authenticate = func(context.Context, Connection) error { logins.Add(1); return nil }
			}
			require.NoError(t, manager.SetupNewConnection(setup), "route registration must succeed")
			require.NoError(t, manager.Connect(t.Context()), "initial connection must succeed")
			socket, err := manager.GetConnection("route")
			require.NoError(t, err, "route socket must be connected")
			require.True(t, manager.CanUseAuthenticatedEndpoints(), "initial authentication must be ready")
			wanted.Store(1)
			refused.Store(1)
			first := &subscription.Subscription{Channel: "signed 1", Authenticated: true}
			require.ErrorIs(t, manager.SubscribeToChannels(t.Context(), socket, subscription.List{first}), request.ErrAuthRequestFailed, "direct refusal must remain visible")
			assert.Equal(t, !tc.private, manager.CanUseAuthenticatedEndpoints(), "direct signed refusal should gate only private signed-only readiness")

			refused.Store(0)
			blockGeneration.Store(true)
			done := make(chan error, 1)
			go func() { done <- manager.retryAuthentication(t.Context()) }()
			select {
			case <-entered:
			case err := <-done:
				t.Fatalf("monitor skipped pending signed retry: %v", err)
			case <-time.After(time.Second):
				t.Fatal("monitor did not start pending retry")
			}
			// The active recovery already captured its generation. Lose another
			// signed channel while that recovery is blocked.
			wanted.Store(2)
			refused.Store(2)
			second := &subscription.Subscription{Channel: "signed 2", Authenticated: true}
			require.ErrorIs(t, manager.SubscribeToChannels(t.Context(), socket, subscription.List{second}), request.ErrAuthRequestFailed, "concurrent direct refusal must remain visible")
			releaseOnce.Do(func() { close(release) })
			require.NoError(t, <-done, "earlier retry must succeed")
			require.NotNil(t, socket.Subscriptions().Get(first), "first signed channel must be restored")
			assert.Nil(t, socket.Subscriptions().Get(second), "the later channel should remain pending")
			assert.Equal(t, !tc.private, manager.CanUseAuthenticatedEndpoints(), "the earlier success should not erase the new refusal")
			refused.Store(0)
			require.NoError(t, manager.retryAuthentication(t.Context()), "second retry must succeed")
			require.NotNil(t, socket.Subscriptions().Get(second), "new refusal must be retried on the existing socket")
			assert.True(t, manager.CanUseAuthenticatedEndpoints(), "all required authentication should be ready after recovery")
			current, err := manager.GetConnection("route")
			require.NoError(t, err, "route must remain connected")
			assert.Same(t, socket, current, "recovery should preserve the existing socket")
			if tc.login {
				assert.EqualValues(t, 1, logins.Load(), "signed channel retries should not repeat successful login")
			}
			before := generations.Load()
			require.NoError(t, manager.retryAuthentication(t.Context()), "idle retry must succeed")
			assert.Equal(t, before, generations.Load(), "completed retry should not regenerate continuously")
		})
	}
}
