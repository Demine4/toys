package main

import (
	"context"
	"flag"
	"fmt"
	"image/png"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func main() {
	portFlag := flag.String("port", "", "Serial device path (default: auto-discover /dev/ttyACM*)")
	rotateFlag := flag.Int("rotate", 0, "Screen rotation: 0 or 1")
	intervalFlag := flag.Duration("interval", 1200*time.Millisecond, "Refresh interval (e.g. 1s, 1.5s)")
	pageFlag := flag.Int("page", 0, "Initial page: 0 (CPU/MEM) or 1 (NET/DISK/TEMP)")
	touchFlag := flag.Bool("touch", true, "Enable ADC ch9 touch button to switch pages")
	previewDir := flag.String("preview-dir", "", "Render sample page1.png and page2.png into this directory and exit")
	flag.Parse()

	log.SetFlags(log.Ldate | log.Ltime)

	collector := NewCollector()
	fb := NewFramebuffer(ScreenWidth, ScreenHeight)

	if *previewDir != "" {
		time.Sleep(200 * time.Millisecond)
		m := collector.Sample()
		if err := os.MkdirAll(*previewDir, 0o755); err != nil {
			log.Fatalf("mkdir %s: %v", *previewDir, err)
		}
		for p := 0; p < 2; p++ {
			RenderPage(fb, p, m)
			outPath := fmt.Sprintf("%s/page%d.png", *previewDir, p+1)
			f, err := os.Create(outPath)
			if err != nil {
				log.Fatalf("create %s: %v", outPath, err)
			}
			if err := png.Encode(f, fb.ToImage()); err != nil {
				f.Close()
				log.Fatalf("encode %s: %v", outPath, err)
			}
			f.Close()
			log.Printf("wrote preview %s", outPath)
		}
		return
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	page := *pageFlag & 1
	rot := byte(*rotateFlag & 1)
	log.Printf("msu2-monitor starting (port=%q, rotate=%d, interval=%s, touch=%v)", *portFlag, rot, *intervalFlag, *touchFlag)

	waitingLogged := false
	for ctx.Err() == nil {
		dev, err := connectDevice(*portFlag)
		if err != nil {
			if !waitingLogged {
				log.Printf("waiting for MSU2_MINI device: %v", err)
				waitingLogged = true
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(3 * time.Second):
				continue
			}
		}
		waitingLogged = false
		log.Printf("connected to MSU2_MINI on %s (fw=%s, touchReady=%v, touchBase=%d, thresh=%d)",
			dev.tr.Path(), dev.Version, dev.TouchReady, dev.TouchBase, dev.TouchThresh)

		if err := dev.SetRotation(rot); err != nil {
			log.Printf("set rotation failed: %v", err)
			dev.Close()
			time.Sleep(1 * time.Second)
			continue
		}

		runSession(ctx, dev, collector, fb, &page, *intervalFlag, *touchFlag)
		dev.Close()
		if ctx.Err() == nil {
			log.Printf("device disconnected, retrying in 2s...")
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
		}
	}
	log.Printf("msu2-monitor stopped")
}

func connectDevice(explicitPort string) (*Device, error) {
	var ports []string
	if explicitPort != "" {
		ports = []string{explicitPort}
	} else {
		ports = DiscoverCandidatePorts()
	}
	if len(ports) == 0 {
		return nil, fmt.Errorf("no /dev/ttyACM* or /dev/ttyUSB* device found")
	}

	var lastErr error
	for _, p := range ports {
		sp, err := OpenSerial(p)
		if err != nil {
			lastErr = err
			continue
		}
		dev, err := Handshake(sp)
		if err != nil {
			sp.Close()
			lastErr = fmt.Errorf("%s: %w", p, err)
			continue
		}
		return dev, nil
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("no MSU2_MINI responded")
	}
	return nil, lastErr
}

func runSession(ctx context.Context, dev *Device, col *Collector, fb *Framebuffer, page *int, interval time.Duration, enableTouch bool) {
	touchPressed := false
	lastSwitch := time.Time{}
	frameCount := 0

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	// Touch poll ticker (every 180ms when idle between frames)
	var touchC <-chan time.Time
	var touchTicker *time.Ticker
	if enableTouch && dev.TouchReady {
		touchTicker = time.NewTicker(180 * time.Millisecond)
		defer touchTicker.Stop()
		touchC = touchTicker.C
	}

	pushNow := func() error {
		m := col.Sample()
		RenderPage(fb, *page, m)
		t0 := time.Now()
		nBytes, err := dev.PushFrame(fb.Buf)
		if err != nil {
			return err
		}
		frameCount++
		if frameCount <= 3 || frameCount%50 == 0 {
			log.Printf("frame #%d pushed (page=%d, payload=%dB, took=%s, cpu=%.1f%%, mem=%.1f%%)",
				frameCount, *page+1, nBytes, time.Since(t0).Round(time.Millisecond), m.CPUPct, m.MemPct)
		}
		return nil
	}

	if err := pushNow(); err != nil {
		log.Printf("initial frame push failed: %v", err)
		return
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-touchC:
			val, ok := dev.ReadADC(9)
			if !ok {
				continue
			}
			if val < dev.TouchThresh {
				touchPressed = true
			} else if touchPressed {
				touchPressed = false
				if time.Since(lastSwitch) > 400*time.Millisecond {
					*page = (*page + 1) % 2
					lastSwitch = time.Now()
					log.Printf("touch switched to page %d/2 (adc=%d, thresh=%d)", *page+1, val, dev.TouchThresh)
					if err := pushNow(); err != nil {
						log.Printf("frame push error: %v", err)
						return
					}
				}
			}
		case <-ticker.C:
			if err := pushNow(); err != nil {
				log.Printf("frame push error: %v", err)
				return
			}
		}
	}
}
