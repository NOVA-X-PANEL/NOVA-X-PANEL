package service

import (
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	_ "github.com/mattn/go-sqlite3"
)

// TestFixed13VerifyHookMatrix runs the REAL verify hook script
// (openvpnVerifyPyScript) against the fixed13 contract matrix:
// certificate-only rows authenticate by their (daemon-verified)
// certificate alone and fail closed without one; username+password
// rows keep exactly the pre-fixed13 logic, including the rule that an
// empty stored password never authenticates on a password-based
// daemon — now including the new userpass rendering
// (verify-client-cert optional + auth-user-pass-optional).
func TestFixed13VerifyHookMatrix(t *testing.T) {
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
	const gib = int64(1024 * 1024 * 1024)
	users := []struct {
		name, password string
		enable         int
		expiry, total  int64
		up             int64
		certOnly       int
	}{
		{"certonly", "", 1, 0, 0, 0, 1},
		{"certdisabled", "", 0, 0, 0, 0, 1},
		{"certexpired", "", 1, 1000, 0, 0, 1}, // expiry in 1970: always past
		{"certquota", "", 1, 0, 1, 2 * gib, 1},
		{"withpw", "s3cret", 1, 0, 0, 0, 0},
		{"emptypw", "", 1, 0, 0, 0, 0},
	}
	for _, u := range users {
		if _, err := db.Exec(
			`INSERT INTO open_vpn_users (name, password, enable, expiry_time, total_gb, up, down, cert_only)
			 VALUES (?, ?, ?, ?, ?, ?, 0, ?)`, u.name, u.password, u.enable, u.expiry, u.total, u.up, u.certOnly); err != nil {
			t.Fatal(err)
		}
	}

	writeConf := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	// The NEW userpass rendering.
	newUserpass := writeConf("userpass-new.conf",
		"port 1194\nscript-security 2\nauth-user-pass-verify /usr/local/x-ui/bin/openvpn-verify.py via-file\nverify-client-cert optional\nauth-user-pass-optional\nusername-as-common-name\ncrl-verify /etc/openvpn/server/crl.pem\n")
	// The LEGACY userpass rendering (transition window).
	legacyNone := writeConf("userpass-legacy.conf",
		"port 1194\nscript-security 2\nauth-user-pass-verify /usr/local/x-ui/bin/openvpn-verify.py via-file\nverify-client-cert none\nusername-as-common-name\n")
	certpass := writeConf("certpass.conf",
		"port 1195\nscript-security 2\nauth-user-pass-verify /usr/local/x-ui/bin/openvpn-verify.py via-file\ncrl-verify /etc/openvpn/server/crl.pem\n")
	missing := filepath.Join(dir, "missing.conf")

	run := func(conf, username, password, commonName string) int {
		credPath := filepath.Join(dir, "creds.txt")
		if err := os.WriteFile(credPath, []byte(username+"\n"+password+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(python, scriptPath, credPath)
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"),
			"XUI_DB_PATH=" + dbPath,
			"config=" + conf,
			"common_name=" + commonName,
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
		name string
		conf string
		user string
		pass string
		cn   string
		want int
	}{
		{"cert-only valid connect (name presented, cert CN matches)", newUserpass, "certonly", "", "certonly", 0},
		{"cert-only valid connect (no username presented, CN supplies it)", newUserpass, "", "", "certonly", 0},
		{"cert-only presented password is ignored", newUserpass, "certonly", "whatever", "certonly", 0},
		{"cert-only on certpass daemon accepts", certpass, "certonly", "", "certonly", 0},
		{"cert-only disabled rejects", newUserpass, "certdisabled", "", "certdisabled", 1},
		{"cert-only expired rejects", newUserpass, "certexpired", "", "certexpired", 1},
		{"cert-only over-quota rejects", newUserpass, "certquota", "", "certquota", 1},
		{"cert-only with NO cert (CN UNDEF) rejects", newUserpass, "certonly", "", "UNDEF", 1},
		{"cert-only with no CN at all rejects", newUserpass, "certonly", "", "", 1},
		{"cert-only username != CN rejects", newUserpass, "certonly", "", "withpw", 1},
		{"cert-only under legacy verify-client-cert none config rejects", legacyNone, "certonly", "", "certonly", 1},
		{"cert-only under unreadable config rejects", missing, "certonly", "", "certonly", 1},
		{"userpass right password accepts (new config)", newUserpass, "withpw", "s3cret", "", 0},
		{"userpass right password accepts (legacy config)", legacyNone, "withpw", "s3cret", "", 0},
		{"userpass wrong password rejects", newUserpass, "withpw", "wrong", "", 1},
		{"userpass no credentials presented rejects", newUserpass, "", "", "", 1},
		{"userpass empty stored password rejects on new userpass config", newUserpass, "emptypw", "anything", "", 1},
		{"userpass empty stored password rejects on legacy userpass config", legacyNone, "emptypw", "anything", "", 1},
		{"userpass empty stored password still tolerated on certpass (cert is the factor)", certpass, "emptypw", "anything", "emptypw", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := run(tc.conf, tc.user, tc.pass, tc.cn); got != tc.want {
				t.Fatalf("hook exit = %d, want %d", got, tc.want)
			}
		})
	}
}
