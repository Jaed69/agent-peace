package main

// `agent-peace checkup`: one look, on demand, at what is being wasted. It only
// reads. It prints names of programs, packages, containers and services, and
// numbers: never arguments, URLs, environment or full paths.

import (
	"cmp"
	"fmt"
	"io"
	"math"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	lookApart       = time.Second
	residentSeconds = 600  // older than this stays
	hotCores        = 0.25 // on average and now
	wakesPerSecond  = 20
	calmCores       = 0.05
	scriptMB        = 30
	goProgramMB     = 6
	tableRows       = 12
)

// Agents this report knows besides the configured ones. The gate does not use them.
var otherAgents = []string{"claude", "codex", "opencode", "gemini"}

func runCheckup(args []string, out, errOut io.Writer) int {
	flags := map[string]bool{}
	for _, arg := range args {
		if !oneOf(arg, "--all --time --json") {
			fmt.Fprintf(errOut, "agent-peace: wrong usage: %q. See: agent-peace help\n", strings.Join(append([]string{"checkup"}, args...), " "))
			return 2
		}
		flags[arg] = true
	}
	cfg := loadConfig(errOut)
	if flags["--time"] {
		return checkupTime(cfg, flags["--all"], flags["--json"], out, errOut)
	}
	report, ok := lookAround(cfg, flags["--all"])
	if !ok {
		fmt.Fprintln(errOut, "agent-peace: not inside a chat. To look at the whole machine: agent-peace checkup --all")
		return 1
	}
	if flags["--json"] {
		printJSON(out, report)
	} else {
		report.print(out)
	}
	return 0
}

// --- names ---

var cleanName = regexp.MustCompile(`^[A-Za-z0-9_@+][A-Za-z0-9._@+-]{0,39}$`)

// validName is name if it is safe to print and says something, else "".
func validName(name string) string {
	if at := strings.LastIndexByte(name, '@'); at > 0 {
		name = name[:at] // a version
	}
	if !cleanName.MatchString(name) || !strings.ContainsFunc(name, func(c rune) bool {
		return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
	}) {
		return ""
	}
	return name
}

var notInName = regexp.MustCompile(`[^A-Za-z0-9._@+-]`)

// commName is the kernel's own name of a process, first word only.
func commName(comm string) string {
	words := strings.Fields(comm)
	if len(words) == 0 {
		return "unnamed"
	}
	return cmp.Or(strings.Trim(notInName.ReplaceAllString(words[0], ""), ".-"), "unnamed")
}

type tool struct {
	name   string
	full   string // the package or script it comes from, to tell MCP servers
	script bool   // an interpreter running a script or module
}

var (
	interpreter = regexp.MustCompile(`^(python[0-9.]*|node|nodejs|bun|deno|bash|sh|dash|zsh|ruby|perl)$`)
	scriptFile  = regexp.MustCompile(`\.(js|mjs|cjs|ts|py|sh|rb|pl)$`)
)

const genericNames = "index main cli server dist src build bin lib esm cjs out mcp __main__"

// toolOf names what a process runs.
func toolOf(argv []string, comm string) tool {
	var prog string
	if len(argv) > 0 && !strings.Contains(argv[0], "://") {
		prog = path.Base(argv[0])
	}
	var found tool
	switch args := argv[min(1, len(argv)):]; {
	case oneOf(prog, "npx bunx uvx"):
		found = packageTool(args)
	case oneOf(prog, "npm pnpm yarn bun pipx") && len(args) > 0 && oneOf(args[0], "exec x dlx run") &&
		(args[0] != "run" || prog == "pipx"):
		found = packageTool(args[1:])
	case interpreter.MatchString(prog):
		found = scriptTool(prog, args)
	}
	if found.name == "" {
		name := validName(prog)
		if name == "" {
			name = commName(comm)
		}
		return tool{name: name, full: name}
	}
	return found
}

// packageTool is the package a launcher such as npx runs; nothing if unsure.
func packageTool(args []string) tool {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case oneOf(arg, "-y --yes -q --quiet --no-install --prefer-offline --prefer-online --"):
		case oneOf(arg, "-p --package --from"):
			if arg == "--from" { // the command after it says more
				i++
			}
		case strings.HasPrefix(arg, "-"):
			if !strings.Contains(arg, "=") {
				return tool{} // its value could be anything
			}
		case strings.Contains(arg, ":"):
			return tool{} // a URL or a git address
		case strings.HasPrefix(arg, "@"):
			scope, name, _ := strings.Cut(arg, "/")
			if name = validName(name); name == "" {
				return tool{}
			}
			if oneOf(name, genericNames) {
				name = validName(scope[1:])
			}
			return tool{name: name, full: arg}
		default:
			return tool{name: validName(path.Base(arg)), full: path.Base(arg)}
		}
	}
	return tool{}
}

// scriptTool is the script or module an interpreter runs; nothing if unsure.
func scriptTool(program string, args []string) tool {
	python := strings.HasPrefix(program, "python")
	shell := oneOf(program, "bash sh dash zsh")
	unknown := false // a long option whose next word could be its value
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case python && arg == "-m" && i+1 < len(args):
			name := validName(args[i+1])
			return tool{name, name, name != ""}
		case python && arg == "-c",
			shell && strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && strings.Contains(arg, "c"),
			(program == "node" || program == "nodejs") && oneOf(arg, "-e -p --eval --print"):
			return tool{} // code given as text
		case python && oneOf(arg, "-W -X"), !python && !shell && oneOf(arg, "-r --require --import --loader -C --conditions"):
			i++
		case arg == "run" && oneOf(program, "bun deno"):
		case strings.HasPrefix(arg, "-"):
			unknown = unknown || strings.HasPrefix(arg, "--") && !strings.Contains(arg, "=")
		default:
			known := scriptFile.MatchString(arg) || slices.ContainsFunc([]string{"/bin/", "/sbin/", "/libexec/", "/lib/", "/share/", "/node_modules/"},
				func(dir string) bool { return strings.Contains(arg, dir) })
			if strings.Contains(arg, "://") || !known && (unknown || !strings.Contains(arg, "/")) {
				return tool{}
			}
			name, full := scriptName(arg)
			if oneOf(name, "npx npx-cli") {
				return packageTool(args[i+1:])
			}
			if oneOf(name, "npm npm-cli") && i+1 < len(args) && oneOf(args[i+1], "exec x") {
				return packageTool(args[i+2:])
			}
			return tool{name, full, name != ""}
		}
	}
	return tool{}
}

// scriptName names a script: the package it is in, else its file, else the
// nearest folder that says something.
func scriptName(file string) (name, full string) {
	base := func(s string) string { return scriptFile.ReplaceAllString(path.Base(s), "") }
	if at := strings.LastIndex(file, "node_modules/"); at >= 0 {
		parts := append(strings.Split(file[at+len("node_modules/"):], "/"), "")
		switch {
		case parts[0] == ".bin":
			return validName(base(parts[1])), base(parts[1])
		case strings.HasPrefix(parts[0], "@"):
			name = validName(parts[1])
			if oneOf(name, genericNames) {
				name = validName(parts[0][1:])
			}
			return name, parts[0] + "/" + parts[1]
		}
		return validName(parts[0]), parts[0]
	}
	full = base(file)
	if !oneOf(full, genericNames) {
		return validName(full), full
	}
	// Never as far up as the user's own folder: its name is the user's.
	for dir := path.Dir(file); dir != "." && dir != "/" && path.Dir(dir) != "/home"; dir = path.Dir(dir) {
		if folder := validName(path.Base(dir)); folder != "" && !oneOf(folder, genericNames) {
			return folder, folder
		}
	}
	return validName(full), full
}

// --- what each process belongs to ---

var browsers = map[string]string{"chrome": "chrome", "chrome_crashpad": "chrome", "chromium": "chromium",
	"chrome-headless": "chrome-headless-shell", "chrome-headless-shell": "chrome-headless-shell",
	"firefox": "firefox", "firefox-bin": "firefox", "brave": "brave", "msedge": "msedge"}

type census struct {
	r      *reader
	table  processTable
	agents []string
	argvs  map[int][]string
	tools  map[int]tool
}

// takeCensus reads the processes, without this command and what it started.
func (r *reader) takeCensus(agents []string) *census {
	c := &census{r, r.processes(), agents, map[int][]string{}, map[int]tool{}}
	for _, pid := range descendants(c.table.children(), []int{os.Getpid()}, nil) {
		delete(c.table, pid)
	}
	for pid, p := range c.table {
		argv := r.argvOf(pid)
		if len(argv) == 0 { // a kernel thread or a process that has ended
			delete(c.table, pid)
			continue
		}
		c.argvs[pid], c.tools[pid] = argv, toolOf(argv, p.comm)
		if t := c.tools[pid]; t.script && strings.HasPrefix(t.name, "gemini") {
			p.comm = "gemini" // a node script: the kernel only says node
		}
	}
	return c
}

func (c *census) isAgent(p *process) bool { return p != nil && isAgent(p, c.agents) }

func (c *census) isMCP(p *process) bool {
	t, argv := c.tools[p.pid], c.argvs[p.pid]
	if c.isAgent(p) || oneOf(t.name, "grep rg find cat ls sed git man") {
		return false
	}
	text := strings.ToLower(t.name + " " + t.full)
	return strings.Contains(text, "mcp") || strings.Contains(text, "modelcontextprotocol") ||
		slices.ContainsFunc(argv[1:], func(a string) bool { return a == "mcp" || a == "--mcp" || a == "mcp-server" })
}

func isEngine(p *process) bool {
	return inEngine(p) || strings.HasPrefix(p.comm, "containerd") || p.comm == "docker-proxy"
}

// service is the service of a process, "" if it is in none of its own.
func (c *census) service(pid int) string {
	_, cgroup, _ := strings.Cut(c.r.text("proc/"+strconv.Itoa(pid)+"/cgroup"), "0::")
	cgroup, _, _ = strings.Cut(cgroup, "\n")
	parts := strings.Split(cgroup, "/")
	for i := len(parts) - 1; i >= 0; i-- {
		unit, is := strings.CutSuffix(parts[i], ".service")
		if !is || strings.HasPrefix(unit, "user@") {
			continue
		}
		unit = strings.ReplaceAll(unit, `\x2d`, "-")
		unit, _, _ = strings.Cut(unit, "@") // an instance name may hold anything
		return validName(unit)
	}
	return ""
}

type owner struct{ kind, name, cgroup string }

// belongs finds what a process is part of: the nearest match walking up.
func (c *census) belongs(p *process) owner {
	if isEngine(p) {
		return owner{kind: "engine", name: "docker"}
	}
	if c.table.hasAncestor(p, inEngine) {
		cgroup := c.r.containerCgroup(p.pid)
		return owner{"container", containerID(cgroup), cgroup}
	}
	seen := map[int]bool{}
	for q := p; q != nil && !seen[q.pid]; q = c.table[q.ppid] {
		seen[q.pid] = true
		switch {
		case c.isAgent(q):
			kind := "chat"
			if c.isAgent(c.table[q.ppid]) {
				kind = "subagent"
			}
			return owner{kind: kind, name: commName(q.comm)}
		case c.isMCP(q):
			// The launcher and its shell are the same server.
			top := q
			for up := c.table[q.ppid]; up != nil && !seen[up.pid] && (c.isMCP(up) || oneOf(up.comm, "sh bash dash")); up = c.table[up.ppid] {
				seen[up.pid] = true
				if c.isMCP(up) {
					top = up
				}
			}
			return owner{kind: "mcp", name: c.tools[top.pid].name}
		}
		if name := cmp.Or(browsers[q.comm], browsers[c.tools[q.pid].name]); name != "" {
			return owner{kind: "browser", name: name}
		}
		if isEngine(q) {
			return owner{kind: "engine", name: "docker"}
		}
	}
	if service := c.service(p.pid); service != "" {
		return owner{kind: "service", name: service}
	}
	return owner{kind: "program", name: c.tools[p.pid].name}
}

func containerID(cgroup string) string {
	_, id, _ := strings.Cut(strings.TrimSuffix(path.Base(cgroup), ".scope"), "-")
	if id = id[:min(len(id), 12)]; !cleanName.MatchString(id) {
		return "container"
	}
	return id
}

// --- the two looks ---

// switchCounts are how often each thread of a process has gone to sleep by itself.
func (r *reader) switchCounts(pid int) map[string]int64 {
	dir := "proc/" + strconv.Itoa(pid)
	counts := map[string]int64{}
	for _, thread := range r.list(dir + "/task") {
		counts[thread] = r.keyed(dir + "/task/" + thread + "/status")["voluntary_ctxt_switches"]
	}
	if len(counts) == 0 {
		counts[""] = r.keyed(dir + "/status")["voluntary_ctxt_switches"]
	}
	return counts
}

// ticksUsed is the CPU each process used between two looks. What ended meanwhile
// is in the children's time of who waited for it, with all it ever used: what it
// had at the first look is taken off again.
func ticksUsed(before, after processTable, since int64) map[int]int64 {
	same := func(p *process) bool { q := after[p.pid]; return q != nil && q.start == p.start }
	already := map[int]int64{}
	for _, p := range before {
		if same(p) {
			continue
		}
		seen := map[int]bool{p.pid: true}
		for parent := before[p.ppid]; parent != nil && !seen[parent.pid]; parent = before[parent.ppid] {
			if same(parent) {
				already[parent.pid] += p.cpuTicks + p.childTicks
				break
			}
			seen[parent.pid] = true
		}
	}
	used := map[int]int64{}
	for pid, q := range after {
		if p := before[pid]; p != nil && p.start == q.start {
			used[pid] = max(0, q.cpuTicks-p.cpuTicks) + max(0, q.childTicks-p.childTicks-already[pid])
		} else if q.start >= since {
			used[pid] = q.cpuTicks + q.childTicks
		}
	}
	return used
}

// memoryOf is the RAM and swap of a process, shared pages split (Pss) when the
// kernel lets us read that.
func (r *reader) memoryOf(pid int) (ramKB, swapKB int64) {
	dir := "proc/" + strconv.Itoa(pid)
	rollup := r.keyed(dir + "/smaps_rollup")
	if pss, ok := rollup["Pss"]; ok {
		return pss, rollup["SwapPss"]
	}
	status := r.keyed(dir + "/status")
	return status["VmRSS"], status["VmSwap"]
}

type member struct {
	p      *process
	of     owner
	tool   tool
	chat   int
	ramKB  int64
	swapKB int64
	cores  float64
	wakes  float64 // per second
}

// mayWake reports whether waking often is this process's own fault to mend:
// services and resident scripts, not agents, browsers or the engine.
func mayWake(c *census, p *process, of owner, now float64) bool {
	if c.isAgent(p) || of.kind == "browser" || of.kind == "engine" || of.kind == "container" {
		return false
	}
	return of.kind == "service" || c.tools[p.pid].script && now-float64(p.start)/ticksPerSecond > residentSeconds
}

type checkupGroup struct {
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	RAMMB  int    `json:"ram_mb"`
	SwapMB int    `json:"swap_mb"`
	CPU    int    `json:"cpu_percent"` // of one core
	Copies int    `json:"copies"`
	Chats  int    `json:"chats"`

	ramKB, swapKB, largestKB int64
	cores                    float64
}

type finding struct {
	Kind    string `json:"kind"`
	Name    string `json:"name,omitempty"`
	Found   string `json:"found"`
	Do      string `json:"do"`
	Saves   string `json:"saves"`
	SavesMB int    `json:"saves_mb,omitempty"`
}

type checkupReport struct {
	Scope     string          `json:"scope"` // "chat" or "all"
	Processes int             `json:"processes"`
	RAMMB     int             `json:"ram_mb"`
	SwapMB    int             `json:"swap_mb"`
	CPU       int             `json:"cpu_percent"`
	Groups    []*checkupGroup `json:"groups"`
	Docker    *dockerReport   `json:"docker,omitempty"`
	Findings  []finding       `json:"findings"`
}

// lookAround is the whole pass. ok is false outside a chat when only one is asked.
func lookAround(cfg config, all bool) (report checkupReport, ok bool) {
	agents := append(slices.Clone(cfg.ProcessNames), otherAgents...)
	r := newReader()
	report = checkupReport{Scope: "chat", Findings: []finding{}}
	var docker *dockerFacts
	if all {
		report.Scope = "all"
		docker = askDocker()
	}

	since := int64(r.now() * ticksPerSecond)
	began := sampleClock()
	first := r.takeCensus(agents)
	chat := 0
	if !all {
		if chat = first.table.chatOf(os.Getppid(), agents); chat == 0 {
			return report, false
		}
	}
	now := r.now()
	switches := map[int]map[string]int64{}
	cgroups := map[string]cgroupCPU{}
	for pid, p := range first.table {
		of := first.belongs(p)
		if mayWake(first, p, of, now) {
			switches[pid] = r.switchCounts(pid)
		}
		if _, seen := cgroups[of.cgroup]; of.cgroup != "" && !seen {
			cgroups[of.cgroup] = r.cgroupCPU(of.cgroup)
		}
	}
	samplePause(lookApart - sampleClock().Sub(began))
	elapsed := max(sampleClock().Sub(began).Seconds(), 0.001)
	second := r.takeCensus(agents)
	now = r.now()

	scope := second.table
	if !all {
		scope = processTable{}
		for _, pid := range descendants(second.table.children(), []int{chat}, nil) {
			if p := second.table[pid]; p != nil {
				scope[pid] = p
			}
		}
	}
	used := ticksUsed(first.table, second.table, since)
	var members []*member
	byPID := map[int]*member{}
	for pid, p := range scope {
		m := &member{p: p, of: second.belongs(p), tool: second.tools[pid], chat: second.table.chatOf(pid, agents)}
		m.cores = float64(used[pid]) / ticksPerSecond / elapsed
		if before, ok := switches[pid]; ok {
			var woke int64
			for thread, count := range r.switchCounts(pid) {
				if was, ok := before[thread]; ok {
					woke += max(0, count-was)
				}
			}
			m.wakes = float64(woke) / elapsed
		}
		members, byPID[pid] = append(members, m), m
	}
	slices.SortFunc(members, func(a, b *member) int { return byStart(a.p, b.p) })

	// smaps_rollup walks the page tables: a few at once, and after the looks.
	var wait sync.WaitGroup
	slots := make(chan struct{}, 8)
	for _, m := range members {
		wait.Add(1)
		slots <- struct{}{}
		go func() {
			defer func() { <-slots; wait.Done() }()
			m.ramKB, m.swapKB = (&reader{root: r.root}).memoryOf(m.p.pid)
		}()
	}
	wait.Wait()

	report.Processes = len(members)
	groups := groupUp(members, byPID)
	// A container is its cgroup.
	for _, m := range members {
		first, counted := cgroups[m.of.cgroup]
		if !counted {
			continue
		}
		delete(cgroups, m.of.cgroup)
		g := groups[[2]string{"container", m.of.name}]
		g.ramKB = r.cgroupMemoryKB(m.of.cgroup)
		swap, _ := r.number(m.of.cgroup + "/memory.swap.current")
		g.swapKB = swap / 1024
		last := r.cgroupCPU(m.of.cgroup)
		if seconds := last.at.Sub(first.at).Seconds(); seconds > 0 {
			g.cores = float64(max(0, last.usec-first.usec)) / 1e6 / seconds
		}
	}
	var ram, swap int64
	var cores float64
	for _, g := range groups {
		g.RAMMB, g.SwapMB, g.CPU = int(g.ramKB/1024), int(g.swapKB/1024), percent(g.cores)
		ram, swap, cores = ram+g.ramKB, swap+g.swapKB, cores+g.cores
		report.Groups = append(report.Groups, g)
	}
	report.RAMMB, report.SwapMB, report.CPU = int(ram/1024), int(swap/1024), percent(cores)

	report.Findings = append(report.Findings, duplicated(groups)...)
	report.Findings = append(report.Findings, hot(members, now)...)
	report.Findings = append(report.Findings, waking(members)...)
	report.Findings = append(report.Findings, scripts(second, members, now)...)
	if docker != nil {
		var found []finding
		report.Docker, found = docker.judge(r, members, report.Groups)
		report.Findings = append(report.Findings, found...)
	}
	slices.SortFunc(report.Groups, func(a, b *checkupGroup) int {
		return cmp.Or(cmp.Compare(b.ramKB+b.swapKB, a.ramKB+a.swapKB), cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Name, b.Name))
	})
	return report, true
}

func percent(cores float64) int { return int(math.Round(cores * 100)) }

// groupUp adds up the members. A copy is a topmost process of its group: a launcher,
// its shell and its program are one.
func groupUp(members []*member, byPID map[int]*member) map[[2]string]*checkupGroup {
	key := func(m *member) [2]string { return [2]string{m.of.kind, m.of.name} }
	groups := map[[2]string]*checkupGroup{}
	copies := map[int]int64{} // memory of each copy, by its top process
	chats := map[[2]string]map[int]bool{}
	for _, m := range members {
		g := groups[key(m)]
		if g == nil {
			g = &checkupGroup{Kind: m.of.kind, Name: m.of.name}
			groups[key(m)], chats[key(m)] = g, map[int]bool{}
		}
		top, seen := m, map[int]bool{}
		for up := byPID[top.p.ppid]; up != nil && key(up) == key(m) && !seen[up.p.pid]; up = byPID[up.p.ppid] {
			seen[up.p.pid], top = true, up
		}
		if _, known := copies[top.p.pid]; !known {
			g.Copies++
		}
		copies[top.p.pid] += m.ramKB + m.swapKB
		g.largestKB = max(g.largestKB, copies[top.p.pid])
		g.ramKB, g.swapKB, g.cores = g.ramKB+m.ramKB, g.swapKB+m.swapKB, g.cores+m.cores
		if m.chat != 0 {
			chats[key(m)][m.chat] = true
			g.Chats = len(chats[key(m)])
		}
	}
	return groups
}

// --- findings ---

// biggest sorts by weight and keeps the first few.
func biggest[T any](list []T, few int, weight func(T) float64, name func(T) string) []T {
	slices.SortFunc(list, func(a, b T) int { return cmp.Or(cmp.Compare(weight(b), weight(a)), cmp.Compare(name(a), name(b))) })
	return list[:min(few, len(list))]
}

func duplicated(groups map[[2]string]*checkupGroup) (found []finding) {
	var servers []*checkupGroup
	for _, g := range groups {
		if g.Kind == "mcp" && g.Copies > 1 {
			servers = append(servers, g)
		}
	}
	saved := func(g *checkupGroup) float64 { return float64(g.ramKB + g.swapKB - g.largestKB) }
	for _, g := range biggest(servers, 4, saved, func(g *checkupGroup) string { return g.Name }) {
		mb := int(saved(g) / 1024)
		found = append(found, finding{"mcp duplicated", g.Name,
			fmt.Sprintf("MCP server %s runs %d times in %d chat(s), %s in all", g.Name, g.Copies, g.Chats, sizeOf(int((g.ramKB+g.swapKB)/1024))),
			"one shared server, or turn it off where it is not used", "about " + sizeOf(mb), mb})
	}
	return found
}

func ageOf(seconds float64) string {
	switch {
	case seconds >= 2*86400:
		return fmt.Sprintf("%.0f days", seconds/86400)
	case seconds >= 3600:
		return fmt.Sprintf("%.1f h", seconds/3600)
	}
	return fmt.Sprintf("%.0f min", seconds/60)
}

func (m *member) where() string {
	switch m.of.kind {
	case "program":
		return ""
	case "chat", "subagent":
		return " (of a " + m.of.kind + ")"
	}
	return " (" + m.of.kind + " " + m.of.name + ")"
}

func hot(members []*member, now float64) (found []finding) {
	average := func(m *member) float64 {
		return float64(m.p.cpuTicks) / ticksPerSecond / max(now-float64(m.p.start)/ticksPerSecond, 1)
	}
	var busy []*member
	for _, m := range members {
		if now-float64(m.p.start)/ticksPerSecond > residentSeconds && average(m) >= hotCores && m.cores >= hotCores {
			busy = append(busy, m)
		}
	}
	for _, m := range biggest(busy, 3, func(m *member) float64 { return m.cores }, func(m *member) string { return m.tool.name }) {
		found = append(found, finding{Kind: "high cpu", Name: m.tool.name,
			Found: fmt.Sprintf("%s%s (pid %d) takes %d %% of a core now and %d %% on average for %s", m.tool.name, m.where(), m.p.pid,
				percent(m.cores), percent(average(m)), ageOf(now-float64(m.p.start)/ticksPerSecond)),
			Do:    "see what it is doing; stop it if nobody waits for it",
			Saves: fmt.Sprintf("about %d %% of a core", percent(m.cores))})
	}
	return found
}

func waking(members []*member) (found []finding) {
	type waker struct {
		name         string
		wakes, cores float64
	}
	byName := map[string]*waker{}
	for _, m := range members {
		name := "script " + m.tool.name
		if m.of.kind == "service" {
			name = "service " + m.of.name
		} else if !m.tool.script {
			continue
		}
		if byName[name] == nil {
			byName[name] = &waker{name: name}
		}
		byName[name].wakes, byName[name].cores = byName[name].wakes+m.wakes, byName[name].cores+m.cores
	}
	var often []*waker
	for _, w := range byName {
		if w.wakes >= wakesPerSecond && w.cores < calmCores {
			often = append(often, w)
		}
	}
	for _, w := range biggest(often, 5, func(w *waker) float64 { return w.wakes }, func(w *waker) string { return w.name }) {
		found = append(found, finding{Kind: "wakes often", Name: w.name,
			Found: fmt.Sprintf("%s wakes %.0f times a second to do %d %% of a core", w.name, w.wakes, percent(w.cores)),
			Do:    "have it wait for events or poll less often; stop it if unused",
			Saves: fmt.Sprintf("about %.0f wake-ups a second (battery and heat)", w.wakes)})
	}
	return found
}

// mine: the user's own process. Nobody rewrites what the system brings.
func (r *reader) mine(pid int) bool {
	info, err := os.Stat(r.path("proc/" + strconv.Itoa(pid)))
	if err != nil {
		return false
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(owner.Uid) == os.Getuid()
}

func scripts(c *census, members []*member, now float64) (found []finding) {
	type script struct {
		name  string
		kb    int64
		count int
		age   float64
	}
	byName := map[string]*script{}
	for _, m := range members {
		age := now - float64(m.p.start)/ticksPerSecond
		if !m.tool.script || !c.r.mine(m.p.pid) || c.isAgent(m.p) || oneOf(m.of.kind, "mcp browser engine container") ||
			age <= residentSeconds || m.ramKB+m.swapKB < scriptMB*1024 {
			continue
		}
		s := byName[m.tool.name]
		if s == nil {
			s = &script{name: m.tool.name}
			byName[m.tool.name] = s
		}
		s.kb, s.count, s.age = s.kb+m.ramKB+m.swapKB, s.count+1, max(s.age, age)
	}
	var list []*script
	for _, s := range byName {
		list = append(list, s)
	}
	for _, s := range biggest(list, 4, func(s *script) float64 { return float64(s.kb) }, func(s *script) string { return s.name }) {
		mb := int(s.kb / 1024)
		saved := mb - goProgramMB*s.count
		found = append(found, finding{"resident script", s.name,
			fmt.Sprintf("script %s stays on (%d process(es), %s), %s", s.name, s.count, ageOf(s.age), sizeOf(mb)),
			fmt.Sprintf("worth it only if it is your own tool: a small program in Go takes about %d MB", goProgramMB),
			"about " + sizeOf(saved), saved})
	}
	return found
}

// --- text ---

func sizeOf(mb int) string {
	if mb >= 1024 {
		return fmt.Sprintf("%.1f GB", float64(mb)/1024)
	}
	return fmt.Sprintf("%d MB", mb)
}

func (report checkupReport) print(out io.Writer) {
	what := "this chat and what it started (--all: the whole machine)"
	if report.Scope == "all" {
		what = "the whole machine"
	}
	fmt.Fprintf(out, "agent-peace checkup: %s. Nothing was changed.\n", what)
	fmt.Fprintf(out, "%d processes take %s of RAM and %s of swap, %d %% of a core now (100 %% = one core).\n\n",
		report.Processes, sizeOf(report.RAMMB), sizeOf(report.SwapMB), report.CPU)

	row := func(ram, swap, cpu int, copies, chats, what string) {
		fmt.Fprintf(out, "%9s %9s %5s %6s %5s  %s\n", sizeOf(ram), sizeOf(swap), strconv.Itoa(cpu)+" %", copies, chats, what)
	}
	fmt.Fprintf(out, "%9s %9s %5s %6s %5s  %s\n", "RAM", "swap", "CPU", "copies", "chats", "what")
	shown, rest, ram, swap, cpu := 0, 0, 0, 0, 0
	var containers []string
	for _, g := range report.Groups {
		if g.Kind == "container" && report.Docker != nil {
			containers = append(containers, fmt.Sprintf("%s %s %d %%", g.Name, sizeOf(g.RAMMB+g.SwapMB), g.CPU))
			continue
		}
		if shown < tableRows {
			shown++
			row(g.RAMMB, g.SwapMB, g.CPU, strconv.Itoa(g.Copies), strconv.Itoa(g.Chats), g.Kind+" "+g.Name)
			continue
		}
		rest, ram, swap, cpu = rest+1, ram+g.RAMMB, swap+g.SwapMB, cpu+g.CPU
	}
	if rest > 0 {
		row(ram, swap, cpu, "-", "-", fmt.Sprintf("%d smaller groups together", rest))
	}
	if report.Docker != nil {
		report.Docker.print(out, containers)
	}
	if len(report.Findings) == 0 {
		fmt.Fprintln(out, "\nNothing stands out.")
		return
	}
	fmt.Fprintln(out, "\nFindings:")
	for _, f := range report.Findings {
		fmt.Fprintf(out, "- %s.\n    %s. Saves: %s.\n", f.Found, strings.ToUpper(f.Do[:1])+f.Do[1:], f.Saves)
	}
}
