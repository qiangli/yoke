// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"os"
	"strings"
	"testing"
)

// jsFunction returns the source of the named top-level chat function, up to
// the next function at the same depth.
func jsFunction(t *testing.T, src, head string) string {
	t.Helper()
	i := strings.Index(src, head)
	if i < 0 {
		t.Fatalf("%q not found in today_chat.js", head)
	}
	rest := src[i+len(head):]
	end := len(rest)
	for _, next := range []string{"\n  async function ", "\n  function "} {
		if j := strings.Index(rest, next); j >= 0 && j < end {
			end = j
		}
	}
	return head + rest[:end]
}

// Story bcdd47b90ea8 (review HOLD, point 1): a group post carries no message
// id, so the server cannot recognize a repeat. Group writes get no time limit
// and no automatic resend; the owner decides, told that it may already be sent.
func TestChatGroupWritesHaveNoTimeoutOrResend(t *testing.T) {
	raw, err := os.ReadFile("artifact/today_chat.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	for _, head := range []string{"async function postToRoom(", "async function createAndSendRoom("} {
		body := jsFunction(t, src, head)
		for _, bad := range []string{"signal", "chatSignal", "AbortSignal", "setTimeout"} {
			if strings.Contains(body, bad) {
				t.Errorf("%s uses %q: a group write must not end by a time limit", head, bad)
			}
		}
	}
	post := jsFunction(t, src, "async function postToRoom(")
	calls, buttons := strings.Count(post, "postToRoom(")-1, strings.Count(post, "retry.onclick = () => postToRoom(")
	if calls != buttons {
		t.Errorf("postToRoom calls itself %d times, only %d from a Try again button: no automatic resend", calls, buttons)
	}
	if !strings.Contains(post, "may already be sent") {
		t.Errorf("a failed group post must say that it may already be sent")
	}
}

// Story bcdd47b90ea8 on the joined page: the conversation reads that came with
// the paired phone and Messages (A-265, A-267) are reads like the chat read, so
// each ends by the read time limit and follows the page's own abort; a group
// write still has none (above).
func TestChatConversationReadsHaveTimeLimit(t *testing.T) {
	raw, err := os.ReadFile("artifact/today_chat.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	for _, head := range []string{"async function ownerRoomTitles(", "async function openConversation(", "async function fetchRoom("} {
		body := jsFunction(t, src, head)
		if n, limited := strings.Count(body, "fetch("), strings.Count(body, "signal: chatSignal(READ_TIMEOUT_MS, signal)"); n == 0 || n != limited {
			t.Errorf("%s: %d reads, %d with the read time limit and the page's abort", head, n, limited)
		}
	}
	// A failed titles read keeps the last good titles; only 401/403 clears.
	titles := jsFunction(t, src, "async function ownerRoomTitles(")
	if !strings.Contains(titles, "return lastTitles") || !strings.Contains(titles, "res?.status === 401 || res?.status === 403") {
		t.Errorf("ownerRoomTitles must keep the last good titles and clear them only on 401/403")
	}
}
