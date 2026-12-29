package main

// An approval counts from the moment it is granted, so that requests made before
// anything has started cannot all get the last free place.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"
)

const (
	approvalSeconds = 20
	lockWait        = time.Second
)

type approval struct {
	ID      string  `json:"id"`
	Granted float64 `json:"granted"` // seconds since boot
	Expires float64 `json:"expires"`
	Chat    int     `json:"chat,omitempty"` // of a subagent's approval
}

type processID struct {
	PID   int   `json:"pid"`
	Start int64 `json:"start"`
}

// use is a process with the approval it was matched to. The match is a guess (the
// oldest approval), so the approval is kept until its own call ends or it expires.
type use struct {
	processID
	Approval approval `json:"approval"` // empty once given back
}

type book struct {
	Approvals []approval `json:"approvals"`
	Consumed  []use      `json:"consumed"`        // processes that already used one
	Queue     []ticket   `json:"queue,omitempty"` // who waits, first come first
}

type ledger struct {
	Agent book      `json:"agent"`
	Heavy book      `json:"heavy"`
	Watch []watched `json:"watch,omitempty"` // approved heavy commands being measured
}

// reconcile drops expired approvals and lets each new process consume one that
// was granted before it started, of its own chat if there is one. chatOf may be
// nil: heavy approvals have no chat.
func (b *book) reconcile(running []*process, now float64, chatOf func(pid int) int) {
	b.Approvals = slices.DeleteFunc(b.Approvals, func(a approval) bool {
		return a.Expires <= now || a.Granted > now+1 // the second: left from another boot
	})
	running = slices.Clone(running)
	slices.SortFunc(running, byStart)
	used := b.Consumed
	b.Consumed = nil
	var fresh []*process
	for _, p := range running {
		id := processID{p.pid, p.start}
		if i := slices.IndexFunc(used, func(u use) bool { return u.processID == id }); i >= 0 {
			b.Consumed = append(b.Consumed, used[i])
			used = slices.Delete(used, i, i+1)
			continue
		}
		fresh = append(fresh, p)
	}
	// match gives p the oldest approval it may use, of chat only unless that is 0.
	match := func(p *process, chat int) bool {
		started := float64(p.start)/ticksPerSecond + 0.01
		i := slices.IndexFunc(b.Approvals, func(a approval) bool {
			return a.Granted <= started && (chat == 0 || a.Chat == chat)
		})
		if i >= 0 {
			b.Consumed = append(b.Consumed, use{processID{p.pid, p.start}, b.Approvals[i]})
			b.Approvals = slices.Delete(b.Approvals, i, i+1)
		}
		return i >= 0
	}
	// Each chat's own first, so that none takes another's while that one has its own.
	if chatOf != nil {
		fresh = slices.DeleteFunc(fresh, func(p *process) bool {
			chat := chatOf(p.pid)
			return chat != 0 && match(p, chat)
		})
	}
	for _, p := range fresh {
		match(p, 0)
	}
	for _, u := range used { // ended, but its approval may turn out to be another call's
		if u.Approval.Expires > now {
			b.Consumed = append(b.Consumed, u)
		}
	}
}

// pending counts the approvals, among ids, that nothing has started yet.
func (b *book) pending(ids []string) int {
	count := 0
	for _, a := range b.Approvals {
		if slices.Contains(ids, a.ID) {
			count++
		}
	}
	return count
}

// drop gives an approval back. If it was still unused although its call has ended,
// a process that has ended too may have been matched to the approval of another
// call: that one is pending again. isRunning is only called when it matters.
func (b *book) drop(id string, isRunning func(processID) bool) {
	for i := range b.Consumed {
		if b.Consumed[i].Approval.ID == id {
			b.Consumed[i].Approval = approval{}
			return
		}
	}
	i := slices.IndexFunc(b.Approvals, func(a approval) bool { return a.ID == id })
	if i < 0 {
		return
	}
	b.Approvals = slices.Delete(b.Approvals, i, i+1)
	for i := range b.Consumed {
		if u := &b.Consumed[i]; u.Approval.ID != "" && !isRunning(u.processID) {
			b.Approvals = append(b.Approvals, u.Approval)
			u.Approval = approval{}
			return
		}
	}
}

// release is `agent-peace release`: the call that was approved has ended.
func release(id string) error {
	return withLedger(func(l *ledger) {
		l.ended(id, newReader().now())
		l.Agent.leave(id) // a call that gives up its place
		l.Heavy.leave(id)
		// Only a subagent that never started is given back, so no other was matched to it.
		l.Agent.drop(id, func(processID) bool { return true })
		l.Heavy.drop(id, func(job processID) bool {
			r := newReader()
			return slices.ContainsFunc(r.heavyJobs(r.processes(), loadConfig(io.Discard)), func(p *process) bool {
				return p.pid == job.PID && p.start == job.Start
			})
		})
	})
}

// keep renews approvals whose owner is still waiting to start them, also one
// that the process of another call was matched to.
func (b *book) keep(ids []string, now float64) {
	renew := func(a *approval) {
		if slices.Contains(ids, a.ID) {
			a.Expires = now + approvalSeconds
		}
	}
	for i := range b.Approvals {
		renew(&b.Approvals[i])
	}
	for i := range b.Consumed {
		renew(&b.Consumed[i].Approval)
	}
}

func (b *book) grant(now float64, chat int) string {
	id := fmt.Sprintf("%d-%x", os.Getpid(), time.Now().UnixNano())
	b.Approvals = append(b.Approvals, approval{id, now, now + approvalSeconds, chat})
	return id
}

// stateDir is $XDG_RUNTIME_DIR/agent-peace, or, without that folder, a private one in
// the temp directory.
func stateDir() string { return stateDirOf(current.name) }

func stateDirOf(name string) string {
	runtimeDir := os.Getenv("XDG_RUNTIME_DIR")
	if info, err := os.Stat(runtimeDir); err == nil && info.IsDir() {
		return filepath.Join(runtimeDir, name)
	}
	return filepath.Join(os.TempDir(), fmt.Sprintf("%s-%d", name, os.Getuid()))
}

func privateDir(dir string) error {
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || !ok || int(owner.Uid) != os.Getuid() {
		return fmt.Errorf("%s is not a folder of yours", dir)
	}
	return os.Chmod(dir, 0o700)
}

// readLedger reads without locking: writes are atomic.
func readLedger() ledger {
	var l ledger
	data, err := os.ReadFile(filepath.Join(stateDir(), "approvals.json"))
	if err != nil || json.Unmarshal(data, &l) != nil {
		return ledger{}
	}
	return l
}

// withLedger runs change while nobody else can read or write the approvals.
func withLedger(change func(*ledger)) error {
	dir := stateDir()
	if err := privateDir(dir); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close() // releases the lock
	// A holder that hangs must not hang every tool call: give up and let it through.
	for deadline := time.Now().Add(lockWait); ; time.Sleep(5 * time.Millisecond) {
		err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) || time.Now().After(deadline) {
			return fmt.Errorf("could not lock the approvals: %w", err)
		}
	}
	l := readLedger()
	change(&l)
	data, err := json.Marshal(l)
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(dir, "approvals.json"), data, 0o600)
}
