package main

// The extension and the calls it holds: how long it waits, what it says, and what
// it gives back when a call ends.

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// realCLI is an extension test against the real CLI and its default timings.
func realCLI(t *testing.T) *extensionTest {
	e := newExtensionTest(t, yes)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	e.env["AGENT_PEACE_BIN"] = self
	delete(e.env, "AGENT_PEACE_RETRY_MS")
	delete(e.env, "AGENT_PEACE_WAIT_MS")
	return e
}

func toolCall(id, tool, command string) act {
	return act{"tool": tool, "id": id, "input": act{"command": command}}
}

func TestWaitIsTwentySeconds(t *testing.T) {
	e := newExtensionTest(t, no)
	delete(e.env, "AGENT_PEACE_RETRY_MS")
	delete(e.env, "AGENT_PEACE_WAIT_MS")
	e.env["AGENT_PEACE_HARNESS_SKIP_PAUSES"] = "1"
	if got := e.play(spawn); got[0].Result == nil {
		t.Fatalf("%+v", got)
	}
	// Five asks, then the place in the queue is given back.
	if calls := len(e.asked()); calls != 6 || e.waited != 20000 {
		t.Errorf("%d calls over %d ms, want 6 over 20000", calls, e.waited)
	}
}

func TestSiblingCallIsRefusedAtOnce(t *testing.T) {
	for name, steps := range map[string][]act{
		"subagents": {spawn, {"tool": "subagent_run", "id": "s2"}},
		"heavy":     {toolCall("a", "bash", "cargo build"), toolCall("b", "bash", "cargo build")},
	} {
		e := realCLI(t)
		if name == "subagents" {
			roomForOne(e.sandbox, 2)
		} else {
			e.idle(laptopKB, 16)
		}
		got := e.play(steps...)
		if got[0].Result != nil || got[1].Result == nil || got[1].Ms > 3000 {
			t.Fatalf("%s: %+v", name, got)
		}
		reason := got[1].Result.Reason
		if !strings.Contains(reason, "one after another") || !strings.Contains(reason, "never work around") {
			t.Errorf("%s: %s", name, reason)
		}
	}
}

func TestOtherBlockersStillWait(t *testing.T) {
	e := realCLI(t)
	e.env["AGENT_PEACE_RETRY_MS"], e.env["AGENT_PEACE_WAIT_MS"] = "20", "60"
	m := e.idle(laptopKB, 16)
	m.process(proc{pid: 10, argv: []string{"cargo", "build"}, start: 999})
	got := e.play(toolCall("a", "bash", "cargo build"))
	if got[0].Result == nil || strings.Contains(got[0].Result.Reason, "one after another") {
		t.Errorf("%+v", got[0].Result)
	}
}

func TestSiblingAnswer(t *testing.T) {
	s := newSandbox(t)
	roomForOne(s, 2)
	first := s.agent()
	if a := s.agent("--keep", first.Approval); a.Allowed || !a.Sibling {
		t.Errorf("only my own approval is in the way: %+v", a)
	}
	if a := s.agent(); a.Allowed || a.Sibling {
		t.Errorf("someone else's approval: %+v", a)
	}
}

// Which ended calls give their approval back.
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
		{"monitor started", heavy("a", "monitor"), act{"end": "a"}, false},
		{"subagent launched", agent("a"), act{"end": "a"}, false},
		{"subagent refused by the runner", agent("a"), act{"end": "a", "isError": true}, true},
		{"another call ends", heavy("a", "bash"), act{"end": "zzz"}, false},
	} {
		e := realCLI(t)
		e.env["AGENT_PEACE_RETRY_MS"], e.env["AGENT_PEACE_WAIT_MS"] = "10", "30"
		var second act
		if c.first["tool"] == "subagent_run" {
			roomForOne(e.sandbox, 2)
			second = agent("b")
		} else {
			e.idle(laptopKB, 16)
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
	// The program disappears between the question and the release.
	e = newExtensionTest(t, yes)
	e.env["AGENT_PEACE_BIN"] = e.script("once", "cat >/dev/null\nrm \"$0\"\necho '"+yes+"'\n")
	if got := e.play(toolCall("a", "bash", "cargo build"), act{"end": "a"}, toolCall("b", "bash", "cargo build")); got[1].Result != nil {
		t.Errorf("%+v", got)
	}
}

func TestPrefilterReadsOnlyTheFirst16KB(t *testing.T) {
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

const sibling = `{"allowed":false,"running":3,"limit":3,"reason":"x","sibling":true}`

func TestWaitZeroMeansNoWait(t *testing.T) {
	e := newExtensionTest(t, no)
	e.env["AGENT_PEACE_RETRY_MS"], e.env["AGENT_PEACE_WAIT_MS"] = "5000", "0"
	e.env["AGENT_PEACE_HARNESS_SKIP_PAUSES"] = "1"
	if got := e.play(spawn); got[0].Result == nil {
		t.Fatalf("%+v", got)
	}
	if asks := len(e.asked()); asks != 1 || e.waited != 0 {
		t.Errorf("%d asks, %d ms", asks, e.waited)
	}
}

func TestWaitHasADeadlineInTime(t *testing.T) {
	e := newExtensionTest(t, no)
	e.env["AGENT_PEACE_BIN"] = e.script("slow", "cat >/dev/null\nsleep 0.2\necho '"+no+"'\n")
	e.env["AGENT_PEACE_RETRY_MS"], e.env["AGENT_PEACE_WAIT_MS"] = "100", "500"
	got := e.play(spawn)
	if got[0].Result == nil || got[0].Ms < 500 || got[0].Ms > 1200 {
		t.Errorf("slow answers must not stretch the wait: %+v", got)
	}
}

func TestOneNoticeWhenTheProgramDoesNotAnswer(t *testing.T) {
	e := newExtensionTest(t, "garbage")
	got := e.play(spawn, bash("cargo build"), spawn, act{"tool": "bash", "input": act{"command": "ls"}})
	for _, o := range got {
		if o.Result != nil {
			t.Errorf("%+v", o)
		}
	}
	if len(e.notices) != 1 || !strings.Contains(e.notices[0], "agent-peace") {
		t.Errorf("%q", e.notices)
	}
	// Answers, refusals and releases are not a failure to answer.
	e = newExtensionTest(t, yes, "", no)
	e.env["AGENT_PEACE_WAIT_MS"] = "0"
	e.play(bash("cargo build"), act{"end": "call"}, spawn)
	if len(e.notices) != 0 {
		t.Errorf("%q", e.notices)
	}
}

func TestSiblingAnswerIsAskedOnce(t *testing.T) {
	e := newExtensionTest(t, sibling)
	got := e.play(spawn)
	if got[0].Result == nil || !strings.Contains(got[0].Result.Reason, "one after another") {
		t.Fatalf("%+v", got)
	}
	if calls := e.asked(); len(calls) != 1 {
		t.Errorf("%q", calls)
	}
}

func TestExtensionReleasesOnce(t *testing.T) {
	e := newExtensionTest(t, yes)
	e.play(toolCall("a", "bash", "cargo build"), act{"end": "a"}, act{"end": "a"}, toolCall("b", "bash", "ls"), act{"end": "b"})
	calls := e.asked()
	if len(calls) != 2 || calls[1] != "release a1" {
		t.Errorf("%q", calls)
	}
}

// Whatever goes wrong when starting the program, the call goes through.
func TestExtensionFailsOpenWhenSpawnThrows(t *testing.T) {
	e := newExtensionTest(t, no)
	broken := filepath.Join(e.bin, "broken")
	e.writeFile(broken, "\x7fELF\x02\x01\x01\x00", 0o755) // spawn throws ENOEXEC
	for _, program := range []string{broken, filepath.Join(broken, "agent-peace")} {
		e.env["AGENT_PEACE_BIN"] = program
		for i, o := range e.play(spawn, bash("cargo build")) {
			if o.Result != nil {
				t.Errorf("%s step %d: %+v", program, i, o.Result)
			}
		}
	}
}

// A heavy command that has ended gives its turn back at once.
func TestFinishedCommandGivesItsTurnBack(t *testing.T) {
	e := newExtensionTest(t, yes)
	e.idle(laptopKB, 16)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	e.env["AGENT_PEACE_BIN"] = self // the real CLI
	first, second := bash("go test ./..."), bash("go test ./...")
	first["id"], second["id"] = "a", "b"
	for i, o := range e.play(first, act{"end": "a"}, second) {
		if o.Result != nil {
			t.Errorf("call %d: %+v", i, o.Result)
		}
	}
}

func TestAFixedRefusalNamesItsLimit(t *testing.T) {
	e := realCLI(t)
	e.config(`{"heavy_slots": 1}`)
	e.idle(laptopKB, 16)
	got := e.play(toolCall("a", "bash", "cargo build"), toolCall("b", "bash", "cargo build"))
	if got[1].Result == nil {
		t.Fatalf("%+v", got)
	}
	for _, part := range []string{"fixed limit 1", "one after another"} {
		if !strings.Contains(got[1].Result.Reason, part) {
			t.Errorf("lacks %q: %s", part, got[1].Result.Reason)
		}
	}
}
