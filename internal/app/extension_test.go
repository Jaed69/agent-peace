package app

// The pi extension, run by node with a fake pi object.

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type act map[string]any

type outcome struct {
	Result *struct {
		Block  bool
		Reason string
	}
	Ms, Reads int
}

type extensionTest struct {
	*sandbox
	node, log, stdin, answers string
	waited                    int // ms of skipped pauses in the last play
	notices                   []string
}

const (
	yes = `{"allowed":true,"running":1,"limit":4,"reason":"there is room","approval":"a1"}`
	no  = `{"allowed":false,"running":3,"limit":3,"reason":"not enough memory"}`
)

func newExtensionTest(t *testing.T, answers ...string) *extensionTest {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	s := newSandbox(t)
	e := &extensionTest{sandbox: s, node: node, log: filepath.Join(s.tmp, "args.log"),
		stdin: filepath.Join(s.tmp, "stdin.log"), answers: filepath.Join(s.tmp, "answers")}
	s.writeFile(e.answers, strings.Join(answers, "\n")+"\n", 0o644)
	s.env["AGENT_PEACE_BIN"] = s.script("fake-program", `input=$(cat)
printf '%s\n' "$*" >> "`+e.log+`"
printf '%s\n' "$input" >> "`+e.stdin+`"
n=$(wc -l < "`+e.log+`")
line=$(sed -n "${n}p" "`+e.answers+`")
[ -n "$line" ] || line=$(tail -n 1 "`+e.answers+`")
printf '%s\n' "$line"
`)
	s.writeFile(filepath.Join(s.home, ".local/state/agent-peace/on.json"), `{"all":true}`, 0o600)
	s.env["AGENT_PEACE_RETRY_MS"] = "10"
	s.env["AGENT_PEACE_WAIT_MS"] = "2000"
	return e
}

func (e *extensionTest) play(steps ...act) []outcome {
	e.t.Helper()
	input, _ := json.Marshal(steps)
	cmd := exec.Command(e.node, "testdata/harness.mjs", "../../extension/agent-peace.ts")
	cmd.Env = e.environ()
	cmd.Stdin = bytes.NewReader(input)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		e.t.Fatalf("node: %v %s", err, errOut.String())
	}
	var got struct {
		Results []outcome
		Timers  int
		Waited  int
		Notices []string
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		e.t.Fatalf("%q %s", out.String(), errOut.String())
	}
	if got.Timers != 0 {
		e.t.Errorf("%d timers left while idle", got.Timers)
	}
	e.waited, e.notices = got.Waited, got.Notices
	return got.Results
}

func (e *extensionTest) asked() []string {
	text := strings.TrimSpace(e.read(e.log))
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

func bash(command string) act { return act{"tool": "bash", "input": act{"command": command}} }

var spawn = act{"tool": "subagent_run", "id": "s1", "input": act{"agent": "worker", "task": "x"}}

func TestExtensionAllows(t *testing.T) {
	e := newExtensionTest(t, yes)
	got := e.play(spawn, act{"tool": "Subagent_Continue", "id": "s2"}, bash("cargo build"),
		act{"tool": "BASH_BACKGROUND", "input": act{"command": "npm test"}}, act{"tool": "read", "input": act{"path": "pytest"}})
	for i, o := range got {
		if o.Result != nil {
			t.Errorf("step %d blocked: %+v", i, o.Result)
		}
	}
	calls := e.asked()
	want := []string{"subagent --json", "subagent --json --keep a1", "heavy --json --keep a1", "heavy --json --keep a1"}
	if len(calls) != 4 {
		t.Fatalf("%q", calls)
	}
	for i, call := range calls {
		if !strings.HasPrefix(call, want[i]) {
			t.Errorf("call %d: %q, want %q", i, call, want[i])
		}
	}
	if !strings.Contains(e.read(e.stdin), "cargo build\n") || !strings.Contains(e.read(e.stdin), "npm test\n") {
		t.Errorf("command not sent on stdin: %q", e.read(e.stdin))
	}
}

func TestExtensionForgetsFinishedCalls(t *testing.T) {
	e := newExtensionTest(t, yes)
	e.play(spawn, act{"end": "s1"}, act{"tool": "subagent_run", "id": "s2"})
	if calls := e.asked(); len(calls) != 2 || strings.Contains(calls[1], "--keep") {
		t.Errorf("%q", calls)
	}
}

func TestExtensionRetriesThenBlocks(t *testing.T) {
	e := newExtensionTest(t, no)
	e.env["AGENT_PEACE_RETRY_MS"], e.env["AGENT_PEACE_WAIT_MS"] = "5000", "25000"
	e.env["AGENT_PEACE_HARNESS_SKIP_PAUSES"] = "1"
	got := e.play(spawn)
	if got[0].Result == nil || !got[0].Result.Block {
		t.Fatalf("%+v", got)
	}
	for _, part := range []string{"3", "not enough memory", "retry", "never work around"} {
		if !strings.Contains(got[0].Result.Reason, part) {
			t.Errorf("reason lacks %q: %s", part, got[0].Result.Reason)
		}
	}
	if n := len(e.asked()); n != 7 { // one, then every 5 s for 25 s, then gives its place back
		t.Errorf("asked %d times", n)
	}
}

func TestExtensionPassesWhenRoomAppears(t *testing.T) {
	e := newExtensionTest(t, no, no, yes)
	if got := e.play(spawn); got[0].Result != nil || len(e.asked()) != 3 {
		t.Errorf("%+v %q", got, e.asked())
	}
}

func TestExtensionAbort(t *testing.T) {
	e := newExtensionTest(t, no)
	e.env["AGENT_PEACE_RETRY_MS"], e.env["AGENT_PEACE_WAIT_MS"] = "5000", "45000"
	got := e.play(act{"tool": "subagent_run", "abortAfterMs": 300})
	if got[0].Result == nil || !got[0].Result.Block || got[0].Ms > 3000 {
		t.Errorf("%+v", got)
	}
}

func TestExtensionFailsOpen(t *testing.T) {
	for name, body := range map[string]string{
		"fails":      "exit 2\n",
		"garbage":    "echo boom\n",
		"slow":       "exec sleep 5\n",
		"slow child": "sleep 5\n",
		"missing":    "",
	} {
		e := newExtensionTest(t, no)
		if body == "" {
			e.env["AGENT_PEACE_BIN"] = filepath.Join(e.tmp, "nowhere")
		} else {
			e.env["AGENT_PEACE_BIN"] = e.script("broken", body)
		}
		e.env["AGENT_PEACE_TIMEOUT_MS"] = "200"
		if got := e.play(spawn, bash("cargo build")); got[0].Result != nil || got[1].Result != nil || got[0].Ms > 2000 {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

func TestExtensionPrefilter(t *testing.T) {
	e := newExtensionTest(t, yes)
	e.play(bash("ls -la"), bash("git status && cat notes.txt"), bash("docker ps"), bash("cargo fmt"),
		bash("npm install"), bash("go version"), act{"tool": "bash", "input": act{}})
	if calls := e.asked(); len(calls) != 0 {
		t.Errorf("spawned for light commands: %q", calls)
	}
	e.play(toolCall("m", "monitor", "npm test"), toolCall("n", "monitor", "tail -f app.log"))
	if calls := e.asked(); len(calls) == 0 || !strings.Contains(e.read(e.stdin), "npm test") || strings.Contains(e.read(e.stdin), "tail") {
		t.Errorf("a monitor runs commands too: %q", calls)
	}
	e = newExtensionTest(t, yes)
	// The prefilter must never hide a command that the matcher calls heavy.
	steps := []act{}
	for _, command := range heavyCommands {
		steps = append(steps, bash(command))
	}
	e.play(steps...)
	if n := len(e.asked()); n != len(heavyCommands) {
		t.Errorf("%d asks for %d heavy commands", n, len(heavyCommands))
	}
	for _, command := range heavyCommands {
		if !strings.Contains(e.read(e.stdin), command+"\n") {
			t.Errorf("prefilter drops %q", command)
		}
	}
}

func TestExtensionPrefilterKnowsExtraPatterns(t *testing.T) {
	e := newExtensionTest(t, yes)
	e.config(`{"extra_heavy_patterns": ["^make( -j\\d+)? release$"]}`)
	e.play(bash("cd x && make -j8 release"), bash("ls"))
	if n := len(e.asked()); n != 1 {
		t.Errorf("%q", e.asked())
	}
	e.config(`{"extra_heavy_patterns": ["tox|nox"]}`)
	e.play(bash("nox -s all"))
	if n := len(e.asked()); n != 2 {
		t.Errorf("%q", e.asked())
	}
}

// End to end: the real CLI, three sibling spawns, room for one.
func TestExtensionWithTheRealProgram(t *testing.T) {
	e := newExtensionTest(t, yes)
	self, _ := os.Executable()
	e.env["AGENT_PEACE_BIN"] = self
	roomForOne(e.sandbox, 2)
	got := e.play(spawn, act{"tool": "subagent_run", "id": "s2"}, act{"tool": "subagent_run", "id": "s3"})
	blocked := 0
	for _, o := range got {
		if o.Result != nil && o.Result.Block {
			blocked++
		}
	}
	if got[0].Result != nil || blocked != 2 {
		t.Errorf("%d blocked: %+v", blocked, got)
	}
	if !strings.Contains(got[1].Result.Reason, "limit 3") {
		t.Errorf("%s", got[1].Result.Reason)
	}
}

// The key the program writes is the one the extension looks for, boot id included.
func TestTheChatKeyMatchesBetweenProgramAndExtension(t *testing.T) {
	e := offTest(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	e.env["AGENT_PEACE_BIN"] = self
	e.writeFile(filepath.Join(e.home, ".local/state/agent-peace/install.json"), `{"agent_homes":["x"],"settings":{}}`, 0o600)
	m := e.idle(32*gb, 16)
	m.write("proc/sys/kernel/random/boot_id", "1111-aaaa\n")
	m.memory(100 * mb) // nothing fits, so a call that is held is refused
	e.env["AGENT_PEACE_WAIT_MS"] = "0"
	got := e.play(act{"command": "on", "cwd": e.tmp}, spawn)
	if on := e.switched(); len(on.Chats) != 1 || !strings.HasSuffix(on.Chats[0], ":4200:1111-aaaa") {
		t.Fatalf("%+v %q", on, e.notices)
	}
	if len(got) != 1 || got[0].Result == nil {
		t.Errorf("the chat that turned it on is not held: %+v", got)
	}
}
