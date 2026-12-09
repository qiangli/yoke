//go:build !windows

package secrets

import "os"

func privateKeyTemp(dir string) (*os.File, error) { return os.CreateTemp(dir, ".vault-key-*") }
