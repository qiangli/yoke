// Copyright (c) 2026 qiangli
// See LICENSE for licensing information.

package agentmem

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/prune"
)

const (
	maxNotesBytes = 16 << 10
	notesFile     = "notes.md"
	indexFile     = "index.json"
)

// ErrNotesFull means the requested note change would exceed the byte cap.
var ErrNotesFull = errors.New("agentmem: notes exceed 16 KiB")

// Store holds the notes and source pointers for one key.
type Store struct {
	dir string
}

// Index points to existing source records. Rooms are ordered oldest to newest.
type Index struct {
	Rooms         []string  `json:"rooms,omitempty"`
	LatestHandoff string    `json:"latest_handoff,omitempty"`
	SprintUUID    string    `json:"sprint_uuid,omitempty"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// DefaultDir returns the host-local agent memory directory.
func DefaultDir() string {
	if dir := strings.TrimSpace(os.Getenv("BASHY_AGENT_MEMORY_DIR")); dir != "" {
		return dir
	}
	return filepath.Join(prune.Home(), "agents")
}

// Open opens the directory for key, creating it with private permissions.
// An empty dir selects DefaultDir.
func Open(dir string, key Key) (*Store, error) {
	if key.value == "" {
		return nil, errors.New("agentmem: empty key")
	}
	if dir == "" {
		dir = DefaultDir()
	}
	path, err := filepath.Abs(filepath.Join(dir, key.Slug()))
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(path, 0o700); err != nil {
		return nil, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("agentmem: %s is not a store directory", path)
	}
	return &Store{dir: path}, nil
}

// Notes returns the stored notes, or an empty string if they cannot be read.
// Brief, AppendNote and ReplaceNotes report errors from their own I/O.
func (s *Store) Notes() string {
	text, _ := s.read(notesFile)
	return string(text)
}

// AppendNote adds a Markdown entry with a UTC timestamp and author.
func (s *Store) AppendNote(text, author string) error {
	unlock, err := s.lockNotes()
	if err != nil {
		return err
	}
	defer unlock()
	existing, err := s.read(notesFile)
	if err != nil {
		return err
	}
	stamp := time.Now().UTC().Format(time.RFC3339)
	entry := fmt.Sprintf("### %s — %s\n\n%s\n", stamp, author, text)
	if len(existing) != 0 {
		entry = "\n\n" + entry
	}
	return s.writeNotes(string(existing) + entry)
}

// ReplaceNotes replaces the entire notes document.
func (s *Store) ReplaceNotes(text string) error {
	unlock, err := s.lockNotes()
	if err != nil {
		return err
	}
	defer unlock()
	return s.writeNotes(text)
}

// Use a stable lock outside the key directories so notes can be atomically
// replaced without changing the lock's inode.
func (s *Store) lockNotes() (func(), error) {
	path := filepath.Join(filepath.Dir(s.dir), ".notes.lock")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	unlock, err := lockFile(file)
	if err != nil {
		file.Close()
		return nil, fmt.Errorf("agentmem: lock notes: %w", err)
	}
	return func() {
		unlock()
		file.Close()
	}, nil
}

func (s *Store) writeNotes(text string) error {
	if len(text) > maxNotesBytes {
		return ErrNotesFull
	}
	return s.write(notesFile, []byte(text))
}

// LoadIndex returns an empty index for a store that has no index file yet.
func (s *Store) LoadIndex() (Index, error) {
	var index Index
	data, err := s.read(indexFile)
	if err != nil || data == nil {
		return index, err
	}
	if err := json.Unmarshal(data, &index); err != nil {
		return Index{}, fmt.Errorf("agentmem: decode index: %w", err)
	}
	return index, nil
}

// SaveIndex atomically replaces the stored index.
func (s *Store) SaveIndex(index Index) error {
	data, err := json.MarshalIndent(index, "", "  ")
	if err != nil {
		return err
	}
	return s.write(indexFile, append(data, '\n'))
}

func (s *Store) read(name string) ([]byte, error) {
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	data, err := root.ReadFile(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return data, err
}

func (s *Store) write(name string, data []byte) error {
	file, err := os.CreateTemp(s.dir, ".memory-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(data)
	closeErr := file.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		return err
	}
	return os.Rename(file.Name(), filepath.Join(s.dir, name))
}
