package middleware

import (
	"context"
	"log/slog"
)

type logHandler struct {
	h slog.Handler
}

func NewLogHandler(handler slog.Handler) slog.Handler {
	return &logHandler{
		h: handler,
	}
}

func (lh *logHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return lh.h.Enabled(ctx, level)
}

func (lh *logHandler) Handle(ctx context.Context, record slog.Record) error {
	requestID := RequestIDFrom(ctx)
	if requestID != "" {
		record.AddAttrs(slog.String("request_id", requestID))
	}
	return lh.h.Handle(ctx, record)
}

func (lh *logHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	wrapper := logHandler{
		h: lh.h.WithAttrs(attrs),
	}
	return &wrapper
}

func (lh *logHandler) WithGroup(name string) slog.Handler {
	wrapper := logHandler{
		h: lh.h.WithGroup(name),
	}
	return &wrapper
}
