-- +goose Up
-- Exchanges can number each pair's or asset's trades on their own, so a trade ID is unique only within them
-- +goose StatementBegin
CREATE TABLE "trade_new" (
    id text not null primary key,
    exchange_name_id uuid REFERENCES exchange(id) NOT NULL,
    tid TEXT,
    base text NOT NULL,
    quote text NOT NULL,
    asset TEXT NOT NULL,
    price REAL NOT NULL,
    amount REAL NOT NULL,
    side TEXT,
    timestamp TIMESTAMP NOT NULL,
    CONSTRAINT uniquetradeid
        unique(exchange_name_id, asset, base, quote, tid) ON CONFLICT IGNORE
);

INSERT INTO trade_new SELECT id, exchange_name_id, tid, base, quote, asset, price, amount, side, timestamp FROM trade;

DROP TABLE trade;

ALTER TABLE trade_new RENAME TO trade;

CREATE UNIQUE INDEX unique_trade_no_id ON trade (exchange_name_id,base,quote,asset,price,amount,timestamp)
    WHERE tid IS NULL;
-- +goose StatementEnd

-- +goose Down
-- The earlier rules can't hold every trade, so the first of each they take for one is kept
-- +goose StatementBegin
CREATE TABLE "trade_new" (
    id text not null primary key,
    exchange_name_id uuid REFERENCES exchange(id) NOT NULL,
    tid TEXT,
    base text NOT NULL,
    quote text NOT NULL,
    asset TEXT NOT NULL,
    price REAL NOT NULL,
    amount REAL NOT NULL,
    side TEXT,
    timestamp TIMESTAMP NOT NULL,
    CONSTRAINT uniquetradeid
        unique(exchange_name_id, tid) ON CONFLICT IGNORE
);

CREATE UNIQUE INDEX unique_trade_no_id_new ON trade_new (base,quote,asset,price,amount,timestamp)
    WHERE tid IS NULL;

INSERT OR IGNORE INTO trade_new SELECT id, exchange_name_id, tid, base, quote, asset, price, amount, side, timestamp FROM trade ORDER BY rowid;

DROP TABLE trade;

ALTER TABLE trade_new RENAME TO trade;

DROP INDEX unique_trade_no_id_new;

CREATE UNIQUE INDEX unique_trade_no_id ON trade (base,quote,asset,price,amount,timestamp)
    WHERE tid IS NULL;
-- +goose StatementEnd
