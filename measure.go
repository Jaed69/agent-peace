package main

// `measure` and `compare`: run commands and see what they take. Only when asked.

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
)

const (
	firstPause  = 5 * time.Millisecond  // between two looks at the memory, at first
	lastPause   = 50 * time.Millisecond // and from 2 s on
	costShare   = 20                    // at least this many times what a look cost
	stopWait    = 5 * time.Second       // from SIGTERM to SIGKILL
	enoughLooks = 10                    // fewer may miss the peak of a small program
	drainWait   = 200 * time.Millisecond
	tailBytes   = 2048 // of the error lines of a command that failed
	busyCPU     = 10   // CPU pressure above this: the numbers may be high
	// The kernel counts pages roughly, and our own peak grows a little while a
	// child starts: seen up to 2 MB.
	ourNoiseKB = 4096
)

var errInterrupted = errors.New("interrupted")

// evaluation is what `measure` or `compare` was asked to do.
type evaluation struct {
	runs, seconds int
	name          string
	json          bool
	argv          []string // measure: the command
	texts         []string // compare: the commands, as typed
}

func parseEvaluation(verb string, args []string) (e evaluation, ok bool) {
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; {
		case arg == "--json":
			e.json = true
		case verb == "measure" && arg == "--":
			e.argv = args[i+1:]
			i = len(args)
		case arg == "--runs" || arg == "--seconds" || arg == "--name" && verb == "measure":
			if i+1 == len(args) {
				return e, false
			}
			i++
			number, err := strconv.Atoi(args[i])
			switch {
			case arg == "--name":
				e.name = args[i]
				if length := len([]rune(e.name)); length < 1 || length > 60 || strings.ContainsFunc(e.name, unicode.IsControl) {
					return e, false
				}
			case err != nil || number < 1 || arg == "--runs" && number > 100 || arg == "--seconds" && number > 3600:
				return e, false
			case arg == "--runs":
				e.runs = number
			default:
				e.seconds = number
			}
		case verb == "compare" && !strings.HasPrefix(arg, "-"):
			e.texts = append(e.texts, arg)
		default:
			return e, false
		}
	}
	if e.runs == 0 { // repeating a command may have effects: only `compare` does it unasked
		e.runs = 1
		if verb == "compare" && e.seconds == 0 {
			e.runs = 5
		}
	}
	return e, verb == "measure" && len(e.argv) > 0 || verb == "compare" && len(e.texts) > 1
}

// evaluated returns the commands that `measure` or `compare` would run, so that
// a typed one takes its turn as they would alone. words come from normalise.
func evaluated(words []string) (commands [][]string) {
	if len(words) < 2 || words[0] != "agent-peace" {
		return nil
	}
	switch words[1] {
	case "measure":
		if i := slices.Index(words, "--"); i >= 0 {
			return [][]string{words[i+1:]}
		}
	case "compare":
		for _, text := range positionals(words[2:], "--runs --seconds") {
			commands = append(commands, splitCommands(text)...)
		}
	}
	return commands
}

func wrongUsage(verb string, args []string, errOut io.Writer) int {
	fmt.Fprintf(errOut, "agent-peace: wrong usage: %q. See: agent-peace help\n", strings.Join(append([]string{verb}, args...), " "))
	return 2
}

// --- running a command ---

// oneRun is what one run of a command took.
type oneRun struct {
	measured
	inContainer   bool   // some of it ran in a container
	code          int    // exit code; 0 if it was stopped by us
	errors        string // its last error lines, if it failed
	stopped       bool   // by us, after --seconds
	containerLeft bool
	output        [sha256.Size]byte // of what it printed; only with hashOutput
}

type bench struct {
	signals    chan os.Signal
	proc       *reader // the real machine: AGENT_PEACE_ROOT is a fake one for tests
	seconds    int
	hashOutput bool
}

func newBench(seconds int) *bench {
	b := &bench{signals: make(chan os.Signal, 4), proc: &reader{root: "/"}, seconds: seconds}
	for _, s := range []os.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		if !signal.Ignored(s) { // under nohup it stays ignored
			signal.Notify(b.signals, s)
		}
	}
	return b
}

func (b *bench) interrupted() bool {
	select {
	case <-b.signals:
		return true
	default:
		return false
	}
}

// tail keeps the last bytes written.
type tail struct {
	data []byte
	cut  bool
}

func (t *tail) Write(p []byte) (int, error) {
	t.data = append(t.data, p...)
	if over := len(t.data) - tailBytes; over > 0 {
		t.data, t.cut = append(t.data[:0], t.data[over:]...), true
	}
	return len(p), nil
}

func (t *tail) lines() string {
	text := string(t.data)
	if _, rest, found := strings.Cut(text, "\n"); t.cut && found && rest != "" {
		text = rest
	}
	return strings.TrimRight(text, "\n")
}

// capture returns a pipe end for a child and copies what it writes there into
// into. finish waits only a moment: a process left behind may keep it open.
func capture(into io.Writer) (*os.File, func(), error) {
	read, write, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	done := make(chan struct{})
	go func() { _, _ = io.Copy(into, read); close(done) }()
	return write, sync.OnceFunc(func() {
		write.Close()
		_ = read.SetReadDeadline(time.Now().Add(drainWait))
		<-done
		read.Close()
	}), nil
}

// tree is pid and everything below it.
func (r *reader) tree(pid int) []int {
	if _, err := os.Stat(r.path("proc/thread-self/children")); err != nil {
		return descendants(r.processes().children(), []int{pid}, nil)
	}
	pids := []int{pid}
	for i := 0; i < len(pids); i++ {
		tasks := "proc/" + strconv.Itoa(pids[i]) + "/task"
		for _, task := range r.list(tasks) {
			for _, child := range strings.Fields(string(r.read(tasks + "/" + task + "/children"))) {
				if n, err := strconv.Atoi(child); err == nil {
					pids = append(pids, n)
				}
			}
		}
	}
	return pids
}

// usedSoFar is the CPU and the writes of live processes and of those they waited for.
func (r *reader) usedSoFar(pids []int) (cpuSeconds, writtenMB float64) {
	for _, pid := range pids {
		if p := r.process(pid); p != nil {
			cpuSeconds += float64(p.cpuTicks+p.childTicks) / ticksPerSecond
		}
		writtenMB += float64(r.keyed("proc/" + strconv.Itoa(pid) + "/io")["write_bytes"]) / (1 << 20)
	}
	return cpuSeconds, writtenMB
}

// signalGroup sends sig to a whole process group, and kills what is left of it
// after a while. It fails if we may not: a command run with sudo is not ours.
func signalGroup(group int, sig syscall.Signal) error {
	_ = syscall.Kill(-group, sig)
	for deadline := time.Now().Add(stopWait); !errors.Is(syscall.Kill(-group, 0), syscall.ESRCH); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			if err := syscall.Kill(-group, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
				return fmt.Errorf("could not stop process %d, which is still running: %w", group, err)
			}
			return nil
		}
	}
	return nil
}

// run runs one command once. An error means it could not start or we were told
// to stop; how the command itself ended is in the result.
func (b *bench) run(argv []string, withContainers bool) (result oneRun, err error) {
	cmd := exec.Command(argv[0], argv[1:]...)
	// Its own group, so that all of it can be stopped. If we are killed it is told
	// to end; the kernel ties that to the thread that starts it.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGTERM}
	var errorLines tail
	stderr, finishErrors, err := capture(&errorLines)
	if err != nil {
		return result, err
	}
	defer finishErrors()
	cmd.Stderr = stderr
	hash, finishOutput := sha256.New(), func() {}
	if b.hashOutput {
		var stdout *os.File
		if stdout, finishOutput, err = capture(hash); err != nil {
			return result, err
		}
		cmd.Stdout = stdout
	}
	defer finishOutput()

	var around *containers
	if withContainers {
		around = watchContainers()
	}
	if b.interrupted() {
		return result, errInterrupted
	}
	// A child of Go starts on our own memory, so its peak as the kernel tells it is
	// never below ours: only above that is it the child's.
	floorKB := b.proc.keyed("proc/self/status")["VmHWM"]
	began := time.Now()
	if err := cmd.Start(); err != nil {
		return result, err
	}
	ended := make(chan time.Duration, 1)
	go func() { _ = cmd.Wait(); ended <- time.Since(began) }()

	pid := cmd.Process.Pid
	var peakKB, nowKB int64
	look := func() {
		nowKB = b.proc.memoryKB(b.proc.tree(pid))
		if around != nil {
			nowKB += around.look()
		}
		peakKB = max(peakKB, nowKB)
	}
	var half, full <-chan time.Time
	if b.seconds > 0 {
		length := time.Duration(b.seconds) * time.Second
		half, full = time.After(length/2), time.After(length)
	}
	var before processTable
	var beforeAt time.Time
	var since int64
	var beforeContainers float64
	var elapsed time.Duration
	looks, next := 0, time.NewTimer(0)
	for running := true; running; {
		select {
		case elapsed = <-ended:
			running = false
		case received := <-b.signals:
			if err := signalGroup(pid, received.(syscall.Signal)); err != nil {
				return result, err
			}
			<-ended
			if around != nil {
				around.look()
				result.containerLeft = around.running
			}
			return result, errInterrupted
		case <-half:
			since, beforeAt = int64(b.proc.now()*ticksPerSecond), time.Now()
			before = b.proc.processes()
			if around != nil {
				beforeContainers, _ = around.used()
			}
		case <-full:
			look()
			elapsed = time.Since(began)
			after := b.proc.processes()
			used := float64(busyTicks(before, after, []int{pid}, since)) / ticksPerSecond
			result.CPUSeconds, result.WrittenMB = b.proc.usedSoFar(descendants(after.children(), []int{pid}, nil))
			if around != nil {
				now, _ := around.used()
				used += now - beforeContainers
			}
			result.Rest = &atRest{Cores: round(used/time.Since(beforeAt).Seconds(), 4), MemoryMB: round(float64(nowKB)/1024, 1)}
			result.stopped, running = true, false
			if err := signalGroup(pid, syscall.SIGTERM); err != nil {
				return result, err
			}
			<-ended
		case <-next.C:
			start := time.Now()
			look()
			looks++
			// Quickly at first, so that a short command is seen; then slower.
			pause := firstPause + time.Duration(float64(lastPause-firstPause)*min(time.Since(began).Seconds()/2, 1))
			next.Reset(max(pause, costShare*time.Since(start)))
		}
	}

	state := cmd.ProcessState
	usage := state.SysUsage().(*syscall.Rusage)
	if !result.stopped {
		result.CPUSeconds = (state.UserTime() + state.SystemTime()).Seconds()
		result.WrittenMB = float64(usage.Oublock) * 512 / (1 << 20)
		if status := state.Sys().(syscall.WaitStatus); status.Signaled() {
			result.code = 128 + int(status.Signal())
		} else {
			result.code = status.ExitStatus()
		}
		if b.seconds > 0 {
			_ = signalGroup(pid, syscall.SIGTERM) // what a program that was to stay on left behind
		}
	}
	if usage.Maxrss > floorKB+ourNoiseKB {
		peakKB = max(peakKB, usage.Maxrss)
	} else if looks < enoughLooks && peakKB < floorKB {
		peakKB = 0 // too short: the looks may all have missed its peak
	}
	if around != nil {
		around.look()
		cpu, written := around.used()
		result.CPUSeconds += cpu
		result.WrittenMB += written
		result.containerLeft = around.running
		result.inContainer = len(around.seen) > 0
	}
	if peakKB == 0 { // whatever it took is within what the kernel says
		peakKB, result.MemoryBelow = max(floorKB, usage.Maxrss), true
	}
	result.Seconds, result.MemoryMB = elapsed.Seconds(), float64(peakKB)/1024
	finishErrors()
	finishOutput()
	hash.Sum(result.output[:0])
	if result.code != 0 {
		result.errors = errorLines.lines()
	}
	if b.interrupted() {
		return result, errInterrupted
	}
	return result, nil
}

// --- containers ---

// containers follows the containers that appear while a command runs. Their
// cgroups go away with them, so the last values seen are kept.
type containers struct {
	r       *reader
	old     []string
	seen    map[string]containerUse
	running bool // one of them was there at the last look
}

type containerUse struct{ usec, written int64 }

// usesContainers reports a command of a container engine, also inside `sh -c`.
func usesContainers(words []string) bool {
	words = normalise(words)
	if len(words) == 0 {
		return false
	}
	if script, ok := shellScript(words); ok {
		return slices.ContainsFunc(splitCommands(script), usesContainers)
	}
	return oneOf(words[0], "docker docker-compose podman")
}

func watchContainers() *containers {
	c := &containers{r: newReader(), seen: map[string]containerUse{}}
	c.old = c.find()
	return c
}

func (c *containers) find() (found []string) {
	for _, slice := range []string{"*.slice", "*.slice/*", "user.slice/user-*.slice/user@*.service/*.slice"} {
		for _, scope := range []string{"docker-*.scope", "libpod-*.scope"} {
			matches, _ := filepath.Glob(c.r.path("sys/fs/cgroup/" + slice + "/" + scope))
			for _, match := range matches {
				if name, err := filepath.Rel(c.r.root, match); err == nil {
					found = append(found, name)
				}
			}
		}
	}
	return found
}

// look returns the memory of the new containers that are there now.
func (c *containers) look() (memoryKB int64) {
	c.running = false
	for _, cgroup := range c.find() {
		if slices.Contains(c.old, cgroup) {
			continue
		}
		c.running = true
		use := c.seen[cgroup]
		use.usec = max(use.usec, c.r.keyed(cgroup + "/cpu.stat")["usage_usec"])
		var written int64
		for _, field := range strings.Fields(string(c.r.read(cgroup + "/io.stat"))) {
			if value, ok := strings.CutPrefix(field, "wbytes="); ok {
				bytes, _ := strconv.ParseInt(value, 10, 64)
				written += bytes
			}
		}
		use.written = max(use.written, written)
		c.seen[cgroup] = use
		memoryKB += c.r.cgroupMemoryKB(cgroup)
	}
	return memoryKB
}

func (c *containers) used() (cpuSeconds, writtenMB float64) {
	for _, use := range c.seen {
		cpuSeconds += float64(use.usec) / 1e6
		writtenMB += float64(use.written) / (1 << 20)
	}
	return cpuSeconds, writtenMB
}

// --- measure ---

// commandFailed says why nothing can be told about a command.
func commandFailed(errOut io.Writer, what string, code int, errorLines string) {
	fmt.Fprintf(errOut, "agent-peace: %s failed (exit %d); not compared and not saved.\n", what, code)
	if errorLines != "" {
		fmt.Fprintf(errOut, "Its last error lines:\n  %s\n", strings.ReplaceAll(errorLines, "\n", "\n  "))
	}
}

// notRun reports a run that did not happen and returns the exit code.
func notRun(errOut io.Writer, program string, err error) int {
	switch {
	case errors.Is(err, errInterrupted):
		fmt.Fprintln(errOut, "agent-peace: interrupted; nothing was saved.")
		return 130
	case errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist):
		fmt.Fprintf(errOut, "agent-peace: command not found: %s\n", program)
		return 127
	}
	fmt.Fprintf(errOut, "agent-peace: cannot run %s: %v\n", program, err)
	return 126
}

func save(errOut io.Writer, added []measured) {
	if err := saveMeasures(added); err != nil {
		fmt.Fprintf(errOut, "agent-peace: could not save the result: %v\n", err)
	}
}

func busy() bool { return newReader().pressure("cpu") > busyCPU }

func runMeasure(args []string, out, errOut io.Writer) int {
	e, ok := parseEvaluation("measure", args)
	if !ok {
		return wrongUsage("measure", args, errOut)
	}
	b := newBench(e.seconds)
	// Asked before: afterwards the command's own work would count.
	wasBusy, containerUse := busy(), usesContainers(e.argv)
	left := false
	leftBehind := func() {
		if left {
			fmt.Fprintln(errOut, leftNote)
		}
	}
	var runs []oneRun
	for range e.runs {
		r, err := b.run(e.argv, containerUse)
		left = left || r.containerLeft
		if err != nil {
			leftBehind()
			return notRun(errOut, e.argv[0], err)
		}
		if r.code != 0 {
			commandFailed(errOut, "the command", r.code, r.errors)
			leftBehind()
			return r.code
		}
		runs = append(runs, r)
	}
	now := summarise(runs)
	now.Name, now.Command = e.name, ""
	if e.name == "" {
		now.Name, now.Command = commandName(e.argv), hashOf(e.argv...)
	}
	var before *measured
	for _, m := range readMeasures() {
		if m.Group == "" && m.Project == now.Project && m.Name == now.Name && m.Command == now.Command &&
			(m.Rest == nil) == (now.Rest == nil) { // one left running is another question
			before = &m
		}
	}

	notes := errOut // with --json, nothing but the object on stdout
	if e.json {
		printJSON(out, struct {
			*runsResult
			Busy   bool      `json:"busy"`
			Before *measured `json:"before"`
		}{now, wasBusy, before})
	} else {
		printMeasure(out, now, before)
		notes = out
	}
	if e.seconds > 0 && slices.ContainsFunc(runs, func(r oneRun) bool { return !r.stopped }) {
		fmt.Fprintf(notes, "It ended by itself before the %d s: measured like any command.\n", e.seconds)
	}
	if containerUse {
		fmt.Fprintln(notes, containerNote)
		if left {
			fmt.Fprintln(notes, leftNote)
		}
	}
	if wasBusy && !e.json {
		fmt.Fprintln(out, busyNote)
	}
	save(errOut, []measured{now.measured})
	return 0
}

// --- compare ---

// contender is one of the commands being compared.
type contender struct {
	text   string
	argv   []string
	runs   []oneRun
	code   int    // of the run that failed
	errors string // and its last error lines
	result *runsResult
}

// shellArgv runs a text with sh. A plain command replaces the shell, so that the
// shell does not count.
func shellArgv(text string) []string {
	words := strings.Fields(text)
	if len(words) > 0 && !strings.ContainsAny(text, "|&;<>()$`\n") && !assignment.MatchString(words[0]) {
		if _, err := exec.LookPath(words[0]); err == nil { // not a builtin such as `exit`
			text = "exec " + text
		}
	}
	return []string{"sh", "-c", text}
}

// commandName is the program and subcommand, never an argument.
func commandName(words []string) string {
	words = dropPrefixWords(words)
	if program := normalise(words); len(program) > 0 && !strings.ContainsAny(program[0], " \t\n=") {
		return jobName(words)
	}
	if len(words) == 0 {
		return "command"
	}
	return filepath.Base(words[0]) // e.g. `python3 -c`
}

// textName is the program a text runs, never an argument.
func textName(text string) string {
	for _, words := range splitCommands(text) {
		if name := commandName(words); name != "cd" {
			return name
		}
	}
	return "command"
}

func runCompare(args []string, out, errOut io.Writer) int {
	e, ok := parseEvaluation("compare", args)
	if !ok {
		return wrongUsage("compare", args, errOut)
	}
	b := newBench(e.seconds)
	b.hashOutput = e.seconds == 0
	wasBusy := busy()
	list := make([]contender, len(e.texts))
	containerUse := false
	for i, text := range e.texts {
		list[i] = contender{text: text, argv: shellArgv(text)}
		containerUse = containerUse || usesContainers(list[i].argv)
	}
	left := false
	for range e.runs { // turn by turn, so that what changes meanwhile touches all alike
		for i := range list {
			c := &list[i]
			if c.code != 0 {
				continue
			}
			r, err := b.run(c.argv, usesContainers(c.argv))
			left = left || r.containerLeft
			if err != nil {
				if left {
					fmt.Fprintln(errOut, leftNote)
				}
				return notRun(errOut, "sh", err)
			}
			c.code, c.errors = r.code, r.errors
			c.runs = append(c.runs, r)
		}
	}

	group, names := strconv.FormatInt(time.Now().UnixNano(), 36), map[string]int{}
	var added []measured
	var outputs [][sha256.Size]byte
	code := 0
	for i := range list {
		c := &list[i]
		name := textName(c.text)
		if names[name]++; names[name] > 1 {
			name += " #" + strconv.Itoa(names[name])
		}
		if c.code != 0 {
			code = 1
			commandFailed(errOut, fmt.Sprintf("command %d", i+1), c.code, c.errors)
			c.result = &runsResult{measured: measured{Name: name}}
			continue
		}
		c.result = summarise(c.runs)
		c.result.Name, c.result.Command, c.result.Group = name, hashOf("sh", c.text), group
		added = append(added, c.result.measured)
		outputs = append(outputs, c.runs[0].output)
	}
	same := b.hashOutput && len(outputs) > 1 && len(slices.Compact(slices.Clone(outputs))) == 1

	notes := errOut
	if e.json {
		printCompareJSON(out, list, same, wasBusy)
	} else {
		printTable(out, list, e.seconds > 0)
		notes = out
		if b.hashOutput && len(outputs) > 1 && !same {
			fmt.Fprintln(out, "They did not print the same: check that they did the same work.")
		}
	}
	if containerUse {
		fmt.Fprintln(notes, containerNote)
		if left {
			fmt.Fprintln(notes, leftNote)
		}
	}
	if wasBusy && !e.json {
		fmt.Fprintln(out, busyNote)
	}
	if len(added) > 0 {
		save(errOut, added)
	}
	return code
}
