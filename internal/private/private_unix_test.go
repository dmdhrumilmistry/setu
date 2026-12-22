//go:build !windows

package private

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCheckAndRestrict(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []os.FileMode{0o640, 0o604, 0o620} {
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		if Check(path) == nil {
			t.Fatalf("mode %v accepted", mode)
		}
		if err := Restrict(path); err != nil {
			t.Fatal(err)
		}
		if err := Check(path); err != nil {
			t.Fatal(err)
		}
	}
}
