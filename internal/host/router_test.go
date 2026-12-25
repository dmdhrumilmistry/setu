package host

import (
	"testing"
	"testing/synctest"
	"time"
)

// Text typed for the shared command must never answer an approval prompt.
func TestPromptNeedsAWholeLine(t *testing.T) {
	old := promptGrace
	promptGrace = 50 * time.Millisecond
	defer func() { promptGrace = old }()

	for _, tc := range []struct {
		name, typed string
		want        byte // 0: still waiting
	}{
		{"one key", "y", 0},
		{"a word with y in it", "yank\r", 0},
		{"a command", "y git status\r", 0},
		{"an escape sequence", "\x1b[Ay\r", 0},
		{"yes", "y\r", 'y'},
		{"YES in full", " Yes \n", 'y'},
		{"corrected", "x\x7fy\r", 'y'},
		{"always", "a\r", 'a'},
		{"no", "n\r", 'n'},
		{"just Enter", "\r", 'n'},
		{"Ctrl-C", "y\x03", 'n'},
		{"a command, then yes", "make\ry\r", 'y'},
	} {
		// A fake clock: on a stalled CI machine the prompt could otherwise
		// time out before the test gets to type.
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := &stdinRouter{}
				type result struct {
					c  byte
					ok bool
				}
				got := make(chan result, 1)
				go func() {
					c, ok := r.ask(400 * time.Millisecond)
					got <- result{c, ok}
				}()
				time.Sleep(150 * time.Millisecond)
				for i := range tc.typed {
					r.input([]byte{tc.typed[i]})
				}
				if res := <-got; res.c != tc.want || res.ok != (tc.want != 0) {
					t.Fatalf("typed %q: answer %q, %v; want %q", tc.typed, res.c, res.ok, tc.want)
				}
			})
		})
	}
}

// What was already being typed when the prompt appeared goes to the command.
func TestPromptGrace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var toCommand []byte
		r := &stdinRouter{forward: func(b []byte) { toCommand = append(toCommand, b...) }}
		done := make(chan bool, 1)
		go func() {
			_, ok := r.ask(300 * time.Millisecond)
			done <- ok
		}()
		time.Sleep(50 * time.Millisecond)
		r.input([]byte("y\r"))
		if <-done {
			t.Fatal("input typed before the prompt could be read answered it")
		}
		if string(toCommand) != "y\r" {
			t.Fatalf("the command got %q", toCommand)
		}
	})
}

// A command that cannot be stopped must not keep its clients connected.
func TestWaitExitIsBounded(t *testing.T) {
	s := testSession(t)
	start := time.Now()
	s.waitExit(make(chan int))
	if d := time.Since(start); d > exitGrace+2*time.Second {
		t.Fatalf("waited %s", d)
	}
}
