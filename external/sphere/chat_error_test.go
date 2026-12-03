package sphere

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestChatErrorIsPrintedOnce(t *testing.T) {
	var out bytes.Buffer
	err := reportChatError(&out, errors.New(`contacts: scope "chat" for "b1" refused`))
	if !errors.Is(err, errHandled) || !strings.Contains(out.String(), "scope \"chat\"") {
		t.Fatalf("err=%v out=%q", err, out.String())
	}
	out.Reset()
	if err := reportChatError(&out, nil); err != nil || out.Len() != 0 {
		t.Fatalf("nil error printed %q", out.String())
	}
}
