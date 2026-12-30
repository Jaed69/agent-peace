# Changelog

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
