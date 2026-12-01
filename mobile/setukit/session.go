package setukit

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/dmdhrumilmistry/setu/internal/client"
	"github.com/dmdhrumilmistry/setu/internal/link"
	"github.com/dmdhrumilmistry/setu/internal/proto"
)

// States reported through Listener.OnState.
const (
	// StateConnecting: the first connection (signaling, WebRTC, login).
	StateConnecting = 1
	// StateConnected: the terminal is live.
	StateConnected = 2
	// StateReconnecting: the connection dropped and the session is being
	// resumed, retrying with backoff while the host still keeps it.
	StateReconnecting = 3
	// StateSuspended: Suspend was called (the app is about to be frozen in
	// the background). Nothing is connected; Kick resumes.
	StateSuspended = 4
	// StateOffline: reconnecting gave up for now (the host has not answered
	// for as long as it keeps a session). Kick tries again.
	StateOffline = 5
	// StateEnded: the shared command exited or the host ended the session.
	// The session is over; nothing more happens.
	StateEnded = 6
	// StateFailed: joining failed (a wrong password, a refused device, an
	// expired invite...). The session is over; the message says why.
	StateFailed = 7
)

// Prompts asked through Listener.OnPrompt; answer with SubmitSecret or
// CancelPrompt.
const (
	// PromptPassword: the share's password.
	PromptPassword = 1
	// PromptPairing: a one-time pairing code (`setu service pair`).
	PromptPairing = 2
)

// Listener receives a session's events. Its methods are called from
// goroutines of the session, never two at a time and never while the
// session holds a lock, so an implementation may block (to hand data to
// the UI thread synchronously, which is also what makes a slow screen push
// back on the host instead of queueing output without bound).
type Listener interface {
	OnState(state int, message string)
	// OnReady follows every successful connection, including resumes.
	OnReady(info *Ready)
	// OnClear comes before the host replays its whole buffer (a fresh
	// join, or a resume where the host no longer had the missed output):
	// reset the screen.
	OnClear()
	// OnOutput is terminal output, in order. data is valid only during the
	// call.
	OnOutput(data []byte)
	OnPrompt(kind int, message string)
	// OnResumeToken hands over the token to keep for resuming after the app
	// is terminated (Config.ResumeToken), in storage only this device can
	// read; an empty token means forget it. It is single use and changes
	// on every connection.
	OnResumeToken(token []byte)
	// OnExit reports the shared command's exit code, before StateEnded.
	OnExit(code int)
	// OnNotice is a message from the host or about the session, to show
	// briefly.
	OnNotice(message string)
	// OnLog is diagnostic output, only with Config.Verbose. It never
	// contains secrets.
	OnLog(message string)

	// Remote desktop shares (Ready.Desktop). The app draws them with the web
	// client's own viewer (web/js/desktop.mjs), so these carry the protocol
	// as is: OnScreen a binary screen update ("setu-screen", the format of
	// internal/desktop), OnSound an audio packet, OnControl a JSON control
	// frame for the viewer ("screen", "clipboard", "audio"). data is valid
	// only during the call.
	OnScreen(data []byte)
	OnSound(data []byte)
	OnControl(message string)
}

// Ready describes a live connection.
type Ready struct {
	// Role is "control" (may type) or "view".
	Role     string
	ViewOnly bool
	// Command is the shared command line and Host the sharing computer's
	// name, as the host reports them.
	Command string
	Host    string
	// Verification is the short code that both sides show; equal codes mean
	// no one is in the middle of this connection.
	Verification string
	// Auth is how this device got in: "device" (the host remembers it),
	// "pairing", "password" or "none".
	Auth string
	// Approval is "trusted" when the host admitted this device
	// automatically, "prompt" when someone approved it.
	Approval string
	// Resumed means the output continues exactly where it stopped.
	Resumed bool
	// Resumable means the host lets this session be resumed after a drop.
	Resumable bool
	// Desktop: the share is a remote desktop, not a terminal. HostOS is the
	// host's operating system (for keyboard conventions) and Audio whether
	// it can send its sound.
	Desktop bool
	HostOS  string
	Audio   bool
}

// Config configures a session.
type Config struct {
	// Describe this device for the host's audit log (never used for access
	// decisions). App is e.g. "setu-ios".
	App, AppVersion, DeviceID, OS, OSVersion, Model, Language, Timezone string
	// ResumeToken is the token kept from an earlier run of the app
	// (Listener.OnResumeToken), to resume a session iOS terminated the app
	// in the middle of. The host replays its whole buffer.
	ResumeToken []byte
	// Verbose reports diagnostics through Listener.OnLog.
	Verbose bool
}

// Timing of liveness checks and reconnects. The windows match the host's
// resume grace periods (internal/host/resume.go).
var (
	pingInterval       = 5 * time.Second
	deadAfter          = 15 * time.Second
	probeTimeout       = 4 * time.Second
	attemptTimeout     = 30 * time.Second
	joinTimeout        = 60 * time.Second
	minBackoff         = time.Second
	maxBackoff         = 30 * time.Second
	resumeWindow       = 10 * time.Minute
	hiddenResumeWindow = time.Hour
)

const (
	// maxFrame splits input: the host drops frames over 64 KiB.
	maxFrame = 16 << 10
	// maxBatch bounds one OnOutput call; output already queued is handed
	// over together, so a burst costs few calls into the UI.
	maxBatch = 64 << 10
)

// desktopControls are the control frames a desktop viewer may send: input,
// frame acknowledgements, and its view settings. Anything else the app's
// page asks for is refused, so it cannot speak the login part of the
// protocol.
var desktopControls = map[string]bool{
	proto.CtlAck: true, proto.CtlRefresh: true, proto.CtlQuality: true, proto.CtlPointer: true,
	proto.CtlWheel: true, proto.CtlKey: true, proto.CtlText: true, proto.CtlClipboard: true,
	proto.CtlClipboardGet: true, proto.CtlSelectDisplay: true, proto.CtlAudio: true,
}

var (
	errNotConnected = errors.New("not connected")
	errViewOnly     = errors.New("this is a view-only session")
	errCancelled    = errors.New("cancelled")
)

// Session is one terminal joined from the app. It reconnects by itself
// when the network drops, and keeps the session resumable while the app is
// in the background. Methods may be called from any thread and never block
// on the network.
type Session struct {
	cfg  Config
	l    Listener
	sign *signer
	info *proto.ClientInfo

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
	wake   chan struct{}
	secret chan string
	abort  chan struct{}
	emitMu sync.Mutex

	mu         sync.Mutex
	invite     string
	started    bool
	conn       *client.Conn
	role       string
	cols, rows int
	background bool
	suspend    bool // wanted: no connection until Kick
	kicked     bool
	dialCancel context.CancelFunc
	state      int
	stateMsg   string
	toldHidden bool // the host was told the client is in the background
	lastFrame  uint32
	sawFrame   bool
}

// NewSession prepares a session for an invite link (with its pairing code,
// if it has one). signer may be nil, but then hosts cannot remember this
// device and those that admit only paired devices refuse it. Start begins
// connecting.
func NewSession(invite string, cfg *Config, signer Signer, l Listener) (*Session, error) {
	if l == nil {
		return nil, errors.New("a listener is required")
	}
	if _, err := ParseInvite(invite); err != nil {
		return nil, err
	}
	s := &Session{
		l:      l,
		invite: invite,
		done:   make(chan struct{}),
		wake:   make(chan struct{}, 1),
		secret: make(chan string, 1),
		abort:  make(chan struct{}, 1),
	}
	if cfg != nil {
		s.cfg = *cfg
		s.cfg.ResumeToken = append([]byte(nil), cfg.ResumeToken...)
	}
	if signer != nil {
		k, err := newSigner(signer)
		if err != nil {
			return nil, err
		}
		s.sign = k
	}
	s.info = &proto.ClientInfo{
		App: s.cfg.App, Version: s.cfg.AppVersion, DeviceID: s.cfg.DeviceID,
		OS: s.cfg.OS, OSVersion: s.cfg.OSVersion, Model: s.cfg.Model,
		Language: s.cfg.Language, Timezone: s.cfg.Timezone, Mobile: true,
	}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	return s, nil
}

// Start begins connecting. It returns at once; progress arrives through
// the Listener.
func (s *Session) Start() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started {
		return
	}
	s.started = true
	go s.run()
}

// Write sends keystrokes or pasted text. It fails while the session is not
// connected (input is not queued: the user would not see it land) and for
// view-only sessions.
func (s *Session) Write(data []byte) error {
	s.mu.Lock()
	c, role := s.conn, s.role
	s.mu.Unlock()
	if c == nil {
		return errNotConnected
	}
	if role != proto.RoleControl {
		return errViewOnly
	}
	for len(data) > 0 {
		n := min(len(data), maxFrame)
		if err := c.Write(append([]byte(nil), data[:n]...)); err != nil {
			return err
		}
		data = data[n:]
	}
	return nil
}

// SendControl sends a remote desktop viewer's control frame (JSON, as the
// web client sends it). Only desktop messages are accepted, and each is
// re-encoded from the protocol's own fields, so nothing else passes.
func (s *Session) SendControl(message string) error {
	var m proto.Control
	if err := json.Unmarshal([]byte(message), &m); err != nil {
		return err
	}
	if !desktopControls[m.T] {
		return fmt.Errorf("%q is not a desktop control", m.T)
	}
	s.mu.Lock()
	c := s.conn
	s.mu.Unlock()
	if c == nil {
		return errNotConnected
	}
	return c.SendControl(m)
}

// RefreshScreen asks for the whole screen again: call it when the desktop
// view appears (again). The host sends a frame only once the last one was
// acknowledged, and frames that arrived while nothing showed them were not,
// so the last one is acknowledged first.
func (s *Session) RefreshScreen() {
	s.mu.Lock()
	c, id, saw := s.conn, s.lastFrame, s.sawFrame
	s.mu.Unlock()
	if c == nil || c.Kind != proto.KindDesktop {
		return
	}
	if saw {
		_ = c.SendControl(proto.Control{T: proto.CtlAck, Frame: id})
	}
	_ = c.SendControl(proto.Control{T: proto.CtlRefresh})
}

// Resize reports the terminal size; it is sent again after reconnecting.
func (s *Session) Resize(cols, rows int) {
	if cols < 1 || rows < 1 || cols > 1000 || rows > 1000 {
		return
	}
	s.mu.Lock()
	s.cols, s.rows = cols, rows
	c, role := s.conn, s.role
	s.mu.Unlock()
	if c != nil && role == proto.RoleControl {
		_ = c.Resize(cols, rows)
	}
}

// SetBackground tells the session whether the app is in the background.
// The host then keeps the session resumable for an hour after the
// connection drops (instead of ten minutes) and does not expect pings.
func (s *Session) SetBackground(background bool) {
	s.mu.Lock()
	s.background = background
	c := s.conn
	if c != nil {
		s.toldHidden = background
	}
	s.mu.Unlock()
	if c != nil {
		_ = c.SetHidden(background)
	}
}

// Suspend closes the connection but keeps the session resumable: call it
// when the app's background time runs out, so the host learns at once that
// the phone is gone (and keeps the session for it) instead of waiting for
// the connection to time out. Kick resumes.
func (s *Session) Suspend() {
	s.mu.Lock()
	s.suspend, s.kicked = true, false
	if s.dialCancel != nil {
		s.dialCancel()
	}
	s.mu.Unlock()
	s.poke()
}

// Kick makes the session check its connection now: call it when the app
// returns to the foreground or the network changes. A suspended or offline
// session reconnects at once, a reconnecting one skips its backoff, and a
// connected one is probed and resumed if the host does not answer.
func (s *Session) Kick() {
	s.mu.Lock()
	s.suspend, s.kicked = false, true
	s.mu.Unlock()
	s.poke()
}

// SubmitSecret answers a prompt (OnPrompt).
func (s *Session) SubmitSecret(secret string) {
	select {
	case <-s.secret:
	default:
	}
	s.secret <- secret
}

// CancelPrompt declines a prompt: joining fails.
func (s *Session) CancelPrompt() {
	select {
	case s.abort <- struct{}{}:
	default:
	}
}

// Close ends the session for good; no more Listener calls follow. The app
// should forget the session's resume token.
func (s *Session) Close() {
	s.cancel()
	s.poke()
}

// State is the current state (State* constants), 0 before Start.
func (s *Session) State() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state
}

func (s *Session) poke() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// emit calls the listener, one call at a time.
func (s *Session) emit(f func(Listener)) {
	s.emitMu.Lock()
	defer s.emitMu.Unlock()
	f(s.l)
}

func (s *Session) setState(state int, msg string) {
	s.mu.Lock()
	same := s.state == state && s.stateMsg == msg
	s.state, s.stateMsg = state, msg
	s.mu.Unlock()
	if !same {
		s.emit(func(l Listener) { l.OnState(state, msg) })
	}
}

func (s *Session) logf(f string, a ...any) {
	if s.cfg.Verbose {
		msg := fmt.Sprintf(f, a...)
		s.emit(func(l Listener) { l.OnLog(msg) })
	}
}

// takeFlags reads and clears the kick request, and reports a wanted suspend.
func (s *Session) takeFlags() (suspend, kicked bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	suspend, kicked = s.suspend, s.kicked
	s.kicked = false
	return
}

// run owns the connection: it joins, serves, and resumes until the
// session ends or is closed.
func (s *Session) run() {
	defer close(s.done)
	token := s.cfg.ResumeToken
	var pos *int64 // nil: no screen yet, so a resume replays everything
	var lostAt time.Time
	hiddenAtLoss := false
	backoff := minBackoff
	if len(token) > 0 {
		s.setState(StateReconnecting, "resuming the session")
	} else {
		s.setState(StateConnecting, "contacting the host")
	}
	for {
		// Stay disconnected while suspended.
		for {
			if s.ctx.Err() != nil {
				return
			}
			if suspend, _ := s.takeFlags(); !suspend {
				break
			}
			s.setState(StateSuspended, "paused in the background")
			select {
			case <-s.wake:
			case <-s.ctx.Done():
				return
			}
		}
		if s.State() == StateSuspended {
			if len(token) > 0 {
				s.setState(StateReconnecting, "resuming the session")
			} else {
				s.setState(StateConnecting, "contacting the host")
			}
		}

		c, err := s.dial(token, pos)
		if err != nil {
			if s.ctx.Err() != nil {
				return
			}
			if suspend, _ := s.takeFlags(); suspend {
				continue // cancelled by Suspend; wait above
			}
			switch {
			case len(token) > 0 && errors.Is(err, client.ErrResumeRejected):
				// The host restarted or forgot the session: join afresh. A
				// device the host remembers gets in without a password.
				token, pos = nil, nil
				s.emit(func(l Listener) { l.OnResumeToken(nil) })
				s.emit(func(l Listener) { l.OnNotice("the session could not be resumed; joining again") })
				s.setState(StateConnecting, "joining again")
				continue
			case len(token) == 0, refused(err):
				s.finish(StateFailed, err.Error())
				return
			}
			// A network problem while resuming: retry until the host's
			// grace period is over.
			if lostAt.IsZero() {
				lostAt = time.Now()
			}
			window := resumeWindow
			if hiddenAtLoss {
				window = hiddenResumeWindow
			}
			if time.Since(lostAt) > window {
				s.setState(StateOffline, "the host has not answered; tap to try again")
				if !s.waitKick() {
					return
				}
				lostAt, backoff = time.Time{}, minBackoff
				s.setState(StateReconnecting, "resuming the session")
				continue
			}
			s.logf("reconnect failed: %v", err)
			s.setState(StateReconnecting, "reconnecting…")
			// Full jitter, so many phones of one host do not retry in step.
			sleep := backoff/2 + rand.N(backoff/2+1)
			backoff = min(backoff*2, maxBackoff)
			if kicked, ok := s.sleep(sleep); !ok {
				return
			} else if kicked {
				backoff = minBackoff
			}
			continue
		}

		lostAt, backoff = time.Time{}, minBackoff
		r := s.serve(c)
		s.mu.Lock()
		s.conn, s.role = nil, ""
		hiddenAtLoss = s.toldHidden
		s.mu.Unlock()
		switch r.kind {
		case resClosed:
			go c.Close()
			return
		case resEnded:
			go c.Close()
			if r.code != nil {
				code := *r.code
				s.emit(func(l Listener) { l.OnExit(code) })
			}
			s.finish(StateEnded, r.msg)
			return
		case resFailed:
			go c.Close()
			s.finish(StateFailed, r.msg)
			return
		}
		// Lost or suspended: keep what is needed to resume.
		token = c.ResumeToken()
		p := c.Pos()
		pos = &p
		go c.Close()
		if token == nil {
			s.finish(StateFailed, r.msg+" (this host cannot resume sessions)")
			return
		}
		lostAt = time.Now()
		if r.kind == resSuspended {
			continue // the loop top reports StateSuspended
		}
		s.emit(func(l Listener) { l.OnNotice(r.msg + "; reconnecting") })
		s.setState(StateReconnecting, "reconnecting…")
	}
}

// finish ends the session: nothing is left to resume.
func (s *Session) finish(state int, msg string) {
	s.emit(func(l Listener) { l.OnResumeToken(nil) })
	s.setState(state, msg)
}

// sleep waits d, or until woken. It reports whether Kick cut it short, and
// false when the session was closed.
func (s *Session) sleep(d time.Duration) (kicked, ok bool) {
	t := time.NewTimer(d)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			return false, true
		case <-s.wake:
			// takeFlags leaves a wanted suspend for the loop top.
			if suspend, k := s.takeFlags(); suspend || k {
				return k, true
			}
		case <-s.ctx.Done():
			return false, false
		}
	}
}

// waitKick waits for Kick (or Suspend); false when closed.
func (s *Session) waitKick() bool {
	for {
		select {
		case <-s.wake:
			if suspend, k := s.takeFlags(); suspend || k {
				return true
			}
		case <-s.ctx.Done():
			return false
		}
	}
}

// dial joins (token empty) or resumes, cancellable by Suspend and Close.
func (s *Session) dial(token []byte, pos *int64) (*client.Conn, error) {
	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	s.mu.Lock()
	s.dialCancel = cancel
	invite := s.invite
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.dialCancel = nil
		s.mu.Unlock()
	}()

	opt := client.Options{
		Logf:    s.logf,
		Verbose: s.cfg.Verbose,
		Info:    s.info,
		Timeout: joinTimeout,
		// Reconnecting is done here, not by the client.
		NoReconnect: true,
		Desktop:     true,
		Password:    s.ask(ctx, PromptPassword, "This share needs its password."),
		PairingCode: s.ask(ctx, PromptPairing, "This device is new to the host. Enter the pairing code from `setu service pair`."),
	}
	if s.sign != nil {
		opt.Signer = s.sign
	}
	var c *client.Conn
	var err error
	if len(token) > 0 {
		actx, acancel := context.WithTimeout(ctx, attemptTimeout)
		defer acancel()
		opt.Timeout = attemptTimeout
		c, err = client.DialResume(actx, invite, opt, token, pos)
	} else {
		c, err = client.Dial(ctx, invite, opt)
	}
	if err != nil {
		return nil, err
	}
	if ctx.Err() != nil { // suspended while the handshake finished
		go c.Close()
		return nil, ctx.Err()
	}
	if inv, perr := link.Parse(invite); perr == nil && inv.Pairing != "" {
		// The pairing code is used up: later joins need only the device key.
		inv.Pairing = ""
		s.mu.Lock()
		s.invite = link.Build(link.DefaultWebURL, inv)
		s.mu.Unlock()
	}
	return c, nil
}

// ask returns a prompt callback for the client: it asks the app and waits
// for SubmitSecret, CancelPrompt, Suspend or Close.
func (s *Session) ask(ctx context.Context, kind int, msg string) func() (string, error) {
	return func() (string, error) {
		select { // drop answers to an earlier prompt
		case <-s.secret:
		default:
		}
		select {
		case <-s.abort:
		default:
		}
		s.emit(func(l Listener) { l.OnPrompt(kind, msg) })
		select {
		case v := <-s.secret:
			return v, nil
		case <-s.abort:
			return "", errCancelled
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
}

type resKind int

const (
	resLost resKind = iota
	resSuspended
	resEnded
	resFailed
	resClosed
)

type result struct {
	kind resKind
	msg  string
	code *int
}

// serve runs one connection until it is lost, suspended or over.
func (s *Session) serve(c *client.Conn) result {
	token := c.ResumeToken()
	s.emit(func(l Listener) { l.OnResumeToken(token) })
	if !c.Resumed {
		s.emit(func(l Listener) { l.OnClear() })
	}
	ready := &Ready{
		Role: c.Role, ViewOnly: c.Role != proto.RoleControl, Command: c.Cmd, Host: c.Host,
		Verification: c.SAS, Auth: c.Auth, Approval: c.Approval,
		Resumed: c.Resumed, Resumable: c.CanResume(),
		Desktop: c.Kind == proto.KindDesktop, HostOS: c.HostOS, Audio: c.HasAudio,
	}
	s.emit(func(l Listener) { l.OnReady(ready) })

	s.mu.Lock()
	s.conn, s.role = c, c.Role
	cols, rows, bg := s.cols, s.rows, s.background
	s.toldHidden = bg
	s.mu.Unlock()
	if bg {
		_ = c.SetHidden(true)
	}
	if c.Role == proto.RoleControl && cols > 0 {
		_ = c.Resize(cols, rows)
	}
	s.setState(StateConnected, "connected")

	ping := time.NewTicker(pingInterval)
	defer ping.Stop()
	now := time.Now()
	lastRx, lastTick := now, now
	var probe <-chan time.Time
	var probeAt time.Time
	// startProbe pings and expects an answer within probeTimeout: after the
	// app was frozen or the network changed, the old path may be dead
	// without anything having noticed yet.
	startProbe := func() {
		if probe != nil || !c.CanResume() {
			return
		}
		probeAt = time.Now()
		lastRx = probeAt // the probe decides, not the silence while frozen
		_ = c.Ping()
		probe = time.After(probeTimeout)
	}
	for {
		select {
		case b := <-c.Out:
			lastRx = time.Now()
			s.deliver(b, c.Out)
		case m := <-c.Ctl:
			lastRx = time.Now()
			if r, over := s.control(c, m); over {
				return r
			}
		case b := <-c.Screen:
			lastRx = time.Now()
			if len(b) >= 5 && b[0] == 2 { // frame end: remember it for RefreshScreen
				s.mu.Lock()
				s.lastFrame, s.sawFrame = binary.LittleEndian.Uint32(b[1:5]), true
				s.mu.Unlock()
			}
			s.emit(func(l Listener) { l.OnScreen(b) })
		case b := <-c.Sound:
			s.emit(func(l Listener) { l.OnSound(b) })
		case <-ping.C:
			now := time.Now()
			frozen := now.Sub(lastTick) > 2*pingInterval
			lastTick = now
			if frozen {
				startProbe()
				continue
			}
			if !c.CanResume() {
				continue // older hosts do not answer pings
			}
			if now.Sub(lastRx) > deadAfter {
				s.drain(c)
				return result{kind: resLost, msg: "no response from the host"}
			}
			_ = c.Ping()
		case <-probe:
			probe = nil
			if !lastRx.After(probeAt) {
				s.drain(c)
				return result{kind: resLost, msg: "no response from the host"}
			}
		case <-s.wake:
			suspend, kicked := s.takeFlags()
			if suspend {
				s.drain(c)
				return result{kind: resSuspended, msg: "paused in the background"}
			}
			if kicked {
				startProbe()
			}
		case <-c.Closed:
			return s.ended(c, "the host closed the connection")
		case <-c.Failed:
			return s.ended(c, "the connection was lost")
		case <-s.ctx.Done():
			return result{kind: resClosed}
		}
	}
}

// control handles a control frame; over reports the end of the connection.
func (s *Session) control(c *client.Conn, m proto.Control) (result, bool) {
	switch m.T {
	case proto.CtlExit:
		s.drain(c)
		return result{kind: resEnded, msg: "the command exited", code: m.Code}, true
	case proto.CtlError:
		return result{kind: resFailed, msg: "host: " + m.Msg}, true
	case proto.CtlInfo:
		msg := m.Msg
		s.emit(func(l Listener) { l.OnNotice(msg) })
	case proto.CtlScreen, proto.CtlClipboard, proto.CtlAudio:
		if b, err := json.Marshal(m); err == nil {
			msg := string(b)
			s.emit(func(l Listener) { l.OnControl(msg) })
		}
	}
	return result{}, false
}

// ended handles a closed connection: the session is over if the host said
// so (its last frames may still be queued), otherwise it was lost.
func (s *Session) ended(c *client.Conn, cause string) result {
	s.drain(c)
	for {
		select {
		case m := <-c.Ctl:
			if r, over := s.control(c, m); over {
				return r
			}
		default:
			return result{kind: resLost, msg: cause}
		}
	}
}

// deliver hands first, and whatever output is already queued behind it, to
// the listener in one call.
func (s *Session) deliver(first []byte, out <-chan []byte) {
	buf, copied := first, false
more:
	for len(buf) < maxBatch {
		select {
		case b := <-out:
			if !copied {
				buf, copied = append(make([]byte, 0, min(maxBatch, len(first)+len(b))), first...), true
			}
			buf = append(buf, b...)
		default:
			break more
		}
	}
	s.emit(func(l Listener) { l.OnOutput(buf) })
}

// drain delivers the output already received, so the position kept for
// resuming matches what the screen shows.
func (s *Session) drain(c *client.Conn) {
	for {
		select {
		case b := <-c.Out:
			s.deliver(b, c.Out)
		default:
			return
		}
	}
}

// refused reports an error that retrying cannot fix: the host or the user
// said no.
func refused(err error) bool {
	var he *client.HostError
	return errors.Is(err, client.ErrHostRejected) || errors.Is(err, errCancelled) || errors.As(err, &he)
}
