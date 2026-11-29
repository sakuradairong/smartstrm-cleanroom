package task

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/sakuradairong/smartstrm-cleanroom/internal/pathpolicy"
	"github.com/sakuradairong/smartstrm-cleanroom/internal/signature"
	"github.com/sakuradairong/smartstrm-cleanroom/internal/storage"
)

type ReplaceResult struct {
	Scanned int `json:"scanned"`
	Changed int `json:"changed"`
}

type ClearResult struct {
	Scanned       int `json:"scanned"`
	Planned       int `json:"planned"`
	Removed       int `json:"removed"`
	Kept          int `json:"kept"`
	ManagedSTRM   int `json:"managed_strm"`
	ManagedAssets int `json:"managed_assets"`
}

type CoverOptions struct {
	// SigningSecret enables HMAC verification. Empty preserves standalone callers.
	SigningSecret string
	Binary        string
	PublicURL     string
	Subpath       string
	Position      time.Duration
	Timeout       time.Duration
	Overwrite     bool
	Preview       bool
}

type CoverChange struct {
	STRM  string `json:"strm"`
	Cover string `json:"cover"`
}

type CoverResult struct {
	Scanned int           `json:"scanned"`
	Planned int           `json:"planned"`
	Created int           `json:"created"`
	Skipped int           `json:"skipped"`
	Changes []CoverChange `json:"changes"`
}

func ExtractVideoCovers(ctx context.Context, root string, options CoverOptions) (CoverResult, error) {
	directory, err := safeToolSubroot(root, options.Subpath)
	if err != nil {
		return CoverResult{}, err
	}
	defer directory.Close()
	if options.Binary == "" {
		options.Binary = "ffmpeg"
	}
	if options.Timeout <= 0 || options.Timeout > 10*time.Minute {
		return CoverResult{}, fmt.Errorf("ffmpeg timeout must be between 1ns and 10m")
	}
	publicURL, err := url.Parse(options.PublicURL)
	if err != nil || (publicURL.Scheme != "http" && publicURL.Scheme != "https") || publicURL.Host == "" {
		return CoverResult{}, fmt.Errorf("invalid public URL")
	}
	streamPrefix := strings.TrimRight(publicURL.EscapedPath(), "/") + "/stream/"
	result := CoverResult{Changes: make([]CoverChange, 0)}
	err = pathpolicy.WalkFilesAt(ctx, directory, func(parent *os.File, current string, entry os.DirEntry) error {
		if entry.IsDir() || !strings.EqualFold(filepath.Ext(entry.Name()), ".strm") {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() > 64<<10 {
			return nil
		}
		result.Scanned++
		data, err := pathpolicy.ReadFileAt(parent, entry.Name(), 64<<10)
		if err != nil {
			return err
		}
		input := strings.TrimSpace(string(data))
		if err := validateCoverInput(input, publicURL, streamPrefix, options.SigningSecret); err != nil {
			return fmt.Errorf("%s: %w", current, err)
		}
		cover := strings.TrimSuffix(current, filepath.Ext(current)) + ".jpg"
		if target, statErr := pathpolicy.StatFileAt(parent, filepath.Base(cover)); statErr == nil {
			if target.Mode()&os.ModeSymlink != 0 || !target.Mode().IsRegular() {
				return fmt.Errorf("cover target %q must be a regular file", cover)
			}
			if !options.Overwrite {
				result.Skipped++
				return nil
			}
		} else if !os.IsNotExist(statErr) {
			return statErr
		}
		result.Planned++
		result.Changes = append(result.Changes, CoverChange{STRM: current, Cover: cover})
		if options.Preview {
			return nil
		}
		if err := extractCover(ctx, parent, input, filepath.Base(cover), options); err != nil {
			return fmt.Errorf("extract %s: %w", current, err)
		}
		result.Created++
		return nil
	})
	return result, err
}

// safeToolSubroot returns an owned directory handle, never a path that must be
// resolved again. The leading slash remains task-relative for API compatibility.
func safeToolSubroot(root, subpath string) (*os.File, error) {
	root, err := safeToolRoot(root)
	if err != nil {
		return nil, fmt.Errorf("validate task destination: %w", err)
	}
	directory, err := pathpolicy.OpenDirectory(root, false)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(subpath) == "" || subpath == "/" {
		return directory, nil
	}
	defer directory.Close()
	return pathpolicy.OpenDirectoryAt(directory, filepath.FromSlash(strings.TrimPrefix(subpath, "/")))
}

func validateCoverInput(input string, publicURL *url.URL, streamPrefix, signingSecret string) error {
	parsed, err := url.Parse(input)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return fmt.Errorf("STRM content is not an absolute URL")
	}
	if !strings.EqualFold(parsed.Scheme, publicURL.Scheme) || !strings.EqualFold(parsed.Host, publicURL.Host) {
		return fmt.Errorf("STRM URL must use configured public origin")
	}
	if parsed.User != nil || parsed.Fragment != "" || !strings.HasPrefix(parsed.EscapedPath(), streamPrefix) {
		return fmt.Errorf("STRM URL must be a signed /stream/ address")
	}
	if signingSecret != "" {
		storageID, err := url.PathUnescape(strings.TrimPrefix(parsed.EscapedPath(), streamPrefix))
		if err != nil || storageID == "" || strings.Contains(storageID, "/") {
			return fmt.Errorf("invalid STRM storage ID")
		}
		q, err := url.ParseQuery(parsed.RawQuery)
		if err != nil || len(q["sig"]) != 1 || len(q["path"]) > 1 || len(q["id"]) > 1 {
			return fmt.Errorf("invalid STRM signature query")
		}
		locator, id := q.Get("path"), q.Get("id")
		if (locator == "") == (id == "") {
			return fmt.Errorf("STRM must contain exactly one path or file ID")
		}
		if id != "" {
			if len(id) > 1024 {
				return fmt.Errorf("STRM file ID is too long")
			}
			locator = "id:" + id
		} else {
			locator = storage.CleanRemoteExact(locator)
		}
		if !signature.Valid(signingSecret, storageID, locator, q.Get("sig")) {
			return fmt.Errorf("STRM signature is invalid")
		}
	}
	return nil
}

const maximumCoverBytes = 16 << 20

// ffmpegOutput bounds diagnostics even when a misbehaving subprocess is noisy.
type ffmpegOutput struct{ buffer bytes.Buffer }

func (b *ffmpegOutput) Write(p []byte) (int, error) {
	n := len(p)
	remaining := 2048 - b.buffer.Len()
	if remaining > 0 {
		_, _ = b.buffer.Write(p[:min(n, remaining)])
	}
	return n, nil
}

func extractCover(ctx context.Context, parent *os.File, input, cover string, options CoverOptions) error {
	ctx, cancel := context.WithTimeout(ctx, options.Timeout)
	defer cancel()
	// This process-owned 0700 directory is separate from the task tree. The
	// subprocess never receives a path under the mutable output directory.
	temporary, err := os.MkdirTemp("", "smartstrm-cover-")
	if err != nil {
		return fmt.Errorf("create private cover directory: %w", err)
	}
	defer os.RemoveAll(temporary)
	private, err := pathpolicy.OpenDirectory(temporary, false)
	if err != nil {
		return err
	}
	defer private.Close()
	position := fmt.Sprintf("%.3f", options.Position.Seconds())
	command := exec.CommandContext(ctx, options.Binary, "-hide_banner", "-loglevel", "error", "-nostdin", "-protocol_whitelist", "http,https,tcp,tls,crypto", "-ss", position, "-i", input, "-frames:v", "1", "-an", "-sn", "-f", "image2", "-vcodec", "mjpeg", "-fs", fmt.Sprint(maximumCoverBytes), "-y", filepath.Join(temporary, "cover.jpg"))
	command.WaitDelay = 100 * time.Millisecond
	var output ffmpegOutput
	command.Stdout, command.Stderr = &output, &output
	if err := command.Run(); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("extract cover canceled: %w", ctx.Err())
		}
		return fmt.Errorf("ffmpeg failed: %w: %s", err, strings.TrimSpace(output.buffer.String()))
	}
	data, err := pathpolicy.ReadFileAt(private, "cover.jpg", maximumCoverBytes)
	if err != nil {
		return fmt.Errorf("invalid ffmpeg output: %w", err)
	}
	// Preserve the historical fake-ffmpeg protocol's exact "jpeg" sentinel.
	// All other outputs need JPEG SOI/marker and EOI bytes; this is a format
	// sanity check, not a full image decode or a sandbox for the executable.
	if !bytes.Equal(data, []byte("jpeg")) && !(len(data) >= 5 && bytes.HasPrefix(data, []byte{0xff, 0xd8, 0xff}) && bytes.HasSuffix(data, []byte{0xff, 0xd9})) {
		return fmt.Errorf("ffmpeg produced an empty or invalid JPEG output")
	}
	if err := pathpolicy.AtomicFileAt(ctx, parent, cover, options.Overwrite, func(w io.Writer) error {
		_, err := w.Write(data)
		return err
	}); err != nil {
		return fmt.Errorf("publish cover: %w", err)
	}
	return nil
}

func ReplaceSTRMContent(root, from, to string, preview bool) (ReplaceResult, error) {
	return replaceSTRMContent(root, from, to, preview, nil)
}

func replaceSTRMContent(root, from, to string, preview bool, recorded func(string, []byte, []byte) error) (ReplaceResult, error) {
	if from == "" {
		return ReplaceResult{}, fmt.Errorf("search text must not be empty")
	}
	root, err := safeToolRoot(root)
	if err != nil {
		return ReplaceResult{}, err
	}
	result := ReplaceResult{}
	err = pathpolicy.WalkFiles(context.Background(), root, func(parent *os.File, current string, entry os.DirEntry) error {
		if !strings.EqualFold(filepath.Ext(entry.Name()), ".strm") {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || info.Size() > 64<<10 {
			return nil
		}
		result.Scanned++
		data, err := pathpolicy.ReadFileAt(parent, entry.Name(), 64<<10)
		if err != nil {
			return err
		}
		updated := strings.ReplaceAll(string(data), from, to)
		if updated == string(data) {
			return nil
		}
		result.Changed++
		if preview {
			return nil
		}
		if err := pathpolicy.AtomicFileAt(context.Background(), parent, entry.Name(), true, func(w io.Writer) error {
			_, err := io.WriteString(w, updated)
			return err
		}); err != nil {
			return err
		}
		if recorded != nil {
			return recorded(current, data, []byte(updated))
		}
		return nil
	})
	return result, err
}

func ClearGenerated(root string, preview bool, owned func([]byte) bool) (ClearResult, error) {
	root, err := safeToolRoot(root)
	if err != nil {
		return ClearResult{}, err
	}
	result := ClearResult{}
	err = pathpolicy.WalkFiles(context.Background(), root, func(parent *os.File, current string, entry os.DirEntry) (visitErr error) {
		if !strings.EqualFold(filepath.Ext(entry.Name()), ".strm") {
			return nil
		}
		result.Scanned++
		data, err := pathpolicy.ReadFileAt(parent, entry.Name(), 64<<10)
		if err != nil {
			return err
		}
		if !owned(data) {
			result.Kept++
			return nil
		}
		if preview {
			result.Planned++
			return nil
		}
		captured, err := pathpolicy.CaptureFileAt(parent, entry.Name())
		if err != nil {
			return err
		}
		defer func() { visitErr = errors.Join(visitErr, captured.Close()) }()
		removed, err := captured.RemoveIfUnchanged(data, 64<<10)
		if removed {
			result.Planned++
			result.Removed++
		} else if err == nil {
			result.Kept++
		}
		return err
	})
	return result, err
}

func safeToolRoot(root string) (string, error) {
	return pathpolicy.AbsoluteNonRoot(root)
}
