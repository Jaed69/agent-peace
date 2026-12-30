package main

// `measure` and `compare`, run for real on small commands. Nothing here counts
// on an idle machine.

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestMeasureTimeAndCPU(t *testing.T) {
	s := newSandbox(t)
	m := s.measure("--", "sleep", "0.2")
	if m.Seconds < 0.2 || m.Seconds > 5 || m.CPUSeconds > 0.15 || m.MemoryMB <= 0 || m.Runs != 1 ||
		m.Name != "sleep" || m.Min != m.Seconds || m.Max != m.Seconds || m.Rest != nil || m.Before != nil || m.Busy {
		t.Errorf("%+v", m)
	}
	r := s.cli("measure", "--", "sleep", "0.2")
	contains(t, r.out, "sleep: 1 run, compared with", "time", "about the same (was ", "cpu", "memory", "written")
	if r.code != 0 || r.errOut != "" || strings.Contains(r.out, "busy") || strings.Contains(r.out, "ontainer") {
		t.Errorf("%+v", r)
	}
	// Too short to be seen: a bound, not the little that was there as it started.
	short := s.measure("--", "true")
	if r = s.cli("measure", "--", "true"); !short.MemoryBelow || short.MemoryMB < 2 || short.MemoryMB > 40 ||
		strings.Contains(r.out, "time     0 ms") {
		t.Errorf("%+v %+v", short, r)
	}
	contains(t, r.out, "memory   under ")
}

func TestMeasureMemory(t *testing.T) {
	s := newSandbox(t)
	m := s.measure("--", "python3", "-c", "import time; x = b'x' * (60 << 20); time.sleep(0.2)")
	if m.MemoryMB < 50 || m.MemoryMB > 500 || m.MemoryBelow || m.Name != "python3" { // never the code it was given
		t.Errorf("%+v", m)
	}
}

func TestMeasureCountsWrites(t *testing.T) {
	s := newSandbox(t)
	dir, err := os.MkdirTemp("/var/tmp", "agent-peace-test-")
	if err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	var disk syscall.Statfs_t
	if syscall.Statfs(dir, &disk) != nil || disk.Type == 0x01021994 { // tmpfs writes nothing
		t.Skip("no folder on a real disk")
	}
	m := s.measure("--", "dd", "if=/dev/zero", "of="+filepath.Join(dir, "f"), "bs=1M", "count=4", "conv=fsync")
	if m.WrittenMB < 4 || m.WrittenMB > 40 {
		t.Errorf("%+v", m)
	}
}

func TestMeasureFailuresAreNotSaved(t *testing.T) {
	s := newSandbox(t)
	marks := filepath.Join(s.tmp, "marks")
	r := s.cli("measure", "--runs", "3", "--", "sh", "-c", "echo x >>"+marks+"; echo visible; echo broke >&2; exit 3")
	if r.code != 3 || r.out != "" || s.read(marks) != "x\n" || s.saved() != "" {
		t.Errorf("%+v %q %q", r, s.read(marks), s.saved())
	}
	contains(t, r.errOut, "exit 3", "not saved", "broke")
	if r := s.cli("measure", "--json", "--", "no-such-program-here"); r.code != 127 || r.out != "" || s.saved() != "" {
		t.Errorf("%+v", r)
	} else {
		contains(t, r.errOut, "command not found: no-such-program-here")
	}
	if r := s.cli("measure", "--", "sh", "-c", "kill -9 $$"); r.code != 137 {
		t.Errorf("%+v", r)
	}
}

func TestWrongUsageRunsNothing(t *testing.T) {
	s := newSandbox(t)
	mark := filepath.Join(s.tmp, "mark")
	touch := []string{"--", "touch", mark}
	cases := [][]string{
		{"measure"}, {"measure", "--"}, {"measure", "touch", mark}, {"compare"}, {"compare", "touch " + mark},
		{"compare", "--name", "x", "touch " + mark, "touch " + mark},
		{"compare", "--runs", "0", "touch " + mark, "touch " + mark},
	}
	for _, options := range [][]string{
		{"--runs", "0"}, {"--runs", "101"}, {"--runs", "x"}, {"--seconds", "0"}, {"--seconds", "3601"},
		{"--name", ""}, {"--name", "a\nb"}, {"--name", "a\tb"}, {"--name", strings.Repeat("a", 61)}, {"--other"},
	} {
		cases = append(cases, append(append([]string{"measure"}, options...), touch...))
	}
	for _, args := range cases {
		r := s.cli(args...)
		if r.code != 2 || r.out != "" || !strings.HasPrefix(r.errOut, "agent-peace: wrong usage: ") ||
			!strings.Contains(r.errOut, "See: agent-peace help") {
			t.Errorf("%q: %+v", args, r)
		}
	}
	if _, err := os.Stat(mark); err == nil || s.saved() != "" {
		t.Error("something ran or was saved")
	}
	s.measure("--runs", "100", "--seconds", "3600", "--name", strings.Repeat("é", 60), "--", "true")
}

func TestMeasureRuns(t *testing.T) {
	s := newSandbox(t)
	marks := filepath.Join(s.tmp, "marks")
	m := s.measure("--runs", "3", "--", "sh", "-c", "echo x >>"+marks)
	if m.Runs != 3 || s.read(marks) != "x\nx\nx\n" || m.Min > m.Seconds || m.Seconds > m.Max {
		t.Errorf("%+v %q", m, s.read(marks))
	}
}

func TestMeasureAProgramThatStaysOn(t *testing.T) {
	s := newSandbox(t)
	child := filepath.Join(s.tmp, "child")
	began := time.Now()
	m := s.measure("--seconds", "1", "--", "sh", "-c", "sleep 30 & echo $! >"+child+"; wait")
	if m.Rest == nil || m.Rest.MemoryMB <= 0 || m.Rest.Cores > 0.5 || m.Seconds < 1 || m.Seconds > 3 ||
		time.Since(began) > 5*time.Second || !gone(s.read(child)) {
		t.Errorf("%+v %+v", m, m.Rest)
	}
	r := s.cli("measure", "--seconds", "1", "--", "sh", "-c", "while :; do :; done")
	contains(t, r.out, "at rest", "% of a core")
	var busy measurement
	s.parse(s.cli("measure", "--json", "--seconds", "1", "--", "sh", "-c", "while :; do :; done"), &busy)
	if busy.Rest == nil || busy.Rest.Cores < 0.1 || busy.CPUSeconds < 0.1 {
		t.Errorf("%+v %+v", busy, busy.Rest)
	}
	// One that ends before is measured like any command, or has failed.
	r = s.cli("measure", "--seconds", "30", "--", "true")
	contains(t, r.out, "ended by itself")
	if r.code != 0 || strings.Contains(r.out, "at rest") {
		t.Errorf("%+v", r)
	}
	if r := s.cli("measure", "--seconds", "30", "--", "sh", "-c", "exit 4"); r.code != 4 {
		t.Errorf("%+v", r)
	}
}

func TestInterruptedMeasureSavesNothing(t *testing.T) {
	s := newSandbox(t)
	child := filepath.Join(s.tmp, "child")
	cmd := s.command("", "measure", "--", "sh", "-c", "sleep 30 & echo $! >"+child+"; wait")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	eventually(t, "started", func() bool { return strings.HasSuffix(s.read(child), "\n") })
	_ = cmd.Process.Signal(syscall.SIGTERM)
	_ = cmd.Wait()
	if cmd.ProcessState.ExitCode() != 130 || s.saved() != "" {
		t.Errorf("exit %d %q", cmd.ProcessState.ExitCode(), s.saved())
	}
	eventually(t, "child gone", func() bool { return gone(s.read(child)) })
}

func TestProcessLeftBehindDoesNotDelayTheTime(t *testing.T) {
	s := newSandbox(t)
	began := time.Now()
	m := s.measure("--", "sh", "-c", "sleep 4 >&2 & exit 0")
	if m.Seconds > 1 || time.Since(began) > 3*time.Second {
		t.Errorf("%+v after %v", m, time.Since(began))
	}
}

func TestMeasureComparesWithTheSameCommandInTheSameFolder(t *testing.T) {
	s := newSandbox(t)
	here, there := s.project("here"), s.project("there")
	before := func(dir string, args ...string) *measured {
		t.Helper()
		var m measurement
		s.parse(s.in(dir, append([]string{"measure", "--json"}, args...)...), &m)
		return m.Before
	}
	if before(here, "--", "sleep", "0.05") != nil {
		t.Error("first time")
	}
	if before(there, "--", "sleep", "0.05") != nil || before(here, "--", "sleep", "0.06") != nil {
		t.Error("mixed folders or arguments")
	}
	if b := before(here, "--", "sleep", "0.05"); b == nil || b.Seconds < 0.05 {
		t.Errorf("%+v", b)
	}
	// With a name, what runs may change.
	if before(here, "--name", "nap", "--", "sleep", "0.05") != nil {
		t.Error("a new name")
	}
	r := s.in(here, "measure", "--name", "nap", "--", "sh", "-c", "sleep 0.3")
	contains(t, r.out, "nap: 1 run", "% more (was ")
}

func TestMeasureWhatIsKept(t *testing.T) {
	s := newSandbox(t)
	s.measure("--", "sh", "-c", "true", "SECRET-ARGUMENT")
	s.measure("--", "env", "TOKEN=SECRET-ARGUMENT", "true")
	if r := s.cli("compare", "--runs", "1", "true SECRET-ARGUMENT", "echo SECRET-ARGUMENT"); r.code != 0 {
		t.Errorf("%+v", r)
	}
	path := filepath.Join(s.home, ".local/state/agent-peace/measures.json")
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("%v %v", info, err)
	}
	if kept := s.saved(); strings.Contains(kept, "SECRET") || strings.Count(kept, `"name"`) != 4 {
		t.Error(kept)
	}
	// A result is still given when it cannot be saved.
	if os.Remove(path) != nil || os.Mkdir(path, 0o700) != nil {
		t.Fatal("cannot block the file")
	}
	r := s.cli("measure", "--", "true")
	if r.code != 0 {
		t.Errorf("%+v", r)
	}
	contains(t, r.out, "time")
	contains(t, r.errOut, "could not save")
}

func TestMeasureSaysTheMachineWasBusy(t *testing.T) {
	s := newSandbox(t)
	s.idle(16*gb, 16).pressure("cpu", 40)
	if m := s.measure("--", "true"); !m.Busy {
		t.Errorf("%+v", m)
	}
	contains(t, s.cli("measure", "--", "true").out, "busy")
}

// A fake docker whose container is a cgroup of the fake machine.
func TestMeasureCountsContainers(t *testing.T) {
	s := newSandbox(t)
	slice := filepath.Join(s.root, "sys/fs/cgroup/system.slice")
	old := filepath.Join(slice, "docker-old.scope")
	s.writeFile(filepath.Join(old, "memory.stat"), "anon 900000000\n", 0o644)
	s.script("docker", `d="`+slice+`/docker-new.scope"
mkdir -p "$d"
echo "anon 209715200" >"$d/memory.stat"
echo "usage_usec 1500000" >"$d/cpu.stat"
echo "8:0 rbytes=1 wbytes=5242880 rios=1" >"$d/io.stat"
sleep 0.3
[ "$1" = stay ] || rm -r "$d"
`)
	for _, args := range [][]string{{"--", "docker", "run"}, {"--", "sh", "-c", "docker run"}} {
		m := s.measure(args...)
		if m.MemoryMB < 200 || m.MemoryMB > 400 || m.CPUSeconds < 1.5 || m.CPUSeconds > 2 || m.WrittenMB < 5 || m.WrittenMB > 20 {
			t.Errorf("%q: %+v", args, m)
		}
	}
	r := s.cli("measure", "--", "docker", "run")
	contains(t, r.out, "Containers were sampled", "docker build")
	if strings.Contains(r.out, "still running") {
		t.Error(r.out)
	}
	contains(t, s.cli("measure", "--", "docker", "stay").out, "still running")

	if err := os.Rename(filepath.Join(slice, "docker-new.scope"), filepath.Join(s.tmp, "kept")); err != nil {
		t.Fatal(err)
	}
	r = s.cli("compare", "--runs", "1", "sleep 0.01", "docker run")
	contains(t, r.out, "Containers were sampled", "Memory: not compared")

	// One left by a run that worked is told also when the next run fails.
	r = s.cli("measure", "--runs", "2", "--", "sh", "-c", "docker stay; [ ! -e '"+s.tmp+"/ran' ] && touch '"+s.tmp+"/ran'")
	if r.code != 1 {
		t.Errorf("%+v", r)
	}
	contains(t, r.errOut, "failed (exit 1)", "still running")
}

func TestCompare(t *testing.T) {
	s := newSandbox(t)
	r := s.cli("compare", "--runs", "2", "sleep 0.01", "sleep 0.5")
	contains(t, r.out, "command", "time", "cpu", "memory", "written", "sleep 0.01", "sleep 0.5", "Fastest: 1")
	if r.code != 0 || r.errOut != "" || strings.Contains(r.out, "at rest") || strings.Contains(r.out, "not print") {
		t.Errorf("%+v", r)
	}
	contains(t, s.cli("compare", "--runs", "1", "sleep 0.3", "sleep 0.3").out, "Time: a tie between 1 and 2", "Memory: a tie")
	big := "python3 -c \"x = b'x' * (60 << 20); n = len(x)\""
	contains(t, s.cli("compare", "--runs", "1", big, "true").out, "Least memory: 2", big[:39]+"…")
	contains(t, s.cli("compare", "--runs", "1", "echo a", "echo b").out, "They did not print the same: check that they did the same work.")
	var c comparison
	s.parse(s.cli("compare", "--runs", "1", "--json", "printf 'a\\n'", "echo a"), &c)
	if !c.SameOutput || len(c.Results) != 2 || c.Results[1].Command != 2 || c.Results[1].Name != "echo" || c.Results[0].Seconds <= 0 {
		t.Errorf("%+v", c)
	}
	// Programs that stay on: one run each, at rest too, their output not compared.
	r = s.cli("compare", "--seconds", "1", "echo a; sleep 9", "sleep 9")
	contains(t, r.out, "at rest", "% of a core")
	if r.code != 0 || strings.Contains(r.out, "not print") || strings.Contains(r.out, "Fastest") {
		t.Errorf("%+v", r)
	}
}

func TestCompareTakesTurnsAndKeepsOneGroup(t *testing.T) {
	s := newSandbox(t)
	marks := filepath.Join(s.tmp, "marks")
	a, b := "printf A >>"+marks, "printf B >>"+marks
	for _, c := range []struct {
		options []string
		want    string
	}{{nil, "ABABABABAB"}, {[]string{"--runs", "2"}, "ABAB"}, {[]string{"--seconds", "5"}, "AB"}} {
		_ = os.Remove(marks)
		r := s.cli(slices.Concat([]string{"compare"}, c.options, []string{a, b})...)
		if r.code != 0 || s.read(marks) != c.want {
			t.Errorf("%q: %q %+v", c.options, s.read(marks), r)
		}
	}
	kept := readMeasuresOf(s)
	if len(kept) != 6 || kept[0].Group == "" || kept[0].Group != kept[1].Group || kept[0].Group == kept[2].Group ||
		kept[0].Name != "printf" || kept[1].Name != "printf #2" || kept[0].Runs != 5 {
		t.Errorf("%+v", kept)
	}
}

func TestCompareWithAFailure(t *testing.T) {
	s := newSandbox(t)
	marks := filepath.Join(s.tmp, "marks")
	r := s.cli("compare", "--runs", "3", "echo x >>"+marks+"; echo broke >&2; exit 3", "sleep 0.01", "sleep 0.4")
	if r.code != 1 || s.read(marks) != "x\n" || len(readMeasuresOf(s)) != 2 {
		t.Errorf("%+v %q %q", r, s.read(marks), s.saved())
	}
	contains(t, r.out, "failed (exit 3)", "Fastest: 2")
	contains(t, r.errOut, "broke")
	var c comparison
	r = s.cli("compare", "--runs", "1", "--json", "no-such-program-here", "true")
	s.parse(r, &c)
	if r.code != 1 || !c.Results[0].Failed || c.Results[0].ExitCode != 127 || c.Results[1].Failed {
		t.Errorf("%+v %+v", r, c)
	}
}

func TestUninstallRemovesTheMeasures(t *testing.T) {
	it := newInstallTest(t)
	it.everything()
	it.measure("--", "true")
	saved := it.exists(".local/state/agent-peace/measures.json")
	it.ok("uninstall")
	if !saved || it.exists(".local/state/agent-peace/measures.json") {
		t.Errorf("saved %v, then left behind", saved)
	}
}

// How long a program was left running says nothing about how long it takes.
func TestMeasureKeepsProgramsThatStayOnApart(t *testing.T) {
	s := newSandbox(t)
	s.idle(laptopKB, 16)
	s.measure("--seconds", "1", "--", "sleep", "1.2")
	if m := s.measure("--", "sleep", "1.2"); m.Before != nil {
		t.Errorf("compared with %+v", m.Before)
	}
}

// One slow run out of several must not hide a clear difference.
func TestOneSlowRunIsNotATie(t *testing.T) {
	runsOf := func(times ...float64) contender {
		var runs []oneRun
		for _, seconds := range times {
			runs = append(runs, oneRun{measured: measured{Seconds: seconds, MemoryMB: 1}})
		}
		return contender{text: "tool", result: summarise(runs)}
	}
	table := func(list ...contender) string {
		var out strings.Builder
		printTable(&out, list, false)
		return out.String()
	}
	fast := runsOf(0.004, 0.004, 0.030, 0.004, 0.005)
	contains(t, table(runsOf(0.028, 0.029, 0.028, 0.027, 0.028), fast), "Fastest: 2, tool")
	contains(t, table(runsOf(0.004, 0.006, 0.005, 0.007, 0.004), fast), "Time: a tie")

	contained := runsOf(0.3)
	contained.result.inContainer = true
	contains(t, table(runsOf(0.1), contained), "Memory: not compared")
	contains(t, table(contained, contained), "Memory: a tie")
}

// Something so short is only known to be under a bound.
func TestMeasureDoesNotInventTheMemoryOfAShortProgram(t *testing.T) {
	s := newSandbox(t)
	s.idle(laptopKB, 16)
	if m := s.measure("--runs", "3", "--", "sleep", "0.012"); !m.MemoryBelow {
		t.Errorf("%+v", m.measured)
	}
}

// Whoever kills agent-peace must not leave the measured program running for ever.
func TestMeasuredProgramEndsIfWeAreKilled(t *testing.T) {
	s := newSandbox(t)
	s.idle(laptopKB, 16)
	file := filepath.Join(s.tmp, "pid")
	cmd := s.command("", "measure", "--seconds", "60", "--", "sh", "-c", "echo $$ >'"+file+"'; exec sleep 60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	wait := func(what string, done func() bool) {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); !done(); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal(what)
			}
		}
	}
	wait("it never started", func() bool { return strings.HasSuffix(s.read(file), "\n") })
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	wait("it is still running", func() bool { return gone(s.read(file)) })
}
