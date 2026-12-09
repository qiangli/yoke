package secrets

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/spf13/cobra"
)

// The vault transports opaque strings. Keep the version and encrypted bytes
// together so backups and clients that preserve values preserve their kind.
const machinePrefix = "bashy:machine-only:v1:"
const importFix = "export the key on the original machine with 'bashy secret key export FILE', transfer FILE privately, then run 'bashy secret key import FILE'"

func machinePath() (string, error) {
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("set XDG_CONFIG_HOME to your config directory: %w", err)
		}
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "matrix", "vault-machine.key"), nil
}

func readKey(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || (runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0) {
		return nil, fmt.Errorf("use an owner-only regular key file at %s (chmod 600)", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	key, err := io.ReadAll(io.LimitReader(f, 33))
	if err != nil {
		return nil, err
	}
	if len(key) != 32 {
		return nil, errors.New("invalid machine key length")
	}
	return key, nil
}

// Link publishes a complete 0600 file without replacing a concurrent winner.
func publishKey(path string, key []byte) error {
	f, err := privateKeyTemp(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(key)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Link(f.Name(), path)
}

func machineKey(create bool) ([]byte, error) {
	path, err := machinePath()
	if err != nil {
		return nil, err
	}
	key, err := readKey(path)
	if create && errors.Is(err, os.ErrNotExist) {
		if err = os.MkdirAll(filepath.Dir(path), 0700); err == nil {
			key = make([]byte, 32)
			rand.Read(key)
			err = publishKey(path, key)
			if err == nil || errors.Is(err, os.ErrExist) {
				key, err = readKey(path)
			}
		}
	}
	if err != nil {
		return nil, fmt.Errorf("check the permissions on %s or %s: %w", path, importFix, err)
	}
	return key, nil
}

func machineAEAD(create bool) (cipher.AEAD, error) {
	key, err := machineKey(create)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func sealMachine(name, value string) (string, error) {
	a, err := machineAEAD(true)
	if err != nil {
		return "", err
	}
	return machinePrefix + base64.RawStdEncoding.EncodeToString(a.Seal(nil, nil, []byte(value), []byte(name))), nil
}

func openMachine(name, value string) (string, error) {
	data, ok := strings.CutPrefix(value, machinePrefix)
	if !ok {
		return value, nil
	}
	a, err := machineAEAD(false)
	if err != nil {
		return "", err
	}
	ciphertext, err := base64.RawStdEncoding.DecodeString(data)
	if err == nil {
		plain, err := a.Open(nil, nil, ciphertext, []byte(name))
		if err == nil {
			return string(plain), nil
		}
	}
	return "", fmt.Errorf("cannot authenticate machine-only secret %q: restore the original ciphertext or %s", name, importFix)
}

func newMachineKeyCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "key", Short: "Transfer the machine-only vault key between your machines"}
	cmd.AddCommand(&cobra.Command{Use: "export FILE", Short: "Save the key to a new private file for transfer", Args: cobra.ExactArgs(1), RunE: func(c *cobra.Command, args []string) error {
		if err := CheckReveal(os.Environ(), revealInteractive(c.InOrStdin())); err != nil {
			return err
		}
		key, err := machineKey(false)
		if err != nil {
			return err
		}
		if err = publishKey(args[0], key); err != nil {
			return fmt.Errorf("choose a new file in a writable private directory: %w", err)
		}
		return nil
	}})
	cmd.AddCommand(&cobra.Command{Use: "import FILE", Short: "Install a privately transferred key on this machine", Args: cobra.ExactArgs(1), RunE: func(c *cobra.Command, args []string) error {
		if err := CheckReveal(os.Environ(), revealInteractive(c.InOrStdin())); err != nil {
			return err
		}
		key, err := readKey(args[0])
		if err != nil {
			return fmt.Errorf("%s: %w", importFix, err)
		}
		path, err := machinePath()
		if err != nil {
			return err
		}
		if err = os.MkdirAll(filepath.Dir(path), 0700); err == nil {
			err = publishKey(path, key)
		}
		if errors.Is(err, os.ErrExist) {
			existing, e := readKey(path)
			if e == nil && bytes.Equal(key, existing) {
				return nil
			}
			return fmt.Errorf("back up the existing key at %s and move it aside before importing a different key", path)
		}
		if err != nil {
			return fmt.Errorf("check write access to %s and retry import: %w", path, err)
		}
		return nil
	}})
	return cmd
}

// Open only requested references. A missing key for an unrelated item must
// neither break ordinary bindings nor trigger the network-failure cache.
func openBindings(items []Item, bindings []binding, warnings io.Writer) (opened, cacheable []Item) {
	wanted := make(map[string]bool, len(bindings))
	for _, bd := range bindings {
		if bd.isRef {
			wanted[bd.ref] = true
		}
	}
	for _, it := range items {
		if !strings.HasPrefix(it.Value, machinePrefix) {
			opened = append(opened, it)
			cacheable = append(cacheable, it)
			continue
		}
		if !wanted[it.Name] {
			continue
		}
		value, err := openMachine(it.Name, it.Value)
		if err != nil {
			fmt.Fprintf(warnings, "bashy secret: %q: %v\n", it.Name, err)
			continue
		}
		it.Value = value
		opened = append(opened, it)
	}
	return opened, cacheable
}
