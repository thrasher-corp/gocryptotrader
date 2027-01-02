# GoCryptoTrader package Bitfinex

<img src="../../common/gctlogo.png" alt="GoCryptoTrader logo" width="350px" height="350px" hspace="70">

[![Build Status](https://github.com/thrasher-corp/gocryptotrader/actions/workflows/tests.yml/badge.svg?branch=master)](https://github.com/thrasher-corp/gocryptotrader/actions/workflows/tests.yml)
[![Software License](https://img.shields.io/badge/License-MIT-orange.svg?style=flat-square)](https://github.com/thrasher-corp/gocryptotrader/blob/master/LICENSE)
[![GoDoc](https://godoc.org/github.com/thrasher-corp/gocryptotrader?status.svg)](https://godoc.org/github.com/thrasher-corp/gocryptotrader/exchanges/bitfinex)
[![Coverage Status](https://codecov.io/gh/thrasher-corp/gocryptotrader/graph/badge.svg?token=41784B23TS)](https://codecov.io/gh/thrasher-corp/gocryptotrader)

This bitfinex package is part of the GoCryptoTrader codebase.

## This is still in active development

You can track ideas, planned features and what's in progress on our [GoCryptoTrader Kanban board](https://github.com/orgs/thrasher-corp/projects/3).

Join our slack to discuss all things related to GoCryptoTrader! [GoCryptoTrader Slack](https://join.slack.com/t/gocryptotrader/shared_invite/zt-38z8abs3l-gH8AAOk8XND6DP5NfCiG_g)

## Bitfinex Exchange

### Current Features

+ Spot, margin and margin funding markets, and perpetual contracts: USDT margined futures, collateralised by USDt, and
  coin margined futures, collateralised by bitcoin
+ Every endpoint of Bitfinex's v2 REST API: public market data and configuration, wallets, orders, positions, margin
  funding, account actions and Thalex transfers
+ Wire withdrawals through Bitfinex's v1 API, which v2 has no equivalent of, as its withdrawal takes no bank details
+ Every public websocket channel GoCryptoTrader subscribes, with order books checked against the checksums Bitfinex
  sends, and every account event, decoded into typed payloads; tickers, order books, candles, trades, orders, fills
  and balances also update GoCryptoTrader's stores and feeds
+ Websocket inputs to place, update and cancel orders, to place and cancel funding offers, and to request calculations

### How to enable

+ [Enable via configuration](../../config/README.md#enable-exchange-via-config-example)

### Credentials

Authenticated REST requests are signed with the API secret, and the websocket's account connection authenticates with a
signature, so the secret is never sent. Bitfinex requires each request with a key, over REST or the websocket, to carry
a larger nonce than the last, so a key should not be shared with another client.

### Records

Bitfinex sends most records as arrays whose positions carry the fields. Each type decodes its array by the positions its
`tuple` tags give, so `OrderResponse`, `PositionResponse`, `FundingOfferResponse` and the other records have named
fields. Most v2 REST write requests return a `Notification` holding any data Bitfinex returns, whose `Err` reports a
status of `ERROR` or `FAILURE`.

### Orders

+ `SubmitOrder` places spot orders from the exchange wallet, as Bitfinex's EXCHANGE order types, and margin orders from
  the margin wallet. It places limit, market, stop, stop limit and trailing stop orders; fill or kill and immediate or
  cancel limit orders; and post only, reduce only and good till time orders. A stop needs its `TriggerPrice`, which
  Bitfinex takes as its price, and a stop limit its `Price` too, the limit it places; a trailing stop takes its distance
  in price from the `TrackingValue`. Neither stop has a price of its own, and a trailing stop's returned `TriggerPrice`
  is the stop Bitfinex works out from its distance. A good till crossing limit order is placed post only, and a time in
  force or tracking mode Bitfinex has no order for, such as good till day without an end time, is refused rather than
  left out. So are an `EndTime` without good till time and a `TriggerPrice` given for a trailing stop, which trails from
  when it is placed.
+ `SubmitOrder` refuses a client order ID unless it is a non-zero unsigned 64-bit integer written in decimal without
  leading zeros, as it reports the order with the ID as given, and the wrapper reads Bitfinex's client order IDs back in
  that form.
+ `SubmitOrder` and `ModifyOrder` refuse a limit or trigger price they send with more than five significant figures
  or eight decimals, the precision Bitfinex documents for every pair, as Bitfinex cuts a price with more significant
  figures and they report the order at the prices given. A price is read as the shortest decimal that converts back to
  it, which is how they send it.
+ An order has no margin mode to choose, so `SubmitOrder` refuses a `MarginType` other than a derivative's isolated
  margin, a margin order's cross margin and a spot order's no margin. It also refuses a `QuoteAmount`, as Bitfinex sizes
  orders in the base currency, and a `Side` that both buys and sells, such as `order.Buy | order.Sell`. `SubmitOrder`
  and `ModifyOrder` refuse `RiskManagementModes`, as Bitfinex's order requests have no field for a take profit, stop
  loss or stop entry to place once an order fills, a `TriggerPriceType` other than the last price, its zero value, as
  Bitfinex takes none, and a `SlippageTolerance`, as Bitfinex takes no slippage tolerance.
+ Bitfinex's stops trigger as the price rises for a buy and as it falls for a sell, so `SubmitOrder` refuses a sell
  stop, stop limit or trailing stop whose `StopDirection` is `order.StopUp`. Falling is the direction's zero value, so a
  buy stop given it is placed as one given none.
+ `ModifyOrder` looks the order up, as Bitfinex reads an update by the order's type and takes its amount as what remains
  of the order. It moves a stop by its `TriggerPrice`, refusing a `Price` without one, such as the modify order RPC
  sends; a stop limit by its `TriggerPrice` and its `Price`, its limit; a trailing stop, which trails the market, by
  neither; and any other order by its `Price`. A price change needs no amount, and the order manager adds none to it. An
  amount is the order's whole amount, as GCT holds it, and is sent less what the order has executed, or not at all when
  unchanged, as Bitfinex would put back a fill made since the order was looked up. It needs the order's own side, as
  Bitfinex signs an amount by its side, so one given with another is refused, even unchanged, while a side given with
  prices alone is ignored. When Bitfinex cut the order's status short, what it has executed is counted from its trades,
  which reach back 10 days. For an order about that old, or one whose trades come back empty or short of the fills its
  status lists, a new amount also needs the account's trades on its pair, and so a key that reads the account's history,
  and is refused where those fall short too. What remains is reported only with an amount sent and no authenticated
  websocket for the call's account, leaving the rest to order events, as the order store would take a report over a fill
  it holds by then. Bitfinex does not change an order's type, so another is refused, and so is any `NewClientOrderID`,
  as Bitfinex does not document that an update changes an order's client order ID. `ModifyOrder` reports the order's own
  pair, asset and side, whichever are given, its type, and its time in force, which it leaves as it is, as a
  modification carries no expiry time and the order manager sets each one's time in force to what it holds for the
  order. `UpdateOrder` and `WebsocketUpdateOrder` change an order's expiry, which an update cannot remove, and its
  flags, such as post only.
+ With the authenticated websocket logged in as the call's account, orders are placed and cancelled on it, or else over
  REST. `ModifyOrder`, `CancelBatchOrders` and `CancelAllOrders` go over REST either way, where a reply answers its own
  request, as a websocket notification names only the order of an update and none of a batch's orders, so one arriving
  after its wait has ended would answer the next request. Their updates and cancellations, which Bitfinex limits to 90
  a minute each, are sent once, with no retry, as a repeated amount would put back a fill made since, and a repeated
  cancellation of every order would reach an order placed since, so a rate-limit refusal comes back as an error.
+ `CancelAllOrders` cancels the open orders of the requested asset, and of its pair, side and order type when they are
  given; a request naming none of them, or the nil one the cancel all orders RPC sends, cancels every open order through
  Bitfinex's own cancellation of them all. `CancelBatchOrders` cancels its orders in one request. Both refuse, before
  sending anything, an asset Bitfinex does not trade with orders, such as margin funding, whose offers have
  cancellations of their own, and an order type other than the five `SubmitOrder` places. Neither needs an asset or an
  order type, both take `order.AnyType`, and `CancelAllOrders` also takes `asset.All` and `order.AnySide`. Both report
  the orders Bitfinex's reply names pending cancellation, as Bitfinex confirms each when the order closes, and any other
  they listed unknown. `CancelAllOrders` refuses an order ID, client order ID, time in force or margin type to cancel
  by, as leaving it out could cancel more orders than asked.
+ `GetOrderInfo` finds an order by its ID alone, so its pair and asset are its own whichever are given. It returns the
  order with its trades and their fees, reading the order again when its trades show a fill the first read does not.
  `GetOrderHistory` returns the orders of the last two weeks, as Bitfinex keeps them. What an order has executed is read
  from the fills its status lists. Bitfinex cuts a status listing many fills short, keeping the latest, so its last fill
  still says whether the order is partly or fully filled. Such an order is taken to have executed the larger of the
  fills still listed and its original amount less what remains, which is exact if its amount was never updated, as
  Bitfinex keeps an order's original amount from before any update. `GetOrderInfo` also totals the order's trades up to
  the time of its last update, which reach back 10 days. It gives their total instead when that is the larger, or when
  the order is recent enough that they should hold every fill, unless they come back empty or short of the fills listed.
  A partially filled order from the history, or closed over the websocket, is reported partially filled and cancelled.

### Perpetual contracts

Bitfinex's derivatives are all perpetual contracts, on pairs whose currencies Bitfinex suffixes F0, such as
`BTCF0:USTF0`. Each trades as the futures asset its collateral, the pair's quote, margins: `usdtmarginedfutures` for
`USTF0`, Tether's USDt, and `coinmarginedfutures` for `BTCF0`, bitcoin. A pair given with another asset is refused
where it picks the market, but an order's ID finds the order whichever are given with it.

+ `SubmitOrder` places a derivative order as a margin order, with the order's `Leverage`, a whole number from 1 to 100,
  or Bitfinex's default of 10 without one. Bitfinex takes leverage with each order, so `SetLeverage` is not supported.
  `ModifyOrder` sends a derivative order's own leverage, which Bitfinex needs to update it.
  `SubmitOrder` takes a spot or margin order's `Leverage` of 1 as none, as it does 0, and refuses any other, as Bitfinex
  takes leverage with derivative orders only.
+ `GetLatestFundingRates` and `GetHistoricalFundingRates` return the rates Bitfinex sets every 8 hours, each from the
  premium accrued over the 8 hours before it, and applies 8 hours later. The latest is dated 8 hours before it applies,
  with the time it applies beside it, and a historical one when it was applied. Bitfinex gives no predicted rate, and
  its ledgers record funding payments by currency rather than by contract, so neither is supported.
+ `GetFuturesContractDetails` returns each contract's maximum leverage, funding cap and latest funding rate, and
  `GetOpenInterest` every contract's open interest from one request.
+ `GetFuturesPositionSummary`, `GetLeverage` and `ChangePositionMargin` act on a contract's active position, which holds
  its own collateral, as an isolated margin position does, so the last two need no margin type and refuse any but
  isolated. `GetFuturesPositionSummary` reads that position from Bitfinex, so it refuses an offline calculation.
  `GetFuturesPositionOrders` returns a contract's orders of the last two weeks.

### Balances

`UpdateAccountBalances` stores every wallet from one read, whichever asset it is given, so the engine's portfolio
manager, which updates spot alone, counts them all. It returns the wallet the asset trades from: the exchange wallet for
spot, the margin wallet for margin and the funding wallet for margin funding. The perpetual contracts trade from the
derivatives wallet, which Bitfinex keeps in the margin wallet as derivative currencies, such as `USTF0`. A wallet of a
type GCT doesn't know is left out, and a read holding one of a known type but without a currency reports it and removes
no balance. The websocket replaces the stored wallets with the wallet snapshot Bitfinex sends the account connection
once it authenticates, then updates them as they change; a snapshot holding a wallet of an unknown type or without a
currency is merged into them instead, removing none. A balance the websocket stores during a read is kept, as the reply
can be older. Bitfinex sends no available balance until it has calculated it, and until then none of the balance is
free; the websocket asks Bitfinex to calculate it, and asks again when a later update still lacks it 10 seconds or more
after the last request.

### Deposits and withdrawals

Bitfinex deposits and withdraws each currency over methods, its chains, such as `bitcoin`, or `tetheruse` and
`tetherusx` for Tether on Ethereum and Tron. `GetAvailableTransferChains` returns a currency's, and a currency with
several needs its chain given. Bitfinex names Tether's USDT `UST`, which the wrapper translates.

+ `GetDepositAddress` returns the funding wallet's deposit address unless the account ID names another. A currency
  needing a tag, memo or payment ID returns it as the address's tag.
+ `WithdrawCryptocurrencyFunds` and `WithdrawFiatFunds` withdraw from the exchange wallet unless the request's wallet ID
  names another.
+ The account ID and the wallet ID can each name only `exchange`, `margin` or `funding`. Any other wallet is refused.
+ A wire sends no account holder's address, which GCT's bank accounts do not hold. It includes an intermediary bank
  only when the request sets `RequiresIntermediaryBank`, and gives that bank's IBAN, or else its account number, which
  must be a positive whole number below 2^53, as GCT may not hold a larger one exactly.
+ A cryptocurrency withdrawal's travel rule beneficiary is the account itself, or the person its beneficiary name gives,
  as first names and a last name split at the name's last space, which is how Bitfinex takes a name; its financial
  institution names the provider the withdrawal goes to.
+ A Lightning withdrawal, over Bitfinex's `lnx` method, sends the request's address as its invoice and leaves out the
  amount, which Bitfinex does not use for one. The invoice states the amount requested, so an invoice without one, or
  for another amount than the request's, read as the shortest decimal of its float, is refused.
+ `GetFeeByType` gives a cryptocurrency withdrawal the fee Bitfinex sets for its currency, or for a Tether token, which
  Bitfinex prices by chain, the fee of the token's chain. A fee request names no chain, so a currency with several and
  no fee of its own, such as USDT, is refused.

### Market data

+ `UpdateTickers` updates the tickers of an asset's enabled pairs from one request.
+ `UpdateOrderbook` fetches a pair's raw book of its 100 best orders a side, or a funding currency's offers, as the
  default websocket subscription keeps it. A valid stored book the websocket has updated within the last minute is left
  in place, as the websocket's updates cannot follow a REST book; the REST book is returned either way.
+ `GetHistoricTrades` pages back from the end of the window, 10,000 trades a request. It errors should a millisecond
  hold a page of trades, which no request can page past, as do the order, deposit and withdrawal histories.
+ Funding candles cover offers of 30 days, as the default websocket subscription's do.
+ `GetHistoricCandles` and `GetHistoricCandlesExtended` make two-week candles from weekly ones, as Bitfinex's 14D
  candles, which `GetCandlesHistory` and two-week websocket candles give, open on Thursdays, where GCT's two weeks open
  on Mondays.

### Websocket

Market data goes over public connections of up to 25 channels each, five fewer than the 30 Bitfinex allows, which leaves
room for channels still being unsubscribed, and the account's events over an authenticated connection, which Bitfinex
subscribes to the account channel. The standard channels use these Bitfinex channels: tickers `ticker`, order books
`book`, candles `candles` and trades `trades`. Spot and margin trade the same markets, so a pair enabled for both has
one channel, which updates both, if the two assets' subscriptions match.

+ A configured subscription GCT cannot make, such as candles of an interval Bitfinex lacks or one whose `params` set
  `symbol`, which GCT sets itself, is reported and left out, and the websocket connects for the rest. One for all assets
  that names pairs gives each asset those of its kind, and margin only those enabled for it.
+ An order book subscription's `prec` parameter sets its precision: `R0` for a book of orders, or `P0` to `P4` for price
  levels aggregated to five down to one significant figure, though a funding book's `P0` rates can have more; its levels
  set the length Bitfinex sends, 1, 25, 100 or 250. A trading pair's book leaves out a level Bitfinex rounds to a price
  of 0. An asset stores one order book for each pair, so the websocket does not connect with two different order book
  subscriptions for the same pair and asset.
+ Each book is checked against the checksum Bitfinex sends of its top 25 levels a side; a book that no longer matches is
  invalidated and its channel subscribed again, retrying until Bitfinex accepts, so it sends a new snapshot. A book of
  length 1 is not checked unless REST loaded it, as the checksum covers up to 25 a side whatever the length. A funding
  book from `P0` to `P4` is not checked while any of those levels shares its rate with the next on its side, as happens
  on most, because the checksum takes such levels in an order that Bitfinex's updates do not give. A book the websocket
  loaded is invalidated too once no channel updates it, such as when its channel is unsubscribed or the websocket shuts
  down.
+ Candles take Bitfinex's time frames: a minute, 5, 15 or 30 minutes, an hour, 3, 4, 6 or 12 hours, a day, a week, two
  weeks or a month; another interval is refused. Funding candles take their funding period, such as `p30`, from the
  `_period` parameter.
+ A perpetual contract's `status` channel relays its funding rate as funding data, and its status, with its mark price
  and open interest, as a `WebsocketDerivativeStatus`.
+ Each connection asks Bitfinex to stamp its events with the time they were sent, which tickers and order books are
  updated as of.
+ Margin's market data comes over the websocket only with an enabled public order book subscription, to margin or all
  assets, that names no pairs and whose `params` GCT accepts, like the default one. Without one, GCT silently ignores
  margin's subscriptions and fetches its tickers and order books over REST.
+ Account orders and wallet balances update GoCryptoTrader's stores. The account's trades, positions, funding offers,
  credits, loans and funding trades, its balance, margin and funding information, and the notifications that answer none
  of its websocket's requests are relayed as Bitfinex's records, and with the fills feed on, each trade as a fill too
  once Bitfinex has sent its fee.
+ With authenticated use on, the websocket opens an account connection and logs in as the configured account, whatever
  account the call that enabled it names, such as by gctcli's `--apikey`. It does so before it opens the public
  connections, as Bitfinex sends an account's trades only as they happen, so market data waits for the login, or for up
  to 7 seconds at each dial of the account connection that gets no answer. A connect that cannot dial it tries once more
  when Bitfinex's public host answers. When that fails too, or the login does, the websocket goes without the account
  connection, through any reconnect, and tries again 30 seconds after each failure, as long as it is connected. Without
  a key and secret configured, authenticated use turns off instead. The account connection keeps the account it logs in
  as until it reconnects, and its events and balances are that account's. For any other, by credentials in the call's
  context or configured since, `SubmitOrder` and `CancelOrder` go over REST, while `AuthenticateWebsocket` and the
  `Websocket` methods that send inputs return an error.

### Rate limits

Requests are limited to the rate the docs give each endpoint, from 3 to 240 a minute, and to 10 a minute where they
give none. Bitfinex blocks an IP that exceeds a limit for 60 seconds. Connects are limited to one dial of the account's
websocket connection every 3.75 seconds, as Bitfinex allows five in 15 seconds.

### How to do REST public/private calls

When enabled through configuration, Bitfinex is available through the `exchange.IBotExchange` interface:

```go
var b exchange.IBotExchange

for i := range bot.Exchanges {
	if bot.Exchanges[i].GetName() == "Bitfinex" {
		b = bot.Exchanges[i]
	}
}

// Public calls
tick, err := b.UpdateTicker(ctx, currency.NewBTCUSD(), asset.Spot)
if err != nil {
	// Handle error
}

book, err := b.UpdateOrderbook(ctx, currency.NewBTCUSD(), asset.Spot)
if err != nil {
	// Handle error
}

// Private calls, which need Key and Secret
balances, err := b.UpdateAccountBalances(ctx, asset.Spot)
if err != nil {
	// Handle error
}
```

The rest of the API is available through the package's own methods:

```go
bfx, ok := b.(*bitfinex.Exchange)
if !ok {
	// Handle error
}

candles, err := bfx.GetCandlesHistory(ctx, &bitfinex.CandlesHistoryRequest{
	Symbol:   "tBTCUSD",
	Interval: kline.OneHour,
	Limit:    24,
})
if err != nil {
	// Handle error
}
```

### How to do Websocket public/private calls

Channels are subscribed as the Websocket section describes. The `Websocket` methods send inputs over the authenticated
connection, which must be logged in as the call's account:

```go
placed, err := bfx.WebsocketPlaceOrder(ctx, &bitfinex.PlaceOrderRequest{
	Type:   bitfinex.ExchangeOrderTypePrefix + bitfinex.OrderTypeLimit,
	Symbol: "tBTCUSD",
	Amount: 0.001,
	Price:  price,
})
if err != nil {
	// Handle error
}
```

## Donations

<img src="../../docs/assets/donate.png" alt="Donate to GoCryptoTrader" hspace="70">

If this framework helped you in any way, or you would like to support the developers working on it, please donate Bitcoin to:

`bc1qk0jareu4jytc0cfrhr5wgshsq8282awpavfahc`
