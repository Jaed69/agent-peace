package main

// Where aforo is on. It is off until the user says where: a chat, a project or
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
	Todos    bool     `json:"todos,omitempty"`
	Chats    []string `json:"chats,omitempty"`    // see chatKey
	Projects []string `json:"projects,omitempty"` // real paths: the folder and below
}

func switchesPath() string {
	return filepath.Join(xdgDir("XDG_STATE_HOME", ".local/state"), "aforo/on.json")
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
		return switches{}, fmt.Errorf("no puedo leer %s (%w); corrígelo o bórralo", switchesPath(), err)
	}
	return on, nil
}

func (s switches) write() error {
	if !s.Todos && len(s.Chats) == 0 && len(s.Projects) == 0 {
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

// toggle is `aforo activar` and `aforo apagar`.
func toggle(activate bool, opts options, out, errOut io.Writer) int {
	fail := func(err error) int {
		fmt.Fprintln(errOut, "aforo:", err)
		return 1
	}
	if activate {
		record, err := readRecord(locate().record)
		if err != nil {
			return fail(err)
		}
		if len(record.AgentHomes) == 0 {
			return fail(errors.New("no está instalado; primero: aforo instalar"))
		}
	}
	cfg := loadConfig(errOut)
	switch {
	case opts.flags["--todos"]:
		if activate {
			return activateEverything(cfg, out, errOut)
		}
		return deactivateEverything(cfg, out, errOut)
	case opts.flags["--proyecto"]:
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
			fmt.Fprintf(out, "aforo encendido en el proyecto %s (esa carpeta y lo de dentro). Se recuerda hasta: aforo apagar --proyecto\n", dir)
			return 0
		}
		if !was && len(others) > 0 {
			return fail(fmt.Errorf("esta carpeta está encendida por el proyecto %s; para apagarlo, corre allí: aforo apagar --proyecto", others[0]))
		}
		fmt.Fprintf(out, "aforo apagado en el proyecto %s.\n", dir)
	default:
		chat := currentChat(opts.asker.chat, cfg.ProcessNames)
		if chat == "" {
			return fail(errors.New("aquí no hay ningún chat de pi. Dentro de un chat escribe /aforo activar (o apagar); " +
				"o di dónde: --proyecto (esta carpeta) o --todos (todo)"))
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
			fmt.Fprintln(out, "aforo encendido en este chat y sus subagentes. Se olvida al cerrarlo; antes: aforo apagar")
			return 0
		}
		fmt.Fprintln(out, "aforo apagado para este chat.")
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
	if on.Todos {
		why = append(why, "todo (aforo apagar --todos)")
	}
	if chat := currentChat(from, cfg.ProcessNames); chat != "" && slices.Contains(on.Chats, chat) {
		why = append(why, "este chat (aforo apagar)")
	}
	if dir, err := realFolder(); err == nil {
		for _, project := range on.covering(dir) {
			why = append(why, "el proyecto "+project+" (aforo apagar --proyecto allí)")
		}
	}
	if len(why) > 0 {
		fmt.Fprintf(out, "Aquí sigue encendido por: %s. Apágalo solo si el usuario lo pide.\n", strings.Join(why, ", "))
	}
}

// onReport is where aforo is on, for `aforo estado`.
type onReport struct {
	Todos    bool     `json:"todos"`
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
	return onReport{on.Todos, slices.Contains(chats, chat), len(chats), append([]string{}, liveProjects(on.Projects)...)}, err
}

func (o onReport) text() string {
	var where []string
	if o.Todos {
		where = append(where, "todo (--todos)")
	}
	others := o.Chats
	if o.ThisChat {
		where, others = append(where, "este chat"), others-1
	}
	if others > 0 {
		where = append(where, fmt.Sprintf("%d chat(s) más", others))
	}
	for _, project := range o.Projects {
		where = append(where, "proyecto "+project)
	}
	if len(where) == 0 {
		return "Apagado: no frena nada. Para encenderlo: aforo activar (este chat), --proyecto o --todos"
	}
	return "Encendido en: " + strings.Join(where, " · ")
}
