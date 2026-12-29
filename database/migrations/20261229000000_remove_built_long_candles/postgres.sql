-- +goose Up
-- Candles of a month or longer used to be built from months of 30 days and years of 365. A saved candle doesn't say
-- whether it was built, so all of them are removed and can be downloaded again. A month was saved as 31 days until
-- January 2023, so the last three lengths are one, three and six months from before then.
DELETE FROM candle WHERE interval IN ('2592000', '7776000', '15552000', '23328000', '31536000', '2678400', '8035200', '16070400');

-- +goose Down
-- Nothing to restore, as the candles can be downloaded again.
