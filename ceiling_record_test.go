package main

// The limits the agent unit had before the service changed them: recorded, given
// back, and reported when the record is in trouble.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStatusSaysTheCeilingIsSuspended(t *testing.T) {
	s := newSandbox(t)
	s.idle(16*gb, 16)
	if r := s.cli("status"); strings.Contains(r.out, "suspended") {
		t.Errorf("nothing is wrong: %s", r.out)
	}
	s.writeFile(filepath.Join(s.run, "agent-peace/ceiling.json"), "{broken", 0o600)
	if r := s.cli("status"); !strings.Contains(r.out, "suspended") || !strings.Contains(r.out, "ceiling.json") {
		t.Errorf("%s", r.out)
	}
	var st struct {
		Problem string `json:"memory_high_problem"`
	}
	s.parse(s.cli("status", "--json"), &st)
	if !strings.Contains(st.Problem, "ceiling.json") {
		t.Errorf("%q", st.Problem)
	}
}

// A record that cannot be read may be whole: deleting it would lose it.
func TestAReadErrorDoesNotAdviseDeleting(t *testing.T) {
	st := newServiceTest(t)
	record := filepath.Join(st.run, "agent-peace/ceiling.json")
	if err := os.MkdirAll(record, 0o700); err != nil {
		t.Fatal(err)
	}
	r := st.cli("service", "--release")
	if r.code != 1 || !strings.Contains(r.errOut, "cannot read") || strings.Contains(r.errOut, "delete it") {
		t.Errorf("%+v", r)
	}
	if err := os.Remove(record); err != nil {
		t.Fatal(err)
	}
	st.writeFile(record, "{broken", 0o600)
	if r := st.cli("service", "--release"); !strings.Contains(r.errOut, "damaged") || !strings.Contains(r.errOut, "delete it") {
		t.Errorf("a damaged one does: %+v", r)
	}
}

// flaky is a fake systemctl that fails while the returned flag file exists.
func (st *serviceTest) flaky() string {
	broken := filepath.Join(st.tmp, "broken")
	st.script("systemctl", `[ -e "`+broken+`" ] && exit 1`+"\n"+`echo "$@" >> "`+st.log+`"`+"\n")
	return broken
}

func (st *serviceTest) ownLimits(unit string) {
	st.m.write(unitDir(unit)+"cpu.weight", "200\n")
	st.m.write(unitDir(unit)+"memory.high", "12884901888\n")
}

// ourLimits is what the cgroup shows once agent-peace has set its values.
func (st *serviceTest) ourLimits(unit string) {
	st.m.write(unitDir(unit)+"cpu.weight", "60\n")
	st.m.write(unitDir(unit)+"memory.high", "10737418240\n")
}

const original = "--user set-property --runtime " + agentUnit + " MemoryHigh=12884901888 CPUWeight=200"

func kill(cmd *exec.Cmd) {
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
}

func (st *serviceTest) records() []string {
	var files []string
	_ = filepath.Walk(st.run, func(path string, info os.FileInfo, err error) error {
		if err == nil && info.Mode().IsRegular() { // not the FIFO the service sleeps on
			files = append(files, path)
		}
		return nil
	})
	return files
}

func TestServiceRestoresWhatTheUnitHad(t *testing.T) {
	st := newServiceTest(t)
	st.ownLimits(agentUnit)
	cmd := st.start()
	st.settle(1)
	records := st.records()
	if len(records) != 1 {
		t.Fatalf("the previous values must be kept under the runtime folder: %v", records)
	}
	written, _ := os.Stat(records[0])
	st.ourLimits(agentUnit)
	st.slice("system.slice", 4000) // a new value is set
	st.settle(2)
	if again, _ := os.Stat(records[0]); !again.ModTime().Equal(written.ModTime()) {
		t.Error("the record is written only when the previous values change")
	}
	stop(t, cmd)
	if calls := st.calls(); calls[len(calls)-1] != original {
		t.Errorf("%q", calls)
	}
	if left := st.records(); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

func TestPreviousValuesSurviveACrash(t *testing.T) {
	st := newServiceTest(t)
	st.ownLimits(agentUnit)
	cmd := st.start()
	st.settle(1)
	kill(cmd)
	st.ourLimits(agentUnit)

	cmd = st.start() // restarted: ours must not be taken for the original
	st.settle(2)
	kill(cmd)
	if r := st.cli("service", "--release"); r.code != 0 {
		t.Fatalf("%+v", r)
	}
	if calls := st.calls(); len(calls) != 3 || calls[2] != original {
		t.Errorf("%q", calls)
	}
	st.cli("service", "--release")
	if calls := st.calls(); len(calls) != 3 {
		t.Errorf("released twice: %q", calls)
	}
}

func TestReleaseFailureIsReportedAndRemembered(t *testing.T) {
	st := newServiceTest(t)
	st.ownLimits(agentUnit)
	broken := st.flaky()
	cmd := st.start()
	st.settle(1)
	kill(cmd)
	st.writeFile(broken, "", 0o600)
	if r := st.cli("service", "--release"); r.code == 0 {
		t.Errorf("a failed release must not look done: %+v", r)
	}
	os.Remove(broken)
	if r := st.cli("service", "--release"); r.code != 0 {
		t.Errorf("%+v", r)
	}
	if calls := st.calls(); calls[len(calls)-1] != original {
		t.Errorf("%q", calls)
	}
}

func TestUnitIsForgottenOnlyAfterItsRelease(t *testing.T) {
	st := newServiceTest(t)
	st.ownLimits(agentUnit)
	st.unit("other.service")
	broken := st.flaky()
	cmd := st.start()
	st.settle(1)
	st.writeFile(broken, "", 0o600)
	st.config(`{"agent_unit": "other.service"}`)
	time.Sleep(300 * time.Millisecond)
	os.Remove(broken)
	calls := st.settle(3)
	if calls[1] != original || !strings.Contains(calls[2], "other.service CPUWeight=60") {
		t.Errorf("%q", calls)
	}
	stop(t, cmd)
}

// `--release` by hand while the service runs: the next change needs the record back.
func TestRecordComesBackWithTheNextChange(t *testing.T) {
	st := newServiceTest(t)
	st.ownLimits(agentUnit)
	cmd := st.start()
	st.settle(1)
	st.cli("service", "--release")
	st.slice("system.slice", 4000)
	st.settle(3)
	kill(cmd)
	st.cli("service", "--release")
	if calls := st.calls(); len(calls) != 4 || calls[3] != original {
		t.Errorf("%q", calls)
	}
}

func openFiles(t *testing.T) int {
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	return len(entries)
}

// A kernel file that accepts the write and cannot be polled: the registration
// fails half way, and both descriptors must be closed.
func TestFailedTriggerClosesItsDescriptors(t *testing.T) {
	before := openFiles(t)
	for range 10 {
		if _, err := pressureEvents("/proc/thread-self/comm"); err == nil {
			t.Fatal("expected a failure")
		}
	}
	if after := openFiles(t); after > before {
		t.Errorf("%d descriptors left open", after-before)
	}
}

// What systemd 261 answers for a unit that does not exist.
const goneUnit = `case "$*" in *set-property*old.service*)
	echo "Failed to set unit properties on old.service: Unit old.service not found." >&2; exit 1 ;; esac
`

// A unit that is gone has no limits to give back, so the new one gets its own.
func TestServiceMovesOnWhenTheOldUnitIsGone(t *testing.T) {
	st := newServiceTest(t)
	st.script("systemctl", goneUnit+`echo "$@" >> "`+st.log+`"`+"\n")
	st.writeFile(filepath.Join(st.run, "agent-peace/ceiling.json"), `{"unit":"old.service","memory_high":"infinity","cpu_weight":""}`, 0o600)
	st.unit(agentUnit)
	cmd := st.start()
	calls := strings.Join(st.settle(1), "\n")
	stop(t, cmd)
	if !strings.Contains(calls, agentUnit+" CPUWeight=60 MemoryHigh=") {
		t.Errorf("the new unit got no ceiling: %q", calls)
	}
}
