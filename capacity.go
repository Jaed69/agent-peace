package main

// The rules: every limit comes from the machine and its state right now.
// Memory is in MiB.

import (
	"fmt"
	"math"
	"strings"
)

const (
	mib = 1 << 20

	minReserveMB = 2 * 1024
	maxReserveMB = 8 * 1024

	minAgentMB    = 600
	headroomMB    = 400
	firstAgentMB  = 1200
	heavyMemoryMB = 6 * 1024
	heavyCores    = 8
	maxHeavySlots = 4

	// Pressure brakes: % of time waiting over the last 10 s, °C and % of battery.
	memoryBrake      = 10.0
	ioBrake          = 40.0
	cpuBrake         = 60.0
	temperatureBrake = 90
	batteryBrake     = 15
	neverBelowFree   = 8 // % of RAM: under this not even the first subagent starts
)

// snapshot is one look at the machine.
type snapshot struct {
	totalMB, availableMB, reserveMB, zramGainMB, effectiveMB, cores int

	zramRatio                float64
	swap                     swapInfo
	memoryPSI, ioPSI, cpuPSI float64
	temperature              *int
	battery                  *batteryInfo
}

// reserveMB is what is left for the system: a quarter of the RAM, between 2 and
// 8 GB, and never more than 30 % on machines under 8 GB.
func reserveMB(totalMB int, cfg config) int {
	if cfg.ReserveMB > 0 {
		return cfg.ReserveMB
	}
	reserve := min(max(totalMB/4, minReserveMB), maxReserveMB)
	if totalMB < 8*1024 {
		reserve = min(reserve, totalMB*30/100)
	}
	return reserve
}

// zramRatio is how much zram really compresses, once it holds enough to tell.
func zramRatio(s swapInfo) float64 {
	ratio := 2.5
	if s.storedBytes >= 256*mib && s.compressedBytes > 0 {
		ratio = float64(s.storedBytes) / float64(s.compressedBytes)
	}
	return min(max(ratio, 1.5), 4)
}

// zramGainMB is the memory that compressing into the free zram would give back.
// Disk swap is never capacity, only a safety net.
func zramGainMB(availableKB int64, s swapInfo) int {
	movable := min(s.zramFreeKB, availableKB/2)
	return int(float64(movable) / 1024 * (1 - 1/zramRatio(s)))
}

func measure(r *reader, cfg config) snapshot {
	totalKB, availableKB := r.memory()
	s := snapshot{totalMB: int(totalKB / 1024), availableMB: int(availableKB / 1024), cores: r.cores(), swap: r.swap()}
	s.reserveMB = reserveMB(s.totalMB, cfg)
	s.zramRatio = zramRatio(s.swap)
	s.zramGainMB = zramGainMB(availableKB, s.swap)
	s.effectiveMB = s.availableMB + s.zramGainMB
	s.memoryPSI, s.ioPSI, s.cpuPSI = r.pressure("memory"), r.pressure("io"), r.pressure("cpu")
	s.temperature, s.battery = r.cpuTemperature(), r.battery()
	return s
}

func agentCostMB(meanTreeMB, running int) int {
	if running == 0 {
		return firstAgentMB
	}
	return max(meanTreeMB, minAgentMB) + headroomMB
}

func agentCap(s snapshot, cfg config) int { return min(cfg.MaxAgents, max(2, s.cores/2)) }

// agentLimit is for the whole machine: the running ones plus those that fit.
func agentLimit(s snapshot, cfg config, running, costMB int) int {
	fit := int(math.Floor(float64(s.effectiveMB-s.reserveMB) / float64(costMB)))
	return min(max(running+fit, 1), agentCap(s, cfg))
}

func brakes(s snapshot) []string {
	var found []string
	add := func(holds bool, format string, values ...any) {
		if holds {
			found = append(found, fmt.Sprintf(format, values...))
		}
	}
	add(s.memoryPSI > memoryBrake, "presión de memoria alta (%.0f %%)", s.memoryPSI)
	add(s.ioPSI > ioBrake, "disco saturado (%.0f %%)", s.ioPSI)
	add(s.cpuPSI > cpuBrake, "CPU saturada (%.0f %%)", s.cpuPSI)
	if s.temperature != nil {
		add(*s.temperature >= temperatureBrake, "temperatura de la CPU alta (%d °C)", *s.temperature)
	}
	if s.battery != nil {
		add(s.battery.Discharging && s.battery.Percent < batteryBrake, "batería baja (%d %%)", s.battery.Percent)
	}
	return found
}

// agentVerdict says whether one more subagent may start, and why. used counts
// the running ones and the approvals not yet started.
func agentVerdict(s snapshot, cfg config, used, limit, costMB int) (bool, string) {
	if s.totalMB == 0 {
		return true, "no puedo leer la memoria; no freno nada"
	}
	if used == 0 {
		// Work must never deadlock: the first one only needs some free memory.
		if s.availableMB*100 < s.totalMB*neverBelowFree {
			return false, fmt.Sprintf("casi no queda memoria libre (menos del %d %%)", neverBelowFree)
		}
		return true, "no hay ninguno corriendo"
	}
	if found := brakes(s); len(found) > 0 {
		return false, join(found)
	}
	if used < limit {
		return true, "hay cupo"
	}
	if limit >= agentCap(s, cfg) {
		return false, fmt.Sprintf("es el máximo para esta máquina (%d)", limit)
	}
	return false, fmt.Sprintf("no alcanza la memoria: %s libres efectivos, %s reservados y unos %s por subagente",
		gigabytes(s.effectiveMB), gigabytes(s.reserveMB), gigabytes(costMB))
}

func heavySlots(s snapshot, cfg config) int {
	if cfg.HeavySlots > 0 {
		return cfg.HeavySlots
	}
	return min(max(min((s.totalMB-s.reserveMB)/heavyMemoryMB, s.cores/heavyCores), 1), maxHeavySlots)
}

func heavyVerdict(used, slots int) (bool, string) {
	if used < slots {
		return true, "hay turno"
	}
	return false, fmt.Sprintf("no hay turno libre: %d comando(s) pesado(s) en marcha y cupo para %d", used, slots)
}

// ceilingMB is the MemoryHigh of the agents: the RAM minus the reserve and what
// cannot be taken from others, between 40 % and 85 % of the RAM.
func ceilingMB(r *reader, cfg config) int {
	totalKB, _ := r.memory()
	total := int(totalKB / 1024)
	ceiling := total - reserveMB(total, cfg) - int(r.swap().zramMemoryBytes/mib)
	for _, slice := range []string{"system.slice", "aforo.slice/aforo-docker.slice"} {
		stat := r.keyed("sys/fs/cgroup/" + slice + "/memory.stat")
		ceiling -= int((stat["anon"] + stat["shmem"]) / mib)
	}
	return min(max(ceiling, total*40/100), total*85/100)
}

func gigabytes(mb int) string { return fmt.Sprintf("%.1f GB", float64(mb)/1024) }

func join(parts []string) string { return strings.Join(parts, "; ") }
