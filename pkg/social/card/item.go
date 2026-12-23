package card

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
)

const ItemPath = DirectoryPath + "/items"
const MaxItemBytes = 8192

type Item struct {
	ID         string    `json:"id"`
	Title      string    `json:"title"`
	PriceCents int64     `json:"price_cents"`
	Currency   string    `json:"currency"`
	Condition  string    `json:"condition"`
	Area       string    `json:"area"`
	Expires    time.Time `json:"expires"`
	OrderURL   string    `json:"order_url"`
}

type ItemListing struct {
	Origin string `json:"origin"`
	Person string `json:"person"`
	Name   string `json:"name"`
	Item   Item   `json:"item"`
}

type SignedItem struct {
	ItemListing
	PublicKey []byte `json:"public_key"`
	Signature []byte `json:"signature"`
}

func (l ItemListing) payload() []byte {
	raw, _ := json.Marshal(l)
	return append([]byte("bashy-directory-item-v1\x00"), raw...)
}

func (l ItemListing) Sign(key ed25519.PrivateKey) SignedItem {
	return SignedItem{l, key.Public().(ed25519.PublicKey), ed25519.Sign(key, l.payload())}
}

var currencyCode = regexp.MustCompile("^[A-Z]{3}$")
var itemID = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$")

func (s SignedItem) Verify(base string, now time.Time) error {
	origin, ok := ValidDirectoryOrigin(base)
	i := s.Item
	if !ok || origin != s.Origin || !ValidPersonID(s.Person) || !itemID.MatchString(i.ID) || i.PriceCents <= 0 || !currencyCode.MatchString(i.Currency) || !i.Expires.After(now) {
		return errors.New("invalid or expired directory item")
	}
	for _, v := range []string{s.Name, i.Title, i.Condition, i.Area} {
		if strings.TrimSpace(v) == "" || strings.IndexFunc(v, unicode.IsControl) >= 0 {
			return errors.New("invalid directory item text")
		}
	}
	u, err := url.Parse(i.OrderURL)
	if err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("invalid item order URL")
	}
	if _, ok := ValidDirectoryOrigin(u.Scheme + "://" + u.Host); !ok {
		return errors.New("expected HTTPS order URL or loopback HTTP")
	}
	raw, err := json.Marshal(s)
	if err != nil || len(raw) > MaxItemBytes {
		return errors.New("directory item too large or malformed")
	}
	if len(s.PublicKey) != ed25519.PublicKeySize || !ed25519.Verify(s.PublicKey, s.payload(), s.Signature) {
		return errors.New("invalid directory item signature")
	}
	return nil
}

// DecodeItem bounds the wire representation before checking signed fields.
func DecodeItem(raw []byte, base string, now time.Time) (SignedItem, error) {
	var s SignedItem
	if len(raw) > MaxItemBytes {
		return s, errors.New("oversized directory item")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&s) != nil || d.Decode(new(any)) != io.EOF {
		return s, errors.New("invalid directory item")
	}
	return s, s.Verify(base, now)
}

type ItemFilter struct {
	Need, Area string
	MaxCents   int64 // zero means no ceiling
}

func itemWords(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

func (q ItemFilter) Valid() bool { return len(itemWords(q.Need)) > 0 && q.MaxCents >= 0 }

func (q ItemFilter) Matches(i Item) bool {
	if (q.MaxCents != 0 && i.PriceCents > q.MaxCents) || (q.Area != "" && !strings.EqualFold(q.Area, i.Area)) {
		return false
	}
	words := itemWords(i.Title)
	for _, word := range itemWords(q.Need) {
		if !slices.Contains(words, word) {
			return false
		}
	}
	return true
}
