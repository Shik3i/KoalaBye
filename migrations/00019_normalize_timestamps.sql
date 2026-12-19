-- Timestamp normalization now runs in Go (internal/db ensureSchema ->
-- normalizeLegacyTimestamps) instead of static SQL. Some production databases
-- at goose version 17 lack tables this migration used to reference (for
-- example error_logs), and a static UPDATE list cannot skip missing tables.
-- Go checks sqlite_master/pragma_table_info per table and column.
--
-- +goose Up
SELECT 1;

-- +goose Down
SELECT 1;
