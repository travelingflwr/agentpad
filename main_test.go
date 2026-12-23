package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// No test may reach the Rex you're using. A test that floated a sheet there
// would start this test binary in it, which would run the tests again, and
// float more. So the binary only runs as a test, and the rex on PATH is one
// that always fails; a test that needs more puts its own first.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && !strings.HasPrefix(os.Args[1], "-test.") {
		fmt.Fprintln(os.Stderr, "this is a test binary, not agentpad")
		os.Exit(2)
	}
	os.Exit(func() int {
		dir, err := os.MkdirTemp("", "agentpad-test")
		if err != nil {
			panic(err)
		}
		defer os.RemoveAll(dir)
		if err := os.WriteFile(filepath.Join(dir, "rex"), []byte("#!/bin/sh\necho 'no rex in tests' >&2\nexit 1\n"), 0o700); err != nil {
			panic(err)
		}
		os.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
		for _, name := range []string{"REX_BLOCK", "REX_SESSION"} {
			os.Unsetenv(name)
		}
		return m.Run()
	}())
}
