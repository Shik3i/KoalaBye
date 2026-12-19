package db

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/koalastuff/koalabye/migrations"
	"github.com/pressly/goose/v3"
	_ "modernc.org/sqlite"
)

func Open(ctx context.Context, path string) (*sql.DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return nil, fmt.Errorf("create database directory: %w", err)
	}
	dsn := "file:" + filepath.ToSlash(path) + "?_txlock=immediate"
	database, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	database.SetMaxOpenConns(10)
	database.SetConnMaxLifetime(0)

	for _, pragma := range []string{
		"PRAGMA foreign_keys = ON",
		"PRAGMA journal_mode = WAL",
		"PRAGMA synchronous = NORMAL",
		"PRAGMA busy_timeout = 5000",
	} {
		if _, err := database.ExecContext(ctx, pragma); err != nil {
			database.Close()
			return nil, fmt.Errorf("configure sqlite (%s): %w", pragma, err)
		}
	}
	if err := database.PingContext(ctx); err != nil {
		database.Close()
		return nil, fmt.Errorf("ping sqlite: %w", err)
	}
	return database, nil
}

var migrateMu sync.Mutex

func Migrate(database *sql.DB) error {
	migrateMu.Lock()
	defer migrateMu.Unlock()
	goose.SetBaseFS(migrations.FS)
	if err := goose.SetDialect("sqlite3"); err != nil {
		return fmt.Errorf("set migration dialect: %w", err)
	}
	if err := goose.Up(database, "."); err != nil {
		return fmt.Errorf("run migrations: %w", err)
	}
	if err := ensureSchema(database); err != nil {
		return fmt.Errorf("ensure schema: %w", err)
	}
	if err := normalizeLegacyTimestamps(context.Background(), database); err != nil {
		return fmt.Errorf("normalize timestamps: %w", err)
	}
	return nil
}

// timestampColumns lists every RFC3339 timestamp column the schema has ever
// created. Normalization skips tables/columns that are missing in a given
// database file instead of failing startup.
var timestampColumns = [][2]string{
	{"users", "created_at"}, {"users", "updated_at"}, {"users", "disabled_at"},
	{"instance_roles", "created_at"}, {"instance_roles", "revoked_at"},
	{"organizations", "created_at"}, {"organizations", "updated_at"}, {"organizations", "disabled_at"},
	{"organization_members", "created_at"},
	{"sessions", "created_at"}, {"sessions", "expires_at"}, {"sessions", "last_seen_at"}, {"sessions", "revoked_at"},
	{"audit_log", "created_at"}, {"instance_settings", "updated_at"},
	{"organization_limits", "updated_at"},
	{"invites", "expires_at"}, {"invites", "created_at"}, {"invites", "revoked_at"},
	{"campaigns", "created_at"}, {"campaigns", "updated_at"}, {"campaigns", "archived_at"}, {"campaigns", "disabled_at"},
	{"campaign_settings", "updated_at"}, {"campaign_members", "created_at"},
	{"campaign_visits", "created_at"},
	{"campaign_form_fields", "created_at"}, {"campaign_form_fields", "updated_at"}, {"campaign_form_fields", "archived_at"},
	{"campaign_form_options", "created_at"}, {"campaign_form_options", "updated_at"}, {"campaign_form_options", "archived_at"},
	{"campaign_submissions", "submitted_at"},
	{"campaign_branding", "updated_at"},
	{"error_logs", "created_at"},
	{"campaign_submission_reads", "first_read_at"},
	{"campaign_submission_notes", "created_at"},
	{"campaign_response_tags", "created_at"},
	{"campaign_response_views", "created_at"},
	{"api_tokens", "created_at"}, {"api_tokens", "expires_at"}, {"api_tokens", "last_used_at"}, {"api_tokens", "revoked_at"},
}

// normalizeLegacyTimestamps rewrites variable-width RFC3339Nano timestamps
// (written by releases before fixed-width storage) to db.TimestampLayout in
// place. It is idempotent: values that are already 30 characters long and
// non-timestamp strings are left untouched; missing tables or columns are
// skipped.
func normalizeLegacyTimestamps(ctx context.Context, database *sql.DB) error {
	for _, pair := range timestampColumns {
		table, column := pair[0], pair[1]
		var columns int
		if err := database.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM pragma_table_info(?) WHERE name=?", table, column).Scan(&columns); err != nil {
			return fmt.Errorf("inspect %s.%s: %w", table, column, err)
		}
		if columns == 0 {
			continue
		}
		statement := fmt.Sprintf(`UPDATE %s SET %s = (substr(%s,1,19) || '.' || substr(substr(CASE WHEN instr(%s,'.')>0 THEN replace(substr(%s,instr(%s,'.')+1,9),'Z','') ELSE '' END,1,9) || '000000000',1,9) || 'Z')
			WHERE %s IS NOT NULL AND %s <> '' AND length(%s) <> 30 AND %s GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T*'`,
			table, column, column, column, column, column, column, column, column, column)
		if _, err := database.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("normalize %s.%s: %w", table, column, err)
		}
	}
	return nil
}

func ensureSchema(database *sql.DB) error {
	ctx := context.Background()
	missing, err := missingColumns(ctx, database, "campaign_branding",
		"public_heading", "public_intro")
	if err != nil {
		return err
	}
	for _, col := range missing {
		if _, err := database.ExecContext(ctx,
			fmt.Sprintf("ALTER TABLE campaign_branding ADD COLUMN %s TEXT NULL", col)); err != nil {
			return fmt.Errorf("add column %s: %w", col, err)
		}
	}
	// Databases that reached goose version 17 without the error_logs table
	// (observed in production) must still be able to log errors.
	if _, err := database.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS error_logs (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		level TEXT NOT NULL DEFAULT 'error',
		message TEXT NOT NULL,
		context TEXT NULL,
		created_at TEXT NOT NULL
	)`); err != nil {
		return fmt.Errorf("ensure error_logs: %w", err)
	}
	return nil
}

func missingColumns(ctx context.Context, database *sql.DB, table string, cols ...string) ([]string, error) {
	var missing []string
	for _, col := range cols {
		var n int
		if err := database.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM pragma_table_info(?) WHERE name=?", table, col).Scan(&n); err != nil {
			return nil, err
		}
		if n == 0 {
			missing = append(missing, col)
		}
	}
	return missing, nil
}

// TimestampLayout is a fixed-width UTC RFC3339 layout with nanosecond
// precision. Go's time.RFC3339Nano trims trailing fractional zeros, which makes
// text comparisons of timestamp columns non-chronological within a second
// ("...00.5Z" > "...00.55Z" > "...00Z"); one fixed width keeps lexicographic
// order identical to chronological order for SQL filters, cursors and sort.
const TimestampLayout = "2006-01-02T15:04:05.000000000Z"

// FormatTimestamp renders t in UTC using TimestampLayout.
func FormatTimestamp(t time.Time) string {
	return t.UTC().Format(TimestampLayout)
}

func Now() string {
	return FormatTimestamp(time.Now())
}
