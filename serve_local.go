package main

// The local token: how an app on this Mac, such as Nod for Mac, talks to the
// bridge without pairing. Each time the bridge starts it writes a fresh
// random token to local-token in the state dir, readable only by you, and
// takes it only over plain HTTP from this machine's loopback address, never
// from Tailscale. Anything that can read your files could already read
// everything the bridge serves, so this gives nothing new away.

import (
	"crypto/subtle"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const localDeviceID = "local"

func localDeviceName() string {
	if runtime.GOOS == "darwin" {
		return "This Mac"
	}
	return "Gadwall on this computer"
}

func localTokenPath() string { return filepath.Join(stateDir(), "local-token") }

// newLocalToken writes a fresh local token and returns its hash.
func newLocalToken() (string, error) {
	tok := randomToken(32)
	if err := os.MkdirAll(stateDir(), 0o700); err != nil {
		return "", err
	}
	if err := writeAtomic(localTokenPath(), []byte(tok+"\n")); err != nil {
		return "", err
	}
	return hashToken(tok), nil
}

// localCaller reports whether r carries the local token, over plain HTTP
// from loopback.
func localCaller(r *http.Request, tok, wantHash string) bool {
	if wantHash == "" || tok == "" || r.TLS != nil {
		return false
	}
	ip := net.ParseIP(clientAddr(r))
	if ip == nil || !ip.IsLoopback() {
		return false
	}
	got := hashToken(strings.TrimSpace(tok))
	return subtle.ConstantTimeCompare([]byte(got), []byte(wantHash)) == 1
}
