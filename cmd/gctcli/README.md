# GoCryptoTrader gRPC client

<img src="../../docs/assets/page-logo.png" alt="GoCryptoTrader logo" width="350px" height="350px" hspace="70">

[![Build Status](https://github.com/thrasher-corp/gocryptotrader/actions/workflows/tests.yml/badge.svg?branch=master)](https://github.com/thrasher-corp/gocryptotrader/actions/workflows/tests.yml)
[![Software License](https://img.shields.io/badge/License-MIT-orange.svg?style=flat-square)](https://github.com/thrasher-corp/gocryptotrader/blob/master/LICENSE)
[![GoDoc](https://godoc.org/github.com/thrasher-corp/gocryptotrader?status.svg)](https://godoc.org/github.com/thrasher-corp/gocryptotrader/cmd/gctcli)
[![Coverage Status](https://codecov.io/gh/thrasher-corp/gocryptotrader/graph/badge.svg?token=41784B23TS)](https://codecov.io/gh/thrasher-corp/gocryptotrader)

A cryptocurrency trading bot supporting multiple exchanges written in Golang.

**Please note that this bot is under development and is not ready for production!**

## Community

Join our slack to discuss all things related to GoCryptoTrader! [GoCryptoTrader Slack](https://join.slack.com/t/gocryptotrader/shared_invite/zt-38z8abs3l-gH8AAOk8XND6DP5NfCiG_g)

## Background

GoCryptoTrader utilises gRPC for client/server interaction. Authentication is done
by a self signed ML-DSA-87 TLS cert naming localhost and the machine's host name, and also
through basic authorisation specified by the users config file. Clients need TLS 1.3 with
ML-DSA-87 support, which Go 1.27 provides, to connect with that cert. At start-up
GoCryptoTrader replaces the P-256 cert an earlier release generated under the machine's
current host name, so copy the new `cert.pem` to any remote clients. To serve clients without
ML-DSA-87 support, replace `cert.pem` and `key.pem` with your own self signed ECDSA P-256 or
RSA-2048 pair for an organisation other than `gocryptotrader`, covering the names clients connect
to and, for the JSON proxy, the gRPC listen address's host (`localhost` when it names none),
then copy that `cert.pem` to the clients. GoCryptoTrader keeps that pair until it expires, and
generates an ML-DSA-87 pair in its place at the first start-up after that. If the cert is not
signed with ML-DSA-87, as with an earlier release's P-256 cert generated under another host name,
GoCryptoTrader warns at start-up and gctcli before it sends a request. To replace such a cert,
remove `cert.pem` and `key.pem`, restart GoCryptoTrader and copy the new `cert.pem` to any remote
clients.

## Usage

GoCryptoTrader must be running with gRPC enabled in order to use the client features.

```bash
go build or go run .
```

For a full list of commands, you can run `gctcli --help`. Alternatively, you can also
visit our [GoCryptoTrader API reference](https://api.gocryptotrader.app/).
Run `gctcli <command> --help` to see a command's flags, with required flags
marked. Set boolean flags with `=`, for example
`gctcli getexchanges --enabled=false`.

Supply command parameters as named flags. Positional arguments are rejected for
all commands and subcommands.

```bash
gctcli getticker --exchange Binance --pair BTC-USDT --asset spot
```

Global options are separate from command parameters. Place global options, such
as `--rpchost`, before the command name:

```bash
gctcli --rpchost localhost:9052 getticker --exchange Binance --pair BTC-USDT --asset spot

# Rejected: positional command arguments
gctcli --rpchost localhost:9052 getticker --exchange Binance BTC-USDT spot
```

## Autocomplete

Bash/ZSH autocomplete entries are available in the [contrib directory](../../contrib).
