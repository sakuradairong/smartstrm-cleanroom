package fnos

import (
	"testing"

	"github.com/sakuradairong/smartstrm-cleanroom/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMappingAndLibraryBoundaries(t *testing.T) {
	options := testOptions()
	options.PathMappings = append(options.PathMappings, config.FNOSPathMapping{From: "/source/tv", To: "/shows"})
	directories, err := scanDirectories(options, "/source", []string{"/source/tv/season", "/source/film"})
	require.NoError(t, err)
	assert.Equal(t, []string{"/nas", "/nas/film", "/shows/season"}, directories)
	libraries := []Library{{ID: "root", Directories: []string{"/nas"}}, {ID: "film", Directories: []string{"/nas/film"}}, {ID: "tv", Directories: []string{"/shows"}}}
	plan, err := planScans(directories, options, libraries)
	require.NoError(t, err)
	assert.Equal(t, []scan{{library: "film", directories: []string{"/nas/film"}}, {library: "root", directories: []string{"/nas"}}, {library: "tv", directories: []string{"/shows/season"}}}, plan)
	_, err = scanDirectories(options, "/source", []string{"/source-sibling"})
	require.Error(t, err)
	_, err = scanDirectories(options, "/other", nil)
	require.ErrorContains(t, err, "mapping")
	_, err = planScans([]string{"/nas-sibling"}, options, libraries)
	require.Error(t, err)
	libraries = append(libraries, Library{ID: "ambiguous", Directories: []string{"/nas"}})
	_, err = planScans([]string{"/nas"}, options, libraries)
	require.ErrorContains(t, err, "ambiguous")
	options.LibraryID = "root"
	plan, err = planScans([]string{"/nas"}, options, libraries)
	require.NoError(t, err)
	assert.Len(t, plan, 1)
	_, err = planScans([]string{"/shows"}, options, libraries)
	require.Error(t, err)
}
func TestExplicitScanScopes(t *testing.T) {
	no := false
	options := config.FNOSRefreshConfig{Enabled: true, ScanTaskRoot: &no, ScanChangedDirs: &no, Directories: []string{"/root/specific"}}
	directories, err := scanDirectories(options, "/root", []string{"/root/changed"})
	require.NoError(t, err)
	assert.Equal(t, []string{"/root/specific"}, directories)
	_, err = scanDirectories(options, "/root", make([]string, maximumDirectories+1))
	require.NoError(t, err, "unused changed directories do not limit root/explicit-only scans")
	yes := true
	options.ScanChangedDirs = &yes
	directories, err = scanDirectories(options, "/root", []string{"/root", "/root/child"})
	require.NoError(t, err)
	assert.Equal(t, []string{"/root/child", "/root/specific"}, directories, "child scanning must respect the independent root switch")
	options.Directories = []string{"/escape"}
	_, err = scanDirectories(options, "/root", nil)
	require.Error(t, err)
	_, err = scanDirectories(testOptions(), "/source", make([]string, maximumDirectories+1))
	require.ErrorContains(t, err, "limit")
}
