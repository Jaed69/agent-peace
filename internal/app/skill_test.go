package app

// The guide for agents that `install` leaves in their skill folders.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	skillFile = ".agents/skills/agent-peace/SKILL.md"
	skillLink = ".claude/skills/agent-peace"
)

func (it *installTest) mkdir(path string) {
	it.t.Helper()
	if err := os.MkdirAll(filepath.Join(it.home, path), 0o755); err != nil {
		it.t.Fatal(err)
	}
}

func TestInstallTeachesTheAgents(t *testing.T) {
	it := newInstallTest(t)
	it.mkdir(".claude") // Claude Code is here: it reads only its own folder
	before := it.snapshot()
	it.ok("install")
	source, _ := os.ReadFile("../../skills/agent-peace/SKILL.md")
	for _, path := range []string{skillFile, skillLink + "/SKILL.md"} {
		if got := it.read(filepath.Join(it.home, path)); got == "" || got != string(source) {
			t.Errorf("%s: %q", path, got)
		}
	}
	if r := it.ok("install"); strings.Contains(r.out, "skill") {
		t.Errorf("a second time there is nothing to do: %s", r.out)
	}
	it.ok("uninstall")
	if it.snapshot() != before || it.exists(filepath.Dir(skillFile)) {
		t.Errorf("left behind:\n%s", it.snapshot())
	}
}

func TestInstallMakesNoFolderForAnAbsentClaude(t *testing.T) {
	it := newInstallTest(t)
	it.ok("install")
	if !it.exists(skillFile) || it.exists(".claude") {
		t.Error(it.snapshot())
	}
}

// Both agents may share one folder through a link of the user.
func TestInstallWithSharedSkillFolders(t *testing.T) {
	it := newInstallTest(t)
	it.mkdir(".agents/skills")
	it.mkdir(".claude")
	if err := os.Symlink(filepath.Join(it.home, ".agents/skills"), filepath.Join(it.home, ".claude/skills")); err != nil {
		t.Fatal(err)
	}
	it.ok("install")
	if r := it.ok("install"); strings.Contains(r.out, "skill") || r.errOut != "" {
		t.Errorf("%+v", r)
	}
	it.ok("uninstall")
	if _, err := os.Stat(filepath.Join(it.home, ".claude/skills")); err != nil || it.exists(filepath.Dir(skillFile)) {
		t.Errorf("%v\n%s", err, it.snapshot())
	}
	// The same with a link to a folder that is not there yet.
	if err := os.RemoveAll(filepath.Join(it.home, ".agents")); err != nil {
		t.Fatal(err)
	}
	if r := it.ok("install"); r.errOut != "" || !it.exists(skillFile) {
		t.Errorf("%+v", r)
	}
}

// Someone else's skill with the same name stays, and stops nothing else.
func TestInstallKeepsAForeignSkill(t *testing.T) {
	it := newInstallTest(t)
	it.writeFile(filepath.Join(it.home, skillFile), "mine\n", 0o644)
	it.writeFile(filepath.Join(it.home, skillLink, "SKILL.md"), "mine too\n", 0o644)
	r := it.ok("install")
	if !it.exists(".local/bin/agent-peace") || !strings.Contains(r.out, "was left as it is") {
		t.Errorf("%+v", r)
	}
	it.ok("uninstall")
	if it.read(filepath.Join(it.home, skillFile)) != "mine\n" || it.read(filepath.Join(it.home, skillLink, "SKILL.md")) != "mine too\n" {
		t.Error(it.snapshot())
	}
}

// Without pi there are no calls to hold, and everything else works.
func TestInstallWithoutPi(t *testing.T) {
	it := newInstallTest(t)
	if err := os.RemoveAll(filepath.Join(it.home, ".gentle-shell")); err != nil {
		t.Fatal(err)
	}
	it.env["PATH"] = it.bin
	r := it.ok("install")
	contains(t, r.out, "pi or Gentle Shell was not found", "agent-peace choose", ".local/bin is not in your PATH")
	if it.exists(".pi") || !it.exists(skillFile) || !it.exists(".local/bin/agent-peace") {
		t.Error(it.snapshot())
	}
	it.ok("uninstall")
	if it.exists(".local/bin/agent-peace") || it.exists(skillFile) {
		t.Error(it.snapshot())
	}
}

// The user's own links to folders full of other skills must survive uninstall.
func TestUninstallKeepsTheUsersLinks(t *testing.T) {
	for _, link := range []string{".claude/skills", ".agents/skills", ".agents"} {
		it := newInstallTest(t)
		it.mkdir(".claude")
		it.mkdir(filepath.Dir(link))
		it.writeFile(filepath.Join(it.home, "dotfiles/other/SKILL.md"), "other\n", 0o644)
		if err := os.Symlink(filepath.Join(it.home, "dotfiles"), filepath.Join(it.home, link)); err != nil {
			t.Fatal(err)
		}
		it.ok("install")
		it.ok("uninstall")
		if it.read(filepath.Join(it.home, link, "other/SKILL.md")) != "other\n" {
			t.Errorf("%s: the link is gone", link)
		}
	}
}

func TestInstallShowsNoForeignSkillToClaude(t *testing.T) {
	it := newInstallTest(t)
	it.mkdir(".claude")
	it.writeFile(filepath.Join(it.home, skillFile), "mine\n", 0o644)
	it.ok("install")
	if it.exists(skillLink) {
		t.Error(it.snapshot())
	}
}

// The guide is a help: not being able to write it stops nothing.
func TestInstallGoesOnWithoutTheGuide(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root writes everywhere")
	}
	it := newInstallTest(t)
	it.mkdir(".agents")
	if err := os.Chmod(filepath.Join(it.home, ".agents"), 0o500); err != nil {
		t.Fatal(err)
	}
	r := it.ok("install")
	contains(t, r.errOut, "the guide for agents is not complete")
	if !it.exists(".local/bin/agent-peace") {
		t.Errorf("%+v", r)
	}
}

// A relative link that another installer made, while Claude Code is told to use another folder.
func TestUninstallFindsTheOtherLinks(t *testing.T) {
	it := newInstallTest(t)
	it.mkdir(".claude/skills")
	it.ok("install")
	link := filepath.Join(it.home, skillLink)
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../.agents/skills/agent-peace", link); err != nil {
		t.Fatal(err)
	}
	it.env["CLAUDE_CONFIG_DIR"] = filepath.Join(it.home, "elsewhere")
	it.ok("uninstall")
	if it.exists(skillLink) || it.exists(skillFile) {
		t.Error(it.snapshot())
	}
}

// Claude Code may be told to use its usual folder; and our own link may point to
// a guide that is gone.
func TestSkillInTheUsualFolderByName(t *testing.T) {
	it := newInstallTest(t)
	it.mkdir(".claude")
	it.env["CLAUDE_CONFIG_DIR"] = filepath.Join(it.home, ".claude")
	it.ok("install")
	if err := os.RemoveAll(filepath.Join(it.home, ".agents")); err != nil {
		t.Fatal(err)
	}
	if r := it.ok("install"); strings.Contains(r.out, "left as it is") || !it.exists(skillLink+"/SKILL.md") {
		t.Errorf("%+v", r)
	}
	if r := it.ok("uninstall"); r.errOut != "" || it.exists(skillLink) || it.exists(skillFile) {
		t.Errorf("%+v", r)
	}
}
