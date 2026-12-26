package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"sort"
	"time"
)

const (
	ScreenWidth  = 160
	ScreenHeight = 80
	FrameBytes   = ScreenWidth * ScreenHeight * 2 // 25600 bytes (100 chunks x 256B)
)

// Transport abstracts the serial port for unit testing.
type Transport interface {
	WriteAll(p []byte) error
	ReadSome(buf []byte, timeout time.Duration) (int, error)
	Drain(maxWait time.Duration)
	Close() error
	Path() string
}

type Device struct {
	tr          Transport
	Version     string
	TouchBase   uint16
	TouchThresh uint16
	TouchReady  bool
}

var (
	magicBeacon = []byte{0x00, 'M', 'S', 'N'}
	magicCN     = []byte{0x00, 'M', 'S', 'N', 'C', 'N'}
)

// Handshake performs the MSU2_MINI serial handshake.
// Device sends 0x00 MSN<d1><d2> every ~100ms when idle; host replies 0x00 MSNCN
// and expects 0x00 MSNCN back. Also supports re-attaching if already connected.
func Handshake(tr Transport) (*Device, error) {
	var acc []byte
	buf := make([]byte, 128)
	version := ""

	// Step 1: Listen up to 450ms for 0x00 MSN<d1><d2> beacon
	deadline := time.Now().Add(450 * time.Millisecond)
	for time.Now().Before(deadline) {
		n, err := tr.ReadSome(buf, 80*time.Millisecond)
		if err != nil {
			return nil, fmt.Errorf("handshake read beacon: %w", err)
		}
		if n > 0 {
			acc = append(acc, buf[:n]...)
			if idx := bytes.Index(acc, magicBeacon); idx >= 0 && idx+6 <= len(acc) {
				d1, d2 := acc[idx+4], acc[idx+5]
				if d1 >= '0' && d1 <= '9' && d2 >= '0' && d2 <= '9' {
					version = fmt.Sprintf("%c.%c", d1, d2)
					break
				}
			}
		}
	}

	// Step 2: Send 0x00 MSNCN
	if err := tr.WriteAll(magicCN); err != nil {
		return nil, fmt.Errorf("handshake write MSNCN: %w", err)
	}

	// Step 3: Wait up to 450ms for 0x00 MSNCN confirmation
	acc = acc[:0]
	confirmed := false
	deadline = time.Now().Add(450 * time.Millisecond)
	for time.Now().Before(deadline) {
		n, err := tr.ReadSome(buf, 80*time.Millisecond)
		if err != nil {
			return nil, fmt.Errorf("handshake read ack: %w", err)
		}
		if n > 0 {
			acc = append(acc, buf[:n]...)
			if bytes.Contains(acc, magicCN) {
				confirmed = true
				break
			}
		}
	}

	dev := &Device{tr: tr, Version: version}
	if !confirmed {
		// Fallback: device may already be in connected state from an earlier session.
		// Verify by reading ADC channel 9.
		if val, ok := dev.ReadADC(9); ok {
			dev.Version = "reattached"
			dev.initTouchBase(val)
			return dev, nil
		}
		return nil, errors.New("MSU2_MINI handshake failed: no MSNCN reply")
	}

	if dev.Version == "" {
		dev.Version = "unknown"
	}
	tr.Drain(30 * time.Millisecond)

	// Read initial ADC ch9 as touch baseline
	if val, ok := dev.ReadADC(9); ok {
		dev.initTouchBase(val)
	}
	return dev, nil
}

func (d *Device) initTouchBase(val uint16) {
	if val > 200 && val < 65000 {
		d.TouchBase = val
		if val > 125 {
			d.TouchThresh = val - 125
		}
		d.TouchReady = true
	}
}

func (d *Device) Close() error {
	if d.tr == nil {
		return nil
	}
	return d.tr.Close()
}

// SetRotation sets LCD orientation: 0 or 1.
func (d *Device) SetRotation(rot byte) error {
	d.tr.Drain(10 * time.Millisecond)
	cmd := []byte{0x02, 0x03, 0x0A, rot & 1, 0x00, 0x00}
	if err := d.tr.WriteAll(cmd); err != nil {
		return err
	}
	_, _ = d.waitAck(0x02, 0x03, 120*time.Millisecond)
	return nil
}

// ReadADC reads an ADC channel (ch=9 for touch button) using 3-sample median filter
// with strict [0x08, ch] header validation so LCD ACKs never cause false touches.
func (d *Device) ReadADC(ch byte) (uint16, bool) {
	d.tr.Drain(5 * time.Millisecond)
	cmd := []byte{0x08, ch, 0x00, 0x00, 0x00, 0x00}
	var vals []uint16

	for s := 0; s < 3; s++ {
		if err := d.tr.WriteAll(cmd); err != nil {
			return 0, false
		}
		if frame, ok := d.waitFrame6(0x08, ch, 120*time.Millisecond); ok {
			v := binary.BigEndian.Uint16(frame[4:6])
			vals = append(vals, v)
		}
	}
	if len(vals) == 0 {
		return 0, false
	}
	sort.Slice(vals, func(i, j int) bool { return vals[i] < vals[j] })
	return vals[len(vals)/2], true
}

func (d *Device) waitAck(b0, b1 byte, timeout time.Duration) ([]byte, bool) {
	var acc []byte
	buf := make([]byte, 64)
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		rem := time.Until(deadline)
		if rem > 20*time.Millisecond {
			rem = 20 * time.Millisecond
		}
		n, err := d.tr.ReadSome(buf, rem)
		if err != nil {
			return nil, false
		}
		if n > 0 {
			acc = append(acc, buf[:n]...)
			for i := 0; i+1 < len(acc); i++ {
				if acc[i] == b0 && acc[i+1] == b1 {
					return acc[i:], true
				}
			}
		}
	}
	return nil, false
}

func (d *Device) waitFrame6(b0, b1 byte, timeout time.Duration) ([]byte, bool) {
	var acc []byte
	buf := make([]byte, 64)
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		rem := time.Until(deadline)
		if rem > 20*time.Millisecond {
			rem = 20 * time.Millisecond
		}
		n, err := d.tr.ReadSome(buf, rem)
		if err != nil {
			return nil, false
		}
		if n > 0 {
			acc = append(acc, buf[:n]...)
			for i := 0; i+6 <= len(acc); i++ {
				if acc[i] == b0 && acc[i+1] == b1 {
					return acc[i : i+6], true
				}
			}
		}
	}
	return nil, false
}

// EncodeStreamPayload compresses a 25600-byte RGB565 BE frame into MSU2_MINI
// 6-byte segment-buffer commands using 4-byte mode fill (0x02 0x04) + diff writes (0x04 IDX)
// + chunk flush (0x02 0x03 0x08 0x01 0x00 0x00). No trailing 0x02 0x03 0x09.
func EncodeStreamPayload(rgb565 []byte) ([]byte, error) {
	if len(rgb565) != FrameBytes {
		return nil, fmt.Errorf("invalid frame length: got %d, want %d", len(rgb565), FrameBytes)
	}

	// Typical UI frame compresses heavily (mostly dark background), ~6-12 KB.
	out := make([]byte, 0, 12*1024)
	counts := make(map[uint32]int, 64)

	for offset := 0; offset < FrameBytes; offset += 256 {
		chunk := rgb565[offset : offset+256]
		clear(counts)

		var bestWord uint32
		bestCount := 0
		for i := 0; i < 64; i++ {
			w := binary.BigEndian.Uint32(chunk[i*4 : i*4+4])
			c := counts[w] + 1
			counts[w] = c
			if c > bestCount {
				bestCount = c
				bestWord = w
			}
		}

		// Fill 256B segment buffer with most frequent 4-byte pattern
		out = append(out,
			0x02, 0x04,
			byte(bestWord>>24), byte(bestWord>>16), byte(bestWord>>8), byte(bestWord),
		)

		// Patch only differing 4-byte slots
		for i := 0; i < 64; i++ {
			base := i * 4
			w := binary.BigEndian.Uint32(chunk[base : base+4])
			if w != bestWord {
				out = append(out, 0x04, byte(i), chunk[base], chunk[base+1], chunk[base+2], chunk[base+3])
			}
		}

		// Push 256 bytes (0x0100) from segment buffer to LCD
		out = append(out, 0x02, 0x03, 0x08, 0x01, 0x00, 0x00)
	}

	// Do NOT send 02 03 09 ("wait for transfer complete") here: the vendor
	// Write_LCD_Screen_fast only sends it after a partial trailing chunk, and on
	// real hardware sending it after a full 160x80 frame wedges the device
	// (it stops reading USB OUT; later writes time out).
	return out, nil
}

// PushFrame streams a full 160x80 RGB565 BE framebuffer to the MSU2_MINI display.
func (d *Device) PushFrame(rgb565 []byte) (int, error) {
	payload, err := EncodeStreamPayload(rgb565)
	if err != nil {
		return 0, err
	}

	d.tr.Drain(5 * time.Millisecond)

	// LCD_Set_XY(0, 0) + LCD_Set_Size(160, 80) + LCD_ADD open stream (02 03 07)
	hdr := []byte{
		0x02, 0x00, 0x00, 0x00, 0x00, 0x00,
		0x02, 0x01, 0x00, 0xA0, 0x00, 0x50,
		0x02, 0x03, 0x07, 0x00, 0x00, 0x00,
	}
	if err := d.tr.WriteAll(hdr); err != nil {
		return 0, fmt.Errorf("write LCD_ADD: %w", err)
	}
	_, _ = d.waitAck(0x02, 0x03, 60*time.Millisecond)

	if err := d.tr.WriteAll(payload); err != nil {
		return 0, fmt.Errorf("write frame payload: %w", err)
	}

	d.tr.Drain(10 * time.Millisecond)
	return len(payload), nil
}
