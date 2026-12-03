package main

import (
	"encoding/json"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"github.com/JIRAYUTRPY/MineCManager/internal/agentproto"
)

var procRoot = "/proc"

func arch() string {
	return map[string]string{"amd64": "x86_64", "arm64": "aarch64"}[runtime.GOARCH]
}

type cpuSampler struct{ total, idle uint64 }

func newCPUSampler() *cpuSampler { s := &cpuSampler{}; s.sample(); return s }

// sample returns the busy percentage since the previous sample.
func (s *cpuSampler) sample() float64 {
	b, err := os.ReadFile(filepath.Join(procRoot, "stat"))
	if err != nil {
		return 0
	}
	fields := strings.Fields(strings.SplitN(string(b), "\n", 2)[0])
	var total, idle uint64
	for i, f := range fields[1:] {
		if i >= 8 {
			break
		}
		n, _ := strconv.ParseUint(f, 10, 64)
		total += n
		if i == 3 || i == 4 {
			idle += n
		}
	}
	dt, di := total-s.total, idle-s.idle
	s.total, s.idle = total, idle
	if dt == 0 {
		return 0
	}
	return math.Round(1000*(1-float64(di)/float64(dt))) / 10
}

func meminfo() (total, available uint64) {
	b, _ := os.ReadFile(filepath.Join(procRoot, "meminfo"))
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		n, _ := strconv.ParseUint(f[1], 10, 64)
		switch f[0] {
		case "MemTotal:":
			total = n * 1024
		case "MemAvailable:":
			available = n * 1024
		}
	}
	return
}

func firstFloat(path string) float64 {
	b, _ := os.ReadFile(path)
	f := strings.Fields(string(b))
	if len(f) == 0 {
		return 0
	}
	v, _ := strconv.ParseFloat(f[0], 64)
	return v
}

func collectMetrics(cpu *cpuSampler) agentproto.Metrics {
	m := agentproto.Metrics{Arch: arch(), CPUCount: runtime.NumCPU(), CPUPercent: cpu.sample()}
	m.RAMTotal, m.RAMAvailable = meminfo()
	var fs syscall.Statfs_t
	if syscall.Statfs("/", &fs) == nil {
		m.DiskTotal, m.DiskFree = fs.Blocks*uint64(fs.Bsize), fs.Bavail*uint64(fs.Bsize)
	}
	m.UptimeSeconds = firstFloat(filepath.Join(procRoot, "uptime"))
	m.Load1 = firstFloat(filepath.Join(procRoot, "loadavg"))
	if b, err := os.ReadFile("/etc/os-release"); err == nil {
		m.OS = string(b)
	}
	return m
}

// roundMetrics drops sub-second noise so "changed" means something a person would see.
func roundMetrics(m agentproto.Metrics) agentproto.Metrics {
	m.UptimeSeconds = math.Floor(m.UptimeSeconds / 60)
	m.RAMAvailable /= 16 << 20
	m.DiskFree /= 256 << 20
	m.Load1 = math.Round(m.Load1*10) / 10
	return m
}

// collectServers reads Fleet deploy records and asks systemd for every unit in one call.
func collectServers() []agentproto.Server {
	paths, _ := filepath.Glob(filepath.Join(fleetState, "servers", "*.json"))
	sort.Strings(paths)
	out := []agentproto.Server{}
	units := []string{}
	for _, p := range paths {
		var s agentproto.Server
		b, err := os.ReadFile(p)
		if err != nil || json.Unmarshal(b, &s) != nil || !serverID.MatchString(s.Server) {
			continue
		}
		out = append(out, s)
		units = append(units, "mcm-"+s.Server+".service")
	}
	if len(units) == 0 {
		return out
	}
	// is-active prints one state per unit, in order, and exits non-zero when any is inactive.
	b, _ := exec.Command("systemctl", append([]string{"is-active"}, units...)...).Output()
	states := strings.Split(strings.TrimSpace(string(b)), "\n")
	for i := range out {
		if i < len(states) {
			out[i].UnitState = strings.TrimSpace(states[i])
		}
		out[i].Active = out[i].UnitState == "active"
	}
	return out
}
