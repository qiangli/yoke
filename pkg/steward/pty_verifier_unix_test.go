// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

//go:build !windows

package steward

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/creack/pty/v2"
)

// REGRESSION (sprint 776 real-agent test): an operator's confirmation was
// refused twice with "did not match the epoch" and nothing else. The refusal
// now says what it expected and what it actually read.
func TestPtyVerifierRefusalShowsWhatWasReceived(t *testing.T) {
	master, tty, err := pty.Open()
	if err != nil {
		t.Skipf("no pty: %v", err)
	}
	defer master.Close()
	defer tty.Close()
	if _, err := master.Write([]byte("2\n")); err != nil {
		t.Fatal(err)
	}
	v := &ptyVerifier{in: tty, out: io.Discard}
	at, err := v.VerifyCapability(context.Background(), Capability{Action: ActionClaim, FromEpoch: 1, Actor: "op"})
	if err != nil {
		t.Fatal(err)
	}
	if at.Approved {
		t.Fatal("a wrong epoch was approved")
	}
	if !strings.Contains(at.Why, "expected 1") || !strings.Contains(at.Why, `received "2"`) {
		t.Fatalf("refusal = %q, want the expected and received values", at.Why)
	}
}
