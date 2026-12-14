package weave

import (
	"github.com/qiangli/yoke/pkg/issue"
	"testing"
	"time"
)

func TestStoryDurationThread(t *testing.T) {
	start := time.Unix(3000, 0)
	s := &weaveStory{Thread: []weaveComment{
		{Kind: "system", At: start, Body: "one claimed story abcd1234 — title"},
		{Kind: "system", At: start.Add(time.Minute), Body: "two TOOK story abcd1234 from one — title"},
		{Kind: "submit", At: start.Add(2 * time.Minute), Body: "two submitted story abcd1234 for merge/closure"},
		{Kind: "decision", At: start.Add(3 * time.Minute), Body: "reviewer accepted story abcd1234: evidence"},
		{Kind: "decision", At: start.Add(4 * time.Minute), Body: "reviewer accepted story deadbeef"},
	}}
	got, _ := storyDurations(s, time.Time{})
	if len(got) != 1 || got["abcd1234"].MS != 120000 || got["abcd1234"].Key["outcome"] != "submitted" || got["abcd1234"].Key["agent"] != "two" {
		t.Fatal(got)
	}
	if future, _ := storyDurations(s, start.Add(2*time.Minute)); len(future) != 0 {
		t.Fatal("future history")
	}
	key := durationStoryKey(s, "/local/demo", &issue.Issue{Kind: "feature", Points: 3})
	if key["repo"] != "demo" || key["size"] != "3" || key["kind"] != "feature" {
		t.Fatal(key)
	}
}
func TestWeaveDurationAttributes(t *testing.T) {
	it := &weaveItem{Points: 5, Body: "secret prompt", Title: "private", Owner: "sk-live-example-key", Stage: "test"}
	got := map[string]string{}
	for _, kv := range weaveDurationAttributes("/local/demo", it) {
		got[string(kv.Key)] = kv.Value.Emit()
	}
	if got["repo"] != "demo" || got["size"] != "5" || got["kind"] != "test" || got["venue"] != "local" || got["agent"] != "unknown" {
		t.Fatal(got)
	}
}

func TestStoryDurationBookkeeping(t *testing.T) {
	start := time.Unix(3000, 0)
	s := &weaveStory{Thread: []weaveComment{
		{Kind: "system", At: start, Body: "one claimed story fast"},
		{Kind: "submit", At: start.Add(350 * time.Millisecond), Body: "one submitted story fast"},
		{Kind: "system", At: start, Body: "one claimed story real"},
		{Kind: "submit", At: start.Add(time.Minute), Body: "one submitted story real"},
	}}
	got, dropped := storyDurations(s, time.Time{})
	if dropped != 1 || len(got) != 1 || got["real"].MS != 60000 {
		t.Fatal(got)
	}
}
