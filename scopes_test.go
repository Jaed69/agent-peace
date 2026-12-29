package main

// S33: off by default; `--todos` alone touches what every chat shares.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// --- helpers ---

type switched struct{ Todos bool }

func (s *sandbox) switchesFile() string { return filepath.Join(s.home, ".local/state/aforo/on.json") }

func (s *sandbox) switched() (on switched) {
	s.t.Helper()
	if text := s.read(s.switchesFile()); text != "" {
		s.parse(result{out: text}, &on)
	}
	return on
}

// outside makes them run in a terminal.
func (s *sandbox) outside() {
	m := &machine{s: s, totalKB: 16 * gb}
	m.process(proc{pid: 7, comm: "konsole"})
	m.process(proc{pid: os.Getpid(), comm: "bash", ppid: 7})
}

// installed is a sandbox where aforo is installed and nothing is on.
func installed(t *testing.T) *installTest {
	it := newInstallTest(t)
	it.writeFile(it.settings(), subagentsJSON, 0o600)
	it.ok("instalar")
	return it
}

// everything installs aforo and turns it on for everything.
func (it *installTest) everything() {
	it.t.Helper()
	it.ok("instalar")
	it.ok("activar", "--todos")
}

func TestInstallingTurnsNothingOn(t *testing.T) {
	it := newInstallTest(t)
	it.writeFile(it.settings(), subagentsJSON, 0o600)
	r := it.ok("instalar")
	if it.read(it.settings()) != subagentsJSON || it.read(it.log) != "" || it.exists(".config/systemd") || it.read(it.switchesFile()) != "" {
		t.Errorf("changed something:\n%s%s", it.snapshot(), it.read(it.log))
	}
	if !it.exists(".local/bin/aforo") || !it.exists(".gentle-shell/agent/extensions/aforo.ts") || !strings.Contains(r.out, "apagado") {
		t.Errorf("%s\n%s", r.out, it.snapshot())
	}
	it.outside()
	if r := it.aforo("estado"); !strings.Contains(r.out, "Apagado") || !strings.Contains(r.out, "activar") {
		t.Errorf("%s", r.out)
	}
	if help := it.aforo("ayuda"); !strings.Contains(help.out, "activar") || !strings.Contains(help.out, "apagar") || !strings.Contains(help.out, "--todos") {
		t.Errorf("%s", help.out)
	}
}

func TestActivarNeedsAnInstall(t *testing.T) {
	s := newSandbox(t)
	if r := s.aforo("activar", "--todos"); r.code != 1 || !strings.Contains(r.errOut, "aforo instalar") || s.read(s.switchesFile()) != "" {
		t.Errorf("%+v", r)
	}
}

func TestTodosOnAndOffGivesEverythingBack(t *testing.T) {
	it := installed(t)
	before := it.snapshot()
	it.outside()
	it.ok("activar", "--todos")
	if on := it.switched(); !on.Todos {
		t.Fatalf("%+v", on)
	}
	if !strings.Contains(it.read(it.settings()), `"max_concurrency": 8`) || !it.exists(".config/systemd/user/aforo.service") ||
		!strings.Contains(it.read(it.log), "--user restart aforo.service") {
		t.Fatalf("not on:\n%s%s", it.snapshot(), it.read(it.log))
	}
	// What the user edits meanwhile stays.
	it.writeFile(it.settings(), strings.Replace(it.read(it.settings()), `"background"`, `"task"`, 1), 0o600)
	it.ok("apagar", "--todos")
	want := strings.Replace(before, `"background"`, `"task"`, 1)
	if got := it.snapshot(); got != want || !strings.Contains(it.read(it.log), "--user disable --now aforo.service") {
		t.Errorf("not given back:\n%s\nwant\n%s\n%s", got, want, it.read(it.log))
	}
}

func TestTodosStaysOnUntilEverythingIsGivenBack(t *testing.T) {
	it := installed(t)
	it.outside()
	it.ok("activar", "--todos")
	it.script("systemctl", "echo 'Failed to connect to bus: Connection refused' >&2\nexit 1\n")
	r := it.aforo("apagar", "--todos")
	if r.code == 0 || !it.switched().Todos || !it.exists(".config/systemd/user/aforo.service") {
		t.Fatalf("%+v %+v", r, it.switched())
	}
	it.script("systemctl", `echo "$@" >> "`+it.log+`"`+"\n")
	it.ok("apagar", "--todos")
	if it.read(it.switchesFile()) != "" || it.exists(".config/systemd/user/aforo.service") {
		t.Errorf("retry: %s", it.snapshot())
	}
}

func TestReinstallingKeepsEverythingOn(t *testing.T) {
	it := installed(t)
	it.ok("activar", "--todos")
	calls := len(it.read(it.log))
	it.config(`{"max_agents": 5}`)
	it.ok("instalar")
	if !strings.Contains(it.read(it.settings()), `"max_concurrency": 5`) || !strings.Contains(it.read(it.log)[calls:], "restart") {
		t.Errorf("%s %s", it.read(it.settings()), it.read(it.log)[calls:])
	}
}

func TestUninstallTurnsEverythingOffFirst(t *testing.T) {
	it := installed(t)
	it.ok("activar", "--todos")
	it.ok("desinstalar")
	if it.read(it.switchesFile()) != "" || it.read(it.settings()) != subagentsJSON || it.exists(".config/systemd/user/aforo.service") ||
		it.exists(".local/bin/aforo") || it.exists(".local/state/aforo") {
		t.Errorf("%s", it.snapshot())
	}
}
