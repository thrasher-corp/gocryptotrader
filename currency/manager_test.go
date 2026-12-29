package currency

import (
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
)

func initTest(t *testing.T) *PairsManager {
	t.Helper()
	spotAvailable, err := NewPairsFromStrings([]string{"BTC-USD", "LTC-USD"})
	if err != nil {
		t.Fatal(err)
	}

	spotEnabled, err := NewPairsFromStrings([]string{"BTC-USD"})
	if err != nil {
		t.Fatal(err)
	}

	spot := &PairStore{
		AssetEnabled:  true,
		Available:     spotAvailable,
		Enabled:       spotEnabled,
		RequestFormat: &PairFormat{Uppercase: true},
		ConfigFormat:  &PairFormat{Uppercase: true, Delimiter: "-"},
	}

	futures := &PairStore{
		AssetEnabled:  false,
		Available:     spotAvailable,
		Enabled:       spotEnabled,
		RequestFormat: &PairFormat{Uppercase: true},
		ConfigFormat:  &PairFormat{Uppercase: true, Delimiter: "-"},
	}

	var p PairsManager

	err = p.Store(asset.Spot, spot)
	if err != nil {
		t.Fatal(err)
	}
	err = p.Store(asset.Futures, futures)
	if err != nil {
		t.Fatal(err)
	}

	return &p
}

// testCode returns a code outside the shared code store
func testCode(symbol string) Code {
	return Code{Item: &Item{Symbol: symbol, Lower: strings.ToLower(symbol)}}
}

// matcherKey identifies one PairsManager matcher entry
type matcherKey struct {
	Symbol string
	Asset  asset.Item
}

func (k matcherKey) lookup(pm *PairsManager) (*Pair, bool) {
	p, ok := pm.matcher[k.Asset][k.Symbol]
	return p, ok
}

func TestGetAssetTypes(t *testing.T) {
	t.Parallel()
	p := initTest(t)

	a := p.GetAssetTypes(false)
	if len(a) != 2 {
		t.Errorf("expected 2 but received: %d", len(a))
	}

	a = p.GetAssetTypes(true)
	if len(a) != 1 {
		t.Errorf("GetAssetTypes shouldn't be nil")
	}

	if !a.Contains(asset.Spot) {
		t.Errorf("AssetTypeSpot should be in the assets list")
	}
}

func TestGet(t *testing.T) {
	t.Parallel()
	p := initTest(t)

	_, err := p.Get(asset.Spot)
	if err != nil {
		t.Error(err)
	}

	_, err = p.Get(asset.Empty)
	require.ErrorIs(t, err, asset.ErrNotSupported)

	_, err = p.Get(asset.CoinMarginedFutures)
	require.ErrorIs(t, err, asset.ErrNotSupported)
}

func TestPairsManagerMatch(t *testing.T) {
	t.Parallel()

	p := &PairsManager{}

	_, err := p.Match("", 1337)
	require.ErrorIs(t, err, ErrSymbolStringEmpty)

	_, err = p.Match("sillyBilly", 1337)
	require.ErrorIs(t, err, errPairMatcherIsNil)

	p = initTest(t)

	_, err = p.Match("sillyBilly", 1337)
	require.ErrorIs(t, err, ErrPairNotFound)

	_, err = p.Match("sillyBilly", asset.Spot)
	require.ErrorIs(t, err, ErrPairNotFound)

	whatIgot, err := p.Match("bTCuSD", asset.Spot)
	require.NoError(t, err)

	whatIwant, err := NewPairFromString("btc-usd")
	if err != nil {
		t.Fatal(err)
	}

	if !whatIgot.Equal(whatIwant) {
		t.Fatal("expected btc-usd")
	}

	matcher := new(PairsManager)
	long := NewPair(testCode(strings.Repeat("LONG", 10)), testCode(strings.Repeat("QUOTE", 6)))
	accented := NewPair(testCode("ÄPFEL"), USDT)
	require.NoError(t, matcher.StorePairs(asset.Spot, Pairs{NewBTCUSD(), long, accented}, false), "StorePairs must not error")
	for _, tc := range []struct {
		name   string
		symbol string
		want   Pair
	}{
		{name: "lower case symbol", symbol: "btcusd", want: NewBTCUSD()},
		{name: "upper case symbol", symbol: "BTCUSD", want: NewBTCUSD()},
		{name: "symbol longer than the key buffer", symbol: strings.ToUpper(long.Base.String() + long.Quote.String()), want: long},
		{name: "non-ASCII upper case symbol", symbol: "ÄPFELUSDT", want: accented},
		{name: "non-ASCII lower case symbol", symbol: "äpfelusdt", want: accented},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := matcher.Match(tc.symbol, asset.Spot)
			require.NoError(t, err, "Match must not error")
			assert.True(t, got.Equal(tc.want), "Match should return the matching pair")
		})
	}

	for _, tc := range []struct {
		name   string
		symbol string
		key    string
	}{
		{name: "missing pair", symbol: "SILLYBILLY", key: "sillybilly"},
		{name: "missing non-ASCII pair", symbol: "ÄBCUSDT", key: "äbcusdt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := matcher.Match(tc.symbol, asset.Spot)
			require.ErrorIs(t, err, ErrPairNotFound, "Match must error for a missing pair")
			assert.ErrorContains(t, err, tc.key, "Match's error should name the lower case symbol")
		})
	}
}

func TestPairsManagerMatchDelimited(t *testing.T) {
	t.Parallel()

	p := new(PairsManager)
	_, err := p.MatchDelimited("", asset.Spot)
	require.ErrorIs(t, err, ErrSymbolStringEmpty, "MatchDelimited must error for an empty symbol")
	_, err = p.MatchDelimited("BTC-USD", asset.Spot)
	require.ErrorIs(t, err, errPairMatcherIsNil, "MatchDelimited must error without a matcher")

	option := NewPair(BTC, testCode("26NOV24-92000-C"))
	accented := NewPair(testCode("ÄPFEL"), USDT)
	require.NoError(t, p.StorePairs(asset.Spot, Pairs{NewBTCUSD(), accented}, false), "StorePairs must not error")
	require.NoError(t, p.StorePairs(asset.Options, Pairs{option}, false), "StorePairs must not error")
	for _, tc := range []struct {
		name   string
		symbol string
		a      asset.Item
		want   Pair
	}{
		{name: "dash delimited upper case symbol", symbol: "BTC-USD", a: asset.Spot, want: NewBTCUSD()},
		{name: "underscore delimited lower case symbol", symbol: "btc_usd", a: asset.Spot, want: NewBTCUSD()},
		{name: "symbol without a delimiter", symbol: "btcusd", a: asset.Spot, want: NewBTCUSD()},
		{name: "only the first punctuation character is dropped", symbol: "BTC-26NOV24-92000-C", a: asset.Options, want: option},
		{name: "non-ASCII delimited symbol", symbol: "ÄPFEL/USDT", a: asset.Spot, want: accented},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := p.MatchDelimited(tc.symbol, tc.a)
			require.NoError(t, err, "MatchDelimited must not error")
			assert.True(t, got.Equal(tc.want), "MatchDelimited should return the matching pair")
		})
	}

	t.Run("missing pair", func(t *testing.T) {
		t.Parallel()
		_, err := p.MatchDelimited("BTC-XYZ", asset.Spot)
		require.ErrorIs(t, err, ErrPairNotFound, "MatchDelimited must error for a missing pair")
		assert.ErrorContains(t, err, "btcxyz", "MatchDelimited's error should name the symbol's key")
	})
}

func TestMatchSymbol(t *testing.T) {
	t.Parallel()

	// p runs the first match and the misses in turn, then the table's cases in parallel, which start from what those
	// lookups left on it
	p := new(PairsManager)
	_, err := p.matchSymbol("btcusd", asset.Spot, false)
	require.ErrorIs(t, err, errPairMatcherIsNil, "matchSymbol must error without a matcher")
	require.NoError(t, p.StorePairs(asset.Spot, Pairs{NewBTCUSD()}, false), "StorePairs must not error")
	t.Run("first match indexes the asset", func(t *testing.T) {
		require.NotContains(t, p.matcher, asset.Spot, "StorePairs must leave the asset to be indexed on its first match")
		_, err := p.matchSymbol("btcusd", asset.Spot, false)
		require.NoError(t, err, "matchSymbol must not error")
		assert.Equal(t, []asset.Item{asset.Spot}, slices.Sorted(maps.Keys(p.matcher)), "matchSymbol should index only the asset it first matches")
	})
	for _, tc := range []struct {
		name string
		a    asset.Item
	}{
		{name: "supported asset without pairs", a: asset.Futures},
		{name: "invalid asset", a: asset.Item(200)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			indexed := slices.Sorted(maps.Keys(p.matcher))
			_, err := p.matchSymbol("BTCUSD", tc.a, false)
			require.ErrorIs(t, err, ErrPairNotFound, "matchSymbol must not find a pair for an asset without pairs")
			assert.ErrorContains(t, err, "btcusd", "matchSymbol's error should name the symbol's key")
			assert.Equal(t, indexed, slices.Sorted(maps.Keys(p.matcher)), "matchSymbol should not index an asset without pairs")
		})
	}
	for _, tc := range []struct {
		name         string
		symbol       string
		hasDelimiter bool
		err          error
		errText      string
	}{
		{name: "empty symbol", hasDelimiter: true, err: ErrSymbolStringEmpty},
		{name: "symbol in its key's form", symbol: "btcusd"},
		{name: "missing symbol in its key's form", symbol: "ethusd", err: ErrPairNotFound, errText: "ethusd spot"},
		{name: "missing delimited symbol in its key's form", symbol: "ethusd", hasDelimiter: true, err: ErrPairNotFound, errText: "ethusd spot"},
		{name: "delimiter kept without hasDelimiter", symbol: "btc-usd", err: ErrPairNotFound, errText: "btc-usd spot"},
		{name: "delimiter dropped with hasDelimiter", symbol: "btc-usd", hasDelimiter: true},
		{name: "upper case symbol", symbol: "BTCUSD"},
		{name: "upper case last byte", symbol: "btcusD"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := p.matchSymbol(tc.symbol, asset.Spot, tc.hasDelimiter)
			if tc.err != nil {
				require.ErrorIs(t, err, tc.err, "matchSymbol must return the expected error")
				assert.ErrorContains(t, err, tc.errText, "matchSymbol's error should name the key and asset")
				return
			}
			require.NoError(t, err, "matchSymbol must not error")
			assert.True(t, got.Equal(NewBTCUSD()), "matchSymbol should return the matching pair")
		})
	}
}

func TestIndexForMatch(t *testing.T) {
	t.Parallel()

	indexForMatch := func(p *PairsManager, a asset.Item) (map[string]*Pair, error) {
		p.mutex.RLock()
		defer p.mutex.RUnlock()
		return p.indexForMatch(a)
	}

	t.Run("manager without a matcher", func(t *testing.T) {
		t.Parallel()
		p := &PairsManager{Pairs: FullStore{asset.Spot: {Available: Pairs{NewBTCUSD()}}}}
		_, err := indexForMatch(p, asset.Spot)
		assert.ErrorIs(t, err, errPairMatcherIsNil, "indexForMatch should error without a matcher")
	})

	t.Run("asset without pairs", func(t *testing.T) {
		t.Parallel()
		p := new(PairsManager)
		require.NoError(t, p.StorePairs(asset.Spot, Pairs{NewBTCUSD()}, false), "StorePairs must not error")
		symbols, err := indexForMatch(p, asset.Futures)
		require.NoError(t, err, "indexForMatch must not error for an asset without pairs")
		assert.Nil(t, symbols, "indexForMatch should return no index for an asset without pairs")
		assert.NotContains(t, p.matcher, asset.Futures, "indexForMatch should not index an asset without pairs")
	})

	t.Run("indexes an unindexed asset", func(t *testing.T) {
		t.Parallel()
		p := new(PairsManager)
		require.NoError(t, p.StorePairs(asset.Spot, Pairs{NewBTCUSD()}, false), "StorePairs must not error")
		symbols, err := indexForMatch(p, asset.Spot)
		require.NoError(t, err, "indexForMatch must not error")
		require.Contains(t, symbols, "btcusd", "indexForMatch must return the asset's index")
		assert.True(t, symbols["btcusd"].Equal(NewBTCUSD()), "indexForMatch should return the pair under its key")
		assert.Contains(t, p.matcher, asset.Spot, "indexForMatch should keep the asset's index")
	})
}

func TestIndexOnFirstMatch(t *testing.T) {
	t.Parallel()

	t.Run("manager without a matcher", func(t *testing.T) {
		t.Parallel()
		p := &PairsManager{Pairs: FullStore{asset.Spot: {Available: Pairs{NewBTCUSD()}}}}
		p.indexOnFirstMatch(asset.Spot)
		assert.Nil(t, p.matcher, "indexOnFirstMatch should not create a matcher")
	})

	t.Run("indexes an unindexed asset", func(t *testing.T) {
		t.Parallel()
		p := new(PairsManager)
		require.NoError(t, p.StorePairs(asset.Spot, Pairs{NewBTCUSD()}, false), "StorePairs must not error")
		p.indexOnFirstMatch(asset.Spot)
		_, ok := matcherKey{Symbol: "btcusd", Asset: asset.Spot}.lookup(p)
		assert.True(t, ok, "indexOnFirstMatch should index the asset")
	})

	t.Run("keeps an index built while it waited for the lock", func(t *testing.T) {
		t.Parallel()
		p := new(PairsManager)
		require.NoError(t, p.StorePairs(asset.Spot, Pairs{NewBTCUSD()}, false), "StorePairs must not error")
		sentinel := NewPairWithDelimiter("SENT", "INEL", "-")
		p.matcher[asset.Spot] = map[string]*Pair{"sentinel": &sentinel}
		p.indexOnFirstMatch(asset.Spot)
		_, ok := matcherKey{Symbol: "sentinel", Asset: asset.Spot}.lookup(p)
		assert.True(t, ok, "indexOnFirstMatch should not index an asset already indexed")
	})

	t.Run("asset without pairs", func(t *testing.T) {
		t.Parallel()
		p := new(PairsManager)
		require.NoError(t, p.StorePairs(asset.Spot, Pairs{NewBTCUSD()}, false), "StorePairs must not error")
		p.indexOnFirstMatch(asset.Futures)
		_, indexed := p.matcher[asset.Futures]
		assert.False(t, indexed, "indexOnFirstMatch should not index an asset without pairs")
	})
}

func TestMatchKey(t *testing.T) {
	t.Parallel()

	option := NewPair(BTC, testCode("26NOV24-92000-C"))
	accented := NewPair(testCode("ÄPFEL"), USDT)
	accentedQuote := NewPair(testCode("X"), testCode("ÄPFEL"))
	long := NewPair(testCode(strings.Repeat("LONG", 10)), testCode(strings.Repeat("QUOTE", 6)))
	symbols := make(map[string]*Pair)
	for _, pair := range []Pair{NewBTCUSD(), option, accented, accentedQuote, long} {
		symbols[pair.Base.Lower().String()+pair.Quote.Lower().String()] = &pair
	}

	for _, tc := range []struct {
		name         string
		symbol       string
		start        int
		hasDelimiter bool
		want         Pair
	}{
		{name: "upper case symbol", symbol: "BTCUSD", want: NewBTCUSD()},
		{name: "keeps the bytes before start", symbol: "btcUSD", start: 3, want: NewBTCUSD()},
		{name: "drops only the first delimiter", symbol: "BTC-26NOV24-92000-C", hasDelimiter: true, want: option},
		{name: "non-ASCII symbol", symbol: "ÄPFELUSDT", want: accented},
		{name: "delimiter before a non-ASCII byte", symbol: "X-ÄPFEL", hasDelimiter: true, want: accentedQuote},
		{name: "key longer than the buffer", symbol: strings.ToUpper(long.Base.String() + long.Quote.String()), want: long},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := matchKey(symbols, tc.symbol, tc.start, asset.Spot, tc.hasDelimiter)
			require.NoError(t, err, "matchKey must not error")
			assert.True(t, got.Equal(tc.want), "matchKey should return the matching pair")
		})
	}

	for _, tc := range []struct {
		name         string
		symbol       string
		hasDelimiter bool
		key          string
	}{
		{name: "delimiter kept without hasDelimiter", symbol: "BTC-USD", key: "btc-usd"},
		{name: "missing non-ASCII pair", symbol: "ÄBC-USDT", hasDelimiter: true, key: "äbcusdt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := matchKey(symbols, tc.symbol, 0, asset.Spot, tc.hasDelimiter)
			require.ErrorIs(t, err, ErrPairNotFound, "matchKey must error for a missing pair")
			assert.ErrorContains(t, err, tc.key, "matchKey's error should name the key")
		})
	}
}

func TestWithoutDelimiter(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		symbol       string
		hasDelimiter bool
		want         string
	}{
		{name: "without hasDelimiter", symbol: "BTC-USD", want: "BTC-USD"},
		{name: "no punctuation", symbol: "BTCUSD", hasDelimiter: true, want: "BTCUSD"},
		{name: "first of several punctuation characters", symbol: "BTC-26NOV24-92000-C", hasDelimiter: true, want: "BTC26NOV24-92000-C"},
		{name: "underscore", symbol: "btc_usd", hasDelimiter: true, want: "btcusd"},
		{name: "after a non-ASCII character", symbol: "ÄPFEL/USDT", hasDelimiter: true, want: "ÄPFELUSDT"},
		{name: "multi-byte character before the delimiter", symbol: "grán-usdt", hasDelimiter: true, want: "gránusdt"},
		{name: "symbol characters are not punctuation", symbol: "BTC$USD", hasDelimiter: true, want: "BTC$USD"},
		{name: "empty symbol", hasDelimiter: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, withoutDelimiter(tc.symbol, tc.hasDelimiter), "withoutDelimiter should return the expected symbol")
		})
	}
}

func TestKeyBytes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		bytes string
		class uint8
	}{
		{name: "upper case letters", bytes: "AMZ", class: keyByteChanges},
		{name: "non-ASCII bytes", bytes: "\x80\xc3\xff", class: keyByteChanges},
		{name: "punctuation", bytes: "-_/.:", class: keyByteDelimits},
		{name: "lower case letters, digits and symbols", bytes: "amz09$+^", class: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for i := range len(tc.bytes) {
				assert.Equalf(t, tc.class, keyBytes[tc.bytes[i]], "keyBytes should classify %q", tc.bytes[i])
			}
		})
	}
}

func TestStore(t *testing.T) {
	t.Parallel()
	availPairs, err := NewPairsFromStrings([]string{"BTC-USD", "LTC-USD"})
	if err != nil {
		t.Fatal(err)
	}

	enabledPairs, err := NewPairsFromStrings([]string{"BTC-USD"})
	if err != nil {
		t.Fatal(err)
	}

	p := initTest(t)

	err = p.Store(asset.Futures,
		&PairStore{
			Available: availPairs,
			Enabled:   enabledPairs,
			RequestFormat: &PairFormat{
				Uppercase: true,
			},
			ConfigFormat: &PairFormat{
				Uppercase: true,
				Delimiter: "-",
			},
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	f, err := p.Get(asset.Futures)
	if err != nil {
		t.Fatal(err)
	}

	if f == nil {
		t.Error("Futures assets shouldn't be nil")
	}

	err = p.Store(asset.Empty, nil)
	require.ErrorIs(t, err, asset.ErrNotSupported)

	err = p.Store(asset.Futures, nil)
	require.ErrorIs(t, err, errPairStoreIsNil)

	t.Run("drops only the stored asset's index", func(t *testing.T) {
		t.Parallel()
		p := initTest(t)
		for _, a := range []asset.Item{asset.Spot, asset.Futures} {
			_, err := p.Match("ltcusd", a)
			require.NoError(t, err, "Match must find a stored pair")
		}
		sentinel := NewPairWithDelimiter("SENT", "INEL", "-")
		p.matcher[asset.Spot]["sentinel"] = &sentinel
		require.NoError(t, p.Store(asset.Futures, &PairStore{Available: Pairs{NewPairWithDelimiter("ETH", "USD", "-")}}), "Store must not error")
		_, err := p.Match("ethusd", asset.Futures)
		assert.NoError(t, err, "Match should find a pair stored by Store")
		_, err = p.Match("ltcusd", asset.Futures)
		assert.ErrorIs(t, err, ErrPairNotFound, "Match should not find a pair replaced by Store")
		_, err = p.Match("sentinel", asset.Spot)
		assert.NoError(t, err, "Store should leave other assets' indexes untouched")
	})

	t.Run("drops the index of an emptied asset", func(t *testing.T) {
		t.Parallel()
		p := initTest(t)
		_, err := p.Match("btcusd", asset.Spot)
		require.NoError(t, err, "Match must find a stored pair")
		require.NoError(t, p.Store(asset.Spot, &PairStore{}), "Store must not error")
		_, err = p.Match("btcusd", asset.Spot)
		assert.ErrorIs(t, err, ErrPairNotFound, "Match should not find a pair of an asset stored empty")
	})

	t.Run("a manager without a matcher matches every asset", func(t *testing.T) {
		t.Parallel()
		p := &PairsManager{Pairs: FullStore{asset.Spot: {Available: Pairs{NewBTCUSD(), NewPair(LTC, USD)}}}}
		require.NoError(t, p.Store(asset.Futures, &PairStore{Available: Pairs{NewPairWithDelimiter("ETH", "USD", "-")}}), "Store must not error")
		_, err := p.Match("ethusd", asset.Futures)
		assert.NoError(t, err, "Match should find a pair stored by Store")
		got, err := p.Match("ltcusd", asset.Spot)
		require.NoError(t, err, "Match must find another asset's pair once Store has given the manager a matcher")
		assert.Equal(t, NewPair(LTC, USD), got, "Match should return the other asset's stored pair")
	})
}

func TestDelete(t *testing.T) {
	t.Parallel()
	p := initTest(t)

	p.Pairs = nil
	p.Delete(asset.Spot)

	btcusdPairs, err := NewPairsFromStrings([]string{"BTC-USD"})
	if err != nil {
		t.Fatal(err)
	}

	err = p.Store(asset.Spot, &PairStore{Available: btcusdPairs})
	if err != nil {
		t.Fatal(err)
	}

	p.Delete(asset.UpsideProfitContract)
	spotPS, err := p.Get(asset.Spot)
	if err != nil {
		t.Fatal(err)
	}

	if spotPS == nil {
		t.Error("AssetTypeSpot should exist")
	}

	p.Delete(asset.Spot)

	if _, err := p.Get(asset.Spot); err == nil {
		t.Error("Delete should have deleted AssetTypeSpot")
	}
	_, err = p.Match("btcusd", asset.Spot)
	assert.ErrorIs(t, err, ErrPairNotFound, "Match should not find pairs of a deleted asset")
}

func TestGetPairs(t *testing.T) {
	t.Parallel()
	p := initTest(t)

	p.Pairs = nil
	pairs, err := p.GetPairs(asset.Spot, true)
	if err != nil {
		t.Fatal(err)
	}

	if pairs != nil {
		t.Fatal("pairs shouldn't be populated")
	}

	p = initTest(t)
	pairs, err = p.GetPairs(asset.Spot, true)
	if err != nil {
		t.Fatal(err)
	}
	if pairs == nil {
		t.Fatal("pairs should be populated")
	}

	pairs, err = p.GetPairs(asset.Empty, true)
	require.ErrorIs(t, err, asset.ErrNotSupported)

	if pairs != nil {
		t.Fatal("pairs shouldn't be populated")
	}

	superfluous := NewPair(DASH, USDT)
	newPairs := p.Pairs[asset.Spot].Enabled.Add(superfluous)
	p.Pairs[asset.Spot].Enabled = newPairs

	_, err = p.GetPairs(asset.Spot, true)
	if err == nil {
		t.Fatal("error cannot be nil")
	}
}

func TestStoreFormat(t *testing.T) {
	t.Parallel()
	p := &PairsManager{}

	err := p.StoreFormat(0, &PairFormat{Delimiter: "~"}, true)
	require.ErrorIs(t, err, asset.ErrNotSupported)

	err = p.StoreFormat(asset.Spot, nil, true)
	require.ErrorIs(t, err, ErrPairFormatIsNil)

	err = p.StoreFormat(asset.Spot, &PairFormat{Delimiter: "~"}, true)
	require.NoError(t, err)

	ps, err := p.Get(asset.Spot)
	if err != nil {
		t.Fatal(err)
	}

	if ps.ConfigFormat.Delimiter != "~" {
		t.Fatal("unexpected value")
	}

	err = p.StoreFormat(asset.Spot, &PairFormat{Delimiter: "/"}, false)
	require.NoError(t, err)

	ps, err = p.Get(asset.Spot)
	if err != nil {
		t.Fatal(err)
	}

	if ps.RequestFormat.Delimiter != "/" {
		t.Fatal("unexpected value")
	}
}

func TestStorePairs(t *testing.T) {
	t.Parallel()
	p := initTest(t)

	err := p.StorePairs(0, nil, false)
	require.ErrorIs(t, err, asset.ErrNotSupported)

	p.Pairs = nil

	ethusdPairs, err := NewPairsFromStrings([]string{"ETH-USD"})
	if err != nil {
		t.Fatal(err)
	}

	err = p.StorePairs(asset.Spot, ethusdPairs, false)
	require.NoError(t, err)

	pairs, err := p.GetPairs(asset.Spot, false)
	if err != nil {
		t.Fatal(err)
	}

	ethusd, err := NewPairFromString("ETH-USD")
	if err != nil {
		t.Fatal(err)
	}

	if !pairs.Contains(ethusd, true) {
		t.Errorf("TestStorePairs failed, unexpected result")
	}

	p = initTest(t)
	err = p.StorePairs(asset.Spot, ethusdPairs, false)
	require.NoError(t, err)

	pairs, err = p.GetPairs(asset.Spot, false)
	if err != nil {
		t.Fatal(err)
	}

	if pairs == nil {
		t.Errorf("pairs should be populated")
	}

	if !pairs.Contains(ethusd, true) {
		t.Errorf("TestStorePairs failed, unexpected result")
	}

	ethkrwPairs, err := NewPairsFromStrings([]string{"ETH-KRW"})
	if err != nil {
		t.Error(err)
	}

	err = p.StorePairs(asset.Futures, ethkrwPairs, true)
	require.NoError(t, err)

	err = p.StorePairs(asset.Futures, ethkrwPairs, false)
	require.NoError(t, err)

	pairs, err = p.GetPairs(asset.Futures, true)
	if err != nil {
		t.Fatal(err)
	}

	if pairs == nil {
		t.Errorf("pairs futures should be populated")
	}

	ethkrw, err := NewPairFromString("ETH-KRW")
	if err != nil {
		t.Error(err)
	}

	if !pairs.Contains(ethkrw, true) {
		t.Errorf("TestStorePairs failed, unexpected result")
	}

	t.Run("available pairs drop only their asset's index", func(t *testing.T) {
		t.Parallel()
		p := initTest(t)
		for _, a := range []asset.Item{asset.Spot, asset.Futures} {
			_, err := p.Match("btcusd", a)
			require.NoError(t, err, "Match must find a stored pair")
		}
		sentinel := NewPairWithDelimiter("SENT", "INEL", "-")
		p.matcher[asset.Futures]["sentinel"] = &sentinel
		require.NoError(t, p.StorePairs(asset.Spot, ethusdPairs, false), "StorePairs must not error")
		_, err := p.Match("ethusd", asset.Spot)
		assert.NoError(t, err, "Match should find a pair stored by StorePairs")
		_, err = p.Match("btcusd", asset.Spot)
		assert.ErrorIs(t, err, ErrPairNotFound, "Match should not find a pair replaced by StorePairs")
		_, err = p.Match("sentinel", asset.Futures)
		assert.NoError(t, err, "StorePairs should leave other assets' indexes untouched")
	})

	t.Run("a manager without a matcher matches every asset after available pairs are stored", func(t *testing.T) {
		t.Parallel()
		btckrw := NewPairWithDelimiter("BTC", "KRW", "-")
		p := &PairsManager{Pairs: FullStore{asset.Futures: {Available: Pairs{ethkrw, btckrw}}}}
		require.NoError(t, p.StorePairs(asset.Spot, ethusdPairs, false), "StorePairs must not error")
		_, err := p.Match("ethusd", asset.Spot)
		assert.NoError(t, err, "Match should find a pair stored by StorePairs")
		got, err := p.Match("btckrw", asset.Futures)
		require.NoError(t, err, "Match must find another asset's pair once StorePairs has given the manager a matcher")
		assert.Equal(t, btckrw, got, "Match should return the other asset's stored pair")
	})

	t.Run("enabled pairs missing from the available pairs are not added", func(t *testing.T) {
		t.Parallel()
		p := initTest(t)
		p.indexAsset(asset.Spot)
		sentinel := NewPairWithDelimiter("SENT", "INEL", "-")
		p.matcher[asset.Spot]["sentinel"] = &sentinel
		input := Pairs{NewPairWithDelimiter("BTC", "USD", "-"), ethkrw}
		require.NoError(t, p.StorePairs(asset.Spot, input, true), "StorePairs must not error")
		input[0] = NewPairWithDelimiter("XRP", "USD", "-")
		available, err := p.GetPairs(asset.Spot, false)
		require.NoError(t, err, "GetPairs must not error for available pairs")
		assert.False(t, available.Contains(ethkrw, true), "StorePairs should not add an enabled pair to the available pairs")
		assert.Len(t, available, 2, "StorePairs should leave the available pairs unchanged")
		enabled, err := p.GetPairs(asset.Spot, true)
		assert.ErrorIs(t, err, ErrPairNotContainedInAvailablePairs, "GetPairs should report an enabled pair missing from the available pairs")
		assert.True(t, enabled.Equal(Pairs{NewPairWithDelimiter("BTC", "USD", "-"), ethkrw}), "StorePairs should store a copy of every enabled pair")
		_, err = p.Match("ethkrw", asset.Spot)
		assert.ErrorIs(t, err, ErrPairNotFound, "Match should not find an enabled pair missing from the available pairs")
		_, err = p.Match("sentinel", asset.Spot)
		assert.NoError(t, err, "StorePairs should keep an asset's index when it stores enabled pairs")
	})

	t.Run("enabled pairs enable their asset", func(t *testing.T) {
		t.Parallel()
		p := initTest(t)
		require.NoError(t, p.StorePairs(asset.Futures, nil, true), "StorePairs must not error")
		assert.ErrorIs(t, p.IsAssetEnabled(asset.Futures), asset.ErrNotEnabled, "StorePairs should leave an asset disabled when it stores no enabled pairs")
		require.NoError(t, p.StorePairs(asset.Futures, Pairs{NewPairWithDelimiter("BTC", "USD", "-")}, true), "StorePairs must not error")
		assert.NoError(t, p.IsAssetEnabled(asset.Futures), "StorePairs should enable an asset when it stores enabled pairs")
		require.NoError(t, p.StorePairs(asset.Futures, nil, true), "StorePairs must not error")
		assert.NoError(t, p.IsAssetEnabled(asset.Futures), "StorePairs should leave an asset enabled when it stores no enabled pairs")
	})

	t.Run("enabled pairs already available leave the available pairs unchanged", func(t *testing.T) {
		t.Parallel()
		p := initTest(t)
		p.indexAsset(asset.Spot)
		sentinel := NewPairWithDelimiter("SENT", "INEL", "-")
		p.matcher[asset.Spot]["sentinel"] = &sentinel
		require.NoError(t, p.StorePairs(asset.Spot, Pairs{NewPairWithDelimiter("BTC", "USD", "-")}, true), "StorePairs must not error")
		available, err := p.GetPairs(asset.Spot, false)
		require.NoError(t, err, "GetPairs must not error for available pairs")
		assert.Len(t, available, 2, "StorePairs should not add an enabled pair already available")
		_, err = p.Match("sentinel", asset.Spot)
		assert.NoError(t, err, "StorePairs should keep an asset's index when every enabled pair is already available")
	})
}

func TestCopyAssetPairsFrom(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		src  *PairsManager
		a    asset.Item
		err  error
	}{
		{name: "invalid asset", src: new(PairsManager), a: asset.Empty, err: asset.ErrNotSupported},
		{name: "nil source", a: asset.Spot, err: ErrPairManagerNotInitialised},
		{name: "asset missing from the source", src: &PairsManager{Pairs: FullStore{}}, a: asset.Spot, err: asset.ErrNotSupported},
		{name: "nil source pair store", src: &PairsManager{Pairs: FullStore{asset.Spot: nil}}, a: asset.Spot, err: errPairStoreIsNil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIs(t, new(PairsManager).CopyAssetPairsFrom(tc.src, tc.a), tc.err, "CopyAssetPairsFrom should return the expected error")
		})
	}

	t.Run("same manager", func(t *testing.T) {
		t.Parallel()
		p := initTest(t)
		require.NoError(t, p.CopyAssetPairsFrom(p, asset.Futures), "CopyAssetPairsFrom must not error copying a manager onto itself")
		available, err := p.GetPairs(asset.Futures, false)
		require.NoError(t, err, "GetPairs must not error")
		assert.Len(t, available, 2, "CopyAssetPairsFrom should keep the pairs of a manager copied onto itself")
		assert.NoError(t, p.IsAssetEnabled(asset.Futures), "CopyAssetPairsFrom should enable a shared asset with enabled pairs, as StorePairs does")
	})

	t.Run("same manager without enabled pairs or an index", func(t *testing.T) {
		t.Parallel()
		p := &PairsManager{Pairs: FullStore{asset.Futures: {Available: Pairs{NewBTCUSD()}, Enabled: Pairs{}}}}
		require.NoError(t, p.CopyAssetPairsFrom(p, asset.Futures), "CopyAssetPairsFrom must not error copying a manager onto itself")
		assert.ErrorIs(t, p.IsAssetEnabled(asset.Futures), asset.ErrNotEnabled, "CopyAssetPairsFrom should leave a shared asset without enabled pairs disabled")
		assert.Empty(t, p.Pairs[asset.Futures].Enabled, "CopyAssetPairsFrom should not enable a shared asset's available pairs")
		_, err := p.Match("btcusd", asset.Futures)
		assert.NoError(t, err, "Match should find a copied pair in a manager that had no index")
	})

	t.Run("copies pairs and enabled state, keeping formats", func(t *testing.T) {
		t.Parallel()
		src := initTest(t)
		dst := new(PairsManager)
		reqFmt := &PairFormat{Uppercase: true}
		cfgFmt := &PairFormat{Uppercase: true, Delimiter: "~"}
		require.NoError(t, dst.StoreFormat(asset.Spot, reqFmt, false), "StoreFormat must not error")
		require.NoError(t, dst.StoreFormat(asset.Spot, cfgFmt, true), "StoreFormat must not error")
		require.NoError(t, dst.StorePairs(asset.Futures, Pairs{NewPairWithDelimiter("ETH", "USD", "-")}, false), "StorePairs must not error")
		dst.indexAsset(asset.Futures)
		sentinel := NewPairWithDelimiter("SENT", "INEL", "-")
		dst.matcher[asset.Futures]["sentinel"] = &sentinel
		dst.indexAsset(asset.Spot)

		require.NoError(t, dst.CopyAssetPairsFrom(src, asset.Spot), "CopyAssetPairsFrom must not error")
		assert.NoError(t, dst.IsAssetEnabled(asset.Spot), "CopyAssetPairsFrom should copy an enabled asset as enabled")
		gotReqFmt, err := dst.GetFormat(asset.Spot, true)
		require.NoError(t, err, "GetFormat must not error")
		assert.Equal(t, *reqFmt, gotReqFmt, "CopyAssetPairsFrom should keep the request format")
		gotCfgFmt, err := dst.GetFormat(asset.Spot, false)
		require.NoError(t, err, "GetFormat must not error")
		assert.Equal(t, *cfgFmt, gotCfgFmt, "CopyAssetPairsFrom should keep the config format")
		enabled, err := dst.GetPairs(asset.Spot, true)
		require.NoError(t, err, "GetPairs must not error")
		assert.True(t, enabled.Equal(Pairs{NewBTCUSD()}), "CopyAssetPairsFrom should copy the enabled pairs")
		_, indexed := dst.matcher[asset.Spot]
		assert.False(t, indexed, "CopyAssetPairsFrom should drop the asset's index")
		got, err := dst.Match("ltcusd", asset.Spot)
		require.NoError(t, err, "Match must find a copied available pair")
		assert.Equal(t, "LTC-USD", got.String(), "Match should return the copied pair")
		_, err = dst.Match("sentinel", asset.Futures)
		assert.NoError(t, err, "CopyAssetPairsFrom should leave other assets' indexes")

		src.Pairs[asset.Spot].Available[0] = NewPair(XRP, USD)
		src.Pairs[asset.Spot].Enabled[0] = NewPair(XRP, USD)
		available, err := dst.GetPairs(asset.Spot, false)
		require.NoError(t, err, "GetPairs must not error")
		assert.False(t, available.Contains(NewPair(XRP, USD), true), "CopyAssetPairsFrom should copy rather than share the pairs")
		assert.False(t, dst.Pairs[asset.Spot].Enabled.Contains(NewPair(XRP, USD), true), "CopyAssetPairsFrom should copy rather than share the enabled pairs")
	})

	t.Run("copies a disabled asset as disabled", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			dst  *PairsManager
		}{
			{name: "asset new to the destination", dst: new(PairsManager)},
			{name: "asset enabled in the destination", dst: &PairsManager{Pairs: FullStore{asset.Futures: {AssetEnabled: true}}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				require.NoError(t, tc.dst.CopyAssetPairsFrom(initTest(t), asset.Futures), "CopyAssetPairsFrom must not error")
				assert.ErrorIs(t, tc.dst.IsAssetEnabled(asset.Futures), asset.ErrNotEnabled, "CopyAssetPairsFrom should copy a disabled asset with enabled pairs as disabled")
			})
		}
	})

	t.Run("replaces the destination's pairs and enabled state", func(t *testing.T) {
		t.Parallel()
		btc, xrp := Pairs{NewBTCUSD()}, Pairs{NewPair(XRP, USD)}
		both := Pairs{NewBTCUSD(), NewPair(XRP, USD)}
		for _, tc := range []struct {
			name     string
			src, dst *PairStore
		}{
			{name: "disabled asset with a different enabled pair", src: &PairStore{Available: both, Enabled: btc}, dst: &PairStore{AssetEnabled: true, Available: both, Enabled: xrp}},
			{name: "enabled asset without pairs", src: &PairStore{AssetEnabled: true}, dst: &PairStore{Available: xrp, Enabled: xrp}},
			{name: "pair added", src: &PairStore{AssetEnabled: true, Available: both, Enabled: both}, dst: &PairStore{AssetEnabled: true, Available: btc, Enabled: btc}},
			{name: "pair removed", src: &PairStore{AssetEnabled: true, Available: btc, Enabled: btc}, dst: &PairStore{AssetEnabled: true, Available: both, Enabled: both}},
			{name: "enabled pair no longer available", src: &PairStore{Available: xrp, Enabled: btc}, dst: &PairStore{Available: btc, Enabled: btc}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				dst := &PairsManager{Pairs: FullStore{asset.Futures: tc.dst}, matcher: map[asset.Item]map[string]*Pair{}}
				dst.indexAsset(asset.Futures)
				require.NoError(t, dst.CopyAssetPairsFrom(&PairsManager{Pairs: FullStore{asset.Futures: tc.src}}, asset.Futures), "CopyAssetPairsFrom must not error")
				assert.Equal(t, tc.src, dst.Pairs[asset.Futures], "CopyAssetPairsFrom should replace the destination's pairs and enabled state")
				for _, pair := range both {
					_, err := dst.Match(pair.String(), asset.Futures)
					assert.Equalf(t, tc.src.Available.Contains(pair, true), err == nil, "Match should agree with the source on whether %s is available", pair)
				}
			})
		}
	})
}

func TestDisablePair(t *testing.T) {
	t.Parallel()
	p := initTest(t)

	err := p.DisablePair(asset.Empty, EMPTYPAIR)
	assert.ErrorIs(t, err, asset.ErrNotSupported, "Empty asset should error")

	err = p.DisablePair(asset.Spot, EMPTYPAIR)
	assert.ErrorIs(t, err, ErrCurrencyPairEmpty, "Empty pair should error")

	p.Pairs = nil
	err = p.DisablePair(asset.Spot, NewBTCUSD())
	assert.ErrorIs(t, err, ErrPairManagerNotInitialised, "Uninitialised PairManager should error")

	p = initTest(t)
	err = p.DisablePair(asset.CoinMarginedFutures, EMPTYPAIR)
	assert.ErrorIs(t, err, ErrCurrencyPairEmpty, "Non-existent asset type should error")

	p.Pairs[asset.Spot] = nil
	err = p.DisablePair(asset.Spot, EMPTYPAIR)
	assert.ErrorIs(t, err, ErrCurrencyPairEmpty, "Empty pair store should error")

	p = initTest(t)
	err = p.DisablePair(asset.Spot, NewPair(LTC, USD))
	assert.ErrorIs(t, err, ErrPairNotFound, "Not Enabled pair should error")

	err = p.DisablePair(asset.Spot, NewBTCUSD())
	assert.NoError(t, err, "DisablePair should not error")
}

func TestEnablePair(t *testing.T) {
	t.Parallel()
	p := initTest(t)
	require.ErrorIs(t, p.EnablePair(asset.Empty, NewBTCUSD()), asset.ErrNotSupported)

	p.Pairs = nil
	// Test enabling a pair when the pair manager is not initialised
	if err := p.EnablePair(asset.Spot, NewBTCUSD()); err == nil {
		t.Error("unexpected result")
	}

	// Test asset type which doesn't exist
	p = initTest(t)
	if err := p.EnablePair(asset.Futures, EMPTYPAIR); err == nil {
		t.Error("unexpected result")
	}

	// Test asset type which has an empty pair store
	p.Pairs[asset.Spot] = nil
	if err := p.EnablePair(asset.Spot, EMPTYPAIR); err == nil {
		t.Error("unexpected result")
	}

	// Test enabling a pair which isn't in the list of available pairs
	p = initTest(t)
	if err := p.EnablePair(asset.Spot, NewPair(ETH, USD)); err == nil {
		t.Error("unexpected result")
	}

	// Test enabling a pair which already is enabled
	if err := p.EnablePair(asset.Spot, NewBTCUSD()); err == nil {
		t.Error("unexpected result")
	}

	// Test enabling a valid pair
	if err := p.EnablePair(asset.Spot, NewPair(LTC, USD)); err != nil {
		t.Error("unexpected result")
	}
}

func TestAssetEnabled(t *testing.T) {
	t.Parallel()
	p := initTest(t)

	err := p.IsAssetEnabled(asset.Empty)
	assert.ErrorIs(t, err, asset.ErrNotSupported)

	p.Pairs = nil

	// Test enabling a pair when the pair manager is not initialised
	err = p.IsAssetEnabled(asset.Spot)
	assert.ErrorIs(t, err, ErrPairManagerNotInitialised)

	err = p.SetAssetEnabled(asset.Spot, true)
	assert.ErrorIs(t, err, ErrPairManagerNotInitialised)

	// Test asset type which doesn't exist
	p = initTest(t)

	p.Pairs[asset.Spot].AssetEnabled = false

	err = p.IsAssetEnabled(asset.Spot)
	assert.ErrorIs(t, err, asset.ErrNotEnabled)

	err = p.SetAssetEnabled(asset.Spot, false)
	assert.NoError(t, err)

	err = p.SetAssetEnabled(asset.Spot, false)
	assert.NoError(t, err, "Setting to disabled twice should not error")

	err = p.IsAssetEnabled(asset.Spot)
	assert.ErrorIs(t, err, asset.ErrNotEnabled)

	err = p.SetAssetEnabled(asset.Spot, true)
	assert.NoError(t, err)

	err = p.SetAssetEnabled(asset.Spot, true)
	assert.NoError(t, err, "Setting to enabled twice should not error")

	err = p.IsAssetEnabled(asset.Spot)
	assert.NoError(t, err, "IsAssetEnabled should not error")
}

// TestFullStoreUnmarshalMarshal tests JSON Marshal and Unmarshal
func TestFullStoreUnmarshalMarshal(t *testing.T) {
	t.Parallel()
	um := make(FullStore)
	um[asset.Spot] = &PairStore{AssetEnabled: true}

	data, err := json.Marshal(um)
	if err != nil {
		t.Fatal(err)
	}

	if string(data) != `{"spot":{"assetEnabled":true,"enabled":"","available":""}}` {
		t.Fatal("unexpected value")
	}

	var another FullStore
	err = json.Unmarshal(data, &another)
	require.NoError(t, err)

	if _, ok := another[asset.Spot]; !ok {
		t.Fatal("expected values to be associated with spot")
	}

	data = []byte(`{123:{"assetEnabled":null,"enabled":"","available":""}}`)
	err = json.Unmarshal(data, &another)
	assert.Error(t, err, "Unmarshal should error with invalid asset type")

	data = []byte(`{"bro":{"assetEnabled":null,"enabled":"","available":""}}`)
	err = json.Unmarshal(data, &another)
	require.ErrorIs(t, err, asset.ErrNotSupported)
}

func TestIsPairAvailable(t *testing.T) {
	t.Parallel()
	pm := initTest(t)
	cp := NewPairWithDelimiter("BTC", "USD", "-")
	ok, err := pm.IsPairAvailable(cp, asset.Spot)
	require.NoError(t, err, "IsPairAvailable must not error")
	assert.True(t, ok, "IsPairAvailable should return correct value for an available and enabled pair")

	ok, err = pm.IsPairAvailable(NewPair(SAFE, MOONRISE), asset.Spot)
	require.NoError(t, err, "IsPairAvailable must not error")
	assert.False(t, ok, "IsPairAvailable should return correct value for an non-existent")

	ok, err = pm.IsPairAvailable(cp, asset.Futures)
	require.NoError(t, err, "IsPairAvailable must not error")
	assert.False(t, ok, "IsPairAvailable should return false for a disabled asset type")

	cp = NewPairWithDelimiter("XRP", "DOGE", "-")
	ok, err = pm.IsPairAvailable(cp, asset.Spot)
	require.NoError(t, err, "IsPairAvailable must not error")
	assert.False(t, ok, "IsPairAvailable should return false for non-existent pair")

	_, err = pm.IsPairAvailable(cp, asset.PerpetualSwap)
	assert.ErrorIs(t, err, ErrAssetNotFound, "Should error when asset is not found")

	_, err = pm.IsPairAvailable(cp, asset.Item(1337))
	assert.ErrorIs(t, err, asset.ErrNotSupported, "Should error when asset is not supported")

	pm.Pairs[asset.PerpetualSwap] = &PairStore{}
	_, err = pm.IsPairAvailable(cp, asset.PerpetualSwap)
	require.NoError(t, err, "Must not error when store is empty")

	_, err = pm.IsPairAvailable(EMPTYPAIR, asset.PerpetualSwap)
	assert.ErrorIs(t, err, ErrCurrencyPairEmpty, "Should error when currency pair is empty")
}

func TestIsPairEnabled(t *testing.T) {
	t.Parallel()
	pm := initTest(t)
	cp := NewPairWithDelimiter("BTC", "USD", "-")
	enabled, err := pm.IsPairEnabled(cp, asset.Spot)
	require.NoError(t, err)
	assert.True(t, enabled, "IsPairEnabled should return true when pair is enabled")

	enabled, err = pm.IsPairEnabled(NewPair(SAFE, MOONRISE), asset.Spot)
	require.NoError(t, err)
	assert.False(t, enabled, "IsPairEnabled should return false when pair does not exist")

	enabled, err = pm.IsPairEnabled(cp, asset.Futures)
	require.NoError(t, err)
	assert.False(t, enabled, "IsPairEnabled should return false when asset not enabled")

	cp = NewPairWithDelimiter("XRP", "DOGE", "-")
	enabled, err = pm.IsPairEnabled(cp, asset.Spot)
	require.NoError(t, err)
	assert.False(t, enabled, "IsPairEnabled should return false when pair not in enabled list")

	_, err = pm.IsPairEnabled(cp, asset.PerpetualSwap)
	assert.ErrorIs(t, err, ErrAssetNotFound)

	_, err = pm.IsPairEnabled(cp, asset.Item(1337))
	assert.ErrorIs(t, err, asset.ErrNotSupported)

	pm.Pairs[asset.PerpetualSwap] = &PairStore{}
	enabled, err = pm.IsPairEnabled(cp, asset.PerpetualSwap)
	require.NoError(t, err, "Must not error when store is empty")
	assert.False(t, enabled, "Should return false when store is empty")

	_, err = pm.IsPairEnabled(EMPTYPAIR, asset.PerpetualSwap)
	assert.ErrorIs(t, err, ErrCurrencyPairEmpty)

	t.Run("more pairs than are compared in turn", func(t *testing.T) {
		t.Parallel()
		all := make(Pairs, 2*enabledLinearMax)
		resplit := make(Pairs, len(all))
		for i := range all {
			all[i] = NewPairWithDelimiter("ENABLED"+strconv.Itoa(i), "USD_PERP", DashDelimiter)
			resplit[i] = NewPairWithDelimiter("ENABLED"+strconv.Itoa(i)+"-USD", "PERP", UnderscoreDelimiter)
		}
		const held = enabledLinearMax + 2 // Every change leaves this many enabled, so only the pairs themselves differ
		pm := new(PairsManager)
		for _, change := range []struct {
			name    string
			run     func() error
			enabled Pairs
		}{
			{"Store", func() error {
				return pm.Store(asset.Spot, &PairStore{AssetEnabled: true, Available: all, Enabled: all[:held], ConfigFormat: &PairFormat{Delimiter: DashDelimiter}})
			}, all[:held]},
			{"DisablePair and EnablePair", func() error {
				return common.AppendError(pm.DisablePair(asset.Spot, all[0]), pm.EnablePair(asset.Spot, all[held]))
			}, all[1 : held+1]},
			{"StorePairs", func() error { return pm.StorePairs(asset.Spot, all[2:held+2], true) }, all[2 : held+2]},
			{"CopyAssetPairsFrom", func() error {
				return pm.CopyAssetPairsFrom(&PairsManager{Pairs: FullStore{asset.Spot: {AssetEnabled: true, Available: all, Enabled: all[3 : held+3]}}}, asset.Spot)
			}, all[3 : held+3]},
			{"Load", func() error {
				pm.Load(&PairsManager{Pairs: FullStore{asset.Spot: {AssetEnabled: true, Available: all, Enabled: all[4 : held+4], ConfigFormat: &PairFormat{Delimiter: UnderscoreDelimiter}}}})
				return nil
			}, all[4 : held+4]},
			{"SetDelimitersFromConfig", pm.SetDelimitersFromConfig, resplit[4 : held+4]},
			{"assignment", func() error {
				pm.Pairs[asset.Spot].Enabled = slices.Clone(resplit[:held])
				return nil
			}, resplit[:held]},
		} {
			require.NoErrorf(t, change.run(), "%s must not error", change.name)
			// Serial, as the next change waits for this check. Each is made outside its case, so that any case can run by itself
			t.Run("after "+change.name, func(t *testing.T) {
				var wg sync.WaitGroup
				for range 4 {
					wg.Go(func() {
						for _, pair := range slices.Concat(all, resplit) {
							enabled, err := pm.IsPairEnabled(pair, asset.Spot)
							assert.NoError(t, err, "IsPairEnabled should not error")
							assert.Equalf(t, change.enabled.Contains(pair, true), enabled, "IsPairEnabled should report whether %s is enabled", pair)
						}
					})
				}
				wg.Wait()
			})
		}
	})
}

func TestEnabledContains(t *testing.T) {
	t.Parallel()
	pairs := make(Pairs, enabledLinearMax+1)
	for i := range pairs {
		pairs[i] = NewPair(NewCode("CONTAINS"+strconv.Itoa(i)), USD)
	}
	for _, enabled := range []Pairs{nil, pairs[:enabledLinearMax], pairs, slices.Concat(pairs, Pairs{NewPair(pairs[0].Base, USDT)})} {
		t.Run(strconv.Itoa(len(enabled))+" pairs", func(t *testing.T) {
			t.Parallel()
			p := new(PairsManager)
			for range 2 { // The second round reads the index the first one made
				for _, pair := range enabled {
					assert.Truef(t, p.enabledContains(asset.Spot, enabled, pair), "enabledContains should find %s", pair)
					assert.Falsef(t, p.enabledContains(asset.Spot, enabled, pair.Swap()), "enabledContains should not take %s for its reverse", pair)
				}
				assert.False(t, p.enabledContains(asset.Spot, enabled, NewBTCUSD()), "enabledContains should not find a pair that is not enabled")
			}
			_, indexed := p.enabledIndexes.Load(asset.Spot)
			assert.Equal(t, len(enabled) > enabledLinearMax, indexed, "enabledContains should index only more pairs than it compares in turn")
		})
	}

	t.Run("lists with the same first pair", func(t *testing.T) {
		t.Parallel()
		p := new(PairsManager) // Shared by the lists, as an index kept for one must not answer for the next
		longer := slices.Concat(pairs, Pairs{NewBTCUSD()})
		shorter := longer[:len(pairs)]
		changed := slices.Clone(shorter)
		changed[5] = NewBTCUSDT()
		checks := Pairs{NewBTCUSDT(), NewBTCUSD()}
		for _, enabled := range []Pairs{changed, longer, shorter, longer, shorter, changed, shorter, changed[:enabledLinearMax]} {
			for _, pair := range slices.Concat(checks, checks.Format(PairFormat{Delimiter: DashDelimiter})) {
				assert.Equalf(t, enabled.Contains(pair, true), p.enabledContains(asset.Spot, enabled, pair), "enabledContains should report whether %s is one of %d enabled pairs", pair, len(enabled))
			}
		}
	})
}

func BenchmarkIsPairEnabled(b *testing.B) {
	pairs := make(Pairs, 2000)
	for i := range pairs {
		pairs[i] = NewPair(testCode("BENCH"+strconv.Itoa(i)), USDT)
	}
	for _, enabled := range []Pairs{pairs[:enabledLinearMax], pairs} {
		b.Run(strconv.Itoa(len(enabled))+" enabled", func(b *testing.B) {
			p := new(PairsManager)
			require.NoError(b, p.StorePairs(asset.Options, enabled, true), "StorePairs must not error")
			last := enabled[len(enabled)-1]
			ok, err := p.IsPairEnabled(last, asset.Options) // Indexes the pairs before checks are timed
			require.NoError(b, err, "IsPairEnabled must not error")
			require.True(b, ok, "IsPairEnabled must find an enabled pair")
			b.ReportAllocs()
			for b.Loop() {
				if _, err := p.IsPairEnabled(last, asset.Options); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestEnsureOnePairEnabled(t *testing.T) {
	t.Parallel()
	p := NewBTCUSDT()
	pm := PairsManager{
		Pairs: map[asset.Item]*PairStore{
			asset.Futures: {},
			asset.Spot: {
				AssetEnabled: true,
				Available: []Pair{
					p,
				},
			},
		},
	}
	pair, item, err := pm.EnsureOnePairEnabled()
	assert.NoError(t, err)

	if len(pm.Pairs[asset.Spot].Enabled) != 1 {
		t.Errorf("received: '%v' but expected: '%v'", len(pm.Pairs[asset.Spot].Enabled), 1)
	}
	if item != asset.Spot || !pair.Equal(p) {
		t.Errorf("received: '%v %v' but expected: '%v %v'", item, p, asset.Spot, p)
	}

	pair, item, err = pm.EnsureOnePairEnabled()
	assert.NoError(t, err)

	if len(pm.Pairs[asset.Spot].Enabled) != 1 {
		t.Errorf("received: '%v' but expected: '%v'", len(pm.Pairs[asset.Spot].Enabled), 1)
	}

	if item != asset.Empty || !pair.Equal(EMPTYPAIR) {
		t.Errorf("received: '%v %v' but expected: '%v %v'", item, p, asset.Empty, EMPTYPAIR)
	}

	pm = PairsManager{
		Pairs: map[asset.Item]*PairStore{
			asset.Futures: {
				AssetEnabled: true,
				Available: []Pair{
					NewPair(BTC, USDC),
				},
			},
			asset.Spot: {
				AssetEnabled: true,
				Enabled: []Pair{
					p,
				},
				Available: []Pair{
					p,
				},
			},
		},
	}
	pair, item, err = pm.EnsureOnePairEnabled()
	assert.NoError(t, err)

	if len(pm.Pairs[asset.Spot].Enabled) != 1 {
		t.Errorf("received: '%v' but expected: '%v'", len(pm.Pairs[asset.Spot].Enabled), 1)
	}
	if len(pm.Pairs[asset.Futures].Enabled) != 0 {
		t.Errorf("received: '%v' but expected: '%v'", len(pm.Pairs[asset.Futures].Enabled), 0)
	}
	if item != asset.Empty || !pair.Equal(EMPTYPAIR) {
		t.Errorf("received: '%v %v' but expected: '%v %v'", item, p, asset.Empty, EMPTYPAIR)
	}

	pm = PairsManager{
		Pairs: map[asset.Item]*PairStore{
			asset.Futures: {
				AssetEnabled: true,
				Available:    []Pair{p},
			},
			asset.Options: {
				AssetEnabled: true,
				Available:    []Pair{},
			},
		},
	}
	pair, item, err = pm.EnsureOnePairEnabled()
	assert.NoError(t, err)

	if len(pm.Pairs[asset.Futures].Enabled) != 1 {
		t.Errorf("received: '%v' but expected: '%v'", len(pm.Pairs[asset.Futures].Enabled), 1)
	}
	if item != asset.Futures || !pair.Equal(p) {
		t.Errorf("received: '%v %v' but expected: '%v %v'", item, p, asset.Futures, p)
	}

	pm = PairsManager{
		Pairs: map[asset.Item]*PairStore{},
	}
	_, _, err = pm.EnsureOnePairEnabled()
	assert.ErrorIs(t, err, ErrCurrencyPairsEmpty)
}

func TestLoad(t *testing.T) {
	t.Parallel()
	fmt1 := &PairFormat{Uppercase: true}
	fmt2 := &PairFormat{Uppercase: true, Delimiter: DashDelimiter}
	p := NewBTCUSDT()
	tt := int64(1337)
	// newSeed gives each case a seed that no other case has loaded
	newSeed := func() *PairsManager {
		return &PairsManager{
			LastUpdated:     tt,
			UseGlobalFormat: true,
			ConfigFormat:    fmt1,
			RequestFormat:   fmt2,
			Pairs: map[asset.Item]*PairStore{
				asset.Futures: {
					AssetEnabled: true,
					Available:    []Pair{p},
				},
				asset.Options: {
					AssetEnabled: false,
					Available:    []Pair{},
				},
			},
		}
	}

	stale := NewPairWithDelimiter("OLD", "PAIR", "-")
	for _, tc := range []struct {
		name    string
		matcher map[asset.Item]map[string]*Pair
	}{
		{name: "new manager"},
		{name: "previous index", matcher: map[asset.Item]map[string]*Pair{asset.Futures: {"oldpair": &stale}}},
		{name: "previous index of an asset not loaded", matcher: map[asset.Item]map[string]*Pair{asset.Spot: {"oldpair": &stale}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			base := PairsManager{matcher: tc.matcher}
			base.Load(newSeed())
			assert.Empty(t, base.matcher, "Load should drop the previous index")
			assert.NotNil(t, base.matcher, "Load should leave a matcher, so the loaded pairs can be matched")
			assert.True(t, base.Pairs[asset.Futures].AssetEnabled, "Futures AssetEnabled should be true")
			assert.True(t, base.Pairs[asset.Futures].Available.Contains(p, true), "Futures Available Pairs should contain BTCUSDT")
			assert.False(t, base.Pairs[asset.Options].AssetEnabled, "Options AssetEnabled should be false")
			assert.Equal(t, tt, base.LastUpdated, "Last Updated should be correct")
			assert.Equal(t, fmt1.Uppercase, base.ConfigFormat.Uppercase, "ConfigFormat Uppercase should be correct")
			assert.Equal(t, fmt2.Delimiter, base.RequestFormat.Delimiter, "RequestFormat Delimiter should be correct")
			found, err := base.Match("BTCUSDT", asset.Futures)
			require.NoError(t, err, "Match must not error")
			assert.Equal(t, p, found, "Should find the right pair")
		})
	}
}

func TestClearIndex(t *testing.T) {
	t.Parallel()

	t.Run("creates the matcher of a manager without one", func(t *testing.T) {
		t.Parallel()
		pm := new(PairsManager)
		pm.clearIndex(asset.Spot)
		assert.NotNil(t, pm.matcher, "clearIndex should create the matcher")
		assert.Empty(t, pm.matcher, "clearIndex should not index any asset")
	})

	t.Run("drops only the asset's index", func(t *testing.T) {
		t.Parallel()
		btc, eth := NewBTCUSD(), NewPairWithDelimiter("ETH", "USD", "-")
		pm := &PairsManager{matcher: map[asset.Item]map[string]*Pair{
			asset.Spot:    {"btcusd": &btc},
			asset.Futures: {"ethusd": &eth},
		}}
		pm.clearIndex(asset.Spot)
		_, indexed := pm.matcher[asset.Spot]
		assert.False(t, indexed, "clearIndex should drop the asset's index")
		_, ok := matcherKey{Symbol: "ethusd", Asset: asset.Futures}.lookup(pm)
		assert.True(t, ok, "clearIndex should leave other assets' indexes")
	})
}

func TestIndexAsset(t *testing.T) {
	t.Parallel()

	eth := NewPairWithDelimiter("ETH", "USD", "-")
	old := NewPairWithDelimiter("OLD", "PAIR", "-")
	for _, tc := range []struct {
		name           string
		setup          func() *PairsManager
		wantKeys       []matcherKey
		wantAbsentKeys []matcherKey
	}{
		{
			name: "indexes the asset's available pairs",
			setup: func() *PairsManager {
				return &PairsManager{
					Pairs:   FullStore{asset.Spot: {Available: Pairs{NewBTCUSD(), eth}}},
					matcher: map[asset.Item]map[string]*Pair{},
				}
			},
			wantKeys: []matcherKey{{Symbol: "btcusd", Asset: asset.Spot}, {Symbol: "ethusd", Asset: asset.Spot}},
		},
		{
			name: "replaces the asset's entries",
			setup: func() *PairsManager {
				return &PairsManager{
					Pairs:   FullStore{asset.Spot: {Available: Pairs{NewBTCUSD()}}},
					matcher: map[asset.Item]map[string]*Pair{asset.Spot: {"oldpair": &old}},
				}
			},
			wantKeys:       []matcherKey{{Symbol: "btcusd", Asset: asset.Spot}},
			wantAbsentKeys: []matcherKey{{Symbol: "oldpair", Asset: asset.Spot}},
		},
		{
			name: "leaves other assets' entries",
			setup: func() *PairsManager {
				return &PairsManager{
					Pairs:   FullStore{asset.Spot: {Available: Pairs{NewBTCUSD()}}},
					matcher: map[asset.Item]map[string]*Pair{asset.Futures: {"ethusd": &eth}},
				}
			},
			wantKeys: []matcherKey{{Symbol: "btcusd", Asset: asset.Spot}, {Symbol: "ethusd", Asset: asset.Futures}},
		},
		{
			name: "empties the entries of an empty store",
			setup: func() *PairsManager {
				return &PairsManager{
					Pairs:   FullStore{asset.Spot: {}},
					matcher: map[asset.Item]map[string]*Pair{asset.Spot: {"oldpair": &old}},
				}
			},
			wantAbsentKeys: []matcherKey{{Symbol: "oldpair", Asset: asset.Spot}},
		},
		{
			name: "removes the entries of a nil store",
			setup: func() *PairsManager {
				return &PairsManager{
					Pairs:   FullStore{asset.Spot: nil},
					matcher: map[asset.Item]map[string]*Pair{asset.Spot: {"oldpair": &old}},
				}
			},
			wantAbsentKeys: []matcherKey{{Symbol: "oldpair", Asset: asset.Spot}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pm := tc.setup()
			pm.indexAsset(asset.Spot)
			for _, k := range tc.wantKeys {
				p, ok := k.lookup(pm)
				if !assert.Truef(t, ok, "matcher should contain key %v", k) {
					continue
				}
				if fs := pm.Pairs[k.Asset]; fs != nil {
					i := slices.IndexFunc(fs.Available, func(stored Pair) bool {
						return stored.Base.Lower().String()+stored.Quote.Lower().String() == k.Symbol
					})
					if assert.NotEqualf(t, -1, i, "stored pairs should hold key %v", k) {
						assert.Samef(t, &fs.Available[i], p, "matcher entry for key %v should point at its stored pair", k)
					}
				}
			}
			for _, k := range tc.wantAbsentKeys {
				_, ok := k.lookup(pm)
				assert.Falsef(t, ok, "matcher should not contain key %v", k)
			}
		})
	}
}

func TestSortAvailablePairs(t *testing.T) {
	t.Parallel()

	sentinelKey := matcherKey{Symbol: "sentinel", Asset: asset.Spot}
	sentinelPair := NewPairWithDelimiter("SENT", "INEL", "-")
	futuresKey := matcherKey{Symbol: "btcusd", Asset: asset.Futures}

	for _, tc := range []struct {
		name            string
		setup           func() *PairsManager
		nilReceiver     bool
		checkAvailable  bool
		wantAvailable   string
		checkMatch      bool
		wantMatch       string
		checkSentinel   bool
		wantSentinel    bool
		checkFuturesKey bool
		wantFuturesKey  bool
		checkMatcherLen bool
		wantMatcherLen  int

		checkFuturesMatch  bool
		wantFuturesMatched string
		checkIndexDropped  bool
	}{
		{
			name: "sorts unsorted available pairs and drops their index",
			setup: func() *PairsManager {
				pm := &PairsManager{
					Pairs: FullStore{
						asset.Spot: {
							Available: Pairs{
								NewPairWithDelimiter("ETH", "USD", "-"),
								NewPairWithDelimiter("ADA", "USD", "-"),
								NewPairWithDelimiter("BTC", "USD", "-"),
							},
						},
					},
				}
				pm.matcher = map[asset.Item]map[string]*Pair{}
				pm.indexAsset(asset.Spot)
				return pm
			},
			checkAvailable:    true,
			wantAvailable:     "ADA-USD,BTC-USD,ETH-USD",
			checkMatch:        true,
			wantMatch:         "BTC-USD",
			checkIndexDropped: true,
		},
		{
			name: "sorting a manager without a matcher makes every asset matchable",
			setup: func() *PairsManager {
				return &PairsManager{
					Pairs: FullStore{
						asset.Spot: {
							Available: Pairs{
								NewPairWithDelimiter("ETH", "USD", "-"),
								NewPairWithDelimiter("BTC", "USD", "-"),
							},
						},
						asset.Futures: {Available: Pairs{NewPair(ADA, USD), NewBTCUSD()}},
					},
				}
			},
			checkAvailable:     true,
			wantAvailable:      "BTC-USD,ETH-USD",
			checkMatch:         true,
			wantMatch:          "BTC-USD",
			checkFuturesMatch:  true,
			wantFuturesMatched: "BTCUSD",
		},
		{
			name: "noop when no store has more than one available pair",
			setup: func() *PairsManager {
				return &PairsManager{
					Pairs: FullStore{
						asset.Spot:    nil,
						asset.Futures: {Available: Pairs{NewBTCUSD()}},
					},
					matcher: map[asset.Item]map[string]*Pair{
						sentinelKey.Asset: {sentinelKey.Symbol: &sentinelPair},
					},
				}
			},
			checkSentinel:   true,
			wantSentinel:    true,
			checkFuturesKey: true,
			wantFuturesKey:  false,
		},
		{
			name: "already sorted available pairs do not reindex",
			setup: func() *PairsManager {
				return &PairsManager{
					Pairs: FullStore{
						asset.Spot: {
							Available: Pairs{
								NewPairWithDelimiter("ADA", "USD", "-"),
								NewPairWithDelimiter("BTC", "USD", "-"),
							},
						},
					},
					matcher: map[asset.Item]map[string]*Pair{
						sentinelKey.Asset: {sentinelKey.Symbol: &sentinelPair},
					},
				}
			},
			checkAvailable:  true,
			wantAvailable:   "ADA-USD,BTC-USD",
			checkSentinel:   true,
			wantSentinel:    true,
			checkMatcherLen: true,
			wantMatcherLen:  1,
		},
		{
			name: "nil receiver does not panic",
			setup: func() *PairsManager {
				return nil
			},
			nilReceiver: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			pm := tc.setup()
			if tc.nilReceiver {
				assert.NotPanics(t, func() {
					pm.SortAvailablePairs()
				}, "SortAvailablePairs should not panic for nil receivers")
				return
			}

			pm.SortAvailablePairs()

			if tc.checkAvailable {
				got, err := pm.GetPairs(asset.Spot, false)
				require.NoError(t, err, "GetPairs must not error for sorted available pairs")
				assert.Equal(t, tc.wantAvailable, got.Join(), "Available pairs should match expected ordering")
			}

			if tc.checkIndexDropped {
				_, indexed := pm.matcher[asset.Spot]
				assert.False(t, indexed, "SortAvailablePairs should drop the sorted asset's index")
			}

			if tc.checkMatch {
				matched, err := pm.Match("btcusd", asset.Spot)
				require.NoError(t, err, "Match must not error after sorting and reindexing available pairs")
				assert.Equal(t, tc.wantMatch, matched.String(), "Match should return the expected pair after sorting")
			}

			if tc.checkSentinel {
				_, ok := sentinelKey.lookup(pm)
				assert.Equal(t, tc.wantSentinel, ok, "SortAvailablePairs should not alter sentinel matcher entries unexpectedly")
			}

			if tc.checkFuturesKey {
				_, ok := futuresKey.lookup(pm)
				assert.Equal(t, tc.wantFuturesKey, ok, "SortAvailablePairs should not index an asset it leaves unsorted")
			}

			if tc.checkMatcherLen {
				assert.Len(t, pm.matcher[asset.Spot], tc.wantMatcherLen, "Matcher length should remain unchanged when no reindex is required")
			}

			if tc.checkFuturesMatch {
				matched, err := pm.Match("btcusd", asset.Futures)
				require.NoError(t, err, "Match must not error for another asset after sorting")
				assert.Equal(t, tc.wantFuturesMatched, matched.String(), "Match should return the other asset's stored pair")
			}
		})
	}
}

func TestPairsManagerMarshalJSON(t *testing.T) {
	t.Parallel()

	var nilPM *PairsManager
	data, err := nilPM.MarshalJSON()
	require.NoError(t, err, "MarshalJSON must not error for nil receiver")
	assert.Equal(t, "null", string(data), "MarshalJSON should return null for nil receiver")

	pm := initTest(t)
	pm.UseGlobalFormat = true
	pm.LastUpdated = 1700000000

	data, err = pm.MarshalJSON()
	require.NoError(t, err, "MarshalJSON must not error for populated manager")

	var decoded PairsManager
	require.NoError(t, json.Unmarshal(data, &decoded), "Unmarshal must not error for MarshalJSON output")
	assert.True(t, decoded.UseGlobalFormat, "UseGlobalFormat should be preserved")
	assert.Equal(t, pm.LastUpdated, decoded.LastUpdated, "LastUpdated should be preserved")
	assert.Equal(t, pm.Pairs, decoded.Pairs, "Pairs should be preserved")
}

func checkPairDelimiter(tb testing.TB, p *PairsManager, err error, d, msg string) {
	tb.Helper()
	if assert.NoError(tb, err, "UnmarshalJSON should not error") {
		err := p.SetDelimitersFromConfig()
		assert.NoError(tb, err, "SetDelimitersFromConfig should not error")
		s := p.Pairs[asset.Spot]
		if assert.NotNil(tb, s, "Spot asset should not be nil") {
			for _, ps := range []Pairs{s.Enabled, s.Available} {
				if assert.NotEmpty(tb, ps, "PairStore should not be empty") {
					for _, p := range ps {
						assert.Equalf(tb, d, p.Delimiter, msg)
					}
				}
			}
		}
	}
}

// TestPairsManagerSetDelimitersFromConfig tests behaviour expectations:
// * Should error with no ConfigFormat ( `CheckPairConsistency` catches that )
// * Asset pair config should take precedent
// * Global store pair config should apply when no Asset pair config
func TestPairsManagerSetDelimitersFromConfig(t *testing.T) {
	t.Parallel()
	p := new(PairsManager)

	err := json.Unmarshal([]byte(`{"pairs":{"spot":{"enabled":"BTC-USD,M_PIT-USDT","available":"BTC-USD,M_PIT-USD"}}}`), p)
	if assert.NoError(t, err, "UnmarshalJSON should not error") {
		err = p.SetDelimitersFromConfig()
		assert.ErrorIs(t, err, errPairConfigFormatNil, "SetDelimitersFromConfig should error correctly")
	}

	err = json.Unmarshal([]byte(`{"pairs":{"spot":{"configFormat":{"delimiter":"-"},"enabled":"BTC-USD,M_PIT-USDT","available":"BTC-USD,M_PIT-USD"}}}`), p)
	checkPairDelimiter(t, p, err, "-", "Delimiter should be correct with only bottom level configFormat")

	err = json.Unmarshal([]byte(`{"configFormat":{"delimiter":"/"},"pairs":{"spot":{"enabled":"BTC/USD,M_PIT/USDT","available":"BTC/USD,M_PIT/USD"}}}`), p)
	checkPairDelimiter(t, p, err, "/", "Delimiter should be correct with top level configFormat")

	err = json.Unmarshal([]byte(`{"configFormat":{"delimiter":"_"},"pairs":{"spot":{"configFormat":{"delimiter":"/"},"enabled":"BTC/USD,M_PIT/USDT","available":"BTC/USD,M_PIT/USD"}}}`), p)
	checkPairDelimiter(t, p, err, "/", "Delimiter should be correct with bottom level configFormat")

	err = json.Unmarshal([]byte(`{"pairs":{"spot":{"configFormat":{"delimiter":"_"},"enabled":"BTC-USDT","available":"BTC-USDT"}}}`), p)
	if assert.NoError(t, err, "UnmarshalJSON should not error") {
		err := p.SetDelimitersFromConfig()
		assert.ErrorIs(t, err, errDelimiterNotFound, "SetDelimitersFromConfig should error correctly")
	}

	for _, matchedBefore := range []bool{false, true} {
		t.Run("pairs split by the configured delimiter match by their new currencies when matched before is "+strconv.FormatBool(matchedBefore), func(t *testing.T) {
			t.Parallel()
			pair, err := NewPairFromString("M_PIT-USD")
			require.NoError(t, err, "NewPairFromString must not error")
			pm := new(PairsManager)
			require.NoError(t, pm.Store(asset.Spot, &PairStore{Available: Pairs{pair}, Enabled: Pairs{pair}, ConfigFormat: &PairFormat{Delimiter: DashDelimiter}}), "Store must not error")
			if matchedBefore {
				_, err = pm.Match("mpit-usd", asset.Spot)
				require.NoError(t, err, "Match must find the pair by the currencies it was parsed into")
			}
			require.NoError(t, pm.SetDelimitersFromConfig(), "SetDelimitersFromConfig must not error")
			got, err := pm.Match("m_pitusd", asset.Spot)
			require.NoError(t, err, "Match must find the pair by the currencies the configured delimiter splits it into")
			assert.Equal(t, "M_PIT", got.Base.String(), "Match should return the pair split by the configured delimiter")
			_, err = pm.Match("mpit-usd", asset.Spot)
			assert.ErrorIs(t, err, ErrPairNotFound, "Match should not find the pair by the currencies it was first parsed into")
		})
	}

	t.Run("pairs split before an error match by their new currencies", func(t *testing.T) {
		t.Parallel()
		pair, err := NewPairFromString("M_PIT-USD")
		require.NoError(t, err, "NewPairFromString must not error")
		pm := new(PairsManager)
		require.NoError(t, pm.Store(asset.Spot, &PairStore{Available: Pairs{pair, NewPairWithDelimiter("BTC", "USD", "_")}, ConfigFormat: &PairFormat{Delimiter: DashDelimiter}}), "Store must not error")
		_, err = pm.Match("mpit-usd", asset.Spot)
		require.NoError(t, err, "Match must find the pair by the currencies it was parsed into")
		require.ErrorIs(t, pm.SetDelimitersFromConfig(), errDelimiterNotFound, "SetDelimitersFromConfig must report the pair without the configured delimiter")
		_, err = pm.Match("m_pitusd", asset.Spot)
		assert.NoError(t, err, "Match should find the pair by the currencies the configured delimiter splits it into")
	})
}

// TestGetFormat exercises PairsManager GetFormat
func TestGetFormat(t *testing.T) {
	t.Parallel()

	m := PairsManager{
		UseGlobalFormat: true,
		ConfigFormat: &PairFormat{
			Uppercase: true,
			Delimiter: "🦄",
		},
		RequestFormat: &PairFormat{
			Delimiter: "~",
		},
	}

	pFmt, err := m.GetFormat(asset.Spot, true)
	require.NoError(t, err)
	assert.Equal(t, "~", pFmt.Delimiter, "Global Format Delimiter should be correct")
	assert.False(t, pFmt.Uppercase, "Global Format Uppercase should be correct")

	pFmt, err = m.GetFormat(asset.Spot, false)
	require.NoError(t, err)
	assert.Equal(t, "🦄", pFmt.Delimiter, "Global Format Delimiter should be special")
	assert.True(t, pFmt.Uppercase, "Global Format Uppercase should be correct")

	m.ConfigFormat = nil
	m.RequestFormat = nil
	_, err = m.GetFormat(asset.Spot, true)
	assert.ErrorIs(t, err, ErrPairFormatIsNil, "Global GetFormat Should error correctly on nil request format")
	_, err = m.GetFormat(asset.Spot, false)
	assert.ErrorIs(t, err, ErrPairFormatIsNil, "Global GetFormat Should error correctly on nil config format")

	m.UseGlobalFormat = false
	err = m.Store(asset.Spot, &PairStore{
		ConfigFormat:  &pFmt,
		RequestFormat: &PairFormat{Delimiter: "/", Uppercase: true},
	})
	require.NoError(t, err, "Store must not error")

	pFmt, err = m.GetFormat(asset.Spot, false)
	require.NoError(t, err)
	assert.Equal(t, "🦄", pFmt.Delimiter, "Per Asset Format Delimiter should be correct")
	assert.True(t, pFmt.Uppercase, "Per Asset Format Uppercase should be correct")

	pFmt, err = m.GetFormat(asset.Spot, true)
	require.NoError(t, err)
	assert.Equal(t, "/", pFmt.Delimiter, "Per Asset Format Delimiter should be correct")
	assert.True(t, pFmt.Uppercase, "Per Asset Format Uppercase should be correct")

	err = m.Store(asset.Spot, &PairStore{})
	require.NoError(t, err, "Store must not error")
	_, err = m.GetFormat(asset.Spot, true)
	assert.ErrorIs(t, err, ErrPairFormatIsNil, "Per Asset GetFormat Should error correctly on nil request format")
	_, err = m.GetFormat(asset.Spot, false)
	assert.ErrorIs(t, err, ErrPairFormatIsNil, "Per Asset GetFormat Should error correctly on nil config format")
}

// TestIsAssetSupported exercises IsAssetSupported
func TestIsAssetSupported(t *testing.T) {
	t.Parallel()
	p := PairsManager{
		Pairs: FullStore{
			asset.Spot: {
				AssetEnabled: false,
			},
		},
	}
	assert.True(t, p.IsAssetSupported(asset.Spot), "Spot should be supported")
	assert.False(t, p.IsAssetSupported(asset.Index), "Index should not be supported")
}

// BenchmarkStorePairs stores each asset's available pairs in turn, as updating tradable pairs does
func BenchmarkStorePairs(b *testing.B) {
	assets := asset.Items{asset.Spot, asset.Margin, asset.PerpetualSwap, asset.Futures, asset.Options, asset.Spread}
	sizes := []int{2500, 800, 300, 400, 3000, 50}
	available := make([]Pairs, len(assets))
	for i := range assets {
		available[i] = make(Pairs, sizes[i])
		for j := range available[i] {
			available[i][j] = NewPair(testCode("BENCH"+strconv.Itoa(i)+"X"+strconv.Itoa(j)), USDT)
		}
	}

	for b.Loop() {
		var p PairsManager
		for i, a := range assets {
			if err := p.StorePairs(a, available[i], false); err != nil {
				b.Fatal(err)
			}
		}
	}
}

// BenchmarkMatch matches symbols in the forms exchanges send them, and the first symbol after a store, which indexes
// the pairs
func BenchmarkMatch(b *testing.B) {
	pairs := make(Pairs, 2000)
	for i := range pairs {
		pairs[i] = NewPair(testCode("BENCH"+strconv.Itoa(i)), USDT)
	}
	p := new(PairsManager)
	cold := new(PairsManager) // Of its own, so that dropping its index leaves the other cases' manager as they found it
	for _, m := range []*PairsManager{p, cold} {
		if err := m.StorePairs(asset.Spot, pairs, false); err != nil {
			b.Fatal(err)
		}
	}
	if _, err := p.Match("bench1234usdt", asset.Spot); err != nil { // Indexes the pairs before matches are timed
		b.Fatal(err)
	}
	for _, tc := range []struct {
		name       string
		symbol     string
		match      func(string, asset.Item) (Pair, error)
		afterStore bool
	}{
		{name: "lower", symbol: "bench1234usdt", match: p.Match},
		{name: "upper", symbol: "BENCH1234USDT", match: p.Match},
		{name: "delimited", symbol: "BENCH1234-USDT", match: p.MatchDelimited},
		{name: "first after a store", symbol: "bench1234usdt", match: cold.Match, afterStore: true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			for b.Loop() {
				if tc.afterStore { // Drops the index, as storing the pairs does
					cold.mutex.Lock()
					cold.clearIndex(asset.Spot)
					cold.mutex.Unlock()
				}
				if _, err := tc.match(tc.symbol, asset.Spot); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
