//go:build !windows

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

// secretsFDEnv names the file descriptor the re-executed process reads its
// secrets from.
const secretsFDEnv = "SETU_INTERNAL_SECRETS_FD"

// isolateSecrets takes secrets passed in the environment out of what other
// programs can see. Unsetting a variable is not enough: the system keeps
// showing the environment a process was started with (/proc/PID/environ, ps
// eww), and the shared shell is a child of this process, so whoever controls
// it could read the session password there. So a command that shares
// something replaces itself, under the same pid, with a copy started without
// them, which gets them back through a pipe.
func isolateSecrets(args []string) {
	if v := os.Getenv(secretsFDEnv); v != "" {
		os.Unsetenv(secretsFDEnv)
		if err := receiveSecrets(v); err != nil {
			fmt.Fprintln(os.Stderr, "setu: reading secrets:", err)
			os.Exit(1)
		}
		return
	}
	if len(args) < 2 || !slices.Contains([]string{"share", "desktop", "service", "svc"}, args[1]) {
		return
	}
	secrets, env := splitEnv(os.Environ())
	if len(secrets) == 0 {
		return
	}
	if err := reexecWithout(args, secrets, env); err != nil {
		// Serving would expose them, so stop and say how to go on.
		fmt.Fprintln(os.Stderr, "setu: could not hide the secrets in the environment from the shared command:", err)
		os.Exit(1)
	}
}

// splitEnv separates the secret variables from the rest.
func splitEnv(environ []string) (secrets map[string]string, rest []string) {
	secrets = map[string]string{}
	for _, kv := range environ {
		k, v, _ := strings.Cut(kv, "=")
		if slices.Contains(secretEnv, k) && v != "" {
			secrets[k] = v
			continue
		}
		rest = append(rest, kv)
	}
	return secrets, rest
}

func reexecWithout(args []string, secrets map[string]string, env []string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	b, err := json.Marshal(secrets)
	if err != nil {
		return err
	}
	// The pipe holds the secrets until the new image reads them, so they
	// must fit its buffer: 16 KiB is the smallest of the supported systems.
	if len(b) > 16<<10 {
		return fmt.Errorf("they are too large (%d bytes)", len(b))
	}
	var fds [2]int
	if err := syscall.Pipe(fds[:]); err != nil {
		return err
	}
	if _, err := syscall.Write(fds[1], b); err != nil {
		return err
	}
	if err := syscall.Close(fds[1]); err != nil {
		return err
	}
	return syscall.Exec(exe, args, append(env, secretsFDEnv+"="+strconv.Itoa(fds[0])))
}

// receiveSecrets puts the secrets back in this process's environment, where
// the code that uses them expects (and then unsets) them.
func receiveSecrets(fd string) error {
	n, err := strconv.Atoi(fd)
	if err != nil || n < 3 {
		return fmt.Errorf("bad descriptor %q", fd)
	}
	f := os.NewFile(uintptr(n), "secrets")
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 64<<10))
	if err != nil {
		return err
	}
	secrets := map[string]string{}
	if err := json.Unmarshal(b, &secrets); err != nil {
		return err
	}
	for k, v := range secrets {
		if slices.Contains(secretEnv, k) {
			if err := os.Setenv(k, v); err != nil {
				return err
			}
		}
	}
	return nil
}
