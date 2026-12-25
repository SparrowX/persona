-- Bind the frozen source digest at Begin so a crash between Begin and snapshot persistence can verify and repair
-- the missing snapshot during Resume. The column is nullable for pre-upgrade rows and expand-only for rolling upgrades.
ALTER TABLE health_migration_runs
    ADD COLUMN source_digest bytea;
