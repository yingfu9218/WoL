package main

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"time"
)

func magicPacket(mac string) ([]byte, error) {
	addr, err := net.ParseMAC(mac)
	if err != nil || len(addr) != 6 {
		return nil, fmt.Errorf("无效 MAC 地址")
	}
	packet := make([]byte, 102)
	for i := range 6 {
		packet[i] = 0xff
	}
	for i := range 16 {
		copy(packet[6+i*6:], addr)
	}
	return packet, nil
}

func sendWake(ctx context.Context, d Device) error {
	packet, err := magicPacket(d.MAC)
	if err != nil {
		return err
	}
	dialer := net.Dialer{Timeout: 2 * time.Second}
	if d.SourceIP != "" {
		dialer.LocalAddr = &net.UDPAddr{IP: net.ParseIP(d.SourceIP)}
	}
	conn, err := dialer.DialContext(ctx, "udp4", net.JoinHostPort(d.Broadcast, strconv.Itoa(d.Port)))
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := conn.SetWriteDeadline(time.Now().Add(2 * time.Second)); err != nil {
		return err
	}
	for i := range 3 {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := conn.Write(packet); err != nil {
			return err
		}
		if i < 2 {
			timer := time.NewTimer(100 * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
	}
	return nil
}

func probeDevice(ctx context.Context, d Device) string {
	if d.IP == "" {
		return "unknown"
	}
	dialer := net.Dialer{Timeout: 1200 * time.Millisecond}
	conn, err := dialer.DialContext(ctx, "tcp4", net.JoinHostPort(d.IP, strconv.Itoa(d.ProbePort)))
	if err != nil {
		return "unreachable"
	}
	conn.Close()
	return "online"
}
