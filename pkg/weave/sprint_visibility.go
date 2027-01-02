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

// SprintMark is one sprint's mark. Repo is the story store (a checkout's
// root) whose stories are public with the sprint; stories from another
// repository stay private until marked themselves.
type SprintMark struct {
	Mark string `json:"mark"`
	UUID string `json:"uuid,omitempty"`
	Repo string `json:"repo,omitempty"`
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

// SprintPublic reports a sprint marked public. uuid is the card's; a mark
// recorded for another card of the same number does not count.
func (v *SprintVisibility) SprintPublic(id int64, uuid string) bool {
	if v == nil || id <= 0 {
		return false
	}
	m, ok := v.Sprints[strconv.FormatInt(id, 10)]
	return ok && m.Mark == VisibilityPublic && (m.UUID == "" || uuid == "" || m.UUID == uuid)
}

// storyMark is the story's own mark, "" when it has none. A mark is recorded
// under the id the person gave, which may be the short form.
func (v *SprintVisibility) storyMark(id string) string {
	if v == nil || id == "" {
		return ""
	}
	if m, ok := v.Stories[id]; ok {
		return m
	}
	for key, m := range v.Stories {
		if len(key) >= 8 && strings.HasPrefix(id, key) {
			return m
		}
	}
	return ""
}

// StoryPublic is the rule for one story. root is the checkout its store is
// in, "" when not known.
//
//   - a story of a sprint that is not public is private, whatever its mark;
//   - its own mark decides next;
//   - unmarked, it is public only when it lives in the sprint's public
//     repository;
//   - a story of no sprint is public only when marked.
func (v *SprintVisibility) StoryPublic(id string, sprint int64, sprintUUID, root string) bool {
	if v == nil {
		return false
	}
	mark := v.storyMark(id)
	if sprint == 0 {
		return mark == VisibilityPublic
	}
	if !v.SprintPublic(sprint, sprintUUID) {
		return false
	}
	switch mark {
	case VisibilityPublic:
		return true
	case "":
		repo := v.Sprints[strconv.FormatInt(sprint, 10)].Repo
		return repo != "" && root != "" && sameStoryRoot(repo, root)
	}
	return false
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
	var story, repo, redact string
	var jsonOut bool
	cmd := &cobra.Command{
		Use:   "visibility [N] [public|private]",
		Short: "Mark a sprint or a story public or private for the \"Show private\" switch",
		Long: `Mark a sprint or a story public or private.

The Sprint and Team pages have a switch "Show private". Off, they leave out
every sprint and story that is not public; ` + "`bashy sprint board --public-only`" + `
does the same for the command. It is a view for recording and showing, NOT
an access right: whoever may read the page may turn the switch on.

Unknown is private. A story of a private sprint is private. A story can be
private in a public sprint. A story is public with its sprint only when it
lives in the sprint's public repository (--repo, by default the sprint's
only story store); one from another repository is private until marked.

  bashy sprint visibility                      list the marks
  bashy sprint visibility 12 public            sprint 12, stories of its store
  bashy sprint visibility 12 public --repo DIR the repository whose stories follow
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
					line := "sprint #" + id + "  " + m.Mark
					if m.Repo != "" {
						line += "  stories of " + m.Repo
					}
					fmt.Fprintln(out, line)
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
					for _, root := range append([]string{""}, card.StoryRoots...) {
						if v.StoryPublic(story, id, card.UUID, root) {
							mark = VisibilityPublic
						}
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
				if repo != "" {
					return fmt.Errorf("--repo goes with a sprint, not with --story")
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
			if repo != "" && mark == VisibilityPrivate {
				return fmt.Errorf("--repo goes with public")
			}
			if mark == VisibilityPublic {
				if repo == "" && len(card.StoryRoots) == 1 {
					repo = card.StoryRoots[0]
				}
				if repo != "" {
					if repo, err = filepath.Abs(repo); err != nil {
						return err
					}
				}
			}
			if err := writeSprintVisibility(func(v *SprintVisibility) error {
				if v.Sprints == nil {
					v.Sprints = map[string]SprintMark{}
				}
				v.Sprints[strconv.FormatInt(id, 10)] = SprintMark{Mark: mark, UUID: card.UUID, Repo: repo}
				return nil
			}); err != nil {
				return err
			}
			fmt.Fprintf(out, "sprint #%d: %s\n", id, mark)
			if mark == VisibilityPublic {
				if repo != "" {
					fmt.Fprintln(out, "its stories in", repo, "are public; others stay private until marked")
				} else {
					fmt.Fprintf(out, "no public repository is set, so each story stays private until marked: bashy sprint visibility %d --story ID public, or --repo DIR\n", id)
				}
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&story, "story", "", "mark this story of the sprint instead of the sprint")
	cmd.Flags().StringVar(&repo, "repo", "", "with public: the checkout whose stories are public with the sprint")
	cmd.Flags().StringVar(&redact, "redact", "", "a word (computer, account) to leave out with private items hidden")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "print the record as JSON")
	return cmd
}
