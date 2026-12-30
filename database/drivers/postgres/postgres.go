package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"time"

	"github.com/lib/pq"
	"github.com/thrasher-corp/gocryptotrader/database"
)

// connectTimeout bounds the connection handshake, as lib/pq only watches the
// context while dialling. PGCONNECT_TIMEOUT sets another limit, or none with 0
var connectTimeout = 10 * time.Second

// Connect opens a connection to Postgres database and returns a pointer to database.DB
func Connect(ctx context.Context, cfg *database.Config) (*database.Instance, error) {
	if cfg == nil {
		return nil, database.ErrNilConfig
	}
	if !cfg.Enabled {
		return nil, database.ErrDatabaseSupportDisabled
	}
	if cfg.SSLMode == "" {
		cfg.SSLMode = "disable"
	}

	host := net.JoinHostPort(cfg.Host, strconv.FormatUint(uint64(cfg.Port), 10))
	configDSN := fmt.Sprintf("postgres://%s:%s@%s/%s?sslmode=%s",
		cfg.Username,
		cfg.Password,
		host,
		cfg.Database,
		cfg.SSLMode)
	if os.Getenv("PGCONNECT_TIMEOUT") == "" {
		configDSN += "&connect_timeout=" + strconv.Itoa(max(int(connectTimeout.Seconds()), 1))
	}

	connector, err := pq.NewConnector(configDSN)
	if err != nil {
		return nil, err
	}
	db := sql.OpenDB(connector)
	err = database.DB.SetPostgresConnection(ctx, db)
	if err != nil {
		return nil, errors.Join(err, db.Close())
	}
	return database.DB, nil
}
