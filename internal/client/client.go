// Package client joins a shared terminal from another terminal.
package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dmdhrumilmistry/setu/internal/link"
	"github.com/dmdhrumilmistry/setu/internal/nostr"
	"github.com/dmdhrumilmistry/setu/internal/proto"
	"github.com/dmdhrumilmistry/setu/internal/rtc"
	"github.com/dmdhrumilmistry/setu/internal/secure"
	"github.com/dmdhrumilmistry/setu/internal/tty"
	"github.com/pion/webrtc/v4"
)

// Options configures Join.
type Options struct {
	Relays []string // override relays (else link r= or defaults)
	// Password is called when the host requires one.
	Password func() (string, error)
	// PairingCode is called when the host admits only paired devices and
	// this one is new; nil falls back to Password.
	PairingCode func() (string, error)
	// ShowAnswer prints the manual-mode answer code for the user to send back.
	ShowAnswer func(code string)
	Logf       func(format string, args ...any)
	Verbose    bool
	Timeout    time.Duration // signaling + connect timeout
	// Info describes this device to the host's audit log (see LocalInfo);
	// nil sends nothing.
	Info *proto.ClientInfo
	// DeviceKey proves which device is joining, so a host can approve it
	// automatically next time (see secure.LoadOrCreateDeviceKey). nil
	// sends no key.
	DeviceKey *secure.DeviceKey
	// Signer is used instead of DeviceKey when DeviceKey is nil: a key the
	// client cannot read, such as one in a phone's secure hardware (the
	// iOS app keeps its key in the Secure Enclave).
	Signer DeviceSigner
	// Desktop accepts remote desktop shares (`setu desktop`): the screen
	// arrives on Conn.Screen, sound on Conn.Sound, and input goes out with
	// Conn.SendControl. Without it, joining a desktop share fails, since a
	// terminal cannot show one.
	Desktop bool
	// NoReconnect turns off reconnecting after a dropped connection.
	NoReconnect bool
}

// DeviceSigner proves which device is joining by signing the transcript of
// one connection (secure.DeviceTranscript). *secure.DeviceKey is one; the
// mobile apps implement it over a hardware-backed key.
type DeviceSigner interface {
	// Public is the 65-byte uncompressed P-256 public key.
	Public() []byte
	// Sign returns the P1363 (r||s, 64 bytes) signature of the transcript
	// for this nonce and pair of DTLS fingerprints.
	Sign(nonce []byte, fpA, fpB string) ([]byte, error)
}

// signer returns the device key to prove, or nil for none.
func (o Options) signer() DeviceSigner {
	if o.DeviceKey != nil {
		return o.DeviceKey
	}
	return o.Signer
}

// ErrUnprovenHost means that something answered the join, but did not prove
// that it is the host the invite names.
var ErrUnprovenHost = errors.New("something answered, but could not prove it is the host this link names (someone else with the link may be answering, or the host runs an older setu: ask for a new link)")

// ErrHostRejected is wrapped by the error of a join the host refused during
// signaling (an invite that is disabled, full or blocks this client).
var ErrHostRejected = errors.New("host rejected the connection")

// HostError is an error the host reported during the handshake (a wrong
// password, a device it does not admit): retrying does not help.
type HostError struct{ Msg string }

func (e *HostError) Error() string { return "host: " + e.Msg }

// ErrDetached is returned when the user typed the ~. escape.
var ErrDetached = errors.New("detached")

// ErrResumeRejected means the host no longer knows the session this client
// tried to resume (it expired or the share restarted); join afresh.
var ErrResumeRejected = errors.New(proto.ErrResume)

const (
	// pingInterval and deadAfter detect a connection that died without
	// ICE noticing yet (only with hosts that answer pings).
	pingInterval = 5 * time.Second
	deadAfter    = 15 * time.Second
	// reconnectWindow matches the host's resume grace period.
	reconnectWindow = 10 * time.Minute
	attemptTimeout  = 30 * time.Second
	minBackoff      = time.Second
	maxBackoff      = 30 * time.Second
)

// Join connects to a share and attaches the local terminal. It returns the
// remote command's exit code when known.
func Join(ctx context.Context, invite string, opt Options) (int, error) {
	c, err := Dial(ctx, invite, opt)
	if err != nil {
		return 1, err
	}
	defer c.Close()
	opt = c.opt
	opt.Logf("joined %q on %s as %s. Type <Enter> ~ . to detach.", c.Cmd, c.Host, c.Role)
	return c.attachTerminal(ctx)
}

// Conn is an authenticated connection to a host.
type Conn struct {
	opt             Options
	invite          string
	p               *peerConn
	pc              *webrtc.PeerConnection
	dc              *webrtc.DataChannel
	Role, Cmd, Host string
	SAS             string
	Approval        string               // how the host admitted us: proto.Approval* or empty
	Auth            string               // how we authenticated (proto.Auth* from "ready"; empty from older hosts)
	Out             <-chan []byte        // terminal output
	Ctl             <-chan proto.Control // control frames after ready
	Closed, Failed  <-chan struct{}

	// A desktop share (Options.Desktop): Kind is proto.KindDesktop, HostOS
	// the host's GOOS, HasAudio whether it can send its sound. Screen
	// carries the binary screen updates (internal/desktop's wire format)
	// and Sound the audio packets, while the client listens for it.
	Kind     string
	HostOS   string
	HasAudio bool
	Screen   <-chan []byte
	Sound    <-chan []byte

	// Resumed is set on a connection made by Resume when the output
	// continues exactly where the previous connection stopped; otherwise
	// the host replays its whole buffer and the screen should be cleared.
	Resumed bool
	token   []byte // resume token from "ready" (nil: the host cannot resume)
	pos     int64  // output stream position of the first byte on Out
	hasPos  bool
}

// CanResume reports whether the host gave this connection a resume token.
func (c *Conn) CanResume() bool {
	// A desktop has no output stream to position in: the host repaints the
	// whole screen for a resumed client instead.
	return c.token != nil && (c.hasPos || c.Kind == proto.KindDesktop)
}

// Pos is the output stream position after every byte delivered on Out.
func (c *Conn) Pos() int64 { return c.pos + c.p.recv.Load() }

// Resume makes a new connection to the same session, after this one was
// lost, without logging in again. The host sends only the output this
// connection missed when it still has it. c must not be used afterwards
// except to drain Out.
func (c *Conn) Resume(ctx context.Context) (*Conn, error) {
	if !c.CanResume() {
		return nil, errors.New("the host does not support resuming")
	}
	go c.Close()
	return dial(ctx, c.invite, c.opt, &resumeState{token: c.token, pos: c.Pos()})
}

// resumeState is what a reconnecting client presents.
type resumeState struct {
	token []byte
	pos   int64
	noPos bool // the client has no output: replay everything
}

// ResumeToken returns a copy of the current resume token, or nil when the
// host cannot resume this connection. A client that may be stopped before
// it reconnects (a phone app iOS terminates in the background) keeps it, in
// storage only this device can read, and passes it to DialResume.
func (c *Conn) ResumeToken() []byte {
	if !c.CanResume() {
		return nil
	}
	return append([]byte(nil), c.token...)
}

// DialResume resumes a session from a token kept by an earlier connection
// (Conn.ResumeToken). pos is the output position the client still has; nil
// asks the host to replay its whole buffer, for a client that lost its
// screen (Resumed is then false). The token is single use: keep the new
// connection's one instead.
func DialResume(ctx context.Context, invite string, opt Options, token []byte, pos *int64) (*Conn, error) {
	if len(token) != secure.ResumeTokenSize {
		return nil, ErrResumeRejected
	}
	rs := &resumeState{token: append([]byte(nil), token...), noPos: pos == nil}
	if pos != nil {
		rs.pos = *pos
	}
	return dial(ctx, invite, opt, rs)
}

// SetHidden tells the host whether the client is in the background. The
// host then keeps the session resumable for longer after the connection
// drops and does not count missing pings against it, as for a browser tab
// the user switched away from.
func (c *Conn) SetHidden(hidden bool) error {
	return sendCtl(c.dc, proto.Control{T: proto.CtlVisibility, Hidden: hidden})
}

// Ping asks the host for a pong (a Control with T == proto.CtlPong on Ctl),
// so a client can tell a live connection from a dead one at once instead
// of waiting for ICE to notice. Only hosts that resume answer.
func (c *Conn) Ping() error { return sendCtl(c.dc, proto.Control{T: proto.CtlPing}) }

// SendControl sends a control frame, such as remote desktop input
// (proto.CtlPointer, CtlKey, ...) or a frame acknowledgement (CtlAck).
func (c *Conn) SendControl(m proto.Control) error { return sendCtl(c.dc, m) }

// Write sends keystrokes (ignored by the host for view-only clients).
func (c *Conn) Write(b []byte) error { return c.dc.Send(b) }

// Resize reports the local terminal size.
func (c *Conn) Resize(cols, rows int) error {
	return sendCtl(c.dc, proto.Control{T: proto.CtlResize, Cols: cols, Rows: rows})
}

// Close tears the connection down.
func (c *Conn) Close() error {
	c.p.stop()
	return c.pc.Close()
}

func sendCtl(dc *webrtc.DataChannel, c proto.Control) error {
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return dc.SendText(string(b))
}

// Dial performs signaling, the WebRTC connection and the setu handshake.
func Dial(ctx context.Context, invite string, opt Options) (*Conn, error) {
	return dial(ctx, invite, opt, nil)
}

func dial(ctx context.Context, invite string, opt Options, rs *resumeState) (*Conn, error) {
	inv, err := link.Parse(invite)
	if err == nil && inv.Pairing != "" {
		code := inv.Pairing // a pairing link: pair without asking
		opt.PairingCode = func() (string, error) { return code, nil }
	}
	if err != nil {
		return nil, err
	}
	if opt.Logf == nil {
		opt.Logf = func(f string, a ...any) { fmt.Fprintf(os.Stderr, "[setu] "+f+"\n", a...) }
	}
	if opt.Timeout == 0 {
		opt.Timeout = 90 * time.Second
	}
	debugf := func(f string, a ...any) {
		if opt.Verbose {
			opt.Logf(f, a...)
		}
	}

	var pc *peerConn
	sctx, cancel := context.WithTimeout(ctx, opt.Timeout)
	defer cancel()
	if inv.Secret != "" {
		relays := inv.Relays
		if len(opt.Relays) > 0 {
			relays = opt.Relays // chosen by the user, not by the link
		} else {
			for _, r := range relays {
				if err := link.CheckRelay(r); err != nil {
					return nil, fmt.Errorf("this invite names a relay setu will not use: %w (if you trust it, pass it with --relay)", err)
				}
			}
		}
		if len(relays) == 0 {
			relays = nostr.DefaultRelays
		}
		if inv.Host != "" {
			if err := nostr.CheckHostPublic(inv.Host); err != nil {
				return nil, err
			}
		}
		resumeID := ""
		if rs != nil {
			resumeID = secure.ResumeID(rs.token)
		}
		pc, err = signalNostr(sctx, inv.Secret, inv.Host, relays, resumeID, opt.Desktop, opt.Logf, debugf)
	} else {
		if rs != nil {
			return nil, errors.New("a --manual share cannot be resumed")
		}
		pc, err = signalManual(sctx, inv.Offer, opt)
	}
	if err != nil {
		return nil, err
	}
	c, err := handshake(ctx, pc, opt, rs)
	if err != nil {
		pc.stop()
		pc.pc.Close()
		return nil, err
	}
	c.invite = invite
	return c, nil
}

// peerConn is a PeerConnection whose data channel handlers are attached
// before negotiation starts, so no early frame can be missed.
type peerConn struct {
	pc     *webrtc.PeerConnection
	ctl    chan proto.Control
	out    chan []byte
	screen chan []byte // desktop: screen updates
	sound  chan []byte // desktop: audio packets
	opened chan *webrtc.DataChannel
	closed chan struct{}
	failed chan struct{}
	done   chan struct{} // closed when the connection is abandoned
	recv   atomic.Int64  // output bytes received
	once   sync.Once
}

// stop unblocks the data channel handlers of an abandoned connection.
func (p *peerConn) stop() { p.once.Do(func() { close(p.done) }) }

// newPeer uses exactly the ICE servers the host chose. desktop accepts the
// screen and sound channels of a desktop share.
func newPeer(ice []proto.ICEServer, desktop bool, certs ...webrtc.Certificate) (*peerConn, error) {
	pc, err := rtc.NewPeer(ice, certs...)
	if err != nil {
		return nil, err
	}
	p := &peerConn{
		pc:     pc,
		ctl:    make(chan proto.Control, 16),
		out:    make(chan []byte, 256),
		screen: make(chan []byte, 64),
		sound:  make(chan []byte, 32),
		opened: make(chan *webrtc.DataChannel, 1),
		closed: make(chan struct{}),
		failed: make(chan struct{}),
		done:   make(chan struct{}),
	}
	var failOnce, closeOnce sync.Once
	pc.OnDataChannel(func(dc *webrtc.DataChannel) {
		switch {
		case desktop && dc.Label() == proto.ScreenChannelLabel:
			// The host sends a frame only after the last one was
			// acknowledged, so waiting here cannot pile frames up.
			dc.OnMessage(func(m webrtc.DataChannelMessage) {
				if m.IsString {
					return
				}
				select {
				case p.screen <- append([]byte(nil), m.Data...):
				case <-p.done:
				}
			})
			return
		case desktop && dc.Label() == proto.AudioChannelLabel:
			// Sound is real time: a packet the app is too slow for is dropped,
			// never queued.
			dc.OnMessage(func(m webrtc.DataChannelMessage) {
				if m.IsString {
					return
				}
				select {
				case p.sound <- append([]byte(nil), m.Data...):
				default:
				}
			})
			return
		case dc.Label() != proto.DataChannelLabel:
			dc.Close()
			return
		}
		dc.OnClose(func() { closeOnce.Do(func() { close(p.closed) }) })
		dc.OnMessage(func(m webrtc.DataChannelMessage) {
			if m.IsString {
				var c proto.Control
				if json.Unmarshal(m.Data, &c) == nil {
					select {
					case p.ctl <- c:
					case <-p.done:
					}
				}
				return
			}
			select {
			case p.out <- append([]byte(nil), m.Data...):
				p.recv.Add(int64(len(m.Data)))
			case <-p.done:
			}
		})
		dc.OnOpen(func() {
			select {
			case p.opened <- dc:
			default:
			}
		})
	})
	pc.OnConnectionStateChange(func(st webrtc.PeerConnectionState) {
		if st == webrtc.PeerConnectionStateFailed || st == webrtc.PeerConnectionStateClosed {
			failOnce.Do(func() { close(p.failed) })
		}
	})
	return p, nil
}

func signalManual(ctx context.Context, offerCode string, opt Options) (*peerConn, error) {
	var offer proto.Signal
	if err := link.DecodeCode(offerCode, &offer); err != nil {
		return nil, err
	}
	if offer.Type != proto.SigOffer {
		return nil, errors.New("code is not an offer")
	}
	pc, err := newPeer(offer.ICE, opt.Desktop)
	if err != nil {
		return nil, err
	}
	sdp, err := rtc.Answer(ctx, pc.pc, offer.SDP)
	if err != nil {
		pc.pc.Close()
		return nil, err
	}
	code, err := link.EncodeCode(proto.Signal{Type: proto.SigAnswer, SID: offer.SID, SDP: sdp, TS: time.Now().Unix()})
	if err != nil {
		pc.pc.Close()
		return nil, err
	}
	if opt.ShowAnswer != nil {
		opt.ShowAnswer(code)
	}
	return pc, nil
}

func signalNostr(ctx context.Context, secretStr, hostKey string, relays []string, resumeID string, desktop bool, logf, debugf func(string, ...any)) (*peerConn, error) {
	sec, err := secure.ParseSecret(secretStr)
	if err != nil {
		return nil, err
	}
	room, err := secure.NewRoom(sec)
	if err != nil {
		return nil, err
	}
	kp, err := nostr.GenerateKey()
	if err != nil {
		return nil, err
	}
	// The certificate exists before the join request, which commits to it:
	// see secure.SAS.
	cert, fp, err := rtc.NewCertificate()
	if err != nil {
		return nil, err
	}
	pool := nostr.NewPool(ctx, relays, debugf)
	defer pool.Close() // signaling is over once WebRTC is up

	sid := secure.RandomID(8)
	type result struct {
		pc  *peerConn
		err error
	}
	done := make(chan result, 1)
	var once sync.Once
	finish := func(r result) {
		once.Do(func() { done <- r })
	}

	send := func(m proto.Signal) {
		m.TS = time.Now().Unix()
		pt, _ := json.Marshal(m)
		ct, err := room.Seal(pt, secure.SignalAAD(room.ID, kp.Pub, room.ID))
		if err != nil {
			return
		}
		ev := nostr.Event{Kind: nostr.KindSignal, Tags: [][]string{{"p", room.ID}}, Content: ct}
		if kp.Sign(&ev) == nil {
			pool.Publish(ev)
		}
	}

	var gotOffer sync.Once
	var unproven atomic.Bool // an answer did not come from the host the link names
	pool.Subscribe("setu-"+secure.RandomID(4), nostr.Filter{
		Kinds: []int{nostr.KindSignal},
		P:     []string{kp.Pub},
		Since: time.Now().Add(-time.Minute).Unix(),
	}, func(ev nostr.Event) {
		pt, err := room.Open(ev.Content, secure.SignalAAD(room.ID, ev.PubKey, kp.Pub))
		if err != nil {
			return
		}
		var m proto.Signal
		if json.Unmarshal(pt, &m) != nil || m.SID != sid {
			return
		}
		if hostKey != "" && !nostr.VerifyHost(hostKey, room.ID, ev.PubKey, m.HostSig) {
			// Somebody else who holds the link. Keep waiting for the host.
			unproven.Store(true)
			debugf("ignoring an answer that is not from the host named in the invite")
			return
		}
		switch m.Type {
		case proto.SigReject:
			finish(result{err: fmt.Errorf("%w: %s", ErrHostRejected, m.Reason)})
		case proto.SigOffer:
			gotOffer.Do(func() {
				go func() {
					debugf("received offer, answering")
					pc, err := newPeer(m.ICE, desktop, *cert)
					if err != nil {
						finish(result{err: err})
						return
					}
					sdp, err := rtc.Answer(ctx, pc.pc, m.SDP)
					if err != nil {
						pc.pc.Close()
						finish(result{err: err})
						return
					}
					send(proto.Signal{Type: proto.SigAnswer, SID: sid, SDP: sdp})
					// Publish twice: ephemeral events are best effort.
					time.AfterFunc(time.Second, func() { send(proto.Signal{Type: proto.SigAnswer, SID: sid, SDP: sdp}) })
					finish(result{pc: pc})
				}()
			})
		}
	})

	logf("contacting host via %d nostr relay(s)…", len(relays))
	if err := pool.WaitConnected(ctx, 1); err != nil {
		return nil, err
	}
	// Retransmit hello until we get an offer; relays may connect at
	// different times and ephemeral events are not stored.
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	hello := proto.Signal{Type: proto.SigHello, SID: sid, Resume: resumeID, Commit: secure.CommitFingerprint(fp)}
	send(hello)
	for {
		select {
		case r := <-done:
			if r.err == nil {
				// Give the duplicate answer a moment before the pool closes.
				time.Sleep(1200 * time.Millisecond)
			}
			return r.pc, r.err
		case <-ticker.C:
			send(hello)
		case <-ctx.Done():
			if unproven.Load() {
				return nil, fmt.Errorf("%w: %w", ErrUnprovenHost, ctx.Err())
			}
			return nil, fmt.Errorf("host did not answer (is `setu share` running and the link current?): %w", ctx.Err())
		}
	}
}

// handshake waits for the data channel and runs hello -> auth -> ready.
func handshake(ctx context.Context, p *peerConn, opt Options, rs *resumeState) (*Conn, error) {
	ctl, out, closed, opened, failed := p.ctl, p.out, p.closed, p.opened, p.failed
	pc := p.pc
	var dc *webrtc.DataChannel
	select {
	case dc = <-opened:
	case <-failed:
		return nil, errors.New("WebRTC connection failed (both sides behind strict NAT? try --turn on the host)")
	case <-time.After(opt.Timeout):
		return nil, errors.New("timed out establishing the WebRTC connection")
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	localFP, err := secure.Fingerprint(pc.LocalDescription().SDP)
	if err != nil {
		return nil, err
	}
	remoteFP, err := secure.Fingerprint(pc.RemoteDescription().SDP)
	if err != nil {
		return nil, err
	}
	sas := secure.SAS(localFP, remoteFP)

	send := func(c proto.Control) error { return sendCtl(dc, c) }

	// proof answers the hello's password (or pairing code) challenge.
	proof := func(hello proto.Control) ([]byte, error) {
		ask, what := opt.Password, "a password"
		if hello.Secret == proto.SecretPairing {
			what = "a pairing code (run `setu service pair` on the host)"
			if opt.PairingCode != nil {
				ask = opt.PairingCode
			}
		}
		if ask == nil {
			return nil, errors.New("host requires " + what)
		}
		pw, err := ask()
		if err != nil {
			return nil, err
		}
		if hello.Secret == proto.SecretPairing {
			pw = secure.NormalizePairingCode(pw)
		}
		key, err := secure.PasswordKey(pw, hello.Salt, hello.Iter)
		if err != nil {
			return nil, err
		}
		return secure.AuthProof(key, hello.Nonce, localFP, remoteFP), nil
	}
	newAuth := func(hello proto.Control) (proto.Control, error) {
		auth := proto.Control{T: proto.CtlAuth, Client: opt.Info}
		if key := opt.signer(); key != nil {
			sig, err := key.Sign(hello.Nonce, localFP, remoteFP)
			if err != nil {
				return auth, err
			}
			auth.DeviceKey, auth.DeviceSig = key.Public(), sig
		}
		return auth, nil
	}

	// Handshake: hello -> auth -> ready.
	var hello proto.Control
	conn := &Conn{opt: opt, p: p, pc: pc, dc: dc, SAS: sas, Out: out, Ctl: ctl, Closed: closed, Failed: failed,
		Screen: p.screen, Sound: p.sound}
	for conn.Role == "" {
		select {
		case c := <-ctl:
			switch c.T {
			case proto.CtlHello:
				if c.V != proto.Version {
					return nil, fmt.Errorf("protocol version mismatch (host %d, client %d) — update setu", c.V, proto.Version)
				}
				if rs == nil {
					opt.Logf("connected peer-to-peer. Verification code: %s (should match the host)", sas)
				}
				hello = c
				auth, err := newAuth(c)
				if err != nil {
					return nil, err
				}
				switch {
				case rs != nil:
					// The resume token replaces the password proof.
					auth.Resume = rs.token
					if !rs.noPos {
						pos := rs.pos
						auth.Pos = &pos
					}
				case c.Auth == proto.AuthDevice && opt.signer() == nil:
					return nil, errors.New("this host admits only paired devices, and this client has no device key (do not use --no-remember)")
				case c.Auth == proto.AuthPassword && c.DeviceAuth && opt.signer() != nil:
					// Try this device first: a host that remembers it does not
					// need the password again, and asks for it (CtlSecret) if not.
				case c.Auth == proto.AuthPassword:
					if auth.Proof, err = proof(c); err != nil {
						return nil, err
					}
				}
				if err := send(auth); err != nil {
					return nil, err
				}
			case proto.CtlSecret:
				if hello.Nonce == nil || rs != nil {
					return nil, errors.New("host asked for a password out of turn")
				}
				auth, err := newAuth(hello)
				if err != nil {
					return nil, err
				}
				if auth.Proof, err = proof(hello); err != nil {
					return nil, err
				}
				if err := send(auth); err != nil {
					return nil, err
				}
			case proto.CtlReady:
				if c.Kind == proto.KindDesktop && !opt.Desktop {
					return nil, errors.New("this invite shares a remote desktop: open the browser link instead of using setu join")
				}
				conn.Kind, conn.HostOS, conn.HasAudio = c.Kind, c.OS, c.Audio
				conn.Role, conn.Cmd, conn.Host, conn.Approval, conn.Auth = c.Role, c.Cmd, c.Host, c.Approval, c.Auth
				conn.token, conn.Resumed = c.Resume, rs != nil && c.Resumed
				if c.Pos != nil {
					// Every output byte follows "ready", so recv counts from here.
					conn.pos, conn.hasPos = *c.Pos, true
				}
			case proto.CtlError:
				if rs != nil && c.Msg == proto.ErrResume {
					return nil, ErrResumeRejected
				}
				return nil, &HostError{Msg: c.Msg}
			}
		case <-closed:
			return nil, errors.New("host closed the connection")
		case <-failed:
			return nil, errors.New("connection lost")
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	if conn.Approval == proto.ApprovalTrusted {
		opt.Logf("the host recognised this device and approved it automatically")
	}
	switch conn.Auth {
	case proto.AuthDevice:
		opt.Logf("the host remembers this device: no password needed")
	case proto.AuthPairing:
		opt.Logf("this device is now paired with the host: it can join without a code from now on")
	}
	return conn, nil
}

// attachTerminal wires the local terminal to the connection, and to the
// connections that replace it when the network drops and the host lets the
// session be resumed.
func (conn *Conn) attachTerminal(ctx context.Context) (int, error) {
	isTTY := tty.IsTerminal(os.Stdin)
	if isTTY {
		restore, err := tty.MakeRaw(os.Stdin)
		if err == nil {
			defer restore()
		}
		// The remote already sends \r\n; deferred calls run LIFO, so this is
		// undone before the terminal leaves raw mode.
		defer tty.DisableNewlineAutoReturn(os.Stdout)()
	}
	resize := make(chan struct{}, 1)
	stopResize := tty.NotifyResize(resize)
	defer stopResize()

	// Keystrokes go through a channel, so they reach whichever connection
	// is current; keystrokes typed while reconnecting are dropped.
	input := make(chan []byte, 64)
	detached := make(chan struct{})
	go func() {
		var esc tty.Escape
		lastCR := false
		buf := make([]byte, 4096)
		for {
			n, err := os.Stdin.Read(buf)
			if n > 0 {
				fwd, detach := esc.Filter(buf[:n])
				if detach {
					close(detached)
					return
				}
				if !isTTY {
					// Piped input: send Enter the way a terminal does (CR).
					// A Unix PTY maps CR to LF, but a Windows ConPTY only
					// treats CR as Enter, so a bare LF would never submit.
					fwd = pipedNewlines(fwd, &lastCR)
				}
				if len(fwd) > 0 {
					input <- append([]byte(nil), fwd...)
				}
			}
			if err != nil {
				return // stdin closed; keep showing output
			}
		}
	}()

	cur := conn
	defer func() { cur.Close() }()
	for {
		code, err, lost := cur.serve(ctx, input, resize, detached)
		if !lost {
			return code, err
		}
		if cur.opt.NoReconnect || !cur.CanResume() {
			return 1, err
		}
		next, rerr := cur.reconnect(ctx, err, input, detached)
		if next == nil {
			return 1, rerr
		}
		if next.Resumed {
			cur.opt.Logf("reconnected")
		} else {
			os.Stdout.WriteString("\x1b[H\x1b[2J") // the host replays its whole buffer
			cur.opt.Logf("reconnected (some output was lost while disconnected)")
		}
		cur = next
	}
}

// serve runs one connection. lost reports a connection that dropped
// without the session ending, which may be resumed.
func (conn *Conn) serve(ctx context.Context, input <-chan []byte, resize <-chan struct{}, detached <-chan struct{}) (code int, err error, lost bool) {
	role, dc := conn.Role, conn.dc
	out, ctl, closed, failed := conn.Out, conn.Ctl, conn.Closed, conn.Failed
	send := func(c proto.Control) error { return sendCtl(dc, c) }
	sendSize := func() {
		c, r := tty.Size(os.Stdout)
		_ = send(proto.Control{T: proto.CtlResize, Cols: c, Rows: r})
	}
	if role == proto.RoleControl {
		sendSize()
	}
	// Hosts that hand out resume tokens answer pings; others are left alone.
	var tick <-chan time.Time
	if conn.CanResume() {
		t := time.NewTicker(pingInterval)
		defer t.Stop()
		tick = t.C
	}
	lastRx := time.Now()

	for {
		select {
		case b := <-out:
			lastRx = time.Now()
			os.Stdout.Write(b)
		case c := <-ctl:
			lastRx = time.Now()
			switch c.T {
			case proto.CtlExit:
				drain(out)
				code := 0
				if c.Code != nil {
					code = *c.Code
				}
				return code, nil, false
			case proto.CtlError:
				return 1, fmt.Errorf("host: %s", c.Msg), false
			case proto.CtlInfo:
				fmt.Fprintf(os.Stderr, "\r\n[setu] %s\r\n", c.Msg)
			}
		case b := <-input:
			if role == proto.RoleControl {
				_ = dc.Send(b)
			}
		case <-tick:
			if time.Since(lastRx) > deadAfter {
				drain(out)
				return 1, errors.New("connection lost (no response from host)"), true
			}
			_ = send(proto.Control{T: proto.CtlPing})
		case <-resize:
			if role == proto.RoleControl {
				sendSize()
			}
		case <-detached:
			return 0, ErrDetached, false
		case <-closed:
			return conn.ended(errors.New("host closed the connection"))
		case <-failed:
			return conn.ended(errors.New("connection lost"))
		case <-ctx.Done():
			return 1, ctx.Err(), false
		}
	}
}

// ended handles a closed connection: the session is over if the host said
// so (its last frames may still be queued), otherwise the connection was lost.
func (conn *Conn) ended(cause error) (int, error, bool) {
	drain(conn.Out)
	for {
		select {
		case c := <-conn.Ctl:
			switch c.T {
			case proto.CtlExit:
				drain(conn.Out)
				code := 0
				if c.Code != nil {
					code = *c.Code
				}
				return code, nil, false
			case proto.CtlError:
				return 1, fmt.Errorf("host: %s", c.Msg), false
			}
		default:
			return 1, cause, true
		}
	}
}

// reconnect resumes the session after cause, retrying with jittered
// exponential backoff until the host's resume window closes. It returns nil
// and the reason when it gives up.
func (conn *Conn) reconnect(ctx context.Context, cause error, input <-chan []byte, detached <-chan struct{}) (*Conn, error) {
	opt := conn.opt
	opt.Logf("%v; reconnecting… (<Enter> ~ . to give up)", cause)
	deadline := time.Now().Add(reconnectWindow)
	rs := &resumeState{token: conn.token, pos: conn.Pos()}
	go conn.Close()
	type result struct {
		c   *Conn
		err error
	}
	backoff := minBackoff
	for attempt := 1; ; attempt++ {
		actx, cancel := context.WithTimeout(ctx, attemptTimeout)
		ropt := opt
		ropt.Timeout = attemptTimeout
		ropt.Logf = func(string, ...any) {} // keep the screen quiet between attempts
		done := make(chan result, 1)
		go func() {
			c, err := dial(actx, conn.invite, ropt, rs)
			done <- result{c, err}
		}()
		var r result
	wait:
		for {
			select {
			case r = <-done:
				break wait
			case <-input: // not sent: the host may never see it
			case <-detached:
				cancel()
				return nil, ErrDetached
			}
		}
		cancel()
		if r.err == nil {
			r.c.opt = opt
			return r.c, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(r.err, ErrResumeRejected) || errors.Is(r.err, ErrHostRejected) {
			return nil, fmt.Errorf("could not reconnect: %w", r.err)
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("could not reconnect within %s: %w", reconnectWindow, r.err)
		}
		opt.Logf("reconnect attempt %d failed (%v); retrying", attempt, r.err)
		// Full jitter, so many clients of one host do not retry in step.
		sleep := backoff/2 + rand.N(backoff/2+1)
		backoff = min(backoff*2, maxBackoff)
		t := time.NewTimer(sleep)
	pause:
		for {
			select {
			case <-t.C:
				break pause
			case <-input:
			case <-detached:
				t.Stop()
				return nil, ErrDetached
			case <-ctx.Done():
				t.Stop()
				return nil, ctx.Err()
			}
		}
	}
}

func drain(out <-chan []byte) {
	for {
		select {
		case b := <-out:
			os.Stdout.Write(b)
		default:
			return
		}
	}
}

// pipedNewlines converts LF and CRLF line endings to CR. lastCR carries
// across reads so a CRLF split between two reads is not doubled.
func pipedNewlines(in []byte, lastCR *bool) []byte {
	out := make([]byte, 0, len(in))
	for _, c := range in {
		switch {
		case c == '\n' && *lastCR:
			// second half of CRLF: already sent the CR
		case c == '\n':
			out = append(out, '\r')
		default:
			out = append(out, c)
		}
		*lastCR = c == '\r'
	}
	return out
}
