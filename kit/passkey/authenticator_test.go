package passkey

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"math/big"
	"slices"
	"testing"
)

// A software authenticator for tests: a real key pair, and the
// attestationObject, authenticatorData, clientDataJSON and signatures a
// browser would send for it.

// cmap is a CBOR map with its keys in the order given.
type cmap [][2]any

func cborHead(major byte, n uint64) []byte {
	switch {
	case n < 24:
		return []byte{major<<5 | byte(n)}
	case n < 1<<8:
		return []byte{major<<5 | 24, byte(n)}
	case n < 1<<16:
		return binary.BigEndian.AppendUint16([]byte{major<<5 | 25}, uint16(n))
	case n < 1<<32:
		return binary.BigEndian.AppendUint32([]byte{major<<5 | 26}, uint32(n))
	}
	return binary.BigEndian.AppendUint64([]byte{major<<5 | 27}, n)
}

func cborEncode(v any) []byte {
	switch v := v.(type) {
	case int:
		if v < 0 {
			return cborHead(1, uint64(-1-v))
		}
		return cborHead(0, uint64(v))
	case []byte:
		return append(cborHead(2, uint64(len(v))), v...)
	case string:
		return append(cborHead(3, uint64(len(v))), v...)
	case []any:
		out := cborHead(4, uint64(len(v)))
		for _, x := range v {
			out = append(out, cborEncode(x)...)
		}
		return out
	case cmap:
		out := cborHead(5, uint64(len(v)))
		for _, kv := range v {
			out = append(out, cborEncode(kv[0])...)
			out = append(out, cborEncode(kv[1])...)
		}
		return out
	}
	panic("cborEncode: unsupported type")
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

type softKey struct {
	alg    int
	signer crypto.Signer
}

func newSoftKey(t *testing.T, alg int) softKey {
	t.Helper()
	var s crypto.Signer
	var err error
	switch alg {
	case algES256:
		s, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	case algEdDSA:
		_, s, err = ed25519.GenerateKey(rand.Reader)
	case algRS256:
		s, err = rsa.GenerateKey(rand.Reader, 2048)
	default:
		t.Fatalf("no soft key for alg %d", alg)
	}
	if err != nil {
		t.Fatal(err)
	}
	return softKey{alg: alg, signer: s}
}

// cose is the public key as a COSE_Key.
func (k softKey) cose() []byte {
	switch pub := k.signer.Public().(type) {
	case *ecdsa.PublicKey:
		raw, _ := pub.Bytes() // 0x04 | x | y
		return cborEncode(cmap{{1, 2}, {3, -7}, {-1, 1}, {-2, raw[1:33]}, {-3, raw[33:]}})
	case ed25519.PublicKey:
		return cborEncode(cmap{{1, 1}, {3, -8}, {-1, 6}, {-2, []byte(pub)}})
	case *rsa.PublicKey:
		return cborEncode(cmap{{1, 3}, {3, -257}, {-1, pub.N.Bytes()}, {-2, big.NewInt(int64(pub.E)).Bytes()}})
	}
	panic("unreachable")
}

// sign signs data as WebAuthn expects: ECDSA in ASN.1 DER.
func (k softKey) sign(t *testing.T, data []byte) []byte {
	t.Helper()
	var sig []byte
	var err error
	if k.alg == algEdDSA {
		sig, err = k.signer.Sign(rand.Reader, data, crypto.Hash(0))
	} else {
		h := sha256.Sum256(data)
		sig, err = k.signer.Sign(rand.Reader, h[:], crypto.SHA256)
	}
	if err != nil {
		t.Fatal(err)
	}
	return sig
}

// authenticator holds one credential.
type authenticator struct {
	key          softKey
	credentialID []byte
	rpID, origin string
	flags        byte // authenticator data flags for assertions
	counter      uint32
	step         uint32 // counter increment per assertion; 0 for a synced passkey
}

func newAuthenticator(t *testing.T, alg int) *authenticator {
	id := make([]byte, 16)
	_, _ = rand.Read(id)
	return &authenticator{key: newSoftKey(t, alg), credentialID: id, rpID: "localhost",
		origin: "http://localhost:3000", flags: flagUP | flagUV, step: 1}
}

func (a *authenticator) id() string { return b64(a.credentialID) }

func clientDataJSON(typ, challenge, origin string) []byte {
	b, _ := json.Marshal(map[string]any{"type": typ, "challenge": challenge, "origin": origin, "crossOrigin": false})
	return b
}

func (a *authenticator) authData(flags byte, counter uint32, attested bool) []byte {
	h := sha256.Sum256([]byte(a.rpID))
	out := append(h[:], flags)
	out = binary.BigEndian.AppendUint32(out, counter)
	if attested {
		out = append(out, make([]byte, 16)...) // AAGUID
		out = binary.BigEndian.AppendUint16(out, uint16(len(a.credentialID)))
		out = append(out, a.credentialID...)
		out = append(out, a.key.cose()...)
	}
	return out
}

// attestation is what navigator.credentials.create() returns, with
// attestation "none" unless fmt and attStmt say otherwise.
type attestation struct {
	fmt     string
	attStmt func(authData, clientData []byte) cmap
	flags   byte
}

func (a *authenticator) register(challenge string, opt attestation) map[string]any {
	if opt.fmt == "" {
		opt.fmt = "none"
	}
	if opt.flags == 0 {
		opt.flags = flagUP | flagUV | flagAT
	}
	cd := clientDataJSON("webauthn.create", challenge, a.origin)
	ad := a.authData(opt.flags, a.counter, true)
	stmt := cmap{}
	if opt.attStmt != nil {
		stmt = opt.attStmt(ad, cd)
	}
	att := cborEncode(cmap{{"fmt", opt.fmt}, {"attStmt", stmt}, {"authData", ad}})
	return map[string]any{
		"id": a.id(), "rawId": a.id(), "type": "public-key",
		"response": map[string]any{
			"clientDataJSON":    b64(cd),
			"attestationObject": b64(att),
			"transports":        []string{"internal", "hybrid"},
		},
		"authenticatorAttachment": "platform",
		"clientExtensionResults":  map[string]any{},
	}
}

// packedSelf is "packed" self attestation, signed by the credential key.
func (a *authenticator) packedSelf(t *testing.T) func(ad, cd []byte) cmap {
	return func(ad, cd []byte) cmap {
		h := sha256.Sum256(cd)
		return cmap{{"alg", a.key.alg}, {"sig", a.key.sign(t, slices.Concat(ad, h[:]))}}
	}
}

// assert is what navigator.credentials.get() returns for challenge.
func (a *authenticator) assert(t *testing.T, challenge string) map[string]any {
	a.counter += a.step
	cd := clientDataJSON("webauthn.get", challenge, a.origin)
	ad := a.authData(a.flags, a.counter, false)
	h := sha256.Sum256(cd)
	return map[string]any{
		"id": a.id(), "rawId": a.id(), "type": "public-key",
		"response": map[string]any{
			"clientDataJSON":    b64(cd),
			"authenticatorData": b64(ad),
			"signature":         b64(a.key.sign(t, slices.Concat(ad, h[:]))),
			"userHandle":        nil,
		},
		"authenticatorAttachment": "platform",
		"clientExtensionResults":  map[string]any{},
	}
}
