package gateway

import (
	"bytes"
	"crypto/sha256"
	"crypto/x509"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/google/uuid"
	"golang.org/x/net/publicsuffix"
)

const (
	ceremonyCookie   = "__Host-devbox-kvm-fido"
	ceremonyLifetime = 2 * time.Minute
	maxCeremonies    = 4096
)

// Only a random handle crosses the session-cookie boundary. Preserve the
// library's entire SessionData, with the original operation and principal,
// until the first response. An invitation is kept only as a digest.
type webAuthnCeremony struct {
	action     string
	scope      verificationScope
	ip         string
	session    [sha256.Size]byte
	subject    string
	version    int64
	invitation []byte
	data       *webauthn.SessionData
}

type webAuthnService struct {
	rp     *webauthn.WebAuthn
	roots  *x509.CertPool
	models map[uuid.UUID]bool

	mu      sync.Mutex
	pending map[[sha256.Size]byte]*webAuthnCeremony
}

func newWebAuthnService(publicAddress, attestationCA, allowedAAGUIDs string) (*webAuthnService, error) {
	host, port, err := net.SplitHostPort(strings.ToLower(publicAddress))
	if err != nil || protocol.ValidateRPID(host) != nil {
		return nil, fmt.Errorf("%w: WebAuthn requires a DNS hostname or localhost and port", ErrInvalid)
	}
	if suffix, _ := publicsuffix.PublicSuffix(host); host != "localhost" && suffix == host {
		return nil, fmt.Errorf("%w: WebAuthn requires a fully qualified hostname or localhost", ErrInvalid)
	}
	origin := "https://" + host
	if port != "443" {
		origin += ":" + port
	}
	timeout := webauthn.TimeoutConfig{Timeout: ceremonyLifetime, Enforce: true}
	config := &webauthn.Config{
		RPDisplayName: "DevBox Gateway", RPID: host, RPOrigins: []string{origin},
		Timeouts: webauthn.TimeoutsConfig{Registration: timeout, Login: timeout},
		AuthenticatorSelection: protocol.AuthenticatorSelection{
			UserVerification:   protocol.VerificationRequired,
			ResidentKey:        protocol.ResidentKeyRequirementRequired,
			RequireResidentKey: protocol.ResidentKeyRequired(),
		},
	}
	f := &webAuthnService{pending: make(map[[sha256.Size]byte]*webAuthnCeremony)}
	if attestationCA != "" || allowedAAGUIDs != "" {
		if attestationCA == "" || allowedAAGUIDs == "" {
			return nil, fmt.Errorf("%w: hardware policy requires both attestation roots and allowed AAGUIDs", ErrInvalid)
		}
		pem, readErr := os.ReadFile(attestationCA)
		if readErr != nil {
			return nil, fmt.Errorf("read authenticator attestation roots: %w", readErr)
		}
		f.roots = x509.NewCertPool()
		if !f.roots.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("%w: no authenticator attestation roots in PEM file", ErrInvalid)
		}
		f.models = make(map[uuid.UUID]bool)
		for value := range strings.SplitSeq(allowedAAGUIDs, ",") {
			id, parseErr := uuid.Parse(strings.TrimSpace(value))
			if parseErr != nil || id == uuid.Nil {
				return nil, fmt.Errorf("%w: invalid authenticator AAGUID", ErrInvalid)
			}
			f.models[id] = true
		}
		config.AttestationPreference = protocol.PreferDirectAttestation
		config.AuthenticatorSelection.AuthenticatorAttachment = protocol.CrossPlatform
		config.Filtering = &webauthn.FilteringConfig{ProhibitBackupEligibility: true}
	}
	f.rp, err = webauthn.New(config)
	if err != nil {
		return nil, fmt.Errorf("initialize WebAuthn: %w", err)
	}

	return f, nil
}

// Recheck the policy at sign-in too. Neither an AAGUID from a browser nor a
// self-signed attestation establishes that the credential is an approved key.
// The library verifies the packed signature and certificate profile. We trust
// only the operator's authenticator roots, never the system's HTTPS roots.
func (f *webAuthnService) accepts(credential *webauthn.Credential) bool {
	if credential.Authenticator.CloneWarning || !credential.Flags.UserVerified ||
		(credential.Extensions.RK != nil && !*credential.Extensions.RK) {
		return false
	}
	if f.roots == nil {
		return true
	}
	model, err := uuid.FromBytes(credential.Authenticator.AAGUID)
	if err != nil || !f.models[model] || credential.Flags.BackupEligible ||
		credential.AttestationFormat != string(protocol.AttestationFormatPacked) {
		return false
	}
	raw := protocol.AuthenticatorAttestationResponse{
		AuthenticatorResponse: protocol.AuthenticatorResponse{ClientDataJSON: credential.Attestation.ClientDataJSON},
		AttestationObject:     credential.Attestation.Object,
	}
	response, err := raw.Parse()
	if err != nil {
		return false
	}
	att := response.AttestationObject
	data := att.AuthData.AttData
	if att.Format != string(protocol.AttestationFormatPacked) || !bytes.Equal(data.AAGUID, model[:]) ||
		!bytes.Equal(data.CredentialID, credential.ID) || !bytes.Equal(data.CredentialPublicKey, credential.PublicKey) {
		return false
	}
	sum := sha256.Sum256(raw.ClientDataJSON)
	if att.VerifyAttestation(sum[:], nil, f.rp.Config.Attestation, f.rp.Config.Signature) != nil {
		return false
	}
	chain, ok := att.AttStatement["x5c"].([]any)
	if !ok || len(chain) == 0 {
		return false
	}
	options := x509.VerifyOptions{
		Roots: f.roots, Intermediates: x509.NewCertPool(),
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny},
	}
	var leaf *x509.Certificate
	for i, element := range chain {
		der, valid := element.([]byte)
		if !valid {
			return false
		}
		cert, parseErr := x509.ParseCertificate(der)
		if parseErr != nil {
			return false
		}
		if i == 0 {
			leaf = cert
		} else {
			options.Intermediates.AddCert(cert)
		}
	}
	_, err = leaf.Verify(options)

	return err == nil
}

func (f *webAuthnService) remember(raw string, c *webAuthnCeremony) bool {
	key, _ := tokenKey(raw)
	f.mu.Lock()
	defer f.mu.Unlock()
	now := time.Now()
	for id, pending := range f.pending {
		if !now.Before(pending.data.Expires) {
			delete(f.pending, id)
		}
	}
	if len(f.pending) >= maxCeremonies {
		return false
	}
	f.pending[key] = c

	return true
}

// Invalid signatures must consume the challenge too.
func (f *webAuthnService) take(raw, ip string) *webAuthnCeremony {
	key, valid := tokenKey(raw)
	if !valid {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.pending[key]
	delete(f.pending, key)
	if c == nil || c.ip != ip || !time.Now().Before(c.data.Expires) {
		return nil
	}

	return c
}
