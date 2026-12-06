package service

import (
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	_ "github.com/mattn/go-sqlite3"
)

// TestOpenVPNConnectHookCertOnlyMatrix runs the REAL client-connect /
// client-disconnect hook (openvpnAuthPyScript) against the environment
// shapes the daemon actually produces for a userpass inbound.
//
// The regression being pinned: with "username-as-common-name" in the
// daemon config, a certificate-only client (who presents no username)
// arrived at this hook with common_name EMPTY and was rejected with
// "User '' not in DB", even though the verify hook had accepted its
// certificate. The renderer no longer emits that directive, so the
// daemon now passes the certificate CN as common_name — the shape the
// "cert-only via CN" case below exercises end to end (accept + session
// row + disconnect accounting). The empty-identity shape is kept in
// the matrix to document that the hook still fails closed on it: the
// fix lives in the config, not in trusting an empty identity.
func TestOpenVPNConnectHookCertOnlyMatrix(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not available")
	}
	dir := t.TempDir()
	scriptPath := filepath.Join(dir, "openvpn-auth.py")
	if err := os.WriteFile(scriptPath, []byte(openvpnAuthPyScript), 0o755); err != nil {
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
		expiry_time INTEGER, total_gb INTEGER, limit_ip INTEGER,
		up INTEGER, down INTEGER, updated_at INTEGER,
		cert_only INTEGER DEFAULT 0)`); err != nil {
		t.Fatal(err)
	}
	users := []struct {
		name, password string
		enable         int
		certOnly       int
	}{
		{"certonly", "", 1, 1},
		{"certdisabled", "", 0, 1},
		{"withpw", "s3cret", 1, 0},
	}
	for _, u := range users {
		if _, err := db.Exec(
			`INSERT INTO open_vpn_users (name, password, enable, expiry_time, total_gb, limit_ip, up, down, updated_at, cert_only)
			 VALUES (?, ?, ?, 0, 0, 0, 0, 0, 0, ?)`, u.name, u.password, u.enable, u.certOnly); err != nil {
			t.Fatal(err)
		}
	}

	run := func(env map[string]string) int {
		cmd := exec.Command(python, scriptPath)
		cmdEnv := []string{
			"PATH=" + os.Getenv("PATH"),
			"XUI_DB_PATH=" + dbPath,
			"untrusted_ip=127.0.0.1",
			"untrusted_port=54321",
			"ifconfig_pool_remote_ip=10.8.0.2",
		}
		for k, v := range env {
			cmdEnv = append(cmdEnv, k+"="+v)
		}
		cmd.Env = cmdEnv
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
	connect := map[string]string{"script_type": "client-connect"}

	sessionCount := func(name string) int {
		var n int
		row := db.QueryRow(`SELECT COUNT(*) FROM open_vpn_sessions WHERE LOWER(name) = LOWER(?)`, name)
		if err := row.Scan(&n); err != nil {
			t.Fatalf("count sessions: %v", err)
		}
		return n
	}

	// Certificate-only, post-fix daemon shape: common_name is the
	// certificate CN, no username presented. Must be ACCEPTED and a
	// session row recorded.
	if code := run(mergeEnv(connect, map[string]string{"common_name": "certonly", "username": ""})); code != 0 {
		t.Fatalf("cert-only connect via cert CN: exit %d, want 0", code)
	}
	if n := sessionCount("certonly"); n != 1 {
		t.Fatalf("cert-only connect recorded %d session rows, want 1", n)
	}

	// Certificate-only, pre-fix daemon shape: common_name emptied by
	// username-as-common-name. The hook fails closed (this is the
	// exact rejection the config fix eliminates at the source).
	if code := run(mergeEnv(connect, map[string]string{"common_name": "", "username": ""})); code != 1 {
		t.Fatalf("empty-identity connect: exit %d, want 1", code)
	}

	// Certificate-only but the account is disabled.
	if code := run(mergeEnv(connect, map[string]string{"common_name": "certdisabled", "username": ""})); code != 1 {
		t.Fatalf("disabled cert-only connect: exit %d, want 1", code)
	}

	// Certificate CN with no DB row (deleted user / foreign cert).
	if code := run(mergeEnv(connect, map[string]string{"common_name": "ghost", "username": ""})); code != 1 {
		t.Fatalf("unknown-user connect: exit %d, want 1", code)
	}

	// Username+password user, post-fix shape: common_name is the cert
	// CN (== user name) and the username was presented. Accepted.
	if code := run(mergeEnv(connect, map[string]string{"common_name": "withpw", "username": "withpw"})); code != 0 {
		t.Fatalf("userpass connect: exit %d, want 0", code)
	}

	// Username+password user whose stored password exists but who
	// presented NO credentials at the connect stage (auth bypass
	// attempt): the hook's guard must still reject.
	if code := run(mergeEnv(connect, map[string]string{"common_name": "withpw", "username": ""})); code != 1 {
		t.Fatalf("userpass connect without credentials: exit %d, want 1", code)
	}

	// Disconnect accounting for the certificate-only session: byte
	// counters land on the user row and the session row is removed.
	if code := run(map[string]string{
		"script_type":    "client-disconnect",
		"common_name":    "certonly",
		"username":       "",
		"bytes_received": "111",
		"bytes_sent":     "222",
	}); code != 0 {
		t.Fatalf("cert-only disconnect: exit %d, want 0", code)
	}
	var up, down int64
	if err := db.QueryRow(`SELECT up, down FROM open_vpn_users WHERE name = 'certonly'`).Scan(&up, &down); err != nil {
		t.Fatal(err)
	}
	if up != 111 || down != 222 {
		t.Fatalf("cert-only disconnect accounting: up=%d down=%d, want 111/222", up, down)
	}
	if n := sessionCount("certonly"); n != 0 {
		t.Fatalf("cert-only disconnect left %d session rows, want 0", n)
	}
}

func mergeEnv(base, extra map[string]string) map[string]string {
	out := make(map[string]string, len(base)+len(extra))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range extra {
		out[k] = v
	}
	return out
}
