package path

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/log"
)

func TestCaptureLogs(t *testing.T) {
	// Not parallel: the log config and hook are process-wide
	t.Run("collects the messages containing the text", func(t *testing.T) {
		logged := CaptureLogs(t, "captured")
		assert.Empty(t, logged(), "nothing should be collected before a message is logged")
		log.Warnf(log.ExchangeSys, "%s warning", "captured")
		log.Infoln(log.ExchangeSys, "another message")
		log.Infoln(log.ExchangeSys, "Captured in another case")
		log.Errorln(log.WebsocketMgr, errors.New("error captured midway"))
		first := logged()
		log.Debugf(log.WebsocketMgr, "captured detail")
		assert.Equal(t, []string{"[DEBUG] WEBSOCKET captured detail"}, logged(), "a message should be given once")
		assert.Equal(t, []string{"[WARN] EXCHANGE captured warning", "[ERROR] WEBSOCKET error captured midway"}, first, "each message containing the text should follow its level's header and sublogger's name, and later ones should leave those given alone")
	})

	for part, text := range map[string]string{"header": "ERROR", "sublogger": "WEBSOCKET"} {
		t.Run("does not look for the text in the "+part, func(t *testing.T) {
			logged := CaptureLogs(t, text)
			log.Errorln(log.WebsocketMgr, "message")
			assert.Empty(t, logged(), "a message without the text should not be collected")
		})
	}

	t.Run("collects messages logged at the same time", func(t *testing.T) {
		EndWithin(t, time.Minute)
		logged := CaptureLogs(t, "captured")
		want := make([]string, 64)
		var wg sync.WaitGroup
		for i := range want {
			want[i] = fmt.Sprintf("[WARN] EXCHANGE captured %d", i)
			wg.Go(func() { log.Warnf(log.ExchangeSys, "captured %d", i) })
		}
		got := logged() // While messages are still being logged
		wg.Wait()
		assert.ElementsMatch(t, want, append(got, logged()...), "every message should be collected once")
	})

	t.Run("leaves logging off", func(t *testing.T) {
		t.Run("captures", func(t *testing.T) { CaptureLogs(t, "captured") })
		var hooked bool
		log.SetCustomLogHook(func(string, string, ...any) bool {
			hooked = true
			return true
		})
		t.Cleanup(func() { log.SetCustomLogHook(nil) })
		log.Warnln(log.ExchangeSys, "captured")
		assert.False(t, hooked, "nothing should be logged once the test has ended")
	})

	t.Run("leaves no hook", func(t *testing.T) {
		var logged func() []string
		t.Run("captures", func(t *testing.T) { logged = CaptureLogs(t, "captured") })
		require.NoError(t, log.SetGlobalLogConfig(log.GenDefaultSettings()), "SetGlobalLogConfig must not error")
		t.Cleanup(func() {
			assert.NoError(t, log.SetGlobalLogConfig(&log.Config{}), "SetGlobalLogConfig should not error")
		})
		log.Warnln(log.ExchangeSys, "captured with logging on again")
		assert.Empty(t, logged(), "the hook should be removed once the test has ended")
	})
}
