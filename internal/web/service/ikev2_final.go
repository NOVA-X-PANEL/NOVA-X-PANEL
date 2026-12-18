package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/logger"
	"github.com/strongswan/govici/vici"
	"gorm.io/gorm"
)

type ikev2ChildSample struct {
	Key      string
	Rx, Tx   int64
	Complete bool
}

func ikev2ChildKey(id, spiIn, spiOut string) string {
	n, e0 := strconv.ParseUint(id, 10, 32)
	a, e1 := strconv.ParseUint(spiIn, 16, 32)
	b, e2 := strconv.ParseUint(spiOut, 16, 32)
	if e0 != nil || e1 != nil || e2 != nil || n == 0 || a == 0 || b == 0 {
		return ""
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("%d:%08x:%08x", n, a, b)))
	return hex.EncodeToString(sum[:])
}

func (s IPSecLiveSession) hasCompleteChildren() bool {
	if len(s.children) == 0 {
		return false
	}
	var rx, tx int64
	for _, c := range s.children {
		if !c.Complete || c.Key == "" {
			return false
		}
		rx += c.Rx
		tx += c.Tx
	}
	return rx == s.BytesIn && tx == s.BytesOut
}

// Both the live poll and the final hook use this transaction-local sink.
// A stale poll or a repeated down event cannot add the same bytes twice.
func foldIKEv2Child(tx *gorm.DB, name string, sample ikev2ChildSample, nowMs int64) error {
	if sample.Key == "" || !sample.Complete || sample.Rx < 0 || sample.Tx < 0 {
		return errors.New("incomplete IKEv2 counters")
	}
	var row model.IKEv2ChildCounter
	err := tx.First(&row, "key = ?", sample.Key).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		row = model.IKEv2ChildCounter{Key: sample.Key, Name: name, Rx: sample.Rx, Tx: sample.Tx, UpdatedAt: nowMs}
		if err := tx.Create(&row).Error; err != nil {
			return err
		}
		return addVPNBytes(tx, &model.L2TPUser{}, name, sample.Rx, sample.Tx)
	}
	if err != nil {
		return err
	}
	if !strings.EqualFold(row.Name, name) {
		return errors.New("IKEv2 counter owner mismatch")
	}
	rx, txBytes := max(row.Rx, sample.Rx), max(row.Tx, sample.Tx)
	if err := addVPNBytes(tx, &model.L2TPUser{}, name, rx-row.Rx, txBytes-row.Tx); err != nil {
		return err
	}
	return tx.Model(&row).Updates(map[string]any{"rx": rx, "tx": txBytes, "updated_at": nowMs}).Error
}

type ikev2FinalRecord struct {
	Conn, Parent, Name string
	Child              ikev2ChildSample
}

func viciGet(m *vici.Message, k string) string {
	v, _ := m.Get(k).(string)
	return v
}
func viciSection(m *vici.Message, k string) *vici.Message {
	v, _ := m.Get(k).(*vici.Message)
	return v
}

// The VICI stream uses different nesting for ordinary closes and rekeys.
// The "new" child in a rekey event is not a final sample.
func ikev2FinalSamples(event vici.Event) []ikev2FinalRecord {
	if event.Message == nil || (event.Name != "child-updown" && event.Name != "child-rekey") || viciGet(event.Message, "up") != "" {
		return nil
	}
	var out []ikev2FinalRecord
	for _, conn := range event.Message.Keys() {
		if !strings.HasPrefix(conn, "IKEv2-") {
			continue
		}
		ike := viciSection(event.Message, conn)
		if ike == nil || viciGet(ike, "version") != "2" {
			continue
		}
		parent := viciGet(ike, "uniqueid")
		if _, err := strconv.ParseUint(parent, 10, 32); err != nil {
			continue
		}
		name := viciGet(ike, "remote-eap-id")
		if name == "" {
			name = viciGet(ike, "remote-id")
		}
		if name == "" || net.ParseIP(name) != nil || strings.ContainsAny(name, "=\r\n\x00") {
			continue
		}
		children := viciSection(ike, "child-sas")
		if children == nil {
			continue
		}
		for _, k := range children.Keys() {
			child := viciSection(children, k)
			if child == nil {
				continue
			}
			if event.Name == "child-rekey" {
				child = viciSection(child, "old")
			}
			if child == nil {
				continue
			}
			key := ikev2ChildKey(viciGet(child, "uniqueid"), viciGet(child, "spi-in"), viciGet(child, "spi-out"))
			rx, erx := strconv.ParseInt(viciGet(child, "bytes-in"), 10, 64)
			tx, etx := strconv.ParseInt(viciGet(child, "bytes-out"), 10, 64)
			if key == "" || erx != nil || etx != nil || rx < 0 || tx < 0 {
				continue
			}
			out = append(out, ikev2FinalRecord{Conn: conn, Parent: parent, Name: name, Child: ikev2ChildSample{Key: key, Rx: rx, Tx: tx, Complete: true}})
		}
	}
	return out
}

func ikev2FinalDir() string { return filepath.Join(getL2TPSpoolBase(), "ikev2-final") }

func spoolIKEv2Final(rec ikev2FinalRecord) error {
	dir := ikev2FinalDir()
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	buf, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".final-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(buf); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), f.Name()+".json")
}

// RunIKEv2FinalCollector uses only the existing local strongSwan UNIX socket.
// A missing VICI plugin is supported: live accounting still works, but final
// records cannot be recovered when the source provides no down event.
func RunIKEv2FinalCollector(ctx context.Context) {
	const socket = "/var/run/charon.vici"
	retry := time.NewTicker(5 * time.Second)
	defer retry.Stop()
	for ctx.Err() == nil {
		if st, err := os.Stat(socket); err == nil && st.Mode()&os.ModeSocket != 0 {
			if err := collectIKEv2Final(ctx, socket); err != nil && ctx.Err() == nil {
				logger.Warningf("ikev2: final accounting listener: %v", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-retry.C:
		}
	}
}

func collectIKEv2Final(ctx context.Context, socket string) error {
	return collectIKEv2FinalWithDial(ctx, socket, (&net.Dialer{Timeout: 2 * time.Second}).DialContext)
}

func collectIKEv2FinalWithDial(ctx context.Context, socket string, dialContext func(context.Context, string, string) (net.Conn, error)) error {
	var conn net.Conn
	dial := func(_ context.Context, network, addr string) (net.Conn, error) {
		var err error
		conn, err = dialContext(ctx, network, addr)
		if err == nil {
			_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
		}
		return conn, err
	}
	session, err := vici.NewSession(vici.WithSocketPath(socket), vici.WithDialContext(dial))
	if err != nil {
		return err
	}
	defer session.Close()
	events := make(chan vici.Event, 512)
	session.NotifyEvents(events)
	if err := session.Subscribe("child-updown", "child-rekey"); err != nil {
		return err
	}
	_ = conn.SetDeadline(time.Time{})
	for {
		select {
		case <-ctx.Done():
			return nil
		case ev, ok := <-events:
			if !ok {
				return errors.New("local VICI connection closed")
			}
			for _, rec := range ikev2FinalSamples(ev) {
				if err := spoolIKEv2Final(rec); err != nil {
					logger.Errorf("ikev2: cannot queue final counters: %v", err)
				}
			}
		}
	}
}

func drainIKEv2Finals(db *gorm.DB) {
	entries, err := os.ReadDir(ikev2FinalDir())
	if err != nil {
		return
	}
	inbounds, err := NewVpnInboundService().ListInbounds(model.VpnInboundKindIKEv2)
	if err != nil {
		logger.Errorf("ikev2: unable to read inbounds for final accounting: %v", err)
		return
	}
	allowed := map[string]bool{}
	if !hasIPSecRegistry() {
		allowed["IKEv2-EAP"] = true
	}
	for i := range inbounds {
		allowed[ikev2ConnName(&inbounds[i])] = true
	}
	now := time.Now().UnixMilli()
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		path := filepath.Join(ikev2FinalDir(), entry.Name())
		b, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var rec ikev2FinalRecord
		if err := json.Unmarshal(b, &rec); err != nil {
			logger.Warningf("ikev2: discarding invalid final record")
			_ = os.Remove(path)
			continue
		}
		if err := commitVPNFinal(db, path, b, func(tx *gorm.DB) error {
			return foldIKEv2Final(tx, rec, allowed[rec.Conn], now)
		}); err != nil {
			logger.Errorf("ikev2: retaining final accounting record: %v", err)
		}
	}
}

func foldIKEv2Final(tx *gorm.DB, rec ikev2FinalRecord, configured bool, nowMs int64) error {
	name := strings.ToLower(rec.Name)
	var row model.L2TPSession
	err := tx.Where("interface = ? AND remote_ip = ? AND LOWER(name) = ?", "ikev2:"+rec.Conn, rec.Parent, name).
		Order("id DESC").First(&row).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return err
	}
	// In-flight sessions measured by the older aggregate must not be billed
	// again from an absolute CHILD counter. New sessions and between-poll
	// sessions use only their per-child high-water marks.
	if (row.Id != 0 && !row.ChildMeter) || (row.Id == 0 && !configured) {
		return nil
	}
	var users int64
	if err := tx.Model(&model.L2TPUser{}).Where("LOWER(name) = ?", name).Count(&users).Error; err != nil {
		return err
	}
	if users != 1 {
		return nil
	}
	return foldIKEv2Child(tx, name, rec.Child, nowMs)
}
