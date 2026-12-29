package main

// S14: the Docker script, with fake docker, dockerd and systemctl under a temp prefix.

import (
	"encoding/json"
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
	d.slice = filepath.Join(prefix, "etc/systemd/system/aforo-docker.slice")
	d.env["AFORO_PREFIX"] = prefix
	self, _ := os.Executable()
	d.env["AFORO_BIN"] = self
	d.driver("systemd 2")
	for _, name := range []string{"dockerd", "systemctl"} {
		s.script(name, `echo "`+name+` $*" >> "`+d.log+`"`+"\n")
	}
	return d
}

func (d *dockerTest) driver(answer string) { d.script("docker", "echo '"+answer+"'\n") }

func (d *dockerTest) install(stdin string, args ...string) result {
	cmd := exec.Command("bash", append([]string{"docker/instalar-docker.sh"}, args...)...)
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
	list, _ := filepath.Glob(d.config + ".bak-aforo-*")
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
	if got["cgroup-parent"] != "aforo-docker.slice" || got["log-driver"] != "journald" || got["dns"] == nil {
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

	if r := d.install("s\n", "--quitar"); r.code != 0 {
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
	if d.json()["cgroup-parent"] != "aforo-docker.slice" || strings.Contains(d.read(d.log), "restart") {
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
		r := d.install("s\n")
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
	if r := s.aforoIn(`{"a": {"b": 1}}`, "docker-json", "poner"); r.code != 0 ||
		r.out != "{\n  \"a\": {\"b\": 1},\n  \"cgroup-parent\": \"aforo-docker.slice\"\n}\n" {
		t.Errorf("%+v", r)
	}
	if r := s.aforoIn(`{"cgroup-parent": "mine.slice"}`, "docker-json", "quitar"); r.code != 0 ||
		!strings.Contains(r.out, "mine.slice") {
		t.Errorf("someone else's parent stays: %+v", r)
	}
}
