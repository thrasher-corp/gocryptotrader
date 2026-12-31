package order

import (
	"cmp"
	"errors"
	"fmt"
	"math"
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

	s = &SubmitResponse{Amount: 10, ExecutedAmount: 4, RemainingAmount: 6, AverageExecutedPrice: 9, Status: PartiallyFilled}
	deets, err = s.DeriveDetail(id)
	require.NoError(t, err, "DeriveDetail must not error")
	exp := &Detail{Amount: 10, ExecutedAmount: 4, RemainingAmount: 6, AverageExecutedPrice: 9, Status: PartiallyFilled, InternalOrderID: id}
	assert.Equal(t, exp, deets, "DeriveDetail should carry what a submission executed, what remains of it and its average price")

	// A remaining amount reported without what executed can be in another unit, such as a market buy's quote amount
	s = &SubmitResponse{Type: Market, Side: Buy, QuoteAmount: 70, RemainingAmount: 0.143511, AverageExecutedPrice: 23360, Status: Filled}
	deets, err = s.DeriveDetail(id)
	require.NoError(t, err, "DeriveDetail must not error")
	exp = &Detail{Type: Market, Side: Buy, QuoteAmount: 70, Status: Filled, InternalOrderID: id}
	assert.Equal(t, exp, deets, "DeriveDetail should leave out a remaining amount and average price reported without what executed")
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

func TestUpdateOrderFromModifyResponse(t *testing.T) { //nolint:tparallel // The status cases update od in order; the table cases share nothing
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

	lastUpdated := time.Now().Add(-time.Hour)
	od = Detail{OrderID: "1", Status: PartiallyFilled, Amount: 10, RemainingAmount: 6, LastUpdated: lastUpdated}
	before := time.Now()
	od.UpdateOrderFromModifyResponse(&ModifyResponse{OrderID: "1", Amount: 12})
	assert.False(t, od.LastUpdated.Before(before), "LastUpdated should be when the order was modified when the response carries no time")
	assert.Equal(t, 6.0, od.RemainingAmount, "RemainingAmount should be kept when the response supplies none")

	od.UpdateOrderFromModifyResponse(&ModifyResponse{OrderID: "1", Status: Filled, RemainingAmount: 2})
	assert.Equal(t, 2.0, od.RemainingAmount, "RemainingAmount should be the one a filled response supplies")
	od.UpdateOrderFromModifyResponse(&ModifyResponse{OrderID: "1", Price: 3})
	assert.Equal(t, 2.0, od.RemainingAmount, "RemainingAmount should be kept by a response without a status")
	od.UpdateOrderFromModifyResponse(&ModifyResponse{OrderID: "1", Status: Filled})
	assert.Zero(t, od.RemainingAmount, "RemainingAmount should be zero once a response without one reports the order filled")

	od.UpdateOrderFromModifyResponse(&ModifyResponse{OrderID: "2"})
	assert.Equal(t, "2", od.OrderID, "OrderID should be the ID a modify response replaces the order with")

	od = Detail{OrderID: "1", Status: PartiallyFilled, Amount: 10, ExecutedAmount: 4, RemainingAmount: 6, LastUpdated: lastUpdated}
	od.UpdateOrderFromModifyResponse(&ModifyResponse{OrderID: "1", ExecutedAmount: 5})
	assert.Equal(t, 5.0, od.ExecutedAmount, "ExecutedAmount should be the one a response supplies")
	assert.True(t, od.LastUpdated.After(lastUpdated), "LastUpdated should move when only what executed changes")
	od.LastUpdated = lastUpdated
	od.UpdateOrderFromModifyResponse(&ModifyResponse{OrderID: "1", ExecutedAmount: 3})
	assert.Equal(t, 5.0, od.ExecutedAmount, "ExecutedAmount should not step back to an older figure a response supplies")
	assert.Equal(t, lastUpdated, od.LastUpdated, "LastUpdated should stay when a response's executed amount changes nothing")
	od.UpdateOrderFromModifyResponse(&ModifyResponse{OrderID: "1", Price: 3})
	assert.Equal(t, 5.0, od.ExecutedAmount, "ExecutedAmount should be kept when the response supplies none")

	od = Detail{OrderID: "1", Status: Filled, Amount: 7, ExecutedAmount: 7}
	od.UpdateOrderFromModifyResponse(&ModifyResponse{OrderID: "1", ExecutedAmount: 5, RemainingAmount: 2})
	assert.Equal(t, 7.0, od.ExecutedAmount, "ExecutedAmount should be kept by a response older than the fills that filled the order")
	assert.Zero(t, od.RemainingAmount, "RemainingAmount should stay zero after a response older than the fills that filled the order")
	od.UpdateOrderFromModifyResponse(&ModifyResponse{OrderID: "1", RemainingAmount: 7})
	assert.Zero(t, od.RemainingAmount, "RemainingAmount should stay zero after a response reporting nothing executed that arrives once the order has filled")

	// The cases update od in order: each status's checks after its executed cases start from the order the last one left
	for _, s := range []Status{Filled, Cancelled, PartiallyFilledCancelled, PartiallyCancelled, Rejected, Expired, Closed} {
		t.Run(s.String(), func(t *testing.T) {
			// The replies report less executed than stored, as much, and more, as a reply can arrive after any of the fills
			for _, executed := range []float64{0, 1, 2, 3} {
				t.Run("executed "+strconv.FormatFloat(executed, 'f', -1, 64), func(t *testing.T) {
					od = Detail{OrderID: "1", Status: s, Price: 100, TriggerPrice: 110, Amount: 9, ExecutedAmount: 2, RemainingAmount: 7}
					od.UpdateOrderFromModifyResponse(&ModifyResponse{OrderID: "1", Price: 99, TriggerPrice: 109, Amount: 8, ExecutedAmount: executed, RemainingAmount: 8 - executed})
					exp := Detail{OrderID: "1", Status: s, Price: 100, TriggerPrice: 110, Amount: 9, ExecutedAmount: max(2, executed), RemainingAmount: 7}
					od.LastUpdated = time.Time{}
					assert.Equalf(t, exp, od, "a response reporting %v executed and what remains, without a status, should leave an order %s", executed, s)
				})
			}

			od.UpdateOrderFromModifyResponse(&ModifyResponse{OrderID: "1", Status: Open, Price: 99, TriggerPrice: 109, Amount: 8, RemainingAmount: 6})
			od.LastUpdated = time.Time{}
			exp := Detail{OrderID: "1", Status: Open, Price: 99, TriggerPrice: 109, Amount: 8, ExecutedAmount: 3, RemainingAmount: 6}
			assert.Equalf(t, exp, od, "a response with a status should update an order %s", s)

			// A replacement's reply can report neither what executed nor what remains, and can arrive after the feeds have
			// cancelled the order it replaces
			od = Detail{OrderID: "1", Status: s, Price: 100, TriggerPrice: 110, Amount: 9, ExecutedAmount: 2, RemainingAmount: 7}
			od.UpdateOrderFromModifyResponse(&ModifyResponse{OrderID: "2", Price: 99, TriggerPrice: 109, Amount: 8})
			od.LastUpdated = time.Time{}
			exp = Detail{OrderID: "2", Status: s, Price: 99, TriggerPrice: 109, Amount: 8, ExecutedAmount: 2, RemainingAmount: 7}
			assert.Equalf(t, exp, od, "a response without what executed or remains should update an order %s", s)
		})
	}
	// The cases update od in turn after the statuses above, so each also checks an update keeps nothing from the order
	// od held before
	for _, s := range []Status{UnknownStatus, New, Open, Active, PartiallyFilled} {
		t.Run(s.String(), func(t *testing.T) {
			od = Detail{OrderID: "1", Status: s, Price: 100, TriggerPrice: 110, Amount: 10, ExecutedAmount: 2, RemainingAmount: 8}
			od.UpdateOrderFromModifyResponse(&ModifyResponse{OrderID: "1", Price: 99, TriggerPrice: 109, Amount: 7, ExecutedAmount: 2, RemainingAmount: 5})
			exp := Detail{OrderID: "1", Status: s, Price: 99, TriggerPrice: 109, Amount: 7, ExecutedAmount: 2, RemainingAmount: 5}
			od.LastUpdated = time.Time{}
			assert.Equalf(t, exp, od, "a response without a status should update an order %s", s)
		})
	}

	for _, tc := range []struct {
		name string
		od   Detail
		m    ModifyResponse
		exp  Detail
	}{
		{
			name: "moving the price to what the trigger price is",
			od:   Detail{OrderID: "1", Status: Open, Price: 90, TriggerPrice: 100, Amount: 7, RemainingAmount: 7},
			m:    ModifyResponse{OrderID: "1", Price: 100, TriggerPrice: 100, Amount: 7, RemainingAmount: 7},
			exp:  Detail{OrderID: "1", Status: Open, Price: 100, TriggerPrice: 100, Amount: 7, RemainingAmount: 7},
		},
		{
			name: "reporting more executed than stored",
			od:   Detail{OrderID: "1", Status: PartiallyFilled, Amount: 10, ExecutedAmount: 4, RemainingAmount: 6},
			m:    ModifyResponse{OrderID: "1", Amount: 7, ExecutedAmount: 5, RemainingAmount: 2},
			exp:  Detail{OrderID: "1", Status: PartiallyFilled, Amount: 7, ExecutedAmount: 5, RemainingAmount: 2},
		},
		{
			name: "reporting nothing executed, older than a fill stored",
			od:   Detail{OrderID: "1", Status: PartiallyFilled, Amount: 7, ExecutedAmount: 2, RemainingAmount: 5},
			m:    ModifyResponse{OrderID: "1", Amount: 7, RemainingAmount: 7},
			exp:  Detail{OrderID: "1", Status: PartiallyFilled, Amount: 7, ExecutedAmount: 2, RemainingAmount: 5},
		},
		{
			name: "older than a fill stored at the amount the order had before",
			od:   Detail{OrderID: "1", Status: PartiallyFilled, Amount: 10, ExecutedAmount: 6, RemainingAmount: 4},
			m:    ModifyResponse{OrderID: "1", Amount: 7, ExecutedAmount: 5, RemainingAmount: 2},
			exp:  Detail{OrderID: "1", Status: PartiallyFilled, Amount: 7, ExecutedAmount: 6, RemainingAmount: 1},
		},
		{
			name: "older than a fill stored, amounts to ten decimal places",
			od:   Detail{OrderID: "1", Status: PartiallyFilled, Amount: 0.3000000003, ExecutedAmount: 0.1000000001, RemainingAmount: 0.2000000002},
			m:    ModifyResponse{OrderID: "1", Amount: 0.3000000003, RemainingAmount: 0.3000000003},
			exp:  Detail{OrderID: "1", Status: PartiallyFilled, Amount: 0.3000000003, ExecutedAmount: 0.1000000001, RemainingAmount: 0.2000000002},
		},
		{
			name: "older than a fill of 0.1 of 0.3 stored",
			od:   Detail{OrderID: "1", Status: PartiallyFilled, Amount: 0.3, ExecutedAmount: 0.1, RemainingAmount: 0.2},
			m:    ModifyResponse{OrderID: "1", Amount: 0.3, RemainingAmount: 0.3},
			exp:  Detail{OrderID: "1", Status: PartiallyFilled, Amount: 0.3, ExecutedAmount: 0.1, RemainingAmount: 0.2},
		},
		{
			name: "older than fills stored beyond the amount it reports",
			od:   Detail{OrderID: "1", Status: PartiallyFilled, Amount: 10, ExecutedAmount: 6, RemainingAmount: 4},
			m:    ModifyResponse{OrderID: "1", Amount: 5, ExecutedAmount: 1, RemainingAmount: 4},
			exp:  Detail{OrderID: "1", Status: PartiallyFilled, Amount: 5, ExecutedAmount: 6},
		},
		{
			name: "reporting an infinite amount, older than a fill stored",
			od:   Detail{OrderID: "1", Status: PartiallyFilled, Amount: 10, ExecutedAmount: 6, RemainingAmount: 4},
			m:    ModifyResponse{OrderID: "1", Amount: math.Inf(1), RemainingAmount: 5},
			exp:  Detail{OrderID: "1", Status: PartiallyFilled, Amount: math.Inf(1), ExecutedAmount: 6, RemainingAmount: math.Inf(1)},
		},
		{
			name: "older than an infinite fill stored",
			od:   Detail{OrderID: "1", Status: PartiallyFilled, Amount: 10, ExecutedAmount: math.Inf(1), RemainingAmount: 4},
			m:    ModifyResponse{OrderID: "1", Amount: 7, RemainingAmount: 5},
			exp:  Detail{OrderID: "1", Status: PartiallyFilled, Amount: 7, ExecutedAmount: math.Inf(1)},
		},
		{
			name: "older than a fill stored, amounts to twenty decimal places, which udecimal cannot hold",
			od:   Detail{OrderID: "1", Status: PartiallyFilled, Amount: 8e-20, ExecutedAmount: 2e-20, RemainingAmount: 6e-20},
			m:    ModifyResponse{OrderID: "1", Amount: 7e-20, RemainingAmount: 7e-20},
			exp:  Detail{OrderID: "1", Status: PartiallyFilled, Amount: 7e-20, ExecutedAmount: 2e-20, RemainingAmount: 5e-20},
		},
		{
			name: "with a status, which reports what remains whatever is stored as executed",
			od:   Detail{OrderID: "1", Status: PartiallyFilled, Amount: 7, ExecutedAmount: 2, RemainingAmount: 5},
			m:    ModifyResponse{OrderID: "1", Status: Open, Amount: 7, RemainingAmount: 7},
			exp:  Detail{OrderID: "1", Status: Open, Amount: 7, ExecutedAmount: 2, RemainingAmount: 7},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.od.UpdateOrderFromModifyResponse(&tc.m)
			tc.od.LastUpdated = time.Time{}
			assert.Equalf(t, tc.exp, tc.od, "a response %s should leave the order as expected", tc.name)
		})
	}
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

	id = uuid.NewV4()

	om = &Detail{
		InternalOrderID: id,
	}

	err = od.UpdateOrderFromDetail(om)
	require.NoError(t, err)
	assert.NotEqual(t, id, od.InternalOrderID, "Should not be able to update the internal order ID after initialisation")

	t.Run("creation time taken only when unknown", func(t *testing.T) {
		t.Parallel()
		created := time.Date(2026, 10, 9, 1, 0, 0, 0, time.UTC)
		reported := created.Add(5 * time.Minute)
		fill := TradeHistory{TID: "t-1", Price: 100, Amount: 0.5, Timestamp: reported}
		// As stored from a websocket snapshot entry, which gives the order's last event but not when it was created
		d := &Detail{Exchange: "test", OrderID: "1", Amount: 1, ExecutedAmount: 0.5, Status: PartiallyFilled, LastUpdated: reported, Trades: []TradeHistory{fill}}
		require.NoError(t, d.UpdateOrderFromDetail(&Detail{Exchange: "test", OrderID: "1"}), "UpdateOrderFromDetail must not error")
		assert.Zero(t, d.Date, "UpdateOrderFromDetail should leave a creation time unknown when an update gives none")
		assert.Equal(t, reported, d.LastUpdated, "UpdateOrderFromDetail should not count an update that gives nothing new")
		// A REST read can give an update time older than the event the order was stored from
		require.NoError(t, d.UpdateOrderFromDetail(&Detail{Exchange: "test", OrderID: "1", Amount: 1, ExecutedAmount: 0.5, Date: created, Status: PartiallyFilledCancelled, CloseTime: reported, LastUpdated: created, Trades: []TradeHistory{fill}}), "UpdateOrderFromDetail must not error")
		assert.Equal(t, created, d.Date, "UpdateOrderFromDetail should give an order without a creation time the update's")
		assert.Equal(t, created, d.LastUpdated, "UpdateOrderFromDetail should take the update's time with its creation time")
		require.NoError(t, d.UpdateOrderFromDetail(&Detail{Exchange: "test", OrderID: "1", Date: created.Add(time.Hour)}), "UpdateOrderFromDetail must not error")
		assert.Equal(t, created, d.Date, "UpdateOrderFromDetail should keep a known creation time over a later one")
		require.NoError(t, d.UpdateOrderFromDetail(&Detail{Exchange: "test", OrderID: "1", Date: created.Add(-time.Hour)}), "UpdateOrderFromDetail must not error")
		assert.Equal(t, created, d.Date, "UpdateOrderFromDetail should keep a known creation time over an earlier one")
		require.NoError(t, d.UpdateOrderFromDetail(&Detail{Exchange: "test", OrderID: "1"}), "UpdateOrderFromDetail must not error")
		assert.Equal(t, created, d.Date, "UpdateOrderFromDetail should keep the creation time when an update gives none")

		dateOnly := &Detail{Exchange: "test", OrderID: "2", Amount: 1}
		require.NoError(t, dateOnly.UpdateOrderFromDetail(&Detail{Exchange: "test", OrderID: "2", Date: created}), "UpdateOrderFromDetail must not error")
		assert.Equal(t, created, dateOnly.Date, "UpdateOrderFromDetail should take a creation time an update gives alone")
		assert.NotZero(t, dateOnly.LastUpdated, "UpdateOrderFromDetail should count taking a creation time as an update")

		later := created.Add(time.Minute)
		// Every field set, so a creation time taken or kept only while some other field is unset fails a row
		holdingEverything := func(date time.Time) Detail {
			return Detail{
				HiddenOrder: true, TimeInForce: GoodTillCancel, ReduceOnly: true, Leverage: 2, Price: 100, Amount: 1,
				ContractAmount: 1, LimitPriceUpper: 110, LimitPriceLower: 90, TriggerPrice: 95, AverageExecutedPrice: 100,
				QuoteAmount: 100, ExecutedAmount: 0.5, RemainingAmount: 0.5, Cost: 50, CostAsset: currency.USD, Fee: 0.1,
				FeeAsset: currency.USD, Exchange: "test", InternalOrderID: uuid.NewV4(), OrderID: "1", ClientOrderID: "c-1",
				AccountID: "a-1", ClientID: "client", Type: Limit, Side: Buy, Status: PartiallyFilled, AssetType: asset.Spot,
				Date: date, CloseTime: later, LastUpdated: later, Pair: currency.NewBTCUSD(), MarginType: margin.Isolated,
				Trades: []TradeHistory{fill}, SettlementCurrency: currency.USD,
			}
		}
		// One update of an order each, so the creation time is taken or kept whatever else the order or the update holds
		for _, tc := range []struct {
			name           string
			stored, update Detail
			date           time.Time
			lastUpdated    time.Time
			counted        bool
		}{
			{name: "taken by an order holding nothing else", update: Detail{Date: created}, date: created, counted: true},
			{name: "taken by an order holding everything else", stored: holdingEverything(time.Time{}), update: Detail{Date: created}, date: created, counted: true},
			{name: "taken from an update holding everything else", update: holdingEverything(created), date: created, lastUpdated: later},
			{name: "taken from an update giving the stored update time again", stored: Detail{LastUpdated: later}, update: Detail{Date: created, LastUpdated: later}, date: created, counted: true},
			{name: "kept by an order holding everything else", stored: holdingEverything(created), update: Detail{Date: later}, date: created},
			{name: "kept over a later one from an update holding everything else", stored: Detail{Date: created}, update: holdingEverything(later), date: created},
			{name: "kept through an update holding everything but a creation time", stored: Detail{Date: created}, update: holdingEverything(time.Time{}), date: created},
			{name: "taken by a closed order", stored: Detail{CloseTime: later}, update: Detail{Date: created}, date: created},
			{name: "taken by an order with a pair", stored: Detail{Pair: currency.NewBTCUSD()}, update: Detail{Date: created}, date: created},
			{name: "taken from an update with a pair", update: Detail{Pair: currency.NewBTCUSD(), Date: created}, date: created},
			{name: "taken from an update with a time", update: Detail{Date: created, LastUpdated: later}, date: created, lastUpdated: later},
			{name: "taken with the update's time over a stored time", stored: Detail{LastUpdated: created}, update: Detail{Date: created, LastUpdated: later}, date: created, lastUpdated: later},
			{name: "not taken from an update's time", update: Detail{LastUpdated: later}},
			{name: "not taken from a close time", update: Detail{CloseTime: later}},
			{name: "kept over a later one from an update with a time", stored: Detail{Date: created}, update: Detail{Date: later, LastUpdated: later}, date: created},
			{name: "kept over an earlier one from an update with a time", stored: Detail{Date: created}, update: Detail{Date: created.Add(-time.Minute), LastUpdated: later}, date: created},
			{name: "kept through a close report without one", stored: Detail{Date: created}, update: Detail{CloseTime: later}, date: created},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				d := tc.stored
				require.NoError(t, d.UpdateOrderFromDetail(&tc.update), "UpdateOrderFromDetail must not error")
				assert.Equal(t, tc.date, d.Date, "UpdateOrderFromDetail should take a creation time only when the order has none")
				if !tc.lastUpdated.IsZero() {
					assert.Equal(t, tc.lastUpdated, d.LastUpdated, "UpdateOrderFromDetail should take the update's time with the creation time")
				}
				if tc.counted {
					assert.NotEqual(t, tc.stored.LastUpdated, d.LastUpdated, "UpdateOrderFromDetail should count taking a creation time as an update")
				}
			})
		}
	})

	t.Run("reports of a known trade merged", func(t *testing.T) {
		t.Parallel()
		tradeTime := time.Date(2026, 10, 19, 1, 2, 3, 0, time.UTC)
		known := TradeHistory{
			TID:         "1",
			Price:       100,
			Amount:      2,
			Fee:         0.5,
			FeeAsset:    "USD",
			Description: "fill",
			Type:        Limit,
			Side:        Buy,
			Timestamp:   tradeTime,
			IsMaker:     true,
			Total:       200,
		}
		stored := &Detail{OrderID: "abc", Trades: []TradeHistory{known}}
		require.NoError(t, stored.UpdateOrderFromDetail(&Detail{OrderID: "abc", Trades: []TradeHistory{{TID: "1"}}}), "UpdateOrderFromDetail must not error")
		assert.Equal(t, []TradeHistory{known}, stored.Trades, "a report of a known trade's ID alone should keep the values stored")

		require.NoError(t, stored.UpdateOrderFromDetail(&Detail{OrderID: "abc", Trades: []TradeHistory{{TID: "1", FeeAsset: "EUR"}}}), "UpdateOrderFromDetail must not error")
		known.FeeAsset = "EUR"
		assert.Equal(t, []TradeHistory{known}, stored.Trades, "a report of a known trade's fee currency alone should replace the stored one")

		reported := TradeHistory{
			TID:         "1",
			Price:       101,
			Amount:      3,
			Fee:         -0.1,
			FeeAsset:    "XBT",
			Description: "rebated fill",
			Type:        Market,
			Side:        Sell,
			Timestamp:   tradeTime.Add(time.Second),
			Total:       303,
		}
		require.NoError(t, stored.UpdateOrderFromDetail(&Detail{OrderID: "abc", Trades: []TradeHistory{reported}}), "UpdateOrderFromDetail must not error")
		assert.Equal(t, []TradeHistory{reported}, stored.Trades, "a report of a known trade should replace the values it holds")

		for _, tc := range []struct {
			name        string
			stored, exp bool
			report      TradeHistory
		}{
			{name: "maker flag set by a report with an amount", exp: true, report: TradeHistory{TID: "1", Amount: 2, IsMaker: true}},
			{name: "maker flag cleared by a report with an amount", stored: true, report: TradeHistory{TID: "1", Amount: 2}},
			{name: "maker flag not set by a report without an amount", report: TradeHistory{TID: "1", IsMaker: true}},
			{name: "maker flag not cleared by a report without an amount", stored: true, exp: true, report: TradeHistory{TID: "1"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				reportTime := tradeTime.Add(time.Second)
				d := &Detail{OrderID: "abc", LastUpdated: tradeTime, Trades: []TradeHistory{{TID: "1", Amount: 2, IsMaker: tc.stored}}}
				require.NoError(t, d.UpdateOrderFromDetail(&Detail{OrderID: "abc", LastUpdated: reportTime, Trades: []TradeHistory{tc.report}}), "UpdateOrderFromDetail must not error")
				assert.Equal(t, []TradeHistory{{TID: "1", Amount: 2, IsMaker: tc.exp}}, d.Trades, "a report should replace the maker flag only when it gives the trade's amount")
				assert.Equal(t, tc.stored != tc.exp, d.LastUpdated.Equal(reportTime), "a report that changes the maker flag alone should count as an update")
			})
		}
	})

	t.Run("remaining amount after an update", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name         string
			stored       Detail
			update       Detail
			expRemaining float64
		}{
			{
				name:         "filled update without a remaining amount",
				stored:       Detail{OrderID: "1", Status: PartiallyFilled, Amount: 10, ExecutedAmount: 4, RemainingAmount: 6},
				update:       Detail{OrderID: "1", Status: Filled, Amount: 10, ExecutedAmount: 10},
				expRemaining: 0,
			},
			{
				name:         "filled update with a remaining amount",
				stored:       Detail{OrderID: "2", Status: New, Amount: 3840, RemainingAmount: 3840},
				update:       Detail{OrderID: "2", Status: Filled, Amount: 3840, ExecutedAmount: 1116, RemainingAmount: 2724},
				expRemaining: 2724,
			},
			{
				name:         "update without a status for a stored filled order",
				stored:       Detail{OrderID: "5", Status: Filled, Amount: 10, ExecutedAmount: 4, RemainingAmount: 6},
				update:       Detail{OrderID: "5"},
				expRemaining: 6,
			},
			{
				name:         "cancellation without a remaining amount",
				stored:       Detail{OrderID: "6", Status: PartiallyFilled, Amount: 10, ExecutedAmount: 4, RemainingAmount: 6},
				update:       Detail{OrderID: "6", Status: Cancelled},
				expRemaining: 6,
			},
			{
				name:         "partly filled cancellation without a remaining amount",
				stored:       Detail{OrderID: "3", Status: PartiallyFilled, Amount: 10, ExecutedAmount: 4, RemainingAmount: 6},
				update:       Detail{OrderID: "3", Status: PartiallyFilledCancelled},
				expRemaining: 6,
			},
			{
				name:         "partly filled update",
				stored:       Detail{OrderID: "4", Status: PartiallyFilled, Amount: 10, ExecutedAmount: 4, RemainingAmount: 6},
				update:       Detail{OrderID: "4", Status: PartiallyFilled, ExecutedAmount: 7, RemainingAmount: 3},
				expRemaining: 3,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				require.NoError(t, tc.stored.UpdateOrderFromDetail(&tc.update), "UpdateOrderFromDetail must not error")
				assert.Equal(t, tc.expRemaining, tc.stored.RemainingAmount, "RemainingAmount should be correct")
			})
		}
	})

	t.Run("executed amount after an update", func(t *testing.T) {
		t.Parallel()
		lastUpdated := time.Now().Add(-time.Hour)
		for _, tc := range []struct {
			name        string
			stored      Detail
			update      Detail
			expExecuted float64
			// expMoved is whether the update should move the order's LastUpdated, as it does when it changes the order
			expMoved bool
		}{
			{
				name:        "filled update without an executed or remaining amount",
				stored:      Detail{OrderID: "1", AssetType: asset.Futures, Status: PartiallyFilled, Amount: 10, ExecutedAmount: 4, RemainingAmount: 6},
				update:      Detail{OrderID: "1", Status: Filled},
				expExecuted: 10,
				expMoved:    true,
			},
			{
				name:        "filled update with an amount alone",
				stored:      Detail{OrderID: "2", AssetType: asset.Futures, Status: PartiallyFilled, Amount: 10, ExecutedAmount: 4, RemainingAmount: 6},
				update:      Detail{OrderID: "2", Status: Filled, Amount: 12},
				expExecuted: 12,
				expMoved:    true,
			},
			{
				name:        "filled update without amounts for an order stored filled short of its amount",
				stored:      Detail{OrderID: "3", AssetType: asset.Futures, Status: Filled, Amount: 10, ExecutedAmount: 4},
				update:      Detail{OrderID: "3", Status: Filled},
				expExecuted: 10,
				expMoved:    true,
			},
			{
				name:        "filled update without amounts for an order stored filled in full",
				stored:      Detail{OrderID: "4", AssetType: asset.Futures, Status: Filled, Amount: 10, ExecutedAmount: 10},
				update:      Detail{OrderID: "4", Status: Filled},
				expExecuted: 10,
			},
			{
				name:        "filled update without amounts for an order stored with more executed than its amount",
				stored:      Detail{OrderID: "5", AssetType: asset.Futures, Status: Filled, Amount: 10, ExecutedAmount: 12},
				update:      Detail{OrderID: "5", Status: Filled},
				expExecuted: 12,
			},
			{
				name:     "filled update without amounts for an order of a quote amount",
				stored:   Detail{OrderID: "6", AssetType: asset.Futures, Status: New, QuoteAmount: 70},
				update:   Detail{OrderID: "6", Status: Filled},
				expMoved: true,
			},
			{
				name:        "filled update with an executed amount",
				stored:      Detail{OrderID: "7", AssetType: asset.Futures, Status: PartiallyFilled, Amount: 10, ExecutedAmount: 4, RemainingAmount: 6},
				update:      Detail{OrderID: "7", Status: Filled, ExecutedAmount: 7},
				expExecuted: 7,
				expMoved:    true,
			},
			{
				name:     "filled update with a remaining amount",
				stored:   Detail{OrderID: "8", AssetType: asset.Futures, Status: New, Amount: 3840, RemainingAmount: 3840},
				update:   Detail{OrderID: "8", Status: Filled, RemainingAmount: 2724},
				expMoved: true,
			},
			{
				name:        "cancellation without amounts",
				stored:      Detail{OrderID: "9", AssetType: asset.Futures, Status: PartiallyFilled, Amount: 10, ExecutedAmount: 4, RemainingAmount: 6},
				update:      Detail{OrderID: "9", Status: Cancelled},
				expExecuted: 4,
				expMoved:    true,
			},
			{
				name:        "update without a status or amounts",
				stored:      Detail{OrderID: "10", AssetType: asset.Futures, Status: PartiallyFilled, Amount: 10, ExecutedAmount: 4, RemainingAmount: 6},
				update:      Detail{OrderID: "10"},
				expExecuted: 4,
			},
			{
				name:        "update without a status or amounts for an order stored filled short of its amount",
				stored:      Detail{OrderID: "14", AssetType: asset.Futures, Status: Filled, Amount: 10, ExecutedAmount: 4},
				update:      Detail{OrderID: "14"},
				expExecuted: 4,
			},
			{
				name:        "filled update without amounts for an order of a fractional amount",
				stored:      Detail{OrderID: "15", AssetType: asset.Futures, Status: PartiallyFilled, Amount: 0.8, ExecutedAmount: 0.1, RemainingAmount: 0.7},
				update:      Detail{OrderID: "15", Status: Filled},
				expExecuted: 0.8,
				expMoved:    true,
			},
			{
				name:        "filled update without amounts for a futures order counting its contracts as its amount",
				stored:      Detail{OrderID: "17", AssetType: asset.Futures, Status: PartiallyFilled, Amount: 10, ContractAmount: 10, ExecutedAmount: 4, RemainingAmount: 6},
				update:      Detail{OrderID: "17", Status: Filled},
				expExecuted: 10,
				expMoved:    true,
			},
			{
				// OKX's and KuCoin's position histories convert an order's contracts into its amount, and count what executed
				// in contracts
				name:        "filled update without amounts for a futures order whose amount was converted from its contracts",
				stored:      Detail{OrderID: "18", AssetType: asset.Futures, Status: PartiallyFilled, Amount: 100, ContractAmount: 10, ExecutedAmount: 4, RemainingAmount: 6},
				update:      Detail{OrderID: "18", Status: Filled},
				expExecuted: 4,
				expMoved:    true,
			},
			{
				name:        "filled update without amounts for a perpetual swap order",
				stored:      Detail{OrderID: "16", AssetType: asset.PerpetualSwap, Status: PartiallyFilled, Amount: 10, ExecutedAmount: 4, RemainingAmount: 6},
				update:      Detail{OrderID: "16", Status: Filled},
				expExecuted: 10,
				expMoved:    true,
			},
			{
				name:        "filled update without amounts naming a stored order of no asset a futures order",
				stored:      Detail{OrderID: "11", Status: PartiallyFilled, Amount: 10, ExecutedAmount: 4, RemainingAmount: 6},
				update:      Detail{OrderID: "11", AssetType: asset.Futures, Status: Filled},
				expExecuted: 10,
				expMoved:    true,
			},
			{
				// A Huobi market buy's amount is what it spends in the quote currency, while what executed is in the base
				name:        "filled update without amounts for a spot market buy",
				stored:      Detail{OrderID: "12", AssetType: asset.Spot, Type: Market, Side: Buy, Status: PartiallyFilled, Amount: 100, ExecutedAmount: 0.004},
				update:      Detail{OrderID: "12", Status: Filled},
				expExecuted: 0.004,
				expMoved:    true,
			},
			{
				name:        "filled update without amounts for a spot limit order",
				stored:      Detail{OrderID: "13", AssetType: asset.Spot, Type: Limit, Side: Buy, Status: PartiallyFilled, Amount: 10, ExecutedAmount: 4, RemainingAmount: 6},
				update:      Detail{OrderID: "13", Status: Filled},
				expExecuted: 4,
				expMoved:    true,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				tc.stored.LastUpdated = lastUpdated
				require.NoError(t, tc.stored.UpdateOrderFromDetail(&tc.update), "UpdateOrderFromDetail must not error")
				assert.Equal(t, tc.expExecuted, tc.stored.ExecutedAmount, "ExecutedAmount should be correct")
				assert.Equal(t, tc.expMoved, tc.stored.LastUpdated.After(lastUpdated), "LastUpdated should move only when the update changes the order")
			})
		}
	})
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

	t.Run("quote-sized orders follow their status", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name   string
			detail Detail
			active bool
		}{
			{"open", Detail{QuoteAmount: 100, Status: Open}, true},
			{"partially filled with a base fill", Detail{QuoteAmount: 100, ExecutedAmount: 0.002, Status: PartiallyFilled}, true},
			{"partially filled with a base fill above the quote amount", Detail{QuoteAmount: 100, ExecutedAmount: 160, Status: PartiallyFilled}, true},
			{"partially filled with the quote amount spent", Detail{QuoteAmount: 40, ExecutedAmount: 0.0005, AverageExecutedPrice: 80000, Cost: 40, Status: PartiallyFilled}, true},
			{"filled", Detail{QuoteAmount: 100, ExecutedAmount: 0.002, Status: Filled}, false},
			{"unknown status", Detail{QuoteAmount: 100, Status: UnknownStatus}, false},
			{"base amount set keeps the amount rule", Detail{Amount: 1, QuoteAmount: 100, ExecutedAmount: 1, Status: Active}, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				assert.Equal(t, tc.active, tc.detail.IsActive(), "IsActive should follow the quote-sized rule")
			})
		}
		for active, statuses := range map[bool][]Status{
			true:  {New, Open, Pending, Active, PartiallyFilled, PendingCancel, AutoDeleverage, Hidden},
			false: {PartiallyCancelled, PartiallyFilledCancelled, Filled, Cancelled, Cancelling, InsufficientBalance, MarketUnavailable, Rejected, Expired, Liquidated, STP, AnyStatus, UnknownStatus, Closed},
		} {
			for _, s := range statuses {
				for _, quoteAmount := range []float64{0.5, 1, 100} {
					for _, executed := range []float64{0, 2} {
						t.Run(fmt.Sprintf("%s for %v in the quote currency with %v executed", s, quoteAmount, executed), func(t *testing.T) {
							t.Parallel()
							d := Detail{QuoteAmount: quoteAmount, ExecutedAmount: executed, Status: s}
							assert.Equal(t, active, d.IsActive(), "IsActive should follow the order's status")
						})
					}
				}
			}
		}
	})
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

	t.Run("quote-sized orders follow their status", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name     string
			detail   Detail
			inactive bool
		}{
			{"open", Detail{QuoteAmount: 100, Status: Open}, false},
			{"partially filled with a base fill", Detail{QuoteAmount: 100, ExecutedAmount: 0.002, Status: PartiallyFilled}, false},
			{"partially filled with a base fill above the quote amount", Detail{QuoteAmount: 100, ExecutedAmount: 160, Status: PartiallyFilled}, false},
			{"partially filled with the quote amount spent", Detail{QuoteAmount: 40, ExecutedAmount: 0.0005, AverageExecutedPrice: 80000, Cost: 40, Status: PartiallyFilled}, false},
			{"filled", Detail{QuoteAmount: 100, ExecutedAmount: 0.002, Status: Filled}, true},
			{"unknown status", Detail{QuoteAmount: 100, Status: UnknownStatus}, true},
			{"base amount set keeps the amount rule", Detail{Amount: 1, QuoteAmount: 100, ExecutedAmount: 1, Status: Active}, true},
			{"base amount set with an unknown status", Detail{Amount: 1, QuoteAmount: 100, Status: UnknownStatus}, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				assert.Equal(t, tc.inactive, tc.detail.IsInactive(), "IsInactive should follow the quote-sized rule")
			})
		}
		for inactive, statuses := range map[bool][]Status{
			true:  {PartiallyCancelled, PartiallyFilledCancelled, Filled, Cancelled, Cancelling, InsufficientBalance, MarketUnavailable, Rejected, Expired, Liquidated, STP, AnyStatus, UnknownStatus, Closed},
			false: {New, Open, Pending, Active, PartiallyFilled, PendingCancel, AutoDeleverage, Hidden},
		} {
			for _, s := range statuses {
				for _, quoteAmount := range []float64{0.5, 1, 100} {
					for _, executed := range []float64{0, 2} {
						t.Run(fmt.Sprintf("%s for %v in the quote currency with %v executed", s, quoteAmount, executed), func(t *testing.T) {
							t.Parallel()
							d := Detail{QuoteAmount: quoteAmount, ExecutedAmount: executed, Status: s}
							assert.Equal(t, inactive, d.IsInactive(), "IsInactive should follow the order's status")
						})
					}
				}
			}
		}
	})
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
		{
			Exchange: "Binance",
			Trades:   []TradeHistory{},
		},
	}
	spareCapacity := Detail{Trades: make([]TradeHistory, 0, 1)}
	copied := spareCapacity.Copy()
	copied.Trades = append(copied.Trades, TradeHistory{TID: "copied"})
	assert.Empty(t, spareCapacity.Trades[:1][0].TID, "Copy should not share an empty trade list's spare capacity")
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
