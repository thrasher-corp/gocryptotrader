package mexc

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/mexc/mexc_proto_types"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	"github.com/thrasher-corp/gocryptotrader/exchanges/trade"
)

// wsUpdateSpotTicker merges a partial spot ticker update into the cached ticker and publishes it.
// MEXC splits the spot ticker over two channels, bookTicker carrying the best bid/offer only and
// miniTicker carrying last/high/low/volume, so each update must be applied on top of the current
// ticker instead of replacing it, otherwise every channel would blank the other one's fields.
func (e *Exchange) wsUpdateSpotTicker(ctx context.Context, cp currency.Pair, updated time.Time, apply func(*ticker.Price)) error {
	// bookTicker and miniTicker for one pair can land on different connections once subscriptions span
	// more than one, so serialise the read-merge-write of the cached ticker or concurrent updates race
	// and one is lost.
	e.wsTickerMu.Lock()
	defer e.wsTickerMu.Unlock()
	tick, err := e.GetCachedTicker(cp, asset.Spot)
	if err != nil {
		tick = &ticker.Price{Pair: cp, ExchangeName: e.Name, AssetType: asset.Spot}
	}
	apply(tick)
	tick.LastUpdated = updated
	if err := ticker.ProcessTicker(tick); err != nil {
		return err
	}
	return e.Websocket.DataHandler.Send(ctx, tick)
}

// wsUpdateSpotMiniTicker applies one miniTicker record to the cached spot ticker. The per-symbol
// miniTicker channel and the all-symbols miniTickers channel push the same record, so both go through
// here.
func (e *Exchange) wsUpdateSpotMiniTicker(ctx context.Context, cp currency.Pair, updated time.Time, body *mexc_proto_types.PublicMiniTickerV3Api) error {
	last, err := parseOptionalFloat(body.Price)
	if err != nil {
		return err
	}
	high, err := parseOptionalFloat(body.High)
	if err != nil {
		return err
	}
	low, err := parseOptionalFloat(body.Low)
	if err != nil {
		return err
	}
	// Measured against GET /api/v3/ticker/24hr for KASUSDT: miniTicker `quantity` is the base
	// asset volume and `volume` is the quote volume, the opposite of the REST field naming.
	baseVolume, err := parseOptionalFloat(body.Quantity)
	if err != nil {
		return err
	}
	quoteVolume, err := parseOptionalFloat(body.Volume)
	if err != nil {
		return err
	}
	return e.wsUpdateSpotTicker(ctx, cp, updated, func(t *ticker.Price) {
		setIfNonZero(&t.Last, last)
		setIfNonZero(&t.High, high)
		setIfNonZero(&t.Low, low)
		// Volume is legitimately zero on an idle symbol, so presence in the frame decides rather
		// than the value: setIfNonZero cannot tell an explicit "0" from an omitted field.
		if body.Quantity != "" {
			t.BaseVolume = baseVolume
		}
		if body.Volume != "" {
			t.QuoteVolume = quoteVolume
		}
	})
}

// parseOptionalFloat parses a numeric field which the exchange may omit entirely
func parseOptionalFloat(v string) (float64, error) {
	if v == "" {
		return 0, nil
	}
	return strconv.ParseFloat(v, 64)
}

// setIfNonZero keeps the previously known value when an update omits the field
func setIfNonZero(dst *float64, v float64) {
	if v != 0 {
		*dst = v
	}
}

// wsHandleBookTicker applies a book ticker push to the spot ticker
func (e *Exchange) wsHandleBookTicker(ctx context.Context, respRaw []byte, result *mexc_proto_types.PushDataV3ApiWrapper) error {
	body := result.GetPublicAggreBookTicker()
	if body == nil {
		return e.wsUnhandled(ctx, respRaw)
	}
	ask := orderbook.Level{}
	var err error
	// MEXC documents a valid book-ticker frame with one side empty (a bid with empty askPrice and
	// askQuantity, or the reverse). parseOptionalFloat reads those as zero so the present side still
	// applies and the absent side clears its cached values; a malformed non-empty number still errors.
	ask.Price, err = parseOptionalFloat(body.AskPrice)
	if err != nil {
		return err
	}
	ask.Amount, err = parseOptionalFloat(body.AskQuantity)
	if err != nil {
		return err
	}
	bid := orderbook.Level{}
	bid.Price, err = parseOptionalFloat(body.BidPrice)
	if err != nil {
		return err
	}
	bid.Amount, err = parseOptionalFloat(body.BidQuantity)
	if err != nil {
		return err
	}
	cp, err := e.MatchSymbolWithAvailablePairs(result.GetSymbol(), asset.Spot, false)
	if err != nil {
		return err
	}
	// The best bid/offer is published as a ticker fact only. It deliberately does not write to
	// the orderbook: the depth channel owns that book, and a one-level update against a
	// multi-level snapshot would insert a level the exchange never sent. Other exchanges in this
	// repository keep the same separation by never enabling a BBO channel alongside a depth one.
	return e.wsUpdateSpotTicker(ctx, cp, wsSendTime(result), func(t *ticker.Price) {
		t.Bid, t.BidSize = bid.Price, bid.Amount
		t.Ask, t.AskSize = ask.Price, ask.Amount
	})
}

// wsHandleMiniTicker applies a mini ticker push to the spot ticker
func (e *Exchange) wsHandleMiniTicker(ctx context.Context, respRaw []byte, result *mexc_proto_types.PushDataV3ApiWrapper) error {
	body := result.GetPublicMiniTicker()
	if body == nil {
		return e.wsUnhandled(ctx, respRaw)
	}
	cp, err := e.MatchSymbolWithAvailablePairs(body.Symbol, asset.Spot, false)
	if err != nil {
		return err
	}
	return e.wsUpdateSpotMiniTicker(ctx, cp, wsSendTime(result), body)
}

// wsHandleMiniTickers applies each enabled pair's entry in an all-symbols mini ticker push to its spot ticker
func (e *Exchange) wsHandleMiniTickers(ctx context.Context, respRaw []byte, result *mexc_proto_types.PushDataV3ApiWrapper) error {
	body := result.GetPublicMiniTickers()
	if body == nil {
		return e.wsUnhandled(ctx, respRaw)
	}
	updated := wsSendTime(result)
	var errs error
	for _, item := range body.Items {
		// The push covers every symbol whose price moved. Only enabled pairs are published: the
		// engine's sync manager rejects a ticker for any pair it does not track.
		cp, enabled, err := e.MatchSymbolCheckEnabled(item.Symbol, asset.Spot, false)
		if err != nil || !enabled {
			continue
		}
		// A symbol that fails, or whose ticker cannot be relayed, must not keep the rest of the frame out of the store
		if err := e.wsUpdateSpotMiniTicker(ctx, cp, updated, item); err != nil {
			errs = common.AppendError(errs, fmt.Errorf("%s: %w", item.Symbol, err))
		}
	}
	return errs
}

// wsHandleAggregatedDeals relays and saves the trades of an aggregated deals push
func (e *Exchange) wsHandleAggregatedDeals(ctx context.Context, respRaw []byte, result *mexc_proto_types.PushDataV3ApiWrapper) error {
	// Read both trade settings per frame so a feed switched on after setup takes effect straight
	// away; skip the work entirely when neither wants the trades. The private deals channel is
	// separate and carries the account's own fills.
	saveTradeData := e.IsSaveTradeDataEnabled()
	tradeFeed := e.IsTradeFeedEnabled()
	if !saveTradeData && !tradeFeed {
		return nil
	}
	cp, err := e.MatchSymbolWithAvailablePairs(result.GetSymbol(), asset.Spot, false)
	if err != nil {
		return err
	}
	body := result.GetPublicAggreDeals()
	if body == nil {
		return e.wsUnhandled(ctx, respRaw)
	}
	tradesDetail := make([]trade.Data, len(body.Deals))
	for t := range body.Deals {
		price, err := strconv.ParseFloat(body.Deals[t].Price, 64)
		if err != nil {
			return err
		}
		amount, err := strconv.ParseFloat(body.Deals[t].Quantity, 64)
		if err != nil {
			return err
		}
		tradesDetail[t] = trade.Data{
			TID:          body.Deals[t].TradeId,
			Exchange:     e.Name,
			CurrencyPair: cp,
			AssetType:    asset.Spot,
			Price:        price,
			Amount:       amount,
			Timestamp:    time.UnixMilli(body.Deals[t].Time),
			Side: func() order.Side {
				if body.Deals[t].TradeType == 1 {
					return order.Buy
				}
				return order.Sell
			}(),
		}
	}
	if tradeFeed {
		if err := e.Websocket.DataHandler.Send(ctx, tradesDetail); err != nil {
			return err
		}
	}
	if saveTradeData {
		// AddTradesToBuffer writes to the trades it is given, so hand it its own copy rather than
		// the slice already passed to the data handler.
		return trade.AddTradesToBuffer(slices.Clone(tradesDetail)...)
	}
	return nil
}

// wsHandleKline relays the forming candle of a kline push
func (e *Exchange) wsHandleKline(ctx context.Context, respRaw []byte, result *mexc_proto_types.PushDataV3ApiWrapper) error {
	body := result.GetPublicSpotKline()
	if body == nil {
		return e.wsUnhandled(ctx, respRaw)
	}
	cp, err := e.MatchSymbolWithAvailablePairs(result.GetSymbol(), asset.Spot, false)
	if err != nil {
		return err
	}
	interval, err := IntervalFromString(body.Interval)
	if err != nil {
		return err
	}
	klineData := kline.Candle{}
	// MEXC sends windowStart/windowEnd in whole seconds (measured live on BTCUSDT Min1:
	// windowStart=1788890580 => 2026-09-08 18:03:00Z). Reading windowEnd as milliseconds put
	// every candle near the Unix epoch. The candle is stamped with its open (windowStart), matching
	// this repository's kline convention that Candle.Time is the interval start.
	klineData.Time = time.Unix(body.WindowStart, 0)
	// `volume` is the base-asset volume; `amount` is the quote turnover (measured live for one
	// BTCUSDT candle: volume=0.11909876 base vs amount=9356.31 quote). Candle.Volume is base terms.
	if klineData.Volume, err = strconv.ParseFloat(body.Volume, 64); err != nil {
		return err
	}
	klineData.Low, err = strconv.ParseFloat(body.LowestPrice, 64)
	if err != nil {
		return err
	}
	klineData.High, err = strconv.ParseFloat(body.HighestPrice, 64)
	if err != nil {
		return err
	}
	klineData.Open, err = strconv.ParseFloat(body.OpeningPrice, 64)
	if err != nil {
		return err
	}
	klineData.Close, err = strconv.ParseFloat(body.ClosingPrice, 64)
	if err != nil {
		return err
	}
	// MEXC pushes a window repeatedly while it is open and never sends a closing frame, so every
	// candle relayed here is still forming. The routine manager matches kline.Item by value.
	klineData.ValidationIssues = kline.PartialCandle
	return e.Websocket.DataHandler.Send(ctx, kline.Item{
		Pair:     cp,
		Exchange: e.Name,
		Asset:    asset.Spot,
		Interval: interval,
		Candles:  []kline.Candle{klineData},
	})
}

// wsHandleLimitDepth loads a partial book depth push as an orderbook snapshot
func (e *Exchange) wsHandleLimitDepth(ctx context.Context, respRaw []byte, result *mexc_proto_types.PushDataV3ApiWrapper) error {
	cp, err := e.MatchSymbolWithAvailablePairs(result.GetSymbol(), asset.Spot, false)
	if err != nil {
		return err
	}
	body := result.GetPublicLimitDepths()
	if body == nil {
		return e.wsUnhandled(ctx, respRaw)
	}
	asks := make(orderbook.Levels, len(body.Asks))
	for a := range body.Asks {
		asks[a].Price, err = strconv.ParseFloat(body.Asks[a].Price, 64)
		if err != nil {
			return err
		}
		asks[a].Amount, err = strconv.ParseFloat(body.Asks[a].Quantity, 64)
		if err != nil {
			return err
		}
	}
	bids := make(orderbook.Levels, len(body.Bids))
	for b := range body.Bids {
		bids[b].Price, err = strconv.ParseFloat(body.Bids[b].Price, 64)
		if err != nil {
			return err
		}
		bids[b].Amount, err = strconv.ParseFloat(body.Bids[b].Quantity, 64)
		if err != nil {
			return err
		}
	}
	// version is the book's update id, the same sequence the REST depth snapshot reports as lastUpdateId
	var lastUpdateID int64
	if body.Version != "" {
		if lastUpdateID, err = strconv.ParseInt(body.Version, 10, 64); err != nil {
			return err
		}
	}
	return e.Websocket.Orderbook.LoadSnapshot(ctx, &orderbook.Book{
		Exchange:          e.Name,
		Asset:             asset.Spot,
		Bids:              bids,
		Asks:              asks,
		Pair:              cp,
		LastUpdated:       wsSendTime(result),
		LastUpdateID:      lastUpdateID,
		ValidateOrderbook: e.ValidateOrderbook,
	})
}

// wsHandleBookTickerBatch applies each item of a batched book ticker push to the spot ticker
func (e *Exchange) wsHandleBookTickerBatch(ctx context.Context, respRaw []byte, result *mexc_proto_types.PushDataV3ApiWrapper) error {
	cp, err := e.MatchSymbolWithAvailablePairs(result.GetSymbol(), asset.Spot, false)
	if err != nil {
		return err
	}
	body := result.GetPublicBookTickerBatch()
	if body == nil {
		return e.wsUnhandled(ctx, respRaw)
	}
	// Merge each item onto the cached ticker through the shared helper rather than sending fresh
	// ticker.Price values: the batch frame carries only the best bid/offer, so replacing the ticker
	// would blank the last/high/low/volume fields the miniTicker channel maintains.
	for a := range body.Items {
		// The batch frame uses the same representation as the single book-ticker, so a side can be
		// empty; parseOptionalFloat keeps the present side and clears the absent one (see above).
		bid, err := parseOptionalFloat(body.Items[a].BidPrice)
		if err != nil {
			return err
		}
		ask, err := parseOptionalFloat(body.Items[a].AskPrice)
		if err != nil {
			return err
		}
		bidSize, err := parseOptionalFloat(body.Items[a].BidQuantity)
		if err != nil {
			return err
		}
		askSize, err := parseOptionalFloat(body.Items[a].AskQuantity)
		if err != nil {
			return err
		}
		if err := e.wsUpdateSpotTicker(ctx, cp, wsSendTime(result), func(t *ticker.Price) {
			t.Bid, t.BidSize = bid, bidSize
			t.Ask, t.AskSize = ask, askSize
		}); err != nil {
			return err
		}
	}
	return nil
}
