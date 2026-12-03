package host

// Host readings: CPU, GPU, memory, disk and thermal state, read without
// privileges by parsing standard macOS tools. Ported from omlx-manager's
// sysmon; each parser is a pure function tested against captured output.

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Reading is one reading. A field that could not be read is negative (or empty
// for Thermal) so callers can show "n/a" instead of a misleading zero.
type Reading struct {
	At        time.Time
	CPUPct    float64 // 0-100, all cores
	GPUPct    float64 // 0-100, device utilization
	MemUsed   int64   // bytes: active + wired + compressed
	MemTotal  int64
	DiskUsed  int64
	DiskTotal int64
	Thermal   string // "nominal", "warning" or "" when unknown
}

// Sample reads everything it can. diskPath picks the volume to report. It never
// fails as a whole: a tool that is missing or errors just leaves its fields
// unknown.
func Sample(ctx context.Context, r Runner, diskPath string) Reading {
	s := Reading{At: time.Now(), CPUPct: -1, GPUPct: -1, MemUsed: -1, MemTotal: -1, DiskUsed: -1, DiskTotal: -1}

	if out, err := run(ctx, r, "top", "-l", "2", "-n", "0", "-s", "1"); err == nil {
		if v, ok := ParseTopCPU(out); ok {
			s.CPUPct = v
		}
	}
	if out, err := run(ctx, r, "sysctl", "-n", "hw.memsize"); err == nil {
		if n, err := strconv.ParseInt(strings.TrimSpace(out), 10, 64); err == nil {
			s.MemTotal = n
		}
	}
	if out, err := run(ctx, r, "vm_stat"); err == nil {
		if v, ok := ParseVMStat(out); ok {
			s.MemUsed = v
		}
	}
	if out, err := run(ctx, r, "ioreg", "-r", "-d", "1", "-w0", "-c", "IOAccelerator"); err == nil {
		if v, ok := ParseGPU(out); ok {
			s.GPUPct = v
		}
	}
	if out, err := run(ctx, r, "pmset", "-g", "therm"); err == nil {
		s.Thermal = ParseThermal(out)
	}
	s.DiskUsed, s.DiskTotal = Disk(diskPath)
	return s
}

// run executes a tool through r with a deadline, so a hung tool cannot stall
// the sampler. The real runner fixes the C locale, so numbers use '.'.
func run(ctx context.Context, r Runner, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	out, err := r.Output(ctx, name, args...)
	return string(out), err
}

// Disk reports used and total bytes of the volume holding path, or -1, -1.
func Disk(path string) (used, total int64) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return -1, -1
	}
	total = int64(st.Blocks) * int64(st.Bsize)
	free := int64(st.Bavail) * int64(st.Bsize)
	return total - free, total
}

var (
	reTopIdle   = regexp.MustCompile(`([\d.,]+)% idle`)
	rePageSize  = regexp.MustCompile(`page size of (\d+) bytes`)
	reGPUDevice = regexp.MustCompile(`"Device Utilization %"\s*=\s*(\d+)`)
	reCPULimit  = regexp.MustCompile(`CPU_(?:Speed|Scheduler)_Limit\s*=\s*(\d+)`)
)

// ParseTopCPU takes the output of `top -l 2 ...` and returns busy CPU percent
// from the last "CPU usage" line, which covers the sampling interval (the
// first line of a multi-sample run covers time since boot).
func ParseTopCPU(out string) (float64, bool) {
	var line string
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "CPU usage:") {
			line = l
		}
	}
	m := reTopIdle.FindStringSubmatch(line)
	if m == nil {
		return 0, false
	}
	idle, err := strconv.ParseFloat(strings.ReplaceAll(m[1], ",", "."), 64)
	if err != nil || idle < 0 || idle > 100 {
		return 0, false
	}
	return 100 - idle, true
}

// ParseVMStat returns active + wired + compressor pages in bytes. That is
// memory that cannot be handed back without cost; unlike top's "used" it does
// not count reclaimable file cache, which sits near 100% on any busy Mac.
func ParseVMStat(out string) (int64, bool) {
	ps := rePageSize.FindStringSubmatch(out)
	if ps == nil {
		return 0, false
	}
	size, _ := strconv.ParseInt(ps[1], 10, 64)
	pages := map[string]int64{}
	for _, l := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(l, ":")
		if !ok {
			continue
		}
		n, err := strconv.ParseInt(strings.TrimSuffix(strings.TrimSpace(v), "."), 10, 64)
		if err == nil {
			pages[strings.TrimSpace(k)] = n
		}
	}
	active, okA := pages["Pages active"]
	wired, okW := pages["Pages wired down"]
	if !okA || !okW || size <= 0 {
		return 0, false
	}
	return (active + wired + pages["Pages occupied by compressor"]) * size, true
}

// ParseGPU reads the accelerator's "Device Utilization %" from ioreg.
func ParseGPU(out string) (float64, bool) {
	m := reGPUDevice.FindStringSubmatch(out)
	if m == nil {
		return 0, false
	}
	v, err := strconv.ParseFloat(m[1], 64)
	if err != nil || v < 0 || v > 100 {
		return 0, false
	}
	return v, true
}

// ParseThermal maps `pmset -g therm` to "nominal" or "warning". Anything it does
// not recognise is "" (unknown), never a reassuring "nominal".
func ParseThermal(out string) string {
	// A limit under 100 means the OS is throttling the CPU.
	for _, m := range reCPULimit.FindAllStringSubmatch(out, -1) {
		if v, err := strconv.Atoi(m[1]); err == nil && v < 100 {
			return "warning"
		}
	}
	switch {
	case strings.Contains(out, "No thermal warning level has been recorded"):
		return "nominal"
	case strings.Contains(out, "Thermal warning level"):
		return "warning"
	case reCPULimit.MatchString(out):
		return "nominal" // limits reported, none below 100
	}
	return ""
}
