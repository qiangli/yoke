package feed

import (
	"encoding/json"
	"time"
)

// StoreNoticePrefix starts the structured line that a --json read writes to
// stderr for a store it read from the saved copy. Stdout does not change. A
// program that shows the read, such as the Brief, takes this line and nothing
// else from stderr.
const StoreNoticePrefix = "bashy-store-notice-v1 "

// StoreNotice is the JSON of that line. It carries no output of git or of a
// credential helper.
type StoreNotice struct {
	Store    string `json:"store"`
	LastGood string `json:"last_good,omitempty"` // RFC3339; empty: never synced
	More     int    `json:"more,omitempty"`      // other stores not in sync
}

// Notice describes e, and more other stores that are not in sync.
func (e *NotSyncedError) Notice(more int) *StoreNotice {
	n := &StoreNotice{Store: withoutUser(e.Remote), More: more}
	if !e.LastGood.IsZero() {
		n.LastGood = e.LastGood.UTC().Format(time.RFC3339)
	}
	return n
}

// Line is the whole stderr line, without its newline.
func (n *StoreNotice) Line() string {
	data, _ := json.Marshal(n) // strings and an int: it cannot fail
	return StoreNoticePrefix + string(data)
}
