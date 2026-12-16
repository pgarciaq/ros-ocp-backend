-- Reverts 000239. REAL is lossy by definition: the stored decimal becomes the
-- nearest float32, so a 0.07 rate reads back as 0.07000000029802322 again.
-- That is the predecessor representation, restored deliberately — the round-trip
-- test asserts it rather than pretending the downgrade is exact.
--
-- A process running the previous image reads this column into the same float64
-- scan target, so the engine needs no change on the way down either.
ALTER TABLE snapshot_settings
    ALTER COLUMN cost_per_gib_month_usd TYPE REAL
    USING cost_per_gib_month_usd::real;
