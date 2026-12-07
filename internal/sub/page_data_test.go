package sub

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/xray"
)

// A single getSubs entry can hold several links (one per host of an inbound)
// joined by newlines. BuildPageData must split them into one entry per link, with
// the email replicated, so the subpage renders one row per host instead of
// collapsing them onto a single mangled line.
func TestBuildPageData_SplitsMultiHostLinks(t *testing.T) {
	s := &SubService{}
	subs := []string{
		"vless://a@h1:443?type=tcp#DE-john@x\nvless://a@h2:443?type=tcp#DE-john@x\nvless://a@h3:443?type=tcp#DE-john@x",
		"vless://b@h:443?type=tcp#FR-alice@x",
	}
	emails := []string{"john@x", "alice@x"}

	page := s.BuildPageData("s1", "", xray.ClientTraffic{}, 0, subs, emails, "", "", "", "/", "", "")

	if len(page.Result) != 4 {
		t.Fatalf("Result len = %d, want 4 (3 host links + 1 single link)", len(page.Result))
	}
	for i, link := range page.Result {
		if strings.Contains(link, "\n") {
			t.Fatalf("Result[%d] still multi-line: %q", i, link)
		}
	}
	wantEmails := []string{"john@x", "john@x", "john@x", "alice@x"}
	if !reflect.DeepEqual(page.Emails, wantEmails) {
		t.Fatalf("Emails = %v, want %v", page.Emails, wantEmails)
	}
}

func TestSubIsOnline(t *testing.T) {
	tests := []struct {
		name   string
		sub    []string
		online []string
		want   bool
	}{
		{name: "nobody online", sub: []string{"a@x"}, online: nil, want: false},
		{name: "no sub emails", sub: nil, online: []string{"a@x"}, want: false},
		{name: "sub client online", sub: []string{"a@x"}, online: []string{"z@x", "a@x"}, want: true},
		{name: "only other clients online", sub: []string{"a@x"}, online: []string{"z@x"}, want: false},
		{name: "any of several sub entries online", sub: []string{"a@x", "b@x"}, online: []string{"b@x"}, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := subIsOnline(tt.sub, tt.online); got != tt.want {
				t.Fatalf("subIsOnline(%v, %v) = %v, want %v", tt.sub, tt.online, got, tt.want)
			}
		})
	}
}

func TestBuildPageData_IsOnlineFalseWithoutLiveConnections(t *testing.T) {
	s := &SubService{}

	page := s.BuildPageData("s1", "", xray.ClientTraffic{}, 0, []string{"vless://a@h1:443?type=tcp#DE-john@x"}, []string{"john@x"}, "", "", "", "/", "", "")

	if page.IsOnline {
		t.Fatal("IsOnline must be false when the subscription's client has no live connection")
	}
}

// TestBuildPageData_IsOnlineTrueForModuleOnlyL2TPRow is the defect #1
// sub gap: a live IKEv2/L2TP user read isOnline:false on /info while its
// counters were correct, because BuildPageData consulted only the Xray
// online set. A module-only L2TP identity (no Xray record at all) with
// a live l2_tp_sessions row must read online, and must read offline
// again once the session ends.
func TestBuildPageData_IsOnlineTrueForModuleOnlyL2TPRow(t *testing.T) {
	initSubDB(t)
	db := database.GetDB()
	s := &SubService{}

	user := &model.L2TPUser{Name: "diag7a", Password: "pw", Enable: true, SubId: "sub-diag7a"}
	if err := db.Create(user).Error; err != nil {
		t.Fatalf("seed L2TP user: %v", err)
	}
	sess := &model.L2TPSession{
		Name: "diag7a", Interface: "ppp0", RemoteIp: "203.0.113.9",
		ConnectedAt: time.Now().Unix(), UpdatedAt: time.Now().UnixMilli(),
	}
	if err := db.Create(sess).Error; err != nil {
		t.Fatalf("seed L2TP session: %v", err)
	}

	page := s.BuildPageData("sub-diag7a", "", xray.ClientTraffic{Enable: true}, 0,
		[]string{"vless://a@h1:443?type=tcp#DE-diag7a"}, []string{"diag7a"}, "", "", "", "/", "", "")
	if !page.IsOnline {
		t.Fatal("IsOnline must be true for a module-only L2TP user with a live session row")
	}

	if err := db.Model(sess).Update("ended", true).Error; err != nil {
		t.Fatal(err)
	}
	page = s.BuildPageData("sub-diag7a", "", xray.ClientTraffic{Enable: true}, 0,
		[]string{"vless://a@h1:443?type=tcp#DE-diag7a"}, []string{"diag7a"}, "", "", "", "/", "", "")
	if page.IsOnline {
		t.Fatal("IsOnline must be false again once the L2TP session ends")
	}
}

// D2: a unified VPN-only client ALWAYS has a ClientRecord, so the old
// moduleOnlyTraffic bail (xrayClients > 0 → false) made /info report
// isOnline:false and zero headline traffic for every real VPN-only
// customer. With a record present the fold must still apply, the
// record email must be in the returned emails (that is what the online
// set keys on), and BuildPageData must read online while the L2TP
// session lives.
func TestModuleOnlyTraffic_UnifiedClientWithRecord(t *testing.T) {
	initSubDB(t)
	db := database.GetDB()
	s := &SubService{}

	rec := &model.ClientRecord{Email: "qaunified", SubID: "sub-qaunified", Enable: true}
	if err := db.Create(rec).Error; err != nil {
		t.Fatalf("seed ClientRecord: %v", err)
	}
	user := &model.L2TPUser{Name: "qaunified", Password: "pw", Enable: true, SubId: "sub-qaunified", Up: 100, Down: 200}
	if err := db.Create(user).Error; err != nil {
		t.Fatalf("seed L2TP user: %v", err)
	}
	sess := &model.L2TPSession{
		Name: "qaunified", Interface: "ppp0", RemoteIp: "203.0.113.9",
		ConnectedAt: time.Now().Unix(), UpdatedAt: time.Now().UnixMilli(),
	}
	if err := db.Create(sess).Error; err != nil {
		t.Fatalf("seed L2TP session: %v", err)
	}

	traffic, emails, ok := moduleOnlyTraffic("sub-qaunified")
	if !ok {
		t.Fatal("moduleOnlyTraffic must be ok for a unified VPN-only client with a ClientRecord")
	}
	if traffic.Up != 100 || traffic.Down != 200 {
		t.Fatalf("moduleOnlyTraffic traffic = %d/%d, want 100/200", traffic.Up, traffic.Down)
	}
	found := false
	for _, e := range emails {
		if e == "qaunified" {
			found = true
		}
	}
	if !found {
		t.Fatalf("moduleOnlyTraffic emails = %v, want the record email in the list", emails)
	}

	page := s.BuildPageData("sub-qaunified", "", traffic, 0, []string{}, emails, "", "", "", "/", "", "")
	if !page.IsOnline {
		t.Fatal("IsOnline must be true for a unified VPN-only client with a live L2TP session")
	}
	if page.UploadByte != 100 || page.DownloadByte != 200 {
		t.Fatalf("headline traffic = %d/%d, want 100/200", page.UploadByte, page.DownloadByte)
	}
}
