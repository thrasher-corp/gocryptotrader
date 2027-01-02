package binance

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"iter"
	"maps"
	"math"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/common/key"
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/order/limits"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket/orderbookmanager"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/collateral"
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
	"github.com/thrasher-corp/gocryptotrader/types"
	"github.com/thrasher-corp/gocryptotrader/types/decimal"
)

var defaultAssetPairStores = map[asset.Item]currency.PairStore{
	asset.Spot: {
		AssetEnabled:  true,
		RequestFormat: &currency.PairFormat{Uppercase: true},
		ConfigFormat:  &currency.PairFormat{Delimiter: currency.DashDelimiter, Uppercase: true},
	},
	asset.Margin: {
		AssetEnabled:  true,
		RequestFormat: &currency.PairFormat{Uppercase: true},
		ConfigFormat:  &currency.PairFormat{Delimiter: currency.DashDelimiter, Uppercase: true},
	},
	asset.USDTMarginedFutures: {
		AssetEnabled:  true,
		RequestFormat: &currency.PairFormat{Uppercase: true},
		ConfigFormat:  &currency.PairFormat{Uppercase: true, Delimiter: currency.UnderscoreDelimiter},
	},
	asset.CoinMarginedFutures: {
		AssetEnabled:  true,
		RequestFormat: &currency.PairFormat{Uppercase: true, Delimiter: currency.UnderscoreDelimiter},
		ConfigFormat:  &currency.PairFormat{Uppercase: true, Delimiter: currency.UnderscoreDelimiter},
	},
	asset.Options: {
		RequestFormat: &currency.PairFormat{Uppercase: true, Delimiter: currency.DashDelimiter},
		ConfigFormat:  &currency.PairFormat{Uppercase: true, Delimiter: currency.DashDelimiter},
	},
}

var (
	errDefaultNetworkNotFound = errors.New("default network not found")
	errStreamEndpointNotHost  = errors.New("a derivatives stream endpoint must be a host, as each connection adds its own route")
)

// SetDefaults sets the basic defaults for Binance
func (e *Exchange) SetDefaults() {
	e.Name = "Binance"
	e.Enabled = true
	e.Verbose = true
	e.API.CredentialsValidator.RequiresKey = true
	e.API.CredentialsValidator.RequiresSecret = true
	for a, ps := range defaultAssetPairStores {
		if err := e.SetAssetPairStore(a, ps); err != nil {
			log.Errorf(log.ExchangeSys, "%s error storing %q default asset formats: %s", e.Name, a, err)
		}
	}

	// Margin trades on the spot order books, but the streams are only subscribed and stored for spot, so margin market
	// data comes over REST
	if err := e.DisableAssetWebsocketSupport(asset.Margin); err != nil {
		log.Errorf(log.ExchangeSys, "%s error disabling %q asset type websocket support: %s", e.Name, asset.Margin, err)
	}

	e.Features = exchange.Features{
		Supports: exchange.FeaturesSupported{
			REST:                true,
			Websocket:           true,
			MaximumOrderHistory: kline.OneDay.Duration() * 7,
			RESTCapabilities: protocol.Features{
				TickerBatching:                 true,
				TickerFetching:                 true,
				KlineFetching:                  true,
				OrderbookFetching:              true,
				AutoPairUpdates:                true,
				AccountInfo:                    true,
				CryptoDeposit:                  true,
				CryptoWithdrawal:               true,
				GetOrder:                       true,
				GetOrders:                      true,
				CancelOrders:                   true,
				CancelOrder:                    true,
				SubmitOrder:                    true,
				ModifyOrder:                    true,
				DepositHistory:                 true,
				WithdrawalHistory:              true,
				TradeFetching:                  true,
				UserTradeHistory:               true,
				TradeFee:                       true,
				CryptoWithdrawalFee:            true,
				MultiChainDeposits:             true,
				MultiChainWithdrawals:          true,
				HasAssetTypeAccountSegregation: true,
				FundingRateFetching:            true,
			},
			WebsocketCapabilities: protocol.Features{
				TradeFetching:          true,
				TickerFetching:         true,
				KlineFetching:          true,
				OrderbookFetching:      true,
				AuthenticatedEndpoints: true,
				AccountInfo:            true,
				GetOrder:               true,
				GetOrders:              true,
				Subscribe:              true,
				Unsubscribe:            true,
			},
			WithdrawPermissions: exchange.AutoWithdrawCrypto |
				exchange.NoFiatWithdrawals,
			Kline: kline.ExchangeCapabilitiesSupported{
				DateRanges: true,
				Intervals:  true,
			},
			FuturesCapabilities: exchange.FuturesCapabilities{
				Positions:      true,
				Leverage:       true,
				CollateralMode: true,
				FundingRates:   true,
				SupportedFundingRateFrequencies: map[kline.Interval]bool{
					kline.OneHour:   true,
					kline.FourHour:  true,
					kline.EightHour: true,
				},
				FundingRateBatching: map[asset.Item]bool{
					asset.USDTMarginedFutures: true,
					asset.CoinMarginedFutures: true,
				},
				OpenInterest: exchange.OpenInterestSupport{
					Supported: true,
				},
			},
		},
		Enabled: exchange.FeaturesEnabled{
			AutoPairUpdates: true,
			Kline: kline.ExchangeCapabilitiesEnabled{
				// One second klines are spot and margin only; the other intervals are common to every asset
				Intervals: kline.DeployExchangeIntervals(
					kline.IntervalCapacity{Interval: kline.ThousandMilliseconds},
					kline.IntervalCapacity{Interval: kline.OneMin},
					kline.IntervalCapacity{Interval: kline.ThreeMin},
					kline.IntervalCapacity{Interval: kline.FiveMin},
					kline.IntervalCapacity{Interval: kline.FifteenMin},
					kline.IntervalCapacity{Interval: kline.ThirtyMin},
					kline.IntervalCapacity{Interval: kline.OneHour},
					kline.IntervalCapacity{Interval: kline.TwoHour},
					kline.IntervalCapacity{Interval: kline.FourHour},
					kline.IntervalCapacity{Interval: kline.SixHour},
					kline.IntervalCapacity{Interval: kline.EightHour},
					kline.IntervalCapacity{Interval: kline.TwelveHour},
					kline.IntervalCapacity{Interval: kline.OneDay},
					kline.IntervalCapacity{Interval: kline.ThreeDay},
					kline.IntervalCapacity{Interval: kline.OneWeek},
					kline.IntervalCapacity{Interval: kline.OneMonth},
				),
				GlobalResultLimit: 1000,
			},
		},
		Subscriptions: defaultSubscriptions.Clone(),
	}

	var err error
	e.Requester, err = request.New(e.Name,
		common.NewHTTPClientWithTimeout(exchange.DefaultHTTPTimeout),
		request.WithLimiter(GetRateLimits()))
	if err != nil {
		log.Errorln(log.ExchangeSys, err)
	}
	spotQueue := orderbookQueue{limit: spotOrderbookQueueRate, turn: make(chan struct{}, 1)}
	derivativesQueue := orderbookQueue{limit: derivativesOrderbookQueueRate, turn: make(chan struct{}, 1)}
	e.orderbookQueues = map[asset.Item]orderbookQueue{
		asset.Spot:                spotQueue,
		asset.Margin:              spotQueue,
		asset.USDTMarginedFutures: derivativesQueue,
		asset.CoinMarginedFutures: derivativesQueue,
		asset.Options:             {limit: optionsOrderbookQueueRate, turn: make(chan struct{}, 1)},
	}
	e.API.Endpoints = e.NewEndpoints()
	// Spot and SAPI requests go through RestSpotSupplementary, as they always have, so saved configurations keep
	// working; RestSpot and EdgeCase1 keep their historical defaults for the same reason and are not used
	err = e.API.Endpoints.SetDefaultEndpoints(map[exchange.URL]string{
		exchange.RestSpot:                 spotAPIURL,
		exchange.RestSpotSupplementary:    apiURL,
		exchange.RestUSDTMargined:         ufuturesAPIURL,
		exchange.RestCoinMargined:         cfuturesAPIURL,
		exchange.RestOptions:              eOptionAPIURL,
		exchange.RestFuturesSupplementary: pMarginAPIURL,
		exchange.EdgeCase1:                "https://www.binance.com",
		exchange.WebsocketSpot:            binanceDefaultWebsocketURL,
		exchange.WebsocketCoinMargined:    dstreamHost,
		exchange.WebsocketUSDTMargined:    fstreamHost,
		exchange.WebsocketOptions:         fstreamHost,
		exchange.WebsocketTrade:           binanceWebsocketAPIURL,
	})
	if err != nil {
		log.Errorln(log.ExchangeSys, err)
	}

	e.Websocket = websocket.NewManager()
	e.WebsocketResponseMaxLimit = exchange.DefaultWebsocketResponseMaxLimit
	e.WebsocketResponseCheckTimeout = exchange.DefaultWebsocketResponseCheckTimeout
}

// newOrderbookSync returns the order book synchronisation every connection's diff depth streams share, fetching
// snapshots with fetch after delay and giving up on one after deadline. Binance's local order book procedure loads the
// snapshot, then checks the next event to arrive against it, so a book that changes rarely, such as an option's, loads
// from its first event without waiting for another. A stream sends nothing until its book changes, so a book that does
// not change stays empty until it does, as the engine turns to REST only for a book whose stream is missing
func (e *Exchange) newOrderbookSync(fetch func(context.Context, currency.Pair, asset.Item) (*orderbook.Book, error), delay, deadline time.Duration) *orderbookmanager.UpdateManager {
	return orderbookmanager.NewUpdateManager(&orderbookmanager.UpdateManagerParams{
		FetchDelay:          delay,
		FetchDeadline:       deadline,
		FetchOrderbook:      fetch,
		CheckPendingUpdate:  checkPendingUpdate,
		Orderbook:           &e.Websocket.Orderbook,
		LoadSnapshotsAtOnce: true,
	})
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
	e.addDefaultDerivativesSubscriptions(exch)
	if err := e.Websocket.Setup(&websocket.ManagerSetup{
		ExchangeConfig:               exch,
		Features:                     &e.Features.Supports.WebsocketCapabilities,
		TradeFeed:                    e.Features.Enabled.TradeFeed,
		UseMultiConnectionManagement: true,
		// WebSocket API requests draw on the same weight pools as their REST equivalents, while stream control messages
		// fall back to each connection's own message rate limit
		RateLimitDefinitions: e.Requester.GetRateLimiterDefinitions(),
		// A spot connection carries up to 1024 streams; each derivatives connection sets its own product's limit below
		MaxWebsocketSubscriptionsPerConnection: 1024,
	}); err != nil {
		return err
	}

	// One synchronisation keeps every asset's books, so a book's state does not depend on which connection carries its
	// stream or how often connections are opened
	e.orderbookSync = e.newOrderbookSync(e.fetchOrderbookSnapshot, orderbookmanager.DefaultWSOrderbookUpdateTimeDelay, orderbookmanager.DefaultWSOrderbookUpdateDeadline)

	urlConf := make(map[exchange.URL]string)
	for _, urlType := range []exchange.URL{
		exchange.WebsocketSpot, exchange.WebsocketUSDTMargined, exchange.WebsocketCoinMargined, exchange.WebsocketOptions,
		exchange.WebsocketTrade,
	} {
		var err error
		if urlConf[urlType], err = e.API.Endpoints.GetURL(urlType); err != nil {
			return err
		}
	}
	// Unlike WebsocketSpot, these endpoints hold only a host: a full stream URL there, as the spot endpoint takes, would
	// double the route each connection adds
	for _, urlType := range []exchange.URL{exchange.WebsocketUSDTMargined, exchange.WebsocketCoinMargined, exchange.WebsocketOptions} {
		host := strings.TrimSuffix(urlConf[urlType], "/")
		u, err := url.ParseRequestURI(host)
		if err != nil || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery {
			// The address can hold credentials, so the error only names the endpoint
			return fmt.Errorf("%w: %s", errStreamEndpointNotHost, urlType)
		}
		urlConf[urlType] = host
	}
	// A configuration saved before these endpoints existed has their defaults, which are the live venue's, though it may
	// send REST requests to a testnet, to Demo Mode or to a gateway. Margin's user data stream shares USDⓈ-M's endpoint,
	// while its listen keys come from the spot REST one
	marginHost := urlConf[exchange.WebsocketUSDTMargined]
	for _, v := range []struct {
		a               asset.Item
		websocket, rest exchange.URL
	}{
		{asset.Margin, exchange.WebsocketUSDTMargined, exchange.RestSpotSupplementary},
		{asset.Spot, exchange.WebsocketTrade, exchange.RestSpotSupplementary},
		{asset.USDTMarginedFutures, exchange.WebsocketUSDTMargined, exchange.RestUSDTMargined},
		{asset.CoinMarginedFutures, exchange.WebsocketCoinMargined, exchange.RestCoinMargined},
		{asset.Options, exchange.WebsocketOptions, exchange.RestOptions},
	} {
		restURL, err := e.API.Endpoints.GetURL(v.rest)
		if err != nil {
			return err
		}
		if servesRESTVenue(urlConf[v.websocket], restURL) {
			continue
		}
		log.Warnf(log.ExchangeSys, "%s %s doesn't connect to %s, as that is the live venue's endpoint while %s isn't: set it to the same venue's", e.Name, v.a, v.websocket, v.rest)
		if v.a == asset.Margin {
			marginHost = ""
			continue
		}
		delete(urlConf, v.websocket)
		if v.a != asset.Spot {
			if err := e.DisableAssetWebsocketSupport(v.a); err != nil {
				return err
			}
		}
	}

	// A configured WebsocketSpot endpoint, such as the market data only host or a testnet, carries the spot streams
	spotStreams := e.spotStreamConnectionSetup(exch)
	spotStreams.URL = urlConf[exchange.WebsocketSpot]
	if err := e.Websocket.SetupNewConnection(spotStreams); err != nil {
		return err
	}
	// Derivatives stream connections:
	// - Options public, private and market
	// - USDⓈ-M public, private and market
	// - COIN-M private and market
	// - Margin private, which Binance serves from the USDⓈ-M host's /private route
	// A generator returns nothing for a disabled asset, or for a private connection when not authenticated
	// so the manager skips that connection instead of failing all
	// Each is optional, so an outage of one of these hosts leaves the other streams up while the connection monitor tries
	// its connections again
	// Binance documents each product's market stream limit, 1024 streams a connection for USDⓈ-M and COIN-M and 200 for
	// options; a private connection, carrying its account's listen key, takes its product's limit, and margin's takes
	// the USDⓈ-M limit of its host
	for _, c := range []struct {
		filter                 string
		url                    string
		generate               func(context.Context) (subscription.List, error)
		subscribe, unsubscribe func(context.Context, websocket.Connection, subscription.List) error
		handle                 func(context.Context, websocket.Connection, []byte) error
		maxSubscriptions       int
	}{
		{usdtmPublicFilter, urlConf[exchange.WebsocketUSDTMargined] + fstreamPublicRoute, e.generateUSDTMarginedFuturesPublicSubscriptions, e.SubscribeDerivatives, e.UnsubscribeDerivatives, e.wsHandleUSDTMarginedFuturesData, 1024},
		{usdtmMarketFilter, urlConf[exchange.WebsocketUSDTMargined] + fstreamMarketRoute, e.generateUSDTMarginedFuturesMarketSubscriptions, e.SubscribeDerivatives, e.UnsubscribeDerivatives, e.wsHandleUSDTMarginedFuturesData, 1024},
		{usdtmPrivateFilter, urlConf[exchange.WebsocketUSDTMargined] + fstreamPrivateRoute, e.generateUSDTMarginedFuturesUserDataSubscriptions, e.SubscribeUserData, e.UnsubscribeUserData, e.wsHandleUSDTMarginedFuturesUserData, 1024},
		{coinmFilter, urlConf[exchange.WebsocketCoinMargined] + dstreamRoute, e.generateCoinMarginedFuturesSubscriptions, e.SubscribeDerivatives, e.UnsubscribeDerivatives, e.wsHandleCoinMarginedFuturesData, 1024},
		{coinmPrivateFilter, urlConf[exchange.WebsocketCoinMargined] + dstreamRoute, e.generateCoinMarginedFuturesUserDataSubscriptions, e.SubscribeUserData, e.UnsubscribeUserData, e.wsHandleCoinMarginedFuturesUserData, 1024},
		{optionsPublicFilter, urlConf[exchange.WebsocketOptions] + fstreamPublicRoute, e.generateOptionsPublicSubscriptions, e.SubscribeDerivatives, e.UnsubscribeDerivatives, e.wsHandleOptionsData, 200},
		{optionsMarketFilter, urlConf[exchange.WebsocketOptions] + fstreamMarketRoute, e.generateOptionsMarketSubscriptions, e.SubscribeDerivatives, e.UnsubscribeDerivatives, e.wsHandleOptionsData, 200},
		{optionsPrivateFilter, urlConf[exchange.WebsocketOptions] + fstreamPrivateRoute, e.generateOptionsUserDataSubscriptions, e.SubscribeUserData, e.UnsubscribeUserData, e.wsHandleOptionsUserData, 200},
		{marginPrivateFilter, marginHost + fstreamPrivateRoute, e.generateMarginUserDataSubscriptions, e.SubscribeUserData, e.UnsubscribeUserData, e.wsHandleMarginUserData, 1024},
	} {
		if strings.HasPrefix(c.url, "/") {
			continue // Its endpoint was dropped above
		}
		if err := e.Websocket.SetupNewConnection(&websocket.ConnectionSetup{
			MessageFilter:         c.filter,
			URL:                   c.url,
			Connector:             e.WebsocketDerivativesConnect,
			GenerateSubscriptions: c.generate,
			Subscriber:            c.subscribe,
			Unsubscriber:          c.unsubscribe,
			Handler:               c.handle,
			ResponseCheckTimeout:  exch.WebsocketResponseCheckTimeout,
			ResponseMaxLimit:      exch.WebsocketResponseMaxLimit,
			RateLimit:             request.NewWeightedRateLimitByDuration(250 * time.Millisecond),
			MaxSubscriptions:      c.maxSubscriptions,
			Optional:              true,
		}); err != nil {
			return err
		}
	}
	// A WebSocket API connection kept from an earlier setup must not serve requests once this one connects
	e.wsAPI.set(nil, 0)
	// The WebSocket API serves order requests, the spot User Data Stream and market data requests. It is an optional
	// connection, so an outage of it leaves the market data streams up, with orders going over REST, while the
	// connection monitor tries it again. Spot orders go over it while canUseWebsocketAPIForOrders allows it, and over
	// REST otherwise. It is registered only when spot or margin is enabled here, and with authenticated websocket use
	// it subscribes, each time it connects, the spot account's User Data Stream when spot is then enabled, so spot
	// enabled later gets its stream when the connection next connects, or after a restart when neither was enabled
	// here, with polls standing in for its stream until then
	if urlConf[exchange.WebsocketTrade] != "" && (e.CurrencyPairs.IsAssetEnabled(asset.Spot) == nil || e.CurrencyPairs.IsAssetEnabled(asset.Margin) == nil) {
		apiSetup := e.spotWebsocketAPIConnectionSetup(exch)
		// Spot orders go to a configured WebsocketTrade endpoint, such as a testnet's, as REST requests go to the
		// configured REST endpoints
		apiSetup.URL = urlConf[exchange.WebsocketTrade]
		if err := e.Websocket.SetupNewConnection(apiSetup); err != nil {
			return err
		}
	}

	return nil
}

// servesRESTVenue reports whether a stream or WebSocket API endpoint can be used beside a REST one. The defaults are of
// Binance's live venue, so they go with its REST hosts alone, as orders and listen keys must not go to it from a
// configuration for another. Any other endpoint was configured, and is taken as it is
func servesRESTVenue(websocketURL, restURL string) bool {
	switch websocketURL {
	case binanceWebsocketAPIURL, fstreamHost, dstreamHost:
	default:
		return true
	}
	switch restURL {
	case apiURL, ufuturesAPIURL, cfuturesAPIURL, eOptionAPIURL:
		return true // Unparsed, as parsing allocates and each setup's allocations are budgeted
	}
	u, err := url.Parse(restURL)
	if err != nil {
		return false
	}
	switch strings.ToLower(u.Hostname()) {
	case "api.binance.com", "api-gcp.binance.com", "api1.binance.com", "api2.binance.com", "api3.binance.com", "api4.binance.com",
		"fapi.binance.com", "dapi.binance.com", "eapi.binance.com":
		return true
	default:
		return false
	}
}

// symbolStatusTrading is the status of a symbol or contract that is open for trading
const symbolStatusTrading = "TRADING"

// FetchTradablePairs returns a list of the exchanges tradable pairs
func (e *Exchange) FetchTradablePairs(ctx context.Context, a asset.Item) (currency.Pairs, error) {
	var pairs currency.Pairs
	switch a {
	case asset.Spot, asset.Margin:
		info, err := e.GetExchangeInfo(ctx, nil)
		if err != nil {
			return nil, err
		}
		pairs = make(currency.Pairs, 0, len(info.Symbols))
		for i := range info.Symbols {
			if s := &info.Symbols[i]; s.Status == symbolStatusTrading && spotSymbolTradable(s, a) {
				pairs = append(pairs, currency.NewPair(s.BaseAsset, s.QuoteAsset))
			}
		}
	case asset.USDTMarginedFutures:
		info, err := e.USDTMarginedFuturesExchangeInfo(ctx)
		if err != nil {
			return nil, err
		}
		pairs = make(currency.Pairs, 0, len(info.Symbols))
		for i := range info.Symbols {
			if s := &info.Symbols[i]; s.Status == symbolStatusTrading {
				pairs = append(pairs, usdtMarginedFuturesSymbolPair(s.Symbol, s.BaseAsset, s.QuoteAsset))
			}
		}
	case asset.CoinMarginedFutures:
		info, err := e.CoinMarginedFuturesExchangeInfo(ctx)
		if err != nil {
			return nil, err
		}
		pairs = make(currency.Pairs, 0, len(info.Symbols))
		for i := range info.Symbols {
			if info.Symbols[i].ContractStatus != symbolStatusTrading {
				continue
			}
			// COIN-M pairs keep master's representation, the contract pair as base and the contract type or
			// delivery date as quote (BTCUSD_PERP is BTCUSD/PERP), so saved configurations still match
			pair, err := currency.NewPairDelimiter(info.Symbols[i].Symbol, currency.UnderscoreDelimiter)
			if err != nil {
				log.Warnf(log.ExchangeSys, "%s skipping %s symbol: %s", e.Name, a, err)
				continue
			}
			pairs = append(pairs, pair)
		}
	case asset.Options:
		info, err := e.GetOptionsExchangeInformation(ctx)
		if err != nil {
			return nil, err
		}
		pairs = make(currency.Pairs, 0, len(info.OptionSymbols))
		for i := range info.OptionSymbols {
			if info.OptionSymbols[i].Status != symbolStatusTrading {
				continue
			}
			// The underlying asset is the base and the rest of the symbol the quote: BTC-261225-85000-C is
			// BTC/261225-85000-C
			pair, err := currency.NewPairDelimiter(info.OptionSymbols[i].Symbol, currency.DashDelimiter)
			if err != nil {
				log.Warnf(log.ExchangeSys, "%s skipping %s symbol: %s", e.Name, a, err)
				continue
			}
			pairs = append(pairs, pair)
		}
	default:
		return nil, fmt.Errorf("%w %q", asset.ErrNotSupported, a)
	}
	format, err := e.GetPairFormat(a, false)
	if err != nil {
		return nil, err
	}
	return pairs.Format(format), nil
}

// spotSymbolTradable reports whether a spot exchange information symbol can be traded as the spot or margin asset.
// Permission sets list the account permissions an order needs, not the assets a symbol trades on
func spotSymbolTradable(s *SymbolInfo, a asset.Item) bool {
	if a == asset.Margin {
		return s.IsMarginTradingAllowed
	}
	return s.IsSpotTradingAllowed
}

// usdtMarginedFuturesSymbolPair returns the pair of a USDⓈ-M contract. A perpetual's base and quote assets cannot be
// split from its symbol alone (TSLAUSDT is TSLA/USDT), while a delivery contract keeps its contract pair as base and
// its delivery date as quote (BTCUSDT_261225 is BTCUSDT/261225)
func usdtMarginedFuturesSymbolPair(symbol string, baseAsset, quoteAsset currency.Code) currency.Pair {
	if contractPair, deliveryDate, ok := strings.Cut(symbol, currency.UnderscoreDelimiter); ok {
		return currency.NewPair(currency.NewCode(contractPair), currency.NewCode(deliveryDate))
	}
	return currency.NewPair(baseAsset, quoteAsset)
}

// UpdateTradablePairs updates the exchange's available pairs and stores them in its config. An asset whose pairs can't be
// fetched keeps the ones it has and does not stop the others from updating. An enabled asset's failure is returned and a
// disabled one's logged, as options, which have a host of their own, can be down or out of reach while the enabled
// assets work
func (e *Exchange) UpdateTradablePairs(ctx context.Context) error {
	var errs error
	for _, a := range e.GetAssetTypes(false) {
		enabled, assetCtx := e.CurrencyPairs.IsAssetEnabled(a) == nil, ctx
		if !enabled {
			// Not retried, so that a host that doesn't answer holds up the enabled assets for one request, not four
			assetCtx = request.WithRetryNotAllowed(ctx)
		}
		pairs, err := e.FetchTradablePairs(assetCtx, a)
		if err == nil {
			err = e.UpdatePairs(pairs, a, false)
		}
		switch {
		case err == nil:
		case enabled:
			errs = common.AppendError(errs, fmt.Errorf("%s: %w", a, err))
		default:
			log.Warnf(log.ExchangeSys, "%s could not update the pairs of disabled asset %s: %v", e.Name, a, err)
		}
	}
	// This enables a pair when none is. An enabled asset's failure is returned before its error, as it can be why there is
	// no pair to enable
	if err := e.EnsureOnePairEnabled(); err != nil && errs == nil {
		return err
	}
	return errs
}

// UpdateTickers updates the ticker for all currency pairs of a given asset type
func (e *Exchange) UpdateTickers(ctx context.Context, a asset.Item) error {
	var prices []ticker.Price
	switch a {
	case asset.Spot, asset.Margin:
		// A request without symbols returns every ticker, while one with symbols takes at most 100
		stats, err := e.GetPriceChangeStats(ctx, &PriceChangeStatsRequest{})
		if err != nil {
			return err
		}
		prices = make([]ticker.Price, 0, len(stats))
		for i := range stats {
			pair, ok, err := e.tickerPair(stats[i].Symbol, a)
			if err != nil {
				return err
			}
			if ok {
				prices = append(prices, e.spotTickerPrice(&stats[i], pair, a))
			}
		}
	case asset.USDTMarginedFutures:
		stats, err := e.USDTMarginedFutures24HourTickerPriceChangeStats(ctx, currency.EMPTYPAIR)
		if err != nil {
			return err
		}
		prices = make([]ticker.Price, 0, len(stats))
		for i := range stats {
			pair, ok, err := e.tickerPair(stats[i].Symbol, a)
			if err != nil {
				return err
			}
			if ok {
				prices = append(prices, e.usdtMarginedFuturesTickerPrice(&stats[i], pair))
			}
		}
	case asset.CoinMarginedFutures:
		stats, err := e.GetCoinMarginedFuturesSwapTickerChangeStats(ctx, currency.EMPTYPAIR, currency.EMPTYCODE)
		if err != nil {
			return err
		}
		prices = make([]ticker.Price, 0, len(stats))
		for i := range stats {
			pair, ok, err := e.tickerPair(stats[i].Symbol, a)
			if err != nil {
				return err
			}
			if ok {
				prices = append(prices, e.coinMarginedFuturesTickerPrice(&stats[i], pair))
			}
		}
	case asset.Options:
		stats, err := e.GetEOptions24HourTickerPriceChangeStatistics(ctx, currency.EMPTYPAIR)
		if err != nil {
			return err
		}
		prices = make([]ticker.Price, 0, len(stats))
		for i := range stats {
			pair, ok, err := e.tickerPair(stats[i].Symbol, a)
			if err != nil {
				return err
			}
			if ok {
				prices = append(prices, e.optionsTickerPrice(&stats[i], pair))
			}
		}
	default:
		return fmt.Errorf("%w %q", asset.ErrNotSupported, a)
	}
	_, err := ticker.ProcessBatch(prices)
	return err
}

// tickerPair returns the available pair of a ticker's symbol, and false for a symbol without one: ticker lists include
// symbols that are not trading
func (e *Exchange) tickerPair(symbol string, a asset.Item) (currency.Pair, bool, error) {
	pair, err := e.MatchSymbolWithAvailablePairs(symbol, a, true)
	switch {
	case err == nil:
		return pair, true, nil
	case errors.Is(err, currency.ErrPairNotFound):
		return currency.EMPTYPAIR, false, nil
	default:
		return currency.EMPTYPAIR, false, err
	}
}

// UpdateTicker updates and returns the ticker for a currency pair
func (e *Exchange) UpdateTicker(ctx context.Context, p currency.Pair, a asset.Item) (*ticker.Price, error) {
	if p.IsEmpty() {
		return nil, currency.ErrCurrencyPairEmpty
	}
	var price ticker.Price
	switch a {
	case asset.Spot, asset.Margin:
		stats, err := e.GetPriceChangeStats(ctx, &PriceChangeStatsRequest{Symbols: currency.Pairs{p}})
		if err != nil {
			return nil, err
		}
		if len(stats) == 0 {
			return nil, fmt.Errorf("%w: %s %s", ticker.ErrTickerNotFound, p, a)
		}
		price = e.spotTickerPrice(&stats[0], p, a)
	case asset.USDTMarginedFutures:
		stats, err := e.USDTMarginedFutures24HourTickerPriceChangeStats(ctx, p)
		if err != nil {
			return nil, err
		}
		if len(stats) == 0 {
			return nil, fmt.Errorf("%w: %s %s", ticker.ErrTickerNotFound, p, a)
		}
		price = e.usdtMarginedFuturesTickerPrice(&stats[0], p)
	case asset.CoinMarginedFutures:
		stats, err := e.GetCoinMarginedFuturesSwapTickerChangeStats(ctx, p, currency.EMPTYCODE)
		if err != nil {
			return nil, err
		}
		if len(stats) == 0 {
			return nil, fmt.Errorf("%w: %s %s", ticker.ErrTickerNotFound, p, a)
		}
		price = e.coinMarginedFuturesTickerPrice(&stats[0], p)
	case asset.Options:
		stats, err := e.GetEOptions24HourTickerPriceChangeStatistics(ctx, p)
		if err != nil {
			return nil, err
		}
		if len(stats) == 0 {
			return nil, fmt.Errorf("%w: %s %s", ticker.ErrTickerNotFound, p, a)
		}
		price = e.optionsTickerPrice(&stats[0], p)
	default:
		return nil, fmt.Errorf("%w %q", asset.ErrNotSupported, a)
	}
	if err := ticker.ProcessTicker(&price); err != nil {
		return nil, err
	}
	return ticker.GetTicker(e.Name, p, a)
}

// spotTickerPrice converts a spot or margin 24hr ticker. Close is the previous close, as the ticker stream reports it
func (e *Exchange) spotTickerPrice(t *PriceChangeStatsResponse, pair currency.Pair, a asset.Item) ticker.Price {
	return ticker.Price{
		Last:                       t.LastPrice.Float64(),
		LastSize:                   t.LastQuantity.Float64(),
		VolumeWeightedAveragePrice: t.WeightedAveragePrice.Float64(),
		High:                       t.HighPrice.Float64(),
		Low:                        t.LowPrice.Float64(),
		Bid:                        t.BidPrice.Float64(),
		BidSize:                    t.BidQuantity.Float64(),
		Ask:                        t.AskPrice.Float64(),
		AskSize:                    t.AskQuantity.Float64(),
		BaseVolume:                 t.Volume.Float64(),
		QuoteVolume:                t.QuoteVolume.Float64(),
		Open:                       t.OpenPrice.Float64(),
		PercentChange24Hour:        t.PriceChangePercent.Float64(),
		Close:                      t.PreviousClosePrice.Float64(),
		Pair:                       pair,
		ExchangeName:               e.Name,
		AssetType:                  a,
		LastUpdated:                t.CloseTime.Time(),
	}
}

// usdtMarginedFuturesTickerPrice converts a USDⓈ-M 24hr ticker, which has no best bid or ask
func (e *Exchange) usdtMarginedFuturesTickerPrice(t *USDTMarginedFutures24HourPriceChangeStatsResponse, pair currency.Pair) ticker.Price {
	return ticker.Price{
		Last:                       t.LastPrice.Float64(),
		LastSize:                   t.LastQuantity.Float64(),
		VolumeWeightedAveragePrice: t.WeightedAveragePrice.Float64(),
		High:                       t.HighPrice.Float64(),
		Low:                        t.LowPrice.Float64(),
		BaseVolume:                 t.Volume.Float64(),
		QuoteVolume:                t.QuoteVolume.Float64(),
		Open:                       t.OpenPrice.Float64(),
		PercentChange24Hour:        t.PriceChangePercent.Float64(),
		Pair:                       pair,
		ExchangeName:               e.Name,
		AssetType:                  asset.USDTMarginedFutures,
		LastUpdated:                t.CloseTime.Time(),
	}
}

// coinMarginedFuturesTickerPrice converts a COIN-M 24hr ticker, which has no best bid or ask. Its volume counts
// contracts, so the base volume comes from the base asset volume, and the quantities stay in contracts as the ticker
// stream sends them
func (e *Exchange) coinMarginedFuturesTickerPrice(t *CoinMarginedFuturesPriceChangeStatsResponse, pair currency.Pair) ticker.Price {
	return ticker.Price{
		Last:                       t.LastPrice.Float64(),
		LastSize:                   t.LastQuantity.Float64(),
		VolumeWeightedAveragePrice: t.WeightedAveragePrice.Float64(),
		High:                       t.HighPrice.Float64(),
		Low:                        t.LowPrice.Float64(),
		BaseVolume:                 t.BaseVolume.Float64(),
		Open:                       t.OpenPrice.Float64(),
		PercentChange24Hour:        t.PriceChangePercent.Float64(),
		Pair:                       pair,
		ExchangeName:               e.Name,
		AssetType:                  asset.CoinMarginedFutures,
		LastUpdated:                t.CloseTime.Time(),
	}
}

// optionsBaseVolume converts a volume in contracts to coins. The option's limits hold how many coins a contract stands for,
// and without them each counts as one
func (e *Exchange) optionsBaseVolume(contracts types.Number, pair currency.Pair) float64 {
	level, _ := e.GetOrderExecutionLimits(asset.Options, pair)
	return contracts.Float64() * cmp.Or(level.MultiplierDecimal, 1)
}

// optionsTickerPrice converts an options 24hr ticker. Its price change percent is a fraction, and its close time is the
// time of the last trade rather than of the statistics, so the ticker is stamped when it is stored
func (e *Exchange) optionsTickerPrice(t *EOptionTickerResponse, pair currency.Pair) ticker.Price {
	return ticker.Price{
		Last:                t.LastPrice.Float64(),
		LastSize:            t.LastQuantity.Float64(),
		High:                t.High.Float64(),
		Low:                 t.Low.Float64(),
		Bid:                 t.BidPrice.Float64(),
		Ask:                 t.AskPrice.Float64(),
		BaseVolume:          e.optionsBaseVolume(t.VolumeInContracts, pair),
		QuoteVolume:         t.AmountInQuoteAsset.Float64(),
		Open:                t.Open.Float64(),
		PercentChange24Hour: t.PriceChangePercent.Float64() * 100,
		Pair:                pair,
		ExchangeName:        e.Name,
		AssetType:           asset.Options,
	}
}

// UpdateOrderbook requests and returns the orderbook for a currency pair, and stores it unless the websocket keeps a valid
// one that it has updated within ten seconds, as its next update can withdraw a REST one
func (e *Exchange) UpdateOrderbook(ctx context.Context, p currency.Pair, a asset.Item) (*orderbook.Book, error) {
	if p.IsEmpty() {
		return nil, currency.ErrCurrencyPairEmpty
	}
	ctx, release, err := e.takeOrderbookTurn(ctx, a)
	if err != nil {
		return nil, err
	}
	defer release()
	var book *orderbook.Book
	switch a {
	case asset.Spot, asset.Margin:
		resp, err := e.GetOrderBook(ctx, &OrderBookRequest{Symbol: p, Limit: 1000})
		if err != nil {
			return nil, err
		}
		// The spot order book has no timestamp, so processing stamps it
		book = &orderbook.Book{
			Bids:              resp.Bids.Levels(),
			Asks:              resp.Asks.Levels(),
			Exchange:          e.Name,
			Pair:              p,
			Asset:             a,
			LastUpdateID:      resp.LastUpdateID,
			ValidateOrderbook: e.ValidateOrderbook,
		}
	case asset.USDTMarginedFutures, asset.CoinMarginedFutures, asset.Options:
		if book, err = e.fetchDerivativesOrderbook(ctx, p, a); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("%w %q", asset.ErrNotSupported, a)
	}
	book.DeferToWebsocketWithin = 10 * time.Second
	if err := book.Process(); err != nil {
		return nil, err
	}
	return book, nil
}

// UpdateAccountBalances retrieves an account's currency balances over REST, stores them and returns them as Binance gives
// them, but for a spot currency that the user data stream has reported since, which keeps the stream's balance. The store
// keeps the later reply: the one with the later account time, or that of the later request where the times are the same or
// either has none. An older reply is returned as it is and not stored
func (e *Exchange) UpdateAccountBalances(ctx context.Context, assetType asset.Item) (accounts.SubAccounts, error) {
	ctx, creds, credsErr := e.pinCredentials(ctx)
	o := &e.balanceOrder
	number := o.number.Add(1)
	subAccount, asOf, err := e.accountBalances(ctx, assetType)
	// An unsupported asset is refused as one, whether or not there are credentials
	if err := cmp.Or(err, credsErr); err != nil {
		return nil, err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	subAccts := accounts.SubAccounts{subAccount}
	state := o.stateOf(creds, assetType)
	overtaken := number < state.request
	if !asOf.IsZero() && !state.replyTime.IsZero() && !asOf.Equal(state.replyTime) {
		overtaken = asOf.Before(state.replyTime)
	}
	if overtaken {
		now := time.Now() // As Save dates only what it stores
		for c, balance := range subAccount.Balances {
			balance.UpdatedAt = now
			subAccount.Balances[c] = balance
		}
		return subAccts, nil
	}
	if assetType == asset.Spot {
		e.keepStreamedSpotBalances(creds, subAccount, asOf, number)
	}
	// Recorded first, as Save can fail to publish balances that it has stored
	state.request, state.replyTime = number, asOf
	return subAccts, e.Accounts.Save(ctx, subAccts, true)
}

// accountBalances fetches an asset's balances over REST, with the time that dates them all: spot's account update time,
// options' reply time and zero elsewhere. Margin and USDⓈ-M replies give none, and Binance doesn't say what a COIN-M
// account's update time covers, which its documentation shows as 0
func (e *Exchange) accountBalances(ctx context.Context, assetType asset.Item) (subAccount *accounts.SubAccount, asOf time.Time, err error) {
	subAccount = accounts.NewSubAccount(assetType, "")
	switch assetType {
	case asset.Spot:
		creds, err := e.GetCredentials(ctx)
		if err != nil {
			return nil, time.Time{}, err
		}
		if creds.SubAccount != "" {
			// TODO: implement sub-account endpoints
			return nil, time.Time{}, common.ErrNotYetImplemented
		}
		resp, err := e.GetAccount(ctx, false)
		if err != nil {
			return nil, time.Time{}, err
		}
		asOf = resp.UpdateTime.Time()
		for i := range resp.Balances {
			free := resp.Balances[i].Free.InexactFloat64()
			locked := resp.Balances[i].Locked.InexactFloat64()
			subAccount.Balances.Set(resp.Balances[i].Asset, accounts.Balance{
				Total: free + locked,
				Hold:  locked,
				Free:  free,
			})
		}
	case asset.Margin:
		resp, err := e.GetCrossMarginAccountDetail(ctx)
		if err != nil {
			return nil, time.Time{}, err
		}
		for i := range resp.UserAssets {
			free := resp.UserAssets[i].Free.Float64()
			borrowed := resp.UserAssets[i].Borrowed.Float64()
			subAccount.Balances.Set(resp.UserAssets[i].Asset, accounts.Balance{
				Total:                  free + resp.UserAssets[i].Locked.Float64(),
				Hold:                   resp.UserAssets[i].Locked.Float64(),
				Free:                   free,
				AvailableWithoutBorrow: free - borrowed,
				Borrowed:               borrowed,
			})
		}
	case asset.USDTMarginedFutures:
		resp, err := e.USDTMarginedFuturesAccountBalanceV3(ctx)
		if err != nil {
			return nil, time.Time{}, err
		}
		// The account alias names the account itself, so the balances are kept under the main account
		for i := range resp {
			subAccount.Balances.Set(resp[i].Asset, futuresBalance(resp[i].Balance, resp[i].AvailableBalance))
		}
	case asset.CoinMarginedFutures:
		resp, err := e.GetCoinMarginedFuturesAccountInfo(ctx)
		if err != nil {
			return nil, time.Time{}, err
		}
		for i := range resp.Assets {
			subAccount.Balances.Set(resp.Assets[i].Asset, futuresBalance(resp.Assets[i].WalletBalance, resp.Assets[i].AvailableBalance))
		}
	case asset.Options:
		resp, err := e.GetOptionMarginAccountInformation(ctx)
		if err != nil {
			return nil, time.Time{}, err
		}
		// Binance's available balance is not the margin balance less the initial margin, so the balance is held the way
		// USDⓈ-M and COIN-M balances are
		asOf = resp.Time.Time()
		for i := range resp.Asset {
			subAccount.Balances.Set(resp.Asset[i].Asset, futuresBalance(resp.Asset[i].MarginBalance, resp.Asset[i].Available))
		}
	default:
		return nil, time.Time{}, fmt.Errorf("%w %v", asset.ErrNotSupported, assetType)
	}
	return subAccount, asOf, nil
}

// futuresBalance returns a USDⓈ-M, COIN-M or options margin asset's balance from its wallet, or account, balance and its
// available balance. Unrealised profit can lift the available balance above the wallet balance, which holds nothing
func futuresBalance(walletBalance, availableBalance types.Number) accounts.Balance {
	total, free := walletBalance.Float64(), availableBalance.Float64()
	return accounts.Balance{
		Total: total,
		Hold:  max(total-free, 0),
		Free:  free,
	}
}

// GetAccountFundingHistory returns the deposits and withdrawals of the last 90 days, the window Binance returns by
// default
func (e *Exchange) GetAccountFundingHistory(ctx context.Context) ([]exchange.FundingHistory, error) {
	ctx = e.signingContext(ctx)
	deposits, err := e.allDeposits(ctx)
	if err != nil {
		return nil, err
	}
	withdrawals, err := e.allWithdrawals(ctx, currency.EMPTYCODE)
	if err != nil {
		return nil, err
	}
	resp := make([]exchange.FundingHistory, 0, len(deposits)+len(withdrawals))
	for i := range deposits {
		resp = append(resp, exchange.FundingHistory{
			ExchangeName:      e.Name,
			Status:            depositStatusString(deposits[i].Status),
			TransferID:        deposits[i].ID,
			Timestamp:         deposits[i].InsertTime.Time(),
			Currency:          deposits[i].Coin.String(),
			Amount:            deposits[i].Amount.Float64(),
			TransferType:      "deposit",
			CryptoToAddress:   deposits[i].Address,
			CryptoFromAddress: deposits[i].SourceAddress,
			CryptoTxID:        deposits[i].TxID,
			CryptoChain:       deposits[i].Network,
		})
	}
	for i := range withdrawals {
		resp = append(resp, exchange.FundingHistory{
			ExchangeName:    e.Name,
			Status:          withdrawalStatusString(withdrawals[i].Status),
			TransferID:      withdrawals[i].ID,
			Description:     withdrawals[i].Info,
			Timestamp:       withdrawals[i].ApplyTime.Time(),
			Currency:        withdrawals[i].Coin.String(),
			Amount:          withdrawals[i].Amount.Float64(),
			Fee:             withdrawals[i].TransactionFee.Float64(),
			TransferType:    "withdrawal",
			CryptoToAddress: withdrawals[i].Address,
			CryptoTxID:      withdrawals[i].TxID,
			CryptoChain:     withdrawals[i].Network,
		})
	}
	return resp, nil
}

// GetWithdrawalsHistory returns the withdrawals of a currency, or of every currency when it is empty, from the last 90
// days, the window Binance returns by default
func (e *Exchange) GetWithdrawalsHistory(ctx context.Context, c currency.Code, _ asset.Item) ([]exchange.WithdrawalHistory, error) {
	ctx = e.signingContext(ctx)
	withdrawals, err := e.allWithdrawals(ctx, c)
	if err != nil {
		return nil, err
	}
	resp := make([]exchange.WithdrawalHistory, len(withdrawals))
	for i := range withdrawals {
		resp[i] = exchange.WithdrawalHistory{
			Status:          withdrawalStatusString(withdrawals[i].Status),
			TransferID:      withdrawals[i].ID,
			Description:     withdrawals[i].Info,
			Timestamp:       withdrawals[i].ApplyTime.Time(),
			Currency:        withdrawals[i].Coin.String(),
			Amount:          withdrawals[i].Amount.Float64(),
			Fee:             withdrawals[i].TransactionFee.Float64(),
			TransferType:    "withdrawal",
			CryptoToAddress: withdrawals[i].Address,
			CryptoTxID:      withdrawals[i].TxID,
			CryptoChain:     withdrawals[i].Network,
		}
	}
	return resp, nil
}

// fundingHistoryPageLimit is the most deposit or withdrawal records one request returns
const fundingHistoryPageLimit = 1000

// pagedFundingHistory returns the records of a deposit or withdrawal history, requesting pages until one is not full. A
// record added between two requests can move others on to the next page, so a record listed again is returned once, as
// last listed, and one without an ID, which cannot be told from another, is kept
func pagedFundingHistory[T any](fetch func(offset uint64) ([]T, error), idOf func(*T) string) ([]T, error) {
	var records []T
	indexes := make(map[string]int)
	for offset := uint64(0); ; offset += fundingHistoryPageLimit {
		page, err := fetch(offset)
		if err != nil {
			return nil, err
		}
		for i := range page {
			id := idOf(&page[i])
			if index, ok := indexes[id]; ok && id != "" {
				records[index] = page[i]
				continue
			}
			indexes[id] = len(records)
			records = append(records, page[i])
		}
		if len(page) < fundingHistoryPageLimit {
			return records, nil
		}
	}
}

// allDeposits returns the deposits of the default window with their source addresses
func (e *Exchange) allDeposits(ctx context.Context) ([]DepositRecordResponse, error) {
	return pagedFundingHistory(func(offset uint64) ([]DepositRecordResponse, error) {
		return e.DepositHistory(ctx, &DepositHistoryRequest{IncludeSource: true, Offset: offset, Limit: fundingHistoryPageLimit})
	}, func(d *DepositRecordResponse) string { return d.ID })
}

// allWithdrawals returns the withdrawals of a coin, or of every coin, in the default window
func (e *Exchange) allWithdrawals(ctx context.Context, coin currency.Code) ([]WithdrawalRecordResponse, error) {
	return pagedFundingHistory(func(offset uint64) ([]WithdrawalRecordResponse, error) {
		return e.WithdrawHistory(ctx, &WithdrawHistoryRequest{Coin: coin, Offset: offset, Limit: fundingHistoryPageLimit})
	}, func(w *WithdrawalRecordResponse) string { return w.ID })
}

// depositStatusString returns the documented name of a deposit status, or the code of an undocumented one
func depositStatusString(status uint64) string {
	switch status {
	case 0:
		return "Pending"
	case 1:
		return "Success"
	case 2:
		return "Rejected"
	case 6:
		return "Credited but cannot withdraw"
	case 7:
		return "Wrong deposit"
	case 8:
		return "Waiting user confirm"
	default:
		return strconv.FormatUint(status, 10)
	}
}

// withdrawalStatusString returns the documented name of a withdrawal status, or the code of an undocumented one
func withdrawalStatusString(status uint64) string {
	switch status {
	case 0:
		return "Email sent"
	case 1:
		return "Cancelled"
	case 2:
		return "Awaiting approval"
	case 3:
		return "Rejected"
	case 4:
		return "Processing"
	case 6:
		return "Completed"
	case 7:
		return "Pending top-up"
	default:
		return strconv.FormatUint(status, 10)
	}
}

// GetRecentTrades returns the most recent trades for a currency and asset
func (e *Exchange) GetRecentTrades(ctx context.Context, p currency.Pair, a asset.Item) ([]trade.Data, error) {
	var resp []trade.Data
	switch a {
	case asset.Spot, asset.Margin:
		trades, err := e.GetMostRecentTrades(ctx, &RecentTradeRequest{Symbol: p, Limit: 1000})
		if err != nil {
			return nil, err
		}
		resp = make([]trade.Data, 0, len(trades))
		for _, t := range trades {
			resp = append(resp, trade.Data{
				TID:          strconv.FormatUint(t.ID, 10),
				Exchange:     e.Name,
				CurrencyPair: p,
				AssetType:    a,
				Side:         tradeTakerSide(t.IsBuyerMaker),
				Price:        t.Price.Float64(),
				Amount:       t.Quantity.Float64(),
				Timestamp:    t.Time.Time(),
			})
		}
	case asset.USDTMarginedFutures:
		trades, err := e.USDTMarginedFuturesRecentTrades(ctx, p, 1000)
		if err != nil {
			return nil, err
		}
		resp = make([]trade.Data, 0, len(trades))
		for i := range trades {
			resp = append(resp, trade.Data{
				TID:          strconv.FormatUint(trades[i].ID, 10),
				Exchange:     e.Name,
				CurrencyPair: p,
				AssetType:    a,
				Side:         tradeTakerSide(trades[i].IsBuyerMaker),
				Price:        trades[i].Price.Float64(),
				Amount:       trades[i].Quantity.Float64(),
				Timestamp:    trades[i].Time.Time(),
			})
		}
	case asset.CoinMarginedFutures:
		trades, err := e.GetCoinMarginedFuturesPublicTrades(ctx, p, 1000)
		if err != nil {
			return nil, err
		}
		resp = make([]trade.Data, 0, len(trades))
		for i := range trades {
			// The amount counts contracts, as the trade stream, klines and tickers do
			resp = append(resp, trade.Data{
				TID:          strconv.FormatUint(trades[i].ID, 10),
				Exchange:     e.Name,
				CurrencyPair: p,
				AssetType:    a,
				Side:         tradeTakerSide(trades[i].IsBuyerMaker),
				Price:        trades[i].Price.Float64(),
				Amount:       trades[i].QuantityInContracts.Float64(),
				Timestamp:    trades[i].Time.Time(),
			})
		}
	case asset.Options:
		trades, err := e.GetEOptionsRecentTrades(ctx, p, 500)
		if err != nil {
			return nil, err
		}
		resp = make([]trade.Data, 0, len(trades))
		for i := range trades {
			var side order.Side
			switch trades[i].Side {
			case 1:
				side = order.Buy
			case -1:
				side = order.Sell
			default:
				log.Warnf(log.ExchangeSys, "%s skipping %s trade %d with unknown side %d", e.Name, a, trades[i].TradeID, trades[i].Side)
				continue
			}
			// The trade ID matches the trade stream's; both are counted per symbol
			resp = append(resp, trade.Data{
				TID:          strconv.FormatUint(trades[i].TradeID, 10),
				Exchange:     e.Name,
				CurrencyPair: p,
				AssetType:    a,
				Side:         side,
				Price:        trades[i].Price.Float64(),
				Amount:       trades[i].Quantity.Float64(),
				Timestamp:    trades[i].Time.Time(),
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

// tradeTakerSide returns the side of a trade's taker, which sold when the buyer made the market
func tradeTakerSide(isBuyerMaker bool) order.Side {
	if isBuyerMaker {
		return order.Sell
	}
	return order.Buy
}

// GetHistoricTrades returns historic trade data within the timeframe provided
func (e *Exchange) GetHistoricTrades(ctx context.Context, p currency.Pair, a asset.Item, from, to time.Time) ([]trade.Data, error) {
	if a != asset.Spot && a != asset.Margin {
		return nil, fmt.Errorf("%w %q", asset.ErrNotSupported, a)
	}
	// A limit no window reaches pages through the aggregate trades until the end of the window
	trades, err := e.GetAggregatedTrades(ctx, &AggregatedTradeRequest{
		Symbol:    p,
		StartTime: from,
		EndTime:   to,
		Limit:     math.MaxUint64,
	})
	if err != nil {
		return nil, fmt.Errorf("error fetching %s aggregate trades: %w", p, err)
	}
	resp := make([]trade.Data, len(trades))
	for i, t := range trades {
		resp[i] = trade.Data{
			TID:          strconv.FormatUint(t.AggregateTradeID, 10),
			Exchange:     e.Name,
			CurrencyPair: p,
			AssetType:    a,
			Side:         tradeTakerSide(t.IsBuyerMaker),
			Price:        t.Price.Float64(),
			Amount:       t.Quantity.Float64(),
			Timestamp:    t.Timestamp.Time(),
		}
	}
	return resp, nil
}

var (
	errInvalidOrderID                 = errors.New("invalid order ID")
	errAmbiguousOrderID               = errors.New("ID names both an order and an algo order")
	errAmbiguousOrderListID           = errors.New("ID names both an order and an order list")
	errOrderListIDRequiresOCOType     = errors.New("an order list ID pages order lists, which only the OCO type lists")
	errUntaggedLookupFailed           = errors.New("cannot look up which kind of order the ID names")
	errTriggerPriceRequired           = errors.New("trigger price is required")
	errTrailingStopPercentageRequired = errors.New("trailing stop orders need a percentage tracking value, their callback rate")
	errBatchCancelResultMissing       = errors.New("cancellation result missing from the reply")
)

// batchCancelLimit is the most orders the derivatives Cancel Multiple Orders endpoints cancel in one request
const batchCancelLimit = 10

// canUseWebsocketAPIForOrders reports whether authenticated spot order requests can go through the WebSocket API. They
// can't go through the default one, the live venue's, once a caller has moved REST to another venue after Setup, such
// as a testnet
func (e *Exchange) canUseWebsocketAPIForOrders() bool {
	conn, release, err := e.acquireWebsocketAPIConnection()
	if err != nil {
		return false
	}
	defer release()
	restURL, err := e.API.Endpoints.GetURL(exchange.RestSpotSupplementary)
	return err == nil && servesRESTVenue(conn.GetURL(), restURL) && e.Websocket.CanUseAuthenticatedWebsocketForWrapper()
}

// logOrderIssue logs a value of an order that could not be converted, which leaves that value unset: a listing still
// returns the order, and a placement or modification that Binance accepted is not reported as failed
func (e *Exchange) logOrderIssue(a asset.Item, orderID string, err error) {
	log.Warnf(log.ExchangeSys, "%s %s order %s: %v", e.Name, a, orderID, err)
}

// parseOrderID converts an order ID into Binance's numeric form; an empty ID is 0, which the endpoints leave out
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

// algoOrderIDPrefix starts the order ID of each USDⓈ-M and COIN-M algo (conditional) order, as Binance numbers algo
// orders apart from its other orders, so that an ID says which of the two it names
const algoOrderIDPrefix = "algo-"

// algoOrderID returns the order ID of the algo order with ID algoID
func algoOrderID(algoID string) string {
	return algoOrderIDPrefix + algoID
}

// cutAlgoOrderID returns the algo ID an algo order's order ID holds, and whether orderID is an algo order's
func cutAlgoOrderID(orderID string) (algoID string, isAlgo bool) {
	return strings.CutPrefix(orderID, algoOrderIDPrefix)
}

// formatAlgoOrderID returns the order ID of the USDⓈ-M or COIN-M algo order with ID algoID
func formatAlgoOrderID(algoID uint64) string {
	return algoOrderID(strconv.FormatUint(algoID, 10))
}

// parseFuturesOrderID converts a USDⓈ-M or COIN-M order ID into Binance's numeric form, an algo order's into its algo
// ID, and reports whether it is an algo order's
func parseFuturesOrderID(orderID string) (id uint64, isAlgo bool, err error) {
	algoID, isAlgo := cutAlgoOrderID(orderID)
	if !isAlgo {
		id, err = parseOrderID(orderID)
		return id, false, err
	}
	if id, err = strconv.ParseUint(algoID, 10, 64); err != nil {
		return 0, true, fmt.Errorf("%w %q: %w", errInvalidOrderID, orderID, err)
	}
	return id, true, nil
}

// orderListIDPrefix starts the order ID of each spot and margin OCO order list, as Binance numbers order lists apart
// from orders, so that an ID says which of the two it names
const orderListIDPrefix = "list-"

// formatOrderListID returns the order ID of the spot or margin OCO order list with ID orderListID
func formatOrderListID(orderListID uint64) string {
	return orderListIDPrefix + strconv.FormatUint(orderListID, 10)
}

// parseSpotOrderID converts a spot or margin order ID into Binance's numeric form, an OCO order list's into its order
// list ID, and reports whether it is an order list's
func parseSpotOrderID(orderID string) (id uint64, isList bool, err error) {
	listID, isList := strings.CutPrefix(orderID, orderListIDPrefix)
	if !isList {
		id, err = parseOrderID(orderID)
		return id, false, err
	}
	if id, err = strconv.ParseUint(listID, 10, 64); err != nil {
		return 0, true, fmt.Errorf("%w %q: %w", errInvalidOrderID, orderID, err)
	}
	return id, true, nil
}

// remainingAmount returns an order's unfilled amount, in decimal arithmetic so it is as exact as Binance's amounts
func remainingAmount(original, executed types.Number) float64 {
	return original.Decimal().Sub(executed.Decimal()).InexactFloat64()
}

// spotRemainingAmount returns a spot or margin order's quantity that neither executed nor was taken off it by self-trade
// prevention (STP), never less than zero; while the order is open, that is what can still execute
func spotRemainingAmount(original, executed, prevented types.Number) float64 {
	remaining := original.Decimal().Sub(executed.Decimal())
	if prevented != 0 {
		remaining = remaining.Sub(prevented.Decimal())
	}
	return max(remaining.InexactFloat64(), 0)
}

// averagePrice returns the average price of an order's fills from the quote amount and quantity they total, in decimal
// arithmetic so it is as exact as Binance's amounts
func averagePrice(cumulativeQuote, executed types.Number) float64 {
	if executed <= 0 {
		return 0
	}
	quantity := executed.Decimal()
	if quantity.IsZero() {
		// The udecimal_on build holds a quantity below 1e-19 as 0
		return 0
	}
	return cumulativeQuote.Decimal().Div(quantity).InexactFloat64()
}

// Order type values that Binance's spot and derivatives products share
const (
	limitOrderType        = OrderTypeLimit
	marketOrderType       = OrderTypeMarket
	takeProfitOrderType   = OrderTypeTakeProfit
	trailingStopOrderType = OrderTypeTrailingStopMarket
)

// limitMakerOrderType is the post only order type of Binance's spot and margin products
const limitMakerOrderType = OrderTypeLimitMaker

// orderSideString returns the side Binance takes for an order's direction
func orderSideString(side order.Side) (Side, error) {
	switch {
	case side.IsLong():
		return SideBuy, nil
	case side.IsShort():
		return SideSell, nil
	default:
		return "", fmt.Errorf("%w: %s", order.ErrSideIsInvalid, side)
	}
}

// spotOrderTypeString returns the spot and margin order type of t. A post only limit order is a LIMIT_MAKER order,
// Binance's spot post only type
func spotOrderTypeString(t order.Type, tif order.TimeInForce) (OrderType, error) {
	switch t {
	case order.Limit:
		if tif.Is(order.PostOnly) {
			return limitMakerOrderType, nil
		}
		return limitOrderType, nil
	case order.LimitMaker:
		return limitMakerOrderType, nil
	case order.Market:
		return marketOrderType, nil
	case order.StopMarket:
		return "STOP_LOSS", nil
	case order.StopLimit:
		return "STOP_LOSS_LIMIT", nil
	case order.TakeProfitMarket:
		return takeProfitOrderType, nil
	case order.TakeProfitLimit:
		return "TAKE_PROFIT_LIMIT", nil
	default:
		return "", fmt.Errorf("%w: %s", order.ErrUnsupportedOrderType, t)
	}
}

// stringToSpotOrderType converts a spot or margin order type, the inverse of spotOrderTypeString; STOP_LOSS and
// TAKE_PROFIT orders become market orders when they trigger
func stringToSpotOrderType(orderType OrderType) (order.Type, error) {
	switch orderType {
	case limitOrderType:
		return order.Limit, nil
	case marketOrderType:
		return order.Market, nil
	case "STOP_LOSS":
		return order.StopMarket, nil
	case "STOP_LOSS_LIMIT":
		return order.StopLimit, nil
	case takeProfitOrderType:
		return order.TakeProfitMarket, nil
	case "TAKE_PROFIT_LIMIT":
		return order.TakeProfitLimit, nil
	case limitMakerOrderType:
		return order.LimitMaker, nil
	default:
		return order.UnknownType, fmt.Errorf("%w: %q", order.ErrUnrecognisedOrderType, orderType)
	}
}

// futuresOrderTypeString returns the USDⓈ-M and COIN-M order type of t, the inverse of derivativesOrderType: STOP and
// TAKE_PROFIT are Binance's stop and take profit limit orders
func futuresOrderTypeString(t order.Type) (OrderType, error) {
	switch t {
	case order.Limit:
		return limitOrderType, nil
	case order.Market:
		return marketOrderType, nil
	case order.StopLimit:
		return "STOP", nil
	case order.StopMarket:
		return "STOP_MARKET", nil
	case order.TakeProfitLimit:
		return takeProfitOrderType, nil
	case order.TakeProfitMarket:
		return "TAKE_PROFIT_MARKET", nil
	case order.TrailingStop:
		return trailingStopOrderType, nil
	default:
		return "", fmt.Errorf("%w: %s", order.ErrUnsupportedOrderType, t)
	}
}

// resolveTriggerOrderType returns the limit form of a bare stop or take profit order when it has a price and the market
// form otherwise, since Stop and TakeProfit leave open which of Binance's two order types is meant. A negative price
// counts as one, so that a limit order's price check refuses the order rather than it being placed as a market order
func resolveTriggerOrderType(t order.Type, price float64) order.Type {
	switch t {
	case order.Stop:
		if price != 0 {
			return order.StopLimit
		}
		return order.StopMarket
	case order.TakeProfit:
		if price != 0 {
			return order.TakeProfitLimit
		}
		return order.TakeProfitMarket
	default:
		return t
	}
}

// submittedOrderType returns the type an order is placed as: a bare stop or take profit resolves to its limit or market
// form, and a post only spot or margin limit order is placed as LIMIT_MAKER, which every later read reports
func submittedOrderType(s *order.Submit) order.Type {
	t := resolveTriggerOrderType(s.Type, s.Price)
	if t == order.Limit && s.TimeInForce.Is(order.PostOnly) && (s.AssetType == asset.Spot || s.AssetType == asset.Margin) {
		return order.LimitMaker
	}
	return t
}

// isConditionalOrderType reports whether t is a stop, take profit or trailing stop type, which USDⓈ-M and COIN-M place
// as algo orders since Binance moved them off New Order
func isConditionalOrderType(t order.Type) bool {
	switch t {
	case order.Stop, order.StopLimit, order.StopMarket, order.TakeProfit, order.TakeProfitLimit, order.TakeProfitMarket, order.TrailingStop:
		return true
	default:
		return false
	}
}

// timeInForceString returns the time in force a limit priced order on asset a is sent with: GTC unless another is
// requested, post only as USDⓈ-M and COIN-M GTX, and good till day as USDⓈ-M GTD, which GCT's "GTD" string shares
// and which expires at the order's end time
func timeInForceString(a asset.Item, tif order.TimeInForce) (TimeInForce, error) {
	switch tif {
	case order.UnknownTIF, order.GoodTillCancel:
		return "GTC", nil
	case order.ImmediateOrCancel:
		return "IOC", nil
	case order.FillOrKill:
		return "FOK", nil
	case order.PostOnly, order.GoodTillCrossing, order.PostOnly | order.GoodTillCancel, order.PostOnly | order.GoodTillCrossing:
		if a == asset.USDTMarginedFutures || a == asset.CoinMarginedFutures {
			return "GTX", nil
		}
	case order.GoodTillDay:
		if a == asset.USDTMarginedFutures {
			return "GTD", nil
		}
	}
	return "", fmt.Errorf("%w: %s on %s", order.ErrUnsupportedTimeInForce, tif, a)
}

// workingTypeString returns the price a USDⓈ-M or COIN-M conditional order triggers on: the contract price, Binance's
// default, or the mark price
func workingTypeString(t order.PriceType) (WorkingType, error) {
	switch t {
	case order.LastPrice:
		return "", nil
	case order.MarkPrice:
		return "MARK_PRICE", nil
	default:
		return "", fmt.Errorf("%w: %s", order.ErrUnknownPriceType, t)
	}
}

// algoOrderStatus converts a USDⓈ-M or COIN-M algo order's status. A TRIGGERING order is being sent to the matching
// engine and a TRIGGERED one rests there as an order of its own, which carries the fills; FINISHED means that order is
// done
func algoOrderStatus(status string) (order.Status, error) {
	switch status {
	case "NEW":
		return order.New, nil
	case "CANCELED":
		return order.Cancelled, nil
	case "TRIGGERING":
		return order.Pending, nil
	case "TRIGGERED":
		return order.Active, nil
	case "FINISHED":
		return order.Closed, nil
	case "REJECTED":
		return order.Rejected, nil
	case "EXPIRED":
		return order.Expired, nil
	default:
		return order.UnknownStatus, fmt.Errorf("%w: %q", errUnknownOrderStatus, status)
	}
}

// orderListStatus converts an OCO order list's listOrderStatus
func orderListStatus(status string) (order.Status, error) {
	switch status {
	case "EXECUTING":
		return order.Active, nil
	case "ALL_DONE":
		return order.Closed, nil
	case "REJECT":
		return order.Rejected, nil
	default:
		return order.UnknownStatus, fmt.Errorf("%w: %q", errUnknownOrderStatus, status)
	}
}

// spotOrderValues holds the values a spot or margin order is sent with, whichever route places it
type spotOrderValues struct {
	side                                           Side
	orderType                                      OrderType
	timeInForce                                    TimeInForce
	price, stopPrice, quantity, quoteOrderQuantity float64
}

// newSpotOrderValues works out the values of a spot or margin order. Only limit priced types take a price and a time
// in force, stop and take profit types trigger at TriggerPrice, and a market order without an amount spends or
// receives QuoteAmount
func newSpotOrderValues(s *order.Submit) (*spotOrderValues, error) {
	side, err := orderSideString(s.Side)
	if err != nil {
		return nil, err
	}
	orderType, err := spotOrderTypeString(resolveTriggerOrderType(s.Type, s.Price), s.TimeInForce)
	if err != nil {
		return nil, err
	}
	if err := checkUntimedSpotTimeInForce(orderType, s.TimeInForce); err != nil {
		return nil, err
	}
	v := &spotOrderValues{side: side, orderType: orderType}
	switch orderType {
	case limitOrderType, "STOP_LOSS_LIMIT", "TAKE_PROFIT_LIMIT":
		if v.timeInForce, err = timeInForceString(asset.Spot, s.TimeInForce); err != nil {
			return nil, err
		}
		fallthrough
	case limitMakerOrderType:
		if s.Price <= 0 {
			return nil, order.ErrPriceMustBeSetIfLimitOrder
		}
		v.price = s.Price
	}
	switch orderType {
	case "STOP_LOSS", "STOP_LOSS_LIMIT", takeProfitOrderType, "TAKE_PROFIT_LIMIT":
		if s.TriggerPrice <= 0 {
			return nil, errTriggerPriceRequired
		}
		v.stopPrice = s.TriggerPrice
	}
	if orderType == marketOrderType && s.Amount == 0 {
		v.quoteOrderQuantity = s.QuoteAmount
	} else {
		v.quantity = s.Amount
	}
	if v.quantity <= 0 && v.quoteOrderQuantity <= 0 {
		return nil, fmt.Errorf("%w: %s orders take a base amount", order.ErrAmountIsInvalid, orderType)
	}
	return v, nil
}

// checkUntimedSpotTimeInForce refuses a time in force that a spot or margin order of a type Binance takes without one
// would not keep, as it goes unsent: a LIMIT_MAKER order rests until it is cancelled, and only as a maker, a STOP_LOSS
// or TAKE_PROFIT order waits until it is cancelled or triggers a market order, and a MARKET order expires what it
// cannot fill at once, as an IOC order does. A MARKET order also takes GTC, as Binance reports market orders with it
// and their order details carry it
func checkUntimedSpotTimeInForce(orderType OrderType, tif order.TimeInForce) error {
	accepted := order.GoodTillCancel
	switch orderType {
	case limitMakerOrderType:
		accepted |= order.PostOnly
	case marketOrderType:
		accepted |= order.ImmediateOrCancel
	case "STOP_LOSS", takeProfitOrderType:
	default:
		return nil
	}
	if tif&^accepted != 0 {
		return fmt.Errorf("%w: %s on %s orders", order.ErrUnsupportedTimeInForce, tif, orderType)
	}
	return nil
}

// checkUntimedFuturesTimeInForce refuses a time in force that a USDⓈ-M or COIN-M order sent without one would not keep,
// as checkUntimedSpotTimeInForce does on spot: a MARKET order expires what it cannot fill at once, and a STOP_MARKET,
// TAKE_PROFIT_MARKET or TRAILING_STOP_MARKET order waits until it is cancelled or triggers a market order
func checkUntimedFuturesTimeInForce(orderType OrderType, tif order.TimeInForce) error {
	accepted := order.GoodTillCancel
	if orderType == marketOrderType {
		accepted |= order.ImmediateOrCancel
	}
	if tif&^accepted != 0 {
		return fmt.Errorf("%w: %s on %s orders", order.ErrUnsupportedTimeInForce, tif, orderType)
	}
	return nil
}

// spotOneCancelsTheOtherLegs holds the side and the two orders of an OCO order list
type spotOneCancelsTheOtherLegs struct {
	side                 Side
	limitMaker, stopLoss OneCancelsTheOtherOrderListLeg
}

// newSpotOneCancelsTheOtherLegs works out an OCO order list's LIMIT_MAKER order at Price and its STOP_LOSS order
// triggered at TriggerPrice, which is a STOP_LOSS_LIMIT order when the stop loss risk management mode has a limit
// price. ClientOrderID identifies the list, so Binance names the legs: deriving their IDs from it could exceed
// Binance's 36 character limit, and their order list ID ties them to the list anyway
func newSpotOneCancelsTheOtherLegs(s *order.Submit) (*spotOneCancelsTheOtherLegs, error) {
	side, err := orderSideString(s.Side)
	if err != nil {
		return nil, err
	}
	if s.Price <= 0 {
		return nil, order.ErrPriceMustBeSetIfLimitOrder
	}
	if s.TriggerPrice <= 0 {
		return nil, errTriggerPriceRequired
	}
	legs := &spotOneCancelsTheOtherLegs{
		side:       side,
		limitMaker: OneCancelsTheOtherOrderListLeg{Type: limitMakerOrderType, Price: s.Price},
		stopLoss:   OneCancelsTheOtherOrderListLeg{Type: "STOP_LOSS", StopPrice: s.TriggerPrice},
	}
	if limitPrice := s.RiskManagementModes.StopLoss.LimitPrice; limitPrice != 0 {
		legs.stopLoss.Type = "STOP_LOSS_LIMIT"
		legs.stopLoss.Price = limitPrice
		// The limit maker order is post only by type, so the time in force can only be the stop limit order's
		if legs.stopLoss.TimeInForce, err = timeInForceString(asset.Spot, s.TimeInForce&^order.PostOnly); err != nil {
			return nil, err
		}
	} else if s.TimeInForce&^(order.GoodTillCancel|order.PostOnly) != 0 {
		// Neither the limit maker order nor the stop loss order takes a time in force, so the list's would go unsent
		return nil, fmt.Errorf("%w: %s on OCO order lists without a stop limit order", order.ErrUnsupportedTimeInForce, s.TimeInForce)
	}
	return legs, nil
}

// marginSideEffect returns the side effect a margin order is placed with: AutoBorrow borrows what the order needs and
// AutoRepay repays debt with what it receives
func marginSideEffect(s *order.Submit) SideEffectType {
	switch {
	case s.AutoBorrow && s.AutoRepay:
		return "AUTO_BORROW_REPAY"
	case s.AutoBorrow:
		return "MARGIN_BUY"
	case s.AutoRepay:
		return "AUTO_REPAY"
	default:
		return ""
	}
}

// futuresPositionSide returns the position side and reduce only flag a futures order is sent with. Buy and Sell
// orders trade the one-way position. Long and Short orders follow the account's position mode, cached for them: in
// Hedge Mode they trade the position of their direction, or with ReduceOnly the other one, which Binance takes as the
// position side since it rejects reduceOnly in Hedge Mode. COIN-M has the USDⓈ-M position mode, which Binance has kept
// both products on since 2026-04-14
func (e *Exchange) futuresPositionSide(ctx context.Context, s *order.Submit) (positionSide PositionSide, reduceOnly bool, err error) {
	if s.Side != order.Long && s.Side != order.Short {
		return "", s.ReduceOnly, nil
	}
	hedgeMode, err := e.positionMode(ctx)
	if err != nil {
		return "", false, err
	}
	if !hedgeMode {
		return "", s.ReduceOnly, nil
	}
	if (s.Side == order.Long) != s.ReduceOnly {
		return "LONG", false, nil
	}
	return "SHORT", false, nil
}

// SubmitOrder submits a new order. Stop and take profit orders trigger at TriggerPrice, and a bare Stop or TakeProfit
// is placed as the limit type when Price is set and the market type otherwise; USDⓈ-M and COIN-M place them, and
// trailing stops, as algo orders identified by their algo ID, a trailing stop with its percentage tracking value as
// the callback rate. Futures Buy and Sell orders trade the one-way position, while Long and Short orders follow the
// account's position mode: in Hedge Mode they trade the position of their direction, or with ReduceOnly the other
// one. An OCO order list is a limit maker order at Price and a stop loss order triggered at TriggerPrice, a stop limit
// order when RiskManagementModes.StopLoss has a limit price, and is identified by its order list ID. The settings
// checkSubmitSettings lists are refused, as the order would be placed without them
func (e *Exchange) SubmitOrder(ctx context.Context, s *order.Submit) (*order.SubmitResponse, error) {
	if err := s.Validate(e.GetTradingRequirements()); err != nil {
		return nil, err
	}
	if s.Leverage != 0 && s.Leverage != 1 {
		return nil, fmt.Errorf("%w received '%v'", order.ErrSubmitLeverageNotSupported, s.Leverage)
	}
	if err := checkSubmitType(s); err != nil {
		return nil, err
	}
	if err := checkSubmitSettings(s); err != nil {
		return nil, err
	}
	if t := submittedOrderType(s); t != s.Type {
		// The response reports the type placed, which the order store and type filters match exactly
		resolved := *s
		resolved.Type = t
		s = &resolved
	}
	resp, err := e.submitResolvedOrder(ctx, s)
	if err != nil {
		return nil, err
	}
	if placesPostOnly(s) {
		// Reads of a post only order that Binance flags as such report it as post only, whichever post only time in force
		// it was asked for
		resp.TimeInForce = order.PostOnly
	}
	return resp, nil
}

// checkSubmitType returns an error for an asset without orders here or a type its orders do not take. SubmitOrder asks
// it before checkSubmitSettings, which would refuse such an order for a setting it needs, such as the trigger price of
// a Trigger order, and so hide that it can't be placed at all
func checkSubmitType(s *order.Submit) error {
	t := submittedOrderType(s)
	var err error
	switch s.AssetType {
	case asset.Spot, asset.Margin:
		if t != order.OCO {
			_, err = spotOrderTypeString(t, s.TimeInForce)
		}
	case asset.USDTMarginedFutures, asset.CoinMarginedFutures:
		_, err = futuresOrderTypeString(t)
	case asset.Options:
		if s.Type != order.Limit {
			err = fmt.Errorf("%w: %s on %s", order.ErrUnsupportedOrderType, s.Type, s.AssetType)
		}
	default:
		err = fmt.Errorf("%w: %s", asset.ErrNotSupported, s.AssetType)
	}
	return err
}

// checkSubmitSettings returns an error for a setting the order would be placed without: a margin type its asset's
// orders do not take, a take profit, stop loss or stop entry, though an OCO order list may enable its stop loss and
// give its limit price, a slippage tolerance, a quote amount beside an amount, a trigger price for a type without one,
// an end time for an order that could rest past it, as only a good till day order ends at one, on spot and margin
// reduce only and a trigger on another price than the last, and a rising trigger for a stop loss or take profit order
// that triggers as the price falls
func checkSubmitSettings(s *order.Submit) error {
	modes := s.RiskManagementModes
	if s.Type == order.OCO {
		modes.StopLoss.Enabled, modes.StopLoss.LimitPrice = false, 0
	}
	isSpotOrMargin := s.AssetType == asset.Spot || s.AssetType == asset.Margin
	triggersOnFall := s.Side.IsShort() && (s.Type.Is(order.Stop) || s.Type == order.OCO) || s.Side.IsLong() && s.Type.Is(order.TakeProfit)
	neverRests := s.Type == order.Market || s.Type == order.Limit && (s.TimeInForce.Is(order.ImmediateOrCancel) || s.TimeInForce.Is(order.FillOrKill))
	var setting string
	switch {
	case !takesMarginType(s.AssetType, s.MarginType):
		return fmt.Errorf("%w: %s on %s orders", margin.ErrMarginTypeUnsupported, s.MarginType, s.AssetType)
	case modes != (order.RiskManagementModes{}):
		setting = "take profit, stop loss or stop entry"
	case s.SlippageTolerance != 0:
		setting = "slippage tolerance"
	case s.Amount != 0 && s.QuoteAmount != 0:
		setting = "both an amount and a quote amount"
	case s.TriggerPrice != 0 && s.Type != order.OCO && !isConditionalOrderType(s.Type):
		// The order would be live at once
		setting = "trigger price for an order type without one"
	case !s.EndTime.IsZero() && !neverRests && !s.TimeInForce.Is(order.GoodTillDay):
		setting = "an end time without good till day"
	case isSpotOrMargin && s.ReduceOnly:
		setting = "reduce only"
	case isSpotOrMargin && s.TriggerPrice != 0 && s.TriggerPriceType != order.LastPrice:
		setting = "trigger price type " + s.TriggerPriceType.String()
	case triggersOnFall && s.StopDirection == order.StopUp:
		// StopDown is the zero value, so the opposite can't be told from a direction left unset
		setting = "a rising trigger on a sell stop, sell OCO or buy take profit"
	default:
		return nil
	}
	return fmt.Errorf("%w: %s on %s orders", common.ErrFunctionNotSupported, setting, s.AssetType)
}

// takesMarginType reports whether an asset's orders can be placed or cancelled by a margin type, and margin orders
// listed by one: margin orders by cross or isolated margin, and spot orders by cash, as they always trade. The orders
// of a USDⓈ-M or COIN-M contract follow the margin type SetMarginType sets for it
func takesMarginType(a asset.Item, t margin.Type) bool {
	switch t {
	case margin.Unset:
		return true
	case margin.NoMargin:
		return a == asset.Spot
	case margin.Multi, margin.Isolated:
		return a == asset.Margin
	default:
		return false
	}
}

// placesPostOnly reports whether a submission resolved to the type it is placed as goes out as a post only order: a
// LIMIT_MAKER order on spot and margin, a limit priced order with the GTX time in force on USDⓈ-M and COIN-M, and a
// limit order with the postOnly flag on options
func placesPostOnly(s *order.Submit) bool {
	switch s.AssetType {
	case asset.Spot, asset.Margin:
		return s.Type == order.LimitMaker
	case asset.USDTMarginedFutures, asset.CoinMarginedFutures:
		switch s.Type {
		case order.Limit, order.StopLimit, order.TakeProfitLimit:
			tif, err := timeInForceString(s.AssetType, s.TimeInForce)
			return err == nil && tif == "GTX"
		}
	case asset.Options:
		return s.Type == order.Limit && (s.TimeInForce.Is(order.PostOnly) || s.TimeInForce.Is(order.GoodTillCrossing))
	}
	return false
}

// submitResolvedOrder places a submission resolved to the type it is placed as through its asset's route
func (e *Exchange) submitResolvedOrder(ctx context.Context, s *order.Submit) (*order.SubmitResponse, error) {
	ctx = e.signingContext(ctx)
	switch s.AssetType {
	case asset.Spot:
		if s.Type == order.OCO {
			return e.submitSpotOneCancelsTheOtherOrder(ctx, s)
		}
		return e.submitSpotOrder(ctx, s)
	case asset.Margin:
		if s.Type == order.OCO {
			return e.submitMarginOneCancelsTheOtherOrder(ctx, s)
		}
		return e.submitMarginOrder(ctx, s)
	case asset.USDTMarginedFutures:
		return e.submitUSDTMarginedOrder(ctx, s)
	case asset.CoinMarginedFutures:
		return e.submitCoinMarginedOrder(ctx, s)
	case asset.Options:
		return e.submitOptionsOrder(ctx, s)
	default:
		return nil, fmt.Errorf("%w: %s", asset.ErrNotSupported, s.AssetType)
	}
}

// submitSpotOrder places a spot order through the WebSocket API when it can be used for orders, and REST otherwise.
// Both routes ask for the FULL reply, which reports the order's status and fills
func (e *Exchange) submitSpotOrder(ctx context.Context, s *order.Submit) (*order.SubmitResponse, error) {
	v, err := newSpotOrderValues(s)
	if err != nil {
		return nil, err
	}
	if e.canUseWebsocketAPIForOrders() {
		return e.submitSpotOrderWebsocket(ctx, s, v)
	}
	placed, err := e.NewOrder(ctx, &NewOrderRequest{
		Symbol:               s.Pair,
		Side:                 v.side,
		Type:                 v.orderType,
		TimeInForce:          v.timeInForce,
		Quantity:             v.quantity,
		QuoteOrderQuantity:   v.quoteOrderQuantity,
		Price:                v.price,
		NewClientOrderID:     s.ClientOrderID,
		StopPrice:            v.stopPrice,
		NewOrderResponseType: "FULL",
	})
	if err != nil {
		return nil, err
	}
	return e.spotSubmitResponse(s, placed)
}

// submitSpotOrderWebsocket places a spot order through the WebSocket API, sending what the REST route sends
func (e *Exchange) submitSpotOrderWebsocket(ctx context.Context, s *order.Submit, v *spotOrderValues) (*order.SubmitResponse, error) {
	placed, err := e.WebsocketPlaceNewOrder(ctx, &WebsocketPlaceOrderRequest{
		Symbol:               s.Pair,
		Side:                 v.side,
		Type:                 v.orderType,
		TimeInForce:          v.timeInForce,
		Price:                v.price,
		Quantity:             v.quantity,
		QuoteOrderQuantity:   v.quoteOrderQuantity,
		NewClientOrderID:     s.ClientOrderID,
		NewOrderResponseType: "FULL",
		StopPrice:            v.stopPrice,
	})
	if err != nil {
		return nil, err
	}
	fills := make([]OrderFill, len(placed.Fills))
	for i := range placed.Fills {
		fills[i] = OrderFill(placed.Fills[i])
	}
	return e.spotSubmitResponse(s, &NewOrderResponse{
		OrderID:                 placed.OrderID,
		ClientOrderID:           placed.ClientOrderID,
		TransactTime:            placed.TransactTime,
		OriginalQuantity:        placed.OriginalQuantity,
		ExecutedQuantity:        placed.ExecutedQuantity,
		CumulativeQuoteQuantity: placed.CumulativeQuoteQuantity,
		Status:                  placed.Status,
		Fills:                   fills,
		PreventedQuantity:       placed.PreventedQuantity,
	})
}

// submitMarginOrder places a margin order
func (e *Exchange) submitMarginOrder(ctx context.Context, s *order.Submit) (*order.SubmitResponse, error) {
	v, err := newSpotOrderValues(s)
	if err != nil {
		return nil, err
	}
	placed, err := e.PostMarginAccountOrder(ctx, &MarginAccountOrderRequest{
		Symbol:               s.Pair,
		IsIsolated:           s.MarginType == margin.Isolated,
		Side:                 v.side,
		OrderType:            v.orderType,
		Quantity:             v.quantity,
		QuoteOrderQuantity:   v.quoteOrderQuantity,
		Price:                v.price,
		StopPrice:            v.stopPrice,
		NewClientOrderID:     s.ClientOrderID,
		NewOrderResponseType: "FULL",
		SideEffectType:       marginSideEffect(s),
		TimeInForce:          v.timeInForce,
	})
	if err != nil {
		return nil, err
	}
	fills := make([]OrderFill, len(placed.Fills))
	for i := range placed.Fills {
		fills[i] = OrderFill(placed.Fills[i])
	}
	resp, err := e.spotSubmitResponse(s, &NewOrderResponse{
		OrderID:                 placed.OrderID,
		ClientOrderID:           placed.ClientOrderID,
		TransactTime:            placed.TransactTime,
		OriginalQuantity:        placed.OriginalQuantity,
		ExecutedQuantity:        placed.ExecutedQuantity,
		CumulativeQuoteQuantity: placed.CumulativeQuoteQuantity,
		Status:                  placed.Status,
		Fills:                   fills,
	})
	if err != nil {
		return nil, err
	}
	resp.BorrowSize = placed.MarginBuyBorrowAmount.Float64()
	return resp, nil
}

// spotSubmitResponse completes a spot or margin submit response with what Binance reports about the placed order
func (e *Exchange) spotSubmitResponse(s *order.Submit, placed *NewOrderResponse) (*order.SubmitResponse, error) {
	resp, err := s.DeriveSubmitResponse(strconv.FormatUint(placed.OrderID, 10))
	if err != nil {
		return nil, err
	}
	resp.ClientOrderID = placed.ClientOrderID
	resp.Date = placed.TransactTime.Time()
	resp.LastUpdated = resp.Date
	if resp.Status, err = stringToOrderStatus(placed.Status); err != nil {
		e.logOrderIssue(s.AssetType, resp.OrderID, err)
	}
	if resp.Amount == 0 {
		// Binance works out the quantity of a market order sized by its quote amount
		resp.Amount = placed.OriginalQuantity.Float64()
	}
	if placed.ExecutedQuantity > 0 && placed.ExecutedQuantity < placed.OriginalQuantity && resp.Status.IsInactive() {
		// A submit response carries no executed amount, so an order Binance finished after executing part of it is
		// reported New for the order manager to settle from a later query
		resp.Status = order.New
	}
	resp.RemainingAmount = spotRemainingAmount(placed.OriginalQuantity, placed.ExecutedQuantity, placed.PreventedQuantity)
	if placed.ExecutedQuantity > 0 {
		resp.Cost = placed.CumulativeQuoteQuantity.Float64()
		resp.AverageExecutedPrice = averagePrice(placed.CumulativeQuoteQuantity, placed.ExecutedQuantity)
	}
	if len(placed.Fills) == 0 {
		return resp, nil
	}
	resp.Trades = make([]order.TradeHistory, len(placed.Fills))
	for i := range placed.Fills {
		resp.Trades[i] = order.TradeHistory{
			Price:     placed.Fills[i].Price.Float64(),
			Amount:    placed.Fills[i].Quantity.Float64(),
			Fee:       placed.Fills[i].Commission.Float64(),
			Exchange:  e.Name,
			TID:       strconv.FormatUint(placed.Fills[i].TradeID, 10),
			Type:      s.Type,
			Side:      s.Side,
			Timestamp: resp.Date,
			FeeAsset:  placed.Fills[i].CommissionAsset.String(),
		}
	}
	return resp, nil
}

// submitSpotOneCancelsTheOtherOrder places an OCO order list through the WebSocket API when it can be used for orders,
// and REST otherwise. A sell's limit maker order rests above the last price and its stop loss order below; a buy's the
// other way round
func (e *Exchange) submitSpotOneCancelsTheOtherOrder(ctx context.Context, s *order.Submit) (*order.SubmitResponse, error) {
	legs, err := newSpotOneCancelsTheOtherLegs(s)
	if err != nil {
		return nil, err
	}
	req := &OneCancelsTheOtherOrderListRequest{
		Symbol:            s.Pair,
		ListClientOrderID: s.ClientOrderID,
		Side:              legs.side,
		Quantity:          s.Amount,
		Above:             legs.limitMaker,
		Below:             legs.stopLoss,
	}
	if legs.side == SideBuy {
		req.Above, req.Below = legs.stopLoss, legs.limitMaker
	}
	if e.canUseWebsocketAPIForOrders() {
		wsList, wsErr := e.WebsocketPlaceOneCancelsTheOtherOrderList(ctx, req)
		if wsErr != nil {
			return nil, wsErr
		}
		return e.orderListSubmitResponse(s, wsList.OrderListID, wsList.ListClientOrderID, wsList.ListOrderStatus, wsList.TransactionTime.Time())
	}
	list, err := e.NewOneCancelsTheOtherOrderList(ctx, req)
	if err != nil {
		return nil, err
	}
	return e.orderListSubmitResponse(s, list.OrderListID, list.ListClientOrderID, list.ListOrderStatus, list.TransactionTime.Time())
}

// submitMarginOneCancelsTheOtherOrder places a margin OCO order list
func (e *Exchange) submitMarginOneCancelsTheOtherOrder(ctx context.Context, s *order.Submit) (*order.SubmitResponse, error) {
	legs, err := newSpotOneCancelsTheOtherLegs(s)
	if err != nil {
		return nil, err
	}
	list, err := e.NewMarginAccountOneCancelsTheOtherOrder(ctx, &MarginOneCancelsTheOtherOrderRequest{
		Symbol:               s.Pair,
		IsIsolated:           s.MarginType == margin.Isolated,
		ListClientOrderID:    s.ClientOrderID,
		Side:                 legs.side,
		Quantity:             s.Amount,
		LimitClientOrderID:   legs.limitMaker.ClientOrderID,
		Price:                legs.limitMaker.Price,
		StopClientOrderID:    legs.stopLoss.ClientOrderID,
		StopPrice:            legs.stopLoss.StopPrice,
		StopLimitPrice:       legs.stopLoss.Price,
		StopLimitTimeInForce: legs.stopLoss.TimeInForce,
		SideEffectType:       marginSideEffect(s),
	})
	if err != nil {
		return nil, err
	}
	resp, err := e.orderListSubmitResponse(s, list.OrderListID, list.ListClientOrderID, list.ListOrderStatus, list.TransactionTime.Time())
	if err != nil {
		return nil, err
	}
	resp.BorrowSize = list.MarginBuyBorrowAmount.Float64()
	return resp, nil
}

// orderListSubmitResponse completes the submit response of an OCO order list, which GCT tracks as one order identified
// by its order list ID, tagged as an order list's
func (e *Exchange) orderListSubmitResponse(s *order.Submit, orderListID uint64, listClientOrderID, listOrderStatus string, transactionTime time.Time) (*order.SubmitResponse, error) {
	resp, err := s.DeriveSubmitResponse(formatOrderListID(orderListID))
	if err != nil {
		return nil, err
	}
	resp.ClientOrderID = listClientOrderID
	resp.Date = transactionTime
	resp.LastUpdated = transactionTime
	if resp.Status, err = orderListStatus(listOrderStatus); err != nil {
		e.logOrderIssue(s.AssetType, resp.OrderID, err)
	}
	return resp, nil
}

// futuresOrderValues holds the values a USDⓈ-M or COIN-M order is sent with
type futuresOrderValues struct {
	side         Side
	positionSide PositionSide
	orderType    OrderType
	timeInForce  TimeInForce
	price        float64
	reduceOnly   bool
	goodTillDate time.Time
}

// newFuturesOrderValues works out the values of a USDⓈ-M or COIN-M order; only limit priced types take a price and a
// time in force, and another type is refused with a time in force it would not keep
func (e *Exchange) newFuturesOrderValues(ctx context.Context, s *order.Submit) (*futuresOrderValues, error) {
	side, err := orderSideString(s.Side)
	if err != nil {
		return nil, err
	}
	orderType, err := futuresOrderTypeString(resolveTriggerOrderType(s.Type, s.Price))
	if err != nil {
		return nil, err
	}
	if s.Amount <= 0 {
		return nil, fmt.Errorf("%w: futures orders take a base amount", order.ErrAmountIsInvalid)
	}
	v := &futuresOrderValues{side: side, orderType: orderType}
	switch orderType {
	case limitOrderType, "STOP", takeProfitOrderType:
		if s.Price <= 0 {
			return nil, order.ErrPriceMustBeSetIfLimitOrder
		}
		v.price = s.Price
		if v.timeInForce, err = timeInForceString(s.AssetType, s.TimeInForce); err != nil {
			return nil, err
		}
		if v.timeInForce == "GTD" {
			if s.EndTime.IsZero() {
				return nil, errGoodTillDateRequired
			}
			v.goodTillDate = s.EndTime
		}
	default:
		if err := checkUntimedFuturesTimeInForce(orderType, s.TimeInForce); err != nil {
			return nil, err
		}
	}
	if v.positionSide, v.reduceOnly, err = e.futuresPositionSide(ctx, s); err != nil {
		return nil, err
	}
	return v, nil
}

// submitFuturesOrder works out a USDⓈ-M or COIN-M order's values and places the order with place. A Long or Short order
// follows the account's cached position mode, which a change made elsewhere leaves stale, so a rejected Long or Short
// order has the mode looked up again for the next order, and one rejected for its position mode is placed once more
func (e *Exchange) submitFuturesOrder(ctx context.Context, s *order.Submit, place func(*futuresOrderValues) (*order.SubmitResponse, error)) (*order.SubmitResponse, error) {
	v, err := e.newFuturesOrderValues(ctx, s)
	if err != nil {
		return nil, err
	}
	resp, err := place(v)
	if err == nil || (s.Side != order.Long && s.Side != order.Short) {
		return resp, err
	}
	e.forgetPositionMode(ctx)
	if !isPositionModeRejection(err) {
		return nil, err
	}
	if v, err = e.newFuturesOrderValues(ctx, s); err != nil {
		return nil, err
	}
	return place(v)
}

// isPositionModeRejection reports whether Binance rejected a futures order, placing nothing, for parameters the
// account's position mode does not take: a position side, or the reduce only flag Hedge Mode refuses
func isPositionModeRejection(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	return apiErr.Code == -4061 || apiErr.Code == -1106 && strings.Contains(strings.ToLower(apiErr.Message), "reduceonly")
}

// submitUSDTMarginedOrder places a USDⓈ-M order. Stop, take profit and trailing stop orders go through the algo order
// endpoints, since New Order rejects them
func (e *Exchange) submitUSDTMarginedOrder(ctx context.Context, s *order.Submit) (*order.SubmitResponse, error) {
	return e.submitFuturesOrder(ctx, s, func(v *futuresOrderValues) (*order.SubmitResponse, error) {
		if isConditionalOrderType(s.Type) {
			return e.submitFuturesAlgoOrder(ctx, s, v)
		}
		placed, err := e.USDTMarginedFuturesNewOrder(ctx, &USDTMarginedFuturesNewOrderRequest{
			Symbol:               s.Pair,
			Side:                 v.side,
			PositionSide:         v.positionSide,
			OrderType:            v.orderType,
			TimeInForce:          v.timeInForce,
			ReduceOnly:           v.reduceOnly,
			Quantity:             s.Amount,
			Price:                v.price,
			NewClientOrderID:     s.ClientOrderID,
			NewOrderResponseType: "RESULT",
			GoodTillDate:         v.goodTillDate,
		})
		if err != nil {
			return nil, err
		}
		return e.futuresSubmitResponse(s, placed.OrderID, placed.ClientOrderID, placed.Status, placed.UpdateTime.Time(), placed.OriginalQuantity, placed.ExecutedQuantity)
	})
}

// submitFuturesAlgoOrder places a USDⓈ-M or COIN-M stop, take profit or trailing stop order as an algo order, which is
// identified by its algo order ID. A trailing stop's callback rate is its percentage tracking value, and its activation
// price, the last price when unset, is TriggerPrice
func (e *Exchange) submitFuturesAlgoOrder(ctx context.Context, s *order.Submit, v *futuresOrderValues) (*order.SubmitResponse, error) {
	req := &USDTMarginedFuturesNewAlgoOrderRequest{
		AlgoType:             "CONDITIONAL",
		Symbol:               s.Pair,
		Side:                 v.side,
		PositionSide:         v.positionSide,
		OrderType:            v.orderType,
		TimeInForce:          v.timeInForce,
		Quantity:             s.Amount,
		Price:                v.price,
		ReduceOnly:           v.reduceOnly,
		ClientAlgoID:         s.ClientOrderID,
		NewOrderResponseType: "RESULT",
		GoodTillDate:         v.goodTillDate,
	}
	if s.Type == order.TrailingStop {
		if s.TrackingMode != order.Percentage {
			return nil, fmt.Errorf("%w: %w", order.ErrUnknownTrackingMode, errTrailingStopPercentageRequired)
		}
		if s.TrackingValue <= 0 {
			return nil, errTrailingStopPercentageRequired
		}
		req.CallbackRate = s.TrackingValue
		req.ActivatePrice = s.TriggerPrice
	} else {
		if s.TriggerPrice <= 0 {
			return nil, errTriggerPriceRequired
		}
		req.TriggerPrice = s.TriggerPrice
	}
	var err error
	if req.WorkingType, err = workingTypeString(s.TriggerPriceType); err != nil {
		return nil, err
	}
	var placed *USDTMarginedFuturesNewAlgoOrderResponse
	if s.AssetType == asset.CoinMarginedFutures {
		placed, err = e.CoinMarginedFuturesNewAlgoOrder(ctx, req)
	} else {
		placed, err = e.USDTMarginedFuturesNewAlgoOrder(ctx, req)
	}
	if err != nil {
		return nil, err
	}
	resp, err := s.DeriveSubmitResponse(formatAlgoOrderID(placed.AlgoID))
	if err != nil {
		return nil, err
	}
	resp.ClientOrderID = placed.ClientAlgoID
	resp.Date = placed.CreateTime.Time()
	resp.LastUpdated = placed.UpdateTime.Time()
	if resp.Status, err = algoOrderStatus(placed.AlgoStatus); err != nil {
		e.logOrderIssue(s.AssetType, resp.OrderID, err)
	}
	return resp, nil
}

// submitCoinMarginedOrder places a COIN-M order. Stop, take profit and trailing stop orders go through the algo order
// endpoints, as on USDⓈ-M: the CM-UM integration moved them there, and New Order rejects them once Binance's announced
// cut-over takes effect
func (e *Exchange) submitCoinMarginedOrder(ctx context.Context, s *order.Submit) (*order.SubmitResponse, error) {
	return e.submitFuturesOrder(ctx, s, func(v *futuresOrderValues) (*order.SubmitResponse, error) {
		if isConditionalOrderType(s.Type) {
			return e.submitFuturesAlgoOrder(ctx, s, v)
		}
		placed, err := e.CoinMarginedFuturesNewOrder(ctx, &CoinMarginedFuturesNewOrderRequest{
			Symbol:               s.Pair,
			Side:                 v.side,
			PositionSide:         v.positionSide,
			OrderType:            v.orderType,
			TimeInForce:          v.timeInForce,
			Quantity:             s.Amount,
			Price:                v.price,
			ReduceOnly:           v.reduceOnly,
			NewClientOrderID:     s.ClientOrderID,
			NewOrderResponseType: "RESULT",
		})
		if err != nil {
			return nil, err
		}
		return e.futuresSubmitResponse(s, placed.OrderID, placed.ClientOrderID, placed.Status, placed.UpdateTime.Time(), placed.OriginalQuantity, placed.ExecutedQuantity)
	})
}

// futuresSubmitResponse completes a USDⓈ-M or COIN-M submit response with what Binance reports about the placed
// order, whose update time is the only time the reply carries
func (e *Exchange) futuresSubmitResponse(s *order.Submit, orderID uint64, clientOrderID, status string, updateTime time.Time, original, executed types.Number) (*order.SubmitResponse, error) {
	resp, err := s.DeriveSubmitResponse(strconv.FormatUint(orderID, 10))
	if err != nil {
		return nil, err
	}
	resp.ClientOrderID = clientOrderID
	resp.Date = updateTime
	resp.LastUpdated = updateTime
	resp.RemainingAmount = remainingAmount(original, executed)
	if resp.Status, err = derivativesOrderStatus(status); err != nil {
		e.logOrderIssue(s.AssetType, resp.OrderID, err)
	}
	reportExecutedPlacementNew(resp, executed)
	return resp, nil
}

// reportExecutedPlacementNew reports a USDⓈ-M, COIN-M or options order Binance finished at placement after executing
// any of it, a filled one included, as New for the order manager to settle from a later query: a submit response
// carries no executed amount, and these replies carry no fills
func reportExecutedPlacementNew(resp *order.SubmitResponse, executed types.Number) {
	if resp.Amount > 0 && executed > 0 && resp.Status.IsInactive() {
		resp.Status = order.New
	}
}

// submitOptionsOrder places an options order, which Binance only takes as a limit order. A post only order is sent
// with the postOnly flag, and its time in force otherwise defaults to GTC
func (e *Exchange) submitOptionsOrder(ctx context.Context, s *order.Submit) (*order.SubmitResponse, error) {
	if err := checkSubmitType(s); err != nil {
		return nil, err
	}
	side, err := orderSideString(s.Side)
	if err != nil {
		return nil, err
	}
	postOnly := s.TimeInForce.Is(order.PostOnly) || s.TimeInForce.Is(order.GoodTillCrossing)
	tif, err := timeInForceString(s.AssetType, s.TimeInForce&^(order.PostOnly|order.GoodTillCrossing))
	if err != nil {
		return nil, err
	}
	placed, err := e.NewOptionsOrder(ctx, &OptionsOrderRequest{
		Symbol:               s.Pair,
		Side:                 side,
		OrderType:            limitOrderType,
		Quantity:             s.Amount,
		Price:                s.Price,
		TimeInForce:          tif,
		ReduceOnly:           s.ReduceOnly,
		PostOnly:             postOnly,
		NewOrderResponseType: "RESULT",
		ClientOrderID:        s.ClientOrderID,
	})
	if err != nil {
		return nil, err
	}
	resp, err := s.DeriveSubmitResponse(strconv.FormatUint(placed.OrderID, 10))
	if err != nil {
		return nil, err
	}
	resp.ClientOrderID = placed.ClientOrderID
	resp.Date = placed.CreateTime.Time()
	resp.LastUpdated = placed.UpdateTime.Time()
	resp.RemainingAmount = remainingAmount(placed.Quantity, placed.ExecutedQuantity)
	resp.AverageExecutedPrice = placed.AveragePrice.Float64()
	resp.Fee = placed.Fee.Float64()
	resp.FeeAsset = placed.QuoteAsset
	if resp.Status, err = derivativesOrderStatus(placed.Status); err != nil {
		e.logOrderIssue(s.AssetType, resp.OrderID, err)
	}
	reportExecutedPlacementNew(resp, placed.ExecutedQuantity)
	return resp, nil
}

// ModifyOrder modifies a USDⓈ-M or COIN-M limit order's price and amount, which Binance modifies in place on its
// futures alone; the order moves to the back of the matching queue. Binance modifies no algo order, so an algo order ID
// or a stop, take profit or trailing stop type is refused, as is an untyped request's untagged ID of the pair's algo
// order, which untaggedAlgoOrder looks up; the ID is taken as an order's when that lookup fails. A trigger price, a
// trigger on another price than the last, a new client order ID, a slippage tolerance and risk management modes, which
// Binance does not modify, are refused too, but not a time in force, as the order manager repeats its stored order's:
// the response reports the one Binance replies with. An order that ended after executing any of it is returned without a
// status or an amount, as the response cannot say how much it executed; GetOrderInfo reports that
func (e *Exchange) ModifyOrder(ctx context.Context, action *order.Modify) (*order.ModifyResponse, error) {
	if err := action.Validate(); err != nil {
		return nil, err
	}
	if action.AssetType != asset.USDTMarginedFutures && action.AssetType != asset.CoinMarginedFutures {
		return nil, fmt.Errorf("%w: order modification on %s", asset.ErrNotSupported, action.AssetType)
	}
	orderID, isAlgo, err := parseFuturesOrderID(action.OrderID)
	if err != nil {
		return nil, err
	}
	if isAlgo || isConditionalOrderType(action.Type) {
		return nil, fmt.Errorf("%w: Binance modifies limit orders, not stop, take profit or trailing stop orders", order.ErrUnsupportedOrderType)
	}
	if action.TriggerPrice != 0 || action.TriggerPriceType != order.LastPrice || action.NewClientOrderID != "" || action.SlippageTolerance != 0 ||
		action.RiskManagementModes != (order.RiskManagementModes{}) {
		return nil, fmt.Errorf("%w: Binance modifies only an order's price and amount", common.ErrFunctionNotSupported)
	}
	side, err := orderSideString(action.Side)
	if err != nil {
		return nil, err
	}
	ctx = e.signingContext(ctx)
	var lookupErr error
	if isUntypedRequest(action.Type) {
		algo, err := e.untaggedAlgoOrder(ctx, action.AssetType, action.Pair, orderID, action.ClientOrderID)
		switch {
		case errors.Is(err, errUntaggedLookupFailed):
			lookupErr = err
		case err != nil:
			return nil, err
		case algo != nil:
			return nil, fmt.Errorf("%w: the ID names algo order %s, which Binance cannot modify", order.ErrUnsupportedOrderType, formatAlgoOrderID(algo.AlgoID))
		}
	}
	var (
		modifiedID                        uint64
		clientOrderID, status             string
		orderType                         OrderType
		timeInForce                       TimeInForce
		price, originalQuantity, executed types.Number
		updated                           types.Time
	)
	if action.AssetType == asset.USDTMarginedFutures {
		modified, err := e.USDTMarginedFuturesModifyOrder(ctx, &USDTMarginedFuturesModifyOrderRequest{
			OrderID:           orderID,
			OrigClientOrderID: action.ClientOrderID,
			Symbol:            action.Pair,
			Side:              side,
			Quantity:          action.Amount,
			Price:             action.Price,
		})
		if err != nil {
			return nil, untaggedOrderError(err, lookupErr)
		}
		modifiedID, clientOrderID, orderType, timeInForce, status = modified.OrderID, modified.ClientOrderID, modified.Type, modified.TimeInForce, modified.Status
		price, originalQuantity, executed, updated = modified.Price, modified.OriginalQuantity, modified.ExecutedQuantity, modified.UpdateTime
	} else {
		modified, err := e.CoinMarginedFuturesModifyOrder(ctx, &CoinMarginedFuturesModifyOrderRequest{
			OrderID:           orderID,
			OrigClientOrderID: action.ClientOrderID,
			Symbol:            action.Pair,
			Side:              side,
			Quantity:          action.Amount,
			Price:             action.Price,
		})
		if err != nil {
			return nil, untaggedOrderError(err, lookupErr)
		}
		modifiedID, clientOrderID, orderType, timeInForce, status = modified.OrderID, modified.ClientOrderID, modified.OrderType, modified.TimeInForce, modified.Status
		price, originalQuantity, executed, updated = modified.Price, modified.OriginalQuantity, modified.ExecutedQuantity, modified.UpdateTime
	}
	resp, err := action.DeriveModifyResponse()
	if err != nil {
		return nil, err
	}
	resp.OrderID = strconv.FormatUint(modifiedID, 10)
	resp.ClientOrderID = clientOrderID
	resp.Price = price.Float64()
	resp.Amount = originalQuantity.Float64()
	resp.RemainingAmount = remainingAmount(originalQuantity, executed)
	resp.LastUpdated = updated.Time()
	if resp.Type, err = derivativesOrderType(orderType); err != nil {
		e.logOrderIssue(action.AssetType, resp.OrderID, err)
	}
	if resp.TimeInForce, err = derivativesTimeInForce(timeInForce); err != nil {
		e.logOrderIssue(action.AssetType, resp.OrderID, err)
	}
	if resp.Status, err = derivativesOrderStatus(status); err != nil {
		e.logOrderIssue(action.AssetType, resp.OrderID, err)
	}
	if executed > 0 && resp.Status.IsInactive() {
		// The response has no field for what the order executed, so one that ended after executing any of it is given no
		// status: the order manager keeps the status it has, the stream's if that came first, or looks the order up. It
		// is given no amount either, as one no greater than the executed amount the order manager holds would stop that
		// lookup
		resp.Status, resp.Amount = order.UnknownStatus, 0
	}
	return resp, nil
}

// CancelOrder cancels an order by its order ID or client order ID. OCO order lists are cancelled by their order list
// ID, tagged as an order list's, or list client order ID, and USDⓈ-M and COIN-M stop, take profit and trailing stop
// orders by their algo order ID or client algo ID. A request without a type, as the RPC server sends, with an untagged
// ID is cancelled as the pair's order or OCO order list with it on spot and margin, as untaggedOrderList finds, and as
// the pair's order or algo order with it on USDⓈ-M and COIN-M, as is the untagged ID of a COIN-M request with a stop,
// take profit or trailing stop type: COIN-M also takes such orders through New Order until Binance's announced
// cut-over. When that lookup fails, the ID is cancelled as an order's. A margin request without a margin type is tried
// in the cross margin account, then in the isolated one when it names an order ID, and one with a margin type other
// than cross or isolated is refused
func (e *Exchange) CancelOrder(ctx context.Context, o *order.Cancel) error {
	ctx = e.signingContext(ctx)
	if err := o.Validate(o.PairAssetRequired()); err != nil {
		return err
	}
	if o.OrderID == "" && o.ClientOrderID == "" {
		return order.ErrOrderIDNotSet
	}
	if o.AssetType == asset.USDTMarginedFutures || o.AssetType == asset.CoinMarginedFutures {
		orderID, isAlgo, err := parseFuturesOrderID(o.OrderID)
		if err != nil {
			return err
		}
		return e.cancelFuturesOrder(ctx, o, orderID, isAlgo)
	}
	if o.AssetType == asset.Spot || o.AssetType == asset.Margin {
		orderID, isList, err := parseSpotOrderID(o.OrderID)
		if err != nil {
			return err
		}
		if o.AssetType == asset.Spot {
			return e.cancelSpotOrder(ctx, o, orderID, isList)
		}
		return e.cancelMarginOrder(ctx, o, orderID, isList)
	}
	orderID, err := parseOrderID(o.OrderID)
	if err != nil {
		return err
	}
	switch o.AssetType {
	case asset.Options:
		_, err = e.CancelOptionsOrder(ctx, o.Pair, o.ClientOrderID, orderID)
		return err
	default:
		return fmt.Errorf("%w: %s", asset.ErrNotSupported, o.AssetType)
	}
}

// isUntypedRequest reports whether a cancellation or modification names no order type, as the RPC server's do, so its
// ID may be an order list's or an algo order's
func isUntypedRequest(t order.Type) bool {
	return t == order.UnknownType || t == order.AnyType
}

// isUnknownOrder reports whether Binance rejected a cancellation or lookup because no order or order list of the request
// has its ID, as it answers an ID of another kind of order or of another margin account. Spot has answered the lookup of
// an unknown order list with -2018, which futures and options use for an insufficient balance, so the message tells
func isUnknownOrder(err error) bool {
	if errors.Is(err, order.ErrOrderNotFound) {
		return true
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	return apiErr.Code == -2011 && strings.HasPrefix(apiErr.Message, "Unknown order") ||
		(apiErr.Code == -2011 || apiErr.Code == -2018) && strings.HasPrefix(apiErr.Message, "Order list does not exist")
}

// isMissingMarginAccount reports whether Binance answered that the account has no such margin account, cross or isolated
func isMissingMarginAccount(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && (apiErr.Code == -3003 || apiErr.Code == -11001)
}

// cancelFirstFound runs cancellation attempts until one succeeds or returns an error which is neither isUnknownOrder nor
// isMissingMarginAccount, as an order can be in either margin account. If no attempt does then it returns all their errors
func cancelFirstFound(attempts ...func() error) error {
	var errs error
	for _, attempt := range attempts {
		err := attempt()
		if err == nil {
			return nil
		}
		if !isUnknownOrder(err) && !isMissingMarginAccount(err) {
			return err
		}
		errs = common.AppendError(errs, err)
	}
	return errs
}

// cancelError returns err, wrapping order.ErrOrderNotFound if the error isUnknownOrder and doesn't already wrap it
func cancelError(err error) error {
	if isUnknownOrder(err) && !errors.Is(err, order.ErrOrderNotFound) {
		return fmt.Errorf("%w: %w", order.ErrOrderNotFound, err)
	}
	return err
}

// untaggedOrderError returns err, the outcome of a request naming an order by an untagged ID, with lookupErr when the
// request failed after the ID's lookup did, or lookupErr alone when Binance has no such order, as the ID may then name
// the order list or algo order that could not be looked up. err comes first, so that errors.As finds its APIError rather
// than the lookup's
func untaggedOrderError(err, lookupErr error) error {
	switch {
	case err == nil || lookupErr == nil:
		return err
	case isUnknownOrder(err):
		return lookupErr
	default:
		return fmt.Errorf("%w, %w", err, lookupErr)
	}
}

// cancelSpotOrder cancels a spot order, or an OCO order list, through the WebSocket API when it can be used for orders
// and REST otherwise. An order list ID or the OCO type names an order list, and an untyped request's untagged ID is
// cancelled as the pair's order or order list with it, as untaggedOrderList finds, or as an order's when that lookup
// fails
func (e *Exchange) cancelSpotOrder(ctx context.Context, o *order.Cancel, orderID uint64, isList bool) error {
	// Each cancellation checks the WebSocket API itself, as the connection can drop during the lookup before it
	cancelList := func(orderListID uint64, listClientOrderID string) error {
		var err error
		if e.canUseWebsocketAPIForOrders() {
			_, err = e.WebsocketCancelOneCancelsTheOtherOrder(ctx, &WebsocketCancelOrderListRequest{Symbol: o.Pair, OrderListID: orderListID, ListClientOrderID: listClientOrderID})
		} else {
			_, err = e.CancelOneCancelsTheOtherOrder(ctx, &CancelOrderListRequest{Symbol: o.Pair, OrderListID: orderListID, ListClientOrderID: listClientOrderID})
		}
		return cancelError(err)
	}
	if isList || o.Type == order.OCO {
		return cancelList(orderID, o.ClientOrderID)
	}
	var lookupErr error
	if isUntypedRequest(o.Type) {
		list, err := e.untaggedOrderList(ctx, asset.Spot, o.Pair, orderID, o.ClientOrderID, nil)
		switch {
		case errors.Is(err, errUntaggedLookupFailed):
			lookupErr = err
		case err != nil:
			return err
		case list != nil:
			if err := cancelList(list.orderListID, list.listClientOrderID); err != nil {
				return fmt.Errorf("error cancelling order list: %w", err)
			}
			return nil
		}
	}
	var err error
	if e.canUseWebsocketAPIForOrders() {
		_, err = e.WebsocketCancelExistingOrder(ctx, &WebsocketCancelOrderRequest{Symbol: o.Pair, OrderID: orderID, OriginalClientOrderID: o.ClientOrderID})
	} else {
		_, err = e.CancelExistingOrder(ctx, &CancelOrderRequest{Symbol: o.Pair, OrderID: orderID, OriginalClientOrderID: o.ClientOrderID})
	}
	return untaggedOrderError(cancelError(err), lookupErr)
}

// cancelMarginOrder cancels a margin order, or an OCO order list, of the account MarginType names. A request naming no
// account, as the RPC server's do, is tried in the cross margin account, then in the isolated one when it names an
// order ID: a client order ID is unique only among an account's open orders, so in the other account it may name an
// order the caller did not mean. An order list ID or the OCO type names an order list, and an untyped request's
// untagged ID is cancelled as the pair's order or order list with it in those accounts, as untaggedOrderList finds, or
// as an order's when that lookup fails. A margin type naming neither account is refused
func (e *Exchange) cancelMarginOrder(ctx context.Context, o *order.Cancel, orderID uint64, isList bool) error {
	if !takesMarginType(asset.Margin, o.MarginType) {
		return fmt.Errorf("%w: %s on %s orders", margin.ErrMarginTypeUnsupported, o.MarginType, asset.Margin)
	}
	isolated := []bool{o.MarginType == margin.Isolated}
	if o.MarginType == margin.Unset && orderID != 0 {
		isolated = []bool{false, true}
	}
	cancelList := func(isIsolated bool, orderListID uint64, listClientOrderID string) error {
		_, err := e.CancelMarginAccountOneCancelsTheOtherOrder(ctx, &MarginOneCancelsTheOtherCancelRequest{Symbol: o.Pair, IsIsolated: isIsolated, OrderListID: orderListID, ListClientOrderID: listClientOrderID})
		return cancelError(err)
	}
	var attempts []func() error
	if isList || o.Type == order.OCO {
		for _, isIsolated := range isolated {
			attempts = append(attempts, func() error { return cancelList(isIsolated, orderID, o.ClientOrderID) })
		}
		return cancelFirstFound(attempts...)
	}
	var lookupErr error
	if isUntypedRequest(o.Type) {
		list, err := e.untaggedOrderList(ctx, asset.Margin, o.Pair, orderID, o.ClientOrderID, isolated)
		switch {
		case errors.Is(err, errUntaggedLookupFailed):
			lookupErr = err
		case err != nil:
			return err
		case list != nil:
			if err := cancelList(list.isIsolated, list.orderListID, list.listClientOrderID); err != nil {
				return fmt.Errorf("error cancelling order list: %w", err)
			}
			return nil
		}
	}
	for _, isIsolated := range isolated {
		attempts = append(attempts, func() error {
			_, err := e.CancelMarginAccountOrder(ctx, &MarginOrderCancelRequest{Symbol: o.Pair, IsIsolated: isIsolated, OrderID: orderID, OriginalClientOrderID: o.ClientOrderID})
			return cancelError(err)
		})
	}
	return untaggedOrderError(cancelFirstFound(attempts...), lookupErr)
}

// foundOrderList identifies the OCO order list untaggedOrderList found by what cancels it: its order list ID or, for an
// order list numbered 0, which requests take as no order list ID, its list client order ID, and on margin its account
type foundOrderList struct {
	orderListID       uint64
	listClientOrderID string
	isIsolated        bool
}

// newFoundOrderList returns the foundOrderList of an order list with orderListID and listClientOrderID, of the
// isolated margin account when isIsolated
func newFoundOrderList(orderListID uint64, listClientOrderID string, isIsolated bool) foundOrderList {
	if orderListID != 0 {
		listClientOrderID = ""
	}
	return foundOrderList{orderListID: orderListID, listClientOrderID: listClientOrderID, isIsolated: isIsolated}
}

// untaggedOrderList returns pair's spot or margin OCO order list with each ID an untyped cancellation names, its order
// ID, which has no order list ID prefix, as the order list ID and its client order ID as the list client order ID, or
// nil when pair has none; margin lookups are of the accounts isolated names. Binance numbers order lists apart from
// orders and callers can hold its order list IDs, so such an ID may name either kind, and errAmbiguousOrderListID is
// returned when pair has an order with it too, naming the order's other ID as what tells the two apart. A failed order
// list lookup returns errUntaggedLookupFailed. Spot lookups draw on the cancel pool, so the request they precede does
// not wait on market data
func (e *Exchange) untaggedOrderList(ctx context.Context, a asset.Item, pair currency.Pair, orderID uint64, clientOrderID string, isolated []bool) (*foundOrderList, error) {
	var found foundOrderList
	var err error
	if a == asset.Spot {
		var list *OneCancelsTheOtherOrderResponse
		if list, err = e.spotOrderList(ctx, orderID, clientOrderID, pair, spotCancelLookupRate); err == nil {
			found = newFoundOrderList(list.OrderListID, list.ListClientOrderID, false)
		}
	} else {
		var list *MarginOrderListResponse
		if list, err = e.marginOrderList(ctx, orderID, clientOrderID, pair, isolated); err == nil {
			found = newFoundOrderList(list.OrderListID, list.ListClientOrderID, list.IsIsolated)
		}
	}
	if errors.Is(err, order.ErrOrderNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errUntaggedLookupFailed, err)
	}
	// The order is looked up by the ID the order list was: the order ID when there is one
	id, otherID := strconv.FormatUint(orderID, 10), "client order ID alone"
	if orderID == 0 {
		id, otherID = clientOrderID, "order ID"
	} else {
		clientOrderID = ""
	}
	if a == asset.Spot {
		if _, err = e.spotOrder(ctx, pair, orderID, clientOrderID, spotCancelLookupRate); err != nil && !errors.Is(err, order.ErrOrderNotFound) {
			err = fmt.Errorf("error fetching order: %w", err)
		}
	} else {
		// Margin lookups name the account whose answer failed
		_, err = e.marginOrder(ctx, pair, orderID, clientOrderID, isolated)
	}
	switch {
	case err == nil:
		return nil, fmt.Errorf("%w: %s on %s %s; name the order by its %s, or the order list as %s", errAmbiguousOrderListID, id, a, pair, otherID, formatOrderListID(found.orderListID))
	case errors.Is(err, order.ErrOrderNotFound):
		return &found, nil
	default:
		return nil, err
	}
}

// cancelFuturesOrder cancels a USDⓈ-M or COIN-M order, or an algo order by its algo order ID, its client algo ID or,
// with a USDⓈ-M stop, take profit or trailing stop type, its algo ID. An untyped request's untagged ID, and a COIN-M
// stop, take profit or trailing stop's, is cancelled as the pair's order or algo order with it, as untaggedAlgoOrder
// finds, or as an order's when that lookup fails
func (e *Exchange) cancelFuturesOrder(ctx context.Context, o *order.Cancel, orderID uint64, isAlgo bool) error {
	if isAlgo || isAlgoOrderType(o.AssetType, o.Type) {
		_, err := e.cancelConditionalOrder(ctx, o.AssetType, orderID, o.ClientOrderID)
		return cancelError(err)
	}
	var lookupErr error
	if namesOrderOrAlgoOrder(o.AssetType, o.Type) {
		algo, err := e.untaggedAlgoOrder(ctx, o.AssetType, o.Pair, orderID, o.ClientOrderID)
		switch {
		case errors.Is(err, errUntaggedLookupFailed):
			lookupErr = err
		case err != nil:
			return err
		case algo != nil:
			if _, err := e.cancelConditionalOrder(ctx, o.AssetType, algo.AlgoID, ""); err != nil {
				return fmt.Errorf("error cancelling algo order: %w", cancelError(err))
			}
			return nil
		}
	}
	var err error
	if o.AssetType == asset.CoinMarginedFutures {
		_, err = e.CoinMarginedFuturesCancelOrder(ctx, o.Pair, orderID, o.ClientOrderID)
	} else {
		_, err = e.USDTMarginedFuturesCancelOrder(ctx, o.Pair, orderID, o.ClientOrderID)
	}
	return untaggedOrderError(cancelError(err), lookupErr)
}

// isAlgoOrderType reports whether a USDⓈ-M or COIN-M request's type alone says its untagged ID is an algo order's: a
// USDⓈ-M stop, take profit or trailing stop type, which New Order no longer takes
func isAlgoOrderType(a asset.Item, t order.Type) bool {
	return a == asset.USDTMarginedFutures && isConditionalOrderType(t)
}

// namesOrderOrAlgoOrder reports whether a USDⓈ-M or COIN-M request's untagged ID may be an order's or an algo order's:
// an untyped request's, or a COIN-M stop, take profit or trailing stop's, as COIN-M takes such orders through New Order
// until Binance's announced cut-over and lists them among its orders by their order IDs
func namesOrderOrAlgoOrder(a asset.Item, t order.Type) bool {
	return isUntypedRequest(t) || (a == asset.CoinMarginedFutures && isConditionalOrderType(t))
}

// cancelConditionalOrder cancels a USDⓈ-M or COIN-M algo (conditional) order by its algo ID or, when algoID is 0, its
// client algo ID
func (e *Exchange) cancelConditionalOrder(ctx context.Context, a asset.Item, algoID uint64, clientAlgoID string) (*USDTMarginedFuturesCancelAlgoOrderResponse, error) {
	if a == asset.CoinMarginedFutures {
		return e.CoinMarginedFuturesCancelAlgoOrder(ctx, algoID, clientAlgoID)
	}
	return e.USDTMarginedFuturesCancelAlgoOrder(ctx, algoID, clientAlgoID)
}

// pairAlgoOrder returns pair's USDⓈ-M or COIN-M algo order with algoID or, when algoID is 0, clientAlgoID, looked up
// drawing on f. The lookup takes no symbol, so another symbol's algo order with the ID is reported as not found
func (e *Exchange) pairAlgoOrder(ctx context.Context, a asset.Item, pair currency.Pair, algoID uint64, clientAlgoID string, f request.EndpointLimit) (*USDTMarginedFuturesAlgoOrderResponse, error) {
	var algo *USDTMarginedFuturesAlgoOrderResponse
	var err error
	if a == asset.CoinMarginedFutures {
		algo, err = e.futuresQueryAlgoOrder(ctx, algoID, clientAlgoID, f)
	} else {
		algo, err = e.usdtMarginedFuturesQueryAlgoOrderAtRate(ctx, algoID, clientAlgoID, f)
	}
	if err != nil {
		return nil, fmt.Errorf("error fetching algo order: %w", err)
	}
	symbol, err := e.FormatSymbol(pair, a)
	if err != nil {
		return nil, err
	}
	if algo == nil || algo.Symbol != symbol {
		return nil, fmt.Errorf("%w: no %s algo order has the ID", order.ErrOrderNotFound, symbol)
	}
	return algo, nil
}

// untaggedAlgoOrder returns pair's USDⓈ-M or COIN-M algo order with each ID a cancellation or modification names
// without the algo order ID prefix where namesOrderOrAlgoOrder holds, or nil when pair has none. Binance numbers algo
// orders apart from other orders and callers can hold its algo IDs, so such an ID may name either kind, and
// errAmbiguousOrderID is returned when pair has an order with it too, naming the order's other ID as what tells the two
// apart, which a type does not on COIN-M. A failed algo order lookup returns errUntaggedLookupFailed. The lookups draw
// on the cancel pool, so the request they precede does not wait on market data
func (e *Exchange) untaggedAlgoOrder(ctx context.Context, a asset.Item, pair currency.Pair, orderID uint64, clientOrderID string) (*USDTMarginedFuturesAlgoOrderResponse, error) {
	if orderID == 0 && clientOrderID == "" {
		// Zero names no order, so there is nothing to look up by it
		return nil, nil
	}
	rate := usdtMarginedFuturesCancelRate
	if a == asset.CoinMarginedFutures {
		rate = coinMarginedFuturesCancelRate
	}
	algo, err := e.pairAlgoOrder(ctx, a, pair, orderID, clientOrderID, rate)
	if isUnknownOrder(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errUntaggedLookupFailed, err)
	}
	if clientOrderID != "" && algo.ClientAlgoID != clientOrderID {
		// The lookup went by the order ID, which the algo order shares with the order the client order ID names
		return nil, nil
	}
	// The order is looked up by the ID the algo order was: the order ID when there is one
	id, otherID := strconv.FormatUint(orderID, 10), "client order ID alone"
	if orderID == 0 {
		id, otherID = clientOrderID, "order ID"
	} else {
		clientOrderID = ""
	}
	if a == asset.CoinMarginedFutures {
		_, err = e.coinMarginedFuturesGetOrderDataAtRate(ctx, pair, orderID, clientOrderID, rate)
	} else {
		_, err = e.usdtMarginedFuturesGetOrderDataAtRate(ctx, pair, orderID, clientOrderID, rate)
	}
	switch {
	case err == nil:
		return nil, fmt.Errorf("%w: %s on %s %s; name the order by its %s, or the algo order as %s", errAmbiguousOrderID, id, a, pair, otherID, formatAlgoOrderID(algo.AlgoID))
	case isUnknownOrder(err):
		return algo, nil
	default:
		return nil, fmt.Errorf("error fetching order: %w", err)
	}
}

// CancelBatchOrders cancels up to ten USDⓈ-M, COIN-M or options orders of one pair, with one Cancel Multiple Orders
// request for the entries naming an order ID and one for those naming a client order ID alone; each order's status is
// its cancelled status or why its cancellation failed, keyed by the ID it was requested with. An untyped USDⓈ-M or COIN-M
// entry's untagged ID, and a COIN-M stop, take profit or trailing stop entry's, is looked up before any order is
// cancelled, as it may name the pair's algo order, which untaggedAlgoOrder reports, and is cancelled as an order's when
// that lookup fails. A batch of more than ten entries is refused, and so is one with a USDⓈ-M or COIN-M entry naming an
// algo order, which Cancel Multiple Orders does not take: an algo order ID, a USDⓈ-M stop, take profit or trailing stop
// type, a TWAP type, or an untagged ID the lookup finds naming the pair's algo order alone; CancelOrder cancels such a
// conditional order, and CancelFuturesAlgoOrder a TWAP order. A batch naming one entry by a client order ID alone that
// has the text of another's order ID is refused too, as one status could not report both outcomes. A refused batch
// cancels nothing. Errors of whole requests are returned with the response
func (e *Exchange) CancelBatchOrders(ctx context.Context, o []order.Cancel) (*order.CancelBatchResponse, error) {
	if len(o) == 0 {
		return nil, order.ErrCancelOrderIsNil
	}
	a, pair := o[0].AssetType, o[0].Pair
	switch a {
	case asset.USDTMarginedFutures, asset.CoinMarginedFutures, asset.Options:
	case asset.Spot, asset.Margin:
		return nil, fmt.Errorf("%w: Binance cannot cancel %s orders in a batch", common.ErrFunctionNotSupported, a)
	default:
		return nil, fmt.Errorf("%w: batch cancellation on %s", asset.ErrNotSupported, a)
	}
	if err := checkListLength("orders", len(o), batchCancelLimit); err != nil {
		return nil, err
	}
	if pair.IsEmpty() {
		return nil, currency.ErrCurrencyPairEmpty
	}
	ctx = e.signingContext(ctx)
	hasAlgoOrders := a != asset.Options
	parsedIDs := make([]uint64, len(o))
	// A COIN-M stop, take profit or trailing stop entry is looked up by requests of its own, so an ID that cannot be
	// parsed fails that entry alone
	parseErrs := make([]error, len(o))
	for i := range o {
		if o[i].AssetType != a || !o[i].Pair.Equal(pair) {
			return nil, errBatchCancelRequiresSamePair
		}
		if o[i].OrderID == "" && o[i].ClientOrderID == "" {
			return nil, order.ErrOrderIDNotSet
		}
		if !hasAlgoOrders {
			id, err := parseOrderID(o[i].OrderID)
			if err != nil {
				return nil, err
			}
			parsedIDs[i] = id
			continue
		}
		id, isAlgoID, err := parseFuturesOrderID(o[i].OrderID)
		if isAlgoID || isAlgoOrderType(a, o[i].Type) || o[i].Type == order.TWAP {
			return nil, fmt.Errorf("%w: batch cancellation of %s algo order %s", common.ErrFunctionNotSupported, a, cmp.Or(o[i].OrderID, o[i].ClientOrderID))
		}
		switch {
		case err == nil:
			parsedIDs[i] = id
		case isConditionalOrderType(o[i].Type):
			parseErrs[i] = err
		default:
			return nil, err
		}
	}
	var orderIDs []uint64
	var clientOrderIDs []string
	// unparsed holds the entries whose IDs cannot be parsed, keyed by their order IDs, and failed those whose lookups
	// returned an error, each keyed by its order ID, as the entries cancelled are, or by its client order ID when it names
	// no order ID
	var unparsed, failed []untaggedEntry
	// Entries naming the same order ID and client order ID share one lookup
	lookups := make(map[untaggedLookup]untaggedEntry)
	// Whether each status key is an order ID rather than a client order ID
	isOrderID := make(map[string]bool, len(o))
	for i := range o {
		statusKey := cmp.Or(o[i].OrderID, o[i].ClientOrderID)
		if o[i].OrderID != "" && parseErrs[i] == nil {
			statusKey = strconv.FormatUint(parsedIDs[i], 10)
		}
		if other, ok := isOrderID[statusKey]; ok && other != (o[i].OrderID != "") {
			return nil, fmt.Errorf("%w: %s", errBatchCancelIDShared, statusKey)
		}
		isOrderID[statusKey] = o[i].OrderID != ""
		if parseErrs[i] != nil {
			unparsed = append(unparsed, untaggedEntry{statusKey: statusKey, err: parseErrs[i]})
			continue
		}
		if hasAlgoOrders && namesOrderOrAlgoOrder(a, o[i].Type) {
			lookup := untaggedLookup{orderID: parsedIDs[i], clientOrderID: o[i].ClientOrderID}
			entry, ok := lookups[lookup]
			if !ok {
				entry.algo, entry.err = e.untaggedAlgoOrder(ctx, a, pair, lookup.orderID, lookup.clientOrderID)
				lookups[lookup] = entry
			}
			switch {
			case entry.err != nil:
				entry.statusKey = statusKey
				failed = append(failed, entry)
				if !errors.Is(entry.err, errUntaggedLookupFailed) {
					continue
				}
			case entry.algo != nil:
				return nil, fmt.Errorf("%w: batch cancellation of %s algo order %s, which %s names", common.ErrFunctionNotSupported, a, formatAlgoOrderID(entry.algo.AlgoID), statusKey)
			}
		}
		if o[i].OrderID != "" {
			orderIDs = append(orderIDs, parsedIDs[i])
		} else {
			clientOrderIDs = append(clientOrderIDs, o[i].ClientOrderID)
		}
	}
	resp := &order.CancelBatchResponse{Status: make(map[string]string, len(o))}
	// The keys whose cancellation succeeded keep that status, as Binance rejects another entry naming the same order as
	// unknown once the order is cancelled
	succeeded := make(map[string]bool)
	var errs error
	if len(orderIDs) != 0 {
		keys := make([]string, len(orderIDs))
		for i := range orderIDs {
			keys[i] = strconv.FormatUint(orderIDs[i], 10)
		}
		outcomes, err := e.cancelOrderBatch(ctx, a, pair, orderIDs, nil)
		errs = common.AppendError(errs, recordBatchStatuses(resp, succeeded, keys, outcomes, err))
	}
	if len(clientOrderIDs) != 0 {
		outcomes, err := e.cancelOrderBatch(ctx, a, pair, nil, clientOrderIDs)
		errs = common.AppendError(errs, recordBatchStatuses(resp, succeeded, clientOrderIDs, outcomes, err))
	}
	// An ID which an algo order has too is recorded last, so that a cancellation another entry named by the same ID does
	// not hide it, and a failed algo order lookup only when no order was cancelled by the ID
	rejections := maps.Clone(resp.Status)
	for _, entry := range slices.Concat(unparsed, failed) {
		if errors.Is(entry.err, errUntaggedLookupFailed) {
			if succeeded[entry.statusKey] {
				continue
			}
			entry.err = fmt.Errorf("%w; cancelling it as an order's: %s", entry.err, rejections[entry.statusKey])
		}
		resp.Status[entry.statusKey] = entry.err.Error()
		errs = common.AppendError(errs, fmt.Errorf("error cancelling order %s: %w", entry.statusKey, entry.err))
	}
	return resp, errs
}

// untaggedLookup holds the IDs untaggedAlgoOrder looks a batch entry up by
type untaggedLookup struct {
	orderID       uint64
	clientOrderID string
}

// untaggedEntry is a batch entry that failed before its cancellation was requested, with its status key, or what
// untaggedAlgoOrder found for an entry it looked up
type untaggedEntry struct {
	statusKey string
	algo      *USDTMarginedFuturesAlgoOrderResponse
	err       error
}

// batchCancelOutcome is one order's outcome in a batch cancellation: its status, or the error Binance rejected its
// cancellation with, whose message stands as its status
type batchCancelOutcome struct {
	status string
	err    error
}

// cancelOrderBatch cancels up to ten orders of a symbol by order ID or by client order ID and returns each order's
// outcome in request order, which is how Binance replies
func (e *Exchange) cancelOrderBatch(ctx context.Context, a asset.Item, pair currency.Pair, orderIDs []uint64, clientOrderIDs []string) ([]batchCancelOutcome, error) {
	switch a {
	case asset.USDTMarginedFutures:
		cancelled, err := e.USDTMarginedFuturesCancelBatchOrders(ctx, pair, orderIDs, clientOrderIDs)
		if err != nil {
			return nil, err
		}
		outcomes := make([]batchCancelOutcome, len(cancelled))
		for i := range cancelled {
			outcomes[i] = newBatchCancelOutcome(cancelled[i].Status, cancelled[i].Code, cancelled[i].Message)
		}
		return outcomes, nil
	case asset.CoinMarginedFutures:
		cancelled, err := e.CoinMarginedFuturesBatchCancelOrders(ctx, pair, orderIDs, clientOrderIDs)
		if err != nil {
			return nil, err
		}
		outcomes := make([]batchCancelOutcome, len(cancelled))
		for i := range cancelled {
			outcomes[i] = newBatchCancelOutcome(cancelled[i].Status, cancelled[i].Code, cancelled[i].Message)
		}
		return outcomes, nil
	default:
		cancelled, err := e.CancelBatchOptionsOrders(ctx, pair, orderIDs, clientOrderIDs)
		if err != nil {
			return nil, err
		}
		outcomes := make([]batchCancelOutcome, len(cancelled))
		for i := range cancelled {
			outcomes[i] = newBatchCancelOutcome(cancelled[i].Status, cancelled[i].Code, cancelled[i].Message)
		}
		return outcomes, nil
	}
}

// newBatchCancelOutcome returns a batch entry's outcome, keeping the code of a rejected entry so it is matched as a
// whole request's error is
func newBatchCancelOutcome(status string, code int64, message string) batchCancelOutcome {
	if code == 0 {
		return batchCancelOutcome{status: status}
	}
	return batchCancelOutcome{status: message, err: &APIError{Code: code, Message: message}}
}

// recordBatchStatuses records the outcome of a cancellation request for each order it covered, and returns the
// request's error, if any, naming the orders it covered. A key in succeeded keeps the success already recorded for it,
// and a key whose cancellation succeeds is added
func recordBatchStatuses(resp *order.CancelBatchResponse, succeeded map[string]bool, keys []string, outcomes []batchCancelOutcome, err error) error {
	if err != nil {
		for _, key := range keys {
			if !succeeded[key] {
				resp.Status[key] = err.Error()
			}
		}
		return fmt.Errorf("error cancelling orders %v: %w", keys, err)
	}
	for i, key := range keys {
		if succeeded[key] {
			continue
		}
		if i < len(outcomes) {
			resp.Status[key] = outcomes[i].status
			succeeded[key] = outcomes[i].err == nil
		} else {
			resp.Status[key] = errBatchCancelResultMissing.Error()
		}
	}
	return nil
}

// CancelAllOrders cancels every open order of a pair, USDⓈ-M and COIN-M algo orders included, or of every symbol with
// open orders when the pair is empty. Where the host has a cancel pool, the listing draws on it when it can take the
// listing at once, so the cancellation does not wait behind market data, and otherwise on whichever of it and the IP
// pool admits the listing sooner. The spot and margin replies report each cancelled order's status, while the futures
// and options endpoints only confirm that a symbol's orders were cancelled; errors of individual symbols are returned
// together after every symbol has been tried. When the open USDⓈ-M or COIN-M orders or algo orders cannot be listed,
// it tries to cancel those of each enabled pair, and returns the listing's error too. A margin request without a margin
// type covers the cross margin account and every isolated one. As Binance cancels a symbol's orders whatever their side,
// type and time in force, a request naming one of these is refused, and so is one naming an order ID, a client order ID
// or a margin type the asset's orders do not take
func (e *Exchange) CancelAllOrders(ctx context.Context, req *order.Cancel) (order.CancelAllResponse, error) {
	if err := req.Validate(req.NoOrderID()); err != nil {
		return order.CancelAllResponse{}, err
	}
	if !e.SupportsAsset(req.AssetType) {
		// Before the refusals below, which would hide it
		return order.CancelAllResponse{}, fmt.Errorf("%w: %s", asset.ErrNotSupported, req.AssetType)
	}
	if (req.Side != order.UnknownSide && req.Side != order.AnySide) || !isUntypedRequest(req.Type) || req.TimeInForce != order.UnknownTIF {
		return order.CancelAllResponse{}, fmt.Errorf("%w: cancelling only the open orders of a side, type or time in force", common.ErrFunctionNotSupported)
	}
	if !takesMarginType(req.AssetType, req.MarginType) {
		return order.CancelAllResponse{}, fmt.Errorf("%w: %s on %s orders", margin.ErrMarginTypeUnsupported, req.MarginType, req.AssetType)
	}
	ctx = e.signingContext(ctx)
	resp := order.CancelAllResponse{Status: make(map[string]string)}
	var err error
	switch req.AssetType {
	case asset.Spot:
		err = e.cancelAllSpotOrders(ctx, req.Pair, &resp)
	case asset.Margin:
		err = e.cancelAllMarginOrders(ctx, req.Pair, req.MarginType == margin.Isolated, &resp)
		if req.MarginType == margin.Unset {
			err = e.cancelAllIsolatedAccountOrders(ctx, req.Pair, err, &resp)
		}
	case asset.USDTMarginedFutures:
		err = e.cancelAllUSDTMarginedOrders(ctx, req.Pair)
	case asset.CoinMarginedFutures:
		err = e.cancelAllCoinMarginedOrders(ctx, req.Pair)
	case asset.Options:
		err = e.cancelAllOptionsOrders(ctx, req.Pair)
	default:
		return resp, fmt.Errorf("%w: %s", asset.ErrNotSupported, req.AssetType)
	}
	return resp, err
}

// appendSymbol adds symbol to symbols unless it is there already
func appendSymbol(symbols []string, symbol string) []string {
	if slices.Contains(symbols, symbol) {
		return symbols
	}
	return append(symbols, symbol)
}

// symbolPairs returns the pairs of symbols Binance reports, to address them in requests: the matching available pair,
// or for a symbol without one a pair that formats back to the same symbol
func (e *Exchange) symbolPairs(symbols []string, a asset.Item) (currency.Pairs, error) {
	pairs := make(currency.Pairs, len(symbols))
	for i := range symbols {
		pair, err := e.orderPair(currency.EMPTYPAIR, symbols[i], a)
		if err != nil {
			if pair, err = currency.NewPairFromString(symbols[i]); err != nil {
				return nil, err
			}
		}
		pairs[i] = pair
	}
	return pairs, nil
}

// cancelAllSpotOrders cancels the open spot orders and order lists of pair, or of every symbol with open orders
func (e *Exchange) cancelAllSpotOrders(ctx context.Context, pair currency.Pair, resp *order.CancelAllResponse) error {
	pairs := currency.Pairs{pair}
	if pair.IsEmpty() {
		var open []TradeOrderResponse
		useWebsocket := e.canUseWebsocketAPIForOrders()
		if err := e.sendOnShare(ctx, spotCancelAllListingRate, spotOpenOrdersAllRate, func(ctx context.Context, f request.EndpointLimit) (err error) {
			if useWebsocket {
				open, err = e.wsCurrentOpenOrdersAtRate(ctx, currency.EMPTYPAIR, f)
			} else {
				open, err = e.openOrdersAtRate(ctx, currency.EMPTYPAIR, f)
			}
			return err
		}); err != nil {
			return err
		}
		var err error
		var symbols []string
		for i := range open {
			symbols = appendSymbol(symbols, open[i].Symbol)
		}
		if pairs, err = e.symbolPairs(symbols, asset.Spot); err != nil {
			return err
		}
	}
	var errs error
	for _, p := range pairs {
		if e.canUseWebsocketAPIForOrders() {
			cancelled, err := e.WebsocketCancelOpenOrders(ctx, p)
			if err != nil {
				errs = common.AppendError(errs, cancelAllPairError(p, err))
				continue
			}
			for i := range cancelled {
				if len(cancelled[i].OrderReports) == 0 {
					resp.Add(strconv.FormatUint(cancelled[i].OrderID, 10), cancelled[i].Status)
				}
				for j := range cancelled[i].OrderReports {
					resp.Add(strconv.FormatUint(cancelled[i].OrderReports[j].OrderID, 10), cancelled[i].OrderReports[j].Status)
				}
			}
			continue
		}
		cancelled, err := e.CancelAllOpenOrderOnSymbol(ctx, p)
		if err != nil {
			errs = common.AppendError(errs, cancelAllPairError(p, err))
			continue
		}
		for i := range cancelled {
			if len(cancelled[i].OrderReports) == 0 {
				resp.Add(strconv.FormatUint(cancelled[i].OrderID, 10), cancelled[i].Status)
			}
			for j := range cancelled[i].OrderReports {
				resp.Add(strconv.FormatUint(cancelled[i].OrderReports[j].OrderID, 10), cancelled[i].OrderReports[j].Status)
			}
		}
	}
	return errs
}

// cancelAllMarginOrders cancels the open margin orders and order lists of pair, or of every cross margin symbol with
// open orders; isolated margin requires the pair
func (e *Exchange) cancelAllMarginOrders(ctx context.Context, pair currency.Pair, isIsolated bool, resp *order.CancelAllResponse) error {
	pairs := currency.Pairs{pair}
	if pair.IsEmpty() {
		if isIsolated {
			return fmt.Errorf("%w: isolated margin orders are cancelled by pair", currency.ErrCurrencyPairEmpty)
		}
		open, err := e.GetMarginAccountsOpenOrders(ctx, currency.EMPTYPAIR, false)
		if err != nil {
			return fmt.Errorf("error listing the cross margin account's open orders: %w", err)
		}
		var symbols []string
		for i := range open {
			symbols = appendSymbol(symbols, open[i].Symbol)
		}
		if pairs, err = e.symbolPairs(symbols, asset.Margin); err != nil {
			return err
		}
	}
	var errs error
	for _, p := range pairs {
		cancelled, err := e.CancelAllOpenMarginAccountOrdersOnSymbol(ctx, p, isIsolated)
		if err != nil {
			errs = common.AppendError(errs, cancelAllPairError(p, err))
			continue
		}
		for i := range cancelled {
			if len(cancelled[i].OrderReports) == 0 {
				resp.Add(strconv.FormatUint(cancelled[i].OrderID, 10), cancelled[i].Status)
			}
			for j := range cancelled[i].OrderReports {
				resp.Add(strconv.FormatUint(cancelled[i].OrderReports[j].OrderID, 10), cancelled[i].OrderReports[j].Status)
			}
		}
	}
	return errs
}

// isolatedAccountPairs returns the requested pairs with an enabled isolated margin account or, when none or only an empty
// one is requested, as order.FilterOrdersByPairs takes it, every enabled account's pair. The accounts say which symbols
// can have isolated margin orders, which Binance lists by symbol alone
func (e *Exchange) isolatedAccountPairs(ctx context.Context, requested currency.Pairs) (currency.Pairs, error) {
	everyAccount := len(requested) == 0 || len(requested) == 1 && requested[0].IsEmpty()
	pairs := make(map[string]currency.Pair, len(requested))
	for _, p := range requested {
		if p.IsEmpty() {
			continue
		}
		symbol, err := e.FormatSymbol(p, asset.Margin)
		if err != nil {
			return nil, err
		}
		pairs[symbol] = p
	}
	info, err := e.GetIsolatedMarginAccountInfo(ctx, nil)
	if err != nil {
		if isMissingMarginAccount(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("error listing the isolated margin accounts: %w", err)
	}
	var enabled currency.Pairs
	for i := range info.Assets {
		account := &info.Assets[i]
		p, ok := pairs[account.Symbol]
		if !account.Enabled || !ok && !everyAccount {
			continue
		}
		if !ok {
			if p, err = e.MatchSymbolWithAvailablePairs(account.Symbol, asset.Margin, false); err != nil {
				// Its symbol alone does not say where its base currency ends
				if p, err = currency.NewPairFromString(account.BaseAsset.Asset.String() + currency.DashDelimiter + account.QuoteAsset.Asset.String()); err != nil {
					return nil, fmt.Errorf("error naming the pair of isolated margin account %q: %w", account.Symbol, err)
				}
			}
		}
		enabled = append(enabled, p)
	}
	return enabled, nil
}

// cancelAllIsolatedAccountOrders cancels the open orders and order lists of pair's isolated margin account, or of every
// enabled isolated account when the pair is empty. It returns errs, the error of cancelling the cross margin account's
// orders, with its own. A missing cross margin account is an error only without an enabled isolated one
func (e *Exchange) cancelAllIsolatedAccountOrders(ctx context.Context, pair currency.Pair, errs error, resp *order.CancelAllResponse) error {
	pairs, err := e.isolatedAccountPairs(ctx, currency.Pairs{pair})
	if err != nil {
		return common.AppendError(errs, err)
	}
	// An empty pair's orders are cancelled only once Binance has listed them, so their account is not missing
	listed := pair.IsEmpty() && errors.As(errs, new(cancelPairError))
	if len(pairs) != 0 && !listed && isMissingMarginAccount(errs) {
		errs = nil
	}
	for _, p := range pairs {
		errs = common.AppendError(errs, e.cancelAllMarginOrders(ctx, p, true, resp))
	}
	return errs
}

// cancelPairError marks an error of cancelling a pair's orders. It wraps that error alone, as common.AppendError can
// lose Binance's own from one that wraps two
type cancelPairError struct{ error }

func (e cancelPairError) Unwrap() error { return e.error }

// cancelAllPairError returns the error of cancelling every open spot or margin order of a pair, or nil when Binance
// rejected the request because the pair had no open order left to cancel
func cancelAllPairError(p currency.Pair, err error) error {
	if isUnknownOrder(err) {
		return nil
	}
	return cancelPairError{fmt.Errorf("error cancelling %s orders: %w", p, err)}
}

// cancelAllPairs returns the pairs of the listed symbols, whose open orders of this kind are to be cancelled. If the
// listing failed with listErr, or a symbol is too short to name a pair, it returns the enabled pairs and the error
// instead, as any of them can have open orders
func (e *Exchange) cancelAllPairs(a asset.Item, kind string, symbols []string, listErr error) (currency.Pairs, error) {
	if listErr == nil {
		var pairs currency.Pairs
		if pairs, listErr = e.symbolPairs(symbols, a); listErr == nil {
			return pairs, nil
		}
	}
	// GetEnabledPairs would return none of them if one is no longer available
	pairs, err := e.CurrencyPairs.GetPairs(a, true)
	return pairs, common.AppendError(fmt.Errorf("error listing the open %s: %w", kind, listErr), err)
}

// cancelAllUSDTMarginedOrders cancels the open orders and open algo orders of pair, or of every symbol with orders of
// either kind open
func (e *Exchange) cancelAllUSDTMarginedOrders(ctx context.Context, pair currency.Pair) error {
	orderPairs, algoPairs := currency.Pairs{pair}, currency.Pairs{pair}
	var ordersErr, algoErr error
	if pair.IsEmpty() {
		var open []USDTMarginedFuturesOrderResponse
		ordersErr = e.sendOnShare(ctx, usdtMarginedFuturesCancelAllListingRate, usdtMarginedFuturesGetAllOpenOrdersRate, func(ctx context.Context, f request.EndpointLimit) (err error) {
			open, err = e.usdtMarginedFuturesAllAccountOpenOrdersAtRate(ctx, currency.EMPTYPAIR, f)
			return err
		})
		var openAlgo []USDTMarginedFuturesAlgoOrderResponse
		algoErr = e.sendOnShare(ctx, usdtMarginedFuturesCancelAllListingRate, usdtMarginedFuturesOpenAlgoOrdersAllRate, func(ctx context.Context, f request.EndpointLimit) (err error) {
			openAlgo, err = e.usdtMarginedFuturesCurrentAllAlgoOpenOrdersAtRate(ctx, "", currency.EMPTYPAIR, 0, f)
			return err
		})
		var symbols, algoSymbols []string
		for i := range open {
			symbols = appendSymbol(symbols, open[i].Symbol)
		}
		for i := range openAlgo {
			algoSymbols = appendSymbol(algoSymbols, openAlgo[i].Symbol)
		}
		orderPairs, ordersErr = e.cancelAllPairs(asset.USDTMarginedFutures, "orders", symbols, ordersErr)
		algoPairs, algoErr = e.cancelAllPairs(asset.USDTMarginedFutures, "algo orders", algoSymbols, algoErr)
	}
	errs := common.AppendError(ordersErr, algoErr)
	for _, p := range orderPairs {
		if err := e.USDTMarginedFuturesCancelAllOpenOrders(ctx, p); err != nil {
			errs = common.AppendError(errs, fmt.Errorf("error cancelling %s orders: %w", p, err))
		}
	}
	for _, p := range algoPairs {
		if err := e.USDTMarginedFuturesCancelAllAlgoOpenOrders(ctx, p); err != nil {
			errs = common.AppendError(errs, fmt.Errorf("error cancelling %s algo orders: %w", p, err))
		}
	}
	return errs
}

// cancelAllCoinMarginedOrders cancels the open orders and open algo orders of pair, or of every symbol with orders of
// either kind open
func (e *Exchange) cancelAllCoinMarginedOrders(ctx context.Context, pair currency.Pair) error {
	orderPairs, algoPairs := currency.Pairs{pair}, currency.Pairs{pair}
	var ordersErr, algoErr error
	if pair.IsEmpty() {
		var open []CoinMarginedFuturesOrderDetailResponse
		ordersErr = e.sendOnShare(ctx, coinMarginedFuturesCancelAllListingRate, coinMarginedFuturesGetAllOpenOrdersRate, func(ctx context.Context, f request.EndpointLimit) (err error) {
			open, err = e.getFuturesAllOpenOrders(ctx, currency.EMPTYPAIR, currency.EMPTYCODE, f)
			return err
		})
		var openAlgo []USDTMarginedFuturesAlgoOrderResponse
		algoErr = e.sendOnShare(ctx, coinMarginedFuturesCancelAllListingRate, coinMarginedFuturesOpenAlgoOrdersAllRate, func(ctx context.Context, f request.EndpointLimit) (err error) {
			openAlgo, err = e.futuresCurrentAllAlgoOpenOrders(ctx, "", currency.EMPTYPAIR, 0, f)
			return err
		})
		var symbols, algoSymbols []string
		for i := range open {
			symbols = appendSymbol(symbols, open[i].Symbol)
		}
		for i := range openAlgo {
			algoSymbols = appendSymbol(algoSymbols, openAlgo[i].Symbol)
		}
		orderPairs, ordersErr = e.cancelAllPairs(asset.CoinMarginedFutures, "orders", symbols, ordersErr)
		algoPairs, algoErr = e.cancelAllPairs(asset.CoinMarginedFutures, "algo orders", algoSymbols, algoErr)
	}
	errs := common.AppendError(ordersErr, algoErr)
	for _, p := range orderPairs {
		if _, err := e.CoinMarginedFuturesCancelAllOpenOrders(ctx, p); err != nil {
			errs = common.AppendError(errs, fmt.Errorf("error cancelling %s orders: %w", p, err))
		}
	}
	for _, p := range algoPairs {
		if err := e.CoinMarginedFuturesCancelAllAlgoOpenOrders(ctx, p); err != nil {
			errs = common.AppendError(errs, fmt.Errorf("error cancelling %s algo orders: %w", p, err))
		}
	}
	return errs
}

// cancelAllOptionsOrders cancels the open orders of pair, or of every symbol with open orders
func (e *Exchange) cancelAllOptionsOrders(ctx context.Context, pair currency.Pair) error {
	pairs := currency.Pairs{pair}
	if pair.IsEmpty() {
		var open []OptionsOpenOrderResponse
		if err := e.sendOnShare(ctx, optionsCancelAllListingRate, optionsAllQueryOpenOrdersRate, func(ctx context.Context, f request.EndpointLimit) (err error) {
			open, err = e.getCurrentOpenOptionsOrdersAtRate(ctx, &OptionsOpenOrdersRequest{}, f)
			return err
		}); err != nil {
			return err
		}
		var err error
		var symbols []string
		for i := range open {
			symbols = appendSymbol(symbols, open[i].Symbol)
		}
		if pairs, err = e.symbolPairs(symbols, asset.Options); err != nil {
			return err
		}
	}
	var errs error
	for _, p := range pairs {
		if err := e.CancelAllOptionOrdersOnSpecificSymbol(ctx, p); err != nil {
			errs = common.AppendError(errs, fmt.Errorf("error cancelling %s orders: %w", p, err))
		}
	}
	return errs
}

// GetOrderInfo returns an order's details. A USDⓈ-M or COIN-M algo order ID is looked up as an algo order's, and an
// untagged ID as the pair's order or algo order with it, as futuresOrderInfo finds; a spot or margin order list ID is
// looked up as an OCO order list's, and an untagged ID as the pair's order or order list with it, as spotOrderInfo and
// marginOrderInfo find
func (e *Exchange) GetOrderInfo(ctx context.Context, orderID string, pair currency.Pair, a asset.Item) (*order.Detail, error) {
	ctx = e.signingContext(ctx)
	if pair.IsEmpty() {
		return nil, currency.ErrCurrencyPairEmpty
	}
	if orderID == "" {
		return nil, order.ErrOrderIDNotSet
	}
	switch a {
	case asset.USDTMarginedFutures, asset.CoinMarginedFutures:
		return e.futuresOrderInfo(ctx, orderID, pair, a)
	case asset.Spot:
		return e.spotOrderInfo(ctx, orderID, pair)
	case asset.Margin:
		return e.marginOrderInfo(ctx, orderID, pair)
	}
	id, err := parseOrderID(orderID)
	if err != nil {
		return nil, err
	}
	var d order.Detail
	switch a {
	case asset.Options:
		var o *OptionsOrderStatusResponse
		if o, err = e.GetSingleEOptionsOrder(ctx, pair, "", id); err != nil {
			return nil, err
		}
		d, err = e.optionsOrderDetail(&o.OptionsOrder, o.CreateTime.Time(), o.PostOnly, pair)
	default:
		return nil, fmt.Errorf("%w: %s", asset.ErrNotSupported, a)
	}
	if err != nil {
		return nil, fmt.Errorf("error converting %s order %s: %w", a, orderID, err)
	}
	return &d, nil
}

// futuresOrderInfo returns the details of a USDⓈ-M or COIN-M order or algo order. An algo order ID is looked up as an
// algo order's. Binance numbers algo orders apart from other orders and callers can hold its algo IDs, so an untagged
// ID is looked up as both, and errAmbiguousOrderID is returned when pair has both. An order found is returned when the
// algo order lookup fails
func (e *Exchange) futuresOrderInfo(ctx context.Context, orderID string, pair currency.Pair, a asset.Item) (*order.Detail, error) {
	id, isAlgo, err := parseFuturesOrderID(orderID)
	if err != nil {
		return nil, err
	}
	rate := usdtMarginedFuturesDefaultRate
	if a == asset.CoinMarginedFutures {
		rate = coinMarginedFuturesDefaultRate
	}
	if isAlgo {
		algo, err := e.pairAlgoOrder(ctx, a, pair, id, "", rate)
		if err != nil {
			return nil, err
		}
		return e.algoOrderInfo(a, algo, pair)
	}
	var d order.Detail
	var orderErr error
	if a == asset.CoinMarginedFutures {
		var o *CoinMarginedFuturesOrderDetailResponse
		if o, orderErr = e.CoinMarginedFuturesGetOrderData(ctx, pair, id, ""); orderErr == nil {
			d, err = e.coinMarginedFuturesOrderDetail(o, pair)
		}
	} else {
		var o *USDTMarginedFuturesOrderResponse
		if o, orderErr = e.USDTMarginedFuturesGetOrderData(ctx, pair, id, ""); orderErr == nil {
			d, err = e.usdtMarginedFuturesOrderDetail(o, pair)
		}
	}
	if orderErr != nil && !errors.Is(orderErr, order.ErrOrderNotFound) {
		return nil, orderErr
	}
	algo, algoErr := e.pairAlgoOrder(ctx, a, pair, id, "", rate)
	switch {
	case orderErr != nil && algoErr != nil && !isUnknownOrder(algoErr):
		return nil, algoErr
	case algoErr == nil && orderErr == nil:
		return nil, fmt.Errorf("%w: %s on %s %s; look the algo order up as %s", errAmbiguousOrderID, orderID, a, pair, formatAlgoOrderID(algo.AlgoID))
	case algoErr == nil:
		return e.algoOrderInfo(a, algo, pair)
	case orderErr != nil:
		return nil, orderErr
	case err != nil:
		return nil, fmt.Errorf("error converting %s order %s: %w", a, orderID, err)
	}
	return &d, nil
}

// algoOrderInfo converts pair's USDⓈ-M or COIN-M algo order as Query Algo Order returns it
func (e *Exchange) algoOrderInfo(a asset.Item, algo *USDTMarginedFuturesAlgoOrderResponse, pair currency.Pair) (*order.Detail, error) {
	d, err := e.algoOrderDetail(a, algo, pair)
	if err != nil {
		return nil, fmt.Errorf("error converting %s order %s: %w", a, d.OrderID, err)
	}
	// The query alone reports the quantity the triggered order filled. A close position order is placed without a
	// quantity, so its fills can exceed it
	d.ExecutedAmount = algo.ActualQuantity.Float64()
	d.RemainingAmount = max(remainingAmount(algo.Quantity, algo.ActualQuantity), 0)
	return &d, nil
}

// spotOrderInfo returns a spot order's or OCO order list's details. An order list ID is looked up as an order list's.
// Binance numbers order lists apart from orders and callers can hold its order list IDs, so an untagged ID is looked up
// as both, and errAmbiguousOrderListID is returned when pair has both. An order found is returned when the order list
// lookup fails
func (e *Exchange) spotOrderInfo(ctx context.Context, orderID string, pair currency.Pair) (*order.Detail, error) {
	id, isList, err := parseSpotOrderID(orderID)
	if err != nil {
		return nil, err
	}
	if isList {
		list, err := e.spotOrderList(ctx, id, "", pair, getOneCancelsTheOtherListRate)
		if err != nil {
			return nil, err
		}
		return e.orderListInfo(asset.Spot, list.OrderListID, list.ListClientOrderID, list.ListOrderStatus, list.TransactionTime.Time(), pair)
	}
	o, orderErr := e.spotOrder(ctx, pair, id, "", spotOrderQueryRate)
	if orderErr != nil && !errors.Is(orderErr, order.ErrOrderNotFound) {
		return nil, orderErr
	}
	list, listErr := e.spotOrderList(ctx, id, "", pair, getOneCancelsTheOtherListRate)
	switch {
	case orderErr != nil && listErr != nil && !errors.Is(listErr, order.ErrOrderNotFound):
		return nil, listErr
	case listErr == nil && orderErr == nil:
		return nil, fmt.Errorf("%w: %s on %s %s; look the order list up as %s", errAmbiguousOrderListID, orderID, asset.Spot, pair, formatOrderListID(list.OrderListID))
	case listErr == nil:
		return e.orderListInfo(asset.Spot, list.OrderListID, list.ListClientOrderID, list.ListOrderStatus, list.TransactionTime.Time(), pair)
	case orderErr != nil:
		return nil, common.AppendError(orderErr, listErr)
	}
	d, err := e.spotOrderDetail(o, pair)
	if err != nil {
		return nil, fmt.Errorf("error converting %s order %s: %w", asset.Spot, orderID, err)
	}
	return &d, nil
}

// marginOrderInfo returns a margin order's or OCO order list's details, looked up in the cross margin account and then
// the isolated one, since the request carries no margin type. An order list ID is looked up as an order list's. Binance
// numbers order lists apart from orders and callers can hold its order list IDs, so an untagged ID is looked up as
// both, and errAmbiguousOrderListID is returned when pair has both. An order found is returned when the order list
// lookup fails
func (e *Exchange) marginOrderInfo(ctx context.Context, orderID string, pair currency.Pair) (*order.Detail, error) {
	id, isList, err := parseSpotOrderID(orderID)
	if err != nil {
		return nil, err
	}
	bothAccounts := []bool{false, true}
	if isList {
		list, err := e.marginOrderList(ctx, id, "", pair, bothAccounts)
		if err != nil {
			return nil, err
		}
		return e.marginOrderListInfo(list, pair)
	}
	o, orderErr := e.marginOrder(ctx, pair, id, "", bothAccounts)
	if orderErr != nil && !errors.Is(orderErr, order.ErrOrderNotFound) {
		return nil, orderErr
	}
	list, listErr := e.marginOrderList(ctx, id, "", pair, bothAccounts)
	switch {
	case orderErr != nil && listErr != nil && !errors.Is(listErr, order.ErrOrderNotFound):
		return nil, listErr
	case listErr == nil && orderErr == nil:
		return nil, fmt.Errorf("%w: %s on %s %s; look the order list up as %s", errAmbiguousOrderListID, orderID, asset.Margin, pair, formatOrderListID(list.OrderListID))
	case listErr == nil:
		return e.marginOrderListInfo(list, pair)
	case orderErr != nil:
		return nil, common.AppendError(orderErr, listErr)
	}
	d, err := e.marginOrderDetail(o, pair)
	if err != nil {
		return nil, fmt.Errorf("error converting %s order %s: %w", asset.Margin, orderID, err)
	}
	return &d, nil
}

// spotOrder returns pair's spot order orderID or, when orderID is 0, clientOrderID, through the WebSocket API when it can
// be used for orders and REST otherwise, drawing on f
func (e *Exchange) spotOrder(ctx context.Context, pair currency.Pair, orderID uint64, clientOrderID string, f request.EndpointLimit) (*TradeOrderResponse, error) {
	if e.canUseWebsocketAPIForOrders() {
		return e.wsQueryOrderAtRate(ctx, pair, orderID, clientOrderID, f)
	}
	return e.queryOrderAtRate(ctx, pair, clientOrderID, orderID, f)
}

// spotOrderList returns pair's spot OCO order list with orderListID, unless it is 0, and listClientOrderID, unless it is
// empty, through the WebSocket API when it can be used for orders and REST otherwise, drawing on f.
// order.ErrOrderNotFound is returned when pair has no such OCO order list
func (e *Exchange) spotOrderList(ctx context.Context, orderListID uint64, listClientOrderID string, pair currency.Pair, f request.EndpointLimit) (*OneCancelsTheOtherOrderResponse, error) {
	var list *OneCancelsTheOtherOrderResponse
	var err error
	if e.canUseWebsocketAPIForOrders() {
		list, err = e.wsQueryOneCancelsTheOtherOrderAtRate(ctx, orderListID, listClientOrderID, f)
	} else {
		list, err = e.getOneCancelsTheOtherOrdersAtRate(ctx, orderListID, listClientOrderID, f)
	}
	if err != nil {
		return nil, cancelError(fmt.Errorf("error fetching order list: %w", err))
	}
	if err := e.checkPairOrderList(asset.Spot, pair, list.Symbol, list.ContingencyType, list.OrderListID, list.ListClientOrderID, orderListID, listClientOrderID); err != nil {
		return nil, err
	}
	return list, nil
}

// marginOrder returns pair's margin order orderID or, when orderID is 0, clientOrderID, from the margin accounts isolated
// names, as marginLookup finds
func (e *Exchange) marginOrder(ctx context.Context, pair currency.Pair, orderID uint64, clientOrderID string, isolated []bool) (*MarginTradeOrderResponse, error) {
	return marginLookup(isolated, "order", func(isIsolated bool) (*MarginTradeOrderResponse, error) {
		return e.GetMarginAccountsOrder(ctx, pair, isIsolated, orderID, clientOrderID)
	})
}

// marginOrderList returns pair's margin OCO order list with orderListID, unless it is 0, and listClientOrderID, unless
// it is empty, from the margin accounts isolated names, as marginLookup finds. Each account's answer is checked, as the
// cross margin account's lookups take no symbol and either account may answer a lookup naming both IDs by one of them,
// so an order list of another symbol, or without each ID, does not rule out the next account's
func (e *Exchange) marginOrderList(ctx context.Context, orderListID uint64, listClientOrderID string, pair currency.Pair, isolated []bool) (*MarginOrderListResponse, error) {
	return marginLookup(isolated, "order list", func(isIsolated bool) (*MarginOrderListResponse, error) {
		// Cross margin order list queries take no symbol, isolated ones require it
		symbol := currency.EMPTYPAIR
		if isIsolated {
			symbol = pair
		}
		list, err := e.GetMarginAccountOneCancelsTheOtherOrder(ctx, symbol, isIsolated, orderListID, listClientOrderID)
		if err != nil {
			return nil, err
		}
		if err := e.checkPairOrderList(asset.Margin, pair, list.Symbol, list.ContingencyType, list.OrderListID, list.ListClientOrderID, orderListID, listClientOrderID); err != nil {
			return nil, err
		}
		return list, nil
	})
}

// marginLookup returns what fetch finds in the first of the margin accounts isolated names, the cross margin account as
// false and the isolated one as true, to have it, trying the next account after an error Binance answered with or one
// wrapping order.ErrOrderNotFound, as fetch returns for an answer that is not what it looks for. The error wraps
// order.ErrOrderNotFound only when no account has it: each answered that it is unknown or that there is no such margin
// account, and one or both that it is unknown. Otherwise the error is the first answer that cannot rule the account out
func marginLookup[T any](isolated []bool, what string, fetch func(isIsolated bool) (*T, error)) (*T, error) {
	var errs, inconclusive error
	for _, isIsolated := range isolated {
		found, err := fetch(isIsolated)
		if err == nil {
			return found, nil
		}
		account := "cross"
		if isIsolated {
			account = "isolated"
		}
		err = fmt.Errorf("error fetching %s margin %s: %w", account, what, err)
		if inconclusive == nil && !isUnknownOrder(err) && !isMissingMarginAccount(err) {
			inconclusive = err
		}
		errs = common.AppendError(errs, cancelError(err))
		if !errors.Is(err, errAPIResponse) && !errors.Is(err, order.ErrOrderNotFound) {
			break
		}
	}
	if inconclusive != nil {
		return nil, inconclusive
	}
	return nil, errs
}

// checkPairOrderList returns order.ErrOrderNotFound unless an order list a lookup found, with symbol, contingencyType,
// orderListID and listClientOrderID, is pair's OCO order list with the lookup's wantOrderListID, unless it is 0, and
// wantListClientOrderID, unless it is empty: order list lookups other than the isolated margin account's take no
// symbol, other contingency types, such as OTO lists, are not OCO orders, whose orders are found by their own order IDs,
// and Binance's WebSocket API answers a lookup naming both IDs by the list client order ID alone
func (e *Exchange) checkPairOrderList(a asset.Item, pair currency.Pair, symbol, contingencyType string, orderListID uint64, listClientOrderID string, wantOrderListID uint64, wantListClientOrderID string) error {
	formatted, err := e.FormatSymbol(pair, a)
	if err != nil {
		return err
	}
	if symbol != formatted || contingencyType != oneCancelsTheOtherContingencyType {
		return fmt.Errorf("%w: no %s OCO order list has the ID", order.ErrOrderNotFound, formatted)
	}
	if wantOrderListID != 0 && orderListID != wantOrderListID || wantListClientOrderID != "" && listClientOrderID != wantListClientOrderID {
		return fmt.Errorf("%w: no %s OCO order list has each ID", order.ErrOrderNotFound, formatted)
	}
	return nil
}

// marginOrderListInfo converts pair's margin OCO order list, with the account it belongs to, which cancellations need
func (e *Exchange) marginOrderListInfo(list *MarginOrderListResponse, pair currency.Pair) (*order.Detail, error) {
	d, err := e.orderListInfo(asset.Margin, list.OrderListID, list.ListClientOrderID, list.ListOrderStatus, list.TransactionTime.Time(), pair)
	if err != nil {
		return nil, err
	}
	d.MarginType = marginAccountType(list.IsIsolated)
	return d, nil
}

// orderListInfo converts pair's OCO order list as GetOrderInfo returns it
func (e *Exchange) orderListInfo(a asset.Item, orderListID uint64, listClientOrderID, listOrderStatus string, transactionTime time.Time, pair currency.Pair) (*order.Detail, error) {
	d, err := e.orderListDetail(a, orderListID, listClientOrderID, listOrderStatus, transactionTime, pair)
	if err != nil {
		return nil, fmt.Errorf("error converting %s order list %d: %w", a, orderListID, err)
	}
	return &d, nil
}

// GetDepositAddress returns a deposit address for a specified currency, on its default network when chain is empty
func (e *Exchange) GetDepositAddress(ctx context.Context, cryptocurrency currency.Code, _, chain string) (*deposit.Address, error) {
	addr, err := e.GetDepositAddressForCurrency(ctx, cryptocurrency, chain, 0)
	if err != nil {
		return nil, err
	}
	return &deposit.Address{
		Address: addr.Address,
		Tag:     addr.Tag,
		Chain:   chain,
	}, nil
}

// WithdrawCryptocurrencyFunds returns a withdrawal ID when a withdrawal is
// submitted
func (e *Exchange) WithdrawCryptocurrencyFunds(ctx context.Context, withdrawRequest *withdraw.Request) (*withdraw.ExchangeResponse, error) {
	if err := withdrawRequest.Validate(); err != nil {
		return nil, err
	}
	// The address book name is not sent, as Binance saves the address under it
	resp, err := e.WithdrawCrypto(ctx, &WithdrawRequest{
		Coin:            withdrawRequest.Currency,
		WithdrawOrderID: withdrawRequest.ClientOrderID,
		Network:         withdrawRequest.Crypto.Chain,
		Address:         withdrawRequest.Crypto.Address,
		AddressTag:      withdrawRequest.Crypto.AddressTag,
		Amount:          withdrawRequest.Amount,
	})
	if err != nil {
		return nil, err
	}
	return &withdraw.ExchangeResponse{ID: resp.ID}, nil
}

// WithdrawFiatFunds returns a withdrawal ID when a
// withdrawal is submitted
func (e *Exchange) WithdrawFiatFunds(_ context.Context, _ *withdraw.Request) (*withdraw.ExchangeResponse, error) {
	return nil, common.ErrFunctionNotSupported
}

// WithdrawFiatFundsToInternationalBank returns a withdrawal ID when a
// withdrawal is submitted
func (e *Exchange) WithdrawFiatFundsToInternationalBank(_ context.Context, _ *withdraw.Request) (*withdraw.ExchangeResponse, error) {
	return nil, common.ErrFunctionNotSupported
}

// GetFeeByType returns an estimate of fee based on type of transaction
func (e *Exchange) GetFeeByType(ctx context.Context, feeBuilder *exchange.FeeBuilder) (float64, error) {
	if err := common.NilGuard(feeBuilder); err != nil {
		return 0, err
	}
	if !e.AreCredentialsValid(ctx) && feeBuilder.FeeType == exchange.CryptocurrencyTradeFee {
		feeBuilder.FeeType = exchange.OfflineTradeFee
	}
	return e.GetFee(ctx, feeBuilder)
}

// orderPair returns an order's pair: the pair its orders were requested for, or its symbol's when every symbol's orders
// were requested
func (e *Exchange) orderPair(requested currency.Pair, symbol string, a asset.Item) (currency.Pair, error) {
	if !requested.IsEmpty() {
		return requested, nil
	}
	return e.userDataPair(symbol, a)
}

// appendListedOrder adds an order of a listing to orders. An order whose symbol has no pair or whose values cannot be
// converted is kept without them, with a logged warning, so that one odd order neither fails the listing nor goes
// missing from it
func (e *Exchange) appendListedOrder(orders []order.Detail, a asset.Item, orderID string, requested currency.Pair, symbol string, convert func(currency.Pair) (order.Detail, error)) []order.Detail {
	pair, err := e.orderPair(requested, symbol, a)
	if err != nil {
		e.logOrderIssue(a, orderID, err)
	}
	d, err := convert(pair)
	if err != nil {
		e.logOrderIssue(a, orderID, err)
	}
	return append(orders, d)
}

// requestedPairs maps symbols to the requested pairs, each as the available pair it equals, if any. In a listing of every
// symbol, an order on a requested symbol takes the requested pair: the available one can be split at another place or
// change during the request, and the filter would then drop the order
func (e *Exchange) requestedPairs(requested currency.Pairs, a asset.Item) (map[string]currency.Pair, error) {
	bySymbol := make(map[string]currency.Pair, len(requested))
	for _, pair := range requested {
		if pair.IsEmpty() {
			continue
		}
		symbol, err := e.FormatSymbol(pair, a)
		if err != nil {
			return nil, err
		}
		if available, err := e.MatchSymbolWithAvailablePairs(symbol, a, a != asset.Spot && a != asset.Margin); err == nil && available.Equal(pair) {
			pair = available
		}
		bySymbol[symbol] = pair
	}
	return bySymbol, nil
}

// marginAccountType returns the margin type of a margin account order
func marginAccountType(isIsolated bool) margin.Type {
	if isIsolated {
		return margin.Isolated
	}
	return margin.Multi
}

// timeIfClosed returns t if status IsInactive, otherwise returns an empty time
func timeIfClosed(status order.Status, t time.Time) time.Time {
	if status.IsInactive() {
		return t
	}
	return time.Time{}
}

// setFilledCost sets a spot or margin order's cost and average price from the quote amount its fills total, which
// Binance reports as negative for historical orders whose total is not available
func setFilledCost(d *order.Detail, cumulativeQuote, executed types.Number) {
	if executed <= 0 || cumulativeQuote < 0 {
		return
	}
	d.Cost = cumulativeQuote.Float64()
	d.CostAsset = d.Pair.Quote
	d.AverageExecutedPrice = averagePrice(cumulativeQuote, executed)
}

// trailingOrderType returns t, or its trailing form when it is a stop type and trailingDelta isn't zero. Binance reports a
// spot trailing stop as the stop loss type it was placed as, with its trailing delta beside it
func trailingOrderType(t order.Type, trailingDelta uint64) order.Type {
	if trailingDelta != 0 {
		switch t {
		case order.StopMarket:
			return order.TrailingStop
		case order.StopLimit:
			return order.TrailingStopLimit
		}
	}
	return t
}

// spotTimeInForce returns the time in force of a spot or margin order of type t. Binance reports a LIMIT_MAKER order,
// its post only type, as good till cancel, which reads as post only, as SubmitOrder reports it
func spotTimeInForce(t order.Type, tif order.TimeInForce) order.TimeInForce {
	if t == order.LimitMaker {
		return order.PostOnly
	}
	return tif
}

// spotOrderDetail converts a spot order as the order queries return it. Values that cannot be converted are left
// unset and returned as the error
func (e *Exchange) spotOrderDetail(o *TradeOrderResponse, pair currency.Pair) (order.Detail, error) {
	vars, err := compatibleOrderVars(asset.Spot, o.Side, o.Status, o.Type, o.TimeInForce)
	d := order.Detail{
		TimeInForce:    spotTimeInForce(vars.OrderType, vars.TimeInForce),
		Price:          o.Price.Float64(),
		Amount:         o.OriginalQuantity.Float64(),
		TriggerPrice:   o.StopPrice.Float64(),
		QuoteAmount:    o.OriginalQuoteOrderQuantity.Float64(),
		ExecutedAmount: o.ExecutedQuantity.Float64(),
		Exchange:       e.Name,
		OrderID:        strconv.FormatUint(o.OrderID, 10),
		ClientOrderID:  o.ClientOrderID,
		Type:           vars.OrderType,
		Side:           vars.Side,
		Status:         vars.Status,
		AssetType:      asset.Spot,
		Date:           o.Time.Time(),
		LastUpdated:    o.UpdateTime.Time(),
		CloseTime:      timeIfClosed(vars.Status, o.UpdateTime.Time()),
		Pair:           pair,
	}
	d.RemainingAmount = spotRemainingAmount(o.OriginalQuantity, o.ExecutedQuantity, o.PreventedQuantity)
	d.Type = trailingOrderType(d.Type, o.TrailingDeltaInBasisPoints)
	setFilledCost(&d, o.CumulativeQuoteQuantity, o.ExecutedQuantity)
	return d, err
}

// marginOrderDetail converts a margin order. Values that cannot be converted are left unset and returned as the error
func (e *Exchange) marginOrderDetail(o *MarginTradeOrderResponse, pair currency.Pair) (order.Detail, error) {
	vars, err := compatibleOrderVars(asset.Margin, o.Side, o.Status, o.Type, o.TimeInForce)
	d := order.Detail{
		TimeInForce:    spotTimeInForce(vars.OrderType, vars.TimeInForce),
		Price:          o.Price.Float64(),
		Amount:         o.OriginalQuantity.Float64(),
		TriggerPrice:   o.StopPrice.Float64(),
		ExecutedAmount: o.ExecutedQuantity.Float64(),
		Exchange:       e.Name,
		OrderID:        strconv.FormatUint(o.OrderID, 10),
		ClientOrderID:  o.ClientOrderID,
		Type:           vars.OrderType,
		Side:           vars.Side,
		Status:         vars.Status,
		AssetType:      asset.Margin,
		Date:           o.Time.Time(),
		LastUpdated:    o.UpdateTime.Time(),
		CloseTime:      timeIfClosed(vars.Status, o.UpdateTime.Time()),
		Pair:           pair,
		MarginType:     marginAccountType(o.IsIsolated),
	}
	d.RemainingAmount = remainingAmount(o.OriginalQuantity, o.ExecutedQuantity)
	setFilledCost(&d, o.CumulativeQuoteQuantity, o.ExecutedQuantity)
	return d, err
}

// oneCancelsTheOtherContingencyType is the contingency type of OCO order lists. The order list endpoints and listStatus
// events also carry other contingency types, such as OTO lists, which are not OCO orders; their orders are listed as
// orders
const oneCancelsTheOtherContingencyType = "OCO"

// orderListDetail converts an OCO order list, which GCT tracks as one order identified by its order list ID, tagged as
// an order list's; the list queries report neither the side nor the amounts of its orders. Values that cannot be
// converted are left unset and returned as the error
func (e *Exchange) orderListDetail(a asset.Item, orderListID uint64, listClientOrderID, listOrderStatus string, transactionTime time.Time, pair currency.Pair) (order.Detail, error) {
	status, err := orderListStatus(listOrderStatus)
	return order.Detail{
		Exchange:      e.Name,
		OrderID:       formatOrderListID(orderListID),
		ClientOrderID: listClientOrderID,
		Type:          order.OCO,
		Status:        status,
		AssetType:     a,
		Date:          transactionTime,
		LastUpdated:   transactionTime,
		CloseTime:     timeIfClosed(status, transactionTime),
		Pair:          pair,
	}, err
}

// liquidationOrderType returns order.Liquidation for an order Binance placed to liquidate or auto-deleverage a
// position, and t otherwise.
func liquidationOrderType(clientOrderID string, t order.Type) order.Type {
	// Order history reports these orders as LIMIT, so only the client order ID marks them.
	if strings.HasPrefix(clientOrderID, "autoclose-") || clientOrderID == "adl_autoclose" {
		return order.Liquidation
	}
	return t
}

// futuresCostAsset returns the asset of a futures contract's costs and margin: a COIN-M contract's coin, or a USDⓈ-M
// contract's quote currency. A USDⓈ-M pair's quote can be a delivery date (BTCUSDT_261225) or a wrong split (TSL_AUSDT),
// so USDT, USDC and USD1 are looked for at the end of the symbol, before any date. A contract quoted in none of them gets
// its pair's quote, or no asset if that is a date
func futuresCostAsset(a asset.Item, pair currency.Pair) currency.Code {
	base, quote := pair.Base.Upper().String(), pair.Quote.Upper()
	if a == asset.CoinMarginedFutures {
		return currency.NewCode(strings.TrimSuffix(base, "USD"))
	}
	if isDeliveryDate(quote) {
		quote = currency.EMPTYCODE
	}
	contract := base + quote.String()
	for _, c := range []string{"USDT", "USDC", "USD1"} {
		if strings.HasSuffix(contract, c) {
			return currency.NewCode(c)
		}
	}
	return quote
}

// usdtMarginedFuturesOrderDetail converts a USDⓈ-M order, whose cost is in its margin asset. Values that cannot be
// converted are left unset and returned as the error
func (e *Exchange) usdtMarginedFuturesOrderDetail(o *USDTMarginedFuturesOrderResponse, pair currency.Pair) (order.Detail, error) {
	vars, err := compatibleOrderVars(asset.USDTMarginedFutures, o.Side, o.Status, o.Type, o.TimeInForce)
	vars.OrderType = liquidationOrderType(o.ClientOrderID, vars.OrderType)
	d := order.Detail{
		TimeInForce:          vars.TimeInForce,
		ReduceOnly:           o.ReduceOnly,
		Price:                o.Price.Float64(),
		Amount:               o.OriginalQuantity.Float64(),
		TriggerPrice:         o.StopPrice.Float64(),
		AverageExecutedPrice: o.AveragePrice.Float64(),
		ExecutedAmount:       o.ExecutedQuantity.Float64(),
		Cost:                 o.CumulativeQuote.Float64(),
		CostAsset:            futuresCostAsset(asset.USDTMarginedFutures, pair),
		Exchange:             e.Name,
		OrderID:              strconv.FormatUint(o.OrderID, 10),
		ClientOrderID:        o.ClientOrderID,
		Type:                 vars.OrderType,
		Side:                 vars.Side,
		Status:               vars.Status,
		AssetType:            asset.USDTMarginedFutures,
		Date:                 o.Time.Time(),
		LastUpdated:          o.UpdateTime.Time(),
		CloseTime:            timeIfClosed(vars.Status, o.UpdateTime.Time()),
		Pair:                 pair,
	}
	if vars.OrderType == order.TrailingStop || o.OriginalType == trailingStopOrderType {
		// Binance documents the stop price as meaningless for trailing stops, which trigger at their activation price,
		// and a triggered one reports MARKET as its type
		d.TriggerPrice = o.ActivatePrice.Float64()
	}
	d.RemainingAmount = remainingAmount(o.OriginalQuantity, o.ExecutedQuantity)
	return d, err
}

// algoOrderDetail converts a USDⓈ-M or COIN-M algo order as Query Algo Order, Current All Algo Open Orders and Query All
// Algo Orders return it, identified by its algo order ID. An order that never triggered, or that the matching engine
// refused, has its whole quantity remaining, while a triggering or triggered order's remainder is left unset, as only
// the single order query reports what it executed. Values that cannot be converted are left unset and returned as the
// error
func (e *Exchange) algoOrderDetail(a asset.Item, o *USDTMarginedFuturesAlgoOrderResponse, pair currency.Pair) (order.Detail, error) {
	vars, err := compatibleOrderVars(a, o.Side, "", o.OrderType, o.TimeInForce)
	status, statusErr := algoOrderStatus(o.AlgoStatus)
	d := order.Detail{
		TimeInForce:          vars.TimeInForce,
		ReduceOnly:           o.ReduceOnly,
		Price:                o.Price.Float64(),
		Amount:               o.Quantity.Float64(),
		TriggerPrice:         o.TriggerPrice.Float64(),
		AverageExecutedPrice: o.ActualPrice.Float64(),
		Exchange:             e.Name,
		OrderID:              formatAlgoOrderID(o.AlgoID),
		ClientOrderID:        o.ClientAlgoID,
		TriggeredOrderID:     o.ActualOrderID,
		Type:                 vars.OrderType,
		Side:                 vars.Side,
		Status:               status,
		AssetType:            a,
		Date:                 o.CreateTime.Time(),
		LastUpdated:          o.UpdateTime.Time(),
		CloseTime:            timeIfClosed(status, o.UpdateTime.Time()),
		Pair:                 pair,
	}
	switch status {
	case order.New, order.Cancelled, order.Rejected, order.Expired:
		// NEW orders have yet to trigger and REJECTED ones were refused by the matching engine. CANCELED and EXPIRED
		// ones ended before triggering, as an order the matching engine fills or cancels once triggered is FINISHED
		d.RemainingAmount = o.Quantity.Float64()
	}
	return d, common.AppendError(err, statusErr)
}

// coinMarginedFuturesOrderDetail converts a COIN-M order, whose amounts are contracts and whose cost is the base asset
// its fills total. Values that cannot be converted are left unset and returned as the error
func (e *Exchange) coinMarginedFuturesOrderDetail(o *CoinMarginedFuturesOrderDetailResponse, pair currency.Pair) (order.Detail, error) {
	vars, err := compatibleOrderVars(asset.CoinMarginedFutures, o.Side, o.Status, o.OrderType, o.TimeInForce)
	vars.OrderType = liquidationOrderType(o.ClientOrderID, vars.OrderType)
	d := order.Detail{
		TimeInForce:          vars.TimeInForce,
		ReduceOnly:           o.ReduceOnly,
		Price:                o.Price.Float64(),
		Amount:               o.OriginalQuantity.Float64(),
		TriggerPrice:         o.StopPrice.Float64(),
		AverageExecutedPrice: o.AveragePrice.Float64(),
		ExecutedAmount:       o.ExecutedQuantity.Float64(),
		Cost:                 o.CumulativeBase.Float64(),
		CostAsset:            futuresCostAsset(asset.CoinMarginedFutures, pair),
		Exchange:             e.Name,
		OrderID:              strconv.FormatUint(o.OrderID, 10),
		ClientOrderID:        o.ClientOrderID,
		Type:                 vars.OrderType,
		Side:                 vars.Side,
		Status:               vars.Status,
		AssetType:            asset.CoinMarginedFutures,
		Date:                 o.Time.Time(),
		LastUpdated:          o.UpdateTime.Time(),
		CloseTime:            timeIfClosed(vars.Status, o.UpdateTime.Time()),
		Pair:                 pair,
	}
	if vars.OrderType == order.TrailingStop || o.OriginalType == trailingStopOrderType {
		// Binance documents the stop price as meaningless for trailing stops, which trigger at their activation price,
		// and a triggered one reports MARKET as its type
		d.TriggerPrice = o.ActivatePrice.Float64()
	}
	d.RemainingAmount = remainingAmount(o.OriginalQuantity, o.ExecutedQuantity)
	return d, err
}

// optionsOrderDetail converts an options order. A reply that flags a post only order with postOnly reads as post only,
// as SubmitOrder reports it, rather than as the GTC Binance reports beside the flag. Binance documents the flag on the
// placement and single order query replies only, so the open order and order history listings list a post only order
// as GTC; their PostOnly fields are kept in case Binance sends it. Values that cannot be converted are left unset and
// returned as the error
func (e *Exchange) optionsOrderDetail(o *OptionsOrder, createTime time.Time, postOnly bool, pair currency.Pair) (order.Detail, error) {
	vars, err := compatibleOrderVars(asset.Options, o.Side, o.Status, o.Type, o.TimeInForce)
	d := order.Detail{
		TimeInForce:          vars.TimeInForce,
		ReduceOnly:           o.ReduceOnly,
		Price:                o.Price.Float64(),
		Amount:               o.Quantity.Float64(),
		AverageExecutedPrice: o.AveragePrice.Float64(),
		ExecutedAmount:       o.ExecutedQuantity.Float64(),
		Cost:                 o.AveragePrice.Decimal().Mul(o.ExecutedQuantity.Decimal()).InexactFloat64(),
		CostAsset:            o.QuoteAsset,
		Exchange:             e.Name,
		OrderID:              strconv.FormatUint(o.OrderID, 10),
		ClientOrderID:        o.ClientOrderID,
		Type:                 vars.OrderType,
		Side:                 vars.Side,
		Status:               vars.Status,
		AssetType:            asset.Options,
		Date:                 createTime,
		LastUpdated:          o.UpdateTime.Time(),
		CloseTime:            timeIfClosed(vars.Status, o.UpdateTime.Time()),
		Pair:                 pair,
	}
	if postOnly {
		d.TimeInForce = order.PostOnly
	}
	d.RemainingAmount = remainingAmount(o.Quantity, o.ExecutedQuantity)
	return d, err
}

// openOrdersPairs returns the pairs to request open orders for: each requested pair, or every symbol in one request
// when no pair or an empty one is requested or when requesting each pair would weigh no less. Spot weighs 6 a symbol and
// 80 for every symbol, USDⓈ-M, COIN-M and options 1 and 40, while margin weighs every symbol as one request per trading
// symbol
func openOrdersPairs(a asset.Item, pairs currency.Pairs) currency.Pairs {
	allSymbolsFrom := 40
	switch a {
	case asset.Spot:
		allSymbolsFrom = 14
	case asset.Margin:
		allSymbolsFrom = math.MaxInt
	}
	if len(pairs) == 0 || len(pairs) >= allSymbolsFrom || slices.ContainsFunc(pairs, currency.Pair.IsEmpty) {
		return currency.Pairs{currency.EMPTYPAIR}
	}
	return pairs
}

// GetFee returns an estimate of fee based on type of transaction. Trade fees are spot fees at the account's commission
// rates, and withdrawal fees those of the coin's default network
func (e *Exchange) GetFee(ctx context.Context, feeBuilder *exchange.FeeBuilder) (float64, error) {
	if err := common.NilGuard(feeBuilder); err != nil {
		return 0, err
	}
	var fee float64
	switch feeBuilder.FeeType {
	case exchange.CryptocurrencyTradeFee:
		rate, err := e.tradeFeeRate(ctx, feeBuilder.IsMaker)
		if err != nil {
			return 0, err
		}
		fee = rate * feeBuilder.PurchasePrice * feeBuilder.Amount
	case exchange.CryptocurrencyWithdrawalFee:
		var err error
		if fee, err = e.cryptocurrencyWithdrawalFee(ctx, feeBuilder.Pair.Base); err != nil {
			return 0, err
		}
	case exchange.OfflineTradeFee:
		fee = getOfflineTradeFee(feeBuilder.PurchasePrice, feeBuilder.Amount)
	}
	// Binance charges no deposit fees and GCT does not move fiat through Binance, so the other fee types cost nothing
	return max(fee, 0), nil
}

// getOfflineTradeFee calculates the worst case-scenario trading fee
func getOfflineTradeFee(price, amount float64) float64 {
	return 0.002 * price * amount
}

// tradeFeeRate returns the account's spot maker or taker commission rate. The account's makerCommission and
// takerCommission are in basis points; its commission rates are fractions
func (e *Exchange) tradeFeeRate(ctx context.Context, isMaker bool) (float64, error) {
	account, err := e.GetAccount(ctx, true)
	if err != nil {
		return 0, err
	}
	if isMaker {
		return account.CommissionRates.Maker.Float64(), nil
	}
	return account.CommissionRates.Taker.Float64(), nil
}

// cryptocurrencyWithdrawalFee returns the fee for withdrawing a coin on its default network
func (e *Exchange) cryptocurrencyWithdrawalFee(ctx context.Context, c currency.Code) (float64, error) {
	if c.IsEmpty() {
		return 0, currency.ErrCurrencyCodeEmpty
	}
	coins, err := e.GetAllCoinsInfo(ctx)
	if err != nil {
		return 0, err
	}
	for i := range coins {
		if !coins[i].Coin.Equal(c) {
			continue
		}
		for j := range coins[i].NetworkList {
			if coins[i].NetworkList[j].IsDefault {
				return coins[i].NetworkList[j].WithdrawFee.Float64(), nil
			}
		}
		return 0, fmt.Errorf("%w for %s", errDefaultNetworkNotFound, c)
	}
	return 0, fmt.Errorf("%w: %s", currency.ErrCurrencyNotFound, c)
}

// GetActiveOrders returns the open orders of the requested pairs, or of every symbol when none are requested. OCO order
// lists are listed as orders identified by their order list ID, tagged as an order list's, when the OCO type is
// requested, while their orders are listed among the open orders otherwise. USDⓈ-M and COIN-M algo orders are listed
// unless only limit or market orders are requested. A margin listing is of the account MarginType names, the isolated one
// needing pairs, or of the cross margin account and every enabled isolated one when it names none
func (e *Exchange) GetActiveOrders(ctx context.Context, req *order.MultiOrderRequest) (order.FilteredOrders, error) {
	ctx = e.signingContext(ctx)
	if err := req.Validate(); err != nil {
		return nil, err
	}
	var orders []order.Detail
	var err error
	switch req.AssetType {
	case asset.Spot:
		orders, err = e.spotActiveOrders(ctx, req)
	case asset.Margin:
		orders, err = e.marginAccountsOrders(ctx, req, e.marginActiveOrders)
	case asset.USDTMarginedFutures:
		orders, err = e.usdtMarginedFuturesActiveOrders(ctx, req)
	case asset.CoinMarginedFutures:
		orders, err = e.coinMarginedFuturesActiveOrders(ctx, req)
	case asset.Options:
		orders, err = e.optionsActiveOrders(ctx, req)
	default:
		return nil, fmt.Errorf("%w: %s", asset.ErrNotSupported, req.AssetType)
	}
	if err != nil {
		return nil, err
	}
	return e.filterOrders(req, orders), nil
}

// filterOrders applies req's filters to orders. The side covers every name SubmitOrder takes for it, as Binance lists
// each order as a buy or a sell. A bare Stop or TakeProfit type also covers the limit and market forms Binance's stop and
// take profit orders read back as, since SubmitOrder places a bare type as one of them. A bare Stop covers spot trailing
// stops too, which are stop loss orders with a trailing delta
func (e *Exchange) filterOrders(req *order.MultiOrderRequest, orders []order.Detail) order.FilteredOrders {
	filter := *req
	switch {
	case req.Side.IsLong():
		filter.Side = order.Buy
	case req.Side.IsShort():
		filter.Side = order.Sell
	}
	if slices.ContainsFunc(req.Pairs, func(p currency.Pair) bool { return !p.IsEmpty() }) {
		// Filter keeps an order without a pair, which is on none of those requested. An RPC request for every pair names
		// an empty one
		orders = slices.DeleteFunc(slices.Clone(orders), func(d order.Detail) bool { return d.Pair.IsEmpty() })
	}
	if req.Type == order.Stop || req.Type == order.TakeProfit {
		filter.Type = order.AnyType
		orders = slices.DeleteFunc(slices.Clone(orders), func(d order.Detail) bool {
			isSpotTrailingStop := d.AssetType == asset.Spot && d.Type.Is(order.TrailingStop)
			return !d.Type.Is(req.Type) && (req.Type != order.Stop || !isSpotTrailingStop)
		})
	}
	return filter.Filter(e.Name, orders)
}

// spotActiveOrders returns open spot orders, or open order lists for the OCO type, through the WebSocket API when it
// can be used for orders and REST otherwise
func (e *Exchange) spotActiveOrders(ctx context.Context, req *order.MultiOrderRequest) ([]order.Detail, error) {
	useWebsocket := e.canUseWebsocketAPIForOrders()
	bySymbol, err := e.requestedPairs(req.Pairs, asset.Spot)
	if err != nil {
		return nil, err
	}
	if req.Type == order.OCO {
		var lists []OneCancelsTheOtherOrderResponse
		if useWebsocket {
			lists, err = e.WebsocketCurrentOpenOneCancelsTheOtherOrders(ctx)
		} else {
			lists, err = e.GetOpenOneCancelsTheOtherList(ctx)
		}
		if err != nil {
			return nil, err
		}
		orders := make([]order.Detail, 0, len(lists))
		for i := range lists {
			l := &lists[i]
			if l.ContingencyType != oneCancelsTheOtherContingencyType {
				continue
			}
			orders = e.appendListedOrder(orders, asset.Spot, formatOrderListID(l.OrderListID), bySymbol[l.Symbol], l.Symbol, func(pair currency.Pair) (order.Detail, error) {
				return e.orderListDetail(asset.Spot, l.OrderListID, l.ListClientOrderID, l.ListOrderStatus, l.TransactionTime.Time(), pair)
			})
		}
		return orders, nil
	}
	var orders []order.Detail
	for _, p := range openOrdersPairs(asset.Spot, req.Pairs) {
		var open []TradeOrderResponse
		if useWebsocket {
			open, err = e.WebsocketCurrentOpenOrders(ctx, p)
		} else {
			open, err = e.OpenOrders(ctx, p)
		}
		if err != nil {
			return nil, err
		}
		for i := range open {
			o := &open[i]
			orders = e.appendListedOrder(orders, asset.Spot, strconv.FormatUint(o.OrderID, 10), cmp.Or(p, bySymbol[o.Symbol]), o.Symbol, func(pair currency.Pair) (order.Detail, error) {
				return e.spotOrderDetail(o, pair)
			})
		}
	}
	return orders, nil
}

// marginOrderListPairs returns the pairs to request margin order lists for: each requested pair of the isolated
// margin account, which Binance requires, or every cross margin symbol in one request, since the cross margin
// account's order list queries take no symbol
func marginOrderListPairs(pairs currency.Pairs, isIsolated bool) (currency.Pairs, error) {
	if !isIsolated {
		return currency.Pairs{currency.EMPTYPAIR}, nil
	}
	if len(pairs) == 0 {
		return nil, fmt.Errorf("%w: isolated margin order lists are listed by pair", currency.ErrCurrencyPairsEmpty)
	}
	return pairs, nil
}

// appendMarginOrderLists adds margin OCO order lists to orders as orders identified by their order list ID. The lists are
// the requested pair's or, when it is empty, every symbol's. bySymbol is requestedPairs' map
func (e *Exchange) appendMarginOrderLists(orders []order.Detail, requested currency.Pair, bySymbol map[string]currency.Pair, lists []MarginOrderListResponse) []order.Detail {
	for i := range lists {
		l := &lists[i]
		if l.ContingencyType != oneCancelsTheOtherContingencyType {
			continue
		}
		orders = e.appendListedOrder(orders, asset.Margin, formatOrderListID(l.OrderListID), cmp.Or(requested, bySymbol[l.Symbol]), l.Symbol, func(pair currency.Pair) (order.Detail, error) {
			d, err := e.orderListDetail(asset.Margin, l.OrderListID, l.ListClientOrderID, l.ListOrderStatus, l.TransactionTime.Time(), pair)
			d.MarginType = marginAccountType(l.IsIsolated)
			return d, err
		})
	}
	return orders
}

// marginAccountsOrders lists orders, using list, of the margin account that req's MarginType selects. A request without
// one, as the RPC server's and the order manager's are, covers the cross margin account and each enabled isolated one of
// the requested pairs, or of every symbol when none are requested, so that the orders of either are found. A missing
// cross margin account is an error only without an isolated one to list. A margin type that is neither account's is
// refused
func (e *Exchange) marginAccountsOrders(ctx context.Context, req *order.MultiOrderRequest, list func(context.Context, *order.MultiOrderRequest) ([]order.Detail, error)) ([]order.Detail, error) {
	if !takesMarginType(asset.Margin, req.MarginType) {
		return nil, fmt.Errorf("%w: %s on %s orders", margin.ErrMarginTypeUnsupported, req.MarginType, asset.Margin)
	}
	orders, crossErr := list(ctx, req)
	if req.MarginType != margin.Unset || crossErr != nil && !isMissingMarginAccount(crossErr) {
		return orders, crossErr
	}
	pairs, err := e.isolatedAccountPairs(ctx, req.Pairs)
	if err != nil {
		return nil, common.AppendError(crossErr, err)
	}
	if len(pairs) == 0 {
		return orders, crossErr
	}
	isolatedReq := *req
	isolatedReq.MarginType, isolatedReq.Pairs = margin.Isolated, pairs
	isolated, err := list(ctx, &isolatedReq)
	if err != nil {
		return nil, fmt.Errorf("error listing the isolated margin accounts' orders: %w", err)
	}
	return append(orders, isolated...), nil
}

// marginActiveOrders returns open margin orders, or open order lists for the OCO type
func (e *Exchange) marginActiveOrders(ctx context.Context, req *order.MultiOrderRequest) ([]order.Detail, error) {
	isIsolated := req.MarginType == margin.Isolated
	var orders []order.Detail
	bySymbol, err := e.requestedPairs(req.Pairs, asset.Margin)
	if err != nil {
		return nil, err
	}
	if req.Type == order.OCO {
		pairs, err := marginOrderListPairs(req.Pairs, isIsolated)
		if err != nil {
			return nil, err
		}
		for _, p := range pairs {
			var lists []MarginOrderListResponse
			if lists, err = e.GetMarginAccountsOpenOneCancelsTheOtherOrder(ctx, p, isIsolated); err != nil {
				return nil, err
			}
			orders = e.appendMarginOrderLists(orders, p, bySymbol, lists)
		}
		return orders, nil
	}
	for _, p := range openOrdersPairs(asset.Margin, req.Pairs) {
		open, err := e.GetMarginAccountsOpenOrders(ctx, p, isIsolated)
		if err != nil {
			return nil, err
		}
		for i := range open {
			o := &open[i]
			orders = e.appendListedOrder(orders, asset.Margin, strconv.FormatUint(o.OrderID, 10), cmp.Or(p, bySymbol[o.Symbol]), o.Symbol, func(pair currency.Pair) (order.Detail, error) {
				return e.marginOrderDetail(o, pair)
			})
		}
	}
	return orders, nil
}

// usdtMarginedFuturesActiveOrders returns open USDⓈ-M orders and algo orders
func (e *Exchange) usdtMarginedFuturesActiveOrders(ctx context.Context, req *order.MultiOrderRequest) ([]order.Detail, error) {
	var orders []order.Detail
	bySymbol, err := e.requestedPairs(req.Pairs, asset.USDTMarginedFutures)
	if err != nil {
		return nil, err
	}
	for _, p := range openOrdersPairs(asset.USDTMarginedFutures, req.Pairs) {
		if !isConditionalOrderType(req.Type) {
			open, err := e.USDTMarginedFuturesAllAccountOpenOrders(ctx, p)
			if err != nil {
				return nil, err
			}
			for i := range open {
				o := &open[i]
				orders = e.appendListedOrder(orders, asset.USDTMarginedFutures, strconv.FormatUint(o.OrderID, 10), cmp.Or(p, bySymbol[o.Symbol]), o.Symbol, func(pair currency.Pair) (order.Detail, error) {
					return e.usdtMarginedFuturesOrderDetail(o, pair)
				})
			}
		}
		if req.Type == order.AnyType || isConditionalOrderType(req.Type) {
			openAlgo, err := e.USDTMarginedFuturesCurrentAllAlgoOpenOrders(ctx, "", p, 0)
			if err != nil {
				return nil, err
			}
			for i := range openAlgo {
				o := &openAlgo[i]
				orders = e.appendListedOrder(orders, asset.USDTMarginedFutures, formatAlgoOrderID(o.AlgoID), cmp.Or(p, bySymbol[o.Symbol]), o.Symbol, func(pair currency.Pair) (order.Detail, error) {
					return e.algoOrderDetail(asset.USDTMarginedFutures, o, pair)
				})
			}
		}
	}
	return orders, nil
}

// coinMarginedFuturesActiveOrders returns open COIN-M orders and algo orders. Orders are listed whatever type is
// requested, as COIN-M conditional orders placed before Binance's move to algo orders rest among them
func (e *Exchange) coinMarginedFuturesActiveOrders(ctx context.Context, req *order.MultiOrderRequest) ([]order.Detail, error) {
	var orders []order.Detail
	bySymbol, err := e.requestedPairs(req.Pairs, asset.CoinMarginedFutures)
	if err != nil {
		return nil, err
	}
	for _, p := range openOrdersPairs(asset.CoinMarginedFutures, req.Pairs) {
		open, err := e.GetCoinMarginedFuturesAllOpenOrders(ctx, p, currency.EMPTYCODE)
		if err != nil {
			return nil, err
		}
		for i := range open {
			o := &open[i]
			orders = e.appendListedOrder(orders, asset.CoinMarginedFutures, strconv.FormatUint(o.OrderID, 10), cmp.Or(p, bySymbol[o.Symbol]), o.Symbol, func(pair currency.Pair) (order.Detail, error) {
				return e.coinMarginedFuturesOrderDetail(o, pair)
			})
		}
		if req.Type == order.AnyType || isConditionalOrderType(req.Type) {
			openAlgo, err := e.CoinMarginedFuturesCurrentAllAlgoOpenOrders(ctx, "", p, 0)
			if err != nil {
				return nil, err
			}
			for i := range openAlgo {
				o := &openAlgo[i]
				orders = e.appendListedOrder(orders, asset.CoinMarginedFutures, formatAlgoOrderID(o.AlgoID), cmp.Or(p, bySymbol[o.Symbol]), o.Symbol, func(pair currency.Pair) (order.Detail, error) {
					return e.algoOrderDetail(asset.CoinMarginedFutures, o, pair)
				})
			}
		}
	}
	return orders, nil
}

// optionsActiveOrders returns open options orders created within the request's time window, when it has one
func (e *Exchange) optionsActiveOrders(ctx context.Context, req *order.MultiOrderRequest) ([]order.Detail, error) {
	var orders []order.Detail
	bySymbol, err := e.requestedPairs(req.Pairs, asset.Options)
	if err != nil {
		return nil, err
	}
	for _, p := range openOrdersPairs(asset.Options, req.Pairs) {
		open, err := e.GetCurrentOpenOptionsOrders(ctx, &OptionsOpenOrdersRequest{Symbol: p, StartTime: req.StartTime, EndTime: req.EndTime})
		if err != nil {
			return nil, err
		}
		for i := range open {
			o := &open[i]
			orders = e.appendListedOrder(orders, asset.Options, strconv.FormatUint(o.OrderID, 10), cmp.Or(p, bySymbol[o.Symbol]), o.Symbol, func(pair currency.Pair) (order.Detail, error) {
				return e.optionsOrderDetail(&o.OptionsOrder, o.CreateTime.Time(), o.PostOnly, pair)
			})
		}
	}
	return orders, nil
}

// GetOrderHistory returns the requested pairs' orders of every status: orders from FromOrderID on, algo orders from a
// USDⓈ-M or COIN-M algo order ID on, or OCO order lists from a spot or margin order list ID on, which needs the OCO
// type, filtered to the request's time window, or the orders Binance returns for the request's time window, a start
// time alone up to a receive window past now. Without an order ID or a start time, it returns the one page Binance
// answers each list's request with. OCO order lists are listed when the OCO type is requested, for every symbol at once
// on spot and cross margin, whose order list queries take no symbol, and USDⓈ-M and COIN-M algo orders unless only limit
// or market orders are requested. Margin orders are those of the accounts GetActiveOrders lists
func (e *Exchange) GetOrderHistory(ctx context.Context, req *order.MultiOrderRequest) (order.FilteredOrders, error) {
	ctx = e.signingContext(ctx)
	if err := req.Validate(); err != nil {
		return nil, err
	}
	if len(req.Pairs) == 0 {
		return nil, currency.ErrCurrencyPairsEmpty
	}
	var fromID, algoFromID uint64
	var err error
	switch req.AssetType {
	case asset.USDTMarginedFutures, asset.CoinMarginedFutures:
		var isAlgo bool
		if fromID, isAlgo, err = parseFuturesOrderID(req.FromOrderID); isAlgo {
			fromID, algoFromID = 0, fromID
		}
	case asset.Spot, asset.Margin:
		var isList bool
		if fromID, isList, err = parseSpotOrderID(req.FromOrderID); err == nil && isList && req.Type != order.OCO {
			err = fmt.Errorf("%w: %q", errOrderListIDRequiresOCOType, req.FromOrderID)
		}
	default:
		fromID, err = parseOrderID(req.FromOrderID)
	}
	if err != nil {
		return nil, err
	}
	var orders []order.Detail
	switch req.AssetType {
	case asset.Spot:
		orders, err = e.spotOrderHistory(ctx, req, fromID)
	case asset.Margin:
		orders, err = e.marginAccountsOrders(ctx, req, func(ctx context.Context, req *order.MultiOrderRequest) ([]order.Detail, error) {
			return e.marginOrderHistory(ctx, req, fromID)
		})
	case asset.USDTMarginedFutures:
		orders, err = e.usdtMarginedFuturesOrderHistory(ctx, req, fromID, algoFromID)
	case asset.CoinMarginedFutures:
		orders, err = e.coinMarginedFuturesOrderHistory(ctx, req, fromID, algoFromID)
	case asset.Options:
		orders, err = e.optionsOrderHistory(ctx, req, fromID)
	default:
		return nil, fmt.Errorf("%w: %s", asset.ErrNotSupported, req.AssetType)
	}
	if err != nil {
		return nil, err
	}
	// Binance, or pagedOrderHistory from an order ID, has applied the window. Binance may go by when an order was last
	// updated rather than by its Date, so applying the window again could drop orders it returned
	return e.filterOrders(&order.MultiOrderRequest{Pairs: req.Pairs, Side: req.Side, Type: req.Type}, orders), nil
}

// Order history spans Binance accepts: spot order and order list histories take at most 24 hours, margin ones less than
// 24 hours, and USDⓈ-M and COIN-M order histories less than 7 days
const (
	spotOrderHistorySpan    = 24 * time.Hour
	marginOrderHistorySpan  = 24*time.Hour - time.Millisecond
	futuresOrderHistorySpan = 7*24*time.Hour - time.Millisecond
)

// pagedOrderHistory fetches the orders between start and end in spans of at most maxSpan, or in one span when maxSpan
// is zero, paging forward by time within a span while full pages of limit orders come back. Only spot's documentation
// says that a window holding more than limit orders returns its oldest, so a span whose first page is full is also
// paged back from that page's earliest order, in case it held the span's most recent orders, and the orders that adds go
// before the span's others. Each page starts where the previous one ended, or when paging back ends where it started,
// inclusive, so orders sharing that millisecond are kept, and orders already fetched are dropped by ID; only orders
// beyond a full page within one millisecond, or within a span's first or last two, cannot be reached. Spans stop once
// the next would start after now, which the requests' validation refuses. A start alone is paged up to a receive window
// past now, unless it is after now, as Binance dates orders by its own clock, which can be that far ahead of the local
// one. A page starts no later than now either, so orders beyond a full page of ones dated after now are fetched as the
// clock reaches them, if each reply takes a millisecond or more. Without a start one request returns Binance's default,
// its most recent orders, up to any end given. The pages from an order ID are requested without a window, which Binance
// lets override the ID or refuses beside it, so the window is applied to the orders returned, either bound alone
// included. fetch requests a page from an ID or of a window, and must return a window's in time order
func pagedOrderHistory[T any](start, end time.Time, fromID uint64, maxSpan time.Duration, limit int, fetch func(fromID uint64, start, end time.Time) ([]T, error), timeOf func(*T) time.Time, idOf func(*T) uint64) ([]T, error) {
	if fromID != 0 {
		if !start.IsZero() && !end.IsZero() && start.After(end) {
			return nil, common.ErrStartAfterEnd
		}
		orders, err := ordersFromID(fromID, limit, func(id uint64) ([]T, error) { return fetch(id, time.Time{}, time.Time{}) }, idOf)
		if err != nil {
			return nil, err
		}
		// Binance compares whole milliseconds, which is how it would have applied the window
		start, end = start.Truncate(time.Millisecond), end.Truncate(time.Millisecond)
		inWindow := orders[:0]
		for i := range orders {
			at := timeOf(&orders[i])
			if (start.IsZero() || !at.Before(start)) && (end.IsZero() || !at.After(end)) {
				inWindow = append(inWindow, orders[i])
			}
		}
		return inWindow, nil
	}
	if start.IsZero() {
		return fetch(0, start, end)
	}
	var now time.Time // Set for a start alone
	if end.IsZero() {
		now = time.Now()
		if start.After(now) {
			return nil, common.ErrStartAfterTimeNow
		}
		end, now = now.Add(defaultRecvWindow), now.Truncate(time.Millisecond)
	}
	// Binance takes times in milliseconds, so paging works in whole ones, as order times are; a window within one
	// millisecond cannot be paged and is one request
	startMilli, endMilli := start.Truncate(time.Millisecond), end.Truncate(time.Millisecond)
	if !startMilli.Before(endMilli) {
		return fetch(0, start, end)
	}
	start, end = startMilli, endMilli
	var orders []T
	seen := make(common.Seen[uint64])
	unseen := func(page []T) []T {
		var fresh []T
		for i := range page {
			if !seen.CheckAndRecord(idOf(&page[i])) {
				fresh = append(fresh, page[i])
			}
		}
		return fresh
	}
	for spanStart := start; ; {
		spanEnd := end
		if maxSpan > 0 && spanStart.Add(maxSpan).Before(end) {
			spanEnd = spanStart.Add(maxSpan)
			if !now.IsZero() && spanEnd.After(now) {
				// The span after this one reaches end, and may not start after now
				spanEnd = now
			}
		}
		spanFirst := len(orders)
		// earliest is the time of a full first page's earliest order; the first full page is the first page, as one that
		// is not full ends the paging
		var earliest time.Time
		for pageStart := spanStart; ; {
			page, err := fetch(0, pageStart, spanEnd)
			if err != nil {
				return nil, err
			}
			fresh := unseen(page)
			orders = append(orders, fresh...)
			if len(page) < limit {
				break
			}
			if earliest.IsZero() {
				earliest = timeOf(&page[0])
			}
			next := timeOf(&page[len(page)-1])
			if next.Before(pageStart) {
				next = pageStart
			}
			if len(fresh) == 0 && !next.After(pageStart) {
				// A full page of one millisecond's orders already fetched cannot reach the rest of it, so paging moves past it
				next = next.Add(time.Millisecond)
			}
			if latest := time.Now().Truncate(time.Millisecond); next.After(latest) {
				// A page may not start after now either, so orders dated later are asked for from now
				if !pageStart.Before(latest) {
					break
				}
				next = latest
			}
			if !next.Before(spanEnd) {
				// A window must start before it ends, so the span's last millisecond gets one more page from the
				// millisecond before it
				last := spanEnd.Add(-time.Millisecond)
				if !pageStart.Before(last) {
					break
				}
				next = last
			}
			pageStart = next
		}
		if !earliest.IsZero() {
			for pageEnd := earliest; ; {
				if !spanStart.Before(pageEnd) {
					// A window must start before it ends, so the span's first millisecond gets a page with the one after it
					pageEnd = spanStart.Add(time.Millisecond)
				}
				page, err := fetch(0, spanStart, pageEnd)
				if err != nil {
					return nil, err
				}
				fresh := unseen(page)
				orders = slices.Insert(orders, spanFirst, fresh...)
				if len(page) < limit || !spanStart.Add(time.Millisecond).Before(pageEnd) {
					break
				}
				pageEnd = timeOf(&page[0])
				if len(fresh) == 0 {
					// A full page of orders already fetched cannot reach the rest of its millisecond, so paging moves before it
					pageEnd = pageEnd.Add(-time.Millisecond)
				}
			}
		}
		if !spanEnd.Before(end) || spanEnd.After(time.Now()) {
			return orders, nil
		}
		spanStart = spanEnd
	}
}

// ordersFromID fetches the orders from fromID on, each page from the ID after the highest of the page before it, until
// a page has fewer than limit orders or none from the ID it was requested from
func ordersFromID[T any](fromID uint64, limit int, fetch func(fromID uint64) ([]T, error), idOf func(*T) uint64) ([]T, error) {
	var orders []T
	for {
		page, err := fetch(fromID)
		if err != nil {
			return nil, err
		}
		next := fromID
		for i := range page {
			if id := idOf(&page[i]); id >= fromID {
				orders = append(orders, page[i])
				next = max(next, id+1)
			}
		}
		if len(page) < limit || next == fromID {
			return orders, nil
		}
		fromID = next
	}
}

// spotOrderHistory returns spot orders, or every symbol's order lists for the OCO type, up to 1000 a request
func (e *Exchange) spotOrderHistory(ctx context.Context, req *order.MultiOrderRequest, fromID uint64) ([]order.Detail, error) {
	if req.Type == order.OCO {
		bySymbol, err := e.requestedPairs(req.Pairs, asset.Spot)
		if err != nil {
			return nil, err
		}
		lists, err := pagedOrderHistory(req.StartTime, req.EndTime, fromID, spotOrderHistorySpan, 1000, func(id uint64, start, end time.Time) ([]OneCancelsTheOtherOrderResponse, error) {
			page, err := e.GetAllOneCancelsTheOtherOrders(ctx, &AllOrderListsRequest{FromID: id, StartTime: start, EndTime: end, Limit: 1000})
			if !start.IsZero() {
				// Paging a window needs a page in time order, while Binance's example lists the most recent order list first
				slices.SortFunc(page, func(a, b OneCancelsTheOtherOrderResponse) int {
					return a.TransactionTime.Time().Compare(b.TransactionTime.Time())
				})
			}
			return page, err
		}, func(l *OneCancelsTheOtherOrderResponse) time.Time { return l.TransactionTime.Time() }, func(l *OneCancelsTheOtherOrderResponse) uint64 { return l.OrderListID })
		if err != nil {
			return nil, err
		}
		orders := make([]order.Detail, 0, len(lists))
		for i := range lists {
			l := &lists[i]
			if l.ContingencyType != oneCancelsTheOtherContingencyType {
				continue
			}
			orders = e.appendListedOrder(orders, asset.Spot, formatOrderListID(l.OrderListID), bySymbol[l.Symbol], l.Symbol, func(pair currency.Pair) (order.Detail, error) {
				return e.orderListDetail(asset.Spot, l.OrderListID, l.ListClientOrderID, l.ListOrderStatus, l.TransactionTime.Time(), pair)
			})
		}
		return orders, nil
	}
	var orders []order.Detail
	for _, p := range req.Pairs {
		history, err := pagedOrderHistory(req.StartTime, req.EndTime, fromID, spotOrderHistorySpan, 1000, func(id uint64, start, end time.Time) ([]TradeOrderResponse, error) {
			return e.AllOrders(ctx, &AllOrdersRequest{Symbol: p, OrderID: id, StartTime: start, EndTime: end, Limit: 1000})
		}, func(o *TradeOrderResponse) time.Time { return o.Time.Time() }, func(o *TradeOrderResponse) uint64 { return o.OrderID })
		if err != nil {
			return nil, err
		}
		for i := range history {
			o := &history[i]
			orders = e.appendListedOrder(orders, asset.Spot, strconv.FormatUint(o.OrderID, 10), p, o.Symbol, func(pair currency.Pair) (order.Detail, error) {
				return e.spotOrderDetail(o, pair)
			})
		}
	}
	return orders, nil
}

// marginOrderHistory returns margin orders up to 500 a request, or order lists up to 1000 for the OCO type
func (e *Exchange) marginOrderHistory(ctx context.Context, req *order.MultiOrderRequest, fromID uint64) ([]order.Detail, error) {
	isIsolated := req.MarginType == margin.Isolated
	var orders []order.Detail
	if req.Type == order.OCO {
		pairs, err := marginOrderListPairs(req.Pairs, isIsolated)
		if err != nil {
			return nil, err
		}
		bySymbol, err := e.requestedPairs(req.Pairs, asset.Margin)
		if err != nil {
			return nil, err
		}
		for _, p := range pairs {
			var lists []MarginOrderListResponse
			if lists, err = pagedOrderHistory(req.StartTime, req.EndTime, fromID, marginOrderHistorySpan, 1000, func(id uint64, start, end time.Time) ([]MarginOrderListResponse, error) {
				page, err := e.GetMarginAccountAllOneCancelsTheOtherOrders(ctx, &MarginAccountAllOneCancelsTheOtherOrdersRequest{IsIsolated: isIsolated, Symbol: p, FromID: id, StartTime: start, EndTime: end, Limit: 1000})
				if !start.IsZero() {
					// Paging a window needs a page in time order, while Binance's example lists the most recent order list first
					slices.SortFunc(page, func(a, b MarginOrderListResponse) int {
						return a.TransactionTime.Time().Compare(b.TransactionTime.Time())
					})
				}
				return page, err
			}, func(l *MarginOrderListResponse) time.Time { return l.TransactionTime.Time() }, func(l *MarginOrderListResponse) uint64 { return l.OrderListID }); err != nil {
				return nil, err
			}
			orders = e.appendMarginOrderLists(orders, p, bySymbol, lists)
		}
		return orders, nil
	}
	for _, p := range req.Pairs {
		history, err := pagedOrderHistory(req.StartTime, req.EndTime, fromID, marginOrderHistorySpan, 500, func(id uint64, start, end time.Time) ([]MarginTradeOrderResponse, error) {
			return e.GetMarginAccountAllOrders(ctx, &MarginAccountAllOrdersRequest{Symbol: p, IsIsolated: isIsolated, OrderID: id, StartTime: start, EndTime: end, Limit: 500})
		}, func(o *MarginTradeOrderResponse) time.Time { return o.Time.Time() }, func(o *MarginTradeOrderResponse) uint64 { return o.OrderID })
		if err != nil {
			return nil, err
		}
		for i := range history {
			o := &history[i]
			orders = e.appendListedOrder(orders, asset.Margin, strconv.FormatUint(o.OrderID, 10), p, o.Symbol, func(pair currency.Pair) (order.Detail, error) {
				return e.marginOrderDetail(o, pair)
			})
		}
	}
	return orders, nil
}

// usdtMarginedFuturesOrderHistory returns USDⓈ-M orders and algo orders up to 1000 a request each; algo orders are
// numbered apart, so fromID applies to orders alone and algoFromID, from an algo order ID, to algo orders alone
func (e *Exchange) usdtMarginedFuturesOrderHistory(ctx context.Context, req *order.MultiOrderRequest, fromID, algoFromID uint64) ([]order.Detail, error) {
	var orders []order.Detail
	for _, p := range req.Pairs {
		if p.IsEmpty() {
			// Without a symbol, All Orders can mix symbols and include COIN-M orders
			return nil, currency.ErrCurrencyPairEmpty
		}
		if !isConditionalOrderType(req.Type) {
			history, err := pagedOrderHistory(req.StartTime, req.EndTime, fromID, futuresOrderHistorySpan, 1000, func(id uint64, start, end time.Time) ([]USDTMarginedFuturesAllOrdersResponse, error) {
				return e.USDTMarginedFuturesAllAccountOrders(ctx, &USDTMarginedFuturesAllOrdersRequest{Symbol: p, OrderID: id, StartTime: start, EndTime: end, Limit: 1000})
			}, func(o *USDTMarginedFuturesAllOrdersResponse) time.Time { return o.Time.Time() }, func(o *USDTMarginedFuturesAllOrdersResponse) uint64 { return o.OrderID })
			if err != nil {
				return nil, err
			}
			for i := range history {
				o := &history[i]
				orders = e.appendListedOrder(orders, asset.USDTMarginedFutures, strconv.FormatUint(o.OrderID, 10), p, o.Symbol, func(pair currency.Pair) (order.Detail, error) {
					return e.usdtMarginedFuturesOrderDetail(&o.USDTMarginedFuturesOrderResponse, pair)
				})
			}
		}
		if req.Type == order.AnyType || isConditionalOrderType(req.Type) {
			algoHistory, err := pagedOrderHistory(req.StartTime, req.EndTime, algoFromID, futuresOrderHistorySpan, 1000, func(id uint64, start, end time.Time) ([]USDTMarginedFuturesAlgoOrderResponse, error) {
				return e.USDTMarginedFuturesQueryAllAlgoOrders(ctx, &USDTMarginedFuturesAllAlgoOrdersRequest{Symbol: p, AlgoID: id, StartTime: start, EndTime: end, Limit: 1000})
			}, func(o *USDTMarginedFuturesAlgoOrderResponse) time.Time { return o.CreateTime.Time() }, func(o *USDTMarginedFuturesAlgoOrderResponse) uint64 { return o.AlgoID })
			if err != nil {
				return nil, err
			}
			for i := range algoHistory {
				o := &algoHistory[i]
				orders = e.appendListedOrder(orders, asset.USDTMarginedFutures, formatAlgoOrderID(o.AlgoID), p, o.Symbol, func(pair currency.Pair) (order.Detail, error) {
					return e.algoOrderDetail(asset.USDTMarginedFutures, o, pair)
				})
			}
		}
	}
	return orders, nil
}

// coinMarginedFuturesOrderHistory returns COIN-M orders up to 100 a request and algo orders up to 1000; algo orders are
// numbered apart, so fromID applies to orders alone and algoFromID, from an algo order ID, to algo orders alone. Orders
// are listed whatever type is requested, as COIN-M conditional orders placed before Binance's move to algo orders are
// among them
func (e *Exchange) coinMarginedFuturesOrderHistory(ctx context.Context, req *order.MultiOrderRequest, fromID, algoFromID uint64) ([]order.Detail, error) {
	var orders []order.Detail
	for _, p := range req.Pairs {
		history, err := pagedOrderHistory(req.StartTime, req.EndTime, fromID, futuresOrderHistorySpan, 100, func(id uint64, start, end time.Time) ([]CoinMarginedFuturesAllOrdersResponse, error) {
			return e.GetAllCoinMarginedFuturesOrders(ctx, &CoinMarginedFuturesAllOrdersRequest{Symbol: p, OrderID: id, StartTime: start, EndTime: end, Limit: 100})
		}, func(o *CoinMarginedFuturesAllOrdersResponse) time.Time { return o.Time.Time() }, func(o *CoinMarginedFuturesAllOrdersResponse) uint64 { return o.OrderID })
		if err != nil {
			return nil, err
		}
		for i := range history {
			o := &history[i]
			orders = e.appendListedOrder(orders, asset.CoinMarginedFutures, strconv.FormatUint(o.OrderID, 10), p, o.Symbol, func(pair currency.Pair) (order.Detail, error) {
				return e.coinMarginedFuturesOrderDetail(&o.CoinMarginedFuturesOrderDetailResponse, pair)
			})
		}
		if req.Type == order.AnyType || isConditionalOrderType(req.Type) {
			algoHistory, err := pagedOrderHistory(req.StartTime, req.EndTime, algoFromID, futuresOrderHistorySpan, 1000, func(id uint64, start, end time.Time) ([]USDTMarginedFuturesAlgoOrderResponse, error) {
				return e.CoinMarginedFuturesQueryAllAlgoOrders(ctx, &USDTMarginedFuturesAllAlgoOrdersRequest{Symbol: p, AlgoID: id, StartTime: start, EndTime: end, Limit: 1000})
			}, func(o *USDTMarginedFuturesAlgoOrderResponse) time.Time { return o.CreateTime.Time() }, func(o *USDTMarginedFuturesAlgoOrderResponse) uint64 { return o.AlgoID })
			if err != nil {
				return nil, err
			}
			for i := range algoHistory {
				o := &algoHistory[i]
				orders = e.appendListedOrder(orders, asset.CoinMarginedFutures, formatAlgoOrderID(o.AlgoID), p, o.Symbol, func(pair currency.Pair) (order.Detail, error) {
					return e.algoOrderDetail(asset.CoinMarginedFutures, o, pair)
				})
			}
		}
	}
	return orders, nil
}

// optionsOrderHistory returns options orders finished within the last five days, up to 1000 a request
func (e *Exchange) optionsOrderHistory(ctx context.Context, req *order.MultiOrderRequest, fromID uint64) ([]order.Detail, error) {
	var orders []order.Detail
	for _, p := range req.Pairs {
		history, err := pagedOrderHistory(req.StartTime, req.EndTime, fromID, 0, 1000, func(id uint64, start, end time.Time) ([]OptionsOrderHistoryItemResponse, error) {
			return e.GetOptionsOrdersHistory(ctx, &OptionsOrderHistoryRequest{Symbol: p, OrderID: id, StartTime: start, EndTime: end, Limit: 1000})
		}, func(o *OptionsOrderHistoryItemResponse) time.Time { return o.CreateTime.Time() }, func(o *OptionsOrderHistoryItemResponse) uint64 { return o.OrderID })
		if err != nil {
			return nil, err
		}
		for i := range history {
			o := &history[i]
			orders = e.appendListedOrder(orders, asset.Options, strconv.FormatUint(o.OrderID, 10), p, o.Symbol, func(pair currency.Pair) (order.Detail, error) {
				return e.optionsOrderDetail(&o.OptionsOrder, o.CreateTime.Time(), o.PostOnly, pair)
			})
		}
	}
	return orders, nil
}

// ValidateAPICredentials validates current credentials used for wrapper functionality
func (e *Exchange) ValidateAPICredentials(ctx context.Context, assetType asset.Item) error {
	_, err := e.UpdateAccountBalances(ctx, assetType)
	return e.CheckTransientError(err)
}

// FormatExchangeKlineInterval returns Interval to exchange formatted string
func (e *Exchange) FormatExchangeKlineInterval(interval kline.Interval) string {
	switch interval {
	case kline.OneDay:
		return "1d"
	case kline.ThreeDay:
		return "3d"
	case kline.OneWeek:
		return "1w"
	case kline.OneMonth:
		return "1M"
	default:
		return interval.Short()
	}
}

// GetHistoricCandles returns candles between a time period for a set time interval
func (e *Exchange) GetHistoricCandles(ctx context.Context, pair currency.Pair, a asset.Item, interval kline.Interval, start, end time.Time) (*kline.Item, error) {
	req, err := e.GetKlineRequest(pair, a, interval, start, end, false)
	if err != nil {
		return nil, err
	}
	candles, err := e.klineCandles(ctx, a, req.RequestFormatted, req.ExchangeInterval, req.Start, req.End, req.RequestLimit)
	if err != nil {
		return nil, err
	}
	return req.ProcessResponse(candles)
}

// GetHistoricCandlesExtended returns candles between a time period for a set
// time interval
func (e *Exchange) GetHistoricCandlesExtended(ctx context.Context, pair currency.Pair, a asset.Item, interval kline.Interval, start, end time.Time) (*kline.Item, error) {
	req, err := e.GetKlineExtendedRequest(pair, a, interval, start, end)
	if err != nil {
		return nil, err
	}
	timeSeries := make([]kline.Candle, 0, req.Size())
	for x := range req.RangeHolder.Ranges {
		candles, err := e.klineCandles(ctx, a, req.RequestFormatted, req.ExchangeInterval, req.RangeHolder.Ranges[x].Start.Time, req.RangeHolder.Ranges[x].End.Time, req.RangeHolder.Limit)
		if err != nil {
			return nil, err
		}
		timeSeries = append(timeSeries, candles...)
	}
	return req.ProcessResponse(timeSeries)
}

// klineCandles returns up to limit candles of an asset's pair from start to end. One second candles are spot and
// margin only
func (e *Exchange) klineCandles(ctx context.Context, a asset.Item, pair currency.Pair, interval kline.Interval, start, end time.Time, limit uint64) ([]kline.Candle, error) {
	if interval < kline.OneMin && a != asset.Spot && a != asset.Margin {
		return nil, fmt.Errorf("%w: %s %s candles", kline.ErrUnsupportedInterval, interval, a)
	}
	var candles []kline.Candle
	switch a {
	case asset.Spot, asset.Margin:
		resp, err := e.GetSpotKline(ctx, &KlinesRequest{
			Symbol:    pair,
			Interval:  interval,
			StartTime: start,
			EndTime:   end,
			Limit:     limit,
		})
		if err != nil {
			return nil, err
		}
		candles = make([]kline.Candle, len(resp))
		for i, c := range resp {
			candles[i] = kline.Candle{
				Time:   c.OpenTime.Time().UTC(),
				Open:   c.OpenPrice.Float64(),
				High:   c.HighPrice.Float64(),
				Low:    c.LowPrice.Float64(),
				Close:  c.ClosePrice.Float64(),
				Volume: c.Volume.Float64(),
			}
		}
	case asset.USDTMarginedFutures:
		resp, err := e.USDTMarginedFuturesKlineData(ctx, &USDTMarginedFuturesKlineRequest{
			Symbol:    pair,
			Interval:  interval,
			StartTime: start,
			EndTime:   end,
			Limit:     limit,
		})
		if err != nil {
			return nil, err
		}
		candles = make([]kline.Candle, len(resp))
		for i := range resp {
			candles[i] = kline.Candle{
				Time:   resp[i].OpenTime.Time().UTC(),
				Open:   resp[i].Open.Float64(),
				High:   resp[i].High.Float64(),
				Low:    resp[i].Low.Float64(),
				Close:  resp[i].Close.Float64(),
				Volume: resp[i].Volume.Float64(),
			}
		}
	case asset.CoinMarginedFutures:
		resp, err := e.GetCoinMarginedFuturesKlineData(ctx, &CoinMarginedFuturesKlineRequest{
			Symbol:    pair,
			Interval:  interval,
			StartTime: start,
			EndTime:   end,
			Limit:     limit,
		})
		if err != nil {
			return nil, err
		}
		candles = make([]kline.Candle, len(resp))
		for i := range resp {
			// The volume counts contracts, as the kline stream sends it
			candles[i] = kline.Candle{
				Time:   resp[i].OpenTime.Time().UTC(),
				Open:   resp[i].Open.Float64(),
				High:   resp[i].High.Float64(),
				Low:    resp[i].Low.Float64(),
				Close:  resp[i].Close.Float64(),
				Volume: resp[i].VolumeInContracts.Float64(),
			}
		}
	case asset.Options:
		resp, err := e.GetEOptionsCandlesticks(ctx, &OptionsKlineRequest{
			Symbol:    pair,
			Interval:  interval,
			StartTime: start,
			EndTime:   end,
			Limit:     limit,
		})
		if err != nil {
			return nil, err
		}
		candles = make([]kline.Candle, len(resp))
		for i := range resp {
			candles[i] = kline.Candle{
				Time:   resp[i].OpenTime.Time().UTC(),
				Open:   resp[i].Open.Float64(),
				High:   resp[i].High.Float64(),
				Low:    resp[i].Low.Float64(),
				Close:  resp[i].Close.Float64(),
				Volume: resp[i].Volume.Float64(),
			}
		}
	default:
		return nil, fmt.Errorf("%w %q", asset.ErrNotSupported, a)
	}
	return candles, nil
}

// OrderVars holds an order's side, status, type and time in force converted from Binance's values
type OrderVars struct {
	Side        order.Side
	Status      order.Status
	OrderType   order.Type
	TimeInForce order.TimeInForce
}

// compatibleOrderVars converts an order's side, status, type and time in force as Binance sends them for asset a, the
// same way the websocket order updates are converted. Empty values are left unset, and a value that cannot be
// converted is left unset with its error joined into the returned error, so a listing can keep the order and log the
// error while a single order query returns it
func compatibleOrderVars(a asset.Item, side Side, status string, orderType OrderType, timeInForce TimeInForce) (OrderVars, error) {
	var vars OrderVars
	var errs error
	isSpot := a == asset.Spot || a == asset.Margin
	if side != "" {
		var err error
		vars.Side, err = order.StringToOrderSide(string(side))
		errs = common.AppendError(errs, err)
	}
	if status != "" {
		var err error
		if isSpot {
			vars.Status, err = stringToOrderStatus(status)
		} else {
			vars.Status, err = derivativesOrderStatus(status)
		}
		errs = common.AppendError(errs, err)
	}
	if orderType != "" {
		var err error
		if isSpot {
			vars.OrderType, err = stringToSpotOrderType(orderType)
		} else {
			vars.OrderType, err = derivativesOrderType(orderType)
		}
		errs = common.AppendError(errs, err)
	}
	if timeInForce != "" {
		var err error
		if isSpot {
			vars.TimeInForce, err = order.StringToTimeInForce(string(timeInForce))
		} else {
			vars.TimeInForce, err = derivativesTimeInForce(timeInForce)
		}
		errs = common.AppendError(errs, err)
	}
	return vars, errs
}

// UpdateOrderExecutionLimits sets exchange executions for a required asset type
func (e *Exchange) UpdateOrderExecutionLimits(ctx context.Context, a asset.Item) error {
	var l []limits.MinMaxLevel
	var err error
	switch a {
	case asset.Spot, asset.Margin:
		l, err = e.FetchExchangeLimits(ctx, a)
	case asset.USDTMarginedFutures:
		l, err = e.FetchUSDTMarginExchangeLimits(ctx)
	case asset.CoinMarginedFutures:
		l, err = e.FetchCoinMarginExchangeLimits(ctx)
	case asset.Options:
		l, err = e.FetchOptionsExchangeLimits(ctx)
	default:
		err = fmt.Errorf("%w %q", asset.ErrNotSupported, a)
	}
	if err != nil {
		return fmt.Errorf("cannot update exchange execution limits: %w", err)
	}
	return limits.Load(l)
}

// filterType is the type of a symbol's trading rule filter
type filterType string

const (
	priceFilter              filterType = "PRICE_FILTER"
	percentPriceFilter       filterType = "PERCENT_PRICE"
	percentPriceBySideFilter filterType = "PERCENT_PRICE_BY_SIDE"
	lotSizeFilter            filterType = "LOT_SIZE"
	minNotionalFilter        filterType = "MIN_NOTIONAL"
	notionalFilter           filterType = "NOTIONAL"
	icebergPartsFilter       filterType = "ICEBERG_PARTS"
	marketLotSizeFilter      filterType = "MARKET_LOT_SIZE"
	maxNumOrdersFilter       filterType = "MAX_NUM_ORDERS"
	maxNumAlgoOrdersFilter   filterType = "MAX_NUM_ALGO_ORDERS"
)

// FetchExchangeLimits returns the order execution limits of the symbols the spot or margin asset trades
func (e *Exchange) FetchExchangeLimits(ctx context.Context, a asset.Item) ([]limits.MinMaxLevel, error) {
	if a != asset.Spot && a != asset.Margin {
		return nil, fmt.Errorf("%w %q", asset.ErrNotSupported, a)
	}
	info, err := e.GetExchangeInfo(ctx, nil)
	if err != nil {
		return nil, err
	}
	l := make([]limits.MinMaxLevel, 0, len(info.Symbols))
	for i := range info.Symbols {
		s := &info.Symbols[i]
		if !spotSymbolTradable(s, a) {
			continue
		}
		mml := limits.MinMaxLevel{
			Key: key.NewExchangeAssetPair(e.Name, a, currency.NewPair(s.BaseAsset, s.QuoteAsset)),
		}
		for j := range s.Filters {
			f := &s.Filters[j]
			switch filterType(f.FilterType) {
			case priceFilter:
				mml.MinPrice = f.MinPrice.Float64()
				mml.MaxPrice = f.MaxPrice.Float64()
				mml.PriceStepIncrementSize = f.TickSize.Float64()
			case percentPriceFilter:
				mml.MultiplierUp = f.MultiplierUp.Float64()
				mml.MultiplierDown = f.MultiplierDown.Float64()
				mml.AveragePriceMinutes = boundedInt64(f.AveragePriceMinutes)
			case percentPriceBySideFilter:
				// The limits hold one price band for both sides, so they take the widest
				mml.MultiplierUp = max(f.BidMultiplierUp.Float64(), f.AskMultiplierUp.Float64())
				mml.MultiplierDown = min(f.BidMultiplierDown.Float64(), f.AskMultiplierDown.Float64())
				mml.AveragePriceMinutes = boundedInt64(f.AveragePriceMinutes)
			case lotSizeFilter:
				mml.MinimumBaseAmount = f.MinQuantity.Float64()
				mml.MaximumBaseAmount = f.MaxQuantity.Float64()
				mml.AmountStepIncrementSize = f.StepSize.Float64()
			case minNotionalFilter, notionalFilter:
				mml.MinNotional = f.MinNotional.Float64()
			case icebergPartsFilter:
				mml.MaxIcebergParts = boundedInt64(f.Limit)
			case marketLotSizeFilter:
				mml.MarketMinQty = f.MinQuantity.Float64()
				mml.MarketMaxQty = f.MaxQuantity.Float64()
				mml.MarketStepIncrementSize = f.StepSize.Float64()
			case maxNumOrdersFilter:
				mml.MaxTotalOrders = boundedInt64(f.MaxNumberOrders)
			case maxNumAlgoOrdersFilter:
				mml.MaxAlgoOrders = boundedInt64(f.MaxNumberAlgoOrders)
			}
		}
		l = append(l, mml)
	}
	return l, nil
}

// FetchUSDTMarginExchangeLimits returns the order execution limits of every USDⓈ-M contract
func (e *Exchange) FetchUSDTMarginExchangeLimits(ctx context.Context) ([]limits.MinMaxLevel, error) {
	info, err := e.USDTMarginedFuturesExchangeInfo(ctx)
	if err != nil {
		return nil, err
	}
	l := make([]limits.MinMaxLevel, 0, len(info.Symbols))
	for i := range info.Symbols {
		s := &info.Symbols[i]
		mml := limits.MinMaxLevel{
			Key: key.NewExchangeAssetPair(e.Name, asset.USDTMarginedFutures, usdtMarginedFuturesSymbolPair(s.Symbol, s.BaseAsset, s.QuoteAsset)),
		}
		for j := range s.Filters {
			f := &s.Filters[j]
			switch filterType(f.FilterType) {
			case priceFilter:
				mml.MinPrice = f.MinPrice.Float64()
				mml.MaxPrice = f.MaxPrice.Float64()
				mml.PriceStepIncrementSize = f.TickSize.Float64()
			case percentPriceFilter:
				mml.MultiplierUp = f.MultiplierUp.Float64()
				mml.MultiplierDown = f.MultiplierDown.Float64()
				mml.MultiplierDecimal = f.MultiplierDecimal.Float64()
			case lotSizeFilter:
				mml.MinimumBaseAmount = f.MinQuantity.Float64()
				mml.MaximumBaseAmount = f.MaxQuantity.Float64()
				mml.AmountStepIncrementSize = f.StepSize.Float64()
			case minNotionalFilter:
				mml.MinNotional = f.Notional.Float64()
			case marketLotSizeFilter:
				mml.MarketMinQty = f.MinQuantity.Float64()
				mml.MarketMaxQty = f.MaxQuantity.Float64()
				mml.MarketStepIncrementSize = f.StepSize.Float64()
			case maxNumOrdersFilter:
				mml.MaxTotalOrders = boundedInt64(f.Limit)
			case maxNumAlgoOrdersFilter:
				mml.MaxAlgoOrders = boundedInt64(f.Limit)
			}
		}
		l = append(l, mml)
	}
	return l, nil
}

// FetchCoinMarginExchangeLimits returns the order execution limits of every COIN-M contract, whose quantities count
// contracts
func (e *Exchange) FetchCoinMarginExchangeLimits(ctx context.Context) ([]limits.MinMaxLevel, error) {
	info, err := e.CoinMarginedFuturesExchangeInfo(ctx)
	if err != nil {
		return nil, err
	}
	l := make([]limits.MinMaxLevel, 0, len(info.Symbols))
	for i := range info.Symbols {
		s := &info.Symbols[i]
		pair, err := currency.NewPairDelimiter(s.Symbol, currency.UnderscoreDelimiter)
		if err != nil {
			log.Warnf(log.ExchangeSys, "%s skipping %s symbol limits: %s", e.Name, asset.CoinMarginedFutures, err)
			continue
		}
		mml := limits.MinMaxLevel{
			Key: key.NewExchangeAssetPair(e.Name, asset.CoinMarginedFutures, pair),
		}
		for j := range s.Filters {
			f := &s.Filters[j]
			switch filterType(f.FilterType) {
			case priceFilter:
				mml.MinPrice = f.MinPrice.Float64()
				mml.MaxPrice = f.MaxPrice.Float64()
				mml.PriceStepIncrementSize = f.TickSize.Float64()
			case percentPriceFilter:
				mml.MultiplierUp = f.MultiplierUp.Float64()
				mml.MultiplierDown = f.MultiplierDown.Float64()
				mml.MultiplierDecimal = f.MultiplierDecimal.Float64()
			case lotSizeFilter:
				mml.MinimumBaseAmount = f.MinQuantity.Float64()
				mml.MaximumBaseAmount = f.MaxQuantity.Float64()
				mml.AmountStepIncrementSize = f.StepSize.Float64()
			case marketLotSizeFilter:
				mml.MarketMinQty = f.MinQuantity.Float64()
				mml.MarketMaxQty = f.MaxQuantity.Float64()
				mml.MarketStepIncrementSize = f.StepSize.Float64()
			case maxNumOrdersFilter:
				mml.MaxTotalOrders = boundedInt64(f.Limit)
			case maxNumAlgoOrdersFilter:
				mml.MaxAlgoOrders = boundedInt64(f.Limit)
			}
		}
		l = append(l, mml)
	}
	return l, nil
}

// FetchOptionsExchangeLimits returns the order execution limits of every option. Options take limit orders only and
// have no open order limits
func (e *Exchange) FetchOptionsExchangeLimits(ctx context.Context) ([]limits.MinMaxLevel, error) {
	info, err := e.GetOptionsExchangeInformation(ctx)
	if err != nil {
		return nil, err
	}
	l := make([]limits.MinMaxLevel, 0, len(info.OptionSymbols))
	for i := range info.OptionSymbols {
		s := &info.OptionSymbols[i]
		pair, err := currency.NewPairDelimiter(s.Symbol, currency.DashDelimiter)
		if err != nil {
			log.Warnf(log.ExchangeSys, "%s skipping %s symbol limits: %s", e.Name, asset.Options, err)
			continue
		}
		mml := limits.MinMaxLevel{
			Key:               key.NewExchangeAssetPair(e.Name, asset.Options, pair),
			MultiplierDecimal: float64(s.Unit),
		}
		for j := range s.Filters {
			f := &s.Filters[j]
			switch filterType(f.FilterType) {
			case priceFilter:
				mml.MinPrice = f.MinPrice.Float64()
				mml.MaxPrice = f.MaxPrice.Float64()
				mml.PriceStepIncrementSize = f.TickSize.Float64()
			case lotSizeFilter:
				mml.MinimumBaseAmount = f.MinQuantity.Float64()
				mml.MaximumBaseAmount = f.MaxQuantity.Float64()
				mml.AmountStepIncrementSize = f.StepSize.Float64()
			}
		}
		l = append(l, mml)
	}
	return l, nil
}

// boundedInt64 converts a count into a signed integer, clamping a count beyond its range
func boundedInt64(count uint64) int64 {
	return int64(min(count, math.MaxInt64))
}

// GetAvailableTransferChains returns the available transfer blockchains for the specific cryptocurrency
func (e *Exchange) GetAvailableTransferChains(ctx context.Context, cryptocurrency currency.Code) ([]string, error) {
	if cryptocurrency.IsEmpty() {
		return nil, currency.ErrCurrencyCodeEmpty
	}
	coins, err := e.GetAllCoinsInfo(ctx)
	if err != nil {
		return nil, err
	}
	for i := range coins {
		if !coins[i].Coin.Equal(cryptocurrency) {
			continue
		}
		chains := make([]string, len(coins[i].NetworkList))
		for j := range coins[i].NetworkList {
			chains[j] = coins[i].NetworkList[j].Network
		}
		if len(chains) == 0 {
			break
		}
		return chains, nil
	}
	return nil, fmt.Errorf("%w: no transfer chains for %s", currency.ErrCurrencyNotFound, cryptocurrency)
}

// FormatExchangeCurrency is a method that formats and returns a currency pair
// based on the user currency display preferences
// overrides default implementation to use optional delimiter
func (e *Exchange) FormatExchangeCurrency(p currency.Pair, a asset.Item) (currency.Pair, error) {
	pairFmt, err := e.GetPairFormat(a, true)
	if err != nil {
		return currency.EMPTYPAIR, err
	}
	if a == asset.USDTMarginedFutures {
		return e.formatUSDTMarginedFuturesPair(p, pairFmt), nil
	}
	return p.Format(pairFmt), nil
}

// FormatSymbol formats the given pair to a string suitable for exchange API requests
// overrides default implementation to use optional delimiter
func (e *Exchange) FormatSymbol(p currency.Pair, a asset.Item) (string, error) {
	pairFmt, err := e.GetPairFormat(a, true)
	if err != nil {
		return p.String(), err
	}
	if a == asset.USDTMarginedFutures {
		p = e.formatUSDTMarginedFuturesPair(p, pairFmt)
		return p.String(), nil
	}
	return pairFmt.Format(p), nil
}

// formatUSDTMarginedFuturesPair Binance USDTMarginedFutures pairs have a delimiter
// only if the contract has an expiry date
func (e *Exchange) formatUSDTMarginedFuturesPair(p currency.Pair, pairFmt currency.PairFormat) currency.Pair {
	if isDeliveryDate(p.Quote) {
		pairFmt.Delimiter = currency.UnderscoreDelimiter
	}
	return p.Format(pairFmt)
}

// GetServerTime returns the current exchange server time.
func (e *Exchange) GetServerTime(ctx context.Context, a asset.Item) (time.Time, error) {
	switch a {
	case asset.Spot, asset.Margin:
		resp, err := e.GetExchangeServerTime(ctx)
		if err != nil {
			return time.Time{}, err
		}
		return resp.ServerTime.Time(), nil
	case asset.USDTMarginedFutures:
		return e.USDTMarginedFuturesServerTime(ctx)
	case asset.CoinMarginedFutures:
		return e.CoinMarginedFuturesServerTime(ctx)
	case asset.Options:
		resp, err := e.CheckEOptionsServerTime(ctx)
		if err != nil {
			return time.Time{}, err
		}
		return resp.ServerTime.Time(), nil
	default:
		return time.Time{}, fmt.Errorf("%w %q", asset.ErrNotSupported, a)
	}
}

// defaultFundingInterval is the funding interval of the perpetual contracts the funding rate info does not list, which
// only lists those whose interval, cap or floor was adjusted
const defaultFundingInterval = 8 * time.Hour

// fundingRatePageLimit is the most funding rate or income records one request returns
const fundingRatePageLimit = 1000

// GetLatestFundingRates returns the latest funding rate of a perpetual contract, or of every enabled perpetual contract
// of the asset when the request has no pair
func (e *Exchange) GetLatestFundingRates(ctx context.Context, r *fundingrate.LatestRateRequest) ([]fundingrate.LatestRateResponse, error) {
	if err := common.NilGuard(r); err != nil {
		return nil, err
	}
	if r.IncludePredictedRate {
		return nil, fmt.Errorf("%w IncludePredictedRate", common.ErrFunctionNotSupported)
	}
	var resp []fundingrate.LatestRateResponse
	switch r.Asset {
	case asset.USDTMarginedFutures:
		if err := e.requirePerpetual(r.Asset, r.Pair); err != nil {
			return nil, err
		}
		intervals, err := e.usdtMarginedFuturesFundingIntervals(ctx)
		if err != nil {
			return nil, err
		}
		marks, err := e.USDTMarginedFuturesGetMarkPrice(ctx, r.Pair)
		if err != nil {
			return nil, err
		}
		resp = make([]fundingrate.LatestRateResponse, 0, len(marks))
		for i := range marks {
			rate, ok, err := e.latestFundingRate(r, marks[i].Symbol, marks[i].LastFundingRate, marks[i].NextFundingTime.Time(), marks[i].Time.Time(), intervals)
			if err != nil {
				return nil, err
			}
			if ok {
				resp = append(resp, rate)
			}
		}
	case asset.CoinMarginedFutures:
		if err := e.requirePerpetual(r.Asset, r.Pair); err != nil {
			return nil, err
		}
		intervals, err := e.coinMarginedFuturesFundingIntervals(ctx)
		if err != nil {
			return nil, err
		}
		marks, err := e.GetCoinMarginedFuturesIndexAndMarkPrice(ctx, r.Pair, currency.EMPTYCODE)
		if err != nil {
			return nil, err
		}
		resp = make([]fundingrate.LatestRateResponse, 0, len(marks))
		for i := range marks {
			rate, ok, err := e.latestFundingRate(r, marks[i].Symbol, marks[i].LastFundingRate, marks[i].NextFundingTime.Time(), marks[i].Time.Time(), intervals)
			if err != nil {
				return nil, err
			}
			if ok {
				resp = append(resp, rate)
			}
		}
	default:
		return nil, fmt.Errorf("%w %q", asset.ErrNotSupported, r.Asset)
	}
	return resp, nil
}

// requirePerpetual returns an error for a pair that is not a perpetual contract of the asset; an empty pair stands for
// every contract
func (e *Exchange) requirePerpetual(a asset.Item, pair currency.Pair) error {
	if pair.IsEmpty() {
		return nil
	}
	isPerpetual, err := e.IsPerpetualFutureCurrency(a, pair)
	if err != nil {
		return err
	}
	if !isPerpetual {
		return fmt.Errorf("%w: %s %s", futures.ErrNotPerpetualFuture, a, pair)
	}
	return nil
}

// latestFundingRate converts a contract's funding rate from its mark price. A request for every pair reports false for
// a contract that is not an enabled perpetual
func (e *Exchange) latestFundingRate(r *fundingrate.LatestRateRequest, symbol string, rate types.Number, nextFundingTime, checked time.Time, intervals map[string]time.Duration) (fundingrate.LatestRateResponse, bool, error) {
	pair := r.Pair
	if pair.IsEmpty() {
		var err error
		if pair, err = e.MatchSymbolWithAvailablePairs(symbol, r.Asset, true); err != nil {
			if errors.Is(err, currency.ErrPairNotFound) {
				return fundingrate.LatestRateResponse{}, false, nil
			}
			return fundingrate.LatestRateResponse{}, false, err
		}
		enabled, err := e.IsPairEnabled(pair, r.Asset)
		if err != nil {
			return fundingrate.LatestRateResponse{}, false, err
		}
		if isPerpetual, err := e.IsPerpetualFutureCurrency(r.Asset, pair); err != nil || !enabled || !isPerpetual {
			return fundingrate.LatestRateResponse{}, false, err
		}
	}
	interval, ok := intervals[symbol]
	if !ok {
		interval = defaultFundingInterval
	}
	return fundingrate.LatestRateResponse{
		Exchange: e.Name,
		Asset:    r.Asset,
		Pair:     pair,
		LatestRate: fundingrate.Rate{
			Time: nextFundingTime.Add(-interval),
			Rate: rate.Decimal(),
		},
		TimeOfNextRate: nextFundingTime,
		TimeChecked:    checked,
	}, true, nil
}

// usdtMarginedFuturesFundingIntervals returns the funding interval of each USDⓈ-M contract the funding rate info lists
func (e *Exchange) usdtMarginedFuturesFundingIntervals(ctx context.Context) (map[string]time.Duration, error) {
	info, err := e.USDTMarginedFuturesGetFundingRateInfo(ctx)
	if err != nil {
		return nil, err
	}
	intervals := make(map[string]time.Duration, len(info))
	for i := range info {
		intervals[info[i].Symbol] = time.Duration(boundedInt64(info[i].FundingIntervalHours)) * time.Hour
	}
	return intervals, nil
}

// coinMarginedFuturesFundingIntervals returns the funding interval of each COIN-M contract the funding rate info lists
func (e *Exchange) coinMarginedFuturesFundingIntervals(ctx context.Context) (map[string]time.Duration, error) {
	info, err := e.GetCoinMarginedFuturesFundingRateInfo(ctx)
	if err != nil {
		return nil, err
	}
	intervals := make(map[string]time.Duration, len(info))
	for i := range info {
		intervals[info[i].Symbol] = time.Duration(boundedInt64(info[i].FundingIntervalHours)) * time.Hour
	}
	return intervals, nil
}

// GetHistoricalFundingRates returns funding rates for a given asset and currency for a time period
func (e *Exchange) GetHistoricalFundingRates(ctx context.Context, r *fundingrate.HistoricalRatesRequest) (*fundingrate.HistoricalRates, error) {
	ctx = e.signingContext(ctx)
	if err := common.NilGuard(r); err != nil {
		return nil, err
	}
	if r.IncludePredictedRate {
		return nil, fmt.Errorf("%w IncludePredictedRate", common.ErrFunctionNotSupported)
	}
	if !r.PaymentCurrency.IsEmpty() {
		return nil, fmt.Errorf("%w PaymentCurrency", common.ErrFunctionNotSupported)
	}
	if r.Asset != asset.USDTMarginedFutures && r.Asset != asset.CoinMarginedFutures {
		return nil, fmt.Errorf("%w %q", asset.ErrNotSupported, r.Asset)
	}
	if r.Pair.IsEmpty() {
		return nil, currency.ErrCurrencyPairEmpty
	}
	if err := common.StartEndTimeCheck(r.StartDate, r.EndDate); err != nil {
		return nil, err
	}
	if err := e.requirePerpetual(r.Asset, r.Pair); err != nil {
		return nil, err
	}
	symbol, err := e.FormatSymbol(r.Pair, r.Asset)
	if err != nil {
		return nil, err
	}
	resp := &fundingrate.HistoricalRates{
		Exchange:  e.Name,
		Asset:     r.Asset,
		Pair:      r.Pair,
		StartDate: r.StartDate,
		EndDate:   r.EndDate,
	}
	if r.Asset == asset.USDTMarginedFutures {
		err = e.usdtMarginedFuturesHistoricalFundingRates(ctx, r, symbol, resp)
	} else {
		err = e.coinMarginedFuturesHistoricalFundingRates(ctx, r, symbol, resp)
	}
	if err != nil {
		return nil, err
	}
	return resp, nil
}

// fundingPayment is a funding fee paid or received
type fundingPayment struct {
	time   time.Time
	asset  currency.Code
	amount types.Number
}

// addFundingPayments adds each payment to the payment sum and to the rate nearest it, that of the funding time it was
// paid at; funding times are a few milliseconds past the hour, so payments are matched by proximity. Payments more than
// half a funding interval from every rate fall outside the rates fetched. The rates are in ascending time order
func addFundingPayments(resp *fundingrate.HistoricalRates, payments []fundingPayment, interval time.Duration) {
	for i := range payments {
		x := sort.Search(len(resp.FundingRates), func(j int) bool { return !resp.FundingRates[j].Time.Before(payments[i].time) })
		if x == len(resp.FundingRates) || (x > 0 && payments[i].time.Sub(resp.FundingRates[x-1].Time) < resp.FundingRates[x].Time.Sub(payments[i].time)) {
			x--
		}
		if x < 0 || payments[i].time.Sub(resp.FundingRates[x].Time).Abs() >= interval/2 {
			continue
		}
		if resp.PaymentCurrency.IsEmpty() {
			resp.PaymentCurrency = payments[i].asset
		}
		amount := payments[i].amount.Decimal()
		resp.FundingRates[x].Payment = resp.FundingRates[x].Payment.Add(amount)
		resp.PaymentSum = resp.PaymentSum.Add(amount)
	}
}

// usdtMarginedFuturesHistoricalFundingRates adds a USDⓈ-M contract's funding rates, latest rate and, when requested,
// funding fees to resp
func (e *Exchange) usdtMarginedFuturesHistoricalFundingRates(ctx context.Context, r *fundingrate.HistoricalRatesRequest, symbol string, resp *fundingrate.HistoricalRates) error {
	intervals, err := e.usdtMarginedFuturesFundingIntervals(ctx)
	if err != nil {
		return err
	}
	interval := cmp.Or(intervals[symbol], defaultFundingInterval)
	var hasDividendRate bool
	for start := r.StartDate; ; {
		page, err := e.USDTMarginedFuturesGetFundingHistory(ctx, r.Pair, start, r.EndDate, fundingRatePageLimit)
		if err != nil {
			return err
		}
		for i := range page {
			resp.FundingRates = append(resp.FundingRates, fundingrate.Rate{Time: page[i].FundingTime.Time(), Rate: page[i].FundingRate.Decimal()})
			hasDividendRate = hasDividendRate || page[i].RateType == "Special"
		}
		if len(page) < fundingRatePageLimit {
			break
		}
		// The start time is inclusive, and a page ending at the end leaves nothing after it
		start = page[len(page)-1].FundingTime.Time().Add(time.Millisecond)
		if start.After(r.EndDate) {
			break
		}
	}
	marks, err := e.USDTMarginedFuturesGetMarkPrice(ctx, r.Pair)
	if err != nil {
		return err
	}
	if len(marks) == 0 {
		return fmt.Errorf("%w: no mark price for %s", fundingrate.ErrNoFundingRatesFound, symbol)
	}
	resp.LatestRate = fundingrate.Rate{Time: marks[0].NextFundingTime.Time().Add(-interval), Rate: marks[0].LastFundingRate.Decimal()}
	resp.TimeOfNextRate = marks[0].NextFundingTime.Time()
	if !r.IncludePayments {
		return nil
	}
	incomeTypes := []IncomeType{IncomeTypeFundingFee}
	if hasDividendRate {
		// The fees of the additional rates that stock dividends generate have an income type of their own
		incomeTypes = append(incomeTypes, IncomeTypeSpecialFundingFee)
	}
	var payments []fundingPayment
	for _, incomeType := range incomeTypes {
		for start, end := range fundingFeeWindows(r.StartDate, r.EndDate) {
			income, err := e.USDTMarginedFuturesAccountIncomeHistory(ctx, &USDTMarginedFuturesIncomeHistoryRequest{
				Symbol:     r.Pair,
				IncomeType: incomeType,
				StartTime:  start,
				EndTime:    end,
				Limit:      fundingRatePageLimit,
			})
			if err != nil {
				return err
			}
			for i := range income {
				payments = append(payments, fundingPayment{time: income[i].Time.Time(), asset: income[i].Asset, amount: income[i].Income})
			}
		}
	}
	addFundingPayments(resp, payments, interval)
	return nil
}

// coinMarginedFuturesHistoricalFundingRates adds a COIN-M contract's funding rates, latest rate and, when requested,
// funding fees to resp
func (e *Exchange) coinMarginedFuturesHistoricalFundingRates(ctx context.Context, r *fundingrate.HistoricalRatesRequest, symbol string, resp *fundingrate.HistoricalRates) error {
	intervals, err := e.coinMarginedFuturesFundingIntervals(ctx)
	if err != nil {
		return err
	}
	interval := cmp.Or(intervals[symbol], defaultFundingInterval)
	for start := r.StartDate; ; {
		page, err := e.CoinMarginedFuturesGetFundingHistory(ctx, &CoinMarginedFuturesFundingRateHistoryRequest{
			Symbol:    r.Pair,
			StartTime: start,
			EndTime:   r.EndDate,
			Limit:     fundingRatePageLimit,
		})
		if err != nil {
			return err
		}
		for i := range page {
			resp.FundingRates = append(resp.FundingRates, fundingrate.Rate{Time: page[i].FundingTime.Time(), Rate: page[i].FundingRate.Decimal()})
		}
		if len(page) < fundingRatePageLimit {
			break
		}
		// The start time is inclusive, and a page ending at the end leaves nothing after it
		start = page[len(page)-1].FundingTime.Time().Add(time.Millisecond)
		if start.After(r.EndDate) {
			break
		}
	}
	marks, err := e.GetCoinMarginedFuturesIndexAndMarkPrice(ctx, r.Pair, currency.EMPTYCODE)
	if err != nil {
		return err
	}
	if len(marks) == 0 {
		return fmt.Errorf("%w: no mark price for %s", fundingrate.ErrNoFundingRatesFound, symbol)
	}
	resp.LatestRate = fundingrate.Rate{Time: marks[0].NextFundingTime.Time().Add(-interval), Rate: marks[0].LastFundingRate.Decimal()}
	resp.TimeOfNextRate = marks[0].NextFundingTime.Time()
	if !r.IncludePayments {
		return nil
	}
	var payments []fundingPayment
	for start, end := range fundingFeeWindows(r.StartDate, r.EndDate) {
		income, err := e.CoinMarginedFuturesIncomeHistory(ctx, &CoinMarginedFuturesIncomeHistoryRequest{
			Symbol:     r.Pair,
			IncomeType: "FUNDING_FEE",
			StartTime:  start,
			EndTime:    end,
			Limit:      fundingRatePageLimit,
		})
		if err != nil {
			return err
		}
		for i := range income {
			payments = append(payments, fundingPayment{time: income[i].Time.Time(), asset: income[i].Asset, amount: income[i].Income})
		}
	}
	addFundingPayments(resp, payments, interval)
	return nil
}

// fundingFeeWindows splits a time range into inclusive windows short enough for their funding fees to fit one page: a
// contract pays at most two fees each funding time, one for each position side in hedge mode, and the windows assume
// Binance's shortest funding interval, an hour, since a contract may have paid more often in the past than it does now
func fundingFeeWindows(start, end time.Time) iter.Seq2[time.Time, time.Time] {
	const span = time.Hour * fundingRatePageLimit / 2
	return func(yield func(time.Time, time.Time) bool) {
		for windowStart := start; !windowStart.After(end); windowStart = windowStart.Add(span) {
			windowEnd := windowStart.Add(span - time.Millisecond)
			if windowEnd.After(end) {
				windowEnd = end
			}
			if !yield(windowStart, windowEnd) {
				return
			}
		}
	}
}

// IsPerpetualFutureCurrency ensures a given asset and currency is a perpetual future
func (e *Exchange) IsPerpetualFutureCurrency(a asset.Item, cp currency.Pair) (bool, error) {
	switch a {
	case asset.CoinMarginedFutures:
		if cp.IsEmpty() {
			return false, currency.ErrCurrencyPairEmpty
		}
		return cp.Quote.Equal(currency.PERP), nil
	case asset.USDTMarginedFutures:
		if cp.IsEmpty() {
			return false, currency.ErrCurrencyPairEmpty
		}
		// A delivery contract quotes its delivery date (BTCUSDT/261225), a perpetual its quote asset
		return !isDeliveryDate(cp.Quote), nil
	default:
		return false, nil
	}
}

// isDeliveryDate reports whether a pair's quote is the delivery date of a delivery contract, such as 261225
func isDeliveryDate(quote currency.Code) bool {
	s := quote.String()
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// SetCollateralMode sets the USDⓈ-M account's collateral mode: Multi-Assets Mode or Single-Asset Mode
func (e *Exchange) SetCollateralMode(ctx context.Context, a asset.Item, collateralMode collateral.Mode) error {
	if a != asset.USDTMarginedFutures {
		return fmt.Errorf("%w %q", asset.ErrNotSupported, a)
	}
	if collateralMode != collateral.MultiMode && collateralMode != collateral.SingleMode {
		return fmt.Errorf("%w %v", order.ErrCollateralInvalid, collateralMode)
	}
	err := e.USDTMarginedFuturesSetAssetsMode(ctx, collateralMode == collateral.MultiMode)
	if isCollateralModeAlreadySet(err) {
		return nil
	}
	return err
}

// isCollateralModeAlreadySet reports whether Binance refused a collateral mode change only because the account already
// has that mode: the refusal alone or with its reply's HTTP status error, so that another failure beside it, such as a
// failed recording of the reply, is still returned
func isCollateralModeAlreadySet(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.Code == -4171 && (err == apiErr || errors.Is(err, request.ErrBadStatus))
}

// GetCollateralMode returns the USDⓈ-M account's collateral mode: Multi-Assets Mode or Single-Asset Mode
func (e *Exchange) GetCollateralMode(ctx context.Context, a asset.Item) (collateral.Mode, error) {
	if a != asset.USDTMarginedFutures {
		return collateral.UnknownMode, fmt.Errorf("%w %q", asset.ErrNotSupported, a)
	}
	isMulti, err := e.GetUSDTMarginedFuturesAssetsMode(ctx)
	if err != nil {
		return collateral.UnknownMode, err
	}
	if isMulti {
		return collateral.MultiMode, nil
	}
	return collateral.SingleMode, nil
}

// SetMarginType sets a USDⓈ-M or COIN-M symbol's margin type, isolated or cross
func (e *Exchange) SetMarginType(ctx context.Context, item asset.Item, pair currency.Pair, tp margin.Type) error {
	if item != asset.USDTMarginedFutures && item != asset.CoinMarginedFutures {
		return fmt.Errorf("%w %v", asset.ErrNotSupported, item)
	}
	mt, err := e.marginTypeToString(tp)
	if err != nil {
		return err
	}
	if item == asset.CoinMarginedFutures {
		_, err = e.CoinMarginedFuturesChangeMarginType(ctx, pair, mt)
	} else {
		err = e.USDTMarginedFuturesChangeInitialMarginType(ctx, pair, mt)
	}
	if isMarginTypeAlreadySet(err) {
		return nil
	}
	return err
}

// isMarginTypeAlreadySet reports whether Binance refused a margin type change only because the symbol already has that
// margin type: the refusal alone or with its reply's HTTP status error, so that another failure beside it, such as a
// failed recording of the reply, is still returned
func isMarginTypeAlreadySet(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.Code == -4046 && (err == apiErr || errors.Is(err, request.ErrBadStatus))
}

// ChangePositionMargin adds margin to or removes margin from an isolated USDⓈ-M or COIN-M position: the difference
// between its original and its new allocated margin. MarginSide is the position side (BOTH, LONG or SHORT), which
// Hedge Mode positions require
func (e *Exchange) ChangePositionMargin(ctx context.Context, req *margin.PositionChangeRequest) (*margin.PositionChangeResponse, error) {
	if err := common.NilGuard(req); err != nil {
		return nil, err
	}
	if req.Pair.IsEmpty() {
		return nil, currency.ErrCurrencyPairEmpty
	}
	if req.Asset != asset.USDTMarginedFutures && req.Asset != asset.CoinMarginedFutures {
		return nil, fmt.Errorf("%w %v", asset.ErrNotSupported, req.Asset)
	}
	if req.NewAllocatedMargin == 0 {
		return nil, fmt.Errorf("%w %v %v", margin.ErrNewAllocatedMarginRequired, req.Asset, req.Pair)
	}
	if req.OriginalAllocatedMargin == 0 {
		return nil, fmt.Errorf("%w %v %v", margin.ErrOriginalPositionMarginRequired, req.Asset, req.Pair)
	}
	if req.MarginType != margin.Unset && req.MarginType != margin.Isolated {
		return nil, fmt.Errorf("%w %v %v", margin.ErrMarginTypeUnsupported, req.Asset, req.Pair)
	}
	for _, m := range []float64{req.NewAllocatedMargin, req.OriginalAllocatedMargin} {
		if math.IsNaN(m) || math.IsInf(m, 0) {
			return nil, fmt.Errorf("%w: %v", errInvalidMarginAmount, m)
		}
	}
	// Decimal arithmetic keeps the change as precise as the amounts, which float subtraction would not
	change := decimal.MustFromFloat(req.NewAllocatedMargin).Sub(decimal.MustFromFloat(req.OriginalAllocatedMargin))
	if change.IsZero() {
		return nil, fmt.Errorf("%w: the new allocated margin equals the original", errMarginAmountRequired)
	}
	amount := change.Abs().InexactFloat64()
	positionSide := PositionSide(strings.ToUpper(req.MarginSide))
	var err error
	changeType := uint64(1) // 1 adds position margin and 2 reduces it
	if change.IsNegative() {
		changeType = 2
	}
	if req.Asset == asset.CoinMarginedFutures {
		_, err = e.CoinMarginedFuturesModifyIsolatedPositionMargin(ctx, &CoinMarginedFuturesModifyIsolatedPositionMarginRequest{Symbol: req.Pair, PositionSide: positionSide, Amount: amount, Type: changeType})
	} else {
		_, err = e.USDTMarginedFuturesModifyIsolatedPositionMarginRequest(ctx, req.Pair, positionSide, changeType, amount)
	}
	if err != nil {
		return nil, err
	}
	return &margin.PositionChangeResponse{
		Exchange:        e.Name,
		Pair:            req.Pair,
		Asset:           req.Asset,
		MarginType:      req.MarginType,
		AllocatedMargin: req.NewAllocatedMargin,
	}, nil
}

// marginTypeToString converts the GCT margin type to Binance's string
func (e *Exchange) marginTypeToString(mt margin.Type) (MarginType, error) {
	switch mt {
	case margin.Isolated:
		return MarginTypeIsolated, nil
	case margin.Multi:
		return "CROSSED", nil
	}
	return "", fmt.Errorf("%w %v", margin.ErrInvalidMarginType, mt)
}

// positionSideFor returns the position side of a direction: LONG or SHORT, Hedge Mode's positions, or BOTH, the
// one-way position, without a direction
func positionSideFor(direction order.Side) PositionSide {
	switch {
	case direction.IsLong():
		return "LONG"
	case direction.IsShort():
		return "SHORT"
	default:
		return "BOTH"
	}
}

// summaryPositionSide returns the side of the symbol's position a summary is of, from the amount of each position the
// account reports for the symbol by side. A direction selects Hedge Mode's long or short position, or the one-way
// position when the account reports that one and not the side selected. Hedge Mode has no open one-way position, so
// without a direction its one open side is taken, and a direction is required while both sides are open. With neither
// open the one-way position is taken where the account reports it, and otherwise the long side, as both sides have the
// symbol's leverage and margin type
func summaryPositionSide(direction order.Side, symbol string, sides map[PositionSide]types.Number) (PositionSide, error) {
	positionSide := positionSideFor(direction)
	if positionSide != "BOTH" {
		_, hedged := sides[positionSide]
		if _, oneWay := sides["BOTH"]; oneWay && !hedged {
			return "BOTH", nil
		}
		return positionSide, nil
	}
	long, short := sides["LONG"] != 0, sides["SHORT"] != 0
	_, oneWay := sides["BOTH"]
	_, hedged := sides["LONG"]
	switch {
	case long && short:
		return "", fmt.Errorf("%w: %s has both a long and a short position open", errPositionDirectionRequired, symbol)
	case short:
		return "SHORT", nil
	case long, hedged && !oneWay:
		return "LONG", nil
	default:
		return positionSide, nil
	}
}

// GetFuturesPositionSummary returns a USDⓈ-M or COIN-M position's summary. In Hedge Mode the request's Direction
// selects the long or the short position. Without one, as the RPC server sends, the summary is of the one-way
// position, or in Hedge Mode of its one open side; with both sides open a Direction is required. A symbol without an
// open position has a summary too, of its leverage, margin type and collateral. A COIN-M position's collateral is its
// margin asset: the underlying pair's base when the request has one, and the symbol's margin asset from exchange
// information otherwise
func (e *Exchange) GetFuturesPositionSummary(ctx context.Context, req *futures.PositionSummaryRequest) (*futures.PositionSummary, error) {
	ctx = e.signingContext(ctx)
	if err := common.NilGuard(req); err != nil {
		return nil, err
	}
	if req.CalculateOffline {
		return nil, common.ErrCannotCalculateOffline
	}
	if req.Pair.IsEmpty() {
		return nil, currency.ErrCurrencyPairEmpty
	}
	switch req.Asset {
	case asset.USDTMarginedFutures:
		return e.usdtMarginedFuturesPositionSummary(ctx, req)
	case asset.CoinMarginedFutures:
		return e.coinMarginedFuturesPositionSummary(ctx, req)
	default:
		return nil, fmt.Errorf("%w %v", asset.ErrNotSupported, req.Asset)
	}
}

// usdtMarginedFuturesPositionSummary returns a USDⓈ-M position's summary from the position information, with the
// position's leverage, margin type and collateral from the account information. Multi-Assets Mode collateral is the
// account's, valued in USD
func (e *Exchange) usdtMarginedFuturesPositionSummary(ctx context.Context, req *futures.PositionSummaryRequest) (*futures.PositionSummary, error) {
	symbol, err := e.FormatSymbol(req.Pair, asset.USDTMarginedFutures)
	if err != nil {
		return nil, err
	}
	account, err := e.USDTMarginedFuturesAccountInformationV2(ctx)
	if err != nil {
		return nil, err
	}
	sides := make(map[PositionSide]types.Number, 2)
	for i := range account.Positions {
		if account.Positions[i].Symbol == symbol {
			sides[account.Positions[i].PositionSide] = account.Positions[i].PositionAmount
		}
	}
	positionSide, err := summaryPositionSide(req.Direction, symbol, sides)
	if err != nil {
		return nil, err
	}
	var accountPosition *USDTMarginedFuturesPosition
	for i := range account.Positions {
		if account.Positions[i].Symbol == symbol && account.Positions[i].PositionSide == positionSide {
			accountPosition = &account.Positions[i]
			break
		}
	}
	if accountPosition == nil {
		return nil, fmt.Errorf("%w: %s %s %s account position", futures.ErrNoPositionsFound, req.Asset, req.Pair, positionSide)
	}
	positions, err := e.USDTMarginedFuturesPositionsInfoV3(ctx, req.Pair)
	if err != nil {
		return nil, err
	}
	var position *USDTMarginedFuturesPositionInformationV3Response
	for i := range positions {
		if positions[i].Symbol == symbol && positions[i].PositionSide == positionSide {
			position = &positions[i]
			break
		}
	}
	isMarginAsset := func(a USDTMarginedFuturesAsset) bool { return a.Asset.Equal(position.MarginAsset) }
	if position == nil {
		// Position Information V3 leaves out a symbol without a position or open orders
		position = &USDTMarginedFuturesPositionInformationV3Response{
			MarginAsset: futuresCostAsset(asset.USDTMarginedFutures, req.Pair),
			UpdateTime:  accountPosition.UpdateTime,
		}
		if !slices.ContainsFunc(account.Assets, isMarginAsset) {
			// A dated contract's quote is its delivery date, and a pair made from a bare symbol can be split in the wrong
			// place, so the available pair of the symbol before any date gives the currency. Multi-Assets Mode collateral
			// doesn't depend on it
			contract, _, _ := strings.Cut(symbol, currency.UnderscoreDelimiter)
			available, err := e.MatchSymbolWithAvailablePairs(contract, asset.USDTMarginedFutures, false)
			if err == nil {
				position.MarginAsset = futuresCostAsset(asset.USDTMarginedFutures, available)
			} else if !account.MultiAssetsMargin {
				return nil, err
			}
		}
	}
	summary := &futures.PositionSummary{
		Pair:                         req.Pair,
		Asset:                        req.Asset,
		MarginType:                   marginAccountType(accountPosition.Isolated),
		CollateralMode:               collateral.SingleMode,
		Currency:                     position.MarginAsset,
		NotionalSize:                 position.Notional.Decimal(),
		Leverage:                     accountPosition.Leverage.Decimal(),
		MaintenanceMarginRequirement: position.MaintenanceMargin.Decimal(),
		InitialMarginRequirement:     position.PositionInitialMargin.Decimal(),
		EstimatedLiquidationPrice:    position.LiquidationPrice.Decimal(),
		CollateralUsed:               position.PositionInitialMargin.Decimal(),
		MarkPrice:                    position.MarkPrice.Decimal(),
		CurrentSize:                  position.PositionAmount.Decimal(),
		ContractSettlementType:       futures.Linear,
		AverageOpenPrice:             position.EntryPrice.Decimal(),
		UnrealisedPNL:                position.UnrealisedProfit.Decimal(),
		LastUpdated:                  position.UpdateTime.Time(),
	}
	if accountPosition.Isolated {
		summary.IsolatedMargin = position.IsolatedWallet.Decimal()
		summary.CollateralUsed = summary.IsolatedMargin
	}
	if account.MultiAssetsMargin {
		summary.CollateralMode = collateral.MultiMode
		summary.TotalCollateral = account.TotalWalletBalance.Decimal()
		summary.FreeCollateral = account.AvailableBalance.Decimal()
	} else {
		i := slices.IndexFunc(account.Assets, isMarginAsset)
		if i == -1 {
			return nil, fmt.Errorf("%w: %s %s %s collateral", currency.ErrCurrencyNotFound, req.Asset, req.Pair, position.MarginAsset)
		}
		summary.TotalCollateral = account.Assets[i].WalletBalance.Decimal()
		summary.FreeCollateral = account.Assets[i].AvailableBalance.Decimal()
	}
	setCollateralFractions(summary)
	return summary, nil
}

// coinMarginedFuturesPositionSummary returns a COIN-M position's summary from the position information, with the
// position's margin requirements, margin type and collateral from the account information
func (e *Exchange) coinMarginedFuturesPositionSummary(ctx context.Context, req *futures.PositionSummaryRequest) (*futures.PositionSummary, error) {
	symbol, err := e.FormatSymbol(req.Pair, asset.CoinMarginedFutures)
	if err != nil {
		return nil, err
	}
	marginAsset := req.UnderlyingPair.Base
	if marginAsset.IsEmpty() {
		var info *CoinMarginedFuturesExchangeInfoResponse
		if info, err = e.CoinMarginedFuturesExchangeInfo(ctx); err != nil {
			return nil, err
		}
		for i := range info.Symbols {
			if info.Symbols[i].Symbol == symbol {
				marginAsset = info.Symbols[i].MarginAsset
				break
			}
		}
		if marginAsset.IsEmpty() {
			return nil, fmt.Errorf("%w: %s margin asset", currency.ErrCurrencyNotFound, symbol)
		}
	}
	account, err := e.GetCoinMarginedFuturesAccountInfo(ctx)
	if err != nil {
		return nil, err
	}
	sides := make(map[PositionSide]types.Number, 2)
	for i := range account.Positions {
		if account.Positions[i].Symbol == symbol {
			sides[account.Positions[i].PositionSide] = account.Positions[i].PositionAmount
		}
	}
	positionSide, err := summaryPositionSide(req.Direction, symbol, sides)
	if err != nil {
		return nil, err
	}
	var accountPosition *CoinMarginedFuturesAccountInformationPosition
	for i := range account.Positions {
		if account.Positions[i].Symbol == symbol && account.Positions[i].PositionSide == positionSide {
			accountPosition = &account.Positions[i]
			break
		}
	}
	if accountPosition == nil {
		return nil, fmt.Errorf("%w: %s %s %s account position", futures.ErrNoPositionsFound, req.Asset, req.Pair, positionSide)
	}
	var accountAsset *CoinMarginedFuturesAccountAsset
	for i := range account.Assets {
		if account.Assets[i].Asset.Equal(marginAsset) {
			accountAsset = &account.Assets[i]
			break
		}
	}
	if accountAsset == nil {
		return nil, fmt.Errorf("%w: %s collateral", currency.ErrCurrencyNotFound, marginAsset)
	}
	// The contract pair, such as BTCUSD, is what the position information takes, which is the GCT pair's base
	positions, err := e.CoinMarginedFuturesPositionsInfo(ctx, currency.EMPTYCODE, req.Pair.Base)
	if err != nil {
		return nil, err
	}
	var position *CoinMarginedFuturesPositionInformationResponse
	for i := range positions {
		if positions[i].Symbol == symbol && positions[i].PositionSide == positionSide {
			position = &positions[i]
			break
		}
	}
	if position == nil {
		return nil, fmt.Errorf("%w: %s %s %s position information", futures.ErrNoPositionsFound, req.Asset, req.Pair, positionSide)
	}
	summary := &futures.PositionSummary{
		Pair:                         req.Pair,
		Asset:                        req.Asset,
		MarginType:                   marginAccountType(accountPosition.Isolated),
		CollateralMode:               collateral.SingleMode,
		Currency:                     marginAsset,
		NotionalSize:                 position.NotionalValue.Decimal(),
		Leverage:                     position.Leverage.Decimal(),
		MaintenanceMarginRequirement: accountPosition.MaintenanceMargin.Decimal(),
		InitialMarginRequirement:     accountPosition.PositionInitialMargin.Decimal(),
		EstimatedLiquidationPrice:    position.LiquidationPrice.Decimal(),
		CollateralUsed:               accountPosition.PositionInitialMargin.Decimal(),
		MarkPrice:                    position.MarkPrice.Decimal(),
		CurrentSize:                  position.PositionAmount.Decimal(),
		ContractSettlementType:       futures.Inverse,
		AverageOpenPrice:             position.EntryPrice.Decimal(),
		UnrealisedPNL:                position.UnrealisedProfit.Decimal(),
		FreeCollateral:               accountAsset.AvailableBalance.Decimal(),
		TotalCollateral:              accountAsset.WalletBalance.Decimal(),
		LastUpdated:                  position.UpdateTime.Time(),
	}
	if accountPosition.Isolated {
		summary.IsolatedMargin = position.IsolatedWallet.Decimal()
		summary.CollateralUsed = summary.IsolatedMargin
	}
	setCollateralFractions(summary)
	return summary, nil
}

// setCollateralFractions sets the collateral a position summary's account holds back and the share of it the
// position's maintenance margin takes, in percent. Unrealised profit can lift the free collateral above the total, and
// nothing is held back then, as futuresBalance reports it
func setCollateralFractions(summary *futures.PositionSummary) {
	if summary.FreeCollateral.LessThan(summary.TotalCollateral) {
		summary.FrozenBalance = summary.TotalCollateral.Sub(summary.FreeCollateral)
	}
	if !summary.TotalCollateral.IsZero() {
		summary.MaintenanceMarginFraction = summary.MaintenanceMarginRequirement.Div(summary.TotalCollateral).Mul(decimal.NewFromInt(100))
	}
}

// futuresOrdersWindow is the longest time window the USDⓈ-M and COIN-M All Orders endpoints take, which must be
// shorter than seven days
const futuresOrdersWindow = 7*24*time.Hour - time.Millisecond

// futuresOrdersInWindow collects every order from start to end through fetch, which returns at most limit orders. A
// window longer than the endpoints take is split first, and a full reply, which may leave orders out, has its window
// halved until each part's orders fit or the part is a single millisecond, which can't be split. Windows are whole
// milliseconds, as Binance's times are, so the parts of a window cover it without gaps
func futuresOrdersInWindow[T any](start, end time.Time, limit int, fetch func(start, end time.Time) ([]T, error)) ([]T, error) {
	start, end = start.Truncate(time.Millisecond), end.Truncate(time.Millisecond)
	if end.Sub(start) > futuresOrdersWindow {
		first, err := futuresOrdersInWindow(start, start.Add(futuresOrdersWindow), limit, fetch)
		if err != nil {
			return nil, err
		}
		rest, err := futuresOrdersInWindow(start.Add(futuresOrdersWindow+time.Millisecond), end, limit, fetch)
		if err != nil {
			return nil, err
		}
		return append(first, rest...), nil
	}
	orders, err := fetch(start, end)
	if err != nil {
		return nil, err
	}
	if len(orders) < limit || !end.After(start) {
		return orders, nil
	}
	middle := start.Add(end.Sub(start) / 2).Truncate(time.Millisecond)
	first, err := futuresOrdersInWindow(start, middle, limit, fetch)
	if err != nil {
		return nil, err
	}
	rest, err := futuresOrdersInWindow(middle.Add(time.Millisecond), end, limit, fetch)
	if err != nil {
		return nil, err
	}
	return append(first, rest...), nil
}

// GetFuturesPositionOrders returns the orders of each pair's position from the request's start, at most the
// exchange's maximum order history ago, to its end, now when unset. Every order of the window is collected (see
// futuresOrdersInWindow), each with the leverage and margin type of the pair's position, where Binance returns one, and
// with what it executed as its amount, since a position tracker adds up the amounts of its orders
func (e *Exchange) GetFuturesPositionOrders(ctx context.Context, req *futures.PositionsRequest) ([]futures.PositionResponse, error) {
	ctx = e.signingContext(ctx)
	if err := common.NilGuard(req); err != nil {
		return nil, err
	}
	if len(req.Pairs) == 0 {
		return nil, currency.ErrCurrencyPairsEmpty
	}
	var settlementType futures.ContractSettlementType
	switch req.Asset {
	case asset.USDTMarginedFutures:
		settlementType = futures.Linear
	case asset.CoinMarginedFutures:
		settlementType = futures.Inverse
	default:
		return nil, fmt.Errorf("%w: futures position orders for %s", asset.ErrNotSupported, req.Asset)
	}
	now := time.Now()
	start, end := req.StartDate, req.EndDate
	if end.IsZero() {
		end = now
	}
	if time.Since(start) > e.Features.Supports.MaximumOrderHistory+time.Hour {
		earliest := now.Add(-e.Features.Supports.MaximumOrderHistory)
		if !req.RespectOrderHistoryLimits {
			return nil, fmt.Errorf("%w max lookup %v", futures.ErrOrderHistoryTooLarge, earliest)
		}
		start = earliest
	}
	if err := common.StartEndTimeCheck(start, end); err != nil {
		return nil, err
	}
	resp := make([]futures.PositionResponse, len(req.Pairs))
	for i, p := range req.Pairs {
		if p.IsEmpty() {
			return nil, currency.ErrCurrencyPairEmpty
		}
		var orders []order.Detail
		var err error
		if req.Asset == asset.USDTMarginedFutures {
			orders, err = e.usdtMarginedFuturesPositionOrders(ctx, p, start, end)
		} else {
			orders, err = e.coinMarginedFuturesPositionOrders(ctx, p, start, end)
		}
		if err != nil {
			return nil, err
		}
		resp[i] = futures.PositionResponse{
			Pair:                   p,
			Asset:                  req.Asset,
			ContractSettlementType: settlementType,
			Orders:                 orders,
		}
	}
	return resp, nil
}

// positionMarginType converts a position's margin type for its orders, leaving one it cannot convert unset with a
// logged warning rather than failing the orders
func (e *Exchange) positionMarginType(a asset.Item, pair currency.Pair, marginType string) margin.Type {
	mt, err := margin.StringToMarginType(marginType)
	if err != nil {
		log.Warnf(log.ExchangeSys, "%s %s %s position: %v", e.Name, a, pair, err)
	}
	return mt
}

// usdtMarginedFuturesPositionOrders returns a USDⓈ-M pair's orders from start to end, with its position's leverage and
// margin type
func (e *Exchange) usdtMarginedFuturesPositionOrders(ctx context.Context, pair currency.Pair, start, end time.Time) ([]order.Detail, error) {
	positions, err := e.USDTMarginedFuturesPositionsInfoV2(ctx, pair)
	if err != nil {
		return nil, err
	}
	var leverage float64
	var marginType margin.Type
	if len(positions) > 0 {
		// Binance applies one leverage and margin type to every position of a symbol
		leverage = positions[0].Leverage.Float64()
		marginType = e.positionMarginType(asset.USDTMarginedFutures, pair, positions[0].MarginType)
	}
	const limit = 1000 // the most Binance returns a request
	history, err := futuresOrdersInWindow(start, end, limit, func(windowStart, windowEnd time.Time) ([]USDTMarginedFuturesAllOrdersResponse, error) {
		return e.USDTMarginedFuturesAllAccountOrders(ctx, &USDTMarginedFuturesAllOrdersRequest{Symbol: pair, StartTime: windowStart, EndTime: windowEnd, Limit: limit})
	})
	if err != nil {
		return nil, err
	}
	orders := make([]order.Detail, 0, len(history))
	for i := range history {
		o := &history[i]
		orders = e.appendListedOrder(orders, asset.USDTMarginedFutures, strconv.FormatUint(o.OrderID, 10), pair, o.Symbol, func(p currency.Pair) (order.Detail, error) {
			d, convertErr := e.usdtMarginedFuturesOrderDetail(&o.USDTMarginedFuturesOrderResponse, p)
			d.Amount = d.ExecutedAmount
			d.Leverage = leverage
			d.MarginType = marginType
			return d, convertErr
		})
	}
	return orders, nil
}

// coinMarginedFuturesPositionOrders returns a COIN-M pair's orders from start to end, with its position's leverage and
// margin type
func (e *Exchange) coinMarginedFuturesPositionOrders(ctx context.Context, pair currency.Pair, start, end time.Time) ([]order.Detail, error) {
	symbol, err := e.FormatSymbol(pair, asset.CoinMarginedFutures)
	if err != nil {
		return nil, err
	}
	// The contract pair, such as BTCUSD, is what the position information takes, which is the GCT pair's base
	positions, err := e.CoinMarginedFuturesPositionsInfo(ctx, currency.EMPTYCODE, pair.Base)
	if err != nil {
		return nil, err
	}
	var leverage float64
	var marginType margin.Type
	for i := range positions {
		if positions[i].Symbol != symbol {
			continue
		}
		leverage = positions[i].Leverage.Float64()
		marginType = e.positionMarginType(asset.CoinMarginedFutures, pair, positions[i].MarginType)
		break
	}
	const limit = 100 // the most Binance returns a request
	history, err := futuresOrdersInWindow(start, end, limit, func(windowStart, windowEnd time.Time) ([]CoinMarginedFuturesAllOrdersResponse, error) {
		return e.GetAllCoinMarginedFuturesOrders(ctx, &CoinMarginedFuturesAllOrdersRequest{Symbol: pair, StartTime: windowStart, EndTime: windowEnd, Limit: limit})
	})
	if err != nil {
		return nil, err
	}
	orders := make([]order.Detail, 0, len(history))
	for i := range history {
		o := &history[i]
		orders = e.appendListedOrder(orders, asset.CoinMarginedFutures, strconv.FormatUint(o.OrderID, 10), pair, o.Symbol, func(p currency.Pair) (order.Detail, error) {
			d, convertErr := e.coinMarginedFuturesOrderDetail(&o.CoinMarginedFuturesOrderDetailResponse, p)
			d.Amount = d.ExecutedAmount
			d.Leverage = leverage
			d.MarginType = marginType
			return d, convertErr
		})
	}
	return orders, nil
}

// SetLeverage sets a USDⓈ-M or COIN-M symbol's initial leverage, or the cross margin account's maximum leverage (3, 5
// or 10), which Binance takes as a whole number; isolated margin leverage follows Binance's fixed tiers
func (e *Exchange) SetLeverage(ctx context.Context, item asset.Item, pair currency.Pair, marginType margin.Type, amount float64, _ order.Side) error {
	switch item {
	case asset.USDTMarginedFutures, asset.CoinMarginedFutures:
	case asset.Margin:
		if marginType != margin.Multi && marginType != margin.Unset {
			return fmt.Errorf("%w: %s leverage on %s", asset.ErrNotSupported, marginType, item)
		}
	default:
		return fmt.Errorf("%w %v", asset.ErrNotSupported, item)
	}
	if amount < 1 || amount != math.Trunc(amount) {
		return fmt.Errorf("%w: %v", errInvalidLeverage, amount)
	}
	var err error
	switch item {
	case asset.USDTMarginedFutures:
		_, err = e.USDTMarginedFuturesChangeInitialLeverageRequest(ctx, pair, uint64(amount))
	case asset.CoinMarginedFutures:
		_, err = e.CoinMarginedFuturesChangeInitialLeverage(ctx, pair, uint64(amount))
	default:
		_, err = e.AdjustCrossMarginMaxLeverage(ctx, uint64(amount))
	}
	return err
}

// GetLeverage returns a USDⓈ-M or COIN-M symbol's initial leverage. Binance has no endpoint returning the cross margin
// maximum leverage SetLeverage sets
func (e *Exchange) GetLeverage(ctx context.Context, item asset.Item, pair currency.Pair, _ margin.Type, _ order.Side) (float64, error) {
	if pair.IsEmpty() {
		return 0, currency.ErrCurrencyPairEmpty
	}
	switch item {
	case asset.USDTMarginedFutures:
		positions, err := e.USDTMarginedFuturesPositionsInfoV2(ctx, pair)
		if err != nil {
			return 0, err
		}
		if len(positions) == 0 {
			return 0, fmt.Errorf("%w %v %v", futures.ErrPositionNotFound, item, pair)
		}
		// Binance applies one leverage to every position of a symbol
		return positions[0].Leverage.Float64(), nil
	case asset.CoinMarginedFutures:
		symbol, err := e.FormatSymbol(pair, item)
		if err != nil {
			return 0, err
		}
		// The contract pair, such as BTCUSD, is what the position information takes, which is the GCT pair's base;
		// it returns the positions of each of the pair's contracts
		positions, err := e.CoinMarginedFuturesPositionsInfo(ctx, currency.EMPTYCODE, pair.Base)
		if err != nil {
			return 0, err
		}
		for i := range positions {
			if positions[i].Symbol == symbol {
				return positions[i].Leverage.Float64(), nil
			}
		}
		return 0, fmt.Errorf("%w %v %v", futures.ErrPositionNotFound, item, pair)
	default:
		return 0, fmt.Errorf("%w %v", asset.ErrNotSupported, item)
	}
}

// GetFuturesContractDetails returns details about futures contracts
func (e *Exchange) GetFuturesContractDetails(ctx context.Context, item asset.Item) ([]futures.Contract, error) {
	if !item.IsFutures() {
		return nil, futures.ErrNotFuturesAsset
	}
	if item != asset.USDTMarginedFutures && item != asset.CoinMarginedFutures {
		return nil, fmt.Errorf("%w %q", asset.ErrNotSupported, item)
	}
	format, err := e.GetPairFormat(item, false)
	if err != nil {
		return nil, err
	}
	var resp []futures.Contract
	if item == asset.USDTMarginedFutures {
		info, err := e.USDTMarginedFuturesGetFundingRateInfo(ctx)
		if err != nil {
			return nil, err
		}
		fundingRateLimits := make(map[string]*FundingRateInfoResponse, len(info))
		for i := range info {
			fundingRateLimits[info[i].Symbol] = &info[i]
		}
		ei, err := e.USDTMarginedFuturesExchangeInfo(ctx)
		if err != nil {
			return nil, err
		}
		resp = make([]futures.Contract, 0, len(ei.Symbols))
		for i := range ei.Symbols {
			s := &ei.Symbols[i]
			c := futures.Contract{
				Exchange:           e.Name,
				Name:               usdtMarginedFuturesSymbolPair(s.Symbol, s.BaseAsset, s.QuoteAsset).Format(format),
				Underlying:         currency.NewPair(s.BaseAsset, s.QuoteAsset),
				Asset:              item,
				StartDate:          s.OnboardDate.Time(),
				EndDate:            contractEndDate(string(s.ContractType), s.DeliveryDate),
				IsActive:           s.Status == symbolStatusTrading,
				Status:             s.Status,
				Type:               e.futuresContractType(string(s.ContractType), s.Symbol),
				SettlementType:     futures.Linear,
				SettlementCurrency: s.MarginAsset,
				MarginCurrency:     s.MarginAsset,
			}
			if l, ok := fundingRateLimits[s.Symbol]; ok {
				c.FundingRateFloor = l.AdjustedFundingRateFloor.Decimal()
				c.FundingRateCeiling = l.AdjustedFundingRateCap.Decimal()
			}
			resp = append(resp, c)
		}
		return resp, nil
	}
	info, err := e.GetCoinMarginedFuturesFundingRateInfo(ctx)
	if err != nil {
		return nil, err
	}
	fundingRateLimits := make(map[string]*CoinMarginedFuturesFundingRateInfoResponse, len(info))
	for i := range info {
		fundingRateLimits[info[i].Symbol] = &info[i]
	}
	ei, err := e.CoinMarginedFuturesExchangeInfo(ctx)
	if err != nil {
		return nil, err
	}
	resp = make([]futures.Contract, 0, len(ei.Symbols))
	for i := range ei.Symbols {
		s := &ei.Symbols[i]
		name, err := currency.NewPairDelimiter(s.Symbol, currency.UnderscoreDelimiter)
		if err != nil {
			log.Warnf(log.ExchangeSys, "%s skipping %s contract: %s", e.Name, item, err)
			continue
		}
		// A contract is worth its contract size in the quote currency, which the multiplier holds
		c := futures.Contract{
			Exchange:           e.Name,
			Name:               name.Format(format),
			Underlying:         currency.NewPair(s.BaseAsset, s.QuoteAsset),
			Asset:              item,
			StartDate:          s.OnboardDate.Time(),
			EndDate:            contractEndDate(string(s.ContractType), s.DeliveryDate),
			IsActive:           s.ContractStatus == symbolStatusTrading,
			Status:             s.ContractStatus,
			Type:               e.futuresContractType(string(s.ContractType), s.Symbol),
			SettlementType:     futures.Inverse,
			SettlementCurrency: s.MarginAsset,
			MarginCurrency:     s.MarginAsset,
			Multiplier:         float64(s.ContractSize),
		}
		if l, ok := fundingRateLimits[s.Symbol]; ok {
			c.FundingRateFloor = l.AdjustedFundingRateFloor.Decimal()
			c.FundingRateCeiling = l.AdjustedFundingRateCap.Decimal()
		}
		resp = append(resp, c)
	}
	return resp, nil
}

// futuresContractType converts a USDⓈ-M or COIN-M contract type; an undocumented one is logged and reported as unknown
func (e *Exchange) futuresContractType(contractType, symbol string) futures.ContractType {
	switch contractType {
	case "PERPETUAL", "TRADIFI_PERPETUAL", "PERPETUAL_DELIVERING":
		return futures.Perpetual
	case "CURRENT_MONTH", "NEXT_MONTH":
		return futures.Monthly
	case "CURRENT_QUARTER", "NEXT_QUARTER", "CURRENT_QUARTER_DELIVERING", "NEXT_QUARTER_DELIVERING":
		return futures.Quarterly
	default:
		log.Warnf(log.ExchangeSys, "%s contract %s has unknown contract type %q", e.Name, symbol, contractType)
		return futures.Unknown
	}
}

// contractEndDate returns the delivery date of a contract that has one. Perpetuals that are not being delivered carry
// a placeholder date in 2100
func contractEndDate(contractType string, deliveryDate types.Time) time.Time {
	if contractType == "PERPETUAL" || contractType == "TRADIFI_PERPETUAL" {
		return time.Time{}
	}
	return deliveryDate.Time()
}

// GetOpenInterest returns the open interest rate for a given asset pair
func (e *Exchange) GetOpenInterest(ctx context.Context, k ...key.PairAsset) ([]futures.OpenInterest, error) {
	if len(k) == 0 {
		return nil, fmt.Errorf("%w: open interest is only available by pair", common.ErrFunctionNotSupported)
	}
	for i := range k {
		if k[i].Asset != asset.USDTMarginedFutures && k[i].Asset != asset.CoinMarginedFutures {
			// Checked before any request, so no request is made for a list that cannot be answered in full
			return nil, fmt.Errorf("%w %v %v", asset.ErrNotSupported, k[i].Asset, k[i].Pair())
		}
	}
	resp := make([]futures.OpenInterest, len(k))
	for i := range k {
		pair := k[i].Pair()
		var openInterest float64
		if k[i].Asset == asset.USDTMarginedFutures {
			oi, err := e.USDTMarginedFuturesOpenInterest(ctx, pair)
			if err != nil {
				return nil, err
			}
			openInterest = oi.OpenInterest.Float64()
		} else {
			// COIN-M open interest counts contracts
			oi, err := e.CoinMarginedFuturesOpenInterest(ctx, pair)
			if err != nil {
				return nil, err
			}
			openInterest = oi.OpenInterest.Float64()
		}
		resp[i] = futures.OpenInterest{
			Key:          key.NewExchangeAssetPair(e.Name, k[i].Asset, pair),
			OpenInterest: openInterest,
		}
	}
	return resp, nil
}

// GetCurrencyTradeURL returns the URL to the exchange's trade page for the given asset and currency pair
func (e *Exchange) GetCurrencyTradeURL(ctx context.Context, a asset.Item, cp currency.Pair) (string, error) {
	if cp.IsEmpty() {
		return "", currency.ErrCurrencyPairEmpty
	}
	switch a {
	case asset.Spot, asset.Margin, asset.USDTMarginedFutures, asset.CoinMarginedFutures, asset.Options:
	default:
		return "", fmt.Errorf("%w %q", asset.ErrNotSupported, a)
	}
	symbol, err := e.FormatSymbol(cp, a)
	if err != nil {
		return "", err
	}
	switch a {
	case asset.Spot:
		return tradeBaseURL + "trade/" + symbol + "?type=spot", nil
	case asset.Margin:
		return tradeBaseURL + "trade/" + symbol + "?type=cross", nil
	case asset.USDTMarginedFutures:
		if !isDeliveryDate(cp.Quote) {
			return tradeBaseURL + "futures/" + symbol, nil
		}
		// Delivery contracts trade on pages named after the contract pair and quarter
		info, err := e.USDTMarginedFuturesExchangeInfo(ctx)
		if err != nil {
			return "", err
		}
		for i := range info.Symbols {
			if info.Symbols[i].Symbol == symbol {
				return tradeBaseURL + "futures/" + info.Symbols[i].Pair + deliveryTradePageSuffix(string(info.Symbols[i].ContractType)), nil
			}
		}
	case asset.CoinMarginedFutures:
		if cp.Quote.Equal(currency.PERP) {
			return tradeBaseURL + "delivery/" + cp.Base.Upper().String(), nil
		}
		info, err := e.CoinMarginedFuturesExchangeInfo(ctx)
		if err != nil {
			return "", err
		}
		for i := range info.Symbols {
			if info.Symbols[i].Symbol == symbol {
				return tradeBaseURL + "delivery/" + info.Symbols[i].Pair + deliveryTradePageSuffix(string(info.Symbols[i].ContractType)), nil
			}
		}
	case asset.Options:
		info, err := e.GetOptionsExchangeInformation(ctx)
		if err != nil {
			return "", err
		}
		for i := range info.OptionSymbols {
			if info.OptionSymbols[i].Symbol == symbol {
				return tradeBaseURL + "eoptions/" + info.OptionSymbols[i].Underlying + "/" + symbol, nil
			}
		}
	}
	return "", fmt.Errorf("%w: %s %s", currency.ErrPairNotFound, a, symbol)
}

// deliveryTradePageSuffix returns the suffix of the trade page of a delivery contract's type
func deliveryTradePageSuffix(contractType string) string {
	switch contractType {
	case "CURRENT_QUARTER":
		return "_QUARTER"
	case "NEXT_QUARTER":
		return "_BI-QUARTER"
	default:
		return ""
	}
}
