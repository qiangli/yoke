package kbmemory

import (
	"context"
	"crypto/sha256"
	"encoding/base32"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/ctty"
	"github.com/qiangli/yoke/pkg/dbdoc"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/kb"
	"github.com/qiangli/yoke/pkg/kblife"
	"github.com/qiangli/yoke/pkg/principal"
	"github.com/spf13/cobra"
)

// Only the storage spelling is encoded. dbdoc names allow 63 lowercase
// characters, while an agent's permanent id may contain punctuation.
func memberCollection(id string) string {
	digest := sha256.Sum256([]byte(id))
	return "member_" + strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(digest[:]))
}

const clearID = "member-clear"

type memberView struct {
	Member     string            `json:"member_id"`
	Collection string            `json:"collection"`
	Marker     *kblife.Tombstone `json:"clear,omitempty"`
	Records    []Record          `json:"records,omitempty"`
}

// Never take confirmation from command input, MCP, environment or --yes.
func confirmMemory(action, target, id string) error {
	if principal.ResolveCaller().IsAgent() {
		return fmt.Errorf("only the owner can %s memory, ask the owner to confirm on their device", action)
	}
	answer, err := ctty.Ask(ctty.ChannelTTY, ctty.Request{Title: "Member memory", Frame: fmt.Sprintf("Member %q in %q", id, target), Prompt: "Type " + action + " to confirm this memory change.", Timeout: time.Minute})
	if err != nil {
		return fmt.Errorf("confirm on the owner's device: %w", err)
	}
	if string(answer) != action {
		return fmt.Errorf("memory change declined")
	}
	return nil
}

func memberMemory(ctx context.Context, cat *fleet.Catalog, req Request, name, action string, confirm func(string, string, string) error) (memberView, error) {
	var view memberView
	a, ok := cat.Agent(name)
	if !ok || a.ID == "" {
		return view, invalid("name one registered member")
	}
	view.Member = a.ID
	view.Collection = memberCollection(a.ID)
	req.Verb = "select"
	target, err := parseTarget(req)
	if err != nil {
		return view, err
	}
	put := func(id string, value any, rev int64) error {
		data, err := json.Marshal(value)
		if err != nil {
			return err
		}
		in := dbdoc.Input{Collection: view.Collection, ID: id, Doc: data, IfAbsent: rev == 0}
		if rev != 0 {
			in.IfRevision = &rev
		}
		_, err = docOp(ctx, req, target, dbdoc.OpPut, in, false)
		if err == nil || rev != 0 || fail(Envelope{}, err).Error.Code != "not_found" {
			return err
		}
		// Allocate on the first approved write, including an empty clear.
		_, err = docOp(ctx, req, target, dbdoc.OpCollectionCreate, dbdoc.Input{Collection: view.Collection}, true)
		if err != nil && fail(Envelope{}, err).Error.Code != "exists" {
			return err
		}
		_, err = docOp(ctx, req, target, dbdoc.OpPut, in, false)
		return err
	}
	if action != "add" && req.Body != nil {
		return view, invalid("--body applies only to add")
	}
	switch action {
	case "init":
		_, err = docOp(ctx, req, target, dbdoc.OpCollectionCreate, dbdoc.Input{Collection: view.Collection}, true)
		return view, err
	case "add":
		if req.Body == nil {
			return view, invalid("add requires --body")
		}
		if err := checkBody(*req.Body); err != nil {
			return view, err
		}
		id, err := newID()
		if err != nil {
			return view, err
		}
		now := clock().UTC().Format(time.RFC3339Nano)
		r := Record{ID: id, Form: kb.FormNote, Type: kb.TypeLesson, Body: *req.Body, Tags: []string{}, Status: kb.StatusCandidate, Created: now, Updated: now, Source: Source{Tool: kb.ToolID(), Host: kb.HostID(), Episode: kb.EpisodeID()}}
		if err := put(id, r, 0); err != nil {
			return view, err
		}
		view.Records = []Record{r}
		return view, nil
	case "recall", "clear", "undo":
	default:
		return view, invalid("use init, add, recall, clear or undo")
	}
	// Read the marker and records in one snapshot. Never expose a partial
	// page whose omitted records could include the visibility boundary.
	out, err := catOp(ctx, RetrieveQuery{Session: req.Session}, target, dbdoc.OpFind, dbdoc.Input{Collection: view.Collection, Limit: dbdoc.MaxLimit, MaxBytes: MaxSyncBytes})
	var page struct {
		Documents []dbdoc.Document `json:"documents"`
	}
	if err != nil {
		if fail(Envelope{}, err).Error.Code != "not_found" {
			return view, err
		}
		// Distinguish an empty logical collection from a nonexistent target.
		if _, probe := catOp(ctx, RetrieveQuery{Session: req.Session}, target, dbdoc.OpCollectionList, dbdoc.Input{Limit: 1}); probe != nil {
			return view, probe
		}
	} else {
		if err := completePage(out, "member memory"); err != nil {
			return view, err
		}
		if err := decode(out.Result, &page); err != nil {
			return view, err
		}
	}
	var rev int64
	for _, d := range page.Documents {
		if d.ID != clearID {
			continue
		}
		var marker struct {
			Clear *kblife.Tombstone `json:"clear"`
		}
		if err := json.Unmarshal(d.Doc, &marker); err != nil {
			return view, err
		}
		rev, view.Marker = d.Revision, marker.Clear
	}
	if action != "recall" {
		if action == "undo" && view.Marker == nil {
			return view, invalid("member memory has no active clear")
		}
		if err := confirm(action, req.Target, a.ID); err != nil {
			return view, err
		}
		view.Marker = nil
		if action == "clear" {
			marker, err := kblife.NewTombstone(a.ID, "owner soft clear", "owner", kb.EpisodeID(), clock().UTC())
			if err != nil {
				return view, err
			}
			view.Marker = &marker
		}
		return view, put(clearID, map[string]any{"clear": view.Marker}, rev)
	}
	now := clock().UTC()
	for _, d := range page.Documents {
		if d.ID == clearID {
			continue
		}
		var r Record
		if err := json.Unmarshal(d.Doc, &r); err != nil {
			return view, err
		}
		created, err := time.Parse(time.RFC3339Nano, r.Created)
		if err != nil {
			return view, err
		}
		if view.Marker != nil && !created.After(view.Marker.At) || !kblife.Visible(r.State(now)) {
			continue
		}
		view.Records = append(view.Records, r)
	}
	return view, nil
}

func memberCmd(dir string) *cobra.Command {
	var body, session string
	cmd := &cobra.Command{Use: "member NAME init|add|recall|clear|undo TARGET", Short: "Use a member's collection in an existing document database",
		Long: "Use a dedicated document target for team memory. The first add creates the member collection. Clear and undo require the owner at the terminal. A database with member collections is backed up with db backup, since kb memory maintain handles only single-collection databases.", Args: cobra.ExactArgs(3), RunE: func(cmd *cobra.Command, args []string) error {
			req := Request{Target: args[2], Session: session, Dir: dir}
			if cmd.Flags().Changed("body") {
				req.Body = &body
			}
			result, err := memberMemory(cmd.Context(), fleet.New(), req, args[0], args[1], confirmMemory)
			if err != nil {
				return err
			}
			return json.NewEncoder(cmd.OutOrStdout()).Encode(result)
		}}
	cmd.Flags().StringVar(&body, "body", "", "Note to add")
	cmd.Flags().StringVar(&session, "session", "", "Owner session for the database")
	return cmd
}
