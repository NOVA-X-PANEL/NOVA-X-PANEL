package service

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

// TestAdoptIssuedCertUsersCreatesDisabledRows pins Fix 3.2: cert
// adoption (the getStatus path that resurrects easy-rsa certs with no
// DB row — e.g. left behind by a DB restore) must create the rows
// DISABLED, so a leftover cert can never silently become a working
// empty-password account. Known names and the server cert are skipped.
func TestAdoptIssuedCertUsersCreatesDisabledRows(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()

	easyRsaDir := t.TempDir()
	issuedDir := filepath.Join(easyRsaDir, "pki", "issued")
	if err := os.MkdirAll(issuedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"alice", "bob", "server"} {
		if err := os.WriteFile(filepath.Join(issuedDir, name+".crt"), []byte("cert"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// bob already has a row somewhere (any scope): never adopted.
	known := map[string]bool{"bob": true}
	adopted := adoptIssuedCertUsers(db, easyRsaDir, known)
	if len(adopted) != 1 || adopted[0].Name != "alice" {
		t.Fatalf("adopted = %+v, want exactly [alice]", adopted)
	}
	if adopted[0].Enable {
		t.Fatal("adopted user must be created DISABLED")
	}
	if adopted[0].EffectiveScope() != model.VpnScopeModule {
		t.Fatalf("adopted user scope = %q, want module", adopted[0].Scope)
	}

	var row model.OpenVPNUser
	if err := db.Where("name = ?", "alice").First(&row).Error; err != nil {
		t.Fatalf("adopted row must be persisted: %v", err)
	}
	if row.Enable {
		t.Fatal("persisted adopted row must be disabled")
	}
	var count int64
	if err := db.Model(&model.OpenVPNUser{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("user rows = %d, want 1 (bob skipped as known, server skipped)", count)
	}

	// A second pass adopts nothing new.
	if again := adoptIssuedCertUsers(db, easyRsaDir, known); len(again) != 0 {
		t.Fatalf("second pass adopted %+v, want none", again)
	}
}
