package meet

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/qiangli/coreutils/pkg/lockfile"
)

// The Shape button's "who shapes this" list is data, from three sources:
//
//	assistant  the member's own connected clients: the OAuth clients the
//	           gateway has attributed to that member on this host
//	fleet      the agents of the host's own fleet (outpost or satellite),
//	           offered to the person whose host it is
//	owner      the agents the room's owner published for members to ask
//
// No source names a vendor. A client's name is whatever its OAuth
// registration says; an agent's name is its fleet record.

// Choice groups, in the order the picker shows them.
const (
	ShapeGroupAssistant = "assistant"
	ShapeGroupFleet     = "fleet"
	ShapeGroupOwner     = "owner"
)

// ShapeChoice is one row of the picker.
type ShapeChoice struct {
	// ID is stable for one member in one room; a request names it.
	ID    string `json:"id"`
	Group string `json:"group"`
	Label string `json:"label"`
	// Address is the @NAME the request is posted to.
	Address string     `json:"address"`
	To      ShapeParty `json:"to"`
}

// shapeClientsFile records, per member account, the OAuth clients the
// gateway has carried calls for. It is presence derived from attribution,
// not a roster: nothing is launched from it and an entry only ever widens
// what the member's own picker offers.
const shapeClientsFile = "gateway-clients.json"

// shapeAgentsFile is the owner's published list.
const shapeAgentsFile = "shape-agents.json"

type shapeSeenClient struct {
	Name string    `json:"name"`
	ID   string    `json:"id,omitempty"`
	Seen time.Time `json:"seen"`
}

func shapeStoreFile(name string, update func(path string) error) error {
	base, err := baseDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(base, 0o755); err != nil {
		return err
	}
	lock, err := lockfile.AcquireWithin(filepath.Join(base, "."+name+".lock"), 5*time.Second, lockfile.Holder{Intent: "shape choices"})
	if err != nil {
		return err
	}
	defer lock.Release()
	return update(filepath.Join(base, name))
}

func readJSONFile(path string, v any) {
	if raw, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(raw, v)
	}
}

func writeJSONFile(path string, v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// shapeSeen notes that a member's client called. who.Member is a room seat.
func shapeSeen(who ShapeParty) {
	if who.Agent != "" || who.Member == "" || who.Client == "" {
		return
	}
	_ = shapeStoreFile(shapeClientsFile, func(path string) error {
		seen := map[string][]shapeSeenClient{}
		readJSONFile(path, &seen)
		key := strings.ToLower(who.Member)
		now := nowFn()
		for i, c := range seen[key] {
			if strings.EqualFold(c.Name, who.Client) {
				// One write a minute is enough to say "still connected".
				if now.Sub(c.Seen) < time.Minute {
					return nil
				}
				seen[key][i].Seen, seen[key][i].ID = now, who.ClientID
				return writeJSONFile(path, seen)
			}
		}
		seen[key] = append(seen[key], shapeSeenClient{Name: who.Client, ID: who.ClientID, Seen: now})
		return writeJSONFile(path, seen)
	})
}

// ShapeClientSeen records OAuth attribution for a member of a room: the
// gateway's host handlers call it on every typed room call, so a client that
// has only ever read is still offered to its own person.
func ShapeClientSeen(room, member, clientName, clientID string) {
	st, err := shapeOpenRoom(room)
	if err != nil {
		return
	}
	if seat := shapeSeat(st, member); seat != "" {
		shapeSeen(ShapeParty{Member: seat, Client: clientName, ClientID: clientID})
	}
}

func shapeSeenClients(seat string) []shapeSeenClient {
	base, err := baseDir()
	if err != nil {
		return nil
	}
	seen := map[string][]shapeSeenClient{}
	readJSONFile(filepath.Join(base, shapeClientsFile), &seen)
	out := seen[strings.ToLower(seat)]
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out
}

// ShapePublished is the owner's published agents: fleet agents (Agent) and
// the owner's own assistants (Client), which members of the owner's rooms may
// ask to shape.
func ShapePublished() []ShapeParty {
	base, err := baseDir()
	if err != nil {
		return nil
	}
	var list []ShapeParty
	readJSONFile(filepath.Join(base, shapeAgentsFile), &list)
	return list
}

// ShapePublish adds or removes one published agent. A name is a fleet agent
// when it is one of this host's active agents, otherwise the name of one of the owner's clients.
func ShapePublish(name string, publish bool) error {
	name = strings.TrimPrefix(strings.TrimSpace(name), "@")
	if name == "" {
		return shapeRefusal("name an agent to publish")
	}
	entry := ShapeParty{Client: name}
	for _, agent := range shapeFleetAgents() {
		if strings.EqualFold(agent, name) {
			entry = ShapeParty{Agent: agent}
		}
	}
	return shapeStoreFile(shapeAgentsFile, func(path string) error {
		var list, next []ShapeParty
		readJSONFile(path, &list)
		for _, p := range list {
			if p != entry {
				next = append(next, p)
			}
		}
		if publish {
			next = append(next, entry)
		}
		return writeJSONFile(path, next)
	})
}

// shapeFleetAgents lists the active agents of this host's fleet. A seam, so
// tests do not depend on which agent CLIs a machine has installed.
var shapeFleetAgents = func() []string {
	cat := meetCatalog()
	agents, _ := cat.Agents()
	var names []string
	for _, a := range agents {
		if cat.AgentActive(a) {
			names = append(names, a.Name)
		}
	}
	sort.Strings(names)
	return names
}

// ShapeChoices lists who the member may ask to shape in this room.
func ShapeChoices(room, member string) ([]ShapeChoice, error) {
	st, err := shapeOpenRoom(room)
	if err != nil {
		return nil, err
	}
	return shapeChoices(st, member)
}

// ShapeChoicesOf lists who a person may ask on the host of owner, before any
// shape room exists: opening the Shape form must not open a room. seat is
// the name the person will be seated under (the owner's own name for the
// owner).
func ShapeChoicesOf(owner, seat string) []ShapeChoice {
	if strings.TrimSpace(seat) == "" {
		return []ShapeChoice{}
	}
	return shapeChoicesFor(owner, seat)
}

func shapeChoices(st *State, member string) ([]ShapeChoice, error) {
	seat := shapeSeat(st, member)
	if seat == "" {
		return nil, shapeRefusal("not a member of this shape room")
	}
	return shapeChoicesFor(st.Human, seat), nil
}

func shapeChoicesFor(owner, seat string) []ShapeChoice {
	out := []ShapeChoice{}
	add := func(group, id, label string, to ShapeParty) {
		out = append(out, ShapeChoice{ID: group + ":" + strings.ToLower(id), Group: group, Label: label, Address: to.Address(), To: to})
	}
	clients := shapeSeenClients(seat)
	for _, c := range clients {
		add(ShapeGroupAssistant, c.Name, c.Name, ShapeParty{Member: seat, Client: c.Name})
	}
	if len(clients) > 1 {
		// Addressed to the member alone: whichever of their assistants calls
		// first claims it, and the lease keeps the others out.
		add(ShapeGroupAssistant, "*", "any of my assistants", ShapeParty{Member: seat})
	}
	if strings.EqualFold(seat, owner) {
		// The host's own fleet is offered to the person whose host it is.
		for _, name := range shapeFleetAgents() {
			add(ShapeGroupFleet, name, name, ShapeParty{Agent: name})
		}
		return out
	}
	for _, p := range ShapePublished() {
		switch {
		case p.Agent != "":
			add(ShapeGroupOwner, p.Agent, p.Agent, ShapeParty{Agent: p.Agent})
		case p.Client != "":
			add(ShapeGroupOwner, p.Client, owner+"'s "+p.Client, ShapeParty{Member: owner, Client: p.Client})
		}
	}
	return out
}

// shapeResolveChoice turns what the picker sent, a choice id or its
// @address, into the addressee. Anything not on the member's own list is
// refused: a request can only go to an agent the person was offered.
func shapeResolveChoice(st *State, member, choice string) (ShapeParty, error) {
	choice = strings.TrimSpace(choice)
	choices, err := shapeChoices(st, member)
	if err != nil {
		return ShapeParty{}, err
	}
	for _, c := range choices {
		if strings.EqualFold(c.ID, choice) || strings.EqualFold(c.Address, choice) || strings.EqualFold(c.Address, "@"+choice) {
			return c.To, nil
		}
	}
	return ShapeParty{}, shapeRefusal("%q is not one of your agents here; pick one from the list", choice)
}

// ShapeRoom finds, or opens, the shape room of one page or app on this host:
// a board owned by the host's person. A member the hosting app's audience
// already admitted is seated as an observer, so the one group model stays
// the app's audience and the room adds no list of its own.
func ShapeRoom(app, owner, member string) (*State, error) {
	app, owner = strings.TrimSpace(app), strings.TrimSpace(owner)
	if app == "" || owner == "" {
		return nil, shapeRefusal("a shape room needs its page and its owner")
	}
	st, err := shapeRoomFind(app, owner)
	if err != nil {
		return nil, err
	}
	if st == nil {
		if st, err = Create(CreateOptions{Topic: shapeRoomTopic(app), Board: true, Human: owner}); err != nil {
			return nil, err
		}
	}
	if member = strings.TrimSpace(member); member != "" && shapeSeat(st, member) == "" {
		st.Observers = append(st.Observers, member)
		if err := st.save(); err != nil {
			return nil, err
		}
	}
	return st, nil
}

// HostHuman is the person whose host this is: the owner of its shape rooms.
func HostHuman() string { return humanName() }

func shapeRoomTopic(app string) string { return "Shape: " + app }

func shapeRoomFind(app, owner string) (*State, error) {
	rooms, err := Rooms()
	if err != nil {
		return nil, err
	}
	for _, room := range rooms {
		if s, err := loadState(room.ID); err == nil && s.Status == "open" && s.Topic == shapeRoomTopic(app) && s.Human == owner {
			return s, nil
		}
	}
	return nil, nil
}

// ShapeRoomID is the id of the open shape room of app on owner's host, or ""
// when no request has opened one yet. It never opens one.
func ShapeRoomID(app, owner string) string {
	if st, err := shapeRoomFind(strings.TrimSpace(app), strings.TrimSpace(owner)); err == nil && st != nil {
		return st.ID
	}
	return ""
}
