package slippage

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/bitstamp"
	gctorder "github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	"github.com/thrasher-corp/gocryptotrader/types/decimal"
)

func TestRandomSlippage(t *testing.T) {
	t.Parallel()
	resp := EstimateSlippagePercentage(decimal.NewFromInt(80), decimal.NewFromInt(100))
	assert.True(t, resp.GreaterThanOrEqual(decimal.MustFromFloat(0.8)), "result should be greater than or equal to 0.8")
	assert.True(t, resp.LessThan(decimal.NewFromInt(1)), "result should be less than 1")
}

func TestCalculateSlippageByOrderbook(t *testing.T) {
	t.Parallel()
	b := bitstamp.Exchange{}
	b.SetDefaults()
	exch := testexch.OfflineIfMocked(&b)

	cp := currency.NewBTCUSD()
	ob, err := exch.UpdateOrderbook(t.Context(), cp, asset.Spot)
	require.NoError(t, err, "UpdateOrderbook must not error")

	amountOfFunds := decimal.NewFromInt(1000)
	feeRate := decimal.MustFromFloat(0.03)
	price, amount, err := CalculateSlippageByOrderbook(ob, gctorder.Buy, amountOfFunds, feeRate)
	require.NoError(t, err, "CalculateSlippageByOrderbook must not error")
	orderSize := price.Mul(amount).Add(price.Mul(amount).Mul(feeRate))
	assert.True(t, orderSize.LessThan(amountOfFunds), "order size should be less than funds")

	for _, tc := range []struct {
		name string
		asks orderbook.Levels
		err  error
	}{
		{name: "maximum price of zero", asks: orderbook.Levels{{Price: -1, Amount: 1}, {Price: 0, Amount: 1}}, err: errMaximumPriceZero},
		{name: "maximum price below zero", asks: orderbook.Levels{{Price: -2, Amount: 1}, {Price: -1, Amount: 1}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, _, err := CalculateSlippageByOrderbook(&orderbook.Book{Asks: tc.asks}, gctorder.Buy, amountOfFunds, feeRate)
			assert.ErrorIs(t, err, tc.err, "CalculateSlippageByOrderbook should only refuse a maximum price of zero, which it cannot divide by")
		})
	}
}
