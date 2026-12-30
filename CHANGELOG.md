# Changelog

## 0.5.0 (2026-12-29)

- One line installs it, without Go: `curl -fsSL https://raw.githubusercontent.com/Jaed69/agent-peace/main/install.sh | sh`.
  Every release now carries the program for x86-64 and ARM, with checksums.
- `install` leaves a guide (a skill) for agents: Codex, pi, Gentle Shell, OpenCode and Gemini CLI read it from
  `~/.agents/skills`, Claude Code through a link. `uninstall` takes it away.
- It installs also without pi or Gentle Shell: only the turns need one of them.
- `install` ends with what to try first and says if `~/.local/bin` is not in the `PATH`.
- In the repository, the program moved to `internal/app`. `go install github.com/Jaed69/agent-peace@latest` is the same.

## 0.4.0 (2026-12-29)

New commands to evaluate tools. They run only when you call them, whether agent-peace is on or off.

- `choose "what you need"`: before building or installing, what this machine has, what already exists here, what was
  measured, earlier decisions whose versions changed, and the questions to answer.
- `measure -- COMMAND`: time, CPU, memory and disk writes, against the last time. `--seconds N` for programs that stay
  on, with what they take at rest.
- `compare "A" "B"`: the same task with several tools, in turns; it names a winner only when the difference is clear.
- `checkup`: what this chat wastes, with `--all` the whole machine and its containers, and with `--time` where the
  agents' time went in 7 days.
- A heavy command inside `measure` or `compare` asks for its turn like any other.
- [How to choose](docs/choosing.md): the method, and languages, Node, Bun, Vite and Docker measured on one laptop.
- After updating, run `agent-peace install` again; `/agent-peace choose` and `/agent-peace checkup` work in chats
  opened after that.

## 0.3.0 (2026-12-29)

- Many more heavy commands are recognised: `go test` of the folder itself, of `./pkg/...` or with `-race`,
  `cargo check|clippy|bench|install|nextest`, whole suites of `vitest`, `jest` and `node --test`,
  `vite|next|nuxt|astro build`, `npm run build:*`, `make`, encoding with `ffmpeg`, `whisper`, and anything run
  through `systemd-inhibit`. On two weeks of real commands of one user (3,892) it went from 258 to over 300, and
  lost none.
- pi's `monitor` tool is checked too.
- The memory ceiling leaves room for a desktop that takes more than the reserve.
- After updating, run `agent-peace install` again and restart the open chats.

## 0.2.0 (2026-12-29)

- `agent-peace report` (and `/agent-peace report`) writes one text file to share: the machine, how many calls
  went through at once, after waiting or not at all, and why, how long answers took and how often the tool
  failed. Nothing is sent.
- To feed it, calls of agents are now counted where agent-peace is on: numbers only, in
  `~/.local/state/agent-peace/`, removed by `uninstall`.
- After updating, run `agent-peace install` again. Chats that were already open are counted once restarted.

## 0.1.0 (2026-12-29)

First public release.

- Holds subagents and heavy commands of pi and Gentle Shell until the machine can take them.
- Off until turned on for a chat, a project or everything; `/agent-peace` does the same inside a chat.
- With everything on: a memory ceiling and CPU weight for the agents, `max_concurrency`, and learning what
  heavy commands take.
- Heavy commands wait in order, and chats share the subagent places.
- `install`, `uninstall` with `--dry-run`, giving back what was changed.
- Optional script to put Docker containers under a memory ceiling.
