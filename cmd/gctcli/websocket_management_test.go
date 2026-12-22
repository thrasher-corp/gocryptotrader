package main

import (
	"testing"

	"github.com/thrasher-corp/gocryptotrader/gctrpc"
)

var websocketManagerCommandTests = []commandTest{
	{
		args:   "websocket getinfo --exchange=Binance",
		method: "WebsocketGetInfo",
		want:   &gctrpc.WebsocketGetInfoRequest{Exchange: "Binance"},
	},
	{
		args:   "websocket disable --exchange=Binance",
		method: "WebsocketSetEnabled",
		want:   &gctrpc.WebsocketSetEnabledRequest{Exchange: "Binance"},
	},
	{
		args:   "websocket enable --exchange=Binance",
		method: "WebsocketSetEnabled",
		want:   &gctrpc.WebsocketSetEnabledRequest{Exchange: "Binance", Enable: true},
	},
	{
		args:   "websocket getsubs --exchange=Binance",
		method: "WebsocketGetSubscriptions",
		want:   &gctrpc.WebsocketGetSubscriptionsRequest{Exchange: "Binance"},
	},
	{
		args:   "websocket setproxy --exchange=Binance --proxy=proxy",
		method: "WebsocketSetProxy",
		want:   &gctrpc.WebsocketSetProxyRequest{Exchange: "Binance", Proxy: "proxy"},
	},
	{
		args:   "websocket seturl --exchange=Binance --url=url",
		method: "WebsocketSetURL",
		want:   &gctrpc.WebsocketSetURLRequest{Exchange: "Binance", Url: "url"},
	},
}

func TestWebsocketManagerCommand(t *testing.T) {
	testCommands(t, websocketManagerCommandTests)
}
