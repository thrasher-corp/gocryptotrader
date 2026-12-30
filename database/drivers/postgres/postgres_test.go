package postgres

import (
	"context"
	"database/sql"
	"net"
	"net/netip"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/database"
)

// connectionOpeners counts the routines open sql.DB pools run until they are closed
func connectionOpeners() int {
	buf := make([]byte, 1<<20)
	return strings.Count(string(buf[:runtime.Stack(buf, true)]), "database/sql.(*DB).connectionOpener")
}

// TestConnect runs serially, as it replaces the process's DNS resolver
func TestConnect(t *testing.T) {
	t.Run("request cancelled while dialling", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		resolver := net.DefaultResolver
		defer func() { net.DefaultResolver = resolver }()
		net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
			cancel()
			<-ctx.Done()
			return nil, ctx.Err()
		}}
		_, err := Connect(ctx, &database.Config{
			Enabled:  true,
			Driver:   database.DBPostgreSQL,
			Host:     "postgres.invalid",
			Port:     5432,
			Database: "gct",
		})
		assert.ErrorIs(t, err, context.Canceled, "Connect should return the cancellation")
		assert.NotErrorIs(t, err, context.DeadlineExceeded, "Connect should stop dialling before its own limit passes")
	})

	t.Run("closes connection when ping fails", func(t *testing.T) {
		var lc net.ListenConfig
		listener, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
		require.NoError(t, err, "Listen must not error")
		addrPort, err := netip.ParseAddrPort(listener.Addr().String())
		require.NoError(t, err, "ParseAddrPort must not error")
		require.NoError(t, listener.Close(), "listener Close must not error")

		control, err := sql.Open(database.DBPostgreSQL, "postgres://127.0.0.1/control")
		require.NoError(t, err, "sql.Open must not error")
		require.Eventually(t, func() bool { return connectionOpeners() == 1 }, 5*time.Second, 10*time.Millisecond, "an open pool must run one connection opener")
		require.NoError(t, control.Close(), "Close must not error")
		require.Eventually(t, func() bool { return connectionOpeners() == 0 }, 5*time.Second, 10*time.Millisecond, "a closed pool must stop its connection opener")

		_, err = Connect(t.Context(), &database.Config{
			Enabled:  true,
			Driver:   database.DBPostgreSQL,
			Host:     "127.0.0.1",
			Port:     uint32(addrPort.Port()),
			Database: "gct",
		})
		require.Error(t, err, "Connect must error when the server refuses connections")
		assert.Eventually(t, func() bool { return connectionOpeners() == 0 }, 5*time.Second, 10*time.Millisecond, "Connect should close the connection it could not ping")
	})

	t.Run("stalled handshake times out", func(t *testing.T) {
		var lc net.ListenConfig
		listener, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
		require.NoError(t, err, "Listen must not error")
		addrPort, err := netip.ParseAddrPort(listener.Addr().String())
		require.NoError(t, err, "ParseAddrPort must not error")
		accepted := make(chan net.Conn, 1)
		go func() {
			conn, err := listener.Accept()
			if err == nil {
				time.AfterFunc(5*time.Second, func() { _ = conn.Close() })
				accepted <- conn
			}
		}()
		t.Cleanup(func() {
			select {
			case conn := <-accepted:
				_ = conn.Close()
			default:
			}
			_ = listener.Close()
		})

		timeout := connectTimeout
		connectTimeout = time.Second
		t.Cleanup(func() { connectTimeout = timeout })
		t.Setenv("PGCONNECT_TIMEOUT", "")
		require.NoError(t, os.Unsetenv("PGCONNECT_TIMEOUT"), "Unsetenv must not error")

		start := time.Now()
		_, err = Connect(t.Context(), &database.Config{
			Enabled:  true,
			Driver:   database.DBPostgreSQL,
			Host:     "127.0.0.1",
			Port:     uint32(addrPort.Port()),
			Database: "gct",
		})
		require.Error(t, err, "Connect must not wait for a server that never answers")
		assert.ErrorContains(t, err, "i/o timeout", "Connect should time out the stalled handshake")
		assert.Less(t, time.Since(start), 10*time.Second, "Connect should return once the handshake timeout passes")

		for _, tc := range []struct {
			name, environment, want string
			limit                   time.Duration
		}{
			{name: "shorter PGCONNECT_TIMEOUT", environment: "1", limit: time.Minute, want: "i/o timeout"},
			{name: "longer PGCONNECT_TIMEOUT", environment: "30", limit: time.Second, want: "EOF"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Setenv("PGCONNECT_TIMEOUT", tc.environment)
				connectTimeout = tc.limit
				var lc net.ListenConfig
				listener, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
				require.NoError(t, err, "Listen must not error")
				defer listener.Close()
				go func() {
					conn, err := listener.Accept()
					if err != nil {
						return
					}
					defer conn.Close()
					_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
					for err == nil {
						_, err = conn.Read(make([]byte, 1024))
					}
				}()
				addrPort, err := netip.ParseAddrPort(listener.Addr().String())
				require.NoError(t, err, "ParseAddrPort must not error")
				_, err = Connect(t.Context(), &database.Config{
					Enabled:  true,
					Driver:   database.DBPostgreSQL,
					Host:     "127.0.0.1",
					Port:     uint32(addrPort.Port()),
					Database: "gct",
				})
				assert.ErrorContains(t, err, tc.want, "Connect should take its limit from PGCONNECT_TIMEOUT")
			})
		}
	})
}
