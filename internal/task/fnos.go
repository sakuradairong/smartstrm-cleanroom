package task

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"

	"github.com/sakuradairong/smartstrm-cleanroom/internal/config"
	"github.com/sakuradairong/smartstrm-cleanroom/internal/fnos"
	"github.com/sakuradairong/smartstrm-cleanroom/internal/history"
	"github.com/sakuradairong/smartstrm-cleanroom/internal/storage"
)

// SetFNOS is called only while building an unpublished runtime generation.
func (m *Manager) SetFNOS(client *fnos.Client, defaults config.FNOSRefreshConfig) {
	m.fnos = client
	m.fnosDefaults = defaults.Clone()
}
func (m *Manager) fnosOptions(task config.TaskConfig) config.FNOSRefreshConfig {
	options := m.fnosDefaults
	for _, plugins := range [][]config.PluginConfig{m.generator.plugins, task.Plugins} {
		for _, plugin := range plugins {
			if plugin.Type == "fnos_refresh" && plugin.FNOS != nil {
				options = *plugin.FNOS
			}
		}
	}
	return options.Clone()
}
func (m *Manager) refreshFNOS(ctx context.Context, task config.TaskConfig, options config.FNOSRefreshConfig, directories []string) fnos.Result {
	root := storage.CleanRemote(task.Source)
	if options.PathSource == "destination" {
		mapped := make([]string, 0, len(directories))
		for _, directory := range directories {
			mapped = append(mapped, filepath.ToSlash(localDestinationDirectory(task.Destination, root, directory)))
		}
		directories = mapped
		root = filepath.ToSlash(filepath.Clean(task.Destination))
	}
	result := m.fnos.Refresh(ctx, options, root, directories)
	eventType := "fnos_refreshed"
	if result.Status == "failed" {
		eventType = "fnos_refresh_warning"
		slog.Warn("fnos refresh failed; generation is preserved", "task", task.ID, "error", result.Error)
	} else {
		slog.Info("fnos refresh", "task", task.ID, "status", result.Status, "directories", result.Directories)
	}
	m.record(history.Event{TaskID: task.ID, Type: eventType, FNOSRefresh: &result})
	return result
}

// RefreshFNOS performs only the media hook. It shares the task operation guard
// with generation and tools, so it cannot race a configuration handover.
func (m *Manager) RefreshFNOS(ctx context.Context, id string) (fnos.Result, error) {
	rt, ok := m.tasks[id]
	if !ok {
		return fnos.Result{}, errors.New("unknown task")
	}
	if m.fnos == nil {
		return fnos.Result{}, errors.New("fnos service is disabled")
	}
	if !rt.operation.TryLock() {
		return fnos.Result{}, errors.New("task is busy")
	}
	defer rt.operation.Unlock()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if m.ctx != nil {
		stop := context.AfterFunc(m.ctx, cancel)
		defer stop()
	}
	options := m.fnosOptions(rt.config)
	options.Enabled = true // Explicit manual refresh does not require automatic refresh.
	result := m.refreshFNOS(ctx, rt.config, options, []string{storage.CleanRemote(rt.config.Source)})
	rt.mu.Lock()
	rt.status.Result.FNOSRefresh = &result
	rt.mu.Unlock()
	return result, nil
}
