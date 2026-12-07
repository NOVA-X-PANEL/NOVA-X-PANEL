package service

import (
	"path/filepath"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

// Tests for the per-inbound traffic baselines behind the unified
// Inbounds page's VPN row counters: a row must show only the usage its
// entitled users accrued WHILE entitled to it — never their lifetime
// history. Helpers seed users with raw db.Create (the pre-baseline
// "legacy" state) unless a hook is the thing under test.

func statsFor(t *testing.T, inboundId int) vpnRowTraffic {
	t.Helper()
	rows, err := NewVpnInboundService().ListInbounds("")
	if err != nil {
		t.Fatalf("ListInbounds: %v", err)
	}
	stats, err := NewUnifiedInboundService().vpnRowStats(rows)
	if err != nil {
		t.Fatalf("vpnRowStats: %v", err)
	}
	return stats[inboundId]
}

func bumpOvpnUser(t *testing.T, name string, up, down int64) {
	t.Helper()
	db := database.GetDB()
	var u model.OpenVPNUser
	if err := db.Where("name = ?", name).First(&u).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&u).Updates(map[string]any{"up": u.Up + up, "down": u.Down + down}).Error; err != nil {
		t.Fatal(err)
	}
}

func bumpOCUser(t *testing.T, name string, up, down int64) {
	t.Helper()
	db := database.GetDB()
	var u model.OpenConnectUser
	if err := db.Where("name = ?", name).First(&u).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&u).Updates(map[string]any{"up": u.Up + up, "down": u.Down + down}).Error; err != nil {
		t.Fatal(err)
	}
}

func baselineRow(t *testing.T, inboundId int, userKind, userName string) (model.VpnInboundTrafficBaseline, bool) {
	t.Helper()
	var b model.VpnInboundTrafficBaseline
	err := database.GetDB().Where("inbound_id = ? AND user_kind = ? AND user_name = ?",
		inboundId, userKind, userName).First(&b).Error
	if err != nil {
		return b, false
	}
	return b, true
}

// TestVpnBaselineFreshDefaultStartsAtZero is the user's exact report:
// every old inbound deleted, a fresh default created — the existing
// users fall back to it, and the row must read zero, not their ~12 GB
// of lifetime history. Usage after the create counts normally.
func TestVpnBaselineFreshDefaultStartsAtZero(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	svc := NewVpnInboundService()

	// A pre-existing user with a big lifetime history, entitled to the
	// migration default by fallback (empty stored list).
	seedOvpnUser(t, "heavy", model.VpnScopeInbound, "", 928_875_115, 11_984_498_388)

	// The admin deletes the old default (kind left empty) and creates
	// a fresh one, exactly like the live report.
	def := mustDefault(t, model.VpnInboundKindOpenVPN)
	if err := svc.DeleteInbound(def.Id); err != nil {
		t.Fatalf("DeleteInbound(old default): %v", err)
	}
	fresh := mustCreateInbound(t, &model.VpnInbound{
		Kind: model.VpnInboundKindOpenVPN, Name: "open", Remark: "Open",
		Port: 8081, Proto: "udp", Subnet: "10.8.0.0/24", Enable: true,
	})
	if !fresh.IsDefault {
		t.Fatal("the fresh inbound must be the default of the emptied kind")
	}

	st := statsFor(t, fresh.Id)
	if st.count != 1 || st.up != 0 || st.down != 0 {
		t.Fatalf("fresh default must read zero, got count=%d up=%d down=%d", st.count, st.up, st.down)
	}
	if b, ok := baselineRow(t, fresh.Id, vpnBaselineUserOpenVPN, "heavy"); !ok ||
		b.Up != 928_875_115 || b.Down != 11_984_498_388 {
		t.Fatalf("create must baseline entitled users at current counters, got %+v ok=%v", b, ok)
	}

	// New usage accrues on top of the baseline.
	bumpOvpnUser(t, "heavy", 300, 400)
	st = statsFor(t, fresh.Id)
	if st.up != 300 || st.down != 400 {
		t.Fatalf("usage after create must accrue, got up=%d down=%d", st.up, st.down)
	}
}

// TestVpnBaselineSelfHealOnUpgrade: inbounds and users that predate
// the baseline table (no baseline rows at all) read zero on the first
// stats pass — the missing baseline initialises to the current
// counters — and count only usage accrued afterwards.
func TestVpnBaselineSelfHealOnUpgrade(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	def := mustDefault(t, model.VpnInboundKindOpenVPN)
	seedOvpnUser(t, "legacy-heavy", model.VpnScopeInbound, "", 5_000, 9_000)

	if _, ok := baselineRow(t, def.Id, vpnBaselineUserOpenVPN, "legacy-heavy"); ok {
		t.Fatal("precondition: no baseline row may exist before the first stats pass")
	}
	st := statsFor(t, def.Id)
	if st.count != 1 || st.up != 0 || st.down != 0 {
		t.Fatalf("legacy inbound must self-heal to zero, got count=%d up=%d down=%d", st.count, st.up, st.down)
	}
	if b, ok := baselineRow(t, def.Id, vpnBaselineUserOpenVPN, "legacy-heavy"); !ok || b.Up != 5_000 || b.Down != 9_000 {
		t.Fatalf("self-heal must persist the baseline at current counters, got %+v ok=%v", b, ok)
	}
	bumpOvpnUser(t, "legacy-heavy", 250, 250)
	st = statsFor(t, def.Id)
	if st.up != 250 || st.down != 250 {
		t.Fatalf("post-heal usage must accrue, got up=%d down=%d", st.up, st.down)
	}
}

// TestVpnBaselinePromotionBaselinesFallbackUsers: deleting the default
// promotes the successor; fallback users land on it with a baseline at
// promotion time, so the promoted row starts at zero for them.
func TestVpnBaselinePromotionBaselinesFallbackUsers(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	svc := NewVpnInboundService()
	def := mustDefault(t, model.VpnInboundKindOpenVPN)
	second := mustCreateInbound(t, &model.VpnInbound{
		Kind: model.VpnInboundKindOpenVPN, Name: "second", Port: 1196,
		Proto: "udp", Subnet: "10.9.0.0/24", Enable: true,
	})
	seedOvpnUser(t, "rider", model.VpnScopeInbound, "", 4_000, 6_000)

	if err := svc.DeleteInbound(def.Id); err != nil {
		t.Fatalf("DeleteInbound(default): %v", err)
	}
	promoted, err := svc.DefaultInbound(model.VpnInboundKindOpenVPN)
	if err != nil || promoted == nil || promoted.Id != second.Id {
		t.Fatalf("second must be promoted to default: %v %+v", err, promoted)
	}
	st := statsFor(t, second.Id)
	if st.count != 1 || st.up != 0 || st.down != 0 {
		t.Fatalf("promoted default must read zero for fallback users, got count=%d up=%d down=%d", st.count, st.up, st.down)
	}
	bumpOvpnUser(t, "rider", 10, 20)
	st = statsFor(t, second.Id)
	if st.up != 10 || st.down != 20 {
		t.Fatalf("usage after promotion must accrue, got up=%d down=%d", st.up, st.down)
	}
}

// TestVpnBaselineAttachHidesHistory: attaching an existing user (with
// a lifetime history) to another inbound baselines them there — the
// target row counts only what they do after the attach.
func TestVpnBaselineAttachHidesHistory(t *testing.T) {
	svc, _ := newActionService(t)
	def := mustDefault(t, model.VpnInboundKindOpenConnect)
	extra := mustCreateInbound(t, &model.VpnInbound{
		Kind: model.VpnInboundKindOpenConnect, Name: "oc-extra", Port: 4444, Enable: true,
	})
	seedOCUser(t, "traveller", "", 7_000, 8_000)

	res, err := svc.AttachUsers(model.VpnInboundKindOpenConnect, "", extra.Id, []string{"traveller"})
	if err != nil {
		t.Fatalf("AttachUsers: %v", err)
	}
	if len(res.Attached) != 1 {
		t.Fatalf("want the user attached, got %+v", res)
	}
	if b, ok := baselineRow(t, extra.Id, vpnBaselineUserOpenConnect, "traveller"); !ok || b.Up != 7_000 || b.Down != 8_000 {
		t.Fatalf("attach must baseline at current counters, got %+v ok=%v", b, ok)
	}
	st := statsFor(t, extra.Id)
	if st.count != 1 || st.up != 0 || st.down != 0 {
		t.Fatalf("attach target must read zero, got count=%d up=%d down=%d", st.count, st.up, st.down)
	}
	bumpOCUser(t, "traveller", 100, 100)
	st = statsFor(t, extra.Id)
	if st.up != 100 || st.down != 100 {
		t.Fatalf("post-attach usage must accrue on the target, got up=%d down=%d", st.up, st.down)
	}
	// The default row (self-healed on first sight, then accruing the
	// same new usage — the user is entitled to both).
	st = statsFor(t, def.Id)
	if st.up != 100 || st.down != 100 {
		t.Fatalf("default row must show only post-heal usage, got up=%d down=%d", st.up, st.down)
	}
}

// TestVpnBaselineResetRebaselines: the row menu's Reset Traffic zeroes
// the user counters AND re-baselines the inbound, so the row reads 0
// and counts fresh usage from there.
func TestVpnBaselineResetRebaselines(t *testing.T) {
	svc, _ := newActionService(t)
	def := mustDefault(t, model.VpnInboundKindOpenConnect)
	seedOCUser(t, "resetter", "", 4_000, 4_000)

	// Establish the baseline (self-heal) and accrue some usage.
	_ = statsFor(t, def.Id)
	bumpOCUser(t, "resetter", 500, 500)
	if st := statsFor(t, def.Id); st.up != 500 || st.down != 500 {
		t.Fatalf("precondition: want 500/500 accrued, got %d/%d", st.up, st.down)
	}

	reset, err := svc.ResetInboundTraffic(model.VpnInboundKindOpenConnect, "", def.Id)
	if err != nil || reset != 1 {
		t.Fatalf("ResetInboundTraffic: reset=%d err=%v", reset, err)
	}
	if b, ok := baselineRow(t, def.Id, vpnBaselineUserOpenConnect, "resetter"); !ok || b.Up != 0 || b.Down != 0 {
		t.Fatalf("reset must re-baseline at zero, got %+v ok=%v", b, ok)
	}
	if st := statsFor(t, def.Id); st.up != 0 || st.down != 0 {
		t.Fatalf("row must read zero after reset, got %d/%d", st.up, st.down)
	}
	bumpOCUser(t, "resetter", 42, 43)
	if st := statsFor(t, def.Id); st.up != 42 || st.down != 43 {
		t.Fatalf("post-reset usage must accrue, got %d/%d", st.up, st.down)
	}
}

// TestVpnBaselineDeleteDiscards: deleting an inbound removes its
// baseline rows; other inbounds' baselines are untouched.
func TestVpnBaselineDeleteDiscards(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	svc := NewVpnInboundService()
	def := mustDefault(t, model.VpnInboundKindOpenVPN)
	extra := mustCreateInbound(t, &model.VpnInbound{
		Kind: model.VpnInboundKindOpenVPN, Name: "to-delete", Port: 1197,
		Proto: "udp", Subnet: "10.10.0.0/24", Enable: true,
	})
	seedOvpnUser(t, "both", model.VpnScopeInbound,
		model.FormatInboundIds([]int{def.Id, extra.Id}), 1_000, 2_000)
	// Materialise baselines for both rows.
	_ = statsFor(t, def.Id)
	_ = statsFor(t, extra.Id)
	if _, ok := baselineRow(t, extra.Id, vpnBaselineUserOpenVPN, "both"); !ok {
		t.Fatal("precondition: baseline for the extra inbound must exist")
	}
	if err := svc.DeleteInbound(extra.Id); err != nil {
		t.Fatalf("DeleteInbound: %v", err)
	}
	if _, ok := baselineRow(t, extra.Id, vpnBaselineUserOpenVPN, "both"); ok {
		t.Fatal("deleting an inbound must discard its baselines")
	}
	if _, ok := baselineRow(t, def.Id, vpnBaselineUserOpenVPN, "both"); !ok {
		t.Fatal("the surviving inbound's baselines must be untouched")
	}
}

// TestVpnBaselineSelfHealIPsecNeverRestoresHistory pins the defect #2
// investigation for the user's exact shape (one L2TP user entitled to
// both IPsec inbounds, no baseline rows): the first stats pass reads
// zero — the missing baseline self-heals to the current counters — and
// later passes show ONLY usage accrued after that pass, never the old
// total. A "zero then back to the previous total" fluctuation cannot
// come from the baseline resolver: once a baseline is created at the
// current counters the earlier history is permanently excluded from
// the row. (The live diagnostics agree: Turkey's baselines for
// inbounds 20/21 exist at 0/0 and the user counters were monotonic.)
func TestVpnBaselineSelfHealIPsecNeverRestoresHistory(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()
	l2tpDef := mustDefault(t, model.VpnInboundKindL2TP)
	ikev2Def := mustDefault(t, model.VpnInboundKindIKEv2)
	seedActL2TPUser(t, "legacy-ipsec", "", 5_000, 9_000)

	if _, ok := baselineRow(t, l2tpDef.Id, vpnBaselineUserIPsec, "legacy-ipsec"); ok {
		t.Fatal("precondition: no baseline row may exist before the first stats pass")
	}
	for _, id := range []int{l2tpDef.Id, ikev2Def.Id} {
		if st := statsFor(t, id); st.count != 1 || st.up != 0 || st.down != 0 {
			t.Fatalf("legacy IPsec inbound %d must self-heal to zero, got count=%d up=%d down=%d", id, st.count, st.up, st.down)
		}
	}
	if b, ok := baselineRow(t, l2tpDef.Id, vpnBaselineUserIPsec, "legacy-ipsec"); !ok || b.Up != 5_000 || b.Down != 9_000 {
		t.Fatalf("self-heal must persist the baseline at current counters, got %+v ok=%v", b, ok)
	}

	// Usage after the heal accrues — and only that usage ever shows.
	var u model.L2TPUser
	if err := db.Where("name = ?", "legacy-ipsec").First(&u).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&u).Updates(map[string]any{"up": u.Up + 250, "down": u.Down + 250}).Error; err != nil {
		t.Fatal(err)
	}
	for _, id := range []int{l2tpDef.Id, ikev2Def.Id} {
		if st := statsFor(t, id); st.up != 250 || st.down != 250 {
			t.Fatalf("post-heal usage on inbound %d must be 250/250 (never the 5250/9250 history), got up=%d down=%d", id, st.up, st.down)
		}
	}
	// A further pass with no new usage is stable — no zero flash, no
	// return of the old total.
	for _, id := range []int{l2tpDef.Id, ikev2Def.Id} {
		if st := statsFor(t, id); st.up != 250 || st.down != 250 {
			t.Fatalf("stable pass on inbound %d must stay 250/250, got up=%d down=%d", id, st.up, st.down)
		}
	}
}

// TestVpnBaselineEntitlementLossDropsRow: when a user's entitlement
// loses one of two inbounds (the module setters route through
// syncVpnUserBaselines), that baseline row is dropped while the kept
// inbound's baseline survives; gaining the inbound back re-baselines
// at the then-current counters, hiding the interim history.
func TestVpnBaselineEntitlementLossDropsRow(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	def := mustDefault(t, model.VpnInboundKindOpenConnect)
	extra := mustCreateInbound(t, &model.VpnInbound{
		Kind: model.VpnInboundKindOpenConnect, Name: "oc-side", Port: 4445, Enable: true,
	})
	both := model.FormatInboundIds([]int{def.Id, extra.Id})
	seedOCUser(t, "shifter", both, 2_000, 3_000)
	_ = statsFor(t, def.Id) // self-heal creates both baselines
	if _, ok := baselineRow(t, extra.Id, vpnBaselineUserOpenConnect, "shifter"); !ok {
		t.Fatal("precondition: baseline for the extra inbound must exist")
	}

	// Lose the extra inbound.
	syncVpnUserBaselines(vpnBaselineUserOpenConnect, "", "shifter",
		both, model.FormatInboundIds([]int{def.Id}), 2_000, 3_000)
	if _, ok := baselineRow(t, extra.Id, vpnBaselineUserOpenConnect, "shifter"); ok {
		t.Fatal("losing an entitlement must drop its baseline row")
	}
	if _, ok := baselineRow(t, def.Id, vpnBaselineUserOpenConnect, "shifter"); !ok {
		t.Fatal("the kept inbound's baseline must survive")
	}

	// Gain it back later, after more usage: re-baseline at the
	// then-current counters.
	syncVpnUserBaselines(vpnBaselineUserOpenConnect, "", "shifter",
		model.FormatInboundIds([]int{def.Id}), both, 2_600, 3_900)
	if b, ok := baselineRow(t, extra.Id, vpnBaselineUserOpenConnect, "shifter"); !ok || b.Up != 2_600 || b.Down != 3_900 {
		t.Fatalf("regaining an entitlement must re-baseline at current counters, got %+v ok=%v", b, ok)
	}
}
