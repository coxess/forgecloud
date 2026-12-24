package metrics

import (
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const meminfo = `MemTotal:        8000000 kB
MemFree:          500000 kB
MemAvailable:    6000000 kB
SwapTotal:       4000000 kB
`

// procFixture is a fake /proc with the given stat line.
func procFixture(t *testing.T, stat string) string {
	t.Helper()
	dir := t.TempDir()
	write(t, filepath.Join(dir, "stat"), stat+"\ncpu0 1 2 3 4\n")
	write(t, filepath.Join(dir, "meminfo"), meminfo)
	write(t, filepath.Join(dir, "sys", "kernel", "osrelease"), "6.8.0-45-generic\n")
	return dir
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSample(t *testing.T) {
	// user nice system idle iowait irq softirq steal guest guest_nice
	proc := procFixture(t, "cpu  100 0 100 700 100 0 0 0 0 0")
	sampler := New(proc, t.TempDir())
	// 100 more ticks: 30 busy, 60 idle and 10 waiting. Guest time is already
	// part of user time.
	write(t, filepath.Join(proc, "stat"), "cpu  120 0 110 760 110 0 0 0 50 0\n")
	m, err := sampler.Sample()
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(m.GetCpuPercent()-30) > 1e-9 {
		t.Errorf("CPU %v, want 30", m.GetCpuPercent())
	}
	if m.GetMemoryTotalBytes() != 8000000*1024 || m.GetMemoryUsedBytes() != 2000000*1024 {
		t.Errorf("memory %d of %d", m.GetMemoryUsedBytes(), m.GetMemoryTotalBytes())
	}
	if m.GetDiskTotalBytes() == 0 || m.GetDiskUsedBytes() > m.GetDiskTotalBytes() {
		t.Errorf("disk %d of %d", m.GetDiskUsedBytes(), m.GetDiskTotalBytes())
	}

	// No time passed: the last value stands.
	m, err = sampler.Sample()
	if err != nil || math.Abs(m.GetCpuPercent()-30) > 1e-9 {
		t.Errorf("CPU %v, %v", m.GetCpuPercent(), err)
	}
	// iowait stepped back more than the busy time grew.
	write(t, filepath.Join(proc, "stat"), "cpu  121 0 110 800 60 0 0 0 0 0\n")
	m, err = sampler.Sample()
	if err != nil || m.GetCpuPercent() < 0 || m.GetCpuPercent() > 100 {
		t.Errorf("CPU %v, %v", m.GetCpuPercent(), err)
	}
}

func TestSampleWithoutAFirstReading(t *testing.T) {
	proc := t.TempDir()
	sampler := New(proc, proc)
	write(t, filepath.Join(proc, "stat"), "cpu 25 0 0 75\n")
	write(t, filepath.Join(proc, "meminfo"), meminfo)
	m, err := sampler.Sample()
	if err != nil || m.GetCpuPercent() != 25 {
		t.Errorf("CPU %v, %v", m.GetCpuPercent(), err)
	}
}

func TestSampleReturnsWhatItCanRead(t *testing.T) {
	proc := procFixture(t, "cpu  1 1 1 1")
	sampler := New(proc, filepath.Join(proc, "missing"))
	write(t, filepath.Join(proc, "stat"), "nonsense\n")
	m, err := sampler.Sample()
	if err == nil || !strings.Contains(err.Error(), "CPU") || !strings.Contains(err.Error(), "disk") ||
		strings.Contains(err.Error(), "memory") {
		t.Errorf("err = %v", err)
	}
	if m.GetMemoryTotalBytes() == 0 {
		t.Error("memory was not reported")
	}
}

func TestUnexpectedFormats(t *testing.T) {
	tests := map[string]struct{ file, content string }{
		"stat too short":            {"stat", "cpu 1 2 3\n"},
		"stat without cpu":          {"stat", "intr 1 2 3 4 5\n"},
		"stat not a number":         {"stat", "cpu 1 2 three 4\n"},
		"meminfo not a number":      {"meminfo", "MemTotal: x kB\nMemAvailable: 1 kB\n"},
		"meminfo without available": {"meminfo", "MemTotal: 1 kB\nshort\n"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			proc := procFixture(t, "cpu  1 1 1 1")
			sampler := New(proc, proc)
			write(t, filepath.Join(proc, tt.file), tt.content)
			if _, err := sampler.Sample(); err == nil {
				t.Error("no error")
			}
		})
	}
}

func TestHostInfo(t *testing.T) {
	proc := procFixture(t, "cpu  1 1 1 1")
	release := filepath.Join(proc, "os-release")
	write(t, release, "NAME=\"Ubuntu\"\nID=ubuntu\nVERSION_ID=\"24.04\"\nPRETTY_NAME=\"Ubuntu 24.04.3 LTS\"\n")
	info := HostInfo(proc, release)
	hostname, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	if info.GetOs() != "Ubuntu 24.04.3 LTS" || info.GetKernel() != "6.8.0-45-generic" || info.GetHostname() != hostname ||
		info.GetArch() != runtime.GOARCH || info.GetCpuCount() == 0 {
		t.Errorf("info %v", info)
	}
	write(t, release, "ID=debian\nVERSION_ID=13\n")
	if got := HostInfo(proc, release).GetOs(); got != "debian 13" {
		t.Errorf("os %q", got)
	}
	if info := HostInfo(t.TempDir(), "/nonexistent"); info.GetOs() != "" || info.GetKernel() != "" {
		t.Errorf("info %v", info)
	}
}

// This machine's /proc is read for real where the system allows it. Android
// hides /proc/stat from programs.
func TestSampleThisMachine(t *testing.T) {
	sampler := New("/proc", t.TempDir())
	m, err := sampler.Sample()
	if err != nil {
		t.Skipf("this system does not allow reading: %v", err)
	}
	if m.GetMemoryTotalBytes() == 0 || m.GetMemoryUsedBytes() > m.GetMemoryTotalBytes() {
		t.Errorf("memory %d of %d", m.GetMemoryUsedBytes(), m.GetMemoryTotalBytes())
	}
	t.Logf("%v", m)
}
