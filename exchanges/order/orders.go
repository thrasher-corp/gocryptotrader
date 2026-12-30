package order

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
	"uuid"

	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/protocol"
	"github.com/thrasher-corp/gocryptotrader/exchanges/validate"
	"github.com/thrasher-corp/gocryptotrader/internal/bsonwire"
	"github.com/thrasher-corp/gocryptotrader/log"
	"golang.org/x/text/cases"
	"golang.org/x/text/language"
)

const (
	orderSubmissionValidSides = Buy | Sell | Bid | Ask | Long | Short
	shortSide                 = Short | Sell | Ask
	longSide                  = Long | Buy | Bid

	inactiveStatuses = Filled | Cancelled | InsufficientBalance | MarketUnavailable | Rejected | PartiallyCancelled | PartiallyFilledCancelled | Expired | Closed | AnyStatus | Cancelling | Liquidated
	activeStatuses   = Active | Open | PartiallyFilled | New | PendingCancel | Hidden | AutoDeleverage | Pending
	notPlaced        = InsufficientBalance | MarketUnavailable | Rejected
)

// Public error vars for order package
var (
	ErrUnableToPlaceOrder          = errors.New("order not placed")
	ErrOrderNotFound               = errors.New("order not found")
	ErrUnknownPriceType            = errors.New("unknown price type")
	ErrAmountMustBeSet             = errors.New("amount must be set")
	ErrClientOrderIDMustBeSet      = errors.New("client order ID must be set")
	ErrUnknownSubmissionAmountType = errors.New("unknown submission amount type")
	ErrUnrecognisedOrderType       = errors.New("unrecognised order type")
	ErrPositionSideUnsupported     = errors.New("position side unsupported")
)

var (
	errUnrecognisedOrderStatus  = errors.New("unrecognised order status")
	errOrderSubmitIsNil         = errors.New("order submit is nil")
	errOrderSubmitResponseIsNil = errors.New("order submit response is nil")
	errOrderDetailIsNil         = errors.New("order detail is nil")
	errAmountIsZero             = errors.New("amount is zero")
)

// IsValidOrderSubmissionSide validates that the order side is a valid submission direction
func IsValidOrderSubmissionSide(s Side) bool {
	return s != UnknownSide && orderSubmissionValidSides&s == s
}

// Validate checks the supplied data and returns whether it's valid
func (s *Submit) Validate(requirements protocol.TradingRequirements, opt ...validate.Checker) error {
	if s == nil {
		return ErrSubmissionIsNil
	}

	if s.Exchange == "" {
		return common.ErrExchangeNameNotSet
	}

	if s.Pair.IsEmpty() {
		return ErrPairIsEmpty
	}

	if s.AssetType == asset.Empty {
		return ErrAssetNotSet
	}

	if !s.AssetType.IsValid() {
		return fmt.Errorf("%q %w", s.AssetType, asset.ErrNotSupported)
	}

	if !IsValidOrderSubmissionSide(s.Side) {
		return fmt.Errorf("%w %v", ErrSideIsInvalid, s.Side)
	}

	if AllOrderTypes&s.Type != s.Type || s.Type == UnknownType {
		return ErrTypeIsInvalid
	}

	if !s.TimeInForce.IsValid() {
		return ErrInvalidTimeInForce
	}

	if s.Amount == 0 && s.QuoteAmount == 0 {
		return fmt.Errorf("submit validation error %w, amount and quote amount cannot be zero", ErrAmountIsInvalid)
	}

	if s.Amount < 0 {
		return fmt.Errorf("submit validation error base %w, suppled: %v", ErrAmountIsInvalid, s.Amount)
	}

	if s.QuoteAmount < 0 {
		return fmt.Errorf("submit validation error quote %w, suppled: %v", ErrAmountIsInvalid, s.QuoteAmount)
	}

	if s.Type == Limit && s.Price <= 0 {
		return ErrPriceMustBeSetIfLimitOrder
	}

	if requirements.ClientOrderID && s.ClientOrderID == "" {
		return fmt.Errorf("submit validation error %w, client order ID must be set to satisfy submission requirements", ErrClientOrderIDMustBeSet)
	}

	if requirements.SpotMarketBuyQuotation && s.QuoteAmount == 0 && s.Type == Market && s.AssetType == asset.Spot && s.Side.IsLong() {
		return fmt.Errorf("submit validation error %w, quote amount to be sold must be set to 'QuoteAmount' field to satisfy trading requirements", ErrAmountMustBeSet)
	}

	if requirements.SpotMarketSellBase && s.Amount == 0 && s.Type == Market && s.AssetType == asset.Spot && s.Side.IsShort() {
		return fmt.Errorf("submit validation error %w, base amount being sold must be set to 'Amount' field to satisfy trading requirements", ErrAmountMustBeSet)
	}

	for _, o := range opt {
		err := o.Check()
		if err != nil {
			return err
		}
	}

	return nil
}

// GetTradeAmount returns the trade amount based on the exchange's trading
// requirements. Some exchanges depending on direction and order type use
// quotation (funds in balance) or base amounts. If the exchange does not have
// any specific requirements it will return the base amount.
func (s *Submit) GetTradeAmount(tr protocol.TradingRequirements) float64 {
	if s == nil {
		return 0
	}
	switch {
	case tr.SpotMarketBuyQuotation && s.AssetType == asset.Spot && s.Type == Market && s.Side.IsLong():
		return s.QuoteAmount
	case tr.SpotMarketSellBase && s.AssetType == asset.Spot && s.Type == Market && s.Side.IsShort():
		return s.Amount
	}
	return s.Amount
}

// UpdateOrderFromDetail Will update an order detail (used in order management)
// by comparing passed in and existing values
func (d *Detail) UpdateOrderFromDetail(m *Detail) error {
	if d == nil {
		return ErrOrderDetailIsNil
	}

	if m == nil {
		return fmt.Errorf("incoming %w", ErrOrderDetailIsNil)
	}
	d.scaleContracts(m)
	// LastUpdated can be a local stamp or a coarse exchange timestamp, so it
	// cannot order snapshots. Use cumulative execution and terminal state instead.
	// Venues often derive execution as amount - left, which rounds at the scale
	// of the order's quantities rather than of the fill.
	storedScale := max(d.Amount, d.RemainingAmount, d.ExecutedAmount)
	incomingScale := max(m.Amount, m.RemainingAmount, m.ExecutedAmount)
	executionTolerance := 2 * ((math.Nextafter(storedScale, math.Inf(1)) - storedScale) +
		(math.Nextafter(incomingScale, math.Inf(1)) - incomingScale))
	// Rounding-sized increases must not let a pre-amendment snapshot overwrite a terminal order.
	executionAdvanced := m.ExecutedAmount > d.ExecutedAmount+executionTolerance
	terminal := d.Status != UnknownStatus && d.Status.IsInactive() && d.Status != Cancelling && d.Status != AnyStatus
	incomingTerminal := m.Status.IsInactive() && m.Status != Cancelling && m.Status != AnyStatus
	// A quote-sized order can report cumulative quote execution before its base fills arrive.
	quoteSized := m.Amount == 0 && (m.QuoteAmount > 0 || (d.Amount == 0 && d.QuoteAmount > 0))
	quoteRegressed := quoteSized && m.ExecutedQuoteAmount > 0 && m.ExecutedQuoteAmount < d.ExecutedQuoteAmount
	if quoteRegressed || (m.ExecutedAmount > 0 && m.ExecutedAmount < d.ExecutedAmount-executionTolerance) ||
		(terminal && m.Status != UnknownStatus && !incomingTerminal && !executionAdvanced) {
		for i := range m.Trades {
			found := false
			for j := range d.Trades {
				if d.Trades[j].TID == m.Trades[i].TID {
					found = true
					break
				}
			}
			if !found {
				d.Trades = append(d.Trades, m.Trades[i])
			}
		}
		// This can be the only report with one of the order's terms, so take those the stored order lacks.
		d.TimeInForce = cmp.Or(d.TimeInForce, m.TimeInForce)
		d.HiddenOrder = d.HiddenOrder || m.HiddenOrder
		d.Type = cmp.Or(d.Type, m.Type)
		d.Side = cmp.Or(d.Side, m.Side)
		d.AssetType = cmp.Or(d.AssetType, m.AssetType)
		d.AccountID = cmp.Or(d.AccountID, m.AccountID)
		d.ClientID = cmp.Or(d.ClientID, m.ClientID)
		d.ClientOrderID = cmp.Or(d.ClientOrderID, m.ClientOrderID)
		d.Amount = cmp.Or(d.Amount, m.Amount)
		if d.Amount == m.Amount { // an amend changes the contract count as well
			d.ContractAmount = cmp.Or(d.ContractAmount, m.ContractAmount)
		}
		d.QuoteAmount = cmp.Or(d.QuoteAmount, m.QuoteAmount)
		d.LimitPriceUpper = cmp.Or(d.LimitPriceUpper, m.LimitPriceUpper)
		d.LimitPriceLower = cmp.Or(d.LimitPriceLower, m.LimitPriceLower)
		d.TriggerPrice = cmp.Or(d.TriggerPrice, m.TriggerPrice)
		d.Leverage = cmp.Or(d.Leverage, m.Leverage)
		if d.Price == 0 && (m.Price > 0 || d.AssetType.IsMultiLeg()) {
			d.Price = m.Price
		}
		if d.Pair.IsEmpty() {
			d.Pair = m.Pair
		}
		if d.Date.IsZero() {
			d.Date = m.Date
		}
		// The finishing update can lack details that this report of the same fills
		// carries. Either fee can leave out a trade, so keep the larger one.
		if !quoteRegressed && m.ExecutedAmount > 0 && math.Abs(m.ExecutedAmount-d.ExecutedAmount) <= executionTolerance {
			if math.Abs(m.Fee) > math.Abs(d.Fee) {
				d.Fee = m.Fee
				if !m.FeeAsset.IsEmpty() {
					d.FeeAsset = m.FeeAsset
				}
			}
			if d.ExecutedQuoteAmount == 0 {
				d.ExecutedQuoteAmount = m.ExecutedQuoteAmount
			}
			if d.AverageExecutedPrice == 0 {
				d.AverageExecutedPrice = m.AverageExecutedPrice
			}
			if d.AverageExecutedPrice == 0 && d.ExecutedAmount > 0 && d.AssetType.IsValid() && !d.AssetType.IsDerivative() {
				d.AverageExecutedPrice = d.ExecutedQuoteAmount / d.ExecutedAmount
			}
		}
		return nil
	}
	// Ignore rounding-only decreases so known execution metadata is not invalidated.
	// On a shrink, accept the smaller scale's rounding: retaining the larger scale's
	// error can exceed later tolerances and suppress valid confirmations.
	if m.ExecutedAmount > 0 && m.ExecutedAmount < d.ExecutedAmount && incomingScale >= storedScale {
		incoming := *m
		incoming.ExecutedAmount = d.ExecutedAmount
		m = &incoming
	}

	var updated bool
	if d.Date.IsZero() && !m.Date.IsZero() {
		d.Date = m.Date
		updated = true
	}
	if m.TimeInForce != UnknownTIF && d.TimeInForce != m.TimeInForce {
		d.TimeInForce = m.TimeInForce
		updated = true
	}
	if d.HiddenOrder != m.HiddenOrder {
		d.HiddenOrder = m.HiddenOrder
		updated = true
	}
	// A multi-leg order's price nets its legs, so it can be below zero.
	if (m.Price > 0 || (m.Price < 0 && d.AssetType.IsMultiLeg())) && m.Price != d.Price {
		d.Price = m.Price
		updated = true
	}
	if m.Amount > 0 && m.Amount != d.Amount {
		d.Amount = m.Amount
		updated = true
	}
	// A report without a contract count gives its amount in contracts.
	if count := cmp.Or(m.ContractAmount, m.Amount); count > 0 && count != d.ContractAmount && (m.ContractAmount != 0 || d.ContractAmount != 0) {
		d.ContractAmount = count
		updated = true
	}
	if m.LimitPriceUpper > 0 && m.LimitPriceUpper != d.LimitPriceUpper {
		d.LimitPriceUpper = m.LimitPriceUpper
		updated = true
	}
	if m.LimitPriceLower > 0 && m.LimitPriceLower != d.LimitPriceLower {
		d.LimitPriceLower = m.LimitPriceLower
		updated = true
	}
	if m.TriggerPrice > 0 && m.TriggerPrice != d.TriggerPrice {
		d.TriggerPrice = m.TriggerPrice
		updated = true
	}
	if m.QuoteAmount > 0 && m.QuoteAmount != d.QuoteAmount {
		d.QuoteAmount = m.QuoteAmount
		updated = true
	}
	executedAmountChanged := m.ExecutedAmount > 0 && m.ExecutedAmount != d.ExecutedAmount
	if executedAmountChanged {
		d.ExecutedAmount = m.ExecutedAmount
		// A rounding-sized change can describe the same fills, whose quote total still applies.
		if executionAdvanced && m.ExecutedQuoteAmount == 0 {
			d.ExecutedQuoteAmount = 0
		}
		updated = true
	}
	executedQuoteAmountChanged := m.ExecutedQuoteAmount > 0 && (m.ExecutedAmount > 0 || m.AverageExecutedPrice > 0 || quoteSized) && m.ExecutedQuoteAmount != d.ExecutedQuoteAmount
	if executedQuoteAmountChanged {
		d.ExecutedQuoteAmount = m.ExecutedQuoteAmount
		if quoteSized && m.ExecutedAmount == 0 {
			// The previous base fill may describe a smaller quote total.
			d.ExecutedAmount = 0
		}
		updated = true
	}
	if m.AverageExecutedPrice != 0 {
		if m.AverageExecutedPrice != d.AverageExecutedPrice {
			d.AverageExecutedPrice = m.AverageExecutedPrice
			updated = true
		}
	} else if executionAdvanced || executedQuoteAmountChanged || (executedAmountChanged && m.ExecutedQuoteAmount > 0) {
		effectiveAssetType := m.AssetType
		if effectiveAssetType == asset.Empty {
			effectiveAssetType = d.AssetType
		}
		if m.ExecutedAmount > 0 && m.ExecutedQuoteAmount > 0 && effectiveAssetType.IsValid() && !effectiveAssetType.IsDerivative() {
			d.AverageExecutedPrice = m.ExecutedQuoteAmount / d.ExecutedAmount
		} else {
			d.AverageExecutedPrice = 0
		}
		updated = true
	}
	if m.Fee != 0 && m.Fee != d.Fee {
		d.Fee = m.Fee
		updated = true
	}
	if (m.Fee != 0 || d.Fee == 0) && !m.FeeAsset.IsEmpty() && !m.FeeAsset.Equal(d.FeeAsset) {
		d.FeeAsset = m.FeeAsset
		updated = true
	}
	if m.AccountID != "" && m.AccountID != d.AccountID {
		d.AccountID = m.AccountID
		updated = true
	}
	if !m.Pair.IsEmpty() && !m.Pair.Equal(d.Pair) {
		// TODO: Add a check to see if the original pair is empty as well, but
		// error if it is changing from BTC-USD -> LTC-USD.
		d.Pair = m.Pair
		updated = true
	}
	if m.Leverage != 0 && m.Leverage != d.Leverage {
		d.Leverage = m.Leverage
		updated = true
	}
	if m.ClientID != "" && m.ClientID != d.ClientID {
		d.ClientID = m.ClientID
		updated = true
	}
	if m.ClientOrderID != "" && m.ClientOrderID != d.ClientOrderID {
		d.ClientOrderID = m.ClientOrderID
		updated = true
	}
	if m.Type != UnknownType && m.Type != d.Type {
		d.Type = m.Type
		updated = true
	}
	if m.Side != UnknownSide && m.Side != d.Side {
		d.Side = m.Side
		updated = true
	}
	if m.Status != UnknownStatus && m.Status != d.Status && (!terminal || incomingTerminal) {
		d.Status = m.Status
		updated = true
	}
	if m.AssetType != asset.Empty && m.AssetType != d.AssetType {
		d.AssetType = m.AssetType
		updated = true
	}
	if !m.CloseTime.IsZero() && !m.CloseTime.Equal(d.CloseTime) {
		d.CloseTime = m.CloseTime
		updated = true
	}
	for x := range m.Trades {
		var found bool
		for y := range d.Trades {
			if d.Trades[y].TID != m.Trades[x].TID {
				continue
			}
			found = true
			if d.Trades[y].Fee != m.Trades[x].Fee {
				d.Trades[y].Fee = m.Trades[x].Fee
				updated = true
			}
			if m.Trades[x].Price != 0 && d.Trades[y].Price != m.Trades[x].Price {
				d.Trades[y].Price = m.Trades[x].Price
				updated = true
			}
			if d.Trades[y].Side != m.Trades[x].Side {
				d.Trades[y].Side = m.Trades[x].Side
				updated = true
			}
			if d.Trades[y].Type != m.Trades[x].Type {
				d.Trades[y].Type = m.Trades[x].Type
				updated = true
			}
			if d.Trades[y].Description != m.Trades[x].Description {
				d.Trades[y].Description = m.Trades[x].Description
				updated = true
			}
			if m.Trades[x].Amount != 0 && d.Trades[y].Amount != m.Trades[x].Amount {
				d.Trades[y].Amount = m.Trades[x].Amount
				updated = true
			}
			if d.Trades[y].Timestamp != m.Trades[x].Timestamp {
				d.Trades[y].Timestamp = m.Trades[x].Timestamp
				updated = true
			}
			if d.Trades[y].IsMaker != m.Trades[x].IsMaker {
				d.Trades[y].IsMaker = m.Trades[x].IsMaker
				updated = true
			}
		}
		if !found {
			d.Trades = append(d.Trades, m.Trades[x])
			updated = true
		}
	}
	// Do not derive RemainingAmount from Trades: trade lists may be cumulative
	// or from a different snapshot. Preserve a supplied non-zero value, and
	// accept zero only when the update establishes that the order is filled.
	if m.RemainingAmount != d.RemainingAmount &&
		(m.RemainingAmount > 0 ||
			(m.RemainingAmount == 0 && m.Amount > 0 && m.ExecutedAmount >= m.Amount && m.Status.IsInactive())) {
		d.RemainingAmount = m.RemainingAmount
		updated = true
	}
	if updated {
		if m.LastUpdated.IsZero() {
			d.LastUpdated = time.Now()
		} else if m.LastUpdated.After(d.LastUpdated) {
			d.LastUpdated = m.LastUpdated
		}
	}
	if d.Exchange == "" {
		d.Exchange = m.Exchange
	}
	if d.OrderID == "" {
		d.OrderID = m.OrderID
	}
	if d.InternalOrderID == uuid.Nil() {
		d.InternalOrderID = m.InternalOrderID
	}
	return nil
}

// scaleContracts puts an order's amounts in the unit of a report, as each can be in contracts or scaled by the contract value
func (d *Detail) scaleContracts(m *Detail) {
	count, reported := cmp.Or(d.ContractAmount, d.Amount), cmp.Or(m.ContractAmount, m.Amount)
	if d.Amount == 0 || m.Amount == 0 || (d.Amount == count) == (m.Amount == reported) {
		return
	}
	amount := m.Amount / reported * count
	d.ExecutedAmount *= amount / d.Amount
	d.RemainingAmount *= amount / d.Amount
	d.Amount, d.ContractAmount = amount, count
}

// UpdateOrderFromModifyResponse Will update an order detail (used in order management)
// by comparing passed in and existing values
func (d *Detail) UpdateOrderFromModifyResponse(m *ModifyResponse) {
	var updated bool
	if m.OrderID != "" && d.OrderID != m.OrderID {
		if d.OrderID != "" {
			// A reply with another order ID describes a replacement order, which
			// has its own execution and lifecycle.
			d.ExecutedAmount, d.ExecutedQuoteAmount, d.AverageExecutedPrice, d.Fee = 0, 0, 0, 0
			d.FeeAsset = currency.EMPTYCODE
			d.Trades = nil
			d.RemainingAmount = 0
			d.Status = New
			d.CloseTime = time.Time{}
		}
		d.OrderID = m.OrderID
		updated = true
	}
	if d.TimeInForce != m.TimeInForce && m.TimeInForce != UnknownTIF {
		d.TimeInForce = m.TimeInForce
		updated = true
	}
	if m.Price > 0 && m.Price != d.Price {
		d.Price = m.Price
		updated = true
	}
	// An amend counts in contracts.
	d.scaleContracts(&Detail{Amount: m.Amount})
	if m.Amount > 0 && m.Amount != d.Amount {
		d.Amount = m.Amount
		if d.ContractAmount != 0 {
			d.ContractAmount = m.Amount
		}
		updated = true
	}
	if m.TriggerPrice > 0 && m.TriggerPrice != d.TriggerPrice {
		d.TriggerPrice = m.TriggerPrice
		updated = true
	}
	if !m.Pair.IsEmpty() && !m.Pair.Equal(d.Pair) {
		// TODO: Add a check to see if the original pair is empty as well, but
		// error if it is changing from BTC-USD -> LTC-USD.
		d.Pair = m.Pair
		updated = true
	}
	if m.Type != UnknownType && m.Type != d.Type {
		d.Type = m.Type
		updated = true
	}
	if m.Side != UnknownSide && m.Side != d.Side {
		d.Side = m.Side
		updated = true
	}
	if m.Status != UnknownStatus && m.Status != d.Status {
		d.Status = m.Status
		updated = true
	}
	if m.AssetType != asset.Empty && m.AssetType != d.AssetType {
		d.AssetType = m.AssetType
		updated = true
	}
	if m.RemainingAmount > 0 && m.RemainingAmount != d.RemainingAmount {
		d.RemainingAmount = m.RemainingAmount
		updated = true
	}
	if updated {
		if d.LastUpdated.Equal(m.LastUpdated) {
			d.LastUpdated = time.Now()
		} else {
			d.LastUpdated = m.LastUpdated
		}
	}
}

// MatchFilter will return true if a detail matches the filter criteria
// empty elements are ignored
func (d *Detail) MatchFilter(f *Filter) bool {
	switch {
	case f.Exchange != "" && !strings.EqualFold(d.Exchange, f.Exchange):
		return false
	case f.AssetType != asset.Empty && d.AssetType != f.AssetType:
		return false
	case !f.Pair.IsEmpty() && !d.Pair.Equal(f.Pair):
		return false
	case f.OrderID != "" && d.OrderID != f.OrderID:
		return false
	case f.Type != UnknownType && f.Type != AnyType && d.Type != f.Type:
		return false
	case f.Side != UnknownSide && f.Side != AnySide && d.Side != f.Side:
		return false
	case f.Status != UnknownStatus && f.Status != AnyStatus && d.Status != f.Status:
		return false
	case f.ClientOrderID != "" && d.ClientOrderID != f.ClientOrderID:
		return false
	case f.ClientID != "" && d.ClientID != f.ClientID:
		return false
	case f.InternalOrderID != uuid.Nil() && d.InternalOrderID != f.InternalOrderID:
		return false
	case f.AccountID != "" && d.AccountID != f.AccountID:
		return false
	default:
		return true
	}
}

// IsActive returns true if an order has a status that indicates it is currently
// available on the exchange
func (d *Detail) IsActive() bool {
	// A venue can accept only the quote budget when both sizes are supplied
	// for a market order. The submitted base quantity cannot establish completion.
	quoteSized := d.QuoteAmount > 0 && (d.Amount == 0 || d.Type == Market)
	return d.Status != UnknownStatus &&
		(quoteSized || d.Amount > max(0, d.ExecutedAmount)) &&
		activeStatuses&d.Status == d.Status
}

// IsInactive returns true if an order has a status that indicates it is
// currently not available on the exchange
func (d *Detail) IsInactive() bool {
	if d.QuoteAmount > 0 && (d.Amount == 0 || d.Type == Market) {
		return d.Status.IsInactive()
	}
	return d.Amount <= max(0, d.ExecutedAmount) ||
		d.Status.IsInactive()
}

// IsInactive returns true if the status indicates it is
// currently not available on the exchange
func (s Status) IsInactive() bool {
	return s != UnknownStatus && inactiveStatuses&s == s
}

// WasOrderPlaced returns true if an order has a status that indicates that it
// was accepted by an exchange.
func (d *Detail) WasOrderPlaced() bool {
	if d.Status == UnknownStatus || d.Status == AnyStatus {
		return false
	}
	return notPlaced&d.Status != d.Status
}

// GenerateInternalOrderID sets a new V4 order ID if one is not already set
func (d *Detail) GenerateInternalOrderID() {
	if d.InternalOrderID != uuid.Nil() {
		return
	}
	d.InternalOrderID = uuid.NewV4()
}

// CopyToPointer will return the address of a new copy of the order Detail
// WARNING: DO NOT DEREFERENCE USE METHOD Copy().
func (d *Detail) CopyToPointer() *Detail {
	return new(d.Copy())
}

// Copy makes a full copy of underlying details NOTE: This is Addressable.
func (d *Detail) Copy() Detail {
	c := *d
	if len(d.Trades) > 0 {
		c.Trades = make([]TradeHistory, len(d.Trades))
		copy(c.Trades, d.Trades)
	}
	return c
}

// DeriveSubmitResponse records an acknowledged order as New and sets its
// timestamps to the current time. Callers can set a status reported by the venue.
func (s *Submit) DeriveSubmitResponse(orderID string) (*SubmitResponse, error) {
	if s == nil {
		return nil, errOrderSubmitIsNil
	}

	if orderID == "" {
		return nil, ErrOrderIDNotSet
	}

	return &SubmitResponse{
		Exchange:  s.Exchange,
		Type:      s.Type,
		Side:      s.Side,
		Pair:      s.Pair,
		AssetType: s.AssetType,

		TimeInForce:   s.TimeInForce,
		ReduceOnly:    s.ReduceOnly,
		Leverage:      s.Leverage,
		Price:         s.Price,
		Amount:        s.Amount,
		QuoteAmount:   s.QuoteAmount,
		TriggerPrice:  s.TriggerPrice,
		ClientID:      s.ClientID,
		ClientOrderID: s.ClientOrderID,
		MarginType:    s.MarginType,

		LastUpdated: time.Now(),
		Date:        time.Now(),
		Status:      New,
		OrderID:     orderID,
	}, nil
}

// AdjustBaseAmount will adjust the base amount of a submit response if the
// exchange has modified the amount. This is usually due to decimal place
// restrictions or rounding. This will return an error if the amount is zero
// or the submit response is nil.
func (s *SubmitResponse) AdjustBaseAmount(a float64) error {
	if s == nil {
		return errOrderSubmitResponseIsNil
	}

	if a <= 0 {
		return errAmountIsZero
	}

	if s.Amount == a {
		return nil
	}

	// Warning because amounts should conform to exchange requirements prior to
	// call but this is not fatal.
	log.Warnf(log.ExchangeSys, "Exchange %s: has adjusted OrderID: %s requested base amount from %v to %v",
		s.Exchange,
		s.OrderID,
		s.Amount,
		a)

	s.Amount = a
	return nil
}

// AdjustQuoteAmount will adjust the quote amount of a submit response if the
// exchange has modified the amount. This is usually due to decimal place
// restrictions or rounding. This will return an error if the amount is zero
// or the submit response is nil.
func (s *SubmitResponse) AdjustQuoteAmount(a float64) error {
	if s == nil {
		return errOrderSubmitResponseIsNil
	}

	if a <= 0 {
		return errAmountIsZero
	}

	if s.QuoteAmount == a {
		return nil
	}

	// Warning because amounts should conform to exchange requirements prior to
	// call but this is not fatal.
	log.Warnf(log.ExchangeSys, "Exchange %s: has adjusted OrderID: %s requested quote amount from %v to %v",
		s.Exchange,
		s.OrderID,
		s.Amount,
		a)

	s.QuoteAmount = a
	return nil
}

// DeriveDetail will construct an order detail when a successful submission
// has occurred. Has an optional parameter field internal uuid for internal
// management.
func (s *SubmitResponse) DeriveDetail(internal uuid.UUID) (*Detail, error) {
	if s == nil {
		return nil, errOrderSubmitResponseIsNil
	}

	return &Detail{
		Exchange:             s.Exchange,
		Type:                 s.Type,
		Side:                 s.Side,
		Pair:                 s.Pair,
		AssetType:            s.AssetType,
		TimeInForce:          s.TimeInForce,
		ReduceOnly:           s.ReduceOnly,
		Leverage:             s.Leverage,
		Price:                s.Price,
		Amount:               s.Amount,
		QuoteAmount:          s.QuoteAmount,
		TriggerPrice:         s.TriggerPrice,
		ClientID:             s.ClientID,
		ClientOrderID:        s.ClientOrderID,
		MarginType:           s.MarginType,
		BorrowSize:           s.BorrowSize,
		LoanApplyID:          s.LoanApplyID,
		InternalOrderID:      internal,
		LastUpdated:          s.LastUpdated,
		Date:                 s.Date,
		Status:               s.Status,
		OrderID:              s.OrderID,
		Trades:               s.Trades,
		Fee:                  s.Fee,
		FeeAsset:             s.FeeAsset,
		AverageExecutedPrice: s.AverageExecutedPrice,
		ExecutedAmount:       s.ExecutedAmount,
		RemainingAmount:      s.RemainingAmount,
		ExecutedQuoteAmount:  s.ExecutedQuoteAmount,
	}, nil
}

// CopyPointerOrderSlice returns a copy of all order detail and returns a slice
// of pointers.
func CopyPointerOrderSlice(old []*Detail) []*Detail {
	copySlice := make([]*Detail, len(old))
	for x := range old {
		copySlice[x] = old[x].CopyToPointer()
	}
	return copySlice
}

// DeriveModify populates a modify struct by the managed order details. Note:
// Price, Amount, Trigger price and order execution bools need to be changed
// in scope. This only derives identifiers for ease.
func (d *Detail) DeriveModify() (*Modify, error) {
	if d == nil {
		return nil, errOrderDetailIsNil
	}
	return &Modify{
		Exchange:      d.Exchange,
		OrderID:       d.OrderID,
		ClientOrderID: d.ClientOrderID,
		Type:          d.Type,
		Side:          d.Side,
		AssetType:     d.AssetType,
		Pair:          d.Pair,
	}, nil
}

// DeriveModifyResponse populates a modify response with its identifiers for
// cross exchange standard. NOTE: New OrderID and/or ClientOrderID plus any
// changes *might* need to be populated in scope.
func (m *Modify) DeriveModifyResponse() (*ModifyResponse, error) {
	if m == nil {
		return nil, errOrderDetailIsNil
	}
	return &ModifyResponse{
		Exchange:      m.Exchange,
		OrderID:       m.OrderID,
		ClientOrderID: m.ClientOrderID,
		Type:          m.Type,
		Side:          m.Side,
		AssetType:     m.AssetType,
		Pair:          m.Pair,
		TimeInForce:   m.TimeInForce,
		Price:         m.Price,
		Amount:        m.Amount,
		TriggerPrice:  m.TriggerPrice,
	}, nil
}

// DeriveCancel populates a cancel struct by the managed order details
func (d *Detail) DeriveCancel() (*Cancel, error) {
	if d == nil {
		return nil, errOrderDetailIsNil
	}
	return &Cancel{
		Exchange:      d.Exchange,
		OrderID:       d.OrderID,
		AccountID:     d.AccountID,
		ClientID:      d.ClientID,
		ClientOrderID: d.ClientOrderID,
		Type:          d.Type,
		Side:          d.Side,
		Pair:          d.Pair,
		AssetType:     d.AssetType,
	}, nil
}

// String implements the stringer interface
func (t Type) String() string {
	switch t {
	case StopMarket:
		return orderStopMarket
	case StopLimit:
		return orderStopLimit
	case Limit:
		return orderLimit
	case Market:
		return orderMarket
	case Stop:
		return orderStop
	case ConditionalStop:
		return orderConditionalStop
	case TWAP:
		return orderTWAP
	case Chase:
		return orderChase
	case TakeProfit:
		return orderTakeProfit
	case TakeProfitMarket:
		return orderTakeProfitMarket
	case TakeProfitLimit:
		return orderTakeProfitLimit
	case TrailingStop:
		return orderTrailingStop
	case TrailingStopLimit:
		return orderTrailingStopLimit
	case IOS:
		return orderIOS
	case Liquidation:
		return orderLiquidation
	case Trigger:
		return orderTrigger
	case LimitMaker:
		return orderLimitMaker
	case OCO:
		return orderOCO
	case Bracket:
		return orderBracket
	case OptimalLimit:
		return orderOptimalLimit
	case MarketMakerProtection:
		return orderMarketMakerProtection
	case AnyType:
		return orderAnyType
	default:
		return "UNKNOWN"
	}
}

// Lower returns the type lower case string
func (t Type) Lower() string {
	return strings.ToLower(t.String())
}

// Title returns the type titleized, eg "Limit"
func (t Type) Title() string {
	return cases.Title(language.English).String(t.String())
}

// String implements the stringer interface
func (s Side) String() string {
	switch s {
	case Buy:
		return "BUY"
	case Sell:
		return "SELL"
	case Bid:
		return "BID"
	case Ask:
		return "ASK"
	case Long:
		return "LONG"
	case Short:
		return "SHORT"
	case AnySide:
		return "ANY"
	case ClosePosition:
		return "CLOSE POSITION"
		// Backtester signal types below.
	case DoNothing:
		return "DO NOTHING"
	case TransferredFunds:
		return "TRANSFERRED FUNDS"
	case CouldNotBuy:
		return "COULD NOT BUY"
	case CouldNotSell:
		return "COULD NOT SELL"
	case CouldNotShort:
		return "COULD NOT SHORT"
	case CouldNotLong:
		return "COULD NOT LONG"
	case CouldNotCloseShort:
		return "COULD NOT CLOSE SHORT"
	case CouldNotCloseLong:
		return "COULD NOT CLOSE LONG"
	case MissingData:
		return "MISSING DATA"
	default:
		return "UNKNOWN"
	}
}

// Lower returns the side lower case string
func (s Side) Lower() string {
	return strings.ToLower(s.String())
}

// Title returns the side titleized, eg "Buy"
func (s Side) Title() string {
	return cases.Title(language.English).String(s.String())
}

// IsShort returns if the side is short
func (s Side) IsShort() bool {
	return s != UnknownSide && shortSide&s == s
}

// IsLong returns if the side is long
func (s Side) IsLong() bool {
	return s != UnknownSide && longSide&s == s
}

// Position converts a spot side to a futures position; eg BUY => LONG
// Returns UnknownSide with an ErrPositionSideUnsupported error unless s.IsLong or s.IsShort
func (s Side) Position() (Side, error) {
	switch {
	case s.IsLong():
		return Long, nil
	case s.IsShort():
		return Short, nil
	}
	return UnknownSide, ErrPositionSideUnsupported
}

// String implements the stringer interface
func (s Status) String() string {
	switch s {
	case AnyStatus:
		return "ANY"
	case New:
		return "NEW"
	case Active:
		return "ACTIVE"
	case PartiallyCancelled:
		return "PARTIALLY_CANCELLED"
	case PartiallyFilled:
		return "PARTIALLY_FILLED"
	case PartiallyFilledCancelled:
		return "PARTIALLY_FILLED_CANCELED"
	case Filled:
		return "FILLED"
	case Cancelled:
		return "CANCELLED"
	case PendingCancel:
		return "PENDING_CANCEL"
	case InsufficientBalance:
		return "INSUFFICIENT_BALANCE"
	case MarketUnavailable:
		return "MARKET_UNAVAILABLE"
	case Rejected:
		return "REJECTED"
	case Expired:
		return "EXPIRED"
	case Hidden:
		return "HIDDEN"
	case Open:
		return "OPEN"
	case AutoDeleverage:
		return "ADL"
	case Closed:
		return "CLOSED"
	case Pending:
		return "PENDING"
	case Cancelling:
		return "CANCELLING"
	case Liquidated:
		return "LIQUIDATED"
	case STP:
		return "SELF_TRADE_PREVENTION"
	default:
		return "UNKNOWN"
	}
}

// InferExecutionAndTimes infers missing execution information and times
// when available
func (d *Detail) InferExecutionAndTimes() {
	if d.LastUpdated.IsZero() {
		if d.CloseTime.IsZero() {
			d.LastUpdated = d.Date
		} else {
			d.LastUpdated = d.CloseTime
		}
	}

	// Derivative execution amounts may count contracts rather than base units.
	if d.ExecutedAmount > 0 && d.AverageExecutedPrice == 0 && d.ExecutedQuoteAmount != 0 && !d.AssetType.IsDerivative() {
		d.AverageExecutedPrice = d.ExecutedQuoteAmount / d.ExecutedAmount
	}
}

// FilterOrdersBySide removes any order details that don't match the order
// status provided
func FilterOrdersBySide(orders *[]Detail, side Side) {
	if AnySide == side || len(*orders) == 0 {
		return
	}

	target := 0
	for i := range *orders {
		if (*orders)[i].Side == UnknownSide || (*orders)[i].Side == side {
			(*orders)[target] = (*orders)[i]
			target++
		}
	}
	*orders = (*orders)[:target]
}

// FilterOrdersByType removes any order details that don't match the order type
// provided
func FilterOrdersByType(orders *[]Detail, orderType Type) {
	if AnyType == orderType || len(*orders) == 0 {
		return
	}

	target := 0
	for i := range *orders {
		if (*orders)[i].Type == UnknownType || (*orders)[i].Type == orderType {
			(*orders)[target] = (*orders)[i]
			target++
		}
	}
	*orders = (*orders)[:target]
}

// FilterOrdersByTimeRange removes any OrderDetails outside of the time range
func FilterOrdersByTimeRange(orders *[]Detail, startTime, endTime time.Time) error {
	if len(*orders) == 0 {
		return nil
	}

	if err := common.StartEndTimeCheck(startTime, endTime); err != nil {
		if errors.Is(err, common.ErrDateUnset) {
			return nil
		}
		return fmt.Errorf("cannot filter orders by time range %w", err)
	}

	target := 0
	for i := range *orders {
		if ((*orders)[i].Date.Unix() >= startTime.Unix() && (*orders)[i].Date.Unix() <= endTime.Unix()) ||
			(*orders)[i].Date.IsZero() {
			(*orders)[target] = (*orders)[i]
			target++
		}
	}
	*orders = (*orders)[:target]
	return nil
}

// FilterOrdersByPairs removes any order details that do not match the
// provided currency pairs list. It is forgiving in that the provided pairs can
// match quote or base pairs
func FilterOrdersByPairs(orders *[]Detail, pairs []currency.Pair) {
	if len(pairs) == 0 ||
		(len(pairs) == 1 && pairs[0].IsEmpty()) ||
		len(*orders) == 0 {
		return
	}

	target := 0
	for x := range *orders {
		if (*orders)[x].Pair.IsEmpty() { // If pair not set then keep
			(*orders)[target] = (*orders)[x]
			target++
			continue
		}

		if slices.ContainsFunc(pairs, func(p currency.Pair) bool {
			return (*orders)[x].Pair.EqualIncludeReciprocal(p)
		}) {
			(*orders)[target] = (*orders)[x]
			target++
		}
	}
	*orders = (*orders)[:target]
}

// sortOrders sorts in place by cmpFn, or by its inverse when reverse is set
func sortOrders(orders *[]Detail, reverse bool, cmpFn func(a, b Detail) int) {
	if reverse {
		slices.SortFunc(*orders, func(a, b Detail) int { return cmpFn(b, a) })
		return
	}
	slices.SortFunc(*orders, cmpFn)
}

// SortOrdersByPrice the caller function to sort orders
func SortOrdersByPrice(orders *[]Detail, reverse bool) {
	sortOrders(orders, reverse, func(a, b Detail) int { return cmp.Compare(a.Price, b.Price) })
}

// SortOrdersByType the caller function to sort orders
func SortOrdersByType(orders *[]Detail, reverse bool) {
	sortOrders(orders, reverse, func(a, b Detail) int { return cmp.Compare(a.Type.String(), b.Type.String()) })
}

// SortOrdersByCurrency the caller function to sort orders
func SortOrdersByCurrency(orders *[]Detail, reverse bool) {
	sortOrders(orders, reverse, func(a, b Detail) int { return cmp.Compare(a.Pair.String(), b.Pair.String()) })
}

// SortOrdersByDate the caller function to sort orders
func SortOrdersByDate(orders *[]Detail, reverse bool) {
	sortOrders(orders, reverse, func(a, b Detail) int { return a.Date.Compare(b.Date) })
}

// SortOrdersBySide the caller function to sort orders
func SortOrdersBySide(orders *[]Detail, reverse bool) {
	sortOrders(orders, reverse, func(a, b Detail) int { return cmp.Compare(a.Side.String(), b.Side.String()) })
}

// StringToOrderSide for converting case insensitive order side
// and returning a real Side
func StringToOrderSide(side string) (Side, error) {
	side = strings.ToUpper(side)
	switch side {
	case Buy.String():
		return Buy, nil
	case Sell.String():
		return Sell, nil
	case Bid.String():
		return Bid, nil
	case Ask.String():
		return Ask, nil
	case Long.String():
		return Long, nil
	case Short.String():
		return Short, nil
	case AnySide.String():
		return AnySide, nil
	default:
		return UnknownSide, fmt.Errorf("%q %w", side, ErrSideIsInvalid)
	}
}

// UnmarshalJSON parses the JSON-encoded order side and stores the result
// It expects a quoted string input, and uses StringToOrderSide to parse it
func (s *Side) UnmarshalJSON(data []byte) (err error) {
	if !bytes.HasPrefix(data, []byte(`"`)) {
		// Note that we don't need to worry about invalid JSON here, it wouldn't have made it past the deserialiser far
		return fmt.Errorf("%w: expected a JSON string, got %s", ErrSideIsInvalid, data)
	}
	*s, err = StringToOrderSide(string(data[1 : len(data)-1])) // Remove quotes
	return err
}

// MarshalJSON returns the JSON-encoded order side
func (s Side) MarshalJSON() ([]byte, error) {
	return []byte(`"` + s.String() + `"`), nil
}

// MarshalBSONValue implements bson.ValueMarshaler, storing the Side as its string
func (s Side) MarshalBSONValue() (typ byte, data []byte, err error) {
	return bsonwire.TypeString, bsonwire.MarshalString(s.String()), nil
}

// UnmarshalBSONValue implements bson.ValueUnmarshaler. It matches the stored string against Side.String rather than
// using StringToOrderSide, which accepts only the sides an exchange reports. UnknownSide and any Side without a name of
// its own are stored as UnknownSide's string, and read back as UnknownSide.
func (s *Side) UnmarshalBSONValue(typ byte, data []byte) error {
	str, err := bsonwire.UnmarshalString(typ, data)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrSideIsInvalid, err)
	}
	if str == UnknownSide.String() {
		*s = UnknownSide
		return nil
	}
	for side := Buy; side != 0 && side <= MissingData; side <<= 1 {
		if side.String() == str {
			*s = side
			return nil
		}
	}
	return fmt.Errorf("%q %w", str, ErrSideIsInvalid)
}

// StringToOrderType for converting case insensitive order type
// and returning a real Type
func StringToOrderType(oType string) (Type, error) {
	oType = strings.ToUpper(oType)
	switch oType {
	case orderLimit, "EXCHANGE LIMIT":
		return Limit, nil
	case orderMarket, "EXCHANGE MARKET":
		return Market, nil
	case orderStop, "STOP LOSS", "STOP_LOSS", "EXCHANGE STOP":
		return Stop, nil
	case orderStopLimit, "EXCHANGE STOP LIMIT", "STOP_LIMIT":
		return StopLimit, nil
	case orderStopMarket, "STOP_MARKET":
		return StopMarket, nil
	case orderTrailingStop, "TRAILING STOP", "EXCHANGE TRAILING STOP", "MOVE_ORDER_STOP":
		return TrailingStop, nil
	case orderTrailingStopLimit:
		return TrailingStopLimit, nil
	case orderIOS:
		return IOS, nil
	case orderAnyType:
		return AnyType, nil
	case orderLimitMaker, "LIMIT MAKER":
		return LimitMaker, nil
	case orderTrigger:
		return Trigger, nil
	case orderOptimalLimit:
		return OptimalLimit, nil
	case orderOCO:
		return OCO, nil
	case orderConditionalStop:
		return ConditionalStop, nil
	case orderMarketMakerProtection:
		return MarketMakerProtection, nil
	case orderTWAP:
		return TWAP, nil
	case orderChase:
		return Chase, nil
	case orderTakeProfitMarket, "TAKE_PROFIT_MARKET":
		return TakeProfitMarket, nil
	case orderTakeProfitLimit, "TAKE_PROFIT_LIMIT":
		return TakeProfitLimit, nil
	case orderTakeProfit, "TAKE_PROFIT":
		return TakeProfit, nil
	case orderLiquidation:
		return Liquidation, nil
	case orderBracket, "TRIGGER_BRACKET":
		return Bracket, nil
	default:
		return UnknownType, fmt.Errorf("'%v' %w", oType, ErrUnrecognisedOrderType)
	}
}

// MarshalBSONValue implements bson.ValueMarshaler, storing the Type as its string
func (t Type) MarshalBSONValue() (typ byte, data []byte, err error) {
	return bsonwire.TypeString, bsonwire.MarshalString(t.String()), nil
}

// UnmarshalBSONValue implements bson.ValueUnmarshaler. UnknownType and any Type without a name of its own are stored as
// UnknownType's string, which StringToOrderType rejects as exchange input, and read back as UnknownType.
func (t *Type) UnmarshalBSONValue(typ byte, data []byte) error {
	str, err := bsonwire.UnmarshalString(typ, data)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrUnrecognisedOrderType, err)
	}
	if str == UnknownType.String() {
		*t = UnknownType
		return nil
	}
	v, err := StringToOrderType(str)
	if err != nil {
		return err
	}
	*t = v
	return nil
}

// StringToOrderStatus for converting case insensitive order status
// and returning a real Status
func StringToOrderStatus(status string) (Status, error) {
	status = strings.ToUpper(status)
	switch status {
	case AnyStatus.String():
		return AnyStatus, nil
	case New.String(), "PLACED", "ACCEPTED", "SUBMITTED":
		return New, nil
	case Active.String(), "STATUS_ACTIVE", "LIVE":
		return Active, nil
	case PartiallyFilled.String(), "PARTIAL-FILLED", "PARTIALLY MATCHED", "PARTIALLY FILLED", "PARTIALLYFILLED":
		return PartiallyFilled, nil
	case Filled.String(), "FULLY MATCHED", "FULLY FILLED", "ORDER_FULLY_TRANSACTED", "EFFECTIVE":
		return Filled, nil
	case PartiallyCancelled.String(), "PARTIAL-CANCELED", "PARTIALLY_CANCELED", "PARTIALLY CANCELLED", "ORDER_PARTIALLY_TRANSACTED":
		return PartiallyCancelled, nil
	case PartiallyFilledCancelled.String(), "PARTIALLYFILLEDCANCELED":
		return PartiallyFilledCancelled, nil
	case Open.String():
		return Open, nil
	case Closed.String(), "POSITION_CLOSED":
		return Closed, nil
	case Cancelled.String(), "CANCELED", "ORDER_CANCELLED", "MMP_CANCELED":
		return Cancelled, nil
	case Pending.String(), "SUSPENDED":
		return Pending, nil
	case PendingCancel.String(), "PENDING CANCEL", "PENDING CANCELLATION":
		return PendingCancel, nil
	case Rejected.String(), "FAILED", "ORDER_FAILED":
		return Rejected, nil
	case Expired.String():
		return Expired, nil
	case Hidden.String():
		return Hidden, nil
	case InsufficientBalance.String():
		return InsufficientBalance, nil
	case MarketUnavailable.String():
		return MarketUnavailable, nil
	case Cancelling.String():
		return Cancelling, nil
	case Liquidated.String():
		return Liquidated, nil
	case AutoDeleverage.String(), "AUTO_DELEVERAGED":
		return AutoDeleverage, nil
	case STP.String(), "STP":
		return STP, nil
	default:
		return UnknownStatus, fmt.Errorf("%q %w", status, errUnrecognisedOrderStatus)
	}
}

// MarshalBSONValue implements bson.ValueMarshaler, storing the Status as its string
func (s Status) MarshalBSONValue() (typ byte, data []byte, err error) {
	return bsonwire.TypeString, bsonwire.MarshalString(s.String()), nil
}

// UnmarshalBSONValue implements bson.ValueUnmarshaler. UnknownStatus and any Status without a name of its own are stored as
// UnknownStatus's string, which StringToOrderStatus rejects as exchange input, and read back as UnknownStatus.
func (s *Status) UnmarshalBSONValue(typ byte, data []byte) error {
	str, err := bsonwire.UnmarshalString(typ, data)
	if err != nil {
		return fmt.Errorf("%w: %w", errUnrecognisedOrderStatus, err)
	}
	if str == UnknownStatus.String() {
		*s = UnknownStatus
		return nil
	}
	v, err := StringToOrderStatus(str)
	if err != nil {
		return err
	}
	*s = v
	return nil
}

func (o *ClassificationError) Error() string {
	if o.OrderID != "" {
		return fmt.Sprintf("Exchange %s: OrderID: %s classification error: %v",
			o.Exchange,
			o.OrderID,
			o.Err)
	}
	return fmt.Sprintf("Exchange %s: classification error: %v",
		o.Exchange,
		o.Err)
}

// StandardCancel defines an option in the validator to make sure an ID is set
// for a standard cancel
func (c *Cancel) StandardCancel() validate.Checker {
	return validate.Check(func() error {
		if c.OrderID == "" {
			return ErrOrderIDNotSet
		}
		return nil
	})
}

// PairAssetRequired is a validation check for when a cancel request
// requires an asset type and currency pair to be present
func (c *Cancel) PairAssetRequired() validate.Checker {
	return validate.Check(func() error {
		if c.Pair.IsEmpty() {
			return ErrPairIsEmpty
		}

		if c.AssetType == asset.Empty {
			return ErrAssetNotSet
		}
		return nil
	})
}

// Validate checks internal struct requirements
func (c *Cancel) Validate(opt ...validate.Checker) error {
	if c == nil {
		return ErrCancelOrderIsNil
	}

	var errs error
	for _, o := range opt {
		err := o.Check()
		if err != nil {
			errs = common.AppendError(errs, err)
		}
	}
	return errs
}

// Validate checks internal struct requirements and returns filter requirement
// options for wrapper standardisation procedures.
func (g *MultiOrderRequest) Validate(opt ...validate.Checker) error {
	if g == nil {
		return ErrGetOrdersRequestIsNil
	}

	if !g.AssetType.IsValid() {
		return fmt.Errorf("%v %w", g.AssetType, asset.ErrNotSupported)
	}

	if g.Side == UnknownSide {
		return ErrSideIsInvalid
	}

	if g.Type == UnknownType {
		return ErrUnrecognisedOrderType
	}

	var errs error
	for _, o := range opt {
		err := o.Check()
		if err != nil {
			errs = common.AppendError(errs, err)
		}
	}
	return errs
}

// Filter reduces slice by optional fields
func (g *MultiOrderRequest) Filter(exch string, orders []Detail) FilteredOrders {
	filtered := make([]Detail, len(orders))
	copy(filtered, orders)
	FilterOrdersByPairs(&filtered, g.Pairs)
	FilterOrdersByType(&filtered, g.Type)
	FilterOrdersBySide(&filtered, g.Side)
	err := FilterOrdersByTimeRange(&filtered, g.StartTime, g.EndTime)
	if err != nil {
		log.Errorf(log.ExchangeSys, "%s %v", exch, err)
	}
	return filtered
}

// Validate checks internal struct requirements
func (m *Modify) Validate(opt ...validate.Checker) error {
	if m == nil {
		return ErrModifyOrderIsNil
	}

	if m.Pair.IsEmpty() {
		return ErrPairIsEmpty
	}

	if m.AssetType == asset.Empty {
		return ErrAssetNotSet
	}

	var errs error
	for _, o := range opt {
		err := o.Check()
		if err != nil {
			errs = common.AppendError(errs, err)
		}
	}
	if errs != nil {
		return errs
	}
	if m.ClientOrderID == "" && m.OrderID == "" {
		return ErrOrderIDNotSet
	}
	return nil
}

// String implements the stringer interface
func (t PriceType) String() string {
	switch t {
	case LastPrice:
		return "LastPrice"
	case IndexPrice:
		return "IndexPrice"
	case MarkPrice:
		return "MarkPrice"
	default:
		return ""
	}
}

// StringToPriceType for converting case insensitive order side
// and returning a real Side
func (t PriceType) StringToPriceType(priceType string) (PriceType, error) {
	priceType = strings.ToLower(priceType)
	switch priceType {
	case "lastprice", "":
		return LastPrice, nil
	case "indexprice":
		return IndexPrice, nil
	case "markprice":
		return MarkPrice, nil
	default:
		return UnknownPriceType, ErrUnknownPriceType
	}
}

// String implements the stringer interface
func (t TrackingMode) String() string {
	switch t {
	case Distance:
		return "distance"
	case Percentage:
		return "percentage"
	default:
		return ""
	}
}

// StringToTrackingMode converts TrackingMode instance from string
func StringToTrackingMode(mode string) TrackingMode {
	mode = strings.ToLower(mode)
	switch mode {
	case "distance":
		return Distance
	case "percentage":
		return Percentage
	default:
		return UnknownTrackingMode
	}
}

// Add adds a new orderID and status to the CancelAllResponse
func (c *CancelAllResponse) Add(orderID, status string) {
	if c.Status == nil {
		c.Status = make(map[string]string)
	}
	c.Status[orderID] = status
}
