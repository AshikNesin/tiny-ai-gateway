package passkey

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/asn1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// The WebAuthn Level 3 relying-party checks @simplewebauthn/server makes
// for groot, with its error messages: registration (attestation "none" or
// "packed") and authentication (an assertion signed by a stored key).

// b64url decodes base64url with or without padding.
func b64url(s string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
}

func toB64url(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func randomB64url(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return toB64url(b)
}

// credentialJSON is RegistrationResponseJSON and AuthenticationResponseJSON
// as @simplewebauthn/browser sends them.
type credentialJSON struct {
	ID       string `json:"id"`
	RawID    string `json:"rawId"`
	Type     string `json:"type"`
	Response *struct {
		ClientDataJSON    *string  `json:"clientDataJSON"`
		AttestationObject string   `json:"attestationObject"`
		AuthenticatorData string   `json:"authenticatorData"`
		Signature         string   `json:"signature"`
		Transports        []string `json:"transports"`
	} `json:"response"`
	AuthenticatorAttachment string `json:"authenticatorAttachment"`
}

func parseCredential(raw json.RawMessage) (credentialJSON, error) {
	var c credentialJSON
	if err := json.Unmarshal(raw, &c); err != nil {
		return c, fmt.Errorf("malformed credential: %v", err)
	}
	if c.ID == "" {
		return c, errors.New("Missing credential ID")
	}
	if c.ID != c.RawID {
		return c, errors.New("Credential ID was not base64url-encoded")
	}
	if c.Type != "public-key" {
		return c, fmt.Errorf(`Unexpected credential type %s, expected "public-key"`, c.Type)
	}
	if c.Response == nil {
		return c, errors.New("Credential missing response")
	}
	if c.Response.ClientDataJSON == nil {
		return c, errors.New("Credential response clientDataJSON was not a string")
	}
	return c, nil
}

// clientData is CollectedClientData.
type clientData struct {
	Type         string          `json:"type"`
	Challenge    string          `json:"challenge"`
	Origin       string          `json:"origin"`
	TokenBinding json.RawMessage `json:"tokenBinding"`
}

var (
	errMalformedClientData = errors.New("Invalid WebAuthn response: malformed clientDataJSON")
	errMissingChallenge    = errors.New("Missing challenge in WebAuthn response")
)

// challengeOf reads the challenge from a credential's clientDataJSON
// without verifying anything, so the server can look the challenge up.
// The errors are groot's 400s.
func challengeOf(raw json.RawMessage) (string, error) {
	var c struct {
		Response struct {
			ClientDataJSON string `json:"clientDataJSON"`
		} `json:"response"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &c) != nil {
		return "", errMalformedClientData
	}
	b, err := b64url(c.Response.ClientDataJSON)
	if err != nil {
		return "", errMalformedClientData
	}
	var cd map[string]any
	if json.Unmarshal(b, &cd) != nil || cd == nil {
		return "", errMalformedClientData
	}
	switch v := cd["challenge"].(type) {
	case string:
		if v == "" {
			return "", errMissingChallenge
		}
		return v, nil
	case nil:
		return "", errMissingChallenge
	default:
		return "", errMalformedClientData
	}
}

// checkClientData verifies clientDataJSON for a ceremony ("registration"
// or "authentication") and returns its raw bytes.
func checkClientData(encoded, ceremony, wantType, challenge, origin string) ([]byte, error) {
	raw, err := b64url(encoded)
	if err != nil {
		return nil, errors.New("clientDataJSON was not base64url")
	}
	var cd clientData
	if err := json.Unmarshal(raw, &cd); err != nil {
		return nil, errors.New("clientDataJSON was not JSON")
	}
	if cd.Type != wantType {
		return nil, fmt.Errorf("Unexpected %s response type: %s", ceremony, cd.Type)
	}
	if cd.Challenge != challenge {
		return nil, fmt.Errorf(`Unexpected %s response challenge "%s", expected "%s"`, ceremony, cd.Challenge, challenge)
	}
	if cd.Origin != origin {
		return nil, fmt.Errorf(`Unexpected %s response origin "%s", expected "%s"`, ceremony, cd.Origin, origin)
	}
	if len(cd.TokenBinding) > 0 && string(cd.TokenBinding) != "null" {
		var tb struct {
			Status string `json:"status"`
		}
		if json.Unmarshal(cd.TokenBinding, &tb) != nil {
			return nil, errors.New("ClientDataJSON tokenBinding was not an object")
		}
		if tb.Status != "present" && tb.Status != "supported" && tb.Status != "not-supported" {
			return nil, fmt.Errorf("Unexpected tokenBinding.status value of %q", tb.Status)
		}
	}
	return raw, nil
}

// Authenticator data flags.
const (
	flagUP = 0x01 // user present
	flagUV = 0x04 // user verified
	flagBE = 0x08 // backup eligible: a multi-device (synced) credential
	flagBS = 0x10 // backed up
	flagAT = 0x40 // attested credential data included
	flagED = 0x80 // extension data included
)

// authData is parsed authenticator data (WebAuthn section 6.1).
type authData struct {
	rpIDHash     []byte
	flags        byte
	signCount    uint32
	aaguid       []byte
	credentialID []byte
	publicKey    []byte // the COSE key's encoding
}

func parseAuthData(b []byte) (authData, error) {
	if len(b) < 37 {
		return authData{}, fmt.Errorf("Authenticator data was %d bytes, expected at least 37 bytes", len(b))
	}
	a := authData{rpIDHash: b[:32], flags: b[32], signCount: binary.BigEndian.Uint32(b[33:37])}
	rest := b[37:]
	if a.flags&flagAT != 0 {
		if len(rest) < 18 {
			return authData{}, errors.New("Authenticator data is too short for attested credential data")
		}
		a.aaguid = rest[:16]
		n := int(binary.BigEndian.Uint16(rest[16:18]))
		rest = rest[18:]
		if len(rest) < n {
			return authData{}, errors.New("Authenticator data is too short for its credential ID")
		}
		a.credentialID, rest = rest[:n], rest[n:]
		_, after, err := cborDecodeFirst(rest)
		if err != nil {
			return authData{}, fmt.Errorf("credential public key: %w", err)
		}
		a.publicKey, rest = rest[:len(rest)-len(after)], after
	}
	if a.flags&flagED != 0 {
		_, after, err := cborDecodeFirst(rest)
		if err != nil {
			return authData{}, fmt.Errorf("extension data: %w", err)
		}
		rest = after
	}
	if len(rest) > 0 {
		return authData{}, errors.New("Leftover bytes detected while parsing authenticator data")
	}
	return a, nil
}

func (a authData) deviceType() string {
	if a.flags&flagBE != 0 {
		return "multiDevice"
	}
	return "singleDevice"
}

// relyingParty is who the server verifies credentials for.
type relyingParty struct {
	name, id, origin string
}

func (rp relyingParty) checkRPIDHash(h []byte) error {
	want := sha256.Sum256([]byte(rp.id))
	if !bytes.Equal(h, want[:]) {
		return errors.New("Unexpected RP ID hash")
	}
	return nil
}

// registration is a verified new credential.
type registration struct {
	credentialID string // base64url
	publicKey    []byte // COSE
	counter      uint32
	deviceType   string
	backedUp     bool
	transports   []string
}

func (rp relyingParty) verifyRegistration(c credentialJSON, challenge string) (registration, error) {
	clientDataRaw, err := checkClientData(*c.Response.ClientDataJSON, "registration", "webauthn.create", challenge, rp.origin)
	if err != nil {
		return registration{}, err
	}
	attRaw, err := b64url(c.Response.AttestationObject)
	if err != nil || len(attRaw) == 0 {
		return registration{}, errors.New("attestationObject was not base64url")
	}
	attV, err := cborDecode(attRaw)
	if err != nil {
		return registration{}, fmt.Errorf("attestationObject: %w", err)
	}
	att, ok := attV.(map[any]any)
	if !ok {
		return registration{}, errors.New("attestationObject is not a CBOR map")
	}
	fmtName, _ := att["fmt"].(string)
	attStmt, okStmt := att["attStmt"].(map[any]any)
	authRaw, okAuth := att["authData"].([]byte)
	if !okStmt || !okAuth {
		return registration{}, errors.New("attestationObject is missing attStmt or authData")
	}
	ad, err := parseAuthData(authRaw)
	if err != nil {
		return registration{}, err
	}
	if err := rp.checkRPIDHash(ad.rpIDHash); err != nil {
		return registration{}, err
	}
	if ad.flags&flagUP == 0 {
		return registration{}, errors.New("User presence was required, but user was not present")
	}
	if ad.flags&flagUV == 0 {
		return registration{}, errors.New("User verification was required, but user could not be verified")
	}
	if len(ad.credentialID) == 0 {
		return registration{}, errors.New("No credential ID was provided by authenticator")
	}
	if len(ad.publicKey) == 0 {
		return registration{}, errors.New("No public key was provided by authenticator")
	}
	if len(ad.aaguid) == 0 {
		return registration{}, errors.New("No AAGUID was present during registration")
	}
	key, err := parseCOSEKey(ad.publicKey)
	if err != nil {
		return registration{}, err
	}
	if !supportedAlgorithms[key.alg] {
		return registration{}, fmt.Errorf(`Unexpected public key alg "%d"`, key.alg)
	}
	clientDataHash := sha256.Sum256(clientDataRaw)
	switch fmtName {
	case "none":
		if len(attStmt) > 0 {
			return registration{}, errors.New("None attestation had unexpected attestation statement")
		}
	case "packed":
		if err := verifyPacked(attStmt, authRaw, clientDataHash[:], ad, key); err != nil {
			return registration{}, err
		}
	default:
		return registration{}, fmt.Errorf("Unsupported Attestation Format: %s", fmtName)
	}
	transports := c.Response.Transports
	if transports == nil {
		transports = []string{}
	}
	return registration{
		credentialID: toB64url(ad.credentialID),
		publicKey:    ad.publicKey,
		counter:      ad.signCount,
		deviceType:   ad.deviceType(),
		backedUp:     ad.flags&flagBS != 0,
		transports:   transports,
	}, nil
}

var oidFIDOAAGUID = asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 45724, 1, 1, 4}

// verifyPacked checks a "packed" attestation statement (WebAuthn 8.2):
// self attestation signed by the credential key, or full attestation
// signed by the leaf certificate in x5c. The certificate chain is not
// checked against trust anchors: groot configures none either.
func verifyPacked(stmt map[any]any, authRaw, clientDataHash []byte, ad authData, key coseKey) error {
	sig, ok := stmt["sig"].([]byte)
	if !ok || len(sig) == 0 {
		return errors.New("No attestation signature provided in packed attestation statement")
	}
	alg, ok := stmt["alg"].(int64)
	if !ok {
		return errors.New("Attestation statement did not contain alg")
	}
	if !supportedAlgorithms[alg] {
		return fmt.Errorf("Attestation statement contained invalid alg %d", alg)
	}
	signed := slices.Concat(authRaw, clientDataHash)
	x5c, hasX5C := stmt["x5c"].([]any)
	if !hasX5C {
		if alg != key.alg {
			return fmt.Errorf(`Attestation statement alg "%d" did not match credential public key alg "%d"`, alg, key.alg)
		}
		if !key.verify(signed, sig) {
			return errors.New("Packed attestation signature could not be verified")
		}
		return nil
	}
	if len(x5c) == 0 {
		return errors.New("Packed attestation x5c was empty")
	}
	der, ok := x5c[0].([]byte)
	if !ok {
		return errors.New("Packed attestation x5c is not a list of certificates")
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return fmt.Errorf("Packed attestation certificate: %v", err)
	}
	if leaf.Version != 3 {
		return errors.New("Packed attestation certificate was not version 3")
	}
	if !slices.Contains(leaf.Subject.OrganizationalUnit, "Authenticator Attestation") {
		return errors.New(`Batch certificate OU was not "Authenticator Attestation"`)
	}
	if leaf.IsCA {
		return errors.New("Batch certificate basic constraints CA was not false")
	}
	for _, ext := range leaf.Extensions {
		if ext.Id.Equal(oidFIDOAAGUID) {
			var got []byte
			if _, err := asn1.Unmarshal(ext.Value, &got); err != nil || !bytes.Equal(got, ad.aaguid) {
				return errors.New("Certificate AAGUID did not match the authenticator's AAGUID")
			}
		}
	}
	if !verifyWith(alg, leaf.PublicKey, signed, sig) {
		return errors.New("Packed attestation signature could not be verified")
	}
	return nil
}

// verifyAuthentication checks an assertion against the stored key and
// counter. verified is false for a bad signature; err is any other
// failure, including a counter that did not advance.
func (rp relyingParty) verifyAuthentication(c credentialJSON, challenge string, storedKey []byte, storedCounter int64) (newCounter uint32, verified bool, err error) {
	clientDataRaw, err := checkClientData(*c.Response.ClientDataJSON, "authentication", "webauthn.get", challenge, rp.origin)
	if err != nil {
		return 0, false, err
	}
	authRaw, err := b64url(c.Response.AuthenticatorData)
	if err != nil {
		return 0, false, errors.New("Credential response authenticatorData was not a base64url string")
	}
	sig, err := b64url(c.Response.Signature)
	if err != nil {
		return 0, false, errors.New("Credential response signature was not a base64url string")
	}
	ad, err := parseAuthData(authRaw)
	if err != nil {
		return 0, false, err
	}
	if err := rp.checkRPIDHash(ad.rpIDHash); err != nil {
		return 0, false, err
	}
	if ad.flags&flagUP == 0 {
		return 0, false, errors.New("User not present during authentication")
	}
	if ad.flags&flagUV == 0 {
		return 0, false, errors.New("User verification required, but user could not be verified")
	}
	key, err := parseCOSEKey(storedKey)
	if err != nil {
		return 0, false, err
	}
	clientDataHash := sha256.Sum256(clientDataRaw)
	verified = key.verify(slices.Concat(authRaw, clientDataHash[:]), sig)
	// A counter that does not advance means a cloned authenticator; synced
	// passkeys always report 0, and 0 against 0 passes.
	if (ad.signCount > 0 || storedCounter > 0) && int64(ad.signCount) <= storedCounter {
		return 0, false, fmt.Errorf("Response counter value %d was lower than expected %d", ad.signCount, storedCounter)
	}
	return ad.signCount, verified, nil
}

// Options sent to the browser (PublicKeyCredentialCreationOptionsJSON and
// PublicKeyCredentialRequestOptionsJSON), in @simplewebauthn/server's
// shape.

// CredentialDescriptor names a credential the browser must not re-register.
type CredentialDescriptor struct {
	ID         string   `json:"id"`
	Type       string   `json:"type"`
	Transports []string `json:"transports"`
}

// PubKeyCredParam is one algorithm the server accepts.
type PubKeyCredParam struct {
	Alg  int    `json:"alg"`
	Type string `json:"type"`
}

// CreationOptions is POST /passkey/register/options' body.
type CreationOptions struct {
	Challenge string `json:"challenge"`
	RP        struct {
		Name string `json:"name"`
		ID   string `json:"id"`
	} `json:"rp"`
	User struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		DisplayName string `json:"displayName"`
	} `json:"user"`
	PubKeyCredParams       []PubKeyCredParam      `json:"pubKeyCredParams"`
	Timeout                int                    `json:"timeout"`
	Attestation            string                 `json:"attestation"`
	ExcludeCredentials     []CredentialDescriptor `json:"excludeCredentials"`
	AuthenticatorSelection struct {
		ResidentKey             string `json:"residentKey"`
		UserVerification        string `json:"userVerification"`
		AuthenticatorAttachment string `json:"authenticatorAttachment"`
		RequireResidentKey      bool   `json:"requireResidentKey"`
	} `json:"authenticatorSelection"`
	Extensions struct {
		CredProps bool `json:"credProps"`
	} `json:"extensions"`
	Hints []string `json:"hints"`
}

// RequestOptions is POST /passkey/login/options' body.
type RequestOptions struct {
	RPID             string                 `json:"rpId"`
	Challenge        string                 `json:"challenge"`
	AllowCredentials []CredentialDescriptor `json:"allowCredentials"`
	Timeout          int                    `json:"timeout"`
	UserVerification string                 `json:"userVerification"`
}

const optionsTimeoutMs = 60000

func (rp relyingParty) creationOptions(email string, exclude []CredentialDescriptor) CreationOptions {
	var o CreationOptions
	o.Challenge = randomB64url(32)
	o.RP.Name, o.RP.ID = rp.name, rp.id
	o.User.ID, o.User.Name, o.User.DisplayName = randomB64url(32), email, email
	for _, alg := range offeredAlgorithms {
		o.PubKeyCredParams = append(o.PubKeyCredParams, PubKeyCredParam{Alg: alg, Type: "public-key"})
	}
	o.Timeout = optionsTimeoutMs
	o.Attestation = "none"
	o.ExcludeCredentials = exclude
	// "platform" steers browsers to the device's built-in authenticator;
	// drop it to let users register hardware security keys.
	o.AuthenticatorSelection.ResidentKey = "preferred"
	o.AuthenticatorSelection.UserVerification = "preferred"
	o.AuthenticatorSelection.AuthenticatorAttachment = "platform"
	o.Extensions.CredProps = true
	o.Hints = []string{}
	return o
}

// requestOptions never lists credentials: the browser offers the
// discoverable ones it holds for the site, and the response has the same
// shape whichever account, if any, the caller has in mind.
func (rp relyingParty) requestOptions() RequestOptions {
	return RequestOptions{RPID: rp.id, Challenge: randomB64url(32), AllowCredentials: []CredentialDescriptor{},
		Timeout: optionsTimeoutMs, UserVerification: "preferred"}
}
