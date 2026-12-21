package passkey

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	_ "crypto/sha256" // registers SHA-256 for crypto.Hash
	_ "crypto/sha512" // registers SHA-384 and SHA-512
	"errors"
	"fmt"
	"math/big"
)

// COSE algorithm identifiers (RFC 9053, IANA COSE registry) the server
// verifies.
const (
	algES256 = -7
	algEdDSA = -8
	algES384 = -35
	algES512 = -36
	algPS256 = -37
	algPS384 = -38
	algPS512 = -39
	algRS256 = -257
	algRS384 = -258
	algRS512 = -259
)

// pubKeyCredParams offers the algorithms @simplewebauthn/server offers by
// default, in its order: Ed25519, P-256, RSA.
var offeredAlgorithms = []int{algEdDSA, algES256, algRS256}

// supportedAlgorithms are the ones a credential may use.
var supportedAlgorithms = map[int64]bool{
	algES256: true, algEdDSA: true, algES384: true, algES512: true,
	algPS256: true, algPS384: true, algPS512: true,
	algRS256: true, algRS384: true, algRS512: true,
}

// COSE key parameters.
const (
	coseKty = 1
	coseAlg = 3
	coseCrv = -1 // EC2/OKP curve; RSA n
	coseX   = -2 // EC2/OKP x; RSA e
	coseY   = -3 // EC2 y

	ktyOKP = 1
	ktyEC2 = 2
	ktyRSA = 3
)

// coseKey is a decoded credential public key.
type coseKey struct {
	alg int64
	pub crypto.PublicKey // *ecdsa.PublicKey, ed25519.PublicKey or *rsa.PublicKey
}

func intParam(m map[any]any, label int64) (int64, bool) {
	v, ok := m[label].(int64)
	return v, ok
}

func bytesParam(m map[any]any, label int64) ([]byte, bool) {
	v, ok := m[label].([]byte)
	return v, ok && len(v) > 0
}

// parseCOSEKey decodes a COSE_Key (RFC 9052 section 7).
func parseCOSEKey(raw []byte) (coseKey, error) {
	v, err := cborDecode(raw)
	if err != nil {
		return coseKey{}, fmt.Errorf("credential public key: %w", err)
	}
	return coseKeyFromMap(v)
}

func coseKeyFromMap(v any) (coseKey, error) {
	m, ok := v.(map[any]any)
	if !ok {
		return coseKey{}, errors.New("credential public key is not a CBOR map")
	}
	alg, ok := intParam(m, coseAlg)
	if !ok {
		return coseKey{}, errors.New("Credential public key was missing numeric alg")
	}
	kty, ok := intParam(m, coseKty)
	if !ok {
		return coseKey{}, errors.New("Credential public key was missing numeric kty")
	}
	key := coseKey{alg: alg}
	switch kty {
	case ktyEC2:
		crv, _ := intParam(m, coseCrv)
		x, okX := bytesParam(m, coseX)
		y, okY := bytesParam(m, coseY)
		if !okX || !okY {
			return coseKey{}, errors.New("EC2 public key was missing x or y")
		}
		var curve elliptic.Curve
		switch {
		case crv == 1 && alg == algES256:
			curve = elliptic.P256()
		case crv == 2 && alg == algES384:
			curve = elliptic.P384()
		case crv == 3 && alg == algES512:
			curve = elliptic.P521()
		default:
			return coseKey{}, fmt.Errorf("Unexpected EC2 curve %d for alg %d", crv, alg)
		}
		size := (curve.Params().BitSize + 7) / 8
		if len(x) != size || len(y) != size {
			return coseKey{}, errors.New("EC2 public key coordinates have the wrong length")
		}
		point := append(append([]byte{4}, x...), y...)
		pub, err := ecdsa.ParseUncompressedPublicKey(curve, point)
		if err != nil {
			return coseKey{}, fmt.Errorf("EC2 public key: %w", err)
		}
		key.pub = pub
	case ktyOKP:
		crv, _ := intParam(m, coseCrv)
		x, ok := bytesParam(m, coseX)
		if crv != 6 || alg != algEdDSA {
			return coseKey{}, fmt.Errorf("Unexpected OKP curve %d for alg %d", crv, alg)
		}
		if !ok || len(x) != ed25519.PublicKeySize {
			return coseKey{}, errors.New("Ed25519 public key has the wrong length")
		}
		key.pub = ed25519.PublicKey(x)
	case ktyRSA:
		n, okN := bytesParam(m, coseCrv)
		e, okE := bytesParam(m, coseX)
		if !okN || !okE {
			return coseKey{}, errors.New("RSA public key was missing n or e")
		}
		switch alg {
		case algRS256, algRS384, algRS512, algPS256, algPS384, algPS512:
		default:
			return coseKey{}, fmt.Errorf("Unexpected RSA alg %d", alg)
		}
		exp := new(big.Int).SetBytes(e)
		if !exp.IsInt64() || exp.Int64() < 3 || exp.Int64() > 1<<31-1 {
			return coseKey{}, errors.New("RSA public exponent is out of range")
		}
		key.pub = &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(exp.Int64())}
	default:
		return coseKey{}, fmt.Errorf("Unsupported COSE key type %d", kty)
	}
	return key, nil
}

// verify checks sig over data. ECDSA signatures are ASN.1 DER, as
// WebAuthn sends them.
func (k coseKey) verify(data, sig []byte) bool {
	return verifyWith(k.alg, k.pub, data, sig)
}

func verifyWith(alg int64, pub crypto.PublicKey, data, sig []byte) bool {
	hash := crypto.SHA256
	switch alg {
	case algES384, algPS384, algRS384:
		hash = crypto.SHA384
	case algES512, algPS512, algRS512:
		hash = crypto.SHA512
	}
	if alg == algEdDSA {
		k, ok := pub.(ed25519.PublicKey)
		return ok && ed25519.Verify(k, data, sig)
	}
	h := hash.New()
	h.Write(data)
	digest := h.Sum(nil)
	switch k := pub.(type) {
	case *ecdsa.PublicKey:
		switch alg {
		case algES256, algES384, algES512:
			return ecdsa.VerifyASN1(k, digest, sig)
		}
	case *rsa.PublicKey:
		switch alg {
		case algRS256, algRS384, algRS512:
			return rsa.VerifyPKCS1v15(k, hash, digest, sig) == nil
		case algPS256, algPS384, algPS512:
			return rsa.VerifyPSS(k, hash, digest, sig, &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthAuto}) == nil
		}
	}
	return false
}
