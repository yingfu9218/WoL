package main

import (
	"bytes"
	"context"
	"net"
	"testing"
	"time"
)

func TestMagicPacket(t *testing.T) {
	packet, err := magicPacket("00:E0:70:B7:28:7A")
	if err != nil || len(packet) != 102 {
		t.Fatalf("packet length=%d error=%v", len(packet), err)
	}
	if !bytes.Equal(packet[:6], bytes.Repeat([]byte{255}, 6)) {
		t.Fatal("invalid magic header")
	}
	for i := range 16 {
		if !bytes.Equal(packet[6+i*6:12+i*6], []byte{0, 0xe0, 0x70, 0xb7, 0x28, 0x7a}) {
			t.Fatal("invalid repeated MAC")
		}
	}
	for _, mac := range []string{"invalid", "00:11:22:33:44:55:66:77"} {
		if _, err := magicPacket(mac); err == nil {
			t.Fatalf("accepted %q", mac)
		}
	}
}

func TestSendWakeActualUDP(t *testing.T) {
	listener, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	d := Device{MAC: "00:E0:70:B7:28:7A", Broadcast: "127.0.0.1", Port: listener.LocalAddr().(*net.UDPAddr).Port}
	if err := sendWake(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	listener.SetReadDeadline(time.Now().Add(time.Second))
	want, _ := magicPacket(d.MAC)
	for range 3 {
		buffer := make([]byte, 2048)
		n, _, err := listener.ReadFromUDP(buffer)
		if err != nil || !bytes.Equal(buffer[:n], want) {
			t.Fatalf("incorrect packet: n=%d err=%v", n, err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := sendWake(ctx, d); err == nil {
		t.Fatal("cancelled request sent packets")
	}
}

func TestProbe(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	d := Device{IP: "127.0.0.1", ProbePort: listener.Addr().(*net.TCPAddr).Port}
	if got := probeDevice(context.Background(), d); got != "online" {
		t.Fatalf("expected online, got %s", got)
	}
	listener.Close()
	if got := probeDevice(context.Background(), d); got != "unreachable" {
		t.Fatalf("expected unreachable, got %s", got)
	}
	if got := probeDevice(context.Background(), Device{}); got != "unknown" {
		t.Fatalf("expected unknown, got %s", got)
	}
}
