# Changelog

## 0.1.0 (2026-12-29)

First public release.

- Holds subagents and heavy commands of pi and Gentle Shell until the machine can take them.
- Off until turned on for a chat, a project or everything; `/agent-peace` does the same inside a chat.
- With everything on: a memory ceiling and CPU weight for the agents, `max_concurrency`, and learning what
  heavy commands take.
- Heavy commands wait in order, and chats share the subagent places.
- `install`, `uninstall` with `--dry-run`, giving back what was changed.
- Optional script to put Docker containers under a memory ceiling.
