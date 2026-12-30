package app

// The guide for agents (a skill). Most agents read ~/.agents/skills; Claude Code
// reads only its own folder, which gets a link to the same guide.

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"github.com/Jaed69/agent-peace/skills"
)

const skillMarker = "<!-- agent-peace: "

func isSkill(data []byte) bool { return bytes.Contains(data, []byte(skillMarker)) }

// skillPlaces are the folder of the guide and where Claude Code would look for
// it: the folder it is told to use, and the usual one.
func skillPlaces() (dir string, links []string) {
	home, _ := os.UserHomeDir()
	links = []string{filepath.Join(home, ".claude/skills/agent-peace")}
	if other := os.Getenv("CLAUDE_CONFIG_DIR"); other != "" && !sameFolder(other, filepath.Join(home, ".claude")) {
		links = append([]string{filepath.Join(other, "skills/agent-peace")}, links...)
	}
	return filepath.Join(home, ".agents/skills/agent-peace"), links
}

// sameFolder also tells a link of the user that makes both places one.
func sameFolder(a, b string) bool {
	first, err1 := os.Stat(a)
	second, err2 := os.Stat(b)
	return err1 == nil && err2 == nil && os.SameFile(first, second)
}

// skillSteps write the guide. What someone else put there stays.
func skillSteps(out io.Writer) (steps []step) {
	dir, links := skillPlaces()
	file := filepath.Join(dir, "SKILL.md")
	if err := foreign(file, isSkill); err != nil {
		fmt.Fprintf(out, "%s was left as it is: agent-peace did not write it.\n", file)
		return nil // nor is it shown to Claude Code
	}
	steps = put(file, skills.AgentPeace, 0o644)
	link := links[0]
	claude := filepath.Dir(filepath.Dir(link))
	if info, err := os.Stat(claude); err != nil || !info.IsDir() || sameFolder(link, dir) {
		return steps
	}
	if _, err := os.Lstat(link); !errors.Is(err, fs.ErrNotExist) {
		if target, err := os.Readlink(link); err != nil || target != dir { // ours works again with the guide
			fmt.Fprintf(out, "%s was left as it is: agent-peace did not write it.\n", link)
		}
		return steps
	}
	return append(steps, step{"link " + link + " to " + dir, func() error {
		if sameFolder(link, dir) { // the folders just made turned out to be one
			return nil
		}
		if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
			return err
		}
		return os.Symlink(dir, link)
	}})
}

// writeSkill carries the steps out. The guide is a help: if it cannot be written,
// it is said and the install goes on.
func writeSkill(steps []step, dryRun bool, out, errOut io.Writer) {
	if carryOut(steps, dryRun, out, errOut) != 0 {
		fmt.Fprintln(errOut, "agent-peace: the guide for agents is not complete; everything else is installed.")
	}
}

// skillRemoval takes away only what skillSteps wrote. The folders around it stay:
// they may be the user's.
func skillRemoval() (steps []step) {
	dir, links := skillPlaces()
	file := filepath.Join(dir, "SKILL.md")
	guide := ours(file, isSkill)
	for _, link := range links {
		if sameFolder(filepath.Dir(link), filepath.Dir(dir)) {
			continue // it is the guide itself
		}
		target, err := os.Readlink(link)
		if err == nil && (target == dir || guide && sameFolder(link, dir)) {
			steps = append(steps, remove(link))
		}
	}
	if guide {
		steps = append(steps, step{"remove " + file, func() error {
			err := os.Remove(file)
			_ = syscall.Rmdir(dir) // only if empty, and never a link
			return err
		}})
	}
	return steps
}
