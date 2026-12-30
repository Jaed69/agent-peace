package main

// `checkup --time` on invented session logs.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type doc = map[string]any

type sessionLog struct {
	s     *sandbox
	lines []string
	calls int
}

func (l *sessionLog) line(value doc) {
	data, err := json.Marshal(value)
	if err != nil {
		l.s.t.Fatal(err)
	}
	l.lines = append(l.lines, string(data))
}

func (s *sandbox) session(cwd string) *sessionLog {
	l := &sessionLog{s: s}
	l.line(doc{"type": "session", "cwd": cwd})
	return l
}

func (l *sessionLog) message(ago time.Duration, message doc) {
	l.line(doc{"type": "message", "timestamp": time.Now().Add(-ago).UTC().Format(time.RFC3339Nano), "message": message})
}

// tool adds a model turn of 1 s that calls a tool, and its result.
func (l *sessionLog) tool(name, command string, seconds float64) {
	l.calls++
	id := fmt.Sprint("call", l.calls)
	l.message(time.Hour, doc{"role": "assistant", "durationMs": 1000, "content": []doc{
		{"type": "text", "text": "SECRETMARK said"},
		{"type": "toolCall", "id": id, "name": name, "arguments": doc{"command": command, "content": "SECRETMARK"}}}})
	l.message(time.Hour, doc{"role": "toolResult", "toolCallId": id, "toolName": name, "durationMs": seconds * 1000,
		"content": []doc{{"type": "text", "text": "SECRETMARK result"}}})
}

func (l *sessionLog) save(name string) string {
	path := filepath.Join(l.s.home, ".pi/agent/sessions/x", name+".jsonl")
	l.s.writeFile(path, strings.Join(l.lines, "\n")+"\n", 0o600)
	return path
}

func (s *sandbox) times(dir string, args ...string) timeReport {
	s.t.Helper()
	cmd := s.command("", append([]string{"checkup", "--time", "--json"}, args...)...)
	cmd.Dir = dir
	r := s.exec(cmd)
	var report timeReport
	s.parse(r, &report)
	if strings.Contains(r.out+r.errOut, "SECRETMARK") {
		s.t.Errorf("private: %s%s", r.out, r.errOut)
	}
	return report
}

func (report timeReport) seconds(kind string) float64 {
	for _, k := range report.Kinds {
		if k.Name == kind {
			return float64(int(k.Hours*3600 + 0.5))
		}
	}
	return 0
}

func TestCheckupTimeSortsWhereTimeWent(t *testing.T) {
	s := newSandbox(t)
	dir := s.project("p")
	l := s.session(dir)
	// Hundredths of an hour (36 s) survive the rounding.
	for _, c := range []struct {
		tool, command string
		seconds       float64
	}{
		{"bash", "cd x && go test ./...", 36}, {"bash", "docker compose ps SECRETMARK", 72}, {"bash", "timeout 90 ssh SECRETMARK@host ls", 108},
		{"bash", "git -C /x push", 36}, {"bash", "sleep 36", 36}, {"ask_user_question", "", 36}, {"edit", "", 36},
		{"grep", "", 36}, {"subagent_run", "", 36}, {"infobueso", "", 36}, {"mem_save", "", 36},
		{"bash", "echo SECRETMARK; ls", 36}, {"todo", "", 36}, {"bash_background", "cargo build", 36},
	} {
		l.tool(c.tool, c.command, c.seconds)
	}
	// A script's calls count instead of the script.
	l.message(time.Hour, doc{"role": "toolResult", "toolName": "codemode", "durationMs": 999999, "nestedCalls": doc{"calls": []doc{
		{"name": "bash", "durationMs": 36000, "arguments": doc{"command": "curl SECRETMARK"}},
		{"name": "read", "durationMs": 36000}}}})
	l.message(time.Hour, doc{"role": "user", "content": "SECRETMARK"})
	l.save("a")
	r := s.times(dir)
	for kind, want := range map[string]float64{"tests and builds": 72, "containers": 72, "remote": 180, "waits": 72, "edits": 36,
		"reads and searches": 72, "subagents": 36, "web": 36, "memory": 36, "other commands": 36, "other tools": 36, "model": 14} {
		if got := r.seconds(kind); got < want-18 || got > want+18 {
			t.Errorf("%s: %v s, want %v", kind, got, want)
		}
	}
	if r.Sessions != 1 || r.Scope != "folder" || len(r.Findings) != 0 {
		t.Errorf("%+v", r)
	}
	text := s.cli("checkup", "--time", "--all")
	if text.code != 0 || !strings.Contains(text.out, "Calls made in parallel count each") || !strings.Contains(text.out, "other tools (mostly todo)") || strings.Contains(text.out, "SECRETMARK") {
		t.Errorf("%+v", text)
	}
}

func TestCheckupTimeKeepsToTheFolderAndTheWeek(t *testing.T) {
	s := newSandbox(t)
	here, below, other := s.project("p"), s.project("p/sub"), s.project("pp")
	for name, dir := range map[string]string{"here": here, "below": below, "other": other} {
		l := s.session(dir)
		l.tool("edit", "", 36)
		l.save(name)
	}
	old := s.session(here)
	old.tool("edit", "", 36)
	file := old.save("stale")
	month := time.Now().Add(-30 * 24 * time.Hour)
	if err := os.Chtimes(file, month, month); err != nil {
		t.Fatal(err)
	}
	early := s.session(here)
	early.message(8*24*time.Hour, doc{"role": "toolResult", "toolName": "edit", "durationMs": 36000})
	early.save("early")
	if r := s.times(here); r.Sessions != 2 || r.seconds("edits") != 72 {
		t.Errorf("folder: %+v", r)
	}
	if r := s.times(here, "--all"); r.Sessions != 3 || r.Scope != "all" || r.seconds("edits") != 108 {
		t.Errorf("all: %+v", r)
	}
}

func TestCheckupTimeBearsDamagedAndHugeLines(t *testing.T) {
	s := newSandbox(t)
	dir := s.project("p")
	l := s.session(dir)
	l.lines = append(l.lines, "{not json SECRETMARK", "")
	l.message(time.Hour, doc{"role": "toolResult", "toolName": "read", "durationMs": 36000,
		"content": []doc{{"type": "image", "data": strings.Repeat("A", 5<<20)}}})
	l.message(time.Hour, doc{"role": "toolResult", "toolName": "read"}) // no duration
	l.tool("edit", "", 36)
	l.lines = append(l.lines, `{"type":"message","timestamp":"`)
	l.save("a")
	if r := s.times(dir); r.seconds("reads and searches") != 36 || r.seconds("edits") != 36 {
		t.Errorf("%+v", r)
	}
}

func TestCheckupTimeAdvisesOnlyWhatRunsOftenAndSlowly(t *testing.T) {
	s := newSandbox(t)
	dir := s.project("p")
	l := s.session(dir)
	for range 99 {
		l.tool("bash", "/opt/bin/lint --token SECRETMARK", 3.5)
	}
	l.tool("bash", "tiny SECRETMARK && other", 1000) // two commands: no program
	l.save("a")
	if r := s.times(dir); len(r.Findings) != 0 || r.Programs[0].Name != "lint" || r.Programs[0].Runs != 99 || r.Programs[0].MedianMS != 3500 {
		t.Errorf("%+v", r)
	}
	l.tool("bash", "cd /tmp/x && lint", 3.5) // moving to a folder is no command
	l.save("a")
	if r := s.times(dir); len(r.Findings) != 1 || r.Findings[0].Name != "lint" || len(r.Programs) != 1 {
		t.Errorf("%+v", r)
	}
	if out := s.cli("checkup", "--time", "--all").out; !strings.Contains(out, "agent-peace measure") {
		t.Errorf("%s", out)
	}
}

func TestCheckupTimeSaysWhatItCouldNotRead(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads everything")
	}
	s := newSandbox(t)
	s.writeFile(filepath.Join(s.home, ".pi/agent/sessions/a/x.jsonl"), "{}\n", 0)
	r := s.cli("checkup", "--time", "--all")
	contains(t, r.errOut, "1 session file(s) or folder(s) could not be read")
	if r.code != 0 {
		t.Errorf("%+v", r)
	}
}
