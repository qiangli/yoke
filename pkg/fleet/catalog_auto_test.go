package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qiangli/coreutils/pkg/schedule"
	"github.com/qiangli/yoke/pkg/gomod"
)

// source stands in for the published module: its releases and their files.
type source struct {
	versions []string
	dirs     map[string]string
	noSum    bool
	calls    int
	during   func() // runs while a release is being downloaded
}

func (src *source) downloads(t *testing.T) catalogDownloads {
	t.Helper()
	s := defaultDownloads()
	s.run = func(_ context.Context, _ string, _ []string, args ...string) ([]byte, error) {
		src.calls++
		if args[0] == "list" {
			return json.Marshal(map[string]any{"Path": CatalogModule, "Versions": src.versions})
		}
		_, v, _ := strings.Cut(args[len(args)-1], "@")
		if src.dirs[v] == "" {
			return nil, errors.New("unknown version " + v)
		}
		if src.during != nil {
			src.during()
		}
		info := release(v, src.dirs[v])
		info.Origin = &gomod.Origin{Hash: commitOne}
		if src.noSum {
			info.Sum = ""
		}
		return json.Marshal(info)
	}
	return s
}

// autoHome is catalogHome with its own schedule and a bashy to run.
func autoHome(t *testing.T) (jobs func() []*schedule.Job) {
	t.Helper()
	catalogHome(t)
	t.Setenv("BASHY_SCHEDULE_STATE", filepath.Join(t.TempDir(), "schedule.json"))
	self := filepath.Join(t.TempDir(), "bashy")
	t.Setenv("BASHY_SELF", self)
	return func() []*schedule.Job {
		t.Helper()
		list, err := schedule.LoadJobs()
		if err != nil {
			t.Fatal(err)
		}
		return list
	}
}

func TestCatalogAutoIsOffByDefault(t *testing.T) {
	jobs := autoHome(t)
	src := &source{versions: []string{"v0.1.0"}, dirs: map[string]string{"v0.1.0": published(t, "one")}}
	s := src.downloads(t)
	res, err := s.updateReleased(context.Background(), func(string) error { t.Error("something was reported"); return nil })
	if err != nil || src.calls != 0 || res.Used != "built-in" || !strings.Contains(res.Note, "off") {
		t.Fatalf("calls %d, %+v, %v", src.calls, res, err)
	}
	if st := s.status(); st.Auto.On || st.AutoNote != "" || src.calls != 0 || len(jobs()) != 0 {
		t.Fatalf("status %+v, calls %d, jobs %d", st, src.calls, len(jobs()))
	}
	// Taking a commit by hand does not switch it on.
	mustUpdate(t, commitOne, versionOne, published(t, "hand"))
	if s.status().Auto.On || len(jobs()) != 0 {
		t.Fatal("an update by hand switched automatic update on")
	}
}

func TestCatalogAutoTakesReleasesOnly(t *testing.T) {
	jobs := autoHome(t)
	src := &source{
		versions: []string{"v0.1.0", "v0.2.0", "v0.3.0-rc.1"},
		dirs:     map[string]string{"v0.1.0": published(t, "one"), "v0.2.0": published(t, "two"), "v0.3.0-rc.1": published(t, "rc")},
	}
	s := src.downloads(t)
	if err := s.setAuto(true); err != nil {
		t.Fatal(err)
	}
	if err := s.setAuto(true); err != nil { // twice is one job
		t.Fatal(err)
	}
	list := jobs()
	if len(list) != 1 || !list[0].Enabled || strings.Join(list[0].Command, " ") != os.Getenv("BASHY_SELF")+" fleet update --released "+s.dir {
		t.Fatalf("jobs %+v", list)
	}
	if src.calls != 0 {
		t.Fatal("switching on contacted the source")
	}
	if st := s.status(); !st.Auto.On || !strings.Contains(st.AutoNote, "scheduler is not running") {
		t.Fatalf("status %+v", st)
	}

	var news []string
	run := func() (CatalogUpdate, error) {
		return s.updateReleased(context.Background(), func(m string) error { news = append(news, m); return nil })
	}
	res, err := run()
	if err != nil || res.Downloaded == nil || res.Downloaded.Version != "v0.2.0" || res.Downloaded.Commit != commitOne {
		t.Fatalf("%+v, %v, want release v0.2.0", res, err)
	}
	if _, ok := New().Model("two"); !ok {
		t.Error("the released model is not in the catalog")
	}
	if len(news) != 1 || !strings.Contains(news[0], "models added: two.") || !strings.Contains(news[0], "--undo") {
		t.Fatalf("reported %q", news)
	}
	if res.Auto.LastCheck == "" || res.Auto.Result != "updated to v0.2.0" || len(res.Auto.Changes) == 0 {
		t.Fatalf("last check %+v", res.Auto)
	}
	if res, err = run(); err != nil || res.Auto.Result != "no newer release" || len(news) != 1 {
		t.Fatalf("second check: %+v, %v, %d reports", res.Auto, err, len(news))
	}

	// Undo stays undone: the job is gone and a late run contacts nothing.
	undone, err := s.undo()
	if err != nil || undone.Used != "built-in" || undone.Auto.On || !strings.Contains(undone.Note, "automatic update is off now") {
		t.Fatalf("undo: %+v, %v", undone, err)
	}
	calls := src.calls
	if res, err = run(); err != nil || src.calls != calls || res.Used != "built-in" || len(jobs()) != 0 {
		t.Fatalf("after undo: %+v, %v, %d calls, %d jobs", res, err, src.calls-calls, len(jobs()))
	}
}

func TestCatalogAutoFailureChangesNothingAndIsReportedOnce(t *testing.T) {
	autoHome(t)
	broken := published(t, "bad")
	put(t, broken, "models/bad.yaml", "name: [\n")
	src := &source{versions: []string{"v0.1.0"}, dirs: map[string]string{"v0.1.0": published(t, "one")}}
	s := src.downloads(t)
	if err := s.setAuto(true); err != nil {
		t.Fatal(err)
	}
	var news []string
	run := func() (CatalogUpdate, error) {
		return s.updateReleased(context.Background(), func(m string) error { news = append(news, m); return nil })
	}
	if _, err := run(); err != nil {
		t.Fatal(err)
	}
	src.versions, src.dirs["v0.2.0"] = append(src.versions, "v0.2.0"), broken
	for range 2 {
		res, err := run()
		if err == nil || res.Downloaded.Version != "v0.1.0" || !strings.HasPrefix(res.Auto.Result, "failed") || !res.Auto.On {
			t.Fatalf("damaged release: %+v, %v", res, err)
		}
	}
	src.dirs["v0.2.0"] = "" // the same release, another message
	if _, err := run(); err == nil {
		t.Fatal("a missing release was taken")
	}
	if len(news) != 2 { // the update and one failure
		t.Fatalf("reported %q", news)
	}
	src.dirs["v0.2.0"], src.noSum = published(t, "two"), true
	if res, err := run(); err == nil || res.Downloaded.Version != "v0.1.0" {
		t.Fatalf("no checksum: %+v, %v", res, err)
	}
	src.noSum = false
	if res, err := run(); err != nil || res.Downloaded.Version != "v0.2.0" {
		t.Fatalf("repaired release: %+v, %v", res, err)
	}
}

// Switched off while a release is on its way: it is not taken.
func TestCatalogAutoOffDuringADownload(t *testing.T) {
	autoHome(t)
	src := &source{versions: []string{"v0.1.0"}, dirs: map[string]string{"v0.1.0": published(t, "one")}}
	s := src.downloads(t)
	if err := s.setAuto(true); err != nil {
		t.Fatal(err)
	}
	src.during = func() {
		if err := s.setAuto(false); err != nil {
			t.Error(err)
		}
	}
	res, err := s.updateReleased(context.Background(), func(string) error { return nil })
	if err == nil || res.Used != "built-in" || res.Auto.On {
		t.Fatalf("%+v, %v", res, err)
	}
}

// Undo right after the switch, before the run has written its record.
func TestCatalogAutoUndoneBeforeTheRecord(t *testing.T) {
	autoHome(t)
	src := &source{versions: []string{"v0.1.0"}, dirs: map[string]string{"v0.1.0": published(t, "one")}}
	s := src.downloads(t)
	if err := s.setAuto(true); err != nil {
		t.Fatal(err)
	}
	afterCatalogInstall = func() {
		if _, err := s.undo(); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { afterCatalogInstall = func() {} })
	res, err := s.updateReleased(context.Background(), func(m string) error { t.Errorf("reported %q", m); return nil })
	if err != nil || res.Used != "built-in" || res.Auto.On || !strings.HasPrefix(res.Auto.Result, "stopped") || len(res.Changes) != 0 {
		t.Fatalf("%+v, %v", res, err)
	}
}

func TestCatalogUndoWithoutADownloadSwitchesAutoOff(t *testing.T) {
	jobs := autoHome(t)
	s := (&source{}).downloads(t)
	if err := s.setAuto(true); err != nil {
		t.Fatal(err)
	}
	if res, err := s.undo(); err != nil || res.Auto.On || !strings.Contains(res.Note, "off now") || len(jobs()) != 0 {
		t.Fatalf("%+v, %v, %d jobs", res, err, len(jobs()))
	}
	if _, err := s.undo(); err == nil {
		t.Fatal("a second undo had something to do")
	}
}

// A bashy built from a local folder would not use the download.
func TestCatalogAutoNeedsAPublishedBashy(t *testing.T) {
	autoHome(t)
	src := &source{versions: []string{"v0.1.0"}, dirs: map[string]string{"v0.1.0": published(t, "one")}}
	s := src.downloads(t)
	if err := s.setAuto(true); err != nil {
		t.Fatal(err)
	}
	s.builtin = func() string { return "" }
	if _, err := s.updateReleased(context.Background(), func(string) error { return nil }); err == nil || src.calls != 0 {
		t.Fatalf("err %v, %d calls", err, src.calls)
	}
	if err := s.setAuto(true); err == nil {
		t.Fatal("switched on")
	}
}

func TestCatalogUpdateCommandAsksForOneThing(t *testing.T) {
	autoHome(t)
	for _, args := range [][]string{{}, {"--undo", "--auto", "on"}, {commitOne, "--auto", "off"}, {"--auto", "yes"}} {
		cmd := NewCatalogCmds()[0]
		cmd.SetArgs(args)
		if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "bashy fleet update") {
			t.Errorf("%v: %v", args, err)
		}
	}
	if defaultDownloads().status().Auto.On {
		t.Error("a refused command switched automatic update on")
	}
}

// Only switched off after the switch: the new version stays, and is reported.
func TestCatalogAutoOffAfterTheSwitch(t *testing.T) {
	autoHome(t)
	src := &source{versions: []string{"v0.1.0"}, dirs: map[string]string{"v0.1.0": published(t, "one")}}
	s := src.downloads(t)
	if err := s.setAuto(true); err != nil {
		t.Fatal(err)
	}
	afterCatalogInstall = func() {
		if err := s.setAuto(false); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { afterCatalogInstall = func() {} })
	reports := 0
	res, err := s.updateReleased(context.Background(), func(string) error { reports++; return nil })
	if err != nil || res.Used != "downloaded" || res.Auto.On || res.Auto.Result != "updated to v0.1.0" || reports != 1 {
		t.Fatalf("%+v, %v, %d reports", res, err, reports)
	}
}
