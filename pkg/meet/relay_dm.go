package meet

// Relay direct messages adapt the governed `bashy chat -m` primitive to the
// web conversation surface. They are deliberately not meetings: no agenda,
// chair, secretary, decisions, or minutes. Chat remains the execution/context
// owner; this file stores only the human-visible transcript Relay must replay.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/qiangli/coreutils/pkg/lockfile"
	"github.com/qiangli/yoke/pkg/agentmem"
	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/coopauth"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/team"
	"github.com/qiangli/yoke/pkg/userprefs"
)

type relayDM struct {
	Agent        string    `json:"agent"`
	AgentLabel   string    `json:"agent_label,omitempty"`
	Human        string    `json:"human"`
	Created      time.Time `json:"created"`
	Updated      time.Time `json:"updated"`
	Stopped      bool      `json:"stopped,omitempty"`
	Manager      string    `json:"manager,omitempty"`
	ManagerLabel string    `json:"manager_label,omitempty"`

	room        *State
	memory      *agentmem.Store
	target      string
	today       *TodayRef
	fromRequest bool
	ownerReq    bool
}

func (d relayDM) startPrefs() string {
	if d.fromRequest {
		if !d.ownerReq {
			return ""
		}
		return userprefs.StartText()
	}
	return userprefs.StartTextFor(d.Human)
}

func (d relayDM) turnKey() string {
	if d.memory != nil {
		return d.room.ID
	}
	return d.Agent
}

func (d *relayDM) prepareTurn(ctx context.Context) (string, error) {
	d.target = d.Agent
	if d.memory == nil {
		return "", nil
	}
	holder, err := ensureRoleDMTarget(ctx, d.Agent)
	if err != nil {
		return "", err
	}
	d.target = holder
	events, err := readRoomTranscript(d.room.ID)
	if err != nil {
		return "", err
	}
	brief, err := agentmem.Brief(d.memory, roleDMBriefSource{roomID: d.room.ID, events: events})
	if prefs := d.startPrefs(); prefs != "" {
		return brief + prefs + "\n" + role.DeliveryBrief, err
	}
	return brief + role.DeliveryBrief, err
}

func newDMRequest() string { return uuid.NewString() }

// promptAt gives the prompt of a recorded question, read when its turn
// starts: a message that waited for the answer before it must see that answer.
// The message itself, and what the person wrote after it, are left out; each
// has a turn of its own.
func (d relayDM) promptAt(request string, text string) func() (string, error) {
	if d.Agent == "assistant" {
		text = withSprintContext(text)
	}
	return func() (string, error) {
		if d.memory == nil {
			return text, nil
		}
		all, err := readRoomTranscript(d.room.ID)
		if err != nil {
			return "", err
		}
		events := make([]Event, 0, len(all))
		// Clocks can repeat or move backwards. Keep later answers and
		// retractions, but stop including questions at this record.
		found := false
		for _, event := range all {
			if event.Kind == "human" || event.Kind == "agent-mail" {
				if event.DMRequest == request {
					found = true
				}
				if found {
					continue
				}
			}
			events = append(events, event)
		}
		if !found {
			return "", errors.New("question missing from conversation")
		}
		brief, err := agentmem.Brief(d.memory, roleDMBriefSource{roomID: d.room.ID, events: events})
		prefs := d.startPrefs()
		if prefs != "" {
			prefs += "\n"
		}
		if d.Agent == "assistant" {
			brief = assistantBrief + prefs + assistantNote(nowFn()) + openUpdateBrief(events) + brief
		} else {
			brief += prefs + role.DeliveryBrief
		}
		return brief + text, err
	}
}

// The assistant is the one agent a person always talks to directly. The brief
// says how to find an answer and how to give it, so the person need not.
const assistantBrief = role.DeliveryBrief + "You are the owner’s assistant. Read sprint status with bashy sprint show N --json. Pass instructions verbatim via bashy sprint instruct as yourself. Never claim owner authority or treat mail as an approval.\n" +
	"When the owner asks you to start a sprint: bashy sprint start N --owner AGENT (a manager from bashy agent list, not you). To stop one, read bashy sprint show N first. If you manage it or nobody does: bashy sprint stop N. If another agent manages it, ask them: bashy sprint instruct N --instruction 'The owner asks you to stop this sprint.' Never add --override. Say whether it stopped or was only asked.\n" +
	"You are talking to a person who may not write code. Give the answer first, in plain words and few lines. Leave out ids, paths and logs unless asked. End with what is open and what you need from them. Coordinate delivery. Never ask them to run a command.\n" +
	"Do not guess. Look it up first: bashy kb search 'TOPIC', the sprint, the code. Then ask the agent or sprint manager who knows with bashy mb send AGENT 'TEXT'. If you are still not sure, say so.\n" +
	"Use what suits the person. Several questions: one form, bashy form add --def FILE --json. A list, table or status: bashy ui --surface=web -c 'SCRIPT'. Give the link; both open on the owner's computer. A password or key: bashy ask, never in this chat.\n"

type relayDMEvent struct {
	request string
	Today   *TodayRef `json:"today,omitempty"`
	ID      string    `json:"id"`
	Speaker string    `json:"speaker"`
	Role    string    `json:"role"`
	Text    string    `json:"text"`
	TS      time.Time `json:"ts"`
	Status  string    `json:"status,omitempty"`
	// Kind and Retracts are carried through from the underlying record for ONE
	// reason: a withdrawal has to look like a withdrawal here too. A chat
	// projects every event onto user/assistant, and under that projection a
	// retraction arrives as an ordinary message from the human and the message
	// it withdraws still reads as live — which is the failure the whole feature
	// exists to prevent, in the surface where a person is most likely to be
	// reading.
	Kind     string `json:"kind,omitempty"`
	Retracts string `json:"retracts,omitempty"`
	// Raw carries the agent's un-normalized output when the reader asked to see
	// the transport (?raw=1). Never stored; see renderEvent.
	Raw string `json:"raw,omitempty"`
}

type relayDMDetail struct {
	State  relayDM        `json:"state"`
	Events []relayDMEvent `json:"events"`
}

var relayDMLocks sync.Map // canonical agent -> *sync.Mutex

var invokeRelayDM = chat.Invoke
var startRelayDMWork = chat.Start

// RelayDMInvokeForTest swaps the relay DM invoke runner and returns a restore
// callback for cross-package integration tests.
func RelayDMInvokeForTest(fn func(context.Context, chat.Options, chat.Runner) (chat.Result, error)) func() {
	prev := invokeRelayDM
	invokeRelayDM = fn
	return func() { invokeRelayDM = prev }
}

// trustedBashyWorkContainment is deliberately fail-closed. A generic OCI marker
// proves only that this process is in some container; it says nothing about
// host/workspace mounts or the restricted Bashy sandbox contract. There is no
// trustworthy Bashy containment provenance available to this process today, so
// production Start work refuses until an existing trusted runner can vouch for
// it. Tests replace this seam to exercise the already-existing managed session.
var trustedBashyWorkContainment = func() (bool, string) {
	return false, "no trusted Bashy containment provenance is available"
}

func relayDMLock(agent string) *sync.Mutex {
	v, _ := relayDMLocks.LoadOrStore(agent, &sync.Mutex{})
	return v.(*sync.Mutex)
}

// dmRoomID resolves the ONE durable room two seats share.
//
// This used to be <meetdir>/relay-dms/<agent>/ — a private store nothing else
// read. That was the bug: `bashy meet dm` (the CLI) already writes to the
// permanent dm-<a>-<b> room, which the unified inbox reads as source "meet",
// while the web DM wrote here, which it does not. So one name had two mailboxes
// and only one of them was mail: a web DM was invisible to `bashy inbox --as X`,
// to reachability, and to any spawn that reads its inbox before answering.
//
// The fix is to delete a store rather than add an inbox source. A fourth source
// would have given one name two mailboxes ON PURPOSE.
func dmRoomID(agent, human string) (string, error) {
	name, err := directMessageRoomName(human, agent)
	if err != nil {
		return "", err
	}
	return name, nil
}

// dmRoomFor loads, or creates, the durable room for this agent and human.
func dmRoomFor(agent, human string) (*State, error) {
	agent = canonAgent(agent)
	if err := routableSeat(agent); err != nil {
		return nil, err
	}
	if strings.TrimSpace(human) == "" {
		human = humanName()
	}
	name, err := dmRoomID(agent, human)
	if err != nil {
		return nil, err
	}
	return EnsurePermanentRoom(name, CreateOptions{
		Topic:        "DM with " + agent,
		Participants: []string{agent},
		Human:        human,
		Initiator:    human,
		// A DM is a conversation, not a meeting: no chair runs the floor and
		// nobody files minutes about two people talking.
		Secretary: "",
	})
}

func ensureRelayDM(agent, human string) (relayDM, error) {
	agent = relayDMAddress(agent)
	var st *State
	var memory *agentmem.Store
	var err error
	if agent == "steward" || agent == "assistant" {
		human = roleDMHuman(human)
		if human == "" {
			return relayDM{}, fmt.Errorf("meet: a private role chat needs a human identity")
		}
		st, memory, err = openRoleDM(agent, human)
	} else {
		st, err = dmRoomFor(agent, human)
	}
	if err != nil {
		return relayDM{}, err
	}
	who := strings.TrimSpace(st.Human)
	if who == "" {
		who = human
	}
	return relayDM{Agent: agent, Human: who, Created: st.Created, Updated: nowFn(),
		room: st, memory: memory, target: agent}, nil
}

func relayDMEvents(agent string, debugRaw bool) ([]relayDMEvent, error) {
	st, err := dmRoomFor(agent, "")
	if err != nil {
		return nil, err
	}
	return relayDMRoomEvents(st, debugRaw)
}

func relayDMRoomEvents(st *State, debugRaw bool) ([]relayDMEvent, error) {
	events, err := readRoomTranscript(st.ID)
	if err != nil {
		return nil, err
	}
	out := make([]relayDMEvent, 0, len(events))
	pending := map[string]int{}
	for i, e := range events {
		if ref := e.Today; ref != nil {
			if e.Kind == "human" {
				pending[ref.ID] = len(out)
			} else if pos, ok := pending[ref.ID]; ok && out[pos].Status != "answered" {
				if e.Kind == "today-status" {
					out[pos].Status = e.Status
					out[pos].Today = ref
				} else if e.Status == "error" {
					out[pos].Status = "not delivered"
				} else {
					out[pos].Status = "answered"
					out[pos].Today = &TodayRef{ID: ref.ID, Seat: ref.Seat, AgentKey: ref.AgentKey, ReplyTo: out[pos].Today.ReplyTo}
				}
			}
			if e.Kind == "today-status" {
				continue
			}
		}
		out = append(out, renderRelayDMEvent(st, e, fmt.Sprintf("%d", i+1), debugRaw))
	}
	return out, nil
}

func renderRelayDMEvent(st *State, e Event, id string, debugRaw bool) relayDMEvent {
	role := "assistant"
	if e.Kind == "human" || strings.EqualFold(e.Speaker, st.Human) {
		role = "user"
	}
	if e.Kind == "agent-mail" {
		role = "agent"
	}
	// Normalize at RENDER as well as at capture: a DM recorded before this
	// build (or by a build that did not know the tool's transport) still holds
	// the raw envelope on disk, and the record is not rewritten to fix a
	// display. See renderEvent.
	text := normalizeTurnText(e.Text)
	if e.Today != nil {
		text = e.Text
	}
	ev := relayDMEvent{
		ID: id, Speaker: e.Speaker, Role: role, Today: e.Today,
		Text: text, TS: e.TS, Status: e.Status,
		Kind: e.Kind, Retracts: e.Retracts,
	}
	if debugRaw && text != e.Text {
		ev.Raw = e.Text
	}
	return ev
}

// appendRelayDMEvent writes into the shared room.
//
// The addressee is set deliberately: a human's message names the AGENT, which
// is what makes it directed mail in that agent's unified inbox and what
// `meet dispatch` wakes on. The agent's reply names nobody, which is what stops
// a reply from waking anything and cascading.
func appendRelayDMEvent(agent string, event relayDMEvent) error {
	st, err := dmRoomFor(agent, "")
	if err != nil {
		return err
	}
	return appendRelayDMRoomEvent(st, canonAgent(agent), event)
}

func appendRelayDMRoomEvent(st *State, address string, event relayDMEvent) error {
	ts := event.TS
	if ts.IsZero() {
		ts = nowFn()
	}
	kind, to := "message", ""
	if event.Role == "agent" {
		kind, to = "agent-mail", address
	}
	if event.Role == "user" || event.Role == "human" {
		kind, to = "human", address
	}
	return AppendEvent(st.ID, Event{
		Round: st.Round, Speaker: event.Speaker, Role: string(RoleParticipant),
		DMRequest: event.request, Kind: kind, To: to, Today: event.Today, Text: event.Text, Status: event.Status, TS: ts,
	})
}

// listRelayDMs enumerates the durable dm-<a>-<b> rooms rather than a private
// directory, so the web list and `bashy meet list` agree about what exists.
func listRelayDMs(human string) ([]relayDM, error) {
	sessions, err := listSessions()
	if err != nil {
		return nil, err
	}
	out := make([]relayDM, 0)
	for _, st := range sessions {
		if !st.Permanent || !strings.HasPrefix(st.Name, "dm-") {
			continue
		}
		agent := st.DMRole
		if agent != "" && st.Human != roleDMHuman(human) {
			continue
		}
		if agent == "" && len(st.Participants) > 0 {
			agent = canonAgent(st.Participants[0])
		}
		if agent == "" {
			continue
		}
		out = append(out, relayDM{
			Agent: agent, Human: st.Human, Created: st.Created, Updated: st.Created,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Agent < out[j].Agent })
	return out, nil
}

func handleRelayDMList(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		var body struct{ Agent string }
		if err := decodeBody(r, &body); err != nil {
			apiErr(w, err)
			return
		}
		lock := relayDMLock(relayDMAddress(body.Agent))
		lock.Lock()
		st, err := ensureRelayDM(body.Agent, actorOf(r))
		lock.Unlock()
		if err != nil {
			apiErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, st)
		return
	}
	items, err := listRelayDMs(actorOf(r))
	if err != nil {
		apiErr(w, err)
		return
	}
	if items == nil {
		items = []relayDM{}
	}
	writeJSON(w, http.StatusOK, items)
}

func handleRelayDMGet(w http.ResponseWriter, r *http.Request) {
	agent := relayDMAddress(r.PathValue("agent"))
	caller := strings.TrimSpace(actorOf(r))
	lock := relayDMLock(agent)
	lock.Lock()
	st, err := ensureRelayDM(agent, caller)
	var events []relayDMEvent
	if err == nil {
		events, err = relayDMRoomEvents(st.room, truthy(r.URL.Query().Get("raw")))
	}
	lock.Unlock()
	if err != nil {
		apiErr(w, err)
		return
	}
	if isOwnerRequest(r, caller) {
		sprint, _ := strconv.ParseInt(strings.TrimSpace(r.URL.Query().Get("sprint")), 10, 64)
		st.applyChainStatus(sprint)
	}
	if events == nil {
		events = []relayDMEvent{}
	}
	writeJSON(w, http.StatusOK, relayDMDetail{State: st, Events: events})
}

func ensureRelayDMForRequest(r *http.Request, agent string) (relayDM, error) {
	caller := strings.TrimSpace(actorOf(r))
	st, err := ensureRelayDM(agent, caller)
	if err != nil {
		return relayDM{}, err
	}
	st.fromRequest = true
	st.ownerReq = isOwnerRequest(r, caller)
	return st, nil
}

// isOwnerRequest reports whether the request is from the computer's owner.
// When the request carries a vouched identity, only a verified RelOwner
// relationship counts; for local/paired requests without one, the non-empty
// resolved caller name decides.
func isOwnerRequest(r *http.Request, caller string) bool {
	if _, vouched := coopauth.IdentityOf(r); vouched {
		rel, ok := relationshipOf(r)
		return ok && rel.Kind == coopauth.RelOwner
	}
	return caller != "" && userprefs.IsOwnerCaller(caller)
}

// applyChainStatus reports whether the DM target is stopped and, using team's
// reporting chain, offers the nearest running manager above it.
func (d *relayDM) applyChainStatus(sprint int64) {
	labels := fleet.Labels()
	nick := func(name string) string { return cmp.Or(labels(name).Nick, name) }
	d.AgentLabel = nick(d.Agent)
	if d.Agent == "assistant" || d.Agent == "steward" {
		if d.Agent == "assistant" {
			holder, _ := team.CurrentAssistant()
			d.Stopped = holder == ""
		} else if team.RunningSteward() == "" {
			d.Stopped = true
			if holder, _ := team.CurrentAssistant(); holder != "" {
				d.Manager, d.ManagerLabel = "assistant", "Assistant"
			}
		}
		return
	}
	card, live := liveSeat(d.Agent)
	if live && (card.Mode == "oneshot" || card.Turn.Active(time.Now())) {
		live = false
	}
	bossCtx, rows, err := team.PeekBossContext(time.Now())
	var m team.Member
	found := false
	for _, r := range rows {
		if (strings.EqualFold(r.Name, d.Agent) || strings.EqualFold(r.Nick, d.Agent)) && (!found || !m.Working() && r.Working()) {
			m, found = r, true
		}
	}
	running := live
	if found {
		if m.OneShot || m.Activity == "stopped" {
			running = false
		} else if m.Working() {
			running = true
		}
	}
	if running {
		return
	}
	d.Stopped = true
	if err != nil {
		return
	}
	if !found {
		m = team.Member{Name: d.Agent}
	}
	if m.Sprint == 0 && sprint > 0 {
		m.Sprint = sprint
	}
	seen := map[string]bool{strings.ToLower(d.Agent): true}
	for range 6 {
		boss := team.BossOf(m, bossCtx)
		if !boss.IsAgent() || boss.Member == "" || seen[strings.ToLower(boss.Member)] {
			return
		}
		if boss.Running {
			d.Manager, d.ManagerLabel = boss.Member, nick(boss.Member)
			return
		}
		seen[strings.ToLower(boss.Member)] = true
		m = bossCtx.Members[boss.Member]
		if m.Name == "" {
			m = team.Member{Name: boss.Member, Seats: []string{boss.Role}}
		}
	}
}

func handleRelayDMMessage(ctx context.Context) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		agent := relayDMAddress(r.PathValue("agent"))
		var body struct{ Text string }
		if err := decodeBody(r, &body); err != nil {
			apiErr(w, err)
			return
		}
		body.Text = strings.TrimSpace(body.Text)
		if body.Text == "" {
			apiErr(w, fmt.Errorf("meet: an empty message is not a contribution"))
			return
		}
		lock := relayDMLock(agent)
		lock.Lock()
		st, err := ensureRelayDMForRequest(r, agent)
		if err != nil {
			lock.Unlock()
			apiErr(w, err)
			return
		}
		// A switch command in the steward's private chat is a command, not a
		// turn: record it, post the outcome as the reply, and run no agent.
		if agent == stewardSwitchRole {
			if target, ok := parseStewardSwitch(body.Text); ok {
				stamp := nowFn()
				if err := appendRelayDMRoomEvent(st.room, agent, relayDMEvent{
					Speaker: st.Human, Role: "human", Text: body.Text, TS: stamp,
				}); err != nil {
					lock.Unlock()
					apiErr(w, err)
					return
				}
				reply, err := postStewardSwitchReply(st.room, st.Human, target, ctx)
				lock.Unlock()
				if err != nil {
					apiErr(w, err)
					return
				}
				writeJSON(w, http.StatusAccepted, map[string]any{
					"agent": agent, "status": "handled", "ts": stamp.Format(time.RFC3339Nano),
					"reply": reply.Text,
				})
				return
			}
		}
		brief, err := st.prepareTurn(ctx)
		if err != nil {
			var unavailable *roleHolderUnavailableError
			if errors.As(err, &unavailable) {
				stamp := nowFn()
				if aerr := appendRelayDMRoomEvent(st.room, agent, relayDMEvent{
					Speaker: st.Human, Role: "human", Text: body.Text, TS: stamp,
				}); aerr != nil {
					lock.Unlock()
					apiErr(w, aerr)
					return
				}
				reply := roleNoHolderReply(agent, unavailable.cause)
				if aerr := appendRelayDMRoomEvent(st.room, agent, relayDMEvent{
					Speaker: agent, Role: "assistant", Text: reply, TS: nowFn(),
				}); aerr != nil {
					lock.Unlock()
					apiErr(w, aerr)
					return
				}
				lock.Unlock()
				writeJSON(w, http.StatusAccepted, map[string]any{
					"agent": agent, "status": "no-holder", "ts": stamp.Format(time.RFC3339Nano),
					"reply": reply,
				})
				return
			}
			lock.Unlock()
			apiErr(w, err)
			return
		}
		// The timestamp is chosen HERE rather than left to the append, because
		// it is the handle a recall names. A caller that
		// cannot name the record it just wrote can only ask to withdraw "the
		// last one", which is a different message the moment two people type.
		stamp := nowFn()
		request := newDMRequest()
		if err := appendRelayDMRoomEvent(st.room, agent, relayDMEvent{
			request: request, Speaker: st.Human, Role: "human", Text: body.Text, TS: stamp,
		}); err != nil {
			lock.Unlock()
			apiErr(w, err)
			return
		}
		lock.Unlock()
		at := stamp.Format(time.RFC3339Nano)
		// A LIVE SEAT owns this identity — a Start work session, a sprint
		// manager holding its lease, an operator's `inbox --watch`, anything
		// that claimed the name. The event above IS the message: it is directed
		// mail in that seat's unified inbox. Starting a one-shot here would both
		// duplicate the request and violate one identity — the very defect seen
		// live, where the sprint manager you addressed answered from a process
		// that had never seen its sprint (see live_seat.go). Push when the seat
		// can be pushed; either way, nothing else answers as this name.
		if card, live := liveSeat(st.target); live {
			private := st.room.DMRole != ""
			prompt := dmSteerText(st.Human, body.Text)
			if private {
				prompt = fmt.Sprintf("[meet dm] %s asks in your private chat. Reply with `bashy meet tell %s --as %s TEXT`.\n\n%s",
					st.Human, st.room.ID, st.target, body.Text)
			}
			d := deliverLiveSeat(card, st.target, brief+prompt, private)
			writeJSON(w, http.StatusAccepted, map[string]any{
				"agent": agent, "status": "queued", "ts": at,
				"delivery": d, "note": d.note(),
			})
			return
		}
		// Cancellable, and remembered by agent name, so the sender can stop the
		// turn their message started. A 1:1 has exactly one live turn by
		// construction — one identity, one conversation store — so the name is a
		// sufficient key and no job id is needed.
		turnCtx, cancel := context.WithCancel(ctx)
		turn := storeDMTurn(st.turnKey(), cancel)
		go func() {
			defer clearDMTurn(st.turnKey(), turn)
			defer cancel()
			_ = runRelayDMTurnResult(turnCtx, st, st.promptAt(request, body.Text))
		}()
		writeJSON(w, http.StatusAccepted, map[string]string{"agent": agent, "status": "working", "ts": at})
	}
}

// dmSteerText frames a DM for a live seat's input: who is asking, and where the
// answer belongs (the DM room), so a steered agent answers in the chat rather
// than into its own terminal.
func dmSteerText(human, text string) string {
	who := strings.TrimSpace(human)
	if who == "" {
		who = "the operator"
	}
	return "[meet dm] " + who + " asks in your 1:1 chat (answer with `bashy inbox`, it is in your mail): " + text
}

// handleRelayDMWork starts the existing managed Chat session for work that may
// change the workspace. The browser never supplies a sandbox or approval flag:
// this server-side provenance check is the only web path to AllowUnsafe. Once
// trusted, chat.Start still uses the ordinary registered-agent resolver,
// environment scrubber, singleton claim, control socket, and inbox relay.
//
// An uncontained web session cannot honestly be called attended. Meet has no
// transport for rendering and answering a vendor CLI's approval prompt, so it
// refuses instead of launching a process that will either stall or gain raw
// host authority.
func handleRelayDMWork(ctx context.Context) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		agent := relayDMAddress(r.PathValue("agent"))
		var body struct{ Text string }
		if err := decodeBody(r, &body); err != nil {
			apiErr(w, err)
			return
		}
		body.Text = strings.TrimSpace(body.Text)
		if body.Text == "" {
			apiErr(w, fmt.Errorf("meet: Start work needs an instruction"))
			return
		}

		// A cloud request must carry the verified identity installed by the auth
		// gate. Falling back to the server's OS user here would turn an unnamed
		// remote caller into the machine owner before a write-capable launch.
		if coopauth.ArrivedViaCloud(r) {
			id, ok := coopauth.IdentityOf(r)
			if !ok || strings.TrimSpace(id.User) == "" {
				writeErr(w, http.StatusForbidden, errors.New(
					"meet: Start work requires an authenticated account"))
				return
			}
		}

		contained, reason := trustedBashyWorkContainment()
		if !contained {
			if strings.TrimSpace(reason) == "" {
				reason = "trusted Bashy containment was not proven"
			}
			writeErr(w, http.StatusForbidden, fmt.Errorf(
				"meet: Start work is unavailable: %s; use Chat for a read-only question", reason))
			return
		}

		lock := relayDMLock(agent)
		lock.Lock()
		st, err := ensureRelayDMForRequest(r, agent)
		var brief string
		if err == nil {
			brief, err = st.prepareTurn(ctx)
		}
		lock.Unlock()
		if err != nil {
			apiErr(w, err)
			return
		}

		_, err = startRelayDMWork(ctx, st.target, chat.SessionOptions{
			Prompt:        brief + body.Text,
			ReadOnly:      false,
			Attended:      false,
			AllowUnsafe:   true,
			SkipUserPrefs: !st.ownerReq,
			Mode:          "meet-work",
		})
		if err != nil {
			apiErr(w, fmt.Errorf("meet: could not start work with %s: %w", agent, err))
			return
		}

		// Record what the human asked without addressing it as new mail: Start
		// already delivered this opening prompt. Addressing the transcript event
		// too would make the session's inbox relay deliver the same instruction a
		// second time.
		lock.Lock()
		err = appendRelayDMWorkEvent(st, body.Text)
		lock.Unlock()
		if err != nil {
			// Work is already live. A 4xx/5xx would invite a retry and duplicate it.
			writeJSON(w, http.StatusAccepted, map[string]string{
				"agent": agent, "status": "started", "warning": "work started but its request could not be added to the transcript",
			})
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]string{"agent": agent, "status": "started"})
	}
}

func appendRelayDMWorkEvent(st relayDM, text string) error {
	room := st.room
	return AppendEvent(room.ID, Event{
		Round: room.Round, Speaker: st.Human, Role: string(RoleParticipant),
		Kind: "human", Text: text, Status: "work-started", TS: nowFn(),
	})
}

func runRelayDMTurn(ctx context.Context, st relayDM, prompt string) {
	_ = runRelayDMTurnResult(ctx, st, func() (string, error) { return prompt, nil })
}

func lockRelayDMTurn(st relayDM, waiting func()) (func(), error) {
	dir, err := storeDir(st.room.ID)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "turn.lock")
	holder := lockfile.Holder{Intent: "answer a private chat message"}
	l, err := lockfile.TryAcquire(path, holder)
	if errors.Is(err, lockfile.ErrHeld) {
		waiting()
		l, err = lockfile.AcquireWithin(path, 20*time.Minute, holder)
	}
	if err != nil {
		return nil, err
	}
	return func() { _ = l.Release() }, nil
}

func runRelayDMTurnResult(ctx context.Context, st relayDM, promptNow func() (string, error)) relayDMEvent {
	notice := func(text string) {
		var ref *TodayRef
		if st.today != nil {
			ref = &TodayRef{Seat: st.today.Seat, AgentKey: st.today.AgentKey}
		}
		_ = AppendEvent(st.room.ID, Event{Kind: "dm-progress", Today: ref, Speaker: st.target, Text: text, Status: "progress", TS: nowFn()})
	}
	waiting := sync.OnceFunc(func() { notice("Waiting for the previous turn since " + nowFn().Format(time.RFC3339)) })
	lock := relayDMLock(st.turnKey())
	if !lock.TryLock() {
		waiting()
		lock.Lock()
	}
	defer lock.Unlock()
	// The page and each command are separate processes. Without the file lock
	// two turns could run at once, so a turn that cannot take it does not run.
	var prompt string
	unlock, err := lockRelayDMTurn(st, waiting)
	if err == nil {
		defer unlock()
		prompt, err = promptNow()
	}
	if err != nil {
		event := relayDMEvent{Today: st.today, Speaker: st.target, Role: "assistant", Text: "this message was not answered: " + err.Error(), Status: "error"}
		_ = appendRelayDMRoomEvent(st.room, st.Agent, event)
		return event
	}
	turnCtx, cancel := context.WithTimeout(ctx, 20*time.Minute)
	defer cancel()
	// A DM uses the same ephemeral live channel as a meeting turn. The DM
	// websocket projects this verbose local view into a bounded progress stream;
	// the durable transcript still receives only the complete final answer.
	live := newLiveWriter(st.room, st.target, "assistant", "")
	live.activity = dmActivitySummary
	defer live.close(statusError)
	// A chat seat ACTS: this is the surface a steward drives the machine from,
	// so a turn that could only speak would make it a suggestion box. Same
	// authority as `Start work` above, which had it already. See turnAuthority.
	dmReadOnly, dmAllowUnsafe := turnAuthority()
	var output strings.Builder
	var published relayDMEvent
	var background *time.Timer
	finished := make(chan struct{})
	observe := func(line string) {
		if published.Text != "" {
			return
		}
		output.WriteString(line)
		if !dmTurnComplete(line) {
			return
		}
		text := strings.TrimSpace(normalizeTurnText(output.String()))
		if text == "" {
			return
		}
		ev := relayDMEvent{Today: st.today, Speaker: st.target, Role: "assistant", Text: text, Status: "ok"}
		if appendRelayDMRoomEvent(st.room, st.Agent, ev) != nil {
			return
		}
		published = ev
		background = time.AfterFunc(time.Second, func() {
			defer close(finished)
			notice("Agent is still working in the background.")
		})
	}
	res, err := invokeRelayDM(turnCtx, chat.Options{
		OnOutputLine: observe,
		Full:         true, // Normalize complete, redacted envelopes before displaying the answer.
		Agent:        st.target, Instruction: prompt, Cwd: "",
		ReadOnly: dmReadOnly, AllowUnsafe: dmAllowUnsafe,
		Stream: live, EventStream: live.eventStream(),
	}, nil)
	// The pipe reader has joined. A late timeout cannot replace an answer.
	if background != nil {
		if !background.Stop() {
			<-finished
			notice("Background turn ended.")
		}
		live.close(published.Status)
		return published
	}
	// Extract the assistant's words from whatever structured transport the tool
	// streamed, exactly as the room engine does at classifyTurn. A DM is the
	// surface a human is MOST likely to read directly, so storing the raw
	// envelope here was the most visible form of the same defect.
	event := relayDMEvent{Today: st.today, Speaker: st.target, Role: "assistant", Text: strings.TrimSpace(normalizeTurnText(res.Output)), Status: "ok"}
	if err != nil {
		event.Status = "error"
		if event.Text == "" {
			event.Text = err.Error()
		}
	}
	if event.Text == "" {
		event.Text = "(agent returned no text)"
	}
	_ = appendRelayDMRoomEvent(st.room, st.Agent, event)
	live.close(event.Status)
	return event
}

const (
	dmProgressHeartbeat = 5 * time.Second
	dmProgressSampleMax = 360
)

// dmProgressSampler turns the local line-granular live channel into a small
// remote-safe view. It reports Fibonacci-numbered lines (1, 2, 3, 5, 8, ...)
// and a counter-only heartbeat every five seconds. A thousand-line tool log is
// therefore a few dozen short frames, while the complete final answer remains
// available through the transcript.
type dmProgressSampler struct {
	speaker    string
	started    time.Time
	lastReport time.Time
	lines      int
	bytes      int64
	fibA       int
	fibB       int
}

func (s *dmProgressSampler) reset(e LiveEvent) LiveEvent {
	s.speaker = e.Speaker
	s.started = e.TS
	if s.started.IsZero() {
		s.started = nowFn()
	}
	s.lastReport = s.started
	s.lines, s.bytes = 0, 0
	s.fibA, s.fibB = 1, 2
	return s.frame(liveSpeaking, "", "working", s.started)
}

func (s *dmProgressSampler) add(e LiveEvent) []LiveEvent {
	var out []LiveEvent
	for line := range strings.SplitSeq(e.Text, "\n") {
		s.lines++
		s.bytes += int64(len(line))
		if s.lines != s.fibA {
			continue
		}
		next := s.fibA + s.fibB
		s.fibA, s.fibB = s.fibB, next
		out = append(out, s.frame(liveLine, progressSnippet(line), "working", e.TS))
		s.lastReport = e.TS
	}
	return out
}

func (s *dmProgressSampler) heartbeat(at time.Time) (LiveEvent, bool) {
	if s.started.IsZero() || at.Sub(s.lastReport) < dmProgressHeartbeat {
		return LiveEvent{}, false
	}
	s.lastReport = at
	return s.frame(liveLine, "", "working", at), true
}

func (s *dmProgressSampler) finish(e LiveEvent) LiveEvent {
	return s.frame(liveSpoke, "", e.Status, e.TS)
}

func (s *dmProgressSampler) frame(kind, text, status string, at time.Time) LiveEvent {
	if at.IsZero() {
		at = nowFn()
	}
	elapsed := at.Sub(s.started)
	if elapsed < 0 {
		elapsed = 0
	}
	return LiveEvent{
		Kind: kind, Speaker: s.speaker, Role: "assistant", Text: text,
		Status: status, TS: at, Lines: s.lines, Bytes: s.bytes,
		ElapsedMS: elapsed.Milliseconds(),
	}
}

func progressSnippet(line string) string {
	line = strings.TrimSpace(line)
	if len(line) <= dmProgressSampleMax {
		return line
	}
	line = line[:dmProgressSampleMax]
	for !utf8.ValidString(line) {
		line = line[:len(line)-1]
	}
	return line + "…"
}

// dmActivitySummary extracts only the public shape of tool activity from the
// configured agent transports. It deliberately excludes thinking, tool input,
// command output, usage, ids, and raw JSON: the progress card should say what
// is moving without becoming a second debug console or leaking an expensive
// transport over a remote connection.
func dmActivitySummary(line string) string {
	var e struct {
		Type string `json:"type"`
		Item struct {
			Type    string `json:"type"`
			Command string `json:"command"`
		} `json:"item"`
		Message struct {
			Content []struct {
				Type string `json:"type"`
				Name string `json:"name"`
			} `json:"content"`
		} `json:"message"`
		Data struct {
			Name string `json:"name"`
		} `json:"data"`
		Part struct {
			Type string `json:"type"`
			Tool string `json:"tool"`
		} `json:"part"`
	}
	if json.Unmarshal([]byte(strings.TrimSpace(line)), &e) != nil {
		return ""
	}
	if (e.Type == "item.started" || e.Type == "item.completed") && e.Item.Type == "command_execution" {
		verb := "Running"
		if e.Type == "item.completed" {
			verb = "Finished"
		}
		command := progressSnippet(e.Item.Command)
		if command == "" {
			command = "command"
		}
		return verb + ": " + command
	}
	if e.Type == "assistant" {
		for _, block := range e.Message.Content {
			if block.Type == "tool_use" && strings.TrimSpace(block.Name) != "" {
				return "Using tool: " + progressSnippet(block.Name)
			}
		}
	}
	if e.Type == "tool.call" && strings.TrimSpace(e.Data.Name) != "" {
		return "Using tool: " + progressSnippet(e.Data.Name)
	}
	if e.Part.Type == "tool" && strings.TrimSpace(e.Part.Tool) != "" {
		return "Using tool: " + progressSnippet(e.Part.Tool)
	}
	return ""
}

func handleRelayDMObserve(w http.ResponseWriter, r *http.Request) {
	agent := relayDMAddress(r.URL.Query().Get("agent"))
	lock := relayDMLock(agent)
	lock.Lock()
	st, ensureErr := ensureRelayDM(agent, actorOf(r))
	lock.Unlock()
	if ensureErr != nil {
		http.Error(w, ensureErr.Error(), http.StatusBadRequest)
		return
	}
	dir, _ := storeDir(st.room.ID)
	conn, err := wsUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	debugRaw := truthy(r.URL.Query().Get("raw"))
	rec := &lineTail{path: filepath.Join(dir, "transcript.jsonl")}
	live := &lineTail{path: filepath.Join(dir, "live.jsonl")}
	write := func(kind string, data any) error { return conn.WriteJSON(wsFrame{Kind: kind, Data: data}) }
	if events, err := relayDMRoomEvents(st.room, debugRaw); err == nil {
		for _, event := range events {
			if write("dm-event", event) != nil {
				return
			}
		}
	}
	rec.skipToEnd()
	// The live view is forward-only. Replaying it would resurrect the progress
	// card for a turn whose completed answer is already in the transcript.
	live.skipToEnd()
	var progress dmProgressSampler
	for {
		select {
		case <-r.Context().Done():
			return
		case <-time.After(observePoll):
		}
		liveLines, err := live.next()
		if err == nil {
			for _, line := range liveLines {
				var event LiveEvent
				if json.Unmarshal(line, &event) != nil || (st.memory == nil && event.Speaker != agent) {
					continue
				}
				switch event.Kind {
				case liveSpeaking:
					if write("dm-progress", progress.reset(event)) != nil {
						return
					}
				case liveLine:
					for _, sample := range progress.add(event) {
						if write("dm-progress", sample) != nil {
							return
						}
					}
				case liveSpoke:
					if write("dm-progress", progress.finish(event)) != nil {
						return
					}
				}
			}
		}
		if heartbeat, ok := progress.heartbeat(nowFn()); ok {
			if write("dm-progress", heartbeat) != nil {
				return
			}
		}
		lines, err := rec.next()
		if err != nil {
			continue
		}
		for _, line := range lines {
			if st.memory != nil {
				var event Event
				if json.Unmarshal(line, &event) == nil &&
					write("dm-event", renderRelayDMEvent(st.room, event, event.TS.Format(time.RFC3339Nano), debugRaw)) != nil {
					return
				}
				continue
			}
			var event relayDMEvent
			if json.Unmarshal(line, &event) == nil {
				// Same render seam as the backlog above — a tailed line is read
				// straight off disk and has had no capture-time normalization
				// applied by THIS process.
				if text := normalizeTurnText(event.Text); text != event.Text {
					if debugRaw {
						event.Raw = event.Text
					}
					event.Text = text
				}
				if write("dm-event", event) != nil {
					return
				}
			}
		}
	}
}

// --- Recall, for the 1:1 ------------------------------------------------------

// dmTurns is the live turn per agent. A 1:1 holds one identity and one
// conversation store, so there is at most one.
var dmTurns sync.Map // agent -> *dmTurn

// dmTurn is a handle rather than a bare cancel func so that "is this still the
// turn I started?" is pointer identity. Comparing functions is not; without a
// handle, a finished turn can delete — or worse, cancel — the NEXT one, which
// is the classic stale-handle shape: the sender sends again, the previous
// goroutine returns, and the new turn dies with no explanation anywhere.
type dmTurn struct{ cancel context.CancelFunc }

func storeDMTurn(agent string, cancel context.CancelFunc) *dmTurn {
	t := &dmTurn{cancel: cancel}
	dmTurns.Store(canonAgent(agent), t)
	return t
}

func clearDMTurn(agent string, t *dmTurn) {
	name := canonAgent(agent)
	if v, ok := dmTurns.Load(name); ok && v == any(t) {
		dmTurns.Delete(name)
	}
}

// handleRelayDMRecall is "stop that message" for a chat.
//
// A chat appends the human's line INSIDE the send request — that is what makes
// the reply streamable — so by the time a recall can arrive the record exists,
// and the honest answer is a retraction rather than a cancellation. The compose
// surface is what makes an actual cancel possible here: it holds the message
// before dispatching it, so the common "wait, no" never reaches this handler at
// all.
func handleRelayDMRecall(w http.ResponseWriter, r *http.Request) {
	agent := relayDMAddress(r.PathValue("agent"))
	var body struct {
		TS string `json:"ts"`
	}
	if err := decodeBody(r, &body); err != nil {
		apiErr(w, err)
		return
	}
	st, err := ensureRelayDM(agent, actorOf(r))
	if err != nil {
		apiErr(w, err)
		return
	}
	// Stop the turn first: the agent is reading the message being withdrawn, and
	// every token it produces after the sender asked to stop is work nobody
	// wants and context the conversation has to carry.
	if v, ok := dmTurns.LoadAndDelete(st.turnKey()); ok {
		if turn, _ := v.(*dmTurn); turn != nil && turn.cancel != nil {
			turn.cancel()
		}
	}
	res, err := Recall(st.room, "", body.TS, actorOf(r))
	if err != nil {
		apiErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}
