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
//
// When every page of a level has failed and no step is left to try, the
// next level of the same pass starts at once instead of waiting for
// escalate_after. The last level still waits, so a short provider outage
// cannot use up the repeat passes and leave the incident exhausted.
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
		e.warnOnce("missing-policy:"+inc.Policy, "incident policy no longer exists, using the catch-all route's policy",
			"policy", inc.Policy)
		pol = cfg.Policies[e.fallbackPolicy()]
	}
	if len(pol.Levels) == 0 {
		return nil
	}
	levelIdx := min(inc.Level, len(pol.Levels)-1)
	level := pol.Levels[levelIdx]

	inc.Level = levelIdx // a reload may have removed levels
	unreachable, err := e.planSteps(ctx, cfg, inc, level, now)
	if err != nil {
		return err
	}
	early := unreachable && levelIdx+1 < len(pol.Levels)
	if early {
		e.log.Warn("every page of this level failed, escalating now", "id", inc.ID, "escalation_level", levelIdx+1)
	} else if now.Before(inc.LevelStartedAt.Add(level.EscalateAfter.Duration)) {
		return nil
	}
	return e.nextLevel(ctx, inc, pol, levelIdx, now)
}

// nextLevel starts the next level, the next pass, or marks the incident
// exhausted after the last pass.
func (e *Engine) nextLevel(ctx context.Context, inc store.Incident, pol config.Policy, levelIdx int, now time.Time) error {
	next, loop := levelIdx+1, inc.Loop
	if next >= len(pol.Levels) {
		if loop >= pol.Repeat {
			e.log.Warn("escalation exhausted, nobody acknowledged", "id", inc.ID)
			return e.store.SetLevel(ctx, inc.ID, levelIdx, loop, true, now)
		}
		next, loop = 0, loop+1
	}
	e.log.Info("escalating", "id", inc.ID, "escalation_level", next+1, "loop", loop)
	if err := e.store.SetLevel(ctx, inc.ID, next, loop, false, now); err != nil {
		return err
	}
	e.Kick()
	return nil
}

type stepKey struct {
	user string
	step int
}

// planSteps enqueues each person's notify steps whose time has come. It
// reports unreachable when every step of the level has been tried and all
// of them failed.
//
// A team channel (Slack) is posted once per level, not once per targeted
// person; when that post fails, every person's next step falls through.
func (e *Engine) planSteps(ctx context.Context, cfg *config.Config, inc store.Incident, level config.Level,
	now time.Time) (bool, error) {
	users, errs := oncall.Resolve(cfg, level.Targets, inc.LevelStartedAt)
	for _, err := range errs {
		e.log.Error("resolve targets", "id", inc.ID, "err", err)
	}
	existing, err := e.store.ForIncident(ctx, inc.ID)
	if err != nil {
		return false, err
	}
	have, teamNote, allFailed := levelNotes(existing, inc)
	waiting := false
	for _, user := range users {
		for i, raw := range level.Notify {
			step, err := config.ParseStep(raw)
			if err != nil {
				continue // rejected at config load
			}
			team := isTeamChannel(cfg, step.Channel)
			_, done := have[stepKey{user, i}]
			if _, posted := teamNote[i]; done || (team && posted) {
				continue
			}
			due := inc.LevelStartedAt.Add(step.Delay)
			prev, ok := have[stepKey{user, i - 1}]
			if !ok && i > 0 {
				prev, ok = teamNote[i-1] // the level's one post to a team channel
			}
			if ok && prev.Status == store.NoteFailed && prev.FinishedAt != nil && prev.FinishedAt.Before(due) {
				due = *prev.FinishedAt // fall through: previous channel gave up
			}
			if now.Before(due) {
				waiting = true
				continue
			}
			n := store.Notification{IncidentID: inc.ID, Kind: string(notify.KindAlert), UserID: user,
				Channel: step.Channel, Level: inc.Level, Loop: inc.Loop, Step: i, NextAttemptAt: now, CreatedAt: now}
			if _, err := e.store.Enqueue(ctx, n); err != nil {
				return false, err
			}
			if team {
				teamNote[i] = n
			}
			waiting, allFailed = true, false // a new page is on its way
		}
	}
	return len(have) > 0 && allFailed && !waiting, nil
}

// isTeamChannel reports whether a channel posts to a shared place rather
// than to a person. Only slack does; http and exec channels may address
// each person through their templates, so they are always per person.
func isTeamChannel(cfg *config.Config, name string) bool {
	return cfg.Channels[name].Type == "slack"
}

// levelNotes indexes the alert notifications of the incident's current
// level and pass by person and step, and by step alone (used for team
// channels, which have one notification per level), and reports whether
// every one of them failed.
func levelNotes(existing []store.Notification, inc store.Incident) (map[stepKey]store.Notification,
	map[int]store.Notification, bool) {
	have := map[stepKey]store.Notification{}
	byStep := map[int]store.Notification{}
	allFailed := true
	for _, n := range existing {
		if n.Kind != string(notify.KindAlert) || n.Level != inc.Level || n.Loop != inc.Loop {
			continue
		}
		have[stepKey{n.UserID, n.Step}] = n
		byStep[n.Step] = n // only consulted for team channels
		if n.Status != store.NoteFailed {
			allFailed = false
		}
	}
	return have, byStep, allFailed
}
