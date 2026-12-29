package main

// Giving approvals back: a release frees its own place and no other.

import (
	"testing"
)

// otherJobTookIt: two slots. A was approved first but is still in its light part,
// so the job of B was matched to the approval of A. It returns both approvals.
func otherJobTookIt(s *sandbox) (*machine, reply, reply) {
	s.config(`{"heavy_slots": 2}`) // by cost, B would have to wait for A to start
	m := s.idle(32*gb, 16)
	first := s.heavy("npm ci && npm run build")
	m.uptime(1001)
	second := s.heavy("cargo build")
	m.process(proc{pid: 60, argv: []string{"cargo", "build"}, start: 1002})
	m.uptime(1003)
	s.heavy("npm test") // refused, but it matches the running job to an approval
	return m, first, second
}

func (s *sandbox) onlyOneFits(what string) {
	s.t.Helper()
	if third, fourth := s.heavy("npm test"), s.heavy("npm test"); !third.Allowed || fourth.Allowed {
		s.t.Errorf("%s: one place was free, the other is taken: %+v %+v", what, third, fourth)
	}
}

// A release must not free the place of an approved job that has not started.
func TestReleaseKeepsTheOtherApproval(t *testing.T) {
	s := newSandbox(t)
	ended := proc{pid: 60, argv: []string{"true"}, start: 1002}

	m, _, second := otherJobTookIt(s)
	m.process(ended)
	s.cli("release", second.Approval)
	s.onlyOneFits("released at once")

	s.forget()
	m, _, second = otherJobTookIt(s)
	m.process(ended)
	if a := s.heavy("npm test"); !a.Allowed { // the end is seen before the release arrives
		t.Fatalf("%+v", a)
	}
	s.cli("release", second.Approval)
	if a := s.heavy("npm test"); a.Allowed {
		t.Errorf("the first call and the last one hold both places: %+v", a)
	}
}

// The job is still running, so it was the first one's: the second only gives back its own.
func TestReleaseWhileTheMatchedJobRuns(t *testing.T) {
	s := newSandbox(t)
	_, _, second := otherJobTookIt(s)
	s.cli("release", second.Approval)
	s.onlyOneFits("still running")
}

// Both calls ended: both places are free.
func TestBothReleasesFreeBothPlaces(t *testing.T) {
	s := newSandbox(t)
	m, first, second := otherJobTookIt(s)
	m.process(proc{pid: 60, argv: []string{"true"}, start: 1002})
	s.cli("release", second.Approval)
	s.cli("release", first.Approval)
	if third, fourth := s.heavy("npm test"), s.heavy("npm test"); !third.Allowed || !fourth.Allowed {
		t.Errorf("%+v %+v", third, fourth)
	}
}

func TestRelease(t *testing.T) { // `agent-peace release`
	s := newSandbox(t)
	s.idle(laptopKB, 16)
	first := s.heavy("cargo build")
	if r := s.cli("release", "unknown"); r.code != 0 {
		t.Errorf("%+v", r)
	}
	if s.heavy("cargo build").Allowed {
		t.Error("releasing another id frees nothing")
	}
	if r := s.cli("release", first.Approval); r.code != 0 || r.out != "" {
		t.Errorf("%+v", r)
	}
	if !s.heavy("cargo build").Allowed {
		t.Error("the turn was not given back")
	}
	if r := s.cli("release"); r.code != 2 {
		t.Errorf("without an id: %+v", r)
	}
}
