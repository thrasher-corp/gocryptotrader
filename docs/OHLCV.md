# GoCryptoTrader OHLCV support

<img src="../docs/assets/page-logo.png" alt="GoCryptoTrader logo" width="350px" height="350px" hspace="70">

[![Build Status](https://github.com/thrasher-corp/gocryptotrader/actions/workflows/tests.yml/badge.svg?branch=master)](https://github.com/thrasher-corp/gocryptotrader/actions/workflows/tests.yml)
[![Software License](https://img.shields.io/badge/License-MIT-orange.svg?style=flat-square)](https://github.com/thrasher-corp/gocryptotrader/blob/master/LICENSE)
[![GoDoc](https://godoc.org/github.com/thrasher-corp/gocryptotrader?status.svg)](https://godoc.org/github.com/thrasher-corp/gocryptotrader/exchanges)
[![Coverage Status](https://codecov.io/gh/thrasher-corp/gocryptotrader/graph/badge.svg?token=41784B23TS)](https://codecov.io/gh/thrasher-corp/gocryptotrader)

This exchanges package is part of the GoCryptoTrader codebase.

## This is still in active development

You can track ideas, planned features and what's in progress on our [GoCryptoTrader Kanban board](https://github.com/orgs/thrasher-corp/projects/3).

Join our slack to discuss all things related to GoCryptoTrader! [GoCryptoTrader Slack](https://join.slack.com/t/gocryptotrader/shared_invite/zt-38z8abs3l-gH8AAOk8XND6DP5NfCiG_g)

## Wrapper Methods

Candle retrieval is handled by two methods

GetHistoricCandles which makes a single request to the exchange and follows all exchange limitations

```go
func (b *base) GetHistoricCandles(ctx context.Context, pair currency.Pair, a asset.Item, interval kline.Interval, start, end time.Time) (*kline.Item, error) {
    return nil, common.ErrFunctionNotSupported
}
```

GetHistoricCandlesExtended that will make multiple requests to an exchange if the requested periods are outside exchange limits

```go
func (b *base) GetHistoricCandlesExtended(ctx context.Context, pair currency.Pair, a asset.Item, interval kline.Interval, start, end time.Time) (*kline.Item, error) {
    return nil, common.ErrFunctionNotSupported
}
```

both methods return kline.Item{}

```go
// Item holds all the relevant information for internal kline elements
type Item struct {
    Exchange string
    Pair     currency.Pair
    Asset    asset.Item
    Interval Interval
    Candles  []Candle
}

// Candle holds historic rate information.
type Candle struct {
    Time   time.Time
    Open   float64
    High   float64
    Low    float64
    Close  float64
    Volume float64
}
```

### DBSeed helper

A helper tool [cmd/dbseed](../cmd/dbseed/README.md) has been created for assisting with candle data migration

## Import hourly candles into the backtester

The [CSV reader](../backtester/data/kline/csv/csv.go) expects `timestamp,volume,open,high,low,close` without a header. Use the candle start in Unix seconds and volume in the base currency (BTC for BTC/USDT). Putting volume last can silently shift all five numeric fields.

Save the synthetic spot candles below as `candles.json`. For real data, check that the export covers your time range and adapt the script to its field names, timestamp format, volume units and way of marking unfinished candles.

```json
{
  "data": {
    "candles": [
      {"bar_start_at": "2025-01-01T02:00:00Z", "open": "103", "high": "105", "low": "102", "close": "104", "volume": "1", "provisional": true},
      {"bar_start_at": "2025-01-01T01:00:00Z", "open": "102", "high": "104", "low": "101", "close": "103", "volume": "3.25"},
      {"bar_start_at": "2025-01-01T00:00:00Z", "open": "100", "high": "103", "low": "99", "close": "102", "volume": "2.5"}
    ]
  }
}
```

Run this Python 3.8+ example in the same directory. It skips provisional bars and checks for gaps and duplicate hours before creating a new file.

```python
import csv
import json
import math
from datetime import datetime

with open("candles.json", encoding="utf-8") as source:
    bars = json.load(source)["data"]["candles"]

rows = []
for bar in bars:
    if bar.get("provisional"):
        continue
    start = datetime.fromisoformat(bar["bar_start_at"].replace("Z", "+00:00"))
    if start.tzinfo is None:
        raise ValueError("Missing UTC offset")
    seconds = start.timestamp()
    if seconds % 3600 or not -(2**31) <= seconds < 2**31:
        raise ValueError("Expected an hourly timestamp within the CSV reader's int32 range")
    values = [bar[key] for key in ("volume", "open", "high", "low", "close")]
    if not all(math.isfinite(float(value)) for value in values):
        raise ValueError("Expected finite prices and volume")
    rows.append([int(seconds), *values])

rows.sort()
if not rows or any(b[0] - a[0] != 3600 for a, b in zip(rows, rows[1:])):
    raise ValueError("Expected a non-empty series of consecutive hourly candles")

with open("candles.csv", "x", newline="") as output:
    csv.writer(output).writerows(rows)
```

The example produces these rows in `candles.csv`.

```csv
1735689600,2.5,100,103,99,102
1735693200,3.25,102,104,101,103
```

Start with [dca-csv-candles.strat](../backtester/config/strategyexamples/dca-csv-candles.strat), which reads Binance BTC/USDT `spot` candles. In its [data settings](../backtester/config/README.md#datasettings), set `csv-data.full-path` to the absolute path of `candles.csv` and `interval` to `3600000000000` (one hour in nanoseconds). For other files, match the exchange, pair and asset to the data. The backtester does not support perpetual futures yet.

Run the strategy from the `backtester` directory.

```console
go run . -singlerunstrategypath config/strategyexamples/dca-csv-candles.strat
```

## Exchange status

| Exchange       | Supported   |
|----------------|-------------|
| Binance.US  | Y     |
| Binance        | Y           |
| Bitfinex       | Y           |
| Bitflyer       |             |
| Bithumb        | Y           |
| Bitstamp       | Y           |
| BTC Markets    | Y           |
| BTSE           | Y           |
| Bybit          | Y           |
| Coinbase Pro   | Y           |
| Coinut         |             |
| Cryptodotcom   | Y           |
| Deribit        | Y            |
| Gate           | Y           |
| Gemini         |             |
| HitBTC         | Y           |
| HTX            | Y           |
| Kraken         | Y           |
| Kucoin         | Y           |
| lBank          | Y           |
| MEXC           | Y           |
| Okx            | Y           |
| Poloniex       | Y           |
| Yobit          |             |
