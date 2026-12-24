package httpapi

import (
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/coxess/forgecloud/internal/server/apperr"
)

// installFiles are the only files served under /install/, with their types.
var installFiles = map[string]string{
	"agent.sh":                            "text/x-shellscript; charset=utf-8",
	"forgecloud-agent-linux-amd64":        "application/octet-stream",
	"forgecloud-agent-linux-amd64.sha256": "text/plain; charset=utf-8",
	"forgecloud-agent-linux-arm64":        "application/octet-stream",
	"forgecloud-agent-linux-arm64.sha256": "text/plain; charset=utf-8",
}

// installTimeout allows a slow server to download the agent.
const installTimeout = 10 * time.Minute

// install serves the agent installer and binaries. They are public, since the
// server enrolling has no identity yet, and hold no secret.
func (a *api) install(w http.ResponseWriter, r *http.Request) {
	stateFrom(r.Context()).route = "install"
	name := r.PathValue("file")
	contentType, known := installFiles[name]
	if !known || a.installDir == "" {
		a.writeProblem(w, r, apperr.NotFound, "Not found.", nil)
		return
	}
	file, err := os.Open(filepath.Join(a.installDir, name))
	if errors.Is(err, fs.ErrNotExist) {
		a.writeProblem(w, r, apperr.NotFound, "Not found.", nil)
		return
	}
	if err != nil {
		a.writeError(w, r, fmt.Errorf("open installer file: %w", err))
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		a.writeProblem(w, r, apperr.NotFound, "Not found.", nil)
		return
	}
	// The listener's write timeout suits API responses, not downloads. Test
	// writers have no deadline to extend.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(installTimeout))
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-cache")
	http.ServeContent(w, r, name, info.ModTime(), file)
}
