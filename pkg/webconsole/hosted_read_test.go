package webconsole

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/meet"
	"github.com/qiangli/yoke/pkg/weave"
)

func TestHostedReadClosedOperations(t *testing.T) {
	for _, op := range []string{"team", "sprint"} {
		for _, extra := range []string{"", `,"op":"team"`, `,"seat":""`, `,"text":null`, `,"id":"id"`, `,"url":"/"`, `,"filter":true`, `,"ID":""`} {
			var q meet.TodayRequest
			err := json.Unmarshal([]byte(`{"op":"`+op+`"`+extra+`}`), &q)
			if (err == nil) != (extra == "") {
				t.Fatal(op, extra, err)
			}
		}
	}
	var q meet.TodayRequest
	if json.Unmarshal([]byte(`{"op":"approve"}`), &q) == nil {
		t.Fatal("unknown op")
	}
}

func readFixture(t *testing.T, board string) string {
	home := t.TempDir()
	t.Chdir(home)
	t.Setenv("HOME", home)
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_SPRINT_DIR", home)
	for name, content := range map[string]string{
		"queue.json":               board,
		"team/roles.json":          `{"assistant_holds":[{"holder":"expired","expires":"2001-01-01T00:00:00Z"}]}`,
		"fleet/pool/state.json":    `{"sessions":[{"id":"session-mark","agent":{"name":"Mira"},"lease":"lease-mark","request":{"task":"task-mark","sprint":7}}]}`,
		"fleet/pool/settings.json": `{"bindings":["Mira","Nico","oslogin","key@example.test","/private/path","sk-private-token"]}`} {
		path := filepath.Join(home, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return home
}
func readRecord(t *testing.T, op string) string {
	t.Helper()
	v, err := weave.TodayBoardRead(meet.TodayRequest{Op: op}, "oslogin")
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
func TestHostedReadHasNoSideEffects(t *testing.T) {
	home := readFixture(t, `{"stories":[{"id":5,"column":"doing","title":"Atlas"}]}`)
	snapshot := func() string {
		var names []string
		err := filepath.Walk(home, func(p string, i os.FileInfo, err error) error {
			if err != nil {
				return err
			}
			names = append(names, p+i.ModTime().String())
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(names, "\n")
	}
	before := snapshot()
	t.Setenv("PATH", "")
	for _, op := range []string{"team", "sprint"} {
		readRecord(t, op)
		if after := snapshot(); before != after {
			t.Fatalf("%s changed files: %s", op, after)
		}
	}
}
func TestHostedReadPhoneProjection(t *testing.T) {
	home := readFixture(t, `{"stories":[{"id":7,"column":"doing","title":"Atlas","owner":"oslogin","task":"sk-private-token"},{"id":9,"column":"backlog","title":"key@example.test","lease":{"holder":"Nico","token_hash":"lease-mark"}},{"id":10,"column":"done","title":"hidden"},{"id":11,"column":"doing","title":"/private/path"}]}`)
	for op, want := range map[string]string{"team": "Mira", "sprint": "Atlas"} {
		s := readRecord(t, op)
		if !strings.Contains(s, want) || !strings.Contains(s, `"read_only":true`) {
			t.Fatal(s)
		}
		if op == "team" && (!strings.Contains(s, `"sprint":7`) || !strings.Contains(s, `"sprint":9`)) {
			t.Fatal(s)
		}
		for _, bad := range []string{"oslogin", "/private/path", "sk-private-token", "example.test", "hidden", "session-mark", "lease-mark", "task", "addable", "stop_reason", "token"} {
			if strings.Contains(s, bad) {
				t.Fatal(s)
			}
		}
	}
	if err := os.WriteFile(filepath.Join(home, "queue.json"), []byte(`{"stories":[{"id":8,"column":"doing","title":"`+strings.Repeat("large ", 180000)+`"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(readRecord(t, "sprint"), "board_too_large") {
		t.Fatal("missing size error")
	}
}
