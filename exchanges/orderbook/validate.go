package orderbook

import (
	"fmt"
	"math"

	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/log"
)

// Validate ensures that the orderbook items are correctly sorted and all fields are valid
// Bids should always go from a high price to a low price and Asks should always go from a low price to a higher price
func (b *Book) Validate() error {
	if err := common.NilGuard(b); err != nil {
		return err
	}
	if !b.ValidateOrderbook {
		return nil
	}
	return validate(b)
}

func validate(b *Book) error {
	// Some exchanges may return empty sides, but it's not an error
	// Options have empty sides too frequently for this warning to be useful
	if (len(b.Asks) == 0 || len(b.Bids) == 0) && !b.Asset.IsOptions() {
		log.Warnf(log.OrderBook, bookLengthIssue, b.Exchange, b.Pair, b.Asset, len(b.Bids), len(b.Asks))
	}
	err := checkAlignment(b.Bids, b.IsFundingRate, b.PriceDuplication, b.IDAlignment, b.ChecksumStringRequired, false, b.Exchange, b.Asset)
	if err != nil {
		return fmt.Errorf(bidLoadBookFailure, b.Exchange, b.Pair, b.Asset, err)
	}
	err = checkAlignment(b.Asks, b.IsFundingRate, b.PriceDuplication, b.IDAlignment, b.ChecksumStringRequired, true, b.Exchange, b.Asset)
	if err != nil {
		return fmt.Errorf(askLoadBookFailure, b.Exchange, b.Pair, b.Asset, err)
	}
	return nil
}

// checkAlignment validates an orderbook side is sequential and does not contain any invalid data
// Asks ascend and bids descend in price
func checkAlignment(depth Levels, fundingRate, priceDuplication, isIDAligned, requiresChecksumString, ascending bool, exch string, a asset.Item) error {
	for i := range depth {
		if math.IsNaN(depth[i].Price) {
			return errPriceNaN
		}
		if depth[i].Price == 0 {
			switch {
			case exch == "Bitfinex" && fundingRate: /* funding rate can be 0 it seems on Bitfinex */
			case a == asset.Spread: // A spread's price is the difference between its legs' prices
			default:
				return ErrPriceZero
			}
		}

		if depth[i].Amount <= 0 {
			return errAmountInvalid
		}
		if fundingRate && depth[i].Period == 0 {
			return errPeriodUnset
		}
		if requiresChecksumString && (depth[i].StrAmount == "" || depth[i].StrPrice == "") {
			return errChecksumStringNotSet
		}

		if i != 0 {
			prev := i - 1
			if ascending && depth[i].Price < depth[prev].Price || !ascending && depth[i].Price > depth[prev].Price {
				return errPriceOutOfOrder
			}
			if isIDAligned && depth[i].ID < depth[prev].ID {
				return errIDOutOfOrder
			}
			if !priceDuplication && depth[i].Price == depth[prev].Price {
				return errDuplication
			}
			if depth[i].ID != 0 && depth[i].ID == depth[prev].ID {
				return errIDDuplication
			}
		}
	}
	return nil
}
