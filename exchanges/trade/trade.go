package trade

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"
	"uuid"

	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/database"
	tradesql "github.com/thrasher-corp/gocryptotrader/database/repository/trade"
	"github.com/thrasher-corp/gocryptotrader/exchange/stream"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/log"
)

// errInvalidTradeID is returned when a stored trade ID cannot be parsed as a UUID
var errInvalidTradeID = errors.New("invalid trade ID")

// setup creates the trade processor if trading is supported
func (p *Processor) setup(wg *sync.WaitGroup) {
	p.mutex.Lock()
	p.bufferProcessorInterval = BufferProcessorIntervalTime
	p.mutex.Unlock()
	go p.Run(wg)
}

// Setup configures necessary fields to the `Trade` structure that govern trade data
// processing.
func (t *Trade) Setup(tradeFeedEnabled bool, c *stream.Relay) {
	t.dataHandler = c
	t.tradeFeedEnabled = tradeFeedEnabled
}

// Update processes trade data, either by saving it or routing it through
// the data channel.
func (t *Trade) Update(save bool, data ...Data) error {
	ctx := context.TODO()
	if len(data) == 0 {
		// nothing to do
		return nil
	}

	if t.tradeFeedEnabled {
		if err := t.dataHandler.Send(ctx, data); err != nil {
			return err
		}
	}

	if save {
		if err := AddTradesToBuffer(data...); err != nil {
			return err
		}
	}

	return nil
}

// AddTradesToBuffer will push trade data onto the buffer
func AddTradesToBuffer(data ...Data) error {
	cfg := database.DB.GetConfig()
	if database.DB == nil || cfg == nil || !cfg.Enabled {
		return nil
	}
	if len(data) == 0 {
		return nil
	}
	if !processor.started.Load() {
		var wg sync.WaitGroup
		wg.Add(1)
		processor.setup(&wg)
		wg.Wait()
	}
	validDatas := make([]Data, 0, len(data))
	var errs error
	for i := range data {
		// A spread or combo is priced from its legs' prices, so zero and negative prices are real; any other negative
		// price marks a sell
		multiLeg := data[i].AssetType.IsMultiLeg()
		if (data[i].Price == 0 && !multiLeg) ||
			data[i].Amount == 0 ||
			data[i].CurrencyPair.IsEmpty() ||
			data[i].Exchange == "" ||
			data[i].Timestamp.IsZero() {
			errs = common.AppendError(errs, fmt.Errorf("%v received invalid trade data: %+v", data[i].Exchange, data[i]))
			continue
		}

		if data[i].Price < 0 && !multiLeg {
			data[i].Price *= -1
			data[i].Side = order.Sell
		}
		if data[i].Amount < 0 {
			data[i].Amount *= -1
			data[i].Side = order.Sell
		}
		if data[i].Side == order.Bid {
			data[i].Side = order.Buy
		}
		if data[i].Side == order.Ask {
			data[i].Side = order.Sell
		}
		data[i].ID = uuid.NewV4()
		validDatas = append(validDatas, data[i])
	}
	processor.mutex.Lock()
	processor.buffer = append(processor.buffer, validDatas...)
	processor.mutex.Unlock()
	return errs
}

// BufferedTrades returns a copy of the trades waiting to be saved to the
// database
func BufferedTrades() []Data {
	processor.mutex.Lock()
	defer processor.mutex.Unlock()
	return slices.Clone(processor.buffer)
}

// Run will save trade data to the database in batches
func (p *Processor) Run(wg *sync.WaitGroup) {
	if !p.started.CompareAndSwap(false, true) {
		wg.Done()
		log.Errorln(log.Trade, "trade processor already started")
		return
	}
	wg.Done()
	defer func() {
		p.started.CompareAndSwap(true, false)
	}()
	p.mutex.Lock()
	ticker := time.NewTicker(p.bufferProcessorInterval)
	p.mutex.Unlock()
	for {
		<-ticker.C
		p.mutex.Lock()
		bufferCopy := slices.Clone(p.buffer)
		p.buffer = nil
		p.mutex.Unlock()
		if len(bufferCopy) == 0 {
			ticker.Stop()
			return
		}
		err := SaveTradesToDatabase(bufferCopy...)
		if err != nil {
			log.Errorln(log.Trade, err)
		}
	}
}

// SaveTradesToDatabase converts trades and saves results to database
func SaveTradesToDatabase(trades ...Data) error {
	return tradesql.Insert(tradeToSQLData(trades...)...)
}

// GetTradesInRange calls db function to return trades in range
// to minimise tradesql package usage
func GetTradesInRange(exchangeName, assetType, base, quote string, startDate, endDate time.Time) ([]Data, error) {
	if exchangeName == "" || assetType == "" || base == "" || quote == "" || startDate.IsZero() || endDate.IsZero() {
		return nil, errors.New("invalid arguments received")
	}
	if !database.DB.IsConnected() {
		return nil, fmt.Errorf("cannot process trades in range %s-%s as %w", startDate, endDate, database.ErrDatabaseNotConnected)
	}
	results, err := tradesql.GetInRange(exchangeName, assetType, base, quote, startDate, endDate)
	if err != nil {
		return nil, err
	}
	return SQLDataToTrade(results...)
}

// HasTradesInRanges Creates an executes an SQL query to verify if a trade exists within a timeframe
func HasTradesInRanges(exchangeName, assetType, base, quote string, rangeHolder *kline.IntervalRangeHolder) error {
	if exchangeName == "" || assetType == "" || base == "" || quote == "" {
		return errors.New("invalid arguments received")
	}
	return tradesql.VerifyTradeInIntervals(exchangeName, assetType, base, quote, rangeHolder)
}

func tradeToSQLData(trades ...Data) []tradesql.Data {
	SortByDate(trades)
	results := make([]tradesql.Data, len(trades))
	for i := range trades {
		results[i] = tradesql.Data{
			ID:        uuid.NewV4().String(),
			Timestamp: trades[i].Timestamp,
			Exchange:  trades[i].Exchange,
			Base:      trades[i].CurrencyPair.Base.String(),
			Quote:     trades[i].CurrencyPair.Quote.String(),
			AssetType: trades[i].AssetType.String(),
			Price:     trades[i].Price,
			Amount:    trades[i].Amount,
			Side:      trades[i].Side.String(),
			TID:       trades[i].TID,
		}
	}
	return results
}

// SQLDataToTrade converts sql data to glorious trade data
func SQLDataToTrade(dbTrades ...tradesql.Data) ([]Data, error) {
	result := make([]Data, len(dbTrades))
	for i := range dbTrades {
		cp, err := currency.NewPairFromStrings(dbTrades[i].Base, dbTrades[i].Quote)
		if err != nil {
			return nil, err
		}
		a, err := asset.New(dbTrades[i].AssetType)
		if err != nil {
			return nil, err
		}
		s, err := order.StringToOrderSide(dbTrades[i].Side)
		if err != nil {
			return nil, err
		}
		id, err := uuid.Parse(dbTrades[i].ID)
		if err != nil {
			return nil, fmt.Errorf("%w %q: %w", errInvalidTradeID, dbTrades[i].ID, err)
		}
		result[i] = Data{
			ID:           id,
			Timestamp:    dbTrades[i].Timestamp.UTC(),
			Exchange:     dbTrades[i].Exchange,
			CurrencyPair: cp.Upper(),
			AssetType:    a,
			Price:        dbTrades[i].Price,
			Amount:       dbTrades[i].Amount,
			Side:         s,
		}
	}
	return result, nil
}

// ConvertTradesToCandles turns trade data into kline.Items
func ConvertTradesToCandles(interval kline.Interval, trades ...Data) (*kline.Item, error) {
	if len(trades) == 0 {
		return nil, ErrNoTradesSupplied
	}
	groupedData := groupTradesToInterval(interval, trades...)
	candles := kline.Item{
		Exchange: trades[0].Exchange,
		Pair:     trades[0].CurrencyPair,
		Asset:    trades[0].AssetType,
		Interval: interval,
	}
	for k, v := range groupedData {
		candles.Candles = append(candles.Candles, classifyOHLCV(time.Unix(k, 0), v...))
	}
	candles.SortCandlesByTimestamp(false)

	return &candles, nil
}

func groupTradesToInterval(interval kline.Interval, times ...Data) map[int64][]Data {
	groupedData := make(map[int64][]Data)
	for i := range times {
		nearestInterval := getNearestInterval(times[i].Timestamp, interval)
		groupedData[nearestInterval] = append(
			groupedData[nearestInterval],
			times[i],
		)
	}
	return groupedData
}

func getNearestInterval(t time.Time, interval kline.Interval) int64 {
	return t.Truncate(interval.Duration()).Unix()
}

func classifyOHLCV(t time.Time, datas ...Data) (c kline.Candle) {
	SortByDate(datas)
	for i := range datas {
		// As in AddTradesToBuffer, only a multi-leg price is really negative; any other negative price marks a sell
		if datas[i].Price < 0 && !datas[i].AssetType.IsMultiLeg() {
			datas[i].Price *= -1
		}
		if datas[i].Amount < 0 {
			datas[i].Amount *= -1
		}
		if i == 0 || datas[i].Price < c.Low {
			c.Low = datas[i].Price
		}
		if i == 0 || datas[i].Price > c.High {
			c.High = datas[i].Price
		}
		c.Volume += datas[i].Amount
	}
	c.Open = datas[0].Price
	c.Close = datas[len(datas)-1].Price
	c.Time = t
	return c
}

// FilterTradesByTime removes any trades that are not between the start
// and end times
func FilterTradesByTime(trades []Data, startTime, endTime time.Time) []Data {
	if startTime.IsZero() || endTime.IsZero() {
		// can't filter without boundaries
		return trades
	}
	var filteredTrades []Data
	for i := range trades {
		if trades[i].Timestamp.After(startTime) && trades[i].Timestamp.Before(endTime) {
			filteredTrades = append(filteredTrades, trades[i])
		}
	}

	return filteredTrades
}

// SortByDate sorts trades by date ascending
func SortByDate(t []Data) {
	slices.SortFunc(t, func(a, b Data) int { return a.Timestamp.Compare(b.Timestamp) })
}
