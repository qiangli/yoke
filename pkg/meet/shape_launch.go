package meet

import (
	"fmt"
	"net/url"
	"strings"
	"sync/atomic"
)

// "Open in my assistant": a shape request handed to one of the person's own
// assistants can be followed into that assistant's own UI, opened beside the
// page (a new tab, or the browser's split view), with a short message ready
// that names the room and the request. The person presses send there; the
// assistant then finds the request through the connector (room_brief,
// shape_handoff). Nothing here sends anything, and a vendor UI is never
// framed.
//
// Where an assistant's UI lives is data supplied by the host program
// (SetShapeLaunchers); this package names no assistant.

// ShapeLauncher says where one assistant's UI opens.
type ShapeLauncher struct {
	// Clients are the OAuth client names this entry serves, compared without
	// case.
	Clients []string
	// URL is the page that starts a new conversation.
	URL string
	// Prefill is the query parameter that places text in the composer
	// WITHOUT sending it. Empty means the UI has none that was verified: the
	// message is then copied to the clipboard instead.
	Prefill string
}

var shapeLaunchers atomic.Pointer[func() []ShapeLauncher]

// SetShapeLaunchers installs the source of launch entries; nil removes it.
// The source is read on each use, so the host may load its data lazily.
func SetShapeLaunchers(source func() []ShapeLauncher) {
	if source == nil {
		shapeLaunchers.Store(nil)
		return
	}
	shapeLaunchers.Store(&source)
}

// ShapeLaunch is what a Shape form needs to open the assistant.
type ShapeLaunch struct {
	// URL opens the assistant; it carries Text when Prefilled.
	URL string `json:"url"`
	// Text is the message for the assistant.
	Text string `json:"text"`
	// Prefilled is false when the form must copy Text to the clipboard
	// before it opens URL.
	Prefilled bool `json:"prefilled"`
	// Hint is the one line shown to the person after the UI opens.
	Hint string `json:"hint"`
}

// ShapeRequestView is a request as a Shape form shows it: the record, plus
// the way into the assistant it waits for, when there is one.
type ShapeRequestView struct {
	*ShapeRequest
	Launch *ShapeLaunch `json:"launch,omitempty"`
}

// ShapeView adds the launch to a request.
func ShapeView(r *ShapeRequest) *ShapeRequestView {
	if r == nil {
		return nil
	}
	return &ShapeRequestView{ShapeRequest: r, Launch: ShapeLaunchFor(r)}
}

// ShapeViews adds the launch to each request.
func ShapeViews(rs []*ShapeRequest) []*ShapeRequestView {
	out := make([]*ShapeRequestView, 0, len(rs))
	for _, r := range rs {
		out = append(out, ShapeView(r))
	}
	return out
}

// shapeLaunchText is the message for the assistant. It names the room and the
// request and carries nothing of the wish itself: the assistant reads that
// through the connector, as the signed-in member.
func shapeLaunchText(r *ShapeRequest) string {
	return fmt.Sprintf("Shape request %s is waiting for you in my dhnt room %s. "+
		"Use the dhnt connector: call room_brief for room %s to read it, "+
		"then shape_handoff to claim request %s, shape it, and post your candidate back for my approval.",
		r.ID, r.Room, r.Room, r.ID)
}

// ShapeLaunchFor returns how to open the assistant a request waits for, or
// nil: the request is not for a member's own client, it is no longer waiting
// to be claimed, or no launch entry serves that client.
func ShapeLaunchFor(r *ShapeRequest) *ShapeLaunch {
	source := shapeLaunchers.Load()
	if source == nil || r == nil || r.To.Client == "" || r.State != ShapeOpen {
		return nil
	}
	for _, l := range (*source)() {
		for _, name := range l.Clients {
			if !strings.EqualFold(strings.TrimSpace(name), r.To.Client) {
				continue
			}
			u, err := url.Parse(l.URL)
			if err != nil || u.User != nil || u.Hostname() == "" || (u.Scheme != "https" && !(u.Scheme == "http" && isLoopbackHost(u.Hostname()))) {
				return nil
			}
			out := &ShapeLaunch{Text: shapeLaunchText(r)}
			if l.Prefill != "" {
				q := u.Query()
				q.Set(l.Prefill, out.Text)
				u.RawQuery = q.Encode()
				out.Prefilled = true
				out.Hint = "The request is ready in " + r.To.Client + ". Read it there and press send."
			} else {
				out.Hint = "The request is copied. Paste it into " + r.To.Client + " and press send."
			}
			out.URL = u.String()
			return out
		}
	}
	return nil
}
