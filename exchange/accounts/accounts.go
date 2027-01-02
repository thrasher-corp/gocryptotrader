package accounts

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"
	"uuid"

	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/common/key"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/dispatch"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
)

// Public errors.
var (
	ErrNoBalances    = errors.New("no balances found")
	ErrNoSubAccounts = errors.New("no subAccounts found")
)

var (
	errCredentialsEmpty         = errors.New("no credentials provided")
	errUpdatingBalance          = errors.New("error updating balance")
	errPublish                  = errors.New("error publishing account changes")
	errSnapshotRequestTimeUnset = errors.New("snapshot request time unset")
)

// Accounts holds a stream ID and a map to the exchange holdings.
type Accounts struct {
	Exchange    exchange
	routingID   uuid.UUID // GCT internal routing mux id
	subAccounts credSubAccounts
	mu          sync.RWMutex
	mux         *dispatch.Mux
}

type (
	credSubAccounts map[Credentials]subAccounts
	subAccounts     map[key.SubAccountAsset]currencyBalances
)

// SubAccount contains an account for an asset type and its balances.
// The SubAccount may be the main account depending on exchange structure.
type SubAccount struct {
	ID        string
	AssetType asset.Item
	Balances  CurrencyBalances
}

// SubAccounts contains a list of public SubAccounts.
type SubAccounts []*SubAccount

// MustNewAccounts returns an initialised Accounts store for use in isolation from a global exchange accounts store.
// mux is set to the global dispatch.Dispatcher.
// Any errors in mux ID generation will panic, so users should balance risk vs utility accordingly depending on use-case.
func MustNewAccounts(e exchange) *Accounts {
	a, err := NewAccounts(e, dispatch.GetNewMux(nil))
	if err != nil {
		panic(err)
	}
	return a
}

// NewAccounts returns an initialised Accounts store for use in isolation from a global exchange accounts store.
func NewAccounts(e exchange, mux *dispatch.Mux) (*Accounts, error) {
	if err := common.NilGuard(e); err != nil {
		return nil, err
	}
	id, err := mux.GetID()
	if err != nil {
		return nil, err
	}
	return &Accounts{
		Exchange:    e,
		subAccounts: make(credSubAccounts),
		routingID:   id,
		mux:         mux,
	}, nil
}

// NewSubAccount returns a new SubAccount.
// id may be empty.
func NewSubAccount(a asset.Item, id string) *SubAccount {
	return &SubAccount{
		AssetType: a,
		ID:        id,
		Balances:  CurrencyBalances{},
	}
}

// Subscribe subscribes to your exchange accounts.
func (a *Accounts) Subscribe() (dispatch.Pipe, error) {
	if err := common.NilGuard(a); err != nil {
		return dispatch.Pipe{}, err
	}
	return a.mux.Subscribe(a.routingID)
}

// CurrencyBalances returns the balances for the Accounts grouped by currency.
// If creds is nil, all credential SubAccounts will be collated.
// If assetType is asset.All, all assets will be collated.
func (a *Accounts) CurrencyBalances(creds *Credentials, assetType asset.Item) (CurrencyBalances, error) {
	if err := common.NilGuard(a); err != nil {
		return nil, err
	}
	if !assetType.IsValid() && assetType != asset.All {
		return nil, fmt.Errorf("%s %s %w", a.Exchange.GetName(), assetType, asset.ErrNotSupported)
	}

	currs := CurrencyBalances{}

	a.mu.RLock()
	defer a.mu.RUnlock()

	for credsKey, subAccountsForCreds := range a.subAccounts {
		if !creds.IsEmpty() && *creds != credsKey {
			continue
		}
		for subAcctKey, balances := range subAccountsForCreds {
			if assetType != asset.All && assetType != subAcctKey.Asset {
				continue
			}
			for curr, bal := range balances {
				if err := currs.Add(curr.Currency(), bal.Balance()); err != nil {
					return nil, err // Should be impossible, so return immediately
				}
			}
		}
	}
	if len(currs) == 0 {
		return nil, fmt.Errorf("%w for %s credentials %s asset %s", ErrNoBalances, a.Exchange.GetName(), creds, assetType)
	}
	return currs, nil
}

// SubAccounts returns the public SubAccounts and their balances.
// If creds is nil, all credential SubAccounts will be returned.
// If assetType is asset.All, all assets will be returned.
func (a *Accounts) SubAccounts(creds *Credentials, assetType asset.Item) (SubAccounts, error) {
	if err := common.NilGuard(a); err != nil {
		return nil, err
	}

	if !assetType.IsValid() && assetType != asset.All {
		return nil, fmt.Errorf("%s %s %w", a.Exchange.GetName(), assetType, asset.ErrNotSupported)
	}

	var subAccts SubAccounts

	a.mu.RLock()
	defer a.mu.RUnlock()

	for credsKey, subAccountsForCreds := range a.subAccounts {
		if !creds.IsEmpty() && *creds != credsKey {
			continue
		}
		for subAcctKey, balances := range subAccountsForCreds {
			if assetType != asset.All && assetType != subAcctKey.Asset {
				continue
			}
			subAccts = append(subAccts, &SubAccount{
				ID:        subAcctKey.SubAccount,
				AssetType: subAcctKey.Asset,
				Balances:  balances.Public(),
			})
		}
	}

	if len(subAccts) == 0 {
		return nil, fmt.Errorf("%w for %s credentials %s asset %s", ErrNoSubAccounts, a.Exchange.GetName(), creds, assetType)
	}
	return subAccts, nil
}

// GetBalance returns a copy of the balance for that asset item.
func (a *Accounts) GetBalance(subAccount string, creds *Credentials, aType asset.Item, c currency.Code) (Balance, error) {
	if err := common.NilGuard(a); err != nil {
		return Balance{}, err
	}
	if !aType.IsValid() {
		return Balance{}, fmt.Errorf("cannot get balance: %w: %q", asset.ErrNotSupported, aType)
	}

	if creds.IsEmpty() {
		return Balance{}, fmt.Errorf("cannot get balance: %w", errCredentialsEmpty)
	}

	if c.IsEmpty() {
		return Balance{}, fmt.Errorf("cannot get balance: %w", currency.ErrCurrencyCodeEmpty)
	}

	a.mu.RLock()
	defer a.mu.RUnlock()

	subAccts, ok := a.subAccounts[*creds]
	if !ok {
		return Balance{}, fmt.Errorf("%w for %s", ErrNoBalances, creds)
	}

	assets, ok := subAccts[key.SubAccountAsset{
		SubAccount: subAccount,
		Asset:      aType,
	}]
	if !ok {
		return Balance{}, fmt.Errorf("%w for %s SubAccount %q %s", ErrNoBalances, a.Exchange.GetName(), subAccount, aType)
	}
	b, ok := assets[c.Item]
	if !ok {
		return Balance{}, fmt.Errorf("%w for %s SubAccount %q %s %s", ErrNoBalances, a.Exchange.GetName(), subAccount, aType, c)
	}
	return b.Balance(), nil
}

// UpdateBalance atomically modifies one stored balance, stamps it with the local arrival time, and publishes the change.
// The update callback must not call another Accounts method.
func (a *Accounts) UpdateBalance(ctx context.Context, subAccount string, aType asset.Item, c currency.Code, update func(*Balance)) (Balance, error) {
	if err := common.NilGuard(a); err != nil {
		return Balance{}, fmt.Errorf("cannot update balance: %w", err)
	}
	if err := common.NilGuard(a.subAccounts); err != nil {
		return Balance{}, fmt.Errorf("cannot update balance: %w", err)
	}
	if !aType.IsValid() {
		return Balance{}, fmt.Errorf("cannot update balance: %w: %q", asset.ErrNotSupported, aType)
	}
	if c.IsEmpty() {
		return Balance{}, fmt.Errorf("cannot update balance: %w", currency.ErrCurrencyCodeEmpty)
	}
	if update == nil {
		return Balance{}, fmt.Errorf("cannot update balance callback: %w", common.ErrNilPointer)
	}
	creds, err := a.Exchange.GetCredentials(ctx)
	if err != nil {
		return Balance{}, err
	}
	if creds.IsEmpty() {
		return Balance{}, fmt.Errorf("cannot update balance: %w", errCredentialsEmpty)
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	balances := a.currencyBalances(creds, subAccount, aType)
	stored := balances.balance(c.Item)
	balance := stored.Balance()
	update(&balance)
	// UpdateBalance owns arrival timestamps so callbacks cannot accidentally retain stale transport times.
	balance.UpdatedAt = time.Now()
	if balance.Currency.IsEmpty() {
		balance.Currency = c
	}
	changed, err := stored.update(balance)
	if err != nil {
		return Balance{}, fmt.Errorf("%w for account ID %q [%s %s]: %w", errUpdatingBalance, subAccount, aType, c, err)
	}
	if changed {
		subAcct := NewSubAccount(aType, subAccount)
		subAcct.Balances.Set(c, balance)
		if err := a.mux.Publish(subAcct, a.routingID); err != nil {
			return Balance{}, fmt.Errorf("%w for %s %w", errPublish, a.Exchange.GetName(), err)
		}
	}
	return balance, nil
}

// Save updates the account balances.
// If isSnapshot is true any missing currencies will be removed.
// Credentials will be retrieved from ctx, Use DeployCredentialsToContext.
// Changes to balances are published individually.
func (a *Accounts) Save(ctx context.Context, subAccts SubAccounts, isSnapshot bool) error {
	return a.save(ctx, subAccts, isSnapshot, time.Time{})
}

// SaveSnapshot saves subAccts as a snapshot of the account balances requested at requested, which may not be zero. A
// balance without an UpdatedAt takes requested as its own, and replaces the stored balance unless that was stored
// after it, such as by a websocket push while the request was in flight. A currency the snapshot leaves out is removed
// unless stored after requested. A stored balance kept is written to subAccts in place of the snapshot's, so that
// subAccts hold what is stored.
// Credentials will be retrieved from ctx, Use DeployCredentialsToContext.
// Changes to balances are published individually.
func (a *Accounts) SaveSnapshot(ctx context.Context, subAccts SubAccounts, requested time.Time) error {
	if requested.IsZero() {
		return fmt.Errorf("cannot save snapshot: %w", errSnapshotRequestTimeUnset)
	}
	return a.save(ctx, subAccts, true, requested)
}

// save stores subAccts; a non-zero requested is the time a snapshot was requested, as SaveSnapshot describes
func (a *Accounts) save(ctx context.Context, subAccts SubAccounts, isSnapshot bool, requested time.Time) error {
	if err := common.NilGuard(a); err != nil {
		return fmt.Errorf("cannot save holdings: %w", err)
	}
	if err := common.NilGuard(a.subAccounts); err != nil {
		return fmt.Errorf("cannot save holdings: %w", err)
	}

	creds, err := a.Exchange.GetCredentials(ctx)
	if err != nil {
		return err
	}
	if creds.IsEmpty() {
		return fmt.Errorf("%w: %w", errUpdatingBalance, errCredentialsEmpty)
	}

	var errs error

	a.mu.Lock()
	defer a.mu.Unlock()

	for _, s := range subAccts {
		if !s.AssetType.IsValid() {
			errs = common.AppendError(errs, fmt.Errorf("error loading %s[%s] SubAccount holdings: %w", s.ID, s.AssetType, asset.ErrNotSupported))
			continue
		}

		accBalances := a.currencyBalances(creds, s.ID, s.AssetType)

		updated := false
		missing := maps.Clone(accBalances)
		for curr, newBal := range s.Balances {
			delete(missing, curr.Item)
			if newBal.UpdatedAt.IsZero() {
				newBal.UpdatedAt = cmp.Or(requested, time.Now())
			}
			if newBal.Currency.IsEmpty() {
				newBal.Currency = curr
			}
			stored := accBalances.balance(curr.Item)
			if kept := stored.Balance(); !requested.IsZero() && kept.UpdatedAt.After(newBal.UpdatedAt) {
				s.Balances[curr] = kept
				continue
			}
			s.Balances[curr] = newBal
			if u, err := stored.update(newBal); err != nil {
				errs = common.AppendError(errs, fmt.Errorf("%w for account ID %q [%s %s]: %w", errUpdatingBalance, s.ID, s.AssetType, curr, err))
			} else if u {
				updated = true
			}
		}
		if isSnapshot {
			for cur, b := range missing {
				if kept := b.Balance(); !requested.IsZero() && kept.UpdatedAt.After(requested) {
					if s.Balances == nil {
						s.Balances = CurrencyBalances{}
					}
					s.Balances[cur.Currency()] = kept
					continue
				}
				delete(accBalances, cur)
				updated = true
			}
		}
		if updated {
			// Subscribers get a copy, as the caller may relay or return the balances it gave
			if err := a.mux.Publish(&SubAccount{ID: s.ID, AssetType: s.AssetType, Balances: maps.Clone(s.Balances)}, a.routingID); err != nil {
				errs = common.AppendError(errs, fmt.Errorf("%w for %s %w", errPublish, a.Exchange.GetName(), err))
			}
		}
	}

	return errs
}

// Merge adds CurrencyBalances in s to the SubAccount in l with a matching AssetType and ID.
// If no SubAccount matches, s is appended.
// Duplicate Currency Balances are added together.
func (l SubAccounts) Merge(s *SubAccount) SubAccounts {
	if err := common.NilGuard(s); err != nil {
		return nil
	}
	i := slices.IndexFunc(l, func(b *SubAccount) bool { return s.AssetType == b.AssetType && s.ID == b.ID })
	if i == -1 {
		return append(l, s)
	}
	for curr, newBal := range s.Balances {
		l[i].Balances[curr] = newBal.Add(l[i].Balances[curr])
	}
	return l
}

// currencyBalances returns a currencyBalances entry for Credentials, SubAccount and asset.
// No nilguard protection provided, since this is a private function.
func (a *Accounts) currencyBalances(c *Credentials, subAcct string, aType asset.Item) currencyBalances {
	k := key.SubAccountAsset{SubAccount: subAcct, Asset: aType}
	if _, ok := a.subAccounts[*c]; !ok {
		a.subAccounts[*c] = make(subAccounts)
	}
	if _, ok := a.subAccounts[*c][k]; !ok {
		a.subAccounts[*c][k] = make(currencyBalances)
	}
	return a.subAccounts[*c][k]
}
