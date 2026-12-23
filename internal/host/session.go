// Package host shares a local PTY with remote peers over WebRTC.
package host

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/dmdhrumilmistry/setu/internal/access"
	"github.com/dmdhrumilmistry/setu/internal/audit"
	"github.com/dmdhrumilmistry/setu/internal/history"
	"github.com/dmdhrumilmistry/setu/internal/nostr"
	"github.com/dmdhrumilmistry/setu/internal/proto"
	"github.com/dmdhrumilmistry/setu/internal/secure"
	"github.com/dmdhrumilmistry/setu/internal/tty"
)

// Invite is handed to Config.OnInvite so the CLI can print links / QR codes.
type Invite struct {
	Role string // proto.RoleControl or proto.RoleView
	Link string
	Code string // manual mode: the raw offer code
}

// Key is a named, personal invite key.
type Key struct {
	Name   string
	Role   string // proto.RoleControl or proto.RoleView
	Secret secure.Secret
}

// Config controls a sharing session.
type Config struct {
	Command []string
	// Desktop, if set, shares this computer's screen, mouse, keyboard and
	// clipboard instead of running Command.
	Desktop *DesktopConfig
	Dir     string // working directory for Command; empty = current
	Profile string // service profile name, for logs and audit records

	// Signaling.
	Manual        bool           // copy/paste signaling instead of nostr
	ControlSecret *secure.Secret // nostr mode: full-control invite
	ViewSecret    *secure.Secret // nostr mode: optional read-only invite
	// Keys are personal invites: each names the one person who holds it,
	// so logs and audit records can say who connected and typed.
	Keys   []Key
	Relays []string
	// HostKey, whose public half is in the invites, proves to clients that
	// they reached this host and not another holder of the link.
	HostKey *nostr.HostKey
	ICE     []proto.ICEServer

	// Access control.
	Password string // empty = no password
	// PasswordVerifier is an alternative to Password: a key derived ahead
	// of time, so the plaintext never has to be stored.
	PasswordVerifier *secure.PasswordVerifier
	// PasswordEveryJoin asks for the password on every new join. By
	// default a device that proved the password once (with a verified
	// device key) is remembered and may join again without it; see
	// Devices. Reconnecting with a resume token never asks either way.
	PasswordEveryJoin bool
	// Devices remembers which devices proved the password (or a pairing
	// code). nil keeps them in memory for the life of this share.
	Devices Devices
	// RequireDevice admits only devices that Devices already knows: a new
	// device must prove the active pairing code from Pairing, after which
	// it is known. It excludes Password and PasswordVerifier.
	RequireDevice bool
	Pairing       Pairer
	MaxClients    int           // concurrent authenticated clients
	Once          bool          // disable invites after the first successful join
	Approve       bool          // ask on the host terminal before admitting a client
	Expire        time.Duration // disable invites after this long (0 = never)
	// TrustedDevices are device key fingerprints approved without asking
	// (secure.DeviceFingerprint form). Answering "a" at the prompt adds a
	// device to this set, in memory, for the rest of the session.
	TrustedDevices []string
	// NoPrompt means nobody can answer approval prompts (headless or in
	// the background): with Approve, trusted devices are admitted and every
	// other client is denied.
	NoPrompt bool
	// Ask overrides how approval answers are read (tests); by default the
	// host terminal is asked.
	Ask func(timeout time.Duration) (byte, bool)

	// Local terminal.
	Mirror bool // attach the host terminal to the shared PTY

	OnInvite   func(Invite)
	ReadAnswer func(ctx context.Context) (string, error) // manual mode
	Log        io.Writer
	Verbose    bool

	// IdleTimeout disconnects control clients after this long without input
	// (0 = never). Watching is not input, so view-only clients stay.
	IdleTimeout time.Duration

	// RecordFile, or a new file in RecordDir, receives an asciicast
	// recording of the terminal's output (terminal shares only).
	RecordFile string
	RecordDir  string

	// UploadDir is where control clients' uploads are saved; empty turns
	// uploads off.
	UploadDir string

	// Audit, if not nil, receives session, client and command records.
	Audit *audit.Logger

	// Notify, if not nil, tells the person at the host when a client
	// connects, a device pairs, or logins keep failing (see internal/notify).
	Notify func(title, body string)

	// Events, if not nil, receives connection history for the local
	// dashboard (see internal/history). It is called synchronously, so
	// it must not block.
	Events func(history.Event)

	// Access, if not nil, decides from the block and allow lists whether a
	// client may join or stay (see internal/access). It is asked at login,
	// on resume and every few seconds for connected clients, so it must be
	// fast; a client it refuses is disconnected and cannot resume.
	Access func(access.Subject) (allowed bool, reason string)
}

const (
	maxPendingHandshakes = 3
	maxAuthFailures      = 5
	lockoutDuration      = 10 * time.Minute
	// exitGrace is how long a stopped command gets to exit before its
	// clients are disconnected regardless.
	exitGrace        = 3 * time.Second
	maxTotalFailures = 20
	replayBytes      = 256 << 10
	handshakeTimeout = 2 * time.Minute
)

// Session is a running share.
type Session struct {
	cfg Config

	pty ptyProcess

	mu          sync.Mutex
	peers       map[int]*peer
	nextID      int
	ring        []byte // the newest replayBytes of output: a view of ringBuf
	ringBuf     []byte // backing store for ring (see appendRing)
	outTotal    int64  // output bytes produced so far; ring ends here
	tickets     map[string]*ticket
	cols, rows  int
	accepting   bool
	onceUsed    bool // --once: a client got in, the invite is spent
	failures    int
	totalFails  int
	lockedUntil time.Time
	stopSignal  context.CancelFunc
	paused      bool               // new joins refused for now (Pause)
	endRun      context.CancelFunc // ends Run (Terminate)

	inputMu sync.Mutex

	pwKey  []byte
	pwSalt []byte
	pwIter int
	host   string

	id         string
	started    time.Time
	rec        *recorder // terminal recording, or nil
	recording  string
	desk       *desktopShare // nil for a terminal share
	audit      *audit.Session
	localInput *audit.Input

	router    *stdinRouter
	approval  sync.Mutex
	trusted   map[string]bool // device fingerprints approved automatically (guarded by approval)
	devices   Devices         // devices that may skip the password; nil = ask every join
	rawMode   bool
	mirroring bool
	logMu     sync.Mutex
}

// New validates cfg and prepares a session.
func New(cfg Config) (*Session, error) {
	if cfg.Desktop != nil && (cfg.RecordFile != "" || cfg.RecordDir != "") {
		return nil, errors.New("recording is for terminal shares, not the desktop")
	}
	if len(cfg.Command) == 0 && cfg.Desktop == nil {
		return nil, errors.New("no command to run")
	}
	if !cfg.Manual && cfg.ControlSecret == nil && len(cfg.Keys) == 0 {
		return nil, errors.New("nostr mode needs a control secret or a personal key")
	}
	for _, k := range cfg.Keys {
		if k.Name == "" || (k.Role != proto.RoleControl && k.Role != proto.RoleView) {
			return nil, fmt.Errorf("personal key %q: needs a name and a role", k.Name)
		}
	}
	if cfg.MaxClients <= 0 {
		cfg.MaxClients = 1
	}
	if cfg.Manual {
		cfg.MaxClients = 1
		cfg.Approve = false // pasting the answer code on the host is the approval
	}
	if cfg.Log == nil {
		cfg.Log = os.Stderr
	}
	s := &Session{cfg: cfg, peers: map[int]*peer{}, tickets: map[string]*ticket{}, accepting: true, router: &stdinRouter{}, id: secure.RandomID(8), trusted: map[string]bool{}}
	for _, fp := range cfg.TrustedDevices {
		n, err := secure.NormalizeDeviceFingerprint(fp)
		if err != nil {
			return nil, err
		}
		s.trusted[n] = true
	}
	if cfg.NoPrompt && cfg.Approve && len(s.trusted) == 0 {
		return nil, errors.New("approval without a prompt needs at least one trusted device (nobody could be admitted)")
	}
	switch {
	case cfg.Password != "" && cfg.PasswordVerifier != nil:
		return nil, errors.New("set either a password or a password verifier, not both")
	case cfg.Password != "":
		v, err := secure.NewPasswordVerifier(cfg.Password)
		if err != nil {
			return nil, err
		}
		s.cfg.Password = "" // keep only the derived key in memory
		s.pwSalt, s.pwIter, s.pwKey = v.Salt, v.Iter, v.Key
	case cfg.PasswordVerifier != nil:
		v := cfg.PasswordVerifier
		if err := v.Validate(); err != nil {
			return nil, err
		}
		s.pwSalt, s.pwIter, s.pwKey = v.Salt, v.Iter, v.Key
	}
	switch {
	case cfg.RequireDevice && s.pwKey != nil:
		return nil, errors.New("a share that admits only known devices has pairing codes, not a password")
	case cfg.RequireDevice && cfg.PasswordEveryJoin:
		return nil, errors.New("a share that admits only known devices cannot ask for a password every join")
	case cfg.RequireDevice && (cfg.Devices == nil || cfg.Manual):
		return nil, errors.New("admitting only known devices needs a device store (and nostr signaling)")
	case cfg.PasswordEveryJoin || cfg.Manual:
		// Ask every time (a manual share has one client anyway).
	case cfg.Devices != nil:
		s.devices = cfg.Devices
	case s.pwKey != nil:
		s.devices = newMemoryDevices()
	}
	s.host, _ = os.Hostname()
	return s, nil
}

func (s *Session) logf(format string, args ...any) {
	s.logMu.Lock()
	defer s.logMu.Unlock()
	msg := fmt.Sprintf(format, args...)
	if s.rawMode {
		fmt.Fprintf(s.cfg.Log, "\r\n\x1b[1;36m[setu]\x1b[0m %s\r\n", strings.ReplaceAll(msg, "\n", "\r\n"))
	} else {
		fmt.Fprintf(s.cfg.Log, "[setu] %s\n", msg)
	}
}

func (s *Session) debugf(format string, args ...any) {
	if s.cfg.Verbose {
		s.logf(format, args...)
	}
}

// Run starts the command and serves peers until it exits or ctx ends. It
// returns the command's exit code.
func (s *Session) Run(ctx context.Context) (int, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s.mu.Lock()
	s.endRun = cancel
	s.mu.Unlock()

	exited := make(chan int, 1)
	readDone := make(chan struct{})
	kill := func() {}
	if s.cfg.Desktop != nil {
		stop, err := s.startDesktop(ctx)
		if err != nil {
			return 1, err
		}
		defer stop()
		close(readDone)
		// A desktop share has no command: it lasts until the host ends it.
		go func() { <-ctx.Done(); exited <- 0 }()
	} else {
		cols, rows := 120, 40
		if s.cfg.Mirror {
			cols, rows = tty.Size(os.Stdout)
		}
		p, err := startPTY(s.cfg.Command, s.cfg.Dir, cols, rows)
		if err != nil {
			return 1, err
		}
		s.pty, s.cols, s.rows = p, cols, rows
		defer p.Close()
		if path, err := s.recordingFile(); err != nil || path != "" {
			if err == nil {
				s.rec, err = newRecorder(path, cols, rows, s.commandLine(), s.logf)
			}
			if err != nil {
				_ = p.Kill()
				return 1, err
			}
			defer s.rec.close()
			s.recording = path
			s.logf("recording the terminal's output to %s", path)
		}
		go func() { exited <- p.Wait() }()
		go s.pumpOutput(readDone)
		kill = func() { _ = p.Kill() }
	}

	mode := "nostr"
	if s.cfg.Manual {
		mode = "manual"
	}
	s.audit = s.cfg.Audit.Session(audit.SessionInfo{
		ID:         s.id,
		Command:    s.commandLine(),
		Kind:       s.kind(),
		Mode:       mode,
		Profile:    s.cfg.Profile,
		Password:   s.pwKey != nil,
		ViewLink:   s.cfg.ViewSecret != nil,
		MaxClients: s.cfg.MaxClients,
		Recording:  s.recording,
	})

	sigCtx, stopSignal := context.WithCancel(ctx)
	s.mu.Lock()
	s.stopSignal = stopSignal
	s.started = time.Now()
	s.mu.Unlock()
	s.event(history.Event{Kind: history.SessionStart, Reason: s.commandLine()})
	if s.cfg.IdleTimeout > 0 {
		go s.idleLoop(ctx)
	}
	if s.cfg.Expire > 0 {
		t := time.AfterFunc(s.cfg.Expire, func() { s.stopAccepting("invite expired") })
		defer t.Stop()
	}

	go s.maintain(ctx)

	signalErr := make(chan error, 1)
	if s.cfg.Manual {
		if err := s.serveManual(sigCtx); err != nil {
			kill()
			return 1, err
		}
		defer s.attachLocal(ctx, cancel)()
	} else {
		go func() { signalErr <- s.serveNostr(sigCtx) }()
		if s.cfg.OnInvite != nil {
			s.cfg.OnInvite(Invite{Role: proto.RoleControl})
		}
		defer s.attachLocal(ctx, cancel)()
	}

	var code int
	reason := "command exited"
	select {
	case code = <-exited:
	case err := <-signalErr:
		if err != nil && ctx.Err() == nil {
			kill()
			cancel()
			s.waitExit(exited)
			s.closeAll("host error")
			s.endAudit(1, "host error: "+err.Error())
			return 1, err
		}
		code = <-exited
	case <-ctx.Done():
		// Host ended the share (~. or a signal): not a command failure.
		kill()
		s.waitExit(exited)
		code = 0
		reason = "share ended by host"
	}
	if s.cfg.Desktop != nil {
		reason = "share ended by host"
	}
	select {
	case <-readDone:
	case <-time.After(500 * time.Millisecond):
	}
	s.broadcastExit(code)
	time.Sleep(200 * time.Millisecond) // let the exit frame flush
	s.closeAll("session ended")
	s.endAudit(code, reason)
	return code, nil
}

// waitExit gives a command that was told to stop a moment to exit. It may
// not: a command running as another user (sudo) cannot be killed from here.
// Its clients must be disconnected all the same, since the share is ending
// because access was withdrawn, so the wait is bounded.
func (s *Session) waitExit(exited <-chan int) {
	select {
	case <-exited:
	case <-time.After(exitGrace):
		s.logf("WARNING: %q is still running after being told to stop; disconnecting its clients anyway", s.commandLine())
	}
}

// Idle reports whether nobody is connected, joining, or able to resume:
// restarting the share now would not interrupt anyone.
func (s *Session) Idle() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.peers) == 0 && !s.liveTicketsLocked()
}

func (s *Session) endAudit(code int, reason string) {
	s.localInput.Close()
	s.audit.End(code, reason)
	s.event(history.Event{Kind: history.SessionEnd, Reason: reason, Seconds: time.Since(s.started).Round(time.Second).Seconds()})
}

// passwordPrompt reports whether the shared command is reading a password
// (canonical mode with echo off), so those keystrokes are never audited.
func (s *Session) passwordPrompt() bool {
	if pm, ok := s.pty.(interface{ PasswordMode() bool }); ok {
		return pm.PasswordMode()
	}
	return false
}

// attachLocal mirrors the PTY on the host terminal (raw mode) and routes
// host keystrokes. "<Enter> ~ ." on the host ends the share. The returned
// func restores the terminal and must run before the process exits.
func (s *Session) attachLocal(ctx context.Context, cancel context.CancelFunc) (restore func()) {
	restore = func() {}
	if !s.cfg.Mirror && (!s.cfg.Approve || s.cfg.NoPrompt) {
		return restore
	}
	if s.cfg.Mirror {
		if r, err := tty.MakeRaw(os.Stdin); err == nil {
			s.logMu.Lock()
			s.rawMode = true
			s.logMu.Unlock()
			s.router.setEcho(func(t string) {
				s.logMu.Lock()
				defer s.logMu.Unlock()
				fmt.Fprint(s.cfg.Log, t)
			})
			restore = func() {
				s.logMu.Lock()
				s.rawMode = false
				s.logMu.Unlock()
				r()
			}
		}
		var esc tty.Escape
		s.localInput = s.audit.Input(audit.Client{Role: proto.RoleControl, Via: "local"}, s.passwordPrompt)
		s.router.setForward(func(b []byte) {
			out, detach := esc.Filter(b)
			if len(out) > 0 {
				s.localInput.Write(out)
				s.writeInput(out)
			}
			if detach {
				s.logf("host typed ~. — ending share")
				cancel()
			}
		})
		s.mu.Lock()
		os.Stdout.Write(s.ring) // catch the host terminal up
		s.mirroring = true
		s.mu.Unlock()
		resize := make(chan struct{}, 1)
		stop := tty.NotifyResize(resize)
		go func() {
			defer stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-resize:
					c, r := tty.Size(os.Stdout)
					s.resize(c, r)
				}
			}
		}()
	}
	go s.router.run(os.Stdin)
	return restore
}

func (s *Session) pumpOutput(done chan<- struct{}) {
	defer close(done)
	buf := make([]byte, 32<<10)
	for {
		n, err := s.pty.Read(buf)
		if n > 0 {
			chunk := append([]byte(nil), buf[:n]...)
			s.mu.Lock()
			s.appendRing(chunk)
			s.outTotal += int64(n)
			s.rec.output(chunk)
			mirror := s.mirroring
			for _, p := range s.peers {
				if p.isReady() {
					p.sendOutput(chunk)
				}
			}
			s.mu.Unlock()
			if mirror {
				os.Stdout.Write(chunk)
			}
			// Read no more until every client has room: the command then
			// blocks on its terminal, as it would over a slow ssh link,
			// instead of the host queueing output without bound.
			s.waitDrain()
		}
		if err != nil {
			return
		}
	}
}

// appendRing adds output to the replay window without allocating. The
// backing array holds two windows; only when it fills is the newest window
// moved to its front, so each byte is copied about once instead of the whole
// window being reallocated for every chunk (which was the largest CPU cost
// under heavy output). s.ring stays a view of the newest replayBytes.
// Slices of it handed to the data channel are safe: pion copies what it
// sends. Callers hold s.mu.
func (s *Session) appendRing(b []byte) {
	if s.ringBuf == nil {
		s.ringBuf = make([]byte, 0, 2*replayBytes)
	}
	if len(b) > replayBytes {
		b = b[len(b)-replayBytes:]
	}
	if len(s.ringBuf)+len(b) > cap(s.ringBuf) {
		keep := min(len(s.ringBuf), replayBytes-len(b))
		copy(s.ringBuf, s.ringBuf[len(s.ringBuf)-keep:])
		s.ringBuf = s.ringBuf[:keep]
	}
	s.ringBuf = append(s.ringBuf, b...)
	s.ring = s.ringBuf[max(0, len(s.ringBuf)-replayBytes):]
}

// waitDrain blocks while a client's send buffer is above highWater, so the
// command produces output no faster than clients take it. The wait is
// bounded: a client still above highWater after stallLimit is disconnected
// as too slow, so one stuck or deliberately slow client (a view-only one,
// say) cannot hold the command for longer than that.
func (s *Session) waitDrain() {
	var deadline time.Time
	for {
		var slow []*peer
		for _, p := range s.readyPeers(false) {
			if p.dc.BufferedAmount() > highWater {
				slow = append(slow, p)
			}
		}
		if len(slow) == 0 {
			return
		}
		if deadline.IsZero() {
			deadline = time.Now().Add(stallLimit)
		}
		left := time.Until(deadline)
		if left <= 0 {
			for _, p := range slow {
				go p.close("client too slow")
			}
			return
		}
		// The low-water signal wakes us as soon as the first slow client
		// drains; the short poll covers clients that close meanwhile.
		t := time.NewTimer(min(left, 100*time.Millisecond))
		select {
		case <-slow[0].drained:
		case <-t.C:
		}
		t.Stop()
	}
}

func (s *Session) writeInput(b []byte) {
	s.inputMu.Lock()
	defer s.inputMu.Unlock()
	_, _ = s.pty.Write(b)
}

func (s *Session) resize(cols, rows int) {
	if cols < 1 || rows < 1 || cols > 1000 || rows > 1000 {
		return
	}
	s.mu.Lock()
	same := s.cols == cols && s.rows == rows
	s.cols, s.rows = cols, rows
	s.mu.Unlock()
	if !same {
		_ = s.pty.Resize(cols, rows)
		s.rec.resize(cols, rows)
	}
}

// recordingFile is where to record this run ("" = not recording): the
// configured file, or a new file in the configured directory.
func (s *Session) recordingFile() (string, error) {
	if s.cfg.RecordFile != "" || s.cfg.RecordDir == "" {
		return s.cfg.RecordFile, nil
	}
	if err := os.MkdirAll(s.cfg.RecordDir, 0o700); err != nil {
		return "", fmt.Errorf("recording: %w", err)
	}
	prefix := s.cfg.Profile
	if prefix == "" {
		prefix = "setu"
	}
	return recordingPath(s.cfg.RecordDir, prefix, s.id, time.Now()), nil
}

func (s *Session) commandLine() string {
	if s.cfg.Desktop != nil {
		return "remote desktop"
	}
	return strings.Join(s.cfg.Command, " ")
}

func (s *Session) kind() string {
	if s.cfg.Desktop != nil {
		return proto.KindDesktop
	}
	return proto.KindTerminal
}

// maintain drops unresponsive clients and expired resume tickets.
func (s *Session) maintain(ctx context.Context) {
	t := time.NewTicker(10 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.dropIdle()
			s.dropRevoked()
			s.Enforce()
			s.gcTickets()
		}
	}
}

// admit decides whether a new handshake may start. A client that holds a
// resume ticket (resume) is the same client coming back, so it is admitted
// even if the invite was disabled, the host is locked after failed logins,
// or its own dead connection still fills the session; it must then prove
// the ticket before anything else happens.
func (s *Session) admit(resume bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !resume {
		if err := s.openLocked(); err != nil {
			return err
		}
	}
	pending, ready := 0, 0
	for _, p := range s.peers {
		if p.isReady() {
			ready++
		} else {
			pending++
		}
	}
	if pending >= maxPendingHandshakes {
		return errors.New("too many pending connections")
	}
	if !resume && ready+pending >= s.cfg.MaxClients {
		return fmt.Errorf("session full (max %d clients)", s.cfg.MaxClients)
	}
	return nil
}

// stillOpen re-checks, as a new client is about to be let in, what admit
// checked when its handshake began. Several handshakes run at once and one
// can wait a minute for approval, so in the meantime the invite may have
// been used (--once), expired, paused or locked.
func (s *Session) stillOpen() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.openLocked()
}

func (s *Session) openLocked() error {
	switch {
	case !s.accepting || s.onceUsed:
		return errors.New("invite no longer valid")
	case time.Now().Before(s.lockedUntil):
		return errors.New("host is temporarily locked after failed logins")
	case s.paused:
		return errors.New("the host has paused new joins")
	}
	return nil
}

// roomLocked reports whether the share has room for p next to the clients
// that are already connected. It also holds for a client that resumes:
// otherwise dropping and resuming would get more clients in than allowed.
func (s *Session) roomLocked(p *peer) error {
	n := 0
	for _, o := range s.peers {
		if o != p && o.isReady() {
			n++
		}
	}
	if n >= s.cfg.MaxClients {
		return fmt.Errorf("session full (max %d clients)", s.cfg.MaxClients)
	}
	return nil
}

func (s *Session) authFailed(p *peer) {
	s.mu.Lock()
	s.failures++
	s.totalFails++
	fails, total := s.failures, s.totalFails
	if fails >= maxAuthFailures {
		s.lockedUntil = time.Now().Add(lockoutDuration)
		s.failures = 0
	}
	s.mu.Unlock()
	who := p.auditClient()
	s.audit.AuthFailed(who)
	s.clientEvent(history.AuthFailure, who, "", 0)
	if fails >= maxAuthFailures {
		s.event(history.Event{Kind: history.Lockout, Reason: fmt.Sprintf("%d failed logins: new joins refused for %s", fails, lockoutDuration)})
	}
	s.logf("WARNING: client #%d failed password authentication (%d recent, %d total): %s", p.id, fails, total, who.Actor())
	if fails >= maxAuthFailures {
		s.logf("WARNING: too many failures — refusing new clients for %s", lockoutDuration)
		s.notify("setu: repeated failed logins", fmt.Sprintf("%s refuses new clients for %s after %d failed logins. Last attempt: %s", s.what(), lockoutDuration, fails, who.Actor()))
	}
	if total >= maxTotalFailures {
		s.stopAccepting("too many failed logins")
	}
}

func (s *Session) stopAccepting(reason string) {
	s.mu.Lock()
	was := s.accepting
	s.accepting = false
	stop := s.stopSignal
	// Connected clients may still need to reconnect: signaling stays up
	// (for them only) until their resume tickets expire.
	resumable := s.liveTicketsLocked()
	s.mu.Unlock()
	if was {
		s.audit.InviteDisabled(reason)
		s.event(history.Event{Kind: history.InviteDisabled, Reason: reason})
		s.logf("invite disabled: %s (connected clients stay connected)", reason)
		if stop != nil && !s.cfg.Manual && !resumable {
			stop()
		}
	}
}

// approve asks the host user to accept a client.
// approve decides whether a client may join when --approve is on. Known
// devices (a verified device key in the trusted set) are admitted without
// asking; otherwise the host is asked, and may answer "a" to trust the
// device for the rest of the session. It returns how the client was
// admitted (proto.Approval*), or ok=false if it was denied.
func (s *Session) approve(p *peer) (how string, ok bool) {
	if !s.cfg.Approve {
		return "", true
	}
	s.approval.Lock()
	defer s.approval.Unlock()
	who := p.auditClient()
	if p.deviceFP != "" && s.trusted[p.deviceFP] {
		s.audit.Approval(who, true, audit.ApprovedTrustedDevice)
		s.logf("client #%d approved automatically: trusted device %s", p.id, p.deviceFP)
		return proto.ApprovalTrusted, true
	}
	if s.cfg.NoPrompt {
		s.audit.Approval(who, false, audit.DeniedUnknownDevice)
		s.logf("client #%d denied: device %s is not trusted and nobody can approve it here", p.id, orNone(p.deviceFP))
		return "", false
	}
	choices := "y or N, then Enter"
	if p.deviceFP != "" {
		choices = "y (once), a (always for this device) or N, then Enter"
	}
	noKey := ""
	if p.deviceFP == "" {
		noKey = " (no device key, so it cannot be remembered)"
	}
	if who.SAS == "" {
		noKey += "\nIt has no verification code to compare: it runs an older setu, which cannot rule out someone in the middle. Update it if you need that check."
	}
	s.logf("client #%d (role=%s) wants to join: %s%s\nAllow? Type %s (60s)", p.id, p.role, who.Actor(), noKey, choices)
	ask := s.cfg.Ask
	if ask == nil {
		ask = s.router.ask
	}
	c, answered := ask(60 * time.Second)
	switch {
	case answered && (c == 'a' || c == 'A') && p.deviceFP != "":
		s.trusted[p.deviceFP] = true
		s.audit.Approval(who, true, audit.ApprovedAlways)
		s.logf("client #%d approved; device %s will be approved automatically for the rest of this share", p.id, p.deviceFP)
	case answered && (c == 'y' || c == 'Y'):
		s.audit.Approval(who, true, audit.ApprovedOnce)
		s.logf("client #%d approved", p.id)
	default:
		s.audit.Approval(who, false, audit.DeniedByHost)
		s.logf("client #%d denied", p.id)
		return "", false
	}
	return proto.ApprovalPrompt, true
}

// notify tells the person at the host about an access event.
func (s *Session) notify(title, body string) {
	if s.cfg.Notify != nil {
		s.cfg.Notify(title, body)
	}
}

// what names the share for people: the service profile, or the command.
func (s *Session) what() string {
	if s.cfg.Profile != "" {
		return "Profile " + s.cfg.Profile
	}
	return "The share of " + s.commandLine()
}

func orNone(s string) string {
	if s == "" {
		return "(none sent)"
	}
	return s
}

func (s *Session) broadcastExit(code int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.peers {
		if p.isReady() {
			c := code
			p.sendControl(proto.Control{T: proto.CtlExit, Code: &c})
		}
	}
}

func (s *Session) closeAll(reason string) {
	s.mu.Lock()
	peers := make([]*peer, 0, len(s.peers))
	for _, p := range s.peers {
		peers = append(peers, p)
	}
	s.mu.Unlock()
	for _, p := range peers {
		p.close(reason)
	}
}

// stdinRouter forwards host keystrokes to the PTY, except while an approval
// prompt is waiting for an answer.
//
// The prompt appears in the middle of a terminal the host may be typing in,
// so a keystroke meant for the shared command must not answer it: only a
// whole line that is an answer counts, and what arrives in the first moment
// after the prompt (typed before anyone could have read it) still goes to
// the command.
type stdinRouter struct {
	mu      sync.Mutex
	pending *question
	forward func([]byte)
	echo    func(string) // shows the answer being typed (raw mode has no echo)
}

type question struct {
	answer chan byte
	from   time.Time // input before this still belongs to the command
	line   []byte
}

// promptGrace is how long after a prompt input still goes to the command.
var promptGrace = time.Second

func (r *stdinRouter) run(in io.Reader) {
	buf := make([]byte, 4096)
	for {
		n, err := in.Read(buf)
		if n > 0 {
			r.input(buf[:n])
		}
		if err != nil {
			return
		}
	}
}

func (r *stdinRouter) input(b []byte) {
	r.mu.Lock()
	if q := r.pending; q != nil && !time.Now().Before(q.from) {
		show, c, done := q.add(b)
		if done {
			r.pending = nil
			q.answer <- c
		}
		echo := r.echo
		r.mu.Unlock()
		if echo != nil && show != "" {
			echo(show)
		}
		return
	}
	f := r.forward
	r.mu.Unlock()
	if f != nil {
		f(b)
	}
}

// add takes typed bytes and returns what to echo, and the answer once a
// whole line gives one. An empty line, Ctrl-C and Ctrl-D mean no; any other
// line was not meant for the prompt, so it is asked again.
func (q *question) add(b []byte) (echo string, answer byte, done bool) {
	var show strings.Builder
	for _, c := range b {
		switch {
		case c == '\r' || c == '\n':
			show.WriteString("\r\n")
			line := strings.ToLower(strings.TrimSpace(string(q.line)))
			q.line = q.line[:0]
			switch line {
			case "y", "yes":
				return show.String(), 'y', true
			case "a", "always":
				return show.String(), 'a', true
			case "", "n", "no":
				return show.String(), 'n', true
			}
			show.WriteString("[setu] Someone is waiting to join. Type y, a or n, then Enter: ")
		case c == 3 || c == 4:
			return show.String(), 'n', true
		case c == 8 || c == 127:
			if len(q.line) > 0 {
				q.line = q.line[:len(q.line)-1]
				show.WriteString("\b \b")
			}
		case c >= 32 && c < 127 && len(q.line) < 256:
			q.line = append(q.line, c)
			show.WriteByte(c)
		default:
			// An escape sequence or a long line: never an answer.
			if len(q.line) < 256 {
				q.line = append(q.line, '?')
			}
		}
	}
	return show.String(), 0, false
}

func (r *stdinRouter) setForward(f func([]byte)) {
	r.mu.Lock()
	r.forward = f
	r.mu.Unlock()
}

func (r *stdinRouter) setEcho(f func(string)) {
	r.mu.Lock()
	r.echo = f
	r.mu.Unlock()
}

func (r *stdinRouter) ask(timeout time.Duration) (byte, bool) {
	q := &question{answer: make(chan byte, 1), from: time.Now().Add(promptGrace)}
	r.mu.Lock()
	r.pending = q
	r.mu.Unlock()
	select {
	case c := <-q.answer:
		return c, true
	case <-time.After(timeout):
		r.mu.Lock()
		if r.pending == q {
			r.pending = nil
		}
		r.mu.Unlock()
		return 0, false
	}
}
