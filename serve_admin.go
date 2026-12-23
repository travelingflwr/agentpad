package main

// The Mac app's API: settings, paired devices, pairing and the bridge's
// status. Only an app on this Mac, with the local token (serve_local.go),
// can use it. A phone can't change who may type, or anything else here.

import (
	"encoding/json"
	"net/http"
	"os"
	"time"

	"rsc.io/qr"
)

// local wraps a handler so only the local token reaches it.
func (s *server) local(h authed) http.HandlerFunc {
	return s.auth(func(w http.ResponseWriter, r *http.Request, d device) {
		if d.ID != localDeviceID {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "only an app on the Mac can do this"})
			return
		}
		h(w, r, d)
	})
}

// GET /v1/settings
func (s *server) handleSettings(w http.ResponseWriter, r *http.Request, d device) {
	writeJSON(w, http.StatusOK, map[string]any{"settings": currentSettings(), "path": settingsPath()})
}

// PUT /v1/settings {"key": "value", ...}
func (s *server) handleSaveSettings(w http.ResponseWriter, r *http.Request, d device) {
	var change map[string]string
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&change) != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
		return
	}
	if err := saveSettings(change); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	logRemote(map[string]any{"event": "settings", "device": d.Name, "keys": len(change)})
	writeJSON(w, http.StatusOK, map[string]any{"settings": currentSettings()})
}

type apiDevice struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Created  time.Time `json:"created"`
	LastSeen time.Time `json:"last_seen,omitempty"`
	CanType  bool      `json:"can_type"`
	Push     bool      `json:"push"`
}

func deviceList() []apiDevice {
	out := []apiDevice{}
	for _, d := range loadDevices() {
		out = append(out, apiDevice{ID: d.ID, Name: d.Name, Created: d.Created, LastSeen: d.LastSeen, CanType: d.CanType, Push: d.APNsToken != ""})
	}
	return out
}

// GET /v1/devices
func (s *server) handleDevices(w http.ResponseWriter, r *http.Request, d device) {
	writeJSON(w, http.StatusOK, map[string]any{"devices": deviceList()})
}

// POST /v1/devices/{id}/trust {"can_type": BOOL}
func (s *server) handleTrust(w http.ResponseWriter, r *http.Request, d device) {
	id := r.PathValue("id")
	var in struct {
		CanType bool `json:"can_type"`
	}
	if safeName(id) != id || json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&in) != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
		return
	}
	name, ok := trustDevice(id, in.CanType)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such device"})
		return
	}
	ev := "untrust"
	if in.CanType {
		ev = "trust"
	}
	logRemote(map[string]any{"event": ev, "device_id": id, "device": name, "addr": "this Mac"})
	writeJSON(w, http.StatusOK, map[string]any{"devices": deviceList()})
}

// DELETE /v1/devices/{id}: unpair it; its token stops working now.
func (s *server) handleRevoke(w http.ResponseWriter, r *http.Request, d device) {
	id := r.PathValue("id")
	if safeName(id) != id || id == "" || !revokeDevice(id) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such device"})
		return
	}
	logRemote(map[string]any{"event": "revoke", "device_id": id, "addr": "this Mac"})
	writeJSON(w, http.StatusOK, map[string]any{"devices": deviceList()})
}

// qrRows is a code as text, a row to a string and 1 for black, so an app can
// draw it without a library of its own.
func qrRows(c *qr.Code) []string {
	rows := make([]string, c.Size)
	for y := range rows {
		row := make([]byte, c.Size)
		for x := range row {
			row[x] = '0'
			if c.Black(x, y) {
				row[x] = '1'
			}
		}
		rows[y] = string(row)
	}
	return rows
}

// POST /v1/pairing: a single-use pairing link, for the app to show as a QR
// code.
func (s *server) handlePairing(w http.ResponseWriter, r *http.Request, d device) {
	link, expires, err := pairingLink(s.port, r.URL.Query().Get("local") == "1")
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	out := map[string]any{"link": link, "expires": expires}
	if c, err := qr.Encode(link, qr.M); err == nil {
		out["qr"] = qrRows(c)
	}
	writeJSON(w, http.StatusOK, out)
}

// GET /v1/status: the bridge, as Settings shows it.
func (s *server) handleStatus(w http.ResponseWriter, r *http.Request, d device) {
	si, _ := runningServeInfo()
	engine, engineErr := engineBinary()
	st := map[string]any{
		"version": version, "pid": os.Getpid(), "port": s.port, "started": si.Started,
		"https": si.TLSHost, "push": s.pusher != nil,
		"engine": engine, "claude": claudeBinary(),
		"devices": len(loadDevices()), "owned_running": s.owned.count(),
	}
	if engineErr != nil {
		st["engine_error"] = engineErr.Error()
	}
	writeJSON(w, http.StatusOK, st)
}

func (o *ownedSet) count() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.running()
}
