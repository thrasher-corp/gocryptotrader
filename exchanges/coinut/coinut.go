package coinut

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/thrasher-corp/gocryptotrader/common/crypto"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
)

const (
	coinutAPIURL          = "https://api.coinut.com"
	tradeBaseURL          = "https://coinut.com/spot/"
	coinutAPIVersion      = "1"
	coinutInstruments     = "inst_list"
	coinutTicker          = "inst_tick"
	coinutOrderbook       = "inst_order_book"
	coinutTrades          = "inst_trade"
	coinutBalance         = "user_balance"
	coinutOrder           = "new_order"
	coinutOrders          = "new_orders"
	coinutOrdersOpen      = "user_open_orders"
	coinutOrderCancel     = "cancel_order"
	coinutOrdersCancel    = "cancel_orders"
	coinutTradeHistory    = "trade_history"
	coinutIndexTicker     = "index_tick"
	coinutOptionChain     = "option_chain"
	coinutPositionHistory = "position_history"
	coinutPositionOpen    = "user_open_positions"

	coinutStatusOK       = "OK"
	coinutMaxNonce       = 16777215 // See https://github.com/coinut/api/wiki/Websocket-API#nonce
	coinutMaxCancelBatch = 1000     // See https://github.com/coinut/api/wiki#cancel-orders-in-batch-mode
)

var (
	errLookupInstrumentID   = errors.New("unable to lookup instrument ID")
	errInvalidClientOrderID = errors.New("client order ID must be an unsigned 32-bit number")
	errStatusMissing        = errors.New("reply has no status")
	errStatusNotOK          = errors.New("status is not OK")
	errBatchTooLong         = errors.New("batch too long")
)

// Exchange implements exchange.IBotExchange and contains additional specific api methods for interacting with COINUT
type Exchange struct {
	exchange.Base
	instrumentMap instrumentMap
}

// SeedInstruments seeds the instrument map
func (e *Exchange) SeedInstruments(ctx context.Context) error {
	i, err := e.GetInstruments(ctx)
	if err != nil {
		return err
	}

	for _, y := range i.Instruments {
		if len(y) != 0 {
			e.instrumentMap.Seed(y[0].Base+y[0].Quote, y[0].InstrumentID)
		}
	}
	return nil
}

// GetInstruments returns instruments
func (e *Exchange) GetInstruments(ctx context.Context) (Instruments, error) {
	var result Instruments
	params := make(map[string]any)
	params["sec_type"] = strings.ToUpper(asset.Spot.String())
	return result, e.SendHTTPRequest(ctx, exchange.RestSpot, coinutInstruments, params, false, &result)
}

// GetInstrumentTicker returns a ticker for a specific instrument
func (e *Exchange) GetInstrumentTicker(ctx context.Context, instrumentID int64) (Ticker, error) {
	var result Ticker
	params := make(map[string]any)
	params["inst_id"] = instrumentID
	return result, e.SendHTTPRequest(ctx, exchange.RestSpot, coinutTicker, params, false, &result)
}

// GetInstrumentOrderbook returns the orderbooks for a specific instrument
func (e *Exchange) GetInstrumentOrderbook(ctx context.Context, instrumentID, limit int64) (*Orderbook, error) {
	var result Orderbook
	params := make(map[string]any)
	params["inst_id"] = instrumentID
	if limit > 0 {
		params["top_n"] = limit
	}

	return &result, e.SendHTTPRequest(ctx, exchange.RestSpot, coinutOrderbook, params, false, &result)
}

// GetTrades returns trade information
func (e *Exchange) GetTrades(ctx context.Context, instrumentID int64) (Trades, error) {
	var result Trades
	params := make(map[string]any)
	params["inst_id"] = instrumentID

	return result, e.SendHTTPRequest(ctx, exchange.RestSpot, coinutTrades, params, false, &result)
}

// GetUserBalance returns the full user balance
func (e *Exchange) GetUserBalance(ctx context.Context) (*UserBalance, error) {
	var result *UserBalance
	return result, e.SendHTTPRequest(ctx, exchange.RestSpot, coinutBalance, nil, true, &result)
}

// NewOrder places a new order on the exchange
func (e *Exchange) NewOrder(ctx context.Context, instrumentID int64, quantity, price float64, buy bool, orderID uint32) (*NewOrderResponse, error) {
	params := make(map[string]any)
	params["inst_id"] = instrumentID
	if price != 0 {
		params["price"] = strconv.FormatFloat(price, 'f', -1, 64)
	}
	params["qty"] = strconv.FormatFloat(quantity, 'f', -1, 64)
	params["side"] = order.Buy.String()
	if !buy {
		params["side"] = order.Sell.String()
	}
	params["client_ord_id"] = orderID

	var result *NewOrderResponse
	return result, e.SendHTTPRequest(request.WithRetryNotAllowed(ctx), exchange.RestSpot, coinutOrder, params, true, &result)
}

// NewOrders places multiple orders on the exchange, and returns COINUT's reply to each, with its own status
func (e *Exchange) NewOrders(ctx context.Context, orders []Order) ([]NewOrderResponse, error) {
	var result []NewOrderResponse
	params := make(map[string]any)
	params["orders"] = orders

	return result, e.SendHTTPRequest(request.WithRetryNotAllowed(ctx), exchange.RestSpot, coinutOrders, params, true, &result)
}

// GetOpenOrders returns a list of open order and relevant information
func (e *Exchange) GetOpenOrders(ctx context.Context, instrumentID int64) (GetOpenOrdersResponse, error) {
	var result GetOpenOrdersResponse
	params := make(map[string]any)
	params["inst_id"] = instrumentID
	return result, e.SendHTTPRequest(ctx, exchange.RestSpot, coinutOrdersOpen, params, true, &result)
}

// CancelExistingOrder cancels a specific order and returns if it was actioned
func (e *Exchange) CancelExistingOrder(ctx context.Context, instrumentID, orderID int64) (bool, error) {
	resp, err := e.CancelOrders(ctx, []CancelOrders{{InstrumentID: instrumentID, OrderID: orderID}})
	if err != nil {
		return false, err
	}
	// COINUT accepts the batch whether or not it cancels the order, which has its own result
	var status []string
	for i := range resp.Results {
		if resp.Results[i].OrderID == orderID {
			status = append(status, resp.Results[i].Status)
		}
	}
	if err := checkStatus(status); err != nil {
		return false, fmt.Errorf("%w: %s order ID %d: %w", order.ErrCancelFailed, e.Name, orderID, err)
	}
	return true, nil
}

// CancelOrders cancels multiple orders
func (e *Exchange) CancelOrders(ctx context.Context, orders []CancelOrders) (CancelOrdersResponse, error) {
	var result CancelOrdersResponse
	params := make(map[string]any)
	params["entries"] = orders

	return result, e.SendHTTPRequest(ctx, exchange.RestSpot, coinutOrdersCancel, params, true, &result)
}

// GetTradeHistory returns trade history for a specific instrument.
func (e *Exchange) GetTradeHistory(ctx context.Context, instrumentID int64, start, limit uint64) (TradeHistory, error) {
	var result TradeHistory
	params := make(map[string]any)
	params["inst_id"] = instrumentID
	if start != 0 {
		params["start"] = start
	}
	if limit != 0 {
		params["limit"] = limit
	}

	return result, e.SendHTTPRequest(ctx, exchange.RestSpot, coinutTradeHistory, params, true, &result)
}

// GetIndexTicker returns the index ticker for an asset
func (e *Exchange) GetIndexTicker(ctx context.Context, a string) (IndexTicker, error) {
	var result IndexTicker
	params := make(map[string]any)
	params["asset"] = a
	return result, e.SendHTTPRequest(ctx, exchange.RestSpot, coinutIndexTicker, params, false, &result)
}

// GetDerivativeInstruments returns a list of derivative instruments
func (e *Exchange) GetDerivativeInstruments(ctx context.Context, secType string) (any, error) {
	var result any // TODO: Make this a concrete type
	params := make(map[string]any)
	params["sec_type"] = secType

	return result, e.SendHTTPRequest(ctx, exchange.RestSpot, coinutInstruments, params, false, &result)
}

// GetOptionChain returns option chain
func (e *Exchange) GetOptionChain(ctx context.Context, a, secType string) (OptionChainResponse, error) {
	var result OptionChainResponse
	params := make(map[string]any)
	params["asset"] = a
	params["sec_type"] = secType
	return result, e.SendHTTPRequest(ctx, exchange.RestSpot, coinutOptionChain, params, false, &result)
}

// GetPositionHistory returns position history
func (e *Exchange) GetPositionHistory(ctx context.Context, secType string, start, limit uint64) (PositionHistory, error) {
	var result PositionHistory
	params := make(map[string]any)
	params["sec_type"] = secType
	if start != 0 {
		params["start"] = start
	}
	if limit != 0 {
		params["limit"] = limit
	}

	return result, e.SendHTTPRequest(ctx, exchange.RestSpot, coinutPositionHistory, params, true, &result)
}

// GetOpenPositionsForInstrument returns all your current opened positions
func (e *Exchange) GetOpenPositionsForInstrument(ctx context.Context, instrumentID uint64) ([]OpenPosition, error) {
	type Response struct {
		Positions []OpenPosition `json:"positions"`
	}
	var result Response
	params := make(map[string]any)
	params["inst_id"] = instrumentID

	return result.Positions,
		e.SendHTTPRequest(ctx, exchange.RestSpot, coinutPositionOpen, params, true, &result)
}

// SendHTTPRequest sends either an authenticated or unauthenticated HTTP request
func (e *Exchange) SendHTTPRequest(ctx context.Context, ep exchange.URL, apiRequest string, params map[string]any, authenticated bool, result any) (err error) {
	endpoint, err := e.API.Endpoints.GetURL(ep)
	if err != nil {
		return err
	}

	if params == nil {
		params = make(map[string]any)
	}

	requestType := request.AuthType(request.UnauthenticatedRequest)
	if authenticated {
		requestType = request.AuthenticatedRequest
	}
	var rawMsg json.RawMessage
	err = e.SendPayload(ctx, request.Unset, func() (*request.Item, error) {
		params["nonce"] = getNonce()
		params["request"] = apiRequest

		var payload []byte
		payload, err = json.Marshal(params)
		if err != nil {
			return nil, err
		}

		headers := make(map[string]string)
		if authenticated {
			creds, err := e.GetCredentials(ctx)
			if err != nil {
				return nil, err
			}
			headers["X-USER"] = creds.ClientID
			var hmac []byte
			hmac, err = crypto.GetHMAC(crypto.HashSHA256, payload, []byte(creds.Key))
			if err != nil {
				return nil, err
			}
			headers["X-SIGNATURE"] = hex.EncodeToString(hmac)
		}
		headers["Content-Type"] = "application/json"

		return &request.Item{
			Method:                 http.MethodPost,
			Path:                   endpoint,
			Headers:                headers,
			Body:                   bytes.NewBuffer(payload),
			Result:                 &rawMsg,
			NonceEnabled:           true,
			Verbose:                e.Verbose,
			HTTPDebugging:          e.HTTPDebugging,
			HTTPRecording:          e.HTTPRecording,
			HTTPMockDataSliceLimit: e.HTTPMockDataSliceLimit,
		}, nil
	}, requestType)
	if err != nil {
		return err
	}

	// COINUT answers a batch of orders with a list, in which each order has its own status
	if apiRequest == coinutOrders && bytes.HasPrefix(rawMsg, []byte("[")) {
		return json.Unmarshal(rawMsg, result)
	}

	var genResp GenericResponse
	err = json.Unmarshal(rawMsg, &genResp)
	if err != nil {
		return err
	}

	if err := checkStatus(genResp.Status); err != nil {
		if authenticated {
			return fmt.Errorf("%w %w", request.ErrAuthRequestFailed, err)
		}
		return fmt.Errorf("%s SendHTTPRequest error: %w", e.Name, err)
	}

	return json.Unmarshal(rawMsg, result)
}

// checkStatus returns an error unless the first of a reply's statuses is OK
func checkStatus(status []string) error {
	if len(status) == 0 {
		return errStatusMissing
	}
	if status[0] != coinutStatusOK {
		return fmt.Errorf("%w: %s", errStatusNotOK, strings.Join(status, ", "))
	}
	return nil
}

// GetFee returns an estimate of fee based on type of transaction
func (e *Exchange) GetFee(feeBuilder *exchange.FeeBuilder) (float64, error) {
	var fee float64
	switch feeBuilder.FeeType {
	case exchange.CryptocurrencyTradeFee:
		fee = e.calculateTradingFee(feeBuilder.Pair.Base,
			feeBuilder.Pair.Quote,
			feeBuilder.PurchasePrice,
			feeBuilder.Amount,
			feeBuilder.IsMaker)
	case exchange.InternationalBankWithdrawalFee:
		fee = getInternationalBankWithdrawalFee(feeBuilder.FiatCurrency,
			feeBuilder.Amount)
	case exchange.InternationalBankDepositFee:
		fee = getInternationalBankDepositFee(feeBuilder.FiatCurrency,
			feeBuilder.Amount)
	case exchange.OfflineTradeFee:
		fee = getOfflineTradeFee(feeBuilder.Pair, feeBuilder.PurchasePrice, feeBuilder.Amount)
	}

	if fee < 0 {
		fee = 0
	}

	return fee, nil
}

// getOfflineTradeFee calculates the worst case-scenario trading fee
func getOfflineTradeFee(c currency.Pair, price, amount float64) float64 {
	if c.IsCryptoFiatPair() {
		return 0.0035 * price * amount
	}
	return 0.002 * price * amount
}

func (e *Exchange) calculateTradingFee(base, quote currency.Code, purchasePrice, amount float64, isMaker bool) float64 {
	var fee float64

	switch {
	case isMaker:
		fee = 0
	case currency.NewPair(base, quote).IsCryptoFiatPair():
		fee = 0.002
	default:
		fee = 0.001
	}

	return fee * amount * purchasePrice
}

func getInternationalBankWithdrawalFee(c currency.Code, amount float64) float64 {
	switch c.Upper() {
	case currency.USD:
		return max(amount*0.001, 10.0)
	case currency.CAD:
		return max(amount*0.005, 2.0)
	case currency.SGD:
		return 2.0
	default:
		return 0 // Handle unknown currencies
	}
}

func getInternationalBankDepositFee(c currency.Code, amount float64) float64 {
	switch c.Upper() {
	case currency.USD:
		return max(amount*0.001, 10.0)
	case currency.CAD:
		return max(amount*0.005, 2.0)
	default:
		return 0
	}
}

// IsLoaded returns whether or not the instrument map has been seeded
func (i *instrumentMap) IsLoaded() bool {
	i.m.Lock()
	isLoaded := i.Loaded
	i.m.Unlock()
	return isLoaded
}

// Seed seeds the instrument map
func (i *instrumentMap) Seed(curr string, id int64) {
	i.m.Lock()
	defer i.m.Unlock()

	if !i.Loaded {
		i.Instruments = make(map[string]int64)
	}

	// check to see if the instrument already exists
	if _, ok := i.Instruments[curr]; ok {
		return
	}

	i.Instruments[curr] = id
	i.Loaded = true
}

// LookupInstrument looks up an instrument based on an id
func (i *instrumentMap) LookupInstrument(id int64) string {
	i.m.Lock()
	defer i.m.Unlock()

	if !i.Loaded {
		return ""
	}

	for k, v := range i.Instruments {
		if v == id {
			return k
		}
	}
	return ""
}

// LookupID looks up an ID based on a string
func (i *instrumentMap) LookupID(curr string) int64 {
	i.m.Lock()
	defer i.m.Unlock()

	if !i.Loaded {
		return 0
	}

	if ic, ok := i.Instruments[curr]; ok {
		return ic
	}
	return 0
}

// GetInstrumentIDs returns a list of IDs
func (i *instrumentMap) GetInstrumentIDs() []int64 {
	i.m.Lock()
	defer i.m.Unlock()

	if !i.Loaded {
		return nil
	}

	return slices.AppendSeq(make([]int64, 0, len(i.Instruments)), maps.Values(i.Instruments))
}

func getNonce() int64 {
	return rand.Int64N(coinutMaxNonce-1) + 1 //nolint:gosec // basic number generation required, no need for crypto/rand
}
