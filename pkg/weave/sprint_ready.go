package weave

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/qiangli/coreutils/pkg/weavecli"
	"github.com/qiangli/yoke/pkg/src/starter"
	"github.com/spf13/cobra"
	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
)

// ReadyCard is the part of sprint board --json needed to check a delivery.
type ReadyCard struct {
	ID         int64               `json:"id"`
	Title      string              `json:"title"`
	Acceptance string              `json:"acceptance"`
	Column     string              `json:"column"`
	StoryRoots []string            `json:"story_roots"`
	Thread     []SprintThreadEntry `json:"thread"`
}

type ReadySprint struct {
	ID         int64    `json:"id"`
	Title      string   `json:"title"`
	Acceptance string   `json:"acceptance"`
	Contained  bool     `json:"contained"`
	Missing    []string `json:"missing,omitempty"`
	Command    string   `json:"command,omitempty"`
}

func tested(thread []weaveComment) bool {
	return slices.ContainsFunc(thread, func(c weaveComment) bool { return c.Kind == "tested" })
}

var (
	deliverySHA = regexp.MustCompile(`\b[0-9a-f]{7,40}\b`)
	// An id that names something else: a story, a todo, or an agent session
	// (codex-e28cfe3b). Each is a hex word the length of a short commit.
	otherID = regexp.MustCompile(`\b(?:[a-z]+-[0-9a-f]{8}\b|(?:story(?:-id)?|todo)[: ]+\s*[0-9a-f]{8,12}\b)`)
)

// Only the accepted delivery round counts. Exclude the story id, the actor, a
// todo and an agent session from the evidence: each can itself look like a
// short hash. On Sprint 964 two agent session ids and a todo id were listed
// as missing commits, so the sprint read as outside the installed build.
func acceptedCommits(thread []weaveComment) []string {
	var hashes []string
	record := func(evidence string) {
		text := otherID.ReplaceAllString(strings.ToLower(evidence), "")
		hashes = append(hashes, deliverySHA.FindAllString(text, -1)...)
	}
	for i, c := range thread {
		rest, ok := strings.CutPrefix(c.Body, c.Author+" accepted story ")
		if !ok || c.Kind != "decision" {
			continue
		}
		short, note, _ := strings.Cut(rest, ":")
		record(note)
		for j := i - 1; j >= 0; j-- {
			prev := thread[j]
			if prev.storyDeliveryBoundary(short) {
				break
			}
			if prev.Kind == kindSubmit && shortSprintStoryID(prev.StoryID) == short || prev.submitsStory(short) {
				evidence := prev.EvidenceRef
				if evidence == "" {
					_, evidence, _ = strings.Cut(prev.Body, ": ")
				}
				record(evidence)
				break
			}
		}
	}
	slices.Sort(hashes)
	return slices.Compact(hashes)
}

// Index each repository once per projection, not once per story or SHA.
// A sibling's checkout may already be newer than the installed binary.
// Use the module pins in the binary's source commit, never a working tree.
func installedHistory(root, build string) []string {
	if build == "" || deliverySHA.FindString(build) != build {
		return nil
	}
	var history []string
	add := func(dir, rev string) {
		if log, err := gitOutput(dir, "rev-list", rev, "--"); err == nil {
			history = append(history, strings.Fields(log)...)
		}
	}
	product := root
	if _, err := os.Stat(filepath.Join(root, "bashy", ".git")); err == nil {
		product = filepath.Join(root, "bashy")
		// The umbrella commit that pinned this build is its cross-repo boundary.
		log, _ := gitOutput(root, "log", "--first-parent", "--format=%H", "--raw", "--no-abbrev", "--find-object="+build, "--", "bashy")
		var pin string
		for line := range strings.SplitSeq(log, "\n") {
			fields := strings.Fields(line)
			if len(fields) == 1 {
				pin = line
			}
			if len(fields) >= 4 && fields[1] == "160000" && fields[3] == build && pin != "" {
				add(root, pin)
				break
			}
		}
	}
	add(product, build)
	raw, err := gitOutput(product, "show", build+":go.mod")
	if err == nil {
		if file, err := modfile.Parse("go.mod", []byte(raw), nil); err == nil {
			for _, dep := range file.Require {
				parts := strings.Split(dep.Mod.Path, "/")
				rev, err := module.PseudoVersionRev(dep.Mod.Version)
				if err != nil || len(parts) != 3 || parts[0] != "github.com" || !filepath.IsLocal(parts[2]) {
					continue
				}
				dir := filepath.Join(filepath.Dir(product), parts[2])
				if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
					add(dir, rev)
				}
			}
		}
	}
	slices.Sort(history)
	return history
}

// ReadySprints serves the CLI and the board from the same thread snapshot.
func ReadySprints(cards []ReadyCard) []ReadySprint {
	rows := []ReadySprint{}
	history := map[string][]string{}
	build := starter.ReleaseCommit()
	for _, c := range cards {
		if c.Column != "done" || tested(c.Thread) {
			continue
		}
		row := ReadySprint{ID: c.ID, Title: c.Title, Acceptance: c.Acceptance}
		commits := acceptedCommits(c.Thread)
		if len(commits) == 0 {
			row.Missing = []string{"no accepted commit evidence"}
		}
		roots := c.StoryRoots
		if len(roots) == 0 {
			roots = []string{"."}
		}
		for _, sha := range commits {
			found := false
			for _, root := range roots {
				if _, ok := history[root]; !ok {
					dir := storyRootIdentity(root)
					if _, ok := history[dir]; !ok {
						history[dir] = installedHistory(dir, build)
					}
					history[root] = history[dir]
				}
				revs := history[root]
				i, _ := slices.BinarySearch(revs, sha)
				if i < len(revs) && strings.HasPrefix(revs[i], sha) {
					found = true
					break
				}
			}
			if !found {
				row.Missing = append(row.Missing, sha)
			}
		}
		row.Contained = len(row.Missing) == 0
		if !row.Contained {
			row.Command = "bashy update"
		}
		rows = append(rows, row)
	}
	slices.SortFunc(rows, func(a, b ReadySprint) int { return cmp.Compare(b.ID, a.ID) })
	return rows
}

func newSprintReadyCmd() *cobra.Command {
	var flags weaveOutputFlags
	var mark bool
	const op = "sprint ready"
	cmd := &cobra.Command{Use: "ready [N --tested]", Short: "List closed sprints awaiting a test against the installed build", Args: cobra.MaximumNArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		if mark || len(args) != 0 {
			if !mark || len(args) != 1 {
				return fmt.Errorf("mark a closed sprint with bashy sprint ready N --tested")
			}
			id, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil || id <= 0 {
				return fmt.Errorf("use a positive sprint number from bashy sprint ready")
			}
			return runWeaveStoryMutate(cmd, id, op, &flags, func(s *weaveStory) (string, error) {
				if s.Column != "done" {
					return "", fmt.Errorf("sprint #%d is not closed. Choose a closed sprint from bashy sprint ready", id)
				}
				if !tested(s.Thread) {
					weaveStoryAppend(s, weaveStoryConductorName(s, ""), "tested", "Owner marked this sprint tested")
				}
				return fmt.Sprintf("sprint #%d tested", id), nil
			})
		}
		dir, err := weaveStoryDir(cmd, flags.mode(), op)
		if err != nil {
			return err
		}
		q, err := loadWeaveQueue(dir)
		if err != nil {
			return err
		}
		var cards []ReadyCard
		for _, s := range q.Stories {
			cards = append(cards, ReadyCard{s.ID, s.Title, s.Acceptance, s.Column, s.StoryRoots, s.Thread})
		}
		rows := ReadySprints(cards)
		if flags.mode() == weavecli.OutputJSON {
			return ec(emitOK(cmd.OutOrStdout(), flags.mode(), op, map[string]any{"sprints": rows}))
		}
		for _, row := range rows {
			fmt.Fprintf(cmd.OutOrStdout(), "#%d %s (contained: %t)\n  %s\n", row.ID, row.Title, row.Contained, row.Acceptance)
			if !row.Contained {
				fmt.Fprintf(cmd.OutOrStdout(), "  Missing %s · %s\n", strings.Join(row.Missing, ", "), row.Command)
			}
		}
		return nil
	}}
	cmd.Flags().BoolVar(&mark, "tested", false, "record a tested mark on the sprint thread")
	flags.attach(cmd)
	return cmd
}
