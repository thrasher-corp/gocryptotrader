package exchange

import "strings"

// IsSupported returns whether or not a specific exchange is supported
func IsSupported(exchangeName string) bool {
	for x := range Exchanges {
		if strings.EqualFold(exchangeName, Exchanges[x]) {
			return true
		}
	}
	return false
}

// Exchanges stores a list of supported exchanges
var Exchanges = []string{
	"binance",
	"binanceus",
	"bitfinex",
	"bithumb",
	"bitflyer",
	"bitstamp",
	"btc markets",
	"btse",
	"bybit",
	"coinbase",
	"coinut",
	"cryptodotcom",
	"deribit",
	"gate",
	"gemini",
	"hitbtc",
	"htx",
	"hyperliquid",
	"kraken",
	"kucoin",
	"lbank",
	"mexc",
	"okx",
	"poloniex",
	"yobit",
}
