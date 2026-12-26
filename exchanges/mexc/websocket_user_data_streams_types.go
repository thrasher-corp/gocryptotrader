package mexc

// ListenKeys represents the account's valid listen keys
type ListenKeys struct {
	ListenKeys []string `json:"listenKey"`
	Total      uint64   `json:"total"`
	Available  uint64   `json:"available"`
}
