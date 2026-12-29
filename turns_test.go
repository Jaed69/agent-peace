package main

// Heavy turns follow the real cost.

import (
	"bytes"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// --- helpers ---

// job adds a settled cargo build (15 s old at uptime 1000) using the given memory.
func (m *machine) job(pid, pssMB int) {
	m.process(proc{pid: pid, argv: []string{"cargo", "build"}, start: 985, pssKB: pssMB * mb})
}

// busy is a running job that moves its counters: write gets what it has used so
// far, in seconds of one core. Time is not the real one: only the pause between
// the two looks moves it, so what is measured follows from the numbers alone,
// however loaded the machine is. From here on the commands of this sandbox run
// in this process, where that clock is.
func (s *sandbox) busy(cores float64, write func(seconds float64)) {
	write(0)
	s.counters = append(s.counters, func(seconds float64) { write(seconds * cores) })
}

// here runs a command of the CLI in this process, on the clock of busy.
func (s *sandbox) here(cmd *exec.Cmd) result {
	s.t.Helper()
	for _, key := range []string{"XDG_CONFIG_HOME", "XDG_STATE_HOME"} {
		s.t.Setenv(key, "") // the sandbox's HOME decides, as in a command of its own
	}
	for key, value := range s.env {
		if key != "PATH" && key != "AGENT_PEACE_AS_CLI" {
			s.t.Setenv(key, value)
		}
	}
	if cmd.Dir != "" {
		before, err := os.Getwd()
		if err != nil || os.Chdir(cmd.Dir) != nil {
			s.t.Fatal(cmd.Dir, err)
		}
		defer func() { _ = os.Chdir(before) }()
	}
	clock, pause := sampleClock, samplePause
	defer func() { sampleClock, samplePause = clock, pause }()
	sampleClock = func() time.Time { return time.Time{}.Add(s.elapsed) }
	samplePause = func(wait time.Duration) {
		s.elapsed += max(wait, 0)
		for _, count := range s.counters {
			count(s.elapsed.Seconds())
		}
	}
	var out, errOut bytes.Buffer
	code := run(cmd.Args[1:], cmd.Stdin, &out, &errOut)
	return result{code, out.String(), errOut.String()}
}

// burn makes a process use that many cores.
func (m *machine) burn(p proc, cores float64) {
	m.s.busy(cores, func(seconds float64) {
		p.cpuTicks = int(math.Round(seconds * ticksPerSecond))
		m.process(p)
	})
}

const scope = "system.slice/docker-%s.scope"

// container adds a shim and its first process, in a cgroup of its own.
func (m *machine) container(shim, pid, start int, id string, anonMB int, argv ...string) {
	m.process(proc{pid: shim, argv: []string{"containerd-shim-runc-v2"}, start: start})
	m.process(proc{pid: pid, ppid: shim, argv: argv, start: start})
	dir := fmt.Sprintf(scope, id)
	m.write(fmt.Sprintf("proc/%d/cgroup", pid), "0::/"+dir+"\n")
	m.write("sys/fs/cgroup/"+dir+"/memory.stat", fmt.Sprintf("anon %d\nfile 999999999999\nshmem 0\n", anonMB<<20))
	m.write("sys/fs/cgroup/"+dir+"/cpu.stat", "usage_usec 0\n")
}

type jobStatus struct {
	Name     string  `json:"name"`
	MemoryMB int     `json:"memory_mb"`
	Cores    float64 `json:"cores"`
}

func (s *sandbox) jobs() []jobStatus {
	s.t.Helper()
	var st struct {
		Heavy struct{ Jobs []jobStatus }
	}
	s.parse(s.cli("status", "--json"), &st)
	return st.Heavy.Jobs
}

func (s *sandbox) refused(what string, words ...string) {
	s.t.Helper()
	a := s.heavy("npm test")
	if a.Allowed {
		s.t.Errorf("%s: allowed: %+v", what, a)
		s.forget()
		return
	}
	for _, word := range words {
		if !strings.Contains(a.Reason, word) {
			s.t.Errorf("%s: the reason lacks %q: %q", what, word, a.Reason)
		}
	}
}

func (s *sandbox) admitted(what string) {
	s.t.Helper()
	if a := s.heavy("npm test"); !a.Allowed {
		s.t.Errorf("%s: %+v", what, a)
	}
	s.forget()
}

// --- the conditions for one more turn ---

func TestNothingHeavyAlwaysAllows(t *testing.T) {
	s := newSandbox(t)
	m := s.machine(16*gb, 16, 16*gb*5/100)
	m.pressure("memory", 90)
	m.sensor(0, "coretemp", 99000)
	m.process(proc{pid: 10, argv: []string{"cargo", "build"}, start: 5}) // past its 30 min
	m.uptime(40000)
	s.admitted("nothing running or approved")
}

func TestNoApprovalMayBeWaiting(t *testing.T) { // (a)
	s := newSandbox(t)
	s.idle(32*gb, 16)
	if a := s.heavy("cargo build"); !a.Allowed {
		t.Fatalf("%+v", a)
	}
	s.refused("one approved and not started", "1 ", "not started yet")
}

func TestEveryJobMustBeTenSecondsOld(t *testing.T) { // (a)
	s := newSandbox(t)
	m := s.idle(32*gb, 16)
	m.job(10, 500)
	m.process(proc{pid: 11, argv: []string{"go", "test", "./..."}, start: 996})
	s.refused("4 s old", "4 s", "10 s")
	m.uptime(1006)
	s.admitted("both settled")
}

func TestJobsAreCappedByCores(t *testing.T) { // (b)
	for _, c := range []struct{ cores, cap int }{{4, 1}, {8, 2}, {16, 4}, {64, 4}} {
		s := newSandbox(t)
		m := s.idle(64*gb, c.cores)
		for pid := 10; pid < 10+c.cap-1; pid++ {
			m.job(pid, 100)
		}
		s.admitted(fmt.Sprintf("%d cores, %d running", c.cores, c.cap-1))
		m.job(10+c.cap-1, 100)
		s.refused(fmt.Sprintf("%d cores, %d running", c.cores, c.cap), fmt.Sprintf("%d already running", c.cap), "the most")
	}
}

func TestMemoryForANewJob(t *testing.T) { // (c)
	s := newSandbox(t)
	// 32 GB: 8 GB of reserve.
	m := s.machine(32*gb, 16, 9*gb+512*mb)
	m.job(10, 100)
	s.refused("under the 2 GB minimum", "1.5 GB", "2.0 GB")
	m.memory(11 * gb)
	s.admitted("3 GB over the reserve, a small job")
	m.job(10, 5*1024)
	s.refused("1.2 x 5 GB", "3.0 GB", "6.0 GB")
	m.memory(15 * gb)
	s.admitted("7 GB over the reserve")
	// A container counts too, by its cgroup.
	m.container(20, 21, 985, "abc", 10*1024, "pytest", "-n", "4")
	s.refused("1.2 x 10 GB in a container", "7.0 GB", "12.0 GB")
}

func TestCPUForANewJob(t *testing.T) { // (d)
	for _, c := range []struct {
		cores   float64
		allowed bool
	}{{0.2, true}, {5, true}, {12, false}} {
		s := newSandbox(t)
		m := s.idle(32*gb, 16)
		m.burn(proc{pid: 10, argv: []string{"cargo", "build"}, start: 985}, c.cores)
		if c.allowed {
			s.admitted(fmt.Sprintf("%v of 16 cores", c.cores))
		} else {
			s.refused("12 of 16 cores", "cores", "16")
		}
	}
	// Containers included.
	s := newSandbox(t)
	m := s.idle(32*gb, 16)
	m.container(20, 21, 985, "abc", 100, "pytest", "-n", "4")
	s.busy(12, func(seconds float64) {
		m.write("sys/fs/cgroup/"+fmt.Sprintf(scope, "abc")+"/cpu.stat", fmt.Sprintf("usage_usec %d\n", int(math.Round(seconds*1e6))))
	})
	s.refused("12 cores in a container", "cores")
}

func TestBrakesHoldASecondJob(t *testing.T) { // (e)
	s := newSandbox(t)
	calm := func() *machine {
		m := s.idle(32*gb, 16)
		m.job(10, 100)
		return m
	}
	calm()
	s.admitted("calm")
	calm().pressure("memory", 20)
	s.refused("memory pressure", "high memory pressure (20 %)")
	calm().sensor(0, "coretemp", 95000)
	s.refused("temperature", "95 °C")
	calm().battery(9, "Discharging")
	s.refused("battery", "9 %")
}

func TestConfiguredSlotsStayFixed(t *testing.T) {
	s := newSandbox(t)
	s.config(`{"heavy_slots": 2}`)
	m := s.idle(16*gb, 16)
	m.pressure("memory", 90)
	first, second, third := s.heavy("cargo build"), s.heavy("cargo build"), s.heavy("cargo build")
	if !first.Allowed || !second.Allowed || third.Allowed || third.Limit != 2 {
		t.Errorf("%+v %+v %+v", first, second, third)
	}
}

func TestManyRequestsWhileAJobRunsGetOne(t *testing.T) {
	s := newSandbox(t)
	m := s.idle(64*gb, 32)
	m.job(10, 500)
	for range 3 {
		s.forget()
		var commands []*exec.Cmd
		outputs := make([]bytes.Buffer, 8)
		for i := range outputs {
			cmd := s.command("cargo build", "heavy", "--json")
			cmd.Stdout = &outputs[i]
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			commands = append(commands, cmd)
		}
		allowed := 0
		for i, cmd := range commands {
			_ = cmd.Wait()
			var a reply
			s.parse(result{out: outputs[i].String()}, &a)
			if a.Allowed {
				allowed++
			}
		}
		if allowed != 1 {
			t.Errorf("%d allowed", allowed)
		}
	}
}

// sampledDuring says whether the job's memory was read while ask ran, which
// only the sample does: the file is a FIFO, whose writer gets through only if
// somebody opens it.
func (s *sandbox) sampledDuring(pid int, ask func(), meanwhile ...func()) bool {
	s.t.Helper()
	fifo := filepath.Join(s.root, fmt.Sprintf("proc/%d/smaps_rollup", pid))
	_ = os.Remove(fifo)
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		s.t.Fatal(err)
	}
	read := make(chan struct{})
	go func() {
		defer close(read)
		if file, err := os.OpenFile(fifo, os.O_WRONLY, 0); err == nil {
			for _, act := range meanwhile {
				act()
			}
			_, _ = file.WriteString("Pss: 102400 kB\n")
			file.Close()
		}
	}()
	ask()
	select {
	case <-read:
		return true
	case <-time.After(time.Second):
	}
	release, err := os.OpenFile(fifo, os.O_RDONLY|syscall.O_NONBLOCK, 0) // lets the writer go
	if err != nil {
		s.t.Fatal(err)
	}
	defer release.Close()
	<-read
	return false
}

// The second reading costs 100 ms: only when nothing cheaper has said no.
func TestCPUIsSampledOnlyWhenItDecides(t *testing.T) {
	s := newSandbox(t)
	m := s.idle(32*gb, 16)
	sampled := func() bool {
		s.forget()
		return s.sampledDuring(10, func() { s.heavy("cargo build") })
	}
	m.process(proc{pid: 10, argv: []string{"cargo", "build"}, start: 998})
	if sampled() {
		t.Error("a young job")
	}
	m.process(proc{pid: 10, argv: []string{"cargo", "build"}, start: 985})
	if !sampled() {
		t.Error("a settled job")
	}
	// The approval just granted has not started: nothing to measure for.
	if s.sampledDuring(10, func() { s.heavy("cargo build") }) {
		t.Error("an approval is waiting")
	}
	m.pressure("memory", 90)
	if sampled() {
		t.Error("a brake is on")
	}
}

// --- what is measured ---

// The real program on the real clock. A job's memory is read between the two
// looks at its CPU, so a FIFO there moves its counter at exactly that moment.
func TestCPUIsWhatChangedBetweenTheTwoLooks(t *testing.T) {
	s := newSandbox(t)
	m := s.idle(32*gb, 16)
	job := proc{pid: 10, argv: []string{"cargo", "build"}, start: 985}
	m.process(job)
	var jobs []jobStatus
	s.sampledDuring(10, func() { jobs = s.jobs() }, func() {
		job.cpuTicks = 1000 * ticksPerSecond // more than every core could: all 16
		m.process(job)
	})
	if len(jobs) != 1 || jobs[0].Cores != 16 || jobs[0].MemoryMB != 100 {
		t.Errorf("%+v", jobs)
	}
}

func TestStatusShowsEachJob(t *testing.T) {
	s := newSandbox(t)
	m := s.idle(32*gb, 16)
	m.burn(proc{pid: 10, argv: []string{"pytest", "-n", "4", "--token=hunter2"}, start: 985, pssKB: 300 * mb}, 3)
	m.process(proc{pid: 11, ppid: 10, argv: []string{"python", "worker"}, start: 986, pssKB: 700 * mb})
	jobs := s.jobs()
	if len(jobs) != 1 || jobs[0].Name != "pytest" || jobs[0].MemoryMB != 1000 || jobs[0].Cores != 3 {
		t.Fatalf("%+v", jobs)
	}
	out := s.cli("status").out
	if !strings.Contains(out, "pytest: 1.0 GB, ") || !strings.Contains(out, "cores") || strings.Contains(out, "hunter2") {
		t.Errorf("%s", out)
	}
}

func TestContainerJobIsItsCgroup(t *testing.T) {
	client := []string{"docker", "compose", "run", "--rm", "pruebas"}
	for name, inside := range map[string][]string{
		"recognised inside": {"pytest", "-n", "4"},
		"unknown inside":    {"make", "check"},
	} {
		s := newSandbox(t)
		m := s.idle(32*gb, 16)
		m.process(proc{pid: 10, argv: client, start: 980, pssKB: 40 * mb})
		m.container(20, 21, 985, "abc", 3000, inside...)
		m.container(30, 31, 5, "old", 9000, "postgres") // ran before the client: not this job's
		jobs := s.jobs()
		if len(jobs) != 1 || jobs[0].Name != "docker compose run" || jobs[0].MemoryMB != 3040 {
			t.Errorf("%s: %+v", name, jobs)
		}
	}
	// Without a client, the job inside is the job.
	s := newSandbox(t)
	m := s.idle(32*gb, 16)
	m.container(20, 21, 985, "abc", 3000, "pytest", "-n", "4")
	if jobs := s.jobs(); len(jobs) != 1 || jobs[0].Name != "pytest (container)" || jobs[0].MemoryMB != 3000 {
		t.Errorf("%+v", jobs)
	}
}

// A build step runs under runc, started by dockerd itself, with no shim.
func TestBuildStepBelongsToItsBuild(t *testing.T) {
	s := newSandbox(t)
	m := s.idle(32*gb, 16)
	m.process(proc{pid: 5, argv: []string{"dockerd"}, start: 1})
	m.process(proc{pid: 10, argv: []string{"docker", "build", "."}, start: 980, pssKB: 40 * mb})
	m.process(proc{pid: 20, ppid: 5, argv: []string{"runc"}, start: 985})
	m.process(proc{pid: 21, ppid: 20, argv: []string{"sh"}, start: 985, pssKB: 10 * mb})
	m.process(proc{pid: 22, ppid: 21, argv: []string{"make"}, start: 985, pssKB: 3000 * mb})
	if jobs := s.jobs(); len(jobs) != 1 || jobs[0].Name != "docker build" || jobs[0].MemoryMB != 3050 {
		t.Errorf("%+v", jobs)
	}
}

// --- refusal text ---

func TestHeavyRefusalNamesNoFixedLimit(t *testing.T) {
	e := newExtensionTest(t, `{"allowed":false,"running":1,"limit":4,"reason":"a job is 4 s old"}`)
	e.env["AGENT_PEACE_WAIT_MS"] = "0"
	got := e.play(bash("cargo build"))
	if got[0].Result == nil {
		t.Fatalf("%+v", got)
	}
	reason := got[0].Result.Reason
	if strings.Contains(reason, "fixed limit") || strings.Contains(reason, "limit 4") || !strings.Contains(reason, "a job is 4 s old") {
		t.Errorf("%s", reason)
	}
}

// --- a damaged record, and a slow systemctl ---

func TestDamagedCeilingRecordIsReported(t *testing.T) {
	for _, damage := range []string{"{broken", "", "null", "{}"} {
		st := newServiceTest(t)
		st.unit(agentUnit)
		record := filepath.Join(st.run, "agent-peace/ceiling.json")
		st.writeFile(record, damage, 0o600)

		r := st.cli("service", "--release")
		if r.code != 1 || !strings.Contains(r.errOut, "ceiling.json") || len(st.calls()) != 0 {
			t.Errorf("--release with %q: %+v %q", damage, r, st.calls())
		}
		cmd := st.command("", "service")
		var errOut bytes.Buffer
		cmd.Stderr = &errOut
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		time.Sleep(300 * time.Millisecond) // several ticks
		stop(t, cmd)
		if n := strings.Count(errOut.String(), "ceiling.json"); n != 1 {
			t.Errorf("%q: reported %d times: %s", damage, n, errOut.String())
		}
		if len(st.calls()) != 0 || st.read(record) != damage {
			t.Errorf("%q: nothing may change: %q %q", damage, st.calls(), st.read(record))
		}
	}
}

func TestSlowStopAndRestartAreWaitedFor(t *testing.T) {
	t.Parallel()
	for _, command := range []string{"on", "uninstall"} {
		t.Run(command, func(t *testing.T) {
			t.Parallel()
			it := newInstallTest(t)
			args := []string{command}
			if command == "uninstall" {
				it.everything()
			} else {
				it.ok("install")
				args = append(args, "--all")
			}
			it.script("systemctl", `case "$*" in *restart*|*"disable --now"*) exec sleep 11 ;; esac`+"\n")
			it.ok(args...)
		})
	}
}

func TestTriggerTestSkipsOnlyWhenRefused(t *testing.T) {
	if !refusedByKernel(syscall.EPERM) || !refusedByKernel(syscall.EOPNOTSUPP) {
		t.Error("a kernel that refuses the trigger is not a failure")
	}
	// EINVAL means the trigger we wrote is wrong.
	if refusedByKernel(syscall.EINVAL) {
		t.Error("EINVAL must fail the test")
	}
}

// A process that ends between the two looks must not make the CPU negative, nor
// count its whole past. Ticks are of CPU: own, and of the children waited for.
func TestEndedChildrenDoNotDistortCPU(t *testing.T) {
	const since = 1000 // the first look
	at := func(pid, ppid int, start, own, children int64) *process {
		return &process{pid: pid, ppid: ppid, start: start, cpuTicks: own, childTicks: children}
	}
	table := func(processes ...*process) processTable {
		t := processTable{}
		for _, p := range processes {
			t[p.pid] = p
		}
		return t
	}
	make1 := func(own, children int64) *process { return at(1, 0, 100, own, children) }
	for name, c := range map[string]struct {
		before, after processTable
		want          int64
	}{
		// make waited for a shell that had waited for a compiler: 2 + 2 new ticks.
		"ended and waited for": {table(make1(10, 500), at(2, 1, 200, 5, 0), at(3, 2, 300, 300, 0)),
			table(make1(12, 807)), 4},
		"born and ended in between": {table(make1(10, 500)), table(make1(10, 507)), 7},
		// Its 300 ticks go nowhere we look: the worker's 10 must not be lost.
		"ended, waited for elsewhere": {table(make1(10, 0), at(2, 1, 200, 300, 0), at(3, 1, 200, 50, 0)),
			table(make1(10, 0), at(3, 1, 200, 60, 0)), 10},
		"an old process moves in": {table(make1(10, 0)), table(make1(11, 0), at(9, 1, 300, 4000, 0)), 1},
		"the job ends":            {table(make1(10, 500), at(2, 1, 200, 5, 0)), table(), 0},
		"the pid is reused":       {table(make1(10, 0), at(2, 1, 200, 900, 0)), table(make1(10, 0), at(2, 1, 1001, 3, 0)), 3},
	} {
		if got := busyTicks(c.before, c.after, []int{1}, since); got != c.want {
			t.Errorf("%s: %d ticks, want %d", name, got, c.want)
		}
	}
}
