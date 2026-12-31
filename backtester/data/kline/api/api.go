package api

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/thrasher-corp/gocryptotrader/backtester/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/trade"
)

// LoadData retrieves data from a GoCryptoTrader exchange wrapper which calls the exchange's API
func LoadData(ctx context.Context, dataType int64, startDate, endDate time.Time, interval time.Duration, exch exchange.IBotExchange, fPair currency.Pair, a asset.Item) (*kline.Item, error) {
	var candles *kline.Item
	var err error
	switch dataType {
	case common.DataCandle:
		candles, err = exch.GetHistoricCandlesExtended(ctx,
			fPair,
			a,
			kline.Interval(interval),
			startDate,
			endDate)
		if err != nil {
			return nil, fmt.Errorf("could not retrieve candle data for %v %v %v: %w", exch.GetName(), a, fPair, err)
		}
	case common.DataTrade:
		var trades []trade.Data
		trades, err = exch.GetHistoricTrades(ctx,
			fPair,
			a,
			startDate,
			endDate)
		if err != nil {
			return nil, fmt.Errorf("could not retrieve trade data for %v %v %v: %w", exch.GetName(), a, fPair, err)
		}

		// A trade at the start date counts, while one at the end date belongs to the next candle
		trades = slices.DeleteFunc(trades, func(t trade.Data) bool {
			return t.Timestamp.Before(startDate) || !t.Timestamp.Before(endDate)
		})
		candles, err = trade.ConvertTradesToCandles(kline.Interval(interval), trades...)
		if err != nil {
			return nil, fmt.Errorf("could not convert trade data to candles for %v %v %v: %w", exch.GetName(), a, fPair, err)
		}
	default:
		return nil, fmt.Errorf("could not retrieve data for %v %v %v, %w", exch.GetName(), a, fPair, common.ErrInvalidDataType)
	}
	candles.Exchange = strings.ToLower(candles.Exchange)
	return candles, nil
}
