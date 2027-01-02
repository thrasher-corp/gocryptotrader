package bitfinex

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/buger/jsonparser"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/common/key"
	gctmath "github.com/thrasher-corp/gocryptotrader/common/math"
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

const (
	// publicWebsocketURL serves the public channels; authenticated connections must use authenticatedWebsocketURL
	publicWebsocketURL        = "wss://api-pub.bitfinex.com/ws/2"
	authenticatedWebsocketURL = "wss://api.bitfinex.com/ws/2"

	// wrapperBookLength is how many orders, or funding offers, a side of the book the wrapper fetches holds
	wrapperBookLength = 100
	// websocketBookFreshness is how recently the websocket must have updated a book for a REST refresh to leave it in
	// place. The busiest trading pairs' books are updated many times a second. A quiet pair's or a funding currency's
	// can go over a minute without an update, when a refresh replaces it and its next update starts its renewal
	websocketBookFreshness = time.Minute
	// tradesPageLimit is the most trades a page holds
	tradesPageLimit = 10000
	// ordersHistoryPageLimit and movementsPageLimit are the most orders and movements a page of their history holds
	ordersHistoryPageLimit = 2500
	movementsPageLimit     = 1000
	// candlesPageLimit is the most candles a page holds
	candlesPageLimit = 10000
	// fundingCandlePeriod is the funding period, in days, of the funding candles the wrapper fetches, as the default
	// websocket subscription's are
	fundingCandlePeriod = 30
	// testListingMarker marks the pairs and currencies Bitfinex lists for testing, which trade nothing real
	testListingMarker = "TEST"

	// minimumDerivativeLeverage and maximumDerivativeLeverage bound a derivative order's leverage
	minimumDerivativeLeverage = 1
	maximumDerivativeLeverage = 100
	// derivativeFundingInterval is how often Bitfinex sets a derivative's funding rate, at each funding event, from the
	// premium accrued over the interval ending then
	derivativeFundingInterval = 8 * time.Hour
	// statusHistoryPageLimit is the most snapshots a page of a derivative's status history holds
	statusHistoryPageLimit = 5000
	// orderHistoryReach is how far back Bitfinex's order history reaches
	orderHistoryReach = 14 * 24 * time.Hour
	// orderTradesReach is how far back an order's trades reach, short of Bitfinex's 10 days by an hour, as its clock and
	// the request's travel are not GCT's
	orderTradesReach = 10*24*time.Hour - time.Hour
	// amountDecimalPlaces is how many decimal places Bitfinex keeps an amount to
	amountDecimalPlaces = 8
)

var (
	errTransferMethodUnknown       = errors.New("no transfer method for currency")
	errTransferMethodNeeded        = errors.New("transfer chain required, as the currency has several")
	errInvalidClientOrderID        = errors.New("client order ID must be a positive decimal uint64 without leading zeros")
	errHistoryPageFull             = errors.New("history cannot be paged back past a full page")
	errInvalidLeverage             = errors.New("invalid leverage")
	errOrderLeverageUnknown        = errors.New("order leverage unknown")
	errOrderExecutedUnknown        = errors.New("order's executed amount unknown, as its trades fall short of its fills")
	errPositionCollateralNotSet    = errors.New("position collateral not set")
	errTriggerPriceRequired        = errors.New("trigger price required")
	errTriggerPriceUnsupported     = errors.New("trigger price not supported")
	errPriceUnsupported            = errors.New("price not supported")
	errOrderTypeUnchangeable       = errors.New("order type cannot be changed")
	errClientOrderIDUnchangeable   = errors.New("client order ID cannot be changed")
	errQuoteAmountUnsupported      = errors.New("quote amount not supported, as Bitfinex sizes orders in the base currency")
	errTrackingModeUnsupported     = errors.New("tracking mode not supported")
	errRiskManagementUnsupported   = errors.New("take profit, stop loss and stop entry orders not supported")
	errTriggerPriceTypeUnsupported = errors.New("trigger price type not supported")
	errSlippageUnsupported         = errors.New("slippage tolerance not supported")
	errStopDirectionUnsupported    = errors.New("stop direction not supported")
	errPriceTooPrecise             = errors.New("price has more than five significant figures or eight decimals")
)

// SetDefaults sets the basic defaults for bitfinex
func (e *Exchange) SetDefaults() {
	e.Name = "Bitfinex"
	e.Enabled = true
	e.Verbose = true
	e.API.CredentialsValidator.RequiresKey = true
	e.API.CredentialsValidator.RequiresSecret = true

	for _, a := range []asset.Item{asset.Spot, asset.Margin, asset.MarginFunding, asset.USDTMarginedFutures, asset.CoinMarginedFutures} {
		ps := currency.PairStore{
			AssetEnabled:  true,
			RequestFormat: &currency.PairFormat{Uppercase: true},
			ConfigFormat:  &currency.PairFormat{Uppercase: true, Delimiter: currency.DashDelimiter},
		}
		if a == asset.Margin {
			ps.ConfigFormat.Delimiter = ":"
		}
		if err := e.SetAssetPairStore(a, ps); err != nil {
			log.Errorf(log.ExchangeSys, "%s error storing %q default asset formats: %s", e.Name, a, err)
		}
	}

	e.Features = exchange.Features{
		Supports: exchange.FeaturesSupported{
			REST:      true,
			Websocket: true,
			RESTCapabilities: protocol.Features{
				TickerBatching:      true,
				TickerFetching:      true,
				OrderbookFetching:   true,
				AutoPairUpdates:     true,
				AccountInfo:         true,
				CryptoDeposit:       true,
				CryptoWithdrawal:    true,
				FiatWithdraw:        true,
				GetOrder:            true,
				GetOrders:           true,
				CancelOrders:        true,
				CancelOrder:         true,
				SubmitOrder:         true,
				ModifyOrder:         true,
				DepositHistory:      true,
				WithdrawalHistory:   true,
				TradeFetching:       true,
				UserTradeHistory:    true,
				TradeFee:            true,
				CryptoDepositFee:    true,
				CryptoWithdrawalFee: true,
				FiatDepositFee:      true,
				FiatWithdrawalFee:   true,
				KlineFetching:       true,
				FundingRateFetching: true,
				// A currency deposited and withdrawn over several methods needs one named
				MultiChainDeposits:                true,
				MultiChainWithdrawals:             true,
				MultiChainDepositRequiresChainSet: true,
			},
			WebsocketCapabilities: protocol.Features{
				AccountBalance:         true,
				CancelOrders:           true,
				CancelOrder:            true,
				SubmitOrder:            true,
				ModifyOrder:            true,
				TickerFetching:         true,
				KlineFetching:          true,
				TradeFetching:          true,
				OrderbookFetching:      true,
				FundingRateFetching:    true,
				AccountInfo:            true,
				Subscribe:              true,
				Unsubscribe:            true,
				AuthenticatedEndpoints: true,
				MessageCorrelation:     true,
				GetOrders:              true,
				GetOrder:               true,
			},
			WithdrawPermissions: exchange.AutoWithdrawCryptoWithAPIPermission | exchange.AutoWithdrawFiatWithAPIPermission,
			Kline: kline.ExchangeCapabilitiesSupported{
				DateRanges: true,
				Intervals:  true,
			},
			ModifyOrderAmountOptional: true,
			FuturesCapabilities: exchange.FuturesCapabilities{
				FundingRates:                    true,
				SupportedFundingRateFrequencies: map[kline.Interval]bool{kline.EightHour: true},
				FundingRateBatching:             map[asset.Item]bool{asset.USDTMarginedFutures: true, asset.CoinMarginedFutures: true},
				Positions:                       true,
				Leverage:                        true,
				OpenInterest:                    exchange.OpenInterestSupport{Supported: true, SupportsRestBatch: true},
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
					kline.IntervalCapacity{Interval: kline.ThreeHour},
					kline.IntervalCapacity{Interval: kline.SixHour},
					kline.IntervalCapacity{Interval: kline.TwelveHour},
					kline.IntervalCapacity{Interval: kline.OneDay},
					kline.IntervalCapacity{Interval: kline.OneWeek},
					// Made from weekly candles, as readWeeklyForTwoWeeks says
					kline.IntervalCapacity{Interval: kline.TwoWeek},
					kline.IntervalCapacity{Interval: kline.OneMonth},
				),
				GlobalResultLimit: candlesPageLimit,
			},
		},
		Subscriptions: defaultSubscriptions.Clone(),
	}

	var err error
	e.Requester, err = request.New(e.Name, common.NewHTTPClientWithTimeout(exchange.DefaultHTTPTimeout), request.WithLimiter(rateLimits))
	if err != nil {
		log.Errorln(log.ExchangeSys, err)
	}
	e.API.Endpoints = e.NewEndpoints()
	if err := e.API.Endpoints.SetDefaultEndpoints(map[exchange.URL]string{
		exchange.RestSpot:         apiURL,
		exchange.WebsocketSpot:    publicWebsocketURL,
		exchange.WebsocketPrivate: authenticatedWebsocketURL,
	}); err != nil {
		log.Errorln(log.ExchangeSys, err)
	}
	e.Websocket = websocket.NewManager()
	e.WebsocketResponseMaxLimit = exchange.DefaultWebsocketResponseMaxLimit
	e.WebsocketResponseCheckTimeout = exchange.DefaultWebsocketResponseCheckTimeout
	e.wsChannels = newWebsocketChannelRegistry()
	e.wsBookResync = newWebsocketBookResync()
	e.wsWalletCalcs = newWebsocketWalletCalcs()
	// Kept when the defaults are set again, as inputs can still be waiting for their turn
	if e.wsCancelTurn == nil {
		e.wsCancelTurn, e.wsOfferTurn = make(chan struct{}, 1), make(chan struct{}, 1)
	}
}

// Setup takes in the supplied exchange configuration details and sets params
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
	if !coversMarginBooks(e.Features.Subscriptions) {
		// GCT leaves the order books of an asset the websocket supports to it while it is connected, so any of margin's
		// that no subscription covers would not load
		if err := e.DisableAssetWebsocketSupport(asset.Margin); err != nil {
			return err
		}
	}
	return e.setupWebsocket(exch)
}

// coversMarginBooks reports whether a public subscription whose parameters GCT accepts asks for margin's order books,
// whichever pairs are enabled
func coversMarginBooks(subs subscription.List) bool {
	return slices.ContainsFunc(subs, func(s *subscription.Subscription) bool {
		if s.Channel != subscription.OrderbookChannel || s.Asset != asset.All && s.Asset != asset.Margin || len(s.Pairs) != 0 || s.Authenticated {
			return false
		}
		// One with a parameter GCT refuses is left out for every pair
		_, err := subToMap(s, asset.Margin, currency.NewBTCUSD())
		return err == nil
	})
}

// FetchTradablePairs returns the pairs, or for margin funding the currencies, an asset trades, leaving out the ones
// Bitfinex lists for testing; the futures assets trade the derivative pairs their collateral margins
func (e *Exchange) FetchTradablePairs(ctx context.Context, a asset.Item) (currency.Pairs, error) {
	var symbols []string
	switch a {
	case asset.Spot:
		spot, err := e.GetSpotPairs(ctx)
		if err != nil {
			return nil, err
		}
		// Bitfinex lists securities among its exchange pairs, which only its securities accounts trade
		securities, err := e.GetSecuritiesPairs(ctx)
		if err != nil {
			return nil, err
		}
		symbols = slices.DeleteFunc(spot, func(s string) bool { return slices.Contains(securities, s) })
	case asset.Margin:
		marginPairs, err := e.GetMarginPairs(ctx)
		if err != nil {
			return nil, err
		}
		symbols = marginPairs
	case asset.MarginFunding:
		// The currencies funding trades in are those with funding tickers
		tickers, err := e.GetTickers(ctx, nil)
		if err != nil {
			return nil, err
		}
		symbols = make([]string, 0, len(tickers.Funding))
		for i := range tickers.Funding {
			symbols = append(symbols, tickers.Funding[i].Symbol)
		}
	case asset.USDTMarginedFutures, asset.CoinMarginedFutures:
		derivatives, err := e.GetFuturesPairs(ctx)
		if err != nil {
			return nil, err
		}
		symbols = derivatives
	default:
		return nil, fmt.Errorf("%w: %s", asset.ErrNotSupported, a)
	}
	pairs := make(currency.Pairs, 0, len(symbols))
	for _, symbol := range symbols {
		if strings.Contains(symbol, testListingMarker) {
			continue
		}
		p, err := pairFromSymbol(symbol)
		if err != nil {
			return nil, err
		}
		if isDerivativeAsset(a) && derivativeAsset(p.Quote) != a {
			continue
		}
		pairs = append(pairs, p)
	}
	return pairs, nil
}

// UpdateTradablePairs updates the exchanges available pairs and stores them in the exchanges config
func (e *Exchange) UpdateTradablePairs(ctx context.Context) error {
	for _, a := range e.GetAssetTypes(false) {
		pairs, err := e.FetchTradablePairs(ctx, a)
		if err != nil {
			return err
		}
		if err := e.UpdatePairs(pairs, a, false); err != nil {
			return err
		}
	}
	return e.EnsureOnePairEnabled()
}

// UpdateOrderExecutionLimits stores the smallest and largest order amounts of an asset's pairs; spot and margin trade
// the same markets, so share them, and the futures assets trade the derivative pairs their collateral margins
func (e *Exchange) UpdateOrderExecutionLimits(ctx context.Context, a asset.Item) error {
	var info []PairInfoEntryResponse
	var err error
	switch a {
	case asset.Spot, asset.Margin:
		info, err = e.GetPairInfo(ctx)
	case asset.USDTMarginedFutures, asset.CoinMarginedFutures:
		info, err = e.GetFuturesPairInfo(ctx)
	case asset.MarginFunding:
		// Bootstrap skips this error for every enabled asset, where asset.ErrNotSupported fails the load
		return common.ErrNotYetImplemented
	default:
		return fmt.Errorf("%w: %s", asset.ErrNotSupported, a)
	}
	if err != nil {
		return err
	}
	l := make([]limits.MinMaxLevel, 0, len(info))
	for i := range info {
		if strings.Contains(info[i].Pair, testListingMarker) {
			continue
		}
		p, err := pairFromSymbol(info[i].Pair)
		if err != nil {
			return err
		}
		if isDerivativeAsset(a) && derivativeAsset(p.Quote) != a {
			continue
		}
		l = append(l, limits.MinMaxLevel{
			Key:               key.NewExchangeAssetPair(e.Name, a, p),
			MinimumBaseAmount: info[i].Info.MinimumOrderSize.Float64(),
			MaximumBaseAmount: info[i].Info.MaximumOrderSize.Float64(),
		})
	}
	return limits.Load(l)
}

// UpdateTickers updates the tickers of an asset's enabled pairs from one request for every ticker
func (e *Exchange) UpdateTickers(ctx context.Context, a asset.Item) error {
	switch a {
	case asset.Spot, asset.Margin, asset.MarginFunding, asset.USDTMarginedFutures, asset.CoinMarginedFutures:
	default:
		return fmt.Errorf("%w: %s", asset.ErrNotSupported, a)
	}
	format, err := e.GetPairFormat(a, false)
	if err != nil {
		return err
	}
	tickers, err := e.GetTickers(ctx, nil)
	if err != nil {
		return err
	}
	var errs error
	process := func(symbol string, price func(currency.Pair) *ticker.Price) {
		p, err := pairFromSymbol(symbol)
		if err != nil {
			// A symbol GCT cannot pair is not one of the enabled pairs
			return
		}
		if enabled, err := e.IsPairEnabled(p, a); err != nil || !enabled {
			return
		}
		if err := ticker.ProcessTicker(price(p.Format(format))); err != nil {
			errs = common.AppendError(errs, err)
		}
	}
	if a == asset.MarginFunding {
		for i := range tickers.Funding {
			process(tickers.Funding[i].Symbol, func(p currency.Pair) *ticker.Price {
				return e.fundingTickerPrice(&tickers.Funding[i].Ticker, p, a)
			})
		}
		return errs
	}
	for i := range tickers.Trading {
		process(tickers.Trading[i].Symbol, func(p currency.Pair) *ticker.Price {
			return e.tickerPrice(&tickers.Trading[i].Ticker, p, a)
		})
	}
	return errs
}

// UpdateTicker updates and returns the ticker for a currency pair
func (e *Exchange) UpdateTicker(ctx context.Context, p currency.Pair, a asset.Item) (*ticker.Price, error) {
	if p.IsEmpty() {
		return nil, currency.ErrCurrencyPairEmpty
	}
	symbol, err := symbolFor(a, p)
	if err != nil {
		return nil, err
	}
	if p, err = e.configuredPair(p, a); err != nil {
		return nil, err
	}
	var price *ticker.Price
	if a == asset.MarginFunding {
		t, err := e.GetFundingTicker(ctx, symbol)
		if err != nil {
			return nil, err
		}
		price = e.fundingTickerPrice(t, p, a)
	} else {
		t, err := e.GetTicker(ctx, symbol)
		if err != nil {
			return nil, err
		}
		price = e.tickerPrice(t, p, a)
	}
	if err := ticker.ProcessTicker(price); err != nil {
		return nil, err
	}
	return ticker.GetTicker(e.Name, p, a)
}

// configuredPair returns an asset's pair as the configuration writes it. GCT's request format, which most of its
// subscriptions' pairs have too, leaves the delimiter out, and a pair without one cannot be read back from JSON
func (e *Exchange) configuredPair(p currency.Pair, a asset.Item) (currency.Pair, error) {
	format, err := e.GetPairFormat(a, false)
	if err != nil {
		return currency.EMPTYPAIR, err
	}
	return p.Format(format), nil
}

// tickerPrice returns a trading pair's ticker as GCT records it. Bitfinex's REST tickers carry no time; their first
// trade time is not one. The sizes are left out too, as each is a sum of 25, not the size at the best price
func (e *Exchange) tickerPrice(t *TickerResponse, p currency.Pair, a asset.Item) *ticker.Price {
	return &ticker.Price{
		ExchangeName:        e.Name,
		Pair:                p,
		AssetType:           a,
		Bid:                 t.Bid,
		Ask:                 t.Ask,
		Last:                t.LastPrice,
		BaseVolume:          t.Volume,
		High:                t.High,
		Low:                 t.Low,
		Open24Hour:          t.LastPrice - t.DailyChange,
		PercentChange24Hour: t.DailyChangeRelative * 100,
	}
}

// fundingTickerPrice returns a funding currency's ticker as GCT records it, its rates as prices and each of its sizes a
// sum of 25
func (e *Exchange) fundingTickerPrice(t *FundingTickerResponse, p currency.Pair, a asset.Item) *ticker.Price {
	price := &ticker.Price{
		ExchangeName:          e.Name,
		Pair:                  p,
		AssetType:             a,
		FlashReturnRate:       t.FlashReturnRate,
		Bid:                   t.Bid,
		BidPeriod:             float64(t.BidPeriod),
		BidSize:               t.BidSize,
		Ask:                   t.Ask,
		AskPeriod:             float64(t.AskPeriod),
		AskSize:               t.AskSize,
		Last:                  t.LastRate,
		BaseVolume:            t.Volume,
		High:                  t.High,
		Low:                   t.Low,
		Open24Hour:            t.LastRate - t.DailyChange,
		FlashReturnRateAmount: t.FlashReturnRateAmountAvailable,
	}
	// Bitfinex's own percentage seems to divide by at least 0.0001, which understates a move from a lower rate
	if price.Open24Hour != 0 {
		price.PercentChange24Hour = gctmath.PercentageChange(price.Open24Hour, price.Last)
	}
	return price
}

// UpdateOrderbook updates and returns a pair's book of orders, or a funding currency's of offers, as the default
// websocket subscription keeps it. A book the websocket loaded and has updated within websocketBookFreshness is left in
// place, as the websocket's updates cannot follow a REST snapshot, and the REST snapshot is returned all the same
func (e *Exchange) UpdateOrderbook(ctx context.Context, p currency.Pair, a asset.Item) (*orderbook.Book, error) {
	if p.IsEmpty() {
		return nil, currency.ErrCurrencyPairEmpty
	}
	if err := e.CurrencyPairs.IsAssetEnabled(a); err != nil {
		return nil, err
	}
	symbol, err := symbolFor(a, p)
	if err != nil {
		return nil, err
	}
	book := &orderbook.Book{
		Exchange:               e.Name,
		Pair:                   p,
		Asset:                  a,
		PriceDuplication:       true,
		IsFundingRate:          a == asset.MarginFunding,
		ValidateOrderbook:      e.ValidateOrderbook,
		LastUpdated:            time.Now(),
		DeferToWebsocketWithin: websocketBookFreshness,
	}
	req := &RawBookRequest{Symbol: symbol, Length: wrapperBookLength}
	if a == asset.MarginFunding {
		levels, err := e.GetRawFundingBook(ctx, req)
		if err != nil {
			return nil, err
		}
		book.Bids, book.Asks = make(orderbook.Levels, 0, len(levels)), make(orderbook.Levels, 0, len(levels))
		for i := range levels {
			addBookLevel(book, &levels[i])
		}
	} else {
		levels, err := e.GetRawBook(ctx, req)
		if err != nil {
			return nil, err
		}
		book.Bids, book.Asks = make(orderbook.Levels, 0, len(levels)), make(orderbook.Levels, 0, len(levels))
		for i := range levels {
			addBookLevel(book, &levels[i])
		}
	}
	if err := book.Process(); err != nil {
		return nil, err
	}
	return book, nil
}

// addBookLevel adds an order, offer or level of Bitfinex's to the side of a book holding it
func addBookLevel(book *orderbook.Book, level wsBookLevel) {
	l, bid, _ := level.level()
	if bid {
		book.Bids = append(book.Bids, l)
		return
	}
	book.Asks = append(book.Asks, l)
}

// contextWithCredentials returns ctx carrying the credentials it looks up now, so a call's later requests, and the
// balances it saves, are for the same account even if the caller configures another or reloads ctx's credentials store
func (e *Exchange) contextWithCredentials(ctx context.Context) (context.Context, error) {
	creds, err := e.GetCredentials(ctx)
	if err != nil {
		return nil, err
	}
	return accounts.DeployCredentialsToContext(ctx, creds), nil
}

// UpdateAccountBalances stores the balances of every wallet and returns those of the wallet an asset trades from:
// exchange for spot, margin for margin and funding for margin funding. The futures assets trade from the derivatives
// wallet, the margin wallet's derivative currencies, each from the collateral it margins. Every wallet is stored, from
// one read in one save, as the engine's portfolio manager updates spot alone, and wallets read apart could count a
// transfer between them twice, or not at all. They are stored as of when they were asked for, so a balance a wallet
// event stores during the read is kept. A wallet of a type it doesn't know funds no asset and is left out without an
// error, as this read also validates the credentials. One of a type it knows but without a currency is reported, and the
// read then removes no balance, as it cannot be taken to list every one
func (e *Exchange) UpdateAccountBalances(ctx context.Context, a asset.Item) (accounts.SubAccounts, error) {
	switch a {
	case asset.Spot, asset.Margin, asset.MarginFunding, asset.USDTMarginedFutures, asset.CoinMarginedFutures:
	default:
		return nil, fmt.Errorf("%w: %s", asset.ErrNotSupported, a)
	}
	ctx, err := e.contextWithCredentials(ctx)
	if err != nil {
		return nil, err
	}
	requested := time.Now()
	wallets, err := e.GetWallets(ctx)
	if err != nil {
		return nil, err
	}
	snapshot := make(accounts.SubAccounts, len(walletAssets))
	for i, wa := range walletAssets {
		snapshot[i] = accounts.NewSubAccount(wa, "")
	}
	var errs error
	for i := range wallets {
		wa, err := walletAsset(wallets[i].Type, wallets[i].Currency)
		if err != nil {
			continue
		}
		if wallets[i].Currency.IsEmpty() {
			errs = common.AppendError(errs, fmt.Errorf("%w: %s wallet", currency.ErrCurrencyCodeEmpty, wallets[i].Type))
			continue
		}
		balance := walletBalance(&wallets[i])
		balance.UpdatedAt = requested // Save, unlike SaveSnapshot, would date it now and replace a newer one
		snapshot[slices.Index(walletAssets, wa)].Balances.Set(wallets[i].Currency, balance)
	}
	if errs != nil {
		errs = common.AppendError(errs, e.Accounts.Save(ctx, snapshot, false))
	} else {
		errs = e.Accounts.SaveSnapshot(ctx, snapshot, requested)
	}
	return accounts.SubAccounts{snapshot[slices.Index(walletAssets, a)]}, errs
}

// GetAccountFundingHistory returns the account's deposits and withdrawals in every currency
func (e *Exchange) GetAccountFundingHistory(ctx context.Context) ([]exchange.FundingHistory, error) {
	movements, err := e.getMovementsHistory(ctx, currency.EMPTYCODE)
	if err != nil {
		return nil, err
	}
	resp := make([]exchange.FundingHistory, len(movements))
	for i := range movements {
		m := &movements[i]
		resp[i] = exchange.FundingHistory{
			ExchangeName:    e.Name,
			Status:          m.Status,
			TransferID:      strconv.FormatUint(m.ID, 10),
			Description:     m.Note,
			Timestamp:       m.StartedAt.Time(),
			Currency:        m.Currency.String(),
			Amount:          math.Abs(m.Amount.Float64()),
			Fee:             math.Abs(m.Fees.Float64()),
			TransferType:    movementType(m),
			CryptoToAddress: m.DestinationAddress,
			CryptoTxID:      m.TransactionID,
			CryptoChain:     movementChain(m),
		}
	}
	return resp, nil
}

// getMovementsHistory returns the account's deposits and withdrawals of a currency, or of every currency when it is
// empty, page by page
func (e *Exchange) getMovementsHistory(ctx context.Context, c currency.Code) ([]MovementResponse, error) {
	ctx, err := e.contextWithCredentials(ctx)
	if err != nil {
		return nil, err
	}
	return pageBack(time.Time{}, time.Time{}, movementsPageLimit, func(_, end time.Time) ([]MovementResponse, error) {
		return e.GetMovements(ctx, &MovementsRequest{Currency: c, End: end, Limit: movementsPageLimit})
	}, func(m *MovementResponse) uint64 { return m.ID }, func(m *MovementResponse) time.Time { return m.UpdatedAt.Time() })
}

// movementChain returns the method a movement went over, its chain, in the form GetAvailableTransferChains returns
func movementChain(m *MovementResponse) string {
	return strings.ToLower(m.Method)
}

// movementType returns whether a movement is a deposit, whose amount is positive, or a withdrawal
func movementType(m *MovementResponse) string {
	if m.Amount.Float64() < 0 {
		return "withdrawal"
	}
	return "deposit"
}

// GetWithdrawalsHistory returns the account's withdrawals of a currency, or of every currency when it is empty
func (e *Exchange) GetWithdrawalsHistory(ctx context.Context, c currency.Code, _ asset.Item) ([]exchange.WithdrawalHistory, error) {
	movements, err := e.getMovementsHistory(ctx, exchangeCurrency(c))
	if err != nil {
		return nil, err
	}
	resp := make([]exchange.WithdrawalHistory, 0, len(movements))
	for i := range movements {
		m := &movements[i]
		// The movements history lists deposits as well as withdrawals, which alone have negative amounts
		if m.Amount.Float64() >= 0 {
			continue
		}
		resp = append(resp, exchange.WithdrawalHistory{
			Status:          m.Status,
			TransferID:      strconv.FormatUint(m.ID, 10),
			Description:     m.Note,
			Timestamp:       m.StartedAt.Time(),
			Currency:        m.Currency.String(),
			Amount:          -m.Amount.Float64(),
			Fee:             math.Abs(m.Fees.Float64()),
			TransferType:    movementType(m),
			CryptoToAddress: m.DestinationAddress,
			CryptoTxID:      m.TransactionID,
			CryptoChain:     movementChain(m),
		})
	}
	return resp, nil
}

// GetRecentTrades returns a pair's, or a funding currency's, most recent trades
func (e *Exchange) GetRecentTrades(ctx context.Context, p currency.Pair, a asset.Item) ([]trade.Data, error) {
	resp, err := e.getTrades(ctx, p, a, &PublicTradesRequest{Limit: tradesPageLimit})
	if err != nil {
		return nil, err
	}
	if err := e.AddTradesToBuffer(resp...); err != nil {
		return nil, err
	}
	trade.SortByDate(resp)
	return resp, nil
}

// GetHistoricTrades returns the trades of a pair, or of a funding currency, between two times, paging back from the
// end
func (e *Exchange) GetHistoricTrades(ctx context.Context, p currency.Pair, a asset.Item, start, end time.Time) ([]trade.Data, error) {
	if err := common.StartEndTimeCheck(start, end); err != nil {
		return nil, err
	}
	resp, err := pageBack(start, historyEnd(start, end), tradesPageLimit, func(pageStart, pageEnd time.Time) ([]trade.Data, error) {
		return e.getTrades(ctx, p, a, &PublicTradesRequest{Start: pageStart, End: pageEnd, Limit: tradesPageLimit, Sort: -1})
	}, func(t *trade.Data) string { return t.TID }, func(t *trade.Data) time.Time { return t.Timestamp })
	if err != nil {
		return nil, err
	}
	if err := e.AddTradesToBuffer(resp...); err != nil {
		return nil, err
	}
	trade.SortByDate(resp)
	return trade.FilterTradesByTime(resp, start, end), nil
}

// pageBack returns a history Bitfinex sends newest first, a page of at most limit records at a time, paging back from
// end to start. Each page ends at its predecessor's oldest record, which both hold and which is kept once. A full page
// holding nothing from before its end errors, as no page can then reach further back: its records all share that
// millisecond, or the server ignored the end. Bitfinex refuses a window ending where it starts, so a page ending at the
// start begins a millisecond earlier, and what it holds from before the start is left out
func pageBack[T any, K comparable](start, end time.Time, limit int, fetch func(start, end time.Time) ([]T, error), id func(*T) K, at func(*T) time.Time) ([]T, error) {
	var resp []T
	seen := make(common.Seen[K])
	pageStart := start
	for {
		page, err := fetch(pageStart, end)
		if err != nil {
			return nil, err
		}
		resp = slices.Grow(resp, len(page))
		oldest := end
		for i := range page {
			t := at(&page[i])
			if oldest.IsZero() || t.Before(oldest) {
				oldest = t
			}
			if (pageStart.Before(start) && t.Before(start)) || seen.CheckAndRecord(id(&page[i])) {
				continue
			}
			resp = append(resp, page[i])
		}
		if len(page) < limit {
			return resp, nil
		}
		if !end.IsZero() && !oldest.Before(end) {
			return nil, fmt.Errorf("%w: limit %d, end %s", errHistoryPageFull, limit, end.UTC().Format(time.RFC3339Nano))
		}
		if !start.IsZero() && oldest.Before(start) {
			return resp, nil
		}
		end = oldest
		if !start.IsZero() && end.Equal(start) {
			pageStart = start.Add(-time.Millisecond)
		}
	}
}

// historyEnd returns the end of a history window as Bitfinex takes it. That is now at the latest, as Bitfinex refuses a
// window ending after the current UTC day, as one ending at the next candle boundary can. Only a window within a
// millisecond can end later, in the next one, as Bitfinex refuses equal times too
func historyEnd(start, end time.Time) time.Time {
	if now := time.Now(); end.After(now) {
		end = now
	}
	if end.UnixMilli() == start.UnixMilli() {
		return end.Add(time.Millisecond)
	}
	return end
}

// getTrades returns a page of a pair's, or a funding currency's, trades
func (e *Exchange) getTrades(ctx context.Context, p currency.Pair, a asset.Item, req *PublicTradesRequest) ([]trade.Data, error) {
	symbol, err := symbolFor(a, p)
	if err != nil {
		return nil, err
	}
	req.Symbol = symbol
	if a == asset.MarginFunding {
		trades, err := e.GetPublicFundingTrades(ctx, req)
		if err != nil {
			return nil, err
		}
		resp := make([]trade.Data, len(trades))
		for i := range trades {
			resp[i] = e.fundingTradeData(p, a, &trades[i])
		}
		return resp, nil
	}
	trades, err := e.GetPublicTrades(ctx, req)
	if err != nil {
		return nil, err
	}
	resp := make([]trade.Data, len(trades))
	for i := range trades {
		resp[i] = e.tradeData(p, a, &trades[i])
	}
	return resp, nil
}

// SubmitOrder places an order through the authenticated websocket when it is logged in as the call's account, or over
// REST otherwise
func (e *Exchange) SubmitOrder(ctx context.Context, s *order.Submit) (*order.SubmitResponse, error) {
	if err := s.Validate(e.GetTradingRequirements()); err != nil {
		return nil, err
	}
	req, err := placeOrderRequest(s)
	if err != nil {
		return nil, err
	}
	if ctx, err = e.contextWithCredentials(ctx); err != nil {
		return nil, err
	}
	var placed *OrderResponse
	if e.canUseWebsocket(ctx) {
		if placed, err = e.WebsocketPlaceOrder(ctx, req); err != nil {
			return nil, err
		}
	} else {
		n, err := e.PlaceOrder(ctx, req)
		if err != nil {
			return nil, err
		}
		if len(n.Data) == 0 {
			return nil, common.ErrNoResponse
		}
		placed = &n.Data[0]
	}
	resp, err := s.DeriveSubmitResponse(strconv.FormatUint(placed.ID, 10))
	if err != nil {
		return nil, err
	}
	// The shared response takes a market order as filled, which its acceptance alone doesn't show
	resp.Status = cmp.Or(orderStatusFromExchange(placed.Status), order.New)
	// Neither stop has a price of its own, which the order manager would copy into their later modifications; a
	// trailing stop's trigger is the stop price Bitfinex works out from its distance
	switch s.Type {
	case order.Stop:
		resp.Price = 0
	case order.TrailingStop:
		resp.Price, resp.TriggerPrice = 0, placed.Price
	}
	return resp, nil
}

// placeOrderRequest returns the request placing an order: an EXCHANGE order for spot, from the exchange wallet, or a
// margin or derivative order from the margin wallet, its amount signed by its side. A derivative order takes its
// leverage, or Bitfinex's default of 10 without one
func placeOrderRequest(s *order.Submit) (*PlaceOrderRequest, error) {
	switch s.AssetType {
	case asset.Spot, asset.Margin, asset.USDTMarginedFutures, asset.CoinMarginedFutures:
	default:
		return nil, fmt.Errorf("%w: %s", asset.ErrNotSupported, s.AssetType)
	}
	if !isTradedOrderType(s.Type) {
		return nil, fmt.Errorf("%w: %s", order.ErrUnsupportedOrderType, s.Type)
	}
	// An order has no margin mode to choose: a derivative position holds its own collateral, a margin order draws on the
	// whole margin wallet and a spot order on no margin at all
	switch {
	case s.MarginType == margin.Unset,
		isDerivativeAsset(s.AssetType) && s.MarginType == margin.Isolated,
		s.AssetType == asset.Margin && s.MarginType == margin.Multi,
		s.AssetType == asset.Spot && s.MarginType == margin.NoMargin:
	default:
		return nil, fmt.Errorf("%w: %s for a %s order", margin.ErrMarginTypeUnsupported, s.MarginType, s.AssetType)
	}
	if s.QuoteAmount != 0 {
		return nil, fmt.Errorf("%w: %v", errQuoteAmountUnsupported, s.QuoteAmount)
	}
	if err := checkOrderOptions(&s.RiskManagementModes, s.TriggerPriceType, s.SlippageTolerance); err != nil {
		return nil, err
	}
	symbol, err := orderSymbol(s.AssetType, s.Pair)
	if err != nil {
		return nil, err
	}
	req := &PlaceOrderRequest{Symbol: symbol, Amount: s.Amount, Price: s.Price}
	switch {
	case s.Leverage == 0:
	case isDerivativeAsset(s.AssetType):
		if req.Leverage, err = derivativeLeverage(s.Leverage); err != nil {
			return nil, err
		}
	case s.Leverage != 1:
		// The response would report a leverage Bitfinex was never sent, as it takes one only with a derivative order; a
		// leverage of 1 is none
		return nil, fmt.Errorf("%w: %v for a %s order, as Bitfinex takes leverage only with a derivative order", order.ErrSubmitLeverageNotSupported, s.Leverage, s.AssetType)
	}
	if !s.Side.IsLong() && !s.Side.IsShort() {
		return nil, fmt.Errorf("%w: an order cannot both buy and sell", order.ErrSideIsInvalid)
	}
	if s.Side.IsShort() {
		req.Amount = -s.Amount
	}
	// Bitfinex's fill or kill and immediate or cancel orders take a limit price, though a market order never rests
	// anyway; a good till crossing order is a post only limit order; and its orders expire only at a time, so a good
	// till day order needs one as good till time, and an end time given without good till time is refused rather than
	// left out. It has no stop or reduce orders
	switch {
	case s.TimeInForce.Is(order.StopOrReduce),
		s.TimeInForce.Is(order.FillOrKill) && s.Type != order.Limit,
		s.TimeInForce.Is(order.ImmediateOrCancel) && s.Type != order.Limit && s.Type != order.Market,
		s.TimeInForce.Is(order.GoodTillCrossing) && s.Type != order.Limit,
		s.TimeInForce.Is(order.GoodTillDay) && !s.TimeInForce.Is(order.GoodTillTime):
		return nil, fmt.Errorf("%w: %s for a %s order", order.ErrUnsupportedTimeInForce, s.TimeInForce, s.Type)
	case s.TimeInForce.Is(order.GoodTillTime) && s.EndTime.IsZero():
		return nil, fmt.Errorf("%w: %s orders need an end time", order.ErrUnsupportedTimeInForce, order.GoodTillTime)
	case !s.TimeInForce.Is(order.GoodTillTime) && !s.EndTime.IsZero():
		return nil, fmt.Errorf("%w: only %s orders take an end time", order.ErrUnsupportedTimeInForce, order.GoodTillTime)
	}
	// The response would report a trigger price Bitfinex was never sent
	if s.TriggerPrice != 0 && (s.Type == order.Limit || s.Type == order.Market) {
		return nil, fmt.Errorf("%w: %s orders have none", errTriggerPriceUnsupported, s.Type)
	}
	switch s.Type {
	case order.Limit:
		req.Type = OrderTypeLimit
		switch {
		case s.TimeInForce.Is(order.FillOrKill):
			req.Type = OrderTypeFillOrKill
		case s.TimeInForce.Is(order.ImmediateOrCancel):
			req.Type = OrderTypeImmediateOrCancel
		}
	case order.Market:
		req.Type, req.Price = OrderTypeMarket, 0
	case order.Stop, order.StopLimit:
		// A stop triggers at its trigger price, which Bitfinex takes as its price; a stop limit then places a limit
		// order at its price
		if err := checkStopDirection(s); err != nil {
			return nil, err
		}
		if s.TriggerPrice <= 0 {
			return nil, fmt.Errorf("%w: %s orders trigger at it", errTriggerPriceRequired, s.Type)
		}
		req.Type, req.Price = OrderTypeStop, s.TriggerPrice
		if s.Type == order.StopLimit {
			if s.Price <= 0 {
				return nil, fmt.Errorf("%w: a stop limit order places a limit order at it once triggered", order.ErrPriceMustBeSetIfLimitOrder)
			}
			req.Type, req.AuxiliaryLimitPrice = OrderTypeStopLimit, s.Price
		}
	case order.TrailingStop:
		if err := checkStopDirection(s); err != nil {
			return nil, err
		}
		if s.TrackingMode == order.Percentage {
			return nil, fmt.Errorf("%w: %s, as Bitfinex trails by a price distance", errTrackingModeUnsupported, s.TrackingMode)
		}
		if s.TriggerPrice != 0 {
			return nil, fmt.Errorf("%w: a %s order trails from when it is placed", errTriggerPriceUnsupported, s.Type)
		}
		req.Type, req.Price, req.TrailingPrice = OrderTypeTrailingStop, 0, s.TrackingValue
	}
	if err := checkPricePrecision(req.Price, req.AuxiliaryLimitPrice); err != nil {
		return nil, err
	}
	if s.AssetType == asset.Spot {
		req.Type = ExchangeOrderTypePrefix + req.Type
	}
	if s.TimeInForce.Is(order.PostOnly) || s.TimeInForce.Is(order.GoodTillCrossing) {
		req.Flags |= OrderFlagPostOnly
	}
	if s.ReduceOnly {
		req.Flags |= OrderFlagReduceOnly
	}
	if s.TimeInForce.Is(order.GoodTillTime) {
		req.TimeInForce = s.EndTime
	}
	if s.ClientOrderID != "" {
		// The order is reported with the ID as given, so it must be written as Bitfinex writes the number sent; for a zero,
		// REST sends no ID and the authenticated websocket one of its own
		cid, err := strconv.ParseUint(s.ClientOrderID, 10, 64)
		if err != nil || cid == 0 || strconv.FormatUint(cid, 10) != s.ClientOrderID {
			return nil, fmt.Errorf("%w: %q", errInvalidClientOrderID, s.ClientOrderID)
		}
		req.ClientOrderID = cid
	}
	return req, nil
}

// checkOrderOptions refuses what an order or a modification asks for that Bitfinex takes no field for, rather than
// leave it out of an order reported as placed or modified: a take profit, stop loss or stop entry to place once the
// order fills, a price type for its trigger and a slippage tolerance. The last price is a price type's zero value, so
// it reads the same as none
func checkOrderOptions(r *order.RiskManagementModes, triggerPriceType order.PriceType, slippageTolerance float64) error {
	if *r != (order.RiskManagementModes{}) {
		return errRiskManagementUnsupported
	}
	if triggerPriceType != order.LastPrice {
		return fmt.Errorf("%w: %s", errTriggerPriceTypeUnsupported, triggerPriceType)
	}
	if slippageTolerance != 0 {
		return fmt.Errorf("%w: %v", errSlippageUnsupported, slippageTolerance)
	}
	return nil
}

// checkStopDirection refuses a sell stop asked to trigger as the price rises, as Bitfinex's stops trigger as it rises for
// a buy and as it falls for a sell. Falling is the direction's zero value, so a buy asking for it reads the same as one
// asking for neither
func checkStopDirection(s *order.Submit) error {
	if s.StopDirection == order.StopUp && s.Side.IsShort() {
		return fmt.Errorf("%w: up for a %s %s order", errStopDirectionUnsupported, s.Side, s.Type)
	}
	return nil
}

// derivativeLeverage returns a derivative order's leverage as Bitfinex takes it, a whole number from 1 to 100
func derivativeLeverage(leverage float64) (uint64, error) {
	if leverage < minimumDerivativeLeverage || leverage > maximumDerivativeLeverage || leverage != math.Trunc(leverage) {
		return 0, fmt.Errorf("%w: %v, as Bitfinex takes a whole number from %d to %d", errInvalidLeverage, leverage, minimumDerivativeLeverage, maximumDerivativeLeverage)
	}
	return uint64(leverage), nil
}

// ModifyOrder updates an order's amount and prices over REST whichever connection is up, where a reply answers its own
// request, as an update's websocket notification names only the order, so one arriving after its wait has ended would
// answer the order's next update. It sends an update once, as a repeat of an amount would put back a fill made since. A
// modification carries none of what Bitfinex reads an update by: the order's type, which its prices follow, what the
// order has executed, as Bitfinex takes the amount an update gives as what remains of the order, and a derivative
// order's leverage, which Bitfinex needs to update it, so the order is looked up for each. A stop moves by its trigger
// price, and a stop limit by its trigger price and its limit price, each when given; a stop has no price of its own, so
// its price is neither sent nor reported, and a price given without a trigger price is refused. A trailing stop's stop
// trails the market, so a price for it is refused. An amount given with the side opposite the order's is refused, even
// unchanged, as Bitfinex signs an amount by its side; a side given with prices alone is ignored. Bitfinex does not
// change an order's type, so another is refused. Nor does it document that an update changes an order's client order
// ID, so any new one is refused, before the order is looked up. The response gives the order's own pair, asset, side,
// type and time in force. The last is left as it is, as a modification carries no expiry time and the order manager sets
// each one's time in force to what it holds for the order; UpdateOrder and WebsocketUpdateOrder change an order's expiry
// and flags, such as post only
func (e *Exchange) ModifyOrder(ctx context.Context, m *order.Modify) (*order.ModifyResponse, error) {
	if err := m.Validate(); err != nil {
		return nil, err
	}
	id, err := parseOrderID(m.OrderID)
	if err != nil {
		return nil, err
	}
	// Bitfinex signs an order's amount by its side, buying positive and selling negative
	if m.Amount != 0 && !m.Side.IsLong() && !m.Side.IsShort() {
		return nil, fmt.Errorf("%w: %s, and an order's amount is signed by its side", order.ErrSideIsInvalid, m.Side)
	}
	if m.NewClientOrderID != "" {
		return nil, fmt.Errorf("%w: %q", errClientOrderIDUnchangeable, m.NewClientOrderID)
	}
	if err := checkOrderOptions(&m.RiskManagementModes, m.TriggerPriceType, m.SlippageTolerance); err != nil {
		return nil, err
	}
	if ctx, err = e.contextWithCredentials(ctx); err != nil {
		return nil, err
	}
	o, err := e.openOrder(ctx, id)
	if err != nil {
		return nil, err
	}
	d, err := e.orderDetail(o)
	if err != nil {
		return nil, err
	}
	if m.Type != order.UnknownType && m.Type != order.AnyType && m.Type != d.Type {
		return nil, fmt.Errorf("%w: order %d is a %s order, not %s", errOrderTypeUnchangeable, id, d.Type, m.Type)
	}
	if m.Amount != 0 && m.Side.IsShort() != d.Side.IsShort() {
		return nil, fmt.Errorf("%w: order %d is a %s order, not %s", order.ErrSideIsInvalid, id, d.Side, m.Side)
	}
	req := &UpdateOrderRequest{ID: id}
	var remaining float64
	// What remains as looked up is neither sent, as Bitfinex would set what remains to it, undoing a fill made since, nor
	// reported, as the order store would take it, undoing a fill it holds by then; callers can give the order's own
	// amount with a price change
	if m.Amount != 0 && !sameAmount(m.Amount, d.Amount) {
		executed := orderExecutedAmount(o)
		// A float carries fewer than 8 decimal places of a large amount, so the whole amounts and what remains are both
		// compared, as either can differ where the other is the same
		unchanged := func() bool {
			return sameAmount(m.Amount, executed.Add(decimal.MustFromFloat(d.RemainingAmount)).InexactFloat64())
		}
		if isOrderStatusCut(o.Status) {
			trades, err := e.GetOrderTrades(ctx, &OrderTradesRequest{Symbol: o.Symbol, OrderID: id})
			if err != nil {
				return nil, err
			}
			// GetOrderInfo reports the order with this much executed, an estimate at times, so the whole amount it reports is
			// no change. Any other is worked out from a count of the order's fills
			if executed = cutOrderExecutedAmount(o, trades); !unchanged() {
				if executed, err = e.countOrderExecutedAmount(ctx, o, trades); err != nil {
					return nil, err
				}
			}
		}
		if !unchanged() {
			if remaining, err = remainingOrderAmount(m.Amount, id, executed); err != nil {
				return nil, err
			}
			if !sameAmount(remaining, d.RemainingAmount) {
				req.Amount = remaining
				if m.Side.IsShort() {
					req.Amount = -remaining
				}
			}
		}
	}
	if err := setUpdatePrices(req, d.Type, m); err != nil {
		return nil, err
	}
	if isDerivativePair(d.Pair) {
		if req.Leverage, err = orderLeverage(o); err != nil {
			return nil, err
		}
	}
	if _, err := e.UpdateOrder(request.WithRetryNotAllowed(ctx), req); err != nil {
		return nil, err
	}
	resp, err := m.DeriveModifyResponse()
	if err == nil {
		resp.Pair, resp.AssetType, resp.Side, resp.Type, resp.TimeInForce = d.Pair, d.AssetType, d.Side, d.Type, d.TimeInForce
		// Bitfinex's BTCUSD gives a pair without a delimiter, which cannot be read back from JSON
		resp.Pair.Delimiter = m.Pair.Delimiter
		// The websocket's order events carry what remains, and can reach the order store ahead of this reply
		if req.Amount != 0 && !e.canUseWebsocket(ctx) {
			resp.RemainingAmount = remaining
		}
		if d.Type == order.Stop {
			resp.Price = 0
		}
	}
	return resp, err
}

// remainingOrderAmount returns what remains of an order once modified to amount, which is what Bitfinex takes an
// update's amount as, less what the order has executed. It is worked out in decimal, so the amount sent carries no
// binary rounding error
func remainingOrderAmount(amount float64, id uint64, executed decimal.Decimal) (float64, error) {
	total, err := gctmath.DecimalFromFloat(amount)
	if err != nil {
		return 0, fmt.Errorf("%w: %v: %w", errInvalidAmount, amount, err)
	}
	remaining := total.Sub(executed)
	if !remaining.IsPositive() {
		return 0, fmt.Errorf("%w: %v, as order %d has executed %s of it", errInvalidAmount, amount, id, executed)
	}
	return remaining.InexactFloat64(), nil
}

// sameAmount reports whether two amounts are the same to the 8 decimal places Bitfinex keeps amounts to, as an amount
// carried as a float, such as the order store's, can differ past them from what Bitfinex reports
func sameAmount(a, b float64) bool {
	x, errX := gctmath.DecimalFromFloat(a)
	y, errY := gctmath.DecimalFromFloat(b)
	return errX == nil && errY == nil && x.Round(amountDecimalPlaces).Equal(y.Round(amountDecimalPlaces))
}

// setUpdatePrices sets the prices an update sends by the type of the order it updates, as placeOrderRequest places
// them: Bitfinex takes a stop's trigger price as its price, and a stop limit's limit price as its auxiliary limit price.
// A stop moves by its trigger price alone, as it is placed by, so a price without one is refused rather than dropped
func setUpdatePrices(req *UpdateOrderRequest, orderType order.Type, m *order.Modify) error {
	switch orderType {
	case order.Stop:
		if m.Price != 0 && m.TriggerPrice == 0 {
			return fmt.Errorf("%w: a stop order moves by its trigger price, not by price %v", errTriggerPriceRequired, m.Price)
		}
		req.Price = m.TriggerPrice
	case order.StopLimit:
		req.Price, req.AuxiliaryLimitPrice = m.TriggerPrice, m.Price
	case order.TrailingStop:
		if m.Price != 0 || m.TriggerPrice != 0 {
			return fmt.Errorf("%w: a trailing stop's stop trails the market by its distance", errPriceUnsupported)
		}
	default:
		// The modification's response would record a trigger price Bitfinex was never sent
		if m.TriggerPrice != 0 {
			return fmt.Errorf("%w: %s orders have none", errTriggerPriceUnsupported, orderType)
		}
		req.Price = m.Price
	}
	return checkPricePrecision(req.Price, req.AuxiliaryLimitPrice)
}

// checkPricePrecision returns an error for a price past the precision Bitfinex documents for every pair, five significant
// figures and eight decimals, as Bitfinex cuts a price with more significant figures while the wrapper reports an order
// at the prices it was given. Each price is read as the decimal the request sends, the shortest that converts back to it
func checkPricePrecision(prices ...float64) error {
	for _, p := range prices {
		// A zero price is none, and the request's body refuses a negative or non-finite one
		if p <= 0 || math.IsNaN(p) || math.IsInf(p, 0) {
			continue
		}
		s := strconv.FormatFloat(p, 'f', -1, 64)
		var decimals int
		if point := strings.IndexByte(s, '.'); point != -1 {
			decimals = len(s) - point - 1
		}
		if figures := strings.Trim(strings.Replace(s, ".", "", 1), "0"); len(figures) > 5 || decimals > 8 {
			return fmt.Errorf("%w: %s", errPriceTooPrecise, s)
		}
	}
	return nil
}

// openOrder returns an open order, by its ID
func (e *Exchange) openOrder(ctx context.Context, id uint64) (*OrderResponse, error) {
	orders, err := e.GetOpenOrders(ctx, &OpenOrdersRequest{IDs: []uint64{id}})
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(orders, func(o OrderResponse) bool { return o.ID == id })
	if i == -1 {
		return nil, fmt.Errorf("%w: %d is not open", order.ErrOrderNotFound, id)
	}
	return &orders[i], nil
}

// orderLeverage returns a derivative order's leverage, which Bitfinex reports in its meta data
func orderLeverage(o *OrderResponse) (uint64, error) {
	leverage, err := jsonparser.GetFloat(o.Meta, orderMetaLeverageKey)
	if err != nil {
		return 0, fmt.Errorf("%w: order %d: %w", errOrderLeverageUnknown, o.ID, err)
	}
	return derivativeLeverage(leverage)
}

// CancelOrder submits an order for cancellation through the authenticated websocket when it is logged in as the call's
// account, or over REST otherwise
func (e *Exchange) CancelOrder(ctx context.Context, c *order.Cancel) error {
	if err := c.Validate(c.StandardCancel()); err != nil {
		return err
	}
	id, err := parseOrderID(c.OrderID)
	if err != nil {
		return err
	}
	if ctx, err = e.contextWithCredentials(ctx); err != nil {
		return err
	}
	if e.canUseWebsocket(ctx) {
		_, err = e.WebsocketCancelExistingOrder(ctx, id)
		return err
	}
	_, err = e.CancelExistingOrder(ctx, &CancelExistingOrderRequest{ID: id})
	return err
}

// canUseWebsocket reports whether the websocket takes the call's orders, which needs authenticated use on and a login as
// their account
func (e *Exchange) canUseWebsocket(ctx context.Context) bool {
	if !e.Websocket.CanUseAuthenticatedWebsocketForWrapper() {
		return false
	}
	_, err := e.wsAccountConn(ctx)
	return err == nil
}

// parseOrderID returns an order ID as Bitfinex numbers it
func parseOrderID(orderID string) (uint64, error) {
	if orderID == "" {
		return 0, order.ErrOrderIDNotSet
	}
	id, err := strconv.ParseUint(orderID, 10, 64)
	if err != nil || id == 0 {
		return 0, fmt.Errorf("%w: %q", errOrderIDRequired, orderID)
	}
	return id, nil
}

// CancelBatchOrders submits orders for cancellation in one request, reporting the orders Bitfinex accepted pending
// cancellation, and any its reply leaves out unknown
func (e *Exchange) CancelBatchOrders(ctx context.Context, cancels []order.Cancel) (*order.CancelBatchResponse, error) {
	if len(cancels) == 0 {
		return nil, order.ErrCancelOrderIsNil
	}
	ids := make([]uint64, len(cancels))
	for i := range cancels {
		if a := cancels[i].AssetType; a != asset.Empty && !isOrderAsset(a) {
			return nil, fmt.Errorf("%w: %s", asset.ErrNotSupported, a)
		}
		if t := cancels[i].Type; t != order.UnknownType && t != order.AnyType && !isTradedOrderType(t) {
			return nil, fmt.Errorf("%w: %s", order.ErrUnsupportedOrderType, t)
		}
		id, err := parseOrderID(cancels[i].OrderID)
		if err != nil {
			return nil, err
		}
		ids[i] = id
	}
	statuses, err := e.submitOrderCancellations(ctx, &CancelOrdersRequest{IDs: ids}, ids)
	if err != nil {
		return nil, err
	}
	return &order.CancelBatchResponse{Status: statuses}, nil
}

// CancelAllOrders submits the account's open orders of an asset, on a pair and of a side and order type when they are
// given, for cancellation. A request naming none of them, such as the nil one the cancel all orders RPC sends, cancels
// every open order through Bitfinex's own cancellation of them all. An order ID, client order ID, time in force or
// margin type to cancel by is refused, as leaving it out could cancel more orders than asked
func (e *Exchange) CancelAllOrders(ctx context.Context, c *order.Cancel) (order.CancelAllResponse, error) {
	if c == nil {
		c = new(order.Cancel)
	}
	if err := c.Validate(c.NoOrderID()); err != nil {
		return order.CancelAllResponse{}, err
	}
	everyAsset := c.AssetType == asset.Empty || c.AssetType == asset.All
	if !everyAsset && !isOrderAsset(c.AssetType) {
		return order.CancelAllResponse{}, fmt.Errorf("%w: %s", asset.ErrNotSupported, c.AssetType)
	}
	oneSide := c.Side != order.UnknownSide && c.Side != order.AnySide
	if oneSide && !c.Side.IsLong() && !c.Side.IsShort() {
		return order.CancelAllResponse{}, fmt.Errorf("%w: %s", order.ErrSideIsInvalid, c.Side)
	}
	oneType := c.Type != order.UnknownType && c.Type != order.AnyType
	if oneType && !isTradedOrderType(c.Type) {
		return order.CancelAllResponse{}, fmt.Errorf("%w: %s", order.ErrUnsupportedOrderType, c.Type)
	}
	if c.TimeInForce != order.UnknownTIF {
		return order.CancelAllResponse{}, fmt.Errorf("%w: %s, as orders are cancelled by asset, pair, side and order type", order.ErrUnsupportedTimeInForce, c.TimeInForce)
	}
	if c.MarginType != margin.Unset {
		return order.CancelAllResponse{}, fmt.Errorf("%w: %s, as orders are cancelled by asset, pair, side and order type", margin.ErrMarginTypeUnsupported, c.MarginType)
	}
	ctx, err := e.contextWithCredentials(ctx)
	if err != nil {
		return order.CancelAllResponse{}, err
	}
	if c.Pair.IsEmpty() && everyAsset && !oneSide && !oneType {
		// Bitfinex's reply names the orders it cancels, so this needs no list of them, which Bitfinex can refuse or be slow
		// to send
		statuses, err := e.submitOrderCancellations(ctx, &CancelOrdersRequest{All: true}, nil)
		return order.CancelAllResponse{Status: statuses}, err
	}
	open, err := e.openOrderDetails(ctx, c.Pair, c.AssetType)
	if err != nil {
		return order.CancelAllResponse{}, err
	}
	ids := make([]uint64, 0, len(open))
	for i := range open {
		if (oneSide && open[i].Side.IsLong() != c.Side.IsLong()) || (oneType && open[i].Type != c.Type) {
			continue
		}
		id, err := parseOrderID(open[i].OrderID)
		if err != nil {
			return order.CancelAllResponse{}, err
		}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return order.CancelAllResponse{Status: map[string]string{}}, nil
	}
	statuses, err := e.submitOrderCancellations(ctx, &CancelOrdersRequest{IDs: ids}, ids)
	return order.CancelAllResponse{Status: statuses}, err
}

// submitOrderCancellations submits orders for cancellation over REST whichever connection is up, where a reply answers
// its own request, as the websocket's notification names none of the orders, so one arriving after its wait has ended
// would answer the next request. It sends a request once, as a repeat of one cancelling every order would reach an
// order placed since. It reports the orders Bitfinex's reply names pending cancellation, as Bitfinex confirms each
// cancellation with the order's close event, and any other listed for it unknown
func (e *Exchange) submitOrderCancellations(ctx context.Context, req *CancelOrdersRequest, ids []uint64) (map[string]string, error) {
	n, err := e.CancelOrders(request.WithRetryNotAllowed(ctx), req)
	if err != nil {
		return nil, err
	}
	statuses := make(map[string]string, len(ids))
	for _, id := range ids {
		statuses[strconv.FormatUint(id, 10)] = order.UnknownStatus.String()
	}
	for i := range n.Data {
		statuses[strconv.FormatUint(n.Data[i].ID, 10)] = order.PendingCancel.String()
	}
	return statuses, nil
}

// openOrderDetails returns the account's open orders of an asset, or of every asset when given all or none, on a pair
// when one is given
func (e *Exchange) openOrderDetails(ctx context.Context, p currency.Pair, a asset.Item) ([]order.Detail, error) {
	var orders []OrderResponse
	var err error
	if p.IsEmpty() {
		orders, err = e.GetOpenOrders(ctx, &OpenOrdersRequest{})
	} else {
		// Every asset's orders on a pair are on the pair's one symbol, a spot pair's margin orders included
		symbolAsset := a
		if !a.IsValid() {
			symbolAsset = asset.Spot
			if isDerivativePair(p) {
				symbolAsset = derivativeAsset(p.Quote)
			}
		}
		var symbol string
		if symbol, err = orderSymbol(symbolAsset, p); err != nil {
			return nil, err
		}
		orders, err = e.GetOpenOrdersBySymbol(ctx, &OpenOrdersBySymbolRequest{Symbol: symbol})
	}
	if err != nil {
		return nil, err
	}
	return e.orderDetails(orders, a)
}

// orderDetails returns orders as GCT records them, leaving out those of other assets when an asset is given
func (e *Exchange) orderDetails(orders []OrderResponse, a asset.Item) ([]order.Detail, error) {
	details := make([]order.Detail, 0, len(orders))
	for i := range orders {
		d, err := e.orderDetail(&orders[i])
		if err != nil {
			return nil, fmt.Errorf("order %d: %w", orders[i].ID, err)
		}
		if a.IsValid() && d.AssetType != a {
			continue
		}
		details = append(details, *d)
	}
	return details, nil
}

// GetOrderInfo returns an order, open or from the last two weeks' history, with the trades it made up to 10 days ago. Its
// pair and asset are its own, whatever pair and asset are given, as its ID alone finds it. An order whose trades show a
// fill its read does not is read once more, with its trades, to bring its status and amounts up to date; a fill that read
// misses too is left to the next call
func (e *Exchange) GetOrderInfo(ctx context.Context, orderID string, _ currency.Pair, _ asset.Item) (*order.Detail, error) {
	id, err := parseOrderID(orderID)
	if err != nil {
		return nil, err
	}
	if ctx, err = e.contextWithCredentials(ctx); err != nil {
		return nil, err
	}
	o, closed, err := e.orderByID(ctx, id)
	if err != nil {
		return nil, err
	}
	trades, err := e.GetOrderTrades(ctx, &OrderTradesRequest{Symbol: o.Symbol, OrderID: id})
	if err != nil {
		return nil, err
	}
	if isOrderReadBehindTrades(o, trades) {
		if o, closed, err = e.orderByID(ctx, id); err != nil {
			return nil, err
		}
		if trades, err = e.GetOrderTrades(ctx, &OrderTradesRequest{Symbol: o.Symbol, OrderID: id}); err != nil {
			return nil, err
		}
	}
	d, err := e.orderDetail(o)
	if err != nil {
		return nil, err
	}
	if closed {
		d.Status = closedOrderStatus(d.Status)
	}
	d.Trades = slices.Grow(d.Trades, len(trades))
	for j := range trades {
		t := &trades[j]
		side, err := orderSideFromAmount(t.ExecutedAmount)
		if err != nil {
			return nil, err
		}
		// Bitfinex sends fees as negative, as charged
		d.Trades = append(d.Trades, order.TradeHistory{
			Price:     t.ExecutedPrice,
			Amount:    math.Abs(t.ExecutedAmount),
			Fee:       -t.Fee,
			FeeAsset:  t.FeeCurrency.String(),
			Exchange:  e.Name,
			TID:       strconv.FormatUint(t.ID, 10),
			Type:      d.Type,
			Side:      side,
			Timestamp: t.ExecutedAt.Time(),
			IsMaker:   t.Maker == 1,
		})
		d.Fee -= t.Fee
	}
	if isOrderStatusCut(o.Status) {
		executed := cutOrderExecutedAmount(o, trades)
		d.Amount, d.ExecutedAmount = executed.Add(decimal.MustFromFloat(d.RemainingAmount)).InexactFloat64(), executed.InexactFloat64()
	}
	return d, nil
}

// isOrderReadBehindTrades reports whether an order's trades show a fill its read does not: one made after the read, or
// more than a status listing every fill lists
func isOrderReadBehindTrades(o *OrderResponse, trades []AccountTradeResponse) bool {
	updated := o.UpdatedAt.Time()
	if updated.IsZero() {
		return false
	}
	traded := decimal.Zero
	for i := range trades {
		if trades[i].ExecutedAt.Time().After(updated) {
			return true
		}
		traded = traded.Add(decimal.MustFromFloat(math.Abs(trades[i].ExecutedAmount)))
	}
	return !isOrderStatusCut(o.Status) && traded.GreaterThan(orderStatusExecutedAmount(o.Status))
}

// cutOrderExecutedAmount returns what an order whose status was cut short is taken to have executed: the total of its
// trades up to its update time, when it was created within their reach and they are not empty or short of the fills its
// status lists, or when they count more than the estimate from its amounts, and that estimate otherwise. Without its
// update time no dated trade counts, as any may be a fill made since
func cutOrderExecutedAmount(o *OrderResponse, trades []AccountTradeResponse) decimal.Decimal {
	estimate, traded := orderExecutedAmount(o), orderTradedAmount(o, trades)
	complete := traded.IsPositive() && traded.GreaterThanOrEqual(orderStatusExecutedAmount(o.Status)) && time.Since(o.CreatedAt.Time()) < orderTradesReach
	if complete || traded.GreaterThan(estimate) {
		return traded
	}
	return estimate
}

// orderTradedAmount returns what an order had executed by its update time, counted from its trades among trades
func orderTradedAmount(o *OrderResponse, trades []AccountTradeResponse) decimal.Decimal {
	traded := decimal.Zero
	for i := range trades {
		if trades[i].OrderID == o.ID && !trades[i].ExecutedAt.Time().After(o.UpdatedAt.Time()) {
			traded = traded.Add(decimal.MustFromFloat(math.Abs(trades[i].ExecutedAmount)))
		}
	}
	return traded
}

// countOrderExecutedAmount returns what an order whose status was cut short had executed when read, counted from its
// trades, as an estimate would have an update ask for the wrong size. The order's own trades reach back 10 days and, as
// Bitfinex's FIX gateway notes, can come back empty. For an order past orderTradesReach, or where they are empty or short
// of the fills the status lists, the account's trades on the order's pair are read, which needs a key that reads the
// account's history
func (e *Exchange) countOrderExecutedAmount(ctx context.Context, o *OrderResponse, own []AccountTradeResponse) (decimal.Decimal, error) {
	least, traded := orderStatusExecutedAmount(o.Status), orderTradedAmount(o, own)
	if traded.IsPositive() && traded.GreaterThanOrEqual(least) {
		if time.Since(o.CreatedAt.Time()) < orderTradesReach {
			return traded, nil
		}
		least = traded
	}
	// From a minute early, as a trade's time and its order's could be told by different clocks
	trades, err := pageBack(o.CreatedAt.Time().Add(-time.Minute), time.Time{}, tradesPageLimit, func(start, end time.Time) ([]AccountTradeResponse, error) {
		return e.GetAccountTradesBySymbol(ctx, &AccountTradesBySymbolRequest{Symbol: o.Symbol, Start: start, End: end, Limit: tradesPageLimit, Sort: -1})
	}, func(t *AccountTradeResponse) [2]uint64 { return [2]uint64{t.ID, t.OrderID} }, func(t *AccountTradeResponse) time.Time { return t.ExecutedAt.Time() })
	if err != nil {
		return decimal.Zero, fmt.Errorf("error reading the account's trades on %s: %w", o.Symbol, err)
	}
	if traded = orderTradedAmount(o, trades); !traded.IsPositive() || traded.LessThan(least) {
		return decimal.Zero, fmt.Errorf("%w: order %d", errOrderExecutedUnknown, o.ID)
	}
	return traded, nil
}

// orderByID returns an order, open or from the last two weeks' history, and whether it was from the history
func (e *Exchange) orderByID(ctx context.Context, id uint64) (o *OrderResponse, closed bool, err error) {
	orders, err := e.GetOpenOrders(ctx, &OpenOrdersRequest{IDs: []uint64{id}})
	if err != nil {
		return nil, false, err
	}
	i := slices.IndexFunc(orders, func(o OrderResponse) bool { return o.ID == id })
	if i == -1 {
		if orders, err = e.GetOrdersHistory(ctx, &OrdersHistoryRequest{IDs: []uint64{id}}); err != nil {
			return nil, false, err
		}
		if i = slices.IndexFunc(orders, func(o OrderResponse) bool { return o.ID == id }); i == -1 {
			return nil, false, fmt.Errorf("%w: %d", order.ErrOrderNotFound, id)
		}
		closed = true
	}
	return &orders[i], closed, nil
}

// filterOrders applies a request's filters to orders, which Bitfinex lists as buys and sells, so every name for the long
// side, such as order.Bid, takes the buys and every name for the short side the sells
func (e *Exchange) filterOrders(req *order.MultiOrderRequest, orders []order.Detail) order.FilteredOrders {
	filter := *req
	switch {
	case req.Side.IsLong():
		filter.Side = order.Buy
	case req.Side.IsShort():
		filter.Side = order.Sell
	}
	return filter.Filter(e.Name, orders)
}

// GetActiveOrders returns the account's open orders of an asset, on the request's pairs, or every pair when it names
// none
func (e *Exchange) GetActiveOrders(ctx context.Context, req *order.MultiOrderRequest) (order.FilteredOrders, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	orders, err := e.GetOpenOrders(ctx, &OpenOrdersRequest{})
	if err != nil {
		return nil, err
	}
	details, err := e.orderDetails(orders, req.AssetType)
	if err != nil {
		return nil, err
	}
	return e.filterOrders(req, details), nil
}

// GetOrderHistory returns the account's closed and cancelled orders from up to two weeks ago, of an asset, on the
// request's pairs, or every pair when it names none
func (e *Exchange) GetOrderHistory(ctx context.Context, req *order.MultiOrderRequest) (order.FilteredOrders, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	if err := common.StartEndTimeCheckSkipZero(req.StartTime, req.EndTime); err != nil {
		return nil, err
	}
	ctx, err := e.contextWithCredentials(ctx)
	if err != nil {
		return nil, err
	}
	// Bitfinex may refuse a window ending after the current UTC day, as most of its public histories do, so an end still to
	// come is left out of each history's first request, and the orders created after it are dropped. Ending the window now
	// instead, as historyEnd does, could lose the newest orders while this computer's clock is behind Bitfinex's. Those
	// dropped take up places, so a full page can end in the start's millisecond with more of its orders to read, and
	// pageBack would stop there unless the start is cut to that millisecond, as it is sent
	windowStart, windowEnd := req.StartTime, req.EndTime
	if windowEnd.After(time.Now()) {
		windowStart, windowEnd = windowStart.Truncate(time.Millisecond), time.Time{}
	}
	orderID := func(o *OrderResponse) uint64 { return o.ID }
	createdAt := func(o *OrderResponse) time.Time { return o.CreatedAt.Time() }
	var orders []OrderResponse
	if len(req.Pairs) == 0 {
		orders, err = pageBack(windowStart, windowEnd, ordersHistoryPageLimit, func(start, end time.Time) ([]OrderResponse, error) {
			return e.GetOrdersHistory(ctx, &OrdersHistoryRequest{Start: start, End: end, Limit: ordersHistoryPageLimit})
		}, orderID, createdAt)
		if err != nil {
			return nil, err
		}
	}
	for _, p := range req.Pairs {
		symbol, err := orderSymbol(req.AssetType, p)
		if err != nil {
			return nil, err
		}
		pairOrders, err := pageBack(windowStart, windowEnd, ordersHistoryPageLimit, func(start, end time.Time) ([]OrderResponse, error) {
			return e.GetOrdersHistoryBySymbol(ctx, &OrdersHistoryBySymbolRequest{Symbol: symbol, Start: start, End: end, Limit: ordersHistoryPageLimit})
		}, orderID, createdAt)
		if err != nil {
			return nil, err
		}
		orders = append(orders, pairOrders...)
	}
	if !windowEnd.Equal(req.EndTime) {
		orders = slices.DeleteFunc(orders, func(o OrderResponse) bool { return o.CreatedAt.Time().After(req.EndTime) })
	}
	details, err := e.orderDetails(orders, req.AssetType)
	if err != nil {
		return nil, err
	}
	for i := range details {
		details[i].Status = closedOrderStatus(details[i].Status)
	}
	return e.filterOrders(req, details), nil
}

// GetDepositAddress returns an address depositing a currency, over a chain when it has several, into a wallet: the
// account ID names exchange, margin or funding, and funding takes deposits when it names none
func (e *Exchange) GetDepositAddress(ctx context.Context, c currency.Code, accountID, chain string) (*deposit.Address, error) {
	if c.IsEmpty() {
		return nil, currency.ErrCurrencyCodeEmpty
	}
	if accountID == "" {
		accountID = WalletTypeFunding
	}
	ctx, err := e.contextWithCredentials(ctx)
	if err != nil {
		return nil, err
	}
	method, err := e.transferMethod(ctx, c, chain)
	if err != nil {
		return nil, err
	}
	n, err := e.RequestDepositAddress(ctx, &DepositAddressRequest{Wallet: accountID, Method: method})
	if err != nil {
		return nil, err
	}
	// A currency needing a tag, memo or payment ID has its address in the pool address, and the tag in its place
	if n.Data.PoolAddress != "" {
		return &deposit.Address{Address: n.Data.PoolAddress, Tag: n.Data.Address, Chain: method}, nil
	}
	return &deposit.Address{Address: n.Data.Address, Chain: method}, nil
}

// WithdrawCryptocurrencyFunds withdraws a cryptocurrency, over a chain when it has several, from the exchange wallet,
// or the wallet the request's wallet ID names
func (e *Exchange) WithdrawCryptocurrencyFunds(ctx context.Context, w *withdraw.Request) (*withdraw.ExchangeResponse, error) {
	if err := w.Validate(); err != nil {
		return nil, err
	}
	ctx, err := e.contextWithCredentials(ctx)
	if err != nil {
		return nil, err
	}
	method, err := e.transferMethod(ctx, w.Currency, w.Crypto.Chain)
	if err != nil {
		return nil, err
	}
	wallet := w.WalletID
	if wallet == "" {
		wallet = WalletTypeExchange
	}
	travel, err := withdrawalTravelRule(&w.Travel)
	if err != nil {
		return nil, err
	}
	req := &WithdrawalRequest{Wallet: wallet, Method: method, Amount: w.Amount, Address: w.Crypto.Address, PaymentID: w.Crypto.AddressTag, Note: w.Description, TravelRule: travel}
	// A Lightning withdrawal pays an invoice, which takes the address's place and states the amount requested, so the
	// invoice must ask for the request's amount, read as the shortest decimal of its float, which the withdrawal manager
	// records
	if method == TransactionMethodLightning {
		invoiceAmount, err := lightningInvoiceAmount(w.Crypto.Address)
		if err != nil {
			return nil, err
		}
		if amount, err := gctmath.DecimalFromFloat(w.Amount); err != nil || !amount.Equal(invoiceAmount) {
			return nil, fmt.Errorf("%w: the invoice asks for %s BTC and the request for %v", errLightningInvoiceAmountMismatch, invoiceAmount, w.Amount)
		}
		req.Invoice, req.Address, req.Amount = w.Crypto.Address, "", 0
	}
	n, err := e.RequestWithdrawal(ctx, req)
	if err != nil {
		return nil, err
	}
	return &withdraw.ExchangeResponse{ID: strconv.FormatUint(n.Data.ID, 10), Status: n.Status}, nil
}

// withdrawalTravelRule returns the travel rule details of a withdrawal, or none when it names no beneficiary and no
// provider: the account itself as the beneficiary, or the person it names, whose name Bitfinex takes as first names
// and a last name, split at its last space, and the provider the withdrawal goes to
func withdrawalTravelRule(t *withdraw.TravelRule) (*TravelRuleDetails, error) {
	name := strings.Fields(t.BeneficiaryName)
	if !t.IsSelf && len(name) == 0 && t.BeneficiaryFinancialInstitution == "" {
		return nil, nil
	}
	details := &TravelRuleDetails{BeneficiarySelf: t.IsSelf, VirtualAssetServiceProviderName: t.BeneficiaryFinancialInstitution}
	// The account's verification data names it, so a name given with it is not sent
	if t.IsSelf || len(name) == 0 {
		return details, nil
	}
	if len(name) == 1 {
		return nil, fmt.Errorf("%w: %q", errTravelRuleNameIncomplete, t.BeneficiaryName)
	}
	details.FirstName, details.LastName = strings.Join(name[:len(name)-1], " "), name[len(name)-1]
	return details, nil
}

// lightningInvoiceAmount returns the BTC a Bitcoin mainnet Lightning invoice asks for, which BOLT11 writes in the
// invoice's human-readable part, the text before its last 1: lnbc, then a whole number of BTC, or of thousandths,
// millionths, billionths or trillionths of one with the multiplier m, u, n or p. It refuses an invoice without an
// amount, which leaves the amount to the payer, trillionths that are no whole number of millisatoshis, and a number
// past 64 bits
func lightningInvoiceAmount(invoice string) (decimal.Decimal, error) {
	humanReadable, _, ok := strings.CutLast(strings.ToLower(invoice), "1")
	if !ok {
		return decimal.Decimal{}, fmt.Errorf("%w: no separator", errInvalidLightningInvoice)
	}
	amount, ok := strings.CutPrefix(humanReadable, "lnbc")
	if !ok {
		return decimal.Decimal{}, fmt.Errorf("%w: %q is not a Bitcoin mainnet invoice", errInvalidLightningInvoice, humanReadable)
	}
	if amount == "" {
		return decimal.Decimal{}, errLightningInvoiceAmountMissing
	}
	var places int
	switch amount[len(amount)-1] {
	case 'm':
		places = 3
	case 'u':
		places = 6
	case 'n':
		places = 9
	case 'p':
		places = 12
	}
	digits := amount
	if places != 0 {
		digits = amount[:len(amount)-1]
	}
	units, err := strconv.ParseUint(digits, 10, 64)
	if err != nil || places == 12 && units%10 != 0 {
		return decimal.Decimal{}, fmt.Errorf("%w: amount %q", errInvalidLightningInvoice, amount)
	}
	return decimal.NewFromString(strconv.FormatUint(units, 10) + "e-" + strconv.Itoa(places))
}

// WithdrawFiatFunds withdraws fiat by wire from the exchange wallet, or the wallet the request's wallet ID names,
// through Bitfinex's v1 API, as v2 has no equivalent
func (e *Exchange) WithdrawFiatFunds(ctx context.Context, w *withdraw.Request) (*withdraw.ExchangeResponse, error) {
	if err := w.Validate(); err != nil {
		return nil, err
	}
	wallet := w.WalletID
	if wallet == "" {
		wallet = WalletTypeExchange
	}
	resp, err := e.RequestFiatWithdrawal(ctx, &FiatWithdrawalRequest{Wallet: wallet, Withdrawal: w})
	if err != nil {
		return nil, err
	}
	return &withdraw.ExchangeResponse{ID: strconv.FormatUint(resp.WithdrawalID, 10), Status: resp.Status}, nil
}

// WithdrawFiatFundsToInternationalBank withdraws fiat by wire, as WithdrawFiatFunds does
func (e *Exchange) WithdrawFiatFundsToInternationalBank(ctx context.Context, w *withdraw.Request) (*withdraw.ExchangeResponse, error) {
	return e.WithdrawFiatFunds(ctx, w)
}

// GetFeeByType returns an estimate of a fee: a trade's from the account's summary, or nothing without credentials, a
// cryptocurrency withdrawal's from Bitfinex's configuration, and a wire's from its fee schedule
func (e *Exchange) GetFeeByType(ctx context.Context, f *exchange.FeeBuilder) (float64, error) {
	if err := common.NilGuard(f); err != nil {
		return 0, err
	}
	if !e.AreCredentialsValid(ctx) && f.FeeType == exchange.CryptocurrencyTradeFee {
		f.FeeType = exchange.OfflineTradeFee
	}
	var fee float64
	switch f.FeeType {
	case exchange.CryptocurrencyTradeFee:
		summary, err := e.GetAccountSummary(ctx)
		if err != nil {
			return 0, err
		}
		fee = tradingFeeRate(&summary.FeeRates, f.Pair, f.IsMaker) * f.PurchasePrice * f.Amount
	case exchange.CryptocurrencyWithdrawalFee:
		var err error
		if fee, err = e.cryptocurrencyWithdrawalFee(ctx, f.Pair.Base); err != nil {
			return 0, err
		}
	case exchange.InternationalBankDepositFee:
		// Bitfinex charges 0.1% of a wire deposit, and at least 60 dollars or euros
		fee = max(0.001*f.Amount, wireFeeMinimum(f.FiatCurrency, 60))
	case exchange.InternationalBankWithdrawalFee:
		// Bitfinex charges 0.1% of a standard wire withdrawal, and at least 100 dollars or euros; a fee request cannot ask
		// for an express wire's fee
		fee = max(0.001*f.Amount, wireFeeMinimum(f.FiatCurrency, 100))
	case exchange.OfflineTradeFee:
		// Bitfinex charges no trading fees
	}
	// A maker rebate is no fee
	return max(fee, 0), nil
}

// cryptocurrencyWithdrawalFee returns what Bitfinex charges to withdraw a currency. Bitfinex prices Tether's tokens by
// chain instead, each under its method less the TETHER prefix, such as USE for tetheruse, so a token withdrawn over one
// chain is charged that chain's fee, and one withdrawn over several needs its chain, which a fee request cannot give
func (e *Exchange) cryptocurrencyWithdrawalFee(ctx context.Context, c currency.Code) (float64, error) {
	fees, err := e.GetCurrencyWithdrawalFees(ctx)
	if err != nil {
		return 0, err
	}
	feeOf := func(key string) (float64, bool) {
		i := slices.IndexFunc(fees, func(w CurrencyWithdrawalFeeResponse) bool { return strings.EqualFold(w.Currency.String(), key) })
		if i == -1 {
			return 0, false
		}
		return fees[i].Fee.Amount, true
	}
	if fee, ok := feeOf(exchangeCurrency(c).String()); ok {
		return fee, nil
	}
	method, err := e.transferMethod(ctx, c, "")
	if err != nil {
		return 0, err
	}
	if chain, ok := strings.CutPrefix(method, "tether"); ok {
		if fee, ok := feeOf(chain); ok {
			return fee, nil
		}
	}
	return 0, fmt.Errorf("%w: no withdrawal fee for %s", currency.ErrCurrencyNotSupported, c)
}

// wireFeeMinimum returns the least Bitfinex charges for a wire in a currency, which it sets for dollars and euros
func wireFeeMinimum(c currency.Code, minimum float64) float64 {
	if c.Equal(currency.USD) || c.Equal(currency.EUR) {
		return minimum
	}
	return 0
}

// tradingFeeRate returns the account's fee rate trading a pair, which Bitfinex sets for derivatives apart, and for other
// pairs by what they are quoted in: fiat, a stablecoin or another cryptocurrency
func tradingFeeRate(rates *SummaryFeeRates, p currency.Pair, maker bool) float64 {
	if isDerivativePair(p) {
		if maker {
			// Bitfinex reports what a derivative maker is paid, the fee negated
			return -rates.Maker.DerivativeRebate
		}
		return rates.Taker.Derivative
	}
	switch {
	case maker && p.Quote.IsFiatCurrency():
		return rates.Maker.ToFiat
	case maker && p.Quote.IsStableCurrency():
		return rates.Maker.ToStable
	case maker:
		return rates.Maker.ToCrypto
	case p.Quote.IsFiatCurrency():
		return rates.Taker.ToFiat
	case p.Quote.IsStableCurrency():
		return rates.Taker.ToStable
	}
	return rates.Taker.ToCrypto
}

// exchangeCurrency returns the code Bitfinex names a currency by: UST for Tether's USDT
func exchangeCurrency(c currency.Code) currency.Code {
	if c.Equal(currency.USDT) {
		return currency.UST
	}
	return c
}

// transferMethod returns the method a currency is deposited and withdrawn over: the chain given, which may be
// required when the currency has several
func (e *Exchange) transferMethod(ctx context.Context, c currency.Code, chain string) (string, error) {
	methods, err := e.GetAvailableTransferChains(ctx, c)
	if err != nil {
		return "", err
	}
	switch {
	case chain != "":
		if i := slices.IndexFunc(methods, func(m string) bool { return strings.EqualFold(m, chain) }); i != -1 {
			return methods[i], nil
		}
		return "", fmt.Errorf("%w %s over %q, which has %s", errTransferMethodUnknown, c, chain, methods)
	case len(methods) > 1:
		return "", fmt.Errorf("%w: %s has %s", errTransferMethodNeeded, c, methods)
	}
	return methods[0], nil
}

// GetAvailableTransferChains returns the methods a currency is deposited and withdrawn over, in effect its chains, such
// as bitcoin, or tetheruse and tetherusx for USDT on Ethereum and Tron
func (e *Exchange) GetAvailableTransferChains(ctx context.Context, c currency.Code) ([]string, error) {
	if c.IsEmpty() {
		return nil, currency.ErrCurrencyCodeEmpty
	}
	methods, err := e.GetTransferMethods(ctx)
	if err != nil {
		return nil, err
	}
	name := exchangeCurrency(c)
	chains := make([]string, 0, len(methods))
	for i := range methods {
		if slices.ContainsFunc(methods[i].Currencies, name.Equal) {
			chains = append(chains, strings.ToLower(methods[i].Method))
		}
	}
	if len(chains) == 0 {
		return nil, fmt.Errorf("%w: %w %s", currency.ErrCurrencyNotSupported, errTransferMethodUnknown, c)
	}
	return chains, nil
}

// AuthenticateWebsocket logs the account connection in as the call's account. The connection keeps the account it is
// logged in as until it reconnects, so another's login is refused
func (e *Exchange) AuthenticateWebsocket(ctx context.Context) error {
	conn, err := e.Websocket.GetConnection(wsAccountConnection)
	if err != nil {
		return err
	}
	return e.wsSendAuth(ctx, conn)
}

// ValidateAPICredentials validates current credentials used for wrapper functionality
func (e *Exchange) ValidateAPICredentials(ctx context.Context, a asset.Item) error {
	_, err := e.UpdateAccountBalances(ctx, a)
	return e.CheckTransientError(err)
}

// GetHistoricCandles returns candles between a time period for a set time interval
func (e *Exchange) GetHistoricCandles(ctx context.Context, p currency.Pair, a asset.Item, interval kline.Interval, start, end time.Time) (*kline.Item, error) {
	req, err := e.GetKlineRequest(p, a, interval, start, end, false)
	if err != nil {
		return nil, err
	}
	weekly, err := e.readWeeklyForTwoWeeks(req)
	if err != nil {
		return nil, err
	}
	if weekly {
		// GetKlineRequest counted the two-week candles against the request's limit, which one request reads weekly
		if count := kline.TotalCandlesPerInterval(req.Start, req.End, req.ExchangeInterval); count > req.RequestLimit {
			return nil, fmt.Errorf("%w: %d weekly candles make the two-week candles requested, more than the %d a request returns", kline.ErrRequestExceedsExchangeLimits, count, req.RequestLimit)
		}
	}
	candles, err := e.getCandles(ctx, req.Pair, req.Asset, req.ExchangeInterval, req.Start, req.End, req.RequestLimit)
	if err != nil {
		return nil, err
	}
	return req.ProcessResponse(candles)
}

// GetHistoricCandlesExtended returns candles between a time period for a set time interval, over several requests
func (e *Exchange) GetHistoricCandlesExtended(ctx context.Context, p currency.Pair, a asset.Item, interval kline.Interval, start, end time.Time) (*kline.Item, error) {
	req, err := e.GetKlineExtendedRequest(p, a, interval, start, end)
	if err != nil {
		return nil, err
	}
	weekly, err := e.readWeeklyForTwoWeeks(req.Request)
	if err != nil {
		return nil, err
	}
	if weekly {
		// The weekly candles are paged, and matched with the ranges they fill, a week at a time
		if req.RangeHolder, err = req.GetRanges(req.RequestLimit); err != nil {
			return nil, err
		}
	}
	timeSeries := make([]kline.Candle, 0, req.Size())
	for i := range req.RangeHolder.Ranges {
		// The last candle asked for may have yet to end, and a page that starts in the future has nothing to read
		if req.RangeHolder.Ranges[i].Start.Time.After(time.Now()) {
			break
		}
		candles, err := e.getCandles(ctx, req.Pair, req.Asset, req.ExchangeInterval, req.RangeHolder.Ranges[i].Start.Time, req.RangeHolder.Ranges[i].End.Time, req.RequestLimit)
		if err != nil {
			return nil, err
		}
		timeSeries = append(timeSeries, candles...)
	}
	return req.ProcessResponse(timeSeries)
}

// readWeeklyForTwoWeeks has a request for two-week candles read weekly ones, up to their limit, from which its candles
// are made, reporting whether it does: Bitfinex's 14D candles open every 14 days from the Unix epoch, on Thursdays,
// where GCT's two weeks open on Mondays, as its weeks do. The request is then the one GCT builds to make candles from a
// shorter interval, whose candles its callers count against the request's limit, and an extended request pages
func (e *Exchange) readWeeklyForTwoWeeks(r *kline.Request) (bool, error) {
	if r.ExchangeInterval != kline.TwoWeek {
		return false, nil
	}
	limit, err := e.Features.Enabled.Kline.GetIntervalResultLimit(kline.OneWeek)
	if err != nil {
		return false, err
	}
	r.ExchangeInterval, r.RequestLimit = kline.OneWeek, limit
	return true, nil
}

// getCandles returns a pair's, or a funding currency's, candles oldest first
func (e *Exchange) getCandles(ctx context.Context, p currency.Pair, a asset.Item, interval kline.Interval, start, end time.Time, limit uint64) ([]kline.Candle, error) {
	symbol, err := symbolFor(a, p)
	if err != nil {
		return nil, err
	}
	req := &CandlesHistoryRequest{Symbol: symbol, Interval: interval, Start: start, End: historyEnd(start, end), Limit: limit, Sort: 1}
	if a == asset.MarginFunding {
		req.Period = fundingCandlePeriod
	}
	candles, err := e.GetCandlesHistory(ctx, req)
	if err != nil {
		return nil, err
	}
	resp := make([]kline.Candle, len(candles))
	for i := range candles {
		resp[i] = kline.Candle{
			Time:   candles[i].Time.Time(),
			Open:   candles[i].Open,
			High:   candles[i].High,
			Low:    candles[i].Low,
			Close:  candles[i].Close,
			Volume: candles[i].Volume,
		}
	}
	return resp, nil
}

// GetServerTime returns the current exchange server time.
func (e *Exchange) GetServerTime(context.Context, asset.Item) (time.Time, error) {
	return time.Time{}, common.ErrFunctionNotSupported
}

// GetFuturesContractDetails returns the perpetual contracts of a futures asset, the derivative pairs its collateral
// margins, with each one's latest funding rate. Bitfinex's derivatives are all linear perpetual contracts, settled in
// their collateral
func (e *Exchange) GetFuturesContractDetails(ctx context.Context, a asset.Item) ([]futures.Contract, error) {
	if !a.IsFutures() {
		return nil, futures.ErrNotFuturesAsset
	}
	if !isDerivativeAsset(a) {
		return nil, fmt.Errorf("%w: %s", asset.ErrNotSupported, a)
	}
	info, err := e.GetFuturesPairInfo(ctx)
	if err != nil {
		return nil, err
	}
	statuses, err := e.GetDerivativesStatus(ctx, nil)
	if err != nil {
		return nil, err
	}
	statusByKey := make(map[string]*DerivativeStatusResponse, len(statuses))
	for i := range statuses {
		statusByKey[statuses[i].Key] = &statuses[i].Status
	}
	contracts := make([]futures.Contract, 0, len(info))
	for i := range info {
		if strings.Contains(info[i].Pair, testListingMarker) {
			continue
		}
		p, err := pairFromSymbol(info[i].Pair)
		if err != nil {
			return nil, err
		}
		if derivativeAsset(p.Quote) != a {
			continue
		}
		c := futures.Contract{
			Exchange:           e.Name,
			Name:               p,
			Underlying:         currency.NewPair(underlyingCurrency(p.Base), underlyingCurrency(p.Quote)),
			Asset:              a,
			StartDate:          info[i].Info.FirstTradeTime.Time(),
			IsActive:           true,
			Type:               futures.Perpetual,
			SettlementType:     futures.Linear,
			SettlementCurrency: p.Quote,
			MarginCurrency:     p.Quote,
			Multiplier:         1,
		}
		// The margin opening a position needs bounds its leverage
		if initial := info[i].Info.InitialMargin; initial > 0 {
			c.MaxLeverage = 1 / initial
		}
		if s, ok := statusByKey["t"+info[i].Pair]; ok {
			c.LatestRate = latestFundingRate(s)
			// Bitfinex caps a funding payment, either way
			c.FundingRateFloor = decimal.MustFromFloat(-s.ClampMaximum)
			c.FundingRateCeiling = decimal.MustFromFloat(s.ClampMaximum)
		}
		contracts = append(contracts, c)
	}
	return contracts, nil
}

// latestFundingRate returns the funding rate Bitfinex set at a derivative's latest funding event, which it reports
// until the next, a funding interval on
func latestFundingRate(s *DerivativeStatusResponse) fundingrate.Rate {
	r := fundingrate.Rate{Rate: decimal.MustFromFloat(s.CurrentFunding)}
	if next := s.NextFundingTime.Time(); !next.IsZero() {
		r.Time = next.Add(-derivativeFundingInterval)
	}
	return r
}

// GetLatestFundingRates returns the funding rates Bitfinex set at the latest funding events of a futures asset's pair,
// or of its enabled pairs when none is given, with the time of each pair's next. Bitfinex reports the funding accruing
// towards the next event rather than a predicted rate, so one cannot be asked for
func (e *Exchange) GetLatestFundingRates(ctx context.Context, r *fundingrate.LatestRateRequest) ([]fundingrate.LatestRateResponse, error) {
	if err := common.NilGuard(r); err != nil {
		return nil, err
	}
	if !isDerivativeAsset(r.Asset) {
		return nil, fmt.Errorf("%w: %s %s", futures.ErrNotPerpetualFuture, r.Asset, r.Pair)
	}
	if r.IncludePredictedRate {
		return nil, fmt.Errorf("%w: predicted funding rates", common.ErrFunctionNotSupported)
	}
	pairs := currency.Pairs{r.Pair}
	if r.Pair.IsEmpty() {
		var err error
		if pairs, err = e.GetEnabledPairs(r.Asset); err != nil {
			return nil, err
		}
		if len(pairs) == 0 {
			return nil, fmt.Errorf("%w: %s", currency.ErrCurrencyPairsEmpty, r.Asset)
		}
	}
	keys := make([]string, len(pairs))
	for i, p := range pairs {
		var err error
		if keys[i], err = symbolFor(r.Asset, p); err != nil {
			return nil, err
		}
	}
	statuses, err := e.GetDerivativesStatus(ctx, keys)
	if err != nil {
		return nil, err
	}
	resp := make([]fundingrate.LatestRateResponse, len(pairs))
	for i, p := range pairs {
		j := slices.IndexFunc(statuses, func(s DerivativeStatusEntryResponse) bool { return s.Key == keys[i] })
		if j == -1 {
			return nil, fmt.Errorf("%w: %s %s", fundingrate.ErrNoFundingRatesFound, r.Asset, p)
		}
		resp[i] = fundingrate.LatestRateResponse{
			Exchange:       e.Name,
			Asset:          r.Asset,
			Pair:           p,
			LatestRate:     latestFundingRate(&statuses[j].Status),
			TimeOfNextRate: statuses[j].Status.NextFundingTime.Time(),
			TimeChecked:    time.Now(),
		}
	}
	return resp, nil
}

// GetHistoricalFundingRates returns the funding rates Bitfinex applied at a perpetual contract's funding events within a
// window, from its status history: the last snapshot before an event reports the rate it applied. Funding payments and
// predicted rates are not supported, as Bitfinex's ledgers record payments by currency rather than by contract, and it
// gives no predicted rate
func (e *Exchange) GetHistoricalFundingRates(ctx context.Context, r *fundingrate.HistoricalRatesRequest) (*fundingrate.HistoricalRates, error) {
	if err := common.NilGuard(r); err != nil {
		return nil, err
	}
	if !isDerivativeAsset(r.Asset) {
		return nil, fmt.Errorf("%w: %s %s", futures.ErrNotPerpetualFuture, r.Asset, r.Pair)
	}
	switch {
	case r.IncludePayments:
		return nil, fmt.Errorf("%w: funding payments", common.ErrFunctionNotSupported)
	case r.IncludePredictedRate:
		return nil, fmt.Errorf("%w: predicted funding rates", common.ErrFunctionNotSupported)
	}
	if err := common.StartEndTimeCheck(r.StartDate, r.EndDate); err != nil {
		return nil, err
	}
	symbol, err := symbolFor(r.Asset, r.Pair)
	if err != nil {
		return nil, err
	}
	// The snapshots of the interval before the window report the rate of an event at its start. There are none from before
	// 1970, whose very start GCT takes for an unset time
	start := r.StartDate.Add(-derivativeFundingInterval)
	if !start.After(time.Unix(0, 0)) {
		start = r.StartDate
	}
	end := historyEnd(start, r.EndDate)
	snapshots, err := pageBack(start, end, statusHistoryPageLimit, func(pageStart, pageEnd time.Time) ([]DerivativeStatusResponse, error) {
		return e.GetDerivativesStatusHistory(ctx, &DerivativesStatusHistoryRequest{Key: symbol, Start: pageStart, End: pageEnd, Limit: statusHistoryPageLimit, Sort: -1})
	}, func(s *DerivativeStatusResponse) int64 { return s.Time.Time().UnixMilli() }, func(s *DerivativeStatusResponse) time.Time { return s.Time.Time() })
	if err != nil {
		return nil, err
	}
	events := min(len(snapshots), int(r.EndDate.Sub(r.StartDate)/derivativeFundingInterval)+1)
	rates := make([]fundingrate.Rate, 0, events)
	seen := make(common.Seen[int64], events)
	for i := range snapshots {
		event := snapshots[i].NextFundingTime.Time()
		if event.Before(r.StartDate) || event.After(end) || seen.CheckAndRecord(event.UnixMilli()) {
			continue
		}
		rates = append(rates, fundingrate.Rate{Time: event, Rate: decimal.MustFromFloat(snapshots[i].CurrentFunding)})
	}
	if len(rates) == 0 {
		return nil, fmt.Errorf("%w: %s %s from %s to %s", fundingrate.ErrNoFundingRatesFound, r.Asset, r.Pair, r.StartDate, r.EndDate)
	}
	slices.SortFunc(rates, func(a, b fundingrate.Rate) int { return a.Time.Compare(b.Time) })
	return &fundingrate.HistoricalRates{
		Exchange:     e.Name,
		Asset:        r.Asset,
		Pair:         r.Pair,
		StartDate:    rates[0].Time,
		EndDate:      rates[len(rates)-1].Time,
		LatestRate:   rates[len(rates)-1],
		FundingRates: rates,
	}, nil
}

// IsPerpetualFutureCurrency reports whether an asset trades perpetual contracts, as Bitfinex's derivatives all are
func (e *Exchange) IsPerpetualFutureCurrency(a asset.Item, _ currency.Pair) (bool, error) {
	return isDerivativeAsset(a), nil
}

// GetCollateralCurrencyForContract returns the currency a perpetual contract's positions are collateralised in, its
// quote, such as USTF0, which the derivatives wallet holds
func (e *Exchange) GetCollateralCurrencyForContract(a asset.Item, p currency.Pair) (currency.Code, asset.Item, error) {
	if !isDerivativeAsset(a) {
		return currency.EMPTYCODE, asset.Empty, fmt.Errorf("%w: %s", futures.ErrNotPerpetualFuture, a)
	}
	if _, err := symbolFor(a, p); err != nil {
		return currency.EMPTYCODE, asset.Empty, err
	}
	return p.Quote.Upper(), a, nil
}

// GetOpenInterest returns the open interest of perpetual contracts in their base currency: of the pairs given, or of
// every derivative pair Bitfinex lists
func (e *Exchange) GetOpenInterest(ctx context.Context, keys ...key.PairAsset) ([]futures.OpenInterest, error) {
	symbols := make([]string, len(keys))
	for i := range keys {
		if !isDerivativeAsset(keys[i].Asset) {
			return nil, fmt.Errorf("%w: %s %s", asset.ErrNotSupported, keys[i].Asset, keys[i].Pair())
		}
		var err error
		if symbols[i], err = symbolFor(keys[i].Asset, keys[i].Pair()); err != nil {
			return nil, err
		}
	}
	statuses, err := e.GetDerivativesStatus(ctx, symbols)
	if err != nil {
		return nil, err
	}
	resp := make([]futures.OpenInterest, 0, len(statuses))
	for i := range statuses {
		if len(keys) == 0 && strings.Contains(statuses[i].Key, testListingMarker) {
			continue
		}
		p, err := pairFromSymbol(statuses[i].Key)
		if err != nil {
			return nil, err
		}
		resp = append(resp, futures.OpenInterest{
			Key:          key.NewExchangeAssetPair(e.Name, derivativeAsset(p.Quote), p),
			OpenInterest: statuses[i].Status.OpenInterest,
		})
	}
	return resp, nil
}

// SetLeverage is not supported, as Bitfinex takes a derivative's leverage with each order, from order.Submit's
// Leverage, rather than as a setting
func (e *Exchange) SetLeverage(context.Context, asset.Item, currency.Pair, margin.Type, float64, order.Side) error {
	return fmt.Errorf("%w: Bitfinex takes leverage with each order", common.ErrFunctionNotSupported)
}

// GetLeverage returns the leverage of the active position on a perpetual contract; Bitfinex takes leverage with each
// order, so a contract has none without a position. A contract's only margin type is isolated, so it need not be given
func (e *Exchange) GetLeverage(ctx context.Context, a asset.Item, p currency.Pair, marginType margin.Type, _ order.Side) (float64, error) {
	if marginType != margin.Unset && marginType != margin.Isolated {
		return 0, fmt.Errorf("%w: %s, as each derivative position holds its own collateral", margin.ErrMarginTypeUnsupported, marginType)
	}
	pos, err := e.derivativePosition(ctx, a, p)
	if err != nil {
		return 0, err
	}
	return pos.Leverage, nil
}

// derivativePosition returns the active position on a perpetual contract
func (e *Exchange) derivativePosition(ctx context.Context, a asset.Item, p currency.Pair) (*PositionResponse, error) {
	if !isDerivativeAsset(a) {
		return nil, fmt.Errorf("%w: %s", futures.ErrNotPerpetualFuture, a)
	}
	symbol, err := symbolFor(a, p)
	if err != nil {
		return nil, err
	}
	positions, err := e.GetActivePositions(ctx)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(positions, func(pos PositionResponse) bool { return pos.Symbol == symbol })
	if i == -1 {
		return nil, fmt.Errorf("%w: %s %s", futures.ErrNoPositionsFound, a, p)
	}
	return &positions[i], nil
}

// GetFuturesPositionSummary returns the active position on a perpetual contract, which holds its own collateral, as an
// isolated margin position does
func (e *Exchange) GetFuturesPositionSummary(ctx context.Context, r *futures.PositionSummaryRequest) (*futures.PositionSummary, error) {
	if err := common.NilGuard(r); err != nil {
		return nil, err
	}
	if r.CalculateOffline {
		return nil, common.ErrCannotCalculateOffline
	}
	pos, err := e.derivativePosition(ctx, r.Asset, r.Pair)
	if err != nil {
		return nil, err
	}
	return &futures.PositionSummary{
		Pair:                      r.Pair,
		Asset:                     r.Asset,
		MarginType:                margin.Isolated,
		Currency:                  r.Pair.Quote.Upper(),
		StartDate:                 pos.CreatedAt.Time(),
		IsolatedMargin:            decimal.MustFromFloat(pos.Collateral),
		CollateralUsed:            decimal.MustFromFloat(pos.Collateral),
		Leverage:                  decimal.MustFromFloat(pos.Leverage),
		EstimatedLiquidationPrice: decimal.MustFromFloat(pos.LiquidationPrice),
		CurrentSize:               decimal.MustFromFloat(pos.Amount),
		ContractSettlementType:    futures.Linear,
		AverageOpenPrice:          decimal.MustFromFloat(pos.BasePrice),
		UnrealisedPNL:             decimal.MustFromFloat(pos.ProfitLoss),
	}, nil
}

// GetFuturesPositionOrders returns the orders of perpetual contracts placed within a window, open or closed, from up to
// two weeks ago, which is as far back as Bitfinex's order history reaches. A window starting earlier is refused, unless
// the request respects the order history limits: it then starts two weeks ago, and holds no orders if it ended by then
func (e *Exchange) GetFuturesPositionOrders(ctx context.Context, r *futures.PositionsRequest) ([]futures.PositionResponse, error) {
	if err := common.NilGuard(r); err != nil {
		return nil, err
	}
	if !isDerivativeAsset(r.Asset) {
		return nil, fmt.Errorf("%w: %s", futures.ErrNotPerpetualFuture, r.Asset)
	}
	if len(r.Pairs) == 0 {
		return nil, currency.ErrCurrencyPairsEmpty
	}
	if err := common.StartEndTimeCheck(r.StartDate, r.EndDate); err != nil {
		return nil, err
	}
	start := r.StartDate
	if earliest := time.Now().Add(-orderHistoryReach); start.Before(earliest) {
		if !r.RespectOrderHistoryLimits {
			return nil, fmt.Errorf("%w: Bitfinex's order history reaches back to %s", futures.ErrOrderHistoryTooLarge, earliest.UTC().Format(time.RFC3339))
		}
		start = earliest
	}
	// GetOrderHistory refuses these too, but only once the open orders have been read
	for _, p := range r.Pairs {
		if _, err := orderSymbol(r.Asset, p); err != nil {
			return nil, err
		}
	}
	ctx, err := e.contextWithCredentials(ctx)
	if err != nil {
		return nil, err
	}
	resp := make([]futures.PositionResponse, len(r.Pairs))
	for i, p := range r.Pairs {
		resp[i] = futures.PositionResponse{Pair: p, Asset: r.Asset, ContractSettlementType: futures.Linear}
		// A window that ended by the time the order history begins holds no order to read
		if !start.Before(r.EndDate) {
			continue
		}
		// Open orders are read before the history, so an order closing between the two reads is in the history rather than
		// in neither, and the open orders the history lists are left out
		open, err := e.openOrderDetails(ctx, p, r.Asset)
		if err != nil {
			return nil, err
		}
		req := &order.MultiOrderRequest{AssetType: r.Asset, Pairs: currency.Pairs{p}, StartTime: start, EndTime: r.EndDate, Side: order.AnySide, Type: order.AnyType}
		closed, err := e.GetOrderHistory(ctx, req)
		if err != nil {
			return nil, err
		}
		closedIDs := make(map[string]bool, len(closed))
		for j := range closed {
			closedIDs[closed[j].OrderID] = true
		}
		resp[i].Orders = slices.DeleteFunc(req.Filter(e.Name, open), func(d order.Detail) bool { return closedIDs[d.OrderID] })
		resp[i].Orders = append(resp[i].Orders, closed...)
	}
	return resp, nil
}

// ChangePositionMargin sets the collateral of the active position on a perpetual contract, which holds its own, as an
// isolated margin position does. A contract has no other margin type, so it need not be given
func (e *Exchange) ChangePositionMargin(ctx context.Context, r *margin.PositionChangeRequest) (*margin.PositionChangeResponse, error) {
	if err := common.NilGuard(r); err != nil {
		return nil, err
	}
	if !isDerivativeAsset(r.Asset) {
		return nil, fmt.Errorf("%w: %s", futures.ErrNotPerpetualFuture, r.Asset)
	}
	if r.MarginType != margin.Unset && r.MarginType != margin.Isolated {
		return nil, fmt.Errorf("%w: %s, as each derivative position holds its own collateral", margin.ErrMarginTypeUnsupported, r.MarginType)
	}
	if r.NewAllocatedMargin <= 0 {
		return nil, margin.ErrNewAllocatedMarginRequired
	}
	symbol, err := symbolFor(r.Asset, r.Pair)
	if err != nil {
		return nil, err
	}
	set, err := e.SetDerivativePositionCollateral(ctx, &DerivativePositionCollateralRequest{Symbol: symbol, Collateral: r.NewAllocatedMargin})
	if err != nil {
		return nil, err
	}
	if !set.Success {
		return nil, fmt.Errorf("%w: %s %s", errPositionCollateralNotSet, r.Asset, r.Pair)
	}
	return &margin.PositionChangeResponse{
		Exchange:        e.Name,
		Pair:            r.Pair,
		Asset:           r.Asset,
		MarginType:      margin.Isolated,
		AllocatedMargin: r.NewAllocatedMargin,
	}, nil
}

// GetCurrencyTradeURL returns the URL to the exchange's trade page for the given asset and currency pair
func (e *Exchange) GetCurrencyTradeURL(_ context.Context, a asset.Item, p currency.Pair) (string, error) {
	if _, err := e.CurrencyPairs.IsPairEnabled(p, a); err != nil {
		return "", err
	}
	base, quote := p.Base.Upper().String(), p.Quote.Upper().String()
	switch a {
	case asset.Spot:
		return tradeBaseURL + "/t/" + base + ":" + quote + "?type=exchange", nil
	case asset.Margin:
		return tradeBaseURL + "/t/" + base + ":" + quote + "?type=margin", nil
	case asset.MarginFunding:
		return tradeBaseURL + "/f/" + base, nil
	case asset.USDTMarginedFutures, asset.CoinMarginedFutures:
		// A derivative pair trades as nothing else, so its page needs no type
		return tradeBaseURL + "/t/" + base + ":" + quote, nil
	}
	return "", fmt.Errorf("%w: %s", asset.ErrNotSupported, a)
}
