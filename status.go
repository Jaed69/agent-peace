package main

// `agent-peace status`: what the machine can take now, and why.

import (
	"fmt"
	"path"
	"strings"
)

type zramReport struct {
	SizeMB   int     `json:"size_mb"`
	UsedMB   int     `json:"used_mb"`
	Ratio    float64 `json:"ratio"`
	MemoryMB int     `json:"memory_mb"`
}

type agentReport struct {
	Running int    `json:"running"`
	Pending int    `json:"pending"`
	Limit   int    `json:"limit"`
	Max     int    `json:"max"`
	CostMB  int    `json:"cost_mb"`
	Allowed bool   `json:"allowed"`
	Reason  string `json:"reason"`
}

type heavyReport struct {
	Running int      `json:"running"`
	Pending int      `json:"pending"`
	Slots   int      `json:"slots"` // the most that may run at once
	Allowed bool     `json:"allowed"`
	Reason  string   `json:"reason"`
	Jobs    []jobUse `json:"jobs"`
}

type serviceReport struct {
	MemoryMB   float64 `json:"memory_mb"`
	CPUSeconds float64 `json:"cpu_seconds"`
	CPUPercent float64 `json:"cpu_percent"` // of one core, since it started
}

type report struct {
	TotalMB        int                `json:"total_mb"`
	Cores          int                `json:"cores"`
	ReserveMB      int                `json:"reserve_mb"`
	AvailableMB    int                `json:"available_mb"`
	ZramGainMB     int                `json:"zram_gain_mb"`
	EffectiveMB    int                `json:"effective_mb"`
	Zram           zramReport         `json:"zram"`
	DiskSwapMB     int                `json:"disk_swap_mb"`
	DiskSwapUsedMB int                `json:"disk_swap_used_mb"`
	DiskSwapMBs    float64            `json:"disk_swap_write_mb_s"`
	Temperature    *int               `json:"temperature_c"`
	Battery        *batteryInfo       `json:"battery"`
	Pressure       map[string]float64 `json:"pressure"`
	Agents         agentReport        `json:"agents"`
	Heavy          heavyReport        `json:"heavy"`
	CeilingMB      int                `json:"memory_high_mb"`
	CeilingProblem string             `json:"memory_high_problem,omitempty"` // why the service leaves it alone
	Service        *serviceReport     `json:"service"`
	On             onReport           `json:"on"`
	OnProblem      string             `json:"on_problem,omitempty"`
}

// status reads everything and changes nothing. from is who asks, if it says.
func status(cfg config, from int) report {
	r := newReader()
	s := measure(r, cfg)
	table := r.processes()
	approvals := readLedger()
	now := r.now()

	running, costMB, limit := agentState(r, cfg, s, table)
	approvals.Agent.reconcile(running, now, func(pid int) int { return table.chatOf(pid, cfg.ProcessNames) })
	jobs := r.heavyJobs(table, cfg)
	approvals.Heavy.reconcile(jobs, now, nil)
	use := []jobUse{}
	if len(jobs) > 0 {
		use = r.measureJobs(cfg)
	}

	result := report{
		TotalMB: s.totalMB, Cores: s.cores, ReserveMB: s.reserveMB, AvailableMB: s.availableMB,
		ZramGainMB: s.zramGainMB, EffectiveMB: s.effectiveMB,
		Zram: zramReport{int(s.swap.zramSizeKB / 1024), int(s.swap.zramUsedKB / 1024), s.zramRatio,
			int(s.swap.zramMemoryBytes / mib)},
		DiskSwapMB: int(s.swap.diskKB / 1024), DiskSwapUsedMB: int(s.swap.diskUsedKB / 1024),
		Temperature: s.temperature, Battery: s.battery, DiskSwapMBs: s.diskSwapMBs,
		Pressure:  map[string]float64{"memory": s.memoryPSI, "io": s.ioPSI, "cpu": s.cpuPSI},
		Agents:    agentReport{Running: len(running), Pending: len(approvals.Agent.Approvals), Limit: limit, Max: agentCap(s, cfg), CostMB: costMB},
		Heavy:     heavyReport{Running: len(jobs), Pending: len(approvals.Heavy.Approvals), Slots: heavyMax(s, cfg), Jobs: use},
		CeilingMB: ceilingMB(r, cfg),
		Service:   r.serviceCost(table, now),
	}
	on, err := r.whereOn(from, cfg)
	result.On = on
	if err != nil {
		result.OnProblem = err.Error()
	}
	if _, err := readLimits(limitsPath()); err != nil {
		result.CeilingProblem = err.Error()
	}
	a, h := &result.Agents, &result.Heavy
	a.Allowed, a.Reason, _ = agentVerdict(s, cfg, a.Running+a.Pending, limit, costMB)
	load := heavyLoadOf(&approvals, readHistory(), r.labelledJobs(jobs), use, now)
	load.ahead = approvals.Heavy.arrive("", 0, now)
	h.Allowed, h.Reason, _, _ = heavyVerdict(s, cfg, load)
	return result
}

// serviceCost is what `agent-peace service` itself takes, if it is running.
func (r *reader) serviceCost(table processTable, now float64) *serviceReport {
	for pid, p := range table {
		if p.comm != "agent-peace" {
			continue
		}
		argv := r.argv(pid)
		if len(argv) != 2 || path.Base(argv[0]) != "agent-peace" || argv[1] != "service" {
			continue
		}
		cost := serviceReport{CPUSeconds: float64(p.cpuTicks) / ticksPerSecond}
		if age := now - float64(p.start)/ticksPerSecond; age > 0 {
			cost.CPUPercent = cost.CPUSeconds / age * 100
		}
		cost.MemoryMB = float64(r.keyed(fmt.Sprintf("proc/%d/status", pid))["VmRSS"]) / 1024
		return &cost
	}
	return nil
}

func (s report) text() string {
	var out strings.Builder
	line := func(format string, values ...any) { fmt.Fprintf(&out, format+"\n", values...) }
	verdict := func(allowed bool, yes, no string) string {
		if allowed {
			return yes
		}
		return no
	}
	line("agent-peace: what this machine can take now")
	line("%s", s.On.text())
	if s.OnProblem != "" {
		line("  %s", s.OnProblem)
	}
	line("Machine: %s of RAM, %d cores", gigabytes(s.TotalMB), s.Cores)
	line("Reserved for the system: %s", gigabytes(s.ReserveMB))
	line("Free memory: %s + %s from zram = %s effective",
		gigabytes(s.AvailableMB), gigabytes(s.ZramGainMB), gigabytes(s.EffectiveMB))
	if s.Zram.SizeMB > 0 {
		line("zram: %s used of %s, compresses %.1f times and takes %s of RAM",
			gigabytes(s.Zram.UsedMB), gigabytes(s.Zram.SizeMB), s.Zram.Ratio, gigabytes(s.Zram.MemoryMB))
	} else {
		line("zram: none")
	}
	if s.DiskSwapMB > 0 {
		line("Disk swap: %s used of %s (a safety net, not capacity); writing %.0f MB/s",
			gigabytes(s.DiskSwapUsedMB), gigabytes(s.DiskSwapMB), s.DiskSwapMBs)
	}
	var sensors []string
	if s.Temperature != nil {
		sensors = append(sensors, fmt.Sprintf("CPU at %d °C", *s.Temperature))
	}
	if s.Battery != nil {
		sensors = append(sensors, fmt.Sprintf("battery %d %% (%s)", s.Battery.Percent,
			verdict(s.Battery.Discharging, "discharging", "plugged in")))
	}
	sensors = append(sensors, fmt.Sprintf("waiting over 10 s: memory %.0f %%, disk %.0f %%, CPU %.0f %%",
		s.Pressure["memory"], s.Pressure["io"], s.Pressure["cpu"]))
	line("State: %s", strings.Join(sensors, " · "))
	line("")
	a := s.Agents
	line("Subagents: %d running, %d about to start, limit %d (at most %d) → %s",
		a.Running, a.Pending, a.Limit, a.Max, verdict(a.Allowed, "one more fits", "no room for another"))
	line("  Why: %s", a.Reason)
	line("  Each subagent counts as %s", gigabytes(a.CostMB))
	h := s.Heavy
	line("Heavy commands: %d running, %d about to start, at most %d → %s",
		h.Running, h.Pending, h.Slots, verdict(h.Allowed, "another may start", "another must wait"))
	line("  Why: %s", h.Reason)
	for _, job := range h.Jobs {
		line("  %s: %s, %.1f cores", job.Name, gigabytes(job.MemoryMB), job.Cores)
	}
	// The ceiling is only set while everything is on.
	if s.On.All {
		line("Memory ceiling for the agents: %s", gigabytes(s.CeilingMB))
	}
	if s.CeilingProblem != "" {
		line("  The service has it suspended: %s", s.CeilingProblem)
	}
	if c := s.Service; c != nil {
		line("agent-peace service: %.1f MB of memory, %.3f %% of a core (%.1f s of CPU since it started)",
			c.MemoryMB, c.CPUPercent, c.CPUSeconds)
	}
	return out.String()
}
