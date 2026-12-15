package card

import (
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strings"
)

const DirectoryPath = "/api/v1/directory"

// Listing is the signed public projection. Never embed Profile or the local
// app registration here: both carry fields that must stay off the index.
type Listing struct {
	Person     string   `json:"person"`
	Name       string   `json:"name"`
	Bio        string   `json:"bio,omitempty"`
	Tags       []string `json:"tags,omitempty"`
	Offers     []Offer  `json:"offers,omitempty"`
	ProfileURL string   `json:"profile_url"`
	App        string   `json:"app"`
	Label      string   `json:"label,omitempty"`
	Source     string   `json:"source"`
}

type Offer struct {
	Skills []Skill `json:"skills,omitempty"`
	Terms  *Terms  `json:"terms,omitempty"`
}

type SignedListing struct {
	Listing
	PublicKey []byte `json:"public_key"`
	Signature []byte `json:"signature"`
}

func NewListing(base string, p Profile, app, label string) Listing {
	c := p.Cards[PublicAudience]
	l := Listing{Person: p.ID, Name: c.DisplayName, Bio: c.Bio, Tags: c.Tags, App: app, Label: label}
	for _, a := range c.Agents {
		if len(a.Skills) > 0 || a.Terms != nil {
			l.Offers = append(l.Offers, Offer{a.Skills, a.Terms})
		}
	}
	l.ProfileURL, l.Source = l.routes(base)
	return l
}

func (l Listing) routes(base string) (string, string) {
	base = strings.TrimRight(base, "/")
	id := url.PathEscape(l.Person)
	return base + "/api/v1/profiles/" + id, base + DirectoryPath + "/" + id + "/apps/" + url.PathEscape(l.App)
}

func (l Listing) payload() []byte {
	raw, _ := json.Marshal(l)
	return append([]byte("bashy-directory-v1\x00"), raw...)
}

func (l Listing) Sign(key ed25519.PrivateKey) SignedListing {
	return SignedListing{l, key.Public().(ed25519.PublicKey), ed25519.Sign(key, l.payload())}
}

var appSegment = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

func (s SignedListing) Verify(base string) error {
	profile, source := s.routes(base)
	if s.Person == "" || s.Person == "." || s.Person == ".." || strings.ContainsAny(s.Person, "/\\") || strings.TrimSpace(s.Name) == "" || !appSegment.MatchString(s.App) || profile != s.ProfileURL || source != s.Source {
		return errors.New("invalid directory listing or route")
	}
	if len(s.PublicKey) != ed25519.PublicKeySize || !ed25519.Verify(s.PublicKey, s.payload(), s.Signature) {
		return errors.New("invalid directory signature")
	}
	return nil
}
