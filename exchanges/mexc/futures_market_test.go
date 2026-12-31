package mexc

import (
	"context"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/types"
)

// futuresWindow returns six hours of futures market history from midnight UTC. Under the mock it is the recorded
// window, as responses are matched on the times sent. Live it is yesterday's, as MEXC stops serving five minute
// candles and funding rates once they are old
func futuresWindow() (start, end time.Time) {
	start = time.Unix(1792800000, 0)
	if !mockTests {
		start = time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -1)
	}
	return start, start.Add(6 * time.Hour)
}

// assertLiveFuturesPage checks a live page of the first page asked for agrees with its request and its own totals
func assertLiveFuturesPage[T any](t *testing.T, page *FuturesPageResponse[T], pageSize uint64) {
	t.Helper()
	require.NotNil(t, page, "the page must be returned")
	assert.EqualValues(t, 1, page.CurrentPage, "the first page should be returned")
	assert.Equal(t, pageSize, page.PageSize, "the page size asked for should be echoed")
	assert.LessOrEqual(t, uint64(len(page.ResultList)), pageSize, "the page should hold no more records than its size")
	assert.LessOrEqual(t, uint64(len(page.ResultList)), page.TotalCount, "the page should hold no more records than the total")
	if page.TotalCount > 0 {
		assert.Equal(t, (page.TotalCount+pageSize-1)/pageSize, page.TotalPage, "the page count should cover the total in pages of the size asked for")
	}
}

func TestSetFuturesPage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		page      *FuturesPageRequest
		sizeLimit uint64
		exp       string
		err       error
	}{
		{name: "no page asks for the first", sizeLimit: futuresDefaultPageSizeLimit, exp: "page_num=1"},
		{name: "page 0 asks for the first", page: &FuturesPageRequest{}, sizeLimit: futuresDefaultPageSizeLimit, exp: "page_num=1"},
		{name: "a page size of 1 is sent", page: &FuturesPageRequest{PageNumber: 3, PageSize: 1}, sizeLimit: futuresDefaultPageSizeLimit, exp: "page_num=3&page_size=1"},
		{name: "a page size at the cap is sent", page: &FuturesPageRequest{PageNumber: 2, PageSize: futuresDefaultPageSizeLimit}, sizeLimit: futuresDefaultPageSizeLimit, exp: "page_num=2&page_size=100"},
		{name: "a page size over the cap is refused", page: &FuturesPageRequest{PageSize: futuresDefaultPageSizeLimit + 1}, sizeLimit: futuresDefaultPageSizeLimit, err: errInvalidLimit},
		{name: "a page size above 2^63 is refused", page: &FuturesPageRequest{PageSize: math.MaxUint64}, sizeLimit: futuresDealsPageSizeLimit, err: errInvalidLimit},
		{name: "a page number above 2^63 is sent exactly", page: &FuturesPageRequest{PageNumber: math.MaxUint64}, sizeLimit: futuresDefaultPageSizeLimit, exp: "page_num=18446744073709551615"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params := url.Values{}
			require.ErrorIs(t, setFuturesPage(params, tc.page, tc.sizeLimit), tc.err, "setFuturesPage must return the expected error")
			assert.Equal(t, tc.exp, params.Encode(), "setFuturesPage should set only the page asked for")
		})
	}
}

func TestFuturesPageFrom(t *testing.T) {
	t.Parallel()
	for row, exp := range map[uint64]*FuturesPageRequest{
		0:   {PageNumber: 1, PageSize: 100},
		50:  {PageNumber: 1, PageSize: 100}, // Page 2 of 50 ends at the same row
		80:  {PageNumber: 2, PageSize: 80},
		140: {PageNumber: 3, PageSize: 70},
		190: {PageNumber: 3, PageSize: 95},
		980: {PageNumber: 11, PageSize: 98},
	} {
		t.Run("row "+strconv.FormatUint(row, 10), func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, exp, futuresPageFrom(row), "futuresPageFrom should return the page that ends furthest from the row")
		})
	}
	for row := range uint64(20000) {
		page := futuresPageFrom(row)
		require.LessOrEqualf(t, page.PageSize, uint64(futuresDefaultPageSizeLimit), "the page from row %d must hold at most as many rows as MEXC allows", row)
		require.LessOrEqualf(t, (page.PageNumber-1)*page.PageSize, row, "the page from row %d must not start past it", row)
		require.Greaterf(t, page.PageNumber*page.PageSize, row+futuresOpenOrdersOverlap, "the page from row %d must end past the page before", row)
	}
}

func TestGetFuturesServerTime(t *testing.T) {
	t.Parallel()
	testFuturesRequest(t, "sent unsigned", &futuresRoute{method: http.MethodGet, path: "contract/ping", data: "1792843031176"}, func(ctx context.Context, ex *Exchange) error {
		_, err := ex.GetFuturesServerTime(ctx)
		return err
	})

	start := time.Now()
	result, err := e.GetFuturesServerTime(t.Context())
	require.NoError(t, err, "GetFuturesServerTime must not error")
	if mockTests {
		assert.Equal(t, time.UnixMilli(1792843031176), result, "GetFuturesServerTime should decode the venue's time")
	} else {
		assert.WithinRange(t, result, start.Add(-10*time.Second), time.Now().Add(10*time.Second), "the venue's time should be within 10 seconds of the local clock")
	}
}

// assertLiveFuturesContract checks the values any live contract carries
func assertLiveFuturesContract(t *testing.T, c *FuturesContractResponse) {
	t.Helper()
	require.NotNil(t, c, "each contract must be returned")
	assert.NotEmpty(t, c.Symbol, "each contract should name its symbol")
	assert.Positivef(t, c.ContractSize, "contract %s should carry its size", c.Symbol)
	assert.Positivef(t, c.PriceUnit, "contract %s should carry its price step", c.Symbol)
	assert.LessOrEqualf(t, c.MinVolume, c.MaxVolume, "contract %s's least order volume should not pass its most", c.Symbol)
	assert.LessOrEqualf(t, c.MinLeverage, c.MaxLeverage, "contract %s's least leverage should not pass its most", c.Symbol)
}

func TestGetFuturesContracts(t *testing.T) {
	t.Parallel()
	testReplyNames(t, `[{"futureType":1},{"futureType":2}]`, []FuturesContractResponse{{FutureType: FuturesTypePerpetual}, {FutureType: FuturesTypeDelivery}})
	result, err := e.GetFuturesContracts(t.Context(), futuresTradablePair)
	require.NoError(t, err, "GetFuturesContracts must not error")
	if mockTests {
		exp := []*FuturesContractResponse{futuresBTCUSDTContract()}
		assert.Equal(t, exp, result, "GetFuturesContracts should decode every field")
	} else {
		require.Len(t, result, 1, "a single contract must be returned for a symbol")
		assertLiveFuturesContract(t, result[0])
		assert.Equal(t, futuresTradablePair.String(), result[0].Symbol, "the contract asked for should be returned")
		assert.Equal(t, currency.BTC, result[0].BaseCoin, "BTC_USDT should be based in BTC")
		assert.Equal(t, currency.USDT, result[0].QuoteCoin, "BTC_USDT should be quoted in USDT")
		assert.Equal(t, currency.USDT, result[0].SettleCoin, "BTC_USDT should be settled in USDT")
		assert.False(t, result[0].IsInverse(), "BTC_USDT should be a linear contract")
	}

	all, err := e.GetFuturesContracts(t.Context(), currency.EMPTYPAIR)
	require.NoError(t, err, "GetFuturesContracts must not error")
	if mockTests {
		assert.Equal(t, futuresRecordedContracts(), all, "every recorded contract should be decoded, each as it is alone")
	} else {
		symbols := make(common.Seen[string], len(all))
		for _, c := range all {
			assertLiveFuturesContract(t, c)
			assert.Falsef(t, symbols.CheckAndRecord(c.Symbol), "contract %s should be listed once", c.Symbol)
		}
		assert.True(t, symbols[futuresTradablePair.String()], "every contract should include BTC_USDT")
	}

	for _, tc := range []struct {
		name  string
		reply string
		exp   *FuturesContractResponse
	}{
		{
			name:  "riskLongShortSwitch sent as 1",
			reply: `{"symbol":"BTC_USDT","riskLongShortSwitch":1,"appraisal":0,"showAppraisalCountdown":0,"automaticDelivery":0}`,
			exp:   &FuturesContractResponse{Symbol: "BTC_USDT", RiskLongShortSwitch: true},
		},
		{
			name:  "appraisal sent as 1",
			reply: `{"symbol":"BTC_USDT","riskLongShortSwitch":0,"appraisal":1,"showAppraisalCountdown":0,"automaticDelivery":0}`,
			exp:   &FuturesContractResponse{Symbol: "BTC_USDT", Appraisal: true},
		},
		{
			name:  "showAppraisalCountdown sent as 1",
			reply: `{"symbol":"BTC_USDT","riskLongShortSwitch":0,"appraisal":0,"showAppraisalCountdown":1,"automaticDelivery":0}`,
			exp:   &FuturesContractResponse{Symbol: "BTC_USDT", ShowAppraisalCountdown: true},
		},
		{
			name:  "automaticDelivery sent as 1",
			reply: `{"symbol":"BTC_USDT","riskLongShortSwitch":0,"appraisal":0,"showAppraisalCountdown":0,"automaticDelivery":1}`,
			exp:   &FuturesContractResponse{Symbol: "BTC_USDT", AutomaticDelivery: true},
		},
		{name: "isNew sent true", reply: `{"symbol":"BTC_USDT","isNew":true}`, exp: &FuturesContractResponse{Symbol: "BTC_USDT", IsNew: true}},
		{name: "isHot sent true", reply: `{"symbol":"BTC_USDT","isHot":true}`, exp: &FuturesContractResponse{Symbol: "BTC_USDT", IsHot: true}},
		{name: "isHidden sent true", reply: `{"symbol":"BTC_USDT","isHidden":true}`, exp: &FuturesContractResponse{Symbol: "BTC_USDT", IsHidden: true}},
		{name: "apiAllowed sent true", reply: `{"symbol":"BTC_USDT","apiAllowed":true}`, exp: &FuturesContractResponse{Symbol: "BTC_USDT", APIAllowed: true}},
		{name: "showBeforeOpen sent true", reply: `{"symbol":"BTC_USDT","showBeforeOpen":true}`, exp: &FuturesContractResponse{Symbol: "BTC_USDT", ShowBeforeOpen: true}},
		{name: "isMaxLeverage sent true", reply: `{"symbol":"BTC_USDT","isMaxLeverage":true}`, exp: &FuturesContractResponse{Symbol: "BTC_USDT", IsMaxLeverage: true}},
		{name: "isZeroFeeRate sent true", reply: `{"symbol":"BTC_USDT","isZeroFeeRate":true}`, exp: &FuturesContractResponse{Symbol: "BTC_USDT", IsZeroFeeRate: true}},
		{name: "isZeroFeeSymbol sent true", reply: `{"symbol":"BTC_USDT","isZeroFeeSymbol":true}`, exp: &FuturesContractResponse{Symbol: "BTC_USDT", IsZeroFeeSymbol: true}},
		{name: "stopOnlyFair sent true", reply: `{"symbol":"BTC_USDT","stopOnlyFair":true}`, exp: &FuturesContractResponse{Symbol: "BTC_USDT", StopOnlyFair: true}},
		{name: "preMarket sent true", reply: `{"symbol":"BTC_USDT","preMarket":true}`, exp: &FuturesContractResponse{Symbol: "BTC_USDT", PreMarket: true}},
		{
			name:  "tempMaxLeverageLimited sent true",
			reply: `{"symbol":"BTC_USDT","tempMaxLeverageLimited":true}`,
			exp:   &FuturesContractResponse{Symbol: "BTC_USDT", TemporaryMaxLeverageLimited: true},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
				method: http.MethodGet,
				path:   "contract/detail/country",
				query:  "symbol=BTC_USDT",
				data:   tc.reply,
			}), liveUnavailable)
			result, err := ex.GetFuturesContracts(t.Context(), futuresTradablePair)
			require.NoError(t, err, "GetFuturesContracts must not error")
			assert.Equal(t, []*FuturesContractResponse{tc.exp}, result, "GetFuturesContracts should set only the flag the reply sets")
		})
	}

	// Contracts' fields as the venue listed them, in part
	for _, tc := range []struct {
		name  string
		pair  currency.Pair
		reply string
		exp   *FuturesContractResponse
	}{
		{
			name:  "a hot contract which is not new",
			pair:  currency.NewPairWithDelimiter("NVIDIA", "USDT", currency.UnderscoreDelimiter),
			reply: `{"symbol":"NVIDIA_USDT","isNew":false,"isHot":true,"isHidden":false}`,
			exp:   &FuturesContractResponse{Symbol: "NVIDIA_USDT", IsHot: true},
		},
		{
			name:  "a contract whose margin rates rise by different steps",
			pair:  currency.NewPairWithDelimiter("ONDO", "USDT", currency.UnderscoreDelimiter),
			reply: `{"symbol":"ONDO_USDT","maintenanceMarginRate":0.004,"initialMarginRate":0.005,"riskIncrMmr":0.056,"riskIncrImr":0.095}`,
			exp:   &FuturesContractResponse{Symbol: "ONDO_USDT", MaintenanceMarginRate: 0.004, InitialMarginRate: 0.005, RiskIncrementMaintenanceMarginRate: 0.056, RiskIncrementInitialMarginRate: 0.095},
		},
		{
			name:  "a stock contract trading under pair type 2",
			pair:  currency.NewPairWithDelimiter("GOOGLSTOCK", "USDT", currency.UnderscoreDelimiter),
			reply: `{"symbol":"GOOGLSTOCK_USDT","state":0,"apiAllowed":true,"type":2,"typeLabel":2}`,
			exp:   &FuturesContractResponse{Symbol: "GOOGLSTOCK_USDT", APIAllowed: true, PairType: 2, TypeLabel: 2},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
				method: http.MethodGet,
				path:   "contract/detail/country",
				query:  "symbol=" + tc.pair.String(),
				data:   tc.reply,
			}), liveUnavailable)
			result, err := ex.GetFuturesContracts(t.Context(), tc.pair)
			require.NoError(t, err, "GetFuturesContracts must not error")
			assert.Equal(t, []*FuturesContractResponse{tc.exp}, result, "GetFuturesContracts should return the contract with each field read into its own")
		})
	}

	t.Run("each field sent with a value of its own", func(t *testing.T) {
		t.Parallel()
		// Each field given a value no other field of its kind holds; the flags are sent alone above
		const reply = `{
			"symbol": "BTC_USDT", "displayName": "display name", "displayNameEn": "English display name", "positionOpenType": 1,
			"baseCoin": "BTC", "quoteCoin": "USDT", "baseCoinName": "base coin name", "quoteCoinName": "quote coin name",
			"futureType": 2, "settleCoin": "USDC", "contractSize": 0.0001, "minLeverage": 7, "maxLeverage": 200,
			"countryConfigContractMaxLeverage": 150, "priceScale": 8, "volScale": 9, "amountScale": 11, "priceUnit": 0.1,
			"volUnit": 13, "minVol": 14, "maxVol": 1000000, "bidLimitPriceRate": 0.11, "askLimitPriceRate": 0.12,
			"takerFeeRate": 0.0004, "makerFeeRate": 0.0002, "maintenanceMarginRate": 0.004, "initialMarginRate": 0.005,
			"riskBaseVol": 32000000, "riskIncrVol": 16000000, "riskIncrMmr": 0.056, "riskIncrImr": 0.095, "riskLevelLimit": 12,
			"priceCoefficientVariation": 0.02, "indexOrigin": ["BINANCE", "OKX"], "state": 3,
			"conceptPlate": ["mc-trade-zone-pow"], "conceptPlateId": [12, -1], "riskLimitType": "risk limit type",
			"maxNumOrders": [200, 50], "marketOrderMaxLevel": 20, "marketOrderPriceLimitRate1": 0.2,
			"marketOrderPriceLimitRate2": 0.006, "triggerProtect": 0.15, "depthStepList": ["0.5", "5"], "limitMaxVol": 500000,
			"threshold": 30, "baseCoinIconUrl": "base coin icon URL", "id": 10, "vid": "settlement coin ID",
			"baseCoinId": "base coin ID", "createTime": 1609459200000, "openingTime": 1609462800000, "openingCountdownOption": 4,
			"riskLimitMode": "risk limit mode", "liquidationFeeRate": 0.0007, "feeRateMode": "fee rate mode", "type": 5,
			"typeLabel": 6, "fn": "full name", "feeRateType": "fee rate type", "tagIdList": [21, 22, 23],
			"deliveryTime": 1640995200000, "regularMaxLeverage": 100, "tempMaxLeverage": 50,
			"tempMaxLeverageReason": "temporary maximum leverage reason"
		}`
		ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
			method: http.MethodGet,
			path:   "contract/detail/country",
			query:  "symbol=BTC_USDT",
			data:   reply,
		}), liveUnavailable)
		result, err := ex.GetFuturesContracts(t.Context(), futuresTradablePair)
		require.NoError(t, err, "GetFuturesContracts must not error")
		exp := []*FuturesContractResponse{{
			Symbol: "BTC_USDT", DisplayName: "display name", DisplayNameEnglish: "English display name", PositionOpenType: 1,
			BaseCoin: currency.BTC, QuoteCoin: currency.USDT, BaseCoinName: "base coin name", QuoteCoinName: "quote coin name",
			FutureType: 2, SettleCoin: currency.USDC, ContractSize: 0.0001, MinLeverage: 7, MaxLeverage: 200,
			CountryConfigContractMaxLeverage: 150, PriceScale: 8, VolumeScale: 9, AmountScale: 11, PriceUnit: 0.1,
			VolumeUnit: 13, MinVolume: 14, MaxVolume: 1000000, BidLimitPriceRate: 0.11, AskLimitPriceRate: 0.12,
			TakerFeeRate: 0.0004, MakerFeeRate: 0.0002, MaintenanceMarginRate: 0.004, InitialMarginRate: 0.005,
			RiskBaseVolume: 32000000, RiskIncrementVolume: 16000000, RiskIncrementMaintenanceMarginRate: 0.056,
			RiskIncrementInitialMarginRate: 0.095, RiskLevelLimit: 12, PriceCoefficientVariation: 0.02,
			IndexOrigin: []string{"BINANCE", "OKX"}, State: 3, ConceptPlate: []string{"mc-trade-zone-pow"},
			ConceptPlateID: []int64{12, -1}, RiskLimitType: "risk limit type", MaxNumberOfOrders: []uint64{200, 50},
			MarketOrderMaxLevel: 20, MarketOrderPriceLimitRate1: 0.2, MarketOrderPriceLimitRate2: 0.006, TriggerProtect: 0.15,
			DepthStepList: []types.Number{0.5, 5}, LimitMaxVolume: 500000, Threshold: 30, BaseCoinIconURL: "base coin icon URL",
			ID: 10, SettleCoinID: "settlement coin ID", BaseCoinID: "base coin ID",
			CreateTime: types.Time(time.UnixMilli(1609459200000)), OpeningTime: types.Time(time.UnixMilli(1609462800000)),
			OpeningCountdownOption: 4, RiskLimitMode: "risk limit mode", LiquidationFeeRate: 0.0007, FeeRateMode: "fee rate mode",
			PairType: 5, TypeLabel: 6, FullName: "full name", FeeRateType: "fee rate type", TagIDList: []uint64{21, 22, 23},
			DeliveryTime: types.Time(time.UnixMilli(1640995200000)), RegularMaxLeverage: 100, TemporaryMaxLeverage: 50,
			TemporaryMaxLeverageReason: "temporary maximum leverage reason",
		}}
		assert.Equal(t, exp, result, "GetFuturesContracts should decode each field into its own")
	})

	t.Run("a leverage fee schedule", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
			method: http.MethodGet,
			path:   "contract/detail/country",
			query:  "symbol=BTC_USDT",
			data:   futuresLeverageFeeReply,
		}), liveUnavailable)
		result, err := ex.GetFuturesContracts(t.Context(), futuresTradablePair)
		require.NoError(t, err, "GetFuturesContracts must not error")
		exp := []*FuturesContractResponse{{Symbol: "BTC_USDT", FeeRateMode: "LEVERAGE", LeverageFeeRates: futuresLeverageFeeBands, TieredFeeRates: []FuturesTieredFeeRate{}}}
		assert.Equal(t, exp, result, "GetFuturesContracts should keep every band of the leverage fee schedule beside its mode")
	})

	t.Run("a caller's change stays its own", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, futuresHandler(t, futuresContractsRoute), liveUnavailable)
		for read := 1; read <= 2; read++ {
			contracts, err := ex.GetFuturesContracts(t.Context(), currency.EMPTYPAIR)
			require.NoErrorf(t, err, "GetFuturesContracts must not error on read %d", read)
			require.NotEmptyf(t, contracts, "GetFuturesContracts must return the contracts on read %d", read)
			for _, c := range contracts {
				exp := *c
				*c = FuturesContractResponse{}
				assert.Equalf(t, &exp, ex.heldFuturesContract(exp.Symbol), "the details held of %s should not change after read %d", exp.Symbol, read)
			}
		}
	})

	t.Run("a null entry is dropped", func(t *testing.T) {
		t.Parallel()
		contract := recordedData(t, "/api/v1/contract/detail/country", "symbol=BTC_USDT")
		replay := futuresHandler(t, futuresRoute{
			method: http.MethodGet,
			path:   "contract/detail/country",
			data:   "[null," + contract + ",null]",
		})
		handler, requests := countRequests(func(w http.ResponseWriter, r *http.Request) {
			assert.Empty(t, r.URL.RawQuery, "every contract should be asked for")
			replay(w, r)
		})
		ex := testExchangeFor(t, handler, liveUnavailable)
		exp := futuresBTCUSDTContract()
		result, err := ex.GetFuturesContracts(t.Context(), currency.EMPTYPAIR)
		require.NoError(t, err, "GetFuturesContracts must not error")
		assert.Equal(t, []*FuturesContractResponse{exp}, result, "GetFuturesContracts should return the contract without the null entries")

		stored, err := ex.futuresContract(t.Context(), "BTC_USDT")
		require.NoError(t, err, "futuresContract must not error")
		assert.Equal(t, exp, stored, "futuresContract should serve the contract read")
		assert.NoError(t, ex.readFuturesContractsFor(t.Context(), []*FuturesTickerResponse{{Symbol: "BTC_USDT"}}), "readFuturesContractsFor should not error")
		assert.EqualValues(t, 1, requests.Load(), "the store should serve the contract without another request")
		ex.futuresContractsMu.RLock()
		defer ex.futuresContractsMu.RUnlock()
		assert.Equal(t, map[string]*FuturesContractResponse{"BTC_USDT": exp}, ex.futuresContracts, "the store should hold the contract alone")
	})
}

// futuresBTCUSDTContract returns the BTC_USDT contract the recorded replies hold
func futuresBTCUSDTContract() *FuturesContractResponse {
	return &FuturesContractResponse{
		Symbol:                           "BTC_USDT",
		DisplayName:                      "BTC_USDT永续",
		DisplayNameEnglish:               "BTC_USDT PERPETUAL",
		PositionOpenType:                 3,
		BaseCoin:                         currency.BTC,
		QuoteCoin:                        currency.USDT,
		BaseCoinName:                     "BTC",
		QuoteCoinName:                    "USDT",
		FutureType:                       1,
		SettleCoin:                       currency.USDT,
		ContractSize:                     0.0001,
		MinLeverage:                      1,
		MaxLeverage:                      500,
		CountryConfigContractMaxLeverage: 200,
		PriceScale:                       1,
		AmountScale:                      4,
		PriceUnit:                        0.1,
		VolumeUnit:                       1,
		MinVolume:                        1,
		MaxVolume:                        400000,
		BidLimitPriceRate:                0.1,
		AskLimitPriceRate:                0.1,
		TakerFeeRate:                     0.0002,
		MaintenanceMarginRate:            0.001,
		InitialMarginRate:                0.002,
		RiskBaseVolume:                   19000000,
		RiskLevelLimit:                   1,
		PriceCoefficientVariation:        0.004,
		IndexOrigin:                      []string{"BITGET", "BYBIT", "BINANCE", "HTX", "UPBIT", "OKX", "MEXC", "KUCOIN"},
		ConceptPlate:                     []string{"mc-trade-zone-mainly", "mc-trade-zone-layer2", "mc-trade-zone-pow"},
		ConceptPlateID:                   []int64{50, 5, 12},
		RiskLimitType:                    "BY_VOLUME",
		MaxNumberOfOrders:                []uint64{200, 50},
		MarketOrderMaxLevel:              20,
		MarketOrderPriceLimitRate1:       0.1,
		MarketOrderPriceLimitRate2:       0.005,
		TriggerProtect:                   0.1,
		APIAllowed:                       true,
		DepthStepList:                    []types.Number{0.1, 1, 10, 100},
		LimitMaxVolume:                   2500000,
		BaseCoinIconURL:                  "https://public.mocortech.com/coin/F20250612182226438Ba037qttKoGcrm.png",
		ID:                               10,
		SettleCoinID:                     "128f589271cb4951b03e71e6323eb7be",
		BaseCoinID:                       "febc9973be4d4d53bb374476239eb219",
		CreateTime:                       types.Time(time.Unix(1591242684, 0)),
		OpeningCountdownOption:           1,
		ShowBeforeOpen:                   true,
		IsMaxLeverage:                    true,
		RiskLimitMode:                    "CUSTOM",
		RiskLimitCustom: []FuturesRiskLimitTier{
			{Level: 1, MaxVolume: 120000, MaintenanceMarginRate: 0.001, InitialMarginRate: 0.002, MaxLeverage: 500},
			{Level: 2, MaxVolume: 310000, MaintenanceMarginRate: 0.004, InitialMarginRate: 0.005, MaxLeverage: 200},
			{Level: 3, MaxVolume: 480000, MaintenanceMarginRate: 0.005, InitialMarginRate: 0.01, MaxLeverage: 100},
			{Level: 4, MaxVolume: 2800000, MaintenanceMarginRate: 0.01, InitialMarginRate: 0.02, MaxLeverage: 50},
			{Level: 5, MaxVolume: 17500000, MaintenanceMarginRate: 0.02, InitialMarginRate: 0.05, MaxLeverage: 20},
		},
		LiquidationFeeRate: 0.0004,
		FeeRateMode:        "NORMAL",
		LeverageFeeRates:   []FuturesLeverageFeeRate{},
		TieredFeeRates:     []FuturesTieredFeeRate{},
		PairType:           1,
		FullName:           "BTC_USDT永续",
		FeeRateType:        "BASE",
		TagIDList:          []uint64{5, 8},
		RegularMaxLeverage: 200,
	}
}

// futuresBTCUSDContract returns the BTC_USD contract the recorded replies hold
func futuresBTCUSDContract() *FuturesContractResponse {
	return &FuturesContractResponse{
		Symbol:                             "BTC_USD",
		DisplayName:                        "BTC_USD永续",
		DisplayNameEnglish:                 "BTC_USD PERPETUAL",
		PositionOpenType:                   3,
		BaseCoin:                           currency.BTC,
		QuoteCoin:                          currency.USD,
		BaseCoinName:                       "BTC",
		QuoteCoinName:                      "USD",
		FutureType:                         1,
		SettleCoin:                         currency.BTC,
		ContractSize:                       100,
		MinLeverage:                        1,
		MaxLeverage:                        125,
		PriceScale:                         1,
		AmountScale:                        8,
		PriceUnit:                          0.1,
		VolumeUnit:                         1,
		MinVolume:                          1,
		MaxVolume:                          2800,
		BidLimitPriceRate:                  0.1,
		AskLimitPriceRate:                  0.1,
		TakerFeeRate:                       0.0002,
		MaintenanceMarginRate:              0.004,
		InitialMarginRate:                  0.008,
		RiskBaseVolume:                     2800,
		RiskIncrementVolume:                2800,
		RiskIncrementMaintenanceMarginRate: 0.004,
		RiskIncrementInitialMarginRate:     0.004,
		RiskLevelLimit:                     1,
		PriceCoefficientVariation:          0.004,
		IndexOrigin:                        []string{"BITSTAMP", "COINBASE", "KRAKEN"},
		ConceptPlate:                       []string{"mc-trade-zone-pow", "mc-trade-zone-mainly"},
		ConceptPlateID:                     []int64{12, 50},
		RiskLimitType:                      "BY_VOLUME",
		MaxNumberOfOrders:                  []uint64{200, 50},
		MarketOrderMaxLevel:                20,
		MarketOrderPriceLimitRate1:         0.1,
		MarketOrderPriceLimitRate2:         0.005,
		TriggerProtect:                     0.1,
		APIAllowed:                         true,
		DepthStepList:                      []types.Number{0.1, 1, 10, 100},
		LimitMaxVolume:                     2800,
		BaseCoinIconURL:                    "https://public.mocortech.com/coin/F20250612182226438Ba037qttKoGcrm.png",
		ID:                                 77,
		SettleCoinID:                       "febc9973be4d4d53bb374476239eb219",
		BaseCoinID:                         "febc9973be4d4d53bb374476239eb219",
		CreateTime:                         types.Time(time.UnixMilli(1608718223000)),
		OpeningCountdownOption:             1,
		ShowBeforeOpen:                     true,
		RiskLimitMode:                      "INCREASE",
		LiquidationFeeRate:                 0.0004,
		FeeRateMode:                        "NORMAL",
		LeverageFeeRates:                   []FuturesLeverageFeeRate{},
		TieredFeeRates:                     []FuturesTieredFeeRate{},
		PairType:                           1,
		FullName:                           "BTC_USD永续",
		FeeRateType:                        "BASE",
		TagIDList:                          []uint64{8},
		RegularMaxLeverage:                 125,
	}
}

// futuresRecordedContracts returns every contract the recorded catalogue holds, in its order
func futuresRecordedContracts() []*FuturesContractResponse {
	return []*FuturesContractResponse{
		futuresBTCUSDTContract(),
		{
			Symbol:                           "ETH_USDT",
			DisplayName:                      "ETH_USDT永续",
			DisplayNameEnglish:               "ETH_USDT PERPETUAL",
			PositionOpenType:                 3,
			BaseCoin:                         currency.ETH,
			QuoteCoin:                        currency.USDT,
			BaseCoinName:                     "ETH",
			QuoteCoinName:                    "USDT",
			FutureType:                       1,
			SettleCoin:                       currency.USDT,
			ContractSize:                     0.01,
			MinLeverage:                      1,
			MaxLeverage:                      500,
			CountryConfigContractMaxLeverage: 200,
			PriceScale:                       2,
			AmountScale:                      4,
			PriceUnit:                        0.01,
			VolumeUnit:                       1,
			MinVolume:                        1,
			MaxVolume:                        70000,
			BidLimitPriceRate:                0.2,
			AskLimitPriceRate:                0.2,
			TakerFeeRate:                     0.0004,
			MakerFeeRate:                     0.0001,
			MaintenanceMarginRate:            0.001,
			InitialMarginRate:                0.002,
			RiskBaseVolume:                   4800000,
			RiskLevelLimit:                   1,
			PriceCoefficientVariation:        0.004,
			IndexOrigin:                      []string{"BITGET", "BYBIT", "BINANCE", "HTX", "UPBIT", "OKX", "MEXC", "KUCOIN"},
			ConceptPlate:                     []string{"mc-trade-zone-mainly", "mc-trade-zone-layer2", "mc-trade-zone-0fees"},
			ConceptPlateID:                   []int64{50, 5, 45},
			RiskLimitType:                    "BY_VOLUME",
			MaxNumberOfOrders:                []uint64{200, 50},
			MarketOrderMaxLevel:              20,
			MarketOrderPriceLimitRate1:       0.2,
			MarketOrderPriceLimitRate2:       0.005,
			TriggerProtect:                   0.1,
			APIAllowed:                       true,
			DepthStepList:                    []types.Number{0.01, 0.1, 1, 10},
			LimitMaxVolume:                   200000,
			BaseCoinIconURL:                  "https://public.mocortech.com/coin/F20260804122808443J4xIQYfgHkrjvT.png",
			ID:                               11,
			SettleCoinID:                     "128f589271cb4951b03e71e6323eb7be",
			BaseCoinID:                       "93c38b0169214f8689763ce9a63a73ff",
			CreateTime:                       types.Time(time.UnixMilli(1591243107000)),
			OpeningCountdownOption:           1,
			ShowBeforeOpen:                   true,
			IsMaxLeverage:                    true,
			RiskLimitMode:                    "CUSTOM",
			RiskLimitCustom: []FuturesRiskLimitTier{
				{Level: 1, MaxVolume: 37000, MaintenanceMarginRate: 0.001, InitialMarginRate: 0.002, MaxLeverage: 500},
				{Level: 2, MaxVolume: 107000, MaintenanceMarginRate: 0.004, InitialMarginRate: 0.005, MaxLeverage: 200},
				{Level: 3, MaxVolume: 150000, MaintenanceMarginRate: 0.005, InitialMarginRate: 0.01, MaxLeverage: 100},
				{Level: 4, MaxVolume: 860000, MaintenanceMarginRate: 0.01, InitialMarginRate: 0.02, MaxLeverage: 50},
				{Level: 5, MaxVolume: 3400000, MaintenanceMarginRate: 0.02, InitialMarginRate: 0.05, MaxLeverage: 20},
			},
			LiquidationFeeRate: 0.0001,
			FeeRateMode:        "NORMAL",
			LeverageFeeRates:   []FuturesLeverageFeeRate{},
			TieredFeeRates:     []FuturesTieredFeeRate{},
			PairType:           1,
			FullName:           "ETH_USDT永续",
			FeeRateType:        "BASE",
			TagIDList:          []uint64{5, 8},
			RegularMaxLeverage: 200,
		},
		futuresBTCUSDContract(),
		{
			Symbol:                             "HOOKED_USDT",
			DisplayName:                        "HOOKED_USDT永续",
			DisplayNameEnglish:                 "HOOKED_USDT PERPETUAL",
			PositionOpenType:                   3,
			BaseCoin:                           currency.NewCode("HOOKED"),
			QuoteCoin:                          currency.USDT,
			BaseCoinName:                       "HOOKED",
			QuoteCoinName:                      "USDT",
			FutureType:                         1,
			SettleCoin:                         currency.USDT,
			ContractSize:                       10,
			MinLeverage:                        1,
			MaxLeverage:                        20,
			PriceScale:                         6,
			AmountScale:                        4,
			PriceUnit:                          0.000001,
			VolumeUnit:                         1,
			MinVolume:                          1,
			MaxVolume:                          9200,
			BidLimitPriceRate:                  0.2,
			AskLimitPriceRate:                  0.2,
			TakerFeeRate:                       0.0002,
			MaintenanceMarginRate:              0.02,
			InitialMarginRate:                  0.05,
			RiskBaseVolume:                     9200,
			RiskIncrementMaintenanceMarginRate: 0.01,
			RiskIncrementInitialMarginRate:     0.01,
			RiskLevelLimit:                     1,
			PriceCoefficientVariation:          0.05,
			IndexOrigin:                        []string{"LBANK", "MEXC_FUTURE", "MEXC"},
			ConceptPlate:                       []string{"mc-trade-zone-launchpad", "mc-trade-zone-innovation"},
			ConceptPlateID:                     []int64{99, 51},
			RiskLimitType:                      "BY_VOLUME",
			MaxNumberOfOrders:                  []uint64{200, 50},
			MarketOrderMaxLevel:                20,
			MarketOrderPriceLimitRate1:         0.2,
			MarketOrderPriceLimitRate2:         0.005,
			TriggerProtect:                     0.1,
			DepthStepList:                      []types.Number{0.000001, 0.00001},
			LimitMaxVolume:                     9200,
			BaseCoinIconURL:                    "https://public.mocortech.com/coin/F20261003095835300dSOQDkt4iq8iMs.jpeg",
			ID:                                 2455,
			SettleCoinID:                       "128f589271cb4951b03e71e6323eb7be",
			BaseCoinID:                         "aaed23a6c0564d32b30fe6fce838c73c",
			CreateTime:                         types.Time(time.UnixMilli(1791097879000)),
			OpeningTime:                        types.Time(time.UnixMilli(1791098820000)),
			OpeningCountdownOption:             1,
			ShowBeforeOpen:                     true,
			RiskLimitMode:                      "INCREASE",
			LiquidationFeeRate:                 0.0002,
			FeeRateMode:                        "NORMAL",
			LeverageFeeRates:                   []FuturesLeverageFeeRate{},
			TieredFeeRates:                     []FuturesTieredFeeRate{},
			PairType:                           1,
			FullName:                           "HOOKED_USDT永续",
			FeeRateType:                        "BASE",
			TagIDList:                          []uint64{8},
			RegularMaxLeverage:                 20,
		},
	}
}

// futuresLeverageFeeReply is a contract, or its fee details, under a leverage fee schedule of two bands. MEXC's REST
// documentation shows no band, so the second quotes its rates, as the venue's futures protobuf definitions declare them
// strings
const futuresLeverageFeeReply = `{"symbol":"BTC_USDT","feeRateMode":"LEVERAGE","leverageFeeRates":[{"minLeverage":1,` +
	`"maxLeverage":20,"takerFeeRate":0.0004,"makerFeeRate":0.0001},{"minLeverage":21,"maxLeverage":500,` +
	`"takerFeeRate":"0.0006","makerFeeRate":"0.0002"}],"tieredFeeRates":[]}`

var futuresLeverageFeeBands = []FuturesLeverageFeeRate{
	{MinLeverage: 1, MaxLeverage: 20, TakerFeeRate: 0.0004, MakerFeeRate: 0.0001},
	{MinLeverage: 21, MaxLeverage: 500, TakerFeeRate: 0.0006, MakerFeeRate: 0.0002},
}

func TestStoreFuturesContracts(t *testing.T) {
	t.Parallel()
	linear, inverse := wrapperLinearContract(), wrapperInverseContract()
	resized := &FuturesContractResponse{Symbol: "BTC_USDT", DisplayNameEnglish: "BTC_USDT PERPETUAL", ContractSize: 0.001}
	paused := &FuturesContractResponse{Symbol: "ETH_USDT", DisplayNameEnglish: "ETH_USDT PERPETUAL", ContractSize: 0.01, State: FuturesContractStatePaused}
	offline := &FuturesContractResponse{Symbol: "LUNA_USDT", DisplayNameEnglish: "LUNA_USDT PERPETUAL", ContractSize: 1, State: FuturesContractStateOffline}
	pausedLinear := wrapperLinearContract()
	pausedLinear.State = FuturesContractStatePaused
	// As many contracts as the venue listed on 21 December 2026
	whole := make([]*FuturesContractResponse, 1155)
	wholeExp := make(map[string]*FuturesContractResponse, len(whole))
	for i := range whole {
		whole[i] = &FuturesContractResponse{Symbol: "C" + strconv.Itoa(i) + "_USDT", ContractSize: 1}
		wholeExp[whole[i].Symbol] = whole[i]
	}
	for _, tc := range []struct {
		name  string
		reads [][]*FuturesContractResponse
		exp   map[string]*FuturesContractResponse
	}{
		{name: "a read as long as the venue's whole list", reads: [][]*FuturesContractResponse{whole}, exp: wholeExp},
		{name: "a first read", reads: [][]*FuturesContractResponse{{linear, inverse}}, exp: map[string]*FuturesContractResponse{"BTC_USDT": linear, "BTC_USD": inverse}},
		{name: "a null entry and one without a symbol", reads: [][]*FuturesContractResponse{{nil, {ContractSize: 1}, linear}}, exp: map[string]*FuturesContractResponse{"BTC_USDT": linear}},
		{name: "a contract taken offline", reads: [][]*FuturesContractResponse{{linear, offline}}, exp: map[string]*FuturesContractResponse{"BTC_USDT": linear, "LUNA_USDT": offline}},
		{name: "reads of one contract each", reads: [][]*FuturesContractResponse{{linear}, {inverse}}, exp: map[string]*FuturesContractResponse{"BTC_USDT": linear, "BTC_USD": inverse}},
		{name: "a later read", reads: [][]*FuturesContractResponse{{linear, inverse}, {resized}}, exp: map[string]*FuturesContractResponse{"BTC_USDT": resized, "BTC_USD": inverse}},
		{name: "a later, longer read", reads: [][]*FuturesContractResponse{{inverse}, {resized, paused}}, exp: map[string]*FuturesContractResponse{"BTC_USDT": resized, "BTC_USD": inverse, "ETH_USDT": paused}},
		{name: "a later read changing only a contract's state", reads: [][]*FuturesContractResponse{{linear}, {pausedLinear}}, exp: map[string]*FuturesContractResponse{"BTC_USDT": pausedLinear}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			for _, read := range tc.reads {
				ex.storeFuturesContracts(read)
			}
			ex.futuresContractsMu.RLock()
			defer ex.futuresContractsMu.RUnlock()
			require.Equal(t, len(tc.exp), len(ex.futuresContracts), "the store must hold each named contract, and those a later read leaves out")
			// One at a time, as the diff of them all can outlast go test's timeout when they differ
			for symbol, exp := range tc.exp {
				if !assert.Equalf(t, exp, ex.futuresContracts[symbol], "the store should hold the latest details of %s", symbol) {
					break
				}
			}
		})
	}
}

func TestHeldFuturesContract(t *testing.T) {
	t.Parallel()
	ex := newUnsentTestExchange(t)
	assert.Nil(t, ex.heldFuturesContract("BTC_USDT"), "nothing should be returned before any details are read")
	ex.storeFuturesContracts([]*FuturesContractResponse{wrapperLinearContract(), wrapperInverseContract()})
	assert.Equal(t, wrapperLinearContract(), ex.heldFuturesContract("BTC_USDT"), "the details held should be returned")
	assert.Nil(t, ex.heldFuturesContract("ETH_USDT"), "nothing should be returned for a contract without details held")

	// Run with -race, this shows a look-up made without the lock
	var wg sync.WaitGroup
	wg.Go(func() { ex.storeFuturesContracts([]*FuturesContractResponse{wrapperLinearContract()}) })
	assert.Equal(t, wrapperLinearContract(), ex.heldFuturesContract("BTC_USDT"), "the details held should be returned while others are stored")
	wg.Wait()
}

// testContractStoredMeanwhile checks that read returns a contract's details when its own request for them, the one with
// query, is refused once another caller's has stored them
func testContractStoredMeanwhile(t *testing.T, query string, read func(ex *Exchange, ctx context.Context, symbol string) (*FuturesContractResponse, error)) {
	t.Helper()
	t.Run("refused once another caller's read has stored the contract", func(t *testing.T) {
		t.Parallel()
		var exp *FuturesContractResponse
		require.NoError(t, json.Unmarshal([]byte(futuresDelistedETHRoute.data), &exp), "the contract must decode")
		venue, requests := countRequests(futuresHandler(t, futuresRoute{
			method: http.MethodGet, path: "contract/detail/country", query: query,
			envelope: `"success":false,"code":510,"message":"Requests are too frequent, please try again later"`,
		}))
		var ex *Exchange
		ex = testExchangeFor(t, func(w http.ResponseWriter, r *http.Request) {
			ex.storeFuturesContracts([]*FuturesContractResponse{exp})
			venue(w, r)
		}, liveUnavailable)
		c, err := read(ex, t.Context(), exp.Symbol)
		require.NoError(t, err, "the read must not error")
		assert.Equal(t, exp, c, "the contract stored should be returned")
		assert.EqualValues(t, 1, requests.Load(), "the contract should be asked for once")
	})
}

func TestFuturesContract(t *testing.T) {
	t.Parallel()
	apiOff := wrapperLinearContract()
	apiOff.APIAllowed = false
	for _, tc := range []struct {
		name string
		held []*FuturesContractResponse
	}{
		{name: "a contract held alone is served without a request", held: []*FuturesContractResponse{wrapperLinearContract()}},
		{name: "contracts held together are served without a request", held: []*FuturesContractResponse{wrapperLinearContract(), wrapperInverseContract()}},
		{name: "a contract held with API trading off is served without a request", held: []*FuturesContractResponse{apiOff}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			handler, requests := countRequests(futuresHandler(t))
			ex := testExchangeFor(t, handler, liveUnavailable)
			ex.storeFuturesContracts(tc.held)
			for _, exp := range tc.held {
				c, err := ex.futuresContract(t.Context(), exp.Symbol)
				require.NoErrorf(t, err, "futuresContract must not error for %s", exp.Symbol)
				assert.Equalf(t, exp, c, "futuresContract should serve %s as held", exp.Symbol)
			}
			assert.Zero(t, requests.Load(), "contracts held should be served without a request")
		})
	}

	for _, tc := range []struct {
		name      string
		held, exp *FuturesContractResponse
	}{
		{name: "an inverse contract not held, beside a linear one held, is read", held: wrapperLinearContract(), exp: wrapperInverseContract()},
		{name: "a linear contract not held, whose symbol begins with a held inverse one's, is read", held: wrapperInverseContract(), exp: wrapperLinearContract()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			handler, requests := countRequests(futuresHandler(t, futuresContractsRoute))
			ex := testExchangeFor(t, handler, liveUnavailable)
			ex.storeFuturesContracts([]*FuturesContractResponse{tc.held})
			c, err := ex.futuresContract(t.Context(), tc.exp.Symbol)
			require.NoError(t, err, "futuresContract must not error")
			assert.Equal(t, tc.exp, c, "futuresContract should return the contract read")
			assert.EqualValues(t, 1, requests.Load(), "every contract should be read in one request")
		})
	}

	t.Run("a contract not held is read with every other once", func(t *testing.T) {
		t.Parallel()
		handler, requests := countRequests(futuresHandler(t, futuresContractsRoute))
		ex := testExchangeFor(t, handler, liveUnavailable)
		c, err := ex.futuresContract(t.Context(), "BTC_USD")
		require.NoError(t, err, "futuresContract must not error")
		assert.Equal(t, wrapperInverseContract(), c, "futuresContract should return the contract read")
		c, err = ex.futuresContract(t.Context(), "BTC_USDT")
		require.NoError(t, err, "futuresContract must not error for another contract the read held")
		assert.Equal(t, wrapperLinearContract(), c, "futuresContract should serve another contract the read held")
		assert.EqualValues(t, 1, requests.Load(), "every contract should be read in one request")
	})

	// ETH_USDT's details as the venue lists them, in part; each row adds its state and whether the API can trade it
	const ethUSDT = `"symbol":"ETH_USDT","baseCoin":"ETH","quoteCoin":"USDT","settleCoin":"USDT","contractSize":0.01,` +
		`"minLeverage":1,"maxLeverage":500,"priceUnit":0.01,"volUnit":1,"minVol":1,"maxVol":430000,"limitMaxVol":860000,` +
		`"futureType":1,"createTime":1591243107000`
	for _, tc := range []struct {
		name   string
		held   []*FuturesContractResponse
		listed string
	}{
		{name: "a contract not held, beside two held, is read", held: []*FuturesContractResponse{wrapperLinearContract(), wrapperInverseContract()}, listed: `{` + ethUSDT + `,"state":0,"apiAllowed":true}`},
		{name: "a contract read with API trading off is returned", listed: `{` + ethUSDT + `,"state":0,"apiAllowed":false}`},
		{name: "a paused contract read is returned", listed: `{` + ethUSDT + `,"state":4,"apiAllowed":true}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var exp *FuturesContractResponse
			require.NoError(t, json.Unmarshal([]byte(tc.listed), &exp), "the contract listed must decode")
			handler, requests := countRequests(futuresHandler(t, futuresRoute{method: http.MethodGet, path: "contract/detail/country", data: "[" + tc.listed + "]"}))
			ex := testExchangeFor(t, handler, liveUnavailable)
			ex.storeFuturesContracts(tc.held)
			c, err := ex.futuresContract(t.Context(), "ETH_USDT")
			require.NoError(t, err, "futuresContract must not error")
			assert.Equal(t, exp, c, "futuresContract should return the contract read")
			assert.EqualValues(t, 1, requests.Load(), "every contract should be read in one request")
		})
	}

	t.Run("a contract the list leaves out is read by its symbol", func(t *testing.T) {
		t.Parallel()
		handler, requests := countRequests(futuresHandler(t, futuresContractsRoute, futuresDelistedETHRoute))
		ex := testExchangeFor(t, handler, liveUnavailable)
		var exp *FuturesContractResponse
		require.NoError(t, json.Unmarshal([]byte(futuresDelistedETHRoute.data), &exp), "the contract answered must decode")
		for range 2 {
			c, err := ex.futuresContract(t.Context(), "ETH_USDT")
			require.NoError(t, err, "futuresContract must not error")
			assert.Equal(t, exp, c, "the contract's details should be returned")
			assert.EqualValues(t, 2, requests.Load(), "the list, then the contract, should be read once for both calls")
		}
	})

	testContractStoredMeanwhile(t, "", (*Exchange).futuresContract)

	t.Run("a cancelled call", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		c, err := newUnsentTestExchange(t).futuresContract(ctx, "ETH_USDT")
		assert.ErrorIs(t, err, context.Canceled, "futuresContract should return the cancellation")
		assert.Nil(t, c, "no contract should be returned once cancelled")
	})

	t.Run("a call cancelled while a contract the list leaves out is read", func(t *testing.T) {
		t.Parallel()
		ctx, venue := cancelDuringCatalogueRead(t, "symbol=ETH_USDT", futuresHandler(t, futuresContractsRoute))
		c, err := testExchangeFor(t, venue, liveUnavailable).futuresContract(ctx, "ETH_USDT")
		assert.ErrorIs(t, err, context.Canceled, "futuresContract should return the cancellation")
		assert.Nil(t, c, "no contract should be returned once cancelled")
	})

	for _, tc := range []struct {
		name string
		held []*FuturesContractResponse
	}{
		{name: "a venue refusal is returned"},
		{name: "a venue refusal is returned for a contract not held, beside one held", held: []*FuturesContractResponse{wrapperInverseContract()}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			handler, requests := countRequests(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"success":false,"code":510,"message":"Requests are too frequent, please try again later"}`))
			})
			ex := testExchangeFor(t, handler, liveUnavailable)
			ex.storeFuturesContracts(tc.held)
			c, err := ex.futuresContract(t.Context(), "BTC_USDT")
			assert.ErrorIs(t, err, errFuturesRequestFailed, "the venue's refusal should be returned")
			assert.NotErrorIs(t, err, errContractNotFound, "the venue's refusal should not be reported as a contract it does not list")
			assert.ErrorContains(t, err, "contract BTC_USDT: futures request failed: code 510: Requests are too frequent, please try again later", "the refusal should name the contract and carry the venue's code and message")
			assert.Nil(t, c, "no contract should be returned with the refusal")
			assert.EqualValues(t, 1, requests.Load(), "the refused read should be sent once")
		})
	}

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		liveExchange(t, livePublic)
		// An exchange of its own, which holds no contract until it reads them
		ex := newIsolatedTestExchange(t)
		c, err := ex.futuresContract(t.Context(), futuresTradablePair.String())
		require.NoError(t, err, "futuresContract must not error")
		assertLiveFuturesContract(t, c)
		assert.Equal(t, futuresTradablePair.String(), c.Symbol, "the contract asked for should be returned")
	})
}

func TestFuturesContractBySymbol(t *testing.T) {
	t.Parallel()
	answered := func(data string) futuresRoute {
		return futuresRoute{method: http.MethodGet, path: "contract/detail/country", query: "symbol=ETH_USDT", data: data}
	}
	held := []*FuturesContractResponse{wrapperLinearContract()}
	for _, tc := range []struct {
		name  string
		held  []*FuturesContractResponse
		route futuresRoute
		err   error
	}{
		{name: "a contract not held", route: futuresDelistedETHRoute},
		{name: "a contract not held, beside one held", held: held, route: futuresDelistedETHRoute},
		{name: "a contract the venue does not know", route: futuresUnknownContractRoute("ETH_USDT"), err: errFuturesRequestFailed},
		{name: "a contract the venue answers with another", route: answered(`{"symbol":"SOL_USDT"}`), err: errContractNotFound},
		{name: "a contract the venue answers without, beside one held", held: held, route: answered("[]"), err: errContractNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			handler, requests := countRequests(futuresHandler(t, tc.route))
			ex := testExchangeFor(t, handler, liveUnavailable)
			ex.storeFuturesContracts(tc.held)
			c, err := ex.futuresContractBySymbol(t.Context(), "ETH_USDT")
			assert.EqualValues(t, 1, requests.Load(), "the contract alone should be read, once")
			if tc.err != nil {
				assert.ErrorIs(t, err, tc.err, "futuresContractBySymbol should return why it has no details")
				assert.ErrorContains(t, err, "ETH_USDT", "the error should name the contract asked for")
				assert.Nil(t, c, "no contract should be returned with an error")
				return
			}
			require.NoError(t, err, "futuresContractBySymbol must not error")
			var exp *FuturesContractResponse
			require.NoError(t, json.Unmarshal([]byte(tc.route.data), &exp), "the contract answered must decode")
			assert.Equal(t, exp, c, "the contract's details should be returned")
			c, err = ex.futuresContractBySymbol(t.Context(), "ETH_USDT")
			require.NoError(t, err, "futuresContractBySymbol must not error for a contract already read")
			assert.Equal(t, exp, c, "the details held should be returned")
			assert.EqualValues(t, 1, requests.Load(), "a contract already read should be served without a request")
		})
	}

	testContractStoredMeanwhile(t, "symbol=ETH_USDT", (*Exchange).futuresContractBySymbol)

	t.Run("a symbol which names no pair", func(t *testing.T) {
		t.Parallel()
		c, err := newUnsentTestExchange(t).futuresContractBySymbol(t.Context(), "UNLISTED")
		assert.ErrorContains(t, err, "delimiter not found", "futuresContractBySymbol should refuse a symbol it can't ask for")
		assert.Nil(t, c, "no contract should be returned with an error")
	})

	t.Run("a cancelled call", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		c, err := newUnsentTestExchange(t).futuresContractBySymbol(ctx, "ETH_USDT")
		assert.ErrorIs(t, err, context.Canceled, "futuresContractBySymbol should return the cancellation")
		assert.Nil(t, c, "no contract should be returned once cancelled")
	})

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		liveExchange(t, livePublic)
		// An exchange of its own, which holds no contract until it reads one
		ex := newIsolatedTestExchange(t)
		c, err := ex.futuresContractBySymbol(t.Context(), futuresTradablePair.String())
		require.NoError(t, err, "futuresContractBySymbol must not error")
		assertLiveFuturesContract(t, c)
		assert.Equal(t, futuresTradablePair.String(), c.Symbol, "the contract asked for should be returned")
	})
}

func TestGetFuturesTransferableCurrencies(t *testing.T) {
	t.Parallel()
	testFuturesRequest(t, "sent unsigned", &futuresRoute{method: http.MethodGet, path: "contract/support_currencies", data: `["USDT"]`}, func(ctx context.Context, ex *Exchange) error {
		_, err := ex.GetFuturesTransferableCurrencies(ctx)
		return err
	})
	result, err := e.GetFuturesTransferableCurrencies(t.Context())
	require.NoError(t, err, "GetFuturesTransferableCurrencies must not error")
	if !mockTests {
		codes := make(common.Seen[string], len(result))
		for _, c := range result {
			assert.False(t, c.IsEmpty(), "each currency should be named")
			assert.Falsef(t, codes.CheckAndRecord(c.Upper().String()), "%s should be listed once", c)
		}
		assert.True(t, slices.ContainsFunc(result, currency.USDT.Equal), "USDT should be transferable, as it settles the linear contracts")
		return
	}
	exp := make([]currency.Code, 0, 45)
	for _, c := range []string{
		"STETH", "CRO", "MXSOL", "TAO", "PAXG", "CRV", "SHIB", "USDT", "DOGE", "HBAR", "ATOM", "PEPE", "UNI", "AAVE", "WBTC",
		"MNT", "CHZ", "XRP", "XLM", "LINK", "USDGO", "TRX", "XAUT", "BSV", "HYPE", "BCH", "SUI", "DOT", "FIL", "MX", "USD1",
		"BTC", "WLFI", "SOL", "AVAX", "TON", "ETC", "BNB", "ETH", "USDE", "ZEC", "LTC", "USDC", "XMR", "ADA",
	} {
		exp = append(exp, currency.NewCode(c))
	}
	assert.Equal(t, exp, result, "GetFuturesTransferableCurrencies should decode every recorded currency in order")
}

func TestGetFuturesOrderbook(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesOrderbook(t.Context(), currency.EMPTYPAIR, 5)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty, "GetFuturesOrderbook must refuse an empty pair")
	testFuturesRequest(t, "one level", &futuresRoute{method: http.MethodGet, path: "contract/depth/BTC_USDT", query: "limit=1", data: `{"version":42904905215}`}, func(ctx context.Context, ex *Exchange) error {
		_, err := ex.GetFuturesOrderbook(ctx, futuresTradablePair, 1)
		return err
	})

	sent := time.Now()
	result, err := e.GetFuturesOrderbook(t.Context(), futuresTradablePair, 5)
	require.NoError(t, err, "GetFuturesOrderbook must not error")
	if mockTests {
		exp := &FuturesOrderbookResponse{
			Asks: orderbook.LevelsArrayPriceAmountOrderCount{
				{Price: 80564.3, Amount: 738, OrderCount: 2},
				{Price: 80564.5, Amount: 184, OrderCount: 1},
				{Price: 80564.8, Amount: 306, OrderCount: 1},
				{Price: 80565.1, Amount: 10000, OrderCount: 1},
				{Price: 80565.2, Amount: 306, OrderCount: 1},
			},
			Bids: orderbook.LevelsArrayPriceAmountOrderCount{
				{Price: 80564.2, Amount: 14875, OrderCount: 6},
				{Price: 80564.1, Amount: 184, OrderCount: 1},
				{Price: 80564, Amount: 184, OrderCount: 1},
				{Price: 80563.8, Amount: 184, OrderCount: 1},
				{Price: 80562.8, Amount: 306, OrderCount: 1},
			},
			Version:   42904905215,
			Timestamp: types.Time(time.UnixMilli(1792843037369)),
		}
		assert.Equal(t, exp, result, "GetFuturesOrderbook should decode every level")
	} else {
		require.NotEmpty(t, result.Bids, "the book must have bids")
		require.NotEmpty(t, result.Asks, "the book must have asks")
		assert.LessOrEqual(t, len(result.Bids), 5, "no more bid levels should be returned than asked for")
		assert.LessOrEqual(t, len(result.Asks), 5, "no more ask levels should be returned than asked for")
		for i, l := range result.Bids {
			assert.Positivef(t, l.Amount, "bid %d should hold contracts", i)
			if i > 0 {
				assert.Lessf(t, l.Price, result.Bids[i-1].Price, "bid %d should be priced below the one before it", i)
			}
		}
		for i, l := range result.Asks {
			assert.Positivef(t, l.Amount, "ask %d should hold contracts", i)
			if i > 0 {
				assert.Greaterf(t, l.Price, result.Asks[i-1].Price, "ask %d should be priced above the one before it", i)
			}
		}
		assert.Positive(t, result.Bids[len(result.Bids)-1].Price, "every bid should be priced")
		assert.Less(t, result.Bids[0].Price, result.Asks[0].Price, "the best bid should be below the best ask")
		assert.Positive(t, result.Version, "the book should carry its version")
		assert.WithinRange(t, result.Timestamp.Time(), sent.Add(-time.Minute), time.Now().Add(time.Minute), "the book should be timed within a minute of the request")
	}

	t.Run("a limit above 2^63 sent exactly", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
			method: http.MethodGet,
			path:   "contract/depth/BTC_USDT",
			query:  "limit=18446744073709551615",
			data:   `{"asks":[],"bids":[],"version":42904905215,"timestamp":1792843037369}`,
		}), liveUnavailable)
		result, err := ex.GetFuturesOrderbook(t.Context(), futuresTradablePair, math.MaxUint64)
		require.NoError(t, err, "GetFuturesOrderbook must send the limit's exact decimal")
		exp := &FuturesOrderbookResponse{Asks: orderbook.LevelsArrayPriceAmountOrderCount{}, Bids: orderbook.LevelsArrayPriceAmountOrderCount{}, Version: 42904905215, Timestamp: types.Time(time.UnixMilli(1792843037369))}
		assert.Equal(t, exp, result, "GetFuturesOrderbook should decode the reply to the limit sent")
	})

	t.Run("the matching engine's time", func(t *testing.T) {
		t.Parallel()
		// The recorded replies send this time as null here, and as a quoted number with each trade
		ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
			method: http.MethodGet,
			path:   "contract/depth/BTC_USDT",
			data:   `{"cts":"1792843037337","asks":[[80565.9,8159,1]],"bids":[],"version":42904905215,"timestamp":1792843037369}`,
		}), liveUnavailable)
		result, err := ex.GetFuturesOrderbook(t.Context(), futuresTradablePair, 0)
		require.NoError(t, err, "GetFuturesOrderbook must not error")
		exp := &FuturesOrderbookResponse{
			Asks:               orderbook.LevelsArrayPriceAmountOrderCount{{Price: 80565.9, Amount: 8159, OrderCount: 1}},
			Bids:               orderbook.LevelsArrayPriceAmountOrderCount{},
			Version:            42904905215,
			Timestamp:          types.Time(time.UnixMilli(1792843037369)),
			MatchingEngineTime: types.Time(time.UnixMilli(1792843037337)),
		}
		assert.Equal(t, exp, result, "GetFuturesOrderbook should decode the time")
	})
}

func TestGetFuturesDepthSnapshots(t *testing.T) {
	t.Parallel()
	testFuturesRequest(t, "one change", &futuresRoute{method: http.MethodGet, path: "contract/depth_commits/BTC_USDT/1", data: `[]`}, func(ctx context.Context, ex *Exchange) error {
		_, err := ex.GetFuturesDepthSnapshots(ctx, futuresTradablePair, 1)
		return err
	})
	_, err := e.GetFuturesDepthSnapshots(t.Context(), currency.EMPTYPAIR, 3)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty, "GetFuturesDepthSnapshots must refuse an empty pair")
	_, err = e.GetFuturesDepthSnapshots(t.Context(), futuresTradablePair, 0)
	require.ErrorIs(t, err, errInvalidLimit, "GetFuturesDepthSnapshots must refuse a limit of 0")
	_, err = e.GetFuturesDepthSnapshots(t.Context(), futuresTradablePair, futuresDepthSnapshotsLimit+1)
	require.ErrorIs(t, err, errInvalidLimit, "GetFuturesDepthSnapshots must refuse a limit over 1000")
	_, err = e.GetFuturesDepthSnapshots(t.Context(), futuresTradablePair, math.MaxUint64)
	require.ErrorIs(t, err, errInvalidLimit, "GetFuturesDepthSnapshots must refuse a limit above 2^63")

	result, err := e.GetFuturesDepthSnapshots(t.Context(), futuresTradablePair, 3)
	require.NoError(t, err, "GetFuturesDepthSnapshots must not error")
	if mockTests {
		// A level of no contracts removes the price from the book
		exp := []*FuturesDepthSnapshotResponse{
			{Asks: orderbook.LevelsArrayPriceAmountOrderCount{}, Bids: orderbook.LevelsArrayPriceAmountOrderCount{{Price: 80560.5, Amount: 4137, OrderCount: 1}}, Version: 42904905213},
			{Asks: orderbook.LevelsArrayPriceAmountOrderCount{}, Bids: orderbook.LevelsArrayPriceAmountOrderCount{{Price: 80563}}, Version: 42904905212},
			{Asks: orderbook.LevelsArrayPriceAmountOrderCount{{Price: 80565.9, Amount: 8159, OrderCount: 1}}, Bids: orderbook.LevelsArrayPriceAmountOrderCount{}, Version: 42904905211},
		}
		assert.Equal(t, exp, result, "GetFuturesDepthSnapshots should decode every change")
	} else {
		require.NotEmpty(t, result, "GetFuturesDepthSnapshots must return changes")
		assertLiveFuturesDepthSnapshots(t, result, 3)
	}

	t.Run("1000 changes sent, 1001 refused", func(t *testing.T) {
		t.Parallel()
		handler, requests := countRequests(futuresHandler(t, futuresRoute{method: http.MethodGet, path: "contract/depth_commits/BTC_USDT/1000", data: "[]"}))
		ex := testExchangeFor(t, handler, livePublic)
		result, err := ex.GetFuturesDepthSnapshots(t.Context(), futuresTradablePair, 1000)
		require.NoError(t, err, "GetFuturesDepthSnapshots must send the limit of 1000 MEXC takes")
		if mockTests {
			assert.Equal(t, []*FuturesDepthSnapshotResponse{}, result, "GetFuturesDepthSnapshots should decode a reply of no changes")
		} else {
			assertLiveFuturesDepthSnapshots(t, result, 1000)
		}
		_, err = ex.GetFuturesDepthSnapshots(t.Context(), futuresTradablePair, 1001)
		require.ErrorIs(t, err, errInvalidLimit, "GetFuturesDepthSnapshots must refuse a limit of 1001 before sending")
		if mockTests {
			assert.EqualValues(t, 1, requests.Load(), "the limit of 1000 should go in one request, and that of 1001 in none")
		}
	})

	t.Run("the matching engine's time", func(t *testing.T) {
		t.Parallel()
		// As in TestGetFuturesOrderbook, the recorded replies send this time as null
		ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
			method: http.MethodGet,
			path:   "contract/depth_commits/BTC_USDT/1",
			data:   `[{"cts":"1792843037337","asks":[[80565.9,8159,1]],"bids":[],"version":42904905211}]`,
		}), liveUnavailable)
		result, err := ex.GetFuturesDepthSnapshots(t.Context(), futuresTradablePair, 1)
		require.NoError(t, err, "GetFuturesDepthSnapshots must not error")
		exp := []*FuturesDepthSnapshotResponse{{
			Asks:               orderbook.LevelsArrayPriceAmountOrderCount{{Price: 80565.9, Amount: 8159, OrderCount: 1}},
			Bids:               orderbook.LevelsArrayPriceAmountOrderCount{},
			Version:            42904905211,
			MatchingEngineTime: types.Time(time.UnixMilli(1792843037337)),
		}}
		assert.Equal(t, exp, result, "GetFuturesDepthSnapshots should decode the time")
	})
}

// assertLiveFuturesDepthSnapshots checks live order book changes are newest first, within the limit and priced
func assertLiveFuturesDepthSnapshots(t *testing.T, changes []*FuturesDepthSnapshotResponse, limit int) {
	t.Helper()
	assert.LessOrEqual(t, len(changes), limit, "no more changes should be returned than asked for")
	for i, c := range changes {
		require.NotNilf(t, c, "change %d must be returned", i)
		if i > 0 {
			assert.Lessf(t, c.Version, changes[i-1].Version, "change %d should be older than the one before it", i)
		}
		for _, l := range slices.Concat(c.Asks, c.Bids) {
			assert.Positivef(t, l.Price, "change %d should price each level", i)
			assert.GreaterOrEqualf(t, l.Amount, 0.0, "change %d should hold no negative contracts at a level", i)
		}
	}
}

func TestGetFuturesIndexPrice(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesIndexPrice(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty, "GetFuturesIndexPrice must refuse an empty pair")
	testFuturesRequest(t, "sent unsigned", &futuresRoute{method: http.MethodGet, path: "contract/index_price/BTC_USDT", data: `{"symbol":"BTC_USDT"}`}, func(ctx context.Context, ex *Exchange) error {
		_, err := ex.GetFuturesIndexPrice(ctx, futuresTradablePair)
		return err
	})

	sent := time.Now()
	result, err := e.GetFuturesIndexPrice(t.Context(), futuresTradablePair)
	require.NoError(t, err, "GetFuturesIndexPrice must not error")
	if mockTests {
		exp := &FuturesIndexPriceResponse{Symbol: "BTC_USDT", IndexPrice: 80602.5, Timestamp: types.Time(time.UnixMilli(1792843036520))}
		assert.Equal(t, exp, result, "GetFuturesIndexPrice should decode every field")
	} else {
		assert.Equal(t, futuresTradablePair.String(), result.Symbol, "the contract asked for should be returned")
		assert.Positive(t, result.IndexPrice, "the index price should be positive")
		assert.WithinRange(t, result.Timestamp.Time(), sent.Add(-time.Minute), time.Now().Add(time.Minute), "the index price should be timed within a minute of the request")
	}
}

func TestGetFuturesFairPrice(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesFairPrice(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty, "GetFuturesFairPrice must refuse an empty pair")
	testFuturesRequest(t, "sent unsigned", &futuresRoute{method: http.MethodGet, path: "contract/fair_price/BTC_USDT", data: `{"symbol":"BTC_USDT"}`}, func(ctx context.Context, ex *Exchange) error {
		_, err := ex.GetFuturesFairPrice(ctx, futuresTradablePair)
		return err
	})

	sent := time.Now()
	result, err := e.GetFuturesFairPrice(t.Context(), futuresTradablePair)
	require.NoError(t, err, "GetFuturesFairPrice must not error")
	if mockTests {
		exp := &FuturesFairPriceResponse{Symbol: "BTC_USDT", FairPrice: 80564.2, Timestamp: types.Time(time.UnixMilli(1792843037422))}
		assert.Equal(t, exp, result, "GetFuturesFairPrice should decode every field")
	} else {
		assert.Equal(t, futuresTradablePair.String(), result.Symbol, "the contract asked for should be returned")
		assert.Positive(t, result.FairPrice, "the fair price should be positive")
		assert.WithinRange(t, result.Timestamp.Time(), sent.Add(-time.Minute), time.Now().Add(time.Minute), "the fair price should be timed within a minute of the request")
	}
}

func TestGetFuturesFundingRates(t *testing.T) {
	t.Parallel()
	t.Run("stock contracts' negative bounds", func(t *testing.T) {
		t.Parallel()
		// Two rows of the live every-contract reply at 00:19 UTC on 3 December 2026, when MEXC bounded some stock
		// contracts' rates below zero and below the rate
		ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
			method: http.MethodGet,
			path:   "contract/funding_rate",
			data: `[{"symbol":"QCOMSTOCK_USDT","fundingRate":0,"maxFundingRate":-0.005455,"minFundingRate":-0.0054555,"collectCycle":8,"nextSettleTime":1796259600000,"timestamp":1796257167970,"idxPrice":166.13,"fairPrice":166.25,"fundingType":1},` +
				`{"symbol":"CISTOCK_USDT","fundingRate":0.000135,"maxFundingRate":-0.005847,"minFundingRate":-0.0058471,"collectCycle":8,"nextSettleTime":1796259600000,"timestamp":1796257167971,"idxPrice":269.07,"fairPrice":269.39,"fundingType":1}]`,
		}), liveUnavailable)
		result, err := ex.GetFuturesFundingRates(t.Context(), currency.EMPTYPAIR)
		require.NoError(t, err, "GetFuturesFundingRates must not error")
		next := types.Time(time.UnixMilli(1796259600000))
		exp := []*FuturesFundingRateResponse{
			{Symbol: "QCOMSTOCK_USDT", MaxFundingRate: -0.005455, MinFundingRate: -0.0054555, CollectCycleHours: 8, NextSettleTime: next, Timestamp: types.Time(time.UnixMilli(1796257167970)), IndexPrice: 166.13, FairPrice: 166.25, FundingType: 1},
			{Symbol: "CISTOCK_USDT", FundingRate: 0.000135, MaxFundingRate: -0.005847, MinFundingRate: -0.0058471, CollectCycleHours: 8, NextSettleTime: next, Timestamp: types.Time(time.UnixMilli(1796257167971)), IndexPrice: 269.07, FairPrice: 269.39, FundingType: 1},
		}
		assert.Equal(t, exp, result, "GetFuturesFundingRates should keep each contract's negative bounds and its own time")
	})

	sent := time.Now()
	result, err := e.GetFuturesFundingRates(t.Context(), futuresTradablePair)
	received := time.Now()
	require.NoError(t, err, "GetFuturesFundingRates must not error")
	if mockTests {
		exp := []*FuturesFundingRateResponse{{
			Symbol:            "BTC_USDT",
			FundingRate:       0.000034,
			MaxFundingRate:    0.0018,
			MinFundingRate:    -0.0018,
			CollectCycleHours: 8,
			NextSettleTime:    types.Time(time.Unix(1792857600, 0)),
			Timestamp:         types.Time(time.UnixMilli(1792843036306)),
			IndexPrice:        80602.5,
			FairPrice:         80563.1,
		}}
		assert.Equal(t, exp, result, "GetFuturesFundingRates should decode every field")
	} else {
		require.Len(t, result, 1, "a single rate must be returned for a symbol")
		assert.Equal(t, futuresTradablePair.String(), result[0].Symbol, "the contract asked for should be returned")
		assertLiveFuturesFundingRate(t, result[0], sent, received)
		assert.GreaterOrEqual(t, result[0].FundingRate, result[0].MinFundingRate, "the rate should not fall below its least")
		assert.LessOrEqual(t, result[0].FundingRate, result[0].MaxFundingRate, "the rate should not pass its most")
		assert.Positive(t, result[0].IndexPrice, "the rate should carry the contract's index price")
		assert.Positive(t, result[0].FairPrice, "the rate should carry the contract's fair price")
	}

	sent = time.Now()
	result, err = e.GetFuturesFundingRates(t.Context(), currency.EMPTYPAIR)
	received = time.Now()
	require.NoError(t, err, "GetFuturesFundingRates must not error")
	if mockTests {
		next, at := types.Time(time.Unix(1792857600, 0)), types.Time(time.UnixMilli(1792843116682))
		exp := []*FuturesFundingRateResponse{
			{Symbol: "BTC_USDT", FundingRate: 0.000034, MaxFundingRate: 0.0018, MinFundingRate: -0.0018, CollectCycleHours: 8, NextSettleTime: next, Timestamp: at, IndexPrice: 80602.6, FairPrice: 80563.9},
			{Symbol: "ETH_USDT", FundingRate: 0.000059, MaxFundingRate: 0.0018, MinFundingRate: -0.0018, CollectCycleHours: 8, NextSettleTime: next, Timestamp: at, IndexPrice: 2365.45, FairPrice: 2364.53},
			{Symbol: "BTC_USD", FundingRate: 0.000076, MaxFundingRate: 0.003, MinFundingRate: -0.003, CollectCycleHours: 8, NextSettleTime: next, Timestamp: at, IndexPrice: 80492.9, FairPrice: 80467.8},
		}
		assert.Equal(t, exp, result, "every contract's rate should be decoded without a symbol")
	} else {
		symbols := make(map[string]bool, len(result))
		for _, r := range result {
			assertLiveFuturesFundingRate(t, r, sent, received)
			symbols[r.Symbol] = true
		}
		assert.True(t, symbols[futuresTradablePair.String()], "every contract's rate should include BTC_USDT's")
	}
}

// assertLiveFuturesFundingRate checks a live funding rate, requested between sent and received, is timed within a minute
// of the request, its bounds are in order and it settles within its cycle. The rate itself is not held to its bounds:
// MEXC reports both bounds of some stock contracts below their rate
func assertLiveFuturesFundingRate(t *testing.T, r *FuturesFundingRateResponse, sent, received time.Time) {
	t.Helper()
	require.NotNil(t, r, "each rate must be returned")
	assert.NotEmpty(t, r.Symbol, "each rate should name its contract")
	assert.LessOrEqualf(t, r.MinFundingRate, r.MaxFundingRate, "%s's least rate should not pass its most", r.Symbol)
	assert.Positivef(t, r.CollectCycleHours, "%s's rate should carry its funding interval", r.Symbol)
	assert.WithinRangef(t, r.Timestamp.Time(), sent.Add(-time.Minute), received.Add(time.Minute), "%s's rate should be timed within a minute of the request", r.Symbol)
	// From the rate's own time, as a settlement can fall between MEXC timing the rate and the test reading it
	next := r.NextSettleTime.Time().Sub(r.Timestamp.Time())
	assert.Positivef(t, next, "%s's next settlement should follow the rate's time", r.Symbol)
	assert.LessOrEqualf(t, next.Hours(), float64(r.CollectCycleHours), "%s's next settlement should fall within its funding interval of the rate's time", r.Symbol)
}

// futuresIntervalNames are the futures API's names for the candle intervals it serves
var futuresIntervalNames = []struct {
	interval kline.Interval
	value    string
}{
	{kline.OneMin, "Min1"},
	{kline.FiveMin, "Min5"},
	{kline.FifteenMin, "Min15"},
	{kline.ThirtyMin, "Min30"},
	{kline.OneHour, "Min60"},
	{kline.FourHour, "Hour4"},
	{kline.EightHour, "Hour8"},
	{kline.OneDay, "Day1"},
	{kline.OneWeek, "Week1"},
	{kline.OneMonth, "Month1"},
}

func TestFuturesIntervalString(t *testing.T) {
	t.Parallel()
	assert.Len(t, futuresIntervals, len(futuresIntervalNames), "the futures interval and expected name tables should have the same number of rows")
	for _, i := range futuresIntervalNames {
		t.Run(i.interval.Short(), func(t *testing.T) {
			t.Parallel()
			value, err := futuresIntervalString(i.interval)
			require.NoErrorf(t, err, "futuresIntervalString must not error for %s", i.interval)
			assert.Equalf(t, i.value, value, "%s should be named %s", i.interval, i.value)
		})
	}
	_, err := futuresIntervalString(kline.TenMin)
	assert.ErrorIs(t, err, kline.ErrUnsupportedInterval, "a ten minute interval should not be a futures interval")
	_, err = futuresIntervalString(kline.HundredMilliseconds)
	assert.ErrorIs(t, err, kline.ErrUnsupportedInterval, "a spot websocket interval should not be a futures interval")
}

func TestFuturesIntervalFromString(t *testing.T) {
	t.Parallel()
	for _, i := range futuresIntervalNames {
		t.Run(i.value, func(t *testing.T) {
			t.Parallel()
			interval, err := futuresIntervalFromString(i.value)
			require.NoErrorf(t, err, "futuresIntervalFromString must not error for %s", i.value)
			assert.Equalf(t, i.interval, interval, "%s should name %s", i.value, i.interval)
		})
	}
	_, err := futuresIntervalFromString("Min3")
	assert.ErrorIs(t, err, kline.ErrInvalidInterval, "Min3 should name no futures interval")
}

func TestGetFuturesCandles(t *testing.T) {
	t.Parallel()
	exp := &FuturesCandlesResponse{
		Time:      futuresCandleHours(),
		Open:      []float64{81159.9, 80588.3, 80898.9, 80963.4, 80943.9, 80857.2, 80732.4},
		Close:     []float64{80588.3, 80898.9, 80963.4, 80943.9, 80857.2, 80732.4, 80746.6},
		High:      []float64{81188.2, 80935, 80965, 81068.6, 81069.4, 80859.8, 80793.9},
		Low:       []float64{80574.2, 80586.4, 80801.5, 80811, 80812, 80681.7, 80652},
		Volume:    []float64{16499022, 10006081, 4030439, 5675471, 5345322, 7363386, 5201999},
		Amount:    []float64{133289374.01748, 80819744.71053, 32607786.47078, 45927404.41558, 43252606.6287, 59455724.18861, 41996656.52525},
		RealOpen:  []float64{81160, 80588.3, 80899, 80963.5, 80943.9, 80857.1, 80732.3},
		RealClose: []float64{80588.3, 80898.9, 80963.4, 80943.9, 80857.2, 80732.4, 80746.6},
		RealHigh:  []float64{81188.2, 80935, 80965, 81068.6, 81069.4, 80859.8, 80793.9},
		RealLow:   []float64{80574.2, 80586.4, 80801.5, 80811, 80812, 80681.7, 80652},
	}
	testFuturesCandles(t, func(r *FuturesCandlesRequest) (*FuturesCandlesResponse, error) {
		return e.GetFuturesCandles(t.Context(), r)
	}, exp)
	testFuturesCandleQueries(t, "contract/kline/", (*Exchange).GetFuturesCandles)
}

// futuresCandleHours returns the opening times of the hourly candles of futuresWindow
func futuresCandleHours() []types.Time {
	start, _ := futuresWindow()
	hours := make([]types.Time, 7)
	for i := range hours {
		hours[i] = types.Time(start.Add(time.Duration(i) * time.Hour))
	}
	return hours
}

// testFuturesCandles checks a candle request, which get sends, refuses an incomplete request and reads the hourly
// candles of futuresWindow, which under the mock are the recorded ones exp holds
func testFuturesCandles(t *testing.T, get func(*FuturesCandlesRequest) (*FuturesCandlesResponse, error), exp *FuturesCandlesResponse) {
	t.Helper()
	start, end := futuresWindow()
	_, err := get(nil)
	assert.ErrorIs(t, err, common.ErrNilPointer, "the candle request should refuse a nil request")
	_, err = get(&FuturesCandlesRequest{Interval: kline.OneHour})
	assert.ErrorIs(t, err, currency.ErrSymbolStringEmpty, "the candle request should refuse a request without a symbol")
	_, err = get(&FuturesCandlesRequest{Symbol: futuresTradablePair, Interval: kline.TenMin})
	assert.ErrorIs(t, err, kline.ErrUnsupportedInterval, "the candle request should refuse an unsupported interval")
	_, err = get(&FuturesCandlesRequest{Symbol: futuresTradablePair, Interval: kline.OneHour, StartTime: end, EndTime: start})
	assert.ErrorIs(t, err, common.ErrStartAfterEnd, "the candle request should refuse a window ending before it starts")

	result, err := get(&FuturesCandlesRequest{Symbol: futuresTradablePair, Interval: kline.OneHour, StartTime: start, EndTime: end})
	require.NoError(t, err, "the candle request must not error")
	if !mockTests {
		assertLiveFuturesCandles(t, result, start, end)
		return
	}
	assert.Equal(t, exp, result, "every candle should be decoded")
}

// testFuturesCandleQueries checks a candle request, which get sends through the exchange it is given, asks prefix
// followed by the contract's symbol for the interval and times set, leaves out any unset, for the venue to default, and
// is refused with a time out of range
func testFuturesCandleQueries(t *testing.T, prefix string, get func(*Exchange, context.Context, *FuturesCandlesRequest) (*FuturesCandlesResponse, error)) {
	t.Helper()
	start, end := futuresWindow()
	exp := &FuturesCandlesResponse{
		Time: []types.Time{types.Time(start)}, Open: []float64{81159.9}, Close: []float64{80588.3}, High: []float64{81188.2},
		Low: []float64{80574.2}, Volume: []float64{16499022}, Amount: []float64{133289374.01748}, RealOpen: []float64{81160},
		RealClose: []float64{80588.3}, RealHigh: []float64{81188.2}, RealLow: []float64{80574.2},
	}
	const reply = `{"time":[1792800000],"open":[81159.9],"close":[80588.3],"high":[81188.2],"low":[80574.2],"vol":[16499022],` +
		`"amount":[133289374.01748],"realOpen":[81160],"realClose":[80588.3],"realHigh":[81188.2],"realLow":[80574.2]}`
	for _, tc := range []struct {
		name  string
		req   *FuturesCandlesRequest
		query string
	}{
		{name: "the latest candles of the venue's default interval", req: &FuturesCandlesRequest{Symbol: futuresTradablePair}},
		{name: "a window of the venue's default interval", req: &FuturesCandlesRequest{Symbol: futuresTradablePair, StartTime: start, EndTime: end}, query: "end=1792821600&start=1792800000"},
		{name: "the latest fifteen minute candles", req: &FuturesCandlesRequest{Symbol: futuresTradablePair, Interval: kline.FifteenMin}, query: "interval=Min15"},
		{name: "four hour candles from a start", req: &FuturesCandlesRequest{Symbol: futuresTradablePair, Interval: kline.FourHour, StartTime: start}, query: "interval=Hour4&start=1792800000"},
		{name: "daily candles to an end", req: &FuturesCandlesRequest{Symbol: futuresTradablePair, Interval: kline.OneDay, EndTime: end}, query: "end=1792821600&interval=Day1"},
		{name: "an inverse contract's latest candles", req: &FuturesCandlesRequest{Symbol: futuresInversePair}},
		{name: "the latest one minute candles", req: &FuturesCandlesRequest{Symbol: futuresTradablePair, Interval: kline.OneMin}, query: "interval=Min1"},
		{name: "a window starting between minutes", req: &FuturesCandlesRequest{Symbol: futuresTradablePair, StartTime: start.Add(30 * time.Second), EndTime: end}, query: "end=1792821600&start=1792800030"},
		{name: "a window ending between seconds", req: &FuturesCandlesRequest{Symbol: futuresTradablePair, StartTime: start, EndTime: end.Add(700 * time.Millisecond)}, query: "end=1792821600&start=1792800000"},
		{name: "candles from the Unix epoch", req: &FuturesCandlesRequest{Symbol: futuresTradablePair, StartTime: time.Unix(0, 0)}, query: "start=0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := prefix + tc.req.Symbol.String()
			ex := testExchangeFor(t, futuresHandler(t, futuresRoute{method: http.MethodGet, path: path, query: tc.query, data: reply}), liveUnavailable)
			result, err := get(ex, t.Context(), tc.req)
			require.NoError(t, err, "the candle request must not error")
			assert.Equal(t, exp, result, "the candle sent should be decoded")
		})
	}
	testTimeOutOfRangeRefused(t, func(ctx context.Context, ex *Exchange, start, end time.Time) error {
		_, err := get(ex, ctx, &FuturesCandlesRequest{Symbol: futuresTradablePair, StartTime: start, EndTime: end})
		return err
	})
}

func TestGetFuturesIndexPriceCandles(t *testing.T) {
	t.Parallel()
	// The venue sends index price candles with zero volumes, and its real prices as each close
	hours := futuresCandleHours()
	none := make([]float64, len(hours))
	exp := &FuturesCandlesResponse{
		Time:      hours,
		Open:      []float64{81189.1, 80623.5, 80934.2, 80994.7, 80975.5, 80881.2, 80774.1},
		Close:     []float64{80623.5, 80934.2, 80994.7, 80975.5, 80881.2, 80774.1, 80789.8},
		High:      []float64{81212.8, 80965.6, 80995, 81093.3, 81094.5, 80888.2, 80826.7},
		Low:       []float64{80603.8, 80616.6, 80845.9, 80848.1, 80843.9, 80722.6, 80695.5},
		Volume:    none,
		Amount:    none,
		RealOpen:  []float64{80623.5, 80934.2, 80994.7, 80975.5, 80881.2, 80774.1, 80789.8},
		RealClose: []float64{80623.5, 80934.2, 80994.7, 80975.5, 80881.2, 80774.1, 80789.8},
		RealHigh:  []float64{80623.5, 80934.2, 80994.7, 80975.5, 80881.2, 80774.1, 80789.8},
		RealLow:   []float64{80623.5, 80934.2, 80994.7, 80975.5, 80881.2, 80774.1, 80789.8},
	}
	testFuturesCandles(t, func(r *FuturesCandlesRequest) (*FuturesCandlesResponse, error) {
		return e.GetFuturesIndexPriceCandles(t.Context(), r)
	}, exp)
	testFuturesCandleQueries(t, "contract/kline/index_price/", (*Exchange).GetFuturesIndexPriceCandles)
}

func TestGetFuturesFairPriceCandles(t *testing.T) {
	t.Parallel()
	// The venue sends fair price candles with zero volumes, and its real prices as each close
	hours := futuresCandleHours()
	none := make([]float64, len(hours))
	exp := &FuturesCandlesResponse{
		Time:      hours,
		Open:      []float64{81158, 80591.8, 80899, 80963.5, 80944.8, 80857.1, 80732.4},
		Close:     []float64{80591.8, 80899, 80963.5, 80944.8, 80857.1, 80732.4, 80746.6},
		High:      []float64{81185.2, 80935.7, 80965, 81067.6, 81069.2, 80864.2, 80793.9},
		Low:       []float64{80577, 80586.7, 80808.1, 80813.3, 80812, 80683.5, 80652.1},
		Volume:    none,
		Amount:    none,
		RealOpen:  []float64{80591.8, 80899, 80963.5, 80944.8, 80857.1, 80732.4, 80746.6},
		RealClose: []float64{80591.8, 80899, 80963.5, 80944.8, 80857.1, 80732.4, 80746.6},
		RealHigh:  []float64{80591.8, 80899, 80963.5, 80944.8, 80857.1, 80732.4, 80746.6},
		RealLow:   []float64{80591.8, 80899, 80963.5, 80944.8, 80857.1, 80732.4, 80746.6},
	}
	testFuturesCandles(t, func(r *FuturesCandlesRequest) (*FuturesCandlesResponse, error) {
		return e.GetFuturesFairPriceCandles(t.Context(), r)
	}, exp)
	testFuturesCandleQueries(t, "contract/kline/fair_price/", (*Exchange).GetFuturesFairPriceCandles)
}

func Test_getFuturesCandles(t *testing.T) {
	t.Parallel()
	start, end := futuresWindow()
	for _, tc := range []struct {
		name    string
		req     *FuturesCandlesRequest
		err     error
		context string
	}{
		{name: "no request", err: common.ErrNilPointer, context: "*mexc.FuturesCandlesRequest"},
		{name: "no symbol", req: &FuturesCandlesRequest{Interval: kline.OneHour}, err: currency.ErrSymbolStringEmpty},
		{name: "an interval below a minute", req: &FuturesCandlesRequest{Symbol: futuresTradablePair, Interval: kline.ThirtySecond}, err: kline.ErrUnsupportedInterval, context: "30s"},
		{name: "an interval the venue doesn't serve", req: &FuturesCandlesRequest{Symbol: futuresTradablePair, Interval: kline.TenMin}, err: kline.ErrUnsupportedInterval, context: "10m0s"},
		{name: "the raw interval", req: &FuturesCandlesRequest{Symbol: futuresTradablePair, Interval: kline.Raw}, err: kline.ErrUnsupportedInterval, context: "-1ns"},
		{name: "a window ending before it starts", req: &FuturesCandlesRequest{Symbol: futuresTradablePair, Interval: kline.OneHour, StartTime: end, EndTime: start}, err: common.ErrStartAfterEnd},
		{name: "a window ending as it starts", req: &FuturesCandlesRequest{Symbol: futuresTradablePair, Interval: kline.OneHour, StartTime: start, EndTime: start}, err: common.ErrStartEqualsEnd},
		{name: "a window starting before 1970", req: &FuturesCandlesRequest{Symbol: futuresTradablePair, Interval: kline.OneHour, StartTime: time.UnixMilli(-1), EndTime: end}, err: common.ErrTimeBeforeUnixEpoch},
		{name: "a window ending before it starts and an interval the venue doesn't serve", req: &FuturesCandlesRequest{Symbol: futuresTradablePair, Interval: kline.TenMin, StartTime: end, EndTime: start}, err: common.ErrStartAfterEnd},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			handler, requests := countRequests(futuresHandler(t))
			ex := testExchangeFor(t, handler, liveUnavailable)
			result, err := ex.getFuturesCandles(t.Context(), futuresCandlesEPL, "contract/kline/", tc.req)
			assert.ErrorIs(t, err, tc.err, "getFuturesCandles should refuse the request")
			if tc.context != "" {
				assert.ErrorContains(t, err, tc.context, "the refusal should name what it refuses")
			}
			assert.Nil(t, result, "no candles should be returned with the refusal")
			assert.Zero(t, requests.Load(), "a refused request should not be sent")
		})
	}

	for _, tc := range []struct {
		name       string
		start, end time.Time
		query      string
	}{
		{name: "the path and rate limit given", query: "interval=Min60"},
		{name: "the window given", start: start, end: end, query: "end=1792821600&interval=Min60&start=1792800000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const reply = `{"time":[1792800000],"open":[2370.1],"close":[2371.2],"high":[2372.3],"low":[2369.4],"vol":[0],"amount":[0],` +
				`"realOpen":[2370],"realClose":[2371],"realHigh":[2372],"realLow":[2369]}`
			ethUSDT := currency.NewPairWithDelimiter("ETH", "USDT", currency.UnderscoreDelimiter)
			ex := testExchangeFor(t, futuresHandler(t, futuresRoute{method: http.MethodGet, path: "contract/kline/fair_price/ETH_USDT", query: tc.query, data: reply}), liveUnavailable)
			result, err := ex.getFuturesCandles(t.Context(), futuresFairPriceCandlesEPL, "contract/kline/fair_price/", &FuturesCandlesRequest{Symbol: ethUSDT, Interval: kline.OneHour, StartTime: tc.start, EndTime: tc.end})
			require.NoError(t, err, "getFuturesCandles must not error")
			exp := &FuturesCandlesResponse{
				Time: []types.Time{types.Time(time.Unix(1792800000, 0))}, Open: []float64{2370.1}, Close: []float64{2371.2},
				High: []float64{2372.3}, Low: []float64{2369.4}, Volume: []float64{0}, Amount: []float64{0},
				RealOpen: []float64{2370}, RealClose: []float64{2371}, RealHigh: []float64{2372}, RealLow: []float64{2369},
			}
			assert.Equal(t, exp, result, "getFuturesCandles should decode the candles read from the path given, under the rate limit given")
		})
	}
	testTimeOutOfRangeRefused(t, func(ctx context.Context, ex *Exchange, start, end time.Time) error {
		_, err := ex.getFuturesCandles(ctx, futuresCandlesEPL, "contract/kline/", &FuturesCandlesRequest{Symbol: futuresTradablePair, StartTime: start, EndTime: end})
		return err
	})
}

func TestUnixSecondParam(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		t    time.Time
		exp  uint64
		err  error
	}{
		{name: "the zero time"},
		{name: "the epoch", t: time.Unix(0, 0)},
		{name: "a whole second", t: time.Unix(1792800000, 0), exp: 1792800000},
		{name: "a nanosecond before the next second", t: time.Unix(1792800000, 999999999), exp: 1792800000},
		{name: "a time past the last nanosecond an int64 holds", t: time.Unix(10413792000, 0), exp: 10413792000},
		{name: "a nanosecond before the epoch", t: time.Unix(0, -1), err: common.ErrTimeBeforeUnixEpoch},
		{name: "after the last millisecond an int64 holds", t: lateTime, err: common.ErrTimeTooLate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			seconds, err := unixSecondParam(tc.t)
			require.ErrorIsf(t, err, tc.err, "unixSecondParam must return the expected error for %s", tc.name)
			assert.Equalf(t, tc.exp, seconds, "unixSecondParam should give %s in whole Unix seconds", tc.name)
		})
	}
}

// assertLiveFuturesCandles checks live hourly candles open an hour apart inside the window, each within its range
func assertLiveFuturesCandles(t *testing.T, c *FuturesCandlesResponse, start, end time.Time) {
	t.Helper()
	require.NotNil(t, c, "the candles must be returned")
	require.NotEmpty(t, c.Time, "candles must be returned")
	for name, values := range map[string][]float64{
		"open": c.Open, "close": c.Close, "high": c.High, "low": c.Low, "volume": c.Volume, "amount": c.Amount,
		"real open": c.RealOpen, "real close": c.RealClose, "real high": c.RealHigh, "real low": c.RealLow,
	} {
		require.Lenf(t, values, len(c.Time), "every candle must carry its %s", name)
	}
	for i, at := range c.Time {
		assert.Falsef(t, at.Time().Before(start), "candle %d should not open before the window", i)
		assert.Falsef(t, at.Time().After(end), "candle %d should not open after the window", i)
		if i > 0 {
			assert.Equalf(t, time.Hour, at.Time().Sub(c.Time[i-1].Time()), "candle %d should open an hour after the one before it", i)
		}
		assert.Positivef(t, c.Low[i], "candle %d should be priced", i)
		assert.LessOrEqualf(t, c.Low[i], min(c.Open[i], c.Close[i]), "candle %d's low should not pass its open or close", i)
		assert.GreaterOrEqualf(t, c.High[i], max(c.Open[i], c.Close[i]), "candle %d's high should not fall below its open or close", i)
		assert.GreaterOrEqualf(t, c.Volume[i], 0.0, "candle %d should carry no negative volume", i)
	}
}

func TestGetFuturesRecentTrades(t *testing.T) {
	t.Parallel()
	t.Run("without a limit", func(t *testing.T) {
		t.Parallel()
		// MEXC returns no trades for a limit of 0, so no limit is sent. The recorded trades' two times are equal, hiding a swap
		ex := testExchangeFor(t, futuresHandler(t, futuresRoute{method: http.MethodGet, path: "contract/deals/BTC_USDT", data: `[{"t":1792843035866,"cts":"1792843035865"}]`}), liveUnavailable)
		result, err := ex.GetFuturesRecentTrades(t.Context(), futuresTradablePair, 0)
		require.NoError(t, err, "GetFuturesRecentTrades must not error")
		assert.Equal(t, []*FuturesTradeResponse{{Time: types.Time(time.UnixMilli(1792843035866)), MatchingEngineTime: types.Time(time.UnixMilli(1792843035865))}}, result, "each time should be read from its own name")
	})

	testFuturesRequest(t, "one trade", &futuresRoute{method: http.MethodGet, path: "contract/deals/BTC_USDT", query: "limit=1", data: "[]"}, func(ctx context.Context, ex *Exchange) error {
		_, err := ex.GetFuturesRecentTrades(ctx, futuresTradablePair, 1)
		return err
	})

	_, err := e.GetFuturesRecentTrades(t.Context(), currency.EMPTYPAIR, 5)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty, "GetFuturesRecentTrades must refuse an empty pair")
	_, err = e.GetFuturesRecentTrades(t.Context(), futuresTradablePair, futuresRecentTradesLimit+1)
	require.ErrorIs(t, err, errInvalidLimit, "GetFuturesRecentTrades must refuse a limit over 100")
	_, err = e.GetFuturesRecentTrades(t.Context(), futuresTradablePair, math.MaxUint64)
	require.ErrorIs(t, err, errInvalidLimit, "GetFuturesRecentTrades must refuse a limit above 2^63")

	result, err := e.GetFuturesRecentTrades(t.Context(), futuresTradablePair, 5)
	require.NoError(t, err, "GetFuturesRecentTrades must not error")
	if mockTests {
		at := func(ms int64) types.Time { return types.Time(time.UnixMilli(ms)) }
		exp := []*FuturesTradeResponse{
			{Price: 80563.1, Volume: 72, Side: 1, OpenFlag: 1, SelfTrade: 2, Time: at(1792843035866), TradeID: "16745175758", MatchingEngineTime: at(1792843035866)},
			{Price: 80562.1, Volume: 12, Side: 2, OpenFlag: 1, SelfTrade: 2, Time: at(1792843035628), TradeID: "16745175737", MatchingEngineTime: at(1792843035628)},
			{Price: 80562.2, Volume: 9, Side: 1, OpenFlag: 3, SelfTrade: 1, Time: at(1792843035336), TradeID: "16745175717", MatchingEngineTime: at(1792843035336)},
			{Price: 80562.1, Volume: 289, Side: 2, OpenFlag: 3, SelfTrade: 2, Time: at(1792843034953), TradeID: "16745175628", MatchingEngineTime: at(1792843034953)},
			{Price: 80562.4, Volume: 184, Side: 2, OpenFlag: 3, SelfTrade: 2, Time: at(1792843034953), TradeID: "16745175627", MatchingEngineTime: at(1792843034953)},
		}
		assert.Equal(t, exp, result, "GetFuturesRecentTrades should decode every trade")
	} else {
		require.NotEmpty(t, result, "trades must be returned")
		assert.LessOrEqual(t, len(result), 5, "no more trades should be returned than asked for")
		for i, trade := range result {
			require.NotNilf(t, trade, "trade %d must be returned", i)
			assert.NotEmptyf(t, trade.TradeID, "trade %d should carry its ID", i)
			assert.Positivef(t, trade.Price, "trade %d should carry its price", i)
			assert.Positivef(t, trade.Volume, "trade %d should carry its volume", i)
			assert.Containsf(t, []uint8{1, 2}, trade.Side, "trade %d's taker should have bought or sold", i)
			assert.Containsf(t, []uint8{1, 2, 3}, trade.OpenFlag, "trade %d should carry a documented open flag", i)
			assert.Containsf(t, []uint8{1, 2}, trade.SelfTrade, "trade %d should carry a documented self trade flag", i)
			assert.WithinDurationf(t, time.Now(), trade.Time.Time(), time.Hour, "trade %d should have been made within the last hour", i)
			if i > 0 {
				assert.Falsef(t, trade.Time.Time().After(result[i-1].Time.Time()), "trade %d should be no newer than the one before it", i)
			}
		}
	}
}

func TestGetFuturesTickers(t *testing.T) {
	t.Parallel()
	testFuturesRequest(t, "sent unsigned", &futuresRoute{method: http.MethodGet, path: "contract/ticker", query: "symbol=BTC_USDT", data: `{"symbol":"BTC_USDT"}`}, func(ctx context.Context, ex *Exchange) error {
		_, err := ex.GetFuturesTickers(ctx, futuresTradablePair)
		return err
	})
	sent := time.Now()
	result, err := e.GetFuturesTickers(t.Context(), futuresTradablePair)
	require.NoError(t, err, "GetFuturesTickers must not error")
	if mockTests {
		exp := []*FuturesTickerResponse{{
			ContractID:      10,
			Symbol:          "BTC_USDT",
			LastPrice:       80563,
			BestBidPrice:    80563,
			BestAskPrice:    80563.1,
			Volume24Hour:    363848365,
			Amount24Hour:    2955827156.60217,
			HoldVolume:      489894180,
			Low24Hour:       80409.4,
			High24Hour:      82032.7,
			PriceChangeRate: -0.0133,
			PriceChange:     -1088.2,
			IndexPrice:      80602.6,
			FairPrice:       80564.6,
			FundingRate:     0.000034,
			MaxBidPrice:     88662.8,
			MinAskPrice:     72542.3,
			Timestamp:       types.Time(time.UnixMilli(1792843033884)),
			PriceChangeRates: &FuturesPriceChangeRates{
				Zone:        "UTC+8",
				Rate:        -0.0133,
				Value:       -1088.2,
				Rate7Days:   -0.0093,
				Rate30Days:  -0.0404,
				Rate90Days:  0.2558,
				Rate180Days: 0.0327,
				Rate365Days: -0.2665,
			},
			PriceChangeRatesOfZones: []float64{-0.0133, -0.0073, -0.0133},
		}}
		assert.Equal(t, exp, result, "GetFuturesTickers should decode every field")
	} else {
		require.Len(t, result, 1, "a single ticker must be returned for a symbol")
		assert.Equal(t, futuresTradablePair.String(), result[0].Symbol, "the contract asked for should be returned")
		assertLiveFuturesTicker(t, result[0])
		assert.Positive(t, result[0].LastPrice, "BTC_USDT should carry its last price")
		assert.Positive(t, result[0].BestBidPrice, "BTC_USDT should carry its best bid")
		assert.Less(t, result[0].BestBidPrice, result[0].BestAskPrice, "the best bid should be below the best ask")
		assert.WithinRange(t, result[0].Timestamp.Time(), sent.Add(-time.Minute), time.Now().Add(time.Minute), "the ticker should be timed within a minute of the request")
		require.NotNil(t, result[0].PriceChangeRates, "the ticker must carry its price changes")
		assert.Equal(t, result[0].PriceChangeRate, result[0].PriceChangeRates.Rate, "the price changes should carry the ticker's own rate")
	}

	result, err = e.GetFuturesTickers(t.Context(), currency.EMPTYPAIR)
	require.NoError(t, err, "GetFuturesTickers must not error")
	if mockTests {
		zone := func(rate, value, rate7, rate30, rate90, rate180, rate365 float64) *FuturesPriceChangeRates {
			return &FuturesPriceChangeRates{Zone: "UTC+8", Rate: rate, Value: value, Rate7Days: rate7, Rate30Days: rate30, Rate90Days: rate90, Rate180Days: rate180, Rate365Days: rate365}
		}
		exp := []*FuturesTickerResponse{
			{
				ContractID: 10, Symbol: "BTC_USDT", LastPrice: 80563, BestBidPrice: 80563, BestAskPrice: 80563.1, Volume24Hour: 363953187,
				Amount24Hour: 2956671651.56431, HoldVolume: 490217124, Low24Hour: 80409.4, High24Hour: 82032.7, PriceChangeRate: -0.0133,
				PriceChange: -1088.2, IndexPrice: 80602.7, FairPrice: 80564.1, FundingRate: 0.000034, MaxBidPrice: 88662.9, MinAskPrice: 72542.4,
				Timestamp:               types.Time(time.UnixMilli(1792843113905)),
				PriceChangeRates:        zone(-0.0133, -1088.2, -0.0093, -0.0404, 0.2558, 0.0327, -0.2665),
				PriceChangeRatesOfZones: []float64{-0.0133, -0.0073, -0.0133},
			},
			{
				ContractID: 11, Symbol: "ETH_USDT", LastPrice: 2364.53, BestBidPrice: 2364.52, BestAskPrice: 2364.53, Volume24Hour: 62053828,
				Amount24Hour: 1481351133.1737, HoldVolume: 129226595, Low24Hour: 2350.56, High24Hour: 2417.23, PriceChangeRate: -0.0175,
				PriceChange: -42.32, IndexPrice: 2365.44, FairPrice: 2364.53, FundingRate: 0.000059, MaxBidPrice: 2838.52, MinAskPrice: 1892.35,
				Timestamp:               types.Time(time.UnixMilli(1792843113905)),
				PriceChangeRates:        zone(-0.0175, -42.32, -0.027, -0.1093, 0.2664, 0.0074, -0.3897),
				PriceChangeRatesOfZones: []float64{-0.0134, -0.0092, -0.0175},
			},
			{
				ContractID: 77, Symbol: "BTC_USD", LastPrice: 80467.8, BestBidPrice: 80467.8, BestAskPrice: 80467.9, Volume24Hour: 108720,
				Amount24Hour: 134.1779280668535, HoldVolume: 1724933, Low24Hour: 80331.9, High24Hour: 81923.7, PriceChangeRate: -0.0133,
				PriceChange: -1092.5, IndexPrice: 80494, FairPrice: 80467.8, FundingRate: 0.000076, MaxBidPrice: 88543.4, MinAskPrice: 72444.6,
				Timestamp:               types.Time(time.UnixMilli(1792843114110)),
				PriceChangeRates:        zone(-0.0133, -1092.5, -0.0092, -0.0415, 0.2555, 0.0313, -0.2676),
				PriceChangeRatesOfZones: []float64{-0.013, -0.0072, -0.0133},
			},
		}
		assert.Equal(t, exp, result, "every recorded ticker should be decoded without a symbol")
	} else {
		symbols := make(common.Seen[string], len(result))
		for _, r := range result {
			assertLiveFuturesTicker(t, r)
			assert.Falsef(t, symbols.CheckAndRecord(r.Symbol), "%s's ticker should be listed once", r.Symbol)
		}
		assert.True(t, symbols[futuresTradablePair.String()], "every contract's ticker should include BTC_USDT's")
	}
}

// assertLiveFuturesTicker checks the values any live ticker carries, which an idle contract may leave at zero
func assertLiveFuturesTicker(t *testing.T, r *FuturesTickerResponse) {
	t.Helper()
	require.NotNil(t, r, "each ticker must be returned")
	assert.NotEmpty(t, r.Symbol, "each ticker should name its contract")
	assert.Positivef(t, r.ContractID, "%s's ticker should carry its contract ID", r.Symbol)
	assert.GreaterOrEqualf(t, r.LastPrice, 0.0, "%s's last price should not be negative", r.Symbol)
	assert.LessOrEqualf(t, r.Low24Hour, r.High24Hour, "%s's 24 hour low should not pass its high", r.Symbol)
	assert.GreaterOrEqualf(t, r.Volume24Hour, 0.0, "%s's 24 hour volume should not be negative", r.Symbol)
	assert.GreaterOrEqualf(t, r.HoldVolume, 0.0, "%s's open interest should not be negative", r.Symbol)
}

func TestGetFuturesInsuranceFundBalances(t *testing.T) {
	t.Parallel()
	testFuturesRequest(t, "sent unsigned", &futuresRoute{method: http.MethodGet, path: "contract/risk_reverse/BTC_USDT", data: `{"symbol":"BTC_USDT"}`}, func(ctx context.Context, ex *Exchange) error {
		_, err := ex.GetFuturesInsuranceFundBalances(ctx, futuresTradablePair)
		return err
	})
	sent := time.Now()
	result, err := e.GetFuturesInsuranceFundBalances(t.Context(), futuresTradablePair)
	require.NoError(t, err, "GetFuturesInsuranceFundBalances must not error")
	if mockTests {
		exp := []*FuturesInsuranceFundResponse{{Symbol: "BTC_USDT", Currency: currency.USDT, Available: 118554864.79198489, Timestamp: types.Time(time.UnixMilli(1792843039451))}}
		assert.Equal(t, exp, result, "GetFuturesInsuranceFundBalances should decode one balance for a symbol, though the docs show a list")
	} else {
		require.Len(t, result, 1, "GetFuturesInsuranceFundBalances must return one balance for a symbol, though the docs show a list")
		assert.Equal(t, futuresTradablePair.String(), result[0].Symbol, "the contract asked for should be returned")
		assert.Equal(t, currency.USDT, result[0].Currency, "BTC_USDT's fund should be held in USDT")
		assert.Positive(t, result[0].Available, "BTC_USDT's fund should hold a balance")
		assert.WithinRange(t, result[0].Timestamp.Time(), sent.Add(-time.Minute), time.Now().Add(time.Minute), "the balance should be timed within a minute of the request")
	}

	result, err = e.GetFuturesInsuranceFundBalances(t.Context(), currency.EMPTYPAIR)
	require.NoError(t, err, "GetFuturesInsuranceFundBalances must not error")
	if mockTests {
		at := types.Time(time.UnixMilli(1792843039606))
		exp := []*FuturesInsuranceFundResponse{
			{Symbol: "BTC_USDT", Currency: currency.USDT, Available: 118554864.79198489, Timestamp: at},
			{Symbol: "ETH_USDT", Currency: currency.USDT, Available: 68305101.75207666, Timestamp: at},
			{Symbol: "XAU_USDT", Currency: currency.USDT, Available: 190768.98725099856, Timestamp: at},
			{Symbol: "USOIL_USDT", Currency: currency.USDT, Available: 1265415.245677108, Timestamp: at},
			{Symbol: "IRYS_USDT", Currency: currency.USDT, Available: 128580.97390650162, Timestamp: at},
		}
		assert.Equal(t, exp, result, "every contract's balance should be decoded without a symbol")
	} else {
		symbols := make(map[string]bool, len(result))
		for _, r := range result {
			require.NotNil(t, r, "each balance must be returned")
			assert.NotEmpty(t, r.Symbol, "each balance should name its contract")
			assert.Falsef(t, r.Currency.IsEmpty(), "%s's fund should name its currency", r.Symbol)
			assert.GreaterOrEqualf(t, r.Available, 0.0, "%s's fund should not be negative", r.Symbol)
			symbols[r.Symbol] = true
		}
		assert.True(t, symbols[futuresTradablePair.String()], "every contract's balance should include BTC_USDT's")
	}
}

func TestGetFuturesInsuranceFundBalanceHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesInsuranceFundBalanceHistory(t.Context(), currency.EMPTYPAIR, nil)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty, "GetFuturesInsuranceFundBalanceHistory must refuse an empty pair")
	testPageSizeRefused(t, 100, func(ctx context.Context, ex *Exchange, size uint64) error {
		_, err := ex.GetFuturesInsuranceFundBalanceHistory(ctx, futuresTradablePair, &FuturesPageRequest{PageSize: size})
		return err
	})
	testFuturesRequest(t, "a full page", &futuresRoute{method: http.MethodGet, path: "contract/risk_reverse/history", query: "page_num=1&page_size=100&symbol=BTC_USDT", data: `{"resultList":[]}`}, func(ctx context.Context, ex *Exchange) error {
		_, err := ex.GetFuturesInsuranceFundBalanceHistory(ctx, futuresTradablePair, &FuturesPageRequest{PageSize: futuresDefaultPageSizeLimit})
		return err
	})

	result, err := e.GetFuturesInsuranceFundBalanceHistory(t.Context(), futuresTradablePair, &FuturesPageRequest{PageNumber: 1, PageSize: 2})
	require.NoError(t, err, "GetFuturesInsuranceFundBalanceHistory must not error")
	if mockTests {
		exp := &FuturesPageResponse[FuturesInsuranceFundSnapshotResponse]{
			PageSize:    2,
			TotalCount:  42,
			TotalPage:   21,
			CurrentPage: 1,
			ResultList: []FuturesInsuranceFundSnapshotResponse{
				{Symbol: "BTC_USDT", Currency: currency.USDT, Available: 118553094.5310135, SnapshotTime: types.Time(time.Unix(1792828800, 0))},
				{Symbol: "BTC_USDT", Currency: currency.USDT, Available: 118552809.16805147, SnapshotTime: types.Time(time.Unix(1792814400, 0))},
			},
		}
		assert.Equal(t, exp, result, "GetFuturesInsuranceFundBalanceHistory should decode the page")
	} else {
		assertLiveFuturesPage(t, result, 2)
		require.NotEmpty(t, result.ResultList, "snapshots must be returned")
		for i, s := range result.ResultList {
			assert.Equalf(t, futuresTradablePair.String(), s.Symbol, "snapshot %d should be of the contract asked for", i)
			assert.Equalf(t, currency.USDT, s.Currency, "snapshot %d should be held in USDT", i)
			assert.GreaterOrEqualf(t, s.Available, 0.0, "snapshot %d should not be negative", i)
			assert.Falsef(t, s.SnapshotTime.Time().After(time.Now()), "snapshot %d should not be taken in the future", i)
			if i > 0 {
				assert.Truef(t, s.SnapshotTime.Time().Before(result.ResultList[i-1].SnapshotTime.Time()), "snapshot %d should be older than the one before it", i)
			}
		}
	}

	t.Run("a page number above 2^63 sent exactly", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
			method: http.MethodGet,
			path:   "contract/risk_reverse/history",
			query:  "page_num=18446744073709551615&page_size=2&symbol=BTC_USDT",
			data:   `{"pageSize":2,"totalCount":42,"totalPage":21,"currentPage":18446744073709551615,"resultList":[]}`,
		}), liveUnavailable)
		result, err := ex.GetFuturesInsuranceFundBalanceHistory(t.Context(), futuresTradablePair, &FuturesPageRequest{PageNumber: math.MaxUint64, PageSize: 2})
		require.NoError(t, err, "GetFuturesInsuranceFundBalanceHistory must send the page number's exact decimal")
		exp := &FuturesPageResponse[FuturesInsuranceFundSnapshotResponse]{PageSize: 2, TotalCount: 42, TotalPage: 21, CurrentPage: math.MaxUint64, ResultList: []FuturesInsuranceFundSnapshotResponse{}}
		assert.Equal(t, exp, result, "GetFuturesInsuranceFundBalanceHistory should decode the page past the last")
	})
}

func TestGetFuturesFundingRateHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesFundingRateHistory(t.Context(), currency.EMPTYPAIR, nil)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty, "GetFuturesFundingRateHistory must refuse an empty pair")
	testPageSizeRefused(t, 1000, func(ctx context.Context, ex *Exchange, size uint64) error {
		_, err := ex.GetFuturesFundingRateHistory(ctx, futuresTradablePair, &FuturesPageRequest{PageSize: size})
		return err
	})

	result, err := e.GetFuturesFundingRateHistory(t.Context(), futuresTradablePair, &FuturesPageRequest{PageNumber: 1, PageSize: 2})
	require.NoError(t, err, "GetFuturesFundingRateHistory must not error")
	if mockTests {
		exp := &FuturesPageResponse[FuturesFundingRateHistoryResponse]{
			PageSize:    2,
			TotalCount:  1620,
			TotalPage:   810,
			CurrentPage: 1,
			ResultList: []FuturesFundingRateHistoryResponse{
				{Symbol: "BTC_USDT", FundingRate: 0.000035, SettleTime: types.Time(time.Unix(1792828800, 0)), CollectCycleHours: 8},
				{Symbol: "BTC_USDT", FundingRate: 0.000039, SettleTime: types.Time(time.Unix(1792800000, 0)), CollectCycleHours: 8},
			},
		}
		assert.Equal(t, exp, result, "GetFuturesFundingRateHistory should decode the page, newest first")
	} else {
		assertLiveFuturesPage(t, result, 2)
		require.Len(t, result.ResultList, 2, "the page size asked for must be returned")
		for i, r := range result.ResultList {
			assert.Equalf(t, futuresTradablePair.String(), r.Symbol, "rate %d should be of the contract asked for", i)
			assert.Positivef(t, r.CollectCycleHours, "rate %d should carry its funding interval", i)
			assert.Falsef(t, r.SettleTime.Time().After(time.Now()), "rate %d should be settled already", i)
		}
		assert.True(t, result.ResultList[0].SettleTime.Time().After(result.ResultList[1].SettleTime.Time()), "the rates should be newest first")
	}

	t.Run("a page number above 2^63 sent exactly", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
			method: http.MethodGet,
			path:   "contract/funding_rate/history",
			query:  "page_num=18446744073709551615&page_size=2&symbol=BTC_USDT",
			data:   `{"pageSize":2,"totalCount":1620,"totalPage":810,"currentPage":18446744073709551615,"resultList":[]}`,
		}), liveUnavailable)
		result, err := ex.GetFuturesFundingRateHistory(t.Context(), futuresTradablePair, &FuturesPageRequest{PageNumber: math.MaxUint64, PageSize: 2})
		require.NoError(t, err, "GetFuturesFundingRateHistory must send the page number's exact decimal")
		exp := &FuturesPageResponse[FuturesFundingRateHistoryResponse]{PageSize: 2, TotalCount: 1620, TotalPage: 810, CurrentPage: math.MaxUint64, ResultList: []FuturesFundingRateHistoryResponse{}}
		assert.Equal(t, exp, result, "GetFuturesFundingRateHistory should decode the page past the last")
	})

	t.Run("no page asked for reads the first", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, futuresHandler(t, futuresRoute{
			method: http.MethodGet,
			path:   "contract/funding_rate/history",
			query:  "page_num=1&symbol=BTC_USDT",
			data:   `{"pageSize":20,"totalCount":1620,"totalPage":81,"currentPage":1,"resultList":[]}`,
		}), liveUnavailable)
		result, err := ex.GetFuturesFundingRateHistory(t.Context(), futuresTradablePair, nil)
		require.NoError(t, err, "GetFuturesFundingRateHistory must not error")
		exp := &FuturesPageResponse[FuturesFundingRateHistoryResponse]{PageSize: 20, TotalCount: 1620, TotalPage: 81, CurrentPage: 1, ResultList: []FuturesFundingRateHistoryResponse{}}
		assert.Equal(t, exp, result, "GetFuturesFundingRateHistory should decode the first page")
	})

	for name, tc := range map[string]struct {
		data string
		exp  *FuturesPageResponse[FuturesFundingRateHistoryResponse]
		err  error
	}{
		"a page reply with absent data":     {err: common.ErrNoResponse},
		"a page reply with null data":       {data: "null", err: common.ErrNoResponse},
		"a page reply with an empty object": {data: "{}", exp: &FuturesPageResponse[FuturesFundingRateHistoryResponse]{}},
		"a page reply with a null rate list": {
			data: `{"currentPage":7,"resultList":null}`,
			exp:  &FuturesPageResponse[FuturesFundingRateHistoryResponse]{CurrentPage: 7},
		},
		// The rate is of the live reply for CISTOCK_USDT on 24 December 2026
		"a page reply with a special dividend": {
			data: `{"pageSize":2,"totalCount":102,"totalPage":51,"currentPage":1,"resultList":[{"symbol":"CISTOCK_USDT","fundingRate":-0.005847,"settleTime":1796259600000,"collectCycle":8,"fundingType":1}]}`,
			exp: &FuturesPageResponse[FuturesFundingRateHistoryResponse]{PageSize: 2, TotalCount: 102, TotalPage: 51, CurrentPage: 1, ResultList: []FuturesFundingRateHistoryResponse{
				{Symbol: "CISTOCK_USDT", FundingRate: -0.005847, SettleTime: types.Time(time.UnixMilli(1796259600000)), CollectCycleHours: 8, FundingType: 1},
			}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := testExchangeFor(t, futuresHandler(t, futuresRoute{method: http.MethodGet, path: "contract/funding_rate/history", query: "page_num=1&page_size=2&symbol=BTC_USDT", data: tc.data}), liveUnavailable)
			result, err := ex.GetFuturesFundingRateHistory(t.Context(), futuresTradablePair, &FuturesPageRequest{PageNumber: 1, PageSize: 2})
			assert.ErrorIs(t, err, tc.err, "GetFuturesFundingRateHistory should report a page reply without one, and only that")
			assert.Equal(t, tc.exp, result, "GetFuturesFundingRateHistory should return the page a reply holds, and none for a reply without one")
		})
	}
}

func TestGetFuturesFundingRateHistoryInto(t *testing.T) {
	t.Parallel()
	t.Run("a page read into an allocated page", func(t *testing.T) {
		t.Parallel()
		page := new(FuturesPageResponse[FuturesFundingRateHistoryResponse])
		err := e.getFuturesFundingRateHistoryInto(t.Context(), futuresTradablePair, &FuturesPageRequest{PageNumber: 1, PageSize: 2}, page)
		require.NoError(t, err, "getFuturesFundingRateHistoryInto must not error")
		if mockTests {
			exp := &FuturesPageResponse[FuturesFundingRateHistoryResponse]{
				PageSize:    2,
				TotalCount:  1620,
				TotalPage:   810,
				CurrentPage: 1,
				ResultList: []FuturesFundingRateHistoryResponse{
					{Symbol: "BTC_USDT", FundingRate: 0.000035, SettleTime: types.Time(time.Unix(1792828800, 0)), CollectCycleHours: 8},
					{Symbol: "BTC_USDT", FundingRate: 0.000039, SettleTime: types.Time(time.Unix(1792800000, 0)), CollectCycleHours: 8},
				},
			}
			assert.Equal(t, exp, page, "getFuturesFundingRateHistoryInto should decode the whole page into it, newest first")
			return
		}
		assertLiveFuturesPage(t, page, 2)
		require.Len(t, page.ResultList, 2, "the page size asked for must be read into the page")
		for i, r := range page.ResultList {
			assert.Equalf(t, futuresTradablePair.String(), r.Symbol, "rate %d should be of the contract asked for", i)
		}
	})

	for name, data := range map[string]string{"absent": "", "null": "null"} {
		t.Run("a page reply with "+name+" data read into an allocated page", func(t *testing.T) {
			t.Parallel()
			ex := testExchangeFor(t, futuresHandler(t, futuresRoute{method: http.MethodGet, path: "contract/funding_rate/history", query: "page_num=1&page_size=2&symbol=BTC_USDT", data: data}), liveUnavailable)
			page := new(FuturesPageResponse[FuturesFundingRateHistoryResponse])
			err := ex.getFuturesFundingRateHistoryInto(t.Context(), futuresTradablePair, &FuturesPageRequest{PageNumber: 1, PageSize: 2}, page)
			require.NoError(t, err, "getFuturesFundingRateHistoryInto must not error reading a page without data into an allocated page")
			assert.Zero(t, *page, "an allocated page should be left empty by a reply without data")
		})
	}
}

func TestFuturesIDUnmarshalJSON(t *testing.T) {
	t.Parallel()
	for input, exp := range map[string]FuturesID{
		`"739106551624717312"`: "739106551624717312",
		`739106551624717312`:   "739106551624717312",
		`18446744073709551615`: "18446744073709551615",
		`null`:                 "",
		`""`:                   "",
		`0`:                    "",
		`"0"`:                  "",
	} {
		t.Run(input, func(t *testing.T) {
			t.Parallel()
			id := FuturesID("1") // a receiver reused from an earlier decode
			require.NoErrorf(t, json.Unmarshal([]byte(input), &id), "Unmarshal must not error for %s", input)
			assert.Equalf(t, exp, id, "%s should decode exactly", input)
		})
	}
	for _, input := range []string{`-1`, `1.5`, `true`, `{}`} {
		t.Run(input+" refused", func(t *testing.T) {
			t.Parallel()
			var id FuturesID
			assert.ErrorIsf(t, json.Unmarshal([]byte(input), &id), errInvalidFuturesID, "%s should be refused", input)
		})
	}
}

func TestFuturesIDIs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		id   FuturesID
		is   uint64
		exp  bool
	}{
		{name: "the same number", id: "739106551624717312", is: 739106551624717312, exp: true},
		{name: "the number with leading zeros", id: "00739106551624717312", is: 739106551624717312, exp: true},
		{name: "zero", id: "0", is: 0, exp: true},
		{name: "the number with trailing text", id: "739106551624717312x", is: 739106551624717312},
		{name: "the number with spaces", id: " 7 ", is: 7},
		{name: "a number above 2^32 and its low 32 bits", id: "4294967297", is: 1},
		{name: "a number the ID only ends with", id: "17", is: 7},
		{name: "the number padded with zeros to more digits than a uint64 has", id: "000000000000000000007", is: 7, exp: true},
		{name: "the number with a plus sign", id: "+7", is: 7},
		// Beyond 2^53, so the two compare equal as float64s
		{name: "the next number", id: "739106551624717312", is: 739106551624717313},
		{name: "the empty ID and zero", is: 0},
		{name: "a non-number and zero", id: "gct-1", is: 0},
		{name: "a negative number", id: "-1", is: math.MaxUint64},
		{name: "the uint64 maximum", id: "18446744073709551615", is: math.MaxUint64, exp: true},
		{name: "one past the uint64 maximum", id: "18446744073709551616", is: math.MaxUint64},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, tc.id.Is(tc.is), "Is should match only an ID of the same unsigned number")
		})
	}
}

func TestFuturesIDString(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"739106551624717312", "007", "0", "", " 7 ", "gct-1", "Desk-A5", "null", "1.0", `"7"`} {
		t.Run(strconv.Quote(id), func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, id, FuturesID(id).String(), "String should return the identifier as it is held")
		})
	}
}

func TestOneOrManyUnmarshalJSON(t *testing.T) {
	t.Parallel()
	var one oneOrMany[*FuturesIndexPriceResponse]
	require.NoError(t, json.Unmarshal([]byte(`{"symbol":"BTC_USDT","indexPrice":1.5}`), &one), "Unmarshal must not error for an object")
	assert.Equal(t, oneOrMany[*FuturesIndexPriceResponse]{{Symbol: "BTC_USDT", IndexPrice: 1.5}}, one, "an object should decode as one item")

	var many oneOrMany[*FuturesIndexPriceResponse]
	require.NoError(t, json.Unmarshal([]byte(`[{"symbol":"A_USDT"},{"symbol":"B_USDT"}]`), &many), "Unmarshal must not error for a list")
	assert.Equal(t, oneOrMany[*FuturesIndexPriceResponse]{{Symbol: "A_USDT"}, {Symbol: "B_USDT"}}, many, "a list should decode as its items")

	for _, data := range []string{`{"indexPrice":"high"}`, `[{"indexPrice":"high"}]`} {
		t.Run(data+" is refused", func(t *testing.T) {
			t.Parallel()
			assert.Error(t, json.Unmarshal([]byte(data), new(oneOrMany[*FuturesIndexPriceResponse])), "a price which is not a number should be refused")
		})
	}
}

func TestPagedListUnmarshalJSON(t *testing.T) {
	t.Parallel()
	var page pagedList[*FuturesFundingFeeResponse]
	require.NoError(t, json.Unmarshal([]byte(`{"pageSize":2,"totalCount":1,"totalPage":1,"currentPage":1,"resultList":[{"id":7}]}`), &page), "Unmarshal must not error for a page")
	assert.Equal(t, pagedList[*FuturesFundingFeeResponse]{{ID: 7}}, page, "a page should decode as its result list")

	var list pagedList[*FuturesFundingFeeResponse]
	require.NoError(t, json.Unmarshal([]byte(`[{"id":8},{"id":9}]`), &list), "Unmarshal must not error for a list")
	assert.Equal(t, pagedList[*FuturesFundingFeeResponse]{{ID: 8}, {ID: 9}}, list, "a list should decode as its items")

	for _, data := range []string{`{"resultList":[{"id":true}]}`, `[{"id":true}]`} {
		t.Run(data+" is refused", func(t *testing.T) {
			t.Parallel()
			assert.Error(t, json.Unmarshal([]byte(data), new(pagedList[*FuturesFundingFeeResponse])), "an ID which is not a number should be refused")
		})
	}
}
