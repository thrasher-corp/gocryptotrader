package binance

import (
	"context"
	"math"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/order/limits"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/types"
)

func TestGetSimpleEarnCollateralRecord(t *testing.T) {
	t.Parallel()
	_, err := e.GetSimpleEarnCollateralRecord(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetSimpleEarnCollateralRecord must reject a nil request")
	startTime, endTime := getTime()
	_, err = e.GetSimpleEarnCollateralRecord(t.Context(), &SimpleEarnCollateralRecordRequest{StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetSimpleEarnCollateralRecord must reject a start after the end")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetSimpleEarnCollateralRecord(t.Context(), &SimpleEarnCollateralRecordRequest{ProductID: "USDT001", StartTime: startTime, EndTime: endTime, Size: 10})
	require.NoError(t, err, "GetSimpleEarnCollateralRecord must not error")
	if mockTests && !e.HTTPRecording {
		exp := &SimpleEarnCollateralRecordResponse{
			Rows: []SimpleEarnCollateralRecord{
				{
					Amount:      100,
					ProductID:   "USDT001",
					Asset:       currency.USDT,
					CreateTime:  types.Time(time.Unix(1744156800, 0)),
					Type:        "REPAY",
					ProductName: "USDT",
					OrderID:     26055,
				},
			},
			Total: 1,
		}
		assert.Equal(t, exp, result, "GetSimpleEarnCollateralRecord should decode every field")
		return
	}
	assert.NotNil(t, result, "GetSimpleEarnCollateralRecord should return a result")
}

func TestGetFlexiblePersonalLeftQuota(t *testing.T) {
	t.Parallel()
	_, err := e.GetFlexiblePersonalLeftQuota(t.Context(), "")
	require.ErrorIs(t, err, errProductIDRequired, "GetFlexiblePersonalLeftQuota must reject an empty product ID")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetFlexiblePersonalLeftQuota(t.Context(), "BTC001")
	require.NoError(t, err, "GetFlexiblePersonalLeftQuota must not error")
	if mockTests && !e.HTTPRecording {
		exp := &SimpleEarnPersonalLeftQuotaResponse{
			LeftPersonalQuota: 1000,
		}
		assert.Equal(t, exp, result, "GetFlexiblePersonalLeftQuota should decode every field")
		return
	}
	assert.NotNil(t, result, "GetFlexiblePersonalLeftQuota should return a result")
}

func TestGetFlexibleProductPosition(t *testing.T) {
	t.Parallel()
	_, err := e.GetFlexibleProductPosition(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetFlexibleProductPosition must reject a nil request")

	testRequestFields(t, exactRequest{"signed GET sapi.test/sapi/v1/simple-earn/flexible/position?asset=BTC&current=2&productId=BTC001&size=10", "{}"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.GetFlexibleProductPosition(ctx, &SimpleEarnFlexiblePositionRequest{Asset: currency.BTC, ProductID: "BTC001", Current: 2, Size: 10})
	})
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetFlexibleProductPosition(t.Context(), &SimpleEarnFlexiblePositionRequest{Asset: currency.BTC, Size: 10})
	require.NoError(t, err, "GetFlexibleProductPosition must not error")
	if mockTests && !e.HTTPRecording {
		exp := &SimpleEarnFlexiblePositionResponse{
			Rows: []SimpleEarnFlexiblePosition{
				{
					TotalAmount: 0.7546,
					TierAnnualPercentageRate: map[string]float64{
						"0-5BTC":  0.05,
						"5-10BTC": 0.03,
					},
					LatestAnnualPercentageRate:     0.02599895,
					YesterdayAirdropPercentageRate: 0.02599895,
					Asset:                          currency.BTC,
					AirDropAsset:                   currency.BETH,
					CanRedeem:                      true,
					CollateralAmount:               0.23223121,
					ProductID:                      "BTC001",
					YesterdayRealTimeRewards:       0.00010293,
					CumulativeBonusRewards:         0.00022759,
					CumulativeRealTimeRewards:      0.00022759,
					CumulativeTotalRewards:         0.00045518,
					AutoSubscribe:                  true,
				},
			},
			Total: 1,
		}
		assert.Equal(t, exp, result, "GetFlexibleProductPosition should decode every field")
		return
	}
	assert.NotNil(t, result, "GetFlexibleProductPosition should return a result")
}

func TestGetFlexibleRedemptionRecord(t *testing.T) {
	t.Parallel()
	_, err := e.GetFlexibleRedemptionRecord(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetFlexibleRedemptionRecord must reject a nil request")
	startTime, endTime := getTime()
	_, err = e.GetFlexibleRedemptionRecord(t.Context(), &SimpleEarnFlexibleRedemptionRecordRequest{StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetFlexibleRedemptionRecord must reject a start after the end")

	testRequestFields(t, exactRequest{"signed GET sapi.test/sapi/v1/simple-earn/flexible/history/redemptionRecord?asset=LTC&current=2&productId=LTC001&redeemId=1234&size=12", "{}"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.GetFlexibleRedemptionRecord(ctx, &SimpleEarnFlexibleRedemptionRecordRequest{ProductID: "LTC001", RedeemID: 1234, Asset: currency.LTC, Current: 2, Size: 12})
	})
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetFlexibleRedemptionRecord(t.Context(), &SimpleEarnFlexibleRedemptionRecordRequest{RedeemID: 1234, Asset: currency.LTC, StartTime: startTime, EndTime: endTime, Size: 12})
	require.NoError(t, err, "GetFlexibleRedemptionRecord must not error")
	if mockTests && !e.HTTPRecording {
		exp := &SimpleEarnFlexibleRedemptionRecordResponse{
			Rows: []SimpleEarnFlexibleRedemption{
				{
					Amount:             10.54,
					Asset:              currency.LTC,
					Time:               types.Time(time.Unix(1744156800, 0)),
					ProjectID:          "LTC001",
					RedeemID:           1234,
					DestinationAccount: "SPOT",
					Status:             "PAID",
				},
			},
			Total: 1,
		}
		assert.Equal(t, exp, result, "GetFlexibleRedemptionRecord should decode every field")
		return
	}
	assert.NotNil(t, result, "GetFlexibleRedemptionRecord should return a result")
}

func TestGetFlexibleRewardHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetFlexibleRewardHistory(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetFlexibleRewardHistory must reject a nil request")
	startTime, endTime := getTime()
	_, err = e.GetFlexibleRewardHistory(t.Context(), &SimpleEarnFlexibleRewardHistoryRequest{StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetFlexibleRewardHistory must reject a start after the end")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetFlexibleRewardHistory(t.Context(), &SimpleEarnFlexibleRewardHistoryRequest{
		ProductID: "BTC001",
		Asset:     currency.BTC,
		Type:      "REALTIME",
		StartTime: startTime,
		EndTime:   endTime,
		Current:   1,
		Size:      10,
	})
	require.NoError(t, err, "GetFlexibleRewardHistory must not error")
	if mockTests && !e.HTTPRecording {
		exp := &SimpleEarnFlexibleRewardHistoryResponse{
			Rows: []SimpleEarnFlexibleReward{
				{
					Asset:     currency.BTC,
					Rewards:   0.00006408,
					ProjectID: "BTC001",
					Type:      "REALTIME",
					Time:      types.Time(time.Unix(1744156800, 0)),
				},
			},
			Total: 1,
		}
		assert.Equal(t, exp, result, "GetFlexibleRewardHistory should decode every field")
		return
	}
	assert.NotNil(t, result, "GetFlexibleRewardHistory should return a result")
}

func TestGetFlexibleSubscriptionPreview(t *testing.T) {
	t.Parallel()
	_, err := e.GetFlexibleSubscriptionPreview(t.Context(), "", 0.0001)
	require.ErrorIs(t, err, errProductIDRequired, "GetFlexibleSubscriptionPreview must reject an empty product ID")
	_, err = e.GetFlexibleSubscriptionPreview(t.Context(), "BTC001", 0)
	require.ErrorIs(t, err, limits.ErrAmountBelowMin, "GetFlexibleSubscriptionPreview must reject a zero amount")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetFlexibleSubscriptionPreview(t.Context(), "BTC001", 0.0001)
	require.NoError(t, err, "GetFlexibleSubscriptionPreview must not error")
	if mockTests && !e.HTTPRecording {
		exp := &SimpleEarnFlexibleSubscriptionPreviewResponse{
			TotalAmount:                   0.0101,
			RewardAsset:                   currency.BTC,
			AirDropAsset:                  currency.BETH,
			EstimatedDailyBonusRewards:    0.00000001,
			EstimatedDailyRealTimeRewards: 0.00000003,
			EstimatedDailyAirdropRewards:  0.00000002,
		}
		assert.Equal(t, exp, result, "GetFlexibleSubscriptionPreview should decode every field")
		return
	}
	assert.NotNil(t, result, "GetFlexibleSubscriptionPreview should return a result")
}

func TestGetFlexibleSubscriptionRecord(t *testing.T) {
	t.Parallel()
	_, err := e.GetFlexibleSubscriptionRecord(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetFlexibleSubscriptionRecord must reject a nil request")
	startTime, endTime := getTime()
	_, err = e.GetFlexibleSubscriptionRecord(t.Context(), &SimpleEarnFlexibleSubscriptionRecordRequest{StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetFlexibleSubscriptionRecord must reject a start after the end")

	testRequestFields(t, exactRequest{"signed GET sapi.test/sapi/v1/simple-earn/flexible/history/subscriptionRecord?asset=ETH&current=2&productId=ETH001&purchaseId=26055&size=100", "{}"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.GetFlexibleSubscriptionRecord(ctx, &SimpleEarnFlexibleSubscriptionRecordRequest{ProductID: "ETH001", PurchaseID: 26055, Asset: currency.ETH, Current: 2, Size: 100})
	})
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetFlexibleSubscriptionRecord(t.Context(), &SimpleEarnFlexibleSubscriptionRecordRequest{Asset: currency.ETH, StartTime: startTime, EndTime: endTime, Current: 1, Size: 100})
	require.NoError(t, err, "GetFlexibleSubscriptionRecord must not error")
	if mockTests && !e.HTTPRecording {
		exp := &SimpleEarnFlexibleSubscriptionRecordResponse{
			Rows: []SimpleEarnFlexibleSubscription{
				{
					Amount:            100,
					Asset:             currency.ETH,
					Time:              types.Time(time.Unix(1744156800, 0)),
					PurchaseID:        26055,
					ProductID:         "ETH001",
					Type:              "AUTO",
					SourceAccount:     "SPOT",
					AmountFromSpot:    30,
					AmountFromFunding: 70,
					Status:            "SUCCESS",
				},
			},
			Total: 1,
		}
		assert.Equal(t, exp, result, "GetFlexibleSubscriptionRecord should decode every field")
		return
	}
	assert.NotNil(t, result, "GetFlexibleSubscriptionRecord should return a result")
}

func TestGetLockedPersonalLeftQuota(t *testing.T) {
	t.Parallel()
	_, err := e.GetLockedPersonalLeftQuota(t.Context(), "")
	require.ErrorIs(t, err, errProjectIDRequired, "GetLockedPersonalLeftQuota must reject an empty project ID")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetLockedPersonalLeftQuota(t.Context(), "Axs*90")
	require.NoError(t, err, "GetLockedPersonalLeftQuota must not error")
	if mockTests && !e.HTTPRecording {
		exp := &SimpleEarnPersonalLeftQuotaResponse{
			LeftPersonalQuota: 2000,
		}
		assert.Equal(t, exp, result, "GetLockedPersonalLeftQuota should decode every field")
		return
	}
	assert.NotNil(t, result, "GetLockedPersonalLeftQuota should return a result")
}

func TestGetLockedProductPosition(t *testing.T) {
	t.Parallel()
	_, err := e.GetLockedProductPosition(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetLockedProductPosition must reject a nil request")

	testRequestFields(t, exactRequest{"signed GET sapi.test/sapi/v1/simple-earn/locked/position?asset=ETH&current=2&positionId=123123&projectId=Eth%2A90&size=12", "{}"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.GetLockedProductPosition(ctx, &SimpleEarnLockedPositionRequest{Asset: currency.ETH, PositionID: 123123, ProjectID: "Eth*90", Current: 2, Size: 12})
	})
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetLockedProductPosition(t.Context(), &SimpleEarnLockedPositionRequest{Asset: currency.ETH, Size: 12})
	require.NoError(t, err, "GetLockedProductPosition must not error")
	if mockTests && !e.HTTPRecording {
		exp := &SimpleEarnLockedPositionResponse{
			Rows: []SimpleEarnLockedPosition{
				{
					PositionID:                 123123,
					ParentPositionID:           123122,
					ProjectID:                  "Eth*90",
					Asset:                      currency.ETH,
					Amount:                     1.22092029,
					PurchaseTime:               types.Time(time.Unix(1744156800, 0)),
					DurationInDays:             90,
					AccrualDays:                4,
					RewardAsset:                currency.ETH,
					APY:                        0.2032,
					RewardAmount:               0.00517181,
					ExtraRewardAsset:           currency.BNB,
					ExtraRewardAPR:             0.0203,
					EstimatedExtraRewardAmount: 0.00517181,
					BoostRewardAsset:           currency.ETH,
					BoostAPR:                   0.0121,
					TotalBoostRewardAmount:     0.00398201,
					NextPay:                    0.00129295,
					NextPayDate:                types.Time(time.Unix(1744243200, 0)),
					PayPeriodInDays:            1,
					RedeemAmountEarly:          1.21092029,
					RewardsEndDate:             types.Time(time.Unix(1751932800, 0)),
					DeliverDate:                types.Time(time.Unix(1752019200, 0)),
					RedeemPeriodInDays:         1,
					RedeemingAmount:            0.2323,
					RedeemTo:                   "FLEXIBLE",
					PartialAmountDeliverDate:   types.Time(time.Unix(1752019200, 0)),
					CanRedeemEarly:             true,
					CanFastRedemption:          true,
					AutoSubscribe:              true,
					Type:                       "AUTO",
					Status:                     "HOLDING",
					CanReStake:                 true,
				},
			},
			Total: 1,
		}
		assert.Equal(t, exp, result, "GetLockedProductPosition should decode every field")
		return
	}
	assert.NotNil(t, result, "GetLockedProductPosition should return a result")
}

func TestGetLockedRedemptionRecord(t *testing.T) {
	t.Parallel()
	_, err := e.GetLockedRedemptionRecord(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetLockedRedemptionRecord must reject a nil request")
	startTime, endTime := getTime()
	_, err = e.GetLockedRedemptionRecord(t.Context(), &SimpleEarnLockedRedemptionRecordRequest{StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetLockedRedemptionRecord must reject a start after the end")

	testRequestFields(t, exactRequest{"signed GET sapi.test/sapi/v1/simple-earn/locked/history/redemptionRecord?asset=LTC&current=2&positionId=123123&redeemId=1234&size=12", "{}"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.GetLockedRedemptionRecord(ctx, &SimpleEarnLockedRedemptionRecordRequest{PositionID: 123123, RedeemID: 1234, Asset: currency.LTC, Current: 2, Size: 12})
	})
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetLockedRedemptionRecord(t.Context(), &SimpleEarnLockedRedemptionRecordRequest{RedeemID: 1234, Asset: currency.LTC, StartTime: startTime, EndTime: endTime, Size: 12})
	require.NoError(t, err, "GetLockedRedemptionRecord must not error")
	if mockTests && !e.HTTPRecording {
		exp := &SimpleEarnLockedRedemptionRecordResponse{
			Rows: []SimpleEarnLockedRedemption{
				{
					PositionID:                 123123,
					RedeemID:                   1234,
					Time:                       types.Time(time.Unix(1744156800, 0)),
					Asset:                      currency.LTC,
					LockPeriodInDays:           30,
					Amount:                     21.23223,
					OriginalAmount:             21.23224232,
					Type:                       "MATURE",
					DeliverDate:                types.Time(time.Unix(1744156800, 0)),
					LossAmount:                 0.00001232,
					IsComplete:                 true,
					RewardAsset:                currency.LTC,
					RewardAmount:               0.17181528,
					ExtraRewardAsset:           currency.BNB,
					EstimatedExtraRewardAmount: 0.01718152,
					Status:                     "PAID",
				},
			},
			Total: 1,
		}
		assert.Equal(t, exp, result, "GetLockedRedemptionRecord should decode every field")
		return
	}
	assert.NotNil(t, result, "GetLockedRedemptionRecord should return a result")
}

func TestGetLockedRewardHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetLockedRewardHistory(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetLockedRewardHistory must reject a nil request")
	startTime, endTime := getTime()
	_, err = e.GetLockedRewardHistory(t.Context(), &SimpleEarnLockedRewardHistoryRequest{StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetLockedRewardHistory must reject a start after the end")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetLockedRewardHistory(t.Context(), &SimpleEarnLockedRewardHistoryRequest{PositionID: 12345, Asset: currency.BTC, StartTime: startTime, EndTime: endTime, Current: 10, Size: 40})
	require.NoError(t, err, "GetLockedRewardHistory must not error")
	if mockTests && !e.HTTPRecording {
		exp := &SimpleEarnLockedRewardHistoryResponse{
			Rows: []SimpleEarnLockedReward{
				{
					PositionID:       12345,
					Time:             types.Time(time.Unix(1744156800, 0)),
					Asset:            currency.BTC,
					LockPeriodInDays: 30,
					Amount:           0.00021312,
					Type:             "Locked Rewards",
				},
			},
			Total: 1,
		}
		assert.Equal(t, exp, result, "GetLockedRewardHistory should decode every field")
		return
	}
	assert.NotNil(t, result, "GetLockedRewardHistory should return a result")
}

func TestGetLockedSubscriptionPreview(t *testing.T) {
	t.Parallel()
	_, err := e.GetLockedSubscriptionPreview(t.Context(), "", 0.1234, false)
	require.ErrorIs(t, err, errProjectIDRequired, "GetLockedSubscriptionPreview must reject an empty project ID")
	_, err = e.GetLockedSubscriptionPreview(t.Context(), "Axs*90", 0, false)
	require.ErrorIs(t, err, limits.ErrAmountBelowMin, "GetLockedSubscriptionPreview must reject a zero amount")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetLockedSubscriptionPreview(t.Context(), "Axs*90", 0.1234, false)
	require.NoError(t, err, "GetLockedSubscriptionPreview must not error")
	if mockTests && !e.HTTPRecording {
		exp := []SimpleEarnLockedSubscriptionPreviewResponse{
			{
				RewardAsset:                     currency.AXS,
				TotalRewardAmount:               0.00517181,
				ExtraRewardAsset:                currency.BNB,
				EstimatedTotalExtraRewardAmount: 0.00051718,
				BoostRewardAsset:                currency.AXS,
				EstimatedDailyRewardAmount:      0.00005746,
				NextPay:                         0.00005746,
				NextPayDate:                     types.Time(time.Unix(1744243200, 0)),
				ValueDate:                       types.Time(time.Unix(1744243200, 0)),
				RewardsEndDate:                  types.Time(time.Unix(1752019200, 0)),
				DeliverDate:                     types.Time(time.Unix(1752105600, 0)),
				NextSubscriptionDate:            types.Time(time.Unix(1752105600, 0)),
			},
		}
		assert.Equal(t, exp, result, "GetLockedSubscriptionPreview should decode every field")
		return
	}
	assert.NotNil(t, result, "GetLockedSubscriptionPreview should return a result")
}

func TestGetLockedSubscriptionRecord(t *testing.T) {
	t.Parallel()
	_, err := e.GetLockedSubscriptionRecord(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetLockedSubscriptionRecord must reject a nil request")
	startTime, endTime := getTime()
	_, err = e.GetLockedSubscriptionRecord(t.Context(), &SimpleEarnLockedSubscriptionRecordRequest{StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetLockedSubscriptionRecord must reject a start after the end")

	testRequestFields(t, exactRequest{"signed GET sapi.test/sapi/v1/simple-earn/locked/history/subscriptionRecord?asset=ETH&current=2&purchaseId=26055&size=100", "{}"}, func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.GetLockedSubscriptionRecord(ctx, &SimpleEarnLockedSubscriptionRecordRequest{PurchaseID: 26055, Asset: currency.ETH, Current: 2, Size: 100})
	})
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetLockedSubscriptionRecord(t.Context(), &SimpleEarnLockedSubscriptionRecordRequest{Asset: currency.ETH, StartTime: startTime, EndTime: endTime, Current: 1, Size: 100})
	require.NoError(t, err, "GetLockedSubscriptionRecord must not error")
	if mockTests && !e.HTTPRecording {
		exp := &SimpleEarnLockedSubscriptionRecordResponse{
			Rows: []SimpleEarnLockedSubscription{
				{
					PositionID:        123123,
					PurchaseID:        "26055",
					ProjectID:         "Eth*90",
					Time:              types.Time(time.Unix(1744156800, 0)),
					Asset:             currency.ETH,
					Amount:            1.22092029,
					LockPeriodInDays:  90,
					Type:              "AUTO",
					SourceAccount:     "SPOTANDFUNDING",
					AmountFromSpot:    0.5,
					AmountFromFunding: 0.72092029,
					Status:            "SUCCESS",
				},
			},
			Total: 1,
		}
		assert.Equal(t, exp, result, "GetLockedSubscriptionRecord should decode every field")
		return
	}
	assert.NotNil(t, result, "GetLockedSubscriptionRecord should return a result")
}

func TestGetSimpleEarnRateHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetSimpleEarnRateHistory(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetSimpleEarnRateHistory must reject a nil request")
	_, err = e.GetSimpleEarnRateHistory(t.Context(), &SimpleEarnRateHistoryRequest{Size: 100})
	require.ErrorIs(t, err, errProductIDRequired, "GetSimpleEarnRateHistory must reject an empty product ID")
	startTime, endTime := getTime()
	_, err = e.GetSimpleEarnRateHistory(t.Context(), &SimpleEarnRateHistoryRequest{ProductID: "BTC001", StartTime: endTime, EndTime: startTime})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetSimpleEarnRateHistory must reject a start after the end")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetSimpleEarnRateHistory(t.Context(), &SimpleEarnRateHistoryRequest{
		ProductID: "BTC001",
		APRPeriod: "YEAR",
		StartTime: startTime,
		EndTime:   endTime,
		Current:   1,
		Size:      100,
	})
	require.NoError(t, err, "GetSimpleEarnRateHistory must not error")
	if mockTests && !e.HTTPRecording {
		exp := &SimpleEarnRateHistoryResponse{
			Rows: []SimpleEarnRate{
				{
					ProductID:            "BTC001",
					Asset:                currency.BTC,
					AnnualPercentageRate: 0.0412,
					Time:                 types.Time(time.Unix(1744156800, 0)),
				},
			},
			Total: 1,
		}
		assert.Equal(t, exp, result, "GetSimpleEarnRateHistory should decode every field")
		return
	}
	assert.NotNil(t, result, "GetSimpleEarnRateHistory should return a result")
}

func TestGetSimpleEarnFlexibleProductList(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetSimpleEarnFlexibleProductList(t.Context(), currency.BTC, 2, 10)
	require.NoError(t, err, "GetSimpleEarnFlexibleProductList must not error")
	if mockTests && !e.HTTPRecording {
		exp := &SimpleEarnFlexibleProductListResponse{
			Rows: []SimpleEarnFlexibleProduct{
				{
					Asset:                      currency.BTC,
					LatestAnnualPercentageRate: 0.05,
					TierAnnualPercentageRate: map[string]float64{
						"0-5BTC":  0.05,
						"5-10BTC": 0.03,
					},
					AirDropPercentageRate: 0.05,
					CanPurchase:           true,
					CanRedeem:             true,
					Hot:                   true,
					MinimumPurchaseAmount: 0.01,
					ProductID:             "BTC001",
					SubscriptionStartTime: types.Time(time.Unix(1646182276, 0)),
					Status:                "PURCHASING",
				},
				{
					Asset:                      currency.BTC,
					LatestAnnualPercentageRate: 0.03,
					TierAnnualPercentageRate: map[string]float64{
						"0-1BTC": 0.03,
					},
					AirDropPercentageRate: 0.01,
					CanRedeem:             true,
					IsSoldOut:             true,
					MinimumPurchaseAmount: 0.001,
					ProductID:             "BTC002",
					SubscriptionStartTime: types.Time(time.Unix(1646182276, 0)),
					Status:                "END",
				},
			},
			Total: 12,
		}
		assert.Equal(t, exp, result, "GetSimpleEarnFlexibleProductList should decode every field")
		return
	}
	assert.NotNil(t, result, "GetSimpleEarnFlexibleProductList should return a result")
}

func TestGetSimpleEarnLockedProducts(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetSimpleEarnLockedProducts(t.Context(), currency.BTC, 2, 10)
	require.NoError(t, err, "GetSimpleEarnLockedProducts must not error")
	if mockTests && !e.HTTPRecording {
		exp := &SimpleEarnLockedProductListResponse{
			Rows: []SimpleEarnLockedProduct{
				{
					ProjectID: "Btc*90",
					Detail: SimpleEarnLockedProductDetail{
						Asset:                 currency.BTC,
						RewardAsset:           currency.BTC,
						DurationInDays:        90,
						Renewable:             true,
						APR:                   0.0206,
						Status:                "PURCHASING",
						SubscriptionStartTime: types.Time(time.Unix(1646182276, 0)),
						ExtraRewardAsset:      currency.BNB,
						ExtraRewardAPR:        0.023,
						BoostRewardAsset:      currency.BTC,
						BoostAPR:              0.0121,
						BoostEndTime:          types.Time(time.Unix(1746748800, 0)),
					},
					Quota: SimpleEarnLockedProductQuota{
						TotalPersonalQuota: 2,
						Minimum:            0.001,
					},
				},
				{
					ProjectID: "Btc*120",
					Detail: SimpleEarnLockedProductDetail{
						Asset:                 currency.BTC,
						RewardAsset:           currency.BTC,
						DurationInDays:        120,
						IsSoldOut:             true,
						APR:                   0.0254,
						Status:                "END",
						SubscriptionStartTime: types.Time(time.Unix(1646182276, 0)),
						ExtraRewardAsset:      currency.BNB,
						ExtraRewardAPR:        0.021,
						BoostRewardAsset:      currency.BTC,
						BoostAPR:              0.0101,
						BoostEndTime:          types.Time(time.Unix(1746748800, 0)),
					},
					Quota: SimpleEarnLockedProductQuota{
						TotalPersonalQuota: 1,
						Minimum:            0.001,
					},
				},
			},
			Total: 12,
		}
		assert.Equal(t, exp, result, "GetSimpleEarnLockedProducts should decode every field")
		return
	}
	assert.NotNil(t, result, "GetSimpleEarnLockedProducts should return a result")
}

func TestRedeemFlexibleProduct(t *testing.T) {
	t.Parallel()
	_, err := e.RedeemFlexibleProduct(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "RedeemFlexibleProduct must reject a nil request")
	_, err = e.RedeemFlexibleProduct(t.Context(), &RedeemFlexibleProductRequest{Amount: 0.1234})
	require.ErrorIs(t, err, errProductIDRequired, "RedeemFlexibleProduct must reject an empty product ID")
	_, err = e.RedeemFlexibleProduct(t.Context(), &RedeemFlexibleProductRequest{ProductID: "BTC001"})
	require.ErrorIs(t, err, limits.ErrAmountBelowMin, "RedeemFlexibleProduct must reject a zero amount unless redeeming all")

	t.Run("negative amount", func(t *testing.T) {
		t.Parallel()
		ex, sent := newExactRequestsExchange(t, exactRequest{"signed POST sapi.test/sapi/v1/simple-earn/flexible/redeem?amount=-0.1234&productId=BTC001&redeemAll=true", `{"code":-1100,"msg":"Illegal characters found in a parameter."}`})
		_, err := ex.RedeemFlexibleProduct(t.Context(), &RedeemFlexibleProductRequest{ProductID: "BTC001", RedeemAll: true, Amount: -0.1234})
		assert.ErrorIs(t, err, errAPIResponse, "RedeemFlexibleProduct should return the refusal")
		assert.Equal(t, 1, sent(), "RedeemFlexibleProduct should send it for Binance to refuse")
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.RedeemFlexibleProduct(t.Context(), &RedeemFlexibleProductRequest{ProductID: "BTC001", Amount: 0.1234, DestinationAccount: "FUND"})
	require.NoError(t, err, "RedeemFlexibleProduct must not error")
	if mockTests && !e.HTTPRecording {
		exp := &SimpleEarnRedemptionResponse{
			RedeemID: 40607,
			Success:  true,
		}
		assert.Equal(t, exp, result, "RedeemFlexibleProduct should decode every field")
		return
	}
	assert.True(t, result.Success, "RedeemFlexibleProduct should succeed")
}

func TestRedeemLockedProduct(t *testing.T) {
	t.Parallel()
	_, err := e.RedeemLockedProduct(t.Context(), 0)
	require.ErrorIs(t, err, errPositionIDRequired, "RedeemLockedProduct must reject an empty position ID")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.RedeemLockedProduct(t.Context(), 12345)
	require.NoError(t, err, "RedeemLockedProduct must not error")
	if mockTests && !e.HTTPRecording {
		exp := &SimpleEarnRedemptionResponse{
			RedeemID: 40608,
			Success:  true,
		}
		assert.Equal(t, exp, result, "RedeemLockedProduct should decode every field")
		return
	}
	assert.True(t, result.Success, "RedeemLockedProduct should succeed")
}

func TestSetFlexibleAutoSubscribe(t *testing.T) {
	t.Parallel()
	_, err := e.SetFlexibleAutoSubscribe(t.Context(), "", true)
	require.ErrorIs(t, err, errProductIDRequired, "SetFlexibleAutoSubscribe must reject an empty product ID")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.SetFlexibleAutoSubscribe(t.Context(), "BTC001", true)
	require.NoError(t, err, "SetFlexibleAutoSubscribe must not error")
	if mockTests && !e.HTTPRecording {
		exp := &EarnSuccessResponse{
			Success: true,
		}
		assert.Equal(t, exp, result, "SetFlexibleAutoSubscribe should decode every field")
		return
	}
	assert.True(t, result.Success, "SetFlexibleAutoSubscribe should succeed")
}

func TestSetLockedAutoSubscribe(t *testing.T) {
	t.Parallel()
	_, err := e.SetLockedAutoSubscribe(t.Context(), 0, true)
	require.ErrorIs(t, err, errPositionIDRequired, "SetLockedAutoSubscribe must reject an empty position ID")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.SetLockedAutoSubscribe(t.Context(), 12345, true)
	require.NoError(t, err, "SetLockedAutoSubscribe must not error")
	if mockTests && !e.HTTPRecording {
		exp := &EarnSuccessResponse{
			Success: true,
		}
		assert.Equal(t, exp, result, "SetLockedAutoSubscribe should decode every field")
		return
	}
	assert.True(t, result.Success, "SetLockedAutoSubscribe should succeed")
}

func TestSetLockedProductRedeemOption(t *testing.T) {
	t.Parallel()
	_, err := e.SetLockedProductRedeemOption(t.Context(), 0, "FLEXIBLE")
	require.ErrorIs(t, err, errPositionIDRequired, "SetLockedProductRedeemOption must reject an empty position ID")
	_, err = e.SetLockedProductRedeemOption(t.Context(), 12345, "")
	require.ErrorIs(t, err, errRedemptionAccountRequired, "SetLockedProductRedeemOption must reject an empty redeem destination")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.SetLockedProductRedeemOption(t.Context(), 12345, "FLEXIBLE")
	require.NoError(t, err, "SetLockedProductRedeemOption must not error")
	if mockTests && !e.HTTPRecording {
		exp := &EarnSuccessResponse{
			Success: true,
		}
		assert.Equal(t, exp, result, "SetLockedProductRedeemOption should decode every field")
		return
	}
	assert.True(t, result.Success, "SetLockedProductRedeemOption should succeed")
}

func TestSimpleAccount(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.SimpleAccount(t.Context())
	require.NoError(t, err, "SimpleAccount must not error")
	if mockTests && !e.HTTPRecording {
		exp := &SimpleAccountResponse{
			TotalAmountInBTC:          0.01067982,
			TotalAmountInUSDT:         1077.1328923,
			TotalFlexibleAmountInBTC:  0.00532991,
			TotalFlexibleAmountInUSDT: 537.56644615,
			TotalLockedInBTC:          0.00534991,
			TotalLockedInUSDT:         539.56644615,
		}
		assert.Equal(t, exp, result, "SimpleAccount should decode every field")
		return
	}
	assert.NotNil(t, result, "SimpleAccount should return a result")
}

func TestSubscribeToFlexibleProducts(t *testing.T) {
	t.Parallel()
	_, err := e.SubscribeToFlexibleProducts(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "SubscribeToFlexibleProducts must reject a nil request")
	_, err = e.SubscribeToFlexibleProducts(t.Context(), &SubscribeFlexibleProductRequest{Amount: 1})
	require.ErrorIs(t, err, errProductIDRequired, "SubscribeToFlexibleProducts must reject an empty product ID")
	_, err = e.SubscribeToFlexibleProducts(t.Context(), &SubscribeFlexibleProductRequest{ProductID: "BTC001"})
	require.ErrorIs(t, err, limits.ErrAmountBelowMin, "SubscribeToFlexibleProducts must reject a zero amount")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.SubscribeToFlexibleProducts(t.Context(), &SubscribeFlexibleProductRequest{ProductID: "BTC001", Amount: 1, AutoSubscribe: new(true), SourceAccount: "FUND"})
	require.NoError(t, err, "SubscribeToFlexibleProducts must not error")
	if mockTests && !e.HTTPRecording {
		exp := &SimpleEarnFlexibleSubscriptionResponse{
			PurchaseID: 40607,
			Success:    true,
		}
		assert.Equal(t, exp, result, "SubscribeToFlexibleProducts should decode every field")
		return
	}
	assert.True(t, result.Success, "SubscribeToFlexibleProducts should succeed")
}

func TestSubscribeToLockedProducts(t *testing.T) {
	t.Parallel()
	_, err := e.SubscribeToLockedProducts(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "SubscribeToLockedProducts must reject a nil request")
	_, err = e.SubscribeToLockedProducts(t.Context(), &SubscribeLockedProductRequest{Amount: 1})
	require.ErrorIs(t, err, errProjectIDRequired, "SubscribeToLockedProducts must reject an empty project ID")
	_, err = e.SubscribeToLockedProducts(t.Context(), &SubscribeLockedProductRequest{ProjectID: "Axs*90"})
	require.ErrorIs(t, err, limits.ErrAmountBelowMin, "SubscribeToLockedProducts must reject a zero amount")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.SubscribeToLockedProducts(t.Context(), &SubscribeLockedProductRequest{
		ProjectID:     "Axs*90",
		Amount:        1,
		AutoSubscribe: new(true),
		SourceAccount: "SPOT",
		RedeemTo:      "FLEXIBLE",
	})
	require.NoError(t, err, "SubscribeToLockedProducts must not error")
	if mockTests && !e.HTTPRecording {
		exp := &SimpleEarnLockedSubscriptionResponse{
			PurchaseID: 40608,
			PositionID: "12345",
			Success:    true,
		}
		assert.Equal(t, exp, result, "SubscribeToLockedProducts should decode every field")
		return
	}
	assert.True(t, result.Success, "SubscribeToLockedProducts should succeed")
}

func TestSetCurrentSizeParams(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		current, size uint64
		exp           url.Values
	}{
		{name: "neither", exp: url.Values{"existing": {"kept"}}},
		{name: "current only", current: 2, exp: url.Values{"existing": {"kept"}, "current": {"2"}}},
		{name: "size only", size: 100, exp: url.Values{"existing": {"kept"}, "size": {"100"}}},
		{name: "both", current: 3, size: 50, exp: url.Values{"existing": {"kept"}, "current": {"3"}, "size": {"50"}}},
		{name: "full width integers", current: math.MaxUint64, size: math.MaxUint64, exp: url.Values{"existing": {"kept"}, "current": {"18446744073709551615"}, "size": {"18446744073709551615"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params := url.Values{"existing": {"kept"}}
			setCurrentSizeParams(params, tc.current, tc.size)
			assert.Equal(t, tc.exp, params, "setCurrentSizeParams should add only non-zero pagination fields and preserve existing fields")
		})
	}
}

func TestHistoryPageParams(t *testing.T) {
	t.Parallel()
	start, end := time.UnixMilli(1744103854944), time.UnixMilli(1744190254944)
	for _, tc := range []struct {
		name          string
		start, end    time.Time
		current, size uint64
		exp           url.Values
		err           error
	}{
		{name: "empty", exp: url.Values{}},
		{name: "start only", start: start, exp: url.Values{"startTime": {"1744103854944"}}},
		{name: "end only", end: end, exp: url.Values{"endTime": {"1744190254944"}}},
		{name: "pagination only", current: 2, size: 50, exp: url.Values{"current": {"2"}, "size": {"50"}}},
		{name: "all fields", start: start, end: end, current: 2, size: 50, exp: url.Values{"startTime": {"1744103854944"}, "endTime": {"1744190254944"}, "current": {"2"}, "size": {"50"}}},
		{name: "equal bounds", start: start, end: start, exp: url.Values{"startTime": {"1744103854944"}, "endTime": {"1744103854944"}}},
		{name: "reversed bounds", start: end, end: start, current: 2, size: 50, err: common.ErrStartAfterEnd},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params, err := historyPageParams(tc.start, tc.end, tc.current, tc.size)
			require.ErrorIs(t, err, tc.err, "historyPageParams must return the expected error")
			assert.Equal(t, tc.exp, params, "historyPageParams should combine inclusive millisecond bounds and pagination")
		})
	}
}
