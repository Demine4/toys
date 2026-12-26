package main

import "fmt"

var (
	colBG      = RGB565(11, 15, 23)   // #0B0F17
	colHeader  = RGB565(20, 27, 38)   // #141B26
	colDivider = RGB565(34, 45, 61)   // #222D3D
	colBarBG   = RGB565(30, 38, 51)   // #1E2633
	colBarTick = RGB565(15, 20, 28)   // subtle bar tick
	colText    = RGB565(240, 246, 252) // #F0F6FC
	colMuted   = RGB565(139, 148, 158) // #8B949E
	colCyan    = RGB565(88, 166, 255)  // #58A6FF
	colPurple  = RGB565(163, 113, 247) // #A371F7
	colGreen   = RGB565(63, 185, 80)   // #3FB950
	colYellow  = RGB565(210, 153, 34)  // #D29922
	colRed     = RGB565(248, 81, 73)   // #F85149
	colOrange  = RGB565(247, 129, 102) // #F78166
)

func statusColor(pct float64) uint16 {
	switch {
	case pct >= 85:
		return colRed
	case pct >= 60:
		return colYellow
	default:
		return colGreen
	}
}

func tempColor(c float64) uint16 {
	switch {
	case c >= 80:
		return colRed
	case c >= 65:
		return colYellow
	default:
		return colGreen
	}
}

func formatPct(pct float64) string {
	if pct >= 99.95 {
		return "100%"
	}
	return fmt.Sprintf("%.1f%%", pct)
}

// RenderPage draws page 0 (CPU & MEM) or page 1 (NET / DISK / TEMP / IP / UPTIME).
func RenderPage(fb *Framebuffer, page int, m Metrics) {
	fb.Clear(colBG)

	// Top header bar (y=0..12)
	fb.FillRect(0, 0, ScreenWidth, 13, colHeader)
	fb.FillRect(0, 13, ScreenWidth, 1, colDivider)

	if page%2 == 0 {
		renderPage1(fb, m)
	} else {
		renderPage2(fb, m)
	}
}

func renderPage1(fb *Framebuffer, m Metrics) {
	// Top-left: CPU temperature (fallback to load average when no sensor).
	if m.HasTemp {
		fb.DrawText(4, 3, "CPU", 1, colMuted)
		fb.DrawText(4+fb.TextWidth("CPU", 1)+4, 3, fmt.Sprintf("%.0fC", m.TempC), 1, tempColor(m.TempC))
	} else {
		fb.DrawText(4, 3, "LOAD", 1, colMuted)
		fb.DrawText(4+fb.TextWidth("LOAD", 1)+4, 3, fmt.Sprintf("%.2f", m.Load1), 1, colText)
	}
	fb.DrawTextRight(156, 3, m.TimeStr, 1, colText)
	fb.DrawTextRight(156-fb.TextWidth(m.TimeStr, 1)-6, 3, "1/2", 1, colMuted)

	// CPU block (y=17..43)
	cpuCol := statusColor(m.CPUPct)
	fb.DrawText(4, 17, "CPU", 2, colCyan)
	fb.DrawText(44, 23, fmt.Sprintf("L%.2f", m.Load1), 1, colMuted)
	fb.DrawTextRight(156, 17, formatPct(m.CPUPct), 2, colText)
	fb.DrawProgressBar(4, 34, 152, 9, m.CPUPct, colBarBG, cpuCol, colBarTick)

	// MEM block (y=49..76)
	memCol := statusColor(m.MemPct)
	fb.DrawText(4, 49, "MEM", 2, colPurple)
	memSub := fmt.Sprintf("%.1f/%.0fG", m.MemUsedGB, m.MemTotGB)
	if len(memSub) > 8 {
		memSub = fmt.Sprintf("%.0f/%.0fG", m.MemUsedGB, m.MemTotGB)
	}
	fb.DrawText(44, 55, memSub, 1, colMuted)
	fb.DrawTextRight(156, 49, formatPct(m.MemPct), 2, colText)
	fb.DrawProgressBar(4, 66, 152, 9, m.MemPct, colBarBG, memCol, colBarTick)
}

func renderPage2(fb *Framebuffer, m Metrics) {
	title := m.IPAddr
	if title == "" {
		title = m.Hostname
	}
	if len(title) > 15 {
		title = title[:15]
	}
	fb.DrawText(4, 3, title, 1, colCyan)
	fb.DrawText(104, 3, "2/2", 1, colMuted)
	fb.DrawTextRight(156, 3, m.TimeStr, 1, colText)

	// Row 1 (y=18): UP speed | CPU Temp
	fb.DrawText(4, 18, "UP", 1, colOrange)
	fb.DrawText(22, 18, formatSpeed(m.NetUpBps), 1, colText)
	if m.HasTemp {
		tStr := fmt.Sprintf("%.0fC", m.TempC)
		fb.DrawTextRight(156, 18, tStr, 1, tempColor(m.TempC))
		fb.DrawTextRight(156-fb.TextWidth(tStr, 1)-5, 18, "TMP", 1, colMuted)
	}

	// Row 2 (y=30): DN speed | Uptime
	fb.DrawText(4, 30, "DN", 1, colGreen)
	fb.DrawText(22, 30, formatSpeed(m.NetDnBps), 1, colText)
	uStr := formatUptime(m.UptimeSec)
	fb.DrawTextRight(156, 30, uStr, 1, colText)
	fb.DrawTextRight(156-fb.TextWidth(uStr, 1)-5, 30, "UPT", 1, colMuted)

	// Subtle divider
	fb.FillRect(4, 41, 152, 1, colDivider)

	// DISK block (y=46..75)
	dskCol := statusColor(m.DiskPct)
	fb.DrawText(4, 46, "DSK", 2, colCyan)
	freeStr := fmt.Sprintf("%.0fG free", m.DiskAvail)
	if len(freeStr) > 9 {
		freeStr = fmt.Sprintf("%.0fG", m.DiskAvail)
	}
	fb.DrawText(44, 52, freeStr, 1, colMuted)
	fb.DrawTextRight(156, 46, fmt.Sprintf("%.0f%%", m.DiskPct), 2, colText)
	fb.DrawProgressBar(4, 64, 152, 9, m.DiskPct, colBarBG, dskCol, colBarTick)
}
