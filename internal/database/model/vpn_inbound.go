package model

import (
	"encoding/json"
	"sort"
	"strings"
)

// VPN module kinds that own inbound rows in the vpn_inbounds table. The
// IPsec stack is split into two kinds because strongSwan serves many IKEv2
// inbounds but only one L2TP inbound per host (shared xl2tpd/PPP stack).
const (
	VpnInboundKindOpenVPN     = "openvpn"
	VpnInboundKindOpenConnect = "openconnect"
	VpnInboundKindIKEv2       = "ikev2"
	VpnInboundKindL2TP        = "l2tp"
)

// VpnInboundIPsecPort is the registry Port recorded for the IPsec kinds
// (IKEv2 and L2TP). Both ride the shared strongSwan stack, whose IKE
// daemon listens on UDP 500 (and 4500 for NAT-T) regardless of registry
// rows, so 500 is the port users actually connect to — the value Ovira
// shows for its IPsec entries. It is presentational only: no daemon
// config rendering, profile generator or subscription builder reads
// Port for these kinds (their real ports are fixed protocol constants),
// so recording 500 changes nothing but the displayed/stored value.
const VpnInboundIPsecPort = 500

// IsIPsecKind reports whether kind is one of the shared-strongSwan
// kinds (IKEv2 or L2TP).
func IsIPsecKind(kind string) bool {
	return kind == VpnInboundKindIKEv2 || kind == VpnInboundKindL2TP
}

// Ownership scopes for OpenVPN registry rows and user rows. The panel has
// two OpenVPN surfaces that must stay fully separate: the legacy OpenVPN
// module section (the sidebar "OpenVPN" page and its token API) and the
// unified Inbounds/Clients surfaces. Every OpenVPN VpnInbound and
// OpenVPNUser belongs to exactly one scope; each surface reads and writes
// only its own scope's rows. The scopes exist ONLY for OpenVPN — the
// other kinds predate the split, never populate the column, and are never
// scope-filtered.
const (
	// VpnScopeInbound marks rows owned by the unified Inbounds/Clients
	// surfaces (and the subscription layer built on them).
	VpnScopeInbound = "inbound"
	// VpnScopeModule marks rows owned by the legacy OpenVPN module
	// section (module page + module/token API).
	VpnScopeModule = "module"
)

// EffectiveVpnScope resolves a stored scope value: anything that is not
// explicitly the module scope is the inbound scope. Rows written before
// the split carry "" and belong to the inbound side (the migration
// backfills them to VpnScopeInbound explicitly; this rule keeps direct
// row construction in tests and older binaries consistent with that).
func EffectiveVpnScope(stored string) string {
	if stored == VpnScopeModule {
		return VpnScopeModule
	}
	return VpnScopeInbound
}

// VpnInbound is one daemon endpoint of a standalone VPN module (OpenVPN,
// OpenConnect, IKEv2, L2TP) — the multi-inbound generalisation of what used
// to be a single hard-coded server per module (Ovira's "inbound" concept,
// adapted to Nova's single-host reality: no node dimension).
//
// Each inbound maps to its own daemon instance (systemd template unit for
// OpenVPN/OpenConnect) or its own connection section on the shared
// strongSwan stack (IKEv2/L2TP). Module-specific knobs that do not deserve
// a column live in Settings as a JSON object owned by the module's service.
//
// Exactly one inbound per kind has IsDefault set: it is the target of every
// legacy API call that does not name an inbound, so pre-existing clients
// (panel UI bookmarks, the Telegram shop bot's nova_openvpn token API) keep
// working unchanged.
type VpnInbound struct {
	Id         int    `json:"id" gorm:"primaryKey;autoIncrement"`
	Kind       string `json:"kind" gorm:"not null;index;uniqueIndex:idx_vpn_inbound_kind_name"`
	Name       string `json:"name" gorm:"not null;uniqueIndex:idx_vpn_inbound_kind_name"` // unit/config-safe slug, immutable after creation
	Remark     string `json:"remark" gorm:"default:''"`
	Port       int    `json:"port" gorm:"default:0"`   // listen port (OpenVPN/OpenConnect); 0 = module default; IPsec kinds always carry VpnInboundIPsecPort (500)
	Proto      string `json:"proto" gorm:"default:''"` // OpenVPN: tcp|udp; empty elsewhere
	Subnet     string `json:"subnet" gorm:"default:''"`
	RemoteHost string `json:"remoteHost" gorm:"column:remote_host;default:''"` // public address shown to users; empty = module-level host
	RemotePort int    `json:"remotePort" gorm:"column:remote_port;default:0"`  // public port shown to users; 0 = Port
	Settings   string `json:"settings" gorm:"type:text;default:''"`            // module-owned JSON object
	Enable     bool   `json:"enable" gorm:"default:true"`
	// Scope is the owning surface for OpenVPN rows (see VpnScopeInbound /
	// VpnScopeModule). Other kinds never populate it. Exactly one default
	// exists per (kind, scope) for OpenVPN; other kinds keep the single
	// kind-wide default they always had.
	Scope     string `json:"scope" gorm:"default:'';index"`
	IsDefault bool   `json:"isDefault" gorm:"column:is_default;default:false;index"`
	CreatedAt int64  `json:"createdAt" gorm:"autoCreateTime"`
	UpdatedAt int64  `json:"updatedAt" gorm:"autoUpdateTime"`
}

// EffectiveScope resolves the row's owning surface (OpenVPN only; other
// kinds return whatever was stored, normally "").
func (in *VpnInbound) EffectiveScope() string {
	return EffectiveVpnScope(in.Scope)
}

// PublicRemotePort is the port end users connect to (RemotePort override or
// the listen Port).
func (in *VpnInbound) PublicRemotePort() int {
	if in.RemotePort > 0 {
		return in.RemotePort
	}
	return in.Port
}

// ParseInboundIds decodes the JSON id list stored on module user rows
// (OpenVPNUser.InboundIds and siblings). Invalid or empty input yields nil,
// which callers interpret as "the default inbound only" — the entitlement
// every pre-multi-inbound row had.
func ParseInboundIds(s string) []int {
	s = strings.TrimSpace(s)
	if s == "" || s == "null" {
		return nil
	}
	var ids []int
	if err := json.Unmarshal([]byte(s), &ids); err != nil {
		return nil
	}
	out := ids[:0]
	seen := map[int]bool{}
	for _, id := range ids {
		if id > 0 && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	sort.Ints(out)
	return out
}

// FormatInboundIds encodes an entitlement list for storage on a user row.
// An empty list is stored as "" (legacy/default semantics).
func FormatInboundIds(ids []int) string {
	clean := ParseInboundIds(marshalIds(ids))
	if len(clean) == 0 {
		return ""
	}
	data, err := json.Marshal(clean)
	if err != nil {
		return ""
	}
	return string(data)
}

// InboundIdsContain reports whether id is in the parsed entitlement list.
func InboundIdsContain(ids []int, id int) bool {
	for _, v := range ids {
		if v == id {
			return true
		}
	}
	return false
}

func marshalIds(ids []int) string {
	if len(ids) == 0 {
		return ""
	}
	data, err := json.Marshal(ids)
	if err != nil {
		return ""
	}
	return string(data)
}
