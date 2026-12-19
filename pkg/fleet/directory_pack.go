package fleet

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"strings"
)

// DirectoryPack replaces one approved public file in transit. The release
// signature covers its location, digest, file mode and position in the tree.
type DirectoryPack struct {
	Path   string            `json:"path"`
	URL    string            `json:"url"`
	Digest [sha256.Size]byte `json:"sha256"`
}

func (r DirectoryRelease) packFile(name string) (*SnapshotFile, error) {
	if path.Clean(name) == name && strings.HasPrefix(name, "public/") && strings.HasSuffix(name, ".json") {
		for i := range r.Snapshot.Files {
			f := &r.Snapshot.Files[i]
			if f.Path == name && f.Mode == "0100644" {
				return f, nil
			}
		}
	}
	return nil, errors.New("choose an approved regular JSON file with --pack public/data.json")
}

// ExternalizePack passes only the approved bytes to the publisher, never
// reading the developer's working tree or the owner's private record store.
func (r *DirectoryRelease) ExternalizePack(ctx context.Context, name string, put func(string, []byte) (string, error)) error {
	f, err := r.packFile(name)
	if err != nil {
		return err
	}
	if !json.Valid(f.Content) {
		return errors.New("fix the JSON file and run bashy shape approve before publishing")
	}
	p := DirectoryPack{Path: name, Digest: sha256.Sum256(f.Content)}
	p.URL, err = put(fmt.Sprintf("packs/%x.json", p.Digest), f.Content)
	if err != nil {
		return err
	}
	if _, err = p.read(ctx, r.Source); err != nil {
		return fmt.Errorf("check public access to --repo or --pack-url and retry bashy directory publish: %w", err)
	}
	r.Pack = &p
	f.Content = nil
	return nil
}

func (p DirectoryPack) read(ctx context.Context, source string) ([]byte, error) {
	u, err := url.Parse(p.URL)
	origin, _ := url.Parse(source)
	if err != nil || origin == nil || u.User != nil || u.Hostname() == "" || u.RawQuery != "" || u.Fragment != "" ||
		strings.EqualFold(u.Hostname(), origin.Hostname()) && (u.Host == origin.Host || !isLoopbackHost(u.Hostname())) ||
		!(u.Scheme == "https" || (u.Scheme == "http" && isLoopbackHost(u.Hostname()) && isLoopbackHost(origin.Hostname()))) {
		return nil, errors.New("use a separate public HTTPS store for the data pack")
	}
	var content []byte
	if err := readDirectoryObject(ctx, p.URL, &content, maxSnapshotBytes, true); err != nil {
		return nil, err
	}
	if sha256.Sum256(content) != p.Digest || !json.Valid(content) {
		return nil, errors.New("data differs from the signed JSON pack")
	}
	return content, nil
}

func (r *DirectoryRelease) loadPack(ctx context.Context) error {
	if r.Pack == nil {
		return nil
	}
	f, err := r.packFile(r.Pack.Path)
	if err != nil {
		return err
	}
	if f.Content != nil {
		return errors.New("ambiguous inline and external data")
	}
	f.Content, err = r.Pack.read(ctx, r.Source)
	return err
}
