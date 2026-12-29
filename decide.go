package main

// The answers to "may this start?".

import (
	"fmt"
	"io"
	"maps"
)

type answer struct {
	Allowed  bool   `json:"allowed"`
	Heavy    *bool  `json:"heavy,omitempty"`
	Running  int    `json:"running"`
	Limit    int    `json:"limit"`
	Reason   string `json:"reason"`
	Approval string `json:"approval,omitempty"`
	// Sibling: only the caller's own unstarted approvals are in the way.
	Sibling bool `json:"sibling,omitempty"`
	// Fixed: the limit is the one set in the configuration.
	Fixed bool `json:"fixed,omitempty"`
	// Code says why it was refused, in one of the words of the count.
	Code string `json:"code,omitempty"`
	// failed: let through because agent-peace could not do its work.
	failed bool
}

func (a answer) text() string {
	verdict := "no"
	if a.Allowed {
		verdict = "yes"
	}
	if a.Limit == 0 {
		return fmt.Sprintf("%s: %s", verdict, a.Reason)
	}
	return fmt.Sprintf("%s: %s (%d running, limit %d)", verdict, a.Reason, a.Running, a.Limit)
}

// asker is what the caller says about itself.
type asker struct {
	keep []string // approvals it still holds
	turn string   // its place in the queue, the same every time it asks again
	chat int      // the agent process asking
}

// decide answers `agent-peace subagent` or `agent-peace heavy`. It fails open: a
// problem of agent-peace itself never stops the work.
func decide(command string, in io.Reader, who asker, warn io.Writer) (result answer) {
	defer func() {
		if problem := recover(); problem != nil {
			result = answer{Allowed: true, failed: true, Reason: fmt.Sprintf("agent-peace failed (%v); holding nothing", problem)}
		}
	}()
	cfg := loadConfig(warn)
	var err error
	if command == "subagent" {
		result, err = decideAgent(newReader(), cfg, who)
	} else {
		var text []byte
		if text, err = io.ReadAll(io.LimitReader(in, 1<<20)); err == nil {
			result, err = decideHeavy(newReader(), cfg, string(text), who)
		}
	}
	if err != nil {
		fmt.Fprintf(warn, "agent-peace: %v\n", err)
		return answer{Allowed: true, failed: true, Reason: "agent-peace could not record the approval; holding nothing"}
	}
	return result
}

// agentState is the current count, cost and limit of subagents.
func agentState(r *reader, cfg config, s snapshot, table processTable) (running []*process, costMB, limit int) {
	running = table.subagents(cfg.ProcessNames)
	costMB = agentCostMB(r.meanTreeMB(table, running), len(running))
	return running, costMB, agentLimit(s, cfg, len(running), costMB)
}

func decideAgent(r *reader, cfg config, who asker) (result answer, err error) {
	keep := who.keep
	err = withLedger(func(l *ledger) {
		s := measure(r, cfg)
		r.noteSwap()
		table := r.processes()
		running, costMB, limit := agentState(r, cfg, s, table)
		now := r.now()
		chatOf := func(pid int) int { return table.chatOf(pid, cfg.ProcessNames) }
		l.Agent.reconcile(running, now, chatOf)
		l.Agent.keep(keep, now)
		l.Heavy.keep(keep, now)
		result = answer{Running: len(running) + len(l.Agent.Approvals), Limit: limit}

		chat := chatOf(who.chat)
		has := map[int]int{} // subagents of each chat, running or approved
		for _, p := range running {
			has[chatOf(p.pid)]++
		}
		for _, a := range l.Agent.Approvals {
			has[a.Chat]++
		}
		l.Agent.arrive(who.turn, chat, now)
		// judge answers as if the caller did not have own of its approvals.
		judge := func(own int) (bool, string, string) {
			allowed, reason, code := agentVerdict(s, cfg, result.Running-own, limit, costMB)
			// With none running nothing is ever held back.
			if allowed && chat != 0 && result.Running-own > 0 {
				mine := maps.Clone(has)
				mine[chat] -= own
				if why, yield := yields(chat, limit, mine, l.Agent.Queue); yield {
					return false, why, "share"
				}
			}
			return allowed, reason, code
		}
		result.Allowed, result.Reason, result.Code = judge(0)
		if result.Allowed {
			result.Approval = l.Agent.grant(now, chat)
		} else if own := l.Agent.pending(keep); own > 0 {
			result.Sibling, _, _ = judge(own)
		}
		if result.Sibling {
			result.Code = "sibling"
		}
		if result.Allowed || result.Sibling { // neither asks again
			l.Agent.leave(who.turn)
		}
	})
	return result, err
}

func decideHeavy(r *reader, cfg config, command string, who asker) (result answer, err error) {
	keep := who.keep
	heavy := heavyCommand(command, cfg.ExtraHeavy) != notHeavy
	if !heavy {
		return answer{Allowed: true, Heavy: &heavy, Reason: "not a heavy command"}, nil
	}
	labels, project, history := heavyLabels(command, cfg.ExtraHeavy, 0), currentProject(), readHistory()
	var next *estimate
	if len(labels) > 0 {
		if e, ok := estimateFor(history, project, labels[0]); ok {
			next = &e
		}
	}
	// Measuring takes a while, so it is done outside the lock, and only if the
	// first look says that nothing else is in the way.
	for use := []jobUse(nil); ; use = r.measureJobs(cfg) {
		unmeasured := false
		err = withLedger(func(l *ledger) {
			jobs := r.heavyJobs(r.processes(), cfg)
			now := r.now()
			l.Heavy.reconcile(jobs, now, nil)
			l.Heavy.keep(keep, now)
			l.Agent.keep(keep, now)
			s := measure(r, cfg)
			r.noteSwap()
			load := heavyLoadOf(l, history, r.labelledJobs(jobs), use, now)
			load.next, load.ahead = next, l.Heavy.arrive(who.turn, 0, now)
			result = answer{Heavy: &heavy, Running: load.running + load.waiting, Limit: heavyMax(s, cfg), Fixed: cfg.HeavySlots > 0}
			result.Allowed, result.Reason, result.Code, unmeasured = heavyVerdict(s, cfg, load)
			if result.Allowed {
				result.Approval = l.Heavy.grant(now, 0)
				l.watch(result.Approval, project, labels, now)
			} else if own := l.Heavy.pending(keep); own > 0 {
				// By cost, nothing else starts until the caller's own approved call has.
				result.Sibling = cfg.HeavySlots == 0
				// In fixed mode, only if the turns are full and would not be without
				// them, whoever else waits: a turn that is free but kept for the queue
				// is worth waiting for.
				if held := load.running + load.waiting; !result.Sibling {
					result.Sibling = held >= result.Limit && held-own < result.Limit
				}
			}
			if result.Sibling {
				result.Code = "sibling"
			}
			if result.Allowed || result.Sibling { // neither asks again
				l.Heavy.leave(who.turn)
			}
		})
		if err != nil || !unmeasured {
			if result.Allowed {
				wakeService() // to sample the new job soon
			}
			return result, err
		}
	}
}
