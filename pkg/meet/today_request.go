package meet

import (
	"bytes"
	"encoding/json"
)

// Preserve field presence. Empty, null, duplicate and case-folded fields
// must not turn a different request into a fixed read.
func (q *TodayRequest) UnmarshalJSON(raw []byte) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	if t, _ := d.Token(); t != json.Delim('{') {
		return ErrTodaySeat
	}
	var v TodayRequest
	fields := map[string]*string{"op": &v.Op, "seat": &v.Seat, "id": &v.ID, "text": &v.Text}
	for d.More() {
		k, _ := d.Token()
		key, ok := k.(string)
		dst := fields[key]
		if !ok || dst == nil {
			return ErrTodaySeat
		}
		delete(fields, key)
		value, err := d.Token()
		s, ok := value.(string)
		if err != nil || !ok {
			return ErrTodaySeat
		}
		*dst = s
	}
	if !v.Valid() || (v.IsBoardRead() && len(fields) != 3) {
		return ErrTodaySeat
	}
	*q = v
	return nil
}

func (q TodayRequest) IsBoardRead() bool { return q.Op == "sprint" || q.Op == "team" }
