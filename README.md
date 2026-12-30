# agent-peace

**Keeps many coding agents from freezing your laptop, and helps them choose light tools with facts instead of habit.**

[Español](README.es.md)

| | What it does | Works with |
|---|---|---|
| **Choose** | Measures and compares tools on your computer: Docker or not, Node or Bun, Go or Python, whatever you can run | Any agent, or you |
| **Check** | Finds what is wasted: repeated MCP servers, busy processes, containers without limits | Any agent, or you |
| **Turns** | Decides when another subagent or heavy command may start | pi and Gentle Shell |

Linux only. No root, no network use of its own, no telemetry.

## Install

```sh
curl -fsSL https://raw.githubusercontent.com/Jaed69/agent-peace/main/install.sh | sh
```

It downloads one file, checks it and puts it in `~/.local/bin`. It also leaves a guide for your agents, so the ones you
open from then on know when to use it. Nothing else changes until you ask. Run the same line to update.

<details>
<summary>Other ways, and seeing first what it would do</summary>

```sh
# only show the changes
curl -fsSL https://raw.githubusercontent.com/Jaed69/agent-peace/main/install.sh | sh -s -- --dry-run

# with Go 1.23 or newer
go install github.com/Jaed69/agent-peace@latest && "$(go env GOPATH)/bin/agent-peace" install

# only the guide for agents, if you already have the program
npx skills add Jaed69/agent-peace
```

Read [what it writes and what could go wrong](docs/trust.md) and [what has been checked](docs/status.md). It is a
personal project, shared as it is, with no guaranteed support.

</details>

## First steps

Ask your agent, in your own words:

> Use agent-peace to decide whether this should run in Docker.
>
> What is wasting memory on this computer? Check it with agent-peace.

Or type it yourself:

```sh
agent-peace checkup --all                       # what this computer wastes now
agent-peace compare "node job.js" "bun job.js"  # which one costs less here
agent-peace choose "resize images"              # before building or installing
```

## For your agents

`install` leaves [one guide](skills/agent-peace/SKILL.md) where agents look for them:

| Agent | Where |
|---|---|
| Codex, pi, Gentle Shell, OpenCode, Gemini CLI | `~/.agents/skills/agent-peace/` |
| Claude Code | a link in `~/.claude/skills/` |

It tells them to compare before building, to explain the choice with its numbers, and to turn the control of turns on
only when you say so. Any other agent can use it too: tell it to run `agent-peace help`.

## Choose light tools

These commands run only when someone calls them, whether the turns are on or off, and work with any agent or none.

| Command | What for |
|---|---|
| `agent-peace choose "resize images"` | Before building or installing: what this machine has, what already exists here, what was measured, earlier decisions, and the questions to answer first |
| `agent-peace measure -- npm run build` | Time, CPU, memory and disk of one command, against the last time |
| `agent-peace compare "node job.js" "bun job.js"` | The same task with several tools: 5 runs of each, in turns |
| `agent-peace checkup` | What this chat wastes: repeated MCP servers, processes that never rest. `--all` for the whole machine and its containers, `--time` for where the agents' time went |

`compare` works for anything you can type: a language, a bundler, a container against the same program without
one. For a server or anything else that stays on, add `--seconds 20` to see what it takes at rest. `measure` and
`compare` really run your commands, `compare` several times: do not give them one that publishes or deletes.

[How to choose](docs/choosing.md) has the method and what was measured on one laptop: languages, Node or Bun,
Vite or Bun, with Docker or without.

## Keep the laptop from freezing

Ask a few agents for work at once and each one launches subagents, test suites and builds. None of them knows what the
others are doing, so memory runs out and the desktop stops answering. With turns on, agent-peace looks at the machine
right before each launch and lets it through, or makes it wait.

This part needs [pi](https://github.com/earendil-works/pi) or
[Gentle Shell](https://github.com/Gentleman-Programming/gentle-shell), systemd and cgroup v2, and is **off until you
turn it on**.

```console
$ agent-peace status
agent-peace: what this machine can take now
On for: project /home/you/shop
Machine: 14.9 GB of RAM, 16 cores
Reserved for the system: 3.7 GB
Free memory: 4.9 GB + 1.8 GB from zram = 6.7 GB effective
...
Subagents: 3 running, 0 about to start, limit 6 (at most 8) → one more fits
  Why: there is room
  Each subagent counts as 1.0 GB
Heavy commands: 0 running, 0 about to start, at most 4 → another may start
  Why: there is a turn
```

In a chat, type `/agent-peace on`. From a terminal, say where:

```sh
agent-peace on --project   # this folder and below, remembered
agent-peace on --all       # everything
agent-peace status         # where it is on, and what the machine can take
```

| Scope | How | What it does |
|---|---|---|
| This chat | `/agent-peace on` | Holds the calls of this chat and its subagents. Forgotten when the chat closes. |
| This project | `on --project` | Holds the calls of chats working in that folder or below. |
| Everything | `on --all` | Holds every chat, and also manages shared settings (below). |

Whatever the scope, the counts look at the whole machine, because the limits belong to it. Chats outside the
scope are never held or changed.

Only `--all` touches what every chat shares: a user service that sets a memory ceiling (`MemoryHigh`) and CPU
weight on the unit your agents run in, `max_concurrency` in `subagents.json`, and the record of what your heavy
commands really take.

### What it holds

- **Subagents**: one more starts if the free memory left after a reserve for the system fits it, and the
  machine is not under pressure, hot or low on battery.
- **Heavy commands** (test suites, builds, `docker build`): they take turns. A second one starts when the
  running ones leave enough memory and cores for it.

A held call waits up to 20 seconds. Then the agent gets a refusal it can act on, such as:

```
agent-peace: No turn for another heavy command now (1 running or about to start): a heavy job is 4 s old;
what it takes is unknown until 10 s. Continue with other work and retry when a running one ends; never work
around it.
```

The rules and numbers are in [how it works](docs/how-it-works.md).

## What it never does

- It never kills or pauses your processes. It decides only whether something new may start. (With `--all`,
  the memory ceiling can make the agents slower.)
- It never stops your work because of its own failure: if it is missing, broken or slow, the call goes through.
- No network, no telemetry. It does not store commands or their arguments.

## Report a problem

```sh
agent-peace report           # or /agent-peace report in a chat
```

It writes `~/agent-peace-report.txt` and sends nothing. The file has your system, memory and cores, and how
many calls went through, waited or were refused, and why; no names, commands or folders. Read it, then paste it
into a [new issue](https://github.com/Jaed69/agent-peace/issues/new?template=report.md). Issues are public.

## Undo

```sh
agent-peace off              # or: off --project, off --all
agent-peace uninstall        # turns everything off and gives back what it changed
```

`uninstall --dry-run` shows what it would do. Your optional settings in `~/.config/agent-peace/` stay, and so
does the copy `go install` left in Go's bin folder.

## More

- [How it works](docs/how-it-works.md) · [Settings](docs/configuration.md) · [Trust](docs/trust.md)
- [Status, measured costs and limits](docs/status.md) · [Changelog](CHANGELOG.md)
- [Contributing](CONTRIBUTING.md) · [Security](SECURITY.md) · [MIT license](LICENSE)
