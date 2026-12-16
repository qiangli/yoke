package weave

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	issuepkg "github.com/qiangli/yoke/pkg/issue"
	"github.com/qiangli/yoke/pkg/otelquery"
	todopkg "github.com/qiangli/yoke/pkg/todo"
)

type sprintOutcomeCostReport struct {
	Metric string `json:"primary_metric"`
	// Kinds is the stories' kind vocabulary in use ("3 bug · 5 feature"),
	// most used first — WHY the sprint's work exists, next to how much of it
	// is closed.
	Kinds           []issuepkg.WordCount `json:"kinds,omitempty"`
	MetricChange    int                  `json:"primary_metric_change"`
	Elapsed         time.Duration        `json:"elapsed"`
	Stagnant        bool                 `json:"stagnant"`
	TokensAvailable bool                 `json:"tokens_available"`
	InputTokens     int64                `json:"input_tokens,omitempty"`
	OutputTokens    int64                `json:"output_tokens,omitempty"`
	CachedTokens    int64                `json:"cached_tokens,omitempty"`
	DiffAvailable   bool                 `json:"diff_available"`
	ProductionLines int                  `json:"production_lines,omitempty"`
	TestLines       int                  `json:"test_lines,omitempty"`
	ScaffoldLines   int                  `json:"scaffolding_lines,omitempty"`
}

func sprintOutcomeCost(s *weaveStory, now time.Time) sprintOutcomeCostReport {
	r := sprintOutcomeCostReport{}
	for _, b := range s.Boxes {
		r.Elapsed += b.Elapsed(now)
	}
	var itemsClosed []time.Time
	var stories []*issuepkg.Issue
	total := 0
	for _, root := range sprintDeclaredStoryRoots(s) {
		items, err := todopkg.List(todopkg.RepoStore(root), "")
		if err != nil {
			continue
		}
		for _, it := range items {
			if it.Sprint != s.ID {
				continue
			}
			total++
			stories = append(stories, it)
			if it.Closed != nil {
				itemsClosed = append(itemsClosed, *it.Closed)
			}
		}
	}
	r.Kinds = issuepkg.KindsInUse(stories)
	if total == 0 {
		r.Metric = "missing"
	} else {
		r.Metric = fmt.Sprintf("%d/%d stories closed", len(itemsClosed), total)
	}
	var checkpoints []time.Time
	for _, c := range s.Thread {
		if c.Kind == "progress" && strings.EqualFold(strings.TrimSpace(c.Body), "checkpoint") {
			checkpoints = append(checkpoints, c.At)
		}
	}
	closedAt := func(at time.Time) int {
		n := 0
		for _, t := range itemsClosed {
			if !t.After(at) {
				n++
			}
		}
		return n
	}
	if total > 0 && len(checkpoints) > 0 {
		r.MetricChange = len(itemsClosed) - closedAt(checkpoints[len(checkpoints)-1])
	}
	if total > 0 && len(checkpoints) >= 2 {
		a := closedAt(checkpoints[len(checkpoints)-2])
		b := closedAt(checkpoints[len(checkpoints)-1])
		r.Stagnant = a == b && b == len(itemsClosed)
	}
	// The tokens line is filled from the OTel trace store first: usage spans
	// carry gen_ai.usage.* attributes per agent run, and the store sums them
	// over the sprint's time window. The run-log scrape below stays only as
	// the fallback when the store is unreachable or holds nothing yet.
	if in, out, ok := sprintStoreTokens(s); ok {
		r.TokensAvailable = true
		r.InputTokens = in
		r.OutputTokens = out
	} else {
		r.TokensAvailable = false
	}
	for _, run := range s.Runs {
		dir, err := weaveQueueDirForSprintRun(run)
		if err != nil {
			continue
		}
		q, err := loadWeaveQueue(dir)
		if err != nil {
			continue
		}
		for _, it := range q.Items {
			if it.ID != run.ID {
				continue
			}
			in, out, cached, ok := sprintLogTokens(it.LogPath)
			if ok && !r.TokensAvailable {
				r.TokensAvailable = true
				r.InputTokens += in
				r.OutputTokens += out
				r.CachedTokens += cached
			}
			if prod, test, scaffold, ok := sprintRunDiff(it); ok {
				r.DiffAvailable = true
				r.ProductionLines += prod
				r.TestLines += test
				r.ScaffoldLines += scaffold
			}
		}
	}
	return r
}

// sprintStoreTokens sums token use from the OTel trace store over the
// sprint's time window. It reports ok only when the store answered AND held
// usage spans: an unreachable store and an empty window both fall back to
// the run-log scrape, and neither may masquerade as "zero tokens".
func sprintStoreTokens(s *weaveStory) (input, output int64, ok bool) {
	var since time.Time
	var until time.Time
	for _, b := range s.Boxes {
		if b == nil || b.StartedAt.IsZero() {
			continue
		}
		if since.IsZero() || b.StartedAt.Before(since) {
			since = b.StartedAt
		}
		end := time.Now().UTC()
		if b.StoppedAt != nil {
			end = *b.StoppedAt
		}
		if end.After(until) {
			until = end
		}
	}
	if since.IsZero() {
		return 0, 0, false
	}
	window := until.Sub(since)
	if window <= 0 {
		return 0, 0, false
	}
	c := otelquery.NewClient("")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	rows, _, err := c.Spans(ctx, `name:chat* OR name:cligw* OR name:gen_ai.turn`, window, 5000)
	if err != nil {
		return 0, 0, false
	}
	var in, out int64
	found := false
	for _, r := range rows {
		i, o := sprintUsageRow(r)
		if i == 0 && o == 0 {
			continue
		}
		found = true
		in += i
		out += o
	}
	if !found {
		return 0, 0, false
	}
	return in, out, true
}

func sprintUsageRow(r map[string]any) (int64, int64) {
	num := func(v any) int64 {
		switch x := v.(type) {
		case float64:
			return int64(x)
		case string:
			n, _ := strconv.ParseInt(strings.TrimSpace(x), 10, 64)
			return n
		}
		return 0
	}
	get := func(k string) any {
		if v := r[k]; v != nil {
			return v
		}
		return r["span_attr:"+k]
	}
	return num(get("gen_ai.usage.input_tokens")), num(get("gen_ai.usage.output_tokens"))
}

var sprintTokenField = regexp.MustCompile(`"(input_tokens|output_tokens|cached_input_tokens|cache_read_tokens)"\s*:\s*([0-9]+)`)

func sprintLogTokens(path string) (input, output, cached int64, ok bool) {
	f, err := os.Open(path)
	if err != nil {
		return 0, 0, 0, false
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	buf := make([]byte, 64*1024)
	s.Buffer(buf, 4*1024*1024)
	for s.Scan() {
		var lineInput, lineOutput, lineCached int64
		for _, m := range sprintTokenField.FindAllStringSubmatch(s.Text(), -1) {
			n, _ := strconv.ParseInt(m[2], 10, 64)
			switch m[1] {
			case "input_tokens":
				lineInput = n
			case "output_tokens":
				lineOutput = n
			default:
				lineCached = n
			}
		}
		if lineInput+lineOutput+lineCached > input+output+cached {
			input, output, cached, ok = lineInput, lineOutput, lineCached, true
		}
	}
	return
}

func sprintRunDiff(it *weaveItem) (production, test, scaffold int, ok bool) {
	if strings.TrimSpace(it.Workspace) == "" || strings.TrimSpace(it.BaseSHA) == "" || strings.TrimSpace(it.Head) == "" {
		return 0, 0, 0, false
	}
	cmd := exec.Command(gitBin(), "diff", "--numstat", it.BaseSHA+".."+it.Head)
	cmd.Dir = it.Workspace
	b, err := cmd.Output()
	if err != nil {
		return 0, 0, 0, false
	}
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		a, errA := strconv.Atoi(fields[0])
		d, errD := strconv.Atoi(fields[1])
		if errA != nil || errD != nil {
			continue
		}
		n := a + d
		path := filepath.ToSlash(fields[2])
		switch {
		case strings.Contains(path, "testdata/") || strings.Contains(path, "/test/") || strings.Contains(path, "/tests/") || strings.HasSuffix(path, "_test.go"):
			test += n
		case strings.HasPrefix(path, "docs/") || strings.HasPrefix(path, "scripts/") || strings.HasPrefix(path, "script/") || strings.Contains(path, "fixture"):
			scaffold += n
		default:
			production += n
		}
	}
	return production, test, scaffold, true
}

func renderSprintOutcomeCost(w io.Writer, r sprintOutcomeCostReport) {
	fmt.Fprintf(w, "  primary metric: %s; change %+d since last checkpoint\n", r.Metric, r.MetricChange)
	if len(r.Kinds) > 0 {
		parts := make([]string, 0, len(r.Kinds))
		for _, k := range r.Kinds {
			parts = append(parts, fmt.Sprintf("%d %s", k.Count, k.Word))
		}
		fmt.Fprintf(w, "  kinds:       %s\n", strings.Join(parts, " · "))
	}
	fmt.Fprintf(w, "  elapsed:     %s\n", roundDur(r.Elapsed))
	if r.TokensAvailable {
		fmt.Fprintf(w, "  tokens:      input %d; output %d; cached %d\n", r.InputTokens, r.OutputTokens, r.CachedTokens)
	} else {
		fmt.Fprintln(w, "  tokens:      missing")
	}
	if r.DiffAvailable {
		fmt.Fprintf(w, "  diff lines:  production %d; test %d; scaffolding %d\n", r.ProductionLines, r.TestLines, r.ScaffoldLines)
	} else {
		fmt.Fprintln(w, "  diff lines:  production missing; test missing; scaffolding missing")
	}
	if r.Stagnant {
		fmt.Fprintln(w, "  STAGNANT: primary metric did not move across two checkpoints")
	}
}
