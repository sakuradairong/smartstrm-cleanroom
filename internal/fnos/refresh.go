package fnos

import (
	"context"
	"errors"
	"path"
	"sort"
	"strings"

	"github.com/sakuradairong/smartstrm-cleanroom/internal/config"
)

type scan struct {
	library     string
	directories []string
}

// Refresh builds and validates the entire scan plan before sending mutations.
// root and changed are in the selected task coordinate system, not upstream paths.
func (c *Client) Refresh(ctx context.Context, options config.FNOSRefreshConfig, root string, changed []string) (result Result) {
	result.Status = "failed"
	fail := func(err error) Result { result.Error = err.Error(); return result }
	if c == nil {
		return fail(errors.New("fnos service is disabled"))
	}
	if !options.Enabled {
		result.Status = "disabled"
		return result
	}
	if err := options.Validate(); err != nil {
		return fail(err)
	}
	directories, err := scanDirectories(options, root, changed)
	if err != nil {
		return fail(err)
	}
	if len(directories) == 0 {
		result.Status = "skipped"
		return result
	}
	ctx, done, err := c.begin(ctx)
	if err != nil {
		return fail(err)
	}
	defer done()
	op := &operation{}
	libraries, err := c.libraries(ctx, op)
	if err != nil {
		return fail(err)
	}
	plan, err := planScans(directories, options, libraries)
	if err != nil {
		return fail(err)
	}
	for _, scan := range plan {
		if _, err := c.authenticated(ctx, op, "POST", "/v/api/v1/mdb/scan/"+scan.library, map[string]any{"dir_list": scan.directories}); err != nil {
			return fail(err)
		}
		result.Libraries++
		result.Directories += len(scan.directories)
	}
	if options.RemoveMissing {
		// Do not invent a destructive private API. A verified wire contract is
		// required before adding cleanup (see the explicit external validation gate).
		return fail(errors.New("fnos scans accepted; missing-film cleanup requires a verified API contract"))
	}
	result.Status = "success"
	return result
}

func containsPath(root, value string) bool {
	return value == root || strings.HasPrefix(value, strings.TrimRight(root, "/")+"/")
}
func scanDirectories(options config.FNOSRefreshConfig, root string, changed []string) ([]string, error) {
	if !config.FNOSPathValid(root) {
		return nil, errors.New("fnos task root must be a clean absolute path")
	}
	if config.FNOSScanEnabled(options.ScanChangedDirs) && len(changed) > maximumDirectories {
		return nil, errors.New("fnos scan directory limit exceeded")
	}
	set := map[string]bool{}
	if config.FNOSScanEnabled(options.ScanTaskRoot) {
		set[root] = true
	}
	additions := append([]string(nil), options.Directories...)
	if config.FNOSScanEnabled(options.ScanChangedDirs) {
		for _, directory := range changed {
			// The root has its own switch. A full traversal also visits it, but that
			// must not turn scan_task_root=false back on through the child-dir list.
			if directory != root {
				additions = append(additions, directory)
			}
		}
	}
	for _, directory := range additions {
		if !config.FNOSPathValid(directory) || !containsPath(root, directory) {
			return nil, errors.New("fnos scan directory is outside the task root or invalid")
		}
		set[directory] = true
	}
	directories := make([]string, 0, len(set))
	for directory := range set {
		mapped := directory
		if len(options.PathMappings) > 0 {
			longest := -1
			for _, mapping := range options.PathMappings {
				if containsPath(mapping.From, directory) && len(mapping.From) > longest {
					longest = len(mapping.From)
					mapped = path.Join(mapping.To, strings.TrimPrefix(strings.TrimPrefix(directory, mapping.From), "/"))
				}
			}
			if longest < 0 {
				return nil, errors.New("fnos scan directory has no path mapping")
			}
		}
		if !config.FNOSPathValid(mapped) {
			return nil, errors.New("fnos mapped directory exceeds the path limit or is invalid")
		}
		directories = append(directories, mapped)
	}
	if len(directories) > maximumDirectories {
		return nil, errors.New("fnos scan directory limit exceeded")
	}
	sort.Strings(directories)
	return directories, nil
}
func planScans(directories []string, options config.FNOSRefreshConfig, libraries []Library) ([]scan, error) {
	grouped := map[string]map[string]bool{}
	for _, directory := range directories {
		best := -1
		matches := map[string]bool{}
		for _, library := range libraries {
			if options.LibraryID != "" && library.ID != options.LibraryID {
				continue
			}
			for _, root := range library.Directories {
				if !containsPath(root, directory) {
					continue
				}
				if len(root) > best {
					best = len(root)
					clear(matches)
				}
				if len(root) == best {
					matches[library.ID] = true
				}
			}
		}
		if len(matches) == 0 {
			return nil, errors.New("fnos no library contains a requested directory")
		}
		if len(matches) > 1 {
			return nil, errors.New("fnos ambiguous library match; specify library_id")
		}
		for id := range matches {
			if grouped[id] == nil {
				grouped[id] = map[string]bool{}
			}
			grouped[id][directory] = true
		}
	}
	plan := make([]scan, 0, len(grouped))
	for id, dirs := range grouped {
		item := scan{library: id}
		for directory := range dirs {
			item.directories = append(item.directories, directory)
		}
		sort.Strings(item.directories)
		plan = append(plan, item)
	}
	sort.Slice(plan, func(i, j int) bool { return plan[i].library < plan[j].library })
	return plan, nil
}
