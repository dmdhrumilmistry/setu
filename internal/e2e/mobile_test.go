package e2e

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dmdhrumilmistry/setu/internal/client"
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
