package service

import (
	"path/filepath"
	"sort"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

// Tests for the unified Inbounds page's VPN row-menu actions: inbound-
// wide traffic reset, clone, and attach-existing-clients. The module
// daemon calls sit behind the ops seam; the fakes below apply the
// entitlement write to the DB exactly like the real setters do, so the
// entitlement arithmetic is what is actually verified.

type fakeActionOps struct {
	resets []string // "kind:name"
	sets   []fakeEntitlementSet
}

type fakeEntitlementSet struct {
	kind   string
	name   string
	stored string
}

func (f *fakeActionOps) install(svc *VpnInboundActionService) {
	svc.ops = vpnInboundActionOps{
		resetUserTraffic: func(kind, name string) error {
			f.resets = append(f.resets, kind+":"+name)
			// Mirror the real reset's DB effect.
			db := database.GetDB()
			switch kind {
			case model.VpnInboundKindOpenVPN:
				return db.Model(&model.OpenVPNUser{}).Where("name = ?", name).
					Updates(map[string]any{"up": 0, "down": 0}).Error
			case model.VpnInboundKindOpenConnect:
				return db.Model(&model.OpenConnectUser{}).Where("name = ?", name).
					Updates(map[string]any{"up": 0, "down": 0}).Error
			default:
				return db.Model(&model.L2TPUser{}).Where("name = ?", name).
					Updates(map[string]any{"up": 0, "down": 0}).Error
			}
		},
		setUserEntitlement: func(kind string, user vpnKindUser, newStored string) error {
			f.sets = append(f.sets, fakeEntitlementSet{kind: kind, name: user.name, stored: newStored})
			db := database.GetDB()
			switch kind {
			case model.VpnInboundKindOpenVPN:
				return db.Model(&model.OpenVPNUser{}).Where("name = ?", user.name).
					Update("inbound_ids", newStored).Error
			case model.VpnInboundKindOpenConnect:
				return db.Model(&model.OpenConnectUser{}).Where("name = ?", user.name).
					Update("inbound_ids", newStored).Error
			default:
				return db.Model(&model.L2TPUser{}).Where("name = ?", user.name).
					Update("inbound_ids", newStored).Error
			}
		},
	}
}

func newActionService(t *testing.T) (*VpnInboundActionService, *fakeActionOps) {
	t.Helper()
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	fake := &fakeActionOps{}
	svc := NewVpnInboundActionService()
	fake.install(svc)
	return svc, fake
}

func mustDefault(t *testing.T, kind string) *model.VpnInbound {
	t.Helper()
	ib, err := NewVpnInboundService().DefaultInbound(kind)
	if err != nil || ib == nil {
		t.Fatalf("default %s inbound must exist: %v %+v", kind, err, ib)
	}
	return ib
}

func mustCreateInbound(t *testing.T, ib *model.VpnInbound) *model.VpnInbound {
	t.Helper()
	if err := NewVpnInboundService().CreateInbound(ib); err != nil {
		t.Fatalf("CreateInbound(%s): %v", ib.Name, err)
	}
	return ib
}

func seedOCUser(t *testing.T, name string, inboundIds string, up, down int64) {
	t.Helper()
	u := &model.OpenConnectUser{Name: name, Password: "pw", Enable: true, InboundIds: inboundIds, Up: up, Down: down, SubId: "sub-" + name}
	if err := database.GetDB().Create(u).Error; err != nil {
		t.Fatalf("seed OC user %s: %v", name, err)
	}
}

func seedOvpnUser(t *testing.T, name, scope string, inboundIds string, up, down int64) {
	t.Helper()
	u := &model.OpenVPNUser{Name: name, Password: "pw", Enable: true, Scope: scope, InboundIds: inboundIds, Up: up, Down: down, SubId: "sub-" + name}
	if err := database.GetDB().Create(u).Error; err != nil {
		t.Fatalf("seed OpenVPN user %s: %v", name, err)
	}
}

func seedActL2TPUser(t *testing.T, name string, inboundIds string, up, down int64) {
	t.Helper()
	u := &model.L2TPUser{Name: name, Password: "pw", Enable: true, InboundIds: inboundIds, Up: up, Down: down, SubId: "sub-" + name}
	if err := database.GetDB().Create(u).Error; err != nil {
		t.Fatalf("seed L2TP user %s: %v", name, err)
	}
}

func ocUserStored(t *testing.T, name string) string {
	t.Helper()
	var u model.OpenConnectUser
	if err := database.GetDB().Where("name = ?", name).First(&u).Error; err != nil {
		t.Fatalf("reload OC user %s: %v", name, err)
	}
	return u.InboundIds
}

func l2tpUserStored(t *testing.T, name string) string {
	t.Helper()
	var u model.L2TPUser
	if err := database.GetDB().Where("name = ?", name).First(&u).Error; err != nil {
		t.Fatalf("reload L2TP user %s: %v", name, err)
	}
	return u.InboundIds
}

func sortedStrings(in []string) []string {
	out := append([]string{}, in...)
	sort.Strings(out)
	return out
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestResetInboundTrafficOnlyEntitled: the inbound-wide reset zeroes
// exactly the users whose effective entitlement includes the inbound —
// explicit, shared and default-fallback users — and nobody else.
func TestResetInboundTrafficOnlyEntitled(t *testing.T) {
	svc, fake := newActionService(t)
	kind := model.VpnInboundKindOpenConnect
	def := mustDefault(t, kind)
	second := mustCreateInbound(t, &model.VpnInbound{
		Kind: kind, Name: "oc-second", Port: 4444, Subnet: "10.12.0.0/24", Enable: true,
	})

	seedOCUser(t, "u-explicit", model.FormatInboundIds([]int{def.Id}), 100, 200)
	seedOCUser(t, "u-second", model.FormatInboundIds([]int{second.Id}), 300, 400)
	seedOCUser(t, "u-fallback", "", 50, 60)
	seedOCUser(t, "u-both", model.FormatInboundIds([]int{def.Id, second.Id}), 70, 80)
	// A user of another kind must never be touched by this kind's reset.
	seedOvpnUser(t, "other-kind", model.VpnScopeInbound, "", 999, 999)

	n, err := svc.ResetInboundTraffic(kind, "", def.Id)
	if err != nil {
		t.Fatalf("ResetInboundTraffic: %v", err)
	}
	if n != 3 {
		t.Fatalf("reset count = %d, want 3 (explicit, fallback, both)", n)
	}
	want := []string{kind + ":u-both", kind + ":u-explicit", kind + ":u-fallback"}
	if got := sortedStrings(fake.resets); !equalStrings(got, want) {
		t.Fatalf("reset calls = %v, want %v", got, want)
	}

	// The second inbound's reset then covers its own entitled set.
	fake.resets = nil
	n, err = svc.ResetInboundTraffic(kind, "", second.Id)
	if err != nil {
		t.Fatalf("ResetInboundTraffic(second): %v", err)
	}
	if n != 2 {
		t.Fatalf("reset count for second = %d, want 2 (u-second, u-both)", n)
	}
	want = []string{kind + ":u-both", kind + ":u-second"}
	if got := sortedStrings(fake.resets); !equalStrings(got, want) {
		t.Fatalf("reset calls for second = %v, want %v", got, want)
	}
}

// TestCloneInboundExtendsEntitlements: cloning duplicates the registry
// row (never the default, new port, settings copied) and extends the
// source's entitled users — with the default-fallback pinned so nobody
// loses the source.
func TestCloneInboundExtendsEntitlements(t *testing.T) {
	svc, _ := newActionService(t)
	kind := model.VpnInboundKindOpenVPN
	def := mustDefault(t, kind)
	second := mustCreateInbound(t, &model.VpnInbound{
		Kind: kind, Name: "eu-west", Port: 1195, Proto: "udp", Subnet: "10.13.0.0/24",
		Settings: `{"authMode":"userpass"}`, Enable: true,
	})

	seedOvpnUser(t, "on-second", model.VpnScopeInbound, model.FormatInboundIds([]int{second.Id}), 0, 0)
	seedOvpnUser(t, "on-fallback", model.VpnScopeInbound, "", 0, 0)
	seedOvpnUser(t, "on-default", model.VpnScopeInbound, model.FormatInboundIds([]int{def.Id}), 0, 0)

	clone, err := svc.CloneInbound(kind, model.VpnScopeInbound, "eu-west-copy", second.Id, 1196)
	if err != nil {
		t.Fatalf("CloneInbound(second): %v", err)
	}
	if clone.Id == second.Id || clone.Name != "eu-west-copy" || clone.Port != 1196 {
		t.Fatalf("clone row wrong: %+v", clone)
	}
	if clone.IsDefault {
		t.Fatal("clone must never be the default")
	}
	if clone.Proto != "udp" || clone.Subnet != "10.13.0.0/24" || clone.Settings != second.Settings {
		t.Fatalf("clone must copy proto/subnet/settings: %+v", clone)
	}
	if clone.Scope != model.VpnScopeInbound {
		t.Fatalf("clone must stay in the source scope: %+v", clone)
	}

	entitled := func(name string) []int {
		// Re-list on every call: clones created mid-test must be part
		// of the resolution set.
		inbounds, err := NewVpnInboundService().ListInboundsScoped(kind, model.VpnScopeInbound)
		if err != nil {
			t.Fatal(err)
		}
		var u model.OpenVPNUser
		if err := database.GetDB().Where("name = ?", name).First(&u).Error; err != nil {
			t.Fatalf("reload %s: %v", name, err)
		}
		return EntitledInboundIds(u.InboundIds, kind, inbounds)
	}
	if got := entitled("on-second"); len(got) != 2 || !model.InboundIdsContain(got, second.Id) || !model.InboundIdsContain(got, clone.Id) {
		t.Fatalf("on-second entitlement = %v, want [second clone]", got)
	}
	if got := entitled("on-fallback"); len(got) != 1 || got[0] != def.Id {
		t.Fatalf("on-fallback entitlement = %v, want [default] only (not entitled to source)", got)
	}
	if got := entitled("on-default"); len(got) != 1 || got[0] != def.Id {
		t.Fatalf("on-default entitlement = %v, want [default] only", got)
	}

	// Cloning the default: fallback users are extended too, and their
	// stored list pins BOTH the default and the clone (they must not
	// lose the source they were riding on).
	defClone, err := svc.CloneInbound(kind, model.VpnScopeInbound, "main-copy", def.Id, 1197)
	if err != nil {
		t.Fatalf("CloneInbound(default): %v", err)
	}
	if got := entitled("on-fallback"); len(got) != 2 || !model.InboundIdsContain(got, def.Id) || !model.InboundIdsContain(got, defClone.Id) {
		t.Fatalf("on-fallback entitlement after default clone = %v, want [default clone]", got)
	}
	if got := entitled("on-default"); len(got) != 2 || !model.InboundIdsContain(got, def.Id) || !model.InboundIdsContain(got, defClone.Id) {
		t.Fatalf("on-default entitlement after default clone = %v, want [default clone]", got)
	}
	if got := entitled("on-second"); model.InboundIdsContain(got, defClone.Id) {
		t.Fatalf("on-second must not gain the default's clone: %v", got)
	}

	// Validation: name taken, invalid name, and a port already bound by
	// a sibling inbound are all refused.
	if _, err := svc.CloneInbound(kind, model.VpnScopeInbound, "eu-west", second.Id, 1201); err == nil {
		t.Fatal("cloning with an existing name must fail")
	}
	if _, err := svc.CloneInbound(kind, model.VpnScopeInbound, "Bad Name!", second.Id, 1201); err == nil {
		t.Fatal("cloning with an invalid name must fail")
	}
	if _, err := svc.CloneInbound(kind, model.VpnScopeInbound, "port-clash", def.Id, def.Port); err == nil {
		t.Fatal("cloning onto the default's own TCP port must fail")
	}
	if _, err := svc.CloneInbound(kind, model.VpnScopeInbound, "port-clash-self", second.Id, second.Port); err == nil {
		t.Fatal("cloning onto the source's own port must fail")
	}
}

// TestAttachCandidatesAndAttach: the picker lists exactly the users
// not entitled to the inbound, and attaching materialises the
// entitlement (pinning the fallback) on the shared IPsec row without
// disturbing the sibling kind's share.
func TestAttachCandidatesAndAttach(t *testing.T) {
	svc, _ := newActionService(t)
	ikev2 := model.VpnInboundKindIKEv2
	l2tp := model.VpnInboundKindL2TP
	ikeDef := mustDefault(t, ikev2)
	l2tpDef := mustDefault(t, l2tp)
	ikeSecond := mustCreateInbound(t, &model.VpnInbound{
		Kind: ikev2, Name: "ike-eu", Port: 0, Subnet: "10.14.0.0/24", Enable: true,
	})

	seedActL2TPUser(t, "ipsec-a", model.FormatInboundIds([]int{ikeDef.Id}), 0, 0)
	seedActL2TPUser(t, "ipsec-b", model.FormatInboundIds([]int{ikeSecond.Id}), 0, 0)
	seedActL2TPUser(t, "ipsec-c", "", 0, 0)

	candidates, err := svc.AttachCandidates(ikev2, "", ikeSecond.Id)
	if err != nil {
		t.Fatalf("AttachCandidates: %v", err)
	}
	var candNames []string
	for _, c := range candidates {
		candNames = append(candNames, c.Name)
	}
	if got := sortedStrings(candNames); !equalStrings(got, []string{"ipsec-a", "ipsec-c"}) {
		t.Fatalf("candidates = %v, want [ipsec-a ipsec-c] (ipsec-b already entitled)", got)
	}

	result, err := svc.AttachUsers(ikev2, "", ikeSecond.Id, []string{"ipsec-a", "ipsec-b", "ipsec-c", "ghost"})
	if err != nil {
		t.Fatalf("AttachUsers: %v", err)
	}
	if got := sortedStrings(result.Attached); !equalStrings(got, []string{"ipsec-a", "ipsec-c"}) {
		t.Fatalf("attached = %v, want [ipsec-a ipsec-c]", got)
	}
	if got := sortedStrings(result.Skipped); !equalStrings(got, []string{"ghost", "ipsec-b"}) {
		t.Fatalf("skipped = %v, want [ghost ipsec-b]", got)
	}
	if len(result.Errors) != 0 {
		t.Fatalf("attach errors = %v, want none", result.Errors)
	}

	// ipsec-a: the IKEv2 share becomes [default, second]; the L2TP
	// share stays the implicit default fallback (no L2TP ids stored).
	storedA := model.ParseInboundIds(l2tpUserStored(t, "ipsec-a"))
	if len(storedA) != 2 || !model.InboundIdsContain(storedA, ikeDef.Id) || !model.InboundIdsContain(storedA, ikeSecond.Id) {
		t.Fatalf("ipsec-a stored = %v, want [ikeDefault ikeSecond]", storedA)
	}
	// ipsec-c rode the fallback: attaching pins the IKEv2 default next
	// to the new inbound instead of silently dropping it.
	storedC := model.ParseInboundIds(l2tpUserStored(t, "ipsec-c"))
	if len(storedC) != 2 || !model.InboundIdsContain(storedC, ikeDef.Id) || !model.InboundIdsContain(storedC, ikeSecond.Id) {
		t.Fatalf("ipsec-c stored = %v, want [ikeDefault ikeSecond]", storedC)
	}
	// The sibling kind's effective entitlement is unchanged for both.
	inbounds, err := NewVpnInboundService().ListInbounds("")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"ipsec-a", "ipsec-c"} {
		if got := EntitledInboundIds(l2tpUserStored(t, name), l2tp, inbounds); len(got) != 1 || got[0] != l2tpDef.Id {
			t.Fatalf("%s L2TP entitlement = %v, want [l2tpDefault]", name, got)
		}
	}

	// After attaching, the picker is empty for this inbound.
	candidates, err = svc.AttachCandidates(ikev2, "", ikeSecond.Id)
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 0 {
		t.Fatalf("candidates after attach = %v, want none", candidates)
	}
}

// TestEntitledUsersScopeIsolation: OpenVPN users of the module scope
// never surface in the unified (inbound) scope's action sets, even when
// their stored entitlement names an inbound-scope inbound.
func TestEntitledUsersScopeIsolation(t *testing.T) {
	svc, _ := newActionService(t)
	kind := model.VpnInboundKindOpenVPN
	def := mustDefault(t, kind)

	seedOvpnUser(t, "inbound-user", model.VpnScopeInbound, model.FormatInboundIds([]int{def.Id}), 1, 2)
	seedOvpnUser(t, "module-user", model.VpnScopeModule, model.FormatInboundIds([]int{def.Id}), 3, 4)

	_, users, err := svc.EntitledUsers(kind, model.VpnScopeInbound, def.Id)
	if err != nil {
		t.Fatalf("EntitledUsers: %v", err)
	}
	if len(users) != 1 || users[0].Name != "inbound-user" {
		t.Fatalf("entitled users = %+v, want only inbound-user", users)
	}
	candidates, err := svc.AttachCandidates(kind, model.VpnScopeInbound, def.Id)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range candidates {
		if c.Name == "module-user" {
			t.Fatal("module-scope user must not appear as an attach candidate on the inbound surface")
		}
	}
	_ = ocUserStored // keep helper referenced if unused in future edits
}
