package host

import (
	"context"
	"math"
	"testing"
)

// Fixtures are real output captured from macOS on an M4 Max.

const topOut = `Processes: 700 total, 4 running
CPU usage: 8.34% user, 6.64% sys, 85.0% idle
PhysMem: 126G used (5362M wired, 2089M compressor), 784M unused.
Processes: 700 total, 3 running
CPU usage: 9.97% user, 2.76% sys, 87.25% idle
PhysMem: 126G used (5230M wired, 2089M compressor), 848M unused.
`

const vmOut = `Mach Virtual Memory Statistics: (page size of 16384 bytes)
Pages free:                                    31143.
Pages active:                                3910687.
Pages inactive:                              3904710.
Pages speculative:                             24143.
Pages wired down:                             334716.
Pages purgeable:                               27007.
Pages occupied by compressor:                 133675.
`

const ioregOut = `"PerformanceStatistics" = {"In use system memory (driver)"=0,"Alloc system memory"=97812250624,"Tiler Utilization %"=3,"recoveryCount"=0,"Renderer Utilization %"=4,"Device Utilization %"=37,"SplitSceneCount"=0}`

func TestParseTopCPUUsesLastSample(t *testing.T) {
	got, ok := ParseTopCPU(topOut)
	if !ok || math.Abs(got-12.75) > 1e-9 {
		t.Fatalf("want 12.75 from the last sample, got %v ok=%v", got, ok)
	}
}

func TestParseTopCPUCommaDecimal(t *testing.T) {
	got, ok := ParseTopCPU("CPU usage: 8,34% user, 6,64% sys, 85,0% idle")
	if !ok || math.Abs(got-15) > 1e-9 {
		t.Fatalf("a comma-decimal locale must still parse, got %v ok=%v", got, ok)
	}
}

func TestParseTopCPUGarbage(t *testing.T) {
	for _, in := range []string{"", "no cpu here", "CPU usage: broken"} {
		if _, ok := ParseTopCPU(in); ok {
			t.Errorf("%q should not parse", in)
		}
	}
}

func TestParseVMStatCountsActiveWiredCompressed(t *testing.T) {
	got, ok := ParseVMStat(vmOut)
	want := int64(3910687+334716+133675) * 16384
	if !ok || got != want {
		t.Fatalf("want %d, got %d ok=%v", want, got, ok)
	}
	if _, ok := ParseVMStat("Pages active: 1."); ok {
		t.Error("output without a page size must not parse")
	}
}

func TestParseGPU(t *testing.T) {
	got, ok := ParseGPU(ioregOut)
	if !ok || got != 37 {
		t.Fatalf("want 37, got %v ok=%v", got, ok)
	}
	if _, ok := ParseGPU("nothing"); ok {
		t.Error("missing field must not parse")
	}
}

func TestParseThermal(t *testing.T) {
	cases := map[string]string{
		"Note: No thermal warning level has been recorded\nNote: No performance warning level has been recorded": "nominal",
		"CPU_Scheduler_Limit = 100\nCPU_Speed_Limit = 100":                                                       "nominal",
		"CPU_Scheduler_Limit = 100\nCPU_Speed_Limit = 70":                                                        "warning",
		"Thermal warning level: 2":                                                                               "warning",
		"something else entirely":                                                                                "",
		"":                                                                                                       "",
	}
	for in, want := range cases {
		if got := ParseThermal(in); got != want {
			t.Errorf("ParseThermal(%q) = %q, want %q", in, got, want)
		}
	}
}

// Sample must never panic or hang, and must mark whatever it could not read as
// unknown. This hits the real tools, so it only checks sane ranges.
func TestSampleRealHost(t *testing.T) {
	if testing.Short() {
		t.Skip("shells out to top, which takes about a second")
	}
	s := Sample(context.Background(), Exec, "/")
	if s.CPUPct > 100 || s.GPUPct > 100 {
		t.Errorf("percentages out of range: %+v", s)
	}
	if s.DiskTotal <= 0 || s.DiskUsed < 0 || s.DiskUsed > s.DiskTotal {
		t.Errorf("disk reading is not sane: %+v", s)
	}
	if s.MemUsed > s.MemTotal && s.MemTotal > 0 {
		t.Errorf("used memory exceeds total: %+v", s)
	}
}
