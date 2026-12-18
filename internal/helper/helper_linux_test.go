package helper

import (
	"strings"
	"testing"
)

// TestGroupGID: the kyokai group is read from /etc/group's text, by its
// exact name.
func TestGroupGID(t *testing.T) {
	const group = "root:x:0:\nkyokai-old:x:998:\nkyokai:x:999:alice,bob\n"
	if id, ok := groupGID(group, "kyokai"); !ok || id != 999 {
		t.Errorf("kyokai: %d, %v", id, ok)
	}
	if _, ok := groupGID(group, "kyok"); ok {
		t.Error("a prefix matched")
	}
	if _, ok := groupGID("kyokai:x:bad:\n", "kyokai"); ok {
		t.Error("a malformed id was taken")
	}
}

// TestLinuxUnitsUnattended verifies the generated systemd units start the
// helper from boot with dedicated runtime/state folders and attach the agent
// to graphical sessions.
func TestLinuxUnitsUnattended(t *testing.T) {
	svc := serviceUnit()
	for _, want := range []string{
		"After=network-online.target",
		"run --host helper",
		"Restart=always",
		"RuntimeDirectory=kyokai",
		"StateDirectory=kyokai",
		"StateDirectoryMode=0700",
		"WantedBy=multi-user.target",
	} {
		if !strings.Contains(svc, want) {
			t.Errorf("serviceUnit missing %q:\n%s", want, svc)
		}
	}
	agent := agentUnit()
	for _, want := range []string{
		"PartOf=graphical-session.target",
		"After=graphical-session.target",
		"agent --socket " + AgentSocket,
		"Restart=always",
		"WantedBy=graphical-session.target",
	} {
		if !strings.Contains(agent, want) {
			t.Errorf("agentUnit missing %q:\n%s", want, agent)
		}
	}
}
