# GoCryptoTrader gRPC Service

<img src="../docs/assets/page-logo.png" alt="GoCryptoTrader logo" width="350px" height="350px" hspace="70">

[![Build Status](https://github.com/thrasher-corp/gocryptotrader/actions/workflows/tests.yml/badge.svg?branch=master)](https://github.com/thrasher-corp/gocryptotrader/actions/workflows/tests.yml)
[![Software License](https://img.shields.io/badge/License-MIT-orange.svg?style=flat-square)](https://github.com/thrasher-corp/gocryptotrader/blob/master/LICENSE)
[![GoDoc](https://godoc.org/github.com/thrasher-corp/gocryptotrader?status.svg)](https://godoc.org/github.com/thrasher-corp/gocryptotrader/gctrpc)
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

GoCryptoTrader also supports a gRPC JSON proxy service for applications which can
be toggled on or off depending on the users preference.

## Installation

GoCryptoTrader requires a local installation of the Google protocol buffers
compiler `protoc` v3.0.0 or above. Please install this via your local package
manager or by downloading one of the releases from the official repository:

[protoc releases](https://github.com/protocolbuffers/protobuf/releases)

Then use `go install` to download the following packages:

```bash
go install \
    github.com/grpc-ecosystem/grpc-gateway/v2/protoc-gen-grpc-gateway \
    github.com/grpc-ecosystem/grpc-gateway/v2/protoc-gen-openapiv2 \
    google.golang.org/protobuf/cmd/protoc-gen-go \
    google.golang.org/grpc/cmd/protoc-gen-go-grpc
```

This will place the following binaries in your `$GOBIN`;

* `protoc-gen-grpc-gateway`
* `protoc-gen-openapiv2`
* `protoc-gen-go`
* `protoc-gen-go-grpc`

Make sure that your `$GOBIN` is in your `$PATH`.

### Linux / macOS / Windows

GoCryptoTrader requires a local installation of the `buf` cli tool that tries to make Protobuf handling more easier and reliable,
after [installation](https://docs.buf.build/installation) you'll need to run:

```shell
buf mod update
```

After previous command, make necessary changes to the `rpc.proto` spec file and run the generation command:

```shell
buf generate
```

If any changes were made, ensure that the `rpc.proto` file is formatted correctly by using `buf format -w`
