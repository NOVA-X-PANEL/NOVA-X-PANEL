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
		buildSubUrl: func(subId string) string {
			return NewOpenVPNService().BuildClientSubUrl(subId)
		},
	}
}

// wantsIPSec reports whether the request includes the L2TP/IPsec stack.
func (r *UnifiedClientRequest) wantsIPSec() bool {
	return len(r.IKEv2InboundIds) > 0 || r.L2TP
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
		ib, err := svc.GetInbound(id)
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
	// L2TP is selected, the single L2TP inbound's id.
	ipsecIds := append([]int{}, ikev2Ids...)
	if req.L2TP {
		l2tpInbound, err := NewVpnInboundService().DefaultInbound(model.VpnInboundKindL2TP)
		if err != nil || l2tpInbound == nil {
			return nil, errors.New("no L2TP inbound is configured")
		}
		if !l2tpInbound.Enable {
			return nil, fmt.Errorf("L2TP inbound '%s' is disabled", l2tpInbound.Name)
		}
		ipsecIds = append(ipsecIds, l2tpInbound.Id)
	}

	// --- fail-fast conflict checks (nothing is created before this point) -
	var count int64
	if wantOVPN {
		db.Model(&model.OpenVPNUser{}).Where("name = ?", req.Name).Count(&count)
		if count > 0 {
			return nil, fmt.Errorf("client '%s' already exists in OpenVPN", req.Name)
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
		del   func(string) error
	}
	var created []createdModule
	rollback := func() {
		for i := len(created) - 1; i >= 0; i-- {
			// Best effort: the original creation error is what the caller
			// needs; a failed rollback delete leaves a module row the
			// admin can remove from that module's own page.
			_ = created[i].del(req.Name)
		}
	}

	result := &UnifiedClientResult{Name: req.Name, Password: password, SubId: subId}

	if wantOVPN {
		if err := s.ops.createOpenVPN(req.Name, password, req.TotalGB, req.ExpiryTime, req.LimitIP, subId, ovpnIds, ownerAdminId); err != nil {
			rollback()
			return nil, fmt.Errorf("OpenVPN: %w", err)
		}
		created = append(created, createdModule{"OpenVPN", s.ops.deleteOpenVPN})
		result.OpenVPN = true
	}
	if wantOC {
		if err := s.ops.createOpenConnect(req.Name, password, req.TotalGB, req.ExpiryTime, req.LimitIP, subId, ocIds, ownerAdminId); err != nil {
			rollback()
			return nil, fmt.Errorf("OpenConnect: %w", err)
		}
		created = append(created, createdModule{"OpenConnect", s.ops.deleteOpenConnect})
		result.OpenConnect = true
	}
	if wantIPSec {
		if err := s.ops.createIPSec(req.Name, password, req.TotalGB, req.ExpiryTime, req.LimitIP, subId, ipsecIds, ownerAdminId); err != nil {
			rollback()
			return nil, fmt.Errorf("L2TP/IPsec: %w", err)
		}
		created = append(created, createdModule{"L2TP/IPsec", s.ops.deleteIPSec})
		result.IPSec = true
	}

	result.SubUrl = s.ops.buildSubUrl(subId)
	return result, nil
}
