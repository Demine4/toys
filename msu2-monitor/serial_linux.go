//go:build linux

package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const (
	ioctlTCGETS = 0x5401
	ioctlTCSETS = 0x5402
	ioctlTCFLSH = 0x540B
	tcioflush   = 2
)

type SerialPort struct {
	file *os.File
	path string
}

func OpenSerial(path string) (*SerialPort, error) {
	fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_NOCTTY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}

	var t syscall.Termios
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), ioctlTCGETS, uintptr(unsafe.Pointer(&t))); errno != 0 {
		syscall.Close(fd)
		return nil, fmt.Errorf("tcgets %s: %w", path, errno)
	}

	// Raw mode, 19200 8N1
	t.Iflag &^= syscall.IGNBRK | syscall.BRKINT | syscall.PARMRK | syscall.ISTRIP |
		syscall.INLCR | syscall.IGNCR | syscall.ICRNL | syscall.IXON | syscall.IXOFF | syscall.IXANY
	t.Oflag &^= syscall.OPOST
	t.Lflag &^= syscall.ECHO | syscall.ECHONL | syscall.ICANON | syscall.ISIG | syscall.IEXTEN
	t.Cflag &^= syscall.CSIZE | syscall.PARENB | syscall.CSTOPB | 0x100f | 0x80000000 // CBAUD | CRTSCTS
	t.Cflag |= syscall.CS8 | syscall.CREAD | syscall.CLOCAL | syscall.B19200
	t.Ispeed = syscall.B19200
	t.Ospeed = syscall.B19200
	t.Cc[syscall.VMIN] = 0
	t.Cc[syscall.VTIME] = 1 // 100ms fallback timeout

	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), ioctlTCSETS, uintptr(unsafe.Pointer(&t))); errno != 0 {
		syscall.Close(fd)
		return nil, fmt.Errorf("tcsets %s: %w", path, errno)
	}

	// Flush stale input/output buffers
	syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), ioctlTCFLSH, uintptr(tcioflush))

	f := os.NewFile(uintptr(fd), path)
	return &SerialPort{file: f, path: path}, nil
}

func (s *SerialPort) Path() string {
	return s.path
}

func (s *SerialPort) Close() error {
	if s.file == nil {
		return nil
	}
	// Drop unsent output first: if the device stopped reading, close() would
	// otherwise block in tty_wait_until_sent for ~30 s.
	if rc, err := s.file.SyscallConn(); err == nil {
		_ = rc.Control(func(fd uintptr) {
			syscall.Syscall(syscall.SYS_IOCTL, fd, ioctlTCFLSH, uintptr(1)) // TCOFLUSH
		})
	}
	err := s.file.Close()
	s.file = nil
	return err
}

func (s *SerialPort) WriteAll(p []byte) error {
	written := 0
	for written < len(p) {
		_ = s.file.SetWriteDeadline(time.Now().Add(3 * time.Second))
		n, err := s.file.Write(p[written:])
		if n > 0 {
			written += n
		}
		if err != nil {
			if errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.EINTR) {
				time.Sleep(2 * time.Millisecond)
				continue
			}
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
	}
	return nil
}

// ReadSome reads available bytes up to len(buf) with a deadline.
// Returns (0, nil) on timeout.
func (s *SerialPort) ReadSome(buf []byte, timeout time.Duration) (int, error) {
	deadline := time.Now().Add(timeout)
	_ = s.file.SetReadDeadline(deadline)
	n, err := s.file.Read(buf)
	if err != nil {
		if os.IsTimeout(err) || errors.Is(err, os.ErrDeadlineExceeded) {
			return n, nil
		}
		if errors.Is(err, syscall.EAGAIN) {
			return n, nil
		}
		return n, err
	}
	return n, nil
}

// Drain discards any pending bytes in the RX buffer within a short window.
func (s *SerialPort) Drain(maxWait time.Duration) {
	buf := make([]byte, 256)
	deadline := time.Now().Add(maxWait)
	for time.Now().Before(deadline) {
		rem := time.Until(deadline)
		if rem <= 0 {
			break
		}
		if rem > 10*time.Millisecond {
			rem = 10 * time.Millisecond
		}
		n, err := s.ReadSome(buf, rem)
		if err != nil || n == 0 {
			break
		}
	}
}

// DiscoverCandidatePorts returns /dev/ttyACM* (and /dev/ttyUSB*) ordered with
// known MSU2_MINI VID:PID (1a86:fe0c) first.
func DiscoverCandidatePorts() []string {
	type cand struct {
		path string
		prio int
	}
	var cands []cand
	seen := map[string]bool{}

	for _, pattern := range []string{"/dev/ttyACM*", "/dev/ttyUSB*"} {
		matches, _ := filepath.Glob(pattern)
		for _, m := range matches {
			if seen[m] {
				continue
			}
			seen[m] = true
			prio := 10
			if strings.HasPrefix(m, "/dev/ttyACM") {
				prio = 5
			}
			vid, pid := readTTYVidPid(filepath.Base(m))
			if strings.EqualFold(vid, "1a86") && strings.EqualFold(pid, "fe0c") {
				prio = 0
			} else if strings.EqualFold(vid, "1a86") {
				prio = 2
			}
			cands = append(cands, cand{path: m, prio: prio})
		}
	}

	sort.Slice(cands, func(i, j int) bool {
		if cands[i].prio != cands[j].prio {
			return cands[i].prio < cands[j].prio
		}
		return cands[i].path < cands[j].path
	})

	out := make([]string, len(cands))
	for i, c := range cands {
		out[i] = c.path
	}
	return out
}

func readTTYVidPid(ttyName string) (string, string) {
	devLink := filepath.Join("/sys/class/tty", ttyName, "device")
	realPath, err := filepath.EvalSymlinks(devLink)
	if err != nil {
		return "", ""
	}
	// Walk up at most 3 levels to find idVendor / idProduct
	dir := realPath
	for i := 0; i < 4; i++ {
		vBytes, errV := os.ReadFile(filepath.Join(dir, "idVendor"))
		pBytes, errP := os.ReadFile(filepath.Join(dir, "idProduct"))
		if errV == nil && errP == nil {
			return strings.TrimSpace(string(vBytes)), strings.TrimSpace(string(pBytes))
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return "", ""
}
