package webconsole

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/qiangli/yoke/pkg/shape/contain"
	shapeverify "github.com/qiangli/yoke/pkg/shape/verify"
)

// hostileBuild is a build command that would be markup if a page let it.
const hostileBuild = `true <img src=x onerror="window.__pwned=1">`

const hostileLine = "This change adds a build command: " + hostileBuild

// buildShaper gives the notes app its first build script.
type buildShaper struct {
	fakeShaper
	command string
}

func (f *buildShaper) Delegate(ctx context.Context, req DelegateRequest) (DelegateResult, error) {
	pkg, err := json.Marshal(map[string]any{"scripts": map[string]string{"build": f.command}})
	if err != nil {
		return DelegateResult{}, err
	}
	if err := os.WriteFile(filepath.Join(req.Dir, "package.json"), pkg, 0o644); err != nil {
		return DelegateResult{}, err
	}
	return f.fakeShaper.Delegate(ctx, req)
}

// buildRecorder answers as the production verifier does about an added build.
type buildRecorder struct{}

func (buildRecorder) Verify(_ context.Context, req VerifyRequest) (Verdict, error) {
	added, err := shapeverify.AddedBuild(req.CandidateDir, req.BaseRev, req.CandidateRev)
	return Verdict{Pass: true, Evidence: "evidence", BuildAdded: added}, err
}

func buildOptions(t *testing.T, command string) Options {
	t.Helper()
	home := t.TempDir()
	notes := Panel{Name: "notes", Label: "Notes", Path: "/notes/", ShapedSource: newNotesSource(t),
		Auth: AuthSystem, Source: "registered", Available: true}
	return Options{Panels: []Panel{notes}, Shape: ShapeOptions{
		Home: home, WorkRoot: t.TempDir(), Runner: []string{"/bin/sh"}, Level: contain.LevelProcess,
		Delegate: &buildShaper{command: command}, Verifier: buildRecorder{}, Activator: &fakeActivator{home: home},
	}}
}

// The draft's Save activates as Approve does, so the first one shows the
// command and only the next one keeps it.
func TestDraftSaveShowsAddedBuildCommand(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture units run under /bin/sh")
	}
	opts := buildOptions(t, hostileBuild)
	e := &draftEnv{t: t, shaper: &opts.Shape.Delegate.(*buildShaper).fakeShaper, opts: opts}
	e.h = newTestHandler(t, opts)
	e.mustPost("/api/shape/notes/draft", "", http.StatusCreated)
	e.wish("add a build")
	activator := opts.Shape.Activator.(*fakeActivator)
	e.mustPost("/api/shape/notes/draft/save", "", http.StatusConflict)
	if v := e.draft(); v.Verdict == nil || v.Verdict.Detail != hostileLine+". Save again to keep it." || len(activator.calls) != 0 {
		t.Fatalf("first save: %+v, activations %d", v.Verdict, len(activator.calls))
	}
	e.mustPost("/api/shape/notes/draft/save", "", http.StatusOK)
	if len(activator.calls) != 1 {
		t.Fatalf("activations = %d", len(activator.calls))
	}
}
