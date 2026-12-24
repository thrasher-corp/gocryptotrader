package bingx

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/thrasher-corp/gocryptotrader/common"
	gctmath "github.com/thrasher-corp/gocryptotrader/common/math"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/order/limits"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/margin"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/log"
	"github.com/thrasher-corp/gocryptotrader/types"
	"github.com/thrasher-corp/gocryptotrader/types/decimal"
)

// Order request limits: the order history spans and page sizes each product's endpoint takes, and the furthest record
// spot order history pages reach
const (
	perpetualOrderHistorySpan    = 7*24*time.Hour - time.Millisecond
	perpetualOrderHistoryLimit   = 1000
	spotOrderHistoryPageSize     = 100
	spotOrderHistoryPagesPerSpan = spotOrderHistoryMaxPageWindow / spotOrderHistoryPageSize
)

var (
	errInvalidOrderID               = errors.New("invalid order ID")
	errInvalidPrice                 = errors.New("invalid price")
	errTriggerPriceRequired         = errors.New("trigger price required")
	errTrailingValueRequired        = errors.New("trailing stops need a positive tracking value")
	errCancelReplaceFailed          = errors.New("cancel-replace failed")
	errModifyPartlyExecuted         = errors.New("partly executed orders cannot be replaced")
	errModifyNoChange               = errors.New("modification changes nothing the order takes")
	errSpotTriggerPriceType         = errors.New("spot orders trigger on the last price")
	errGuaranteedStopPriceType      = errors.New("guaranteed stops trigger on the last price")
	errInvalidClientOrderID         = errors.New("invalid client order ID")
	errClientOrderIDReused          = errors.New("client order ID already used by the order to replace")
	errReplacementAboveMaximum      = errors.New("replacement above the maximum value")
	errRiskManagementUnsupported    = errors.New("risk management modes unsupported")
	errCancelledOrderExecuted       = errors.New("order executed before its cancellation")
	errCancelOutcomeUnknown         = errors.New("cancellation outcome unknown")
	errOrderNotOpen                 = errors.New("order is no longer open")
	errModifyPairMismatch           = errors.New("modification names another pair than its order")
	errBatchCancelMixedAssets       = errors.New("batch cancellation orders must share an asset")
	errBatchCancelMixedPairs        = errors.New("batch cancellation orders must share a pair")
	errBatchCancelResultMissing     = errors.New("cancellation result missing from the reply")
	errOrderHistoryLimit            = errors.New("more orders than BingX pages in the smallest time window")
	errOrderHistoryTruncated        = errors.New("order history truncated at the furthest page BingX serves")
	errInvalidOrderLeverage         = errors.New("invalid order leverage")
	errCoinMarginedReduceOnlyOneWay = errors.New("coin-M orders cannot be reduce only in one-way mode")
	errSpotReduceOnly               = errors.New("spot orders cannot be reduce only")
	errSlippageToleranceUnsupported = errors.New("slippage tolerance unsupported")
	errEndTimeUnsupported           = errors.New("order end time unsupported")
	errOrderTriggerPrice            = errors.New("limit and market orders take no trigger price")
	errStopDirectionUnsupported     = errors.New("stop direction unsupported")
	errCancelAllNarrowing           = errors.New("a cancel-all cannot be narrowed by time in force or margin type")
)

// positionModeCache holds the position mode of each perpetual account, which USDT-M and USDC-M share, or coin-M account
// orders were placed for, keyed by the product's endpoint and API key, as context credentials can switch the account
// per call and a demo trading endpoint holds accounts of its own. A lookup keeps the mode it fetched only when the
// account's mode was not forgotten while it was in flight, so a lookup overlapping a change of mode cannot keep the
// mode the change replaced
type positionModeCache struct {
	mu          sync.Mutex
	hedgeMode   map[string]bool
	generations map[string]uint64
}

// get returns the account's cached mode, whether it has one, and the generation a lookup started now keeps its mode at
func (c *positionModeCache) get(account string) (hedgeMode, ok bool, generation uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	hedgeMode, ok = c.hedgeMode[account]
	return hedgeMode, ok, c.generations[account]
}

// set keeps the mode a lookup started at generation fetched, unless the account's mode was forgotten since
func (c *positionModeCache) set(account string, generation uint64, hedgeMode bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.generations[account] != generation {
		return
	}
	if c.hedgeMode == nil {
		c.hedgeMode = make(map[string]bool)
	}
	c.hedgeMode[account] = hedgeMode
}

// forget drops the account's cached mode and the mode of any lookup in flight
func (c *positionModeCache) forget(account string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.hedgeMode, account)
	if c.generations == nil {
		c.generations = make(map[string]uint64)
	}
	c.generations[account]++
}

// orderModificationLocks serialises the modifications of each order, so a modification looks the order up only once any
// other modification of it has finished, and finds an order another replaced closed rather than replacing it again. An
// order's entry is kept only while a modification holds or waits for its lock
type orderModificationLocks struct {
	mu    sync.Mutex
	locks map[orderModificationKey]*orderModificationLock
}

// orderModificationKey names the order a modification changes: its account on its product, as productAccount keys it,
// the asset keying its product, as wsProduct gives it, so a USDC-settled order named as USDT-M or USDC-M takes one
// lock, and its order ID, which modifiedOrderID resolves however the modification names the order
type orderModificationKey struct {
	account string
	asset   asset.Item
	orderID uint64
}

// orderModificationLock is the lock of one order: held is full while a modification holds it, and holders counts the
// modifications holding or waiting for it
type orderModificationLock struct {
	held    chan struct{}
	holders int
}

// lock waits until no other modification holds k's lock, or until ctx ends, and returns the function releasing it
func (l *orderModificationLocks) lock(ctx context.Context, k orderModificationKey) (unlock func(), err error) {
	l.mu.Lock()
	entry, ok := l.locks[k]
	if !ok {
		if l.locks == nil {
			l.locks = make(map[orderModificationKey]*orderModificationLock)
		}
		entry = &orderModificationLock{held: make(chan struct{}, 1)}
		l.locks[k] = entry
	}
	entry.holders++
	l.mu.Unlock()
	leave := func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		entry.holders--
		if entry.holders == 0 {
			delete(l.locks, k)
		}
	}
	select {
	case entry.held <- struct{}{}:
	case <-ctx.Done():
		leave()
		return nil, ctx.Err()
	}
	return func() {
		<-entry.held
		leave()
	}, nil
}

// credentialsContext returns ctx carrying the credentials it names now, so every request an operation sends with it
// goes to one account although the exchange's default credentials change meanwhile
func (e *Exchange) credentialsContext(ctx context.Context) (context.Context, error) {
	creds, err := e.GetCredentials(ctx)
	if err != nil {
		return nil, err
	}
	return accounts.DeployCredentialsToContext(ctx, creds), nil
}

// productAccount returns the key of ctx's account on the product whose endpoint ePath names, by which position modes and
// order modifications are kept
func (e *Exchange) productAccount(ctx context.Context, ePath exchange.URL) (string, error) {
	creds, err := e.GetCredentials(ctx)
	if err != nil {
		return "", err
	}
	endpoint, err := e.API.Endpoints.GetURL(ePath)
	if err != nil {
		return "", err
	}
	return endpoint + " " + creds.Key, nil
}

// swapHedgeMode returns whether ctx's perpetual account, which USDT-M and USDC-M share, is in hedge mode, from the
// cache or else from Query Position Mode
func (e *Exchange) swapHedgeMode(ctx context.Context) (bool, error) {
	account, err := e.productAccount(ctx, exchange.RestUSDTMargined)
	if err != nil {
		return false, err
	}
	hedgeMode, ok, generation := e.positionModes.get(account)
	if ok {
		return hedgeMode, nil
	}
	resp, err := e.GetSwapPositionMode(ctx)
	if err != nil {
		return false, fmt.Errorf("error fetching position mode: %w", err)
	}
	e.positionModes.set(account, generation, resp.DualSidePosition.Bool())
	return resp.DualSidePosition.Bool(), nil
}

// forgetSwapPositionMode drops the cached position mode of ctx's perpetual account, so the next order looks it up
func (e *Exchange) forgetSwapPositionMode(ctx context.Context) {
	if account, err := e.productAccount(ctx, exchange.RestUSDTMargined); err == nil {
		e.positionModes.forget(account)
	}
}

// coinMarginedHedgeMode returns whether ctx's coin-M account is taken to be in hedge mode. BingX offers no coin-M
// position mode query, so an account is taken to be in hedge mode until BingX refuses an order for its position side
func (e *Exchange) coinMarginedHedgeMode(ctx context.Context) (bool, error) {
	account, err := e.productAccount(ctx, exchange.RestCoinMargined)
	if err != nil {
		return false, err
	}
	hedgeMode, ok, _ := e.coinMarginedPositionModes.get(account)
	return hedgeMode || !ok, nil
}

// recordCoinMarginedPositionMode records ctx's coin-M account as in hedge mode or one-way mode, as an order BingX
// accepted or refused for its position side shows
func (e *Exchange) recordCoinMarginedPositionMode(ctx context.Context, hedgeMode bool) {
	account, err := e.productAccount(ctx, exchange.RestCoinMargined)
	if err != nil {
		return
	}
	_, _, generation := e.coinMarginedPositionModes.get(account)
	e.coinMarginedPositionModes.set(account, generation, hedgeMode)
}

// perpetualPositionSide returns the position side and reduce only flag a perpetual order is sent with. BingX takes an
// order without a position side as one on the LONG side, so every order carries one: BOTH in one-way mode, with reduce
// only as asked, and in hedge mode the side of the position the order opens, LONG for Buy or Long and SHORT for Sell or
// Short, or with ReduceOnly the side it closes, without reduceOnly, which hedge mode refuses. The mode of the account
// USDT-M and USDC-M share is looked up, while coin-M accounts, which have no position mode query, are taken to be in
// hedge mode until BingX refuses an order for its position side
func (e *Exchange) perpetualPositionSide(ctx context.Context, a asset.Item, side order.Side, reduceOnly bool) (PositionSide, bool, error) {
	var hedgeMode bool
	var err error
	if isSwapAsset(a) {
		hedgeMode, err = e.swapHedgeMode(ctx)
	} else {
		hedgeMode, err = e.coinMarginedHedgeMode(ctx)
	}
	if err != nil {
		return "", false, err
	}
	if !hedgeMode {
		return PositionSideBoth, reduceOnly, nil
	}
	return hedgePositionSide(side, reduceOnly), false, nil
}

// hedgePositionSide returns the hedge mode position side an order trades: the side of the position it opens, or with
// reduceOnly the other side, the position it closes
func hedgePositionSide(side order.Side, reduceOnly bool) PositionSide {
	if side.IsLong() != reduceOnly {
		return PositionSideLong
	}
	return PositionSideShort
}

// isPositionModeRejection reports whether BingX refused a perpetual order, placing nothing, for a position side or
// reduce only flag the account's position mode does not take, which it reports as a parameter error naming them
func isPositionModeRejection(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Code != 109400 {
		return false
	}
	msg := strings.ToLower(apiErr.Message)
	for _, term := range []string{"positionside", "position side", "reduceonly", "reduce only", "position mode"} {
		if strings.Contains(msg, term) {
			return true
		}
	}
	return false
}

// parseOrderID converts an order ID into BingX's numeric form; an empty ID is 0, which requests leave out
func parseOrderID(orderID string) (uint64, error) {
	if orderID == "" {
		return 0, nil
	}
	id, err := strconv.ParseUint(orderID, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%w %q: %w", errInvalidOrderID, orderID, err)
	}
	return id, nil
}

// averagePrice returns the float nearest to quote over executed once each is converted to a decimal, or 0 when the
// executed quantity is not positive in decimal arithmetic
func averagePrice(quote, executed types.Number) float64 {
	divisor := executed.Decimal()
	if !divisor.IsPositive() {
		return 0
	}
	return gctmath.FloatQuotientOfDecimals(quote.Decimal(), divisor)
}

// remainingAmount returns an order's unfilled amount, in decimal arithmetic so it is as exact as BingX's amounts
func remainingAmount(original, executed types.Number) float64 {
	return max(original.Decimal().Sub(executed.Decimal()).InexactFloat64(), 0)
}

// parseLeverage returns the leverage of an order BingX reports as text such as 20X; empty text is no leverage
func parseLeverage(leverage string) (float64, error) {
	value := strings.TrimSuffix(strings.ToUpper(leverage), "X")
	if value == "" {
		return 0, nil
	}
	parsed, err := strconv.ParseFloat(value, 64)
	if err != nil {
		return 0, fmt.Errorf("%w %q", errInvalidOrderLeverage, leverage)
	}
	return parsed, nil
}

// logOrderIssue logs a value of an order that could not be converted, which leaves that value unset: a listing still
// returns the order, and a placement or modification BingX accepted is not reported as failed
func (e *Exchange) logOrderIssue(a asset.Item, orderID string, err error) {
	log.Warnf(log.ExchangeSys, "%s %s order %s: %v", e.Name, a, orderID, err)
}

// SubmitOrder submits a new order. Spot market buys spend QuoteAmount and other spot orders trade Amount, or QuoteAmount
// for a limit order without one, and a spot order sized by QuoteAmount reports the base amount BingX's reply gives,
// or the amount it executed; spot stop orders are BingX's TAKE_STOP orders, which trigger in either direction.
// Perpetual orders trade Amount, which counts contracts on coin-M, and a bare Stop or TakeProfit is placed as its limit
// form when Price is set and its market form otherwise, triggered at TriggerPrice on the price TriggerPriceType names.
// USDT-M and USDC-M trailing stops trail by TrackingValue, a price distance or a percentage, from TriggerPrice or the
// latest price, and of USDT-M and USDC-M orders only LIMIT and MARKET ones take a ClientOrderID, the others being refused
// before anything is sent. Perpetual orders carry the position side perpetualPositionSide returns, and an order BingX
// refuses for its position mode is placed once more: a USDT-M or USDC-M one after looking the mode up again, and a coin-M
// one for the other mode, as coin-M has no position mode query. Coin-M orders have no reduce only flag, so a reduce only
// coin-M order is placed on the hedge mode side it closes whichever mode the account is taken to be in: BingX accepting
// it shows hedge mode, and refusing it for its position side shows one-way mode, which cannot mark it reduce only, and
// returns an error. A perpetual order's position mode lookup and placements all go to the account of the credentials
// ctx names when it is submitted. Orders carry no margin type, so a MarginType is refused other than a spot order's
// NoMargin, as is a reduce only spot order, and are placed without a take profit, stop loss or stop entry, so
// RiskManagementModes setting any value is refused, as is a spot order's TriggerPriceType other than the last price,
// which spot stop orders trigger on. None of these orders takes a SlippageTolerance or EndTime, limit and market ones
// take no TriggerPrice, and perpetual sell stops and buy take profits trigger only as the price falls, so an order given
// one of these settings, or StopUp for such a stop or take profit, is refused before anything is sent
func (e *Exchange) SubmitOrder(ctx context.Context, s *order.Submit) (*order.SubmitResponse, error) {
	if err := s.Validate(e.GetTradingRequirements()); err != nil {
		return nil, err
	}
	if s.Leverage != 0 && s.Leverage != 1 {
		return nil, fmt.Errorf("%w: received %v, set it with SetLeverage", order.ErrSubmitLeverageNotSupported, s.Leverage)
	}
	switch {
	case s.MarginType == margin.Unset, s.AssetType == asset.Spot && s.MarginType == margin.NoMargin:
	case s.AssetType == asset.Spot:
		return nil, fmt.Errorf("%w: spot orders are not margined, received %s", margin.ErrMarginTypeUnsupported, s.MarginType)
	default:
		return nil, fmt.Errorf("%w: received %s, set it with SetMarginType", margin.ErrMarginTypeUnsupported, s.MarginType)
	}
	if s.ReduceOnly && s.AssetType == asset.Spot {
		return nil, errSpotReduceOnly
	}
	if s.RiskManagementModes != (order.RiskManagementModes{}) {
		return nil, errRiskManagementUnsupported
	}
	if s.AssetType == asset.Spot && s.TriggerPriceType != order.LastPrice {
		return nil, fmt.Errorf("%w, received %s", errSpotTriggerPriceType, s.TriggerPriceType)
	}
	switch {
	case s.SlippageTolerance != 0:
		return nil, errSlippageToleranceUnsupported
	case !s.EndTime.IsZero():
		return nil, errEndTimeUnsupported
	case s.TriggerPrice != 0 && (s.Type == order.Limit || s.Type == order.Market):
		return nil, fmt.Errorf("%w, received %v", errOrderTriggerPrice, s.TriggerPrice)
	}
	if t := resolveOrderType(s.Type, s.Price); t != s.Type {
		// The response reports the type placed, which later reads of the order report
		resolved := *s
		resolved.Type = t
		s = &resolved
	}
	switch s.AssetType {
	case asset.Spot:
		return e.submitSpotOrder(ctx, s)
	case asset.USDTMarginedFutures, asset.USDCMarginedFutures, asset.CoinMarginedFutures:
		sellStop := s.Side.IsShort() && (s.Type == order.StopLimit || s.Type == order.StopMarket)
		buyTakeProfit := s.Side.IsLong() && (s.Type == order.TakeProfit || s.Type == order.TakeProfitMarket)
		// StopDown is the zero value, so only a rise can be told from a direction left unset
		if s.StopDirection == order.StopUp && (sellStop || buyTakeProfit) {
			return nil, fmt.Errorf("%w: a %s %s order triggers as the price falls", errStopDirectionUnsupported, s.Side, s.Type)
		}
	default:
		return nil, fmt.Errorf("%w: %s", asset.ErrNotSupported, s.AssetType)
	}
	ctx, err := e.credentialsContext(ctx)
	if err != nil {
		return nil, err
	}
	if isSwapAsset(s.AssetType) {
		return e.submitSwapOrder(ctx, s)
	}
	return e.submitCoinMarginedOrder(ctx, s)
}

// spotOrderRequest returns the spot order a resolved submission places. A market buy spends QuoteAmount and other
// orders trade Amount, or a limit order without one QuoteAmount; priced types take Price, and stop types trigger at
// TriggerPrice
func spotOrderRequest(s *order.Submit) (*PlaceSpotOrderRequest, error) {
	side, err := formatOrderSide(s.Side)
	if err != nil {
		return nil, err
	}
	orderType, err := formatOrderType(asset.Spot, s.Type)
	if err != nil {
		return nil, err
	}
	timeInForce, err := formatTimeInForce(s.TimeInForce)
	if err != nil {
		return nil, err
	}
	req := &PlaceSpotOrderRequest{
		Symbol:           s.Pair,
		Side:             side,
		Type:             orderType,
		NewClientOrderID: s.ClientOrderID,
		TimeInForce:      timeInForce,
	}
	if orderTypeTakesPrice(orderType) {
		if s.Price <= 0 {
			return nil, order.ErrPriceMustBeSetIfLimitOrder
		}
		req.Price = s.Price
	}
	if orderTypeTakesTrigger(orderType) {
		if s.TriggerPrice <= 0 {
			return nil, errTriggerPriceRequired
		}
		req.StopPrice = s.TriggerPrice
	}
	switch {
	case orderType == OrderTypeMarket && side == SideBuy:
		req.QuoteOrderQuantity = s.QuoteAmount
	case s.Amount > 0:
		req.Quantity = s.Amount
	case orderType == OrderTypeLimit && s.Amount == 0:
		req.QuoteOrderQuantity = s.QuoteAmount
	default:
		return nil, fmt.Errorf("%w: %s orders take a base amount", order.ErrAmountIsInvalid, orderType)
	}
	return req, nil
}

// submitSpotOrder places a spot order
func (e *Exchange) submitSpotOrder(ctx context.Context, s *order.Submit) (*order.SubmitResponse, error) {
	req, err := spotOrderRequest(s)
	if err != nil {
		return nil, err
	}
	placed, err := e.PlaceSpotOrder(ctx, req)
	if err != nil {
		return nil, err
	}
	resp, err := s.DeriveSubmitResponse(placed.OrderID.String())
	if err != nil {
		return nil, err
	}
	resp.ClientOrderID = placed.ClientOrderID
	resp.Date = placed.TransactTime.Time()
	resp.LastUpdated = resp.Date
	resp.Status = order.New
	e.setPlacedOrderStatus(&resp.Status, resp.AssetType, resp.OrderID, string(placed.Status))
	if req.Quantity == 0 {
		// An order sized in the quote currency has the base amount the reply reports, which the order store settles it by
		resp.Amount = cmp.Or(placed.OriginalQuantity, placed.ExecutedQuantity).Float64()
	}
	e.reportPlacedValues(resp, req.Type, placed.Price.Float64(), placed.OriginalQuantity.Float64(), placed.StopPrice.Float64())
	resp.RemainingAmount = remainingAmount(types.Number(resp.Amount), placed.ExecutedQuantity)
	if placed.ExecutedQuantity > 0 {
		resp.Cost = placed.CumulativeQuoteQuantity.Float64()
		resp.AverageExecutedPrice = averagePrice(placed.CumulativeQuoteQuantity, placed.ExecutedQuantity)
	}
	reportExecutedPlacementNew(&resp.Status, resp.Amount, placed.ExecutedQuantity)
	return resp, nil
}

// reportPlacedValues sets a submitted order's price, trigger price and amount to the ones its placement reply reports,
// as BingX accepts a value more precise than the symbol takes and truncates it. A value the reply leaves out, or the
// order's type does not take, stays as submitted
func (e *Exchange) reportPlacedValues(resp *order.SubmitResponse, orderType OrderType, price, amount, triggerPrice float64) {
	if orderTypeTakesPrice(orderType) {
		resp.Price = cmp.Or(price, resp.Price)
	}
	if orderTypeTakesTrigger(orderType) {
		resp.TriggerPrice = cmp.Or(triggerPrice, resp.TriggerPrice)
	}
	if amount == 0 {
		return
	}
	if err := resp.AdjustBaseAmount(amount); err != nil {
		e.logOrderIssue(resp.AssetType, resp.OrderID, err)
	}
}

// setPlacedOrderStatus sets status, a submitted order's or a replacement's, to the one its placement reply reports, and
// keeps it when the reply reports none or one that cannot be converted
func (e *Exchange) setPlacedOrderStatus(status *order.Status, a asset.Item, orderID, reported string) {
	if reported == "" {
		return
	}
	converted, err := convertOrderStatus(reported)
	if err != nil {
		e.logOrderIssue(a, orderID, err)
		return
	}
	*status = converted
}

// reportExecutedPlacementNew reports an order of amount BingX finished at placement after executing any of it as New,
// for the order manager to settle from a later query: submit and modify responses carry no executed amount, and BingX's
// placement replies carry no fills
func reportExecutedPlacementNew(status *order.Status, amount float64, executed types.Number) {
	if amount > 0 && executed > 0 && status.IsInactive() {
		*status = order.New
	}
}

// perpetualOrderValues checks the values a resolved perpetual submission shares across products, including the price and
// trigger its type takes, and returns its side, type and time in force
func perpetualOrderValues(s *order.Submit) (side Side, orderType OrderType, timeInForce TimeInForce, err error) {
	if s.Amount <= 0 {
		return "", "", "", fmt.Errorf("%w: perpetual orders take a base amount", order.ErrAmountIsInvalid)
	}
	if side, err = formatOrderSide(s.Side); err != nil {
		return "", "", "", err
	}
	if orderType, err = formatOrderType(s.AssetType, s.Type); err != nil {
		return "", "", "", err
	}
	if timeInForce, err = formatTimeInForce(s.TimeInForce); err != nil {
		return "", "", "", err
	}
	if orderTypeTakesPrice(orderType) && s.Price <= 0 {
		return "", "", "", order.ErrPriceMustBeSetIfLimitOrder
	}
	if orderTypeTakesTrigger(orderType) && s.TriggerPrice <= 0 {
		return "", "", "", errTriggerPriceRequired
	}
	return side, orderType, timeInForce, nil
}

// swapOrderRequest returns the USDT-M or USDC-M order a resolved submission places
func (e *Exchange) swapOrderRequest(ctx context.Context, s *order.Submit) (*SwapOrderRequest, error) {
	side, orderType, timeInForce, err := perpetualOrderValues(s)
	if err != nil {
		return nil, err
	}
	// Checked here as well as on placement, so a refused order sends no position mode lookup either
	if err := swapTradeCheckClientOrderID(orderType, s.ClientOrderID); err != nil {
		return nil, err
	}
	req := &SwapOrderRequest{
		Symbol:        s.Pair,
		Type:          orderType,
		Side:          side,
		Quantity:      s.Amount,
		ClientOrderID: s.ClientOrderID,
		TimeInForce:   timeInForce,
	}
	if orderTypeTakesPrice(orderType) {
		req.Price = s.Price
	}
	if orderTypeTakesTrigger(orderType) {
		req.StopPrice = s.TriggerPrice
	}
	if orderType == OrderTypeTrailingStopMarket {
		if s.TrackingValue <= 0 {
			return nil, errTrailingValueRequired
		}
		switch s.TrackingMode {
		case order.Distance:
			req.Price = s.TrackingValue
		case order.Percentage:
			// BingX takes the rate as a fraction
			req.PriceRate = s.TrackingValue / 100
		default:
			return nil, fmt.Errorf("%w: trailing stops trail by a distance or a percentage", order.ErrUnknownTrackingMode)
		}
		req.ActivationPrice = s.TriggerPrice
	}
	if orderTypeTakesTrigger(orderType) || orderType == OrderTypeTrailingStopMarket {
		if req.WorkingType, err = formatWorkingType(s.TriggerPriceType); err != nil {
			return nil, err
		}
	}
	if req.PositionSide, req.ReduceOnly, err = e.perpetualPositionSide(ctx, asset.USDTMarginedFutures, s.Side, s.ReduceOnly); err != nil {
		return nil, err
	}
	return req, nil
}

// submitSwapOrder places a USDT-M or USDC-M order, once more after looking the position mode up again when BingX
// refuses it for the mode, which a change made elsewhere leaves stale in the cache
func (e *Exchange) submitSwapOrder(ctx context.Context, s *order.Submit) (*order.SubmitResponse, error) {
	req, err := e.swapOrderRequest(ctx, s)
	if err != nil {
		return nil, err
	}
	placed, err := e.PlaceSwapOrder(ctx, req)
	if isPositionModeRejection(err) {
		e.forgetSwapPositionMode(ctx)
		if req, err = e.swapOrderRequest(ctx, s); err != nil {
			return nil, err
		}
		placed, err = e.PlaceSwapOrder(ctx, req)
	}
	if err != nil {
		return nil, err
	}
	resp, err := s.DeriveSubmitResponse(placed.OrderID.String())
	if err != nil {
		return nil, err
	}
	resp.ClientOrderID = placed.ClientOrderID
	if orderTypeTrails(req.Type) {
		// Reported as swapOrderDetail reports a trailing order, as the order manager hands the price it stores to a
		// modification without one, which takes a trailing order's price as its trailing distance
		resp.Price = 0
		resp.TriggerPrice = cmp.Or(placed.ActivationPrice.Float64(), resp.TriggerPrice)
	}
	e.reportPlacedValues(resp, req.Type, placed.Price.Float64(), placed.Quantity.Float64(), placed.StopPrice.Float64())
	resp.Status = order.New
	e.setPlacedOrderStatus(&resp.Status, resp.AssetType, resp.OrderID, placed.Status)
	resp.RemainingAmount = remainingAmount(types.Number(resp.Amount), placed.ExecutedQuantity)
	if placed.ExecutedQuantity > 0 {
		resp.AverageExecutedPrice = placed.AveragePrice.Float64()
		resp.Cost = placed.AveragePrice.Decimal().Mul(placed.ExecutedQuantity.Decimal()).InexactFloat64()
	}
	reportExecutedPlacementNew(&resp.Status, resp.Amount, placed.ExecutedQuantity)
	return resp, nil
}

// coinMarginedOrderRequest returns the coin-M order a resolved submission places
func (e *Exchange) coinMarginedOrderRequest(ctx context.Context, s *order.Submit) (*PlaceCoinMarginedOrderRequest, error) {
	side, orderType, timeInForce, err := perpetualOrderValues(s)
	if err != nil {
		return nil, err
	}
	req := &PlaceCoinMarginedOrderRequest{
		Symbol:        s.Pair,
		Type:          orderType,
		Side:          side,
		Quantity:      s.Amount,
		ClientOrderID: s.ClientOrderID,
		TimeInForce:   timeInForce,
	}
	if orderTypeTakesPrice(orderType) {
		req.Price = s.Price
	}
	if orderTypeTakesTrigger(orderType) {
		req.StopPrice = s.TriggerPrice
		if req.WorkingType, err = formatWorkingType(s.TriggerPriceType); err != nil {
			return nil, err
		}
	}
	if s.ReduceOnly {
		// Coin-M orders have no reduceOnly parameter, so only a hedge mode position side can mark an order as closing,
		// and a cached one-way mode may be stale
		req.PositionSide = hedgePositionSide(s.Side, true)
		return req, nil
	}
	if req.PositionSide, _, err = e.perpetualPositionSide(ctx, asset.CoinMarginedFutures, s.Side, false); err != nil {
		return nil, err
	}
	return req, nil
}

// submitCoinMarginedOrder places a coin-M order, whose reply carries no status, so the order is reported as new until
// an order event or query reports its fills. An order BingX refuses for its position side shows the account is in the
// other position mode, which it is taken to be in from then on: an ordinary order is placed once more for that mode,
// and a reduce only order, placed on its hedge mode side, returns errCoinMarginedReduceOnlyOneWay. A reduce only order
// BingX accepts shows hedge mode
func (e *Exchange) submitCoinMarginedOrder(ctx context.Context, s *order.Submit) (*order.SubmitResponse, error) {
	req, err := e.coinMarginedOrderRequest(ctx, s)
	if err != nil {
		return nil, err
	}
	placed, err := e.PlaceCoinMarginedOrder(ctx, req)
	if isPositionModeRejection(err) {
		hedgeMode := req.PositionSide == PositionSideBoth
		e.recordCoinMarginedPositionMode(ctx, hedgeMode)
		if s.ReduceOnly {
			return nil, fmt.Errorf("%w: %w", errCoinMarginedReduceOnlyOneWay, err)
		}
		req.PositionSide = PositionSideBoth
		if hedgeMode {
			req.PositionSide = hedgePositionSide(s.Side, false)
		}
		placed, err = e.PlaceCoinMarginedOrder(ctx, req)
	}
	if err != nil {
		return nil, err
	}
	if s.ReduceOnly {
		e.recordCoinMarginedPositionMode(ctx, true)
	}
	resp, err := s.DeriveSubmitResponse(placed.OrderID.String())
	if err != nil {
		return nil, err
	}
	resp.ClientOrderID = placed.ClientOrderID
	e.reportPlacedValues(resp, req.Type, placed.Price, placed.Quantity, placed.StopPrice)
	resp.Status = order.New
	return resp, nil
}

// ModifyOrder modifies an order's price, amount, trigger price or time in force. Amount is the order's desired total
// quantity, which the order manager fills with the order's original total when a modification leaves it out. A USDT-M
// LIMIT order whose amount alone is reduced is amended in place to that total. Other USDT-M orders and spot orders are
// cancelled, and once the order is closed a replacement is placed for the desired total, or the existing order's total
// without one, taking every value the modification leaves unchanged from the existing order other than its client order
// ID, which a replacement takes only from NewClientOrderID, and its sizing, as a replacement is sized in the base
// currency, a spot order placed by quote amount being replaced for a base quantity, the desired total or else the
// quantity its lookup reports; the replacement's order ID is returned. Only an order that has executed none of its
// quantity is replaced, as the order manager keeps the executed quantity and fee of the order it modifies on the
// replacement: one its lookup shows partly executed is refused before anything is cancelled, and one its cancellation
// shows executed places nothing and returns an error saying the order was cancelled. The cancellation is sent once, and
// one that fails is checked by looking the order up again. A cancellation that was refused shows it cancelled nothing,
// whether BingX refused it with an error code, an HTTP 4xx status without one turned it away, as a firewall or rate
// limit page does, or it was never sent, as when the rate limiter refuses a wait past the context's deadline: a filled
// order returns an error saying it executed, one closed otherwise an error saying it is no longer open, and any other
// the cancellation's error, each placing nothing. A cancellation without an answer showing its outcome, such as one
// that timed out, one answered with an HTTP 5xx status without an error code, such as a gateway timeout, or one BingX
// answered with an error reporting a busy, internal or network failure, such as 109500, may have cancelled the order,
// so an order closed without executing any of its quantity is replaced, one closed after executing any returns an error
// saying it executed, and any other an error saying the outcome is unknown, as the cancellation may still land. A
// failed lookup returns both errors, the outcome being unknown. Modifications of one order run one at a time, whether
// they name it by its order ID or by its client order ID, which is looked up first, and each looks the order up by its
// order ID once its turn comes, so one waiting while another replaces the order finds it closed. An order the lookup
// shows closed, of another pair than the modification names or of a type GCT lacks, such as TRIGGER_REVERSE_MARKET, is
// refused before anything is cancelled, as is a modification changing nothing the order's type takes: a price or
// trigger price its type does not take, or an amount for a USDT-M guaranteed stop, whose quantity BingX ignores, is
// left out, and a time in force counts only for an order whose lookup shows one, as the order manager hands every
// modification the time in force it stored. BingX truncates the amount and limit price an order is placed with to the
// pair's steps, so a raise too small for the loaded steps to alter the order's own changes nothing. A replacement that
// fails after the cancellation is reported with the outcome of both. A trailing stop's price is its trailing distance,
// which replaces the price rate of one trailing by a rate, and its trigger price its activation price. A USDT-M order
// that closes a position keeps its position ID, and one whose separate isolated position its lookup does not name is
// refused before anything is cancelled, as are a trailing stop left with neither a distance nor a price rate, a
// replacement's NewClientOrderID that is the order's own or in a format BingX does not take, any for a USDT-M order
// other than a LIMIT or MARKET order, a trigger price type other than the last price for a guaranteed stop loss, a
// replacement whose limit price or quantity the steps loaded for its pair truncate to zero, unless it is a guaranteed
// stop's quantity, and one outside the quantity limits loaded for its pair or, at a limit price, the value limits,
// unless it closes a position or is a guaranteed stop. After a cancellation, BingX may still refuse an ID another order
// used. USDT-M lookups show whether an order is post-only, and any other open LIMIT order is GTC, while spot lookups
// show neither, so a replacement takes the modification's time in force, or else the one its lookup shows, or else
// BingX's default, GTC. RiskManagementModes setting any value, and a spot modification's TriggerPriceType other than
// the last price, are refused before anything is sent. Every request a modification sends goes to the account of the
// credentials ctx names when it starts. USDC-M orders are modified as USDT-M orders are, and coin-M orders cannot be
// modified. Neither an amendment nor a replacement takes a slippage tolerance, so a modification setting one is refused
// before anything is sent
func (e *Exchange) ModifyOrder(ctx context.Context, action *order.Modify) (*order.ModifyResponse, error) {
	if err := action.Validate(); err != nil {
		return nil, err
	}
	// Refused before anything is cancelled, as a replacement BingX refuses for its price leaves the order cancelled
	for _, price := range []float64{action.Price, action.TriggerPrice} {
		if price < 0 || math.IsNaN(price) || math.IsInf(price, 0) {
			return nil, fmt.Errorf("%w: %v", errInvalidPrice, price)
		}
	}
	if action.RiskManagementModes != (order.RiskManagementModes{}) {
		return nil, errRiskManagementUnsupported
	}
	if action.SlippageTolerance != 0 {
		return nil, errSlippageToleranceUnsupported
	}
	if action.AssetType == asset.Spot && action.TriggerPriceType != order.LastPrice {
		return nil, fmt.Errorf("%w, received %s", errSpotTriggerPriceType, action.TriggerPriceType)
	}
	var ePath exchange.URL
	switch action.AssetType {
	case asset.Spot:
		ePath = exchange.RestSpot
	case asset.USDTMarginedFutures, asset.USDCMarginedFutures:
		ePath = exchange.RestUSDTMargined
	case asset.CoinMarginedFutures:
		return nil, fmt.Errorf("%w: BingX modifies no %s orders", common.ErrFunctionNotSupported, action.AssetType)
	default:
		return nil, fmt.Errorf("%w: %s", asset.ErrNotSupported, action.AssetType)
	}
	ctx, err := e.credentialsContext(ctx)
	if err != nil {
		return nil, err
	}
	account, err := e.productAccount(ctx, ePath)
	if err != nil {
		return nil, err
	}
	orderID, err := e.modifiedOrderID(ctx, action)
	if err != nil {
		return nil, err
	}
	unlock, err := e.orderModifications.lock(ctx, orderModificationKey{account: account, asset: wsProduct(action.AssetType), orderID: orderID})
	if err != nil {
		return nil, err
	}
	defer unlock()
	if action.AssetType == asset.Spot {
		return e.replaceSpotOrder(ctx, action, orderID)
	}
	return e.amendOrReplaceSwapOrder(ctx, action, orderID)
}

// modifiedOrderID returns the order ID of the order a spot, USDT-M or USDC-M modification names: its order ID, or
// without one the order ID a lookup by its client order ID returns, so modifications naming one order either way take
// one lock
func (e *Exchange) modifiedOrderID(ctx context.Context, action *order.Modify) (uint64, error) {
	orderID, err := parseOrderID(action.OrderID)
	if err != nil || orderID != 0 {
		return orderID, err
	}
	if action.AssetType == asset.Spot {
		o, err := e.GetSpotOrderDetails(ctx, &SpotOrderDetailsRequest{Symbol: action.Pair, ClientOrderID: action.ClientOrderID})
		if err != nil {
			return 0, fmt.Errorf("error fetching order to modify: %w", err)
		}
		return uint64(o.OrderID), nil
	}
	o, err := e.GetSwapOrderDetails(ctx, action.Pair, 0, action.ClientOrderID)
	if err != nil {
		return 0, fmt.Errorf("error fetching order to modify: %w", err)
	}
	return uint64(o.OrderID), nil
}

// replacementQuantity returns the quantity a cancel-replace places: the desired total, the modification's amount or
// else the existing order's original quantity, in decimal arithmetic. An order whose executed quantity is anything but
// zero returns errModifyPartlyExecuted, as the order manager would keep its executed quantity and fee on the
// replacement
func replacementQuantity(orderID string, amount float64, original, executed types.Number) (float64, error) {
	if amount < 0 || math.IsNaN(amount) || math.IsInf(amount, 0) {
		return 0, fmt.Errorf("%w: %v", order.ErrAmountIsInvalid, amount)
	}
	if executed != 0 {
		return 0, fmt.Errorf("%w: order %s has executed %v", errModifyPartlyExecuted, orderID, executed.Float64())
	}
	total := decimal.MustFromFloat(cmp.Or(amount, original.Float64()))
	if !total.IsPositive() {
		return 0, fmt.Errorf("%w: order %s has a total of %s", order.ErrAmountIsInvalid, orderID, total)
	}
	return total.InexactFloat64(), nil
}

// cancelledReplacementQuantity returns the quantity a replacement places once the order it replaces is cancelled, as
// replacementQuantity sizes it. A cancellation reporting an executed quantity other than zero returns
// errCancelledOrderExecuted, the order being cancelled without a replacement
func cancelledReplacementQuantity(orderID string, amount float64, original, cancelled types.Number) (float64, error) {
	if cancelled != 0 {
		return 0, fmt.Errorf("%w: order %s had executed %v when cancelled, and no replacement was placed", errCancelledOrderExecuted, orderID, cancelled.Float64())
	}
	return replacementQuantity(orderID, amount, original, 0)
}

// orderOpenToModify returns an error for an order that cannot be modified, before anything is cancelled. One whose
// lookup shows it closed returns errOrderNotOpen: a failed cancellation is checked by looking the order up again, and a
// closed order could then read as one the cancellation closed and be replaced. A status that cannot be converted is
// left to that check, which places nothing for it. Any other whose type cannot be converted returns convertOrderType's
// error, as what its replacement has to carry is not known, and BingX may not place the type at all: its open orders
// page lists TRIGGER_REVERSE_MARKET for a planned reverse, which its order page leaves out
func orderOpenToModify(orderID string, orderType OrderType, status string) error {
	if converted, err := convertOrderStatus(status); err == nil && converted.IsInactive() {
		return fmt.Errorf("%w: order %s is %s", errOrderNotOpen, orderID, converted)
	}
	if _, err := convertOrderType(orderType); err != nil {
		return fmt.Errorf("order %s cannot be modified: %w", orderID, err)
	}
	return nil
}

// cancellationRefused reports whether a cancellation failed in a way showing it cancelled nothing: it was never sent, as
// when the rate limiter refuses a wait past the context's deadline, BingX replied with an error other than one
// reporting a failure that leaves the outcome unknown, or an HTTP 4xx status without a code turned it away, as a
// firewall or rate limit page does. Any other failure, such as a timeout, a lost connection or a 5xx status like a
// gateway timeout, leaves the outcome unknown
func cancellationRefused(err error) bool {
	if errors.Is(err, errRequestNotSent) {
		return true
	}
	if apiErr, ok := errors.AsType[*APIError](err); ok {
		return !apiErr.outcomeUnknown()
	}
	status, ok := badStatusCode(err)
	return ok && status >= http.StatusBadRequest && status < http.StatusInternalServerError
}

// failedCancellationExecuted returns the quantity an order to be replaced had executed when cancelled, as a lookup made
// after its cancellation failed with cancelErr reports in status and executed, or failed with lookupErr. The
// cancellation is sent once, so a refusal, as cancellationRefused reports, shows it cancelled nothing: an order the
// lookup shows filled returns errCancelledOrderExecuted, one closed otherwise errOrderNotOpen, something else having
// closed it, and any other errCancelReplaceFailed. A cancellation without an answer showing its outcome, such as one
// that timed out, one answered with an HTTP 5xx status without an error code or one BingX answered with an error
// reporting a busy, internal or network failure, may have cancelled the order: one closed without filling returns its
// executed quantity, which cancelledReplacementQuantity replaces only when zero, one filled errCancelledOrderExecuted,
// and any other errCancelOutcomeUnknown, as the cancellation may still land. A partly filled perpetual order is among
// the others, as BingX can go on reporting that status once its remainder is cancelled. A failed lookup returns
// errCancelOutcomeUnknown with both errors
func failedCancellationExecuted(orderID, status string, executed types.Number, cancelErr, lookupErr error) (types.Number, error) {
	if lookupErr != nil {
		return 0, fmt.Errorf("%w: %w: cancelling order %s failed, and so did looking it up again, so no replacement was placed: %w; %w", errCancelReplaceFailed, errCancelOutcomeUnknown, orderID, cancelErr, lookupErr)
	}
	refused := cancellationRefused(cancelErr)
	converted, err := convertOrderStatus(status)
	unknown := err != nil || converted == order.UnknownStatus
	switch {
	case unknown && refused:
		return 0, fmt.Errorf("%w: cancelling order %s was refused, and its status %q does not show whether it is still open, so no replacement was placed: %w", errCancelReplaceFailed, orderID, status, cancelErr)
	case unknown:
		return 0, fmt.Errorf("%w: %w: cancelling order %s got no answer showing its outcome, and its status %q does not show whether it was cancelled, so no replacement was placed: %w", errCancelReplaceFailed, errCancelOutcomeUnknown, orderID, status, cancelErr)
	case converted == order.Filled:
		return 0, fmt.Errorf("%w: order %s filled before it could be cancelled, and no replacement was placed: %w", errCancelledOrderExecuted, orderID, cancelErr)
	case converted.IsInactive() && refused:
		return 0, fmt.Errorf("%w: cancelling order %s was refused, and the order is %s, so no replacement was placed: %w", errOrderNotOpen, orderID, converted, cancelErr)
	case converted.IsInactive():
		return executed, nil
	case refused:
		return 0, fmt.Errorf("%w: cancelling order %s was refused, so no replacement was placed: %w", errCancelReplaceFailed, orderID, cancelErr)
	default:
		return 0, fmt.Errorf("%w: %w: cancelling order %s got no answer showing its outcome, and the order is %s, so no replacement was placed, although the cancellation may still land: %w", errCancelReplaceFailed, errCancelOutcomeUnknown, orderID, converted, cancelErr)
	}
}

// cancelSpotOrderForReplacement cancels a spot order to be replaced and returns the quantity it had executed when
// cancelled. The cancellation is sent once, so how it failed shows whether it can have cancelled the order, and one
// that fails is checked by looking the order up again, as failedCancellationExecuted sets out. A reply naming another
// pair counts as a failed lookup
func (e *Exchange) cancelSpotOrderForReplacement(ctx context.Context, pair currency.Pair, orderID NumericID) (types.Number, error) {
	// Sent once: a resend refused for an order the timed-out request cancelled would stop the replacement
	cancelled, err := e.CancelSpotOrder(request.WithRetryNotAllowed(ctx), &CancelSpotOrderRequest{Symbol: pair, OrderID: uint64(orderID)})
	if err == nil {
		return cancelled.ExecutedQuantity, nil
	}
	lookedUp, lookupErr := e.GetSpotOrderDetails(ctx, &SpotOrderDetailsRequest{Symbol: pair, OrderID: uint64(orderID)})
	if lookupErr == nil {
		lookupErr = checkOrderPair(lookedUp.OrderID, lookedUp.Symbol, pair)
	}
	if lookupErr != nil {
		return failedCancellationExecuted(orderID.String(), "", 0, err, lookupErr)
	}
	return failedCancellationExecuted(orderID.String(), string(lookedUp.Status), lookedUp.ExecutedQuantity, err, nil)
}

// spotClientOrderIDFormat and swapClientOrderIDFormat match the client order IDs BingX documents taking
var (
	spotClientOrderIDFormat = regexp.MustCompile(`^[A-Za-z0-9_]{1,40}$`)
	swapClientOrderIDFormat = regexp.MustCompile(`^[A-Za-z0-9_-]{1,40}$`)
)

// checkReplacementClientOrderID returns an error for a client order ID BingX documents refusing on a replacement, which
// is placed only once the order it replaces is cancelled: one in a format BingX does not take, or the replaced order's
// own, as each order needs a new ID, and perpetual ones ignore case
func checkReplacementClientOrderID(a asset.Item, clientOrderID, replaced string) error {
	if clientOrderID == "" {
		return nil
	}
	format, reused := swapClientOrderIDFormat, strings.EqualFold(clientOrderID, replaced)
	if a == asset.Spot {
		format, reused = spotClientOrderIDFormat, clientOrderID == replaced
	}
	if reused {
		return fmt.Errorf("%w: %q", errClientOrderIDReused, clientOrderID)
	}
	if !format.MatchString(clientOrderID) {
		return fmt.Errorf("%w: %q", errInvalidClientOrderID, clientOrderID)
	}
	return nil
}

// truncatedModification returns a modification with its amount, and its price if the order's type takes one, truncated to
// the steps last loaded for the pair, as BingX truncates those of an order it places, to show whether it changes the
// order. It is for comparison only and is never sent. A raise that truncates to no more than the order's own value
// becomes that value, and a reduction that truncates to zero stays as given, being a change for checkReplacementSize or
// BingX to judge. Nothing is truncated for a pair without loaded limits
func (e *Exchange) truncatedModification(a asset.Item, action *order.Modify, orderType OrderType, amount, price types.Number) *order.Modify {
	loaded, err := e.GetOrderExecutionLimits(a, action.Pair)
	if err != nil {
		return action
	}
	truncate := func(value, own float64, floor func(float64) float64) float64 {
		if value >= own {
			// A raise that truncates to the order's own value, or to less when that is between two steps, changes nothing
			return max(own, floor(value))
		}
		return cmp.Or(floor(value), value)
	}
	truncated := *action
	// replacementQuantity refuses an amount that is not a positive number
	if action.Amount > 0 && !math.IsInf(action.Amount, 1) {
		truncated.Amount = truncate(action.Amount, amount.Float64(), loaded.FloorAmountToStepIncrement)
	}
	if orderTypeTakesPrice(orderType) {
		truncated.Price = truncate(action.Price, price.Float64(), loaded.FloorPriceToStepIncrement)
	}
	return &truncated
}

// checkReplacementSize returns an error for a replacement BingX would refuse for its size, as it is placed only once
// the order it replaces is cancelled: one whose quantity or price truncates to zero, or, with limited set, whose
// quantity or value at its price is outside the pair's limits. A zero price, for an order that takes none, is not
// checked, nor is a zero quantity without limited set, for an order whose quantity BingX ignores. The steps and limits
// are those last loaded for the pair, and a pair without any is left to BingX
func (e *Exchange) checkReplacementSize(a asset.Item, pair currency.Pair, quantity, price float64, limited bool) error {
	loaded, err := e.GetOrderExecutionLimits(a, pair)
	if err != nil {
		return nil //nolint:nilerr // No limits are loaded for the pair
	}
	// BingX truncates decimals past the pair's steps, so what is left has to be within the limits
	truncatedQuantity := loaded.FloorAmountToStepIncrementDecimal(decimal.MustFromFloat(quantity))
	if quantity > 0 && truncatedQuantity.IsZero() {
		return fmt.Errorf("%w: %v truncates to zero", limits.ErrAmountBelowMin, quantity)
	}
	truncatedPrice := loaded.FloorPriceToStepIncrement(price)
	if price > 0 && truncatedPrice == 0 {
		return fmt.Errorf("%w: %v truncates to zero", limits.ErrPriceBelowMin, price)
	}
	if !limited {
		return nil
	}
	if truncatedQuantity.LessThan(decimal.MustFromFloat(loaded.MinimumBaseAmount)) {
		return fmt.Errorf("%w: %v is truncated to %s and the minimum is %v", limits.ErrAmountBelowMin, quantity, truncatedQuantity, loaded.MinimumBaseAmount)
	}
	if price == 0 {
		return nil
	}
	value := truncatedQuantity.Mul(decimal.MustFromFloat(truncatedPrice))
	if value.LessThan(decimal.MustFromFloat(loaded.MinNotional)) {
		return fmt.Errorf("%w: %s, while the minimum is %v", limits.ErrNotionalValue, value, loaded.MinNotional)
	}
	if loaded.MaximumQuoteAmount > 0 && value.GreaterThan(decimal.MustFromFloat(loaded.MaximumQuoteAmount)) {
		return fmt.Errorf("%w: %s, while the maximum is %v", errReplacementAboveMaximum, value, loaded.MaximumQuoteAmount)
	}
	return nil
}

// replaceSpotOrder cancels spot order orderID, the order a modification names, and then places its replacement
func (e *Exchange) replaceSpotOrder(ctx context.Context, action *order.Modify, orderID uint64) (*order.ModifyResponse, error) {
	timeInForce, err := formatTimeInForce(action.TimeInForce)
	if err != nil {
		return nil, err
	}
	existing, err := e.GetSpotOrderDetails(ctx, &SpotOrderDetailsRequest{Symbol: action.Pair, OrderID: orderID})
	if err != nil {
		return nil, fmt.Errorf("error fetching order to modify: %w", err)
	}
	if err := checkOrderPair(existing.OrderID, existing.Symbol, action.Pair); err != nil {
		return nil, err
	}
	if err := orderOpenToModify(existing.OrderID.String(), existing.Type, string(existing.Status)); err != nil {
		return nil, err
	}
	if !spotModificationChanges(existing, e.truncatedModification(asset.Spot, action, existing.Type, existing.OriginalQuantity, existing.Price)) {
		return nil, fmt.Errorf("%w: order %s", errModifyNoChange, existing.OrderID)
	}
	quantity, err := replacementQuantity(existing.OrderID.String(), action.Amount, existing.OriginalQuantity, existing.ExecutedQuantity)
	if err != nil {
		return nil, err
	}
	// Checked before the cancellation, after which the replacement would be refused
	if err := checkReplacementClientOrderID(asset.Spot, action.NewClientOrderID, existing.ClientOrderID); err != nil {
		return nil, err
	}
	resp, err := action.DeriveModifyResponse()
	if err != nil {
		return nil, err
	}
	req := &PlaceSpotOrderRequest{
		Symbol:           action.Pair,
		Side:             existing.Side,
		Type:             existing.Type,
		Price:            cmp.Or(action.Price, existing.Price.Float64()),
		StopPrice:        cmp.Or(action.TriggerPrice, existing.StopPrice.Float64()),
		NewClientOrderID: action.NewClientOrderID,
		TimeInForce:      timeInForce,
	}
	if !orderTypeTakesPrice(req.Type) {
		req.Price = 0
	}
	if !orderTypeTakesTrigger(req.Type) {
		req.StopPrice = 0
	}
	if err := e.checkReplacementSize(asset.Spot, action.Pair, quantity, req.Price, true); err != nil {
		return nil, err
	}
	cancelledExecuted, err := e.cancelSpotOrderForReplacement(ctx, action.Pair, existing.OrderID)
	if err != nil {
		return nil, err
	}
	if req.Quantity, err = cancelledReplacementQuantity(existing.OrderID.String(), action.Amount, existing.OriginalQuantity, cancelledExecuted); err != nil {
		return nil, err
	}
	placed, err := e.PlaceSpotOrder(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("%w: order %s was cancelled, but placing its replacement failed: %w", errCancelReplaceFailed, existing.OrderID, err)
	}
	resp.OrderID = placed.OrderID.String()
	resp.ClientOrderID = placed.ClientOrderID
	resp.Price = placed.Price.Float64()
	resp.Amount = placed.OriginalQuantity.Float64()
	resp.TriggerPrice = placed.StopPrice.Float64()
	resp.RemainingAmount = remainingAmount(placed.OriginalQuantity, placed.ExecutedQuantity)
	resp.LastUpdated = placed.TransactTime.Time()
	var convertErr error
	if resp.Type, convertErr = convertOrderType(placed.Type); convertErr != nil {
		e.logOrderIssue(action.AssetType, resp.OrderID, convertErr)
	}
	if resp.Side, convertErr = convertOrderSide(placed.Side); convertErr != nil {
		e.logOrderIssue(action.AssetType, resp.OrderID, convertErr)
	}
	resp.Status = order.New
	e.setPlacedOrderStatus(&resp.Status, action.AssetType, resp.OrderID, string(placed.Status))
	reportExecutedPlacementNew(&resp.Status, resp.Amount, placed.ExecutedQuantity)
	return resp, nil
}

// swapModificationChanges reports whether a modification changes a USDT-M or USDC-M order's amount, and whether it
// changes anything else, leaving out what the order's type does not take: a price unless the type takes one or trails
// by it, a trigger price unless the type triggers or trails from it, a trigger price type unless the type triggers or
// trails, and an amount for a guaranteed stop, whose quantity BingX ignores. The order queries report a time in force
// only for a post-only order or an open limit order, and the order manager hands every modification the time in force
// it stored, so a time in force changes only such an order: timeInForce is the one the replacement would carry as BingX
// takes it, the modification's or else the order's, and workingType the price type it would trigger on. BingX converts
// USDT-M and USDC-M client order IDs to lower case, so a client order ID differing only in case changes nothing
func swapModificationChanges(existing *SwapOrderResponse, action *order.Modify, timeInForce TimeInForce, workingType WorkingType) (amount, other bool) {
	trails, triggers := orderTypeTrails(existing.Type), orderTypeTakesTrigger(existing.Type)
	trigger, price := existing.StopPrice, existing.Price.Float64()
	if trails {
		trigger = existing.ActivationPrice
		// An order trailing by a rate has no distance, so any distance changes it
		price, _ = swapTrailingValues(existing)
	}
	amount = !swapGuaranteedStop(existing) && action.Amount > 0 && action.Amount != existing.OriginalQuantity.Float64()
	other = (orderTypeTakesPrice(existing.Type) || trails) && action.Price > 0 && action.Price != price ||
		(triggers || trails) && (action.TriggerPrice > 0 && action.TriggerPrice != trigger.Float64() || workingType != existing.WorkingType) ||
		action.NewClientOrderID != "" && !strings.EqualFold(action.NewClientOrderID, existing.ClientOrderID)
	if timeInForce != "" {
		switch swapOrderTimeInForce(existing) {
		case order.PostOnly:
			other = other || timeInForce != TimeInForcePostOnly
		case order.GoodTillCancel:
			other = other || timeInForce != TimeInForceGoodTillCancel
		}
	}
	return amount, other
}

// swapTrailingValues returns the distance or the rate a USDT-M or USDC-M trailing order trails by, the other being zero.
// The price rate comes first, as BingX documents reporting one only for an order placed with a rate, then the order's
// price, which it documents as the distance, then the trailing stop distance. Without any of the three both are zero
func swapTrailingValues(o *SwapOrderResponse) (distance, rate float64) {
	if o.PriceRate > 0 {
		return 0, o.PriceRate.Float64()
	}
	return cmp.Or(o.Price.Float64(), o.TrailingStopDistance), 0
}

// swapGuaranteedStop reports whether a USDT-M or USDC-M order is a conditional order with a guaranteed stop, whose
// quantity BingX ignores
func swapGuaranteedStop(o *SwapOrderResponse) bool {
	return orderTypeTakesTrigger(o.Type) && (o.StopGuaranteed == StopGuaranteedTrue || o.StopGuaranteed == StopGuaranteedCutFee)
}

// spotModificationChanges reports whether a modification changes anything a spot order's type takes: a price if the
// type takes one, a trigger price if it triggers, its amount or its client order ID. Spot order queries report no time
// in force, and the order manager hands every modification the time in force it stored, so a time in force is sent only
// alongside another change
func spotModificationChanges(existing *SpotOrderDetailResponse, action *order.Modify) bool {
	return orderTypeTakesPrice(existing.Type) && action.Price > 0 && action.Price != existing.Price.Float64() ||
		orderTypeTakesTrigger(existing.Type) && action.TriggerPrice > 0 && action.TriggerPrice != existing.StopPrice.Float64() ||
		action.Amount > 0 && action.Amount != existing.OriginalQuantity.Float64() ||
		action.NewClientOrderID != "" && action.NewClientOrderID != existing.ClientOrderID
}

// swapOrderTimeInForce returns the time in force of a USDT-M or USDC-M order, which the order queries report only as
// postOnly. An open LIMIT order without it is GTC, as IOC and FOK orders never rest, while a closed or conditional
// order without it may have been placed with any time in force, which is unknown
func swapOrderTimeInForce(o *SwapOrderResponse) order.TimeInForce {
	if o.PostOnly {
		return order.PostOnly
	}
	if status, err := convertOrderStatus(o.Status); err == nil && o.Type == OrderTypeLimit && status != order.UnknownStatus && !status.IsInactive() {
		return order.GoodTillCancel
	}
	return order.UnknownTIF
}

// swapAttachedOrder returns a USDT-M or USDC-M order's attached take profit or stop loss as a request, or nil without
// one
func swapAttachedOrder(attached *SwapTakeProfitStopLossResponse) *SwapTakeProfitStopLossRequest {
	if attached.Type == "" {
		return nil
	}
	return &SwapTakeProfitStopLossRequest{
		Type:           attached.Type,
		StopPrice:      attached.StopPrice,
		Price:          attached.Price,
		WorkingType:    attached.WorkingType,
		Quantity:       attached.Quantity,
		StopGuaranteed: attached.StopGuaranteed,
	}
}

// swapOrderCloses reports whether a USDT-M or USDC-M order closes a position: a reduce only or close position order, or
// one that closes its hedge mode side
func swapOrderCloses(o *SwapOrderResponse) bool {
	return o.ReduceOnly.Bool() || o.ClosePosition.Bool() || hedgeOrderCloses(o.Type, o.Side, o.PositionSide)
}

// hedgeOrderCloses reports whether an order closes the hedge mode side it trades: a sell on the LONG side or a buy on
// the SHORT side, other than a planned reverse, which opens the other side too. BingX doesn't use its reduce only flag
// in hedge mode, so the sides alone tell. A reply without a position side, as in BingX's coin-M open orders example, may
// be of a one-way order, so only its flags tell
func hedgeOrderCloses(orderType OrderType, side Side, positionSide PositionSide) bool {
	if orderType == OrderTypeTriggerReverseMarket {
		return false
	}
	switch convertPositionSide(string(positionSide)) {
	case PositionSideLong:
		return side == SideSell
	case PositionSideShort:
		return side == SideBuy
	default:
		return false
	}
}

// cancelSwapOrderForReplacement cancels a USDT-M or USDC-M order to be replaced and returns the quantity it had
// executed when cancelled. CancelSwapOrder sends the cancellation once, so how it failed shows whether it can have
// cancelled the order, and one that fails is checked by looking the order up again, as failedCancellationExecuted sets
// out. A reply naming another pair counts as a failed lookup
func (e *Exchange) cancelSwapOrderForReplacement(ctx context.Context, pair currency.Pair, orderID NumericID) (types.Number, error) {
	cancelled, err := e.CancelSwapOrder(ctx, pair, uint64(orderID), "")
	if err == nil {
		return cancelled.ExecutedQuantity, nil
	}
	lookedUp, lookupErr := e.GetSwapOrderDetails(ctx, pair, uint64(orderID), "")
	if lookupErr == nil {
		lookupErr = checkOrderPair(lookedUp.OrderID, lookedUp.Symbol, pair)
	}
	if lookupErr != nil {
		return failedCancellationExecuted(orderID.String(), "", 0, err, lookupErr)
	}
	return failedCancellationExecuted(orderID.String(), lookedUp.Status, lookedUp.ExecutedQuantity, err, nil)
}

// amendOrReplaceSwapOrder amends USDT-M or USDC-M order orderID, the order a modification names, when it is a LIMIT
// order whose amount alone is reduced, the only amendment BingX takes, and otherwise cancels and replaces it
func (e *Exchange) amendOrReplaceSwapOrder(ctx context.Context, action *order.Modify, orderID uint64) (*order.ModifyResponse, error) {
	existing, err := e.GetSwapOrderDetails(ctx, action.Pair, orderID, "")
	if err != nil {
		return nil, fmt.Errorf("error fetching order to modify: %w", err)
	}
	if err := checkOrderPair(existing.OrderID, existing.Symbol, action.Pair); err != nil {
		return nil, err
	}
	if err := orderOpenToModify(existing.OrderID.String(), existing.Type, existing.Status); err != nil {
		return nil, err
	}
	timeInForce := cmp.Or(action.TimeInForce, swapOrderTimeInForce(existing))
	formattedTimeInForce, err := formatTimeInForce(timeInForce)
	if err != nil {
		return nil, err
	}
	trails := orderTypeTrails(existing.Type)
	workingType := existing.WorkingType
	// LastPrice is the price type's zero value, so only another price type shows the modification asks for a change
	if action.TriggerPriceType != order.LastPrice && (orderTypeTakesTrigger(existing.Type) || trails) {
		if workingType, err = formatWorkingType(action.TriggerPriceType); err != nil {
			return nil, err
		}
	}
	// The limits are loaded for the asset the pair settles in, whichever of the two the modification names
	settles := swapCurrencyAsset(action.Pair.Quote.String())
	truncated := e.truncatedModification(settles, action, existing.Type, existing.OriginalQuantity, existing.Price)
	changesAmount, changesOther := swapModificationChanges(existing, truncated, formattedTimeInForce, workingType)
	if !changesAmount && !changesOther {
		return nil, fmt.Errorf("%w: order %s", errModifyNoChange, existing.OrderID)
	}
	resp, err := action.DeriveModifyResponse()
	if err != nil {
		return nil, err
	}
	if existing.Type == OrderTypeLimit && !changesOther && action.Amount < existing.OriginalQuantity.Float64() {
		amended, err := e.ModifySwapOrder(ctx, &ModifySwapOrderRequest{Symbol: action.Pair, OrderID: uint64(existing.OrderID), Quantity: action.Amount})
		if err != nil {
			return nil, err
		}
		resp.OrderID = amended.OrderID.String()
		resp.ClientOrderID = amended.ClientOrderID
		resp.Amount = amended.Quantity
		resp.Price = existing.Price.Float64()
		resp.TriggerPrice = 0
		resp.RemainingAmount = remainingAmount(types.Number(amended.Quantity), existing.ExecutedQuantity)
		resp.TimeInForce = swapOrderTimeInForce(existing)
		resp.Type = order.Limit
		if resp.Side, err = convertOrderSide(existing.Side); err != nil {
			e.logOrderIssue(action.AssetType, resp.OrderID, err)
		}
		// The status stays unset, as BingX's reply has none and the order may have filled or closed since the lookup, which
		// the order manager may already know from the order's websocket events
		return resp, nil
	}
	amount, guaranteed := action.Amount, swapGuaranteedStop(existing)
	if guaranteed {
		amount = 0
	}
	quantity, err := replacementQuantity(existing.OrderID.String(), amount, existing.OriginalQuantity, existing.ExecutedQuantity)
	if err != nil {
		return nil, err
	}
	// Checked before the cancellation, after which the replacement would be refused
	if workingType != WorkingTypeContractPrice && guaranteed && (existing.Type == OrderTypeStop || existing.Type == OrderTypeStopMarket) {
		return nil, fmt.Errorf("%w: order %s", errGuaranteedStopPriceType, existing.OrderID)
	}
	if err := swapTradeCheckClientOrderID(existing.Type, action.NewClientOrderID); err != nil {
		return nil, err
	}
	if err := checkReplacementClientOrderID(action.AssetType, action.NewClientOrderID, existing.ClientOrderID); err != nil {
		return nil, err
	}
	closes := swapOrderCloses(existing)
	if existing.PositionID == 0 && closes {
		// Closing a separate isolated position needs its ID, and a replacement refused for the lack of it would leave
		// the order cancelled
		marginType, err := e.GetSwapMarginType(ctx, action.Pair)
		if err != nil {
			return nil, fmt.Errorf("error fetching margin type of order to modify: %w", err)
		}
		if marginType.MarginType == MarginTypeSeparateIsolated {
			return nil, fmt.Errorf("%w: order %s closes a separate isolated position its lookup did not name", errSwapPositionIDRequired, existing.OrderID)
		}
	}
	closePosition := existing.ClosePosition.Bool()
	req := &SwapOrderRequest{
		Symbol:       action.Pair,
		Type:         existing.Type,
		Side:         existing.Side,
		PositionSide: existing.PositionSide,
		// Hedge mode orders and close position orders take no reduce only flag
		ReduceOnly:      existing.ReduceOnly.Bool() && existing.PositionSide == PositionSideBoth && !closePosition,
		WorkingType:     workingType,
		StopLoss:        swapAttachedOrder(&existing.StopLoss),
		TakeProfit:      swapAttachedOrder(&existing.TakeProfit),
		ClientOrderID:   action.NewClientOrderID,
		TimeInForce:     formattedTimeInForce,
		ClosePosition:   closePosition,
		ActivationPrice: existing.ActivationPrice.Float64(),
		StopGuaranteed:  existing.StopGuaranteed,
	}
	if closes {
		// BingX needs a position ID only to close a separate isolated position, while lookups report one for other
		// orders too
		req.PositionID = uint64(existing.PositionID)
	}
	if orderTypeTakesPrice(req.Type) {
		req.Price = cmp.Or(action.Price, existing.Price.Float64())
	}
	switch {
	case trails:
		req.ActivationPrice = cmp.Or(action.TriggerPrice, existing.ActivationPrice.Float64())
		// An order trails by a distance or by a rate, and a distance given replaces either
		if req.Price, req.PriceRate = swapTrailingValues(existing); action.Price > 0 {
			req.Price, req.PriceRate = action.Price, 0
		}
		if req.Price == 0 && req.PriceRate == 0 {
			return nil, fmt.Errorf("%w: order %s is reported with neither a distance nor a rate, and the modification sets no distance", errTrailingValueRequired, existing.OrderID)
		}
	case orderTypeTakesTrigger(req.Type):
		req.StopPrice = cmp.Or(action.TriggerPrice, existing.StopPrice.Float64())
	}
	checkedQuantity, checkedPrice := quantity, req.Price
	if guaranteed {
		checkedQuantity = 0 // BingX ignores it
	}
	if trails {
		checkedPrice = 0 // The order's price is the distance it trails by
	}
	// BingX sets its minimums for orders that open a position
	if err := e.checkReplacementSize(settles, action.Pair, checkedQuantity, checkedPrice, !closes && !guaranteed); err != nil {
		return nil, err
	}
	cancelledExecuted, err := e.cancelSwapOrderForReplacement(ctx, action.Pair, existing.OrderID)
	if err != nil {
		return nil, err
	}
	if req.Quantity, err = cancelledReplacementQuantity(existing.OrderID.String(), amount, existing.OriginalQuantity, cancelledExecuted); err != nil {
		return nil, err
	}
	placed, err := e.PlaceSwapOrder(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("%w: order %s was cancelled, but placing its replacement failed: %w", errCancelReplaceFailed, existing.OrderID, err)
	}
	resp.OrderID = placed.OrderID.String()
	resp.ClientOrderID = placed.ClientOrderID
	// As for a submitted order, a value the reply leaves out is reported as requested
	resp.Price = req.Price
	if orderTypeTakesPrice(req.Type) {
		resp.Price = cmp.Or(placed.Price.Float64(), req.Price)
	}
	resp.Amount = cmp.Or(placed.Quantity.Float64(), req.Quantity)
	resp.TriggerPrice = req.StopPrice
	if orderTypeTakesTrigger(req.Type) {
		resp.TriggerPrice = cmp.Or(placed.StopPrice.Float64(), req.StopPrice)
	}
	if orderTypeTrails(req.Type) {
		// Reported as swapOrderDetail reports a trailing order, whose price is a trailing distance
		resp.Price = 0
		resp.TriggerPrice = cmp.Or(placed.ActivationPrice.Float64(), req.ActivationPrice)
	}
	resp.RemainingAmount = remainingAmount(types.Number(resp.Amount), placed.ExecutedQuantity)
	resp.TimeInForce = timeInForce
	resp.Status = order.New
	e.setPlacedOrderStatus(&resp.Status, action.AssetType, resp.OrderID, placed.Status)
	reportExecutedPlacementNew(&resp.Status, resp.Amount, placed.ExecutedQuantity)
	if resp.Type, err = convertOrderType(placed.Type); err != nil {
		e.logOrderIssue(action.AssetType, resp.OrderID, err)
	}
	if resp.Side, err = convertOrderSide(placed.Side); err != nil {
		e.logOrderIssue(action.AssetType, resp.OrderID, err)
	}
	return resp, nil
}

// CancelOrder cancels an order by its order ID, or by its client order ID without one
func (e *Exchange) CancelOrder(ctx context.Context, o *order.Cancel) error {
	if err := o.Validate(o.PairAssetRequired()); err != nil {
		return err
	}
	orderID, err := parseOrderID(o.OrderID)
	if err != nil {
		return err
	}
	if orderID == 0 && o.ClientOrderID == "" {
		return order.ErrOrderIDNotSet
	}
	clientOrderID := o.ClientOrderID
	if orderID != 0 {
		// The order ID identifies the order alone, as BingX takes either
		clientOrderID = ""
	}
	switch o.AssetType {
	case asset.Spot:
		_, err = e.CancelSpotOrder(ctx, &CancelSpotOrderRequest{Symbol: o.Pair, OrderID: orderID, ClientOrderID: clientOrderID})
	case asset.USDTMarginedFutures, asset.USDCMarginedFutures:
		_, err = e.CancelSwapOrder(ctx, o.Pair, orderID, clientOrderID)
	case asset.CoinMarginedFutures:
		_, err = e.CancelCoinMarginedOrder(ctx, o.Pair, orderID, clientOrderID)
	default:
		return fmt.Errorf("%w: %s", asset.ErrNotSupported, o.AssetType)
	}
	return err
}

// batchCancelGroup holds the orders of one pair a batch cancellation names, by order ID or by client order ID
type batchCancelGroup struct {
	pair           currency.Pair
	orderIDs       []uint64
	clientOrderIDs []string
}

// CancelBatchOrders cancels orders of one asset and pair in one request, as each of BingX's batch cancellations takes
// one symbol: spot orders, whose request reports each order's outcome, and USDT-M or USDC-M orders, at most ten by
// order ID and ten by client order ID. BingX has no coin-M batch cancellation, so coin-M orders are refused. Each
// order's status is its cancelled status or why its cancellation failed, keyed by the ID it was requested with; a
// failed request's error is returned with the response. Cancellations whose Type is order.TWAP or order.OCO are refused
// too, as BingX cancels TWAP orders and OCO order lists one at a time on endpoints of their own
func (e *Exchange) CancelBatchOrders(ctx context.Context, cancels []order.Cancel) (*order.CancelBatchResponse, error) {
	if len(cancels) == 0 {
		return nil, order.ErrCancelOrderIsNil
	}
	a := cancels[0].AssetType
	switch a {
	case asset.Spot, asset.USDTMarginedFutures, asset.USDCMarginedFutures:
	case asset.CoinMarginedFutures:
		return nil, fmt.Errorf("%w: BingX has no %s batch cancellation", common.ErrFunctionNotSupported, a)
	default:
		return nil, fmt.Errorf("%w: %s", asset.ErrNotSupported, a)
	}
	g := &batchCancelGroup{pair: cancels[0].Pair}
	for i := range cancels {
		c := &cancels[i]
		if c.AssetType != a {
			return nil, errBatchCancelMixedAssets
		}
		if c.Type == order.TWAP || c.Type == order.OCO {
			return nil, fmt.Errorf("%w: BingX has no %s batch cancellation", common.ErrFunctionNotSupported, c.Type)
		}
		if c.Pair.IsEmpty() {
			return nil, currency.ErrCurrencyPairEmpty
		}
		if !c.Pair.Equal(g.pair) {
			return nil, errBatchCancelMixedPairs
		}
		orderID, err := parseOrderID(c.OrderID)
		if err != nil {
			return nil, err
		}
		if orderID == 0 && c.ClientOrderID == "" {
			return nil, order.ErrOrderIDNotSet
		}
		if orderID != 0 {
			g.orderIDs = append(g.orderIDs, orderID)
		} else {
			g.clientOrderIDs = append(g.clientOrderIDs, c.ClientOrderID)
		}
	}
	if isSwapAsset(a) {
		if err := swapTradeCheckListLength("order IDs", len(g.orderIDs), swapTradeBatchCancelLimit); err != nil {
			return nil, err
		}
		if err := swapTradeCheckListLength("client order IDs", len(g.clientOrderIDs), swapTradeBatchCancelLimit); err != nil {
			return nil, err
		}
	}
	resp := &order.CancelBatchResponse{Status: make(map[string]string, len(cancels))}
	if a == asset.Spot {
		return resp, e.cancelSpotBatch(ctx, g, resp)
	}
	return resp, e.cancelSwapBatch(ctx, g.pair, g.orderIDs, g.clientOrderIDs, resp)
}

// recordBatchRequestError records a whole cancellation request's error as the status of each order it covered, and
// returns it naming them
func recordBatchRequestError(resp *order.CancelBatchResponse, keys []string, err error) error {
	for _, k := range keys {
		resp.Status[k] = err.Error()
	}
	return fmt.Errorf("error cancelling orders %v: %w", keys, err)
}

// recordMissingBatchResults records the orders a cancellation reply left out as missing from it
func recordMissingBatchResults(resp *order.CancelBatchResponse, keys []string) {
	for _, k := range keys {
		if _, ok := resp.Status[k]; !ok {
			resp.Status[k] = errBatchCancelResultMissing.Error()
		}
	}
}

// batchKeys returns the status keys of a batch's order IDs followed by its client order IDs
func batchKeys(orderIDs []uint64, clientOrderIDs []string) []string {
	keys := make([]string, 0, len(orderIDs)+len(clientOrderIDs))
	for _, id := range orderIDs {
		keys = append(keys, strconv.FormatUint(id, 10))
	}
	return append(keys, clientOrderIDs...)
}

// cancelSpotBatch cancels a pair's spot orders in one request, which reports the orders cancelled and, as process=1
// asks, those it could not cancel instead of failing them all
func (e *Exchange) cancelSpotBatch(ctx context.Context, g *batchCancelGroup, resp *order.CancelBatchResponse) error {
	keys := batchKeys(g.orderIDs, g.clientOrderIDs)
	cancelled, err := e.CancelSpotBatchOrders(ctx, &CancelSpotBatchOrdersRequest{Symbol: g.pair, Process: true, OrderIDs: g.orderIDs, ClientOrderIDs: g.clientOrderIDs})
	if err != nil {
		return recordBatchRequestError(resp, keys, err)
	}
	clientOrderIDs := make(map[string]bool, len(g.clientOrderIDs))
	for _, id := range g.clientOrderIDs {
		clientOrderIDs[id] = true
	}
	for i := range cancelled.Orders {
		o := &cancelled.Orders[i]
		k := o.OrderID.String()
		if clientOrderIDs[o.ClientOrderID] {
			k = o.ClientOrderID
		}
		resp.Status[k] = string(o.Status)
	}
	for i := range cancelled.Fails {
		// A failure names its order by order ID alone, so one requested by client order ID is reported as missing
		if cancelled.Fails[i].OrderID != 0 {
			resp.Status[cancelled.Fails[i].OrderID.String()] = cancelled.Fails[i].Error
		}
	}
	recordMissingBatchResults(resp, keys)
	return nil
}

// cancelSwapBatch cancels up to ten of a pair's USDT-M or USDC-M orders by order ID and ten by client order ID in one
// request
func (e *Exchange) cancelSwapBatch(ctx context.Context, pair currency.Pair, orderIDs []uint64, clientOrderIDs []string, resp *order.CancelBatchResponse) error {
	keys := batchKeys(orderIDs, clientOrderIDs)
	cancelled, err := e.CancelSwapBatchOrders(ctx, pair, orderIDs, clientOrderIDs)
	if err != nil {
		return recordBatchRequestError(resp, keys, err)
	}
	// BingX converts client order IDs to lower case, so the outcomes are matched to the IDs as requested
	requested := make(map[string]string, len(clientOrderIDs))
	for _, id := range clientOrderIDs {
		requested[strings.ToLower(id)] = id
	}
	statusKey := func(orderID NumericID, clientOrderID string) string {
		if id, ok := requested[strings.ToLower(clientOrderID)]; ok && clientOrderID != "" {
			return id
		}
		return orderID.String()
	}
	for i := range cancelled.Success {
		resp.Status[statusKey(cancelled.Success[i].OrderID, cancelled.Success[i].ClientOrderID)] = cancelled.Success[i].Status
	}
	for i := range cancelled.Failed {
		f := &cancelled.Failed[i]
		resp.Status[statusKey(f.OrderID, f.ClientOrderID)] = (&APIError{Code: f.ErrorCode, Message: f.ErrorMessage}).Error()
	}
	recordMissingBatchResults(resp, keys)
	return nil
}

// cancelMatchedOrders cancels the open orders a CancelAllOrders listing matched in the batches each product takes: a
// pair's spot orders in one request, its USDT-M or USDC-M orders ten a request, and coin-M orders, which BingX has no
// batch cancellation for, one a request. Each order's status is recorded by its order ID
func (e *Exchange) cancelMatchedOrders(ctx context.Context, a asset.Item, matched []order.Cancel, status map[string]string) error {
	var errs error
	if a == asset.CoinMarginedFutures {
		for i := range matched {
			errs = common.AppendError(errs, e.cancelCoinMarginedOpenOrder(ctx, &matched[i], status))
		}
		return errs
	}
	for _, pairOrders := range ordersByPair(matched) {
		size := len(pairOrders)
		if isSwapAsset(a) {
			size = swapTradeBatchCancelLimit
		}
		for batch := range slices.Chunk(pairOrders, size) {
			cancelled, err := e.CancelBatchOrders(ctx, batch)
			if cancelled != nil {
				maps.Copy(status, cancelled.Status)
			}
			errs = common.AppendError(errs, err)
		}
	}
	return errs
}

// ordersByPair groups orders by pair, in the order each pair first appears
func ordersByPair(cancels []order.Cancel) [][]order.Cancel {
	var groups [][]order.Cancel
	for i := range cancels {
		j := slices.IndexFunc(groups, func(g []order.Cancel) bool { return g[0].Pair.Equal(cancels[i].Pair) })
		if j < 0 {
			groups = append(groups, nil)
			j = len(groups) - 1
		}
		groups[j] = append(groups[j], cancels[i])
	}
	return groups
}

// cancelCoinMarginedOpenOrder cancels a coin-M order by its order ID, recording its cancelled status, or why its
// cancellation failed, and returning that error naming the order
func (e *Exchange) cancelCoinMarginedOpenOrder(ctx context.Context, c *order.Cancel, status map[string]string) error {
	orderID, err := parseOrderID(c.OrderID)
	var cancelled *CoinMarginedOrderResponse
	if err == nil {
		cancelled, err = e.CancelCoinMarginedOrder(ctx, c.Pair, orderID, "")
	}
	if err != nil {
		status[c.OrderID] = err.Error()
		return fmt.Errorf("error cancelling order %s: %w", c.OrderID, err)
	}
	status[c.OrderID] = cancelled.Status
	return nil
}

// CancelAllOrders cancels the open orders of a pair, or of every symbol when the pair is empty. A Side or Type narrows
// it to the open orders GetActiveOrders reports with that side and type, which are cancelled by order ID, as BingX's
// cancel-all endpoints take no side, and so are the USDT-M or USDC-M open orders of every symbol, as BingX's USDT-M
// Perp Futures cancel-all takes no settlement currency and would cancel the other asset's orders too; the listing and
// its cancellations go to the account of the credentials ctx names when it starts. BingX cancels by neither TimeInForce
// nor MarginType, so a TimeInForce is refused before anything is sent, as is a MarginType other than a spot order's
// NoMargin. Each order's status is its cancelled status or why its cancellation failed
func (e *Exchange) CancelAllOrders(ctx context.Context, req *order.Cancel) (order.CancelAllResponse, error) {
	if err := req.Validate(); err != nil {
		return order.CancelAllResponse{}, err
	}
	switch req.AssetType {
	case asset.Spot, asset.USDTMarginedFutures, asset.USDCMarginedFutures, asset.CoinMarginedFutures:
	default:
		return order.CancelAllResponse{}, fmt.Errorf("%w: %s", asset.ErrNotSupported, req.AssetType)
	}
	if req.TimeInForce != order.UnknownTIF || (req.MarginType != margin.Unset && (req.AssetType != asset.Spot || req.MarginType != margin.NoMargin)) {
		return order.CancelAllResponse{}, errCancelAllNarrowing
	}
	if (req.Side != order.UnknownSide && req.Side != order.AnySide) || (req.Type != order.UnknownType && req.Type != order.AnyType) || (isSwapAsset(req.AssetType) && req.Pair.IsEmpty()) {
		var err error
		if ctx, err = e.credentialsContext(ctx); err != nil {
			return order.CancelAllResponse{}, err
		}
		listing := &order.MultiOrderRequest{AssetType: req.AssetType, Side: cmp.Or(req.Side, order.AnySide), Type: cmp.Or(req.Type, order.AnyType)}
		if !req.Pair.IsEmpty() {
			listing.Pairs = currency.Pairs{req.Pair}
		}
		open, err := e.GetActiveOrders(ctx, listing)
		if err != nil {
			return order.CancelAllResponse{}, err
		}
		var cancels []order.Cancel
		for i := range open {
			// GetActiveOrders keeps orders whose side or type is unknown, which a cancellation narrowed by it leaves open
			if (listing.Side != order.AnySide && open[i].Side == order.UnknownSide) || (listing.Type != order.AnyType && open[i].Type == order.UnknownType) {
				continue
			}
			cancels = append(cancels, order.Cancel{Exchange: e.Name, OrderID: open[i].OrderID, Pair: open[i].Pair, AssetType: req.AssetType})
		}
		resp := order.CancelAllResponse{Status: make(map[string]string, len(cancels))}
		return resp, e.cancelMatchedOrders(ctx, req.AssetType, cancels, resp.Status)
	}
	resp := order.CancelAllResponse{Status: make(map[string]string)}
	switch req.AssetType {
	case asset.Spot:
		cancelled, err := e.CancelSpotOpenOrders(ctx, req.Pair)
		if err != nil {
			return resp, err
		}
		for i := range cancelled {
			resp.Add(cancelled[i].OrderID.String(), string(cancelled[i].Status))
		}
	case asset.USDTMarginedFutures, asset.USDCMarginedFutures:
		cancelled, err := e.CancelAllSwapOpenOrders(ctx, req.Pair, "")
		if err != nil {
			return resp, err
		}
		for i := range cancelled.Success {
			resp.Add(cancelled.Success[i].OrderID.String(), cancelled.Success[i].Status)
		}
		for i := range cancelled.Failed {
			f := &cancelled.Failed[i]
			resp.Add(f.OrderID.String(), (&APIError{Code: f.ErrorCode, Message: f.ErrorMessage}).Error())
		}
	case asset.CoinMarginedFutures:
		cancelled, err := e.CancelAllCoinMarginedOrders(ctx, req.Pair)
		if err != nil {
			return resp, err
		}
		for i := range cancelled.Success {
			resp.Add(cancelled.Success[i].OrderID.String(), cancelled.Success[i].Status)
		}
		for i := range cancelled.Failed {
			f := &cancelled.Failed[i]
			resp.Add(f.OrderID.String(), (&APIError{Code: int64(min(f.Code, math.MaxInt64)), Message: f.Message}).Error())
		}
	}
	return resp, nil
}

// GetOrderInfo returns an order's details. An order whose reply names another pair than the one asked for is returned as
// that pair's, and a reply whose symbol cannot be read is an error. A spot order BingX does not hold returns
// order.ErrOrderNotFound
func (e *Exchange) GetOrderInfo(ctx context.Context, orderID string, pair currency.Pair, a asset.Item) (*order.Detail, error) {
	if pair.IsEmpty() {
		return nil, currency.ErrCurrencyPairEmpty
	}
	if orderID == "" {
		return nil, order.ErrOrderIDNotSet
	}
	id, err := parseOrderID(orderID)
	if err != nil {
		return nil, err
	}
	var d order.Detail
	switch a {
	case asset.Spot:
		o, err := e.GetSpotOrderDetails(ctx, &SpotOrderDetailsRequest{Symbol: pair, OrderID: id})
		if err != nil {
			return nil, err
		}
		if pair, _, err = e.lookedUpMarket(o.Symbol, pair, a); err == nil {
			d, err = e.spotOrderDetail(o, pair)
		}
		if err != nil {
			return nil, fmt.Errorf("error converting %s order %s: %w", a, orderID, err)
		}
	case asset.USDTMarginedFutures, asset.USDCMarginedFutures:
		o, err := e.currentSwapOrder(ctx, pair, id)
		if err != nil {
			return nil, err
		}
		orderPair, orderAsset, err := e.lookedUpMarket(o.Symbol, pair, a)
		if err == nil {
			d, err = e.swapOrderDetail(o, orderPair, orderAsset)
		}
		if err != nil {
			return nil, fmt.Errorf("error converting %s order %s: %w", a, orderID, err)
		}
	case asset.CoinMarginedFutures:
		o, err := e.GetCoinMarginedOrderDetail(ctx, pair, id, "")
		if err != nil {
			return nil, err
		}
		if pair, _, err = e.lookedUpMarket(o.Symbol, pair, a); err == nil {
			d, err = e.coinMarginedOrderDetail(o, pair)
		}
		if err != nil {
			return nil, fmt.Errorf("error converting %s order %s: %w", a, orderID, err)
		}
	default:
		return nil, fmt.Errorf("%w: %s", asset.ErrNotSupported, a)
	}
	return &d, nil
}

// lookedUpMarket returns the pair and asset of an order looked up by its ID as pair and a: those two when the order's
// symbol names pair, as listings return a requested pair's orders as the requested asset, and otherwise the pair the
// symbol names and the asset holding it
func (e *Exchange) lookedUpMarket(symbol string, pair currency.Pair, a asset.Item) (currency.Pair, asset.Item, error) {
	base, quote, err := wsSplitSymbol(symbol)
	if err != nil {
		return currency.EMPTYPAIR, a, err
	}
	if strings.EqualFold(base, pair.Base.String()) && strings.EqualFold(quote, pair.Quote.String()) {
		return pair, a, nil
	}
	a = wsEventAsset(wsProduct(a), symbol)
	pair, err = e.wsAccountPair(symbol, a)
	return pair, a, err
}

// checkOrderPair returns an error for an order to modify whose looked up symbol, spelt as BTC-USDT, isn't the one
// requests for pair carry, whichever of its dashes pair is split at
func checkOrderPair(orderID NumericID, symbol string, pair currency.Pair) error {
	if !strings.EqualFold(symbol, pair.Base.String()+currency.DashDelimiter+pair.Quote.String()) {
		return fmt.Errorf("%w: order %s is of %q, not %s", errModifyPairMismatch, orderID, symbol, pair)
	}
	return nil
}

// currentSwapOrder looks up a USDT-M or USDC-M order. BingX can go on reporting a partly filled limit order as partly
// filled once its remainder is cancelled. The order is then missing from the open orders of its pair, the one its
// lookup names, and is read again in case it filled in the meantime instead, so one still reported as partly filled is
// returned as cancelled. Every request goes to the account of the credentials ctx names when it starts, as another
// account's open orders lack the order
func (e *Exchange) currentSwapOrder(ctx context.Context, pair currency.Pair, orderID uint64) (*SwapOrderResponse, error) {
	ctx, err := e.credentialsContext(ctx)
	if err != nil {
		return nil, err
	}
	o, err := e.GetSwapOrderDetails(ctx, pair, orderID, "")
	if err != nil {
		return nil, err
	}
	if status, _ := convertOrderStatus(o.Status); status != order.PartiallyFilled {
		return o, nil
	}
	if pair, _, err = e.lookedUpMarket(o.Symbol, pair, asset.USDTMarginedFutures); err != nil {
		return nil, fmt.Errorf("error reading the pair of order %d: %w", orderID, err)
	}
	open, err := e.GetSwapOpenOrders(ctx, pair, "")
	if err != nil {
		return nil, err
	}
	if slices.ContainsFunc(open, func(listed SwapOrderResponse) bool { return listed.OrderID == o.OrderID }) {
		return o, nil
	}
	if o, err = e.GetSwapOrderDetails(ctx, pair, orderID, ""); err != nil {
		return nil, err
	}
	if status, _ := convertOrderStatus(o.Status); status == order.PartiallyFilled {
		o.Status = "CANCELLED"
	}
	return o, nil
}

// spotOrderDetail converts a spot order. Values that cannot be converted are left unset and returned as the error.
// BingX reports a fee paid as negative and a rebate as positive. An executed order whose reply gives no average price
// takes its cumulative quote quantity over its executed quantity, as order events do, and an order with nothing
// executed has no average price
func (e *Exchange) spotOrderDetail(o *SpotOrderDetailResponse, pair currency.Pair) (order.Detail, error) {
	status, statusErr := convertOrderStatus(string(o.Status))
	orderType, typeErr := convertOrderType(o.Type)
	side, sideErr := convertOrderSide(o.Side)
	d := order.Detail{
		Price:                o.Price.Float64(),
		Amount:               o.OriginalQuantity.Float64(),
		TriggerPrice:         o.StopPrice.Float64(),
		AverageExecutedPrice: o.AveragePrice.Float64(),
		QuoteAmount:          o.OriginalQuoteOrderQuantity.Float64(),
		ExecutedAmount:       o.ExecutedQuantity.Float64(),
		RemainingAmount:      remainingAmount(o.OriginalQuantity, o.ExecutedQuantity),
		Cost:                 o.CumulativeQuoteQuantity.Float64(),
		CostAsset:            pair.Quote,
		Fee:                  o.Fee.Decimal().Neg().InexactFloat64(),
		FeeAsset:             o.FeeAsset,
		Exchange:             e.Name,
		OrderID:              o.OrderID.String(),
		ClientOrderID:        o.ClientOrderID,
		Type:                 orderType,
		Side:                 side,
		Status:               status,
		AssetType:            asset.Spot,
		Date:                 o.Time.Time(),
		LastUpdated:          o.UpdateTime.Time(),
		Pair:                 pair,
	}
	switch {
	case o.ExecutedQuantity <= 0:
		d.AverageExecutedPrice = 0
	case d.AverageExecutedPrice == 0:
		d.AverageExecutedPrice = averagePrice(o.CumulativeQuoteQuantity, o.ExecutedQuantity)
	}
	return d, common.AppendError(common.AppendError(statusErr, typeErr), sideErr)
}

// swapOrderDetail converts a USDT-M or USDC-M order, whose cost and fee are in its settlement currency, the pair's
// quote. BingX reports a fee paid as a negative commission and a rebate as a positive one. A trailing stop's price is
// its trailing distance, which order details hold no field for, and it triggers at its activation price. An order with
// nothing executed has no average price, although BingX's open orders example reports one. An order marked reduce only
// or close position, or closing its hedge mode side, is reduce only. Values that cannot be converted are left unset and
// returned as the error
func (e *Exchange) swapOrderDetail(o *SwapOrderResponse, pair currency.Pair, a asset.Item) (order.Detail, error) {
	status, statusErr := convertOrderStatus(o.Status)
	orderType, typeErr := convertOrderType(o.Type)
	side, sideErr := convertOrderSide(o.Side)
	leverage, leverageErr := parseLeverage(o.Leverage)
	d := order.Detail{
		TimeInForce:          swapOrderTimeInForce(o),
		ReduceOnly:           swapOrderCloses(o),
		Leverage:             leverage,
		Price:                o.Price.Float64(),
		Amount:               o.OriginalQuantity.Float64(),
		TriggerPrice:         o.StopPrice.Float64(),
		AverageExecutedPrice: o.AveragePrice.Float64(),
		ExecutedAmount:       o.ExecutedQuantity.Float64(),
		RemainingAmount:      remainingAmount(o.OriginalQuantity, o.ExecutedQuantity),
		Cost:                 o.CumulativeQuote.Float64(),
		CostAsset:            pair.Quote,
		Fee:                  o.Commission.Decimal().Neg().InexactFloat64(),
		FeeAsset:             pair.Quote,
		Exchange:             e.Name,
		OrderID:              o.OrderID.String(),
		ClientOrderID:        o.ClientOrderID,
		Type:                 orderType,
		Side:                 side,
		Status:               status,
		AssetType:            a,
		Date:                 o.Time.Time(),
		LastUpdated:          o.UpdateTime.Time(),
		Pair:                 pair,
		SettlementCurrency:   pair.Quote,
	}
	if orderTypeTrails(o.Type) {
		d.Price = 0
		d.TriggerPrice = o.ActivationPrice.Float64()
	}
	if o.ExecutedQuantity <= 0 {
		d.AverageExecutedPrice = 0
	}
	return d, common.AppendError(common.AppendError(common.AppendError(statusErr, typeErr), sideErr), leverageErr)
}

// coinMarginedOrderDetail converts a coin-M order, whose amounts count contracts and whose fee is in its margin coin,
// the pair's base. BingX reports a fee paid as a negative commission and a rebate as a positive one. Some replies send
// the order's contracts as quantity rather than origQty, and spell its status in mixed case. BingX's order history
// example sends quantity beside an origQty and an executedQty that, going by the order's fee, count its value. An order
// with nothing executed has no average price. An order marked reduce only or closing its hedge mode side is reduce
// only. Values that cannot be converted are left unset and returned as the error
func (e *Exchange) coinMarginedOrderDetail(o *CoinMarginedOrderResponse, pair currency.Pair) (order.Detail, error) {
	status, statusErr := convertCoinMarginedOrderStatus(o.Status)
	orderType, typeErr := convertOrderType(o.Type)
	side, sideErr := convertOrderSide(o.Side)
	timeInForce, timeInForceErr := convertTimeInForce(o.TimeInForce)
	leverage, leverageErr := parseLeverage(o.Leverage)
	if o.PostOnly {
		timeInForce = order.PostOnly
	}
	amount, executed := o.OriginalQuantity, o.ExecutedQuantity
	if contracts := types.Number(o.Quantity); contracts > 0 {
		if total := amount.Decimal(); total.IsPositive() {
			executed = types.Number(gctmath.FloatQuotientOfDecimals(executed.Decimal().Mul(contracts.Decimal()), total))
		}
		amount = contracts
	}
	d := order.Detail{
		TimeInForce:          timeInForce,
		ReduceOnly:           o.ReduceOnly.Bool() || hedgeOrderCloses(o.Type, o.Side, PositionSide(o.PositionSide)),
		Leverage:             leverage,
		Price:                o.Price.Float64(),
		Amount:               amount.Float64(),
		TriggerPrice:         o.StopPrice.Float64(),
		AverageExecutedPrice: o.AveragePrice.Float64(),
		ExecutedAmount:       executed.Float64(),
		RemainingAmount:      remainingAmount(amount, executed),
		Fee:                  o.Commission.Decimal().Neg().InexactFloat64(),
		FeeAsset:             pair.Base,
		Exchange:             e.Name,
		OrderID:              o.OrderID.String(),
		ClientOrderID:        o.ClientOrderID,
		Type:                 orderType,
		Side:                 side,
		Status:               status,
		AssetType:            asset.CoinMarginedFutures,
		Date:                 o.Time.Time(),
		LastUpdated:          o.UpdateTime.Time(),
		Pair:                 pair,
		SettlementCurrency:   pair.Base,
	}
	if executed <= 0 {
		d.AverageExecutedPrice = 0
	}
	errs := common.AppendError(common.AppendError(statusErr, typeErr), sideErr)
	return d, common.AppendError(common.AppendError(errs, timeInForceErr), leverageErr)
}

// appendListedOrder adds an order of a listing to orders: the pair it was requested for, or the pair its symbol names.
// An order whose symbol cannot be read is left out, and one with values that cannot be converted is kept without
// them, each with a logged warning, so one odd order does not fail the listing
func (e *Exchange) appendListedOrder(orders []order.Detail, a asset.Item, orderID string, requested currency.Pair, symbol string, convert func(currency.Pair) (order.Detail, error)) []order.Detail {
	pair := requested
	if pair.IsEmpty() {
		var err error
		if pair, err = e.wsAccountPair(symbol, a); err != nil {
			e.logOrderIssue(a, orderID, err)
			return orders
		}
	}
	d, err := convert(pair)
	if err != nil {
		e.logOrderIssue(a, orderID, err)
	}
	return append(orders, d)
}

// listingPairs returns the pairs to request orders for: the one pair requested, or every symbol in one listing when
// several or none are requested, as each request lists every symbol's orders as cheaply as one symbol's. A USDT-M or
// USDC-M history listing of every symbol requests each settlement currency swapHistorySettlements gives on its own
func listingPairs(pairs currency.Pairs) currency.Pairs {
	if len(pairs) == 1 {
		return pairs
	}
	return currency.Pairs{currency.EMPTYPAIR}
}

// GetActiveOrders returns the open orders of the requested pairs, or of every symbol when none are requested. A long
// side, such as Bid, takes the buys and a short one the sells, and a bare Stop or TakeProfit type takes its limit and
// market forms. TWAP and OCO orders, which BingX lists on endpoints of their own, are refused
func (e *Exchange) GetActiveOrders(ctx context.Context, req *order.MultiOrderRequest) (order.FilteredOrders, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	if err := checkListedOrderType(req.Type); err != nil {
		return nil, err
	}
	orders, err := e.activeOrders(ctx, req.AssetType, req.Pairs)
	if err != nil {
		return nil, err
	}
	return e.filterOrders(req, orders), nil
}

// checkListedOrderType returns an error for the TWAP and OCO orders BingX lists and cancels on endpoints of their own,
// as a listing without them would read as none being open
func checkListedOrderType(t order.Type) error {
	if t == order.TWAP || t == order.OCO {
		return fmt.Errorf("%w: BingX lists %s orders on endpoints of their own", common.ErrFunctionNotSupported, t)
	}
	return nil
}

// filterOrders applies req's filters to orders. BingX lists orders as buys and sells, so a long side, such as Bid,
// takes the buys and a short one the sells. A bare Stop or TakeProfit type also covers the limit and market forms, as
// SubmitOrder places a bare type as one or the other
func (e *Exchange) filterOrders(req *order.MultiOrderRequest, orders []order.Detail) order.FilteredOrders {
	filter := *req
	switch {
	case req.Side.IsLong():
		filter.Side = order.Buy
	case req.Side.IsShort():
		filter.Side = order.Sell
	}
	if req.Type != order.Stop && req.Type != order.TakeProfit {
		return filter.Filter(e.Name, orders)
	}
	filter.Type = order.AnyType
	return slices.DeleteFunc(filter.Filter(e.Name, orders), func(d order.Detail) bool {
		return d.Type != order.UnknownType && !d.Type.Is(req.Type)
	})
}

// activeOrders returns the open orders of asset a's pairs, or of every symbol when none are given. BingX lists the open
// orders of every USDT-M Perp Futures symbol, USDT- and USDC-settled alike, so a USDT-M or USDC-M listing for no pair
// keeps the orders whose symbol swapSymbolAsset gives asset a. A listing of several pairs' orders keeps every order, as
// the caller narrows it to the pairs it requested
func (e *Exchange) activeOrders(ctx context.Context, a asset.Item, pairs currency.Pairs) ([]order.Detail, error) {
	var orders []order.Detail
	for _, p := range listingPairs(pairs) {
		switch a {
		case asset.Spot:
			open, err := e.GetSpotOpenOrders(ctx, p)
			if err != nil {
				return nil, err
			}
			for i := range open {
				o := &open[i]
				orders = e.appendListedOrder(orders, a, o.OrderID.String(), p, o.Symbol, func(pair currency.Pair) (order.Detail, error) {
					return e.spotOrderDetail(o, pair)
				})
			}
		case asset.USDTMarginedFutures, asset.USDCMarginedFutures:
			open, err := e.GetSwapOpenOrders(ctx, p, "")
			if err != nil {
				return nil, err
			}
			for i := range open {
				o := &open[i]
				if p.IsEmpty() && len(pairs) <= 1 && swapSymbolAsset(o.Symbol) != a {
					continue
				}
				orders = e.appendListedOrder(orders, a, o.OrderID.String(), p, o.Symbol, func(pair currency.Pair) (order.Detail, error) {
					return e.swapOrderDetail(o, pair, a)
				})
			}
		case asset.CoinMarginedFutures:
			open, err := e.GetCoinMarginedOpenOrders(ctx, p)
			if err != nil {
				return nil, err
			}
			for i := range open {
				o := &open[i]
				if o.Status == "" {
					// BingX's example of the listing has an order waiting for its trigger without a status
					o.Status = "PENDING"
				}
				orders = e.appendListedOrder(orders, a, o.OrderID.String(), p, o.Symbol, func(pair currency.Pair) (order.Detail, error) {
					return e.coinMarginedOrderDetail(o, pair)
				})
			}
		default:
			return nil, fmt.Errorf("%w: %s", asset.ErrNotSupported, a)
		}
	}
	return orders, nil
}

// GetOrderHistory returns the orders of the requested pairs, or of every symbol when none are requested: those from
// FromOrderID on, itself included as BingX documents for spot alone, filtered to the request's time window, or those
// within the window, collected in windows the endpoints take (spot pages of 100 up to the 10,000th order, USDT-M and
// coin-M spans of seven days of up to 1000 orders), each split while it holds that many. Orders from FromOrderID on are
// paged: spot up to its 10,000th order, at which the history is reported truncated, and USDT-M and coin-M from the
// highest order ID each page returns until a page comes back short or adds no later order. A page full of the newest
// orders after the ID, which BingX lists coin-M's from, may leave out older ones, so the coin-M orders after the ID are
// then collected within the window instead, and without a StartTime, or on USDT-M and USDC-M, the history is reported
// truncated. The coin-M orders after the ID are also collected within a window that starts over seven days ago, as
// BingX's default of the last seven days may hold for a request from an ID; without a StartTime, older ones may then be
// missing. Without a window or an order ID, BingX's most recent orders are returned. A StartTime or EndTime at the Unix
// epoch, which common.StartEndTimeCheck counts as unset, is taken as unset. Orders dated outside the window are left
// out, as a request paging from an order ID sends BingX no window, and one without a start sends no end. USDC-M orders
// are collected as USDT-M orders are, and a USDT-M or USDC-M listing of every symbol covers the contracts settled in
// the currencies swapHistorySettlements gives. It takes and refuses sides and types as GetActiveOrders does
func (e *Exchange) GetOrderHistory(ctx context.Context, req *order.MultiOrderRequest) (order.FilteredOrders, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	if err := checkListedOrderType(req.Type); err != nil {
		return nil, err
	}
	if err := common.StartEndTimeCheck(req.StartTime, req.EndTime); err != nil && !errors.Is(err, common.ErrDateUnset) {
		return nil, err
	}
	fromID, err := parseOrderID(req.FromOrderID)
	if err != nil {
		return nil, err
	}
	if epoch := time.Unix(0, 0); req.StartTime.Equal(epoch) || req.EndTime.Equal(epoch) {
		// A window from the Unix epoch would take thousands of seven-day requests, and one to it would end before the start
		unset := *req
		if unset.StartTime.Equal(epoch) {
			unset.StartTime = time.Time{}
		}
		if unset.EndTime.Equal(epoch) {
			unset.EndTime = time.Time{}
		}
		req = &unset
	}
	if !req.StartTime.IsZero() && req.EndTime.IsZero() {
		windowed := *req
		windowed.EndTime = time.Now()
		req = &windowed
	}
	var orders []order.Detail
	for _, p := range listingPairs(req.Pairs) {
		var listed []order.Detail
		switch req.AssetType {
		case asset.Spot:
			listed, err = e.spotOrderHistory(ctx, req, p, fromID)
		case asset.USDTMarginedFutures, asset.USDCMarginedFutures:
			listed, err = e.swapOrderHistory(ctx, req, p, fromID)
		case asset.CoinMarginedFutures:
			listed, err = e.coinMarginedOrderHistory(ctx, req, p, fromID)
		default:
			return nil, fmt.Errorf("%w: %s", asset.ErrNotSupported, req.AssetType)
		}
		if err != nil {
			return nil, err
		}
		orders = append(orders, listed...)
	}
	// BingX dates orders to the millisecond, so one dated in the start's own millisecond may be from after the start
	start := req.StartTime.Truncate(time.Millisecond)
	// The filter compares whole seconds, and applies a time range only with both bounds set
	return slices.DeleteFunc(e.filterOrders(req, orders), func(d order.Detail) bool {
		return !d.Date.IsZero() && (d.Date.Before(start) || !req.EndTime.IsZero() && d.Date.After(req.EndTime))
	}), nil
}

// windowedOrders collects every order from start to end through fetch, which reports whether a window's orders were
// cut short by the endpoint's limit. A range longer than maxSpan, when set, is split into windows of maxSpan, and a
// window whose orders were cut short is halved until each part's fit. Windows share their boundary millisecond, as
// the endpoints do not document whether their bounds are inclusive, and orders fetched twice are dropped by ID
func windowedOrders[T any](start, end time.Time, maxSpan time.Duration, fetch func(start, end time.Time) ([]T, bool, error), idOf func(*T) string) ([]T, error) {
	start, end = start.Truncate(time.Millisecond), end.Truncate(time.Millisecond)
	var orders []T
	seen := make(common.Seen[string])
	var collect func(start, end time.Time) error
	collect = func(windowStart, windowEnd time.Time) error {
		if maxSpan > 0 && windowEnd.Sub(windowStart) > maxSpan {
			for spanStart := windowStart; spanStart.Before(windowEnd); spanStart = spanStart.Add(maxSpan) {
				if err := collect(spanStart, earlierTime(spanStart.Add(maxSpan), windowEnd)); err != nil {
					return err
				}
			}
			return nil
		}
		page, cutShort, err := fetch(windowStart, windowEnd)
		if err != nil {
			return err
		}
		if cutShort {
			if windowEnd.Sub(windowStart) < 2*time.Millisecond {
				return fmt.Errorf("%w: %s to %s", errOrderHistoryLimit, windowStart.UTC(), windowEnd.UTC())
			}
			middle := windowStart.Add(windowEnd.Sub(windowStart) / 2).Truncate(time.Millisecond)
			if err := collect(windowStart, middle); err != nil {
				return err
			}
			return collect(middle, windowEnd)
		}
		for i := range page {
			if !seen.CheckAndRecord(idOf(&page[i])) {
				orders = append(orders, page[i])
			}
		}
		return nil
	}
	return orders, collect(start, end)
}

// cursorOrders collects every order from an order ID on through fetch, which returns up to limit orders from the ID it
// is given, that order included or not. Each further page is fetched from the highest order ID collected, and an order
// fetched twice, as one at an inclusive cursor is, is kept once. Paging stops at a page shorter than limit, or at one
// that leaves the cursor where it was, once that page's orders are collected. Any other page that came newest first
// returns errOrderHistoryTruncated, as it may leave out older orders from the cursor on
func cursorOrders[T any](fromID uint64, limit int, fetch func(fromID uint64) ([]T, error), idOf func(*T) uint64) ([]T, error) {
	var orders []T
	seen := make(common.Seen[uint64])
	for cursor := fromID; ; {
		page, err := fetch(cursor)
		if err != nil {
			return nil, err
		}
		next := cursor
		for i := range page {
			id := idOf(&page[i])
			if !seen.CheckAndRecord(id) {
				orders = append(orders, page[i])
			}
			next = max(next, id)
		}
		if len(page) < limit || next == cursor {
			return orders, nil
		}
		if idOf(&page[0]) > idOf(&page[len(page)-1]) {
			return nil, fmt.Errorf("%w: a full page from order %d came newest first, so older orders may be missing", errOrderHistoryTruncated, cursor)
		}
		cursor = next
	}
}

// earlierTime returns the earlier of two times
func earlierTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// spotOrderPages returns a spot order history query's orders, a page of 100 at a time while pages are full, and
// whether the furthest page BingX serves was full, which may leave later orders out. BingX lists the orders updated last
// first, so an order that ends between two requests can move one already read onto the next page, where it is dropped
func (e *Exchange) spotOrderPages(ctx context.Context, req *SpotOrderHistoryRequest) ([]SpotOrderDetailResponse, bool, error) {
	var orders []SpotOrderDetailResponse
	seen := make(common.Seen[NumericID])
	for pageIndex := uint64(1); pageIndex <= spotOrderHistoryPagesPerSpan; pageIndex++ {
		page := *req
		page.PageIndex, page.PageSize = pageIndex, spotOrderHistoryPageSize
		resp, err := e.GetSpotOrderHistory(ctx, &page)
		if err != nil {
			return nil, false, err
		}
		for i := range resp {
			if !seen.CheckAndRecord(resp[i].OrderID) {
				orders = append(orders, resp[i])
			}
		}
		if len(resp) < spotOrderHistoryPageSize {
			return orders, false, nil
		}
	}
	return orders, true, nil
}

// spotOrderHistory returns a pair's spot orders, or every symbol's for an empty pair. Every request goes to the account
// of the credentials ctx names when it starts
func (e *Exchange) spotOrderHistory(ctx context.Context, req *order.MultiOrderRequest, pair currency.Pair, fromID uint64) ([]order.Detail, error) {
	ctx, err := e.credentialsContext(ctx)
	if err != nil {
		return nil, err
	}
	var history []SpotOrderDetailResponse
	if fromID != 0 || req.StartTime.IsZero() || req.EndTime.IsZero() {
		// An order ID or the most recent orders are paged without a window, which the request's filter applies
		var truncated bool
		history, truncated, err = e.spotOrderPages(ctx, &SpotOrderHistoryRequest{Symbol: pair, OrderID: fromID})
		if err == nil && truncated && fromID != 0 {
			return nil, fmt.Errorf("%w: from order %d, %d orders", errOrderHistoryTruncated, fromID, len(history))
		}
	} else {
		history, err = windowedOrders(req.StartTime, req.EndTime, 0, func(start, end time.Time) ([]SpotOrderDetailResponse, bool, error) {
			return e.spotOrderPages(ctx, &SpotOrderHistoryRequest{Symbol: pair, StartTime: start, EndTime: end})
		}, func(o *SpotOrderDetailResponse) string { return o.OrderID.String() })
	}
	if err != nil {
		return nil, err
	}
	orders := make([]order.Detail, 0, len(history))
	for i := range history {
		o := &history[i]
		orders = e.appendListedOrder(orders, asset.Spot, o.OrderID.String(), pair, o.Symbol, func(p currency.Pair) (order.Detail, error) {
			return e.spotOrderDetail(o, p)
		})
	}
	return orders, nil
}

// swapHistorySettlements returns the settlement currencies a USDT-M or USDC-M order history listing for pair asks for:
// the pair's, or for a listing of every symbol, which several requested pairs share, the quotes of the requested pairs,
// or without any the currency asset a's contracts settle in. A requested pair without a quote names no settlement, as a
// request without one lists BingX's default, USDT
func swapHistorySettlements(a asset.Item, pair currency.Pair, requested currency.Pairs) []currency.Code {
	if !pair.IsEmpty() {
		return []currency.Code{pair.Quote}
	}
	var settlements []currency.Code
	for _, p := range requested {
		if !p.Quote.IsEmpty() && !slices.ContainsFunc(settlements, p.Quote.Equal) {
			settlements = append(settlements, p.Quote)
		}
	}
	if len(settlements) == 0 {
		return []currency.Code{swapSettlementCurrency(a, currency.EMPTYPAIR)}
	}
	return settlements
}

// swapOrderHistory returns a pair's filled and cancelled USDT-M or USDC-M orders, or for an empty pair every symbol's
// settled in the currencies swapHistorySettlements gives. Every request goes to the account of the credentials ctx names
// when it starts
func (e *Exchange) swapOrderHistory(ctx context.Context, req *order.MultiOrderRequest, pair currency.Pair, fromID uint64) ([]order.Detail, error) {
	ctx, err := e.credentialsContext(ctx)
	if err != nil {
		return nil, err
	}
	var history []SwapOrderResponse
	for _, settlement := range swapHistorySettlements(req.AssetType, pair, req.Pairs) {
		var listed []SwapOrderResponse
		switch {
		case fromID != 0:
			listed, err = cursorOrders(fromID, perpetualOrderHistoryLimit, func(cursor uint64) ([]SwapOrderResponse, error) {
				return e.GetSwapOrderHistory(ctx, &SwapOrderHistoryRequest{Symbol: pair, Currency: settlement, OrderID: cursor, Limit: perpetualOrderHistoryLimit})
			}, func(o *SwapOrderResponse) uint64 { return uint64(o.OrderID) })
		case req.StartTime.IsZero() || req.EndTime.IsZero():
			listed, err = e.GetSwapOrderHistory(ctx, &SwapOrderHistoryRequest{Symbol: pair, Currency: settlement, Limit: perpetualOrderHistoryLimit})
		default:
			listed, err = windowedOrders(req.StartTime, req.EndTime, perpetualOrderHistorySpan, func(start, end time.Time) ([]SwapOrderResponse, bool, error) {
				page, err := e.GetSwapOrderHistory(ctx, &SwapOrderHistoryRequest{Symbol: pair, Currency: settlement, StartTime: start, EndTime: end, Limit: perpetualOrderHistoryLimit})
				return page, len(page) >= perpetualOrderHistoryLimit, err
			}, func(o *SwapOrderResponse) string { return o.OrderID.String() })
		}
		if err != nil {
			return nil, err
		}
		history = append(history, listed...)
	}
	orders := make([]order.Detail, 0, len(history))
	for i := range history {
		o := &history[i]
		orders = e.appendListedOrder(orders, req.AssetType, o.OrderID.String(), pair, o.Symbol, func(p currency.Pair) (order.Detail, error) {
			return e.swapOrderDetail(o, p, req.AssetType)
		})
	}
	return orders, nil
}

// coinMarginedOrderHistory returns a pair's filled and cancelled coin-M orders, or every symbol's for an empty pair.
// BingX documents the orders after an order ID as listed newest first, so when they fill a reply, a request with a time
// range is read by that range instead, with the same account's credentials, for the orders after the ID. A range that
// starts over seven days ago is read that way from the outset, as BingX documents the last seven days as the default
// without times, and does not say whether an order ID lifts it
func (e *Exchange) coinMarginedOrderHistory(ctx context.Context, req *order.MultiOrderRequest, pair currency.Pair, fromID uint64) ([]order.Detail, error) {
	ctx, err := e.credentialsContext(ctx)
	if err != nil {
		return nil, err
	}
	ranged := !req.StartTime.IsZero() && !req.EndTime.IsZero()
	byID := fromID != 0 && (!ranged || time.Since(req.StartTime) <= perpetualOrderHistorySpan)
	var history []CoinMarginedOrderResponse
	if byID {
		history, err = cursorOrders(fromID, perpetualOrderHistoryLimit, func(cursor uint64) ([]CoinMarginedOrderResponse, error) {
			return e.GetCoinMarginedOrderHistory(ctx, &CoinMarginedOrderHistoryRequest{Symbol: pair, OrderID: cursor, Limit: perpetualOrderHistoryLimit})
		}, func(o *CoinMarginedOrderResponse) uint64 { return uint64(o.OrderID) })
	}
	switch {
	case ranged && (!byID || errors.Is(err, errOrderHistoryTruncated)):
		history, err = windowedOrders(req.StartTime, req.EndTime, perpetualOrderHistorySpan, func(start, end time.Time) ([]CoinMarginedOrderResponse, bool, error) {
			page, err := e.GetCoinMarginedOrderHistory(ctx, &CoinMarginedOrderHistoryRequest{Symbol: pair, StartTime: start, EndTime: end, Limit: perpetualOrderHistoryLimit})
			return page, len(page) >= perpetualOrderHistoryLimit, err
		}, func(o *CoinMarginedOrderResponse) string { return o.OrderID.String() })
		history = slices.DeleteFunc(history, func(o CoinMarginedOrderResponse) bool { return uint64(o.OrderID) <= fromID })
	case !byID:
		history, err = e.GetCoinMarginedOrderHistory(ctx, &CoinMarginedOrderHistoryRequest{Symbol: pair, Limit: perpetualOrderHistoryLimit})
	}
	if err != nil {
		return nil, err
	}
	orders := make([]order.Detail, 0, len(history))
	for i := range history {
		o := &history[i]
		orders = e.appendListedOrder(orders, asset.CoinMarginedFutures, o.OrderID.String(), pair, o.Symbol, func(p currency.Pair) (order.Detail, error) {
			return e.coinMarginedOrderDetail(o, p)
		})
	}
	return orders, nil
}
