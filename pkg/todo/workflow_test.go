package todo

import (
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/issue"
	"github.com/qiangli/yoke/pkg/policy/coord"
)

func TestTodoCloseRepoClaim(t *testing.T) {
	isolatedHome(t)
	t.Setenv("BASHY_COORD_DIR", t.TempDir())
	st, err := UserStore("")
	if err != nil {
		t.Fatal(err)
	}
	it, err := Add(st, "work", "", "p1", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = coord.Acquire(coord.DefaultDir(), []string{t.TempDir()}, coord.Self(), "work", false); err != nil {
		t.Fatal(err)
	}
	if _, err = runTodo(t, "done", it.ID); err != nil {
		t.Fatal(err)
	}
	if claims, err := coord.List(coord.DefaultDir()); err != nil || len(claims) != 0 {
		t.Errorf("claims after done %v %v", claims, err)
	}
	out, err := runTodo(t, "wait", it.ID[:8], "--for", "done", "--since", "1h", "--timeout", "100ms", "--json")
	if err != nil || !strings.Contains(out, it.ID) {
		t.Errorf("wait: %s %v", out, err)
	}
	if out, err = runTodo(t, "wait", it.ID, "--for", "done", "--timeout", "10ms"); err == nil || !strings.Contains(out+err.Error(), "done") {
		t.Errorf("stale: %s %v", out, err)
	}
}

func TestTodoWaitIncludesCloseDuringStoreSetup(t *testing.T) {
	isolatedHome(t)
	st, err := UserStore("")
	if err != nil {
		t.Fatal(err)
	}
	it, err := Add(st, "close during setup", "", "p1", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	cmd := newWaitCmd(func() (*issue.Store, string, error) {
		_, err := SetStatus(st, it.ID, StatusDone)
		return st, "", err
	})
	cmd.SetArgs([]string{it.ID, "--for", "done", "--timeout", "30ms"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
}
