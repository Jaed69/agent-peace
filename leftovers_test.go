package main

// The leftovers of L16.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEstadoSaysTheCeilingIsSuspended(t *testing.T) {
	s := newSandbox(t)
	s.idle(16*gb, 16)
	if r := s.aforo("estado"); strings.Contains(r.out, "suspendido") {
		t.Errorf("nothing is wrong: %s", r.out)
	}
	s.writeFile(filepath.Join(s.run, "aforo/ceiling.json"), "{broken", 0o600)
	if r := s.aforo("estado"); !strings.Contains(r.out, "suspendido") || !strings.Contains(r.out, "ceiling.json") {
		t.Errorf("%s", r.out)
	}
	var st struct {
		Problem string `json:"memory_high_problem"`
	}
	s.parse(s.aforo("estado", "--json"), &st)
	if !strings.Contains(st.Problem, "ceiling.json") {
		t.Errorf("%q", st.Problem)
	}
}

// A record that cannot be read may be whole: deleting it would lose it.
func TestAReadErrorDoesNotAdviseDeleting(t *testing.T) {
	st := newServiceTest(t)
	record := filepath.Join(st.run, "aforo/ceiling.json")
	if err := os.MkdirAll(record, 0o700); err != nil {
		t.Fatal(err)
	}
	r := st.aforo("servicio", "--soltar")
	if r.code != 1 || !strings.Contains(r.errOut, "no puedo leer") || strings.Contains(r.errOut, "bórralo") {
		t.Errorf("%+v", r)
	}
	if err := os.Remove(record); err != nil {
		t.Fatal(err)
	}
	st.writeFile(record, "{broken", 0o600)
	if r := st.aforo("servicio", "--soltar"); !strings.Contains(r.errOut, "dañado") || !strings.Contains(r.errOut, "bórralo") {
		t.Errorf("a damaged one does: %+v", r)
	}
}

func TestAFixedRefusalNamesItsLimit(t *testing.T) {
	e := realAforo(t)
	e.config(`{"heavy_slots": 1}`)
	e.idle(thisLaptopKB, 16)
	got := e.play(toolCall("a", "bash", "cargo build"), toolCall("b", "bash", "cargo build"))
	if got[1].Result == nil {
		t.Fatalf("%+v", got)
	}
	for _, part := range []string{"límite fijo: 1", "fixed limit 1", "uno tras otro"} {
		if !strings.Contains(got[1].Result.Reason, part) {
			t.Errorf("lacks %q: %s", part, got[1].Result.Reason)
		}
	}
}
