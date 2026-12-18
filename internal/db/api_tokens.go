package db

import (
	"context"
	"database/sql"
)

// APIToken is a personal API key belonging to a user. TokenHash is only
// populated by GetAPITokenByHash; listing queries never select it.
type APIToken struct {
	ID          int64
	PublicID    string
	UserID      int64
	Name        string
	TokenHash   string
	TokenPrefix string
	CreatedAt   string
	ExpiresAt   sql.NullString
	LastUsedAt  sql.NullString
	RevokedAt   sql.NullString
}

type CreateAPITokenInput struct {
	PublicID    string
	UserID      int64
	Name        string
	TokenHash   string
	TokenPrefix string
	CreatedAt   string
	// ExpiresAt is an RFC3339Nano timestamp; an empty value means the key never expires.
	ExpiresAt string
}

const apiTokenColumns = `id,public_id,user_id,name,token_prefix,created_at,expires_at,last_used_at,revoked_at`

func scanAPIToken(row scanner) (APIToken, error) {
	var token APIToken
	err := row.Scan(&token.ID, &token.PublicID, &token.UserID, &token.Name, &token.TokenPrefix, &token.CreatedAt, &token.ExpiresAt, &token.LastUsedAt, &token.RevokedAt)
	return token, err
}

func (q *Querier) CreateAPIToken(ctx context.Context, in CreateAPITokenInput) (APIToken, error) {
	createdAt := in.CreatedAt
	if createdAt == "" {
		createdAt = Now()
	}
	var expires any
	if in.ExpiresAt != "" {
		expires = in.ExpiresAt
	}
	result, err := q.db.ExecContext(ctx, `INSERT INTO api_tokens(public_id,user_id,name,token_hash,token_prefix,created_at,expires_at) VALUES(?,?,?,?,?,?,?)`,
		in.PublicID, in.UserID, in.Name, in.TokenHash, in.TokenPrefix, createdAt, expires)
	if err != nil {
		return APIToken{}, err
	}
	id, err := result.LastInsertId()
	if err != nil {
		return APIToken{}, err
	}
	token := APIToken{
		ID: id, PublicID: in.PublicID, UserID: in.UserID, Name: in.Name,
		TokenHash: in.TokenHash, TokenPrefix: in.TokenPrefix, CreatedAt: createdAt,
	}
	if in.ExpiresAt != "" {
		token.ExpiresAt = sql.NullString{String: in.ExpiresAt, Valid: true}
	}
	return token, nil
}

// CountActiveAPITokens counts a user's non-revoked keys to enforce the per-user
// active-key cap.
func (q *Querier) CountActiveAPITokens(ctx context.Context, userID int64) (int, error) {
	var count int
	err := q.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM api_tokens WHERE user_id=? AND revoked_at IS NULL`, userID).Scan(&count)
	return count, err
}

// ListAPITokensByUser returns a user's keys newest first without token hashes.
func (q *Querier) ListAPITokensByUser(ctx context.Context, userID int64) ([]APIToken, error) {
	rows, err := q.db.QueryContext(ctx, `SELECT `+apiTokenColumns+` FROM api_tokens WHERE user_id=? ORDER BY created_at DESC, id DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []APIToken
	for rows.Next() {
		token, err := scanAPIToken(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, token)
	}
	return out, rows.Err()
}

// GetAPITokenByHash resolves a presented bearer token to its row and owner.
func (q *Querier) GetAPITokenByHash(ctx context.Context, tokenHash string) (APIToken, User, error) {
	var token APIToken
	var user User
	err := q.db.QueryRowContext(ctx, `SELECT t.id,t.public_id,t.user_id,t.name,t.token_hash,t.token_prefix,t.created_at,t.expires_at,t.last_used_at,t.revoked_at,
		u.id,u.public_id,u.username,u.username_normalized,u.display_name,u.password_hash,u.disabled_at
		FROM api_tokens t JOIN users u ON u.id=t.user_id WHERE t.token_hash=?`, tokenHash).
		Scan(&token.ID, &token.PublicID, &token.UserID, &token.Name, &token.TokenHash, &token.TokenPrefix, &token.CreatedAt, &token.ExpiresAt, &token.LastUsedAt, &token.RevokedAt,
			&user.ID, &user.PublicID, &user.Username, &user.UsernameNormalized, &user.DisplayName, &user.PasswordHash, &user.DisabledAt)
	if err != nil {
		return APIToken{}, User{}, err
	}
	return token, user, nil
}

// RevokeAPIToken marks one of the user's keys as revoked. Keys owned by other
// users are indistinguishable from unknown keys (sql.ErrNoRows). The boolean
// reports whether this call performed the revocation.
func (q *Querier) RevokeAPIToken(ctx context.Context, userID int64, publicID string) (APIToken, bool, error) {
	row := q.db.QueryRowContext(ctx, `UPDATE api_tokens SET revoked_at=? WHERE user_id=? AND public_id=? AND revoked_at IS NULL
		RETURNING `+apiTokenColumns, Now(), userID, publicID)
	token, err := scanAPIToken(row)
	if err == nil {
		return token, true, nil
	}
	if err != sql.ErrNoRows {
		return APIToken{}, false, err
	}
	row = q.db.QueryRowContext(ctx, `SELECT `+apiTokenColumns+` FROM api_tokens WHERE user_id=? AND public_id=?`, userID, publicID)
	token, err = scanAPIToken(row)
	if err != nil {
		return APIToken{}, false, err
	}
	return token, false, nil
}

// TouchAPITokenLastUsed records when a key was last accepted. Callers throttle
// writes in memory so repeated GETs do not contend for SQLite's single writer.
func (q *Querier) TouchAPITokenLastUsed(ctx context.Context, id int64, lastUsedAt string) error {
	_, err := q.db.ExecContext(ctx, `UPDATE api_tokens SET last_used_at=? WHERE id=?`, lastUsedAt, id)
	return err
}
