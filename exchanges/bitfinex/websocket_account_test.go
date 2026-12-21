package bitfinex

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"os"
	"slices"
	"strconv"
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
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/fill"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/types"
)

// newAccountTestExchange returns an exchange named after the test, with placeholder credentials and the fills feed on,
// and an account connection that is not connected, recording the JSON messages handling account events sends
func newAccountTestExchange(t *testing.T) (*Exchange, *sentConnection) {
	t.Helper()
	ex := newTestExchange(t)
	sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: testAPIKey, Secret: testAPISecret})
	ex.Features.Enabled.FillsFeed = true
	ex.Websocket.Fills.Setup(true, ex.Websocket.DataHandler)
	conn, err := ex.Websocket.CreateTestConnection(wsAccountConnection)
	require.NoError(t, err, "CreateTestConnection must not error")
	return ex, &sentConnection{Connection: conn}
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

func TestWebsocketHandleAccountEvent(t *testing.T) {
	t.Parallel()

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
				assert.ErrorIsf(t, ex.wsHandleData(t.Context(), conn, []byte(`[0,"`+event+`",{}]`)), json.ErrTupleNotArray, "wsHandleData should refuse a %s event whose record is not an array", event)
				assert.Emptyf(t, relayedPayloads(ex), "wsHandleData should relay nothing for a %s event it refuses", event)
				require.NoErrorf(t, ex.wsHandleData(t.Context(), conn, frame), "wsHandleData must not error for a %s event", event)
				assert.Equalf(t, []any{records[fixtureEvent]}, relayedPayloads(ex), "wsHandleData should relay a %s event's record as the fixture's %s event holds it", event, fixtureEvent)
				fillRelay(t, ex)
				assert.ErrorContainsf(t, ex.wsHandleData(t.Context(), conn, frame), "channel buffer is full", "wsHandleData should report a %s event's record it cannot relay", event)
			})
		}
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
			{name: "an order of an unknown type", frame: `[0,"on",[1,null,null,"tETHUSD",null,null,1,1,"NOVEL"]]`, err: errUnknownOrderType},
			{name: "a snapshot's order without an amount", frame: `[0,"os",[[1,null,null,"tETHUSD",null,null,0,0,"LIMIT"]]]`, err: errOrderSideUnresolved},
			{name: "a wallet of an unknown type", frame: `[0,"wu",["novel","BTC",1,0,null,null,null]]`, err: errUnknownWalletType},
			{name: "a trade without an amount", frame: `[0,"tu",[1,"tETHUST",1574963975602,2,0,153.57,"MARKET",0,-1,0,"USD",0]]`, err: errOrderSideUnresolved},
			{name: "a trade on a symbol that is not a pair", frame: `[0,"tu",[1,"tX",1574963975602,2,1,153.57,"MARKET",0,-1,0,"USD",0]]`, err: errSymbolUnparsable},
			{name: "a balance update that is not an array", frame: `[0,"bu",{}]`, err: json.ErrTupleNotArray},
		} {
			t.Run(tc.name, func(t *testing.T) {
				assert.ErrorIsf(t, ex.wsHandleData(t.Context(), conn, []byte(tc.frame)), tc.err, "wsHandleData should return the expected error for %s", tc.frame)
			})
		}
		require.NoError(t, ex.wsHandleData(t.Context(), conn, []byte(`[0,"novel",[]]`)), "an unknown account event must be handled")
		relayed := relayedPayloads(ex)
		require.NotEmpty(t, relayed, "an unknown account event must be relayed")
		assert.IsType(t, websocket.UnhandledMessageWarning{}, relayed[len(relayed)-1], "an unknown account event should be relayed as unhandled")

		quiet, quietConn := newAccountTestExchange(t)
		quiet.Features.Enabled.FillsFeed = false
		require.NoError(t, quiet.wsHandleData(t.Context(), quietConn, []byte(`[0,"tu",[402088407,"tETHUST",1574963975602,34938060782,-0.2,153.57,"MARKET",0,-1,-0.061668,"USD",0]]`)), "a trade execution update must be handled with the fills feed off")
		relayed = relayedPayloads(quiet)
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
	assert.Error(t, ex.wsHandleData(t.Context(), disconnected, uncalculated), "a calc request that cannot be sent should error")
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
}

func TestWebsocketWalletCalcsAskAgainAfterWait(t *testing.T) {
	t.Parallel()
	assert.Equal(t, 10*time.Second, wsWalletCalcWait, "the wait before a calc request is asked for again should be the README's 10 seconds")
	// Bitfinex can answer a calc request sent too quickly with an error, which leaves the request unanswered
	synctest.Test(t, func(t *testing.T) {
		// The fake clock starts on a whole second, which would hide a wait kept in whole seconds or milliseconds
		time.Sleep(750500500 * time.Nanosecond)
		calcs := newWebsocketWalletCalcs()
		btc, eth := []string{"wallet_exchange_BTC"}, []string{"wallet_exchange_ETH"}
		btcFirst, ethFirst := []string{btc[0], eth[0]}, []string{eth[0], btc[0]}
		assert.Equal(t, btc, calcs.request(btc), "an available balance should be asked for")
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

func TestBalanceInfoUnmarshalJSON(t *testing.T) {
	t.Parallel()
	testTupleDecode(t, "every position", `[4131.85,4130.5]`, BalanceInfo{AssetsUnderManagement: 4131.85, NetAssetsUnderManagement: 4130.5})
	testTupleRefusesObject[BalanceInfo](t)
	t.Run("an object over balance info", func(t *testing.T) {
		t.Parallel()
		var got BalanceInfo
		require.NoError(t, got.UnmarshalJSON([]byte(`[4131.85,4130.5]`)), "UnmarshalJSON must not error")
		assert.ErrorIs(t, got.UnmarshalJSON([]byte(`{}`)), json.ErrTupleNotArray, "UnmarshalJSON should refuse an object over balance info it decoded")
	})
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
	assert.ErrorIs(t, ex.wsHandleOrder(t.Context(), true, []byte(`[0,"oc",[1,null,null,"tETHUSD",null,null,1,1,"NOVEL"]]`)), errUnknownOrderType, "wsHandleOrder should refuse an order of an unknown type")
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
	assert.ErrorIs(t, ex.wsHandleOrders(t.Context(), []byte(`[0,"os",[`+novel+`,`+open+`]]`)), errUnknownOrderType, "wsHandleOrders should report an order of an unknown type")
	assert.Equal(t, []any{exp}, relayedPayloads(ex), "wsHandleOrders should relay the snapshot's other orders")
	assert.ErrorIs(t, ex.wsHandleOrders(t.Context(), []byte(`[0,"os",[`+novel+`]]`)), errUnknownOrderType, "wsHandleOrders should report a snapshot holding no order it can relay")
	require.NoError(t, ex.wsHandleOrders(t.Context(), []byte(`[0,"os",[]]`)), "wsHandleOrders must not error for an empty snapshot")
	assert.Empty(t, relayedPayloads(ex), "wsHandleOrders should relay nothing for a snapshot holding no order it can relay")
	assert.ErrorIs(t, ex.wsHandleOrders(t.Context(), []byte(`[0,"os",{}]`)), json.ErrTupleElementType, "wsHandleOrders should refuse a snapshot that is not an array")
	fillRelay(t, ex)
	assert.ErrorContains(t, ex.wsHandleOrders(t.Context(), []byte(`[0,"os",[`+open+`]]`)), "channel buffer is full", "wsHandleOrders should report orders it cannot relay")
}

func TestWebsocketHandleAccountTrade(t *testing.T) { //nolint:tparallel // the test has its own exchange, which its cases share in order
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
	require.NoError(t, ex.wsHandleAccountTrade(t.Context(), "tu", []byte(`[0,"tu",[402088407,"tETHUST",1574963975602,34938060782,-0.2,153.57,"MARKET",0,-1,-0.061668,"USD",1714466193700]]`)), "wsHandleAccountTrade must not error for a trade's execution update")
	assert.Equal(t, []any{&updated, []fill.Data{{
		ID: "402088407", Timestamp: time.UnixMilli(1574963975602), Exchange: ex.Name, AssetType: asset.Margin, CurrencyPair: ethUST, Side: order.Sell,
		OrderID: "34938060782", ClientOrderID: "1714466193700", TradeID: "402088407", Price: 153.57, Amount: 0.2,
	}}}, relayedPayloads(ex), "wsHandleAccountTrade should relay a trade's execution update, and the trade as a fill")
	require.NoError(t, ex.wsHandleAccountTrade(t.Context(), "tu", []byte(`[0,"tu",[402088408,"tETHUST",1574963975602,34938060782,0.1,153.57,"EXCHANGE MARKET",0,1,-0.03,"USD",0]]`)), "wsHandleAccountTrade must not error for a trade without a client order ID")
	relayed := relayedPayloads(ex)
	require.Len(t, relayed, 2, "wsHandleAccountTrade must relay the trade and its fill")
	assert.Equal(t, []fill.Data{{
		ID: "402088408", Timestamp: time.UnixMilli(1574963975602), Exchange: ex.Name, AssetType: asset.Spot, CurrencyPair: ethUST, Side: order.Buy,
		OrderID: "34938060782", TradeID: "402088408", Price: 153.57, Amount: 0.1,
	}}, relayed[1], "wsHandleAccountTrade should relay a spot buy's fill, without a client order ID")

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
	require.NoError(t, ex.wsHandleAccountTrade(t.Context(), "tu", []byte(`[0,"tu",[402088407,"tETHUST",1574963975602,34938060782,-0.2,153.57,"MARKET",0,-1,-0.061668,"USD",1714466193700]]`)), "wsHandleAccountTrade must not error with the fills feed off")
	assert.Equal(t, []any{&updated}, relayedPayloads(ex), "wsHandleAccountTrade should relay a trade's execution update alone with the fills feed off")
	fillRelay(t, ex)
	assert.ErrorContains(t, ex.wsHandleAccountTrade(t.Context(), eventType, executedFrame), "channel buffer is full", "wsHandleAccountTrade should report a trade it cannot relay")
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

// relayedSubAccountAssets returns the assets of the sub accounts relayed once, which must be all that was relayed
func relayedSubAccountAssets(t *testing.T, ex *Exchange) []asset.Item {
	t.Helper()
	relayed := relayedPayloads(ex)
	require.Len(t, relayed, 1, "the wallets must be relayed once")
	subAccts, ok := relayed[0].(accounts.SubAccounts)
	require.True(t, ok, "the wallets must be relayed as sub accounts")
	assets := make([]asset.Item, len(subAccts))
	for i := range subAccts {
		assets[i] = subAccts[i].AssetType
	}
	return assets
}

func TestWebsocketHandleWallets(t *testing.T) {
	t.Parallel()
	ex, conn := newAccountTestExchange(t)
	require.NoError(t, ex.wsHandleWallets(t.Context(), conn, []byte(`[0,"ws",[["exchange","BTC",1.5,0,1.25,null,null],["funding","USD",820,0,null,null,null]]]`)), "wsHandleWallets must not error")
	assert.ElementsMatch(t, []asset.Item{asset.Spot, asset.MarginFunding}, relayedSubAccountAssets(t, ex), "wsHandleWallets should relay each wallet under the asset its balance funds")
	assertWalletBalances(t, ex, map[asset.Item]map[currency.Code][3]float64{
		asset.Spot:          {currency.BTC: {1.5, 1.25, 0.25}},
		asset.MarginFunding: {currency.USD: {820, 0, 820}},
	})
	assert.Equal(t, []string{`[0,"calc",null,[["wallet_funding_USD"]]]`}, conn.messages(), "wsHandleWallets should ask Bitfinex to calculate an available balance it has yet to")
	assert.ErrorIs(t, ex.wsHandleWallets(t.Context(), conn, []byte(`[0,"ws",{}]`)), json.ErrTupleElementType, "wsHandleWallets should refuse a snapshot that is not an array")
}

func TestWebsocketHandleWalletUpdate(t *testing.T) {
	t.Parallel()
	ex, conn := newAccountTestExchange(t)
	require.NoError(t, ex.wsHandleWalletUpdate(t.Context(), conn, []byte(`[0,"wu",["margin","UST",100,0,80,null,null]]`)), "wsHandleWalletUpdate must not error")
	assert.Equal(t, []asset.Item{asset.Margin}, relayedSubAccountAssets(t, ex), "wsHandleWalletUpdate should relay the wallet under the asset its balance funds")
	assertWalletBalances(t, ex, map[asset.Item]map[currency.Code][3]float64{asset.Margin: {currency.UST: {100, 80, 20}}})
	assert.Empty(t, conn.messages(), "wsHandleWalletUpdate should not ask for an available balance Bitfinex has sent")
	assert.ErrorIs(t, ex.wsHandleWalletUpdate(t.Context(), conn, []byte(`[0,"wu",{}]`)), json.ErrTupleNotArray, "wsHandleWalletUpdate should refuse an update that is not an array")
}

func TestWebsocketWalletSnapshotReplacesWallets(t *testing.T) { //nolint:tparallel // the test has its own exchange, which its cases share in order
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
	relayed := relayedPayloads(ex)
	require.Len(t, relayed, 1, "a wallet snapshot must be relayed once")
	subAccts, ok := relayed[0].(accounts.SubAccounts)
	require.True(t, ok, "a wallet snapshot must be relayed as sub accounts")
	balances := make(map[asset.Item]map[currency.Code][3]float64)
	for _, s := range subAccts {
		balances[s.AssetType] = make(map[currency.Code][3]float64)
		for c, b := range s.Balances {
			balances[s.AssetType][c] = [3]float64{b.Total, b.Free, b.Hold}
		}
	}
	listed := map[asset.Item]map[currency.Code][3]float64{
		asset.Spot:          {currency.ETH: {2, 2, 0}},
		asset.MarginFunding: {currency.USD: {700, 700, 0}},
		asset.Margin:        {currency.UST: {0, 0, 0}},
	}
	assert.Equal(t, listed, balances, "a wallet snapshot should relay the balances of the wallets it lists")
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
	assert.Error(t, ex.wsHandleData(t.Context(), disconnected, []byte(everyWallet)), "a wallet snapshot should report a calc request it cannot send")
	fillRelay(t, ex)
	assert.ErrorContains(t, handle(everyWallet), "channel buffer is full", "a wallet snapshot should report balances it cannot relay")
	assert.Equal(t, []string{`[0,"calc",null,[["wallet_exchange_ETH"]]]`}, conn.messages(), "a wallet snapshot should ask for available balances though it cannot relay its balances")
	held[asset.Spot][currency.ETH] = [3]float64{5, 0, 5}
	assertWalletBalances(t, ex, held)
	relayedPayloads(ex)
	unusableCredentials := context.WithValue(t.Context(), accounts.ContextCredentialsFlag, "unusable")
	assert.Error(t, ex.wsHandleData(unusableCredentials, conn, []byte(`[0,"ws",[["exchange","ETH",6,0,6,null,null]]]`)), "a wallet snapshot should report balances it cannot store")
	assert.Empty(t, relayedPayloads(ex), "a wallet snapshot should relay no balances it cannot store")
	assertWalletBalances(t, ex, held)
	require.NoError(t, handle(`[0,"ws",[["exchange","ETH",6,0,6,null,null]]]`), "a snapshot of one wallet must be handled")
	assert.Len(t, relayedPayloads(ex), 1, "a snapshot of one wallet should be relayed")

	require.NoError(t, handle(`[0,"ws",[]]`), "an empty wallet snapshot must be handled")
	assertRemoved("an empty wallet snapshot", map[asset.Item]currency.Code{asset.Spot: currency.ETH, asset.MarginFunding: currency.USD, asset.Margin: currency.UST, asset.USDTMarginedFutures: collateral})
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

func TestWebsocketWalletSnapshotStoredInOneSave(t *testing.T) {
	t.Parallel()
	ex, conn := newAccountTestExchange(t)
	counter := &credentialLookupCounter{Exchange: ex}
	ex.Accounts.Exchange = counter
	// One save holds the account store's lock throughout, so no other save of the balances, such as a REST one, falls
	// between the snapshot's wallets
	require.NoError(t, ex.wsHandleData(t.Context(), conn, []byte(`[0,"ws",[["exchange","BTC",1,0,1,null,null],["funding","USD",7,0,7,null,null],`+
		`["margin","USTF0",5,0,5,null,null]]]`)), "a wallet snapshot must be handled")
	assert.Equal(t, 1, counter.lookups, "a wallet snapshot should store every wallet in one save")
}

func TestWebsocketStoreWallets(t *testing.T) {
	t.Parallel()
	ex, conn := newAccountTestExchange(t)
	available := 0.25
	err := ex.wsStoreWallets(t.Context(), conn, []WalletResponse{
		{Type: WalletTypeExchange, Currency: currency.BTC, Balance: 1, AvailableBalance: &available},
		{Type: "novel", Currency: currency.ETH, Balance: 1},
		{Type: WalletTypeExchange, Currency: currency.EMPTYCODE, Balance: 1, AvailableBalance: &available},
		{Type: WalletTypeMargin, Currency: currency.UST, Balance: 2},
	})
	assert.ErrorIs(t, err, errUnknownWalletType, "wsStoreWallets should report a wallet of an unknown type")
	assert.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "wsStoreWallets should report a balance it cannot store")
	assert.ElementsMatch(t, []asset.Item{asset.Spot, asset.Margin}, relayedSubAccountAssets(t, ex), "wsStoreWallets should relay the wallets it stored")
	assertWalletBalances(t, ex, map[asset.Item]map[currency.Code][3]float64{
		asset.Spot:   {currency.BTC: {1, 0.25, 0.75}},
		asset.Margin: {currency.UST: {2, 0, 2}},
	})
	assert.Equal(t, []string{`[0,"calc",null,[["wallet_margin_UST"]]]`}, conn.messages(), "wsStoreWallets should ask Bitfinex to calculate an available balance it has yet to")
	fillRelay(t, ex)
	err = ex.wsStoreWallets(t.Context(), conn, []WalletResponse{{Type: WalletTypeExchange, Currency: currency.BTC, Balance: 1, AvailableBalance: &available}})
	assert.ErrorContains(t, err, "channel buffer is full", "wsStoreWallets should report balances it cannot relay")
}

func TestWebsocketNotificationSignature(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		notification string
		exp          string
	}{
		{name: "a new order by its client order ID", notification: `[1575287438515,"on-req",null,null,[1185815098,null,1575287436979,"tETHUSD"],null,"SUCCESS",""]`, exp: "on-req:1575287436979"},
		{name: "an order update by its ID", notification: `[1575287438515,"ou-req",null,null,[1185815100,null,1575289350475],null,"SUCCESS",""]`, exp: "ou-req:1185815100"},
		{name: "an order cancellation by its ID", notification: `[1575287438515,"oc-req",null,null,[1185815100],null,"SUCCESS",""]`, exp: "oc-req:1185815100"},
		{name: "a funding offer cancellation by its ID", notification: `[1575287438515,"foc-req",null,null,[41238934,"fUST"],null,"SUCCESS",""]`, exp: "foc-req:41238934"},
		{name: "a new funding offer by its type", notification: `[1575287438515,"fon-req",null,null,[41238934],null,"SUCCESS",""]`, exp: wsFundingOfferNewRequest},
		{name: "a multiple order cancellation by its type", notification: `[1575287438515,"oc_multi-req",null,null,[],null,"SUCCESS",""]`, exp: wsOrderCancelMultiRequest},
		{name: "a failed new order without a client order ID", notification: `[1575287438515,"on-req",null,null,[null,null,null],null,"ERROR",""]`, exp: ""},
		{name: "a price alert answering no request", notification: `[1575287438515,"uca",null,null,["k","price"],null,"SUCCESS",""]`, exp: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var n Notification[json.RawMessage]
			require.NoErrorf(t, n.UnmarshalJSON([]byte(tc.notification)), "UnmarshalJSON must not error for %s", tc.notification)
			assert.Equalf(t, tc.exp, wsNotificationSignature(&n), "wsNotificationSignature should match %s with its request", tc.notification)
		})
	}
}
