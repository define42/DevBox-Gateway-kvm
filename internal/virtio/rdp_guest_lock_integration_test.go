//go:build integration

package virtio

import (
	"crypto/tls"
	"testing"
)

func TestRDPGuestLockRequiresActivation(t *testing.T) {
	t.Parallel()
	display := newRDPTestDisplayWithConfig(t, RDPConfig{LockOnDisconnect: true})
	input := &rdpInputSink{events: make(chan rdpInputSinkEvent, 8)}
	display.SetInput(input)

	// Both a startup probe and a client rejected before activation can
	// complete backend TLS. Neither has received access to the console.
	for _, joinChannels := range []bool{false, true} {
		raw := dialRDPTestDisplay(t, display)
		negotiateRDPTestDisplay(t, raw, 1)
		conn := tls.Client(raw, rdpTestClientTLS(t, display))
		if err := conn.Handshake(); err != nil {
			t.Fatal(err)
		}
		if joinChannels {
			joinRDPInputTestChannels(t, conn)
		}
		if err := raw.Close(); err != nil {
			t.Fatal(err)
		}
		waitRDPClientCount(t, display, 0)
		if len(input.events) != 0 {
			t.Fatalf("incomplete handshake affected the guest (channels joined=%t)", joinChannels)
		}
	}
}

func TestRDPGuestLockOnDisconnect(t *testing.T) {
	t.Parallel()
	display := newRDPTestDisplayWithConfig(t, RDPConfig{LockOnDisconnect: true})
	input := &rdpInputSink{events: make(chan rdpInputSinkEvent, 16)}
	display.SetInput(input)

	// A second connection needs no confirmation from the guest.
	for _, abrupt := range []bool{false, true} {
		conn := connectRDPAudioTestSession(t, display)
		writeRDPInputUnicode(t, conn, true, 'a')
		assertRDPAudioTestKey(t, input, true, 'a')
		if abrupt {
			conn = conn.(*tls.Conn).NetConn()
		}
		if err := conn.Close(); err != nil {
			t.Fatal(err)
		}
		waitRDPClientCount(t, display, 0)
		const leftSuper = 0xffeb
		assertRDPAudioTestKey(t, input, false, 'a')
		assertRDPAudioTestKey(t, input, true, leftSuper)
		assertRDPAudioTestKey(t, input, true, 'l')
		assertRDPAudioTestKey(t, input, false, 'l')
		assertRDPAudioTestKey(t, input, false, leftSuper)
		if len(input.events) != 0 {
			t.Fatal("extra input after Super+L")
		}
	}
}
