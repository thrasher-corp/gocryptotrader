package trade

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/database"
	"github.com/thrasher-corp/gocryptotrader/database/repository/exchange"
	"github.com/thrasher-corp/gocryptotrader/database/testhelpers"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/goose"
)

var (
	verbose       = false
	testExchanges = []exchange.Details{
		{
			Name: "one",
		},
		{
			Name: "two",
		},
	}
)

//nolint:forbidigo // TestMain reports setup and teardown failures before or after a *testing.T exists
func TestMain(m *testing.M) {
	if verbose {
		err := testhelpers.EnableVerboseTestOutput()
		if err != nil {
			fmt.Printf("failed to enable verbose test output: %v", err)
			os.Exit(1)
		}
	}
	var err error
	testhelpers.PostgresTestDatabase = testhelpers.GetConnectionDetails()
	testhelpers.TempDir, err = os.MkdirTemp("", "gct-temp")
	if err != nil {
		log.Fatal(err)
	}

	exitCode := m.Run()
	if err = os.RemoveAll(testhelpers.TempDir); err != nil {
		fmt.Printf("failed to remove temp dir: %s", err)
	}
	os.Exit(exitCode)
}

func TestInsertRejectsNonUUIDID(t *testing.T) {
	t.Parallel()
	// SQLite stores the ID column as unrestricted text, so a bad ID would write a row that
	// trade.SQLDataToTrade can no longer read back
	err := Insert(Data{
		ID:        "not-a-uuid",
		Exchange:  testExchanges[0].Name,
		Base:      currency.BTC.String(),
		Quote:     currency.USD.String(),
		AssetType: asset.Spot.String(),
		Price:     1337,
		Amount:    1337,
		Side:      order.Buy.String(),
		Timestamp: time.Now(),
	})
	assert.ErrorIs(t, err, errInvalidTradeID, "Insert should reject a non-UUID ID")
}

func TestTrades(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		config *database.Config
		seedDB func() error
		runner func(t *testing.T)
		closer func(dbConn *database.Instance) error
	}{
		{
			name:   "postgresql",
			config: testhelpers.PostgresTestDatabase,
			seedDB: seedDB,
		},
		{
			name: "SQLite",
			config: &database.Config{
				Driver:   database.DBSQLite3,
				Database: "./testdb",
			},
			seedDB: seedDB,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if !testhelpers.CheckValidConfig(&tc.config.ConnectionDetails) {
				t.Skip("database not configured skipping test")
			}

			dbConn, err := testhelpers.ConnectToDatabase(tc.config)
			require.NoError(t, err)

			if tc.seedDB != nil {
				require.NoError(t, tc.seedDB())
			}

			tradeSQLTester(t)
			assert.NoError(t, testhelpers.CloseDatabase(dbConn))
		})
	}
}

// TestGetInRange runs serially, as it switches the package's database dialect
func TestGetInRange(t *testing.T) {
	dbConn, err := testhelpers.ConnectToDatabase(&database.Config{Driver: database.DBSQLite3, Database: "./testdb"})
	require.NoError(t, err, "ConnectToDatabase must not error")
	t.Cleanup(func() { assert.NoError(t, testhelpers.CloseDatabase(dbConn), "CloseDatabase should not error") })
	require.NoError(t, seedDB(), "seedDB must not error")
	t.Cleanup(exchange.ResetExchangeCache)
	_, err = exchange.UUIDByName(t.Context(), "one")
	require.NoError(t, err, "UUIDByName must not error")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, driver := range []string{database.DBPostgreSQL, database.DBSQLite3} {
		for query, name := range map[string]string{"exchange lookup": "unsaved exchange", "trade query": "one"} {
			t.Run("cancelled "+driver+" "+query, func(t *testing.T) {
				require.NoError(t, database.DB.SetConfig(&database.Config{Driver: driver}), "SetConfig must not error")
				_, err := GetInRange(ctx, name, asset.Spot.String(), "BTC", "USD", time.Unix(0, 0), time.Unix(1, 0))
				assert.ErrorIs(t, err, context.Canceled, "GetInRange should stop when the request is cancelled")
			})
		}
	}
}

func tradeSQLTester(t *testing.T) {
	t.Helper()
	trades := make([]Data, 20)
	firstTime := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range 20 {
		uu := uuid.NewV4()
		trades[i] = Data{
			ID:        uu.String(),
			Timestamp: firstTime.Add(time.Minute * time.Duration(i+1)),
			Exchange:  testExchanges[0].Name,
			Base:      currency.BTC.String(),
			Quote:     currency.USD.String(),
			AssetType: asset.Spot.String(),
			Price:     float64(i * (i + 3)),
			Amount:    float64(i * (i + 2)),
			Side:      order.Buy.String(),
			TID:       strconv.Itoa(i),
		}
	}
	err := Insert(trades...)
	if err != nil {
		t.Fatal(err)
	}
	// insert the same trades to test conflict resolution

	trades2 := make([]Data, 20)
	for i := range 20 {
		uu := uuid.NewV4()
		trades2[i] = Data{
			ID:        uu.String(),
			Timestamp: firstTime.Add(time.Minute * time.Duration(i+1)),
			Exchange:  testExchanges[0].Name,
			Base:      currency.BTC.String(),
			Quote:     currency.USD.String(),
			AssetType: asset.Spot.String(),
			Price:     float64(i * (i + 3)),
			Amount:    float64(i * (i + 2)),
			Side:      order.Buy.String(),
			TID:       strconv.Itoa(i),
		}
	}
	err = Insert(trades2...)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := GetInRange(
		t.Context(),
		testExchanges[0].Name,
		asset.Spot.String(),
		currency.BTC.String(),
		currency.USD.String(),
		firstTime.Add(-time.Hour),
		firstTime.Add(time.Hour),
	)
	if err != nil {
		t.Error(err)
	}
	if len(resp) != 20 {
		t.Fatalf("unique constraints failing, got %v", resp)
	}

	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	t.Run("cancelled query", func(t *testing.T) {
		_, err = GetInRange(
			cancelled,
			testExchanges[0].Name,
			asset.Spot.String(),
			currency.BTC.String(),
			currency.USD.String(),
			firstTime.Add(-time.Hour),
			firstTime.Add(time.Hour),
		)
		require.ErrorIs(t, err, context.Canceled, "GetInRange must give up when the request is cancelled")
	})

	v, err := GetInRange(
		t.Context(),
		testExchanges[0].Name,
		asset.Spot.String(),
		currency.BTC.String(),
		currency.USD.String(),
		firstTime.Add(-time.Hour),
		firstTime.Add(time.Hour))
	if err != nil {
		t.Error(err)
	}
	if len(v) == 0 {
		t.Error("Bad get!")
	}

	ranges, err := kline.CalculateCandleDateRanges(firstTime, firstTime.Add(20*time.Minute), kline.OneMin, 100)
	if err != nil {
		t.Error(err)
	}
	err = VerifyTradeInIntervals(testExchanges[0].Name,
		asset.Spot.String(),
		currency.BTC.String(),
		currency.USD.String(),
		ranges)
	if err != nil {
		t.Error(err)
	}

	err = DeleteTrades(trades...)
	if err != nil {
		t.Error(err)
	}
	err = DeleteTrades(trades2...)
	if err != nil {
		t.Error(err)
	}

	v, err = GetInRange(
		t.Context(),
		testExchanges[0].Name,
		asset.Spot.String(),
		currency.BTC.String(),
		currency.USD.String(),
		time.Now().Add(-time.Hour),
		time.Now().Add(time.Hour))
	if err != nil {
		t.Error(err)
	}
	if len(v) != 0 {
		t.Errorf("should all be dead %v", v)
	}

	for _, tc := range []struct{ name, tid, side string }{
		{name: "with a trade ID", tid: "1337", side: order.Buy.String()},
		{name: "without a trade ID or side"},
	} {
		t.Run("similar trades "+tc.name, func(t *testing.T) {
			// Serial, as the caller closes the database once these return
			// Alike but for one of exchange, asset, base, quote and time. An ID is unique within the first four, so the
			// trade at another time has one of its own
			similar := make([]Data, 6)
			for i := range similar {
				similar[i] = Data{
					Exchange:  testExchanges[0].Name,
					TID:       tc.tid,
					Base:      currency.BTC.String(),
					Quote:     currency.USD.String(),
					AssetType: asset.Spot.String(),
					Price:     1337,
					Amount:    0.5,
					Side:      tc.side,
					Timestamp: firstTime,
				}
			}
			similar[1].Exchange = testExchanges[1].Name
			similar[2].AssetType = asset.Margin.String()
			similar[3].Base = currency.ETH.String()
			similar[4].Quote = currency.USDT.String()
			similar[5].Timestamp = firstTime.Add(time.Hour)
			if tc.tid != "" {
				similar[5].TID = "1338"
			}
			require.NoError(t, Insert(similar[:5]...), "Insert must not error")
			again := slices.Clone(similar)
			for i := range again {
				again[i].ID = ""
			}
			if tc.tid != "" {
				again[0].Timestamp = firstTime.Add(time.Second)
			}
			require.NoError(t, Insert(again...), "Insert must not error when only the last trade is new")
			for i := range similar {
				d := &similar[i]
				stored, err := GetInRange(t.Context(), d.Exchange, d.AssetType, d.Base, d.Quote, d.Timestamp.Add(-time.Minute), d.Timestamp.Add(time.Minute))
				require.NoError(t, err, "GetInRange must not error")
				require.Lenf(t, stored, 1, "Insert must store the trade once for %s %s %s-%s at %s", d.Exchange, d.AssetType, d.Base, d.Quote, d.Timestamp)
				assert.Equal(t, d.Price, stored[0].Price, "Insert should store the price")
				assert.Equal(t, d.Amount, stored[0].Amount, "Insert should store the amount")
				assert.Equal(t, d.Side, stored[0].Side, "Insert should store the side")
				require.NoError(t, DeleteTrades(stored...), "DeleteTrades must not error")
			}
		})
	}
}

func newSQLiteDB(t *testing.T) (db *sql.DB, migrate func(command string, args ...string)) {
	t.Helper()
	db, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "trades.db"))
	require.NoError(t, err, "Open must not error")
	t.Cleanup(func() { assert.NoError(t, db.Close(), "Close should not error") })
	return db, func(command string, args ...string) {
		t.Helper()
		require.NoErrorf(t, goose.Run(command, db, database.DBSQLite3, testhelpers.MigrationDir, args...), "%s must not error", command)
	}
}

const storedTrades = `SELECT quote(id) || ' ' || quote(exchange_name_id) || ' ' || quote(tid) || ' ' || quote(base) || ' ' || quote(quote) || ' ' || quote(asset) || ' ' || quote(price) || ' ' || quote(amount) || ' ' || quote(side) || ' ' || quote(timestamp) FROM trade ORDER BY rowid`

func queryStrings(t *testing.T, db *sql.DB, query string) (values []string) {
	t.Helper()
	rows, err := db.QueryContext(t.Context(), query)
	require.NoError(t, err, "QueryContext must not error")
	defer rows.Close()
	for rows.Next() {
		var value string
		require.NoError(t, rows.Scan(&value), "Scan must not error")
		values = append(values, value)
	}
	require.NoError(t, rows.Err(), "rows must not error")
	return values
}

func TestInsertSQLite(t *testing.T) { //nolint:paralleltest // goose holds its dialect in package state
	for _, version := range []string{"20261023000000", "20261228000000"} { // Users migrate by hand, so either can be in use
		t.Run("at "+version, func(t *testing.T) {
			db, migrate := newSQLiteDB(t)
			migrate("up-to", version)
			_, err := db.ExecContext(t.Context(), `INSERT INTO exchange (id, name) VALUES ('x', 'one')`)
			require.NoError(t, err, "ExecContext must not error")
			tx, err := db.BeginTx(t.Context(), nil)
			require.NoError(t, err, "BeginTx must not error")
			at := time.Date(2026, 1, 1, 10, 0, 0, 5e8, time.FixedZone("AEST", 10*60*60))
			trades := []Data{
				{ID: "a", ExchangeNameID: "x", TID: "1b", Base: "btc", Quote: "usd", AssetType: "SPOT", Price: 1.5, Amount: 2, Timestamp: at},
				{ExchangeNameID: "x", Base: "btc", Quote: "usd", AssetType: "SPOT", Price: 1.5, Amount: 2, Side: "buy", Timestamp: at},
			}
			require.NoError(t, insertSQLite(t.Context(), tx, trades...), "insertSQLite must not error")
			generated := trades[1].ID
			assert.NotEmpty(t, generated, "insertSQLite should give a trade an internal ID when it has none")
			trades[0].ID, trades[0].Timestamp, trades[1].ID = "b", at.Add(time.Hour), ""
			require.NoError(t, insertSQLite(t.Context(), tx, trades...), "insertSQLite must not error for trades already stored")
			trades[0].TID, trades[0].Price = "2b", math.NaN()
			assert.ErrorContains(t, insertSQLite(t.Context(), tx, trades...), "trade.price", "insertSQLite should return any other error")
			require.NoError(t, tx.Commit(), "Commit must not error")
			assert.Equal(t, []string{
				"'a' 'x' '1b' 'BTC' 'USD' 'spot' 1.5 2.0 NULL '2026-01-01T00:00:00Z'",
				"'" + generated + "' 'x' NULL 'BTC' 'USD' 'spot' 1.5 2.0 'BUY' '2026-01-01T00:00:00Z'",
			}, queryStrings(t, db, storedTrades), "insertSQLite should store each trade once, and leave it as first stored")
			assert.ErrorIs(t, insertSQLite(t.Context(), tx, trades...), sql.ErrTxDone, "insertSQLite should wrap the transaction's error")
		})
	}
}

func TestTradeUniqueByPairMigration(t *testing.T) { //nolint:paralleltest // goose holds its dialect in package state
	const previousVersion, version = "20261023000000", "20261228000000"
	db, migrate := newSQLiteDB(t)
	exec := func(statement string) {
		t.Helper()
		_, err := db.ExecContext(t.Context(), statement)
		require.NoError(t, err, "ExecContext must not error")
	}
	schema := func() string {
		t.Helper()
		return strings.Join(strings.Fields(strings.Join(queryStrings(t, db, `SELECT sql FROM sqlite_master WHERE tbl_name = 'trade' AND sql IS NOT NULL ORDER BY name`), " ")), " ")
	}

	migrate("up-to", previousVersion)
	previousSchema := schema()
	exec(`INSERT INTO exchange (id, name) VALUES ('x', 'one'), ('y', 'two')`)
	// The later exchange and time come first, so that neither can be what decides which trade is kept
	exec(`INSERT INTO trade (id, exchange_name_id, tid, base, quote, asset, price, amount, side, timestamp) VALUES
		('d', 'y', '1', 'BTC', 'USD', 'margin', 1.5, 2.25, 'BUY', '2026-01-02T00:00:00Z'),
		('e', 'y', null, 'BTC', 'USD', 'spot', 1.5, 2.25, 'SELL', '2026-01-02T00:00:00Z'),
		('f', 'y', null, 'BTC', 'USD', 'spot', 1.5, 2.25, null, '2026-01-03T00:00:00Z')`)
	before := queryStrings(t, db, storedTrades)
	require.Len(t, before, 3, "the trades must be stored")

	migrate("up-to", version)
	assert.Equal(t, before, queryStrings(t, db, storedTrades), "up should leave the stored trades unchanged")
	assert.Equal(t, strings.NewReplacer(
		"unique(exchange_name_id, tid)", "unique(exchange_name_id, asset, base, quote, tid)",
		"ON trade (base,quote,", "ON trade (exchange_name_id,base,quote,",
	).Replace(previousSchema), schema(), "up should change nothing but what makes a trade unique")
	exec(`INSERT INTO trade (id, exchange_name_id, tid, base, quote, asset, price, amount, side, timestamp) VALUES
		('a', 'y', '1', 'ETH', 'USD', 'margin', 1.5, 2.25, 'BUY', '2026-01-01T00:00:00Z'),
		('b', 'x', null, 'BTC', 'USD', 'spot', 1.5, 2.25, 'BUY', '2026-01-02T00:00:00Z'),
		('c', 'x', '1', 'BTC', 'USD', 'margin', 1.5, 2.25, 'BUY', '2026-01-02T00:00:00Z'),
		('g', 'x', null, 'ETH', 'USD', 'spot', 1.5, 2.25, 'BUY', '2026-01-02T00:00:00Z'),
		('h', 'x', null, 'BTC', 'USDT', 'spot', 1.5, 2.25, 'BUY', '2026-01-02T00:00:00Z'),
		('i', 'x', null, 'BTC', 'USD', 'margin', 1.5, 2.25, 'BUY', '2026-01-02T00:00:00Z'),
		('j', 'x', null, 'BTC', 'USD', 'spot', 1.75, 2.25, 'BUY', '2026-01-02T00:00:00Z'),
		('k', 'x', null, 'BTC', 'USD', 'spot', 1.5, 1.25, 'BUY', '2026-01-02T00:00:00Z')`)
	after := queryStrings(t, db, storedTrades)
	require.Len(t, after, 11, "up must keep the trades of each exchange and pair apart")

	// Down keeps d over a and e over b. Rows g to k each differ from e in one value of the earlier key
	kept := append(slices.Clone(before), after[5:]...)
	migrate("down-to", previousVersion)
	assert.Equal(t, kept, queryStrings(t, db, storedTrades), "down should keep the first of the trades that the earlier rules take for one")
	assert.Equal(t, previousSchema, schema(), "down should restore the earlier table")
	migrate("up-to", version)
	assert.Equal(t, kept, queryStrings(t, db, storedTrades), "a second up should leave the stored trades unchanged")
}

func seedDB() error {
	err := exchange.InsertMany(testExchanges)
	if err != nil {
		return err
	}

	return nil
}
