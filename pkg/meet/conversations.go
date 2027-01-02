// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package meet

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/qiangli/coreutils/pkg/lockfile"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/spf13/cobra"
)

// Conversation is one row of the owner's conversation list (A-263): a local
// group chat or a direct chat from the owner's own Today history. The
// command and the Messages page draw the same record. Nothing here is a
// second store of messages: groups come from the meet store (the rooms
// behind meet list and /meet/api/rooms), direct chats from the owner's
// private Today history, and only the owner's local titles are kept apart.
type Conversation struct {
	ID           string    `json:"id"`
	Kind         string    `json:"kind"` // group | direct
	Title        string    `json:"title"`
	AutoTitle    string    `json:"auto_title"`
	Renamed      bool      `json:"renamed,omitempty"`
	Recipients   []string  `json:"recipients"`
	Cc           []string  `json:"cc,omitempty"`
	LastActivity time.Time `json:"last_activity"`
	Closed       bool      `json:"closed"`
	// Unread: something new from another speaker since the owner last
	// opened it on any device (kept here, not in a browser).
	Unread bool `json:"unread"`
	// lastOwn: the latest line is the owner's own.
	lastOwn bool
	// Exactly one of these says where the conversation continues.
	Room     string `json:"room,omitempty"`      // group: the meeting's durable id
	AgentKey string `json:"agent_key,omitempty"` // direct: the agent's key in Today
	Seat     string `json:"seat,omitempty"`      // direct: the seat of the last message
}

// ErrNoConversation is returned for an ID that is not one of the owner's
// conversations. An ID alone grants nothing.
var ErrNoConversation = errors.New("meet: no such conversation for this owner")

// ErrConversationOwner refuses a caller that is not the owner at their own
// terminal: agents get no list.
var ErrConversationOwner = errors.New("meet: only the owner can list or rename conversations; open Messages in bashy app")

const conversationTitleMax = 80

var (
	proveConversationCaller = bus.ProveCaller
	conversationSeats       = TodaySeats
)

// ownedBy: a room's human is the owner, by name or by the Windows-less name.
func ownedBy(human, owner string) bool {
	return sameHuman(human, owner) || sameHuman(roleDMHuman(human), roleDMHuman(owner))
}

func shortConversationTitle(text string, max int) string {
	t := strings.Join(strings.Fields(text), " ")
	if utf8.RuneCountInString(t) <= max {
		return t
	}
	r := []rune(t)
	return strings.TrimSpace(string(r[:max-1])) + "…"
}

func namesTitle(to, cc []string) string {
	t := strings.Join(to, ", ")
	if len(cc) > 0 {
		if t != "" {
			t += " · "
		}
		t += "Cc " + strings.Join(cc, ", ")
	}
	if t == "" {
		return "Conversation"
	}
	return t
}

// Conversations lists every conversation the owner may already open, newest
// first. owner is the signed-in console owner or the person at the terminal.
func Conversations(owner string) ([]Conversation, error) {
	if strings.TrimSpace(owner) == "" {
		return nil, ErrConversationOwner
	}
	sessions, err := listSessions()
	if err != nil {
		return nil, err
	}
	titles, err := readConversationTitles(owner)
	if err != nil {
		return nil, err
	}
	marks, err := readConversationMarks(owner)
	if err != nil {
		return nil, err
	}
	out := []Conversation{}
	for _, st := range sessions {
		switch {
		case st.DMRole == "assistant" && st.Human == roleDMHuman(owner):
			direct, err := directConversations(st)
			if err != nil {
				return nil, err
			}
			out = append(out, direct...)
		case st.chat() && st.DMRole == "" && ownedBy(st.Human, owner):
			out = append(out, groupConversation(st))
		}
	}
	for i := range out {
		if t := titles[out[i].ID]; t != "" {
			out[i].Title, out[i].Renamed = t, true
		}
		out[i].Unread = !out[i].lastOwn && out[i].LastActivity.After(marks[out[i].ID])
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].LastActivity.Equal(out[j].LastActivity) {
			return out[i].LastActivity.After(out[j].LastActivity)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// OwnerConversation returns one of the owner's conversations, checked again now.
func OwnerConversation(owner, id string) (Conversation, error) {
	list, err := Conversations(owner)
	if err != nil {
		return Conversation{}, err
	}
	for _, c := range list {
		if c.ID == id {
			return c, nil
		}
	}
	return Conversation{}, ErrNoConversation
}

func groupConversation(st *State) Conversation {
	to := uniqueFold(st.ChatTo)
	cc := []string{}
	for _, n := range uniqueFold(st.ChatCc) {
		if !containsFold(to, n) {
			cc = append(cc, n)
		}
	}
	c := Conversation{
		ID: "group:" + st.ID, Kind: "group", Recipients: to, Cc: cc,
		LastActivity: st.Created, Room: st.ID,
		Closed:  st.Status == "closed" || st.Status == "abandoned",
		lastOwn: true, // the owner started it; nothing new yet
	}
	events, _ := readRoomTranscript(st.ID)
	first := ""
	for _, e := range events {
		if !e.TS.Before(c.LastActivity) {
			c.LastActivity = e.TS
			c.lastOwn = e.Kind == "human"
		}
		if first == "" && e.Kind == "human" && strings.TrimSpace(e.Text) != "" {
			first = e.Text
		}
	}
	c.AutoTitle = shortConversationTitle(first, 60)
	if c.AutoTitle == "" {
		c.AutoTitle = namesTitle(to, cc)
	}
	c.Title = c.AutoTitle
	return c
}

// directConversations splits the owner's private Today history into one
// conversation per agent. The text stays in that history; only the first
// question, shortened, becomes the title shown to the owner.
func directConversations(st *State) ([]Conversation, error) {
	events, err := relayDMRoomEvents(st, false)
	if err != nil {
		return nil, err
	}
	byKey := map[string]*Conversation{}
	firstQ := map[string]string{}
	order := []string{}
	for _, e := range events {
		key, seat := "assistant", "assistant"
		if e.Today != nil {
			seat = e.Today.Seat
			if e.Today.AgentKey != "" {
				key = e.Today.AgentKey
			} else if seat != "" {
				key = seat
			}
		}
		c := byKey[key]
		if c == nil {
			c = &Conversation{ID: "direct:" + key, Kind: "direct", AgentKey: key, Recipients: []string{}}
			byKey[key] = c
			order = append(order, key)
		}
		if seat != "" {
			c.Seat = seat
		}
		owner := e.Role == "user" || e.Role == "owner"
		if !e.TS.Before(c.LastActivity) {
			c.LastActivity = e.TS
			if e.Role != "system" {
				c.lastOwn = owner
			}
		}
		if owner && firstQ[key] == "" && strings.TrimSpace(e.Text) != "" {
			firstQ[key] = e.Text
		}
		if !owner && e.Role != "system" && strings.TrimSpace(e.Speaker) != "" && e.Status != "error" {
			c.Recipients = []string{e.Speaker}
		}
	}
	live := liveAgentKeys()
	out := make([]Conversation, 0, len(order))
	for _, key := range order {
		c := *byKey[key]
		if len(c.Recipients) == 0 {
			c.Recipients = []string{c.Seat}
		}
		c.AutoTitle = shortConversationTitle(firstQ[key], 60)
		if c.AutoTitle == "" {
			c.AutoTitle = namesTitle(c.Recipients, nil)
		}
		c.Title = c.AutoTitle
		if live != nil {
			c.Closed = !live[key]
		}
		out = append(out, c)
	}
	return out, nil
}

// liveAgentKeys names the agents the owner can write to now. nil means the
// seats could not be read; then no direct chat is called closed.
func liveAgentKeys() map[string]bool {
	seats, err := conversationSeats()
	if err != nil {
		return nil
	}
	live := map[string]bool{}
	for _, s := range seats {
		for _, k := range []string{s.AgentKey, s.RoleKey, s.MemberKey, s.SessionKey} {
			if k != "" {
				live[k] = true
			}
		}
		if s.ID == "assistant" {
			live["assistant"] = true
		}
	}
	return live
}

func uniqueFold(in []string) []string {
	out := []string{}
	for _, n := range in {
		n = strings.TrimSpace(n)
		if n != "" && !containsFold(out, n) {
			out = append(out, n)
		}
	}
	return out
}

// --- local titles ------------------------------------------------------------

// The owner's local titles: one 0600 file beside the rooms, keyed by owner
// and conversation ID. A title is never written into a room, a board or a
// prompt.
func conversationTitlesPath() (string, error) {
	base, err := baseDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "conversation-titles.json"), nil
}

func readAllConversationTitles() (map[string]map[string]string, error) {
	path, err := conversationTitlesPath()
	if err != nil {
		return nil, err
	}
	all := map[string]map[string]string{}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return all, nil
	}
	if err != nil {
		return nil, err
	}
	broken := func(why string) error {
		return fmt.Errorf("meet: conversation titles %s %s; it was left as it is: repair it or remove it (only the local titles are lost)", path, why)
	}
	if err := json.Unmarshal(b, &all); err != nil {
		return nil, broken(fmt.Sprintf("cannot be read (%v)", err))
	}
	if all == nil {
		return nil, broken("holds null instead of an object")
	}
	for who, titles := range all {
		if titles == nil {
			return nil, broken(fmt.Sprintf("holds null for %q instead of an object", who))
		}
	}
	return all, nil
}

func readConversationTitles(owner string) (map[string]string, error) {
	all, err := readAllConversationTitles()
	if err != nil {
		return nil, err
	}
	if t := all[roleDMHuman(owner)]; t != nil {
		return t, nil
	}
	return map[string]string{}, nil
}

// RenameConversation sets the owner's local title for one of their own
// conversations; an empty title restores the automatic one. It never
// touches the messages, their order or the ID, and sends nothing.
func RenameConversation(owner, id, title string) (Conversation, error) {
	c, err := OwnerConversation(owner, id)
	if err != nil {
		return Conversation{}, err
	}
	title = strings.Join(strings.Fields(title), " ")
	if utf8.RuneCountInString(title) > conversationTitleMax {
		return Conversation{}, fmt.Errorf("meet: a title has at most %d characters", conversationTitleMax)
	}
	path, err := conversationTitlesPath()
	if err != nil {
		return Conversation{}, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return Conversation{}, err
	}
	l, err := lockfile.AcquireWithin(path+".lock", 5*time.Second, lockfile.Holder{Intent: "rename a conversation"})
	if err != nil {
		return Conversation{}, err
	}
	defer func() { _ = l.Release() }()
	all, err := readAllConversationTitles()
	if err != nil {
		return Conversation{}, err
	}
	who := roleDMHuman(owner)
	if all[who] == nil {
		all[who] = map[string]string{}
	}
	if title == "" || title == c.AutoTitle {
		delete(all[who], id)
		c.Title, c.Renamed = c.AutoTitle, false
	} else {
		all[who][id] = title
		c.Title, c.Renamed = title, true
	}
	b, err := json.MarshalIndent(all, "", "  ")
	if err != nil {
		return Conversation{}, err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return Conversation{}, err
	}
	if err := os.Rename(tmp, path); err != nil {
		return Conversation{}, err
	}
	return c, nil
}

// --- read marks ----------------------------------------------------------------

// The owner's read marks: one 0600 file beside the titles, keyed by owner and
// conversation ID, holding the last activity the owner has seen. Every device
// of the owner reads and moves the same mark.
func conversationMarksPath() (string, error) {
	base, err := baseDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "conversation-read.json"), nil
}

func readAllConversationMarks() (map[string]map[string]time.Time, error) {
	path, err := conversationMarksPath()
	if err != nil {
		return nil, err
	}
	all := map[string]map[string]time.Time{}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return all, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &all); err != nil || all == nil {
		return nil, fmt.Errorf("meet: conversation read marks %s cannot be read; it was left as it is: repair it or remove it (only the bold marks are lost)", path)
	}
	return all, nil
}

func readConversationMarks(owner string) (map[string]time.Time, error) {
	all, err := readAllConversationMarks()
	if err != nil {
		return nil, err
	}
	if m := all[roleDMHuman(owner)]; m != nil {
		return m, nil
	}
	return map[string]time.Time{}, nil
}

// MarkConversationRead records that the owner has seen one of their own
// conversations up to its last activity now. It sends nothing and changes no
// message; a mark never moves back.
func MarkConversationRead(owner, id string) (Conversation, error) {
	c, err := OwnerConversation(owner, id)
	if err != nil {
		return Conversation{}, err
	}
	path, err := conversationMarksPath()
	if err != nil {
		return Conversation{}, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return Conversation{}, err
	}
	l, err := lockfile.AcquireWithin(path+".lock", 5*time.Second, lockfile.Holder{Intent: "mark a conversation read"})
	if err != nil {
		return Conversation{}, err
	}
	defer func() { _ = l.Release() }()
	all, err := readAllConversationMarks()
	if err != nil {
		return Conversation{}, err
	}
	who := roleDMHuman(owner)
	if all[who] == nil {
		all[who] = map[string]time.Time{}
	}
	if c.LastActivity.After(all[who][id]) {
		all[who][id] = c.LastActivity
	}
	c.Unread = false
	b, err := json.MarshalIndent(all, "", "  ")
	if err != nil {
		return Conversation{}, err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return Conversation{}, err
	}
	if err := os.Rename(tmp, path); err != nil {
		return Conversation{}, err
	}
	return c, nil
}

// --- command -----------------------------------------------------------------

func conversationOwner() (string, error) {
	p, err := proveConversationCaller()
	if err != nil || !p.Person {
		return "", ErrConversationOwner
	}
	return humanName(), nil
}

func newConversationsCmd() *cobra.Command {
	var jsonOut bool
	cmd := &cobra.Command{
		Use:   "conversations [rename ID TITLE... | read ID]",
		Short: "list the owner's group and direct conversations, newest first",
		Long: "List the local group chats and the owner's own direct chats in one\n" +
			"list, newest first: ID, title, recipients, last activity, closed.\n" +
			"Messages in bashy app draws the same record. Only the owner at their\n" +
			"own terminal may list; agents get nothing.\n\n" +
			"`conversations rename ID TITLE` sets the owner's local title; an empty\n" +
			"TITLE restores the automatic one. Nothing is sent or rewritten.\n\n" +
			"A conversation with something new since the owner last opened it on\n" +
			"any device is marked unread (bold in Messages); `conversations read ID`\n" +
			"clears it, as opening it does.",
		RunE: func(cmd *cobra.Command, args []string) error {
			owner, err := conversationOwner()
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if len(args) == 2 && args[0] == "read" {
				c, err := MarkConversationRead(owner, args[1])
				if err != nil {
					return err
				}
				if jsonOut {
					return json.NewEncoder(out).Encode(c)
				}
				_, err = fmt.Fprintf(out, "%s\tread\n", c.ID)
				return err
			}
			if len(args) > 0 {
				if args[0] != "rename" || len(args) < 2 {
					return fmt.Errorf("meet conversations: use `bashy meet conversations rename ID TITLE`")
				}
				c, err := RenameConversation(owner, args[1], strings.Join(args[2:], " "))
				if err != nil {
					return err
				}
				if jsonOut {
					return json.NewEncoder(out).Encode(c)
				}
				_, err = fmt.Fprintf(out, "%s\t%s\n", c.ID, c.Title)
				return err
			}
			list, err := Conversations(owner)
			if err != nil {
				return err
			}
			if jsonOut {
				return json.NewEncoder(out).Encode(map[string]any{"conversations": list})
			}
			for _, c := range list {
				state := "open"
				if c.Closed {
					state = "closed"
				}
				if c.Unread {
					state += ",unread"
				}
				who := strings.Join(c.Recipients, ", ")
				if len(c.Cc) > 0 {
					who += " · Cc " + strings.Join(c.Cc, ", ")
				}
				fmt.Fprintf(out, "%s\t%s\t%s\t%s\t%s\n", c.LastActivity.Local().Format("2006-01-02 15:04"), state, c.ID, c.Title, who)
			}
			if len(list) == 0 {
				fmt.Fprintln(cmd.ErrOrStderr(), "no conversations on this computer")
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&jsonOut, "json", false, "emit the conversation records as JSON")
	return cmd
}

// ConversationMessage is one line of a direct conversation as the owner
// reads it. Only for the owner's own direct chats: a group is read through
// its room as before.
type ConversationMessage struct {
	Role    string    `json:"role"` // owner | agent
	Speaker string    `json:"speaker"`
	Text    string    `json:"text"`
	TS      time.Time `json:"ts"`
}

// DirectConversationMessages returns the owner's own history with one agent,
// checked against the owner's list again. It reads the Today history and
// writes nothing.
func DirectConversationMessages(owner, id string) (Conversation, []ConversationMessage, error) {
	c, err := OwnerConversation(owner, id)
	if err != nil {
		return Conversation{}, nil, err
	}
	if c.Kind != "direct" {
		return c, nil, nil
	}
	sessions, err := listSessions()
	if err != nil {
		return Conversation{}, nil, err
	}
	out := []ConversationMessage{}
	for _, st := range sessions {
		if st.DMRole != "assistant" || st.Human != roleDMHuman(owner) {
			continue
		}
		events, err := relayDMRoomEvents(st, false)
		if err != nil {
			return Conversation{}, nil, err
		}
		for _, e := range events {
			key := "assistant"
			if e.Today != nil {
				if e.Today.AgentKey != "" {
					key = e.Today.AgentKey
				} else if e.Today.Seat != "" {
					key = e.Today.Seat
				}
			}
			if key != c.AgentKey || strings.TrimSpace(e.Text) == "" {
				continue
			}
			m := ConversationMessage{Role: "agent", Speaker: e.Speaker, Text: e.Text, TS: e.TS}
			if e.Role == "user" || e.Role == "owner" {
				m.Role, m.Speaker = "owner", "You"
			} else if e.Status == "error" {
				m.Text = TodayFailure(e.Text)
			}
			out = append(out, m)
		}
	}
	return c, out, nil
}
