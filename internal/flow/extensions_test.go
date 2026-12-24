package flow

import (
	"slices"
	"testing"
)

func TestParseExtensionDirs(t *testing.T) {
	listing := "ms-python.python-2024.1.0-linux-x64\nrust-lang.rust-analyzer-0.3.1\nfoo.bar-baz-1.0.0\n" +
		"extensions.json\n.obsolete\n../evil.x-1.0.0\nEvil.Upper-1.0.0\nhave.already-1.2.3\nms-python.python-2023.9.9\n$(id).x-1.0.0\n"
	got := parseExtensionDirs(listing, []string{"have.already"})
	want := []string{"foo.bar-baz", "ms-python.python", "rust-lang.rust-analyzer"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}
