package bitfinex

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/buger/jsonparser"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/stream"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/fill"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/types"
)

// newAccountTestExchange returns an exchange named after the test, with placeholder credentials and the fills feed on,
// and an account connection recorded as logged in with them. It is not connected, and records the JSON messages handling
// account events sends
func newAccountTestExchange(t *testing.T) (*Exchange, *sentConnection) {
	t.Helper()
	ex := newTestExchange(t)
	creds := &accounts.Credentials{Key: testAPIKey, Secret: testAPISecret}
	sharedtestvalues.SetTestCredentials(ex, creds)
	ex.Features.Enabled.FillsFeed = true
	ex.Websocket.Fills.Setup(true, ex.Websocket.DataHandler)
	test, err := ex.Websocket.CreateTestConnection(wsAccountConnection)
	require.NoError(t, err, "CreateTestConnection must not error")
	conn := &sentConnection{Connection: test}
	logTestConnectionIn(t, ex, conn, creds)
	return ex, conn
}

// logTestConnectionIn records a connection as logged in with credentials, as the reader does once Bitfinex accepts them
func logTestConnectionIn(t *testing.T, ex *Exchange, conn websocket.Connection, creds *accounts.Credentials) {
	t.Helper()
	require.NoError(t, ex.wsLogin.start(conn, creds), "start must not error")
	ex.wsLogin.finish(conn, true)
	ex.wsLogin.end(conn, true)
}

// sentConnection is a connection recording the JSON messages sent through it, as encoded, rather than sending them
type sentConnection struct {
	websocket.Connection
	mu   sync.Mutex
	sent []string
}

// SendJSONMessage records the message
func (c *sentConnection) SendJSONMessage(_ context.Context, _ request.EndpointLimit, data any) error {
	msg, err := json.Marshal(data)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sent = append(c.sent, string(msg))
	return nil
}

// messages returns the messages sent, in order, forgetting them
func (c *sentConnection) messages() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	sent := c.sent
	c.sent = nil
	return sent
}

func TestAccountLoginStart(t *testing.T) {
	t.Parallel()
	first, second := newRegistryConnections()
	a, b := &accounts.Credentials{Key: "a"}, &accounts.Credentials{Key: "b"}
	var l accountLogin
	require.NoError(t, l.start(first, a), "start must take a connection's first login")
	for range 2 {
		assert.ErrorIs(t, l.start(first, a), errWebsocketAuthentication, "start should refuse every login while a caller awaits the reply to another")
	}
	l.end(first, true)
	require.NoError(t, l.start(first, &accounts.Credentials{Key: "a"}), "start must take an account's login again while its last is unanswered, once its caller has stopped waiting")
	l.end(first, true)
	for unanswered := 2; unanswered > 0; unanswered-- {
		for _, another := range []*accounts.Credentials{b, {Key: "a", SubAccount: "desk"}, {Key: "a", ClientID: "other"}} {
			assert.ErrorIsf(t, l.start(first, another), errWebsocketAuthentication, "start should refuse a login as key %s, sub account %q and client ID %q while %d of another account's are unanswered", another.Key, another.SubAccount, another.ClientID, unanswered)
		}
		l.finish(first, false)
	}
	require.NoError(t, l.start(first, b), "start must take another account's login once Bitfinex has refused every one before it")
	l.finish(first, true)
	l.end(first, true)
	for _, another := range []*accounts.Credentials{a, {Key: "b", SubAccount: "desk"}, {Key: "b", ClientID: "other"}} {
		assert.ErrorIsf(t, l.start(first, another), errWebsocketAuthentication, "start should refuse a login as key %s, sub account %q and client ID %q once Bitfinex has accepted another account's", another.Key, another.SubAccount, another.ClientID)
	}
	for name, same := range map[string]*accounts.Credentials{
		"its sub account named main": {Key: "b", SubAccount: "main"},
		"another secret":             {Key: "b", Secret: "other"},
		"a one-time password":        {Key: "b", OneTimePassword: "other"},
	} {
		require.NoErrorf(t, l.start(first, same), "start must take the login of the account logged in with %s", name)
		assert.ErrorIsf(t, l.start(first, same), errWebsocketAuthentication, "start should refuse the login of the account logged in with %s while a caller awaits the reply to another", name)
		l.end(first, true)
	}
	assert.ErrorIs(t, l.start(first, a), errWebsocketAuthentication, "start should refuse another account's login while those of the account logged in are unanswered")
	require.NoError(t, l.start(first, b), "start must not error")
	require.NoError(t, l.start(second, a), "start must take any account's login on a new connection, though the last one's caller still waits")
	assert.Nil(t, l.credentials(second), "start should not log a new connection in before Bitfinex answers")
	assert.Nil(t, l.credentials(first), "start should forget the last connection's login")
	first.connected = false
	assert.ErrorIs(t, l.start(first, b), websocket.ErrNotConnected, "start should refuse a login on the last connection once it has closed")
	l.finish(second, true)
	l.end(second, true)
	assert.Equal(t, a, l.credentials(second), "start should keep the new connection's pending login when it refuses one on the closed connection")
	second.connected = false
	assert.ErrorIs(t, l.start(second, a), websocket.ErrNotConnected, "start should refuse a login on the new connection once it has closed")
}

func TestAccountLoginEnd(t *testing.T) {
	t.Parallel()
	a, b := &accounts.Credentials{Key: "a"}, &accounts.Credentials{Key: "b"}
	t.Run("a login never sent behind one that was", func(t *testing.T) {
		t.Parallel()
		conn := new(sentConnection)
		var l accountLogin
		require.NoError(t, l.start(conn, a), "start must not error")
		l.end(new(sentConnection), false)
		assert.ErrorIs(t, l.start(conn, a), errWebsocketAuthentication, "end should ignore a login on a different connection")
		l.end(conn, true)
		assert.ErrorIs(t, l.start(conn, b), errWebsocketAuthentication, "end should leave a login that was sent unanswered")
		require.NoError(t, l.start(conn, &accounts.Credentials{Key: "a", SubAccount: "main"}), "end must let the account's next login start")
		l.end(conn, false)
		l.finish(conn, true)
		assert.Equal(t, a, l.credentials(conn), "end should drop the login that was never sent, and not the one before it")
	})
	t.Run("a login never sent behind one Bitfinex refuses", func(t *testing.T) {
		t.Parallel()
		conn := new(sentConnection)
		var l accountLogin
		require.NoError(t, l.start(conn, a), "start must not error")
		l.end(conn, true)
		require.NoError(t, l.start(conn, a), "end must let the account's next login start")
		l.end(conn, false)
		l.finish(conn, false)
		assert.NoError(t, l.start(conn, b), "end should drop the login that was never sent, so another account's can start once Bitfinex has refused the one before it")
	})
	t.Run("a connection's only login never sent", func(t *testing.T) {
		t.Parallel()
		conn := new(sentConnection)
		var l accountLogin
		require.NoError(t, l.start(conn, a), "start must not error")
		l.end(conn, false)
		require.NoError(t, l.start(conn, b), "end must leave nothing of a login that was never sent, so another account's can start")
		l.finish(conn, true)
		l.end(conn, false)
		assert.Equal(t, b, l.credentials(conn), "end should leave a connection logged in when no login is unanswered")
	})
}

func TestAccountLoginFinish(t *testing.T) {
	t.Parallel()
	first, second := new(sentConnection), new(sentConnection)
	a, b := &accounts.Credentials{Key: "a"}, &accounts.Credentials{Key: "b"}
	var l accountLogin
	require.NoError(t, l.start(first, a), "start must not error")
	l.finish(second, true)
	assert.Nil(t, l.credentials(second), "finish should ignore a reply for a different connection")
	assert.Nil(t, l.credentials(first), "finish should leave the login unanswered on a reply for a different connection")
	l.finish(first, false)
	assert.ErrorIs(t, l.start(first, a), errWebsocketAuthentication, "finish should leave the login's caller waiting until it sees the reply")
	l.end(first, true)
	assert.Nil(t, l.credentials(first), "finish should not log the connection in when Bitfinex refuses its login")
	l.finish(first, true)
	assert.Nil(t, l.credentials(first), "finish should ignore a reply with no login pending")
	accepted := &accounts.Credentials{Key: "a", Secret: "accepted"}
	for _, creds := range []*accounts.Credentials{a, accepted, {Key: "a", SubAccount: "main"}, a} {
		require.NoError(t, l.start(first, creds), "start must not error")
		l.end(first, true)
	}
	assert.ErrorIs(t, l.start(first, b), errWebsocketAuthentication, "a reply with no login pending should not count towards the next login")
	l.finish(first, false)
	assert.Nil(t, l.credentials(first), "finish should not log the connection in while Bitfinex has only refused its logins")
	l.finish(first, true)
	assert.Equal(t, accepted, l.credentials(first), "finish should log the connection in with the login Bitfinex accepts, as it replies to them in the order sent")
	for _, status := range []bool{true, false} {
		l.finish(first, status)
		assert.Equalf(t, accepted, l.credentials(first), "finish should leave the connection logged in as it was on the reply to its account's next login, accepted %t", status)
		require.NoError(t, l.start(first, a), "start must not error")
		l.end(first, true)
	}
}

func TestAccountLoginOpen(t *testing.T) {
	t.Parallel()
	conn := &stateConnection{connected: true}
	var l accountLogin
	assert.False(t, l.open(), "open should be false without a connection")
	require.NoError(t, l.start(conn, &accounts.Credentials{Key: "a"}), "start must not error")
	assert.False(t, l.open(), "open should be false until Bitfinex accepts the login")
	l.finish(conn, true)
	assert.True(t, l.open(), "open should be true once Bitfinex accepts the login")
	conn.connected = false
	assert.False(t, l.open(), "open should be false once the connection closes")
}

func TestAccountLoginCredentials(t *testing.T) {
	t.Parallel()
	conn, creds := new(sentConnection), &accounts.Credentials{Key: "a"}
	var l accountLogin
	assert.Nil(t, l.credentials(conn), "credentials should be nil without a login")
	require.NoError(t, l.start(conn, creds), "start must not error")
	assert.Nil(t, l.credentials(conn), "credentials should be nil until Bitfinex accepts the login")
	l.finish(conn, true)
	assert.Equal(t, creds, l.credentials(conn), "credentials should be those Bitfinex accepted")
	assert.Nil(t, l.credentials(new(sentConnection)), "credentials should be nil for another connection")
}

func TestAccountLoginConnection(t *testing.T) {
	t.Parallel()
	first, second := newRegistryConnections()
	creds := &accounts.Credentials{Key: "a"}
	var l accountLogin
	_, err := l.connection(creds)
	assert.ErrorIs(t, err, websocket.ErrNotConnected, "connection should report that there is none before a login")
	require.NoError(t, l.start(first, creds), "start must not error")
	_, err = l.connection(creds)
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "connection should refuse the connection until Bitfinex accepts its login")
	l.finish(first, true)
	l.end(first, true)
	require.NoError(t, l.start(first, creds), "start must not error")
	// The connection stays logged in while its account's next login is unanswered
	for _, same := range []*accounts.Credentials{{Key: "a"}, {Key: "a", SubAccount: "main"}} {
		conn, err := l.connection(same)
		require.NoErrorf(t, err, "connection must not error for the account logged in, given as sub account %q", same.SubAccount)
		assert.Samef(t, first, conn, "connection should return the connection logged in as the account, given as sub account %q", same.SubAccount)
	}
	for _, another := range []*accounts.Credentials{{Key: "b"}, {Key: "a", SubAccount: "desk"}, {Key: "a", ClientID: "other"}} {
		_, err = l.connection(another)
		assert.ErrorIsf(t, err, errWebsocketNotAuthenticated, "connection should refuse key %s, sub account %q and client ID %q", another.Key, another.SubAccount, another.ClientID)
	}
	first.connected = false
	_, err = l.connection(creds)
	assert.ErrorIs(t, err, websocket.ErrNotConnected, "connection should report that the connection has closed")
	require.NoError(t, l.start(second, creds), "start must not error")
	_, err = l.connection(creds)
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "connection should refuse the next connection until Bitfinex accepts its login")
	l.finish(second, true)
	conn, err := l.connection(creds)
	require.NoError(t, err, "connection must not error once the next connection is logged in")
	assert.Same(t, second, conn, "connection should return the next connection once it is logged in")
}

// accountFixtureFrames returns testdata/wsAccount.jsonl's frames, Bitfinex's documented account events, one a line
func accountFixtureFrames(t *testing.T) [][]byte {
	t.Helper()
	f, err := os.Open("testdata/wsAccount.jsonl")
	require.NoError(t, err, "Opening the account fixture must not error")
	defer func() { assert.NoError(t, f.Close(), "Closing the account fixture should not error") }()
	var frames [][]byte
	s := bufio.NewScanner(f)
	for s.Scan() {
		frames = append(frames, bytes.Clone(s.Bytes()))
	}
	require.NoError(t, s.Err(), "Reading the account fixture must not error")
	return frames
}

func TestWebsocketHandleAccountEvent(t *testing.T) { //nolint:tparallel // Other tests sharing the CPU could push this one past its time limits, so only its cases run in parallel
	t.Run("each update event type", func(t *testing.T) {
		t.Parallel()
		frames := accountFixtureFrames(t)
		// The records of the fixture's update events, which the event types it leaves out share, and the loan its loan
		// snapshot holds, as it holds no loan update
		records := map[string]any{
			"pu": &PositionResponse{
				Symbol: "tETHUST", Status: "ACTIVE", Amount: 0.2, BasePrice: 153.71, ProfitLoss: -0.07944800000000068, ProfitLossPercentage: -0.05855181835925015,
				LiquidationPrice: 67.52755254906451, Leverage: 1.409288545397275, ID: 142420429,
				Meta: json.RawMessage(`{"reason":"TRADE","order_id":34934099168,"order_id_oppo":34934090814,"liq_stage":null,"trade_price":"153.71","trade_amount":"0.2"}`),
			},
			"fon": &FundingOfferResponse{
				ID: 41238747, Symbol: "fUST", CreatedAt: types.Time(time.UnixMilli(1575026670000)), UpdatedAt: types.Time(time.UnixMilli(1575026670000)), Amount: 5000,
				OriginalAmount: 5000, Type: FundingOfferTypeLimit, Status: "ACTIVE", Rate: 0.006000000000000001, Period: 30,
			},
			"fcu": &FundingCreditResponse{
				ID: 26223578, Symbol: "fUST", Side: 1, CreatedAt: types.Time(time.UnixMilli(1575052261000)), UpdatedAt: types.Time(time.UnixMilli(1575296787000)), Amount: 350,
				Status: "ACTIVE", Period: 30, OpenedAt: types.Time(time.UnixMilli(1575052261000)), LastPayoutAt: types.Time(time.UnixMilli(1575293487000)), PositionPair: "tBTCUST",
			},
			"fls": &FundingCreditResponse{
				ID: 2995442, Symbol: "fUSD", Side: -1, CreatedAt: types.Time(time.UnixMilli(1575291961000)), UpdatedAt: types.Time(time.UnixMilli(1575295850000)), Amount: 820,
				Status: "ACTIVE", Rate: 0.002, Period: 7, OpenedAt: types.Time(time.UnixMilli(1575282446000)), LastPayoutAt: types.Time(time.UnixMilli(1575295850000)),
			},
			"fte": &AccountFundingTradeResponse{ID: 636854, Symbol: "fUSD", CreatedAt: types.Time(time.UnixMilli(1575282446000)), OfferID: 41238905, Amount: -1000, Rate: 0.002, Period: 7},
		}
		for event, fixtureEvent := range map[string]string{
			"pu": "pu", "pn": "pu", "pc": "pu", "fon": "fon", "fou": "fon", "foc": "fon",
			"fcu": "fcu", "fcn": "fcu", "fcc": "fcu", "fln": "fls", "flu": "fls", "flc": "fls", "fte": "fte", "ftu": "fte",
		} {
			t.Run(event, func(t *testing.T) {
				t.Parallel()
				i := slices.IndexFunc(frames, func(f []byte) bool { return bytes.HasPrefix(f, []byte(`[0,"`+fixtureEvent+`",`)) })
				require.NotEqualf(t, -1, i, "the account fixture must hold a %s event", fixtureEvent)
				path := []string{"[2]"}
				if fixtureEvent == "fls" {
					path = append(path, "[0]")
				}
				record, _, _, err := jsonparser.Get(frames[i], path...)
				require.NoErrorf(t, err, "the account fixture's %s event must hold a record", fixtureEvent)
				frame := []byte(`[0,"` + event + `",` + string(record) + `]`)
				ex, conn := newAccountTestExchange(t)
				assert.ErrorIsf(t, ex.wsHandleAccountEvent(t.Context(), conn, []byte(`[0,"`+event+`",{}]`)), json.ErrTupleNotArray, "wsHandleAccountEvent should refuse a %s event whose record is not an array", event)
				assert.Emptyf(t, relayedPayloads(ex), "wsHandleAccountEvent should relay nothing for a %s event it refuses", event)
				require.NoErrorf(t, ex.wsHandleAccountEvent(t.Context(), conn, frame), "wsHandleAccountEvent must not error for a %s event", event)
				assert.Equalf(t, []any{records[fixtureEvent]}, relayedPayloads(ex), "wsHandleAccountEvent should relay a %s event's record as the fixture's %s event holds it", event, fixtureEvent)
				errFull := fillRelay(t, ex)
				assert.ErrorIsf(t, ex.wsHandleAccountEvent(t.Context(), conn, frame), errFull, "wsHandleAccountEvent should report a %s event's record it cannot relay", event)
			})
		}
	})
	t.Run("a funding offer at the flash return rate", func(t *testing.T) {
		t.Parallel()
		// From the tests of Bitfinex's Node REST client, as every offer in Bitfinex's docs leaves the calculated rate empty
		const offer = `[41215275,"fUSD",1524784806000,1524784806000,1000,1000,"FRRDELTAVAR",null,null,0,"ACTIVE",null,null,null,0,30,0,0,null,0,0.00207328]`
		exp := FundingOfferResponse{
			ID: 41215275, Symbol: "fUSD", CreatedAt: types.Time(time.UnixMilli(1524784806000)), UpdatedAt: types.Time(time.UnixMilli(1524784806000)), Amount: 1000,
			OriginalAmount: 1000, Type: FundingOfferTypeFlashReturnRateDeltaVariable, Status: "ACTIVE", Period: 30, RealRate: 0.00207328,
		}
		ex, conn := newAccountTestExchange(t)
		require.NoError(t, ex.wsHandleAccountEvent(t.Context(), conn, []byte(`[0,"fos",[`+offer+`]]`)), "wsHandleAccountEvent must not error for a snapshot")
		assert.Equal(t, []any{[]FundingOfferResponse{exp}}, relayedPayloads(ex), "wsHandleAccountEvent should relay a snapshot's offer with the rate Bitfinex calculated for it")
		for _, event := range []string{"fon", "fou", "foc"} {
			require.NoErrorf(t, ex.wsHandleAccountEvent(t.Context(), conn, []byte(`[0,"`+event+`",`+offer+`]`)), "wsHandleAccountEvent must not error for a %s event", event)
			assert.Equalf(t, []any{&exp}, relayedPayloads(ex), "wsHandleAccountEvent should relay a %s event's offer with the rate Bitfinex calculated for it", event)
		}
	})

	const (
		walletSnapshot = `[0,"ws",[["exchange","BTC",5,0,5,null,null]]]`
		walletUpdate   = `[0,"wu",["exchange","BTC",7,0,7,null,null]]`
	)
	unnamed, other := &accounts.Credentials{Key: testAPIKey, Secret: testAPISecret}, &accounts.Credentials{Key: "other", Secret: "other-secret"}
	named := &accounts.Credentials{Key: testAPIKey, Secret: testAPISecret, SubAccount: "main"} // The same sub account as unnamed's
	desk := &accounts.Credentials{Key: testAPIKey, Secret: testAPISecret, SubAccount: "desk"}
	newSecret := &accounts.Credentials{Key: testAPIKey, Secret: "other-secret"}
	for _, tc := range []struct {
		name                                 string
		login, configured, inContext, stored *accounts.Credentials
		subAccount                           string
		// refused is a later login Bitfinex refuses
		refused *accounts.Credentials
		// changed is configured just before the store looks the account up
		changed *accounts.Credentials
	}{
		{name: "another account configured", login: unnamed, configured: other, stored: unnamed},
		{name: "another of its sub accounts configured", login: desk, configured: unnamed, stored: desk},
		{name: "another client ID configured", login: unnamed, configured: &accounts.Credentials{Key: testAPIKey, Secret: testAPISecret, ClientID: "other"}, stored: unnamed},
		{name: "no account configured", login: desk, stored: desk},
		{name: "its sub account configured by name", login: unnamed, configured: named, stored: named},
		{name: "its sub account configured without its name", login: named, configured: unnamed, stored: unnamed},
		{name: "its key configured with another secret", login: unnamed, configured: newSecret, stored: newSecret},
		{name: "another account configured, and a later login with another secret refused", login: unnamed, refused: newSecret, configured: other, stored: unnamed},
		{name: "another account in the context", login: desk, configured: desk, inContext: other, stored: desk},
		{name: "its sub account named in the context", login: unnamed, configured: unnamed, subAccount: "main", stored: unnamed},
		{name: "another account configured before they are stored", login: unnamed, configured: unnamed, changed: other, stored: unnamed},
	} {
		t.Run("balances of the account logged in, with "+tc.name, func(t *testing.T) {
			t.Parallel()
			ex, first := newAccountTestExchange(t)
			// A connection keeps to one account, so this login takes a new one
			conn := &sentConnection{Connection: first.Connection}
			logTestConnectionIn(t, ex, conn, tc.login)
			if tc.refused != nil {
				require.NoError(t, ex.wsLogin.start(conn, tc.refused), "start must not error")
				ex.wsLogin.finish(conn, false)
				ex.wsLogin.end(conn, true)
			}
			ex.SkipAuthCheck = false
			if tc.changed != nil {
				ex.Accounts.Exchange = changedCredentialLookup{Exchange: ex, creds: tc.changed}
			}
			// The connection's reader keeps the context of the call that connected it
			ctx := t.Context()
			if tc.inContext != nil {
				ctx = accounts.DeployCredentialsToContext(ctx, tc.inContext)
			}
			if tc.subAccount != "" {
				ctx = accounts.DeploySubAccountOverrideToContext(ctx, tc.subAccount)
			}
			// The frames share ex in order, a snapshot and then an update
			for _, event := range []struct {
				frame string
				total float64
			}{
				{frame: walletSnapshot, total: 5},
				{frame: walletUpdate, total: 7},
			} {
				ex.SetCredentials(tc.configured)
				require.NoErrorf(t, ex.wsHandleAccountEvent(ctx, conn, []byte(event.frame)), "wsHandleAccountEvent must not error for %s", event.frame)
				balance, err := ex.Accounts.GetBalance("", tc.stored, asset.Spot, currency.BTC)
				require.NoErrorf(t, err, "wsHandleAccountEvent must store the balance for the account logged in, for %s", event.frame)
				assert.Equalf(t, event.total, balance.Total, "wsHandleAccountEvent should store the balance of %s for the account logged in", event.frame)
				all, err := ex.Accounts.CurrencyBalances(nil, asset.Spot)
				require.NoError(t, err, "CurrencyBalances must not error")
				assert.Equalf(t, event.total, all[currency.BTC].Total, "wsHandleAccountEvent should store the balance of %s once", event.frame)
			}
		})
	}

	t.Run("balances on a connection without a login", func(t *testing.T) {
		t.Parallel()
		ex, conn := newAccountTestExchange(t)
		for _, frame := range []string{walletSnapshot, walletUpdate} {
			assert.ErrorIsf(t, ex.wsHandleAccountEvent(t.Context(), &sentConnection{Connection: conn}, []byte(frame)), errWebsocketNotAuthenticated, "wsHandleAccountEvent should refuse %s, as it cannot tell whose balance it is", frame)
		}
		assert.Empty(t, relayedPayloads(ex), "wsHandleAccountEvent should relay no balance without a login")
		_, err := ex.Accounts.GetBalance("", unnamed, asset.Spot, currency.BTC)
		assert.ErrorIs(t, err, accounts.ErrNoBalances, "wsHandleAccountEvent should store no balance without a login")
	})

	// Serial, so the scenario runs before this test's own calls, as it could when it was a test of its own
	t.Run("errors, an unknown event and the fills feed off", func(t *testing.T) {
		ex, conn := newAccountTestExchange(t)
		// The cases share ex in order, so each also checks that a refused frame keeps nothing from the last
		for _, tc := range []struct {
			name, frame string
			err         error
		}{
			{name: "a frame without an event type", frame: `[0,[1]]`, err: errWebsocketMalformedFrame},
			{name: "an event type cut short", frame: `[0,"hb`, err: errWebsocketMalformedFrame},
			{name: "margin info of an unknown key", frame: `[0,"miu",["novel",[1]]]`, err: errWebsocketMalformedFrame},
			{name: "margin info without a key", frame: `[0,"miu",[]]`, err: errWebsocketMalformedFrame},
			{name: "a snapshot's position that is not an array", frame: `[0,"ps",[1]]`, err: json.ErrTupleNotArray},
			{name: "a notification that is not an array", frame: `[0,"n",{}]`, err: json.ErrTupleNotArray},
			{name: "an order of an unknown type", frame: `[0,"on",[1,null,null,"tETHUSD",null,null,1,1,"NOVEL"]]`, err: order.ErrUnrecognisedOrderType},
			{name: "a snapshot's order without an amount", frame: `[0,"os",[[1,null,null,"tETHUSD",null,null,0,0,"LIMIT"]]]`, err: errOrderSideUnresolved},
			{name: "a wallet of an unknown type", frame: `[0,"wu",["novel","BTC",1,0,null,null,null]]`, err: errUnknownWalletType},
			{name: "a trade without an amount", frame: `[0,"tu",[1,"tETHUST",1574963975602,2,0,153.57,"MARKET",0,-1,0,"USD",0]]`, err: errOrderSideUnresolved},
			{name: "a trade on a symbol that is not a pair", frame: `[0,"tu",[1,"tX",1574963975602,2,1,153.57,"MARKET",0,-1,0,"USD",0]]`, err: errSymbolUnparsable},
			{name: "a balance update that is not an array", frame: `[0,"bu",{}]`, err: json.ErrTupleNotArray},
			{name: "a snapshot's funding offer that is not an array", frame: `[0,"fos",[1]]`, err: json.ErrTupleNotArray},
			{name: "a snapshot's funding credit that is not an array", frame: `[0,"fcs",[1]]`, err: json.ErrTupleNotArray},
			{name: "a snapshot's wallet that is not an array", frame: `[0,"ws",[1]]`, err: json.ErrTupleNotArray},
			{name: "a funding info update that is not an array", frame: `[0,"fiu",{}]`, err: json.ErrTupleNotArray},
		} {
			t.Run(tc.name, func(t *testing.T) {
				assert.ErrorIsf(t, ex.wsHandleAccountEvent(t.Context(), conn, []byte(tc.frame)), tc.err, "wsHandleAccountEvent should return the expected error for %s", tc.frame)
			})
		}
		relayedPayloads(ex)
		const novel = `[0,"novel",[]]`
		require.NoError(t, ex.wsHandleAccountEvent(t.Context(), conn, []byte(novel)), "an unknown account event must be handled")
		assert.Equal(t, []any{websocket.UnhandledMessageWarning{Message: ex.Name + websocket.UnhandledMessage + novel}}, relayedPayloads(ex), "an unknown account event should be relayed as unhandled, as Bitfinex sent it")
		t.Run("an unknown event it cannot relay", func(t *testing.T) {
			t.Parallel()
			errFull := fillRelay(t, ex)
			assert.ErrorIs(t, ex.wsHandleAccountEvent(t.Context(), conn, []byte(novel)), errFull, "wsHandleAccountEvent should report an unknown event it cannot relay")
		})

		quiet, quietConn := newAccountTestExchange(t)
		quiet.Features.Enabled.FillsFeed = false
		require.NoError(t, quiet.wsHandleAccountEvent(t.Context(), quietConn, []byte(`[0,"tu",[402088407,"tETHUST",1574963975602,34938060782,-0.2,153.57,"MARKET",0,-1,-0.061668,"USD",0]]`)), "a trade execution update must be handled with the fills feed off")
		relayed := relayedPayloads(quiet)
		require.Len(t, relayed, 1, "only the account trade must be relayed with the fills feed off")
		assert.IsType(t, &AccountTradeResponse{}, relayed[0], "the account trade should be relayed with the fills feed off")
	})

	ex, conn := newAccountTestExchange(t)
	auth, err := conn.MatchReturnResponses(t.Context(), wsAuthSignature, 1)
	require.NoError(t, err, "MatchReturnResponses must not error")
	for _, frame := range accountFixtureFrames(t) {
		require.NoErrorf(t, ex.wsHandleData(t.Context(), conn, frame), "wsHandleData must not error for %s", frame)
	}
	assert.Contains(t, string(matchedResponse(t, auth)), `"status":"OK"`, "the auth reply should reach the authentication request")

	relayed := relayedPayloads(ex)
	require.Len(t, relayed, 23, "every account event must be relayed, a trade's execution update as a fill too")
	ethUSD := currency.NewPair(currency.ETH, currency.USD)
	assert.Equal(t, []order.Detail{{
		Exchange: ex.Name, OrderID: "34930659963", ClientOrderID: "1574955083558", Pair: ethUSD, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit,
		TimeInForce: order.PostOnly, Status: order.Active, Price: 120, Amount: 0.201104, RemainingAmount: 0.201104, Date: time.UnixMilli(1574955083558), LastUpdated: time.UnixMilli(1574955083573),
	}}, relayed[0], "the order snapshot should be relayed as order details, post only as its meta data reports")
	assert.Equal(t, &order.Detail{
		Exchange: ex.Name, OrderID: "1185815098", ClientOrderID: "1575287436979", Pair: ethUSD, AssetType: asset.Margin, Side: order.Sell, Type: order.Limit,
		Status: order.Active, Price: 230, Amount: 2.5, RemainingAmount: 2.5, Date: time.UnixMilli(1575287438515), LastUpdated: time.UnixMilli(1575287438519),
	}, relayed[1], "a new margin order should be relayed as an order detail")
	assert.IsType(t, &order.Detail{}, relayed[2], "an order update should be relayed as an order detail")
	cancelled, ok := relayed[3].(*order.Detail)
	require.True(t, ok, "an order close must be relayed as an order detail")
	assert.Equal(t, order.Cancelled, cancelled.Status, "a cancelled order should be relayed as cancelled")

	ethUST := currency.NewPair(currency.ETH, currency.UST)
	positions, ok := relayed[4].([]PositionResponse)
	require.True(t, ok, "the position snapshot must be relayed as positions")
	require.Len(t, positions, 1, "the position snapshot must hold its position")
	assert.Equal(t, uint64(142420429), positions[0].ID, "the snapshot's position should be relayed")
	assert.IsType(t, &PositionResponse{}, relayed[5], "a position update should be relayed as a position")

	assert.Equal(t, &AccountTradeResponse{
		ID: 402088407, Symbol: "tETHUST", ExecutedAt: types.Time(time.UnixMilli(1574963975602)), OrderID: 34938060782, ExecutedAmount: -0.2, ExecutedPrice: 153.57,
		OrderType: OrderTypeMarket, Maker: -1,
	}, relayed[6], "a trade executed should be relayed without its fee")
	assert.IsType(t, &AccountTradeResponse{}, relayed[7], "a trade execution update should be relayed as an account trade")
	assert.Equal(t, []fill.Data{{
		ID: "402088407", Timestamp: time.UnixMilli(1574963975602), Exchange: ex.Name, AssetType: asset.Margin, CurrencyPair: ethUST, Side: order.Sell,
		OrderID: "34938060782", ClientOrderID: "1714466193700", TradeID: "402088407", Price: 153.57, Amount: 0.2,
	}}, relayed[8], "a trade execution update should be relayed as a fill")

	assert.IsType(t, []FundingOfferResponse{}, relayed[9], "the funding offer snapshot should be relayed as funding offers")
	assert.IsType(t, &FundingOfferResponse{}, relayed[10], "a new funding offer should be relayed as a funding offer")
	assert.IsType(t, []FundingCreditResponse{}, relayed[11], "the funding credit snapshot should be relayed as funding credits")
	assert.IsType(t, &FundingCreditResponse{}, relayed[12], "a funding credit update should be relayed as a funding credit")
	assert.IsType(t, []FundingCreditResponse{}, relayed[13], "the funding loan snapshot should be relayed as funding credits")

	wallets, ok := relayed[14].(accounts.SubAccounts)
	require.True(t, ok, "the wallet snapshot must be relayed as sub accounts")
	require.Len(t, wallets, 3, "the wallet snapshot must be relayed under each wallet's asset")
	// The cases share ex in order, so each also checks that a lookup keeps nothing from the last
	for _, tc := range []struct {
		a                 asset.Item
		c                 currency.Code
		total, hold, free float64
	}{
		// A wallet whose available balance Bitfinex has yet to calculate, as the wallet update leaves BTC's, is held
		{a: asset.Spot, c: currency.BTC, total: 1.71169184, hold: 1.71169184},
		{a: asset.Spot, c: currency.NewCode("SAN"), total: 19.76, hold: 19.76},
		{a: asset.Margin, c: currency.UST, total: 100, hold: 20, free: 80},
		{a: asset.MarginFunding, c: currency.USD, total: 820, hold: 820},
	} {
		t.Run(tc.a.String()+" "+tc.c.String(), func(t *testing.T) {
			b, err := ex.Accounts.GetBalance("", &accounts.Credentials{Key: testAPIKey, Secret: testAPISecret}, tc.a, tc.c)
			require.NoErrorf(t, err, "GetBalance must not error for %s %s", tc.a, tc.c)
			assert.InDeltaf(t, tc.total, b.Total, 1e-12, "the stored %s %s total should be the wallet's balance", tc.a, tc.c)
			assert.InDeltaf(t, tc.hold, b.Hold, 1e-12, "the stored %s %s hold should be what the wallet's available balance leaves", tc.a, tc.c)
			assert.InDeltaf(t, tc.free, b.Free, 1e-12, "the stored %s %s free balance should be the wallet's available balance", tc.a, tc.c)
		})
	}
	updated, ok := relayed[15].(accounts.SubAccounts)
	require.True(t, ok, "a wallet update must be relayed as sub accounts")
	require.Len(t, updated, 1, "a wallet update must be relayed under its wallet's asset")
	assert.Equal(t, asset.Spot, updated[0].AssetType, "an exchange wallet update should be relayed for spot")
	assert.Equal(t, []string{`[0,"calc",null,[["wallet_exchange_SAN"]]]`, `[0,"calc",null,[["wallet_exchange_BTC"]]]`}, conn.messages(), "Bitfinex should be asked to calculate each wallet's available balance it has yet to")

	assert.Equal(t, &BalanceInfo{AssetsUnderManagement: 4131.85, NetAssetsUnderManagement: 4131.85}, relayed[16], "a balance update should be relayed as balance info")
	assert.Equal(t, &MarginInfoBaseResponse{Key: marginInfoKeyBase, Info: MarginInfoBase{UserProfitLoss: -13.014640000000007, MarginBalance: 49331.70267297, MarginNet: 49318.68803297, MarginMinimum: 27}}, relayed[17], "a margin summary should be relayed")
	assert.Equal(t, &MarginInfoSymbolResponse{Key: marginInfoKeySymbol, Symbol: "tETHUSD", Info: MarginInfoSymbol{TradableBalance: 149361.09689202666, GrossBalance: 149639.26293509, BuyAmount: 830.0182168075556, SellAmount: 895.0658432466332}}, relayed[18], "a trading pair's margin should be relayed")
	assert.Equal(t, &FundingInfoResponse{Key: "sym", Symbol: "fUSD", Info: FundingInfo{YieldLoan: 0.0008595462068208099, DurationLoan: 1.8444560185185186}}, relayed[19], "a funding info update should be relayed")
	assert.Equal(t, &AccountFundingTradeResponse{ID: 636854, Symbol: "fUSD", CreatedAt: types.Time(time.UnixMilli(1575282446000)), OfferID: 41238905, Amount: -1000, Rate: 0.002, Period: 7}, relayed[20], "a funding trade should be relayed")
	notification, ok := relayed[21].(*Notification[json.RawMessage])
	require.True(t, ok, "a notification no request awaits must be relayed")
	assert.Equal(t, wsFundingOfferNewRequest, notification.Type, "the notification should be relayed as sent")
	alert, ok := relayed[22].(*Notification[json.RawMessage])
	require.True(t, ok, "a price alert must be relayed as a notification")
	assert.Equal(t, "uca", alert.Type, "the price alert should be relayed as sent")
}

func TestNewWebsocketWalletCalcs(t *testing.T) {
	t.Parallel()
	w := newWebsocketWalletCalcs()
	require.NotNil(t, w, "newWebsocketWalletCalcs must return calc requests")
	assert.NotNil(t, w.pending, "newWebsocketWalletCalcs should return calc requests ready to hold a wallet")
	assert.Empty(t, w.pending, "newWebsocketWalletCalcs should hold no wallet")
}

func TestWebsocketWalletCalcs(t *testing.T) {
	t.Parallel()
	ex, conn := newAccountTestExchange(t)
	creds := &accounts.Credentials{Key: testAPIKey, Secret: testAPISecret}
	uncalculated := []byte(`[0,"wu",["exchange","BTC",1,0,null,null,null]]`)
	// On the bubble's clock, as a run stalled for wsWalletCalcWait between these updates would rightly ask again
	synctest.Test(t, func(t *testing.T) {
		require.NoError(t, ex.wsHandleData(t.Context(), conn, uncalculated), "a wallet update must be handled")
		assert.Equal(t, []string{`[0,"calc",null,[["wallet_exchange_BTC"]]]`}, conn.messages(), "a wallet's uncalculated available balance should be asked for")
		b, err := ex.Accounts.GetBalance("", creds, asset.Spot, currency.BTC)
		require.NoError(t, err, "GetBalance must not error")
		assert.Zero(t, b.Free, "a wallet whose available balance is uncalculated should not be free")
		assert.Equal(t, 1.0, b.Hold, "a wallet whose available balance is uncalculated should be held")
		require.NoError(t, ex.wsHandleData(t.Context(), conn, uncalculated), "a wallet update must be handled")
		assert.Empty(t, conn.messages(), "an available balance already asked for should not be asked for again")

		require.NoError(t, ex.wsHandleData(t.Context(), conn, []byte(`[0,"wu",["exchange","BTC",1,0,0.25,null,null]]`)), "a wallet update must be handled")
		assert.Empty(t, conn.messages(), "a calculated available balance should not be asked for")
		b, err = ex.Accounts.GetBalance("", creds, asset.Spot, currency.BTC)
		require.NoError(t, err, "GetBalance must not error")
		assert.Equal(t, 0.25, b.Free, "a wallet's calculated available balance should be free")
		assert.Equal(t, 0.75, b.Hold, "what a wallet's calculated available balance leaves should be held")
		require.NoError(t, ex.wsHandleData(t.Context(), conn, uncalculated), "a wallet update must be handled")
		assert.Len(t, conn.messages(), 1, "an available balance should be asked for again once one has arrived")
	})

	ex.wsWalletCalcs.reset()
	disconnected, err := ex.Websocket.CreateTestConnection(wsAccountConnection)
	require.NoError(t, err, "CreateTestConnection must not error")
	dropped := &stateConnection{Connection: disconnected, connected: true}
	logTestConnectionIn(t, ex, dropped, creds)
	assert.Error(t, ex.wsHandleData(t.Context(), dropped, uncalculated), "a calc request that cannot be sent should error")
	logTestConnectionIn(t, ex, conn, creds)
	require.NoError(t, ex.wsHandleData(t.Context(), conn, uncalculated), "a wallet update must be handled")
	assert.Len(t, conn.messages(), 1, "an available balance whose request was not sent should be asked for again")

	var snapshot bytes.Buffer
	snapshot.WriteString(`[0,"ws",[`)
	for i := range wsMaxCalcRequests + 1 {
		if i > 0 {
			snapshot.WriteByte(',')
		}
		snapshot.WriteString(`["funding","C` + strconv.Itoa(i) + `",1,0,null,null,null]`)
	}
	snapshot.WriteString(`]]`)
	require.NoError(t, ex.wsHandleData(t.Context(), conn, snapshot.Bytes()), "a wallet snapshot must be handled")
	sent := conn.messages()
	require.Len(t, sent, 2, "the calculations must be asked for in as few requests as Bitfinex takes")
	var requests [][1]string
	require.NoError(t, json.Unmarshal([]byte(sent[0][len(`[0,"calc",null,`):len(sent[0])-1]), &requests), "the first calc request's calculations must decode")
	assert.Len(t, requests, wsMaxCalcRequests, "a calc request should ask for as many calculations as Bitfinex takes")
	assert.Equal(t, `[0,"calc",null,[["wallet_funding_C30"]]]`, sent[1], "the calculations left over should be asked for in the next request")

	t.Run("UST in every wallet and USTF0", func(t *testing.T) {
		t.Parallel()
		ex, conn := newAccountTestExchange(t)
		// On the bubble's clock, as a run stalled for wsWalletCalcWait would rightly ask for every wallet again
		synctest.Test(t, func(t *testing.T) {
			snapshot := []byte(`[0,"ws",[["exchange","UST",100,0,null,null,null],["margin","UST",200,0,null,null,null],["margin","USTF0",300,0,null,null,null],["funding","UST",400,0,null,null,null]]]`)
			require.NoError(t, ex.wsHandleData(t.Context(), conn, snapshot), "a wallet snapshot must be handled")
			assert.Equal(t, []string{`[0,"calc",null,[["wallet_exchange_UST"],["wallet_margin_UST"],["wallet_margin_USTF0"],["wallet_funding_UST"]]]`}, conn.messages(), "each wallet's available balance should be asked for")
			for _, w := range [][2]string{{"exchange", "UST"}, {"margin", "UST"}, {"margin", "USTF0"}, {"funding", "UST"}} {
				calculated := []byte(`[0,"wu",["` + w[0] + `","` + w[1] + `",500,0,500,null,null]]`)
				require.NoError(t, ex.wsHandleData(t.Context(), conn, calculated), "a wallet update must be handled")
				assert.Empty(t, conn.messages(), "a calculated available balance should not be asked for")
				require.NoError(t, ex.wsHandleData(t.Context(), conn, snapshot), "a wallet snapshot must be handled")
				assert.Equal(t, []string{`[0,"calc",null,[["wallet_` + w[0] + `_` + w[1] + `"]]]`}, conn.messages(), "only the wallet whose available balance has arrived should be asked for again")
			}
		})
	})
}

func TestWebsocketWalletCalcsRequest(t *testing.T) {
	t.Parallel()
	assert.Equal(t, 10*time.Second, wsWalletCalcWait, "the wait before a calc request is asked for again should be the README's 10 seconds")
	// Bitfinex can answer a calc request sent too quickly with an error, which leaves the request unanswered
	synctest.Test(t, func(t *testing.T) {
		// The fake clock starts on a whole second, which would hide a wait kept in whole seconds or milliseconds
		time.Sleep(750500500 * time.Nanosecond)
		calcs := newWebsocketWalletCalcs()
		btc, eth := []string{"wallet_exchange_BTC"}, []string{"wallet_exchange_ETH"}
		btcFirst, ethFirst := []string{btc[0], eth[0]}, []string{eth[0], btc[0]}
		assert.Equal(t, btc, calcs.request([]string{btc[0], btc[0]}), "an available balance should be asked for, and only once when listed twice")
		time.Sleep(wsWalletCalcWait / 2)
		assert.Equal(t, eth, calcs.request(eth), "another wallet's available balance should be asked for")
		assert.Empty(t, calcs.request(nil), "no available balance should be asked for when none is wanted")
		assert.Empty(t, calcs.request(btc), "an available balance asked for within the wait should not be asked for again")
		assert.Empty(t, calcs.request(btc), "an available balance asked for within the wait should not be asked for again")
		time.Sleep(wsWalletCalcWait/2 - time.Nanosecond)
		assert.Empty(t, calcs.request(btcFirst), "available balances asked for within the wait should not be asked for again")
		time.Sleep(time.Nanosecond)
		assert.Equal(t, btc, calcs.request(ethFirst), "only the available balance whose request has gone unanswered for the wait should be asked for again")
		assert.Empty(t, calcs.request(btc), "an available balance asked for again should not be asked for at once")
		time.Sleep(wsWalletCalcWait / 2)
		assert.Equal(t, eth, calcs.request(btcFirst), "an available balance whose request has gone unanswered for the wait should be asked for again")
		time.Sleep(wsWalletCalcWait/2 - time.Nanosecond)
		assert.Empty(t, calcs.request(btc), "an available balance asked for again within the wait should not be asked for again")
		time.Sleep(time.Nanosecond)
		assert.Equal(t, btc, calcs.request(btc), "an available balance asked for again should be asked for once more after another wait")
		assert.Empty(t, calcs.request(eth), "another wallet's available balance asked for within the wait should not be asked for again when one is asked for again")
		time.Sleep(3*wsWalletCalcWait + wsWalletCalcWait/2)
		assert.Equal(t, btcFirst, calcs.request(btcFirst), "available balances whose requests went unanswered long ago should be asked for again")
		time.Sleep(wsWalletCalcWait / 2)
		assert.Empty(t, calcs.request(btcFirst), "available balances asked for again within the wait should not be asked for again")
		time.Sleep(wsWalletCalcWait / 2)
		withNew := []string{btc[0], "wallet_exchange_SOL", eth[0]}
		assert.Equal(t, withNew, calcs.request(withNew), "a new wallet's available balance and those whose requests have gone unanswered for the wait, past a minute's end, should all be asked for")
		time.Sleep(6*wsWalletCalcWait + wsWalletCalcWait/2)
		assert.Empty(t, calcs.request(nil), "no available balance should be asked for when none is wanted, even with requests gone unanswered for the wait")
		assert.Equal(t, btc, calcs.request(btc), "an available balance whose request has gone unanswered for over a minute should be asked for again")
		assert.Equal(t, eth, calcs.request(eth), "another wallet's available balance whose request has gone unanswered for the wait should still be asked for after one is asked for again")
	})
}

func TestWebsocketWalletCalcsDone(t *testing.T) {
	t.Parallel()
	// On the bubble's clock, as a run stalled for wsWalletCalcWait would rightly ask for every wallet again
	synctest.Test(t, func(t *testing.T) {
		w := newWebsocketWalletCalcs()
		wallets := []string{"wallet_exchange_BTC", "wallet_exchange_ETH", "wallet_margin_UST", "wallet_margin_BTC", "wallet_margin_USTF0", "wallet_funding_BTC"}
		require.Equal(t, wallets, w.request(wallets), "request must mark every wallet asked")
		w.done(wallets[0], wallets[2], "wallet_exchange_SOL")
		assert.Equal(t, []string{wallets[0], wallets[2]}, w.request(wallets), "done should forget the wallets it names, and only them")
	})
}

func TestWebsocketWalletCalcsReset(t *testing.T) {
	t.Parallel()
	// On the bubble's clock, as a run stalled for wsWalletCalcWait would rightly ask for every wallet again
	synctest.Test(t, func(t *testing.T) {
		w := newWebsocketWalletCalcs()
		wallets := []string{"wallet_exchange_BTC", "wallet_exchange_ETH"}
		require.Equal(t, wallets, w.request(wallets), "request must mark every wallet asked")
		w.reset()
		assert.Equal(t, wallets, w.request(wallets), "reset should forget every wallet")
		assert.Empty(t, w.request(wallets), "reset should leave the calc requests ready to hold wallets")
	})
}

func TestWebsocketRelayAccountSnapshot(t *testing.T) {
	t.Parallel()
	const snapshot = `[0,"ps",[["tETHUST","ACTIVE",0.2,153.71],["tBTCUSD","ACTIVE",-1,82200]]]`
	for _, tc := range []struct {
		name  string
		frame string
		exp   []any
		err   error
	}{
		{name: "two records", frame: snapshot, exp: []any{[]PositionResponse{
			{Symbol: "tETHUST", Status: "ACTIVE", Amount: 0.2, BasePrice: 153.71},
			{Symbol: "tBTCUSD", Status: "ACTIVE", Amount: -1, BasePrice: 82200},
		}}},
		{name: "a record that is not an array", frame: `[0,"ps",[["tETHUST"],1]]`, err: json.ErrTupleNotArray},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, _ := newAccountTestExchange(t)
			require.ErrorIsf(t, wsRelayAccountSnapshot[PositionResponse](t.Context(), ex, []byte(tc.frame)), tc.err, "wsRelayAccountSnapshot must return the expected error for a snapshot of %s", tc.name)
			assert.Equalf(t, tc.exp, relayedPayloads(ex), "wsRelayAccountSnapshot should relay the records of a snapshot of %s together, and none of one it refuses", tc.name)
		})
	}
	t.Run("no records", func(t *testing.T) {
		t.Parallel()
		ex, _ := newAccountTestExchange(t)
		require.NoError(t, wsRelayAccountSnapshot[PositionResponse](t.Context(), ex, []byte(`[0,"ps",[]]`)), "wsRelayAccountSnapshot must not error for an empty snapshot")
		relayed := relayedPayloads(ex)
		require.Len(t, relayed, 1, "wsRelayAccountSnapshot must relay an empty snapshot, which shows the account holds no such records")
		assert.IsType(t, []PositionResponse{}, relayed[0], "wsRelayAccountSnapshot should relay an empty snapshot as a list of records")
		assert.Empty(t, relayed[0], "wsRelayAccountSnapshot should relay no record of an empty snapshot")
	})
	t.Run("records it cannot relay", func(t *testing.T) {
		t.Parallel()
		ex, _ := newAccountTestExchange(t)
		errFull := fillRelay(t, ex)
		assert.ErrorIs(t, wsRelayAccountSnapshot[PositionResponse](t.Context(), ex, []byte(snapshot)), errFull, "wsRelayAccountSnapshot should report records it cannot relay")
	})
}

func TestWebsocketRelayAccountUpdate(t *testing.T) {
	t.Parallel()
	const update = `[0,"pu",["tBTCUSD","ACTIVE",0.5]]`
	for _, tc := range []struct {
		name  string
		frame string
		exp   []any
		err   error
	}{
		{name: "a record", frame: update, exp: []any{&PositionResponse{Symbol: "tBTCUSD", Status: "ACTIVE", Amount: 0.5}}},
		{name: "a record that is not an array", frame: `[0,"pu",{}]`, err: json.ErrTupleNotArray},
		{name: "a record whose amount is not a number", frame: `[0,"pu",["tBTCUSD","ACTIVE","x"]]`, err: json.ErrTupleElementType},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, _ := newAccountTestExchange(t)
			require.ErrorIsf(t, wsRelayAccountUpdate[PositionResponse](t.Context(), ex, []byte(tc.frame)), tc.err, "wsRelayAccountUpdate must return the expected error for %s", tc.name)
			assert.Equalf(t, tc.exp, relayedPayloads(ex), "wsRelayAccountUpdate should relay only a record it can read, for %s", tc.name)
		})
	}
	t.Run("a record it cannot relay", func(t *testing.T) {
		t.Parallel()
		ex, _ := newAccountTestExchange(t)
		errFull := fillRelay(t, ex)
		assert.ErrorIs(t, wsRelayAccountUpdate[PositionResponse](t.Context(), ex, []byte(update)), errFull, "wsRelayAccountUpdate should report a record it cannot relay")
	})
}

func TestWebsocketWalletCalc(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	// On the bubble's clock, as a run stalled for wsWalletCalcWait would rightly ask for the wallet again
	synctest.Test(t, func(t *testing.T) {
		const calc = "wallet_exchange_BTC"
		wallet := WalletResponse{Type: WalletTypeExchange, Currency: currency.BTC, Balance: 1}
		others := []string{"wallet_margin_UST"}
		calcs := ex.wsWalletCalc(&wallet, others)
		assert.Equal(t, []string{others[0], calc}, calcs, "wsWalletCalc should add the calc request of a wallet without its available balance")
		require.Equal(t, calcs, ex.wsWalletCalcs.request(calcs), "request must mark every wallet asked")
		available := 0.0
		wallet.AvailableBalance = &available
		assert.Equal(t, others, ex.wsWalletCalc(&wallet, others), "wsWalletCalc should add nothing for a wallet with its available balance, zero included")
		assert.Equal(t, []string{calc}, ex.wsWalletCalcs.request(calcs), "wsWalletCalc should forget the calc request of a wallet whose available balance has arrived, and only its")
	})
}

func TestWebsocketRequestWalletCalcs(t *testing.T) {
	t.Parallel()
	calcs := make([]string, wsMaxCalcRequests+1)
	batch := make([][1]string, len(calcs))
	for i := range calcs {
		calcs[i] = "wallet_funding_C" + strconv.Itoa(i)
		batch[i] = [1]string{calcs[i]}
	}
	full, err := json.Marshal(batch[:wsMaxCalcRequests])
	require.NoError(t, err, "Marshal must not error")
	// Bitfinex takes 30 calculations a request, so one more takes a second
	first, second := `[0,"calc",null,`+string(full)+`]`, `[0,"calc",null,[["wallet_funding_C30"]]]`
	errUnsent, errUnsentToo := errors.New("unsent"), errors.New("unsent too")
	for _, tc := range []struct {
		name  string
		calcs []string
		// errs are the errors sending each request, sent the requests that leaves sent, and reported the errors returned
		errs     []error
		sent     []string
		reported []error
		again    []string
	}{
		{name: "no calculations", errs: []error{errUnsent}},
		{name: "every request sent", calcs: calcs, errs: []error{nil}, sent: []string{first, second}},
		{name: "no request sent", calcs: calcs, errs: []error{errUnsent, errUnsentToo}, reported: []error{errUnsent, errUnsentToo}, again: []string{first, second}},
		{name: "only the first request sent", calcs: calcs, errs: []error{nil, errUnsent}, sent: []string{first}, reported: []error{errUnsent}, again: []string{second}},
		{name: "only the second request sent", calcs: calcs, errs: []error{errUnsent, nil}, sent: []string{second}, reported: []error{errUnsent}, again: []string{first}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, conn := newAccountTestExchange(t)
			// On the bubble's clock, as a run stalled for wsWalletCalcWait would rightly ask for every wallet again
			synctest.Test(t, func(t *testing.T) {
				unsendable := &unsendableConnection{scriptedConnection: &scriptedConnection{Connection: conn.Connection}, errs: tc.errs}
				err := ex.wsRequestWalletCalcs(t.Context(), unsendable, tc.calcs)
				assert.Equal(t, len(tc.reported) == 0, err == nil, "wsRequestWalletCalcs should report only requests it cannot send")
				for _, unsent := range tc.reported {
					assert.ErrorIs(t, err, unsent, "wsRequestWalletCalcs should report each request it cannot send")
				}
				assert.Equal(t, tc.sent, unsendable.sent, "wsRequestWalletCalcs should send every other request, of as many calculations as Bitfinex takes")
				require.NoError(t, ex.wsRequestWalletCalcs(t.Context(), conn, tc.calcs), "wsRequestWalletCalcs must not error")
				assert.Equal(t, tc.again, conn.messages(), "wsRequestWalletCalcs should ask again only for the calculations whose requests were not sent")
				require.NoError(t, ex.wsRequestWalletCalcs(t.Context(), conn, tc.calcs), "wsRequestWalletCalcs must not error")
				assert.Empty(t, conn.messages(), "wsRequestWalletCalcs should not ask again for calculations Bitfinex has yet to send")
			})
		})
	}
}

func TestWebsocketHandleMarginInfo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		frame string
		exp   []any
		err   error
	}{
		{
			name: "the account's margin summary", frame: `[0,"miu",["base",[-13.01,0.5,49331.7,49318.69,27]]]`,
			exp: []any{&MarginInfoBaseResponse{Key: marginInfoKeyBase, Info: MarginInfoBase{UserProfitLoss: -13.01, UserSwaps: 0.5, MarginBalance: 49331.7, MarginNet: 49318.69, MarginMinimum: 27}}},
		},
		{
			name: "a trading pair's buying power", frame: `[0,"miu",["sym","tETHUSD",[149361.1,149639.26,830.02,895.07]]]`,
			exp: []any{&MarginInfoSymbolResponse{Key: marginInfoKeySymbol, Symbol: "tETHUSD", Info: MarginInfoSymbol{TradableBalance: 149361.1, GrossBalance: 149639.26, BuyAmount: 830.02, SellAmount: 895.07}}},
		},
		{name: "an unknown key", frame: `[0,"miu",["novel",[1]]]`, err: errWebsocketMalformedFrame},
		{name: "no key", frame: `[0,"miu",[]]`, err: errWebsocketMalformedFrame},
		{name: "a margin summary that is not an array", frame: `[0,"miu",["base",{}]]`, err: json.ErrTupleNotArray},
		{name: "a trading pair's buying power that is not an array", frame: `[0,"miu",["sym","tETHUSD",{}]]`, err: json.ErrTupleNotArray},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, _ := newAccountTestExchange(t)
			require.ErrorIsf(t, ex.wsHandleMarginInfo(t.Context(), []byte(tc.frame)), tc.err, "wsHandleMarginInfo must return the expected error for %s", tc.name)
			assert.Equalf(t, tc.exp, relayedPayloads(ex), "wsHandleMarginInfo should relay only margin info it can read, for %s", tc.name)
		})
	}
}

func TestWebsocketHandleNotification(t *testing.T) {
	// Not parallel, as other tests sharing the CPU could push it past its time limits
	ex, conn := newAccountTestExchange(t)
	answer := []byte(`[0,"n",[1575287438515,"oc-req",null,null,[1185815100],null,"SUCCESS","Submitted for cancellation; waiting for confirmation."]]`)
	responses, err := conn.MatchReturnResponses(t.Context(), wsInputSignature(wsOrderCancelRequest, "1185815100"), 1)
	require.NoError(t, err, "MatchReturnResponses must not error")
	require.NoError(t, ex.wsHandleNotification(t.Context(), conn, answer), "wsHandleNotification must not error for a notification a request awaits")
	assert.Equal(t, answer, matchedResponse(t, responses), "wsHandleNotification should pass a notification to the request it answers")
	assert.Empty(t, relayedPayloads(ex), "wsHandleNotification should not relay a notification a request awaited")

	unawaited := &Notification[json.RawMessage]{
		Time: types.Time(time.UnixMilli(1575287438515)), Type: wsOrderCancelRequest, Data: json.RawMessage(`[1185815100]`), Status: "SUCCESS",
		Text: "Submitted for cancellation; waiting for confirmation.",
	}
	require.NoError(t, ex.wsHandleNotification(t.Context(), conn, answer), "wsHandleNotification must not error for a notification no request awaits")
	assert.Equal(t, []any{unawaited}, relayedPayloads(ex), "wsHandleNotification should relay the notification of a request another client sent")
	require.NoError(t, ex.wsHandleNotification(t.Context(), conn, []byte(`[0,"n",[1575287438515,"uca",null,null,["price:tBTCUSD:7600","price"],null,"SUCCESS","alert"]]`)), "wsHandleNotification must not error for a price alert")
	assert.Equal(t, []any{&Notification[json.RawMessage]{
		Time: types.Time(time.UnixMilli(1575287438515)), Type: "uca", Data: json.RawMessage(`["price:tBTCUSD:7600","price"]`), Status: "SUCCESS", Text: "alert",
	}}, relayedPayloads(ex), "wsHandleNotification should relay a notification answering no request")
	assert.ErrorIs(t, ex.wsHandleNotification(t.Context(), conn, []byte(`[0,"n",{}]`)), json.ErrTupleNotArray, "wsHandleNotification should refuse a notification that is not an array")
	errFull := fillRelay(t, ex)
	assert.ErrorIs(t, ex.wsHandleNotification(t.Context(), conn, answer), errFull, "wsHandleNotification should report a notification it cannot relay")
}

func TestWebsocketDerivativesWallet(t *testing.T) { //nolint:tparallel // the test has its own exchange, which its cases share in order
	t.Parallel()
	ex, conn := newAccountTestExchange(t)
	creds := &accounts.Credentials{Key: testAPIKey, Secret: testAPISecret}
	// The margin wallet is also the derivatives wallet, holding each derivative's collateral as a derivative currency
	snapshot := []byte(`[0,"ws",[["margin","UST",100,0,80,null,null],["margin","USTF0",500,0,300,null,null],["margin","BTCF0",0.01,0,null,null,null]]]`)
	require.NoError(t, ex.wsHandleData(t.Context(), conn, snapshot), "a wallet snapshot must be handled")
	relayed := relayedPayloads(ex)
	require.Len(t, relayed, 1, "the wallet snapshot must be relayed")
	subAccts, ok := relayed[0].(accounts.SubAccounts)
	require.True(t, ok, "the wallet snapshot must be relayed as sub accounts")
	assets := make([]asset.Item, len(subAccts))
	for i := range subAccts {
		assets[i] = subAccts[i].AssetType
	}
	assert.ElementsMatch(t, []asset.Item{asset.Margin, asset.USDTMarginedFutures, asset.CoinMarginedFutures}, assets, "the margin wallet's balances should be relayed under the asset each funds")
	// Serial, as GetBalance is called on ex again after these cases
	for _, tc := range []struct {
		a                 asset.Item
		c                 currency.Code
		total, hold, free float64
	}{
		{a: asset.Margin, c: currency.UST, total: 100, hold: 20, free: 80},
		{a: asset.USDTMarginedFutures, c: testDerivativePair.Quote, total: 500, hold: 200, free: 300},
		{a: asset.CoinMarginedFutures, c: testCoinMarginedPair.Quote, total: 0.01, hold: 0.01},
	} {
		t.Run(tc.a.String()+" "+tc.c.String(), func(t *testing.T) {
			b, err := ex.Accounts.GetBalance("", creds, tc.a, tc.c)
			require.NoErrorf(t, err, "GetBalance must not error for %s %s", tc.a, tc.c)
			assert.Equalf(t, tc.total, b.Total, "the stored %s %s total should be the wallet's balance", tc.a, tc.c)
			assert.Equalf(t, tc.hold, b.Hold, "the stored %s %s hold should be what the wallet's available balance leaves", tc.a, tc.c)
			assert.Equalf(t, tc.free, b.Free, "the stored %s %s free balance should be the wallet's available balance", tc.a, tc.c)
		})
	}
	_, err := ex.Accounts.GetBalance("", creds, asset.Margin, testDerivativePair.Quote)
	assert.ErrorIs(t, err, accounts.ErrNoBalances, "the derivatives' collateral should not be stored as a margin balance")
	assert.Equal(t, []string{`[0,"calc",null,[["wallet_margin_BTCF0"]]]`}, conn.messages(), "Bitfinex should be asked to calculate the collateral's available balance")
}

func TestWebsocketHandleOrder(t *testing.T) { //nolint:tparallel // the test has its own exchange, which its cases share in order
	t.Parallel()
	ex, conn := newAccountTestExchange(t)
	const partial = `[1185815098,null,1575287436979,"tETHUSD",1575287438515,1575287438519,-0.75,-1,"LIMIT",null,null,null,0,"PARTIALLY FILLED @ 230.0(-0.25)",null,null,230,230,0,0,null,null,null,0,0,null,null,null,"API>BFX",null,null,null]`
	// The cases share ex in order, so each also checks that a call keeps nothing from the last
	for _, tc := range []struct {
		closed bool
		exp    order.Status
	}{
		{exp: order.PartiallyFilled},
		{closed: true, exp: order.PartiallyFilledCancelled},
	} {
		t.Run("closed "+strconv.FormatBool(tc.closed), func(t *testing.T) {
			require.NoErrorf(t, ex.wsHandleOrder(t.Context(), tc.closed, []byte(`[0,"ou",`+partial+`]`)), "wsHandleOrder must not error, closed %t", tc.closed)
			relayed := relayedPayloads(ex)
			require.Lenf(t, relayed, 1, "wsHandleOrder must relay the order, closed %t", tc.closed)
			d, ok := relayed[0].(*order.Detail)
			require.Truef(t, ok, "wsHandleOrder must relay the order as an order detail, closed %t", tc.closed)
			assert.Equalf(t, tc.exp, d.Status, "wsHandleOrder should report a partially filled order %s, closed %t", tc.exp, tc.closed)
		})
	}
	// Serial, as the cases share ex, on which wsHandleOrder is called again after them
	for event, exp := range map[string]order.Status{"on": order.PartiallyFilled, "ou": order.PartiallyFilled, "oc": order.PartiallyFilledCancelled} {
		t.Run(event, func(t *testing.T) {
			require.NoErrorf(t, ex.wsHandleAccountEvent(t.Context(), conn, []byte(`[0,"`+event+`",`+partial+`]`)), "wsHandleAccountEvent must not error for an %s event", event)
			relayed := relayedPayloads(ex)
			require.Lenf(t, relayed, 1, "wsHandleAccountEvent must relay the order of an %s event", event)
			d, ok := relayed[0].(*order.Detail)
			require.Truef(t, ok, "wsHandleAccountEvent must relay the order of an %s event as an order detail", event)
			assert.Equalf(t, exp, d.Status, "wsHandleAccountEvent should report a partially filled order of an %s event %s", event, exp)
		})
	}
	assert.ErrorIs(t, ex.wsHandleOrder(t.Context(), true, []byte(`[0,"oc",{}]`)), json.ErrTupleNotArray, "wsHandleOrder should refuse an order that is not an array")
	assert.ErrorIs(t, ex.wsHandleOrder(t.Context(), true, []byte(`[0,"oc",[1,null,null,"tETHUSD",null,null,1,1,"NOVEL"]]`)), order.ErrUnrecognisedOrderType, "wsHandleOrder should refuse an order of an unknown type")
	// Last, as it leaves ex's relay full
	t.Run("a full relay", func(t *testing.T) {
		errFull := fillRelay(t, ex)
		assert.ErrorIs(t, ex.wsHandleOrder(t.Context(), false, []byte(`[0,"ou",`+partial+`]`)), errFull, "wsHandleOrder should report an order it cannot relay")
	})
}

func TestWebsocketHandleOrders(t *testing.T) {
	t.Parallel()
	ex, _ := newAccountTestExchange(t)
	const open = `[1185815098,null,1575287436979,"tETHUSD",1575287438515,1575287438519,-2.5,-2.5,"LIMIT",null,null,null,0,"ACTIVE",null,null,230,0,0,0,null,null,null,0,0,null,null,null,"API>BFX",null,null,null]`
	const novel = `[1,null,null,"tETHUSD",null,null,1,1,"NOVEL"]`
	exp := []order.Detail{{
		Exchange: ex.Name, OrderID: "1185815098", ClientOrderID: "1575287436979", Pair: testETHUSD, AssetType: asset.Margin, Side: order.Sell, Type: order.Limit,
		Status: order.Active, Price: 230, Amount: 2.5, RemainingAmount: 2.5, Date: time.UnixMilli(1575287438515), LastUpdated: time.UnixMilli(1575287438519),
	}}
	require.NoError(t, ex.wsHandleOrders(t.Context(), []byte(`[0,"os",[`+open+`]]`)), "wsHandleOrders must not error for a snapshot of an open order")
	assert.Equal(t, []any{exp}, relayedPayloads(ex), "wsHandleOrders should relay the snapshot's orders as order details")
	assert.ErrorIs(t, ex.wsHandleOrders(t.Context(), []byte(`[0,"os",[`+novel+`,`+open+`]]`)), order.ErrUnrecognisedOrderType, "wsHandleOrders should report an order of an unknown type")
	assert.Equal(t, []any{exp}, relayedPayloads(ex), "wsHandleOrders should relay the snapshot's other orders")
	assert.ErrorIs(t, ex.wsHandleOrders(t.Context(), []byte(`[0,"os",[`+novel+`]]`)), order.ErrUnrecognisedOrderType, "wsHandleOrders should report a snapshot holding no order it can relay")
	require.NoError(t, ex.wsHandleOrders(t.Context(), []byte(`[0,"os",[]]`)), "wsHandleOrders must not error for an empty snapshot")
	assert.Empty(t, relayedPayloads(ex), "wsHandleOrders should relay nothing for a snapshot holding no order it can relay")
	assert.ErrorIs(t, ex.wsHandleOrders(t.Context(), []byte(`[0,"os",{}]`)), json.ErrTupleElementType, "wsHandleOrders should refuse a snapshot that is not an array")

	t.Run("orders it cannot relay", func(t *testing.T) {
		t.Parallel()
		ex, _ := newAccountTestExchange(t)
		errFull := fillRelay(t, ex)
		assert.ErrorIs(t, ex.wsHandleOrders(t.Context(), []byte(`[0,"os",[`+open+`]]`)), errFull, "wsHandleOrders should report orders it cannot relay")
	})
	t.Run("a partly filled order on another pair", func(t *testing.T) {
		t.Parallel()
		ex, _ := newAccountTestExchange(t)
		const partial = `[1185815099,null,null,"tBTCUSD",1575287438516,1575287438520,0.5,1.5,"EXCHANGE LIMIT",null,null,null,0,"PARTIALLY FILLED @ 7300.0(1.0)",null,null,7310,7300,0,0,null,null,null,0,0,null,null,null,"API>BFX",null,null,null]`
		require.NoError(t, ex.wsHandleOrders(t.Context(), []byte(`[0,"os",[`+open+`,`+partial+`]]`)), "wsHandleOrders must not error for a snapshot of two orders")
		orders := append(slices.Clone(exp), order.Detail{
			OrderID: "1185815099", Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Status: order.PartiallyFilled,
			Price: 7310, Amount: 1.5, RemainingAmount: 0.5, ExecutedAmount: 1, AverageExecutedPrice: 7300, Date: time.UnixMilli(1575287438516), LastUpdated: time.UnixMilli(1575287438520),
		})
		orders[0].Exchange, orders[1].Exchange = ex.Name, ex.Name
		assert.Equal(t, []any{orders}, relayedPayloads(ex), "wsHandleOrders should relay each order on its own pair and with its own status")
	})
	t.Run("orders around those it cannot read", func(t *testing.T) {
		t.Parallel()
		ex, _ := newAccountTestExchange(t)
		const otherID = "1185815099"
		err := ex.wsHandleOrders(t.Context(), []byte(`[0,"os",[`+open+`,`+novel+`,[2,null,null,"tETHUSD",null,null,0,0,"LIMIT"],`+strings.Replace(open, exp[0].OrderID, otherID, 1)+`]]`))
		assert.ErrorIs(t, err, order.ErrUnrecognisedOrderType, "wsHandleOrders should report an order of an unknown type")
		assert.ErrorIs(t, err, errOrderSideUnresolved, "wsHandleOrders should report an order without a side too")
		for _, refused := range []string{"order 1:", "order 2:"} {
			assert.ErrorContains(t, err, refused, "wsHandleOrders should name each order it cannot read")
		}
		orders := slices.Repeat(exp, 2)
		orders[0].Exchange, orders[1].Exchange, orders[1].OrderID = ex.Name, ex.Name, otherID
		assert.Equal(t, []any{orders}, relayedPayloads(ex), "wsHandleOrders should relay the orders around those it cannot read")
	})
	t.Run("an order it cannot read beside one it cannot relay", func(t *testing.T) {
		t.Parallel()
		ex, _ := newAccountTestExchange(t)
		errFull := fillRelay(t, ex)
		err := ex.wsHandleOrders(t.Context(), []byte(`[0,"os",[`+novel+`,`+open+`]]`))
		assert.ErrorIs(t, err, errFull, "wsHandleOrders should report the order it cannot relay")
		assert.ErrorIs(t, err, order.ErrUnrecognisedOrderType, "wsHandleOrders should report the order it cannot read")
	})
}

func TestWebsocketHandleAccountTrade(t *testing.T) {
	t.Parallel()
	ex, _ := newAccountTestExchange(t)
	ethUST := currency.NewPair(currency.ETH, currency.UST)
	executedFrame := accountFixtureFrames(t)[8]
	eventType, err := jsonparser.GetString(executedFrame, "[1]")
	require.NoError(t, err, "the trade executed event's type must be read")
	executed := AccountTradeResponse{
		ID: 402088407, Symbol: "tETHUST", ExecutedAt: types.Time(time.UnixMilli(1574963975602)), OrderID: 34938060782, ExecutedAmount: -0.2, ExecutedPrice: 153.57,
		OrderType: OrderTypeMarket, Maker: -1,
	}
	require.NoError(t, ex.wsHandleAccountTrade(t.Context(), eventType, executedFrame), "wsHandleAccountTrade must not error for a trade executed")
	assert.Equal(t, []any{&executed}, relayedPayloads(ex), "wsHandleAccountTrade should relay a trade executed, without a fill")

	updated := executed
	updated.Fee, updated.FeeCurrency, updated.ClientOrderID = -0.061668, currency.USD, 1714466193700
	updateFrame := []byte(`[0,"tu",[402088407,"tETHUST",1574963975602,34938060782,-0.2,153.57,"MARKET",0,-1,-0.061668,"USD",1714466193700]]`)
	require.NoError(t, ex.wsHandleAccountTrade(t.Context(), "tu", updateFrame), "wsHandleAccountTrade must not error for a trade's execution update")
	assert.Equal(t, []any{&updated, []fill.Data{{
		ID: "402088407", Timestamp: time.UnixMilli(1574963975602), Exchange: ex.Name, AssetType: asset.Margin, CurrencyPair: ethUST, Side: order.Sell,
		OrderID: "34938060782", ClientOrderID: "1714466193700", TradeID: "402088407", Price: 153.57, Amount: 0.2,
	}}}, relayedPayloads(ex), "wsHandleAccountTrade should relay a trade's execution update, and the trade as a fill")
	require.NoError(t, ex.wsHandleAccountTrade(t.Context(), "tu", []byte(`[0,"tu",[402088408,"tETHUST",1574963975602,34938060782,0.1,153.57,"EXCHANGE MARKET",0,1,-0.03,"USD",0]]`)), "wsHandleAccountTrade must not error for a trade without a client order ID")
	assert.Equal(t, []any{&AccountTradeResponse{
		ID: 402088408, Symbol: "tETHUST", ExecutedAt: executed.ExecutedAt, OrderID: 34938060782, ExecutedAmount: 0.1, ExecutedPrice: 153.57,
		OrderType: ExchangeOrderTypePrefix + OrderTypeMarket, Maker: 1, Fee: -0.03, FeeCurrency: currency.USD,
	}, []fill.Data{{
		ID: "402088408", Timestamp: time.UnixMilli(1574963975602), Exchange: ex.Name, AssetType: asset.Spot, CurrencyPair: ethUST, Side: order.Buy,
		OrderID: "34938060782", TradeID: "402088408", Price: 153.57, Amount: 0.1,
	}}}, relayedPayloads(ex), "wsHandleAccountTrade should relay a spot buy and its fill, without a client order ID")

	// Serial, as wsHandleAccountTrade is called on ex again after these cases
	for _, tc := range []struct {
		name, frame string
		err         error
	}{
		{name: "a trade that is not an array", frame: `[0,"tu",{}]`, err: json.ErrTupleNotArray},
		{name: "a trade on a symbol that is not a pair", frame: `[0,"tu",[1,"tX",1574963975602,2,1,153.57,"MARKET",0,-1,0,"USD",0]]`, err: errSymbolUnparsable},
		{name: "a trade without an amount", frame: `[0,"tu",[1,"tETHUST",1574963975602,2,0,153.57,"MARKET",0,-1,0,"USD",0]]`, err: errOrderSideUnresolved},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.ErrorIsf(t, ex.wsHandleAccountTrade(t.Context(), "tu", []byte(tc.frame)), tc.err, "wsHandleAccountTrade should refuse %s", tc.name)
		})
	}
	relayedPayloads(ex)
	ex.Features.Enabled.FillsFeed = false
	require.NoError(t, ex.wsHandleAccountTrade(t.Context(), "tu", updateFrame), "wsHandleAccountTrade must not error with the fills feed off")
	assert.Equal(t, []any{&updated}, relayedPayloads(ex), "wsHandleAccountTrade should relay a trade's execution update alone with the fills feed off")
	errFull := fillRelay(t, ex)
	assert.ErrorIs(t, ex.wsHandleAccountTrade(t.Context(), eventType, executedFrame), errFull, "wsHandleAccountTrade should report a trade it cannot relay")

	t.Run("a derivative trade", func(t *testing.T) {
		t.Parallel()
		ex, _ := newAccountTestExchange(t)
		require.NoError(t, ex.wsHandleAccountTrade(t.Context(), "tu", []byte(`[0,"tu",[402088409,"tBTCF0:USTF0",1574963975602,34938060783,0.1,8000,"MARKET",0,1,-0.03,"USTF0",0]]`)), "wsHandleAccountTrade must not error for a derivative trade")
		assert.Equal(t, []any{&AccountTradeResponse{
			ID: 402088409, Symbol: "tBTCF0:USTF0", ExecutedAt: executed.ExecutedAt, OrderID: 34938060783, ExecutedAmount: 0.1, ExecutedPrice: 8000,
			OrderType: OrderTypeMarket, Maker: 1, Fee: -0.03, FeeCurrency: testDerivativePair.Quote,
		}, []fill.Data{{
			ID: "402088409", Timestamp: time.UnixMilli(1574963975602), Exchange: ex.Name, AssetType: asset.USDTMarginedFutures, CurrencyPair: testDerivativeSymbolPair, Side: order.Buy,
			OrderID: "34938060783", TradeID: "402088409", Price: 8000, Amount: 0.1,
		}}}, relayedPayloads(ex), "wsHandleAccountTrade should relay a derivative trade, and its fill under the trade's asset")
	})
	t.Run("a limit order's trade below its price, earning a rebate", func(t *testing.T) {
		t.Parallel()
		ex, _ := newAccountTestExchange(t)
		require.NoError(t, ex.wsHandleAccountTrade(t.Context(), "tu", []byte(`[0,"tu",[402088410,"tETHUST",1574963975602,34938060784,0.1,153.57,"LIMIT",155,1,0.003,"UST",0]]`)), "wsHandleAccountTrade must not error for a trade earning a rebate")
		assert.Equal(t, []any{&AccountTradeResponse{
			ID: 402088410, Symbol: "tETHUST", ExecutedAt: executed.ExecutedAt, OrderID: 34938060784, ExecutedAmount: 0.1, ExecutedPrice: 153.57,
			OrderType: OrderTypeLimit, OrderPrice: 155, Maker: 1, Fee: 0.003, FeeCurrency: currency.UST,
		}, []fill.Data{{
			ID: "402088410", Timestamp: time.UnixMilli(1574963975602), Exchange: ex.Name, AssetType: asset.Margin, CurrencyPair: ethUST, Side: order.Buy,
			OrderID: "34938060784", TradeID: "402088410", Price: 153.57, Amount: 0.1,
		}}}, relayedPayloads(ex), "wsHandleAccountTrade should relay a trade earning a rebate, and its fill at the price it executed at rather than its order's")
	})
	t.Run("a maker's sell, dated by its execution", func(t *testing.T) {
		t.Parallel()
		ex, _ := newAccountTestExchange(t)
		require.NoError(t, ex.wsHandleAccountTrade(t.Context(), "tu", []byte(`[0,"tu",[402088411,"tETHUST",1574963975602,34938060785,-0.1,153.57,"LIMIT",153.57,1,-0.015,"UST",0],1574963976001]`)), "wsHandleAccountTrade must not error for a maker's sell")
		assert.Equal(t, []any{&AccountTradeResponse{
			ID: 402088411, Symbol: "tETHUST", ExecutedAt: executed.ExecutedAt, OrderID: 34938060785, ExecutedAmount: -0.1, ExecutedPrice: 153.57,
			OrderType: OrderTypeLimit, OrderPrice: 153.57, Maker: 1, Fee: -0.015, FeeCurrency: currency.UST,
		}, []fill.Data{{
			ID: "402088411", Timestamp: time.UnixMilli(1574963975602), Exchange: ex.Name, AssetType: asset.Margin, CurrencyPair: ethUST, Side: order.Sell,
			OrderID: "34938060785", TradeID: "402088411", Price: 153.57, Amount: 0.1,
		}}}, relayedPayloads(ex), "wsHandleAccountTrade should relay a maker's sell, and its fill as a sell as of its execution rather than its event")
	})
	t.Run("a trade its receiver changes", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ex, _ := newAccountTestExchange(t)
			assertRelaysUnshared(t, ex, func() error { return ex.wsHandleAccountTrade(t.Context(), "tu", updateFrame) })
		})
	})
	t.Run("a fill it cannot relay", func(t *testing.T) {
		t.Parallel()
		ex, _ := newAccountTestExchange(t)
		full := stream.NewRelay(1)
		require.NoError(t, full.Send(t.Context(), "full"), "the fills' relay must fill")
		ex.Websocket.Fills.Setup(true, full)
		assert.ErrorContains(t, ex.wsHandleAccountTrade(t.Context(), "tu", updateFrame), "[]fill.Data", "wsHandleAccountTrade should report a fill it cannot relay")
		assert.Equal(t, []any{&updated}, relayedPayloads(ex), "wsHandleAccountTrade should relay a trade before its fill")
	})
}

// assertWalletBalances checks the balances stored for wallets, each under the asset its balance funds
func assertWalletBalances(t *testing.T, ex *Exchange, exp map[asset.Item]map[currency.Code][3]float64) {
	t.Helper()
	creds := &accounts.Credentials{Key: testAPIKey, Secret: testAPISecret}
	for a, balances := range exp {
		for c, b := range balances {
			got, err := ex.Accounts.GetBalance("", creds, a, c)
			require.NoErrorf(t, err, "GetBalance must not error for %s %s", a, c)
			stored := [3]float64{got.Total, got.Free, got.Hold}
			assert.Equalf(t, b, stored, "the stored %s %s balance should be the wallet's total, its available balance free and the rest held", a, c)
		}
	}
}

// relayedWalletBalances returns the balances of the wallets relayed once, which must be all that was relayed, each asset's
// under one sub account
func relayedWalletBalances(t *testing.T, ex *Exchange) map[asset.Item]map[currency.Code][3]float64 {
	t.Helper()
	relayed := relayedPayloads(ex)
	require.Len(t, relayed, 1, "the wallets must be relayed once")
	subAccts, ok := relayed[0].(accounts.SubAccounts)
	require.True(t, ok, "the wallets must be relayed as sub accounts")
	balances := make(map[asset.Item]map[currency.Code][3]float64, len(subAccts))
	for _, s := range subAccts {
		require.NotContainsf(t, balances, s.AssetType, "the %s wallets must be relayed under one sub account", s.AssetType)
		assert.Emptyf(t, s.ID, "the %s wallets should be relayed under a sub account without an ID", s.AssetType)
		balances[s.AssetType] = make(map[currency.Code][3]float64, len(s.Balances))
		for c, b := range s.Balances {
			balances[s.AssetType][c] = [3]float64{b.Total, b.Free, b.Hold}
		}
	}
	return balances
}

func TestWebsocketHandleWallets(t *testing.T) {
	t.Parallel()
	ex, conn := newAccountTestExchange(t)
	require.NoError(t, ex.wsHandleWallets(t.Context(), conn, []byte(`[0,"ws",[["exchange","BTC",1.5,0,1.25,null,null],["funding","USD",820,0,null,null,null]]]`)), "wsHandleWallets must not error")
	exp := map[asset.Item]map[currency.Code][3]float64{
		asset.Spot:          {currency.BTC: {1.5, 1.25, 0.25}},
		asset.MarginFunding: {currency.USD: {820, 0, 820}},
	}
	assert.Equal(t, exp, relayedWalletBalances(t, ex), "wsHandleWallets should relay each wallet under the asset its balance funds")
	assertWalletBalances(t, ex, exp)
	assert.Equal(t, []string{`[0,"calc",null,[["wallet_funding_USD"]]]`}, conn.messages(), "wsHandleWallets should ask Bitfinex to calculate an available balance it has yet to")
	assert.ErrorIs(t, ex.wsHandleWallets(t.Context(), conn, []byte(`[0,"ws",{}]`)), json.ErrTupleElementType, "wsHandleWallets should refuse a snapshot that is not an array")
}

func TestWebsocketHandleWalletUpdate(t *testing.T) {
	t.Parallel()
	ex, conn := newAccountTestExchange(t)
	require.NoError(t, ex.wsHandleWalletUpdate(t.Context(), conn, []byte(`[0,"wu",["margin","UST",100,0,80,null,null]]`)), "wsHandleWalletUpdate must not error")
	exp := map[asset.Item]map[currency.Code][3]float64{asset.Margin: {currency.UST: {100, 80, 20}}}
	assert.Equal(t, exp, relayedWalletBalances(t, ex), "wsHandleWalletUpdate should relay the wallet under the asset its balance funds")
	assertWalletBalances(t, ex, exp)
	assert.Empty(t, conn.messages(), "wsHandleWalletUpdate should not ask for an available balance Bitfinex has sent")
	assert.ErrorIs(t, ex.wsHandleWalletUpdate(t.Context(), conn, []byte(`[0,"wu",{}]`)), json.ErrTupleNotArray, "wsHandleWalletUpdate should refuse an update that is not an array")
}

// credentialLookupCounter counts the account store's credential lookups, which it makes once a save or update
type credentialLookupCounter struct {
	*Exchange
	lookups int
}

// GetCredentials counts a lookup before returning the exchange's credentials
func (c *credentialLookupCounter) GetCredentials(ctx context.Context) (*accounts.Credentials, error) {
	c.lookups++
	return c.Exchange.GetCredentials(ctx)
}

// errCredentialLookup is the error failedCredentialLookup returns
var errCredentialLookup = errors.New("credential lookup failed")

// failedCredentialLookup fails the account store's credential lookups, so that every save of balances fails
type failedCredentialLookup struct {
	*Exchange
}

// GetCredentials returns errCredentialLookup
func (failedCredentialLookup) GetCredentials(context.Context) (*accounts.Credentials, error) {
	return nil, errCredentialLookup
}

// changedCredentialLookup configures creds before each of the account store's credential lookups
type changedCredentialLookup struct {
	*Exchange
	creds *accounts.Credentials
}

func (c changedCredentialLookup) GetCredentials(ctx context.Context) (*accounts.Credentials, error) {
	c.SetCredentials(c.creds)
	return c.Exchange.GetCredentials(ctx)
}

func TestWebsocketStoreWalletSnapshot(t *testing.T) {
	t.Parallel()
	t.Run("a snapshot's wallets", func(t *testing.T) {
		t.Parallel()
		ex, conn := newAccountTestExchange(t)
		available := 1.25
		require.NoError(t, ex.wsStoreWalletSnapshot(t.Context(), conn, []WalletResponse{
			{Type: WalletTypeExchange, Currency: currency.BTC, Balance: 1.5, AvailableBalance: &available},
			{Type: WalletTypeExchange, Currency: currency.ETH, Balance: 2, AvailableBalance: &available},
			{Type: WalletTypeFunding, Currency: currency.USD, Balance: 820},
		}), "wsStoreWalletSnapshot must not error")
		exp := map[asset.Item]map[currency.Code][3]float64{
			asset.Spot:          {currency.BTC: {1.5, 1.25, 0.25}, currency.ETH: {2, 1.25, 0.75}},
			asset.MarginFunding: {currency.USD: {820, 0, 820}},
		}
		assert.Equal(t, exp, relayedWalletBalances(t, ex), "wsStoreWalletSnapshot should relay each wallet under the asset its balance funds")
		assertWalletBalances(t, ex, exp)
		assert.Equal(t, []string{`[0,"calc",null,[["wallet_funding_USD"]]]`}, conn.messages(), "wsStoreWalletSnapshot should ask Bitfinex to calculate an available balance it has yet to")
		require.NoError(t, ex.wsStoreWalletSnapshot(t.Context(), conn, nil), "wsStoreWalletSnapshot must not error for an account without wallets")
		assert.Empty(t, relayedPayloads(ex), "wsStoreWalletSnapshot should relay nothing for an account without wallets")
		_, err := ex.Accounts.GetBalance("", &accounts.Credentials{Key: testAPIKey, Secret: testAPISecret}, asset.Spot, currency.BTC)
		assert.ErrorIs(t, err, accounts.ErrNoBalances, "wsStoreWalletSnapshot should remove the balances of wallets a snapshot leaves out")
	})

	t.Run("wallets it cannot read", func(t *testing.T) {
		t.Parallel()
		available := 1.25
		wallets := []WalletResponse{
			{Type: "novel", Currency: currency.BTC, Balance: 1},
			{Type: WalletTypeExchange, Balance: 1},
			{Type: "other", Currency: currency.BTC, Balance: 1},
			{Type: WalletTypeExchange, Currency: currency.ETH, Balance: 2, AvailableBalance: &available},
		}
		uncalculated := append(slices.Clone(wallets), WalletResponse{Type: WalletTypeFunding, Currency: currency.USD, Balance: 820})
		assertUnread := func(t *testing.T, err error) {
			t.Helper()
			assert.ErrorIs(t, err, errUnknownWalletType, "wsStoreWalletSnapshot should report a wallet of an unknown type")
			for _, unknown := range []string{"novel", "other"} {
				assert.ErrorContainsf(t, err, strconv.Quote(unknown), "wsStoreWalletSnapshot should report the wallet of type %s", unknown)
			}
			assert.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "wsStoreWalletSnapshot should report a wallet without a currency")
		}
		t.Run("beside one it can", func(t *testing.T) {
			t.Parallel()
			ex, conn := newAccountTestExchange(t)
			assertUnread(t, ex.wsStoreWalletSnapshot(t.Context(), conn, wallets))
			exp := map[asset.Item]map[currency.Code][3]float64{asset.Spot: {currency.ETH: {2, 1.25, 0.75}}}
			assert.Equal(t, exp, relayedWalletBalances(t, ex), "wsStoreWalletSnapshot should relay the wallet it can read, and only it")
			assertWalletBalances(t, ex, exp)
			assert.Empty(t, conn.messages(), "wsStoreWalletSnapshot should ask for no calculation of a wallet it cannot read")
		})
		t.Run("beside one Bitfinex has yet to calculate", func(t *testing.T) {
			t.Parallel()
			ex, conn := newAccountTestExchange(t)
			assertUnread(t, ex.wsStoreWalletSnapshot(t.Context(), conn, uncalculated))
			exp := map[asset.Item]map[currency.Code][3]float64{asset.Spot: {currency.ETH: {2, 1.25, 0.75}}, asset.MarginFunding: {currency.USD: {820, 0, 820}}}
			assert.Equal(t, exp, relayedWalletBalances(t, ex), "wsStoreWalletSnapshot should relay the wallets it can read, and only them")
			assertWalletBalances(t, ex, exp)
			assert.Equal(t, []string{`[0,"calc",null,[["wallet_funding_USD"]]]`}, conn.messages(), "wsStoreWalletSnapshot should ask Bitfinex to calculate a wallet it can read, and only it")
		})
		t.Run("beside one it cannot relay", func(t *testing.T) {
			t.Parallel()
			ex, conn := newAccountTestExchange(t)
			errFull := fillRelay(t, ex)
			err := ex.wsStoreWalletSnapshot(t.Context(), conn, wallets)
			assertUnread(t, err)
			assert.ErrorIs(t, err, errFull, "wsStoreWalletSnapshot should report the balances it cannot relay")
		})
		t.Run("beside one it can neither relay nor ask about", func(t *testing.T) {
			t.Parallel()
			ex, conn := newAccountTestExchange(t)
			errFull, errUnsent := fillRelay(t, ex), errors.New("message not sent")
			unsendable := &unsendableConnection{scriptedConnection: &scriptedConnection{Connection: conn}, errs: []error{errUnsent}}
			err := ex.wsStoreWalletSnapshot(t.Context(), unsendable, uncalculated)
			assertUnread(t, err)
			assert.ErrorIs(t, err, errFull, "wsStoreWalletSnapshot should report the balances it cannot relay")
			assert.ErrorIs(t, err, errUnsent, "wsStoreWalletSnapshot should report a calculation it cannot ask Bitfinex for")
		})
		t.Run("beside one it cannot store", func(t *testing.T) {
			t.Parallel()
			ex, conn := newAccountTestExchange(t)
			ex.Accounts.Exchange = failedCredentialLookup{Exchange: ex}
			err := ex.wsStoreWalletSnapshot(t.Context(), conn, wallets)
			assertUnread(t, err)
			assert.ErrorIs(t, err, errCredentialLookup, "wsStoreWalletSnapshot should report the balances it cannot store")
		})
		t.Run("beside one it cannot store that Bitfinex has yet to calculate", func(t *testing.T) {
			t.Parallel()
			ex, conn := newAccountTestExchange(t)
			ex.Accounts.Exchange = failedCredentialLookup{Exchange: ex}
			err := ex.wsStoreWalletSnapshot(t.Context(), conn, uncalculated)
			assertUnread(t, err)
			assert.ErrorIs(t, err, errCredentialLookup, "wsStoreWalletSnapshot should report the balances it cannot store")
			assert.Equal(t, []string{`[0,"calc",null,[["wallet_funding_USD"]]]`}, conn.messages(), "wsStoreWalletSnapshot should still ask Bitfinex to calculate a wallet it can read")
		})
	})

	t.Run("balances it cannot store that Bitfinex has yet to calculate", func(t *testing.T) {
		t.Parallel()
		ex, conn := newAccountTestExchange(t)
		ex.Accounts.Exchange = failedCredentialLookup{Exchange: ex}
		err := ex.wsStoreWalletSnapshot(t.Context(), conn, []WalletResponse{{Type: WalletTypeExchange, Currency: currency.BTC, Balance: 1}, {Type: WalletTypeFunding, Currency: currency.USD, Balance: 820}})
		assert.ErrorIs(t, err, errCredentialLookup, "wsStoreWalletSnapshot should report the balances it cannot store")
		assert.Equal(t, []string{`[0,"calc",null,[["wallet_exchange_BTC"],["wallet_funding_USD"]]]`}, conn.messages(), "wsStoreWalletSnapshot should still ask Bitfinex to calculate the available balances")
	})

	t.Run("a later snapshot replacing the wallets", func(t *testing.T) {
		t.Parallel()
		ex, conn := newAccountTestExchange(t)
		creds := &accounts.Credentials{Key: testAPIKey, Secret: testAPISecret}
		collateral := testDerivativePair.Quote
		handle := func(frame string) error {
			t.Helper()
			return ex.wsHandleData(t.Context(), conn, []byte(frame))
		}
		assertRemoved := func(msg string, balances map[asset.Item]currency.Code) {
			t.Helper()
			for a, c := range balances {
				_, err := ex.Accounts.GetBalance("", creds, a, c)
				assert.ErrorIsf(t, err, accounts.ErrNoBalances, "%s should remove the %s %s balance", msg, a, c)
			}
		}
		require.NoError(t, handle(`[0,"ws",[["exchange","BTC",1.5,0,1.25,null,null],["margin","UST",100,0,80,null,null],`+
			`["funding","USD",820,0,820,null,null],["margin","USTF0",500,0,300,null,null],["margin","BTCF0",0.01,0,0.01,null,null]]]`), "a wallet snapshot must be handled")
		require.NoError(t, handle(`[0,"wu",["exchange","ETH",2,0,2,null,null]]`), "a wallet update must be handled")
		require.NoError(t, handle(`[0,"wu",["exchange","XRP",0,0,0,null,null]]`), "a wallet update must be handled")
		assertWalletBalances(t, ex, map[asset.Item]map[currency.Code][3]float64{
			asset.Spot: {currency.BTC: {1.5, 1.25, 0.25}, currency.ETH: {2, 2, 0}, currency.XRP: {0, 0, 0}},
		})
		relayedPayloads(ex)
		conn.messages()

		// A later snapshot, such as a reconnected account connection's, lists every wallet the account still has, an emptied
		// one with a zero balance, whose available balance Bitfinex may yet have to calculate
		require.NoError(t, handle(`[0,"ws",[["exchange","ETH",2,0,2,null,null],["funding","USD",700,0,700,null,null],["margin","UST",0,0,null,null,null]]]`), "a wallet snapshot must be handled")
		listed := map[asset.Item]map[currency.Code][3]float64{
			asset.Spot:          {currency.ETH: {2, 2, 0}},
			asset.MarginFunding: {currency.USD: {700, 700, 0}},
			asset.Margin:        {currency.UST: {0, 0, 0}},
		}
		assert.Equal(t, listed, relayedWalletBalances(t, ex), "a wallet snapshot should relay the balances of the wallets it lists")
		assertWalletBalances(t, ex, listed)
		assertRemoved("a wallet snapshot", map[asset.Item]currency.Code{asset.Spot: currency.BTC, asset.USDTMarginedFutures: collateral, asset.CoinMarginedFutures: testCoinMarginedPair.Quote})
		_, err := ex.Accounts.GetBalance("", creds, asset.Spot, currency.XRP)
		assert.ErrorIs(t, err, accounts.ErrNoBalances, "a wallet snapshot should remove the spot XRP balance")
		assert.Equal(t, []string{`[0,"calc",null,[["wallet_margin_UST"]]]`}, conn.messages(), "a wallet snapshot should ask for the available balances Bitfinex has yet to calculate")

		require.NoError(t, handle(`[0,"wu",["margin","USTF0",100,0,100,null,null]]`), "a wallet update must be handled")
		held := map[asset.Item]map[currency.Code][3]float64{
			asset.Spot:                {currency.ETH: {2, 2, 0}},
			asset.MarginFunding:       {currency.USD: {700, 700, 0}},
			asset.Margin:              {currency.UST: {0, 0, 0}},
			asset.USDTMarginedFutures: {collateral: {100, 100, 0}},
		}
		assertWalletBalances(t, ex, held)

		// A snapshot holding a wallet of an unknown type or without a currency, or a frame without its list of wallets, cannot
		// show which wallets the account has, so it removes none
		err = handle(`[0,"ws",[["novel","BTC",1,0,1,null,null],["exchange","ETH",3,0,3,null,null]]]`)
		assert.ErrorIs(t, err, errUnknownWalletType, "a wallet snapshot should report a wallet of an unknown type")
		held[asset.Spot][currency.ETH] = [3]float64{3, 3, 0}
		assertWalletBalances(t, ex, held)
		err = handle(`[0,"ws",[["exchange","",1,0,1,null,null],["exchange","ETH",4,0,4,null,null]]]`)
		assert.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "a wallet snapshot should report a wallet without a currency")
		held[asset.Spot][currency.ETH] = [3]float64{4, 4, 0}
		assertWalletBalances(t, ex, held)
		// Serial, as the balances checked after these cases show the frames removed none
		for _, frame := range []string{`[0,"ws",null]`, `[0,"ws"]`} {
			t.Run(frame, func(t *testing.T) {
				assert.ErrorIsf(t, handle(frame), errWebsocketMalformedFrame, "a wallet snapshot frame without its list of wallets should be refused: %s", frame)
			})
		}
		assertWalletBalances(t, ex, held)

		everyWallet := `[0,"ws",[["exchange","ETH",5,0,null,null,null],["funding","USD",700,0,700,null,null],["margin","UST",0,0,0,null,null],["margin","USTF0",100,0,100,null,null]]]`
		disconnected, err := ex.Websocket.CreateTestConnection(wsAccountConnection)
		require.NoError(t, err, "CreateTestConnection must not error")
		dropped := &stateConnection{Connection: disconnected, connected: true}
		logTestConnectionIn(t, ex, dropped, creds)
		relayedPayloads(ex)
		assert.Error(t, ex.wsHandleData(t.Context(), dropped, []byte(everyWallet)), "a wallet snapshot should report a calc request it cannot send")
		held[asset.Spot][currency.ETH] = [3]float64{5, 0, 5}
		assertWalletBalances(t, ex, held)
		assert.Equal(t, held, relayedWalletBalances(t, ex), "a wallet snapshot should relay its balances though it cannot send a calc request")
		logTestConnectionIn(t, ex, conn, creds)
		errFull := fillRelay(t, ex)
		assert.ErrorIs(t, handle(everyWallet), errFull, "a wallet snapshot should report balances it cannot relay")
		assert.Equal(t, []string{`[0,"calc",null,[["wallet_exchange_ETH"]]]`}, conn.messages(), "a wallet snapshot should ask for available balances though it cannot relay its balances")
		assertWalletBalances(t, ex, held)
		relayedPayloads(ex)
		stored := ex.Accounts.Exchange
		ex.Accounts.Exchange = failedCredentialLookup{Exchange: ex}
		assert.ErrorIs(t, handle(`[0,"ws",[["exchange","ETH",6,0,6,null,null]]]`), errCredentialLookup, "a wallet snapshot should report balances it cannot store")
		ex.Accounts.Exchange = stored
		assert.Empty(t, relayedPayloads(ex), "a wallet snapshot should relay no balances it cannot store")
		assertWalletBalances(t, ex, held)
		require.NoError(t, handle(`[0,"ws",[["exchange","ETH",6,0,6,null,null]]]`), "a snapshot of one wallet must be handled")
		assert.Len(t, relayedPayloads(ex), 1, "a snapshot of one wallet should be relayed")

		require.NoError(t, handle(`[0,"ws",[]]`), "an empty wallet snapshot must be handled")
		assertRemoved("an empty wallet snapshot", map[asset.Item]currency.Code{asset.Spot: currency.ETH, asset.MarginFunding: currency.USD, asset.Margin: currency.UST, asset.USDTMarginedFutures: collateral})
	})

	t.Run("every wallet stored in one save", func(t *testing.T) {
		t.Parallel()
		ex, conn := newAccountTestExchange(t)
		counter := &credentialLookupCounter{Exchange: ex}
		ex.Accounts.Exchange = counter
		// One save holds the account store's lock throughout, so no other save of the balances, such as a REST one, falls
		// between the snapshot's wallets
		require.NoError(t, ex.wsHandleData(t.Context(), conn, []byte(`[0,"ws",[["exchange","BTC",1,0,1,null,null],["funding","USD",7,0,7,null,null],`+
			`["margin","USTF0",5,0,5,null,null]]]`)), "a wallet snapshot must be handled")
		assert.Equal(t, 1, counter.lookups, "a wallet snapshot should store every wallet in one save")
	})
}

func TestWebsocketStoreWallets(t *testing.T) {
	t.Parallel()
	ex, conn := newAccountTestExchange(t)
	available := 0.25
	err := ex.wsStoreWallets(t.Context(), conn, []WalletResponse{
		{Type: WalletTypeExchange, Currency: currency.BTC, Balance: 1, AvailableBalance: &available},
		{Type: "novel", Currency: currency.ETH, Balance: 1},
		{Type: WalletTypeExchange, Currency: currency.EMPTYCODE, Balance: 1, AvailableBalance: &available},
		{Type: "other", Currency: currency.BTC, Balance: 1},
		{Type: WalletTypeMargin, Currency: currency.UST, Balance: 2},
		{Type: WalletTypeFunding, Currency: currency.USD, Balance: 3},
		{Type: WalletTypeMargin, Currency: testDerivativePair.Quote, Balance: 5, AvailableBalance: &available},
		{Type: WalletTypeExchange, Currency: currency.ETH, Balance: 4, AvailableBalance: &available},
	})
	assert.ErrorIs(t, err, errUnknownWalletType, "wsStoreWallets should report a wallet of an unknown type")
	for _, unknown := range []string{"novel", "other"} {
		assert.ErrorContainsf(t, err, strconv.Quote(unknown), "wsStoreWallets should report the wallet of type %s", unknown)
	}
	assert.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "wsStoreWallets should report a balance it cannot store")
	exp := map[asset.Item]map[currency.Code][3]float64{
		asset.Spot:                {currency.BTC: {1, 0.25, 0.75}, currency.ETH: {4, 0.25, 3.75}},
		asset.Margin:              {currency.UST: {2, 0, 2}},
		asset.MarginFunding:       {currency.USD: {3, 0, 3}},
		asset.USDTMarginedFutures: {testDerivativePair.Quote: {5, 0.25, 4.75}},
	}
	assert.Equal(t, exp, relayedWalletBalances(t, ex), "wsStoreWallets should relay the balances it stored, each under the asset it funds")
	assertWalletBalances(t, ex, exp)
	assert.Equal(t, []string{`[0,"calc",null,[["wallet_margin_UST"],["wallet_funding_USD"]]]`}, conn.messages(), "wsStoreWallets should ask Bitfinex to calculate the available balances it has yet to")

	bitcoin := WalletResponse{Type: WalletTypeExchange, Currency: currency.BTC, Balance: 1, AvailableBalance: &available}
	novel := WalletResponse{Type: "novel", Currency: currency.ETH, Balance: 1}
	t.Run("a balance it cannot relay", func(t *testing.T) {
		t.Parallel()
		ex, conn := newAccountTestExchange(t)
		errFull := fillRelay(t, ex)
		assert.ErrorIs(t, ex.wsStoreWallets(t.Context(), conn, []WalletResponse{bitcoin}), errFull, "wsStoreWallets should report a balance it cannot relay")
	})
	t.Run("a balance it cannot relay beside one Bitfinex has yet to calculate", func(t *testing.T) {
		t.Parallel()
		ex, conn := newAccountTestExchange(t)
		errFull := fillRelay(t, ex)
		err := ex.wsStoreWallets(t.Context(), conn, []WalletResponse{bitcoin, {Type: WalletTypeFunding, Currency: currency.USD, Balance: 820}})
		assert.ErrorIs(t, err, errFull, "wsStoreWallets should report the balances it cannot relay")
		assert.Equal(t, []string{`[0,"calc",null,[["wallet_funding_USD"]]]`}, conn.messages(), "wsStoreWallets should still ask Bitfinex to calculate the available balance it has yet to")
	})
	t.Run("a balance it cannot store that Bitfinex has yet to calculate", func(t *testing.T) {
		t.Parallel()
		ex, conn := newAccountTestExchange(t)
		ex.Accounts.Exchange = failedCredentialLookup{Exchange: ex}
		err := ex.wsStoreWallets(t.Context(), conn, []WalletResponse{{Type: WalletTypeFunding, Currency: currency.USD, Balance: 820}})
		assert.ErrorIs(t, err, errCredentialLookup, "wsStoreWallets should report the balance it cannot store")
		assert.Equal(t, []string{`[0,"calc",null,[["wallet_funding_USD"]]]`}, conn.messages(), "wsStoreWallets should still ask Bitfinex to calculate the available balance")
	})
	t.Run("a wallet of an unknown type beside one it cannot relay", func(t *testing.T) {
		t.Parallel()
		ex, conn := newAccountTestExchange(t)
		errFull := fillRelay(t, ex)
		err := ex.wsStoreWallets(t.Context(), conn, []WalletResponse{novel, bitcoin})
		assert.ErrorIs(t, err, errFull, "wsStoreWallets should report the balance it cannot relay")
		assert.ErrorIs(t, err, errUnknownWalletType, "wsStoreWallets should report the wallet of an unknown type")
	})
	t.Run("no wallet it can store", func(t *testing.T) {
		t.Parallel()
		ex, conn := newAccountTestExchange(t)
		assert.ErrorIs(t, ex.wsStoreWallets(t.Context(), conn, []WalletResponse{novel}), errUnknownWalletType, "wsStoreWallets should report the wallet of an unknown type")
		assert.Empty(t, relayedPayloads(ex), "wsStoreWallets should relay nothing without a balance it stored")
	})
	t.Run("a calculation it cannot ask for", func(t *testing.T) {
		t.Parallel()
		ex, conn := newAccountTestExchange(t)
		errUnsent := errors.New("message not sent")
		unsendable := &unsendableConnection{scriptedConnection: &scriptedConnection{Connection: conn}, errs: []error{errUnsent}}
		err := ex.wsStoreWallets(t.Context(), unsendable, []WalletResponse{novel, {Type: WalletTypeFunding, Currency: currency.USD, Balance: 820}})
		assert.ErrorIs(t, err, errUnsent, "wsStoreWallets should report a calculation it cannot ask Bitfinex for")
		assert.ErrorIs(t, err, errUnknownWalletType, "wsStoreWallets should report the wallet of an unknown type too")
		assert.Equal(t, map[asset.Item]map[currency.Code][3]float64{asset.MarginFunding: {currency.USD: {820, 0, 820}}}, relayedWalletBalances(t, ex), "wsStoreWallets should relay a balance whose calculation it cannot ask for")
	})
}
