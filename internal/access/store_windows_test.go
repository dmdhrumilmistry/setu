package access

import (
	"os/exec"
	"testing"
)

// sharedDir is a directory whose files other users can read by default, as
// SETU_SERVICE_DIR can be.
func sharedDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if out, err := exec.Command("icacls", dir, "/grant", "*S-1-1-0:(OI)(CI)R").CombinedOutput(); err != nil {
		t.Fatalf("icacls: %v\n%s", err, out)
	}
	return dir
}

func TestStoreInSharedDirectory(t *testing.T) {
	path := Path(sharedDir(t))
	if err := writePrivate(path, []byte(`{"version":1}`)); err != nil {
		t.Fatal(err)
	}
	if err := checkPrivate(path); err != nil {
		t.Fatalf("setu refuses the file it wrote: %v", err)
	}
}
