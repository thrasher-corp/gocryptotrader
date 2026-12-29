package order

import (
	"cmp"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"testing"
	"time"
	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/margin"
	"github.com/thrasher-corp/gocryptotrader/exchanges/protocol"
	"github.com/thrasher-corp/gocryptotrader/exchanges/validate"
)

var errValidationCheckFailed = errors.New("validation check failed")

func TestSubmitValidate(t *testing.T) {
	t.Parallel()
	testPair := currency.NewPair(currency.BTC, currency.LTC)
	tester := []struct {
		ExpectedErr                     error
		Submit                          *Submit
		ValidOpts                       validate.Checker
		HasToPurchaseWithQuoteAmountSet bool
		HasToSellWithBaseAmountSet      bool
		RequiresID                      bool
	}{
		{
			ExpectedErr: ErrSubmissionIsNil,
			Submit:      nil,
		}, // nil struct
		{
			ExpectedErr: common.ErrExchangeNameNotSet,
			Submit:      &Submit{},
		}, // empty exchange
		{
			ExpectedErr: ErrPairIsEmpty,
			Submit:      &Submit{Exchange: "test"},
		}, // empty pair
		{
			ExpectedErr: ErrAssetNotSet,
			Submit:      &Submit{Exchange: "test", Pair: testPair},
		}, // valid pair but invalid asset
		{
			ExpectedErr: asset.ErrNotSupported,
			Submit: &Submit{
				Exchange:  "test",
				Pair:      testPair,
				AssetType: asset.All,
			},
		}, // valid pair but invalid asset
		{
			ExpectedErr: ErrSideIsInvalid,
			Submit: &Submit{
				Exchange:  "test",
				Pair:      testPair,
				AssetType: asset.Spot,
			},
		}, // valid pair but invalid order side
		{
			ExpectedErr: ErrInvalidTimeInForce,
			Submit: &Submit{
				Exchange:    "test",
				Pair:        testPair,
				AssetType:   asset.Spot,
				Side:        Ask,
				Type:        Market,
				TimeInForce: TimeInForce(89),
			},
		},
		{
			ExpectedErr: ErrTypeIsInvalid,
			Submit: &Submit{
				Exchange:  "test",
				Pair:      testPair,
				Side:      Buy,
				AssetType: asset.Spot,
			},
		}, // valid pair and order side but invalid order type
		{
			ExpectedErr: ErrTypeIsInvalid,
			Submit: &Submit{
				Exchange:  "test",
				Pair:      testPair,
				Side:      Sell,
				AssetType: asset.Spot,
			},
		}, // valid pair and order side but invalid order type
		{
			ExpectedErr: ErrTypeIsInvalid,
			Submit: &Submit{
				Exchange:  "test",
				Pair:      testPair,
				Side:      Bid,
				AssetType: asset.Spot,
			},
		}, // valid pair and order side but invalid order type
		{
			ExpectedErr: ErrTypeIsInvalid,
			Submit: &Submit{
				Exchange:  "test",
				Pair:      testPair,
				Side:      Ask,
				AssetType: asset.Spot,
			},
		}, // valid pair and order side but invalid order type
		{
			ExpectedErr: ErrAmountIsInvalid,
			Submit: &Submit{
				Exchange:  "test",
				Pair:      testPair,
				Side:      Ask,
				Type:      Market,
				AssetType: asset.Spot,
			},
		}, // valid pair, order side, type but invalid amount
		{
			ExpectedErr: ErrAmountIsInvalid,
			Submit: &Submit{
				Exchange:  "test",
				Pair:      testPair,
				Side:      Ask,
				Type:      Market,
				AssetType: asset.Spot,
				Amount:    -1,
			},
		}, // valid pair, order side, type but invalid amount
		{
			ExpectedErr: ErrAmountIsInvalid,
			Submit: &Submit{
				Exchange:    "test",
				Pair:        testPair,
				Side:        Ask,
				Type:        Market,
				AssetType:   asset.Spot,
				QuoteAmount: -1,
			},
		}, // valid pair, order side, type but invalid amount
		{
			ExpectedErr: ErrPriceMustBeSetIfLimitOrder,
			Submit: &Submit{
				Exchange:  "test",
				Pair:      testPair,
				Side:      Ask,
				Type:      Limit,
				Amount:    1,
				AssetType: asset.Spot,
			},
		}, // valid pair, order side, type, amount but invalid price
		{
			ExpectedErr: errValidationCheckFailed,
			Submit: &Submit{
				Exchange:  "test",
				Pair:      testPair,
				Side:      Ask,
				Type:      Limit,
				Amount:    1,
				Price:     1000,
				AssetType: asset.Spot,
			},
			ValidOpts: validate.Check(func() error { return errValidationCheckFailed }),
		}, // custom validation error check
		{
			ExpectedErr: nil,
			Submit: &Submit{
				Exchange:  "test",
				Pair:      testPair,
				Side:      Ask,
				Type:      Limit,
				Amount:    1,
				Price:     1000,
				AssetType: asset.Spot,
			},
			ValidOpts: validate.Check(func() error { return nil }),
		}, // valid order!
		{
			ExpectedErr: ErrAmountMustBeSet,
			Submit: &Submit{
				Exchange:  "test",
				Pair:      testPair,
				Side:      Buy,
				Type:      Market,
				Amount:    1,
				AssetType: asset.Spot,
			},
			HasToPurchaseWithQuoteAmountSet: true,
			ValidOpts:                       validate.Check(func() error { return nil }),
		},
		{
			ExpectedErr: ErrAmountMustBeSet,
			Submit: &Submit{
				Exchange:    "test",
				Pair:        testPair,
				Side:        Sell,
				Type:        Market,
				QuoteAmount: 1,
				AssetType:   asset.Spot,
			},
			HasToSellWithBaseAmountSet: true,
			ValidOpts:                  validate.Check(func() error { return nil }),
		},
		{
			ExpectedErr: ErrClientOrderIDMustBeSet,
			Submit: &Submit{
				Exchange:  "test",
				Pair:      testPair,
				Side:      Buy,
				Type:      Market,
				Amount:    1,
				AssetType: asset.Spot,
			},
			RequiresID: true,
			ValidOpts:  validate.Check(func() error { return nil }),
		},
		{
			ExpectedErr: nil,
			Submit: &Submit{
				Exchange:      "test",
				Pair:          testPair,
				Side:          Buy,
				Type:          Market,
				Amount:        1,
				AssetType:     asset.Spot,
				ClientOrderID: "69420",
			},
			RequiresID: true,
			ValidOpts:  validate.Check(func() error { return nil }),
		},
	}

	for x, tc := range tester {
		t.Run(strconv.Itoa(x), func(t *testing.T) {
			t.Parallel()
			requirements := protocol.TradingRequirements{
				SpotMarketBuyQuotation: tc.HasToPurchaseWithQuoteAmountSet,
				SpotMarketSellBase:     tc.HasToSellWithBaseAmountSet,
				ClientOrderID:          tc.RequiresID,
			}
			err := tc.Submit.Validate(requirements, tc.ValidOpts)
			assert.ErrorIs(t, err, tc.ExpectedErr)
		})
	}
}

func TestSubmit_DeriveSubmitResponse(t *testing.T) {
	t.Parallel()
	var s *Submit
	_, err := s.DeriveSubmitResponse("")
	require.ErrorIs(t, err, errOrderSubmitIsNil)

	s = &Submit{}
	_, err = s.DeriveSubmitResponse("")
	require.ErrorIs(t, err, ErrOrderIDNotSet)

	resp, err := s.DeriveSubmitResponse("1337")
	require.NoError(t, err)
	require.Equal(t, "1337", resp.OrderID)
	require.Equal(t, New, resp.Status)
	require.False(t, resp.Date.IsZero())
	assert.False(t, resp.LastUpdated.IsZero())
	t.Run("acknowledgement stays active until the venue reports execution", func(t *testing.T) {
		t.Parallel()
		for _, typ := range []Type{Market, Limit, LimitMaker, StopMarket, StopLimit, TakeProfitMarket, TrailingStop, OCO, OptimalLimit} {
			for _, side := range []Side{Buy, Sell, Bid, Ask, Long, Short} {
				t.Run(side.String()+" "+typ.String(), func(t *testing.T) {
					t.Parallel()
					submit := &Submit{Type: typ, Side: side, Amount: 1}
					response, err := submit.DeriveSubmitResponse("1")
					require.NoError(t, err, "DeriveSubmitResponse must accept the acknowledgement")
					assert.Equal(t, New, response.Status, "acknowledgement should report a new order")
					detail, err := response.DeriveDetail(uuid.NewV4())
					require.NoError(t, err, "the acknowledgement must map to an order detail")
					assert.True(t, detail.IsActive(), "the acknowledged order should stay eligible for polling")
					require.NoError(t, detail.UpdateOrderFromDetail(&Detail{
						Status: PartiallyFilled, Amount: 1, ExecutedAmount: 0.5, RemainingAmount: 0.5,
					}), "the partial fill must merge")
					assert.Equal(t, PartiallyFilled, detail.Status, "the partial fill should set the reported status")
					assert.True(t, detail.IsActive(), "the partially filled order should stay eligible for polling")
					require.NoError(t, detail.UpdateOrderFromDetail(&Detail{Status: PartiallyCancelled, Amount: 1, ExecutedAmount: 0.5}), "the terminal snapshot must merge")
					assert.False(t, detail.IsActive(), "the terminal snapshot should stop polling")
				})
			}
		}
	})
}

func TestSubmitResponse_DeriveDetail(t *testing.T) {
	t.Parallel()
	var s *SubmitResponse
	_, err := s.DeriveDetail(uuid.Nil())
	require.ErrorIs(t, err, errOrderSubmitResponseIsNil)

	id := uuid.NewV4()
	createdAt := time.Date(2025, time.January, 2, 3, 4, 5, 0, time.UTC)
	updatedAt := createdAt.Add(time.Minute)
	trade := TradeHistory{
		Price:     18,
		Amount:    19,
		Fee:       20,
		Exchange:  "trade-exchange",
		TID:       "trade-id",
		Timestamp: createdAt.Add(time.Second),
	}
	s = &SubmitResponse{
		Exchange:             "exchange",
		Type:                 Limit,
		Side:                 Buy,
		Pair:                 currency.NewBTCUSDT(),
		AssetType:            asset.Margin,
		TimeInForce:          GoodTillCancel,
		ReduceOnly:           true,
		Leverage:             2,
		Price:                3,
		Amount:               4,
		QuoteAmount:          5,
		ExecutedAmount:       6,
		ExecutedQuoteAmount:  7,
		RemainingAmount:      8,
		TriggerPrice:         9,
		ClientID:             "client-id",
		ClientOrderID:        "client-order-id",
		AverageExecutedPrice: 10,
		LastUpdated:          updatedAt,
		Date:                 createdAt,
		Status:               PartiallyFilled,
		OrderID:              "order-id",
		Trades:               []TradeHistory{trade},
		Fee:                  11,
		FeeAsset:             currency.USDT,
		BorrowSize:           12,
		LoanApplyID:          "loan-apply-id",
		MarginType:           margin.Isolated,
	}
	got, err := s.DeriveDetail(id)
	require.NoError(t, err)
	exp := &Detail{
		TimeInForce:          GoodTillCancel,
		ReduceOnly:           true,
		Leverage:             2,
		Price:                3,
		Amount:               4,
		TriggerPrice:         9,
		AverageExecutedPrice: 10,
		QuoteAmount:          5,
		ExecutedAmount:       6,
		RemainingAmount:      8,
		ExecutedQuoteAmount:  7,
		Fee:                  11,
		FeeAsset:             currency.USDT,
		Exchange:             "exchange",
		InternalOrderID:      id,
		OrderID:              "order-id",
		ClientOrderID:        "client-order-id",
		ClientID:             "client-id",
		Type:                 Limit,
		Side:                 Buy,
		Status:               PartiallyFilled,
		AssetType:            asset.Margin,
		Date:                 createdAt,
		LastUpdated:          updatedAt,
		Pair:                 currency.NewBTCUSDT(),
		MarginType:           margin.Isolated,
		BorrowSize:           12,
		LoanApplyID:          "loan-apply-id",
		Trades:               []TradeHistory{trade},
	}
	assert.Equal(t, exp, got, "DeriveDetail should preserve submission response fields")
}

func TestOrderSides(t *testing.T) {
	t.Parallel()
	os := Buy
	assert.Equal(t, "BUY", os.String())
	assert.Equal(t, "buy", os.Lower())
	assert.Equal(t, "Buy", os.Title())
}

func TestTitle(t *testing.T) {
	t.Parallel()
	orderType := Limit
	require.Equal(t, "Limit", orderType.Title())
}

func TestOrderIs(t *testing.T) {
	t.Parallel()
	orderComparisonList := []struct {
		Type    Type
		Targets []Type
	}{
		{Type: Limit | TakeProfit, Targets: []Type{TakeProfit, Limit}},
		{Type: IOS, Targets: []Type{IOS}},
		{Type: Stop, Targets: []Type{Stop}},
		{Type: AnyType, Targets: []Type{AnyType}},
		{Type: StopLimit, Targets: []Type{Stop, Limit}},
		{Type: TakeProfit, Targets: []Type{TakeProfit}},
		{Type: StopMarket, Targets: []Type{Stop, Market}},
		{Type: TrailingStop, Targets: []Type{TrailingStop}},
		{Type: UnknownType | Limit, Targets: []Type{Limit}},
		{Type: TrailingStop | Limit, Targets: []Type{TrailingStopLimit, Limit}},
		{Type: LimitMaker, Targets: []Type{LimitMaker}},
		{Type: TakeProfitMarket, Targets: []Type{TakeProfit, Market}},
		{Type: TakeProfitLimit, Targets: []Type{TakeProfit, Limit}},
	}
	for _, oType := range orderComparisonList {
		t.Run(oType.Type.String(), func(t *testing.T) {
			t.Parallel()
			for _, target := range oType.Targets {
				assert.Truef(t, oType.Type.Is(target), "expected %v, got %q", target, oType.Type.String())
			}
		})
	}
}

func TestOrderTypes(t *testing.T) {
	t.Parallel()
	var orderType Type
	assert.Equal(t, "UNKNOWN", orderType.String())
	assert.Equal(t, "unknown", orderType.Lower())
	assert.Equal(t, "Unknown", orderType.Title())
}

func TestOrderTypeToString(t *testing.T) {
	t.Parallel()
	orderToToStringsList := []struct {
		OrderType Type
		String    string
	}{
		{StopMarket, "STOP MARKET"},
		{StopLimit, "STOP LIMIT"},
		{Limit, "LIMIT"},
		{Market, "MARKET"},
		{Stop, "STOP"},
		{ConditionalStop, "CONDITIONAL"},
		{TWAP, "TWAP"},
		{Chase, "CHASE"},
		{TakeProfit, "TAKE PROFIT"},
		{TakeProfitMarket, "TAKE PROFIT MARKET"},
		{TakeProfitLimit, "TAKE PROFIT LIMIT"},
		{TrailingStop, "TRAILING_STOP"},
		{IOS, "IOS"},
		{Liquidation, "LIQUIDATION"},
		{Trigger, "TRIGGER"},
		{OCO, "OCO"},
		{OptimalLimit, "OPTIMAL_LIMIT"},
		{MarketMakerProtection, "MMP"},
		{AnyType, "ANY"},
		{UnknownType | Limit, "LIMIT"},
		{StopMarket | ConditionalStop, "UNKNOWN"},
		{TrailingStop | Limit, "TRAILING_STOP_LIMIT"},
		{TrailingStopLimit, "TRAILING_STOP_LIMIT"},
		{LimitMaker, "LIMIT_MAKER"},
	}
	for _, tt := range orderToToStringsList {
		t.Run(tt.String, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.String, tt.OrderType.String())
		})
	}
}

func TestInferExecutionAndTimes(t *testing.T) {
	t.Parallel()
	var detail Detail
	detail.InferExecutionAndTimes()
	assert.Zero(t, detail.Amount, "InferExecutionAndTimes on empty details should set correct Amount")

	detail.CloseTime = time.Now()
	detail.InferExecutionAndTimes()
	assert.Equal(t, detail.CloseTime, detail.LastUpdated, "Order last updated not equals close time")

	detail.Amount = 1
	detail.ExecutedAmount = 1
	detail.InferExecutionAndTimes()
	assert.Zero(t, detail.AverageExecutedPrice, "InferExecutionAndTimes should set AverageExecutedPrice correctly")

	detail.Amount = 1
	detail.ExecutedAmount = 1
	detail.InferExecutionAndTimes()
	assert.Zero(t, detail.ExecutedQuoteAmount, "InferExecutionAndTimes should set ExecutedQuoteAmount correctly")

	detail.ExecutedAmount = 0

	detail.Amount = 1
	detail.RemainingAmount = 1
	detail.InferExecutionAndTimes()
	assert.Equal(t, detail.ExecutedAmount+detail.RemainingAmount, detail.Amount)
	detail.RemainingAmount = 0

	detail.Amount = 1
	detail.ExecutedAmount = 1
	detail.Price = 2
	detail.InferExecutionAndTimes()
	assert.Zero(t, detail.AverageExecutedPrice, "request price should not be treated as an authoritative average execution price")

	detail = Detail{Amount: 1, ExecutedAmount: 2, ExecutedQuoteAmount: 3, Price: 0}
	detail.InferExecutionAndTimes()
	assert.Equal(t, 1.5, detail.AverageExecutedPrice)

	detail = Detail{AssetType: asset.Futures, ExecutedAmount: 2, ExecutedQuoteAmount: 3}
	detail.InferExecutionAndTimes()
	assert.Zero(t, detail.AverageExecutedPrice, "contract counts cannot establish the average execution price")

	detail = Detail{Amount: 1, ExecutedAmount: 2, AverageExecutedPrice: 3}
	detail.InferExecutionAndTimes()
	assert.Zero(t, detail.ExecutedQuoteAmount, "average execution price should not synthesise an authoritative executed quote amount")
}

func TestFilterOrdersByType(t *testing.T) {
	t.Parallel()

	orders := []Detail{
		{
			Type: Limit,
		},
		{}, // Unpopulated fields are preserved for API differences
	}

	FilterOrdersByType(&orders, AnyType)
	assert.Len(t, orders, 2, "Orders should be filtered correctly")

	FilterOrdersByType(&orders, Limit)
	assert.Len(t, orders, 2, "Orders should be filtered correctly")

	FilterOrdersByType(&orders, Stop)
	assert.Len(t, orders, 1, "Orders should be filtered correctly")
}

var filterOrdersByTypeBenchmark = &[]Detail{
	{Type: Limit},
	{Type: Limit},
	{Type: Limit},
	{Type: Limit},
	{Type: Limit},
	{Type: Limit},
	{Type: Limit},
	{Type: Limit},
	{Type: Limit},
	{Type: Limit},
}

func BenchmarkFilterOrdersByType(b *testing.B) {
	for b.Loop() {
		FilterOrdersByType(filterOrdersByTypeBenchmark, Limit)
	}
}

func TestFilterOrdersBySide(t *testing.T) {
	t.Parallel()

	orders := []Detail{
		{
			Side: Buy,
		},
		{
			Side: Sell,
		},
		{}, // Unpopulated fields are preserved for API differences
	}

	FilterOrdersBySide(&orders, AnySide)
	assert.Len(t, orders, 3, "Orders should be filtered correctly")

	FilterOrdersBySide(&orders, Buy)
	assert.Len(t, orders, 2, "Orders should be filtered correctly")

	FilterOrdersBySide(&orders, Sell)
	assert.Len(t, orders, 1, "Orders should be filtered correctly")
}

var filterOrdersBySideBenchmark = &[]Detail{
	{Side: Ask},
	{Side: Ask},
	{Side: Ask},
	{Side: Ask},
	{Side: Ask},
	{Side: Ask},
	{Side: Ask},
	{Side: Ask},
	{Side: Ask},
	{Side: Ask},
}

func BenchmarkFilterOrdersBySide(b *testing.B) {
	for b.Loop() {
		FilterOrdersBySide(filterOrdersBySideBenchmark, Ask)
	}
}

func TestFilterOrdersByTimeRange(t *testing.T) {
	t.Parallel()

	orders := make([]Detail, 0, 4)
	orders = append(
		orders,
		Detail{
			Date: time.Unix(100, 0),
		},
		Detail{
			Date: time.Unix(110, 0),
		},
		Detail{
			Date: time.Unix(111, 0),
		},
	)

	err := FilterOrdersByTimeRange(&orders, time.Unix(0, 0), time.Unix(0, 0))
	require.NoError(t, err)
	assert.Len(t, orders, 3, "Orders should be filtered correctly")

	err = FilterOrdersByTimeRange(&orders, time.Unix(100, 0), time.Unix(111, 0))
	require.NoError(t, err)
	assert.Len(t, orders, 3, "Orders should be filtered correctly")

	err = FilterOrdersByTimeRange(&orders, time.Unix(101, 0), time.Unix(111, 0))
	require.NoError(t, err)
	assert.Len(t, orders, 2, "Orders should be filtered correctly")

	err = FilterOrdersByTimeRange(&orders, time.Unix(200, 0), time.Unix(300, 0))
	require.NoError(t, err)
	assert.Empty(t, orders, "Orders should be filtered correctly")

	orders = append(orders, Detail{})
	// test for event no timestamp is set on an order, best to include it
	err = FilterOrdersByTimeRange(&orders, time.Unix(200, 0), time.Unix(300, 0))
	require.NoError(t, err)
	assert.Len(t, orders, 1, "Orders should be filtered correctly")

	err = FilterOrdersByTimeRange(&orders, time.Unix(300, 0), time.Unix(50, 0))
	require.ErrorIs(t, err, common.ErrStartAfterEnd)
}

var filterOrdersByTimeRangeBenchmark = &[]Detail{
	{Date: time.Unix(100, 0)},
	{Date: time.Unix(100, 0)},
	{Date: time.Unix(100, 0)},
	{Date: time.Unix(100, 0)},
	{Date: time.Unix(100, 0)},
	{Date: time.Unix(100, 0)},
	{Date: time.Unix(100, 0)},
	{Date: time.Unix(100, 0)},
	{Date: time.Unix(100, 0)},
	{Date: time.Unix(100, 0)},
}

func BenchmarkFilterOrdersByTimeRange(b *testing.B) {
	for b.Loop() {
		err := FilterOrdersByTimeRange(filterOrdersByTimeRangeBenchmark, time.Unix(50, 0), time.Unix(150, 0))
		require.NoError(b, err)
	}
}

func TestFilterOrdersByPairs(t *testing.T) {
	t.Parallel()

	orders := []Detail{
		{
			Pair: currency.NewBTCUSD(),
		},
		{
			Pair: currency.NewPair(currency.LTC, currency.EUR),
		},
		{
			Pair: currency.NewPair(currency.DOGE, currency.RUB),
		},
		{}, // Unpopulated fields are preserved for API differences
	}

	currencies := []currency.Pair{
		currency.NewBTCUSD(),
		currency.NewPair(currency.LTC, currency.EUR),
		currency.NewPair(currency.DOGE, currency.RUB),
	}
	FilterOrdersByPairs(&orders, currencies)
	assert.Len(t, orders, 4, "Orders should be filtered correctly")

	currencies = []currency.Pair{
		currency.NewBTCUSD(),
		currency.NewPair(currency.LTC, currency.EUR),
	}
	FilterOrdersByPairs(&orders, currencies)
	assert.Len(t, orders, 3, "Orders should be filtered correctly")

	currencies = []currency.Pair{currency.NewBTCUSD()}
	FilterOrdersByPairs(&orders, currencies)
	assert.Len(t, orders, 2, "Orders should be filtered correctly")

	currencies = []currency.Pair{currency.NewPair(currency.USD, currency.BTC)}
	FilterOrdersByPairs(&orders, currencies)
	assert.Len(t, orders, 2, "Reverse Orders should be filtered correctly")

	currencies = make([]currency.Pair, 0, 1)
	FilterOrdersByPairs(&orders, currencies)
	assert.Len(t, orders, 2, "Orders should be filtered correctly")

	currencies = append(currencies, currency.EMPTYPAIR)
	FilterOrdersByPairs(&orders, currencies)
	assert.Len(t, orders, 2, "Orders should be filtered correctly")
}

var filterOrdersByPairsBenchmark = &[]Detail{
	{Pair: currency.NewBTCUSD()},
	{Pair: currency.NewBTCUSD()},
	{Pair: currency.NewBTCUSD()},
	{Pair: currency.NewBTCUSD()},
	{Pair: currency.NewBTCUSD()},
	{Pair: currency.NewBTCUSD()},
	{Pair: currency.NewBTCUSD()},
	{Pair: currency.NewBTCUSD()},
	{Pair: currency.NewBTCUSD()},
	{Pair: currency.NewBTCUSD()},
}

func BenchmarkFilterOrdersByPairs(b *testing.B) {
	pairs := []currency.Pair{currency.NewBTCUSD()}
	for b.Loop() {
		FilterOrdersByPairs(filterOrdersByPairsBenchmark, pairs)
	}
}

func TestSortOrdersByPrice(t *testing.T) {
	t.Parallel()

	orders := []Detail{
		{
			Price: 100,
		}, {
			Price: 0,
		}, {
			Price: 50,
		},
	}

	SortOrdersByPrice(&orders, false)
	assert.Zero(t, orders[0].Price, "Price should be correct")

	SortOrdersByPrice(&orders, true)
	assert.Equal(t, 100.0, orders[0].Price, "Price should be correct")
}

func TestSortOrdersByDate(t *testing.T) {
	t.Parallel()

	orders := []Detail{
		{
			Date: time.Unix(0, 0),
		}, {
			Date: time.Unix(1, 0),
		}, {
			Date: time.Unix(2, 0),
		},
	}

	SortOrdersByDate(&orders, false)
	assert.Equal(t, orders[0].Date.Unix(), time.Unix(0, 0).Unix())

	SortOrdersByDate(&orders, true)
	assert.Equal(t, orders[0].Date, time.Unix(2, 0))
}

func TestSortOrdersByCurrency(t *testing.T) {
	t.Parallel()

	orders := []Detail{
		{
			Pair: currency.NewPairWithDelimiter(currency.BTC.String(),
				currency.USD.String(),
				"-"),
		}, {
			Pair: currency.NewPairWithDelimiter(currency.DOGE.String(),
				currency.USD.String(),
				"-"),
		}, {
			Pair: currency.NewPairWithDelimiter(currency.BTC.String(),
				currency.RUB.String(),
				"-"),
		}, {
			Pair: currency.NewPairWithDelimiter(currency.LTC.String(),
				currency.EUR.String(),
				"-"),
		}, {
			Pair: currency.NewPairWithDelimiter(currency.LTC.String(),
				currency.AUD.String(),
				"-"),
		},
	}

	SortOrdersByCurrency(&orders, false)
	assert.Equal(t, currency.BTC.String()+"-"+currency.RUB.String(), orders[0].Pair.String())

	SortOrdersByCurrency(&orders, true)
	assert.Equal(t, currency.LTC.String()+"-"+currency.EUR.String(), orders[0].Pair.String())
}

func TestSortOrdersByOrderSide(t *testing.T) {
	t.Parallel()

	orders := []Detail{
		{
			Side: Buy,
		}, {
			Side: Sell,
		}, {
			Side: Sell,
		}, {
			Side: Buy,
		},
	}

	SortOrdersBySide(&orders, false)
	assert.Equal(t, Buy.String(), orders[0].Side.String())

	SortOrdersBySide(&orders, true)
	assert.Equal(t, Sell.String(), orders[0].Side.String())
}

func TestSortOrdersByOrderType(t *testing.T) {
	t.Parallel()

	orders := []Detail{
		{
			Type: Market,
		}, {
			Type: Limit,
		}, {
			Type: TrailingStop,
		},
	}

	SortOrdersByType(&orders, false)
	assert.Equal(t, Limit.String(), orders[0].Type.String())

	SortOrdersByType(&orders, true)
	assert.Equal(t, TrailingStop.String(), orders[0].Type.String())
}

func TestStringToOrderSide(t *testing.T) {
	cases := []struct {
		in  string
		out Side
		err error
	}{
		{"buy", Buy, nil},
		{"BUY", Buy, nil},
		{"bUy", Buy, nil},
		{"sell", Sell, nil},
		{"SELL", Sell, nil},
		{"sElL", Sell, nil},
		{"bid", Bid, nil},
		{"BID", Bid, nil},
		{"bId", Bid, nil},
		{"ask", Ask, nil},
		{"ASK", Ask, nil},
		{"aSk", Ask, nil},
		{"lOnG", Long, nil},
		{"ShoRt", Short, nil},
		{"any", AnySide, nil},
		{"ANY", AnySide, nil},
		{"aNy", AnySide, nil},
		{"woahMan", UnknownSide, ErrSideIsInvalid},
	}
	for i := range cases {
		testData := &cases[i]
		t.Run(testData.in, func(t *testing.T) {
			out, err := StringToOrderSide(testData.in)
			require.ErrorIs(t, err, testData.err)
			require.Equal(t, out, testData.out)
		})
	}
}

var sideBenchmark Side

func BenchmarkStringToOrderSide(b *testing.B) {
	for b.Loop() {
		sideBenchmark, _ = StringToOrderSide("any")
	}
}

func TestStringToOrderType(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in  string
		out Type
		err error
	}{
		{"limit", Limit, nil},
		{"LIMIT", Limit, nil},
		{"lImIt", Limit, nil},
		{"market", Market, nil},
		{"MARKET", Market, nil},
		{"mArKeT", Market, nil},
		{"stop", Stop, nil},
		{"STOP", Stop, nil},
		{"sToP", Stop, nil},
		{"sToP LiMit", StopLimit, nil},
		{"ExchangE sToP Limit", StopLimit, nil},
		{"trailing_stop", TrailingStop, nil},
		{"TRAILING_STOP", TrailingStop, nil},
		{"tRaIlInG_sToP", TrailingStop, nil},
		{"tRaIlInG sToP", TrailingStop, nil},
		{"ios", IOS, nil},
		{"any", AnyType, nil},
		{"ANY", AnyType, nil},
		{"aNy", AnyType, nil},
		{"trigger", Trigger, nil},
		{"TRIGGER", Trigger, nil},
		{"tRiGgEr", Trigger, nil},
		{"conDitiOnal", ConditionalStop, nil},
		{"oCo", OCO, nil},
		{"mMp", MarketMakerProtection, nil},
		{"tWaP", TWAP, nil},
		{"TWAP", TWAP, nil},
		{"woahMan", UnknownType, ErrUnrecognisedOrderType},
		{"chase", Chase, nil},
		{"MOVE_ORDER_STOP", TrailingStop, nil},
		{"mOVe_OrdeR_StoP", TrailingStop, nil},
		{"Stop_market", StopMarket, nil},
		{"liquidation", Liquidation, nil},
		{"LiQuidation", Liquidation, nil},
		{"take_profit", TakeProfit, nil},
		{"Take ProfIt", TakeProfit, nil},
		{"TAKE PROFIT MARkEt", TakeProfitMarket, nil},
		{"TAKE_PROFIT_MARkEt", TakeProfitMarket, nil},
		{"TAKE PROFIT LIMIT", TakeProfitLimit, nil},
		{"take_profit_limit", TakeProfitLimit, nil},
		{"brAcket", Bracket, nil},
		{"TRIGGER_bracket", Bracket, nil},
		{"optimal_limit", OptimalLimit, nil},
		{"OPTIMAL_LIMIT", OptimalLimit, nil},
		{"TRAILING_STOP_LIMIT", TrailingStopLimit, nil},
		{"trailing_stop_limit", TrailingStopLimit, nil},
		{"LIMIT_MAKER", LimitMaker, nil},
		{"Limit Maker", LimitMaker, nil},
	}
	for i := range cases {
		testData := &cases[i]
		t.Run(testData.in, func(t *testing.T) {
			t.Parallel()
			out, err := StringToOrderType(testData.in)
			require.ErrorIs(t, err, testData.err)
			assert.Equal(t, testData.out, out)
		})
	}
}

var typeBenchmark Type

func BenchmarkStringToOrderType(b *testing.B) {
	for b.Loop() {
		typeBenchmark, _ = StringToOrderType("trigger")
	}
}

var stringsToOrderStatus = []struct {
	in  string
	out Status
	err error
}{
	{"any", AnyStatus, nil},
	{"ANY", AnyStatus, nil},
	{"aNy", AnyStatus, nil},
	{"new", New, nil},
	{"NEW", New, nil},
	{"nEw", New, nil},
	{"active", Active, nil},
	{"ACTIVE", Active, nil},
	{"aCtIvE", Active, nil},
	{"partially_filled", PartiallyFilled, nil},
	{"PARTIALLY_FILLED", PartiallyFilled, nil},
	{"pArTiAlLy_FiLlEd", PartiallyFilled, nil},
	{"partiallyFilled", PartiallyFilled, nil},
	{"filled", Filled, nil},
	{"FILLED", Filled, nil},
	{"fIlLeD", Filled, nil},
	{"cancelled", Cancelled, nil},
	{"CANCELlED", Cancelled, nil},
	{"cAnCellEd", Cancelled, nil},
	{"MMP_CANCELED", Cancelled, nil},
	{"suspended", Pending, nil},
	{"pending_cancel", PendingCancel, nil},
	{"PENDING_CANCEL", PendingCancel, nil},
	{"pENdInG_cAnCeL", PendingCancel, nil},
	{"rejected", Rejected, nil},
	{"REJECTED", Rejected, nil},
	{"rEjEcTeD", Rejected, nil},
	{"expired", Expired, nil},
	{"EXPIRED", Expired, nil},
	{"eXpIrEd", Expired, nil},
	{"hidden", Hidden, nil},
	{"HIDDEN", Hidden, nil},
	{"hIdDeN", Hidden, nil},
	{"market_unavailable", MarketUnavailable, nil},
	{"MARKET_UNAVAILABLE", MarketUnavailable, nil},
	{"mArKeT_uNaVaIlAbLe", MarketUnavailable, nil},
	{"insufficient_balance", InsufficientBalance, nil},
	{"INSUFFICIENT_BALANCE", InsufficientBalance, nil},
	{"iNsUfFiCiEnT_bAlAnCe", InsufficientBalance, nil},
	{"PARTIALLY_CANCELLEd", PartiallyCancelled, nil},
	{"partially canceLLed", PartiallyCancelled, nil},
	{"PARTIALLY_CANCELED", PartiallyCancelled, nil},
	{"partially_canceled", PartiallyCancelled, nil},
	{"opeN", Open, nil},
	{"cLosEd", Closed, nil},
	{"cancellinG", Cancelling, nil},
	{"woahMan", UnknownStatus, errUnrecognisedOrderStatus},
	{"PLAcED", New, nil},
	{"ACCePTED", New, nil},
	{"FAILeD", Rejected, nil},
}

func TestStringToOrderStatus(t *testing.T) {
	for i := range stringsToOrderStatus {
		testData := &stringsToOrderStatus[i]
		t.Run(testData.in, func(t *testing.T) {
			out, err := StringToOrderStatus(testData.in)
			require.ErrorIs(t, err, testData.err)
			assert.Equal(t, testData.out, out)
		})
	}
}

var statusBenchmark Status

func BenchmarkStringToOrderStatus(b *testing.B) {
	for b.Loop() {
		statusBenchmark, _ = StringToOrderStatus("market_unavailable")
	}
}

func TestUpdateOrderFromModifyResponse(t *testing.T) {
	t.Parallel()
	od := Detail{OrderID: "1"}
	updated := time.Now()

	om := ModifyResponse{
		TimeInForce:     PostOnly | GoodTillTime,
		Price:           1,
		Amount:          1,
		TriggerPrice:    1,
		RemainingAmount: 1,
		Exchange:        "1",
		Type:            1,
		Side:            1,
		Status:          1,
		AssetType:       1,
		LastUpdated:     updated,
		Pair:            currency.NewBTCUSD(),
	}

	od.UpdateOrderFromModifyResponse(&om)
	require.NotEqual(t, UnknownTIF, od.TimeInForce)
	assert.True(t, od.TimeInForce.Is(GoodTillTime))
	assert.True(t, od.TimeInForce.Is(PostOnly))
	assert.Equal(t, 1.0, od.Price)
	assert.Equal(t, 1.0, od.Amount)
	assert.Equal(t, 1.0, od.TriggerPrice)
	assert.Equal(t, 1.0, od.RemainingAmount)
	assert.Empty(t, od.Exchange, "Should not be able to update exchange via modify")
	assert.Equal(t, "1", od.OrderID)
	assert.Equal(t, Type(1), od.Type)
	assert.Equal(t, Side(1), od.Side)
	assert.Equal(t, Status(1), od.Status)
	assert.Equal(t, asset.Item(1), od.AssetType)
	assert.Equal(t, od.LastUpdated, updated)
	assert.Equal(t, "BTCUSD", od.Pair.String())
	assert.Nil(t, od.Trades)

	t.Run("an amend counts in contracts", func(t *testing.T) {
		t.Parallel()
		smaller := ModifyResponse{Amount: 50, RemainingAmount: 10}
		for _, tc := range []struct {
			name   string
			stored Detail
			reply  ModifyResponse
			want   Detail
		}{
			{"contracts", Detail{Amount: 100, RemainingAmount: 60}, smaller, Detail{Amount: 50, RemainingAmount: 10}},
			{"counted contracts", Detail{Amount: 100, ContractAmount: 100, RemainingAmount: 60}, smaller, Detail{Amount: 50, ContractAmount: 50, RemainingAmount: 10}},
			{
				"base units",
				Detail{Amount: 1, ContractAmount: 100, ExecutedAmount: 0.25, RemainingAmount: 0.75},
				ModifyResponse{Amount: 50},
				Detail{Amount: 50, ContractAmount: 50, ExecutedAmount: 25, RemainingAmount: 75},
			},
			{
				"base units to the same number of contracts",
				Detail{Amount: 1, ContractAmount: 100, RemainingAmount: 1},
				ModifyResponse{Amount: 1, RemainingAmount: 1},
				Detail{Amount: 1, ContractAmount: 1, RemainingAmount: 1},
			},
			{
				"base units with a new price only",
				Detail{Amount: 1, ContractAmount: 100, RemainingAmount: 1, Price: 60},
				ModifyResponse{Price: 61},
				Detail{Amount: 1, ContractAmount: 100, RemainingAmount: 1, Price: 61},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				tc.stored.UpdateOrderFromModifyResponse(&tc.reply)
				tc.stored.LastUpdated = time.Time{}
				assert.Equal(t, tc.want, tc.stored, "the order's amounts should share the amend's unit")
			})
		}
	})
}

func TestUpdateOrderFromDetail(t *testing.T) {
	t.Parallel()

	var od *Detail
	err := od.UpdateOrderFromDetail(nil)
	require.ErrorIs(t, err, ErrOrderDetailIsNil)

	id := uuid.NewV4()
	const leet = "1337"
	updated := time.Now()

	om := &Detail{
		TimeInForce:     GoodTillCancel | PostOnly,
		HiddenOrder:     true,
		Leverage:        1,
		Price:           1,
		Amount:          1,
		LimitPriceUpper: 1,
		LimitPriceLower: 1,
		TriggerPrice:    1,
		QuoteAmount:     1,
		ExecutedAmount:  1,
		RemainingAmount: 1,
		Fee:             1,
		FeeAsset:        currency.USDT,
		Exchange:        "1",
		InternalOrderID: id,
		OrderID:         "1",
		AccountID:       "1",
		ClientID:        "1",
		ClientOrderID:   "DukeOfWombleton",
		Type:            1,
		Side:            1,
		Status:          1,
		AssetType:       1,
		LastUpdated:     updated,
		Pair:            currency.NewBTCUSD(),
		Trades:          []TradeHistory{},
	}

	od = &Detail{Exchange: "test"}

	err = od.UpdateOrderFromDetail(nil)
	require.ErrorIs(t, err, ErrOrderDetailIsNil)

	err = od.UpdateOrderFromDetail(om)
	require.NoError(t, err)

	assert.Equal(t, od.InternalOrderID, id)
	assert.True(t, od.TimeInForce.Is(GoodTillCancel))
	assert.True(t, od.TimeInForce.Is(PostOnly))
	require.True(t, od.HiddenOrder)
	assert.Equal(t, 1.0, od.Leverage)
	assert.Equal(t, 1.0, od.Price)
	assert.Equal(t, 1.0, od.Amount)
	assert.Equal(t, 1.0, od.LimitPriceLower)
	assert.Equal(t, 1.0, od.LimitPriceUpper)
	assert.Equal(t, 1.0, od.TriggerPrice)
	assert.Equal(t, 1.0, od.QuoteAmount)
	assert.Equal(t, 1.0, od.ExecutedAmount)
	assert.Equal(t, 1.0, od.RemainingAmount)
	assert.Equal(t, 1.0, od.Fee)
	assert.Equal(t, currency.USDT, od.FeeAsset)
	assert.Equal(t, "test", od.Exchange, "Should not be able to update exchange via modify")
	assert.Equal(t, "1", od.OrderID)
	assert.Equal(t, "1", od.ClientID)
	assert.Equal(t, "DukeOfWombleton", od.ClientOrderID)
	assert.Equal(t, Type(1), od.Type)
	assert.Equal(t, Side(1), od.Side)
	assert.Equal(t, Status(1), od.Status)
	assert.Equal(t, asset.Item(1), od.AssetType)
	assert.Equal(t, updated, od.LastUpdated)
	assert.Equal(t, "BTCUSD", od.Pair.String())
	assert.Zero(t, od.ContractAmount)
	assert.Zero(t, od.AverageExecutedPrice)
	assert.Zero(t, od.ExecutedQuoteAmount)
	assert.True(t, od.CloseTime.IsZero())
	assert.Nil(t, od.Trades)

	om.Trades = append(om.Trades, TradeHistory{TID: "1"}, TradeHistory{TID: "2"})
	err = od.UpdateOrderFromDetail(om)
	require.NoError(t, err)
	assert.Len(t, od.Trades, 2)
	om.Trades[0].Exchange = leet
	om.Trades[0].Price = 1337
	om.Trades[0].Fee = 1337
	om.Trades[0].IsMaker = true
	om.Trades[0].Timestamp = updated
	om.Trades[0].Description = leet
	om.Trades[0].Side = UnknownSide
	om.Trades[0].Type = UnknownType
	om.Trades[0].Amount = 1337
	err = od.UpdateOrderFromDetail(om)
	require.NoError(t, err)
	assert.NotEqual(t, leet, od.Trades[0].Exchange, "Should not be able to update exchange from update")
	assert.Equal(t, 1337.0, od.Trades[0].Price)
	assert.Equal(t, 1337.0, od.Trades[0].Fee)
	assert.True(t, od.Trades[0].IsMaker)
	assert.Equal(t, updated, od.Trades[0].Timestamp)
	assert.Equal(t, leet, od.Trades[0].Description)
	assert.Equal(t, UnknownSide, od.Trades[0].Side)
	assert.Equal(t, UnknownType, od.Trades[0].Type)
	assert.Equal(t, 1337.0, od.Trades[0].Amount)

	closeTime := updated.Add(time.Minute)
	lastUpdated := closeTime.Add(time.Minute)
	err = od.UpdateOrderFromDetail(&Detail{
		ContractAmount:       10,
		AverageExecutedPrice: 11,
		ExecutedQuoteAmount:  12,
		CloseTime:            closeTime,
		LastUpdated:          lastUpdated,
	})
	require.NoError(t, err)
	assert.Equal(t, 10.0, od.ContractAmount)
	assert.Equal(t, 11.0, od.AverageExecutedPrice)
	assert.Equal(t, 12.0, od.ExecutedQuoteAmount)
	assert.Equal(t, closeTime, od.CloseTime)
	assert.Equal(t, lastUpdated, od.LastUpdated)

	nextCloseTime := closeTime.Add(time.Minute)
	beforeUpdate := time.Now()
	err = od.UpdateOrderFromDetail(&Detail{CloseTime: nextCloseTime})
	afterUpdate := time.Now()
	require.NoError(t, err)
	assert.Equal(t, nextCloseTime, od.CloseTime)
	assert.False(t, od.LastUpdated.Before(beforeUpdate), "LastUpdated should not be before test start when incoming timestamp is unset")
	assert.False(t, od.LastUpdated.After(afterUpdate), "LastUpdated should not be after test end when incoming timestamp is unset")
	lastUpdatedWithoutIncoming := od.LastUpdated

	err = od.UpdateOrderFromDetail(&Detail{})
	require.NoError(t, err)
	assert.Equal(t, 10.0, od.ContractAmount)
	assert.Equal(t, 11.0, od.AverageExecutedPrice)
	assert.Equal(t, 12.0, od.ExecutedQuoteAmount)
	assert.Equal(t, nextCloseTime, od.CloseTime)
	assert.Equal(t, lastUpdatedWithoutIncoming, od.LastUpdated)

	id = uuid.NewV4()

	om = &Detail{
		InternalOrderID: id,
	}

	err = od.UpdateOrderFromDetail(om)
	require.NoError(t, err)
	assert.NotEqual(t, id, od.InternalOrderID, "Should not be able to update the internal order ID after initialisation")

	t.Run("clears remaining when filled", testUpdateOrderFromDetailClearsRemainingWhenFilled)
	t.Run("executed quote amount", testUpdateOrderFromDetailExecutedQuoteAmount)
	t.Run("negative average", testUpdateOrderFromDetailNegativeAverage)
	t.Run("average conditions", testUpdateOrderFromDetailAverageConditions)
	t.Run("fee asset", testUpdateOrderFromDetailFeeAsset)
	t.Run("derived execution", testUpdateOrderFromDetailDerivedExecution)
	t.Run("rounding preserves execution metadata", testUpdateOrderFromDetailRoundingPreservesExecutionMetadata)
	t.Run("amendment sequences", testUpdateOrderFromDetailAmendmentSequences)
	t.Run("mixed clocks", testUpdateOrderFromDetailMixedClocks)
	t.Run("delayed snapshots", testUpdateOrderFromDetailDelayedSnapshots)

	for _, tc := range []struct {
		asset                  asset.Item
		stored, incoming, want float64
	}{
		{asset.Spread, -20, -1, -1},
		{asset.FutureCombo, 15, -5, -5},
		{asset.OptionCombo, 0, -0.1, -0.1},
		{asset.Spread, -5, 3, 3},
		{asset.Spread, -5, 0, -5},
		{asset.Spot, 60000, -1, 60000},
		{asset.PerpetualSwap, 60000, -1, 60000},
	} {
		t.Run(fmt.Sprintf("%s order repriced from %g to %g", tc.asset, tc.stored, tc.incoming), func(t *testing.T) {
			t.Parallel()
			stored := Detail{AssetType: tc.asset, Price: tc.stored}
			require.NoError(t, stored.UpdateOrderFromDetail(&Detail{Price: tc.incoming}), "UpdateOrderFromDetail must not error")
			assert.Equal(t, tc.want, stored.Price, "UpdateOrderFromDetail should store a price below zero for a multi-leg order only")
		})
	}

	t.Run("quote-only progress invalidates an earlier base fill", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name                                                  string
			amount, quote, base, wantBase, wantQuote, wantAverage float64
			status                                                Status
		}{
			{"partial fill", 0, 80, 0, 0, 80, 0, PartiallyFilled},
			{"final fill", 0, 100, 0, 0, 100, 0, Filled},
			{"partial cancellation", 0, 80, 0, 0, 80, 0, PartiallyCancelled},
			{"base fill restated", 0, 100, 0.5, 0.5, 100, 200, Filled},
			{"same quote total", 0, 60, 0, 0.25, 60, 240, PartiallyFilled},
			{"older quote total", 0, 50, 0, 0.25, 60, 240, PartiallyFilled},
			{"base sized order", 1, 80, 0, 0.25, 80, 320, PartiallyFilled},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				stored := Detail{Amount: tc.amount, QuoteAmount: 100, ExecutedAmount: 0.25, ExecutedQuoteAmount: 60, AverageExecutedPrice: 240, Status: PartiallyFilled, AssetType: asset.Spot}
				update := Detail{ExecutedAmount: tc.base, ExecutedQuoteAmount: tc.quote, Status: tc.status}
				if tc.amount > 0 {
					update.AverageExecutedPrice = 320
				}
				require.NoError(t, stored.UpdateOrderFromDetail(&update), "the snapshot must merge")
				assert.Equal(t, tc.wantBase, stored.ExecutedAmount, "the stored base fill should describe the current execution")
				assert.Equal(t, tc.wantQuote, stored.ExecutedQuoteAmount, "the quote total should follow cumulative progress")
				assert.Equal(t, tc.wantAverage, stored.AverageExecutedPrice, "the average should describe the current execution")
				assert.Equal(t, tc.status, stored.Status, "the status should follow the snapshot")
			})
		}
	})

	t.Run("reported terminal status survives non-terminal updates", func(t *testing.T) {
		t.Parallel()
		for _, status := range []Status{Filled, PartiallyCancelled, Cancelled, Rejected, Expired, Closed, Liquidated} {
			for _, incoming := range []Status{New, Open, PartiallyFilled} {
				t.Run(status.String()+"/"+incoming.String(), func(t *testing.T) {
					t.Parallel()
					stored := Detail{Type: Market, Status: status, LastUpdated: time.Unix(1, 0)}
					update := Detail{Status: incoming, LastUpdated: time.Unix(2, 0)}
					if incoming == PartiallyFilled {
						update.ExecutedAmount = 0.5
					}
					require.NoError(t, stored.UpdateOrderFromDetail(&update), "the delayed update must merge")
					assert.Equal(t, status, stored.Status, "the delayed update should preserve the venue's terminal status")
				})
			}
		}
	})

	t.Run("update without a status keeps the stored status", func(t *testing.T) {
		t.Parallel()
		for _, status := range []Status{Open, Cancelled} {
			stored := Detail{Amount: 1, ExecutedAmount: 0.5, Status: status}
			require.NoError(t, stored.UpdateOrderFromDetail(&Detail{Fee: 0.1}), "fee-only update must merge")
			assert.Equalf(t, status, stored.Status, "fee-only update should keep the %s status", status)
			assert.Equal(t, 0.1, stored.Fee, "fee-only update should retain the incoming fee")
		}
	})

	t.Run("contracts and base units", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name                   string
			stored, incoming, want Detail
		}{
			{
				"base units after contracts",
				Detail{Amount: 100, ExecutedAmount: 100, Price: 60},
				Detail{Amount: 1, ContractAmount: 100, ExecutedAmount: 1, Price: 61},
				Detail{Amount: 1, ContractAmount: 100, ExecutedAmount: 1, Price: 61},
			},
			{
				"base units with fewer contracts filled",
				Detail{Amount: 100, ExecutedAmount: 80, RemainingAmount: 20, Price: 60},
				Detail{Amount: 0.9, ContractAmount: 90, ExecutedAmount: 0.2, RemainingAmount: 0.7, Price: 61},
				Detail{Amount: 1, ContractAmount: 100, ExecutedAmount: 0.8, RemainingAmount: 0.2, Price: 60},
			},
			{
				"base units of the same contracts after rounding",
				Detail{Amount: 10, ExecutedAmount: 3, RemainingAmount: 7, AverageExecutedPrice: 59, Price: 60},
				Detail{Amount: 1, ContractAmount: 10, ExecutedAmount: 0.3, RemainingAmount: 0.7, Price: 61},
				Detail{Amount: 1, ContractAmount: 10, ExecutedAmount: 0.30000000000000004, RemainingAmount: 0.7, AverageExecutedPrice: 59, Price: 61},
			},
			{
				"contracts after base units",
				Detail{Amount: 10000, ContractAmount: 10, ExecutedAmount: 4000, RemainingAmount: 6000, AverageExecutedPrice: 59, Price: 60},
				Detail{Amount: 10, ExecutedAmount: 4, RemainingAmount: 6, Price: 61},
				Detail{Amount: 10, ContractAmount: 10, ExecutedAmount: 4, RemainingAmount: 6, AverageExecutedPrice: 59, Price: 61},
			},
			{
				"fewer contracts after base units",
				Detail{Amount: 1, ContractAmount: 100, ExecutedAmount: 1, Price: 60},
				Detail{Amount: 90, ExecutedAmount: 80, RemainingAmount: 10, Price: 61},
				Detail{Amount: 100, ContractAmount: 100, ExecutedAmount: 100, Price: 60},
			},
			{
				"amended contracts after counted contracts",
				Detail{Amount: 100, ContractAmount: 100, ExecutedAmount: 40, RemainingAmount: 60, Price: 60},
				Detail{Amount: 50, ExecutedAmount: 40, RemainingAmount: 10, Price: 61},
				Detail{Amount: 50, ContractAmount: 50, ExecutedAmount: 40, RemainingAmount: 10, Price: 61},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				incoming := tc.incoming
				require.NoError(t, tc.stored.UpdateOrderFromDetail(&incoming), "the report must merge")
				tc.stored.LastUpdated = time.Time{}
				assert.Equal(t, tc.want, tc.stored, "the order's amounts should share a unit")
				assert.Equal(t, tc.incoming, incoming, "the report should keep its own unit")
			})
		}
	})

	t.Run("undated order takes a filled update's creation time", func(t *testing.T) {
		t.Parallel()
		created := time.Date(2019, 10, 31, 4, 53, 23, 668315000, time.UTC)
		closed := created.Add(time.Second)
		updated := closed.Add(time.Second)
		stored := Detail{Amount: 0.007, ExecutedAmount: 0.005, Status: PartiallyFilled, AssetType: asset.Spot}
		update := Detail{
			Amount: 0.007, ExecutedAmount: 0.007, Status: Filled, AssetType: asset.Spot,
			Date: created, CloseTime: closed, LastUpdated: updated,
		}
		require.NoError(t, stored.UpdateOrderFromDetail(&update), "the dated update must merge")
		assert.Equal(t, created, stored.Date, "an undated order should take the update's creation time")
		assert.Equal(t, closed, stored.CloseTime, "the order should retain the separate close time")
		assert.Equal(t, updated, stored.LastUpdated, "the order should retain the separate update time")
	})
}

func TestScaleContracts(t *testing.T) {
	t.Parallel()
	contracts := Detail{Amount: 100, ExecutedAmount: 80, RemainingAmount: 20}
	counted := Detail{Amount: 100, ContractAmount: 100, ExecutedAmount: 80, RemainingAmount: 20}
	baseUnits := Detail{Amount: 1, ContractAmount: 100, ExecutedAmount: 0.8, RemainingAmount: 0.2}
	for _, tc := range []struct {
		name                string
		order, report, want Detail
	}{
		{"neither has a contract count", contracts, Detail{Amount: 1, ExecutedAmount: 0.8, RemainingAmount: 0.2}, contracts},
		{"report in base units", contracts, baseUnits, baseUnits},
		{"report in base units of counted contracts", counted, baseUnits, baseUnits},
		{"report in base units with the same number", contracts, Detail{Amount: 100, ContractAmount: 10000}, baseUnits},
		{"report in base units of an unfilled order", Detail{Amount: 100, RemainingAmount: 100}, baseUnits, Detail{Amount: 1, ContractAmount: 100, RemainingAmount: 1}},
		{"report in contracts", baseUnits, contracts, counted},
		{"report in counted contracts", baseUnits, counted, counted},
		{"both in contracts", contracts, counted, contracts},
		{"both in base units", baseUnits, Detail{Amount: 3, ContractAmount: 100, ExecutedAmount: 2, RemainingAmount: 1}, baseUnits},
		{"report without a size", baseUnits, Detail{ExecutedAmount: 80, RemainingAmount: 20}, baseUnits},
		{"order without a size", Detail{ExecutedAmount: 80, RemainingAmount: 20}, baseUnits, Detail{ExecutedAmount: 80, RemainingAmount: 20}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.order.scaleContracts(&tc.report)
			tc.order.scaleContracts(&tc.report) // a second report must not scale the order again
			assert.Equal(t, tc.want, tc.order, "the order should take the report's unit once")
		})
	}
}

// TestUpdateOrderFromDetailMergesFeeAsset asserts the commission currency propagates through order
// management. A venue that reports its fee in a named asset (and a zero fee, as with a maker rebate)
// must not lose the currency when the fresh detail is merged into the stored order.
func TestUpdateOrderFromDetailMergesFeeAsset(t *testing.T) {
	t.Parallel()
	stored := &Detail{}
	err := stored.UpdateOrderFromDetail(&Detail{Fee: 0, FeeAsset: currency.USDT})
	require.NoError(t, err)
	assert.Equal(t, currency.USDT, stored.FeeAsset, "the fee currency should merge even when the fee is zero")

	err = stored.UpdateOrderFromDetail(&Detail{})
	require.NoError(t, err)
	assert.Equal(t, currency.USDT, stored.FeeAsset, "an empty incoming fee currency should not clear the stored one")
}

// TestUpdateOrderFromDetailRemainingAmountInvariant ensures that when an
// incoming detail carries a RemainingAmount alongside the fill(s) that
// produced it, the stored RemainingAmount is trusted rather than re-derived
// by subtracting trade amounts. Re-deriving double-counts fills and violates
// the invariant ExecutedAmount + RemainingAmount == Amount.
func TestUpdateOrderFromDetailRemainingAmountInvariant(t *testing.T) {
	t.Parallel()

	om := &Detail{
		OrderID:         "abc",
		Amount:          10,
		ExecutedAmount:  4,
		RemainingAmount: 6, // authoritative: 10 - 4
		Trades:          []TradeHistory{{TID: "1", Price: 100, Amount: 4}},
	}

	od := &Detail{OrderID: "abc", Amount: 10}
	require.NoError(t, od.UpdateOrderFromDetail(om), "UpdateOrderFromDetail must not error")

	assert.Equal(t, 10.0, od.Amount, "Amount should be unchanged")
	assert.Equal(t, 4.0, od.ExecutedAmount, "ExecutedAmount should come from the incoming detail")
	assert.Equal(t, 6.0, od.RemainingAmount, "RemainingAmount should be the authoritative remaining, not reduced by trade amounts")
	assert.Equal(t, od.Amount, od.ExecutedAmount+od.RemainingAmount, "ExecutedAmount + RemainingAmount should equal Amount")
	assert.Equal(t, 6.0, om.RemainingAmount, "incoming detail should not be mutated")

	// A fill at least as large as the reported remainder drove the old
	// subtraction negative, which failed the guard in UpdateOrderFromDetail and
	// dropped the update entirely, leaving the stored value stale rather than
	// merely wrong.
	od = &Detail{OrderID: "def", Amount: 10, RemainingAmount: 10}
	om = &Detail{
		OrderID:         "def",
		Amount:          10,
		ExecutedAmount:  8,
		RemainingAmount: 2,
		Trades:          []TradeHistory{{TID: "2", Price: 100, Amount: 8}},
	}
	require.NoError(t, od.UpdateOrderFromDetail(om), "UpdateOrderFromDetail must not error")
	assert.Equal(t, 2.0, od.RemainingAmount, "RemainingAmount should be updated when the fill is larger than the reported remainder")
}

func testUpdateOrderFromDetailClearsRemainingWhenFilled(t *testing.T) {
	t.Parallel()

	od := &Detail{Exchange: "test", OrderID: "1", Amount: 2, ExecutedAmount: 0.5, RemainingAmount: 1.5}
	require.NoError(t, od.UpdateOrderFromDetail(&Detail{
		Exchange:        "test",
		OrderID:         "1",
		Status:          Filled,
		Amount:          2,
		ExecutedAmount:  2,
		RemainingAmount: 0,
	}), "UpdateOrderFromDetail must not error")
	assert.Zero(t, od.RemainingAmount, "a fully executed update should clear RemainingAmount")

	od = &Detail{Exchange: "test", OrderID: "1", Amount: 2, ExecutedAmount: 0.5, RemainingAmount: 1.5}
	require.NoError(t, od.UpdateOrderFromDetail(&Detail{
		Exchange:       "test",
		OrderID:        "1",
		ExecutedAmount: 0.5,
	}), "UpdateOrderFromDetail must not error")
	assert.Equal(t, 1.5, od.RemainingAmount, "an update that does not report the order filled should not clear RemainingAmount")

	od = &Detail{Exchange: "test", OrderID: "1", Amount: 2, ExecutedAmount: 0.5, RemainingAmount: 1.5}
	require.NoError(t, od.UpdateOrderFromDetail(&Detail{
		Exchange:        "test",
		OrderID:         "1",
		Status:          Cancelled,
		Amount:          2,
		ExecutedAmount:  0.5,
		RemainingAmount: 0,
	}), "UpdateOrderFromDetail must not error")
	assert.Equal(t, 1.5, od.RemainingAmount, "a cancelled partial fill with an omitted remainder should retain RemainingAmount")

	od = &Detail{Exchange: "test", OrderID: "1", QuoteAmount: 60}
	require.NoError(t, od.UpdateOrderFromDetail(&Detail{
		Exchange:        "test",
		OrderID:         "1",
		Amount:          60,
		ExecutedAmount:  600,
		RemainingAmount: -540,
	}), "UpdateOrderFromDetail must not error")
	assert.Zero(t, od.RemainingAmount, "a negative RemainingAmount should not be stored")

	od = &Detail{Exchange: "test", OrderID: "1", RemainingAmount: 30}
	require.NoError(t, od.UpdateOrderFromDetail(&Detail{
		Exchange:        "test",
		OrderID:         "1",
		Status:          PartiallyFilled,
		Amount:          60,
		ExecutedAmount:  600,
		RemainingAmount: 0,
	}), "UpdateOrderFromDetail must not error")
	assert.Equal(t, 30.0, od.RemainingAmount, "an active mixed-unit update should not clear RemainingAmount")
}

func testUpdateOrderFromDetailExecutedQuoteAmount(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name                 string
		update               Detail
		executedQuoteAmount  float64
		averageExecutedPrice float64
	}{
		{name: "new fill without a quote total", update: Detail{ExecutedAmount: 0.02}, executedQuoteAmount: 0, averageExecutedPrice: 0},
		{name: "new fill with an average but no quote total", update: Detail{ExecutedAmount: 0.02, AverageExecutedPrice: 60500}, executedQuoteAmount: 0, averageExecutedPrice: 60500},
		{name: "new fill with a quote total", update: Detail{ExecutedAmount: 0.02, ExecutedQuoteAmount: 1210}, executedQuoteAmount: 1210, averageExecutedPrice: 60500},
		{name: "quote total correction", update: Detail{ExecutedAmount: 0.01, ExecutedQuoteAmount: 610}, executedQuoteAmount: 610, averageExecutedPrice: 61000},
		{name: "quote total without an executed amount", update: Detail{ExecutedQuoteAmount: 1210}, executedQuoteAmount: 600, averageExecutedPrice: 60000},
		{name: "explicit average takes precedence", update: Detail{ExecutedAmount: 0.02, ExecutedQuoteAmount: 1210, AverageExecutedPrice: 60001}, executedQuoteAmount: 1210, averageExecutedPrice: 60001},
		{name: "no new fill", update: Detail{ExecutedAmount: 0.01, Status: Open}, executedQuoteAmount: 600, averageExecutedPrice: 60000},
	}
	for i := range tests {
		tc := &tests[i]
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			od := &Detail{
				Exchange:             "test",
				OrderID:              "1",
				Amount:               0.02,
				ExecutedAmount:       0.01,
				ExecutedQuoteAmount:  600,
				AverageExecutedPrice: 60000,
				Fee:                  0.6,
				FeeAsset:             currency.USDT,
				RemainingAmount:      0.01,
				AssetType:            asset.Spot,
			}
			require.NoError(t, od.UpdateOrderFromDetail(&tc.update), "UpdateOrderFromDetail must not error")
			assert.Equal(t, tc.executedQuoteAmount, od.ExecutedQuoteAmount, "ExecutedQuoteAmount should describe the stored executed amount")
			assert.Equal(t, tc.averageExecutedPrice, od.AverageExecutedPrice, "AverageExecutedPrice should describe the stored execution totals")
			assert.Equal(t, 0.6, od.Fee, "Fee should remain until an update establishes a different fee")
			assert.Equal(t, currency.USDT, od.FeeAsset, "FeeAsset should remain associated with the stored fee")
			assert.Equal(t, 0.01, od.RemainingAmount, "RemainingAmount should remain until an update establishes a different remainder")
		})
	}

	od := &Detail{ExecutedAmount: 2, ExecutedQuoteAmount: 20, AverageExecutedPrice: 10, AssetType: asset.Futures}
	require.NoError(t, od.UpdateOrderFromDetail(&Detail{ExecutedAmount: 2, ExecutedQuoteAmount: 22}), "UpdateOrderFromDetail must not error")
	assert.Zero(t, od.AverageExecutedPrice, "AverageExecutedPrice should clear when derivative execution units do not permit safe inference")
}

func testUpdateOrderFromDetailNegativeAverage(t *testing.T) {
	t.Parallel()
	od := &Detail{Exchange: "test", OrderID: "1", AssetType: asset.Spread, Amount: 2, ExecutedAmount: 1, AverageExecutedPrice: -57.7}
	require.NoError(t, od.UpdateOrderFromDetail(&Detail{ExecutedAmount: 1.5, AverageExecutedPrice: -58}), "UpdateOrderFromDetail must not error")
	assert.Equal(t, -58.0, od.AverageExecutedPrice, "a negative spread average should replace the stored one")
}

func testUpdateOrderFromDetailAverageConditions(t *testing.T) {
	t.Parallel()
	od := &Detail{ExecutedAmount: 1, ExecutedQuoteAmount: 10, AverageExecutedPrice: 10}
	require.NoError(t, od.UpdateOrderFromDetail(&Detail{ExecutedAmount: 2, ExecutedQuoteAmount: 22}), "UpdateOrderFromDetail must not error")
	assert.Zero(t, od.AverageExecutedPrice, "an order with no asset type should not have its average derived")

	od = &Detail{ExecutedAmount: 1, ExecutedQuoteAmount: 10, AverageExecutedPrice: 10, AssetType: asset.Spot}
	require.NoError(t, od.UpdateOrderFromDetail(&Detail{ExecutedAmount: 2, ExecutedQuoteAmount: 22, AssetType: asset.Futures}), "UpdateOrderFromDetail must not error")
	assert.Zero(t, od.AverageExecutedPrice, "the update's derivative asset type should take precedence")

	od = &Detail{ExecutedAmount: 0.01, ExecutedQuoteAmount: 600, AverageExecutedPrice: 60001, AssetType: asset.Spot}
	require.NoError(t, od.UpdateOrderFromDetail(&Detail{ExecutedAmount: 0.01, ExecutedQuoteAmount: 600}), "UpdateOrderFromDetail must not error")
	assert.Equal(t, 60001.0, od.AverageExecutedPrice, "restated totals should keep an explicit average")
}

func testUpdateOrderFromDetailFeeAsset(t *testing.T) {
	t.Parallel()

	od := &Detail{Fee: 0.6, FeeAsset: currency.USDT}
	require.NoError(t, od.UpdateOrderFromDetail(&Detail{FeeAsset: currency.BTC}), "UpdateOrderFromDetail must not error")
	assert.Equal(t, 0.6, od.Fee, "an omitted fee should retain the stored fee")
	assert.Equal(t, currency.USDT, od.FeeAsset, "an omitted fee should not relabel the stored fee")

	require.NoError(t, od.UpdateOrderFromDetail(&Detail{Fee: -0.2, FeeAsset: currency.BTC}), "UpdateOrderFromDetail must not error")
	assert.Equal(t, -0.2, od.Fee, "a negative fee should update the stored fee")
	assert.Equal(t, currency.BTC, od.FeeAsset, "a non-zero fee should update its fee asset")
}

// TestUpdateOrderFromDetailTradesOnly pins the behaviour for feeds that report
// fills without a remainder (bitmex execution, kraken ownTrades, huobi
// trade.clearing). The engine merges such a detail into a copy of the stored
// order first, so this method sees the stored remainder alongside the new
// trade; that remainder is now left alone rather than reduced by the trade
// amount. Those exchanges get their remainder from a companion order feed or
// the REST poll instead.
func TestUpdateOrderFromDetailTradesOnly(t *testing.T) {
	t.Parallel()

	od := &Detail{OrderID: "ghi", Amount: 10, RemainingAmount: 10}
	om := &Detail{
		OrderID:         "ghi",
		Amount:          10,
		RemainingAmount: 10,
		Trades:          []TradeHistory{{TID: "1", Price: 100, Amount: 4}},
	}
	require.NoError(t, od.UpdateOrderFromDetail(om), "UpdateOrderFromDetail must not error")

	require.Len(t, od.Trades, 1, "trade must be merged")
	assert.Equal(t, 10.0, od.RemainingAmount, "RemainingAmount should be left as reported, not reduced by the merged trade")
}

func TestClassificationError_Error(t *testing.T) {
	class := ClassificationError{OrderID: "1337", Exchange: "test", Err: errors.New("test error")}
	require.Equal(t, "Exchange test: OrderID: 1337 classification error: test error", class.Error())
	class.OrderID = ""
	assert.Equal(t, "Exchange test: classification error: test error", class.Error())
}

func TestValidationOnOrderTypes(t *testing.T) {
	var cancelMe *Cancel
	require.ErrorIs(t, cancelMe.Validate(), ErrCancelOrderIsNil)

	cancelMe = new(Cancel)
	err := cancelMe.Validate()
	assert.NoError(t, err)

	err = cancelMe.Validate(cancelMe.PairAssetRequired())
	assert.ErrorIs(t, err, ErrPairIsEmpty)

	cancelMe.Pair = currency.NewBTCUSDT()
	err = cancelMe.Validate(cancelMe.PairAssetRequired())
	assert.ErrorIs(t, err, ErrAssetNotSet)

	cancelMe.AssetType = asset.Spot
	err = cancelMe.Validate(cancelMe.PairAssetRequired())
	assert.NoError(t, err)
	require.Error(t, cancelMe.Validate(cancelMe.StandardCancel()))

	require.NoError(t, cancelMe.Validate(validate.Check(func() error {
		return nil
	})))
	cancelMe.OrderID = "1337"
	require.NoError(t, cancelMe.Validate(cancelMe.StandardCancel()))

	var getOrders *MultiOrderRequest
	err = getOrders.Validate()
	require.ErrorIs(t, err, ErrGetOrdersRequestIsNil)

	getOrders = new(MultiOrderRequest)
	err = getOrders.Validate()
	require.ErrorIs(t, err, asset.ErrNotSupported)

	getOrders.AssetType = asset.Spot
	err = getOrders.Validate()
	require.ErrorIs(t, err, ErrSideIsInvalid)

	getOrders.Side = AnySide
	err = getOrders.Validate()
	require.ErrorIs(t, err, ErrUnrecognisedOrderType)

	errTestError := errors.New("test error")
	getOrders.Type = AnyType
	err = getOrders.Validate(validate.Check(func() error {
		return errTestError
	}))
	require.ErrorIs(t, err, errTestError)

	err = getOrders.Validate(validate.Check(func() error {
		return nil
	}))
	require.NoError(t, err)

	var modifyOrder *Modify
	require.ErrorIs(t, modifyOrder.Validate(), ErrModifyOrderIsNil)

	modifyOrder = new(Modify)
	require.ErrorIs(t, modifyOrder.Validate(), ErrPairIsEmpty)

	modifyOrder.Pair = currency.NewBTCUSD()
	require.ErrorIs(t, modifyOrder.Validate(), ErrAssetNotSet)

	modifyOrder.AssetType = asset.Spot
	require.ErrorIs(t, modifyOrder.Validate(), ErrOrderIDNotSet)

	modifyOrder.ClientOrderID = "1337"
	require.NoError(t, modifyOrder.Validate())
	require.Error(t, modifyOrder.Validate(validate.Check(func() error { return errors.New("this must error") })))
	require.NoError(t, modifyOrder.Validate(validate.Check(func() error { return nil })))
}

func TestMatchFilter(t *testing.T) {
	t.Parallel()
	id := uuid.NewV4()

	assert.True(t, new(Detail).MatchFilter(&Filter{}), "an empty filter should match an empty order")
	assert.True(t, (&Detail{Exchange: "E", OrderID: "A", Side: Sell, Pair: currency.NewBTCUSD()}).MatchFilter(&Filter{}), "an empty filter should match any order")

	tests := []struct {
		description string
		filter      Filter
		order       Detail
		result      bool
	}{
		{"Exchange ✓", Filter{Exchange: "A"}, Detail{Exchange: "A"}, true},
		{"Exchange 𐄂", Filter{Exchange: "A"}, Detail{Exchange: "B"}, false},
		{"Exchange Empty", Filter{Exchange: "A"}, Detail{}, false},
		{"Exchange name with different casing", Filter{Exchange: "Binance"}, Detail{Exchange: "binance"}, true},
		{"InternalOrderID ✓", Filter{InternalOrderID: id}, Detail{InternalOrderID: id}, true},
		{"InternalOrderID 𐄂", Filter{InternalOrderID: id}, Detail{InternalOrderID: uuid.NewV4()}, false},
		{"InternalOrderID Empty", Filter{InternalOrderID: id}, Detail{}, false},
		{"OrderID ✓", Filter{OrderID: "A"}, Detail{OrderID: "A"}, true},
		{"OrderID 𐄂", Filter{OrderID: "A"}, Detail{OrderID: "B"}, false},
		{"OrderID Empty", Filter{OrderID: "A"}, Detail{}, false},
		{"ClientOrderID ✓", Filter{ClientOrderID: "A"}, Detail{ClientOrderID: "A"}, true},
		{"ClientOrderID 𐄂", Filter{ClientOrderID: "A"}, Detail{ClientOrderID: "B"}, false},
		{"ClientOrderID Empty", Filter{ClientOrderID: "A"}, Detail{}, false},
		{"ClientID ✓", Filter{ClientID: "A"}, Detail{ClientID: "A"}, true},
		{"ClientID 𐄂", Filter{ClientID: "A"}, Detail{ClientID: "B"}, false},
		{"ClientID Empty", Filter{ClientID: "A"}, Detail{}, false},
		{"AnySide Buy", Filter{Side: AnySide}, Detail{Side: Buy}, true},
		{"AnySide Sell", Filter{Side: AnySide}, Detail{Side: Sell}, true},
		{"AnySide Empty", Filter{Side: AnySide}, Detail{}, true},
		{"Side ✓", Filter{Side: Buy}, Detail{Side: Buy}, true},
		{"Side 𐄂", Filter{Side: Buy}, Detail{Side: Sell}, false},
		{"Side Empty", Filter{Side: Buy}, Detail{}, false},
		{"Status ✓", Filter{Status: Open}, Detail{Status: Open}, true},
		{"Status 𐄂", Filter{Status: Open}, Detail{Status: New}, false},
		{"Status Empty", Filter{Status: Open}, Detail{}, false},
		{"AssetType ✓", Filter{AssetType: asset.Spot}, Detail{AssetType: asset.Spot}, true},
		{"AssetType 𐄂", Filter{AssetType: asset.Spot}, Detail{AssetType: asset.Index}, false},
		{"AssetType Empty", Filter{AssetType: asset.Spot}, Detail{}, false},
		{"Pair ✓", Filter{Pair: currency.NewBTCUSDT()}, Detail{Pair: currency.NewBTCUSDT()}, true},
		{"Pair 𐄂", Filter{Pair: currency.NewBTCUSDT()}, Detail{Pair: currency.NewBTCUSD()}, false},
		{"Pair Empty", Filter{Pair: currency.NewBTCUSDT()}, Detail{}, false},
		{"AccountID ✓", Filter{AccountID: "A"}, Detail{AccountID: "A"}, true},
		{"AccountID 𐄂", Filter{AccountID: "A"}, Detail{AccountID: "B"}, false},
		{"AccountID Empty", Filter{AccountID: "A"}, Detail{}, false},
	}
	for _, tt := range tests {
		t.Run(tt.description, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tt.result, tt.order.MatchFilter(&tt.filter), "MatchFilter must return correctly")
		})
	}
}

func TestDetail_IsActive(t *testing.T) {
	t.Parallel()
	t.Run("quote-sized orders", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name   string
			detail Detail
			active bool
		}{
			{"unfilled", Detail{QuoteAmount: 180, Status: Open}, true},
			{"filled", Detail{QuoteAmount: 180, ExecutedAmount: 3, Status: Filled}, false},
			{"base quantity fully executed despite active status", Detail{Amount: 1, ExecutedAmount: 1, QuoteAmount: 60, Status: Active}, false},
			{"base fill larger than quote budget", Detail{QuoteAmount: 10, ExecutedAmount: 100000, Status: PartiallyFilled}, true},
			{"budget spent pending final status", Detail{QuoteAmount: 180, ExecutedAmount: 3, ExecutedQuoteAmount: 180, Status: PartiallyFilled}, true},
			{"unknown status", Detail{QuoteAmount: 180, ExecutedAmount: 2, Status: UnknownStatus}, false},
			{"cancelled", Detail{QuoteAmount: 180, Status: Cancelled}, false},
			{"negative base quantity", Detail{Amount: -1, QuoteAmount: 180, Status: Open}, false},
			{"market order past the base size it also gave", Detail{Type: Market, Side: Buy, Amount: 200, QuoteAmount: 180, ExecutedAmount: 300, ExecutedQuoteAmount: 180, Status: PartiallyFilled}, true},
			{"market sell at the base size it also gave", Detail{Type: Market, Side: Sell, Amount: 2, QuoteAmount: 180, ExecutedAmount: 2, Status: PartiallyFilled}, true},
			{"filled market order given both sizes", Detail{Type: Market, Amount: 4, QuoteAmount: 180, ExecutedAmount: 3, Status: Filled}, false},
			{"market order past its only size", Detail{Type: Market, Amount: 1, ExecutedAmount: 2, Status: PartiallyFilled}, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				assert.Equal(t, tc.active, tc.detail.IsActive(), "IsActive should respect status without comparing base fills with quote budgets")
			})
		}
	})
	orders := map[int]Detail{
		0: {Amount: 0.0, Status: Active},
		1: {Amount: 1.0, ExecutedAmount: 0.9, Status: Active},
		2: {Amount: 1.0, ExecutedAmount: 1.0, Status: Active},
		3: {Amount: 1.0, ExecutedAmount: 1.1, Status: Active},
	}

	amountTests := map[int]struct {
		o              Detail
		expectedResult bool
	}{
		0: {orders[0], false},
		1: {orders[1], true},
		2: {orders[2], false},
		3: {orders[3], false},
	}
	for num, tt := range amountTests {
		assert.Equalf(t, tt.expectedResult, tt.o.IsActive(), "amountTests[%v] failed", num)
	}

	for _, s := range []Status{
		New, Open, Pending, Active, PartiallyFilled, PendingCancel, AutoDeleverage, Hidden,
	} {
		assert.True(t, (&Detail{Amount: 1.0, Status: s}).IsActive(), s)
	}

	for _, s := range []Status{
		PartiallyCancelled, Filled, Cancelled, InsufficientBalance, MarketUnavailable, Rejected, Expired, AnyStatus, UnknownStatus, Closed,
	} {
		assert.False(t, (&Detail{Amount: 1.0, Status: s}).IsActive(), s)
	}
}

var activeBenchmark = Detail{Status: Pending, Amount: 1}

func BenchmarkIsActive(b *testing.B) {
	for b.Loop() {
		if !activeBenchmark.IsActive() {
			b.Fatal("expected true")
		}
	}
}

// TestDetail_IsInactive tests the integration of Status.IsInactive with amount checks
// See also TestStatus_IsInactive
func TestDetail_IsInactive(t *testing.T) {
	t.Parallel()

	t.Run("quote-sized orders", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			status   Status
			inactive bool
		}{
			{Open, false}, {PartiallyFilled, false}, {Filled, true}, {Cancelled, true}, {UnknownStatus, false},
		} {
			t.Run(tc.status.String(), func(t *testing.T) {
				t.Parallel()
				detail := Detail{QuoteAmount: 180, ExecutedAmount: 3, Status: tc.status}
				assert.Equal(t, tc.inactive, detail.IsInactive(), "IsInactive should use status when the base quantity is unknown")
				detail.Type, detail.Side, detail.Amount, detail.ExecutedQuoteAmount = Market, Buy, 2, 180
				assert.Equal(t, tc.inactive, detail.IsInactive(), "IsInactive should use status when a market order gave both sizes")
			})
		}
	})

	for _, d := range []Detail{
		{Amount: 1.0, Status: Closed, ClientID: "Closed Status"},
		{Amount: 0.0, Status: Active, ClientID: "Amount = 0"},
		{Amount: 1.0, ExecutedAmount: 1.0, Status: Active, ClientID: "Amount = ExecutedAmount"},
		{Amount: 1.0, ExecutedAmount: 1.1, Status: Active, ClientID: "Amount < ExecutedAmount"},
		{Type: Market, Amount: 1.0, ExecutedAmount: 2.0, Status: PartiallyFilled, ClientID: "Market order past its only size"},
		{Type: Limit, Amount: 1.0, QuoteAmount: 180, ExecutedAmount: 2.0, Status: PartiallyFilled, ClientID: "Limit order past its base size"},
	} {
		assert.True(t, d.IsInactive(), d.ClientID+" should be Inactive")
	}

	for _, d := range []Detail{
		{Amount: 1.0, Status: Active, ClientID: "Amount > 0"},
		{Amount: 1.0, ExecutedAmount: 0.9, Status: PartiallyFilled, ClientID: "Amount > ExecutedAmount"},
		{Amount: 1.0, Status: UnknownStatus, ClientID: "Regression: UnknownStatus"},
		{Type: Market, Side: Sell, Amount: 2.0, QuoteAmount: 180, ExecutedAmount: 2.0, Status: PartiallyFilled, ClientID: "Market sell at the base size it also gave"},
	} {
		assert.False(t, d.IsInactive(), d.ClientID+" should not be Inactive")
	}
}

func TestStatus_IsInactive(t *testing.T) {
	t.Parallel()
	for _, s := range []Status{
		New, Open, Pending, Active, PartiallyFilled, PendingCancel, AutoDeleverage, Hidden, UnknownStatus,
	} {
		assert.Falsef(t, s.IsInactive(), "%s should not be inactive", s)
	}

	for _, s := range []Status{
		PartiallyCancelled, Filled, Cancelled, InsufficientBalance, MarketUnavailable, Rejected, Expired, AnyStatus, Closed, Cancelling, Liquidated,
	} {
		assert.Truef(t, s.IsInactive(), "%s should be inactive", s)
	}
}

var inactiveBenchmark = Detail{Status: Closed, Amount: 1}

func BenchmarkIsInactive(b *testing.B) {
	for b.Loop() {
		require.True(b, inactiveBenchmark.IsInactive())
	}
}

func TestIsOrderPlaced(t *testing.T) {
	t.Parallel()
	statusTests := map[int]struct {
		o              Detail
		expectedResult bool
	}{
		0:  {Detail{Amount: 1.0, ExecutedAmount: 0.0, Status: AnyStatus}, false},
		1:  {Detail{Amount: 1.0, ExecutedAmount: 0.0, Status: New}, true},
		2:  {Detail{Amount: 1.0, ExecutedAmount: 0.0, Status: Active}, true},
		3:  {Detail{Amount: 1.0, ExecutedAmount: 0.0, Status: PartiallyCancelled}, true},
		4:  {Detail{Amount: 1.0, ExecutedAmount: 0.0, Status: PartiallyFilled}, true},
		5:  {Detail{Amount: 1.0, ExecutedAmount: 0.0, Status: Filled}, true},
		6:  {Detail{Amount: 1.0, ExecutedAmount: 0.0, Status: Cancelled}, true},
		7:  {Detail{Amount: 1.0, ExecutedAmount: 0.0, Status: PendingCancel}, true},
		8:  {Detail{Amount: 1.0, ExecutedAmount: 0.0, Status: InsufficientBalance}, false},
		9:  {Detail{Amount: 1.0, ExecutedAmount: 0.0, Status: MarketUnavailable}, false},
		10: {Detail{Amount: 1.0, ExecutedAmount: 0.0, Status: Rejected}, false},
		11: {Detail{Amount: 1.0, ExecutedAmount: 0.0, Status: Expired}, true},
		12: {Detail{Amount: 1.0, ExecutedAmount: 0.0, Status: Hidden}, true},
		13: {Detail{Amount: 1.0, ExecutedAmount: 0.0, Status: UnknownStatus}, false},
		14: {Detail{Amount: 1.0, ExecutedAmount: 0.0, Status: Open}, true},
		15: {Detail{Amount: 1.0, ExecutedAmount: 0.0, Status: AutoDeleverage}, true},
		16: {Detail{Amount: 1.0, ExecutedAmount: 0.0, Status: Closed}, true},
		17: {Detail{Amount: 1.0, ExecutedAmount: 0.0, Status: Pending}, true},
	}
	// specific tests
	for num, tt := range statusTests {
		t.Run(fmt.Sprintf("TEST CASE: %d", num), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tt.expectedResult, tt.o.WasOrderPlaced(), "statusTests[%v] failed", num)
		})
	}
}

func TestGenerateInternalOrderID(t *testing.T) {
	id := uuid.NewV4()
	od := Detail{
		InternalOrderID: id,
	}
	od.GenerateInternalOrderID()
	assert.Equal(t, id, od.InternalOrderID, "Should not be able to generate a new internal order ID")

	od = Detail{}
	od.GenerateInternalOrderID()
	assert.NotEqual(t, uuid.Nil(), od.InternalOrderID, "unable to generate internal order ID")
}

func TestDetail_Copy(t *testing.T) {
	t.Parallel()
	d := []Detail{
		{
			Exchange: "Binance",
		},
		{
			Exchange: "Binance",
			Trades: []TradeHistory{
				{Price: 1},
			},
		},
	}
	for i := range d {
		r := d[i].Copy()
		assert.Truef(t, reflect.DeepEqual(d[i], r), "[%d] Copy does not contain same elements, expected: %v\ngot:%v", i, d[i], r)
		if len(d[i].Trades) > 0 {
			assert.NotSamef(t, &d[i].Trades[0], &r.Trades[0], "[%d]Trades point to the same data elements", i)
		}
	}
}

func TestDetail_CopyToPointer(t *testing.T) {
	t.Parallel()
	d := []Detail{
		{
			Exchange: "Binance",
		},
		{
			Exchange: "Binance",
			Trades: []TradeHistory{
				{Price: 1},
			},
		},
	}
	for i := range d {
		r := d[i].CopyToPointer()
		assert.Truef(t, reflect.DeepEqual(d[i], *r), "[%d] Copy does not contain same elements, expected: %v\ngot:%v", i, d[i], r)
		if len(d[i].Trades) > 0 {
			assert.NotSamef(t, &d[i].Trades[0], &r.Trades[0], "[%d]Trades point to the same data elements", i)
		}
	}
}

func TestDetail_CopyPointerOrderSlice(t *testing.T) {
	t.Parallel()
	d := []*Detail{
		{
			Exchange: "Binance",
		},
		{
			Exchange: "Binance",
			Trades: []TradeHistory{
				{Price: 1},
			},
		},
	}

	sliceCopy := CopyPointerOrderSlice(d)
	for i := range sliceCopy {
		assert.Truef(t, reflect.DeepEqual(*sliceCopy[i], *d[i]), "[%d] Copy does not contain same elements, expected: %v\ngot:%v", i, sliceCopy[i], d[i])
		if len(sliceCopy[i].Trades) > 0 {
			assert.NotSamef(t, &sliceCopy[i].Trades[0], &d[i].Trades[0], "[%d]Trades point to the same data elements", i)
		}
	}
}

func TestDeriveModify(t *testing.T) {
	t.Parallel()
	var o *Detail
	_, err := o.DeriveModify()
	require.ErrorIs(t, err, errOrderDetailIsNil)

	pair := currency.NewPair(currency.BTC, currency.AUD)

	o = &Detail{
		Exchange:      "wow",
		OrderID:       "wow2",
		ClientOrderID: "wow3",
		Type:          Market,
		Side:          Long,
		AssetType:     asset.Futures,
		Pair:          pair,
	}

	mod, err := o.DeriveModify()
	require.NoError(t, err)
	require.NotNil(t, mod)

	exp := &Modify{
		Exchange:      "wow",
		OrderID:       "wow2",
		ClientOrderID: "wow3",
		Type:          Market,
		Side:          Long,
		AssetType:     asset.Futures,
		Pair:          pair,
	}
	assert.Equal(t, exp, mod)
}

func TestDeriveModifyResponse(t *testing.T) {
	t.Parallel()
	var mod *Modify
	_, err := mod.DeriveModifyResponse()
	require.ErrorIs(t, err, errOrderDetailIsNil)

	pair := currency.NewPair(currency.BTC, currency.AUD)

	mod = &Modify{
		Exchange:      "wow",
		OrderID:       "wow2",
		ClientOrderID: "wow3",
		Type:          Market,
		Side:          Long,
		AssetType:     asset.Futures,
		Pair:          pair,
	}

	modresp, err := mod.DeriveModifyResponse()
	require.NoError(t, err, "DeriveModifyResponse must not error")
	require.NotNil(t, modresp)

	exp := &ModifyResponse{
		Exchange:      "wow",
		OrderID:       "wow2",
		ClientOrderID: "wow3",
		Type:          Market,
		Side:          Long,
		AssetType:     asset.Futures,
		Pair:          pair,
	}
	assert.Equal(t, exp, modresp)
}

func TestDeriveCancel(t *testing.T) {
	t.Parallel()
	var o *Detail
	_, err := o.DeriveCancel()
	require.ErrorIs(t, err, errOrderDetailIsNil)

	pair := currency.NewPair(currency.BTC, currency.AUD)

	o = &Detail{
		Exchange:      "wow",
		OrderID:       "wow1",
		AccountID:     "wow2",
		ClientID:      "wow3",
		ClientOrderID: "wow4",
		Type:          Market,
		Side:          Long,
		Pair:          pair,
		AssetType:     asset.Futures,
	}
	cancel, err := o.DeriveCancel()
	require.NoError(t, err)
	assert.Equal(t, "wow", cancel.Exchange, "DeriveCancel should set Exchange correctly")
	assert.Equal(t, "wow1", cancel.OrderID, "DeriveCancel should set OrderID correctly")
	assert.Equal(t, "wow2", cancel.AccountID, "DeriveCancel should set AccountID correctly")
	assert.Equal(t, "wow3", cancel.ClientID, "DeriveCancel should set ClientID correctly")
	assert.Equal(t, "wow4", cancel.ClientOrderID, "DeriveCancel should set ClientOrderID correctly")
	assert.Equal(t, Market, cancel.Type, "DeriveCancel should set Type correctly")
	assert.Equal(t, Long, cancel.Side, "DeriveCancel should set Side correctly")
	assert.True(t, pair.Equal(cancel.Pair), "DeriveCancel should set Pair correctly")
	assert.Equal(t, asset.Futures, cancel.AssetType, "DeriveCancel should set AssetType correctly")
}

func TestGetOrdersRequest_Filter(t *testing.T) {
	request := new(MultiOrderRequest)
	request.AssetType = asset.Spot
	request.Type = AnyType
	request.Side = AnySide
	BTCUSD := currency.NewBTCUSD()
	LTCUSD := currency.NewPair(currency.LTC, currency.USD)
	orders := []Detail{
		{OrderID: "0", Pair: BTCUSD, AssetType: asset.Spot, Type: Limit, Side: Buy},
		{OrderID: "1", Pair: BTCUSD, AssetType: asset.Spot, Type: Limit, Side: Sell},
		{OrderID: "2", Pair: BTCUSD, AssetType: asset.Spot, Type: Market, Side: Buy},
		{OrderID: "3", Pair: BTCUSD, AssetType: asset.Spot, Type: Market, Side: Sell},
		{OrderID: "4", Pair: BTCUSD, AssetType: asset.Futures, Type: Limit, Side: Buy},
		{OrderID: "5", Pair: BTCUSD, AssetType: asset.Futures, Type: Limit, Side: Sell},
		{OrderID: "6", Pair: BTCUSD, AssetType: asset.Futures, Type: Market, Side: Buy},
		{OrderID: "7", Pair: BTCUSD, AssetType: asset.Futures, Type: Market, Side: Sell},
		{OrderID: "8", Pair: LTCUSD, AssetType: asset.Spot, Type: Limit, Side: Buy},
		{OrderID: "9", Pair: LTCUSD, AssetType: asset.Spot, Type: Limit, Side: Sell},
		{OrderID: "10", Pair: LTCUSD, AssetType: asset.Spot, Type: Market, Side: Buy},
		{OrderID: "11", Pair: LTCUSD, AssetType: asset.Spot, Type: Market, Side: Sell},
		{OrderID: "12", Pair: LTCUSD, AssetType: asset.Futures, Type: Limit, Side: Buy},
		{OrderID: "13", Pair: LTCUSD, AssetType: asset.Futures, Type: Limit, Side: Sell},
		{OrderID: "14", Pair: LTCUSD, AssetType: asset.Futures, Type: Market, Side: Buy},
		{OrderID: "15", Pair: LTCUSD, AssetType: asset.Futures, Type: Market, Side: Sell},
	}

	shinyAndClean := request.Filter("test", orders)
	require.Len(t, shinyAndClean, 16)

	for x := range shinyAndClean {
		require.Equal(t, strconv.FormatInt(int64(x), 10), shinyAndClean[x].OrderID)
	}

	request.Pairs = []currency.Pair{LTCUSD}

	// Kicks off time error
	request.EndTime = time.Unix(1336, 0)
	request.StartTime = time.Unix(1337, 0)

	shinyAndClean = request.Filter("test", orders)
	require.Len(t, shinyAndClean, 8)

	for x := range shinyAndClean {
		require.Equal(t, strconv.FormatInt(int64(x)+8, 10), shinyAndClean[x].OrderID)
	}
}

func TestIsValidOrderSubmissionSide(t *testing.T) {
	t.Parallel()
	assert.False(t, IsValidOrderSubmissionSide(UnknownSide))
	assert.True(t, IsValidOrderSubmissionSide(Buy))
	assert.False(t, IsValidOrderSubmissionSide(CouldNotBuy))
}

func TestAdjustBaseAmount(t *testing.T) {
	t.Parallel()

	var s *SubmitResponse
	err := s.AdjustBaseAmount(0)
	require.ErrorIs(t, err, errOrderSubmitResponseIsNil)

	s = &SubmitResponse{}
	err = s.AdjustBaseAmount(0)
	require.ErrorIs(t, err, errAmountIsZero)

	s.Amount = 1.7777777777
	err = s.AdjustBaseAmount(1.7777777777)
	require.NoError(t, err)
	require.Equal(t, 1.7777777777, s.Amount)

	s.Amount = 1.7777777777
	err = s.AdjustBaseAmount(1.777)
	require.NoError(t, err)
	assert.Equal(t, 1.777, s.Amount)
}

func TestAdjustQuoteAmount(t *testing.T) {
	t.Parallel()

	var s *SubmitResponse
	err := s.AdjustQuoteAmount(0)
	require.ErrorIs(t, err, errOrderSubmitResponseIsNil)

	s = &SubmitResponse{}
	err = s.AdjustQuoteAmount(0)
	require.ErrorIs(t, err, errAmountIsZero)

	s.QuoteAmount = 5.222222222222
	err = s.AdjustQuoteAmount(5.222222222222)
	require.NoError(t, err)
	require.Equal(t, 5.222222222222, s.QuoteAmount)

	s.QuoteAmount = 5.222222222222
	err = s.AdjustQuoteAmount(5.22222222)
	require.NoError(t, err)
	assert.Equal(t, 5.22222222, s.QuoteAmount)
}

func TestSideUnmarshal(t *testing.T) {
	t.Parallel()
	var s Side
	assert.NoError(t, s.UnmarshalJSON([]byte(`"SELL"`)), "Quoted valid side okay")
	assert.Equal(t, Sell, s, "Correctly set order Side")
	assert.ErrorIs(t, s.UnmarshalJSON([]byte(`"STEAL"`)), ErrSideIsInvalid, "Quoted invalid side errors")
	assert.ErrorIs(t, s.UnmarshalJSON([]byte(`14`)), ErrSideIsInvalid, "non-string valid json is rejected")
}

func TestSideMarshalJSON(t *testing.T) {
	t.Parallel()
	b, err := Buy.MarshalJSON()
	assert.NoError(t, err)
	assert.Equal(t, `"BUY"`, string(b))
	b, err = UnknownSide.MarshalJSON()
	assert.NoError(t, err)
	assert.Equal(t, `"UNKNOWN"`, string(b))
}

func TestGetTradeAmount(t *testing.T) {
	t.Parallel()
	var s *Submit
	require.Zero(t, s.GetTradeAmount(protocol.TradingRequirements{}))
	baseAmount := 420.0
	quoteAmount := 69.0
	s = &Submit{Amount: baseAmount, QuoteAmount: quoteAmount}
	// below will default to base amount with nothing set
	require.Equal(t, baseAmount, s.GetTradeAmount(protocol.TradingRequirements{}))
	require.Equal(t, baseAmount, s.GetTradeAmount(protocol.TradingRequirements{SpotMarketBuyQuotation: true}))
	s.AssetType = asset.Spot
	s.Type = Market
	s.Side = Buy
	require.Equal(t, quoteAmount, s.GetTradeAmount(protocol.TradingRequirements{SpotMarketBuyQuotation: true}))
	require.Equal(t, baseAmount, s.GetTradeAmount(protocol.TradingRequirements{SpotMarketSellBase: true}))
	s.Side = Sell
	require.Equal(t, baseAmount, s.GetTradeAmount(protocol.TradingRequirements{SpotMarketSellBase: true}))
}

func TestStringToTrackingMode(t *testing.T) {
	t.Parallel()
	inputs := map[string]TrackingMode{
		"diStance":   Distance,
		"distance":   Distance,
		"Percentage": Percentage,
		"percentage": Percentage,
		"":           UnknownTrackingMode,
	}
	for k, v := range inputs {
		assert.Equal(t, v, StringToTrackingMode(k))
	}
}

func TestTrackingModeString(t *testing.T) {
	t.Parallel()
	inputs := map[TrackingMode]string{
		Distance:            "distance",
		Percentage:          "percentage",
		UnknownTrackingMode: "",
	}
	for k, v := range inputs {
		require.Equal(t, v, k.String())
	}
}

func TestMarshalOrder(t *testing.T) {
	t.Parallel()
	btx := currency.NewBTCUSDT()
	btx.Delimiter = "-"
	orderSubmit := Submit{
		Exchange:   "test",
		Pair:       btx,
		AssetType:  asset.Spot,
		MarginType: margin.Multi,
		Side:       Buy,
		Type:       Market,
		Amount:     1,
		Price:      1000,
	}
	j, err := json.Marshal(orderSubmit)
	require.NoError(t, err, "Marshal must not error")
	exp := []byte(`{"Exchange":"test","Type":4,"Side":"BUY","Pair":"BTC-USDT","AssetType":"spot","TimeInForce":"","ReduceOnly":false,"Leverage":0,"Price":1000,"Amount":1,"QuoteAmount":0,"TriggerPrice":0,"TriggerPriceType":0,"ClientID":"","ClientOrderID":"","AutoBorrow":false,"AutoRepay":false,"MarginType":"multi","RetrieveFees":false,"RetrieveFeeDelay":0,"RiskManagementModes":{"Mode":"","TakeProfit":{"Enabled":false,"TriggerPriceType":0,"Price":0,"LimitPrice":0,"OrderType":0},"StopLoss":{"Enabled":false,"TriggerPriceType":0,"Price":0,"LimitPrice":0,"OrderType":0},"StopEntry":{"Enabled":false,"TriggerPriceType":0,"Price":0,"LimitPrice":0,"OrderType":0}},"EndTime":"0001-01-01T00:00:00Z","StopDirection":false,"TrackingMode":0,"TrackingValue":0,"LimitTrackingMode":0,"LimitTrackingValue":0,"RFQDisabled":false,"SlippageTolerance":0}`)
	assert.Equal(t, exp, j)
}

func TestAdd(t *testing.T) {
	t.Parallel()
	var c CancelAllResponse
	c.Add("order1", "cancelled")
	assert.Equal(t, "cancelled", c.Status["order1"])
}

func TestPosition(t *testing.T) {
	t.Parallel()
	input := []struct {
		sides []Side
		side  Side
		err   error
	}{
		{[]Side{Short, Sell, Ask}, Short, nil},
		{[]Side{Long, Buy, Bid}, Long, nil},
		{[]Side{Side(123)}, UnknownSide, ErrPositionSideUnsupported},
	}
	for _, a := range input {
		for _, sd := range a.sides {
			side, err := sd.Position()
			assert.Equal(t, a.side, side)
			assert.ErrorIs(t, err, a.err)
		}
	}
}

func TestSortOrders(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		reverse bool
		want    []float64
	}{
		{
			name: "ascending",
			want: []float64{1, 2, 2, 3},
		},
		{
			name:    "descending",
			reverse: true,
			want:    []float64{3, 2, 2, 1},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			orders := []Detail{
				{Price: 2},
				{Price: 3},
				{Price: 1},
				{Price: 2},
			}
			sortOrders(&orders, tc.reverse, func(a, b Detail) int { return cmp.Compare(a.Price, b.Price) })

			got := make([]float64, len(orders))
			for i := range orders {
				got[i] = orders[i].Price
			}
			assert.Equal(t, tc.want, got, "sortOrders should order the prices")
		})
	}

	var empty []Detail
	assert.NotPanics(t, func() { sortOrders(&empty, false, func(a, b Detail) int { return cmp.Compare(a.Price, b.Price) }) },
		"sortOrders should accept an empty slice")
}
