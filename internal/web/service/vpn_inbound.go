package service

import (
	"fmt"
	"regexp"
	"strings"

	"gorm.io/gorm"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

// VpnInboundService owns the multi-inbound registry shared by the
// standalone VPN modules (OpenVPN, OpenConnect, IKEv2, L2TP). It only
// manages the registry rows and entitlement semantics; rendering daemon
// configs and (re)starting units stays with each module's own service,
// which resolves inbounds through here.
//
// Compatibility contract: every module has exactly one default inbound
// (created by the migrateVpnDefaultInbounds migration). Any lookup with an
// unspecified id resolves to the default, so the pre-multi-inbound API
// surface — including the Telegram shop bot's nova_openvpn token API —
// keeps working unchanged.
type VpnInboundService struct{}

func NewVpnInboundService() *VpnInboundService { return &VpnInboundService{} }

var vpnInboundNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,23}$`)

// ValidVpnInboundName reports whether name is safe to embed in systemd unit
// instance names, config paths and filenames.
func ValidVpnInboundName(name string) bool {
	return vpnInboundNameRe.MatchString(name)
}

// ListInbounds returns the inbounds of one kind (or all kinds when kind is
// empty), defaults first.
func (s *VpnInboundService) ListInbounds(kind string) ([]model.VpnInbound, error) {
	return s.ListInboundsScoped(kind, "")
}

// ListInboundsScoped is ListInbounds restricted to one OpenVPN surface
// scope: OpenVPN rows are kept only when their effective scope matches;
// rows of every other kind pass through untouched (scopes exist only for
// OpenVPN). An empty scope disables filtering, exactly like ListInbounds.
func (s *VpnInboundService) ListInboundsScoped(kind string, scope string) ([]model.VpnInbound, error) {
	db := database.GetDB()
	q := db.Model(&model.VpnInbound{})
	if kind != "" {
		q = q.Where("kind = ?", kind)
	}
	var rows []model.VpnInbound
	if err := q.Order("kind ASC, is_default DESC, id ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	if scope == "" {
		return rows, nil
	}
	out := rows[:0]
	for _, row := range rows {
		if row.Kind == model.VpnInboundKindOpenVPN && row.EffectiveScope() != scope {
			continue
		}
		out = append(out, row)
	}
	return out, nil
}

// rowInScope reports whether a registry row is visible to a surface
// scope. Only OpenVPN rows are ever filtered.
func rowInScope(ib *model.VpnInbound, scope string) bool {
	if ib == nil || scope == "" {
		return true
	}
	if ib.Kind != model.VpnInboundKindOpenVPN {
		return true
	}
	return ib.EffectiveScope() == scope
}

// GetInbound loads one inbound by id.
func (s *VpnInboundService) GetInbound(id int) (*model.VpnInbound, error) {
	db := database.GetDB()
	var ib model.VpnInbound
	if err := db.First(&ib, id).Error; err != nil {
		return nil, err
	}
	return &ib, nil
}

// GetInboundByName loads one inbound of a kind by its slug name.
func (s *VpnInboundService) GetInboundByName(kind, name string) (*model.VpnInbound, error) {
	db := database.GetDB()
	var ib model.VpnInbound
	if err := db.Where("kind = ? AND name = ?", kind, name).First(&ib).Error; err != nil {
		return nil, err
	}
	return &ib, nil
}

// GetInboundScoped is GetInbound with a surface-scope check: an OpenVPN
// row owned by the other scope is reported as not found, so a surface
// can never address the other side's inbounds by id.
func (s *VpnInboundService) GetInboundScoped(id int, scope string) (*model.VpnInbound, error) {
	ib, err := s.GetInbound(id)
	if err != nil {
		return nil, err
	}
	if !rowInScope(ib, scope) {
		return nil, gorm.ErrRecordNotFound
	}
	return ib, nil
}

// GetInboundByNameScoped is GetInboundByName with the same scope check.
func (s *VpnInboundService) GetInboundByNameScoped(kind, name, scope string) (*model.VpnInbound, error) {
	ib, err := s.GetInboundByName(kind, name)
	if err != nil {
		return nil, err
	}
	if !rowInScope(ib, scope) {
		return nil, gorm.ErrRecordNotFound
	}
	return ib, nil
}

// DefaultInbound returns the kind's default inbound, or (nil, nil) when the
// module has none yet (fresh install before the migration ran).
func (s *VpnInboundService) DefaultInbound(kind string) (*model.VpnInbound, error) {
	return s.DefaultInboundScoped(kind, "")
}

// DefaultInboundScoped is DefaultInbound within one OpenVPN surface
// scope: OpenVPN has one default PER SCOPE, and a surface must only ever
// resolve its own. Other kinds ignore the scope (their single default
// is kind-wide, as before).
func (s *VpnInboundService) DefaultInboundScoped(kind string, scope string) (*model.VpnInbound, error) {
	db := database.GetDB()
	var rows []model.VpnInbound
	err := db.Where("kind = ? AND is_default = ?", kind, true).Find(&rows).Error
	if err != nil {
		return nil, err
	}
	for i := range rows {
		if rowInScope(&rows[i], scope) {
			return &rows[i], nil
		}
	}
	return nil, nil
}

// ResolveInbound implements the legacy-compat lookup: id <= 0 (or an id
// that does not belong to the kind) resolves to the kind's default inbound.
func (s *VpnInboundService) ResolveInbound(kind string, id int) (*model.VpnInbound, error) {
	if id > 0 {
		ib, err := s.GetInbound(id)
		if err == nil && ib.Kind == kind {
			return ib, nil
		}
	}
	return s.DefaultInbound(kind)
}

// ResolveInboundByRef accepts the reference forms the HTTP layer uses: an
// empty string (default), a numeric id, or an inbound name.
func (s *VpnInboundService) ResolveInboundByRef(kind, ref string) (*model.VpnInbound, error) {
	return s.ResolveInboundByRefScoped(kind, ref, "")
}

// ResolveInboundScoped is ResolveInbound within one surface scope: ids
// and the fallback default are resolved against that scope's rows only.
func (s *VpnInboundService) ResolveInboundScoped(kind string, id int, scope string) (*model.VpnInbound, error) {
	if id > 0 {
		ib, err := s.GetInboundScoped(id, scope)
		if err == nil && ib.Kind == kind {
			return ib, nil
		}
	}
	return s.DefaultInboundScoped(kind, scope)
}

// ResolveInboundByRefScoped is ResolveInboundByRef within one surface
// scope.
func (s *VpnInboundService) ResolveInboundByRefScoped(kind, ref string, scope string) (*model.VpnInbound, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return s.DefaultInboundScoped(kind, scope)
	}
	if id, err := atoiPositive(ref); err == nil {
		return s.ResolveInboundScoped(kind, id, scope)
	}
	if ib, err := s.GetInboundByNameScoped(kind, ref, scope); err == nil {
		return ib, nil
	}
	return s.DefaultInboundScoped(kind, scope)
}

// CreateInbound validates and inserts a new inbound. The first inbound of a
// kind automatically becomes its default. L2TP is capped at one inbound per
// host (shared strongSwan/xl2tpd stack), mirroring Ovira's constraint.
func (s *VpnInboundService) CreateInbound(in *model.VpnInbound) error {
	in.Name = strings.ToLower(strings.TrimSpace(in.Name))
	in.Kind = strings.TrimSpace(in.Kind)
	if !ValidVpnInboundName(in.Name) {
		return fmt.Errorf("invalid inbound name %q: use 1-24 chars of a-z, 0-9, - or _", in.Name)
	}
	switch in.Kind {
	case model.VpnInboundKindOpenVPN, model.VpnInboundKindOpenConnect,
		model.VpnInboundKindIKEv2, model.VpnInboundKindL2TP:
	default:
		return fmt.Errorf("unknown vpn inbound kind %q", in.Kind)
	}
	if in.Port < 0 || in.Port > 65535 || in.RemotePort < 0 || in.RemotePort > 65535 {
		return fmt.Errorf("invalid port")
	}
	// The IPsec kinds have no configurable listen port: IKEv2 and L2TP
	// share the strongSwan stack, whose IKE daemon always listens on
	// UDP 500. Record that port unconditionally (any supplied value is
	// meaningless for these kinds — nothing functional reads it) so
	// every list/export surface shows 500 instead of 0.
	if model.IsIPsecKind(in.Kind) {
		in.Port = model.VpnInboundIPsecPort
	}
	// The listen address (RemoteHost) is the custom share address clients
	// receive; "" means automatic (the panel resolves the server's public
	// address at delivery). Validate + normalise it with the same rules
	// the Xray share address uses: a bare host or IP, no scheme or port.
	remoteHost, err := normalizeInboundShareHost(in.RemoteHost)
	if err != nil {
		return fmt.Errorf("invalid listen address: %w", err)
	}
	in.RemoteHost = remoteHost
	// Scope normalisation: OpenVPN rows always carry an explicit scope
	// (anything not explicitly the module scope is the inbound scope);
	// other kinds never populate the column. Inbound-scope names may
	// not start with the module runtime prefix ("mod-"): module-scope
	// inbounds own the "mod-<name>" on-disk namespace (see
	// ovpnRuntimeName), and an inbound-scope row named "mod-x" would
	// collide with the module scope's row "x".
	if in.Kind == model.VpnInboundKindOpenVPN {
		if in.Scope != model.VpnScopeModule {
			in.Scope = model.VpnScopeInbound
		}
		if in.Scope == model.VpnScopeInbound && strings.HasPrefix(in.Name, openVPNModuleRuntimePrefix) {
			return fmt.Errorf("inbound name %q is reserved", in.Name)
		}
	} else {
		in.Scope = ""
	}
	db := database.GetDB()
	if in.Kind == model.VpnInboundKindOpenVPN {
		openVPNSubnetMu.Lock()
		defer openVPNSubnetMu.Unlock()
	}
	var count int64
	if err := db.Model(&model.VpnInbound{}).Where("kind = ?", in.Kind).Count(&count).Error; err != nil {
		return err
	}
	if in.Kind == model.VpnInboundKindL2TP && count >= 1 {
		return fmt.Errorf("only one L2TP inbound is supported per host (shared strongSwan/xl2tpd stack)")
	}
	var nameCount int64
	if err := db.Model(&model.VpnInbound{}).Where("kind = ? AND name = ?", in.Kind, in.Name).Count(&nameCount).Error; err != nil {
		return err
	}
	if nameCount > 0 {
		return fmt.Errorf("an inbound named %q already exists for %s", in.Name, in.Kind)
	}
	if in.Kind == model.VpnInboundKindOpenVPN {
		if err := requirePanelOpenVPNConfigOrAbsent(OvpnInboundConfPath(in)); err != nil {
			return err
		}
		subnet, err := reserveOpenVPNSubnet(db, in.Subnet, 0, "")
		if err != nil {
			return err
		}
		in.Subnet = subnet
		// OpenVPN defaults are per scope: the first inbound OF A SCOPE
		// becomes that scope's default.
		var siblings []model.VpnInbound
		if err := db.Where("kind = ?", in.Kind).Find(&siblings).Error; err != nil {
			return err
		}
		scopeCount := 0
		for _, sib := range siblings {
			if sib.EffectiveScope() == in.Scope {
				scopeCount++
			}
		}
		if scopeCount == 0 {
			in.IsDefault = true
		}
	} else if count == 0 {
		in.IsDefault = true
	}
	if err := db.Create(in).Error; err != nil {
		return err
	}
	// A fresh inbound starts its traffic accounting at zero: every
	// user entitled to it right now (for a new default, the fallback
	// riders included) is baselined at their current counters.
	baselineNewInboundUsers(in)
	return nil
}

// UpdateInbound saves editable fields of an inbound. Kind and Name are
// immutable (they are baked into unit names and config paths), and the
// default flag only moves through SetDefaultInbound.
func (s *VpnInboundService) UpdateInbound(in *model.VpnInbound) error {
	db := database.GetDB()
	openVPNSubnetMu.Lock()
	defer openVPNSubnetMu.Unlock()
	var current model.VpnInbound
	if err := db.First(&current, in.Id).Error; err != nil {
		return err
	}
	if in.Port < 0 || in.Port > 65535 || in.RemotePort < 0 || in.RemotePort > 65535 {
		return fmt.Errorf("invalid port")
	}
	// IPsec rows always read 500 (see CreateInbound): an edit payload
	// carrying 0 or a stale value must not revert the displayed port.
	if model.IsIPsecKind(current.Kind) {
		in.Port = model.VpnInboundIPsecPort
	}
	remoteHost, err := normalizeInboundShareHost(in.RemoteHost)
	if err != nil {
		return fmt.Errorf("invalid listen address: %w", err)
	}
	if current.Kind == model.VpnInboundKindOpenVPN {
		if err := requirePanelOpenVPNConfigOrAbsent(OvpnInboundConfPath(&current)); err != nil {
			return err
		}
		if strings.TrimSpace(in.Subnet) == "" || strings.TrimSpace(in.Subnet) == strings.TrimSpace(current.Subnet) {
			// Existing installations may have overlapping ranges. Keep
			// their saved subnet on unrelated edits or omitted fields.
			in.Subnet = current.Subnet
		} else {
			if openVPNInboundUsesLegacyLayout(&current) {
				return fmt.Errorf("the legacy OpenVPN server subnet is set in server.conf; move the other inbounds to separate subnets")
			}
			subnet, err := reserveOpenVPNSubnet(db, in.Subnet, current.Id, OvpnInboundConfPath(&current))
			if err != nil {
				return err
			}
			if err := validateOpenVPNSubnetChange(db, &current, subnet); err != nil {
				return err
			}
			in.Subnet = subnet
		}
	}
	updates := map[string]any{
		"remark":      in.Remark,
		"port":        in.Port,
		"proto":       in.Proto,
		"subnet":      in.Subnet,
		"remote_host": remoteHost,
		"remote_port": in.RemotePort,
		"settings":    in.Settings,
		"enable":      in.Enable,
	}
	return db.Model(&model.VpnInbound{}).Where("id = ?", in.Id).Updates(updates).Error
}

// SetDefaultInbound moves the default flag within a kind. For OpenVPN
// the flag moves only within the target's own scope — the other scope
// keeps its own default.
func (s *VpnInboundService) SetDefaultInbound(id int) error {
	db := database.GetDB()
	var target model.VpnInbound
	if err := db.First(&target, id).Error; err != nil {
		return err
	}
	return db.Transaction(func(tx *gorm.DB) error {
		clear := tx.Model(&model.VpnInbound{}).Where("kind = ?", target.Kind)
		if target.Kind == model.VpnInboundKindOpenVPN {
			clear = clear.Where("scope = ?", target.EffectiveScope())
		}
		if err := clear.Update("is_default", false).Error; err != nil {
			return err
		}
		return tx.Model(&model.VpnInbound{}).
			Where("id = ?", id).
			Update("is_default", true).Error
	})
}

// DeleteInbound removes an inbound row. Any inbound may be deleted,
// including a kind's default: when a successor exists — the oldest
// remaining inbound of the same kind, and for OpenVPN of the same
// surface scope, since the two scopes are separate worlds that never
// inherit each other's default — it inherits the flag inside the same
// transaction, so legacy lookups keep resolving. When no successor
// exists the kind/scope is simply left with no inbound at all (and no
// default): the protocol stops being served, which is exactly what an
// admin deleting its last inbound asked for. Entitlement references on
// user rows are left in place either way — users are NEVER deleted or
// mutated by an inbound delete: their stored ids simply stop matching,
// and an empty effective entitlement falls back to the (new) default
// inbound when one exists.
func (s *VpnInboundService) DeleteInbound(id int) error {
	db := database.GetDB()
	deletedModuleRow := false
	deletedKind := ""
	deletedScope := ""
	promotedId := 0
	err := db.Transaction(func(tx *gorm.DB) error {
		var ib model.VpnInbound
		if err := tx.First(&ib, id).Error; err != nil {
			return err
		}
		deletedKind = ib.Kind
		deletedScope = ib.EffectiveScope()
		// Hosts attached to this inbound die with it — the VPN mirror
		// of the Xray cascade. Plain delete, no tombstones: VPN hosts
		// are never bound by client host rules. The kind in the
		// predicate keeps an Xray host sharing the numeric id safe.
		if err := tx.Where("inbound_id = ? AND inbound_kind = ?", id, ib.Kind).
			Delete(&model.Host{}).Error; err != nil {
			return err
		}
		deletedModuleRow = ib.Kind == model.VpnInboundKindOpenVPN &&
			ib.EffectiveScope() == model.VpnScopeModule
		if !ib.IsDefault {
			return tx.Delete(&model.VpnInbound{}, id).Error
		}
		var siblings []model.VpnInbound
		if err := tx.Where("kind = ? AND id <> ?", ib.Kind, ib.Id).
			Order("id ASC").Find(&siblings).Error; err != nil {
			return err
		}
		var successor *model.VpnInbound
		var scopeIds []int
		for i := range siblings {
			if ib.Kind == model.VpnInboundKindOpenVPN &&
				siblings[i].EffectiveScope() != ib.EffectiveScope() {
				continue
			}
			scopeIds = append(scopeIds, siblings[i].Id)
			if successor == nil {
				successor = &siblings[i]
			}
		}
		if successor == nil {
			// The last inbound of its kind/scope: delete it and leave
			// the kind/scope empty. There is nothing to promote.
			return tx.Delete(&model.VpnInbound{}, id).Error
		}
		promotedId = successor.Id
		// Promote the successor SetDefault-style (clear the flag within
		// the kind/scope, then set it on the successor) and delete the
		// target, atomically.
		if err := tx.Model(&model.VpnInbound{}).
			Where("id IN ?", scopeIds).
			Update("is_default", false).Error; err != nil {
			return err
		}
		if err := tx.Model(&model.VpnInbound{}).
			Where("id = ?", successor.Id).
			Update("is_default", true).Error; err != nil {
			return err
		}
		return tx.Delete(&model.VpnInbound{}, id).Error
	})
	if err != nil {
		return err
	}
	// The deleted inbound's traffic baselines are orphans now; the
	// promoted successor (if any) baselines its fallback riders so it
	// does not inherit their history.
	deleteVpnBaselinesForInbound(id)
	if promotedId > 0 {
		scope := ""
		if deletedKind == model.VpnInboundKindOpenVPN {
			scope = deletedScope
		}
		baselinePromotedUsers(deletedKind, scope, promotedId)
	}
	if deletedModuleRow {
		// A module-scope row existed and an admin removed it: the
		// module surface has been initialised, so its lazy default
		// bootstrap must never resurrect a row behind the admin's
		// back (see ensureModuleDefaultInbound).
		markModuleBootstrapped()
	} else if deletedKind != "" {
		// Same principle for the startup migration's per-kind
		// bootstrap: a kind an admin has deleted inbounds from is
		// initialised, so a restart must not resurrect its default
		// when the delete emptied the kind (see
		// database.VpnBootstrappedSettingKey).
		_ = setOpenVPNSetting(database.VpnBootstrappedSettingKey(deletedKind), "1")
	}
	return err
}

// --- entitlement semantics -------------------------------------------------

// EntitledInboundIds resolves a user row's stored entitlement to the
// concrete inbound ids it may use within one kind: the stored list filtered
// to that kind, or — when the stored list names nothing of this kind — the
// kind's default inbound. This is what makes pre-multi-inbound rows (empty
// list) and rows entitled only to sibling kinds (L2TP users carry IKEv2 +
// L2TP ids in one list) behave exactly as before.
func EntitledInboundIds(stored string, kind string, inbounds []model.VpnInbound) []int {
	ids := model.ParseInboundIds(stored)
	byId := map[int]model.VpnInbound{}
	var defaultId int
	for _, ib := range inbounds {
		if ib.Kind != kind {
			continue
		}
		byId[ib.Id] = ib
		if ib.IsDefault {
			defaultId = ib.Id
		}
	}
	var out []int
	for _, id := range ids {
		if _, ok := byId[id]; ok {
			out = append(out, id)
		}
	}
	if len(out) == 0 && defaultId > 0 {
		out = []int{defaultId}
	}
	return out
}

// UserEntitledTo reports whether the stored entitlement covers inbound.
func UserEntitledTo(stored string, inbound *model.VpnInbound, inbounds []model.VpnInbound) bool {
	if inbound == nil {
		return false
	}
	for _, id := range EntitledInboundIds(stored, inbound.Kind, inbounds) {
		if id == inbound.Id {
			return true
		}
	}
	return false
}

func atoiPositive(s string) (int, error) {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, fmt.Errorf("not a number")
		}
		n = n*10 + int(c-'0')
	}
	if n <= 0 {
		return 0, fmt.Errorf("not positive")
	}
	return n, nil
}
