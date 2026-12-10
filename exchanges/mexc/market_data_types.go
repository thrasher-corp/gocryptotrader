package mexc

import (
	"bytes"
	"time"

	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/types"
)

const filterPercentPriceBySide = "PERCENT_PRICE_BY_SIDE"

// ExchangeConfig represents rules and symbols of an exchange
type ExchangeConfig struct {
	Timezone        string          `json:"timezone"`
	ServerTime      types.Time      `json:"serverTime"`
	RateLimits      json.RawMessage `json:"rateLimits"`
	ExchangeFilters json.RawMessage `json:"exchangeFilters"`
	Symbols         []*SymbolDetail `json:"symbols"`
}

// SymbolDetail represents a symbol detail.
type SymbolDetail struct {
	Symbol                     string         `json:"symbol"`
	Status                     types.Number   `json:"status"`
	BaseAsset                  currency.Code  `json:"baseAsset"`
	BaseAssetPrecision         float64        `json:"baseAssetPrecision"`
	QuoteAsset                 currency.Code  `json:"quoteAsset"`
	QuotePrecision             float64        `json:"quotePrecision"`
	QuoteAssetPrecision        float64        `json:"quoteAssetPrecision"`
	BaseCommissionPrecision    float64        `json:"baseCommissionPrecision"`
	QuoteCommissionPrecision   float64        `json:"quoteCommissionPrecision"`
	OrderTypes                 []string       `json:"orderTypes"`
	IsSpotTradingAllowed       bool           `json:"isSpotTradingAllowed"`
	IsMarginTradingAllowed     bool           `json:"isMarginTradingAllowed"`
	QuoteAmountPrecision       types.Number   `json:"quoteAmountPrecision"`
	BaseSizePrecision          types.Number   `json:"baseSizePrecision"`
	Permissions                []string       `json:"permissions"`
	Filters                    []SymbolFilter `json:"filters"`
	MaxQuoteAmount             types.Number   `json:"maxQuoteAmount"`
	MakerCommission            types.Number   `json:"makerCommission"`
	TakerCommission            types.Number   `json:"takerCommission"`
	QuoteAmountPrecisionMarket types.Number   `json:"quoteAmountPrecisionMarket"`
	MaxQuoteAmountMarket       types.Number   `json:"maxQuoteAmountMarket"`
	FullName                   string         `json:"fullName"`
	TradeSideType              uint8          `json:"tradeSideType"`
}

// OfflineSymbol is a symbol taken off the market
type OfflineSymbol struct {
	Symbol string `json:"symbol"`
	// State is 2 for suspended and 3 for delisted
	State       uint8      `json:"state"`
	OfflineTime types.Time `json:"offlineTime"`
}

// SymbolFilter is a trading rule attached to a symbol. PERCENT_PRICE_BY_SIDE bounds the order price
// against the last trade price: a buy at most lastPrice*(1+BidMultiplierUp) and a sell at least
// lastPrice*(1-AskMultiplierDown).
type SymbolFilter struct {
	FilterType        string       `json:"filterType"`
	BidMultiplierUp   types.Number `json:"bidMultiplierUp"`
	AskMultiplierDown types.Number `json:"askMultiplierDown"`
}

// Orderbook represents a symbol orderbook detail
type Orderbook struct {
	// signed: stored as orderbook.Book.LastUpdateID, which is an int64
	LastUpdateID int64                            `json:"lastUpdateId"`
	Bids         orderbook.LevelsArrayPriceAmount `json:"bids"`
	Asks         orderbook.LevelsArrayPriceAmount `json:"asks"`
	Timestamp    types.Time                       `json:"timestamp"`
}

// TradeDetail represents a trade detail
type TradeDetail struct {
	ID            string       `json:"id"`
	Price         types.Number `json:"price"`
	Quantity      types.Number `json:"qty"`
	QuoteQuantity types.Number `json:"quoteQty"`
	Time          types.Time   `json:"time"`
	IsBuyerMaker  bool         `json:"isBuyerMaker"`
	IsBestMatch   bool         `json:"isBestMatch"`
	TradeType     string       `json:"tradeType"`
}

// AggregatedTradeDetail represents an aggregated trade detail
type AggregatedTradeDetail struct {
	AggregatedTradeID string       `json:"a"`
	FirstTradeID      string       `json:"f"`
	LastTradeID       string       `json:"l"`
	Price             types.Number `json:"p"`
	Quantity          types.Number `json:"q"`
	Timestamp         types.Time   `json:"T"`
	MakerBuyer        bool         `json:"m"` // Was the buyer the maker?
	MathBestPrice     bool         `json:"M"` // Was the trade the best price match?
}

// CandlestickData represents a candlestick data for a symbol
type CandlestickData struct {
	OpenTime         types.Time
	OpenPrice        types.Number
	HighPrice        types.Number
	LowPrice         types.Number
	ClosePrice       types.Number
	Volume           types.Number
	CloseTime        types.Time
	QuoteAssetVolume types.Number
}

// UnmarshalJSON deserialises byte data into a CandlestickData instance
func (c *CandlestickData) UnmarshalJSON(data []byte) error {
	return json.Unmarshal(data, &[8]any{&c.OpenTime, &c.OpenPrice, &c.HighPrice, &c.LowPrice, &c.ClosePrice, &c.Volume, &c.CloseTime, &c.QuoteAssetVolume})
}

// SymbolAveragePrice represents a symbol average price detail
type SymbolAveragePrice struct {
	TimeFrame types.DurationMinutes `json:"mins"`
	Price     types.Number          `json:"price"`
}

// TickerData represents a ticker data for a symbol
type TickerData struct {
	Symbol             string          `json:"symbol"`
	PriceChange        types.Number    `json:"priceChange"`
	PriceChangePercent types.Number    `json:"priceChangePercent"`
	PreviousClosePrice types.Number    `json:"prevClosePrice"`
	LastPrice          types.Number    `json:"lastPrice"`
	BidPrice           types.Number    `json:"bidPrice"`
	BidQuantity        types.Number    `json:"bidQty"`
	AskPrice           types.Number    `json:"askPrice"`
	AskQuantity        types.Number    `json:"askQty"`
	OpenPrice          types.Number    `json:"openPrice"`
	HighPrice          types.Number    `json:"highPrice"`
	LowPrice           types.Number    `json:"lowPrice"`
	Volume             types.Number    `json:"volume"`
	QuoteVolume        types.Number    `json:"quoteVolume"`
	OpenTime           types.Time      `json:"openTime"`
	CloseTime          types.Time      `json:"closeTime"`
	Count              json.RawMessage `json:"count"`
}

// TickerList represents list of ticker data
type TickerList []TickerData

// UnmarshalJSON deserialises byte data into TickerList. The endpoint returns a single object when one
// symbol is requested and an array otherwise, so the first byte decides which is decoded.
func (t *TickerList) UnmarshalJSON(data []byte) error {
	if trimmed := bytes.TrimLeft(data, " \t\r\n"); len(trimmed) > 0 && trimmed[0] == '{' {
		var val TickerData
		if err := json.Unmarshal(trimmed, &val); err != nil {
			return err
		}
		*t = TickerList{val}
		return nil
	}
	return json.Unmarshal(data, (*[]TickerData)(t))
}

// SymbolPriceTicker represents a symbol price ticker info
type SymbolPriceTicker struct {
	Symbol string       `json:"symbol"`
	Price  types.Number `json:"price"`
}

// SymbolOrderbookTicker represents a symbol orderbook ticker detail
type SymbolOrderbookTicker struct {
	Symbol      string       `json:"symbol"`
	BidPrice    types.Number `json:"bidPrice"`
	BidQuantity types.Number `json:"bidQty"`
	AskPrice    types.Number `json:"askPrice"`
	AskQuantity types.Number `json:"askQty"`
}

// CandlestickRequest holds the parameters of a candlestick request
type CandlestickRequest struct {
	Symbol currency.Pair
	// Interval is one of the venue's interval names, such as 1m or 4h
	Interval  string
	StartTime time.Time
	EndTime   time.Time
	Limit     uint64
}
