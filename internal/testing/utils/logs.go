package path

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/log"
)

// CaptureLogs collects the messages containing text that GoCryptoTrader logs until the test ends, and returns a function
// giving those logged since it was last called, each after its level's header and its sublogger's name. The log config
// and hook are process-wide, so neither the test nor its parents may run in parallel, and logging is off once it ends.
func CaptureLogs(tb testing.TB, text string) (logged func() []string) {
	tb.Helper()
	var mu sync.Mutex
	var messages []string
	require.NoError(tb, log.SetGlobalLogConfig(log.GenDefaultSettings()), "SetGlobalLogConfig must not error")
	require.NoError(tb, log.SetupGlobalLogger(tb.Name(), false), "SetupGlobalLogger must not error")
	log.SetCustomLogHook(func(header, subLogger string, a ...any) bool {
		if message := fmt.Sprint(a...); strings.Contains(message, text) {
			mu.Lock()
			messages = append(messages, header+" "+subLogger+" "+message)
			mu.Unlock()
		}
		return true
	})
	tb.Cleanup(func() {
		log.SetCustomLogHook(nil)
		assert.NoError(tb, log.SetGlobalLogConfig(&log.Config{}), "SetGlobalLogConfig should not error")
	})
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		since := messages
		messages = nil
		return since
	}
}
