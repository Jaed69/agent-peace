package main

// Regressions found by the independent verification of T2.

import (
	"os"
	"path/filepath"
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
