package app

// Install and uninstall in a temporary HOME.

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

const subagentsJSON = `{
  "default_mode": "background",
  "max_concurrency": 3,
  "model_profiles": {
    "worker": {"model": "x/y"}
  }
}
`

type installTest struct {
	*sandbox
	agentHome, log string
}

func newInstallTest(t *testing.T) *installTest {
	s := newSandbox(t)
	it := &installTest{sandbox: s, agentHome: filepath.Join(s.home, ".gentle-shell/agent"), log: filepath.Join(s.tmp, "systemctl.log")}
	s.script("systemctl", `echo "$@" >> "`+it.log+`"`+"\n")
	if err := os.MkdirAll(it.agentHome, 0o755); err != nil {
		t.Fatal(err)
	}
	return it
}

func (it *installTest) settings() string { return filepath.Join(it.agentHome, "subagents.json") }

func (it *installTest) ok(args ...string) result {
	it.t.Helper()
	r := it.cli(args...)
	if r.code != 0 {
		it.t.Fatalf("%v: %+v", args, r)
	}
	return r
}

// snapshot lists every file under HOME with its mode and content.
func (it *installTest) snapshot() string {
	var list strings.Builder
	_ = filepath.WalkDir(it.home, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		info, _ := entry.Info()
		list.WriteString(path + " " + info.Mode().String() + " ")
		if info.Mode().IsRegular() {
			list.WriteString(it.read(path))
		}
		list.WriteString("\n")
		return nil
	})
	return list.String()
}

func (it *installTest) exists(path string) bool {
	_, err := os.Lstat(filepath.Join(it.home, path))
	return err == nil
}

func TestInstallRoundTrip(t *testing.T) {
	it := newInstallTest(t)
	it.writeFile(it.settings(), subagentsJSON, 0o600)
	before := it.snapshot()

	r := it.ok("install", "--dry-run")
	if it.snapshot() != before || it.read(it.log) != "" || !strings.Contains(r.out, "extensions/agent-peace.ts") {
		t.Fatalf("dry run changed something: %s\n%s", r.out, it.snapshot())
	}

	it.everything()
	binary := filepath.Join(it.home, ".local/bin/agent-peace")
	self, _ := os.Executable()
	if info, err := os.Lstat(binary); err != nil || info.Mode() != 0o755 || it.read(binary) != it.read(self) {
		t.Errorf("binary: %v %v", info, err)
	}
	unit := it.read(filepath.Join(it.home, ".config/systemd/user/agent-peace.service"))
	for _, line := range []string{`ExecStart="` + binary + `" service`, `ExecStopPost=-"` + binary + `" service --release`, "WantedBy=default.target"} {
		if !strings.Contains(unit, line) {
			t.Errorf("unit lacks %q:\n%s", line, unit)
		}
	}
	embedded, _ := os.ReadFile("../../extension/agent-peace.ts")
	if got := it.read(filepath.Join(it.agentHome, "extensions/agent-peace.ts")); got == "" || got != string(embedded) {
		t.Error("extension not written")
	}
	want := strings.Replace(subagentsJSON, `"max_concurrency": 3`, `"max_concurrency": 8`, 1)
	if got := it.read(it.settings()); got != want {
		t.Errorf("subagents.json:\n%s", got)
	}
	if info, _ := os.Stat(it.settings()); info.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", info.Mode())
	}
	for _, call := range []string{"--user daemon-reload", "--user enable agent-peace.service", "--user restart agent-peace.service"} {
		if !strings.Contains(it.read(it.log), call) {
			t.Errorf("missing %q in %q", call, it.read(it.log))
		}
	}

	installed := it.snapshot()
	it.ok("install")
	if it.snapshot() != installed {
		t.Errorf("not idempotent:\n%s", it.snapshot())
	}

	r = it.ok("uninstall", "--dry-run")
	if it.snapshot() != installed || !strings.Contains(r.out, "max_concurrency") {
		t.Errorf("dry run changed something: %s", r.out)
	}
	it.ok("uninstall")
	if got := it.snapshot(); got != before {
		t.Errorf("not restored:\n%s\nwant:\n%s", got, before)
	}
	if !strings.Contains(it.read(it.log), "--user disable --now agent-peace.service") {
		t.Errorf("%q", it.read(it.log))
	}
}

func TestInstalledCopyWorksAndUninstalls(t *testing.T) {
	it := newInstallTest(t)
	it.ok("install")
	cmd := it.command("", "uninstall")
	cmd.Path = filepath.Join(it.home, ".local/bin/agent-peace")
	if r := it.exec(cmd); r.code != 0 || it.exists(".local/bin/agent-peace") {
		t.Errorf("%+v", r)
	}
}

func TestUninstallKeepsLaterEdits(t *testing.T) {
	it := newInstallTest(t)
	it.writeFile(it.settings(), subagentsJSON, 0o644)
	it.everything()
	edited := strings.Replace(it.read(it.settings()), `"background"`, `"task"`, 1)
	it.writeFile(it.settings(), edited, 0o644)
	it.ok("uninstall")
	want := strings.Replace(subagentsJSON, `"background"`, `"task"`, 1)
	if got := it.read(it.settings()); got != want {
		t.Errorf("%s", got)
	}
}

func TestUninstallLeavesAValueTheUserChanged(t *testing.T) {
	it := newInstallTest(t)
	it.writeFile(it.settings(), subagentsJSON, 0o644)
	it.everything()
	it.writeFile(it.settings(), `{"max_concurrency": 6}`, 0o644)
	it.ok("uninstall")
	if got := it.read(it.settings()); got != `{"max_concurrency": 6}` {
		t.Errorf("%s", got)
	}

	// Reinstalling after the change must restore the new value, not the old one.
	it.everything()
	it.ok("install")
	it.ok("uninstall")
	if got := it.read(it.settings()); !strings.Contains(got, `"max_concurrency": 6`) {
		t.Errorf("%s", got)
	}
}

func TestMissingKeyAndMissingFile(t *testing.T) {
	it := newInstallTest(t)
	it.writeFile(it.settings(), "{\n  \"default_mode\": \"task\"\n}\n", 0o644)
	it.config(`{"max_agents": 5}`)
	it.everything()
	if got := it.read(it.settings()); !strings.Contains(got, `"max_concurrency": 5`) {
		t.Errorf("%s", got)
	}
	it.ok("uninstall")
	if got := it.read(it.settings()); got != "{\n  \"default_mode\": \"task\"\n}\n" {
		t.Errorf("%q", got)
	}

	os.Remove(it.settings())
	it.everything()
	if got := it.read(it.settings()); got != "{\n  \"max_concurrency\": 5\n}\n" {
		t.Errorf("%q", got)
	}
	it.ok("uninstall")
	if _, err := os.Stat(it.settings()); err == nil {
		t.Error("a file we created must go away")
	}
}

func TestAgentHomeSelection(t *testing.T) {
	for name, want := range map[string]string{
		"GENTLE_PI_AGENT_HOME": "one", "PI_CODING_AGENT_DIR": "two", "gentle-shell": ".gentle-shell/agent", "pi": ".pi/agent",
	} {
		it := newInstallTest(t)
		if name == "pi" {
			os.RemoveAll(filepath.Join(it.home, ".gentle-shell"))
			it.script("pi", "")
		}
		if name == "GENTLE_PI_AGENT_HOME" {
			it.env["PI_CODING_AGENT_DIR"] = filepath.Join(it.home, "two")
		}
		if strings.HasSuffix(name, "HOME") || strings.HasSuffix(name, "DIR") {
			it.env[name] = filepath.Join(it.home, want)
		}
		it.everything()
		if !it.exists(want+"/extensions/agent-peace.ts") || !it.exists(want+"/subagents.json") {
			t.Errorf("%s: not installed into %s", name, want)
		}
		// Uninstall finds it again even without the variable.
		delete(it.env, name)
		delete(it.env, "PI_CODING_AGENT_DIR")
		it.ok("uninstall")
		if it.exists(want+"/extensions/agent-peace.ts") || it.exists(want+"/subagents.json") {
			t.Errorf("%s: left behind", name)
		}
	}
}

func TestInstallRefusesBeforeChangingAnything(t *testing.T) {
	for _, c := range []struct{ path, content string }{
		{".gentle-shell/agent/subagents.json", "{broken"},
		{".gentle-shell/agent/subagents.json", "[1]"},
		{".gentle-shell/agent/extensions/agent-peace.ts", "// someone else's\n"},
		{".local/bin/agent-peace", "#!/bin/sh\necho other\n"},
		{".config/systemd/user/agent-peace.service", "[Service]\n"},
	} {
		it := newInstallTest(t)
		// What only `--all` touches is looked at only then.
		command := []string{"install"}
		if strings.HasSuffix(c.path, "subagents.json") || strings.HasSuffix(c.path, ".service") {
			it.ok("install")
			command = []string{"on", "--all"}
		}
		it.writeFile(filepath.Join(it.home, c.path), c.content, 0o755)
		before := it.snapshot()
		r := it.cli(command...)
		if r.code != 1 || it.snapshot() != before || it.read(it.log) != "" || !strings.Contains(r.errOut, filepath.Base(c.path)) {
			t.Errorf("%s: %+v\n%s", c.path, r, it.snapshot())
		}
	}
}

func TestInstallNeverOpensCredentials(t *testing.T) {
	it := newInstallTest(t)
	for _, name := range []string{"auth.json", "mcp-auth.json"} {
		// Opening a FIFO nobody writes to would hang.
		if err := syscall.Mkfifo(filepath.Join(it.agentHome, name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	it.everything()
	it.ok("uninstall")
}

func TestUninstallWithoutInstall(t *testing.T) {
	it := newInstallTest(t)
	it.writeFile(it.settings(), subagentsJSON, 0o644)
	before := it.snapshot()
	it.ok("uninstall")
	if it.snapshot() != before {
		t.Errorf("%s", it.snapshot())
	}
}

// The original value lives only in the record, so without it nothing may change.
func TestInstallStopsWhenAnEarlierWriteFails(t *testing.T) {
	const original = "{\n  \"max_concurrency\": 3\n}\n"
	for name, blocked := range map[string]string{
		"record":    ".local/state",
		"extension": ".gentle-shell/agent/extensions",
	} {
		t.Run(name, func(t *testing.T) {
			it := newInstallTest(t)
			it.writeFile(it.settings(), original, 0o600)
			path := filepath.Join(it.home, blocked)
			if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.Mkdir(path, 0o555)); err != nil {
				t.Fatal(err)
			}
			before := it.snapshot()
			if r := it.cli("install"); r.code == 0 || !strings.Contains(r.errOut, "agent-peace install") {
				t.Errorf("%+v", r)
			}
			if got := it.read(it.settings()); got != original {
				t.Errorf("settings changed: %q", got)
			}
			if name == "record" && it.snapshot() != before {
				t.Error("something was written without a record")
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			it.everything()
			it.ok("uninstall")
			if got := it.read(it.settings()); got != original {
				t.Errorf("not restored: %q", got)
			}
		})
	}
}

// The extension goes first: if a service step fails, no new chat keeps asking a
// tool that is half removed.
func TestUninstallRemovesTheExtensionBeforeTheServiceSteps(t *testing.T) {
	it := newInstallTest(t)
	it.everything()
	it.script("systemctl", `case "$*" in *disable*) exit 1 ;; esac`+"\n")
	r := it.cli("uninstall")
	if r.code == 0 || it.exists(".gentle-shell/agent/extensions/agent-peace.ts") || !it.exists(".local/bin/agent-peace") {
		t.Errorf("%+v\n%s", r, it.snapshot())
	}
}
