package host

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/dmdhrumilmistry/setu/internal/audit"
	"github.com/dmdhrumilmistry/setu/internal/history"
	"github.com/dmdhrumilmistry/setu/internal/nostr"
	"github.com/dmdhrumilmistry/setu/internal/proto"
	"github.com/dmdhrumilmistry/setu/internal/secure"
)

const (
	maxClockSkew  = 2 * time.Minute
	helloInterval = 300 * time.Millisecond
)

type roomRole struct {
	room *secure.Room
	sig  []byte // the host key's signature over our publishing key (nil: no host key)
	role string
	name string // personal key name; empty for the shared links
}

type nostrSignaler struct {
	s     *Session
	pool  *nostr.Pool
	kp    *nostr.Keypair
	rooms map[string]roomRole

	mu        sync.Mutex
	pending   map[string]*pendingJoin // sid -> join
	seen      map[string]time.Time    // sid -> first seen (replay guard)
	lastHello time.Time
}

type pendingJoin struct {
	peer      *peer
	clientPub string
	room      roomRole
	offer     proto.Signal // sent again while the client keeps asking
	sent      time.Time
	resent    int
}

// A client repeats its hello every 2 seconds until it has the offer.
const (
	offerResendInterval = 1500 * time.Millisecond
	maxOfferResends     = 10
)

// serveNostr listens for encrypted join requests on public nostr relays.
func (s *Session) serveNostr(ctx context.Context) error {
	kp, err := nostr.GenerateKey()
	if err != nil {
		return err
	}
	ns := &nostrSignaler{s: s, kp: kp, rooms: map[string]roomRole{}, pending: map[string]*pendingJoin{}, seen: map[string]time.Time{}}
	add := func(sec *secure.Secret, role, name string) error {
		if sec == nil {
			return nil
		}
		r, err := secure.NewRoom(*sec)
		if err != nil {
			return err
		}
		if _, dup := ns.rooms[r.ID]; dup {
			return errors.New("the same invite key is configured twice")
		}
		sig, err := s.cfg.HostKey.Certify(r.ID, kp.Pub)
		if err != nil {
			return err
		}
		ns.rooms[r.ID] = roomRole{room: r, sig: sig, role: role, name: name}
		return nil
	}
	if err := add(s.cfg.ControlSecret, proto.RoleControl, ""); err != nil {
		return err
	}
	if err := add(s.cfg.ViewSecret, proto.RoleView, ""); err != nil {
		return err
	}
	for i := range s.cfg.Keys {
		k := &s.cfg.Keys[i]
		if err := add(&k.Secret, k.Role, k.Name); err != nil {
			return err
		}
	}
	ids := make([]string, 0, len(ns.rooms))
	for id := range ns.rooms {
		ids = append(ids, id)
	}

	ns.pool = nostr.NewPool(ctx, s.cfg.Relays, s.debugf)
	defer ns.pool.Close()
	ns.pool.Subscribe("setu-"+secure.RandomID(4), nostr.Filter{
		Kinds: []int{nostr.KindSignal},
		P:     ids,
		Since: time.Now().Add(-maxClockSkew).Unix(),
	}, func(ev nostr.Event) { ns.handle(ctx, ev) })

	wctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	err = ns.pool.WaitConnected(wctx, 1)
	cancel()
	if err != nil && ctx.Err() == nil {
		s.logf("WARNING: no nostr relay reachable yet (%v); still retrying in the background", err)
	} else if ctx.Err() == nil {
		s.debugf("connected to %d relay(s)", ns.pool.Connected())
	}

	gc := time.NewTicker(time.Minute)
	defer gc.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-gc.C:
			ns.mu.Lock()
			for sid, at := range ns.seen {
				if time.Since(at) > 2*maxClockSkew {
					delete(ns.seen, sid)
				}
			}
			ns.mu.Unlock()
		}
	}
}

// handle runs on the relay's read loop, so a relay that floods the room
// only slows itself down. The slow part of answering a join request runs in
// its own goroutine, after onHello's rate limit.
func (ns *nostrSignaler) handle(ctx context.Context, ev nostr.Event) {
	rr, ok := ns.rooms[ev.TagValue("p")]
	if !ok || ev.Kind != nostr.KindSignal {
		return
	}
	pt, err := rr.room.Open(ev.Content, secure.SignalAAD(rr.room.ID, ev.PubKey, rr.room.ID))
	if err != nil {
		return // not for us / tampered: ignore silently
	}
	var m proto.Signal
	if json.Unmarshal(pt, &m) != nil || m.SID == "" || len(m.SID) > 64 || len(m.Resume) > 64 || len(m.Commit) > 64 {
		return
	}
	if d := time.Since(time.Unix(m.TS, 0)); d > maxClockSkew || d < -maxClockSkew {
		ns.s.debugf("dropping stale %s (clock skew %s)", m.Type, d)
		return
	}
	switch m.Type {
	case proto.SigHello:
		ns.onHello(ctx, ev, rr, m)
	case proto.SigAnswer:
		ns.onAnswer(ev, m)
	}
}

func (ns *nostrSignaler) onHello(ctx context.Context, ev nostr.Event, rr roomRole, m proto.Signal) {
	key := ev.PubKey + "/" + m.SID
	ns.mu.Lock()
	if _, dup := ns.seen[key]; dup {
		// A retransmission or a replay: no second connection. While the
		// client has not answered, its offer may have been lost (relays do
		// not store these events), so send it again.
		var offer *proto.Signal
		if pj := ns.pending[m.SID]; pj != nil && pj.clientPub == ev.PubKey && pj.resent < maxOfferResends && time.Since(pj.sent) >= offerResendInterval {
			pj.resent++
			pj.sent = time.Now()
			offer = &pj.offer
		}
		ns.mu.Unlock()
		if offer != nil {
			go ns.reply(ev.PubKey, rr, *offer)
		}
		return
	}
	if time.Since(ns.lastHello) < helloInterval {
		ns.mu.Unlock()
		return // rate limited; the client retransmits
	}
	ns.seen[key] = time.Now()
	ns.lastHello = time.Now()
	ns.mu.Unlock()
	go ns.answerHello(ctx, ev, rr, m)
}

// answerHello creates the peer for a join request and sends it an offer.
func (ns *nostrSignaler) answerHello(ctx context.Context, ev nostr.Event, rr roomRole, m proto.Signal) {
	p, err := ns.s.newPeer(rr.role, "nostr", rr.name, m.Resume)
	if err == nil {
		p.mu.Lock()
		p.commit = m.Commit
		p.mu.Unlock()
	}
	if err != nil {
		ns.reply(ev.PubKey, rr, proto.Signal{Type: proto.SigReject, SID: m.SID, Reason: err.Error()})
		who := audit.Client{Role: rr.role, Via: "nostr", KeyName: rr.name}
		ns.s.audit.ClientRejected(who, err.Error())
		ns.s.event(history.Event{Kind: history.Rejected, Name: who.ActorName(), Role: rr.role, Reason: err.Error()})
		ns.s.logf("rejected a join request from %s: %v", who.ActorName(), err)
		return
	}
	ns.s.debugf("client #%d: join request (role=%s)", p.id, rr.role)
	sdp, err := p.offer(ctx)
	if err != nil {
		p.close("offer failed: " + err.Error())
		return
	}
	offer := proto.Signal{Type: proto.SigOffer, SID: m.SID, SDP: sdp, ICE: ns.s.cfg.ICE}
	ns.mu.Lock()
	ns.pending[m.SID] = &pendingJoin{peer: p, clientPub: ev.PubKey, room: rr, offer: offer, sent: time.Now()}
	ns.mu.Unlock()
	p.addCloseHook(func() {
		ns.mu.Lock()
		delete(ns.pending, m.SID)
		ns.mu.Unlock()
	})
	ns.reply(ev.PubKey, rr, offer)
}

func (ns *nostrSignaler) onAnswer(ev nostr.Event, m proto.Signal) {
	ns.mu.Lock()
	pj := ns.pending[m.SID]
	if pj == nil || pj.clientPub != ev.PubKey {
		ns.mu.Unlock()
		return
	}
	delete(ns.pending, m.SID)
	ns.mu.Unlock()
	if err := pj.peer.acceptAnswer(m.SDP); err != nil {
		pj.peer.close("bad answer: " + err.Error())
	}
}

func (ns *nostrSignaler) reply(to string, rr roomRole, m proto.Signal) {
	m.TS, m.HostSig = time.Now().Unix(), rr.sig
	pt, err := json.Marshal(m)
	if err != nil {
		return
	}
	ct, err := rr.room.Seal(pt, secure.SignalAAD(rr.room.ID, ns.kp.Pub, to))
	if err != nil {
		return
	}
	ev := nostr.Event{Kind: nostr.KindSignal, Tags: [][]string{{"p", to}}, Content: ct}
	if err := ns.kp.Sign(&ev); err != nil {
		return
	}
	if n := ns.pool.Publish(ev); n == 0 {
		ns.s.logf("WARNING: could not publish %s: no relay connected", m.Type)
	}
}
