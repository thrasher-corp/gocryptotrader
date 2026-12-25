package bybit

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/types"
)

func TestGetAnnouncements(t *testing.T) {
	t.Parallel()
	_, err := e.GetAnnouncements(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetAnnouncements must reject a nil request")
	_, err = e.GetAnnouncements(t.Context(), &AnnouncementsRequest{})
	require.ErrorIs(t, err, errLocaleRequired, "GetAnnouncements must reject an empty locale")

	result, err := e.GetAnnouncements(t.Context(), &AnnouncementsRequest{Locale: "en-US", Type: "latest_bybit_news", Tag: "Spot", Page: 1, Limit: 1})
	require.NoError(t, err, "GetAnnouncements must not error")
	if mockTests && !e.HTTPRecording {
		exp := &AnnouncementsResponse{
			Total: 331,
			List: []Announcement{
				{
					Title:       "Bybit AI Now Supports Main Account Operations",
					Description: "Bybit AI Now Supports Main Account Operations",
					Type: AnnouncementType{
						Title: "Latest Bybit News",
						Key:   "latest_bybit_news",
					},
					Tags:               []string{"Spot", "Latest Updates", "Upgrades"},
					URL:                "https://announcements.bybit.com/en-US/article/bybit-ai-now-supports-main-account-operations--art91af7ea2483b/",
					DateTimestamp:      types.Time(time.UnixMilli(1790568000000)),
					StartDateTimestamp: types.Time(time.UnixMilli(1790568000000)),
					EndDateTimestamp:   types.Time(time.UnixMilli(1798675200000)),
					PublishTime:        types.Time(time.UnixMilli(1790676068000)),
				},
			},
		}
		assert.Equal(t, exp, result, "GetAnnouncements should decode every field")
		return
	}
	assert.NotEmpty(t, result.List, "GetAnnouncements should return announcements")
}

func TestRequestDemoTradingFunds(t *testing.T) {
	t.Parallel()
	err := e.RequestDemoTradingFunds(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "RequestDemoTradingFunds must reject a nil request")
	testRequestBody(t, "no funds", `{"adjustType":1}`, func(ex *Exchange) error {
		return ex.RequestDemoTradingFunds(t.Context(), &DemoTradingFundsRequest{AdjustType: 1})
	})
	testRequestBody(t, "funds without a coin or an amount", `{"utaDemoApplyMoney":[{"coin":"USDT"},{"amountStr":"1"}]}`, func(ex *Exchange) error {
		return ex.RequestDemoTradingFunds(t.Context(), &DemoTradingFundsRequest{UnifiedTradingAccountDemoApplyMoney: []DemoApplyMoney{{Coin: currency.USDT}, {Amount: 1}}})
	})

	if !mockTests {
		t.Run("live demo account", func(t *testing.T) {
			t.Parallel()
			ex := testInstance(t)
			sharedtestvalues.SetTestCredentials(ex, demoAPICredentials)
			sharedtestvalues.SkipTestIfCredentialsUnset(t, ex, canManipulateRealOrders)
			err := ex.RequestDemoTradingFunds(t.Context(), &DemoTradingFundsRequest{UnifiedTradingAccountDemoApplyMoney: []DemoApplyMoney{{Coin: currency.USDT, Amount: 100}}})
			require.NoError(t, err, "RequestDemoTradingFunds must not error with a demo account's keys")
		})
		return
	}
	if e.HTTPRecording {
		t.Skip("The mocked request is not sent while recording, as it would add funds to the account")
	}
	// The mock serves every URL key, the demo trading host's RestSandbox included
	err = e.RequestDemoTradingFunds(t.Context(), &DemoTradingFundsRequest{
		AdjustType: 1,
		UnifiedTradingAccountDemoApplyMoney: []DemoApplyMoney{
			{Coin: currency.USDT, Amount: 109},
			{Coin: currency.ETH, Amount: 1},
		},
	})
	require.NoError(t, err, "RequestDemoTradingFunds must not error")
}

func TestCreateDemoAccount(t *testing.T) {
	t.Parallel()
	requireRefusal(t, func(ex *Exchange) error {
		_, err := ex.CreateDemoAccount(t.Context())
		return err
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.CreateDemoAccount(t.Context())
	require.NoError(t, err, "CreateDemoAccount must not error")
	if mockTests && !e.HTTPRecording {
		assert.Equal(t, &CreateDemoAccountResponse{SubMemberID: "100000001"}, result, "CreateDemoAccount should decode every field")
		return
	}
	assert.NotEmpty(t, result.SubMemberID, "CreateDemoAccount should return the demo account ID")
}
