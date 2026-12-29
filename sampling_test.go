package main

// When watched jobs are measured, and when their lines are written.

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A job is sampled soon after its approval, not at the next slow tick.
func TestANewJobIsSampledSoon(t *testing.T) {
	st := newServiceTest(t)
	st.env["AGENT_PEACE_INTERVAL"] = "1h"
	dir := st.project("p")
	st.running()
	eventually(t, "up", func() bool {
		_, err := os.Stat(filepath.Join(st.run, "agent-peace/wake"))
		return err == nil
	})
	st.heavyIn(dir, "cargo build")
	st.m.process(cargo(50, 1001, 900))
	st.m.uptime(1003)
	eventually(t, "sampled", st.sampled(900))
	eventually(t, "and again", func() bool {
		l := st.sandbox.read(filepath.Join(st.run, "agent-peace/approvals.json"))
		return strings.Contains(l, `"samples":2`)
	})
	st.m.end(50)
	eventually(t, "written", func() bool { return len(st.history()) == 1 })
	if r := st.history()[0]; r.Samples < 2 || r.MemoryMB != 900 {
		t.Errorf("%+v", r)
	}
}

// thin is a run seen too few times to have caught its peak.
func thin(dir, label string, memoryMB int, cores float64) learnedRun {
	r := past(dir, label, memoryMB, cores)
	r.Samples = 1
	return r
}

func TestFewSamplesNeverLowerTheUnknownRule(t *testing.T) {
	s := newSandbox(t)
	dir := s.project("p")
	s.seed(thin(dir, "npm test", 50, 0.1))
	loaded(s, 1500)
	if a := s.heavyIn(dir, "npm test"); a.Allowed || !strings.Contains(a.Reason, "2.0 GB") {
		t.Errorf("as unknown: %+v", a)
	}
	if r := s.runFrom(dir, "learned"); !strings.Contains(r.out, "few samples") || !strings.Contains(r.out, "2.0 GB") {
		t.Errorf("%s", r.out)
	}
	// What it did see still counts if it is more.
	s.forget()
	s.seed(thin(dir, "npm test", 5000, 1))
	loaded(s, 5999)
	if a := s.heavyIn(dir, "npm test"); a.Allowed || !strings.Contains(a.Reason, "5.9 GB") {
		t.Errorf("higher than unknown: %+v", a)
	}
}

func TestFewSamplesDoNotPushOutTheGoodRuns(t *testing.T) {
	s := newSandbox(t)
	dir := s.project("p")
	runs := []learnedRun{past(dir, "npm test", 5000, 1)}
	for range 5 {
		runs = append(runs, thin(dir, "npm test", 100, 1))
	}
	s.seed(runs...)
	loaded(s, 5999)
	if a := s.heavyIn(dir, "npm test"); a.Allowed || !strings.Contains(a.Reason, "5.9 GB") {
		t.Errorf("%+v", a)
	}
}

func TestAYoungJobSeenTooLittleIsUnknown(t *testing.T) {
	s := newSandbox(t)
	dir := s.project("p")
	s.seed(thin(dir, "cargo build", 100, 1), past(dir, "npm test", 1000, 2))
	m := s.idle(32*gb, 16)
	s.heavyIn(dir, "cargo build")
	m.uptime(1003)
	m.process(cargo(10, 1001, 100))
	if a := s.heavyIn(dir, "npm test"); a.Allowed || !strings.Contains(a.Reason, "10 s") {
		t.Errorf("%+v", a)
	}
}

// inside runs a service's learning in this process, on the sandbox.
func inside(st *serviceTest) *ceiling {
	for key, value := range st.env {
		if key != "PATH" && key != "AGENT_PEACE_AS_CLI" {
			st.t.Setenv(key, value)
		}
	}
	return &ceiling{r: newReader(), warn: &bytes.Buffer{}, cfg: defaultConfig(), every: 30 * time.Second}
}

// Another question may claim a job while the service waits for the ledger.
func TestWhoIsAliveIsReadUnderTheLock(t *testing.T) {
	st := newServiceTest(t)
	st.heavyIn(st.project("p"), "cargo build")
	st.m.uptime(1100)
	c := inside(st)
	done := make(chan struct{})
	if err := withLedger(func(l *ledger) {
		go func() { c.learn(); close(done) }()
		time.Sleep(500 * time.Millisecond) // it has measured and waits for the lock
		st.m.process(cargo(50, 1001, 900))
		w := &l.Watch[0]
		w.processID, w.Began, w.Seen = processID{50, 100100}, 1001, 1100
	}); err != nil {
		t.Fatal(err)
	}
	<-done
	if l := readLedger(); len(l.Watch) != 1 || len(st.history()) != 0 {
		t.Errorf("closed while running: %+v, %+v", l.Watch, st.history())
	}
}

// A timer that fires a little early must not lose its turn.
func TestTheTickGuardHasATolerance(t *testing.T) {
	st := newServiceTest(t)
	st.heavyIn(st.project("p"), "cargo build")
	st.m.process(cargo(50, 1001, 900))
	st.m.uptime(1100)
	c := inside(st)
	c.sampled = time.Now().Add(-29500 * time.Millisecond)
	c.learn()
	if l := readLedger(); len(l.Watch) != 1 || l.Watch[0].MemoryMB != 900 {
		t.Errorf("not sampled: %+v", l.Watch)
	}
}

func TestALineIsNotClosedBetweenItsSteps(t *testing.T) {
	st := newServiceTest(t)
	dir := st.project("p")
	a := st.heavyIn(dir, "cargo build && cargo test")
	st.m.process(cargo(50, 1001, 700))
	st.m.uptime(1010)
	st.running()
	eventually(t, "the build", st.sampled(700))
	st.m.end(50)
	time.Sleep(300 * time.Millisecond) // nothing of the line is running
	if runs := st.history(); len(runs) != 0 {
		t.Fatalf("closed early: %+v", runs)
	}
	st.m.process(proc{pid: 60, argv: []string{"cargo", "test"}, start: 1012, pssKB: 2500 * mb})
	eventually(t, "the tests", st.sampled(2500))
	st.m.end(60)
	st.cli("release", a.Approval)
	eventually(t, "written", func() bool { return len(st.history()) == 1 })
	if r := st.history()[0]; r.MemoryMB != 2500 {
		t.Errorf("%+v", r)
	}
}

// A call in the background ends long before its job.
func TestDurationLastsAsLongAsTheJobWasSeen(t *testing.T) {
	st := newServiceTest(t)
	dir := st.project("p")
	a := st.heavyIn(dir, "cargo build")
	st.m.process(cargo(50, 1001, 700))
	st.m.uptime(1010)
	st.running()
	eventually(t, "sampled", st.sampled(700))
	st.cli("release", a.Approval)
	st.m.uptime(1051)
	st.m.process(cargo(50, 1001, 900))
	eventually(t, "seen later", st.sampled(900))
	st.m.end(50)
	eventually(t, "written", func() bool { return len(st.history()) == 1 })
	if r := st.history()[0]; r.Seconds != 50 {
		t.Errorf("%+v", r)
	}
}

func TestAnUnreadableHistoryIsNotErased(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads everything")
	}
	st := newServiceTest(t)
	dir := st.project("p")
	st.seed(past(dir, "npm test", 1000, 1))
	before := st.sandbox.read(st.historyPath())
	if err := os.Chmod(st.historyPath(), 0); err != nil {
		t.Fatal(err)
	}
	st.heavyIn(dir, "cargo build")
	st.m.process(cargo(50, 1001, 900))
	st.m.uptime(1010)
	cmd := st.command("", "service")
	var said bytes.Buffer
	cmd.Stderr = &said
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { kill(cmd) })
	eventually(t, "sampled", st.sampled(900))
	st.m.end(50)
	eventually(t, "closed", func() bool {
		return !strings.Contains(st.sandbox.read(filepath.Join(st.run, "agent-peace/approvals.json")), `"watch"`)
	})
	stop(t, cmd)
	if err := os.Chmod(st.historyPath(), 0o600); err != nil {
		t.Fatal(err)
	}
	if after := st.sandbox.read(st.historyPath()); after != before {
		t.Errorf("replaced: %s", after)
	}
	if !strings.Contains(said.String(), "could not record") {
		t.Errorf("silent: %s", said.String())
	}
}

// Quick commands one after another must not keep the service walking /proc.
func TestEarlySamplesHaveACPUBudget(t *testing.T) {
	st := newServiceTest(t)
	st.heavyIn(st.project("p"), "cargo build")
	st.m.process(cargo(50, 1001, 900))
	st.m.uptime(1003) // 2 s old: an early sample
	c := inside(st)
	c.paid = time.Now().Add(time.Minute) // spent for now
	c.sampled = time.Now().Add(-3 * time.Second)
	c.learn()
	if l := readLedger(); l.Watch[0].Samples != 0 {
		t.Errorf("over budget: %+v", l.Watch)
	}
	st.m.uptime(1100)
	c.sampled = time.Now().Add(-c.every) // the slow tick is never held back
	c.learn()
	if l := readLedger(); l.Watch[0].Samples != 1 {
		t.Errorf("slow tick: %+v", l.Watch)
	}
	st.m.uptime(1003)
	c.paid, c.sampled = time.Time{}, time.Time{}
	c.learn()
	if l := readLedger(); l.Watch[0].Samples != 2 || !c.paid.After(time.Now().Add(-time.Minute)) {
		t.Errorf("paid for: %+v, %v", l.Watch, c.paid)
	}
}

// Runs sampled too little never push the good ones out, so they need their own
// horizon: an old outlier among them must age out.
func TestAnOldThinOutlierAgesOut(t *testing.T) {
	s := newSandbox(t)
	dir := s.project("p")
	runs := []learnedRun{thin(dir, "npm test", 10000, 1)}
	for range 5 {
		runs = append(runs, thin(dir, "npm test", 100, 1))
	}
	s.seed(runs...)
	var list []struct {
		EstimateMB int `json:"estimate_mb"`
	}
	s.parse(s.runFrom(dir, "learned", "--json"), &list)
	if len(list) != 1 || list[0].EstimateMB != 2048 { // the least for a thin one
		t.Errorf("%+v", list)
	}
}

// The budget only limits the early samples: the slow one always passes.
func TestTheSlowSampleIsNeverHeldBack(t *testing.T) {
	st := newServiceTest(t)
	st.heavyIn(st.project("p"), "cargo build")
	st.m.process(cargo(50, 1001, 900))
	st.m.uptime(1003) // a young job: its next sample would be an early one
	c := inside(st)
	c.paid = time.Now().Add(time.Minute)
	c.sampled = time.Now().Add(-c.every)
	c.learn()
	if l := readLedger(); l.Watch[0].Samples != 1 {
		t.Errorf("held back: %+v", l.Watch)
	}
}

// A background call is never released, so a line whose next step does not come
// has to end by itself.
func TestALineNobodyReleasesClosesAfterAGrace(t *testing.T) {
	st := newServiceTest(t)
	st.heavyIn(st.project("p"), "cargo build || cargo test")
	st.m.process(cargo(50, 1001, 700))
	st.m.uptime(1010)
	st.running()
	eventually(t, "sampled", st.sampled(700))
	st.m.end(50)
	st.m.uptime(1075)
	eventually(t, "closed", func() bool { return len(st.history()) == 1 })
	if r := st.history()[0]; r.MemoryMB != 700 || r.Seconds != 9 {
		t.Errorf("%+v", r)
	}
}

// Light steps may take long: while the shell of the line runs, it is not over.
func TestALineStaysOpenWhileItsShellRuns(t *testing.T) {
	st := newServiceTest(t)
	st.heavyIn(st.project("p"), "cargo build && sleep 90 && cargo test")
	st.m.process(proc{pid: 40, comm: "bash"})
	st.m.process(proc{pid: 50, ppid: 40, argv: []string{"cargo", "build"}, start: 1001, pssKB: 700 * mb})
	st.m.uptime(1010)
	st.running()
	eventually(t, "the build", st.sampled(700))
	st.m.end(50)
	st.m.uptime(1100)
	time.Sleep(300 * time.Millisecond)
	if runs := st.history(); len(runs) != 0 {
		t.Fatalf("closed early: %+v", runs)
	}
	st.m.process(proc{pid: 60, ppid: 40, argv: []string{"cargo", "test"}, start: 1101, pssKB: 2500 * mb})
	eventually(t, "the tests", st.sampled(2500))
	st.m.end(60)
	st.m.end(40)
	st.m.uptime(1200)
	eventually(t, "written", func() bool { return len(st.history()) == 1 })
	if r := st.history()[0]; r.MemoryMB != 2500 {
		t.Errorf("%+v", r)
	}
}

// Where the service runs it empties the watch list itself: a new approval must
// not throw away a run it has seen and not yet written.
func TestASeenRunIsNotExpiredByANewApproval(t *testing.T) {
	st := newServiceTest(t)
	dir := st.project("p")
	st.heavyIn(dir, "cargo build")
	st.m.process(cargo(50, 1001, 900))
	st.m.uptime(1010)
	cmd := st.start()
	eventually(t, "sampled", st.sampled(900))
	stop(t, cmd) // as between two of its ticks
	st.m.end(50)
	st.m.uptime(1000 + 3600)
	st.heavyIn(dir, "npm test")
	st.running()
	eventually(t, "written", func() bool { return len(st.history()) == 1 })
}
