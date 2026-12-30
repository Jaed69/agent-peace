package main

// What each running heavy job takes now: its memory, and the CPU it used
// between two looks. A job on the host is its process tree; a container is its
// cgroup, which also remembers what its ended processes used.

import (
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
)

const sampleTime = 100 * time.Millisecond

// The clock of the sample. Tests replace it, so that what they measure does not
// depend on how loaded the machine is.
var (
	sampleClock = time.Now
	samplePause = time.Sleep
)

// jobUse is what one running heavy job takes.
type jobUse struct {
	Name     string  `json:"name"` // program and subcommand, never its arguments
	MemoryMB int     `json:"memory_mb"`
	Cores    float64 `json:"cores"`

	job   processID
	label string // Name without where it runs
}

// footprint is where a job runs: process trees and container cgroups.
type footprint struct {
	roots   []int
	cgroups []string
}

// containerCgroup is the folder of the container a process is in, "" if the
// process has no container cgroup of its own.
func (r *reader) containerCgroup(pid int) string {
	_, path, _ := strings.Cut(r.text("proc/"+strconv.Itoa(pid)+"/cgroup"), "0::")
	path, _, _ = strings.Cut(path, "\n")
	parts := strings.Split(path, "/")
	for i, part := range parts {
		if strings.HasSuffix(part, ".scope") && (strings.HasPrefix(part, "docker-") || strings.HasPrefix(part, "libpod-")) {
			return "sys/fs/cgroup" + strings.Join(parts[:i+1], "/")
		}
	}
	return ""
}

// footprints places every job, in the order of groups.jobs(). Containers are
// counted once: those of the work seen inside them, and those that a docker
// client started, whatever runs there.
func (r *reader) footprints(table processTable, groups heavyGroups) []footprint {
	jobs := groups.jobs()
	feet := make([]footprint, len(jobs))
	first := len(groups.host) // where the docker jobs begin
	for i := range first {
		feet[i].roots = []int{jobs[i].pid}
	}
	if first == len(jobs) {
		return feet
	}
	seen := map[string]bool{}
	add := func(i, pid int) {
		cgroup := r.containerCgroup(pid)
		key := cgroup
		if key == "" {
			key = strconv.Itoa(pid)
		}
		if seen[key] {
			return
		}
		seen[key] = true
		if cgroup == "" {
			feet[i].roots = append(feet[i].roots, pid)
		} else {
			feet[i].cgroups = append(feet[i].cgroups, cgroup)
		}
	}
	for i, client := range groups.clients {
		feet[first+i].roots = append(feet[first+i].roots, client.pid)
	}
	if len(groups.contained) > len(groups.clients) { // the jobs are the contained ones
		for i, p := range groups.contained {
			add(first+i, p.pid)
		}
	}
	// startedBy is the last client that was there before started.
	startedBy := func(started int64) int {
		found := -1
		for i, client := range groups.clients {
			if client.start <= started {
				found = i
			}
		}
		return found
	}
	for _, p := range groups.contained {
		add(first+max(startedBy(p.start), 0), p.pid)
	}
	if len(groups.clients) == 0 {
		return feet
	}
	var others []*process
	for _, p := range table {
		parent := table[p.ppid]
		if parent != nil && strings.HasPrefix(parent.comm, "runc") {
			parent = table[parent.ppid] // a build step: dockerd, runc, the step
		}
		if parent != nil && inEngine(parent) && !strings.HasPrefix(p.comm, "containerd") &&
			!strings.HasPrefix(p.comm, "runc") && p.comm != "docker-proxy" {
			others = append(others, p)
		}
	}
	slices.SortFunc(others, byStart)
	for _, p := range others {
		// A shim starts with its container; a later `exec` in it does not count as new.
		started := p.start
		if parent := table[p.ppid]; strings.HasPrefix(parent.comm, "containerd-shim") {
			started = parent.start
		}
		if i := startedBy(started); i >= 0 {
			add(first+i, p.pid)
		}
	}
	return feet
}

func (r *reader) cgroupMemoryKB(cgroup string) int64 {
	if stat := r.keyed(cgroup + "/memory.stat"); len(stat) > 0 {
		return (stat["anon"] + stat["shmem"]) / 1024
	}
	current, _ := r.number(cgroup + "/memory.current")
	return current / 1024
}

// cgroupCPU is one reading of the CPU a cgroup has used.
type cgroupCPU struct {
	usec int64
	at   time.Time
}

func (r *reader) cgroupCPU(cgroup string) cgroupCPU {
	return cgroupCPU{r.keyed(cgroup + "/cpu.stat")["usage_usec"], sampleClock()}
}

// busyTicks is the CPU that the trees under roots used between two looks. A
// process that ended meanwhile is in the children's time of the one that waited
// for it, with everything it ever used: what it had at the first look is taken
// off again, so the result is never negative nor a whole past life.
func busyTicks(before, after processTable, roots []int, since int64) int64 {
	same := func(p *process) *process {
		if q := after[p.pid]; q != nil && q.start == p.start {
			return q
		}
		return nil
	}
	already := map[int]int64{} // by the nearest ancestor that is still there
	for _, pid := range descendants(before.children(), slices.Clone(roots), nil) {
		p := before[pid]
		if p == nil || same(p) != nil {
			continue
		}
		seen := map[int]bool{pid: true}
		for parent := before[p.ppid]; parent != nil && !seen[parent.pid]; parent = before[parent.ppid] {
			if same(parent) != nil {
				already[parent.pid] += p.cpuTicks + p.childTicks
				break
			}
			seen[parent.pid] = true
		}
	}
	var used int64
	for _, pid := range descendants(after.children(), slices.Clone(roots), nil) {
		q := after[pid]
		if q == nil {
			continue
		}
		if p := before[pid]; p != nil && p.start == q.start {
			used += max(0, q.cpuTicks-p.cpuTicks) + max(0, q.childTicks-p.childTicks-already[pid])
		} else if q.start >= since { // born between the looks
			used += q.cpuTicks + q.childTicks
		}
	}
	return used
}

// measureJobs looks at the running jobs twice, sampleTime apart.
func (r *reader) measureJobs(cfg config) []jobUse {
	since := int64(r.now() * ticksPerSecond)
	began := sampleClock()
	before := r.processes()
	groups := r.heavyGroups(before, cfg)
	jobs, feet := groups.jobs(), r.footprints(before, groups)
	use := make([]jobUse, len(jobs))
	readings := map[string]cgroupCPU{}
	children := before.children()
	for i, job := range jobs {
		use[i].job, use[i].label = processID{job.pid, job.start}, jobName(r.argvOf(job.pid))
		use[i].Name = use[i].label
		if slices.Contains(groups.contained, job) {
			use[i].Name += " (container)"
		}
		var kb int64
		for _, cgroup := range feet[i].cgroups {
			readings[cgroup] = r.cgroupCPU(cgroup)
			kb += r.cgroupMemoryKB(cgroup)
		}
		kb += r.memoryKB(descendants(children, slices.Clone(feet[i].roots), nil))
		use[i].MemoryMB = int(kb / 1024)
	}
	samplePause(sampleTime - sampleClock().Sub(began))
	elapsed := sampleClock().Sub(began).Seconds()
	after := r.processes()
	cores := float64(r.cores())
	for i := range use {
		seconds := float64(busyTicks(before, after, feet[i].roots, since)) / ticksPerSecond
		used := seconds / elapsed
		for _, cgroup := range feet[i].cgroups {
			first, last := readings[cgroup], r.cgroupCPU(cgroup)
			if last.usec > first.usec {
				used += float64(last.usec-first.usec) / 1e6 / last.at.Sub(first.at).Seconds()
			}
		}
		use[i].Cores = math.Round(min(used, cores)*10) / 10
	}
	return use
}

// jobName names a job without its arguments, which may hold anything.
func jobName(argv []string) string {
	words := normalise(argv)
	if len(words) == 0 {
		return "job"
	}
	name, found := words[0], 0
	for _, word := range words[1:] {
		if found < 2 && oneOf(word, "build test run compose exec up bake buildx package install verify check clippy") {
			name, found = name+" "+word, found+1
		}
	}
	return name
}
