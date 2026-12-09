package rdp

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"testing"
)

// TestNormalizeOptions checks the defaults Kyokai relies on: a supplied stream needs no address,
// the client name is Kyokai's, and a certificate check is mandatory.
func TestNormalizeOptions(t *testing.T) {
	accept := func(string, bool) error { return nil }
	conn, peer := net.Pipe()
	defer conn.Close()
	defer peer.Close()
	tests := []struct {
		name    string
		options Options
		address string
		fails   bool
	}{
		{"stream without address", Options{Conn: conn, VerifyCertificate: accept}, "localhost:3389", false},
		{"host without port", Options{Address: "example.test", VerifyCertificate: accept}, "example.test:3389", false},
		{"no address", Options{VerifyCertificate: accept}, "", true},
		{"no certificate check", Options{Address: "example.test"}, "", true},
	}
	for _, test := range tests {
		options, err := normalizeOptions(test.options)
		if test.fails {
			if err == nil {
				t.Errorf("%s: no error", test.name)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", test.name, err)
		}
		if options.Address != test.address || options.ClientName != "Kyokai" {
			t.Errorf("%s: address %q, client name %q", test.name, options.Address, options.ClientName)
		}
	}
}

// TestCredentialsNeedNLA is the regression test for a password sent over TLS alone: a client with
// credentials asks only for NLA, and a server that refuses it or answers with TLS alone ends the
// connection before anything carries the password. A client without credentials asks for TLS
// alone.
func TestCredentialsNeedNLA(t *testing.T) {
	accept := func(string, bool) error { return nil }
	tests := []struct {
		name      string
		username  string
		kind      byte   // the server's answer: negotiationResponse or negotiationFailure
		value     uint32 // the protocol it selects, or its failure code
		requested uint32
		want      error
	}{
		{"server selects TLS alone", "user", negotiationResponse, protocolSSL, nlaProtocols, ErrNLAUnavailable},
		{"server requires TLS", "user", negotiationFailure, 1, nlaProtocols, ErrNLAUnavailable},
		{"no credentials, server requires NLA", "", negotiationFailure, 5, protocolSSL, ErrUnsupportedSecurity},
	}
	for _, test := range tests {
		conn, server := net.Pipe()
		requested := make(chan uint32, 1)
		go func() {
			defer server.Close()
			request := make([]byte, tpktHeaderLength+1+x224ConnectionHeaderLength+negotiationLength)
			if _, err := io.ReadFull(server, request); err != nil {
				requested <- 0
				return
			}
			requested <- binary.LittleEndian.Uint32(request[len(request)-4:])
			confirm := []byte{tpktVersion, 0, 0, 19, 14, x224Confirm, 0, 0, 0, 0, 0, test.kind, 0, negotiationLength, 0}
			_, _ = server.Write(binary.LittleEndian.AppendUint32(confirm, test.value))
		}()
		opts := Options{Address: "localhost:3389", Conn: conn, Username: test.username, Password: "secret", VerifyCertificate: accept}
		if test.username == "" {
			opts.Password = ""
		}
		_, err := negotiateTransport(t.Context(), opts, nil)
		if got := <-requested; got != test.requested {
			t.Errorf("%s: requested protocols %#x, want %#x", test.name, got, test.requested)
		}
		if !errors.Is(err, test.want) {
			t.Errorf("%s: error %v, want %v", test.name, err, test.want)
		}
	}
}

// TestClientInfoPassword checks that the Client Info PDU carries the password and INFO_AUTOLOGON
// only after NLA.
func TestClientInfoPassword(t *testing.T) {
	opts := Options{Username: "user", Password: "secret-password"}
	password := utf16le(opts.Password)
	for _, nla := range []bool{true, false} {
		info := clientInfo(opts, nla)
		flags := binary.LittleEndian.Uint32(info[8:]) // after the security header and the code page
		if got := bytes.Contains(info, password); got != nla {
			t.Errorf("nla %v: password present %v", nla, got)
		}
		if got := flags&infoAutoLogon != 0; got != nla {
			t.Errorf("nla %v: INFO_AUTOLOGON %v", nla, got)
		}
	}
}

// TestMCSServerCoreProtocolsRegression verifies that MCS Connect-Response
// accepts the exact protocol mask the client requested (0x0a NLA or 0x01 SSL),
// accepts a 4-byte TS_UD_SC_CORE omitting clientRequestedProtocols, and
// rejects a tampered protocol echo.
func TestMCSServerCoreProtocolsRegression(t *testing.T) {
	buildConnectResponse := func(coreBody []byte) []byte {
		// GCC user data blocks: SC_CORE + SC_SECURITY (none) + SC_NETWORK (global=1003, 0 channels).
		var blocks []byte
		blocks = binary.LittleEndian.AppendUint16(blocks, userDataServerCore)
		blocks = binary.LittleEndian.AppendUint16(blocks, uint16(4+len(coreBody)))
		blocks = append(blocks, coreBody...)

		blocks = binary.LittleEndian.AppendUint16(blocks, userDataServerSecurity)
		blocks = binary.LittleEndian.AppendUint16(blocks, 12)
		blocks = binary.LittleEndian.AppendUint32(blocks, encryptionMethodNone)
		blocks = binary.LittleEndian.AppendUint32(blocks, 0)

		blocks = binary.LittleEndian.AppendUint16(blocks, userDataServerNetwork)
		blocks = binary.LittleEndian.AppendUint16(blocks, 8)
		blocks = binary.LittleEndian.AppendUint16(blocks, 1003)
		blocks = binary.LittleEndian.AppendUint16(blocks, 0)

		// GCC conference create response body.
		var gcc []byte
		gcc = append(gcc, t124ObjectIdentifier...)
		gcc = append(gcc, 0x2a) // PER length
		gcc = append(gcc, gccConferenceCreateResponse)
		gcc = binary.BigEndian.AppendUint16(gcc, 0) // nodeID
		gcc = append(gcc, 1, 0)                     // tag (1 byte)
		gcc = append(gcc, 0)                        // result = 0 (success)
		gcc = append(gcc, gccConferenceResponseHeader...)
		if len(blocks) < 0x80 {
			gcc = append(gcc, byte(len(blocks)))
		} else {
			gcc = binary.BigEndian.AppendUint16(gcc, uint16(0x8000|len(blocks)))
		}
		gcc = append(gcc, blocks...)

		// BER Connect-Response wrapping result=0, calledConnectId=0, domainParameters={}, userData=gcc.
		berWrap := func(tag byte, payload []byte) []byte {
			out := []byte{tag}
			switch {
			case len(payload) < 0x80:
				out = append(out, byte(len(payload)))
			case len(payload) < 0x100:
				out = append(out, 0x81, byte(len(payload)))
			default:
				out = append(out, 0x82, byte(len(payload)>>8), byte(len(payload)))
			}
			return append(out, payload...)
		}
		var inner []byte
		inner = append(inner, berWrap(berTagEnumerated, []byte{0})...)
		inner = append(inner, berWrap(berTagInteger, []byte{0})...)
		inner = append(inner, berWrap(berTagSequence, nil)...)
		inner = append(inner, berWrap(berTagOctetString, gcc)...)
		out := append([]byte{}, mcsConnectResponse...)
		switch {
		case len(inner) < 0x80:
			out = append(out, byte(len(inner)))
		case len(inner) < 0x100:
			out = append(out, 0x81, byte(len(inner)))
		default:
			out = append(out, 0x82, byte(len(inner)>>8), byte(len(inner)))
		}
		return append(out, inner...)
	}

	makeCore := func(includeRequested bool, requested uint32) []byte {
		b := binary.LittleEndian.AppendUint32(nil, 0x00080004)
		if includeRequested {
			b = binary.LittleEndian.AppendUint32(b, requested)
		}
		return b
	}

	tests := []struct {
		name            string
		clientRequested uint32
		coreBody        []byte
		wantErr         bool
	}{
		{"NLA 0x0a echoed", nlaProtocols, makeCore(true, nlaProtocols), false},
		{"SSL 0x01 echoed", protocolSSL, makeCore(true, protocolSSL), false},
		{"short 4-byte TS_UD_SC_CORE", nlaProtocols, makeCore(false, 0), false},
		{"tampered echo rejected", nlaProtocols, makeCore(true, protocolSSL), true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m := &mcsLayer{transport: &transport{requested: tc.clientRequested}}
			err := m.parseConnectResponse(buildConnectResponse(tc.coreBody), nil)
			if tc.wantErr && err == nil {
				t.Fatalf("expected error, got nil")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}
