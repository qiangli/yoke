package cloudboxfake

import (
	"cmp"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	chatPrefix      = "/api/v1/chat/circles/"
	chatPostMax     = 8 << 10
	chatPostTTL     = 7 * 24 * time.Hour
	chatWaitDefault = 25 * time.Second
)

type chatCircleKey struct {
	owner string
	name  string
}

type chatCircle struct {
	posts    map[string]*chatPost
	receipts map[string]chatReceipt
	cursor   uint64
	changed  chan struct{}
	link     *chatStoreLink
}

type chatInput struct {
	Room     string          `json:"room"`
	ID       string          `json:"id"`
	From     string          `json:"from"`
	To       []string        `json:"to"`
	Body     string          `json:"body"`
	Envelope json.RawMessage `json:"envelope,omitempty"`
}

type chatReceipt struct {
	ID        string    `json:"id"`
	ExpiresAt time.Time `json:"expires_at"`
}

type chatPost struct {
	chatInput
	At        time.Time `json:"at"`
	ExpiresAt time.Time `json:"expires_at"`
	Stored    bool      `json:"stored"`

	seq   uint64
	acked map[string]bool
}

func chatError(status int, code, cause, fix string) *apiError {
	e := errf(status, code, "%s", cause)
	e.body.Fix = fix
	return e
}

func (f *Fake) chatCaller(r *http.Request) (*token, *apiError) {
	if bearer, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		if session, ok := f.ownerSessions[bearer]; ok && !session.delegated {
			return &token{email: session.owner}, nil
		}
	}
	caller, e := f.auth(r, ScopeHost, ScopeMembersRead)
	if e != nil {
		e.body.Fix = "retry the API call with a paired outpost or signed-in account bearer"
		return nil, e
	}
	return caller, nil
}

func (f *Fake) chatOwnsSeat(caller *token, seat string) bool {
	name, host, ok := strings.Cut(seat, "@")
	if !ok || name == "" || host == "" || strings.Contains(host, "@") {
		return false
	}
	if caller.host != "" {
		return caller.host == host
	}
	p := f.profiles[caller.email]
	return p != nil && p.ID == host && (name == "product" || name == "human")
}

// Circle names are local to an account. Among the caller's matching circles,
// use a configured store first, then the earliest membership (the invite
// precedes its reciprocal row). This keeps both sides of a fixture on one
// buffer even if they accepted the invitation under the same circle name.
func (f *Fake) chatCircleFor(email, name string) (chatCircleKey, bool) {
	key := chatCircleKey{email, name}
	if name == "owner" || f.chatStoreAddress(key) != "" {
		return key, true
	}
	var chosen *Member
	for _, m := range f.members {
		if m.Circle != name || m.Status != "active" || (m.owner != email && m.Email != email) {
			continue
		}
		if chosen == nil || m.ID < chosen.ID {
			chosen = m
		}
	}
	var storeOwner string
	for _, m := range f.members {
		if m.Circle != name || m.Status != "active" || m.Email != email || f.chatStoreAddress(chatCircleKey{m.owner, name}) == "" {
			continue
		}
		if storeOwner != "" && storeOwner != m.owner {
			return key, false
		}
		storeOwner = m.owner
	}
	if storeOwner != "" {
		return chatCircleKey{storeOwner, name}, true
	}
	if chosen != nil {
		return chatCircleKey{chosen.owner, name}, true
	}
	// An owner can use a circle that has been created on their profile,
	// even while their first invitation is pending.
	if p := f.profiles[email]; p != nil {
		if _, ok := p.Cards[name]; ok {
			return key, true
		}
	}
	for _, m := range f.members {
		if m.owner == email && m.Circle == name {
			return key, true
		}
	}
	return key, false
}

var chatPathIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

func chatPathID(id string) bool {
	return chatPathIDPattern.MatchString(id) && !strings.HasSuffix(id, ".") && filepath.IsLocal(id)
}

func (f *Fake) serveChatCircle(w http.ResponseWriter, r *http.Request) {
	if e := f.routeChatCircle(w, r); e != nil {
		writeErr(w, e)
	}
}

func (f *Fake) routeChatCircle(w http.ResponseWriter, r *http.Request) *apiError {
	name, route, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, chatPrefix), "/")
	if !chatPathID(name) {
		return chatError(400, "invalid_circle", "circle name is invalid", "choose a circle with bashy member ls")
	}
	// Read request bodies before locking. Long polls release the lock while
	// waiting on the circle's signal.
	var input chatInput
	var link chatStoreLink
	seat := r.URL.Query().Get("seat")
	switch {
	case r.Method == http.MethodPost && route == "posts":
		raw, err := io.ReadAll(io.LimitReader(r.Body, chatPostMax+1))
		if len(raw) > chatPostMax {
			return chatError(413, "post_too_large", "the post request exceeds 8 KiB", "shorten the message or envelope and retry POST /posts")
		}
		if err != nil || json.Unmarshal(raw, &input) != nil {
			return chatError(400, "invalid_post", "the post body is not a valid JSON request", "retry POST /posts with room, id, from, to and body")
		}
	case r.Method == http.MethodPost && strings.HasPrefix(route, "posts/") && strings.HasSuffix(route, "/ack"):
		var body struct {
			Seat string `json:"seat"`
		}
		if e := decode(r, &body); e != nil {
			e.body.Fix = "retry POST /posts/{id}/ack with a JSON seat field"
			return e
		}
		seat = body.Seat
	case r.Method == http.MethodPost && route == "store":
		if e := decode(r, &link); e != nil {
			e.body.Fix = "retry POST /store with kind git and a repository address"
			return e
		}
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	caller, e := f.chatCaller(r)
	if e != nil {
		return e
	}
	key, member := f.chatCircleFor(caller.email, name)
	if route == "store" || route == "store/verify" {
		if key.owner != caller.email || caller.host != "" {
			return chatError(403, "owner_required", "only the circle owner account can manage its store", "ask the owner to retry the store API call with their account bearer")
		}
		return f.serveChatStore(w, r, key, route, link)
	}
	if !member {
		return chatError(403, "not_a_member", "the caller has no membership in this circle", "ask the owner to invite you with bashy member add")
	}
	if r.Method == http.MethodPost && route == "posts" {
		seat = input.From
	}
	if !f.chatOwnsSeat(caller, seat) {
		return chatError(403, "seat_forbidden", "the bearer does not speak for the requested seat", "retry the API call with the seat of the paired outpost or signed-in profile")
	}

	switch {
	case r.Method == http.MethodPost && route == "posts":
		return f.postChat(w, r, key, input)
	case r.Method == http.MethodGet && (route == "posts" || route == "wait"):
		return f.readChat(w, r, key, seat, route == "wait")
	case r.Method == http.MethodPost && strings.HasPrefix(route, "posts/") && strings.HasSuffix(route, "/ack"):
		id := strings.TrimSuffix(strings.TrimPrefix(route, "posts/"), "/ack")
		if chatPathID(id) {
			return f.ackChat(w, key, id, seat)
		}
	case r.Method == http.MethodGet && (route == "rooms" || strings.HasPrefix(route, "rooms/")):
		return f.serveChatRooms(w, r, key, seat, route)
	}
	return noChatRoute()
}

func noChatRoute() *apiError {
	return chatError(404, "not_found", "no matching chat route", "retry the request under /api/v1/chat/circles/{circle} with a supported method and path")
}

func (f *Fake) chatCircleState(key chatCircleKey) *chatCircle {
	c := f.chatCircles[key]
	if c == nil {
		c = &chatCircle{
			posts:    make(map[string]*chatPost),
			receipts: make(map[string]chatReceipt),
			changed:  make(chan struct{}),
		}
		f.chatCircles[key] = c
	}
	now := f.now()
	for id, result := range c.receipts {
		if !now.Before(result.ExpiresAt) {
			delete(c.posts, id)
			delete(c.receipts, id)
		}
	}
	return c
}

func (f *Fake) postChat(w http.ResponseWriter, r *http.Request, key chatCircleKey, input chatInput) *apiError {
	if !chatPathID(input.ID) || !chatPathID(input.Room) || len(input.To) == 0 {
		return chatError(400, "invalid_post", "post needs a safe room and id and at least one recipient", "retry POST /posts with a room id, post id and recipient seats")
	}
	if string(input.Envelope) == "null" {
		input.Envelope = nil
	}
	if len(input.Envelope) != 0 && input.Envelope[0] != '{' {
		return chatError(400, "invalid_envelope", "post envelope must be a JSON object", "retry POST /posts with the room-store envelope object")
	}
	for _, recipient := range input.To {
		if strings.TrimSpace(recipient) == "" {
			return chatError(400, "invalid_post", "post has an empty recipient seat", "retry POST /posts with nonempty recipient seats")
		}
	}

	c := f.chatCircleState(key)
	result, exists := c.receipts[input.ID]
	if !exists {
		now := f.now()
		c.cursor++
		result = chatReceipt{ID: input.ID, ExpiresAt: now.Add(chatPostTTL)}
		c.receipts[input.ID] = result
		c.posts[input.ID] = &chatPost{chatInput: input, At: now, ExpiresAt: result.ExpiresAt, seq: c.cursor, acked: make(map[string]bool)}
	}
	// A retry can drain a post whose local store was unavailable before.
	p := c.posts[input.ID]
	if p != nil && !p.Stored {
		p.Stored = forwardChatPost(r.Context(), f.chatStoreAddress(key), p)
		if p.Stored && p.allAcked() {
			delete(c.posts, p.ID)
		}
	}
	if !exists {
		close(c.changed)
		c.changed = make(chan struct{})
	}
	writeJSON(w, http.StatusCreated, result)
	return nil
}

func (f *Fake) readChat(w http.ResponseWriter, r *http.Request, key chatCircleKey, seat string, wait bool) *apiError {
	query := r.URL.Query()
	var after uint64
	if cursor := query.Get("after"); cursor != "" {
		var err error
		after, err = strconv.ParseUint(cursor, 10, 64)
		if err != nil {
			return chatError(400, "invalid_cursor", "after is not a cursor issued by this buffer", "retry the read with the cursor returned by GET /posts or GET /wait")
		}
	}
	var deadline <-chan time.Time
	if wait {
		timeout := chatWaitDefault
		if raw := query.Get("timeout"); raw != "" {
			var err error
			timeout, err = time.ParseDuration(raw + "s")
			if err != nil || timeout < 0 {
				return chatError(400, "invalid_timeout", "timeout must be a nonnegative number of seconds", "retry GET /wait?seat=SEAT&timeout=25")
			}
		}
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		deadline = timer.C
		wait = timeout > 0
	}

	for {
		c := f.chatCircleState(key)
		posts := make([]*chatPost, 0)
		for _, p := range c.posts {
			if p.seq > after && slices.Contains(p.To, seat) {
				posts = append(posts, p)
			}
		}
		if len(posts) > 0 || !wait {
			slices.SortFunc(posts, func(a, b *chatPost) int {
				return cmp.Compare(a.seq, b.seq)
			})
			if len(posts) > 0 {
				after = posts[len(posts)-1].seq
			}
			writeJSON(w, http.StatusOK, map[string]any{"posts": posts, "cursor": strconv.FormatUint(after, 10)})
			return nil
		}
		signal := c.changed
		f.mu.Unlock()
		select {
		case <-signal:
		case <-deadline:
			wait = false
		case <-r.Context().Done():
			f.mu.Lock()
			return nil
		}
		f.mu.Lock()
		// A wait can outlive the caller's membership or token.
		caller, e := f.chatCaller(r)
		if e != nil {
			return e
		}
		if current, ok := f.chatCircleFor(caller.email, key.name); !ok || current != key {
			return chatError(403, "not_a_member", "membership changed while waiting", "check the invitation with bashy member ls and retry GET /wait")
		}
		if !f.chatOwnsSeat(caller, seat) {
			return chatError(403, "seat_forbidden", "the bearer no longer speaks for the requested seat", "retry GET /wait with the current seat of the outpost or profile")
		}
	}
}

func (f *Fake) ackChat(w http.ResponseWriter, key chatCircleKey, id, seat string) *apiError {
	c := f.chatCircleState(key)
	if p := c.posts[id]; p != nil {
		if !slices.Contains(p.To, seat) {
			return chatError(403, "seat_not_recipient", "this seat is not a recipient of the post", "retry POST /posts/{id}/ack with the recipient seat")
		}
		p.acked[seat] = true
		if p.Stored && p.allAcked() {
			delete(c.posts, id)
		}
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (p *chatPost) allAcked() bool {
	for _, seat := range p.To {
		if !p.acked[seat] {
			return false
		}
	}
	return true
}
