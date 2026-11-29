package task

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sakuradairong/smartstrm-cleanroom/internal/config"
	"github.com/sakuradairong/smartstrm-cleanroom/internal/manifest"
	"github.com/sakuradairong/smartstrm-cleanroom/internal/pathpolicy"
	"github.com/sakuradairong/smartstrm-cleanroom/internal/signature"
	"github.com/sakuradairong/smartstrm-cleanroom/internal/storage"
)

type DeletionCapError struct{ Planned, Limit int }

func (e *DeletionCapError) Error() string {
	return fmt.Sprintf("自动同步删除已中止：计划删除 %d 个文件，超过配置上限 %d（sync_delete_max_count）；本次同步删除 0 个文件", e.Planned, e.Limit)
}

func sourceInScope(cfg config.TaskConfig, source string) bool {
	root := storage.CleanRemote(cfg.Source)
	return source == root || strings.HasPrefix(source, strings.TrimRight(root, "/")+"/")
}

// legacySource is only used to import an untracked signed STRM. Recorded bytes
// remain provable through their digest even after signing keys or URL plugins
// change; every entry must still match the active storage/source boundary.
func (g *Generator) legacySource(ctx context.Context, cfg config.TaskConfig, source storage.Storage, data []byte) (string, bool) {
	parsed, err := url.Parse(strings.TrimSpace(string(data)))
	if err != nil {
		return "", false
	}
	base, err := url.Parse(g.publicURL + "/stream/")
	if err != nil || parsed.Scheme != base.Scheme || parsed.Host != base.Host || parsed.User != nil || parsed.Fragment != "" || parsed.Path != base.Path+cfg.StorageID {
		return "", false
	}
	q := parsed.Query()
	locator, id := q.Get("path"), q.Get("id")
	if (locator == "") == (id == "") {
		return "", false
	}
	if id != "" {
		locator = "id:" + id
	}
	if !signature.Valid(g.token, cfg.StorageID, locator, q.Get("sig")) {
		return "", false
	}
	if id != "" {
		provider, ok := source.(storage.FileIDStorage)
		if !ok {
			return "", false
		}
		locator, err = provider.ResolveFileID(ctx, id)
		if err != nil {
			return "", false
		}
	}
	locator = storage.CleanRemoteExact(locator)
	return locator, sourceInScope(cfg, locator)
}

func digestBytes(data []byte) string {
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

func (g *Generator) recordOutput(ctx context.Context, cfg config.TaskConfig, target, source, kind, digest string, size int64) error {
	rel, err := filepath.Rel(cfg.Destination, target)
	if err != nil {
		return err
	}
	// Finish the ledger commit for a published output even when Stop arrives
	// between the output rename and this call. Further generation still observes
	// the original context; persistence is independently bounded.
	persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	return g.manifests.Record(persistCtx, cfg.ID, cfg.Destination, manifest.Entry{
		RelativePath: filepath.ToSlash(rel), StorageID: cfg.StorageID, SourcePath: storage.CleanRemoteExact(source),
		Kind: kind, SHA256: digest, Size: size, UpdatedAt: time.Now().UTC(),
	})
}

// planOutputs completes discovery and ownership validation before any capture,
// unlink or other output mutation. An error discards the entire deletion plan.
func (g *Generator) planOutputs(ctx context.Context, cfg config.TaskConfig, source storage.Storage, doc manifest.Document, expected map[string]struct{}, keep bool) (ClearResult, []manifest.Entry, error) {
	result := ClearResult{}
	plan := make([]manifest.Entry, 0)
	if _, err := pathpolicy.AbsoluteNonRoot(cfg.Destination); err != nil {
		return result, nil, err
	}
	dir, err := pathpolicy.OpenDirectory(cfg.Destination, false)
	if errors.Is(err, os.ErrNotExist) {
		return result, plan, nil
	}
	if err != nil {
		return result, nil, err
	}
	dir.Close()
	err = pathpolicy.WalkFiles(ctx, cfg.Destination, func(parent *os.File, current string, file os.DirEntry) error {
		rel, err := filepath.Rel(cfg.Destination, current)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		entry, recorded := doc.Entries[rel]
		isSTRM := strings.EqualFold(filepath.Ext(file.Name()), ".strm")
		if !recorded && !isSTRM {
			return nil
		}
		result.Scanned++
		if recorded {
			if entry.StorageID != cfg.StorageID || !sourceInScope(cfg, entry.SourcePath) {
				result.Kept++
				return nil
			}
			digest, size, err := pathpolicy.DigestFileAt(ctx, parent, file.Name())
			if err != nil {
				return err
			}
			if digest != entry.SHA256 || size != entry.Size {
				result.Kept++
				return nil
			}
		} else {
			if doc.Exists {
				result.Kept++
				return nil
			}
			info, err := file.Info()
			if err != nil {
				return err
			}
			if !info.Mode().IsRegular() || info.Size() > 64<<10 {
				result.Kept++
				return nil
			}
			data, err := pathpolicy.ReadFileAt(parent, file.Name(), 64<<10)
			if err != nil {
				return err
			}
			remote, owned := g.legacySource(ctx, cfg, source, data)
			if !owned {
				result.Kept++
				return nil
			}
			// A File ID resolver may block while the local file is replaced.
			digest, size, err := pathpolicy.DigestFileAt(ctx, parent, file.Name())
			if err != nil {
				return err
			}
			if digest != digestBytes(data) {
				result.Kept++
				return nil
			}
			entry = manifest.Entry{RelativePath: rel, StorageID: cfg.StorageID, SourcePath: remote, Kind: "strm", Size: size, SHA256: digest, UpdatedAt: time.Now().UTC()}
		}
		if entry.Kind == "strm" {
			result.ManagedSTRM++
		} else {
			result.ManagedAssets++
		}
		if _, exists := expected[filepath.Clean(current)]; exists {
			result.Kept++
			return nil
		}
		if keep {
			for _, pattern := range cfg.KeepLocal {
				if matched, _ := filepath.Match(pattern, file.Name()); matched {
					result.Kept++
					return nil
				}
			}
		}
		plan = append(plan, entry)
		result.Planned++
		return nil
	})
	if err == nil {
		err = ctx.Err()
	}
	return result, plan, err
}

func (g *Generator) initializeManifest(ctx context.Context, cfg config.TaskConfig, source storage.Storage) error {
	doc, err := g.manifests.Load(cfg.ID, cfg.Destination)
	if err != nil || doc.Exists {
		return err
	}
	_, legacy, err := g.planOutputs(ctx, cfg, source, doc, nil, false)
	if err != nil {
		return err
	}
	return g.manifests.Update(ctx, cfg.ID, cfg.Destination, func(doc *manifest.Document) error {
		for _, entry := range legacy {
			if _, exists := doc.Entries[entry.RelativePath]; !exists {
				doc.Entries[entry.RelativePath] = entry
			}
		}
		return nil
	})
}

func (g *Generator) trackIncremental(ctx context.Context, cfg config.TaskConfig, source storage.Storage, target string) error {
	doc, err := g.manifests.Load(cfg.ID, cfg.Destination)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(cfg.Destination, target)
	if err != nil {
		return err
	}
	if _, exists := doc.Entries[filepath.ToSlash(rel)]; exists {
		return nil
	}
	parent, err := pathpolicy.OpenDirectory(filepath.Dir(target), false)
	if err != nil {
		return err
	}
	defer parent.Close()
	data, err := pathpolicy.ReadFileAt(parent, filepath.Base(target), 64<<10)
	if err != nil {
		return err
	}
	remote, owned := g.legacySource(ctx, cfg, source, data)
	if !owned {
		return nil
	}
	return g.recordOutput(ctx, cfg, target, remote, "strm", digestBytes(data), int64(len(data)))
}

func removeOutput(ctx context.Context, destination string, entry manifest.Entry) (removed bool, err error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	parent, err := pathpolicy.OpenDirectory(filepath.Dir(filepath.Join(destination, filepath.FromSlash(entry.RelativePath))), false)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer parent.Close()
	name := filepath.Base(entry.RelativePath)
	digest, size, err := pathpolicy.DigestFileAt(ctx, parent, name)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if digest != entry.SHA256 || size != entry.Size {
		return false, nil
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	captured, err := pathpolicy.CaptureFileAt(parent, name)
	if err != nil {
		return false, err
	}
	defer func() { err = errors.Join(err, captured.Close()) }()
	return captured.RemoveIfDigest(ctx, entry.SHA256, entry.Size)
}

func (g *Generator) executeOutputPlan(ctx context.Context, cfg config.TaskConfig, plan []manifest.Entry) (int, error) {
	removed := 0
	for _, entry := range plan {
		done, err := removeOutput(ctx, cfg.Destination, entry)
		if done {
			removed++
		}
		if err != nil {
			return removed, err
		}
		if done {
			// Persist completed removals even if cancellation arrives immediately
			// after unlink; a stale ledger is harmless but needlessly confusing.
			if err := g.manifests.Forget(context.WithoutCancel(ctx), cfg.ID, cfg.Destination, entry.RelativePath); err != nil {
				return removed, err
			}
		}
	}
	return removed, nil
}

func (g *Generator) clearOutputs(ctx context.Context, cfg config.TaskConfig, source storage.Storage, preview bool) (ClearResult, error) {
	doc, err := g.manifests.Load(cfg.ID, cfg.Destination)
	if err != nil {
		return ClearResult{}, err
	}
	result, plan, err := g.planOutputs(ctx, cfg, source, doc, nil, false)
	if err != nil || preview {
		return result, err
	}
	removed, err := g.executeOutputPlan(ctx, cfg, plan)
	result.Removed = removed
	result.Kept += result.Planned - removed
	return result, err
}
