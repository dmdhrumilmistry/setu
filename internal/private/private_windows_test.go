package private

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func setDACL(t *testing.T, path, sddl string) {
	t.Helper()
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
}

func TestCheckAndRestrict(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Check(path); err != nil {
		t.Fatalf("a file in the user's own profile is refused: %v", err)
	}
	me, err := currentUser()
	if err != nil {
		t.Fatal(err)
	}
	// Everyone (WD) or Users (BU) may read, as on a shared folder.
	for _, who := range []string{"WD", "BU"} {
		setDACL(t, path, "D:P(A;;FA;;;"+me.String()+")(A;;FR;;;"+who+")")
		if err := Check(path); err == nil {
			t.Fatalf("a file %s can read is accepted", who)
		}
		if err := Restrict(path); err != nil {
			t.Fatal(err)
		}
		if err := Check(path); err != nil {
			t.Fatalf("after Restrict: %v", err)
		}
	}
	if _, err := os.ReadFile(path); err != nil {
		t.Fatalf("Restrict locked the owner out: %v", err)
	}
}

// The command in the error must work as printed, in both shells people use.
func TestCheckAdviceWorks(t *testing.T) {
	me, err := currentUser()
	if err != nil {
		t.Fatal(err)
	}
	for shell, ext := range map[string]string{"powershell": ".ps1", "cmd": ".cmd"} {
		t.Run(shell, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "config.json")
			if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
			setDACL(t, path, "D:P(A;;FA;;;"+me.String()+")(A;;FR;;;WD)(A;;FR;;;BU)")
			err := Check(path)
			if err == nil {
				t.Fatal("a file everyone can read is accepted")
			}
			_, advice, ok := strings.Cut(err.Error(), "run: ")
			if !ok {
				t.Fatalf("no advice in %q", err)
			}
			// From a script file, so that this test adds no quoting of its own.
			script := filepath.Join(dir, "fix"+ext)
			if err := os.WriteFile(script, []byte(advice+"\r\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			args := []string{"/c", script}
			if ext == ".ps1" {
				args = []string{"-NoProfile", "-ExecutionPolicy", "Bypass", "-File", script}
			}
			if out, err := exec.Command(shell, args...).CombinedOutput(); err != nil {
				t.Fatalf("%s: %v\n%s", advice, err, out)
			}
			if err := Check(path); err != nil {
				t.Errorf("still refused after %s: %v", advice, err)
			}
		})
	}
}
