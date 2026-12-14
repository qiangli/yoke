package weave

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/agentpool"
	"github.com/qiangli/yoke/pkg/chatbuffer"
	"github.com/qiangli/yoke/pkg/contacts/book"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/meet"
	"github.com/qiangli/yoke/pkg/standing"
)

// One private, independently paired key per owner pair and audience. Never
// import keys, repository locations or execution policy from relay data.
type circleLink struct {
	Self, Peer, Circle, Secret                   string
	Email, Repo, Host, PeerHost, TransportCircle string
	Share                                        bool
}
type circleMessage struct {
	ID, Op, Reply, Error, Vendor      string
	Band                              int
	Until                             int64
	Sprint                            int64
	Story, Brief, Lease, Seat, Branch string
	Offer                             agentpool.Offer
	Offers                            []agentpool.Offer
	Record                            *standing.Record
}

func circleLinks(dir string) ([]circleLink, error) {
	path := filepath.Join(dir, "circles.json")
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() || fi.Mode().Perm()&0077 != 0 {
		return nil, errors.New("pool circles.json must be private (0600)")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var links []circleLink
	if err = json.Unmarshal(raw, &links); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, l := range links {
		if !book.ValidProfileID(l.Host) || !book.ValidProfileID(l.PeerHost) || l.Host == l.PeerHost || !book.ValidProfileID(l.Self) || !book.ValidProfileID(l.Peer) || l.Self == l.Peer || l.Circle == "" || seen[l.Secret] {
			return nil, errors.New("invalid pool link or reused key")
		}
		if _, err = l.aead(); err != nil {
			return nil, err
		}
		seen[l.Secret] = true
	}
	return links, nil
}
func (l circleLink) aead() (cipher.AEAD, error) {
	key, err := base64.StdEncoding.Strict().DecodeString(l.Secret)
	if err != nil || len(key) != 32 {
		return nil, errors.New("circle requires a private 32-byte pairing key")
	}
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(b)
}

const circleRoom = chatbuffer.PoolRoom

func (l circleLink) sender() string    { return "agent@" + l.Host }
func (l circleLink) recipient() string { return "agent@" + l.PeerHost }

func circleStamp(circle string, p chatbuffer.Post) []byte {
	b, _ := json.Marshal([]any{circleRoom, circle, p.From, p.To, p.ID})
	return b
}
func (l circleLink) seal(m circleMessage) (chatbuffer.Post, error) {
	p := chatbuffer.Post{Room: circleRoom, From: l.sender(), To: []string{l.recipient()}, ID: m.ID}
	a, err := l.aead()
	if err != nil {
		return p, err
	}
	m.Until = time.Now().Add(12 * time.Minute).Unix()
	b, err := json.Marshal(m)
	if err != nil {
		return p, err
	}
	p.Body = base64.RawURLEncoding.EncodeToString(a.Seal(nil, nil, b, circleStamp(l.Circle, p)))
	p.Envelope, err = json.Marshal(meet.SharedEvent{ID: p.ID, RoomID: circleRoom, Kind: "message", Topic: "Sealed pool directive", Roster: []string{p.From, p.To[0]}, From: p.From, To: p.To[0], Body: p.Body, At: time.Now().UTC()})
	p.Body = "Sealed pool directive"
	return p, err
}
func (l circleLink) open(p chatbuffer.Post) (circleMessage, error) {
	var m circleMessage
	a, err := l.aead()
	if err != nil {
		return m, err
	}
	bad := errors.New("forged or expired circle directive")
	if p.Room != circleRoom || p.From != l.recipient() || len(p.To) != 1 || p.To[0] != l.sender() {
		return m, bad
	}
	var ev meet.SharedEvent
	if json.Unmarshal(p.Envelope, &ev) != nil || ev.ID != p.ID || ev.From != p.From || ev.To != p.To[0] || ev.RoomID != p.Room || p.Body != "Sealed pool directive" {
		return m, bad
	}
	raw, err := base64.RawURLEncoding.DecodeString(ev.Body)
	if err != nil {
		return m, bad
	}
	b, err := a.Open(nil, nil, raw, circleStamp(l.Circle, p))
	if err != nil || json.Unmarshal(b, &m) != nil || m.ID == "" || m.ID != p.ID || time.Now().Unix() > m.Until {
		return circleMessage{}, bad
	}
	return m, nil
}

type circleRelay struct {
	client *chatbuffer.Client
	link   circleLink
	route  string
}

func relayFor(l circleLink, host bool) (circleRelay, error) {
	local, base, token := fleet.PairedOutpost()
	if local != l.Host || base == "" || token == "" {
		return circleRelay{}, errors.New("circle relay requires a paired hub account")
	}
	owner := l.Peer
	if host {
		owner = l.Self
	}
	route := l.Circle
	if strings.HasPrefix(route, "group:") {
		route = l.TransportCircle
	}
	if route == "" || strings.Contains(route, "/") {
		return circleRelay{}, errors.New("specify the shared transport circle for a group")
	}
	return circleRelay{chatbuffer.New(base, token), l, owner + "/" + route}, nil
}
func (r circleRelay) send(ctx context.Context, m circleMessage) error {
	p, err := r.link.seal(m)
	if err != nil {
		return err
	}
	_, err = r.client.Post(ctx, r.route, p)
	return err
}
func (r circleRelay) call(ctx context.Context, q circleMessage) (circleMessage, error) {
	limit := 30 * time.Second
	if q.Op == "lease" {
		limit = 11 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	q.ID = rand.Text()
	if err := r.send(ctx, q); err != nil {
		return circleMessage{}, err
	}
	seat := r.link.sender()
	cursor := ""
	for {
		page, err := r.client.Wait(ctx, r.route, seat, cursor, 20)
		if err != nil {
			return circleMessage{}, err
		}
		cursor = page.Cursor
		for _, p := range page.Posts {
			if p.Room != circleRoom || p.From != r.link.recipient() {
				continue
			}
			m, err := r.link.open(p)
			if err != nil {
				// A stale post in the same inbox must not block a fresh request.
				fmt.Fprintln(os.Stderr, err)
				continue
			}
			if m.Reply != q.ID {
				continue
			}
			_ = r.client.Ack(ctx, r.route, p.ID, seat)
			if m.Error != "" {
				return m, fmt.Errorf("remote pool: %s", m.Error)
			}
			return m, nil
		}
	}
}
