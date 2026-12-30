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

// skillPlaces are the folder of the guide and Claude Code's place for it, empty
// if Claude Code is not here.
func skillPlaces() (dir, link string) {
	home, _ := os.UserHomeDir()
	dir = filepath.Join(home, ".agents/skills/agent-peace")
	claude := xdgDir("CLAUDE_CONFIG_DIR", ".claude")
	if info, err := os.Stat(claude); err == nil && info.IsDir() {
		link = filepath.Join(claude, "skills/agent-peace")
	}
	return dir, link
}

// sameFolder also tells a link of the user that makes both places one.
func sameFolder(a, b string) bool {
	first, err1 := os.Stat(a)
	second, err2 := os.Stat(b)
	return err1 == nil && err2 == nil && os.SameFile(first, second)
}

// skillSteps write the guide. What someone else put there stays: the guide is a
// help, and its absence stops nothing.
func skillSteps(out io.Writer) (steps []step) {
	dir, link := skillPlaces()
	file := filepath.Join(dir, "SKILL.md")
	if err := foreign(file, isSkill); err != nil {
		fmt.Fprintf(out, "%s was left as it is: agent-peace did not write it.\n", file)
	} else {
		steps = put(file, skills.AgentPeace, 0o644)
	}
	if link == "" || sameFolder(link, dir) || sameFolder(filepath.Dir(link), filepath.Dir(dir)) {
		return steps
	}
	if _, err := os.Lstat(link); !errors.Is(err, fs.ErrNotExist) {
		if target, err := os.Readlink(link); err != nil || target != dir {
			fmt.Fprintf(out, "%s was left as it is: agent-peace did not write it.\n", link)
		}
		return steps
	}
	return append(steps, step{"link " + link + " to " + dir, func() error {
		if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
			return err
		}
		return os.Symlink(dir, link)
	}})
}

// skillRemoval takes away only what skillSteps wrote.
func skillRemoval() (steps []step) {
	dir, link := skillPlaces()
	if target, err := os.Readlink(link); err == nil && target == dir {
		steps = append(steps, step{"remove " + link, func() error {
			err := os.Remove(link)
			_ = syscall.Rmdir(filepath.Dir(link)) // only an empty folder, never a link
			return err
		}})
	}
	if file := filepath.Join(dir, "SKILL.md"); ours(file, isSkill) {
		steps = append(steps, step{"remove " + file, func() error {
			err := os.Remove(file)
			for _, folder := range []string{dir, filepath.Dir(dir), filepath.Dir(filepath.Dir(dir))} {
				if syscall.Rmdir(folder) != nil { // only an empty folder, never a link
					break
				}
			}
			return err
		}})
	}
	return steps
}
