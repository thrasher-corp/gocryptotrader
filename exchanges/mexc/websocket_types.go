package mexc

// WebsocketSubscriptionRequest represents a websocket subscription/unsubscription request
type WebsocketSubscriptionRequest struct {
	// signed: the request sequence from MessageSequence, which is an int64
	ID     int64    `json:"id,omitempty"`
	Method string   `json:"method"`
	Params []string `json:"params"`
}

// WebsocketSubscriptionResponse represents a websocket subscription status message response detail
type WebsocketSubscriptionResponse struct {
	// signed: echoes the int64 request sequence
	ID int64 `json:"id"`
	// signed: the venue's status codes include negatives, e.g. -1121 for an invalid symbol
	Code    int64  `json:"code"`
	Message string `json:"msg"`
}
