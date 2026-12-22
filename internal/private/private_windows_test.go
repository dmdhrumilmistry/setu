package private

import (
	"os"
	"path/filepath"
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
