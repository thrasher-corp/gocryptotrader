package order

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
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

var (
	errValidationCheckFailed = errors.New("validation check failed")
	nonFiniteValues          = []float64{math.NaN(), math.Inf(1), math.Inf(-1)}
)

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

	testNonFiniteNumbers(t, Submit{Exchange: "test", Pair: testPair, AssetType: asset.Spot, Side: Sell, Type: StopLimit, Amount: 1, Price: -1, TriggerPrice: 90}, func(s *Submit) error {
		return s.Validate(protocol.TradingRequirements{})
	})
}

// testNonFiniteNumbers tests that check accepts valid, and refuses it once any one of its numbers is NaN or infinite
func testNonFiniteNumbers[T any](t *testing.T, valid T, check func(*T) error) {
	t.Helper()
	require.NoError(t, check(&valid), "validation must accept the request as given")
	for name, index := range floatFields(reflect.TypeFor[T]()) {
		for _, value := range nonFiniteValues {
			t.Run(fmt.Sprintf("%T %s %v", valid, name, value), func(t *testing.T) {
				t.Parallel()
				request := valid
				reflect.ValueOf(&request).Elem().FieldByIndex(index).SetFloat(value)
				err := check(&request)
				require.ErrorIs(t, err, ErrValueNotFinite, "validation must refuse a number which is not finite")
				assert.EqualError(t, err, fmt.Sprintf("%s: %s is %v", ErrValueNotFinite, name, value), "validation should name the field and its value")
			})
		}
	}
}

// floatFields returns the index of every float64 field of t by its path, those of nested structs included
func floatFields(t reflect.Type) map[string][]int {
	fields := make(map[string][]int)
	for f := range t.Fields() {
		if f.Type.Kind() == reflect.Float64 {
			fields[f.Name] = f.Index
		} else if f.Type.Kind() == reflect.Struct {
			for name, index := range floatFields(f.Type) {
				fields[f.Name+"."+name] = slices.Concat(f.Index, index)
			}
		}
	}
	return fields
}

func TestCheckFinite(t *testing.T) {
	t.Parallel()
	assert.NoError(t, checkFinite(numericField{"Price", 0}, numericField{"Amount", -math.MaxFloat64}), "checkFinite should accept zero and negative numbers")
	for _, value := range nonFiniteValues {
		t.Run(fmt.Sprint(value), func(t *testing.T) {
			t.Parallel()
			err := checkFinite(numericField{"Price", 1}, numericField{"Amount", value}, numericField{"Leverage", value})
			require.ErrorIs(t, err, ErrValueNotFinite, "checkFinite must refuse a number which is not finite")
			assert.EqualError(t, err, fmt.Sprintf("%s: Amount is %v", ErrValueNotFinite, value), "checkFinite should name the first field refused")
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
}

func TestSubmitResponse_DeriveDetail(t *testing.T) {
	t.Parallel()
	var s *SubmitResponse
	_, err := s.DeriveDetail(uuid.Nil())
	require.ErrorIs(t, err, errOrderSubmitResponseIsNil)

	id := uuid.NewV4()

	s = &SubmitResponse{}
	deets, err := s.DeriveDetail(id)
	require.NoError(t, err)
	assert.Equal(t, id, deets.InternalOrderID)

	for _, tc := range []struct {
		assetType  asset.Item
		marginType margin.Type
	}{
		{asset.Empty, margin.Isolated},
		{asset.Margin, margin.Isolated},
		{asset.Margin, margin.Multi},
		{asset.USDTMarginedFutures, margin.Isolated},
	} {
		t.Run(fmt.Sprintf("%s order of asset %q", tc.marginType, tc.assetType), func(t *testing.T) {
			t.Parallel()
			deets, err := (&SubmitResponse{AssetType: tc.assetType, MarginType: tc.marginType}).DeriveDetail(uuid.NewV4())
			require.NoError(t, err, "DeriveDetail must not error")
			assert.Equal(t, tc.marginType, deets.MarginType, "DeriveDetail should set MarginType correctly")
			assert.Equal(t, tc.assetType, deets.AssetType, "DeriveDetail should set AssetType correctly")
		})
	}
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

func TestInferCostsAndTimes(t *testing.T) {
	t.Parallel()
	var detail Detail
	detail.InferCostsAndTimes()
	assert.Zero(t, detail.Amount, "InferCostsAndTimes on empty details should set correct Amount")

	detail.CloseTime = time.Now()
	detail.InferCostsAndTimes()
	assert.Equal(t, detail.CloseTime, detail.LastUpdated, "Order last updated not equals close time")

	detail.Amount = 1
	detail.ExecutedAmount = 1
	detail.InferCostsAndTimes()
	assert.Zero(t, detail.AverageExecutedPrice, "InferCostsAndTimes should set AverageExecutedPrice correctly")

	detail.Amount = 1
	detail.ExecutedAmount = 1
	detail.InferCostsAndTimes()
	assert.Zero(t, detail.Cost, "InferCostsAndTimes should set Cost correctly")

	detail.ExecutedAmount = 0

	detail.Amount = 1
	detail.RemainingAmount = 1
	detail.InferCostsAndTimes()
	assert.Equal(t, detail.ExecutedAmount+detail.RemainingAmount, detail.Amount)
	detail.RemainingAmount = 0

	detail.Amount = 1
	detail.ExecutedAmount = 1
	detail.Price = 2
	detail.InferCostsAndTimes()
	assert.Equal(t, 2.0, detail.AverageExecutedPrice)

	detail = Detail{Amount: 1, ExecutedAmount: 2, Cost: 3, Price: 0}
	detail.InferCostsAndTimes()
	assert.Equal(t, 1.5, detail.AverageExecutedPrice)

	detail = Detail{Amount: 1, ExecutedAmount: 2, AverageExecutedPrice: 3}
	detail.InferCostsAndTimes()
	assert.Equal(t, 6.0, detail.Cost)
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
		{"TAKE_PROFIT_LiMIT", TakeProfitLimit, nil},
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
	{"filled", Filled, nil},
	{"FILLED", Filled, nil},
	{"fIlLeD", Filled, nil},
	{"cancelled", Cancelled, nil},
	{"CANCELlED", Cancelled, nil},
	{"cAnCellEd", Cancelled, nil},
	{"MMP_CANCELED", Cancelled, nil},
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
		TimeInForce:      GoodTillCancel | PostOnly,
		HiddenOrder:      true,
		Leverage:         1,
		Price:            1,
		Amount:           1,
		LimitPriceUpper:  1,
		LimitPriceLower:  1,
		TriggerPrice:     1,
		QuoteAmount:      1,
		ExecutedAmount:   1,
		RemainingAmount:  1,
		Fee:              1,
		Exchange:         "1",
		InternalOrderID:  id,
		OrderID:          "1",
		AccountID:        "1",
		ClientID:         "1",
		ClientOrderID:    "DukeOfWombleton",
		TriggeredOrderID: "8886776",
		Type:             1,
		Side:             1,
		Status:           1,
		AssetType:        1,
		MarginType:       margin.Isolated,
		LastUpdated:      updated,
		Pair:             currency.NewBTCUSD(),
		Trades:           []TradeHistory{},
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
	assert.Equal(t, "test", od.Exchange, "Should not be able to update exchange via modify")
	assert.Equal(t, "1", od.OrderID)
	assert.Equal(t, "1", od.ClientID)
	assert.Equal(t, "DukeOfWombleton", od.ClientOrderID)
	assert.Equal(t, "8886776", od.TriggeredOrderID)
	assert.Equal(t, Type(1), od.Type)
	assert.Equal(t, Side(1), od.Side)
	assert.Equal(t, Status(1), od.Status)
	assert.Equal(t, asset.Item(1), od.AssetType)
	assert.Equal(t, margin.Isolated, od.MarginType)
	assert.Equal(t, updated, od.LastUpdated)
	assert.Equal(t, "BTCUSD", od.Pair.String())
	assert.Zero(t, od.ContractAmount)
	assert.Zero(t, od.AverageExecutedPrice)
	assert.Zero(t, od.Cost)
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
		Cost:                 12,
		CloseTime:            closeTime,
		LastUpdated:          lastUpdated,
	})
	require.NoError(t, err)
	assert.Equal(t, 10.0, od.ContractAmount)
	assert.Equal(t, 11.0, od.AverageExecutedPrice)
	assert.Equal(t, 12.0, od.Cost)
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
	assert.Equal(t, 12.0, od.Cost)
	assert.Equal(t, nextCloseTime, od.CloseTime)
	assert.Equal(t, lastUpdatedWithoutIncoming, od.LastUpdated)
	assert.Equal(t, "8886776", od.TriggeredOrderID)
	assert.Equal(t, margin.Isolated, od.MarginType)

	id = uuid.NewV4()

	om = &Detail{
		InternalOrderID: id,
	}

	err = od.UpdateOrderFromDetail(om)
	require.NoError(t, err)
	assert.NotEqual(t, id, od.InternalOrderID, "Should not be able to update the internal order ID after initialisation")

	storedAt := time.UnixMilli(1750515742297)
	incomingAt := storedAt.Add(time.Second)
	openOrder := Detail{
		Exchange:         "Binance",
		OrderID:          "2146760",
		ClientOrderID:    "algo-client",
		TriggeredOrderID: "8886776",
		Pair:             currency.NewBTCUSDT(),
		AssetType:        asset.USDTMarginedFutures,
		Type:             StopLimit,
		Side:             Sell,
		Status:           New,
		Price:            99,
		Amount:           2,
		TriggerPrice:     100,
		Date:             storedAt.Add(-time.Minute),
		LastUpdated:      storedAt,
	}
	closedOrder := openOrder
	closedOrder.Status = Closed
	closedOrder.ExecutedAmount = 2
	closedOrder.AverageExecutedPrice = 99
	closedOrder.CloseTime = storedAt
	closedOrder.Trades = []TradeHistory{
		{TID: "1", Price: 99, Amount: 1.5, Side: Sell, Timestamp: storedAt.Add(-time.Second)},
		{TID: "2", Price: 99, Amount: 0.5, Side: Sell, Timestamp: storedAt},
	}
	for _, tc := range []struct {
		name, incoming, exp        string
		incomingAt, expLastUpdated time.Time
	}{
		{name: "absent triggered order ID", exp: "8886776", incomingAt: incomingAt, expLastUpdated: storedAt},
		{name: "repeated triggered order ID", incoming: "8886776", exp: "8886776", incomingAt: incomingAt, expLastUpdated: storedAt},
		{name: "replaced triggered order ID", incoming: "22542187", exp: "22542187", incomingAt: incomingAt, expLastUpdated: incomingAt},
		{name: "replaced triggered order ID without an update time", incoming: "22542187", exp: "22542187"},
	} {
		for _, s := range []struct {
			name  string
			order Detail
		}{
			{name: "an open order", order: openOrder},
			{name: "a closed order with fills", order: closedOrder},
		} {
			t.Run(tc.name+" on "+s.name, func(t *testing.T) {
				t.Parallel()
				stored := s.order
				stored.InternalOrderID = uuid.NewV4()
				d := stored
				d.Trades = slices.Clone(stored.Trades)
				callStart := time.Now()
				require.NoError(t, d.UpdateOrderFromDetail(&Detail{TriggeredOrderID: tc.incoming, LastUpdated: tc.incomingAt}), "UpdateOrderFromDetail must not error")
				callEnd := time.Now()
				assert.Equal(t, tc.exp, d.TriggeredOrderID, "UpdateOrderFromDetail should keep the stored triggered order ID unless the update carries another")
				if tc.expLastUpdated.IsZero() {
					assert.WithinRange(t, d.LastUpdated, callStart, callEnd, "replacing the triggered order ID without an update time should set LastUpdated to the time of the call")
				} else {
					assert.Equal(t, tc.expLastUpdated, d.LastUpdated, "with nothing else differing, UpdateOrderFromDetail should keep LastUpdated unless it replaces the triggered order ID, then take the update's time if later")
				}
				stored.TriggeredOrderID, stored.LastUpdated = d.TriggeredOrderID, d.LastUpdated
				assert.Equal(t, stored, d, "UpdateOrderFromDetail should leave the stored order's other fields unchanged")
			})
		}
	}

	for _, tc := range []struct {
		name     string
		incoming Detail
		exp      float64
	}{
		{"nothing remaining of a filled order", Detail{Amount: 5, ExecutedAmount: 5, Status: Filled}, 0},
		{"a filled status alone", Detail{Status: Filled}, 0},
		{"nothing said of a filled order's executed amount", Detail{Amount: 5, Status: Filled}, 0},
		{"a filled order with a negative remainder", Detail{Amount: 5, ExecutedAmount: 5, RemainingAmount: -1, Status: Filled}, 3},
		{"a filled order with an amount remaining", Detail{Amount: 5, ExecutedAmount: 4, RemainingAmount: 1, Status: Filled}, 1},
		{"nothing said of a partly filled order's remainder", Detail{Amount: 5, ExecutedAmount: 4, Status: PartiallyFilled}, 3},
		{"a partly filled order's remainder", Detail{Amount: 5, ExecutedAmount: 4, RemainingAmount: 1, Status: PartiallyFilled}, 1},
		{"nothing said of a cancelled order's remainder", Detail{Amount: 5, ExecutedAmount: 2, Status: Cancelled}, 3},
		{"a cancelled status alone", Detail{Status: Cancelled}, 3},
		{"nothing said of the remainder of an order cancelled once partly filled", Detail{Amount: 5, ExecutedAmount: 2, Status: PartiallyFilledCancelled}, 3},
		{"nothing said of an expired order's remainder", Detail{Amount: 5, ExecutedAmount: 2, Status: Expired}, 3},
		{"nothing said of a closed order's remainder", Detail{Amount: 5, ExecutedAmount: 2, Status: Closed}, 3},
		{"a closed order's whole amount executed", Detail{Amount: 5, ExecutedAmount: 5, Status: Closed}, 0},
		{"a closed order's whole amount executed, with its contracts and trades", Detail{Amount: 5, ContractAmount: 500, ExecutedAmount: 5, Status: Closed, Trades: []TradeHistory{{TID: "1", Amount: 5}}}, 0},
		{"a closed order's executed amount above its amount", Detail{Amount: 5, ExecutedAmount: 5.1, Status: Closed}, 0},
		{"a closed order's executed amount just below its amount", Detail{Amount: 5, ExecutedAmount: 4.99999999, Status: Closed}, 3},
		{"a closed order's amount raised above what it executed", Detail{Amount: 6, ExecutedAmount: 5, Status: Closed}, 3},
		{"a closed order's amount lowered to what it executed", Detail{Amount: 0.5, ExecutedAmount: 0.5, Status: Closed}, 0},
		{"a closed order with an amount remaining", Detail{Amount: 5, ExecutedAmount: 4, RemainingAmount: 1, Status: Closed}, 1},
		{"nothing said of a closed order's amount, all of it executed", Detail{ExecutedAmount: 5, Status: Closed}, 0},
		{"a closed status alone", Detail{Status: Closed}, 3},
		{"a fill listed as an order of its own", Detail{Amount: 2, ExecutedAmount: 2}, 3},
		{"no status nor remainder", Detail{ExecutedAmount: 5}, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, status := range []Status{PartiallyFilled, Filled, Closed} {
				stored := &Detail{OrderID: "1", Amount: 5, ExecutedAmount: 2, RemainingAmount: 3, Status: status}
				require.NoErrorf(t, stored.UpdateOrderFromDetail(&tc.incoming), "UpdateOrderFromDetail must not error for an order stored as %s", status)
				assert.Equalf(t, tc.exp, stored.RemainingAmount, "UpdateOrderFromDetail should clear the remainder only of an order with nothing left to execute, here one stored as %s", status)
			}
		})
	}

	for _, tc := range []struct {
		name      string
		status    Status
		remaining float64
	}{
		{"a filled order's remainder alone", Filled, 0},
		{"a closed status alone of an order already executed in full", Closed, 0},
		{"a partly filled order's remainder alone", PartiallyFilled, 0.5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stored := &Detail{OrderID: "1", Amount: 5, ExecutedAmount: 5, RemainingAmount: 3, Status: tc.status, LastUpdated: storedAt}
			for _, at := range []time.Time{incomingAt, incomingAt.Add(time.Second)} {
				require.NoError(t, stored.UpdateOrderFromDetail(&Detail{Status: tc.status, RemainingAmount: tc.remaining, LastUpdated: at}), "UpdateOrderFromDetail must not error")
				assert.Equal(t, tc.remaining, stored.RemainingAmount, "UpdateOrderFromDetail should take the remainder")
				assert.Equal(t, incomingAt, stored.LastUpdated, "UpdateOrderFromDetail should set LastUpdated when it takes the remainder, and not again")
			}
		})
	}

	t.Run("a closed status of an order without an amount", func(t *testing.T) {
		t.Parallel()
		stored := &Detail{OrderID: "1", ExecutedAmount: 2, RemainingAmount: 3}
		require.NoError(t, stored.UpdateOrderFromDetail(&Detail{Status: Closed}), "UpdateOrderFromDetail must not error")
		assert.Equal(t, 3.0, stored.RemainingAmount, "UpdateOrderFromDetail should keep the remainder of an order whose amount isn't known")
	})

	for _, tc := range []struct {
		name                  string
		stored, incoming, exp margin.Type
		expLastUpdated        time.Time
	}{
		{"a margin type where none is stored", margin.Unset, margin.Multi, margin.Multi, incomingAt},
		{"an isolated margin type where none is stored", margin.Unset, margin.Isolated, margin.Isolated, incomingAt},
		{"an isolated margin type over a cross margin one", margin.Multi, margin.Isolated, margin.Isolated, incomingAt},
		{"a cross margin type over an isolated one", margin.Isolated, margin.Multi, margin.Multi, incomingAt},
		{"the same margin type", margin.Isolated, margin.Isolated, margin.Isolated, storedAt},
		{"no margin type", margin.Multi, margin.Unset, margin.Multi, storedAt},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stored := &Detail{OrderID: "1", AssetType: asset.Margin, MarginType: tc.stored, LastUpdated: storedAt}
			require.NoError(t, stored.UpdateOrderFromDetail(&Detail{AssetType: asset.Margin, MarginType: tc.incoming, LastUpdated: incomingAt}), "UpdateOrderFromDetail must not error")
			assert.Equal(t, tc.exp, stored.MarginType, "UpdateOrderFromDetail should take the margin type of an update that has one")
			assert.Equal(t, asset.Margin, stored.AssetType, "UpdateOrderFromDetail should keep the asset")
			assert.Equal(t, tc.expLastUpdated, stored.LastUpdated, "UpdateOrderFromDetail should set LastUpdated only when it takes another margin type")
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

func TestNoOrderID(t *testing.T) {
	t.Parallel()
	assert.ErrorIs(t, ErrCancelAllByOrderID, common.ErrFunctionNotSupported, "ErrCancelAllByOrderID should be an unsupported function")
	for _, tc := range []struct {
		name   string
		cancel *Cancel
		err    error
	}{
		{name: "nil request", err: ErrCancelOrderIsNil},
		{name: "no order ID", cancel: &Cancel{AccountID: "1", ClientID: "1"}},
		{name: "order ID", cancel: &Cancel{OrderID: "1"}, err: ErrCancelAllByOrderID},
		{name: "client order ID", cancel: &Cancel{ClientOrderID: "1"}, err: ErrCancelAllByOrderID},
		{name: "both order IDs", cancel: &Cancel{OrderID: "1", ClientOrderID: "1"}, err: ErrCancelAllByOrderID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := tc.cancel.Validate(tc.cancel.NoOrderID())
			assert.ErrorIs(t, err, tc.err, "Validate should return the expected error")
		})
	}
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

func TestModifyValidate(t *testing.T) {
	t.Parallel()
	testNonFiniteNumbers(t, Modify{Pair: currency.NewBTCUSD(), AssetType: asset.Spot, OrderID: "1337"}, func(m *Modify) error { return m.Validate() })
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
		{"Exchange lower case ✓", Filter{Exchange: "Binance"}, Detail{Exchange: "binance"}, true},
		{"Exchange upper case ✓", Filter{Exchange: "binance"}, Detail{Exchange: "BINANCE"}, true},
		{"Exchange 𐄂", Filter{Exchange: "A"}, Detail{Exchange: "B"}, false},
		{"Exchange Empty", Filter{Exchange: "A"}, Detail{}, false},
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

	for _, d := range []Detail{
		{Amount: 1.0, Status: Closed, ClientID: "Closed Status"},
		{Amount: 0.0, Status: Active, ClientID: "Amount = 0"},
		{Amount: 1.0, ExecutedAmount: 1.0, Status: Active, ClientID: "Amount = ExecutedAmount"},
		{Amount: 1.0, ExecutedAmount: 1.1, Status: Active, ClientID: "Amount < ExecutedAmount"},
	} {
		assert.True(t, d.IsInactive(), d.ClientID+" should be Inactive")
	}

	for _, d := range []Detail{
		{Amount: 1.0, Status: Active, ClientID: "Amount > 0"},
		{Amount: 1.0, ExecutedAmount: 0.9, Status: PartiallyFilled, ClientID: "Amount > ExecutedAmount"},
		{Amount: 1.0, Status: UnknownStatus, ClientID: "Regression: UnknownStatus"},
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
		MarginType:    margin.Isolated,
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
	assert.Equal(t, margin.Isolated, cancel.MarginType, "DeriveCancel should set MarginType correctly")

	for _, marginType := range []margin.Type{margin.Isolated, margin.Multi} {
		t.Run(marginType.String()+" margin order", func(t *testing.T) {
			t.Parallel()
			cancel, err := (&Detail{AssetType: asset.Margin, MarginType: marginType}).DeriveCancel()
			require.NoError(t, err, "DeriveCancel must not error")
			assert.Equal(t, marginType, cancel.MarginType, "DeriveCancel should set MarginType correctly")
			assert.Equal(t, asset.Margin, cancel.AssetType, "DeriveCancel should set AssetType correctly")
		})
	}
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
