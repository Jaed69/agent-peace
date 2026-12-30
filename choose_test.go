package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func contains(t *testing.T, text string, wanted ...string) {
	t.Helper()
	for _, want := range wanted {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
}

func TestChooseShowsTheFactsAndTheQuestions(t *testing.T) {
	s := newSandbox(t)
	s.idle(laptopKB, 16)
	s.env["PATH"] = s.bin
	s.script("go", "echo go version go1.27.5 linux/amd64")
	s.script("node", "echo v26.15.1")
	s.script("deno", "sleep 30") // one that hangs is left out
	r := s.cli("choose", "resize images in a queue")
	if r.code != 0 || r.errOut != "" {
		t.Fatalf("%+v", r)
	}
	contains(t, r.out, "resize images in a queue", "14.9 GB of RAM, 16 cores", "go 1.27.5", "node 26.15.1",
		"docker, podman: not installed", "Nothing measured here yet", "using nothing new", "agent-peace compare",
		filepath.Join(s.home, ".config/agent-peace/decisions"))
	if strings.Contains(r.out, "deno 3") {
		t.Error(r.out)
	}
}

func TestChooseFindsWhatIsAlreadyHere(t *testing.T) {
	s := newSandbox(t)
	s.idle(laptopKB, 16)
	s.script("image-fit", "")
	s.writeFile(filepath.Join(s.home, ".agents/skills/photo-kit/SKILL.md"),
		"---\nname: photo-kit\ndescription: Shrinks an image or a photo.\n---\nbody about queues\n", 0o644)
	s.writeFile(filepath.Join(s.home, ".agents/skills/mailer/SKILL.md"),
		"---\nname: mailer\ndescription: Send mail.\n---\nimages\n", 0o644)
	r := s.cli("choose", "a tool for shrinking images")
	contains(t, r.out, "image-fit", "photo-kit")
	if strings.Contains(r.out, "mailer") {
		t.Errorf("the body of a skill is not its description:\n%s", r.out)
	}
}

func TestChooseSaysTheLanguageOfTheProject(t *testing.T) {
	s := newSandbox(t)
	s.idle(laptopKB, 16)
	project := filepath.Join(s.tmp, "shop")
	s.writeFile(filepath.Join(project, "go.mod"), "module shop\n", 0o644)
	cmd := s.command("", "choose", "an import")
	cmd.Dir = project
	contains(t, s.exec(cmd).out, "already uses Go")
}

func TestChooseShowsWhatWasMeasured(t *testing.T) {
	s := newSandbox(t)
	s.idle(laptopKB, 16)
	s.writeFile(filepath.Join(s.home, ".local/state/agent-peace/measures.json"),
		`[{"name":"bun","date":"2026-12-29","runs":5,"seconds":0.021,"cpu_seconds":0.02,"memory_mb":31}]`, 0o600)
	contains(t, s.cli("choose", "a script").out, "bun", "2026-12-29", "21ms", "31 MB")
}

func TestChooseRemindsOfADecisionWhoseVersionsChanged(t *testing.T) {
	s := newSandbox(t)
	s.idle(laptopKB, 16)
	s.script("node", "echo v26.15.1")
	s.script("go", "echo go version go1.27.5 linux/amd64")
	folder := filepath.Join(s.home, ".config/agent-peace/decisions")
	s.writeFile(filepath.Join(folder, "scripts.md"), "# Scripts in Node\n\nVersions: node 24.1.0, go 1.27.5\n", 0o644)
	s.writeFile(filepath.Join(folder, "service.md"), "# Service in Go\n\nVersions: go 1.27.5\n", 0o644)
	r := s.cli("choose", "anything")
	contains(t, r.out, "Scripts in Node", "node 24.1.0 → 26.15.1", "Service in Go")
	if strings.Contains(r.out, "go 1.27.5 →") {
		t.Error(r.out)
	}
}

func TestChooseNeedsToKnowWhatFor(t *testing.T) {
	s := newSandbox(t)
	for _, args := range [][]string{{"choose"}, {"choose", " "}, {"choose", "--all"}} {
		r := s.cli(args...)
		if r.code != 2 || r.out != "" || !strings.Contains(r.errOut, "wrong usage") {
			t.Errorf("%q: %+v", args, r)
		}
	}
}

func TestChooseWritesNothing(t *testing.T) {
	s := newSandbox(t)
	s.idle(laptopKB, 16)
	s.env["PATH"] = s.bin // `go version` writes in HOME by itself
	s.cli("choose", "anything")
	if left, _ := os.ReadDir(s.home); len(left) > 0 {
		t.Errorf("%v", left)
	}
}
