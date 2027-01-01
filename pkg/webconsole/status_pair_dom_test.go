//go:build verifydom && !windows

package webconsole

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/qiangli/yoke/pkg/board"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/team"
)

func TestTeamSprintStatusBrowser(t *testing.T) {
	t.Setenv("BASHY_FLEET_DIR", t.TempDir())
	h, s, cookie, p := setupTeamTestEnv(t)
	t.Chdir(t.TempDir()) // No checkout stories imported into the fixture board.
	dir := t.TempDir()
	t.Setenv("BASHY_SPRINT_DIR", dir)
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	isolateNeedsStore(t)
	cat := fleet.New()
	for name, nick := range map[string]string{"yara-tm": "Gita", "silas-tm": "Rilke"} {
		a, ok := cat.Agent(name)
		if !ok {
			t.Fatal(name)
		}
		a.Nick = nick
		if err := cat.SaveAgent(a); err != nil {
			t.Fatal(err)
		}
		if _, err := p.Bind(t.Context(), name); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := team.AssignAssistant(currentOSUser(), "silas-tm"); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	live := func(name string) string {
		return fmt.Sprintf(`,"lease":{"holder":%q,"at":%q}`, name, now.Format(time.RFC3339))
	}
	write := func(first, second string) {
		data := fmt.Sprintf(`{"stories":[
 {"id":1014,"column":"backlog","owner":"yara-tm","title":"Roles"%s},
 {"id":1009,"column":"doing","owner":"silas-tm","title":"Guide"%s},
 {"id":1005,"column":"doing","owner":"silas-tm","title":"Pages"%s},
 {"id":1003,"column":"doing","title":"Old","lease":{"holder":"yara-tm","at":"2001-01-01T00:00:00Z"}},
 {"id":995,"column":"done","title":"Ended"%s}]}`, live("yara-tm"), first, second, live("silas-tm"))
		if err := os.WriteFile(filepath.Join(dir, "queue.json"), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		s.boards.forget()
	}
	write(live("silas-tm"), "")
	for _, c := range []room.Card{
		{ID: "yara-tm", Member: "yara-tm", Mode: "foreman", Nick: "Gita"},
		{ID: "silas-tm", Member: "silas-tm", Mode: "interactive", Nick: "Rilke", Task: "Review guide"},
		{ID: "child-1", Member: "silas-tm", Mode: "oneshot", Sprint: 1009, LaunchedBy: "silas-tm", Task: "Child work"},
		{ID: "child-expired", Member: "yara-tm", Mode: "external", Task: "Old work", LeaseUntil: now.Add(-time.Minute).Format(time.RFC3339)},
	} {
		c.PID = os.Getpid()
		c.Joined = now.Format(time.RFC3339)
		if err := room.Join(c); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { room.Leave(c.ID) })
	}
	old := collectBoardFn
	t.Cleanup(func() { collectBoardFn = old })
	collectBoardFn = func(ctx context.Context) (*board.Board, error) {
		sources := []board.Source{board.NewSprintSource()}
		for _, src := range board.DefaultSources() {
			if src.Name() == "dashboard" {
				sources = append(sources, src)
			}
		}
		return board.Collect(ctx, board.Options{All: true}, sources, nil)
	}
	b, base := teamBrowser(t, h, cookie)
	// Accelerate only Team's regular refresh. Both tabs stay mounted.
	useChat(t, b, chromedp.ActionFunc(func(ctx context.Context) error {
		_, err := page.AddScriptToEvaluateOnNewDocument(`const interval=window.setInterval; window.setInterval=(f,t,...a)=>interval(f,t===15000?500:t,...a)`).Do(ctx)
		return err
	}), chromedp.Navigate(base+"/team/"), chromedp.WaitReady("#team-chain-rows .tm-row", chromedp.ByQuery))
	sp, cancel := chromedp.NewContext(b)
	defer cancel()
	if err := chromedp.Run(sp, chromedp.Navigate(base+"/sprint/#all=1")); err != nil {
		t.Fatal(err)
	}
	check := func(ctx context.Context, isTeam, after bool) {
		t.Helper()
		n := 3
		liveID, emptyID := "1009", "1005"
		if after {
			n = 2
			liveID, emptyID = emptyID, liveID
		}
		want := fmt.Sprintf("2 agents live · %d sessions · 3 sprints in Doing · 2 sprints with a live manager", n)
		var got map[string]string
		const snapshot = `(()=>{
			const q=s=>document.querySelector(s), text=e=>e?.textContent||'';
			const out={counts:text(q('#page-counts'))};
			for(const id of [1009,1005,1014,1003,995]){
				const seat=[...document.querySelectorAll('#team-chain-rows [data-role-entry="conductor:'+id+'"]')].at(-1);
				const card=q('.bd-sprint[data-key="sprint:'+id+'"]');
				out[id]=seat?text(seat)+' '+text(seat.closest('.tm-row').querySelector('.tm-name')):text(card?.querySelector('header .st'))+' '+text(card?.querySelector('.manager'));
			}
			for(const id of ['yara-tm','silas-tm','child-1','child-expired']){
				out[id]=text(q('bashy-agents [data-session="'+id+'"]'));
			}
			out.assistant=text(q('#team-chain-rows [data-role-entry="assistant"]')?.closest('.tm-row'));
			out.gita=text(q('#team-chain-rows [data-role-entry="conductor:1014"]')?.closest('.tm-row'));
			out.chain=text(q('#team-chain-rows'));
			return out;
		})()`
		useChat(t, ctx, page.BringToFront(), chromedp.WaitReady("#page-counts", chromedp.ByQuery))
		// The count line changes at once, the session list is fetched after it.
		// Wait for every check, not only for the counts.
		var wrong []string
		fail := func(format string, args ...any) { wrong = append(wrong, fmt.Sprintf(format, args...)) }
		verify := func() {
			wrong = nil
			require := func(id string, words ...string) {
				for _, w := range words {
					if !strings.Contains(got[id], w) {
						fail("%s missing %q in %q", id, w, got[id])
					}
				}
			}
			if got["counts"] != want {
				fail("counts %q want %q", got["counts"], want)
			}
			require(liveID, "doing", "manager live", "Rilke")
			require(emptyID, "doing", "unassigned")
			if strings.Contains(got[emptyID], "Rilke") || strings.Contains(got[emptyID], "silas-tm") {
				fail("historical owner on #%s", emptyID)
			}
			require("1014", "backlog", "manager live", "Gita")
			require("1003", "doing", "manager stale", "Gita")
			if isTeam {
				require("assistant", "Personal assistant", "Working", "Rilke", "Manager of Sprint "+liveID)
				require("gita", "Idle", "Manages Sprint 1014")
				if strings.TrimSpace(got["995"]) != "" || strings.Contains(got["chain"], "Old work") || strings.Count(got["chain"], "Rilke") != 1 || strings.Contains(got["chain"], "2 sessions") == after {
					fail("ended, duplicated or expired Team row")
				}
			} else {
				require("995", "done", "Sprint ended")
				require("yara-tm", "Gita", "idle", "manager", "1014")
				require("silas-tm", "Rilke", "working", "manager", liveID)
				if !after {
					require("child-1", "Rilke", "worker", "1009", "Child work")
				}
				if got["child-expired"] != "" || after && got["child-1"] != "" || strings.Contains(got["995"], "Rilke") {
					fail("expired session or ended manager on Sprint")
				}
			}
		}
		for end := time.Now().Add(8 * time.Second); ; {
			useChat(t, ctx, chromedp.Evaluate(snapshot, &got))
			if verify(); len(wrong) == 0 || time.Now().After(end) {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Logf("team=%t transferred=%t %v", isTeam, after, got)
		for _, w := range wrong {
			t.Error(w)
		}
	}
	check(b, true, false)
	check(sp, false, false)
	room.Leave("child-1")
	write("", live("silas-tm"))
	check(sp, false, true)
	check(b, true, true)
}
