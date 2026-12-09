// Vendored from open-screen-sharing (https://github.com/nekohasekai/open-screen-sharing),
// internal/rdp/negotiation.go, commit 5137abbc8f84eca12850de2a86dc0f6d5635c6eb.
// Copyright (C) 2026 nekohasekai. License: GPL-3.0-or-later, with the additional term that no
// derivative work may use the name of that application or imply association with it without
// prior consent. Modified by Kyokai: Options.Conn used instead of dialing, import paths, the
// protocols requested by whether credentials are set, tunnel-safe Probe, VerifyCertificate(fp, authenticated).

package rdp

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"net"
	"strconv"
	"strings"

	E "github.com/YuanZhe-99/Kyokai/internal/exceptions"
)

const (
	protocolRDP        = 0
	protocolSSL        = 1
	protocolHybrid     = 2
	protocolHybridEx   = 8
	requestedProtocols = protocolSSL | protocolHybrid | protocolHybridEx
	// nlaProtocols are all a client with credentials asks for (Kyokai): never TLS alone, which
	// would carry the password in the Client Info PDU to a server nothing has authenticated.
	nlaProtocols = protocolHybrid | protocolHybridEx

	negotiationRequest  = 1
	negotiationResponse = 2
	negotiationFailure  = 3
	negotiationLength   = 8

	x224ConnectionHeaderLength = 6
)

var (
	ErrNotRDP               = E.New("rdp: the server did not answer as an RDP server")
	ErrRFBServer            = E.New("rdp: the server sent an RFB greeting")
	ErrUnsupportedSecurity  = E.New("rdp: the server offers neither TLS nor Network Level Authentication")
	ErrAuthenticationFailed = E.New("rdp: authentication failed")
	ErrRemoteLogonDenied    = E.New("rdp: the account is not allowed to sign in remotely")
	ErrCertificateChanged   = E.New("rdp: the server certificate changed")
	// ErrNLAUnavailable is a server that would not use Network Level Authentication with a client
	// that has credentials (Kyokai); no password was sent.
	ErrNLAUnavailable = E.New("rdp: the server does not offer Network Level Authentication; no password was sent")
)

// Probe negotiates TLS over conn and returns the server certificate's SHA-256
// fingerprint (uppercase hex). Optional serverName overrides the TLS SNI host
// when conn is a tunnel whose RemoteAddr is not a host:port pair.
func Probe(ctx context.Context, conn net.Conn, serverName ...string) (_ string, err error) {
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer func() {
		stop()
		if ctx.Err() != nil {
			err = E.Errors(ctx.Err(), err)
		}
	}()
	host := "localhost"
	if len(serverName) > 0 && serverName[0] != "" {
		host = serverName[0]
	} else if addr := conn.RemoteAddr(); addr != nil {
		if h, _, splitErr := net.SplitHostPort(addr.String()); splitErr == nil && h != "" {
			host = h
		}
	}
	certificate, err := newTransport(conn).negotiate(host, requestedProtocols)
	if err != nil {
		return "", err
	}
	return fingerprint(certificate), nil
}

func fingerprint(certificate *x509.Certificate) string {
	sum := sha256.Sum256(certificate.Raw)
	return strings.ToUpper(hex.EncodeToString(sum[:]))
}

func negotiateTransport(ctx context.Context, opts Options, authenticating func()) (_ *transport, err error) {
	host, _, err := net.SplitHostPort(opts.Address)
	if err != nil {
		return nil, E.Cause(err, "rdp: parse server address")
	}
	conn := opts.Conn
	if conn == nil {
		conn, err = new(net.Dialer).DialContext(ctx, "tcp", opts.Address)
		if err != nil {
			return nil, err
		}
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer func() {
		stop()
		if ctx.Err() != nil {
			err = E.Errors(ctx.Err(), err)
		}
		if err != nil {
			_ = conn.Close()
		}
	}()
	t := newTransport(conn)
	// Kyokai: a client with credentials asks only for NLA, and one without only for TLS (the
	// server's own sign-in screen), so a server that needs the other says so at once.
	credentials := opts.Username != "" || opts.Password != ""
	requested := uint32(protocolSSL)
	if credentials {
		requested = nlaProtocols
	}
	certificate, err := t.negotiate(host, requested)
	if credentials && errors.Is(err, ErrUnsupportedSecurity) {
		return nil, E.Cause1(ErrNLAUnavailable, err)
	}
	if err != nil {
		return nil, err
	}
	if t.protocol == protocolSSL {
		err = opts.VerifyCertificate(fingerprint(certificate), false)
		if err != nil {
			return nil, err
		}
	} else {
		if authenticating != nil {
			authenticating()
		}
		err = t.authenticate(opts, host, certificate)
		if err != nil {
			return nil, err
		}
		// CredSSP cryptographically bound the server's TLS certificate public
		// key and channel bindings, so the server identity is authenticated.
		err = opts.VerifyCertificate(fingerprint(certificate), true)
		if err != nil {
			return nil, err
		}
	}
	err = ctx.Err()
	if err != nil {
		return nil, err
	}
	return t, nil
}

// negotiate asks the server for one of the requested protocols and upgrades the connection to TLS.
// Inputs: requested, a set of protocol flags.
// Returns: the server's certificate; ErrUnsupportedSecurity when the server refuses them all or
// selects one not requested (Kyokai).
func (t *transport) negotiate(host string, requested uint32) (*x509.Certificate, error) {
	t.requested = requested
	err := t.write(connectionRequest(requested))
	if err != nil {
		return nil, err
	}
	response, err := t.readX224()
	if err != nil {
		if E.IsClosedOrCanceled(err) {
			return nil, err
		}
		return nil, E.Cause1(ErrNotRDP, err)
	}
	protocol, err := parseConnectionConfirm(response)
	if err != nil {
		return nil, err
	}
	switch protocol {
	case protocolSSL, protocolHybrid, protocolHybridEx:
		if protocol&requested == 0 {
			return nil, E.Extend(ErrUnsupportedSecurity, "the server selected protocol ", protocol, ", not requested")
		}
	default:
		return nil, E.Extend(ErrUnsupportedSecurity, "the server selected protocol ", protocol)
	}
	t.protocol = protocol
	return t.upgrade(&tls.Config{
		MinVersion: tls.VersionTLS12,
		// Over TLS 1.3 negotiated by crypto/tls, Windows 11 26100 sends an internal_error alert in
		// place of the NTLM challenge or never answers the NTLM authenticate message, also with
		// X25519 only; the same server completes NLA over TLS 1.2.
		MaxVersion:         tls.VersionTLS12,
		ServerName:         host,
		InsecureSkipVerify: true,
	})
}

// connectionRequest is the X.224 Connection Request asking for the requested protocols.
func connectionRequest(requested uint32) []byte {
	body := []byte{negotiationRequest, 0}
	body = binary.LittleEndian.AppendUint16(body, negotiationLength)
	body = binary.LittleEndian.AppendUint32(body, requested)
	packet := []byte{tpktVersion, 0}
	packet = binary.BigEndian.AppendUint16(packet, uint16(tpktHeaderLength+1+x224ConnectionHeaderLength+len(body)))
	packet = append(packet, byte(x224ConnectionHeaderLength+len(body)), x224Request, 0, 0, 0, 0, 0)
	return append(packet, body...)
}

func parseConnectionConfirm(payload []byte) (uint32, error) {
	r := &reader{data: payload}
	length := int(r.u8())
	code := r.u8()
	r.take(5)
	if r.err != nil {
		return 0, E.Cause1(ErrNotRDP, r.err)
	}
	if code&0xF0 != x224Confirm {
		return 0, E.Extend(ErrNotRDP, "X.224 TPDU code 0x", strconv.FormatUint(uint64(code), 16), " is not a connection confirm")
	}
	if length != len(payload)-1 {
		return 0, E.Extend(ErrNotRDP, "X.224 length indicator ", length, " in a ", len(payload), "-byte TPDU")
	}
	if r.remaining() == 0 {
		return protocolRDP, nil
	}
	kind := r.u8()
	r.take(1)
	size := r.u16()
	value := r.u32()
	if r.err != nil {
		return 0, E.Cause1(ErrNotRDP, r.err)
	}
	if size != negotiationLength || r.remaining() != 0 {
		return 0, E.Extend(ErrNotRDP, "negotiation of ", len(payload)-1-x224ConnectionHeaderLength, " bytes declares length ", size)
	}
	switch kind {
	case negotiationResponse:
		return value, nil
	case negotiationFailure:
		return 0, E.Extend(ErrUnsupportedSecurity, "negotiation failure ", value)
	default:
		return 0, E.Extend(ErrNotRDP, "negotiation type ", kind)
	}
}
