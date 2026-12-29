// The tool was first called aforo. Installing gives back what that install
// changed and removes it.
package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// former is what an install under the first name left, with the settings it
// recorded as changed.
func (it *installTest) former(settings string) {
	state := filepath.Join(it.home, ".local/state/aforo")
	it.writeFile(filepath.Join(it.home, ".local/bin/aforo"), "\x7fELF aforo:binary:5f0c2a", 0o755)
	it.writeFile(filepath.Join(it.agentHome, "extensions/aforo.ts"), "// aforo: old\n", 0o644)
	it.writeFile(filepath.Join(state, "install.json"), `{"agent_homes":["`+it.agentHome+`"],"settings":`+settings+`}`, 0o600)
	it.writeFile(filepath.Join(state, "history.jsonl"), "{}\n", 0o600)
}

var formerFiles = []string{".local/bin/aforo", ".gentle-shell/agent/extensions/aforo.ts", ".local/state/aforo",
	".config/systemd/user/aforo.service"}

func (it *installTest) installedUnderTheNewName() bool {
	return it.exists(".local/bin/agent-peace") && it.exists(".gentle-shell/agent/extensions/agent-peace.ts")
}

func TestInstallingOverTheFormerNameRemovesIt(t *testing.T) {
	it := newInstallTest(t)
	it.writeFile(it.settings(), subagentsJSON, 0o600)
	it.former(`{}`)
	it.writeFile(filepath.Join(it.home, ".config/aforo/config.json"), `{"max_agents": 4}`, 0o600)
	r := it.ok("install")
	for _, path := range formerFiles {
		if it.exists(path) {
			t.Errorf("%s left", path)
		}
	}
	if !it.installedUnderTheNewName() || it.read(it.settings()) != subagentsJSON || it.read(it.log) != "" {
		t.Errorf("%s%s", it.snapshot(), it.read(it.log))
	}
	// The user's own settings stay, and they are told where they are read now.
	if !it.exists(".config/aforo/config.json") || !strings.Contains(r.out, "aforo/config.json") ||
		!strings.Contains(r.out, "agent-peace/config.json") {
		t.Errorf("%s", r.out)
	}
}

func TestInstallingOverTheFormerNameGivesBackWhatItChanged(t *testing.T) {
	it := newInstallTest(t)
	it.writeFile(it.settings(), strings.Replace(subagentsJSON, `"max_concurrency": 3`, `"max_concurrency": 8`, 1), 0o600)
	it.former(`{"` + it.settings() + `":{"had":true,"value":3,"set":"8","created":false}}`)
	it.writeFile(filepath.Join(it.home, ".config/systemd/user/aforo.service"), "# aforo: old\n", 0o644)
	it.writeFile(filepath.Join(it.home, ".local/state/aforo/on.json"), `{"todos":true}`, 0o600)
	it.writeFile(filepath.Join(it.run, "aforo/ceiling.json"), `{"unit":"`+agentUnit+`","memory_high":"123","cpu_weight":""}`, 0o600)
	it.ok("install")
	if got := it.read(it.settings()); got != subagentsJSON {
		t.Errorf("settings: %s", got)
	}
	calls := it.read(it.log)
	for _, call := range []string{"--user disable --now aforo.service",
		"--user set-property --runtime " + agentUnit + " MemoryHigh=123 CPUWeight=", "--user daemon-reload"} {
		if !strings.Contains(calls, call) {
			t.Errorf("missing %q in %q", call, calls)
		}
	}
	for _, path := range formerFiles {
		if it.exists(path) {
			t.Errorf("%s left", path)
		}
	}
	if _, err := os.Stat(filepath.Join(it.run, "aforo/ceiling.json")); err == nil {
		t.Error("the record of the limits is left")
	}
	// The new one starts off, whatever the old one was.
	if !it.installedUnderTheNewName() || it.read(it.switchesFile()) != "" || it.exists(".config/systemd/user/agent-peace.service") {
		t.Errorf("%s", it.snapshot())
	}
}

func TestAFormerInstallThatCannotBeGivenBackStopsTheInstall(t *testing.T) {
	it := newInstallTest(t)
	it.former(`{}`)
	it.writeFile(filepath.Join(it.home, ".config/systemd/user/aforo.service"), "# aforo: old\n", 0o644)
	it.writeFile(filepath.Join(it.run, "aforo/ceiling.json"), `{"unit":"`+agentUnit+`","memory_high":"123","cpu_weight":""}`, 0o600)
	it.script("systemctl", `case "$*" in *set-property*) exit 1 ;; esac`+"\n")
	r := it.cli("install")
	if r.code == 0 || it.installedUnderTheNewName() {
		t.Errorf("%+v\n%s", r, it.snapshot())
	}
	for _, path := range []string{".local/bin/aforo", ".local/state/aforo/install.json", ".config/systemd/user/aforo.service"} {
		if !it.exists(path) {
			t.Errorf("%s removed although the release failed", path)
		}
	}
	it.script("systemctl", "exit 0\n")
	it.ok("install")
	if it.exists(".local/bin/aforo") || !it.installedUnderTheNewName() {
		t.Errorf("retry: %s", it.snapshot())
	}

	damaged := newInstallTest(t)
	damaged.former(`{}`)
	damaged.writeFile(filepath.Join(damaged.home, ".local/state/aforo/install.json"), "{broken", 0o600)
	before := damaged.snapshot()
	if r := damaged.cli("install"); r.code != 1 || damaged.snapshot() != before || !strings.Contains(r.errOut, "aforo/install.json") {
		t.Errorf("%+v", r)
	}
}

func TestADryRunShowsTheFormerRemoval(t *testing.T) {
	it := newInstallTest(t)
	it.former(`{}`)
	before := it.snapshot()
	r := it.ok("install", "--dry-run")
	if it.snapshot() != before || !strings.Contains(r.out, "would: remove "+filepath.Join(it.home, ".local/bin/aforo")) {
		t.Errorf("%s", r.out)
	}
}

func TestSomebodyElsesAforoIsLeftAlone(t *testing.T) {
	it := newInstallTest(t)
	it.writeFile(filepath.Join(it.home, ".local/bin/aforo"), "#!/bin/sh\necho other\n", 0o755)
	it.writeFile(filepath.Join(it.home, ".config/systemd/user/aforo.service"), "[Service]\n", 0o644)
	it.writeFile(filepath.Join(it.agentHome, "extensions/aforo.ts"), "// someone else's\n", 0o644)
	r := it.ok("install")
	if strings.Contains(r.out, "aforo") || !it.exists(".local/bin/aforo") || !it.exists(".gentle-shell/agent/extensions/aforo.ts") ||
		!it.exists(".config/systemd/user/aforo.service") || it.read(it.log) != "" {
		t.Errorf("%s\n%s", r.out, it.snapshot())
	}
}

func TestTheFormerDockerSliceIsOurs(t *testing.T) {
	const old = `{"cgroup-parent": "aforo-docker.slice"}`
	d := newDockerTest(t)
	d.writeFile(d.config, old, 0o644)
	former := filepath.Join(filepath.Dir(d.slice), "aforo-docker.slice")
	d.writeFile(former, "[Slice]\n", 0o644)
	if r := d.install("n\n"); r.code != 0 || d.json()["cgroup-parent"] != "agent_peace_docker.slice" || d.read(former) != "" {
		t.Errorf("%+v %v", r, d.json())
	}
	s := newSandbox(t)
	if r := s.cliIn(old, "docker-json", "remove"); r.code != 0 || strings.Contains(r.out, "cgroup-parent") {
		t.Errorf("%+v", r)
	}
}
