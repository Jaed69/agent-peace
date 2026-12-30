# Trust: what it touches and what could go wrong

agent-peace runs as your user. Only the optional Docker script needs root, and you run it yourself. No security
company has audited it.

## What it writes

| When | What |
|---|---|
| `install` | `~/.local/bin/agent-peace`, the guide for agents in `~/.agents/skills/agent-peace/` with a link in `~/.claude/skills/` if Claude Code is there, `<agent home>/extensions/agent-peace.ts` if pi or Gentle Shell is there, `~/.local/state/agent-peace/install.json` |
| `on` (chat or project) | `~/.local/state/agent-peace/on.json` |
| `on --all` | also `~/.config/systemd/user/agent-peace.service` (enabled and started), `max_concurrency` in `<agent home>/subagents.json` (the old value is recorded), and `MemoryHigh` and `CPUWeight` of your agents' unit, set with `systemctl --user set-property --runtime`, so a reboot drops them |
| While it is used | `$XDG_RUNTIME_DIR/agent-peace/`: approvals, the queue, the limits to give back. It lives in memory. |
| While it is on | `~/.local/state/agent-peace/counts.json` and `failures.json`: how many calls of agents went through, waited or were refused (by a fixed code), how long they took and how often the tool failed. Numbers and days only, under 5 KB, readable only by you |
| `report` | `~/agent-peace-report.txt`, readable only by you. It replaces only an earlier report. |
| While on `--all` | `~/.local/state/agent-peace/history.jsonl`: what heavy commands took, at most 500 lines, readable only by you |
| `measure`, `compare` | `~/.local/state/agent-peace/measures.json`: the program and subcommand (or the name you give), numbers, and fingerprints of the folder and of the command. At most 200 lines, readable only by you |
| Docker script (`sudo`) | `/etc/docker/daemon.json` (with a backup) and `/etc/systemd/system/agent_peace_docker.slice` |

`install` also removes what an earlier version of this tool, under its first name, left behind, after giving
back what that version had changed.

## What it reads

`/proc` (process names, command lines and memory, to see what is running), `/sys` and cgroup files (memory,
CPU, temperature, battery), its own files, `subagents.json` and, for `report`, `/etc/os-release`. It never opens credential files such as
`auth.json`. Command lines are read to recognise heavy jobs and are not stored: the history keeps the program
and subcommand (for example `cargo build`) and a fingerprint of the folder.

The commands that evaluate tools read more, only when you call them:

- `choose`: the versions of some known programs, the names of the commands in your `PATH`, the name and
  description of your skills, and your notes in `~/.config/agent-peace/decisions/`, which it never writes.
- `checkup`: the memory and CPU of processes; with `--all`, also `docker ps`, `docker inspect` (name, memory limit,
  health check and start time) and `docker system df`. It shows names and numbers, never arguments.
- `checkup --time`: the session logs of your agent, for times, tool names and the kind of each command. It shows
  totals and program names, never messages or commands, and keeps nothing.

`measure` and `compare` run the commands you give them, as you, with nothing held back.

## Network

`install.sh` downloads the program and its checksums from the release on GitHub, and installs nothing if they do not match.
The checksum tells a damaged download, not a stolen GitHub account: to trust only the code, build it with
`go install`. After that, none. The program imports no networking code and sends nothing anywhere. `report` only writes a file; sharing it
is up to you.

## What could break

- **A call is refused when it could have run.** The agent waits up to 20 seconds and is told why. Turn it off
  with `agent-peace off` and the same scope.
- **The memory ceiling slows your agents** (`--all` only). `MemoryHigh` makes them swap instead of growing.
  `agent-peace off --all` gives back what the unit had.
- **It may not protect you.** It fails open: if something in it breaks, calls go through unchecked. Commands it
  does not recognise are not checked at all.
- **A change in pi** (tool names, extension API or process names) can make it stop holding anything.

## Removing it

`agent-peace uninstall` turns everything off, gives back `max_concurrency` (unless you changed it since) and
the unit's limits, and removes the service, the extension, the guide for agents, the program, the switch, the history, the counts and the measures. If a step
fails, the program and its record stay so that you can run it again.

It leaves your `~/.config/agent-peace/` (settings and decisions), any report you made, the temporary files in the runtime folder, and the copy that
`go install` put in Go's bin folder. It does not undo the Docker script: run it with `--remove`.
