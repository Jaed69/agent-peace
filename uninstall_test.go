package main

// Uninstalling: what it gives back, and what stays while something is left to undo.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// crashedService leaves behind a service that set the ceiling and died.
func (it *installTest) crashedService() {
	it.t.Helper()
	it.env["AGENT_PEACE_INTERVAL"] = "30ms"
	m := it.idle(16*gb, 16)
	dir := unitDir(agentUnit)
	m.write(dir+"cpu.weight", "100\n")
	m.write(dir+"memory.high", "max\n")
	cmd := it.command("", "service")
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
		it.everything()
		it.writeFile(filepath.Join(it.home, ".local/state/agent-peace/install.json"), damage, 0o600)
		before, calls := it.snapshot(), it.read(it.log)
		for _, command := range []string{"install", "uninstall"} {
			r := it.cli(command)
			if r.code != 1 || it.snapshot() != before || it.read(it.log) != calls || !strings.Contains(r.errOut, "install.json") {
				t.Errorf("%s with %q: %+v", command, damage, r)
			}
		}
	}
}

func TestProgramStaysWhileTheCeilingIsNotReleased(t *testing.T) {
	it := newInstallTest(t)
	it.everything()
	it.crashedService()
	it.script("systemctl", `case "$*" in *set-property*) exit 1 ;; esac`+"\n"+`echo "$@" >> "`+it.log+`"`+"\n")
	r := it.cli("uninstall")
	for _, path := range []string{".local/bin/agent-peace", ".local/state/agent-peace/install.json", ".config/systemd/user/agent-peace.service"} {
		if !it.exists(path) {
			t.Errorf("%s removed although the release failed", path)
		}
	}
	if r.code == 0 {
		t.Errorf("%+v", r)
	}
	it.script("systemctl", `echo "$@" >> "`+it.log+`"`+"\n")
	it.ok("uninstall")
	if it.exists(".local/bin/agent-peace") || !strings.Contains(it.read(it.log), "MemoryHigh=infinity CPUWeight=") {
		t.Errorf("retry: %q", it.read(it.log))
	}
}

func TestUninstallWithoutAUserManager(t *testing.T) {
	const noBus = "echo 'Failed to connect to bus: No such file or directory' >&2\nexit 1\n"
	wants := ".config/systemd/user/default.target.wants/agent-peace.service"
	setUp := func() *installTest {
		it := newInstallTest(t)
		it.everything()
		it.crashedService()
		link := filepath.Join(it.home, wants)
		if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("../agent-peace.service", link); err != nil {
			t.Fatal(err)
		}
		return it
	}

	it := setUp()
	it.script("systemctl", noBus)
	it.ok("uninstall")
	for _, path := range []string{".local/bin/agent-peace", ".local/state/agent-peace/install.json", ".config/systemd/user/agent-peace.service", wants} {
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
			m.process(proc{pid: 40, argv: []string{"/h/.local/bin/agent-peace", "service"}})
		},
	} {
		it := setUp()
		prepare(it)
		if r := it.cli("uninstall"); r.code == 0 || !it.exists(".local/bin/agent-peace") {
			t.Errorf("%s: %+v", name, r)
		}
	}
}

func TestFailedReinstallKeepsTheOriginalValue(t *testing.T) {
	for _, retry := range []bool{false, true} {
		it := newInstallTest(t)
		it.writeFile(it.settings(), subagentsJSON, 0o600) // 3
		it.everything()
		it.config(`{"max_agents": 12}`)
		if err := os.Chmod(it.agentHome, 0o500); err != nil {
			t.Fatal(err)
		}
		r := it.cli("install")
		if err := os.Chmod(it.agentHome, 0o755); err != nil {
			t.Fatal(err)
		}
		if r.code == 0 {
			t.Fatalf("%+v", r)
		}
		if retry {
			it.ok("install")
		}
		it.ok("uninstall")
		if got := it.read(it.settings()); got != subagentsJSON {
			t.Errorf("retry %v: %s", retry, got)
		}
	}
}

func TestGoingBackToAnEarlierValueIsTheUsersChoice(t *testing.T) {
	it := newInstallTest(t)
	it.writeFile(it.settings(), subagentsJSON, 0o600)
	it.everything()
	it.config(`{"max_agents": 12}`)
	it.ok("install")
	chosen := strings.Replace(subagentsJSON, `"max_concurrency": 3`, `"max_concurrency": 8`, 1)
	it.writeFile(it.settings(), chosen, 0o600)
	it.ok("uninstall")
	if got := it.read(it.settings()); got != chosen {
		t.Errorf("%s", got)
	}
}

// And it does not keep it installed forever.
func TestUninstallWhenTheUnitIsGone(t *testing.T) {
	it := newInstallTest(t)
	it.everything()
	record := filepath.Join(it.run, "agent-peace/ceiling.json")
	it.writeFile(record, `{"unit":"old.service","memory_high":"infinity","cpu_weight":""}`, 0o600)
	it.script("systemctl", goneUnit)
	it.ok("uninstall")
	for _, path := range []string{record, filepath.Join(it.home, ".local/bin/agent-peace")} {
		if _, err := os.Stat(path); err == nil {
			t.Errorf("still there: %s", path)
		}
	}
}

// Uninstalling can be retried after fixing the settings file.
func TestUninstallCanBeRetried(t *testing.T) {
	s := newSandbox(t)
	s.script("systemctl", "exit 0\n")
	settings := filepath.Join(s.home, ".gentle-shell/agent/subagents.json")
	installed := filepath.Join(s.home, ".local/bin/agent-peace")
	s.writeFile(settings, "{\n  \"max_concurrency\": 2\n}\n", 0o600)
	s.cli("install")
	s.cli("on", "--all")
	good := s.read(settings)
	s.writeFile(settings, good+"}", 0o600)
	if r := s.cli("uninstall"); r.code == 0 {
		t.Errorf("%+v", r)
	}
	if _, err := os.Stat(installed); err != nil {
		t.Error("the program is gone, so nobody can retry")
	}
	s.writeFile(settings, good, 0o600)
	s.cli("uninstall")
	if got := s.read(settings); got != "{\n  \"max_concurrency\": 2\n}\n" {
		t.Errorf("%q", got)
	}
}

// A retry must still stop the service when systemctl failed the first time.
func TestUninstallRetryStillDisablesTheService(t *testing.T) {
	it := newInstallTest(t)
	it.everything()
	it.script("systemctl", "echo 'Failed to connect to bus' >&2\nexit 1\n")
	if r := it.cli("uninstall"); r.code == 0 {
		t.Fatalf("%+v", r)
	}
	it.script("systemctl", `echo "$@" >> "`+it.log+`"`+"\n")
	it.ok("uninstall")
	if !strings.Contains(it.read(it.log), "--user disable --now agent-peace.service") {
		t.Errorf("the service was never stopped: %q", it.read(it.log))
	}
}

func TestUninstallKeepsEverythingWhenSettingsCannotBeWritten(t *testing.T) {
	it := newInstallTest(t)
	it.writeFile(it.settings(), subagentsJSON, 0o600)
	it.everything()
	installed := it.snapshot()
	if err := os.Chmod(it.agentHome, 0o500); err != nil {
		t.Fatal(err)
	}
	r := it.cli("uninstall")
	if err := os.Chmod(it.agentHome, 0o755); err != nil {
		t.Fatal(err)
	}
	if r.code == 0 || it.snapshot() != installed {
		t.Errorf("%+v\n%s", r, it.snapshot())
	}
	it.ok("uninstall")
	if it.read(it.settings()) != subagentsJSON || it.exists(".local/bin/agent-peace") {
		t.Errorf("retry: %s", it.snapshot())
	}
}
