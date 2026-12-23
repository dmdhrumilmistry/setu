package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"

	"github.com/dmdhrumilmistry/setu/internal/client"
	"github.com/dmdhrumilmistry/setu/internal/host"
	"github.com/dmdhrumilmistry/setu/internal/link"
	"github.com/dmdhrumilmistry/setu/internal/nostr"
	"github.com/dmdhrumilmistry/setu/internal/nostr/relaytest"
	"github.com/dmdhrumilmistry/setu/internal/proto"
	"github.com/dmdhrumilmistry/setu/internal/rtc"
	"github.com/dmdhrumilmistry/setu/internal/secure"
)

// startSession is startHost for tests that also act on the host's side.
func startSession(t *testing.T, ctx context.Context, relay string, mod func(*host.Config)) (*host.Session, string) {
	t.Helper()
	cs, _ := secure.NewSecret()
	cfg := host.Config{Command: echoCommand(), ControlSecret: &cs, Relays: []string{relay}, ICE: []proto.ICEServer{}, MaxClients: 3, Log: newTlog(t)}
	mod(&cfg)
	s, err := host.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	runHost(t, ctx, s)
	time.Sleep(300 * time.Millisecond)
	return s, link.Build("", link.Invite{Secret: cfg.ControlSecret.String(), Relays: []string{relay}, Host: cfg.HostKey.Public()})
}

// heldJoin starts a join that stops at the password prompt until gate is
// closed, and returns once it is there.
func heldJoin(t *testing.T, ctx context.Context, inv, password string, gate chan struct{}) chan error {
	t.Helper()
	at, res := make(chan struct{}), make(chan error, 1)
	go func() {
		c, err := client.Dial(ctx, inv, client.Options{Timeout: 40 * time.Second, Logf: t.Logf, Password: func() (string, error) {
			close(at)
			<-gate
			return password, nil
		}})
		if err == nil {
			t.Cleanup(func() { _ = c.Close() })
		}
		res <- err
	}()
	select {
	case <-at:
	case err := <-res:
		t.Fatalf("the join ended before the password prompt: %v", err)
	}
	return res
}

func refusedWith(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatal("the client was admitted")
	}
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("got %q, want %q", err, want)
	}
}

// Everyone who has a link can answer joins made with it. A client must only
// answer the host the link names, before it proves the password to anyone.
func TestHostKey(t *testing.T) {
	t.Parallel()
	r := relaytest.New()
	defer r.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	key, err := nostr.NewHostKey()
	if err != nil {
		t.Fatal(err)
	}
	other, err := nostr.NewHostKey()
	if err != nil {
		t.Fatal(err)
	}
	cs, _ := secure.NewSecret()
	start := func(k *nostr.HostKey) {
		s, err := host.New(host.Config{Command: echoCommand(), ControlSecret: &cs, Relays: []string{r.URL()}, ICE: []proto.ICEServer{},
			MaxClients: 1, Password: "correct horse", HostKey: k, Log: newTlog(t)})
		if err != nil {
			t.Fatal(err)
		}
		runHost(t, ctx, s)
		time.Sleep(300 * time.Millisecond)
	}
	inv := link.Build("", link.Invite{Secret: cs.String(), Relays: []string{r.URL()}, Host: key.Public()})
	asked := false
	join := func(timeout time.Duration) (*client.Conn, error) {
		return client.Dial(ctx, inv, client.Options{Timeout: timeout, Logf: t.Logf, Password: func() (string, error) {
			asked = true
			return "correct horse", nil
		}})
	}

	start(other) // another holder of the link, with a key of its own
	start(nil)   // and one that proves nothing
	c, err := join(5 * time.Second)
	if err == nil {
		c.Close()
		t.Fatal("joined a host the link does not name")
	}
	if !errors.Is(err, client.ErrUnprovenHost) {
		t.Errorf("the error does not say that somebody else answered: %v", err)
	}
	if asked {
		t.Fatal("a password proof was made for a host the link does not name")
	}

	start(key)
	c, err = join(30 * time.Second)
	if err != nil {
		t.Fatalf("the real host, next to the others: %v", err)
	}
	defer c.Close()
	waitFor(t, c, "READY")

	// Links from before host keys still work.
	old := link.Build("", link.Invite{Secret: cs.String(), Relays: []string{r.URL()}})
	if strings.Contains(old, "h=") {
		t.Fatal("link without a host key names one")
	}
}

// A handshake that began while the invite was open must not finish after it
// was used up, paused, expired or locked.
func TestInviteClosedDuringHandshake(t *testing.T) {
	const pw = "s3cret-pass"
	for _, tc := range []struct {
		name string
		mod  func(*host.Config)
		shut func(*testing.T, context.Context, *host.Session, string)
		want string
	}{
		{"once", func(c *host.Config) { c.Once = true }, func(t *testing.T, ctx context.Context, _ *host.Session, inv string) {
			c, err := dial(t, ctx, inv, pw)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = c.Close() })
		}, "no longer valid"},
		{"paused", nil, func(_ *testing.T, _ context.Context, s *host.Session, _ string) { s.Pause(true) }, "paused"},
		{"expired", func(c *host.Config) { c.Expire = 3 * time.Second }, func(t *testing.T, _ context.Context, s *host.Session, _ string) {
			for end := time.Now().Add(15 * time.Second); s.Status().Accepting; time.Sleep(50 * time.Millisecond) {
				if time.Now().After(end) {
					t.Fatal("the invite did not expire")
				}
			}
		}, "no longer valid"},
		{"locked", nil, func(t *testing.T, ctx context.Context, s *host.Session, inv string) {
			for i := 0; i < 5; i++ {
				_, _ = dial(t, ctx, inv, "wrong-password")
			}
			if s.Status().LockedUntil.IsZero() {
				t.Fatal("the host did not lock")
			}
		}, "locked"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := relaytest.New()
			defer r.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			defer cancel()
			s, inv := startSession(t, ctx, r.URL(), func(c *host.Config) {
				c.Password = pw
				if tc.mod != nil {
					tc.mod(c)
				}
			})
			gate := make(chan struct{})
			res := heldJoin(t, ctx, inv, pw, gate)
			tc.shut(t, ctx, s, inv)
			before := len(s.Status().Clients)
			close(gate)
			refusedWith(t, <-res, tc.want)
			if n := len(s.Status().Clients); n != before {
				t.Fatalf("%d clients, want %d", n, before)
			}
		})
	}
}

// Dropping and resuming must not get more clients in than MaxClients, but a
// client replacing its own dead connection needs no free slot.
func TestResumeHonoursMaxClients(t *testing.T) {
	t.Parallel()
	r := relaytest.New()
	defer r.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	s, inv := startSession(t, ctx, r.URL(), func(c *host.Config) { c.MaxClients = 1 })
	opt := client.Options{Timeout: 30 * time.Second, Logf: t.Logf, NoReconnect: true}
	first, err := client.Dial(ctx, inv, opt)
	if err != nil {
		t.Fatal(err)
	}
	again, err := client.DialResume(ctx, inv, opt, first.ResumeToken(), nil)
	if err != nil {
		t.Fatalf("resuming while the old connection still holds the only slot: %v", err)
	}
	token := again.ResumeToken()
	again.Close()
	noClients(t, s)
	second, err := client.Dial(ctx, inv, opt)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	_, err = client.DialResume(ctx, inv, opt, token, nil)
	refusedWith(t, err, "session full")
}

func noClients(t *testing.T, s *host.Session) {
	t.Helper()
	for end := time.Now().Add(15 * time.Second); len(s.Status().Clients) > 0; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the client is still connected")
		}
	}
}

// "Disconnect everyone" and "disconnect this person" also reach somebody
// whose connection dropped a moment ago and could still resume.
func TestDisconnectReachesDroppedClients(t *testing.T) {
	t.Parallel()
	r := relaytest.New()
	defer r.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	alice, _ := secure.NewSecret()
	s, shared := startSession(t, ctx, r.URL(), func(c *host.Config) {
		c.Keys = []host.Key{{Name: "alice", Role: proto.RoleControl, Secret: alice}}
	})
	personal := link.Build("", link.Invite{Secret: alice.String(), Relays: []string{r.URL()}})
	opt := client.Options{Timeout: 30 * time.Second, Logf: t.Logf, NoReconnect: true}
	dropped := func(inv string) []byte {
		c, err := client.Dial(ctx, inv, opt)
		if err != nil {
			t.Fatal(err)
		}
		token := c.ResumeToken()
		c.Close()
		noClients(t, s)
		return token
	}

	a, b := dropped(personal), dropped(shared)
	s.DisconnectPerson("alice", "test")
	if _, err := client.DialResume(ctx, personal, opt, a, nil); err == nil {
		t.Fatal("alice resumed after being disconnected")
	}
	c, err := client.DialResume(ctx, shared, opt, b, nil)
	if err != nil {
		t.Fatalf("someone else could not resume: %v", err)
	}
	b = c.ResumeToken()
	c.Close()
	noClients(t, s)
	s.DisconnectAll("test")
	if _, err := client.DialResume(ctx, shared, opt, b, nil); err == nil {
		t.Fatal("resumed after everyone was disconnected")
	}
}

// Removing a device ends its access on password profiles too, not only on
// profiles that admit paired devices alone.
func TestRemovedDeviceOnPasswordProfile(t *testing.T) {
	t.Parallel()
	r := relaytest.New()
	defer r.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	store := &pairStore{known: map[string]string{}}
	ctl, _ := startHost(t, ctx, r.URL(), func(c *host.Config) { c.Password, c.Devices, c.Profile = "s3cret-pass", store, "x" })
	phone, _ := secure.NewDeviceKey()
	asked := 0
	c, err := dialSecret(ctx, t, ctl, phone, "s3cret-pass", &asked)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	waitFor(t, c, "READY")
	token := c.ResumeToken()
	store.forget(phone.Fingerprint())
	closedWithin(t, c, "a removed device")
	opt := client.Options{Timeout: 30 * time.Second, Logf: t.Logf, DeviceKey: phone, NoReconnect: true}
	if _, err := client.DialResume(ctx, ctl, opt, token, nil); err == nil {
		t.Fatal("a removed device resumed without the password")
	}
}

// rawJoin sends a join request with the given commitment and answers the
// offer with a certificate of its own. It reports whether the data channel
// opened within wait.
func rawJoin(t *testing.T, ctx context.Context, relay string, sec secure.Secret, commit func(fp string) string, wait time.Duration) bool {
	t.Helper()
	room, err := secure.NewRoom(sec)
	if err != nil {
		t.Fatal(err)
	}
	kp, err := nostr.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	cert, fp, err := rtc.NewCertificate()
	if err != nil {
		t.Fatal(err)
	}
	pc, err := rtc.NewPeer(nil, *cert)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pc.Close() })
	open := make(chan struct{})
	var once sync.Once
	pc.OnDataChannel(func(dc *webrtc.DataChannel) { dc.OnOpen(func() { once.Do(func() { close(open) }) }) })

	pool := nostr.NewPool(ctx, []string{relay}, t.Logf)
	t.Cleanup(pool.Close)
	sid := secure.RandomID(8)
	send := func(m proto.Signal) {
		m.TS = time.Now().Unix()
		pt, _ := json.Marshal(m)
		ct, err := room.Seal(pt, secure.SignalAAD(room.ID, kp.Pub, room.ID))
		ev := nostr.Event{Kind: nostr.KindSignal, Tags: [][]string{{"p", room.ID}}, Content: ct}
		if err != nil || kp.Sign(&ev) != nil {
			t.Error("cannot send")
			return
		}
		pool.Publish(ev)
	}
	offers := make(chan string, 1)
	pool.Subscribe("raw", nostr.Filter{Kinds: []int{nostr.KindSignal}, P: []string{kp.Pub}, Since: time.Now().Add(-time.Minute).Unix()}, func(ev nostr.Event) {
		var m proto.Signal
		if pt, err := room.Open(ev.Content, secure.SignalAAD(room.ID, ev.PubKey, kp.Pub)); err == nil && json.Unmarshal(pt, &m) == nil && m.Type == proto.SigOffer {
			select {
			case offers <- m.SDP:
			default:
			}
		}
	})
	if err := pool.WaitConnected(ctx, 1); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond) // let the subscription reach the relay
	var offer string
	for end := time.Now().Add(20 * time.Second); offer == ""; {
		send(proto.Signal{Type: proto.SigHello, SID: sid, Commit: commit(fp)}) // the host rate-limits these
		select {
		case offer = <-offers:
		case <-time.After(2 * time.Second):
			if time.Now().After(end) {
				t.Fatal("no offer")
			}
		}
	}
	sdp, err := rtc.Answer(ctx, pc, offer)
	if err != nil {
		t.Fatal(err)
	}
	send(proto.Signal{Type: proto.SigAnswer, SID: sid, SDP: sdp})
	select {
	case <-open:
		return true
	case <-time.After(wait):
		return false
	}
}

// The commitment is what stops someone in the middle from trying
// certificates until both verification codes agree.
func TestCertificateCommitment(t *testing.T) {
	t.Parallel()
	r := relaytest.New()
	defer r.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cs, _ := secure.NewSecret()
	startSession(t, ctx, r.URL(), func(c *host.Config) { c.ControlSecret = &cs })
	if !rawJoin(t, ctx, r.URL(), cs, secure.CommitFingerprint, 20*time.Second) {
		t.Fatal("an honest commitment was refused")
	}
	if rawJoin(t, ctx, r.URL(), cs, func(string) string { return secure.CommitFingerprint("sha-256 AA:BB") }, 5*time.Second) {
		t.Fatal("a certificate that was not committed to was accepted")
	}
	// Clients from before the commitment can still join.
	if !rawJoin(t, ctx, r.URL(), cs, func(string) string { return "" }, 20*time.Second) {
		t.Fatal("a client without a commitment was refused")
	}
}

// A client that gives up while the host reads the approval prompt never got
// in, so it must not use up a --once invite.
func TestOnceSurvivesClientThatNeverGotIn(t *testing.T) {
	t.Parallel()
	r := relaytest.New()
	defer r.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	asked := make(chan struct{}, 4)
	answer := make(chan struct{})
	var prompts atomic.Int32
	s, inv := startSession(t, ctx, r.URL(), func(c *host.Config) {
		c.Once, c.Approve = true, true
		c.Ask = func(time.Duration) (byte, bool) {
			first := prompts.Add(1) == 1
			asked <- struct{}{}
			if first {
				<-answer
			}
			return 'y', true
		}
	})
	dctx, drop := context.WithCancel(ctx)
	go func() { _, _ = client.Dial(dctx, inv, client.Options{Timeout: 30 * time.Second, Logf: t.Logf}) }()
	<-asked
	drop()
	for end := time.Now().Add(60 * time.Second); s.Status().Pending > 0; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the host never noticed that the client left")
		}
	}
	close(answer)
	time.Sleep(300 * time.Millisecond)
	c, err := client.Dial(ctx, inv, client.Options{Timeout: 30 * time.Second, Logf: t.Logf})
	if err != nil {
		t.Fatalf("nobody got in, but the invite is used up: %v", err)
	}
	defer c.Close()
	waitFor(t, c, "READY")
}

// A device that opens a second link of a share with a password was not
// removed: its first session stays and can resume.
func TestTwoLinksOneDevice(t *testing.T) {
	t.Parallel()
	r := relaytest.New()
	defer r.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	ctl, view := startHost(t, ctx, r.URL(), func(c *host.Config) { c.Password, c.MaxClients = "s3cret-pass", 3 })
	phone, _ := secure.NewDeviceKey()
	asked := 0
	c, err := dialSecret(ctx, t, ctl, phone, "s3cret-pass", &asked)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	waitFor(t, c, "READY")
	v, err := dialSecret(ctx, t, view, phone, "s3cret-pass", &asked)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	select { // removed devices are looked for every 10 seconds
	case <-c.Closed:
		t.Fatal("the control session was cut because its device opened the view link")
	case <-time.After(12 * time.Second):
	}
	token := c.ResumeToken()
	c.Close()
	again, err := client.DialResume(ctx, ctl, client.Options{Timeout: 30 * time.Second, Logf: t.Logf, DeviceKey: phone, NoReconnect: true}, token, nil)
	if err != nil {
		t.Fatalf("the control session cannot resume: %v", err)
	}
	again.Close()
}

// Relays do not store signaling events, so an offer can get lost. The client
// keeps asking; the host must answer again.
func TestLostOfferIsSentAgain(t *testing.T) {
	t.Parallel()
	r := relaytest.New()
	defer r.Close()
	cs, _ := secure.NewSecret()
	room, err := secure.NewRoom(cs)
	if err != nil {
		t.Fatal(err)
	}
	var lost atomic.Bool
	r.Drop = func(ev nostr.Event) bool { return ev.TagValue("p") != room.ID && lost.CompareAndSwap(false, true) }
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	_, inv := startSession(t, ctx, r.URL(), func(c *host.Config) { c.ControlSecret = &cs })
	c, err := client.Dial(ctx, inv, client.Options{Timeout: 20 * time.Second, Logf: t.Logf})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if !lost.Load() {
		t.Fatal("no offer was lost: the test proves nothing")
	}
	waitFor(t, c, "READY")
}
