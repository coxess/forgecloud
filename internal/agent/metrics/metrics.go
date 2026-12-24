// Package metrics reads the host facts and resource use the agent reports.
package metrics

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"

	agentv1 "github.com/coxess/forgecloud/internal/gen/agentv1"
)

// Sampler reads CPU, memory and disk use.
type Sampler struct {
	proc, disk string

	mu      sync.Mutex
	last    cpuTimes
	percent float64
}

// cpuTimes are ticks summed over all processors since boot.
type cpuTimes struct{ total, idle uint64 }

// New returns a sampler reading procDir, normally /proc, and the filesystem
// that holds diskPath. CPU use covers the time since the previous sample, and
// for the first one the time since New.
func New(procDir, diskPath string) *Sampler {
	s := &Sampler{proc: procDir, disk: diskPath}
	// Without a first reading, the first sample is the average since boot.
	s.last, _ = readCPU(procDir)
	return s
}

// Sample returns what could be read. The error names what could not.
func (s *Sampler) Sample() (*agentv1.HostMetrics, error) {
	m := &agentv1.HostMetrics{}
	var errs []error
	if percent, err := s.cpu(); err != nil {
		errs = append(errs, fmt.Errorf("read CPU use: %w", err))
	} else {
		m.CpuPercent = percent
	}
	if total, available, err := readMemory(s.proc); err != nil {
		errs = append(errs, fmt.Errorf("read memory use: %w", err))
	} else {
		m.MemoryTotalBytes, m.MemoryUsedBytes = total, total-min(available, total)
	}
	if used, total, err := diskUsage(s.disk); err != nil {
		errs = append(errs, fmt.Errorf("read disk use: %w", err))
	} else {
		m.DiskUsedBytes, m.DiskTotalBytes = used, total
	}
	return m, errors.Join(errs...)
}

// cpu is the share of time the processors were busy, from 0 to 100.
func (s *Sampler) cpu() (float64, error) {
	now, err := readCPU(s.proc)
	if err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// Signed, because the kernel's iowait count may step backwards.
	total := int64(now.total - s.last.total)
	idle := int64(now.idle - s.last.idle)
	if total > 0 {
		s.percent = min(max(100*float64(total-idle)/float64(total), 0), 100)
	}
	s.last = now
	return s.percent, nil
}

func readCPU(procDir string) (cpuTimes, error) {
	data, err := os.ReadFile(filepath.Join(procDir, "stat"))
	if err != nil {
		return cpuTimes{}, err
	}
	line, _, _ := strings.Cut(string(data), "\n")
	fields := strings.Fields(line)
	if len(fields) < 5 || fields[0] != "cpu" {
		return cpuTimes{}, errors.New("unexpected format of stat")
	}
	var t cpuTimes
	// user nice system idle iowait irq softirq steal. The guest columns that
	// follow are already counted in user and nice.
	for i, field := range fields[1:min(len(fields), 9)] {
		ticks, err := strconv.ParseUint(field, 10, 64)
		if err != nil {
			return cpuTimes{}, errors.New("unexpected format of stat")
		}
		t.total += ticks
		if i == 3 || i == 4 {
			t.idle += ticks
		}
	}
	return t, nil
}

// readMemory returns MemTotal and MemAvailable in bytes.
func readMemory(procDir string) (total, available uint64, err error) {
	data, err := os.ReadFile(filepath.Join(procDir, "meminfo"))
	if err != nil {
		return 0, 0, err
	}
	want := map[string]*uint64{"MemTotal:": &total, "MemAvailable:": &available}
	lines := bufio.NewScanner(bytes.NewReader(data))
	for lines.Scan() {
		fields := strings.Fields(lines.Text())
		if len(fields) < 2 {
			continue
		}
		if value, ok := want[fields[0]]; ok {
			kib, err := strconv.ParseUint(fields[1], 10, 54)
			if err != nil {
				return 0, 0, errors.New("unexpected format of meminfo")
			}
			*value = kib << 10
			delete(want, fields[0])
		}
	}
	if len(want) > 0 {
		return 0, 0, errors.New("meminfo lacks MemTotal or MemAvailable")
	}
	return total, available, nil
}

// HostInfo describes this host for enrolment and Hello. What cannot be read
// stays empty.
func HostInfo(procDir, osReleasePath string) *agentv1.AgentInfo {
	info := &agentv1.AgentInfo{Arch: runtime.GOARCH, CpuCount: uint32(runtime.NumCPU()), Os: osName(osReleasePath)}
	info.Hostname, _ = os.Hostname()
	if data, err := os.ReadFile(filepath.Join(procDir, "sys", "kernel", "osrelease")); err == nil {
		info.Kernel = strings.TrimSpace(string(data))
	}
	return info
}

// osName is PRETTY_NAME of os-release, or ID and VERSION_ID.
func osName(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	values := map[string]string{}
	for line := range strings.Lines(string(data)) {
		if key, value, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			values[key] = strings.Trim(value, `"'`)
		}
	}
	if name := values["PRETTY_NAME"]; name != "" {
		return name
	}
	return strings.TrimSpace(values["ID"] + " " + values["VERSION_ID"])
}
