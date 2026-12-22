package service

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/dmdhrumilmistry/setu/internal/nostr"
)

// HostKeyPath locates the key that proves to clients that they reached this
// computer (see nostr.HostKey).
func HostKeyPath(dir string) string { return filepath.Join(dir, "host.key") }

// LoadHostKey reads the service's host key, creating it the first time. All
// profiles share it, and it outlives key rotation: links carry its public
// half, and replacing it would break every link given out.
func LoadHostKey(dir string) (*nostr.HostKey, error) {
	path := HostKeyPath(dir)
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		if err := createHostKey(dir, path); err != nil {
			return nil, err
		}
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if err := checkPrivate(path); err != nil {
		return nil, err
	}
	k, err := nostr.ParseHostKey(strings.TrimSpace(string(b)))
	if err != nil {
		return nil, fmt.Errorf("%s: %w (delete it to get a new one, then hand out the links again)", path, err)
	}
	return k, nil
}

func createHostKey(dir, path string) error {
	if err := EnsureDir(dir); err != nil {
		return err
	}
	release, err := lockFile(path + ".lock")
	if err != nil {
		return err
	}
	defer release()
	if _, err := os.Stat(path); err == nil {
		return nil // another command was first
	}
	k, err := nostr.NewHostKey()
	if err != nil {
		return err
	}
	return writePrivate(path, []byte(k.Private()))
}
