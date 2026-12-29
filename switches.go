package main

// Where agent-peace is on. It is off until the user says where: a chat, a project or
// everything. The extension reads the same file before doing anything, so that
// a chat where it is off starts no process. No file means off everywhere.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

type switches struct {
	All      bool     `json:"all,omitempty"`
	Chats    []string `json:"chats,omitempty"`    // see chatKey
	Projects []string `json:"projects,omitempty"` // real paths: the folder and below
}

func switchesPath() string {
	return filepath.Join(xdgDir("XDG_STATE_HOME", ".local/state"), "agent-peace/on.json")
}

// readSwitches is all off without a file. One that cannot be read or is damaged
// is an error: the extension takes it as off, and it must not be overwritten.
func readSwitches() (on switches, err error) {
	data, err := os.ReadFile(switchesPath())
	if errors.Is(err, fs.ErrNotExist) {
		return on, nil
	}
	if err == nil {
		err = json.Unmarshal(data, &on)
	}
	if err != nil {
		return switches{}, fmt.Errorf("cannot read %s (%w); fix or delete it", switchesPath(), err)
	}
	return on, nil
}

func (s switches) write() error {
	if !s.All && len(s.Chats) == 0 && len(s.Projects) == 0 {
		if err := os.Remove(switchesPath()); !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(switchesPath()), 0o700); err != nil {
		return err
	}
	return writeAtomic(switchesPath(), data, 0o600)
}

// chatKey identifies a chat by its process and when it started, so that another
// one that gets the same id later does not inherit it. "" if there is none.
func (r *reader) chatKey(pid int) string {
	p := r.process(pid)
	if p == nil {
		return ""
	}
	return fmt.Sprintf("%d:%d:%s", pid, p.start, r.text("proc/sys/kernel/random/boot_id"))
}

// liveChats drops the chats that have ended.
func (r *reader) liveChats(chats []string) []string {
	return slices.DeleteFunc(chats, func(key string) bool {
		pid, _, _ := strings.Cut(key, ":")
		number, err := strconv.Atoi(pid)
		return err != nil || r.chatKey(number) != key
	})
}

// liveProjects drops the folders that are gone: nobody could enter one to turn
// it off.
func liveProjects(projects []string) []string {
	return slices.DeleteFunc(projects, func(dir string) bool {
		_, err := os.Stat(dir)
		return errors.Is(err, fs.ErrNotExist)
	})
}

// changeSwitches changes them while nobody else does, forgetting ended chats and
// deleted folders.
func changeSwitches(change func(*switches)) error {
	var failed error
	err := withLedger(func(*ledger) { // the lock of the approvals
		on, err := readSwitches()
		if err != nil {
			failed = err
			return
		}
		change(&on)
		on.Chats = newReader().liveChats(on.Chats)
		on.Projects = liveProjects(on.Projects)
		failed = on.write()
	})
	return errors.Join(err, failed)
}

// realFolder is where the command runs, without symlinks.
func realFolder() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(dir)
}

// covering are the projects that hold dir.
func (s switches) covering(dir string) []string {
	var found []string
	for _, project := range s.Projects {
		rel, err := filepath.Rel(project, dir)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, "../") {
			found = append(found, project)
		}
	}
	return found
}

// currentChat is the chat the command runs in: the topmost agent above it, or
// above from if the extension says who asks. "" outside any.
func currentChat(from int, names []string) string {
	if from == 0 {
		from = os.Getppid()
	}
	r := newReader()
	return r.chatKey(r.processes().chatOf(from, names))
}

// toggle is `agent-peace on` and `agent-peace off`.
func toggle(activate bool, opts options, out, errOut io.Writer) int {
	fail := func(err error) int {
		fmt.Fprintln(errOut, "agent-peace:", err)
		return 1
	}
	if activate {
		record, err := readRecord(locate().record)
		if err != nil {
			return fail(err)
		}
		if len(record.AgentHomes) == 0 {
			return fail(errors.New("not installed; first: agent-peace install"))
		}
	}
	cfg := loadConfig(errOut)
	switch {
	case opts.flags["--all"]:
		if activate {
			return activateEverything(cfg, out, errOut)
		}
		return deactivateEverything(cfg, out, errOut)
	case opts.flags["--project"]:
		dir, err := realFolder()
		if err != nil {
			return fail(err)
		}
		var others []string // projects that hold this folder
		was := false
		err = changeSwitches(func(on *switches) {
			was = slices.Contains(on.Projects, dir)
			on.Projects = slices.DeleteFunc(on.Projects, func(p string) bool { return p == dir })
			if activate {
				on.Projects = append(on.Projects, dir)
			}
			others = on.covering(dir)
		})
		if err != nil {
			return fail(err)
		}
		if activate {
			fmt.Fprintf(out, "agent-peace is on for the project %s (that folder and below). Remembered until: agent-peace off --project\n", dir)
			return 0
		}
		if !was && len(others) > 0 {
			return fail(fmt.Errorf("this folder is on through the project %s; to turn it off, run there: agent-peace off --project", others[0]))
		}
		fmt.Fprintf(out, "agent-peace is off for the project %s.\n", dir)
	default:
		chat := currentChat(opts.asker.chat, cfg.ProcessNames)
		if chat == "" {
			return fail(errors.New("no pi chat here. Inside a chat type /agent-peace on (or off); " +
				"or say where: --project (this folder) or --all (everything)"))
		}
		if err := changeSwitches(func(on *switches) {
			on.Chats = slices.DeleteFunc(on.Chats, func(key string) bool { return key == chat })
			if activate {
				on.Chats = append(on.Chats, chat)
			}
		}); err != nil {
			return fail(err)
		}
		if activate {
			fmt.Fprintln(out, "agent-peace is on for this chat and its subagents. Forgotten when the chat closes; before that: agent-peace off")
			return 0
		}
		fmt.Fprintln(out, "agent-peace is off for this chat.")
	}
	sayStillOn(out, opts.asker.chat, cfg)
	return 0
}

// sayStillOn tells what other switch keeps this chat or folder held.
func sayStillOn(out io.Writer, from int, cfg config) {
	on, err := readSwitches()
	if err != nil {
		return
	}
	var why []string
	if on.All {
		why = append(why, "everything (agent-peace off --all)")
	}
	if chat := currentChat(from, cfg.ProcessNames); chat != "" && slices.Contains(on.Chats, chat) {
		why = append(why, "this chat (agent-peace off)")
	}
	if dir, err := realFolder(); err == nil {
		for _, project := range on.covering(dir) {
			why = append(why, "the project "+project+" (agent-peace off --project there)")
		}
	}
	if len(why) > 0 {
		fmt.Fprintf(out, "Still on here through: %s. Turn it off only if the user asks.\n", strings.Join(why, ", "))
	}
}

// onReport is where agent-peace is on, for `agent-peace status`.
type onReport struct {
	All      bool     `json:"all"`
	ThisChat bool     `json:"this_chat"`
	Chats    int      `json:"chats"` // including this one
	Projects []string `json:"projects"`
}

func (r *reader) whereOn(from int, cfg config) (onReport, error) {
	on, err := readSwitches()
	chats := r.liveChats(on.Chats)
	chat := ""
	if len(chats) > 0 {
		chat = currentChat(from, cfg.ProcessNames)
	}
	return onReport{on.All, slices.Contains(chats, chat), len(chats), append([]string{}, liveProjects(on.Projects)...)}, err
}

func (o onReport) text() string {
	var where []string
	if o.All {
		where = append(where, "everything (--all)")
	}
	others := o.Chats
	if o.ThisChat {
		where, others = append(where, "this chat"), others-1
	}
	if others > 0 {
		where = append(where, fmt.Sprintf("%d more chat(s)", others))
	}
	for _, project := range o.Projects {
		where = append(where, "project "+project)
	}
	if len(where) == 0 {
		return "Off: nothing is held. To turn it on: agent-peace on (this chat), --project or --all"
	}
	return "On for: " + strings.Join(where, " · ")
}
