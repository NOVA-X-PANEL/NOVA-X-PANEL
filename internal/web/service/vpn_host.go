package service

import (
	"strings"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

// VpnInboundHostOverride resolves the Host attached to a VPN inbound for
// client-facing delivery — the VPN mirror of how Xray hosts override an
// inbound's address in subscription output. The first enabled host (by
// sort order, then id) with a non-empty address wins; its port overrides
// the advertised port only when set, and its SNI is returned for the
// protocols whose profiles carry a server identity distinct from the
// connect address (IKEv2 remoteId). ok is false when the inbound has no
// usable host, in which case callers must keep today's resolution
// untouched — inbounds without hosts stay byte-identical.
//
// Hosts are a delivery-layer override only: daemon configs never see
// them, exactly like Xray hosts never change the listener.
func VpnInboundHostOverride(ib *model.VpnInbound) (address string, port int, sni string, ok bool) {
	if ib == nil {
		return "", 0, "", false
	}
	db := database.GetDB()
	if db == nil {
		return "", 0, "", false
	}
	var hosts []model.Host
	if err := db.
		Where("inbound_id = ? AND inbound_kind = ? AND is_disabled = ?", ib.Id, ib.Kind, false).
		Order("sort_order asc, id asc").
		Find(&hosts).Error; err != nil {
		return "", 0, "", false
	}
	for _, h := range hosts {
		addr := strings.TrimSpace(h.Address)
		if addr == "" {
			continue
		}
		return addr, h.Port, strings.TrimSpace(h.Sni), true
	}
	return "", 0, "", false
}
