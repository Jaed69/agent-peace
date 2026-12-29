package main

// S22: waiting heavy commands start in order, and a chat that already has its
// share of subagents leaves the next free place to a chat that waits.

import (
	"strconv"
	"strings"
	"testing"
)

// --- heavy commands ---

// turn asks for a heavy command on behalf of one waiting call.
func (s *sandbox) turn(id string, args ...string) reply {
	s.t.Helper()
	if id != "" {
		args = append([]string{"--turno", id}, args...)
	}
	var a reply
	s.parse(s.aforoIn("cargo build", append([]string{"pesado", "--json"}, args...)...), &a)
	return a
}

// queued is a machine with both of its two turns taken, and calls a and b
// waiting, in that order.
func queued(s *sandbox) (m *machine, first, second reply) {
	s.config(`{"heavy_slots": 2}`)
	m = s.idle(32*gb, 16)
	first, second = s.turn("x"), s.turn("y")
	for _, id := range []string{"a", "b"} {
		if r := s.turn(id); r.Allowed {
			s.t.Fatalf("%s: %+v", id, r)
		}
	}
	return m, first, second
}

func TestWaitingCommandsStartInOrder(t *testing.T) {
	s := newSandbox(t)
	_, first, second := queued(s)
	s.aforo("liberar", first.Approval)
	if b := s.turn("b"); b.Allowed || !strings.Contains(b.Reason, "1 ") || !strings.Contains(b.Reason, "cola") {
		t.Errorf("b came second: %+v", b)
	}
	if other := s.turn(""); other.Allowed || !strings.Contains(other.Reason, "2 ") {
		t.Errorf("a question without a place is behind both: %+v", other)
	}
	if st := s.aforo("estado"); !strings.Contains(st.out, "cola") {
		t.Errorf("%s", st.out)
	}
	if a := s.turn("a"); !a.Allowed {
		t.Fatalf("a came first: %+v", a)
	}
	s.aforo("liberar", second.Approval)
	if b := s.turn("b"); !b.Allowed {
		t.Errorf("then b: %+v", b)
	}
}

func TestAPlaceExpiresWhenItsOwnerStopsAsking(t *testing.T) {
	s := newSandbox(t)
	m, first, _ := queued(s)
	s.aforo("liberar", first.Approval)
	m.uptime(1008)
	if b := s.turn("b"); b.Allowed {
		t.Errorf("a may still ask: %+v", b)
	}
	m.uptime(1011) // a last asked 11 s ago, b 3 s ago
	if b := s.turn("b"); !b.Allowed {
		t.Errorf("a is gone: %+v", b)
	}
}

func TestAskingAgainKeepsThePlace(t *testing.T) {
	s := newSandbox(t)
	m, first, _ := queued(s)
	for _, now := range []int{1008, 1016} {
		m.uptime(now)
		s.turn("a")
		s.turn("b")
	}
	s.aforo("liberar", first.Approval)
	if b := s.turn("b"); b.Allowed {
		t.Errorf("%+v", b)
	}
}

func TestAPlaceCanBeGivenBack(t *testing.T) {
	s := newSandbox(t)
	_, first, _ := queued(s)
	s.aforo("liberar", "a")
	s.aforo("liberar", first.Approval)
	if b := s.turn("b"); !b.Allowed {
		t.Errorf("%+v", b)
	}
}

// Never block when nothing is running.
func TestQueueNeverBlocksAnIdleMachine(t *testing.T) {
	s := newSandbox(t)
	_, first, second := queued(s)
	s.aforo("liberar", first.Approval)
	s.aforo("liberar", second.Approval)
	if c := s.turn("c"); !c.Allowed {
		t.Errorf("%+v", c)
	}
}

// A sibling call is refused at once and does not ask again: it takes no place.
func TestSiblingTakesNoPlace(t *testing.T) {
	s := newSandbox(t)
	s.idle(32*gb, 16)
	first := s.turn("x")
	if a := s.turn("a", "--mantener", first.Approval); a.Allowed || !a.Sibling {
		t.Fatalf("%+v", a)
	}
	s.aforo("liberar", first.Approval)
	first = s.turn("y")
	if b := s.turn("b"); b.Allowed || strings.Contains(b.Reason, "cola") {
		t.Errorf("%+v", b)
	}
}

// --- subagents ---

// chats are two chats (100 and 500) on a machine that takes 4 subagents.
func chats(s *sandbox, maxAgents int) *machine {
	s.config(`{"max_agents": ` + strconv.Itoa(maxAgents) + `}`)
	m := s.idle(64*gb, 32)
	for _, chat := range []int{100, 500, 900} {
		m.process(proc{pid: chat - 1, comm: "node"})
		m.process(proc{pid: chat, comm: "pi", ppid: chat - 1})
	}
	return m
}

func (m *machine) subagent(pid, parent int) {
	m.process(proc{pid: pid, comm: "pi", ppid: parent, pssKB: 100 * mb})
}

func (s *sandbox) from(chat int, turn string, args ...string) reply {
	s.t.Helper()
	return s.agent(append([]string{"--chat", strconv.Itoa(chat), "--turno", turn}, args...)...)
}

// full: chat 100 runs the 4 subagents and chat 500 waits; then one ends.
func full(s *sandbox) *machine {
	m := chats(s, 4)
	for pid := 200; pid < 204; pid++ {
		m.subagent(pid, 100)
	}
	if b := s.from(500, "b"); b.Allowed {
		s.t.Fatalf("%+v", b)
	}
	m.end(203)
	return m
}

func TestAChatWithItsShareLeavesTheSlotToAWaitingOne(t *testing.T) {
	s := newSandbox(t)
	full(s)
	if a := s.from(100, "a"); a.Allowed || !strings.Contains(a.Reason, "3 ") || !strings.Contains(a.Reason, "otro chat") {
		t.Errorf("%+v", a)
	}
	if b := s.from(500, "b"); !b.Allowed {
		t.Errorf("%+v", b)
	}
}

func TestTheShareOnlyCountsWhileAnotherWaits(t *testing.T) {
	s := newSandbox(t)
	m := full(s)
	m.uptime(1011) // 500 stopped asking
	if a := s.from(100, "a"); !a.Allowed {
		t.Errorf("%+v", a)
	}
}

func TestSubagentsCountForTheirChat(t *testing.T) {
	s := newSandbox(t)
	m := chats(s, 4)
	m.subagent(200, 100)
	m.subagent(201, 200) // a subagent of a subagent
	m.subagent(202, 201)
	m.subagent(203, 900)
	s.from(500, "b")
	m.end(203)
	if a := s.from(202, "a"); a.Allowed || !strings.Contains(a.Reason, "otro chat") {
		t.Errorf("asked by a subagent of chat 100: %+v", a)
	}
}

func TestAnApprovalCountsForItsChat(t *testing.T) {
	s := newSandbox(t)
	m := chats(s, 4)
	m.subagent(200, 100)
	for pid := 201; pid < 204; pid++ {
		m.subagent(pid, 900)
	}
	s.from(500, "b")
	m.end(202)
	m.end(203)
	// 4 places, chats 100, 500 and 900: 2 each.
	if a := s.from(100, "a1"); !a.Allowed {
		t.Fatalf("one running: %+v", a)
	}
	if a := s.from(100, "a2"); a.Allowed || !strings.Contains(a.Reason, "otro chat") {
		t.Errorf("one running and one approved: %+v", a)
	}
}

// Two waiting chats that both have their share must not both be turned away.
func TestSharesNeverLeaveAPlaceUnused(t *testing.T) {
	s := newSandbox(t)
	m := chats(s, 5)
	m.subagent(200, 900)
	for pid, chat := range map[int]int{201: 100, 202: 100, 203: 500, 204: 500} {
		m.subagent(pid, chat)
	}
	s.from(100, "a")
	s.from(500, "b")
	s.config(`{"max_agents": 6}`) // 3 chats, 2 each, and one place free
	if a := s.from(100, "a"); !a.Allowed {
		t.Errorf("%+v", a)
	}
}

func TestOneChatAloneTakesEverything(t *testing.T) {
	s := newSandbox(t)
	m := chats(s, 4)
	for pid := 200; pid < 203; pid++ {
		m.subagent(pid, 100)
	}
	if a := s.from(100, "a"); !a.Allowed {
		t.Errorf("%+v", a)
	}
}

// --- extension ---

func TestExtensionSaysWhoIsWaiting(t *testing.T) {
	e := newExtensionTest(t, no, no, yes)
	e.env["AFORO_WAIT_MS"] = "5000"
	e.play(spawn, act{"tool": "subagent_run", "id": "s2"})
	calls := e.asked()
	if len(calls) != 4 {
		t.Fatalf("%q", calls)
	}
	turn := func(call string) string {
		fields := strings.Fields(call)
		for i, field := range fields[:len(fields)-1] {
			if field == "--turno" {
				return fields[i+1]
			}
		}
		t.Fatalf("no place: %q", call)
		return ""
	}
	if turn(calls[0]) != turn(calls[1]) || turn(calls[1]) != turn(calls[2]) || turn(calls[2]) == turn(calls[3]) {
		t.Errorf("one place for each waiting call: %q", calls)
	}
	if !strings.Contains(calls[0], "--chat ") {
		t.Errorf("%q", calls[0])
	}
}
