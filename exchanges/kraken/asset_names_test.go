package kraken

import (
	"cmp"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/currency"
)

// seedTestAssetNames seeds the asset names of the pairs the websocket tests use, as Kraken's assets list names them
func seedTestAssetNames(ex *Exchange) {
	ex.assetNames.seed(
		map[string]AssetInfoResponse{"XXBT": {AlternativeName: "XBT"}, "ZUSD": {AlternativeName: "USD"}, "XXDG": {AlternativeName: "XDG"}},
		map[string]AssetInfoResponse{"BTC": {AlternativeName: "XBT"}, "USD": {AlternativeName: "USD"}, "DOGE": {AlternativeName: "XDG"}},
	)
}

func TestSeedAssets(t *testing.T) { //nolint:tparallel // the cases share ex's seeded asset names
	t.Parallel()
	ex := newTestExchange(t)
	require.False(t, ex.assetNames.seeded(), "asset names must not be seeded before SeedAssets")
	require.NoError(t, ex.SeedAssets(t.Context()), "SeedAssets must not error")
	assert.True(t, ex.assetNames.seeded(), "SeedAssets should seed the asset names")
	// The cases share the asset names SeedAssets stored on ex, so they run in turn, before the display name cases
	for name, exp := range map[string]string{
		"XXBT":  "XBT",
		"BTC":   "XBT",
		"ZUSD":  "USD",
		"USD":   "USD",
		"XXDG":  "XDG",
		"DOGE":  "XDG",
		"XETH":  "ETH",
		"ETH":   "ETH",
		"XBT.M": "XBT.M",
		"BTC.M": "XBT.M",
	} {
		t.Run("alternative name of "+name, func(t *testing.T) {
			alt, ok := ex.assetNames.alternativeName(name)
			assert.Truef(t, ok, "alternativeName should know %s", name)
			assert.Equalf(t, exp, alt, "alternativeName should return the alternative name of %s", name)
		})
	}
	// The cases share ex's asset names too, so they run in turn, after the alternative name cases
	for alt, exp := range map[string]string{"XBT": "BTC", "XDG": "DOGE", "XBT.M": "BTC.M", "ETH": "ETH", "USD": "USD"} {
		t.Run("display name of "+alt, func(t *testing.T) {
			assert.Equalf(t, exp, ex.assetNames.displayName(alt), "displayName should return the display name of %s", alt)
		})
	}
}

func TestAssetNamesSeed(t *testing.T) {
	t.Parallel()
	t.Run("internal and display names", func(t *testing.T) {
		t.Parallel()
		var a assetNames
		a.seed(
			map[string]AssetInfoResponse{"XXBT": {AlternativeName: "XBT"}, "ZUSD": {AlternativeName: "USD"}},
			map[string]AssetInfoResponse{"BTC": {AlternativeName: "XBT"}, "USD": {AlternativeName: "USD"}},
		)
		assert.Equal(t, map[string]string{"XXBT": "XBT", "ZUSD": "USD", "BTC": "XBT", "USD": "USD"}, a.alternative, "seed should map internal and display names to alternative names")
		assert.Equal(t, map[string]string{"XBT": "BTC"}, a.display, "seed should map only the alternative names whose display names differ")
	})
	t.Run("seeding again replaces the names", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		seedTestAssetNames(ex)
		ex.assetNames.seed(
			map[string]AssetInfoResponse{"XETH": {AlternativeName: "ETH"}},
			map[string]AssetInfoResponse{"ETH": {AlternativeName: "ETH"}},
		)
		assert.Equal(t, map[string]string{"XETH": "ETH", "ETH": "ETH"}, ex.assetNames.alternative, "seed should replace the alternative names seeded before")
		assert.Empty(t, ex.assetNames.display, "seed should replace the display names seeded before")
	})
	t.Run("seeding again as many names replaces them", func(t *testing.T) {
		t.Parallel()
		var a assetNames
		a.seed(
			map[string]AssetInfoResponse{"XXBT": {AlternativeName: "XBT"}, "ZUSD": {AlternativeName: "USD"}},
			map[string]AssetInfoResponse{"BTC": {AlternativeName: "XBT"}, "USD": {AlternativeName: "USD"}},
		)
		a.seed(
			map[string]AssetInfoResponse{"XETH": {AlternativeName: "ETH"}, "XXRP": {AlternativeName: "XRP"}},
			map[string]AssetInfoResponse{"ETH": {AlternativeName: "ETH"}, "XRP": {AlternativeName: "XRP"}},
		)
		assert.Equal(t, map[string]string{"XETH": "ETH", "XXRP": "XRP", "ETH": "ETH", "XRP": "XRP"}, a.alternative, "seed should replace the alternative names seeded before")
		assert.Empty(t, a.display, "seed should replace the display names seeded before")
	})
	for _, tc := range []struct {
		name              string
		internal, display map[string]AssetInfoResponse
	}{
		{name: "no names"},
		{name: "empty names", internal: map[string]AssetInfoResponse{}, display: map[string]AssetInfoResponse{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			seedTestAssetNames(ex)
			a := &ex.assetNames
			a.seed(tc.internal, tc.display)
			assert.Empty(t, a.alternative, "seed should hold no alternative names when given none")
			assert.Empty(t, a.display, "seed should hold no display names when given none")
		})
	}
	t.Run("internal names alone", func(t *testing.T) {
		t.Parallel()
		var a assetNames
		a.seed(map[string]AssetInfoResponse{"XXBT": {AlternativeName: "XBT"}, "AAPLx": {AlternativeName: "AAPLx"}}, nil)
		assert.Equal(t, map[string]string{"XXBT": "XBT", "AAPLx": "AAPLx"}, a.alternative, "seed should map internal names to their alternative names as given without display names")
		assert.Empty(t, a.display, "seed should map no display names without them")
	})
	t.Run("display names alone", func(t *testing.T) {
		t.Parallel()
		var a assetNames
		a.seed(nil, map[string]AssetInfoResponse{"BTC": {AlternativeName: "XBT"}, "USD": {AlternativeName: "USD"}})
		assert.Equal(t, map[string]string{"BTC": "XBT", "USD": "USD"}, a.alternative, "seed should map display names to alternative names without internal names")
		assert.Equal(t, map[string]string{"XBT": "BTC"}, a.display, "seed should map the alternative names whose display names differ without internal names")
	})
	t.Run("tokenised asset names", func(t *testing.T) {
		t.Parallel()
		var a assetNames
		a.seed(map[string]AssetInfoResponse{"AAPLx": {AlternativeName: "AAPLx"}}, map[string]AssetInfoResponse{"AAPLx": {AlternativeName: "AAPLx"}})
		assert.Equal(t, map[string]string{"AAPLx": "AAPLx"}, a.alternative, "seed should keep the case of each name")
		assert.Empty(t, a.display, "seed should map no display name equal to its alternative name")
	})
}

func TestAssetNamesSeeded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name              string
		internal, display map[string]AssetInfoResponse
		exp               bool
	}{
		{
			name:     "internal and display names",
			internal: map[string]AssetInfoResponse{"XXBT": {AlternativeName: "XBT"}, "ZUSD": {AlternativeName: "USD"}},
			display:  map[string]AssetInfoResponse{"BTC": {AlternativeName: "XBT"}, "USD": {AlternativeName: "USD"}},
			exp:      true,
		},
		{name: "names whose display names differ", internal: map[string]AssetInfoResponse{"XXBT": {AlternativeName: "XBT"}}, display: map[string]AssetInfoResponse{"BTC": {AlternativeName: "XBT"}}, exp: true},
		{name: "names whose display names are the same", internal: map[string]AssetInfoResponse{"ZUSD": {AlternativeName: "USD"}}, display: map[string]AssetInfoResponse{"USD": {AlternativeName: "USD"}}, exp: true},
		{name: "internal names alone", internal: map[string]AssetInfoResponse{"XXBT": {AlternativeName: "XBT"}}, exp: true},
		{name: "display names alone", display: map[string]AssetInfoResponse{"BTC": {AlternativeName: "XBT"}}, exp: true},
		{name: "no names"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var a assetNames
			require.False(t, a.seeded(), "seeded must be false before seeding")
			a.seed(tc.internal, tc.display)
			assert.Equal(t, tc.exp, a.seeded(), "seeded should report whether seed loaded any names")
		})
	}
}

func TestAssetNamesAlternativeName(t *testing.T) {
	t.Parallel()
	t.Run("before seeding", func(t *testing.T) {
		t.Parallel()
		var a assetNames
		alt, ok := a.alternativeName("BTC")
		assert.False(t, ok, "alternativeName should not know a name before seeding")
		assert.Empty(t, alt, "alternativeName should return no name before seeding")
	})
	ex := new(Exchange)
	seedTestAssetNames(ex)
	for _, tc := range []struct {
		name, exp string
		known     bool
	}{
		{name: "XXBT", exp: "XBT", known: true},
		{name: "BTC", exp: "XBT", known: true},
		{name: "ZUSD", exp: "USD", known: true},
		{name: "USD", exp: "USD", known: true},
		{name: "XBT"},
		{name: "ETH"},
		{name: "BTC.M"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			alt, ok := ex.assetNames.alternativeName(tc.name)
			assert.Equalf(t, tc.known, ok, "alternativeName should report whether %s is a seeded internal or display name", tc.name)
			assert.Equalf(t, tc.exp, alt, "alternativeName should return the alternative name of %s", tc.name)
		})
	}
	t.Run("unseeded name after seeding XBT and USD", func(t *testing.T) {
		t.Parallel()
		var a assetNames
		a.seed(
			map[string]AssetInfoResponse{"XXBT": {AlternativeName: "XBT"}, "ZUSD": {AlternativeName: "USD"}},
			map[string]AssetInfoResponse{"BTC": {AlternativeName: "XBT"}, "USD": {AlternativeName: "USD"}},
		)
		alt, ok := a.alternativeName("ETH")
		assert.False(t, ok, "alternativeName should not know an unseeded name")
		assert.Empty(t, alt, "alternativeName should return no name for an unseeded name")
	})
	t.Run("tokenised asset", func(t *testing.T) {
		t.Parallel()
		var a assetNames
		a.seed(map[string]AssetInfoResponse{"AAPLx": {AlternativeName: "AAPLx"}}, map[string]AssetInfoResponse{"AAPLx": {AlternativeName: "AAPLx"}})
		alt, ok := a.alternativeName("AAPLx")
		assert.True(t, ok, "alternativeName should know a seeded name in its own case")
		assert.Equal(t, "AAPLx", alt, "alternativeName should return the alternative name in its own case")
		_, ok = a.alternativeName("AAPLX")
		assert.False(t, ok, "alternativeName should not know a seeded name in another case")
	})
}

func TestAssetNamesDisplayName(t *testing.T) {
	t.Parallel()
	t.Run("before seeding", func(t *testing.T) {
		t.Parallel()
		var a assetNames
		assert.Equal(t, "XBT", a.displayName("XBT"), "displayName should return the alternative name before seeding")
	})
	ex := new(Exchange)
	seedTestAssetNames(ex)
	for altName, exp := range map[string]string{
		"XBT":  "BTC",
		"XDG":  "DOGE",
		"USD":  "USD",
		"ETH":  "ETH",
		"XXBT": "XXBT",
		"xbt":  "xbt",
	} {
		t.Run(altName, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, exp, ex.assetNames.displayName(altName), "displayName should return the display name of %s", altName)
		})
	}
	t.Run("unseeded name after seeding XBT and USD", func(t *testing.T) {
		t.Parallel()
		var a assetNames
		a.seed(
			map[string]AssetInfoResponse{"XXBT": {AlternativeName: "XBT"}, "ZUSD": {AlternativeName: "USD"}},
			map[string]AssetInfoResponse{"BTC": {AlternativeName: "XBT"}, "USD": {AlternativeName: "USD"}},
		)
		assert.Equal(t, "ETH", a.displayName("ETH"), "displayName should return an unseeded alternative name as it is")
	})
	t.Run("tokenised asset", func(t *testing.T) {
		t.Parallel()
		var a assetNames
		a.seed(map[string]AssetInfoResponse{"AAPLx": {AlternativeName: "AAPLx"}}, map[string]AssetInfoResponse{"AAPLx": {AlternativeName: "AAPLx"}})
		assert.Equal(t, "AAPLx", a.displayName("AAPLx"), "displayName should return an alternative name that is its own display name in its own case")
	})
}

func TestDisplaySymbol(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	seedTestAssetNames(ex)
	for p, exp := range map[currency.Pair]string{
		currency.NewPair(currency.XBT, currency.USD):            "BTC/USD",
		currency.NewPairWithDelimiter("xdg", "usd", "_"):        "DOGE/USD",
		currency.NewPair(currency.ETH, currency.XBT):            "ETH/BTC",
		currency.NewPair(currency.NewCode("NEW"), currency.USD): "NEW/USD",
	} {
		t.Run(p.String(), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, exp, ex.displaySymbol(p), "displaySymbol should return the display symbol of %s", p)
		})
	}
}

func TestPairFromDisplaySymbol(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	seedTestAssetNames(ex)
	// The cases share ex's asset names and pair format, so they run in turn, before the rejected symbols below
	for symbol, exp := range map[string]currency.Pair{
		"BTC/USD":  currency.NewPairWithDelimiter("XBT", "USD", "_"),
		"DOGE/BTC": currency.NewPairWithDelimiter("XDG", "XBT", "_"),
		"NEW/USD":  currency.NewPairWithDelimiter("NEW", "USD", "_"),
	} {
		t.Run(symbol, func(t *testing.T) {
			p, err := ex.pairFromDisplaySymbol(symbol)
			require.NoErrorf(t, err, "pairFromDisplaySymbol must not error for %s", symbol)
			assert.Equalf(t, exp, p, "pairFromDisplaySymbol should return %s in the configured format", symbol)
		})
	}
	for _, symbol := range []string{"BTCUSD", "/USD", "BTC/", ""} {
		t.Run(cmp.Or(symbol, "empty"), func(t *testing.T) {
			t.Parallel()
			_, err := ex.pairFromDisplaySymbol(symbol)
			assert.ErrorIsf(t, err, errInvalidSymbol, "pairFromDisplaySymbol should reject %q", symbol)
		})
	}
}
