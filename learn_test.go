package main

// What heavy commands really take is learned from their own runs, and used
// to decide the next ones.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// --- helpers ---

type learnedRun struct {
	Label    string  `json:"label"`
	Project  string  `json:"project"`
	Seconds  int     `json:"seconds"`
	MemoryMB int     `json:"memory_mb"`
	Cores    float64 `json:"cores"`
	Samples  int     `json:"samples"`
}

func (s *sandbox) historyPath() string {
	return filepath.Join(s.home, ".local/state/agent-peace/history.jsonl")
}

func (s *sandbox) history() []learnedRun {
	s.t.Helper()
	var runs []learnedRun
	for _, line := range strings.Split(strings.TrimSpace(s.read(s.historyPath())), "\n") {
		if line == "" {
			continue
		}
		var r learnedRun
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			s.t.Fatalf("%q", line)
		}
		runs = append(runs, r)
	}
	return runs
}

func (s *sandbox) seed(runs ...learnedRun) {
	var lines strings.Builder
	for _, r := range runs {
		data, _ := json.Marshal(r)
		lines.Write(data)
		lines.WriteByte('\n')
	}
	s.writeFile(s.historyPath(), lines.String(), 0o600)
}

// past is a run of label in the folder dir.
func past(dir, label string, memoryMB int, cores float64) learnedRun {
	return learnedRun{Label: label, Project: projectHash(dir), Seconds: 60, MemoryMB: memoryMB, Cores: cores, Samples: 3}
}

func (s *sandbox) project(name string) string {
	dir := filepath.Join(s.tmp, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		s.t.Fatal(err)
	}
	return dir
}

// heavyIn asks from a project folder.
func (s *sandbox) heavyIn(dir, command string, args ...string) reply {
	s.t.Helper()
	cmd := s.command(command, append([]string{"heavy", "--json"}, args...)...)
	cmd.Dir = dir
	var a reply
	s.parse(s.exec(cmd), &a)
	return a
}

func (m *machine) end(pid int) {
	if err := os.RemoveAll(filepath.Join(m.s.root, fmt.Sprint("proc/", pid))); err != nil {
		m.s.t.Fatal(err)
	}
}

// eventually waits for the service to do something.
func eventually(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !done(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("never: %s", what)
		}
	}
}

// sampled: the service has seen a job of at least this memory.
func (s *sandbox) sampled(memoryMB int) func() bool {
	return func() bool {
		var l struct {
			Watch []struct {
				MemoryMB int `json:"memory_mb"`
			} `json:"watch"`
		}
		_ = json.Unmarshal([]byte(s.read(filepath.Join(s.run, "agent-peace/approvals.json"))), &l)
		for _, w := range l.Watch {
			if w.MemoryMB >= memoryMB {
				return true
			}
		}
		return false
	}
}

func (st *serviceTest) running() {
	cmd := st.start()
	st.t.Cleanup(func() { kill(cmd) })
}

func cargo(pid, start, pssMB int) proc {
	return proc{pid: pid, argv: []string{"cargo", "build"}, start: start, pssKB: pssMB * mb}
}

// --- learning ---

func TestApprovedJobIsLearnedWhenItEnds(t *testing.T) {
	st := newServiceTest(t)
	dir := st.project("secret-client")
	if a := st.heavyIn(dir, "cd sub && TOKEN=hunter2 cargo build --features x"); !a.Allowed {
		t.Fatalf("%+v", a)
	}
	st.m.process(cargo(50, 1001, 1500))
	st.m.process(proc{pid: 51, ppid: 50, argv: []string{"rustc", "secret.rs"}, start: 1001, pssKB: 500 * mb})
	st.m.uptime(1040)
	st.running()
	eventually(t, "sampled", st.sampled(2000))
	if len(st.history()) != 0 {
		t.Fatalf("still running: %+v", st.history())
	}
	st.m.end(50)
	st.m.end(51)
	eventually(t, "written", func() bool { return len(st.history()) == 1 })
	time.Sleep(200 * time.Millisecond)
	runs := st.history()
	if len(runs) != 1 {
		t.Fatalf("written once: %+v", runs)
	}
	r := runs[0]
	if r.Label != "cargo build" || r.Project != projectHash(dir) || r.MemoryMB != 2000 || r.Seconds != 39 {
		t.Errorf("%+v", r)
	}
	text := st.sandbox.read(st.historyPath()) + st.sandbox.read(filepath.Join(st.run, "agent-peace/approvals.json"))
	for _, private := range []string{"secret", "hunter2", "features", "TOKEN"} {
		if strings.Contains(text, private) {
			t.Errorf("stored %q: %s", private, text)
		}
	}
}

func TestACallThatEndsGivesTheDuration(t *testing.T) {
	st := newServiceTest(t)
	dir := st.project("p")
	a := st.heavyIn(dir, "bash -lc 'cargo build'")
	st.m.process(cargo(50, 1001, 800))
	st.m.uptime(1010)
	st.running()
	eventually(t, "sampled", st.sampled(800))
	st.m.uptime(1051)
	st.m.end(50)
	st.cli("release", a.Approval)
	eventually(t, "written", func() bool { return len(st.history()) == 1 })
	if r := st.history()[0]; r.Label != "cargo build" || r.Seconds != 50 {
		t.Errorf("%+v", r)
	}
}

func TestTheStepsOfACallAreOneRun(t *testing.T) {
	st := newServiceTest(t)
	dir := st.project("p")
	st.heavyIn(dir, "cargo build && cargo test")
	st.m.process(cargo(50, 1001, 700))
	st.m.uptime(1010)
	st.running()
	eventually(t, "the build", st.sampled(700))
	st.m.process(proc{pid: 60, argv: []string{"cargo", "test"}, start: 1012, pssKB: 2500 * mb})
	st.m.end(50)
	eventually(t, "the tests", st.sampled(2500))
	st.m.end(60)
	eventually(t, "written", func() bool { return len(st.history()) == 1 })
	if r := st.history()[0]; r.Label != "cargo build" || r.MemoryMB != 2500 {
		t.Errorf("%+v", r)
	}
}

func TestOnlyApprovedJobsAreLearned(t *testing.T) {
	st := newServiceTest(t)
	dir := st.project("p")
	a := st.heavyIn(dir, "npm test")
	st.m.process(cargo(50, 1001, 900)) // the user's own, in a terminal
	st.m.uptime(1010)
	st.running()
	time.Sleep(300 * time.Millisecond)
	st.cli("release", a.Approval) // the approved command ended before anyone saw it
	st.m.end(50)
	time.Sleep(300 * time.Millisecond)
	if runs := st.history(); len(runs) != 0 {
		t.Errorf("%+v", runs)
	}
}

// Nothing to learn, so /proc is never walked. Opening a FIFO with no
// writer would hang the service.
func TestAtRestTheServiceDoesNotWalkProcesses(t *testing.T) {
	st := newServiceTest(t)
	st.unit(agentUnit)
	if err := os.MkdirAll(filepath.Join(st.root, "proc/77"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(st.root, "proc/77/stat"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := st.start()
	st.settle(1)
	st.slice("system.slice", 4000)
	st.settle(2) // still ticking
	stop(t, cmd)
}

func TestHistoryKeepsFiveHundredRuns(t *testing.T) {
	st := newServiceTest(t)
	dir := st.project("p")
	old := make([]learnedRun, 500)
	for i := range old {
		old[i] = past(dir, "npm test", 1000+i, 1)
	}
	st.seed(old...)
	st.heavyIn(dir, "cargo build")
	st.m.process(cargo(50, 1001, 900))
	st.m.uptime(1010)
	st.running()
	eventually(t, "sampled", st.sampled(900))
	st.m.end(50)
	eventually(t, "written", func() bool {
		runs := st.history()
		return runs[len(runs)-1].Label == "cargo build"
	})
	if runs := st.history(); len(runs) != 500 || runs[0].MemoryMB != 1001 {
		t.Errorf("%d runs, first %+v", len(runs), runs[0])
	}
}

func TestDamagedHistoryIsStartedAgain(t *testing.T) {
	st := newServiceTest(t)
	dir := st.project("p")
	st.writeFile(st.historyPath(), `{"label":"cargo build","memory_mb":9000}`+"\n{broken\n", 0o600)
	if a := st.heavyIn(dir, "cargo build"); !a.Allowed {
		t.Fatalf("%+v", a)
	}
	if r := st.cli("learned"); r.code != 0 || !strings.Contains(r.out, "nothing here yet") {
		t.Errorf("%+v", r)
	}
	st.m.process(cargo(50, 1001, 900))
	st.m.uptime(1010)
	st.running()
	eventually(t, "sampled", st.sampled(900))
	st.m.end(50)
	eventually(t, "written again", func() bool { return !strings.Contains(st.sandbox.read(st.historyPath()), "broken") })
	if runs := st.history(); len(runs) != 1 || runs[0].MemoryMB != 900 {
		t.Errorf("%+v", runs)
	}
}

// --- using what was learned ---

// loaded is a 32 GB machine (8 GB of reserve, 16 cores) with one settled job
// and free memory over the reserve.
func loaded(s *sandbox, freeMB int) *machine {
	m := s.idle(32*gb, 16)
	m.memory((8*1024 + freeMB) * mb)
	m.job(10, 100)
	return m
}

func TestEstimateIsTheHighestOfTheLastFivePlusAFifth(t *testing.T) {
	s := newSandbox(t)
	dir := s.project("p")
	runs := []learnedRun{past(dir, "npm test", 9000, 14)} // the sixth back: forgotten
	for _, r := range []struct {
		memory int
		cores  float64
	}{{1000, 1}, {5000, 3}, {1000, 10}, {1000, 1}, {1000, 1}} {
		runs = append(runs, past(dir, "npm test", r.memory, r.cores))
	}
	s.seed(runs...)
	loaded(s, 5999) // 1.2 x 5000 = 6000 MB
	if a := s.heavyIn(dir, "npm test"); a.Allowed || !strings.Contains(a.Reason, "5.9 GB") {
		t.Errorf("memory: %+v", a)
	}
	s.forget()
	m := loaded(s, 6000)
	if a := s.heavyIn(dir, "npm test"); !a.Allowed {
		t.Errorf("both fit: %+v", a)
	}
	s.forget()
	m.burn(proc{pid: 10, argv: []string{"cargo", "build"}, start: 985}, 5) // until the test ends
	if a := s.heavyIn(dir, "npm test"); a.Allowed || !strings.Contains(a.Reason, "12.0") {
		t.Errorf("cores, 1.2 x 10: %+v", a)
	}
}

func TestEstimateHasAFloor(t *testing.T) {
	s := newSandbox(t)
	dir := s.project("p")
	s.seed(past(dir, "npm test", 50, 0.1))
	loaded(s, 511)
	if a := s.heavyIn(dir, "npm test"); a.Allowed || !strings.Contains(a.Reason, "0.5 GB") {
		t.Errorf("%+v", a)
	}
	loaded(s, 600) // far under the 2 GB of a command nobody knows
	if a := s.heavyIn(dir, "npm test"); !a.Allowed {
		t.Errorf("%+v", a)
	}
}

func TestHistoryIsPerLabelAndProject(t *testing.T) {
	s := newSandbox(t)
	dir := s.project("p")
	s.seed(past(dir, "npm test", 600, 1), past(s.project("other"), "npm run build", 600, 1))
	loaded(s, 1500)
	if a := s.heavyIn(dir, "npm test"); !a.Allowed {
		t.Fatalf("known here: %+v", a)
	}
	s.forget()
	for what, ask := range map[string]func() reply{
		"other command": func() reply { return s.heavyIn(dir, "npm run build") },
		"other folder":  func() reply { return s.heavyIn(s.project("third"), "npm test") },
	} {
		if a := ask(); a.Allowed || !strings.Contains(a.Reason, "2.0 GB") {
			t.Errorf("%s: %+v", what, a)
		}
		s.forget()
	}
}

// A known job can start after the others were measured, outside the lock, and before
// the decision. Checked on the function because the moment lasts 0.1 s.
func TestJobMissingFromTheMeasurementCounts(t *testing.T) {
	old, late := processID{10, 100}, processID{20, 100100}
	history := []pastRun{{Label: "cargo build", Project: "p", MemoryMB: 5000, Cores: 5, Samples: 3}}
	l := &ledger{Watch: []watched{{Project: "p", Label: "cargo build", processID: late}}}
	running := []labelled{{job: old, label: "npm test"}, {job: late, label: "cargo build"}}
	load := heavyLoadOf(l, history, running, []jobUse{{job: old, MemoryMB: 300, Cores: 1}}, 1002)
	cores := 0.0
	for _, u := range load.use {
		cores += u.Cores
	}
	if load.coming != 6000 || cores != 7 {
		t.Errorf("coming %d MB, %v cores: %+v", load.coming, cores, load)
	}
}

// A job that has just started counts as what it took before.
func TestYoungKnownJobNeedsNoWait(t *testing.T) {
	s := newSandbox(t)
	dir := s.project("p")
	start := func(memoryMB int, cores float64, freeMB int) {
		s.forget()
		s.seed(past(dir, "cargo build", memoryMB, cores), past(dir, "npm test", 1000, 2))
		m := s.idle(32*gb, 16)
		m.memory((8*1024 + freeMB) * mb)
		if a := s.heavyIn(dir, "cargo build"); !a.Allowed {
			s.t.Fatalf("%+v", a)
		}
		m.uptime(1003)
		m.process(cargo(10, 1001, 100))
	}
	start(1000, 2, 8000)
	if a := s.heavyIn(dir, "npm test"); !a.Allowed {
		t.Errorf("2 s old but known: %+v", a)
	}
	start(1000, 12, 8000) // counts 14.4 cores, although it has not used any yet
	if a := s.heavyIn(dir, "npm test"); a.Allowed || !strings.Contains(a.Reason, "14.4") {
		t.Errorf("cores still to be taken: %+v", a)
	}
	start(6000, 2, 8000) // will take 7200 MB and holds 100: 900 MB are free
	if a := s.heavyIn(dir, "npm test"); a.Allowed || !strings.Contains(a.Reason, "0.9 GB") {
		t.Errorf("memory still to be taken: %+v", a)
	}
	s.forget()
	m := s.idle(32*gb, 16)
	m.process(cargo(10, 998, 100)) // not approved by anyone: unknown
	if a := s.heavyIn(dir, "npm test"); a.Allowed || !strings.Contains(a.Reason, "10 s") {
		t.Errorf("%+v", a)
	}
}

func TestLearnedListsWhatItKnows(t *testing.T) {
	s := newSandbox(t)
	dir := s.project("very-private-name")
	s.seed(past(dir, "cargo build", 3000, 4), past(dir, "cargo build", 2000, 6))
	cmd := s.command("", "learned")
	cmd.Dir = dir
	r := s.exec(cmd)
	for _, word := range []string{"cargo build", projectHash(dir), "2 ", "3.5 GB", "7.2 cores"} {
		if r.code != 0 || !strings.Contains(r.out, word) {
			t.Errorf("lacks %q: %+v", word, r)
		}
	}
	if strings.Contains(r.out, "private") {
		t.Errorf("%s", r.out)
	}
	var list []struct {
		Label, Project string
		Runs           int
		EstimateMB     int     `json:"estimate_mb"`
		EstimateCores  float64 `json:"estimate_cores"`
	}
	s.parse(s.runFrom(dir, "learned", "--json"), &list)
	if len(list) != 1 || list[0].Runs != 2 || list[0].EstimateMB != 3600 || list[0].EstimateCores != 7.2 {
		t.Errorf("%+v", list)
	}
	if help := s.cli("help"); !strings.Contains(help.out, "learned") {
		t.Errorf("%s", help.out)
	}
}

func TestUninstallRemovesTheHistory(t *testing.T) {
	it := newInstallTest(t)
	it.ok("install")
	it.seed(past(it.tmp, "npm test", 100, 1))
	it.ok("uninstall")
	if it.exists(".local/state/agent-peace") {
		t.Error("left behind")
	}
}

// --- the extension ---

func TestExtensionAsksFromTheProjectFolder(t *testing.T) {
	e := newExtensionTest(t, yes)
	dir := e.project("chat-folder")
	where := filepath.Join(e.tmp, "where")
	e.env["AGENT_PEACE_BIN"] = e.script("where", "pwd > "+where+"\ncat >/dev/null\necho '"+yes+"'\n")
	e.play(act{"tool": "bash", "input": act{"command": "cargo build"}, "cwd": dir})
	if got := strings.TrimSpace(e.sandbox.read(where)); got != dir {
		t.Errorf("asked from %q", got)
	}
	// A folder that is gone must not stop the question.
	os.Remove(where)
	e.play(act{"tool": "bash", "input": act{"command": "cargo build"}, "cwd": filepath.Join(dir, "gone")})
	if e.sandbox.read(where) == "" {
		t.Error("not asked")
	}
}

// A finished job's entry must not take the next one with the same name, which
// belongs to another call, maybe of another project.
func TestAnotherCallsJobIsNotAStepOfThisOne(t *testing.T) {
	st := newServiceTest(t)
	first, second := st.project("first"), st.project("second")
	st.heavyIn(first, "cargo build") // in the background: never released
	st.m.process(cargo(50, 1001, 700))
	st.m.uptime(1010)
	st.running()
	eventually(t, "the first", st.sampled(700))
	st.config(`{"heavy_slots": 3}`)
	st.heavyIn(second, "cargo build")
	st.m.process(cargo(60, 1011, 900))
	st.m.end(50)
	eventually(t, "the second", st.sampled(900))
	st.m.end(60)
	eventually(t, "both", func() bool { return len(st.history()) == 2 })
	for i, want := range []learnedRun{{Project: projectHash(first), MemoryMB: 700}, {Project: projectHash(second), MemoryMB: 900}} {
		if r := st.history()[i]; r.Project != want.Project || r.MemoryMB != want.MemoryMB {
			t.Errorf("run %d: %+v", i, r)
		}
	}
}

// A step of a line is known by the name the whole run is kept under.
func TestAYoungStepIsKnownByItsRun(t *testing.T) {
	s := newSandbox(t)
	dir := s.project("p")
	s.seed(past(dir, "cargo build", 1000, 2), past(dir, "npm test", 1000, 2))
	m := s.idle(32*gb, 16)
	s.heavyIn(dir, "cargo build && cargo test")
	m.uptime(1003)
	m.process(proc{pid: 10, argv: []string{"cargo", "test"}, start: 1001, pssKB: 100 * mb})
	if a := s.heavyIn(dir, "npm test"); !a.Allowed {
		t.Errorf("%+v", a)
	}
}
