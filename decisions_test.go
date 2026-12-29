package main

// The decisions of L10 on what the first verification found.

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// realAforo is an extension test against the real CLI and its default timings.
func realAforo(t *testing.T) *extensionTest {
	e := newExtensionTest(t, yes)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	e.env["AFORO_BIN"] = self
	delete(e.env, "AFORO_RETRY_MS")
	delete(e.env, "AFORO_WAIT_MS")
	return e
}

func toolCall(id, tool, command string) act {
	return act{"tool": tool, "id": id, "input": act{"command": command}}
}

func TestOldJobsStopCounting(t *testing.T) { // S8: 30 min, or 5 min if it stays on by nature
	s := newSandbox(t)
	running := func(ageSeconds int, argv ...string) int {
		m := s.idle(thisLaptopKB, 16)
		m.uptime(40000)
		m.process(proc{pid: 10, argv: argv, start: 40000 - ageSeconds})
		return s.status().Heavy.Running
	}
	if running(29*60, "cargo", "build") != 1 || running(31*60, "cargo", "build") != 0 {
		t.Error("a job counts for 30 minutes")
	}
	for _, argv := range [][]string{
		{"docker", "compose", "up", "--build"},
		{"npm", "run", "build", "--watch"},
		{"pnpm", "run", "test:watch"},
		{"gradle", "build", "--continuous"},
		{"pytest", "-n", "2", "--looponfail"},
		{"npx", "playwright", "test", "--ui"},
	} {
		if running(4*60, argv...) != 1 || running(6*60, argv...) != 0 {
			t.Errorf("%q stays on: it counts for 5 minutes", argv)
		}
	}
	for _, argv := range [][]string{
		{"docker", "compose", "up", "-d", "--build"},
		{"npm", "test", "--watch=false"},
	} {
		if running(6*60, argv...) != 1 {
			t.Errorf("%q ends by itself: it counts for 30 minutes", argv)
		}
	}
}

func TestWaitIsTwentySeconds(t *testing.T) { // S10
	e := newExtensionTest(t, no)
	delete(e.env, "AFORO_RETRY_MS")
	delete(e.env, "AFORO_WAIT_MS")
	e.env["AFORO_HARNESS_SKIP_PAUSES"] = "1"
	if got := e.play(spawn); got[0].Result == nil {
		t.Fatalf("%+v", got)
	}
	// Five asks, then the place in the queue is given back.
	if calls := len(e.asked()); calls != 6 || e.waited != 20000 {
		t.Errorf("%d calls over %d ms, want 6 over 20000", calls, e.waited)
	}
}

func TestSiblingCallIsRefusedAtOnce(t *testing.T) { // S10
	for name, steps := range map[string][]act{
		"subagents": {spawn, {"tool": "subagent_run", "id": "s2"}},
		"heavy":     {toolCall("a", "bash", "cargo build"), toolCall("b", "bash", "cargo build")},
	} {
		e := realAforo(t)
		if name == "subagents" {
			roomForOne(e.sandbox, 2)
		} else {
			e.idle(thisLaptopKB, 16)
		}
		got := e.play(steps...)
		if got[0].Result != nil || got[1].Result == nil || got[1].Ms > 3000 {
			t.Fatalf("%s: %+v", name, got)
		}
		reason := got[1].Result.Reason
		if !strings.Contains(reason, "uno tras otro") || !strings.Contains(reason, "never work around") {
			t.Errorf("%s: %s", name, reason)
		}
	}
}

func TestOtherBlockersStillWait(t *testing.T) {
	e := realAforo(t)
	e.env["AFORO_RETRY_MS"], e.env["AFORO_WAIT_MS"] = "20", "60"
	m := e.idle(thisLaptopKB, 16)
	m.process(proc{pid: 10, argv: []string{"cargo", "build"}, start: 999})
	got := e.play(toolCall("a", "bash", "cargo build"))
	if got[0].Result == nil || strings.Contains(got[0].Result.Reason, "uno tras otro") {
		t.Errorf("%+v", got[0].Result)
	}
}

func TestSiblingAnswer(t *testing.T) {
	s := newSandbox(t)
	roomForOne(s, 2)
	first := s.agent()
	if a := s.agent("--mantener", first.Approval); a.Allowed || !a.Sibling {
		t.Errorf("only my own approval is in the way: %+v", a)
	}
	if a := s.agent(); a.Allowed || a.Sibling {
		t.Errorf("someone else's approval: %+v", a)
	}
}

func TestRelease(t *testing.T) { // S8: `aforo liberar`
	s := newSandbox(t)
	s.idle(thisLaptopKB, 16)
	first := s.heavy("cargo build")
	if r := s.aforo("liberar", "unknown"); r.code != 0 {
		t.Errorf("%+v", r)
	}
	if s.heavy("cargo build").Allowed {
		t.Error("releasing another id frees nothing")
	}
	if r := s.aforo("liberar", first.Approval); r.code != 0 || r.out != "" {
		t.Errorf("%+v", r)
	}
	if !s.heavy("cargo build").Allowed {
		t.Error("the turn was not given back")
	}
	if r := s.aforo("liberar"); r.code != 2 {
		t.Errorf("without an id: %+v", r)
	}
}

// S8, S10: which ended calls give their approval back.
func TestWhatEndingACallReleases(t *testing.T) {
	heavy := func(id, tool string) act { return toolCall(id, tool, "cargo build") }
	agent := func(id string) act { return act{"tool": "subagent_run", "id": id} }
	for _, c := range []struct {
		name     string
		first    act
		end      act
		released bool
	}{
		{"bash finished", heavy("a", "bash"), act{"end": "a"}, true},
		{"bash blocked by another extension", heavy("a", "bash"), act{"end": "a", "isError": true}, true},
		{"background job started", heavy("a", "bash_background"), act{"end": "a"}, false},
		{"background job blocked or aborted", heavy("a", "bash_background"), act{"end": "a", "isError": true}, true},
		{"subagent launched", agent("a"), act{"end": "a"}, false},
		{"subagent refused by the runner", agent("a"), act{"end": "a", "isError": true}, true},
		{"another call ends", heavy("a", "bash"), act{"end": "zzz"}, false},
	} {
		e := realAforo(t)
		e.env["AFORO_RETRY_MS"], e.env["AFORO_WAIT_MS"] = "10", "30"
		var second act
		if c.first["tool"] == "subagent_run" {
			roomForOne(e.sandbox, 2)
			second = agent("b")
		} else {
			e.idle(thisLaptopKB, 16)
			second = heavy("b", "bash")
		}
		got := e.play(c.first, c.end, second)
		if got[0].Result != nil || (got[1].Result == nil) != c.released {
			t.Errorf("%s: released %v, want %v", c.name, got[1].Result == nil, c.released)
		}
	}
}

func TestReleaseStartsNothingForLightCallsAndSurvivesFailure(t *testing.T) {
	e := newExtensionTest(t, `{"allowed":true}`)
	e.play(toolCall("a", "bash", "ls"), act{"end": "a"}, toolCall("b", "bash", "grep pytest x"), act{"end": "b"})
	if calls := e.asked(); len(calls) != 1 { // only the question about grep
		t.Errorf("%q", calls)
	}
	// aforo disappears between the question and the release.
	e = newExtensionTest(t, yes)
	e.env["AFORO_BIN"] = e.script("once", "cat >/dev/null\necho '"+yes+"'\nrm \"$0\"\n")
	if got := e.play(toolCall("a", "bash", "cargo build"), act{"end": "a"}, toolCall("b", "bash", "cargo build")); got[1].Result != nil {
		t.Errorf("%+v", got)
	}
}

func TestMissingRuntimeDirUsesTheFallback(t *testing.T) { // S7
	s := newSandbox(t)
	roomForOne(s, 2)
	missing := filepath.Join(s.tmp, "nope")
	s.env["XDG_RUNTIME_DIR"] = missing
	if first, second := s.agent(), s.agent(); !first.Allowed || second.Allowed {
		t.Errorf("%+v %+v", first, second)
	}
	if folders, _ := filepath.Glob(filepath.Join(s.tmp, "aforo-*")); len(folders) != 1 {
		t.Errorf("fallback folder: %v", folders)
	}
	if _, err := os.Stat(missing); err == nil {
		t.Error("the missing folder was created")
	}
}

func TestPrefilterReadsOnlyTheFirst16KB(t *testing.T) { // S10
	e := newExtensionTest(t, yes)
	line := "echo x\n" // 7 bytes
	e.play(bash(strings.Repeat(line, 3000) + "cargo build"))
	if calls := e.asked(); len(calls) != 0 {
		t.Errorf("read past 16 KB: %q", calls)
	}
	e.play(bash(strings.Repeat(line, 2000) + "cargo build"))
	if calls := e.asked(); len(calls) != 1 {
		t.Errorf("within 16 KB: %q", calls)
	}
	got := e.play(bash(strings.Repeat("docker ", 300000)))
	t.Logf("2 MB of pathological text: %s ms", strconv.Itoa(got[0].Ms))
	if got[0].Ms > 2000 {
		t.Errorf("took %d ms", got[0].Ms)
	}
}

func TestPendingDockerRestartIsMentioned(t *testing.T) { // S14
	d := newDockerTest(t)
	started := filepath.Join(d.tmp, "started")
	d.writeFile(started, "1000000\n", 0o644) // Docker has been up since long ago
	d.script("systemctl", `echo "systemctl $*" >> "`+d.log+`"
case "$1" in
show) echo "@$(cat "`+started+`")" ;;
restart) echo $(($(date +%s) + 5)) > "`+started+`" ;;
esac
`)
	if r := d.install("n\n"); r.code != 0 || strings.Contains(r.out, "pendiente") {
		t.Fatalf("first run: %+v", r)
	}
	r := d.install("n\n")
	if r.code != 0 || !strings.Contains(r.out, "pendiente") {
		t.Errorf("a later run must mention it: %+v", r)
	}
	d.install("s\n")
	if r := d.install(""); strings.Contains(r.out, "pendiente") || strings.Contains(r.out, "Reiniciar") {
		t.Errorf("already restarted: %+v", r)
	}
}

func TestUninstallKeepsEverythingWhenSettingsCannotBeWritten(t *testing.T) { // S13
	it := newInstallTest(t)
	it.writeFile(it.settings(), subagentsJSON, 0o600)
	it.ok("instalar")
	installed := it.snapshot()
	if err := os.Chmod(it.agentHome, 0o500); err != nil {
		t.Fatal(err)
	}
	r := it.aforo("desinstalar")
	if err := os.Chmod(it.agentHome, 0o755); err != nil {
		t.Fatal(err)
	}
	if r.code == 0 || it.snapshot() != installed {
		t.Errorf("%+v\n%s", r, it.snapshot())
	}
	it.ok("desinstalar")
	if it.read(it.settings()) != subagentsJSON || it.exists(".local/bin/aforo") {
		t.Errorf("retry: %s", it.snapshot())
	}
}
