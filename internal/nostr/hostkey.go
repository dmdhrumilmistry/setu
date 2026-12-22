package nostr

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcec/v2/schnorr"
)

// HostKey is a host's identity. Its public half is in the invite link (h=),
// so a client can tell the host from somebody else who holds the same link.
// The link's secret is shared by everyone who has it, and without this any
// of them could answer a join in the host's place and collect a password
// proof to guess against, or a resume token.
//
// The host never publishes with it: it signs, inside the encrypted offer,
// the throwaway key that offer is published with. Relays therefore see
// nothing that ties a host's connections together.
type HostKey struct {
	priv *btcec.PrivateKey
}

// NewHostKey returns a random host key.
func NewHostKey() (*HostKey, error) {
	priv, err := btcec.NewPrivateKey()
	if err != nil {
		return nil, err
	}
	return &HostKey{priv: priv}, nil
}

// ParseHostKey reads a key written by Private.
func ParseHostKey(s string) (*HostKey, error) {
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != 32 {
		return nil, errors.New("host key: want 64 hex digits")
	}
	var n btcec.ModNScalar
	if n.SetByteSlice(b) || n.IsZero() {
		return nil, errors.New("host key: not a valid key")
	}
	priv, _ := btcec.PrivKeyFromBytes(b)
	return &HostKey{priv: priv}, nil
}

// Private returns the key for storage. It is a secret.
func (k *HostKey) Private() string { return hex.EncodeToString(k.priv.Serialize()) }

// Public returns the public half as it appears in links ("" for no key).
func (k *HostKey) Public() string {
	if k == nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(schnorr.SerializePubKey(k.priv.PubKey()))
}

func hostKeyDigest(roomID, eventPub string) [32]byte {
	return sha256.Sum256([]byte("setu/v1/host\n" + roomID + "\n" + eventPub))
}

// Certify signs eventPub, the key the host publishes its answers with in
// the room. A nil key signs nothing.
func (k *HostKey) Certify(roomID, eventPub string) ([]byte, error) {
	if k == nil {
		return nil, nil
	}
	h := hostKeyDigest(roomID, eventPub)
	sig, err := schnorr.Sign(k.priv, h[:])
	if err != nil {
		return nil, err
	}
	return sig.Serialize(), nil
}

// CheckHostPublic reports whether pub (h= in a link) is a host key.
func CheckHostPublic(pub string) error {
	_, err := parseHostPublic(pub)
	return err
}

func parseHostPublic(pub string) (*btcec.PublicKey, error) {
	b, err := base64.RawURLEncoding.DecodeString(pub)
	if err != nil {
		return nil, errors.New("the invite's host key is damaged")
	}
	pk, err := schnorr.ParsePubKey(b)
	if err != nil {
		return nil, errors.New("the invite's host key is damaged")
	}
	return pk, nil
}

// VerifyHost reports whether sig proves that the holder of the host key pub
// publishes with eventPub in the room.
func VerifyHost(pub, roomID, eventPub string, sig []byte) bool {
	pk, err := parseHostPublic(pub)
	if err != nil {
		return false
	}
	s, err := schnorr.ParseSignature(sig)
	if err != nil {
		return false
	}
	h := hostKeyDigest(roomID, eventPub)
	return s.Verify(h[:], pk)
}
