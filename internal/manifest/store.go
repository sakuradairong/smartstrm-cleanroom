// Package manifest keeps the durable ownership ledger for generated outputs.
package manifest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/sakuradairong/smartstrm-cleanroom/internal/pathpolicy"
)

const maximumBytes = 64 << 20

type Entry struct {
	RelativePath string    `json:"relative_path"`
	StorageID    string    `json:"storage_id"`
	SourcePath   string    `json:"source_path"`
	Kind         string    `json:"kind"` // strm or asset
	Size         int64     `json:"size"`
	SHA256       string    `json:"sha256"`
	UpdatedAt    time.Time `json:"updated_at"`
}

type Document struct {
	Version     int              `json:"version"`
	TaskID      string           `json:"task_id"`
	Destination string           `json:"destination"`
	UpdatedAt   time.Time        `json:"updated_at"`
	Entries     map[string]Entry `json:"entries"`
	Exists      bool             `json:"exists"`
}

// Store serializes read/modify/publish within an application. Manager's task
// operation locks also serialize generation, toolbox actions and reloads.
// An empty directory is an in-memory store for embedded callers without a
// persistent configuration; the server always uses the configuration data dir.
type Store struct {
	mu        sync.Mutex
	directory string
	memory    map[string]Document
}

func New(directory string) *Store {
	return &Store{directory: directory, memory: make(map[string]Document)}
}

func fileName(taskID, destination string) string {
	h := sha256.Sum256([]byte(taskID + "\x00" + filepath.Clean(destination)))
	return hex.EncodeToString(h[:]) + ".json"
}

func (s *Store) Load(taskID, destination string) (Document, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.load(taskID, destination)
}

func (s *Store) load(taskID, destination string) (Document, error) {
	doc := Document{Version: 1, TaskID: taskID, Destination: filepath.Clean(destination), Entries: make(map[string]Entry)}
	name := fileName(taskID, destination)
	if s.directory == "" {
		if saved, ok := s.memory[name]; ok {
			doc = saved
			doc.Entries = cloneEntries(saved.Entries)
		}
		return doc, nil
	}
	dir, err := pathpolicy.OpenDirectory(s.directory, false)
	if errors.Is(err, os.ErrNotExist) {
		return doc, nil
	}
	if err != nil {
		return Document{}, err
	}
	defer dir.Close()
	data, err := pathpolicy.ReadFileAt(dir, name, maximumBytes)
	if errors.Is(err, os.ErrNotExist) {
		return doc, nil
	}
	if err != nil {
		return Document{}, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&doc); err != nil {
		return Document{}, fmt.Errorf("decode output manifest: %w", err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return Document{}, fmt.Errorf("invalid trailing output manifest data")
	}
	if doc.Version != 1 || doc.TaskID != taskID || doc.Destination != filepath.Clean(destination) || doc.Entries == nil {
		return Document{}, fmt.Errorf("output manifest identity/version mismatch")
	}
	for key, entry := range doc.Entries {
		if key != entry.RelativePath {
			return Document{}, fmt.Errorf("output manifest entry key mismatch")
		}
		if err := validateEntry(entry); err != nil {
			return Document{}, err
		}
	}
	doc.Exists = true
	return doc, nil
}

func validateEntry(e Entry) error {
	_, hashErr := hex.DecodeString(e.SHA256)
	if !filepath.IsLocal(e.RelativePath) || e.RelativePath == "." || strings.Contains(e.RelativePath, `\`) || path.Clean(e.RelativePath) != e.RelativePath ||
		e.StorageID == "" || !strings.HasPrefix(e.SourcePath, "/") || path.Clean(e.SourcePath) != e.SourcePath || strings.ContainsRune(e.SourcePath, 0) ||
		(e.Kind != "strm" && e.Kind != "asset") || e.Size < 0 || len(e.SHA256) != 64 || hashErr != nil || e.UpdatedAt.IsZero() {
		return fmt.Errorf("invalid output manifest entry")
	}
	return nil
}

func cloneEntries(entries map[string]Entry) map[string]Entry {
	clone := make(map[string]Entry, len(entries))
	for k, v := range entries {
		clone[k] = v
	}
	return clone
}

// Update publishes the whole task ledger only after the callback succeeds.
// Failed or canceled writes leave the previous ledger readable and intact.
func (s *Store) Update(ctx context.Context, taskID, destination string, change func(*Document) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	doc, err := s.load(taskID, destination)
	if err != nil {
		return err
	}
	if err := change(&doc); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	for key, entry := range doc.Entries {
		if key != entry.RelativePath {
			return fmt.Errorf("output manifest entry key mismatch")
		}
		if err := validateEntry(entry); err != nil {
			return err
		}
	}
	doc.Exists, doc.UpdatedAt = true, time.Now().UTC()
	if s.directory == "" {
		doc.Entries = cloneEntries(doc.Entries)
		s.memory[fileName(taskID, destination)] = doc
		return nil
	}
	data, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	if len(data) > maximumBytes {
		return fmt.Errorf("output manifest exceeds size limit")
	}
	return pathpolicy.AtomicPrivateFile(ctx, filepath.Join(s.directory, fileName(taskID, destination)), func(w io.Writer) error {
		_, err := w.Write(data)
		return err
	})
}

func (s *Store) Record(ctx context.Context, taskID, destination string, entry Entry) error {
	return s.Update(ctx, taskID, destination, func(doc *Document) error {
		doc.Entries[entry.RelativePath] = entry
		return nil
	})
}

func (s *Store) Forget(ctx context.Context, taskID, destination, relative string) error {
	return s.Update(ctx, taskID, destination, func(doc *Document) error {
		delete(doc.Entries, relative)
		return nil
	})
}
