package mexc

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/protocol"
	"github.com/thrasher-corp/gocryptotrader/portfolio/withdraw"
)

// TestUnsupportedOperations asserts the operations MEXC does not offer report it, rather than returning a zero
// value a caller could mistake for success.
func TestUnsupportedOperations(t *testing.T) {
	t.Parallel()
	limitMockedTest(t)

	t.Run("ModifyOrder", func(t *testing.T) {
		t.Parallel()
		_, err := e.ModifyOrder(t.Context(), &order.Modify{})
		assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "ModifyOrder should report it is unsupported")
	})
	t.Run("CancelBatchOrders", func(t *testing.T) {
		t.Parallel()
		_, err := e.CancelBatchOrders(t.Context(), []order.Cancel{{OrderID: "1", AssetType: asset.Spot}})
		assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "CancelBatchOrders should report it is unsupported for spot")
	})
	t.Run("WithdrawFiatFunds", func(t *testing.T) {
		t.Parallel()
		_, err := e.WithdrawFiatFunds(t.Context(), &withdraw.Request{})
		assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "WithdrawFiatFunds should report it is unsupported")
	})
	t.Run("WithdrawFiatFundsToInternationalBank", func(t *testing.T) {
		t.Parallel()
		_, err := e.WithdrawFiatFundsToInternationalBank(t.Context(), &withdraw.Request{})
		assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "WithdrawFiatFundsToInternationalBank should report it is unsupported")
	})
	t.Run("GetHistoricTrades", func(t *testing.T) {
		t.Parallel()
		_, err := e.GetHistoricTrades(t.Context(), currency.NewBTCUSDT(), asset.Futures, time.Now().Add(-time.Hour), time.Now())
		assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "GetHistoricTrades should report it is unsupported for futures")
	})
}

// TestFeaturesMatchImplementation pins the advertised capabilities to what the wrapper implements:
// spot has no fiat withdrawal and orders cannot be placed over the websocket. Deposit chains are not
// advertised because the deposit address endpoint names networks differently from the withdraw
// networks GetAvailableTransferChains returns. Subscribe and Unsubscribe are not advertised, so a flush
// reconnects rather than updating a connection's subscriptions in place.
func TestFeaturesMatchImplementation(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	ex.SetDefaults()
	assert.Equal(t, protocol.Features{
		TickerBatching:        true,
		TickerFetching:        true,
		OrderbookFetching:     true,
		KlineFetching:         true,
		TradeFetching:         true,
		AccountInfo:           true,
		SubmitOrder:           true,
		GetOrder:              true,
		GetOrders:             true,
		CancelOrder:           true,
		CancelOrders:          true,
		UserTradeHistory:      true,
		TradeFee:              true,
		CryptoDeposit:         true,
		CryptoWithdrawal:      true,
		DepositHistory:        true,
		WithdrawalHistory:     true,
		MultiChainWithdrawals: true,
		AutoPairUpdates:       true,
		FundingRateFetching:   true,
		// Spot and futures are separate wallets
		HasAssetTypeAccountSegregation: true,
	}, ex.Features.Supports.RESTCapabilities, "the REST capabilities should match the implemented wrapper methods")
	assert.Equal(t, protocol.Features{
		TickerFetching:         true,
		OrderbookFetching:      true,
		KlineFetching:          true,
		TradeFetching:          true,
		AccountInfo:            true,
		AuthenticatedEndpoints: true,
	}, ex.Features.Supports.WebsocketCapabilities, "the websocket capabilities should match the implemented streams")
	assert.Equal(t, exchange.AutoWithdrawCrypto|exchange.NoFiatWithdrawals, ex.Features.Supports.WithdrawPermissions, "only crypto withdrawal should be advertised")

	t.Run("futures capabilities", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		ex.SetDefaults()
		assert.Equal(t, exchange.FuturesCapabilities{
			FundingRates:        true,
			FundingRateBatching: map[asset.Item]bool{asset.Futures: true},
			SupportedFundingRateFrequencies: map[kline.Interval]bool{
				kline.OneHour:   true,
				kline.FourHour:  true,
				kline.EightHour: true,
				kline.OneDay:    true,
			},
			Positions: true,
			Leverage:  true,
			OpenInterest: exchange.OpenInterestSupport{
				Supported:          true,
				SupportedViaTicker: true,
				SupportsRestBatch:  true,
			},
		}, ex.Features.Supports.FuturesCapabilities, "the futures capabilities should match the implemented wrapper methods")
		_, err := ex.CurrencyPairs.Get(asset.Futures)
		assert.NoError(t, err, "the futures pair store should be set up")
	})
}
