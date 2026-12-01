package e2e

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dmdhrumilmistry/setu/internal/client"
	"github.com/dmdhrumilmistry/setu/internal/desktop"
	"github.com/dmdhrumilmistry/setu/internal/desktop/desktoptest"
	"github.com/dmdhrumilmistry/setu/internal/host"
	"github.com/dmdhrumilmistry/setu/internal/nostr/relaytest"
	"github.com/dmdhrumilmistry/setu/internal/proto"
	"github.com/dmdhrumilmistry/setu/internal/secure"
)

// hardwareKey stands in for a key the client cannot read (the iOS app's
// Secure Enclave key): it is used only through client.Options.Signer.
type hardwareKey struct {
	key   *secure.DeviceKey
	signs atomic.Int32
}

func (h *hardwareKey) Public() []byte { return h.key.Public() }

func (h *hardwareKey) Sign(nonce []byte, fpA, fpB string) ([]byte, error) {
	h.signs.Add(1)
	return h.key.Sign(nonce, fpA, fpB)
}

// TestSignerRemembered: a device that proves its key through a Signer is
// remembered like one with a key file, and skips the password next time.
func TestSignerRemembered(t *testing.T) {
	t.Parallel()
	r := relaytest.New()
	defer r.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	ctl, _ := startHost(t, ctx, r.URL(), func(c *host.Config) { c.Password = "s3cret-pass" })
	k, _ := secure.NewDeviceKey()
	hw := &hardwareKey{key: k}

	asked := 0
	opt := client.Options{Timeout: 30 * time.Second, Logf: t.Logf, Signer: hw, Password: func() (string, error) {
		asked++
		return "s3cret-pass", nil
	}}
	c, err := client.Dial(ctx, ctl, opt)
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	c, err = client.Dial(ctx, ctl, opt)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if asked != 1 || c.Auth != proto.AuthDevice {
		t.Errorf("asked %d times, second join auth %q; want 1 and %q", asked, c.Auth, proto.AuthDevice)
	}
	if hw.signs.Load() < 2 {
		t.Errorf("signer used %d times", hw.signs.Load())
	}
}

// TestDialResumeKeptToken resumes the way the iOS app does after iOS
// terminated it in the background: from a kept token, with no screen left,
// so the host replays its whole buffer; then, with a position, only what
// was missed. The token stays bound to the device that got it.
func TestDialResumeKeptToken(t *testing.T) {
	t.Parallel()
	r := relaytest.New()
	defer r.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	ctl, _ := startHost(t, ctx, r.URL(), func(c *host.Config) { c.Password = "s3cret-pass" })
	k, _ := secure.NewDeviceKey()
	opt := client.Options{Timeout: 30 * time.Second, Logf: t.Logf, Signer: &hardwareKey{key: k},
		Password: func() (string, error) { return "s3cret-pass", nil }}

	c, err := client.Dial(ctx, ctl, opt)
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, c, "READY")
	if err := c.Write([]byte("one\r")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, c, "got:one")
	token := c.ResumeToken()
	if len(token) != secure.ResumeTokenSize {
		t.Fatalf("resume token of %d bytes", len(token))
	}
	c.Close() // the app is gone; only the kept token remains

	// Another device cannot use the token, even with the invite.
	other, _ := secure.NewDeviceKey()
	if _, err := client.DialResume(ctx, ctl, client.Options{Timeout: 30 * time.Second, Logf: t.Logf, DeviceKey: other}, token, nil); err == nil {
		t.Fatal("a resume token worked for another device")
	}

	c2, err := client.DialResume(ctx, ctl, opt, token, nil)
	if err != nil {
		t.Fatal(err)
	}
	if c2.Resumed {
		t.Error("a resume without a position claims to continue the old output")
	}
	var buf bytes.Buffer
	deadline := time.After(30 * time.Second)
	for !strings.Contains(buf.String(), "got:one") {
		select {
		case b := <-c2.Out:
			buf.Write(b)
		case <-deadline:
			t.Fatalf("no full replay; got %q", buf.String())
		}
	}
	if !strings.Contains(buf.String(), "READY") {
		t.Errorf("replay is missing the start of the output: %q", buf.String())
	}
	if _, err := client.DialResume(ctx, ctl, opt, token, nil); !errors.Is(err, client.ErrResumeRejected) {
		t.Errorf("a used token: %v, want ErrResumeRejected", err)
	}

	// Ping gets a pong, and SetHidden is accepted.
	if err := c2.SetHidden(true); err != nil {
		t.Fatal(err)
	}
	if err := c2.Ping(); err != nil {
		t.Fatal(err)
	}
	pong := time.After(15 * time.Second)
	for got := false; !got; {
		select {
		case m := <-c2.Ctl:
			got = m.T == proto.CtlPong
		case <-c2.Out:
		case <-pong:
			t.Fatal("no pong")
		}
	}

	pos := c2.Pos()
	token2 := c2.ResumeToken()
	c2.Close()
	c3, err := client.DialResume(ctx, ctl, opt, token2, &pos)
	if err != nil {
		t.Fatal(err)
	}
	defer c3.Close()
	if !c3.Resumed {
		t.Error("a resume with a position the host still has did not continue the output")
	}
	if err := c3.Write([]byte("two\r")); err != nil {
		t.Fatal(err)
	}
	buf.Reset()
	deadline = time.After(30 * time.Second)
	for !strings.Contains(buf.String(), "got:two") {
		select {
		case b := <-c3.Out:
			buf.Write(b)
		case <-deadline:
			t.Fatalf("timed out; got %q", buf.String())
		}
	}
	if strings.Contains(buf.String(), "got:one") {
		t.Errorf("resumed connection replayed output it already had: %q", buf.String())
	}
}

// deskFrame reads one screen update from a desktop Conn: the pixel area
// its tiles cover, acknowledged as the web client does.
func deskFrame(t *testing.T, c *client.Conn) int {
	t.Helper()
	area := 0
	deadline := time.After(20 * time.Second)
	for {
		select {
		case b := <-c.Screen:
			switch b[0] {
			case desktop.MsgTile:
				area += int(binary.LittleEndian.Uint16(b[6:])) * int(binary.LittleEndian.Uint16(b[8:]))
			case desktop.MsgFrameEnd:
				if err := c.SendControl(proto.Control{T: proto.CtlAck, Frame: binary.LittleEndian.Uint32(b[1:])}); err != nil {
					t.Fatal(err)
				}
				return area
			}
		case <-deadline:
			t.Fatal("no frame")
		}
	}
}

func deskControl(t *testing.T, c *client.Conn, typ string) proto.Control {
	t.Helper()
	deadline := time.After(20 * time.Second)
	for {
		select {
		case m := <-c.Ctl:
			if m.T == typ {
				return m
			}
		case <-deadline:
			t.Fatalf("no %q", typ)
		}
	}
}

// TestDesktopGoClient joins a remote desktop with the Go client the way the
// phone apps do (Options.Desktop): the screen arrives, input reaches the
// host, and the session resumes without logging in again, repainting the
// whole screen. Without Options.Desktop the join is still refused.
func TestDesktopGoClient(t *testing.T) {
	t.Parallel()
	r := relaytest.New()
	defer r.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	scr := desktoptest.New(desktop.Display{Name: "main", W: 320, H: 200, Primary: true})
	ctl, _ := startHost(t, ctx, r.URL(), func(c *host.Config) {
		c.Command = nil
		c.Desktop = &host.DesktopConfig{Screen: scr, FPS: 30, Display: -1}
		c.Password = "s3cret-pass"
	})
	k, _ := secure.NewDeviceKey()
	opt := client.Options{Timeout: 30 * time.Second, Logf: t.Logf, Signer: &hardwareKey{key: k}, Desktop: true,
		Password: func() (string, error) { return "s3cret-pass", nil }}

	c, err := client.Dial(ctx, ctl, opt)
	if err != nil {
		t.Fatal(err)
	}
	if c.Kind != proto.KindDesktop || c.HostOS == "" || !c.CanResume() {
		t.Fatalf("kind %q, os %q, resumable %v", c.Kind, c.HostOS, c.CanResume())
	}
	if s := deskControl(t, c, proto.CtlScreen); len(s.Displays) != 1 || s.Displays[0].W != 320 {
		t.Fatalf("screen %+v", s)
	}
	if got := deskFrame(t, c); got != 320*200 {
		t.Fatalf("first frame covers %d pixels, want %d", got, 320*200)
	}
	for _, m := range []proto.Control{
		{T: proto.CtlPointer, X: 30, Y: 40, Buttons: desktop.ButtonLeft},
		{T: proto.CtlPointer, X: 30, Y: 40},
		{T: proto.CtlKey, Key: "KeyA", Down: true},
		{T: proto.CtlKey, Key: "KeyA"},
	} {
		if err := c.SendControl(m); err != nil {
			t.Fatal(err)
		}
	}
	waitEvents(t, scr, []string{"move 30,40", "button 1 true", "move 30,40", "button 1 false", "key KeyA true", "key KeyA false"})

	// The phone drops off: it resumes from its token without the password,
	// and the host repaints everything.
	token := c.ResumeToken()
	c.Close()
	c2, err := client.DialResume(ctx, ctl, client.Options{Timeout: 30 * time.Second, Logf: t.Logf, Signer: &hardwareKey{key: k}, Desktop: true}, token, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	deskControl(t, c2, proto.CtlScreen)
	if got := deskFrame(t, c2); got != 320*200 {
		t.Fatalf("resumed: first frame covers %d pixels, want the whole screen", got)
	}

	plain := client.Options{Timeout: 30 * time.Second, Logf: t.Logf, Password: func() (string, error) { return "s3cret-pass", nil }}
	if _, err := client.Dial(ctx, ctl, plain); err == nil || !strings.Contains(err.Error(), "remote desktop") {
		t.Fatalf("a terminal client joined a desktop share (err %v)", err)
	}
}
