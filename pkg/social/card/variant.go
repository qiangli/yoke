package card

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"strings"
)

var (
	artifactSegment  = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9_.-]{0,127}$`)
	artifactRevision = regexp.MustCompile(`^[a-f0-9]{40}$`)
	artifactDigest   = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
)

// ArtifactRef identifies one immutable owner-host document. The locator is
// routing data and confers no access to the object.
type ArtifactRef struct {
	Locator string `json:"locator"`
	Digest  string `json:"digest"`
}

// Variant is one live reference and at most one predecessor for an audience.
type Variant struct {
	Current  ArtifactRef  `json:"current"`
	Previous *ArtifactRef `json:"previous,omitempty"`
}

// NewArtifactRef constructs the profile app locator for an approved revision.
func NewArtifactRef(host, app, revision, digest string) (ArtifactRef, error) {
	ref := ArtifactRef{Locator: host + "/" + app + "/" + revision, Digest: digest}
	if !artifactSegment.MatchString(host) || !artifactSegment.MatchString(app) ||
		!artifactRevision.MatchString(revision) || !artifactDigest.MatchString(digest) {
		return ArtifactRef{}, fmt.Errorf("profile: invalid artifact reference")
	}
	return ref, nil
}

// Target decodes a locator for routing by the profile serving host.
func (r ArtifactRef) Target() (host, app, revision string, ok bool) {
	host, rest, split := strings.Cut(r.Locator, "/")
	app, revision, splitAgain := strings.Cut(rest, "/")
	if !split || !splitAgain {
		return "", "", "", false
	}
	_, err := NewArtifactRef(host, app, revision, r.Digest)
	return host, app, revision, err == nil
}

func validateVariants(p Profile) error {
	for key, v := range p.Variants {
		if _, ok := p.Cards[key]; !ok {
			return fmt.Errorf("profile: variant requires an existing card")
		}
		host, app, _, ok := v.Current.Target()
		if !ok {
			return fmt.Errorf("profile: invalid current artifact reference")
		}
		if v.Previous != nil {
			previousHost, previousApp, _, ok := v.Previous.Target()
			if !ok || host != previousHost || app != previousApp || *v.Previous == v.Current {
				return fmt.Errorf("profile: invalid predecessor artifact reference")
			}
		}
	}
	return nil
}

// SameCard compares the management wire representation, treating omitted and
// empty lists alike.
func SameCard(a, b Card) bool {
	left, _ := json.Marshal(a)
	right, _ := json.Marshal(b)
	return string(left) == string(right)
}

// ReconcileVariants applies the conditional PUT's compatibility and
// invalidation rules. A replacement can only select variants for cards that
// already existed and are unchanged by this write.
func ReconcileVariants(current Profile, cards map[string]Card, replacement map[string]Variant) map[string]Variant {
	if replacement == nil {
		replacement = current.Variants
	}
	variants := maps.Clone(replacement)
	for key := range variants {
		before, existed := current.Cards[key]
		after, exists := cards[key]
		if !existed || !exists || !SameCard(before, after) {
			delete(variants, key)
		}
	}
	return variants
}
