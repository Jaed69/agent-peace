package main

// The corrections of L17 to who waits.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A free turn kept for whoever waits is not held by a sibling call.
func TestARefusalByTheQueueIsNotASiblingOne(t *testing.T) {
	s := newSandbox(t)
	s.config(`{"heavy_slots": 2}`)
	s.idle(32*gb, 16)
	x, y := s.turn("x"), s.turn("y")
	if a := s.turn("a"); a.Allowed {
		t.Fatalf("%+v", a)
	}
	s.aforo("liberar", y.Approval) // one turn free, and a waits for it
	z := s.turn("z", "--mantener", x.Approval)
	if z.Allowed || !strings.Contains(z.Reason, "cola") || z.Sibling {
		t.Errorf("%+v", z)
	}
}

func TestAnInvalidChatIsWrongUsage(t *testing.T) {
	s := newSandbox(t)
	s.idle(32*gb, 16)
	for _, command := range []string{"agente", "pesado"} {
		for _, chat := range []string{"", "x", "0", "-4", "12a"} {
			r := s.aforoIn("cargo build", command, "--json", "--chat", chat)
			if r.code != 2 || r.out != "" || !strings.Contains(r.errOut, "no entiendo") {
				t.Errorf("%s --chat %q: %+v", command, chat, r)
			}
		}
	}
	if _, err := os.Stat(filepath.Join(s.run, "aforo")); err == nil {
		t.Error("something was written")
	}
}

func TestAnApprovalGoesFirstToItsOwnChat(t *testing.T) {
	s := newSandbox(t)
	m := chats(s, 8)
	s.from(100, "a")
	m.uptime(1005)
	s.from(500, "b")
	m.process(proc{pid: 300, comm: "pi", ppid: 500, start: 1006, pssKB: 100 * mb})
	m.uptime(1022) // the approval of chat 100 has expired, that of 500 would not have
	if c := s.from(900, "c"); c.Running != 1 {
		t.Errorf("chat 500's subagent used chat 100's approval: %+v", c)
	}
}

// Nothing of its chat: any approval will do.
func TestASubagentOfNoChatStillUsesAnApproval(t *testing.T) {
	s := newSandbox(t)
	m := chats(s, 8)
	s.from(100, "a")
	m.process(proc{pid: 300, comm: "pi", ppid: 500, start: 1001, pssKB: 100 * mb})
	if c := s.from(900, "c"); c.Running != 1 {
		t.Errorf("%+v", c)
	}
}

// --- extension ---

// place is the --turno of a question, "" without one.
func place(call string) string {
	fields := strings.Fields(call)
	for i := 1; i < len(fields); i++ {
		if fields[i-1] == "--turno" {
			return fields[i]
		}
	}
	return ""
}

func TestExtensionGivesBackThePlaceWhenItGivesUp(t *testing.T) {
	for _, step := range []act{spawn, {"tool": "subagent_run", "id": "s1", "abortAfterMs": 500}} {
		e := newExtensionTest(t, no)
		e.env["AFORO_WAIT_MS"] = "100"
		if step["abortAfterMs"] != nil {
			e.env["AFORO_WAIT_MS"], e.env["AFORO_RETRY_MS"] = "20000", "5000"
		}
		if got := e.play(step); got[0].Result == nil || !got[0].Result.Block {
			t.Fatalf("%+v", got)
		}
		calls := e.asked()
		if turn := place(calls[0]); turn == "" || calls[len(calls)-1] != "liberar "+turn {
			t.Errorf("%q", calls)
		}
	}
}

func TestExtensionTakesNoPlaceWhenItWillNotWait(t *testing.T) {
	e := newExtensionTest(t, no)
	e.env["AFORO_WAIT_MS"] = "0"
	e.play(spawn)
	if calls := e.asked(); len(calls) != 1 || place(calls[0]) != "" || !strings.Contains(calls[0], "--chat ") {
		t.Errorf("%q", calls)
	}
}

// A place lasts 10 s without asking.
func TestExtensionNeverPausesLongerThanAPlaceLasts(t *testing.T) {
	e := newExtensionTest(t, no)
	e.env["AFORO_RETRY_MS"], e.env["AFORO_WAIT_MS"] = "15000", "30000"
	e.env["AFORO_HARNESS_SKIP_PAUSES"] = "1"
	e.play(spawn)
	asks := 0
	for _, call := range e.asked() {
		if place(call) != "" && !strings.HasPrefix(call, "liberar") {
			asks++
		}
	}
	if asks != 6 || e.waited != 30000 { // every 6 s
		t.Errorf("asked %d times in %d ms", asks, e.waited)
	}
}

// Somebody waiting first does not change that the caller's own approval is what
// fills the turns: waiting cannot help it.
func TestASiblingIsToldSoWithSomebodyAhead(t *testing.T) {
	s := newSandbox(t)
	s.config(`{"heavy_slots": 2}`)
	s.idle(32*gb, 16)
	x := s.turn("x")
	s.turn("y")
	if a := s.turn("a"); a.Allowed {
		t.Fatalf("%+v", a)
	}
	if z := s.turn("z", "--mantener", x.Approval); z.Allowed || !z.Sibling {
		t.Errorf("%+v", z)
	}
}

func TestReleasingAPlaceFreesTheQueue(t *testing.T) {
	s := newSandbox(t)
	s.config(`{"heavy_slots": 2}`)
	s.idle(32*gb, 16)
	s.turn("x")
	y := s.turn("y")
	if a, b := s.turn("a"), s.turn("b"); a.Allowed || b.Allowed {
		t.Fatalf("%+v %+v", a, b)
	}
	s.aforo("liberar", "a") // it gives up its place
	s.aforo("liberar", y.Approval)
	if b := s.turn("b"); !b.Allowed {
		t.Errorf("still behind the one that left: %+v", b)
	}
}
