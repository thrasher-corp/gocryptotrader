package ticker

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"uuid"

	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/common/key"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/dispatch"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/log"
)

// Public errors
var (
	ErrTickerNotFound = errors.New("no ticker found")
	ErrBidEqualsAsk   = errors.New("bid equals ask this is a crossed or locked market")
)

var (
	errInvalidTicker     = errors.New("invalid ticker")
	errNilTickerPrice    = errors.New("ticker price is nil")
	errPairNotSet        = errors.New("ticker currency pair not set")
	errAssetTypeNotSet   = errors.New("ticker asset type not set")
	errBidGreaterThanAsk = errors.New("bid greater than ask this is a crossed or locked market")
	errExchangeNotFound  = errors.New("exchange not found")
)

func init() {
	service = new(Service)
	service.Tickers = make(map[key.ExchangeAssetPair]*Ticker)
	service.Exchange = make(map[string]uuid.UUID)
	service.mux = dispatch.GetNewMux(nil)
}

// SubscribeTicker subscribes to a ticker and returns a communication channel to
// stream new ticker updates
func SubscribeTicker(exchange string, p currency.Pair, a asset.Item) (dispatch.Pipe, error) {
	exchange = strings.ToLower(exchange)
	service.mu.Lock()
	defer service.mu.Unlock()
	tick, ok := service.Tickers[key.NewExchangeAssetPair(exchange, a, p)]
	if !ok {
		return dispatch.Pipe{}, fmt.Errorf("ticker item not found for %s %s %s",
			exchange,
			p,
			a)
	}
	return service.mux.Subscribe(tick.Main)
}

// SubscribeToExchangeTickers subscribes to all tickers on an exchange
func SubscribeToExchangeTickers(exchange string) (dispatch.Pipe, error) {
	exchange = strings.ToLower(exchange)
	service.mu.Lock()
	defer service.mu.Unlock()
	id, ok := service.Exchange[exchange]
	if !ok {
		return dispatch.Pipe{}, fmt.Errorf("%s exchange tickers not found",
			exchange)
	}

	return service.mux.Subscribe(id)
}

// GetTicker checks and returns a requested ticker if it exists
func GetTicker(exchange string, p currency.Pair, a asset.Item) (*Price, error) {
	if exchange == "" {
		return nil, common.ErrExchangeNameNotSet
	}
	if p.IsEmpty() {
		return nil, currency.ErrCurrencyPairEmpty
	}
	if !a.IsValid() {
		return nil, fmt.Errorf("%w %q", asset.ErrNotSupported, a)
	}
	exchange = strings.ToLower(exchange)
	service.mu.Lock()
	defer service.mu.Unlock()
	tick, ok := service.Tickers[key.NewExchangeAssetPair(exchange, a, p)]
	if !ok {
		return nil, fmt.Errorf("%w %s %s %s", ErrTickerNotFound, exchange, p, a)
	}

	return new(tick.Price), nil // Don't let external functions have access to underlying
}

// GetExchangeTickers returns all tickers for a given exchange
func GetExchangeTickers(exchange string) ([]*Price, error) {
	return service.getExchangeTickers(exchange)
}

func (s *Service) getExchangeTickers(exchange string) ([]*Price, error) {
	if exchange == "" {
		return nil, common.ErrExchangeNameNotSet
	}
	exchange = strings.ToLower(exchange)
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.Exchange[exchange]
	if !ok {
		return nil, fmt.Errorf("%w %v", errExchangeNotFound, exchange)
	}
	tickers := make([]*Price, 0, len(s.Tickers))
	for k, v := range s.Tickers {
		if k.Exchange != exchange {
			continue
		}
		tickers = append(tickers, new(v.Price)) // Don't let external functions have access to underlying
	}
	return tickers, nil
}

// FindLast searches for a currency pair and returns the first available
func FindLast(p currency.Pair, a asset.Item) (float64, error) {
	service.mu.Lock()
	defer service.mu.Unlock()
	for mapKey, t := range service.Tickers {
		if !mapKey.MatchesPairAsset(p, a) {
			continue
		}
		if t.Last == 0 {
			return 0, errInvalidTicker
		}
		return t.Last, nil
	}
	return 0, fmt.Errorf("%w %s %s", ErrTickerNotFound, p, a)
}

// ProcessTicker processes incoming tickers, creating or updating the Tickers list
func ProcessTicker(p *Price) error {
	if err := validateTicker(p); err != nil {
		return err
	}
	return service.update(p)
}

func validateTicker(p *Price) error {
	if p == nil {
		return errNilTickerPrice
	}

	if p.ExchangeName == "" {
		return common.ErrExchangeNameNotSet
	}

	if p.Pair.IsEmpty() {
		return fmt.Errorf("%s %w", p.ExchangeName, errPairNotSet)
	}

	if p.Bid != 0 && p.Ask != 0 {
		switch {
		case p.ExchangeName == "Bitfinex" && p.AssetType == asset.MarginFunding:
		// Margin funding books can be crossed see Bitfinex.
		default:
			if p.Bid == p.Ask {
				return fmt.Errorf("%s %s %w",
					p.ExchangeName,
					p.Pair,
					ErrBidEqualsAsk)
			}

			if p.Bid > p.Ask {
				return fmt.Errorf("%s %s %w",
					p.ExchangeName,
					p.Pair,
					errBidGreaterThanAsk)
			}
		}
	}

	if p.AssetType == asset.Empty {
		return fmt.Errorf("%s %s %w",
			p.ExchangeName,
			p.Pair,
			errAssetTypeNotSet)
	}

	if p.LastUpdated.IsZero() {
		p.LastUpdated = time.Now()
	}
	return nil
}

// ProcessBatch stores valid tickers and returns only those that succeeded.
func ProcessBatch(p []Price) ([]Price, error) {
	return service.processBatch(p, nil)
}

// ProcessRESTBatch stores valid tickers and publishes updates for enabled pairs.
// Locked or crossed quotes on disabled pairs are skipped. A full dispatcher
// queue does not invalidate the prices already stored.
func ProcessRESTBatch(p []Price, enabled currency.Pairs) error {
	enabledPairs := make(map[[2]*currency.Item]struct{}, len(enabled))
	for i := range enabled {
		enabledPairs[[2]*currency.Item{enabled[i].Base.Item, enabled[i].Quote.Item}] = struct{}{}
	}
	_, err := service.processBatch(p, enabledPairs)
	return err
}

func (s *Service) processBatch(p []Price, enabledPairs map[[2]*currency.Item]struct{}) ([]Price, error) {
	websocketBatch := enabledPairs == nil
	notificationCapacity := min(len(p), len(enabledPairs))
	var processed []Price
	if websocketBatch {
		processed = make([]Price, 0, len(p))
		notificationCapacity = len(p)
	}
	type notification struct {
		index int
		ids   []uuid.UUID
	}
	notifications := make([]notification, 0, notificationCapacity)
	var errs error
	s.mu.Lock()
	for i := range p {
		pair := p[i].Pair
		_, enabled := enabledPairs[[2]*currency.Item{pair.Base.Item, pair.Quote.Item}]
		publish := websocketBatch || enabled
		if err := validateTicker(&p[i]); err != nil {
			if publish || (!errors.Is(err, ErrBidEqualsAsk) && !errors.Is(err, errBidGreaterThanAsk)) {
				errs = common.AppendError(errs, err)
			}
			continue
		}
		itemIDs, err := s.store(&p[i], publish)
		if err != nil {
			errs = common.AppendError(errs, err)
			continue
		}
		if websocketBatch || len(itemIDs) > 0 {
			notifications = append(notifications, notification{index: i, ids: itemIDs})
		}
	}
	s.mu.Unlock()

	var reportedOverflow bool
	for _, notification := range notifications {
		price := &p[notification.index]
		if len(notification.ids) > 0 {
			if err := s.mux.Publish(price, notification.ids...); err != nil {
				if !websocketBatch && errors.Is(err, dispatch.ErrDispatcherJobsAtLimit) {
					if !reportedOverflow {
						log.Warnf(log.Ticker, "%s %s REST ticker notifications dropped: %v", price.ExchangeName, price.AssetType, err)
						reportedOverflow = true
					}
					continue
				}
				errs = common.AppendError(errs, err)
				continue
			}
		}
		if websocketBatch {
			processed = append(processed, *price)
		}
	}
	return processed, errs
}

// update updates ticker price
func (s *Service) update(p *Price) error {
	s.mu.Lock()
	ids, err := s.store(p, true)
	s.mu.Unlock()
	if err != nil || len(ids) == 0 {
		return err
	}
	return s.mux.Publish(p, ids...)
}

// store updates a ticker while the caller holds the service lock.
func (s *Service) store(p *Price, publish bool) ([]uuid.UUID, error) {
	name := strings.ToLower(p.ExchangeName)
	mapKey := key.NewExchangeAssetPair(name, p.AssetType, p.Pair)
	t, ok := s.Tickers[mapKey]
	if !ok || t == nil {
		newTicker := &Ticker{}
		if err := s.setItemID(newTicker, p, name); err != nil {
			return nil, err
		}
		s.Tickers[mapKey] = newTicker
		return nil, nil
	}

	t.Price = *p
	if !publish {
		return nil, nil
	}
	ids := make([]uuid.UUID, len(t.Assoc)+1)
	copy(ids, t.Assoc)
	ids[len(t.Assoc)] = t.Main
	return ids, nil
}

// setItemID retrieves and sets dispatch mux publish IDs
func (s *Service) setItemID(t *Ticker, p *Price, exch string) error {
	ids, err := s.getAssociations(exch)
	if err != nil {
		return err
	}
	singleID, err := s.mux.GetID()
	if err != nil {
		return err
	}

	t.Price = *p
	t.Main = singleID
	t.Assoc = ids
	return nil
}

// getAssociations links a singular book with its dispatch associations
func (s *Service) getAssociations(exch string) ([]uuid.UUID, error) {
	if exch == "" {
		return nil, common.ErrExchangeNameNotSet
	}
	exchangeID, ok := s.Exchange[exch]
	if !ok {
		var err error
		exchangeID, err = s.mux.GetID()
		if err != nil {
			return nil, err
		}
		s.Exchange[exch] = exchangeID
	}
	return []uuid.UUID{exchangeID}, nil
}
