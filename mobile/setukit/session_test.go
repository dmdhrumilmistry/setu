package setukit

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dmdhrumilmistry/setu/internal/audit"
	"github.com/dmdhrumilmistry/setu/internal/desktop"
	"github.com/dmdhrumilmistry/setu/internal/desktop/desktoptest"
	"github.com/dmdhrumilmistry/setu/internal/host"
	"github.com/dmdhrumilmistry/setu/internal/link"
	"github.com/dmdhrumilmistry/setu/internal/nostr/relaytest"
	"github.com/dmdhrumilmistry/setu/internal/proto"
	"github.com/dmdhrumilmistry/setu/internal/secure"
)

// enclave is a Signer the way the iOS app's Secure Enclave key behaves:
// the private key never leaves it, and it signs SHA-256 of the message.
type enclave struct {
	key *ecdsa.PrivateKey
	der bool // sign in DER, the mistake the adapter must catch
}

func newEnclave(t *testing.T) *enclave {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return &enclave{key: k}
}

func (e *enclave) PublicKey() []byte {
	b, _ := e.key.PublicKey.Bytes()
	return b
}

func (e *enclave) SignTranscript(m []byte) ([]byte, error) {
	h := sha256.Sum256(m)
	if e.der {
		return ecdsa.SignASN1(rand.Reader, e.key, h[:])
	}
	r, s, err := ecdsa.Sign(rand.Reader, e.key, h[:])
	if err != nil {
		return nil, err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return sig, nil
}

// recorder is a Listener that keeps everything for the test to wait on.
type recorder struct {
	mu      sync.Mutex
	out     bytes.Buffer
	states  []int
	msgs    []string
	notices []string
	ready   []*Ready
	clears  int
	exit    *int
	token   []byte
	prompts []int
	answer  func(kind int) // answers prompts
	screen  [][]byte
	ctls    []string
	changed chan struct{}
	t       *testing.T
}

func newRecorder(t *testing.T) *recorder {
	return &recorder{changed: make(chan struct{}, 1), t: t}
}

func (r *recorder) note() {
	select {
	case r.changed <- struct{}{}:
	default:
	}
}

func (r *recorder) OnState(state int, msg string) {
	r.mu.Lock()
	r.states, r.msgs = append(r.states, state), append(r.msgs, msg)
	r.mu.Unlock()
	r.note()
}

func (r *recorder) OnReady(info *Ready) {
	r.mu.Lock()
	r.ready = append(r.ready, info)
	r.mu.Unlock()
	r.note()
}

func (r *recorder) OnClear() {
	r.mu.Lock()
	r.clears++
	r.out.Reset()
	r.mu.Unlock()
}

func (r *recorder) OnOutput(b []byte) {
	r.mu.Lock()
	r.out.Write(b)
	r.mu.Unlock()
	r.note()
}

func (r *recorder) OnPrompt(kind int, _ string) {
	r.mu.Lock()
	r.prompts = append(r.prompts, kind)
	answer := r.answer
	r.mu.Unlock()
	r.note()
	if answer != nil {
		go answer(kind)
	}
}

func (r *recorder) OnResumeToken(tok []byte) {
	r.mu.Lock()
	r.token = append([]byte(nil), tok...)
	r.mu.Unlock()
}

func (r *recorder) OnExit(code int) {
	r.mu.Lock()
	r.exit = &code
	r.mu.Unlock()
}

func (r *recorder) OnNotice(msg string) {
	r.mu.Lock()
	r.notices = append(r.notices, msg)
	r.mu.Unlock()
}

func (r *recorder) OnLog(msg string) { r.t.Logf("session: %s", msg) }

func (r *recorder) OnScreen(b []byte) {
	r.mu.Lock()
	r.screen = append(r.screen, append([]byte(nil), b...))
	r.mu.Unlock()
	r.note()
}

func (r *recorder) OnSound([]byte) {}

func (r *recorder) OnControl(m string) {
	r.mu.Lock()
	r.ctls = append(r.ctls, m)
	r.mu.Unlock()
	r.note()
}

// frames counts the frame ends received and the pixel area of the tiles
// since the n-th one.
func (r *recorder) framesSince(n int) (ends, area int) {
	seen := 0
	for _, b := range r.screen {
		switch b[0] {
		case desktop.MsgTile:
			if seen >= n {
				area += int(binary.LittleEndian.Uint16(b[6:])) * int(binary.LittleEndian.Uint16(b[8:]))
			}
		case desktop.MsgFrameEnd:
			seen++
		}
	}
	return seen, area
}

// until waits for cond (called with the lock held).
func (r *recorder) until(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.After(40 * time.Second)
	for {
		r.mu.Lock()
		ok := cond()
		r.mu.Unlock()
		if ok {
			return
		}
		select {
		case <-r.changed:
		case <-time.After(100 * time.Millisecond):
		case <-deadline:
			r.mu.Lock()
			defer r.mu.Unlock()
			t.Fatalf("timed out waiting for %s; states %v %q, output %q, notices %q", what, r.states, r.msgs, r.out.String(), r.notices)
		}
	}
}

func (r *recorder) last() int {
	if len(r.states) == 0 {
		return 0
	}
	return r.states[len(r.states)-1]
}

func (r *recorder) output() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.out.String()
}

func echoCommand() []string {
	if runtime.GOOS == "windows" {
		return []string{"powershell.exe", "-NoLogo", "-NoProfile", "-Command",
			`Write-Output READY; while ($true) { $l = [Console]::ReadLine(); if ($null -eq $l) { break }; if ($l -eq 'quit') { exit 3 }; Write-Output ('got:' + $l) }`}
	}
	return []string{"sh", "-c", `echo READY; while read l; do [ "$l" = quit ] && exit 3; echo "got:$l"; done`}
}

// startHost runs a real host (PTY, WebRTC) on an in-memory relay and
// returns its control invite.
func startHost(t *testing.T, mod func(*host.Config)) string {
	t.Helper()
	r := relaytest.New()
	t.Cleanup(r.Close)
	cs, _ := secure.NewSecret()
	vs, _ := secure.NewSecret()
	cfg := host.Config{
		Command:       echoCommand(),
		ControlSecret: &cs,
		ViewSecret:    &vs,
		Relays:        []string{r.URL()},
		ICE:           []proto.ICEServer{}, // local candidates only
		MaxClients:    3,
		Log:           &testLog{t: t},
	}
	if mod != nil {
		mod(&cfg)
	}
	s, err := host.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		_, _ = s.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-stopped:
		case <-time.After(5 * time.Second):
		}
	})
	time.Sleep(300 * time.Millisecond) // let the host subscribe
	return link.Build(link.DefaultWebURL, link.Invite{Secret: cs.String(), Relays: []string{r.URL()}})
}

type testLog struct {
	t    *testing.T
	mu   sync.Mutex
	done bool
}

func (w *testLog) Write(b []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.done {
		w.t.Cleanup(func() { w.mu.Lock(); w.done = true; w.mu.Unlock() })
		w.t.Logf("host: %s", bytes.TrimSpace(b))
	}
	return len(b), nil
}

func config() *Config {
	return &Config{App: "setu-test", AppVersion: "0", OS: "iOS", OSVersion: "26.0", Model: "iPhone", Verbose: true}
}

func newSession(t *testing.T, invite string, cfg *Config, sig Signer, r *recorder) *Session {
	t.Helper()
	s, err := NewSession(invite, cfg, sig, r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		s.Close()
		<-s.done
	})
	s.Start()
	return s
}

func TestParseInvite(t *testing.T) {
	sec, _ := secure.NewSecret()
	full := link.Build("https://example.org/setu/", link.Invite{Secret: sec.String(), Relays: []string{"wss://relay.example"}, Pairing: "7K2M-QX9D-4HRT"})
	inv, err := ParseInvite("  " + full + "\n")
	if err != nil {
		t.Fatal(err)
	}
	if !inv.HasPairing || strings.Contains(inv.Link, "p=") || !strings.Contains(inv.Link, sec.String()) {
		t.Errorf("pairing code kept or secret lost: %+v", inv)
	}
	if inv.Relays != "wss://relay.example" || len(inv.ShareID) != 64 {
		t.Errorf("relays %q, id %q", inv.Relays, inv.ShareID)
	}
	again, err := ParseInvite(inv.Link)
	if err != nil || again.ShareID != inv.ShareID || again.HasPairing {
		t.Errorf("canonical link does not parse back: %+v %v", again, err)
	}
	if strings.Contains(inv.ShareID, sec.String()) {
		t.Error("the id reveals the secret")
	}
	for _, bad := range []string{
		"",
		"hello",
		"https://example.org/#o=abc",
		link.Build("", link.Invite{Secret: sec.String(), Relays: []string{"ws://plain.example"}}),
		link.Build("", link.Invite{Secret: sec.String(), Relays: []string{"ws://127.0.0.1.example"}}),
		link.Build("", link.Invite{Secret: sec.String(), Relays: []string{"https://relay.example"}}),
		"#k=tooshort",
	} {
		if _, err := ParseInvite(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestSignerChecksSignatures(t *testing.T) {
	e := newEnclave(t)
	k, err := newSigner(e)
	if err != nil {
		t.Fatal(err)
	}
	nonce := []byte("0123456789abcdef")
	sig, err := k.Sign(nonce, "aa", "bb")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := secure.VerifyDevice(k.Public(), sig, nonce, "bb", "aa"); err != nil {
		t.Errorf("signature does not verify as the host checks it: %v", err)
	}
	e.der = true
	if _, err := k.Sign(nonce, "aa", "bb"); err == nil {
		t.Error("a DER signature was passed on")
	}
	e.der = false
	other := newEnclave(t)
	k.s = other // signs with a key other than the public one
	if _, err := k.Sign(nonce, "aa", "bb"); err == nil {
		t.Error("a signature from another key was passed on")
	}
	if _, err := newSigner(&enclave{key: e.key, der: false}); err != nil {
		t.Error(err)
	}
	fp, err := DeviceFingerprint(e.PublicKey())
	if err != nil || fp != secure.DeviceFingerprint(e.PublicKey()) {
		t.Errorf("fingerprint %q %v", fp, err)
	}
	if _, err := DeviceFingerprint([]byte{4, 1, 2}); err == nil {
		t.Error("accepted a malformed public key")
	}
}

// TestSessionLifecycle walks through what the app does: join with a
// password, type, go to the background and suspend, come back and resume
// without the password or repeated output, be terminated by iOS and resume
// from the kept token, and see the command exit.
func TestSessionLifecycle(t *testing.T) {
	inv := startHost(t, func(c *host.Config) { c.Password = "s3cret-pass" })
	key := newEnclave(t)
	r := newRecorder(t)
	var s *Session
	r.answer = func(kind int) {
		if kind == PromptPassword {
			s.SubmitSecret("s3cret-pass")
		}
	}
	s = newSession(t, inv, config(), key, r)
	s.Resize(100, 30)
	r.until(t, "connected", func() bool { return r.last() == StateConnected && strings.Contains(r.out.String(), "READY") })
	if len(r.prompts) != 1 || r.prompts[0] != PromptPassword {
		t.Fatalf("prompts %v", r.prompts)
	}
	if rd := r.ready[0]; rd.ViewOnly || rd.Role != proto.RoleControl || !rd.Resumable || rd.Verification == "" || rd.Auth != proto.AuthPassword {
		t.Fatalf("ready %+v", rd)
	}
	if len(r.token) != secure.ResumeTokenSize {
		t.Fatalf("no resume token kept (%d bytes)", len(r.token))
	}
	if err := s.Write([]byte("one\r")); err != nil {
		t.Fatal(err)
	}
	r.until(t, "echo", func() bool { return strings.Contains(r.out.String(), "got:one") })

	// Background: the host is told, then the background time runs out.
	s.SetBackground(true)
	s.Suspend()
	r.until(t, "suspended", func() bool { return r.last() == StateSuspended })
	if err := s.Write([]byte("lost\r")); err == nil {
		t.Error("a write while suspended claimed to succeed")
	}
	s.SetBackground(false)
	s.Kick()
	r.until(t, "resumed", func() bool { return r.last() == StateConnected && len(r.ready) == 2 })
	if !r.ready[1].Resumed {
		t.Errorf("second connection: %+v", r.ready[1])
	}
	if len(r.prompts) != 1 {
		t.Errorf("asked for the password again: %v", r.prompts)
	}
	if strings.Count(r.output(), "READY") != 1 || strings.Count(r.output(), "got:one") != 1 {
		t.Errorf("output repeated after resuming: %q", r.output())
	}

	// A kick while connected only probes: no reconnect.
	s.Kick()
	time.Sleep(probeTimeout + time.Second)
	r.mu.Lock()
	n := len(r.ready)
	r.mu.Unlock()
	if n != 2 {
		t.Errorf("a kick on a live connection reconnected (%d connections)", n)
	}

	// iOS terminates the app: a new session from the kept token replays
	// the whole screen, without a password.
	r.mu.Lock()
	token := append([]byte(nil), r.token...)
	r.mu.Unlock()
	s.Close()
	<-s.done
	r2 := newRecorder(t)
	cfg := config()
	cfg.ResumeToken = token
	s2 := newSession(t, inv, cfg, key, r2)
	r2.until(t, "restored", func() bool {
		return r2.last() == StateConnected && strings.Contains(r2.out.String(), "got:one")
	})
	if r2.ready[0].Resumed || r2.clears == 0 || len(r2.prompts) != 0 {
		t.Errorf("restore: ready %+v, clears %d, prompts %v", r2.ready[0], r2.clears, r2.prompts)
	}
	if !strings.Contains(r2.output(), "READY") {
		t.Errorf("restore did not replay the whole buffer: %q", r2.output())
	}

	if err := s2.Write([]byte("quit\r")); err != nil {
		t.Fatal(err)
	}
	r2.until(t, "exit", func() bool { return r2.last() == StateEnded })
	if r2.exit == nil || *r2.exit != 3 {
		t.Errorf("exit code %v", r2.exit)
	}
	if r2.token != nil {
		t.Error("the resume token was not forgotten after the session ended")
	}
}

// TestSessionReconnectsAfterDrop: a dropped connection (here: the path dies
// and pings go unanswered) is resumed without the app doing anything.
func TestSessionReconnectsAfterDrop(t *testing.T) {
	inv := startHost(t, nil)
	r := newRecorder(t)
	s := newSession(t, inv, config(), newEnclave(t), r)
	r.until(t, "connected", func() bool { return r.last() == StateConnected })
	s.mu.Lock()
	c := s.conn
	s.mu.Unlock()
	c.Close() // the network went away under the session
	r.until(t, "reconnected", func() bool { return r.last() == StateConnected && len(r.ready) == 2 })
	if !r.ready[1].Resumed {
		t.Errorf("reconnect did not continue the output: %+v", r.ready[1])
	}
	if err := s.Write([]byte("after\r")); err != nil {
		t.Fatal(err)
	}
	r.until(t, "echo", func() bool { return strings.Contains(r.out.String(), "got:after") })
}

// TestSessionStaleToken: a kept token the host no longer knows (the share
// restarted) falls back to joining afresh; the remembered device needs no
// password.
func TestSessionStaleToken(t *testing.T) {
	inv := startHost(t, func(c *host.Config) { c.Password = "s3cret-pass" })
	key := newEnclave(t)
	r := newRecorder(t)
	var s *Session
	r.answer = func(int) { s.SubmitSecret("s3cret-pass") }
	s = newSession(t, inv, config(), key, r)
	r.until(t, "connected", func() bool { return r.last() == StateConnected })
	s.Close()
	<-s.done

	cfg := config()
	cfg.ResumeToken = bytes.Repeat([]byte{7}, secure.ResumeTokenSize)
	r2 := newRecorder(t)
	newSession(t, inv, cfg, key, r2)
	r2.until(t, "joined again", func() bool { return r2.last() == StateConnected })
	if len(r2.prompts) != 0 || r2.ready[0].Auth != proto.AuthDevice {
		t.Errorf("prompts %v, auth %q", r2.prompts, r2.ready[0].Auth)
	}
	if len(r2.notices) == 0 || !strings.Contains(r2.notices[0], "could not be resumed") {
		t.Errorf("notices %q", r2.notices)
	}
}

func TestSessionWrongPassword(t *testing.T) {
	inv := startHost(t, func(c *host.Config) { c.Password = "s3cret-pass" })
	r := newRecorder(t)
	var s *Session
	r.answer = func(int) { s.SubmitSecret("wrong") }
	s = newSession(t, inv, config(), newEnclave(t), r)
	r.until(t, "failed", func() bool { return r.last() == StateFailed })
	if !strings.Contains(r.msgs[len(r.msgs)-1], "authentication failed") {
		t.Errorf("message %q", r.msgs[len(r.msgs)-1])
	}
}

func TestSessionCancelPrompt(t *testing.T) {
	inv := startHost(t, func(c *host.Config) { c.Password = "s3cret-pass" })
	r := newRecorder(t)
	var s *Session
	r.answer = func(int) { s.CancelPrompt() }
	s = newSession(t, inv, config(), nil, r)
	r.until(t, "failed", func() bool { return r.last() == StateFailed })
}

// TestSessionPairingLink pairs from a link with a pairing code, and joins
// without it afterwards.
func TestSessionPairingLink(t *testing.T) {
	code, v, err := secure.NewPairingVerifier()
	if err != nil {
		t.Fatal(err)
	}
	store := &pairStore{known: map[string]string{}, pairing: v}
	inv := startHost(t, func(c *host.Config) {
		c.RequireDevice, c.Devices, c.Pairing, c.Profile = true, store, store, "phone"
	})
	withCode := link.Build(link.DefaultWebURL, mustParse(t, inv, code))
	key := newEnclave(t)
	r := newRecorder(t)
	newSession(t, withCode, config(), key, r)
	r.until(t, "paired", func() bool { return r.last() == StateConnected })
	if r.ready[0].Auth != proto.AuthPairing || len(r.prompts) != 0 {
		t.Fatalf("auth %q, prompts %v", r.ready[0].Auth, r.prompts)
	}
	r2 := newRecorder(t)
	newSession(t, inv, config(), key, r2)
	r2.until(t, "known device", func() bool { return r2.last() == StateConnected })
	if r2.ready[0].Auth != proto.AuthDevice {
		t.Errorf("second join auth %q", r2.ready[0].Auth)
	}
}

func mustParse(t *testing.T, inv, pairing string) link.Invite {
	i, err := link.Parse(inv)
	if err != nil {
		t.Fatal(err)
	}
	i.Pairing = pairing
	return i
}

// pairStore is a host.Devices and host.Pairer kept in memory.
type pairStore struct {
	mu      sync.Mutex
	known   map[string]string
	pairing *secure.PasswordVerifier
}

func (p *pairStore) Known(fp, binding string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	b, ok := p.known[fp]
	return ok && b == binding
}

func (p *pairStore) KnownAny(fp string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, ok := p.known[fp]
	return ok
}

func (p *pairStore) Remember(fp, binding string, _ audit.Client) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.known[fp] = binding
	return nil
}

func (p *pairStore) Pairing() *secure.PasswordVerifier {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.pairing
}

func (p *pairStore) Pair(v *secure.PasswordVerifier, fp, binding string, _ audit.Client) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pairing != v {
		return errors.New("used")
	}
	p.pairing = nil
	p.known[fp] = binding
	return nil
}

// TestSessionDesktop: a remote desktop share through the mobile core, the
// way the apps' viewer (web/js/desktop.mjs) drives it: the screen arrives,
// JSON input reaches the host, only desktop messages may be sent, and
// RefreshScreen repaints everything even when the last frame went
// unacknowledged (the view was hidden).
func TestSessionDesktop(t *testing.T) {
	scr := desktoptest.New(desktop.Display{Name: "main", W: 320, H: 200, Primary: true})
	inv := startHost(t, func(c *host.Config) {
		c.Command = nil
		c.Desktop = &host.DesktopConfig{Screen: scr, FPS: 30, Display: -1}
	})
	r := newRecorder(t)
	s := newSession(t, inv, config(), newEnclave(t), r)
	r.until(t, "connected", func() bool { return r.last() == StateConnected && len(r.ready) == 1 })
	if rd := r.ready[0]; !rd.Desktop || rd.HostOS == "" || !rd.Resumable {
		t.Fatalf("ready %+v", rd)
	}
	r.until(t, "screen info", func() bool { return len(r.ctls) > 0 && strings.Contains(r.ctls[0], `"t":"screen"`) })
	r.until(t, "first frame", func() bool { n, _ := r.framesSince(0); return n >= 1 })
	if _, area := r.framesSince(0); area < 320*200 {
		t.Fatalf("first frame covers %d pixels", area)
	}

	// Input as the viewer sends it.
	for _, m := range []string{`{"t":"pointer","x":30,"y":40,"buttons":1}`, `{"t":"pointer","x":30,"y":40}`, `{"t":"key","key":"KeyA","down":true}`, `{"t":"key","key":"KeyA"}`} {
		if err := s.SendControl(m); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.Now().Add(10 * time.Second)
	for len(scr.Events()) < 6 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if got := strings.Join(scr.Events(), "|"); got != "move 30,40|button 1 true|move 30,40|button 1 false|key KeyA true|key KeyA false" {
		t.Fatalf("host events %q", got)
	}
	for _, m := range []string{`{"t":"auth","proof":"AAAA"}`, `{"t":"resize","cols":1,"rows":1}`, `not json`} {
		if err := s.SendControl(m); err == nil {
			t.Errorf("sent a non-desktop control %s", m)
		}
	}

	// Nothing acknowledged the first frame (the view was hidden): a refresh
	// must still bring the whole screen again.
	r.mu.Lock()
	before, _ := r.framesSince(0)
	r.mu.Unlock()
	s.RefreshScreen()
	r.until(t, "repaint", func() bool { n, area := r.framesSince(before); return n > before && area >= 320*200 })
}
