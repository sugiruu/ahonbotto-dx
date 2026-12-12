package main

import (
	"context"
	"errors"
	"io"
	"log/slog"

	"github.com/disgoorg/disgo/gateway"
)

var errDisconnected = errors.New("Discord gateway closed permanently, check credentials and intents")

// onClose cancels the bot only when the SDK has stopped reconnecting.
func onClose(cancel context.CancelCauseFunc) gateway.CloseHandlerFunc {
	return func(_ gateway.Gateway, _ error, reconnect bool) {
		if !reconnect {
			cancel(errDisconnected)
		}
	}
}

// DisGo may log URLs with interaction tokens, API response bodies and raw
// errors. Keep only diagnostic codes and known constant messages.
func sdkLogger(out io.Writer) *slog.Logger {
	return slog.New(slog.NewTextHandler(out, &slog.HandlerOptions{
		Level: slog.LevelWarn,
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			switch a.Key {
			case slog.TimeKey, slog.LevelKey:
				return a
			case slog.MessageKey:
				switch a.Value.String() {
				case "rate limit exceeded", "global rate limit exceeded", "cloudflare rate limit exceeded", "error unmarshalling response body", "gateway close received", "failed to reconnect gateway":
					return a
				}
				return slog.String(slog.MessageKey, "Discord SDK event")
			case "code", "retry_after", "try":
				if a.Value.Kind() == slog.KindInt64 {
					return a
				}
			}
			return slog.Attr{}
		},
	}))
}
