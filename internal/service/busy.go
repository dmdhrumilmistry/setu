package service

import (
	"errors"
	"io/fs"
	"os"
	"runtime"
	"syscall"
	"time"
)

// retryBusy runs fn again for a moment while Windows refuses access to a file
// that another setu process is just replacing, deleting or reading. Elsewhere
// a refusal is final, so fn runs once.
func retryBusy(fn func() error) error {
	const sharingViolation = syscall.Errno(32)
	for end := time.Now().Add(2 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		err := fn()
		if runtime.GOOS != "windows" || time.Now().After(end) ||
			!errors.Is(err, fs.ErrPermission) && !errors.Is(err, sharingViolation) {
			return err
		}
	}
}

// readState reads a state file that another process may be replacing.
func readState(path string) (b []byte, err error) {
	err = retryBusy(func() error {
		b, err = os.ReadFile(path)
		return err
	})
	return b, err
}
