// Package setukit is the core of the setu mobile apps, bound to Swift (and
// Kotlin) with gomobile. It joins a shared terminal with the same Go code as
// `setu join` (internal/client): signaling, end-to-end encryption, the
// password, device and pairing proofs, and resuming a dropped session all
// come from there, so the phone app adds no second implementation of
// anything security-relevant. The app supplies the screen, the keyboard,
// storage and a hardware-backed device key (Signer).
//
// Only types gomobile can bind appear in the exported API: strings, []byte,
// ints, bools, pointers to structs of those, and interfaces.
package setukit

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"

	"github.com/dmdhrumilmistry/setu/internal/link"
	"github.com/dmdhrumilmistry/setu/internal/proto"
	"github.com/dmdhrumilmistry/setu/internal/secure"
)

// ProtocolVersion is the setu wire protocol this core speaks.
func ProtocolVersion() int { return proto.Version }

// Invite is a checked invite link.
type Invite struct {
	// Link is the invite to keep: the secret and relays, without a pairing
	// code (one is single use, so it is worth nothing once used).
	Link string
	// ShareID identifies the share without revealing its secret (the public
	// signaling room), so the app can tell two saved links for the same
	// share apart from different shares.
	ShareID string
	// HasPairing means the link carries a one-time pairing code: the first
	// connection pairs this device without asking for one.
	HasPairing bool
	// Relays is the comma-separated relay override, empty for the defaults.
	Relays string
}

// ParseInvite checks an invite link (or bare "#k=..." fragment) the user
// pasted or scanned. Copy/paste (--manual) offers are refused: they need
// the host to paste an answer back and cannot be resumed.
func ParseInvite(s string) (*Invite, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, errors.New("paste or scan a setu invite link")
	}
	inv, err := link.Parse(s)
	if err != nil {
		return nil, fmt.Errorf("not a setu invite link: %w", err)
	}
	if inv.Secret == "" {
		if inv.Offer != "" {
			return nil, errors.New("this is a copy/paste (--manual) code, which the app does not support: share without --manual to get an invite link")
		}
		return nil, errors.New("this link has no invite secret")
	}
	sec, err := secure.ParseSecret(inv.Secret)
	if err != nil {
		return nil, fmt.Errorf("the invite secret is damaged: %w", err)
	}
	for _, r := range inv.Relays {
		if err := checkRelay(r); err != nil {
			return nil, err
		}
	}
	room, err := secure.NewRoom(sec)
	if err != nil {
		return nil, err
	}
	return &Invite{
		Link:       link.Build(link.DefaultWebURL, link.Invite{Secret: inv.Secret, Relays: inv.Relays}),
		ShareID:    room.ID,
		HasPairing: inv.Pairing != "",
		Relays:     strings.Join(inv.Relays, ","),
	}, nil
}

// DeviceFingerprint is how hosts name a device key ("3f2a-91c0-..."), for
// `setu share --trust-device` and `setu service device`. pub is the
// 65-byte uncompressed P-256 public key.
func DeviceFingerprint(pub []byte) (string, error) {
	if err := checkPublicKey(pub); err != nil {
		return "", err
	}
	return secure.DeviceFingerprint(pub), nil
}

func checkPublicKey(pub []byte) error {
	if _, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), pub); err != nil {
		return fmt.Errorf("device key: want a 65-byte uncompressed P-256 public key: %w", err)
	}
	return nil
}

// checkRelay accepts wss:// relays. Signaling is end-to-end encrypted, but
// TLS to the relay is what keeps the network from seeing whose events the
// phone fetches, so plain ws:// is accepted only on this device's loopback
// (a relay for development, or the tests').
func checkRelay(r string) error {
	u, err := url.Parse(r)
	if err != nil || u.Host == "" || u.User != nil {
		return fmt.Errorf("relay %q is not a relay address", r)
	}
	switch u.Scheme {
	case "wss":
		return nil
	case "ws":
		h := u.Hostname()
		if ip := net.ParseIP(h); h == "localhost" || (ip != nil && ip.IsLoopback()) {
			return nil
		}
	}
	return fmt.Errorf("relay %q is not a wss:// address", r)
}
