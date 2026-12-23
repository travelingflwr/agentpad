package main

// Apps on this machine that answer requests, such as Gadwall for Linux. One
// says so by reading /v1/events?answers=1, and says with PUT /v1/looking
// whether you're looking at it. serve.json passes both on to the hook: a
// permission request then goes to the bridge even with no phone paired, and
// a question goes to the app when that's where you are.

import (
	"encoding/json"
	"net/http"
	"syscall"
)

func (s *server) saveInfo(change func(*serveInfo)) {
	s.infoMu.Lock()
	defer s.infoMu.Unlock()
	before := s.info
	change(&s.info)
	if s.info == before || s.info.PID == 0 {
		return
	}
	data, _ := json.Marshal(s.info)
	writeAtomic(serveInfoPath(), data)
}

func (s *server) appCame() { s.saveInfo(func(si *serveInfo) { si.Apps++ }) }

func (s *server) appLeft() {
	s.saveInfo(func(si *serveInfo) {
		si.Apps--
		if si.Apps == 0 {
			si.Looking = false
		}
	})
}

func (s *server) handleLooking(w http.ResponseWriter, r *http.Request, d device) {
	var in struct {
		Looking bool `json:"looking"`
	}
	if json.NewDecoder(r.Body).Decode(&in) != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
		return
	}
	s.saveInfo(func(si *serveInfo) { si.Looking = in.Looking && si.Apps > 0 })
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// appLooking reports whether you're looking at an app that can answer.
func appLooking() bool {
	si, ok := runningServeInfo()
	return ok && si.Looking && si.Apps > 0 && syscall.Kill(si.PID, 0) == nil
}
