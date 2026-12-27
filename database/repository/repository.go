package repository

import (
	"strings"

	"github.com/thrasher-corp/gocryptotrader/database"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
)

// GetSQLDialect returns current SQL Dialect based on enabled driver
func GetSQLDialect() string {
	cfg := database.DB.GetConfig()
	switch cfg.Driver {
	case "sqlite", "sqlite3":
		return database.DBSQLite3
	case "psql", "postgres", "postgresql":
		return database.DBPostgreSQL
	}
	return "invalid driver"
}

// IsPairIncomplete reports whether a pair lacks a currency its asset type needs. A margin funding currency has no quote
func IsPairIncomplete(assetType, base, quote string) bool {
	return base == "" || (quote == "" && !strings.EqualFold(assetType, asset.MarginFunding.String()))
}
