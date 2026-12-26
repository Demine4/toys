package main

import (
	"bytes"
	"encoding/binary"
	"testing"
	"time"
)

type mockTransport struct {
	written bytes.Buffer
	reads   [][]byte
}

func (m *mockTransport) WriteAll(p []byte) error {
	m.written.Write(p)
	return nil
}

func (m *mockTransport) ReadSome(buf []byte, timeout time.Duration) (int, error) {
	if len(m.reads) == 0 {
		return 0, nil
	}
	chunk := m.reads[0]
	m.reads = m.reads[1:]
	n := copy(buf, chunk)
	return n, nil
}

func (m *mockTransport) Drain(maxWait time.Duration) {}
func (m *mockTransport) Close() error                { return nil }
func (m *mockTransport) Path() string                { return "/dev/mock0" }

func TestRGB565Encoding(t *testing.T) {
	if got := RGB565(255, 0, 0); got != 0xF800 {
		t.Fatalf("red = 0x%04x, want 0xF800", got)
	}
	if got := RGB565(0, 255, 0); got != 0x07E0 {
		t.Fatalf("green = 0x%04x, want 0x07E0", got)
	}
	if got := RGB565(0, 0, 255); got != 0x001F {
		t.Fatalf("blue = 0x%04x, want 0x001F", got)
	}
}

func TestEncodeStreamPayloadSolidAndDiff(t *testing.T) {
	fb := NewFramebuffer(ScreenWidth, ScreenHeight)
	fb.Clear(RGB565(11, 15, 23))

	// Solid frame: each of 100 chunks has 1 mode fill (6B) + 1 push (6B) = 12B, = 1200B
	payload, err := EncodeStreamPayload(fb.Buf)
	if err != nil {
		t.Fatalf("EncodeStreamPayload error: %v", err)
	}
	if len(payload) != 100*12 {
		t.Fatalf("solid payload len = %d, want %d", len(payload), 100*12)
	}
	if !bytes.Equal(payload[len(payload)-6:], []byte{0x02, 0x03, 0x08, 0x01, 0x00, 0x00}) {
		t.Fatalf("payload must end with the last chunk push, got %x", payload[len(payload)-6:])
	}
	for i := 0; i+6 <= len(payload); i += 6 {
		if payload[i] == 0x02 && payload[i+1] == 0x03 && payload[i+2] == 0x09 {
			t.Fatalf("payload contains 02 03 09 at %d", i)
		}
	}

	// Render real page and verify payload is valid 6-byte aligned frames
	m := Metrics{
		Hostname: "server", TimeStr: "22:30",
		CPUPct: 24.5, Load1: 0.41, Load5: 0.37,
		MemPct: 43.2, MemUsedGB: 13.8, MemTotGB: 31.3,
		DiskPct: 48, DiskAvail: 218, DiskTot: 436,
		NetUpBps: 128000, NetDnBps: 2500000,
		TempC: 40.4, HasTemp: true, IPAddr: "192.168.31.223", UptimeSec: 161083,
	}
	RenderPage(fb, 0, m)
	p1, err := EncodeStreamPayload(fb.Buf)
	if err != nil {
		t.Fatalf("page1 encode: %v", err)
	}
	if len(p1)%6 != 0 {
		t.Fatalf("page1 payload not 6-byte aligned: %d", len(p1))
	}
	t.Logf("page1 compressed payload: %d bytes (vs raw 25600B)", len(p1))

	RenderPage(fb, 1, m)
	p2, err := EncodeStreamPayload(fb.Buf)
	if err != nil {
		t.Fatalf("page2 encode: %v", err)
	}
	if len(p2)%6 != 0 {
		t.Fatalf("page2 payload not 6-byte aligned: %d", len(p2))
	}
	t.Logf("page2 compressed payload: %d bytes (vs raw 25600B)", len(p2))
}

func TestHandshakeAndADC(t *testing.T) {
	adcReply := []byte{0x08, 0x09, 0x00, 0x00, 0x0F, 0x5D} // 3933
	mt := &mockTransport{
		reads: [][]byte{
			{0x00, 'M', 'S', 'N', '1', '6'},
			{0x00, 'M', 'S', 'N', 'C', 'N'},
			adcReply,
			adcReply,
			adcReply,
		},
	}
	dev, err := Handshake(mt)
	if err != nil {
		t.Fatalf("Handshake failed: %v", err)
	}
	if dev.Version != "1.6" {
		t.Fatalf("version = %q, want 1.6", dev.Version)
	}
	if !dev.TouchReady || dev.TouchBase != 3933 || dev.TouchThresh != 3808 {
		t.Fatalf("touch = ready:%v base:%d thresh:%d", dev.TouchReady, dev.TouchBase, dev.TouchThresh)
	}
	if !bytes.HasPrefix(mt.written.Bytes(), []byte{0x00, 'M', 'S', 'N', 'C', 'N'}) {
		t.Fatalf("expected MSNCN written first")
	}

	// Test ADC median rejects stray LCD ACK bytes before valid [0x08, 0x09]
	mt.reads = [][]byte{
		{0x02, 0x03, 0x08, 0x01, 0x08, 0x09, 0x00, 0x00, 0x0E, 0x00}, // 3584
		{0x08, 0x09, 0x00, 0x00, 0x0E, 0x10},                         // 3600
		{0x08, 0x09, 0x00, 0x00, 0x0F, 0x00},                         // 3840
	}
	val, ok := dev.ReadADC(9)
	if !ok || val != binary.BigEndian.Uint16([]byte{0x0E, 0x10}) {
		t.Fatalf("ReadADC median = %d (%v), want 3600", val, ok)
	}
}
