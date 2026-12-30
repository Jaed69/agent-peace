package app

// The Docker script, with fake docker, dockerd and systemctl under a temp prefix.

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type dockerTest struct {
	*sandbox
	config, slice, log string
}

func newDockerTest(t *testing.T) *dockerTest {
	s := newSandbox(t)
	d := &dockerTest{sandbox: s, log: filepath.Join(s.tmp, "calls.log")}
	prefix := filepath.Join(s.tmp, "prefix")
	d.config = filepath.Join(prefix, "etc/docker/daemon.json")
	d.slice = filepath.Join(prefix, "etc/systemd/system/agent_peace_docker.slice")
	d.env["AGENT_PEACE_PREFIX"] = prefix
	self, _ := os.Executable()
	d.env["AGENT_PEACE_BIN"] = self
	d.driver("systemd 2")
	for _, name := range []string{"dockerd", "systemctl"} {
		s.script(name, `echo "`+name+` $*" >> "`+d.log+`"`+"\n")
	}
	return d
}

func (d *dockerTest) driver(answer string) { d.script("docker", "echo '"+answer+"'\n") }

func (d *dockerTest) install(stdin string, args ...string) result {
	cmd := exec.Command("bash", append([]string{"../../docker/install-docker.sh"}, args...)...)
	cmd.Env = d.environ()
	cmd.Stdin = strings.NewReader(stdin)
	return d.exec(cmd)
}

func (d *dockerTest) json() map[string]any {
	d.t.Helper()
	got := map[string]any{}
	if err := json.Unmarshal([]byte(d.read(d.config)), &got); err != nil {
		d.t.Fatalf("%q: %v", d.read(d.config), err)
	}
	return got
}

func (d *dockerTest) backups() []string {
	list, _ := filepath.Glob(d.config + ".bak-agent-peace-*")
	return list
}

const daemonJSON = `{
  "log-driver": "journald",
  "dns": ["1.1.1.1"]
}
`

func TestDockerInstallAndRemove(t *testing.T) {
	d := newDockerTest(t)
	d.writeFile(d.config, daemonJSON, 0o640)
	r := d.install("n\n")
	if r.code != 0 {
		t.Fatalf("%+v", r)
	}
	got := d.json()
	if got["cgroup-parent"] != "agent_peace_docker.slice" || got["log-driver"] != "journald" || got["dns"] == nil {
		t.Errorf("%v", got)
	}
	if info, _ := os.Stat(d.config); info.Mode().Perm() != 0o640 {
		t.Errorf("mode %v", info.Mode())
	}
	if b := d.backups(); len(b) != 1 || d.read(b[0]) != daemonJSON {
		t.Errorf("backup: %v", b)
	}
	slice := d.read(d.slice)
	if !strings.Contains(slice, "MemoryHigh=35%") || !strings.Contains(slice, "CPUWeight=60") || strings.Contains(slice, "MemoryMax") {
		t.Errorf("%s", slice)
	}
	calls := d.read(d.log)
	if !strings.Contains(calls, "dockerd --validate --config-file") || !strings.Contains(calls, "systemctl daemon-reload") ||
		strings.Contains(calls, "restart") {
		t.Errorf("answering no must not restart: %q", calls)
	}

	if r := d.install("y\n", "--remove"); r.code != 0 {
		t.Fatalf("%+v", r)
	}
	if _, has := d.json()["cgroup-parent"]; has || d.json()["log-driver"] != "journald" {
		t.Errorf("%v", d.json())
	}
	if _, err := os.Stat(d.slice); err == nil {
		t.Error("slice left behind")
	}
	if !strings.Contains(d.read(d.log), "systemctl restart docker") {
		t.Errorf("%q", d.read(d.log))
	}
}

func TestDockerWithoutConfigFile(t *testing.T) {
	d := newDockerTest(t)
	if r := d.install(""); r.code != 0 { // no terminal: never restarts
		t.Fatalf("%+v", r)
	}
	if d.json()["cgroup-parent"] != "agent_peace_docker.slice" || strings.Contains(d.read(d.log), "restart") {
		t.Errorf("%v %q", d.json(), d.read(d.log))
	}
}

func TestDockerRefuses(t *testing.T) {
	for _, c := range []struct{ name, driver, config, message string }{
		{"cgroupfs driver", "cgroupfs 2", daemonJSON, "systemd"},
		{"cgroup v1", "systemd 1", daemonJSON, "cgroup"},
		{"another parent", "systemd 2", `{"cgroup-parent": "mine.slice"}`, "mine.slice"},
		{"broken JSON", "systemd 2", `{broken`, "daemon.json"},
		{"invalid for dockerd", "systemd 2", daemonJSON, "dockerd"},
	} {
		d := newDockerTest(t)
		d.driver(c.driver)
		d.writeFile(d.config, c.config, 0o644)
		if c.name == "invalid for dockerd" {
			d.script("dockerd", "exit 1\n")
		}
		r := d.install("y\n")
		if r.code == 0 || !strings.Contains(r.errOut, c.message) {
			t.Errorf("%s: %+v", c.name, r)
		}
		if d.read(d.config) != c.config || d.read(d.slice) != "" || len(d.backups()) != 0 ||
			strings.Contains(d.read(d.log), "systemctl") {
			t.Errorf("%s: changed something: %q", c.name, d.read(d.log))
		}
	}
}

func TestDockerJSONFilter(t *testing.T) {
	s := newSandbox(t)
	if r := s.cliIn(`{"a": {"b": 1}}`, "docker-json", "add"); r.code != 0 ||
		r.out != "{\n  \"a\": {\"b\": 1},\n  \"cgroup-parent\": \"agent_peace_docker.slice\"\n}\n" {
		t.Errorf("%+v", r)
	}
	if r := s.cliIn(`{"cgroup-parent": "mine.slice"}`, "docker-json", "remove"); r.code != 0 ||
		!strings.Contains(r.out, "mine.slice") {
		t.Errorf("someone else's parent stays: %+v", r)
	}
}

func TestDockerJSONFailsWhenItCannotWrite(t *testing.T) {
	s := newSandbox(t)
	full, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
	if errors.Is(err, os.ErrNotExist) {
		t.Skip("no /dev/full")
	}
	defer full.Close()
	for _, args := range [][]string{{"docker-json", "add"}, {"docker-json", "remove"}} {
		cmd := s.command(`{"cgroup-parent": "mine.slice"}`, args...)
		if args[1] == "add" {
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
	r := d.install("y\n")
	backups := d.backups()
	if len(backups) != 1 {
		t.Fatalf("%v", backups)
	}
	all := r.out + r.errOut
	if r.code == 0 || !strings.Contains(all, backups[0]) || !strings.Contains(all, "install-docker.sh --remove") {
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
	if r := d.install("n\n", "--remove"); r.code != 0 {
		t.Fatalf("%+v", r)
	}
	if _, has := d.json()["cgroup-parent"]; has {
		t.Errorf("%v", d.json())
	}
}

func TestPendingDockerRestartIsMentioned(t *testing.T) {
	d := newDockerTest(t)
	started := filepath.Join(d.tmp, "started")
	d.writeFile(started, "1000000\n", 0o644) // Docker has been up since long ago
	d.script("systemctl", `echo "systemctl $*" >> "`+d.log+`"
case "$1" in
show) echo "@$(cat "`+started+`")" ;;
restart) echo $(($(date +%s) + 5)) > "`+started+`" ;;
esac
`)
	if r := d.install("n\n"); r.code != 0 || strings.Contains(r.out, "pending") {
		t.Fatalf("first run: %+v", r)
	}
	r := d.install("n\n")
	if r.code != 0 || !strings.Contains(r.out, "pending") {
		t.Errorf("a later run must mention it: %+v", r)
	}
	d.install("y\n")
	if r := d.install(""); strings.Contains(r.out, "pending") || strings.Contains(r.out, "Restart") {
		t.Errorf("already restarted: %+v", r)
	}
}
