// The report, and the count it reads: numbers about the calls of agents, kept on
// this computer.
package app

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
)

// --- helpers ---

func (s *sandbox) stateFile(name string) string {
	return filepath.Join(s.home, ".local/state/agent-peace", name)
}

// counting makes the state folder, which exists wherever agent-peace is on.
func (s *sandbox) counting() {
	if err := os.MkdirAll(filepath.Dir(s.stateFile("counts.json")), 0o700); err != nil {
		s.t.Fatal(err)
	}
}

func (s *sandbox) reportPath() string { return filepath.Join(s.home, "agent-peace-report.txt") }

func (s *sandbox) report() string {
	s.t.Helper()
	if r := s.cli("report"); r.code != 0 {
		s.t.Fatalf("report: %+v", r)
	}
	return s.read(s.reportPath())
}

// call is a question as the extension asks it for a call of an agent.
func (s *sandbox) call(kind, command string, args ...string) reply {
	s.t.Helper()
	var a reply
	s.parse(s.cliIn(command, append([]string{kind, "--json"}, args...)...), &a)
	return a
}

func has(t *testing.T, text string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if !strings.Contains(text, part) {
			t.Errorf("lacks %q:\n%s", part, text)
		}
	}
}

func counted(kind string, atOnce, waited, refused int) string {
	return fmt.Sprintf("%-16sat once %d · after waiting %d · refused %d", kind, atOnce, waited, refused)
}

// --- what is counted ---

func TestACallLetThroughAtOnceIsCounted(t *testing.T) {
	s := newSandbox(t)
	s.counting()
	s.idle(32*gb, 16)
	s.call("heavy", "cargo build", "--waited", "0")
	s.call("subagent", "", "--waited", "0")
	s.forget()
	s.call("heavy", "cargo build")            // a person asking, not a call of an agent
	s.call("heavy", "ls -l", "--waited", "0") // not a heavy command
	has(t, s.report(), counted("heavy commands", 1, 0, 0), counted("subagents", 1, 0, 0), "counting since 20")
}

func TestReadOnlyCommandsAreNotCounted(t *testing.T) {
	s := newSandbox(t)
	s.counting()
	s.idle(32*gb, 16)
	for _, args := range [][]string{{"status"}, {"learned"}, {"release", "1-2"}, {"help"}, {"report"}} {
		if r := s.cli(args...); r.code != 0 {
			t.Fatalf("%v: %+v", args, r)
		}
	}
	has(t, s.report(), "Nothing has been counted yet")
	if _, err := os.Stat(s.stateFile("counts.json")); err == nil {
		t.Error("counted: " + s.read(s.stateFile("counts.json")))
	}
}

func TestAWaitIsCountedWithItsLength(t *testing.T) {
	s := newSandbox(t)
	s.counting()
	s.idle(32*gb, 16)
	s.call("heavy", "cargo build", "--waited", "4000")
	s.forget()
	s.call("heavy", "cargo build", "--waited", "12000")
	has(t, s.report(), counted("heavy commands", 0, 2, 0),
		"up to 5 s: 1 · up to 10 s: 0 · up to 30 s: 1 · longer: 0 · longest 12.0 s")
}

func TestARefusalIsCountedOnceWithItsCode(t *testing.T) {
	s := newSandbox(t)
	s.counting()
	s.machine(16*gb, 16, 16*gb*5/100) // almost no memory: no subagent
	// It will ask again: nothing is settled yet.
	if a := s.call("subagent", "", "--turn", "t1", "--waited", "0"); a.Allowed {
		t.Fatalf("%+v", a)
	}
	// The extension gives up and says why.
	s.cli("release", "t1", "--refused", "subagent:low-memory", "--waited", "20100")
	has(t, s.report(), counted("subagents", 0, 0, 1), "almost no free memory 1", "up to 30 s: 1")
	// One that will not wait is settled at once.
	s.call("subagent", "", "--waited", "0")
	has(t, s.report(), counted("subagents", 0, 0, 2), "almost no free memory 2")
	// Only the codes of agent-peace are kept, whatever it is told.
	s.cli("release", "t2", "--refused", "heavy:zqx-name", "--waited", "0")
	report := s.report()
	has(t, report, counted("heavy commands", 0, 0, 1), "another reason 1")
	if strings.Contains(report+s.read(s.stateFile("counts.json")), "zqx") {
		t.Error("free text kept")
	}
}

func TestOnlyWellFormedNumbersAreAccepted(t *testing.T) {
	s := newSandbox(t)
	s.counting()
	s.idle(32*gb, 16)
	for _, args := range [][]string{
		{"release", "t", "--refused", "disk:memory"}, {"release", "t", "--refused", "heavy"},
		{"release", "t", "--refused"}, {"release"}, {"release", "--refused", "heavy:memory"},
		{"release", "t", "--all"}, {"heavy", "--waited", "-1"}, {"heavy", "--waited", "soon"},
		{"subagent", "--took", "1.5"}, {"status", "--waited", "0"}, {"report", "--all"}, {"report", "x"},
	} {
		if r := s.cliIn("cargo build", args...); r.code != 2 || r.out != "" || !strings.Contains(r.errOut, "wrong usage") {
			t.Errorf("%v: %+v", args, r)
		}
	}
	if _, err := os.Stat(s.stateFile("counts.json")); err == nil {
		t.Error("counted")
	}
	if _, err := os.Stat(s.reportPath()); err == nil {
		t.Error("a report was written")
	}
	if help := s.cli("help"); !strings.Contains(help.out, "agent-peace report") {
		t.Errorf("%s", help.out)
	}
}

func TestRefusalsCarryAFixedCode(t *testing.T) {
	for want, refused := range map[string]func(s *sandbox) reply{
		"low-memory": func(s *sandbox) reply {
			s.machine(16*gb, 16, 16*gb*5/100)
			return s.agent()
		},
		"memory-pressure": func(s *sandbox) reply {
			m := s.idle(32*gb, 16)
			m.subagents(1, 100*mb)
			m.pressure("memory", 50)
			return s.agent()
		},
		"max-agents": func(s *sandbox) reply {
			s.idle(64*gb, 16).subagents(8, 100*mb)
			return s.agent()
		},
		"memory": func(s *sandbox) reply {
			s.machine(32*gb, 16, 9*gb).job(10, 100)
			return s.heavy("npm test")
		},
		"not-started": func(s *sandbox) reply {
			s.idle(32*gb, 16)
			s.heavy("cargo build")
			return s.heavy("cargo build")
		},
		"settling": func(s *sandbox) reply {
			s.idle(32*gb, 16).process(proc{pid: 10, argv: []string{"cargo", "build"}, start: 998})
			return s.heavy("cargo build")
		},
		"max-jobs": func(s *sandbox) reply {
			s.idle(32*gb, 4).job(10, 100)
			return s.heavy("cargo build")
		},
		"slots": func(s *sandbox) reply {
			s.config(`{"heavy_slots": 1}`)
			s.idle(32*gb, 16).job(10, 100)
			return s.heavy("cargo build")
		},
		"queue": func(s *sandbox) reply {
			s.config(`{"heavy_slots": 1}`)
			s.idle(32*gb, 16).job(10, 100)
			s.turn("first")
			return s.turn("second")
		},
	} {
		s := newSandbox(t)
		var code struct{ Code string }
		a := refused(s)
		if a.Allowed {
			t.Errorf("%s: allowed: %+v", want, a)
			continue
		}
		// The same question again, to read the code.
		if want == "queue" {
			s.parse(s.cliIn("cargo build", "heavy", "--json", "--turn", "second"), &code)
		} else if strings.HasPrefix(want, "max-a") || want == "low-memory" || want == "memory-pressure" {
			s.parse(s.cli("subagent", "--json"), &code)
		} else {
			s.parse(s.cliIn("npm test", "heavy", "--json"), &code)
		}
		if code.Code != want {
			t.Errorf("code %q, want %q (%s)", code.Code, want, a.Reason)
		}
	}
}

func TestAnswerTimesAreCounted(t *testing.T) {
	s := newSandbox(t)
	s.counting()
	s.idle(32*gb, 16)
	s.call("heavy", "cargo build", "--waited", "0", "--took", "30")
	s.forget()
	s.call("heavy", "cargo build", "--waited", "0", "--took", "700")
	has(t, s.report(), "2 timed: up to 50 ms: 1 · up to 200 ms: 0 · up to 1 s: 1 · up to 3 s: 0 · longer: 0 · slowest 0.70 s")
}

func TestAProblemOfTheProgramIsCountedAsAFailure(t *testing.T) {
	s := newSandbox(t)
	s.counting()
	s.idle(32*gb, 16)
	s.writeFile(filepath.Join(s.run, "agent-peace"), "not a folder", 0o600) // no approvals can be kept
	if a := s.call("heavy", "cargo build", "--waited", "0"); !a.Allowed {
		t.Fatalf("%+v", a)
	}
	has(t, s.report(), counted("heavy commands", 0, 0, 0), "errors: 1")
}

// --- the count never costs a call ---

func TestACountThatCannotBeKeptNeverFailsACall(t *testing.T) {
	for name, spoil := range map[string]func(s *sandbox){
		"a folder that cannot be written": func(s *sandbox) {
			dir := filepath.Dir(s.stateFile("counts.json"))
			if err := os.Chmod(dir, 0o500); err != nil {
				s.t.Fatal(err)
			}
			s.t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
		},
		"a folder in its place": func(s *sandbox) {
			if err := os.Mkdir(s.stateFile("counts.json"), 0o700); err != nil {
				s.t.Fatal(err)
			}
		},
		"a pipe in its place": func(s *sandbox) { // reading it would hang
			if err := syscall.Mkfifo(s.stateFile("counts.json"), 0o600); err != nil {
				s.t.Fatal(err)
			}
		},
		"no state folder": func(s *sandbox) {
			if err := os.Remove(filepath.Dir(s.stateFile("counts.json"))); err != nil {
				s.t.Fatal(err)
			}
		},
	} {
		s := newSandbox(t)
		s.counting()
		s.idle(32*gb, 16)
		spoil(s)
		r := s.cliIn("cargo build", "heavy", "--json", "--waited", "0")
		if r.code != 0 || r.errOut != "" || !strings.Contains(r.out, `"allowed":true`) {
			t.Errorf("%s: %+v", name, r)
		}
		if r := s.cli("release", "t", "--refused", "heavy:memory"); r.code != 0 || r.errOut != "" {
			t.Errorf("%s, refusal: %+v", name, r)
		}
		if r := s.cli("report"); r.code != 0 {
			t.Errorf("%s: report: %+v", name, r)
		}
	}
}

func TestADamagedOrOtherVersionCountDoesNotBreakAnything(t *testing.T) {
	for name, old := range map[string]string{
		"damaged": "{broken", "older": `{"at_once": 7}`, "other types": `{"version":1,"heavy":"many"}`,
		"too big": `{"version":1,"since":"` + strings.Repeat("9", 1<<17) + `"}`,
	} {
		s := newSandbox(t)
		s.writeFile(s.stateFile("counts.json"), old, 0o600)
		s.idle(32*gb, 16)
		s.call("heavy", "cargo build", "--waited", "0")
		has(t, s.report(), counted("heavy commands", 1, 0, 0))
		if len(s.read(s.stateFile("counts.json"))) > 2048 {
			t.Errorf("%s: kept", name)
		}
	}
	// One from a newer version is left as it is.
	s := newSandbox(t)
	const newer = `{"version":2,"since":"2030-01-01","something":{"new":1}}`
	s.writeFile(s.stateFile("counts.json"), newer, 0o600)
	s.idle(32*gb, 16)
	if a := s.call("heavy", "cargo build", "--waited", "0"); !a.Allowed {
		t.Fatalf("%+v", a)
	}
	has(t, s.report(), "newer version")
	if strings.Contains(s.report(), "Nothing has been counted") {
		t.Error(s.report())
	}
	if got := s.read(s.stateFile("counts.json")); got != newer {
		t.Errorf("rewritten: %s", got)
	}
}

func TestCallsAtOnceKeepTheCountWhole(t *testing.T) {
	s := newSandbox(t)
	s.counting()
	s.idle(32*gb, 16)
	var wait sync.WaitGroup
	for i := range 20 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			cmd := s.command("", "release", fmt.Sprint(i), "--refused", "heavy:memory")
			if out, err := cmd.CombinedOutput(); err != nil || string(out) != "{}\n" {
				t.Errorf("%v %s", err, out)
			}
		}()
	}
	wait.Wait()
	has(t, s.report(), counted("heavy commands", 0, 0, 20))
}

// Whoever holds the count for long costs a count, not a call.
func TestAHeldCountDoesNotHoldACall(t *testing.T) {
	s := newSandbox(t)
	s.counting()
	s.idle(32*gb, 16)
	held, err := os.Open(filepath.Dir(s.stateFile("counts.json")))
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if err := syscall.Flock(int(held.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	if a := s.call("heavy", "cargo build", "--waited", "0"); !a.Allowed { // would hang if it waited
		t.Fatalf("%+v", a)
	}
	if _, err := os.Stat(s.stateFile("counts.json")); err == nil {
		t.Error("written while held")
	}
}

// The disk may be saturated when the count is written: the program then hangs
// after it has answered. The answer counts, and nobody waits for the rest.
func TestACallDoesNotWaitForTheCount(t *testing.T) {
	const refused = `{"allowed":false,"running":3,"limit":3,"reason":"not enough memory","code":"memory"}`
	for name, c := range map[string]struct{ wait, answer string }{
		"refused at once": {"0", refused}, "refused after waiting": {"50", refused}, "let through": {"0", yes},
	} {
		e := newExtensionTest(t, yes)
		e.env["AGENT_PEACE_WAIT_MS"], e.env["AGENT_PEACE_TIMEOUT_MS"] = c.wait, "1500"
		e.env["AGENT_PEACE_BIN"] = e.script("stalled", `cat >/dev/null
printf '%s\n' "$*" >> "`+e.log+`"
if [ "$1" = release ]; then echo '{}'; else echo '`+c.answer+`'; fi
exec sleep 5
`)
		got := e.play(toolCall("a", "bash", "cargo build"), act{"end": "a"})
		if (got[0].Result == nil) != (c.answer == yes) || got[0].Ms > 1200 {
			t.Errorf("%s: %+v", name, got)
		}
		if _, err := os.Stat(e.stateFile("failures.json")); err == nil {
			t.Errorf("%s: noted as a failure", name)
		}
		if calls := e.asked(); c.answer == yes && !strings.HasPrefix(calls[len(calls)-1], "release a1") {
			t.Errorf("%s: the approval was lost: %q", name, calls)
		}
	}
	// The real program says when the place is free, before it counts.
	s := newSandbox(t)
	if out := s.cli("release", "t", "--refused", "heavy:memory").out; out != "{}\n" {
		t.Errorf("%q", out)
	}
}

func TestTheCountIsPrivateAndSmall(t *testing.T) {
	s := newSandbox(t)
	s.counting()
	s.idle(32*gb, 16)
	for _, code := range []string{"memory", "cpu", "queue", "slots", "sibling", "settling", "max-jobs", "not-started",
		"share", "max-agents", "low-memory", "memory-pressure", "disk-pressure", "cpu-pressure", "disk-swap",
		"temperature", "battery", "nonsense"} {
		s.cli("release", "t", "--refused", "heavy:"+code, "--waited", "999999999", "--took", "999999999")
		s.cli("release", "t", "--refused", "subagent:"+code)
	}
	info, err := os.Stat(s.stateFile("counts.json"))
	if err != nil || info.Mode().Perm() != 0o600 || info.Size() > 2048 {
		t.Errorf("%v %v", info, err)
	}
	if left, _ := filepath.Glob(s.stateFile(".agent-peace-*")); len(left) != 0 {
		t.Errorf("%v", left)
	}
}

// --- the report ---

func TestTheReportSaysWhatItRunsOn(t *testing.T) {
	s := newSandbox(t)
	m := s.idle(16*gb, 8)
	m.zram(8*gb, 0, 0, 0, 0)
	m.diskSwap(4*gb, 1*gb)
	m.write("etc/os-release", "NAME=Ubuntu\nID=ubuntu\nVERSION_ID=\"24.04\"\n")
	m.write("proc/sys/kernel/osrelease", "6.8.0-45-generic\n")
	r := s.cli("report")
	if r.code != 0 || r.errOut != "" {
		t.Fatalf("%+v", r)
	}
	has(t, r.out, s.reportPath(), "Nothing was sent", "https://github.com/Jaed69/agent-peace/issues/new", "public")
	report := s.read(s.reportPath())
	if !strings.HasPrefix(report, "agent-peace report\n") {
		t.Errorf("%s", report)
	}
	has(t, report, "agent-peace     (", "system          ubuntu 24.04", "kernel          6.8.0\n", "memory          16.0 GB",
		"cores           8", "zram            8.0 GB", "swap on disk    4.0 GB", "service         not running")
	if info, _ := os.Stat(s.reportPath()); info.Mode().Perm() != 0o600 {
		t.Errorf("%v", info.Mode())
	}
	m.process(proc{pid: 40, argv: []string{"/h/.local/bin/agent-peace", "service"}, start: 900, rssKB: 5 * mb, cpuTicks: 10})
	has(t, s.report(), "service         5.0 MB of memory, 0.100 % of a core")
}

func TestTheReportDoesNotOverwriteWhatIsNotOurs(t *testing.T) {
	s := newSandbox(t)
	s.idle(16*gb, 8)
	s.writeFile(s.reportPath(), "my notes\n", 0o644)
	if r := s.cli("report"); r.code != 1 || r.out != "" || !strings.Contains(r.errOut, s.reportPath()) || s.read(s.reportPath()) != "my notes\n" {
		t.Errorf("%+v", r)
	}
	// A link, even to a report: what it points to is not ours to choose.
	target := filepath.Join(s.tmp, "target")
	s.writeFile(target, "agent-peace report\nold\n", 0o644)
	if err := os.Remove(s.reportPath()); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, s.reportPath()); err != nil {
		t.Fatal(err)
	}
	if r := s.cli("report"); r.code != 1 || s.read(target) != "agent-peace report\nold\n" {
		t.Errorf("%+v", r)
	}
	if err := os.Remove(s.reportPath()); err != nil {
		t.Fatal(err)
	}
	first := s.report()
	if second := s.report(); !strings.HasPrefix(first, "agent-peace report\n") || second == "" {
		t.Errorf("its own is replaced: %q", second)
	}
}

func TestTheReportAndTheCountNameNothingOfYours(t *testing.T) {
	s := newSandbox(t)
	s.home = filepath.Join(s.tmp, "home-zqxuser")
	s.env["HOME"], s.env["USER"], s.env["LOGNAME"] = s.home, "zqxuser", "zqxuser"
	s.counting()
	m := s.idle(32*gb, 16)
	m.write("proc/sys/kernel/hostname", "zqxhost\n")
	m.write("proc/sys/kernel/osrelease", "6.8.0-zqxhost-custom\n")
	m.write("etc/os-release", "ID=zqxdistro of zqxuser\nVERSION_ID=\"zqx version\"\nPRETTY_NAME=\"zqx linux\"\n")
	m.zram(8*gb, 0, 0, 0, 0)
	m.swaps = append(m.swaps, "/home/zqxuser/swapfile\tfile\t1048576\t0\t1\n")
	m.writeSwaps()
	s.config(`{"extra_heavy_patterns": ["zqxmake( all)?"], "agent_unit": "zqxunit.service",
		"process_names": ["zqxagent", "pi"], "zqxkey": 1, "max_agents": "zqxmany"}`)
	project := s.project("zqxproject")
	for _, command := range []string{"zqxmake all --zqxflag=zqxvalue", "cd zqxdir && cargo build --features zqxfeature"} {
		s.forget()
		s.runFrom(project, "status")
		cmd := s.command(command, "heavy", "--json", "--waited", "0", "--took", "3", "--chat", "4242")
		cmd.Dir = project
		s.exec(cmd)
		cmd = s.command(command, "heavy", "--json", "--waited", "0")
		cmd.Dir = project
		s.exec(cmd)
	}
	s.cli("release", "zqxturn", "--refused", "heavy:zqxreason")
	text := s.report() + s.read(s.stateFile("counts.json"))
	if strings.Contains(strings.ToLower(text), "zqx") {
		t.Errorf("%s", text)
	}
	has(t, text, counted("heavy commands", 2, 0, 3))
}

// A writer killed half way leaves its temporary file.
func TestUninstallRemovesInterruptedWrites(t *testing.T) {
	s := newSandbox(t)
	s.cli("install")
	left := []string{s.stateFile(".agent-peace-123"), s.stateFile("failures.json.456")}
	for _, path := range left {
		s.writeFile(path, "{", 0o600)
	}
	mine := s.stateFile("notes.txt")
	s.writeFile(mine, "mine", 0o600)
	s.cli("uninstall")
	for _, path := range left {
		if _, err := os.Stat(path); err == nil {
			t.Errorf("%s stays", path)
		}
	}
	if s.read(mine) != "mine" {
		t.Error("a file that is not ours was removed")
	}
}

func TestUninstallRemovesTheCount(t *testing.T) {
	it := newInstallTest(t)
	it.ok("install")
	it.writeFile(it.stateFile("counts.json"), `{"version":1}`, 0o600)
	it.writeFile(it.stateFile("failures.json"), `{"version":1}`, 0o600)
	it.ok("uninstall")
	if it.exists(".local/state/agent-peace") {
		t.Errorf("left behind:\n%s", it.snapshot())
	}
}

// What 0.1.0 left is replaced, and what it was switched on for stays.
func TestInstallingOverTheFirstReleaseKeepsWorking(t *testing.T) {
	it := newInstallTest(t)
	it.writeFile(filepath.Join(it.home, ".local/bin/agent-peace"), "\x7fELF agent-peace:binary:9c41d7", 0o755)
	it.writeFile(filepath.Join(it.agentHome, "extensions/agent-peace.ts"), "// agent-peace: 0.1.0\n", 0o644)
	it.writeFile(it.stateFile("install.json"), `{"agent_homes":["`+it.agentHome+`"],"settings":{}}`, 0o600)
	it.writeFile(it.stateFile("on.json"), `{"projects":["`+it.tmp+`"]}`, 0o600)
	it.writeFile(it.stateFile("history.jsonl"), "{}\n", 0o600)
	it.ok("install")
	embedded, _ := os.ReadFile("../../extension/agent-peace.ts")
	if it.read(filepath.Join(it.agentHome, "extensions/agent-peace.ts")) != string(embedded) ||
		it.read(it.stateFile("on.json")) != `{"projects":["`+it.tmp+`"]}` || it.read(it.stateFile("history.jsonl")) != "{}\n" {
		t.Errorf("%s", it.snapshot())
	}
}

// --- what the extension sees ---

// report of the program that the extension asked, read by the real one.
func (e *extensionTest) counts() string {
	e.t.Helper()
	e.idle(32*gb, 16)
	return e.report()
}

func TestAnExtensionCallIsOneOutcome(t *testing.T) {
	e := realCLI(t)
	m := e.machine(16*gb, 16, 16*gb*5/100) // no subagent fits
	e.env["AGENT_PEACE_WAIT_MS"], e.env["AGENT_PEACE_RETRY_MS"] = "200", "20"
	if got := e.play(spawn); got[0].Result == nil {
		t.Fatalf("%+v", got)
	}
	has(t, e.report(), counted("subagents", 0, 0, 1), "almost no free memory 1", counted("heavy commands", 0, 0, 0))
	// Let through once there is room: one more outcome, after waiting.
	self := e.env["AGENT_PEACE_BIN"]
	free := filepath.Join(e.tmp, "meminfo")
	e.writeFile(free, fmt.Sprintf("MemTotal: %d kB\nMemAvailable: %d kB\n", m.totalKB, m.totalKB/2), 0o644)
	e.env["AGENT_PEACE_BIN"] = e.script("frees", fmt.Sprintf("answer=$(%q \"$@\")\ncp %q %q\necho \"$answer\"\n",
		self, free, filepath.Join(e.root, "proc/meminfo")))
	e.env["AGENT_PEACE_WAIT_MS"] = "20000"
	if got := e.play(spawn); got[0].Result != nil {
		t.Fatalf("%+v", got)
	}
	has(t, e.report(), counted("subagents", 0, 1, 1), "2 timed")
}

func TestACallRefusedAtOnceIsCounted(t *testing.T) {
	for name, wait := range map[string]string{"beside a sibling call": "", "that will not wait": "0"} {
		e := realCLI(t)
		roomForOne(e.sandbox, 1)
		e.env["AGENT_PEACE_WAIT_MS"] = wait
		second := act{"tool": "subagent_run", "id": "s2"}
		if got := e.play(spawn, second); got[0].Result != nil || got[1].Result == nil {
			t.Fatalf("%s: %+v", name, got)
		}
		has(t, e.report(), counted("subagents", 1, 0, 1))
		if wait == "" {
			has(t, e.report(), "another call of the same message 1")
		}
	}
}

func TestAnAbortedCallIsNotARefusal(t *testing.T) {
	e := realCLI(t)
	e.machine(16*gb, 16, 16*gb*5/100)
	if got := e.play(act{"tool": "subagent_run", "id": "s1", "abortAfterMs": 500}); got[0].Result == nil {
		t.Fatalf("%+v", got)
	}
	has(t, e.report(), "Nothing has been counted yet")
}

func TestNothingIsNotedWhereItIsOff(t *testing.T) {
	e := offTest(t)
	e.env["AGENT_PEACE_BIN"] = filepath.Join(e.tmp, "gone")
	e.counting()
	e.play(spawn, bash("cargo build"))
	for _, name := range []string{"counts.json", "failures.json"} {
		if _, err := os.Stat(e.stateFile(name)); err == nil {
			t.Errorf("%s: %s", name, e.read(e.stateFile(name)))
		}
	}
}

func TestTheExtensionNotesWhatTheProgramCannot(t *testing.T) {
	for line, program := range map[string]func(e *extensionTest) string{
		"not found: 2 · errors: 0 · too slow: 0":  func(e *extensionTest) string { return filepath.Join(e.tmp, "gone") },
		"not found: 0 · errors: 2 · too slow: 0":  func(e *extensionTest) string { return e.script("broken", "exit 3\n") },
		"not found: 0 · errors: 2 · too slow: 0 ": func(e *extensionTest) string { return e.script("garbled", "echo '{}'\n") },
		"not found: 0 · errors: 0 · too slow: 2":  func(e *extensionTest) string { return e.script("slow", "exec sleep 5\n") },
	} {
		e := newExtensionTest(t, yes)
		self := e.env["AGENT_PEACE_BIN"]
		e.env["AGENT_PEACE_BIN"] = program(e)
		e.env["AGENT_PEACE_TIMEOUT_MS"] = "300"
		if got := e.play(spawn, bash("cargo build")); got[0].Result != nil || got[1].Result != nil {
			t.Fatalf("%s: %+v", line, got)
		}
		info, err := os.Stat(e.stateFile("failures.json"))
		if err != nil || info.Mode().Perm() != 0o600 || info.Size() > 512 {
			t.Errorf("%s: %v %v", line, info, err)
		}
		e.env["AGENT_PEACE_BIN"] = self
		has(t, e.counts(), strings.TrimSpace(line), "counting since 20")
	}
}

func TestANoteThatCannotBeKeptNeverFailsACall(t *testing.T) {
	const newer = `{"version":2,"missing":9}`
	for name, spoil := range map[string]func(e *extensionTest){
		"a folder that cannot be written": func(e *extensionTest) {
			dir := filepath.Dir(e.stateFile("on.json"))
			if err := os.Chmod(dir, 0o500); err != nil {
				e.t.Fatal(err)
			}
			e.t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
		},
		"a pipe in its place": func(e *extensionTest) {
			if err := syscall.Mkfifo(e.stateFile("failures.json"), 0o600); err != nil {
				e.t.Fatal(err)
			}
		},
		"damaged": func(e *extensionTest) { e.writeFile(e.stateFile("failures.json"), "{broken", 0o600) },
		"newer":   func(e *extensionTest) { e.writeFile(e.stateFile("failures.json"), newer, 0o600) },
	} {
		e := newExtensionTest(t, yes)
		spoil(e)
		e.env["AGENT_PEACE_BIN"] = filepath.Join(e.tmp, "gone")
		if got := e.play(spawn); got[0].Result != nil || got[0].Ms > 2000 {
			t.Errorf("%s: %+v", name, got)
		}
		// Only these two are files that can be read.
		if name == "damaged" && !strings.Contains(e.read(e.stateFile("failures.json")), `"missing":1`) {
			t.Error("not started again")
		}
		if name == "newer" && e.read(e.stateFile("failures.json")) != newer {
			t.Error("rewritten")
		}
		if left, _ := filepath.Glob(e.stateFile("failures.json.*")); len(left) != 0 {
			t.Errorf("%s: %v", name, left)
		}
	}
}

func TestSlashReport(t *testing.T) {
	e := realCLI(t)
	e.idle(32*gb, 16)
	e.play(act{"command": "report", "cwd": e.tmp})
	if len(e.notices) != 1 || !strings.Contains(e.notices[0], "Nothing was sent") || e.read(e.reportPath()) == "" {
		t.Errorf("%q", e.notices)
	}
}
