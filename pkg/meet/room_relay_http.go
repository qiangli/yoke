package meet

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/qiangli/yoke/pkg/coopauth"
)

type roomRelayPage struct {
	Events []UnreadRecord `json:"events"`
	Next   int            `json:"next"`
}

// Accept only the outpost-signed identity carried by the configured Klatch
// app. Neither a direct Meet app request nor a caller-supplied author can
// masquerade as a post that passed through Klatch.
func handleKlatchRelay(secret []byte, prefix string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if len(secret) == 0 || r.Header.Get("X-Forwarded-Prefix") != prefix || !coopauth.VerifyOutpost(r, secret) {
			writeErr(w, http.StatusForbidden, errGatewayRoom)
			return
		}
		member := r.Header.Get("Remote-User")
		ref := r.PathValue("ref")
		if _, _, err := roomRelayMember(ref, member); err != nil {
			writeErr(w, http.StatusForbidden, err)
			return
		}
		if r.Method == http.MethodPost {
			r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
			var body struct {
				Text      string `json:"text"`
				RequestID string `json:"request_id"`
			}
			if err := decodeBody(r, &body); err != nil {
				apiErr(w, err)
				return
			}
			if body.RequestID == "" {
				writeErr(w, http.StatusBadRequest, errors.New("meet: a relay request ID is required"))
				return
			}
			event, err := PostRoomRelay(ref, member, body.Text, RoomRelayOrigin{Source: RoomRelayKlatch, RequestID: body.RequestID})
			switch {
			case errors.Is(err, errGatewayRoom):
				writeErr(w, http.StatusForbidden, err)
			case errors.Is(err, errRoomRelayConflict):
				writeErr(w, http.StatusConflict, err)
			case err != nil:
				apiErr(w, err)
			default:
				writeJSON(w, http.StatusOK, event)
			}
			return
		}
		readKlatchRelay(w, r, ref, member)
	}
}

func readKlatchRelay(w http.ResponseWriter, r *http.Request, ref, member string) {
	query := r.URL.Query()
	after := 0
	if cursor := query.Get("after"); cursor != "" {
		var err error
		after, err = strconv.Atoi(cursor)
		if err != nil || after < 0 {
			writeErr(w, http.StatusBadRequest, errors.New("meet: invalid relay cursor"))
			return
		}
	}
	wait := time.NewTimer(8 * time.Second)
	defer wait.Stop()
	tick := time.NewTicker(125 * time.Millisecond)
	defer tick.Stop()
	for {
		if _, _, err := roomRelayMember(ref, member); err != nil {
			writeErr(w, http.StatusForbidden, err)
			return
		}
		events, err := readRoomTranscript(ref)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, errors.New("meet: reading relay transcript"))
			return
		}
		page := roomRelayPage{Events: make([]UnreadRecord, 0), Next: min(after, len(events))}
		for page.Next < len(events) && len(page.Events) < 20 {
			event := events[page.Next]
			page.Next++
			// This is a group feed. Targeted messages and operational events
			// belong in Meet and never become group deliveries.
			if addressedEvent(event) || (event.Kind != "human" && event.Kind != "message" && event.Kind != "turn") {
				continue
			}
			page.Events = append(page.Events, UnreadRecord{Seq: int64(page.Next), Event: event})
		}
		if len(page.Events) > 0 || page.Next != after || query.Get("wait") != "1" {
			writeJSON(w, http.StatusOK, page)
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-wait.C:
			writeJSON(w, http.StatusOK, page)
			return
		case <-tick.C:
		}
	}
}
