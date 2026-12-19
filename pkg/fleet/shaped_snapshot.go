package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/qiangli/yoke/pkg/coopauth"
)

const (
	ShapedUpstreamBranch = plumbing.ReferenceName("refs/heads/upstream")
	snapshotMessage      = "Import owner snapshot\n\nUpstream-Revision: "
	maxSnapshotBytes     = 8 << 20
	// The site MCP encodes blobs in base64 and can include both a text
	// representation and structured content in the same response.
	maxSnapshotResponse = 4 * maxSnapshotBytes
)

type SnapshotFile struct {
	Path    string `json:"path"`
	Mode    string `json:"mode"`
	Content []byte `json:"content"` // JSON base64, including binary files and symlink targets
}

type ShapedSnapshot struct {
	Revision string         `json:"revision"`
	Files    []SnapshotFile `json:"files"`
}

// FetchShapedSnapshot rechecks signed listings on every pull. Only the owner
// app route uses the member transport and its account credential.
func FetchShapedSnapshot(ctx context.Context, route, email string) (ShapedSnapshot, error) {
	var snapshot ShapedSnapshot
	if _, directory := directoryRoute(route); directory {
		base, _, paired := ResolveSocialAccount("", "")
		if !paired {
			return snapshot, fmt.Errorf("pair with the publishing directory before pulling a signed app")
		}
		return fetchDirectorySnapshot(ctx, route, base, trustedDirectoryKey)
	}
	endpoint, err := ParseOwnerAppBase(route)
	if err != nil {
		return snapshot, err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	auth, err := NewOwnerAppTransport(endpoint, email)
	if err != nil {
		return snapshot, err
	}
	denied := new(int)
	httpClient := &http.Client{
		Transport:     snapshotTransport{base: auth, denied: denied},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "bashy", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: endpoint.URL + "/mcp", HTTPClient: httpClient,
		DisableStandaloneSSE: true, MaxRetries: -1, MaxEventSize: maxSnapshotResponse,
	}, nil)
	if err != nil {
		if *denied != 0 {
			return snapshot, ownerAppDenied(endpoint, *denied)
		}
		return snapshot, fmt.Errorf("connect to owner app MCP: %w", err)
	}
	defer session.Close()
	reply, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "shape_pull", Arguments: struct{}{}})
	if err != nil {
		if *denied != 0 {
			return snapshot, ownerAppDenied(endpoint, *denied)
		}
		return snapshot, fmt.Errorf("call shape_pull: %w", err)
	}
	if reply.IsError {
		if len(reply.Content) == 1 {
			if content, ok := reply.Content[0].(*mcp.TextContent); ok {
				detail := strings.Join(strings.Fields(content.Text), " ")
				if detail != "" {
					return snapshot, fmt.Errorf("shape_pull was refused by the owner app: %.512s", detail)
				}
			}
		}
		return snapshot, fmt.Errorf("shape_pull was refused by the owner app")
	}
	var data []byte
	if reply.StructuredContent != nil {
		data, err = json.Marshal(reply.StructuredContent)
	} else if len(reply.Content) == 1 {
		if content, ok := reply.Content[0].(*mcp.TextContent); ok {
			data = []byte(content.Text)
		}
	}
	// The site adapter wraps the snapshot in its common shape result.
	var envelope struct {
		Result json.RawMessage `json:"result"`
	}
	if err == nil {
		err = json.Unmarshal(data, &envelope)
	}
	if err == nil {
		if envelope.Result != nil {
			data = envelope.Result
		}
		err = json.Unmarshal(data, &snapshot)
	}
	if err != nil || !plumbing.IsHash(snapshot.Revision) || snapshot.Files == nil {
		return ShapedSnapshot{}, fmt.Errorf("shape_pull did not return a source revision and file list")
	}
	return snapshot, nil
}

// NewOwnerAppTransport authenticates requests to a validated owner app endpoint
// using the paired account. HTTPS exchanges and refreshes the proxy bearer;
// only an HTTP loopback endpoint receives an explicit identity header.
func NewOwnerAppTransport(endpoint SatelliteAppEndpoint, email string) (http.RoundTripper, error) {
	auth := ownerAppTransport{base: http.DefaultTransport}
	if strings.HasPrefix(endpoint.Satellite, "http://") {
		if email == "" {
			email = PairedOwnerEmail()
		}
		if email == "" {
			email = coopauth.SystemUser()
		}
		auth.email = strings.TrimPrefix(email, "cloud:")
		// The outpost honours a cloud identity only on hub ingress, which it
		// recognises by the forwarded prefix; the loopback fake stands in for
		// the hub, so it sends both, as the hub and the e2e stubs do.
		auth.prefix = "/app/" + endpoint.App
	} else {
		client, err := NewSatelliteClient(endpoint.Satellite, "")
		if err != nil {
			return nil, err
		}
		auth.tokens = &SatelliteTokenSource{Client: client}
	}
	return auth, nil
}

type ownerAppTransport struct {
	base   http.RoundTripper
	email  string
	prefix string
	tokens *SatelliteTokenSource
}

func (t ownerAppTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	if t.email != "" {
		req.Header.Set("X-Periscope-User", t.email)
		if t.prefix != "" {
			req.Header.Set("X-Forwarded-Prefix", t.prefix)
		}
	}
	if t.tokens != nil {
		token, err := t.tokens.Token(req.Context())
		if err != nil {
			return nil, fmt.Errorf("exchange member credential: %w", err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return t.base.RoundTrip(req)
}

type snapshotTransport struct {
	base   http.RoundTripper
	denied *int // the last 401 or 403 the owner's outpost answered
}

// ErrOwnerAppDenied is a copy refused because the owner's outpost does not
// admit this account to the app; its message names the cause and the fix.
var ErrOwnerAppDenied = errors.New("the owner's app does not admit this account")

func ownerAppDenied(endpoint SatelliteAppEndpoint, status int) error {
	return fmt.Errorf("%w (HTTP %d from app %s): only the owner's members with access to the app can take a copy. "+
		"Fix: ask the owner to invite you, then run `bashy member invitations` and `bashy member accept`, and run the same `bashy app add` again",
		ErrOwnerAppDenied, status, endpoint.App)
}

type snapshotBody struct {
	io.Reader
	io.Closer
}

func (t snapshotTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	res, err := t.base.RoundTrip(req)
	if err == nil && t.denied != nil && (res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden) {
		*t.denied = res.StatusCode
	}
	if err == nil {
		res.Body = snapshotBody{Reader: io.LimitReader(res.Body, maxSnapshotResponse+1), Closer: res.Body}
	}
	return res, err
}

// SnapshotRevision identifies the owner's revision recorded in a vendor commit.
func SnapshotRevision(c *object.Commit) string {
	revision, _ := strings.CutPrefix(strings.TrimSpace(c.Message), snapshotMessage)
	return revision
}

// StoreShapedSnapshot writes the exact snapshot tree as Git objects. It leaves
// refs and the worktree alone, including when an invalid snapshot is refused.
func StoreShapedSnapshot(repo *gogit.Repository, snapshot ShapedSnapshot, parent plumbing.Hash) (plumbing.Hash, error) {
	if !plumbing.IsHash(snapshot.Revision) || snapshot.Files == nil {
		return plumbing.ZeroHash, fmt.Errorf("invalid owner snapshot revision or file list")
	}
	dirs := map[string]map[string]object.TreeEntry{".": {}}
	remaining := maxSnapshotBytes
	for _, f := range snapshot.Files {
		remaining -= len(f.Path) + len(f.Content) + 128
		if remaining < 0 {
			return plumbing.ZeroHash, fmt.Errorf("snapshot exceeds the 8 MiB source limit")
		}
		if !fs.ValidPath(f.Path) || f.Path == "." || !filepath.IsLocal(f.Path) || strings.ContainsAny(f.Path, "\\:\x00") {
			return plumbing.ZeroHash, fmt.Errorf("invalid snapshot path %q", f.Path)
		}
		for segment := range strings.SplitSeq(f.Path, "/") {
			if strings.EqualFold(strings.TrimRight(segment, ". "), ".git") || strings.EqualFold(segment, "git~1") {
				return plumbing.ZeroHash, fmt.Errorf("snapshot path enters repository metadata: %q", f.Path)
			}
		}
		mode, err := filemode.New(f.Mode)
		switch mode {
		case filemode.Regular, filemode.Deprecated, filemode.Executable:
		case filemode.Symlink:
			target := string(f.Content)
			resolved := path.Join(path.Dir(f.Path), target)
			if target == "" || path.IsAbs(target) || strings.ContainsAny(target, "\\:\x00") ||
				resolved == ".." || strings.HasPrefix(resolved, "../") {
				return plumbing.ZeroHash, fmt.Errorf("snapshot symlink %q leaves the source tree", f.Path)
			}
		default:
			return plumbing.ZeroHash, fmt.Errorf("invalid snapshot mode %q for %q", f.Mode, f.Path)
		}
		if err != nil {
			return plumbing.ZeroHash, fmt.Errorf("invalid snapshot mode for %q: %w", f.Path, err)
		}
		dir, name := path.Dir(f.Path), path.Base(f.Path)
		if dirs[dir] == nil {
			dirs[dir] = map[string]object.TreeEntry{}
		}
		if _, exists := dirs[dir][name]; exists {
			return plumbing.ZeroHash, fmt.Errorf("duplicate snapshot path %q", f.Path)
		}
		blob := repo.Storer.NewEncodedObject()
		blob.SetType(plumbing.BlobObject)
		blob.SetSize(int64(len(f.Content)))
		w, err := blob.Writer()
		if err != nil {
			return plumbing.ZeroHash, err
		}
		_, writeErr := w.Write(f.Content)
		closeErr := w.Close()
		if writeErr != nil {
			return plumbing.ZeroHash, writeErr
		}
		if closeErr != nil {
			return plumbing.ZeroHash, closeErr
		}
		hash, err := repo.Storer.SetEncodedObject(blob)
		if err != nil {
			return plumbing.ZeroHash, err
		}
		dirs[dir][name] = object.TreeEntry{Name: name, Mode: mode, Hash: hash}
		for dir != "." {
			dir = path.Dir(dir)
			if dirs[dir] != nil {
				break
			}
			dirs[dir] = map[string]object.TreeEntry{}
		}
	}

	// A descending path sort stores every child before its parent.
	names := make([]string, 0, len(dirs))
	for dir := range dirs {
		if dir != "." {
			names = append(names, dir)
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(names)))
	names = append(names, ".")
	var treeHash plumbing.Hash
	for _, dir := range names {
		tree := &object.Tree{}
		for _, entry := range dirs[dir] {
			tree.Entries = append(tree.Entries, entry)
		}
		sort.Sort(object.TreeEntrySorter(tree.Entries))
		encoded := repo.Storer.NewEncodedObject()
		if err := tree.Encode(encoded); err != nil {
			return plumbing.ZeroHash, err
		}
		hash, err := repo.Storer.SetEncodedObject(encoded)
		if err != nil {
			return plumbing.ZeroHash, err
		}
		treeHash = hash
		if dir != "." {
			parent, name := path.Dir(dir), path.Base(dir)
			if _, exists := dirs[parent][name]; exists {
				return plumbing.ZeroHash, fmt.Errorf("snapshot path %q is both a file and a directory", dir)
			}
			dirs[parent][name] = object.TreeEntry{Name: name, Mode: filemode.Dir, Hash: hash}
		}
	}

	signature := object.Signature{Name: shapedAuthorName, Email: shapedAuthorMail, When: time.Now()}
	commit := &object.Commit{Author: signature, Committer: signature, TreeHash: treeHash, Message: snapshotMessage + snapshot.Revision + "\n"}
	if !parent.IsZero() {
		commit.ParentHashes = []plumbing.Hash{parent}
	}
	encoded := repo.Storer.NewEncodedObject()
	if err := commit.Encode(encoded); err != nil {
		return plumbing.ZeroHash, err
	}
	return repo.Storer.SetEncodedObject(encoded)
}

func importOwnerSnapshot(ctx context.Context, dir, route string) error {
	snapshot, err := FetchShapedSnapshot(ctx, route, "")
	if err != nil {
		return err
	}
	return checkoutSnapshot(dir, snapshot)
}

func checkoutSnapshot(dir string, snapshot ShapedSnapshot) error {
	repo, err := gogit.PlainInit(dir, false)
	if err != nil {
		return err
	}
	hash, err := StoreShapedSnapshot(repo, snapshot, plumbing.ZeroHash)
	if err != nil {
		return err
	}
	head, err := repo.Reference(plumbing.HEAD, false)
	if err != nil {
		return err
	}
	wt, err := repo.Worktree()
	if err != nil {
		return err
	}
	if err := wt.Checkout(&gogit.CheckoutOptions{Branch: head.Target(), Hash: hash, Create: true}); err != nil {
		return err
	}
	return repo.Storer.SetReference(plumbing.NewHashReference(ShapedUpstreamBranch, hash))
}
