# GoCryptoTrader package Bingx

<img src="../../common/gctlogo.png" alt="GoCryptoTrader logo" width="350px" height="350px" hspace="70">

[![Build Status](https://github.com/thrasher-corp/gocryptotrader/actions/workflows/tests.yml/badge.svg?branch=master)](https://github.com/thrasher-corp/gocryptotrader/actions/workflows/tests.yml)
[![Software License](https://img.shields.io/badge/License-MIT-orange.svg?style=flat-square)](https://github.com/thrasher-corp/gocryptotrader/blob/master/LICENSE)
[![GoDoc](https://godoc.org/github.com/thrasher-corp/gocryptotrader?status.svg)](https://godoc.org/github.com/thrasher-corp/gocryptotrader/exchanges/bingx)
[![Coverage Status](https://codecov.io/gh/thrasher-corp/gocryptotrader/graph/badge.svg?token=41784B23TS)](https://codecov.io/gh/thrasher-corp/gocryptotrader)

This bingx package is part of the GoCryptoTrader codebase.

## This is still in active development

You can track ideas, planned features and what's in progress on our [GoCryptoTrader Kanban board](https://github.com/orgs/thrasher-corp/projects/3).

Join our slack to discuss all things related to GoCryptoTrader! [GoCryptoTrader Slack](https://join.slack.com/t/gocryptotrader/shared_invite/zt-38z8abs3l-gH8AAOk8XND6DP5NfCiG_g)

## BingX Exchange

### Current Features

+ Spot, USDT-M perpetual futures (`usdtmarginedfutures`), USDC-M perpetual futures (`usdcmarginedfutures`) and coin-M
  perpetual futures (`coinmarginedfutures`). BingX serves its USDT- and USDC-settled perpetuals through one API, so
  USDC-M behaves as USDT-M does below and shares its websocket connections, position mode and multi-assets mode; USDC-M
  holds the perpetual account's USDC balance, and USDT-M its other balances
+ REST market data: tickers, order books, recent and historical trades, candles, mark price candles, funding rates,
  open interest, contract details, trading rules and non-crypto trading sessions
+ Websocket market data: tickers, trades, candles and order books, with last price, book ticker and mark price channels
+ Account balances, positions, fund flows and commission rates, and account order and balance streams
+ Orders on every asset, with batch orders, cancel-replace, countdown cancellation, OCO orders on spot and TWAP orders,
  position closing and reversal, leverage, margin type, position mode and multi-assets mode on USDT-M and USDC-M
+ Deposits, withdrawals, transfers between accounts and sub-account management
+ Agent, copy trading, dual-currency wealth products, signals and platform activities

### How to enable

+ [Enable via configuration](../../config/README.md#enable-exchange-via-config-example)

### Subscriptions

Default subscriptions, for each enabled asset:

+ Ticker
+ All trades
+ Candles, one minute
+ Orderbook, 50 levels: each push is a complete snapshot of the top of the book; 5, 10, 20, 50 and 100 levels are
  accepted
+ My orders and my account, when authenticated websocket support is enabled

The `lastPrice` and `bookTicker` channels, and `markPrice` for perpetuals, can be subscribed as exchange-specific
channels. BingX allows 200 topics on a connection, and further topics open further connections. A subscription or
unsubscription BingX leaves unanswered retires its connection, as BingX may still hold the topic, and the websocket
reconnects and subscribes to what is wanted.

Account streams connect with a listen key, which is created through REST, extended every 30 minutes and never deleted,
as other clients of the account may use it. While listen key requests are failing the public streams connect without
the account streams, which follow once a key is available. Credentials BingX refuses turn authenticated websocket
support off. Perpetual balance events give the wallet balance but leave out the available and held margin, so a
tracked account connection asks for a REST refresh of the enabled assets whose balances an event reports, and whenever
a perpetual account connection comes up it asks for the current balances of each enabled asset it streams, to bring
them up to date after any time it was down. The USDT-M account connection carries USDC-M's events too, whichever of
the two is enabled; a disabled asset's balances are not refreshed and its order updates are not relayed, though a
balance request or an order update that passed its check before the asset was disabled can still store its reply or be
relayed, and its wallet balance and position events are still relayed. A subscription flush that generates the account
subscriptions, as one does while authenticated websocket use is possible with valid credentials and no listen key
wait, asks for a refresh of the enabled assets' balances on each perpetual account connection streaming them, which
covers assets enabled again.

The spot and coin-M candle streams follow UTC+8 periods for intervals of six hours and longer, while the candles
`GetHistoricCandles` and `GetHistoricCandlesExtended` fetch follow UTC periods.

### Orders

+ Spot market buys spend `QuoteAmount`, and other spot orders trade `Amount`, or `QuoteAmount` for a limit order
  without one.
+ Coin-M orders trade contracts: `Amount` is a contract count, and order books and tickers count contracts too.
+ BingX takes a USDT-M order without a position side as one on the long side and asks each coin-M order for one, so
  every perpetual order `SubmitOrder` places carries one. USDT-M orders follow the account's position mode: one-way mode
  trades the single position, with `ReduceOnly` as given, and hedge mode trades the position the order opens, or with
  `ReduceOnly` the one it closes. BingX has no coin-M position mode query, so coin-M orders use hedge mode sides until
  BingX refuses one for its position side; the order is then placed once more for the other mode, which later orders
  follow. Coin-M orders have no reduce only flag, so a `ReduceOnly` coin-M order is refused in one-way mode. BingX does
  not use its reduce only flag in hedge mode, so an order looked up, listed or streamed also reports `ReduceOnly` when
  it sells on the long side or buys on the short side, unless its type is `TRIGGER_REVERSE_MARKET`, a planned reverse,
  which opens the other side too.
+ USDT-M orders take a `ClientOrderID` only as limit or market orders, as BingX documents, so a USDT-M order of another
  type carrying one is refused before anything is sent.
+ The orders `SubmitOrder` places take no slippage tolerance or end time, limit and market ones take no trigger price,
  and perpetual sell stops and buy take profits trigger only as the price falls. It refuses an order given one of these
  settings, or a `StopUp` direction for such a stop or take profit, and `ModifyOrder` a `SlippageTolerance`, before
  anything is sent.
+ Orders carry no margin type: a perpetual order takes its symbol's, which `SetMarginType` sets. `SubmitOrder` refuses a
  `MarginType` other than unset, or `NoMargin` on spot, and a `ReduceOnly` spot order, before anything is sent. Neither
  `SubmitOrder` nor `ModifyOrder` places a take profit, stop loss or stop entry from `RiskManagementModes`, so both
  refuse `RiskManagementModes` setting any value, and a spot `TriggerPriceType` other than the last price, which spot
  stop orders trigger on, before anything is sent; a USDT-M replacement keeps the take profit and stop loss attached to
  the order it replaces.
+ `ModifyOrder` takes `Amount` as the order's desired total quantity, as the order manager fills it in. A USDT-M limit
  order whose amount alone is reduced is amended in place. Other USDT-M orders and spot orders are cancelled, and a
  replacement for the desired total is placed only once the order is closed; its order ID is returned. A replacement
  takes its client order ID only from `NewClientOrderID` and is sized in the base currency, so a spot order placed by
  quote amount is replaced for a base quantity, the desired total or else the quantity its lookup reports. Only an order
  that has executed none of its quantity is replaced, as the order manager keeps the executed quantity and fee of the
  order it modifies on the replacement: one its lookup shows partly executed is refused before anything is cancelled,
  and one its cancellation shows executed places nothing and returns an error saying the order was cancelled. The
  cancellation is sent once, and one that fails is checked by looking the order up again. A cancellation that was
  refused shows it cancelled nothing, whether BingX refused it with an error code, an HTTP 4xx status without one turned
  it away, as a firewall or rate limit page does, or it was never sent, as when the rate limiter refuses a wait past the
  context's deadline: a filled order returns an error saying it executed, one closed otherwise an error saying it is no
  longer open, and any other the cancellation's error, each placing nothing. A cancellation without an answer showing
  its outcome, such as one that timed out, one answered with an HTTP 5xx status without an error code, such as a gateway
  timeout, or one BingX answered with an error reporting a busy, internal or network failure, such as 109500, may have
  cancelled the order, so an order closed without executing any of its quantity is replaced, one closed after executing
  any returns an error saying it executed, and any other an error saying the outcome is unknown, as the cancellation may
  still land. A failed lookup returns both errors. Modifications of one order run one at a time, whether they name it by
  its order ID or its client order ID, so one made while another replaces the order finds it closed. A
  `NewClientOrderID` another order used may still be refused after the cancellation. A negative, NaN or infinite price
  or trigger price, an order its lookup shows closed, of another pair or of a type GCT lacks, such as
  `TRIGGER_REVERSE_MARKET`, a replacement's `NewClientOrderID` that is the order's own or not in BingX's format, any for
  a USDT-M order other than a limit or market order, a guaranteed stop loss triggered by any price but the last, a
  trailing stop left with neither a distance nor a `priceRate`, a replacement whose limit price or quantity the steps
  loaded for its pair truncate to zero, unless it is a guaranteed stop's quantity, and one outside the quantity limits
  loaded for its pair or, at a limit price, the value limits, unless it closes a position or is a guaranteed stop, are
  refused before anything is cancelled, as is a modification changing nothing the order's type takes: a price or trigger
  price its type does not take, or an amount for a USDT-M guaranteed stop, whose quantity BingX ignores, is left out,
  and a time in force counts only for an order whose lookup shows one, as the order manager hands every modification the
  time in force it stored. BingX truncates the amount and limit price an order is placed with to the pair's steps, so a
  raise too small for the loaded steps to alter the order's own changes nothing. USDT-M lookups show whether an order is
  post-only, and any other open limit order is GTC, while spot lookups show neither, so a replacement takes the
  modification's time in force, or else the one its lookup shows, or else BingX's default. A USDT-M replacement of an
  order that triggers or trails triggers on the modification's `TriggerPriceType` when it names one other than the last
  price, and on the order's otherwise. Coin-M orders cannot be modified.
+ `CancelAllOrders` cancels every open order of the pair, or of every symbol without one. BingX's perpetual cancel-all
  takes no settlement currency, so without a pair USDT-M and USDC-M cancel their own orders by order ID, as
  `GetActiveOrders` reports them. With a `Side` or `Type` it cancels, by order ID, the open orders `GetActiveOrders`
  reports with that side and type. BingX cancels by neither time in force nor margin type, so a `TimeInForce`, or a
  `MarginType` other than `NoMargin` on spot, is refused before anything is sent.
+ `GetHistoricTrades` is supported for spot only: BingX's USDT-M trade endpoints, which serve USDC-M too, return at
  most their latest 1000 trades, and coin-M has no trade endpoints.
+ `GetFeeByType` uses the account's commission rates when credentials are set, and BingX's standard spot rate otherwise.

### Not supported

+ Fiat withdrawals
+ The fund flow export, which BingX returns as a spreadsheet file
+ Standard contracts, which BingX's API can read but not trade

## Donations

<img src="../../docs/assets/donate.png" alt="Donate to GoCryptoTrader" hspace="70">

If this framework helped you in any way, or you would like to support the developers working on it, please donate Bitcoin to:

`bc1qk0jareu4jytc0cfrhr5wgshsq8282awpavfahc`
