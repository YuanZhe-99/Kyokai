package ntlm

import (
	"encoding/binary"
	"testing"
)

// TestAuthenticateWithoutNetBIOSDomain verifies Linux FreeRDP / GNOME Remote
// Desktop / Samba challenges that omit MsvAvNbDomainName are accepted.
func TestAuthenticateWithoutNetBIOSDomain(t *testing.T) {
	c := NewClient(Options{
		Username:        "alice",
		Password:        "secret",
		Workstation:     "Kyokai",
		TargetName:      "TERMSRV/localhost",
		ChannelBindings: []byte("tls-server-end-point:test"),
	})
	_ = c.Negotiate()

	// Build a minimal NTLM Type 2 Challenge with only avNbComputerName + avEOL.
	var targetInfo []byte
	targetInfo = appendPair(targetInfo, avNbComputerName, utf16le("LINUXHOST"))
	targetInfo = appendPair(targetInfo, avEOL, nil)

	challenge := make([]byte, 56+len(targetInfo))
	copy(challenge[0:8], messageSignature)
	binary.LittleEndian.PutUint32(challenge[8:12], 2) // ChallengeMessage
	binary.LittleEndian.PutUint32(challenge[20:24], requiredFlags|negotiateTargetInfo)
	copy(challenge[24:32], []byte{1, 2, 3, 4, 5, 6, 7, 8}) // ServerChallenge
	binary.LittleEndian.PutUint16(challenge[40:42], uint16(len(targetInfo)))
	binary.LittleEndian.PutUint16(challenge[42:44], uint16(len(targetInfo)))
	binary.LittleEndian.PutUint32(challenge[44:48], 56)
	copy(challenge[56:], targetInfo)

	auth, err := c.Authenticate(challenge)
	if err != nil {
		t.Fatalf("Authenticate failed on challenge without NetBIOS domain: %v", err)
	}
	if len(auth) < 64 {
		t.Fatalf("Authenticate produced unexpectedly short message: %d bytes", len(auth))
	}
}
