package service

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"gorm.io/gorm"
)

func TestVPNFinalRollbackAndRetry(t *testing.T) {
	dir := t.TempDir()
	dbtest.InitDB(t, filepath.Join(dir, "test.db"))
	db := database.GetDB()
	user := model.L2TPUser{Name: "fixture", Password: "fixture-only"}
	if err := db.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "final.json")
	data := []byte("sample")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	fold := func(tx *gorm.DB) error { return addVPNBytes(tx, &model.L2TPUser{}, user.Name, 123, 456) }
	fail := errors.New("simulated failure")
	err := commitVPNFinal(db, path, data, func(tx *gorm.DB) error {
		if err := fold(tx); err != nil {
			return err
		}
		return fail
	})
	if !errors.Is(err, fail) {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	if err := commitVPNFinal(db, path, data, fold); err != nil {
		t.Fatal(err)
	}
	if err := db.First(&user, user.Id).Error; err != nil {
		t.Fatal(err)
	}
	if user.Up != 123 || user.Down != 456 {
		t.Fatal("incorrect retry accounting")
	}
}

func TestOpenConnectRejectsPartialCounters(t *testing.T) {
	for _, sample := range []string{`[{"Username":"fixture","RX":100}]`, `[{"Username":"fixture","TX":0,"RX":"bad"}]`} {
		if _, err := ParseOcctlUsers([]byte(sample)); err == nil {
			t.Fatal("accepted incomplete snapshot")
		}
	}
}

func TestIKEv2IncompleteSnapshot(t *testing.T) {
	header := "Security Associations (1 up, 0 connecting):"
	if completeIPSecSnapshot(header, nil) {
		t.Fatal("missing SA treated as disconnected")
	}
	if completeIPSecSnapshot(header, []IPSecLiveSession{{ConnName: "IKEv2-EAP", Identity: "fixture"}}) {
		t.Fatal("missing counters accepted")
	}
}

func TestOpenConnectReusedIDCountsNewSession(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "test.db"))
	db := database.GetDB()
	user := model.OpenConnectUser{Name: "fixture", Password: "fixture-only"}
	if err := db.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	svc := NewOpenConnectService()
	for _, start := range []int64{1000, 1000, 2000} {
		if err := svc.ApplyLiveSessionDeltas([]OpenConnectLiveSession{{Name: user.Name, SessionId: "7", ConnectedAt: start, BytesReceived: 100, BytesSent: 300}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.First(&user, user.Id).Error; err != nil || user.Up != 200 || user.Down != 600 {
		t.Fatalf("reused ID: %d/%d err=%v", user.Up, user.Down, err)
	}
}

func TestVPNFinalUnlinkRetry(t *testing.T) {
	dir := t.TempDir()
	dbtest.InitDB(t, filepath.Join(dir, "test.db"))
	db := database.GetDB()
	path := filepath.Join(dir, "final.json")
	data := []byte("sample")
	calls := 0
	fold := func(tx *gorm.DB) error { calls++; return nil }
	// Simulate an unlink error after commit, then replay the same record.
	if err := commitVPNFinal(db, path, data, fold); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := commitVPNFinal(db, path, data, fold); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("folded %d times", calls)
	}
}

func TestL2TPShortSessionWithoutLiveSample(t *testing.T) {
	dir := t.TempDir()
	dbtest.InitDB(t, filepath.Join(dir, "test.db"))
	setL2TPHookTestPaths(t, dir)
	db := database.GetDB()
	user := model.L2TPUser{Name: "short", Password: "fixture-only"}
	if err := db.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(l2tpFinalDir(), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(l2tpFinalDir(), "short.json")
	if err := os.WriteFile(path, []byte(`{"user":"short","interface":"ppp1","rx":101,"tx":303,"since":10,"at":11}`), 0600); err != nil {
		t.Fatal(err)
	}
	svc := NewL2TPService()
	svc.processFinalRecords(db)
	svc.processFinalRecords(db)
	if err := db.First(&user, user.Id).Error; err != nil || user.Up != 101 || user.Down != 303 {
		t.Fatalf("short session: %d/%d err=%v", user.Up, user.Down, err)
	}
}
