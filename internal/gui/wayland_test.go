package gui

import (
	"testing"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
)

// TestControlledHere: someone controls this computer while a connected
// host session may control its input; watching, reconnecting, and
// controlling another computer do not count, and nothing counts without
// the engine.
func TestControlledHere(t *testing.T) {
	session := func(role, state string, granted ...string) localapi.SessionInfo {
		return localapi.SessionInfo{Role: role, State: state, Granted: granted}
	}
	for _, tc := range []struct {
		name      string
		sessions  []localapi.SessionInfo
		connected bool
		want      bool
	}{
		{"nobody", nil, true, false},
		{"controlled", []localapi.SessionInfo{session("host", "connected", localapi.PermViewScreen, localapi.PermControlInput)}, true, true},
		{"watched only", []localapi.SessionInfo{session("host", "connected", localapi.PermViewScreen)}, true, false},
		{"reconnecting", []localapi.SessionInfo{session("host", "reconnecting", localapi.PermControlInput)}, true, false},
		{"controlling another", []localapi.SessionInfo{session("controller", "connected", localapi.PermControlInput)}, true, false},
		{"no engine", []localapi.SessionInfo{session("host", "connected", localapi.PermControlInput)}, false, false},
	} {
		a := demoApp(t)
		a.connected = tc.connected
		a.status.Sessions = tc.sessions
		if got := a.controlledHere(); got != tc.want {
			t.Errorf("%s: controlledHere() = %v, want %v", tc.name, got, tc.want)
		}
	}
}
