package localapi

import (
	"context"

	"github.com/YuanZhe-99/MyGo-Helper/localipc"
)

// Peer is the identity of a connected client, as reported by the kernel.
type Peer = localipc.Peer

// Authorizer names the engine owner and the helper's optional operator and local group.
type Authorizer struct {
	OwnerUID                        uint32
	OwnerSID, OperatorSID, GroupSID string
	OperatorUID, GroupGID           *uint32
}

// Allows reports whether the peer can use the engine at all.
func (a Authorizer) Allows(p Peer) bool { return a.grant(p) >= localipc.Write }

// Owner reports whether the peer is the owner or the installing operator.
func (a Authorizer) Owner(p Peer) bool { return a.grant(p) == localipc.Owner }

// grant keeps SID and UID policies separate, including when a Windows token lacks its SID.
func (a Authorizer) grant(p Peer) localipc.Scope {
	perms := localipc.Permissions{OwnerUID: a.OwnerUID, OwnerSID: a.OwnerSID}
	if a.OwnerSID != "" || a.OperatorSID != "" || a.GroupSID != "" || p.SID != "" {
		if a.OwnerSID == "" || !p.TrustedToken() {
			return localipc.Denied
		}
		perms.WriteSIDs = []string{a.OperatorSID}
		perms.GroupSIDs = []string{a.GroupSID}
	} else {
		if a.OperatorUID != nil {
			perms.WriteUIDs = []uint32{*a.OperatorUID}
		}
		if a.GroupGID != nil {
			perms.WriteGIDs = []uint32{*a.GroupGID}
		}
	}
	return perms.Grant(p)
}

// requestScopes lists each supported operation. Missing entries deny even the owner.
var requestScopes = localipc.ScopeTable[RequestType]{
	RequestStatus: localipc.Write, RequestPasswordReveal: localipc.Write, RequestPasswordRegenerate: localipc.Write,
	RequestNetworkGet: localipc.Write, RequestNetworkSet: localipc.Write, RequestNetworkProfiles: localipc.Write,
	RequestNetworkProfileSet: localipc.Write, RequestNetworkProfileRemove: localipc.Write, RequestNetworkDirect: localipc.Write,
	RequestNetworkRestart: localipc.Write, RequestPermanentSet: localipc.Write, RequestConnect: localipc.Write,
	RequestIdentify: localipc.Write, RequestDeviceRemove: localipc.Write, RequestClose: localipc.Write, RequestDecide: localipc.Write,
	RequestTrustedList: localipc.Write, RequestTrustedRemove: localipc.Write, RequestHostForget: localipc.Write,
	RequestForgetPassword: localipc.Write, RequestNameSet: localipc.Write, RequestAccessSettings: localipc.Write,
	RequestAgentRestart: localipc.Write, RequestPermission: localipc.Write,
	RequestPasswordGrants: localipc.Write, RequestProtect: localipc.Write, RequestLogs: localipc.Write,
	RequestCaptureShow: localipc.Write, RequestInputKyokai: localipc.Write, RequestKyokaiShown: localipc.Write,
	RequestSoundSource: localipc.Write, RequestSoundDevices: localipc.Write, RequestNanokvmDevices: localipc.Write,
	RequestBackground: localipc.Write, RequestHelperUpdate: localipc.Write, RequestLegacyAIClear: localipc.Write,
	RequestMedia: localipc.Write, RequestSessionAttach: localipc.Write, RequestKeysList: localipc.Write,
	RequestKeysAdd: localipc.Write, RequestKeysRemove: localipc.Write, RequestAuthorizedList: localipc.Write,
	RequestAuthorizedAdd: localipc.Write, RequestAuthorizedRemove: localipc.Write, RequestAuthorizedSet: localipc.Write,
	RequestCredentialsSet: localipc.Write, RequestCredentialsForget: localipc.Write, RequestWatchSet: localipc.Write,
	RequestRoutesSet: localipc.Write, RequestRoutesProbe: localipc.Write, RequestTunnelOpen: localipc.Write,
	RequestNetworkLatencyFirst: localipc.Write, RequestNetworkTransport: localipc.Write, RequestNetworkUDPFEC: localipc.Write,
	RequestNetworkBackend: localipc.Write, RequestNetworkAssistant: localipc.Write, RequestAssistantStatus: localipc.Write,
	RequestAssistantRefresh: localipc.Write, RequestCores: localipc.Write, RequestCoreInstall: localipc.Write,
	RequestCloseControllers: localipc.Write, RequestClipboardMine: localipc.Write, RequestAndroidClipboard: localipc.Write,

	RequestKeysSign: localipc.Owner, RequestCredentialsGet: localipc.Owner, RequestLogsRead: localipc.Owner,
	RequestIdentityExport: localipc.Owner, RequestIdentityImport: localipc.Owner, RequestIdentityReset: localipc.Owner,
	RequestStoreExport: localipc.Owner, RequestStoreImport: localipc.Owner, RequestStoreClear: localipc.Owner,
	RequestStoreForgetMove: localipc.Owner, RequestStartOver: localipc.Owner, RequestHelperRemove: localipc.Owner, RequestShutdown: localipc.Owner,
}

// AllowsRequest applies the same scope policy in running and parked engines.
func AllowsRequest(ctx context.Context, action RequestType) bool {
	grant := localipc.Write
	if IsOwner(ctx) {
		grant = localipc.Owner
	}
	return requestScopes.Allows(action, grant)
}

// ownerKey marks an authorized connection's tier.
type ownerKey struct{}

// IsOwner reports whether this connection belongs to the owner tier.
func IsOwner(ctx context.Context) bool {
	owner, _ := ctx.Value(ownerKey{}).(bool)
	return owner
}

// WithOwner records the authenticated tier for the handler.
func WithOwner(ctx context.Context, owner bool) context.Context {
	return context.WithValue(ctx, ownerKey{}, owner)
}
