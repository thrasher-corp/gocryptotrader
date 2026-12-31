package mexc

import (
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/types"
)

// WebsocketFuturesRequest is a request sent over the futures websocket
type WebsocketFuturesRequest struct {
	Method string `json:"method"`
	Param  any    `json:"param,omitempty"`
}

// WebsocketFuturesChannelParams holds the parameters of a futures channel subscription
type WebsocketFuturesChannelParams struct {
	Symbol   string `json:"symbol,omitempty"`
	Interval string `json:"interval,omitempty"`
	Limit    uint64 `json:"limit,omitempty"`
	Reduce   *bool  `json:"reduce,omitempty"`
}

// WebsocketFuturesLoginParams holds the parameters of a futures websocket login
type WebsocketFuturesLoginParams struct {
	APIKey      string `json:"apiKey"`
	RequestTime string `json:"reqTime"`
	Signature   string `json:"signature"`
}

// WebsocketFuturesResponse is a frame from the futures websocket: a push, a request's reply or a pong
type WebsocketFuturesResponse struct {
	Channel   string          `json:"channel"`
	Symbol    string          `json:"symbol"`
	Data      json.RawMessage `json:"data"`
	Timestamp types.Time      `json:"ts"`
}

// WebsocketFuturesAsset is a futures account balance pushed over the futures websocket
type WebsocketFuturesAsset struct {
	Currency         currency.Code `json:"currency"`
	PositionMargin   float64       `json:"positionMargin"`
	FrozenBalance    float64       `json:"frozenBalance"`
	AvailableBalance float64       `json:"availableBalance"`
	Bonus            float64       `json:"bonus"`
}
