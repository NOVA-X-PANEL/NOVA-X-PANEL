package service

import (
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	_ "github.com/mattn/go-sqlite3"
)

// TestOpenVPNVerifyHookEmptyPassword runs the REAL verify hook script
// (the openvpnVerifyPyScript constant the panel deploys) against a
// temp SQLite DB and pins Fix 3.1: an empty stored password must never
// authenticate on a userpass daemon (whose config renders
// verify-client-cert none), while cert-verifying daemons keep
// tolerating it — the certificate is the credential there.
func TestOpenVPNVerifyHookEmptyPassword(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not available")
	}
	dir := t.TempDir()

	scriptPath := filepath.Join(dir, "openvpn-verify.py")
	if err := os.WriteFile(scriptPath, []byte(openvpnVerifyPyScript), 0o755); err != nil {
		t.Fatal(err)
	}

	dbPath := filepath.Join(dir, "x-ui.db")
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE open_vpn_users (
		name TEXT, password TEXT, enable INTEGER,
		expiry_time INTEGER, total_gb INTEGER, up INTEGER, down INTEGER,
		cert_only INTEGER DEFAULT 0)`); err != nil {
		t.Fatal(err)
	}
	users := []struct {
		name, password string
		enable         int
	}{
		{"emptypw", "", 1},
		{"withpw", "s3cret", 1},
		{"disabled", "s3cret", 0},
	}
	for _, u := range users {
		if _, err := db.Exec(
			`INSERT INTO open_vpn_users (name, password, enable, expiry_time, total_gb, up, down)
			 VALUES (?, ?, ?, 0, 0, 0, 0)`, u.name, u.password, u.enable); err != nil {
			t.Fatal(err)
		}
	}

	userpassConf := filepath.Join(dir, "userpass.conf")
	if err := os.WriteFile(userpassConf, []byte(
		"port 1194\nscript-security 2\nauth-user-pass-verify /usr/local/x-ui/bin/openvpn-verify.py via-file\nverify-client-cert none\nusername-as-common-name\n",
	), 0o644); err != nil {
		t.Fatal(err)
	}
	certpassConf := filepath.Join(dir, "certpass.conf")
	if err := os.WriteFile(certpassConf, []byte(
		"port 1195\nscript-security 2\nauth-user-pass-verify /usr/local/x-ui/bin/openvpn-verify.py via-file\ncrl-verify /etc/openvpn/server/crl.pem\n",
	), 0o644); err != nil {
		t.Fatal(err)
	}

	run := func(conf, username, password string) int {
		credPath := filepath.Join(dir, "creds.txt")
		if err := os.WriteFile(credPath, []byte(username+"\n"+password+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(python, scriptPath, credPath)
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"),
			"XUI_DB_PATH=" + dbPath,
			"config=" + conf,
		}
		err := cmd.Run()
		if err == nil {
			return 0
		}
		if exitErr, ok := err.(*exec.ExitError); ok {
			return exitErr.ExitCode()
		}
		t.Fatalf("hook run failed: %v", err)
		return -1
	}

	cases := []struct {
		name     string
		conf     string
		username string
		password string
		want     int
	}{
		{"userpass empty stored password rejects any password", userpassConf, "emptypw", "anything", 1},
		{"userpass correct password accepts", userpassConf, "withpw", "s3cret", 0},
		{"userpass wrong password rejects", userpassConf, "withpw", "wrong", 1},
		{"certpass empty stored password still accepts (cert is the factor)", certpassConf, "emptypw", "anything", 0},
		{"disabled user rejects even with correct password", userpassConf, "disabled", "s3cret", 1},
		{"unreadable config fails closed for empty password", filepath.Join(dir, "missing.conf"), "emptypw", "anything", 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := run(tc.conf, tc.username, tc.password); got != tc.want {
				t.Fatalf("hook exit = %d, want %d", got, tc.want)
			}
		})
	}
}
