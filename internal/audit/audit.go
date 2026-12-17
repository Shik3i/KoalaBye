package audit

import (
	"context"
	"encoding/json"
	"log/slog"

	"github.com/koalastuff/koalabye/internal/db"
)

type Logger struct {
	queries *db.Querier
}

func New(queries *db.Querier) *Logger {
	return &Logger{queries: queries}
}

func (l *Logger) Record(ctx context.Context, actorUserID any, action string, targetType string, targetID any) {
	if err := l.queries.CreateAuditEvent(ctx, actorUserID, nil, action, targetType, targetID, nil, nil); err != nil {
		slog.Error("write audit event", "action", action, "error", err)
	}
}

// RecordWithMetadata records an audit event with a JSON metadata object.
// Callers must never place secrets or credentials in metadata.
func (l *Logger) RecordWithMetadata(ctx context.Context, actorUserID any, action string, targetType string, targetID any, metadata map[string]any) {
	encoded := "{}"
	if len(metadata) > 0 {
		data, err := json.Marshal(metadata)
		if err != nil {
			slog.Error("encode audit metadata", "action", action, "error", err)
		} else {
			encoded = string(data)
		}
	}
	if err := l.queries.CreateAuditEvent(ctx, actorUserID, nil, action, targetType, targetID, nil, encoded); err != nil {
		slog.Error("write audit event", "action", action, "error", err)
	}
}
