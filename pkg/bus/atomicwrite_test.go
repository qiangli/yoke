// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package bus

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// Concurrent writers of one file must each succeed: a fixed temp name let
// one rename the other's temp file away ("rename x.tmp: no such file").
func TestWriteFileAtomicConcurrent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "subs.json")
	var wg sync.WaitGroup
	errs := make(chan error, 64)
	for i := 0; i < 64; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- writeFileAtomic(path, []byte("{}\n"), 0o600)
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	if len(entries) != 1 {
		t.Fatalf("temp files left behind: %v", entries)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("stat = %v %v", info, err)
	}
}
