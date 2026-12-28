package currency

import (
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
)

func TestRoleString(t *testing.T) {
	if Unset.String() != UnsetRoleString {
		t.Errorf("Role String() error expected %s but received %s",
			UnsetRoleString,
			Unset)
	}

	if Fiat.String() != FiatCurrencyString {
		t.Errorf("Role String() error expected %s but received %s",
			FiatCurrencyString,
			Fiat)
	}

	if Cryptocurrency.String() != CryptocurrencyString {
		t.Errorf("Role String() error expected %s but received %s",
			CryptocurrencyString,
			Cryptocurrency)
	}

	if Token.String() != TokenString {
		t.Errorf("Role String() error expected %s but received %s",
			TokenString,
			Token)
	}

	if Contract.String() != ContractString {
		t.Errorf("Role String() error expected %s but received %s",
			ContractString,
			Contract)
	}

	var random Role = 1 << 7

	if random.String() != UnsetRoleString {
		t.Errorf("Role String() error expected %s but received %s",
			"UNKNOWN",
			random)
	}
}

func TestRoleMarshalJSON(t *testing.T) {
	d, err := json.Marshal(Fiat)
	if err != nil {
		t.Error("Role MarshalJSON() error", err)
	}

	if expected := `"fiatcurrency"`; string(d) != expected {
		t.Errorf("Role MarshalJSON() error expected %s but received %s",
			expected,
			string(d))
	}
}

// TestRoleUnmarshalJSON logic test
func TestRoleUnmarshalJSON(t *testing.T) {
	type AllTheRoles struct {
		RoleOne     Role `json:"RoleOne"`
		RoleTwo     Role `json:"RoleTwo"`
		RoleThree   Role `json:"RoleThree"`
		RoleFour    Role `json:"RoleFour"`
		RoleFive    Role `json:"RoleFive"`
		RoleSix     Role `json:"RoleSix"`
		RoleUnknown Role `json:"RoleUnknown"`
	}

	outgoing := AllTheRoles{
		RoleOne:   Unset,
		RoleTwo:   Cryptocurrency,
		RoleThree: Fiat,
		RoleFour:  Token,
		RoleFive:  Contract,
		RoleSix:   Stable,
	}

	e, err := json.Marshal(1337)
	if err != nil {
		t.Fatal("Role UnmarshalJSON() error", err)
	}

	var incoming AllTheRoles
	err = json.Unmarshal(e, &incoming)
	if err == nil {
		t.Fatal("Role UnmarshalJSON() Expected error")
	}

	e, err = json.Marshal(outgoing)
	if err != nil {
		t.Fatal("Role UnmarshalJSON() error", err)
	}

	err = json.Unmarshal(e, &incoming)
	if err != nil {
		t.Fatal("Role UnmarshalJSON() error", err)
	}

	if incoming.RoleOne != Unset {
		t.Errorf("Role String() error expected %s but received %s",
			Unset,
			incoming.RoleOne)
	}

	if incoming.RoleTwo != Cryptocurrency {
		t.Errorf("Role String() error expected %s but received %s",
			Cryptocurrency,
			incoming.RoleTwo)
	}

	if incoming.RoleThree != Fiat {
		t.Errorf("Role String() error expected %s but received %s",
			Fiat,
			incoming.RoleThree)
	}

	if incoming.RoleFour != Token {
		t.Errorf("Role String() error expected %s but received %s",
			Token,
			incoming.RoleFour)
	}

	if incoming.RoleFive != Contract {
		t.Errorf("Role String() error expected %s but received %s",
			Contract,
			incoming.RoleFive)
	}

	if incoming.RoleUnknown != Unset {
		t.Errorf("Role String() error expected %s but received %s",
			incoming.RoleFive,
			incoming.RoleUnknown)
	}
	var unhandled Role
	err = unhandled.UnmarshalJSON([]byte("\"ThisIsntReal\""))
	if err == nil {
		t.Error("Expected unmarshall error")
	}

	err = unhandled.UnmarshalJSON([]byte(`1336`))
	if err == nil {
		t.Error("Expected unmarshall error")
	}
}

func (b *BaseCodes) assertRole(t *testing.T, c Code, r Role) {
	t.Helper()
	b.mtx.Lock()
	defer b.mtx.Unlock()
	stored, ok := b.Items[c.Item.Symbol]
	if !ok {
		t.Fatal("code pointer not found")
	}
	for x := range stored {
		if stored[x] != c.Item {
			continue
		}
		if stored[x].Role != r {
			t.Fatalf("unexpected role received: %v but expected: %v", stored[x].Role, r)
		}
		return
	}
	t.Fatal("code pointer not found")
}

func TestBaseCode(t *testing.T) {
	var main BaseCodes
	if main.HasData() {
		t.Errorf("BaseCode HasData() error expected false but received %v",
			main.HasData())
	}

	catsUnset := main.Register("CATS", Unset)
	main.assertRole(t, catsUnset, Unset)
	if !main.HasData() {
		t.Errorf("BaseCode HasData() error expected true but received %v",
			main.HasData())
	}

	// Changes unset to fiat
	catsFiat := main.Register("CATS", Fiat)
	main.assertRole(t, catsUnset, Fiat)

	// Register as unset, will return first match.
	otherFiatCat := main.Register("CATS", Unset)
	main.assertRole(t, otherFiatCat, Fiat)
	if !otherFiatCat.Equal(catsFiat) {
		t.Errorf("BaseCode Match() error expected true but received %v",
			false)
	}

	// Register as fiat, will return fiat match.
	thatOtherFiatCat := main.Register("CATS", Fiat)
	main.assertRole(t, otherFiatCat, Fiat)
	if !thatOtherFiatCat.Equal(catsFiat) {
		t.Errorf("BaseCode Match() error expected true but received %v",
			false)
	}

	// Register as stable, will return a different currency with the same
	// currency code.
	superStableCatNoShakes := main.Register("CATS", Stable)
	main.assertRole(t, superStableCatNoShakes, Stable)
	if superStableCatNoShakes.Equal(catsFiat) {
		t.Errorf("BaseCode Match() error expected true but received %v",
			true)
	}

	// Due to the role being unset originally, this will be set to Fiat when
	// explicitly set.
	if !catsUnset.Equal(catsFiat) {
		t.Fatal("both should be the same")
	}

	if main.Register("DOGS", Unset).Equal(catsUnset) {
		t.Errorf("BaseCode Match() error expected false but received %v",
			true)
	}

	loadedCurrencies := main.GetCurrencies()

	if loadedCurrencies.Contains(main.Register("OWLS", Unset)) {
		t.Errorf("BaseCode Contains() error expected false but received %v",
			true)
	}

	if !loadedCurrencies.Contains(catsFiat) {
		t.Errorf("BaseCode Contains() error expected true but received %v",
			false)
	}

	main.Register("XBTUSD", Unset)
	err := main.UpdateCurrency(&Item{
		FullName: "Bitcoin Perpetual",
		Symbol:   "XBTUSD",
		Role:     Contract,
	})
	if err != nil {
		t.Fatal(err)
	}

	main.Register("BTC", Unset)
	err = main.UpdateCurrency(&Item{
		FullName: "Bitcoin",
		Symbol:   "BTC",
		ID:       1337,
	})
	require.ErrorIs(t, err, errRoleUnset)

	err = main.UpdateCurrency(&Item{
		FullName: "Bitcoin",
		Symbol:   "BTC",
		ID:       1337,
		Role:     Cryptocurrency,
	})
	if err != nil {
		t.Fatal(err)
	}

	aud := main.Register("AUD", Unset)
	err = main.UpdateCurrency(&Item{
		FullName: "Unreal Dollar",
		Symbol:   "AUD",
		ID:       1111,
		Role:     Fiat,
	})
	if err != nil {
		t.Fatal(err)
	}

	if aud.Item.FullName != "Unreal Dollar" {
		t.Error("Expected fullname to update for AUD")
	}

	err = main.UpdateCurrency(&Item{
		FullName: "Australian Dollar",
		Symbol:   "AUD",
		ID:       1336,
		Role:     Fiat,
	})
	if err != nil {
		t.Fatal(err)
	}

	aud.Item.Role = Unset
	err = main.UpdateCurrency(&Item{
		FullName: "Australian Dollar",
		Symbol:   "AUD",
		ID:       1336,
		Role:     Fiat,
	})
	if err != nil {
		t.Fatal(err)
	}
	if aud.Item.Role != Fiat {
		t.Error("Expected role to change to Fiat")
	}

	main.Register("PPT", Unset)
	err = main.UpdateCurrency(&Item{
		FullName:   "Populous",
		Symbol:     "PPT",
		AssocChain: "ETH",
		ID:         1335,
		Role:       Token,
	})
	if err != nil {
		t.Fatal(err)
	}

	contract := main.Register("XBTUSD", Unset)

	if contract.IsFiatCurrency() {
		t.Errorf("BaseCode IsFiatCurrency() error expected false but received %v",
			true)
	}

	if contract.IsCryptocurrency() {
		t.Errorf("BaseCode IsCryptocurrency() error expected false but received %v",
			true)
	}

	err = main.LoadItem(nil)
	require.ErrorIs(t, err, errItemIsNil)

	err = main.LoadItem(&Item{})
	require.ErrorIs(t, err, errItemIsEmpty)

	err = main.LoadItem(&Item{
		ID:       0,
		FullName: "Cardano",
		Role:     Cryptocurrency,
		Symbol:   "ADA",
	})
	if err != nil {
		t.Fatal(err)
	}

	err = main.LoadItem(&Item{
		ID:       0,
		FullName: "Cardano",
		Role:     Cryptocurrency,
		Symbol:   "ADA",
	})
	if err != nil {
		t.Fatal(err)
	}

	full, err := main.GetFullCurrencyData()
	if err != nil {
		t.Error("BaseCode GetFullCurrencyData error", err)
	}

	if len(full.Contracts) != 1 {
		t.Errorf("BaseCode GetFullCurrencyData() error expected 1 but received %v",
			len(full.Contracts))
	}

	if len(full.Cryptocurrency) != 2 {
		t.Errorf("BaseCode GetFullCurrencyData() error expected 1 but received %v",
			len(full.Cryptocurrency))
	}

	if len(full.FiatCurrency) != 2 {
		t.Errorf("BaseCode GetFullCurrencyData() error expected 1 but received %v",
			len(full.FiatCurrency))
	}

	if len(full.Token) != 1 {
		t.Errorf("BaseCode GetFullCurrencyData() error expected 1 but received %v",
			len(full.Token))
	}

	if len(full.UnsetCurrency) != 2 {
		t.Errorf("BaseCode GetFullCurrencyData() error expected 3 but received %v",
			len(full.UnsetCurrency))
	}

	lastMainUpdate, ok := full.LastMainUpdate.(int64)
	if !ok {
		t.Error("unable to type assert LastMainUpdate")
	}
	if lastMainUpdate != -62135596800 {
		t.Errorf("BaseCode GetFullCurrencyData() error expected -62135596800 but received %d",
			full.LastMainUpdate)
	}

	err = main.LoadItem(&Item{
		ID:       0,
		FullName: "Cardano",
		Role:     Role(99),
		Symbol:   "ADA",
	})
	if err != nil {
		t.Error("BaseCode LoadItem() error", err)
	}
	_, err = main.GetFullCurrencyData()
	if err == nil {
		t.Error("Expected 'Role undefined'")
	}

	main.Items["CATS"][0].FullName = "Hello"
	err = main.UpdateCurrency(&Item{
		FullName: "MEWOW",
		Symbol:   "CATS",
		ID:       1338,
		Role:     Fiat,
	})
	if err != nil {
		t.Fatal(err)
	}

	if main.Items["CATS"][0].FullName != "MEWOW" {
		t.Error("Fullname not updated")
	}

	err = main.UpdateCurrency(&Item{
		FullName: "WOWCATS",
		Symbol:   "CATS",
		ID:       3,
		Role:     Fiat,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Creates a new item under a different currency role
	if main.Items["CATS"][0].ID != 3 {
		t.Error("ID not updated")
	}

	main.Items["CATS"][0].Role = Unset

	err = main.UpdateCurrency(&Item{
		FullName: "MEWOW",
		Symbol:   "CATS",
		ID:       1338,
		Role:     Cryptocurrency,
	})
	if err != nil {
		t.Fatal(err)
	}
	if main.Items["CATS"][0].ID != 1338 {
		t.Error("ID not updated")
	}
}

func TestBaseCodesRegister(t *testing.T) {
	t.Parallel()
	type registered struct {
		Symbol, Lower string
		Role          Role
	}
	long := strings.Repeat("LONGCODE", 5)
	for _, tc := range []struct {
		name          string
		first, second string
		firstRole     Role
		secondRole    Role
		exp           registered
		upperCase     bool
	}{
		{name: "upper case of an existing code", first: "CATS", second: "CATS", exp: registered{"CATS", "cats", Unset}, upperCase: true},
		{name: "lower case of an existing code", first: "CATS", second: "cats", exp: registered{"CATS", "cats", Unset}},
		{name: "mixed case of an existing code", first: "cats", second: "cAtS", exp: registered{"CATS", "cats", Unset}, upperCase: true},
		{name: "existing code keeps its role", first: "CATS", firstRole: Fiat, second: "cats", exp: registered{"CATS", "cats", Fiat}},
		{name: "role is set on an existing code", first: "CATS", second: "cats", secondRole: Fiat, exp: registered{"CATS", "cats", Fiat}},
		{name: "non-ASCII code", first: "ÜBER", second: "über", exp: registered{"ÜBER", "über", Unset}},
		{name: "code longer than 32 bytes", first: long, second: strings.ToLower(long), exp: registered{long, strings.ToLower(long), Unset}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var b BaseCodes
			first := b.Register(tc.first, tc.firstRole)
			second := b.Register(tc.second, tc.secondRole)
			require.NotNil(t, second.Item, "Register must return an item")
			assert.Same(t, first.Item, second.Item, "Register should return the existing item")
			assert.Equal(t, tc.exp, registered{second.Item.Symbol, second.Item.Lower, second.Item.Role}, "Register should return the expected item")
			assert.Equal(t, tc.upperCase, second.upperCase, "Register should keep the case of its input")
			assert.Len(t, b.Items, 1, "Register should not add an item for an existing code")
		})
	}

	t.Run("empty", func(t *testing.T) {
		t.Parallel()
		var b BaseCodes
		assert.Equal(t, EMPTYCODE, b.Register("", Unset), "Register should return an empty code for an empty string")
		assert.Empty(t, b.Items, "Register should not add an empty code")
	})

	t.Run("existing code with another role", func(t *testing.T) {
		t.Parallel()
		var b BaseCodes
		fiat := b.Register("CATS", Fiat)
		crypto := b.Register("cats", Cryptocurrency)
		require.NotNil(t, crypto.Item, "Register must return an item")
		assert.NotSame(t, fiat.Item, crypto.Item, "Register should add another item for a code registered with another role")
		assert.Equal(t, Cryptocurrency, crypto.Item.Role, "Register should give the added item its role")
		assert.Len(t, b.Items["CATS"], 2, "Register should keep both items under the code")
		assert.Same(t, fiat.Item, b.Register("cats", Unset).Item, "Register should return the first item for a code registered without a role")
	})

	t.Run("new code", func(t *testing.T) {
		t.Parallel()
		var b BaseCodes
		c := b.Register("dogs", Unset)
		require.NotNil(t, c.Item, "Register must return an item")
		assert.Equal(t, "DOGS", c.Item.Symbol, "Register should store the code upper cased")
		assert.Equal(t, "dogs", c.Item.Lower, "Register should store the lower case code")
		assert.False(t, c.upperCase, "Register should keep the case of its input")
	})
}

func TestLookup(t *testing.T) {
	t.Parallel()
	var b BaseCodes
	cats := b.Register("CATS", Unset)
	exact := strings.Repeat("A", 32)
	exactCode := b.Register(exact, Unset)
	b.Register("ÜBER", Unset)
	long := strings.Repeat("B", 33)
	b.Register(long, Unset)

	for _, tc := range []struct {
		name      string
		code      string
		exp       *Item
		upperCase bool
	}{
		{name: "upper case", code: "CATS", exp: cats.Item, upperCase: true},
		{name: "lower case", code: "cats", exp: cats.Item},
		{name: "mixed case", code: "caTs", exp: cats.Item, upperCase: true},
		{name: "A as the only capital", code: "Az", exp: b.Register("AZ", Unset).Item, upperCase: true},
		{name: "Z as the only capital", code: "aZ", exp: b.Register("AZ", Unset).Item, upperCase: true},
		{name: "characters either side of both letter ranges", code: "a@[`{z", exp: b.Register("A@[`{Z", Unset).Item},
		{name: "32 bytes", code: strings.ToLower(exact), exp: exactCode.Item},
		{name: "not registered", code: "dogs"},
		{name: "non-ASCII", code: "über"},
		{name: "non-ASCII capital", code: "Über"},
		{name: "longer than 32 bytes", code: long},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c, ok := lookup(&b, tc.code)
			if tc.exp == nil {
				assert.False(t, ok, "lookup should not find the code")
				assert.Equal(t, EMPTYCODE, c, "lookup should return an empty code when it does not find one")
				return
			}
			assert.True(t, ok, "lookup should find the code")
			assert.Equal(t, Code{Item: tc.exp, upperCase: tc.upperCase}, c, "lookup should return the registered item in the case of its input")
		})
	}
}

func TestNewCodeFormatting(t *testing.T) {
	require.True(t, NewCode("BTC").upperCase)
	require.False(t, NewCode("btc").upperCase)
	require.True(t, NewCode("BTC").Equal(NewCode("btc")))
	require.False(t, NewCode("420").upperCase)
	require.False(t, NewCode("btc420").upperCase)
	require.False(t, NewCode("420").Lower().upperCase)
	require.True(t, NewCode("4BTC").upperCase)
}

func TestNewCodeFromText(t *testing.T) {
	t.Parallel()
	for _, text := range []string{"BTC", "btc", "NEWCODEFROMTEXT", "newcodefromtext", "币安人生", ""} {
		t.Run(strconv.Quote(text), func(t *testing.T) {
			t.Parallel()
			data := []byte(text)
			code := newCodeFromText(data)
			clear(data)
			assert.Equal(t, NewCode(text), code, "newCodeFromText should return the code NewCode does, whatever becomes of its bytes")
			assert.Equal(t, code, newCodeFromText(text), "newCodeFromText should return the same code for a string")
		})
	}
}

func TestCodeString(t *testing.T) {
	if cc, expected := NewCode("TEST"), "TEST"; cc.String() != expected {
		t.Errorf("Currency Code String() error expected %s but received %s",
			expected, cc)
	}
}

func TestCodeLower(t *testing.T) {
	if cc, expected := NewCode("TEST"), "test"; cc.Lower().String() != expected {
		t.Errorf("Currency Code Lower() error expected %s but received %s",
			expected,
			cc.Lower())
	}
}

func TestCodeUpper(t *testing.T) {
	if cc, expected := NewCode("test"), "TEST"; cc.Upper().String() != expected {
		t.Errorf("Currency Code Upper() error expected %s but received %s",
			expected,
			cc.Upper())
	}
}

// TestCodeUnmarshalJSON is not parallel, as other tests could then register its codes before it does
func TestCodeUnmarshalJSON(t *testing.T) {
	var unmarshalHere Code
	expected := "BRO"
	encoded, err := json.Marshal(expected)
	if err != nil {
		t.Fatal("Currency Code UnmarshalJSON error", err)
	}

	err = json.Unmarshal(encoded, &unmarshalHere)
	if err != nil {
		t.Fatal("Currency Code UnmarshalJSON error", err)
	}

	err = json.Unmarshal(encoded, &unmarshalHere)
	if err != nil {
		t.Fatal("Currency Code UnmarshalJSON error", err)
	}

	if unmarshalHere.String() != expected {
		t.Errorf("Currency Code Upper() error expected %s but received %s",
			expected,
			unmarshalHere)
	}

	encoded, err = json.Marshal(1336) // :'(
	if err != nil {
		t.Fatal(err)
	}
	err = json.Unmarshal(encoded, &unmarshalHere)
	if err == nil {
		t.Fatal("expected error")
	}

	t.Run("a code outlives the JSON it was read from", func(t *testing.T) {
		data := []byte(`"UNMARSHALLED"`)
		var registered Code
		require.NoError(t, registered.UnmarshalJSON(data), "UnmarshalJSON must register a new code")
		copy(data[1:], "OVERWRITTEN!")
		assert.Equal(t, "UNMARSHALLED", registered.String(), "a code should not change with the JSON it was read from")
	})
}

func TestUnquote(t *testing.T) {
	t.Parallel()
	for _, data := range []string{
		`"BTC-USD"`, `""`, `" BTC "`, `"\u0042TC"`, `"B\\TC"`, `"币安人生"`, "\"\xff\"", `null`,
		`"`, `"BTC`, `BTC"`, `BTC`, "\"B\nTC\"", `"B"TC"`, `"BTC\"`, `1`, `{}`, ``,
	} {
		t.Run(strconv.Quote(data), func(t *testing.T) {
			t.Parallel()
			var exp string
			expErr := json.Unmarshal([]byte(data), &exp)
			got, err := unquote([]byte(data))
			assert.Equal(t, expErr, err, "unquote should return the error json.Unmarshal does")
			assert.Equal(t, exp, string(got), "unquote should return the text json.Unmarshal does")
		})
	}
}

func TestCodeMarshalJSON(t *testing.T) {
	quickstruct := struct {
		Codey Code `json:"sweetCodes"`
	}{
		Codey: NewCode("BRO"),
	}

	expectedJSON := `{"sweetCodes":"BRO"}`

	encoded, err := json.Marshal(quickstruct)
	if err != nil {
		t.Fatal("Currency Code UnmarshalJSON error", err)
	}

	if string(encoded) != expectedJSON {
		t.Errorf("Currency Code Upper() error expected %s but received %s",
			expectedJSON,
			string(encoded))
	}

	quickstruct = struct {
		Codey Code `json:"sweetCodes"`
	}{
		Codey: EMPTYCODE, // nil code
	}

	encoded, err = json.Marshal(quickstruct)
	if err != nil {
		t.Fatal("Currency Code UnmarshalJSON error", err)
	}

	newExpectedJSON := `{"sweetCodes":""}`
	if string(encoded) != newExpectedJSON {
		t.Errorf("Currency Code Upper() error expected %s but received %s",
			newExpectedJSON, string(encoded))
	}
}

func TestIsFiatCurrency(t *testing.T) {
	if EMPTYCODE.IsFiatCurrency() {
		t.Errorf("TestIsFiatCurrency cannot match currency, %s.", EMPTYCODE)
	}
	if !USD.IsFiatCurrency() {
		t.Errorf("TestIsFiatCurrency cannot match currency, %s.", USD)
	}
	if !CNY.IsFiatCurrency() {
		t.Errorf("TestIsFiatCurrency cannot match currency, %s.", CNY)
	}
	if LINO.IsFiatCurrency() {
		t.Errorf("TestIsFiatCurrency cannot match currency, %s.", LINO)
	}
	if USDT.IsFiatCurrency() {
		t.Errorf("TestIsFiatCurrency cannot match currency, %s.", USDT)
	}
	if DAI.IsFiatCurrency() {
		t.Errorf("TestIsFiatCurrency cannot match currency, %s.", DAI)
	}
}

func TestIsCryptocurrency(t *testing.T) {
	if EMPTYCODE.IsCryptocurrency() {
		t.Errorf("TestIsCryptocurrency cannot match currency, %s.",
			EMPTYCODE)
	}
	if !BTC.IsCryptocurrency() {
		t.Errorf("TestIsCryptocurrency cannot match currency, %s.",
			BTC)
	}
	if !LTC.IsCryptocurrency() {
		t.Errorf("TestIsCryptocurrency cannot match currency, %s.",
			LTC)
	}
	if AUD.IsCryptocurrency() {
		t.Errorf("TestIsCryptocurrency cannot match currency, %s.",
			AUD)
	}
	if !USDT.IsCryptocurrency() {
		t.Errorf(
			"TestIsCryptocurrency cannot match currency, %s.", USD)
	}
	if !DAI.IsCryptocurrency() {
		t.Errorf(
			"TestIsCryptocurrency cannot match currency, %s.", USD)
	}
}

func TestIsStableCurrency(t *testing.T) {
	if EMPTYCODE.IsStableCurrency() {
		t.Errorf("TestIsStableCurrency cannot match currency, %s.", EMPTYCODE)
	}
	if BTC.IsStableCurrency() {
		t.Errorf("TestIsStableCurrency cannot match currency, %s.", BTC)
	}
	if LTC.IsStableCurrency() {
		t.Errorf("TestIsStableCurrency cannot match currency, %s.", LTC)
	}
	if AUD.IsStableCurrency() {
		t.Errorf("TestIsStableCurrency cannot match currency, %s.", AUD)
	}
	if !USDT.IsStableCurrency() {
		t.Errorf("TestIsStableCurrency cannot match currency, %s.", USDT)
	}
	if !DAI.IsStableCurrency() {
		t.Errorf("TestIsStableCurrency cannot match currency, %s.", DAI)
	}
}

func TestItemString(t *testing.T) {
	newItem := Item{
		ID:         1337,
		FullName:   "Hello,World",
		Symbol:     "HWORLD",
		AssocChain: "Silly",
	}

	assert.Equal(t, "HWORLD", newItem.String())
}

func BenchmarkNewCode(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		_ = NewCode("someCode")
	}
}

func TestCodeMarshalText(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		code Code
		exp  string
	}{
		{"upper", BTC, "BTC"},
		{"lower", NewCode("BTC").Lower(), "btc"},
		{"empty", EMPTYCODE, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b, err := tc.code.MarshalText()
			require.NoError(t, err, "MarshalText must not error")
			assert.Equal(t, tc.exp, string(b), "MarshalText should return the symbol unquoted")
		})
	}
}

func TestCodeUnmarshalText(t *testing.T) {
	t.Parallel()
	var c Code
	require.NoError(t, c.UnmarshalText([]byte("BTC")), "UnmarshalText must not error")
	assert.True(t, c.Equal(BTC), "UnmarshalText should resolve to the same item as the constant")
	assert.Equal(t, "BTC", c.String(), "UnmarshalText should preserve the case it was given")

	require.NoError(t, c.UnmarshalText(nil), "UnmarshalText must not error on empty input")
	assert.True(t, c.IsEmpty(), "empty input should unmarshal to an empty code")

	require.NoError(t, c.UnmarshalText([]byte("btc")), "UnmarshalText must not error")
	assert.Equal(t, "btc", c.String(), "UnmarshalText should preserve the case it was given")
	assert.True(t, c.Equal(BTC), "case should not change which item the code resolves to")
}

// TestCodeAsMapKey guards the text methods, which only sonic needs: it ignores MarshalJSON for
// map keys where json/v2 under this package's options calls it
func TestCodeAsMapKey(t *testing.T) {
	t.Parallel()
	var got map[Code]int
	require.NoError(t, json.Unmarshal([]byte(`{"BTC":1,"USDT":2}`), &got), "Unmarshal must not error")
	assert.Equal(t, map[Code]int{BTC: 1, USDT: 2}, got, "a map keyed by Code should decode")

	b, err := json.Marshal(map[Code]int{BTC: 1})
	require.NoError(t, err, "Marshal must not error")
	assert.JSONEq(t, `{"BTC":1}`, string(b), "a map keyed by Code should marshal")
}
