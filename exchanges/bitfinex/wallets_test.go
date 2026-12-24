package bitfinex

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
)

func TestGetWallets(t *testing.T) {
	t.Parallel()
	t.Run("the account's wallets", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetWallets(t.Context())
		require.NoError(t, err, "GetWallets must not error")
		if mockTests {
			exp := []WalletResponse{{
				Type:             "exchange",
				Currency:         currency.UST,
				Balance:          19788.6529257,
				AvailableBalance: new(19788.6529257),
				LastChange:       "Exchange 2.0 UST for USD @ 11.696",
				LastChangeMetadata: &WalletChangeMetadata{
					Reason:          "TRADE",
					OrderID:         1189740779,
					OppositeOrderID: 1189785673,
					TradePrice:      11.696,
					TradeAmount:     -2,
					OrderClientID:   1598516362757,
					OrderGroupID:    1598516362629,
				},
			}, {
				Type:     "funding",
				Currency: currency.BTC,
				Balance:  0.5,
			}, {
				Type:             "margin",
				Currency:         currency.NewCode("USTF0"),
				Balance:          500,
				AvailableBalance: new(300.0),
			}, {
				Type:             "margin",
				Currency:         currency.NewCode("BTCF0"),
				Balance:          0.01,
				AvailableBalance: new(0.01),
			}}
			assert.Equal(t, exp, result, "GetWallets should decode every wallet")
		}
	})

	_, err := newUnavailableServerExchange(t).GetWallets(t.Context())
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetWallets should return the request failure")
}

func TestWalletResponseUnmarshalJSON(t *testing.T) {
	t.Parallel()
	testTupleDecode(t, "every position", `["s0","UST",2.5,3.5,4.5,"s5",{"reason":"s6","order_id":1007,"order_id_oppo":1008,"trade_price":"9.5","trade_amount":"10.5","order_cid":1011,"order_gid":1012}]`,
		WalletResponse{
			Type:              "s0",
			Currency:          currency.UST,
			Balance:           2.5,
			UnsettledInterest: 3.5,
			AvailableBalance:  new(4.5),
			LastChange:        "s5",
			LastChangeMetadata: &WalletChangeMetadata{
				Reason:          "s6",
				OrderID:         1007,
				OppositeOrderID: 1008,
				TradePrice:      9.5,
				TradeAmount:     10.5,
				OrderClientID:   1011,
				OrderGroupID:    1012,
			},
		})
	// The available balance is null until Bitfinex has calculated it
	testTupleDecode(t, "a null available balance", `["exchange","UST",1.5,0,null,null,null]`, WalletResponse{Type: "exchange", Currency: currency.UST, Balance: 1.5})
	testTupleRefusesObject[WalletResponse](t)
}
