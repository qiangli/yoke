// Package assetring exposes the ring catalog implemented in pkg/core/assetring.
package assetring

import (
	"io/fs"

	"github.com/qiangli/yoke/pkg/core/assetring"
)

type (
	Ring           = assetring.Ring
	Source         = assetring.Source
	DirSourcer     = assetring.DirSourcer
	Fingerprinter  = assetring.Fingerprinter
	Row[E any]     = assetring.Row[E]
	Catalog[E any] = assetring.Catalog[E]
)

const (
	RingEmbedded = assetring.RingEmbedded
	RingShared   = assetring.RingShared
	RingLocal    = assetring.RingLocal
	RingCloud    = assetring.RingCloud
)

func FolderFS(fsys fs.FS, ring Ring, marker string) Source {
	return assetring.FolderFS(fsys, ring, marker)
}

func FolderDir(dir string, ring Ring, marker string) Source {
	return assetring.FolderDir(dir, ring, marker)
}

func FileFS(fsys fs.FS, ring Ring, ext string) Source {
	return assetring.FileFS(fsys, ring, ext)
}

func FileDir(dir string, ring Ring, ext string) Source {
	return assetring.FileDir(dir, ring, ext)
}

func Fingerprint(sources []Source) (string, bool) {
	return assetring.Fingerprint(sources)
}

func ExitCode(err error) int {
	return assetring.ExitCode(err)
}
