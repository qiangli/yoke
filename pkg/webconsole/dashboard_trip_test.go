package webconsole

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/board"
)

func TestDashboardTrip(t *testing.T) {
	t.Setenv("BASHY_HOME", t.TempDir())
	otel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/traces/select/logsql/query" {
			io.WriteString(w, `[{"span_attr:cmd.name":"build","span_attr:cmd.exit_code":"1"},{"span_attr:cmd.exit_code":"0"}]`)
			return
		}
		io.WriteString(w, `{"data":{"result":[{"metric":{"model":"one","pricing_known":"true"},"value":[1,"0.5"]},{"metric":{"model":"two","pricing_known":"false"},"value":[1,"1.25"]}]},"status":"success"}`)
	}))
	defer otel.Close()
	t.Setenv("BASHY_OTEL_QUERY_URL", otel.URL)
	s := stewardDashboardServer(t.Context())
	h := s.stewardHandler()
	today := time.Now()
	yesterday := today.AddDate(0, 0, -1)
	s.boards.board = &board.Board{Todos: []board.Todo{{Status: "done", Closed: &today}, {Status: "done", Closed: &yesterday}, {Status: "todo"}}}
	s.boards.at = today
	const path = "/api/steward/trip"
	if w := do(h, "GET", path, "192.0.2.1:4321", nil); w.Code != http.StatusForbidden {
		t.Fatalf("remote trip: %d", w.Code)
	}
	w := do(h, "GET", path, "127.0.0.1:4321", nil)
	var trip dashboardTrip
	if err := json.Unmarshal(w.Body.Bytes(), &trip); err != nil || trip.ClosedToday == nil || *trip.ClosedToday != 1 || trip.CostUSD == nil || *trip.CostUSD != 1.75 || !trip.Estimated || len(trip.Failed) != 1 || trip.Failed[0] != "build · exit 1 × 1" {
		t.Fatalf("trip %d: %s err=%v", w.Code, w.Body.String(), err)
	}
}
