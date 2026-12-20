package main

import (
	"os"
	"os/exec"
	"path/filepath"
)

// version is set at release time with -ldflags "-X main.version=vX.Y.Z".
var version = "dev"

// selfPath is the stable path to this program: the link on PATH (Homebrew's
// /opt/homebrew/bin/agentpad, say) when it leads here, rather than the versioned
// file it points to, so a brew upgrade doesn't break hooks and configs that
// recorded it.
func selfPath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(exe)
	if err != nil {
		real = exe
	}
	if lp, err := exec.LookPath("agentpad"); err == nil {
		if a, _ := filepath.EvalSymlinks(lp); a != "" && a == real {
			if abs, err := filepath.Abs(lp); err == nil {
				return abs, nil
			}
		}
	}
	return real, nil
}

// findRex makes sure `rex` resolves when agentpad runs with a bare PATH, as
// a launchd service does (/usr/bin:/bin:/usr/sbin:/sbin): it adds the places
// the Rex installer and Homebrew put it, after whatever PATH already has.
func findRex() {
	if _, err := exec.LookPath("rex"); err == nil {
		return
	}
	home, _ := os.UserHomeDir()
	dirs := []string{
		filepath.Join(home, ".local", "bin"),
		"/opt/homebrew/bin",
		"/usr/local/bin",
		filepath.Join(home, "Library", "Application Support", "com.superlogical.rex", "RexServer", "Versions", "Current", "Rex Server.app", "Contents", "MacOS"),
	}
	path := os.Getenv("PATH")
	for _, d := range dirs {
		if fi, err := os.Stat(filepath.Join(d, "rex")); err == nil && !fi.IsDir() {
			os.Setenv("PATH", path+string(os.PathListSeparator)+d)
			return
		}
	}
}
