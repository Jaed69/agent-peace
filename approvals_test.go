package main

// Approvals, so that simultaneous requests cannot overshoot.

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// roomForOne: 4096 reserve + 1500 free fits exactly one more subagent.
func roomForOne(s *sandbox, running int) *machine {
	m := s.machine(16*gb, 16, (4096+1500)*mb)
	m.subagents(running, 100*mb)
	return m
}

func TestSimultaneousRequestsGetOneApproval(t *testing.T) {
	s := newSandbox(t)
	for _, running := range []int{2, 0} {
		roomForOne(s, running)
		for range 5 {
			s.forget()
			var commands []*exec.Cmd
			var outputs [3]bytes.Buffer
			for i := range outputs {
				cmd := s.command("", "subagent", "--json")
				cmd.Stdout = &outputs[i]
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				commands = append(commands, cmd)
			}
			allowed := 0
			for i, cmd := range commands {
				_ = cmd.Wait()
				var a reply
				s.parse(result{out: outputs[i].String()}, &a)
				if a.Allowed {
					allowed++
				}
			}
			if allowed != 1 {
				t.Fatalf("running %d: %d approvals", running, allowed)
			}
		}
	}
}

func TestApprovalExpiresAfter20Seconds(t *testing.T) {
	s := newSandbox(t)
	m := roomForOne(s, 2)
	if a := s.agent(); !a.Allowed || a.Approval == "" {
		t.Fatalf("%+v", a)
	}
	m.uptime(1019)
	if a := s.agent(); a.Allowed || a.Running != 3 || a.Limit != 3 {
		t.Errorf("still pending: %+v", a)
	}
	m.uptime(1021)
	if a := s.agent(); !a.Allowed {
		t.Errorf("expired: %+v", a)
	}
}

func TestProcessStartedAfterConsumesOneApprovalOnce(t *testing.T) {
	s := newSandbox(t)
	m := roomForOne(s, 2)
	s.agent()
	m.process(proc{pid: 300, comm: "pi", ppid: 100, pssKB: 100 * mb, start: 1001})
	m.uptime(1002)
	// Three processes and nothing pending: one more fits.
	if a := s.agent(); !a.Allowed || a.Running != 3 {
		t.Errorf("not consumed: %+v", a)
	}
	// The same process must not consume the new approval too.
	if a := s.agent(); a.Allowed || a.Running != 4 {
		t.Errorf("consumed twice: %+v", a)
	}
}

func TestOlderProcessDoesNotConsume(t *testing.T) {
	s := newSandbox(t)
	m := roomForOne(s, 2)
	s.agent()
	m.process(proc{pid: 300, comm: "pi", ppid: 100, pssKB: 100 * mb, start: 999})
	if a := s.agent(); a.Running != 4 {
		t.Errorf("%+v", a)
	}
}

// Sibling tool calls wait in preflight while the approved ones have not started.
func TestKeptApprovalDoesNotExpire(t *testing.T) {
	s := newSandbox(t)
	m := roomForOne(s, 2)
	first := s.agent()
	for _, now := range []int{1015, 1030, 1045} {
		m.uptime(now)
		if a := s.agent("--keep", first.Approval); a.Allowed {
			t.Errorf("at %d the kept approval expired: %+v", now, a)
		}
	}
	m.uptime(1066)
	if a := s.agent(); !a.Allowed {
		t.Errorf("%+v", a)
	}
}

func TestFallbackIsAPrivateFolderInTemp(t *testing.T) {
	s := newSandbox(t)
	roomForOne(s, 2)
	delete(s.env, "XDG_RUNTIME_DIR")
	if first, second := s.agent(), s.agent(); !first.Allowed || second.Allowed {
		t.Errorf("%+v %+v", first, second)
	}
	folders, _ := filepath.Glob(filepath.Join(s.tmp, "agent-peace-*"))
	if len(folders) != 1 {
		t.Fatalf("%v", folders)
	}
	if info, _ := os.Stat(folders[0]); info.Mode().Perm() != 0o700 {
		t.Errorf("mode %v", info.Mode())
	}
}

func TestCorruptStateIsReset(t *testing.T) {
	s := newSandbox(t)
	roomForOne(s, 2)
	s.writeFile(filepath.Join(s.run, "agent-peace/approvals.json"), "garbage", 0o600)
	if a := s.agent(); !a.Allowed {
		t.Errorf("%+v", a)
	}
}

func TestUnusableStateFolderFailsOpen(t *testing.T) {
	s := newSandbox(t)
	roomForOne(s, 2)
	s.writeFile(filepath.Join(s.run, "agent-peace"), "not a folder", 0o600)
	for range 2 {
		if a := s.agent(); !a.Allowed {
			t.Errorf("%+v", a)
		}
	}
}

func TestExitCodeAndPlainText(t *testing.T) {
	s := newSandbox(t)
	roomForOne(s, 2)
	yes, no := s.cli("subagent"), s.cli("subagent")
	if yes.code != 0 || no.code != 1 || !strings.HasPrefix(yes.out, "yes") || !strings.HasPrefix(no.out, "no") {
		t.Errorf("%+v %+v", yes, no)
	}
}

// Two slots. The job of B was matched to the approval of A, so A's owner keeps
// an approval that sits with a process. When B's job ends, A still needs its place.
func TestKeepRenewsAMatchedApproval(t *testing.T) {
	s := newSandbox(t)
	m, first, second := otherJobTookIt(s)
	for _, now := range []int{1015, 1030} {
		m.uptime(now)
		var a reply
		s.parse(s.cliIn("npm test", "heavy", "--json", "--keep", first.Approval, "--keep", second.Approval), &a)
		if a.Allowed {
			t.Fatalf("at %d: %+v", now, a)
		}
	}
	m.process(proc{pid: 60, argv: []string{"true"}, start: 1002})
	s.cli("release", second.Approval)
	s.onlyOneFits("the first call is still waiting to run its job")
}

func TestHeldLockFailsOpenWithinASecond(t *testing.T) {
	s := newSandbox(t)
	roomForOne(s, 2)
	s.agent() // creates the folder; no place is left
	lock, err := os.OpenFile(filepath.Join(s.run, "agent-peace/lock"), os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"subagent", "--json"}, {"release", "x"}} {
		cmd := s.command("", args...)
		timer := time.AfterFunc(8*time.Second, func() { _ = cmd.Process.Kill() })
		start := time.Now()
		r := s.exec(cmd)
		timer.Stop()
		if took := time.Since(start); r.code != 0 || took < 900*time.Millisecond || took > 3*time.Second {
			t.Errorf("%v: %+v after %v", args, r, took)
		}
		if args[0] == "subagent" {
			var a reply
			s.parse(r, &a)
			if !a.Allowed {
				t.Errorf("%+v", a)
			}
		}
	}
}

func TestMissingRuntimeDirUsesTheFallback(t *testing.T) {
	s := newSandbox(t)
	roomForOne(s, 2)
	missing := filepath.Join(s.tmp, "nope")
	s.env["XDG_RUNTIME_DIR"] = missing
	if first, second := s.agent(), s.agent(); !first.Allowed || second.Allowed {
		t.Errorf("%+v %+v", first, second)
	}
	if folders, _ := filepath.Glob(filepath.Join(s.tmp, "agent-peace-*")); len(folders) != 1 {
		t.Errorf("fallback folder: %v", folders)
	}
	if _, err := os.Stat(missing); err == nil {
		t.Error("the missing folder was created")
	}
}
