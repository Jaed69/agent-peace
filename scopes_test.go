package main

// S32, S33: off by default, on only where the user said.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// --- helpers ---

type switched struct {
	Todos    bool
	Chats    []string
	Projects []string
}

func (s *sandbox) switchesFile() string { return filepath.Join(s.home, ".local/state/aforo/on.json") }

func (s *sandbox) switched() (on switched) {
	s.t.Helper()
	if text := s.read(s.switchesFile()); text != "" {
		s.parse(result{out: text}, &on)
	}
	return on
}

// inChat makes the commands of this test run inside a chat: node, its pi, a
// shell, aforo.
func (s *sandbox) inChat(pid, start int) *machine {
	m := &machine{s: s, totalKB: 16 * gb}
	m.process(proc{pid: pid - 1, comm: "node-MainThread"})
	m.process(proc{pid: pid, comm: "pi", ppid: pid - 1, start: start})
	m.process(proc{pid: os.Getpid(), comm: "bash", ppid: pid})
	return m
}

// outside makes them run in a terminal.
func (s *sandbox) outside() {
	m := &machine{s: s, totalKB: 16 * gb}
	m.process(proc{pid: 7, comm: "konsole"})
	m.process(proc{pid: os.Getpid(), comm: "bash", ppid: 7})
}

func (s *sandbox) runFrom(dir string, args ...string) result {
	cmd := s.command("", args...)
	cmd.Dir = dir
	return s.exec(cmd)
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

// --- off by default ---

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
	if help := it.aforo("ayuda"); !strings.Contains(help.out, "activar") || !strings.Contains(help.out, "apagar") || !strings.Contains(help.out, "--proyecto") {
		t.Errorf("%s", help.out)
	}
}

func TestActivarNeedsAnInstall(t *testing.T) {
	s := newSandbox(t)
	s.inChat(100, 500)
	if r := s.aforo("activar"); r.code != 1 || !strings.Contains(r.errOut, "aforo instalar") || s.read(s.switchesFile()) != "" {
		t.Errorf("%+v", r)
	}
}

// --- the three scopes ---

func TestActivarIsForTheCurrentChat(t *testing.T) {
	it := installed(t)
	it.inChat(100, 500)
	r := it.ok("activar")
	on := it.switched()
	if on.Todos || len(on.Projects) != 0 || len(on.Chats) != 1 || !strings.HasPrefix(on.Chats[0], "100:50000:") {
		t.Fatalf("%+v %s", on, r.out)
	}
	if it.read(it.settings()) != subagentsJSON || it.read(it.log) != "" || it.exists(".config/systemd") {
		t.Error("a chat must not touch what every chat shares")
	}
	if r := it.aforo("estado"); !strings.Contains(r.out, "Encendido en: este chat") {
		t.Errorf("%s", r.out)
	}
	it.ok("apagar")
	if it.read(it.switchesFile()) != "" {
		t.Errorf("%s", it.read(it.switchesFile()))
	}
}

// A chat is the topmost pi above the command: subagents and what they launch are in it.
func TestTheChatIsTheTopmostPi(t *testing.T) {
	it := installed(t)
	m := it.inChat(100, 500)
	m.process(proc{pid: 200, comm: "pi", ppid: 100, start: 600})
	m.process(proc{pid: 201, comm: "bash", ppid: 200})
	m.process(proc{pid: 202, comm: "pi", ppid: 201, start: 700}) // pi run by a subagent's shell
	m.process(proc{pid: os.Getpid(), comm: "bash", ppid: 202})
	it.ok("activar")
	if on := it.switched(); len(on.Chats) != 1 || !strings.HasPrefix(on.Chats[0], "100:") {
		t.Errorf("%+v", on)
	}
}

func TestOutsideAChatTheChatScopeIsAnError(t *testing.T) {
	it := installed(t)
	it.outside()
	for _, command := range []string{"activar", "apagar"} {
		r := it.aforo(command)
		if r.code != 1 || it.read(it.switchesFile()) != "" {
			t.Errorf("%s: %+v", command, r)
		}
		for _, way := range []string{"/aforo", "--proyecto", "--todos"} {
			if !strings.Contains(r.errOut, way) {
				t.Errorf("%s does not mention %s: %s", command, way, r.errOut)
			}
		}
	}
}

func TestAnUnknownOptionNeverWidens(t *testing.T) {
	it := installed(t)
	it.inChat(100, 500)
	for _, args := range [][]string{
		{"activar", "--todo"}, {"activar", "todos"}, {"activar", "--proyecto", "--todos"}, {"activar", "--all"},
		{"apagar", "--proyectos"}, {"activar", "--chat"}, {"activar", "--chat", "x"},
	} {
		if r := it.aforo(args...); r.code != 2 || it.read(it.switchesFile()) != "" || it.read(it.log) != "" {
			t.Errorf("%v: %+v", args, r)
		}
	}
}

func TestProjectScopeIsTheRealFolder(t *testing.T) {
	it := installed(t)
	dir := it.project("proj")
	link := filepath.Join(it.tmp, "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	it.outside()
	if r := it.runFrom(link, "activar", "--proyecto"); r.code != 0 || !strings.Contains(r.out, dir) {
		t.Fatalf("%+v", r)
	}
	on := it.switched()
	if on.Todos || len(on.Chats) != 0 || len(on.Projects) != 1 || on.Projects[0] != dir {
		t.Fatalf("%+v", on)
	}
	if it.read(it.settings()) != subagentsJSON || it.read(it.log) != "" {
		t.Error("a project must not touch what every chat shares")
	}
	// From below, the project is not turned off: that would reach further than asked.
	below := it.project("proj/sub")
	if r := it.runFrom(below, "apagar", "--proyecto"); r.code != 1 || !strings.Contains(r.errOut, dir) || len(it.switched().Projects) != 1 {
		t.Errorf("%+v", r)
	}
	if r := it.runFrom(dir, "apagar", "--proyecto"); r.code != 0 || it.read(it.switchesFile()) != "" {
		t.Errorf("%+v", r)
	}
}

func TestApagarSaysWhatStillHolds(t *testing.T) {
	it := installed(t)
	it.inChat(100, 500)
	it.ok("activar", "--todos")
	it.ok("activar")
	r := it.ok("apagar")
	if on := it.switched(); !on.Todos || len(on.Chats) != 0 {
		t.Errorf("%+v", on)
	}
	if !strings.Contains(r.out, "sigue encendido") || !strings.Contains(r.out, "--todos") {
		t.Errorf("%s", r.out)
	}
}

func TestAChatThatEndedIsForgotten(t *testing.T) {
	it := installed(t)
	m := it.inChat(100, 500)
	it.ok("activar")
	// The same id, later, is another process.
	m.process(proc{pid: 100, comm: "pi", ppid: 99, start: 900})
	if r := it.aforo("estado"); !strings.Contains(r.out, "Apagado") {
		t.Errorf("%s", r.out)
	}
	it.runFrom(it.project("p"), "activar", "--proyecto")
	if on := it.switched(); len(on.Chats) != 0 {
		t.Errorf("not pruned: %+v", on)
	}
}

func TestEstadoListsWhereItIsOn(t *testing.T) {
	it := installed(t)
	it.inChat(300, 500)
	it.ok("activar")
	it.inChat(100, 500)
	dir := it.project("proj")
	it.runFrom(dir, "activar", "--proyecto")
	r := it.aforo("estado")
	for _, part := range []string{"1 chat", "proyecto " + dir} {
		if !strings.Contains(r.out, part) || strings.Contains(r.out, "este chat") {
			t.Errorf("lacks %q: %s", part, r.out)
		}
	}
	var st struct {
		On struct {
			Todos    bool
			ThisChat bool `json:"this_chat"`
			Chats    int
			Projects []string
		} `json:"on"`
	}
	it.parse(it.aforo("estado", "--json", "--chat", "300"), &st)
	if st.On.Todos || !st.On.ThisChat || st.On.Chats != 1 || len(st.On.Projects) != 1 {
		t.Errorf("%+v", st.On)
	}
}

// --- everything ---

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
	it.inChat(100, 500)
	it.ok("activar")
	it.runFrom(it.project("p"), "activar", "--proyecto")
	it.ok("activar", "--todos")
	it.ok("desinstalar")
	if it.read(it.switchesFile()) != "" || it.read(it.settings()) != subagentsJSON || it.exists(".config/systemd/user/aforo.service") ||
		it.exists(".local/bin/aforo") || it.exists(".local/state/aforo") {
		t.Errorf("%s", it.snapshot())
	}
}

// S32: what was learned elsewhere is shown only when asked for.
func TestAprendidoIsForThisProject(t *testing.T) {
	s := newSandbox(t)
	mine, other := s.project("mine"), s.project("other")
	s.seed(past(mine, "cargo build", 1000, 1), past(other, "npm test", 1000, 1))
	if r := s.runFrom(mine, "aprendido"); !strings.Contains(r.out, "cargo build") || strings.Contains(r.out, "npm test") {
		t.Errorf("%s", r.out)
	}
	if r := s.runFrom(mine, "aprendido", "--todos"); !strings.Contains(r.out, "npm test") {
		t.Errorf("%s", r.out)
	}
}

// Without a service nobody else empties the watch list.
func TestOldWatchedCommandsAreDropped(t *testing.T) {
	s := newSandbox(t)
	m := s.idle(32*gb, 16)
	s.heavy("npm test") // never released
	m.uptime(1000 + 3600)
	s.heavy("cargo build")
	if l := s.read(filepath.Join(s.run, "aforo/approvals.json")); strings.Count(l, `"approval":"`) != 1 || strings.Contains(l, "npm test") {
		t.Errorf("%s", l)
	}
}
