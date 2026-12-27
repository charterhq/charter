package api

import (
	"net/http"

	"github.com/charterhq/charter/internal/releases"
)

// updateDoc is what the platform sees about newer releases and the way to install one.
type updateDoc struct {
	Version string `json:"version"`
	releases.State
	// How: "installer" – the installer of Charter made this installation, and running it again in Folder upgrades
	// it; "manual" – it was installed another way.
	How    string  `json:"how"`
	Folder *string `json:"folder"`
}

func (s *Server) updateDoc(st releases.State) updateDoc {
	d := updateDoc{Version: s.Version, State: st, How: "manual"}
	if d.Version == "" {
		d.Version = "dev"
	}
	if s.Folder != "" {
		d.How, d.Folder = "installer", &s.Folder
	}
	return d
}

// getUpdate: GET /v1/operator/update – the releases after this one, as the core knows them; it asks nobody.
func (s *Server) getUpdate(w http.ResponseWriter, _ *http.Request) {
	if s.Releases == nil {
		writeJSON(w, http.StatusOK, s.updateDoc(releases.State{Check: "off", Releases: []releases.Release{}}))
		return
	}
	writeJSON(w, http.StatusOK, s.updateDoc(s.Releases.State()))
}

// checkUpdate: POST /v1/operator/update/check – asks the list of releases now, unless it was asked a moment ago.
func (s *Server) checkUpdate(w http.ResponseWriter, r *http.Request) {
	if s.Releases == nil || s.Releases.State().Check != "on" {
		writeErrCode(w, http.StatusConflict, "check_off", "this core does not ask which releases are out")
		return
	}
	writeJSON(w, http.StatusOK, s.updateDoc(s.Releases.Ask(r.Context())))
}
