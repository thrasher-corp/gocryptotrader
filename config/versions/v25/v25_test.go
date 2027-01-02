package v25_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	migration "github.com/thrasher-corp/gocryptotrader/config/versions/v25"
	"github.com/thrasher-corp/gocryptotrader/internal/testing/configversion"
)

// exchange returns an exchange's config with ticker subscriptions at both intervals and, at the given one, candle
// subscriptions by either name for spot, options, all assets or none named, enabled or not, with other fields or none
func exchange(name, interval string) string {
	var subs strings.Builder
	subs.WriteString(`{"enabled":true,"channel":"ticker","asset":"spot","interval":"7h"},{"enabled":true,"channel":"ticker","asset":"spot","interval":"12h"}`)
	for _, channel := range []string{"candles", "kline"} {
		for _, asset := range []string{``, `"asset":"spot",`, `"asset":"Spot",`, `"asset":"SPOT",`, `"asset":"all",`, `"asset":"options",`} {
			for _, fields := range []string{``, `"enabled":null,`, `"enabled":false,`, `"enabled":true,`, `"enabled":true,"pairs":"BTCUSDT","params":{"custom":1},"custom":1,`} {
				subs.WriteString(`,{` + fields + asset + `"channel":"` + channel + `","interval":` + interval + `}`)
			}
		}
	}
	return `{"name":"` + name + `","features":{"subscriptions":[` + subs.String() + `]}}`
}

func TestExchanges(t *testing.T) {
	t.Parallel()
	assert.Equal(t, []string{"Bybit"}, new(migration.Version).Exchanges(), "Exchanges should only list Bybit")
}

func TestUpgradeExchange(t *testing.T) {
	t.Parallel()
	for from, to := range map[string]string{`"7h"`: `"12h"`, `"420m"`: `"12h"`, `"7Hours"`: `"12h"`, `25200000000000`: `"12h"`, `"7h30m"`: `"7h30m"`, `"12h"`: `"12h"`, `"1h"`: `"1h"`} {
		t.Run(from, func(t *testing.T) {
			t.Parallel()
			got, err := new(migration.Version).UpgradeExchange(t.Context(), []byte(exchange("Bybit", from)))
			require.NoError(t, err, "UpgradeExchange must not error")
			assert.JSONEq(t, exchange("Bybit", to), string(got), "UpgradeExchange should change only seven hours, to twelve")
		})
	}
}

func TestDowngradeExchange(t *testing.T) {
	t.Parallel()
	for from, to := range map[string]string{`"12h"`: `"7h"`, `"720m"`: `"7h"`, `"12HOURS"`: `"7h"`, `43200000000000`: `"7h"`, `"12h30m"`: `"12h30m"`, `"7h"`: `"7h"`, `"1h"`: `"1h"`} {
		t.Run(from, func(t *testing.T) {
			t.Parallel()
			got, err := new(migration.Version).DowngradeExchange(t.Context(), []byte(exchange("Bybit", from)))
			require.NoError(t, err, "DowngradeExchange must not error")
			assert.JSONEq(t, exchange("Bybit", to), string(got), "DowngradeExchange should change only twelve hours, to seven")
		})
	}
}

func TestRegisteredMigration(t *testing.T) {
	t.Parallel()
	config := func(interval string) string {
		return `{"exchanges":[` + exchange("Gate", `"7h"`) + `,` + exchange("BYBIT", interval) + `,` + exchange("Okx", `"12h"`) + `]}`
	}
	configversion.Migrate(t, new(migration.Version), config(`"7h"`), config(`"12h"`), config(`"7h"`))
}
