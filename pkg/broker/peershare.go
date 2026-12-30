package broker

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/qiangli/coreutils/pkg/lockfile"

	"github.com/qiangli/yoke/pkg/boundary"
)

// Per-peer door credentials (Sprint 418 S9; the bounded slice of Sprint 308
// A3/A5 this door needs). The owner mints a credential for a named peer
// principal; only its SHA-256 is stored, beside the owner token. A request
// carrying it authenticates as "peer:<name>" and is admitted only while that
// peer's share policy is "allow" — minting does not share (deny by default),
// and revoking removes the credential outright. The owner token is unchanged
// and is never a share.

// PeerPrincipalPrefix prefixes every peer principal.
const PeerPrincipalPrefix = "peer:"

// Share policies.
const (
	ShareAllow = "allow"
	ShareDeny  = "deny"
)

// PeerShare is one peer's stored record. Hash is hex(sha256(credential)).
type PeerShare struct {
	Hash    string    `json:"sha256"`
	Share   string    `json:"share"`
	Created time.Time `json:"created"`
	Updated time.Time `json:"updated,omitempty"`
	// Email binds this credential to one Cloudbox member. Circle optionally
	// narrows that member to the owner's current circle label.
	Email  string `json:"email,omitempty"`
	Circle string `json:"circle,omitempty"`
	// Limits caps the peer's usage (nil = unlimited); see peerlimit.go.
	Limits *PeerLimits `json:"limits,omitempty"`
	// Commands is the exact set of named slash commands this peer may run.
	// An empty set denies all named commands.
	Commands []string `json:"commands,omitempty"`
	// ShareAgent is the owner's yes to commands that start an agent for this
	// peer. A new command list needs it again.
	ShareAgent bool `json:"share_agent,omitempty"`
}

// PeerShares is the on-disk peers file.
type PeerShares struct {
	Peers map[string]PeerShare `json:"peers"`
}

var peerNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)

// ValidPeerName reports whether name may name a peer principal.
func ValidPeerName(name string) bool { return peerNameRE.MatchString(name) }

func hashCredential(cred string) string {
	sum := sha256.Sum256([]byte(cred))
	return hex.EncodeToString(sum[:])
}

// LoadPeerShares reads path; a missing file is an empty policy.
func LoadPeerShares(path string) (PeerShares, error) {
	ps := PeerShares{Peers: map[string]PeerShare{}}
	if path == "" {
		return ps, nil
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return ps, nil
	}
	if err != nil {
		return ps, err
	}
	if err := json.Unmarshal(data, &ps); err != nil {
		return PeerShares{Peers: map[string]PeerShare{}}, fmt.Errorf("broker: invalid peers file: %w", err)
	}
	if ps.Peers == nil {
		ps.Peers = map[string]PeerShare{}
	}
	return ps, nil
}

func savePeerShares(path string, ps PeerShares) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(ps, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, werr := f.Write(append(data, '\n'))
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(tmp, 0o600)
	}
	if werr == nil {
		werr = os.Rename(tmp, path)
	}
	if werr != nil {
		_ = os.Remove(tmp)
	}
	return werr
}

// updatePeerShares applies fn to the peers file under an exclusive lock, so
// the owner CLI and the door's self-service route never lose each other's
// records. Nothing is written when fn fails.
func updatePeerShares(path string, fn func(*PeerShares) error) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	lock, err := lockfile.AcquireWithin(path+".lock", 10*time.Second, lockfile.Holder{Name: "llm peer", Intent: "update peers file"})
	if err != nil {
		return fmt.Errorf("broker: peers file busy: %w", err)
	}
	defer lock.Release()
	ps, err := LoadPeerShares(path)
	if err != nil {
		return err
	}
	if err := fn(&ps); err != nil {
		return err
	}
	return savePeerShares(path, ps)
}

// MintPeerCredential creates (or rotates) name's credential and returns it.
// The share policy starts at deny unless share says otherwise; rotating keeps
// the existing policy. The credential is returned once and never stored.
func MintPeerCredential(path, name, share string, now time.Time) (string, error) {
	return MintPeerCredentialFor(path, name, share, "", "", now)
}

// MintPeerCredentialFor is MintPeerCredential plus an optional membership
// binding. Empty email/circle preserve an existing binding during rotation.
func MintPeerCredentialFor(path, name, share, email, circle string, now time.Time) (string, error) {
	return mintPeer(path, name, share, "", email, circle, now)
}

// mintSelfPeer mints or rotates a self-service peer: a new record starts
// shared, a rotation keeps the owner's share policy and limits. The choice
// is made under the peers-file lock, so a concurrent owner edit wins.
func mintSelfPeer(path, name, email, circle string, now time.Time) (string, error) {
	return mintPeer(path, name, "", ShareAllow, email, circle, now)
}

// mintPeer sets share on every mint, else shareIfNew on a new record only.
func mintPeer(path, name, share, shareIfNew, email, circle string, now time.Time) (string, error) {
	if !ValidPeerName(name) && !validSelfPeerName(name) {
		return "", fmt.Errorf("broker: invalid peer name %q (want [a-z0-9][a-z0-9._-]*)", name)
	}
	if share != "" && share != ShareAllow && share != ShareDeny {
		return "", fmt.Errorf("broker: share must be %s or %s", ShareAllow, ShareDeny)
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	cred := "bpeer_" + hex.EncodeToString(raw)
	err := updatePeerShares(path, func(ps *PeerShares) error {
		rec, existed := ps.Peers[name]
		if !existed {
			rec = PeerShare{Share: ShareDeny, Created: now}
			if shareIfNew != "" {
				rec.Share = shareIfNew
			}
		} else {
			rec.Updated = now
		}
		if share != "" {
			rec.Share = share
		}
		if email != "" {
			rec.Email = strings.ToLower(strings.TrimSpace(email))
			rec.Circle = strings.TrimSpace(circle)
		}
		rec.Hash = hashCredential(cred)
		ps.Peers[name] = rec
		return nil
	})
	if err != nil {
		return "", err
	}
	return cred, nil
}

// SetPeerMember changes an existing peer's member binding. Empty email clears
// the binding and restores legacy owner-tool behavior.
func SetPeerMember(path, name, email, circle string, now time.Time) error {
	return updatePeerShares(path, func(ps *PeerShares) error {
		rec, ok := ps.Peers[name]
		if !ok {
			return fmt.Errorf("broker: no peer %q (mint one with `llm peer add %s`)", name, name)
		}
		rec.Email = strings.ToLower(strings.TrimSpace(email))
		rec.Circle = strings.TrimSpace(circle)
		if rec.Email == "" {
			rec.Circle = ""
		}
		rec.Updated = now
		ps.Peers[name] = rec
		return nil
	})
}

// SetPeerShare sets an existing peer's share policy.
func SetPeerShare(path, name, share string, now time.Time) error {
	if share != ShareAllow && share != ShareDeny {
		return fmt.Errorf("broker: share must be %s or %s", ShareAllow, ShareDeny)
	}
	return updatePeerShares(path, func(ps *PeerShares) error {
		rec, ok := ps.Peers[name]
		if !ok {
			return fmt.Errorf("broker: no peer %q (mint one with `llm peer add %s`)", name, name)
		}
		rec.Share, rec.Updated = share, now
		ps.Peers[name] = rec
		return nil
	})
}

// SetPeerCommands replaces the named commands allowed for an existing peer.
func SetPeerCommands(path, name string, commands []string, now time.Time) error {
	for _, command := range commands {
		if command == "" || strings.ContainsAny(command, ",= /\t\n") {
			return fmt.Errorf("broker: invalid peer command %q", command)
		}
	}
	return updatePeerShares(path, func(ps *PeerShares) error {
		rec, ok := ps.Peers[name]
		if !ok {
			return fmt.Errorf("broker: no peer %q (mint one with `llm peer add %s`)", name, name)
		}
		rec.Commands, rec.ShareAgent = append([]string(nil), commands...), false
		rec.Updated = now
		ps.Peers[name] = rec
		return nil
	})
}

// SetPeerShareAgent switches whether an existing peer may start agents here.
func SetPeerShareAgent(path, name string, on bool, now time.Time) error {
	return updatePeerShares(path, func(ps *PeerShares) error {
		rec, ok := ps.Peers[name]
		if !ok {
			return fmt.Errorf("broker: no peer %q (mint one with `llm peer add %s`)", name, name)
		}
		rec.ShareAgent, rec.Updated = on, now
		ps.Peers[name] = rec
		return nil
	})
}

// RevokePeer deletes name's credential; a request carrying it is then an
// unknown bearer (401).
func RevokePeer(path, name string) error {
	return updatePeerShares(path, func(ps *PeerShares) error {
		if _, ok := ps.Peers[name]; !ok {
			return fmt.Errorf("broker: no peer %q", name)
		}
		delete(ps.Peers, name)
		return nil
	})
}

// Names lists the peers, sorted.
func (ps PeerShares) Names() []string {
	out := make([]string, 0, len(ps.Peers))
	for n := range ps.Peers {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// errPeerNotShared is a known peer whose share policy does not admit it.
var errPeerNotShared = errors.New("peer credential is valid but this door does not share with that peer (share: deny); the owner can run `llm peer share NAME allow`")

// MemberAuthorizer supplies active+mutual Cloudbox membership decisions.
type MemberAuthorizer interface {
	Decide(context.Context, string, []string) (boundary.Decision, error)
}

type peerAuthorization struct {
	principal string
	limits    *PeerLimits
	member    *boundary.Decision
	commands  []string
	// shareAgent: the owner lets this peer start agents (PeerShare.ShareAgent).
	shareAgent bool
	offerName  string
	relation   string
}

type peerMemberRefusal struct{ reason string }

func (e *peerMemberRefusal) Error() string { return e.reason }

// authorizePeer matches presented against the stored peer hashes. It returns
// ("", nil) when no peer matches, so the caller reports an unknown bearer.
// The file is read per request so share/revoke/limit take effect without
// restart; the matched peer's limits come back with it.
func (b *Broker) authorizePeer(ctx context.Context, presented string) (peerAuthorization, error) {
	if b.opts.PeersFile == "" {
		return peerAuthorization{}, nil
	}
	ps, err := LoadPeerShares(b.opts.PeersFile)
	if err != nil {
		return peerAuthorization{}, errors.New("peer policy unreadable; refusing peer credentials")
	}
	got := hashCredential(presented)
	var match string
	for _, name := range ps.Names() {
		if subtle.ConstantTimeCompare([]byte(got), []byte(strings.ToLower(ps.Peers[name].Hash))) == 1 {
			match = name
		}
	}
	if match == "" {
		return peerAuthorization{}, nil
	}
	auth := peerAuthorization{principal: PeerPrincipalPrefix + match, limits: ps.Peers[match].Limits, commands: ps.Peers[match].Commands, shareAgent: ps.Peers[match].ShareAgent}
	if ps.Peers[match].Share != ShareAllow {
		return auth, errPeerNotShared
	}
	rec := ps.Peers[match]
	if rec.Email == "" {
		return auth, nil
	}
	if b.opts.Members == nil {
		return auth, &peerMemberRefusal{reason: "member list unavailable; refusing member-bound peer"}
	}
	grants := []string{rec.Email}
	if rec.Circle != "" {
		grants = []string{rec.Circle}
	}
	decision, err := b.opts.Members.Decide(ctx, rec.Email, grants)
	if err == nil || decision.Offline {
		auth.member = &decision
	}
	if err != nil {
		return auth, &peerMemberRefusal{reason: fmt.Sprintf("member check unavailable; refusing %s: %v", auth.principal, err)}
	}
	if !decision.Allowed {
		return auth, &peerMemberRefusal{reason: fmt.Sprintf("%s is not an active mutual member allowed by this peer grant", rec.Email)}
	}
	return auth, nil
}

// peerRouteAllowed is the whole surface a shared peer may reach: inference
// (including slash / capability tool-command runs), the model listing (so a
// peer's client can discover the served ids) and health. Sticky management,
// the native engine API and cligw's own surface stay owner-only.
func peerRouteAllowed(method, path string) bool {
	switch path {
	case "/health", "/v1/models", "/openai/v1/models":
		return method == "GET"
	}
	if method != "POST" {
		return false
	}
	return isInferencePath(path)
}
