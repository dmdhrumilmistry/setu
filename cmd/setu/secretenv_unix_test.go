//go:build !windows

package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// TestMain also plays the setu process of TestIsolateSecrets: the test
// binary runs itself, so the real re-exec is tested.
func TestMain(m *testing.M) {
	if os.Getenv("SETU_TEST_ISOLATE") == "" {
		os.Exit(m.Run())
	}
	isolateSecrets(os.Args)
	fmt.Printf("password=%s turn=%s pid=%d args=%s\n", os.Getenv("SETU_PASSWORD"), os.Getenv("SETU_TURN_PASSWORD"), os.Getpid(), strings.Join(os.Args[1:], ","))
	if b, err := os.ReadFile("/proc/self/environ"); err == nil {
		fmt.Printf("visible=%v\n", bytes.Contains(b, []byte("hunter2")) || bytes.Contains(b, []byte("t-u-r-n")))
	}
	fmt.Printf("marker=%q\n", os.Getenv(secretsFDEnv))
	os.Exit(0)
}

// Whoever controls the shared shell can read the environment the setu
// process was started with, so the password must not be in it.
func TestIsolateSecrets(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "share", "--", "sh")
	cmd.Env = append(os.Environ(), "SETU_TEST_ISOLATE=1", "SETU_PASSWORD=hunter2", "SETU_TURN_PASSWORD=t-u-r-n")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	got := string(out)
	// setu itself still has them, under the pid it was started with.
	if want := fmt.Sprintf("password=hunter2 turn=t-u-r-n pid=%d args=share,--,sh\n", cmd.Process.Pid); !strings.Contains(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if strings.Contains(got, "visible=true") {
		t.Error("the secrets are still in the process's visible environment")
	}
	if !strings.Contains(got, `marker=""`) {
		t.Error("the descriptor marker would be passed on to the shared command")
	}
}

func TestReceiveSecretsRefusesBadDescriptor(t *testing.T) {
	for _, fd := range []string{"", "x", "-1", "0", "2"} {
		if receiveSecrets(fd) == nil {
			t.Errorf("descriptor %q accepted", fd)
		}
	}
}
