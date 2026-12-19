package db

import (
	"context"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
)

func TestFormatTimestampFixedWidthChronological(t *testing.T) {
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	values := []time.Time{
		base,
		base.Add(123456789 * time.Nanosecond),
		base.Add(500 * time.Millisecond),
		base.Add(550 * time.Millisecond),
		base.Add(time.Second),
	}
	previous := ""
	for _, value := range values {
		formatted := FormatTimestamp(value)
		if len(formatted) != 30 {
			t.Fatalf("FormatTimestamp(%v)=%q is not fixed width", value, formatted)
		}
		if previous != "" && formatted <= previous {
			t.Fatalf("text order broken: %q <= %q", formatted, previous)
		}
		previous = formatted
	}
	if got := FormatTimestamp(base); got != "2026-12-18T10:00:00.000000000Z" {
		t.Fatalf("FormatTimestamp(base)=%q", got)
	}
	if len(Now()) != 30 {
		t.Fatalf("Now()=%q is not fixed width", Now())
	}
}

func TestNormalizeTimestampsMigration(t *testing.T) {
	ctx := context.Background()
	database, err := Open(ctx, t.TempDir()+"/normalize.db")
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	defer database.Close()
	migrateMu.Lock()
	err = goose.UpTo(database, ".", 18)
	migrateMu.Unlock()
	if err != nil {
		t.Fatalf("migrate to 18: %v", err)
	}
	for _, legacy := range []string{"2026-12-18T10:00:00.5Z", "2026-12-18T10:00:00.55Z", "2026-12-18T10:00:00Z"} {
		if _, err := database.ExecContext(ctx, `INSERT INTO audit_log(action, created_at) VALUES('test.legacy', ?)`, legacy); err != nil {
			t.Fatalf("insert legacy timestamp: %v", err)
		}
	}
	if _, err := database.ExecContext(ctx, `INSERT INTO instance_settings(key, value, updated_at) VALUES('test', 'value', 'not-a-timestamp')`); err != nil {
		t.Fatalf("insert non-timestamp: %v", err)
	}

	// Migrate() runs 00019, which normalizes every timestamp column in place.
	if err := Migrate(database); err != nil {
		t.Fatalf("migrate to latest: %v", err)
	}
	rows, err := database.QueryContext(ctx, `SELECT created_at FROM audit_log WHERE action='test.legacy' ORDER BY created_at`)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			t.Fatal(err)
		}
		got = append(got, value)
	}
	rows.Close()
	want := []string{"2026-12-18T10:00:00.000000000Z", "2026-12-18T10:00:00.500000000Z", "2026-12-18T10:00:00.550000000Z"}
	if len(got) != len(want) {
		t.Fatalf("normalized rows=%v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("normalized row %d=%q want %q", i, got[i], want[i])
		}
	}
	var untouched string
	if err := database.QueryRowContext(ctx, `SELECT updated_at FROM instance_settings WHERE key='test'`).Scan(&untouched); err != nil || untouched != "not-a-timestamp" {
		t.Fatalf("non-timestamp value was rewritten: %q %v", untouched, err)
	}

	// Down is a recorded no-op; up again keeps the normalized values.
	migrateMu.Lock()
	err = goose.DownTo(database, ".", 18)
	migrateMu.Unlock()
	if err != nil {
		t.Fatalf("migrate down to 18: %v", err)
	}
	if err := Migrate(database); err != nil {
		t.Fatalf("migrate up again: %v", err)
	}
	var normalized int
	if err := database.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log WHERE action='test.legacy' AND length(created_at)=30`).Scan(&normalized); err != nil || normalized != 3 {
		t.Fatalf("normalized rows after re-migration=%d %v", normalized, err)
	}
}

// TestMigrateSurvivesMissingErrorLogsTable reproduces the production database
// that failed on migration 00019: schema version 17 with the error_logs table
// absent. Startup must succeed, recreate the table and still normalize the
// timestamps of the tables that do exist.
func TestMigrateSurvivesMissingErrorLogsTable(t *testing.T) {
	ctx := context.Background()
	database, err := Open(ctx, t.TempDir()+"/missing-table.db")
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	defer database.Close()
	migrateMu.Lock()
	err = goose.UpTo(database, ".", 18)
	migrateMu.Unlock()
	if err != nil {
		t.Fatalf("migrate to 18: %v", err)
	}
	if _, err := database.ExecContext(ctx, `DROP TABLE error_logs`); err != nil {
		t.Fatalf("drop error_logs: %v", err)
	}
	if _, err := database.ExecContext(ctx, `INSERT INTO audit_log(action, created_at) VALUES('test.legacy', '2026-12-18T10:00:00.5Z')`); err != nil {
		t.Fatalf("insert legacy row: %v", err)
	}
	if err := Migrate(database); err != nil {
		t.Fatalf("migrate with missing error_logs table: %v", err)
	}
	var tableCount, normalized int
	if err := database.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='error_logs'`).Scan(&tableCount); err != nil || tableCount != 1 {
		t.Fatalf("error_logs was not recreated: %d %v", tableCount, err)
	}
	if err := database.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log WHERE action='test.legacy' AND created_at='2026-12-18T10:00:00.500000000Z'`).Scan(&normalized); err != nil || normalized != 1 {
		t.Fatalf("legacy timestamp not normalized: %d %v", normalized, err)
	}
}
