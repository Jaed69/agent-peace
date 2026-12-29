package main

// `aforo estado`: what the machine can take now, and why.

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
	if _, err := readLimits(); err != nil {
		result.CeilingProblem = err.Error()
	}
	a, h := &result.Agents, &result.Heavy
	a.Allowed, a.Reason = agentVerdict(s, cfg, a.Running+a.Pending, limit, costMB)
	load := heavyLoadOf(&approvals, readHistory(), r.labelledJobs(jobs), use, now)
	load.ahead = approvals.Heavy.arrive("", 0, now)
	h.Allowed, h.Reason, _ = heavyVerdict(s, cfg, load)
	return result
}

// serviceCost is what `aforo servicio` itself takes, if it is running.
func (r *reader) serviceCost(table processTable, now float64) *serviceReport {
	for pid, p := range table {
		if p.comm != "aforo" {
			continue
		}
		argv := r.argv(pid)
		if len(argv) != 2 || path.Base(argv[0]) != "aforo" || argv[1] != "servicio" {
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
	line("aforo: lo que aguanta esta máquina ahora")
	line("%s", s.On.text())
	if s.OnProblem != "" {
		line("  %s", s.OnProblem)
	}
	line("Máquina: %s de RAM, %d núcleos", gigabytes(s.TotalMB), s.Cores)
	line("Reserva para el sistema: %s", gigabytes(s.ReserveMB))
	line("Memoria libre: %s + %s que aporta zram = %s efectivos",
		gigabytes(s.AvailableMB), gigabytes(s.ZramGainMB), gigabytes(s.EffectiveMB))
	if s.Zram.SizeMB > 0 {
		line("zram: %s usados de %s, comprime %.1f veces y ocupa %s de RAM",
			gigabytes(s.Zram.UsedMB), gigabytes(s.Zram.SizeMB), s.Zram.Ratio, gigabytes(s.Zram.MemoryMB))
	} else {
		line("zram: no hay")
	}
	if s.DiskSwapMB > 0 {
		line("Swap en disco: %s usados de %s (solo red de seguridad, no cuenta); escribiendo %.0f MB/s",
			gigabytes(s.DiskSwapUsedMB), gigabytes(s.DiskSwapMB), s.DiskSwapMBs)
	}
	var sensors []string
	if s.Temperature != nil {
		sensors = append(sensors, fmt.Sprintf("CPU a %d °C", *s.Temperature))
	}
	if s.Battery != nil {
		sensors = append(sensors, fmt.Sprintf("batería %d %% (%s)", s.Battery.Percent,
			verdict(s.Battery.Discharging, "descargando", "conectada")))
	}
	sensors = append(sensors, fmt.Sprintf("espera en 10 s: memoria %.0f %%, disco %.0f %%, CPU %.0f %%",
		s.Pressure["memory"], s.Pressure["io"], s.Pressure["cpu"]))
	line("Estado: %s", strings.Join(sensors, " · "))
	line("")
	a := s.Agents
	line("Subagentes: %d corriendo, %d por empezar, límite %d (máximo %d) → %s",
		a.Running, a.Pending, a.Limit, a.Max, verdict(a.Allowed, "entra otro", "no entra otro"))
	line("  Motivo: %s", a.Reason)
	line("  Cada subagente se calcula en %s", gigabytes(a.CostMB))
	h := s.Heavy
	line("Comandos pesados: %d en marcha, %d por empezar, máximo %d → %s",
		h.Running, h.Pending, h.Slots, verdict(h.Allowed, "puede empezar otro", "hay que esperar"))
	line("  Motivo: %s", h.Reason)
	for _, job := range h.Jobs {
		line("  %s: %s, %.1f núcleos", job.Name, gigabytes(job.MemoryMB), job.Cores)
	}
	// The ceiling is only set while everything is on.
	if s.On.Todos {
		line("Techo de memoria para los agentes: %s", gigabytes(s.CeilingMB))
	}
	if s.CeilingProblem != "" {
		line("  El servicio lo tiene suspendido: %s", s.CeilingProblem)
	}
	if c := s.Service; c != nil {
		line("Servicio aforo: %.1f MB de memoria, %.3f %% de un núcleo (%.1f s de CPU desde que arrancó)",
			c.MemoryMB, c.CPUPercent, c.CPUSeconds)
	}
	return out.String()
}
