package v24_test

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/config/versions"
	migration "github.com/thrasher-corp/gocryptotrader/config/versions/v24"
	"github.com/thrasher-corp/gocryptotrader/internal/testing/configversion"
)

func TestDeploy(t *testing.T) {
	t.Parallel()
	v := new(migration.Version)
	const before = `{"exchanges":[{"name":"Gate"},{"name":"Kraken"}]}`
	const after = `{"exchanges":[{"name":"Gate","websocketMetricsLogging":false},{"name":"Kraken","websocketMetricsLogging":false}]}`
	configversion.Migrate(t, v, before, after, before)

	t.Run("preserve an explicit opt-in on upgrade", func(t *testing.T) {
		t.Parallel()
		n := configversion.Number(t, v)
		const enabled = `{"version":%d,"exchanges":[{"name":"Gate","websocketMetricsLogging":true}]}`
		input := fmt.Appendf(nil, enabled, n-1)
		upgraded, err := versions.Manager.Deploy(t.Context(), input, n)
		require.NoError(t, err, "Deploy must apply the registered migrations")
		assert.JSONEq(t, fmt.Sprintf(enabled, n), string(upgraded), "upgrade should preserve the enabled flag")
		downgraded, err := versions.Manager.Deploy(t.Context(), upgraded, n-1)
		require.NoError(t, err, "Deploy must downgrade below the metrics version")
		assert.JSONEq(t, fmt.Sprintf(`{"version":%d,"exchanges":[{"name":"Gate"}]}`, n-1), string(downgraded), "downgrade should remove the enabled flag")
	})
}
