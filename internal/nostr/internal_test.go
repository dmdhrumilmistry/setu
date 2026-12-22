package nostr

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// A relay is not trusted to send only what was asked for.
func TestFilterMatch(t *testing.T) {
	f := Filter{Kinds: []int{KindSignal}, P: []string{"room"}, Since: 100}
	ev := func(kind int, at int64, tags ...[]string) Event { return Event{Kind: kind, CreatedAt: at, Tags: tags} }
	for name, tc := range map[string]struct {
		ev   Event
		want bool
	}{
		"asked for":     {ev(KindSignal, 100, []string{"p", "room"}), true},
		"second tag":    {ev(KindSignal, 101, []string{"e", "x"}, []string{"p", "room"}), true},
		"another room":  {ev(KindSignal, 101, []string{"p", "other"}), false},
		"another kind":  {ev(1, 101, []string{"p", "room"}), false},
		"too old":       {ev(KindSignal, 99, []string{"p", "room"}), false},
		"no tag":        {ev(KindSignal, 101), false},
		"malformed tag": {ev(KindSignal, 101, []string{"p"}), false},
	} {
		if got := f.match(tc.ev); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

func TestSeenIsBounded(t *testing.T) {
	p := &Pool{seen: map[string]time.Time{}}
	start := time.Now()
	for i := range maxSeen {
		p.seen[fmt.Sprint(i)] = start.Add(time.Duration(i) * time.Millisecond)
	}
	p.dropOldestSeen()
	if n := len(p.seen); n == 0 || n > maxSeen/2 {
		t.Fatalf("%d ids left of %d", n, maxSeen)
	}
	if _, ok := p.seen[fmt.Sprint(maxSeen-1)]; !ok {
		t.Error("the newest id was dropped")
	}
	if _, ok := p.seen["0"]; ok {
		t.Error("the oldest id was kept")
	}
}

func TestHostKey(t *testing.T) {
	k, err := ParseHostKey(strings.Repeat("0", 62) + "07")
	if err != nil {
		t.Fatal(err)
	}
	// web/test/crypto.test.mjs checks a signature by the same key.
	if got, want := k.Public(), "XL3wZG5dtOqjmPNl8up6Dj1Bm34DMOOc6Svd7crE-bw"; got != want {
		t.Errorf("public key %s, want %s", got, want)
	}
	sig, err := k.Certify("room", "event-key")
	if err != nil {
		t.Fatal(err)
	}
	other, _ := NewHostKey()
	for name, tc := range map[string]struct {
		pub, room, ev string
		sig           []byte
		want          bool
	}{
		"genuine":      {k.Public(), "room", "event-key", sig, true},
		"another host": {other.Public(), "room", "event-key", sig, false},
		"another room": {k.Public(), "room2", "event-key", sig, false},
		"replayed":     {k.Public(), "room", "attacker-key", sig, false},
		"no signature": {k.Public(), "room", "event-key", nil, false},
		"damaged key":  {"xx", "room", "event-key", sig, false},
	} {
		if got := VerifyHost(tc.pub, tc.room, tc.ev, tc.sig); got != tc.want {
			t.Errorf("%s: %v", name, got)
		}
	}
	if again, err := ParseHostKey(other.Private()); err != nil || again.Public() != other.Public() {
		t.Errorf("round trip: %v", err)
	}
	for _, bad := range []string{"", "00", strings.Repeat("0", 64), strings.Repeat("f", 64), strings.Repeat("g", 64)} {
		if _, err := ParseHostKey(bad); err == nil {
			t.Errorf("ParseHostKey(%q) accepted", bad)
		}
	}
	var none *HostKey
	if sig, err := none.Certify("room", "x"); sig != nil || err != nil || none.Public() != "" {
		t.Error("no key must sign nothing")
	}
}
