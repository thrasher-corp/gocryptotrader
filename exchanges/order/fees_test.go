package order

import (
	"fmt"
	"math"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/internal/bsonwire"
)

func newTestFees(t *testing.T, amounts ...FeeAmount) Fees {
	t.Helper()
	f, err := NewFees(amounts...)
	require.NoError(t, err, "NewFees must not error")
	return f
}

func detailWithFees(f Fees) Detail {
	var d Detail
	d.SetFees(f)
	return d
}

func fillWithFees(f Fees) TradeHistory {
	var fill TradeHistory
	fill.SetFees(f)
	return fill
}

func TestNewFees(t *testing.T) {
	t.Parallel()

	f, err := NewFees()
	require.NoError(t, err, "NewFees must not error without amounts")
	assert.Equal(t, Fees{reported: true}, f, "NewFees should report no fees without amounts")

	amounts := []FeeAmount{
		{Currency: currency.NewCode("usdt"), Amount: -0.2},
		{Currency: currency.BTC},
		{Currency: currency.NewCode("1inch"), Amount: 0.5},
	}
	f, err = NewFees(amounts...)
	require.NoError(t, err, "NewFees must not error")
	exp := Fees{
		reported: true,
		amounts: []FeeAmount{
			{Currency: currency.NewCode("1INCH"), Amount: 0.5},
			{Currency: currency.BTC},
			{Currency: currency.USDT, Amount: -0.2},
		},
	}
	assert.Equal(t, exp, f, "NewFees should upper-case currencies, keep zero and negative amounts and order by currency")
	amounts[0].Amount = 1
	assert.Equal(t, exp, f, "NewFees should not share its amounts with the caller")

	for _, tc := range []struct {
		name    string
		amounts []FeeAmount
		err     error
	}{
		{name: "empty currency", amounts: []FeeAmount{{Amount: 1}}, err: currency.ErrCurrencyCodeEmpty},
		{name: "NaN", amounts: []FeeAmount{{Currency: currency.BTC, Amount: math.NaN()}}, err: ErrInvalidFeeAmount},
		{name: "positive infinity", amounts: []FeeAmount{{Currency: currency.BTC, Amount: math.Inf(1)}}, err: ErrInvalidFeeAmount},
		{name: "negative infinity", amounts: []FeeAmount{{Currency: currency.BTC, Amount: math.Inf(-1)}}, err: ErrInvalidFeeAmount},
		{name: "duplicate currency", amounts: []FeeAmount{{Currency: currency.BTC, Amount: 1}, {Currency: currency.BTC, Amount: 2}}, err: ErrDuplicateFeeCurrency},
		{name: "duplicate currency in another case", amounts: []FeeAmount{{Currency: currency.USDT, Amount: 1}, {Currency: currency.NewCode("usdt"), Amount: 1}}, err: ErrDuplicateFeeCurrency},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, err := NewFees(tc.amounts...)
			require.ErrorIs(t, err, tc.err, "NewFees must reject the amounts")
			assert.False(t, f.IsReported(), "NewFees should return fees that were not reported on error")
		})
	}
}

func TestFeesIsReported(t *testing.T) {
	t.Parallel()
	assert.False(t, Fees{}.IsReported(), "IsReported should be false for the zero value")
	assert.True(t, newTestFees(t).IsReported(), "IsReported should be true for a snapshot without amounts")
	assert.True(t, newTestFees(t, FeeAmount{Currency: currency.BTC}).IsReported(), "IsReported should be true for a snapshot")
}

func TestFeesAmounts(t *testing.T) {
	t.Parallel()
	assert.Nil(t, Fees{}.Amounts(), "Amounts should be nil for fees that were not reported")
	assert.Nil(t, newTestFees(t).Amounts(), "Amounts should be nil for a snapshot without amounts")

	f := newTestFees(t, FeeAmount{Currency: currency.USDT, Amount: 0.2}, FeeAmount{Currency: currency.BTC, Amount: 0.001})
	exp := []FeeAmount{{Currency: currency.BTC, Amount: 0.001}, {Currency: currency.USDT, Amount: 0.2}}
	amounts := f.Amounts()
	require.Equal(t, exp, amounts, "Amounts must return the amounts ordered by currency")
	amounts[0].Amount = 1
	assert.Equal(t, exp, f.Amounts(), "Amounts should return a copy")
}

func TestFeesMarshalJSON(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		fees Fees
		exp  string
	}{
		{name: "not reported", fees: Fees{}, exp: `null`},
		{name: "no fees", fees: newTestFees(t), exp: `[]`},
		{
			name: "fees",
			fees: newTestFees(t, FeeAmount{Currency: currency.USDT, Amount: -0.2}, FeeAmount{Currency: currency.BTC}),
			exp:  `[{"Currency":"BTC","Amount":0},{"Currency":"USDT","Amount":-0.2}]`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b, err := tc.fees.MarshalJSON()
			require.NoError(t, err, "MarshalJSON must not error")
			assert.JSONEq(t, tc.exp, string(b), "MarshalJSON should encode the fees")
		})
	}
}

func TestFeesUnmarshalJSON(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		data string
		exp  Fees
	}{
		{name: "null", data: `null`, exp: Fees{}},
		{name: "no fees", data: `[]`, exp: Fees{reported: true}},
		{
			name: "fees",
			data: `[{"Currency":"usdt","Amount":-0.2},{"Currency":"BTC","Amount":0}]`,
			exp:  Fees{reported: true, amounts: []FeeAmount{{Currency: currency.BTC}, {Currency: currency.USDT, Amount: -0.2}}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newTestFees(t, FeeAmount{Currency: currency.ETH, Amount: 1})
			require.NoError(t, f.UnmarshalJSON([]byte(tc.data)), "UnmarshalJSON must not error")
			assert.Equal(t, tc.exp, f, "UnmarshalJSON should replace the fees with the decoded ones")
		})
	}

	exp := newTestFees(t, FeeAmount{Currency: currency.ETH, Amount: 1})
	f := exp
	assert.Error(t, f.UnmarshalJSON([]byte(`{}`)), "UnmarshalJSON should reject an object")
	err := f.UnmarshalJSON([]byte(`[{"Currency":"BTC","Amount":1},{"Currency":"btc","Amount":2}]`))
	assert.ErrorIs(t, err, ErrDuplicateFeeCurrency, "UnmarshalJSON should reject a duplicate currency")
	err = f.UnmarshalJSON([]byte(`[{"Amount":1}]`))
	assert.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "UnmarshalJSON should reject an empty currency")
	assert.Equal(t, exp, f, "UnmarshalJSON should leave the fees alone on error")
}

// TestFeesJSONRoundTrip checks that fees that were not reported, no fees and a zero fee stay distinct through JSON
func TestFeesJSONRoundTrip(t *testing.T) {
	t.Parallel()
	type container struct {
		Fees Fees
	}
	for _, tc := range []struct {
		name string
		fees Fees
		json string
	}{
		{name: "not reported", fees: Fees{}, json: `{"Fees":null}`},
		{name: "no fees", fees: newTestFees(t), json: `{"Fees":[]}`},
		{name: "zero fee", fees: newTestFees(t, FeeAmount{Currency: currency.BTC}), json: `{"Fees":[{"Currency":"BTC","Amount":0}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b, err := json.Marshal(container{Fees: tc.fees})
			require.NoError(t, err, "Marshal must not error")
			assert.JSONEq(t, tc.json, string(b), "Marshal should encode the fees")
			var decoded container
			require.NoError(t, json.Unmarshal(b, &decoded), "Unmarshal must not error")
			assert.Equal(t, tc.fees, decoded.Fees, "Unmarshal should restore the fees")
		})
	}
	var decoded container
	require.NoError(t, json.Unmarshal([]byte(`{}`), &decoded), "Unmarshal must not error")
	assert.False(t, decoded.Fees.IsReported(), "Unmarshal should leave omitted fees unreported")
}

func TestFeesMarshalBSONValue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		fees   Fees
		typ    byte
		stored []byte
	}{
		{name: "not reported", fees: Fees{}, typ: bsonwire.TypeNull},
		{name: "no fees", fees: newTestFees(t), typ: bsonwire.TypeEmbeddedDocument, stored: bsonwire.MarshalDocument()},
		{
			name:   "one currency",
			fees:   newTestFees(t, FeeAmount{Currency: currency.USDT, Amount: 0.15}),
			typ:    bsonwire.TypeEmbeddedDocument,
			stored: bsonwire.MarshalDocument(bsonwire.Field{Key: "USDT", Value: "0.15"}),
		},
		{
			name: "several currencies",
			fees: newTestFees(t, FeeAmount{Currency: currency.NewCode("usdt"), Amount: -0.2}, FeeAmount{Currency: currency.BTC, Amount: 0.01}, FeeAmount{Currency: currency.ETH}),
			typ:  bsonwire.TypeEmbeddedDocument,
			stored: bsonwire.MarshalDocument(
				bsonwire.Field{Key: "BTC", Value: "0.01"},
				bsonwire.Field{Key: "ETH", Value: "0"},
				bsonwire.Field{Key: "USDT", Value: "-0.2"},
			),
		},
		{
			name:   "amounts needing every digit",
			fees:   newTestFees(t, FeeAmount{Currency: currency.BTC, Amount: 1e-12}, FeeAmount{Currency: currency.USDT, Amount: 0.30000000000000004}),
			typ:    bsonwire.TypeEmbeddedDocument,
			stored: bsonwire.MarshalDocument(bsonwire.Field{Key: "BTC", Value: "0.000000000001"}, bsonwire.Field{Key: "USDT", Value: "0.30000000000000004"}),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			typ, data, err := tc.fees.MarshalBSONValue()
			require.NoError(t, err, "MarshalBSONValue must not error")
			assert.Equal(t, tc.typ, typ, "MarshalBSONValue should store the fees as the expected BSON type")
			assert.Equal(t, tc.stored, data, "MarshalBSONValue should store each currency's amount")
			f := newTestFees(t, FeeAmount{Currency: currency.LTC, Amount: 9})
			require.NoError(t, f.UnmarshalBSONValue(typ, data), "UnmarshalBSONValue must not error")
			assert.Equal(t, tc.fees, f, "UnmarshalBSONValue should read back the stored fees in place of those held")
		})
	}

	t.Run("currency holding a NUL byte", func(t *testing.T) {
		t.Parallel()
		_, _, err := newTestFees(t, FeeAmount{Currency: currency.NewCode("BT\x00C"), Amount: 1}).MarshalBSONValue()
		assert.ErrorIs(t, err, ErrInvalidFees, "MarshalBSONValue should reject a currency that cannot be a BSON document key")
	})
}

func TestFeesUnmarshalBSONValue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		typ  byte
		data []byte
		exp  Fees
		err  error
	}{
		{name: "null", typ: bsonwire.TypeNull, exp: Fees{}},
		{name: "empty document", typ: bsonwire.TypeEmbeddedDocument, data: bsonwire.MarshalDocument(), exp: Fees{reported: true}},
		{
			name: "lower-case currencies out of order",
			typ:  bsonwire.TypeEmbeddedDocument,
			data: bsonwire.MarshalDocument(bsonwire.Field{Key: "usdt", Value: "-0.2"}, bsonwire.Field{Key: "btc", Value: "0.01"}),
			exp:  Fees{reported: true, amounts: []FeeAmount{{Currency: currency.BTC, Amount: 0.01}, {Currency: currency.USDT, Amount: -0.2}}},
		},
		{name: "string", typ: bsonwire.TypeString, data: bsonwire.MarshalString("BTC"), err: ErrInvalidFees},
		{name: "integer", typ: bsonwire.TypeInt32, data: []byte{1, 0, 0, 0}, err: ErrInvalidFees},
		{name: "array", typ: bsonwire.TypeArray, data: bsonwire.MarshalDocument(bsonwire.Field{Key: "0", Value: "1"}), err: ErrInvalidFees},
		{name: "null followed by bytes", typ: bsonwire.TypeNull, data: []byte{0}, err: ErrInvalidFees},
		{name: "truncated document", typ: bsonwire.TypeEmbeddedDocument, data: []byte{5, 0}, err: ErrInvalidFees},
		{
			name: "non-string amount",
			typ:  bsonwire.TypeEmbeddedDocument,
			data: []byte{0x0E, 0x00, 0x00, 0x00, bsonwire.TypeInt32, 'B', 'T', 'C', 0x00, 0x01, 0x00, 0x00, 0x00, 0x00},
			err:  ErrInvalidFees,
		},
		{name: "amount not a number", typ: bsonwire.TypeEmbeddedDocument, data: bsonwire.MarshalDocument(bsonwire.Field{Key: "BTC", Value: "one"}), err: ErrInvalidFeeAmount},
		{name: "empty amount", typ: bsonwire.TypeEmbeddedDocument, data: bsonwire.MarshalDocument(bsonwire.Field{Key: "BTC"}), err: ErrInvalidFeeAmount},
		{name: "amount out of range", typ: bsonwire.TypeEmbeddedDocument, data: bsonwire.MarshalDocument(bsonwire.Field{Key: "BTC", Value: "1e400"}), err: ErrInvalidFeeAmount},
		{name: "NaN amount", typ: bsonwire.TypeEmbeddedDocument, data: bsonwire.MarshalDocument(bsonwire.Field{Key: "BTC", Value: "NaN"}), err: ErrInvalidFeeAmount},
		{name: "infinite amount", typ: bsonwire.TypeEmbeddedDocument, data: bsonwire.MarshalDocument(bsonwire.Field{Key: "BTC", Value: "-Inf"}), err: ErrInvalidFeeAmount},
		{name: "empty currency", typ: bsonwire.TypeEmbeddedDocument, data: bsonwire.MarshalDocument(bsonwire.Field{Value: "1"}), err: currency.ErrCurrencyCodeEmpty},
		{
			name: "duplicate currency in another case",
			typ:  bsonwire.TypeEmbeddedDocument,
			data: bsonwire.MarshalDocument(bsonwire.Field{Key: "BTC", Value: "1"}, bsonwire.Field{Key: "btc", Value: "2"}),
			err:  ErrDuplicateFeeCurrency,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			held := newTestFees(t, FeeAmount{Currency: currency.LTC, Amount: 9})
			f := held
			err := f.UnmarshalBSONValue(tc.typ, tc.data)
			if tc.err != nil {
				require.ErrorIs(t, err, tc.err, "UnmarshalBSONValue must reject the stored value")
				assert.Equal(t, held, f, "UnmarshalBSONValue should leave the fees alone on error")
				return
			}
			require.NoError(t, err, "UnmarshalBSONValue must not error")
			assert.Equal(t, tc.exp, f, "UnmarshalBSONValue should replace the fees with the decoded ones")
		})
	}
}

func TestFeesIsZero(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		fees Fees
		exp  bool
	}{
		{name: "not reported", fees: Fees{}, exp: true},
		{name: "no fees", fees: newTestFees(t)},
		{name: "one currency", fees: newTestFees(t, FeeAmount{Currency: currency.USDT, Amount: 0.15})},
		{name: "several currencies", fees: newTestFees(t, FeeAmount{Currency: currency.BTC, Amount: 0.01}, FeeAmount{Currency: currency.USDT, Amount: -0.2})},
		{name: "zero amount", fees: newTestFees(t, FeeAmount{Currency: currency.BTC})},
		{name: "several zero amounts", fees: newTestFees(t, FeeAmount{Currency: currency.BTC}, FeeAmount{Currency: currency.USDT})},
		{name: "rebate", fees: newTestFees(t, FeeAmount{Currency: currency.USDT, Amount: -0.2})},
		{name: "amounts summing to zero", fees: newTestFees(t, FeeAmount{Currency: currency.BTC, Amount: 0.2}, FeeAmount{Currency: currency.USDT, Amount: -0.2})},
		{name: "three currencies", fees: newTestFees(t, FeeAmount{Currency: currency.BTC, Amount: 0.01}, FeeAmount{Currency: currency.ETH, Amount: 0.5}, FeeAmount{Currency: currency.USDT, Amount: -0.2})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, tc.fees.IsZero(), "IsZero should report only fees that were not reported as zero")
		})
	}
}

func TestFeesEqual(t *testing.T) {
	t.Parallel()
	btc := newTestFees(t, FeeAmount{Currency: currency.BTC, Amount: 1})
	assert.True(t, Fees{}.equal(Fees{}), "equal should be true for fees that were not reported")
	assert.True(t, newTestFees(t).equal(newTestFees(t)), "equal should be true for snapshots without amounts")
	assert.True(t, btc.equal(newTestFees(t, FeeAmount{Currency: currency.NewCode("btc"), Amount: 1})), "equal should be true for the same amounts")
	assert.False(t, Fees{}.equal(newTestFees(t)), "equal should tell fees that were not reported from no fees")
	assert.False(t, btc.equal(newTestFees(t, FeeAmount{Currency: currency.BTC, Amount: 2})), "equal should compare amounts")
	assert.False(t, btc.equal(newTestFees(t, FeeAmount{Currency: currency.USDT, Amount: 1})), "equal should compare currencies")
	assert.False(t, btc.equal(newTestFees(t, FeeAmount{Currency: currency.BTC, Amount: 1}, FeeAmount{Currency: currency.USDT, Amount: 1})), "equal should compare every currency")
	for name, fees := range map[string]Fees{"fee asset": btc, "fee asset without amounts": newTestFees(t)} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.True(t, fees.WithFeeAsset(currency.BTC).equal(fees.WithFeeAsset(currency.NewCode("btc"))), "equal should be true for the same fee asset")
			assert.True(t, fees.WithFeeAsset(currency.BTC).equal(fees), "equal should be true when only the other fees name no fee asset")
			assert.False(t, fees.equal(fees.WithFeeAsset(currency.BTC)), "equal should be false when only the other fees name a fee asset")
			assert.False(t, fees.WithFeeAsset(currency.BTC).equal(fees.WithFeeAsset(currency.USDT)), "equal should compare fee assets")
		})
	}
	for i, c := range []currency.Code{currency.BTC, currency.MNT, currency.USDT} {
		t.Run("another amount in "+c.String(), func(t *testing.T) {
			t.Parallel()
			amounts := []FeeAmount{{Currency: currency.BTC, Amount: 1}, {Currency: currency.MNT, Amount: 1}, {Currency: currency.USDT, Amount: 1}}
			fees := newTestFees(t, amounts...).WithFeeAsset(currency.BTC)
			for _, amount := range []float64{-1, 1.000000001} {
				amounts[i].Amount = amount
				other := newTestFees(t, amounts...)
				assert.Falsef(t, fees.equal(other), "equal should tell 1 from %v when only the other fees name no fee asset", amount)
				assert.Falsef(t, fees.equal(other.WithFeeAsset(currency.BTC)), "equal should tell 1 from %v for the same fee asset", amount)
			}
		})
	}
}

func TestFeesWithFeeAsset(t *testing.T) {
	t.Parallel()
	amounts := []FeeAmount{{Currency: currency.MNT, Amount: 0.5}, {Currency: currency.USDT, Amount: 0.3}}
	fees := newTestFees(t, amounts...)
	withAsset := fees.WithFeeAsset(currency.NewCode("usdt"))
	assert.True(t, withAsset.IsReported(), "WithFeeAsset should keep the fees reported")
	assert.Equal(t, amounts, withAsset.Amounts(), "WithFeeAsset should keep every amount")
	assert.Equal(t, fees.WithFeeAsset(currency.USDT), withAsset, "WithFeeAsset should name its currency in upper case")
	fee, feeAsset := withAsset.scalar()
	assert.Equal(t, 0.3, fee, "WithFeeAsset should make the amount in its currency the single fee")
	assert.Equal(t, currency.USDT, feeAsset, "WithFeeAsset should make its currency the single fee's currency")
	fee, feeAsset = fees.scalar()
	assert.Zero(t, fee, "WithFeeAsset should not change the fees it copies")
	assert.Equal(t, currency.EMPTYCODE, feeAsset, "WithFeeAsset should not change the fees it copies")
	b, err := json.Marshal(withAsset)
	require.NoError(t, err, "Marshal must not error")
	var decoded Fees
	require.NoError(t, json.Unmarshal(b, &decoded), "Unmarshal must not error")
	assert.Equal(t, fees, decoded, "decoded fees should hold the amounts and name no fee asset")
}

func TestFeesScalar(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		fees     Fees
		fee      float64
		feeAsset currency.Code
	}{
		{name: "not reported", fees: Fees{}},
		{name: "no fees", fees: newTestFees(t)},
		{name: "one currency", fees: newTestFees(t, FeeAmount{Currency: currency.USDT, Amount: -0.2}), fee: -0.2, feeAsset: currency.USDT},
		{name: "several currencies", fees: newTestFees(t, FeeAmount{Currency: currency.BTC, Amount: 0.001}, FeeAmount{Currency: currency.USDT, Amount: 0.2})},
		{name: "fee asset among several currencies", fees: newTestFees(t, FeeAmount{Currency: currency.MNT, Amount: 0.5}, FeeAmount{Currency: currency.USDT, Amount: 0.3}).WithFeeAsset(currency.USDT), fee: 0.3, feeAsset: currency.USDT},
		{name: "fee asset as the only currency", fees: newTestFees(t, FeeAmount{Currency: currency.USDT, Amount: -0.2}).WithFeeAsset(currency.USDT), fee: -0.2, feeAsset: currency.USDT},
		{name: "no amount in the fee asset", fees: newTestFees(t, FeeAmount{Currency: currency.MNT, Amount: 0.5}).WithFeeAsset(currency.USDT)},
		{name: "no fees with a fee asset", fees: newTestFees(t).WithFeeAsset(currency.USDT)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fee, feeAsset := tc.fees.scalar()
			assert.Equal(t, tc.fee, fee, "scalar should return the single fee's amount, or zero")
			assert.Equal(t, tc.feeAsset, feeAsset, "scalar should return the single fee's currency, or an empty one")
		})
	}
}

// setFeesCase is fees SetFees is given and the single fee they leave in Fee and FeeAsset, which start as 1 ETH
type setFeesCase struct {
	name     string
	fees     Fees
	fee      float64
	feeAsset currency.Code
}

// withOwnAmounts returns f holding a copy of its amounts, to compare with fees whose amounts could change
func withOwnAmounts(f Fees) Fees {
	f.amounts = slices.Clone(f.amounts)
	return f
}

// setFeesCases are the compatibility policy for Fee and FeeAsset: reported fees in one currency keep them as before and
// fees naming a fee asset set them to its amount, while no fees, fees in several currencies naming none, or fees with no
// amount in their fee asset leave no single amount standing for part of the fees
func setFeesCases(t *testing.T) []setFeesCase {
	t.Helper()
	return []setFeesCase{
		{name: "not reported", fees: Fees{}, fee: 1, feeAsset: currency.ETH},
		{name: "not reported with a fee asset", fees: Fees{}.WithFeeAsset(currency.USDT), fee: 1, feeAsset: currency.ETH},
		{name: "no fees", fees: newTestFees(t)},
		{name: "one currency", fees: newTestFees(t, FeeAmount{Currency: currency.USDT, Amount: -0.2}), fee: -0.2, feeAsset: currency.USDT},
		{name: "several currencies", fees: newTestFees(t, FeeAmount{Currency: currency.BTC, Amount: 0.001}, FeeAmount{Currency: currency.USDT, Amount: 0.2})},
		{name: "fee asset among several currencies", fees: newTestFees(t, FeeAmount{Currency: currency.MNT, Amount: 0.5}, FeeAmount{Currency: currency.USDT, Amount: 0.3}).WithFeeAsset(currency.USDT), fee: 0.3, feeAsset: currency.USDT},
		{name: "no amount in the fee asset", fees: newTestFees(t, FeeAmount{Currency: currency.MNT, Amount: 0.5}).WithFeeAsset(currency.USDT)},
	}
}

func TestDetailSetFees(t *testing.T) {
	t.Parallel()
	for _, tc := range setFeesCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			exp := &Detail{Fees: withOwnAmounts(tc.fees), Fee: tc.fee, FeeAsset: tc.feeAsset}
			d := &Detail{Fee: 1, FeeAsset: currency.ETH}
			d.SetFees(tc.fees)
			assert.Equal(t, exp, d, "Detail.SetFees should set the fees and their single fee")
		})
	}
	t.Run("not reported after earlier fees", func(t *testing.T) {
		t.Parallel()
		d := &Detail{Fees: newTestFees(t, FeeAmount{Currency: currency.ETH, Amount: 1}), Fee: 1, FeeAsset: currency.ETH}
		d.SetFees(Fees{})
		assert.Equal(t, &Detail{Fee: 1, FeeAsset: currency.ETH}, d, "Detail.SetFees should replace earlier fees with fees not reported")
	})
}

func TestSubmitResponseSetFees(t *testing.T) {
	t.Parallel()
	for _, tc := range setFeesCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			exp := &SubmitResponse{Fees: withOwnAmounts(tc.fees), Fee: tc.fee, FeeAsset: tc.feeAsset}
			s := &SubmitResponse{Fee: 1, FeeAsset: currency.ETH}
			s.SetFees(tc.fees)
			assert.Equal(t, exp, s, "SubmitResponse.SetFees should set the fees and their single fee")
		})
	}
	t.Run("not reported after earlier fees", func(t *testing.T) {
		t.Parallel()
		s := &SubmitResponse{Fees: newTestFees(t, FeeAmount{Currency: currency.ETH, Amount: 1}), Fee: 1, FeeAsset: currency.ETH}
		s.SetFees(Fees{})
		assert.Equal(t, &SubmitResponse{Fee: 1, FeeAsset: currency.ETH}, s, "SubmitResponse.SetFees should replace earlier fees with fees not reported")
	})
}

func TestTradeHistorySetFees(t *testing.T) {
	t.Parallel()
	for _, tc := range setFeesCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			exp := &TradeHistory{Fees: withOwnAmounts(tc.fees), Fee: tc.fee, FeeAsset: tc.feeAsset.String()}
			fill := &TradeHistory{Fee: 1, FeeAsset: currency.ETH.String()}
			fill.SetFees(tc.fees)
			assert.Equal(t, exp, fill, "TradeHistory.SetFees should set the fees and their single fee")
		})
	}
	t.Run("not reported after earlier fees", func(t *testing.T) {
		t.Parallel()
		fill := &TradeHistory{Fees: newTestFees(t, FeeAmount{Currency: currency.ETH, Amount: 1}), Fee: 1, FeeAsset: currency.ETH.String()}
		fill.SetFees(Fees{})
		assert.Equal(t, &TradeHistory{Fee: 1, FeeAsset: currency.ETH.String()}, fill, "TradeHistory.SetFees should replace earlier fees with fees not reported")
	})
}

func TestDetailMergeFees(t *testing.T) {
	t.Parallel()
	btc := newTestFees(t, FeeAmount{Currency: currency.BTC, Amount: 0.001})
	btcUSDT := newTestFees(t, FeeAmount{Currency: currency.BTC, Amount: 0.001}, FeeAmount{Currency: currency.USDT, Amount: 0.2})
	usdtFeeAsset := btcUSDT.WithFeeAsset(currency.USDT)
	usdcRebate := newTestFees(t, FeeAmount{Currency: currency.BTC, Amount: 0.001}, FeeAmount{Currency: currency.MNT, Amount: 0.15}, FeeAmount{Currency: currency.USDC, Amount: -0.02})
	smallBTC := newTestFees(t, FeeAmount{Currency: currency.BTC, Amount: 4e-9})
	for _, tc := range []struct {
		name    string
		stored  Detail
		update  Detail
		exp     Detail
		changed bool
	}{
		{name: "fee asset sets the single fee", stored: detailWithFees(btcUSDT), update: detailWithFees(usdtFeeAsset), exp: Detail{Fees: usdtFeeAsset, Fee: 0.2, FeeAsset: currency.USDT}, changed: true},
		{name: "repeated snapshot with a fee asset", stored: detailWithFees(usdtFeeAsset), update: detailWithFees(usdtFeeAsset), exp: Detail{Fees: usdtFeeAsset, Fee: 0.2, FeeAsset: currency.USDT}},
		{name: "snapshot without a fee asset clears the single fee", stored: detailWithFees(usdtFeeAsset), update: detailWithFees(btcUSDT), exp: Detail{Fees: btcUSDT}, changed: true},
		{name: "decoded snapshot with a fee in its settlement currency, in lower case, over fees with another fee asset", stored: detailWithFees(btcUSDT.WithFeeAsset(currency.BTC)), update: Detail{Fees: btcUSDT, Fee: 0.2, FeeAsset: currency.USDT, SettlementCurrency: currency.USDT.Lower()}, exp: Detail{Fees: btcUSDT, Fee: 0.2, FeeAsset: currency.USDT}, changed: true},
		{name: "decoded snapshot of three fees with a rebate in its settlement currency and its fee asset in lower case", stored: detailWithFees(btc), update: Detail{Fees: usdcRebate, Fee: -0.02, FeeAsset: currency.USDC.Lower(), SettlementCurrency: currency.USDC}, exp: Detail{Fees: usdcRebate, Fee: -0.02, FeeAsset: currency.USDC}, changed: true},
		{name: "decoded snapshot without a fee in its settlement currency", update: Detail{Fees: btc, SettlementCurrency: currency.USDT}, exp: Detail{Fees: btc}, changed: true},
		{name: "repeated snapshot, decoded", stored: detailWithFees(usdtFeeAsset), update: Detail{Fees: btcUSDT, Fee: 0.2, FeeAsset: currency.USDT, SettlementCurrency: currency.USDT}, exp: detailWithFees(usdtFeeAsset)},
		{name: "snapshot with the fee asset that stored fees have lost", stored: Detail{Fees: btcUSDT, Fee: 0.2, FeeAsset: currency.USDT}, update: detailWithFees(usdtFeeAsset), exp: detailWithFees(usdtFeeAsset), changed: true},
		{name: "snapshot without a fee in its settlement currency, only FeeAsset set separately", update: Detail{Fees: btc, FeeAsset: currency.BTC, SettlementCurrency: currency.USDT}, exp: detailWithFees(btc), changed: true},
		{name: "snapshot without a fee in its settlement currency, only Fee set separately", update: Detail{Fees: smallBTC, Fee: 4e-9, SettlementCurrency: currency.USDT}, exp: detailWithFees(smallBTC), changed: true},
		{name: "snapshot's own fee asset, not its settlement currency", update: Detail{Fees: btcUSDT.WithFeeAsset(currency.BTC), Fee: 0.2, FeeAsset: currency.USDT, SettlementCurrency: currency.USDT}, exp: detailWithFees(btcUSDT.WithFeeAsset(currency.BTC)), changed: true},
		{name: "snapshot of one fee alone, over an order with a settlement currency", stored: Detail{SettlementCurrency: currency.USDT}, update: Detail{Fees: btc}, exp: Detail{Fees: btc, Fee: 0.001, FeeAsset: currency.BTC, SettlementCurrency: currency.USDT}, changed: true},
		{name: "snapshot replaces a single fee", stored: Detail{Fee: 0.5, FeeAsset: currency.ETH}, update: detailWithFees(btc), exp: detailWithFees(btc), changed: true},
		{name: "second currency clears the single fee", stored: detailWithFees(btc), update: detailWithFees(btcUSDT), exp: Detail{Fees: btcUSDT}, changed: true},
		{name: "repeated snapshot", stored: detailWithFees(btcUSDT), update: detailWithFees(btcUSDT), exp: Detail{Fees: btcUSDT}},
		{name: "empty snapshot clears the fees", stored: detailWithFees(btcUSDT), update: detailWithFees(newTestFees(t)), exp: Detail{Fees: newTestFees(t)}, changed: true},
		{name: "omitted fees keep reported fees", stored: detailWithFees(btcUSDT), update: Detail{}, exp: Detail{Fees: btcUSDT}},
		{name: "single fee cannot change reported fees", stored: detailWithFees(btcUSDT), update: Detail{Fee: 0.3, FeeAsset: currency.USDT}, exp: Detail{Fees: btcUSDT}},
		{name: "snapshot corrects a single fee set apart", stored: Detail{Fees: btc, Fee: 9, FeeAsset: currency.BTC}, update: detailWithFees(btc), exp: detailWithFees(btc), changed: true},
		{name: "snapshot corrects a single fee's asset set apart", stored: Detail{Fees: btc, Fee: 0.001, FeeAsset: currency.ETH}, update: detailWithFees(btc), exp: detailWithFees(btc), changed: true},
		{name: "snapshot sets a single fee left unset", stored: Detail{Fees: btc}, update: detailWithFees(btc), exp: detailWithFees(btc), changed: true},
		{name: "positive single fee replaces a single fee", stored: Detail{Fee: 0.1}, update: Detail{Fee: 0.2}, exp: Detail{Fee: 0.2}, changed: true},
		{name: "zero single fee keeps a single fee", stored: Detail{Fee: 0.1}, update: Detail{}, exp: Detail{Fee: 0.1}},
		{name: "negative single fee keeps a single fee", stored: Detail{Fee: 0.1}, update: Detail{Fee: -0.05}, exp: Detail{Fee: 0.1}},
		{name: "same single fee", stored: Detail{Fee: 0.1}, update: Detail{Fee: 0.1}, exp: Detail{Fee: 0.1}},
		{name: "fee asset replaces a single fee asset", stored: Detail{Fee: 0.1, FeeAsset: currency.BTC}, update: Detail{FeeAsset: currency.USDT}, exp: Detail{Fee: 0.1, FeeAsset: currency.USDT}, changed: true},
		{name: "single fee and asset replace both", stored: Detail{Fee: 0.1, FeeAsset: currency.BTC}, update: Detail{Fee: 0.2, FeeAsset: currency.USDT}, exp: Detail{Fee: 0.2, FeeAsset: currency.USDT}, changed: true},
		{name: "same fee asset", stored: Detail{Fee: 0.1, FeeAsset: currency.USDT}, update: Detail{FeeAsset: currency.USDT}, exp: Detail{Fee: 0.1, FeeAsset: currency.USDT}},
		{name: "empty fee asset keeps a single fee asset", stored: Detail{FeeAsset: currency.USDT}, update: Detail{Fee: 0.2}, exp: Detail{Fee: 0.2, FeeAsset: currency.USDT}, changed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			changed := tc.stored.mergeFees(&tc.update)
			assert.Equal(t, tc.changed, changed, "mergeFees should report whether the order changed")
			assert.Equal(t, tc.exp, tc.stored, "mergeFees should merge the fees")
		})
	}
	for _, single := range []FeeAmount{{}, {Amount: 0.2}, {Currency: currency.USDT}, {Currency: currency.USDT, Amount: -0.2}, {Currency: currency.BTC, Amount: 0.2}} {
		t.Run(fmt.Sprintf("snapshot of two fees, its single fee set apart to %v %s", single.Amount, single.Currency), func(t *testing.T) {
			t.Parallel()
			stored := detailWithFees(btc)
			assert.True(t, stored.mergeFees(&Detail{Fees: btcUSDT, Fee: single.Amount, FeeAsset: single.Currency, SettlementCurrency: currency.USDT}), "mergeFees should report that the order changed")
			assert.Equal(t, detailWithFees(btcUSDT), stored, "mergeFees should take no single fee unless the amount in the settlement currency accounts for it")
		})
	}
}

func TestTradeHistoryMergeFees(t *testing.T) {
	t.Parallel()
	usdt := newTestFees(t, FeeAmount{Currency: currency.USDT, Amount: 0.1})
	usdtGT := newTestFees(t, FeeAmount{Currency: currency.NewCode("GT"), Amount: 0.01}, FeeAmount{Currency: currency.USDT, Amount: 0.1})
	usdtMoreGT := newTestFees(t, FeeAmount{Currency: currency.NewCode("GT"), Amount: 0.02}, FeeAmount{Currency: currency.USDT, Amount: 0.1})
	usdtFeeAsset := usdtGT.WithFeeAsset(currency.USDT)
	for _, tc := range []struct {
		name    string
		stored  TradeHistory
		update  TradeHistory
		exp     TradeHistory
		changed bool
	}{
		{name: "fee asset sets the single fee", stored: fillWithFees(usdtGT), update: fillWithFees(usdtFeeAsset), exp: TradeHistory{Fees: usdtFeeAsset, Fee: 0.1, FeeAsset: "USDT"}, changed: true},
		{name: "repeated snapshot with a fee asset", stored: fillWithFees(usdtFeeAsset), update: fillWithFees(usdtFeeAsset), exp: TradeHistory{Fees: usdtFeeAsset, Fee: 0.1, FeeAsset: "USDT"}},
		{name: "snapshot replaces a single fee", stored: TradeHistory{Fee: 0.5, FeeAsset: "ETH"}, update: fillWithFees(usdt), exp: fillWithFees(usdt), changed: true},
		{name: "second currency clears the single fee", stored: fillWithFees(usdt), update: fillWithFees(usdtGT), exp: TradeHistory{Fees: usdtGT}, changed: true},
		{name: "new amount of one of two currencies", stored: fillWithFees(usdtGT), update: fillWithFees(usdtMoreGT), exp: TradeHistory{Fees: usdtMoreGT}, changed: true},
		{name: "repeated snapshot", stored: fillWithFees(usdtGT), update: fillWithFees(usdtGT), exp: TradeHistory{Fees: usdtGT}},
		{name: "omitted fees keep reported fees", stored: fillWithFees(usdt), update: TradeHistory{}, exp: fillWithFees(usdt)},
		{name: "single fee cannot change reported fees", stored: fillWithFees(usdt), update: TradeHistory{Fee: 0.3}, exp: fillWithFees(usdt)},
		{name: "snapshot corrects a single fee set apart", stored: TradeHistory{Fees: usdt, Fee: 9, FeeAsset: "USDT"}, update: fillWithFees(usdt), exp: fillWithFees(usdt), changed: true},
		{name: "snapshot corrects a single fee's asset set apart", stored: TradeHistory{Fees: usdt, Fee: 0.1, FeeAsset: "ETH"}, update: fillWithFees(usdt), exp: fillWithFees(usdt), changed: true},
		{name: "snapshot sets a single fee left unset", stored: TradeHistory{Fees: usdt}, update: fillWithFees(usdt), exp: fillWithFees(usdt), changed: true},
		{name: "single fee replaces a single fee", stored: TradeHistory{Fee: 0.1}, update: TradeHistory{Fee: 0.2}, exp: TradeHistory{Fee: 0.2}, changed: true},
		{name: "zero single fee replaces a single fee", stored: TradeHistory{Fee: 0.1}, update: TradeHistory{}, exp: TradeHistory{}, changed: true},
		{name: "same single fee", stored: TradeHistory{Fee: 0.1}, update: TradeHistory{Fee: 0.1}, exp: TradeHistory{Fee: 0.1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			changed := tc.stored.mergeFees(&tc.update)
			assert.Equal(t, tc.changed, changed, "mergeFees should report whether the fill changed")
			assert.Equal(t, tc.exp, tc.stored, "mergeFees should merge the fees")
		})
	}
}

// TestFeesIsolation checks that fees stored in or returned from an order cannot be changed through any other copy
func TestFeesIsolation(t *testing.T) {
	t.Parallel()
	amounts := []FeeAmount{{Currency: currency.BTC, Amount: 0.001}, {Currency: currency.USDT, Amount: 0.2}}
	exp := []FeeAmount{{Currency: currency.BTC, Amount: 0.001}, {Currency: currency.USDT, Amount: 0.2}}
	fees := newTestFees(t, amounts...)
	update := &Detail{OrderID: "1", Trades: []TradeHistory{{TID: "1"}}}
	update.SetFees(fees)
	update.Trades[0].SetFees(fees)
	stored := &Detail{OrderID: "1"}
	require.NoError(t, stored.UpdateOrderFromDetail(update), "UpdateOrderFromDetail must not error")
	require.Len(t, stored.Trades, 1, "UpdateOrderFromDetail must store the fill")

	other := newTestFees(t, FeeAmount{Currency: currency.ETH, Amount: 1})
	amounts[0].Amount = 1
	returned := stored.Fees.Amounts()
	require.Len(t, returned, 2, "Amounts must return both amounts")
	returned[1].Amount = 1
	update.SetFees(other)
	update.Trades[0].SetFees(other)
	c := stored.Copy()
	c.SetFees(other)
	c.Trades[0].SetFees(other)
	p := stored.CopyToPointer()
	p.SetFees(other)
	p.Trades[0].SetFees(other)

	assert.Equal(t, exp, stored.Fees.Amounts(), "the stored order's fees should not change through another copy")
	assert.Equal(t, exp, stored.Trades[0].Fees.Amounts(), "the stored fill's fees should not change through another copy")
}
