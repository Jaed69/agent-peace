package main

// Who waits. A heavy command that was refused keeps its place while its call
// asks again, so that they start in order; a subagent's chat is noted, so that
// a chat which has its share leaves the next free place to one that waits. A
// place lasts only while its owner keeps asking.

import (
	"fmt"
	"slices"
)

const ticketSeconds = 10.0 // the extension asks again every 5 s

type ticket struct {
	ID   string  `json:"id"`
	Chat int     `json:"chat,omitempty"`
	Seen float64 `json:"seen"`
}

// arrive drops the places whose owner stopped asking and says how many wait
// ahead of this caller. A new one goes last; one without an id is behind
// everybody and takes no place.
func (b *book) arrive(id string, chat int, now float64) (ahead int) {
	b.Queue = slices.DeleteFunc(b.Queue, func(t ticket) bool {
		return now-t.Seen > ticketSeconds || t.Seen > now+1 // the second: from another boot
	})
	if id == "" {
		return len(b.Queue)
	}
	i := slices.IndexFunc(b.Queue, func(t ticket) bool { return t.ID == id })
	if i < 0 {
		i = len(b.Queue)
		b.Queue = append(b.Queue, ticket{ID: id})
	}
	b.Queue[i].Chat, b.Queue[i].Seen = chat, now
	return i
}

func (b *book) leave(id string) {
	b.Queue = slices.DeleteFunc(b.Queue, func(t ticket) bool { return t.ID == id })
}

// chatOf is the chat a process belongs to: the topmost agent at or above it, or
// 0 if there is none.
func (t processTable) chatOf(pid int, names []string) int {
	chat, seen := 0, map[int]bool{}
	for p := t[pid]; p != nil && !seen[p.pid]; p = t[p.ppid] {
		if isAgent(p, names) {
			chat = p.pid
		}
		seen[p.pid] = true
	}
	return chat
}

// yields says why chat must leave a free place to another: it has its share of
// the limit and a chat with less than a share is waiting. has counts the
// subagents of each chat, running or approved. Shares are of the chats that
// have or want some, so whoever is under its own can always take the place.
func yields(chat, limit int, has map[int]int, waiting []ticket) (string, bool) {
	chats := map[int]bool{chat: true}
	for other, count := range has {
		if other != 0 && count > 0 {
			chats[other] = true
		}
	}
	for _, t := range waiting {
		if t.Chat != 0 {
			chats[t.Chat] = true
		}
	}
	share := (limit + len(chats) - 1) / len(chats)
	if has[chat] < share || !slices.ContainsFunc(waiting, func(t ticket) bool {
		return t.Chat != 0 && t.Chat != chat && has[t.Chat] < share
	}) {
		return "", false
	}
	return fmt.Sprintf("this chat already has %d of %d (its share is %d) and another chat is waiting", has[chat], limit, share), true
}
