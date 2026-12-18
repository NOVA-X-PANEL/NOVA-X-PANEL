package service

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestIKEv2FinalCollectorReceivesVICIAndQueuesBytes(t *testing.T) {
	setL2TPHookTestPaths(t, t.TempDir())
	socket := "/test/charon.vici"
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	fakeDone := make(chan error, 1)
	go func() {
		c := server
		_ = c.SetDeadline(time.Now().Add(2 * time.Second))
		send := func(p []byte) error {
			var h [4]byte
			binary.BigEndian.PutUint32(h[:], uint32(len(p)))
			_, e := c.Write(append(h[:], p...))
			return e
		}
		for _, name := range []string{"child-updown", "child-rekey"} {
			var h [4]byte
			if _, err := io.ReadFull(c, h[:]); err != nil {
				fakeDone <- err
				return
			}
			n := binary.BigEndian.Uint32(h[:])
			if n != 2+uint32(len(name)) {
				fakeDone <- fmt.Errorf("unexpected VICI packet length %d", n)
				return
			}
			p := make([]byte, n)
			if _, err := io.ReadFull(c, p); err != nil {
				fakeDone <- err
				return
			}
			if !bytes.Equal(p, append([]byte{3, byte(len(name))}, name...)) {
				fakeDone <- fmt.Errorf("unexpected VICI registration for %s", name)
				return
			}
			if err := send([]byte{5}); err != nil {
				fakeDone <- err
				return
			}
		}
		p := append([]byte{7, byte(len("child-updown"))}, "child-updown"...)
		section := func(name string) { p = append(append(p, 1, byte(len(name))), name...) }
		kv := func(k, v string) {
			p = append(append(p, 3, byte(len(k))), k...)
			p = binary.BigEndian.AppendUint16(p, uint16(len(v)))
			p = append(p, v...)
		}
		section("IKEv2-EAP")
		kv("version", "2")
		kv("uniqueid", "7")
		kv("remote-eap-id", "qa")
		section("child-sas")
		section("ike-3")
		kv("uniqueid", "3")
		kv("spi-in", "01020304")
		kv("spi-out", "05060708")
		kv("bytes-in", "130")
		kv("bytes-out", "240")
		p = append(p, 2, 2, 2)
		fakeDone <- send(p)
		<-ctx.Done()
	}()
	done := make(chan error, 1)
	go func() {
		done <- collectIKEv2FinalWithDial(ctx, socket, func(_ context.Context, network, addr string) (net.Conn, error) {
			if network != "unix" || addr != socket {
				return nil, fmt.Errorf("unexpected dial: %s %s", network, addr)
			}
			return client, nil
		})
	}()
	select {
	case e := <-fakeDone:
		if e != nil {
			t.Fatal(e)
		}
	case <-ctx.Done():
		t.Fatal("VICI test socket did not receive subscriptions")
	}
	for ctx.Err() == nil {
		files, _ := filepath.Glob(filepath.Join(ikev2FinalDir(), "*.json"))
		if len(files) == 1 {
			b, e := os.ReadFile(files[0])
			if e != nil {
				t.Fatal(e)
			}
			var rec ikev2FinalRecord
			if e = json.Unmarshal(b, &rec); e != nil || rec.Child.Rx != 130 || rec.Child.Tx != 240 || rec.Name != "qa" {
				t.Fatalf("queued final: %+v (%v)", rec, e)
			}
			cancel()
			<-done
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("collector did not persist the received event")
}
