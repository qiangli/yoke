package acp

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"
)

func TestUnknownNoticesAreQuiet(t *testing.T) {
	var out bytes.Buffer
	l := slog.New(quietNotices{slog.NewTextHandler(&out, nil)})
	l.Error("failed to handle notification", "method", "quota/status_update", "err", errors.New(`{"code":-32601}`))
	if out.Len() > 0 {
		t.Errorf("an optional notice is printed: %s", &out)
	}
	l.Error("failed to handle notification", "method", "session/update", "err", errors.New(`{"code":-32602}`))
	l.Error("something else", "err", errors.New(`{"code":-32601}`))
	if n := strings.Count(out.String(), "\n"); n != 2 {
		t.Errorf("%d of 2 real errors are printed: %s", n, &out)
	}
}
