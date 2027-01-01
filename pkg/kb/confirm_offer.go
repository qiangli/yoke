package kb

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/kblife"
)

// ConfirmStore pairs a store with the ring label used to render its confirm
// command ("repo" | "host" | "agent" | "dir").
type ConfirmStore struct {
	Ring  string
	Store *Store
}

// ConfirmCandidate is one live, unconfirmed, non-rule kb page that was opened
// and helped during a story and has not yet been offered for confirmation at
// its current text.
type ConfirmCandidate struct {
	Store       *Store
	Ring        string
	Page        *Page
	Opens       int
	LastOpen    time.Time
	ConfirmCmd  string
	ContentHash string
}

// StoryConfirmOptions configures the one-time end-of-story confirmation offer
// (story c6bc7a418b40, part 2).
type StoryConfirmOptions struct {
	StoryID string
	// Since bounds opens to this story's lifetime (e.g. story Created time).
	// Zero considers all opens in reads.jsonl.
	Since time.Time
	// RepoDir is the repository root holding docs/kb (optional).
	RepoDir string
	// HostDir overrides DefaultDir() when non-empty; "-" skips the host store.
	HostDir string
	// Stores, when non-empty, replaces RepoDir/HostDir auto-discovery.
	Stores []ConfirmStore
	// Interactive enables reading a yes/no or slug selection from In when
	// PersonCheck passes. Non-interactive runs only print the offer once and
	// never confirm anything automatically.
	Interactive bool
	In          io.Reader
	Out         io.Writer
	Err         io.Writer
	// Now is injectable for deterministic tests; zero uses time.Now().
	Now time.Time
}

// StoryConfirmResult summarizes what OfferStoryConfirm offered and (only under
// an explicit interactive confirmation from a proven person) confirmed.
type StoryConfirmResult struct {
	Offered   []ConfirmCandidate
	Confirmed []string
	PersonOK  bool
}

// IsInteractiveInput reports whether r is an interactive terminal suitable for
// a one-shot confirmation prompt. Injectable for deterministic tests.
var IsInteractiveInput = defaultIsInteractiveInput

func defaultIsInteractiveInput(r io.Reader) bool {
	f, ok := r.(*os.File)
	if !ok || f == nil {
		return false
	}
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	return fi.Mode()&os.ModeCharDevice != 0
}

func resolveConfirmStores(opts StoryConfirmOptions) []ConfirmStore {
	if len(opts.Stores) > 0 {
		return opts.Stores
	}
	seen := map[string]bool{}
	var out []ConfirmStore
	add := func(ring, dir string, open func(string) *Store) {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			return
		}
		clean := filepath.Clean(dir)
		if abs, err := filepath.Abs(clean); err == nil {
			clean = abs
		}
		if seen[clean] {
			return
		}
		if _, err := os.Stat(filepath.Join(clean, "reads.jsonl")); err != nil {
			return
		}
		seen[clean] = true
		out = append(out, ConfirmStore{Ring: ring, Store: open(clean)})
	}
	if root := strings.TrimSpace(opts.RepoDir); root != "" {
		add("repo", filepath.Join(root, RepoSub), OpenRepo)
	}
	if opts.HostDir != "-" {
		host := strings.TrimSpace(opts.HostDir)
		if host == "" {
			host = DefaultDir()
		}
		add("host", host, Open)
	}
	if agentDir := AgentRingDir(); agentDir != "" {
		add("agent", agentDir, func(d string) *Store { return OpenAgentRing(d, ToolID()) })
	}
	return out
}

func confirmCommandFor(ring string, store *Store, slug string) string {
	switch ring {
	case "repo":
		return fmt.Sprintf("bashy kb confirm %s", slug)
	case "host":
		return fmt.Sprintf("bashy kb --user confirm %s", slug)
	case "agent":
		return fmt.Sprintf("bashy kb --ring agent confirm %s", slug)
	default:
		if store != nil && store.Dir() != "" {
			return fmt.Sprintf("bashy kb --dir %q confirm %s", store.Dir(), slug)
		}
		return fmt.Sprintf("bashy kb confirm %s", slug)
	}
}

// CollectConfirmCandidates reads reads.jsonl across the story's stores and
// returns live, unconfirmed, non-rule pages that were opened and helped during
// the story and have not yet been offered at their current text.
func CollectConfirmCandidates(opts StoryConfirmOptions) []ConfirmCandidate {
	now := opts.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	storyID := strings.TrimSpace(opts.StoryID)
	stores := resolveConfirmStores(opts)
	var out []ConfirmCandidate

	for _, cs := range stores {
		if cs.Store == nil {
			continue
		}
		recs := cs.Store.readUseRecords()
		if len(recs) == 0 {
			continue
		}

		type openStats struct {
			opens    int
			lastOpen time.Time
			unhelped bool
		}
		opened := map[string]*openStats{}
		offeredStory := map[string]bool{}
		offeredHash := map[string]map[string]bool{}
		offeredUntypedAt := map[string]time.Time{}

		matchesStory := func(r useRecord) bool {
			if storyID != "" && r.Story != "" {
				return r.Story == storyID
			}
			if !opts.Since.IsZero() && !r.At.IsZero() && r.At.Before(opts.Since) {
				return false
			}
			return true
		}

		for _, r := range recs {
			if r.Slug == "" {
				continue
			}
			switch {
			case r.Op == "offer":
				if storyID != "" && r.Story == storyID {
					offeredStory[r.Slug] = true
				}
				if r.Hash != "" {
					if offeredHash[r.Slug] == nil {
						offeredHash[r.Slug] = map[string]bool{}
					}
					offeredHash[r.Slug][r.Hash] = true
				} else if r.At.After(offeredUntypedAt[r.Slug]) {
					offeredUntypedAt[r.Slug] = r.At
				}
			case r.Op == "feedback":
				if !matchesStory(r) {
					continue
				}
				if r.Helped != nil && !*r.Helped {
					st := opened[r.Slug]
					if st == nil {
						st = &openStats{}
						opened[r.Slug] = st
					}
					st.unhelped = true
				}
			case isOpenOp(r.Op):
				if !matchesStory(r) {
					continue
				}
				st := opened[r.Slug]
				if st == nil {
					st = &openStats{}
					opened[r.Slug] = st
				}
				if r.Helped != nil && !*r.Helped {
					st.unhelped = true
					continue
				}
				st.opens++
				if r.At.After(st.lastOpen) {
					st.lastOpen = r.At
				}
			}
		}

		slugs := make([]string, 0, len(opened))
		for slug, st := range opened {
			if st.opens > 0 && !st.unhelped {
				slugs = append(slugs, slug)
			}
		}
		sort.Strings(slugs)

		for _, slug := range slugs {
			if offeredStory[slug] {
				continue
			}
			p, err := cs.Store.Load(slug)
			if err != nil || p == nil {
				continue
			}
			if IsApprovalRule(p) {
				continue
			}
			tomb, _ := cs.Store.Tombstone(slug)
			if p.Status == StatusSuperseded || PageState(p, tomb, now) != kblife.StateValid {
				continue
			}
			if Confirmed(p) {
				continue
			}
			hash := ConfirmEvidence(p)
			if offeredHash[slug][hash] {
				continue
			}
			if !offeredUntypedAt[slug].IsZero() && !opened[slug].lastOpen.After(offeredUntypedAt[slug]) {
				continue
			}
			out = append(out, ConfirmCandidate{
				Store:       cs.Store,
				Ring:        cs.Ring,
				Page:        p,
				Opens:       opened[slug].opens,
				LastOpen:    opened[slug].lastOpen,
				ConfirmCmd:  confirmCommandFor(cs.Ring, cs.Store, p.Slug),
				ContentHash: hash,
			})
		}
	}
	return out
}

// OfferStoryConfirm offers once to confirm kb pages that were opened and
// helped during a completed story. Nothing is ever confirmed automatically,
// and only a proven person's explicit confirmation counts as a person's
// (enforced via ConfirmPage -> PersonCheck).
func OfferStoryConfirm(opts StoryConfirmOptions) StoryConfirmResult {
	cands := CollectConfirmCandidates(opts)
	if len(cands) == 0 {
		return StoryConfirmResult{}
	}
	out := opts.Out
	if out == nil {
		out = io.Discard
	}
	errOut := opts.Err
	if errOut == nil {
		errOut = io.Discard
	}

	// Mark offered once before prompting so declining, EOF, or non-interactive
	// completion never repeats the same offer.
	for _, c := range cands {
		c.Store.RecordConfirmOffer(c.Page.Slug, opts.StoryID, c.ContentHash)
	}

	personOK := PersonCheck() == nil
	res := StoryConfirmResult{
		Offered:  cands,
		PersonOK: personOK,
	}

	fmt.Fprintln(out, "kb pages opened and helped in this story (unconfirmed):")
	for _, c := range cands {
		title := strings.TrimSpace(c.Page.Title)
		if title == "" {
			title = c.Page.Slug
		}
		fmt.Fprintf(out, "  - %s [%s, %s] — %s\n", c.Page.Slug, c.Ring, OriginOf(c.Page), title)
		fmt.Fprintf(out, "    confirm: %s\n", c.ConfirmCmd)
	}

	if !personOK {
		fmt.Fprintln(out, "  (not confirmed automatically; only a person can confirm a kb page — run the command above in a plain terminal)")
		return res
	}
	if !opts.Interactive || opts.In == nil {
		fmt.Fprintln(out, "  (nothing confirmed automatically; run the command above to confirm)")
		return res
	}

	if len(cands) == 1 {
		fmt.Fprintf(out, "Confirm kb page %q as a person? [y/N]: ", cands[0].Page.Slug)
	} else {
		slugs := make([]string, len(cands))
		for i, c := range cands {
			slugs[i] = c.Page.Slug
		}
		fmt.Fprintf(out, "Confirm kb pages (%s) as a person? [y=all / slugs / N=none]: ", strings.Join(slugs, ", "))
	}

	sc := bufio.NewScanner(opts.In)
	if !sc.Scan() {
		return res
	}
	selected := parseConfirmSelection(sc.Text(), cands)
	for _, c := range selected {
		asOf := opts.Now
		if asOf.IsZero() {
			asOf = time.Now().UTC()
		}
		p, err := confirmOfferedCandidate(c, asOf)
		if err != nil {
			var skip *confirmSkipError
			if errors.As(err, &skip) {
				fmt.Fprintf(out, "%s\n", skip.Error())
			} else {
				fmt.Fprintf(errOut, "%v\n", err)
			}
			continue
		}
		res.Confirmed = append(res.Confirmed, p.Slug)
		fmt.Fprintf(out, "confirmed %s\n", p.Slug)
	}
	return res
}

type confirmSkipError struct {
	msg string
}

func (e *confirmSkipError) Error() string { return e.msg }

// confirmOfferedCandidate confirms c only for the text that was shown.
func confirmOfferedCandidate(c ConfirmCandidate, asOf time.Time) (*Page, error) {
	if c.Store == nil || c.Page == nil {
		return nil, errors.New("kb: missing confirmation candidate")
	}
	slug := c.Page.Slug
	if err := PersonCheck(); err != nil {
		return nil, fmt.Errorf("kb: confirm %s: %w", slug, err)
	}
	if strings.TrimSpace(c.ContentHash) == "" {
		return nil, &confirmSkipError{msg: fmt.Sprintf("%s was not confirmed: no digest was recorded for the shown text.", slug)}
	}
	lock, err := c.Store.writeLock("confirm " + slug)
	if err != nil {
		return nil, fmt.Errorf("kb: confirm %s: %w", slug, err)
	}
	defer lock.Release()

	p, err := c.Store.Load(slug)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, &confirmSkipError{msg: fmt.Sprintf("%s was not confirmed: the page was removed.", slug)}
		}
		return nil, fmt.Errorf("kb: confirm %s: %w", slug, err)
	}
	if IsApprovalRule(p) {
		return nil, &confirmSkipError{msg: fmt.Sprintf("%s was not confirmed: the page is now an approval rule.", slug)}
	}
	tomb, err := c.Store.Tombstone(slug)
	if err != nil {
		return nil, fmt.Errorf("kb: confirm %s: %w", slug, err)
	}
	if p.Status == StatusSuperseded || PageState(p, tomb, asOf) != kblife.StateValid {
		return nil, &confirmSkipError{msg: fmt.Sprintf("%s was not confirmed: the page is no longer active.", slug)}
	}
	if ConfirmEvidence(p) != c.ContentHash {
		return nil, &confirmSkipError{msg: fmt.Sprintf("%s was not confirmed: the page text changed since it was shown.", slug)}
	}
	if Confirmed(p) {
		return nil, &confirmSkipError{msg: fmt.Sprintf("%s was not confirmed: the page is already confirmed.", slug)}
	}
	p.Status = StatusValidated
	p.Evidence = c.ContentHash
	if err := c.Store.writeUnlocked(p, "confirm"); err != nil {
		return nil, err
	}
	return p, nil
}

func parseConfirmSelection(answer string, cands []ConfirmCandidate) []ConfirmCandidate {
	ans := strings.TrimSpace(answer)
	if ans == "" {
		return nil
	}
	low := strings.ToLower(ans)
	switch low {
	case "n", "no", "none":
		return nil
	case "y", "yes", "all":
		return cands
	}
	if len(cands) == 1 {
		if strings.EqualFold(ans, cands[0].Page.Slug) {
			return cands
		}
		return nil
	}
	want := map[string]bool{}
	for _, f := range strings.FieldsFunc(ans, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t'
	}) {
		if f = strings.TrimSpace(f); f != "" {
			want[strings.ToLower(f)] = true
		}
	}
	var out []ConfirmCandidate
	for _, c := range cands {
		if want[strings.ToLower(c.Page.Slug)] {
			out = append(out, c)
		}
	}
	return out
}
