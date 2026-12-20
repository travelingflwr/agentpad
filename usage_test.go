package main

import "testing"

func TestWindowOf(t *testing.T) {
	for model, want := range map[string]int{
		"claude-opus-5-5": 1_000_000, "claude-haiku-5-5": 1_000_000, "claude-fable-5-2": 1_000_000,
		"claude-sonnet-4-5-20250929": 200_000, "claude-haiku-4-5": 200_000,
		"claude-sonnet-4-5[1m]": 1_000_000, "claude-3-7-sonnet-20250219": 200_000, "": 200_000,
	} {
		if got := windowOf(model); got != want {
			t.Errorf("windowOf(%q) = %d, want %d", model, got, want)
		}
	}
}
