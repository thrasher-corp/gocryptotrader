package gate

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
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
	"github.com/thrasher-corp/gocryptotrader/exchanges/trade"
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

// GenerateOptionsDefaultSubscriptions generates the public options subscriptions.
// TODO: Update to use the new subscription template system
func (e *Exchange) GenerateOptionsDefaultSubscriptions(_ context.Context) (subscription.List, error) {
	return e.generateOptionsSubscriptions(defaultOptionsSubscriptions, 0)
}

// optionsAccountFilter distinguishes the private options socket from the public asset socket.
type optionsAccountFilter struct{}

// generateOptionsAccountSubscriptions obtains the account ID only for the private options setup.
// Account failures defer this setup without preventing public subscriptions from connecting.
func (e *Exchange) generateOptionsAccountSubscriptions(ctx context.Context) (subscription.List, error) {
	if !e.Websocket.CanGenerateAuthenticatedSubscriptions() {
		return nil, nil
	}
	pairs, err := e.GetEnabledPairs(asset.Options)
	if errors.Is(err, asset.ErrNotEnabled) || (err == nil && len(pairs) == 0) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	account, err := e.GetOptionAccount(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w: %w", websocket.ErrSubscriptionDeferred, err)
	}
	if account == nil || account.UserID == 0 {
		return nil, fmt.Errorf("%w: %w", websocket.ErrSubscriptionDeferred, errUserIDRequired)
	}
	return e.generateOptionsSubscriptions([]string{optionsUserTradesChannel, optionsBalancesChannel}, account.UserID)
}

// generateOptionsSubscriptions builds the subscriptions for a public or private options setup.
func (e *Exchange) generateOptionsSubscriptions(channelsToSubscribe []string, userID uint64) (subscription.List, error) {
	pairs, err := e.GetEnabledPairs(asset.Options)
	if errors.Is(err, asset.ErrNotEnabled) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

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
				Channel:       channelsToSubscribe[i],
				Authenticated: userID != 0,
				Pairs:         currency.Pairs{fPair.Upper()},
				Params:        params,
				Asset:         asset.Options,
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

	if push.Event == subscribeEvent || push.Event == unsubscribeEvent {
		return conn.RequireMatchWithData(push.ID, respRaw)
	}

	switch push.Channel {
	case optionsContractTickersChannel:
		return e.processOptionsContractTickers(ctx, push.Result)
	case optionsUnderlyingTickersChannel:
		var data WebsocketOptionUnderlyingTicker
		return e.processResponse(ctx, push.Result, &data)
	case optionsTradesChannel,
		optionsUnderlyingTradesChannel:
		return e.processOptionsTradesPushData(respRaw)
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
		return e.processOptionsCandlestickPushData(ctx, respRaw)
	case optionsOrderbookChannel:
		return e.processOptionsOrderbookSnapshotPushData(ctx, push.Event, push.Result, push.Time)
	case optionsOrderbookTickerChannel:
		var data WebsocketOptionsOrderbookTicker
		return e.processResponse(ctx, push.Result, &data)
	case optionsOrderbookUpdateChannel:
		return e.processOptionsOrderbookUpdate(ctx, push.Result, asset.Options, push.Time)
	case optionsOrdersChannel:
		return e.processOptionsOrderPushData(ctx, respRaw)
	case optionsUserTradesChannel:
		return e.processOptionsUserTradesPushData(respRaw)
	case optionsLiquidatesChannel:
		var data websocketResponse[[]*WebsocketOptionsLiquidates]
		return e.processResponse(ctx, respRaw, &data)
	case optionsUserSettlementChannel:
		var data websocketResponse[[]*WebsocketOptionsUserSettlement]
		return e.processResponse(ctx, respRaw, &data)
	case optionsPositionCloseChannel:
		var data websocketResponse[[]*WebsocketPositionClose]
		return e.processResponse(ctx, respRaw, &data)
	case optionsBalancesChannel:
		return e.processBalancePushData(ctx, push.Result, asset.Options)
	case optionsPositionsChannel:
		var data websocketResponse[[]*WebsocketOptionsPosition]
		return e.processResponse(ctx, respRaw, &data)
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

func (e *Exchange) processOptionsTradesPushData(data []byte) error {
	saveTradeData := e.IsSaveTradeDataEnabled()
	if !saveTradeData &&
		!e.IsTradeFeedEnabled() {
		return nil
	}
	var resp WebsocketPush[[]WebsocketOptionsTrades]
	if err := json.Unmarshal(data, &resp); err != nil {
		return err
	}
	trades := make([]trade.Data, len(resp.Result))
	for x := range resp.Result {
		side, amount := tradeSideAndAmount(resp.Result[x].Size.Float64())
		trades[x] = trade.Data{
			Timestamp:    resp.Result[x].CreateTime.Time(),
			CurrencyPair: resp.Result[x].Contract,
			AssetType:    asset.Options,
			Exchange:     e.Name,
			Price:        resp.Result[x].Price.Float64(),
			Amount:       amount,
			Side:         side,
			TID:          strconv.FormatUint(resp.Result[x].ID, 10),
		}
	}
	return e.Websocket.Trade.Update(saveTradeData, trades...)
}

func (e *Exchange) processResponse(ctx context.Context, incoming []byte, data any) error {
	if err := json.Unmarshal(incoming, data); err != nil {
		return err
	}
	return e.Websocket.DataHandler.Send(ctx, data)
}

func (e *Exchange) processOptionsCandlestickPushData(ctx context.Context, data []byte) error {
	var resp WebsocketPush[[]WebsocketOptionsContractCandlestick]
	if err := json.Unmarshal(data, &resp); err != nil {
		return err
	}
	klineDatas := make([]kline.Item, len(resp.Result))
	for x := range resp.Result {
		icp := strings.Split(resp.Result[x].NameOfSubscription, currency.UnderscoreDelimiter)
		if len(icp) < 3 {
			return errors.New("malformed options candlestick websocket push data")
		}
		interval, err := e.GetIntervalFromString(icp[0])
		if err != nil {
			return err
		}
		currencyPair, err := currency.NewPairFromString(strings.Join(icp[1:], currency.UnderscoreDelimiter))
		if err != nil {
			return err
		}
		klineDatas[x] = kline.Item{
			Pair:     currencyPair,
			Asset:    asset.Options,
			Exchange: e.Name,
			Interval: interval,
			Candles: []kline.Candle{{
				Time:   resp.Result[x].Timestamp.Time(),
				Open:   resp.Result[x].OpenPrice.Float64(),
				Close:  resp.Result[x].ClosePrice.Float64(),
				High:   resp.Result[x].HighestPrice.Float64(),
				Low:    resp.Result[x].LowestPrice.Float64(),
				Volume: resp.Result[x].Amount.Float64(),
			}},
		}
	}
	return e.Websocket.DataHandler.Send(ctx, klineDatas)
}

func (e *Exchange) processOptionsOrderbookUpdate(ctx context.Context, incoming []byte, a asset.Item, pushTime time.Time) error {
	var data WebsocketFuturesAndOptionsOrderbookUpdate
	if err := json.Unmarshal(incoming, &data); err != nil {
		return err
	}
	asks := make([]orderbook.Level, len(data.Asks))
	for x := range data.Asks {
		asks[x].Price = data.Asks[x].Price.Float64()
		asks[x].Amount = data.Asks[x].Size.Float64()
	}
	bids := make([]orderbook.Level, len(data.Bids))
	for x := range data.Bids {
		bids[x].Price = data.Bids[x].Price.Float64()
		bids[x].Amount = data.Bids[x].Size.Float64()
	}
	return e.wsOBUpdateMgr.ProcessOrderbookUpdate(ctx, data.FirstUpdatedID, &orderbook.Update{
		Asset:      a,
		UpdateID:   data.LastUpdatedID,
		UpdateTime: data.Timestamp.Time(),
		LastPushed: pushTime,
		Pair:       data.ContractName,
		Asks:       asks,
		Bids:       bids,
		AllowEmpty: true,
	})
}

func (e *Exchange) processOptionsOrderbookSnapshotPushData(ctx context.Context, event string, incoming []byte, lastPushed time.Time) error {
	if event == "all" {
		var data WebsocketOptionsOrderbookSnapshot
		if err := json.Unmarshal(incoming, &data); err != nil {
			return err
		}
		base := orderbook.Book{
			Asset:             asset.Options,
			Exchange:          e.Name,
			Pair:              data.Contract,
			LastUpdated:       data.Timestamp.Time(),
			LastPushed:        lastPushed,
			ValidateOrderbook: e.ValidateOrderbook,
			Asks:              make([]orderbook.Level, len(data.Asks)),
			Bids:              make([]orderbook.Level, len(data.Bids)),
		}
		for x := range data.Asks {
			base.Asks[x].Amount = data.Asks[x].Size.Float64()
			base.Asks[x].Price = data.Asks[x].Price.Float64()
		}
		for x := range data.Bids {
			base.Bids[x].Amount = data.Bids[x].Size.Float64()
			base.Bids[x].Price = data.Bids[x].Price.Float64()
		}
		return e.Websocket.Orderbook.LoadSnapshot(ctx, &base)
	}
	var data []*WebsocketFuturesOrderbookUpdateEvent
	if err := json.Unmarshal(incoming, &data); err != nil {
		return err
	}
	dataMap := map[string][2][]orderbook.Level{}
	for x := range data {
		ab := dataMap[data[x].CurrencyPair]
		if data[x].Amount > 0 {
			ab[1] = append(ab[1], orderbook.Level{
				Price: data[x].Price.Float64(), Amount: data[x].Amount.Float64(),
			})
		} else {
			ab[0] = append(ab[0], orderbook.Level{
				Price: data[x].Price.Float64(), Amount: -data[x].Amount.Float64(),
			})
		}
		dataMap[data[x].CurrencyPair] = ab
	}
	if len(dataMap) == 0 {
		return errors.New("missing orderbook ask and bid data")
	}
	for key, ab := range dataMap {
		currencyPair, err := currency.NewPairFromString(key)
		if err != nil {
			return err
		}
		if err := e.Websocket.Orderbook.LoadSnapshot(ctx, &orderbook.Book{
			Asks:              ab[0],
			Bids:              ab[1],
			Asset:             asset.Options,
			Exchange:          e.Name,
			Pair:              currencyPair,
			LastUpdated:       lastPushed,
			LastPushed:        lastPushed,
			ValidateOrderbook: e.ValidateOrderbook,
		}); err != nil {
			return err
		}
	}
	return nil
}

func (e *Exchange) processOptionsOrderPushData(ctx context.Context, data []byte) error {
	var resp WebsocketPush[[]WebsocketOptionsOrder]
	if err := json.Unmarshal(data, &resp); err != nil {
		return err
	}
	orderDetails := make([]order.Detail, len(resp.Result))
	for x := range resp.Result {
		// A finished order says how it finished in finish_as
		status := order.Cancelled
		var err error
		switch {
		case resp.Result[x].Status != statusFinished:
			status, err = order.StringToOrderStatus(resp.Result[x].Status)
		case resp.Result[x].FinishAs != "":
			status, err = orderStatusFromFinishAs(resp.Result[x].FinishAs)
		}
		if err != nil {
			return err
		}
		tif := order.GoodTillCancel // Gate documents tif as optional and defaults it to gtc.
		if resp.Result[x].TimeInForce != "" {
			if tif, err = timeInForceFromString(resp.Result[x].TimeInForce); err != nil {
				return err
			}
		}
		side, amount, remaining := getSideAndAmountFromSize(resp.Result[x].Size.Float64(), resp.Result[x].RemainingAmount.Float64())
		// The remaining amount is left out, as the order store ignores a zero and a filled order would keep the
		// remainder of its last partial fill
		orderDetails[x] = order.Detail{
			Amount:               amount,
			Exchange:             e.Name,
			OrderID:              strconv.FormatUint(resp.Result[x].ID, 10),
			ClientOrderID:        getClientOrderIDFromText(resp.Result[x].Text),
			Side:                 side,
			Type:                 getTypeFromTimeInForce(resp.Result[x].TimeInForce, resp.Result[x].Price.Float64()),
			TimeInForce:          tif,
			ReduceOnly:           resp.Result[x].IsReduceOnly,
			Status:               status,
			Pair:                 resp.Result[x].Contract,
			Date:                 resp.Result[x].CreateTime.Time(),
			LastUpdated:          resp.Result[x].MessageTime.Time(),
			ExecutedAmount:       amount - remaining,
			Price:                resp.Result[x].Price.Float64(),
			AverageExecutedPrice: resp.Result[x].FillPrice.Float64(),
			AssetType:            asset.Options,
			AccountID:            resp.Result[x].User,
		}
	}
	return e.Websocket.DataHandler.Send(ctx, orderDetails)
}

func (e *Exchange) processOptionsUserTradesPushData(data []byte) error {
	if !e.IsFillsFeedEnabled() {
		return nil
	}
	var resp WebsocketPush[[]WebsocketOptionsUserTrade]
	if err := json.Unmarshal(data, &resp); err != nil {
		return err
	}
	fills := make([]fill.Data, len(resp.Result))
	for x := range resp.Result {
		side, amount, _ := getSideAndAmountFromSize(resp.Result[x].Size.Float64(), 0)
		fills[x] = fill.Data{
			Timestamp:    resp.Result[x].CreateTime.Time(),
			Exchange:     e.Name,
			CurrencyPair: resp.Result[x].Contract,
			Side:         side,
			OrderID:      resp.Result[x].OrderID,
			TradeID:      resp.Result[x].ID,
			Price:        resp.Result[x].Price.Float64(),
			Amount:       amount,
			AssetType:    asset.Options,
		}
	}
	return e.Websocket.Fills.Update(fills...)
}
