package gateway

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func awaitRDPDiagnosticCompletion(t *testing.T, s *Server) []rdpDiagnosticEvent {
	t.Helper()
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		events := s.rdpDiagnostics.snapshot("", "", true)
		if len(events) > 0 {
			last := events[len(events)-1]
			if last.Outcome == "failed" || last.Outcome == "closed" {
				return events
			}
		}
		select {
		case <-deadline.C:
			t.Fatal("RDP diagnostic attempt did not finish")
		case <-tick.C:
		}
	}
}

func TestRDPDiagnosticMalformedNegotiation(t *testing.T) {
	t.Parallel()
	s := &Server{}
	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()
	_ = client.SetDeadline(time.Now().Add(3 * time.Second))
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.handleRDP(t.Context(), server)
	}()
	// A valid TPKT envelope with a missing RDP negotiation request fails before TLS.
	if _, err := client.Write([]byte{3, 0, 0, 11, 6, 0xe0, 0, 0, 0, 0, 0}); err != nil {
		t.Fatal(err)
	}
	events := awaitRDPDiagnosticCompletion(t, s)
	<-done
	last := events[len(events)-1]
	if last.Stage != "negotiation_request" || last.Outcome != "failed" ||
		last.Error != "invalid request or protocol data" {
		t.Fatalf("unexpected negotiation failure: %+v", last)
	}
	if len(s.rdpDiagnostics.snapshot("alice", "", false)) != 0 {
		t.Fatal("unattributed negotiation exposed to an ordinary user")
	}
}

func TestRDPDiagnosticTLSFailureBeforePassword(t *testing.T) {
	t.Parallel()
	s, _, _, _, _ := startGatewayForTest(t, Endpoint{}) //nolint:dogsled // No credentials or session needed before TLS.
	raw, err := net.DialTimeout("tcp", s.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	_ = raw.SetDeadline(time.Now().Add(3 * time.Second))
	const protocols = protocolTLS | 2 | 8
	if err := writePacket(raw, connectionRequestWithProtocols("", protocols)); err != nil {
		t.Fatal(err)
	}
	if _, err := readConnectionPacket(raw); err != nil {
		t.Fatal(err)
	}
	// Disconnect at precisely the point a client would start its TLS handshake.
	_ = raw.Close()
	events := awaitRDPDiagnosticCompletion(t, s)
	last := events[len(events)-1]
	if last.Stage != "frontend_tls" || last.Outcome != "failed" || last.Error != "connection closed" {
		t.Fatalf("unexpected TLS failure: %+v", last)
	}
	if last.RequestedProtocols == nil || *last.RequestedProtocols != protocols ||
		last.SelectedProtocol == nil || *last.SelectedProtocol != protocolTLS {
		t.Fatal("diagnostics lost RDP security protocol selection")
	}
	if last.VMID != "" || len(s.rdpDiagnostics.snapshot("alice", "", false)) != 0 {
		t.Fatal("pre-routing failure incorrectly attributed to a VM or user")
	}
}

func TestRDPDiagnosticMissingRoutingGrant(t *testing.T) {
	t.Parallel()
	s, _, cert, _, _ := startGatewayForTest(t, Endpoint{}) //nolint:dogsled // Deliberately omit the session/routing grant.
	front := dialFrontRDP(t, s, cert, "")
	defer front.NetConn().Close()
	events := awaitRDPDiagnosticCompletion(t, s)
	last := events[len(events)-1]
	if last.Stage != "routing_grant" || last.Outcome != "failed" || last.Error != "authentication failed" {
		t.Fatalf("unexpected routing failure: %+v", last)
	}
	if last.TLSVersion == "" || last.CipherSuite == "" {
		t.Fatal("successful TLS handshake metadata missing")
	}
}

func TestRDPDiagnosticPasswordAndSession(t *testing.T) {
	t.Parallel()
	for _, valid := range []bool{false, true} {
		name := "invalid-password"
		if valid {
			name = "authenticated-session"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			endpoint := startTestBackend(t, func(conn net.Conn) bool {
				return passwordBackendHandshake(conn, nil)
			})
			var mirror bytes.Buffer
			audit := testAuditLog(t, auditDir(t), &mirror, auditMaxBytes)
			var secrets []string
			// Check after the server has stopped and drained its audit queue.
			t.Cleanup(func() {
				checkRDPAudit(t, mirror.Bytes(), secrets, valid)
			})
			s, _, cert, raw, _ := startGatewayForTest(t, endpoint, audit)
			key, _, _ := s.store.session(raw, "127.0.0.1")
			token, err := s.store.grant(key, "mine")
			if err != nil {
				t.Fatal(err)
			}
			password := "diagnostics-secret-incorrect-password"
			if valid {
				password = "rdp-password"
			}
			secrets = []string{token, raw, password, "diagnostics-secret-desktop-traffic", endpoint.Address}
			front := dialFrontRDP(t, s, cert, token)
			if err := passwordClientHandshake(front, "alice", password); err != nil {
				t.Fatal(err)
			}
			if valid {
				payload := []byte("diagnostics-secret-desktop-traffic")
				if err := writePacket(front, payload); err != nil {
					t.Fatal(err)
				}
				echo := make([]byte, len(payload))
				if _, err := io.ReadFull(front, echo); err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(echo, payload) {
					t.Fatal("diagnostics affected proxied traffic")
				}
				_ = front.NetConn().Close()
			}
			events := awaitRDPDiagnosticCompletion(t, s)
			last := events[len(events)-1]
			if valid {
				if last.Stage != "session_proxy" || last.Outcome != "closed" || last.Error != "" {
					t.Fatalf("unexpected session completion: %+v", last)
				}
			} else if last.Stage != "credential_authentication" || last.Outcome != "failed" ||
				last.Error != "authentication failed" {
				t.Fatalf("unexpected password failure: %+v", last)
			}
			authenticated := false
			for _, event := range events {
				if event.AttemptID != last.AttemptID || event.At.IsZero() || event.Stage == "unknown" {
					t.Fatalf("incomplete diagnostic event: %+v", event)
				}
				authenticated = authenticated || event.Outcome == "authenticated"
			}
			if authenticated != valid || last.VMID != "mine" {
				t.Fatal("diagnostics misreported authentication or VM association")
			}
			owned := s.rdpDiagnostics.snapshot("alice", "mine", false)
			if len(owned) == 0 || len(owned) >= len(events) || len(s.rdpDiagnostics.snapshot("bob", "", false)) != 0 {
				t.Fatal("RDP diagnostic ownership filtering failed")
			}
			encoded, err := json.Marshal(events)
			if err != nil {
				t.Fatal(err)
			}
			for _, secret := range []string{
				password, "alice", token, raw, endpoint.Address, "127.0.0.1", "diagnostics-secret-desktop-traffic",
			} {
				if strings.Contains(string(encoded), secret) {
					t.Fatal("RDP diagnostic events contain private connection data")
				}
			}
		})
	}
}

func TestRDPDiagnosticProxyFirstCloseTLS(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, side string
		graceful   bool
	}{
		{name: "client close notify", side: "front", graceful: true},
		{name: "client raw close", side: "front"},
		{name: "backend close notify", side: "backend", graceful: true},
		{name: "backend raw close", side: "backend"},
		{name: "revoked session", side: "revoke"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			endBackend := make(chan struct{})
			var endOnce sync.Once
			stopBackend := func() { endOnce.Do(func() { close(endBackend) }) }
			const payload = "private-desktop-payload"
			endpoint := startTestBackend(t, func(conn net.Conn) bool {
				if !passwordBackendHandshake(conn, nil) {
					return false
				}
				if err := writePacket(conn, []byte(payload)); err != nil {
					return false
				}
				<-endBackend
				if test.graceful && test.side == "backend" {
					_ = conn.Close()
				}

				return false // The fixture closes the raw socket on return.
			})
			// Unblock the fixture before its cleanup waits for the backend loop.
			t.Cleanup(stopBackend)
			s, _, cert, raw, _ := startGatewayForTest(t, endpoint)
			key, _, _ := s.store.session(raw, "127.0.0.1")
			token, err := s.store.grant(key, "mine")
			if err != nil {
				t.Fatal(err)
			}
			front := dialFrontRDP(t, s, cert, token)
			defer front.NetConn().Close()
			if err := passwordClientHandshake(front, "alice", "rdp-password"); err != nil {
				t.Fatal(err)
			}
			// Receiving backend data ensures authentication and both TLS hops
			// completed before the endpoint under test terminates the session.
			data := make([]byte, len(payload))
			if _, err := io.ReadFull(front, data); err != nil || string(data) != payload {
				t.Fatalf("relay payload = %q, error = %v", data, err)
			}
			switch test.side {
			case "front":
				if test.graceful {
					_ = front.Close()
				} else {
					_ = front.NetConn().Close()
				}
			case "backend":
				stopBackend()
			case "revoke":
				s.store.revoke(key)
			}
			events := awaitRDPDiagnosticCompletion(t, s)
			last := events[len(events)-1]
			if last.Stage != "session_proxy" || last.Outcome != "closed" || last.Error != "" {
				t.Fatalf("unexpected session completion: %+v", last)
			}
			if test.side == "revoke" {
				// Revocation closes both sockets; either blocked read may be
				// observed first. This field is not a causal peer attribution.
				if last.ProxyOperation != "front_read" && last.ProxyOperation != "backend_read" {
					t.Fatalf("revocation operation = %q", last.ProxyOperation)
				}
			} else if last.ProxyOperation != test.side+"_read" {
				t.Fatalf("first proxy operation = %q, want %s_read", last.ProxyOperation, test.side)
			}
			if last.ProxyError == "" || (test.graceful && last.ProxyError != "peer_eof") {
				t.Fatalf("unexpected proxy error category: %+v", last)
			}
			for _, event := range events[:len(events)-1] {
				if event.ProxyOperation != "" || event.ProxyError != "" {
					t.Fatalf("proxy result appeared before completion: %+v", event)
				}
			}
			encoded, err := json.Marshal(events)
			if err != nil {
				t.Fatal(err)
			}
			for _, secret := range []string{payload, "rdp-password", token, endpoint.Address, "127.0.0.1"} {
				if strings.Contains(string(encoded), secret) {
					t.Fatal("proxy diagnostics exposed private connection data")
				}
			}
		})
	}
}

func TestRDPClientInfoCompatibilityAndDiagnosticReasons(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, username, password string
		security                 uint32
		mutate                   func(info []byte)
		channels                 []uint16
		wantReason, wantStage    string
		wantAuthCalls            int32
		accepted                 bool
	}{
		{
			name: "compatible flags", username: "alice", password: "rdp-password", security: 0xa5a58078,
			wantStage: "session_proxy", wantAuthCalls: 1, accepted: true,
		},
		{
			name: "compatible flags wrong password", username: "alice", password: "wrong-password", security: 0xa5a58078,
			wantStage: "credential_authentication", wantAuthCalls: 1,
		},
		{
			name: "empty username", password: "rdp-password", security: 0x40,
			wantReason: "empty_username", wantStage: "client_info_validation",
		},
		{
			name: "empty password", username: "alice", security: 0xa5a58078,
			wantReason: "empty_password", wantStage: "client_info_validation",
		},
		{
			name: "smart card PIN", username: "alice", password: "rdp-password", security: 0x40,
			mutate:     func(info []byte) { info[10] |= 0x04 },
			wantReason: "smart_card_pin_not_supported", wantStage: "client_info_validation",
		},
		{
			name: "unsupported security flags", username: "alice", password: "rdp-password", security: 0xc0,
			wantReason: "unsupported_security_flags", wantStage: "client_info_validation",
		},
		{
			name: "invalid field length", username: "alice", password: "rdp-password", security: 0x40,
			mutate:     func(info []byte) { info[14]++ },
			wantReason: "invalid_field_length", wantStage: "client_info_validation",
		},
		{
			name: "missing required channel", username: "alice", password: "rdp-password", security: 0x40,
			channels:   []uint16{1001, 1004},
			wantReason: "missing_required_channels", wantStage: "client_info_validation",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			var backendReceived atomic.Bool
			endpoint := startTestBackend(t, func(conn net.Conn) bool {
				return passwordBackendHandshake(conn, &backendReceived)
			})
			var authCalls atomic.Int32
			auth := testAuthenticator(func(_ context.Context, username, password string) (string, error) {
				authCalls.Add(1)
				if username == "alice" && password == "rdp-password" {
					return "alice", nil
				}

				return "", ErrAuthentication
			})
			s, _, cert, raw, _ := startGatewayWithAuthenticator(t, endpoint, auth)
			key, _, _ := s.store.session(raw, "127.0.0.1")
			token, err := s.store.grant(key, "mine")
			if err != nil {
				t.Fatal(err)
			}
			packet := clientInfoPacket(test.username, test.password, true)
			info, err := clientInfoData(packet[7:])
			if err != nil {
				t.Fatal(err)
			}
			binary.LittleEndian.PutUint32(info[:4], test.security)
			if test.mutate != nil {
				test.mutate(info)
			}
			front := dialFrontRDP(t, s, cert, token)
			if err := passwordClientHandshakePacket(front, packet, test.channels...); err != nil {
				t.Fatal(err)
			}
			if test.accepted {
				payload := []byte("private-desktop-content")
				if err := writePacket(front, payload); err != nil {
					t.Fatal(err)
				}
				echo := make([]byte, len(payload))
				if _, err := io.ReadFull(front, echo); err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(echo, payload) {
					t.Fatal("compatible header prevented session traffic")
				}
				_ = front.NetConn().Close()
			}
			events := awaitRDPDiagnosticCompletion(t, s)
			last := events[len(events)-1]
			if last.Stage != test.wantStage || last.Reason != test.wantReason {
				t.Fatalf("last diagnostic stage/reason = %q/%q, want %q/%q",
					last.Stage, last.Reason, test.wantStage, test.wantReason)
			}
			if test.accepted {
				if last.Outcome != "closed" || last.Error != "" {
					t.Fatalf("successful connection reported %q/%q", last.Outcome, last.Error)
				}
			} else if last.Outcome != "failed" || last.Error != "authentication failed" {
				t.Fatalf("rejected connection reported %q/%q", last.Outcome, last.Error)
			}
			if calls := authCalls.Load(); calls != test.wantAuthCalls {
				t.Fatalf("authenticator called %d times, want %d", calls, test.wantAuthCalls)
			}
			if backendReceived.Load() != test.accepted {
				t.Fatal("backend received Client Info without authentication, or a noncanonical packet")
			}
			encoded, err := json.Marshal(events)
			if err != nil {
				t.Fatal(err)
			}
			for _, secret := range []string{
				"alice", "rdp-password", "wrong-password", token, raw, endpoint.Address, "private-desktop-content",
			} {
				if strings.Contains(string(encoded), secret) {
					t.Fatal("diagnostic reason leaked private connection data")
				}
			}
		})
	}
}
