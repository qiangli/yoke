package weave

// WHO ELSE IS WORKING WHERE THIS SPRINT WILL WORK?
//
// Two sprints in the same repositories each see only their own board. The
// SHARED line already says that a checkout is attributed to other active
// sprints, but on a busy host it lists every one of them, most with nobody
// behind the lease, and names no file, run or claim. The overlap report is the
// short answer a supervisor needs before a handoff: the live peers and their
// holders, how many stale peers there are (counted, not listed), the runs in
// flight, the uncommitted paths in the shared checkouts and the live claims.
//
// It is READ-ONLY and ADVISORY. It claims nothing, never becomes a Problem,
// and a source it cannot read is named as unavailable rather than failing the
// prune or the handoff that shows it.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/policy/coord"
	"github.com/qiangli/yoke/pkg/role"
)

// sprintOverlapDirtyShown caps the paths listed per checkout; the rest are
// counted so one noisy checkout does not bury the report.
const sprintOverlapDirtyShown = 8

type sprintOverlapPeer struct {
	Sprint int64    `json:"sprint"`
	Holder string   `json:"holder"`
	Repos  []string `json:"repos"`
}

type sprintOverlap struct {
	Peers       []sprintOverlapPeer `json:"peers,omitempty"`
	StalePeers  int                 `json:"stale_peers,omitempty"`
	Runs        []string            `json:"runs,omitempty"`
	Dirty       []string            `json:"dirty,omitempty"`
	Claims      []string            `json:"claims,omitempty"`
	Unavailable []string            `json:"unavailable,omitempty"`
}

func (o *sprintOverlap) empty() bool {
	return o == nil || (len(o.Peers) == 0 && o.StalePeers == 0 && len(o.Runs) == 0 &&
		len(o.Dirty) == 0 && len(o.Claims) == 0 && len(o.Unavailable) == 0)
}

// lines is the one rendering shared by prune and handoff, so both show the
// same facts in the same words.
func (o *sprintOverlap) lines(id int64) []string {
	if o.empty() {
		return nil
	}
	var out []string
	for _, p := range o.Peers {
		out = append(out, fmt.Sprintf("live sprint #%d held by %s in %s — coordinate first: `bashy sprint show %d`, `bashy inbox`",
			p.Sprint, p.Holder, strings.Join(p.Repos, ", "), p.Sprint))
	}
	if o.StalePeers > 0 {
		out = append(out, fmt.Sprintf("%d other sprint(s) share these repos with no live manager (counted, not listed)", o.StalePeers))
	}
	for _, r := range o.Runs {
		out = append(out, "run in flight: "+r)
	}
	for _, d := range o.Dirty {
		out = append(out, "uncommitted: "+d)
	}
	for _, c := range o.Claims {
		out = append(out, "live claim: "+c)
	}
	for _, u := range o.Unavailable {
		out = append(out, fmt.Sprintf("unavailable: %s — does not block; rerun `bashy sprint prune %d`", u, id))
	}
	return out
}

// sprintOverlapReport reads who else is in roots. roots are the repositories
// this sprint answers for (declared story roots and its runs' checkouts).
func sprintOverlapReport(s *weaveStory, board []*weaveStory, roots []string) *sprintOverlap {
	if s == nil || len(roots) == 0 {
		return nil
	}
	o := &sprintOverlap{}
	ours := map[string]string{} // root key -> label
	for _, r := range roots {
		ours[hygieneRootKey(r)] = filepath.Base(r)
	}
	touched := map[string]bool{} // root keys with anyone else present
	now := time.Now()

	for _, other := range board {
		if other == nil || other.ID == s.ID || (!sprintColumnOpen(other.Column) && other.currentBox() == nil) {
			continue
		}
		var repos []string
		for key := range sprintAttributedRoots(other) {
			if label, ok := ours[key]; ok {
				repos = append(repos, label)
				touched[key] = true
			}
		}
		if len(repos) == 0 {
			continue
		}
		sort.Strings(repos)
		if other.Lease != nil && other.seatAt(now).Live(now) == role.LivenessLive {
			o.Peers = append(o.Peers, sprintOverlapPeer{Sprint: other.ID, Holder: other.Lease.Holder, Repos: repos})
		} else {
			o.StalePeers++
		}
	}
	sort.Slice(o.Peers, func(i, j int) bool { return o.Peers[i].Sprint < o.Peers[j].Sprint })

	own := map[string]bool{}
	for _, run := range s.Runs {
		if dir, err := weaveQueueDirForSprintRun(run); err == nil {
			own[fmt.Sprintf("%s#%d", filepath.Clean(dir), run.ID)] = true
		}
	}
	for _, root := range roots {
		key := hygieneRootKey(root)
		dir, err := weaveQueueDir(root)
		if err != nil {
			o.Unavailable = append(o.Unavailable, fmt.Sprintf("runs in %s (%v)", ours[key], err))
			continue
		}
		if _, err := os.Stat(dir); os.IsNotExist(err) {
			continue
		}
		q, err := loadWeaveQueue(dir)
		if err != nil {
			o.Unavailable = append(o.Unavailable, fmt.Sprintf("runs in %s (%v)", ours[key], err))
			continue
		}
		for _, it := range q.Items {
			if it == nil || it.State != "working" || own[fmt.Sprintf("%s#%d", filepath.Clean(dir), it.ID)] {
				continue
			}
			where := ""
			if it.Workspace != "" {
				where = " in " + it.Workspace
			}
			o.Runs = append(o.Runs, fmt.Sprintf("%s#%d %q%s — `bashy weave status %d`", ours[key], it.ID, it.Title, where, it.ID))
			touched[key] = true
		}
	}

	claims, err := coord.List(coord.DefaultDir())
	if err != nil {
		o.Unavailable = append(o.Unavailable, fmt.Sprintf("claims (%v)", err))
	}
	self := ""
	if s.Lease != nil {
		self = s.Lease.Holder
	}
	storyPrefix := fmt.Sprintf("%d/", s.ID)
	for _, c := range claims {
		if c == nil || !c.Live(now) || (self != "" && c.Holder.Name == self) || strings.HasPrefix(c.Story, storyPrefix) {
			continue
		}
		var hit []string
		for key, label := range ours {
			if claimCoversRoot(c, key) {
				hit = append(hit, label)
				touched[key] = true
			}
		}
		if len(hit) == 0 {
			continue
		}
		sort.Strings(hit)
		line := fmt.Sprintf("%s holds %s:%s on %s", c.Holder.Name, c.Kind, c.Project, strings.Join(hit, ", "))
		if c.Intent != "" {
			line += " — " + strings.SplitN(strings.TrimSpace(c.Intent), "\n", 2)[0]
		}
		o.Claims = append(o.Claims, line)
	}
	sort.Strings(o.Claims)

	var keys []string
	for key := range touched {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		paths, err := gitDirtyPaths(key)
		if err != nil {
			o.Unavailable = append(o.Unavailable, fmt.Sprintf("uncommitted files in %s (%v)", ours[key], err))
			continue
		}
		if len(paths) == 0 {
			continue
		}
		shown := paths
		more := ""
		if len(shown) > sprintOverlapDirtyShown {
			more = fmt.Sprintf(" (+%d more)", len(shown)-sprintOverlapDirtyShown)
			shown = shown[:sprintOverlapDirtyShown]
		}
		o.Dirty = append(o.Dirty, fmt.Sprintf("%s: %s%s", ours[key], strings.Join(shown, ", "), more))
	}
	if o.empty() {
		return nil
	}
	return o
}

// sprintAttributedRoots is every checkout a sprint answers for: its declared
// story roots and the checkouts of its linked runs, as root keys.
func sprintAttributedRoots(s *weaveStory) map[string]bool {
	roots := map[string]bool{}
	for _, root := range sprintDeclaredStoryRoots(s) {
		roots[hygieneRootKey(root)] = true
	}
	for _, run := range s.Runs {
		dir, err := weaveQueueDirForSprintRun(run)
		if err != nil {
			continue
		}
		if root, ok := weaveRepoRootForQueue(dir); ok {
			roots[hygieneRootKey(root)] = true
		}
	}
	return roots
}

// claimCoversRoot reports whether a path claim intersects the checkout: the
// same directory, one inside it, or one containing it.
func claimCoversRoot(c *coord.Claim, key string) bool {
	for _, r := range c.Roots {
		rk := hygieneRootKey(r)
		if rk == key || strings.HasPrefix(rk, key+string(filepath.Separator)) || strings.HasPrefix(key, rk+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// gitDirtyPaths lists `git status --porcelain` paths, or the error that
// stopped it, so an unreadable checkout is reported, not taken as clean.
func gitDirtyPaths(root string) ([]string, error) {
	out, err := exec.Command(gitBin(), "-C", root, "status", "--porcelain").Output()
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, line := range strings.Split(strings.TrimRight(string(out), "\n"), "\n") {
		if len(line) > 3 {
			paths = append(paths, strings.TrimSpace(line[3:]))
		}
	}
	return paths, nil
}
