package main

// The brake on how fast disk swap is being written.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// swapping is a 32 GB machine with zram, a full swap file and one settled job.
type swapping struct {
	*machine
	disk, zram int // pages written since boot
}

const swapPageMB = 1 << 20 // bytes

func newSwapping(s *sandbox) *swapping {
	m := s.idle(32*gb, 16)
	m.zram(16*gb, 0, 0, 0, 0)
	m.diskSwap(16*gb, 16*gb) // full, which does no harm
	m.job(10, 100)
	w := &swapping{machine: m, disk: 1000, zram: 5000}
	w.at(1000)
	return w
}

// at sets the time and the counters of the kernel.
func (w *swapping) at(seconds int) {
	w.uptime(seconds)
	w.write("proc/vmstat", fmt.Sprintf("pswpin 7\npswpout %d\n", w.disk+w.zram))
	w.write("sys/block/zram0/stat", fmt.Sprintf("1 0 8 0 %d 0 %d 0 0 0 0 0 0 0 0 0 0\n",
		w.zram, w.zram*os.Getpagesize()/512))
}

func pagesOfMB(mb int) int { return mb * swapPageMB / os.Getpagesize() }

// free drops the approvals but keeps what was read from the kernel.
func (s *sandbox) free() {
	if err := os.Remove(filepath.Join(s.run, "agent-peace/approvals.json")); err != nil && !os.IsNotExist(err) {
		s.t.Fatal(err)
	}
}

func (s *sandbox) brakedBySwap(what, rate string) {
	s.t.Helper()
	a := s.heavy("npm test")
	s.free()
	if rate == "" {
		if !a.Allowed {
			s.t.Errorf("%s: %+v", what, a)
		}
		return
	}
	if a.Allowed || !strings.Contains(a.Reason, "disk swap") || !strings.Contains(a.Reason, rate) {
		s.t.Errorf("%s: %+v", what, a)
	}
}

func TestWritingToDiskSwapBrakes(t *testing.T) {
	s := newSandbox(t)
	w := newSwapping(s)
	s.brakedBySwap("one reading says nothing", "")
	w.disk += pagesOfMB(200)
	w.at(1010)
	s.brakedBySwap("200 MB in 10 s", "20 MB/s")
	w.at(1011)
	s.brakedBySwap("asked again at once", "MB/s")
	w.subagents(2, 100*mb)
	if a := s.agent(); a.Allowed || !strings.Contains(a.Reason, "disk swap") {
		t.Errorf("subagents too: %+v", a)
	}
	w.at(1030) // nothing more written since the last reading
	s.brakedBySwap("it stopped", "")
}

func TestSlowSwapWritesDoNotBrake(t *testing.T) {
	s := newSandbox(t)
	w := newSwapping(s)
	s.brakedBySwap("first", "")
	w.disk += pagesOfMB(50)
	w.at(1010)
	s.brakedBySwap("5 MB/s", "")
}

func TestZramWritesAreNotDiskWrites(t *testing.T) {
	s := newSandbox(t)
	w := newSwapping(s)
	s.brakedBySwap("first", "")
	w.zram += pagesOfMB(2000)
	w.at(1010)
	s.brakedBySwap("200 MB/s into zram", "")
}

func TestAnOldReadingSaysNothing(t *testing.T) {
	s := newSandbox(t)
	w := newSwapping(s)
	s.brakedBySwap("first", "")
	w.disk += pagesOfMB(100000)
	w.at(1500)
	s.brakedBySwap("read 500 s ago", "")
}

// Without zram's counters the writes cannot be told apart, so nothing brakes.
func TestSwapThatCannotBeSplitDoesNotBrake(t *testing.T) {
	s := newSandbox(t)
	w := newSwapping(s)
	s.brakedBySwap("first", "")
	w.disk += pagesOfMB(2000)
	w.at(1010)
	w.write("sys/block/zram0/stat", "garbage\n")
	s.brakedBySwap("unreadable", "")
}

func TestServiceKeepsTheLastReading(t *testing.T) {
	st := newServiceTest(t)
	w := newSwapping(st.sandbox)
	st.running()
	eventually(t, "a reading", func() bool { return st.sandbox.read(filepath.Join(st.run, "agent-peace/swap.json")) != "" })
	w.disk += pagesOfMB(300)
	w.at(1010)
	st.brakedBySwap("the first question already knows", "30 MB/s")
}

func TestStatusShowsSwapWritesAndKeepsNothing(t *testing.T) {
	s := newSandbox(t)
	w := newSwapping(s)
	s.cli("status")
	if _, err := os.Stat(filepath.Join(s.run, "agent-peace")); err == nil {
		t.Error("status must not write")
	}
	s.brakedBySwap("first", "")
	w.disk += pagesOfMB(200)
	w.at(1010)
	if r := s.cli("status"); !strings.Contains(r.out, "20 MB/s") {
		t.Errorf("%s", r.out)
	}
}
