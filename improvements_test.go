package main

// The non-blocking improvements of L12.

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// --- approvals ---

// Two slots. The job of B was matched to the approval of A, so A's owner keeps
// an approval that sits with a process. When B's job ends, A still needs its place.
func TestKeepRenewsAMatchedApproval(t *testing.T) {
	s := newSandbox(t)
	m, first, second := otherJobTookIt(s)
	for _, now := range []int{1015, 1030} {
		m.uptime(now)
		var a reply
		s.parse(s.aforoIn("npm test", "pesado", "--json", "--mantener", first.Approval, "--mantener", second.Approval), &a)
		if a.Allowed {
			t.Fatalf("at %d: %+v", now, a)
		}
	}
	m.process(proc{pid: 60, argv: []string{"true"}, start: 1002})
	s.aforo("liberar", second.Approval)
	s.onlyOneFits("the first call is still waiting to run its job")
}

func TestHeldLockFailsOpenWithinASecond(t *testing.T) {
	s := newSandbox(t)
	roomForOne(s, 2)
	s.agent() // creates the folder; no place is left
	lock, err := os.OpenFile(filepath.Join(s.run, "aforo/lock"), os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"agente", "--json"}, {"liberar", "x"}} {
		cmd := s.command("", args...)
		timer := time.AfterFunc(8*time.Second, func() { _ = cmd.Process.Kill() })
		start := time.Now()
		r := s.exec(cmd)
		timer.Stop()
		if took := time.Since(start); r.code != 0 || took < 900*time.Millisecond || took > 3*time.Second {
			t.Errorf("%v: %+v after %v", args, r, took)
		}
		if args[0] == "agente" {
			var a reply
			s.parse(r, &a)
			if !a.Allowed {
				t.Errorf("%+v", a)
			}
		}
	}
}

// --- service ---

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

// ourLimits is what the cgroup shows once aforo has set its values.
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
	if r := st.aforo("servicio", "--soltar"); r.code != 0 {
		t.Fatalf("%+v", r)
	}
	if calls := st.calls(); len(calls) != 3 || calls[2] != original {
		t.Errorf("%q", calls)
	}
	st.aforo("servicio", "--soltar")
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
	if r := st.aforo("servicio", "--soltar"); r.code == 0 {
		t.Errorf("a failed release must not look done: %+v", r)
	}
	os.Remove(broken)
	if r := st.aforo("servicio", "--soltar"); r.code != 0 {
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

// `--soltar` by hand while the service runs: the next change needs the record back.
func TestRecordComesBackWithTheNextChange(t *testing.T) {
	st := newServiceTest(t)
	st.ownLimits(agentUnit)
	cmd := st.start()
	st.settle(1)
	st.aforo("servicio", "--soltar")
	st.slice("system.slice", 4000)
	st.settle(3)
	kill(cmd)
	st.aforo("servicio", "--soltar")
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

// --- install and uninstall ---

// crashedService leaves behind a service that set the ceiling and died.
func (it *installTest) crashedService() {
	it.t.Helper()
	it.env["AFORO_INTERVALO"] = "30ms"
	m := it.idle(16*gb, 16)
	dir := unitDir(agentUnit)
	m.write(dir+"cpu.weight", "100\n")
	m.write(dir+"memory.high", "max\n")
	cmd := it.command("", "servicio")
	if err := cmd.Start(); err != nil {
		it.t.Fatal(err)
	}
	for range 500 {
		if strings.Contains(it.read(it.log), "set-property") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	kill(cmd)
}

func TestDamagedRecordStopsBeforeAnyChange(t *testing.T) {
	for _, damage := range []string{"{broken", "", "null", "{}"} {
		it := newInstallTest(t)
		it.writeFile(it.settings(), subagentsJSON, 0o600)
		it.ok("instalar")
		it.writeFile(filepath.Join(it.home, ".local/state/aforo/install.json"), damage, 0o600)
		before, calls := it.snapshot(), it.read(it.log)
		for _, command := range []string{"instalar", "desinstalar"} {
			r := it.aforo(command)
			if r.code != 1 || it.snapshot() != before || it.read(it.log) != calls || !strings.Contains(r.errOut, "install.json") {
				t.Errorf("%s with %q: %+v", command, damage, r)
			}
		}
	}
}

func TestProgramStaysWhileTheCeilingIsNotReleased(t *testing.T) {
	it := newInstallTest(t)
	it.ok("instalar")
	it.crashedService()
	it.script("systemctl", `case "$*" in *set-property*) exit 1 ;; esac`+"\n"+`echo "$@" >> "`+it.log+`"`+"\n")
	r := it.aforo("desinstalar")
	for _, path := range []string{".local/bin/aforo", ".local/state/aforo/install.json", ".config/systemd/user/aforo.service"} {
		if !it.exists(path) {
			t.Errorf("%s removed although the release failed", path)
		}
	}
	if r.code == 0 {
		t.Errorf("%+v", r)
	}
	it.script("systemctl", `echo "$@" >> "`+it.log+`"`+"\n")
	it.ok("desinstalar")
	if it.exists(".local/bin/aforo") || !strings.Contains(it.read(it.log), "MemoryHigh=infinity CPUWeight=") {
		t.Errorf("retry: %q", it.read(it.log))
	}
}

func TestUninstallWithoutAUserManager(t *testing.T) {
	const noBus = "echo 'Failed to connect to bus: No such file or directory' >&2\nexit 1\n"
	wants := ".config/systemd/user/default.target.wants/aforo.service"
	setUp := func() *installTest {
		it := newInstallTest(t)
		it.ok("instalar")
		it.crashedService()
		link := filepath.Join(it.home, wants)
		if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("../aforo.service", link); err != nil {
			t.Fatal(err)
		}
		return it
	}

	it := setUp()
	it.script("systemctl", noBus)
	it.ok("desinstalar")
	for _, path := range []string{".local/bin/aforo", ".local/state/aforo/install.json", ".config/systemd/user/aforo.service", wants} {
		if it.exists(path) {
			t.Errorf("no manager: %s left behind", path)
		}
	}

	// A manager that is there and fails, or a service that still runs, is not "nothing to stop".
	for name, prepare := range map[string]func(*installTest){
		"refused": func(it *installTest) {
			it.script("systemctl", "echo 'Failed to connect to bus: Connection refused' >&2\nexit 1\n")
		},
		"service running": func(it *installTest) {
			it.script("systemctl", noBus)
			m := &machine{s: it.sandbox, totalKB: 16 * gb}
			m.process(proc{pid: 40, argv: []string{"/h/.local/bin/aforo", "servicio"}})
		},
	} {
		it := setUp()
		prepare(it)
		if r := it.aforo("desinstalar"); r.code == 0 || !it.exists(".local/bin/aforo") {
			t.Errorf("%s: %+v", name, r)
		}
	}
}

func TestFailedReinstallKeepsTheOriginalValue(t *testing.T) {
	for _, retry := range []bool{false, true} {
		it := newInstallTest(t)
		it.writeFile(it.settings(), subagentsJSON, 0o600) // 3
		it.ok("instalar")
		it.config(`{"max_agents": 12}`)
		if err := os.Chmod(it.agentHome, 0o500); err != nil {
			t.Fatal(err)
		}
		r := it.aforo("instalar")
		if err := os.Chmod(it.agentHome, 0o755); err != nil {
			t.Fatal(err)
		}
		if r.code == 0 {
			t.Fatalf("%+v", r)
		}
		if retry {
			it.ok("instalar")
		}
		it.ok("desinstalar")
		if got := it.read(it.settings()); got != subagentsJSON {
			t.Errorf("retry %v: %s", retry, got)
		}
	}
}

func TestGoingBackToAnEarlierValueIsTheUsersChoice(t *testing.T) {
	it := newInstallTest(t)
	it.writeFile(it.settings(), subagentsJSON, 0o600)
	it.ok("instalar")
	it.config(`{"max_agents": 12}`)
	it.ok("instalar")
	chosen := strings.Replace(subagentsJSON, `"max_concurrency": 3`, `"max_concurrency": 8`, 1)
	it.writeFile(it.settings(), chosen, 0o600)
	it.ok("desinstalar")
	if got := it.read(it.settings()); got != chosen {
		t.Errorf("%s", got)
	}
}

// --- extension ---

const sibling = `{"allowed":false,"running":3,"limit":3,"reason":"x","sibling":true}`

func TestWaitZeroMeansNoWait(t *testing.T) {
	e := newExtensionTest(t, no)
	e.env["AFORO_RETRY_MS"], e.env["AFORO_WAIT_MS"] = "5000", "0"
	e.env["AFORO_HARNESS_SKIP_PAUSES"] = "1"
	if got := e.play(spawn); got[0].Result == nil {
		t.Fatalf("%+v", got)
	}
	if asks := len(e.asked()); asks != 1 || e.waited != 0 {
		t.Errorf("%d asks, %d ms", asks, e.waited)
	}
}

func TestWaitHasADeadlineInTime(t *testing.T) {
	e := newExtensionTest(t, no)
	e.env["AFORO_BIN"] = e.script("slow", "cat >/dev/null\nsleep 0.2\necho '"+no+"'\n")
	e.env["AFORO_RETRY_MS"], e.env["AFORO_WAIT_MS"] = "100", "500"
	got := e.play(spawn)
	if got[0].Result == nil || got[0].Ms < 500 || got[0].Ms > 1200 {
		t.Errorf("slow answers must not stretch the wait: %+v", got)
	}
}

func TestOneNoticeWhenAforoDoesNotAnswer(t *testing.T) {
	e := newExtensionTest(t, "garbage")
	got := e.play(spawn, bash("cargo build"), spawn, act{"tool": "bash", "input": act{"command": "ls"}})
	for _, o := range got {
		if o.Result != nil {
			t.Errorf("%+v", o)
		}
	}
	if len(e.notices) != 1 || !strings.Contains(e.notices[0], "aforo") {
		t.Errorf("%q", e.notices)
	}
	// Answers, refusals and releases are not a failure to answer.
	e = newExtensionTest(t, yes, "", no)
	e.env["AFORO_WAIT_MS"] = "0"
	e.play(bash("cargo build"), act{"end": "call"}, spawn)
	if len(e.notices) != 0 {
		t.Errorf("%q", e.notices)
	}
}

func TestSiblingAnswerIsAskedOnce(t *testing.T) {
	e := newExtensionTest(t, sibling)
	got := e.play(spawn)
	if got[0].Result == nil || !strings.Contains(got[0].Result.Reason, "uno tras otro") {
		t.Fatalf("%+v", got)
	}
	if calls := e.asked(); len(calls) != 1 {
		t.Errorf("%q", calls)
	}
}

func TestExtensionReleasesOnce(t *testing.T) {
	e := newExtensionTest(t, yes)
	e.play(toolCall("a", "bash", "cargo build"), act{"end": "a"}, act{"end": "a"}, toolCall("b", "bash", "ls"), act{"end": "b"})
	calls := e.asked()
	if len(calls) != 2 || calls[1] != "liberar a1" {
		t.Errorf("%q", calls)
	}
}

// --- docker ---

func TestDockerJSONFailsWhenItCannotWrite(t *testing.T) {
	s := newSandbox(t)
	full, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
	if errors.Is(err, os.ErrNotExist) {
		t.Skip("no /dev/full")
	}
	defer full.Close()
	for _, args := range [][]string{{"docker-json", "poner"}, {"docker-json", "quitar"}} {
		cmd := s.command(`{"cgroup-parent": "mine.slice"}`, args...)
		if args[1] == "poner" {
			cmd = s.command(`{}`, args...)
		}
		cmd.Stdout = full
		_ = cmd.Run()
		if cmd.ProcessState.ExitCode() == 0 {
			t.Errorf("%v reported success", args)
		}
	}
}

func TestFailedRestartSaysHowToGoBack(t *testing.T) {
	d := newDockerTest(t)
	d.writeFile(d.config, daemonJSON, 0o644)
	d.script("systemctl", `[ "$1" != restart ]`+"\n")
	r := d.install("s\n")
	backups := d.backups()
	if len(backups) != 1 {
		t.Fatalf("%v", backups)
	}
	all := r.out + r.errOut
	if r.code == 0 || !strings.Contains(all, backups[0]) || !strings.Contains(all, "instalar-docker.sh --quitar") {
		t.Errorf("%+v", r)
	}
}

func TestRemovingNeedsNoValidator(t *testing.T) {
	d := newDockerTest(t)
	d.writeFile(d.config, daemonJSON, 0o644)
	if r := d.install("n\n"); r.code != 0 {
		t.Fatalf("%+v", r)
	}
	d.script("dockerd", "exit 127\n") // as if it were gone
	if r := d.install("n\n", "--quitar"); r.code != 0 {
		t.Fatalf("%+v", r)
	}
	if _, has := d.json()["cgroup-parent"]; has {
		t.Errorf("%v", d.json())
	}
}

// --- a unit that no longer exists ---

// What systemd 261 answers for a unit that does not exist.
const goneUnit = `case "$*" in *set-property*old.service*)
	echo "Failed to set unit properties on old.service: Unit old.service not found." >&2; exit 1 ;; esac
`

// S9: a unit that is gone has no limits to give back, so the new one gets its own.
func TestServiceMovesOnWhenTheOldUnitIsGone(t *testing.T) {
	st := newServiceTest(t)
	st.script("systemctl", goneUnit+`echo "$@" >> "`+st.log+`"`+"\n")
	st.writeFile(filepath.Join(st.run, "aforo/ceiling.json"), `{"unit":"old.service","memory_high":"infinity","cpu_weight":""}`, 0o600)
	st.unit(agentUnit)
	cmd := st.start()
	calls := strings.Join(st.settle(1), "\n")
	stop(t, cmd)
	if !strings.Contains(calls, agentUnit+" CPUWeight=60 MemoryHigh=") {
		t.Errorf("the new unit got no ceiling: %q", calls)
	}
}

// S13: and it does not keep aforo installed forever.
func TestUninstallWhenTheUnitIsGone(t *testing.T) {
	it := newInstallTest(t)
	it.ok("instalar")
	record := filepath.Join(it.run, "aforo/ceiling.json")
	it.writeFile(record, `{"unit":"old.service","memory_high":"infinity","cpu_weight":""}`, 0o600)
	it.script("systemctl", goneUnit)
	it.ok("desinstalar")
	for _, path := range []string{record, filepath.Join(it.home, ".local/bin/aforo")} {
		if _, err := os.Stat(path); err == nil {
			t.Errorf("still there: %s", path)
		}
	}
}
