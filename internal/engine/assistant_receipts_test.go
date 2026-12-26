package engine

import (
	"encoding/json"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

// TestAssistantRouteExpiry requires a native withdrawal even when the original full snapshot is unchanged.
func TestAssistantRouteExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		full := 0
		m := newAssistantManager(assistantConfig{DisableLAN: true, CallCore: func(method string, params, out any) error {
			if method == "assistant.sync" {
				full++
				if len(params.(assistantSyncPayload).Peers) != 0 {
					t.Fatal("expired routes retained")
				}
			}
			return nil
		}})
		defer m.Close()
		m.pushCoreSync(t.Context())
		m.commitRoutes(t.Context(), m.stateVersion, []assistantPeerSync{{Direct: true}})
		select {
		case <-m.syncCh:
			m.pushCoreSync(t.Context())
		case <-time.After(time.Minute):
			t.Fatal("missing withdrawal")
		}
		if full != 2 {
			t.Fatal("full snapshot suppressed")
		}
	})
}

// TestAssistantReceiptRetry checks transient errors, pending stops and a finite retry budget.
func TestAssistantReceiptRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		m := newAssistantManager(assistantConfig{DisableLAN: true, CallCore: func(method string, params, out any) error {
			calls++
			if calls == 1 {
				return errors.New("temporary failure")
			}
			out.(*assistantSyncReply).StoppedProfiles = map[string]bool{"profile": calls == 3}
			return nil
		}})
		defer m.Close()
		m.pushCoreSync(t.Context())
		for range 2 {
			select {
			case <-m.syncCh:
				m.pushCoreSync(t.Context())
			case <-time.After(time.Minute):
				t.Fatal("missing retry")
			}
		}
		if calls != 3 || m.Snapshot().Error != "" {
			t.Fatal("receipt not confirmed")
		}
		m.NotifyDirectEndpointsChanged()
		for range 10 {
			select {
			case <-m.syncCh:
				m.pushCoreSync(t.Context())
			case <-time.After(time.Minute):
				if calls < 5 || m.Snapshot().Error == "" {
					t.Fatal("pending stop lost")
				}
				return
			}
		}
		t.Fatal("unbounded retries")
	})
}

// TestAssistantListenerReceipt distinguishes missing legacy fields from an explicit withdrawal.
func TestAssistantListenerReceipt(t *testing.T) {
	for _, tc := range []struct {
		reply string
		ready bool
	}{
		{`{}`, true}, {`{"inbound_port":null}`, false}, {`{"inbound_port":0}`, false}, {`{"inbound_protocols":[]}`, false},
	} {
		m := newAssistantManager(assistantConfig{DisableLAN: true, CallCore: func(method string, params, out any) error { return json.Unmarshal([]byte(tc.reply), out) }})
		m.servingHost = true
		m.hostPort = kyokaiDataPort
		m.pushCoreSync(t.Context())
		if (m.Snapshot().HostPort != 0) != tc.ready || m.inboundReadyLocked() != tc.ready {
			t.Error("wrong listener state", tc.reply)
		}
		m.Close()
	}
}

// TestAssistantWildcardWithdrawal keeps an independent inbound listener until its own receipt changes.
func TestAssistantWildcardWithdrawal(t *testing.T) {
	m := newAssistantManager(assistantConfig{DisableLAN: true})
	defer m.Close()
	m.servingHost = true
	m.SetHostEndpointState(kyokaiDataPort, true)
	m.SetHostEndpointState(0, false)
	if m.Snapshot().HostPort == 0 {
		t.Fatal("unrelated listener withdrawn")
	}
	m.SetHostEndpointState(0, true)
	if m.Snapshot().HostPort != 0 || m.effectiveHostPortLocked() != 0 {
		t.Fatal("unbound listener advertised")
	}
	m.SetHostEndpointState(kyokaiDataPort, true)
	if m.Snapshot().HostPort == 0 {
		t.Fatal("legacy listener failed to recover")
	}
}

// TestAssistantRetiredDeadlines checks that old route and receipt timers cannot restart work.
func TestAssistantRetiredDeadlines(t *testing.T) {
	for _, action := range []string{"replace", "suspend", "close"} {
		t.Run(action, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m := newAssistantManager(assistantConfig{DisableLAN: true, CloseBridge: func() {}, CallCore: func(method string, params, out any) error {
					if method == "assistant.sync" && !params.(assistantSyncPayload).Suspended {
						return errors.New("unavailable")
					}
					return nil
				}})
				defer m.Close()
				m.servingHost = true
				m.hostPort = kyokaiDataPort
				m.commitRoutes(t.Context(), m.stateVersion, []assistantPeerSync{{Direct: true}})
				m.pushCoreSync(t.Context())
				switch action {
				case "replace":
					m.observeCore(2)
				case "suspend":
					m.handleIdleSuspend()
				case "close":
					m.Close()
				}
				if action != "close" && m.Snapshot().HostPort != 0 {
					t.Fatal("old listener retained")
				}
				select {
				case <-m.syncCh:
				default:
				}
				select {
				case <-m.syncCh:
					t.Fatal("retired work queued")
				case <-time.After(time.Minute):
				}
			})
		})
	}
}

// TestAssistantAdvertisementReceipt retries both failed publication and failed withdrawal.
func TestAssistantAdvertisementReceipt(t *testing.T) {
	m := newAssistantManager(assistantConfig{DisableLAN: true})
	defer m.Close()
	m.servingHost, m.nodeID = true, "self"
	var starts, stops int
	m.publishLAN = func(port uint16, name, platform string, meta map[string]string) error {
		starts++
		if starts == 1 {
			return errors.New("publish failed")
		}
		return nil
	}
	m.withdrawLAN = func() error {
		stops++
		if stops == 1 {
			return errors.New("withdraw failed")
		}
		return nil
	}
	for range 3 {
		m.syncLANAdvertisement()
	}
	m.servingHost = false
	for range 3 {
		m.syncLANAdvertisement()
	}
	if starts != 2 || stops != 2 {
		t.Fatal("unexpected advertisement calls", starts, stops)
	}
}
