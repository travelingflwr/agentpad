package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSplitImagesTakesPastedImagePathsOut(t *testing.T) {
	dir := t.TempDir()
	spaced := filepath.Join(dir, "my shots", "a.png")
	plain := filepath.Join(dir, "b.JPG")
	notes := filepath.Join(dir, "notes.md")
	for _, p := range []string{spaced, plain, notes} {
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte("x"), 0o644)
	}
	escaped := strings.ReplaceAll(spaced, " ", `\ `)

	images, rest := splitImages(escaped + " " + plain + " what's in these?\nand " + notes)
	if len(images) != 2 || images[0] != escaped || images[1] != plain {
		t.Fatalf("images = %q", images)
	}
	if rest != "what's in these?\nand "+notes {
		t.Fatalf("rest = %q", rest)
	}
}

func TestSplitImagesLeavesTextWithoutImagesAlone(t *testing.T) {
	in := "  look at /no/such/file.png\n\nplease  "
	images, rest := splitImages(in)
	if images != nil || rest != in {
		t.Fatalf("images = %q, rest = %q", images, rest)
	}
}

func TestSplitImagesSeparatesTextTypedRightAfterAPath(t *testing.T) {
	dir := t.TempDir()
	shot := filepath.Join(dir, "my shots", "c.png")
	os.MkdirAll(filepath.Dir(shot), 0o755)
	os.WriteFile(shot, []byte("x"), 0o644)
	escaped := strings.ReplaceAll(shot, " ", `\ `)

	images, rest := splitImages(escaped + "Is this the same?")
	if len(images) != 1 || images[0] != escaped || rest != "Is this the same?" {
		t.Fatalf("images = %q, rest = %q", images, rest)
	}
}
