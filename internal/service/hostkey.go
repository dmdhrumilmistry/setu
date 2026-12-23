package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/dmdhrumilmistry/setu/internal/control"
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
	b, err := readState(path)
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

// ErrNoHostProof means the running service does not say which host key it
// uses: it is a setu from before host keys, or cannot read its key.
var ErrNoHostProof = errors.New("the running service does not prove its identity to clients")

// HostPublic is the public host key to put into links: the one the running
// service answers with. Clients ignore a host that does not prove the key
// their link names, so a link must not promise a key the service (still the
// previous version until it restarts into an update, for example) does not
// use. When no service runs, it is the key the next one will use.
func HostPublic(dir string) (string, error) {
	for end := time.Now().Add(3 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		if _, running := RunningPID(LockPath(dir)); !running {
			k, err := LoadHostKey(dir)
			if err != nil {
				return "", err
			}
			return k.Public(), nil
		}
		resp, err := control.Call(context.Background(), dir, control.Request{Op: control.OpStatus})
		switch {
		case err == nil && resp.HostKey == "":
			return "", ErrNoHostProof
		case err == nil:
			return resp.HostKey, nil
		case !errors.Is(err, control.ErrNotRunning) || time.Now().After(end): // it may only just have started
			return "", fmt.Errorf("asking the running service for its host key: %w", err)
		}
	}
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
