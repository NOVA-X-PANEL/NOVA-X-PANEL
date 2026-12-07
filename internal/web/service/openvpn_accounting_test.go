package service

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

func TestOpenVPNClientBlockingCCD(t *testing.T) {
	tempCcd := t.TempDir()
	ccdDirOverride = tempCcd
	t.Cleanup(func() { ccdDirOverride = "" })

	clientName := "testuser"

	// 1. Block client
	if err := setClientBlocked(clientName, true); err != nil {
		t.Fatalf("setClientBlocked(true) failed: %v", err)
	}

	ccdFile := filepath.Join(tempCcd, clientName)
	content, err := os.ReadFile(ccdFile)
	if err != nil {
		t.Fatalf("expected ccd file %s to exist: %v", ccdFile, err)
	}
	if string(content) != "disable\n" {
		t.Fatalf("expected 'disable\\n', got %q", string(content))
	}

	// 2. Unblock client
	if err := setClientBlocked(clientName, false); err != nil {
		t.Fatalf("setClientBlocked(false) failed: %v", err)
	}
	if _, err := os.Stat(ccdFile); !os.IsNotExist(err) {
		t.Fatalf("expected ccd file %s to be removed, but it exists", ccdFile)
	}
}

func TestOpenVPNTrafficDeltaSync(t *testing.T) {
	tmpCcd := t.TempDir()
	ccdDirOverride = tmpCcd
	defer func() { ccdDirOverride = "" }()

	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()

	user := &model.OpenVPNUser{
		Name:    "ramin",
		Enable:  true,
		TotalGB: 1,
		Up:      0,
		Down:    0,
	}
	if err := db.Create(user).Error; err != nil {
		t.Fatalf("create user: %v", err)
	}

	svc := &OpenVPNService{}

	// First poll: client used 2 MB up, 8 MB down
	sessions1 := []OpenVPNLiveSession{
		{
			CommonName:     "ramin",
			RealAddress:    "1.2.3.4:5000",
			VirtualAddress: "10.8.0.2",
			BytesReceived:  2 * 1024 * 1024,
			BytesSent:      8 * 1024 * 1024,
			ConnectedSince: "2026-11-02 10:00:00",
		},
	}
	if err := svc.ApplyLiveSessionDeltas(sessions1); err != nil {
		t.Fatalf("applyLiveSessionDeltas 1: %v", err)
	}

	var u1 model.OpenVPNUser
	_ = db.Where("name = ?", "ramin").First(&u1)
	if u1.Up != 2*1024*1024 || u1.Down != 8*1024*1024 {
		t.Fatalf("expected up=2MB, down=8MB; got up=%d, down=%d", u1.Up, u1.Down)
	}

	// Second poll: client transferred more bytes (cumulative 2.5 MB up, 10.5 MB down)
	sessions2 := []OpenVPNLiveSession{
		{
			CommonName:     "ramin",
			RealAddress:    "1.2.3.4:5000",
			VirtualAddress: "10.8.0.2",
			BytesReceived:  2500000,
			BytesSent:      10500000,
			ConnectedSince: "2026-11-02 10:00:00",
		},
	}
	if err := svc.ApplyLiveSessionDeltas(sessions2); err != nil {
		t.Fatalf("applyLiveSessionDeltas 2: %v", err)
	}

	var u2 model.OpenVPNUser
	_ = db.Where("name = ?", "ramin").First(&u2)
	if u2.Up != 2500000 || u2.Down != 10500000 {
		t.Fatalf("expected up=2500000, down=10500000; got up=%d, down=%d", u2.Up, u2.Down)
	}

	// Third poll: client disconnected / killed (sessions list empty)
	if err := svc.ApplyLiveSessionDeltas(nil); err != nil {
		t.Fatalf("applyLiveSessionDeltas 3 (empty): %v", err)
	}

	var u3 model.OpenVPNUser
	_ = db.Where("name = ?", "ramin").First(&u3)
	// TRAFFIC MUST NOT ZERO OUT!
	if u3.Up != 2500000 || u3.Down != 10500000 {
		t.Fatalf("CRITICAL BUG: traffic zeroed out on disconnect! got up=%d, down=%d", u3.Up, u3.Down)
	}

	// Session row should be cleaned up
	var sessCount int64
	_ = db.Model(&model.OpenVPNSession{}).Where("name = ?", "ramin").Count(&sessCount)
	if sessCount != 0 {
		t.Fatalf("expected 0 active sessions after disconnect, got %d", sessCount)
	}

	// Admin disables client (مسدود)
	if err := svc.UpdateClient("ramin", "", u3.TotalGB, u3.ExpiryTime, u3.LimitIP, false); err != nil {
		t.Fatalf("UpdateClient disable failed: %v", err)
	}
	// fixed10: UpdateClient queues the daemon convergence instead of
	// blocking inline; drain the client-sync queue to observe the
	// converged CCD state this test asserts on.
	DrainVpnSyncQueue()

	// Verify CCD block exists
	ccdPath := filepath.Join(tmpCcd, "ramin")
	data, err := os.ReadFile(ccdPath)
	if err != nil || string(data) != "disable\n" {
		t.Fatalf("expected CCD disable file, got %q (err: %v)", string(data), err)
	}

	// Verify traffic is STILL preserved after disabling
	var uDisabled model.OpenVPNUser
	_ = db.Where("name = ?", "ramin").First(&uDisabled)
	if uDisabled.Up != 2500000 || uDisabled.Down != 10500000 {
		t.Fatalf("CRITICAL BUG: traffic lost after disable! got up=%d, down=%d", uDisabled.Up, uDisabled.Down)
	}

	// Admin re-enables client (فعال)
	if err := svc.UpdateClient("ramin", "", uDisabled.TotalGB, uDisabled.ExpiryTime, uDisabled.LimitIP, true); err != nil {
		t.Fatalf("UpdateClient re-enable failed: %v", err)
	}
	DrainVpnSyncQueue()

	// Verify CCD block is removed
	if _, err := os.Stat(ccdPath); !os.IsNotExist(err) {
		t.Fatalf("expected CCD file removed after re-enable, but it still exists")
	}

	// Verify traffic is STILL preserved after re-enabling
	var uReEnabled model.OpenVPNUser
	_ = db.Where("name = ?", "ramin").First(&uReEnabled)
	if uReEnabled.Up != 2500000 || uReEnabled.Down != 10500000 {
		t.Fatalf("CRITICAL BUG: traffic lost after re-enable! got up=%d, down=%d", uReEnabled.Up, uReEnabled.Down)
	}
}

func TestOpenVPNEnforceDeviceLimits(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()

	user := &model.OpenVPNUser{
		Name:    "soroosh",
		Enable:  true,
		LimitIP: 1, // Max 1 device!
	}
	if err := db.Create(user).Error; err != nil {
		t.Fatalf("create user: %v", err)
	}

	// Spin up mock OpenVPN management listener
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	mgmtAddressOverride = ln.Addr().String()
	defer func() { mgmtAddressOverride = "" }()

	var killedCommands []string
	var serverDone = make(chan struct{})

	go func() {
		defer close(serverDone)
		// Connection 1: QueryManagementSessions (status 2)
		conn1, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn1.Close()

		_, _ = conn1.Write([]byte(">INFO:OpenVPN Management Interface\r\n"))
		buf := make([]byte, 1024)
		n, _ := conn1.Read(buf)
		req := string(buf[:n])
		if strings.Contains(req, "status 2") {
			statusResp := "TITLE,OpenVPN Mock\r\n" +
				"TIME,2026-11-03 10:00:00,1793698800\r\n" +
				"HEADER,CLIENT_LIST,Common Name,Real Address,Virtual Address,Virtual IPv6 Address,Bytes Received,Bytes Sent,Connected Since,Connected Since (time_t),Username,Client ID,Peer ID,Data Channel Cipher\r\n" +
				"CLIENT_LIST,soroosh,1.1.1.1:1001,10.8.0.2,,1000,2000,2026-11-03 09:50:00,1793698200,soroosh,1,0,AES-256-GCM\r\n" +
				"CLIENT_LIST,soroosh,2.2.2.2:2002,10.8.0.3,,500,800,2026-11-03 09:55:00,1793698500,soroosh,2,1,AES-256-GCM\r\n" +
				"HEADER,ROUTING_TABLE,Virtual Address,Common Name,Real Address,Last Ref,Last Ref (time_t)\r\n" +
				"GLOBAL_STATS,Max bcast/mcast queue length,0\r\n" +
				"END\r\n"
			_, _ = conn1.Write([]byte(statusResp))
		}

		// Connection 2: kill excess session
		conn2, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn2.Close()

		_, _ = conn2.Write([]byte(">INFO:OpenVPN Management Interface\r\n"))
		n2, _ := conn2.Read(buf)
		cmd := string(buf[:n2])
		killedCommands = append(killedCommands, strings.TrimSpace(cmd))
	}()

	svc := &OpenVPNService{}
	svc.EnforceDeviceLimits()

	select {
	case <-serverDone:
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for mock management server")
	}

	if len(killedCommands) == 0 {
		t.Fatalf("expected kill command to be issued for 2nd device exceeding LimitIP=1, but none was issued")
	}
	if !strings.Contains(killedCommands[0], "kill 2.2.2.2:2002") {
		t.Fatalf("expected kill command for 2.2.2.2:2002, got: %q", killedCommands[0])
	}
}

// TestOpenVPNMgmtPreAuthRowsNotCredited pins 5(a) on the poll side:
// management `status 2` lists a client still in the TLS handshake
// (Common Name UNDEF, username column set, NO virtual address yet)
// with handshake bytes. Promoting that username to a client name
// credited ~3 KB per failed AUTH_FAILED dial to the victim's totals.
// The username may only be promoted once the session holds a tunnel
// address (a cert-less userpass session: UNDEF CN, username set,
// address assigned) — that row IS credited.
func TestOpenVPNMgmtPreAuthRowsNotCredited(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()

	if err := db.Create(&model.OpenVPNUser{Name: "victim", Enable: true}).Error; err != nil {
		t.Fatalf("create user: %v", err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()
	mgmtAddressOverride = ln.Addr().String()
	defer func() { mgmtAddressOverride = "" }()

	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = conn.Write([]byte(">INFO:OpenVPN Management Interface\r\n"))
		buf := make([]byte, 1024)
		n, _ := conn.Read(buf)
		if strings.Contains(string(buf[:n]), "status 2") {
			statusResp := "TITLE,OpenVPN Mock\r\n" +
				"HEADER,CLIENT_LIST,Common Name,Real Address,Virtual Address,Virtual IPv6 Address,Bytes Received,Bytes Sent,Connected Since,Connected Since (time_t),Username,Client ID,Peer ID,Data Channel Cipher\r\n" +
				// Pre-auth handshake: UNDEF CN, username set, NO virtual address.
				"CLIENT_LIST,UNDEF,3.3.3.3:3003,,,3007,2954,2026-11-03 09:50:00,1793698200,victim,3,0,AES-256-GCM\r\n" +
				// Cert-less authenticated session: UNDEF CN, username set, address assigned.
				"CLIENT_LIST,UNDEF,4.4.4.4:4004,10.8.0.4,,100,200,2026-11-03 09:50:00,1793698200,victim,4,0,AES-256-GCM\r\n" +
				"END\r\n"
			_, _ = conn.Write([]byte(statusResp))
		}
	}()

	svc := &OpenVPNService{}
	sessions, err := svc.QueryManagementSessionsFor(getMgmtAddress())
	if err != nil {
		t.Fatalf("QueryManagementSessionsFor: %v", err)
	}
	select {
	case <-serverDone:
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for mock management server")
	}
	if len(sessions) != 2 {
		t.Fatalf("sessions = %+v, want 2 rows", sessions)
	}
	byAddr := map[string]OpenVPNLiveSession{}
	for _, s := range sessions {
		byAddr[s.RealAddress] = s
	}
	if pre := byAddr["3.3.3.3:3003"]; pre.CommonName != "UNDEF" {
		t.Fatalf("pre-auth row: CommonName = %q, want UNDEF (username must not be promoted without a tunnel address)", pre.CommonName)
	}
	if authed := byAddr["4.4.4.4:4004"]; authed.CommonName != "victim" {
		t.Fatalf("cert-less authed row: CommonName = %q, want victim", authed.CommonName)
	}

	if err := svc.ApplyLiveSessionDeltas(sessions); err != nil {
		t.Fatalf("ApplyLiveSessionDeltas: %v", err)
	}
	var u model.OpenVPNUser
	_ = db.Where("name = ?", "victim").First(&u)
	if u.Up != 100 || u.Down != 200 {
		t.Fatalf("victim totals: up=%d down=%d, want 100/200 (handshake bytes must not be credited)", u.Up, u.Down)
	}
}

// TestOpenVPNMgmtCertPreAuthRowsNotCredited pins 5(a) for the cert-bearing
// case: a client authenticating with a certificate already carries its
// cert CN in the management row while the TLS handshake is still in
// progress, so the UNDEF/empty-CN check cannot tell it apart from a live
// session — but the Virtual Address column is still empty and the bytes
// are handshake bytes only. A failed AUTH_FAILED dial must not credit
// them to the victim's totals, and must not create a session row.
func TestOpenVPNMgmtCertPreAuthRowsNotCredited(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()

	if err := db.Create(&model.OpenVPNUser{Name: "victim", Enable: true}).Error; err != nil {
		t.Fatalf("create user: %v", err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()
	mgmtAddressOverride = ln.Addr().String()
	defer func() { mgmtAddressOverride = "" }()

	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = conn.Write([]byte(">INFO:OpenVPN Management Interface\r\n"))
		buf := make([]byte, 1024)
		n, _ := conn.Read(buf)
		if strings.Contains(string(buf[:n]), "status 2") {
			statusResp := "TITLE,OpenVPN Mock\r\n" +
				"HEADER,CLIENT_LIST,Common Name,Real Address,Virtual Address,Virtual IPv6 Address,Bytes Received,Bytes Sent,Connected Since,Connected Since (time_t),Username,Client ID,Peer ID,Data Channel Cipher\r\n" +
				// Cert-bearing pre-auth: CN is the cert CN, NO virtual address.
				"CLIENT_LIST,victim,3.3.3.3:3003,,,2941,3272,2026-11-03 09:50:00,1793698200,,3,0,AES-256-GCM\r\n" +
				// The same user, authenticated: address assigned.
				"CLIENT_LIST,victim,4.4.4.4:4004,10.8.0.5,,100,200,2026-11-03 09:50:00,1793698200,,4,0,AES-256-GCM\r\n" +
				"END\r\n"
			_, _ = conn.Write([]byte(statusResp))
		}
	}()

	svc := &OpenVPNService{}
	sessions, err := svc.QueryManagementSessionsFor(getMgmtAddress())
	if err != nil {
		t.Fatalf("QueryManagementSessionsFor: %v", err)
	}
	select {
	case <-serverDone:
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for mock management server")
	}
	if len(sessions) != 2 {
		t.Fatalf("sessions = %+v, want 2 rows", sessions)
	}
	byAddr := map[string]OpenVPNLiveSession{}
	for _, s := range sessions {
		byAddr[s.RealAddress] = s
	}
	if pre := byAddr["3.3.3.3:3003"]; pre.VirtualAddress != "" {
		t.Fatalf("pre-auth row: VirtualAddress = %q, want empty", pre.VirtualAddress)
	}
	if authed := byAddr["4.4.4.4:4004"]; authed.VirtualAddress != "10.8.0.5" {
		t.Fatalf("authed row: VirtualAddress = %q, want 10.8.0.5", authed.VirtualAddress)
	}

	if err := svc.ApplyLiveSessionDeltas(sessions); err != nil {
		t.Fatalf("ApplyLiveSessionDeltas: %v", err)
	}
	var u model.OpenVPNUser
	_ = db.Where("name = ?", "victim").First(&u)
	if u.Up != 100 || u.Down != 200 {
		t.Fatalf("victim totals: up=%d down=%d, want 100/200 (cert pre-auth handshake bytes must not be credited)", u.Up, u.Down)
	}
	var sessCount int64
	_ = db.Model(&model.OpenVPNSession{}).Where("name = ?", "victim").Count(&sessCount)
	if sessCount != 1 {
		t.Fatalf("session rows for victim = %d, want 1 (the pre-auth row must not create one)", sessCount)
	}
}
