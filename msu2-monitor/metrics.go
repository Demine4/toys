package main

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type Metrics struct {
	Hostname  string
	TimeStr   string
	CPUPct    float64
	Load1     float64
	Load5     float64
	MemPct    float64
	MemUsedGB float64
	MemTotGB  float64
	DiskPct   float64
	DiskAvail float64 // GB
	DiskTot   float64 // GB
	NetIface  string
	NetUpBps  float64 // bytes/sec
	NetDnBps  float64 // bytes/sec
	TempC     float64
	HasTemp   bool
	IPAddr    string
	UptimeSec float64
}

type Collector struct {
	hostname    string
	prevIdle    uint64
	prevTotal   uint64
	hasPrevCPU  bool
	prevNetRx   uint64
	prevNetTx   uint64
	prevNetTime time.Time
	hasPrevNet  bool
	netIface    string
	tempPath    string
}

func NewCollector() *Collector {
	h, _ := os.Hostname()
	if h == "" {
		h = "linux"
	}
	c := &Collector{
		hostname: h,
		tempPath: findCPUTempPath(),
	}
	// Prime CPU & net counters so first rendered frame has meaningful values
	c.readCPU()
	c.readNet()
	return c
}

func (c *Collector) Sample() Metrics {
	m := Metrics{
		Hostname: c.hostname,
		TimeStr:  time.Now().Format("15:04"),
		CPUPct:   c.readCPU(),
		IPAddr:   readPrimaryIP(),
	}
	m.Load1, m.Load5 = readLoadAvg()
	m.MemPct, m.MemUsedGB, m.MemTotGB = readMemInfo()
	m.DiskPct, m.DiskAvail, m.DiskTot = readDisk("/")
	m.NetIface, m.NetDnBps, m.NetUpBps = c.readNet()
	m.UptimeSec = readUptime()
	if c.tempPath != "" {
		if t, ok := readTempMilliC(c.tempPath); ok {
			m.TempC = t
			m.HasTemp = true
		}
	}
	return m
}

func (c *Collector) readCPU() float64 {
	f, err := os.Open("/proc/stat")
	if err != nil {
		return 0
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	if !sc.Scan() {
		return 0
	}
	fields := strings.Fields(sc.Text())
	if len(fields) < 5 || fields[0] != "cpu" {
		return 0
	}
	var vals []uint64
	for _, s := range fields[1:] {
		v, _ := strconv.ParseUint(s, 10, 64)
		vals = append(vals, v)
	}
	var total uint64
	for _, v := range vals {
		total += v
	}
	idle := vals[3]
	if len(vals) > 4 {
		idle += vals[4] // iowait
	}

	if !c.hasPrevCPU {
		c.prevIdle = idle
		c.prevTotal = total
		c.hasPrevCPU = true
		return 0
	}

	dTotal := total - c.prevTotal
	dIdle := idle - c.prevIdle
	c.prevIdle = idle
	c.prevTotal = total
	if dTotal == 0 {
		return 0
	}
	pct := float64(dTotal-dIdle) / float64(dTotal) * 100.0
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	return pct
}

func readLoadAvg() (float64, float64) {
	b, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return 0, 0
	}
	f := strings.Fields(string(b))
	if len(f) < 2 {
		return 0, 0
	}
	l1, _ := strconv.ParseFloat(f[0], 64)
	l5, _ := strconv.ParseFloat(f[1], 64)
	return l1, l5
}

func readMemInfo() (pct, usedGB, totGB float64) {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0, 0, 0
	}
	defer f.Close()

	var memTotal, memAvail, memFree, buffers, cached uint64
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		parts := strings.Fields(line)
		if len(parts) < 2 {
			continue
		}
		v, _ := strconv.ParseUint(parts[1], 10, 64)
		switch parts[0] {
		case "MemTotal:":
			memTotal = v
		case "MemAvailable:":
			memAvail = v
		case "MemFree:":
			memFree = v
		case "Buffers:":
			buffers = v
		case "Cached:":
			cached = v
		}
	}
	if memTotal == 0 {
		return 0, 0, 0
	}
	if memAvail == 0 {
		memAvail = memFree + buffers + cached
	}
	var used uint64
	if memTotal > memAvail {
		used = memTotal - memAvail
	}
	pct = float64(used) / float64(memTotal) * 100.0
	usedGB = float64(used) / (1024 * 1024)
	totGB = float64(memTotal) / (1024 * 1024)
	return pct, usedGB, totGB
}

func readDisk(mount string) (pct, availGB, totGB float64) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(mount, &st); err != nil || st.Blocks == 0 {
		return 0, 0, 0
	}
	bsize := float64(st.Bsize)
	tot := float64(st.Blocks) * bsize
	free := float64(st.Bfree) * bsize
	avail := float64(st.Bavail) * bsize
	used := tot - free
	// Match df semantics: used / (used + avail)
	denom := used + avail
	if denom > 0 {
		pct = used / denom * 100.0
	}
	return pct, avail / (1024 * 1024 * 1024), tot / (1024 * 1024 * 1024)
}

func (c *Collector) readNet() (iface string, rxBps, txBps float64) {
	f, err := os.Open("/proc/net/dev")
	if err != nil {
		return "", 0, 0
	}
	defer f.Close()

	var bestIface string
	var bestRx, bestTx uint64
	var bestScore int

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		colon := strings.IndexByte(line, ':')
		if colon < 0 {
			continue
		}
		name := strings.TrimSpace(line[:colon])
		if name == "lo" || strings.HasPrefix(name, "docker") || strings.HasPrefix(name, "veth") ||
			strings.HasPrefix(name, "br-") || strings.HasPrefix(name, "tailscale") || strings.HasPrefix(name, "virbr") {
			continue
		}
		fields := strings.Fields(line[colon+1:])
		if len(fields) < 9 {
			continue
		}
		rx, _ := strconv.ParseUint(fields[0], 10, 64)
		tx, _ := strconv.ParseUint(fields[8], 10, 64)

		score := 1
		if c.netIface != "" && name == c.netIface {
			score = 100
		} else if rx+tx > 0 {
			score = 10
			if strings.HasPrefix(name, "en") || strings.HasPrefix(name, "eth") {
				score = 20
			}
		}
		if score > bestScore || (score == bestScore && rx+tx > bestRx+bestTx) {
			bestScore = score
			bestIface = name
			bestRx = rx
			bestTx = tx
		}
	}

	now := time.Now()
	if bestIface == "" {
		return "", 0, 0
	}
	if !c.hasPrevNet || c.netIface != bestIface {
		c.netIface = bestIface
		c.prevNetRx = bestRx
		c.prevNetTx = bestTx
		c.prevNetTime = now
		c.hasPrevNet = true
		return bestIface, 0, 0
	}

	dt := now.Sub(c.prevNetTime).Seconds()
	if dt <= 0.05 {
		return bestIface, 0, 0
	}
	if bestRx >= c.prevNetRx {
		rxBps = float64(bestRx-c.prevNetRx) / dt
	}
	if bestTx >= c.prevNetTx {
		txBps = float64(bestTx-c.prevNetTx) / dt
	}
	c.prevNetRx = bestRx
	c.prevNetTx = bestTx
	c.prevNetTime = now
	return bestIface, rxBps, txBps
}

func readUptime() float64 {
	b, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0
	}
	f := strings.Fields(string(b))
	if len(f) == 0 {
		return 0
	}
	v, _ := strconv.ParseFloat(f[0], 64)
	return v
}

func findCPUTempPath() string {
	// Prefer CPU hwmon drivers: k10temp (AMD), coretemp (Intel), zenpower, cpu_thermal
	preferred := []string{"k10temp", "coretemp", "zenpower", "cpu_thermal", "x86_pkg_temp"}
	hwmons, _ := filepath.Glob("/sys/class/hwmon/hwmon*")
	for _, want := range preferred {
		for _, h := range hwmons {
			nb, err := os.ReadFile(filepath.Join(h, "name"))
			if err != nil {
				continue
			}
			if strings.TrimSpace(string(nb)) == want {
				p := filepath.Join(h, "temp1_input")
				if _, err := os.Stat(p); err == nil {
					return p
				}
			}
		}
	}
	// Fallback: thermal_zone with x86_pkg_temp or cpu in type
	zones, _ := filepath.Glob("/sys/class/thermal/thermal_zone*")
	for _, z := range zones {
		tb, err := os.ReadFile(filepath.Join(z, "type"))
		if err != nil {
			continue
		}
		typ := strings.ToLower(strings.TrimSpace(string(tb)))
		if strings.Contains(typ, "pkg") || strings.Contains(typ, "cpu") {
			p := filepath.Join(z, "temp")
			if _, err := os.Stat(p); err == nil {
				return p
			}
		}
	}
	return ""
}

func readTempMilliC(path string) (float64, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(string(b)), 64)
	if err != nil {
		return 0, false
	}
	if v > 1000 {
		v /= 1000.0
	}
	if v <= 0 || v > 150 {
		return 0, false
	}
	return v, true
}

func readPrimaryIP() string {
	// Fast UDP dial trick (no packet sent) to get the default route local IP
	conn, err := net.DialTimeout("udp4", "8.8.8.8:80", 100*time.Millisecond)
	if err == nil {
		defer conn.Close()
		if addr, ok := conn.LocalAddr().(*net.UDPAddr); ok && addr.IP != nil && !addr.IP.IsLoopback() {
			return addr.IP.String()
		}
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		if strings.HasPrefix(iface.Name, "docker") || strings.HasPrefix(iface.Name, "veth") || strings.HasPrefix(iface.Name, "br-") {
			continue
		}
		addrs, _ := iface.Addrs()
		for _, a := range addrs {
			if ipnet, ok := a.(*net.IPNet); ok && ipnet.IP.To4() != nil {
				return ipnet.IP.String()
			}
		}
	}
	return ""
}

func formatSpeed(bps float64) string {
	switch {
	case bps >= 1024*1024*1024:
		return fmt.Sprintf("%.1fG/s", bps/(1024*1024*1024))
	case bps >= 100*1024*1024:
		return fmt.Sprintf("%.0fM/s", bps/(1024*1024))
	case bps >= 1024*1024:
		return fmt.Sprintf("%.1fM/s", bps/(1024*1024))
	case bps >= 100*1024:
		return fmt.Sprintf("%.0fK/s", bps/1024)
	case bps >= 1024:
		return fmt.Sprintf("%.1fK/s", bps/1024)
	default:
		return fmt.Sprintf("%.0fB/s", bps)
	}
}

func formatUptime(sec float64) string {
	s := int64(sec)
	days := s / 86400
	hours := (s % 86400) / 3600
	mins := (s % 3600) / 60
	if days > 0 {
		return fmt.Sprintf("%dd%dh", days, hours)
	}
	if hours > 0 {
		return fmt.Sprintf("%dh%dm", hours, mins)
	}
	return fmt.Sprintf("%dm", mins)
}
