package app

import (
	"errors"
	"net/http"

	"github.com/sakuradairong/smartstrm-cleanroom/internal/config"
	"github.com/sakuradairong/smartstrm-cleanroom/internal/fnos"
)

func (a *App) fnosAuthConfigured(w http.ResponseWriter) bool {
	w.Header().Set("Cache-Control", "no-store")
	if a.bootConfig.Admin.Username == "" {
		writeError(w, http.StatusForbidden, errors.New("configure administrator Basic Auth before using fnos controls"))
		return false
	}
	return true
}
func (a *App) testFNOS(w http.ResponseWriter, r *http.Request) {
	if !a.fnosAuthConfigured(w) {
		return
	}
	var body struct {
		Config *config.FNOSConfig `json:"config"`
	}
	if !decodeOptionalBody(w, r, &body) {
		return
	}
	cfg := a.config.FNOS
	if body.Config != nil {
		cfg = *body.Config
		config.PreserveFNOSSecrets(&cfg, a.config.FNOS)
	}
	cfg.Enabled = true // A connection test may precede enabling the service.
	client, err := fnos.New(cfg)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	defer client.Close()
	count, err := client.TestConnection(r.Context())
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "connected", "libraries": count})
}
func (a *App) refreshFNOS(w http.ResponseWriter, r *http.Request) {
	if !a.fnosAuthConfigured(w) {
		return
	}
	result, err := a.manager.RefreshFNOS(r.Context(), r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusConflict, err)
		return
	}
	status := http.StatusOK
	if result.Status == "failed" {
		status = http.StatusBadGateway
	}
	writeJSON(w, status, result)
}
