package engine

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/currencystate"
)

func TestSetupCurrencyStateManager(t *testing.T) {
	t.Parallel()
	_, err := SetupCurrencyStateManager(0, nil)
	require.ErrorIs(t, err, errNilExchangeManager)

	cm, err := SetupCurrencyStateManager(0, &ExchangeManager{})
	require.NoError(t, err)

	if cm.sleep != DefaultStateManagerDelay {
		t.Fatal("unexpected value")
	}
}

var (
	errManager  = errors.New("manager level error")
	errExchange = errors.New("exchange level error")
)

type fakeExchangeManagerino struct {
	ErrorMeOne bool
	ErrorMeTwo bool
}

func (f *fakeExchangeManagerino) GetExchanges() ([]exchange.IBotExchange, error) {
	if f.ErrorMeOne {
		return nil, errManager
	}
	return []exchange.IBotExchange{&fakerino{errorMe: f.ErrorMeTwo}}, nil
}

func (f *fakeExchangeManagerino) GetExchangeByName(_ string) (exchange.IBotExchange, error) {
	if f.ErrorMeOne {
		return nil, errManager
	}
	return &fakerino{errorMe: f.ErrorMeTwo}, nil
}

type fakerino struct {
	exchange.IBotExchange
	errorMe          bool
	reportedStates   asset.Item // the asset the exchange reports states of its own for, with BTC suspended
	unreadableStates asset.Item // the asset whose own states cannot be read
	unreadablePairs  asset.Item // the asset whose available pairs cannot be read
	base             *exchange.Base
}

func (f *fakerino) UpdateCurrencyStates(_ context.Context, a asset.Item) error {
	switch a {
	case f.reportedStates:
		return f.base.States.Update(currency.BTC, a, currencystate.Options{Trade: new(false)})
	case f.unreadableStates:
		return errExchange
	}
	if f.errorMe {
		return fmt.Errorf("%w %v", common.ErrNotYetImplemented, a) // Wrapped, as HTX returns it for its futures
	}
	return nil
}

func (f *fakerino) GetAssetTypes(_ bool) asset.Items {
	return asset.Items{asset.Spot}
}

func (f *fakerino) GetName() string {
	return "testssssssssssssss"
}

func (f *fakerino) GetCurrencyStateSnapshot() ([]currencystate.Snapshot, error) {
	if f.errorMe {
		return nil, errExchange
	}
	return []currencystate.Snapshot{
		{Code: currency.SHORTY, Asset: asset.Spot},
	}, nil
}

func (f *fakerino) CanWithdraw(_ currency.Code, _ asset.Item) error {
	if f.errorMe {
		return errExchange
	}
	return nil
}

func (f *fakerino) CanDeposit(_ currency.Code, _ asset.Item) error {
	if f.errorMe {
		return errExchange
	}
	return nil
}

func (f *fakerino) CanTrade(_ currency.Code, _ asset.Item) error {
	if f.errorMe {
		return errExchange
	}
	return nil
}

func (f *fakerino) CanTradePair(_ currency.Pair, _ asset.Item) error {
	if f.errorMe {
		return errExchange
	}
	return nil
}

func (f *fakerino) GetAvailablePairs(a asset.Item) (currency.Pairs, error) {
	switch a {
	case f.unreadablePairs:
		return nil, errExchange
	case asset.MarginFunding:
		return currency.Pairs{currency.NewPair(currency.BTC, currency.EMPTYCODE)}, nil
	}
	return currency.Pairs{currency.NewBTCUSD()}, nil
}

func (f *fakerino) GetBase() *exchange.Base {
	return f.base
}

func startedCurrencyStateManager(em iExchangeManager) *CurrencyStateManager {
	c := &CurrencyStateManager{iExchangeManager: em}
	c.started.Store(true)
	return c
}

func TestCurrencyStateManagerIsRunning(t *testing.T) {
	t.Parallel()
	err := (*CurrencyStateManager)(nil).Stop()
	require.ErrorIs(t, err, ErrNilSubsystem)

	err = (&CurrencyStateManager{}).Stop()
	require.ErrorIs(t, err, ErrSubSystemNotStarted)

	startedManager := startedCurrencyStateManager(nil)
	startedManager.shutdown = make(chan struct{})
	err = startedManager.Stop()
	require.NoError(t, err)

	err = (*CurrencyStateManager)(nil).Start(t.Context())
	require.ErrorIs(t, err, ErrNilSubsystem)

	err = startedCurrencyStateManager(nil).Start(t.Context())
	require.ErrorIs(t, err, ErrSubSystemAlreadyStarted)

	synctest.Test(t, func(t *testing.T) {
		man := &CurrencyStateManager{
			shutdown:         make(chan struct{}),
			iExchangeManager: &fakeExchangeManagerino{ErrorMeOne: true},
			sleep:            time.Minute,
		}
		// a failed require would otherwise leave the monitor blocked on its timer, which panics the bubble and aborts the package
		t.Cleanup(func() { _ = man.Stop() })
		for range 3 {
			require.NoError(t, man.Start(t.Context()), "Start must not error")
			// the first sync fires on a zero timer, so this lets it finish before the manager is inspected
			synctest.Sleep(time.Millisecond)
			require.True(t, man.IsRunning(), "manager must be running after Start")
			require.NoError(t, man.Stop(), "Stop must not error")
			require.False(t, man.IsRunning(), "manager must not be running after Stop")
		}
	})
}

func TestGetAllRPC(t *testing.T) {
	t.Parallel()
	_, err := (*CurrencyStateManager)(nil).GetAllRPC("")
	require.ErrorIs(t, err, ErrSubSystemNotStarted)

	_, err = startedCurrencyStateManager(&fakeExchangeManagerino{ErrorMeOne: true}).GetAllRPC("")
	require.ErrorIs(t, err, errManager)

	_, err = startedCurrencyStateManager(&fakeExchangeManagerino{ErrorMeTwo: true}).GetAllRPC("")
	require.ErrorIs(t, err, errExchange)

	_, err = startedCurrencyStateManager(&fakeExchangeManagerino{}).GetAllRPC("")
	require.NoError(t, err)
}

func TestCanWithdrawRPC(t *testing.T) {
	t.Parallel()
	_, err := (*CurrencyStateManager)(nil).CanWithdrawRPC("", currency.EMPTYCODE, asset.Empty)
	require.ErrorIs(t, err, ErrSubSystemNotStarted)

	_, err = startedCurrencyStateManager(&fakeExchangeManagerino{ErrorMeOne: true}).CanWithdrawRPC("", currency.EMPTYCODE, asset.Empty)
	require.ErrorIs(t, err, errManager)

	_, err = startedCurrencyStateManager(&fakeExchangeManagerino{ErrorMeTwo: true}).CanWithdrawRPC("", currency.EMPTYCODE, asset.Empty)
	require.ErrorIs(t, err, errExchange)

	_, err = startedCurrencyStateManager(&fakeExchangeManagerino{}).CanWithdrawRPC("", currency.EMPTYCODE, asset.Empty)
	require.NoError(t, err)
}

func TestCanDepositRPC(t *testing.T) {
	t.Parallel()
	_, err := (*CurrencyStateManager)(nil).CanDepositRPC("", currency.EMPTYCODE, asset.Empty)
	require.ErrorIs(t, err, ErrSubSystemNotStarted)

	_, err = startedCurrencyStateManager(&fakeExchangeManagerino{ErrorMeOne: true}).CanDepositRPC("", currency.EMPTYCODE, asset.Empty)
	require.ErrorIs(t, err, errManager)

	_, err = startedCurrencyStateManager(&fakeExchangeManagerino{ErrorMeTwo: true}).CanDepositRPC("", currency.EMPTYCODE, asset.Empty)
	require.ErrorIs(t, err, errExchange)

	_, err = startedCurrencyStateManager(&fakeExchangeManagerino{}).CanDepositRPC("", currency.EMPTYCODE, asset.Empty)
	require.NoError(t, err)
}

func TestCanTradeRPC(t *testing.T) {
	t.Parallel()
	_, err := (*CurrencyStateManager)(nil).CanTradeRPC("", currency.EMPTYCODE, asset.Empty)
	require.ErrorIs(t, err, ErrSubSystemNotStarted)

	_, err = startedCurrencyStateManager(&fakeExchangeManagerino{ErrorMeOne: true}).CanTradeRPC("", currency.EMPTYCODE, asset.Empty)
	require.ErrorIs(t, err, errManager)

	_, err = startedCurrencyStateManager(&fakeExchangeManagerino{ErrorMeTwo: true}).CanTradeRPC("", currency.EMPTYCODE, asset.Empty)
	require.ErrorIs(t, err, errExchange)

	_, err = startedCurrencyStateManager(&fakeExchangeManagerino{}).CanTradeRPC("", currency.EMPTYCODE, asset.Empty)
	require.NoError(t, err)
}

func TestCanTradePairRPC(t *testing.T) {
	t.Parallel()
	_, err := (*CurrencyStateManager)(nil).CanTradePairRPC("", currency.EMPTYPAIR, asset.Empty)
	require.ErrorIs(t, err, ErrSubSystemNotStarted)

	_, err = startedCurrencyStateManager(&fakeExchangeManagerino{ErrorMeOne: true}).CanTradePairRPC("", currency.EMPTYPAIR, asset.Empty)
	require.ErrorIs(t, err, errManager)

	_, err = startedCurrencyStateManager(&fakeExchangeManagerino{ErrorMeTwo: true}).CanTradePairRPC("", currency.EMPTYPAIR, asset.Empty)
	require.ErrorIs(t, err, errExchange)

	_, err = startedCurrencyStateManager(&fakeExchangeManagerino{}).CanTradePairRPC("", currency.EMPTYPAIR, asset.Empty)
	require.NoError(t, err)
}

func TestCurrencyStateManagerUpdate(t *testing.T) {
	t.Parallel()
	open := currencystate.Options{Withdraw: new(true), Deposit: new(true), Trade: new(true)}
	suspended := currencystate.Options{Withdraw: new(true), Deposit: new(true), Trade: new(false)}
	for _, tc := range []struct {
		name             string
		reportedStates   asset.Item
		unreadableStates asset.Item
		unreadablePairs  asset.Item
		suspendedBefore  asset.Item // the asset that has BTC suspended before the refresh
		withoutBase      bool
		assets           asset.Items
		want             map[string]currencystate.Options // the state of each currency that has one, by asset and code
	}{
		{name: "one asset", assets: asset.Items{asset.Spot}, want: map[string]currencystate.Options{"spot btc": open, "spot usd": open}},
		{name: "every asset", assets: asset.Items{asset.Spot, asset.Futures}, want: map[string]currencystate.Options{"spot btc": open, "spot usd": open, "futures btc": open, "futures usd": open}},
		{name: "an asset with a state from before", suspendedBefore: asset.Spot, assets: asset.Items{asset.Spot}, want: map[string]currencystate.Options{"spot btc": open, "spot usd": open}},
		{name: "an asset with reported states after one without", reportedStates: asset.Spot, assets: asset.Items{asset.Futures, asset.Spot}, want: map[string]currencystate.Options{"spot btc": suspended, "futures btc": open, "futures usd": open}},
		{name: "an asset after one with reported states", reportedStates: asset.Spot, assets: asset.Items{asset.Spot, asset.Futures}, want: map[string]currencystate.Options{"spot btc": suspended, "futures btc": open, "futures usd": open}},
		{name: "an asset after one whose own states cannot be read", unreadableStates: asset.Spot, assets: asset.Items{asset.Spot, asset.Futures}, want: map[string]currencystate.Options{"futures btc": open, "futures usd": open}},
		{name: "an asset whose pairs have no quote", assets: asset.Items{asset.MarginFunding}, want: map[string]currencystate.Options{"marginfunding btc": open}},
		{name: "an asset whose pairs cannot be read", unreadablePairs: asset.Spot, assets: asset.Items{asset.Spot}, want: map[string]currencystate.Options{}},
		{name: "an asset after one whose pairs cannot be read", unreadablePairs: asset.Spot, assets: asset.Items{asset.Spot, asset.Futures}, want: map[string]currencystate.Options{"futures btc": open, "futures usd": open}},
		{name: "an exchange without a base", withoutBase: true, assets: asset.Items{asset.Spot}, want: map[string]currencystate.Options{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			states := currencystate.NewCurrencyStates()
			if tc.suspendedBefore != asset.Empty {
				require.NoError(t, states.Update(currency.BTC, tc.suspendedBefore, suspended), "Update must not error")
			}
			exch := &fakerino{errorMe: true, reportedStates: tc.reportedStates, unreadableStates: tc.unreadableStates, unreadablePairs: tc.unreadablePairs}
			if !tc.withoutBase {
				exch.base = &exchange.Base{States: states}
			}
			var wg sync.WaitGroup
			wg.Add(1)
			new(CurrencyStateManager).update(t.Context(), exch, &wg, tc.assets)
			snapshots, err := states.GetCurrencyStateSnapshot()
			require.NoError(t, err, "GetCurrencyStateSnapshot must not error")
			got := make(map[string]currencystate.Options, len(snapshots))
			for i := range snapshots {
				got[snapshots[i].Asset.String()+" "+snapshots[i].Code.String()] = snapshots[i].Options
			}
			assert.Equal(t, tc.want, got, "update should give each asset whose pairs can be read its states")
		})
	}
}
