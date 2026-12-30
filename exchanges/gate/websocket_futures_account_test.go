package gate

import (
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
)

func TestSetupFuturesConnections(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "exchange setup must succeed")
	assert.ErrorIs(t, ex.setupFuturesConnections(ex.Config, asset.Spot, exchange.WebsocketUSDTMargined), asset.ErrNotSupported, "spot should have no futures settlement")
	assert.Error(t, ex.setupFuturesConnections(ex.Config, asset.USDTMarginedFutures, exchange.URL(65535)), "an unknown endpoint should fail registration")
	assert.Error(t, ex.setupFuturesConnections(ex.Config, asset.USDTMarginedFutures, exchange.WebsocketUSDTMargined), "duplicate futures connections should fail registration")
}

func TestGetFuturesUserID(t *testing.T) {
	t.Parallel()
	ex := &Exchange{futuresUserIDs: map[futuresAccountKey]futuresUserIDEntry{
		{"first", currency.USDT}:  {id: "21"},
		{"first", currency.BTC}:   {id: "22"},
		{"second", currency.USDT}: {id: "23"},
	}}
	for _, tc := range []struct {
		key    string
		settle currency.Code
		want   string
	}{
		{"first", currency.USDT.Lower(), "21"},
		{"first", currency.BTC, "22"},
		{"second", currency.USDT, "23"},
		{"second", currency.BTC, ""},
	} {
		t.Run(tc.key+" "+tc.settle.String(), func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, ex.getFuturesUserID(tc.key, tc.settle), "lookup should use the credential and canonical settlement")
		})
	}
}

func TestFetchFuturesUserID(t *testing.T) {
	t.Parallel()
	var healthy atomic.Bool
	ex := newServedExchange(t, func(w http.ResponseWriter, _ *http.Request) {
		if !healthy.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, err := w.Write([]byte(`{"user":20011}`))
		assert.NoError(t, err, "writing the account should succeed")
	})
	key := futuresAccountKey{"mock-api-key", currency.USDT}
	ex.futuresUserIDs = map[futuresAccountKey]futuresUserIDEntry{key: {fetching: true}}
	for _, seconds := range []int{2, 4, 8, 16, 32, 60, 60} {
		delay := time.Duration(seconds) * time.Second
		start := time.Now()
		require.ErrorIs(t, ex.fetchFuturesUserID(t.Context(), key), request.ErrBadStatus, "a failed fetch must retain the HTTP error")
		entry := ex.futuresUserIDs[key]
		assert.False(t, entry.fetching, "a failed fetch should release its claim")
		assert.Equal(t, delay, entry.retryDelay, "the next attempt should back off up to one minute")
		assert.False(t, entry.retryAt.Before(start.Add(delay)), "retry time should include the full backoff")
	}
	healthy.Store(true)
	require.NoError(t, ex.fetchFuturesUserID(t.Context(), key), "a successful lookup must publish the account ID")
	assert.Equal(t, futuresUserIDEntry{id: "20011"}, ex.futuresUserIDs[key], "success should clear the claim and retry history")
}

func TestGenerateFuturesSubscriptions(t *testing.T) {
	t.Parallel()
	for _, a := range []asset.Item{asset.USDTMarginedFutures, asset.CoinMarginedFutures} {
		t.Run(a.String(), func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			require.NoError(t, testexch.Setup(ex), "exchange setup must succeed")
			ex.API.AuthenticatedWebsocketSupport = true
			ex.Websocket.SetAuthenticatedWebsocketSupport(true)
			ex.SetCredentials(&accounts.Credentials{Key: "first", Secret: "secret"})
			market, err := ex.generateFuturesSubscriptions(t.Context(), a, marketFuturesSubscriptions)
			require.NoError(t, err, "market subscriptions must generate")
			account, err := ex.generateFuturesSubscriptions(t.Context(), a, accountFuturesSubscriptions)
			require.NoError(t, err, "account subscriptions must generate even with a cold cache")
			require.Len(t, account, 7, "each settlement must declare its seven account-ID channels")
			store, err := subscription.NewStoreFromList(market)
			require.NoError(t, err, "market channels must have distinct keys")
			assert.Empty(t, store.Contained(account), "the two sockets should have no channels in common")
			for _, sub := range account {
				assert.True(t, sub.Authenticated, "account subscriptions should require credentials")
				assert.Empty(t, sub.Params["user"], "the signing key should determine the account ID at send time")
				assert.Empty(t, sub.Pairs, "an account-wide feed should not be attributed to a contract")
			}
			t.Run("a change of first pair keeps every account channel", func(t *testing.T) {
				t.Parallel()
				held, err := subscription.NewStoreFromList(account)
				require.NoError(t, err, "account channels must have distinct keys")
				available, err := ex.GetAvailablePairs(a)
				require.NoError(t, err, "GetAvailablePairs must not error")
				enabled, err := ex.GetEnabledPairs(a)
				require.NoError(t, err, "enabled pairs must be available")
				require.NotEmpty(t, enabled, "at least one contract must be enabled")
				next := currency.NewPair(currency.NewCode("NEXT"), enabled[0].Quote)
				require.NoError(t, ex.CurrencyPairs.StorePairs(a, available.Add(next), false), "StorePairs must list the new contract")
				require.NoError(t, ex.CurrencyPairs.StorePairs(a, currency.Pairs{next}, true), "StorePairs must enable only the new contract")
				account, err := ex.generateFuturesSubscriptions(t.Context(), a, accountFuturesSubscriptions)
				require.NoError(t, err, "account subscriptions must generate for the new pair")
				require.Len(t, account, 7, "the new pair must keep the seven account channels")
				assert.Empty(t, held.Missing(account), "a refresh should find every account channel already held")
				assert.Len(t, held.Contained(account), 7, "a pending refresh should keep every account channel")
			})
		})
	}
}

func TestFuturesMarketDataSubscriptions(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "exchange setup must succeed")
	for _, tc := range []struct {
		a    asset.Item
		book string
	}{
		{asset.USDTMarginedFutures, futuresOrderbookV2}, {asset.CoinMarginedFutures, futuresOrderbookUpdateChannel},
	} {
		t.Run(tc.a.String(), func(t *testing.T) {
			t.Parallel()
			pairs, err := ex.GetEnabledPairs(tc.a)
			require.NoError(t, err, "enabled futures pairs must be available")
			subs, err := ex.futuresMarketDataSubscriptions(tc.a, pairs)
			require.NoError(t, err, "public futures subscriptions must generate")
			var books int
			for _, sub := range subs {
				assert.False(t, sub.Authenticated, "market data should be public")
				if sub.Channel == tc.book {
					books++
				}
			}
			assert.Equal(t, len(pairs), books, "each pair should have an orderbook for its settlement")
		})
	}
}
