package main

// The memory ceiling service, against a fake systemctl.

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const agentUnit = "gentle-shell-server.service"

type serviceTest struct {
	*sandbox
	m   *machine
	log string
}

func newServiceTest(t *testing.T) *serviceTest {
	s := newSandbox(t)
	st := &serviceTest{sandbox: s, log: filepath.Join(s.tmp, "systemctl.log")}
	s.script("systemctl", `echo "$@" >> "`+st.log+`"`+"\n")
	s.env["AGENT_PEACE_INTERVAL"] = "30ms"
	st.m = s.idle(16*gb, 16)
	st.m.zram(16*gb, 0, 2<<30, 1<<30, 1<<30) // 1 GB of RAM used by zram
	st.slice("system.slice", 1024)
	return st
}

func unitDir(unit string) string {
	return fmt.Sprintf("sys/fs/cgroup/user.slice/user-%d.slice/user@%d.service/app.slice/%s/", os.Getuid(), os.Getuid(), unit)
}

func (st *serviceTest) unit(name string) {
	st.m.write(unitDir(name)+"cpu.weight", "100\n")
	st.m.write(unitDir(name)+"memory.high", "max\n")
}

func (st *serviceTest) slice(path string, nonReclaimableMB int) {
	st.m.write("sys/fs/cgroup/"+path+"/memory.stat",
		fmt.Sprintf("anon %d\nfile 999999999\nkernel 7\nshmem %d\n", (nonReclaimableMB-100)<<20, 100<<20))
}

func (st *serviceTest) calls() []string {
	text := strings.TrimSpace(st.sandbox.read(st.log))
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

// settle waits for n calls, then a few more ticks to see that no other follows.
func (st *serviceTest) settle(n int) []string {
	st.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for len(st.calls()) < n && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	calls := st.calls()
	if len(calls) != n {
		st.t.Fatalf("want %d systemctl calls, got %q", n, calls)
	}
	return calls
}

func (st *serviceTest) start() *exec.Cmd {
	st.t.Helper()
	cmd := st.command("", "service")
	if err := cmd.Start(); err != nil {
		st.t.Fatal(err)
	}
	st.t.Cleanup(func() { _ = cmd.Process.Kill() })
	return cmd
}

func stop(t *testing.T, cmd *exec.Cmd) {
	t.Helper()
	time.Sleep(50 * time.Millisecond)
	_ = cmd.Process.Signal(syscall.SIGTERM)
	timer := time.AfterFunc(5*time.Second, func() { _ = cmd.Process.Kill() })
	defer timer.Stop()
	if err := cmd.Wait(); err != nil {
		t.Errorf("service did not stop cleanly: %v", err)
	}
}

func TestServiceCeiling(t *testing.T) {
	st := newServiceTest(t)
	st.unit(agentUnit)
	cmd := st.start()
	set := "--user set-property --runtime " + agentUnit + " "
	// 16384 - 4096 reserve - 1024 zram - 1024 system.slice
	if got := st.settle(1)[0]; got != set+"CPUWeight=60 MemoryHigh=10240M" {
		t.Fatalf("%q", got)
	}
	st.slice("system.slice", 1024+400) // less than 5 %: untouched
	st.settle(1)
	st.slice("agent_peace_docker.slice", 1024)
	if got := st.settle(2)[1]; got != set+"MemoryHigh=8816M" {
		t.Errorf("docker slice is subtracted, weight only once: %q", got)
	}
	stop(t, cmd)
	calls := st.calls()
	if len(calls) != 3 || calls[2] != set+"MemoryHigh=infinity CPUWeight=" {
		t.Errorf("stopping must release: %q", calls)
	}
	if strings.Contains(strings.Join(calls, " "), "MemoryMax") {
		t.Error("MemoryMax must never be set")
	}
	if entries, _ := os.ReadDir(st.home); len(entries) != 0 || len(st.records()) != 0 {
		t.Errorf("the service leaves nothing behind: %v %v", entries, st.records())
	}
}

func TestServiceClampsTheCeiling(t *testing.T) {
	st := newServiceTest(t)
	st.unit(agentUnit)
	st.slice("system.slice", 12000)
	cmd := st.start()
	if got := st.settle(1)[0]; !strings.HasSuffix(got, "MemoryHigh=6553M") { // 40 %
		t.Errorf("%q", got)
	}
	stop(t, cmd)

	st = newServiceTest(t)
	st.unit(agentUnit)
	st.config(`{"reserve_mb": 100}`)
	cmd = st.start()
	if got := st.settle(1)[0]; !strings.HasSuffix(got, "MemoryHigh=13926M") { // 85 %
		t.Errorf("%q", got)
	}
	stop(t, cmd)
}

func TestServiceIdlesWithoutTheUnit(t *testing.T) {
	st := newServiceTest(t)
	st.config(`{"agent_unit": "other.service"}`)
	st.unit(agentUnit) // not the configured one
	cmd := st.start()
	st.settle(0)
	st.unit("other.service") // it appears later
	if got := st.settle(1)[0]; !strings.Contains(got, "other.service CPUWeight=60") {
		t.Errorf("%q", got)
	}
	stop(t, cmd)

	st = newServiceTest(t)
	cmd = st.start()
	st.settle(0)
	stop(t, cmd)
	st.settle(0)
}

func TestServiceDoesNotWalkProcesses(t *testing.T) { // it must cost next to nothing
	st := newServiceTest(t)
	st.unit(agentUnit)
	// Reading this would block for ever.
	st.writeFile(filepath.Join(st.root, "proc/77/comm"), "pi\n", 0o644)
	for _, name := range []string{"stat", "cmdline"} {
		if err := syscall.Mkfifo(filepath.Join(st.root, "proc/77", name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cmd := st.start()
	st.settle(1)
	stop(t, cmd)
}

func TestServiceLeavesAFakePressureFileAlone(t *testing.T) { // no PSI, timer only
	st := newServiceTest(t)
	st.unit(agentUnit)
	st.m.pressure("memory", 0)
	path := filepath.Join(st.root, "proc/pressure/memory")
	before := st.sandbox.read(path)
	cmd := st.start()
	st.settle(1)
	stop(t, cmd)
	if st.sandbox.read(path) != before {
		t.Error("wrote into a file that is not a kernel pressure file")
	}
}

func TestReleaseOnly(t *testing.T) { // ExecStopPost
	st := newServiceTest(t)
	st.unit(agentUnit)
	// agent-peace never touched this unit: its own limit is not ours to lift.
	st.m.write(unitDir(agentUnit)+"memory.high", "8589934592\n")
	if r := st.cli("service", "--release"); r.code != 0 || len(st.calls()) != 0 {
		t.Errorf("nothing to release: %+v %q", r, st.calls())
	}
}

// refusedByKernel reports a kernel that does not let us register a trigger.
func refusedByKernel(err error) bool {
	for _, refused := range []error{syscall.EPERM, syscall.EACCES, syscall.EOPNOTSUPP} {
		if errors.Is(err, refused) {
			return true
		}
	}
	return false
}

func TestPressureTriggerOnThisKernel(t *testing.T) {
	if _, err := os.Stat("/proc/pressure/memory"); err != nil {
		t.Skip("no PSI on this kernel")
	}
	if _, err := pressureEvents(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("a missing file must report an error")
	}
	events, err := pressureEvents("/proc/pressure/memory")
	if refusedByKernel(err) {
		t.Skipf("this kernel refuses the trigger: %v", err)
	}
	if err != nil || events == nil {
		t.Fatalf("an unprivileged trigger must register: %v", err)
	}
}

func TestEventsAreThrottled(t *testing.T) { // at most one recalculation per gap
	events, stopping := make(chan struct{}), make(chan os.Signal)
	ticks := make(chan time.Time, 100)
	done := make(chan struct{})
	const gap = 100 * time.Millisecond
	go func() {
		loop(events, nil, stopping, time.Hour, gap, func() { ticks <- time.Now() })
		close(done)
	}()
	first := <-ticks
	for range 20 {
		events <- struct{}{}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(2 * gap)
	stopping <- syscall.SIGTERM
	<-done
	close(ticks)
	count, last := 0, first
	for at := range ticks {
		if since := at.Sub(last); since < gap-5*time.Millisecond {
			t.Errorf("recalculated after only %v", since)
		}
		count, last = count+1, at
	}
	if count < 1 || count > 4 {
		t.Errorf("%d recalculations for 200 ms of events", count)
	}
}

func cpuTicks(t *testing.T, pid int) int {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(string(data)[strings.LastIndexByte(string(data), ')')+1:])
	user, _ := strconv.Atoi(fields[11])
	system, _ := strconv.Atoi(fields[12])
	return user + system
}

func TestServiceBudgetWhenCalm(t *testing.T) {
	st := newServiceTest(t)
	st.unit(agentUnit)
	delete(st.env, "AGENT_PEACE_INTERVAL")
	cmd := st.start()
	time.Sleep(time.Second)
	before := cpuTicks(t, cmd.Process.Pid)
	time.Sleep(3 * time.Second)
	if used := cpuTicks(t, cmd.Process.Pid) - before; used > 1 {
		t.Errorf("%d CPU ticks while calm", used)
	}
	data, _ := os.ReadFile(fmt.Sprintf("/proc/%d/status", cmd.Process.Pid))
	_, rest, _ := strings.Cut(string(data), "VmRSS:")
	rss, _ := strconv.Atoi(strings.Fields(rest)[0])
	t.Logf("resident: %d kB (test binary)", rss)
	if rss > 10*1024 {
		t.Errorf("resident %d kB", rss)
	}
	stop(t, cmd)
}

func TestStatusShowsTheServiceCost(t *testing.T) {
	s := newSandbox(t)
	m := s.idle(16*gb, 16)
	if r := s.cli("status"); strings.Contains(r.out, "agent-peace service") {
		t.Errorf("no service is running: %s", r.out)
	}
	m.process(proc{pid: 40, argv: []string{"/h/.local/bin/agent-peace", "service"}, rssKB: 5 * mb, start: 400, cpuTicks: 60})
	// 0.6 s of CPU in 600 s of life
	if r := s.cli("status"); !strings.Contains(r.out, "agent-peace service: 5.0 MB of memory, 0.100 % of a core") {
		t.Errorf("%s", r.out)
	}
}

// The reserve is for the desktop: when this one needs more than the reserve leaves for it, the
// agents get less, whatever slice or service of the session it runs in.
func TestTheDesktopComesBeforeTheAgents(t *testing.T) {
	st := newServiceTest(t)
	st.unit(agentUnit)
	user := fmt.Sprintf("user.slice/user-%d.slice", os.Getuid())
	agents := strings.TrimPrefix(strings.TrimSuffix(unitDir(agentUnit), "/"), "sys/fs/cgroup/")
	st.slice(user, 5000)
	st.slice(agents, 3000) // 2000 MB of desktop fit in the reserve of 4096
	cmd := st.start()
	defer stop(t, cmd)
	if got := st.settle(1)[0]; !strings.HasSuffix(got, "MemoryHigh=10240M") {
		t.Fatalf("%q", got)
	}
	st.slice(user, 9000) // 6000 of desktop: the reserve grows to it plus 1024 for what comes next
	if got := st.settle(2)[1]; !strings.HasSuffix(got, "MemoryHigh=7312M") {
		t.Errorf("%q", got)
	}
	st.slice(agents, 7000) // the agents' own memory is not the desktop's
	if got := st.settle(3)[2]; !strings.HasSuffix(got, "MemoryHigh=10240M") {
		t.Errorf("%q", got)
	}
}
