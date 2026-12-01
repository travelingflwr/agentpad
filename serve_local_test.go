package main

import (
	"crypto/tls"
	"net/http/httptest"
	"os"
	"testing"
)

func TestLocalTokenOnlyFromLoopbackPlainHTTP(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	hash, err := newLocalToken()
	if err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(localTokenPath())
	tok := string(data[:len(data)-1])
	if fi, _ := os.Stat(localTokenPath()); fi.Mode().Perm() != 0o600 {
		t.Fatalf("local-token is %v, want 0600", fi.Mode().Perm())
	}

	req := func(addr string, secure bool) bool {
		r := httptest.NewRequest("GET", "/v1/state", nil)
		r.RemoteAddr = addr
		if secure {
			r.TLS = &tls.ConnectionState{}
		}
		return localCaller(r, tok, hash)
	}
	if !req("127.0.0.1:5000", false) || !req("[::1]:5000", false) {
		t.Fatal("loopback over plain HTTP should be let in")
	}
	if req("100.74.72.55:5000", false) {
		t.Fatal("a Tailscale address got in with the local token")
	}
	if req("127.0.0.1:5000", true) {
		t.Fatal("the HTTPS (Tailscale) listener took the local token")
	}
	r := httptest.NewRequest("GET", "/v1/state", nil)
	r.RemoteAddr = "127.0.0.1:5000"
	if localCaller(r, "wrong", hash) || localCaller(r, tok, "") {
		t.Fatal("a wrong token, or no local token, got in")
	}
}
