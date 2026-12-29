//go:build windows

package git

import (
	"path/filepath"
	"testing"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/transport"
)

func TestWindowsFileTransportClone(t *testing.T) {
	isolateGlobalConfig(t)
	src := makeTwoCommitRepo(t)
	ep, err := transport.NewEndpoint(filepath.ToSlash(src))
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct{ name, url string }{
		{"drive", filepath.ToSlash(src)},
		{"file-url", "file:///" + filepath.ToSlash(src)},
		{"serialized-drive", ep.String()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dst := filepath.Join(t.TempDir(), "clone")
			if _, err := gogit.PlainClone(dst, false, &gogit.CloneOptions{URL: tc.url}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
