package service

import (
	"path/filepath"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

func TestVPNInitialState(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()
	for _, state := range []string{"disabled", "enabled", "standalone"} {
		t.Run(state, func(t *testing.T) {
			sub := "qa-" + state
			if state != "standalone" {
				parent := &model.ClientRecord{Email: sub, SubID: sub, Enable: true}
				if err := db.Create(parent).Error; err != nil {
					t.Fatal(err)
				}
				if state == "disabled" {
					if err := db.Model(parent).UpdateColumn("enable", false).Error; err != nil {
						t.Fatal(err)
					}
				}
			}
			oc := &model.OpenConnectUser{Name: sub, SubId: sub, Enable: true}
			ip := &model.L2TPUser{Name: sub, SubId: sub, Enable: true}
			ov := &model.OpenVPNUser{Name: sub, SubId: sub, Enable: true}
			for _, tc := range []struct {
				row  any
				flag *bool
			}{{oc, &oc.Enable}, {ip, &ip.Enable}, {ov, &ov.Enable}} {
				if err := createLinkedVPNUser(db, tc.row, sub); err != nil {
					t.Fatal(err)
				}
				var flags []bool
				if err := db.Model(tc.row).Where("sub_id = ?", sub).Pluck("enable", &flags).Error; err != nil {
					t.Fatal(err)
				}
				want := state != "disabled"
				if len(flags) != 1 || flags[0] != want || *tc.flag != want {
					t.Fatalf("%T database=%v memory=%v want %v", tc.row, flags, *tc.flag, want)
				}
			}
		})
	}
}

func TestVPNInitialStateRollback(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()
	if db.Dialector.Name() != "sqlite" {
		t.Skip("SQLite trigger")
	}
	p := &model.ClientRecord{Email: "qa-rollback", SubID: "qa-rollback"}
	if err := db.Create(p).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(p).UpdateColumn("enable", false).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("CREATE TRIGGER qa_block BEFORE UPDATE OF enable ON open_connect_users BEGIN SELECT RAISE(ABORT,'test failure'); END").Error; err != nil {
		t.Fatal(err)
	}
	u := &model.OpenConnectUser{Name: p.Email, SubId: p.SubID, Enable: true}
	if err := createLinkedVPNUser(db, u, p.SubID); err == nil {
		t.Fatal("expected write error")
	}
	var n int64
	if err := db.Model(&model.OpenConnectUser{}).Where("name = ?", p.Email).Count(&n).Error; err != nil || n != 0 {
		t.Fatalf("rows after rollback=%d err=%v", n, err)
	}
}

func TestVPNInitialStateCiscoCreate(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()
	p := &model.ClientRecord{Email: "qa-cisco", SubID: "qacisco012345678"}
	if err := db.Create(p).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(p).UpdateColumn("enable", false).Error; err != nil {
		t.Fatal(err)
	}
	if err := NewOpenConnectService().AddClientWithSubInbounds(p.Email, "", 1, 0, 0, p.SubID, "", "", 0); err != nil {
		t.Fatal(err)
	}
	var oc model.OpenConnectUser
	if err := db.Where("sub_id = ?", p.SubID).First(&oc).Error; err != nil {
		t.Fatal(err)
	}
	if oc.Enable || oc.TotalGB != 1 {
		t.Fatalf("enable=%v limit=%d", oc.Enable, oc.TotalGB)
	}
}
