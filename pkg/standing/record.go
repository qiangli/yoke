// Package standing verifies measured work stored by the two participating
// owners. Feed keys sign the evidence locally. No record is sent to the hub.
package standing

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/qiangli/yoke/pkg/feed"
)

// Work identifies a particular completed review or benchmark run, including
// the seat under its owner and the model that earned this result.
type Work struct {
	ID       string  `json:"id"`
	Owner    string  `json:"owner"`
	Seat     string  `json:"seat"`
	Vendor   string  `json:"vendor"`
	Model    string  `json:"model"`
	Peer     string  `json:"peer"`
	Source   string  `json:"source"`
	Artifact string  `json:"artifact"`
	Score    float64 `json:"score"`
}

type Signature struct {
	Owner     string `json:"owner"`
	Pubkey    string `json:"pubkey"`
	Signature string `json:"signature"`
}

type Record struct {
	Work       Work        `json:"work"`
	Signatures []Signature `json:"signatures,omitempty"`
}

func validField(s string) bool {
	return s != "" && strings.TrimSpace(s) == s && len(s) <= 2048 && utf8.ValidString(s) && strings.IndexFunc(s, unicode.IsControl) < 0
}

func (r Record) Validate() error {
	w := r.Work
	if !validField(w.Owner) || !validField(w.Peer) || strings.EqualFold(w.Owner, w.Peer) {
		return errors.New("standing: provide two distinct owners for the seat and its reviewer")
	}
	if !validField(w.ID) || !validField(w.Seat) || !validField(w.Vendor) || !validField(w.Model) || !validField(w.Artifact) {
		return errors.New("standing: incomplete work; supply a run ID, seat, vendor, model and artifact")
	}
	// Preserve the native scales. The ladder records partial or full delivery,
	// while the L1 grader awards zero or two points.
	review := w.Source == "review" && (w.Score == 0.5 || w.Score == 1)
	benchmark := w.Source == "benchmark" && (w.Score == 0 || w.Score == 2)
	if !review && !benchmark {
		return errors.New("standing: invalid measurement; regenerate from a completed review or benchmark")
	}
	return nil
}

// The measuring owner signs first. The seat owner countersigns that exact
// signature, preventing a replacement evaluator from reusing their consent.
func (r Record) payload(i int) []byte {
	r.Signatures = r.Signatures[:i]
	body, _ := json.Marshal(r) // Validate excludes non-finite scores.
	return append([]byte("dhnt-standing-v1\n"), body...)
}

func (r Record) signer(i int) string {
	if i == 0 {
		return r.Work.Peer
	}
	return r.Work.Owner
}

func canonical(s string, size int) bool {
	raw, err := base64.StdEncoding.Strict().DecodeString(s)
	return err == nil && len(raw) == size && base64.StdEncoding.EncodeToString(raw) == s
}

func (r Record) check() error {
	if err := r.Validate(); err != nil {
		return err
	}
	if len(r.Signatures) > 2 {
		return errors.New("standing: unexpected signatures; request the original two-party record")
	}
	for i, s := range r.Signatures {
		if s.Owner != r.signer(i) || !canonical(s.Pubkey, ed25519.PublicKeySize) || !canonical(s.Signature, ed25519.SignatureSize) ||
			feed.VerifyPayload(s.Pubkey, s.Signature, r.payload(i)) != nil {
			return fmt.Errorf("standing: invalid signature for %q; request a fresh copy of the original record", r.signer(i))
		}
		if i == 1 && r.Signatures[0].Pubkey == s.Pubkey {
			return errors.New("standing: repeated signing key; use separate owner feed keys")
		}
	}
	return nil
}

// Sign records a measurement from the local source or countersigns it.
func (r *Record) Sign(as string, key ed25519.PrivateKey) error {
	if err := r.check(); err != nil {
		return err
	}
	i := len(r.Signatures)
	if i == 2 {
		return errors.New("standing: already signed by both owners; use standing verify")
	}
	if as != r.signer(i) {
		return fmt.Errorf("standing: wrong signer; obtain the signature from %q", r.signer(i))
	}
	if len(key) != ed25519.PrivateKeySize {
		return errors.New("standing: invalid key; load the owner's feed signing key")
	}
	pub, sig := feed.SignPayload(key, r.payload(i))
	if i == 1 && pub == r.Signatures[0].Pubkey {
		return errors.New("standing: repeated signing key; use separate owner feed keys")
	}
	r.Signatures = append(r.Signatures, Signature{as, pub, sig})
	return nil
}

func (r Record) Verify() error {
	if err := r.check(); err != nil {
		return err
	}
	if len(r.Signatures) != 2 {
		return errors.New("standing: incomplete record; obtain both owner signatures")
	}
	return nil
}

type Signer struct {
	Owner  string `json:"owner"`
	Pubkey string `json:"pubkey"`
	Known  bool   `json:"known"`
}

type Verified struct {
	Work    Work     `json:"work"`
	Signers []Signer `json:"signers"`
}

// Select verifies before selection. A missing countersignature contributes
// nothing. Identical copies from both owners count once. Conflicting versions
// of a completed work ID cannot silently supersede one another.
func Select(records []Record, owner, seat string, known map[string]string) ([]Verified, error) {
	return new(selection).selectRecords(records, owner, seat, known)
}

type selection struct {
	Records []Verified     `json:"records"`
	Skipped int            `json:"skipped,omitempty"`
	Causes  map[string]int `json:"causes,omitempty"`
}

func (s *selection) skip(cause string) {
	if s.Causes == nil {
		s.Causes = map[string]int{}
	}
	s.Skipped++
	s.Causes[cause]++
}

func (s *selection) selectRecords(records []Record, owner, seat string, known map[string]string) ([]Verified, error) {
	if !validField(owner) || !validField(seat) {
		return nil, errors.New("standing: specify --owner and --seat")
	}
	for name, pub := range known {
		if !validField(name) || !canonical(pub, ed25519.PublicKeySize) {
			return nil, errors.New("standing: invalid --known entry; supply an owner to feed public key JSON map")
		}
	}
	seen := make(map[[2]string]int)
	copies := make(map[[2]string]int)
	out := []Verified{}
recordsLoop:
	for _, r := range records {
		if err := r.check(); err != nil {
			s.skip(err.Error())
			continue
		}
		w := r.Work
		if w.Owner != owner || w.Seat != seat || len(r.Signatures) != 2 {
			continue
		}
		v := Verified{Work: w}
		for _, sig := range r.Signatures {
			pub, ok := known[sig.Owner]
			if ok && pub != sig.Pubkey {
				s.skip("signing key mismatch")
				continue recordsLoop
			}
			v.Signers = append(v.Signers, Signer{sig.Owner, sig.Pubkey, ok})
		}
		key := [2]string{w.Source, w.ID}
		copies[key]++
		if i, ok := seen[key]; ok {
			if i < 0 {
				continue
			}
			prev := out[i]
			if prev.Work != w || prev.Signers[0] != v.Signers[0] || prev.Signers[1] != v.Signers[1] {
				// Neither signed version can be preferred, regardless of input order.
				seen[key] = -1
			}
			continue
		}
		seen[key] = len(out)
		out = append(out, v)
	}
	valid := out[:0]
	for _, v := range out {
		key := [2]string{v.Work.Source, v.Work.ID}
		if seen[key] < 0 {
			for range copies[key] {
				s.skip("conflicting work")
			}
		} else {
			valid = append(valid, v)
		}
	}
	return valid, nil
}
