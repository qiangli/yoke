package acp

import (
	"context"
	"log/slog"
	"strings"
)

// quietNotices lowers one message of the protocol library to debug: a
// notification this client does not know. Agents send their own (a login or
// quota state), the protocol lets a client ignore them, and an error line for
// each would fill the terminal of a person in a chat. All else passes.
type quietNotices struct{ slog.Handler }

func (h quietNotices) Handle(ctx context.Context, r slog.Record) error {
	if r.Message == "failed to handle notification" {
		unknown := false
		r.Attrs(func(a slog.Attr) bool {
			unknown = a.Key == "err" && strings.Contains(a.Value.String(), "-32601") // method not found
			return !unknown
		})
		if unknown {
			r.Level = slog.LevelDebug
			if !h.Enabled(ctx, r.Level) {
				return nil
			}
		}
	}
	return h.Handler.Handle(ctx, r)
}

func (h quietNotices) WithAttrs(a []slog.Attr) slog.Handler {
	return quietNotices{h.Handler.WithAttrs(a)}
}
func (h quietNotices) WithGroup(n string) slog.Handler { return quietNotices{h.Handler.WithGroup(n)} }
