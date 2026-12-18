package service

import (
	"errors"
	"fmt"
	"strings"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/logger"
)

// Row-level actions behind the unified Inbounds page's VPN row menu:
// export data (entitled users + their subscription/profile URLs),
// inbound-wide traffic reset, clone, and attach-existing-clients. The
// semantics mirror the Xray row actions of the same names, adapted to
// the module data model: one user row per KIND (the IPsec kinds share
// one L2TPUser row), entitlement resolved with the modules' own
// EntitledInboundIds rule (a stored list naming nothing of the kind
// falls back to the kind's default inbound).
//
// Daemon-touching steps go through the module services' own setters —
// the same ones the unified client flow uses — behind a small ops seam
// so the entitlement arithmetic stays unit-testable without Easy-RSA,
// ocpasswd or live daemons.

// VpnInboundUser is the menu-facing projection of one module user row.
type VpnInboundUser struct {
	Name   string `json:"name"`
	SubId  string `json:"subId"`
	Enable bool   `json:"enable"`
	Up     int64  `json:"up"`
	Down   int64  `json:"down"`
}

// vpnKindUser is the internal row shape the entitlement math runs on.
type vpnKindUser struct {
	name   string
	subId  string
	enable bool
	up     int64
	down   int64
	stored string
}

func (u vpnKindUser) project() VpnInboundUser {
	return VpnInboundUser{Name: u.name, SubId: u.subId, Enable: u.enable, Up: u.up, Down: u.down}
}

// vpnInboundActionOps are the module-service calls the actions need.
// The real implementations are the modules' own entitlement setters and
// per-user traffic resets (with their daemon file syncs); tests
// substitute recorders.
type vpnInboundActionOps struct {
	resetUserTraffic   func(kind, name string) error
	setUserEntitlement func(kind string, user vpnKindUser, newStored string) error
}

func realVpnInboundActionOps() vpnInboundActionOps {
	return vpnInboundActionOps{
		resetUserTraffic: func(kind, name string) error {
			switch kind {
			case model.VpnInboundKindOpenVPN:
				return NewOpenVPNService().ResetClientTraffic(name)
			case model.VpnInboundKindOpenConnect:
				return NewOpenConnectService().ResetClientTraffic(name)
			default: // ikev2 + l2tp share the L2TP module's rows
				return NewL2TPService().ResetClientTraffic(name)
			}
		},
		setUserEntitlement: func(kind string, user vpnKindUser, newStored string) error {
			switch kind {
			case model.VpnInboundKindOpenVPN:
				return NewOpenVPNService().UpdateClientEntitlement(user.name, newStored, "", true, false)
			case model.VpnInboundKindOpenConnect:
				// The module's full-row update is the entitlement path;
				// feed it the row's own current plan/enable values so
				// only the entitlement changes (empty password keeps
				// the stored one) — the same trick the unified client
				// edit sync uses.
				db := database.GetDB()
				if db == nil {
					return errors.New("db not initialized")
				}
				var row model.OpenConnectUser
				if err := db.Where("name = ?", user.name).First(&row).Error; err != nil {
					return fmt.Errorf("client '%s' not found", user.name)
				}
				return NewOpenConnectService().UpdateClientWithInbounds(user.name, "", row.TotalGB, row.ExpiryTime, row.LimitIP, row.Enable, newStored, row.SpeedLimit)
			default: // ipsec kinds
				return NewL2TPService().SetClientInbounds(user.name, model.ParseInboundIds(newStored))
			}
		},
	}
}

// VpnInboundActionService implements the VPN row-menu actions.
type VpnInboundActionService struct {
	ops vpnInboundActionOps
}

func NewVpnInboundActionService() *VpnInboundActionService {
	return &VpnInboundActionService{ops: realVpnInboundActionOps()}
}

// actionScope is the registry scope the unified surface works in: the
// inbound scope for OpenVPN, unscoped for every other kind.
func actionScope(kind, scope string) string {
	if kind == model.VpnInboundKindOpenVPN {
		return model.EffectiveVpnScope(scope)
	}
	return ""
}

// loadKindInbounds returns the registry rows relevant to a kind's
// entitlement resolution: every kind's rows (EntitledInboundIds filters
// per kind itself), OpenVPN restricted to the surface scope.
func (s *VpnInboundActionService) loadKindInbounds(kind, scope string) ([]model.VpnInbound, error) {
	return NewVpnInboundService().ListInboundsScoped("", actionScope(kind, scope))
}

// resolveInbound loads the target inbound and verifies it belongs to
// the requested kind (and, for OpenVPN, to the surface scope).
func (s *VpnInboundActionService) resolveInbound(kind, scope string, id int) (*model.VpnInbound, error) {
	svc := NewVpnInboundService()
	var ib *model.VpnInbound
	var err error
	if kind == model.VpnInboundKindOpenVPN {
		ib, err = svc.GetInboundScoped(id, actionScope(kind, scope))
	} else {
		ib, err = svc.GetInbound(id)
	}
	if err != nil {
		return nil, fmt.Errorf("%s inbound %d not found", kindLabel(kind), id)
	}
	if ib.Kind != kind {
		return nil, fmt.Errorf("inbound %d is not a %s inbound", id, kindLabel(kind))
	}
	return ib, nil
}

// loadKindUsers loads the module user rows backing a kind. OpenVPN rows
// are kept only when they belong to the surface scope (the unified
// surface never sees the module section's customers); the IPsec kinds
// share the L2TPUser table.
func (s *VpnInboundActionService) loadKindUsers(kind, scope string) ([]vpnKindUser, error) {
	db := database.GetDB()
	if db == nil {
		return nil, errors.New("db not initialized")
	}
	var out []vpnKindUser
	switch kind {
	case model.VpnInboundKindOpenVPN:
		var rows []model.OpenVPNUser
		if err := db.Find(&rows).Error; err != nil {
			return nil, err
		}
		want := actionScope(kind, scope)
		for _, r := range rows {
			if r.EffectiveScope() != want {
				continue
			}
			out = append(out, vpnKindUser{name: r.Name, subId: r.SubId, enable: r.Enable, up: r.Up, down: r.Down, stored: r.InboundIds})
		}
	case model.VpnInboundKindOpenConnect:
		var rows []model.OpenConnectUser
		if err := db.Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, r := range rows {
			out = append(out, vpnKindUser{name: r.Name, subId: r.SubId, enable: r.Enable, up: r.Up, down: r.Down, stored: r.InboundIds})
		}
	default: // ikev2, l2tp
		var rows []model.L2TPUser
		if err := db.Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, r := range rows {
			out = append(out, vpnKindUser{name: r.Name, subId: r.SubId, enable: r.Enable, up: r.Up, down: r.Down, stored: r.InboundIds})
		}
	}
	return out, nil
}

// entitledAmong filters users to those whose EFFECTIVE entitlement for
// the kind includes inboundId.
func entitledAmong(users []vpnKindUser, kind string, inboundId int, inbounds []model.VpnInbound) []vpnKindUser {
	var out []vpnKindUser
	for _, u := range users {
		if model.InboundIdsContain(EntitledInboundIds(u.stored, kind, inbounds), inboundId) {
			out = append(out, u)
		}
	}
	return out
}

// EntitledUsers returns the target inbound and the users entitled to
// it (the export/reset/clone source set).
func (s *VpnInboundActionService) EntitledUsers(kind, scope string, inboundId int) (*model.VpnInbound, []VpnInboundUser, error) {
	ib, users, err := s.entitled(kind, scope, inboundId)
	if err != nil {
		return nil, nil, err
	}
	out := make([]VpnInboundUser, 0, len(users))
	for _, u := range users {
		out = append(out, u.project())
	}
	return ib, out, nil
}

func (s *VpnInboundActionService) entitled(kind, scope string, inboundId int) (*model.VpnInbound, []vpnKindUser, error) {
	ib, err := s.resolveInbound(kind, scope, inboundId)
	if err != nil {
		return nil, nil, err
	}
	inbounds, err := s.loadKindInbounds(kind, scope)
	if err != nil {
		return nil, nil, err
	}
	users, err := s.loadKindUsers(kind, scope)
	if err != nil {
		return nil, nil, err
	}
	return ib, entitledAmong(users, kind, inboundId, inbounds), nil
}

// AttachCandidates returns the kind's users NOT entitled to the target
// inbound (the attach picker's rows).
func (s *VpnInboundActionService) AttachCandidates(kind, scope string, inboundId int) ([]VpnInboundUser, error) {
	if _, err := s.resolveInbound(kind, scope, inboundId); err != nil {
		return nil, err
	}
	inbounds, err := s.loadKindInbounds(kind, scope)
	if err != nil {
		return nil, err
	}
	users, err := s.loadKindUsers(kind, scope)
	if err != nil {
		return nil, err
	}
	out := []VpnInboundUser{}
	for _, u := range users {
		if !model.InboundIdsContain(EntitledInboundIds(u.stored, kind, inbounds), inboundId) {
			out = append(out, u.project())
		}
	}
	return out, nil
}

// mergedStored computes the stored entitlement string after setting one
// kind's share of a user row to newKindIds. OpenVPN/OpenConnect rows
// hold only their own kind's ids, so the stored list IS the kind list.
// The shared IPsec row mixes both kinds: ids of the other kind (and ids
// whose inbound no longer exists) are preserved verbatim.
func mergedStored(stored, kind string, inbounds []model.VpnInbound, newKindIds []int) string {
	if kind != model.VpnInboundKindIKEv2 && kind != model.VpnInboundKindL2TP {
		return model.FormatInboundIds(newKindIds)
	}
	kindOf := map[int]string{}
	for _, ib := range inbounds {
		kindOf[ib.Id] = ib.Kind
	}
	var out []int
	for _, id := range model.ParseInboundIds(stored) {
		if k, known := kindOf[id]; known && k == kind {
			continue // the target kind's share is replaced below
		}
		out = append(out, id)
	}
	out = append(out, newKindIds...)
	return model.FormatInboundIds(out)
}

// extendedStored returns the stored entitlement after adding inboundId
// to a user's entitlement for the kind. The kind's share is
// materialised from the EFFECTIVE entitlement first, so a user riding
// the default-inbound fallback keeps that access when a concrete id is
// added (the same rule the Clients form's edit sync applies).
func extendedStored(u vpnKindUser, kind string, inbounds []model.VpnInbound, inboundId int) string {
	effective := EntitledInboundIds(u.stored, kind, inbounds)
	if !model.InboundIdsContain(effective, inboundId) {
		effective = append(effective, inboundId)
	}
	return mergedStored(u.stored, kind, inbounds, effective)
}

// VpnAttachResult mirrors the Xray bulk-attach result shape.
type VpnAttachResult struct {
	Attached []string `json:"attached"`
	Skipped  []string `json:"skipped"`
	Errors   []string `json:"errors"`
}

// AttachUsers adds the target inbound to the named users' entitlements
// for the kind. Already-entitled and unknown names are skipped; a
// per-user failure is reported in Errors without stopping the rest.
func (s *VpnInboundActionService) AttachUsers(kind, scope string, inboundId int, names []string) (*VpnAttachResult, error) {
	if _, err := s.resolveInbound(kind, scope, inboundId); err != nil {
		return nil, err
	}
	inbounds, err := s.loadKindInbounds(kind, scope)
	if err != nil {
		return nil, err
	}
	users, err := s.loadKindUsers(kind, scope)
	if err != nil {
		return nil, err
	}
	byName := map[string]vpnKindUser{}
	for _, u := range users {
		byName[u.name] = u
	}
	result := &VpnAttachResult{Attached: []string{}, Skipped: []string{}, Errors: []string{}}
	seen := map[string]bool{}
	for _, raw := range names {
		name := strings.TrimSpace(raw)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		u, ok := byName[name]
		if !ok {
			result.Skipped = append(result.Skipped, name)
			continue
		}
		if model.InboundIdsContain(EntitledInboundIds(u.stored, kind, inbounds), inboundId) {
			result.Skipped = append(result.Skipped, name)
			continue
		}
		newStored := extendedStored(u, kind, inbounds, inboundId)
		if err := s.ops.setUserEntitlement(kind, u, newStored); err != nil {
			result.Errors = append(result.Errors, fmt.Sprintf("%s: %v", name, err))
			continue
		}
		// The gained inbound starts counting this user from now:
		// baseline it at their current counters so their history
		// does not appear on the row.
		syncVpnUserBaselines(vpnBaselineUserKind(kind), scope, u.name, u.stored, newStored, u.up, u.down)
		result.Attached = append(result.Attached, name)
	}
	return result, nil
}

// ResetInboundTraffic zeroes the up/down counters of every user
// entitled to the inbound, through each module's own per-user reset
// (so session bookkeeping matches a per-client reset). Counters live
// on the single per-kind user row: a user entitled to two inbounds of
// the kind is reset once, and the reset is visible from both inbounds —
// inherent to the data model, exactly like Xray's per-client counters
// are shared by every inbound the client is attached to.
func (s *VpnInboundActionService) ResetInboundTraffic(kind, scope string, inboundId int) (int, error) {
	_, users, err := s.entitled(kind, scope, inboundId)
	if err != nil {
		return 0, err
	}
	reset := 0
	var errs []error
	for _, u := range users {
		if err := s.ops.resetUserTraffic(kind, u.name); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", u.name, err))
			continue
		}
		reset++
		// The user's counters were just zeroed: re-baseline them for
		// THIS inbound at zero so the row reads 0 and counts only
		// fresh usage (their other inbounds keep their own baselines
		// and re-base themselves on the next stats pass).
		if db := database.GetDB(); db != nil {
			if err := upsertVpnBaseline(db, inboundId, vpnBaselineUserKind(kind), u.name, 0, 0); err != nil {
				logger.Warningf("vpn baselines: reset %d/%s: %v", inboundId, u.name, err)
			}
		}
	}
	return reset, errors.Join(errs...)
}

// CloneInbound duplicates a registry inbound under a new name and port
// and extends every entitled user's entitlement to the clone (user rows
// are never duplicated or deleted). The clone is never the default.
// The caller (the module controller) runs the kind's daemon sync for
// the returned row, exactly as on a fresh create — SyncOpenVPNInbound
// honours the copied enable flag, so a disabled source yields a stopped
// clone daemon.
func (s *VpnInboundActionService) CloneInbound(kind, scope, newName string, sourceId, newPort int) (*model.VpnInbound, error) {
	source, err := s.resolveInbound(kind, scope, sourceId)
	if err != nil {
		return nil, err
	}
	newName = strings.ToLower(strings.TrimSpace(newName))
	if !ValidVpnInboundName(newName) {
		return nil, fmt.Errorf("invalid inbound name %q: use 1-24 chars of a-z, 0-9, - or _", newName)
	}
	if newPort < 0 || newPort > 65535 {
		return nil, fmt.Errorf("invalid port %d", newPort)
	}
	if newPort > 0 {
		if err := s.checkPortFree(kind, scope, source, newPort); err != nil {
			return nil, err
		}
	}
	clone := &model.VpnInbound{
		Kind:       source.Kind,
		Name:       newName,
		Remark:     source.Remark,
		Port:       newPort,
		Proto:      source.Proto,
		Subnet:     source.Subnet,
		RemoteHost: source.RemoteHost,
		RemotePort: source.RemotePort,
		Settings:   source.Settings,
		Enable:     source.Enable,
		Scope:      source.Scope,
		IsDefault:  false,
	}
	if clone.Kind == model.VpnInboundKindOpenVPN {
		clone.Subnet = ""
	}
	// A remote port that merely mirrored the source's listen port
	// follows the clone's new port; an explicit distinct mapping (and
	// the 0 = "same as port" convention) is preserved.
	if clone.RemotePort != 0 && clone.RemotePort == source.Port && newPort != source.Port {
		clone.RemotePort = newPort
	}
	if err := NewVpnInboundService().CreateInbound(clone); err != nil {
		return nil, err
	}
	// CreateInbound may promote a first-of-kind/scope row to default;
	// a clone never is (its source always exists).
	if clone.IsDefault {
		clone.IsDefault = false
		db := database.GetDB()
		if db != nil {
			_ = db.Model(&model.VpnInbound{}).Where("id = ?", clone.Id).Update("is_default", false).Error
		}
	}

	inbounds, err := s.loadKindInbounds(kind, scope)
	if err != nil {
		return clone, err
	}
	users, err := s.loadKindUsers(kind, scope)
	if err != nil {
		return clone, err
	}
	var errs []error
	for _, u := range entitledAmong(users, kind, sourceId, inbounds) {
		newStored := extendedStored(u, kind, inbounds, clone.Id)
		if err := s.ops.setUserEntitlement(kind, u, newStored); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", u.name, err))
			continue
		}
		// The clone starts counting each extended user from now
		// (baseline at their current counters).
		syncVpnUserBaselines(vpnBaselineUserKind(kind), scope, u.name, u.stored, newStored, u.up, u.down)
	}
	return clone, errors.Join(errs...)
}

// checkPortFree rejects a clone port already bound by another registry
// inbound. TCP and UDP sockets are independent, so two OpenVPN rows
// sharing a number with different protos do not conflict (the panel's
// own TCP+UDP pairs rely on this); every other combination does.
func (s *VpnInboundActionService) checkPortFree(kind, scope string, source *model.VpnInbound, newPort int) error {
	db := database.GetDB()
	if db == nil {
		return errors.New("db not initialized")
	}
	var rows []model.VpnInbound
	if err := db.Where("port = ?", newPort).Find(&rows).Error; err != nil {
		return err
	}
	for _, row := range rows {
		if kind == model.VpnInboundKindOpenVPN && row.Kind == model.VpnInboundKindOpenVPN &&
			source.Proto != "" && row.Proto != "" && !strings.EqualFold(source.Proto, row.Proto) {
			continue
		}
		return fmt.Errorf("port %d is already used by the %s inbound '%s'", newPort, kindLabel(row.Kind), row.Name)
	}
	return nil
}

// ProfileURLSuffix returns the per-inbound profile/config download path
// (relative to a user's subscription URL) that the sub /info payload
// renders for this kind — the export's per-user config URL.
func ProfileURLSuffix(kind string, ib *model.VpnInbound) string {
	switch kind {
	case model.VpnInboundKindOpenVPN:
		return "/ovpn/" + ib.Name
	case model.VpnInboundKindOpenConnect:
		return "/openconnect-qr?inbound=" + ib.Name
	case model.VpnInboundKindIKEv2:
		return "/ikev2.mobileconfig?inbound=" + ib.Name
	case model.VpnInboundKindL2TP:
		return "/l2tp.mobileconfig"
	}
	return ""
}
