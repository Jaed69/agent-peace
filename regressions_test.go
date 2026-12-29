package main

// Regressions found by the independent verification of T2.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// S8: naming a program is not running it.
func TestNamingAProgramIsNotHeavy(t *testing.T) {
	s := newSandbox(t)
	s.idle(16*gb, 16)
	for _, command := range []string{
		"command -v pytest", "command -V pytest && echo ok",
		"case \"$1\" in\n  pytest) echo x;;\nesac",
		"cargo build --help", "docker build --help", "npm test --help",
	} {
		if s.heavy(command).Heavy {
			t.Errorf("heavy: %q", command)
		}
	}
}

// S8: a job that stays on must not keep the only turn for hours.
func TestLongLivedJobDoesNotHoldTheTurn(t *testing.T) {
	s := newSandbox(t)
	for _, argv := range [][]string{
		{"docker", "compose", "up", "--build"}, {"npm run build --watch"}, {"npm test"},
	} {
		s.forget()
		m := s.idle(thisLaptopKB, 16)
		m.process(proc{pid: 10, argv: argv, start: 5})
		m.uptime(40000)
		if a := s.heavy("pytest -n 4"); !a.Allowed {
			t.Errorf("%q: %+v", argv, a)
		}
	}
}

// S10: whatever goes wrong when starting aforo, the call goes through.
func TestExtensionFailsOpenWhenSpawnThrows(t *testing.T) {
	e := newExtensionTest(t, no)
	broken := filepath.Join(e.bin, "broken")
	e.writeFile(broken, "\x7fELF\x02\x01\x01\x00", 0o755) // spawn throws ENOEXEC
	for _, program := range []string{broken, filepath.Join(broken, "aforo")} {
		e.env["AFORO_BIN"] = program
		for i, o := range e.play(spawn, bash("cargo build")) {
			if o.Result != nil {
				t.Errorf("%s step %d: %+v", program, i, o.Result)
			}
		}
	}
}

// S8, S10: a heavy command that has ended gives its turn back at once.
func TestFinishedCommandGivesItsTurnBack(t *testing.T) {
	e := newExtensionTest(t, yes)
	e.idle(thisLaptopKB, 16)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	e.env["AFORO_BIN"] = self // the real CLI
	first, second := bash("go test ./..."), bash("go test ./...")
	first["id"], second["id"] = "a", "b"
	for i, o := range e.play(first, act{"end": "a"}, second) {
		if o.Result != nil {
			t.Errorf("call %d: %+v", i, o.Result)
		}
	}
}

// S13: uninstalling can be retried after fixing the settings file.
func TestUninstallCanBeRetried(t *testing.T) {
	s := newSandbox(t)
	s.script("systemctl", "exit 0\n")
	settings := filepath.Join(s.home, ".gentle-shell/agent/subagents.json")
	installed := filepath.Join(s.home, ".local/bin/aforo")
	s.writeFile(settings, "{\n  \"max_concurrency\": 2\n}\n", 0o600)
	s.aforo("instalar")
	s.aforo("activar", "--todos")
	good := s.read(settings)
	s.writeFile(settings, good+"}", 0o600)
	if r := s.aforo("desinstalar"); r.code == 0 {
		t.Errorf("%+v", r)
	}
	if _, err := os.Stat(installed); err != nil {
		t.Error("the program is gone, so nobody can retry")
	}
	s.writeFile(settings, good, 0o600)
	s.aforo("desinstalar")
	if got := s.read(settings); got != "{\n  \"max_concurrency\": 2\n}\n" {
		t.Errorf("%q", got)
	}
}

// S12: the help offers `aforo [estado] [--json]`.
func TestJSONWithoutCommand(t *testing.T) {
	s := newSandbox(t)
	s.idle(16*gb, 16)
	if r := s.aforo("--json"); r.code != 0 {
		t.Errorf("%+v", r)
	}
}

// S13: a retry must still stop the service when systemctl failed the first time.
func TestUninstallRetryStillDisablesTheService(t *testing.T) {
	it := newInstallTest(t)
	it.everything()
	it.script("systemctl", "echo 'Failed to connect to bus' >&2\nexit 1\n")
	if r := it.aforo("desinstalar"); r.code == 0 {
		t.Fatalf("%+v", r)
	}
	it.script("systemctl", `echo "$@" >> "`+it.log+`"`+"\n")
	it.ok("desinstalar")
	if !strings.Contains(it.read(it.log), "--user disable --now aforo.service") {
		t.Errorf("the service was never stopped: %q", it.read(it.log))
	}
}

// otherJobTookIt: two slots. A was approved first but is still in its light part,
// so the job of B was matched to the approval of A. It returns both approvals.
func otherJobTookIt(s *sandbox) (*machine, reply, reply) {
	s.config(`{"heavy_slots": 2}`) // by cost, B would have to wait for A to start
	m := s.idle(32*gb, 16)
	first := s.heavy("npm ci && npm run build")
	m.uptime(1001)
	second := s.heavy("cargo build")
	m.process(proc{pid: 60, argv: []string{"cargo", "build"}, start: 1002})
	m.uptime(1003)
	s.heavy("npm test") // refused, but it matches the running job to an approval
	return m, first, second
}

func (s *sandbox) onlyOneFits(what string) {
	s.t.Helper()
	if third, fourth := s.heavy("npm test"), s.heavy("npm test"); !third.Allowed || fourth.Allowed {
		s.t.Errorf("%s: one place was free, the other is taken: %+v %+v", what, third, fourth)
	}
}

// S7, S8: a release must not free the place of an approved job that has not started.
func TestReleaseKeepsTheOtherApproval(t *testing.T) {
	s := newSandbox(t)
	ended := proc{pid: 60, argv: []string{"true"}, start: 1002}

	m, _, second := otherJobTookIt(s)
	m.process(ended)
	s.aforo("liberar", second.Approval)
	s.onlyOneFits("released at once")

	s.forget()
	m, _, second = otherJobTookIt(s)
	m.process(ended)
	if a := s.heavy("npm test"); !a.Allowed { // the end is seen before the release arrives
		t.Fatalf("%+v", a)
	}
	s.aforo("liberar", second.Approval)
	if a := s.heavy("npm test"); a.Allowed {
		t.Errorf("the first call and the last one hold both places: %+v", a)
	}
}

// The job is still running, so it was the first one's: the second only gives back its own.
func TestReleaseWhileTheMatchedJobRuns(t *testing.T) {
	s := newSandbox(t)
	_, _, second := otherJobTookIt(s)
	s.aforo("liberar", second.Approval)
	s.onlyOneFits("still running")
}

// Both calls ended: both places are free.
func TestBothReleasesFreeBothPlaces(t *testing.T) {
	s := newSandbox(t)
	m, first, second := otherJobTookIt(s)
	m.process(proc{pid: 60, argv: []string{"true"}, start: 1002})
	s.aforo("liberar", second.Approval)
	s.aforo("liberar", first.Approval)
	if third, fourth := s.heavy("npm test"), s.heavy("npm test"); !third.Allowed || !fourth.Allowed {
		t.Errorf("%+v %+v", third, fourth)
	}
}
