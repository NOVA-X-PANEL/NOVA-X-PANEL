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
	Port       int    `json:"port" gorm:"default:0"`   // listen port (OpenVPN/OpenConnect); 0 = module default
	Proto      string `json:"proto" gorm:"default:''"` // OpenVPN: tcp|udp; empty elsewhere
	Subnet     string `json:"subnet" gorm:"default:''"`
	RemoteHost string `json:"remoteHost" gorm:"column:remote_host;default:''"` // public address shown to users; empty = module-level host
	RemotePort int    `json:"remotePort" gorm:"column:remote_port;default:0"`  // public port shown to users; 0 = Port
	Settings   string `json:"settings" gorm:"type:text;default:''"`            // module-owned JSON object
	Enable     bool   `json:"enable" gorm:"default:true"`
	IsDefault  bool   `json:"isDefault" gorm:"column:is_default;default:false;index"`
	CreatedAt  int64  `json:"createdAt" gorm:"autoCreateTime"`
	UpdatedAt  int64  `json:"updatedAt" gorm:"autoUpdateTime"`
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
