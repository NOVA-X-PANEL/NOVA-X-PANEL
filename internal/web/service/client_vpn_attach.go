package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

// ClientVpnInboundSelection is the per-kind VPN registry inbound
// selection the main Clients form submits alongside the Xray inbound
// ids: one picker, every inbound kind (Ovira's model). The four module
// kinds are openvpn, openconnect, ikev2 and l2tp; ikev2+l2tp share one
// credential row (the L2TP/IPsec stack), exactly as in the unified
// customer flow.
//
// Presence is tracked per kind: a kind whose key appears in the payload
// (even with an empty list) is "represented" and participates in edit
// syncs, while an absent kind is left completely untouched. That is
// what lets a caller who cannot see a module kind (the picker only
// offers kinds the unified-inbounds endpoint returns for their role)
// edit a client without silently detaching that kind's module row.
type ClientVpnInboundSelection struct {
	OpenVPN     []int `json:"openvpn"`
	OpenConnect []int `json:"openconnect"`
	IKEv2       []int `json:"ikev2"`
	L2TP        []int `json:"l2tp"`

	present map[string]bool
}

// ModuleCredentials is one module row's explicit username/password,
// as collected by the clients form for a kind whose inbounds sign
// users in with credentials the admin chooses (today: OpenVPN
// username+password inbounds).
type ModuleCredentials struct {
	Username string `json:"username"`
	Password string `json:"password"`
	// CertOnly (fixed13) is the explicit certificate-only choice: on
	// create it makes the OpenVPN row certificate-only (both fields
	// empty); on edit it switches an existing row to certificate-only
	// (stored password cleared, username/identity unchanged).
	CertOnly bool `json:"certOnly"`
}

// ClientVpnCredentials carries the per-kind explicit module
// credentials submitted alongside ClientVpnInboundSelection. Kinds
// without an entry keep the legacy behaviour (shared derived name +
// shared/generated password).
type ClientVpnCredentials struct {
	OpenVPN *ModuleCredentials `json:"openvpn,omitempty"`
}

// OpenVPNOrNil returns the OpenVPN credentials entry, nil-safe.
func (c *ClientVpnCredentials) OpenVPNOrNil() *ModuleCredentials {
	if c == nil {
		return nil
	}
	return c.OpenVPN
}

// vpnSelectionKinds lists the selection's kind keys in canonical order.
var vpnSelectionKinds = []string{
	model.VpnInboundKindOpenVPN,
	model.VpnInboundKindOpenConnect,
	model.VpnInboundKindIKEv2,
	model.VpnInboundKindL2TP,
}

// Ids returns the selected inbound ids for one kind (nil when absent).
func (s *ClientVpnInboundSelection) Ids(kind string) []int {
	if s == nil {
		return nil
	}
	switch kind {
	case model.VpnInboundKindOpenVPN:
		return s.OpenVPN
	case model.VpnInboundKindOpenConnect:
		return s.OpenConnect
	case model.VpnInboundKindIKEv2:
		return s.IKEv2
	case model.VpnInboundKindL2TP:
		return s.L2TP
	}
	return nil
}

// Present reports whether the kind was represented in the payload (or
// marked present server-side), as opposed to not mentioned at all.
func (s *ClientVpnInboundSelection) Present(kind string) bool {
	if s == nil {
		return false
	}
	if s.present != nil {
		return s.present[kind]
	}
	// Selections built by hand (tests, internal callers) without the
	// JSON path: a non-nil slice counts as represented.
	switch kind {
	case model.VpnInboundKindOpenVPN:
		return s.OpenVPN != nil
	case model.VpnInboundKindOpenConnect:
		return s.OpenConnect != nil
	case model.VpnInboundKindIKEv2:
		return s.IKEv2 != nil
	case model.VpnInboundKindL2TP:
		return s.L2TP != nil
	}
	return false
}

// MarkPresent records a kind as represented (server-side construction).
func (s *ClientVpnInboundSelection) MarkPresent(kind string) {
	if s.present == nil {
		s.present = map[string]bool{}
	}
	s.present[kind] = true
}

// Any reports whether any represented kind selects at least one inbound.
func (s *ClientVpnInboundSelection) Any() bool {
	if s == nil {
		return false
	}
	for _, kind := range vpnSelectionKinds {
		if s.Present(kind) && len(s.Ids(kind)) > 0 {
			return true
		}
	}
	return false
}

// UnmarshalJSON records which kind keys were present in the payload so
// edit sync can distinguish "detach this kind" (key present, list
// empty) from "do not touch this kind" (key absent).
func (s *ClientVpnInboundSelection) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	s.present = map[string]bool{}
	for _, kind := range vpnSelectionKinds {
		rawIds, ok := raw[kind]
		if !ok {
			continue
		}
		s.present[kind] = true
		if string(rawIds) == "null" {
			continue
		}
		var ids []int
		if err := json.Unmarshal(rawIds, &ids); err != nil {
			return fmt.Errorf("vpnInboundIds.%s: %w", kind, err)
		}
		switch kind {
		case model.VpnInboundKindOpenVPN:
			s.OpenVPN = ids
		case model.VpnInboundKindOpenConnect:
			s.OpenConnect = ids
		case model.VpnInboundKindIKEv2:
			s.IKEv2 = ids
		case model.VpnInboundKindL2TP:
			s.L2TP = ids
		}
	}
	return nil
}

// MarshalJSON emits only the represented kinds, so an export/import
// round trip preserves the presence semantics.
func (s ClientVpnInboundSelection) MarshalJSON() ([]byte, error) {
	out := map[string][]int{}
	for _, kind := range vpnSelectionKinds {
		if s.Present(kind) {
			ids := s.Ids(kind)
			if ids == nil {
				ids = []int{}
			}
			out[kind] = ids
		}
	}
	return json.Marshal(out)
}

// --- plan unit mapping ----------------------------------------------------

// moduleGBFromBytes maps the Xray client's byte-denominated TotalGB to
// the module rows' GB-denominated one, using the same convention as the
// clients controller's long-standing OpenVPN association: a positive
// sub-GB plan still grants 1 GB rather than silently becoming
// unlimited-or-nothing.
func moduleGBFromBytes(totalBytes int64) int64 {
	if totalBytes <= 0 {
		return 0
	}
	gb := totalBytes / (1024 * 1024 * 1024)
	if gb == 0 {
		gb = 1
	}
	return gb
}

// moduleExpiryFromClient maps the Xray client's expiry to the module
// rows' absolute-ms expiry. The Xray side also encodes a delayed start
// as a negative duration; module rows have no such encoding, so a
// delayed start becomes an absolute expiry that far in the future.
func moduleExpiryFromClient(expiryMs int64) int64 {
	if expiryMs < 0 {
		return time.Now().UnixMilli() + (-expiryMs)
	}
	return expiryMs
}

// ModuleClientName derives the module-row name for an Xray client: the
// client's email run through the same sanitizer the panel has always
// used for email-derived OpenVPN accounts (lowercased, [a-z0-9_-],
// max 32 chars, with a deterministic "u_<subId>" fallback when the
// email does not survive sanitizing). Every module validates names
// against the same rules, so one derived name serves all of them.
func ModuleClientName(email, subId string) string {
	return SanitizeOpenVPNClientName(email, subId)
}

// --- identity resolution ----------------------------------------------------

// moduleRowsForIdentity finds the module rows belonging to one combined
// subscription identity. The matching mirrors the subscription layer's
// folding rule (internal/sub/combined.go): a row matches when its
// sub_id equals the identity's SubId, or its name/email equals the
// SubId, the client's email, or the derived module name.
func moduleRowsForIdentity(subId, email string) (ovpn *model.OpenVPNUser, oc *model.OpenConnectUser, l2tp *model.L2TPUser) {
	db := database.GetDB()
	if db == nil || subId == "" {
		return nil, nil, nil
	}
	name := ModuleClientName(email, subId)
	match := func(m any, dest any) bool {
		q := db.Model(m).
			Where("sub_id = ?", subId).
			Or("name IN ?", []string{subId, email, name}).
			Or("email IN ?", []string{subId, email})
		return q.First(dest).Error == nil
	}
	// OpenVPN rows fold into a unified identity only when they belong
	// to the INBOUND scope: a module-scope user with a matching name or
	// sub_id is the legacy module section's own customer and must never
	// surface in the Clients page, the client form or the subscription.
	var ovpnRows []model.OpenVPNUser
	q := db.Model(&model.OpenVPNUser{}).
		Where("sub_id = ?", subId).
		Or("name IN ?", []string{subId, email, name}).
		Or("email IN ?", []string{subId, email})
	if err := q.Find(&ovpnRows).Error; err == nil {
		for i := range ovpnRows {
			if ovpnRows[i].EffectiveScope() == model.VpnScopeInbound {
				ovpn = &ovpnRows[i]
				break
			}
		}
	}
	var c model.OpenConnectUser
	if match(&model.OpenConnectUser{}, &c) && c.Id > 0 {
		oc = &c
	}
	var l model.L2TPUser
	if match(&model.L2TPUser{}, &l) && l.Id > 0 {
		l2tp = &l
	}
	return ovpn, oc, l2tp
}

// ModuleUsageForIdentity sums the usage counters of every VPN module
// row belonging to an identity (all kinds; OpenVPN rows count only
// when they are INBOUND-scope, like the Clients page), mirroring the
// subscription fold. The record-addressed detail payload uses it so
// its usedTraffic agrees with /info instead of showing Xray-only
// zeros for a folded identity (D1).
func (s *UnifiedClientService) ModuleUsageForIdentity(subId, email string) (up, down int64) {
	db := database.GetDB()
	if db == nil || subId == "" {
		return 0, 0
	}
	name := ModuleClientName(email, subId)
	keys := []string{subId, email, name}
	match := func(m any) []int64 {
		var rows []struct {
			Up   int64
			Down int64
		}
		_ = db.Model(m).Select("up, down").
			Where("sub_id = ?", subId).
			Or("name IN ?", keys).
			Or("email IN ?", keys).
			Find(&rows).Error
		out := []int64{0, 0}
		for _, r := range rows {
			out[0] += r.Up
			out[1] += r.Down
		}
		return out
	}
	// OpenVPN rows need the scope filter, so they are summed
	// separately; OpenConnect and L2TP have no module scope.
	var ovpn []model.OpenVPNUser
	_ = db.Where("sub_id = ?", subId).
		Or("name IN ?", keys).
		Or("email IN ?", keys).
		Find(&ovpn).Error
	for _, u := range ovpn {
		if u.EffectiveScope() != model.VpnScopeInbound {
			continue
		}
		up += u.Up
		down += u.Down
	}
	oc := match(&model.OpenConnectUser{})
	up += oc[0]
	down += oc[1]
	l2tp := match(&model.L2TPUser{})
	up += l2tp[0]
	down += l2tp[1]
	return up, down
}

// GetClientVpnAttachments resolves a client's current VPN inbound
// attachments for the edit form: every kind is present in the result,
// with the row's entitlement resolved to concrete inbound ids (the
// stored list, or the kind's default inbound when the stored list names
// nothing of that kind — the modules' standing entitlement semantics).
func (s *UnifiedClientService) GetClientVpnAttachments(subId, email string) (*ClientVpnInboundSelection, error) {
	sel := &ClientVpnInboundSelection{
		OpenVPN:     []int{},
		OpenConnect: []int{},
		IKEv2:       []int{},
		L2TP:        []int{},
	}
	for _, kind := range vpnSelectionKinds {
		sel.MarkPresent(kind)
	}
	if subId == "" {
		return sel, nil
	}
	ovpn, oc, l2tp := moduleRowsForIdentity(subId, email)
	if ovpn == nil && oc == nil && l2tp == nil {
		return sel, nil
	}
	inbounds, err := NewVpnInboundService().ListInboundsScoped("", model.VpnScopeInbound)
	if err != nil {
		return nil, err
	}
	if ovpn != nil {
		sel.OpenVPN = EntitledInboundIds(ovpn.InboundIds, model.VpnInboundKindOpenVPN, inbounds)
	}
	if oc != nil {
		sel.OpenConnect = EntitledInboundIds(oc.InboundIds, model.VpnInboundKindOpenConnect, inbounds)
	}
	if l2tp != nil {
		sel.IKEv2 = EntitledInboundIds(l2tp.InboundIds, model.VpnInboundKindIKEv2, inbounds)
		sel.L2TP = EntitledInboundIds(l2tp.InboundIds, model.VpnInboundKindL2TP, inbounds)
	}
	return sel, nil
}

// --- create -----------------------------------------------------------------

// AttachModulesToClient provisions the module rows for a client that
// was just created through the main Clients API: the unified creation
// orchestration (fail-fast validation, all-or-nothing with rollback)
// driven with the client's own identity — SubId shared, email carried
// on the Xray record, module name derived from the email, plan mapped
// from the client's byte/ms units to the modules' GB/ms units. The
// password is the caller-provided one, or generated server-side by the
// unified flow when empty.
func (s *UnifiedClientService) AttachModulesToClient(email, subId, password string, totalBytes, expiryMs int64, limitIp int, sel *ClientVpnInboundSelection, creds *ClientVpnCredentials, ownerAdminId int) (*UnifiedClientResult, error) {
	if sel == nil || !sel.Any() {
		return nil, errors.New("no VPN inbounds selected")
	}
	req := UnifiedClientRequest{
		Name:                  ModuleClientName(email, subId),
		Password:              password,
		TotalGB:               moduleGBFromBytes(totalBytes),
		ExpiryTime:            moduleExpiryFromClient(expiryMs),
		LimitIP:               limitIp,
		SubId:                 subId,
		OpenVPNInboundIds:     sel.Ids(model.VpnInboundKindOpenVPN),
		OpenConnectInboundIds: sel.Ids(model.VpnInboundKindOpenConnect),
		IKEv2InboundIds:       sel.Ids(model.VpnInboundKindIKEv2),
		L2TPInboundIds:        sel.Ids(model.VpnInboundKindL2TP),
	}
	// fixed13: the OpenVPN credential entry decides the row's auth
	// mode. No entry (or an entry with both fields empty / certOnly
	// set) is the admin's explicit certificate-only choice; a complete
	// pair is an explicit username+password entry; a mixed entry is
	// refused by CreateUnifiedClient's explicit-creds validation.
	switch oc := creds.OpenVPNOrNil(); {
	case oc == nil:
		req.OpenVPNCertOnly = true
	case oc.CertOnly || (strings.TrimSpace(oc.Username) == "" && oc.Password == ""):
		req.OpenVPNCertOnly = true
	default:
		req.OpenVPNExplicitCreds = true
		req.OpenVPNName = oc.Username
		req.OpenVPNPassword = oc.Password
	}
	return s.CreateUnifiedClient(req, ownerAdminId)
}

// GetClientOpenVPNCredentials returns the client's existing OpenVPN
// row credentials (username + current password) for the edit form, or
// false when the identity has no OpenVPN row.
func (s *UnifiedClientService) GetClientOpenVPNCredentials(subId, email string) (*ModuleCredentials, bool) {
	ovpn, _, _ := moduleRowsForIdentity(subId, email)
	if ovpn == nil {
		return nil, false
	}
	return &ModuleCredentials{Username: ovpn.Name, Password: ovpn.Password, CertOnly: ovpn.CertOnly}, true
}

// --- edit sync ---------------------------------------------------------------

// SyncClientVpnAttachments reconciles a client's module rows with a
// submitted selection, per represented kind: a kind with selected
// inbounds gets a row (created with the client's current plan when
// missing) or its entitlement replaced; a kind whose selection is
// empty loses its row (access revoked); kinds absent from the
// selection are not touched. IKEv2 and L2TP share one credential row,
// so they sync as one unit whose entitlement is the union of both
// lists — the row is deleted only when both are empty.
//
// Failures are collected per module and returned joined, naming the
// module that failed; the other modules' changes stand (the caller
// reports a partial success, mirroring the create flow).
func (s *UnifiedClientService) SyncClientVpnAttachments(subId, email string, sel *ClientVpnInboundSelection, creds *ClientVpnCredentials, totalBytes, expiryMs int64, limitIp int, ownerAdminId int) error {
	if sel == nil {
		return nil
	}
	db := database.GetDB()
	if db == nil {
		return errors.New("db not initialized")
	}
	if subId == "" {
		return errors.New("client subscription id is required")
	}

	// Validate every represented kind's ids before changing anything.
	cleaned := map[string][]int{}
	for _, kind := range vpnSelectionKinds {
		if !sel.Present(kind) {
			continue
		}
		ids, err := validateUnifiedInboundIds(sel.Ids(kind), kind, kindLabel(kind))
		if err != nil {
			return err
		}
		cleaned[kind] = ids
	}

	ovpnRow, ocRow, l2tpRow := moduleRowsForIdentity(subId, email)
	name := ModuleClientName(email, subId)
	totalGB := moduleGBFromBytes(totalBytes)
	expiry := moduleExpiryFromClient(expiryMs)

	var errs []error

	if sel.Present(model.VpnInboundKindOpenVPN) {
		ids := cleaned[model.VpnInboundKindOpenVPN]
		oc := creds.OpenVPNOrNil()
		switch {
		case len(ids) == 0 && ovpnRow != nil:
			if err := s.ops.deleteOpenVPN(ovpnRow.Name); err != nil {
				errs = append(errs, fmt.Errorf("OpenVPN: %w", err))
			}
		case len(ids) > 0 && ovpnRow == nil:
			// A row created by an edit follows the same fixed13
			// rule as a create: no credential entry (or an empty /
			// certOnly one) yields a certificate-only row — NOT a
			// generated password; a complete pair yields exactly
			// those credentials; a mixed entry is an error.
			createName, createPassword := name, ""
			certOnly := true
			mixed := false
			if oc != nil && !oc.CertOnly {
				u, p := strings.TrimSpace(oc.Username), oc.Password
				switch {
				case u == "" && p == "":
					// certificate-only, as above
				case u != "" && p != "":
					createName, createPassword, certOnly = u, p, false
				default:
					mixed = true
				}
			}
			switch {
			case mixed:
				errs = append(errs, errors.New("OpenVPN: username and password must be provided together"))
			default:
				if err := s.checkModuleNameFree(&model.OpenVPNUser{}, createName, "OpenVPN"); err != nil {
					errs = append(errs, err)
				} else if err := s.ops.createOpenVPN(createName, createPassword, totalGB, expiry, limitIp, subId, ids, ownerAdminId); err != nil {
					errs = append(errs, fmt.Errorf("OpenVPN: %w", err))
				} else if certOnly && s.ops.setOpenVPNCertOnly != nil {
					if err := s.ops.setOpenVPNCertOnly(createName); err != nil {
						errs = append(errs, fmt.Errorf("OpenVPN: %w", err))
					}
				}
			}
		case len(ids) > 0:
			if err := s.ops.setOpenVPNInbounds(ovpnRow.Name, ids); err != nil {
				errs = append(errs, fmt.Errorf("OpenVPN: %w", err))
			} else if oc != nil && oc.CertOnly {
				// Explicit certificate-only switch: set the marker,
				// clear the stored password; the username (the row's
				// identity) is unchanged.
				if s.ops.setOpenVPNCertOnly != nil {
					if err := s.ops.setOpenVPNCertOnly(ovpnRow.Name); err != nil {
						errs = append(errs, fmt.Errorf("OpenVPN: %w", err))
					}
				}
			} else if oc != nil && oc.Password != "" && oc.Password != ovpnRow.Password {
				// The username is the row's identity and stays fixed;
				// only the password follows the form. Setting one
				// also clears certificate-only mode (the op does).
				if err := s.ops.setOpenVPNPassword(ovpnRow.Name, oc.Password); err != nil {
					errs = append(errs, fmt.Errorf("OpenVPN: %w", err))
				}
			}
			// creds==nil, or certOnly==false with an empty/unchanged
			// password: credentials and mode stay exactly as stored —
			// a plain edit never flips the auth mode.
		}
	}

	if sel.Present(model.VpnInboundKindOpenConnect) {
		ids := cleaned[model.VpnInboundKindOpenConnect]
		switch {
		case len(ids) == 0 && ocRow != nil:
			if err := s.ops.deleteOpenConnect(ocRow.Name); err != nil {
				errs = append(errs, fmt.Errorf("OpenConnect: %w", err))
			}
		case len(ids) > 0 && ocRow == nil:
			if err := s.checkModuleNameFree(&model.OpenConnectUser{}, name, "OpenConnect"); err != nil {
				errs = append(errs, err)
			} else if err := s.ops.createOpenConnect(name, RandomOpenVPNSubId(), totalGB, expiry, limitIp, subId, ids, ownerAdminId); err != nil {
				errs = append(errs, fmt.Errorf("OpenConnect: %w", err))
			}
		case len(ids) > 0:
			if err := s.ops.setOpenConnectInbounds(ocRow.Name, ids); err != nil {
				errs = append(errs, fmt.Errorf("OpenConnect: %w", err))
			}
		}
	}

	// The IPsec stack syncs as one unit when either of its kinds is
	// represented; the unrepresented kind keeps its current share of
	// the row's entitlement.
	if sel.Present(model.VpnInboundKindIKEv2) || sel.Present(model.VpnInboundKindL2TP) {
		ikev2Ids, l2tpIds := cleaned[model.VpnInboundKindIKEv2], cleaned[model.VpnInboundKindL2TP]
		if !sel.Present(model.VpnInboundKindIKEv2) || !sel.Present(model.VpnInboundKindL2TP) {
			current, err := s.GetClientVpnAttachments(subId, email)
			if err != nil {
				return err
			}
			if !sel.Present(model.VpnInboundKindIKEv2) {
				ikev2Ids = current.IKEv2
			}
			if !sel.Present(model.VpnInboundKindL2TP) {
				l2tpIds = current.L2TP
			}
		}
		union := append(append([]int{}, ikev2Ids...), l2tpIds...)
		switch {
		case len(union) == 0 && l2tpRow != nil:
			if err := s.ops.deleteIPSec(l2tpRow.Name); err != nil {
				errs = append(errs, fmt.Errorf("L2TP/IPsec: %w", err))
			}
		case len(union) > 0 && l2tpRow == nil:
			if err := s.checkModuleNameFree(&model.L2TPUser{}, name, "L2TP/IPsec"); err != nil {
				errs = append(errs, err)
			} else if err := s.ops.createIPSec(name, RandomOpenVPNSubId(), totalGB, expiry, limitIp, subId, union, ownerAdminId); err != nil {
				errs = append(errs, fmt.Errorf("L2TP/IPsec: %w", err))
			}
		case len(union) > 0:
			if err := s.ops.setIPSecInbounds(l2tpRow.Name, union); err != nil {
				errs = append(errs, fmt.Errorf("L2TP/IPsec: %w", err))
			}
		}
	}

	return errors.Join(errs...)
}

// --- delete cascade ---------------------------------------------------------

// moduleRowsForDelete finds EVERY module row belonging to one client
// identity, for the delete cascade. It deliberately differs from
// moduleRowsForIdentity (the attach / hydrate / display resolver) in
// two ways:
//
//   - It returns all matching rows per kind, not just the first: an
//     identity can own several rows of one kind under different names
//     (matched via different keys), and every one must go.
//   - It includes module-scope OpenVPN rows. The display surfaces
//     keep the two OpenVPN scopes strictly separate, but a delete is
//     about the identity, not the surface: the unified-create name
//     check counts OpenVPN rows across ALL scopes (the name column
//     is unique table-wide), so a module-scope row left behind by a
//     Clients-page delete permanently blocks re-creating that name
//     ("client 'ksmrx' already exists in OpenVPN") and keeps a ghost
//     account alive on the module surface.
//
// The matching keys are the identity rule's: sub_id equals the
// identity's SubId, or name/email equals the SubId, the client's
// email, or the derived module name.
func moduleRowsForDelete(subId, email string) (ovpn []model.OpenVPNUser, oc []model.OpenConnectUser, l2tp []model.L2TPUser) {
	db := database.GetDB()
	if db == nil || subId == "" {
		return nil, nil, nil
	}
	name := ModuleClientName(email, subId)
	find := func(m any, dest any) {
		_ = db.Model(m).
			Where("sub_id = ?", subId).
			Or("name IN ?", []string{subId, email, name}).
			Or("email IN ?", []string{subId, email}).
			Find(dest).Error
	}
	find(&model.OpenVPNUser{}, &ovpn)
	find(&model.OpenConnectUser{}, &oc)
	find(&model.L2TPUser{}, &l2tp)
	return ovpn, oc, l2tp
}

// isModuleClientNotFound reports whether a module delete path failed
// only because the row was already gone. Deletes are idempotent: a
// row removed by an earlier partial cascade (or by the module's own
// page) must not fail a retry of the whole delete.
func isModuleClientNotFound(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "not found")
}

// DeleteClientVpnAttachments removes every VPN module row belonging to
// one client identity, through the module services' own delete paths
// (so daemon-side state — OpenVPN cert/CCD, ocpasswd entries, the
// chap-secrets / ipsec.secrets re-sync — is cleaned up too, not just
// the database rows). It is the counterpart of AttachModulesToClient
// for the moment a client record is deleted: module rows that outlive
// their client keep their entitlements and credentials and would fold
// back into a subscription if the identity (subId / email) were ever
// reused.
//
// Rows are resolved with moduleRowsForDelete: every kind, every
// OpenVPN scope. A client with no module rows is a no-op. A module
// delete that reports the row already gone counts as success (the
// cascade is idempotent, so a retry after a partial failure converges
// instead of failing forever on the first module that already
// deleted its row). Other failures are collected per module and
// returned joined, naming the module that failed; the other modules'
// rows are still removed.
func (s *UnifiedClientService) DeleteClientVpnAttachments(subId, email string) error {
	if subId == "" {
		// Records always carry a SubId in practice, but a legacy record
		// without one can still own module rows matched by email alone:
		// resolving with the email as the identity key covers the
		// resolver's name/email fallbacks.
		subId = email
	}
	if subId == "" {
		return nil
	}
	ovpnRows, ocRows, l2tpRows := moduleRowsForDelete(subId, email)

	var errs []error
	for i := range ovpnRows {
		if err := s.ops.deleteOpenVPN(ovpnRows[i].Name); err != nil && !isModuleClientNotFound(err) {
			errs = append(errs, fmt.Errorf("OpenVPN: %w", err))
		}
	}
	for i := range ocRows {
		if err := s.ops.deleteOpenConnect(ocRows[i].Name); err != nil && !isModuleClientNotFound(err) {
			errs = append(errs, fmt.Errorf("OpenConnect: %w", err))
		}
	}
	for i := range l2tpRows {
		if err := s.ops.deleteIPSec(l2tpRows[i].Name); err != nil && !isModuleClientNotFound(err) {
			errs = append(errs, fmt.Errorf("L2TP/IPsec: %w", err))
		}
	}
	return errors.Join(errs...)
}

// checkModuleNameFree rejects a sync-create when the derived module
// name is already carried by a row of a DIFFERENT identity (the
// identity match above found no row for this client, so any row with
// the name belongs to someone else; the module Add paths would
// otherwise silently rename or refresh that stranger's row).
func (s *UnifiedClientService) checkModuleNameFree(m any, name, label string) error {
	db := database.GetDB()
	var count int64
	db.Model(m).Where("name = ?", name).Count(&count)
	if count > 0 {
		return fmt.Errorf("%s: module name '%s' is already used by another customer", label, name)
	}
	return nil
}

func kindLabel(kind string) string {
	switch kind {
	case model.VpnInboundKindOpenVPN:
		return "OpenVPN"
	case model.VpnInboundKindOpenConnect:
		return "OpenConnect"
	case model.VpnInboundKindIKEv2:
		return "IKEv2"
	case model.VpnInboundKindL2TP:
		return "L2TP"
	}
	return strings.ToUpper(kind)
}
