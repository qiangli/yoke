package issue

import (
	"fmt"
	"strings"
	"time"
)

// AddTodo prepares and saves a todo record using the store's running sequence.
// The prepare hook may fill metadata before the single save.
func AddTodo(st *Store, it *Issue, prepare func(*Issue)) (*Issue, error) {
	if strings.TrimSpace(it.Title) == "" {
		return nil, fmt.Errorf("a title is required")
	}
	it.Seq = 1
	if max, err := st.MaxSeq(); err == nil {
		it.Seq = max + 1
	}
	it.ID = NewID()
	it.Kind = KindTask
	it.Created = time.Now().UTC()
	if prepare != nil {
		prepare(it)
	}
	if _, err := st.Save(it); err != nil {
		return nil, err
	}
	return it, nil
}

// MaxSeq returns the highest running number assigned in the store.
func (s *Store) MaxSeq() (int, error) {
	items, err := s.List()
	if err != nil {
		return 0, err
	}
	highest := 0
	for _, it := range items {
		highest = max(highest, it.Seq)
	}
	return highest, nil
}
