package weave

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/coreutils/pkg/lockfile"
	"github.com/spf13/cobra"
)

// Public and private sprints and stories.
//
// The owner records demo videos of the real Sprint and Team pages. A mark says
// which sprints and stories may be seen there; "Show private" off leaves the
// rest out. It is a VIEW for the owner, never an access right: whoever may
// read the page may turn the switch on.
//
// The marks are a record of their own, visibility.json beside the sprint
// store, and not a field of the card or of a story's file. A card is written
// back whole by every program that edits it, and an older program does not
// know a new field: the mark would be lost on its next write. Nothing but
// `sprint visibility` writes this file.
//
// Unknown is private: no record, an unreadable record, a mark for another
// sprint of the same number, a word that is neither "public" nor "private".

const sprintVisibilitySchema = "bashy-sprint-visibility-v1"

const (
	VisibilityPublic  = "public"
	VisibilityPrivate = "private"
)

// SprintMark is one sprint's mark, for the card with this uuid. It says
// nothing about the sprint's stories: each story needs its own mark.
type SprintMark struct {
	Mark string `json:"mark"`
	UUID string `json:"uuid,omitempty"`
}

// SprintVisibility is the whole record.
type SprintVisibility struct {
	SchemaVersion string                `json:"schema_version"`
	Sprints       map[string]SprintMark `json:"sprints,omitempty"`
	Stories       map[string]string     `json:"stories,omitempty"`
	// Redact are words the owner wants left out with the switch off, beside
	// this computer's name and account: other computers, other accounts.
	Redact []string `json:"redact,omitempty"`
}

func sprintVisibilityPath() (string, error) {
	dir, err := sprintStoreDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "visibility.json"), nil
}

// LoadSprintVisibility reads the marks. A missing record is an empty one; an
// unreadable one is returned empty WITH the error, so a reader that goes on
// shows nothing private.
func LoadSprintVisibility() (*SprintVisibility, error) {
	v := &SprintVisibility{SchemaVersion: sprintVisibilitySchema}
	path, err := sprintVisibilityPath()
	if err != nil {
		return v, err
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return v, nil
	}
	if err != nil {
		return v, err
	}
	var got SprintVisibility
	if err := json.Unmarshal(raw, &got); err != nil {
		return v, fmt.Errorf("reading %s: %w", filepath.Base(path), err)
	}
	if got.SchemaVersion != sprintVisibilitySchema {
		return v, fmt.Errorf("%s has schema %q, want %q", filepath.Base(path), got.SchemaVersion, sprintVisibilitySchema)
	}
	return &got, nil
}

// SprintPublic reports a sprint marked public. uuid is the card's: the number
// alone proves nothing, so a mark for another card of the same number, a mark
// without a uuid and a caller that does not know the card's uuid all get no.
func (v *SprintVisibility) SprintPublic(id int64, uuid string) bool {
	if v == nil || id <= 0 || uuid == "" {
		return false
	}
	m, ok := v.Sprints[strconv.FormatInt(id, 10)]
	return ok && m.Mark == VisibilityPublic && m.UUID == uuid
}

// SprintUUIDs reads the uuid of every card in the sprint store, by number:
// what a reader that holds only a sprint's number needs to ask SprintPublic.
// An unreadable store gives none, so nothing is public.
func SprintUUIDs() map[int64]string {
	out := map[int64]string{}
	dir, err := sprintStoreDir()
	if err != nil {
		return out
	}
	q, err := loadStoredBriefBoard(dir)
	if err != nil {
		return out
	}
	for _, s := range q.Stories {
		out[s.ID] = s.UUID
	}
	return out
}

// storyMark is the story's own mark, "" when it has none. A mark is recorded
// under the id the person gave, which may be the short form.
func (v *SprintVisibility) storyMark(id string) string {
	if v == nil || id == "" {
		return ""
	}
	// Explicit private wins over a second mark under another length of the id.
	found := ""
	for key, m := range v.Stories {
		if key == id || len(key) >= 8 && strings.HasPrefix(id, key) {
			if m == VisibilityPrivate {
				return m
			}
			found = m
		}
	}
	return found
}

// StoryPublic is the rule for one story: it needs its own public mark AND,
// when it is in a sprint, a public sprint. A story without a mark is private,
// also in a public sprint and whatever repository it lives in.
func (v *SprintVisibility) StoryPublic(id string, sprint int64, sprintUUID string) bool {
	if v == nil || v.storyMark(id) != VisibilityPublic {
		return false
	}
	return sprint == 0 || v.SprintPublic(sprint, sprintUUID)
}

// writeSprintVisibility changes the record under a lock and replaces the file
// in one step, so two writers cannot lose each other's mark.
func writeSprintVisibility(change func(*SprintVisibility) error) error {
	path, err := sprintVisibilityPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	lock, err := lockfile.AcquireWithin(path+".lock", 5*time.Second, lockfile.Holder{Name: "sprint-visibility", Intent: "mark"})
	if err != nil {
		return fmt.Errorf("the visibility record is busy: %w; try again", err)
	}
	defer lock.Release()
	v, err := LoadSprintVisibility()
	if err != nil {
		return fmt.Errorf("%w; repair or remove %s", err, path)
	}
	if err := change(v); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func newSprintVisibilityCmd() *cobra.Command {
	var story, redact string
	var jsonOut, withStories bool
	cmd := &cobra.Command{
		Use:   "visibility [N] [public|private]",
		Short: "Mark a sprint or a story public or private for the \"Show private\" switch",
		Long: `Mark a sprint or a story public or private.

The Sprint and Team pages have a switch "Show private". Off, they leave out
every sprint and story that is not public; ` + "`bashy sprint board --public-only`" + `
does the same for the command. It is a view for recording and showing, NOT
an access right: whoever may read the page may turn the switch on.

Unknown is private. A story of a private sprint is private. A story without
a mark of its own is private, also in a public sprint: marking the sprint
shows its title, status and goal and none of its stories. --with-stories
marks the stories the sprint has at this moment, prints them, and leaves
out the ones marked private; a story added later is private until marked.

  bashy sprint visibility                      list the marks
  bashy sprint visibility 12 public            sprint 12 alone, no story
  bashy sprint visibility 12 public --with-stories   and its stories of now
  bashy sprint visibility 12 private
  bashy sprint visibility 12 --story ID private
  bashy sprint visibility --redact WORD        a name to leave out as well

The mark is a local record of this computer (visibility.json in the sprint
store). It changes nothing on the card or the story.`,
		Args: cobra.MaximumNArgs(2), SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			out := cmd.OutOrStdout()
			if redact != "" {
				word := strings.TrimSpace(redact)
				if len(args) > 0 || story != "" || len(word) < 3 {
					return fmt.Errorf("--redact takes one word of three letters or more and nothing else")
				}
				if err := writeSprintVisibility(func(v *SprintVisibility) error {
					for _, w := range v.Redact {
						if strings.EqualFold(w, word) {
							return nil
						}
					}
					v.Redact = append(v.Redact, word)
					return nil
				}); err != nil {
					return err
				}
				fmt.Fprintln(out, "left out with private items hidden:", word)
				return nil
			}
			if len(args) == 0 {
				if story != "" {
					return fmt.Errorf("give the sprint number: bashy sprint visibility N --story %s public|private", story)
				}
				v, err := LoadSprintVisibility()
				if err != nil {
					return err
				}
				if jsonOut {
					enc := json.NewEncoder(out)
					enc.SetIndent("", "  ")
					return enc.Encode(v)
				}
				if len(v.Sprints)+len(v.Stories) == 0 {
					fmt.Fprintln(out, "no marks: every sprint and story is private")
				}
				ids := make([]string, 0, len(v.Sprints))
				for id := range v.Sprints {
					ids = append(ids, id)
				}
				sort.Slice(ids, func(i, j int) bool {
					a, _ := strconv.Atoi(ids[i])
					b, _ := strconv.Atoi(ids[j])
					return a < b
				})
				for _, id := range ids {
					m := v.Sprints[id]
					fmt.Fprintln(out, "sprint #"+id+"  "+m.Mark)
				}
				stories := make([]string, 0, len(v.Stories))
				for id := range v.Stories {
					stories = append(stories, id)
				}
				sort.Strings(stories)
				for _, id := range stories {
					fmt.Fprintln(out, "story "+id+"  "+v.Stories[id])
				}
				return nil
			}
			id, err := strconv.ParseInt(strings.TrimPrefix(args[0], "#"), 10, 64)
			if err != nil || id <= 0 {
				return fmt.Errorf("%q is not a sprint number; bashy sprint visibility N public|private", args[0])
			}
			dir, err := sprintStoreDir()
			if err != nil {
				return err
			}
			q, err := loadStoredBriefBoard(dir)
			if err != nil {
				return err
			}
			var card *weaveStory
			for _, s := range q.Stories {
				if s.ID == id {
					card = s
				}
			}
			if card == nil {
				return fmt.Errorf("no sprint #%d; see bashy sprint list", id)
			}
			if len(args) == 1 {
				v, err := LoadSprintVisibility()
				if err != nil {
					return err
				}
				if story != "" {
					mark := VisibilityPrivate
					if v.StoryPublic(strings.ToLower(strings.TrimSpace(story)), id, card.UUID) {
						mark = VisibilityPublic
					}
					fmt.Fprintf(out, "story %s of sprint #%d: %s\n", story, id, mark)
					return nil
				}
				mark := VisibilityPrivate
				if v.SprintPublic(id, card.UUID) {
					mark = VisibilityPublic
				}
				fmt.Fprintf(out, "sprint #%d: %s\n", id, mark)
				return nil
			}
			mark := strings.ToLower(args[1])
			if mark != VisibilityPublic && mark != VisibilityPrivate {
				return fmt.Errorf("%q is neither public nor private", args[1])
			}
			if story != "" {
				story = strings.ToLower(strings.TrimSpace(story))
				if len(story) < 8 {
					return fmt.Errorf("give at least 8 characters of the story id")
				}
				if withStories {
					return fmt.Errorf("--with-stories goes with a sprint, not with --story")
				}
				if err := writeSprintVisibility(func(v *SprintVisibility) error {
					if v.Stories == nil {
						v.Stories = map[string]string{}
					}
					v.Stories[story] = mark
					return nil
				}); err != nil {
					return err
				}
				fmt.Fprintf(out, "story %s: %s\n", story, mark)
				if mark == VisibilityPublic {
					if v, _ := LoadSprintVisibility(); !v.SprintPublic(id, card.UUID) {
						fmt.Fprintf(out, "sprint #%d is private, so the story stays hidden; bashy sprint visibility %d public\n", id, id)
					}
				}
				return nil
			}
			if withStories && mark != VisibilityPublic {
				return fmt.Errorf("--with-stories goes with public")
			}
			if card.UUID == "" {
				return fmt.Errorf("sprint #%d has no uuid on its card, so a mark could not be tied to it", id)
			}
			// The stories of this moment, read before anything is written.
			var now []sprintStoryState
			if withStories {
				if now, err = loadSprintStories(card); err != nil {
					return err
				}
			}
			var marked, kept []sprintStoryState
			if err := writeSprintVisibility(func(v *SprintVisibility) error {
				if v.Sprints == nil {
					v.Sprints = map[string]SprintMark{}
				}
				v.Sprints[strconv.FormatInt(id, 10)] = SprintMark{Mark: mark, UUID: card.UUID}
				for _, st := range now {
					// Explicit private wins.
					if v.storyMark(st.Ref.ID) == VisibilityPrivate {
						kept = append(kept, st)
						continue
					}
					if v.Stories == nil {
						v.Stories = map[string]string{}
					}
					v.Stories[st.Ref.ID] = VisibilityPublic
					marked = append(marked, st)
				}
				return nil
			}); err != nil {
				return err
			}
			fmt.Fprintf(out, "sprint #%d: %s\n", id, mark)
			if mark != VisibilityPublic {
				return nil
			}
			if !withStories {
				fmt.Fprintf(out, "its stories stay private until marked: bashy sprint visibility %d --story ID public, or --with-stories for the ones it has now\n", id)
				return nil
			}
			for _, st := range marked {
				fmt.Fprintf(out, "story %s: public  %s\n", st.Ref.ID, st.Title)
			}
			for _, st := range kept {
				fmt.Fprintf(out, "story %s: stays private (marked private)  %s\n", st.Ref.ID, st.Title)
			}
			fmt.Fprintf(out, "%d stories marked public; a story added later is private until marked\n", len(marked))
			return nil
		},
	}
	cmd.Flags().StringVar(&story, "story", "", "mark this story of the sprint instead of the sprint")
	cmd.Flags().BoolVar(&withStories, "with-stories", false, "with public: also mark the stories the sprint has now (never later ones)")
	cmd.Flags().StringVar(&redact, "redact", "", "a word (computer, account) to leave out with private items hidden")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "print the record as JSON")
	return cmd
}
