package service

import (
	"errors"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

// unifiedStubOps returns module operations that perform exactly the DB
// writes the real module services perform, without the daemon side
// effects (Easy-RSA, ocpasswd, secrets files) that cannot run under
// `go test`. The unified orchestration — validation, shared identity,
// rollback — is the code under test and runs for real.
func unifiedStubOps() unifiedModuleOps {
	return unifiedModuleOps{
		createOpenVPN: func(name, password string, totalGB, expiryTime int64, limitIP int, subId string, inboundIds []int, ownerAdminId int) error {
			return database.GetDB().Create(&model.OpenVPNUser{
				Name: name, Password: password, Enable: true, TotalGB: totalGB,
				ExpiryTime: expiryTime, LimitIP: limitIP, OwnerAdminId: ownerAdminId,
				SubId: subId, InboundIds: model.FormatInboundIds(inboundIds),
			}).Error
		},
		deleteOpenVPN: func(name string) error {
			return database.GetDB().Where("name = ?", name).Delete(&model.OpenVPNUser{}).Error
		},
		createOpenConnect: func(name, password string, totalGB, expiryTime int64, limitIP int, subId string, inboundIds []int, ownerAdminId int) error {
			return database.GetDB().Create(&model.OpenConnectUser{
				Name: name, Password: password, Enable: true, TotalGB: totalGB,
				ExpiryTime: expiryTime, LimitIP: limitIP, OwnerAdminId: ownerAdminId,
				SubId: subId, InboundIds: model.FormatInboundIds(inboundIds),
			}).Error
		},
		deleteOpenConnect: func(name string) error {
			return database.GetDB().Where("name = ?", name).Delete(&model.OpenConnectUser{}).Error
		},
		createIPSec: func(name, password string, totalGB, expiryTime int64, limitIP int, subId string, inboundIds []int, ownerAdminId int) error {
			return database.GetDB().Create(&model.L2TPUser{
				Name: name, Password: password, Enable: true, TotalGB: totalGB,
				ExpiryTime: expiryTime, LimitIP: limitIP, OwnerAdminId: ownerAdminId,
				SubId: subId, InboundIds: model.FormatInboundIds(inboundIds),
			}).Error
		},
		deleteIPSec: func(name string) error {
			return database.GetDB().Where("name = ?", name).Delete(&model.L2TPUser{}).Error
		},
		buildSubUrl: func(subId string) string {
			return "https://sub.example.test/sub/" + subId
		},
	}
}

func unifiedDefaults(t *testing.T) (ovpn, oc, ikev2, l2tp *model.VpnInbound) {
	t.Helper()
	svc := NewVpnInboundService()
	var err error
	if ovpn, err = svc.DefaultInbound(model.VpnInboundKindOpenVPN); err != nil || ovpn == nil {
		t.Fatalf("default openvpn inbound: %v", err)
	}
	if oc, err = svc.DefaultInbound(model.VpnInboundKindOpenConnect); err != nil || oc == nil {
		t.Fatalf("default openconnect inbound: %v", err)
	}
	if ikev2, err = svc.DefaultInbound(model.VpnInboundKindIKEv2); err != nil || ikev2 == nil {
		t.Fatalf("default ikev2 inbound: %v", err)
	}
	if l2tp, err = svc.DefaultInbound(model.VpnInboundKindL2TP); err != nil || l2tp == nil {
		t.Fatalf("default l2tp inbound: %v", err)
	}
	return ovpn, oc, ikev2, l2tp
}

func countModuleRows(t *testing.T, name string) (ovpn, oc, l2tp int64) {
	t.Helper()
	db := database.GetDB()
	db.Model(&model.OpenVPNUser{}).Where("name = ?", name).Count(&ovpn)
	db.Model(&model.OpenConnectUser{}).Where("name = ?", name).Count(&oc)
	db.Model(&model.L2TPUser{}).Where("name = ?", name).Count(&l2tp)
	return ovpn, oc, l2tp
}

// TestUnifiedClientCreateHappyPath provisions one customer in all three
// modules and checks the shared identity, plan, owner and entitlements.
func TestUnifiedClientCreateHappyPath(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()
	ovpnDef, ocDef, ikev2Def, l2tpDef := unifiedDefaults(t)

	second := &model.VpnInbound{
		Kind: model.VpnInboundKindOpenVPN, Name: "eu-west", Remark: "EU",
		Port: 1196, Proto: "udp", Subnet: "10.9.0.0/24", Enable: true,
	}
	if err := NewVpnInboundService().CreateInbound(second); err != nil {
		t.Fatalf("CreateInbound(second): %v", err)
	}

	svc := &UnifiedClientService{ops: unifiedStubOps()}
	res, err := svc.CreateUnifiedClient(UnifiedClientRequest{
		Name:                  "unified-alice",
		Password:              "secret1",
		TotalGB:               50,
		ExpiryTime:            1899999999000,
		LimitIP:               3,
		SubId:                 "abcdef0123456789",
		OpenVPNInboundIds:     []int{ovpnDef.Id, second.Id},
		OpenConnectInboundIds: []int{ocDef.Id},
		IKEv2InboundIds:       []int{ikev2Def.Id},
		L2TP:                  true,
	}, 7)
	if err != nil {
		t.Fatalf("CreateUnifiedClient: %v", err)
	}
	if res.SubId != "abcdef0123456789" || res.Password != "secret1" {
		t.Fatalf("result identity mismatch: %+v", res)
	}
	if res.SubUrl != "https://sub.example.test/sub/abcdef0123456789" {
		t.Fatalf("sub url mismatch: %q", res.SubUrl)
	}
	if !res.OpenVPN || !res.OpenConnect || !res.IPSec {
		t.Fatalf("result module flags mismatch: %+v", res)
	}

	var ovpn model.OpenVPNUser
	if err := db.Where("name = ?", "unified-alice").First(&ovpn).Error; err != nil {
		t.Fatalf("openvpn row: %v", err)
	}
	if ovpn.SubId != res.SubId || ovpn.TotalGB != 50 || ovpn.ExpiryTime != 1899999999000 || ovpn.LimitIP != 3 || ovpn.OwnerAdminId != 7 {
		t.Fatalf("openvpn row mismatch: %+v", ovpn)
	}
	if got := model.ParseInboundIds(ovpn.InboundIds); len(got) != 2 || !model.InboundIdsContain(got, ovpnDef.Id) || !model.InboundIdsContain(got, second.Id) {
		t.Fatalf("openvpn entitlement mismatch: %v", got)
	}

	var oc model.OpenConnectUser
	if err := db.Where("name = ?", "unified-alice").First(&oc).Error; err != nil {
		t.Fatalf("openconnect row: %v", err)
	}
	if oc.SubId != res.SubId || oc.Password != "secret1" || oc.OwnerAdminId != 7 {
		t.Fatalf("openconnect row mismatch: %+v", oc)
	}
	if got := model.ParseInboundIds(oc.InboundIds); len(got) != 1 || got[0] != ocDef.Id {
		t.Fatalf("openconnect entitlement mismatch: %v", got)
	}

	var l2tp model.L2TPUser
	if err := db.Where("name = ?", "unified-alice").First(&l2tp).Error; err != nil {
		t.Fatalf("l2tp row: %v", err)
	}
	if l2tp.SubId != res.SubId || l2tp.Password != "secret1" || l2tp.OwnerAdminId != 7 {
		t.Fatalf("l2tp row mismatch: %+v", l2tp)
	}
	// The IPsec row's entitlement is the union: IKEv2 ids + the L2TP id.
	if got := model.ParseInboundIds(l2tp.InboundIds); len(got) != 2 || !model.InboundIdsContain(got, ikev2Def.Id) || !model.InboundIdsContain(got, l2tpDef.Id) {
		t.Fatalf("ipsec entitlement mismatch: %v", got)
	}
}

// TestUnifiedClientGeneratesSubIdAndPassword covers the omitted-identity
// path: a 16-hex SubId and a generated password, shared by every row.
func TestUnifiedClientGeneratesSubIdAndPassword(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()
	ovpnDef, _, _, _ := unifiedDefaults(t)

	svc := &UnifiedClientService{ops: unifiedStubOps()}
	res, err := svc.CreateUnifiedClient(UnifiedClientRequest{
		Name:              "unified-bob",
		OpenVPNInboundIds: []int{ovpnDef.Id},
		L2TP:              true,
	}, 0)
	if err != nil {
		t.Fatalf("CreateUnifiedClient: %v", err)
	}
	hex16 := regexp.MustCompile(`^[0-9a-f]{16}$`)
	if !hex16.MatchString(res.SubId) {
		t.Fatalf("generated subId %q is not 16 hex chars", res.SubId)
	}
	if !hex16.MatchString(res.Password) {
		t.Fatalf("generated password %q is not 16 hex chars", res.Password)
	}
	var ovpn model.OpenVPNUser
	if err := db.Where("name = ?", "unified-bob").First(&ovpn).Error; err != nil {
		t.Fatalf("openvpn row: %v", err)
	}
	var l2tp model.L2TPUser
	if err := db.Where("name = ?", "unified-bob").First(&l2tp).Error; err != nil {
		t.Fatalf("l2tp row: %v", err)
	}
	if ovpn.SubId != res.SubId || l2tp.SubId != res.SubId || ovpn.Password != res.Password || l2tp.Password != res.Password {
		t.Fatalf("rows do not share the generated identity: ovpn=%+v l2tp=%+v res=%+v", ovpn, l2tp, res)
	}
}

// TestUnifiedClientNameConflictFailsFast: a name taken in ANY selected
// module aborts the request before anything is created anywhere.
func TestUnifiedClientNameConflictFailsFast(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()
	ovpnDef, ocDef, _, _ := unifiedDefaults(t)

	if err := db.Create(&model.OpenConnectUser{Name: "taken-name", Password: "pw", Enable: true}).Error; err != nil {
		t.Fatal(err)
	}

	svc := &UnifiedClientService{ops: unifiedStubOps()}
	_, err := svc.CreateUnifiedClient(UnifiedClientRequest{
		Name:                  "taken-name",
		OpenVPNInboundIds:     []int{ovpnDef.Id},
		OpenConnectInboundIds: []int{ocDef.Id},
		L2TP:                  true,
	}, 0)
	if err == nil {
		t.Fatal("expected a name-conflict error")
	}
	ovpn, oc, l2tp := countModuleRows(t, "taken-name")
	if ovpn != 0 || l2tp != 0 {
		t.Fatalf("fail-fast violated: rows created (ovpn=%d l2tp=%d)", ovpn, l2tp)
	}
	if oc != 1 {
		t.Fatalf("the pre-existing openconnect row must remain the only one, got %d", oc)
	}
}

// TestUnifiedClientRollbackOnMidwayFailure: when the second module's
// creation fails, the first module's client is deleted again — no
// half-created customer remains.
func TestUnifiedClientRollbackOnMidwayFailure(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	ovpnDef, ocDef, _, _ := unifiedDefaults(t)

	ops := unifiedStubOps()
	ops.createOpenConnect = func(name, password string, totalGB, expiryTime int64, limitIP int, subId string, inboundIds []int, ownerAdminId int) error {
		return errors.New("ocpasswd exploded")
	}
	svc := &UnifiedClientService{ops: ops}
	_, err := svc.CreateUnifiedClient(UnifiedClientRequest{
		Name:                  "unified-carol",
		OpenVPNInboundIds:     []int{ovpnDef.Id},
		OpenConnectInboundIds: []int{ocDef.Id},
		L2TP:                  true,
	}, 0)
	if err == nil {
		t.Fatal("expected the mid-way failure to surface")
	}
	ovpn, oc, l2tp := countModuleRows(t, "unified-carol")
	if ovpn != 0 || oc != 0 || l2tp != 0 {
		t.Fatalf("rollback violated: leftover rows (ovpn=%d oc=%d l2tp=%d)", ovpn, oc, l2tp)
	}
}

// TestUnifiedClientRejectsBadSelections covers the remaining fail-fast
// validation: unknown inbound ids, an inbound of the wrong kind, a SubId
// already used by another customer, and an empty protocol selection.
func TestUnifiedClientRejectsBadSelections(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()
	ovpnDef, ocDef, _, _ := unifiedDefaults(t)
	svc := &UnifiedClientService{ops: unifiedStubOps()}

	if _, err := svc.CreateUnifiedClient(UnifiedClientRequest{
		Name:              "bad-one",
		OpenVPNInboundIds: []int{99999},
	}, 0); err == nil {
		t.Fatal("unknown inbound id must be rejected")
	}
	if _, err := svc.CreateUnifiedClient(UnifiedClientRequest{
		Name:              "bad-two",
		OpenVPNInboundIds: []int{ocDef.Id}, // an OpenConnect inbound, not OpenVPN
	}, 0); err == nil {
		t.Fatal("an inbound of the wrong kind must be rejected")
	}
	if _, err := svc.CreateUnifiedClient(UnifiedClientRequest{Name: "bad-three"}, 0); err == nil {
		t.Fatal("an empty protocol selection must be rejected")
	}

	if err := db.Create(&model.OpenVPNUser{Name: "someone-else", SubId: "0123456789abcdef", Enable: true}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CreateUnifiedClient(UnifiedClientRequest{
		Name:              "bad-four",
		SubId:             "0123456789abcdef",
		OpenVPNInboundIds: []int{ovpnDef.Id},
	}, 0); err == nil {
		t.Fatal("a SubId already in use must be rejected")
	}

	for _, name := range []string{"bad-one", "bad-two", "bad-three", "bad-four"} {
		if ovpn, oc, l2tp := countModuleRows(t, name); ovpn+oc+l2tp != 0 {
			t.Fatalf("rejected request %q left rows behind (ovpn=%d oc=%d l2tp=%d)", name, ovpn, oc, l2tp)
		}
	}
}
