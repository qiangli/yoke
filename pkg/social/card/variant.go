package card

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"strings"
	"unicode"
)

var (
	artifactRevision = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)
	artifactDigest   = regexp.MustCompile(`^sha256:[0-9a-fA-F]{64}$`)
)

// ArtifactRef identifies one immutable owner-host document.
type ArtifactRef struct {
	Host     string `json:"host"`
	App      string `json:"app"`
	Revision string `json:"revision"`
	Digest   string `json:"digest"`
}

// ArtifactVersion identifies a predecessor on the current reference's host and app.
type ArtifactVersion struct {
	Revision string `json:"revision"`
	Digest   string `json:"digest"`
}

type Variant struct {
	Current  ArtifactRef      `json:"current"`
	Previous *ArtifactVersion `json:"previous,omitempty"`
}

func (r ArtifactRef) Version() ArtifactVersion {
	return ArtifactVersion{Revision: r.Revision, Digest: r.Digest}
}

func (r ArtifactRef) WithVersion(v ArtifactVersion) ArtifactRef {
	r.Revision, r.Digest = v.Revision, v.Digest
	return r
}

func (v ArtifactVersion) Valid() bool {
	return artifactRevision.MatchString(v.Revision) && artifactDigest.MatchString(v.Digest)
}

func pathSegment(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.ContainsAny(s, "/\\") &&
		strings.IndexFunc(s, unicode.IsControl) == -1
}

func NewArtifactRef(host, app, revision, digest string) (ArtifactRef, error) {
	ref := ArtifactRef{Host: host, App: app, Revision: revision, Digest: digest}
	if _, _, _, ok := ref.Target(); !ok {
		return ArtifactRef{}, fmt.Errorf("profile: invalid artifact reference")
	}
	return ref, nil
}

func (r ArtifactRef) Target() (host, app, revision string, ok bool) {
	return r.Host, r.App, r.Revision, pathSegment(r.Host) && pathSegment(r.App) && r.Version().Valid()
}

// ValidateVariants checks the submitted map before card changes invalidate entries.
func ValidateVariants(cards map[string]Card, variants map[string]Variant) error {
	for key, v := range variants {
		if _, ok := cards[key]; !ok {
			return fmt.Errorf("profile: variant requires an existing card")
		}
		if _, _, _, ok := v.Current.Target(); !ok {
			return fmt.Errorf("profile: invalid current artifact reference")
		}
		if v.Previous != nil && !v.Previous.Valid() {
			return fmt.Errorf("profile: invalid predecessor artifact reference")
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
