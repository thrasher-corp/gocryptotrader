package deribit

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
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/order/limits"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/deposit"
	"github.com/thrasher-corp/gocryptotrader/exchanges/fill"
	"github.com/thrasher-corp/gocryptotrader/exchanges/fundingrate"
	"github.com/thrasher-corp/gocryptotrader/exchanges/futures"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/margin"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/protocol"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	"github.com/thrasher-corp/gocryptotrader/exchanges/trade"
	"github.com/thrasher-corp/gocryptotrader/log"
	"github.com/thrasher-corp/gocryptotrader/portfolio/withdraw"
	"github.com/thrasher-corp/gocryptotrader/types/decimal"
)

var (
	errUnsupportedOrderType   = errors.New("unsupported order type")
	errUnsupportedOrderStatus = errors.New("unsupported order status")
	errTrailingStopDistance   = errors.New("a trailing stop needs a distance tracking value")
	errBookSummaryNotFound    = errors.New("book summary not found")
	errOrderLabelNotUnique    = errors.New("label does not identify one open order")
	errCandleFieldsMismatch   = errors.New("candle fields differ in length")
	errTradePagingStalled     = errors.New("trades sharing one timestamp fill a whole page")
	errDepositAddressNetwork  = errors.New("deposit address is on another network")
	errQuoteAmountUnsupported = errors.New("quote amount not supported, as Deribit sizes orders by amount")
	errSlippageUnsupported    = errors.New("slippage tolerance not supported")
	errEndTimeUnsupported     = errors.New("end time not supported")
	errTriggerUnsupported     = errors.New("trigger price not supported for a limit or market order")
	errAssetMismatch          = errors.New("instrument does not belong to the order's asset")
	errEditCancelledOrder     = errors.New("order cancelled on edit")
)

const (
	tradeBaseURL      = "https://www.deribit.com/"
	tradeSpot         = "spot/"
	tradeFutures      = "futures/"
	tradeOptions      = "options/"
	tradeFuturesCombo = "futures-spreads/"
	tradeOptionsCombo = "combos/"

	perpString = "PERPETUAL"

	// orderBookDepth is the number of levels UpdateOrderbook requests on each side
	orderBookDepth = 1000
	// tradesPageSize is the most trades, and maximumFundingRatePage the most hourly funding records, a page returns
	tradesPageSize         = 1000
	maximumFundingRatePage = 744
	// latestFundingRateWindow is how far back GetLatestFundingRates looks for the latest hourly funding record
	latestFundingRateWindow = 16 * time.Hour
	// optionFeeCap is the share of an option's price its fee is capped at
	optionFeeCap = 0.125
	// instrumentTypeReversed is the instrument type of an inverse instrument
	instrumentTypeReversed = "reversed"
)

// anyCurrency selects every currency where a method accepts it; Deribit rejects it upper case
var anyCurrency = currency.ANY.Lower()

// SetDefaults sets the basic defaults for Deribit
func (e *Exchange) SetDefaults() {
	e.Name = "Deribit"
	e.Enabled = true
	e.Verbose = true
	e.API.CredentialsValidator.RequiresKey = true
	e.API.CredentialsValidator.RequiresSecret = true

	dashFormat := &currency.PairFormat{Uppercase: true, Delimiter: currency.DashDelimiter}
	underscoreFormat := &currency.PairFormat{Uppercase: true, Delimiter: currency.UnderscoreDelimiter}
	if err := e.SetAssetPairStore(asset.Spot, currency.PairStore{AssetEnabled: true, RequestFormat: underscoreFormat, ConfigFormat: underscoreFormat}); err != nil {
		log.Errorf(log.ExchangeSys, "%s error storing %q default asset formats: %s", e.Name, asset.Spot, err)
	}
	for _, a := range []asset.Item{asset.Futures, asset.Options, asset.OptionCombo, asset.FutureCombo} {
		if err := e.SetAssetPairStore(a, currency.PairStore{AssetEnabled: true, RequestFormat: dashFormat, ConfigFormat: dashFormat}); err != nil {
			log.Errorf(log.ExchangeSys, "%s error storing %q default asset formats: %s", e.Name, a, err)
		}
	}

	// Fill out the capabilities/features that the exchange supports
	e.Features = exchange.Features{
		Supports: exchange.FeaturesSupported{
			REST:      true,
			Websocket: true,
			RESTCapabilities: protocol.Features{
				TickerFetching:        true,
				KlineFetching:         true,
				TradeFetching:         true,
				OrderbookFetching:     true,
				AutoPairUpdates:       true,
				AccountInfo:           true,
				GetOrder:              true,
				GetOrders:             true,
				CancelOrders:          true,
				CancelOrder:           true,
				SubmitOrder:           true,
				ModifyOrder:           true,
				UserTradeHistory:      true,
				CryptoDeposit:         true,
				CryptoWithdrawal:      true,
				TradeFee:              true,
				CryptoWithdrawalFee:   true,
				MultiChainDeposits:    true,
				MultiChainWithdrawals: true,
			},
			WebsocketCapabilities: protocol.Features{
				TickerFetching:    true,
				OrderbookFetching: true,
			},
			WithdrawPermissions: exchange.AutoWithdrawCrypto,
			Kline: kline.ExchangeCapabilitiesSupported{
				Intervals: true,
			},
			FuturesCapabilities: exchange.FuturesCapabilities{
				Positions:    true,
				Leverage:     true,
				FundingRates: true,
				SupportedFundingRateFrequencies: map[kline.Interval]bool{
					kline.OneHour: true,
				},
				OpenInterest: exchange.OpenInterestSupport{
					Supported: true,
				},
			},
		},
		Enabled: exchange.FeaturesEnabled{
			AutoPairUpdates: true,
			Kline: kline.ExchangeCapabilitiesEnabled{
				Intervals: kline.DeployExchangeIntervals(
					kline.IntervalCapacity{Interval: kline.OneMin},
					kline.IntervalCapacity{Interval: kline.ThreeMin},
					kline.IntervalCapacity{Interval: kline.FiveMin},
					kline.IntervalCapacity{Interval: kline.TenMin},
					kline.IntervalCapacity{Interval: kline.FifteenMin},
					kline.IntervalCapacity{Interval: kline.ThirtyMin},
					kline.IntervalCapacity{Interval: kline.OneHour},
					kline.IntervalCapacity{Interval: kline.TwoHour},
					// NOTE: The supported time intervals below are returned
					// offset to +8 hours. This may lead to
					// issues with candle quality and conversion as the
					// intervals may be broken up. The below intervals
					// are therefore constructed from the intervals above.
					// kline.IntervalCapacity{Interval: kline.ThreeHour},
					// kline.IntervalCapacity{Interval: kline.SixHour},
					// kline.IntervalCapacity{Interval: kline.TwelveHour},
					// kline.IntervalCapacity{Interval: kline.OneDay},
				),
				GlobalResultLimit: 500,
			},
		},
		Subscriptions: defaultSubscriptions.Clone(),
	}

	var err error
	e.Requester, err = request.New(e.Name,
		common.NewHTTPClientWithTimeout(exchange.DefaultHTTPTimeout),
		request.WithLimiter(rateLimits),
	)
	if err != nil {
		log.Errorln(log.ExchangeSys, err)
	}
	for _, assetType := range []asset.Item{asset.Options, asset.OptionCombo, asset.FutureCombo} {
		if err = e.DisableAssetWebsocketSupport(assetType); err != nil {
			log.Errorln(log.ExchangeSys, err)
		}
	}
	e.API.Endpoints = e.NewEndpoints()
	err = e.API.Endpoints.SetDefaultEndpoints(map[exchange.URL]string{
		exchange.RestFutures:           apiURL,
		exchange.RestSpot:              apiURL,
		exchange.RestSpotSupplementary: testnetAPIURL,
		exchange.WebsocketSpot:         websocketURL,
	})
	if err != nil {
		log.Errorln(log.ExchangeSys, err)
	}
	e.Websocket = websocket.NewManager()
	e.WebsocketResponseMaxLimit = exchange.DefaultWebsocketResponseMaxLimit
	e.WebsocketResponseCheckTimeout = exchange.DefaultWebsocketResponseCheckTimeout
}

// Setup takes in the supplied exchange configuration details and sets params
func (e *Exchange) Setup(exch *config.Exchange) error {
	err := exch.Validate()
	if err != nil {
		return err
	}
	if !exch.Enabled {
		e.SetEnabled(false)
		return nil
	}
	err = e.SetupDefaults(exch)
	if err != nil {
		return err
	}
	e.Features.Subscriptions = e.resetUnsupportedBookDepths(e.Features.Subscriptions)
	wsURL, err := e.API.Endpoints.GetURL(exchange.WebsocketSpot)
	if err != nil {
		return err
	}
	err = e.Websocket.Setup(&websocket.ManagerSetup{
		ExchangeConfig:                         exch,
		Features:                               &e.Features.Supports.WebsocketCapabilities,
		UseMultiConnectionManagement:           true,
		FillsFeed:                              e.Features.Enabled.FillsFeed,
		MaxWebsocketSubscriptionsPerConnection: maximumChannelsPerConnection,
	})
	if err != nil {
		return err
	}

	// The request connection is set up first, so the manager dials and logs it in before it generates the subscriptions,
	// which leave out private channels once a login has failed
	err = e.Websocket.SetupNewConnection(&websocket.ConnectionSetup{
		URL:                      wsURL,
		ResponseCheckTimeout:     exch.WebsocketResponseCheckTimeout,
		ResponseMaxLimit:         exch.WebsocketResponseMaxLimit,
		Connector:                e.connectRequestConnection,
		Authenticate:             e.websocketAuthenticate,
		Handler:                  e.wsHandleData,
		MessageFilter:            WebsocketRequestConnection,
		SubscriptionsNotRequired: true,
	})
	if err != nil {
		return err
	}
	return e.Websocket.SetupNewConnection(&websocket.ConnectionSetup{
		URL:                   wsURL,
		ResponseCheckTimeout:  exch.WebsocketResponseCheckTimeout,
		ResponseMaxLimit:      exch.WebsocketResponseMaxLimit,
		Connector:             e.WebsocketConnect,
		Authenticate:          e.websocketAuthenticate,
		GenerateSubscriptions: e.generateSubscriptions,
		Subscriber:            e.Subscribe,
		Unsubscriber:          e.Unsubscribe,
		Handler:               e.wsHandleData,
		MessageFilter:         WebsocketSubscriptionConnection,
	})
}

// websocketForWrapper reports whether a wrapper method sends its request over the websocket: a public request whenever
// the websocket is connected, and a private request only when the configuration also lets the wrapper use the
// authenticated websocket
func (e *Exchange) websocketForWrapper(private bool) bool {
	if !e.Websocket.IsConnected() {
		return false
	}
	return !private || e.Websocket.CanUseAuthenticatedWebsocketForWrapper()
}

// websocketForAccount reports whether a wrapper method sends a private request made with credentials over the websocket:
// only when websocketForWrapper allows it and the request connection is known to be logged in as their client, whose
// account Deribit then answers for
func (e *Exchange) websocketForAccount(creds *accounts.Credentials) bool {
	if !e.websocketForWrapper(true) {
		return false
	}
	conn, err := e.Websocket.GetConnection(WebsocketRequestConnection)
	login := e.connectionLogin(conn)
	return err == nil && login != nil && login.Key == creds.Key
}

// wrapperClientKey is the context key of the client a wrapper method makes its private requests for
type wrapperClientKey struct{}

// withClient returns a context for a wrapper method's private requests made with credentials. It carries them, so that
// all the requests use them even if others replace them meanwhile, and names their client, so that none is sent over the
// websocket once another client has logged in
func withClient(ctx context.Context, creds *accounts.Credentials) context.Context {
	return context.WithValue(accounts.DeployCredentialsToContext(ctx, creds), wrapperClientKey{}, creds.Key)
}

// privateCall returns the context and transport for a wrapper method's private requests, made with the credentials ctx
// selects now
func (e *Exchange) privateCall(ctx context.Context) (context.Context, bool, error) {
	creds, err := e.GetCredentials(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("%w: %w", request.ErrAuthRequestFailed, err)
	}
	return withClient(ctx, creds), e.websocketForAccount(creds), nil
}

// pairInstrument returns the instrument name of a pair
func (e *Exchange) pairInstrument(p currency.Pair, a asset.Item) (string, error) {
	if p.IsEmpty() {
		return "", currency.ErrCurrencyPairEmpty
	}
	formatted, err := e.FormatExchangeCurrency(p, a)
	if err != nil {
		return "", err
	}
	return formatPairString(a, formatted), nil
}

// assetKind returns the instrument kind of a supported asset
func (e *Exchange) assetKind(a asset.Item) (string, error) {
	if !e.SupportsAsset(a) {
		return "", fmt.Errorf("%w: %s", asset.ErrNotSupported, a)
	}
	return e.GetAssetKind(a), nil
}

// FetchTradablePairs returns the active instruments of an asset as pairs
func (e *Exchange) FetchTradablePairs(ctx context.Context, a asset.Item) (currency.Pairs, error) {
	kind, err := e.assetKind(a)
	if err != nil {
		return nil, err
	}
	instruments, err := e.getInstruments(ctx, &InstrumentsRequest{Currency: anyCurrency, Kind: kind}, e.websocketForWrapper(false))
	if err != nil {
		return nil, err
	}
	return e.tradablePairs(a, instruments)
}

// UpdateTradablePairs updates the available pairs of every asset, enabled or not, from one request for every instrument
func (e *Exchange) UpdateTradablePairs(ctx context.Context) error {
	instruments, err := e.getInstruments(ctx, &InstrumentsRequest{Currency: anyCurrency}, e.websocketForWrapper(false))
	if err != nil {
		return err
	}
	byAsset := make(map[asset.Item][]InstrumentResponse)
	for i := range instruments {
		// A kind Deribit adds later is left out until it is supported
		if a, err := e.StringToAssetKind(instruments[i].Kind); err == nil {
			byAsset[a] = append(byAsset[a], instruments[i])
		}
	}
	var errs error
	for _, a := range e.GetAssetTypes(false) {
		pairs, err := e.tradablePairs(a, byAsset[a])
		if err != nil {
			errs = common.AppendError(errs, err)
			continue
		}
		errs = common.AppendError(errs, e.UpdatePairs(pairs, a, false))
	}
	return errs
}

// tradablePairs returns the active instruments as pairs; for spot it also remembers which instruments Deribit routes to
// Coinbase Exchange, whose trades and candles it does not stream
func (e *Exchange) tradablePairs(a asset.Item, instruments []InstrumentResponse) (currency.Pairs, error) {
	pairs := make(currency.Pairs, 0, len(instruments))
	routed := make(map[string]struct{})
	for i := range instruments {
		if !instruments[i].IsActive {
			continue
		}
		pair, err := currency.NewPairFromString(instruments[i].InstrumentName)
		if err != nil {
			return nil, err
		}
		pairs = pairs.Add(pair)
		if instruments[i].IsCoinbaseExchangeRouted || instruments[i].IsCoinbaseSpotRouted {
			routed[instruments[i].InstrumentName] = struct{}{}
		}
	}
	if a == asset.Spot {
		e.coinbaseRoutedSpotMtx.Lock()
		e.coinbaseRoutedSpot = routed
		e.coinbaseRoutedSpotMtx.Unlock()
	}
	return pairs, nil
}

// isCoinbaseRoutedSpot reports whether Deribit routes a spot instrument to Coinbase Exchange
func (e *Exchange) isCoinbaseRoutedSpot(instrumentName string) bool {
	e.coinbaseRoutedSpotMtx.RLock()
	defer e.coinbaseRoutedSpotMtx.RUnlock()
	_, ok := e.coinbaseRoutedSpot[instrumentName]
	return ok
}

// isCoinbaseRoutedSpotCurrency reports whether a currency, or any when every currency is meant, is the base or quote of
// a spot instrument Deribit routes to Coinbase Exchange
func (e *Exchange) isCoinbaseRoutedSpotCurrency(ccy string) bool {
	e.coinbaseRoutedSpotMtx.RLock()
	defer e.coinbaseRoutedSpotMtx.RUnlock()
	for instrumentName := range e.coinbaseRoutedSpot {
		base, quote, _ := strings.Cut(instrumentName, currency.UnderscoreDelimiter)
		if ccy == channelAny || strings.EqualFold(ccy, base) || strings.EqualFold(ccy, quote) {
			return true
		}
	}
	return false
}

// UpdateTickers updates the tickers of an asset's enabled pairs from the book summaries of the currencies Deribit
// summarises them under, one request per currency, as Deribit summarises no more than one currency at a time; summaries
// leave out the best bid and ask sizes and the index price, which UpdateTicker returns
func (e *Exchange) UpdateTickers(ctx context.Context, a asset.Item) error {
	kind, err := e.assetKind(a)
	if err != nil {
		return err
	}
	pairs, err := e.GetEnabledPairs(a)
	if err != nil {
		return err
	}
	names := make([]string, len(pairs))
	var currencies currency.Currencies
	var errs error
	for i, pair := range pairs {
		if names[i], err = e.pairInstrument(pair, a); err != nil {
			errs = common.AppendError(errs, err)
			continue
		}
		if c := summaryCurrency(a, names[i]); !currencies.Contains(c) {
			currencies = append(currencies, c)
		}
	}
	overWebsocket := e.websocketForWrapper(false)
	summaries := make(map[string]*BookSummaryResponse)
	for _, c := range currencies {
		resp, err := e.getBookSummaryByCurrency(ctx, &BookSummaryByCurrencyRequest{Currency: c, Kind: kind}, overWebsocket)
		if err != nil {
			errs = common.AppendError(errs, fmt.Errorf("%s: %w", c, err))
			continue
		}
		for i := range resp {
			summaries[resp[i].InstrumentName] = &resp[i]
		}
	}
	prices := make([]ticker.Price, 0, len(pairs))
	for i, pair := range pairs {
		name := names[i]
		if name == "" {
			continue
		}
		summary, ok := summaries[name]
		if !ok {
			errs = common.AppendError(errs, fmt.Errorf("%w: %s", errBookSummaryNotFound, name))
			continue
		}
		prices = append(prices, *summary.tickerPrice(e.Name, pair, a))
	}
	if len(prices) == 0 {
		return errs
	}
	_, err = ticker.ProcessBatch(prices)
	return common.AppendError(errs, err)
}

// UpdateTicker updates and returns a pair's ticker
func (e *Exchange) UpdateTicker(ctx context.Context, p currency.Pair, a asset.Item) (*ticker.Price, error) {
	name, err := e.pairInstrument(p, a)
	if err != nil {
		return nil, err
	}
	resp, err := e.getTicker(ctx, name, e.websocketForWrapper(false))
	if err != nil {
		return nil, err
	}
	if err := ticker.ProcessTicker(resp.tickerPrice(e.Name, p, a)); err != nil {
		return nil, err
	}
	return ticker.GetTicker(e.Name, p, a)
}

// summaryCurrency returns the currency Deribit summarises an instrument's book under: a spot pair's quote currency, as
// a currency's spot summaries list every pair it is either side of and spot pairs share far fewer quote currencies
// than base ones, or a derivative's settlement currency
func summaryCurrency(a asset.Item, instrumentName string) currency.Code {
	if a != asset.Spot {
		return settlementCurrency(instrumentName)
	}
	_, quote, _ := strings.Cut(instrumentName, currency.UnderscoreDelimiter)
	return currency.NewCode(quote)
}

// settlementCurrency returns the currency a derivative settles in, which Deribit groups its instruments and orders
// under: the quote currency of a linear derivative's underlying pair, such as USDC for SOL_USDC-PERPETUAL, or else its
// underlying currency, such as BTC for BTC-PERPETUAL
func settlementCurrency(instrumentName string) currency.Code {
	underlying, _, _ := strings.Cut(instrumentName, currency.DashDelimiter)
	base, quote, linear := strings.Cut(underlying, currency.UnderscoreDelimiter)
	if linear {
		return currency.NewCode(quote)
	}
	return currency.NewCode(base)
}

// tickerPrice converts a ticker; min_price and max_price bound the price an order may carry rather than the day's
// range, and implied_bid and implied_ask, served only for combos, are priced off the legs, while best_bid_amount and
// best_ask_amount size the combo's own resting orders
func (t *TickerResponse) tickerPrice(exchangeName string, p currency.Pair, a asset.Item) *ticker.Price {
	return &ticker.Price{
		ExchangeName: exchangeName,
		Pair:         p,
		AssetType:    a,
		LastUpdated:  t.Timestamp.Time(),
		Bid:          t.BestBidPrice,
		BidSize:      t.BestBidAmount,
		Ask:          t.BestAskPrice,
		AskSize:      t.BestAskAmount,
		Last:         t.LastPrice,
		Close:        t.LastPrice,
		High:         t.Stats.High,
		Low:          t.Stats.Low,
		BaseVolume:   t.Stats.Volume,
		QuoteVolume:  quoteVolume(t.Stats.VolumeUSD, t.Stats.VolumeNotional, a),
		MarkPrice:    t.MarkPrice,
		IndexPrice:   t.IndexPrice,
		OpenInterest: t.OpenInterest,
	}
}

// tickerPrice converts a book summary, whose creation timestamp is when Deribit compiled it
func (b *BookSummaryResponse) tickerPrice(exchangeName string, p currency.Pair, a asset.Item) *ticker.Price {
	return &ticker.Price{
		ExchangeName: exchangeName,
		Pair:         p,
		AssetType:    a,
		LastUpdated:  b.CreationTimestamp.Time(),
		Bid:          b.BidPrice,
		Ask:          b.AskPrice,
		Last:         b.LastPrice,
		Close:        b.LastPrice,
		High:         b.High,
		Low:          b.Low,
		BaseVolume:   b.Volume,
		QuoteVolume:  quoteVolume(b.VolumeUSD, b.VolumeNotional, a),
		MarkPrice:    b.MarkPrice,
		OpenInterest: b.OpenInterest,
	}
}

// quoteVolume returns the 24 hour volume in the instrument's quote currency. Deribit serves
// volume_notional in that currency wherever it applies, while volume_usd is the USD premium
// turnover, which a BTC or ETH quoted option must not report as its own
func quoteVolume(volumeUSD, volumeNotional float64, a asset.Item) float64 {
	if volumeNotional != 0 || a == asset.Options || a == asset.OptionCombo {
		return volumeNotional
	}
	return volumeUSD
}

// UpdateOrderbook updates and returns a pair's order book
func (e *Exchange) UpdateOrderbook(ctx context.Context, p currency.Pair, a asset.Item) (*orderbook.Book, error) {
	name, err := e.pairInstrument(p, a)
	if err != nil {
		return nil, err
	}
	resp, err := e.getOrderBook(ctx, &OrderBookRequest{InstrumentName: name, Depth: orderBookDepth}, e.websocketForWrapper(false))
	if err != nil {
		return nil, err
	}
	book := &orderbook.Book{
		Exchange:          e.Name,
		Pair:              p,
		Asset:             a,
		Bids:              orderBookLevels(resp.Bids),
		Asks:              orderBookLevels(resp.Asks),
		LastUpdated:       resp.Timestamp.Time(),
		LastUpdateID:      int64(resp.ChangeID), //nolint:gosec // Deribit's change IDs fit int64
		ValidateOrderbook: e.ValidateOrderbook,
	}
	if err := book.Process(); err != nil {
		return book, err
	}
	return orderbook.Get(e.Name, p, a)
}

// orderBookLevels converts book levels, which Deribit sends best first, leaving out the levels without an amount some
// spot books hold
func orderBookLevels(levels []OrderBookLevel) orderbook.Levels {
	converted := make(orderbook.Levels, 0, len(levels))
	for i := range levels {
		if levels[i].Amount > 0 {
			converted = append(converted, orderbook.Level{Price: levels[i].Price, Amount: levels[i].Amount})
		}
	}
	return converted
}

// UpdateAccountBalances retrieves the account's balance in every currency it holds. Deribit's balances back every kind
// of instrument, so they are saved under spot whichever asset asks, as user.portfolio notifications update them, and
// the account store holds and totals them once; the sub-account returned carries the asset asked for. A currency's
// balance a notification saved while the balances were requested is kept over the reply's, as the reply may be the
// older, and a reply is not saved once an update requested after it has saved its own, or tried to, the balances saved
// being returned instead. Updates are ordered by when they were requested, not sent, so an update whose request is sent
// again, after a 10040 or 429 answer or a timed-out response, once an update requested later has saved is not saved
// either, though its reply is the newer, and the older balances stay until the next notification or update. The total
// is the cash balance and the free amount what can be withdrawn, which leaves out the margin held, positive session
// profit and reserved balances
func (e *Exchange) UpdateAccountBalances(ctx context.Context, a asset.Item) (accounts.SubAccounts, error) {
	if !e.SupportsAsset(a) {
		return nil, fmt.Errorf("%w: %s", asset.ErrNotSupported, a)
	}
	creds, err := e.GetCredentials(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", request.ErrAuthRequestFailed, err)
	}
	// The balances are saved under the credentials they were requested with, even if others replace them meanwhile
	ctx = withClient(ctx, creds)
	e.walletMu.Lock()
	e.walletSequence++
	requested := e.walletSequence
	e.walletMu.Unlock()
	resp, err := e.getAccountSummaries(ctx, &GetAccountSummariesRequest{}, e.websocketForAccount(creds))
	if err != nil {
		return nil, err
	}
	wallet := accounts.NewSubAccount(asset.Spot, "")
	for i := range resp.Summaries {
		summary := &resp.Summaries[i]
		wallet.Balances.Set(summary.Currency, accounts.Balance{
			Total: summary.Balance,
			Hold:  max(summary.Balance-summary.AvailableWithdrawalFunds, 0),
			Free:  summary.AvailableWithdrawalFunds,
		})
	}
	e.walletMu.Lock()
	defer e.walletMu.Unlock()
	if e.walletUpdated[*creds] > requested {
		return e.savedWallet(creds, a)
	}
	if err := e.keepNotifiedBalances(creds, requested, wallet); err != nil {
		return nil, err
	}
	// Copied before the save, which passes wallet itself to the account store's subscribers
	subAccount := *wallet
	subAccount.AssetType = a
	err = e.Accounts.Save(ctx, accounts.SubAccounts{wallet}, true)
	// Recorded whether or not the save errored, as a save can change some balances before it fails
	if e.walletUpdated == nil {
		e.walletUpdated = make(map[accounts.Credentials]uint64)
	}
	e.walletUpdated[*creds] = requested
	return accounts.SubAccounts{&subAccount}, err
}

// keepNotifiedBalances sets the balances user.portfolio notifications saved for credentials after an update numbered
// requested was requested over the wallet its reply returned, as they may be the newer; walletMu must be held
func (e *Exchange) keepNotifiedBalances(creds *accounts.Credentials, requested uint64, wallet *accounts.SubAccount) error {
	for item, notified := range e.walletNotified[*creds] {
		if notified < requested {
			continue
		}
		c := item.Currency()
		balance, err := e.Accounts.GetBalance("", creds, asset.Spot, c)
		if err != nil {
			return err
		}
		wallet.Balances.Set(c, balance)
	}
	return nil
}

// recordWalletNotification numbers a user.portfolio notification saved for credentials' balance in a currency;
// walletMu must be held
func (e *Exchange) recordWalletNotification(creds *accounts.Credentials, c currency.Code) {
	e.walletSequence++
	if e.walletNotified == nil {
		e.walletNotified = make(map[accounts.Credentials]map[*currency.Item]uint64)
	}
	if e.walletNotified[*creds] == nil {
		e.walletNotified[*creds] = make(map[*currency.Item]uint64)
	}
	e.walletNotified[*creds][c.Item] = e.walletSequence
}

// savedWallet returns the main account's balances saved under spot for credentials, labelled with an asset
func (e *Exchange) savedWallet(creds *accounts.Credentials, a asset.Item) (accounts.SubAccounts, error) {
	subAccounts, err := e.Accounts.SubAccounts(creds, asset.Spot)
	if err != nil {
		return nil, err
	}
	for _, s := range subAccounts {
		if s.ID == "" {
			s.AssetType = a
			return accounts.SubAccounts{s}, nil
		}
	}
	return nil, fmt.Errorf("%w: main account", accounts.ErrNoSubAccounts)
}

// GetCachedSubAccounts returns the saved sub-accounts of an asset, or of every asset for asset.All. Deribit's balances
// back every kind of instrument and are saved under spot alone, so each supported asset returns them, labelled with
// that asset
func (e *Exchange) GetCachedSubAccounts(ctx context.Context, a asset.Item) (accounts.SubAccounts, error) {
	if a == asset.All {
		return e.Base.GetCachedSubAccounts(ctx, a)
	}
	if !e.SupportsAsset(a) {
		return nil, fmt.Errorf("%w: %s", asset.ErrNotSupported, a)
	}
	subAccounts, err := e.Base.GetCachedSubAccounts(ctx, asset.Spot)
	if err != nil {
		return nil, err
	}
	for _, s := range subAccounts {
		s.AssetType = a
	}
	return subAccounts, nil
}

// GetCachedCurrencyBalances returns the saved balances of an asset, or of every asset for asset.All, by currency.
// Deribit's balances back every kind of instrument and are saved under spot alone, so each supported asset returns them
func (e *Exchange) GetCachedCurrencyBalances(ctx context.Context, a asset.Item) (accounts.CurrencyBalances, error) {
	if a != asset.All {
		if !e.SupportsAsset(a) {
			return nil, fmt.Errorf("%w: %s", asset.ErrNotSupported, a)
		}
		a = asset.Spot
	}
	return e.Base.GetCachedCurrencyBalances(ctx, a)
}

// GetAccountFundingHistory returns the latest page of deposits and withdrawals in each currency available to the
// account
func (e *Exchange) GetAccountFundingHistory(ctx context.Context) ([]exchange.FundingHistory, error) {
	ctx, overWebsocket, err := e.privateCall(ctx)
	if err != nil {
		return nil, err
	}
	currencies, err := e.getAccountCurrencies(ctx, overWebsocket)
	if err != nil {
		return nil, err
	}
	var resp []exchange.FundingHistory
	for i := range currencies {
		deposits, err := e.getDeposits(ctx, &WalletHistoryRequest{Currency: currencies[i].Currency, Count: maximumWalletHistoryCount}, overWebsocket)
		if err != nil {
			return nil, err
		}
		for j := range deposits.Deposits {
			received := &deposits.Deposits[j]
			resp = append(resp, exchange.FundingHistory{
				ExchangeName:      e.Name,
				Status:            received.State,
				TransferID:        received.TransactionID,
				Timestamp:         received.ReceivedTimestamp.Time(),
				Currency:          received.Currency.String(),
				Amount:            received.Amount,
				TransferType:      "deposit",
				CryptoToAddress:   received.Address,
				CryptoFromAddress: received.SourceAddress,
				CryptoTxID:        received.TransactionID,
			})
		}
		withdrawals, err := e.getWithdrawals(ctx, &WalletHistoryRequest{Currency: currencies[i].Currency, Count: maximumWalletHistoryCount}, overWebsocket)
		if err != nil {
			return nil, err
		}
		for j := range withdrawals.Withdrawals {
			withdrawal := &withdrawals.Withdrawals[j]
			resp = append(resp, exchange.FundingHistory{
				ExchangeName:    e.Name,
				Status:          withdrawal.State,
				TransferID:      string(withdrawal.ID),
				Timestamp:       withdrawal.CreatedTimestamp.Time(),
				Currency:        withdrawal.Currency.String(),
				Amount:          withdrawal.Amount,
				Fee:             withdrawal.Fee,
				TransferType:    "withdrawal",
				CryptoToAddress: withdrawal.Address,
				CryptoTxID:      withdrawal.TransactionID,
				CryptoChain:     withdrawal.Network,
			})
		}
	}
	return resp, nil
}

// GetWithdrawalsHistory returns the latest page of a currency's withdrawals, or of each currency available to the
// account when the currency is empty
func (e *Exchange) GetWithdrawalsHistory(ctx context.Context, c currency.Code, _ asset.Item) ([]exchange.WithdrawalHistory, error) {
	ctx, overWebsocket, err := e.privateCall(ctx)
	if err != nil {
		return nil, err
	}
	currencies := []currency.Code{c}
	if c.IsEmpty() {
		available, err := e.getAccountCurrencies(ctx, overWebsocket)
		if err != nil {
			return nil, err
		}
		currencies = make([]currency.Code, len(available))
		for i := range available {
			currencies[i] = available[i].Currency
		}
	}
	var resp []exchange.WithdrawalHistory
	for _, ccy := range currencies {
		withdrawals, err := e.getWithdrawals(ctx, &WalletHistoryRequest{Currency: ccy, Count: maximumWalletHistoryCount}, overWebsocket)
		if err != nil {
			return nil, err
		}
		for i := range withdrawals.Withdrawals {
			withdrawal := &withdrawals.Withdrawals[i]
			resp = append(resp, exchange.WithdrawalHistory{
				Status:          withdrawal.State,
				TransferID:      string(withdrawal.ID),
				Timestamp:       withdrawal.UpdatedTimestamp.Time(),
				Currency:        withdrawal.Currency.String(),
				Amount:          withdrawal.Amount,
				Fee:             withdrawal.Fee,
				TransferType:    "withdrawal",
				CryptoToAddress: withdrawal.Address,
				CryptoTxID:      withdrawal.TransactionID,
				CryptoChain:     withdrawal.Network,
			})
		}
	}
	return resp, nil
}

// GetRecentTrades returns a pair's latest trades; Deribit serves no trade tape for spot routed to Coinbase Exchange
func (e *Exchange) GetRecentTrades(ctx context.Context, p currency.Pair, a asset.Item) ([]trade.Data, error) {
	name, err := e.pairInstrument(p, a)
	if err != nil {
		return nil, err
	}
	resp, err := e.getLastTradesByInstrument(ctx, &LastTradesByInstrumentRequest{InstrumentName: name, Count: tradesPageSize}, e.websocketForWrapper(false))
	if err != nil {
		return nil, err
	}
	trades := make([]trade.Data, 0, len(resp.Trades))
	for i := range resp.Trades {
		converted, err := e.tradeData(&resp.Trades[i], p, a)
		if err != nil {
			return nil, err
		}
		trades = append(trades, *converted)
	}
	return trades, nil
}

// GetHistoricTrades returns a pair's trades within a time range, paging forward a page of trades at a time
func (e *Exchange) GetHistoricTrades(ctx context.Context, p currency.Pair, a asset.Item, start, end time.Time) ([]trade.Data, error) {
	if err := common.StartEndTimeCheck(start, end); err != nil {
		return nil, err
	}
	name, err := e.pairInstrument(p, a)
	if err != nil {
		return nil, err
	}
	overWebsocket := e.websocketForWrapper(false)
	var trades []trade.Data
	seen := make(common.Seen[string])
	for {
		resp, err := e.getLastTradesByInstrumentAndTime(ctx, &LastTradesByInstrumentAndTimeRequest{
			InstrumentName: name,
			StartTime:      start,
			EndTime:        end,
			Count:          tradesPageSize,
			Sorting:        "asc",
		}, overWebsocket)
		if err != nil {
			return nil, err
		}
		for i := range resp.Trades {
			// Each page starts at the last page's final timestamp, which repeats the trades sharing it
			if seen.CheckAndRecord(resp.Trades[i].TradeID) {
				continue
			}
			converted, err := e.tradeData(&resp.Trades[i], p, a)
			if err != nil {
				return nil, err
			}
			trades = append(trades, *converted)
		}
		if !resp.HasMore || len(resp.Trades) == 0 {
			return trades, nil
		}
		last := resp.Trades[len(resp.Trades)-1].Timestamp.Time()
		if !last.After(start) {
			return nil, fmt.Errorf("%w: %s at %s", errTradePagingStalled, name, last)
		}
		start = last
	}
}

// tradeData converts a public trade
func (e *Exchange) tradeData(t *PublicTrade, p currency.Pair, a asset.Item) (*trade.Data, error) {
	side, err := order.StringToOrderSide(t.Direction)
	if err != nil {
		return nil, err
	}
	return &trade.Data{
		TID:          t.TradeID,
		Exchange:     e.Name,
		CurrencyPair: p,
		AssetType:    a,
		Side:         side,
		Price:        t.Price,
		Amount:       t.Amount,
		Timestamp:    t.Timestamp.Time(),
	}, nil
}

// GetHistoricCandles returns a pair's candles within a time range
func (e *Exchange) GetHistoricCandles(ctx context.Context, p currency.Pair, a asset.Item, interval kline.Interval, start, end time.Time) (*kline.Item, error) {
	req, err := e.GetKlineRequest(p, a, interval, start, end, false)
	if err != nil {
		return nil, err
	}
	candles, err := e.chartCandles(ctx, req.RequestFormatted, a, req.ExchangeInterval, req.Start, req.End)
	if err != nil {
		return nil, err
	}
	return req.ProcessResponse(candles)
}

// GetHistoricCandlesExtended returns a pair's candles within a time range, a request per range Deribit serves at once
func (e *Exchange) GetHistoricCandlesExtended(ctx context.Context, p currency.Pair, a asset.Item, interval kline.Interval, start, end time.Time) (*kline.Item, error) {
	req, err := e.GetKlineExtendedRequest(p, a, interval, start, end)
	if err != nil {
		return nil, err
	}
	candles := make([]kline.Candle, 0, req.Size())
	for i := range req.RangeHolder.Ranges {
		ranged, err := e.chartCandles(ctx, req.RequestFormatted, a, req.ExchangeInterval, req.RangeHolder.Ranges[i].Start.Time, req.RangeHolder.Ranges[i].End.Time)
		if err != nil {
			return nil, err
		}
		candles = append(candles, ranged...)
	}
	return req.ProcessResponse(candles)
}

// chartCandles returns a pair's chart candles within a time range, with their volume in the quote currency
func (e *Exchange) chartCandles(ctx context.Context, p currency.Pair, a asset.Item, interval kline.Interval, start, end time.Time) ([]kline.Candle, error) {
	resp, err := e.getTradingViewChartData(ctx, &TradingViewChartDataRequest{
		InstrumentName: formatPairString(a, p),
		StartTime:      start,
		EndTime:        end,
		Resolution:     interval,
	}, e.websocketForWrapper(false))
	if err != nil {
		return nil, err
	}
	length := len(resp.Ticks)
	if len(resp.Open) != length || len(resp.High) != length || len(resp.Low) != length || len(resp.Close) != length || len(resp.Volume) != length || len(resp.Cost) != length {
		return nil, fmt.Errorf("%w: %d ticks, %d opens, %d highs, %d lows, %d closes, %d volumes and %d costs", errCandleFieldsMismatch, length, len(resp.Open), len(resp.High), len(resp.Low), len(resp.Close), len(resp.Volume), len(resp.Cost))
	}
	candles := make([]kline.Candle, length)
	for i := range resp.Ticks {
		candles[i] = kline.Candle{
			Time:        resp.Ticks[i].Time().UTC(),
			Open:        resp.Open[i],
			High:        resp.High[i],
			Low:         resp.Low[i],
			Close:       resp.Close[i],
			Volume:      resp.Volume[i],
			QuoteVolume: resp.Cost[i],
		}
	}
	return candles, nil
}

// GetServerTime returns Deribit's current time
func (e *Exchange) GetServerTime(ctx context.Context, _ asset.Item) (time.Time, error) {
	return e.getTime(ctx, e.websocketForWrapper(false))
}

// SubmitOrder places an order; a post only order is rejected rather than repriced when it would take liquidity, which
// Coinbase-routed spot requires. An order placed filled or closed is reported as new, as the response carries no
// executed amount, so the order manager keeps it active rather than storing it finished with nothing executed. An order
// whose pair names another asset's instrument is refused, as Deribit would place it on that instrument
func (e *Exchange) SubmitOrder(ctx context.Context, s *order.Submit) (*order.SubmitResponse, error) {
	if err := s.Validate(e.GetTradingRequirements()); err != nil {
		return nil, err
	}
	name, err := e.pairInstrument(s.Pair, s.AssetType)
	if err != nil {
		return nil, err
	}
	instrumentAsset, err := getAssetFromInstrument(name)
	if err != nil {
		return nil, err
	}
	if instrumentAsset != s.AssetType {
		return nil, fmt.Errorf("%w: %s is a %s instrument, not %s", errAssetMismatch, name, instrumentAsset, s.AssetType)
	}
	req, err := submitOrderRequest(s)
	if err != nil {
		return nil, err
	}
	req.InstrumentName = name
	var method string
	switch {
	case s.Side.IsLong():
		method = "private/buy"
	case s.Side.IsShort():
		method = "private/sell"
	default:
		return nil, fmt.Errorf("%w: an order cannot both buy and sell", order.ErrSideIsInvalid)
	}
	ctx, overWebsocket, err := e.privateCall(ctx)
	if err != nil {
		return nil, err
	}
	placed, err := e.placeOrder(ctx, method, req, overWebsocket)
	if err != nil {
		return nil, err
	}
	detail, err := e.orderDetail(&placed.Order)
	if err != nil {
		return nil, err
	}
	resp, err := s.DeriveSubmitResponse(placed.Order.OrderID)
	if err != nil {
		return nil, err
	}
	resp.Status = placementStatus(detail.Status)
	resp.Price = detail.Price
	resp.Amount = detail.Amount
	// Deribit documents an order's trigger price only for futures trigger orders, so a spot order's reply may leave it out
	resp.TriggerPrice = cmp.Or(detail.TriggerPrice, req.TriggerPrice)
	resp.AverageExecutedPrice = detail.AverageExecutedPrice
	resp.RemainingAmount = detail.RemainingAmount
	resp.Date = detail.Date
	resp.LastUpdated = detail.LastUpdated
	resp.Trades = make([]order.TradeHistory, len(placed.Trades))
	for i := range placed.Trades {
		if resp.Trades[i], err = tradeHistory(e.Name, &placed.Trades[i]); err != nil {
			return nil, err
		}
		resp.Fee += placed.Trades[i].Fee
		resp.FeeAsset = placed.Trades[i].FeeCurrency
	}
	return resp, nil
}

// placementStatus returns the status SubmitOrder reports for a placed order's status: new for an order filled or closed
// at placement, and the status itself otherwise, a rejection included
func placementStatus(s order.Status) order.Status {
	if s.IsInactive() && s != order.Rejected {
		return order.New
	}
	return s
}

// submitOrderRequest returns the order request placing an order, but its instrument. Deribit sizes an order by
// amount, margins it under the account's margin model and attaches a take profit or stop loss only as a linked
// order, so an order asking for a quote amount, a nonzero leverage other than one, a margin type other than cash for
// spot, or a take profit or stop loss attached through RiskManagementModes is refused rather than placed without it. A
// slippage tolerance or an end time, which Deribit's orders have no setting for, is refused too, as is a trigger price on
// a limit or market order
func submitOrderRequest(s *order.Submit) (*OrderRequest, error) {
	if s.QuoteAmount != 0 {
		return nil, fmt.Errorf("%w: %v", errQuoteAmountUnsupported, s.QuoteAmount)
	}
	// A leverage of one, which the wrapper standards submit, asks for none
	if s.Leverage != 0 && s.Leverage != 1 {
		return nil, fmt.Errorf("%w: %v", order.ErrSubmitLeverageNotSupported, s.Leverage)
	}
	if err := validateMarginType(s.AssetType, s.MarginType); err != nil {
		return nil, err
	}
	if s.RiskManagementModes != (order.RiskManagementModes{}) {
		return nil, fmt.Errorf("%w: a take profit or stop loss placed with an order", common.ErrNotYetImplemented)
	}
	if s.SlippageTolerance != 0 {
		return nil, fmt.Errorf("%w: %v", errSlippageUnsupported, s.SlippageTolerance)
	}
	if !s.EndTime.IsZero() {
		return nil, fmt.Errorf("%w: %s", errEndTimeUnsupported, s.EndTime)
	}
	if s.TriggerPrice != 0 && (s.Type == order.Limit || s.Type == order.Market) {
		return nil, fmt.Errorf("%w: %v", errTriggerUnsupported, s.TriggerPrice)
	}
	orderType, err := orderTypeParam(s.Type)
	if err != nil {
		return nil, err
	}
	timeInForce, err := timeInForceParam(s.TimeInForce)
	if err != nil {
		return nil, err
	}
	postOnly := s.TimeInForce.Is(order.PostOnly)
	req := &OrderRequest{
		Amount:         s.Amount,
		Type:           orderType,
		Label:          s.ClientOrderID,
		TimeInForce:    timeInForce,
		PostOnly:       postOnly,
		RejectPostOnly: postOnly,
		ReduceOnly:     s.ReduceOnly,
	}
	switch s.Type {
	case order.Limit, order.StopLimit, order.TakeProfit, order.TakeProfitLimit:
		req.Price = s.Price
	}
	switch s.Type {
	case order.StopLimit, order.StopMarket, order.TakeProfit, order.TakeProfitLimit, order.TakeProfitMarket, order.TrailingStop:
		if req.Trigger, err = triggerParam(s.TriggerPriceType); err != nil {
			return nil, err
		}
		req.TriggerPrice = s.TriggerPrice
	}
	if s.Type == order.TrailingStop {
		if s.TrackingMode != order.Distance || s.TrackingValue <= 0 {
			return nil, errTrailingStopDistance
		}
		req.TriggerOffset = s.TrackingValue
	}
	return req, nil
}

// validateMarginType refuses a margin type an asset's orders cannot have: Deribit margins them under the account's margin
// model, so only cash can be named, and only for spot
func validateMarginType(a asset.Item, m margin.Type) error {
	if m != margin.Unset && (m != margin.NoMargin || a != asset.Spot) {
		return fmt.Errorf("%w: %s for a %s order", margin.ErrMarginTypeUnsupported, m, a)
	}
	return nil
}

// orderTypeParam returns the order type an order is placed as; a take profit naming neither a limit nor a market order is
// placed as a limit order
func orderTypeParam(t order.Type) (string, error) {
	switch t {
	case order.Limit:
		return OrderTypeLimit, nil
	case order.Market:
		return OrderTypeMarket, nil
	case order.StopLimit:
		return OrderTypeStopLimit, nil
	case order.StopMarket:
		return OrderTypeStopMarket, nil
	case order.TakeProfit, order.TakeProfitLimit:
		return OrderTypeTakeLimit, nil
	case order.TakeProfitMarket:
		return OrderTypeTakeMarket, nil
	case order.TrailingStop:
		return OrderTypeTrailingStop, nil
	default:
		return "", fmt.Errorf("%w: %s", order.ErrUnsupportedOrderType, t)
	}
}

// timeInForceParam returns the time in force an order is placed with, which is good till cancelled when unset; post
// only is a separate param
func timeInForceParam(tif order.TimeInForce) (string, error) {
	switch tif &^ order.PostOnly {
	case order.UnknownTIF:
		return "", nil
	case order.GoodTillCancel:
		return "good_til_cancelled", nil
	case order.GoodTillDay:
		return "good_til_day", nil
	case order.FillOrKill:
		return "fill_or_kill", nil
	case order.ImmediateOrCancel:
		return "immediate_or_cancel", nil
	default:
		return "", fmt.Errorf("%w: %s", order.ErrUnsupportedTimeInForce, tif)
	}
}

// triggerParam returns the price a trigger order triggers on; the zero price type is the last price, the only one
// Deribit allows for every instrument
func triggerParam(priceType order.PriceType) (string, error) {
	switch priceType {
	case order.LastPrice:
		return "last_price", nil
	case order.IndexPrice:
		return "index_price", nil
	case order.MarkPrice:
		return "mark_price", nil
	default:
		return "", fmt.Errorf("%w: %s", order.ErrUnknownPriceType, priceType)
	}
}

// tradeHistory converts one of the account's trades to an order's trade, typed as its order was placed when Deribit
// holds that order as a limit order
func tradeHistory(exchangeName string, t *UserTradeResponse) (order.TradeHistory, error) {
	side, err := order.StringToOrderSide(t.Direction)
	if err != nil {
		return order.TradeHistory{}, err
	}
	orderType, err := parseOrderType(cmp.Or(t.OriginalOrderType, t.OrderType))
	if err != nil {
		return order.TradeHistory{}, err
	}
	return order.TradeHistory{
		Price:     t.Price,
		Amount:    t.Amount,
		Fee:       t.Fee,
		Exchange:  exchangeName,
		TID:       t.TradeID,
		Type:      orderType,
		Side:      side,
		Timestamp: t.Timestamp.Time(),
		IsMaker:   t.Liquidity == "M",
		FeeAsset:  t.FeeCurrency.String(),
	}, nil
}

// ModifyOrder edits an open order, identified by its ID or by its label in the pair; an amount left unset keeps the
// order's amount, as Deribit requires an amount or a contract count with every edit, and a time in force without post
// only keeps the order's post-only setting. A take profit or stop loss attached through RiskManagementModes is
// refused, as Deribit attaches neither with an edit, and so are a slippage tolerance and an index or mark price trigger,
// which no edit takes. The edit leaves out the order's reduce-only setting, which Deribit documents as false by default,
// and an advanced option order's type, which it documents as needed again, so edit such an order with EditOrder, which
// takes both. An edit that leaves the order filled or closed reports no status, as the response carries no executed
// amount, so the order manager keeps the order active rather than storing it finished with nothing executed. An edit
// Deribit answers with the order cancelled, as it can when a post only one would take liquidity, returns an error; use
// GetOrderInfo for what the order had filled
func (e *Exchange) ModifyOrder(ctx context.Context, m *order.Modify) (*order.ModifyResponse, error) {
	if err := m.Validate(); err != nil {
		return nil, err
	}
	if m.RiskManagementModes != (order.RiskManagementModes{}) {
		return nil, fmt.Errorf("%w: a take profit or stop loss edited with an order", common.ErrFunctionNotSupported)
	}
	if m.SlippageTolerance != 0 {
		return nil, fmt.Errorf("%w: %v", errSlippageUnsupported, m.SlippageTolerance)
	}
	if m.TriggerPriceType != order.LastPrice {
		return nil, fmt.Errorf("%w: a trigger price type edited with an order, %s", common.ErrFunctionNotSupported, m.TriggerPriceType)
	}
	ctx, overWebsocket, err := e.privateCall(ctx)
	if err != nil {
		return nil, err
	}
	var postOnly *bool
	if m.TimeInForce.Is(order.PostOnly) {
		postOnly = new(true)
	}
	orderID, amount := m.OrderID, m.Amount
	var name string
	if orderID == "" {
		if name, err = e.pairInstrument(m.Pair, m.AssetType); err != nil {
			return nil, err
		}
		if amount == 0 {
			labelCurrency := m.Pair.Base
			if m.AssetType != asset.Spot {
				labelCurrency = settlementCurrency(name)
			}
			existing, err := e.getOrdersByLabel(ctx, "private/get_open_orders_by_label", &OrdersByLabelRequest{Currency: labelCurrency, Label: m.ClientOrderID}, overWebsocket)
			if err != nil {
				return nil, err
			}
			existing = slices.DeleteFunc(existing, func(o OrderResponse) bool { return o.InstrumentName != name })
			if len(existing) != 1 {
				return nil, fmt.Errorf("%w: %d orders labelled %q in %s", errOrderLabelNotUnique, len(existing), m.ClientOrderID, name)
			}
			// The order found is edited by its ID, as another order can take the label before the edit arrives
			orderID, amount = existing[0].OrderID, existing[0].Amount
		}
	} else if amount == 0 {
		existing, err := e.getOrderState(ctx, orderID, overWebsocket)
		if err != nil {
			return nil, err
		}
		amount = existing.Amount
	}
	var edited *OrderWithTradesResponse
	if orderID != "" {
		edited, err = e.editOrder(ctx, &EditOrderRequest{
			OrderID:        orderID,
			Amount:         amount,
			Price:          m.Price,
			PostOnly:       postOnly,
			RejectPostOnly: postOnly != nil,
			TriggerPrice:   m.TriggerPrice,
		}, overWebsocket)
	} else {
		edited, err = e.editOrderByLabel(ctx, &EditOrderByLabelRequest{
			Label:          m.ClientOrderID,
			InstrumentName: name,
			Amount:         amount,
			Price:          m.Price,
			PostOnly:       postOnly,
			RejectPostOnly: postOnly != nil,
			TriggerPrice:   m.TriggerPrice,
		}, overWebsocket)
	}
	if err != nil {
		return nil, err
	}
	// Deribit can cancel an order over its edit, such as a post only one that would take liquidity or one that would match
	// another of the account's own orders, and reports that in the order rather than as an error
	if edited.Order.OrderState == "cancelled" {
		return nil, fmt.Errorf("%w: order %s, %s", errEditCancelledOrder, edited.Order.OrderID, cmp.Or(edited.Order.CancelReason, "no reason given"))
	}
	detail, err := e.orderDetailForPair(&edited.Order, m.Pair, m.AssetType)
	if err != nil {
		return nil, err
	}
	resp, err := m.DeriveModifyResponse()
	if err != nil {
		return nil, err
	}
	resp.Exchange = e.Name
	resp.OrderID = detail.OrderID
	resp.Pair = detail.Pair
	resp.AssetType = detail.AssetType
	resp.ClientOrderID = detail.ClientOrderID
	resp.Type = detail.Type
	resp.Side = detail.Side
	if !detail.Status.IsInactive() {
		resp.Status = detail.Status
	}
	resp.TimeInForce = detail.TimeInForce
	resp.Price = detail.Price
	resp.Amount = detail.Amount
	// The reply may leave the trigger price out, as SubmitOrder's may
	resp.TriggerPrice = cmp.Or(detail.TriggerPrice, m.TriggerPrice)
	resp.RemainingAmount = detail.RemainingAmount
	resp.Date = detail.Date
	resp.LastUpdated = detail.LastUpdated
	return resp, nil
}

// CancelOrder cancels an order by its ID
func (e *Exchange) CancelOrder(ctx context.Context, o *order.Cancel) error {
	if err := o.Validate(o.StandardCancel()); err != nil {
		return err
	}
	ctx, overWebsocket, err := e.privateCall(ctx)
	if err != nil {
		return err
	}
	_, err = e.cancelOrderByID(ctx, o.OrderID, overWebsocket)
	return err
}

// CancelBatchOrders is not supported, as Deribit cancels no list of order IDs; CancelOrder cancels each order
func (e *Exchange) CancelBatchOrders(_ context.Context, _ []order.Cancel) (*order.CancelBatchResponse, error) {
	return nil, common.ErrFunctionNotSupported
}

// CancelAllOrders cancels the orders of a type in a pair and in the combos that affect its position, or in every pair of
// the asset when the pair is empty. Deribit cancels them whatever their side or time in force, so a cancellation of one
// side's or one time in force's orders is refused, as is one of a margin type the asset's orders cannot have. Deribit can
// cancel some of the orders and fail to cancel others, so the cancelled orders are returned beside the error
func (e *Exchange) CancelAllOrders(ctx context.Context, c *order.Cancel) (order.CancelAllResponse, error) {
	var resp order.CancelAllResponse
	if err := c.Validate(); err != nil {
		return resp, err
	}
	if c.Side != order.UnknownSide && c.Side != order.AnySide {
		return resp, fmt.Errorf("%w: cancelling the orders of one side, %s", common.ErrFunctionNotSupported, c.Side)
	}
	if c.TimeInForce != order.UnknownTIF {
		return resp, fmt.Errorf("%w: cancelling the orders of one time in force, %s", common.ErrFunctionNotSupported, c.TimeInForce)
	}
	if err := validateMarginType(c.AssetType, c.MarginType); err != nil {
		return resp, err
	}
	orderType, err := cancelOrderTypeParam(c.Type)
	if err != nil {
		return resp, err
	}
	ctx, overWebsocket, err := e.privateCall(ctx)
	if err != nil {
		return resp, err
	}
	var cancelled *CancelAllResponse
	if c.Pair.IsEmpty() {
		kind, err := e.assetKind(c.AssetType)
		if err != nil {
			return resp, err
		}
		cancelled, err = e.cancelAllByKindOrType(ctx, &CancelAllByKindOrTypeRequest{Currencies: []currency.Code{anyCurrency}, Kind: kind, Type: orderType, Detailed: true}, overWebsocket)
		if err != nil {
			return resp, err
		}
	} else {
		name, err := e.pairInstrument(c.Pair, c.AssetType)
		if err != nil {
			return resp, err
		}
		cancelled, err = e.cancelAllByInstrument(ctx, &CancelAllByInstrumentRequest{InstrumentName: name, Type: orderType, Detailed: true, IncludeCombos: true}, overWebsocket)
		if err != nil {
			return resp, err
		}
	}
	var errs error
	for i := range cancelled.ExecutionReports {
		report := &cancelled.ExecutionReports[i]
		if report.Error != nil {
			errs = common.AppendError(errs, fmt.Errorf("error cancelling %s %s orders: %w", cmp.Or(report.InstrumentName, report.Currency), report.Type, report.Error))
		}
		for j := range report.Result {
			resp.Add(report.Result[j].OrderID, report.Result[j].OrderState)
		}
	}
	return resp, errs
}

// cancelOrderTypeParam returns the order type a cancel all request cancels; market orders never rest, and Deribit
// cancels stop and take profit orders only as whole groups, so order.Stop selects every stop order, and a stop limit,
// stop market or take profit type cannot be cancelled apart from the rest of its group
func cancelOrderTypeParam(t order.Type) (string, error) {
	switch t {
	case order.AnyType, order.UnknownType:
		return "all", nil
	case order.Limit:
		return OrderTypeLimit, nil
	case order.Stop:
		return "stop", nil
	case order.TrailingStop:
		return OrderTypeTrailingStop, nil
	default:
		return "", fmt.Errorf("%w: %s", order.ErrUnsupportedOrderType, t)
	}
}

// GetOrderInfo returns an order by its ID. Deribit finds an order by its ID only until 30 minutes after it closes, so
// when it no longer finds one and a pair is given, the order is looked for in the latest page of the pair's historical
// orders; Deribit's error is returned when it is not there, together with any error looking for it
func (e *Exchange) GetOrderInfo(ctx context.Context, orderID string, pair currency.Pair, a asset.Item) (*order.Detail, error) {
	ctx, overWebsocket, err := e.privateCall(ctx)
	if err != nil {
		return nil, err
	}
	resp, err := e.getOrderState(ctx, orderID, overWebsocket)
	if err == nil {
		if resp.Quote {
			// Deribit reports a quote's remaining amount as its order state's amount
			resp.Amount += resp.FilledAmount
		}
		return e.orderDetailForPair(resp, pair, a)
	}
	var apiErr *APIError
	if pair.IsEmpty() || !errors.As(err, &apiErr) || apiErr.Code != errorCodeOrderNotFound {
		return nil, err
	}
	name, nameErr := e.pairInstrument(pair, a)
	if nameErr != nil {
		return nil, common.AppendError(err, nameErr)
	}
	history, historyErr := e.getOrderHistoryByInstrument(ctx, &OrderHistoryByInstrumentRequest{
		InstrumentName:  name,
		Count:           maximumTradingCount,
		IncludeOld:      true,
		IncludeUnfilled: true,
		Historical:      true,
	}, overWebsocket)
	if historyErr != nil {
		return nil, common.AppendError(err, historyErr)
	}
	for i := range history.Orders {
		if history.Orders[i].OrderID == orderID {
			return e.orderDetailForPair(&history.Orders[i], pair, a)
		}
	}
	return nil, err
}

// GetDepositAddress returns a currency's current deposit address, on a network for a Coinbase wallet type account. An
// address Deribit reports on a network other than the one requested is refused, so it is never filed under that network
func (e *Exchange) GetDepositAddress(ctx context.Context, c currency.Code, _, chain string) (*deposit.Address, error) {
	ctx, overWebsocket, err := e.privateCall(ctx)
	if err != nil {
		return nil, err
	}
	resp, err := e.getCurrentDepositAddress(ctx, &GetCurrentDepositAddressRequest{Currency: c, Network: chain}, overWebsocket)
	if err != nil {
		return nil, err
	}
	if chain != "" && resp.Network != chain {
		return nil, fmt.Errorf("%w: %s address on %q, not %q", errDepositAddressNetwork, c, resp.Network, chain)
	}
	return &deposit.Address{
		Address: resp.Address,
		Tag:     resp.Tag,
		Chain:   resp.Network,
	}, nil
}

// GetAvailableTransferChains returns the networks a currency is deposited and withdrawn on, by the resource names
// GetDepositAddress and withdrawals take as their chain for a Coinbase wallet type account; a currency without networks
// has none
func (e *Exchange) GetAvailableTransferChains(ctx context.Context, c currency.Code) ([]string, error) {
	detail, err := e.currencyDetail(ctx, c)
	if err != nil {
		return nil, err
	}
	chains := make([]string, len(detail.CoinbaseNetworks))
	for i := range detail.CoinbaseNetworks {
		chains[i] = detail.CoinbaseNetworks[i].ResourceName
	}
	return chains, nil
}

// WithdrawCryptocurrencyFunds withdraws to an address in the account's address book. When Deribit asks for a security
// key, as on an account with two-factor authentication, the request's one-time password confirms the withdrawal once,
// zero padded to six digits; a zero password means none was set, so a code of 000000 cannot be sent this way. Without
// one, Deribit's SecurityKeyChallengeError is returned, which the withdrawal must be confirmed through with Withdraw
// and WithSecurityKeyAuthorisation. The request's idempotency token, of 8 to 128 characters when set, is sent as the
// nonce that keeps a repeated request from withdrawing again, which Coinbase wallet type accounts ignore
func (e *Exchange) WithdrawCryptocurrencyFunds(ctx context.Context, r *withdraw.Request) (*withdraw.ExchangeResponse, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	arg := &WithdrawRequest{
		Currency: r.Currency,
		Amount:   r.Amount,
		Address:  r.Crypto.Address,
		Tag:      r.Crypto.AddressTag,
		Network:  r.Crypto.Chain,
		Nonce:    r.IdempotencyToken,
	}
	ctx, overWebsocket, err := e.privateCall(ctx)
	if err != nil {
		return nil, err
	}
	resp, err := e.withdraw(ctx, arg, overWebsocket)
	var challenge *SecurityKeyChallengeError
	if r.OneTimePassword != 0 && errors.As(err, &challenge) {
		resp, err = e.withdraw(WithSecurityKeyAuthorisation(ctx, challenge.Challenge, fmt.Sprintf("%06d", r.OneTimePassword)), arg, overWebsocket)
	}
	if err != nil {
		return nil, err
	}
	return &withdraw.ExchangeResponse{
		Name:   e.Name,
		ID:     string(resp.ID),
		Status: resp.State,
	}, nil
}

// WithdrawFiatFunds is not supported, as Deribit holds no fiat
func (e *Exchange) WithdrawFiatFunds(context.Context, *withdraw.Request) (*withdraw.ExchangeResponse, error) {
	return nil, common.ErrFunctionNotSupported
}

// WithdrawFiatFundsToInternationalBank is not supported, as Deribit holds no fiat
func (e *Exchange) WithdrawFiatFundsToInternationalBank(context.Context, *withdraw.Request) (*withdraw.ExchangeResponse, error) {
	return nil, common.ErrFunctionNotSupported
}

// GetActiveOrders returns the open orders of the requested pairs, or of every pair of the asset when none are
// requested
func (e *Exchange) GetActiveOrders(ctx context.Context, req *order.MultiOrderRequest) (order.FilteredOrders, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	kind, err := e.assetKind(req.AssetType)
	if err != nil {
		return nil, err
	}
	ctx, overWebsocket, err := e.privateCall(ctx)
	if err != nil {
		return nil, err
	}
	var open []OrderResponse
	if len(req.Pairs) == 0 {
		if open, err = e.getOpenOrders(ctx, &OpenOrdersRequest{Kind: kind}, overWebsocket); err != nil {
			return nil, err
		}
	}
	seen := make(common.Seen[string])
	for _, pair := range req.Pairs {
		name, err := e.pairInstrument(pair, req.AssetType)
		if err != nil {
			return nil, err
		}
		// Two pairs can name one instrument, whose orders are listed once
		if seen.CheckAndRecord(name) {
			continue
		}
		orders, err := e.getOpenOrdersByInstrument(ctx, &OpenOrdersByInstrumentRequest{InstrumentName: name}, overWebsocket)
		if err != nil {
			return nil, err
		}
		open = append(open, orders...)
	}
	return e.filteredOrders(req, open)
}

// GetOrderHistory returns the latest page of each requested pair's recent orders and the latest page of its historical
// orders, each order once, including those that never filled; Deribit keeps an order as a recent record for 30 minutes
// after it closes, and serves older orders only as historical records
func (e *Exchange) GetOrderHistory(ctx context.Context, req *order.MultiOrderRequest) (order.FilteredOrders, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	if len(req.Pairs) == 0 {
		return nil, currency.ErrCurrencyPairsEmpty
	}
	ctx, overWebsocket, err := e.privateCall(ctx)
	if err != nil {
		return nil, err
	}
	var history []OrderResponse
	seen := make(common.Seen[string])
	for _, pair := range req.Pairs {
		name, err := e.pairInstrument(pair, req.AssetType)
		if err != nil {
			return nil, err
		}
		for _, historical := range []bool{false, true} {
			resp, err := e.getOrderHistoryByInstrument(ctx, &OrderHistoryByInstrumentRequest{
				InstrumentName:  name,
				Count:           maximumTradingCount,
				IncludeOld:      true,
				IncludeUnfilled: true,
				Historical:      historical,
			}, overWebsocket)
			if err != nil {
				return nil, err
			}
			// An order closed in the last 30 minutes can be a recent and a historical record at once; the recent record,
			// requested first, is kept
			for i := range resp.Orders {
				if !seen.CheckAndRecord(resp.Orders[i].OrderID) {
					history = append(history, resp.Orders[i])
				}
			}
		}
	}
	return e.filteredOrders(req, history)
}

// filteredOrders converts orders and filters them as requested, returning each under the pair requested for its
// instrument
func (e *Exchange) filteredOrders(req *order.MultiOrderRequest, orders []OrderResponse) (order.FilteredOrders, error) {
	requested := make(map[string]currency.Pair, len(req.Pairs))
	for _, pair := range req.Pairs {
		name, err := e.pairInstrument(pair, req.AssetType)
		if err != nil {
			return nil, err
		}
		requested[name] = pair
	}
	details := make([]order.Detail, len(orders))
	for i := range orders {
		detail, err := e.orderDetailForPair(&orders[i], requested[orders[i].InstrumentName], req.AssetType)
		if err != nil {
			return nil, err
		}
		details[i] = *detail
	}
	// Deribit lists orders as buys and sells
	filter := *req
	switch {
	case req.Side.IsLong():
		filter.Side = order.Buy
	case req.Side.IsShort():
		filter.Side = order.Sell
	}
	return filter.Filter(e.Name, details), nil
}

// GetFeeByType returns an estimate of a fee: a trade's at its instrument's standard maker or taker commission, as
// tradeFee charges it, or the offline estimate without valid credentials, a withdrawal's the currency's withdrawal fee,
// and a deposit's nothing. It leaves out the fees of a combo's legs, as a combo's own commission is zero, and fee tier
// discounts
func (e *Exchange) GetFeeByType(ctx context.Context, feeBuilder *exchange.FeeBuilder) (float64, error) {
	if err := common.NilGuard(feeBuilder); err != nil {
		return 0, err
	}
	if !e.AreCredentialsValid(ctx) && // Todo check connection status
		feeBuilder.FeeType == exchange.CryptocurrencyTradeFee {
		feeBuilder.FeeType = exchange.OfflineTradeFee
	}
	var fee float64
	switch feeBuilder.FeeType {
	case exchange.CryptocurrencyTradeFee:
		var err error
		if fee, err = e.tradeFee(ctx, feeBuilder); err != nil {
			return 0, err
		}
	case exchange.CryptocurrencyWithdrawalFee:
		detail, err := e.currencyDetail(ctx, feeBuilder.Pair.Base)
		if err != nil {
			return 0, err
		}
		fee = detail.WithdrawalFee
	case exchange.OfflineTradeFee:
		price := feeBuilder.PurchasePrice
		if e.isInverseFuture(feeBuilder.Pair) {
			price = 1
		}
		fee = getOfflineTradeFee(price, feeBuilder.Amount)
	}
	if fee < 0 {
		fee = 0
	}
	return fee, nil
}

// tradeFee returns a trade's fee in the currency its instrument is priced in, at the instrument's maker or taker
// commission of what Deribit charges it on: the value traded for spot and linear futures, the USD amount of an inverse
// future, and the underlying of an option, whose fee is capped at a share of its price
func (e *Exchange) tradeFee(ctx context.Context, feeBuilder *exchange.FeeBuilder) (float64, error) {
	name, err := e.pairInstrumentWithoutAsset(feeBuilder.Pair)
	if err != nil {
		return 0, err
	}
	overWebsocket := e.websocketForWrapper(false)
	instrument, err := e.getInstrument(ctx, name, overWebsocket)
	if err != nil {
		return 0, err
	}
	commission := instrument.TakerCommission
	if feeBuilder.IsMaker {
		commission = instrument.MakerCommission
	}
	reversed := instrument.InstrumentType == instrumentTypeReversed
	switch {
	case instrument.Kind == KindOption:
		// An inverse option is priced in its underlying, and a linear one in the currency its underlying is priced in
		underlyingPrice := 1.0
		if !reversed {
			tick, err := e.getTicker(ctx, name, overWebsocket)
			if err != nil {
				return 0, err
			}
			underlyingPrice = tick.UnderlyingPrice
		}
		return min(commission*underlyingPrice, optionFeeCap*feeBuilder.PurchasePrice) * feeBuilder.Amount, nil
	case reversed:
		return commission * feeBuilder.Amount, nil
	default:
		return commission * feeBuilder.Amount * feeBuilder.PurchasePrice, nil
	}
}

// pairInstrumentWithoutAsset returns the instrument name of a pair whose asset is not given: the asset whose available
// pairs hold it, or else the asset its name implies, which a linear future's configured name, such as
// BTC-USDC-PERPETUAL, does not
func (e *Exchange) pairInstrumentWithoutAsset(p currency.Pair) (string, error) {
	if p.IsEmpty() {
		return "", currency.ErrCurrencyPairEmpty
	}
	a, err := e.GetPairAssetType(p)
	if err != nil {
		if a, err = getAssetFromInstrument(p.String()); err != nil {
			return "", err
		}
	}
	return e.pairInstrument(p, a)
}

// isInverseFuture reports whether a pair is among the exchange's available inverse futures and inverse future combos,
// whose USD amount is the value traded; a linear one's underlying is a pair, such as BTC_USDC, and a pair missing from
// the available pairs is not taken for one, as its name alone cannot tell a future from a spot pair written with a dash
func (e *Exchange) isInverseFuture(p currency.Pair) bool {
	a, err := e.GetPairAssetType(p)
	if err != nil || (a != asset.Futures && a != asset.FutureCombo) {
		return false
	}
	name, err := e.pairInstrument(p, a)
	if err != nil {
		return false
	}
	underlying, _, _ := strings.Cut(name, currency.DashDelimiter)
	return !strings.Contains(underlying, currency.UnderscoreDelimiter)
}

// currencyDetail returns a currency's deposit and withdrawal parameters
func (e *Exchange) currencyDetail(ctx context.Context, c currency.Code) (*CurrencyDetailResponse, error) {
	if c.IsEmpty() {
		return nil, currency.ErrCurrencyCodeEmpty
	}
	currencies, err := e.getCurrencies(ctx, e.websocketForWrapper(false))
	if err != nil {
		return nil, err
	}
	for i := range currencies {
		if currencies[i].Currency.Equal(c) {
			return &currencies[i], nil
		}
	}
	return nil, fmt.Errorf("%w: %s", currency.ErrCurrencyNotSupported, c)
}

// ValidateAPICredentials validates current credentials used for wrapper functionality
func (e *Exchange) ValidateAPICredentials(ctx context.Context, a asset.Item) error {
	_, err := e.UpdateAccountBalances(ctx, a)
	return e.CheckTransientError(err)
}

// AuthenticateWebsocket logs the websocket's request connection in, which the WebsocketAPI methods are sent over
func (e *Exchange) AuthenticateWebsocket(ctx context.Context) error {
	conn, err := e.requestConnection("public/auth")
	if err != nil {
		return err
	}
	return e.wsLogin(ctx, conn)
}

// GetFuturesContractDetails returns the specifications of every future
func (e *Exchange) GetFuturesContractDetails(ctx context.Context, a asset.Item) ([]futures.Contract, error) {
	if !a.IsFutures() {
		return nil, futures.ErrNotFuturesAsset
	}
	if a != asset.Futures {
		return nil, fmt.Errorf("%w: %s", asset.ErrNotSupported, a)
	}
	instruments, err := e.getInstruments(ctx, &InstrumentsRequest{Currency: anyCurrency, Kind: KindFuture}, e.websocketForWrapper(false))
	if err != nil {
		return nil, err
	}
	contracts := make([]futures.Contract, len(instruments))
	for i := range instruments {
		contract, err := e.futuresContract(&instruments[i])
		if err != nil {
			return nil, err
		}
		contracts[i] = *contract
	}
	return contracts, nil
}

// futuresContract converts a future's specification; a perpetual expires in the year 3000, which is left out
func (e *Exchange) futuresContract(instrument *InstrumentResponse) (*futures.Contract, error) {
	pair, err := currency.NewPairFromString(instrument.InstrumentName)
	if err != nil {
		return nil, err
	}
	contract := &futures.Contract{
		Exchange:           e.Name,
		Name:               pair,
		Underlying:         currency.NewPair(instrument.BaseCurrency, instrument.QuoteCurrency),
		Asset:              asset.Futures,
		StartDate:          instrument.CreationTimestamp.Time(),
		EndDate:            instrument.ExpirationTimestamp.Time(),
		IsActive:           instrument.IsActive,
		Status:             instrument.State,
		Type:               futuresContractType(instrument.SettlementPeriod),
		SettlementType:     futures.Linear,
		SettlementCurrency: instrument.SettlementCurrency,
		Multiplier:         instrument.ContractSize,
		MaxLeverage:        instrument.MaxLeverage,
	}
	if instrument.InstrumentType == instrumentTypeReversed {
		contract.SettlementType = futures.Inverse
	}
	if contract.Type == futures.Perpetual {
		contract.EndDate = time.Time{}
	}
	return contract, nil
}

// futuresContractType converts a future's settlement period; quarterly futures settle monthly, like monthly ones
func futuresContractType(settlementPeriod string) futures.ContractType {
	switch settlementPeriod {
	case "perpetual":
		return futures.Perpetual
	case "day":
		return futures.Daily
	case "week":
		return futures.Weekly
	case "month":
		return futures.Monthly
	default:
		return futures.Unknown
	}
}

// UpdateOrderExecutionLimits loads the price and amount increments of an asset's instruments, whose minimum amount is
// also their amount increment
func (e *Exchange) UpdateOrderExecutionLimits(ctx context.Context, a asset.Item) error {
	kind, err := e.assetKind(a)
	if err != nil {
		return err
	}
	instruments, err := e.getInstruments(ctx, &InstrumentsRequest{Currency: anyCurrency, Kind: kind}, e.websocketForWrapper(false))
	if err != nil {
		return err
	}
	levels := make([]limits.MinMaxLevel, len(instruments))
	for i := range instruments {
		pair, err := currency.NewPairFromString(instruments[i].InstrumentName)
		if err != nil {
			return err
		}
		levels[i] = limits.MinMaxLevel{
			Key:                     key.NewExchangeAssetPair(e.Name, a, pair),
			PriceStepIncrementSize:  instruments[i].TickSize,
			MinimumBaseAmount:       instruments[i].MinTradeAmount,
			AmountStepIncrementSize: instruments[i].MinTradeAmount,
		}
	}
	return limits.Load(levels)
}

// GetFuturesPositionSummary returns the account's position in a future. Sizes are in the base currency, the notional
// size its value at the mark price, and the contract size the number of contracts. The unrealised profit and loss is
// Deribit's total profit and loss, which it reckons from the position's average price and so leaves the realised
// profit out. The figures rest on Deribit's current position and mark price, so a request to calculate them offline is
// refused
func (e *Exchange) GetFuturesPositionSummary(ctx context.Context, r *futures.PositionSummaryRequest) (*futures.PositionSummary, error) {
	if err := common.NilGuard(r); err != nil {
		return nil, err
	}
	if r.CalculateOffline {
		return nil, common.ErrCannotCalculateOffline
	}
	if r.Asset != asset.Futures {
		return nil, fmt.Errorf("%w: %s", futures.ErrNotFuturesAsset, r.Asset)
	}
	name, err := e.pairInstrument(r.Pair, r.Asset)
	if err != nil {
		return nil, err
	}
	ctx, overWebsocket, err := e.privateCall(ctx)
	if err != nil {
		return nil, err
	}
	instrument, err := e.getInstrument(ctx, name, e.websocketForWrapper(false))
	if err != nil {
		return nil, err
	}
	position, err := e.getPosition(ctx, name, overWebsocket)
	if err != nil {
		return nil, err
	}
	settlementType := futures.Linear
	if instrument.InstrumentType == instrumentTypeReversed {
		settlementType = futures.Inverse
	}
	var contracts float64
	if instrument.ContractSize != 0 {
		contracts = position.Size / instrument.ContractSize
	}
	return &futures.PositionSummary{
		Pair:                         r.Pair,
		Asset:                        r.Asset,
		Currency:                     instrument.SettlementCurrency,
		NotionalSize:                 decimal.MustFromFloat(position.SizeCurrency * position.MarkPrice),
		Leverage:                     decimal.MustFromFloat(position.Leverage),
		MaintenanceMarginRequirement: decimal.MustFromFloat(position.MaintenanceMargin),
		InitialMarginRequirement:     decimal.MustFromFloat(position.InitialMargin),
		EstimatedLiquidationPrice:    decimal.MustFromFloat(position.EstimatedLiquidationPrice),
		MarkPrice:                    decimal.MustFromFloat(position.MarkPrice),
		CurrentSize:                  decimal.MustFromFloat(position.SizeCurrency),
		ContractSize:                 decimal.MustFromFloat(contracts),
		ContractMultiplier:           decimal.MustFromFloat(instrument.ContractSize),
		ContractSettlementType:       settlementType,
		AverageOpenPrice:             decimal.MustFromFloat(position.AveragePrice),
		UnrealisedPNL:                decimal.MustFromFloat(position.TotalProfitLoss),
		RealisedPNL:                  decimal.MustFromFloat(position.RealisedProfitLoss),
	}, nil
}

// GetOpenInterest returns the open interest of each requested pair
func (e *Exchange) GetOpenInterest(ctx context.Context, keys ...key.PairAsset) ([]futures.OpenInterest, error) {
	if len(keys) == 0 {
		return nil, fmt.Errorf("%w: a pair is required", common.ErrFunctionNotSupported)
	}
	overWebsocket := e.websocketForWrapper(false)
	resp := make([]futures.OpenInterest, 0, len(keys))
	for i := range keys {
		if keys[i].Asset == asset.Spot {
			return nil, fmt.Errorf("%w: %s", asset.ErrNotSupported, keys[i].Asset)
		}
		name, err := e.pairInstrument(keys[i].Pair(), keys[i].Asset)
		if err != nil {
			return nil, err
		}
		summaries, err := e.getBookSummaryByInstrument(ctx, name, overWebsocket)
		if err != nil {
			return nil, err
		}
		if len(summaries) == 0 {
			return nil, fmt.Errorf("%w: %s", errBookSummaryNotFound, name)
		}
		resp = append(resp, futures.OpenInterest{
			Key:          key.NewExchangeAssetPair(e.Name, keys[i].Asset, keys[i].Pair()),
			OpenInterest: summaries[0].OpenInterest,
		})
	}
	return resp, nil
}

// GetCurrencyTradeURL returns the URL to the exchange's trade page for the given asset and currency pair. An option's
// page is that of its underlying and expiry, and an option combo's that of its underlying, such as BTC, or XRP_USDC when
// linear
func (e *Exchange) GetCurrencyTradeURL(_ context.Context, a asset.Item, cp currency.Pair) (string, error) {
	instrument, err := e.pairInstrument(cp, a)
	if err != nil {
		return "", err
	}
	underlying, contract, _ := strings.Cut(instrument, currency.DashDelimiter)
	switch a {
	case asset.Futures:
		return tradeBaseURL + tradeFutures + instrument, nil
	case asset.Spot:
		return tradeBaseURL + tradeSpot + instrument, nil
	case asset.Options:
		if _, optionType, found := strings.CutLast(contract, currency.DashDelimiter); found && (optionType == "C" || optionType == "P") {
			expiry, _, _ := strings.Cut(contract, currency.DashDelimiter)
			return tradeBaseURL + tradeOptions + underlying + "/" + underlying + currency.DashDelimiter + expiry, nil
		}
		return tradeBaseURL + tradeOptions + underlying, nil
	case asset.FutureCombo:
		return tradeBaseURL + tradeFuturesCombo + instrument, nil
	case asset.OptionCombo:
		return tradeBaseURL + tradeOptionsCombo + underlying, nil
	default:
		return "", fmt.Errorf("%w %q", asset.ErrNotSupported, a)
	}
}

// IsPerpetualFutureCurrency ensures a given asset and currency is a perpetual future
// differs by exchange
func (e *Exchange) IsPerpetualFutureCurrency(assetType asset.Item, pair currency.Pair) (bool, error) {
	if pair.IsEmpty() {
		return false, currency.ErrCurrencyPairEmpty
	}
	if assetType != asset.Futures {
		// deribit considers future combo, even if ending in "PERP" to not be a perpetual
		return false, nil
	}
	pqs := strings.Split(pair.Quote.Upper().String(), currency.DashDelimiter)
	return pqs[len(pqs)-1] == perpString, nil
}

// GetLatestFundingRates returns a perpetual's latest hourly funding rate, which Deribit records at the end of each
// hour, and the time of the next record, an hour later
func (e *Exchange) GetLatestFundingRates(ctx context.Context, r *fundingrate.LatestRateRequest) ([]fundingrate.LatestRateResponse, error) {
	if err := common.NilGuard(r); err != nil {
		return nil, err
	}
	name, err := e.perpetualInstrument(r.Asset, r.Pair)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	records, err := e.getFundingRateHistory(ctx, &InstrumentTimeRangeRequest{InstrumentName: name, StartTime: now.Add(-latestFundingRateWindow), EndTime: now}, e.websocketForWrapper(false))
	if err != nil {
		return nil, err
	}
	if len(records) == 0 {
		return nil, fmt.Errorf("%w: %s", fundingrate.ErrNoFundingRatesFound, name)
	}
	latest := records[len(records)-1]
	return []fundingrate.LatestRateResponse{{
		Exchange:       e.Name,
		Asset:          r.Asset,
		Pair:           r.Pair,
		LatestRate:     fundingrate.Rate{Time: latest.Timestamp.Time(), Rate: decimal.MustFromFloat(latest.Interest1Hour)},
		TimeOfNextRate: latest.Timestamp.Time().Add(time.Hour),
		TimeChecked:    now,
	}}, nil
}

// GetHistoricalFundingRates returns a perpetual's hourly funding rates within a time range. Deribit returns the latest
// 744 hours of a range, oldest first, so earlier pages end before the first record of the last
func (e *Exchange) GetHistoricalFundingRates(ctx context.Context, r *fundingrate.HistoricalRatesRequest) (*fundingrate.HistoricalRates, error) {
	if err := common.NilGuard(r); err != nil {
		return nil, err
	}
	if r.IncludePayments {
		return nil, fmt.Errorf("include payments %w", common.ErrNotYetImplemented)
	}
	if err := common.StartEndTimeCheck(r.StartDate, r.EndDate); err != nil {
		return nil, err
	}
	name, err := e.perpetualInstrument(r.Asset, r.Pair)
	if err != nil {
		return nil, err
	}
	overWebsocket := e.websocketForWrapper(false)
	var rates []fundingrate.Rate
	end := r.EndDate
	for {
		records, err := e.getFundingRateHistory(ctx, &InstrumentTimeRangeRequest{InstrumentName: name, StartTime: r.StartDate, EndTime: end}, overWebsocket)
		if err != nil {
			return nil, err
		}
		page := make([]fundingrate.Rate, 0, len(records)+len(rates))
		for i := range records {
			// A record past this page's end is past the range's end or in the page already read
			if recorded := records[i].Timestamp.Time(); !recorded.After(end) {
				page = append(page, fundingrate.Rate{Time: recorded, Rate: decimal.MustFromFloat(records[i].Interest1Hour)})
			}
		}
		rates = append(page, rates...)
		if len(records) < maximumFundingRatePage {
			break
		}
		next := records[0].Timestamp.Time().Add(-time.Millisecond)
		if !next.After(r.StartDate) || !next.Before(end) {
			break
		}
		end = next
	}
	if len(rates) == 0 {
		return nil, fundingrate.ErrNoFundingRatesFound
	}
	return &fundingrate.HistoricalRates{
		Exchange:        e.Name,
		Asset:           r.Asset,
		Pair:            r.Pair,
		FundingRates:    rates,
		StartDate:       rates[0].Time,
		EndDate:         r.EndDate,
		LatestRate:      rates[len(rates)-1],
		PaymentCurrency: r.PaymentCurrency,
	}, nil
}

// perpetualInstrument returns a perpetual's instrument name
func (e *Exchange) perpetualInstrument(a asset.Item, p currency.Pair) (string, error) {
	isPerpetual, err := e.IsPerpetualFutureCurrency(a, p)
	if err != nil {
		return "", err
	}
	if !isPerpetual {
		return "", fmt.Errorf("%w: %s %s", futures.ErrNotPerpetualFuture, a, p)
	}
	return e.pairInstrument(p, a)
}

func formatPairString(assetType asset.Item, pair currency.Pair) string {
	if pair.Delimiter == "" {
		if assetType == asset.Spot {
			pair.Delimiter = currency.UnderscoreDelimiter
		} else {
			pair.Delimiter = currency.DashDelimiter
		}
	}

	switch assetType {
	case asset.Futures:
		return formatFuturesTradablePair(pair)
	case asset.Options:
		return optionPairToString(pair)
	case asset.OptionCombo:
		return optionComboPairToString(pair)
	case asset.FutureCombo:
		return futureComboPairToString(pair)
	}
	return pair.String()
}

func timeInForceFromString(timeInForceString string, postOnly bool) (order.TimeInForce, error) {
	tif, err := order.StringToTimeInForce(timeInForceString)
	if err != nil {
		return order.UnknownTIF, err
	}
	if postOnly {
		tif |= order.PostOnly
	}
	return tif, nil
}

// GetResolutionFromInterval returns the string representation of intervals given kline.Interval instance.
func (e *Exchange) GetResolutionFromInterval(interval kline.Interval) (string, error) {
	switch interval {
	case kline.HundredMilliseconds:
		return "100ms", nil
	case kline.OneMin:
		return "1", nil
	case kline.ThreeMin:
		return "3", nil
	case kline.FiveMin:
		return "5", nil
	case kline.TenMin:
		return "10", nil
	case kline.FifteenMin:
		return "15", nil
	case kline.ThirtyMin:
		return "30", nil
	case kline.OneHour:
		return "60", nil
	case kline.TwoHour:
		return "120", nil
	case kline.ThreeHour:
		return "180", nil
	case kline.SixHour:
		return "360", nil
	case kline.TwelveHour:
		return "720", nil
	case kline.OneDay:
		return "1D", nil
	case kline.Raw:
		return interval.Word(), nil
	default:
		return "", kline.ErrUnsupportedInterval
	}
}

// GetAssetKind returns the asset type (kind) string representation.
func (e *Exchange) GetAssetKind(assetType asset.Item) string {
	switch assetType {
	case asset.Options:
		return "option"
	case asset.Futures:
		return "future"
	case asset.FutureCombo, asset.OptionCombo, asset.Spot:
		return assetType.String()
	default:
		return "any"
	}
}

// StringToAssetKind returns the asset of an instrument kind
func (e *Exchange) StringToAssetKind(kind string) (asset.Item, error) {
	switch strings.ToLower(kind) {
	case KindOption:
		return asset.Options, nil
	case KindFuture:
		return asset.Futures, nil
	case KindSpot:
		return asset.Spot, nil
	case KindFutureCombo:
		return asset.FutureCombo, nil
	case KindOptionCombo:
		return asset.OptionCombo, nil
	default:
		return asset.Empty, fmt.Errorf("%w: kind %q", asset.ErrNotSupported, kind)
	}
}

// getAssetPairByInstrument is able to determine the asset type and currency pair
// based on the received instrument ID
func getAssetPairByInstrument(instrument string) (asset.Item, currency.Pair, error) {
	if instrument == "" {
		return asset.Empty, currency.EMPTYPAIR, currency.ErrSymbolStringEmpty
	}

	item, err := getAssetFromInstrument(instrument)
	if err != nil {
		return asset.Empty, currency.EMPTYPAIR, err
	}
	cp, err := currency.NewPairFromString(instrument)
	if err != nil {
		return asset.Empty, currency.EMPTYPAIR, err
	}
	return item, cp, nil
}

// getAssetFromInstrument extrapolates the asset type from the instrument formatting as each type is unique
func getAssetFromInstrument(instrument string) (asset.Item, error) {
	currencyParts := strings.Split(instrument, currency.DashDelimiter)
	partsLen := len(currencyParts)
	currencySuffix := currencyParts[partsLen-1]
	hasUnderscore := strings.Contains(instrument, currency.UnderscoreDelimiter)
	switch {
	case partsLen == 1 && !hasUnderscore: // no pair delimiter found
		return asset.Empty, fmt.Errorf("%w %s", errUnsupportedInstrumentFormat, instrument)
	case partsLen == 1: // spot pairs use underscore eg BTC_USDC
		return asset.Spot, nil
	case partsLen == 2: // futures pairs use single dash eg ETH_USDC-PERPETUAL, BTC-12SEP25
		return asset.Futures, nil
	case currencySuffix == "C", currencySuffix == "P": // options end in P or C to denote puts or calls eg BTC-26SEP25-30000-C
		return asset.Options, nil
	case partsLen >= 3 && currencyParts[partsLen-2] == "FS" && strings.Contains(currencySuffix, currency.UnderscoreDelimiter):
		// futures combos have underlying-FS-shortLeg_longLeg
		// eg BTC-FS-28NOV25_PERP or BTC-USDC-FS-28NOV25_PERP
		return asset.FutureCombo, nil
	case partsLen == 4: // option combos with more than 3 parts eg BTC_USDC-PS-19SEP25-113000_111000
		return asset.OptionCombo, nil
	default: // deribit has changed their format and needs a review
		return asset.Empty, fmt.Errorf("%w %s", errUnsupportedInstrumentFormat, instrument)
	}
}

// getOfflineTradeFee estimates a trade's fee at the highest standard commission, Coinbase-routed spot's 0.05% taker rate
func getOfflineTradeFee(price, amount float64) float64 {
	return 0.0005 * price * amount
}

func formatFuturesTradablePair(pair currency.Pair) string {
	var instrumentID string
	if result := strings.Split(pair.String(), currency.DashDelimiter); len(result) == 3 {
		instrumentID = strings.Join(result[:2], currency.UnderscoreDelimiter) + currency.DashDelimiter + result[2]
	} else {
		instrumentID = pair.String()
	}
	return instrumentID
}

// optionPairToString formats an options pair as: SYMBOL-EXPIRE-STRIKE-TYPE
// SYMBOL may be a currency (BTC) or a pair (XRP_USDC)
// EXPIRE is DDMMMYY
// STRIKE may include a d for decimal point in linear options
// TYPE is Call or Put
func optionPairToString(pair currency.Pair) string {
	initialDelimiter := currency.DashDelimiter
	q := pair.Quote.String()
	if strings.HasPrefix(q, "USDC") && len(q) > 11 { // Linear option
		initialDelimiter = currency.UnderscoreDelimiter
		// Replace a capital D with d for decimal place in Strike price
		// Char 11 is either the hyphen before Strike price or first digit
		q = q[:11] + strings.Replace(q[11:], "D", "d", 1)
	}
	return pair.Base.String() + initialDelimiter + q
}

// optionComboPairToString formats an option combo pair to deribit request format
// e.g. XRP-USDC-CS-26SEP25-3D3_3D5 -> XRP_USDC-CS-26SEP25-3d3_3d5
func optionComboPairToString(pair currency.Pair) string {
	parts := strings.Split(pair.String(), "-")
	// Deribit uses lowercase 'd' to represent the decimal point
	lastIdx := len(parts) - 1
	parts[lastIdx] = strings.ReplaceAll(parts[lastIdx], "D", "d")
	// Leave unchanged when:
	// * length <= 3 (not enough info to be a combo needing underscore)
	// * length == 4 and second token is not USDC (original logic kept as-is)
	if len(parts) <= 3 || (len(parts) == 4 && parts[1] != "USDC") {
		return strings.Join(parts, "-")
	}
	// Otherwise insert underscore after base (covers:
	// * any length > 4
	// * length == 4 with USDC as second token)
	return parts[0] + "_" + strings.Join(parts[1:], "-")
}

// futureComboPairToString formats a future combo pair to deribit request format
// e.g. ETH-USDC-FS-28NOV25_PERP -> ETH_USDC-FS-28NOV25_PERP (linear)
// e.g. BTC-FS-28NOV25_PERP -> BTC-FS-28NOV25_PERP (inverse, unchanged)
func futureComboPairToString(pair currency.Pair) string {
	s := pair.String()
	before, after, found := strings.Cut(s, "-")
	if !found {
		return s
	}

	// Must have "USDC-" immediately after first dash (linear combo)
	if len(after) < 5 || after[:5] != "USDC-" {
		return s
	}

	// Need at least one more dash after "USDC-" to have 4+ parts
	if !strings.Contains(after[5:], "-") {
		return s
	}

	return before + "_" + after
}

// orderDetail converts an order as Deribit reports it, typed as it was placed when Deribit holds it as a limit order
func (e *Exchange) orderDetail(o *OrderResponse) (*order.Detail, error) {
	a, pair, err := getAssetPairByInstrument(o.InstrumentName)
	if err != nil {
		return nil, err
	}
	side, err := order.StringToOrderSide(o.Direction)
	if err != nil {
		return nil, err
	}
	orderType, err := parseOrderType(cmp.Or(o.OriginalOrderType, o.OrderType))
	if err != nil {
		return nil, err
	}
	status, err := parseOrderStatus(o.OrderState, o.FilledAmount)
	if err != nil {
		return nil, err
	}
	tif, err := timeInForceFromString(o.TimeInForce, o.PostOnly)
	if err != nil {
		return nil, err
	}
	return &order.Detail{
		Exchange:             e.Name,
		OrderID:              o.OrderID,
		ClientOrderID:        o.Label,
		Pair:                 pair,
		AssetType:            a,
		Side:                 side,
		Type:                 orderType,
		Status:               status,
		TimeInForce:          tif,
		ReduceOnly:           o.ReduceOnly,
		Price:                o.Price.Value,
		TriggerPrice:         o.TriggerPrice,
		Amount:               o.Amount,
		ExecutedAmount:       o.FilledAmount,
		RemainingAmount:      o.Amount - o.FilledAmount,
		AverageExecutedPrice: o.AveragePrice,
		Date:                 o.CreationTimestamp.Time(),
		LastUpdated:          o.LastUpdateTimestamp.Time(),
	}, nil
}

// orderDetailForPair converts an order as orderDetail does, but keeps the pair given in the request when that pair and
// asset name the order's instrument, as BTC_USDC-PERPETUAL can be asked for as BTC_USDC and PERPETUAL or as BTC and
// USDC-PERPETUAL. An order ID finds an order whatever pair and asset are given with it
func (e *Exchange) orderDetailForPair(o *OrderResponse, p currency.Pair, a asset.Item) (*order.Detail, error) {
	detail, err := e.orderDetail(o)
	if err != nil {
		return nil, err
	}
	if name, err := e.pairInstrument(p, a); err == nil && name == o.InstrumentName && a == detail.AssetType {
		detail.Pair = p
	}
	return detail, nil
}

// userTradeFill converts one of the account's trades to a fill
func (e *Exchange) userTradeFill(t *UserTradeResponse) (*fill.Data, error) {
	a, pair, err := getAssetPairByInstrument(t.InstrumentName)
	if err != nil {
		return nil, err
	}
	side, err := order.StringToOrderSide(t.Direction)
	if err != nil {
		return nil, err
	}
	return &fill.Data{
		ID:            t.TradeID,
		TradeID:       t.TradeID,
		Timestamp:     t.Timestamp.Time(),
		Exchange:      e.Name,
		AssetType:     a,
		CurrencyPair:  pair,
		Side:          side,
		OrderID:       t.OrderID,
		ClientOrderID: t.Label,
		Price:         t.Price,
		Amount:        t.Amount,
	}, nil
}

// parseOrderType converts a Deribit order type; a market_limit order is a market order whose unfilled remainder rests
// as a limit order, and liquidation is only a trade's order type
func parseOrderType(orderType string) (order.Type, error) {
	switch orderType {
	case OrderTypeLimit:
		return order.Limit, nil
	case OrderTypeMarket, OrderTypeMarketLimit:
		return order.Market, nil
	case OrderTypeStopLimit:
		return order.StopLimit, nil
	case OrderTypeStopMarket:
		return order.StopMarket, nil
	case OrderTypeTakeLimit:
		return order.TakeProfitLimit, nil
	case OrderTypeTakeMarket:
		return order.TakeProfitMarket, nil
	case OrderTypeTrailingStop:
		return order.TrailingStop, nil
	case "liquidation":
		return order.Liquidation, nil
	default:
		return order.UnknownType, fmt.Errorf("%w: %q", errUnsupportedOrderType, orderType)
	}
}

// parseOrderStatus converts an order state, reporting partly filled open and cancelled orders as such; an untriggered
// trigger order is pending, and a triggered one closed, as Deribit places a new order with its own ID when it triggers.
// An order held in its speed bump, which an open order listing can report before the order enters the book, converts as
// an open order does
func parseOrderStatus(state string, filledAmount float64) (order.Status, error) {
	switch state {
	case "open", "speed_bumped":
		if filledAmount > 0 {
			return order.PartiallyFilled, nil
		}
		return order.Open, nil
	case "untriggered":
		return order.Pending, nil
	case "triggered":
		return order.Closed, nil
	case "filled":
		return order.Filled, nil
	case "cancelled":
		if filledAmount > 0 {
			return order.PartiallyFilledCancelled, nil
		}
		return order.Cancelled, nil
	case "rejected":
		return order.Rejected, nil
	case "archive":
		return order.Closed, nil
	default:
		return order.UnknownStatus, fmt.Errorf("%w: %q", errUnsupportedOrderStatus, state)
	}
}
