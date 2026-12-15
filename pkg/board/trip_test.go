package board

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestTripCostSinceLocalMidnight(t *testing.T) {
	now := time.Date(2026, 12, 14, 2, 0, 0, 0, time.FixedZone("test", -8*3600))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Query().Get("query"), "increase(ycode.llm.cost.dollars[7200s])") {
			fmt.Fprint(w, `{"status":"success","data":{"result":[{"metric":{"pricing_known":"true"},"value":[1,"1.25"]}]}}`)
		} else {
			fmt.Fprint(w, "[]")
		}
	}))
	defer srv.Close()
	t.Setenv("BASHY_OTEL_QUERY_URL", srv.URL)
	trip := CollectTrip(t.Context(), &Board{}, now)
	if trip.CostUSD == nil || *trip.CostUSD != 1.25 || trip.Estimated {
		t.Fatalf("%+v", trip)
	}
}
