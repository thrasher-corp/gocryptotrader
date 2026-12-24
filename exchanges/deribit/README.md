# GoCryptoTrader package Deribit

<img src="../../common/gctlogo.png" alt="GoCryptoTrader logo" width="350px" height="350px" hspace="70">

[![Build Status](https://github.com/thrasher-corp/gocryptotrader/actions/workflows/tests.yml/badge.svg?branch=master)](https://github.com/thrasher-corp/gocryptotrader/actions/workflows/tests.yml)
[![Software License](https://img.shields.io/badge/License-MIT-orange.svg?style=flat-square)](https://github.com/thrasher-corp/gocryptotrader/blob/master/LICENSE)
[![GoDoc](https://godoc.org/github.com/thrasher-corp/gocryptotrader?status.svg)](https://godoc.org/github.com/thrasher-corp/gocryptotrader/exchanges/deribit)
[![Coverage Status](https://codecov.io/gh/thrasher-corp/gocryptotrader/graph/badge.svg?token=41784B23TS)](https://codecov.io/gh/thrasher-corp/gocryptotrader)

This deribit package is part of the GoCryptoTrader codebase.

## This is still in active development

You can track ideas, planned features and what's in progress on our [GoCryptoTrader Kanban board](https://github.com/orgs/thrasher-corp/projects/3).

Join our slack to discuss all things related to GoCryptoTrader! [GoCryptoTrader Slack](https://join.slack.com/t/gocryptotrader/shared_invite/zt-38z8abs3l-gH8AAOk8XND6DP5NfCiG_g)

## Deribit Exchange

### Current Features

+ Spot, futures, options, future combo and option combo markets
+ Every method of Deribit's JSON-RPC API: market data, trading, combo books, account management, wallet, block trades,
  Block RFQ, the Liquidity Support Program, supporting methods, authentication, session management and subscription
  management
+ Most methods are available over REST, and under the same name over the websocket through `WebsocketAPI()`, which
  also holds methods Deribit serves only over the websocket, including heartbeats, cancel on disconnect for the
  connection, mass quotes, subscriptions, hello and logout
+ Every websocket notification channel, decoded into typed payloads; tickers, orderbooks, candles, trades, account
  orders and account trades also update GoCryptoTrader's stores and feeds
+ Security key (two-factor authentication) confirmation of withdrawals, API key management and other sensitive requests

### How to enable

+ [Enable via configuration](../../config/README.md#enable-exchange-via-config-example)

### Credentials

`Key` is an API key's client ID and `Secret` its client secret. REST requests are signed with Deribit's
`deri-hmac-sha256` scheme, and the websocket authenticates with a client signature, so the secret is never sent.

### Testnet

Deribit's testnet takes credentials of its own. To use it, set the `RestFuturesURL` endpoint to
`https://test.deribit.com` and the `WebsocketSpotURL` endpoint to `wss://test.deribit.com/ws/api/v2`.

### Security keys

On an account with two-factor authentication, Deribit answers withdrawals, API key management and other sensitive
requests with a security key challenge instead of carrying them out. Methods return it as a
`*deribit.SecurityKeyChallengeError`, which wraps `deribit.ErrSecurityKeyAuthorisationRequired`. Sending the request
again within a minute, with a context from `deribit.WithSecurityKeyAuthorisation` holding the challenge and the current
code of the two-factor authentication app, confirms it:

```go
withdrawal, err := db.Withdraw(ctx, req)
var challenge *deribit.SecurityKeyChallengeError
if errors.As(err, &challenge) {
	withdrawal, err = db.Withdraw(deribit.WithSecurityKeyAuthorisation(ctx, challenge.Challenge, code), req)
}
if err != nil {
	// Handle error
}
```

Deribit accepts each code once, so a context holding one should only send the challenged request again.

`WithdrawCryptocurrencyFunds` confirms a withdrawal's challenge itself, once, with the request's `OneTimePassword`,
which the engine fills from the exchange's OTP secret. A zero password means none is set, so a code of 000000 cannot be
sent this way, and the challenge is returned instead.

### Orders

+ Amounts are in Deribit's units: USD for inverse perpetuals and futures, and the base currency for options, linear
  perpetuals and futures, and spot.
+ `SubmitOrder` places limit, market, stop limit, stop market, take profit limit, take profit market and trailing stop
  orders. `order.TakeProfit` is placed as a take profit limit order, which lookups, edits and updates then report as
  `order.TakeProfitLimit`, the type to filter orders by. Trigger orders trigger on the last price unless
  `TriggerPriceType` selects the index or mark price, and a trailing stop needs a `TrackingMode` of `order.Distance`
  with its distance as the `TrackingValue`. An order placed filled or closed is reported as new, as the response carries
  no executed amount, so the order manager keeps it active rather than storing it finished with nothing executed. An
  order whose pair names another asset's instrument, such as an options order for `BTC-PERPETUAL`, is refused, as
  Deribit would place it on that instrument.
+ An order asking for a quote amount, a nonzero leverage other than one, a margin type other than cash for spot, or
  a take profit or stop loss attached through `RiskManagementModes` is refused, as Deribit sizes orders by amount,
  margins them under the account's margin model and attaches a take profit or stop loss only as a linked order.
  A slippage tolerance or an end time, which Deribit's orders have no setting for, is refused too, as is a trigger
  price on a limit or market order.
+ Post only orders are rejected rather than repriced when they would take liquidity, as spot routed to Coinbase Exchange
  requires. An edit that would make one take liquidity can cancel it instead, which `ModifyOrder` returns as an error.
+ `ModifyOrder` edits an order identified by its ID, or by its label in a pair. Deribit requires an amount or a
  contract count with every edit, so when the modification leaves the amount unset, the order is fetched first and
  keeps its amount. A time in force without post only keeps the order's post-only setting. A take profit or stop loss
  attached through `RiskManagementModes` is refused, as Deribit attaches neither with an edit, and so are a slippage
  tolerance and an index or mark price trigger, which no edit takes. The edit leaves out the order's reduce-only
  setting, which Deribit documents as false by default, and an advanced option order's type, which it documents as
  needed again, so edit such an order with `EditOrder`, which takes both. An edit that leaves the order filled or closed
  reports no status, as the response carries no executed amount, so the order manager keeps the order active rather than
  storing it finished with nothing executed. An error is returned when Deribit answers an edit with the order cancelled;
  use `GetOrderInfo` for what the order had filled.
+ `CancelBatchOrders` is not supported, as Deribit cancels no list of order IDs; `CancelOrder` cancels each order.
  `CancelAllOrders` cancels the orders of a type in a pair and in the combos that affect its position, or in every pair
  of the asset when the pair is empty, whatever their side or time in force, so a cancellation of one side's or one time
  in force's orders is refused, as is one of a margin type the asset's orders cannot have. Deribit cancels stop and take
  profit orders only as whole groups, so `order.Stop` cancels every stop order, and stop limit, stop market and take
  profit types are refused. When Deribit fails to cancel some of the orders, the ones it cancelled are returned beside
  an error for each part that failed.
+ `GetActiveOrders` returns the open orders of the requested pairs, or of every pair of the asset when none are
  requested. `GetOrderHistory` returns the latest 1000 recent and the latest 1000 historical orders of each requested
  pair, each order once, including those that never filled; Deribit keeps an order as a recent record for 30 minutes
  after it closes, and serves older ones only as historical records.
+ `GetOrderInfo` looks an order up by its ID, which Deribit does only until 30 minutes after the order closes, so an
  older order is looked for in the latest 1000 historical orders of the pair given.
+ An order that is listed, looked up or edited is returned under the pair given in the request when that pair and asset
  name its instrument, so `BTC_USDC-PERPETUAL` can be asked for as `BTC_USDC` and `PERPETUAL` or as `BTC` and
  `USDC-PERPETUAL`.

### Balances

Deribit's balances back every kind of instrument, so `UpdateAccountBalances` saves them under spot whichever asset it is
asked for and returns them labelled with that asset, and `GetCachedSubAccounts` and `GetCachedCurrencyBalances` return
the balances saved under spot for each supported asset; the account store holds and totals them once. A balance's total
is the currency's cash balance, its free amount what can be withdrawn, and its hold any rest, which covers the margin in
use, positive session profit and reserved balances. The `user.portfolio` notifications a `myAccount` subscription
receives update a currency's balance under spot in the same way. `UpdateAccountBalances` keeps a currency's balance a
notification saved while the balances were requested over the reply's, as the reply may be the older, and does not
save a reply once an update requested after it has saved its own, or tried to, returning the balances saved instead.
Updates are ordered by when they were requested, not sent, so an update whose request is sent again, after a 10040 or
429 answer or a timed-out response, once an update requested later has saved is not saved either, though its reply is
the newer, and the older balances stay until the next notification or update.

`GetAccountFundingHistory` returns the latest 1000 deposits and withdrawals of each currency available to the account,
and `GetWithdrawalsHistory` the latest 1000 withdrawals of a currency, or of each one when the currency is empty.

`GetAvailableTransferChains` returns a currency's networks, which a Coinbase wallet type account passes as the chain of
`GetDepositAddress` and withdrawals; a currency without networks has none. `GetDepositAddress` refuses an address
Deribit reports on a network other than the one requested.

`WithdrawCryptocurrencyFunds` sends the request's `IdempotencyToken`, of 8 to 128 characters, as Deribit's nonce, so
that a withdrawal sent again, after a timeout for example, is not made twice. Coinbase wallet type accounts ignore the
nonce, so there a withdrawal sent again is made again.

### Fees

`GetFeeByType` estimates a trade's fee at its instrument's standard maker or taker commission of what Deribit charges it
on: the value traded for spot and linear futures, the USD amount of an inverse future, and an option's underlying,
capped at 12.5% of the option's price. Asked for an offline estimate, or for a trade's fee with credentials that fail
local validation, it estimates the fee at the highest standard commission, 0.05%, of the USD amount of a pair it
recognises as an inverse future or inverse future combo among the available pairs and of the amount times the price
of any other pair, even an inverse future missing from them, and gives no fee for an estimate below zero. It returns a
currency's withdrawal fee, and deposits are free. Estimates leave out the fees of a combo's legs, as a combo's own
commission is zero, and fee tier discounts.

### Market data

+ `UpdateTickers` updates the tickers of an asset's enabled pairs from Deribit's book summaries, one request per
  currency they are summarised under: a spot pair's quote currency, or a derivative's settlement currency, which is USDC
  for linear instruments such as `ETH_USDC-PERPETUAL`. Summaries leave out the best bid and ask sizes and the index
  price, which `UpdateTicker` returns, so REST ticker batching is off.
+ Deribit serves no trade tape for the spot it routes to Coinbase Exchange, such as `BTC_USDC`, so `GetRecentTrades` and
  `GetHistoricTrades` fail for it, and its trades and candles are left out of subscriptions, as are spot trades by kind
  for every currency or for a routed pair's base or quote.
+ A combo's price depends on each leg's direction and size, so its orderbook can hold levels at zero and negative
  prices.
+ Candles of 1 minute to 2 hours are fetched directly and longer ones are built from them, as Deribit aligns its 3 hour
  and longer candles to 08:00 UTC. A candle's quote volume is Deribit's cost, which it sends as zero for option combos.
+ Funding rates are the hourly rates Deribit records at the end of each hour, so `GetLatestFundingRates` expects the
  next an hour after the latest.

### Websocket

The standard channels use these Deribit channels: tickers `ticker`, orderbooks `book`, candles `chart.trades`, trades
`trades`, account orders `user.orders`, account trades `user.trades` and account balances `user.portfolio`. Any other
channel is subscribed by using its name, such as `deribit_price_index` or `user.changes`, as the subscription's
channel; `user.changes` relays its orders and trades as `user.orders` and `user.trades` do, then the notification for
its positions. The account's trades are relayed as fills only with `fillsFeed` enabled in the configuration, though a
`user.changes` notification holds its trades either way. An instrument's channels are subscribed for each enabled pair
of the subscription's asset, and the other channels take their options from the subscription's parameters:

+ `kind` and `currency` select the instruments of a channel such as `trades` subscribed without an asset, and default
  to `any`, except that `user.combo_trades` defaults its kind to `combo`, Deribit's kind for every combo, and `trades`
  needs a kind, such as `future`, as Deribit refuses `any`
+ `index_name`, such as `btc_usd`, selects an index channel's index, and is required
+ `currency` selects a currency channel's currency, such as for `user.portfolio`, and defaults to `any`
+ `group`, with 1, 10 or 20 levels, subscribes a grouped orderbook, whose prices it groups, such as by `none` or `5`;
  an instrument's orderbook is kept from one book channel, so another one for it, plain or grouped, is refused, and
  different book channels for it in one call to `Subscribe` are all refused

An enabled orderbook subscription in the configuration whose levels are set to a nonzero value other than 1, 10 or 20,
such as 5, is treated as one without levels, which selects the ungrouped book, and a warning is logged at setup.
Qualifying the channel of an otherwise valid one made in code at such levels returns `subscription.ErrInvalidLevel`.

Subscriptions are held by their qualified channel, so channels differing only by a parameter, such as two indexes, are
held apart. The websocket manager's `SubscribeToChannels` checks a request for duplicates before Deribit qualifies its
channels, comparing their channel, asset, pairs, levels and interval but not their parameters, so subscribe to a second
channel differing only by a parameter, other than a book channel, through `Subscribe`, with one of the websocket's
subscription connections. It also records the subscriptions it is given on their connection, so qualify them with
`ExpandTemplates` first: one recorded unqualified stays there when the qualified one that `GetSubscriptions` returns is
unsubscribed, so the next request for it subscribes but returns a duplicate error.

Intervals of 100ms, 1s (Deribit's `agg2`) or, when authenticated, raw set how often a channel notifies, and candles take
their resolution from the interval. An orderbook change that does not follow the last one applied invalidates the book
and resubscribes it on the connection it arrived on, so Deribit sends a new snapshot.

The websocket sends the `WebsocketAPI()` methods over a request connection of their own, as Deribit advises keeping
order traffic apart from market data, and spreads subscriptions over subscription connections of up to 500 channels
each, the most Deribit takes in one subscribe request. The manager's `GetConnection` returns the request connection by
`WebsocketRequestConnection`, and the first subscription connection by `WebsocketSubscriptionConnection`. Each
connection asks Deribit for heartbeats every 15 seconds, answers the test requests among them and, with authenticated
websocket support, logs in as the configured account; if that fails with the connection still up, later connections are
not logged in, and private requests over the websocket stop until it next connects, or `AuthenticateWebsocket` or
`WebsocketAPI().Authenticate` logs the request connection in. Deribit answers a connection's private requests for the
account it is logged in as, so the wrapper sends a private request over REST unless the request connection is known to
be logged in as the client the request is for. A failed login, `WebsocketAPI().Logout`, a token refreshed or exchanged
over that connection, or two logins overlapping on it leave its login unknown until a reconnection or one of the two
methods above logs it in again.

### Rate limits

Requests are limited to Deribit's default credits: 20 non-matching engine and 5 matching engine requests a second, and
the lower rates of the methods Deribit limits separately. Subaccounts with more trading volume are allowed more. Every
Exchange instance shares the same limiters, as Deribit counts requests per subaccount, and unauthenticated ones per IP
address.

`public/ticker`, `public/get_order_book` and `public/get_order_book_by_instrument_id` also share a limit of their own,
which Deribit charges on top of the non-matching engine one, so each attempt to send one waits on the non-matching
engine limit and then on theirs, the last wait before the attempt is sent. Deribit documents one request a second
across the three, sustained, with a burst of five, and the limit here is one a second, without the burst.

A request Deribit answers with code 10040, which it sends when it did not process the request, is tried again, up to
five times in all, even when the wrapper moves it to REST between attempts. One whose context is marked by
`request.WithRetryNotAllowed` is sent once. A REST request whose response times out is also sent again if it only reads,
as public methods and private get, list and simulate methods do; Deribit may already have carried out any other, such as
an order, a cancel, a withdrawal or a transfer.

### How to do REST public/private calls

When enabled through configuration, Deribit is available through the `exchange.IBotExchange` interface:

```go
var d exchange.IBotExchange

for i := range bot.Exchanges {
	if bot.Exchanges[i].GetName() == "Deribit" {
		d = bot.Exchanges[i]
	}
}

// Public calls
tick, err := d.UpdateTicker(ctx, pair, asset.Futures)
if err != nil {
	// Handle error
}

book, err := d.UpdateOrderbook(ctx, pair, asset.Futures)
if err != nil {
	// Handle error
}

// Private calls, which need Key and Secret
balances, err := d.UpdateAccountBalances(ctx, asset.Futures)
if err != nil {
	// Handle error
}
```

The rest of the API is available through the package's own methods:

```go
db, ok := d.(*deribit.Exchange)
if !ok {
	// Handle error
}

instruments, err := db.GetInstruments(ctx, &deribit.InstrumentsRequest{
	Currency: currency.BTC,
	Kind:     deribit.KindOption,
})
if err != nil {
	// Handle error
}
```

A method's `XRequest` argument holds its inputs as Go types. Where Deribit takes them in another form, such as times in
Unix milliseconds, the JSON-RPC params the method sends are an exported `XParams` type. `SendHTTPRequest`,
`SendAuthenticatedHTTPRequest` and `SendWebsocketRequest` take either for a request built by hand.

### How to do Websocket public/private calls

Channels are subscribed as the Websocket section describes. `WebsocketAPI()` sends the methods over the websocket's
request connection:

```go
placed, err := db.WebsocketAPI().Buy(ctx, &deribit.OrderRequest{
	InstrumentName: "BTC-PERPETUAL",
	Amount:         10,
	Type:           deribit.OrderTypeLimit,
	Price:          price,
})
if err != nil {
	// Handle error
}
```

## Donations

<img src="../../docs/assets/donate.png" alt="Donate to GoCryptoTrader" hspace="70">

If this framework helped you in any way, or you would like to support the developers working on it, please donate Bitcoin to:

`bc1qk0jareu4jytc0cfrhr5wgshsq8282awpavfahc`
