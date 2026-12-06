package service

import (
	"errors"
	"fmt"
	"strings"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

// Unified customer creation: one admin action provisions the same customer
// in every selected standalone VPN module (OpenVPN, OpenConnect and the
// L2TP/IPsec stack) with an identical name, password, plan (totalGB /
// expiry / limitIP) and subscription identity (SubId). The subscription
// layer folds those rows into ONE combined link (see
// internal/sub/combined.go), so the customer receives a single
// subscription URL for all protocols instead of one per module.
//
// Creation is all-or-nothing: the request is fully validated before any
// row is created (name free in every selected module, SubId unused by any
// module row, every selected inbound exists, is enabled and belongs to
// the right kind), and if a module creation still fails mid-way, the
// clients already created by this request are deleted again (rollback) so
// no half-created customer is left behind.

// UnifiedClientRequest is one unified-customer creation request.
type UnifiedClientRequest struct {
	Name       string
	Password   string
	TotalGB    int64
	ExpiryTime int64 // ms since epoch; 0 = unlimited
	LimitIP    int
	SubId      string // empty = generate

	// Per-protocol inbound entitlement. An empty list means the module is
	// NOT part of this customer.
	OpenVPNInboundIds     []int
	OpenConnectInboundIds []int
	IKEv2InboundIds       []int
	// L2TP selects the single L2TP inbound (the registry enforces at most
	// one). The L2TP stack shares its credential row with IKEv2: selecting
	// IKEv2 inbounds and/or L2TP creates ONE L2TPUser row whose entitlement
	// is the union of both.
	L2TP bool
	// L2TPInboundIds names the L2TP inbound explicitly (the clients form
	// picks it like every other kind). When non-empty it takes precedence
	// over the L2TP bool's default-inbound resolution.
	L2TPInboundIds []int

	// OpenVPNName / OpenVPNPassword override the OpenVPN row's own
	// credentials when set (the clients form collects them explicitly
	// for username+password OpenVPN inbounds). Empty keeps the shared
	// identity: the row uses Name and the shared Password.
	OpenVPNName     string
	OpenVPNPassword string

	// OpenVPNCertOnly (fixed13) makes the OpenVPN row certificate-only:
	// derived name, empty stored password, CertOnly marker set — the
	// certificate issued for the row is its sole credential. The
	// shared/generated Password still serves the other modules.
	OpenVPNCertOnly bool
	// OpenVPNExplicitCreds records that OpenVPNName/OpenVPNPassword
	// were supplied as an explicit credential entry (the clients
	// form's OpenVPN entry): both must then be non-empty, and neither
	// may silently fall back to the shared identity.
	OpenVPNExplicitCreds bool
}

// UnifiedClientResult reports what a successful creation produced.
type UnifiedClientResult struct {
	Name        string `json:"name"`
	Password    string `json:"password"`
	SubId       string `json:"subId"`
	SubUrl      string `json:"subUrl"`
	OpenVPN     bool   `json:"openvpn"`
	OpenConnect bool   `json:"openconnect"`
	IPSec       bool   `json:"ipsec"` // the shared L2TP/IKEv2 credential row
}

// unifiedModuleOps are the per-module create/delete operations the unified
// service orchestrates. They are fields so unit tests can substitute
// DB-level fakes: the real OpenVPN creation shells out to Easy-RSA and the
// real OpenConnect creation shells out to ocpasswd, neither of which can
// run inside `go test`.
type unifiedModuleOps struct {
	createOpenVPN func(name, password string, totalGB, expiryTime int64, limitIP int, subId string, inboundIds []int, ownerAdminId int) error
	deleteOpenVPN func(name string) error

	createOpenConnect func(name, password string, totalGB, expiryTime int64, limitIP int, subId string, inboundIds []int, ownerAdminId int) error
	deleteOpenConnect func(name string) error

	createIPSec func(name, password string, totalGB, expiryTime int64, limitIP int, subId string, inboundIds []int, ownerAdminId int) error
	deleteIPSec func(name string) error

	// Entitlement replacement for an existing row, used by the clients
	// form's edit sync (SyncClientVpnAttachments).
	setOpenVPNInbounds     func(name string, inboundIds []int) error
	setOpenConnectInbounds func(name string, inboundIds []int) error
	setIPSecInbounds       func(name string, inboundIds []int) error

	// setOpenVPNPassword replaces an existing OpenVPN row's password
	// (the edit form's explicit-credential path; the username is the
	// row's identity and never changes).
	setOpenVPNPassword func(name string, password string) error

	// setOpenVPNCertOnly marks an existing OpenVPN row certificate-only
	// and clears its stored password (fixed13). Optional: a nil op
	// leaves the marker to the module service's own empty-password
	// create rule.
	setOpenVPNCertOnly func(name string) error

	buildSubUrl func(subId string) string
}

// UnifiedClientService orchestrates unified customer creation.
type UnifiedClientService struct {
	ops unifiedModuleOps
}

// NewUnifiedClientService wires the service to the real module services.
func NewUnifiedClientService() *UnifiedClientService {
	return &UnifiedClientService{ops: realUnifiedModuleOps()}
}

func realUnifiedModuleOps() unifiedModuleOps {
	return unifiedModuleOps{
		createOpenVPN: func(name, password string, totalGB, expiryTime int64, limitIP int, subId string, inboundIds []int, ownerAdminId int) error {
			svc := NewOpenVPNService()
			if err := svc.AddClientWithSub(name, password, totalGB, expiryTime, limitIP, subId, "", ownerAdminId); err != nil {
				return err
			}
			if len(inboundIds) > 0 {
				return svc.UpdateClientEntitlement(name, model.FormatInboundIds(inboundIds), "", true, false)
			}
			return nil
		},
		deleteOpenVPN: func(name string) error {
			return NewOpenVPNService().DeleteClient(name)
		},
		createOpenConnect: func(name, password string, totalGB, expiryTime int64, limitIP int, subId string, inboundIds []int, ownerAdminId int) error {
			return NewOpenConnectService().AddClientWithSubInbounds(name, password, totalGB, expiryTime, limitIP, subId, "", model.FormatInboundIds(inboundIds), 0, ownerAdminId)
		},
		deleteOpenConnect: func(name string) error {
			return NewOpenConnectService().DeleteClient(name)
		},
		createIPSec: func(name, password string, totalGB, expiryTime int64, limitIP int, subId string, inboundIds []int, ownerAdminId int) error {
			svc := NewL2TPService()
			if err := svc.AddClientWithSub(name, password, totalGB, expiryTime, limitIP, subId, "", ownerAdminId); err != nil {
				return err
			}
			if len(inboundIds) > 0 {
				return svc.SetClientInbounds(name, inboundIds)
			}
			return nil
		},
		deleteIPSec: func(name string) error {
			return NewL2TPService().DeleteClient(name)
		},
		setOpenVPNInbounds: func(name string, inboundIds []int) error {
			return NewOpenVPNService().UpdateClientEntitlement(name, model.FormatInboundIds(inboundIds), "", true, false)
		},
		setOpenConnectInbounds: func(name string, inboundIds []int) error {
			// The module's full-row update is the entitlement path; feed it
			// the row's own current plan/enable values so only the
			// entitlement changes (empty password keeps the stored one).
			db := database.GetDB()
			if db == nil {
				return errors.New("db not initialized")
			}
			var user model.OpenConnectUser
			if err := db.Where("name = ?", name).First(&user).Error; err != nil {
				return fmt.Errorf("client '%s' not found", name)
			}
			return NewOpenConnectService().UpdateClientWithInbounds(name, "", user.TotalGB, user.ExpiryTime, user.LimitIP, user.Enable, model.FormatInboundIds(inboundIds), user.SpeedLimit)
		},
		setIPSecInbounds: func(name string, inboundIds []int) error {
			return NewL2TPService().SetClientInbounds(name, inboundIds)
		},
		setOpenVPNPassword: func(name string, password string) error {
			db := database.GetDB()
			if db == nil {
				return errors.New("db not initialized")
			}
			var user model.OpenVPNUser
			if err := db.Where("name = ?", name).First(&user).Error; err != nil {
				return fmt.Errorf("client '%s' not found", name)
			}
			// UpdateClient already clears the marker when a password
			// is set; SetClientCertOnly(false) is belt-and-braces for
			// rows whose stored password equalled the submitted one.
			if err := NewOpenVPNService().UpdateClient(name, password, user.TotalGB, user.ExpiryTime, user.LimitIP, user.Enable); err != nil {
				return err
			}
			return NewOpenVPNService().SetClientCertOnly(name, false)
		},
		setOpenVPNCertOnly: func(name string) error {
			return NewOpenVPNService().SetClientCertOnly(name, true)
		},
		buildSubUrl: func(subId string) string {
			return NewOpenVPNService().BuildClientSubUrl(subId)
		},
	}
}

// wantsIPSec reports whether the request includes the L2TP/IPsec stack.
func (r *UnifiedClientRequest) wantsIPSec() bool {
	return len(r.IKEv2InboundIds) > 0 || r.L2TP || len(r.L2TPInboundIds) > 0
}

// validateUnifiedInboundIds checks that every id exists, is enabled and
// belongs to the expected registry kind; it returns the cleaned list
// (deduplicated, input order preserved).
func validateUnifiedInboundIds(ids []int, kind, label string) ([]int, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	svc := NewVpnInboundService()
	seen := map[int]bool{}
	out := make([]int, 0, len(ids))
	for _, id := range ids {
		if id <= 0 {
			return nil, fmt.Errorf("invalid %s inbound id %d", label, id)
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		// Unified creates attach INBOUND-scope inbounds only: an
		// OpenVPN id owned by the module scope is "not found" here.
		var ib *model.VpnInbound
		var err error
		if kind == model.VpnInboundKindOpenVPN {
			ib, err = svc.GetInboundScoped(id, model.VpnScopeInbound)
		} else {
			ib, err = svc.GetInbound(id)
		}
		if err != nil || ib == nil {
			return nil, fmt.Errorf("%s inbound %d not found", label, id)
		}
		if ib.Kind != kind {
			return nil, fmt.Errorf("inbound %d is not a %s inbound", id, label)
		}
		if !ib.Enable {
			return nil, fmt.Errorf("%s inbound '%s' is disabled", label, ib.Name)
		}
		out = append(out, id)
	}
	return out, nil
}

// CreateUnifiedClient validates the request end-to-end, then creates the
// customer in every selected module, rolling back on any failure.
func (s *UnifiedClientService) CreateUnifiedClient(req UnifiedClientRequest, ownerAdminId int) (*UnifiedClientResult, error) {
	db := database.GetDB()
	if db == nil {
		return nil, errors.New("db not initialized")
	}

	// --- normalise -------------------------------------------------------
	req.Name = strings.TrimSpace(req.Name)
	req.SubId = strings.TrimSpace(req.SubId)
	if req.Name == "" {
		return nil, errors.New("client name is required")
	}
	if !validClientNameRegexp.MatchString(req.Name) {
		return nil, fmt.Errorf("invalid client name '%s' (only letters, numbers, dash and underscore allowed, max 32 chars)", req.Name)
	}
	if req.Name == "server" {
		return nil, errors.New("client name 'server' is reserved")
	}
	if req.TotalGB < 0 || req.LimitIP < 0 || req.ExpiryTime < 0 {
		return nil, errors.New("totalGB, expiryTime and limitIp must not be negative")
	}

	wantOVPN := len(req.OpenVPNInboundIds) > 0
	wantOC := len(req.OpenConnectInboundIds) > 0
	wantIPSec := req.wantsIPSec()
	if !wantOVPN && !wantOC && !wantIPSec {
		return nil, errors.New("select at least one protocol inbound")
	}

	// One shared password for the password-based modules; a generated one
	// is a 16-char hex string, which satisfies the chap-secrets rules.
	password := strings.TrimSpace(req.Password)
	if password == "" {
		password = RandomOpenVPNSubId()
	}
	if wantIPSec && !validL2TPSecret(password) {
		return nil, errors.New("password must not contain spaces, quotes or backslashes (chap-secrets limitation)")
	}

	subId := req.SubId
	if subId == "" {
		subId = RandomOpenVPNSubId()
	}

	// --- validate inbounds ------------------------------------------------
	ovpnIds, err := validateUnifiedInboundIds(req.OpenVPNInboundIds, model.VpnInboundKindOpenVPN, "OpenVPN")
	if err != nil {
		return nil, err
	}
	ocIds, err := validateUnifiedInboundIds(req.OpenConnectInboundIds, model.VpnInboundKindOpenConnect, "OpenConnect")
	if err != nil {
		return nil, err
	}
	ikev2Ids, err := validateUnifiedInboundIds(req.IKEv2InboundIds, model.VpnInboundKindIKEv2, "IKEv2")
	if err != nil {
		return nil, err
	}
	// The IPsec credential row's entitlement is the IKEv2 ids plus, when
	// L2TP is selected, the L2TP inbound's id: the explicitly named one
	// when the caller picked it, otherwise the kind's default inbound.
	ipsecIds := append([]int{}, ikev2Ids...)
	if len(req.L2TPInboundIds) > 0 {
		l2tpIds, err := validateUnifiedInboundIds(req.L2TPInboundIds, model.VpnInboundKindL2TP, "L2TP")
		if err != nil {
			return nil, err
		}
		ipsecIds = append(ipsecIds, l2tpIds...)
	} else if req.L2TP {
		l2tpInbound, err := NewVpnInboundService().DefaultInbound(model.VpnInboundKindL2TP)
		if err != nil || l2tpInbound == nil {
			return nil, errors.New("no L2TP inbound is configured")
		}
		if !l2tpInbound.Enable {
			return nil, fmt.Errorf("L2TP inbound '%s' is disabled", l2tpInbound.Name)
		}
		ipsecIds = append(ipsecIds, l2tpInbound.Id)
	}

	// The OpenVPN row's own credentials: the explicit override when the
	// caller collected them (userpass inbounds), otherwise the shared
	// identity. The override name is validated like any module name.
	ovpnName := req.Name
	ovpnPassword := password
	if strings.TrimSpace(req.OpenVPNName) != "" {
		ovpnName = strings.TrimSpace(req.OpenVPNName)
		if !validClientNameRegexp.MatchString(ovpnName) {
			return nil, fmt.Errorf("invalid OpenVPN username '%s' (only letters, numbers, dash and underscore allowed, max 32 chars)", ovpnName)
		}
		if ovpnName == "server" {
			return nil, errors.New("OpenVPN username 'server' is reserved")
		}
	}
	if req.OpenVPNPassword != "" {
		ovpnPassword = req.OpenVPNPassword
	}

	// fixed13 credential modes. An explicit credential entry must be
	// complete: a half entry is refused here rather than silently
	// patched with the shared identity. Certificate-only is the
	// opposite explicit choice: derived name, no stored password.
	if req.OpenVPNCertOnly && req.OpenVPNExplicitCreds {
		return nil, errors.New("OpenVPN credentials and certificate-only mode are mutually exclusive")
	}
	if req.OpenVPNExplicitCreds {
		if strings.TrimSpace(req.OpenVPNName) == "" || req.OpenVPNPassword == "" {
			return nil, errors.New("OpenVPN username and password must be provided together")
		}
	}
	if req.OpenVPNCertOnly {
		ovpnName = req.Name
		ovpnPassword = ""
	}

	// --- fail-fast conflict checks (nothing is created before this point) -
	var count int64
	if wantOVPN {
		db.Model(&model.OpenVPNUser{}).Where("name = ?", ovpnName).Count(&count)
		if count > 0 {
			return nil, fmt.Errorf("client '%s' already exists in OpenVPN", ovpnName)
		}
	}
	if wantOC {
		count = 0
		db.Model(&model.OpenConnectUser{}).Where("name = ?", req.Name).Count(&count)
		if count > 0 {
			return nil, fmt.Errorf("client '%s' already exists in OpenConnect", req.Name)
		}
	}
	if wantIPSec {
		count = 0
		db.Model(&model.L2TPUser{}).Where("name = ?", req.Name).Count(&count)
		if count > 0 {
			return nil, fmt.Errorf("client '%s' already exists in L2TP/IPsec", req.Name)
		}
	}
	// The SubId must be free in EVERY module table: a module row carrying
	// it (under any name) belongs to a different customer, and the module
	// AddClientWithSub paths would otherwise refresh that row instead of
	// creating a new one.
	for _, m := range []struct {
		label string
		model any
	}{
		{"OpenVPN", &model.OpenVPNUser{}},
		{"OpenConnect", &model.OpenConnectUser{}},
		{"L2TP/IPsec", &model.L2TPUser{}},
	} {
		count = 0
		db.Model(m.model).Where("sub_id = ?", subId).Count(&count)
		if count > 0 {
			return nil, fmt.Errorf("subscription id is already in use in %s", m.label)
		}
	}

	// --- create, with rollback --------------------------------------------
	type createdModule struct {
		label string
		name  string
		del   func(string) error
	}
	var created []createdModule
	rollback := func() {
		for i := len(created) - 1; i >= 0; i-- {
			// Best effort: the original creation error is what the caller
			// needs; a failed rollback delete leaves a module row the
			// admin can remove from that module's own page.
			_ = created[i].del(created[i].name)
		}
	}

	result := &UnifiedClientResult{Name: req.Name, Password: password, SubId: subId}

	if wantOVPN {
		if err := s.ops.createOpenVPN(ovpnName, ovpnPassword, req.TotalGB, req.ExpiryTime, req.LimitIP, subId, ovpnIds, ownerAdminId); err != nil {
			rollback()
			return nil, fmt.Errorf("OpenVPN: %w", err)
		}
		created = append(created, createdModule{"OpenVPN", ovpnName, s.ops.deleteOpenVPN})
		if req.OpenVPNCertOnly && s.ops.setOpenVPNCertOnly != nil {
			if err := s.ops.setOpenVPNCertOnly(ovpnName); err != nil {
				rollback()
				return nil, fmt.Errorf("OpenVPN: %w", err)
			}
		}
		result.OpenVPN = true
	}
	if wantOC {
		if err := s.ops.createOpenConnect(req.Name, password, req.TotalGB, req.ExpiryTime, req.LimitIP, subId, ocIds, ownerAdminId); err != nil {
			rollback()
			return nil, fmt.Errorf("OpenConnect: %w", err)
		}
		created = append(created, createdModule{"OpenConnect", req.Name, s.ops.deleteOpenConnect})
		result.OpenConnect = true
	}
	if wantIPSec {
		if err := s.ops.createIPSec(req.Name, password, req.TotalGB, req.ExpiryTime, req.LimitIP, subId, ipsecIds, ownerAdminId); err != nil {
			rollback()
			return nil, fmt.Errorf("L2TP/IPsec: %w", err)
		}
		created = append(created, createdModule{"L2TP/IPsec", req.Name, s.ops.deleteIPSec})
		result.IPSec = true
	}

	result.SubUrl = s.ops.buildSubUrl(subId)
	return result, nil
}
