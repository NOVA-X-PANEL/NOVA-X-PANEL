package service

import (
	"fmt"
	"path/filepath"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/strongswan/govici/vici"
	"gorm.io/gorm"
)

func testVICIMsg(t *testing.T, fields ...any) *vici.Message {
	t.Helper()
	m := vici.NewMessage()
	for i := 0; i < len(fields); i += 2 {
		if err := m.Set(fields[i].(string), fields[i+1]); err != nil {
			t.Fatal(err)
		}
	}
	return m
}
func testVICIFinalEvent(t *testing.T, event, parent, id, spiIn, spiOut, rx, tx string) vici.Event {
	t.Helper()
	child := testVICIMsg(t, "uniqueid", id, "spi-in", spiIn, "spi-out", spiOut, "bytes-in", rx, "bytes-out", tx)
	if event == "child-rekey" {
		child = testVICIMsg(t, "old", child, "new", testVICIMsg(t, "uniqueid", "999"))
	}
	return vici.Event{Name: event, Message: testVICIMsg(t, "IKEv2-EAP", testVICIMsg(t, "version", "2", "uniqueid", parent, "remote-id", "placeholder", "remote-eap-id", "qa", "child-sas", testVICIMsg(t, "child", child)))}
}

func TestIKEv2FinalMatchesPolledChildAndDeduplicates(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()
	u := model.L2TPUser{Name: "qa"}
	if err := db.Create(&u).Error; err != nil {
		t.Fatal(err)
	}
	poll := func(rx, tx int64) IPSecLiveSession {
		text := fmt.Sprintf("IKEv2-EAP[8]: ESTABLISHED 5s ago, 192.0.2.1[gw]...192.0.2.2[qa]\nIKEv2-EAP{3}: INSTALLED, TUNNEL, ESP SPIs: 01020304_i 05060708_o\nIKEv2-EAP{3}: %d bytes_i, %d bytes_o\n", rx, tx)
		return ParseIPSecStatusAll(text)[0]
	}
	if err := foldIKEv2Traffic(db, "ikev2:IKEv2-EAP", poll(100, 200), 10, 10_000); err != nil {
		t.Fatal(err)
	}
	events := []vici.Event{
		testVICIFinalEvent(t, "child-rekey", "8", "3", "01020304", "05060708", "130", "245"),
		testVICIFinalEvent(t, "child-updown", "8", "3", "1020304", "5060708", "135", "250"),
		// New child and parent, fully between polls.
		testVICIFinalEvent(t, "child-updown", "11", "4", "11020304", "15060708", "80", "90"),
	}
	for i := range events {
		rec := ikev2FinalSamples(events[i])
		if len(rec) != 1 || rec[0].Name != "qa" {
			t.Fatalf("event %d = %+v", i, rec)
		}
		for range 2 {
			if err := db.Transaction(func(tx *gorm.DB) error {
				return foldIKEv2Final(tx, rec[0], true, 11_000)
			}); err != nil {
				t.Fatal(err)
			}
		}
	}
	// A stale poll after the event cannot roll the baseline backwards.
	if err := foldIKEv2Traffic(db, "ikev2:IKEv2-EAP", poll(110, 210), 10, 12_000); err != nil {
		t.Fatal(err)
	}
	if err := db.First(&u, u.Id).Error; err != nil {
		t.Fatal(err)
	}
	if u.Up != 215 || u.Down != 340 {
		t.Fatalf("got up=%d down=%d; want 215/340", u.Up, u.Down)
	}
}

func TestIKEv2FinalKeepsLegacySessionFromDoubleCounting(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()
	u := model.L2TPUser{Name: "qa", Up: 100, Down: 200}
	if err := db.Create(&u).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.L2TPSession{Name: "qa", Interface: "ikev2:IKEv2-EAP", RemoteIp: "8", LastRx: 100, LastTx: 200, Ended: true}).Error; err != nil {
		t.Fatal(err)
	}
	recs := ikev2FinalSamples(testVICIFinalEvent(t, "child-updown", "8", "3", "01020304", "05060708", "130", "240"))
	if len(recs) != 1 {
		t.Fatalf("got %+v", recs)
	}
	if err := db.Transaction(func(tx *gorm.DB) error { return foldIKEv2Final(tx, recs[0], true, 11_000) }); err != nil {
		t.Fatal(err)
	}
	if err := db.First(&u, u.Id).Error; err != nil {
		t.Fatal(err)
	}
	if u.Up != 100 || u.Down != 200 {
		t.Fatalf("legacy counters were counted again: %d/%d", u.Up, u.Down)
	}
}

func TestIKEv2FinalRejectsUpAndIncompleteEvents(t *testing.T) {
	up := testVICIFinalEvent(t, "child-updown", "8", "3", "01020304", "05060708", "100", "200")
	if err := up.Message.Set("up", "yes"); err != nil {
		t.Fatal(err)
	}
	for _, ev := range []vici.Event{up, testVICIFinalEvent(t, "child-updown", "8", "3", "01020304", "05060708", "100", "")} {
		if got := ikev2FinalSamples(ev); len(got) != 0 {
			t.Fatalf("unexpected final sample: %+v", got)
		}
	}
}

func TestIKEv2FinalSpoolSettlesBetweenPollsWithoutReplay(t *testing.T) {
	root := t.TempDir()
	setL2TPHookTestPaths(t, root)
	dbtest.InitDB(t, filepath.Join(root, "x-ui.db"))
	db := database.GetDB()
	u := model.L2TPUser{Name: "qa"}
	if err := db.Create(&u).Error; err != nil {
		t.Fatal(err)
	}
	recs := ikev2FinalSamples(testVICIFinalEvent(t, "child-updown", "8", "3", "01020304", "05060708", "130", "240"))
	if len(recs) != 1 {
		t.Fatalf("got %+v", recs)
	}
	for range 2 {
		if err := spoolIKEv2Final(recs[0]); err != nil {
			t.Fatal(err)
		}
	}
	drainIKEv2Finals(db)
	drainIKEv2Finals(db)
	if err := db.First(&u, u.Id).Error; err != nil {
		t.Fatal(err)
	}
	if u.Up != 130 || u.Down != 240 {
		t.Fatalf("final events were lost or replayed: %d/%d", u.Up, u.Down)
	}
	files, err := filepath.Glob(filepath.Join(ikev2FinalDir(), "*.json"))
	if err != nil || len(files) != 0 {
		t.Fatalf("processed finals left on disk: %v err=%v", files, err)
	}
}
