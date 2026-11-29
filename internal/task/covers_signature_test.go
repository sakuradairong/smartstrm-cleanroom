package task

import (
	"context"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sakuradairong/smartstrm-cleanroom/internal/config"
	"github.com/stretchr/testify/require"
)

func TestExtractVideoCoversOptionalSignature(t *testing.T) {
	g := NewGenerator("http://media.example/base", "secret")
	pathURL := g.streamURL("local", "/movie%2F%23.mkv")
	idURL := g.fileIDStreamURL("local", "opaque%2Fid")
	for _, tc := range []struct {
		name, input, secret string
		valid               bool
	}{
		{"legacy", "http://media.example/base/stream/local?sig=x", "", true},
		{"path", pathURL, "secret", true},
		{"file-id", idURL, "secret", true},
		{"tampered-path", strings.Replace(pathURL, "movie", "other", 1), "secret", false},
		{"tampered-id", strings.Replace(idURL, "opaque", "other", 1), "secret", false},
		{"wrong-key", pathURL, "other-key", false},
		{"missing-signature", "http://media.example/base/stream/local?path=%2Fmovie", "secret", false},
		{"forged-signature", "http://media.example/base/stream/local?path=%2Fmovie&sig=x", "secret", false},
		{"duplicate-path", pathURL + "&path=%2Fother", "secret", false},
		{"both-locators", pathURL + "&id=other", "secret", false},
		{"duplicate-signature", pathURL + "&sig=x", "secret", false},
		{"double-decoding", strings.ReplaceAll(pathURL, "%25", "%"), "secret", false},
		{"wrong-origin", strings.Replace(pathURL, "media.example", "outside.example", 1), "secret", false},
		{"bad-storage", strings.Replace(pathURL, "/local?", "/local%2Fextra?", 1), "secret", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(root, "movie.strm"), []byte(tc.input), 0644))
			result, err := ExtractVideoCovers(context.Background(), root, CoverOptions{PublicURL: "http://media.example/base", SigningSecret: tc.secret, Timeout: time.Second, Preview: true})
			if tc.valid {
				require.NoError(t, err)
				require.Equal(t, 1, result.Planned)
			} else {
				require.Error(t, err)
				require.Zero(t, result.Planned)
			}
		})
	}
	// Match playback's single URL decode and path normalization semantics.
	base, err := url.Parse(g.publicURL)
	require.NoError(t, err)
	require.NoError(t, validateCoverInput(strings.Replace(g.streamURL("local", "/movie"), "path=%2Fmovie", "path=%2Ffolder%2F..%2Fmovie", 1), base, "/base/stream/", "secret"))
}

func TestManagerExtractCoversUsesGeneratorSigningKey(t *testing.T) {
	root := t.TempDir()
	g := NewGenerator("http://media.example", "server-key")
	m := NewManager([]config.TaskConfig{{ID: "covers", Destination: root}}, nil, g)
	options := CoverOptions{PublicURL: g.publicURL, Timeout: time.Second, Preview: true, SigningSecret: "caller-key"}
	require.NoError(t, os.WriteFile(filepath.Join(root, "movie.strm"), []byte(g.streamURL("local", "/movie")), 0644))
	result, err := m.ExtractCovers(context.Background(), "covers", options)
	require.NoError(t, err)
	require.Equal(t, 1, result.Planned)
	forged := NewGenerator(g.publicURL, "caller-key").streamURL("local", "/movie")
	require.NoError(t, os.WriteFile(filepath.Join(root, "movie.strm"), []byte(forged), 0644))
	_, err = m.ExtractCovers(context.Background(), "covers", options)
	require.ErrorContains(t, err, "signature is invalid")
}

func TestFFmpegDiagnosticsAreBounded(t *testing.T) {
	var output ffmpegOutput
	_, err := io.Copy(&output, strings.NewReader(strings.Repeat("x", 1<<20)))
	require.NoError(t, err)
	require.Equal(t, 2048, output.buffer.Len())
}
