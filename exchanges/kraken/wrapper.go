package kraken

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/common/cache"
	"github.com/thrasher-corp/gocryptotrader/common/key"
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/order/limits"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/deposit"
	"github.com/thrasher-corp/gocryptotrader/exchanges/fundingrate"
	"github.com/thrasher-corp/gocryptotrader/exchanges/futures"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/margin"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/protocol"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	"github.com/thrasher-corp/gocryptotrader/exchanges/trade"
	"github.com/thrasher-corp/gocryptotrader/log"
	"github.com/thrasher-corp/gocryptotrader/portfolio/withdraw"
	"github.com/thrasher-corp/gocryptotrader/types/decimal"
)

var (
	errUnknownOrderType            = errors.New("unknown order type")
	errUnknownOrderStatus          = errors.New("unknown order status")
	errOrderEditFailed             = errors.New("order edit failed")
	errReadingAssetPairs           = errors.New("error reading asset pairs")
	errOrderEditImmediateOrCancel  = errors.New("order edit applied as immediate or cancel and its unfilled part removed")
	errNoDepositMethods            = errors.New("no deposit methods")
	errDepositMethodUnknown        = errors.New("deposit method not offered")
	errNoWithdrawalMethods         = errors.New("no withdrawal methods")
	errTradeFeeMissing             = errors.New("trade fee missing")
	errInvalidLeverage             = errors.New("invalid leverage")
	errRiskManagementUnsupported   = errors.New("take profit, stop loss and stop entry not supported")
	errSlippageUnsupported         = errors.New("slippage tolerance not supported")
	errNewClientOrderIDUnsupported = errors.New("new client order ID not supported")
	errTriggerPriceUnsupported     = errors.New("trigger price not supported")
	errTriggerPriceTypeUnsupported = errors.New("trigger price type not supported")
	errTrackingUnsupported         = errors.New("tracking the market not supported")
	errStopDirectionUnsupported    = errors.New("stop direction not supported")
	errAutoBorrowUnsupported       = errors.New("automatic borrowing and repayment not supported")
)

// offlineTakerFee is the taker fee of Kraken Pro's lowest volume tier, the most a spot trade is charged
const offlineTakerFee = 0.004

// futuresOrderSearchPages caps the pages of order events read to find how a futures order known by its fills ended.
// Order events cannot be filtered by order, and each page costs one of the 100 history tokens Kraken replenishes every
// 10 minutes
const futuresOrderSearchPages = 3

// maximumSpotCandles is how many closed candles Get OHLC Data serves beside the current one
const maximumSpotCandles = 720

// SetDefaults sets current default settings
func (e *Exchange) SetDefaults() {
	e.Name = "Kraken"
	e.Enabled = true
	e.Verbose = true
	e.API.CredentialsValidator.RequiresKey = true
	e.API.CredentialsValidator.RequiresSecret = true
	e.API.CredentialsValidator.RequiresBase64DecodeSecret = true

	for _, a := range []asset.Item{asset.Spot, asset.Futures} {
		ps := currency.PairStore{
			AssetEnabled:  true,
			RequestFormat: &currency.PairFormat{Uppercase: true},
			ConfigFormat:  &currency.PairFormat{Uppercase: true, Delimiter: currency.UnderscoreDelimiter},
		}
		if a == asset.Futures {
			ps.RequestFormat.Delimiter = currency.UnderscoreDelimiter
		}
		if err := e.SetAssetPairStore(a, ps); err != nil {
			log.Errorf(log.ExchangeSys, "%s error storing %q default asset formats: %s", e.Name, a, err)
		}
	}

	e.Features = exchange.Features{
		// Add Order takes a quote amount for market buys alone
		TradingRequirements: protocol.TradingRequirements{SpotMarketSellBase: true},
		Supports: exchange.FeaturesSupported{
			REST:      true,
			Websocket: true,
			RESTCapabilities: protocol.Features{
				TickerBatching:                 true,
				TickerFetching:                 true,
				KlineFetching:                  true,
				TradeFetching:                  true,
				OrderbookFetching:              true,
				AutoPairUpdates:                true,
				AccountInfo:                    true,
				GetOrder:                       true,
				GetOrders:                      true,
				CancelOrder:                    true,
				CancelOrders:                   true,
				SubmitOrder:                    true,
				ModifyOrder:                    true,
				UserTradeHistory:               true,
				CryptoDeposit:                  true,
				CryptoWithdrawal:               true,
				FiatDeposit:                    true,
				FiatWithdraw:                   true,
				TradeFee:                       true,
				FiatDepositFee:                 true,
				FiatWithdrawalFee:              true,
				CryptoDepositFee:               true,
				CryptoWithdrawalFee:            true,
				MultiChainDeposits:             true,
				MultiChainWithdrawals:          true,
				HasAssetTypeAccountSegregation: true,
				FundingRateFetching:            true,
				PredictedFundingRate:           true,
			},
			WebsocketCapabilities: protocol.Features{
				TickerFetching:     true,
				TradeFetching:      true,
				KlineFetching:      true,
				OrderbookFetching:  true,
				Subscribe:          true,
				Unsubscribe:        true,
				MessageCorrelation: true,
				SubmitOrder:        true,
				ModifyOrder:        true,
				CancelOrder:        true,
				CancelOrders:       true,
				GetOrders:          true,
				GetOrder:           true,
				AccountBalance:     true,
			},
			WithdrawPermissions: exchange.AutoWithdrawCryptoWithSetup |
				exchange.WithdrawCryptoWith2FA |
				exchange.AutoWithdrawFiatWithSetup |
				exchange.WithdrawFiatWith2FA,
			Kline: kline.ExchangeCapabilitiesSupported{
				DateRanges: true,
				Intervals:  true,
			},
			FuturesCapabilities: exchange.FuturesCapabilities{
				FundingRates: true,
				SupportedFundingRateFrequencies: map[kline.Interval]bool{
					kline.OneHour: true,
				},
				FundingRateBatching: map[asset.Item]bool{
					asset.Futures: true,
				},
				OpenInterest: exchange.OpenInterestSupport{
					Supported:          true,
					SupportsRestBatch:  true,
					SupportedViaTicker: true,
				},
			},
		},
		Enabled: exchange.FeaturesEnabled{
			AutoPairUpdates: true,
			Kline: kline.ExchangeCapabilitiesEnabled{
				Intervals: kline.DeployExchangeIntervals(
					kline.IntervalCapacity{Interval: kline.OneMin},
					kline.IntervalCapacity{Interval: kline.FiveMin},
					kline.IntervalCapacity{Interval: kline.FifteenMin},
					kline.IntervalCapacity{Interval: kline.ThirtyMin},
					kline.IntervalCapacity{Interval: kline.OneHour},
					kline.IntervalCapacity{Interval: kline.FourHour},
					// Kraken starts weekly and 15 day candles at multiples of their interval since the Unix epoch, a
					// Thursday, which kline does not align to, so they are built from daily candles
					kline.IntervalCapacity{Interval: kline.OneDay},
				),
				GlobalResultLimit: maximumSpotCandles,
			},
		},
		Subscriptions: defaultSubscriptions.Clone(),
	}

	var err error
	e.Requester, err = request.New(e.Name,
		common.NewHTTPClientWithTimeout(exchange.DefaultHTTPTimeout),
		request.WithLimiter(request.NewBasicRateLimit(krakenRateInterval, krakenRequestRate, 1)))
	if err != nil {
		log.Errorln(log.ExchangeSys, err)
	}
	e.API.Endpoints = e.NewEndpoints()
	err = e.API.Endpoints.SetDefaultEndpoints(map[exchange.URL]string{
		exchange.RestSpot:                   spotAPIURL,
		exchange.RestFutures:                futuresAPIURL,
		exchange.RestFuturesSupplementary:   futuresSupplementaryAPIURL,
		exchange.WebsocketSpot:              wsPublicURL,
		exchange.WebsocketSpotSupplementary: wsPrivateURL,
		// The level 3 order book endpoint is the other authenticated spot endpoint, as WebsocketSpotSupplementary holds
		// the private one
		exchange.WebsocketPrivate: wsLevel3URL,
		exchange.WebsocketFutures: wsFuturesURL,
	})
	if err != nil {
		log.Errorln(log.ExchangeSys, err)
	}
	e.Websocket = websocket.NewManager()
	e.WebsocketResponseMaxLimit = exchange.DefaultWebsocketResponseMaxLimit
	e.WebsocketResponseCheckTimeout = exchange.DefaultWebsocketResponseCheckTimeout
	e.spotBalances.active, e.spotOrders.active = e.websocketActive, e.websocketActive
	e.spotOrders.settledRetention = spotOrderReadRetention
	e.finishedSpotOrders = cache.New(finishedSpotOrdersCapacity)
}

// websocketActive reports whether the websocket is connected, or connecting, as it is until every connection has
// connected, which the REST refreshes its messages start keep to. Connecting is read first, so the websocket finishing
// connecting between the two reads still reads as active
func (e *Exchange) websocketActive() bool {
	return e.Websocket.IsConnecting() || e.Websocket.IsConnected()
}

// Setup sets current exchange configuration
func (e *Exchange) Setup(exch *config.Exchange) error {
	if err := exch.Validate(); err != nil {
		return err
	}
	if !exch.Enabled {
		e.SetEnabled(false)
		return nil
	}
	if err := e.SetupDefaults(exch); err != nil {
		return err
	}
	if !slices.ContainsFunc(e.Features.Subscriptions, subscribesFutures) {
		// The sync manager does not switch to REST for an order book of an asset the websocket supports while it is
		// connected, so futures' could be missing
		if err := e.DisableAssetWebsocketSupport(asset.Futures); err != nil {
			return err
		}
	}
	e.futuresOrders.setUp = time.Now()
	if err := e.Websocket.Setup(&websocket.ManagerSetup{
		ExchangeConfig:               exch,
		Features:                     &e.Features.Supports.WebsocketCapabilities,
		TradeFeed:                    e.Features.Enabled.TradeFeed,
		FillsFeed:                    e.Features.Enabled.FillsFeed,
		UseMultiConnectionManagement: true,
	}); err != nil {
		return err
	}
	setups, err := e.connectionSetups(exch)
	if err != nil {
		return err
	}
	for _, s := range setups {
		if err := e.Websocket.SetupNewConnection(s); err != nil {
			return err
		}
	}
	return nil
}

// subscribesFutures reports whether a subscription is for futures: one that names it, to a feed and depth GCT supports,
// or one for all assets to an account feed that futures has
func subscribesFutures(s *subscription.Subscription) bool {
	feed := channelName(s, asset.Futures)
	switch s.Asset {
	case asset.Futures:
		return validateFuturesSubscription(&subscription.Subscription{QualifiedChannel: feed, Levels: s.Levels}) == nil
	case asset.All:
		return slices.Contains(futuresAccountFeeds, feed)
	default:
		return false
	}
}

// Bootstrap seeds the asset names that spot pairs and balances are translated with
func (e *Exchange) Bootstrap(ctx context.Context) (continueBootstrap bool, err error) {
	if err := e.SeedAssets(ctx); err != nil {
		return true, fmt.Errorf("%s error seeding asset names: %w", e.Name, err)
	}
	return true, nil
}

// ensureAssetNames seeds the asset names when they have not been
func (e *Exchange) ensureAssetNames(ctx context.Context) error {
	if e.assetNames.seeded() {
		return nil
	}
	return e.SeedAssets(ctx)
}

// UpdateOrderExecutionLimits sets exchange execution order limits for an asset type
func (e *Exchange) UpdateOrderExecutionLimits(ctx context.Context, a asset.Item) error {
	var l []limits.MinMaxLevel
	switch a {
	case asset.Spot:
		pairs, err := e.GetAssetPairs(ctx, nil)
		if err != nil {
			return fmt.Errorf("%s error fetching %s pairs: %w", e.Name, a, err)
		}
		l = make([]limits.MinMaxLevel, 0, len(pairs))
		for name := range pairs {
			info := pairs[name]
			pair, ok := spotPairFromWebsocketName(info.WebsocketName)
			if !ok {
				continue
			}
			l = append(l, limits.MinMaxLevel{
				Key:                     key.NewExchangeAssetPair(e.Name, a, pair),
				PriceStepIncrementSize:  info.TickSize.Float64(),
				MinimumBaseAmount:       info.OrderMinimum.Float64(),
				MinimumQuoteAmount:      info.CostMinimum.Float64(),
				AmountStepIncrementSize: math.Pow10(-int(info.LotDecimals)),  //nolint:gosec // Kraken's decimals are small
				QuoteStepIncrementSize:  math.Pow10(-int(info.CostDecimals)), //nolint:gosec // Kraken's decimals are small
			})
		}
	case asset.Futures:
		instruments, err := e.GetFuturesInstruments(ctx, nil)
		if err != nil {
			return fmt.Errorf("%s error fetching %s instruments: %w", e.Name, a, err)
		}
		l = make([]limits.MinMaxLevel, 0, len(instruments.Instruments))
		for i := range instruments.Instruments {
			ins := &instruments.Instruments[i]
			if !ins.Tradeable || ins.IsExpired {
				continue
			}
			pair, err := currency.NewPairFromString(ins.Symbol)
			if err != nil {
				return err
			}
			// A negative precision requires a multiple of a power of ten
			step := math.Pow10(-int(ins.ContractValueTradePrecision))
			l = append(l, limits.MinMaxLevel{
				Key:                     key.NewExchangeAssetPair(e.Name, a, pair),
				PriceStepIncrementSize:  ins.TickSize,
				MinimumBaseAmount:       step,
				AmountStepIncrementSize: step,
				Listed:                  ins.OpeningDate,
				Expiry:                  ins.LastTradingTime,
			})
		}
	default:
		return fmt.Errorf("%w %q", asset.ErrNotSupported, a)
	}
	return limits.Load(l)
}

// spotPairFromWebsocketName returns the pair a websocket name, such as XBT/USD, names, which Kraken gives in
// alternative names
func spotPairFromWebsocketName(name string) (currency.Pair, bool) {
	base, quote, ok := strings.Cut(name, "/")
	if !ok || base == "" || quote == "" {
		return currency.EMPTYPAIR, false
	}
	return currency.NewPair(currency.NewCode(base), currency.NewCode(quote)), true
}

// FetchTradablePairs returns a list of the exchanges tradable pairs
func (e *Exchange) FetchTradablePairs(ctx context.Context, a asset.Item) (currency.Pairs, error) {
	switch a {
	case asset.Spot:
		pairs, err := e.GetAssetPairs(ctx, nil)
		if err != nil {
			return nil, err
		}
		resp := make(currency.Pairs, 0, len(pairs))
		for name := range pairs {
			if pairs[name].Status != "online" {
				continue
			}
			if pair, ok := spotPairFromWebsocketName(pairs[name].WebsocketName); ok {
				resp = append(resp, pair)
			}
		}
		return resp, nil
	case asset.Futures:
		instruments, err := e.GetFuturesInstruments(ctx, nil)
		if err != nil {
			return nil, err
		}
		resp := make(currency.Pairs, 0, len(instruments.Instruments))
		for i := range instruments.Instruments {
			if !instruments.Instruments[i].Tradeable || instruments.Instruments[i].IsExpired {
				continue
			}
			pair, err := currency.NewPairFromString(instruments.Instruments[i].Symbol)
			if err != nil {
				return nil, err
			}
			resp = append(resp, pair)
		}
		return resp, nil
	default:
		return nil, fmt.Errorf("%w %q", asset.ErrNotSupported, a)
	}
}

// UpdateTradablePairs updates the exchanges available pairs and stores them in the exchanges config
func (e *Exchange) UpdateTradablePairs(ctx context.Context) error {
	// A failing asset, such as spot while maintenance takes every pair offline, does not stop the others from updating
	var errs error
	var updated bool
	for _, a := range e.GetAssetTypes(false) {
		pairs, err := e.FetchTradablePairs(ctx, a)
		if err == nil {
			err = e.UpdatePairs(pairs, a, false)
		}
		if err != nil {
			errs = common.AppendError(errs, fmt.Errorf("%s: %w", a, err))
			continue
		}
		updated = true
	}
	// With no asset updated no pair is enabled, as it would be chosen from pairs no refresh confirmed
	if !updated {
		return errs
	}
	// Once an asset has updated EnsureOnePairEnabled runs, but a failed asset's error is the one returned, as the pairs
	// it did not fetch may be why no pair could be enabled
	if err := e.EnsureOnePairEnabled(); err != nil && errs == nil {
		return err
	}
	return errs
}

// UpdateTickers updates the ticker for all currency pairs of a given asset type
func (e *Exchange) UpdateTickers(ctx context.Context, a asset.Item) error {
	var prices []ticker.Price
	switch a {
	case asset.Spot:
		tickers, err := e.GetTickerInformation(ctx, &TickerInformationRequest{DisplayNames: true})
		if err != nil {
			return err
		}
		prices = make([]ticker.Price, 0, len(tickers))
		for symbol := range tickers {
			t := tickers[symbol]
			pair, err := e.pairFromDisplaySymbol(symbol)
			if err != nil {
				return err
			}
			if ok, err := e.CurrencyPairs.IsPairAvailable(pair, a); err != nil || !ok {
				continue
			}
			prices = append(prices, ticker.Price{
				Last:                       t.LastTradeClosed.Price.Float64(),
				LastSize:                   t.LastTradeClosed.LotVolume.Float64(),
				VolumeWeightedAveragePrice: t.VolumeWeightedAveragePrice.Last24Hours.Float64(),
				High:                       t.High.Last24Hours.Float64(),
				Low:                        t.Low.Last24Hours.Float64(),
				Bid:                        t.Bid.Price.Float64(),
				BidSize:                    t.Bid.LotVolume.Float64(),
				Ask:                        t.Ask.Price.Float64(),
				AskSize:                    t.Ask.LotVolume.Float64(),
				BaseVolume:                 t.Volume.Last24Hours.Float64(),
				Open:                       t.OpeningPrice.Float64(),
				Pair:                       pair,
				ExchangeName:               e.Name,
				AssetType:                  a,
			})
		}
	case asset.Futures:
		tickers, err := e.GetFuturesTickers(ctx, nil)
		if err != nil {
			return err
		}
		prices = make([]ticker.Price, 0, len(tickers.Tickers))
		for i := range tickers.Tickers {
			t := &tickers.Tickers[i]
			pair, err := e.MatchSymbolWithAvailablePairs(t.Symbol, a, true)
			if err != nil {
				if errors.Is(err, currency.ErrPairNotFound) {
					continue
				}
				return err
			}
			baseVolume, quoteVolume := futuresTickerVolumes(t.Symbol, t.Volume24Hour, t.QuoteVolume24Hour)
			prices = append(prices, ticker.Price{
				Last:                       t.Last,
				LastSize:                   t.LastSize,
				VolumeWeightedAveragePrice: t.VolumeWeightedAveragePrice24Hour,
				High:                       t.High24Hour,
				Low:                        t.Low24Hour,
				Bid:                        t.Bid,
				BidSize:                    t.BidSize,
				Ask:                        t.Ask,
				AskSize:                    t.AskSize,
				BaseVolume:                 baseVolume,
				QuoteVolume:                quoteVolume,
				Open:                       t.Open24Hour,
				PercentChange24Hour:        t.Change24Hour,
				OpenInterest:               t.OpenInterest,
				MarkPrice:                  t.MarkPrice,
				IndexPrice:                 t.IndexPrice,
				Pair:                       pair,
				ExchangeName:               e.Name,
				AssetType:                  a,
				LastUpdated:                tickers.ServerTime,
			})
		}
	default:
		return fmt.Errorf("%w %q", asset.ErrNotSupported, a)
	}
	// A ticker the store rejects, such as a crossed book's, does not stop the others from being stored
	_, err := ticker.ProcessBatch(prices)
	return err
}

// futuresTickerVolumes maps a futures ticker's two volume figures onto base and quote volume. The quote volume is in
// the quote currency on every contract, while the volume is in the base currency only on a linear contract: an inverse
// contract is worth one unit of its quote currency, so Kraken reports its volume as the quote volume and no base volume
func futuresTickerVolumes(symbol string, volume, quoteVolume float64) (base, quote float64) {
	if inverseFuturesSymbol(symbol) {
		return 0, quoteVolume
	}
	return volume, quoteVolume
}

// inverseFuturesSymbol reports whether a futures symbol names an inverse contract. Kraken prefixes inverse perpetuals
// with PI and inverse fixed maturity futures with FI, and the ticker carries no contract type of its own
func inverseFuturesSymbol(symbol string) bool {
	prefix, _, _ := strings.Cut(strings.ToUpper(symbol), "_")
	return prefix == "PI" || prefix == "FI"
}

// UpdateTicker updates and returns the ticker for a currency pair
func (e *Exchange) UpdateTicker(ctx context.Context, p currency.Pair, a asset.Item) (*ticker.Price, error) {
	if err := e.UpdateTickers(ctx, a); err != nil {
		return nil, err
	}
	return ticker.GetTicker(e.Name, p, a)
}

// UpdateOrderbook updates and returns the orderbook for a currency pair
func (e *Exchange) UpdateOrderbook(ctx context.Context, p currency.Pair, a asset.Item) (*orderbook.Book, error) {
	if p.IsEmpty() {
		return nil, currency.ErrCurrencyPairEmpty
	}
	if err := e.CurrencyPairs.IsAssetEnabled(a); err != nil {
		return nil, err
	}
	book := &orderbook.Book{
		Exchange:          e.Name,
		Pair:              p,
		Asset:             a,
		ValidateOrderbook: e.ValidateOrderbook,
	}
	switch a {
	case asset.Spot:
		books, err := e.GetOrderBook(ctx, &OrderBookRequest{Pair: p, Count: 500, DisplayNames: true})
		if err != nil {
			return nil, err
		}
		// A request for one pair holds one book, keyed by the pair's display name. A level's timestamp is when it last
		// changed, so the latest is when the book last changed
		for _, b := range books {
			book.Bids = make(orderbook.Levels, len(b.Bids))
			for i := range b.Bids {
				book.Bids[i] = orderbook.Level{Price: b.Bids[i].Price.Float64(), Amount: b.Bids[i].Volume.Float64()}
				if t := b.Bids[i].Timestamp.Time(); t.After(book.LastUpdated) {
					book.LastUpdated = t
				}
			}
			book.Asks = make(orderbook.Levels, len(b.Asks))
			for i := range b.Asks {
				book.Asks[i] = orderbook.Level{Price: b.Asks[i].Price.Float64(), Amount: b.Asks[i].Volume.Float64()}
				if t := b.Asks[i].Timestamp.Time(); t.After(book.LastUpdated) {
					book.LastUpdated = t
				}
			}
		}
	case asset.Futures:
		resp, err := e.GetFuturesOrderbook(ctx, p)
		if err != nil {
			return nil, err
		}
		book.Bids = make(orderbook.Levels, len(resp.OrderBook.Bids))
		for i := range resp.OrderBook.Bids {
			book.Bids[i] = orderbook.Level{Price: resp.OrderBook.Bids[i].Price, Amount: resp.OrderBook.Bids[i].Size}
		}
		book.Asks = make(orderbook.Levels, len(resp.OrderBook.Asks))
		for i := range resp.OrderBook.Asks {
			book.Asks[i] = orderbook.Level{Price: resp.OrderBook.Asks[i].Price, Amount: resp.OrderBook.Asks[i].Size}
		}
		// Kraken sends bids in ascending price order
		book.Bids.SortBids()
		book.Asks.SortAsks()
		book.LastUpdated = resp.ServerTime
	default:
		return nil, fmt.Errorf("%w %q", asset.ErrNotSupported, a)
	}
	if err := book.Process(); err != nil {
		return nil, err
	}
	return orderbook.Get(e.Name, p, a)
}

// pinCredentials returns a context that signs its requests with the credentials ctx's are signed with now, for a call
// that looks them up more than once. The account's credentials can change while it runs, and the rest of its requests
// would then list, cancel or store for the new account what the first of them asked of the old one. Without valid
// credentials it returns ctx, as the first request reports why
func (e *Exchange) pinCredentials(ctx context.Context) context.Context {
	creds, err := e.GetCredentials(ctx)
	if err != nil {
		return ctx
	}
	return accounts.DeployCredentialsToContext(ctx, creds)
}

// UpdateAccountBalances retrieves currency balances
func (e *Exchange) UpdateAccountBalances(ctx context.Context, a asset.Item) (accounts.SubAccounts, error) {
	ctx = e.pinCredentials(ctx)
	var subAccts accounts.SubAccounts
	switch a {
	case asset.Spot:
		if err := e.ensureAssetNames(ctx); err != nil {
			return nil, err
		}
		requestedAt, requested := time.Now(), e.balancesSequence.Add(1)
		balances, err := e.GetExtendedBalance(ctx, nil)
		if err != nil {
			return nil, err
		}
		subAcct := accounts.NewSubAccount(a, "")
		for name, b := range balances {
			// Kraken's balance available for trading includes the unused part of a credit line and takes what is used
			// beyond it from the balance, so no more of the balance than that is available without borrowing. Decimal
			// sums keep float residues out of both
			free := b.Balance.Decimal().Add(b.Credit.Decimal()).Sub(b.CreditUsed.Decimal()).Sub(b.HoldTrade.Decimal())
			withoutBorrowing := b.Balance.Decimal().Sub(b.HoldTrade.Decimal())
			if free.LessThan(withoutBorrowing) {
				withoutBorrowing = free
			}
			subAcct.Balances.Set(e.assetCode(name), accounts.Balance{
				Total:                  b.Balance.Float64(),
				Hold:                   b.HoldTrade.Float64(),
				Free:                   max(free.InexactFloat64(), 0),
				AvailableWithoutBorrow: max(withoutBorrowing.InexactFloat64(), 0),
				Borrowed:               b.CreditUsed.Float64(),
			})
		}
		subAccts = accounts.SubAccounts{subAcct}
		err = e.saveSpotBalances(ctx, requested, subAccts)
		stampUnstoredBalances(subAccts, requestedAt)
		return subAccts, err
	case asset.Futures:
		creds, err := e.GetCredentials(ctx)
		if err != nil {
			return nil, err
		}
		requestedAt, requested := time.Now(), e.balancesSequence.Add(1)
		resp, err := e.GetFuturesAccounts(ctx)
		if err != nil {
			return nil, err
		}
		// Cash and margin accounts key balances by lowercase codes, such as xbt
		cash := accounts.NewSubAccount(a, "cash")
		for code, amount := range resp.Accounts.Cash.Balances {
			cash.Balances.Set(currency.NewCode(code).Upper(), accounts.Balance{Total: amount.Float64(), Free: amount.Float64()})
		}
		// An emptied wallet is saved too, so that the balances it held are cleared
		flex := accounts.NewSubAccount(a, "flex")
		for code, c := range resp.Accounts.Flex.Currencies {
			free := min(max(c.Available, 0), c.Quantity)
			flex.Balances.Set(currency.NewCode(code).Upper(), accounts.Balance{Total: c.Quantity, Hold: decimal.MustFromFloat(c.Quantity).Sub(decimal.MustFromFloat(free)).InexactFloat64(), Free: free})
		}
		subAccts = append(subAccts, cash, flex)
		marginCurrencies := make(map[string]currency.Code, len(resp.Accounts.MarginAccounts))
		for name := range resp.Accounts.MarginAccounts {
			m := resp.Accounts.MarginAccounts[name]
			marginCurrencies[name] = m.Currency
			marginAccount := accounts.NewSubAccount(a, name)
			for code, amount := range m.Balances {
				// Contract symbols, such as FI_XBTUSD_171215, key positions rather than balances
				if strings.Contains(code, "_") {
					continue
				}
				c, total := currency.NewCode(code).Upper(), amount.Float64()
				free := total
				// Available funds are in the account's currency, the only one it holds as margin
				if c.Equal(m.Currency) {
					free = min(max(m.Auxiliary.AvailableFunds, 0), total)
				}
				marginAccount.Balances.Set(c, accounts.Balance{Total: total, Hold: decimal.MustFromFloat(total).Sub(decimal.MustFromFloat(free)).InexactFloat64(), Free: free})
			}
			subAccts = append(subAccts, marginAccount)
		}
		e.saveFuturesMarginCurrencies(creds, requested, marginCurrencies)
		err = e.saveFuturesBalances(ctx, requested, subAccts)
		stampUnstoredBalances(subAccts, requestedAt)
		return subAccts, err
	default:
		return nil, fmt.Errorf("%w %q", asset.ErrNotSupported, a)
	}
}

// stampUnstoredBalances gives balances that Save left without a time the time their read was requested, so that those
// of a wallet updated while it was being read do not look newer than that update
func stampUnstoredBalances(subAccts accounts.SubAccounts, requestedAt time.Time) {
	for _, s := range subAccts {
		for c, b := range s.Balances {
			if b.UpdatedAt.IsZero() {
				b.UpdatedAt = requestedAt
				s.Balances[c] = b
			}
		}
	}
}

// saveSpotBalances stores the spot balances a read numbered requested in balancesSequence returned, unless a read
// requested after it has been stored: the balances channel's refreshes and the portfolio's polls read the balances
// concurrently, and a read that started first can finish last, which would store older balances over newer ones
func (e *Exchange) saveSpotBalances(ctx context.Context, requested uint64, subAccts accounts.SubAccounts) error {
	creds, err := e.GetCredentials(ctx)
	if err != nil {
		return err
	}
	e.spotBalancesRequestedMu.Lock()
	defer e.spotBalancesRequestedMu.Unlock()
	if requested < e.spotBalancesRequested[*creds] {
		return nil
	}
	if err := e.Accounts.Save(ctx, subAccts, true); err != nil {
		return err
	}
	if e.spotBalancesRequested == nil {
		e.spotBalancesRequested = make(map[accounts.Credentials]uint64)
	}
	e.spotBalancesRequested[*creds] = requested
	return nil
}

// saveFuturesBalances stores the futures wallets a read numbered requested in balancesSequence returned, except for
// balances stored after it was requested: the balances feed stores them as they change and other reads run
// concurrently, so a read that started first can finish last. A multi-collateral wallet storeUnifiedFlexWallet stores
// emptied, as the spot balances list the unified wallet's funds, replaces the read's in subAccts
func (e *Exchange) saveFuturesBalances(ctx context.Context, requested uint64, subAccts accounts.SubAccounts) error {
	creds, err := e.GetCredentials(ctx)
	if err != nil {
		return err
	}
	e.futuresBalancesMu.Lock()
	defer e.futuresBalancesMu.Unlock()
	save := make(accounts.SubAccounts, 0, len(subAccts))
	for i, read := range subAccts {
		if read.ID == "flex" {
			unified, err := e.storeUnifiedFlexWallet(ctx, creds)
			if err != nil {
				return err
			}
			if unified != nil {
				subAccts[i] = unified
				continue
			}
		}
		s, err := e.futuresWalletToStore(creds, requested, read)
		if err != nil {
			return err
		}
		if s != nil {
			save = append(save, s)
		}
	}
	if err := e.Accounts.Save(ctx, save, true); err != nil {
		return err
	}
	for _, s := range save {
		e.futuresWalletStored(creds, s.ID).recordWhole(requested)
	}
	return nil
}

// futuresWalletToStore returns the wallet that a read or a balances snapshot numbered n in balancesSequence stores
// whole, or nil when a store numbered after it has stored the wallet whole. A currency stored on its own after it
// keeps its stored balance, or stays out when none is stored. Such balances are saved from a copy, leaving w as read.
// futuresBalancesMu must be held
func (e *Exchange) futuresWalletToStore(creds *accounts.Credentials, n uint64, w *accounts.SubAccount) (*accounts.SubAccount, error) {
	stored := e.futuresWalletStored(creds, w.ID)
	if stored.whole > n {
		return nil, nil
	}
	s := w
	for c, at := range stored.currencies {
		if at <= n {
			continue
		}
		if s == w {
			s = accounts.NewSubAccount(w.AssetType, w.ID)
			maps.Copy(s.Balances, w.Balances)
		}
		delete(s.Balances, c)
		b, err := e.Accounts.GetBalance(w.ID, creds, w.AssetType, c)
		switch {
		case err == nil:
			s.Balances.Set(c, b)
		case !errors.Is(err, accounts.ErrNoBalances):
			return nil, err
		}
	}
	return s, nil
}

// storeUnifiedFlexWallet stores the multi-collateral wallet emptied, returning it, while spot is enabled and the
// balances feed has not reported it as a separate wallet for the credentials, so that spot reads keep a unified
// wallet's funds current; it returns nil otherwise, leaving the funds under futures. Kraken's futures accounts reply
// does not say whether the wallet is unified, so a wallet the feed has not reported is taken as unified, as leaving a
// separate wallet's funds uncounted until the feed reports it is safer than counting a unified wallet's twice. Balances
// stored for spot before it was disabled stay stored, as any disabled asset's do. The emptied wallet replaces whatever
// balances were stored, however recently, and forgets the reads and messages they came from, so they hold back none
// of the balances a separate wallet reports once the feed reports it separate. futuresBalancesMu must be held
func (e *Exchange) storeUnifiedFlexWallet(ctx context.Context, creds *accounts.Credentials) (*accounts.SubAccount, error) {
	if unified, reported := e.futuresUnifiedWallets[*creds]; (reported && !unified) || !slices.Contains(e.GetAssetTypes(true), asset.Spot) {
		return nil, nil
	}
	flex := accounts.NewSubAccount(asset.Futures, "flex")
	if err := e.Accounts.Save(ctx, accounts.SubAccounts{flex}, true); err != nil {
		return nil, err
	}
	stored := e.futuresWalletStored(creds, flex.ID)
	stored.whole, stored.currencies = 0, make(map[currency.Code]uint64)
	return flex, nil
}

// recordWhole records a store of the whole wallet numbered n, keeping the highest number recorded
func (s *futuresWalletStores) recordWhole(n uint64) {
	s.whole = max(s.whole, n)
}

// recordCurrency records a store of currency c on its own numbered n, keeping the highest number recorded
func (s *futuresWalletStores) recordCurrency(c currency.Code, n uint64) {
	s.currencies[c] = max(s.currencies[c], n)
}

// currencyStoredAfter reports whether a store numbered after n has stored currency c, with the whole wallet or on its
// own
func (s *futuresWalletStores) currencyStoredAfter(c currency.Code, n uint64) bool {
	return s.whole > n || s.currencies[c] > n
}

// futuresWalletStored returns the numbers of the reads and messages a futures wallet's stored balances came from,
// adding an empty record for a wallet without one. futuresBalancesMu must be held
func (e *Exchange) futuresWalletStored(creds *accounts.Credentials, wallet string) *futuresWalletStores {
	if e.futuresWalletsStored == nil {
		e.futuresWalletsStored = make(map[accounts.Credentials]map[string]*futuresWalletStores)
	}
	wallets, ok := e.futuresWalletsStored[*creds]
	if !ok {
		wallets = make(map[string]*futuresWalletStores)
		e.futuresWalletsStored[*creds] = wallets
	}
	stored, ok := wallets[wallet]
	if !ok {
		stored = &futuresWalletStores{currencies: make(map[currency.Code]uint64)}
		wallets[wallet] = stored
	}
	return stored
}

// saveFuturesMarginCurrencies records the currency of each single-collateral margin account a futures read numbered
// requested in balancesSequence listed, unless a read requested after it has recorded them, as each read replaces them
// whole
func (e *Exchange) saveFuturesMarginCurrencies(creds *accounts.Credentials, requested uint64, currencies map[string]currency.Code) {
	e.futuresMarginCurrenciesMu.Lock()
	defer e.futuresMarginCurrenciesMu.Unlock()
	if requested < e.futuresMarginCurrencies[*creds].requested {
		return
	}
	if e.futuresMarginCurrencies == nil {
		e.futuresMarginCurrencies = make(map[accounts.Credentials]futuresMarginRead)
	}
	e.futuresMarginCurrencies[*creds] = futuresMarginRead{requested: requested, currencies: currencies}
}

// refreshSpotBalances stores the spot balances Get Extended Balance returns, for a refresh the balances channel starts,
// asking for the refresh again when the read fails, or once more after the first read started after a ledger update,
// as a read soon after it can predate it
func (e *Exchange) refreshSpotBalances(ctx context.Context, keys []string) []string {
	updates := e.spotBalancesLedgerUpdates.Load()
	if _, err := e.UpdateAccountBalances(ctx, asset.Spot); err != nil {
		log.Errorf(log.WebsocketMgr, "%s spot balance refresh after a websocket balances message failed: %v", e.Name, err)
		return keys
	}
	// A failed read, or one started before an update, confirms nothing of it
	if e.spotBalancesConfirmed.Swap(updates) != updates {
		return keys
	}
	return nil
}

// assetCode returns the currency code of an asset Kraken names by its internal or display name, such as XBT for XXBT.
// A name the seeded names do not know is its own alternative name
func (e *Exchange) assetCode(name string) currency.Code {
	if alt, ok := e.assetNames.alternativeName(name); ok {
		return currency.NewCode(alt)
	}
	return currency.NewCode(name)
}

// GetAccountFundingHistory returns the recent deposits and withdrawals
func (e *Exchange) GetAccountFundingHistory(ctx context.Context) ([]exchange.FundingHistory, error) {
	ctx = e.pinCredentials(ctx)
	if err := e.ensureAssetNames(ctx); err != nil {
		return nil, err
	}
	deposits, err := e.GetRecentDepositsStatus(ctx, nil)
	if err != nil {
		return nil, err
	}
	withdrawals, err := e.GetRecentWithdrawalsStatus(ctx, nil)
	if err != nil {
		return nil, err
	}
	resp := make([]exchange.FundingHistory, 0, len(deposits.Deposits)+len(withdrawals.Withdrawals))
	for i := range deposits.Deposits {
		d := &deposits.Deposits[i]
		resp = append(resp, exchange.FundingHistory{
			ExchangeName:    e.Name,
			Status:          d.Status,
			TransferID:      d.ReferenceID,
			Description:     d.Method,
			Timestamp:       d.Time.Time(),
			Currency:        e.assetCode(d.Asset.String()).String(),
			Amount:          d.Amount.Float64(),
			Fee:             d.Fee.Float64(),
			TransferType:    "deposit",
			CryptoToAddress: d.Information,
			CryptoTxID:      d.TransactionID,
		})
	}
	for i := range withdrawals.Withdrawals {
		w := &withdrawals.Withdrawals[i]
		resp = append(resp, exchange.FundingHistory{
			ExchangeName:    e.Name,
			Status:          w.Status,
			TransferID:      w.ReferenceID,
			Description:     w.Method,
			Timestamp:       w.Time.Time(),
			Currency:        e.assetCode(w.Asset.String()).String(),
			Amount:          w.Amount.Float64(),
			Fee:             w.Fee.Float64(),
			TransferType:    "withdrawal",
			CryptoToAddress: w.Information,
			CryptoTxID:      w.TransactionID,
			CryptoChain:     w.Network,
		})
	}
	return resp, nil
}

// GetWithdrawalsHistory returns the recent withdrawals of a currency, or of every currency when it is empty
func (e *Exchange) GetWithdrawalsHistory(ctx context.Context, c currency.Code, _ asset.Item) ([]exchange.WithdrawalHistory, error) {
	if err := e.ensureAssetNames(ctx); err != nil {
		return nil, err
	}
	withdrawals, err := e.GetRecentWithdrawalsStatus(ctx, &RecentTransfersStatusRequest{Asset: c})
	if err != nil {
		return nil, err
	}
	resp := make([]exchange.WithdrawalHistory, len(withdrawals.Withdrawals))
	for i := range withdrawals.Withdrawals {
		w := &withdrawals.Withdrawals[i]
		resp[i] = exchange.WithdrawalHistory{
			Status:          w.Status,
			TransferID:      w.ReferenceID,
			Description:     w.Method,
			Timestamp:       w.Time.Time(),
			Currency:        e.assetCode(w.Asset.String()).String(),
			Amount:          w.Amount.Float64(),
			Fee:             w.Fee.Float64(),
			TransferType:    "withdrawal",
			CryptoToAddress: w.Information,
			CryptoTxID:      w.TransactionID,
			CryptoChain:     w.Network,
		}
	}
	return resp, nil
}

// GetRecentTrades returns the most recent trades for a currency and asset
func (e *Exchange) GetRecentTrades(ctx context.Context, p currency.Pair, a asset.Item) ([]trade.Data, error) {
	var resp []trade.Data
	switch a {
	case asset.Spot:
		trades, err := e.GetTrades(ctx, &RecentTradesRequest{Pair: p, DisplayNames: true})
		if err != nil {
			return nil, err
		}
		resp = e.spotTrades(trades, p)
	case asset.Futures:
		trades, err := e.GetFuturesTradeHistory(ctx, &FuturesTradeHistoryRequest{Pair: p})
		if err != nil {
			return nil, err
		}
		resp = make([]trade.Data, 0, len(trades.History))
		for i := range trades.History {
			t := &trades.History[i]
			side, err := order.StringToOrderSide(t.Side)
			if err != nil {
				return nil, err
			}
			resp = append(resp, trade.Data{
				TID:          t.UID,
				Exchange:     e.Name,
				CurrencyPair: p,
				AssetType:    a,
				Side:         side,
				Price:        t.Price,
				Amount:       t.Size.Float64(),
				Timestamp:    t.Time,
			})
		}
	default:
		return nil, fmt.Errorf("%w %q", asset.ErrNotSupported, a)
	}
	if err := e.AddTradesToBuffer(resp...); err != nil {
		return nil, err
	}
	trade.SortByDate(resp)
	return resp, nil
}

// spotTrades converts the trades of a request for one pair, which holds one pair's trades
func (e *Exchange) spotTrades(trades *RecentTradesResponse, p currency.Pair) []trade.Data {
	var resp []trade.Data
	for _, pairTrades := range trades.Trades {
		resp = slices.Grow(resp, len(pairTrades))
		for i := range pairTrades {
			side := order.Buy
			if pairTrades[i].Side == "s" {
				side = order.Sell
			}
			resp = append(resp, trade.Data{
				TID:          strconv.FormatUint(pairTrades[i].TradeID, 10),
				Exchange:     e.Name,
				CurrencyPair: p,
				AssetType:    asset.Spot,
				Side:         side,
				Price:        pairTrades[i].Price.Float64(),
				Amount:       pairTrades[i].Volume.Float64(),
				Timestamp:    pairTrades[i].Time.Time(),
			})
		}
	}
	return resp
}

// GetHistoricTrades returns historic trade data within the timeframe provided
func (e *Exchange) GetHistoricTrades(ctx context.Context, p currency.Pair, a asset.Item, from, to time.Time) ([]trade.Data, error) {
	if err := common.StartEndTimeCheck(from, to); err != nil {
		return nil, err
	}
	var resp []trade.Data
	switch a {
	case asset.Spot:
		since := from
		var lastTradeID uint64
		for {
			trades, err := e.GetTrades(ctx, &RecentTradesRequest{Pair: p, Since: since, DisplayNames: true})
			if err != nil {
				return nil, err
			}
			// Since is inclusive, so each page repeats the trade the previous page ended on
			for name, pairTrades := range trades.Trades {
				pairTrades = slices.DeleteFunc(pairTrades, func(t RecentTrade) bool { return t.TradeID <= lastTradeID })
				if len(pairTrades) != 0 {
					lastTradeID = pairTrades[len(pairTrades)-1].TradeID
				}
				trades.Trades[name] = pairTrades
			}
			page := e.spotTrades(trades, p)
			for i := range page {
				if !page[i].Timestamp.Before(from) && !page[i].Timestamp.After(to) {
					resp = append(resp, page[i])
				}
			}
			next := trades.Last.Time()
			// The cursor stops advancing once every trade since it has been returned. It can also run past the time the page's
			// last trade shows, which the next page's trades can share, so that time decides the window's end
			if len(page) == 0 || !next.After(since) || page[len(page)-1].Timestamp.After(to) {
				break
			}
			since = next
		}
	case asset.Futures:
		req := &FuturesHistoryMarketEventsRequest{Pair: p, Since: from, Before: to, Ascending: true}
		for {
			events, err := e.GetFuturesPublicExecutionEvents(ctx, req)
			if err != nil {
				return nil, err
			}
			for i := range events.Elements {
				x := &events.Elements[i].Event.Execution.Execution
				side, err := order.StringToOrderSide(x.TakerOrder.Direction)
				// Kraken sends Unknown for a direction it could not decode, which leaves the side unknown
				if err != nil && x.TakerOrder.Direction != "Unknown" {
					return nil, err
				}
				resp = append(resp, trade.Data{
					TID:          x.UID,
					Exchange:     e.Name,
					CurrencyPair: p,
					AssetType:    a,
					Side:         side,
					Price:        x.Price.Float64(),
					Amount:       x.Quantity.Float64(),
					Timestamp:    x.Timestamp.Time(),
				})
			}
			if events.ContinuationToken == "" || events.ContinuationToken == req.ContinuationToken {
				break
			}
			req.ContinuationToken = events.ContinuationToken
		}
	default:
		return nil, fmt.Errorf("%w %q", asset.ErrNotSupported, a)
	}
	if err := e.AddTradesToBuffer(resp...); err != nil {
		return nil, err
	}
	trade.SortByDate(resp)
	return resp, nil
}

// privateWebsocketAvailable reports whether spot orders can be placed over the private websocket connection, which
// connects only with private subscriptions and is used only while it holds one, as Kraken can refuse to trade on one whose
// private subscriptions it refused, such as when it refuses the websocket token. The connection reports one account's
// orders, so a request signed with another key goes over REST
func (e *Exchange) privateWebsocketAvailable(ctx context.Context) bool {
	if !e.Websocket.CanUseAuthenticatedWebsocketForWrapper() {
		return false
	}
	conn, err := e.Websocket.GetConnection(wsPrivateConnection)
	if err != nil || conn.Subscriptions().Len() == 0 {
		return false
	}
	creds, err := e.GetCredentials(ctx)
	return err == nil && sameAPIKey(creds, e.wsPrivateAccount.Load())
}

// SubmitOrder submits a new order. Kraken margins a spot order by its leverage and a futures order by the leverage
// preference set for its product, takes no slippage tolerance, and the wrapper attaches no take profit, stop loss or
// stop entry, so an order asking for any of those, or for a margin type other than cash on a spot order without
// leverage, which is the order it places, is refused rather than placed without it. So is a stop or take profit limit
// order without a limit price: Kraken triggers a futures one sent without it as a market order, and documents no
// default for a spot one's. The settings checkSubmitSettings lists are refused too, as are a stop or take profit order
// without a trigger price and a trailing stop without a tracking value
func (e *Exchange) SubmitOrder(ctx context.Context, s *order.Submit) (*order.SubmitResponse, error) {
	ctx = e.pinCredentials(ctx)
	if err := s.Validate(e.GetTradingRequirements()); err != nil {
		return nil, err
	}
	if s.MarginType != margin.Unset && (s.MarginType != margin.NoMargin || s.AssetType != asset.Spot || s.Leverage != 0) {
		return nil, fmt.Errorf("%w: %s", margin.ErrMarginTypeUnsupported, s.MarginType)
	}
	if s.RiskManagementModes != (order.RiskManagementModes{}) {
		return nil, errRiskManagementUnsupported
	}
	if s.SlippageTolerance != 0 {
		return nil, fmt.Errorf("%w: %v", errSlippageUnsupported, s.SlippageTolerance)
	}
	if s.Type.Is(order.Limit) && s.Price <= 0 {
		return nil, fmt.Errorf("%w: limit price %v", order.ErrPriceMustBeSetIfLimitOrder, s.Price)
	}
	switch s.AssetType {
	case asset.Spot:
		return e.submitSpotOrder(ctx, s)
	case asset.Futures:
		return e.submitFuturesOrder(ctx, s)
	default:
		return nil, fmt.Errorf("%w %q", asset.ErrNotSupported, s.AssetType)
	}
}

// checkSubmitSettings returns an error for a setting whose loss would change the order placed: a trigger price on an
// order type without one, a tracking mode or value on any but a trailing stop, a limit price that tracks the market, an
// end time on an order that would rest past it, a rising trigger on an order that triggers as the price falls, and
// automatic borrowing or repayment, as Kraken margins a spot order by its leverage
func checkSubmitSettings(s *order.Submit) error {
	stop, takeProfit, trailing := s.Type.Is(order.Stop), s.Type.Is(order.TakeProfit), s.Type == order.TrailingStop
	// Neither a market order nor an immediate or cancel or fill or kill limit order rests, so an end time changes nothing
	// for it. A triggered order waits for its trigger, whatever its time in force
	immediate := s.Type == order.Market || s.Type == order.Limit && (s.TimeInForce.Is(order.ImmediateOrCancel) || s.TimeInForce.Is(order.FillOrKill))
	switch {
	case s.TriggerPrice != 0 && (s.Type == order.Market || s.Type == order.Limit || trailing):
		return fmt.Errorf("%w: %v for a %s order", errTriggerPriceUnsupported, s.TriggerPrice, s.Type)
	case !trailing && (s.TrackingMode != order.UnknownTrackingMode || s.TrackingValue != 0):
		return fmt.Errorf("%w: %s order", errTrackingUnsupported, s.Type)
	case s.LimitTrackingMode != order.UnknownTrackingMode || s.LimitTrackingValue != 0:
		return fmt.Errorf("%w: limit price", errTrackingUnsupported)
	case !s.EndTime.IsZero() && !s.TimeInForce.Is(order.GoodTillTime) && !immediate:
		return fmt.Errorf("%w: only %s orders take an end time", order.ErrUnsupportedTimeInForce, order.GoodTillTime)
	case s.StopDirection == order.StopUp && ((stop || trailing) && s.Side.IsShort() || takeProfit && s.Side.IsLong()):
		return fmt.Errorf("%w: a %s %s order triggers as the price falls", errStopDirectionUnsupported, s.Side, s.Type)
	case s.AutoBorrow || s.AutoRepay:
		return errAutoBorrowUnsupported
	default:
		return nil
	}
}

// submitSpotOrder places a spot order over the private websocket connection when it is available, and REST otherwise
func (e *Exchange) submitSpotOrder(ctx context.Context, s *order.Submit) (*order.SubmitResponse, error) {
	orderType, err := spotOrderTypeString(s.Type)
	if err != nil {
		return nil, err
	}
	if err := checkSubmitSettings(s); err != nil {
		return nil, err
	}
	tif, err := spotTimeInForceString(s.TimeInForce)
	if err != nil {
		return nil, err
	}
	trigger, err := spotTriggerReference(s.TriggerPriceType)
	if err != nil {
		return nil, err
	}
	side, err := orderSideString(s.Side)
	if err != nil {
		return nil, err
	}
	if s.Type == order.TrailingStop && s.TrackingMode != order.Percentage && s.TrackingMode != order.Distance {
		return nil, fmt.Errorf("%w: %v", order.ErrUnknownTrackingMode, s.TrackingMode)
	}
	if s.Type == order.TrailingStop && s.TrackingValue == 0 {
		return nil, fmt.Errorf("%w: a trailing stop needs a tracking value", errInvalidOrderPrice)
	}
	if (s.Type.Is(order.Stop) || s.Type.Is(order.TakeProfit)) && s.TriggerPrice == 0 {
		return nil, fmt.Errorf("%w: a %s order needs a trigger price", errInvalidOrderPrice, s.Type)
	}
	if s.Leverage != 0 && (s.Leverage < 1 || s.Leverage > math.MaxUint32 || s.Leverage != math.Trunc(s.Leverage)) {
		return nil, fmt.Errorf("%w: %v, Kraken takes a whole number, such as 2 for 2:1", errInvalidLeverage, s.Leverage)
	}
	// Add Order takes a quote quantity for market buys alone, while websocket v2 requires a base quantity, so a market
	// buy sized in the quote currency goes over REST
	quoteSized := s.Type == order.Market && s.Side.IsLong() && s.QuoteAmount > 0
	if quoteSized && s.Leverage != 0 {
		return nil, fmt.Errorf("%w: a market buy sized in the quote currency", order.ErrSubmitLeverageNotSupported)
	}
	// Add Order reads a margin order's volume of 0 as closing its position in full, so every order but a market buy
	// sized in the quote currency needs a base amount
	if !quoteSized && s.Amount == 0 {
		return nil, fmt.Errorf("%w: a base amount is required, as Kraken takes a quote amount on a market buy alone", order.ErrAmountIsInvalid)
	}
	// Websocket v2 places a margin order at the pair's maximum leverage alone, so a leveraged order goes over REST too
	if !quoteSized && s.Leverage == 0 && e.privateWebsocketAvailable(ctx) {
		o := WebsocketOrder{
			OrderType:     orderType,
			Side:          side,
			Quantity:      s.Amount,
			TimeInForce:   strings.ToLower(tif),
			PostOnly:      s.TimeInForce.Is(order.PostOnly),
			ReduceOnly:    s.ReduceOnly,
			ClientOrderID: s.ClientOrderID,
		}
		if tif == timeInForceGTD {
			o.ExpireTime = s.EndTime
		}
		switch {
		case s.Type == order.TrailingStop:
			o.Triggers = &WebsocketOrderTriggers{Reference: trigger, Price: s.TrackingValue, PriceType: "quote"}
			if s.TrackingMode == order.Percentage {
				o.Triggers.PriceType = "pct"
			}
		case s.Type.Is(order.Stop) || s.Type.Is(order.TakeProfit):
			o.Triggers = &WebsocketOrderTriggers{Reference: trigger, Price: s.TriggerPrice}
		}
		if s.Type.Is(order.Limit) {
			o.LimitPrice = s.Price
		}
		// Kraken takes none of these prices as a signed offset, so each gets the checks Add Order makes of it over REST
		if o.Triggers != nil {
			if err := checkOrderPrice(OrderPrice{Value: o.Triggers.Price}, ""); err != nil {
				return nil, err
			}
		}
		if err := checkOrderPrice(OrderPrice{Value: o.LimitPrice}, ""); err != nil {
			return nil, err
		}
		resp, err := e.WebsocketAddOrder(ctx, &WebsocketAddOrderRequest{Pair: s.Pair, Order: o})
		if err != nil {
			return nil, err
		}
		return s.DeriveSubmitResponse(resp.OrderID)
	}
	o := OrderParameters{
		OrderType:     orderType,
		Side:          side,
		Volume:        s.Amount,
		TimeInForce:   tif,
		PostOnly:      s.TimeInForce.Is(order.PostOnly),
		ReduceOnly:    s.ReduceOnly,
		ClientOrderID: s.ClientOrderID,
		Leverage:      uint64(s.Leverage),
	}
	if tif == timeInForceGTD {
		o.ExpireTime = s.EndTime
	}
	if quoteSized {
		o.Volume, o.VolumeInQuote = s.QuoteAmount, true
	}
	switch {
	case s.Type == order.TrailingStop:
		o.Price = OrderPrice{Value: s.TrackingValue, Offset: "+", Percent: s.TrackingMode == order.Percentage}
		o.TriggerSignal = trigger
	case s.Type.Is(order.Stop) || s.Type.Is(order.TakeProfit):
		// Triggered orders take the trigger price as their price and a limit as their secondary price
		o.Price = OrderPrice{Value: s.TriggerPrice}
		o.TriggerSignal = trigger
		if s.Type.Is(order.Limit) {
			o.SecondaryPrice = OrderPrice{Value: s.Price}
		}
	case s.Type == order.Limit:
		o.Price = OrderPrice{Value: s.Price}
	}
	resp, err := e.AddOrder(ctx, &AddOrderRequest{Pair: s.Pair, Order: o})
	if err != nil {
		return nil, err
	}
	if len(resp.TransactionIDs) == 0 {
		return nil, fmt.Errorf("%w: no transaction ID returned", order.ErrPlaceFailed)
	}
	if quoteSized {
		// Kraken is not sent a base amount, and an order that executed as much as the one given would count as finished
		placed := *s
		placed.Amount = 0
		s = &placed
	}
	return s.DeriveSubmitResponse(resp.TransactionIDs[0])
}

// orderSideString returns the side Kraken takes, buy or sell, for an order's direction
func orderSideString(s order.Side) (string, error) {
	switch {
	case s.IsLong():
		return "buy", nil
	case s.IsShort():
		return "sell", nil
	default:
		return "", fmt.Errorf("%w: %s", order.ErrSideIsInvalid, s)
	}
}

// spotOrderTypeString returns the Kraken order type of a spot order type
func spotOrderTypeString(t order.Type) (string, error) {
	switch t {
	case order.Market:
		return "market", nil
	case order.Limit:
		return "limit", nil
	case order.Stop, order.StopMarket:
		return "stop-loss", nil
	case order.StopLimit:
		return "stop-loss-limit", nil
	case order.TakeProfit, order.TakeProfitMarket:
		return "take-profit", nil
	case order.TakeProfit | order.Limit:
		return "take-profit-limit", nil
	case order.TrailingStop:
		return "trailing-stop", nil
	default:
		return "", fmt.Errorf("%w: %s", order.ErrUnsupportedOrderType, t)
	}
}

// spotTimeInForceString returns the Kraken time in force of a time in force, which post-only does not affect
func spotTimeInForceString(tif order.TimeInForce) (string, error) {
	switch tif &^ order.PostOnly {
	case order.UnknownTIF, order.GoodTillCancel:
		return "", nil
	case order.ImmediateOrCancel:
		return timeInForceIOC, nil
	case order.FillOrKill:
		return timeInForceFOK, nil
	case order.GoodTillTime:
		return timeInForceGTD, nil
	default:
		return "", fmt.Errorf("%w: %s", order.ErrUnsupportedTimeInForce, tif)
	}
}

// spotTriggerReference returns the price a triggered spot order follows: last, Kraken's default, or index
func spotTriggerReference(p order.PriceType) (string, error) {
	switch p {
	case order.UnknownPriceType:
		return "", nil
	case order.LastPrice:
		return "last", nil
	case order.IndexPrice:
		return "index", nil
	default:
		return "", fmt.Errorf("%w: %s", order.ErrUnknownPriceType, p)
	}
}

// submitFuturesOrder places a futures order. Kraken's Send order takes no leverage, as SetFuturesLeverageSetting sets a
// contract's, so an order asking for more than 1 is refused rather than placed without it
func (e *Exchange) submitFuturesOrder(ctx context.Context, s *order.Submit) (*order.SubmitResponse, error) {
	if s.Leverage != 0 && s.Leverage != 1 {
		return nil, fmt.Errorf("%w received '%v'", order.ErrSubmitLeverageNotSupported, s.Leverage)
	}
	side, err := orderSideString(s.Side)
	if err != nil {
		return nil, err
	}
	signal, err := futuresTriggerSignal(s.TriggerPriceType)
	if err != nil {
		return nil, err
	}
	req := &FuturesSendOrderRequest{
		Symbol:        s.Pair,
		Side:          side,
		Size:          s.Amount,
		ClientOrderID: s.ClientOrderID,
		ReduceOnly:    s.ReduceOnly,
	}
	if req.OrderType, err = futuresOrderTypeString(s.Type, s.TimeInForce); err != nil {
		return nil, err
	}
	if err := checkSubmitSettings(s); err != nil {
		return nil, err
	}
	switch req.OrderType {
	case "stp", "take_profit":
		req.StopPrice, req.TriggerSignal = s.TriggerPrice, signal
		if s.Type.Is(order.Limit) {
			req.LimitPrice = s.Price
		}
	case "trailing_stop":
		req.TriggerSignal = signal
		req.TrailingStopMaximumDeviation = s.TrackingValue
		switch s.TrackingMode {
		case order.Percentage:
			req.TrailingStopDeviationUnit = "PERCENT"
		case order.Distance:
			req.TrailingStopDeviationUnit = "QUOTE_CURRENCY"
		default:
			return nil, fmt.Errorf("%w: %v", order.ErrUnknownTrackingMode, s.TrackingMode)
		}
	case "mkt":
	default:
		req.LimitPrice = s.Price
	}
	resp, err := e.SendFuturesOrder(ctx, req)
	if err != nil {
		return nil, err
	}
	if resp.SendStatus.Status != "placed" {
		return nil, fmt.Errorf("%w: %s", order.ErrPlaceFailed, resp.SendStatus.Status)
	}
	submitted, err := s.DeriveSubmitResponse(resp.SendStatus.OrderID)
	if err != nil {
		return nil, err
	}
	addFuturesExecutions(submitted, req.OrderType, &resp.SendStatus)
	return submitted, nil
}

// addFuturesExecutions adds to a submitted futures order the executions its placement reports, as an order that crosses
// the book executes as it is placed, and the status they leave it in: filled once nothing of it remains, and otherwise
// partly filled, or partly filled and cancelled for a market or immediate or cancel order, whose unfilled part is
// cancelled rather than left in the book. The order's quantity and what remains of it are the latest event's, as
// Kraken reports the order with each placement and execution, already less what it took off a reduce-only order to fit
// the position. An order left in the book gets no average price, as the feeds that report its later fills relay none.
// Kraken reports the executions without their fees
func addFuturesExecutions(resp *order.SubmitResponse, orderType string, status *FuturesSendOrderStatus) {
	var executed, cost, quantity, remaining decimal.Decimal
	for i := range status.OrderEvents {
		ev := &status.OrderEvents[i]
		switch {
		case ev.Type == "PLACE" && ev.Order != nil && ev.Order.OrderID == resp.OrderID:
			quantity = decimal.MustFromFloat(ev.Order.Quantity)
			remaining = quantity.Sub(decimal.MustFromFloat(ev.Order.FilledQuantity))
		case ev.Type == "EXECUTION" && ev.OrderPriorExecution != nil && ev.OrderPriorExecution.OrderID == resp.OrderID:
			amount := decimal.MustFromFloat(ev.ExecutedAmount)
			executed = executed.Add(amount)
			cost = cost.Add(amount.Mul(decimal.MustFromFloat(ev.ExecutionPrice)))
			quantity = decimal.MustFromFloat(ev.OrderPriorExecution.Quantity)
			remaining = quantity.Sub(decimal.MustFromFloat(ev.OrderPriorExecution.FilledQuantity)).Sub(amount)
			resp.Trades = append(resp.Trades, order.TradeHistory{
				TID:       ev.ExecutionID,
				Price:     ev.ExecutionPrice,
				Amount:    ev.ExecutedAmount,
				Exchange:  resp.Exchange,
				Type:      resp.Type,
				Side:      resp.Side,
				Timestamp: status.ReceivedTime,
			})
		}
	}
	if quantity.IsPositive() {
		resp.Amount = quantity.InexactFloat64()
	}
	if !executed.IsPositive() {
		return
	}
	resp.ExecutedAmount = executed.InexactFloat64()
	resp.RemainingAmount = max(remaining.InexactFloat64(), 0)
	switch {
	case !remaining.IsPositive():
		resp.Status = order.Filled
	case orderType == "mkt" || orderType == "ioc":
		resp.Status = order.PartiallyFilledCancelled
	default:
		resp.Status = order.PartiallyFilled
		return
	}
	resp.AverageExecutedPrice = cost.Div(executed).InexactFloat64()
}

// futuresOrderTypeString returns the Kraken order type of a futures order, whose limit orders carry their time in
// force in their type
func futuresOrderTypeString(t order.Type, tif order.TimeInForce) (string, error) {
	if t == order.Limit {
		switch tif {
		case order.UnknownTIF, order.GoodTillCancel:
			return "lmt", nil
		case order.PostOnly, order.GoodTillCancel | order.PostOnly:
			return "post", nil
		case order.ImmediateOrCancel:
			return "ioc", nil
		case order.FillOrKill:
			return "fok", nil
		default:
			return "", fmt.Errorf("%w: %s", order.ErrUnsupportedTimeInForce, tif)
		}
	}
	var orderType string
	switch t {
	case order.Market:
		orderType = "mkt"
	case order.Stop, order.StopMarket, order.StopLimit:
		orderType = "stp"
	case order.TakeProfit, order.TakeProfitMarket, order.TakeProfit | order.Limit:
		orderType = "take_profit"
	case order.TrailingStop:
		orderType = "trailing_stop"
	default:
		return "", fmt.Errorf("%w: %s", order.ErrUnsupportedOrderType, t)
	}
	// The other orders rest until they are cancelled, except a market order, which is immediate or cancel
	if tif != order.UnknownTIF && tif != order.GoodTillCancel && (t != order.Market || tif != order.ImmediateOrCancel) {
		return "", fmt.Errorf("%w: %s", order.ErrUnsupportedTimeInForce, tif)
	}
	return orderType, nil
}

// futuresTriggerSignal returns the price a triggered futures order follows
func futuresTriggerSignal(p order.PriceType) (string, error) {
	switch p {
	case order.UnknownPriceType:
		return "", nil
	case order.LastPrice:
		return "last", nil
	case order.MarkPrice:
		return "mark", nil
	case order.IndexPrice:
		return "index", nil
	default:
		return "", fmt.Errorf("%w: %s", order.ErrUnknownPriceType, p)
	}
}

// ModifyOrder changes an order's quantity and prices. A spot order is amended in place, keeping its ID and, where
// possible, its queue priority. An edit of a futures stop order (stp) should carry its trigger price even when that
// stays the same, as Kraken does not say what an edit without it does and OrderManager.Modify does not fill it in. An
// edit asking for a take profit, stop loss, stop entry, slippage tolerance or new client order ID is refused, as
// neither Kraken's edits nor the wrapper set them. So is one naming a trigger price type other than the last price, as
// the order would keep the one it has
func (e *Exchange) ModifyOrder(ctx context.Context, action *order.Modify) (*order.ModifyResponse, error) {
	ctx = e.pinCredentials(ctx)
	if err := action.Validate(); err != nil {
		return nil, err
	}
	if action.RiskManagementModes != (order.RiskManagementModes{}) {
		return nil, errRiskManagementUnsupported
	}
	if action.SlippageTolerance != 0 {
		return nil, fmt.Errorf("%w: %v", errSlippageUnsupported, action.SlippageTolerance)
	}
	if action.NewClientOrderID != "" {
		return nil, fmt.Errorf("%w: %q", errNewClientOrderIDUnsupported, action.NewClientOrderID)
	}
	// LastPrice is what an edit naming no price type holds
	if action.TriggerPriceType != order.LastPrice && action.TriggerPriceType != order.UnknownPriceType {
		return nil, fmt.Errorf("%w: %s", errTriggerPriceTypeUnsupported, action.TriggerPriceType)
	}
	switch action.AssetType {
	case asset.Spot:
		if e.privateWebsocketAvailable(ctx) {
			// The trigger price is sent as a static price, so it gets the check Amend Order makes of it over REST. The
			// limit price is left to Kraken, which takes a trailing stop limit order's as a signed offset
			if err := checkOrderPrice(OrderPrice{Value: action.TriggerPrice}, ""); err != nil {
				return nil, err
			}
			if _, err := e.WebsocketAmendOrder(ctx, &WebsocketAmendOrderRequest{
				OrderID:       action.OrderID,
				ClientOrderID: clientOrderIDWithoutOrderID(action.OrderID, action.ClientOrderID),
				Quantity:      action.Amount,
				LimitPrice:    action.Price,
				TriggerPrice:  action.TriggerPrice,
				PostOnly:      action.Price != 0 && action.TimeInForce.Is(order.PostOnly),
			}); err != nil {
				return nil, err
			}
			break
		}
		req := &AmendOrderRequest{
			TransactionID: action.OrderID,
			ClientOrderID: clientOrderIDWithoutOrderID(action.OrderID, action.ClientOrderID),
			OrderQuantity: action.Amount,
			PostOnly:      action.Price != 0 && action.TimeInForce.Is(order.PostOnly),
		}
		if action.Price != 0 {
			req.LimitPrice = OrderPrice{Value: action.Price}
		}
		if action.TriggerPrice != 0 {
			req.TriggerPrice = OrderPrice{Value: action.TriggerPrice}
		}
		if _, err := e.AmendOrder(ctx, req); err != nil {
			return nil, err
		}
	case asset.Futures:
		req := &FuturesEditOrderRequest{
			OrderID:       action.OrderID,
			ClientOrderID: clientOrderIDWithoutOrderID(action.OrderID, action.ClientOrderID),
			Size:          action.Amount,
			LimitPrice:    action.Price,
			StopPrice:     action.TriggerPrice,
		}
		// The amount is the order's total size, past fills included, as a spot amend's is, where Kraken's default
		// relative mode would set its open size
		if action.Amount != 0 {
			req.QuantityMode = "ABSOLUTE"
		}
		resp, err := e.EditFuturesOrder(ctx, req)
		if err != nil {
			return nil, err
		}
		switch resp.EditStatus.Status {
		case "edited", "filled":
			// Kraken reports an edit that filled the order in full as filled rather than edited
		case "iocWouldNotExecute":
			// The edit made the order immediate or cancel and what did not fill was removed, so the edit took effect
			return nil, fmt.Errorf("%w: %s", errOrderEditImmediateOrCancel, resp.EditStatus.Status)
		default:
			return nil, fmt.Errorf("%w: %s", errOrderEditFailed, resp.EditStatus.Status)
		}
		mod, err := action.DeriveModifyResponse()
		if err == nil {
			addFuturesEditedOrder(mod, &resp.EditStatus)
		}
		return mod, err
	default:
		return nil, fmt.Errorf("%w %q", asset.ErrNotSupported, action.AssetType)
	}
	return action.DeriveModifyResponse()
}

// addFuturesEditedOrder adds to a futures order's modification the order as its edit's events report it: its quantity,
// as Kraken can take some off a reduce-only order to fit the position, what it has executed, and what remains of it
// once edited, less what an execution the edit caused filled. An edit that filled the order in full, or left nothing of
// it remaining, fills it
func addFuturesEditedOrder(mod *order.ModifyResponse, status *FuturesEditOrderStatus) {
	var quantity, filled decimal.Decimal
	var reported bool
	for i := range status.OrderEvents {
		ev := &status.OrderEvents[i]
		o, executed := ev.NewOrder, 0.0
		if ev.Type == "EXECUTION" {
			o, executed = ev.OrderPriorExecution, ev.ExecutedAmount
		} else if ev.Type != "EDIT" {
			continue
		}
		if o == nil || (o.OrderID != mod.OrderID && (mod.OrderID != "" || o.ClientOrderID != mod.ClientOrderID)) {
			continue
		}
		quantity = decimal.MustFromFloat(o.Quantity)
		filled = decimal.MustFromFloat(o.FilledQuantity).Add(decimal.MustFromFloat(executed))
		reported = true
	}
	if quantity.IsPositive() {
		mod.Amount = quantity.InexactFloat64()
	}
	remaining := quantity.Sub(filled)
	switch {
	case status.Status == "filled", reported && !remaining.IsPositive():
		mod.Status, mod.ExecutedAmount = order.Filled, mod.Amount
	case reported:
		mod.ExecutedAmount, mod.RemainingAmount = filled.InexactFloat64(), remaining.InexactFloat64()
	}
}

// clientOrderIDWithoutOrderID returns the client order ID when there is no order ID, as Kraken takes one identifier
func clientOrderIDWithoutOrderID(orderID, clientOrderID string) string {
	if orderID != "" {
		return ""
	}
	return clientOrderID
}

// CancelOrder cancels an order by its corresponding ID number
func (e *Exchange) CancelOrder(ctx context.Context, o *order.Cancel) error {
	ctx = e.pinCredentials(ctx)
	if err := o.Validate(); err != nil {
		return err
	}
	if o.OrderID == "" && o.ClientOrderID == "" {
		return order.ErrOrderIDNotSet
	}
	switch o.AssetType {
	case asset.Spot:
		if e.privateWebsocketAvailable(ctx) {
			req := &WebsocketCancelOrdersRequest{OrderIDs: []string{o.OrderID}}
			if o.OrderID == "" {
				req = &WebsocketCancelOrdersRequest{ClientOrderIDs: []string{o.ClientOrderID}}
			}
			resp, err := e.WebsocketCancelOrders(ctx, req)
			if err != nil {
				return err
			}
			return resp[0].Error
		}
		if _, err := e.cancelSpotOrder(ctx, &CancelExistingOrderRequest{
			TransactionID: o.OrderID,
			ClientOrderID: clientOrderIDWithoutOrderID(o.OrderID, o.ClientOrderID),
		}); err != nil {
			return err
		}
		if o.OrderID != "" {
			e.readCancelledSpotOrders(ctx, o.OrderID)
		}
		return nil
	case asset.Futures:
		resp, err := e.CancelFuturesOrder(ctx, &FuturesCancelOrderRequest{
			OrderID:       o.OrderID,
			ClientOrderID: clientOrderIDWithoutOrderID(o.OrderID, o.ClientOrderID),
		})
		if err != nil {
			return err
		}
		return futuresCancelStatusError(resp.CancelStatus.Status)
	default:
		return fmt.Errorf("%w %q", asset.ErrNotSupported, o.AssetType)
	}
}

// futuresCancelStatusError returns the error a futures cancellation status reports, or nil once it is cancelled
func futuresCancelStatusError(status string) error {
	switch status {
	case "cancelled":
		return nil
	case "notFound":
		return order.ErrOrderNotFound
	default:
		return fmt.Errorf("%w: %s", order.ErrCancelFailed, status)
	}
}

// CancelBatchOrders cancels orders by their IDs, sending each asset's orders in one batch: up to 50 spot orders, the
// most Cancel Order Batch takes, and up to 500 futures orders, the most Batch order management takes. When a request
// fails, the outcomes of those before it are returned with its error
func (e *Exchange) CancelBatchOrders(ctx context.Context, o []order.Cancel) (*order.CancelBatchResponse, error) {
	ctx = e.pinCredentials(ctx)
	resp := &order.CancelBatchResponse{Status: make(map[string]string, len(o))}
	failed := func(err error) (*order.CancelBatchResponse, error) {
		if len(resp.Status) == 0 {
			return nil, err
		}
		return resp, err
	}
	var spotIDs, futuresIDs []string
	for i := range o {
		if err := o[i].Validate(); err != nil {
			return nil, err
		}
		id := o[i].OrderID
		if id == "" {
			if o[i].ClientOrderID != "" {
				return nil, fmt.Errorf("%w: batch cancellation takes order IDs", order.ErrOrderIDNotSet)
			}
			return nil, order.ErrOrderIDNotSet
		}
		switch o[i].AssetType {
		case asset.Spot:
			spotIDs = append(spotIDs, id)
		case asset.Futures:
			futuresIDs = append(futuresIDs, id)
		default:
			return nil, fmt.Errorf("%w %q", asset.ErrNotSupported, o[i].AssetType)
		}
	}
	if len(spotIDs) > 50 {
		return nil, fmt.Errorf("%w: %d spot orders, Cancel Order Batch takes up to 50", errTooManyIDs, len(spotIDs))
	}
	if len(futuresIDs) > 500 {
		return nil, fmt.Errorf("%w: %d futures orders, Batch order management takes up to 500", errTooManyIDs, len(futuresIDs))
	}
	if len(spotIDs) != 0 {
		if err := e.cancelSpotOrders(ctx, spotIDs, resp.Status); err != nil {
			return failed(err)
		}
	}
	if len(futuresIDs) == 0 {
		return resp, nil
	}
	// A futures order named more than once is cancelled once, as a repeat can record its failure over the cancellation
	futuresIDs = slices.DeleteFunc(futuresIDs, make(common.Seen[string], len(futuresIDs)).CheckAndRecord)
	instructions := make([]FuturesBatchInstruction, len(futuresIDs))
	for i, id := range futuresIDs {
		instructions[i] = FuturesBatchInstruction{Cancel: &FuturesBatchCancelInstruction{OrderID: id}}
	}
	batch, err := e.FuturesBatchOrder(ctx, &FuturesBatchOrderRequest{Instructions: instructions})
	if err != nil {
		return failed(err)
	}
	for _, id := range futuresIDs {
		// An order Kraken reports no outcome for is not known to be cancelled
		resp.Status[id] = fmt.Errorf("%w: no status returned", order.ErrCancelFailed).Error()
	}
	for i := range batch.BatchStatus {
		s := &batch.BatchStatus[i]
		if s.OrderID == "" {
			continue
		}
		resp.Status[s.OrderID] = order.Cancelled.String()
		if err := futuresCancelStatusError(s.Status); err != nil {
			resp.Status[s.OrderID] = err.Error()
		}
	}
	return resp, nil
}

// cancelSpotOrders cancels spot orders by ID, recording each one's outcome in status: cancelled, pending cancellation,
// or its error. They are cancelled in batches of up to 50, and those a batch did not cancel one by one. Every batch is
// sent before any order is looked up, as the orders still to be sent would stay open meanwhile. An order named more than
// once is cancelled once, as a repeat would fail and record its failure over the cancellation
func (e *Exchange) cancelSpotOrders(ctx context.Context, ids []string, status map[string]string) error {
	ids = slices.DeleteFunc(slices.Clone(ids), make(common.Seen[string], len(ids)).CheckAndRecord)
	overWebsocket := e.privateWebsocketAvailable(ctx)
	if !overWebsocket {
		// The orders cancelled or pending cancellation are read once the cancellations end, those a batch cancelled before a
		// later one failed too
		defer func() {
			e.readCancelledSpotOrders(ctx, slices.DeleteFunc(slices.Clone(ids), func(id string) bool {
				return status[id] != order.Cancelled.String() && status[id] != order.PendingCancel.String()
			})...)
		}()
	}
	batches := spotCancelBatches(ids)
	var batchErr error
	for i := range batches {
		if batchErr = e.cancelSpotBatch(ctx, &batches[i], overWebsocket); batchErr != nil {
			batches = batches[:i]
			break
		}
	}
	left := e.settleSpotBatches(ctx, batches, status)
	if !overWebsocket {
		for _, id := range left {
			outcome, err := e.cancelSpotOrder(ctx, &CancelExistingOrderRequest{TransactionID: id})
			if status[id] = outcome.String(); err != nil {
				status[id] = err.Error()
			}
		}
		return batchErr
	}
	for chunk := range slices.Chunk(left, 50) {
		results, err := e.WebsocketCancelOrders(ctx, &WebsocketCancelOrdersRequest{OrderIDs: chunk})
		if err != nil {
			return err
		}
		// Kraken's replies follow no set order and only a cancellation's names its order, so an order is cancelled
		// only when a reply names it; the others take the failed replies' errors
		cancelled := make(map[string]bool, len(results))
		var failures []string
		for i := range results {
			switch {
			case results[i].Error == nil:
				cancelled[results[i].OrderID] = true
			case !slices.Contains(failures, results[i].Error.Error()):
				failures = append(failures, results[i].Error.Error())
			}
		}
		for _, id := range chunk {
			switch {
			case cancelled[id]:
				status[id] = order.Cancelled.String()
			case len(failures) != 0:
				status[id] = strings.Join(failures, "; ")
			default:
				status[id] = fmt.Errorf("%w: no reply named the order", order.ErrCancelFailed).Error()
			}
		}
	}
	return batchErr
}

// spotCancelBatch is a batch of spot orders to cancel, and how many of them Kraken cancelled
type spotCancelBatch struct {
	ids       []string
	cancelled uint64
}

// spotCancelBatches splits spot orders into batches of up to 50 to cancel. A last order left alone takes the one before
// it from the batch of 50, as the websocket's batch_cancel takes at least two and Kraken refuses to cancel an order alone
// past its trading limits
func spotCancelBatches(ids []string) []spotCancelBatch {
	var batches []spotCancelBatch
	for chunk := range slices.Chunk(ids, 50) {
		batches = append(batches, spotCancelBatch{ids: chunk})
	}
	if last := len(batches) - 1; last > 0 && len(batches[last].ids) == 1 {
		batches[last-1].ids, batches[last].ids = batches[last-1].ids[:49], ids[len(ids)-2:]
	}
	return batches
}

// cancelSpotBatch cancels a batch of spot orders in one request, as Kraken documents that it accepts a batch that passes
// its trading limits, where it refuses a single cancellation, and records how many it cancelled. An order alone is not
// sent, as the websocket's batch_cancel takes at least two, and a batch refused for orders Kraken does not know counts as
// cancelling none
func (e *Exchange) cancelSpotBatch(ctx context.Context, batch *spotCancelBatch, overWebsocket bool) error {
	var err error
	switch {
	case len(batch.ids) == 1:
	case overWebsocket:
		var resp *WebsocketBatchCancelOrdersResponse
		if resp, err = e.WebsocketBatchCancelOrders(ctx, &WebsocketBatchCancelOrdersRequest{Orders: batch.ids}); err == nil {
			batch.cancelled = resp.Count
		}
	default:
		var resp *CancelOrderBatchResponse
		if resp, err = e.CancelOrderBatch(ctx, &CancelOrderBatchRequest{TransactionIDs: batch.ids}); err == nil {
			batch.cancelled = resp.Count
		}
	}
	if errors.Is(err, order.ErrOrderNotFound) {
		return nil
	}
	return err
}

// settleSpotBatches records the orders the batches cancelled in status, and returns the others. Kraken says only how many
// of a batch it cancelled, so the orders of one it did not cancel in full are looked up. Those not shown cancelled are
// looked up again while REST lags, showing fewer cancelled than Kraken reported, and the last lookup leaves them
// unconfirmed. A batch that cancelled none may have been refused for one of its orders, with the others still open, so
// those Kraken refuses to look up are returned too
func (e *Exchange) settleSpotBatches(ctx context.Context, batches []spotCancelBatch, status map[string]string) []string {
	var left []string
	for _, b := range batches {
		switch {
		case len(b.ids) == 1:
			left = append(left, b.ids...)
			continue
		case b.cancelled == uint64(len(b.ids)):
			for _, id := range b.ids {
				status[id] = order.Cancelled.String()
			}
			continue
		case b.cancelled == 0:
			e.lookUpSpotBatch(ctx, b.ids, status)
			for _, id := range b.ids {
				if status[id] != order.Cancelled.String() {
					left = append(left, id)
				}
			}
			continue
		}
		unsettled := b.ids
		var shown uint64
		for try := 1; ; try++ {
			var cancelled uint64
			unsettled, cancelled = e.lookUpSpotBatch(ctx, unsettled, status)
			if shown += cancelled; shown >= b.cancelled || len(unsettled) == 0 {
				left = append(left, unsettled...)
				break
			}
			if try == wsRefreshAttempts {
				for _, id := range unsettled {
					status[id] = fmt.Sprintf("cancellation unconfirmed: Kraken cancelled %d of a batch of %d, and has not shown this order cancelled", b.cancelled, len(b.ids))
				}
				break
			}
		}
	}
	return left
}

// lookUpSpotBatch looks spot orders up in one request, as one for each can pass Kraken's call limit. It records those
// cancelled in status, and those it cannot look up as unconfirmed, and returns the others and how many are cancelled
func (e *Exchange) lookUpSpotBatch(ctx context.Context, ids []string, status map[string]string) (left []string, cancelled uint64) {
	orders, err := e.QueryOrdersInfo(ctx, &QueryOrdersRequest{OrderIDs: ids})
	if err != nil {
		if len(ids) > 1 && strings.Contains(err.Error(), "EOrder:") {
			// Kraken does not say whether an order it does not know fails the lookup of the others
			half := len(ids) / 2
			left, cancelled = e.lookUpSpotBatch(ctx, ids[:half], status)
			others, more := e.lookUpSpotBatch(ctx, ids[half:], status)
			return append(left, others...), cancelled + more
		}
		for _, id := range ids {
			status[id] = "cancellation unconfirmed: " + err.Error()
		}
		return nil, 0
	}
	for _, id := range ids {
		if orders[id].Status != "canceled" {
			left = append(left, id)
			continue
		}
		status[id] = order.Cancelled.String()
		cancelled++
	}
	return left, cancelled
}

// cancelSpotOrder cancels a spot order over REST, returning whether it is cancelled or pending cancellation. Kraken
// replies with how many orders it cancelled, so a reply counting none, with none pending, is an error
func (e *Exchange) cancelSpotOrder(ctx context.Context, req *CancelExistingOrderRequest) (order.Status, error) {
	resp, err := e.CancelExistingOrder(ctx, req)
	switch {
	case err != nil:
		return order.UnknownStatus, err
	case resp.Pending:
		return order.PendingCancel, nil
	case resp.Count == 0:
		return order.UnknownStatus, fmt.Errorf("%w: Kraken cancelled no order", order.ErrCancelFailed)
	default:
		return order.Cancelled, nil
	}
}

// cancelEverySpotOrder cancels every open spot order in one request, which needs no listing, and which Kraken lists no
// trading limit for. It says only how many it cancelled, so any past those listed are numbered in status. A request that
// fails over REST is sent over the private websocket when its token is the same account's, and the count then leaves out
// any that REST cancelled before its reply was lost
func (e *Exchange) cancelEverySpotOrder(ctx context.Context, listed []string, status map[string]string) error {
	var cancelled uint64
	outcome := order.Cancelled
	resp, err := e.CancelAllOpenOrders(ctx)
	switch {
	case err == nil:
		if cancelled = resp.Count; resp.Pending {
			outcome = order.PendingCancel
		}
		e.readCancelledSpotOrders(ctx, listed...)
	case e.Websocket.CanUseAuthenticatedWebsocketForWrapper() && e.holdsWebsocketToken(ctx):
		wsResp, wsErr := e.WebsocketCancelAllOpenOrders(ctx)
		if wsErr != nil {
			return common.AppendError(err, wsErr)
		}
		cancelled = wsResp.Count
	default:
		return err
	}
	for i := range cancelled {
		id := "Unknown:" + strconv.FormatUint(i+1, 10)
		if len(listed) != 0 {
			id, listed = listed[0], listed[1:]
		}
		status[id] = outcome.String()
	}
	for _, id := range listed {
		status[id] = order.ErrOrderNotFound.Error()
	}
	return nil
}

// holdsWebsocketToken reports whether the token private websocket requests carry was fetched for the request's account
func (e *Exchange) holdsWebsocketToken(ctx context.Context) bool {
	creds, err := e.GetCredentials(ctx)
	if err != nil {
		return false
	}
	e.wsTokenMu.Lock()
	defer e.wsTokenMu.Unlock()
	return sameAPIKey(creds, &e.wsToken.credentials)
}

// readCancelledSpotOrders remembers spot orders cancelled over REST, as the next snapshot can list their fills, and reads
// them for their totals. Unless every order is cancelled at once, orders are cancelled over REST only while the private
// websocket connection cannot take their cancellation, so it may not report it to have them read, and the fills it
// reported before may give an order no fee. Without an authenticated websocket no fills were reported, and the read relays
// the orders through the websocket, so nothing is read unless it is connected, or still connecting. An order left unread is
// read once a snapshot lists its fills alone
func (e *Exchange) readCancelledSpotOrders(ctx context.Context, orderIDs ...string) {
	for _, id := range orderIDs {
		e.finishedSpotOrders.Add(id, nil)
	}
	if e.Websocket.CanUseAuthenticatedEndpoints() && e.websocketActive() {
		e.refreshSpotOrders(ctx, orderIDs...)
	}
}

// CancelAllOrders cancels every open order of an asset, or of a pair when one is given, and only those of a side or
// order type when one is given. It refuses a time in force and a margin type, as it would cancel the orders of every
// other too, and an order ID and a client order ID, as it would not cancel that order alone. Kraken's cancellations take
// no side or order type, so the open orders are listed and those matching are cancelled by ID, an order's type read as
// GetActiveOrders reads it. A futures cancellation naming neither goes through Cancel all orders. One of every spot
// order is tried over the private websocket connection first, and the orders are listed only if that is unavailable or
// Kraken refuses. Cancel All Orders is then used if they cannot be listed, or if Kraken refuses to cancel the only one
// past its pair's trading limit. When one of several fills before their batch is sent, Kraken can refuse the others
// past that limit, as their Status says, and a later call can cancel them
func (e *Exchange) CancelAllOrders(ctx context.Context, req *order.Cancel) (order.CancelAllResponse, error) {
	ctx = e.pinCredentials(ctx)
	resp := order.CancelAllResponse{Status: make(map[string]string)}
	if err := req.Validate(req.NoOrderID()); err != nil {
		return resp, err
	}
	if req.TimeInForce != order.UnknownTIF {
		return resp, fmt.Errorf("%w: %s, as orders of every time in force would be cancelled", order.ErrUnsupportedTimeInForce, req.TimeInForce)
	}
	if req.MarginType != margin.Unset {
		return resp, fmt.Errorf("%w: %s, as orders of every margin type would be cancelled", margin.ErrMarginTypeUnsupported, req.MarginType)
	}
	var side string
	if req.Side != order.UnknownSide && req.Side != order.AnySide {
		var err error
		if side, err = orderSideString(req.Side); err != nil {
			return resp, err
		}
	}
	orderType, err := cancelAllOrderType(req.AssetType, req.Type)
	if err != nil {
		return resp, err
	}
	switch req.AssetType {
	case asset.Spot:
		every := side == "" && orderType == order.UnknownType && req.Pair.IsEmpty()
		if every && e.privateWebsocketAvailable(ctx) {
			// A listing over REST can wait behind other requests, or go unanswered, with every order still open
			cancelled, err := e.WebsocketCancelAllOpenOrders(ctx)
			if err == nil {
				for i := range cancelled.Count {
					resp.Status["Unknown:"+strconv.FormatUint(i+1, 10)] = order.Cancelled.String()
				}
			}
			// Kraken may have acted on a request it left unanswered, and a listing could then name only orders placed since
			if !errors.Is(err, errAPIResponse) {
				return resp, err
			}
		}
		open, err := e.GetOpenOrders(ctx, nil)
		// Cancel All Orders needs no listing, and Kraken lists no trading limit for it, while past one it refuses to cancel an
		// order alone
		if every && (err != nil || len(open.Open) == 1) {
			var listed []string
			if err == nil {
				listed = slices.Collect(maps.Keys(open.Open))
				err := e.cancelSpotOrders(ctx, listed, resp.Status)
				if err != nil || !strings.Contains(resp.Status[listed[0]], "EOrder:Rate limit exceeded") {
					return resp, err
				}
			}
			return resp, e.cancelEverySpotOrder(ctx, listed, resp.Status)
		}
		if err != nil {
			return resp, err
		}
		pairOf := e.spotOrderPairs(ctx, currency.Pairs{req.Pair})
		ids := make([]string, 0, len(open.Open))
		for id := range open.Open {
			info := open.Open[id]
			if side != "" && !strings.EqualFold(info.Description.Side, side) {
				continue
			}
			if orderType != order.UnknownType {
				if t, err := orderTypeFromString(info.Description.OrderType); err != nil || t != orderType {
					continue
				}
			}
			if !req.Pair.IsEmpty() {
				pair, err := pairOf(info.Description.Pair)
				if err != nil {
					// The pair leaves the order out. A failed lookup does not, though its error can match too
					if errors.Is(err, currency.ErrPairNotFound) && !errors.Is(err, errReadingAssetPairs) {
						continue
					}
					return resp, err
				}
				if !pair.EqualIncludeReciprocal(req.Pair) {
					continue
				}
			}
			ids = append(ids, id)
		}
		if err := e.cancelSpotOrders(ctx, ids, resp.Status); err != nil {
			return resp, err
		}
		return resp, e.checkCancelledPair(req, resp.Status)
	case asset.Futures:
		if side == "" && orderType == order.UnknownType {
			cancelled, err := e.CancelAllFuturesOrders(ctx, &FuturesCancelAllOrdersRequest{Symbol: req.Pair})
			if err != nil {
				return resp, err
			}
			for i := range cancelled.CancelStatus.CancelledOrders {
				resp.Status[cancelled.CancelStatus.CancelledOrders[i].OrderID] = order.Cancelled.String()
			}
			return resp, e.checkCancelledPair(req, resp.Status)
		}
		open, err := e.GetFuturesOpenOrders(ctx)
		if err != nil {
			return resp, err
		}
		cancels := make([]order.Cancel, 0, len(open.OpenOrders))
		for i := range open.OpenOrders {
			o := &open.OpenOrders[i]
			if side != "" && !strings.EqualFold(o.Side, side) {
				continue
			}
			if orderType != order.UnknownType {
				if t, _, err := futuresOpenOrderType(o); err != nil || t != orderType {
					continue
				}
			}
			if !req.Pair.IsEmpty() {
				pair, err := e.futuresOrderPair(o.Symbol)
				if err != nil {
					return resp, err
				}
				if !pair.EqualIncludeReciprocal(req.Pair) {
					continue
				}
			}
			cancels = append(cancels, order.Cancel{OrderID: o.OrderID, AssetType: asset.Futures})
		}
		// A batch at a time, so the outcomes of those sent are kept if a later one fails. Kraken takes 500 orders in one, but a
		// batch costs 9 more than its orders, and the listing 2, of the 500 allowed every 10 seconds, so they go 450 at a time,
		// which leaves room for other requests
		for batch := range slices.Chunk(cancels, 450) {
			cancelled, err := e.CancelBatchOrders(ctx, batch)
			if err != nil {
				return resp, err
			}
			maps.Copy(resp.Status, cancelled.Status)
		}
		return resp, e.checkCancelledPair(req, resp.Status)
	default:
		return resp, fmt.Errorf("%w %q", asset.ErrNotSupported, req.AssetType)
	}
}

// checkCancelledPair returns an error when a cancellation of a pair's orders matched none and the pair is not available,
// as it can misname one whose orders are still open, such as BTC/USD for Kraken's XBT/USD, or a futures pair quote first,
// which formats as no product's symbol
func (e *Exchange) checkCancelledPair(req *order.Cancel, status map[string]string) error {
	if len(status) != 0 || req.Pair.IsEmpty() {
		return nil
	}
	available, err := e.GetAvailablePairs(req.AssetType)
	if err != nil {
		return err
	}
	if !available.Contains(req.Pair, req.AssetType == asset.Futures) {
		return fmt.Errorf("%w: %s", currency.ErrCurrencyNotSupported, req.Pair)
	}
	return nil
}

// cancelAllOrderType returns the order type, as GetActiveOrders reads a listed order's, of the orders a cancellation of
// an order type cancels, or UnknownType for any type. A stop or take profit market order is a stop or take profit order,
// as Kraken places them alike. A type no open order of the asset is read as is refused, such as a futures trailing stop
// limit order, as Get open orders documents no limit offset to tell one from a trailing stop
func cancelAllOrderType(a asset.Item, t order.Type) (order.Type, error) {
	if t == order.UnknownType || t == order.AnyType {
		return order.UnknownType, nil
	}
	var err error
	switch a {
	case asset.Spot:
		// Kraken lists trailing stop limit orders, which the wrapper does not place
		if t != order.TrailingStopLimit {
			_, err = spotOrderTypeString(t)
		}
	case asset.Futures:
		_, err = futuresOrderTypeString(t, order.UnknownTIF)
	}
	if err != nil {
		return order.UnknownType, err
	}
	return listedOrderType(t), nil
}

// listedOrderType returns the order type to filter Kraken's listings by for orders of type t, as Kraken places stop and
// take profit market orders as stop and take profit orders
func listedOrderType(t order.Type) order.Type {
	switch t {
	case order.StopMarket:
		return order.Stop
	case order.TakeProfitMarket:
		return order.TakeProfit
	default:
		return t
	}
}

// GetOrderInfo returns order information based on order ID
func (e *Exchange) GetOrderInfo(ctx context.Context, orderID string, _ currency.Pair, a asset.Item) (*order.Detail, error) {
	ctx = e.pinCredentials(ctx)
	if orderID == "" {
		return nil, order.ErrOrderIDNotSet
	}
	switch a {
	case asset.Spot:
		orders, err := e.QueryOrdersInfo(ctx, &QueryOrdersRequest{OrderIDs: []string{orderID}, IncludeTrades: true})
		if err != nil {
			return nil, err
		}
		info, ok := orders[orderID]
		if !ok {
			return nil, fmt.Errorf("%w: %s", order.ErrOrderNotFound, orderID)
		}
		d, err := e.spotOrderDetail(orderID, &info, e.spotOrderPairs(ctx, nil))
		if err != nil {
			return nil, err
		}
		if d.Status.IsInactive() {
			e.finishedSpotOrders.Add(orderID, nil)
		}
		d.Trades = e.spotOrderTrades(ctx, &info, d)
		return d, nil
	case asset.Futures:
		return e.futuresOrderInfo(ctx, orderID)
	default:
		return nil, fmt.Errorf("%w %q", asset.ErrNotSupported, a)
	}
}

// spotOrderPairs returns a function naming the pair of an order by the altname Kraken lists it under. Kraken still lists
// orders on pairs missing from the available pairs, such as its cancel only and post only ones, so those are named from
// Asset Pairs, read at most once, and those on a pair it no longer lists by unlistedSpotPair. When a request names the
// pairs it wants, a missing pair's altname is named only if one of them could have it, and any other returns
// currency.ErrPairNotFound
func (e *Exchange) spotOrderPairs(ctx context.Context, wanted currency.Pairs) func(altname string) (currency.Pair, error) {
	// An order is on neither an empty pair nor half of one
	wanted = slices.DeleteFunc(slices.Clone(wanted), func(p currency.Pair) bool { return !p.IsPopulated() })
	var pFmt currency.PairFormat
	listed := sync.OnceValues(func() (map[string]currency.Pair, error) {
		var err error
		if pFmt, err = e.GetPairFormat(asset.Spot, false); err != nil {
			return nil, err
		}
		assetPairs, err := e.GetAssetPairs(ctx, nil)
		if err != nil {
			return nil, err
		}
		pairs := make(map[string]currency.Pair, len(assetPairs))
		for name := range assetPairs {
			if pair, ok := spotPairFromWebsocketName(assetPairs[name].WebsocketName); ok {
				pairs[assetPairs[name].AlternativeName] = pair.Format(pFmt)
			}
		}
		return pairs, nil
	})
	return func(altname string) (currency.Pair, error) {
		pair, err := e.MatchSymbolWithAvailablePairs(altname, asset.Spot, false)
		if !errors.Is(err, currency.ErrPairNotFound) {
			return pair, err
		}
		// An altname joins its pair's codes, and a request takes a pair either way round. An available pair is never the
		// missing one, though their codes can join alike, as USD/TGBP's and USDT/GBP's do
		var named currency.Pair
		if len(wanted) != 0 && !slices.ContainsFunc(wanted, func(p currency.Pair) bool {
			named = p
			joined := strings.EqualFold(altname, p.Base.String()+p.Quote.String()) || strings.EqualFold(altname, p.Quote.String()+p.Base.String())
			return joined && e.SupportsPair(p, false, asset.Spot) != nil
		}) {
			return currency.EMPTYPAIR, err
		}
		pairs, listErr := listed()
		if listErr != nil {
			return currency.EMPTYPAIR, fmt.Errorf("%w: %w", errReadingAssetPairs, listErr)
		}
		if pair, ok := pairs[altname]; ok {
			return pair, nil
		}
		unlisted, err := unlistedSpotPair(altname, named, pairs)
		if err != nil {
			return currency.EMPTYPAIR, err
		}
		return unlisted.Format(pFmt), nil
	}
}

// unlistedSpotPair returns the pair of an altname Kraken no longer lists, which joins the pair's codes: the one a request
// names for it, the altname's way round, or without one the altname split at the shortest quote code of a listed pair it
// ends in. AUSD is such a code too, so the longest would read PDAUSD, which Kraken listed as PDA/USD, as PD/AUSD
func unlistedSpotPair(altname string, named currency.Pair, listed map[string]currency.Pair) (currency.Pair, error) {
	if !named.IsEmpty() {
		if strings.EqualFold(altname, named.Base.String()+named.Quote.String()) {
			return named, nil
		}
		return named.Swap(), nil
	}
	var base string
	var quote currency.Code
	for _, pair := range listed {
		if b, ok := strings.CutSuffix(altname, pair.Quote.Upper().String()); ok && len(b) > len(base) {
			base, quote = b, pair.Quote
		}
	}
	if base == "" {
		return currency.NewPairFromString(altname)
	}
	return currency.NewPair(currency.NewCode(base), quote), nil
}

// spotOrderDetail converts a spot order, naming its pair with pairOf
func (e *Exchange) spotOrderDetail(orderID string, info *OrderInfoResponse, pairOf func(altname string) (currency.Pair, error)) (*order.Detail, error) {
	pair, err := pairOf(info.Description.Pair)
	if err != nil {
		return nil, err
	}
	side, err := order.StringToOrderSide(info.Description.Side)
	if err != nil {
		return nil, err
	}
	orderType, err := orderTypeFromString(info.Description.OrderType)
	if err != nil {
		return nil, err
	}
	status, err := orderStatusFromString(info.Status)
	if err != nil {
		return nil, err
	}
	executed := info.VolumeExecuted.Float64()
	switch {
	case executed > 0 && status == order.Open:
		status = order.PartiallyFilled
	case executed > 0 && status == order.Cancelled:
		status = order.PartiallyFilledCancelled
	}
	var tif order.TimeInForce
	if info.TimeInForce != "" {
		if tif, err = timeInForceFromString(info.TimeInForce); err != nil {
			return nil, err
		}
	}
	flags := strings.Split(info.OrderFlags, ",")
	if slices.Contains(flags, "post") {
		tif |= order.PostOnly
	}
	d := &order.Detail{
		Exchange:             e.Name,
		AssetType:            asset.Spot,
		OrderID:              orderID,
		ClientOrderID:        info.ClientOrderID,
		Pair:                 pair,
		Side:                 side,
		Type:                 orderType,
		Status:               status,
		TimeInForce:          tif,
		ReduceOnly:           info.ReduceOnly,
		AverageExecutedPrice: info.AveragePrice.Float64(),
		Amount:               info.Volume.Float64(),
		ExecutedAmount:       executed,
		RemainingAmount:      info.Volume.Decimal().Sub(info.VolumeExecuted.Decimal()).InexactFloat64(),
		Cost:                 info.Cost.Float64(),
		CostAsset:            pair.Quote,
		Fee:                  info.Fee.Float64(),
		// Kraken reports fees in the quote currency, whichever currency the fcib and fciq flags charge them in
		FeeAsset:    pair.Quote,
		Date:        info.OpenTime.Time(),
		CloseTime:   info.CloseTime.Time(),
		LastUpdated: info.CloseTime.Time(), // unset for an open order, as Kraken does not say when it last changed
	}
	if slices.Contains(flags, "viqc") {
		// The flag sizes the volume in the quote currency, while REST documents what executed in the base currency. The
		// amount is what executed once the order fills, or an estimate at its average price, if any, once it ends
		// otherwise. It is unknown until then, as an order that executed as much as an estimate would count as finished
		d.QuoteAmount, d.Amount, d.RemainingAmount = d.Amount, 0, 0
		switch {
		case status == order.Filled:
			d.Amount = executed
		case status.IsInactive() && d.AverageExecutedPrice > 0:
			d.Amount = max(d.QuoteAmount/d.AverageExecutedPrice, executed)
			d.RemainingAmount = decimal.MustFromFloat(d.Amount).Sub(info.VolumeExecuted.Decimal()).InexactFloat64()
		}
	}
	price, secondary := info.Description.Price.absolute(), info.Description.SecondaryPrice.absolute()
	switch {
	case orderType.Is(order.Stop) || orderType.Is(order.TakeProfit) || orderType.Is(order.TrailingStop):
		// A triggered order's description prices are its trigger price and limit, which are given as offsets for an
		// order placed relative to the market, as every trailing stop is, leaving the prices the order holds now
		d.TriggerPrice, d.Price = price, secondary
		if d.TriggerPrice == 0 {
			d.TriggerPrice = info.StopPrice.Float64()
		}
		if d.Price == 0 && orderType.Is(order.Limit) {
			d.Price = info.LimitPrice.Float64()
		}
	default:
		d.Price = price
	}
	return d, nil
}

// spotOrderTrades returns a spot order's fills, by their IDs alone for those it cannot read, as the order's status,
// quantities and fee are known without them. An API key that may read an open order may not query its trades
func (e *Exchange) spotOrderTrades(ctx context.Context, info *OrderInfoResponse, d *order.Detail) []order.TradeHistory {
	trades := make(map[string]TradeInfoResponse, len(info.TradeIDs))
	for chunk := range slices.Chunk(info.TradeIDs, 20) {
		read, err := e.QueryTradesInfo(ctx, &QueryTradesRequest{TradeIDs: chunk})
		if err != nil {
			if !errors.Is(err, errPermissionDenied) {
				log.Warnf(log.ExchangeSys, "%s cannot read all the trades of spot order %s, so gives the IDs alone of the rest: %v", e.Name, d.OrderID, err)
			}
			break
		}
		maps.Copy(trades, read)
	}
	resp := make([]order.TradeHistory, len(info.TradeIDs))
	for i, id := range info.TradeIDs {
		t, ok := trades[id]
		if !ok {
			resp[i] = order.TradeHistory{TID: id, Exchange: e.Name}
			continue
		}
		resp[i] = order.TradeHistory{
			TID:       id,
			Price:     t.Price.Float64(),
			Amount:    t.Volume.Float64(),
			Fee:       t.Fee.Float64(),
			FeeAsset:  d.FeeAsset.String(),
			Exchange:  e.Name,
			Type:      d.Type,
			Side:      d.Side,
			Timestamp: t.Time.Time(),
			IsMaker:   t.Maker,
			Total:     t.Cost.Float64(),
		}
	}
	return resp
}

// futuresOrderInfo returns a futures order, from the open orders, the orders closed within the last 5 seconds, or the
// fills of an order closed before then, with how it ended when its order events show it
func (e *Exchange) futuresOrderInfo(ctx context.Context, orderID string) (*order.Detail, error) {
	open, err := e.GetFuturesOpenOrders(ctx)
	if err != nil {
		return nil, err
	}
	for i := range open.OpenOrders {
		if open.OpenOrders[i].OrderID == orderID {
			return e.futuresOpenOrderDetail(&open.OpenOrders[i])
		}
	}
	status, err := e.GetFuturesOrdersStatus(ctx, &FuturesOrdersStatusRequest{OrderIDs: []string{orderID}})
	if err != nil {
		return nil, err
	}
	for i := range status.Orders {
		if status.Orders[i].Order.OrderID == orderID {
			return e.futuresOrderStatusDetail(&status.Orders[i])
		}
	}
	fills, err := e.GetFuturesFills(ctx, nil)
	if err != nil {
		return nil, err
	}
	var d *order.Detail
	for i := range fills.Fills {
		f := &fills.Fills[i]
		if f.OrderID != orderID {
			continue
		}
		side, err := order.StringToOrderSide(f.Side)
		if err != nil {
			return nil, err
		}
		if d == nil {
			pair, err := e.futuresOrderPair(f.Symbol)
			if err != nil {
				return nil, err
			}
			d = &order.Detail{
				Exchange:      e.Name,
				AssetType:     asset.Futures,
				OrderID:       orderID,
				ClientOrderID: f.ClientOrderID,
				Pair:          pair,
				Side:          side,
			}
		}
		if f.FillTime.After(d.LastUpdated) {
			d.LastUpdated = f.FillTime
		}
		d.Trades = append(d.Trades, order.TradeHistory{
			TID:       f.FillID,
			Price:     f.Price,
			Amount:    f.Size,
			Exchange:  e.Name,
			Side:      side,
			Timestamp: f.FillTime,
			IsMaker:   f.FillType == "maker",
		})
	}
	if d == nil {
		return nil, fmt.Errorf("%w: %s", order.ErrOrderNotFound, orderID)
	}
	final, err := e.futuresOrderFinalState(ctx, orderID, d.Pair, d.LastUpdated)
	if err != nil {
		// The search only adds how the order ended to what its fills give, so the fills are returned without it
		log.Warnf(log.ExchangeSys, "%s futures order %s: searching its order events: %v", e.Name, orderID, err)
	}
	if final == nil {
		// Fills give neither the order's size nor whether it filled or was cancelled, and the latest 100 may hold only
		// some of its own, while an order store takes any positive size, amount or price over the one it holds. Its time
		// is left unset too, so the futures position tracker refuses the order rather than track a position of no size
		return d, nil
	}
	final.Trades = d.Trades
	return final, nil
}

// futuresOrderFinalState returns a futures order as the order event that closed it left it, reading its market's order
// events from its last fill, which that event cannot precede, for at most futuresOrderSearchPages pages. It returns nil
// when none of those events closes the order, which leaves how it ended unknown
func (e *Exchange) futuresOrderFinalState(ctx context.Context, orderID string, pair currency.Pair, lastFill time.Time) (*order.Detail, error) {
	req := &FuturesHistoryOrderEventsRequest{
		Pair: pair,
		// Kraken does not document whether since is inclusive, or whether an event is timed as its fill is
		Since:     lastFill.Add(-time.Second),
		Ascending: true,
		Count:     1000,
	}
	for range futuresOrderSearchPages {
		events, err := e.GetFuturesOrderEvents(ctx, req)
		if err != nil {
			return nil, err
		}
		for i := range events.Elements {
			if o, _ := futuresHistoryEventOrder(&events.Elements[i].Event); o == nil || o.UID != orderID {
				continue
			}
			d, err := e.futuresHistoryEventDetail(&events.Elements[i])
			if err != nil {
				return nil, err
			}
			if d.Status.IsInactive() {
				return d, nil
			}
		}
		if events.ContinuationToken == "" || events.ContinuationToken == req.ContinuationToken {
			break
		}
		req.ContinuationToken = events.ContinuationToken
	}
	return nil, nil
}

// futuresOpenOrderType returns an open futures order's type and time in force. Kraken lists a stop or take profit order
// under one type whether or not it has a limit price, and one with a limit price is a limit order once it triggers
func futuresOpenOrderType(o *FuturesOpenOrder) (order.Type, order.TimeInForce, error) {
	t, tif, err := futuresOrderTypeFromString(o.OrderType)
	if err != nil {
		return order.UnknownType, order.UnknownTIF, err
	}
	if (t == order.Stop || t == order.TakeProfit) && o.LimitPrice > 0 {
		t |= order.Limit
	}
	return t, tif, nil
}

// futuresOrderPair returns the pair of an order by its contract's symbol, which still names a contract missing from the
// available pairs, such as a dated one that has expired, as it keeps its delimiter
func (e *Exchange) futuresOrderPair(symbol string) (currency.Pair, error) {
	pair, err := e.futuresPair(symbol)
	if errors.Is(err, currency.ErrPairNotFound) {
		return currency.NewPairFromString(symbol)
	}
	return pair, err
}

// futuresOpenOrderDetail converts an open futures order
func (e *Exchange) futuresOpenOrderDetail(o *FuturesOpenOrder) (*order.Detail, error) {
	pair, err := e.futuresOrderPair(o.Symbol)
	if err != nil {
		return nil, err
	}
	side, err := order.StringToOrderSide(o.Side)
	if err != nil {
		return nil, err
	}
	orderType, tif, err := futuresOpenOrderType(o)
	if err != nil {
		return nil, err
	}
	status := order.Open
	if o.FilledSize > 0 {
		status = order.PartiallyFilled
	}
	return &order.Detail{
		Exchange:        e.Name,
		AssetType:       asset.Futures,
		OrderID:         o.OrderID,
		ClientOrderID:   o.ClientOrderID,
		Pair:            pair,
		Side:            side,
		Type:            orderType,
		TimeInForce:     tif,
		Status:          status,
		ReduceOnly:      o.ReduceOnly,
		Price:           o.LimitPrice,
		TriggerPrice:    o.StopPrice,
		Amount:          decimal.MustFromFloat(o.FilledSize).Add(decimal.MustFromFloat(o.UnfilledSize)).InexactFloat64(),
		ExecutedAmount:  o.FilledSize,
		RemainingAmount: o.UnfilledSize,
		Date:            o.ReceivedTime,
		LastUpdated:     o.LastUpdateTime,
	}, nil
}

// futuresOrderStatusDetail converts a futures order's status
func (e *Exchange) futuresOrderStatusDetail(s *FuturesOrderStatusDetails) (*order.Detail, error) {
	pair, err := e.futuresOrderPair(s.Order.Symbol)
	if err != nil {
		return nil, err
	}
	side, err := order.StringToOrderSide(s.Order.Side)
	if err != nil {
		return nil, err
	}
	var status order.Status
	switch s.Status {
	case "ENTERED_BOOK", "TRIGGER_PLACED":
		status = order.Open
		if s.Order.FilledQuantity > 0 {
			status = order.PartiallyFilled
		}
	case "FULLY_EXECUTED":
		status = order.Filled
	case "REJECTED", "TRIGGER_ACTIVATION_FAILURE":
		status = order.Rejected
		// A rejection can describe the unfilled remainder of an order that executed in part
		if s.Order.FilledQuantity > 0 {
			status = order.PartiallyFilledCancelled
		}
	case "CANCELLED":
		status = order.Cancelled
		if s.Order.FilledQuantity > 0 {
			status = order.PartiallyFilledCancelled
		}
	default:
		return nil, fmt.Errorf("%w: %q", errUnknownOrderStatus, s.Status)
	}
	d := &order.Detail{
		Exchange:        e.Name,
		AssetType:       asset.Futures,
		OrderID:         s.Order.OrderID,
		ClientOrderID:   s.Order.ClientOrderID,
		Pair:            pair,
		Side:            side,
		Status:          status,
		ReduceOnly:      s.Order.ReduceOnly,
		Price:           s.Order.LimitPrice,
		Amount:          s.Order.Quantity,
		ExecutedAmount:  s.Order.FilledQuantity,
		RemainingAmount: decimal.MustFromFloat(s.Order.Quantity).Sub(decimal.MustFromFloat(s.Order.FilledQuantity)).InexactFloat64(),
		Date:            s.Order.PlacedTime,
		LastUpdated:     s.Order.LastUpdateTime,
	}
	if s.Order.PriceTriggerOptions != nil {
		d.TriggerPrice = s.Order.PriceTriggerOptions.TriggerPrice
	}
	return d, nil
}

// futuresOrderTypeFromString converts a futures order type, whose limit orders carry their time in force in their type
func futuresOrderTypeFromString(t string) (order.Type, order.TimeInForce, error) {
	switch strings.ToLower(t) {
	case "lmt", "limit":
		return order.Limit, order.UnknownTIF, nil
	case "post":
		return order.Limit, order.PostOnly, nil
	case "ioc", "hedgeimmediateorcancel":
		return order.Limit, order.ImmediateOrCancel, nil
	case "fok", "fillorkill":
		return order.Limit, order.FillOrKill, nil
	case "mkt", "market":
		return order.Market, order.UnknownTIF, nil
	case "stp", "stop":
		return order.Stop, order.UnknownTIF, nil
	case "take_profit":
		return order.TakeProfit, order.UnknownTIF, nil
	case "trailing_stop":
		return order.TrailingStop, order.UnknownTIF, nil
	case "liquidation", "partialliquidation", "coveredliquidation":
		return order.Liquidation, order.UnknownTIF, nil
	case "assignment", "hedgeassignment", "unwind", "block", "rfq", "unknown":
		// The history API documents these, which have no GoCryptoTrader order type, and Unknown for a type it could not
		// decode
		return order.UnknownType, order.UnknownTIF, nil
	default:
		return order.UnknownType, order.UnknownTIF, fmt.Errorf("%w: %q", errUnknownOrderType, t)
	}
}

// GetDepositAddress returns a deposit address for a specified currency
func (e *Exchange) GetDepositAddress(ctx context.Context, c currency.Code, _, chain string) (*deposit.Address, error) {
	ctx = e.pinCredentials(ctx)
	methods, err := e.GetDepositMethods(ctx, &DepositMethodsRequest{Asset: c})
	// An API key that may not list an asset's methods may still ask for the address of one
	if chain != "" && errors.Is(err, errPermissionDenied) {
		methods, err = []DepositMethodResponse{{Method: chain}}, nil
	}
	if err != nil {
		return nil, err
	}
	if len(methods) == 0 {
		return nil, fmt.Errorf("%w for %s", errNoDepositMethods, c)
	}
	method := methods[0].Method
	if chain != "" {
		i := slices.IndexFunc(methods, func(m DepositMethodResponse) bool { return strings.EqualFold(m.Method, chain) })
		if i == -1 {
			return nil, fmt.Errorf("%w: %s for %s", errDepositMethodUnknown, chain, c)
		}
		method = methods[i].Method
	}
	addresses, err := e.GetDepositAddresses(ctx, &DepositAddressesRequest{Asset: c, Method: method})
	if err != nil {
		return nil, err
	}
	if len(addresses) == 0 {
		if addresses, err = e.GetDepositAddresses(ctx, &DepositAddressesRequest{Asset: c, Method: method, New: true}); err != nil {
			return nil, err
		}
		if len(addresses) == 0 {
			return nil, fmt.Errorf("%w: no %s deposit address for %s", common.ErrNoResponse, method, c)
		}
	}
	tag := addresses[0].Tag
	if tag == "" {
		tag = addresses[0].Memo
	}
	return &deposit.Address{Address: addresses[0].Address, Tag: tag, Chain: method}, nil
}

// WithdrawCryptocurrencyFunds withdraws to the withdrawal key the request's TradePassword names, as set up on the
// account, returning the withdrawal's reference ID
func (e *Exchange) WithdrawCryptocurrencyFunds(ctx context.Context, r *withdraw.Request) (*withdraw.ExchangeResponse, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	resp, err := e.WithdrawFunds(ctx, &WithdrawFundsRequest{
		Asset:   r.Currency,
		Key:     r.TradePassword,
		Address: r.Crypto.Address,
		Amount:  r.Amount,
	})
	if err != nil {
		return nil, err
	}
	return &withdraw.ExchangeResponse{ID: resp.ReferenceID}, nil
}

// WithdrawFiatFunds withdraws to the withdrawal key the request's TradePassword names, as set up on the account,
// returning the withdrawal's reference ID
func (e *Exchange) WithdrawFiatFunds(ctx context.Context, r *withdraw.Request) (*withdraw.ExchangeResponse, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	resp, err := e.WithdrawFunds(ctx, &WithdrawFundsRequest{Asset: r.Currency, Key: r.TradePassword, Amount: r.Amount})
	if err != nil {
		return nil, err
	}
	return &withdraw.ExchangeResponse{ID: resp.ReferenceID}, nil
}

// WithdrawFiatFundsToInternationalBank withdraws to the withdrawal key the request's TradePassword names, as set up on
// the account, returning the withdrawal's reference ID
func (e *Exchange) WithdrawFiatFundsToInternationalBank(ctx context.Context, r *withdraw.Request) (*withdraw.ExchangeResponse, error) {
	return e.WithdrawFiatFunds(ctx, r)
}

// GetFeeByType returns an estimate of fee based on type of transaction
func (e *Exchange) GetFeeByType(ctx context.Context, f *exchange.FeeBuilder) (float64, error) {
	if err := common.NilGuard(f); err != nil {
		return 0, err
	}
	if !e.AreCredentialsValid(ctx) && f.FeeType == exchange.CryptocurrencyTradeFee {
		f.FeeType = exchange.OfflineTradeFee
	}
	switch f.FeeType {
	case exchange.CryptocurrencyTradeFee:
		volume, err := e.GetTradeVolume(ctx, &TradeVolumeRequest{Pairs: currency.Pairs{f.Pair}})
		if err != nil {
			return 0, err
		}
		fees := volume.Fees
		if f.IsMaker && len(volume.FeesMaker) != 0 {
			fees = volume.FeesMaker
		}
		// A request for one pair holds one pair's fee
		for _, fee := range fees {
			return fee.Fee.Float64() / 100 * f.PurchasePrice * f.Amount, nil
		}
		return 0, fmt.Errorf("%w for %s", errTradeFeeMissing, f.Pair)
	case exchange.CryptocurrencyWithdrawalFee:
		return e.withdrawalFee(ctx, f.Pair.Base, f.Amount)
	case exchange.InternationalBankWithdrawalFee:
		return e.withdrawalFee(ctx, f.FiatCurrency, f.Amount)
	case exchange.CryptocurrencyDepositFee:
		return e.depositFee(ctx, f.Pair.Base, f.Amount)
	case exchange.InternationalBankDepositFee:
		return e.depositFee(ctx, f.FiatCurrency, f.Amount)
	case exchange.OfflineTradeFee:
		return offlineTakerFee * f.PurchasePrice * f.Amount, nil
	default:
		return 0, fmt.Errorf("%w: %v", common.ErrFunctionNotSupported, f.FeeType)
	}
}

// withdrawalFee returns the fee of an asset's first withdrawal method
func (e *Exchange) withdrawalFee(ctx context.Context, c currency.Code, amount float64) (float64, error) {
	// Without an asset, Get Withdrawal Methods lists every asset's methods
	if c.IsEmpty() {
		return 0, currency.ErrCurrencyCodeEmpty
	}
	methods, err := e.GetWithdrawalMethods(ctx, &WithdrawalMethodsRequest{Asset: c})
	if err != nil {
		return 0, err
	}
	if len(methods) == 0 {
		return 0, fmt.Errorf("%w for %s", errNoWithdrawalMethods, c)
	}
	// The percentage's share is rounded on its own, so arm64 cannot fuse it into the sum and change the fee
	return methods[0].Fee.Fee.Float64() + float64(methods[0].Fee.FeePercentage.Float64()/100*amount), nil
}

// depositFee returns the fee of an asset's first deposit method
func (e *Exchange) depositFee(ctx context.Context, c currency.Code, amount float64) (float64, error) {
	methods, err := e.GetDepositMethods(ctx, &DepositMethodsRequest{Asset: c})
	if err != nil {
		return 0, err
	}
	if len(methods) == 0 {
		return 0, fmt.Errorf("%w for %s", errNoDepositMethods, c)
	}
	// The percentage's share is rounded on its own, so arm64 cannot fuse it into the sum and change the fee
	return methods[0].Fee.Float64() + float64(methods[0].FeePercentage.Float64()/100*amount), nil
}

// GetActiveOrders retrieves any orders that are active/open
func (e *Exchange) GetActiveOrders(ctx context.Context, req *order.MultiOrderRequest) (order.FilteredOrders, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	var orders []order.Detail
	switch req.AssetType {
	case asset.Spot:
		open, err := e.GetOpenOrders(ctx, nil)
		if err != nil {
			return nil, err
		}
		orders = make([]order.Detail, 0, len(open.Open))
		pairOf := e.spotOrderPairs(ctx, req.Pairs)
		for id := range open.Open {
			info := open.Open[id]
			d, err := e.spotOrderDetail(id, &info, pairOf)
			if err != nil {
				// The request's pairs leave the order out. A failed lookup does not, though its error can match too
				if errors.Is(err, currency.ErrPairNotFound) && !errors.Is(err, errReadingAssetPairs) {
					continue
				}
				return nil, err
			}
			orders = append(orders, *d)
		}
	case asset.Futures:
		open, err := e.GetFuturesOpenOrders(ctx)
		if err != nil {
			return nil, err
		}
		orders = make([]order.Detail, 0, len(open.OpenOrders))
		for i := range open.OpenOrders {
			d, err := e.futuresOpenOrderDetail(&open.OpenOrders[i])
			if err != nil {
				return nil, err
			}
			orders = append(orders, *d)
		}
	default:
		return nil, fmt.Errorf("%w %q", asset.ErrNotSupported, req.AssetType)
	}
	return e.filterOrders(req, orders), nil
}

// GetOrderHistory retrieves account order information
func (e *Exchange) GetOrderHistory(ctx context.Context, req *order.MultiOrderRequest) (order.FilteredOrders, error) {
	ctx = e.pinCredentials(ctx)
	if err := req.Validate(); err != nil {
		return nil, err
	}
	var orders []order.Detail
	switch req.AssetType {
	case asset.Spot:
		// Filter keeps orders by when they opened, while Kraken lists by default only those that also closed by the end time
		closedReq := &ClosedOrdersRequest{Start: req.StartTime, End: req.EndTime, TimeFilter: "open", WithCursor: true}
		pairOf := e.spotOrderPairs(ctx, req.Pairs)
		for {
			closed, err := e.GetClosedOrders(ctx, closedReq)
			if err != nil {
				return nil, err
			}
			for id := range closed.Closed {
				info := closed.Closed[id]
				d, err := e.spotOrderDetail(id, &info, pairOf)
				if err != nil {
					// The request's pairs leave the order out. A failed lookup does not, though its error can match too
					if errors.Is(err, currency.ErrPairNotFound) && !errors.Is(err, errReadingAssetPairs) {
						continue
					}
					return nil, err
				}
				d.InferCostsAndTimes()
				orders = append(orders, *d)
			}
			if closed.Cursor.Next == "" || closed.Cursor.Next == closedReq.Cursor {
				break
			}
			closedReq.Cursor = closed.Cursor.Next
		}
	case asset.Futures:
		var err error
		if orders, err = e.futuresOrderHistory(ctx, req.StartTime, req.EndTime); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("%w %q", asset.ErrNotSupported, req.AssetType)
	}
	return e.filterOrders(req, orders), nil
}

// filterOrders applies a request's filters to listed orders. Kraken lists buys and sells, so any other name of the long
// side, such as order.Bid, asks for the buys and any other of the short side for the sells
func (e *Exchange) filterOrders(req *order.MultiOrderRequest, orders []order.Detail) order.FilteredOrders {
	filter := *req
	filter.Type = listedOrderType(req.Type)
	switch {
	case req.Side.IsLong():
		filter.Side = order.Buy
	case req.Side.IsShort():
		filter.Side = order.Sell
	}
	return filter.Filter(e.Name, orders)
}

// futuresHistoryEntry is an order as its latest event within a window left it, with that event's time
type futuresHistoryEntry struct {
	detail    *order.Detail
	eventTime time.Time
}

// futuresHistoryOrders holds the orders a window's events list by order ID, and their IDs in the order they first appear
type futuresHistoryOrders struct {
	ids  []string
	byID map[string]futuresHistoryEntry
}

// futuresOrderHistory returns the futures orders whose order or trigger events fall within a window, each as its last
// event left it. Kraken keeps a trigger order's events, such as a stop's, apart from order events and does not document
// whether order events list a trigger order before it triggers, so both are read and merged by order ID, the later
// event winning
func (e *Exchange) futuresOrderHistory(ctx context.Context, start, end time.Time) ([]order.Detail, error) {
	orders, err := e.futuresOrderEventsHistory(ctx, start, end)
	if err != nil {
		return nil, err
	}
	triggers, err := e.futuresTriggerEventsHistory(ctx, start, end)
	if err != nil {
		return nil, err
	}
	for _, id := range triggers.ids {
		o, ok := orders.byID[id]
		switch {
		case !ok:
			orders.ids = append(orders.ids, id)
			orders.byID[id] = triggers.byID[id]
		case triggers.byID[id].eventTime.After(o.eventTime):
			orders.byID[id] = triggers.byID[id]
		}
	}
	details := make([]order.Detail, len(orders.ids))
	for i, id := range orders.ids {
		details[i] = *orders.byID[id].detail
	}
	return details, nil
}

// futuresOrderEventsHistory returns the futures orders whose order events fall within a window, by order ID and in the
// order they first appear, each as its last event left it
func (e *Exchange) futuresOrderEventsHistory(ctx context.Context, start, end time.Time) (*futuresHistoryOrders, error) {
	req := &FuturesHistoryOrderEventsRequest{Since: start, Before: end, Ascending: true}
	orders := &futuresHistoryOrders{byID: make(map[string]futuresHistoryEntry)}
	for {
		events, err := e.GetFuturesOrderEvents(ctx, req)
		if err != nil {
			return nil, err
		}
		for i := range events.Elements {
			d, err := e.futuresHistoryEventDetail(&events.Elements[i])
			if err != nil {
				return nil, err
			}
			if d == nil {
				continue
			}
			if _, ok := orders.byID[d.OrderID]; !ok {
				orders.ids = append(orders.ids, d.OrderID)
			} else if d.Date.IsZero() {
				d.Date = orders.byID[d.OrderID].detail.Date
			}
			orders.byID[d.OrderID] = futuresHistoryEntry{detail: d, eventTime: events.Elements[i].Timestamp.Time()}
		}
		if events.ContinuationToken == "" || events.ContinuationToken == req.ContinuationToken {
			break
		}
		req.ContinuationToken = events.ContinuationToken
	}
	return orders, nil
}

// futuresTriggerEventsHistory returns the futures trigger orders whose trigger events fall within a window and which
// did not trigger within it, by order ID and in the order they first appear, each as its last event left it. A trigger
// order that triggered is left to the order events, which hold the order it placed
func (e *Exchange) futuresTriggerEventsHistory(ctx context.Context, start, end time.Time) (*futuresHistoryOrders, error) {
	req := &FuturesHistoryTriggerEventsRequest{Since: start, Before: end, Ascending: true}
	triggers := &futuresHistoryOrders{byID: make(map[string]futuresHistoryEntry)}
	triggered := make(map[string]bool)
	for {
		events, err := e.GetFuturesTriggerEvents(ctx, req)
		if err != nil {
			return nil, err
		}
		for i := range events.Elements {
			ev := &events.Elements[i].Event
			var t *FuturesHistoryTrigger
			var status order.Status
			switch {
			case ev.OrderTriggerPlaced != nil:
				t, status = &ev.OrderTriggerPlaced.Order, order.Open
			case ev.OrderTriggerUpdated != nil:
				t, status = &ev.OrderTriggerUpdated.NewOrderTrigger, order.Open
			case ev.OrderTriggerCancelled != nil:
				t, status = &ev.OrderTriggerCancelled.Order, order.Cancelled
			case ev.OrderTriggerActivated != nil:
				triggered[ev.OrderTriggerActivated.Order.UID] = true
				continue
			default:
				continue
			}
			d, err := e.futuresHistoryTriggerDetail(t, status)
			if err != nil {
				return nil, err
			}
			if ev.OrderTriggerCancelled != nil {
				// A cancelled trigger order keeps its last update from before it was cancelled
				d.LastUpdated = events.Elements[i].Timestamp.Time()
			}
			if _, ok := triggers.byID[d.OrderID]; !ok {
				triggers.ids = append(triggers.ids, d.OrderID)
			}
			triggers.byID[d.OrderID] = futuresHistoryEntry{detail: d, eventTime: events.Elements[i].Timestamp.Time()}
		}
		if events.ContinuationToken == "" || events.ContinuationToken == req.ContinuationToken {
			break
		}
		req.ContinuationToken = events.ContinuationToken
	}
	triggers.ids = slices.DeleteFunc(triggers.ids, func(id string) bool { return triggered[id] })
	return triggers, nil
}

// futuresHistoryEventOrder returns the order an order event carries and the status the event gives it, or nil for an
// event that carries none
func futuresHistoryEventOrder(ev *FuturesHistoryOrderEvent) (*FuturesHistoryOrder, order.Status) {
	switch {
	case ev.OrderPlaced != nil:
		return &ev.OrderPlaced.Order, order.Open
	case ev.OrderUpdated != nil:
		return &ev.OrderUpdated.NewOrder, order.Open
	case ev.OrderCancelled != nil:
		return &ev.OrderCancelled.Order, order.Cancelled
	case ev.OrderRejected != nil:
		return &ev.OrderRejected.Order, order.Rejected
	default:
		return nil, order.UnknownStatus
	}
}

// futuresHistoryEventDetail converts the order an order event carries as the event left it, or returns nil for an
// event that carries none
func (e *Exchange) futuresHistoryEventDetail(el *FuturesHistoryOrderElement) (*order.Detail, error) {
	o, status := futuresHistoryEventOrder(&el.Event)
	if o == nil {
		return nil, nil
	}
	d, err := e.futuresHistoryOrderDetail(o, status)
	if err != nil {
		return nil, err
	}
	if el.Event.OrderCancelled != nil {
		// A cancelled order keeps its last update from before it was cancelled
		d.LastUpdated = el.Timestamp.Time()
	}
	return d, nil
}

// futuresHistoryOrderDetail converts an order as a history event reports it, with the status its event gives it
func (e *Exchange) futuresHistoryOrderDetail(o *FuturesHistoryOrder, status order.Status) (*order.Detail, error) {
	pair, err := e.futuresOrderPair(o.Tradeable)
	if err != nil {
		return nil, err
	}
	side, err := order.StringToOrderSide(o.Direction)
	// Kraken sends Unknown for a direction it could not decode, which leaves the side unknown
	if err != nil && o.Direction != "Unknown" {
		return nil, err
	}
	orderType, tif, err := futuresOrderTypeFromString(o.OrderType)
	if err != nil {
		return nil, err
	}
	// Kraken's order events give an order's quantity as what remains of it to fill, which each fill lowers until the
	// order fills in full at 0, so its size is that and what filled
	remaining, filled := o.Quantity.Float64(), o.FilledQuantity.Float64()
	switch {
	case status == order.Open && filled > 0 && remaining == 0:
		status = order.Filled
	case status == order.Open && filled > 0:
		status = order.PartiallyFilled
	case (status == order.Cancelled || status == order.Rejected) && filled > 0:
		// An immediate or cancel order's unfilled remainder is rejected after its fills
		status = order.PartiallyFilledCancelled
	}
	return &order.Detail{
		Exchange:        e.Name,
		AssetType:       asset.Futures,
		OrderID:         o.UID,
		ClientOrderID:   o.ClientOrderID,
		Pair:            pair,
		Side:            side,
		Type:            orderType,
		TimeInForce:     tif,
		Status:          status,
		ReduceOnly:      o.ReduceOnly,
		Price:           o.LimitPrice.Float64(),
		Amount:          o.Quantity.Decimal().Add(o.FilledQuantity.Decimal()).InexactFloat64(),
		ExecutedAmount:  filled,
		RemainingAmount: remaining,
		Date:            o.Timestamp.Time(),
		LastUpdated:     o.LastUpdateTime.Time(),
	}, nil
}

// futuresHistoryTriggerDetail converts a trigger order that has not triggered, as a trigger event reports it, with the
// status the event gives it. The trigger history does not document its order types or say whether a trigger order is a
// stop, take profit or trailing stop, so its type is left unknown
func (e *Exchange) futuresHistoryTriggerDetail(t *FuturesHistoryTrigger, status order.Status) (*order.Detail, error) {
	pair, err := e.futuresOrderPair(t.Tradeable)
	if err != nil {
		return nil, err
	}
	side, err := order.StringToOrderSide(t.Direction)
	// Kraken sends Unknown for a direction it could not decode, which leaves the side unknown
	if err != nil && t.Direction != "Unknown" {
		return nil, err
	}
	quantity := t.Quantity.Float64()
	return &order.Detail{
		Exchange:        e.Name,
		AssetType:       asset.Futures,
		OrderID:         t.UID,
		ClientOrderID:   t.ClientOrderID,
		Pair:            pair,
		Side:            side,
		Status:          status,
		ReduceOnly:      t.ReduceOnly,
		Price:           t.LimitPrice.Float64(),
		TriggerPrice:    t.TriggerOptions.TriggerPrice.Float64(),
		Amount:          quantity,
		RemainingAmount: quantity,
		Date:            t.Timestamp.Time(),
		LastUpdated:     t.LastUpdateTime.Time(),
	}, nil
}

// AuthenticateWebsocket fetches a new websocket token, which authenticates private websocket subscriptions and
// requests
func (e *Exchange) AuthenticateWebsocket(ctx context.Context) error {
	_, err := e.websocketToken(ctx, true)
	return err
}

// ValidateAPICredentials validates current credentials used for wrapper functionality
func (e *Exchange) ValidateAPICredentials(ctx context.Context, a asset.Item) error {
	_, err := e.UpdateAccountBalances(ctx, a)
	return e.CheckTransientError(err)
}

// GetHistoricCandles returns candles between a time period for a set time interval
func (e *Exchange) GetHistoricCandles(ctx context.Context, pair currency.Pair, a asset.Item, interval kline.Interval, start, end time.Time) (*kline.Item, error) {
	// Get OHLC Data serves only the current candle and up to the 720 most recent committed ones, while the futures
	// charts serve older candles too
	req, err := e.GetKlineRequest(pair, a, interval, start, end, a == asset.Spot)
	if err != nil {
		return nil, err
	}
	var candles []kline.Candle
	switch a {
	case asset.Spot:
		resp, err := e.GetOHLCData(ctx, &OHLCDataRequest{
			Pair:         req.RequestFormatted,
			Interval:     req.ExchangeInterval,
			Since:        req.Start.Add(-req.ExchangeInterval.Duration()),
			DisplayNames: true,
		})
		if err != nil {
			return nil, err
		}
		for _, pairCandles := range resp.Candles {
			// A candle that opened since GetKlineRequest's check can have pushed the start out of Kraken's reach, which
			// ProcessResponse would pad with zeros
			if len(pairCandles) > maximumSpotCandles && pairCandles[0].Time.Time().After(req.Start) {
				return nil, fmt.Errorf("%w: Kraken's latest %d closed candles no longer go back to %s", kline.ErrRequestExceedsExchangeLimits, maximumSpotCandles, req.Start.Format(common.SimpleTimeFormatWithTimezone))
			}
			candles = slices.Grow(candles, len(pairCandles))
			for i := range pairCandles {
				c := &pairCandles[i]
				if t := c.Time.Time(); t.Before(req.Start) || !t.Before(req.End) {
					continue
				}
				candles = append(candles, kline.Candle{
					Time:   c.Time.Time(),
					Open:   c.Open.Float64(),
					High:   c.High.Float64(),
					Low:    c.Low.Float64(),
					Close:  c.Close.Float64(),
					Volume: c.Volume.Float64(),
				})
			}
		}
	case asset.Futures:
		if candles, err = e.futuresCandles(ctx, req.RequestFormatted, req.ExchangeInterval, req.Start, req.End); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("%w %q", asset.ErrNotSupported, a)
	}
	return req.ProcessResponse(candles)
}

// GetHistoricCandlesExtended returns candles between a time period for a set time interval. Spot candles are limited
// to the current one and up to the 720 most recent committed ones, so only futures candles extend further
func (e *Exchange) GetHistoricCandlesExtended(ctx context.Context, pair currency.Pair, a asset.Item, interval kline.Interval, start, end time.Time) (*kline.Item, error) {
	if a != asset.Futures {
		return nil, fmt.Errorf("%w %q", asset.ErrNotSupported, a)
	}
	req, err := e.GetKlineExtendedRequest(pair, a, interval, start, end)
	if err != nil {
		return nil, err
	}
	candles := make([]kline.Candle, 0, req.Size())
	for x := range req.RangeHolder.Ranges {
		c, err := e.futuresCandles(ctx, req.RequestFormatted, req.ExchangeInterval, req.RangeHolder.Ranges[x].Start.Time, req.RangeHolder.Ranges[x].End.Time)
		if err != nil {
			return nil, err
		}
		candles = append(candles, c...)
	}
	return req.ProcessResponse(candles)
}

// futuresCandles returns a futures market's trade candles from start until before end
func (e *Exchange) futuresCandles(ctx context.Context, pair currency.Pair, interval kline.Interval, start, end time.Time) ([]kline.Candle, error) {
	resp, err := e.GetFuturesCandles(ctx, &FuturesCandlesRequest{
		TickType: "trade",
		Pair:     pair,
		Interval: interval,
		From:     start,
		// Kraken includes a candle starting at To
		To: end.Add(-time.Second),
	})
	if err != nil {
		return nil, err
	}
	candles := make([]kline.Candle, len(resp.Candles))
	for i := range resp.Candles {
		c := &resp.Candles[i]
		candles[i] = kline.Candle{
			Time:   c.Time.Time(),
			Open:   c.Open.Float64(),
			High:   c.High.Float64(),
			Low:    c.Low.Float64(),
			Close:  c.Close.Float64(),
			Volume: c.Volume.Float64(),
		}
	}
	return candles, nil
}

// GetAvailableTransferChains returns the deposit methods of a currency, which name the chains it can be transferred on
func (e *Exchange) GetAvailableTransferChains(ctx context.Context, c currency.Code) ([]string, error) {
	methods, err := e.GetDepositMethods(ctx, &DepositMethodsRequest{Asset: c})
	if err != nil {
		return nil, err
	}
	chains := make([]string, len(methods))
	for i := range methods {
		chains[i] = methods[i].Method
	}
	return chains, nil
}

// GetServerTime returns the current exchange server time
func (e *Exchange) GetServerTime(ctx context.Context, _ asset.Item) (time.Time, error) {
	resp, err := e.GetCurrentServerTime(ctx)
	if err != nil {
		return time.Time{}, err
	}
	return resp.UnixTime.Time(), nil
}

// GetFuturesContractDetails returns details about futures contracts
func (e *Exchange) GetFuturesContractDetails(ctx context.Context, a asset.Item) ([]futures.Contract, error) {
	if !a.IsFutures() {
		return nil, futures.ErrNotFuturesAsset
	}
	if a != asset.Futures {
		return nil, fmt.Errorf("%w %q", asset.ErrNotSupported, a)
	}
	instruments, err := e.GetFuturesInstruments(ctx, nil)
	if err != nil {
		return nil, err
	}
	resp := make([]futures.Contract, 0, len(instruments.Instruments))
	for i := range instruments.Instruments {
		ins := &instruments.Instruments[i]
		name, err := currency.NewPairFromString(ins.Symbol)
		if err != nil {
			return nil, err
		}
		base := ins.Base
		switch {
		// Kraken's spot pairs have other names for these than its futures instruments, as its futures balances do for Bitcoin
		case base.Equal(currency.BTC):
			base = currency.XBT
		case base.Equal(currency.DOGE):
			base = currency.XDG
		}
		c := futures.Contract{
			Exchange:           e.Name,
			Name:               name,
			Underlying:         currency.NewPair(base, ins.Quote),
			Asset:              a,
			StartDate:          ins.OpeningDate,
			EndDate:            ins.LastTradingTime,
			IsActive:           ins.Tradeable && !ins.IsExpired,
			Type:               futuresContractType(ins.LastTradingTime),
			SettlementType:     futures.Linear,
			SettlementCurrency: ins.Quote,
			Multiplier:         ins.ContractSize,
		}
		if ins.Type == "futures_inverse" {
			c.SettlementType, c.SettlementCurrency = futures.Inverse, base
		}
		if levels := ins.RetailMarginLevels; len(levels) != 0 && levels[0].InitialMargin > 0 {
			c.MaxLeverage = 1 / levels[0].InitialMargin
		}
		if c.Type == futures.Perpetual && ins.MaxRelativeFundingRate != 0 {
			c.FundingRateCeiling = decimal.MustFromFloat(ins.MaxRelativeFundingRate)
			c.FundingRateFloor = decimal.MustFromFloat(-ins.MaxRelativeFundingRate)
			if ins.MinRelativeFundingRate != 0 {
				c.FundingRateFloor = decimal.MustFromFloat(ins.MinRelativeFundingRate)
			}
		}
		resp = append(resp, c)
	}
	return resp, nil
}

// futuresContractType returns a contract's type: perpetual without a last trading time, or the cycle its last trading
// day falls on. Kraken lists fixed maturity futures well before their cycles start, so a contract's life does not tell
// its cycle: quarterly futures expire on the last Friday of March, June, September and December, monthly ones on the
// last Friday of the other months and weekly ones on the other Fridays
func futuresContractType(lastTrading time.Time) futures.ContractType {
	lastTrading = lastTrading.UTC()
	switch {
	case lastTrading.IsZero():
		return futures.Perpetual
	case lastTrading.AddDate(0, 0, 7).Month() == lastTrading.Month():
		return futures.Weekly
	case lastTrading.Month()%3 == 0:
		return futures.Quarterly
	default:
		return futures.Monthly
	}
}

// GetLatestFundingRates returns the latest funding rates data
func (e *Exchange) GetLatestFundingRates(ctx context.Context, r *fundingrate.LatestRateRequest) ([]fundingrate.LatestRateResponse, error) {
	if err := common.NilGuard(r); err != nil {
		return nil, err
	}
	if r.Asset != asset.Futures {
		return nil, fmt.Errorf("%w %v", asset.ErrNotSupported, r.Asset)
	}
	if !r.Pair.IsEmpty() {
		if ok, err := e.CurrencyPairs.IsPairAvailable(r.Pair, r.Asset); err != nil {
			return nil, err
		} else if !ok {
			return nil, currency.ErrPairNotContainedInAvailablePairs
		}
		if !e.isPerpetual(r.Pair) {
			return nil, fmt.Errorf("%w: %s %s", futures.ErrNotPerpetualFuture, r.Asset, r.Pair)
		}
	}
	tickers, err := e.GetFuturesTickers(ctx, nil)
	if err != nil {
		return nil, err
	}
	// Funding is hourly: the latest rate applies from the start of the server's hour, and the predicted rate from the next
	next := tickers.ServerTime.Truncate(time.Hour).Add(time.Hour)
	resp := make([]fundingrate.LatestRateResponse, 0, len(tickers.Tickers))
	for i := range tickers.Tickers {
		t := &tickers.Tickers[i]
		pair, enabled, err := e.MatchSymbolCheckEnabled(t.Symbol, r.Asset, true)
		if err != nil && !errors.Is(err, currency.ErrPairNotFound) {
			return nil, err
		}
		if r.Pair.IsEmpty() {
			// A request for every pair reports the enabled perpetuals
			if !enabled || !e.isPerpetual(pair) {
				continue
			}
		} else if !r.Pair.Equal(pair) {
			continue
		}
		rate := fundingrate.LatestRateResponse{
			Exchange: e.Name,
			Asset:    r.Asset,
			Pair:     pair,
			// Kraken's relative rate is a fraction of the price, as funding rates are given elsewhere
			LatestRate:     fundingrate.Rate{Time: next.Add(-time.Hour), Rate: decimal.MustFromFloat(t.RelativeFundingRate)},
			TimeOfNextRate: next,
			TimeChecked:    tickers.ServerTime,
		}
		if r.IncludePredictedRate {
			rate.PredictedUpcomingRate = fundingrate.Rate{Time: next, Rate: decimal.MustFromFloat(t.RelativeFundingRatePrediction)}
		}
		resp = append(resp, rate)
	}
	return resp, nil
}

// IsPerpetualFutureCurrency ensures a given asset and currency is a perpetual future
func (e *Exchange) IsPerpetualFutureCurrency(a asset.Item, p currency.Pair) (bool, error) {
	return a == asset.Futures && e.isPerpetual(p), nil
}

// isPerpetual reports whether a futures pair is a perpetual: PF for a linear perpetual or PI for an inverse one
func (e *Exchange) isPerpetual(p currency.Pair) bool {
	return p.Base.Equal(currency.PF) || p.Base.Equal(currency.PI)
}

// GetOpenInterest returns the open interest rate for a given asset pair
func (e *Exchange) GetOpenInterest(ctx context.Context, keys ...key.PairAsset) ([]futures.OpenInterest, error) {
	for i := range keys {
		if keys[i].Asset != asset.Futures {
			return nil, fmt.Errorf("%w %v %v", asset.ErrNotSupported, keys[i].Asset, keys[i].Pair())
		}
	}
	tickers, err := e.GetFuturesTickers(ctx, nil)
	if err != nil {
		return nil, err
	}
	resp := make([]futures.OpenInterest, 0, len(tickers.Tickers))
	for i := range tickers.Tickers {
		pair, enabled, err := e.MatchSymbolCheckEnabled(tickers.Tickers[i].Symbol, asset.Futures, true)
		if err != nil && !errors.Is(err, currency.ErrPairNotFound) {
			return nil, err
		}
		if !enabled {
			continue
		}
		if len(keys) != 0 && !slices.ContainsFunc(keys, func(k key.PairAsset) bool { return k.Pair().Equal(pair) }) {
			continue
		}
		resp = append(resp, futures.OpenInterest{
			Key:          key.NewExchangeAssetPair(e.Name, asset.Futures, pair),
			OpenInterest: tickers.Tickers[i].OpenInterest,
		})
	}
	return resp, nil
}

// GetCurrencyTradeURL returns the URL to the exchange's trade page for the given asset and currency pair
func (e *Exchange) GetCurrencyTradeURL(_ context.Context, a asset.Item, cp currency.Pair) (string, error) {
	if _, err := e.CurrencyPairs.IsPairEnabled(cp, a); err != nil {
		return "", err
	}
	switch a {
	case asset.Spot:
		cp.Delimiter = currency.DashDelimiter
		return tradeBaseURL + cp.Lower().String(), nil
	case asset.Futures:
		cp.Delimiter = currency.UnderscoreDelimiter
		return tradeFuturesURL + cp.Upper().String(), nil
	default:
		return "", fmt.Errorf("%w %q", asset.ErrNotSupported, a)
	}
}

// orderTypeFromString converts a Kraken spot order type. Kraken's iceberg order is a limit order showing part of its
// quantity, and settle-position closes a margin position at market, so they map to limit and market orders
func orderTypeFromString(t string) (order.Type, error) {
	switch t {
	case "limit", "iceberg":
		return order.Limit, nil
	case "market", "settle-position":
		return order.Market, nil
	case "stop-loss":
		return order.Stop, nil
	case "stop-loss-limit":
		return order.StopLimit, nil
	case "take-profit":
		return order.TakeProfit, nil
	case "take-profit-limit":
		return order.TakeProfit | order.Limit, nil
	case "trailing-stop":
		return order.TrailingStop, nil
	case "trailing-stop-limit":
		return order.TrailingStopLimit, nil
	default:
		return order.UnknownType, fmt.Errorf("%w: %q", errUnknownOrderType, t)
	}
}

// orderStatusFromString converts a Kraken spot order status, as the REST API and websocket v2 report it
func orderStatusFromString(s string) (order.Status, error) {
	switch s {
	case "pending", "pending_new":
		return order.Pending, nil
	case "new":
		return order.New, nil
	case "open":
		return order.Open, nil
	case "partially_filled":
		return order.PartiallyFilled, nil
	case "filled", "closed":
		return order.Filled, nil
	case "canceled":
		return order.Cancelled, nil
	case "expired":
		return order.Expired, nil
	default:
		return order.UnknownStatus, fmt.Errorf("%w: %q", errUnknownOrderStatus, s)
	}
}

// timeInForceFromString converts a Kraken spot time in force. Kraken's GTD is good till a date, which GoCryptoTrader
// calls good till time
func timeInForceFromString(tif string) (order.TimeInForce, error) {
	switch strings.ToUpper(tif) {
	case timeInForceGTC:
		return order.GoodTillCancel, nil
	case timeInForceGTD:
		return order.GoodTillTime, nil
	case timeInForceIOC:
		return order.ImmediateOrCancel, nil
	case timeInForceFOK:
		return order.FillOrKill, nil
	default:
		return order.UnknownTIF, fmt.Errorf("%w: %q", order.ErrInvalidTimeInForce, tif)
	}
}
