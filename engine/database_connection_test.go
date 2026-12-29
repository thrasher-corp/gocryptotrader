package engine

import (
	"context"
	"log"
	"net"
	"net/netip"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/database"
	"github.com/thrasher-corp/gocryptotrader/database/drivers"
)

func CreateDatabase(t *testing.T) {
	t.Helper()
	// fun workarounds to globals ruining testing
	database.DB.DataPath = t.TempDir()

	t.Cleanup(func() {
		if database.DB.IsConnected() {
			err := database.DB.CloseConnection()
			if err != nil {
				log.Fatal(err)
			}
		}
	})
}

func TestSetupDatabaseConnectionManager(t *testing.T) {
	_, err := SetupDatabaseConnectionManager(nil)
	assert.ErrorIs(t, err, errNilConfig)

	m, err := SetupDatabaseConnectionManager(&database.Config{})
	assert.NoError(t, err)

	if m == nil {
		t.Error("expected manager")
	}
}

func TestStartSQLite(t *testing.T) {
	CreateDatabase(t)
	m, err := SetupDatabaseConnectionManager(&database.Config{})
	assert.NoError(t, err)

	var wg sync.WaitGroup
	err = m.Start(t.Context(), &wg)
	assert.ErrorIs(t, err, database.ErrDatabaseSupportDisabled)

	m, err = SetupDatabaseConnectionManager(&database.Config{Enabled: true})
	assert.NoError(t, err)

	err = m.Start(t.Context(), &wg)
	assert.ErrorIs(t, err, database.ErrNoDatabaseProvided)

	m.cfg = database.Config{Driver: database.DBSQLite}
	err = m.Start(t.Context(), &wg)
	assert.ErrorIs(t, err, database.ErrDatabaseSupportDisabled)

	_, err = SetupDatabaseConnectionManager(&database.Config{
		Enabled:  true,
		Driver:   database.DBSQLite,
		Host:     "localhost",
		Database: "test.db",
	})
	assert.NoError(t, err)
}

// TestStartPostgres does not require a successful connection
func TestStartPostgres(t *testing.T) {
	m, err := SetupDatabaseConnectionManager(&database.Config{})
	assert.NoError(t, err)

	var wg sync.WaitGroup
	err = m.Start(t.Context(), &wg)
	assert.ErrorIs(t, err, database.ErrDatabaseSupportDisabled)

	m.cfg.Enabled = true
	err = m.Start(t.Context(), &wg)
	assert.ErrorIs(t, err, database.ErrNoDatabaseProvided)

	m.cfg.Driver = database.DBPostgreSQL
	err = m.Start(t.Context(), &wg)
	assert.ErrorIs(t, err, database.ErrFailedToConnect)
}

func TestStartPostgresCancelledContext(t *testing.T) {
	var lc net.ListenConfig
	listener, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err, "Listen must not error")
	t.Cleanup(func() { assert.NoError(t, listener.Close(), "listener Close must not error") })
	addrPort, err := netip.ParseAddrPort(listener.Addr().String())
	require.NoError(t, err, "ParseAddrPort must not error")
	go func() {
		conn, err := listener.Accept()
		if err == nil {
			_ = conn.Close()
		}
	}()

	m, err := SetupDatabaseConnectionManager(&database.Config{
		Enabled: true,
		Driver:  database.DBPostgreSQL,
		ConnectionDetails: drivers.ConnectionDetails{
			Host:     "127.0.0.1",
			Port:     uint32(addrPort.Port()),
			Database: "gct",
		},
	})
	require.NoError(t, err, "SetupDatabaseConnectionManager must not error")

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var wg sync.WaitGroup
	err = m.Start(ctx, &wg)
	assert.ErrorIs(t, err, database.ErrFailedToConnect, "Start should report a failed connection")
	assert.ErrorIs(t, err, context.Canceled, "Start should keep the context's cancellation as the cause")
}

func TestDatabaseConnectionManagerIsRunning(t *testing.T) {
	CreateDatabase(t)
	m, err := SetupDatabaseConnectionManager(&database.Config{
		Enabled:  true,
		Driver:   database.DBSQLite,
		Host:     "localhost",
		Database: "test.db",
	})
	assert.NoError(t, err)

	if m.IsRunning() {
		t.Error("expected false")
	}
	var wg sync.WaitGroup
	err = m.Start(t.Context(), &wg)
	assert.NoError(t, err)

	if !m.IsRunning() {
		t.Error("expected true")
	}
	assert.NoError(t, m.Stop(), "Stop should not error")
	m = nil
	if m.IsRunning() {
		t.Error("expected false")
	}
}

func TestDatabaseConnectionManagerStop(t *testing.T) {
	CreateDatabase(t)
	m, err := SetupDatabaseConnectionManager(&database.Config{
		Enabled:  true,
		Driver:   database.DBSQLite,
		Host:     "localhost",
		Database: "test.db",
	})
	assert.NoError(t, err)

	err = m.Stop()
	assert.ErrorIs(t, err, ErrSubSystemNotStarted)

	var wg sync.WaitGroup
	err = m.Start(t.Context(), &wg)
	assert.NoError(t, err)

	err = m.Stop()
	assert.NoError(t, err)

	m = nil
	err = m.Stop()
	assert.ErrorIs(t, err, ErrNilSubsystem)
}

func TestCheckConnection(t *testing.T) {
	CreateDatabase(t)
	var m *DatabaseConnectionManager
	err := m.checkConnection()
	assert.ErrorIs(t, err, ErrNilSubsystem)

	m, err = SetupDatabaseConnectionManager(&database.Config{
		Enabled:  true,
		Driver:   database.DBSQLite,
		Host:     "localhost",
		Database: "test.db",
	})
	assert.NoError(t, err)

	err = m.checkConnection()
	assert.ErrorIs(t, err, ErrSubSystemNotStarted)

	var wg sync.WaitGroup
	err = m.Start(t.Context(), &wg)
	assert.NoError(t, err)

	err = m.checkConnection()
	assert.NoError(t, err)

	err = m.Stop()
	assert.NoError(t, err)

	err = m.checkConnection()
	assert.ErrorIs(t, err, ErrSubSystemNotStarted)

	err = m.Start(t.Context(), &wg)
	assert.NoError(t, err)

	err = m.checkConnection()
	assert.NoError(t, err)

	m.dbConn.SetConnected(false)
	err = m.checkConnection()
	assert.ErrorIs(t, err, database.ErrDatabaseNotConnected)

	err = m.Stop()
	assert.NoError(t, err)
}

func TestGetInstance(t *testing.T) {
	CreateDatabase(t)
	m, err := SetupDatabaseConnectionManager(&database.Config{
		Enabled:  true,
		Driver:   database.DBSQLite,
		Host:     "localhost",
		Database: "test.db",
	})
	assert.NoError(t, err)

	db := m.GetInstance()
	if db != nil {
		t.Error("expected nil")
	}
	var wg sync.WaitGroup
	err = m.Start(t.Context(), &wg)
	assert.NoError(t, err)

	db = m.GetInstance()
	if db == nil {
		t.Error("expected not nil")
	}
	assert.NoError(t, m.Stop(), "Stop should not error")

	m = nil
	db = m.GetInstance()
	if db != nil {
		t.Error("expected nil")
	}
}
