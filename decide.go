package main

// The answers to "may this start?".

import (
	"fmt"
	"io"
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
}

func (a answer) text() string {
	verdict := "no"
	if a.Allowed {
		verdict = "sí"
	}
	if a.Limit == 0 {
		return fmt.Sprintf("%s: %s", verdict, a.Reason)
	}
	return fmt.Sprintf("%s: %s (van %d, límite %d)", verdict, a.Reason, a.Running, a.Limit)
}

// decide answers `aforo agente` or `aforo pesado`. It fails open: a problem of
// aforo itself never stops the work.
func decide(command string, in io.Reader, keep []string, warn io.Writer) (result answer) {
	defer func() {
		if problem := recover(); problem != nil {
			result = answer{Allowed: true, Reason: fmt.Sprintf("aforo falló (%v); no freno nada", problem)}
		}
	}()
	cfg := loadConfig(warn)
	var err error
	if command == "agente" {
		result, err = decideAgent(newReader(), cfg, keep)
	} else {
		var text []byte
		if text, err = io.ReadAll(io.LimitReader(in, 1<<20)); err == nil {
			result, err = decideHeavy(newReader(), cfg, string(text), keep)
		}
	}
	if err != nil {
		fmt.Fprintf(warn, "aforo: %v\n", err)
		return answer{Allowed: true, Reason: "aforo no pudo anotar el permiso; no freno nada"}
	}
	return result
}

// agentState is the current count, cost and limit of subagents.
func agentState(r *reader, cfg config, s snapshot, table processTable) (running []*process, costMB, limit int) {
	running = table.subagents(cfg.ProcessNames)
	costMB = agentCostMB(r.meanTreeMB(table, running), len(running))
	return running, costMB, agentLimit(s, cfg, len(running), costMB)
}

func decideAgent(r *reader, cfg config, keep []string) (result answer, err error) {
	err = withLedger(func(l *ledger) {
		s := measure(r, cfg)
		r.noteSwap()
		running, costMB, limit := agentState(r, cfg, s, r.processes())
		now := r.now()
		l.Agent.reconcile(running, now)
		l.Agent.keep(keep, now)
		l.Heavy.keep(keep, now)
		result = answer{Running: len(running) + len(l.Agent.Approvals), Limit: limit}
		result.Allowed, result.Reason = agentVerdict(s, cfg, result.Running, limit, costMB)
		if result.Allowed {
			result.Approval = l.Agent.grant(now)
		} else if own := l.Agent.pending(keep); own > 0 {
			result.Sibling, _ = agentVerdict(s, cfg, result.Running-own, limit, costMB)
		}
	})
	return result, err
}

func decideHeavy(r *reader, cfg config, command string, keep []string) (result answer, err error) {
	heavy := heavyCommand(command, cfg.ExtraHeavy) != notHeavy
	if !heavy {
		return answer{Allowed: true, Heavy: &heavy, Reason: "no es un comando pesado"}, nil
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
			l.Heavy.reconcile(jobs, now)
			l.Heavy.keep(keep, now)
			l.Agent.keep(keep, now)
			s := measure(r, cfg)
			r.noteSwap()
			load := heavyLoadOf(l, history, r.labelledJobs(jobs), use, now)
			load.next = next
			result = answer{Heavy: &heavy, Running: load.running + load.waiting, Limit: heavyMax(s, cfg)}
			result.Allowed, result.Reason, unmeasured = heavyVerdict(s, cfg, load)
			if result.Allowed {
				result.Approval = l.Heavy.grant(now)
				l.watch(result.Approval, project, labels, now)
			} else if own := l.Heavy.pending(keep); own > 0 {
				// By cost, nothing else starts until the caller's own approved call has.
				result.Sibling = cfg.HeavySlots == 0
				if !result.Sibling {
					load.waiting -= own
					result.Sibling, _, _ = heavyVerdict(s, cfg, load)
				}
			}
		})
		if err != nil || !unmeasured {
			return result, err
		}
	}
}
