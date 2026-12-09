package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path/filepath"

	"noteroot/internal/userprefs"
)

// userPrefsFile holds every user's interface choices in the data
// directory (#277).
const userPrefsFile = "user-prefs.json"

func (s *Server) userPrefs() *userprefs.Store {
	return userprefs.New(filepath.Join(s.cfg.DataDir, userPrefsFile), s.log)
}

func requestUser(r *http.Request) string {
	user, _ := r.Context().Value(keyUser).(string)
	return user
}

// getUserSidebar handles GET on the user sidebar route: the sidebar
// sections the signed-in user hid. Session routes only; no API token
// reaches it.
//
// Response (200):
//
//	{"hidden": ["tags", "daily-notes"]}
func (s *Server) getUserSidebar(w http.ResponseWriter, r *http.Request) {
	hidden, err := s.userPrefs().HiddenSections(requestUser(r))
	if err != nil {
		s.log.ErrorContext(r.Context(), "sidebar sections read failed", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not read the sidebar preference"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"hidden": hidden})
}

// putUserSidebar handles PUT on the user sidebar route: replace the hidden
// list. The trash section can never be hidden (400). Ids the web does not
// know are kept, so a section added later is not lost by an older browser,
// and ignored when drawing.
//
// Request body:
//
//	{"hidden": ["tags"]}
func (s *Server) putUserSidebar(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Hidden *[]string `json:"hidden"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<10)).Decode(&req); err != nil || req.Hidden == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "body must be {\"hidden\": [section ids]}"})
		return
	}
	stored, err := s.userPrefs().SetHiddenSections(requestUser(r), *req.Hidden)
	switch {
	case errors.Is(err, userprefs.ErrTrashPinned):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	case errors.Is(err, userprefs.ErrBadSection):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "a sidebar section id is invalid or there are too many"})
		return
	case err != nil:
		s.log.ErrorContext(r.Context(), "sidebar sections save failed", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not save the sidebar preference"})
		return
	}
	s.log.InfoContext(r.Context(), "sidebar sections updated", "hidden", len(stored))
	writeJSON(w, http.StatusOK, map[string]any{"hidden": stored})
}
