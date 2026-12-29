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

	minAgentMB   = 600
	headroomMB   = 400
	firstAgentMB = 1200

	// Heavy commands (S30).
	coresPerHeavyJob = 4
	maxHeavyJobs     = 4
	settledSeconds   = 10       // until then nobody knows what a job takes
	minJobMB         = 2 * 1024 // the least a new job is expected to take
	minJobCores      = 2.0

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
	diskSwapMBs              float64 // being written now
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
	s.diskSwapMBs = r.diskSwapRate()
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
	add(s.diskSwapMBs > swapBrakeMBs, "escribiendo en el swap de disco a %.0f MB/s", s.diskSwapMBs)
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

// heavyMax is how many heavy commands may run at once: as configured, or else
// as the cores allow, if what each one takes leaves room.
func heavyMax(s snapshot, cfg config) int {
	if cfg.HeavySlots > 0 {
		return cfg.HeavySlots
	}
	return min(max(s.cores/coresPerHeavyJob, 1), maxHeavyJobs)
}

// heavyLoad is what already holds a heavy turn.
type heavyLoad struct {
	running, waiting int       // jobs, and approvals that nothing has started
	ahead            int       // calls that wait and came first
	youngest         float64   // seconds the newest job of unknown cost has been running
	use              []jobUse  // what the jobs take; nil if not measured
	coming           int       // MB that jobs just started are still expected to take
	next             *estimate // what the new command took before; nil if unknown
}

// heavyVerdict says whether one more heavy command may start, and why.
// unmeasured: every other condition holds, so the jobs have to be measured.
func heavyVerdict(s snapshot, cfg config, load heavyLoad) (allowed bool, reason string, unmeasured bool) {
	used, limit := load.running+load.waiting, heavyMax(s, cfg)
	no := func(format string, values ...any) (bool, string, bool) {
		return false, fmt.Sprintf(format, values...), false
	}
	switch {
	case used == 0: // whoever waits: an idle machine never turns work away
		return true, "hay turno", false
	case load.ahead > 0:
		return no("hay %d pedido(s) pesado(s) antes en la cola", load.ahead)
	case cfg.HeavySlots > 0 && used < limit:
		return true, "hay turno", false
	case cfg.HeavySlots > 0:
		return no("no hay turno libre: %d comando(s) pesado(s) en marcha y cupo para %d", used, limit)
	case load.waiting > 0:
		return no("hay %d comando(s) pesado(s) con permiso que aún no empieza(n)", load.waiting)
	case load.youngest < settledSeconds:
		return no("un trabajo pesado lleva %d s y hasta los %d s no se sabe lo que gasta", int(load.youngest), settledSeconds)
	case load.running >= limit:
		return no("ya hay %d en marcha, el máximo para %d núcleos", load.running, s.cores)
	}
	if found := brakes(s); len(found) > 0 {
		return no("%s", join(found))
	}
	free, need, cores := s.effectiveMB-s.reserveMB-load.coming, minJobMB, 0.0
	for _, job := range load.use {
		need = max(need, job.MemoryMB*6/5)
		cores += job.Cores
	}
	if n := load.next; n != nil && n.thin {
		need = max(need, n.memoryMB)
	} else if n != nil {
		need = n.memoryMB
	}
	if free < need {
		return no("memoria: quedan %s libres sobre la reserva y otro trabajo puede pedir %s", gigabytes(max(free, 0)), gigabytes(need))
	}
	if load.use == nil {
		return false, "falta medir lo que gastan los trabajos en marcha", true
	}
	more := max(cores, minJobCores)
	if n := load.next; n != nil && n.thin {
		more = max(more, n.cores)
	} else if n != nil {
		more = n.cores
	}
	if cores+more > float64(s.cores) {
		return no("CPU: lo que está en marcha usa %.1f núcleos y otro puede pedir %.1f, pero hay %d", cores, more, s.cores)
	}
	return true, "hay turno: queda memoria y CPU para otro", false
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
