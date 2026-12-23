package history

import (
	"os/exec"
	"testing"
	"time"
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

func TestHistoryInSharedDirectory(t *testing.T) {
	s := Open(sharedDir(t))
	for range 2 {
		if err := s.Append(Event{Kind: Connect}); err != nil {
			t.Fatalf("setu refuses the file it wrote: %v", err)
		}
	}
	if evs, err := s.Read(time.Time{}); err != nil || len(evs) != 2 {
		t.Fatalf("read %d events (%v), want 2", len(evs), err)
	}
}
