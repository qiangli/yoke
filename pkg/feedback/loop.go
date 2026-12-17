package feedback

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/decision"
	"github.com/qiangli/yoke/pkg/issue"
	"github.com/qiangli/yoke/pkg/todo"
)

type loopMeasures struct {
	ItemsIn       int     `json:"items_in"`
	Reopened      int     `json:"reopened_after_fix"`
	Closed        int     `json:"closed"`
	MedianSeconds float64 `json:"median_time_to_close_seconds"`
	Precedent     int     `json:"approvals_by_precedent"`
	Agent         int     `json:"approvals_by_agent"`
	Person        int     `json:"approvals_by_person"`
	Repeats       int     `json:"repeats_asked_of_person"`
	Refused       int     `json:"questions_refused_for_shape"`
	Unreadable    int     `json:"unreadable_rows"`
}

func (m loopMeasures) writeText(w io.Writer) error {
	_, err := fmt.Fprintf(w, "items in: %d\nreopened after fix: %d\nclosed: %d\nmedian time to close (seconds): %v\napprovals by precedent: %d\napprovals by agent: %d\napprovals by person: %d\nrepeats asked of a person: %d\nquestions refused for shape: %d\nunreadable rows: %d\n", m.ItemsIn, m.Reopened, m.Closed, m.MedianSeconds, m.Precedent, m.Agent, m.Person, m.Repeats, m.Refused, m.Unreadable)
	return err
}

// feedbackTodos returns the items of the repository store, when inside
// one, and of every owner's host store, deduped by id.
func feedbackTodos() ([]*issue.Issue, error) {
	store, _, err := todo.ResolveStore(todo.DefaultOwner, false, false, "")
	if err != nil {
		return nil, err
	}
	var items []*issue.Issue
	seen := map[string]bool{}
	add := func(rows []*issue.Issue) {
		for _, it := range rows {
			if it == nil || seen[it.ID] {
				continue
			}
			seen[it.ID] = true
			items = append(items, it)
		}
	}
	if store.Sub == todo.RepoSub {
		rows, err := store.List()
		if err != nil {
			return nil, err
		}
		add(rows)
	}
	hostRoot, err := todo.Root()
	if err != nil {
		return items, nil
	}
	// Every owner's host store lives under hostRoot; walk it as before.
	err = filepath.WalkDir(hostRoot, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			if path == hostRoot && errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		if !entry.IsDir() || path == hostRoot {
			return nil
		}
		sub, err := filepath.Rel(hostRoot, path)
		if err != nil {
			return err
		}
		// Only leaf owner directories hold items; walking every dir is
		// the existing enumeration (it also covers the nested windows
		// owner namespace). Skip dirs that contain subdirectories with
		// items to avoid double listing the same store twice: List on a
		// parent with no .md files returns nothing.
		owner := issue.Store{Root: hostRoot, Sub: sub}
		rows, err := owner.List()
		if err != nil {
			return err
		}
		add(rows)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return items, nil
}

func measureLoop(start, end time.Time) (loopMeasures, error) {
	var m loopMeasures
	inWindow := func(t time.Time) bool { return !t.Before(start) && !t.After(end) }
	items, err := feedbackTodos()
	if err != nil {
		return m, fmt.Errorf("read feedback todos: %w; run bashy todo list", err)
	}
	var durations []float64
	for _, it := range items {
		if !strings.HasPrefix(it.Origin, "feedback:") {
			continue
		}
		if inWindow(it.Created) {
			m.ItemsIn++
		}
		// Intake prepends recurrence history between the counter and the report.
		_, history, _ := strings.Cut(it.Body, "\n")
		for line := range strings.SplitSeq(history, "\n") {
			stamp, ok := strings.CutPrefix(line, "recurred after fix at ")
			if !ok {
				break
			}
			at, err := time.Parse(time.RFC3339Nano, stamp)
			if err == nil && inWindow(at) {
				m.Reopened++
			}
		}
		if it.Closed != nil && inWindow(*it.Closed) {
			m.Closed++
			if !it.Created.IsZero() && !it.Created.After(*it.Closed) {
				durations = append(durations, it.Closed.Sub(it.Created).Seconds())
			}
		}
	}
	if n := len(durations); n > 0 {
		slices.Sort(durations)
		m.MedianSeconds = (durations[(n-1)/2] + durations[n/2]) / 2
	}
	path, err := decision.Path()
	if err != nil {
		return m, fmt.Errorf("locate decision journal: %w; run BASHY_HOME=~/.bashy bashy feedback status", err)
	}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return m, nil
	}
	if err != nil {
		return m, fmt.Errorf("open decision journal: %w; run chmod u+r %q", err, path)
	}
	defer f.Close()
	if err := m.readJournal(f, inWindow); err != nil {
		return m, fmt.Errorf("read decision journal: %w; run bashy feedback status", err)
	}
	return m, nil
}

func (m *loopMeasures) readJournal(r io.Reader, inWindow func(time.Time) bool) error {
	first := make(map[string]time.Time)
	type keyedTime struct {
		key string
		at  time.Time
	}
	var people []keyedTime
	reader := bufio.NewReader(r)
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil && err != io.EOF {
			return err
		}
		if len(line) == 0 && err == io.EOF {
			break
		}
		var row decision.Record
		if json.Unmarshal(line, &row) != nil || row.At.IsZero() || row.Kind == "" {
			m.Unreadable++
			continue
		}
		if prior, ok := first[row.Key]; row.Key != "" && (!ok || row.At.Before(prior)) {
			first[row.Key] = row.At
		}
		if !inWindow(row.At) {
			continue
		}
		if row.Via == "question-refused" {
			m.Refused++
			continue
		}
		if row.Decider.Kind == "person" && row.Via != "precedent" && row.Key != "" {
			people = append(people, keyedTime{row.Key, row.At})
		}
		if row.Kind != decision.Approval {
			continue
		}
		switch {
		case row.Via == "precedent":
			m.Precedent++
		case row.Decider.Kind == "person":
			m.Person++
		case row.Decider.Kind == "agent" || row.Via == "agent" || row.Via == "acp":
			m.Agent++
		}
	}
	for _, p := range people {
		if first[p.key].Before(p.at) {
			m.Repeats++
		}
	}
	return nil
}
