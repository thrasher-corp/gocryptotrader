package futures

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/common/key"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/fundingrate"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/types/decimal"
)

// SetupPositionController creates a position controller
// to track futures orders
func SetupPositionController() PositionController {
	return PositionController{
		multiPositionTrackers: make(map[key.ExchangeAssetPair]*MultiPositionTracker),
	}
}

// TrackNewOrder sets up the maps to then create a
// multi position tracker which funnels down into the
// position tracker, to then track an order's pnl
func (c *PositionController) TrackNewOrder(d *order.Detail) error {
	if c == nil {
		return fmt.Errorf("position controller %w", common.ErrNilPointer)
	}
	if d == nil {
		return errNilOrder
	}
	var err error
	d.Exchange, err = checkTrackerPrerequisitesLowerExchange(d.Exchange, d.AssetType, d.Pair)
	if err != nil {
		return err
	}
	// A bracket order is left out, as its limit rests on the order book from the start like any other
	switch d.Type {
	case order.Stop, order.StopLimit, order.StopMarket, order.TakeProfit, order.TakeProfitLimit, order.TakeProfitMarket, order.TrailingStop, order.TrailingStopLimit:
		// It changes no position until it executes
		waits := d.ExecutedAmount == 0 && d.Status != order.PartiallyFilled && d.Status != order.Filled
		if !waits && d.TriggeredOrderID != "" {
			// One that has placed an order waits until it can execute no more, as a part counted before could close the
			// position, which would then ignore the rest. Reports of the order that it placed count on their own
			waits = !d.Status.IsInactive() && (d.Amount == 0 || d.ExecutedAmount < d.Amount)
			// The order it placed carries the executions and can be reported too, so both are tracked as that order. It
			// counts for what it reports as executed, or else for its amount, as one that closes a whole position has none.
			// It takes the date of the stop's end or last update if it has one, as the stop can have been created long before it
			d = d.CopyToPointer()
			d.OrderID = d.TriggeredOrderID
			d.Amount = cmp.Or(d.ExecutedAmount, d.Amount)
			d.Date = cmp.Or(d.CloseTime, d.LastUpdated, d.Date)
		}
		if waits {
			// The order manager stores it all the same, so it still has to be an order whose executions could be tracked
			return checkOrderTrackable(d)
		}
	}
	c.m.Lock()
	defer c.m.Unlock()
	exchMap, ok := c.multiPositionTrackers[key.NewExchangeAssetPair(d.Exchange, d.AssetType, d.Pair)]
	if !ok {
		exchMap, err = SetupMultiPositionTracker(&MultiPositionTrackerSetup{
			Exchange:   d.Exchange,
			Asset:      d.AssetType,
			Pair:       d.Pair,
			Underlying: d.Pair.Base,
		})
		if err != nil {
			return err
		}
		c.multiPositionTrackers[key.NewExchangeAssetPair(d.Exchange, d.AssetType, d.Pair)] = exchMap
	}
	err = exchMap.TrackNewOrder(d)
	if err != nil {
		return err
	}
	c.updated = time.Now()
	return nil
}

// SetCollateralCurrency allows the setting of a collateral currency to all child trackers
// when using position controller for futures orders tracking
func (c *PositionController) SetCollateralCurrency(exch string, item asset.Item, pair currency.Pair, collateralCurrency currency.Code) error {
	if c == nil {
		return fmt.Errorf("position controller %w", common.ErrNilPointer)
	}
	var err error
	exch, err = checkTrackerPrerequisitesLowerExchange(exch, item, pair)
	if err != nil {
		return err
	}
	c.m.Lock()
	defer c.m.Unlock()

	tracker := c.multiPositionTrackers[key.NewExchangeAssetPair(exch, item, pair)]
	if tracker == nil {
		return fmt.Errorf("%w no open position for %v %v %v", ErrPositionNotFound, exch, item, pair)
	}
	tracker.m.Lock()
	defer tracker.m.Unlock()
	tracker.collateralCurrency = collateralCurrency
	for i := range tracker.positions {
		tracker.positions[i].m.Lock()
		tracker.positions[i].collateralCurrency = collateralCurrency
		tracker.positions[i].m.Unlock()
	}
	return nil
}

// GetPositionsForExchange returns all positions for an
// exchange, asset pair that is stored in the position controller
func (c *PositionController) GetPositionsForExchange(exch string, item asset.Item, pair currency.Pair) ([]Position, error) {
	if c == nil {
		return nil, fmt.Errorf("position controller %w", common.ErrNilPointer)
	}
	var err error
	exch, err = checkTrackerPrerequisitesLowerExchange(exch, item, pair)
	if err != nil {
		return nil, err
	}
	c.m.Lock()
	defer c.m.Unlock()
	tracker := c.multiPositionTrackers[key.NewExchangeAssetPair(exch, item, pair)]
	if tracker == nil {
		return nil, fmt.Errorf("%w no open position for %v %v %v", ErrPositionNotFound, exch, item, pair)
	}

	return tracker.GetPositions(), nil
}

// TrackFundingDetails applies funding rate details to a tracked position
func (c *PositionController) TrackFundingDetails(d *fundingrate.HistoricalRates) error {
	if c == nil {
		return fmt.Errorf("position controller %w", common.ErrNilPointer)
	}
	if d == nil {
		return fmt.Errorf("%w funding rate details", common.ErrNilPointer)
	}
	var err error
	d.Exchange, err = checkTrackerPrerequisitesLowerExchange(d.Exchange, d.Asset, d.Pair)
	if err != nil {
		return err
	}
	c.m.Lock()
	defer c.m.Unlock()
	tracker := c.multiPositionTrackers[key.NewExchangeAssetPair(d.Exchange, d.Asset, d.Pair)]
	if tracker == nil {
		return fmt.Errorf("%w no open position for %v %v %v", ErrPositionNotFound, d.Exchange, d.Asset, d.Pair)
	}
	err = tracker.TrackFundingDetails(d)
	if err != nil {
		return err
	}
	c.updated = time.Now()
	return nil
}

// LastUpdated is used for the order manager as a way of knowing
// what span of time to check for orders
func (c *PositionController) LastUpdated() (time.Time, error) {
	if c == nil {
		return time.Time{}, fmt.Errorf("position controller %w", common.ErrNilPointer)
	}
	c.m.Lock()
	defer c.m.Unlock()
	return c.updated, nil
}

// GetOpenPosition returns an open positions that matches the exchange, asset, pair
func (c *PositionController) GetOpenPosition(exch string, item asset.Item, pair currency.Pair) (*Position, error) {
	if c == nil {
		return nil, fmt.Errorf("position controller %w", common.ErrNilPointer)
	}
	var err error
	exch, err = checkTrackerPrerequisitesLowerExchange(exch, item, pair)
	if err != nil {
		return nil, err
	}
	c.m.Lock()
	defer c.m.Unlock()
	tracker := c.multiPositionTrackers[key.NewExchangeAssetPair(exch, item, pair)]
	if tracker == nil {
		return nil, fmt.Errorf("%w no open position for %v %v %v", ErrPositionNotFound, exch, item, pair)
	}
	positions := tracker.GetPositions()
	for i := range positions {
		if positions[i].Status.IsInactive() {
			continue
		}
		return &positions[i], nil
	}

	return nil, fmt.Errorf("%w no open position for %v %v %v", ErrPositionNotFound, exch, item, pair)
}

// GetAllOpenPositions returns all open positions with optional filters
func (c *PositionController) GetAllOpenPositions() ([]Position, error) {
	if c == nil {
		return nil, fmt.Errorf("position controller %w", common.ErrNilPointer)
	}
	c.m.Lock()
	defer c.m.Unlock()
	var openPositions []Position
	for _, multiPositionTracker := range c.multiPositionTrackers {
		positions := multiPositionTracker.GetPositions()
		for i := range positions {
			if positions[i].Status.IsInactive() {
				continue
			}
			openPositions = append(openPositions, positions[i])
		}
	}
	if len(openPositions) == 0 {
		return nil, ErrNoPositionsFound
	}
	return openPositions, nil
}

// UpdateOpenPositionUnrealisedPNL finds an open position from
// an exchange asset pair, then calculates the unrealisedPNL
// using the latest ticker data
func (c *PositionController) UpdateOpenPositionUnrealisedPNL(exch string, item asset.Item, pair currency.Pair, last float64, updated time.Time) (decimal.Decimal, error) {
	if c == nil {
		return decimal.Zero, fmt.Errorf("position controller %w", common.ErrNilPointer)
	}
	var err error
	exch, err = checkTrackerPrerequisitesLowerExchange(exch, item, pair)
	if err != nil {
		return decimal.Zero, err
	}
	c.m.Lock()
	defer c.m.Unlock()
	tracker := c.multiPositionTrackers[key.NewExchangeAssetPair(exch, item, pair)]
	if tracker == nil {
		return decimal.Zero, fmt.Errorf("%v %v %v %w", exch, item, pair, ErrPositionNotFound)
	}

	tracker.m.Lock()
	defer tracker.m.Unlock()
	pos := tracker.positions
	if len(pos) == 0 {
		return decimal.Zero, fmt.Errorf("%v %v %v %w", exch, item, pair, ErrPositionNotFound)
	}
	latestPos := pos[len(pos)-1]
	if latestPos.status != order.Open {
		return decimal.Zero, fmt.Errorf("%v %v %v %w", exch, item, pair, ErrPositionClosed)
	}
	err = latestPos.TrackPNLByTime(updated, last)
	if err != nil {
		return decimal.Zero, fmt.Errorf("%w for position %v %v %v", err, exch, item, pair)
	}
	latestPos.m.Lock()
	defer latestPos.m.Unlock()
	return latestPos.unrealisedPNL, nil
}

// SetupMultiPositionTracker creates a futures order tracker for a specific exchange
func SetupMultiPositionTracker(setup *MultiPositionTrackerSetup) (*MultiPositionTracker, error) {
	if setup == nil {
		return nil, errNilSetup
	}
	if setup.Exchange == "" {
		return nil, common.ErrExchangeNameNotSet
	}
	var err error
	setup.Exchange, err = checkTrackerPrerequisitesLowerExchange(setup.Exchange, setup.Asset, setup.Pair)
	if err != nil {
		return nil, err
	}
	if setup.Underlying.IsEmpty() {
		return nil, errEmptyUnderlying
	}
	if setup.ExchangePNLCalculation == nil && setup.UseExchangePNLCalculation {
		return nil, errMissingPNLCalculationFunctions
	}
	return &MultiPositionTracker{
		exchange:                   setup.Exchange,
		asset:                      setup.Asset,
		pair:                       setup.Pair,
		underlying:                 setup.Underlying,
		offlinePNLCalculation:      setup.OfflineCalculation,
		orderPositions:             make(map[string]*PositionTracker),
		useExchangePNLCalculations: setup.UseExchangePNLCalculation,
		exchangePNLCalculation:     setup.ExchangePNLCalculation,
		collateralCurrency:         setup.CollateralCurrency,
	}, nil
}

// UpdateOpenPositionUnrealisedPNL updates the pnl for the latest open position
// based on the last price and the time
func (m *MultiPositionTracker) UpdateOpenPositionUnrealisedPNL(last float64, updated time.Time) (decimal.Decimal, error) {
	m.m.Lock()
	defer m.m.Unlock()
	pos := m.positions
	if len(pos) == 0 {
		return decimal.Zero, fmt.Errorf("%v %v %v %w", m.exchange, m.asset, m.pair, ErrPositionNotFound)
	}
	latestPos := pos[len(pos)-1]
	if latestPos.status.IsInactive() {
		return decimal.Zero, fmt.Errorf("%v %v %v %w", m.exchange, m.asset, m.pair, ErrPositionClosed)
	}
	err := latestPos.TrackPNLByTime(updated, last)
	if err != nil {
		return decimal.Zero, fmt.Errorf("%w for position %v %v %v", err, m.exchange, m.asset, m.pair)
	}
	latestPos.m.Lock()
	defer latestPos.m.Unlock()
	return latestPos.unrealisedPNL, nil
}

// ClearPositionsForExchange resets positions for an
// exchange, asset, pair that has been stored
func (c *PositionController) ClearPositionsForExchange(exch string, item asset.Item, pair currency.Pair) error {
	if c == nil {
		return fmt.Errorf("position controller %w", common.ErrNilPointer)
	}
	var err error
	exch, err = checkTrackerPrerequisitesLowerExchange(exch, item, pair)
	if err != nil {
		return err
	}
	c.m.Lock()
	defer c.m.Unlock()

	tracker := c.multiPositionTrackers[key.NewExchangeAssetPair(exch, item, pair)]
	if tracker == nil {
		return fmt.Errorf("%v %v %v %w", exch, item, pair, ErrPositionNotFound)
	}

	newMPT, err := SetupMultiPositionTracker(&MultiPositionTrackerSetup{
		Exchange:                  exch,
		Asset:                     item,
		Pair:                      pair,
		Underlying:                tracker.underlying,
		OfflineCalculation:        tracker.offlinePNLCalculation,
		UseExchangePNLCalculation: tracker.useExchangePNLCalculations,
		ExchangePNLCalculation:    tracker.exchangePNLCalculation,
		CollateralCurrency:        tracker.collateralCurrency,
	})
	if err != nil {
		return err
	}
	c.multiPositionTrackers[key.NewExchangeAssetPair(exch, item, pair)] = newMPT
	return nil
}

// GetPositions returns all positions
func (m *MultiPositionTracker) GetPositions() []Position {
	if m == nil {
		return nil
	}
	m.m.Lock()
	defer m.m.Unlock()
	resp := make([]Position, len(m.positions))
	for i := range m.positions {
		resp[i] = *m.positions[i].GetStats()
	}
	slices.SortFunc(resp, func(a, b Position) int { return a.OpeningDate.Compare(b.OpeningDate) })
	return resp
}

// TrackNewOrder upserts an order to the tracker and updates position
// status and exposure. PNL is calculated separately as it requires mark prices
func (m *MultiPositionTracker) TrackNewOrder(d *order.Detail) error {
	if m == nil {
		return fmt.Errorf("multi-position tracker %w", common.ErrNilPointer)
	}
	if d == nil {
		return fmt.Errorf("order detail %w", common.ErrNilPointer)
	}
	var err error
	d.Exchange, err = checkTrackerPrerequisitesLowerExchange(d.Exchange, d.AssetType, d.Pair)
	if err != nil {
		return err
	}
	m.m.Lock()
	defer m.m.Unlock()
	if m.exchange != d.Exchange {
		return fmt.Errorf("%w received %v expected %v", errExchangeNameMismatch, d.Exchange, m.exchange)
	}
	if d.AssetType != m.asset {
		return errAssetMismatch
	}
	if tracker, ok := m.orderPositions[d.OrderID]; ok {
		// this has already been associated
		// update the tracker
		return tracker.TrackNewOrder(d, false)
	}
	if d.Amount == 0 {
		// The order adds nothing to a position yet, and one that closes before it executes would ignore its later reports
		return checkOrderTrackable(d)
	}
	if len(m.positions) > 0 {
		for i := range m.positions {
			if m.positions[i].status == order.Open && i != len(m.positions)-1 {
				return fmt.Errorf("%w %v at position %v/%v", errPositionDiscrepancy, m.positions[i], i, len(m.positions)-1)
			}
		}
		if m.positions[len(m.positions)-1].status == order.Open {
			err = m.positions[len(m.positions)-1].TrackNewOrder(d, false)
			if err != nil {
				return err
			}
			m.orderPositions[d.OrderID] = m.positions[len(m.positions)-1]
			return nil
		}
	}
	setup := &PositionTrackerSetup{
		Pair:                      d.Pair,
		EntryPrice:                decimal.MustFromFloat(d.Price),
		Underlying:                d.Pair.Base,
		CollateralCurrency:        m.collateralCurrency,
		Asset:                     d.AssetType,
		Side:                      d.Side,
		UseExchangePNLCalculation: m.useExchangePNLCalculations,
		OfflineCalculation:        m.offlinePNLCalculation,
		PNLCalculator:             m.exchangePNLCalculation,
		Exchange:                  m.exchange,
	}
	tracker, err := SetupPositionTracker(setup)
	if err != nil {
		return err
	}
	err = tracker.TrackNewOrder(d, true)
	if err != nil {
		return err
	}
	m.positions = append(m.positions, tracker)
	m.orderPositions[d.OrderID] = tracker
	return nil
}

// TrackFundingDetails applies funding rate details to a tracked position
func (m *MultiPositionTracker) TrackFundingDetails(d *fundingrate.HistoricalRates) error {
	if m == nil {
		return fmt.Errorf("multi-position tracker %w", common.ErrNilPointer)
	}
	if d == nil {
		return fmt.Errorf("%w FundingRates", common.ErrNilPointer)
	}
	var err error
	d.Exchange, err = checkTrackerPrerequisitesLowerExchange(d.Exchange, d.Asset, d.Pair)
	if err != nil {
		return err
	}
	m.m.Lock()
	defer m.m.Unlock()
	if m.exchange != d.Exchange {
		return fmt.Errorf("%w received '%v' expected '%v'", errExchangeNameMismatch, d.Exchange, m.exchange)
	}
	if d.Asset != m.asset {
		return fmt.Errorf("%w tracker: %v supplied: %v", errAssetMismatch, m.asset, d.Asset)
	}
	if len(m.positions) == 0 {
		return fmt.Errorf("%w %v %v %v", ErrPositionNotFound, d.Exchange, d.Asset, d.Pair)
	}
	for i := range m.positions {
		err = m.positions[i].TrackFundingDetails(d)
		if err != nil {
			return err
		}
	}
	return nil
}

// SetupPositionTracker creates a new position tracker to track n futures orders
// until the position(s) are closed
func SetupPositionTracker(setup *PositionTrackerSetup) (*PositionTracker, error) {
	if setup == nil {
		return nil, errNilSetup
	}
	var err error
	setup.Exchange, err = checkTrackerPrerequisitesLowerExchange(setup.Exchange, setup.Asset, setup.Pair)
	if err != nil {
		return nil, err
	}
	resp := &PositionTracker{
		exchange:                  setup.Exchange,
		asset:                     setup.Asset,
		contractPair:              setup.Pair,
		underlying:                setup.Underlying,
		status:                    order.Open,
		openingPrice:              setup.EntryPrice,
		latestDirection:           setup.Side,
		openingDirection:          setup.Side,
		useExchangePNLCalculation: setup.UseExchangePNLCalculation,
		offlinePNLCalculation:     setup.OfflineCalculation,
		lastUpdated:               time.Now(),
	}
	if !setup.UseExchangePNLCalculation {
		// use position tracker's pnl calculation by default
		resp.PNLCalculation = &PNLCalculator{}
	} else {
		if setup.PNLCalculator == nil {
			return nil, ErrNilPNLCalculator
		}
		resp.PNLCalculation = setup.PNLCalculator
	}
	return resp, nil
}

// Liquidate will update the latest open position's
// to reflect its liquidated status
func (m *MultiPositionTracker) Liquidate(price decimal.Decimal, t time.Time) error {
	if m == nil {
		return fmt.Errorf("multi-position tracker %w", common.ErrNilPointer)
	}
	m.m.Lock()
	defer m.m.Unlock()
	if len(m.positions) == 0 {
		return fmt.Errorf("%v %v %v %w", m.exchange, m.asset, m.pair, ErrPositionNotFound)
	}
	return m.positions[len(m.positions)-1].Liquidate(price, t)
}

// GetStats returns a summary of a future position
func (p *PositionTracker) GetStats() *Position {
	if p == nil {
		return nil
	}
	p.m.Lock()
	defer p.m.Unlock()
	orders := make([]order.Detail, 0, len(p.longPositions)+len(p.shortPositions))
	orders = append(orders, p.longPositions...)
	orders = append(orders, p.shortPositions...)
	slices.SortFunc(orders, func(a, b order.Detail) int { return a.Date.Compare(b.Date) })

	pos := &Position{
		Exchange:         p.exchange,
		Asset:            p.asset,
		Pair:             p.contractPair,
		Underlying:       p.underlying,
		RealisedPNL:      p.realisedPNL,
		UnrealisedPNL:    p.unrealisedPNL,
		Status:           p.status,
		OpeningDate:      p.openingDate,
		OpeningPrice:     p.openingPrice,
		OpeningSize:      p.openingSize,
		OpeningDirection: p.openingDirection,
		LatestPrice:      p.latestPrice,
		LatestSize:       p.exposure,
		LatestDirection:  p.latestDirection,
		CloseDate:        p.closingDate,
		Orders:           orders,
		PNLHistory:       slices.Clip(p.pnlHistory), // Not a copy, as the tracker only changes entries in copies of it
		LastUpdated:      p.lastUpdated,
	}

	if p.fundingRateDetails != nil {
		frs := make([]fundingrate.Rate, len(p.fundingRateDetails.FundingRates))
		copy(frs, p.fundingRateDetails.FundingRates)
		pos.FundingRates = fundingrate.HistoricalRates{
			Exchange:              p.fundingRateDetails.Exchange,
			Asset:                 p.fundingRateDetails.Asset,
			Pair:                  p.fundingRateDetails.Pair,
			StartDate:             p.fundingRateDetails.StartDate,
			EndDate:               p.fundingRateDetails.EndDate,
			LatestRate:            p.fundingRateDetails.LatestRate,
			PredictedUpcomingRate: p.fundingRateDetails.PredictedUpcomingRate,
			FundingRates:          frs,
			PaymentSum:            p.fundingRateDetails.PaymentSum,
		}
	}

	return pos
}

// TrackPNLByTime calculates the PNL based on a position tracker's exposure
// and current pricing. Adds the entry to PNL history to track over time
func (p *PositionTracker) TrackPNLByTime(t time.Time, currentPrice float64) error {
	if p == nil {
		return fmt.Errorf("position tracker %w", common.ErrNilPointer)
	}
	p.m.Lock()
	defer p.m.Unlock()
	p.latestPrice = decimal.MustFromFloat(currentPrice)
	return p.addReading(t, p.latestPrice)
}

// addReading adds the position's profit at a price to the history
func (p *PositionTracker) addReading(t time.Time, price decimal.Decimal) error {
	result := &PNLResult{
		Time:      t.Round(0),
		Price:     price,
		Exposure:  p.exposure,
		Direction: p.latestDirection,
		Status:    p.status,
	}
	switch {
	case p.status.IsInactive():
		// Nothing is open, though a position that the calculator liquidated keeps its size
	case p.latestDirection.IsLong():
		result.UnrealisedPNL = p.exposure.Mul(price.Sub(p.openingPrice))
	case p.latestDirection.IsShort():
		result.UnrealisedPNL = p.exposure.Mul(p.openingPrice.Sub(price))
	}
	if len(p.pnlHistory) > 0 {
		latest := p.pnlHistory[len(p.pnlHistory)-1]
		if p.isLastOrderDate(t) {
			// The order's entry can be later than its date. If the order reversed the position, the second entry keeps the
			// profit of what the order opened
			result.Time = p.pnlHistory[slices.IndexFunc(p.pnlHistory, func(r PNLResult) bool { return r.orderID == latest.orderID })].Time
		}
		result.RealisedPNLBeforeFees = latest.RealisedPNLBeforeFees
		result.RealisedPNL = latest.RealisedPNL
		result.IsLiquidated = latest.IsLiquidated
	}
	var err error
	p.pnlHistory, err = upsertPNLEntry(p.pnlHistory, result)
	p.unrealisedPNL, p.feesDeducted = result.UnrealisedPNL, false
	p.lastUpdated = time.Now()

	return err
}

// isLastOrderDate reports whether the last PNL history entry is that of an order dated t, as its time can be later. It
// needs an entry
func (p *PositionTracker) isLastOrderDate(t time.Time) bool {
	latest := p.pnlHistory[len(p.pnlHistory)-1]
	dated := func(o order.Detail) bool { return o.OrderID == latest.orderID && o.Date.Equal(t) }
	return slices.ContainsFunc(p.shortPositions, dated) || slices.ContainsFunc(p.longPositions, dated)
}

// GetRealisedPNL returns the realised pnl if the order
// is closed
func (p *PositionTracker) GetRealisedPNL() decimal.Decimal {
	if p == nil {
		return decimal.Zero
	}
	p.m.Lock()
	defer p.m.Unlock()
	return calculateRealisedPNL(p.pnlHistory)
}

// Liquidate will update the positions stats to reflect its liquidation
func (p *PositionTracker) Liquidate(price decimal.Decimal, t time.Time) error {
	if p == nil {
		return fmt.Errorf("position tracker %w", common.ErrNilPointer)
	}
	p.m.Lock()
	defer p.m.Unlock()
	latest, err := p.GetLatestPNLSnapshot()
	if err != nil {
		return err
	}
	if !latest.Time.Equal(t) && !p.isLastOrderDate(t) {
		return fmt.Errorf("%w cannot liquidate from a different time. PNL snapshot %v. Liquidation request on %v Status: %v", order.ErrCannotLiquidate, latest.Time, t, p.status)
	}
	p.status = order.Liquidated
	p.latestDirection = order.ClosePosition
	p.exposure = decimal.Zero
	p.realisedPNL = decimal.Zero
	p.unrealisedPNL = decimal.Zero
	p.pnlHistory, err = upsertPNLEntry(p.pnlHistory, &PNLResult{
		Time:         latest.Time,
		Price:        price,
		Direction:    order.ClosePosition,
		IsLiquidated: true,
		IsOrder:      true,
		Status:       p.status,
	})

	return err
}

// GetLatestPNLSnapshot takes the latest pnl history value
// and returns it
func (p *PositionTracker) GetLatestPNLSnapshot() (PNLResult, error) {
	if len(p.pnlHistory) == 0 {
		return PNLResult{}, fmt.Errorf("%v %v %v %w", p.exchange, p.asset, p.contractPair, errNoPNLHistory)
	}
	return p.pnlHistory[len(p.pnlHistory)-1], nil
}

// TrackFundingDetails sets funding rates to a position
func (p *PositionTracker) TrackFundingDetails(d *fundingrate.HistoricalRates) error {
	if p == nil {
		return fmt.Errorf("position tracker %w", common.ErrNilPointer)
	}
	if d == nil {
		return fmt.Errorf("funding rate details %w", common.ErrNilPointer)
	}
	var err error
	d.Exchange, err = checkTrackerPrerequisitesLowerExchange(d.Exchange, d.Asset, d.Pair)
	if err != nil {
		return err
	}
	p.m.Lock()
	defer p.m.Unlock()
	if p.exchange != d.Exchange ||
		p.asset != d.Asset ||
		!p.contractPair.Equal(d.Pair) {
		return fmt.Errorf("provided details %v %v %v %w %v %v %v tracker",
			d.Exchange, d.Asset, d.Pair, errDoesntMatch, p.exchange, p.asset, p.contractPair)
	}
	if err := common.StartEndTimeCheck(d.StartDate, d.EndDate); err != nil && !errors.Is(err, common.ErrStartEqualsEnd) {
		// start end being equal is valid if only one funding rate is retrieved
		return err
	}
	if len(p.pnlHistory) == 0 {
		return fmt.Errorf("%w for timeframe %v %v %v %v-%v", ErrNoPositionsFound, p.exchange, p.asset, p.contractPair, d.StartDate, d.EndDate)
	}
	if p.fundingRateDetails == nil {
		p.fundingRateDetails = &fundingrate.HistoricalRates{
			Exchange:              d.Exchange,
			Asset:                 d.Asset,
			Pair:                  d.Pair,
			StartDate:             d.StartDate,
			EndDate:               d.EndDate,
			LatestRate:            d.LatestRate,
			PredictedUpcomingRate: d.PredictedUpcomingRate,
			PaymentSum:            d.PaymentSum,
		}
	}
	rates := make([]fundingrate.Rate, 0, len(d.FundingRates))
fundingRates:
	for i := range d.FundingRates {
		if d.FundingRates[i].Time.Before(p.openingDate) ||
			(!p.closingDate.IsZero() && d.FundingRates[i].Time.After(p.closingDate)) {
			continue
		}
		for j := range p.fundingRateDetails.FundingRates {
			if !p.fundingRateDetails.FundingRates[j].Time.Equal(d.FundingRates[i].Time) {
				continue
			}
			p.fundingRateDetails.FundingRates[j] = d.FundingRates[i]
			continue fundingRates
		}
		rates = append(rates, d.FundingRates[i])
	}

	p.fundingRateDetails.FundingRates = append(p.fundingRateDetails.FundingRates, rates...)
	p.lastUpdated = time.Now()
	return nil
}

// TrackNewOrder knows how things are going for a given
// futures contract
func (p *PositionTracker) TrackNewOrder(d *order.Detail, isInitialOrder bool) (err error) {
	if p == nil {
		return fmt.Errorf("position tracker %w", common.ErrNilPointer)
	}
	if d == nil {
		return fmt.Errorf("order %w", common.ErrNilPointer)
	}
	d.Exchange, err = checkTrackerPrerequisitesLowerExchange(d.Exchange, d.AssetType, d.Pair)
	if err != nil {
		return err
	}
	p.m.Lock()
	defer p.m.Unlock()
	if isInitialOrder && len(p.pnlHistory) > 0 {
		return fmt.Errorf("%w received isInitialOrder = true with existing position", errCannotTrackInvalidParams)
	}
	if p.status.IsInactive() {
		for i := range p.longPositions {
			if p.longPositions[i].OrderID == d.OrderID {
				return nil
			}
		}
		for i := range p.shortPositions {
			if p.shortPositions[i].OrderID == d.OrderID {
				return nil
			}
		}
		// adding a new position to something that is already closed
		return fmt.Errorf("%w cannot process new order %v", ErrPositionClosed, d.OrderID)
	}
	if !p.contractPair.Equal(d.Pair) {
		return fmt.Errorf("%w pair '%v' received: '%v'",
			errOrderNotEqualToTracker, d.Pair, p.contractPair)
	}
	if p.exchange != d.Exchange {
		return fmt.Errorf("%w exchange '%v' received: '%v'",
			errOrderNotEqualToTracker, d.Exchange, p.exchange)
	}
	if p.asset != d.AssetType {
		return fmt.Errorf("%w asset '%v' received: '%v'",
			errOrderNotEqualToTracker, d.AssetType, p.asset)
	}

	if err := checkOrderTrackable(d); err != nil {
		return err
	}
	counted := func(o order.Detail) bool { return o.OrderID == d.OrderID && o.Amount >= d.Amount }
	if d.TriggeredOrderID != "" && (slices.ContainsFunc(p.shortPositions, counted) || slices.ContainsFunc(p.longPositions, counted)) {
		// A stop only says what the order it placed executed, and at least that much of the order is counted already
		return nil
	}
	state := p.positionState
	defer func() {
		if err != nil {
			// The calculator can fail after other orders were counted again. Without those changes, the same report can be
			// counted in full once it recovers. It can also keep an entry that was added, so the next one goes in a copy
			p.positionState = state
			p.pnlHistory = slices.Clip(p.pnlHistory)
		}
	}()
	for _, orders := range [][]order.Detail{p.shortPositions, p.longPositions} {
		i := slices.IndexFunc(orders, func(o order.Detail) bool { return o.OrderID == d.OrderID })
		if i < 0 {
			continue
		}
		former, ord := orders[i], orders[i].Copy()
		if err := ord.UpdateOrderFromDetail(d); err != nil {
			return err
		}
		if d.Fee < 0 && d.Fee != ord.Fee {
			// The order's own update leaves out a rebate, which is a negative fee
			ord.Fee, ord.LastUpdated = d.Fee, d.LastUpdated
			if d.LastUpdated.IsZero() {
				ord.LastUpdated = time.Now()
			}
		}
		p.lastUpdated = time.Now()
		entry := slices.IndexFunc(p.pnlHistory, func(r PNLResult) bool { return r.orderID == d.OrderID })
		changed := ord.Amount != former.Amount || ord.Price != former.Price || ord.Side.IsShort() != former.Side.IsShort()
		if !changed && ord.Fee != former.Fee {
			// updateFee only corrects open profits, and an order that closed the position for a while realised one
			changed = slices.ContainsFunc(p.pnlHistory[entry:], func(r PNLResult) bool { return r.closed })
		}
		if changed {
			return p.recountFrom(&ord, entry)
		}
		// It is counted already, and counting it again would add it on top of the orders after it
		orders[i] = ord
		if ord.Fee != former.Fee {
			p.pnlHistory = slices.Clone(p.pnlHistory)
			p.updateFee(p.pnlHistory[entry:], decimal.MustFromFloat(ord.Amount), decimal.MustFromFloat(ord.Fee))
		}
		return nil
	}
	// A new order's profit is worked out from the price and size in the entry of the order before it, so its entry goes at
	// least two nanoseconds after the last order's, as a reversal's second entry is one nanosecond after its first
	entryTime := d.Date.Round(0)
	for i := range p.pnlHistory {
		if p.pnlHistory[i].IsOrder && entryTime.Sub(p.pnlHistory[i].Time) < 2 {
			entryTime = p.pnlHistory[i].Time.Add(2)
		}
	}
	return p.countOrder(d, entryTime)
}

// recountFrom works out the history again from the entry of an order that has changed, as the profit in each entry is worked
// out from the ones before it
func (p *PositionTracker) recountFrom(d *order.Detail, entry int) error {
	earlier, later := p.pnlHistory[:entry:entry], p.pnlHistory[entry:]
	entries, reversed := sinceClosed(earlier), false
	if i := slices.IndexFunc(entries, func(r PNLResult) bool { return r.IsOrder }); i >= 0 {
		// The orders counted later can have opened the position again or reversed it
		p.openingDirection, p.openingPrice, p.openingSize = entries[i].Direction, entries[i].Price, entries[i].Exposure
	}
	for i := range entries {
		// An order that reversed the position has two entries
		reversed = reversed || i > 0 && entries[i].IsOrder && entries[i].orderID == entries[i-1].orderID
	}
	again := make(map[string]*order.Detail)
	for i := range later {
		again[later[i].orderID] = nil
	}
	orders := slices.Concat(p.shortPositions, p.longPositions)
	p.pnlHistory, p.shortPositions, p.longPositions, p.exposure = earlier, nil, nil, decimal.Zero
	for i := range orders {
		if _, ok := again[orders[i].OrderID]; ok {
			again[orders[i].OrderID] = &orders[i]
		} else {
			p.addOrder(&orders[i])
		}
	}
	if reversed {
		p.openingDirection = p.latestDirection
	}
	again[d.OrderID] = d
	for i := range later {
		var err error
		if o := again[later[i].orderID]; o != nil {
			delete(again, o.OrderID)
			err = p.countOrder(o, later[i].Time)
		} else if !later[i].IsOrder {
			err = p.addReading(later[i].Time, later[i].Price)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// sinceClosed returns the entries after that of the last order that closed the position, or every entry if none has closed
// it
func sinceClosed(history []PNLResult) []PNLResult {
	// A calculator can keep what it's given and append to it, which must not reach the entries that the tracker adds later
	history = slices.Clip(history)
	for i := range slices.Backward(history) {
		if history[i].closed {
			return history[i+1:]
		}
	}
	return history
}

// addOrder stores an order on its side, and adds it to the position's net size and direction
func (p *PositionTracker) addOrder(d *order.Detail) {
	size, amount := p.exposure, decimal.MustFromFloat(d.Amount)
	if p.latestDirection.IsShort() {
		size = size.Neg()
	}
	if d.Side.IsShort() {
		p.shortPositions = append(p.shortPositions, d.Copy())
		amount = amount.Neg()
	} else {
		p.longPositions = append(p.longPositions, d.Copy())
	}
	size = size.Add(amount)
	p.exposure, p.latestDirection = size.Abs(), order.ClosePosition
	if size.IsPositive() {
		p.latestDirection = order.Long
	} else if size.IsNegative() {
		p.latestDirection = order.Short
	}
}

// countOrder adds an order to the position with an entry at entryTime, and works out its profit from the orders before it
func (p *PositionTracker) countOrder(d *order.Detail, entryTime time.Time) error {
	exposure, direction := p.exposure, p.latestDirection
	if exposure.IsZero() {
		// In a recount, the orders before this one can add up to nothing and have closed the position
		p.status, p.closingDate, p.realisedPNL = order.Open, time.Time{}, decimal.Zero
		p.openingDirection = d.Side
		p.openingPrice = decimal.MustFromFloat(d.Price)
		p.openingSize = decimal.MustFromFloat(d.Amount)
		if p.openingDate.IsZero() {
			// An earlier date reported later leaves this one, as the order can have been created before an earlier
			// position closed, and that position's funding payments would then count here too
			p.openingDate = d.Date
		}
	} else if p.status.IsInactive() {
		// The calculator liquidated the position at an order before this one
		return fmt.Errorf("%w cannot process new order %v", ErrPositionClosed, d.OrderID)
	}

	p.addOrder(d)

	var err error
	var result *PNLResult
	var price, amount, leverage decimal.Decimal
	price = decimal.MustFromFloat(d.Price)
	amount = decimal.MustFromFloat(d.Amount)
	leverage = decimal.MustFromFloat(d.Leverage)
	cal := &PNLCalculatorRequest{
		Underlying:       p.underlying,
		Asset:            p.asset,
		OrderDirection:   d.Side,
		Leverage:         leverage,
		EntryPrice:       p.openingPrice,
		Amount:           amount,
		CurrentPrice:     price,
		Pair:             p.contractPair,
		Time:             entryTime,
		OpeningDirection: p.openingDirection,
		CurrentDirection: direction,
		PNLHistory:       sinceClosed(p.pnlHistory),
		Exposure:         exposure,
		Fee:              decimal.MustFromFloat(d.Fee),
		CalculateOffline: p.offlinePNLCalculation,
	}
	if len(p.pnlHistory) != 0 {
		cal.PreviousPrice = p.pnlHistory[len(p.pnlHistory)-1].Price
	}
	switch {
	case exposure.IsZero():
		result = &PNLResult{
			Price:         cal.CurrentPrice,
			Exposure:      cal.Amount,
			Fee:           cal.Fee,
			Direction:     cal.OpeningDirection,
			UnrealisedPNL: cal.Fee.Neg(),
			FeesDeducted:  true,
		}
	case (cal.OrderDirection.IsShort() && cal.CurrentDirection.IsLong() || cal.OrderDirection.IsLong() && cal.CurrentDirection.IsShort()) && cal.Exposure.LessThan(amount):
		// latest order swaps directions!
		// split the order to calculate PNL from each direction
		first := cal.Exposure
		second := amount.Sub(cal.Exposure)
		baseFee := cal.Fee.Div(amount)
		cal.Fee = baseFee.Mul(first)
		cal.Amount = first
		result, err = p.PNLCalculation.CalculatePNL(context.TODO(), cal)
		if err != nil {
			return err
		}
		result = new(*result)
		result.Time, result.Status, result.orderID, result.IsOrder, result.closed = entryTime, p.status, d.OrderID, true, false
		p.pnlHistory, err = upsertPNLEntry(p.pnlHistory, result)
		if err != nil {
			return err
		}
		if cal.OrderDirection.IsLong() {
			cal.OrderDirection = order.Short
		} else if cal.OrderDirection.IsShort() {
			cal.OrderDirection = order.Long
		}
		if p.openingDirection.IsLong() {
			p.openingDirection = order.Short
		} else if p.openingDirection.IsShort() {
			p.openingDirection = order.Long
		}

		cal.Fee = baseFee.Mul(second)
		cal.Amount = second
		cal.EntryPrice = price
		cal.CurrentDirection = p.latestDirection
		entryTime = entryTime.Add(1)
		cal.Time = entryTime
		cal.PNLHistory = sinceClosed(p.pnlHistory)
		result, err = p.PNLCalculation.CalculatePNL(context.TODO(), cal)
	default:
		result, err = p.PNLCalculation.CalculatePNL(context.TODO(), cal)
	}
	if err != nil && (result == nil || !errors.Is(err, ErrPositionLiquidated)) {
		return err
	}
	// The calculator can return an entry of the history that it was given, which has to stay as it is
	result = new(*result)
	if err != nil {
		result.UnrealisedPNL = decimal.Zero
		result.RealisedPNLBeforeFees = decimal.Zero
		p.closingPrice = result.Price
		p.closingDate = result.Time
		if p.closingDate.IsZero() {
			p.closingDate = d.Date
		}
		p.status = order.Closed
	}
	result.Time, result.Status, result.orderID, result.IsOrder, result.closed = entryTime, p.status, d.OrderID, true, false
	p.pnlHistory, err = upsertPNLEntry(p.pnlHistory, result)
	if err != nil {
		return err
	}
	p.unrealisedPNL, p.feesDeducted = result.UnrealisedPNL, result.FeesDeducted

	if p.exposure.IsZero() {
		p.status = order.Closed
		p.closingPrice = decimal.MustFromFloat(d.Price)
		p.realisedPNL = calculateRealisedPNL(p.pnlHistory)
		p.unrealisedPNL = decimal.Zero
		p.closingDate = d.Date
		for i := range slices.Backward(p.pnlHistory) {
			// The last entry is taken as the position's latest, and can be that of a price reading after the order
			r := &p.pnlHistory[i]
			r.Status, r.Exposure, r.Direction, r.RealisedPNL, r.UnrealisedPNL = p.status, p.exposure, p.latestDirection, p.realisedPNL, p.unrealisedPNL
			if r.Time.Equal(entryTime) {
				r.closed = true
				break
			}
		}
	}
	return nil
}

// updateFee replaces the fee of the first order in entries, and takes the change in fees up to each entry off the entry's
// profit, where that profit had the fees taken off
func (p *PositionTracker) updateFee(entries []PNLResult, amount, fee decimal.Decimal) {
	fees := []decimal.Decimal{fee}
	if len(entries) > 1 && entries[1].orderID == entries[0].orderID {
		// The order reversed the position, and its two entries share the fee as they do the amount
		baseFee, opened := fee.Div(amount), entries[1].Exposure
		fees = []decimal.Decimal{baseFee.Mul(amount.Sub(opened)), baseFee.Mul(opened)}
	}
	var change decimal.Decimal
	for i := range entries {
		if i < len(fees) {
			change = change.Add(fees[i]).Sub(entries[i].Fee)
			entries[i].Fee = fees[i]
		}
		if entries[i].FeesDeducted {
			entries[i].UnrealisedPNL = entries[i].UnrealisedPNL.Sub(change)
		}
	}
	if p.feesDeducted {
		p.unrealisedPNL = p.unrealisedPNL.Sub(change)
	}
}

// GetCurrencyForRealisedPNL is a generic handling of determining the asset
// to assign realised PNL into, which is just itself
func (p *PNLCalculator) GetCurrencyForRealisedPNL(realisedAsset asset.Item, realisedPair currency.Pair) (currency.Code, asset.Item, error) {
	return realisedPair.Base, realisedAsset, nil
}

// CalculatePNL this is a localised generic way of calculating open
// positions' worth, it is an implementation of the PNLCalculation interface
func (p *PNLCalculator) CalculatePNL(_ context.Context, calc *PNLCalculatorRequest) (*PNLResult, error) {
	if calc == nil {
		return nil, ErrNilPNLCalculator
	}
	var previousPNL *PNLResult
	if len(calc.PNLHistory) > 0 {
		for i := range slices.Backward(calc.PNLHistory) {
			if calc.PNLHistory[i].Time.Equal(calc.Time) || !calc.PNLHistory[i].IsOrder {
				continue
			}
			previousPNL = &calc.PNLHistory[i]
			break
		}
	}
	var prevExposure decimal.Decimal
	if previousPNL != nil {
		prevExposure = previousPNL.Exposure
	}
	var currentExposure, realisedPNL, unrealisedPNL, first, second decimal.Decimal
	if calc.OpeningDirection.IsLong() {
		first = calc.CurrentPrice
		if previousPNL != nil {
			second = previousPNL.Price
		}
	} else if calc.OpeningDirection.IsShort() {
		if previousPNL != nil {
			first = previousPNL.Price
		}
		second = calc.CurrentPrice
	}
	switch {
	case calc.OpeningDirection.IsShort() && calc.OrderDirection.IsShort(),
		calc.OpeningDirection.IsLong() && calc.OrderDirection.IsLong():
		// appending to your position
		currentExposure = prevExposure.Add(calc.Amount)
		unrealisedPNL = currentExposure.Mul(first.Sub(second))
	case calc.OpeningDirection.IsShort() && calc.OrderDirection.IsLong(),
		calc.OpeningDirection.IsLong() && calc.OrderDirection.IsShort():
		// selling/closing your position by "amount"
		currentExposure = prevExposure.Sub(calc.Amount)
		unrealisedPNL = currentExposure.Mul(first.Sub(second))
		realisedPNL = calc.Amount.Mul(first.Sub(second))
	default:
		return nil, fmt.Errorf("%w opening direction: '%v' order direction: '%v' exposure: '%v'", errCannotCalculateUnrealisedPNL, calc.OpeningDirection, calc.OrderDirection, currentExposure)
	}
	totalFees := calc.Fee
	for i := range calc.PNLHistory {
		totalFees = totalFees.Add(calc.PNLHistory[i].Fee)
	}
	feesDeducted := !unrealisedPNL.IsZero()
	if feesDeducted {
		unrealisedPNL = unrealisedPNL.Sub(totalFees)
	}

	response := &PNLResult{
		IsOrder:               true,
		Time:                  calc.Time,
		UnrealisedPNL:         unrealisedPNL,
		RealisedPNLBeforeFees: realisedPNL,
		Price:                 calc.CurrentPrice,
		Exposure:              currentExposure,
		Fee:                   calc.Fee,
		Direction:             calc.CurrentDirection,
		FeesDeducted:          feesDeducted,
	}

	return response, nil
}

// calculateRealisedPNL calculates the total realised PNL
// based on PNL history, minus fees
func calculateRealisedPNL(pnlHistory []PNLResult) decimal.Decimal {
	var realisedPNL, totalFees decimal.Decimal
	for i := range pnlHistory {
		if !pnlHistory[i].IsOrder {
			continue
		}
		realisedPNL = realisedPNL.Add(pnlHistory[i].RealisedPNLBeforeFees)
		totalFees = totalFees.Add(pnlHistory[i].Fee)
	}
	return realisedPNL.Sub(totalFees)
}

// upsertPNLEntry adds an entry to a position's history, which is in order of time, or updates the one at its time. Entries
// have no monotonic clock reading, as two times that both have one are in the order of those and not of their dates. It
// changes no entry of the history that it's given, as others hold that too
func upsertPNLEntry(pnlHistory []PNLResult, entry *PNLResult) ([]PNLResult, error) {
	if entry.Time.IsZero() {
		return pnlHistory, errTimeUnset
	}
	i, found := slices.BinarySearchFunc(pnlHistory, entry.Time, func(r PNLResult, t time.Time) int { return r.Time.Compare(t) })
	if found {
		pnlHistory = slices.Clone(pnlHistory)
		pnlHistory[i].UnrealisedPNL, pnlHistory[i].FeesDeducted = entry.UnrealisedPNL, entry.FeesDeducted
		if pnlHistory[i].IsOrder && !entry.IsOrder {
			// A price reading at an order's time leaves the order's price, size and fee, which the next orders need
			return pnlHistory, nil
		}
		pnlHistory[i].RealisedPNL = entry.RealisedPNL
		pnlHistory[i].RealisedPNLBeforeFees = entry.RealisedPNLBeforeFees
		pnlHistory[i].Exposure = entry.Exposure
		pnlHistory[i].Direction = entry.Direction
		pnlHistory[i].Price = entry.Price
		pnlHistory[i].Status = entry.Status
		pnlHistory[i].Fee = entry.Fee
		if entry.IsOrder {
			pnlHistory[i].IsOrder, pnlHistory[i].orderID = true, entry.orderID
		}
		if entry.IsLiquidated {
			pnlHistory[i].IsLiquidated = true
		}
		return pnlHistory, nil
	}
	if i < len(pnlHistory) {
		// The later entries have to move, which Insert does in a copy when there's no room left
		pnlHistory = slices.Clip(pnlHistory)
	}
	return slices.Insert(pnlHistory, i, *entry), nil
}

// CheckFundingRatePrerequisites is a simple check to see if the requested data meets the prerequisite
func CheckFundingRatePrerequisites(getFundingData, includePredicted, includeFullRates bool) error {
	if !getFundingData && includePredicted {
		return fmt.Errorf("%w please include in request to get predicted funding rates", ErrGetFundingDataRequired)
	}
	if !getFundingData && includeFullRates {
		return fmt.Errorf("%w please include in request to get full funding rates", ErrGetFundingDataRequired)
	}
	return nil
}

// checkTrackerPrerequisitesLowerExchange is a common set of checks for futures position tracking
func checkTrackerPrerequisitesLowerExchange(exch string, item asset.Item, cp currency.Pair) (string, error) {
	if exch == "" {
		return "", common.ErrExchangeNameNotSet
	}
	exch = strings.ToLower(exch)
	if !item.IsFutures() {
		return exch, fmt.Errorf("%w %v %v %v", ErrNotFuturesAsset, exch, item, cp)
	}
	if cp.IsEmpty() {
		return exch, fmt.Errorf("%w %v %v", order.ErrPairIsEmpty, exch, item)
	}
	return exch, nil
}

// checkOrderTrackable returns an error when an order lacks a side, an exchange
// order ID or a date, which a position tracks its orders by
func checkOrderTrackable(d *order.Detail) error {
	switch {
	case d.Side == order.UnknownSide:
		return order.ErrSideIsInvalid
	case d.OrderID == "":
		return order.ErrOrderIDNotSet
	case d.Date.IsZero():
		return fmt.Errorf("%w for %v %v %v order ID: %v unset", errTimeUnset, d.Exchange, d.AssetType, d.Pair, d.OrderID)
	}
	return nil
}
