package setukit

import (
	"errors"
	"fmt"

	"github.com/dmdhrumilmistry/setu/internal/secure"
)

// Signer is the app's device key, which it keeps where nothing can read it
// (the Secure Enclave on iOS, StrongBox or the TEE on Android). Hosts
// remember a device by this key, so a phone that proved the password or a
// pairing code once joins without it afterwards.
type Signer interface {
	// PublicKey is the 65-byte uncompressed P-256 public key (X9.63).
	PublicKey() []byte
	// SignTranscript signs SHA-256(transcript) with ECDSA P-256 and returns
	// the raw 64-byte r||s signature (IEEE P1363, CryptoKit's
	// rawRepresentation), not DER. The transcript binds the signature to
	// one connection, so it cannot be replayed.
	SignTranscript(transcript []byte) ([]byte, error)
}

// signer adapts a Signer to client.DeviceSigner, and checks every signature
// before it leaves the phone: a wrong encoding (DER instead of raw) or the
// wrong key would otherwise show up only as a refused login.
type signer struct {
	s   Signer
	pub []byte
}

func newSigner(s Signer) (*signer, error) {
	pub := append([]byte(nil), s.PublicKey()...)
	if err := checkPublicKey(pub); err != nil {
		return nil, err
	}
	return &signer{s: s, pub: pub}, nil
}

func (k *signer) Public() []byte { return k.pub }

func (k *signer) Sign(nonce []byte, fpA, fpB string) ([]byte, error) {
	sig, err := k.s.SignTranscript(secure.DeviceTranscript(nonce, fpA, fpB))
	if err != nil {
		return nil, fmt.Errorf("device key: %w", err)
	}
	if len(sig) != 64 {
		return nil, fmt.Errorf("device key: signature of %d bytes, want 64 (raw r||s, not DER)", len(sig))
	}
	if _, err := secure.VerifyDevice(k.pub, sig, nonce, fpA, fpB); err != nil {
		return nil, errors.New("device key: the signature does not match the public key")
	}
	return append([]byte(nil), sig...), nil
}
