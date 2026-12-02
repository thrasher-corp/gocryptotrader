package logtest

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/log"
)

// TestCapture is not parallel, as it captures the process-wide logger
func TestCapture(t *testing.T) {
	t.Cleanup(func() {
		log.SetCustomLogHook(nil)
		assert.NoError(t, log.SetGlobalLogConfig(&log.Config{}), "SetGlobalLogConfig should not error")
	})

	t.Run("captures each line", func(t *testing.T) {
		logged := Capture(t)
		log.Infof(log.Global, "first %d", 1)
		log.Warnln(log.Global, "second")
		assert.Equal(t, []Line{
			{Header: "[INFO]", SubLogger: "LOG", Message: "first 1"},
			{Header: "[WARN]", SubLogger: "LOG", Message: "second"},
		}, logged(), "Capture should return each line logged during the test")
	})

	t.Run("returns a copy of the lines", func(t *testing.T) {
		logged := Capture(t)
		log.Infoln(log.Global, "first")
		lines := logged()
		require.Len(t, lines, 1, "Capture must return the line logged")
		lines[0].Message = "changed"
		assert.Equal(t, "first", logged()[0].Message, "Capture should not share its lines with the caller")
	})

	// Each check below is registered before Capture's own cleanup, so it runs after it
	t.Run("removes its hook when the test ends", func(t *testing.T) {
		var logged func() []Line
		t.Cleanup(func() {
			require.NotNil(t, logged, "Capture must return its lines")
			require.NoError(t, log.SetGlobalLogConfig(log.GenDefaultSettings()), "SetGlobalLogConfig must not error")
			log.Infoln(log.Global, "after the test")
			assert.Empty(t, logged(), "Capture should stop capturing when the test ends")
		})
		logged = Capture(t)
	})

	t.Run("disables logging when the test ends", func(t *testing.T) {
		t.Cleanup(func() {
			var hooked bool
			log.SetCustomLogHook(func(string, string, ...any) bool {
				hooked = true
				return true
			})
			log.Infoln(log.Global, "after the test")
			assert.False(t, hooked, "Capture should leave logging disabled when the test ends")
		})
		Capture(t)
	})
}
