package fleet

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
)

// InstallMessageShape stages only the two approved message commands. Local
// builds never supply hashes for the download path or choose their own names.
func (p PackStore) InstallMessageShape(revision, binary string) error {
	if !regexp.MustCompile("^[0-9a-f]{40}$").MatchString(revision) {
		return fmt.Errorf("invalid shape revision")
	}
	v := shapeVersion(revision)
	if err := packVersion(v); err != nil {
		return err
	}
	manifest := []byte(fmt.Sprintf(`{"version":%q,"interface":1,"commands":[{"name":"mb"},{"name":"inbox"}]}`, v))
	return p.installPack(v, func(stage, name string, mode os.FileMode) (string, error) {
		target := filepath.Join(stage, name)
		if name == manifestName {
			return fmt.Sprintf("%x", sha256.Sum256(manifest)), os.WriteFile(target, manifest, mode)
		}
		f, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
		if err != nil {
			return "", err
		}
		digest, err := digestFile(binary, f)
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
		return digest, err
	})
}

func shapeVersion(revision string) string { return "v0.2.0-shape.g" + revision }

// UndoMessageShape leaves a later download or an already undone shape alone.
func (p PackStore) UndoMessageShape(revision string) error { return p.undoPack(shapeVersion(revision)) }
