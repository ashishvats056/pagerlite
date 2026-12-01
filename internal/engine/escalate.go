package engine

import (
	"context"
	"time"

	"pagerlite/internal/config"
	"pagerlite/internal/notify"
	"pagerlite/internal/oncall"
	"pagerlite/internal/store"
)

// escalate plans due notify steps for every triggered incident and moves
// incidents to the next level when nobody acked in time.
//
//	level starts ── step0 (delay 0) ── step1 (delay 2m) ── ... ── escalate_after
//	                     │ failed after retries?
//	                     └──► step1 is due immediately (fall-through)
func (e *Engine) escalate(ctx context.Context, now time.Time) error {
	incidents, err := e.store.Escalatable(ctx)
	if err != nil {
		return err
	}
	for _, inc := range incidents {
		if err := e.escalateOne(ctx, inc, now); err != nil {
			e.log.Error("escalate incident", "id", inc.ID, "err", err)
		}
	}
	return nil
}

func (e *Engine) escalateOne(ctx context.Context, inc store.Incident, now time.Time) error {
	cfg := e.Config()
	pol, ok := cfg.Policies[inc.Policy]
	if !ok {
		e.log.Warn("incident policy no longer exists, using catch-all", "id", inc.ID, "policy", inc.Policy)
		pol = cfg.Policies[e.fallbackPolicy()]
	}
	if len(pol.Levels) == 0 {
		return nil
	}
	levelIdx := min(inc.Level, len(pol.Levels)-1)
	level := pol.Levels[levelIdx]

	inc.Level = levelIdx // a reload may have removed levels
	if err := e.planSteps(ctx, cfg, inc, level, now); err != nil {
		return err
	}
	if now.Before(inc.LevelStartedAt.Add(level.EscalateAfter.Duration)) {
		return nil
	}
	next, loop := levelIdx+1, inc.Loop
	if next >= len(pol.Levels) {
		if loop >= pol.Repeat {
			e.log.Warn("escalation exhausted, nobody acknowledged", "id", inc.ID)
			return e.store.SetLevel(ctx, inc.ID, levelIdx, loop, true, now)
		}
		next, loop = 0, loop+1
	}
	e.log.Info("escalating", "id", inc.ID, "level", next+1, "loop", loop)
	if err := e.store.SetLevel(ctx, inc.ID, next, loop, false, now); err != nil {
		return err
	}
	e.Kick()
	return nil
}

// planSteps enqueues each person's notify steps whose time has come.
func (e *Engine) planSteps(ctx context.Context, cfg *config.Config, inc store.Incident, level config.Level, now time.Time) error {
	users, errs := oncall.Resolve(cfg, level.Targets, inc.LevelStartedAt)
	for _, err := range errs {
		e.log.Error("resolve targets", "id", inc.ID, "err", err)
	}
	existing, err := e.store.ForIncident(ctx, inc.ID)
	if err != nil {
		return err
	}
	type key struct {
		user string
		step int
	}
	have := map[key]store.Notification{}
	for _, n := range existing {
		if n.Kind == string(notify.KindAlert) && n.Level == inc.Level && n.Loop == inc.Loop {
			have[key{n.UserID, n.Step}] = n
		}
	}
	for _, user := range users {
		for i, raw := range level.Notify {
			step, err := config.ParseStep(raw)
			if err != nil {
				continue // rejected at config load
			}
			if _, done := have[key{user, i}]; done {
				continue
			}
			due := inc.LevelStartedAt.Add(step.Delay)
			if prev, ok := have[key{user, i - 1}]; ok && prev.Status == store.NoteFailed &&
				prev.FinishedAt != nil && prev.FinishedAt.Before(due) {
				due = *prev.FinishedAt // fall through: previous channel gave up
			}
			if now.Before(due) {
				continue
			}
			n := store.Notification{IncidentID: inc.ID, Kind: string(notify.KindAlert), UserID: user,
				Channel: step.Channel, Level: inc.Level, Loop: inc.Loop, Step: i, NextAttemptAt: now, CreatedAt: now}
			if _, err := e.store.Enqueue(ctx, n); err != nil {
				return err
			}
		}
	}
	return nil
}
