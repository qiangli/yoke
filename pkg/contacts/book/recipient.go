package book

import (
	"regexp"
	"strings"
)

// The selected card wire view does not disclose which audience supplied it.
const NamelessContact = "this contact's card has no name, so it cannot be addressed; the card's owner must run bashy profile card set --circle C name=NAME or bashy profile card set --public name=NAME"

var profileIDPattern = regexp.MustCompile(`^[A-Za-z0-9._~-]+$`)

// ValidProfileID reports whether id is a contact profile slug.
func ValidProfileID(id string) bool {
	return id != "." && id != ".." && profileIDPattern.MatchString(id)
}

// FormerMember keeps only the addressing information from an ended membership.
type FormerMember struct {
	Email string `json:"email"`
	Name  string `json:"name,omitempty"`
}

// Recipient is a cached contact's existing profile identity and published seat.
// A contact can have a public card without a current membership.
type Recipient struct {
	Target
	Name           string
	Seat           string
	Ended          bool
	PublishedEmail string
}

// Recipients returns matching contacts. A profile ID takes precedence over
// display names, and email matches use both the account and card addresses.
func (b Book) Recipients(name string) []Recipient {
	contact := func(id string) Recipient {
		view := b.Cards[id]
		r := Recipient{Target: b.Target(id), Name: view.Card.DisplayName, Seat: "owner"}
		if former, ok := b.FormerMembers[id]; ok && r.Email == "" {
			r.Email, r.Ended = former.Email, true
			if r.Name == "" {
				r.Name = former.Name
			}
		}
		for _, address := range view.Card.Emails {
			if r.PublishedEmail = Email(strings.TrimSpace(address)); r.PublishedEmail != "" {
				break
			}
		}
		for _, agent := range view.Card.Agents {
			if agent.Name == "@steward" {
				r.Seat = "steward"
				break
			}
		}
		return r
	}
	if _, ok := b.Cards[name]; ok {
		return []Recipient{contact(name)}
	}
	if _, ok := b.FormerMembers[name]; ok {
		return []Recipient{contact(name)}
	}
	email := Email(name)
	var matches []Recipient
	matchesName := func(id string, r Recipient) bool {
		if email == "" {
			return strings.EqualFold(r.Name, name) || strings.EqualFold(b.FormerMembers[id].Name, name)
		}
		if Email(r.Email) == email {
			return true
		}
		for _, address := range b.Cards[id].Card.Emails {
			if Email(strings.TrimSpace(address)) == email {
				return true
			}
		}
		return false
	}
	for id := range b.Cards {
		if r := contact(id); matchesName(id, r) {
			matches = append(matches, r)
		}
	}
	for id := range b.FormerMembers {
		if _, ok := b.Cards[id]; ok {
			continue
		}
		if r := contact(id); matchesName(id, r) {
			matches = append(matches, r)
		}
	}
	return matches
}
