package db

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
)

func TestAPITokenLifecycleQueries(t *testing.T) {
	t.Parallel()
	q, owner, _ := phase3DB(t)
	ctx := context.Background()
	other := createTestUser(t, q, "tokenother")
	now := Now()
	expires := time.Now().UTC().Add(24 * time.Hour).Format(time.RFC3339Nano)

	created, err := q.CreateAPIToken(ctx, CreateAPITokenInput{
		PublicID: "tok_one", UserID: owner.ID, Name: "CLI",
		TokenHash: "hash-one", TokenPrefix: "kby_abcdefgh", CreatedAt: now, ExpiresAt: expires,
	})
	if err != nil {
		t.Fatalf("create token: %v", err)
	}
	if created.ID == 0 || created.Name != "CLI" || !created.ExpiresAt.Valid || created.RevokedAt.Valid || created.LastUsedAt.Valid {
		t.Fatalf("unexpected created token: %#v", created)
	}
	if _, err := q.CreateAPIToken(ctx, CreateAPITokenInput{
		PublicID: "tok_two", UserID: owner.ID, Name: "No expiry",
		TokenHash: "hash-two", TokenPrefix: "kby_ijklmnop", CreatedAt: now,
	}); err != nil {
		t.Fatalf("create second token: %v", err)
	}

	// List returns only the owner's keys, newest first, without hashes.
	list, err := q.ListAPITokensByUser(ctx, owner.ID)
	if err != nil {
		t.Fatalf("list tokens: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("expected 2 tokens, got %d", len(list))
	}
	for _, token := range list {
		if token.TokenHash != "" {
			t.Fatalf("list query exposed token hash: %#v", token)
		}
		if token.TokenPrefix == "" || token.Name == "" {
			t.Fatalf("list query missing display fields: %#v", token)
		}
	}
	otherList, err := q.ListAPITokensByUser(ctx, other.ID)
	if err != nil || len(otherList) != 0 {
		t.Fatalf("other user saw tokens: %#v %v", otherList, err)
	}

	// Lookup by hash resolves the row and its owner.
	found, foundUser, err := q.GetAPITokenByHash(ctx, "hash-one")
	if err != nil {
		t.Fatalf("get token by hash: %v", err)
	}
	if found.PublicID != "tok_one" || found.UserID != owner.ID || foundUser.ID != owner.ID || foundUser.PublicID != owner.PublicID {
		t.Fatalf("unexpected lookup result: %#v %#v", found, foundUser)
	}
	if _, _, err := q.GetAPITokenByHash(ctx, "missing-hash"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("unknown hash should be ErrNoRows, got %v", err)
	}

	// last_used_at is written by the caller.
	if err := q.TouchAPITokenLastUsed(ctx, created.ID, "2026-12-17T10:00:00Z"); err != nil {
		t.Fatalf("touch token: %v", err)
	}
	touched, _, err := q.GetAPITokenByHash(ctx, "hash-one")
	if err != nil || !touched.LastUsedAt.Valid || touched.LastUsedAt.String != "2026-12-17T10:00:00Z" {
		t.Fatalf("last_used_at not stored: %#v %v", touched, err)
	}

	// Another user cannot revoke the key and cannot tell it exists.
	if _, _, err := q.RevokeAPIToken(ctx, other.ID, "tok_one"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("foreign revoke should be ErrNoRows, got %v", err)
	}
	revoked, newlyRevoked, err := q.RevokeAPIToken(ctx, owner.ID, "tok_one")
	if err != nil {
		t.Fatalf("revoke token: %v", err)
	}
	if !newlyRevoked || !revoked.RevokedAt.Valid || revoked.PublicID != "tok_one" || revoked.Name != "CLI" {
		t.Fatalf("unexpected revoke result: %#v newly=%v", revoked, newlyRevoked)
	}
	again, newlyRevoked, err := q.RevokeAPIToken(ctx, owner.ID, "tok_one")
	if err != nil || newlyRevoked || !again.RevokedAt.Valid || again.RevokedAt.String != revoked.RevokedAt.String {
		t.Fatalf("second revoke should be a no-op: %#v newly=%v err=%v", again, newlyRevoked, err)
	}
	if _, _, err := q.RevokeAPIToken(ctx, owner.ID, "tok_missing"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("unknown revoke should be ErrNoRows, got %v", err)
	}
}

func TestAPITokenMigrationUpAndDown(t *testing.T) {
	ctx := context.Background()
	database, err := Open(ctx, t.TempDir()+"/migration.db")
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	defer database.Close()
	if err := Migrate(database); err != nil {
		t.Fatalf("migrate up: %v", err)
	}
	tableCount := func() int {
		t.Helper()
		var count int
		if err := database.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='api_tokens'`).Scan(&count); err != nil {
			t.Fatalf("count api_tokens table: %v", err)
		}
		return count
	}
	if tableCount() != 1 {
		t.Fatal("api_tokens table missing after up migration")
	}
	// goose keeps package-level configuration; serialize with Migrate.
	migrateMu.Lock()
	downErr := goose.DownTo(database, ".", 17)
	migrateMu.Unlock()
	if downErr != nil {
		t.Fatalf("migrate down to 17: %v", downErr)
	}
	if tableCount() != 0 {
		t.Fatal("api_tokens table still present after down migration")
	}
	migrateMu.Lock()
	upErr := goose.Up(database, ".")
	migrateMu.Unlock()
	if upErr != nil {
		t.Fatalf("migrate up again: %v", upErr)
	}
	if tableCount() != 1 {
		t.Fatal("api_tokens table missing after re-applying up migration")
	}
}
