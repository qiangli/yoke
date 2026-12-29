package fleet

// Automatic update of the catalog, for those who switch it on:
// `fleet update --auto on|off`. It is off by default, and then nothing is ever
// contacted. A job of bashy's own scheduler looks for a released version once a
// day and takes it with the same steps as `fleet update COMMIT`.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/mod/semver"

	"github.com/qiangli/coreutils/pkg/schedule"
	"github.com/qiangli/yoke/pkg/gomod"
)

const (
	catalogAutoFile  = "auto.json"
	catalogAutoJob   = "fleet-catalog-update"
	catalogAutoEvery = "24h"
	catalogAutoLimit = 10 * time.Minute

	autoOffNote = "automatic update is off now; switch it on again with: bashy fleet update --auto on"
)

// CatalogAuto is the setting and the last check. No file means off.
type CatalogAuto struct {
	On        bool            `json:"on"`
	LastCheck string          `json:"last_check,omitempty"`
	Result    string          `json:"result,omitempty"`
	Changes   []CatalogChange `json:"changes,omitempty"`
	// Reported names the failure that was posted last, so that one that comes
	// back every day is reported once, however its text varies.
	Reported string `json:"reported,omitempty"`
}

func (s catalogDownloads) auto() (CatalogAuto, error) {
	var a CatalogAuto
	b, err := os.ReadFile(filepath.Join(s.dir, catalogAutoFile))
	if errors.Is(err, fs.ErrNotExist) {
		return a, nil
	}
	if err == nil {
		err = json.Unmarshal(b, &a)
	}
	if err != nil {
		return CatalogAuto{}, fmt.Errorf("the automatic update setting is unreadable (%w), so it counts as off; set it again with: bashy fleet update --auto on", err)
	}
	return a, nil
}

func (s catalogDownloads) saveAuto(a CatalogAuto) error { return s.writeRecord(catalogAutoFile, a) }

// setAuto switches automatic update on or off. Off is written before the job
// goes, and on after the job is there: a half-done switch contacts nothing.
func (s catalogDownloads) setAuto(on bool) error {
	l, err := s.lock("auto")
	if err != nil {
		return err
	}
	defer l.Release()
	return s.switchAuto(on)
}

func (s catalogDownloads) switchAuto(on bool) error {
	a, err := s.auto()
	if err != nil {
		a = CatalogAuto{}
	}
	a.On = on
	if !on {
		if err := s.saveAuto(a); err != nil {
			return fmt.Errorf("automatic update could not be switched off: %w. Free the disk or fix the folder permissions, then try again: bashy fleet update --auto off", err)
		}
		if err := setCatalogJob(nil); err != nil {
			return fmt.Errorf("automatic update is off, but its daily job is still listed (%w); it does nothing. See: bashy schedule list", err)
		}
		return nil
	}
	if s.builtin() == "" {
		return errLocalCatalog
	}
	program, err := bashyProgram()
	if err != nil {
		return fmt.Errorf("automatic update stays off: the program for its daily job was not found (%w). Put bashy on the PATH, then: bashy fleet update --auto on", err)
	}
	now := time.Now()
	job := &schedule.Job{
		ID: catalogAutoJob, Name: catalogAutoJob, Kind: "every", Spec: catalogAutoEvery,
		Command: []string{program, "fleet", "update", "--released", s.dir},
		Dir:     s.dir, Enabled: true, CreatedAt: now,
	}
	// The first check comes with the next run of the scheduler, not in a day.
	job.NextRun = now
	if err := setCatalogJob(job); err != nil {
		return fmt.Errorf("automatic update stays off: its daily job could not be stored: %w. See: bashy schedule list", err)
	}
	if err := s.saveAuto(a); err != nil {
		_ = setCatalogJob(nil)
		return fmt.Errorf("automatic update stays off: %w. Free the disk or fix the folder permissions, then try again: bashy fleet update --auto on", err)
	}
	return nil
}

// setCatalogJob replaces the one job of automatic update; nil removes it.
func setCatalogJob(job *schedule.Job) error {
	return schedule.UpdateJobs(func(jobs []*schedule.Job) ([]*schedule.Job, error) {
		jobs = slices.DeleteFunc(jobs, func(j *schedule.Job) bool { return j != nil && j.ID == catalogAutoJob })
		if job != nil {
			jobs = append(jobs, job)
		}
		return jobs, nil
	})
}

// bashyProgram is the bashy that started this process, else the one on PATH.
func bashyProgram() (string, error) {
	if self := os.Getenv("BASHY_SELF"); filepath.IsAbs(self) {
		return self, nil
	}
	p, err := exec.LookPath("bashy")
	if err != nil {
		return "", err
	}
	return filepath.Abs(p)
}

// afterCatalogInstall lets a test act between the switch and the record.
var afterCatalogInstall = func() {}

var errLocalCatalog = errors.New("this bashy was built from a local catalog folder, so a download would not be used; nothing was changed. Install a published bashy with: bashy self update")

// updateReleased takes the newest released version when automatic update is on.
// It records and reports what happened; a failure changes nothing else.
func (s catalogDownloads) updateReleased(ctx context.Context, report func(string) error) (CatalogUpdate, error) {
	a, err := s.auto()
	if err != nil {
		return CatalogUpdate{CatalogStatus: s.status()}, err
	}
	if !a.On {
		return CatalogUpdate{CatalogStatus: s.status(), Note: "automatic update is off; nothing was contacted. Switch it on with: bashy fleet update --auto on"}, nil
	}
	if s.builtin() == "" {
		return CatalogUpdate{CatalogStatus: s.status()}, errLocalCatalog
	}
	ctx, cancel := context.WithTimeout(ctx, catalogAutoLimit)
	defer cancel()
	res, version, runErr := s.takeReleased(ctx)
	afterCatalogInstall()

	l, err := s.lock("auto")
	if err != nil {
		return res, errors.Join(runErr, err)
	}
	defer l.Release()
	// Someone may have switched it off, or gone back, while this ran.
	if a, err = s.auto(); err != nil {
		return res, errors.Join(runErr, err)
	}
	a.LastCheck = time.Now().UTC().Format(time.RFC3339)
	news, failure := "", ""
	inUse, _ := s.choice()
	switch {
	case runErr == nil && version != "" && inUse.Active == version:
		a.Result, a.Changes = "updated to "+version, res.Changes
		news = "The agent catalog was updated to " + version + ". " + changeWords(res.Changes) + " Go back with: bashy fleet update --undo"
	case !a.On:
		a.Result = "stopped: automatic update was switched off meanwhile"
		res.Changes = nil
	case runErr != nil:
		a.Result = "failed: " + runErr.Error()
		failure = cmp.Or(version, "the list of releases")
		if a.Reported != failure {
			news = "The automatic update of the agent catalog failed; nothing was changed: " + runErr.Error()
		}
	default:
		a.Result = "no newer release"
	}
	a.Reported = failure
	if news != "" {
		if err := report(news); err != nil {
			a.Reported = "" // try again with the next check
			runErr = errors.Join(runErr, fmt.Errorf("the result was not posted on the board: %w; see it with: bashy fleet status", err))
		}
	}
	if err := s.saveAuto(a); err != nil {
		runErr = errors.Join(runErr, err)
	}
	res.CatalogStatus = s.status()
	return res, runErr
}

// takeReleased installs the newest release that is newer than the catalog in
// use, and names it, also when it fails. A pre-release or an unreleased commit is never taken.
func (s catalogDownloads) takeReleased(ctx context.Context) (CatalogUpdate, string, error) {
	var none CatalogUpdate
	versions, err := gomod.ReleasedVersions(ctx, CatalogModule, s.run)
	if err != nil {
		return none, "", fmt.Errorf("the list of releases could not be read: %w", err)
	}
	newest := ""
	for _, v := range versions {
		if semver.IsValid(v) && semver.Prerelease(v) == "" && (newest == "" || semver.Compare(v, newest) > 0) {
			newest = v
		}
	}
	inUse := s.builtin()
	choice, err := s.choice()
	if err != nil {
		return none, "", err
	}
	if dir, _ := s.use(choice); dir != "" {
		inUse = choice.Active
	}
	if newest == "" || semver.Compare(newest, inUse) <= 0 {
		return none, "", nil
	}
	res, err := s.install(ctx, newest, func() error {
		// Asked again under the lock: an undo may have switched it off.
		if a, err := s.auto(); err != nil || !a.On {
			return errors.Join(errors.New("automatic update was switched off meanwhile"), err)
		}
		return nil
	})
	if err != nil {
		return none, newest, err
	}
	return res, newest, nil
}

// changeWords is a short account of an update for the board.
func changeWords(changes []CatalogChange) string {
	if len(changes) == 0 {
		return "No entry changed."
	}
	var parts []string
	for _, ch := range changes {
		for _, p := range []struct {
			word  string
			names []string
		}{{"added", ch.Added}, {"changed", ch.Changed}, {"removed", ch.Removed}} {
			if n := len(p.names); n > 0 {
				shown := strings.Join(p.names[:min(n, 5)], ", ")
				if n > 5 {
					shown += fmt.Sprintf(" and %d more", n-5)
				}
				parts = append(parts, fmt.Sprintf("%s %s: %s.", ch.Noun, p.word, shown))
			}
		}
	}
	return strings.Join(parts, " ")
}

// postCatalogNews puts one line on this computer's message board.
func postCatalogNews(ctx context.Context) func(string) error {
	return func(text string) error {
		program, err := bashyProgram()
		if err != nil {
			return err
		}
		const limit = 1000 // the board takes 1024 bytes
		if len(text) > limit {
			text = strings.ToValidUTF8(text[:limit-30], "") + " … see: bashy fleet status"
		}
		out, err := exec.CommandContext(ctx, program, "mb", "post", text).CombinedOutput()
		if err != nil {
			return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
		}
		return nil
	}
}
