// Package hostinfo reads the small set of host metrics the dashboard strip
// shows, straight from /proc — no exporters, no polling daemon.
package hostinfo

import (
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Metrics is a point-in-time snapshot of host health.
type Metrics struct {
	Hostname       string  `json:"hostname"`
	Kernel         string  `json:"kernel"`
	Load1          float64 `json:"load1"`
	Cores          int     `json:"cores"`
	CPUPct         int     `json:"cpuPct"` // -1 until two samples exist
	MemTotalKB     int64   `json:"memTotalKb"`
	MemAvailKB     int64   `json:"memAvailKb"`
	UptimeSeconds  int64   `json:"uptimeSeconds"`
	DiskTotalBytes int64   `json:"diskTotalBytes"`
	DiskAvailBytes int64   `json:"diskAvailBytes"`
	NetRxBytesSec  float64 `json:"netRxBytesSec"` // -1 until two samples exist
	NetTxBytesSec  float64 `json:"netTxBytesSec"` // -1 until two samples exist
}

// CPU utilization needs two /proc/stat samples; keep the previous one
// between requests.
var (
	cpuMu      sync.Mutex
	prevIdle   uint64
	prevTotal  uint64
	prevCPUAt  time.Time
	lastCPUPct = -1
)

// Network throughput also needs two samples.
var (
	netMu     sync.Mutex
	prevNetRx uint64
	prevNetTx uint64
	prevNetAt time.Time
	lastNetRx = -1.0
	lastNetTx = -1.0
)

func cpuPercent() int {
	b, err := os.ReadFile("/proc/stat")
	if err != nil {
		return -1
	}
	line, _, _ := strings.Cut(string(b), "\n")
	idle, total, ok := parseCPUStat(line)
	if !ok {
		return -1
	}
	cpuMu.Lock()
	defer cpuMu.Unlock()
	now := time.Now()
	if !prevCPUAt.IsZero() && now.Sub(prevCPUAt) < 500*time.Millisecond {
		return lastCPUPct
	}
	dIdle, dTotal := idle-prevIdle, total-prevTotal
	first := prevTotal == 0
	prevIdle, prevTotal, prevCPUAt = idle, total, now
	if first || dTotal == 0 || dIdle > dTotal {
		return lastCPUPct
	}
	lastCPUPct = int(100 * (dTotal - dIdle) / dTotal)
	return lastCPUPct
}

// fsBytes derives total and available bytes from statfs counts.
func fsBytes(blocks, avail, bsize uint64) (total, availBytes uint64) {
	return blocks * bsize, avail * bsize
}

func diskBytes() (total, avail int64) {
	var st syscall.Statfs_t
	if err := syscall.Statfs("/", &st); err != nil {
		return 0, 0
	}
	totalU, availU := fsBytes(st.Blocks, st.Bavail, uint64(st.Bsize))
	return int64(totalU), int64(availU)
}

// parseNetDev aggregates rx/tx bytes for non-loopback interfaces from
// /proc/net/dev content. It skips the two header lines and the "lo"
// interface. Strict: any non-numeric field or zero interfaces yields ok=false.
func parseNetDev(content string) (rx, tx uint64, ok bool) {
	lines := strings.Split(content, "\n")
	if len(lines) < 3 {
		return 0, 0, false
	}
	parsed := 0
	for _, line := range lines[2:] {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		iface, rest, hasColon := strings.Cut(line, ":")
		if !hasColon {
			return 0, 0, false
		}
		iface = strings.TrimSpace(iface)
		if iface == "lo" || iface == "" {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) < 16 {
			return 0, 0, false
		}
		rxv, err1 := strconv.ParseUint(fields[0], 10, 64)
		txv, err2 := strconv.ParseUint(fields[8], 10, 64)
		if err1 != nil || err2 != nil {
			return 0, 0, false
		}
		rx += rxv
		tx += txv
		// Also validate remaining fields are numeric for strictness.
		for _, f := range fields {
			if _, err := strconv.ParseUint(f, 10, 64); err != nil {
				return 0, 0, false
			}
		}
		parsed++
	}
	if parsed == 0 {
		return 0, 0, false
	}
	return rx, tx, true
}

func netRates() (rxSec, txSec float64) {
	b, err := os.ReadFile("/proc/net/dev")
	if err != nil {
		return -1, -1
	}
	rx, tx, ok := parseNetDev(string(b))
	if !ok {
		return -1, -1
	}
	netMu.Lock()
	defer netMu.Unlock()
	now := time.Now()
	if prevNetAt.IsZero() {
		prevNetRx, prevNetTx, prevNetAt = rx, tx, now
		return -1, -1
	}
	if now.Sub(prevNetAt) < 500*time.Millisecond {
		return lastNetRx, lastNetTx
	}
	elapsed := now.Sub(prevNetAt).Seconds()
	if elapsed <= 0 {
		return lastNetRx, lastNetTx
	}
	drx := float64(rx) - float64(prevNetRx)
	dtx := float64(tx) - float64(prevNetTx)
	// Counter may have wrapped or reset; treat negative delta as unknown.
	if drx < 0 || dtx < 0 {
		prevNetRx, prevNetTx, prevNetAt = rx, tx, now
		lastNetRx, lastNetTx = -1, -1
		return -1, -1
	}
	rxSec = drx / elapsed
	txSec = dtx / elapsed
	prevNetRx, prevNetTx, prevNetAt = rx, tx, now
	lastNetRx, lastNetTx = rxSec, txSec
	return rxSec, txSec
}

// parseCPUStat reads the aggregate "cpu ..." line: idle is idle+iowait,
// total is the sum of all fields.
func parseCPUStat(line string) (idle, total uint64, ok bool) {
	fields := strings.Fields(line)
	if len(fields) < 5 || fields[0] != "cpu" {
		return 0, 0, false
	}
	for i, f := range fields[1:] {
		n, err := strconv.ParseUint(f, 10, 64)
		if err != nil {
			return 0, 0, false
		}
		total += n
		if i == 3 || i == 4 { // idle, iowait
			idle += n
		}
	}
	return idle, total, true
}

// Read gathers metrics; fields it cannot read are left zero rather than
// failing the whole snapshot.
func Read() Metrics {
	var m Metrics
	m.Hostname, _ = os.Hostname()
	m.Cores = runtime.NumCPU()
	m.CPUPct = cpuPercent()
	m.DiskTotalBytes, m.DiskAvailBytes = diskBytes()
	m.NetRxBytesSec, m.NetTxBytesSec = netRates()
	if b, err := os.ReadFile("/proc/sys/kernel/osrelease"); err == nil {
		m.Kernel = strings.TrimSpace(string(b))
	}
	if b, err := os.ReadFile("/proc/loadavg"); err == nil {
		if fields := strings.Fields(string(b)); len(fields) > 0 {
			m.Load1, _ = strconv.ParseFloat(fields[0], 64)
		}
	}
	if b, err := os.ReadFile("/proc/uptime"); err == nil {
		if fields := strings.Fields(string(b)); len(fields) > 0 {
			f, _ := strconv.ParseFloat(fields[0], 64)
			m.UptimeSeconds = int64(f)
		}
	}
	if b, err := os.ReadFile("/proc/meminfo"); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			k, v, ok := strings.Cut(line, ":")
			if !ok {
				continue
			}
			fields := strings.Fields(v)
			if len(fields) == 0 {
				continue
			}
			n, _ := strconv.ParseInt(fields[0], 10, 64)
			switch k {
			case "MemTotal":
				m.MemTotalKB = n
			case "MemAvailable":
				m.MemAvailKB = n
			}
		}
	}
	return m
}
