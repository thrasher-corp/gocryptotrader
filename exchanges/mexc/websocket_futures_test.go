package mexc

import (
	"cmp"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/common/crypto"
	"github.com/thrasher-corp/gocryptotrader/config"
	migration "github.com/thrasher-corp/gocryptotrader/config/versions/v25"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/stream"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/fill"
	"github.com/thrasher-corp/gocryptotrader/exchanges/futures"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/margin"
	"github.com/thrasher-corp/gocryptotrader/exchanges/mexc/futurespb"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	"github.com/thrasher-corp/gocryptotrader/exchanges/trade"
	"github.com/thrasher-corp/gocryptotrader/internal/testing/configversion"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	testutils "github.com/thrasher-corp/gocryptotrader/internal/testing/utils"
	mockws "github.com/thrasher-corp/gocryptotrader/internal/testing/websocket"
	"github.com/thrasher-corp/gocryptotrader/types"
	"github.com/thrasher-corp/gocryptotrader/types/decimal"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// The market pushes below were pushed by the venue as protobuf on 2026-12-03, kept here in hex. futuresDealPush is of a
// subscription with merging off and futuresMergedDealPush of one without; futuresKlinePush is of an inverse contract and
// futuresLinearKlinePush of a linear one. The private frames are the venue's documented examples
const (
	futuresTickerPush = "0a084254435f55534454120b707573682e7469636b65721891c4ced6a3348a7e8a020a084254435f55534454120735363339372e321a072d" +
		"302e30353438220735363338342e342a0735363431312e3332093630393330393930333a10333538363031333732372e3633323936420736" +
		"323035322e344a0735303737302e31520735353833352e345a0736303732372e376091c4ced6a3346a0735363339372e3272073536333937" +
		"2e337a093839393534323038308201072d333236392e398a0108302e3030303030319201055554432b389a01072d302e303534389a01072d" +
		"302e303332389a01072d302e323732309a01072d302e333036349a01072d302e303636339a01072d302e33373839a201072d302e30353738" +
		"a201072d302e30343234a201072d302e30353438"
	futuresDealPush = "0a084254435f555344541209707573682e6465616c18fcd0ced6a334aa7d270a0735363335382e311202393118012003280230f1d0ced6a3" +
		"3438f0fca8a74040f1d0ced6a334"
	futuresMergedDealPush = "0a084254435f555344541209707573682e6465616c18968cc9d5a334aa7d210a05353639373412043137353518012003280230968cc9d5a3" +
		"3440968cc9d5a334"
	futuresDepthPush = "0a084254435f55534454120f707573682e64657074682e66756c6c18c9d2ced6a334fa7dd5010a130a0735363335312e3312063233313938" +
		"3718010a120a0735363335312e341205323738343018010a130a0735363335312e35120631343434323018010a120a0735363335312e3612" +
		"05313132373818010a120a0735363335312e3712053133313037180112130a0735363335312e321206323030393738180112110a07353633" +
		"35312e31120437313235180112110a0735363335312e30120437313532180112110a0735363335302e39120437313335180112110a073536" +
		"3335302e3812043732373818011884868aaaa40120c4d2ced6a334"
	futuresKlinePush = "0a074254435f555344120a707573682e6b6c696e6518cae0ced6a334aa8301730a074254435f555344100418f8b4c4d80622053536313939" +
		"2a0735363237382e37320735363332342e343a0735353736392e31421333332e343438333435363533313232323237384a05313837373452" +
		"0735363137382e375a0735363237382e37620735363332342e346a0735353736392e31"
	futuresLinearKlinePush = "0a084254435f55534454120a707573682e6b6c696e6518998cc9d5a334aa8301670a084254435f55534454100218f8a5c4d8062207353639" +
		"36362e382a053536393734320535363937343a0735363935352e39420c3131323635392e38333039334a053139373736520735363936362e" +
		"395a053536393734620535363937346a0735363935352e39"
	futuresOrderFrame = `{"channel":"push.personal.order","data":{"orderId":123456789,"symbol":"BTC_USDT","positionId":987654321,` +
		`"price":45000.5,"vol":10,"leverage":20,"side":1,"category":1,"orderType":1,"dealAvgPrice":45000.0,"dealVol":5,` +
		`"orderMargin":2250.0,"usedMargin":1125.0,"takerFee":0.1125,"makerFee":0.09,"profit":0,"feeCurrency":"USDT",` +
		`"openType":1,"state":2,"errorCode":0,"externalOid":"ext_001","createTime":1760942212000,"updateTime":1760942213000,` +
		`"remainVol":5,"positionMode":1,"reduceOnly":false,"bboTypeNum":0,"makerFeeRate":0.0002,"takerFeeRate":0.0004},` +
		`"ts":1760942212000}`
	futuresFillFrame = `{"channel":"push.personal.order.deal","data":{"id":987654321,"symbol":"BTC_USDT","side":4,"vol":10,` +
		`"price":45000.5,"feeCurrency":"USDT","fee":0.225,"timestamp":1760942212000,"profit":0,"isTaker":true,"category":1,` +
		`"orderId":123456789,"isSelf":false,"externalOid":"ext_001","positionMode":1,"reduceOnly":false,"opponentUid":987654321},` +
		`"ts":1760942212000}`
	futuresAssetFrame = `{"channel":"push.personal.asset","data":{"currency":"USDT","positionMargin":5000.0,` +
		`"frozenBalance":1000.0,"availableBalance":9000.0,"bonus":100.0},"ts":1760942212000}`
	futuresPositionFrame = `{"channel":"push.personal.position","data":{"positionId":123456789,"symbol":"BTC_USDT",` +
		`"holdVol":10,"positionType":2,"openType":1,"state":1,"frozenVol":0,"closeVol":0,"holdAvgPrice":45000.5,` +
		`"openAvgPrice":45000.5,"liquidatePrice":50000.0,"oim":2250.025,"adlLevel":1,"im":2250.025,"holdFee":0,"realised":-0.1125,` +
		`"leverage":20,"autoAddIm":false,"pnl":100.5,"marginRatio":0.2,"createTime":1760942212000,"updateTime":1760942213000,` +
		`"version":3},"ts":1760942212000}`
)

// futuresTickerPushPrice returns futuresTickerPush as an exchange stores it. The fair price is the mark price, and the
// base volume and open interest are the contracts times their size
func futuresTickerPushPrice(exchangeName string) *ticker.Price {
	contractSize := 0.0001
	return &ticker.Price{
		Last:         56397.2,
		High:         60727.7,
		Low:          55835.4,
		Bid:          56397.2,
		Ask:          56397.3,
		BaseVolume:   609309903 * contractSize,
		QuoteVolume:  3586013727.63296,
		OpenInterest: 899542080 * contractSize,
		MarkPrice:    56384.4,
		IndexPrice:   56411.3,
		Pair:         futuresTradablePair,
		ExchangeName: exchangeName,
		AssetType:    asset.Futures,
		LastUpdated:  time.UnixMilli(1796283277841),
	}
}

func futuresPush(t *testing.T, pushHex string) []byte {
	t.Helper()
	push, err := hex.DecodeString(pushHex)
	require.NoError(t, err, "the push's hex must decode")
	return push
}

func decodeFuturesPush(t *testing.T, pushHex string) *futurespb.ContractWrapper {
	t.Helper()
	push := new(futurespb.ContractWrapper)
	require.NoError(t, proto.Unmarshal(futuresPush(t, pushHex), push), "the push must decode")
	return push
}

func futuresPushWith(t *testing.T, pushHex string, edit func(*futurespb.ContractWrapper)) []byte {
	t.Helper()
	push := decodeFuturesPush(t, pushHex)
	edit(push)
	b, err := proto.Marshal(push)
	require.NoError(t, err, "the changed push must encode")
	return b
}

// assertFuturesPushNumbersNamed checks that a malformed number in each of the given fields of a push's member is
// refused, naming the field
func assertFuturesPushNumbersNamed(t *testing.T, pushHex string, member func(*futurespb.ContractWrapper) proto.Message, fields ...string) {
	t.Helper()
	for _, field := range fields {
		t.Run(field, func(t *testing.T) {
			t.Parallel()
			var name string
			push := futuresPushWith(t, pushHex, func(w *futurespb.ContractWrapper) {
				m := member(w).ProtoReflect()
				fd := m.Descriptor().Fields().ByName(protoreflect.Name(field))
				require.NotNilf(t, fd, "%s must be a field of %s", field, m.Descriptor().Name())
				m.Set(fd, protoreflect.ValueOfString("x"))
				name = string(m.Descriptor().Name()) + "." + field
			})
			err := newFuturesWebsocketTestExchange(t).WebsocketFuturesHandleData(t.Context(), nil, push)
			require.ErrorIs(t, err, strconv.ErrSyntax, "WebsocketFuturesHandleData must refuse a malformed number")
			assert.ErrorContains(t, err, "futures push field "+name+":", "the refusal should name the field")
		})
	}
}

// futuresOrderFrameDetail returns futuresOrderFrame as an exchange relays it. An open order with fills is partially
// filled, its cost is the filled contracts' value, and its fee is its taker and maker fees so far
func futuresOrderFrameDetail(exchangeName string) *order.Detail {
	return &order.Detail{
		TimeInForce:          order.GoodTillCancel,
		Leverage:             20,
		Price:                45000.5,
		Amount:               10,
		ContractAmount:       10,
		AverageExecutedPrice: 45000,
		ExecutedAmount:       5,
		RemainingAmount:      5,
		Cost:                 22.5,
		CostAsset:            currency.USDT,
		Fee:                  0.2025,
		FeeAsset:             currency.USDT,
		Exchange:             exchangeName,
		OrderID:              "123456789",
		ClientOrderID:        "ext_001",
		Type:                 order.Limit,
		Side:                 order.Buy,
		Status:               order.PartiallyFilled,
		AssetType:            asset.Futures,
		Date:                 time.UnixMilli(1760942212000),
		LastUpdated:          time.UnixMilli(1760942213000),
		Pair:                 futuresTradablePair,
		MarginType:           margin.Isolated,
	}
}

// newFuturesWebsocketTestExchange returns an exchange which holds the futures contracts' details, so its handlers read no
// contract over REST
func newFuturesWebsocketTestExchange(t *testing.T) *Exchange {
	t.Helper()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	ex.Name = testExchangeName(t)
	require.NoError(t, ex.setEnabledPairs(spotTradablePair), "setEnabledPairs must not error")
	var contracts []*FuturesContractResponse
	require.NoError(t, json.Unmarshal([]byte(futuresContractsReply), &contracts), "the contracts must decode")
	ex.storeFuturesContracts(contracts)
	return ex
}

// subscribeFuturesPrivate records a subscription to a private futures channel, which the handler checks before
// relaying the channel's pushes
func subscribeFuturesPrivate(t *testing.T, ex *Exchange, channel string) {
	t.Helper()
	require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(nil, &subscription.Subscription{Channel: channel, Asset: asset.Futures, Authenticated: true}),
		"AddSuccessfulSubscriptions must not error")
}

// relayed returns the next payload relayed by an exchange's websocket
func relayed(t *testing.T, ex *Exchange) any {
	t.Helper()
	select {
	case p := <-ex.Websocket.DataHandler.C:
		return p.Data
	case <-time.After(localVenueWait):
		require.FailNow(t, "a payload must be relayed")
		return nil
	}
}

// assertRelayRefusalReturned gives an exchange's websocket, its order books included, a relay without room, and checks that
// call returns the relay's refusal and leaves it holding only what filled it. It returns what call relays once there is room
func assertRelayRefusalReturned(t *testing.T, ex *Exchange, call func() error) any {
	t.Helper()
	relay := stream.NewRelay(1)
	ex.Websocket.DataHandler = relay
	require.NoError(t, ex.Websocket.Orderbook.Setup(ex.Name, relay, false), "Orderbook.Setup must not error")
	require.NoError(t, relay.Send(t.Context(), "filler"), "filling the relay must not error")
	// The relay's error is unexported, so it is taken from a refusal of its own
	refusal := errors.Unwrap(relay.Send(t.Context(), "filler"))
	require.Error(t, refusal, "the full relay must refuse a payload")
	assert.ErrorIs(t, call(), refusal, "the relay's refusal should be returned")
	assert.Equal(t, []any{"filler"}, drainData(t, ex), "the relay should hold only the filler")
	require.NoError(t, call(), "the next call must not error once the relay has room")
	return relayed(t, ex)
}

// testFuturesPushPairFormats checks that a private push on a contract outside the available pairs is relayed with its pair
// in the format configured, whether that is MEXC's own or another
func testFuturesPushPairFormats[T any](t *testing.T, channel, frame string, pairOf func(T) currency.Pair) {
	t.Helper()
	for name, delimiter := range map[string]string{"MEXC's own": currency.UnderscoreDelimiter, "another": currency.ForwardSlashDelimiter} {
		t.Run("a contract not held as an available pair, in "+name+" format", func(t *testing.T) {
			t.Parallel()
			ex := newFuturesWebsocketTestExchange(t)
			require.NoError(t, ex.CurrencyPairs.StoreFormat(asset.Futures, &currency.PairFormat{Uppercase: true, Delimiter: delimiter}, true), "StoreFormat must not error")
			ex.storeFuturesContracts([]*FuturesContractResponse{{Symbol: "ETH_USDT", BaseCoin: currency.ETH, QuoteCoin: currency.USDT, SettleCoin: currency.USDT, ContractSize: 0.01}})
			subscribeFuturesPrivate(t, ex, channel)
			push := strings.Replace(frame, `"symbol":"BTC_USDT"`, `"symbol":"ETH_USDT"`, 1)
			require.NoError(t, ex.WebsocketFuturesHandleData(t.Context(), nil, []byte(push)), "WebsocketFuturesHandleData must not error")
			data, ok := relayed(t, ex).(T)
			require.True(t, ok, "the push must be relayed as the type expected")
			assert.Equal(t, currency.NewPairWithDelimiter("ETH", "USDT", delimiter), pairOf(data), "the pair should be the contract's, in the format configured")
		})
	}
}

// requireNothingRelayed checks an exchange's websocket has relayed nothing
func requireNothingRelayed(t *testing.T, ex *Exchange) {
	t.Helper()
	select {
	case p := <-ex.Websocket.DataHandler.C:
		require.FailNowf(t, "nothing must be relayed", "relayed %T: %+v", p.Data, p.Data)
	default:
	}
}

func TestFuturesPushContract(t *testing.T) {
	t.Parallel()
	for name, reading := range map[string]bool{"details held are returned": false, "details held are returned while others are read": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := newPrivateTestExchange(t, futuresHandler(t))
			ex.storeFuturesContracts([]*FuturesContractResponse{wrapperLinearContract()})
			ex.futuresContractsReading.Store(reading)
			c, err := ex.futuresPushContract(t.Context(), "BTC_USDT")
			require.NoError(t, err, "futuresPushContract must not error")
			assert.Equal(t, wrapperLinearContract(), c, "the details held should be returned")
			assert.Equal(t, reading, ex.futuresContractsReading.Load(), "no read should be asked for")
		})
	}

	var delisted *FuturesContractResponse
	require.NoError(t, json.Unmarshal([]byte(futuresDelistedETHRoute.data), &delisted), "the delisted contract must decode")
	// A fake clock moves only while something waits, so it shows whether a push did
	for _, tc := range []struct {
		name     string
		exp      *FuturesContractResponse
		requests int32
	}{
		{name: "details not held are read while pushes go on", exp: wrapperLinearContract(), requests: 1},
		{name: "a delisted contract's details are read by its symbol while pushes go on", exp: delisted, requests: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				// Lets a read under way end, should a failed assertion end the case early
				defer synctest.Sleep(time.Hour)
				const answer = 8 * time.Second
				details := futuresHandler(t, futuresContractsRoute, futuresDelistedETHRoute, futuresUnknownContractRoute("SOL_USDT"))
				handler, requests := countRequests(func(w http.ResponseWriter, r *http.Request) {
					time.Sleep(answer)
					details(w, r)
				})
				ex := newPrivateTestExchange(t, handler)
				began := time.Now()
				for _, symbol := range []string{tc.exp.Symbol, "BTC_USD"} {
					c, err := ex.futuresPushContract(t.Context(), symbol)
					require.ErrorIs(t, err, errContractUnread, "futuresPushContract must return an error without the details")
					assert.ErrorContains(t, err, symbol, "the error should name the contract")
					assert.Nil(t, c, "no details should be returned with an error")
				}
				assert.Zero(t, time.Since(began), "no push should wait for the read")
				synctest.Sleep(time.Duration(tc.requests) * answer)
				assert.Equal(t, tc.exp, ex.heldFuturesContract(tc.exp.Symbol), "the details read should be held")
				assert.Equal(t, tc.requests, requests.Load(), "a push during the read should not start another")
				_, err := ex.futuresPushContract(t.Context(), "SOL_USDT")
				require.ErrorIs(t, err, errContractUnread, "futuresPushContract must return an error without the details")
				synctest.Wait()
				assert.Equal(t, tc.requests+1, requests.Load(), "a push for a contract the read left out should start another")
			})
		})
	}

	t.Run("a failed read is sent again by a later push, one at a time", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			defer synctest.Sleep(time.Hour)
			const answer = time.Second
			handler, requests := countRequests(func(w http.ResponseWriter, _ *http.Request) {
				time.Sleep(answer)
				http.Error(w, "refused", http.StatusForbidden)
			})
			ex := newPrivateTestExchange(t, handler)
			for reads := range int32(2) {
				for range 2 {
					_, err := ex.futuresPushContract(t.Context(), "BTC_USDT")
					require.ErrorIs(t, err, errContractUnread, "futuresPushContract must return an error without the details")
					synctest.Wait()
					assert.Equal(t, reads+1, requests.Load(), "a push should have the details read only when no read is under way")
				}
				synctest.Sleep(answer)
			}
		})
	})

	for _, tc := range []struct{ name, push string }{
		{name: "ticker", push: futuresTickerPush},
		{name: "candle", push: futuresLinearKlinePush},
	} {
		t.Run("a pushed "+tc.name+" is skipped until the details are read", func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				defer synctest.Sleep(time.Hour)
				ex := newPrivateTestExchange(t, futuresHandler(t, futuresContractsRoute))
				ex.Name = testExchangeName(t)
				push := futuresPush(t, tc.push)
				require.ErrorIs(t, ex.WebsocketFuturesHandleData(t.Context(), nil, push), errContractUnread, "WebsocketFuturesHandleData must return an error without the details")
				requireNothingRelayed(t, ex)
				ex.Websocket.Wg.Wait()
				// A shutdown renews the channel once this wait ends, so the race detector reports a routine still to read it
				ex.Websocket.ShutdownC = make(chan struct{})
				require.NoError(t, ex.WebsocketFuturesHandleData(t.Context(), nil, push), "WebsocketFuturesHandleData must not error once the details are read")
				relayed(t, ex)
			})
		})
		for name, end := range map[string]func(*Exchange, context.CancelFunc){
			"the connection's context ends": func(_ *Exchange, cancel context.CancelFunc) { cancel() },
			"the websocket shuts down":      func(ex *Exchange, _ context.CancelFunc) { close(ex.Websocket.ShutdownC) },
		} {
			t.Run("the read a pushed "+tc.name+" asks for ends when "+name, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					ex := newPrivateTestExchange(t, func(w http.ResponseWriter, r *http.Request) { holdUntilClientGivesUp(t, w, r) })
					push, began := futuresPush(t, tc.push), time.Now()
					for range 2 {
						require.ErrorIs(t, ex.WebsocketFuturesHandleData(ctx, nil, push), errContractUnread, "WebsocketFuturesHandleData must return an error without the details")
						synctest.Wait()
						require.True(t, ex.futuresContractsReading.Load(), "the read must be under way")
					}
					end(ex, cancel)
					ex.Websocket.Wg.Wait()
					assert.False(t, ex.futuresContractsReading.Load(), "a shutdown should wait for the read to end")
					assert.Zero(t, time.Since(began), "neither a push nor a shutdown should wait for a reply")
				})
			})
		}
	}

	// A position's collateral currency and a filled order's cost come from the details, so these pushes wait for them
	for _, tc := range []struct{ name, channel, push string }{
		{name: "position", channel: FuturesPositionsChannel, push: futuresPositionFrame},
		{name: "filled order", channel: subscription.MyOrdersChannel, push: futuresOrderFrame},
	} {
		t.Run("a pushed "+tc.name+" waits for the details", func(t *testing.T) {
			t.Parallel()
			holds, reads := newFuturesWebsocketTestExchange(t), newPrivateTestExchange(t, futuresHandler(t, futuresContractsRoute))
			reads.Name = holds.Name
			reads.futuresContractsReading.Store(true)
			for _, ex := range []*Exchange{holds, reads} {
				subscribeFuturesPrivate(t, ex, tc.channel)
				require.NoError(t, ex.WebsocketFuturesHandleData(t.Context(), nil, []byte(tc.push)), "WebsocketFuturesHandleData must not error")
			}
			assert.Equal(t, relayed(t, holds), relayed(t, reads), "the push should be relayed as it is when the details are held")
		})
	}
}

func TestProcessFuturesTicker(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		edit func(*futurespb.ContractWrapper)
		// update changes the ticker stored from the push as it is
		update  func(*ticker.Price)
		stamped bool
		err     error
		field   string
	}{
		{name: "pushed ticker"},
		{
			// The capture's best bid is its last price
			name:   "the bid read from the best bid",
			edit:   func(w *futurespb.ContractWrapper) { w.GetTickerDetail().Bid1 = "56396.9" },
			update: func(p *ticker.Price) { p.Bid = 56396.9 },
		},
		{
			// The capture's wrapper repeats the ticker's time and contract
			name: "the ticker's own time and contract",
			edit: func(w *futurespb.ContractWrapper) { w.Ts, w.Symbol = 1796283277999, "ETH_USDT" },
		},
		{
			name:    "a ticker without a time, stamped when stored",
			edit:    func(w *futurespb.ContractWrapper) { w.GetTickerDetail().Timestamp = 0 },
			stamped: true,
		},
		{
			// An inverse contract's base volume is its turnover, and its quote volume and open interest are its
			// contracts times their size
			name: "an inverse contract's ticker",
			edit: func(w *futurespb.ContractWrapper) { w.Symbol, w.GetTickerDetail().Symbol = "BTC_USD", "BTC_USD" },
			update: func(p *ticker.Price) {
				p.Pair, p.BaseVolume, p.QuoteVolume, p.OpenInterest = futuresInversePair, 3586013727.63296, 609309903*100, 899542080*100
			},
		},
		{
			name: "a ticker the store refuses",
			edit: func(w *futurespb.ContractWrapper) { w.GetTickerDetail().Bid1 = "56397.3" },
			err:  ticker.ErrBidEqualsAsk,
		},
		{
			name: "a contract not held as an available pair",
			edit: func(w *futurespb.ContractWrapper) { w.GetTickerDetail().Symbol = "ETH_USDT" },
			err:  currency.ErrPairNotFound,
		},
		{
			name:  "a malformed number",
			edit:  func(w *futurespb.ContractWrapper) { w.GetTickerDetail().LastPrice = "56397,2" },
			err:   strconv.ErrSyntax,
			field: "TickerDetail.lastPrice",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newFuturesWebsocketTestExchange(t)
			push := futuresPush(t, futuresTickerPush)
			if tc.edit != nil {
				push = futuresPushWith(t, futuresTickerPush, tc.edit)
			}
			exp := futuresTickerPushPrice(ex.Name)
			if tc.update != nil {
				tc.update(exp)
			}
			before := time.Now()
			err := ex.WebsocketFuturesHandleData(t.Context(), nil, push)
			if tc.err != nil {
				require.ErrorIs(t, err, tc.err, "WebsocketFuturesHandleData must refuse the push")
				if tc.field != "" {
					assert.ErrorContains(t, err, "futures push field "+tc.field+":", "the refusal should name the field")
				}
				requireNothingRelayed(t, ex)
				_, err = ticker.GetExchangeTickers(ex.Name)
				assert.ErrorContains(t, err, "exchange not found", "no ticker should be stored")
				return
			}
			require.NoError(t, err, "WebsocketFuturesHandleData must not error")
			tick, ok := relayed(t, ex).(*ticker.Price)
			require.True(t, ok, "a ticker must be relayed")
			require.NotNil(t, tick, "the relayed ticker must not be nil")
			stored, err := ticker.GetTicker(ex.Name, exp.Pair, asset.Futures)
			require.NoError(t, err, "the ticker must be stored before it is relayed")
			assert.Equal(t, tick, stored, "the relayed ticker should be the stored one")
			if tc.stamped {
				assert.WithinRange(t, tick.LastUpdated, before, time.Now(), "the ticker should be stamped with the time it is stored")
				exp.LastUpdated = tick.LastUpdated
			}
			assert.Equal(t, exp, tick, "the ticker should be mapped")
		})
	}

	t.Run("a malformed number names its field", func(t *testing.T) {
		t.Parallel()
		assertFuturesPushNumbersNamed(t, futuresTickerPush, func(w *futurespb.ContractWrapper) proto.Message { return w.GetTickerDetail() },
			"lastPrice", "high24Price", "lower24Price", "bid1", "ask1", "volume24", "amount24", "holdVol", "fairPrice", "indexPrice")
	})
}

func TestProcessFuturesOrderbook(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		edit func(*futurespb.ContractWrapper)
		// update changes the book loaded from the push as it is
		update func(*orderbook.Book)
		err    error
		field  string
		// deployed marks a push refused as its snapshot is loaded, after the manager has deployed the contract's empty
		// book; a push refused before then leaves no book
		deployed bool
	}{
		{name: "pushed book"},
		{
			name:   "a push without the matching engine's time is stamped with its own",
			edit:   func(w *futurespb.ContractWrapper) { w.GetDepthInfo().Cts = 0 },
			update: func(b *orderbook.Book) { b.LastUpdated = b.LastPushed },
		},
		{
			name:     "a push without a time",
			edit:     func(w *futurespb.ContractWrapper) { w.Ts, w.GetDepthInfo().Cts = 0, 0 },
			err:      orderbook.ErrLastUpdatedNotSet,
			deployed: true,
		},
		{
			name:  "a malformed bid",
			edit:  func(w *futurespb.ContractWrapper) { w.GetDepthInfo().Bids[2].Price = "56351,0" },
			err:   strconv.ErrSyntax,
			field: "DepthInfo.bids.price",
		},
		{
			name:  "a malformed ask",
			edit:  func(w *futurespb.ContractWrapper) { w.GetDepthInfo().Asks[0].Vol = "231987 contracts" },
			err:   strconv.ErrSyntax,
			field: "DepthInfo.asks.vol",
		},
		{
			name: "a contract not held as an available pair",
			edit: func(w *futurespb.ContractWrapper) { w.Symbol = "ETH_USDT" },
			err:  currency.ErrPairNotFound,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newFuturesWebsocketTestExchange(t)
			push := futuresPush(t, futuresDepthPush)
			if tc.edit != nil {
				push = futuresPushWith(t, futuresDepthPush, tc.edit)
			}
			err := ex.WebsocketFuturesHandleData(t.Context(), nil, push)
			if tc.err != nil {
				require.ErrorIs(t, err, tc.err, "WebsocketFuturesHandleData must refuse the push")
				if tc.field != "" {
					assert.ErrorContains(t, err, "futures push field "+tc.field+":", "the refusal should name the field")
				}
				requireNothingRelayed(t, ex)
				book, err := orderbook.Get(ex.Name, futuresTradablePair, asset.Futures)
				if !tc.deployed {
					assert.ErrorIs(t, err, orderbook.ErrOrderbookNotFound, "no book should be deployed for a push refused before it is loaded")
					return
				}
				require.NoError(t, err, "the contract's book must be readable")
				assert.Empty(t, book.Bids, "no bids should be loaded")
				assert.Empty(t, book.Asks, "no asks should be loaded")
				return
			}
			require.NoError(t, err, "WebsocketFuturesHandleData must not error")
			book, err := orderbook.Get(ex.Name, futuresTradablePair, asset.Futures)
			require.NoError(t, err, "the snapshot must be loaded")
			assert.False(t, book.InsertedAt.IsZero(), "the book should record when it was loaded")
			book.InsertedAt = time.Time{}
			// The version is the update ID, the matching engine's time the update time, and the push's time is recorded
			exp := &orderbook.Book{
				Bids: orderbook.Levels{
					{Price: 56351.2, Amount: 200978, OrderCount: 1},
					{Price: 56351.1, Amount: 7125, OrderCount: 1},
					{Price: 56351, Amount: 7152, OrderCount: 1},
					{Price: 56350.9, Amount: 7135, OrderCount: 1},
					{Price: 56350.8, Amount: 7278, OrderCount: 1},
				},
				Asks: orderbook.Levels{
					{Price: 56351.3, Amount: 231987, OrderCount: 1},
					{Price: 56351.4, Amount: 27840, OrderCount: 1},
					{Price: 56351.5, Amount: 144420, OrderCount: 1},
					{Price: 56351.6, Amount: 11278, OrderCount: 1},
					{Price: 56351.7, Amount: 13107, OrderCount: 1},
				},
				Exchange:          ex.Name,
				Pair:              futuresTradablePair,
				Asset:             asset.Futures,
				LastUpdated:       time.UnixMilli(1796283279684),
				LastPushed:        time.UnixMilli(1796283279689),
				LastUpdateID:      44111659780,
				ValidateOrderbook: true,
			}
			if tc.update != nil {
				tc.update(exp)
			}
			assert.Equal(t, exp, book, "the snapshot should be loaded")
		})
	}
}

func TestProcessFuturesOrder(t *testing.T) {
	t.Parallel()
	ex := newFuturesWebsocketTestExchange(t)
	require.NoError(t, ex.WebsocketFuturesHandleData(t.Context(), nil, []byte(futuresOrderFrame)), "WebsocketFuturesHandleData must not error")
	requireNothingRelayed(t, ex)

	subscribeFuturesPrivate(t, ex, subscription.MyOrdersChannel)
	require.NoError(t, ex.WebsocketFuturesHandleData(t.Context(), nil, []byte(futuresOrderFrame)), "WebsocketFuturesHandleData must not error")
	detail, ok := relayed(t, ex).(*order.Detail)
	require.True(t, ok, "an order must be relayed")
	assert.Equal(t, futuresOrderFrameDetail(ex.Name), detail, "the order should be mapped")

	// The order store takes only a pushed fee and remaining amount which are set
	stored := &order.Detail{Exchange: ex.Name, OrderID: detail.OrderID, Amount: 10, RemainingAmount: 10}
	require.NoError(t, stored.UpdateOrderFromDetail(detail), "UpdateOrderFromDetail must not error")
	assert.Equal(t, 5.0, stored.RemainingAmount, "the stored order should have five contracts left")
	assert.InDelta(t, 0.2025, stored.Fee, 1e-12, "the stored order should carry the fees so far")

	t.Run("reduce-only in a one-way account", func(t *testing.T) {
		t.Parallel()
		ex := newFuturesWebsocketTestExchange(t)
		subscribeFuturesPrivate(t, ex, subscription.MyOrdersChannel)
		// Mode 2 is a one-way account and category 2 a liquidation, so a swap of the two shows
		frame := strings.Replace(futuresOrderFrame, `"positionMode":1,"reduceOnly":false`, `"positionMode":2,"reduceOnly":true`, 1)
		require.NoError(t, ex.WebsocketFuturesHandleData(t.Context(), nil, []byte(frame)), "WebsocketFuturesHandleData must not error")
		exp := futuresOrderFrameDetail(ex.Name)
		exp.ReduceOnly = true
		assert.Equal(t, exp, relayed(t, ex), "the order should be mapped")
	})

	testFuturesPushPairFormats(t, subscription.MyOrdersChannel, futuresOrderFrame, func(d *order.Detail) currency.Pair { return d.Pair })
}

func TestProcessFuturesAsset(t *testing.T) {
	t.Parallel()
	testReplyNames(t, `{"currency":"USDT","positionMargin":2,"bonus":1}`, WebsocketFuturesAsset{Currency: currency.USDT, PositionMargin: 2, Bonus: 1})
	ex := newFuturesWebsocketTestExchange(t)
	// Balances are stored by the account's credentials
	sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: "test-key", Secret: "test-secret"})
	require.NoError(t, ex.WebsocketFuturesHandleData(t.Context(), nil, []byte(futuresAssetFrame)), "WebsocketFuturesHandleData must not error")
	requireNothingRelayed(t, ex)

	subscribeFuturesPrivate(t, ex, subscription.MyAccountChannel)
	require.NoError(t, ex.WebsocketFuturesHandleData(t.Context(), nil, []byte(futuresAssetFrame)), "WebsocketFuturesHandleData must not error")
	subAccounts, ok := relayed(t, ex).(accounts.SubAccounts)
	require.True(t, ok, "the balance must be relayed")
	require.Len(t, subAccounts, 1, "the futures account must be relayed")
	b := subAccounts[0].Balances[currency.USDT]
	assert.False(t, b.UpdatedAt.IsZero(), "the balance should record when it was updated")
	b.UpdatedAt = time.Time{}
	subAccounts[0].Balances[currency.USDT] = b
	// Frozen funds and position margin are held, and the total is what is free and held
	exp := accounts.SubAccounts{{
		AssetType: asset.Futures,
		Balances:  accounts.CurrencyBalances{currency.USDT: {Currency: currency.USDT, Total: 15000, Hold: 6000, Free: 9000}},
	}}
	assert.Equal(t, exp, subAccounts, "the balance should be relayed")

	err := ex.WebsocketFuturesHandleData(t.Context(), nil, []byte(strings.Replace(futuresAssetFrame, `"currency":"USDT"`, `"currency":""`, 1)))
	assert.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "a balance without a currency should be refused")

	t.Run("no account to store it for", func(t *testing.T) {
		t.Parallel()
		ex := newFuturesWebsocketTestExchange(t)
		subscribeFuturesPrivate(t, ex, subscription.MyAccountChannel)
		assert.ErrorIs(t, ex.WebsocketFuturesHandleData(t.Context(), nil, []byte(futuresAssetFrame)), exchange.ErrAuthenticationSupportNotEnabled, "the balance should be refused")
		requireNothingRelayed(t, ex)
	})

	first := &accounts.Credentials{Key: "first-key", Secret: "first-secret", SubAccount: "first-sub"}
	second := &accounts.Credentials{Key: "second-key", Secret: "second-secret"}
	for name, tc := range map[string]struct {
		push string
		exp  accounts.Balance
	}{
		"all of it held":    {strings.Replace(futuresAssetFrame, `"availableBalance":9000.0`, `"availableBalance":0`, 1), accounts.Balance{Total: 6000, Hold: 6000}},
		"none of it held":   {strings.NewReplacer(`"positionMargin":5000.0`, `"positionMargin":0`, `"frozenBalance":1000.0`, `"frozenBalance":0`).Replace(futuresAssetFrame), accounts.Balance{Total: 9000, Free: 9000}},
		"nothing in it now": {`{"channel":"push.personal.asset","data":{"currency":"USDT","positionMargin":0,"frozenBalance":0,"availableBalance":0,"bonus":0},"ts":1760942212001}`, accounts.Balance{}},
	} {
		t.Run("a balance pushed again with "+name, func(t *testing.T) {
			t.Parallel()
			ex := newFuturesWebsocketTestExchange(t)
			sharedtestvalues.SetTestCredentials(ex, second)
			subscribeFuturesPrivate(t, ex, subscription.MyAccountChannel)
			for _, push := range []string{futuresAssetFrame, tc.push} {
				require.NoError(t, ex.WebsocketFuturesHandleData(t.Context(), nil, []byte(push)), "WebsocketFuturesHandleData must not error")
			}
			balances, err := ex.Accounts.CurrencyBalances(second, asset.Futures)
			require.NoError(t, err, "CurrencyBalances must not error")
			stored := balances[currency.USDT]
			stored.UpdatedAt, tc.exp.Currency = time.Time{}, currency.USDT
			assert.Equal(t, tc.exp, stored, "the balance stored should be the last one pushed")
		})
	}
	storedFor := func(t *testing.T, ex *Exchange, creds *accounts.Credentials) float64 {
		t.Helper()
		balances, err := ex.Accounts.CurrencyBalances(creds, asset.Futures)
		if errors.Is(err, accounts.ErrNoBalances) {
			return 0
		}
		require.NoError(t, err, "CurrencyBalances must not error")
		return balances[currency.USDT].Total
	}
	t.Run("a push keeps the debt read over REST", func(t *testing.T) {
		t.Parallel()
		ex := newFuturesWebsocketTestExchange(t)
		sharedtestvalues.SetTestCredentials(ex, second)
		subscribeFuturesPrivate(t, ex, subscription.MyAccountChannel)
		owed := accounts.NewSubAccount(asset.Futures, "")
		owed.Balances.Set(currency.USDT, accounts.Balance{Total: 10, Free: 10, Borrowed: 2})
		ctx := accounts.DeployCredentialsToContext(t.Context(), second)
		require.NoError(t, ex.Accounts.Save(ctx, accounts.SubAccounts{owed}, true), "Save must not error")
		require.NoError(t, ex.WebsocketFuturesHandleData(ctx, nil, []byte(futuresAssetFrame)), "WebsocketFuturesHandleData must not error")
		balances, err := ex.Accounts.CurrencyBalances(second, asset.Futures)
		require.NoError(t, err, "CurrencyBalances must not error")
		assert.Equal(t, 15000.0, balances[currency.USDT].Total, "the pushed total should be stored")
		assert.Equal(t, 2.0, balances[currency.USDT].Borrowed, "the debt, which a push leaves out, should be kept")
	})
	t.Run("pushed ahead of the login's reply", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ex := newFuturesWebsocketTestExchange(t)
			sharedtestvalues.SetTestCredentials(ex, second)
			subscribeFuturesPrivate(t, ex, subscription.MyAccountChannel)
			conn := &futuresReplyConnection{hold: make(chan struct{}), reply: []byte(`{"channel":"rs.login","data":"success","ts":"1587442022003"}`)}
			login := make(chan error, 1)
			go func() {
				login <- ex.websocketFuturesLogin(accounts.DeployCredentialsToContext(t.Context(), first), conn)
			}()
			synctest.Wait()
			ctx := accounts.DeployCredentialsToContext(t.Context(), second)
			assert.NoError(t, ex.WebsocketFuturesHandleData(ctx, nil, []byte(futuresAssetFrame)), "WebsocketFuturesHandleData should not error")
			close(conn.hold)
			require.NoError(t, <-login, "websocketFuturesLogin must not error")
			assert.Equal(t, 15000.0, storedFor(t, ex, first), "the balance should be stored for the account logging in")
			assert.Zero(t, storedFor(t, ex, second), "no balance should be stored for the account in the push's context")
		})
	})
	t.Run("pushed after another account is configured", func(t *testing.T) {
		t.Parallel()
		ex := newFuturesWebsocketTestExchange(t)
		sharedtestvalues.SetTestCredentials(ex, first)
		subscribeFuturesPrivate(t, ex, subscription.MyAccountChannel)
		conn := &futuresReplyConnection{reply: []byte(`{"channel":"rs.login","data":"success","ts":"1587442022003"}`)}
		require.NoError(t, ex.websocketFuturesLogin(t.Context(), conn), "websocketFuturesLogin must not error")
		ex.SetCredentials(second)
		require.NoError(t, ex.websocketFuturesLogin(t.Context(), conn), "websocketFuturesLogin must not error on a connection logged in already")
		require.NoError(t, ex.WebsocketFuturesHandleData(t.Context(), nil, []byte(futuresAssetFrame)), "WebsocketFuturesHandleData must not error")
		assert.Equal(t, 15000.0, storedFor(t, ex, first), "the balance should be stored for the account logged in")
		assert.Zero(t, storedFor(t, ex, second), "no balance should be stored for the account configured since")
		require.NoError(t, ex.websocketFuturesLogin(t.Context(), &futuresReplyConnection{reply: conn.reply}), "websocketFuturesLogin must not error on a new connection")
		require.NoError(t, ex.WebsocketFuturesHandleData(t.Context(), nil, []byte(futuresAssetFrame)), "WebsocketFuturesHandleData must not error")
		assert.Equal(t, 15000.0, storedFor(t, ex, second), "the balance should be stored for the account the new connection logged in to")
	})
}

func TestProcessFuturesTrades(t *testing.T) {
	t.Parallel()
	// A taker buy is a buy and the amounts are in contracts; a trade pushed with merging off carries its trade ID
	unmerged := trade.Data{TID: "17262329456", CurrencyPair: futuresTradablePair, AssetType: asset.Futures, Side: order.Buy, Price: 56358.1, Amount: 91, Timestamp: time.UnixMilli(1796283279473)}
	merged := trade.Data{CurrencyPair: futuresTradablePair, AssetType: asset.Futures, Side: order.Buy, Price: 56974, Amount: 1755, Timestamp: time.UnixMilli(1796281091606)}
	listed := func(deals ...*futurespb.Deal) func(*futurespb.ContractWrapper) {
		return func(w *futurespb.ContractWrapper) {
			w.Data = &futurespb.ContractWrapper_Deals{Deals: &futurespb.Deals{Deals: deals}}
		}
	}
	soldDeal, sold := decodeFuturesPush(t, futuresMergedDealPush).GetDeal(), merged
	soldDeal.T, sold.Side = new(int32(2)), order.Sell
	malformed := decodeFuturesPush(t, futuresDealPush).GetDeal()
	malformed.V = new("91 contracts")
	for _, tc := range []struct {
		name    string
		pushHex string
		edit    func(*futurespb.ContractWrapper)
		feedOff bool
		saveOn  bool
		exp     []trade.Data
		err     error
		field   string
	}{
		{name: "trade feed and saving off", pushHex: futuresDealPush, feedOff: true},
		{
			name:    "a trade nothing wants, of a contract not held as an available pair",
			pushHex: futuresDealPush,
			edit:    func(w *futurespb.ContractWrapper) { w.Symbol = "ETH_USDT" },
			feedOff: true,
		},
		{
			name:    "a contract not held as an available pair",
			pushHex: futuresDealPush,
			edit:    func(w *futurespb.ContractWrapper) { w.Symbol = "ETH_USDT" },
			err:     currency.ErrPairNotFound,
		},
		{name: "a trade pushed with merging off", pushHex: futuresDealPush, exp: []trade.Data{unmerged}},
		{name: "a merged trade, which has no trade ID", pushHex: futuresMergedDealPush, exp: []trade.Data{merged}},
		{
			name:    "a taker sell",
			pushHex: futuresDealPush,
			edit:    func(w *futurespb.ContractWrapper) { w.GetDeal().T = new(int32(2)) },
			exp:     []trade.Data{{TID: unmerged.TID, CurrencyPair: futuresTradablePair, AssetType: asset.Futures, Side: order.Sell, Price: 56358.1, Amount: 91, Timestamp: unmerged.Timestamp}},
		},
		{
			// The capture's matching time is the trade's time
			name:    "a trade's own time rather than its matching time",
			pushHex: futuresDealPush,
			edit:    func(w *futurespb.ContractWrapper) { w.GetDeal().Cts = 1796283279999 },
			exp:     []trade.Data{unmerged},
		},
		{
			name:    "a trade whose ID is 0, which marks none",
			pushHex: futuresDealPush,
			edit:    func(w *futurespb.ContractWrapper) { w.GetDeal().I = new(int64(0)) },
			exp:     []trade.Data{{CurrencyPair: futuresTradablePair, AssetType: asset.Futures, Side: order.Buy, Price: 56358.1, Amount: 91, Timestamp: unmerged.Timestamp}},
		},
		{
			name:    "a trade whose ID is 1",
			pushHex: futuresDealPush,
			edit:    func(w *futurespb.ContractWrapper) { w.GetDeal().I = new(int64(1)) },
			exp:     []trade.Data{{TID: "1", CurrencyPair: futuresTradablePair, AssetType: asset.Futures, Side: order.Buy, Price: 56358.1, Amount: 91, Timestamp: unmerged.Timestamp}},
		},
		{
			name:    "a trade without a time",
			pushHex: futuresDealPush,
			edit:    func(w *futurespb.ContractWrapper) { w.GetDeal().Ts = nil },
			exp:     []trade.Data{{TID: unmerged.TID, CurrencyPair: futuresTradablePair, AssetType: asset.Futures, Side: order.Buy, Price: 56358.1, Amount: 91}},
		},
		{
			name:    "a list of trades",
			pushHex: futuresDealPush,
			edit:    listed(decodeFuturesPush(t, futuresDealPush).GetDeal(), decodeFuturesPush(t, futuresMergedDealPush).GetDeal()),
			exp:     []trade.Data{unmerged, merged},
		},
		{
			name:    "a buy and a sell listed",
			pushHex: futuresDealPush,
			edit:    listed(decodeFuturesPush(t, futuresDealPush).GetDeal(), soldDeal),
			exp:     []trade.Data{unmerged, sold},
		},
		{name: "an empty list of trades", pushHex: futuresDealPush, edit: listed()},
		{
			name:    "a malformed volume",
			pushHex: futuresDealPush,
			edit:    func(w *futurespb.ContractWrapper) { w.GetDeal().V = new("91 contracts") },
			err:     strconv.ErrSyntax,
			field:   "Deal.v",
		},
		{
			name:    "a malformed volume after a valid trade while only saving is on",
			pushHex: futuresDealPush,
			edit:    listed(decodeFuturesPush(t, futuresDealPush).GetDeal(), malformed),
			feedOff: true,
			saveOn:  true,
			err:     strconv.ErrSyntax,
			field:   "Deal.v",
		},
		{
			name:    "a malformed volume before a valid trade while only saving is on",
			pushHex: futuresDealPush,
			edit:    listed(malformed, decodeFuturesPush(t, futuresDealPush).GetDeal()),
			feedOff: true,
			saveOn:  true,
			err:     strconv.ErrSyntax,
			field:   "Deal.v",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newFuturesWebsocketTestExchange(t)
			ex.SetSaveTradeDataStatus(tc.saveOn)
			ex.SetTradeFeedStatus(!tc.feedOff)
			push := futuresPush(t, tc.pushHex)
			if tc.edit != nil {
				push = futuresPushWith(t, tc.pushHex, tc.edit)
			}
			err := ex.WebsocketFuturesHandleData(t.Context(), nil, push)
			if tc.err != nil {
				require.ErrorIs(t, err, tc.err, "WebsocketFuturesHandleData must refuse the push")
				if tc.field != "" {
					assert.ErrorContains(t, err, "futures push field "+tc.field+":", "the refusal should name the field")
				}
				requireNothingRelayed(t, ex)
				return
			}
			require.NoError(t, err, "WebsocketFuturesHandleData must not error")
			if tc.exp == nil {
				requireNothingRelayed(t, ex)
				return
			}
			trades, ok := relayed(t, ex).([]trade.Data)
			require.True(t, ok, "trades must be relayed")
			exp := slices.Clone(tc.exp)
			for i := range exp {
				exp[i].Exchange = ex.Name
			}
			assert.Equal(t, exp, trades, "every pushed trade should be relayed in order")
			requireNothingRelayed(t, ex)
		})
	}

	for name, tradeFeed := range map[string]bool{"only saving on": false, "the trade feed and saving on": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := newFuturesWebsocketTestExchange(t)
			ex.SetSaveTradeDataStatus(true)
			ex.SetTradeFeedStatus(tradeFeed)
			// AddTradesToBuffer refuses a trade whose amount is 0. Its error gives the trade handed over to be saved, and the
			// buffer, which the package's tests share, stays as it was
			push := futuresPushWith(t, futuresDealPush, func(w *futurespb.ContractWrapper) { w.GetDeal().V = new("0") })
			exp := unmerged
			exp.Exchange, exp.Amount = ex.Name, 0
			assert.ErrorContains(t, ex.WebsocketFuturesHandleData(t.Context(), nil, push), fmt.Sprintf("received invalid trade data: %+v", exp), "the trade should be handed over to be saved")
			if tradeFeed {
				assert.Equal(t, []trade.Data{exp}, relayed(t, ex), "the trade should be relayed")
			}
			requireNothingRelayed(t, ex)
		})
	}

	t.Run("a malformed number names its field", func(t *testing.T) {
		t.Parallel()
		assertFuturesPushNumbersNamed(t, futuresDealPush, func(w *futurespb.ContractWrapper) proto.Message { return w.GetDeal() }, "p", "v")
	})
}

func TestProcessFuturesCandle(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		pushHex string
		edit    func(*futurespb.ContractWrapper)
		exp     kline.Item
		err     error
		field   string
	}{
		{
			// An inverse contract's base volume is its turnover
			name:    "an inverse contract's candle",
			pushHex: futuresKlinePush,
			exp: kline.Item{
				Pair:     futuresInversePair,
				Interval: kline.FifteenMin,
				Candles:  []kline.Candle{{Time: time.Unix(1796283000, 0), Open: 56199, High: 56324.4, Low: 55769.1, Close: 56278.7, Volume: 33.4483456531222278}},
			},
		},
		{
			// A linear contract's base volume is its contracts times their size
			name:    "a linear contract's candle",
			pushHex: futuresLinearKlinePush,
			exp: kline.Item{
				Pair:     futuresTradablePair,
				Interval: kline.OneMin,
				Candles:  []kline.Candle{{Time: time.Unix(1796281080, 0), Open: 56966.8, High: 56974, Low: 56955.9, Close: 56974, Volume: 1.9776}},
			},
		},
		{
			// The capture's real closing, high and low prices are its own, and its wrapper repeats its contract
			name:    "a candle's own prices and contract",
			pushHex: futuresLinearKlinePush,
			edit: func(w *futurespb.ContractWrapper) {
				k := w.GetWsKline()
				k.Rc, k.Rh, k.Rl, w.Symbol = new("56970.1"), new("56980.2"), new("56950.3"), "ETH_USDT"
			},
			exp: kline.Item{
				Pair:     futuresTradablePair,
				Interval: kline.OneMin,
				Candles:  []kline.Candle{{Time: time.Unix(1796281080, 0), Open: 56966.8, High: 56974, Low: 56955.9, Close: 56974, Volume: 1.9776}},
			},
		},
		{
			name:    "a candle without a window start",
			pushHex: futuresLinearKlinePush,
			edit:    func(w *futurespb.ContractWrapper) { w.GetWsKline().T = 0 },
			exp: kline.Item{
				Pair:     futuresTradablePair,
				Interval: kline.OneMin,
				Candles:  []kline.Candle{{Open: 56966.8, High: 56974, Low: 56955.9, Close: 56974, Volume: 1.9776}},
			},
		},
		{
			name:    "an interval GoCryptoTrader does not subscribe to",
			pushHex: futuresKlinePush,
			edit:    func(w *futurespb.ContractWrapper) { w.GetWsKline().Interval = futurespb.Interval_Second1 },
			err:     kline.ErrInvalidInterval,
			field:   "Second1",
		},
		{
			name:    "a contract not held as an available pair",
			pushHex: futuresKlinePush,
			edit:    func(w *futurespb.ContractWrapper) { w.GetWsKline().Symbol = "ETH_USDT" },
			err:     currency.ErrPairNotFound,
			field:   "ethusdt",
		},
		{
			name:    "a malformed number",
			pushHex: futuresKlinePush,
			edit:    func(w *futurespb.ContractWrapper) { w.GetWsKline().O = "fifty-six thousand" },
			err:     strconv.ErrSyntax,
			field:   "WsKLine.o",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newFuturesWebsocketTestExchange(t)
			push := futuresPush(t, tc.pushHex)
			if tc.edit != nil {
				push = futuresPushWith(t, tc.pushHex, tc.edit)
			}
			err := ex.WebsocketFuturesHandleData(t.Context(), nil, push)
			if tc.err != nil {
				require.ErrorIs(t, err, tc.err, "WebsocketFuturesHandleData must refuse the push")
				assert.ErrorContains(t, err, tc.field, "the refusal should name what it refuses")
				requireNothingRelayed(t, ex)
				return
			}
			require.NoError(t, err, "WebsocketFuturesHandleData must not error")
			item, ok := relayed(t, ex).(kline.Item)
			require.True(t, ok, "a candle must be relayed")
			// The candle is stamped with its open in seconds, and a candle still forming is marked partial
			exp := tc.exp
			exp.Exchange, exp.Asset = ex.Name, asset.Futures
			exp.Candles = slices.Clone(exp.Candles)
			exp.Candles[0].ValidationIssues = kline.PartialCandle
			assert.Equal(t, exp, item, "the candle should be relayed")
		})
	}

	t.Run("a malformed number names its field", func(t *testing.T) {
		t.Parallel()
		assertFuturesPushNumbersNamed(t, futuresKlinePush, func(w *futurespb.ContractWrapper) proto.Message { return w.GetWsKline() },
			"o", "c", "h", "l", "a", "q")
	})
}

func TestProcessFuturesFill(t *testing.T) {
	t.Parallel()
	ex := newFuturesWebsocketTestExchange(t)
	require.NoError(t, ex.WebsocketFuturesHandleData(t.Context(), nil, []byte(futuresFillFrame)), "WebsocketFuturesHandleData must not error")
	requireNothingRelayed(t, ex)

	subscribeFuturesPrivate(t, ex, subscription.MyTradesChannel)
	require.NoError(t, ex.WebsocketFuturesHandleData(t.Context(), nil, []byte(futuresFillFrame)), "WebsocketFuturesHandleData must not error")
	fills, ok := relayed(t, ex).([]fill.Data)
	require.True(t, ok, "fills must be relayed")
	// Closing a long is a sell, and the amount is in contracts
	exp := []fill.Data{{
		ID:            "987654321",
		Timestamp:     time.UnixMilli(1760942212000),
		Exchange:      ex.Name,
		AssetType:     asset.Futures,
		CurrencyPair:  futuresTradablePair,
		Side:          order.Sell,
		OrderID:       "123456789",
		ClientOrderID: "ext_001",
		TradeID:       "987654321",
		Price:         45000.5,
		Amount:        10,
	}}
	assert.Equal(t, exp, fills, "the fill should be relayed")
	requireNothingRelayed(t, ex)

	for name, tc := range map[string]struct {
		field, changed string
		side           order.Side
		pair           currency.Pair
	}{
		// futuresFillFrame gives the counterparty the fill's own number
		"a counterparty numbered apart from the fill": {`"opponentUid":987654321`, `"opponentUid":123987654`, order.Sell, futuresTradablePair},
		"a push sent after the fill":                  {`"ts":1760942212000`, `"ts":1760942212750`, order.Sell, futuresTradablePair},
		"a long opened":                               {`"side":4`, `"side":1`, order.Buy, futuresTradablePair},
		"a short closed":                              {`"side":4`, `"side":2`, order.Buy, futuresTradablePair},
		"a short opened":                              {`"side":4`, `"side":3`, order.Sell, futuresTradablePair},
		"a contract not held as an available pair":    {`"symbol":"BTC_USDT"`, `"symbol":"ETH_USDT"`, order.Sell, currency.NewPairWithDelimiter("ETH", "USDT", currency.UnderscoreDelimiter)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := newFuturesWebsocketTestExchange(t)
			subscribeFuturesPrivate(t, ex, subscription.MyTradesChannel)
			push := strings.Replace(futuresFillFrame, tc.field, tc.changed, 1)
			require.NoError(t, ex.WebsocketFuturesHandleData(t.Context(), nil, []byte(push)), "WebsocketFuturesHandleData must not error")
			want := slices.Clone(exp)
			want[0].Exchange, want[0].Side, want[0].CurrencyPair = ex.Name, tc.side, tc.pair
			assert.Equal(t, want, relayed(t, ex), "the fill should be relayed under its own number, contract, side and time")
		})
	}

	testFuturesPushPairFormats(t, subscription.MyTradesChannel, futuresFillFrame, func(fills []fill.Data) currency.Pair { return fills[0].CurrencyPair })
}

func TestProcessFuturesPosition(t *testing.T) {
	t.Parallel()
	relay := func(t *testing.T, ex *Exchange, frame string) []futures.Position {
		t.Helper()
		subscribeFuturesPrivate(t, ex, FuturesPositionsChannel)
		require.NoError(t, ex.WebsocketFuturesHandleData(t.Context(), nil, []byte(frame)), "WebsocketFuturesHandleData must not error")
		positions, ok := relayed(t, ex).([]futures.Position)
		require.True(t, ok, "the position must be relayed")
		return positions
	}
	ex := newFuturesWebsocketTestExchange(t)
	require.NoError(t, ex.WebsocketFuturesHandleData(t.Context(), nil, []byte(futuresPositionFrame)), "WebsocketFuturesHandleData must not error")
	requireNothingRelayed(t, ex)

	positions := relay(t, ex, futuresPositionFrame)
	// A held short position is open and short, its size is in contracts, its unrealised PNL is read from the push's
	// pnl, its version is the update ID and its collateral the settlement currency
	exp := []futures.Position{{
		Exchange:                  ex.Name,
		Asset:                     asset.Futures,
		Pair:                      futuresTradablePair,
		Underlying:                currency.BTC,
		CollateralCurrency:        currency.USDT,
		Leverage:                  decimal.NewFromInt(20),
		PositionMargin:            decimal.MustFromFloat(2250.025),
		InitialMarginRequirement:  decimal.MustFromFloat(2250.025),
		MaintenanceMarginFraction: decimal.MustFromFloat(0.2),
		EstimatedLiquidationPrice: decimal.MustFromFloat(50000),
		UpdateID:                  3,
		RealisedPNL:               decimal.MustFromFloat(-0.1125),
		UnrealisedPNL:             decimal.MustFromFloat(100.5),
		Status:                    order.Open,
		OpeningDate:               time.UnixMilli(1760942212000),
		OpeningPrice:              decimal.MustFromFloat(45000.5),
		OpeningDirection:          order.Short,
		LatestSize:                decimal.MustFromFloat(10),
		LatestDirection:           order.Short,
		LastUpdated:               time.UnixMilli(1760942213000),
	}}
	assert.Equal(t, exp, positions, "the open position should be relayed")

	require.NoError(t, ex.WebsocketFuturesHandleData(t.Context(), nil, []byte(strings.Replace(futuresPositionFrame, `"state":1`, `"state":3`, 1))),
		"WebsocketFuturesHandleData must not error for a closed position")
	positions, ok := relayed(t, ex).([]futures.Position)
	require.True(t, ok, "the closed position must be relayed")
	// A closed position closes at its update
	exp[0].Status, exp[0].CloseDate = order.Closed, time.UnixMilli(1760942213000)
	assert.Equal(t, exp, positions, "the closed position should be relayed")

	// Each state MEXC documents, isolated and cross-margin, long and short, at the contract's 1x and 500x bounds and the
	// leverages MEXC's examples use between them, with a ratio of more places and significant figures than a rounding
	// would keep. A closed position holds nothing
	open := exp[0]
	open.Status, open.CloseDate = order.Open, time.Time{}
	for _, state := range []struct {
		name, field string
		contracts   float64
		status      order.Status
		closeDate   time.Time
	}{
		{"held", `"state":1,`, 10, order.Open, time.Time{}},
		{"in system custody", `"state":2,`, 10, order.Open, time.Time{}},
		{"closed", `"state":3,`, 0, order.Closed, time.UnixMilli(1760942213000)},
	} {
		for _, mode := range []struct{ name, field string }{{"isolated", `"openType":1,`}, {"cross-margin", `"openType":2,`}} {
			for _, side := range []struct {
				name, field string
				direction   order.Side
			}{{"long", `"positionType":1,`, order.Long}, {"short", `"positionType":2,`, order.Short}} {
				for _, leverage := range []int64{1, 2, 20, 500} {
					t.Run(fmt.Sprintf("%s %s position %s at %dx", mode.name, side.name, state.name, leverage), func(t *testing.T) {
						t.Parallel()
						frame := futuresPositionFrame
						for _, field := range [][2]string{
							{`"state":1,`, state.field},
							{`"holdVol":10,`, `"holdVol":` + strconv.FormatFloat(state.contracts, 'f', -1, 64) + `,`},
							{`"openType":1,`, mode.field},
							{`"positionType":2,`, side.field},
							{`"leverage":20,`, `"leverage":` + strconv.FormatInt(leverage, 10) + `,`},
							{`"marginRatio":0.2,`, `"marginRatio":0.00027134567891234565,`},
						} {
							require.Containsf(t, frame, field[0], "the position frame must carry %s", field[0])
							frame = strings.Replace(frame, field[0], field[1], 1)
						}
						ex := newFuturesWebsocketTestExchange(t)
						positions := relay(t, ex, frame)
						want := open
						want.Exchange = ex.Name
						want.Status, want.CloseDate = state.status, state.closeDate
						want.OpeningDirection, want.LatestDirection = side.direction, side.direction
						want.Leverage = decimal.NewFromInt(leverage)
						want.LatestSize = decimal.MustFromFloat(state.contracts)
						want.MaintenanceMarginFraction = decimal.MustFromFloat(0.00027134567891234565)
						assert.Equal(t, []futures.Position{want}, positions, "the position should be relayed with its own margin ratio")
					})
				}
			}
		}
	}

	t.Run("on a contract whose details can't be read", func(t *testing.T) {
		t.Parallel()
		ex := newPrivateTestExchange(t, futuresHandler(t, futuresRoute{
			method: http.MethodGet, path: "contract/detail/country", envelope: `"success":false,"code":510,"message":"Requests are too frequent, please try again later"`,
		}))
		positions := relay(t, ex, futuresPositionFrame)
		want := open
		want.Exchange, want.CollateralCurrency = ex.Name, currency.EMPTYCODE
		assert.Equal(t, []futures.Position{want}, positions, "the position should be relayed without its collateral currency")
	})

	t.Run("MEXC's documented push", func(t *testing.T) {
		t.Parallel()
		ex := newFuturesWebsocketTestExchange(t)
		const frame = `{"channel":"push.personal.position","data":{"positionId":123456789,"symbol":"BTC_USDT","holdVol":10,` +
			`"positionType":1,"openType":1,"state":1,"frozenVol":0,"closeVol":0,"holdAvgPrice":45000.5,` +
			`"holdAvgPriceFullyScale":"45000.500000000000000000","closeAvgPrice":0,"openAvgPrice":45000.5,` +
			`"openAvgPriceFullyScale":"45000.500000000000000000","liquidatePrice":40000.0,"oim":2250.025,"adlLevel":1,` +
			`"im":2250.025,"holdFee":0,"realised":0,"leverage":20,"autoAddIm":false,"pnl":100.5,"marginRatio":0.2,` +
			`"newOpenAvgPrice":45000.5,"newCloseAvgPrice":0,"closeProfitLoss":0,"fee":0,` +
			`"deductFeeList":[{"currency":"USDT","deductFee":0.1125,"convertSettleFee":0.1125}],"makerFeeRate":0.0002,` +
			`"takerFeeRate":0.0004,"createTime":1760942212000,"updateTime":1760942212000,"version":1},"ts":1760942212000}`
		positions := relay(t, ex, frame)
		assert.Equal(t, []futures.Position{{
			Exchange:                  ex.Name,
			Asset:                     asset.Futures,
			Pair:                      futuresTradablePair,
			Underlying:                currency.BTC,
			CollateralCurrency:        currency.USDT,
			Leverage:                  decimal.NewFromInt(20),
			PositionMargin:            decimal.MustFromFloat(2250.025),
			InitialMarginRequirement:  decimal.MustFromFloat(2250.025),
			MaintenanceMarginFraction: decimal.MustFromFloat(0.2),
			EstimatedLiquidationPrice: decimal.MustFromFloat(40000),
			UpdateID:                  1,
			RealisedPNL:               decimal.MustFromFloat(0),
			UnrealisedPNL:             decimal.MustFromFloat(100.5),
			Status:                    order.Open,
			OpeningDate:               time.UnixMilli(1760942212000),
			OpeningPrice:              decimal.MustFromFloat(45000.5),
			OpeningDirection:          order.Long,
			LatestSize:                decimal.MustFromFloat(10),
			LatestDirection:           order.Long,
			LastUpdated:               time.UnixMilli(1760942212000),
		}}, positions, "MEXC's documented push should be relayed in full")
	})

	t.Run("a zero margin ratio", func(t *testing.T) {
		t.Parallel()
		require.Contains(t, futuresPositionFrame, `"marginRatio":0.2,`, "the position frame must carry its margin ratio")
		ex := newFuturesWebsocketTestExchange(t)
		frame := strings.Replace(futuresPositionFrame, `"marginRatio":0.2,`, `"marginRatio":0,"profitRatio":0.07,`, 1)
		positions := relay(t, ex, frame)
		require.Len(t, positions, 1, "one position must be relayed")
		assert.Truef(t, positions[0].MaintenanceMarginFraction.IsZero(), "a zero margin ratio should be relayed as zero, not %s", positions[0].MaintenanceMarginFraction)
	})

	for _, contract := range []struct {
		symbol string
		pair   currency.Pair
		settle currency.Code
	}{
		{"BTC_USD", futuresInversePair, currency.BTC},
		{"ETH_USD", currency.NewPairWithDelimiter("ETH", "USD", currency.UnderscoreDelimiter), currency.ETH},
	} {
		t.Run("an inverse contract's position on "+contract.symbol, func(t *testing.T) {
			t.Parallel()
			require.Contains(t, futuresPositionFrame, `"symbol":"BTC_USDT",`, "the position frame must carry its symbol")
			ex := newFuturesWebsocketTestExchange(t)
			ex.storeFuturesContracts([]*FuturesContractResponse{{Symbol: "ETH_USD", BaseCoin: currency.ETH, QuoteCoin: currency.USD, SettleCoin: currency.ETH, ContractSize: 10}})
			frame := strings.Replace(futuresPositionFrame, `"symbol":"BTC_USDT",`, `"symbol":"`+contract.symbol+`",`, 1)
			positions := relay(t, ex, frame)
			want := open
			want.Exchange, want.Pair, want.Underlying, want.CollateralCurrency = ex.Name, contract.pair, contract.pair.Base, contract.settle
			assert.Equal(t, []futures.Position{want}, positions, "the position should be collateralised in the contract's settlement currency")
		})
	}
	testFuturesPushPairFormats(t, FuturesPositionsChannel, futuresPositionFrame, func(positions []futures.Position) currency.Pair { return positions[0].Pair })

	// Every number the position type decodes is distinct, so that a field read in place of another is relayed wrong
	t.Run("a push carrying every field the position decodes", func(t *testing.T) {
		t.Parallel()
		ex := newFuturesWebsocketTestExchange(t)
		const frame = `{"channel":"push.personal.position","data":{"positionId":123456789,"symbol":"BTC_USDT","holdVol":11,` +
			`"positionType":2,"openType":1,"state":3,"frozenVol":5,"closeVol":4,"holdAvgPrice":45001.5,` +
			`"holdAvgPriceFullyScale":"45002.5","closeAvgPrice":45003.5,"openAvgPrice":45004.5,"openAvgPriceFullyScale":"45005.503",` +
			`"liquidatePrice":50006.5,"oim":2250.75,"im":2251.25,"adlLevel":6,"holdFee":0.375,"realised":-0.125,"leverage":25,` +
			`"marginRatio":0.0625,"autoAddIm":true,"profitRatio":0.07,"newOpenAvgPrice":45007.5,"newCloseAvgPrice":45008.5,` +
			`"closeProfitLoss":1.5,"fee":0.25,"totalFee":0.5,` +
			`"deductFeeList":[{"currency":"USDT","deductFee":0.625,"convertSettleFee":0.875}],"positionShowStatus":"CLOSING",` +
			`"positionDrop":true,"lowSaveTotalFee":"1.125","feeRates":{"min":0.0001,"max":0.0006},"unRealizedPnl":99.5,` +
			`"pnl":100.5,"zeroSaveTotalFeeBinance":1.25,"zeroTradeTotalFeeBinance":1.375,"version":7,` +
			`"createTime":1760942211000,"updateTime":1760942214000},"ts":1760942214000}`
		positions := relay(t, ex, frame)
		assert.Equal(t, []futures.Position{{
			Exchange:                  ex.Name,
			Asset:                     asset.Futures,
			Pair:                      futuresTradablePair,
			Underlying:                currency.BTC,
			CollateralCurrency:        currency.USDT,
			Leverage:                  decimal.NewFromInt(25),
			PositionMargin:            decimal.MustFromFloat(2251.25),
			InitialMarginRequirement:  decimal.MustFromFloat(2251.25),
			MaintenanceMarginFraction: decimal.MustFromFloat(0.0625),
			EstimatedLiquidationPrice: decimal.MustFromFloat(50006.5),
			UpdateID:                  7,
			RealisedPNL:               decimal.MustFromFloat(-0.125),
			UnrealisedPNL:             decimal.MustFromFloat(99.5),
			Status:                    order.Closed,
			OpeningDate:               time.UnixMilli(1760942211000),
			OpeningPrice:              decimal.MustFromFloat(45005.503),
			OpeningDirection:          order.Short,
			LatestSize:                decimal.MustFromFloat(11),
			LatestDirection:           order.Short,
			LastUpdated:               time.UnixMilli(1760942214000),
			CloseDate:                 time.UnixMilli(1760942214000),
		}}, positions, "each field should be relayed from its own field of the push")
	})
}

func TestWebsocketFuturesHandleData(t *testing.T) {
	t.Parallel()
	testReplyNames(t, `{"symbol":"1","ts":1761888808839}`, WebsocketFuturesResponse{Symbol: "1", Timestamp: types.Time(time.UnixMilli(1761888808839))})
	ex := newFuturesWebsocketTestExchange(t)
	// The cases share ex in order, and the check after them finds that none of them relayed anything
	for name, frame := range map[string]string{
		"pong":                               `{"channel":"pong","data":1792842501046,"ts":1792842501046}`,
		"unsubscribable push":                `{"channel":"push.personal.leverage.mode","data":{"leverageMode":1},"ts":1760942212000}`,
		"late subscription ack":              `{"channel":"rs.sub.ticker","data":"success","ts":1792842495741}`,
		"late marker refusal":                `{"channel":"rs.error","data":"Contract [gct-resync-1] not exists","ts":1792842495741}`,
		"late marker refusal in other words": `{"channel":"rs.error","data":"marker gct-resync-234 refused","ts":1792842495741}`,
	} {
		t.Run(name, func(t *testing.T) {
			require.NoErrorf(t, ex.WebsocketFuturesHandleData(t.Context(), &futuresReplyConnection{}, []byte(frame)), "WebsocketFuturesHandleData must not error for a %s", name)
		})
	}
	requireNothingRelayed(t, ex)

	// The cases share ex in order, each taking the next payload it relays. The venue pushes market data as protobuf, so
	// a market push in JSON is not read
	for _, frame := range []string{
		`{"channel":"push.unknown","data":{}}`,
		`{"channel":"surprise"}`,
		`{"symbol":"BTC_USDT","data":{"symbol":"BTC_USDT","lastPrice":80591.4,"bid1":80590,"ask1":80590.1},"channel":"push.ticker","ts":1792842497019}`,
	} {
		t.Run(frame, func(t *testing.T) {
			require.NoErrorf(t, ex.WebsocketFuturesHandleData(t.Context(), nil, []byte(frame)), "WebsocketFuturesHandleData must not error for %s", frame)
			warning, ok := relayed(t, ex).(websocket.UnhandledMessageWarning)
			require.Truef(t, ok, "%s must be reported as unhandled", frame)
			assert.Containsf(t, warning.Message, frame, "the warning should carry %s", frame)
		})
	}

	err := ex.WebsocketFuturesHandleData(t.Context(), &futuresReplyConnection{}, []byte(`{"channel":"rs.error","data":"Contract [FOO_BAR] not exists"}`))
	assert.ErrorIs(t, err, errFuturesWebsocketRejected, "a refusal no request waits for should be reported")
	assert.Error(t, ex.WebsocketFuturesHandleData(t.Context(), nil, []byte(`{"channel":`)), "a malformed frame should be refused")
	assert.ErrorIs(t, ex.WebsocketFuturesHandleData(t.Context(), nil, []byte(`null`)), proto.Error, "a frame neither a JSON object nor protobuf should be refused")

	for name, tc := range map[string]struct{ channel, frame, field, changed string }{
		"order with an unreadable amount filled": {subscription.MyOrdersChannel, futuresOrderFrame, `"dealVol":5`, `"dealVol":{}`},
		"order on a symbol naming no pair":       {subscription.MyOrdersChannel, futuresOrderFrame, `"symbol":"BTC_USDT"`, `"symbol":"BTC"`},
		"fill with an unreadable volume":         {subscription.MyTradesChannel, futuresFillFrame, `"vol":10`, `"vol":{}`},
		"fill on a symbol naming no pair":        {subscription.MyTradesChannel, futuresFillFrame, `"symbol":"BTC_USDT"`, `"symbol":"BTC"`},
		"balance with an unreadable amount":      {subscription.MyAccountChannel, futuresAssetFrame, `"availableBalance":9000.0`, `"availableBalance":{}`},
		"position with an unreadable size":       {FuturesPositionsChannel, futuresPositionFrame, `"holdVol":10`, `"holdVol":{}`},
		"position on a symbol naming no pair":    {FuturesPositionsChannel, futuresPositionFrame, `"symbol":"BTC_USDT"`, `"symbol":"BTC"`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Contains(t, tc.frame, tc.field, "the frame must carry the field changed")
			ex := newUnsentTestExchange(t)
			subscribeFuturesPrivate(t, ex, tc.channel)
			assert.Error(t, ex.WebsocketFuturesHandleData(t.Context(), nil, []byte(strings.Replace(tc.frame, tc.field, tc.changed, 1))), "the push should be refused")
			requireNothingRelayed(t, ex)
		})
	}

	for name, tc := range map[string]struct{ channel, frame string }{
		"order":                      {subscription.MyOrdersChannel, futuresOrderFrame},
		"fill":                       {subscription.MyTradesChannel, futuresFillFrame},
		"balance":                    {subscription.MyAccountChannel, futuresAssetFrame},
		"position":                   {FuturesPositionsChannel, futuresPositionFrame},
		"unknown channel":            {frame: `{"channel":"surprise"}`},
		"unknown push":               {frame: `{"channel":"push.unknown","data":{}}`},
		"market push without a body": {},
	} {
		t.Run(name+" refused by a full relay and relayed once it has room", func(t *testing.T) {
			t.Parallel()
			ex := newFuturesWebsocketTestExchange(t)
			sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: "test-key", Secret: "test-secret"})
			subscribeFuturesPrivate(t, ex, tc.channel)
			assertRelayRefusalReturned(t, ex, func() error { return ex.WebsocketFuturesHandleData(t.Context(), nil, []byte(tc.frame)) })
		})
	}
}

func TestHandleFuturesMarketPush(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		pushHex string
		relayed any
		stored  func(*Exchange) error
	}{
		{"ticker", futuresTickerPush, (*ticker.Price)(nil), func(ex *Exchange) error {
			_, err := ticker.GetTicker(ex.Name, futuresTradablePair, asset.Futures)
			return err
		}},
		{"depth", futuresDepthPush, (*orderbook.Depth)(nil), func(ex *Exchange) error {
			depth, err := orderbook.GetDepth(ex.Name, futuresTradablePair, asset.Futures)
			if err != nil {
				return err
			}
			_, err = depth.GetBestBid()
			return err
		}},
		{"deal", futuresDealPush, []trade.Data(nil), nil},
		{"kline", futuresKlinePush, kline.Item{}, nil},
	} {
		t.Run(tc.name+" is relayed once", func(t *testing.T) {
			t.Parallel()
			ex := newFuturesWebsocketTestExchange(t)
			require.NoError(t, ex.handleFuturesMarketPush(t.Context(), futuresPush(t, tc.pushHex)), "handleFuturesMarketPush must not error")
			assert.IsType(t, tc.relayed, relayed(t, ex), "the push should be relayed by its handler")
			requireNothingRelayed(t, ex)
			if tc.stored != nil {
				assert.NoError(t, tc.stored(ex), "what was pushed should be stored")
			}
		})

		t.Run(tc.name+" refused by a full relay and relayed once it has room", func(t *testing.T) {
			t.Parallel()
			ex := newFuturesWebsocketTestExchange(t)
			assert.IsType(t, tc.relayed, assertRelayRefusalReturned(t, ex, func() error {
				err := ex.handleFuturesMarketPush(t.Context(), futuresPush(t, tc.pushHex))
				if tc.stored != nil {
					assert.NoError(t, tc.stored(ex), "what was pushed should be stored even where the relay refuses it")
				}
				return err
			}), "the next push should be relayed")
		})
	}

	for _, tc := range []struct {
		name string
		edit func(*futurespb.ContractWrapper)
	}{
		{name: "a push without data its channel's decoder reads", edit: func(w *futurespb.ContractWrapper) { w.Data = nil }},
		{name: "a push whose data the package's schema leaves out", edit: func(w *futurespb.ContractWrapper) {
			w.Data = nil
			// MEXC's schema carries a fair price as member 2013, which the package's trimmed copy leaves out
			fairPrice := protowire.AppendString(protowire.AppendTag(nil, 1, protowire.BytesType), "BTC_USDT")
			fairPrice = protowire.AppendString(protowire.AppendTag(fairPrice, 2, protowire.BytesType), "56358.1")
			w.ProtoReflect().SetUnknown(protowire.AppendBytes(protowire.AppendTag(nil, 2013, protowire.BytesType), fairPrice))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newFuturesWebsocketTestExchange(t)
			push := futuresPushWith(t, futuresTickerPush, func(w *futurespb.ContractWrapper) {
				w.Channel = "push.fair.price"
				tc.edit(w)
			})
			require.NoError(t, ex.handleFuturesMarketPush(t.Context(), push), "handleFuturesMarketPush must not error")
			warning, ok := relayed(t, ex).(websocket.UnhandledMessageWarning)
			require.True(t, ok, "the push must be reported as unhandled")
			assert.Contains(t, warning.Message, "push.fair.price "+hex.EncodeToString(push), "the warning should carry the push's channel and the push in hex")
		})
	}

	t.Run("a truncated push", func(t *testing.T) {
		t.Parallel()
		ex := newFuturesWebsocketTestExchange(t)
		err := ex.handleFuturesMarketPush(t.Context(), futuresPush(t, futuresTickerPush)[:20])
		assert.ErrorIs(t, err, proto.Error, "handleFuturesMarketPush should refuse a push it cannot decode")
		requireNothingRelayed(t, ex)
	})
}

func TestParseFuturesPushNumbers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		values []string
		exp    []float64
		err    error
		// refused is the index of the number refused, which can have another after it
		refused int
	}{
		{name: "no fields", exp: []float64{}},
		{name: "numbers", values: []string{"56358.1", "91"}, exp: []float64{56358.1, 91}},
		{name: "an omitted number is zero", values: []string{"56358.1", ""}, exp: []float64{56358.1, 0}},
		{name: "a malformed number", values: []string{"56358.1", "91 contracts"}, err: strconv.ErrSyntax, refused: 1},
		{name: "a number out of range", values: []string{"1e400"}, err: strconv.ErrRange},
		{name: "not a number", values: []string{"NaN"}, err: errNumberNotFinite},
		{name: "not a number ahead of one", values: []string{"NaN", "91"}, err: errNumberNotFinite},
		{name: "an infinity", values: []string{"56358.1", "+Inf"}, err: errNumberNotFinite, refused: 1},
		{name: "a negative infinity", values: []string{"-Infinity"}, err: errNumberNotFinite},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fieldName := func(i int) string { return "field" + strconv.Itoa(i) }
			got := make([]float64, len(tc.values))
			fields := make([]futuresPushNumber, len(tc.values))
			for i, v := range tc.values {
				// A destination starting non-zero shows an omitted number is written as zero rather than skipped
				got[i] = -1
				fields[i] = futuresPushNumber{fieldName(i), v, &got[i]}
			}
			err := parseFuturesPushNumbers(fields...)
			if tc.err != nil {
				require.ErrorIs(t, err, tc.err, "parseFuturesPushNumbers must refuse the number")
				assert.ErrorContains(t, err, "futures push field "+fieldName(tc.refused)+":", "the refusal should name the field")
				assert.ErrorContains(t, err, strconv.Quote(tc.values[tc.refused]), "the refusal should quote the number")
				return
			}
			require.NoError(t, err, "parseFuturesPushNumbers must not error")
			assert.Equal(t, tc.exp, got, "the numbers should be parsed")
		})
	}
}

func TestFuturesPushTime(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		ms   int64
		exp  time.Time
	}{
		{name: "an omitted time is unset", exp: time.Time{}},
		{name: "a time in milliseconds", ms: 1796283279684, exp: time.UnixMilli(1796283279684)},
		{name: "the millisecond after the epoch", ms: 1, exp: time.UnixMilli(1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, futuresPushTime(tc.ms), "the push's time should be read from milliseconds")
		})
	}
}

func TestFuturesPushLevels(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		items []*futurespb.DepthItem
		exp   orderbook.Levels
		err   error
		field string
	}{
		{name: "no levels", exp: orderbook.Levels{}},
		{
			name:  "levels",
			items: []*futurespb.DepthItem{{Price: "56351.3", Vol: "231987", Count: 1}, {Price: "56351.4", Vol: "27840", Count: 3}},
			exp:   orderbook.Levels{{Price: 56351.3, Amount: 231987, OrderCount: 1}, {Price: 56351.4, Amount: 27840, OrderCount: 3}},
		},
		{name: "a malformed price", items: []*futurespb.DepthItem{{Price: "56351,3", Vol: "231987", Count: 1}}, err: strconv.ErrSyntax, field: "DepthInfo.asks.price"},
		{name: "a malformed volume", items: []*futurespb.DepthItem{{Price: "56351.3", Vol: "many", Count: 1}}, err: strconv.ErrSyntax, field: "DepthInfo.asks.vol"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			levels, err := futuresPushLevels("DepthInfo.asks", tc.items)
			if tc.err != nil {
				require.ErrorIs(t, err, tc.err, "futuresPushLevels must refuse the level")
				assert.ErrorContains(t, err, "futures push field "+tc.field+":", "the refusal should name the side and field")
				return
			}
			require.NoError(t, err, "futuresPushLevels must not error")
			assert.Equal(t, tc.exp, levels, "the levels should be read in order")
		})
	}
}

// futuresReplyConnection answers each futures websocket request with a recorded reply, or fails to send it with err,
// and routes no reply to a waiting request
type futuresReplyConnection struct {
	websocket.Connection
	mu    sync.Mutex
	reply []byte
	err   error
	sent  []*WebsocketFuturesRequest
	// late, when set, holds the late reply which is awaited until the test sends it, and lateErr refuses the wait.
	// awaiting, when set, is closed once the late reply is awaited
	late     chan websocket.MatchedResponse
	lateErr  error
	awaited  bool
	awaiting chan struct{}
	// hold, when set, holds each request until it is closed
	hold chan struct{}
	// markerReplies are the replies to each marker request, which is recorded in markers with the number of replies
	// its wait expects in expected
	markerReplies [][]byte
	markers       []*WebsocketFuturesRequest
	expected      []int
}

// IsConnected reports the connection as connected, so that its request state is kept
func (*futuresReplyConnection) IsConnected() bool { return true }

// SendMessageReturnResponsesWithInspector records a marker request and returns the recorded replies to it, or fails to
// send it
func (c *futuresReplyConnection) SendMessageReturnResponsesWithInspector(_ context.Context, _ request.EndpointLimit, signature, payload any, expected int, _ websocket.Inspector) ([][]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if signature != futuresWebsocketReplySignature {
		return nil, common.ErrTypeAssertFailure
	}
	req, ok := payload.(*WebsocketFuturesRequest)
	if !ok {
		return nil, common.ErrTypeAssertFailure
	}
	c.expected = append(c.expected, expected)
	if c.err != nil {
		return nil, c.err
	}
	c.markers = append(c.markers, req)
	return c.markerReplies, nil
}

// SendMessageReturnResponse records a request and returns the recorded reply, or fails to send it
func (c *futuresReplyConnection) SendMessageReturnResponse(_ context.Context, _ request.EndpointLimit, signature, payload any) ([]byte, error) {
	c.mu.Lock()
	hold := c.hold
	c.mu.Unlock()
	if hold != nil {
		<-hold
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if signature != futuresWebsocketReplySignature {
		return nil, common.ErrTypeAssertFailure
	}
	req, ok := payload.(*WebsocketFuturesRequest)
	if !ok {
		return nil, common.ErrTypeAssertFailure
	}
	if c.err != nil {
		return nil, c.err
	}
	c.sent = append(c.sent, req)
	return c.reply, nil
}

// MatchReturnResponses records that a late reply is waited for, and ends the wait at once without one
func (c *futuresReplyConnection) MatchReturnResponses(context.Context, any, int) (<-chan websocket.MatchedResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.awaited = true
	if c.lateErr != nil {
		// Closed rather than nil, or code waiting on it despite the error would end the run rather than fail the test
		refused := make(chan websocket.MatchedResponse)
		close(refused)
		return refused, c.lateErr
	}
	if c.late != nil {
		if c.awaiting != nil {
			close(c.awaiting)
			c.awaiting = nil
		}
		return c.late, nil
	}
	matched := make(chan websocket.MatchedResponse, 1)
	matched <- websocket.MatchedResponse{Err: websocket.ErrSignatureTimeout}
	return matched, nil
}

// IncomingWithData reports that no request waits for a reply
func (*futuresReplyConnection) IncomingWithData(any, []byte) bool {
	return false
}

// SendJSONMessage fails to send an unsubscription with err
func (c *futuresReplyConnection) SendJSONMessage(context.Context, request.EndpointLimit, any) error {
	return c.err
}

func TestFuturesWebsocketRequest(t *testing.T) { //nolint:tparallel // Other tests running beside it could run out its connections' reply limits, so only its cases run in parallel
	ex := newFuturesWebsocketTestExchange(t)
	req := &WebsocketFuturesRequest{Method: "sub.ticker", Param: &WebsocketFuturesChannelParams{Symbol: "BTC_USDT"}}
	// The cases share ex and req in order, so each also checks that a request keeps nothing from the last
	for name, tc := range map[string]struct {
		reply string
		err   error
		// text is the error's, after the refused request's
		text string
	}{
		"acknowledged":                 {`{"channel":"rs.sub.ticker","data":"success","ts":1792842495741}`, nil, ""},
		"refused":                      {`{"channel":"rs.error","data":"Contract [FOO_BAR] not exists","ts":1792842495741}`, errFuturesWebsocketRejected, ": sub.ticker: Contract [FOO_BAR] not exists"},
		"unsuccessful acknowledgement": {`{"channel":"rs.sub.ticker","data":"Not support interval","ts":1792842495741}`, errFuturesWebsocketRejected, ": sub.ticker answered by rs.sub.ticker: Not support interval"},
		"another channel acknowledged": {`{"channel":"rs.sub.deal","data":"success","ts":1792842495741}`, errFuturesWebsocketRejected, ": sub.ticker answered by rs.sub.deal: success"},
		"refusal object":               {`{"channel":"rs.sub.ticker","data":{"code":1,"msg":"refused"},"ts":1792842495741}`, errFuturesWebsocketRejected, `: sub.ticker answered by rs.sub.ticker: {"code":1,"msg":"refused"}`},
		"null":                         {`null`, common.ErrNoResponse, ""},
	} {
		t.Run(name, func(t *testing.T) {
			err := ex.futuresWebsocketRequest(t.Context(), &futuresReplyConnection{reply: []byte(tc.reply)}, req)
			assert.ErrorIsf(t, err, tc.err, "the reply %s should be read", tc.reply)
			if tc.text != "" {
				assert.EqualError(t, err, tc.err.Error()+tc.text, "the error should name the request and what the venue answered")
			}
		})
	}
	for _, reply := range []string{`{"channel":`, `{"channel":"rs.sub.ticker","data":"success","symbol":7}`} {
		assert.Errorf(t, ex.futuresWebsocketRequest(t.Context(), &futuresReplyConnection{reply: []byte(reply)}, req), "the malformed reply %s should be refused", reply)
	}

	t.Run("holds the request lock", func(t *testing.T) {
		t.Parallel()
		ex := newFuturesWebsocketTestExchange(t)
		req := &WebsocketFuturesRequest{Method: "sub.ticker", Param: &WebsocketFuturesChannelParams{Symbol: "BTC_USDT"}}
		acknowledging := &futuresReplyConnection{reply: []byte(`{"channel":"rs.sub.ticker","data":"success"}`)}
		ctx := &lockCheckingContext{Context: t.Context(), lock: &ex.futuresConnectionState(acknowledging).mu}
		require.NoError(t, ex.futuresWebsocketRequest(ctx, acknowledging, req), "futuresWebsocketRequest must not error")
		require.NotEmpty(t, ctx.held, "the request's context must be checked before it is sent")
		assert.NotContains(t, ctx.held, false, "the request's context should be checked under the request lock, so that one ending while it waits for the lock is not sent")

		synctest.Test(t, func(t *testing.T) {
			ex := newFuturesWebsocketTestExchange(t)
			conn := &futuresReplyConnection{err: websocket.ErrSignatureTimeout, late: make(chan websocket.MatchedResponse, 1)}
			done := make(chan error, 1)
			// Taken before the request starts, as a lookup waiting on a lock the request holds would hang the bubble
			state := ex.futuresConnectionState(conn)
			go func() { done <- ex.futuresWebsocketRequest(t.Context(), conn, req) }()
			synctest.Wait()
			held := !state.mu.TryLock()
			if !held {
				state.mu.Unlock()
			}
			conn.late <- websocket.MatchedResponse{Err: websocket.ErrSignatureTimeout}
			require.ErrorIs(t, <-done, websocket.ErrSignatureTimeout, "futuresWebsocketRequest must return the timeout")
			assert.True(t, conn.awaited, "the late reply should be awaited")
			assert.True(t, held, "the request lock should be held until the late reply is read, so that no other request is sent meanwhile")
			assert.Equal(t, map[websocket.Connection]int{conn: 1}, futuresRepliesOwed(ex), "a connection whose late reply did not come should owe it")
		})

		synctest.Test(t, func(t *testing.T) {
			ex := newFuturesWebsocketTestExchange(t)
			hold := make(chan struct{})
			conn := &futuresReplyConnection{reply: []byte(`{"channel":"rs.sub.ticker","data":"success"}`), hold: hold}
			state := ex.futuresConnectionState(conn)
			done := make(chan error, 1)
			go func() { done <- ex.futuresWebsocketRequest(t.Context(), conn, req) }()
			synctest.Wait()
			held := !state.mu.TryLock()
			if !held {
				state.mu.Unlock()
			}
			close(hold)
			require.NoError(t, <-done, "futuresWebsocketRequest must not error")
			assert.True(t, held, "the request lock should be held while the request waits for its reply, so that no other request is sent meanwhile")
		})
	})

	t.Run("keeps its connection's count exact across concurrent requests", func(t *testing.T) {
		t.Parallel()
		ex := newFuturesWebsocketTestExchange(t)
		req := &WebsocketFuturesRequest{Method: "sub.ticker", Param: &WebsocketFuturesChannelParams{Symbol: "BTC_USDT"}}
		conn := new(unansweredFuturesConnection)
		const callers, requests = 4, 250
		var wg sync.WaitGroup
		for range callers {
			wg.Go(func() {
				for range requests {
					assert.ErrorIs(t, ex.futuresWebsocketRequest(t.Context(), conn, req), websocket.ErrSignatureTimeout, "each request should go unanswered")
				}
			})
		}
		finished := make(chan struct{})
		go func() {
			wg.Wait()
			close(finished)
		}()
		select {
		case <-finished:
		case <-time.After(time.Minute):
			require.FailNow(t, "every concurrent request must return")
		}
		assert.Equal(t, int64(callers*requests-1), conn.markers.Load(), "every request after the first should resync the reply the one before it owes")
		assert.Equal(t, map[websocket.Connection]int{conn: 1}, futuresRepliesOwed(ex), "only the last request's reply should be owed")
	})

	t.Run("holds its own connection's lock alone", func(t *testing.T) {
		t.Parallel()
		ex := newFuturesWebsocketTestExchange(t)
		req := &WebsocketFuturesRequest{Method: "sub.ticker", Param: &WebsocketFuturesChannelParams{Symbol: "BTC_USDT"}}
		awaiting := make(chan struct{})
		waiting := &futuresReplyConnection{err: websocket.ErrSignatureTimeout, late: make(chan websocket.MatchedResponse, 1), awaiting: awaiting}
		done := make(chan error, 1)
		go func() { done <- ex.futuresWebsocketRequest(t.Context(), waiting, req) }()
		select {
		case <-awaiting:
		case err := <-done:
			require.Failf(t, "futuresWebsocketRequest must not return early", "the request must wait for its late reply, not return %v", err)
		case <-time.After(time.Minute):
			require.FailNow(t, "the request must reach its wait for a late reply")
		}
		// A request held up by the other connection's lock is let through when the late reply comes, a minute later
		release := time.AfterFunc(time.Minute, func() { waiting.late <- websocket.MatchedResponse{Err: websocket.ErrSignatureTimeout} })
		other := &futuresReplyConnection{reply: []byte(`{"channel":"rs.sub.ticker","data":"success"}`)}
		require.NoError(t, ex.futuresWebsocketRequest(t.Context(), other, req), "a request on another connection must be answered")
		if assert.True(t, release.Stop(), "a request on another connection should not wait for one awaiting its late reply") {
			waiting.late <- websocket.MatchedResponse{Err: websocket.ErrSignatureTimeout}
		}
		select {
		case err := <-done:
			require.ErrorIs(t, err, websocket.ErrSignatureTimeout, "futuresWebsocketRequest must return the timeout")
		case <-time.After(time.Minute):
			require.FailNow(t, "the request must return once its late reply is read")
		}
		assert.Equal(t, map[websocket.Connection]int{waiting: 1}, futuresRepliesOwed(ex), "only the connection whose late reply did not come should owe it")
	})

	t.Run("send failure", func(t *testing.T) {
		t.Parallel()
		ex := newFuturesWebsocketTestExchange(t)
		errSendFailed := errors.New("websocket connection: cannot send message")
		conn := &futuresReplyConnection{err: errSendFailed}
		err := ex.futuresWebsocketRequest(t.Context(), conn, &WebsocketFuturesRequest{Method: "sub.ticker", Param: &WebsocketFuturesChannelParams{Symbol: "BTC_USDT"}})
		require.ErrorIs(t, err, errSendFailed, "a request which could not be sent must return why")
		assert.False(t, conn.awaited, "a request which was never sent should not wait for a reply")
		assert.Empty(t, futuresRepliesOwed(ex), "a request which was never sent should leave no reply owed")
	})

	t.Run("late reply wait refused", func(t *testing.T) {
		t.Parallel()
		ex := newFuturesWebsocketTestExchange(t)
		conn := &futuresReplyConnection{err: websocket.ErrSignatureTimeout, lateErr: errors.New("signature collision")}
		err := ex.futuresWebsocketRequest(t.Context(), conn, &WebsocketFuturesRequest{Method: "sub.ticker", Param: &WebsocketFuturesChannelParams{Symbol: "BTC_USDT"}})
		require.ErrorIs(t, err, websocket.ErrSignatureTimeout, "futuresWebsocketRequest must return the timeout")
		assert.True(t, conn.awaited, "the late reply should be waited for")
		assert.Equal(t, 1, futuresRepliesOwed(ex)[conn], "a connection whose late reply could not be waited for should owe it")
	})

	t.Run("owed reply", func(t *testing.T) {
		t.Parallel()
		const (
			owed    = `{"channel":"rs.sub.ticker","data":"success","ts":1792842495741}`
			refusal = `{"channel":"rs.error","data":"Contract [gct-resync-1] not exists","ts":1792842495741}`
		)
		errSendFailed := errors.New("websocket connection: cannot send message")
		req := &WebsocketFuturesRequest{Method: "sub.ticker", Param: &WebsocketFuturesChannelParams{Symbol: "BTC_USDT"}}
		for _, tc := range []struct {
			name    string
			replies []string
			sendErr error
			err     error
			// owedAfter is how many replies the connection owes after a failed marker: the one it owed, and the
			// marker's own when the marker was sent
			owedAfter int
		}{
			{name: "marker answered", replies: []string{refusal}},
			{name: "marker answered after the reply owed", replies: []string{owed, refusal}},
			{name: "marker refused in other words", replies: []string{`{"channel":"rs.error","data":"marker gct-resync-1 refused"}`}},
			{name: "marker unanswered after its replies", replies: []string{owed, owed}, err: errFuturesWebsocketOutOfStep, owedAfter: 2},
			{name: "no replies", err: errFuturesWebsocketOutOfStep, owedAfter: 2},
			{name: "marker not sent", sendErr: errSendFailed, err: errSendFailed, owedAfter: 1},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := newFuturesWebsocketTestExchange(t)
				conn := &futuresReplyConnection{reply: []byte(`{"channel":"rs.sub.ticker","data":"success"}`), err: tc.sendErr}
				for _, r := range tc.replies {
					conn.markerReplies = append(conn.markerReplies, []byte(r))
				}
				ex.futuresConnectionState(conn).repliesOwed = 1
				err := ex.futuresWebsocketRequest(t.Context(), conn, req)
				if tc.err != nil {
					require.ErrorIs(t, err, tc.err, "futuresWebsocketRequest must return why the connection is out of step")
					assert.ErrorIs(t, err, errFuturesWebsocketOutOfStep, "the request should fail as out of step")
					assert.Empty(t, conn.sent, "a request should not be sent until a marker is answered")
					assert.Equal(t, tc.owedAfter, futuresRepliesOwed(ex)[conn], "the connection should still owe its reply, and a marker's when one was sent")
					return
				}
				require.NoError(t, err, "futuresWebsocketRequest must not error")
				assert.Equal(t, []*WebsocketFuturesRequest{req}, conn.sent, "the request should be sent once a marker is answered")
				assert.Empty(t, futuresRepliesOwed(ex), "no reply should be owed once a marker is answered")
				exp := []*WebsocketFuturesRequest{{Method: "sub.ticker", Param: &WebsocketFuturesChannelParams{Symbol: "gct-resync-1"}}}
				assert.Equal(t, exp, conn.markers, "the marker should be a subscription to a symbol no contract has")
			})
		}
	})

	t.Run("refuses a nil connection", func(t *testing.T) {
		t.Parallel()
		ended, cancel := context.WithCancel(t.Context())
		cancel()
		for name, conn := range map[string]websocket.Connection{"nil interface": nil, "typed nil": (*futuresReplyConnection)(nil)} {
			for state, ctx := range map[string]context.Context{"live context": t.Context(), "ended context": ended} {
				for held, holder := range nilConnectionStateHolders() {
					t.Run(name+", "+state+", "+held, func(t *testing.T) {
						t.Parallel()
						ex := newFuturesWebsocketTestExchange(t)
						other := holder(t, ex)
						var heldState *futuresConnection
						if other != nil {
							heldState = ex.futuresConnectionState(other)
							heldState.repliesOwed++
						}
						req := &WebsocketFuturesRequest{Method: "sub.ticker", Param: &WebsocketFuturesChannelParams{Symbol: "BTC_USDT"}}
						assert.ErrorIs(t, ex.futuresWebsocketRequest(ctx, conn, req), common.ErrNilPointer, "futuresWebsocketRequest should refuse the connection")
						states := futuresRequestStates(ex)
						if other != nil {
							assert.Len(t, states, 1, "a refused connection should leave only the request state already held")
							assert.Same(t, heldState, states[other], "a refused connection should leave the held request state, and so its request lock, in place")
							assert.Equal(t, 1, heldState.repliesOwed, "a refused connection should leave the reply the other connection owes")
						} else {
							assert.Empty(t, states, "a refused connection should leave no request state for a later request to read")
						}
					})
				}
			}
		}
	})
}

type lockCheckingContext struct {
	context.Context //nolint:containedctx // lockCheckingContext implements context.Context
	lock            *sync.Mutex
	held            []bool
}

func (c *lockCheckingContext) Err() error {
	held := !c.lock.TryLock()
	if !held {
		c.lock.Unlock()
	}
	c.held = append(c.held, held)
	return c.Context.Err()
}

// futuresLateReplyVenue is a mock futures venue which acknowledges a BTC_USDT subscription once its hold has passed, or
// never when the hold is negative, refuses any other once the symbol's delay has passed, never when that is negative,
// and records the symbols it is sent
type futuresLateReplyVenue struct {
	hold    time.Duration
	delays  map[string]time.Duration
	mu      sync.Mutex
	symbols []string
}

func (v *futuresLateReplyVenue) handle(_ testing.TB, msg []byte, conn *gws.Conn) error {
	var req struct {
		Param WebsocketFuturesChannelParams `json:"param"`
	}
	if err := json.Unmarshal(msg, &req); err != nil {
		return err
	}
	v.mu.Lock()
	v.symbols = append(v.symbols, req.Param.Symbol)
	v.mu.Unlock()
	if delay, ok := v.delays[req.Param.Symbol]; ok {
		if delay < 0 {
			return nil
		}
		time.Sleep(delay)
	}
	reply := `{"channel":"rs.error","data":"Contract [` + req.Param.Symbol + `] not exists","ts":1792842495741}`
	if req.Param.Symbol == "BTC_USDT" {
		if v.hold < 0 {
			return nil
		}
		time.Sleep(v.hold)
		reply = `{"channel":"rs.sub.ticker","data":"success","ts":1792842495741}`
	}
	return conn.WriteMessage(gws.TextMessage, []byte(reply))
}

func (v *futuresLateReplyVenue) sent() []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return slices.Clone(v.symbols)
}

// dialFuturesTestVenue dials a venue in memory, so that a synctest bubble can wait on the connection, and handles what
// the venue sends until the test ends
func dialFuturesTestVenue(t *testing.T, ex *Exchange, handle mockws.WsMockFunc) websocket.Connection {
	t.Helper()
	server, dialer := mockws.NewTestServer(t, mockws.CurryWsMockUpgrader(t, handle))
	conn, err := ex.Websocket.CreateTestConnection(futuresPublicConnection)
	require.NoError(t, err, "CreateTestConnection must not error")
	conn.SetURL("ws" + strings.TrimPrefix(server.URL, "http"))
	require.NoError(t, conn.Dial(t.Context(), dialer, http.Header{}, nil), "Dial must not error")
	ctx := t.Context()
	read := make(chan error, 1)
	go func() {
		var errs error
		for resp := conn.ReadMessage(); resp.Raw != nil; resp = conn.ReadMessage() {
			errs = common.AppendError(errs, ex.WebsocketFuturesHandleData(ctx, conn, resp.Raw))
		}
		read <- errs
	}()
	t.Cleanup(func() {
		assert.NoError(t, conn.Shutdown(), "Shutdown should not error")
		select {
		case err := <-read:
			assert.NoError(t, err, "WebsocketFuturesHandleData should not error")
		case <-time.After(time.Minute):
			assert.Fail(t, "the connection's reads should end once it is shut down")
		}
	})
	return conn
}

func TestFuturesWebsocketRequestAwaitsLateReply(t *testing.T) {
	t.Parallel()
	limit := exchange.DefaultWebsocketResponseMaxLimit
	for _, tc := range []struct {
		name string
		// hold is how long the venue holds the first request's reply; a negative hold is never answered
		hold time.Duration
		ctx  func(context.Context) (context.Context, context.CancelFunc)
		err  error
		// returned is when the first request returns, on the test's fake clock
		returned time.Duration
		sent     []string
	}{
		{
			name: "deadline passed while waiting",
			hold: 200 * time.Millisecond,
			ctx: func(ctx context.Context) (context.Context, context.CancelFunc) {
				return context.WithTimeout(ctx, 50*time.Millisecond)
			},
			err:      context.DeadlineExceeded,
			returned: 200 * time.Millisecond,
			sent:     []string{"BTC_USDT", "BTC_USD"},
		},
		{
			name: "cancelled while waiting",
			hold: 200 * time.Millisecond,
			ctx: func(ctx context.Context) (context.Context, context.CancelFunc) {
				ctx, cancel := context.WithCancel(ctx)
				time.AfterFunc(50*time.Millisecond, cancel)
				return ctx, cancel
			},
			err:      context.Canceled,
			returned: 200 * time.Millisecond,
			sent:     []string{"BTC_USDT", "BTC_USD"},
		},
		{
			name:     "signature timeout",
			hold:     limit + time.Second,
			ctx:      context.WithCancel,
			err:      websocket.ErrSignatureTimeout,
			returned: limit + time.Second,
			sent:     []string{"BTC_USDT", "BTC_USD"},
		},
		{
			name:     "reply after both wait limits",
			hold:     2*limit + time.Second,
			ctx:      context.WithCancel,
			err:      websocket.ErrSignatureTimeout,
			returned: 2 * limit,
			sent:     []string{"BTC_USDT", "gct-resync-1", "BTC_USD"},
		},
		{
			name: "never answered",
			hold: -1,
			ctx: func(ctx context.Context) (context.Context, context.CancelFunc) {
				return context.WithTimeout(ctx, 50*time.Millisecond)
			},
			err:      context.DeadlineExceeded,
			returned: 50*time.Millisecond + limit,
			sent:     []string{"BTC_USDT", "gct-resync-1", "BTC_USD"},
		},
		{
			name: "deadline passed before sending",
			hold: 200 * time.Millisecond,
			ctx: func(ctx context.Context) (context.Context, context.CancelFunc) {
				return context.WithDeadline(ctx, time.Now())
			},
			err:  context.DeadlineExceeded,
			sent: []string{"BTC_USD"},
		},
		{
			name: "cancelled before sending",
			hold: 200 * time.Millisecond,
			ctx: func(ctx context.Context) (context.Context, context.CancelFunc) {
				ctx, cancel := context.WithCancel(ctx)
				cancel()
				return ctx, cancel
			},
			err:  context.Canceled,
			sent: []string{"BTC_USD"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				// Lets a held reply and a wait for one end, should a failed assertion end the case early
				defer synctest.Sleep(time.Minute)
				ex := newFuturesWebsocketTestExchange(t)
				require.Equal(t, limit, ex.WebsocketResponseMaxLimit, "the test config must set the default response limit")
				venue := &futuresLateReplyVenue{hold: tc.hold}
				conn := dialFuturesTestVenue(t, ex, venue.handle)
				ctx, cancel := tc.ctx(t.Context())
				defer cancel()
				start := time.Now()
				err := ex.futuresWebsocketRequest(ctx, conn, &WebsocketFuturesRequest{Method: "sub.ticker", Param: &WebsocketFuturesChannelParams{Symbol: "BTC_USDT"}})
				require.ErrorIs(t, err, tc.err, "the unacknowledged request must return why it was given up on")
				assert.Equal(t, tc.returned, time.Since(start), "the request should return once its late reply is read, or its wait for one ends")
				err = ex.futuresWebsocketRequest(t.Context(), conn, &WebsocketFuturesRequest{Method: "sub.ticker", Param: &WebsocketFuturesChannelParams{Symbol: "BTC_USD"}})
				assert.ErrorIs(t, err, errFuturesWebsocketRejected, "the next request should be answered by its own reply, not the late one")
				assert.Equal(t, tc.sent, venue.sent(), "only a request whose context has not ended should be sent, after a marker while a reply is owed")
				assert.Empty(t, futuresRepliesOwed(ex), "no reply should be owed once the next request is answered")
			})
		})
	}
}

func TestFuturesWebsocketRequestResync(t *testing.T) {
	t.Parallel()
	limit := exchange.DefaultWebsocketResponseMaxLimit
	for _, tc := range []struct {
		name string
		// gap is how long after the first marker's wait ends the next request is sent; the venue refuses that marker a
		// second after its wait ends, and the next a second after it is sent, so that their refusals arrive apart
		gap time.Duration
	}{
		{name: "late marker refusal during the next marker's wait"},
		{name: "late marker refusal while no request waits", gap: 2 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				defer synctest.Sleep(time.Minute)
				ex := newFuturesWebsocketTestExchange(t)
				venue := &futuresLateReplyVenue{hold: -1, delays: map[string]time.Duration{"gct-resync-1": 2*limit + time.Second, "gct-resync-2": time.Second}}
				conn := dialFuturesTestVenue(t, ex, venue.handle)
				subscribe := func(symbol string) error {
					return ex.futuresWebsocketRequest(t.Context(), conn, &WebsocketFuturesRequest{Method: "sub.ticker", Param: &WebsocketFuturesChannelParams{Symbol: symbol}})
				}
				require.ErrorIs(t, subscribe("BTC_USDT"), websocket.ErrSignatureTimeout, "an unanswered request must time out")
				start := time.Now()
				err := subscribe("BTC_USD")
				require.ErrorIs(t, err, errFuturesWebsocketOutOfStep, "a request must fail when the marker before it goes unanswered")
				assert.ErrorIs(t, err, websocket.ErrSignatureTimeout, "the failure should carry the marker's timeout")
				assert.Equal(t, 2*limit, time.Since(start), "an unanswered marker should be waited for twice the response limit")
				assert.Equal(t, []string{"BTC_USDT", "gct-resync-1"}, venue.sent(), "a request should not be sent until a marker is answered")
				assert.Equal(t, 2, futuresRepliesOwed(ex)[conn], "the connection should owe the request's reply and the marker's")
				synctest.Sleep(tc.gap)
				err = subscribe("BTC_USD")
				assert.ErrorIs(t, err, errFuturesWebsocketRejected, "a request should be answered once a later marker is")
				assert.ErrorContains(t, err, "Contract [BTC_USD]", "the request should be answered by its own reply, not an earlier marker's")
				assert.Equal(t, []string{"BTC_USDT", "gct-resync-1", "gct-resync-2", "BTC_USD"}, venue.sent(), "each resync should send a marker of its own")
				assert.Empty(t, futuresRepliesOwed(ex), "no reply should be owed once a marker is answered")
			})
		})
	}
}

func TestFuturesWebsocketRequestResyncContextEnds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		defer synctest.Sleep(time.Minute)
		ex := newFuturesWebsocketTestExchange(t)
		venue := &futuresLateReplyVenue{hold: -1, delays: map[string]time.Duration{"gct-resync-1": -1}}
		conn := dialFuturesTestVenue(t, ex, venue.handle)
		err := ex.futuresWebsocketRequest(t.Context(), conn, &WebsocketFuturesRequest{Method: "sub.ticker", Param: &WebsocketFuturesChannelParams{Symbol: "BTC_USDT"}})
		require.ErrorIs(t, err, websocket.ErrSignatureTimeout, "an unanswered request must time out")
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		start := time.Now()
		err = ex.futuresWebsocketRequest(ctx, conn, &WebsocketFuturesRequest{Method: "sub.ticker", Param: &WebsocketFuturesChannelParams{Symbol: "BTC_USD"}})
		require.ErrorIs(t, err, errFuturesWebsocketOutOfStep, "a request whose context ends during the marker's wait must fail as out of step")
		assert.ErrorIs(t, err, context.DeadlineExceeded, "the failure should carry the context's error")
		assert.Equal(t, 50*time.Millisecond, time.Since(start), "the request should return when its context ends")
		assert.Equal(t, []string{"BTC_USDT", "gct-resync-1"}, venue.sent(), "a request should not be sent until a marker is answered")
		assert.Equal(t, 2, futuresRepliesOwed(ex)[conn], "the connection should owe the request's reply and the marker's")
	})
}

func TestFuturesRequestSent(t *testing.T) {
	t.Parallel()
	match := websocket.NewMatch()
	_, err := match.Set(futuresWebsocketReplySignature, 1)
	require.NoError(t, err, "Set must not error")
	_, collision := match.Set(futuresWebsocketReplySignature, 1)
	require.Error(t, collision, "a second wait for the reply signature must be refused")
	for _, tc := range []struct {
		name string
		err  error
		sent bool
	}{
		{name: "reply timed out", err: fmt.Errorf("%s %w %v", "MEXC", websocket.ErrSignatureTimeout, futuresWebsocketReplySignature), sent: true},
		{name: "deadline passed waiting for the reply", err: context.DeadlineExceeded, sent: true},
		{name: "cancelled waiting for the reply", err: context.Canceled, sent: true},
		{name: "deadline the rate limiter's delay would pass", err: fmt.Errorf("%s websocket connection: rate limit error: %w", "MEXC", fmt.Errorf("rate limit delay of %s will exceed deadline: %w", 100*time.Millisecond, context.DeadlineExceeded))},
		{name: "deadline passed waiting for the rate limiter", err: fmt.Errorf("%s websocket connection: rate limit error: %w", "MEXC", context.DeadlineExceeded)},
		{name: "cancelled waiting for the rate limiter", err: fmt.Errorf("%s websocket connection: rate limit error: %w", "MEXC", context.Canceled)},
		{name: "deadline passed at the rate limit barrier", err: fmt.Errorf("%s websocket connection: rate limit barrier error: %w", "MEXC", context.DeadlineExceeded)},
		{name: "cancelled at the rate limit barrier", err: fmt.Errorf("%s websocket connection: rate limit barrier error: %w", "MEXC", context.Canceled)},
		{name: "delay the rate limiter may not take", err: fmt.Errorf("%s websocket connection: rate limit error: %w", "MEXC", request.ErrDelayNotAllowed)},
		{name: "rejected at the rate limiter's barrier", err: fmt.Errorf("%s websocket connection: rate limit error: %w", "MEXC", request.ErrRateLimitBarrierRejected)},
		{name: "barrier participant reused at the rate limiter", err: fmt.Errorf("%s websocket connection: rate limit error: %w", "MEXC", request.ErrRateLimitBarrierParticipantUsed)},
		{name: "reply already awaited", err: collision},
		{name: "disconnected", err: fmt.Errorf("%s websocket connection: cannot send message %w", "MEXC", errors.New("websocket connection is disconnected"))},
		{name: "write failed", err: gws.ErrCloseSent},
		{name: "no error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.sent, futuresRequestSent(tc.err), "futuresRequestSent should report whether the failed request was sent")
		})
	}
}

func TestAwaitLateFuturesReply(t *testing.T) {
	t.Parallel()
	limit := exchange.DefaultWebsocketResponseMaxLimit
	for _, tc := range []struct {
		name string
		// hold is how long the venue holds its reply to the request given up on; a negative hold is never answered
		hold time.Duration
		// contextEnds is how far into the wait its context ends; zero never ends it, and a negative one ends it before
		contextEnds time.Duration
		refused     bool
		received    bool
		// returned is when the wait returns, on the test's fake clock
		returned time.Duration
	}{
		{name: "reply received", hold: 200 * time.Millisecond, received: true, returned: 200 * time.Millisecond},
		{name: "refusal received", hold: 200 * time.Millisecond, refused: true, received: true, returned: 200 * time.Millisecond},
		{name: "reply received after the context had ended", hold: 200 * time.Millisecond, contextEnds: -1, received: true, returned: 200 * time.Millisecond},
		{name: "reply received after the context ends during the wait", hold: 200 * time.Millisecond, contextEnds: 50 * time.Millisecond, received: true, returned: 200 * time.Millisecond},
		{name: "reply after the response limit", hold: limit + time.Second, returned: limit},
		{name: "reply never sent", hold: -1, returned: limit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				defer synctest.Sleep(time.Minute)
				ex := newFuturesWebsocketTestExchange(t)
				require.Equal(t, limit, ex.WebsocketResponseMaxLimit, "the test config must set the default response limit")
				venue, symbol := &futuresLateReplyVenue{hold: tc.hold}, "BTC_USDT"
				if tc.refused {
					symbol = "BTC_USD"
					venue.delays = map[string]time.Duration{symbol: tc.hold}
				}
				conn := dialFuturesTestVenue(t, ex, venue.handle)
				require.NoError(t, conn.SendJSONMessage(t.Context(), request.Unset, &WebsocketFuturesRequest{Method: "sub.ticker", Param: &WebsocketFuturesChannelParams{Symbol: symbol}}),
					"SendJSONMessage must not error")
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				switch {
				case tc.contextEnds < 0:
					cancel()
				case tc.contextEnds > 0:
					time.AfterFunc(tc.contextEnds, cancel)
				}
				start := time.Now()
				assert.Equal(t, tc.received, awaitLateFuturesReply(ctx, conn), "awaitLateFuturesReply should report whether the late reply came")
				assert.Equal(t, tc.returned, time.Since(start), "the wait should end at the reply or at the response limit")
			})
		})
	}

	t.Run("a wait already registered", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			defer synctest.Sleep(time.Minute)
			ex := newFuturesWebsocketTestExchange(t)
			conn := dialFuturesTestVenue(t, ex, new(futuresLateReplyVenue).handle)
			_, err := conn.MatchReturnResponses(t.Context(), futuresWebsocketReplySignature, 1)
			require.NoError(t, err, "MatchReturnResponses must not error")
			start := time.Now()
			assert.False(t, awaitLateFuturesReply(t.Context(), conn), "a wait the connection refuses should report no reply")
			assert.Zero(t, time.Since(start), "a refused wait should return at once")
		})
	})
}

func TestResyncFuturesReplies(t *testing.T) {
	t.Parallel()
	const (
		owed    = `{"channel":"rs.sub.ticker","data":"success","ts":1792842495741}`
		refusal = `{"channel":"rs.error","data":"Contract [gct-resync-1] not exists","ts":1792842495741}`
	)
	errSendFailed := errors.New("websocket connection: cannot send message")
	marker := []*WebsocketFuturesRequest{{Method: "sub.ticker", Param: &WebsocketFuturesChannelParams{Symbol: "gct-resync-1"}}}
	for _, tc := range []struct {
		name    string
		replies []string
		sendErr error
		err     error
		// owedAfter is how many replies the connection owes afterwards, from the two it owed before
		owedAfter int
		markers   []*WebsocketFuturesRequest
	}{
		{name: "marker answered after the replies owed", replies: []string{owed, owed, refusal}, markers: marker},
		{name: "marker unanswered after the replies owed", replies: []string{owed, owed}, err: errFuturesWebsocketOutOfStep, owedAfter: 3, markers: marker},
		{name: "no replies", err: errFuturesWebsocketOutOfStep, owedAfter: 3, markers: marker},
		{name: "marker's wait ended", sendErr: websocket.ErrSignatureTimeout, err: websocket.ErrSignatureTimeout, owedAfter: 3},
		{name: "marker not sent", sendErr: errSendFailed, err: errSendFailed, owedAfter: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newFuturesWebsocketTestExchange(t)
			conn := &futuresReplyConnection{err: tc.sendErr}
			for _, r := range tc.replies {
				conn.markerReplies = append(conn.markerReplies, []byte(r))
			}
			state := ex.futuresConnectionState(conn)
			state.repliesOwed = 2
			err := ex.resyncFuturesReplies(t.Context(), conn, state)
			if tc.err != nil {
				require.ErrorIs(t, err, tc.err, "resyncFuturesReplies must return why the connection is still out of step")
				assert.ErrorIs(t, err, errFuturesWebsocketOutOfStep, "the connection should be reported out of step")
			} else {
				require.NoError(t, err, "resyncFuturesReplies must not error")
			}
			assert.Equal(t, tc.owedAfter, state.repliesOwed, "the connection should owe the replies still to come, and the marker's when it was sent and went unanswered")
			assert.Equal(t, []int{3}, conn.expected, "the marker's wait should expect the replies owed and its own")
			assert.Equal(t, tc.markers, conn.markers, "the marker should be a subscription to a symbol no contract has")
		})
	}

	t.Run("an earlier marker's refusal does not answer a later marker", func(t *testing.T) {
		t.Parallel()
		ex := newFuturesWebsocketTestExchange(t)
		conn := &futuresReplyConnection{markerReplies: [][]byte{[]byte(refusal)}}
		state := ex.futuresConnectionState(conn)
		require.NoError(t, ex.resyncFuturesReplies(t.Context(), conn, state), "resyncFuturesReplies must not error when its marker is answered")
		assert.ErrorIs(t, ex.resyncFuturesReplies(t.Context(), conn, state), errFuturesWebsocketOutOfStep, "a later marker should not be answered by an earlier one's refusal")
		exp := []*WebsocketFuturesRequest{marker[0], {Method: "sub.ticker", Param: &WebsocketFuturesChannelParams{Symbol: "gct-resync-2"}}}
		assert.Equal(t, exp, conn.markers, "each marker should be numbered afresh")
		assert.Equal(t, 1, state.repliesOwed, "the later marker, unanswered, should be owed")
	})
}

// Replies the wait of marker 12 can read. Its symbol starts with marker 1's and differs from marker 11's only in its last
// digit, so the refusals of those markers tell a match of the whole marker from a partial one
const (
	futuresMarkerRefusal           = `{"channel":"rs.error","data":"Contract [gct-resync-12] not exists","ts":1792842495741}`
	futuresEarlierMarkerRefusal    = `{"channel":"rs.error","data":"Contract [gct-resync-1] not exists","ts":1792842495741}`
	futuresPreviousMarkerRefusal   = `{"channel":"rs.error","data":"Contract [gct-resync-11] not exists","ts":1792842495741}`
	futuresContractRefusal         = `{"channel":"rs.error","data":"Contract [BTC_USD] not exists","ts":1792842495741}`
	futuresMethodRefusal           = `{"channel":"rs.error","data":"Not support method","ts":1792842495741}`
	futuresSubscribeAcknowledged   = `{"channel":"rs.sub.ticker","data":"success","ts":1792842495741}`
	futuresUnsubscribeAcknowledged = `{"channel":"rs.unsub.ticker","data":"success","ts":1792842495741}`
)

func TestFuturesResyncMarkerIsFinal(t *testing.T) {
	t.Parallel()
	marker := futuresResyncMarker(futuresResyncMarkerPrefix + "12")
	for _, tc := range []struct {
		name  string
		reply string
		final bool
	}{
		{name: "the marker's refusal", reply: futuresMarkerRefusal, final: true},
		{name: "an earlier marker's refusal", reply: futuresEarlierMarkerRefusal},
		{name: "the previous marker's refusal", reply: futuresPreviousMarkerRefusal},
		{name: "a contract's refusal", reply: futuresContractRefusal},
		{name: "a subscription's acknowledgement", reply: futuresSubscribeAcknowledged},
		{name: "an unsubscription's acknowledgement", reply: futuresUnsubscribeAcknowledged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.final, marker.IsFinal([]byte(tc.reply)), "only a reply naming the marker should end its wait")
		})
	}
}

func TestFuturesResyncInspectorIsFinal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		reply           string
		final           bool
		reportedRefusal string
	}{
		{name: "the marker's refusal", reply: futuresMarkerRefusal, final: true},
		{name: "an earlier marker's refusal", reply: futuresEarlierMarkerRefusal},
		{name: "the previous marker's refusal", reply: futuresPreviousMarkerRefusal},
		{name: "a contract's refusal", reply: futuresContractRefusal, reportedRefusal: "Contract [BTC_USD] not exists"},
		{name: "a method's refusal", reply: futuresMethodRefusal, reportedRefusal: "Not support method"},
		{name: "a subscription's acknowledgement", reply: futuresSubscribeAcknowledged},
		{name: "an unsubscription's acknowledgement", reply: futuresUnsubscribeAcknowledged},
		{name: "a malformed reply", reply: `{"channel":`},
		{name: "a null reply", reply: `null`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var reported []error
			inspector := &futuresResyncInspector{
				marker: futuresResyncMarker(futuresResyncMarkerPrefix + "12"),
				report: func(err error) { reported = append(reported, err) },
			}
			assert.Equal(t, tc.final, inspector.IsFinal([]byte(tc.reply)), "only a reply naming the marker should end its wait")
			if tc.reportedRefusal == "" {
				assert.Empty(t, reported, "no refusal should be reported")
				return
			}
			require.Len(t, reported, 1, "the refusal must be reported once")
			assert.ErrorIs(t, reported[0], errFuturesWebsocketRejected, "the refusal should be reported as one")
			assert.ErrorContains(t, reported[0], tc.reportedRefusal, "the report should carry the venue's message")
		})
	}
}

func TestFuturesConnectionState(t *testing.T) {
	t.Parallel()
	ex := newFuturesWebsocketTestExchange(t)
	undialled, err := ex.Websocket.CreateTestConnection(futuresPublicConnection)
	require.NoError(t, err, "CreateTestConnection must not error")
	server, dialer := mockws.NewTestServer(t, mockws.CurryWsMockUpgrader(t, new(futuresLateReplyVenue).handle))
	closed, err := ex.Websocket.CreateTestConnection(futuresPublicConnection)
	require.NoError(t, err, "CreateTestConnection must not error")
	closed.SetURL("ws" + strings.TrimPrefix(server.URL, "http"))
	require.NoError(t, closed.Dial(t.Context(), dialer, http.Header{}, nil), "Dial must not error")
	require.NoError(t, closed.Shutdown(), "Shutdown must not error")
	open := dialFuturesTestVenue(t, ex, new(futuresLateReplyVenue).handle)
	for _, conn := range []websocket.Connection{undialled, closed, open} {
		ex.futuresConnectionState(conn).repliesOwed++
	}
	ex.futuresConnectionState(open).repliesOwed += 2
	assert.Equal(t, map[websocket.Connection]int{open: 3}, futuresRepliesOwed(ex),
		"a connection never dialled or shut down should be forgotten, and an open one kept, owing every reply recorded")
	state := ex.futuresConnectionState(open)
	assert.Same(t, state, ex.futuresConnectionState(open), "a connection should keep one request state, and so one request lock")
	ex.futuresConnectionState(closed).repliesOwed++
	assert.Zero(t, ex.futuresConnectionState(closed).repliesOwed, "a closed connection's replies should be forgotten when it is asked for again, as they can no longer arrive")
}

// unansweredFuturesConnection leaves every request unanswered, even after a wait for a late reply, answers each marker
// request with the venue's refusal of its symbol, and counts the markers
type unansweredFuturesConnection struct {
	websocket.Connection
	markers atomic.Int64
}

// IsConnected reports the connection as connected, so that its request state is kept
func (*unansweredFuturesConnection) IsConnected() bool { return true }

// SendMessageReturnResponse leaves the request unanswered
func (*unansweredFuturesConnection) SendMessageReturnResponse(context.Context, request.EndpointLimit, any, any) ([]byte, error) {
	return nil, websocket.ErrSignatureTimeout
}

// MatchReturnResponses ends the wait for a late reply at once without one
func (*unansweredFuturesConnection) MatchReturnResponses(context.Context, any, int) (<-chan websocket.MatchedResponse, error) {
	matched := make(chan websocket.MatchedResponse, 1)
	matched <- websocket.MatchedResponse{Err: websocket.ErrSignatureTimeout}
	return matched, nil
}

// SendMessageReturnResponsesWithInspector counts a marker request and answers it with its refusal
func (c *unansweredFuturesConnection) SendMessageReturnResponsesWithInspector(_ context.Context, _ request.EndpointLimit, _, payload any, _ int, _ websocket.Inspector) ([][]byte, error) {
	req, ok := payload.(*WebsocketFuturesRequest)
	if !ok {
		return nil, common.ErrTypeAssertFailure
	}
	params, ok := req.Param.(*WebsocketFuturesChannelParams)
	if !ok {
		return nil, common.ErrTypeAssertFailure
	}
	c.markers.Add(1)
	return [][]byte{[]byte(`{"channel":"rs.error","data":"Contract [` + params.Symbol + `] not exists"}`)}, nil
}

// futuresRepliesOwed returns each futures connection's count of the replies it may still owe, where that isn't zero
func futuresRepliesOwed(ex *Exchange) map[websocket.Connection]int {
	ex.futuresConnectionsMu.Lock()
	states := maps.Clone(ex.futuresConnections)
	ex.futuresConnectionsMu.Unlock()
	owed := make(map[websocket.Connection]int)
	for conn, state := range states {
		state.mu.Lock()
		if state.repliesOwed != 0 {
			owed[conn] = state.repliesOwed
		}
		state.mu.Unlock()
	}
	return owed
}

// futuresRequestStates returns the request state an exchange holds for each futures connection
func futuresRequestStates(ex *Exchange) map[websocket.Connection]*futuresConnection {
	ex.futuresConnectionsMu.Lock()
	defer ex.futuresConnectionsMu.Unlock()
	return maps.Clone(ex.futuresConnections)
}

// nilConnectionStateHolders returns the setups the nil connection rows run on, each giving the connection whose request
// state the exchange already holds, or nil for none
func nilConnectionStateHolders() map[string]func(*testing.T, *Exchange) websocket.Connection {
	return map[string]func(*testing.T, *Exchange) websocket.Connection{
		"no state held":                   func(*testing.T, *Exchange) websocket.Connection { return nil },
		"another connection's state held": func(*testing.T, *Exchange) websocket.Connection { return new(futuresReplyConnection) },
		"a disconnected connection's state held": func(t *testing.T, ex *Exchange) websocket.Connection {
			t.Helper()
			conn, err := ex.Websocket.CreateTestConnection(futuresPublicConnection)
			require.NoError(t, err, "CreateTestConnection must not error")
			return conn
		},
		"the connected public connection's state held": func(t *testing.T, ex *Exchange) websocket.Connection {
			t.Helper()
			require.NoError(t, connectFuturesVenue(t, ex, new(futuresVenue), subscription.List{{Enabled: true, Asset: asset.Futures, Channel: subscription.TickerChannel}}),
				"connectFuturesVenue must not error")
			conn, err := ex.Websocket.GetConnection(futuresPublicConnection)
			require.NoError(t, err, "GetConnection must not error")
			return conn
		},
	}
}

func TestFuturesWebsocketRequestRateLimited(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		ctx  func(context.Context) (context.Context, context.CancelFunc)
		err  error
		// returned is when the request returns, on the test's fake clock
		returned time.Duration
	}{
		{
			name: "cancelled while rate limited",
			ctx: func(ctx context.Context) (context.Context, context.CancelFunc) {
				ctx, cancel := context.WithCancel(ctx)
				time.AfterFunc(50*time.Millisecond, cancel)
				return ctx, cancel
			},
			err:      context.Canceled,
			returned: 50 * time.Millisecond,
		},
		{
			name: "deadline before its turn",
			ctx: func(ctx context.Context) (context.Context, context.CancelFunc) {
				return context.WithTimeout(ctx, 50*time.Millisecond)
			},
			err: context.DeadlineExceeded,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				defer synctest.Sleep(time.Minute)
				ex := newFuturesWebsocketTestExchange(t)
				venue := &futuresLateReplyVenue{}
				conn := dialFuturesTestVenue(t, ex, venue.handle)
				// The first request takes the connection's rate limit token, so the next waits about 100 ms for its turn
				require.NoError(t, ex.futuresWebsocketRequest(t.Context(), conn, &WebsocketFuturesRequest{Method: "sub.ticker", Param: &WebsocketFuturesChannelParams{Symbol: "BTC_USDT"}}),
					"futuresWebsocketRequest must not error")
				ctx, cancel := tc.ctx(t.Context())
				defer cancel()
				start := time.Now()
				err := ex.futuresWebsocketRequest(ctx, conn, &WebsocketFuturesRequest{Method: "sub.ticker", Param: &WebsocketFuturesChannelParams{Symbol: "BTC_USD"}})
				require.ErrorIs(t, err, tc.err, "a request whose context ends before its turn must return why")
				assert.Equal(t, tc.returned, time.Since(start), "a request which was never sent should not wait for a reply")
				assert.Equal(t, []string{"BTC_USDT"}, venue.sent(), "a request whose context ends before its turn should not be sent")
				assert.Empty(t, futuresRepliesOwed(ex), "a request which was never sent should leave no reply owed")
			})
		})
	}
}

func TestWebsocketFuturesLogin(t *testing.T) {
	t.Parallel()
	ex := newFuturesWebsocketTestExchange(t)
	ex.API.AuthenticatedWebsocketSupport = true
	conn := &futuresReplyConnection{reply: []byte(`{"channel":"rs.login","data":"success","ts":"1587442022003"}`)}
	require.ErrorIs(t, ex.websocketFuturesLogin(t.Context(), conn), exchange.ErrCredentialsAreEmpty, "a login without credentials must be refused before it is sent")
	require.Empty(t, conn.sent, "a login without credentials must not be sent")

	ex.SetCredentials(&accounts.Credentials{Key: "test-key", Secret: "test-secret"})
	for range 2 {
		require.NoError(t, ex.websocketFuturesLogin(t.Context(), conn), "websocketFuturesLogin must not error")
	}
	require.Len(t, conn.sent, 1, "a connection must be logged in once")
	params, ok := conn.sent[0].Param.(*WebsocketFuturesLoginParams)
	require.True(t, ok, "the login parameters must be sent")
	mac, err := crypto.GetHMAC(crypto.HashSHA256, []byte("test-key"+params.RequestTime), []byte("test-secret"))
	require.NoError(t, err, "GetHMAC must not error")
	exp := &WebsocketFuturesRequest{
		Method: futuresMethodLogin,
		Param:  &WebsocketFuturesLoginParams{APIKey: "test-key", RequestTime: params.RequestTime, Signature: hex.EncodeToString(mac)},
	}
	assert.Equal(t, exp, conn.sent[0], "the login should be signed over the key and the request time")

	refused := &futuresReplyConnection{reply: []byte(`{"channel":"rs.error","data":"Apikey doesn't exist!","ts":1792842495741}`)}
	require.ErrorIs(t, ex.websocketFuturesLogin(t.Context(), refused), errFuturesWebsocketRejected, "a refused login must be returned")
	require.ErrorIs(t, ex.websocketFuturesLogin(t.Context(), refused), errFuturesWebsocketRejected, "a refused login must be tried again")
	assert.Len(t, refused.sent, 2, "a refused login should not be remembered")

	t.Run("stamps and signs each login with the time it is attempted", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ex := newFuturesWebsocketTestExchange(t)
			ex.API.AuthenticatedWebsocketSupport = true
			// The credentials travel only in the login's context, so a login reading them without it is refused
			ctx := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "test-key", Secret: "test-secret"})
			refused := &futuresReplyConnection{reply: []byte(`{"channel":"rs.error","data":"Apikey doesn't exist!","ts":1792842495741}`)}
			accepted := &futuresReplyConnection{reply: []byte(`{"channel":"rs.login","data":"success","ts":"1587442022003"}`)}
			reconnected := &futuresReplyConnection{reply: []byte(`{"channel":"rs.login","data":"success","ts":"1587442023004"}`)}
			// A millisecond over a second apart, so a reused time, or one cut to hundredths, tenths or whole seconds, differs
			for i, login := range []struct {
				conn *futuresReplyConnection
				err  error
			}{{refused, errFuturesWebsocketRejected}, {refused, errFuturesWebsocketRejected}, {accepted, nil}, {reconnected, nil}} {
				requestTime := strconv.FormatInt(time.Now().UnixMilli(), 10)
				require.ErrorIsf(t, ex.websocketFuturesLogin(ctx, login.conn), login.err, "login %d must be answered as the venue answers it", i+1)
				require.NotEmptyf(t, login.conn.sent, "login %d must be sent", i+1)
				// Marshalled as the connection marshals it, so a time sent as a number, quoted twice or under another key differs
				payload, err := json.Marshal(login.conn.sent[len(login.conn.sent)-1])
				require.NoErrorf(t, err, "login %d must marshal", i+1)
				var sent map[string]any
				require.NoErrorf(t, json.Unmarshal(payload, &sent), "login %d must decode", i+1)
				mac, err := crypto.GetHMAC(crypto.HashSHA256, []byte("test-key"+requestTime), []byte("test-secret"))
				require.NoError(t, err, "GetHMAC must not error")
				exp := map[string]any{
					"method": futuresMethodLogin,
					"param":  map[string]any{"apiKey": "test-key", "reqTime": requestTime, "signature": hex.EncodeToString(mac)},
				}
				assert.Equalf(t, exp, sent, "login %d should be sent whole, stamped and signed with the time it is attempted, in milliseconds", i+1)
				time.Sleep(time.Second + time.Millisecond)
			}
		})
	})
}

func TestFuturesChannelRequest(t *testing.T) {
	t.Parallel()
	pair := currency.Pairs{currency.NewBTCUSDT()}
	for _, tc := range []struct {
		name   string
		sub    *subscription.Subscription
		method string
		params WebsocketFuturesChannelParams
		// wire is the parameters as the venue is sent them
		wire string
	}{
		{"ticker", &subscription.Subscription{Channel: subscription.TickerChannel, Pairs: pair}, "ticker", WebsocketFuturesChannelParams{Symbol: "BTC_USDT"}, `{"symbol":"BTC_USDT"}`},
		// The protobuf pushes merge a period's trades into one unless the subscription turns merging off
		{"trades", &subscription.Subscription{Channel: subscription.AllTradesChannel, Pairs: pair}, "deal", WebsocketFuturesChannelParams{Symbol: "BTC_USDT", Reduce: new(false)}, `{"symbol":"BTC_USDT","reduce":false}`},
		{"orderbook", &subscription.Subscription{Channel: subscription.OrderbookChannel, Pairs: pair}, "depth.full", WebsocketFuturesChannelParams{Symbol: "BTC_USDT", Limit: 20}, `{"symbol":"BTC_USDT","limit":20}`},
		{"orderbook of 1 level", &subscription.Subscription{Channel: subscription.OrderbookChannel, Pairs: pair, Levels: 1}, "depth.full", WebsocketFuturesChannelParams{Symbol: "BTC_USDT", Limit: 1}, `{"symbol":"BTC_USDT","limit":1}`},
		{"orderbook of 5 levels", &subscription.Subscription{Channel: subscription.OrderbookChannel, Pairs: pair, Levels: 5}, "depth.full", WebsocketFuturesChannelParams{Symbol: "BTC_USDT", Limit: 5}, `{"symbol":"BTC_USDT","limit":5}`},
		{"candles", &subscription.Subscription{Channel: subscription.CandlesChannel, Pairs: pair, Interval: kline.FourHour}, "kline", WebsocketFuturesChannelParams{Symbol: "BTC_USDT", Interval: "Hour4"}, `{"symbol":"BTC_USDT","interval":"Hour4"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			method, params, err := futuresChannelRequest(tc.sub)
			require.NoErrorf(t, err, "futuresChannelRequest must not error for %s", tc.sub.Channel)
			assert.Equalf(t, tc.method, method, "%s should be the venue's %s channel", tc.sub.Channel, tc.method)
			assert.Equalf(t, tc.params, *params, "%s should carry its parameters", tc.sub.Channel)
			wire, err := json.Marshal(params)
			require.NoError(t, err, "the parameters must encode")
			assert.JSONEqf(t, tc.wire, string(wire), "%s should be sent the venue its parameters", tc.sub.Channel)
		})
	}
	_, _, err := futuresChannelRequest(&subscription.Subscription{Channel: subscription.TickerChannel})
	assert.ErrorIs(t, err, subscription.ErrNotSinglePair, "a ticker subscription without one pair should be refused")
	_, _, err = futuresChannelRequest(&subscription.Subscription{Channel: subscription.MyOrdersChannel, Pairs: pair})
	assert.ErrorIs(t, err, subscription.ErrNotSupported, "a channel with no public futures stream should be refused")
	_, _, err = futuresChannelRequest(&subscription.Subscription{Channel: subscription.CandlesChannel, Pairs: pair, Interval: kline.TenMin})
	assert.ErrorIs(t, err, kline.ErrUnsupportedInterval, "a candle interval the venue lacks should be refused")
}

func TestFuturesQualifiedChannel(t *testing.T) {
	t.Parallel()
	pair := currency.NewBTCUSDT()
	for _, tc := range []struct {
		sub *subscription.Subscription
		exp string
	}{
		{&subscription.Subscription{Channel: subscription.TickerChannel}, "ticker@BTC_USDT"},
		{&subscription.Subscription{Channel: subscription.OrderbookChannel, Levels: 1}, "depth.full@BTC_USDT@1"},
		{&subscription.Subscription{Channel: subscription.OrderbookChannel, Levels: 5}, "depth.full@BTC_USDT@5"},
		{&subscription.Subscription{Channel: subscription.CandlesChannel, Interval: kline.FourHour}, "kline@BTC_USDT@Hour4"},
		{&subscription.Subscription{Channel: subscription.MyOrdersChannel}, "personal.order"},
	} {
		t.Run(tc.exp, func(t *testing.T) {
			t.Parallel()
			qualified, err := futuresQualifiedChannel(tc.sub, pair)
			require.NoErrorf(t, err, "futuresQualifiedChannel must not error for %s", tc.sub.Channel)
			assert.Equalf(t, tc.exp, qualified, "%s should be qualified as the venue names it", tc.sub.Channel)
		})
	}
	for _, tc := range []struct {
		name string
		sub  *subscription.Subscription
		err  error
	}{
		{"10 minute candles", &subscription.Subscription{Channel: subscription.CandlesChannel, Interval: kline.TenMin}, kline.ErrUnsupportedInterval},
		{"my wallet", &subscription.Subscription{Channel: subscription.MyWalletChannel}, subscription.ErrNotSupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			qualified, err := futuresQualifiedChannel(tc.sub, pair)
			assert.ErrorIsf(t, err, tc.err, "futuresQualifiedChannel should return why the venue does not serve %s", tc.sub.Channel)
			assert.Emptyf(t, qualified, "futuresQualifiedChannel should qualify no channel for %s", tc.sub.Channel)
		})
	}
}

func TestIsFuturesPairChannel(t *testing.T) {
	t.Parallel()
	for channel, perPair := range map[string]bool{
		subscription.TickerChannel:    true,
		subscription.OrderbookChannel: true,
		subscription.AllTradesChannel: true,
		subscription.CandlesChannel:   true,
		subscription.MyOrdersChannel:  false,
		subscription.MyTradesChannel:  false,
		subscription.MyAccountChannel: false,
		FuturesPositionsChannel:       false,
	} {
		for _, tc := range []struct {
			name          string
			authenticated bool
			pairs         currency.Pairs
		}{
			{name: " without the authenticated flag"},
			{name: " with the authenticated flag", authenticated: true},
			{name: " for a contract", pairs: currency.Pairs{futuresTradablePair}},
			{name: " for two contracts", pairs: currency.Pairs{futuresTradablePair, futuresInversePair}},
		} {
			t.Run(channel+tc.name, func(t *testing.T) {
				t.Parallel()
				s := &subscription.Subscription{Asset: asset.Futures, Channel: channel, Authenticated: tc.authenticated, Pairs: tc.pairs}
				assert.Equalf(t, perPair, isFuturesPairChannel(s), "isFuturesPairChannel should report whether %s is subscribed per contract", channel)
			})
		}
	}
}

func TestFuturesSubscriptionTemplate(t *testing.T) {
	t.Parallel()
	tmpl, err := newFuturesWebsocketTestExchange(t).futuresSubscriptionTemplate()
	require.NoError(t, err, "futuresSubscriptionTemplate must not error")
	for _, tc := range []struct {
		name  string
		sub   *subscription.Subscription
		pairs currency.Pairs
		exp   string
	}{
		{
			name:  "a public channel once per contract in the order given, named as the venue names it",
			sub:   &subscription.Subscription{Asset: asset.Futures, Channel: subscription.AllTradesChannel},
			pairs: currency.Pairs{currency.NewPairWithDelimiter("btc", "usdt", currency.DashDelimiter), futuresInversePair},
			exp:   "deal@BTC_USDT<pair>deal@BTC_USD<pair><asset>",
		},
		{
			name:  "a public channel with its depth",
			sub:   &subscription.Subscription{Asset: asset.Futures, Channel: subscription.OrderbookChannel, Levels: 20},
			pairs: currency.Pairs{futuresTradablePair},
			exp:   "depth.full@BTC_USDT@20<pair><asset>",
		},
		{
			name:  "a public channel with a depth other than the default",
			sub:   &subscription.Subscription{Asset: asset.Futures, Channel: subscription.OrderbookChannel, Levels: 5},
			pairs: currency.Pairs{futuresTradablePair},
			exp:   "depth.full@BTC_USDT@5<pair><asset>",
		},
		{
			name:  "a public channel without a depth, at the default",
			sub:   &subscription.Subscription{Asset: asset.Futures, Channel: subscription.OrderbookChannel},
			pairs: currency.Pairs{futuresTradablePair},
			exp:   "depth.full@BTC_USDT@20<pair><asset>",
		},
		{
			name:  "a public channel with its interval",
			sub:   &subscription.Subscription{Asset: asset.Futures, Channel: subscription.CandlesChannel, Interval: kline.OneHour},
			pairs: currency.Pairs{futuresTradablePair},
			exp:   "kline@BTC_USDT@Min60<pair><asset>",
		},
		{
			name:  "a private channel once without its contract",
			sub:   &subscription.Subscription{Asset: asset.Futures, Channel: subscription.MyOrdersChannel},
			pairs: currency.Pairs{futuresTradablePair},
			exp:   "personal.order<asset>",
		},
		{
			name:  "a private channel once, whatever its contracts",
			sub:   &subscription.Subscription{Asset: asset.Futures, Channel: subscription.MyAccountChannel},
			pairs: currency.Pairs{futuresTradablePair, futuresInversePair},
			exp:   "personal.asset<asset>",
		},
		{
			name:  "a private channel with the authenticated flag once, whatever its contracts",
			sub:   &subscription.Subscription{Asset: asset.Futures, Channel: subscription.MyOrdersChannel, Authenticated: true},
			pairs: currency.Pairs{futuresTradablePair, futuresInversePair},
			exp:   "personal.order<asset>",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var out strings.Builder
			require.NoError(t, tmpl.Execute(&out, map[string]any{
				"S": tc.sub, "AssetPairs": map[asset.Item]currency.Pairs{asset.Futures: tc.pairs}, "PairSeparator": "<pair>", "AssetSeparator": "<asset>",
			}), "Execute must not error")
			assert.Equal(t, tc.exp, strings.TrimSpace(out.String()), "the template should write each record and the separators the expansion splits them on")
		})
	}
}

func TestGenerateFuturesSubscriptions(t *testing.T) { //nolint:tparallel // Other tests running beside it could run out its connections' reply limits, so only its cases run in parallel
	ex := newFuturesWebsocketTestExchange(t)
	ex.Features.Subscriptions = defaultSubscriptions.Clone()

	public, err := ex.generateFuturesPublicSubscriptions(t.Context())
	require.NoError(t, err, "generateFuturesPublicSubscriptions must not error")
	got := make([]string, 0, len(public))
	for _, s := range public {
		require.Equalf(t, asset.Futures, s.Asset, "%s must be a futures subscription", s.QualifiedChannel)
		require.Lenf(t, s.Pairs, 1, "%s must carry its pair", s.QualifiedChannel)
		got = append(got, s.QualifiedChannel)
	}
	assert.ElementsMatch(t, []string{
		"ticker@BTC_USDT", "ticker@BTC_USD",
		"depth.full@BTC_USDT@20", "depth.full@BTC_USD@20",
		"deal@BTC_USDT", "deal@BTC_USD",
		"kline@BTC_USDT@Min15", "kline@BTC_USD@Min15",
	}, got, "every public channel should be subscribed for each contract")

	private, err := ex.generateFuturesPrivateSubscriptions(t.Context())
	require.NoError(t, err, "generateFuturesPrivateSubscriptions must not error")
	assert.Empty(t, private, "no private channel should be subscribed without the authenticated websocket")

	ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
	private, err = ex.generateFuturesPrivateSubscriptions(t.Context())
	require.NoError(t, err, "generateFuturesPrivateSubscriptions must not error")
	got = got[:0]
	for _, s := range private {
		got = append(got, s.QualifiedChannel)
	}
	assert.ElementsMatch(t, []string{"personal.order", "personal.order.deal", "personal.asset", "personal.position"}, got,
		"every private channel should be subscribed once")

	spot, err := ex.generatePublicSubscriptions(t.Context())
	require.NoError(t, err, "generatePublicSubscriptions must not error")
	for _, s := range spot {
		assert.Equalf(t, asset.Spot, s.Asset, "the spot connection should not carry %s", s.QualifiedChannel)
	}

	t.Run("private channels kept once a spot listen key is refused", func(t *testing.T) {
		t.Parallel()
		handler, listenKeyRequests := countRequests(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.URL.Path != "/api/v3/userDataStream" {
				t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			}
			// MEXC documents SPOT_ACCOUNT_READ as required for a listen key, which a key made for futures alone lacks
			http.Error(w, `{"code":700007,"msg":"No permission to access the endpoint"}`, http.StatusForbidden)
		})
		refusing := newPrivateTestExchange(t, handler)
		var contracts []*FuturesContractResponse
		require.NoError(t, json.Unmarshal([]byte(futuresContractsReply), &contracts), "the contracts must decode")
		refusing.storeFuturesContracts(contracts)
		refusing.Features.Subscriptions = defaultSubscriptions.Clone()
		refusing.API.AuthenticatedWebsocketSupport = true
		refusing.Websocket.SetCanUseAuthenticatedEndpoints(true)
		spotPrivate, err := refusing.generatePrivateSubscriptions(t.Context())
		require.NoError(t, err, "generatePrivateSubscriptions must not error")
		require.NotEmpty(t, spotPrivate, "the private spot channels must be generated before a listen key is refused")

		// Each private dial asks for a key, around the public dials, and no private connection is dialled without one
		require.NoError(t, refusing.WebsocketConnect(t.Context(), &listenKeyTestConn{url: "wss://public"}), "WebsocketConnect must not error")
		require.ErrorIs(t, refusing.wsConnectPrivate(t.Context(), &failingDialConn{url: "wss://private"}), errNoListenKey, "wsConnectPrivate must return the refusal before dialling")
		require.NoError(t, refusing.WebsocketConnect(t.Context(), &listenKeyTestConn{url: "wss://public"}), "WebsocketConnect must not error")
		privateConn := &listenKeyTestConn{url: "wss://private"}
		require.ErrorIs(t, refusing.wsConnectPrivate(t.Context(), privateConn), errNoListenKey, "wsConnectPrivate must not dial without a listen key")
		assert.Zero(t, privateConn.dials.Load(), "the private connection should not be dialled")
		assert.EqualValues(t, 2, listenKeyRequests.Load(), "each private dial should ask for a listen key")
		left, err := refusing.generatePrivateSubscriptions(t.Context())
		require.NoError(t, err, "generatePrivateSubscriptions must not error")
		require.Len(t, left, len(spotPrivate), "the private spot channels must be generated for the next connect")
		for i := range left {
			assert.Equal(t, spotPrivate[i].QualifiedChannel, left[i].QualifiedChannel, "the private spot channels should be generated for the next connect")
		}

		futuresPrivate, err := refusing.generateFuturesPrivateSubscriptions(t.Context())
		require.NoError(t, err, "generateFuturesPrivateSubscriptions must not error")
		channels := make([]string, 0, len(futuresPrivate))
		for _, s := range futuresPrivate {
			channels = append(channels, s.QualifiedChannel)
		}
		assert.ElementsMatch(t, []string{"personal.order", "personal.order.deal", "personal.asset", "personal.position"}, channels,
			"the private futures channels, which log in with the API key, should be kept")
		venue := new(futuresVenue)
		futuresConn := dialFuturesTestVenue(t, refusing, venue.handle)
		require.NoError(t, refusing.websocketFuturesSubscribePrivate(t.Context(), futuresConn, futuresPrivate), "websocketFuturesSubscribePrivate must not error")
		assert.Equal(t, []string{futuresMethodLogin}, venue.methods(), "the private futures connection should log in")
	})

	t.Run("private channels kept once a spot listen key request fails", func(t *testing.T) {
		t.Parallel()
		for _, failure := range []string{"timed out", "connection dropped", "malformed reply"} {
			t.Run(failure, func(t *testing.T) {
				t.Parallel()
				failing := newPrivateTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
					if r.Method != http.MethodPost || r.URL.Path != "/api/v3/userDataStream" {
						t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					}
					switch failure {
					case "timed out":
						holdUntilClientGivesUp(t, w, r)
					case "connection dropped":
						hijacker, ok := w.(http.Hijacker)
						if !assert.True(t, ok, "the test server should let a handler take its connection") {
							return
						}
						if conn, _, err := hijacker.Hijack(); assert.NoError(t, err, "Hijack should not error") {
							_ = conn.Close()
						}
					case "malformed reply":
						_, _ = w.Write([]byte("<html>"))
					}
				})
				if failure == "timed out" {
					require.NoError(t, failing.Requester.SetHTTPClientTimeout(50*time.Millisecond), "SetHTTPClientTimeout must not error")
				}
				var contracts []*FuturesContractResponse
				require.NoError(t, json.Unmarshal([]byte(futuresContractsReply), &contracts), "the contracts must decode")
				failing.storeFuturesContracts(contracts)
				failing.Features.Subscriptions = defaultSubscriptions.Clone()
				failing.API.AuthenticatedWebsocketSupport = true
				failing.Websocket.SetCanUseAuthenticatedEndpoints(true)
				privateConn := &listenKeyTestConn{url: "wss://private"}
				require.ErrorIs(t, failing.wsConnectPrivate(t.Context(), privateConn), errNoListenKey, "wsConnectPrivate must not dial without a listen key")
				assert.Zero(t, privateConn.dials.Load(), "the private connection should not be dialled")
				left, err := failing.generatePrivateSubscriptions(t.Context())
				require.NoError(t, err, "generatePrivateSubscriptions must not error")
				assert.Len(t, left, 3, "the private spot channels should be generated for the next connect, which asks for a listen key again")
				futuresPrivate, err := failing.generateFuturesPrivateSubscriptions(t.Context())
				require.NoError(t, err, "generateFuturesPrivateSubscriptions must not error")
				assert.Len(t, futuresPrivate, 4, "the private futures channels should be kept")
			})
		}
	})

	t.Run("private futures channels kept across flushes once a spot listen key is refused", func(t *testing.T) {
		t.Parallel()
		handler, listenKeyRequests := countRequests(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.URL.Path != "/api/v3/userDataStream" {
				t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			}
			http.Error(w, `{"code":700007,"msg":"No permission to access the endpoint"}`, http.StatusForbidden)
		})
		ex := newPrivateTestExchange(t, handler)
		var contracts []*FuturesContractResponse
		require.NoError(t, json.Unmarshal([]byte(futuresContractsReply), &contracts), "the contracts must decode")
		ex.storeFuturesContracts(contracts)
		// Credentials are checked, with REST authentication off, so the futures login rests on the websocket's own
		// authenticated support
		ex.SkipAuthCheck = false
		ex.API.AuthenticatedSupport = false
		ex.API.AuthenticatedWebsocketSupport = true
		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
		venue := &futuresVenue{beforeLogin: futuresAssetFrame}
		require.ErrorIs(t, connectFuturesVenue(t, ex, venue, subscription.List{
			{Enabled: true, Asset: asset.Futures, Channel: subscription.TickerChannel},
			{Enabled: true, Asset: asset.Futures, Channel: subscription.MyAccountChannel, Authenticated: true},
			{Enabled: true, Asset: asset.Futures, Channel: FuturesPositionsChannel, Authenticated: true},
			{Enabled: true, Asset: asset.Spot, Channel: subscription.MyAccountChannel, Authenticated: true},
		}), errNoListenKey, "the first connect must report the private spot channel it couldn't subscribe")
		_, ok := relayed(t, ex).(accounts.SubAccounts)
		require.True(t, ok, "the first connect's futures login must deliver an asset push")

		// A flush reconnects under the manager's lock, where the connection monitor can't redial first as it can between a
		// Shutdown and a Connect
		for range 2 {
			require.ErrorIs(t, ex.Websocket.FlushChannels(context.WithoutCancel(t.Context())), errNoListenKey,
				"each flush must ask for a listen key again and report the private spot channel it couldn't subscribe")
		}
		var logins int
		for _, m := range venue.methods() {
			if m == futuresMethodLogin {
				logins++
			}
		}
		assert.Equal(t, 3, logins, "the futures connection should log in at every connect")
		var private []string
		for _, s := range ex.Websocket.GetSubscriptions() {
			if s.Authenticated {
				private = append(private, s.Asset.String()+" "+s.QualifiedChannel)
			}
		}
		assert.ElementsMatch(t, []string{"futures personal.asset", "futures personal.position"}, private,
			"the private futures subscriptions should be kept, and the private spot one left out")
		assert.EqualValues(t, 3, listenKeyRequests.Load(), "each connect should ask for a listen key")
	})
}

func TestIsFuturesPrivateChannel(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		channel, qualified string
		private            bool
	}{
		{subscription.MyOrdersChannel, "personal.order", true},
		{subscription.MyTradesChannel, "personal.order.deal", true},
		{subscription.MyAccountChannel, "personal.asset", true},
		{FuturesPositionsChannel, "personal.position", true},
		{subscription.TickerChannel, "ticker@BTC_USDT", false},
		{subscription.OrderbookChannel, "depth.full@BTC_USDT@20", false},
		{subscription.AllTradesChannel, "deal@BTC_USDT", false},
		{subscription.CandlesChannel, "kline@BTC_USDT@Min15", false},
		// The private channels' prefix later in a public channel doesn't make it private
		{subscription.TickerChannel, "ticker@personal.order", false},
		{subscription.MyOrdersChannel, "", false},
	} {
		for _, row := range []struct {
			name          string
			authenticated bool
			pairs         currency.Pairs
		}{
			{name: " without the authenticated flag"},
			{name: " with the authenticated flag", authenticated: true},
			{name: " for a contract", pairs: currency.Pairs{futuresTradablePair}},
			{name: " for two contracts", authenticated: true, pairs: currency.Pairs{futuresTradablePair, futuresInversePair}},
		} {
			t.Run(cmp.Or(tc.qualified, "not yet qualified")+row.name, func(t *testing.T) {
				t.Parallel()
				s := &subscription.Subscription{Asset: asset.Futures, Channel: tc.channel, QualifiedChannel: tc.qualified, Authenticated: row.authenticated, Pairs: row.pairs}
				assert.Equalf(t, tc.private, isFuturesPrivateChannel(s), "isFuturesPrivateChannel should report whether %q is a private channel", tc.qualified)
			})
		}
	}
}

func TestGenerateFuturesPublicSubscriptions(t *testing.T) {
	t.Parallel()
	defaultTopics := []string{
		"ticker@BTC_USDT", "ticker@BTC_USD",
		"depth.full@BTC_USDT@20", "depth.full@BTC_USD@20",
		"deal@BTC_USDT", "deal@BTC_USD",
		"kline@BTC_USDT@Min15", "kline@BTC_USD@Min15",
	}
	tickers := []string{"ticker@BTC_USDT", "ticker@BTC_USD"}
	futuresTicker := &subscription.Subscription{Enabled: true, Asset: asset.Futures, Channel: subscription.TickerChannel}
	flaggedTicker := &subscription.Subscription{Enabled: true, Asset: asset.Futures, Channel: subscription.TickerChannel, Authenticated: true}
	for _, tc := range []struct {
		name                  string
		noPairsEnabled        bool
		withoutAuthentication bool
		subs                  subscription.List
		want                  []string
		wantErr               error
	}{
		{name: "the default subscriptions", subs: defaultSubscriptions, want: defaultTopics},
		{name: "the default subscriptions without authentication", withoutAuthentication: true, subs: defaultSubscriptions, want: defaultTopics},
		{
			name: "private channels left out without the authenticated flag",
			subs: subscription.List{
				{Enabled: true, Asset: asset.Futures, Channel: subscription.MyOrdersChannel},
				{Enabled: true, Asset: asset.Futures, Channel: subscription.MyTradesChannel},
				{Enabled: true, Asset: asset.Futures, Channel: subscription.MyAccountChannel},
				{Enabled: true, Asset: asset.Futures, Channel: FuturesPositionsChannel},
				futuresTicker,
			},
			want: tickers,
		},
		{
			name: "spot channels left out",
			subs: subscription.List{
				{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel, Interval: kline.HundredMilliseconds},
				{Enabled: true, Asset: asset.Spot, Channel: subscription.MyOrdersChannel, Authenticated: true},
				futuresTicker,
			},
			want: tickers,
		},
		{name: "a flagged public channel subscribed with authentication", subs: subscription.List{flaggedTicker}, want: tickers},
		{name: "a flagged public channel left out without authentication", withoutAuthentication: true, subs: subscription.List{flaggedTicker}, want: []string{}},
		{
			name:    "a channel the venue doesn't serve reported beside those expanded",
			subs:    subscription.List{{Enabled: true, Asset: asset.Futures, Channel: subscription.CandlesChannel, Interval: kline.TenMin}, futuresTicker},
			want:    tickers,
			wantErr: kline.ErrUnsupportedInterval,
		},
		{
			name:    "a flagged public channel kept beside a channel the venue doesn't serve",
			subs:    subscription.List{{Enabled: true, Asset: asset.Futures, Channel: subscription.CandlesChannel, Interval: kline.TenMin}, flaggedTicker},
			want:    tickers,
			wantErr: kline.ErrUnsupportedInterval,
		},
		{
			name: "candles of two intervals the venue serves kept beside one it doesn't",
			subs: subscription.List{
				{Enabled: true, Asset: asset.Futures, Channel: subscription.CandlesChannel, Interval: kline.TenMin},
				{Enabled: true, Asset: asset.Futures, Channel: subscription.CandlesChannel, Interval: kline.FifteenMin},
				{Enabled: true, Asset: asset.Futures, Channel: subscription.CandlesChannel, Interval: kline.OneHour},
			},
			want:    []string{"kline@BTC_USDT@Min15", "kline@BTC_USD@Min15", "kline@BTC_USDT@Min60", "kline@BTC_USD@Min60"},
			wantErr: kline.ErrUnsupportedInterval,
		},
		{
			name: "a private channel without the authenticated flag left out beside a channel the venue doesn't serve",
			subs: subscription.List{
				{Enabled: true, Asset: asset.Futures, Channel: subscription.CandlesChannel, Interval: kline.TenMin},
				futuresTicker,
				{Enabled: true, Asset: asset.Futures, Channel: subscription.MyOrdersChannel},
			},
			want:    tickers,
			wantErr: kline.ErrUnsupportedInterval,
		},
		{
			name: "books of two depths",
			subs: subscription.List{
				{Enabled: true, Asset: asset.Futures, Channel: subscription.OrderbookChannel, Levels: 5},
				{Enabled: true, Asset: asset.Futures, Channel: subscription.OrderbookChannel, Levels: 20},
			},
			want: []string{"depth.full@BTC_USDT@5", "depth.full@BTC_USD@5", "depth.full@BTC_USDT@20", "depth.full@BTC_USD@20"},
		},
		{
			name: "a flagged channel the venue doesn't serve left for the private connection to report",
			subs: subscription.List{{Enabled: true, Asset: asset.Futures, Channel: subscription.CandlesChannel, Interval: kline.TenMin, Authenticated: true}, futuresTicker},
			want: tickers,
		},
		{
			name: "a spot channel the venue doesn't serve left for the spot connection to report",
			subs: subscription.List{{Enabled: true, Asset: asset.Spot, Channel: subscription.AllTradesChannel, Interval: kline.TwentyMilliseconds}, futuresTicker},
			want: tickers,
		},
		{name: "no futures pair enabled", noPairsEnabled: true, subs: defaultSubscriptions, want: []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newFuturesWebsocketTestExchange(t)
			enabled := currency.Pairs{futuresTradablePair, futuresInversePair}
			if tc.noPairsEnabled {
				enabled = currency.Pairs{}
			}
			// A pair available but not enabled is subscribed if the generator takes the available pairs in place of the enabled ones
			available := append(slices.Clone(enabled), currency.NewPairWithDelimiter("ETH", "USDT", currency.UnderscoreDelimiter))
			require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Futures, available, false), "storing the available futures pairs must not error")
			require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Futures, enabled, true), "storing the enabled futures pairs must not error")
			ex.Websocket.SetCanUseAuthenticatedEndpoints(!tc.withoutAuthentication)
			ex.Features.Subscriptions = tc.subs.Clone()
			got, err := ex.generateFuturesPublicSubscriptions(t.Context())
			if tc.wantErr != nil {
				require.ErrorIs(t, err, websocket.ErrSubscriptionPartial, "the generator must report the subscription which can't be expanded")
				assert.ErrorIs(t, err, tc.wantErr, "the generator should say why the subscription can't be expanded")
			} else {
				require.NoError(t, err, "generateFuturesPublicSubscriptions must not error")
			}
			assert.ElementsMatch(t, tc.want, got.QualifiedChannels(), "the public futures connection should be given the public futures channels of each enabled contract")
		})
	}

	t.Run("each subscription keeps the depth or interval its channel is subscribed with", func(t *testing.T) {
		t.Parallel()
		ex := newFuturesWebsocketTestExchange(t)
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Futures, currency.Pairs{futuresTradablePair}, false), "storing the available futures pair must not error")
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Futures, currency.Pairs{futuresTradablePair}, true), "storing the enabled futures pair must not error")
		ex.Features.Subscriptions = subscription.List{
			{Enabled: true, Asset: asset.Futures, Channel: subscription.OrderbookChannel, Levels: 5},
			{Enabled: true, Asset: asset.Futures, Channel: subscription.CandlesChannel, Interval: kline.OneHour},
		}
		got, err := ex.generateFuturesPublicSubscriptions(t.Context())
		require.NoError(t, err, "generateFuturesPublicSubscriptions must not error")
		levels, intervals := make(map[string]int, len(got)), make(map[string]kline.Interval, len(got))
		for _, s := range got {
			levels[s.QualifiedChannel], intervals[s.QualifiedChannel] = s.Levels, s.Interval
		}
		assert.Equal(t, map[string]int{"depth.full@BTC_USDT@5": 5, "kline@BTC_USDT@Min60": 0}, levels, "the book should keep its depth, which its subscription request sends")
		assert.Equal(t, map[string]kline.Interval{"depth.full@BTC_USDT@5": 0, "kline@BTC_USDT@Min60": kline.OneHour}, intervals, "the candles should keep their interval, which their subscription request sends")
	})

	t.Run("each subscription keeps its authenticated flag", func(t *testing.T) {
		t.Parallel()
		ex := newFuturesWebsocketTestExchange(t)
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Futures, currency.Pairs{futuresTradablePair}, false), "storing the available futures pair must not error")
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Futures, currency.Pairs{futuresTradablePair}, true), "storing the enabled futures pair must not error")
		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
		ex.Features.Subscriptions = subscription.List{flaggedTicker.Clone(), {Enabled: true, Asset: asset.Futures, Channel: subscription.OrderbookChannel, Levels: 20}}
		got, err := ex.generateFuturesPublicSubscriptions(t.Context())
		require.NoError(t, err, "generateFuturesPublicSubscriptions must not error")
		flags := make(map[string]bool, len(got))
		for _, s := range got {
			flags[s.QualifiedChannel] = s.Authenticated
		}
		assert.Equal(t, map[string]bool{"ticker@BTC_USDT": true, "depth.full@BTC_USDT@20": false}, flags, "each subscription should keep the authenticated flag it is configured with")
	})
}

// futuresAccountRows returns n subscriptions to the futures account channel, each naming a contract of its own
func futuresAccountRows(n int) subscription.List {
	rows := make(subscription.List, 0, n)
	for i := range n {
		rows = append(rows, &subscription.Subscription{
			Enabled: true, Asset: asset.Futures, Channel: subscription.MyAccountChannel, Authenticated: true,
			Pairs: currency.Pairs{currency.NewPair(currency.NewCode("COIN"+strconv.Itoa(i)), currency.USDT)},
		})
	}
	return rows
}

func TestGenerateFuturesPrivateSubscriptions(t *testing.T) { //nolint:tparallel // Other tests running beside it could run out its connections' reply limits, so only its cases run in parallel
	// generated holds the fields the generator decides, which are compared rather than whole subscriptions with their
	// lock and state
	type generated struct {
		Channel, QualifiedChannel string
		Pairs                     currency.Pairs
		Levels                    int
		Interval                  kline.Interval
		Asset                     asset.Item
		Enabled, Authenticated    bool
		Params                    map[string]any
	}
	project := func(subs subscription.List) []generated {
		got := make([]generated, 0, len(subs))
		for _, s := range subs {
			got = append(got, generated{s.Channel, s.QualifiedChannel, s.Pairs, s.Levels, s.Interval, s.Asset, s.Enabled, s.Authenticated, s.Params})
		}
		return got
	}
	privateDefaults := slices.DeleteFunc(defaultSubscriptions.Clone(), func(s *subscription.Subscription) bool {
		return s.Asset != asset.Futures || !s.Authenticated
	})
	require.Len(t, privateDefaults, len(futuresPrivateChannels), "the defaults must hold each private futures channel once")
	orders := &subscription.Subscription{Enabled: true, Asset: asset.Futures, Channel: subscription.MyOrdersChannel, Authenticated: true}
	coin0 := currency.Pairs{currency.NewPair(currency.NewCode("COIN0"), currency.USDT)}
	// Written out rather than taken from futuresPrivateChannels, which the expected rows are expanded with
	venueTopics := map[string]string{
		subscription.MyOrdersChannel:  "personal.order",
		subscription.MyTradesChannel:  "personal.order.deal",
		subscription.MyAccountChannel: "personal.asset",
		FuturesPositionsChannel:       "personal.position",
	}
	for _, tc := range []struct {
		name     string
		subs     subscription.List
		wantErrs []error
		authOff  bool
		// want holds the subscriptions expected as configured rows, expanded as the generator expands them
		want subscription.List
	}{
		{name: "the defaults, which the migration adds, as configured", subs: privateDefaults, want: privateDefaults},
		{
			name: "an unflagged private channel while unauthenticated", authOff: true,
			subs: subscription.List{{Enabled: true, Asset: asset.Futures, Channel: subscription.MyOrdersChannel}},
		},
		{
			name: "31 rows once per channel, as first configured",
			subs: append(futuresAccountRows(30), orders),
			want: append(futuresAccountRows(1), orders),
		},
		{
			name: "31 rows once per channel, the 31st repeating one",
			subs: append(subscription.List{orders}, futuresAccountRows(30)...),
			want: append(subscription.List{orders}, futuresAccountRows(1)...),
		},
		{
			name: "the first row for each channel kept with its flag and params, its levels and interval left out",
			subs: subscription.List{
				{Enabled: true, Asset: asset.Futures, Channel: subscription.MyOrdersChannel, Levels: -1, Interval: kline.FifteenMin, Pairs: coinPairs(2), Params: map[string]any{"row": 1, "scope": "contract"}},
				{Enabled: true, Asset: asset.Futures, Channel: subscription.MyOrdersChannel, Authenticated: true, Pairs: coinPairs(1), Params: map[string]any{"row": 2, "scope": "contract", "book": "main"}},
				{Enabled: true, Asset: asset.Futures, Channel: subscription.MyOrdersChannel, Authenticated: true, Pairs: coinPairs(3)},
				{Enabled: true, Asset: asset.Futures, Channel: subscription.MyAccountChannel, Levels: 7, Interval: kline.Raw},
				{Enabled: true, Asset: asset.Futures, Channel: FuturesPositionsChannel, Levels: 5},
				{Enabled: true, Asset: asset.Futures, Channel: subscription.TickerChannel, Authenticated: true},
			},
			want: subscription.List{
				{Enabled: true, Asset: asset.Futures, Channel: subscription.MyOrdersChannel, Pairs: coinPairs(2), Params: map[string]any{"row": 1, "scope": "contract"}},
				{Enabled: true, Asset: asset.Futures, Channel: subscription.MyAccountChannel},
				{Enabled: true, Asset: asset.Futures, Channel: FuturesPositionsChannel},
			},
		},
		{
			name: "rows for one channel apart kept once, as first configured",
			subs: subscription.List{
				{Enabled: true, Asset: asset.Futures, Channel: subscription.MyOrdersChannel, Authenticated: true, Pairs: currency.Pairs{futuresTradablePair, futuresTradablePair}},
				{Enabled: true, Asset: asset.Futures, Channel: subscription.TickerChannel, Authenticated: true},
				{Enabled: true, Asset: asset.Futures, Channel: subscription.MyOrdersChannel, Authenticated: true, Pairs: currency.Pairs{futuresInversePair}},
				{Enabled: true, Asset: asset.Spot, Channel: subscription.MyOrdersChannel, Authenticated: true},
				{Enabled: true, Asset: asset.Futures, Channel: subscription.MyOrdersChannel, Authenticated: true, Pairs: coinPairs(3)},
			},
			want: subscription.List{
				{Enabled: true, Asset: asset.Futures, Channel: subscription.MyOrdersChannel, Authenticated: true, Pairs: currency.Pairs{futuresTradablePair, futuresTradablePair}},
			},
		},
		{
			name: "a row with positive levels and a positive interval kept without them",
			subs: subscription.List{{Enabled: true, Asset: asset.Futures, Channel: subscription.MyTradesChannel, Levels: 3, Interval: kline.OneHour}},
			want: subscription.List{{Enabled: true, Asset: asset.Futures, Channel: subscription.MyTradesChannel}},
		},
		{
			name: "a 100 ms interval left out",
			subs: subscription.List{{Enabled: true, Asset: asset.Futures, Channel: subscription.MyOrdersChannel, Authenticated: true, Interval: kline.HundredMilliseconds}},
			want: subscription.List{orders},
		},
		{
			name: "rows for one pair kept with the first one's params",
			subs: subscription.List{
				{Enabled: true, Asset: asset.Futures, Channel: subscription.MyOrdersChannel, Pairs: currency.Pairs{futuresTradablePair}, Params: map[string]any{"portfolio": "A"}},
				{Enabled: true, Asset: asset.Futures, Channel: subscription.MyOrdersChannel, Pairs: currency.Pairs{futuresTradablePair}, Params: map[string]any{"portfolio": "B"}},
			},
			want: subscription.List{
				{Enabled: true, Asset: asset.Futures, Channel: subscription.MyOrdersChannel, Pairs: currency.Pairs{futuresTradablePair}, Params: map[string]any{"portfolio": "A"}},
			},
		},
		{
			name: "unflagged trades and balances before a second trade row with params",
			subs: subscription.List{
				{Enabled: true, Asset: asset.Futures, Channel: subscription.MyTradesChannel, Levels: -1, Pairs: slices.Concat(coinPairs(2), coinPairs(1))},
				{Enabled: true, Asset: asset.Futures, Channel: subscription.MyAccountChannel, Interval: kline.Raw},
				{Enabled: true, Asset: asset.Futures, Channel: subscription.MyTradesChannel, Pairs: coinPairs(1), Params: map[string]any{"user": "123"}},
			},
			want: subscription.List{
				{Enabled: true, Asset: asset.Futures, Channel: subscription.MyTradesChannel, Pairs: slices.Concat(coinPairs(2), coinPairs(1))},
				{Enabled: true, Asset: asset.Futures, Channel: subscription.MyAccountChannel},
			},
		},
		{
			name: "an unflagged position row alone",
			subs: subscription.List{{Enabled: true, Asset: asset.Futures, Channel: FuturesPositionsChannel}},
			want: subscription.List{{Enabled: true, Asset: asset.Futures, Channel: FuturesPositionsChannel}},
		},
		{
			name: "orders kept when a flagged interval is unsupported",
			subs: subscription.List{
				{Enabled: true, Asset: asset.Futures, Channel: subscription.CandlesChannel, Authenticated: true, Interval: kline.TenMin},
				orders,
			},
			want:     subscription.List{orders},
			wantErrs: []error{kline.ErrUnsupportedInterval},
		},
		{
			name: "rows with and without the flag kept, levels and interval left out, when a flagged interval is unsupported",
			subs: subscription.List{
				{Enabled: true, Asset: asset.Futures, Channel: subscription.CandlesChannel, Authenticated: true, Interval: kline.TenMin},
				{Enabled: true, Asset: asset.Futures, Channel: subscription.MyTradesChannel, Authenticated: true, Levels: 5, Interval: kline.OneHour},
				{Enabled: true, Asset: asset.Futures, Channel: FuturesPositionsChannel},
			},
			want: subscription.List{
				{Enabled: true, Asset: asset.Futures, Channel: subscription.MyTradesChannel, Authenticated: true},
				{Enabled: true, Asset: asset.Futures, Channel: FuturesPositionsChannel},
			},
			wantErrs: []error{kline.ErrUnsupportedInterval},
		},
		{
			name: "levels and intervals left out",
			subs: subscription.List{
				{Enabled: true, Asset: asset.Futures, Channel: subscription.MyOrdersChannel, Authenticated: true, Interval: kline.FifteenMin, Pairs: coin0},
				{Enabled: true, Asset: asset.Futures, Channel: subscription.MyOrdersChannel, Authenticated: true, Levels: 5},
				{Enabled: true, Asset: asset.Futures, Channel: FuturesPositionsChannel, Authenticated: true, Levels: 20, Pairs: coin0},
			},
			want: subscription.List{
				{Enabled: true, Asset: asset.Futures, Channel: subscription.MyOrdersChannel, Authenticated: true, Pairs: coin0},
				{Enabled: true, Asset: asset.Futures, Channel: FuturesPositionsChannel, Authenticated: true, Pairs: coin0},
			},
		},
		{
			// A subscription already qualified is expanded as itself, so it is the configured one
			name: "a qualified subscription's interval left out without changing it",
			subs: subscription.List{
				{Enabled: true, Asset: asset.Futures, Channel: subscription.MyOrdersChannel, Authenticated: true, Interval: kline.FifteenMin, QualifiedChannel: futuresChannelOrder},
			},
			want: subscription.List{
				{Enabled: true, Asset: asset.Futures, Channel: subscription.MyOrdersChannel, Authenticated: true, QualifiedChannel: futuresChannelOrder},
			},
		},
		{
			name: "subscriptions holding only the venue's names, or another name they share, given their own",
			subs: subscription.List{
				{Enabled: true, Asset: asset.Futures, Authenticated: true, QualifiedChannel: futuresChannelOrder},
				{Enabled: true, Asset: asset.Futures, Authenticated: true, QualifiedChannel: futuresChannelAsset},
				{Enabled: true, Asset: asset.Futures, Channel: "updates", Authenticated: true, QualifiedChannel: futuresChannelOrderDeal},
				{Enabled: true, Asset: asset.Futures, Channel: "updates", Authenticated: true, QualifiedChannel: futuresChannelPosition},
			},
			want: subscription.List{
				{Enabled: true, Asset: asset.Futures, Channel: subscription.MyOrdersChannel, Authenticated: true, QualifiedChannel: futuresChannelOrder},
				{Enabled: true, Asset: asset.Futures, Channel: subscription.MyAccountChannel, Authenticated: true, QualifiedChannel: futuresChannelAsset},
				{Enabled: true, Asset: asset.Futures, Channel: subscription.MyTradesChannel, Authenticated: true, QualifiedChannel: futuresChannelOrderDeal},
				{Enabled: true, Asset: asset.Futures, Channel: FuturesPositionsChannel, Authenticated: true, QualifiedChannel: futuresChannelPosition},
			},
		},
		{
			name: "subscriptions whose two names belong to different channels given the one for the venue's",
			subs: subscription.List{
				{Enabled: true, Asset: asset.Futures, Channel: subscription.MyTradesChannel, Authenticated: true, QualifiedChannel: futuresChannelPosition},
				{Enabled: true, Asset: asset.Futures, Channel: FuturesPositionsChannel, QualifiedChannel: futuresChannelOrderDeal},
			},
			want: subscription.List{
				{Enabled: true, Asset: asset.Futures, Channel: FuturesPositionsChannel, Authenticated: true, QualifiedChannel: futuresChannelPosition},
				{Enabled: true, Asset: asset.Futures, Channel: subscription.MyTradesChannel, QualifiedChannel: futuresChannelOrderDeal},
			},
		},
		{
			name: "a spot subscription holding a private futures channel's name left out after the orders",
			subs: subscription.List{
				orders,
				{Enabled: true, Asset: asset.Spot, Authenticated: true, QualifiedChannel: futuresChannelAsset},
			},
			want: subscription.List{orders},
		},
		{
			name: "orders kept beside a private channel whose pushes aren't relayed",
			subs: subscription.List{
				{Enabled: true, Asset: asset.Futures, Authenticated: true, QualifiedChannel: "personal.plan.order"},
				orders,
			},
			want:     subscription.List{orders},
			wantErrs: []error{subscription.ErrNotSupported},
		},
		{
			name: "an unsupported interval and an unflagged private channel whose pushes aren't relayed both reported",
			subs: subscription.List{
				{Enabled: true, Asset: asset.Futures, Channel: subscription.CandlesChannel, Authenticated: true, Interval: kline.TenMin},
				{Enabled: true, Asset: asset.Futures, QualifiedChannel: "personal.plan.order"},
				orders,
			},
			want:     subscription.List{orders},
			wantErrs: []error{kline.ErrUnsupportedInterval, subscription.ErrNotSupported},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newFuturesWebsocketTestExchange(t)
			ex.Websocket.SetCanUseAuthenticatedEndpoints(!tc.authOff)
			ex.Features.Subscriptions = tc.subs.Clone()
			want, err := tc.want.ExpandTemplates(ex)
			require.NoError(t, err, "ExpandTemplates must not error")
			got, err := ex.generateFuturesPrivateSubscriptions(t.Context())
			if tc.wantErrs != nil {
				require.ErrorIs(t, err, websocket.ErrSubscriptionPartial, "the generator must report the partial subscription")
				for _, wantErr := range tc.wantErrs {
					assert.ErrorIs(t, err, wantErr, "the error should say why each subscription was left out")
				}
			} else {
				require.NoError(t, err, "generateFuturesPrivateSubscriptions must not error")
			}
			assert.Equal(t, project(want), project(got), "only the expected private channels should be subscribed, each once")
			require.NoError(t, ex.Websocket.AddSubscriptions(nil, got...), "AddSubscriptions must not error")
			for _, s := range got {
				assert.Truef(t, ex.futuresPrivateChannelSubscribed(s.Channel), "the handler should find the %s subscription", s.Channel)
				assert.Equalf(t, venueTopics[s.Channel], s.QualifiedChannel, "the %s subscription should use its venue topic", s.Channel)
			}
			for i, s := range ex.Features.Subscriptions {
				assert.Equalf(t, tc.subs[i].Levels, s.Levels, "configured subscription %d's levels should be kept", i)
				assert.Equalf(t, tc.subs[i].Interval, s.Interval, "configured subscription %d's interval should be kept", i)
			}
		})
	}

	t.Run("unflagged private channels whose pushes aren't relayed each reported by name, with nothing left to subscribe", func(t *testing.T) {
		t.Parallel()
		ex := newFuturesWebsocketTestExchange(t)
		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
		ex.Features.Subscriptions = subscription.List{
			{Enabled: true, Asset: asset.Futures, QualifiedChannel: "personal.plan.order"},
			{Enabled: true, Asset: asset.Futures, QualifiedChannel: "personal.stop.order"},
		}
		got, err := ex.generateFuturesPrivateSubscriptions(t.Context())
		require.ErrorIs(t, err, websocket.ErrSubscriptionPartial, "the generator must report the partial subscription")
		assert.ErrorIs(t, err, subscription.ErrNotSupported, "the channels should be reported as unsupported")
		for _, channel := range []string{"personal.plan.order", "personal.stop.order"} {
			assert.ErrorContainsf(t, err, channel, "the error should name %s", channel)
		}
		assert.Empty(t, got, "nothing should be left to subscribe")
	})

	t.Run("orders subscribed on a logged-in connection beside a flagged interval the venue doesn't serve", func(t *testing.T) {
		t.Parallel()
		ex := newFuturesWebsocketTestExchange(t)
		sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: "test-key", Secret: "test-secret"})
		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
		venue := new(futuresVenue)
		err := connectFuturesVenue(t, ex, venue, subscription.List{
			{Enabled: true, Asset: asset.Futures, Channel: subscription.CandlesChannel, Authenticated: true, Interval: kline.TenMin},
			orders.Clone(),
		})
		require.ErrorIs(t, err, websocket.ErrSubscriptionPartial, "Connect must report the partial subscription")
		assert.ErrorIs(t, err, kline.ErrUnsupportedInterval, "Connect should report the unsupported interval")
		assert.Len(t, venue.loggedIn(), 1, "the private connection should log in")
		assert.True(t, ex.futuresPrivateChannelSubscribed(subscription.MyOrdersChannel), "the handler should find the order subscription")
	})

	t.Run("31 rows share one logged-in connection, which relays each push once", func(t *testing.T) {
		t.Parallel()
		ex := newFuturesWebsocketTestExchange(t)
		sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: "test-key", Secret: "test-secret"})
		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
		venue := new(futuresVenue)
		require.NoError(t, connectFuturesVenue(t, ex, venue, append(futuresAccountRows(30), orders.Clone())), "Connect must not error")
		loggedIn := venue.loggedIn()
		assert.Len(t, loggedIn, 1, "the private subscriptions should share one logged-in connection")
		assert.Len(t, ex.Websocket.GetSubscriptions(), 2, "each private channel should be subscribed once")

		// The venue pushes to every logged-in connection, and a frame the handler can't route follows the pushes, so
		// once each connection's has been relayed, so have its pushes
		for _, frame := range []string{futuresOrderFrame, futuresAssetFrame, `{"channel":"unrouted","data":"","ts":1760942212000}`} {
			venue.pushLoggedIn(t, frame)
		}
		var orderRelays, balanceRelays int
		for unrouted := 0; unrouted < len(loggedIn); {
			switch p := relayed(t, ex).(type) {
			case *order.Detail:
				orderRelays++
			case accounts.SubAccounts:
				balanceRelays++
			case websocket.UnhandledMessageWarning:
				unrouted++
			default:
				require.Failf(t, "only the pushes must be relayed", "relayed %T: %+v", p, p)
			}
		}
		assert.Equal(t, 1, orderRelays, "the order should be relayed once")
		assert.Equal(t, 1, balanceRelays, "the balance should be relayed once")
		requireNothingRelayed(t, ex)
	})
}

func TestGenerateFuturesSubscriptionsUnserved(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		sub *subscription.Subscription
		err error
	}{
		{sub: &subscription.Subscription{Enabled: true, Asset: asset.Futures, Channel: subscription.CandlesChannel, Interval: kline.TenMin}, err: kline.ErrUnsupportedInterval},
		{sub: &subscription.Subscription{Enabled: true, Asset: asset.Futures, Channel: subscription.MyWalletChannel}, err: subscription.ErrNotSupported},
	} {
		t.Run(tc.sub.Channel, func(t *testing.T) {
			t.Parallel()
			// Both cases hand tc.sub itself to the generators, which could change it, so they run in order
			for _, pairs := range []currency.Pairs{{futuresTradablePair}, {futuresTradablePair, futuresInversePair}} {
				t.Run(pairs.Join(), func(t *testing.T) {
					ex := newFuturesWebsocketTestExchange(t)
					require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Futures, pairs, true), "StorePairs must not error")
					ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
					ex.Features.Subscriptions = subscription.List{
						{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel, Interval: kline.HundredMilliseconds},
						{Enabled: true, Asset: asset.Futures, Channel: subscription.TickerChannel},
						tc.sub,
					}
					public, err := ex.generateFuturesPublicSubscriptions(t.Context())
					require.ErrorIsf(t, err, websocket.ErrSubscriptionPartial, "a %s subscription the venue does not serve must leave the others for %s", tc.sub.Channel, pairs.Join())
					assert.ErrorIsf(t, err, tc.err, "the expansion should say why the venue does not serve %s", tc.sub.Channel)
					exp := make([]string, len(pairs))
					for i, p := range pairs {
						exp[i] = "ticker@" + p.String()
					}
					got := make([]string, len(public))
					for i, s := range public {
						got[i] = s.QualifiedChannel
					}
					assert.ElementsMatchf(t, exp, got, "the futures ticker should still be subscribed for %s", pairs.Join())
					_, err = ex.generateFuturesPrivateSubscriptions(t.Context())
					assert.NoError(t, err, "the private futures connection should not report a public subscription")
					spot, err := ex.generatePublicSubscriptions(t.Context())
					assert.NoError(t, err, "the spot connection should not report a futures subscription")
					assert.Len(t, spot, 1, "the spot ticker should still be subscribed")
					_, err = ex.generatePrivateSubscriptions(t.Context())
					assert.NoError(t, err, "the private spot connection should not report a futures subscription")
				})
			}
		})
	}
}

func TestGeneratePublicSubscriptions(t *testing.T) {
	t.Parallel()
	t.Run("subscription for every asset", func(t *testing.T) {
		t.Parallel()
		ex := newFuturesWebsocketTestExchange(t)
		ex.Features.Subscriptions = subscription.List{
			{Enabled: true, Asset: asset.All, Channel: channelMiniTickerV3},
			{Enabled: true, Asset: asset.Futures, Channel: subscription.CandlesChannel, Interval: kline.TenMin},
		}
		spot, err := ex.generatePublicSubscriptions(t.Context())
		require.NoError(t, err, "the spot connection must not report a futures subscription")
		require.Len(t, spot, 1, "a subscription for every asset must still be expanded for spot")
		assert.Equal(t, "spot@"+channelMiniTickerV3+"@BTCUSDT@"+miniTickerTimezone, spot[0].QualifiedChannel, "the spot mini ticker should be subscribed")
	})
	t.Run("an interval the venue doesn't serve is reported and the other subscriptions kept", func(t *testing.T) {
		t.Parallel()
		ex := newFuturesWebsocketTestExchange(t)
		ex.Features.Subscriptions = subscription.List{
			{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel, Interval: kline.FiftyMilliseconds},
			{Enabled: true, Asset: asset.Spot, Channel: subscription.AllTradesChannel, Interval: kline.TwentyMilliseconds},
			{Enabled: true, Asset: asset.Spot, Channel: subscription.CandlesChannel, Interval: kline.FiftyMilliseconds},
		}
		spot, err := ex.generatePublicSubscriptions(t.Context())
		require.ErrorIs(t, err, websocket.ErrSubscriptionPartial, "the spot connection must report the subscriptions which can't be expanded")
		assert.ErrorIs(t, err, kline.ErrUnsupportedInterval, "the spot connection should say why the subscriptions can't be expanded")
		assert.ErrorContains(t, err, kline.TwentyMilliseconds.String(), "the spot connection should name the trades' interval")
		assert.ErrorContains(t, err, channelKlineV3, "the spot connection should name the candles' channel")
		require.Len(t, spot, 1, "the other subscription must still be expanded")
		assert.Equal(t, "spot@"+channelBookTicker+"@50ms@BTCUSDT", spot[0].QualifiedChannel, "the spot ticker should be subscribed at 50 ms")
	})

	miniTicker := func(symbol string) string { return "spot@public.miniTicker.v3.api.pb@" + symbol + "@UTC+8" }
	btcUSDT := currency.Pairs{currency.NewBTCUSDT()}
	ethUSDT := currency.Pairs{currency.NewPairWithDelimiter("eth", "usdt", currency.DashDelimiter)}
	xrpUSDT := currency.Pairs{currency.NewPair(currency.XRP, currency.USDT)}
	coins := make([]string, 0, 31)
	for i := range 31 {
		coins = append(coins, miniTicker("COIN"+strconv.Itoa(i)+"USDT"))
	}
	defaultTopics := []string{
		"spot@public.limit.depth.v3.api.pb@BTCUSDT@20", "spot@public.limit.depth.v3.api.pb@ETHUSDT@20",
		"spot@public.kline.v3.api.pb@BTCUSDT@Min15", "spot@public.kline.v3.api.pb@ETHUSDT@Min15",
		"spot@public.aggre.bookTicker.v3.api.pb@100ms@BTCUSDT", "spot@public.aggre.bookTicker.v3.api.pb@100ms@ETHUSDT",
		miniTicker("BTCUSDT"), miniTicker("ETHUSDT"),
		"spot@public.aggre.deals.v3.api.pb@100ms@BTCUSDT", "spot@public.aggre.deals.v3.api.pb@100ms@ETHUSDT",
	}
	onePairTopics := []string{
		"spot@public.limit.depth.v3.api.pb@BTCUSDT@20",
		"spot@public.kline.v3.api.pb@BTCUSDT@Min15",
		"spot@public.aggre.bookTicker.v3.api.pb@100ms@BTCUSDT",
		miniTicker("BTCUSDT"),
		"spot@public.aggre.deals.v3.api.pb@100ms@BTCUSDT",
	}
	sharedBaseTopics := []string{
		"spot@public.limit.depth.v3.api.pb@BTCUSDT@20", "spot@public.limit.depth.v3.api.pb@BTCUSDC@20",
		"spot@public.kline.v3.api.pb@BTCUSDT@Min15", "spot@public.kline.v3.api.pb@BTCUSDC@Min15",
		"spot@public.aggre.bookTicker.v3.api.pb@100ms@BTCUSDT", "spot@public.aggre.bookTicker.v3.api.pb@100ms@BTCUSDC",
		miniTicker("BTCUSDT"), miniTicker("BTCUSDC"),
		"spot@public.aggre.deals.v3.api.pb@100ms@BTCUSDT", "spot@public.aggre.deals.v3.api.pb@100ms@BTCUSDC",
	}
	currencyTopics := []string{
		"spot@public.limit.depth.v3.api.pb@BTCUSDC@20", "spot@public.limit.depth.v3.api.pb@ETHUSDT@20",
		"spot@public.kline.v3.api.pb@BTCUSDC@Min15", "spot@public.kline.v3.api.pb@ETHUSDT@Min15",
		"spot@public.aggre.bookTicker.v3.api.pb@100ms@BTCUSDC", "spot@public.aggre.bookTicker.v3.api.pb@100ms@ETHUSDT",
		miniTicker("BTCUSDC"), miniTicker("ETHUSDT"),
		"spot@public.aggre.deals.v3.api.pb@100ms@BTCUSDC", "spot@public.aggre.deals.v3.api.pb@100ms@ETHUSDT",
	}
	coinQuoteTopics := []string{
		"spot@public.limit.depth.v3.api.pb@BTCUSDT@20", "spot@public.limit.depth.v3.api.pb@ETHBTC@20",
		"spot@public.kline.v3.api.pb@BTCUSDT@Min15", "spot@public.kline.v3.api.pb@ETHBTC@Min15",
		"spot@public.aggre.bookTicker.v3.api.pb@100ms@BTCUSDT", "spot@public.aggre.bookTicker.v3.api.pb@100ms@ETHBTC",
		miniTicker("BTCUSDT"), miniTicker("ETHBTC"),
		"spot@public.aggre.deals.v3.api.pb@100ms@BTCUSDT", "spot@public.aggre.deals.v3.api.pb@100ms@ETHBTC",
	}
	coinDefaultTopics := func(n int) []string {
		topics := make([]string, 0, 5*n)
		for i := range n {
			symbol := "COIN" + strconv.Itoa(i) + "USDT"
			topics = append(topics,
				"spot@public.limit.depth.v3.api.pb@"+symbol+"@20",
				"spot@public.kline.v3.api.pb@"+symbol+"@Min15",
				"spot@public.aggre.bookTicker.v3.api.pb@100ms@"+symbol,
				miniTicker(symbol),
				"spot@public.aggre.deals.v3.api.pb@100ms@"+symbol,
			)
		}
		return topics
	}
	for _, tc := range []struct {
		name                  string
		enabled               currency.Pairs
		availableNotEnabled   currency.Pairs
		withoutAuthentication bool
		subs                  subscription.List
		want                  []string
	}{
		{
			name:                "the default subscriptions for two enabled pairs",
			enabled:             currency.Pairs{currency.NewBTCUSDT(), currency.NewPair(currency.ETH, currency.USDT)},
			availableNotEnabled: xrpUSDT,
			subs:                defaultSubscriptions,
			want:                defaultTopics,
		},
		{
			name:                  "the default subscriptions for two enabled pairs without authentication",
			enabled:               currency.Pairs{currency.NewBTCUSDT(), currency.NewPair(currency.ETH, currency.USDT)},
			availableNotEnabled:   xrpUSDT,
			withoutAuthentication: true,
			subs:                  defaultSubscriptions,
			want:                  defaultTopics,
		},
		{
			name:    "the default subscriptions with every available pair enabled",
			enabled: currency.Pairs{currency.NewBTCUSDT(), currency.NewPair(currency.ETH, currency.USDT)},
			subs:    defaultSubscriptions,
			want:    defaultTopics,
		},
		{
			name:                  "the default subscriptions with every available pair enabled without authentication",
			enabled:               currency.Pairs{currency.NewBTCUSDT(), currency.NewPair(currency.ETH, currency.USDT)},
			withoutAuthentication: true,
			subs:                  defaultSubscriptions,
			want:                  defaultTopics,
		},
		{
			name:                "the default subscriptions for one enabled pair",
			enabled:             btcUSDT,
			availableNotEnabled: xrpUSDT,
			subs:                defaultSubscriptions,
			want:                onePairTopics,
		},
		{
			name:                  "the default subscriptions for one enabled pair without authentication",
			enabled:               btcUSDT,
			availableNotEnabled:   xrpUSDT,
			withoutAuthentication: true,
			subs:                  defaultSubscriptions,
			want:                  onePairTopics,
		},
		{
			name:                "the default subscriptions with no pair enabled",
			enabled:             currency.Pairs{},
			availableNotEnabled: xrpUSDT,
			subs:                defaultSubscriptions,
			want:                []string{},
		},
		{
			name:                  "the default subscriptions with no pair enabled without authentication",
			enabled:               currency.Pairs{},
			availableNotEnabled:   xrpUSDT,
			withoutAuthentication: true,
			subs:                  defaultSubscriptions,
			want:                  []string{},
		},
		{
			name:                "the default subscriptions for two enabled pairs sharing a base",
			enabled:             currency.Pairs{currency.NewBTCUSDT(), currency.NewPair(currency.BTC, currency.USDC)},
			availableNotEnabled: xrpUSDT,
			subs:                defaultSubscriptions,
			want:                sharedBaseTopics,
		},
		{
			name:                  "the default subscriptions for two enabled pairs sharing a base without authentication",
			enabled:               currency.Pairs{currency.NewBTCUSDT(), currency.NewPair(currency.BTC, currency.USDC)},
			availableNotEnabled:   xrpUSDT,
			withoutAuthentication: true,
			subs:                  defaultSubscriptions,
			want:                  sharedBaseTopics,
		},
		{
			name:                "the default subscriptions for two enabled pairs beside an available pair made of their currencies",
			enabled:             currency.Pairs{currency.NewPair(currency.BTC, currency.USDC), currency.NewPair(currency.ETH, currency.USDT)},
			availableNotEnabled: btcUSDT,
			subs:                defaultSubscriptions,
			want:                currencyTopics,
		},
		{
			name:                  "the default subscriptions for two enabled pairs beside an available pair made of their currencies without authentication",
			enabled:               currency.Pairs{currency.NewPair(currency.BTC, currency.USDC), currency.NewPair(currency.ETH, currency.USDT)},
			availableNotEnabled:   btcUSDT,
			withoutAuthentication: true,
			subs:                  defaultSubscriptions,
			want:                  currencyTopics,
		},
		{
			name:                "the default subscriptions for two enabled pairs, one quoted in BTC",
			enabled:             currency.Pairs{currency.NewBTCUSDT(), currency.NewPair(currency.ETH, currency.BTC)},
			availableNotEnabled: xrpUSDT,
			subs:                defaultSubscriptions,
			want:                coinQuoteTopics,
		},
		{
			name:                  "the default subscriptions for two enabled pairs, one quoted in BTC, without authentication",
			enabled:               currency.Pairs{currency.NewBTCUSDT(), currency.NewPair(currency.ETH, currency.BTC)},
			availableNotEnabled:   xrpUSDT,
			withoutAuthentication: true,
			subs:                  defaultSubscriptions,
			want:                  coinQuoteTopics,
		},
		{
			name:                "the default subscriptions for two enabled pairs beside an available pair made of their bases",
			enabled:             currency.Pairs{currency.NewBTCUSDT(), currency.NewPair(currency.ETH, currency.USDT)},
			availableNotEnabled: currency.Pairs{currency.NewPair(currency.ETH, currency.BTC)},
			subs:                defaultSubscriptions,
			want:                defaultTopics,
		},
		{
			name:                  "the default subscriptions for two enabled pairs beside an available pair made of their bases without authentication",
			enabled:               currency.Pairs{currency.NewBTCUSDT(), currency.NewPair(currency.ETH, currency.USDT)},
			availableNotEnabled:   currency.Pairs{currency.NewPair(currency.ETH, currency.BTC)},
			withoutAuthentication: true,
			subs:                  defaultSubscriptions,
			want:                  defaultTopics,
		},
		{
			name:                "the default subscriptions for six enabled pairs, as many topics as one connection holds",
			enabled:             coinPairs(6),
			availableNotEnabled: xrpUSDT,
			subs:                defaultSubscriptions,
			want:                coinDefaultTopics(6),
		},
		{
			name:                  "the default subscriptions for six enabled pairs, as many topics as one connection holds, without authentication",
			enabled:               coinPairs(6),
			availableNotEnabled:   xrpUSDT,
			withoutAuthentication: true,
			subs:                  defaultSubscriptions,
			want:                  coinDefaultTopics(6),
		},
		{
			name:                "the default subscriptions for seven enabled pairs, more topics than one connection holds",
			enabled:             coinPairs(7),
			availableNotEnabled: xrpUSDT,
			subs:                defaultSubscriptions,
			want:                coinDefaultTopics(7),
		},
		{
			name:                  "the default subscriptions for seven enabled pairs, more topics than one connection holds, without authentication",
			enabled:               coinPairs(7),
			availableNotEnabled:   xrpUSDT,
			withoutAuthentication: true,
			subs:                  defaultSubscriptions,
			want:                  coinDefaultTopics(7),
		},
		{
			name:                "the default subscriptions for 31 enabled pairs, more topics per channel than one connection holds",
			enabled:             coinPairs(31),
			availableNotEnabled: xrpUSDT,
			subs:                defaultSubscriptions,
			want:                coinDefaultTopics(31),
		},
		{
			name:                  "the default subscriptions for 31 enabled pairs, more topics per channel than one connection holds, without authentication",
			enabled:               coinPairs(31),
			availableNotEnabled:   xrpUSDT,
			withoutAuthentication: true,
			subs:                  defaultSubscriptions,
			want:                  coinDefaultTopics(31),
		},
		{
			name:                "the default subscriptions for one enabled pair beside an available stablecoin pair sharing its quote",
			enabled:             btcUSDT,
			availableNotEnabled: currency.Pairs{currency.NewPair(currency.USDC, currency.USDT)},
			subs:                defaultSubscriptions,
			want:                onePairTopics,
		},
		{
			name:                  "the default subscriptions for one enabled pair beside an available stablecoin pair sharing its quote without authentication",
			enabled:               btcUSDT,
			availableNotEnabled:   currency.Pairs{currency.NewPair(currency.USDC, currency.USDT)},
			withoutAuthentication: true,
			subs:                  defaultSubscriptions,
			want:                  onePairTopics,
		},
		{
			name: "a row's own pairs subscribed rather than the enabled pair, in the venue's symbol format",
			subs: subscription.List{{Enabled: true, Asset: asset.Spot, Channel: channelMiniTickerV3, Pairs: currency.Pairs{ethUSDT[0], currency.NewPairWithDelimiter("xrp", "usdt", currency.ForwardSlashDelimiter)}}},
			want: []string{miniTicker("ETHUSDT"), miniTicker("XRPUSDT")},
		},
		{
			name: "a row's pairs sharing a base each subscribed",
			subs: subscription.List{{Enabled: true, Asset: asset.Spot, Channel: channelMiniTickerV3, Pairs: currency.Pairs{currency.NewBTCUSDT(), currency.NewPair(currency.BTC, currency.USDC)}}},
			want: []string{miniTicker("BTCUSDT"), miniTicker("BTCUSDC")},
		},
		{
			name: "rows for one channel with different pairs each subscribed",
			subs: subscription.List{
				{Enabled: true, Asset: asset.Spot, Channel: channelMiniTickerV3, Pairs: btcUSDT},
				{Enabled: true, Asset: asset.Spot, Channel: channelMiniTickerV3, Pairs: ethUSDT},
			},
			want: []string{miniTicker("BTCUSDT"), miniTicker("ETHUSDT")},
		},
		{
			name: "rows for one pair with different intervals each subscribed",
			subs: subscription.List{
				{Enabled: true, Asset: asset.Spot, Channel: subscription.CandlesChannel, Interval: kline.OneMin, Pairs: btcUSDT},
				{Enabled: true, Asset: asset.Spot, Channel: subscription.CandlesChannel, Interval: kline.FifteenMin, Pairs: btcUSDT},
				{Enabled: true, Asset: asset.Spot, Channel: subscription.AllTradesChannel, Interval: kline.TenMilliseconds, Pairs: btcUSDT},
				{Enabled: true, Asset: asset.Spot, Channel: subscription.AllTradesChannel, Interval: kline.HundredMilliseconds, Pairs: btcUSDT},
			},
			want: []string{
				"spot@public.kline.v3.api.pb@BTCUSDT@Min1",
				"spot@public.kline.v3.api.pb@BTCUSDT@Min15",
				"spot@public.aggre.deals.v3.api.pb@10ms@BTCUSDT",
				"spot@public.aggre.deals.v3.api.pb@100ms@BTCUSDT",
			},
		},
		{
			name: "rows for one pair with different depths each subscribed",
			subs: subscription.List{
				{Enabled: true, Asset: asset.Spot, Channel: subscription.OrderbookChannel, Levels: 5, Pairs: btcUSDT},
				{Enabled: true, Asset: asset.Spot, Channel: subscription.OrderbookChannel, Levels: 20, Pairs: btcUSDT},
			},
			want: []string{"spot@public.limit.depth.v3.api.pb@BTCUSDT@5", "spot@public.limit.depth.v3.api.pb@BTCUSDT@20"},
		},
		{
			name: "a row without pairs subscribed for the enabled pair after a row with its own",
			subs: subscription.List{
				{Enabled: true, Asset: asset.Spot, Channel: channelMiniTickerV3, Pairs: ethUSDT},
				{Enabled: true, Asset: asset.Spot, Channel: channelMiniTickerV3},
			},
			want: []string{miniTicker("ETHUSDT"), miniTicker("BTCUSDT")},
		},
		{
			name: "a row with its own pair subscribed after a row without pairs",
			subs: subscription.List{
				{Enabled: true, Asset: asset.Spot, Channel: channelMiniTickerV3},
				{Enabled: true, Asset: asset.Spot, Channel: channelMiniTickerV3, Pairs: ethUSDT},
			},
			want: []string{miniTicker("BTCUSDT"), miniTicker("ETHUSDT")},
		},
		{
			name: "a flagged row subscribed before an unflagged row for its channel",
			subs: subscription.List{
				{Enabled: true, Asset: asset.Spot, Channel: channelMiniTickerV3, Authenticated: true, Pairs: ethUSDT},
				{Enabled: true, Asset: asset.Spot, Channel: channelMiniTickerV3, Pairs: btcUSDT},
			},
			want: []string{miniTicker("ETHUSDT"), miniTicker("BTCUSDT")},
		},
		{
			name: "a flagged row subscribed after an unflagged row for its channel",
			subs: subscription.List{
				{Enabled: true, Asset: asset.Spot, Channel: channelMiniTickerV3, Pairs: btcUSDT},
				{Enabled: true, Asset: asset.Spot, Channel: channelMiniTickerV3, Authenticated: true, Pairs: ethUSDT},
			},
			want: []string{miniTicker("BTCUSDT"), miniTicker("ETHUSDT")},
		},
		{
			name: "flagged rows for one channel with different pairs each subscribed",
			subs: subscription.List{
				{Enabled: true, Asset: asset.Spot, Channel: channelMiniTickerV3, Authenticated: true, Pairs: btcUSDT},
				{Enabled: true, Asset: asset.Spot, Channel: channelMiniTickerV3, Authenticated: true, Pairs: ethUSDT},
			},
			want: []string{miniTicker("BTCUSDT"), miniTicker("ETHUSDT")},
		},
		{
			name:                  "a flagged row left out without authentication",
			withoutAuthentication: true,
			subs: subscription.List{
				{Enabled: true, Asset: asset.Spot, Channel: channelMiniTickerV3, Pairs: btcUSDT},
				{Enabled: true, Asset: asset.Spot, Channel: channelMiniTickerV3, Authenticated: true, Pairs: ethUSDT},
			},
			want: []string{miniTicker("BTCUSDT")},
		},
		{
			name: "a row with more pairs than one connection holds subscribed in full",
			subs: subscription.List{{Enabled: true, Asset: asset.Spot, Channel: channelMiniTickerV3, Pairs: coinPairs(31)}},
			want: coins,
		},
		{
			name: "rows with more pairs between them than one connection holds subscribed in full",
			subs: subscription.List{
				{Enabled: true, Asset: asset.Spot, Channel: channelMiniTickerV3, Pairs: coinPairs(30)},
				{Enabled: true, Asset: asset.Spot, Channel: channelMiniTickerV3, Pairs: coinPairs(31)[30:]},
			},
			want: coins,
		},
		{
			name:    "a row without pairs subscribed for each of more enabled pairs than one connection holds",
			enabled: coinPairs(31),
			subs:    subscription.List{{Enabled: true, Asset: asset.Spot, Channel: channelMiniTickerV3}},
			want:    coins,
		},
		{
			name:                "a row without pairs subscribed for each of more enabled pairs than one connection holds, beside an available pair not enabled",
			enabled:             coinPairs(31),
			availableNotEnabled: xrpUSDT,
			subs:                subscription.List{{Enabled: true, Asset: asset.Spot, Channel: channelMiniTickerV3}},
			want:                coins,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newFuturesWebsocketTestExchange(t)
			if tc.enabled != nil {
				// A row with a pair available but not enabled fails if the generator takes the available pairs in place of the enabled ones
				available := append(slices.Clone(tc.enabled), tc.availableNotEnabled...)
				require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, available, false), "storing the available spot pairs must not error")
				require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, tc.enabled, true), "storing the enabled spot pairs must not error")
			}
			ex.Websocket.SetCanUseAuthenticatedEndpoints(!tc.withoutAuthentication)
			ex.Features.Subscriptions = tc.subs.Clone()
			spot, err := ex.generatePublicSubscriptions(t.Context())
			require.NoError(t, err, "generatePublicSubscriptions must not error")
			assert.ElementsMatch(t, tc.want, spot.QualifiedChannels(), "the public connection should be given the expected topics")
		})
	}
}

func TestGenerateSubscriptionsFailureReportedOnce(t *testing.T) {
	t.Parallel()
	// A subscription for every asset to a channel without a symbol yields one record where spot and futures need one
	// each, so it can't be expanded with both enabled; the venue serves no 10 minute futures candles
	for _, tc := range []struct {
		name     string
		sub      *subscription.Subscription
		auth     bool
		reporter string
	}{
		{name: "every asset", sub: &subscription.Subscription{Enabled: true, Asset: asset.All, Channel: channelMiniTickersV3}, auth: true, reporter: "spot public"},
		{name: "every asset without authentication", sub: &subscription.Subscription{Enabled: true, Asset: asset.All, Channel: channelMiniTickersV3}, reporter: "spot public"},
		{name: "every asset authenticated", sub: &subscription.Subscription{Enabled: true, Asset: asset.All, Channel: channelAccountV3, Authenticated: true}, auth: true, reporter: "spot private"},
		{name: "every asset authenticated without authentication", sub: &subscription.Subscription{Enabled: true, Asset: asset.All, Channel: channelAccountV3, Authenticated: true}},
		{name: "every asset private without the authenticated flag", sub: &subscription.Subscription{Enabled: true, Asset: asset.All, Channel: channelAccountV3}, reporter: "spot public"},
		{name: "futures", sub: &subscription.Subscription{Enabled: true, Asset: asset.Futures, Channel: subscription.CandlesChannel, Interval: kline.TenMin}, auth: true, reporter: "futures public"},
		{name: "futures authenticated", sub: &subscription.Subscription{Enabled: true, Asset: asset.Futures, Channel: subscription.CandlesChannel, Interval: kline.TenMin, Authenticated: true}, auth: true, reporter: "futures private"},
		{name: "futures authenticated without authentication", sub: &subscription.Subscription{Enabled: true, Asset: asset.Futures, Channel: subscription.CandlesChannel, Interval: kline.TenMin, Authenticated: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, pairs := range []currency.Pairs{nil, {futuresTradablePair}} {
				t.Run(cmp.Or(pairs.Join(), "no explicit pairs"), func(t *testing.T) {
					t.Parallel()
					ex := newFuturesWebsocketTestExchange(t)
					ex.Websocket.SetCanUseAuthenticatedEndpoints(tc.auth)
					sub := tc.sub.Clone()
					sub.Pairs = pairs
					ex.Features.Subscriptions = subscription.List{
						{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel, Interval: kline.HundredMilliseconds},
						sub,
					}
					// The generators share ex in order, so each also checks that a generation keeps nothing from the last
					for _, g := range connectionGenerators(ex) {
						t.Run(g.name, func(t *testing.T) {
							subs, err := g.generate(t.Context())
							if g.name == "spot public" {
								assert.Lenf(t, subs, 1, "the spot ticker should still be subscribed with %d explicit pairs", len(pairs))
							}
							if g.name != tc.reporter {
								assert.NoErrorf(t, err, "the %s connection should not report a failure %q reports, with %d explicit pairs", g.name, tc.reporter, len(pairs))
								return
							}
							assert.ErrorIsf(t, err, websocket.ErrSubscriptionPartial, "the %s connection should report the subscription which can't be expanded, with %d explicit pairs", g.name, len(pairs))
							assert.ErrorContainsf(t, err, sub.Channel, "the %s connection should name the subscription which can't be expanded, with %d explicit pairs", g.name, len(pairs))
						})
					}
				})
			}
		})
	}
}

func TestGenerateSubscriptionsPairListFailureReportedOnce(t *testing.T) {
	t.Parallel()
	// Without a request format the futures pairs can't be listed, which fails a futures subscription before its template
	// is executed, a private channel's included
	for _, tc := range []struct {
		name          string
		authenticated bool
		auth          bool
		reporter      string
	}{
		{name: "unflagged", reporter: "futures public"},
		{name: "unflagged with authentication", auth: true, reporter: "futures public"},
		{name: "authenticated", authenticated: true, auth: true, reporter: "futures private"},
		{name: "authenticated without authentication", authenticated: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newFuturesWebsocketTestExchange(t)
			ex.Websocket.SetCanUseAuthenticatedEndpoints(tc.auth)
			futuresStore := *ex.CurrencyPairs.Pairs[asset.Futures]
			futuresStore.RequestFormat = nil
			ex.CurrencyPairs.Pairs[asset.Futures] = &futuresStore
			ex.Features.Subscriptions = subscription.List{
				{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel, Interval: kline.HundredMilliseconds},
				{Enabled: true, Asset: asset.Futures, Channel: subscription.MyOrdersChannel, Authenticated: tc.authenticated},
			}
			// The generators share ex in order, so each also checks that a generation keeps nothing from the last
			for _, g := range connectionGenerators(ex) {
				t.Run(g.name, func(t *testing.T) {
					_, err := g.generate(t.Context())
					if g.name != tc.reporter {
						assert.NoErrorf(t, err, "the %s connection should not report a failure %q reports", g.name, tc.reporter)
						return
					}
					assert.ErrorIsf(t, err, websocket.ErrSubscriptionPartial, "the %s connection should report the subscription which can't be expanded", g.name)
					assert.ErrorIsf(t, err, currency.ErrPairFormatIsNil, "the %s connection should say why the subscription can't be expanded", g.name)
				})
			}
		})
	}
}

// connectionGenerator is one of an exchange's connections' subscription generators, by the connection's name
type connectionGenerator struct {
	name     string
	generate func(context.Context) (subscription.List, error)
}

// connectionGenerators returns the subscription generators of an exchange's four connections
func connectionGenerators(ex *Exchange) []connectionGenerator {
	return []connectionGenerator{
		{name: "spot public", generate: ex.generatePublicSubscriptions},
		{name: "spot private", generate: ex.generatePrivateSubscriptions},
		{name: "futures public", generate: ex.generateFuturesPublicSubscriptions},
		{name: "futures private", generate: ex.generateFuturesPrivateSubscriptions},
	}
}

var errDialRefused = errors.New("dial refused")

// dialSpy counts dials without reaching a venue, and fails a dial with a cancelled context as a websocket dial does,
// or else with err. dialling, when set, runs as each dial starts, for a test of what precedes the dial
type dialSpy struct {
	websocket.Connection
	dials    atomic.Int32
	dialling func()
	err      error
}

func (d *dialSpy) Dial(ctx context.Context, _ *gws.Dialer, _ http.Header, _ url.Values) error {
	d.dials.Add(1)
	if d.dialling != nil {
		d.dialling()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return d.err
}

func (d *dialSpy) SetupPingHandler(request.EndpointLimit, websocket.PingHandler) {}

func TestWebsocketFuturesConnect(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		websocketEnabled bool
		exchangeEnabled  bool
	}{
		{name: "websocket disabled", exchangeEnabled: true},
		{name: "exchange disabled", websocketEnabled: true},
		{name: "websocket and exchange disabled"},
	} {
		for held, when := range map[bool]string{false: " without the contract details held", true: " with the contract details held"} {
			t.Run(tc.name+when, func(t *testing.T) {
				t.Parallel()
				// Contract details not yet held come from the venue, so a read before the check is counted
				handler, requests := countRequests(futuresHandler(t))
				ex := newPrivateTestExchange(t, handler)
				if held {
					var contracts []*FuturesContractResponse
					require.NoError(t, json.Unmarshal([]byte(futuresContractsReply), &contracts), "the contracts must decode")
					ex.storeFuturesContracts(contracts)
				}
				if !tc.websocketEnabled {
					require.NoError(t, ex.Websocket.Disable(), "Disable must not error")
				}
				ex.SetEnabled(tc.exchangeEnabled)
				require.Equal(t, tc.websocketEnabled, ex.Websocket.IsEnabled(), "the websocket must be enabled as the case sets")
				conn := new(dialSpy)
				err := ex.WebsocketFuturesConnect(t.Context(), conn)
				assert.ErrorIs(t, err, websocket.ErrWebsocketNotEnabled, "WebsocketFuturesConnect should refuse to dial")
				assert.Zero(t, conn.dials.Load(), "the connection should not be dialled")
				assert.Zero(t, requests.Load(), "the venue should not be asked for anything")
			})
		}
	}

	// The pushes are restated with each contract's size, so unless the exchange holds any contract's details already,
	// every contract's details are read with the connect's context before the connection is dialled
	for name, connect := range map[string]func(*Exchange, context.Context, websocket.Connection) error{
		"public":  (*Exchange).WebsocketFuturesConnect,
		"private": (*Exchange).websocketFuturesConnectPrivate,
	} {
		for _, tc := range []struct {
			when string
			// held has the exchange hold the venue's first contract's details before the connect, and heldEmpty the
			// empty collection an empty reply leaves
			held, heldEmpty bool
			// cancel cancels the connect's context before the connect, and cancelReading as the venue receives the read
			cancel, cancelReading bool
			// refuse has the dial refused, and writing has the venue's second contract's details written as the connect
			// starts
			refuse, writing bool
			err             error
			requests        int32
			// heldAfter is how many of the venue's contracts the exchange holds the details of from the dial on
			heldAfter int
		}{
			{when: " holding no contract's details reads every contract's before the dial", requests: 1, heldAfter: 2},
			{when: " holding an empty collection reads every contract's before the dial", heldEmpty: true, requests: 1, heldAfter: 2},
			{when: " holding a contract's details dials without reading", held: true, heldAfter: 1},
			{when: " with a cancelled context reads nothing", cancel: true, err: context.Canceled},
			{when: " holding a contract's details with a cancelled context keeps them", held: true, cancel: true, err: context.Canceled, heldAfter: 1},
			{when: " cancelled during the read holds nothing", cancelReading: true, err: context.Canceled, requests: 1},
			{when: " holding no contract's details whose dial is refused keeps every contract's read", refuse: true, err: errDialRefused, requests: 1, heldAfter: 2},
			{when: " holding a contract's details whose dial is refused keeps them", held: true, refuse: true, err: errDialRefused, heldAfter: 1},
			{when: " holding a contract's details waits for those being written", held: true, writing: true, heldAfter: 2},
		} {
			t.Run("an enabled "+name+" connection"+tc.when, func(t *testing.T) {
				t.Parallel()
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				venue := futuresHandler(t, futuresContractsRoute)
				handler, requests := countRequests(func(w http.ResponseWriter, r *http.Request) {
					if tc.cancelReading {
						cancel()
						// A read the cancellation does not end gets its reply, after a wait for the read to end
						select {
						case <-r.Context().Done():
							return
						case <-time.After(localVenueWait):
						}
					}
					venue(w, r)
				})
				ex := newPrivateTestExchange(t, handler)
				require.True(t, ex.Websocket.IsEnabled(), "the websocket must be enabled")
				require.True(t, ex.IsEnabled(), "the exchange must be enabled")
				var contracts []*FuturesContractResponse
				require.NoError(t, json.Unmarshal([]byte(futuresContractsReply), &contracts), "the contracts must decode")
				switch {
				case tc.held:
					ex.storeFuturesContracts(contracts[:1])
				case tc.heldEmpty:
					ex.storeFuturesContracts(nil)
				}
				// Decoded again, so that a change to the details the exchange holds shows
				var venueContracts []*FuturesContractResponse
				require.NoError(t, json.Unmarshal([]byte(futuresContractsReply), &venueContracts), "the contracts must decode")
				exp := make(map[string]*FuturesContractResponse, tc.heldAfter)
				for _, c := range venueContracts[:tc.heldAfter] {
					exp[c.Symbol] = c
				}
				// The dialling hook runs on the connect's goroutine, so waiting on a lock the connect holds across its dial
				// would never end: give up after a second, which leaves another holder time to finish. Locking for writing
				// fails on a read lock held across the dial or left behind too
				lock := func() bool {
					for deadline := time.Now().Add(time.Second); !ex.futuresContractsMu.TryLock(); {
						if time.Now().After(deadline) {
							return false
						}
						time.Sleep(5 * time.Millisecond)
					}
					return true
				}
				held := func() (map[string]*FuturesContractResponse, bool) {
					if !lock() {
						return nil, false
					}
					defer ex.futuresContractsMu.Unlock()
					held := make(map[string]*FuturesContractResponse, len(ex.futuresContracts))
					for symbol, contract := range ex.futuresContracts {
						if contract != nil {
							contract = new(*contract)
						}
						held[symbol] = contract
					}
					return held, true
				}
				if tc.cancel {
					cancel()
				}
				// The hook only records what it sees, as the row may have stopped waiting for the connect when it runs
				var dialRequests int32
				var dialHeld map[string]*FuturesContractResponse
				var dialUnlocked bool
				conn := &dialSpy{dialling: func() {
					dialRequests = requests.Load()
					dialHeld, dialUnlocked = held()
				}}
				if tc.refuse {
					conn.err = errDialRefused
				}
				if tc.writing {
					require.True(t, lock(), "the contracts' details must not stay locked once stored")
				}
				connected := make(chan error, 1)
				go func() { connected <- connect(ex, ctx, conn) }()
				if tc.writing {
					time.Sleep(100 * time.Millisecond)
					dialledWhileWriting := conn.dials.Load()
					ex.futuresContracts[contracts[1].Symbol] = contracts[1]
					ex.futuresContractsMu.Unlock()
					assert.Zero(t, dialledWhileWriting, "the connection should not be dialled while the contracts' details are written")
				}
				select {
				case err := <-connected:
					assert.ErrorIs(t, err, tc.err, "the connect should return the expected error")
				case <-time.After(localVenueWait):
					require.FailNow(t, "the connect must return")
				}
				if conn.dials.Load() > 0 {
					assert.Equal(t, tc.requests, dialRequests, "every contract's details should be read before the dial, unless any are held or the connect is cancelled")
					if assert.True(t, dialUnlocked, "the contracts' details should not stay locked as the connection is dialled") {
						assert.Equal(t, exp, dialHeld, "the contracts' details should be held as the connection is dialled")
					}
				}
				if tc.cancel || tc.cancelReading {
					assert.LessOrEqual(t, conn.dials.Load(), int32(1), "a cancelled connect should dial the connection at most once")
				} else {
					assert.EqualValues(t, 1, conn.dials.Load(), "the connection should be dialled once unless the connect is cancelled")
				}
				assert.Equal(t, tc.requests, requests.Load(), "nothing more should be asked of the venue")
				details, ok := held()
				require.True(t, ok, "the contracts' details must not stay locked after the connect")
				assert.Equal(t, exp, details, "the contracts' details should be held after the connect")
			})
		}
	}
}

// pingHandlerRecorder records the ping handlers set up on a connection rather than starting them, as a started ping
// handler can outlive the test
type pingHandlerRecorder struct {
	websocket.Connection
	pings []websocket.PingHandler
}

func (r *pingHandlerRecorder) SetupPingHandler(_ request.EndpointLimit, handler websocket.PingHandler) {
	r.pings = append(r.pings, handler)
}

func TestWebsocketFuturesConnectPrivate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                                string
		websocketDisabled, exchangeDisabled bool
		cancelled, deadline, expired        bool
		noContracts, emptyRead              bool
		reads                               int32
		err                                 error
	}{
		{name: "dials the connection given with the venue's ping"},
		{name: "reads the contracts' details when none are held", noContracts: true, reads: 1},
		{name: "reads the contracts' details when a read held none", emptyRead: true, reads: 1},
		{name: "websocket disabled", websocketDisabled: true, err: websocket.ErrWebsocketNotEnabled},
		{name: "exchange disabled", exchangeDisabled: true, err: websocket.ErrWebsocketNotEnabled},
		{name: "websocket and exchange disabled", websocketDisabled: true, exchangeDisabled: true, err: websocket.ErrWebsocketNotEnabled},
		{name: "cancelled context", cancelled: true, err: context.Canceled},
		{name: "cancelled context with a deadline", cancelled: true, deadline: true, err: context.Canceled},
		{name: "cancelled context with no contracts' details held", cancelled: true, noContracts: true, err: context.Canceled},
		{name: "expired deadline", expired: true, err: context.DeadlineExceeded},
		{name: "expired deadline with no contracts' details held", expired: true, noContracts: true, err: context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			handler, requests := countRequests(futuresHandler(t, futuresContractsRoute))
			ex := newPrivateTestExchange(t, handler)
			switch {
			case tc.emptyRead:
				ex.storeFuturesContracts(nil)
			case !tc.noContracts:
				var contracts []*FuturesContractResponse
				require.NoError(t, json.Unmarshal([]byte(futuresContractsReply), &contracts), "the contracts must decode")
				ex.storeFuturesContracts(contracts)
			}
			if tc.websocketDisabled {
				require.NoError(t, ex.Websocket.Disable(), "Disable must not error")
			}
			ex.SetEnabled(!tc.exchangeDisabled)
			require.Equal(t, !tc.websocketDisabled, ex.Websocket.IsEnabled(), "the websocket must be enabled as the case sets")
			require.Equal(t, !tc.exchangeDisabled, ex.IsEnabled(), "the exchange must be enabled as the case sets")
			var extensions atomic.Pointer[string]
			received := make(chan []byte, 1)
			venue, upgrades := countRequests(func(w http.ResponseWriter, r *http.Request) {
				offered := r.Header.Get("Sec-WebSocket-Extensions")
				extensions.Store(&offered)
				mockws.WsMockUpgrader(t, w, r, func(_ testing.TB, msg []byte, _ *gws.Conn) error {
					select {
					case received <- msg:
					default:
					}
					return nil
				})
			})
			server := httptest.NewTestServer(t, venue)
			// The connector dials with its own dialler, which reaches a listening server only
			server.Start()
			conn, err := ex.Websocket.CreateTestConnection(futuresPrivateConnection)
			require.NoError(t, err, "CreateTestConnection must not error")
			conn.SetURL("ws" + strings.TrimPrefix(server.URL, "http"))
			t.Cleanup(func() { assert.NoError(t, conn.Shutdown(), "Shutdown should not error") })
			ctx, cancel := context.WithCancel(t.Context())
			if tc.deadline {
				cancel()
				ctx, cancel = context.WithTimeout(t.Context(), time.Minute)
			}
			if tc.expired {
				cancel()
				ctx, cancel = context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
			}
			defer cancel()
			if tc.cancelled {
				cancel()
			}
			recorder := &pingHandlerRecorder{Connection: conn}
			err = ex.websocketFuturesConnectPrivate(ctx, recorder)
			assert.Equal(t, tc.reads, requests.Load(), "the contracts' details should be read only when none are held and the context allows")
			if tc.err != nil {
				assert.ErrorIs(t, err, tc.err, "websocketFuturesConnectPrivate should return why the connection is not dialled")
				assert.False(t, conn.IsConnected(), "the connection should not be dialled")
				assert.Zero(t, upgrades.Load(), "the server should not be reached")
				assert.Empty(t, recorder.pings, "no ping should be set up")
				return
			}
			require.NoError(t, err, "websocketFuturesConnectPrivate must not error")
			assert.True(t, conn.IsConnected(), "the connection given should be dialled")
			assert.EqualValues(t, 1, upgrades.Load(), "the server should be reached once")
			if offered := extensions.Load(); assert.NotNil(t, offered, "the server should see the upgrade request") {
				assert.Contains(t, *offered, "permessage-deflate", "the connection should offer compression")
			}
			assert.Equal(t, []websocket.PingHandler{{MessageType: gws.TextMessage, Message: []byte(`{"method":"ping"}`), Delay: 15 * time.Second}}, recorder.pings,
				"the venue's ping should be set up, as it closes a connection which has not pinged within a minute")
			// The server keeps the first data message it reads until the test takes it, and reads in order, so
			// a message the connect sent would be taken here ahead of this one
			require.NoError(t, conn.SendRawMessage(t.Context(), request.Unset, gws.TextMessage, []byte("after the connect")), "SendRawMessage must not error")
			select {
			case msg := <-received:
				assert.Equal(t, "after the connect", string(msg), "no message should be sent by the connect, as the subscriber logs in")
			case <-time.After(localVenueWait):
				require.FailNow(t, "the server must read the message sent after the connect")
			}
		})
	}

	t.Run("a server that outlasts the context's deadline", func(t *testing.T) {
		t.Parallel()
		ex := newPrivateTestExchange(t, futuresHandler(t))
		var contracts []*FuturesContractResponse
		require.NoError(t, json.Unmarshal([]byte(futuresContractsReply), &contracts), "the contracts must decode")
		ex.storeFuturesContracts(contracts)
		// The server withholds the upgrade until the request ends or five seconds pass, so that the context's deadline
		// should end the dial first, and a dial ignoring its context fails rather than hangs
		server := httptest.NewTestServer(t, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
		}))
		server.Start()
		conn, err := ex.Websocket.CreateTestConnection(futuresPrivateConnection)
		require.NoError(t, err, "CreateTestConnection must not error")
		conn.SetURL("ws" + strings.TrimPrefix(server.URL, "http"))
		start := time.Now()
		ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
		defer cancel()
		err = ex.websocketFuturesConnectPrivate(ctx, conn)
		elapsed := time.Since(start)
		var timeout net.Error
		require.ErrorAs(t, err, &timeout, "websocketFuturesConnectPrivate must return why the dial ended")
		assert.True(t, timeout.Timeout(), "the dial should end with a timeout")
		assert.GreaterOrEqual(t, elapsed, 1500*time.Millisecond, "the dial should last until the context's deadline")
	})
}

func TestWebsocketFuturesConnectUnservedSubscription(t *testing.T) { //nolint:tparallel // Other tests running beside it could run out its connections' reply limits, so only its cases run in parallel
	for _, pairs := range []currency.Pairs{{futuresTradablePair}, {futuresTradablePair, futuresInversePair}} {
		t.Run(pairs.Join(), func(t *testing.T) {
			t.Parallel()
			ex := newFuturesWebsocketTestExchange(t)
			require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Futures, pairs, true), "StorePairs must not error")
			err := connectFuturesVenue(t, ex, new(futuresVenue), subscription.List{
				{Enabled: true, Asset: asset.Futures, Channel: subscription.TickerChannel},
				{Enabled: true, Asset: asset.Futures, Channel: subscription.CandlesChannel, Interval: kline.TenMin},
			})
			require.ErrorIs(t, err, websocket.ErrSubscriptionPartial, "Connect must report the subscription the venue does not serve")
			assert.ErrorIs(t, err, kline.ErrUnsupportedInterval, "Connect should say why the venue does not serve it")
			assert.True(t, ex.Websocket.IsConnected(), "the websocket should stay connected for the subscriptions the venue serves")
			assert.Len(t, ex.Websocket.GetSubscriptions(), len(pairs), "the futures ticker should be subscribed for each contract")
		})
	}
}

func TestMigratedSubscriptionsCoverFutures(t *testing.T) {
	t.Parallel()
	var saved map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(configversion.SavedConfig(t, configversion.Number(t, new(migration.Version))-1), &saved), "Unmarshal must decode the saved config")
	var exchanges []map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(saved["exchanges"], &exchanges), "Unmarshal must decode the saved exchanges")
	i := slices.IndexFunc(exchanges, func(e map[string]json.RawMessage) bool {
		var name string
		return json.Unmarshal(e["name"], &name) == nil && strings.EqualFold(name, "MEXC")
	})
	require.NotEqual(t, -1, i, "the saved config must hold MEXC")
	var features map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(exchanges[i]["features"], &features), "Unmarshal must decode MEXC's features")
	// Give MEXC the spot defaults saved before the migration, beside a disabled subscription which names no default
	spotDefaults := slices.DeleteFunc(defaultSubscriptions.Clone(), func(s *subscription.Subscription) bool { return s.Asset != asset.Spot })
	previous, err := json.Marshal(spotDefaults)
	require.NoError(t, err, "Marshal must encode the spot defaults")
	features["subscriptions"] = json.RawMessage(strings.TrimSuffix(string(previous), "]") +
		`,{"enabled":false,"channel":"public.bookTicker.batch.v3.api.pb","asset":"spot"}]`)
	exchanges[i]["features"], err = json.Marshal(features)
	require.NoError(t, err, "Marshal must encode MEXC's features")
	saved["exchanges"], err = json.Marshal(exchanges)
	require.NoError(t, err, "Marshal must encode the saved exchanges")
	data, err := json.Marshal(saved)
	require.NoError(t, err, "Marshal must encode the saved config")
	path := filepath.Join(t.TempDir(), "config.json")
	require.NoError(t, os.WriteFile(path, data, 0o600), "WriteFile must save the config")

	var cfg config.Config
	require.NoError(t, cfg.ReadConfigFromFile(path, true), "ReadConfigFromFile must upgrade the saved config")
	exchCfg, err := cfg.GetExchangeConfig("MEXC")
	require.NoError(t, err, "GetExchangeConfig must find MEXC")
	ex := new(Exchange)
	require.NoError(t, testexch.SetupWithConfig(ex, func(c *config.Exchange) { *c = *exchCfg }), "SetupWithConfig must accept the upgraded config")
	assert.Len(t, ex.Config.Features.Subscriptions, len(defaultSubscriptions)+1, "the upgraded config should hold every default and the disabled subscription")

	public, err := ex.generateFuturesPublicSubscriptions(t.Context())
	require.NoError(t, err, "generateFuturesPublicSubscriptions must not error")
	got := make([]string, 0, len(public))
	for _, s := range public {
		got = append(got, s.QualifiedChannel)
	}
	assert.ElementsMatch(t, []string{
		"ticker@BTC_USDT", "ticker@ETH_USDT",
		"depth.full@BTC_USDT@20", "depth.full@ETH_USDT@20",
		"deal@BTC_USDT", "deal@ETH_USDT",
		"kline@BTC_USDT@Min15", "kline@ETH_USDT@Min15",
	}, got, "the upgraded config should subscribe to every public futures channel for each enabled contract")
	ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
	private, err := ex.generateFuturesPrivateSubscriptions(t.Context())
	require.NoError(t, err, "generateFuturesPrivateSubscriptions must not error")
	got = got[:0]
	for _, s := range private {
		got = append(got, s.QualifiedChannel)
	}
	assert.ElementsMatch(t, []string{futuresChannelOrder, futuresChannelOrderDeal, futuresChannelAsset, futuresChannelPosition}, got,
		"the upgraded config should subscribe to every private futures channel once")
	spot, err := ex.generatePublicSubscriptions(t.Context())
	require.NoError(t, err, "generatePublicSubscriptions must not error")
	for _, s := range spot {
		assert.NotContainsf(t, s.QualifiedChannel, "bookTicker.batch", "the disabled subscription should not subscribe, but %s does", s.QualifiedChannel)
	}
}

// TestExampleConfigLeavesFuturesOff is an integration test of the shipped example config: while the websocket manager
// can't dial a futures connection it keeps spot's private one closed, and it dials neither without subscriptions
func TestExampleConfigLeavesFuturesOff(t *testing.T) {
	// Serial: other tests running beside it could run out its connection's reply limit
	root, err := testutils.RootPathFromCWD()
	require.NoError(t, err, "RootPathFromCWD must not error")
	var cfg config.Config
	require.NoError(t, cfg.ReadConfigFromFile(filepath.Join(root, "config_example.json"), true), "ReadConfigFromFile must read the example config")
	require.NoError(t, cfg.CheckExchangeConfigValues(), "CheckExchangeConfigValues must accept the example config")
	example, err := cfg.GetExchangeConfig("MEXC")
	require.NoError(t, err, "GetExchangeConfig must find MEXC")
	venue := &listenKeyVenue{listenKeys: func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"listenKey":"key-minted"}`))
	}}
	ex := newLocalVenueExchange(t, venue, func(exchConf *config.Exchange) { *exchConf = *example })

	// A refresh that has to change a disabled asset's enabled pairs, as one that no longer lists them does, turns it on
	require.NoError(t, ex.UpdatePairs(coinPairs(1), asset.Futures, false), "UpdatePairs must not error")
	require.ErrorIs(t, ex.CurrencyPairs.IsAssetEnabled(asset.Futures), asset.ErrNotEnabled, "futures must stay off")
	// Subscribed at two a second, spot's public channels would take most of the test's time
	ex.Features.Subscriptions = slices.DeleteFunc(ex.Features.Subscriptions.Clone(), func(s *subscription.Subscription) bool { return s.Asset == asset.Spot && !s.Authenticated })
	require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must not error")
	assert.Equal(t, []string{"key-minted"}, venue.dialled(), "only spot's private connection should be dialled")
	assert.ElementsMatch(t, []string{"spot@" + channelPrivateOrdersAPI, "spot@" + channelPrivateDealsV3, "spot@" + channelAccountV3}, venue.subscribed(), "spot's orders, fills and balances should be subscribed")
}

// futuresVenue is a mock futures websocket venue. It acknowledges subscriptions and logins, refuses the contract or API
// key it is told to, and a marker request's symbol, as no contract has it, and answers an unsubscription only to refuse
// one. It pushes a binary frame after a subscription to a channel and contract it holds one for, as the venue pushes
// market data as protobuf, and beforeLogin ahead of its reply to an accepted login, and records what it is sent, apart
// from pings read once connectFuturesVenue has had it open for 10 seconds
type futuresVenue struct {
	refuse string
	// opened is when connectFuturesVenue opened the venue, zero for one dialled without it
	opened time.Time
	// pushes holds the frame pushed after a subscription, by its method and contract
	pushes      map[string][]byte
	beforeLogin string
	// atLogin is called when a login is accepted, before anything is written
	atLogin func()
	mu      sync.Mutex
	conn    *gws.Conn
	sent    []string
	// requests holds each recorded request's method and parameters as the venue reads them
	requests []string
	// loggedInConns holds each connection whose login was accepted, as the venue pushes the private channels to each
	loggedInConns []*gws.Conn
}

// delist makes the venue refuse a contract from now on, as it does one it no longer lists
func (v *futuresVenue) delist(symbol string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.refuse = symbol
}

// write sends a text frame, one at a time
func (v *futuresVenue) write(conn *gws.Conn, frame string) error {
	return v.writeMessage(conn, gws.TextMessage, []byte(frame))
}

// writeMessage sends a frame of a websocket message type, one at a time
func (v *futuresVenue) writeMessage(conn *gws.Conn, messageType int, frame []byte) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.conn = conn
	return conn.WriteMessage(messageType, frame)
}

// push sends a frame to the connection the venue last wrote to
func (v *futuresVenue) push(t *testing.T, frame string) {
	t.Helper()
	v.mu.Lock()
	defer v.mu.Unlock()
	require.NotNil(t, v.conn, "the venue must have a connection to push to")
	require.NoError(t, v.conn.WriteMessage(gws.TextMessage, []byte(frame)), "the venue must push the frame")
}

// pushLoggedIn sends a frame to every logged-in connection, as the venue pushes the private channels to each
func (v *futuresVenue) pushLoggedIn(t *testing.T, frame string) {
	t.Helper()
	v.mu.Lock()
	defer v.mu.Unlock()
	require.NotEmpty(t, v.loggedInConns, "the venue must have a logged-in connection to push to")
	for _, conn := range v.loggedInConns {
		require.NoError(t, conn.WriteMessage(gws.TextMessage, []byte(frame)), "the venue must push the frame")
	}
}

// loggedIn returns the connections whose login the venue accepted
func (v *futuresVenue) loggedIn() []*gws.Conn {
	v.mu.Lock()
	defer v.mu.Unlock()
	return slices.Clone(v.loggedInConns)
}

// methods returns the methods of the requests the venue has recorded
func (v *futuresVenue) methods() []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return slices.Clone(v.sent)
}

// requested returns the requests the venue has recorded
func (v *futuresVenue) requested() []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return slices.Clone(v.requests)
}

// handle answers a request sent to the venue
func (v *futuresVenue) handle(_ testing.TB, msg []byte, conn *gws.Conn) error {
	var req struct {
		Method string          `json:"method"`
		Param  json.RawMessage `json:"param"`
	}
	if err := json.Unmarshal(msg, &req); err != nil {
		return err
	}
	v.mu.Lock()
	// A connection owes a ping every 15 seconds, which a test can outlast while many tests run at once
	if req.Method != "ping" || v.opened.IsZero() || time.Since(v.opened) < 10*time.Second {
		v.sent = append(v.sent, req.Method)
		v.requests = append(v.requests, req.Method+" "+string(req.Param))
	}
	refuse := v.refuse
	v.mu.Unlock()
	switch {
	case req.Method == "ping":
		return v.write(conn, `{"channel":"pong","data":1792842501046,"ts":1792842501046}`)
	case strings.HasPrefix(req.Method, futuresUnsubscribePrefix):
		var params WebsocketFuturesChannelParams
		if err := json.Unmarshal(req.Param, &params); err != nil {
			return err
		}
		if params.Symbol == refuse {
			return v.write(conn, `{"channel":"rs.error","data":"Contract [`+params.Symbol+`] not exists","ts":1792842495741}`)
		}
		return nil
	case req.Method == futuresMethodLogin:
		var login WebsocketFuturesLoginParams
		if err := json.Unmarshal(req.Param, &login); err != nil {
			return err
		}
		mac, err := crypto.GetHMAC(crypto.HashSHA256, []byte(login.APIKey+login.RequestTime), []byte("test-secret"))
		if err != nil {
			return err
		}
		if login.APIKey != "test-key" || login.Signature != hex.EncodeToString(mac) || login.APIKey == refuse {
			return v.write(conn, `{"channel":"rs.error","data":"Apikey doesn't exist!","ts":1792842495741}`)
		}
		if v.atLogin != nil {
			v.atLogin()
		}
		v.mu.Lock()
		v.loggedInConns = append(v.loggedInConns, conn)
		v.mu.Unlock()
		if v.beforeLogin != "" {
			if err := v.write(conn, v.beforeLogin); err != nil {
				return err
			}
		}
		return v.write(conn, `{"channel":"rs.login","data":"success","ts":"1587442022003"}`)
	case strings.HasPrefix(req.Method, futuresSubscribePrefix):
		var params WebsocketFuturesChannelParams
		if err := json.Unmarshal(req.Param, &params); err != nil {
			return err
		}
		if params.Symbol == refuse || strings.HasPrefix(params.Symbol, futuresResyncMarkerPrefix) {
			return v.write(conn, `{"channel":"rs.error","data":"Contract [`+params.Symbol+`] not exists","ts":1792842495741}`)
		}
		if err := v.write(conn, `{"channel":"rs.`+req.Method+`","data":"success","ts":1792842495741}`); err != nil {
			return err
		}
		if push, ok := v.pushes[req.Method+" "+params.Symbol]; ok {
			return v.writeMessage(conn, gws.BinaryMessage, push)
		}
		return nil
	}
	return v.write(conn, `{"channel":"rs.error","data":"Not support method","ts":1792842495741}`)
}

// connectFuturesVenue connects an exchange's futures websocket connections to a mock venue, subscribing to subs
func connectFuturesVenue(t *testing.T, ex *Exchange, venue *futuresVenue, subs subscription.List) error {
	t.Helper()
	venue.opened = time.Now()
	server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mockws.WsMockUpgrader(t, w, r, venue.handle)
	}))
	// The exchange's connector dials with its own dialer, which reaches a listening server only
	server.Start()
	require.NoError(t, ex.Websocket.SetAllConnectionURLs("ws"+strings.TrimPrefix(server.URL, "http")), "SetAllConnectionURLs must not error")
	ex.Features.Subscriptions = subs
	t.Cleanup(func() {
		if ex.Websocket.IsConnected() {
			shutDownWebsocket(t, ex)
		}
		// Disabled too, or the connection monitor goes on redialling the closed venue after the test
		assert.NoError(t, ex.Websocket.Disable(), "Disable should not error")
	})
	// The connection monitors outlive a cancelled context by reconnecting with it, so the connection is shut down by
	// the cleanup rather than by the test's context
	return ex.Websocket.Connect(context.WithoutCancel(t.Context()))
}

func TestWebsocketFuturesSubscribe(t *testing.T) { //nolint:tparallel // Other tests running beside it could run out its connections' reply limits, so only its cases run in parallel
	ex := newFuturesWebsocketTestExchange(t)
	venue := &futuresVenue{pushes: map[string][]byte{"sub.ticker BTC_USDT": futuresPush(t, futuresTickerPush), "sub.depth.full BTC_USDT": futuresPush(t, futuresDepthPush)}}
	require.NoError(t, connectFuturesVenue(t, ex, venue, subscription.List{
		{Enabled: true, Asset: asset.Futures, Channel: subscription.TickerChannel},
		{Enabled: true, Asset: asset.Futures, Channel: subscription.OrderbookChannel, Levels: 5},
	}), "Connect must not error")

	subs := ex.Websocket.GetSubscriptions()
	got := make([]string, 0, len(subs))
	for _, s := range subs {
		assert.Equalf(t, subscription.SubscribedState, s.State(), "%s should be subscribed", s.QualifiedChannel)
		got = append(got, s.QualifiedChannel)
	}
	require.ElementsMatch(t, []string{"ticker@BTC_USDT", "ticker@BTC_USD", "depth.full@BTC_USDT@5", "depth.full@BTC_USD@5"}, got, "every acknowledged subscription must be recorded")
	assert.ElementsMatch(t, []string{
		`sub.ticker {"symbol":"BTC_USDT"}`, `sub.ticker {"symbol":"BTC_USD"}`,
		`sub.depth.full {"symbol":"BTC_USDT","limit":5}`, `sub.depth.full {"symbol":"BTC_USD","limit":5}`,
	}, venue.requested(), "each subscription should be requested once, for its own contract")

	require.Eventually(t, func() bool {
		_, err := orderbook.Get(ex.Name, futuresTradablePair, asset.Futures)
		return err == nil
	}, localVenueWait, 10*time.Millisecond, "the pushed book must be loaded")
	tick, err := ticker.GetTicker(ex.Name, futuresTradablePair, asset.Futures)
	require.NoError(t, err, "the pushed ticker must be stored")
	assert.Equal(t, futuresTickerPushPrice(ex.Name), tick, "the pushed ticker should be stored")

	conn, err := ex.Websocket.GetConnection(futuresPublicConnection)
	require.NoError(t, err, "GetConnection must not error")
	method, _, err := futuresChannelRequest(subs[0])
	require.NoError(t, err, "futuresChannelRequest must not error")
	require.NoError(t, ex.Websocket.UnsubscribeChannels(t.Context(), conn, subs[:1]), "UnsubscribeChannels must not error")
	assert.Len(t, ex.Websocket.GetSubscriptions(), 3, "the unsubscribed channel should be removed")
	require.Eventually(t, func() bool {
		return slices.Contains(venue.methods(), futuresUnsubscribePrefix+method)
	}, localVenueWait, 10*time.Millisecond, "the unsubscription must reach the venue")

	for _, tc := range []struct {
		name string
		sub  *subscription.Subscription
		exp  []string
	}{
		{
			name: "trades subscribed and unsubscribed with merging off",
			sub:  &subscription.Subscription{Enabled: true, Asset: asset.Futures, Channel: subscription.AllTradesChannel, Pairs: currency.Pairs{futuresTradablePair}},
			exp:  []string{`sub.deal {"symbol":"BTC_USDT","reduce":false}`, `unsub.deal {"symbol":"BTC_USDT","reduce":false}`, `sub.ticker {"symbol":"gct-resync-1"}`},
		},
		{
			name: "a book subscribed and unsubscribed with its depth",
			sub:  &subscription.Subscription{Enabled: true, Asset: asset.Futures, Channel: subscription.OrderbookChannel, Pairs: currency.Pairs{futuresTradablePair}, Levels: 5},
			exp:  []string{`sub.depth.full {"symbol":"BTC_USDT","limit":5}`, `unsub.depth.full {"symbol":"BTC_USDT","limit":5}`, `sub.ticker {"symbol":"gct-resync-1"}`},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newFuturesWebsocketTestExchange(t)
			venue := &futuresVenue{}
			require.NoError(t, connectFuturesVenue(t, ex, venue, subscription.List{tc.sub}), "Connect must not error")
			conn, err := ex.Websocket.GetConnection(futuresPublicConnection)
			require.NoError(t, err, "GetConnection must not error")
			require.NoError(t, ex.Websocket.UnsubscribeChannels(t.Context(), conn, ex.Websocket.GetSubscriptions()), "UnsubscribeChannels must not error")
			require.Eventually(t, func() bool { return len(venue.requested()) == len(tc.exp) }, localVenueWait, 10*time.Millisecond, "the unsubscription must reach the venue")
			assert.Equal(t, tc.exp, venue.requested(), "the contract should be subscribed and unsubscribed with the same parameters, followed by the unsubscription's marker")
		})
	}

	t.Run("a subscription the venue can't take leaves the next one sent", func(t *testing.T) {
		t.Parallel()
		ex := newFuturesWebsocketTestExchange(t)
		conn := &futuresReplyConnection{reply: []byte(`{"channel":"rs.sub.ticker","data":"success","ts":1792842495741}`)}
		pairs := currency.Pairs{futuresTradablePair}
		unserved := &subscription.Subscription{Enabled: true, Asset: asset.Futures, Channel: subscription.CandlesChannel, Pairs: pairs, Interval: kline.TenMin, QualifiedChannel: "kline@BTC_USDT@Min10"}
		served := &subscription.Subscription{Enabled: true, Asset: asset.Futures, Channel: subscription.TickerChannel, Pairs: pairs, QualifiedChannel: "ticker@BTC_USDT"}
		err := ex.WebsocketFuturesSubscribe(t.Context(), conn, subscription.List{unserved, served})
		assert.ErrorIs(t, err, kline.ErrUnsupportedInterval, "the subscription the venue can't take should be reported")
		assert.Equal(t, []*WebsocketFuturesRequest{{Method: "sub.ticker", Param: &WebsocketFuturesChannelParams{Symbol: "BTC_USDT"}}}, conn.sent, "only the next subscription should be sent")
		assert.Equal(t, subscription.List{served}, ex.Websocket.GetSubscriptions(), "only the subscription sent should be recorded")
	})

	t.Run("each subscription after one that fails is sent", func(t *testing.T) {
		t.Parallel()
		ex := newFuturesWebsocketTestExchange(t)
		conn := &futuresReplyConnection{reply: []byte(`{"channel":"rs.sub.ticker","data":"success","ts":1792842495741}`)}
		subs := subscription.List{
			{Enabled: true, Asset: asset.Futures, Channel: subscription.TickerChannel},
			{Enabled: true, Asset: asset.Futures, Channel: subscription.TickerChannel, Pairs: currency.Pairs{futuresTradablePair}, QualifiedChannel: "ticker@BTC_USDT"},
			{Enabled: true, Asset: asset.Futures, Channel: subscription.TickerChannel, Pairs: currency.Pairs{futuresInversePair}, QualifiedChannel: "ticker@BTC_USD"},
		}
		assert.ErrorIs(t, ex.WebsocketFuturesSubscribe(t.Context(), conn, subs), subscription.ErrNotSinglePair, "the subscription without a pair should be reported")
		assert.Equal(t, []*WebsocketFuturesRequest{
			{Method: "sub.ticker", Param: &WebsocketFuturesChannelParams{Symbol: "BTC_USDT"}},
			{Method: "sub.ticker", Param: &WebsocketFuturesChannelParams{Symbol: "BTC_USD"}},
		}, conn.sent, "both subscriptions after it should be sent")
		assert.ElementsMatch(t, subs[1:], ex.Websocket.GetSubscriptions(), "both should be recorded")
	})

	t.Run("subscriptions that fail are each reported and leave the next one sent", func(t *testing.T) {
		t.Parallel()
		ex := newFuturesWebsocketTestExchange(t)
		venue := &futuresVenue{refuse: "BTC_USD"}
		conn := dialFuturesTestVenue(t, ex, venue.handle)
		pairs := currency.Pairs{futuresTradablePair}
		unpaired := &subscription.Subscription{Enabled: true, Asset: asset.Futures, Channel: subscription.TickerChannel}
		unserved := &subscription.Subscription{Enabled: true, Asset: asset.Futures, Channel: subscription.CandlesChannel, Pairs: pairs, Interval: kline.TenMin, QualifiedChannel: "kline@BTC_USDT@Min10"}
		refused := &subscription.Subscription{Enabled: true, Asset: asset.Futures, Channel: subscription.TickerChannel, Pairs: currency.Pairs{futuresInversePair}, QualifiedChannel: "ticker@BTC_USD"}
		served := &subscription.Subscription{Enabled: true, Asset: asset.Futures, Channel: subscription.TickerChannel, Pairs: pairs, QualifiedChannel: "ticker@BTC_USDT"}
		err := ex.WebsocketFuturesSubscribe(t.Context(), conn, subscription.List{unpaired, unserved, refused, served})
		assert.ErrorIs(t, err, subscription.ErrNotSinglePair, "the subscription without a pair should be reported")
		assert.ErrorIs(t, err, kline.ErrUnsupportedInterval, "the subscription the venue can't take should be reported")
		assert.ErrorIs(t, err, errFuturesWebsocketRejected, "the subscription the venue refuses should be reported")
		assert.ErrorIs(t, err, websocket.ErrSubscriptionFailure, "the subscription the venue refuses should be reported as failed")
		assert.Equal(t, []string{`sub.ticker {"symbol":"BTC_USD"}`, `sub.ticker {"symbol":"BTC_USDT"}`}, venue.requested(), "each subscription that can be requested should be sent, the one the venue refuses included")
		assert.Equal(t, subscription.List{served}, ex.Websocket.GetSubscriptions(), "only the subscription accepted should be recorded")
		assert.ErrorIs(t, ex.WebsocketFuturesSubscribe(t.Context(), conn, subscription.List{served.Clone()}), subscription.ErrDuplicate, "a subscription already recorded should be reported")
	})

	t.Run("a JSON acknowledgement followed by a binary ticker", func(t *testing.T) {
		t.Parallel()
		ex := newFuturesWebsocketTestExchange(t)
		venue := &futuresVenue{pushes: map[string][]byte{"sub.ticker BTC_USDT": futuresPush(t, futuresTickerPush)}}
		require.NoError(t, connectFuturesVenue(t, ex, venue, subscription.List{
			{Enabled: true, Asset: asset.Futures, Channel: subscription.TickerChannel, Pairs: currency.Pairs{futuresTradablePair}},
		}), "Connect must not error")
		assert.Equal(t, []string{"sub.ticker"}, venue.methods(), "the one subscription should be requested")

		tick, ok := relayed(t, ex).(*ticker.Price)
		require.True(t, ok, "the pushed ticker must be relayed")
		assert.Equal(t, futuresTickerPushPrice(ex.Name), tick, "the relayed ticker should be the push's")
		stored, err := ticker.GetTicker(ex.Name, futuresTradablePair, asset.Futures)
		require.NoError(t, err, "the pushed ticker must be stored")
		assert.Equal(t, tick, stored, "the stored ticker should be the relayed one")
	})

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		live := newLiveWebsocketExchange(t, livePublic)
		live.SetSaveTradeDataStatus(false)
		live.SetTradeFeedStatus(true)
		conn, err := live.Websocket.GetConnection(futuresPublicConnection)
		require.NoError(t, err, "GetConnection must not error")
		pairs := currency.Pairs{futuresTradablePair}
		subs := subscription.List{
			{Enabled: true, Asset: asset.Futures, Channel: subscription.TickerChannel, Pairs: pairs, QualifiedChannel: "ticker@BTC_USDT"},
			{Enabled: true, Asset: asset.Futures, Channel: subscription.AllTradesChannel, Pairs: pairs, QualifiedChannel: "deal@BTC_USDT"},
			{Enabled: true, Asset: asset.Futures, Channel: subscription.OrderbookChannel, Pairs: pairs, Levels: 5, QualifiedChannel: "depth.full@BTC_USDT@5"},
			{Enabled: true, Asset: asset.Futures, Channel: subscription.CandlesChannel, Pairs: pairs, Interval: kline.OneMin, QualifiedChannel: "kline@BTC_USDT@Min1"},
		}
		require.NoError(t, live.WebsocketFuturesSubscribe(t.Context(), conn, subs), "WebsocketFuturesSubscribe must subscribe on the venue")
		for _, s := range subs {
			assert.Equalf(t, subscription.SubscribedState, s.State(), "%s should be subscribed once the venue acknowledges it", s.QualifiedChannel)
		}

		// The venue pushes each channel of a busy contract within seconds; a book is loaded rather than relayed
		var (
			tick       *ticker.Price
			trades     []trade.Data
			candle     *kline.Item
			bookLoaded bool
		)
		deadline := time.After(30 * time.Second)
		poll := time.NewTicker(50 * time.Millisecond)
		defer poll.Stop()
		for tick == nil || len(trades) == 0 || candle == nil || !bookLoaded {
			select {
			case p := <-live.Websocket.DataHandler.C:
				switch d := p.Data.(type) {
				case error:
					require.NoError(t, d, "each push must be handled")
				case *ticker.Price:
					tick = d
				case []trade.Data:
					trades = d
				case kline.Item:
					candle = &d
				}
			case <-poll.C:
				_, err := orderbook.Get(live.Name, futuresTradablePair, asset.Futures)
				bookLoaded = err == nil
			case <-deadline:
				require.FailNowf(t, "each channel must be handled", "ticker %t, trades %t, candle %t, book %t", tick != nil, len(trades) != 0, candle != nil, bookLoaded)
			}
		}
		assert.Equal(t, futuresTradablePair, tick.Pair, "the relayed ticker should be the subscribed contract's")
		assert.Positive(t, tick.Last, "the relayed ticker should carry a last price")
		_, err = ticker.GetTicker(live.Name, futuresTradablePair, asset.Futures)
		assert.NoError(t, err, "the pushed ticker should be stored")
		assert.NotEmpty(t, trades[0].TID, "a trade pushed with merging off should carry its trade ID")
		assert.Positive(t, trades[0].Amount, "a relayed trade should carry its amount")
		assert.Equal(t, kline.OneMin, candle.Interval, "the relayed candle should be of the subscribed interval")
		require.NoError(t, live.WebsocketFuturesUnsubscribe(t.Context(), conn, subs), "WebsocketFuturesUnsubscribe must not error")
	})
}

func TestWebsocketFuturesSubscribeRefused(t *testing.T) {
	// Serial: other tests running beside it could run out its connections' reply limits
	ex := newFuturesWebsocketTestExchange(t)
	venue := &futuresVenue{refuse: "BTC_USD"}
	err := connectFuturesVenue(t, ex, venue, subscription.List{{Enabled: true, Asset: asset.Futures, Channel: subscription.TickerChannel}})
	require.ErrorIs(t, err, errFuturesWebsocketRejected, "a refused subscription must be reported")
	require.ErrorIs(t, err, websocket.ErrSubscriptionFailure, "a refused subscription must fail the subscription")

	subs := ex.Websocket.GetSubscriptions()
	require.Len(t, subs, 1, "only the accepted subscription must be recorded")
	assert.Equal(t, "ticker@BTC_USDT", subs[0].QualifiedChannel, "the accepted subscription should be recorded")
}

func TestWebsocketFuturesUnsubscribeRefused(t *testing.T) {
	// Serial: other tests running beside it could run out its connections' reply limits
	ex := newFuturesWebsocketTestExchange(t)
	venue := new(futuresVenue)
	require.NoError(t, connectFuturesVenue(t, ex, venue, subscription.List{{Enabled: true, Asset: asset.Futures, Channel: subscription.TickerChannel}}), "Connect must not error")
	conn, err := ex.Websocket.GetConnection(futuresPublicConnection)
	require.NoError(t, err, "GetConnection must not error")
	var delisted subscription.List
	for _, s := range ex.Websocket.GetSubscriptions() {
		if s.QualifiedChannel == "ticker@BTC_USD" {
			delisted = append(delisted, s)
		}
	}
	require.Len(t, delisted, 1, "the subscription to the contract to delist must be recorded")

	// The venue refuses to unsubscribe from a contract it no longer lists, and the refusal comes before the reply to a
	// subscription sent after it on the connection
	venue.delist("BTC_USD")
	require.NoError(t, ex.Websocket.UnsubscribeChannels(t.Context(), conn, delisted), "UnsubscribeChannels must not error when the venue holds no such subscription")
	next := &subscription.Subscription{Enabled: true, Asset: asset.Futures, Channel: subscription.AllTradesChannel, Pairs: currency.Pairs{futuresTradablePair}, QualifiedChannel: "deal@BTC_USDT"}
	require.NoError(t, ex.Websocket.SubscribeToChannels(t.Context(), conn, subscription.List{next}), "a subscription after a refused unsubscription must be answered by its own reply")
	got := make([]string, 0, 2)
	for _, s := range ex.Websocket.GetSubscriptions() {
		assert.Equalf(t, subscription.SubscribedState, s.State(), "%s should be subscribed", s.QualifiedChannel)
		got = append(got, s.QualifiedChannel)
	}
	assert.ElementsMatch(t, []string{"ticker@BTC_USDT", "deal@BTC_USDT"}, got, "the refused unsubscription should be removed and the next subscription recorded")
	assert.Equal(t, []string{"sub.ticker", "sub.ticker", "unsub.ticker", "sub.ticker", "sub.deal"}, venue.methods(),
		"the unsubscription should be followed by a marker request before the next subscription")
	err = relayedError(t, ex)
	assert.ErrorIs(t, err, errFuturesWebsocketRejected, "the refused unsubscription should be reported")
	assert.ErrorContains(t, err, "Contract [BTC_USD]", "the refusal reported should be the unsubscription's")
}

// relayedError returns the next error relayed by an exchange's websocket
func relayedError(t *testing.T, ex *Exchange) error {
	t.Helper()
	err, ok := relayed(t, ex).(error)
	require.True(t, ok, "an error must be relayed")
	return err
}

func TestWebsocketFuturesUnsubscribe(t *testing.T) { //nolint:tparallel // Other tests running beside it could run out its connections' reply limits, so only its cases run in parallel
	tickerSubscription := func(symbol string) *subscription.Subscription {
		pair := currency.NewPairWithDelimiter(strings.TrimSuffix(symbol, "_USDT"), "USDT", currency.UnderscoreDelimiter)
		return &subscription.Subscription{Enabled: true, Asset: asset.Futures, Channel: subscription.TickerChannel, Pairs: currency.Pairs{pair}, QualifiedChannel: "ticker@" + symbol}
	}
	// serve answers a marker request with the frames given, then the marker's refusal unless told to leave it
	// unanswered, answers nothing else, and records each request's method and symbol
	serve := func(beforeMarker []string, refuseMarker bool) (mockws.WsMockFunc, func() []string) {
		var mu sync.Mutex
		var requests []string
		return func(_ testing.TB, msg []byte, conn *gws.Conn) error {
				var req struct {
					Method string                        `json:"method"`
					Param  WebsocketFuturesChannelParams `json:"param"`
				}
				if err := json.Unmarshal(msg, &req); err != nil {
					return err
				}
				mu.Lock()
				requests = append(requests, req.Method+" "+req.Param.Symbol)
				mu.Unlock()
				if !strings.HasPrefix(req.Param.Symbol, futuresResyncMarkerPrefix) {
					return nil
				}
				for _, frame := range beforeMarker {
					if err := conn.WriteMessage(gws.TextMessage, []byte(frame)); err != nil {
						return err
					}
				}
				if !refuseMarker {
					return nil
				}
				return conn.WriteMessage(gws.TextMessage, []byte(`{"channel":"rs.error","data":"Contract [`+req.Param.Symbol+`] not exists","ts":1792842495741}`))
			}, func() []string {
				mu.Lock()
				defer mu.Unlock()
				return slices.Clone(requests)
			}
	}
	const refusal = `{"channel":"rs.error","data":"Contract [BTC_USDT] not exists","ts":1792842495741}`

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		live := newLiveWebsocketExchange(t, livePublic)
		conn, err := live.Websocket.GetConnection(futuresPublicConnection)
		require.NoError(t, err, "GetConnection must not error")
		sub := tickerSubscription("ETH_USDT")
		require.NoError(t, live.WebsocketFuturesSubscribe(t.Context(), conn, subscription.List{sub}), "WebsocketFuturesSubscribe must subscribe on the venue")
		require.NoError(t, live.WebsocketFuturesUnsubscribe(t.Context(), conn, subscription.List{sub}), "WebsocketFuturesUnsubscribe must not error")
		assert.Nil(t, live.Websocket.GetSubscription(sub), "the unsubscribed channel should be removed")
		assert.NotContains(t, futuresRepliesOwed(live), conn, "the venue should answer the unsubscription's marker, so the connection owes no reply")
	})

	t.Run("nothing to send", func(t *testing.T) {
		t.Parallel()
		ex := newFuturesWebsocketTestExchange(t)
		handle, requests := serve(nil, true)
		conn := dialFuturesTestVenue(t, ex, handle)
		unpaired := tickerSubscription("BTC_USDT")
		unpaired.Pairs = nil
		err := ex.WebsocketFuturesUnsubscribe(t.Context(), conn, subscription.List{unpaired})
		assert.ErrorIs(t, err, subscription.ErrNotSinglePair, "an unsubscription the venue can't take should be returned")
		assert.Empty(t, requests(), "no marker should follow when no unsubscription was sent")
	})

	t.Run("a recorded channel beside two the venue can't take and one not recorded", func(t *testing.T) {
		t.Parallel()
		ex := newFuturesWebsocketTestExchange(t)
		conn := &futuresReplyConnection{markerReplies: [][]byte{[]byte(`{"channel":"rs.error","data":"Contract [gct-resync-1] not exists","ts":1792842495741}`)}}
		sub, unrecorded := tickerSubscription("BTC_USDT"), tickerSubscription("ETH_USDT")
		unpaired := &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Futures}
		unserved := &subscription.Subscription{Channel: subscription.CandlesChannel, Asset: asset.Futures, Pairs: sub.Pairs, Interval: kline.TenMin}
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, sub, unpaired), "AddSuccessfulSubscriptions must not error")
		err := ex.WebsocketFuturesUnsubscribe(t.Context(), conn, subscription.List{unserved, unpaired, unrecorded, sub})
		assert.ErrorIs(t, err, kline.ErrUnsupportedInterval, "an unsubscription the venue can't take should be returned")
		assert.ErrorIs(t, err, subscription.ErrNotSinglePair, "a second unsubscription the venue can't take should be returned too")
		assert.ErrorIs(t, err, subscription.ErrNotFound, "an unsubscription of a channel not recorded should be returned")
		assert.Equal(t, subscription.List{unpaired}, ex.Websocket.GetSubscriptions(), "only the recorded channel that was sent should be removed")
		assert.Equal(t, []int{3}, conn.expected, "up to one reply to each channel sent, and one to the marker, should be waited for")
	})

	t.Run("an unsubscription that can't be sent", func(t *testing.T) {
		t.Parallel()
		ex := newFuturesWebsocketTestExchange(t)
		errSendFailed := errors.New("websocket connection: cannot send message")
		conn := &futuresReplyConnection{err: errSendFailed}
		sub := tickerSubscription("BTC_USDT")
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, sub), "AddSuccessfulSubscriptions must not error")
		err := ex.WebsocketFuturesUnsubscribe(t.Context(), conn, subscription.List{sub})
		assert.ErrorIs(t, err, errSendFailed, "the connection's error should be returned")
		assert.ErrorContains(t, err, "unsubscribing ticker@BTC_USDT", "the error should name the channel")
		assert.Equal(t, subscription.List{sub}, ex.Websocket.GetSubscriptions(), "a channel still subscribed at the venue should stay recorded")
		assert.Empty(t, futuresRepliesOwed(ex), "no reply should be owed for an unsubscription which was never sent")
	})

	t.Run("two unsubscriptions that can't be sent", func(t *testing.T) {
		t.Parallel()
		ex := newFuturesWebsocketTestExchange(t)
		conn := &futuresReplyConnection{err: errors.New("websocket connection: cannot send message")}
		subs := subscription.List{tickerSubscription("BTC_USDT"), tickerSubscription("ETH_USDT")}
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, subs...), "AddSuccessfulSubscriptions must not error")
		err := ex.WebsocketFuturesUnsubscribe(t.Context(), conn, subs)
		for _, s := range subs {
			assert.ErrorContains(t, err, "unsubscribing "+s.QualifiedChannel, "the error should name each channel")
		}
	})

	t.Run("holds its own connection's lock alone", func(t *testing.T) {
		t.Parallel()
		ex := newFuturesWebsocketTestExchange(t)
		waitingHandle, waitingRequests := serve(nil, false)
		waiting := dialFuturesTestVenue(t, ex, waitingHandle)
		answeredHandle, answeredRequests := serve(nil, true)
		answered := dialFuturesTestVenue(t, ex, answeredHandle)
		waitingSub, answeredSub := tickerSubscription("BTC_USDT"), tickerSubscription("ETH_USDT")
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(waiting, waitingSub), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(answered, answeredSub), "AddSuccessfulSubscriptions must not error")
		// The waiting connection's marker goes unanswered, so its unsubscription holds that connection's lock for twice
		// the response limit, or until the test cancels it
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- ex.WebsocketFuturesUnsubscribe(ctx, waiting, subscription.List{waitingSub}) }()
		require.Eventually(t, func() bool { return len(waitingRequests()) == 2 }, localVenueWait, time.Millisecond, "the waiting connection's marker must be sent")
		require.NoError(t, ex.WebsocketFuturesUnsubscribe(t.Context(), answered, subscription.List{answeredSub}), "WebsocketFuturesUnsubscribe must not error")
		select {
		case <-done:
			assert.Fail(t, "an unsubscription on another connection should not wait for one awaiting its marker's reply")
		default:
			cancel()
			select {
			case err := <-done:
				require.NoError(t, err, "an unsubscription whose marker goes unanswered must still succeed")
			case <-time.After(time.Minute):
				require.FailNow(t, "the unsubscription must return once its context is cancelled")
			}
		}
		requests := answeredRequests()
		require.Len(t, requests, 2, "the other connection must be sent its unsubscription and a marker")
		assert.Equal(t, "unsub.ticker ETH_USDT", requests[0], "the other connection should be sent its unsubscription")
		assert.True(t, strings.HasPrefix(requests[1], "sub.ticker "+futuresResyncMarkerPrefix), "the other connection's unsubscription should be followed by its own marker")
		assert.Equal(t, map[websocket.Connection]int{waiting: 2}, futuresRepliesOwed(ex), "only the connection whose marker went unanswered should owe replies")
	})

	// A reply owed by an earlier request comes before the unsubscription's refusal and the marker's, and all are drained
	t.Run("reply owed", func(t *testing.T) {
		t.Parallel()
		ex := newFuturesWebsocketTestExchange(t)
		handle, requests := serve([]string{`{"channel":"rs.sub.ticker","data":"success","ts":1792842495741}`, refusal}, true)
		conn := dialFuturesTestVenue(t, ex, handle)
		sub := tickerSubscription("BTC_USDT")
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, sub), "AddSuccessfulSubscriptions must not error")
		ex.futuresConnectionState(conn).repliesOwed = 1
		require.NoError(t, ex.WebsocketFuturesUnsubscribe(t.Context(), conn, subscription.List{sub}), "WebsocketFuturesUnsubscribe must not error once the marker is answered")
		assert.Empty(t, futuresRepliesOwed(ex), "no reply should be owed once the marker is answered")
		assert.Empty(t, ex.Websocket.GetSubscriptions(), "the unsubscribed channel should be removed")
		assert.Equal(t, []string{"unsub.ticker BTC_USDT", "sub.ticker gct-resync-1"}, requests(), "the unsubscription should be followed by one marker")
		err := relayedError(t, ex)
		assert.ErrorIs(t, err, errFuturesWebsocketRejected, "the unsubscription's refusal should be reported")
		assert.ErrorContains(t, err, "Contract [BTC_USDT]", "the refusal reported should be the unsubscription's")
		requireNothingRelayed(t, ex)
	})

	// The marker's wait can end at its context's deadline, after the replies it waits for or with none, and each refusal
	// it read is reported all the same
	for name, beforeMarker := range map[string][]string{
		"marker unanswered":                   nil,
		"marker unanswered after a refusal":   {refusal},
		"marker unanswered after its replies": {refusal, `{"channel":"rs.sub.ticker","data":"success","ts":1792842495741}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				defer synctest.Sleep(time.Minute)
				ex := newFuturesWebsocketTestExchange(t)
				handle, requests := serve(beforeMarker, false)
				conn := dialFuturesTestVenue(t, ex, func(tb testing.TB, msg []byte, c *gws.Conn) error {
					tb.Helper()
					time.Sleep(time.Second)
					return handle(tb, msg, c)
				})
				sub := tickerSubscription("BTC_USDT")
				require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, sub), "AddSuccessfulSubscriptions must not error")
				// Leaves the rate limiter time to let the marker follow the unsubscription, within the response limit
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				done := make(chan error, 1)
				// Taken before the unsubscription starts, as a lookup waiting on a lock it holds would hang the bubble
				state := ex.futuresConnectionState(conn)
				go func() { done <- ex.WebsocketFuturesUnsubscribe(ctx, conn, subscription.List{sub}) }()
				// The venue takes a second over each of the two requests, so the marker's wait lasts past this at any rate limit
				synctest.Sleep(1500 * time.Millisecond)
				held := !state.mu.TryLock()
				if !held {
					state.mu.Unlock()
				}
				require.NoError(t, <-done, "an unsubscription whose marker goes unanswered must still succeed, leaving the replies owed")
				assert.True(t, held, "the request lock should be held until the marker's wait ends, so that no other request is sent meanwhile")
				assert.Equal(t, 2, futuresRepliesOwed(ex)[conn], "the connection should owe the unsubscription's reply and the marker's")
				assert.Empty(t, ex.Websocket.GetSubscriptions(), "the unsubscription was sent, so its channel should be removed")
				assert.Equal(t, []string{"unsub.ticker BTC_USDT", "sub.ticker gct-resync-1"}, requests(), "the unsubscription should be followed by one marker")
				if beforeMarker != nil {
					err := relayedError(t, ex)
					assert.ErrorIs(t, err, errFuturesWebsocketRejected, "a refusal the marker's wait collected should be reported")
					assert.ErrorContains(t, err, "Contract [BTC_USDT]", "the refusal reported should be the unsubscription's")
				}
				assert.ErrorIs(t, relayedError(t, ex), errFuturesWebsocketOutOfStep, "the unanswered marker should be reported")
				requireNothingRelayed(t, ex)
			})
		})
	}

	// The replies to unsubscriptions and their marker can come after the marker's wait ends; the next request then
	// drains them all before it is sent, and gets its own reply
	t.Run("replies after the marker's wait", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			defer synctest.Sleep(time.Minute)
			ex := newFuturesWebsocketTestExchange(t)
			var mu sync.Mutex
			var requests []string
			conn := dialFuturesTestVenue(t, ex, func(_ testing.TB, msg []byte, c *gws.Conn) error {
				var req struct {
					Method string                        `json:"method"`
					Param  WebsocketFuturesChannelParams `json:"param"`
				}
				if err := json.Unmarshal(msg, &req); err != nil {
					return err
				}
				mu.Lock()
				requests = append(requests, req.Method+" "+req.Param.Symbol)
				mu.Unlock()
				// Every request is answered three seconds after it is read: a listed contract's subscription is
				// acknowledged, and any other request refused
				time.Sleep(3 * time.Second)
				reply := `{"channel":"rs.error","data":"Contract [` + req.Param.Symbol + `] not exists","ts":1792842495741}`
				if req.Param.Symbol == "BTC_USDT" {
					reply = `{"channel":"rs.` + req.Method + `","data":"success","ts":1792842495741}`
				}
				return c.WriteMessage(gws.TextMessage, []byte(reply))
			})
			delisted := subscription.List{tickerSubscription("NOPE_USDT"), tickerSubscription("GONE_USDT")}
			require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, delisted...), "AddSuccessfulSubscriptions must not error")
			// Ends before the first answer, and leaves the rate limiter time to let all three requests go
			ctx, cancel := context.WithTimeout(t.Context(), 2500*time.Millisecond)
			defer cancel()
			require.NoError(t, ex.WebsocketFuturesUnsubscribe(ctx, conn, delisted), "an unsubscription whose marker's wait ends must still succeed")
			assert.Equal(t, 3, futuresRepliesOwed(ex)[conn], "the connection should owe both refusals and the marker's")
			assert.ErrorIs(t, relayedError(t, ex), errFuturesWebsocketOutOfStep, "the marker's ended wait should be reported")
			err := ex.futuresWebsocketRequest(t.Context(), conn, &WebsocketFuturesRequest{Method: "sub.deal", Param: &WebsocketFuturesChannelParams{Symbol: "BTC_USDT"}})
			require.NoError(t, err, "the next request must be answered by its own reply once the replies owed are drained")
			assert.Empty(t, futuresRepliesOwed(ex), "no reply should be owed once a marker is answered")
			// The refusals drained are reported, and the earlier marker's refusal, drained with them, is not
			for _, symbol := range []string{"NOPE_USDT", "GONE_USDT"} {
				err := relayedError(t, ex)
				assert.ErrorIsf(t, err, errFuturesWebsocketRejected, "the refused unsubscription from %s should be reported", symbol)
				assert.ErrorContainsf(t, err, "Contract ["+symbol+"]", "the refusal reported should be %s's", symbol)
			}
			requireNothingRelayed(t, ex)
			mu.Lock()
			defer mu.Unlock()
			assert.Equal(t, []string{"unsub.ticker NOPE_USDT", "unsub.ticker GONE_USDT", "sub.ticker gct-resync-1", "sub.ticker gct-resync-2", "sub.deal BTC_USDT"}, requests,
				"the next request should be sent after one marker drains the replies owed")
		})
	})

	t.Run("refuses a nil connection", func(t *testing.T) {
		t.Parallel()
		ended, cancel := context.WithCancel(t.Context())
		cancel()
		for name, conn := range map[string]websocket.Connection{"nil interface": nil, "typed nil": (*futuresReplyConnection)(nil)} {
			for state, ctx := range map[string]context.Context{"live context": t.Context(), "ended context": ended} {
				for list, subs := range map[string]subscription.List{"nothing to unsubscribe": nil, "one subscription": {tickerSubscription("BTC_USDT")}} {
					for held, holder := range nilConnectionStateHolders() {
						t.Run(name+", "+state+", "+list+", "+held, func(t *testing.T) {
							t.Parallel()
							ex := newFuturesWebsocketTestExchange(t)
							other := holder(t, ex)
							var heldState *futuresConnection
							if other != nil {
								heldState = ex.futuresConnectionState(other)
								heldState.repliesOwed++
							}
							assert.ErrorIs(t, ex.WebsocketFuturesUnsubscribe(ctx, conn, subs), common.ErrNilPointer, "WebsocketFuturesUnsubscribe should refuse the connection")
							states := futuresRequestStates(ex)
							if other != nil {
								assert.Len(t, states, 1, "a refused connection should leave only the request state already held")
								assert.Same(t, heldState, states[other], "a refused connection should leave the held request state, and so its request lock, in place")
								assert.Equal(t, 1, heldState.repliesOwed, "a refused connection should leave the reply the other connection owes")
							} else {
								assert.Empty(t, states, "a refused connection should leave no request state for a later request to read")
							}
						})
					}
				}
			}
		}
	})
}

func TestReportFuturesWebsocketError(t *testing.T) {
	t.Parallel()
	ex := newFuturesWebsocketTestExchange(t)
	ex.Websocket.DataHandler = stream.NewRelay(1)
	relayedFirst := errors.New("relayed")
	ex.reportFuturesWebsocketError(t.Context(), relayedFirst)
	// The relay is full, so the next error is logged rather than relayed, without waiting for room
	ex.reportFuturesWebsocketError(t.Context(), errors.New("logged"))
	assert.Equal(t, relayedFirst, relayed(t, ex), "the error reported while the relay had room should be relayed")
	requireNothingRelayed(t, ex)
}

func TestWebsocketFuturesSubscribePrivate(t *testing.T) { //nolint:tparallel // Other tests running beside it could run out its connections' reply limits, so only its cases run in parallel
	t.Run("logs in once and relays the pushes of the channels subscribed", func(t *testing.T) {
		t.Parallel()
		ex := newFuturesWebsocketTestExchange(t)
		sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: "test-key", Secret: "test-secret"})
		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
		venue := new(futuresVenue)
		require.NoError(t, connectFuturesVenue(t, ex, venue, subscription.List{
			{Enabled: true, Asset: asset.Futures, Channel: subscription.MyOrdersChannel, Authenticated: true},
			{Enabled: true, Asset: asset.Futures, Channel: subscription.MyAccountChannel, Authenticated: true},
		}), "Connect must not error")
		assert.Equal(t, []string{futuresMethodLogin}, venue.methods(), "the connection should log in once and subscribe to nothing, as the venue pushes every private channel")
		assert.Len(t, ex.Websocket.GetSubscriptions(), 2, "the private subscriptions should be recorded")

		venue.push(t, futuresOrderFrame)
		detail, ok := relayed(t, ex).(*order.Detail)
		require.True(t, ok, "the pushed order must be relayed")
		assert.Equal(t, futuresOrderFrameDetail(ex.Name), detail, "the pushed order should be relayed")
	})

	t.Run("relays a push that comes with the login's reply", func(t *testing.T) {
		t.Parallel()
		ex := newFuturesWebsocketTestExchange(t)
		sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: "test-key", Secret: "test-secret"})
		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
		// The venue pushes the private channels once a login is accepted, so a push can come no later than its reply
		venue := &futuresVenue{beforeLogin: futuresOrderFrame}
		atLogin := make(chan []subscription.State, 1)
		venue.atLogin = func() {
			subs := ex.Websocket.GetSubscriptions()
			states := make([]subscription.State, 0, len(subs))
			for _, s := range subs {
				states = append(states, s.State())
			}
			atLogin <- states
		}
		require.NoError(t, connectFuturesVenue(t, ex, venue, subscription.List{
			{Enabled: true, Asset: asset.Futures, Channel: subscription.MyOrdersChannel, Authenticated: true},
		}), "Connect must not error")
		select {
		case states := <-atLogin:
			assert.Equal(t, []subscription.State{subscription.SubscribingState}, states, "the private subscription should be recorded, as subscribing, before the login is sent")
		default:
			require.Fail(t, "the login must reach the venue")
		}
		detail, ok := relayed(t, ex).(*order.Detail)
		require.True(t, ok, "the order pushed with the login's reply must be relayed")
		assert.Equal(t, futuresOrderFrameDetail(ex.Name), detail, "the order pushed with the login's reply should be relayed")
		subs := ex.Websocket.GetSubscriptions()
		require.Len(t, subs, 1, "the private subscription must be recorded")
		assert.Equal(t, subscription.SubscribedState, subs[0].State(), "the private subscription should be subscribed once the login is accepted")
	})

	// Subscribed through the manager, a subscription keeps its levels, interval and key, and can hold just the venue's name
	// for its channel or another name beside it. Its orders must be relayed all the same
	for name, sub := range map[string]*subscription.Subscription{
		"an interval":                            {Asset: asset.Futures, Channel: subscription.MyOrdersChannel, QualifiedChannel: futuresChannelOrder, Interval: kline.OneMin},
		"levels":                                 {Asset: asset.Futures, Channel: subscription.MyOrdersChannel, QualifiedChannel: futuresChannelOrder, Levels: 20},
		"only the venue's name":                  {Asset: asset.Futures, QualifiedChannel: futuresChannelOrder},
		"a name and key of its own":              {Key: "orders", Asset: asset.Futures, Channel: "orders", QualifiedChannel: futuresChannelOrder},
		"a name, levels and interval of its own": {Asset: asset.Futures, Channel: "orders", QualifiedChannel: futuresChannelOrder, Levels: 20, Interval: kline.OneMin},
	} {
		t.Run("relays the orders of a subscription with "+name, func(t *testing.T) {
			t.Parallel()
			ex := newFuturesWebsocketTestExchange(t)
			sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: "test-key", Secret: "test-secret"})
			ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
			venue := new(futuresVenue)
			require.NoError(t, connectFuturesVenue(t, ex, venue, subscription.List{
				{Enabled: true, Asset: asset.Futures, Channel: subscription.MyAccountChannel, Authenticated: true},
			}), "Connect must not error")
			conn, err := ex.Websocket.GetConnection(futuresPrivateConnection)
			require.NoError(t, err, "GetConnection must not error")
			equal := sub.Clone()
			equal.Key, equal.Channel = sub.Key, subscription.MyOrdersChannel
			require.NoError(t, ex.Websocket.SubscribeToChannels(t.Context(), conn, subscription.List{sub}), "SubscribeToChannels must not error")
			assert.Same(t, sub, ex.Websocket.GetSubscription(equal), "the subscription should be held by its channel's name, with the key, levels and interval it was given")
			venue.pushLoggedIn(t, futuresOrderFrame)
			assert.Equal(t, futuresOrderFrameDetail(ex.Name), relayed(t, ex), "the pushed order should be relayed")
		})
	}

	for name, channel := range map[string]string{"only the venue's names": "", "one other name beside the venue's": "updates"} {
		t.Run("tells apart the channels of subscriptions with "+name, func(t *testing.T) {
			t.Parallel()
			ex := newFuturesWebsocketTestExchange(t)
			sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: "test-key", Secret: "test-secret"})
			ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
			venue := new(futuresVenue)
			configured := &subscription.Subscription{Enabled: true, Asset: asset.Futures, Channel: channel, QualifiedChannel: futuresChannelOrder, Authenticated: true}
			require.NoError(t, connectFuturesVenue(t, ex, venue, subscription.List{configured}), "Connect must not error")
			orders := ex.Websocket.GetSubscriptions()
			require.Len(t, orders, 1, "the configured orders must be subscribed")
			conn, err := ex.Websocket.GetConnection(futuresPrivateConnection)
			require.NoError(t, err, "GetConnection must not error")
			fills := &subscription.Subscription{Asset: asset.Futures, Channel: channel, QualifiedChannel: futuresChannelOrderDeal}
			account := &subscription.Subscription{Asset: asset.Futures, Channel: channel, QualifiedChannel: futuresChannelAsset}
			require.NoError(t, ex.Websocket.SubscribeToChannels(t.Context(), conn, subscription.List{fills, account}), "SubscribeToChannels must not error")
			assert.Equal(t, []string{subscription.MyOrdersChannel, subscription.MyTradesChannel, subscription.MyAccountChannel}, []string{orders[0].Channel, fills.Channel, account.Channel}, "each subscription should take its channel's own name")

			again := &subscription.Subscription{Asset: asset.Futures, Channel: channel, QualifiedChannel: futuresChannelOrder}
			assert.ErrorIs(t, ex.Websocket.SubscribeToChannels(t.Context(), conn, subscription.List{again}), subscription.ErrDuplicate, "a channel already held should be refused")

			// The configured subscription keeps the name it was given, so its key must find none of those held
			assert.ErrorIs(t, ex.Websocket.UnsubscribeChannels(t.Context(), conn, subscription.List{configured}), subscription.ErrNotFound, "unsubscribing the configured subscription should find none")
			assert.ErrorIs(t, ex.Websocket.ResubscribeToChannel(t.Context(), conn, configured), subscription.ErrNotFound, "resubscribing the configured subscription should find none")
			assert.ElementsMatch(t, subscription.List{orders[0], fills, account}, ex.Websocket.GetSubscriptions(), "every subscription should be kept")

			require.NoError(t, ex.Websocket.ResubscribeToChannel(t.Context(), conn, fills), "ResubscribeToChannel must not error")
			require.NoError(t, ex.Websocket.ResubscribeFromConnection(t.Context(), conn, subscription.List{fills}), "ResubscribeFromConnection must not error")
			assert.Equal(t, subscription.SubscribedState, fills.State(), "the renewed fills should be subscribed")
			assert.ElementsMatch(t, subscription.List{orders[0], fills, account}, ex.Websocket.GetSubscriptions(), "renewing the fills should keep every subscription")
			assert.Equal(t, []string{futuresMethodLogin}, venue.methods(), "every subscription, renewed or not, should share the one login")

			require.NoError(t, ex.Websocket.UnsubscribeChannels(t.Context(), conn, orders), "UnsubscribeChannels must not error")
			assert.ElementsMatch(t, subscription.List{fills, account}, ex.Websocket.GetSubscriptions(), "only the orders should be removed")
			venue.pushLoggedIn(t, futuresOrderFrame)
			venue.pushLoggedIn(t, futuresFillFrame)
			assert.IsType(t, []fill.Data(nil), relayed(t, ex), "only the fills should be relayed")
		})
	}

	t.Run("gives both subscriptions to one channel its own name", func(t *testing.T) {
		t.Parallel()
		ex := newFuturesWebsocketTestExchange(t)
		sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: "test-key", Secret: "test-secret"})
		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
		conn := dialFuturesTestVenue(t, ex, new(futuresVenue).handle)
		first := &subscription.Subscription{Asset: asset.Futures, Channel: "updates", QualifiedChannel: futuresChannelOrder, Levels: 5}
		second := &subscription.Subscription{Asset: asset.Futures, Channel: "updates", QualifiedChannel: futuresChannelOrder, Levels: 20}
		require.NoError(t, ex.websocketFuturesSubscribePrivate(t.Context(), conn, subscription.List{first, second}), "websocketFuturesSubscribePrivate must not error")
		assert.Equal(t, []string{subscription.MyOrdersChannel, subscription.MyOrdersChannel}, []string{first.Channel, second.Channel}, "each subscription should take its channel's own name")
	})

	// The public connection is looked through first, so a private subscription left with the ticker's name would be hidden
	t.Run("tells apart a public subscription with the name it was given", func(t *testing.T) {
		t.Parallel()
		ex := newFuturesWebsocketTestExchange(t)
		sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: "test-key", Secret: "test-secret"})
		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
		venue := new(futuresVenue)
		require.NoError(t, connectFuturesVenue(t, ex, venue, subscription.List{
			{Enabled: true, Asset: asset.Futures, Channel: subscription.TickerChannel},
			{Enabled: true, Asset: asset.Futures, Channel: subscription.MyAccountChannel, Authenticated: true},
		}), "Connect must not error")
		others := ex.Websocket.GetSubscriptions()
		orders := &subscription.Subscription{Asset: asset.Futures, Channel: subscription.TickerChannel, QualifiedChannel: futuresChannelOrder, Pairs: currency.Pairs{futuresTradablePair}}
		require.NotNil(t, ex.Websocket.GetSubscription(orders.Clone()), "a ticker with the key given to the orders must be held")
		conn, err := ex.Websocket.GetConnection(futuresPrivateConnection)
		require.NoError(t, err, "GetConnection must not error")
		require.NoError(t, ex.Websocket.SubscribeToChannels(t.Context(), conn, subscription.List{orders}), "SubscribeToChannels must not error")
		assert.Same(t, orders, ex.Websocket.GetSubscription(orders), "the orders should be found rather than the ticker")
		require.NoError(t, ex.Websocket.UnsubscribeChannels(t.Context(), conn, subscription.List{orders}), "UnsubscribeChannels must not error")
		assert.ElementsMatch(t, others, ex.Websocket.GetSubscriptions(), "only the orders should be removed")
	})

	for name, relayable := range map[string]subscription.List{
		"the orders": {{Asset: asset.Futures, Channel: subscription.MyOrdersChannel, QualifiedChannel: futuresChannelOrder}},
		"the orders and trades": {
			{Asset: asset.Futures, Channel: subscription.MyOrdersChannel, QualifiedChannel: futuresChannelOrder},
			{Asset: asset.Futures, Channel: subscription.MyTradesChannel, QualifiedChannel: futuresChannelOrderDeal},
		},
	} {
		t.Run("refuses the channels whose pushes aren't relayed and subscribes "+name, func(t *testing.T) {
			t.Parallel()
			ex := newFuturesWebsocketTestExchange(t)
			sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: "test-key", Secret: "test-secret"})
			ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
			conn := dialFuturesTestVenue(t, ex, new(futuresVenue).handle)
			err := ex.websocketFuturesSubscribePrivate(t.Context(), conn, append(subscription.List{
				{Asset: asset.Futures, QualifiedChannel: "personal.plan.order"},
				{Asset: asset.Futures, QualifiedChannel: "personal.stop.order", Authenticated: true},
				{Asset: asset.Futures, Channel: "personal.risk.limit"},
			}, relayable...))
			assert.ErrorIs(t, err, websocket.ErrSubscriptionFailure, "the channels should fail to subscribe")
			assert.ErrorIs(t, err, subscription.ErrNotSupported, "the failure should say they aren't supported")
			for _, channel := range []string{"personal.plan.order", "personal.stop.order", "personal.risk.limit"} {
				assert.ErrorContainsf(t, err, channel, "the failure should name %s", channel)
			}
			assert.ElementsMatchf(t, relayable, ex.Websocket.GetSubscriptions(), "only %s should be recorded", name)
			for _, s := range relayable {
				assert.Equalf(t, subscription.SubscribedState, s.State(), "%s should be subscribed", s.Channel)
			}
		})
	}

	// The race detector reports a name written while the handler can be reading it
	t.Run("leaves the name of a subscription which has its channel's own", func(t *testing.T) {
		t.Parallel()
		ex := newFuturesWebsocketTestExchange(t)
		sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: "test-key", Secret: "test-secret"})
		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
		conn := dialFuturesTestVenue(t, ex, new(futuresVenue).handle)
		orders := &subscription.Subscription{Asset: asset.Futures, Channel: subscription.MyOrdersChannel}
		read := make(chan string, 1)
		go func() { read <- futuresPrivateChannelOf(orders) }()
		require.NoError(t, ex.websocketFuturesSubscribePrivate(t.Context(), conn, subscription.List{orders}), "websocketFuturesSubscribePrivate must not error")
		assert.Equal(t, subscription.MyOrdersChannel, <-read, "the orders should be known by their own name")
	})

	t.Run("refuses a subscription already held", func(t *testing.T) {
		t.Parallel()
		ex := newFuturesWebsocketTestExchange(t)
		sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: "test-key", Secret: "test-secret"})
		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
		venue := new(futuresVenue)
		conn := dialFuturesTestVenue(t, ex, venue.handle)
		held := &subscription.Subscription{Enabled: true, Asset: asset.Futures, Channel: subscription.MyOrdersChannel, Authenticated: true, QualifiedChannel: futuresChannelOrder}
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, held), "AddSuccessfulSubscriptions must not error")
		err := ex.websocketFuturesSubscribePrivate(t.Context(), conn, subscription.List{held})
		require.ErrorIs(t, err, websocket.ErrSubscriptionFailure, "a subscription already held must fail to subscribe")
		assert.ErrorIs(t, err, subscription.ErrDuplicate, "the failure should say the subscription is held already")
		assert.Empty(t, venue.methods(), "nothing should be sent when no subscription could be recorded")
		assert.Equal(t, subscription.SubscribedState, held.State(), "the subscription already held should stay subscribed")
	})

	t.Run("subscribes a channel after one already held", func(t *testing.T) {
		t.Parallel()
		ex := newFuturesWebsocketTestExchange(t)
		sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: "test-key", Secret: "test-secret"})
		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
		conn := dialFuturesTestVenue(t, ex, new(futuresVenue).handle)
		held := &subscription.Subscription{Asset: asset.Futures, Channel: subscription.MyOrdersChannel, QualifiedChannel: futuresChannelOrder}
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, held), "AddSuccessfulSubscriptions must not error")
		fills := &subscription.Subscription{Asset: asset.Futures, Channel: subscription.MyTradesChannel, QualifiedChannel: futuresChannelOrderDeal}
		err := ex.websocketFuturesSubscribePrivate(t.Context(), conn, subscription.List{held, fills})
		assert.ErrorIs(t, err, subscription.ErrDuplicate, "the failure should say one subscription is held already")
		assert.NotErrorIs(t, err, subscription.ErrInStateAlready, "the subscription already held should not be marked subscribed again")
		assert.Equal(t, subscription.SubscribedState, fills.State(), "a subscription after one already held should still be subscribed")
	})

	t.Run("reports each channel refused before a login MEXC refuses", func(t *testing.T) {
		t.Parallel()
		ex := newFuturesWebsocketTestExchange(t)
		sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: "test-key", Secret: "test-secret"})
		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
		conn := &futuresReplyConnection{reply: []byte(`{"channel":"rs.error","data":"Apikey doesn't exist!","ts":1792842495741}`)}
		held := &subscription.Subscription{Asset: asset.Futures, Channel: subscription.MyOrdersChannel, QualifiedChannel: futuresChannelOrder}
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, held), "AddSuccessfulSubscriptions must not error")
		err := ex.websocketFuturesSubscribePrivate(t.Context(), conn, subscription.List{
			{Asset: asset.Futures, QualifiedChannel: "personal.plan.order"},
			held,
			{Asset: asset.Futures, Channel: subscription.MyTradesChannel},
		})
		assert.ErrorIs(t, err, subscription.ErrNotSupported, "the channel not supported should be reported")
		assert.ErrorIs(t, err, subscription.ErrDuplicate, "the subscription already held should be reported")
		assert.ErrorIs(t, err, errFuturesWebsocketRejected, "the refused login should be reported")
		assert.Equal(t, subscription.List{held}, ex.Websocket.GetSubscriptions(), "only the subscription already held should stay recorded")
	})

	t.Run("leaves a channel subscribed again while its login waited to be refused", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ex := newFuturesWebsocketTestExchange(t)
			sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: "test-key", Secret: "test-secret"})
			ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
			conn := &futuresReplyConnection{reply: []byte(`{"channel":"rs.error","data":"Apikey doesn't exist!","ts":1792842495741}`), hold: make(chan struct{})}
			orders := &subscription.Subscription{Asset: asset.Futures, Channel: subscription.MyOrdersChannel}
			fills := &subscription.Subscription{Asset: asset.Futures, Channel: subscription.MyTradesChannel}
			result := make(chan error, 1)
			go func() {
				result <- ex.websocketFuturesSubscribePrivate(t.Context(), conn, subscription.List{orders, fills})
			}()
			synctest.Wait()
			// Removing a copy leaves the state of the orders themselves as it was
			require.NoError(t, ex.websocketFuturesUnsubscribePrivate(t.Context(), conn, subscription.List{orders.Clone()}), "the orders must be unsubscribed while the login waits")
			again := &subscription.Subscription{Asset: asset.Futures, Channel: subscription.MyOrdersChannel}
			require.NoError(t, ex.Websocket.AddSubscriptions(conn, again), "the orders must be recorded again while the login waits")
			close(conn.hold)
			err := <-result
			assert.ErrorIs(t, err, websocket.ErrSubscriptionFailure, "a refused login should be reported as a failed subscription")
			assert.EqualError(t, err, "subscription failure: futures websocket request rejected: login: Apikey doesn't exist!", "only the refused login should be reported")
			subs := ex.Websocket.GetSubscriptions()
			require.Len(t, subs, 1, "the fills must be removed, and the orders recorded again kept")
			assert.Same(t, again, subs[0], "the orders recorded again should be kept")
		})
	})

	t.Run("keeps the public subscriptions when the login is refused", func(t *testing.T) {
		t.Parallel()
		ex := newFuturesWebsocketTestExchange(t)
		sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: "test-key", Secret: "test-secret"})
		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
		err := connectFuturesVenue(t, ex, &futuresVenue{refuse: "test-key"}, subscription.List{
			{Enabled: true, Asset: asset.Futures, Channel: subscription.TickerChannel},
			{Enabled: true, Asset: asset.Futures, Channel: subscription.MyOrdersChannel, Authenticated: true},
		})
		require.ErrorIs(t, err, errFuturesWebsocketRejected, "a refused login must be reported")
		subs := ex.Websocket.GetSubscriptions()
		require.Len(t, subs, 2, "the public subscriptions must survive a refused login")
		for _, s := range subs {
			assert.Equalf(t, subscription.TickerChannel, s.Channel, "%s should not be recorded after a refused login", s.QualifiedChannel)
		}
	})

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		live := newLiveWebsocketExchange(t, liveReadOnly)
		conn, err := live.Websocket.GetConnection(futuresPrivateConnection)
		require.NoError(t, err, "GetConnection must not error")
		sub := &subscription.Subscription{Enabled: true, Asset: asset.Futures, Channel: subscription.MyAccountChannel, Authenticated: true, QualifiedChannel: futuresChannelAsset}
		require.NoError(t, live.websocketFuturesSubscribePrivate(t.Context(), conn, subscription.List{sub}), "websocketFuturesSubscribePrivate must log in on the venue")
		assert.Equal(t, subscription.SubscribedState, sub.State(), "the private subscription should be subscribed once the venue accepts the login")
		assert.NoError(t, live.websocketFuturesUnsubscribePrivate(t.Context(), conn, subscription.List{sub}), "websocketFuturesUnsubscribePrivate should not error")
		assert.Nil(t, live.Websocket.GetSubscription(sub), "the private subscription should be removed")
	})
}

func TestWebsocketFuturesUnsubscribePrivate(t *testing.T) {
	t.Parallel()
	ex := newFuturesWebsocketTestExchange(t)
	venue := new(futuresVenue)
	conn := dialFuturesTestVenue(t, ex, venue.handle)
	orders := &subscription.Subscription{Enabled: true, Asset: asset.Futures, Channel: subscription.MyOrdersChannel, Authenticated: true, QualifiedChannel: futuresChannelOrder}
	fills := &subscription.Subscription{Enabled: true, Asset: asset.Futures, Channel: subscription.MyTradesChannel, Authenticated: true, QualifiedChannel: futuresChannelOrderDeal}
	account := &subscription.Subscription{Enabled: true, Asset: asset.Futures, Channel: subscription.MyAccountChannel, Authenticated: true, QualifiedChannel: futuresChannelAsset}
	require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, orders, fills, account), "AddSuccessfulSubscriptions must not error")

	require.NoError(t, ex.websocketFuturesUnsubscribePrivate(t.Context(), conn, subscription.List{orders, fills}), "websocketFuturesUnsubscribePrivate must not error")
	for _, s := range []*subscription.Subscription{orders, fills} {
		assert.Equalf(t, subscription.UnsubscribedState, s.State(), "%s should be unsubscribed", s.Channel)
	}
	assert.Equal(t, subscription.List{account}, ex.Websocket.GetSubscriptions(), "only the channel still subscribed should be kept")
	assert.Empty(t, venue.methods(), "nothing should be sent, as the venue has no private unsubscription")

	require.NoError(t, ex.WebsocketFuturesHandleData(t.Context(), conn, []byte(futuresOrderFrame)), "WebsocketFuturesHandleData must not error")
	requireNothingRelayed(t, ex)

	err := ex.websocketFuturesUnsubscribePrivate(t.Context(), conn, subscription.List{orders})
	assert.ErrorIs(t, err, subscription.ErrNotFound, "a channel no longer subscribed should not be unsubscribed again")
}

func TestFuturesPrivateChannelOf(t *testing.T) {
	t.Parallel()
	for channel, venueChannel := range map[string]string{
		subscription.MyOrdersChannel:  "personal.order",
		subscription.MyTradesChannel:  "personal.order.deal",
		subscription.MyAccountChannel: "personal.asset",
		FuturesPositionsChannel:       "personal.position",
	} {
		t.Run(channel, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, channel, futuresPrivateChannelOf(&subscription.Subscription{Asset: asset.Futures, Channel: channel}), "a channel should be known by its own name")
			assert.Equal(t, channel, futuresPrivateChannelOf(&subscription.Subscription{Asset: asset.Futures, QualifiedChannel: venueChannel}), "a channel should be known by the venue's name")
			assert.Equal(t, channel, futuresPrivateChannelOf(&subscription.Subscription{Asset: asset.Futures, Channel: channel, QualifiedChannel: venueChannel, Levels: 20, Interval: kline.OneMin}), "a channel should be known whatever levels and interval it holds")
			assert.Empty(t, futuresPrivateChannelOf(&subscription.Subscription{Asset: asset.Spot, Channel: channel, QualifiedChannel: venueChannel}), "a spot subscription should have no private futures channel")
		})
	}
	t.Run("names that disagree", func(t *testing.T) {
		t.Parallel()
		assert.Equal(t, subscription.MyAccountChannel, futuresPrivateChannelOf(&subscription.Subscription{Asset: asset.Futures, Channel: subscription.MyOrdersChannel, QualifiedChannel: "personal.asset"}), "the venue's name should decide between two relayed channels")
	})
	t.Run("not relayed", func(t *testing.T) {
		t.Parallel()
		assert.Empty(t, futuresPrivateChannelOf(&subscription.Subscription{Asset: asset.Futures, QualifiedChannel: "personal.plan.order"}), "a private channel whose pushes aren't relayed should not be known")
		for _, venueChannel := range []string{"personal.plan.order", "personal.order@BTC_USDT", "deal@BTC_USDT"} {
			assert.Emptyf(t, futuresPrivateChannelOf(&subscription.Subscription{Asset: asset.Futures, Channel: subscription.MyOrdersChannel, QualifiedChannel: venueChannel}), "the venue's name should decide the channel, %s here", venueChannel)
		}
		assert.Empty(t, futuresPrivateChannelOf(&subscription.Subscription{Asset: asset.Futures, Channel: "personal.order"}), "the venue's name in place of the channel's own should not be known")
	})
}

func TestFuturesPrivateChannelSubscribed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		stored *subscription.Subscription
		// subscribing stores the subscription as being subscribed, as it is while its login awaits an answer, when the
		// venue can already push the channel
		subscribing bool
		channel     string
		exp         bool
	}{
		{name: "nothing subscribed"},
		{name: "subscribed", stored: &subscription.Subscription{Asset: asset.Futures, Channel: subscription.MyOrdersChannel, Authenticated: true}, exp: true},
		{name: "subscribed for a contract", stored: &subscription.Subscription{Asset: asset.Futures, Channel: subscription.MyOrdersChannel, Authenticated: true, Pairs: currency.Pairs{futuresTradablePair}}, exp: true},
		{name: "subscribed for two contracts", stored: &subscription.Subscription{Asset: asset.Futures, Channel: subscription.MyOrdersChannel, Authenticated: true, Pairs: currency.Pairs{futuresTradablePair, futuresInversePair}}, exp: true},
		{name: "being subscribed", stored: &subscription.Subscription{Asset: asset.Futures, Channel: subscription.MyOrdersChannel, Authenticated: true}, subscribing: true, exp: true},
		{name: "being subscribed for a contract", stored: &subscription.Subscription{Asset: asset.Futures, Channel: subscription.MyOrdersChannel, Authenticated: true, Pairs: currency.Pairs{futuresTradablePair}}, subscribing: true, exp: true},
		{name: "subscribed without the authenticated flag", stored: &subscription.Subscription{Asset: asset.Futures, Channel: subscription.MyOrdersChannel}, exp: true},
		{name: "being subscribed without the authenticated flag", stored: &subscription.Subscription{Asset: asset.Futures, Channel: subscription.MyOrdersChannel}, subscribing: true, exp: true},
		{name: "subscribed for spot", stored: &subscription.Subscription{Asset: asset.Spot, Channel: subscription.MyOrdersChannel, Authenticated: true}},
		{name: "another private channel subscribed", stored: &subscription.Subscription{Asset: asset.Futures, Channel: subscription.MyTradesChannel, Authenticated: true}},
		{name: "subscribed by the venue's name with levels and an interval", stored: &subscription.Subscription{Asset: asset.Futures, QualifiedChannel: futuresChannelOrder, Authenticated: true, Levels: 20, Interval: kline.OneMin}, exp: true},
		{name: "the positions channel subscribed", stored: &subscription.Subscription{Asset: asset.Futures, Channel: FuturesPositionsChannel, Authenticated: true}, channel: FuturesPositionsChannel, exp: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newFuturesWebsocketTestExchange(t)
			switch {
			case tc.subscribing:
				require.NoError(t, ex.Websocket.AddSubscriptions(nil, tc.stored), "AddSubscriptions must not error")
			case tc.stored != nil:
				require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(nil, tc.stored), "AddSuccessfulSubscriptions must not error")
			}
			channel := cmp.Or(tc.channel, subscription.MyOrdersChannel)
			assert.Equalf(t, tc.exp, ex.futuresPrivateChannelSubscribed(channel), "futuresPrivateChannelSubscribed should report whether the futures %s channel is subscribed", channel)
		})
	}

	t.Run("each of the channels subscribed beside others", func(t *testing.T) {
		t.Parallel()
		ex := newFuturesWebsocketTestExchange(t)
		channels := []string{subscription.MyOrdersChannel, subscription.MyTradesChannel, subscription.MyAccountChannel, FuturesPositionsChannel}
		stored := make(subscription.List, 0, 1+len(channels))
		stored = append(stored, &subscription.Subscription{Asset: asset.Futures, Channel: subscription.TickerChannel, Pairs: currency.Pairs{futuresTradablePair}})
		for _, channel := range channels {
			stored = append(stored, &subscription.Subscription{Asset: asset.Futures, Channel: channel, Authenticated: true})
		}
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(nil, stored...), "AddSuccessfulSubscriptions must not error")
		for _, channel := range channels {
			t.Run(channel, func(t *testing.T) {
				t.Parallel()
				assert.Truef(t, ex.futuresPrivateChannelSubscribed(channel), "futuresPrivateChannelSubscribed should find the futures %s channel among the others", channel)
			})
		}
	})
}
