---
name: agent-peace
description: "Trigger: choose a language, runtime, framework, bundler, container or tool; before writing a new script, service or tool; compare tools (Docker or not, Node or Bun, Go or Python); measure time, CPU or memory of a command; find what wastes memory or CPU; the computer is slow; a call was refused with 'agent-peace: No turn'. Facts and measurements of this computer instead of habit."
license: MIT
---

<!-- agent-peace: written by `agent-peace install`, which replaces changes made here -->

# agent-peace

A local program that measures tools on this computer and gives turns to heavy commands. It sends nothing anywhere.
If the shell does not find `agent-peace`, use `~/.local/bin/agent-peace`.

## Before building or installing something

Do it for a new tool, script, service or dependency that will stay. Skip it for small fixes, throwaway scripts and
whatever the project has already decided.

1. `agent-peace choose "what is needed"` (words in English find more). It prints what this computer has, similar tools
   already here, earlier measurements and decisions, and the questions to answer.
2. Prefer, in this order: what is already here, a setting of the system, a program that exists, a new one. In an
   existing project its own language wins.
3. If two options remain, write the same small task for each and run `agent-peace compare "COMMAND A" "COMMAND B"`. For
   something that stays on, add `--seconds 20`. Compare only things that replace each other.
4. Tell the user the choice and why in two or three lines, with the numbers and what is lost.
5. For a choice that will last, keep a short file in the decisions folder that `choose` prints, with a line such as
   `Versions: go 1.27.5, node 26.15.1`.

## Commands

| Command | Use |
|---|---|
| `agent-peace choose "NEED"` | Facts and questions before building |
| `agent-peace measure [--runs N] [--seconds N] -- COMMAND` | Time, CPU, memory and disk writes, against the last time |
| `agent-peace compare [--runs N] [--seconds N] "A" "B"` | The same task with several tools, 5 runs of each |
| `agent-peace checkup [--all]` | What this chat wastes; `--all`, the whole computer and its containers |
| `agent-peace checkup --time [--all]` | Where the agents' time went in 7 days, by this folder or all |
| `agent-peace status` | What the computer can take now |

`measure`, `compare` and `checkup` accept `--json`.

## Rules

- `measure` and `compare` really run the command, `compare` several times. Never give them one that publishes, deletes,
  pays, sends or migrates data.
- Report ties as ties. If it says the machine was busy, repeat before concluding.
- `checkup` changes nothing. Tell the user what it found; stop, delete or change something only if they ask.
- Without being asked, use the narrow scope: this chat or this folder. `--all` looks at everything on the computer.
- Turn the control of turns on or off only when the user asks, and only where they said: `agent-peace on` (this chat),
  `--project` (this folder), `--all` (everything); the same with `off`.

## "No turn" and "no room"

If a call is refused with `agent-peace: ...`, the computer is full, nothing is broken. Go on with other work and try
again when a running job ends. Never go around it with another shell, a renamed command or by turning it off.
