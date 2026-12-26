package engine

import (
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/YuanZhe-99/Kyokai/internal/localapi"
	"github.com/YuanZhe-99/MyGo-Network/bridge"
)

// TestAssistantDelayedArbitration holds an old profile read across a newer sync.
// A late match must neither restore delegation nor restart disconnect debounce.
func TestAssistantDelayedArbitration(t *testing.T) {
	for _, scenario := range []string{"disconnect", "profile removed", "newer read"} {
		t.Run(scenario, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				entered, release := make(chan struct{}), make(chan struct{})
				var reads atomic.Int32
				var last assistantSyncPayload
				profile := localapi.NetworkProfile{ID: "profile", Joined: true, PublicNetID: "shared"}
				m := newAssistantManager(assistantConfig{
					DisableLAN: true,
					CallCore: func(method string, params, out any) error {
						switch method {
						case "network.profiles":
							read := reads.Add(1)
							if scenario == "disconnect" || read == 2 {
								out.(*localapi.NetworkProfiles).Profiles = []localapi.NetworkProfile{profile}
							}
							if read == 2 {
								close(entered)
								<-release
							}
						case "assistant.sync":
							last = params.(assistantSyncPayload)
						}
						return nil
					},
				})
				defer m.Close()
				m.handleManagerUpdate(bridge.ManagerSnapshot{Connected: true, Status: &bridge.Status{
					Dataplane: bridge.DataplaneTUN, Networks: []bridge.NetworkStatus{{ID: "hub", Connected: true, PublicNetID: "shared"}},
				}})
				m.directRefreshing = true // Keep endpoint probing out of the arbitration test.
				ctx := t.Context()
				m.reconcileOnce(ctx)
				oldDone, newDone := make(chan struct{}), make(chan struct{})
				go func() { defer close(oldDone); m.reconcileOnce(ctx) }()
				select {
				case <-entered:
				case <-time.After(2 * time.Second):
					close(release)
					t.Fatal("old profile read did not start")
				}
				go func() {
					defer close(newDone)
					switch scenario {
					case "disconnect":
						m.handleManagerUpdate(bridge.ManagerSnapshot{})
					case "profile removed":
						m.NotifyProfilesChanged()
						return // Invalidate the read before the next sync starts.
					}
					m.reconcileOnce(ctx)
				}()
				select {
				case <-newDone:
				case <-time.After(2 * time.Second):
					close(release)
					t.Fatal("new sync blocked behind profile IPC")
				}
				close(release)
				<-oldDone
				nets := localapi.NetworkProfiles{Profiles: []localapi.NetworkProfile{profile}}
				m.AnnotateProfiles(&nets)
				if nets.Profiles[0].MatchedAssistantNetworkID != "" {
					t.Error("late read restored an obsolete hub match")
				}
				if scenario == "disconnect" {
					if last.Connected || !slices.Equal(last.PausedProfiles, []string{profile.ID}) {
						t.Fatal("disconnect did not retain the pause during debounce")
					}
					<-m.syncCh // Consume the coalesced manager update.
					start := time.Now()
					select {
					case <-m.syncCh:
						if time.Since(start) < 3*time.Second {
							t.Fatal("disconnect debounce ended early")
						}
						m.reconcileOnce(ctx)
					case <-time.After(4 * time.Second):
						t.Fatal("disconnect debounce did not wake the sync loop")
					}
				}
				if len(last.PausedProfiles) != 0 {
					t.Error("obsolete arbitration kept the profile paused")
				}
			})
		})
	}
}
