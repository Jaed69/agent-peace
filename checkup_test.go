package main

// `checkup` through the public interface, on fake machines and a fake docker.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// still runs the commands of this sandbox in this process, so that the second
// between the two looks costs nothing. The sandbox's PATH goes with it, and a
// docker that lists nothing is on it: the real one is never called.
func (s *sandbox) still() {
	s.t.Setenv("PATH", s.env["PATH"])
	s.script("docker", "exit 0\n")
	s.busy(0, func(float64) {})
}

// inChat puts whoever runs the commands below that chat.
func (m *machine) inChat(chat int) {
	pid := os.Getpid() // the parent of a command of its own
	if m.s.counters != nil {
		pid = os.Getppid()
	}
	m.process(proc{pid: pid, ppid: chat, comm: "bash", argv: []string{"bash"}})
}

func (s *sandbox) checkup(args ...string) checkupReport {
	s.t.Helper()
	var report checkupReport
	s.parse(s.cli(append([]string{"checkup", "--json"}, args...)...), &report)
	return report
}

func (report checkupReport) group(kind, name string) checkupGroup {
	for _, g := range report.Groups {
		if g.Kind == kind && g.Name == name {
			return *g
		}
	}
	return checkupGroup{}
}

func (report checkupReport) found(kind string) (names []string) {
	for _, f := range report.Findings {
		if f.Kind == kind {
			names = append(names, f.Name)
		}
	}
	return names
}

func TestCheckupLooksAtThisChatOnlyUnlessAll(t *testing.T) {
	s := newSandbox(t)
	s.still()
	m := s.idle(16*gb, 16)
	m.process(proc{pid: 100, comm: "pi", pssKB: 300 * mb})
	m.process(proc{pid: 101, ppid: 100, comm: "pi", pssKB: 200 * mb})
	m.process(proc{pid: 102, ppid: 101, argv: []string{"/usr/bin/rg", "x"}, pssKB: 50 * mb})
	m.process(proc{pid: 300, comm: "claude", pssKB: 400 * mb})
	m.process(proc{pid: 400, argv: []string{"/usr/lib/firefox/firefox"}, rssKB: 900 * mb})
	m.process(proc{pid: 500, argv: []string{"/usr/bin/syncthing"}, pssKB: 70 * mb})
	m.write("proc/500/cgroup", "0::/user.slice/user@1000.service/app.slice/syncthing@somebody.service\n")
	m.inChat(100)

	one := s.checkup()
	if one.Scope != "chat" || one.group("chat", "pi").RAMMB != 300 || one.group("chat", "pi").Copies != 1 {
		t.Errorf("%+v %+v", one, one.group("chat", "pi"))
	}
	if g := one.group("subagent", "pi"); g.RAMMB != 250 || g.Copies != 1 || g.Chats != 1 {
		t.Errorf("subagent with its command: %+v", g)
	}
	if one.RAMMB != 550 || len(one.Groups) != 2 || one.Docker != nil {
		t.Errorf("more than this chat: %+v", one)
	}
	all := s.checkup("--all")
	if all.group("chat", "claude").RAMMB != 400 || all.group("browser", "firefox").RAMMB != 900 ||
		all.group("service", "syncthing").RAMMB != 70 || all.Scope != "all" || all.Groups[0].Name != "firefox" {
		t.Errorf("%+v", all)
	}
	text := s.cli("checkup", "--all")
	if text.code != 0 || !strings.Contains(text.out, "browser firefox") || !strings.Contains(text.out, "Nothing stands out") {
		t.Errorf("%+v", text)
	}
}

func TestCheckupOutsideAChatAndWrongUsage(t *testing.T) {
	s := newSandbox(t)
	s.idle(16*gb, 16).process(proc{pid: 100, comm: "pi"})
	r := s.cli("checkup")
	if r.code != 1 || r.out != "" || r.errOut != "agent-peace: not inside a chat. To look at the whole machine: agent-peace checkup --all\n" {
		t.Errorf("%+v", r)
	}
	for _, args := range [][]string{{"checkup", "--quiet"}, {"checkup", "--all", "pi"}} {
		r := s.cli(args...)
		want := fmt.Sprintf("agent-peace: wrong usage: %q. See: agent-peace help\n", strings.Join(args, " "))
		if r.code != 2 || r.out != "" || r.errOut != want {
			t.Errorf("%v: %+v", args, r)
		}
	}
}

// npxServer is a launcher, its shell and the program: one copy of a server.
func (m *machine) npxServer(pid, chat, mbEach int) {
	m.process(proc{pid: pid, ppid: chat, comm: "npm exec @upsta", argv: []string{"npm exec @upstash/context7-mcp@latest"}, pssKB: mbEach * mb})
	m.process(proc{pid: pid + 1, ppid: pid, argv: []string{"sh", "-c", "context7-mcp"}, pssKB: 1 * mb})
	m.process(proc{pid: pid + 2, ppid: pid + 1, comm: "MainThread", pssKB: mbEach * mb,
		argv: []string{"node", "/h/.npm/_npx/1/node_modules/.bin/context7-mcp"}})
}

func TestCheckupCountsWrappedCopiesOnceAndDuplicatedServers(t *testing.T) {
	s := newSandbox(t)
	s.still()
	m := s.idle(16*gb, 16)
	m.process(proc{pid: 100, comm: "pi"})
	m.process(proc{pid: 200, comm: "pi"})
	m.npxServer(110, 100, 100)
	one := s.checkup("--all")
	if g := one.group("mcp", "context7-mcp"); g.Copies != 1 || g.RAMMB != 201 || len(one.found("mcp duplicated")) != 0 {
		t.Errorf("one copy: %+v %+v", g, one.Findings)
	}
	m.npxServer(210, 200, 50)
	two := s.checkup("--all")
	if g := two.group("mcp", "context7-mcp"); g.Copies != 2 || g.Chats != 2 {
		t.Errorf("%+v", g)
	}
	if len(two.Findings) != 1 || two.Findings[0].SavesMB != 101 || two.Findings[0].Name != "context7-mcp" {
		t.Errorf("saving all but the largest copy: %+v", two.Findings)
	}
}

// ticking moves a process's CPU from what it had already used.
func (m *machine) ticking(p proc, cores float64) {
	had := p.cpuTicks
	m.s.busy(cores, func(seconds float64) {
		p.cpuTicks = had + int(seconds*ticksPerSecond+0.5)
		m.process(p)
	})
}

func TestCheckupPointsOutAnOldHotProcessOnly(t *testing.T) {
	s := newSandbox(t)
	s.still()
	m := s.idle(16*gb, 16)
	// Uptime 1000 s.
	m.ticking(proc{pid: 10, argv: []string{"/usr/bin/spinner"}, cpuTicks: 50000}, 0.8)
	m.ticking(proc{pid: 11, argv: []string{"/usr/bin/young"}, start: 900, cpuTicks: 9000}, 0.9)
	m.ticking(proc{pid: 12, argv: []string{"/usr/bin/calmnow"}, cpuTicks: 90000}, 0.1)
	m.ticking(proc{pid: 13, argv: []string{"/usr/bin/burst"}, cpuTicks: 100}, 0.9)
	r := s.checkup("--all")
	if !slices.Equal(r.found("high cpu"), []string{"spinner"}) || r.group("program", "spinner").CPU != 80 || r.CPU != 270 {
		t.Errorf("%+v", r)
	}
}

func TestCheckupPointsOutWhatWakesTooOften(t *testing.T) {
	s := newSandbox(t)
	s.still()
	m := s.idle(16*gb, 16)
	waking := func(pid int, perSecond float64, service string, argv ...string) {
		m.process(proc{pid: pid, argv: argv})
		if service != "" {
			m.write(fmt.Sprintf("proc/%d/cgroup", pid), "0::/system.slice/"+service+"\n")
		}
		// The second thread: the main one alone would not say it.
		s.busy(perSecond, func(count float64) {
			m.write(fmt.Sprintf("proc/%d/task/%d/status", pid, pid), "voluntary_ctxt_switches:\t1\n")
			m.write(fmt.Sprintf("proc/%d/task/%d/status", pid, pid+1), fmt.Sprintf("voluntary_ctxt_switches:\t%.0f\n", count))
		})
	}
	waking(10, 100, "noisy.service", "/usr/bin/noisyd")
	waking(20, 50, "", "python3", "/opt/x/poller.py")
	waking(30, 10, "quiet.service", "/usr/bin/quietd")
	waking(40, 100, "", "/usr/bin/desktopthing")
	waking(50, 100, "agents.service", "pi")
	r := s.checkup("--all")
	if !slices.Equal(r.found("wakes often"), []string{"service noisy", "script poller"}) {
		t.Errorf("%+v", r.Findings)
	}
}

func TestCheckupPointsOutResidentScripts(t *testing.T) {
	s := newSandbox(t)
	s.still()
	m := s.idle(16*gb, 16)
	script := func(pid, start, size int, argv ...string) {
		m.process(proc{pid: pid, argv: argv, start: start, pssKB: size * mb})
	}
	script(10, 1, 80, "python3", "-u", "/opt/tools/watch.py")
	script(11, 900, 80, "python3", "/opt/tools/young.py")
	script(12, 1, 20, "bash", "/opt/tools/small.sh")
	script(13, 1, 80, "node", "/opt/tools/docs-mcp/dist/index.js")
	script(14, 1, 80, "python3", "-c", "import time")
	r := s.checkup("--all")
	if !slices.Equal(r.found("resident script"), []string{"watch"}) || r.Findings[0].SavesMB != 74 {
		t.Errorf("%+v", r.Findings)
	}
	if r.group("mcp", "docs-mcp").RAMMB != 80 {
		t.Errorf("named by its folder: %+v", r.Groups)
	}
}

const (
	webID  = "aaaaaaaaaaaa0000000000000000000000000000000000000000000000000000"
	idleID = "bbbbbbbbbbbb0000000000000000000000000000000000000000000000000000"
)

// containers puts two containers on the machine and a docker that describes them.
// It writes every call down, and leaks marker if asked for more than it should be.
func fakeContainers(s *sandbox, marker string) *machine {
	m := s.idle(16*gb, 16)
	m.process(proc{pid: 20, argv: []string{"/usr/bin/dockerd"}, rssKB: 120 * mb})
	m.container(30, 31, 1, webID, 200, "node", "server.js", marker)
	m.container(40, 41, 1, idleID, 100, "nginx")
	m.write("sys/fs/cgroup/"+fmt.Sprintf(scope, webID)+"/cpu.stat", "usage_usec 17280000000\n")
	started := time.Now().Add(-48 * time.Hour).UTC().Format(time.RFC3339Nano)
	s.script("docker", `echo "$*" >> "`+s.tmp+`/docker.log"
case "$*" in *Env*|*"json .Config"*|*"eq \$i 1"*) echo "`+marker+`";; esac
case "$1" in
ps) printf '%s\n' `+webID+` `+idleID+` ;;
inspect) printf '%s\n' '`+webID+`|/web|134217728|`+started+`|CMD|5000000000' '`+idleID+`|/idle|0|`+started+`|NONE|0' ;;
system) printf '%s\n' '{"Type":"Images","TotalCount":"5","Size":"4GB","Reclaimable":"1.5GB (37%)"}' \
 '{"Type":"Build Cache","TotalCount":"9","Size":"2GB","Reclaimable":"0B"}' \
 '{"Type":"Local Volumes","TotalCount":"3","Size":"9GB","Reclaimable":"8GB (88%)"}' ;;
esac
`)
	return m
}

func TestCheckupContainers(t *testing.T) {
	s := newSandbox(t)
	s.still()
	fakeContainers(s, "SECRETMARK")
	s.script("docker", s.read(filepath.Join(s.bin, "docker"))) // over the empty one of still
	r := s.checkup("--all")
	if r.group("container", "web").RAMMB != 200 || r.group("container", "idle").RAMMB != 100 || r.group("engine", "docker").RAMMB != 120 {
		t.Errorf("%+v", r.Groups)
	}
	for kind, names := range map[string][]string{"health check often": {"web"}, "unused container": {"idle"},
		"no memory limit": {""}, "docker disk": {"images"}, "engine cost": nil} {
		if !slices.Equal(r.found(kind), names) {
			t.Errorf("%s: %v, want %v", kind, r.found(kind), names)
		}
	}
	text := s.cli("checkup", "--all").out
	for _, want := range []string{"web 200 MB", "about 14400 runs a day", "no memory limit: idle", "docker image prune",
		"3 volumes 9GB (your data: only listed)"} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in:\n%s", want, text)
		}
	}
	calls := s.read(filepath.Join(s.tmp, "docker.log"))
	if strings.Contains(text, "volume prune") || strings.Contains(text, "system prune") || strings.Contains(calls, "Env") {
		t.Errorf("%s\n%s", text, calls)
	}
	for _, call := range strings.Split(strings.TrimSpace(calls), "\n") {
		if verb, _, _ := strings.Cut(call, " "); !oneOf(verb, "ps inspect system") {
			t.Errorf("not read-only: %s", call)
		}
	}
}

func TestCheckupNamesTheEngineCostWhenNothingRuns(t *testing.T) {
	s := newSandbox(t)
	s.still()
	s.idle(16*gb, 16).process(proc{pid: 20, argv: []string{"/usr/bin/dockerd"}, rssKB: 120 * mb})
	r := s.checkup("--all")
	if !slices.Equal(r.found("engine cost"), []string{"docker"}) || r.Docker.EngineMB != 120 {
		t.Errorf("%+v", r)
	}
}

func TestCheckupWithoutDockerOrWithOneThatHangs(t *testing.T) {
	s := newSandbox(t)
	s.still()
	s.idle(16*gb, 16).process(proc{pid: 10, argv: []string{"/usr/bin/thing"}, pssKB: 10 * mb})
	path := s.env["PATH"]
	t.Setenv("PATH", t.TempDir())
	if r := s.cli("checkup", "--all"); r.code != 0 || !strings.Contains(r.out, "No docker command") || !strings.Contains(r.out, "thing") {
		t.Errorf("%+v", r)
	}
	t.Setenv("PATH", path)
	s.script("docker", "sleep 5\n")
	defer func(limit time.Duration) { dockerLimit = limit }(dockerLimit)
	dockerLimit = 200 * time.Millisecond
	began := time.Now()
	r := s.cli("checkup", "--all")
	if r.code != 0 || !strings.Contains(r.out, "docker did not answer") || !strings.Contains(r.out, "thing") || time.Since(began) > 3*time.Second {
		t.Errorf("%v %+v", time.Since(began), r)
	}
}

func TestCheckupNeverShowsWhatIsPrivate(t *testing.T) {
	const mark = "SECRETMARK"
	s := newSandbox(t)
	s.still()
	m := fakeContainers(s, mark)
	s.script("docker", s.read(filepath.Join(s.bin, "docker")))
	for pid, argv := range [][]string{
		{"/usr/bin/curl", "https://x.test/" + mark, "-H", "Authorization: " + mark},
		{"node", "--token", mark, "/opt/app/server.js", "--key=" + mark},
		{"node", "--token", "a/" + mark, "/opt/app/other.js"},
		{"npx", "--registry", "https://" + mark, "some-mcp", mark},
		{"npx", "git+https://" + mark + "@host/x"},
		{"python3", "-c", "print('" + mark + "')"},
		{"bash", "-lc", "echo " + mark},
		{"https://host/hook/" + mark},
		{"postgres: " + mark + " idle"},
		{"env", "TOKEN=" + mark, "x"},
	} {
		m.process(proc{pid: 200 + pid, comm: "c", argv: argv, pssKB: 500 * mb, cpuTicks: 90000})
		m.write(fmt.Sprintf("proc/%d/environ", 200+pid), "TOKEN="+mark+"\x00")
	}
	for _, args := range [][]string{{"checkup", "--all"}, {"checkup", "--all", "--json"}} {
		r := s.cli(args...)
		if r.code != 0 || strings.Contains(r.out+r.errOut, mark) {
			t.Errorf("%v: %s%s", args, r.out, r.errOut)
		}
	}
	var report checkupReport
	if err := json.Unmarshal([]byte(s.cli("checkup", "--all", "--json").out), &report); err != nil || len(report.Findings) == 0 {
		t.Errorf("%v %+v", err, report)
	}
}
