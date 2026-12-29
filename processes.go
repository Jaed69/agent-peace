package main

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// USER_HZ: the unit of the times in /proc/PID/stat, fixed at 100 by the kernel ABI.
const ticksPerSecond = 100

type process struct {
	pid, ppid int
	comm      string
	cpuTicks  int64 // user + system
	// childTicks is the CPU of the children that have ended and been waited for.
	childTicks int64
	start      int64 // ticks since boot
}

type processTable map[int]*process

// byStart orders processes from the oldest.
func byStart(a, b *process) int { return cmp.Or(cmp.Compare(a.start, b.start), a.pid-b.pid) }

func (t processTable) children() map[int][]int {
	children := map[int][]int{}
	for _, p := range t {
		children[p.ppid] = append(children[p.ppid], p.pid)
	}
	return children
}

// descendants adds to pids, which holds the roots, everything below them that
// is not skipped.
func descendants(children map[int][]int, pids []int, skip map[int]bool) []int {
	seen := map[int]bool{}
	for _, pid := range pids {
		seen[pid] = true
	}
	for i := 0; i < len(pids); i++ {
		for _, child := range children[pids[i]] {
			if !skip[child] && !seen[child] {
				seen[child] = true
				pids = append(pids, child)
			}
		}
	}
	return pids
}

func (r *reader) processes() processTable {
	table := processTable{}
	for _, name := range r.list("proc") {
		pid, err := strconv.Atoi(name)
		if err != nil {
			continue
		}
		if p := r.process(pid); p != nil {
			table[pid] = p
		}
	}
	return table
}

// process reads one process; nil if there is none.
func (r *reader) process(pid int) *process {
	stat := string(r.read("proc/" + strconv.Itoa(pid) + "/stat"))
	// "pid (comm) state ppid ...": comm may contain spaces and parentheses.
	open, end := strings.IndexByte(stat, '('), strings.LastIndexByte(stat, ')')
	if open < 0 || end < open {
		return nil
	}
	fields := strings.Fields(stat[end+1:])
	if len(fields) < 20 {
		return nil
	}
	p := &process{pid: pid, comm: stat[open+1 : end]}
	p.ppid, _ = strconv.Atoi(fields[1])
	user, _ := strconv.ParseInt(fields[11], 10, 64)
	system, _ := strconv.ParseInt(fields[12], 10, 64)
	p.cpuTicks = user + system
	user, _ = strconv.ParseInt(fields[13], 10, 64)
	system, _ = strconv.ParseInt(fields[14], 10, 64)
	p.childTicks = user + system
	p.start, _ = strconv.ParseInt(fields[19], 10, 64)
	return p
}

func (r *reader) argv(pid int) []string {
	data := strings.TrimRight(string(r.read("proc/"+strconv.Itoa(pid)+"/cmdline")), "\x00")
	if data == "" {
		return nil
	}
	return strings.Split(data, "\x00")
}

// hasAncestor reports whether any parent, grandparent... satisfies is.
func (t processTable) hasAncestor(p *process, is func(*process) bool) bool {
	seen := map[int]bool{p.pid: true}
	for parent := t[p.ppid]; parent != nil && !seen[parent.pid]; parent = t[parent.ppid] {
		if is(parent) {
			return true
		}
		seen[parent.pid] = true
	}
	return false
}

// isAgent reports a process of one of the agent programs.
func isAgent(p *process, names []string) bool {
	return slices.ContainsFunc(names, func(name string) bool { return p.comm == name[:min(len(name), 15)] })
}

// subagents are agent processes whose parent is one too. A `pi` started by a
// command of a chat (through a shell) is not a subagent.
func (t processTable) subagents(names []string) []*process {
	var found []*process
	for _, p := range t {
		if parent := t[p.ppid]; isAgent(p, names) && parent != nil && isAgent(parent, names) {
			found = append(found, p)
		}
	}
	return found
}

// meanTreeMB is the average memory of each root with its descendants. A root
// below another root is counted only in its own tree.
func (r *reader) meanTreeMB(table processTable, roots []*process) int {
	if len(roots) == 0 {
		return 0
	}
	isRoot := map[int]bool{}
	var pids []int
	for _, root := range roots {
		isRoot[root.pid] = true
		pids = append(pids, root.pid)
	}
	pids = descendants(table.children(), pids, isRoot)
	return int(r.memoryKB(pids) / int64(len(roots)) / 1024)
}

// memoryKB is what these processes take together (Pss, else Rss).
func (r *reader) memoryKB(pids []int) int64 {
	// smaps_rollup walks the page tables, so read a few processes at once.
	sizes := make([]int64, len(pids))
	var wait sync.WaitGroup
	slots := make(chan struct{}, 8)
	for i, pid := range pids {
		wait.Add(1)
		slots <- struct{}{}
		go func() {
			defer func() { <-slots; wait.Done() }()
			own := &reader{root: r.root}
			dir := "proc/" + strconv.Itoa(pid)
			size, ok := own.keyed(dir + "/smaps_rollup")["Pss"]
			if !ok {
				size = own.keyed(dir + "/status")["VmRSS"]
			}
			sizes[i] = size
		}()
	}
	wait.Wait()
	var total int64
	for _, size := range sizes {
		total += size
	}
	return total
}
