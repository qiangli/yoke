package social_test

import (
	"maps"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/social"
	"github.com/qiangli/yoke/pkg/social/card"
)

func homeProfile(names ...string) social.Profile {
	var owner social.Card
	for _, name := range names {
		owner.Agents = append(owner.Agents, social.AgentEntry{Name: name})
	}
	return social.Profile{Cards: map[string]social.Card{
		card.OwnerAudience:  owner,
		card.PublicAudience: {Agents: []social.AgentEntry{{Name: "agent:writer@public-outpost"}}},
	}}
}

func TestHomeOutpostsParse(t *testing.T) {
	got, err := social.HomeOutposts(homeProfile("@steward", "agent:writer@primary", "agent:reader@secondary"))
	want := map[string]string{"writer": "primary", "reader": "secondary"}
	if err != nil || !maps.Equal(got, want) {
		t.Fatalf("HomeOutposts = %v, %v; want %v", got, err, want)
	}
	got, err = social.HomeOutposts(social.Profile{})
	if err != nil || len(got) != 0 {
		t.Fatalf("empty profile = %v, %v", got, err)
	}
}

func TestHomeOutpostsMalformed(t *testing.T) {
	for _, name := range []string{"writer@primary", "agent:writer", "agent:@primary", "agent:writer@", "agent:writer@primary@other", "agent:two words@primary", "agent:writer@bad:role"} {
		got, err := social.HomeOutposts(homeProfile("agent:reader@secondary", name))
		if got != nil || err == nil || !strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), "agent:<product>@<outpost>") || !strings.Contains(err.Error(), "bashy profile card agent rm --circle owner ") || !strings.Contains(err.Error(), "--owner-secret NAME") {
			t.Errorf("%q: got %v, %v; want a malformed-entry error with a removal command", name, got, err)
		}
	}
}

func TestHomeOutpostsDuplicate(t *testing.T) {
	const first, second = "agent:writer@primary", "agent:writer@secondary"
	got, err := social.HomeOutposts(homeProfile(first, second))
	if got != nil || err == nil || !strings.Contains(err.Error(), first) || !strings.Contains(err.Error(), second) || !strings.Contains(err.Error(), "bashy profile card agent rm --circle owner "+second+" --owner-secret NAME") {
		t.Fatalf("got %v, %v; want both conflicting entries and a removal command", got, err)
	}
}

func TestHomeOutpostEntryRoundTrip(t *testing.T) {
	name := social.HomeOutpostEntry("writer", "primary")
	if name != "agent:writer@primary" {
		t.Fatalf("HomeOutpostEntry = %q", name)
	}
	got, err := social.HomeOutposts(homeProfile(name))
	if err != nil || !maps.Equal(got, map[string]string{"writer": "primary"}) {
		t.Fatalf("round trip = %v, %v", got, err)
	}
}
