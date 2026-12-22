//go:build !windows

package private

import (
	"fmt"
	"os"
)

// Check refuses a file that group or others can access.
func Check(path string) error {
	st, err := os.Stat(path)
	if err != nil {
		return err
	}
	return CheckInfo(path, st)
}

// CheckInfo is Check for a file already open.
func CheckInfo(path string, st os.FileInfo) error {
	if st.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%s is accessible by other users (mode %v); run: chmod 600 %q", path, st.Mode().Perm(), path)
	}
	return nil
}

// Restrict makes a file accessible to its owner only.
func Restrict(path string) error { return os.Chmod(path, 0o600) }
