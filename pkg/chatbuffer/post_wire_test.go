package chatbuffer

import (
	"bytes"
	"encoding/json"
	"testing"
)

// The hub decodes a post with unknown fields refused, and its post request
// has no "at". A zero At must stay off the wire, or every post is rejected
// with invalid_request (omitempty never omits a time.Time).
func TestPostOmitsZeroAt(t *testing.T) {
	raw, err := json.Marshal(Post{Room: "r", ID: "i", From: "a", To: []string{"b"}, Body: "hi"})
	if err != nil {
		t.Fatal(err)
	}
	var in struct {
		Room     string          `json:"room"`
		ID       string          `json:"id"`
		From     string          `json:"from"`
		To       []string        `json:"to"`
		Body     string          `json:"body"`
		Envelope json.RawMessage `json:"envelope"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		t.Fatalf("hub-shaped strict decode of %s: %v", raw, err)
	}
}
