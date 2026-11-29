package service

import (
	"errors"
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
	db := database.GetDB()
	q := db.Model(&model.VpnInbound{})
	if kind != "" {
		q = q.Where("kind = ?", kind)
	}
	var rows []model.VpnInbound
	if err := q.Order("kind ASC, is_default DESC, id ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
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

// DefaultInbound returns the kind's default inbound, or (nil, nil) when the
// module has none yet (fresh install before the migration ran).
func (s *VpnInboundService) DefaultInbound(kind string) (*model.VpnInbound, error) {
	db := database.GetDB()
	var ib model.VpnInbound
	err := db.Where("kind = ? AND is_default = ?", kind, true).First(&ib).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &ib, nil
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
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return s.DefaultInbound(kind)
	}
	if id, err := atoiPositive(ref); err == nil {
		return s.ResolveInbound(kind, id)
	}
	if ib, err := s.GetInboundByName(kind, ref); err == nil {
		return ib, nil
	}
	return s.DefaultInbound(kind)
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
	db := database.GetDB()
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
	if count == 0 {
		in.IsDefault = true
	}
	return db.Create(in).Error
}

// UpdateInbound saves editable fields of an inbound. Kind and Name are
// immutable (they are baked into unit names and config paths), and the
// default flag only moves through SetDefaultInbound.
func (s *VpnInboundService) UpdateInbound(in *model.VpnInbound) error {
	db := database.GetDB()
	var current model.VpnInbound
	if err := db.First(&current, in.Id).Error; err != nil {
		return err
	}
	if in.Port < 0 || in.Port > 65535 || in.RemotePort < 0 || in.RemotePort > 65535 {
		return fmt.Errorf("invalid port")
	}
	updates := map[string]any{
		"remark":      in.Remark,
		"port":        in.Port,
		"proto":       in.Proto,
		"subnet":      in.Subnet,
		"remote_host": in.RemoteHost,
		"remote_port": in.RemotePort,
		"settings":    in.Settings,
		"enable":      in.Enable,
	}
	return db.Model(&model.VpnInbound{}).Where("id = ?", in.Id).Updates(updates).Error
}

// SetDefaultInbound moves the default flag within a kind.
func (s *VpnInboundService) SetDefaultInbound(id int) error {
	db := database.GetDB()
	var target model.VpnInbound
	if err := db.First(&target, id).Error; err != nil {
		return err
	}
	return db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&model.VpnInbound{}).
			Where("kind = ?", target.Kind).
			Update("is_default", false).Error; err != nil {
			return err
		}
		return tx.Model(&model.VpnInbound{}).
			Where("id = ?", id).
			Update("is_default", true).Error
	})
}

// DeleteInbound removes an inbound row. The default inbound of a kind can
// never be deleted (legacy API calls resolve to it). Entitlement references
// on user rows are left in place: they simply stop matching, and an empty
// effective entitlement falls back to the default inbound.
func (s *VpnInboundService) DeleteInbound(id int) error {
	db := database.GetDB()
	var ib model.VpnInbound
	if err := db.First(&ib, id).Error; err != nil {
		return err
	}
	if ib.IsDefault {
		return fmt.Errorf("the default %s inbound cannot be deleted", ib.Kind)
	}
	return db.Delete(&model.VpnInbound{}, id).Error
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
