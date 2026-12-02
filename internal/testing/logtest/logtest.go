// Package logtest captures the process-wide logger's lines for tests
package logtest

import (
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/log"
)

// Line is a line captured from the process-wide logger
type Line struct {
	Header    string
	SubLogger string
	Message   string
}

// Capture sends the process-wide logger's lines to the returned function until the test ends, when logging is
// disabled again. The logger is process-wide, so a test calling Capture cannot run in parallel, and only one capture
// can be active at a time
func Capture(tb testing.TB) func() []Line {
	tb.Helper()
	var mu sync.Mutex
	var logged []Line
	require.NoError(tb, log.SetGlobalLogConfig(log.GenDefaultSettings()), "SetGlobalLogConfig must not error")
	require.NoError(tb, log.SetupGlobalLogger(tb.Name(), false), "SetupGlobalLogger must not error")
	log.SetCustomLogHook(func(header, subLogger string, a ...any) bool {
		mu.Lock()
		logged = append(logged, Line{Header: header, SubLogger: subLogger, Message: fmt.Sprint(a...)})
		mu.Unlock()
		return true
	})
	tb.Cleanup(func() {
		log.SetCustomLogHook(nil)
		assert.NoError(tb, log.SetGlobalLogConfig(&log.Config{}), "SetGlobalLogConfig should not error")
	})
	return func() []Line {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(logged)
	}
}
