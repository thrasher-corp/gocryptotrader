package gate

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/fill"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
)

const (
	optionsWebsocketURL        = "wss://op-ws.gateio.live/v4/ws"
	optionsWebsocketTestnetURL = "wss://ws-testnet.gate.com/v4/ws/options"

	// channels
	optionsPingChannel                   = "options.ping"
	optionsContractTickersChannel        = "options.contract_tickers"
	optionsUnderlyingTickersChannel      = "options.ul_tickers"
	optionsTradesChannel                 = "options.trades"
	optionsUnderlyingTradesChannel       = "options.ul_trades"
	optionsUnderlyingPriceChannel        = "options.ul_price"
	optionsMarkPriceChannel              = "options.mark_prices"
	optionsSettlementChannel             = "options.settlements"
	optionsContractsChannel              = "options.contracts"
	optionsContractCandlesticksChannel   = "options.contract_candlesticks"
	optionsUnderlyingCandlesticksChannel = "options.ul_candlesticks"
	optionsOrderbookChannel              = "options.order_book"
	optionsOrderbookTickerChannel        = "options.book_ticker"
	optionsOrderbookUpdateChannel        = "options.order_book_update"
	optionsOrdersChannel                 = "options.orders"
	optionsUserTradesChannel             = "options.usertrades"
	optionsLiquidatesChannel             = "options.liquidates"
	optionsUserSettlementChannel         = "options.user_settlements"
	optionsPositionCloseChannel          = "options.position_closes"
	optionsBalancesChannel               = "options.balances"
	optionsPositionsChannel              = "options.positions"

	optionOrderbookUpdateLimit uint64 = 50
)

var defaultOptionsSubscriptions = []string{
	optionsContractTickersChannel,
	optionsUnderlyingTickersChannel,
	optionsTradesChannel,
	optionsUnderlyingTradesChannel,
	optionsContractCandlesticksChannel,
	optionsUnderlyingCandlesticksChannel,
	optionsOrderbookUpdateChannel,
}

// WebsocketOptionsConnect initiates a websocket connection to options websocket endpoints.
func (e *Exchange) WebsocketOptionsConnect(ctx context.Context, conn websocket.Connection) error {
	if err := e.CurrencyPairs.IsAssetEnabled(asset.Options); err != nil {
		return err
	}
	if err := conn.Dial(ctx, &gws.Dialer{}, nil, nil); err != nil {
		return err
	}
	pingHandler, err := getWSPingHandler(optionsPingChannel)
	if err != nil {
		return err
	}
	conn.SetupPingHandler(websocketRateLimitNotNeededEPL, pingHandler)
	return nil
}

// GenerateOptionsDefaultSubscriptions generates list of channel subscriptions for options asset type.
// TODO: Update to use the new subscription template system
func (e *Exchange) GenerateOptionsDefaultSubscriptions(ctx context.Context) (subscription.List, error) {
	channelsToSubscribe := defaultOptionsSubscriptions
	pairs, err := e.GetEnabledPairs(asset.Options)
	if err != nil {
		if errors.Is(err, asset.ErrNotEnabled) {
			return nil, nil // no enabled pairs, subscriptions require an associated pair.
		}
		return nil, err
	}
	var userID uint64
	if e.Websocket.CanUseAuthenticatedEndpoints() {
		if _, err = e.GetCredentials(ctx); err != nil {
			e.Websocket.SetCanUseAuthenticatedEndpoints(false)
			goto buildSubscriptions
		}
		response, err := e.GetOptionAccount(ctx)
		if err != nil {
			return nil, err
		}
		channelsToSubscribe = append(
			channelsToSubscribe,
			optionsUserTradesChannel,
			optionsBalancesChannel,
		)
		userID = response.UserID
	}

buildSubscriptions:

	var subscriptions subscription.List
	for i := range channelsToSubscribe {
		for j := range pairs {
			params := make(map[string]any)
			switch channelsToSubscribe[i] {
			case optionsOrderbookChannel:
				params["accuracy"] = "0"
				params["level"] = "20"
			case optionsContractCandlesticksChannel, optionsUnderlyingCandlesticksChannel:
				params["interval"] = kline.FiveMin
			case optionsOrderbookUpdateChannel:
				params["interval"] = kline.HundredMilliseconds
				params["level"] = strconv.FormatUint(optionOrderbookUpdateLimit, 10)
			case optionsOrdersChannel,
				optionsUserTradesChannel,
				optionsLiquidatesChannel,
				optionsUserSettlementChannel,
				optionsPositionCloseChannel,
				optionsBalancesChannel,
				optionsPositionsChannel:
				if userID == 0 {
					continue
				}
				params["user_id"] = userID
			}
			fPair, err := e.FormatExchangeCurrency(pairs[j], asset.Options)
			if err != nil {
				return nil, err
			}
			subscriptions = append(subscriptions, &subscription.Subscription{
				Channel: channelsToSubscribe[i],
				Pairs:   currency.Pairs{fPair.Upper()},
				Params:  params,
				Asset:   asset.Options,
			})
		}
	}
	return subscriptions, nil
}

func (e *Exchange) generateOptionsPayload(ctx context.Context, event string, channelsToSubscribe subscription.List) ([]*WebsocketChannelRequest, error) {
	if len(channelsToSubscribe) == 0 {
		return nil, errNoChannelsSupplied
	}
	var err error
	var intervalString string
	payloads := make([]*WebsocketChannelRequest, len(channelsToSubscribe))
	for i := range channelsToSubscribe {
		if len(channelsToSubscribe[i].Pairs) != 1 {
			return nil, subscription.ErrNotSinglePair
		}
		var auth *WebsocketAuthInput
		timestamp := time.Now()
		var params []string
		switch channelsToSubscribe[i].Channel {
		case optionsUnderlyingTickersChannel,
			optionsUnderlyingTradesChannel,
			optionsUnderlyingPriceChannel,
			optionsUnderlyingCandlesticksChannel:
			var uly currency.Pair
			uly, err = e.GetUnderlyingFromCurrencyPair(channelsToSubscribe[i].Pairs[0])
			if err != nil {
				return nil, err
			}
			params = append(params, uly.String())
		case optionsBalancesChannel:
			// options.balance channel does not require underlying or contract
		default:
			channelsToSubscribe[i].Pairs[0].Delimiter = currency.UnderscoreDelimiter
			params = append(params, channelsToSubscribe[i].Pairs[0].String())
		}
		switch channelsToSubscribe[i].Channel {
		case optionsOrderbookChannel:
			accuracy, ok := channelsToSubscribe[i].Params["accuracy"].(string)
			if !ok {
				return nil, fmt.Errorf("%w, invalid options orderbook accuracy", orderbook.ErrOrderbookInvalid)
			}
			level, ok := channelsToSubscribe[i].Params["level"].(string)
			if !ok {
				return nil, fmt.Errorf("%w, invalid options orderbook level", orderbook.ErrOrderbookInvalid)
			}
			params = append(
				params,
				level,
				accuracy,
			)
		case optionsUserTradesChannel,
			optionsBalancesChannel,
			optionsOrdersChannel,
			optionsLiquidatesChannel,
			optionsUserSettlementChannel,
			optionsPositionCloseChannel,
			optionsPositionsChannel:
			userID, ok := channelsToSubscribe[i].Params["user_id"].(uint64)
			if !ok {
				return nil, fmt.Errorf("%w for channel %s", errUserIDRequired, channelsToSubscribe[i].Channel)
			}
			params = append([]string{strconv.FormatUint(userID, 10)}, params...)
			var creds *accounts.Credentials
			creds, err = e.GetCredentials(ctx)
			if err != nil {
				return nil, err
			}
			var sigTemp string
			sigTemp, err = e.generateWebsocketSignature(creds.Secret, event, channelsToSubscribe[i].Channel, unixSeconds(timestamp))
			if err != nil {
				return nil, err
			}
			auth = &WebsocketAuthInput{
				Method: "api_key",
				Key:    creds.Key,
				Sign:   sigTemp,
			}
		case optionsOrderbookUpdateChannel:
			interval, ok := channelsToSubscribe[i].Params["interval"].(kline.Interval)
			if !ok {
				return nil, fmt.Errorf("%w, missing options orderbook interval", orderbook.ErrOrderbookInvalid)
			}
			intervalString, err = getIntervalString(interval)
			if err != nil {
				return nil, err
			}
			params = append(params,
				intervalString)
			if value, ok := channelsToSubscribe[i].Params["level"].(int); ok {
				params = append(params, strconv.Itoa(value))
			}
		case optionsContractCandlesticksChannel,
			optionsUnderlyingCandlesticksChannel:
			interval, ok := channelsToSubscribe[i].Params["interval"].(kline.Interval)
			if !ok {
				return nil, errors.New("missing options underlying candlesticks interval")
			}
			intervalString, err = getIntervalString(interval)
			if err != nil {
				return nil, err
			}
			params = append(
				[]string{intervalString},
				params...,
			)
		}
		payloads[i] = &WebsocketChannelRequest{
			ID:      e.MessageSequence(),
			Event:   event,
			Channel: channelsToSubscribe[i].Channel,
			Payload: params,
			Auth:    auth,
			Time:    unixSeconds(timestamp),
		}
	}
	return payloads, nil
}

// OptionsSubscribe sends a websocket message to stop receiving data for asset type options
func (e *Exchange) OptionsSubscribe(ctx context.Context, conn websocket.Connection, channelsToUnsubscribe subscription.List) error {
	return e.handleSubscription(ctx, conn, subscribeEvent, channelsToUnsubscribe, e.generateOptionsPayload)
}

// OptionsUnsubscribe sends a websocket message to stop receiving data for asset type options
func (e *Exchange) OptionsUnsubscribe(ctx context.Context, conn websocket.Connection, channelsToUnsubscribe subscription.List) error {
	return e.handleSubscription(ctx, conn, unsubscribeEvent, channelsToUnsubscribe, e.generateOptionsPayload)
}

// WebsocketHandleOptionsData handles options websocket data
func (e *Exchange) WebsocketHandleOptionsData(ctx context.Context, conn websocket.Connection, respRaw []byte) error {
	push, err := parseWSHeader(respRaw)
	if err != nil {
		return err
	}

	if string(push.Event) == subscribeEvent || string(push.Event) == unsubscribeEvent {
		return conn.RequireMatchWithData(push.ID, respRaw)
	}

	switch string(push.Channel) {
	case optionsContractTickersChannel:
		return e.processOptionsContractTickers(ctx, push.Result)
	case optionsUnderlyingTickersChannel:
		var data WebsocketOptionUnderlyingTicker
		return e.processResponse(ctx, push.Result, &data)
	case optionsTradesChannel,
		optionsUnderlyingTradesChannel:
		return e.processFuturesTrades(push.Result, asset.Options)
	case optionsUnderlyingPriceChannel:
		var data WebsocketOptionsUnderlyingPrice
		return e.processResponse(ctx, push.Result, &data)
	case optionsMarkPriceChannel:
		var data WebsocketOptionsMarkPrice
		return e.processResponse(ctx, push.Result, &data)
	case optionsSettlementChannel:
		var data WebsocketOptionsSettlement
		return e.processResponse(ctx, push.Result, &data)
	case optionsContractsChannel:
		var data WebsocketOptionsContract
		return e.processResponse(ctx, push.Result, &data)
	case optionsContractCandlesticksChannel,
		optionsUnderlyingCandlesticksChannel:
		return e.processOptionsCandlestickPushData(ctx, push.Result)
	case optionsOrderbookChannel:
		return e.processFuturesOrderbookSnapshot(ctx, string(push.Event), push.Result, asset.Options, push.Time)
	case optionsOrderbookTickerChannel:
		var data WebsocketOptionsOrderbookTicker
		return e.processResponse(ctx, push.Result, &data)
	case optionsOrderbookUpdateChannel:
		return e.processFuturesOrderbookUpdate(ctx, push.Result, asset.Options, push.Time)
	case optionsOrdersChannel:
		return e.processOptionsOrderPushData(ctx, push.Result)
	case optionsUserTradesChannel:
		return e.processOptionsUserTradesPushData(push.Result)
	case optionsLiquidatesChannel:
		var data []*WebsocketOptionsLiquidates
		return e.processResponse(ctx, push.Result, &data)
	case optionsUserSettlementChannel:
		var data []*WebsocketOptionsUserSettlement
		return e.processResponse(ctx, push.Result, &data)
	case optionsPositionCloseChannel:
		var data []*WebsocketPositionClose
		return e.processResponse(ctx, push.Result, &data)
	case optionsBalancesChannel:
		return e.processBalancePushData(ctx, push.Result, asset.Options)
	case optionsPositionsChannel:
		var data []*WebsocketOptionsPosition
		return e.processResponse(ctx, push.Result, &data)
	case "options.pong":
		return nil
	default:
		return e.Websocket.DataHandler.Send(ctx, websocket.UnhandledMessageWarning{
			Message: e.Name + websocket.UnhandledMessage + string(respRaw),
		})
	}
}

func (e *Exchange) processOptionsContractTickers(ctx context.Context, incoming []byte) error {
	var data OptionsTickerResponse
	if err := json.Unmarshal(incoming, &data); err != nil {
		return err
	}
	tick := &ticker.Price{
		Pair:         data.Name,
		Last:         data.LastPrice.Float64(),
		MarkPrice:    data.MarkPrice.Float64(),
		IndexPrice:   data.IndexPrice.Float64(),
		Bid:          data.Bid1Price.Float64(),
		Ask:          data.Ask1Price.Float64(),
		AskSize:      data.Ask1Size.Float64(),
		BidSize:      data.Bid1Size.Float64(),
		ExchangeName: e.Name,
		AssetType:    asset.Options,
	}
	if err := ticker.ProcessTicker(tick); err != nil {
		return err
	}
	return e.Websocket.DataHandler.Send(ctx, tick)
}

func (e *Exchange) processResponse(ctx context.Context, incoming []byte, data any) error {
	if err := json.Unmarshal(incoming, data); err != nil {
		return err
	}
	return e.Websocket.DataHandler.Send(ctx, data)
}

func (e *Exchange) processOptionsCandlestickPushData(ctx context.Context, incoming []byte) error {
	var data []WebsocketOptionsContractCandlestick
	if err := json.Unmarshal(incoming, &data); err != nil {
		return err
	}
	klineDatas := make([]kline.Item, len(data))
	for x := range data {
		interval, currencyPair, err := e.parseCandlestickName(data[x].NameOfSubscription)
		if err != nil {
			return err
		}
		klineDatas[x] = kline.Item{
			Pair:     currencyPair,
			Asset:    asset.Options,
			Exchange: e.Name,
			Interval: interval,
			Candles: []kline.Candle{{
				Time:   data[x].Timestamp.Time(),
				Open:   data[x].OpenPrice.Float64(),
				Close:  data[x].ClosePrice.Float64(),
				High:   data[x].HighestPrice.Float64(),
				Low:    data[x].LowestPrice.Float64(),
				Volume: data[x].Amount.Float64(),
			}},
		}
	}
	return e.Websocket.DataHandler.Send(ctx, klineDatas)
}

func (e *Exchange) processOptionsOrderPushData(ctx context.Context, data []byte) error {
	var resp []WebsocketOptionsOrder
	if err := json.Unmarshal(data, &resp); err != nil {
		return err
	}
	orderDetails := make([]order.Detail, len(resp))
	for x := range resp {
		// A finished order says how it finished in finish_as
		status := order.Cancelled
		var err error
		switch {
		case resp[x].Status != statusFinished:
			status, err = order.StringToOrderStatus(resp[x].Status)
		case resp[x].FinishAs != "":
			status, err = orderStatusFromFinishAs(resp[x].FinishAs)
		}
		if err != nil {
			return err
		}
		tif := order.GoodTillCancel // Gate documents tif as optional and defaults it to gtc.
		if resp[x].TimeInForce != "" {
			if tif, err = timeInForceFromString(resp[x].TimeInForce); err != nil {
				return err
			}
		}
		side, amount, remaining := getSideAndAmountFromSize(resp[x].Size.Float64(), resp[x].RemainingAmount.Float64())
		// The remaining amount is left out, as the order store ignores a zero and a filled order would keep the
		// remainder of its last partial fill
		orderDetails[x] = order.Detail{
			Amount:               amount,
			Exchange:             e.Name,
			OrderID:              strconv.FormatUint(resp[x].ID, 10),
			ClientOrderID:        getClientOrderIDFromText(resp[x].Text),
			Side:                 side,
			Type:                 getTypeFromTimeInForce(resp[x].TimeInForce, resp[x].Price.Float64()),
			TimeInForce:          tif,
			ReduceOnly:           resp[x].IsReduceOnly,
			Status:               status,
			Pair:                 resp[x].Contract,
			Date:                 resp[x].CreateTime.Time(),
			LastUpdated:          resp[x].MessageTime.Time(),
			ExecutedAmount:       amount - remaining,
			Price:                resp[x].Price.Float64(),
			AverageExecutedPrice: resp[x].FillPrice.Float64(),
			AssetType:            asset.Options,
			AccountID:            resp[x].User,
		}
	}
	return e.Websocket.DataHandler.Send(ctx, orderDetails)
}

func (e *Exchange) processOptionsUserTradesPushData(data []byte) error {
	if !e.IsFillsFeedEnabled() {
		return nil
	}
	var resp []WebsocketOptionsUserTrade
	if err := json.Unmarshal(data, &resp); err != nil {
		return err
	}
	fills := make([]fill.Data, len(resp))
	for x := range resp {
		side, amount, _ := getSideAndAmountFromSize(resp[x].Size.Float64(), 0)
		fills[x] = fill.Data{
			Timestamp:    resp[x].CreateTime.Time(),
			Exchange:     e.Name,
			CurrencyPair: resp[x].Contract,
			Side:         side,
			OrderID:      resp[x].OrderID,
			TradeID:      resp[x].ID,
			Price:        resp[x].Price.Float64(),
			Amount:       amount,
			AssetType:    asset.Options,
		}
	}
	return e.Websocket.Fills.Update(fills...)
}
