package currency

import (
	"fmt"
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewConversionFromString(t *testing.T) {
	conv, err := NewConversionFromString("AUDUSD")
	assert.NoError(t, err, "NewConversionFromString should not error")
	assert.Equal(t, "AUDUSD", conv.String(), "Should provide correct conversion currency")
	r, err := conv.GetRate()
	assert.NoError(t, err, "GetRate should not error")
	assert.Positive(t, r, "Should provide correct conversion rate")

	conv, err = NewConversionFromString("audusd")
	assert.NoError(t, err, "NewConversionFromString should not error")
	assert.Equal(t, "audusd", conv.String(), "Should provide correct conversion for lowercase")
	r, err = conv.GetRate()
	assert.NoError(t, err, "GetRate should not error")
	assert.Positive(t, r, "Should provide correct conversion rate")

	t.Run("short pair returns error without panicking", func(t *testing.T) {
		for _, pair := range []string{"", "AU", "AUD", "AUDU"} {
			_, err := NewConversionFromString(pair)
			require.ErrorIs(t, err, errInvalidConversionPair, "NewConversionFromString must reject short pair strings")
		}
	})
}

func TestNewConversionFromStrings(t *testing.T) {
	from := "AUD"
	to := "USD"

	conv, err := NewConversionFromStrings(from, to)
	if err != nil {
		t.Error(err)
	}

	if expected := "AUDUSD"; conv.String() != expected {
		t.Errorf("NewConversion() error expected %s but received %s",
			expected,
			conv)
	}
}

func TestNewConversion(t *testing.T) {
	from := NewCode("AUD")
	to := NewCode("USD")

	conv, err := NewConversion(from, to)
	if err != nil {
		t.Error(err)
	}

	if expected := "AUDUSD"; conv.String() != expected {
		t.Errorf("NewConversion() error expected %s but received %s",
			expected,
			conv)
	}
}

func TestConversionIsInvalid(t *testing.T) {
	from := AUD
	to := USD

	conv, err := NewConversion(from, to)
	if err != nil {
		t.Fatal(err)
	}

	if conv.IsInvalid() {
		t.Errorf("IsInvalid() error expected false but received %v",
			conv.IsInvalid())
	}

	to = AUD
	if _, err = NewConversion(from, to); err == nil {
		t.Error("Expected error")
	}
}

func TestConversionIsFiatPair(t *testing.T) {
	from := AUD
	to := USD

	conv, err := NewConversion(from, to)
	if err != nil {
		t.Fatal(err)
	}

	if !conv.IsFiat() {
		t.Errorf("IsFiatPair() error expected true but received %v",
			conv.IsFiat())
	}

	to = LTC
	if _, err = NewConversion(from, to); err == nil {
		t.Error("Expected error")
	}
}

func TestConversionsRatesSystem(t *testing.T) {
	var SuperDuperConversionSystem ConversionRates

	if SuperDuperConversionSystem.HasData() {
		t.Fatalf("HasData() error expected false but received %v",
			SuperDuperConversionSystem.HasData())
	}

	testmap := map[string]float64{
		"USDAUD": 1.3969317581,
		"USDBRL": 3.7047257979,
		"USDCAD": 1.3186386881,
		"USDCHF": 1,
		"USDCNY": 6.7222712044,
		"USDCZK": 22.6406277552,
		"USDDKK": 6.5785575736,
		"USDEUR": 0.8816787163,
		"USDGBP": 0.7665755599,
		"USDHKD": 7.8492329395,
		"USDILS": 3.6152354082,
		"USDINR": 71.154558279,
		"USDJPY": 110.7476635514,
		"USDKRW": 1122.7913948157,
		"USDMXN": 19.1589666725,
		"USDNOK": 8.5818197849,
		"USDNZD": 1.4559160642,
		"USDPLN": 3.8304531829,
		"USDRUB": 65.7533062952,
		"USDSEK": 9.3196085346,
		"USDSGD": 1.3512608006,
		"USDTHB": 31.0950449656,
		"USDZAR": 14.138070887,
	}

	err := SuperDuperConversionSystem.Update(testmap)
	if err != nil {
		t.Fatal(err)
	}

	err = SuperDuperConversionSystem.Update(nil)
	if err == nil {
		t.Fatal("Update() error cannot be nil")
	}

	if !SuperDuperConversionSystem.HasData() {
		t.Fatalf("HasData() error expected true but received %v",
			SuperDuperConversionSystem.HasData())
	}

	// * to a rate
	p := SuperDuperConversionSystem.m[USD.Item][AUD.Item]
	// inverse * to a rate
	pi := SuperDuperConversionSystem.m[AUD.Item][USD.Item]

	expectedRate := 1396.9317581
	if r := *p * 1000; r != expectedRate {
		t.Errorf("Convert() error expected %.13f but received %.13f",
			expectedRate,
			r)
	}

	expectedInverseRate := float64(1000)
	if inverseR := *pi * expectedRate; inverseR != expectedInverseRate {
		t.Errorf("Convert() error expected %.13f but received %.13f",
			expectedInverseRate,
			inverseR)
	}

	t.Run("subsequent update refreshes registered handles and full rates", func(t *testing.T) {
		var rates ConversionRates
		require.NoError(t, rates.Update(map[string]float64{"USDJPY": 150.0}), "initial Update must not error")

		handle, err := rates.Register(USD, JPY)
		require.NoError(t, err, "Register must not error")

		rate, err := handle.GetRate()
		require.NoError(t, err, "GetRate must not error")
		require.InDelta(t, 150.0, rate, 1e-12, "initial rate must match")

		invRate, err := handle.GetInversionRate()
		require.NoError(t, err, "GetInversionRate must not error")
		require.InDelta(t, 1.0/150.0, invRate, 1e-12, "initial inverse rate must match")

		fullBefore := rates.GetFullRates()
		require.NotEmpty(t, fullBefore, "GetFullRates must return entries")
		var fullUSDJPY Conversion
		for _, entry := range fullBefore {
			if entry.From.Equal(USD) && entry.To.Equal(JPY) {
				fullUSDJPY = entry
				break
			}
		}
		require.False(t, fullUSDJPY.IsInvalid(), "full rates must contain USDJPY")
		fullInv, err := fullUSDJPY.GetInversionRate()
		require.NoError(t, err, "GetInversionRate on GetFullRates entry must not error")
		require.InDelta(t, 1.0/150.0, fullInv, 1e-12, "full rate inverse must match")

		require.NoError(t, rates.Update(map[string]float64{"USDJPY": 160.0}), "refresh Update must not error")

		updatedRate, err := handle.GetRate()
		require.NoError(t, err, "GetRate after Update must not error")
		assert.InDelta(t, 160.0, updatedRate, 1e-12, "registered handle rate should reflect updated value")

		updatedInv, err := handle.GetInversionRate()
		require.NoError(t, err, "GetInversionRate after Update must not error")
		assert.InDelta(t, 1.0/160.0, updatedInv, 1e-12, "registered handle inverse rate should reflect updated value")

		updatedFullRate, err := fullUSDJPY.GetRate()
		require.NoError(t, err, "GetFullRates entry GetRate after Update must not error")
		assert.InDelta(t, 160.0, updatedFullRate, 1e-12, "GetFullRates entry rate should reflect updated value")

		updatedFullInv, err := fullUSDJPY.GetInversionRate()
		require.NoError(t, err, "GetFullRates entry GetInversionRate after Update must not error")
		assert.InDelta(t, 1.0/160.0, updatedFullInv, 1e-12, "GetFullRates entry inverse rate should reflect updated value")
	})

	t.Run("rejects malformed keys and non-positive rates without clearing existing rates", func(t *testing.T) {
		var rates ConversionRates
		require.NoError(t, rates.Update(map[string]float64{"USDJPY": 150.0}), "initial Update must not error")

		for name, tc := range map[string]struct {
			bad     map[string]float64
			wantErr error
		}{
			"empty key":       {bad: map[string]float64{"": 1.0}, wantErr: errInvalidConversionPair},
			"short key":       {bad: map[string]float64{"USD": 1.0}, wantErr: errInvalidConversionPair},
			"five-byte key":   {bad: map[string]float64{"USDJP": 1.0}, wantErr: errInvalidConversionPair},
			"zero rate":       {bad: map[string]float64{"USDJPY": 0}, wantErr: errInvalidConversionRate},
			"negative rate":   {bad: map[string]float64{"USDJPY": -1.5}, wantErr: errInvalidConversionRate},
			"NaN rate":        {bad: map[string]float64{"USDJPY": math.NaN()}, wantErr: errInvalidConversionRate},
			"positive inf":    {bad: map[string]float64{"USDJPY": math.Inf(1)}, wantErr: errInvalidConversionRate},
			"negative inf":    {bad: map[string]float64{"USDJPY": math.Inf(-1)}, wantErr: errInvalidConversionRate},
			"mixed valid+bad": {bad: map[string]float64{"USDJPY": 155.0, "USDEUR": 0}, wantErr: errInvalidConversionRate},
		} {
			t.Run(name, func(t *testing.T) {
				require.ErrorIs(t, rates.Update(tc.bad), tc.wantErr, "Update must reject invalid rate entries")
				got, err := rates.GetRate(USD, JPY)
				require.NoError(t, err, "existing rate must remain intact after rejected Update")
				assert.InDelta(t, 150.0, got, 1e-12, "existing rate should be preserved")
			})
		}
	})
}

func TestGetRate(t *testing.T) {
	from := NewCode("AUD")
	to := NewCode("USD")

	c, err := NewConversion(from, to)
	if err != nil {
		t.Fatal(err)
	}
	rate, err := c.GetRate()
	if err != nil {
		t.Error(err)
	}
	if rate == 0 {
		t.Error("Rate not set")
	}
	inv, err := c.GetInversionRate()
	if err != nil {
		t.Error(err)
	}
	if inv == 0 {
		t.Error("Inverted rate not set")
	}
	conv, err := c.Convert(1)
	if err != nil {
		t.Error(err)
	}
	if rate != conv {
		t.Errorf("Incorrect rate %v %v", rate, conv)
	}
	invConv, err := c.ConvertInverse(1)
	if err != nil {
		t.Error(err)
	}
	if inv != invConv {
		t.Errorf("Incorrect rate %v %v", conv, invConv)
	}

	var convs ConversionRates
	var convRate float64
	_, err = convs.GetRate(BTC, USDT)
	if err == nil {
		t.Errorf("Expected %s", fmt.Errorf("rate not found for from %s to %s conversion",
			BTC,
			USD))
	}
	convRate, err = convs.GetRate(USDT, USD)
	if err != nil {
		t.Error(err)
	}
	if convRate != 1 {
		t.Errorf("Expected rate to be 1")
	}

	convRate, err = convs.GetRate(RUR, RUB)
	if err != nil {
		t.Error(err)
	}
	if convRate != 1 {
		t.Errorf("Expected rate to be 1")
	}

	convRate, err = convs.GetRate(RUB, RUR)
	if err != nil {
		t.Error(err)
	}
	if convRate != 1 {
		t.Errorf("Expected rate to be 1")
	}

	t.Run("missing mutex or inverse rate returns error without panicking", func(t *testing.T) {
		r := 1.25
		noMutex := Conversion{From: USD, To: JPY, rate: &r}
		_, err := noMutex.GetRate()
		require.ErrorIs(t, err, errMutexCopyFailure, "GetRate with nil mutex must return errMutexCopyFailure")

		var rates ConversionRates
		require.NoError(t, rates.Update(map[string]float64{"USDJPY": 150.0}), "Update must not error")
		missingInverse := Conversion{From: USD, To: JPY, rate: &r, mtx: &rates.mtx}
		_, err = missingInverse.GetInversionRate()
		require.ErrorIs(t, err, errInverseRateUndefined, "GetInversionRate with nil inverseRate must return errInverseRateUndefined")
	})
}
