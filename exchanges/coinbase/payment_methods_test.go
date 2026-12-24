package coinbase

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
)

func TestGetPaymentMethod(t *testing.T) { //nolint:tparallel // the live case runs before the cases on local servers
	t.Parallel()
	_, err := e.GetPaymentMethod(t.Context(), "")
	require.ErrorIs(t, err, errPaymentMethodIDRequired, "GetPaymentMethod must require a payment method ID")

	// The docs' example payment method
	paymentMethodID := "8bfc20d7-f7c6-4422-bf07-8243ca4169fe"
	// The live case runs first and may set paymentMethodID, which the cases on local servers then use, as one test ran
	// them in turn
	t.Run("returns the payment method", func(t *testing.T) {
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		if !mockTests {
			methods, err := e.ListPaymentMethods(t.Context())
			require.NoError(t, err, "ListPaymentMethods must not error")
			if len(methods) == 0 {
				t.Skip("the account has no payment methods")
			}
			paymentMethodID = methods[0].ID
		}
		resp, err := e.GetPaymentMethod(t.Context(), paymentMethodID)
		require.NoError(t, err, "GetPaymentMethod must not error")
		if mockTests && !e.HTTPRecording {
			exp := &PaymentMethod{
				ID:            "8bfc20d7-f7c6-4422-bf07-8243ca4169fe",
				Type:          "ACH",
				Name:          "ALLY BANK ******1234",
				Currency:      currency.USD,
				Verified:      true,
				AllowBuy:      true,
				AllowSell:     true,
				AllowDeposit:  true,
				AllowWithdraw: true,
				CreatedAt:     time.Date(2021, 5, 31, 9, 59, 59, 0, time.UTC),
				UpdatedAt:     time.Date(2021, 5, 31, 9, 59, 59, 0, time.UTC),
			}
			assert.Equal(t, exp, resp, "GetPaymentMethod should decode every field")
		} else if !mockTests {
			assert.Equal(t, paymentMethodID, resp.ID, "GetPaymentMethod should return the payment method")
		}
	})

	_, err = newJWTCheckingServerExchange(t, `null`).GetPaymentMethod(t.Context(), paymentMethodID)
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetPaymentMethod should error for a null response")
	_, err = newJWTCheckingServerExchange(t, `{"payment_method":null}`).GetPaymentMethod(t.Context(), paymentMethodID)
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetPaymentMethod should error for a null payment method")
	_, err = newUnavailableServerExchange(t).GetPaymentMethod(t.Context(), paymentMethodID)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetPaymentMethod should return the request failure")
}

func TestListPaymentMethods(t *testing.T) { //nolint:tparallel // the live case runs before the cases on local servers
	t.Parallel()
	// The live case runs first, as the cases on local servers after it call the same method
	t.Run("lists the payment methods", func(t *testing.T) {
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		resp, err := e.ListPaymentMethods(t.Context())
		require.NoError(t, err, "ListPaymentMethods must not error")
		if mockTests && !e.HTTPRecording {
			exp := []PaymentMethod{
				{
					ID:            "8bfc20d7-f7c6-4422-bf07-8243ca4169fe",
					Type:          "ACH",
					Name:          "ALLY BANK ******1234",
					Currency:      currency.USD,
					Verified:      true,
					AllowBuy:      true,
					AllowSell:     true,
					AllowDeposit:  true,
					AllowWithdraw: true,
					CreatedAt:     time.Date(2021, 5, 31, 9, 59, 59, 0, time.UTC),
					UpdatedAt:     time.Date(2021, 5, 31, 9, 59, 59, 0, time.UTC),
				},
			}
			assert.Equal(t, exp, resp, "ListPaymentMethods should decode every field")
		} else if !mockTests {
			for i := range resp {
				assert.NotEmptyf(t, resp[i].ID, "ListPaymentMethods should return payment method %d's ID", i)
			}
		}
	})

	resp, err := newJWTCheckingServerExchange(t, `{"payment_methods":[]}`).ListPaymentMethods(t.Context())
	require.NoError(t, err, "ListPaymentMethods must not error for an empty response")
	assert.Empty(t, resp, "ListPaymentMethods should return no payment methods for an empty response")
	_, err = newUnavailableServerExchange(t).ListPaymentMethods(t.Context())
	assert.ErrorIs(t, err, request.ErrBadStatus, "ListPaymentMethods should return the request failure")
}
