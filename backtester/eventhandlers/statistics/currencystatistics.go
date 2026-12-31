package statistics

import (
	"errors"
	"fmt"
	"slices"

	"github.com/thrasher-corp/gocryptotrader/backtester/data"
	gctcommon "github.com/thrasher-corp/gocryptotrader/common"
	gctmath "github.com/thrasher-corp/gocryptotrader/common/math"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	gctorder "github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/types/decimal"
)

// CalculateResults calculates all statistics for the exchange, asset, currency pair
func (c *CurrencyPairStatistic) CalculateResults(riskFreeRate decimal.Decimal) error {
	first := c.Events[0]
	if first.DataEvent == nil {
		// you can call stop while a backtester run is running
		// if the first data event isn't present, then it hasn't been properly run
		return errNoDataAtOffset
	}
	sep := fmt.Sprintf("%v %v %v |\t", first.DataEvent.GetExchange(), first.DataEvent.GetAssetType(), first.DataEvent.Pair())

	last := c.Events[len(c.Events)-1]
	if last.ComplianceSnapshot == nil {
		return errMissingSnapshots
	}
	firstPrice, openingValue := first.ClosePrice, first.Holdings.TotalValue
	firstPriced := max(0, slices.IndexFunc(c.Events, func(d DataAtOffset) bool { return d.ClosePrice.IsPositive() }))
	startingFunds := last.Holdings.QuoteInitialFunds.Add(last.Holdings.BaseInitialFunds.Mul(c.Events[firstPriced].ClosePrice))
	if firstPriced > 0 && last.ClosePrice.IsPositive() {
		// the pair starts without a price, so the coins held at the start are valued at its first one
		firstPrice, openingValue = c.Events[firstPriced].ClosePrice, startingFunds
		last.Holdings.TotalInitialValue = openingValue
		c.InitialHoldings.TotalInitialValue, c.FinalHoldings.TotalInitialValue = openingValue, openingValue
	}
	lastPrice := last.ClosePrice
	for i := range last.ComplianceSnapshot.Orders {
		if last.ComplianceSnapshot.Orders[i].Order.Side.IsLong() {
			c.BuyOrders++
		} else {
			c.SellOrders++
		}
	}
	for i := range c.Events {
		price := c.Events[i].ClosePrice
		if (price.LessThan(c.LowestClosePrice.Value) || !c.LowestClosePrice.Set) && !price.IsZero() {
			c.LowestClosePrice.Value = price
			c.LowestClosePrice.Time = c.Events[i].Time
			c.LowestClosePrice.Set = true
		}
		if price.GreaterThan(c.HighestClosePrice.Value) {
			c.HighestClosePrice.Value = price
			c.HighestClosePrice.Time = c.Events[i].Time
			c.HighestClosePrice.Set = true
		}
	}

	oneHundred := decimal.NewFromInt(100)
	if !firstPrice.IsZero() {
		c.MarketMovement = lastPrice.Sub(firstPrice).Div(firstPrice).Mul(oneHundred)
	}
	if !openingValue.IsZero() {
		c.StrategyMovement = last.Holdings.TotalValue.Sub(openingValue).Div(openingValue).Mul(oneHundred)
	}
	c.analysePNLGrowth()
	err := c.calculateHighestCommittedFunds()
	if err != nil {
		return err
	}
	returnsPerCandle := make([]decimal.Decimal, len(c.Events))
	benchmarkRates := make([]decimal.Decimal, len(c.Events))

	allDataEvents := make([]data.Event, len(c.Events))
	// a spot pair's returns start from any funds held at the start, valued at its first price, so that a fee paid there counts as a loss
	previousTotal, previousClose := startingFunds, decimal.Zero
	for i := range c.Events {
		switch total := c.Events[i].Holdings.TotalValue; {
		case c.Asset.IsFutures():
			// a futures holding's total counts its contracts at full price, so it can't give a return
			returnsPerCandle[i] = c.Events[i].Holdings.ChangeInTotalValuePercent
		case total.IsZero(), !c.Events[i].ClosePrice.IsPositive():
			// the next candle with both holdings and a price above zero includes this one's move
		default:
			if !previousTotal.IsZero() {
				returnsPerCandle[i] = total.Sub(previousTotal).Div(previousTotal)
			}
			previousTotal = total
		}
		allDataEvents[i] = c.Events[i].DataEvent
		if i > 0 && c.Events[i].SignalEvent != nil && c.Events[i].SignalEvent.GetDirection() == gctorder.MissingData {
			c.ShowMissingDataWarning = true
		}
		if !c.Events[i].ClosePrice.IsPositive() {
			// the next candle with a price above zero includes this one's move
			c.ShowMissingDataWarning = true
			continue
		}
		if !previousClose.IsZero() {
			benchmarkRates[i] = c.Events[i].ClosePrice.Sub(previousClose).Div(previousClose)
		}
		previousClose = c.Events[i].ClosePrice
	}

	// remove the first entry, as the first candle has none before it to move from
	benchmarkRates = benchmarkRates[1:]
	returnsPerCandle = returnsPerCandle[1:]
	var errs error
	c.MaxDrawdown, err = CalculateBiggestEventDrawdown(allDataEvents)
	if err != nil {
		errs = gctcommon.AppendError(errs, err)
	}

	interval := first.DataEvent.GetInterval()
	intervalsPerYear := interval.IntervalsPerYear()
	riskFreeRatePerCandle := riskFreeRate.Div(decimal.MustFromFloat(intervalsPerYear))
	c.ArithmeticRatios, c.GeometricRatios, err = CalculateRatios(benchmarkRates, returnsPerCandle, riskFreeRatePerCandle, &c.MaxDrawdown, sep)
	if err != nil {
		return err
	}

	if !last.Holdings.TotalInitialValue.IsZero() {
		var cagr decimal.Decimal
		cagr, err = gctmath.DecimalCompoundAnnualGrowthRate(
			last.Holdings.TotalInitialValue,
			last.Holdings.TotalValue,
			decimal.MustFromFloat(intervalsPerYear),
			elapsedIntervals(len(c.Events), first.Time, last.Time, interval),
		)
		if err != nil && !errors.Is(err, gctmath.ErrPowerDifferenceTooSmall) {
			errs = gctcommon.AppendError(errs, err)
		}
		c.CompoundAnnualGrowthRate = cagr
	}
	c.IsStrategyProfitable = last.Holdings.TotalValue.GreaterThan(openingValue)
	c.DoesPerformanceBeatTheMarket = c.StrategyMovement.GreaterThan(c.MarketMovement)
	c.TotalFees = last.Holdings.TotalFees.Round(8)
	c.TotalValueLostToVolumeSizing = last.Holdings.TotalValueLostToVolumeSizing.Round(2)
	c.TotalValueLost = last.Holdings.TotalValueLost.Round(2)
	c.TotalValueLostToSlippage = last.Holdings.TotalValueLostToSlippage.Round(2)
	c.TotalAssetValue = last.Holdings.BaseValue.Round(8)
	if last.PNL != nil {
		c.UnrealisedPNL = last.PNL.GetUnrealisedPNL().PNL
		c.RealisedPNL = last.PNL.GetRealisedPNL().PNL
	}
	return errs
}

func (c *CurrencyPairStatistic) calculateHighestCommittedFunds() error {
	switch {
	case c.Asset == asset.Spot:
		for i := range c.Events {
			if c.Events[i].Holdings.CommittedFunds.GreaterThan(c.HighestCommittedFunds.Value) || !c.HighestCommittedFunds.Set {
				c.HighestCommittedFunds.Value = c.Events[i].Holdings.CommittedFunds
				c.HighestCommittedFunds.Time = c.Events[i].Time
				c.HighestCommittedFunds.Set = true
			}
		}
	case c.Asset.IsFutures():
		for i := range c.Events {
			valueAtTime := c.Events[i].Holdings.BaseSize.Mul(c.Events[i].ClosePrice)
			if valueAtTime.GreaterThan(c.HighestCommittedFunds.Value) || !c.HighestCommittedFunds.Set {
				c.HighestCommittedFunds.Value = valueAtTime
				c.HighestCommittedFunds.Time = c.Events[i].Time
				c.HighestCommittedFunds.Set = true
			}
		}
	default:
		return fmt.Errorf("%v %w", c.Asset, asset.ErrNotSupported)
	}
	return nil
}

func (c *CurrencyPairStatistic) analysePNLGrowth() {
	if !c.Asset.IsFutures() {
		return
	}
	var lowestUnrealised, highestUnrealised, lowestRealised, highestRealised ValueAtTime
	for i := range c.Events {
		if c.Events[i].PNL == nil {
			continue
		}
		unrealised := c.Events[i].PNL.GetUnrealisedPNL()
		realised := c.Events[i].PNL.GetRealisedPNL()
		if unrealised.PNL.LessThan(lowestUnrealised.Value) ||
			(!lowestUnrealised.Set && !unrealised.PNL.IsZero()) {
			lowestUnrealised.Value = unrealised.PNL
			lowestUnrealised.Time = unrealised.Time
			lowestUnrealised.Set = true
		}
		if unrealised.PNL.GreaterThan(highestUnrealised.Value) ||
			(!highestUnrealised.Set && !unrealised.PNL.IsZero()) {
			highestUnrealised.Value = unrealised.PNL
			highestUnrealised.Time = unrealised.Time
			highestUnrealised.Set = true
		}

		if realised.PNL.LessThan(lowestRealised.Value) ||
			(!lowestRealised.Set && !realised.PNL.IsZero()) {
			lowestRealised.Value = realised.PNL
			lowestRealised.Time = realised.Time
			lowestRealised.Set = true
		}
		if realised.PNL.GreaterThan(highestRealised.Value) ||
			(!highestRealised.Set && !realised.PNL.IsZero()) {
			highestRealised.Value = realised.PNL
			highestRealised.Time = realised.Time
			highestRealised.Set = true
		}
	}
	c.LowestRealisedPNL = lowestRealised
	c.LowestUnrealisedPNL = lowestUnrealised
	c.HighestUnrealisedPNL = highestUnrealised
	c.HighestRealisedPNL = highestRealised
}
