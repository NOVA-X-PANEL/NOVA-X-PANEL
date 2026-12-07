package controller

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/web/entity"
	"github.com/mhsanaei/3x-ui/v3/internal/web/service"
)

// probePKIPresent reports whether the host has an OpenVPN PKI the
// panel's stack gate accepts (CA cert + key, plus openssl for the
// issuance fallback). The success/entitlement branches below need it;
// without it they skip instead of failing on host state.
func probePKIPresent(t *testing.T) bool {
	t.Helper()
	if _, err := os.Stat("/etc/openvpn/easy-rsa/pki/ca.crt"); err != nil {
		return false
	}
	if _, err := os.Stat("/etc/openvpn/easy-rsa/pki/private/ca.key"); err != nil {
		return false
	}
	_, err := exec.LookPath("openssl")
	return err == nil
}

// TestInboundIdsValueJSON pins the F7 array-form fix: inboundIds
// arrives as a real JSON array ([19]) as well as a string ("[19]").
// A plain string field silently dropped the array (gin's bind error
// is ignored by the handlers), so the entitlement step was skipped
// and the create reported success with no inbound attached.
func TestInboundIdsValueJSON(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{`"19"`, "19"},
		{`"[19]"`, "[19]"},
		{`"[19,20]"`, "[19,20]"},
		{`[19]`, "[19]"},
		{`[19,20]`, "[19,20]"},
		{`["19","20"]`, "[19,20]"},
		{`[]`, "[]"},
		{`""`, ""},
	}
	for _, tc := range cases {
		var v inboundIdsValue
		var raw json.RawMessage = []byte(tc.raw)
		if err := json.Unmarshal(raw, &v); err != nil {
			t.Fatalf("unmarshal %s: %v", tc.raw, err)
		}
		if string(v) != tc.want {
			t.Fatalf("unmarshal %s = %q, want %q", tc.raw, string(v), tc.want)
		}
	}
	// A full form bind through gin (the path addClient takes) must
	// carry a JSON-array inboundIds into the form.
	var form openVPNAddForm
	c, _ := postCtx(t, "", map[string]any{"name": "bindprobe", "password": "pw123456", "inboundIds": []int{19, 20}})
	if err := c.ShouldBind(&form); err != nil {
		t.Fatalf("ShouldBind with array inboundIds: %v", err)
	}
	if string(form.InboundIds) != "[19,20]" {
		t.Fatalf("bound inboundIds = %q, want %q", string(form.InboundIds), "[19,20]")
	}
	if form.Name != "bindprobe" {
		t.Fatalf("bound name = %q, want bindprobe", form.Name)
	}
}

func postOpenVPNAdd(t *testing.T, body map[string]any) entity.Msg {
	t.Helper()
	c, w := postCtx(t, "", body)
	(&OpenVPNController{}).addClient(c)
	var msg entity.Msg
	if err := json.Unmarshal(w.Body.Bytes(), &msg); err != nil {
		t.Fatalf("decode response %q: %v", w.Body.String(), err)
	}
	return msg
}

// TestAddClientEnvelopeTruthful pins F7: the add-client envelope must
// never claim success when the create failed, and must not report the
// create as failed when the row IS there and only the entitlement
// step failed. Reproduced on staged dev 389df3a7: a stack-gate
// failure came back as success:false with "Client 'x' created
// successfully (...)", and an invalid static IP came back the same way
// with the row present in the DB.
func TestAddClientEnvelopeTruthful(t *testing.T) {
	dbDir := t.TempDir()
	t.Setenv("XUI_DB_FOLDER", dbDir)
	dbtest.InitDB(t, filepath.Join(dbDir, "x-ui.db"))
	db := database.GetDB()

	// Failure before any row is created: the message must say the
	// create failed, not that it succeeded. A duplicate name fails
	// deterministically without needing a PKI.
	if err := db.Create(&model.OpenVPNUser{Name: "dup1", Enable: true}).Error; err != nil {
		t.Fatalf("seed duplicate row: %v", err)
	}
	msg := postOpenVPNAdd(t, map[string]any{"name": "dup1", "password": "pw123456"})
	if msg.Success {
		t.Fatalf("duplicate add: success=true, want false: %+v", msg)
	}
	if !strings.HasPrefix(msg.Msg, "failed to create client 'dup1'") {
		t.Fatalf("duplicate add: msg = %q, want prefix %q", msg.Msg, "failed to create client 'dup1'")
	}
	if strings.Contains(msg.Msg, "created successfully") {
		t.Fatalf("duplicate add: msg must not claim success: %q", msg.Msg)
	}

	if !probePKIPresent(t) {
		t.Skip("no OpenVPN PKI on this host; success/entitlement branches need one")
	}

	// Plain success: success:true, "created successfully", row present.
	// Names carry a random suffix so a rerun never collides with a
	// previous run's leftover certificate.
	suffix := service.RandomOpenVPNSubId()[:6]
	okName := "envok1-" + suffix
	badName := "envbad1-" + suffix
	svc := service.NewOpenVPNService()
	t.Cleanup(func() {
		for _, name := range []string{okName, badName} {
			_ = svc.DeleteClient(name)
		}
	})
	msg = postOpenVPNAdd(t, map[string]any{"name": okName, "password": "pw123456"})
	if !msg.Success || msg.Msg != "Client '"+okName+"' created successfully" {
		t.Fatalf("plain add: %+v, want success + created successfully", msg)
	}
	var row model.OpenVPNUser
	if err := db.Where("name = ?", okName).First(&row).Error; err != nil {
		t.Fatalf("plain add: row missing: %v", err)
	}

	// Row created, entitlement failed: success:false, but the message
	// must say the client WAS created and only the entitlement failed.
	msg = postOpenVPNAdd(t, map[string]any{
		"name": badName, "password": "pw123456",
		"inboundIds": "[19]", "staticIp": "192.0.2.99",
	})
	if msg.Success {
		t.Fatalf("entitlement-failed add: success=true, want false: %+v", msg)
	}
	if !strings.HasPrefix(msg.Msg, "Client '"+badName+"' created, but applying the inbound entitlement failed") {
		t.Fatalf("entitlement-failed add: msg = %q", msg.Msg)
	}
	var badRow model.OpenVPNUser
	if err := db.Where("name = ?", badName).First(&badRow).Error; err != nil {
		t.Fatalf("entitlement-failed add: row must exist: %v", err)
	}
}
