# GoCryptoTrader Unified API

<img src="../docs/assets/page-logo.png" alt="GoCryptoTrader logo" width="350px" height="350px" hspace="70">

[![Build Status](https://github.com/thrasher-corp/gocryptotrader/actions/workflows/tests.yml/badge.svg?branch=master)](https://github.com/thrasher-corp/gocryptotrader/actions/workflows/tests.yml)
[![Software License](https://img.shields.io/badge/License-MIT-orange.svg?style=flat-square)](https://github.com/thrasher-corp/gocryptotrader/blob/master/LICENSE)
[![GoDoc](https://godoc.org/github.com/thrasher-corp/gocryptotrader?status.svg)](https://godoc.org/github.com/thrasher-corp/gocryptotrader)
[![Coverage Status](https://codecov.io/gh/thrasher-corp/gocryptotrader/graph/badge.svg?token=41784B23TS)](https://codecov.io/gh/thrasher-corp/gocryptotrader)

A cryptocurrency trading bot supporting multiple exchanges written in Golang.

**Please note that this bot is under development and is not ready for production!**

## Community

Join our slack to discuss all things related to GoCryptoTrader! [GoCryptoTrader Slack](https://join.slack.com/t/gocryptotrader/shared_invite/zt-38z8abs3l-gH8AAOk8XND6DP5NfCiG_g)

## Unified API

GoCryptoTrader supports a unified API for dealing with exchanges. Each exchange
has its own wrapper file which maps the exchanges own RESTful endpoints into a
standardised way for bot and standalone application usage.

A full breakdown of all the supported wrapper funcs can be found in the [exchange interface](../exchanges/interfaces.go).
Please note that these change on a regular basis as GoCryptoTrader is undergoing
rapid development.

Each exchange supports public API endpoints which don't require any authentication
(fetching ticker, orderbook, trade data) and also private API endpoints (which
require authentication). Some examples include submitting, cancelling and fetching
open orders). To use the authenticated API endpoints, you'll need to set your API
credentials in either the `config.json` file or when you initialise an exchange in
your application, and also have the appropriate key permissions set for the exchange.
Each exchange has a credentials validator which ensures that the API credentials
supplied meet the requirements to make an authenticated request.

## Public API Ticker Example

```go
    var b bitstamp.Exchange
    b.SetDefaults()
    ticker, err := b.GetCachedTicker(context.Background(), currency.NewBTCUSD(), asset.Spot)
    if err != nil {
        // Handle error
    }
    fmt.Println(ticker.Last)
```

## Private API Submit Order Example

```go
    var b bitstamp.Exchange
    b.SetDefaults()

    // Set default credentials
    b.SetCredentials(&accounts.Credentials{
        Key:        "your_key",
        Secret:     "your_secret",
        ClientID:   "your_clientid",
        PEMKey:     "your_PEM_key",
        SubAccount: "your_specific_subaccount",
    })

    // Set client/strategy/subsystem-specific credentials that will override
    // default credentials by deploying them to the request context.
    ctx := accounts.DeployCredentialsToContext(context.Background(), &accounts.Credentials{
        Key:        "your_key",
        Secret:     "your_secret",
        ClientID:   "your_clientid",
        PEMKey:     "your_PEM_key",
        SubAccount: "your_specific_subaccount",
    })

    o := &order.Submit{
        Exchange:  b.Name, // or method GetName() if exchange.IBotInterface
        Pair:      currency.NewBTCUSD(),
        Side:      order.Sell,
        Type:      order.Limit,
        Price:     1000000,
        Amount:    0.1,
        AssetType: asset.Spot,
    }

    // Context will be intercepted when sending an authenticated HTTP request.
    resp, err := b.SubmitOrder(ctx, o)
    if err != nil {
        // Handle error
    }
    fmt.Println(resp.OrderID)
```

## Managed websocket authentication recovery

Managed connections retry failed private login and connection attempts without
reconnecting healthy public streams. A failed login remains visible through
`CanUseAuthenticatedEndpoints`; it does not permanently disable future attempts.

Use `SetAuthenticatedWebsocketSupport(false)` to disable authenticated websocket
access deliberately, including after credential validation fails.
`SetCanUseAuthenticatedEndpoints` records runtime login status separately from
that permission. Managed connections recompute readiness from the configured permission
and pending login retries during connection, channel refresh and authentication retry.
A refresh can therefore change readiness without a login. During connection and retry,
runtime availability stays false while authentication is pending,
even if a callback reports success before returning. Connectors use
`CanAttemptAuthentication` for permission to log in; subscription generators use
`CanGenerateAuthenticatedSubscriptions` to include eligible private channels.
Neither eligibility check indicates that authenticated requests are ready to send.

Some setups mark individual channels as private without setting `Authenticated`
or `AuthenticatedOnly`. If a socket carrying only private channels fails to open
during connection, healthy streams stay connected and authenticated requests
wait for recovery. During an incremental channel refresh, the monitor retries
the missing channels while existing authenticated routes remain available.

During recovery, once all required sockets have logged in, the monitor keeps
retrying refused channels without blocking authenticated requests. On private
setups without an `Authenticate` callback, any error the subscriber returns, not
only a refused signature, keeps an existing authentication retry pending.

A private subscription generator can return `ErrSubscriptionDeferred` with an empty
list while a subscription prerequisite is unavailable. The monitor retries generation
without changing readiness for other authenticated routes.

Channel refreshes apply public subscription changes to mixed setups awaiting recovery.
Private subscriptions require successful authentication. A request-only setup awaiting
login has no channels to refresh and contributes no authentication error to the flush.
With authenticated support disabled, an incremental refresh closes sockets for setups
marked `Authenticated` or `AuthenticatedOnly` even if an earlier setup fails.
After authentication succeeds, the manager regenerates its current subscriptions
so that recovery does not restore channels removed while authentication was down.
