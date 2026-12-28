package currency

import (
	"slices"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
)

func TestPairsUpper(t *testing.T) {
	t.Parallel()
	pairs, err := NewPairsFromStrings([]string{"btc_usd", "btc_aud", "btc_ltc"})
	if err != nil {
		t.Fatal(err)
	}
	if expected := "BTC_USD,BTC_AUD,BTC_LTC"; pairs.Upper().Join() != expected {
		t.Errorf("Pairs Join() error expected %s but received %s",
			expected, pairs.Upper().Join())
	}
}

func TestPairsLower(t *testing.T) {
	t.Parallel()
	pairs, err := NewPairsFromStrings([]string{"BTC_USD", "BTC_AUD", "BTC_LTC"})
	if err != nil {
		t.Fatal(err)
	}
	if expected := "btc_usd,btc_aud,btc_ltc"; pairs.Lower().Join() != expected {
		t.Errorf("Pairs Join() error expected %s but received %s",
			expected, pairs.Lower().Join())
	}
}

func TestPairsString(t *testing.T) {
	t.Parallel()
	pairs, err := NewPairsFromStrings([]string{"btc_usd", "btc_aud", "btc_ltc"})
	if err != nil {
		t.Fatal(err)
	}
	expected := []string{"btc_usd", "btc_aud", "btc_ltc"}

	for i, p := range pairs {
		if p.String() != expected[i] {
			t.Errorf("Pairs String() error expected %s but received %s",
				expected, p.String())
		}
	}
}

func TestPairsFromString(t *testing.T) {
	t.Parallel()
	_, err := NewPairsFromString("", "")
	assert.ErrorIs(t, err, errNoDelimiter)
	_, err = NewPairsFromString("", ",")
	assert.ErrorIs(t, err, ErrCreatingPair)

	pairs, err := NewPairsFromString("ALGO-AUD,BAT-AUD,BCH-AUD,BSV-AUD,BTC-AUD,COMP-AUD,ENJ-AUD,ETC-AUD,ETH-AUD,ETH-BTC,GNT-AUD,LINK-AUD,LTC-AUD,LTC-BTC,MCAU-AUD,OMG-AUD,POWR-AUD,UNI-AUD,USDT-AUD,XLM-AUD,XRP-AUD,XRP-BTC", ",")
	require.NoError(t, err)

	expected := []string{
		"ALGO-AUD", "BAT-AUD", "BCH-AUD", "BSV-AUD", "BTC-AUD",
		"COMP-AUD", "ENJ-AUD", "ETC-AUD", "ETH-AUD", "ETH-BTC", "GNT-AUD",
		"LINK-AUD", "LTC-AUD", "LTC-BTC", "MCAU-AUD", "OMG-AUD", "POWR-AUD",
		"UNI-AUD", "USDT-AUD", "XLM-AUD", "XRP-AUD", "XRP-BTC",
	}

	assert.Equal(t, expected, pairs.Strings(), "NewPairsFromString should return the correct pairs")
}

func TestPairsJoin(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		pairs    Pairs
		expected string
	}{
		{
			name: "Empty",
		},
		{
			name:     "Single",
			pairs:    Pairs{NewPairWithDelimiter("btc", "usd", "_")},
			expected: "btc_usd",
		},
		{
			name: "Multiple",
			pairs: Pairs{
				NewPairWithDelimiter("btc", "usd", "_"),
				NewPairWithDelimiter("btc", "aud", "_"),
				NewPairWithDelimiter("btc", "ltc", "_"),
			},
			expected: "btc_usd,btc_aud,btc_ltc",
		},
		{
			name:     "Empty pair components",
			pairs:    Pairs{EMPTYPAIR, NewPairWithDelimiter("btc", "usd", "_")},
			expected: ",btc_usd",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.expected, tc.pairs.Join(), "Join should return the correct value")
		})
	}
}

func TestPairsFormat(t *testing.T) {
	t.Parallel()
	pairs, err := NewPairsFromStrings([]string{"btc_usd", "btc_aud", "btc_ltc"})
	require.NoError(t, err, "NewPairsFromStrings must not error")
	assert.Equal(t, "BTC-USD,BTC-AUD,BTC-LTC", pairs.Format(PairFormat{Delimiter: "-", Uppercase: true}).Join(), "Format should return the correct value")
	assert.Equal(t, "btc:usd,btc:aud,btc:ltc", pairs.Format(PairFormat{Delimiter: ":", Uppercase: false}).Join(), "Format should return the correct value")
}

func TestPairsUnmarshalJSON(t *testing.T) {
	t.Parallel()
	var unmarshalHere Pairs
	configPairs := ""
	encoded, err := json.Marshal(configPairs)
	if err != nil {
		t.Fatal("Pairs UnmarshalJSON() error", err)
	}

	err = json.Unmarshal([]byte{1, 3, 3, 7}, &unmarshalHere)
	if err == nil {
		t.Fatal("error cannot be nil")
	}

	err = json.Unmarshal(encoded, &unmarshalHere)
	if err != nil {
		t.Fatal("Pairs UnmarshalJSON() error", err)
	}

	configPairs = "btc_usd,btc_aud,btc_ltc"
	encoded, err = json.Marshal(configPairs)
	if err != nil {
		t.Fatal("Pairs UnmarshalJSON() error", err)
	}

	err = json.Unmarshal(encoded, &unmarshalHere)
	if err != nil {
		t.Fatal("Pairs UnmarshalJSON() error", err)
	}

	err = json.Unmarshal(encoded, &unmarshalHere)
	if err != nil {
		t.Fatal("Pairs UnmarshalJSON() error", err)
	}

	if unmarshalHere.Join() != configPairs {
		t.Errorf("Pairs UnmarshalJSON() error expected %s but received %s",
			configPairs, unmarshalHere.Join())
	}

	t.Run("text too short to be a pair, then escaped characters", func(t *testing.T) {
		t.Parallel()
		assert.ErrorIs(t, json.Unmarshal([]byte(`"btc_usd,ab"`), &unmarshalHere), ErrCreatingPair, "UnmarshalJSON should refuse text too short to be a pair")
		require.NoError(t, json.Unmarshal([]byte(`"btc\u005fusd,btcaud"`), &unmarshalHere), "UnmarshalJSON must decode escaped characters")
		assert.Equal(t, Pairs{NewPairWithDelimiter("btc", "usd", "_"), NewPairWithDelimiter("btc", "aud", "")}, unmarshalHere, "UnmarshalJSON should decode every pair")
	})
}

func TestPairsMarshalJSON(t *testing.T) {
	t.Parallel()
	pairs, err := NewPairsFromStrings([]string{"btc_usd", "btc_aud", "btc_ltc"})
	if err != nil {
		t.Fatal(err)
	}

	quickstruct := struct {
		Pairs Pairs `json:"soManyPairs"`
	}{
		Pairs: pairs,
	}

	encoded, err := json.Marshal(quickstruct)
	if err != nil {
		t.Fatal("Pairs MarshalJSON() error", err)
	}

	expected := `{"soManyPairs":"btc_usd,btc_aud,btc_ltc"}`
	if string(encoded) != expected {
		t.Errorf("Pairs MarshalJSON() error expected %s but received %s",
			expected, string(encoded))
	}
}

func TestRemovePairsByFilter(t *testing.T) {
	t.Parallel()
	pairs := Pairs{
		NewBTCUSD(),
		NewPair(LTC, USD),
		NewPair(LTC, USDT),
	}

	pairs = pairs.RemovePairsByFilter(USDT)
	if pairs.Contains(NewPair(LTC, USDT), true) {
		t.Error("TestRemovePairsByFilter unexpected result")
	}
}

func TestGetPairsByFilter(t *testing.T) {
	t.Parallel()
	pairs := Pairs{
		NewBTCUSD(),
		NewPair(LTC, USD),
		NewPair(LTC, USDT),
	}

	filtered := pairs.GetPairsByFilter(LTC)
	if !filtered.Contains(NewPair(LTC, USDT), true) &&
		!filtered.Contains(NewPair(LTC, USD), true) {
		t.Error("TestRemovePairsByFilter unexpected result")
	}
}

func TestRemove(t *testing.T) {
	t.Parallel()
	oldPairs := Pairs{
		NewBTCUSD(),
		NewPair(LTC, USD),
		NewPair(LTC, USDT),
	}

	compare := slices.Clone(oldPairs)

	newPairs := oldPairs.Remove(oldPairs[:2]...)

	err := compare.ContainsAll(oldPairs, true)
	assert.NoError(t, err, "Remove should not affect the original pairs")

	require.Len(t, newPairs, 1, "Remove must remove a pair")
	require.Equal(t, oldPairs[2], newPairs[0], "Remove must leave the final pair")

	newPairs = newPairs.Remove(oldPairs[0])
	assert.Len(t, newPairs, 1, "Remove should have no effect on non-included pairs")
}

func TestAdd(t *testing.T) {
	t.Parallel()
	orig := Pairs{NewBTCUSD(), NewPair(LTC, USD), NewPair(LTC, USDT)}
	p := slices.Clone(orig)
	p2 := Pairs{NewBTCUSDT(), NewPair(ETH, USD), NewPair(BTC, ETH)}

	pT := p.Add(p...)
	assert.Equal(t, pT.Join(), orig.Join(), "Adding only existing pairs should return same Pairs")
	assert.Equal(t, p.Join(), orig.Join(), "Should not effect original")

	pT = p.Add(p2...)
	assert.Equal(t, pT.Join(), append(orig, p2...).Join(), "Adding new pairs should return correct Pairs")
	assert.Equal(t, p.Join(), orig.Join(), "Should not effect original")

	p = slices.Grow(slices.Clone(orig), len(p2)) // Grow so that append doesn't alloc
	pT1 := p.Add(p2[0])
	pT2 := p.Add(p2[1])
	pT1[3] = p2[2] // If Add doesn't allocate an new underlying array, this would affect PT2 as well
	assert.Equal(t, p.Join(), orig.Join(), "Pairs underlying array should not be shared with original")
	assert.Equal(t, pT2.Join(), append(orig, p2[1]).Join(), "Pairs underlying array should not be shared with siblings")
}

func TestContains(t *testing.T) {
	t.Parallel()
	pairs := Pairs{
		NewBTCUSD(),
		NewPair(LTC, USD),
		NewPair(USD, ZRX),
	}

	if !pairs.Contains(NewBTCUSD(), true) {
		t.Errorf("TestContains: Expected pair was not found")
	}

	if pairs.Contains(NewPair(USD, BTC), true) {
		t.Errorf("TestContains: Unexpected pair was found")
	}

	if !pairs.Contains(NewPair(USD, BTC), false) {
		t.Errorf("TestContains: Expected pair was not found")
	}

	if pairs.Contains(NewPair(ETH, USD), false) {
		t.Errorf("TestContains: Non-existent pair was found")
	}
}

func TestContainsAll(t *testing.T) {
	t.Parallel()
	pairs := Pairs{
		NewBTCUSD(),
		NewPair(LTC, USD),
		NewPair(USD, ZRX),
	}

	err := pairs.ContainsAll(nil, true)
	require.ErrorIs(t, err, ErrCurrencyPairsEmpty)

	err = pairs.ContainsAll(Pairs{NewBTCUSD()}, true)
	require.NoError(t, err)

	err = pairs.ContainsAll(Pairs{NewPair(USD, BTC)}, false)
	require.NoError(t, err)

	err = pairs.ContainsAll(Pairs{NewPair(XRP, BTC)}, false)
	require.ErrorIs(t, err, ErrPairNotContainedInAvailablePairs)

	err = pairs.ContainsAll(Pairs{NewPair(XRP, BTC)}, true)
	require.ErrorIs(t, err, ErrPairNotContainedInAvailablePairs)

	err = pairs.ContainsAll(pairs, true)
	require.NoError(t, err)

	err = pairs.ContainsAll(pairs, false)
	require.NoError(t, err)

	duplication := Pairs{
		NewBTCUSD(),
		NewPair(LTC, USD),
		NewPair(USD, ZRX),
		NewPair(USD, ZRX),
	}

	err = pairs.ContainsAll(duplication, false)
	require.ErrorIs(t, err, ErrPairDuplication)

	available := make(Pairs, containsAllLinearMax+8, containsAllLinearMax+13)
	for i := range available {
		available[i] = NewPair(testCode("CA"+strconv.Itoa(i)), USDT)
	}
	unchecked := available[len(available)-1] // Beyond the pairs each check list below takes from the start
	twice := NewPair(testCode("CATWICE"), USDT)
	reversedTwice := NewPair(USDT, twice.Base)
	both := NewPair(testCode("CABOTH"), USDT)
	selfCode := testCode("CASELF")
	self := NewPair(selfCode, selfCode)
	available = append(available, twice, both, self, twice, NewPair(USDT, both.Base)) // twice's copies sit apart, as each copy counts wherever it sits
	missing := NewPair(testCode("CAMISSING"), USDT)
	otherBase := NewPair(testCode(unchecked.Base.Item.Symbol), USDT)
	otherQuote := NewPair(unchecked.Base, testCode(unchecked.Quote.Item.Symbol))
	recased := NewPair(available[0].Base.Upper(), available[0].Quote.Lower())
	reversedRecased := NewPair(unchecked.Quote.Lower(), unchecked.Base.Upper())
	for _, tc := range []struct {
		name        string
		extra       Pairs
		errExact    error
		errNotExact error
		errPair     Pair
	}{
		{name: "every pair"},
		{name: "a pair held twice requested twice", extra: Pairs{twice, twice}},
		{name: "a pair held twice requested three times", extra: Pairs{twice, twice, twice}, errExact: ErrPairDuplication, errNotExact: ErrPairDuplication, errPair: twice},
		{name: "a pair requested twice", extra: Pairs{available[0]}, errExact: ErrPairDuplication, errNotExact: ErrPairDuplication, errPair: available[0]},
		{name: "a pair requested again in another letter case", extra: Pairs{recased}, errExact: ErrPairDuplication, errNotExact: ErrPairDuplication, errPair: recased},
		{name: "a missing pair", extra: Pairs{missing}, errExact: ErrPairNotContainedInAvailablePairs, errNotExact: ErrPairNotContainedInAvailablePairs, errPair: missing},
		{name: "a missing pair requested before and after another", extra: Pairs{missing, NewPair(testCode("CAMISSINGTOO"), USDT), missing}, errExact: ErrPairNotContainedInAvailablePairs, errNotExact: ErrPairNotContainedInAvailablePairs, errPair: missing},
		{name: "a pair requested twice before a missing pair", extra: Pairs{available[0], missing}, errExact: ErrPairDuplication, errNotExact: ErrPairDuplication, errPair: available[0]},
		{name: "a missing pair before a pair requested twice", extra: Pairs{missing, available[0]}, errExact: ErrPairNotContainedInAvailablePairs, errNotExact: ErrPairNotContainedInAvailablePairs, errPair: missing},
		{name: "a pair of another base code with the same symbol", extra: Pairs{otherBase}, errExact: ErrPairNotContainedInAvailablePairs, errNotExact: ErrPairNotContainedInAvailablePairs, errPair: otherBase},
		{name: "a pair of another quote code with the same symbol", extra: Pairs{otherQuote}, errExact: ErrPairNotContainedInAvailablePairs, errNotExact: ErrPairNotContainedInAvailablePairs, errPair: otherQuote},
		{name: "a pair in lower case", extra: Pairs{unchecked.Lower()}},
		{name: "a pair in upper case", extra: Pairs{unchecked.Upper()}},
		{name: "a pair with each code in another letter case", extra: Pairs{NewPair(unchecked.Base.Upper(), unchecked.Quote.Lower())}},
		{name: "a reversed pair", extra: Pairs{NewPair(USDT, unchecked.Base)}, errExact: ErrPairNotContainedInAvailablePairs, errPair: NewPair(USDT, unchecked.Base)},
		{name: "a reversed pair with each code in another letter case", extra: Pairs{reversedRecased}, errExact: ErrPairNotContainedInAvailablePairs, errPair: reversedRecased},
		{name: "a reversed pair also requested the right way round", extra: Pairs{NewPair(USDT, available[0].Base)}, errExact: ErrPairNotContainedInAvailablePairs, errNotExact: ErrPairDuplication, errPair: NewPair(USDT, available[0].Base)},
		{name: "a pair held twice requested both ways round", extra: Pairs{twice, reversedTwice}, errExact: ErrPairNotContainedInAvailablePairs, errPair: reversedTwice},
		{name: "a pair held twice requested twice the other way round", extra: Pairs{reversedTwice, reversedTwice}, errExact: ErrPairNotContainedInAvailablePairs, errPair: reversedTwice},
		{name: "a pair held twice requested once its own way round and twice the other", extra: Pairs{twice, reversedTwice, reversedTwice}, errExact: ErrPairNotContainedInAvailablePairs, errNotExact: ErrPairDuplication, errPair: reversedTwice},
		{name: "a pair held both ways round requested twice", extra: Pairs{both, both}, errExact: ErrPairDuplication, errPair: both},
		{name: "a pair with the same base and quote requested twice", extra: Pairs{self, self}, errExact: ErrPairDuplication, errNotExact: ErrPairDuplication, errPair: self},
	} {
		for _, n := range []int{containsAllLinearMax, containsAllLinearMax + 1} { // Either side of the length from which ContainsAll counts pairs in a map
			check := append(slices.Clone(available[:n-len(tc.extra)]), tc.extra...)
			t.Run(tc.name+" in "+strconv.Itoa(n)+" pairs", func(t *testing.T) {
				t.Parallel()
				err := available.ContainsAll(check, true)
				assert.ErrorIs(t, err, tc.errExact, "ContainsAll should return the expected error when exact")
				if tc.errExact != nil {
					assert.EqualError(t, err, tc.errPair.String()+" "+tc.errExact.Error(), "ContainsAll's error should name only the pair it stopped at when exact")
				}
				err = available.ContainsAll(check, false)
				assert.ErrorIs(t, err, tc.errNotExact, "ContainsAll should return the expected error when not exact")
				if tc.errNotExact != nil {
					assert.EqualError(t, err, tc.errPair.String()+" "+tc.errNotExact.Error(), "ContainsAll's error should name only the pair it stopped at when not exact")
				}
			})
		}
	}
}

// BenchmarkContainsAll checks 1,000 available pairs for the most pairs ContainsAll searches for in turn, and for one
// more, which it counts in a map
func BenchmarkContainsAll(b *testing.B) {
	available := make(Pairs, 1000)
	for i := range available {
		available[i] = NewPair(testCode("CA"+strconv.Itoa(i)), USDT)
	}
	for _, tc := range []struct {
		name string
		n    int
	}{
		{name: "linear search", n: containsAllLinearMax},
		{name: "map", n: containsAllLinearMax + 1},
	} {
		check := make(Pairs, tc.n)
		for i := range check {
			check[i] = available[i*len(available)/tc.n] // Spread out, so that the search does not find each near the start
		}
		for _, exact := range []bool{true, false} {
			b.Run(tc.name+"/exact="+strconv.FormatBool(exact), func(b *testing.B) {
				for b.Loop() {
					if err := available.ContainsAll(check, exact); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}

func TestMatches(t *testing.T) {
	t.Parallel()
	btcusd := NewBTCUSD()
	for _, tc := range []struct {
		name     string
		other    Pair
		exact    bool
		notExact bool
	}{
		{name: "same pair", other: NewBTCUSD(), exact: true, notExact: true},
		{name: "same pair with a delimiter in lower case", other: NewPairWithDelimiter("btc", "usd", DashDelimiter), exact: true, notExact: true},
		{name: "reversed pair", other: NewPair(USD, BTC), notExact: true},
		{name: "another base", other: NewPair(LTC, USD)},
		{name: "another quote", other: NewBTCUSDT()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exact, btcusd.matches(&tc.other, true), "matches should report whether the pairs match the same way round")
			assert.Equal(t, tc.notExact, btcusd.matches(&tc.other, false), "matches should report whether the pairs hold the same currencies")
		})
	}
}

func TestDeriveFrom(t *testing.T) {
	t.Parallel()
	_, err := Pairs{}.DeriveFrom("")
	require.ErrorIs(t, err, ErrCurrencyPairsEmpty)

	testCases := Pairs{
		NewBTCUSDT(),
		NewPair(USDC, USDT),
		NewPair(USDC, USD),
		NewPair(BTC, LTC),
		NewPair(LTC, SAFEMARS),
	}

	_, err = testCases.DeriveFrom("")
	require.ErrorIs(t, err, errSymbolEmpty)

	_, err = testCases.DeriveFrom("btcUSD")
	require.ErrorIs(t, err, ErrPairNotFound)

	got, err := testCases.DeriveFrom("USDCUSD")
	require.NoError(t, err)

	if got.Upper().String() != "USDCUSD" {
		t.Fatalf("received: '%v' but expected: '%v'", got.Upper().String(), "USDCUSD")
	}
}

func TestGetCrypto(t *testing.T) {
	t.Parallel()
	pairs := Pairs{
		NewBTCUSD(),
		NewPair(LTC, USD),
		NewPair(USD, NZD),
		NewPair(LTC, USDT),
	}
	contains(t, []Code{BTC, LTC, USDT}, pairs.GetCrypto())
}

func TestGetFiat(t *testing.T) {
	t.Parallel()
	pairs := Pairs{
		NewBTCUSD(),
		NewPair(LTC, USD),
		NewPair(USD, NZD),
		NewPair(LTC, USDT),
	}
	contains(t, []Code{USD, NZD}, pairs.GetFiat())
}

func TestGetCurrencies(t *testing.T) {
	t.Parallel()
	pairs := Pairs{
		NewBTCUSD(),
		NewPair(LTC, USD),
		NewPair(USD, NZD),
		NewPair(LTC, USDT),
	}
	contains(t, []Code{BTC, USD, LTC, NZD, USDT}, pairs.GetCurrencies())
}

func TestGetStables(t *testing.T) {
	t.Parallel()
	pairs := Pairs{
		NewBTCUSD(),
		NewPair(LTC, USD),
		NewPair(USD, NZD),
		NewPair(LTC, USDT),
		NewPair(DAI, USDT),
		NewPair(LTC, USDC),
		NewPair(USDP, USDT),
	}
	contains(t, []Code{USDT, USDP, USDC, DAI}, pairs.GetStables())
}

func contains(t *testing.T, c1, c2 []Code) {
	t.Helper()
codes:
	for x := range c1 {
		for y := range c2 {
			if c1[x].Equal(c2[y]) {
				continue codes
			}
		}
		t.Fatalf("cannot find currency %s in returned currency list %v", c1[x], c2)
	}
}

func BenchmarkGetCrypto(b *testing.B) {
	pairs := Pairs{
		NewBTCUSD(),
		NewPair(LTC, USD),
		NewPair(USD, NZD),
		NewPair(LTC, USDT),
	}

	for b.Loop() {
		_ = pairs.GetCrypto()
	}
}

func TestGetMatch(t *testing.T) {
	t.Parallel()
	pairs := Pairs{
		NewBTCUSD(),
		NewPair(LTC, USD),
		NewPair(USD, NZD),
		NewPair(LTC, USDT),
	}

	_, err := pairs.GetMatch(NewPair(BTC, WABI))
	require.ErrorIs(t, err, ErrPairNotFound)

	expected := NewBTCUSD()
	match, err := pairs.GetMatch(expected)
	require.NoError(t, err)

	if !match.Equal(expected) {
		t.Fatalf("received: '%v' but expected '%v'", match, expected)
	}

	match, err = pairs.GetMatch(NewPair(USD, BTC))
	require.NoError(t, err)

	if !match.Equal(expected) {
		t.Fatalf("received: '%v' but expected '%v'", match, expected)
	}
}

func TestGetStablesMatch(t *testing.T) {
	t.Parallel()
	pairs := Pairs{
		NewBTCUSD(),
		NewPair(LTC, USD),
		NewPair(USD, NZD),
		NewPair(LTC, USDT),
		NewPair(LTC, DAI),
		NewPair(USDT, XRP),
		NewPair(DAI, XRP),
	}

	stablePairs := pairs.GetStablesMatch(BTC)
	if len(stablePairs) != 0 {
		t.Fatal("unexpected value")
	}

	stablePairs = pairs.GetStablesMatch(USD)
	if len(stablePairs) != 0 {
		t.Fatal("unexpected value")
	}

	stablePairs = pairs.GetStablesMatch(LTC)
	if len(stablePairs) != 2 {
		t.Fatal("unexpected value")
	}

	if !stablePairs[0].Equal(NewPair(LTC, USDT)) {
		t.Fatal("unexpected value")
	}

	if !stablePairs[1].Equal(NewPair(LTC, DAI)) {
		t.Fatal("unexpected value")
	}

	stablePairs = pairs.GetStablesMatch(XRP)
	if len(stablePairs) != 2 {
		t.Fatal("unexpected value")
	}

	if !stablePairs[0].Equal(NewPair(USDT, XRP)) {
		t.Fatal("unexpected value")
	}

	if !stablePairs[1].Equal(NewPair(DAI, XRP)) {
		t.Fatal("unexpected value")
	}
}

func BenchmarkPairsString(b *testing.B) {
	pairs := Pairs{
		NewBTCUSD(),
		NewPair(LTC, USD),
		NewPair(USD, NZD),
		NewPair(LTC, USDT),
		NewPair(LTC, DAI),
		NewPair(USDT, XRP),
		NewPair(DAI, XRP),
	}

	for b.Loop() {
		_ = pairs.Strings()
	}
}

func BenchmarkPairsJoin(b *testing.B) {
	pairs := Pairs{
		NewBTCUSD(),
		NewPair(LTC, USD),
		NewPair(USD, NZD),
		NewPair(LTC, USDT),
		NewPair(LTC, DAI),
		NewPair(USDT, XRP),
		NewPair(DAI, XRP),
	}

	for b.Loop() {
		_ = pairs.Join()
	}
}

func BenchmarkPairsFormat(b *testing.B) {
	pairs := Pairs{
		NewBTCUSD(),
		NewPair(LTC, USD),
		NewPair(USD, NZD),
		NewPair(LTC, USDT),
		NewPair(LTC, DAI),
		NewPair(USDT, XRP),
		NewPair(DAI, XRP),
	}

	formatting := PairFormat{Delimiter: "/", Uppercase: false}

	for b.Loop() {
		_ = pairs.Format(formatting)
	}
}

func BenchmarkRemovePairsByFilter(b *testing.B) {
	pairs := Pairs{
		NewBTCUSD(),
		NewPair(LTC, USD),
		NewPair(USD, NZD),
		NewPair(LTC, USDT),
		NewPair(LTC, DAI),
		NewPair(USDT, XRP),
		NewPair(DAI, XRP),
	}

	for b.Loop() {
		_ = pairs.RemovePairsByFilter(USD)
	}
}

func TestPairsContainsCurrency(t *testing.T) {
	t.Parallel()
	pairs := Pairs{
		NewBTCUSD(),
		NewPair(LTC, USD),
		NewPair(USD, NZD),
		NewPair(LTC, USDT),
		NewPair(LTC, DAI),
		NewPair(USDT, XRP),
		NewPair(DAI, XRP),
	}

	if !pairs.ContainsCurrency(BTC) {
		t.Fatalf("expected %s to be %v", BTC, true)
	}
	if !pairs.ContainsCurrency(USD) {
		t.Fatalf("expected %s to be %v", USD, true)
	}
	if !pairs.ContainsCurrency(LTC) {
		t.Fatalf("expected %s to be %v", LTC, true)
	}
	if !pairs.ContainsCurrency(DAI) {
		t.Fatalf("expected %s to be %v", DAI, true)
	}
	if !pairs.ContainsCurrency(XRP) {
		t.Fatalf("expected %s to be %v", XRP, true)
	}
	if pairs.ContainsCurrency(ATOM3L) {
		t.Fatalf("expected %s to be %v", ATOM3L, false)
	}
}

func TestGetPairsByCurrencies(t *testing.T) {
	t.Parallel()
	available := Pairs{
		NewBTCUSD(),
		NewPair(LTC, USD),
		NewPair(USD, NZD),
		NewPair(LTC, USDT),
		NewPair(LTC, DAI),
		NewPair(USDT, XRP),
		NewPair(DAI, XRP),
	}

	enabled := available.GetPairsByCurrencies(Currencies{USD})
	if len(enabled) != 0 {
		t.Fatalf("received %v but expected %v", enabled, "no pairs")
	}

	enabled = available.GetPairsByCurrencies(Currencies{USD, BTC})
	if !enabled.Contains(NewBTCUSD(), true) {
		t.Fatalf("received %v but expected to contain %v", enabled, NewBTCUSD())
	}

	enabled = available.GetPairsByCurrencies(Currencies{USD, BTC, LTC, NZD, USDT, DAI})
	if len(enabled) != 5 {
		t.Fatalf("received %v but expected  %v", enabled, 5)
	}
}

func TestValidateAndConform(t *testing.T) {
	t.Parallel()

	conformMe := Pairs{
		NewBTCUSD(),
		NewPair(LTC, USD),
		NewPair(USD, NZD),
		NewPair(LTC, USDT),
		NewPair(LTC, DAI),
		NewPair(USDT, XRP),
		NewPair(EMPTYCODE, EMPTYCODE),
	}

	_, err := conformMe.ValidateAndConform(EMPTYFORMAT, false)
	require.ErrorIs(t, err, ErrCurrencyPairEmpty)

	duplication, err := NewPairFromString("linkusdt")
	if err != nil {
		t.Fatal(err)
	}

	conformMe = Pairs{
		NewBTCUSD(),
		NewPair(LTC, USD),
		NewPair(LINK, USDT),
		NewPair(USD, NZD),
		NewPair(LTC, USDT),
		NewPair(LTC, DAI),
		NewPair(USDT, XRP),
		duplication,
	}

	_, err = conformMe.ValidateAndConform(EMPTYFORMAT, false)
	require.ErrorIs(t, err, ErrPairDuplication)

	conformMe = Pairs{
		NewBTCUSD(),
		NewPair(LTC, USD),
		NewPair(LINK, USDT),
		NewPair(USD, NZD),
		NewPair(LTC, USDT),
		NewPair(LTC, DAI),
		NewPair(USDT, XRP),
	}

	formatted, err := conformMe.ValidateAndConform(EMPTYFORMAT, false)
	require.NoError(t, err)

	expected := "btcusd,ltcusd,linkusdt,usdnzd,ltcusdt,ltcdai,usdtxrp"

	if formatted.Join() != expected {
		t.Fatalf("received: '%v' but expected '%v'", formatted.Join(), expected)
	}

	formatted, err = formatted.ValidateAndConform(PairFormat{Delimiter: DashDelimiter, Uppercase: true}, false)
	require.NoError(t, err)

	expected = "BTC-USD,LTC-USD,LINK-USDT,USD-NZD,LTC-USDT,LTC-DAI,USDT-XRP"

	if formatted.Join() != expected {
		t.Fatalf("received: '%v' but expected '%v'", formatted.Join(), expected)
	}

	formatted, err = formatted.ValidateAndConform(PairFormat{
		Delimiter: UnderscoreDelimiter,
		Uppercase: false,
	},
		true)
	require.NoError(t, err)

	expected = "BTC-USD,LTC-USD,LINK-USDT,USD-NZD,LTC-USDT,LTC-DAI,USDT-XRP"

	if formatted.Join() != expected {
		t.Fatalf("received: '%v' but expected '%v'", formatted.Join(), expected)
	}
}

func TestPairsGetFormatting(t *testing.T) {
	t.Parallel()
	pFmt, err := Pairs{NewBTCUSDT()}.GetFormatting()
	require.NoError(t, err)
	assert.True(t, pFmt.Uppercase)
	assert.Empty(t, pFmt.Delimiter)

	pFmt, err = Pairs{NewPairWithDelimiter("eth", "usdt", "/")}.GetFormatting()
	require.NoError(t, err)
	assert.False(t, pFmt.Uppercase)
	assert.Equal(t, "/", pFmt.Delimiter)

	_, err = Pairs{NewBTCUSDT(), NewPairWithDelimiter("eth", "usdt", "/")}.GetFormatting()
	require.ErrorIs(t, err, errPairFormattingInconsistent)

	_, err = Pairs{NewPairWithDelimiter("eth", "USDT", "/")}.GetFormatting()
	require.ErrorIs(t, err, errPairFormattingInconsistent)

	_, err = Pairs{NewPairWithDelimiter("eth", "usdt", "/"), NewPairWithDelimiter("eth", "usdt", "/")}.GetFormatting()
	require.NoError(t, err)

	_, err = Pairs{NewPairWithDelimiter("eth", "usdt", "/"), NewPairWithDelimiter("eth", "usdt", "|")}.GetFormatting()
	require.ErrorIs(t, err, errPairFormattingInconsistent)

	_, err = Pairs{NewPairWithDelimiter("eth", "420", "/"), NewPairWithDelimiter("eth", "420", "/")}.GetFormatting()
	require.NoError(t, err)
	_, err = Pairs{NewPairWithDelimiter("ETH", "420", "/"), NewPairWithDelimiter("ETH", "420", "/")}.GetFormatting()
	require.NoError(t, err)
	_, err = Pairs{NewPairWithDelimiter("420", "ETH", "/"), NewPairWithDelimiter("420", "ETH", "/")}.GetFormatting()
	require.NoError(t, err)
	_, err = Pairs{NewPairWithDelimiter("420", "eth", "/"), NewPairWithDelimiter("420", "eth", "/")}.GetFormatting()
	require.NoError(t, err)
	_, err = Pairs{NewPairWithDelimiter("420", "eth", "/"), NewPairWithDelimiter("eth", "420", "/")}.GetFormatting()
	require.NoError(t, err)
	_, err = Pairs{NewPairWithDelimiter("420", "ETH", "/"), NewPairWithDelimiter("ETH", "420", "/")}.GetFormatting()
	require.NoError(t, err)
}

func TestGetPairsByQuote(t *testing.T) {
	t.Parallel()

	var available Pairs
	_, err := available.GetPairsByQuote(EMPTYCODE)
	require.ErrorIs(t, err, ErrCurrencyPairsEmpty)

	available = Pairs{
		NewBTCUSD(),
		NewPair(LTC, USD),
		NewPair(USD, NZD),
		NewPair(LTC, USDT),
		NewPair(LTC, DAI),
		NewPair(USDT, XRP),
		NewPair(DAI, XRP),
	}

	_, err = available.GetPairsByQuote(EMPTYCODE)
	require.ErrorIs(t, err, ErrCurrencyCodeEmpty)

	got, err := available.GetPairsByQuote(USD)
	require.NoError(t, err)

	if len(got) != 2 {
		t.Fatalf("received: '%v' but expected '%v'", len(got), 2)
	}

	got, err = available.GetPairsByQuote(BTC)
	require.NoError(t, err)

	if len(got) != 0 {
		t.Fatalf("received: '%v' but expected '%v'", len(got), 0)
	}
}

func TestGetPairsByBase(t *testing.T) {
	t.Parallel()

	var available Pairs
	_, err := available.GetPairsByBase(EMPTYCODE)
	require.ErrorIs(t, err, ErrCurrencyPairsEmpty)

	available = Pairs{
		NewBTCUSD(),
		NewPair(LTC, USD),
		NewPair(USD, NZD),
		NewPair(LTC, USDT),
		NewPair(LTC, DAI),
		NewPair(USDT, XRP),
		NewPair(DAI, XRP),
	}

	_, err = available.GetPairsByBase(EMPTYCODE)
	require.ErrorIs(t, err, ErrCurrencyCodeEmpty)

	got, err := available.GetPairsByBase(USD)
	require.NoError(t, err)

	if len(got) != 1 {
		t.Fatalf("received: '%v' but expected '%v'", len(got), 1)
	}

	got, err = available.GetPairsByBase(LTC)
	require.NoError(t, err)

	if len(got) != 3 {
		t.Fatalf("received: '%v' but expected '%v'", len(got), 3)
	}
}

// TestPairsEqual exercises Pairs.Equal
func TestPairsEqual(t *testing.T) {
	t.Parallel()
	orig := Pairs{NewPairWithDelimiter("USDT", "BTC", "-"), NewPair(DAI, XRP), NewPair(DAI, BTC)}
	assert.True(t, orig.Equal(Pairs{NewPair(DAI, XRP), NewPair(DAI, BTC), NewPair(USDT, BTC)}), "Equal Pairs should return true")
	assert.Equal(t, "USDT-BTC", orig[0].String(), "Equal Pairs should not effect original order or format")
	assert.False(t, orig.Equal(Pairs{NewPair(DAI, XRP), NewPair(DAI, BTC), NewPair(USD, LTC)}), "UnEqual Pairs should return false")
}

func TestFindPairDifferences(t *testing.T) {
	pairList, err := NewPairsFromStrings([]string{defaultPairWDelimiter, "ETH-USD", "LTC-USD"})
	require.NoError(t, err)

	dash, err := NewPairsFromStrings([]string{"DASH-USD"})
	require.NoError(t, err)

	// Test new pair update
	diff, err := pairList.FindDifferences(dash, PairFormat{Delimiter: DashDelimiter, Uppercase: true})
	require.NoError(t, err)
	assert.Len(t, diff.New, 1)
	assert.Len(t, diff.Remove, 3)

	diff, err = pairList.FindDifferences(Pairs{}, EMPTYFORMAT)
	require.NoError(t, err)
	assert.Empty(t, diff.New)
	assert.Len(t, diff.Remove, 3)
	assert.True(t, diff.FormatDifference)

	diff, err = Pairs{}.FindDifferences(pairList, EMPTYFORMAT)
	require.NoError(t, err)
	assert.Len(t, diff.New, 3)
	assert.Empty(t, diff.Remove)
	assert.True(t, diff.FormatDifference)

	// Test that the supplied pair lists are the same, so
	// no newPairs or removedPairs
	diff, err = pairList.FindDifferences(pairList, PairFormat{Delimiter: DashDelimiter, Uppercase: true})
	require.NoError(t, err)
	assert.Empty(t, diff.New)
	assert.Empty(t, diff.Remove)
	assert.False(t, diff.FormatDifference)

	_, err = pairList.FindDifferences(Pairs{EMPTYPAIR}, EMPTYFORMAT)
	require.ErrorIs(t, err, ErrCurrencyPairEmpty)

	_, err = Pairs{EMPTYPAIR}.FindDifferences(pairList, EMPTYFORMAT)
	require.ErrorIs(t, err, ErrCurrencyPairEmpty)

	// Test duplication
	duplication, err := NewPairsFromStrings([]string{defaultPairWDelimiter, "ETH-USD", "LTC-USD", "ETH-USD"})
	require.NoError(t, err)

	_, err = pairList.FindDifferences(duplication, EMPTYFORMAT)
	require.ErrorIs(t, err, ErrPairDuplication)

	// This will allow for the removal of the duplicated item to be returned if
	// contained in the original list.
	diff, err = duplication.FindDifferences(pairList, EMPTYFORMAT)
	require.NoError(t, err)
	require.Len(t, diff.Remove, 1)
	require.True(t, diff.Remove[0].Equal(pairList[1]))

	original, err := NewPairsFromStrings([]string{"ETH-USD", "LTC-USD", "ETH-USD"})
	require.NoError(t, err)

	compare, err := NewPairsFromStrings([]string{"ETH-123", "LTC-123", "MEOW-123"})
	require.NoError(t, err)

	diff, err = original.FindDifferences(compare, PairFormat{Delimiter: DashDelimiter, Uppercase: true})
	require.NoError(t, err)
	require.False(t, diff.FormatDifference)
}

func BenchmarkFindDifferences(b *testing.B) {
	original, err := NewPairsFromStrings([]string{"ETH-USD", "LTC-USD", "ETH-USD"})
	require.NoError(b, err)

	compare, err := NewPairsFromStrings([]string{"ETH-123", "LTC-123", "MEOW-123"})
	require.NoError(b, err)

	for b.Loop() {
		_, err = original.FindDifferences(compare, EMPTYFORMAT)
		require.NoError(b, err)
	}
}
