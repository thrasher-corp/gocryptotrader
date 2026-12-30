-- +goose Up
-- Exchanges can number each pair's or asset's trades on their own, so a trade ID is unique only within them
ALTER TABLE trade DROP CONSTRAINT uniquetradeid;

ALTER TABLE trade ADD CONSTRAINT uniquetradeid UNIQUE (exchange_name_id, asset, base, quote, tid);

DROP INDEX unique_trade_no_id;

CREATE UNIQUE INDEX unique_trade_no_id ON trade (exchange_name_id,base,quote,asset,price,amount,timestamp)
    WHERE tid IS NULL;

-- +goose Down
-- The earlier rules can't hold every trade, so one of each they take for one is kept
DELETE FROM trade WHERE id IN (
    SELECT id FROM (
        SELECT id, row_number() OVER (PARTITION BY exchange_name_id, tid ORDER BY timestamp, id) AS n FROM trade WHERE tid IS NOT NULL
        UNION ALL
        SELECT id, row_number() OVER (PARTITION BY base, quote, asset, price, amount, timestamp ORDER BY id) AS n FROM trade WHERE tid IS NULL
    ) AS numbered
    WHERE n > 1
);

ALTER TABLE trade DROP CONSTRAINT uniquetradeid;

ALTER TABLE trade ADD CONSTRAINT uniquetradeid UNIQUE (exchange_name_id, tid);

DROP INDEX unique_trade_no_id;

CREATE UNIQUE INDEX unique_trade_no_id ON trade (base,quote,asset,price,amount,timestamp)
    WHERE tid IS NULL;
