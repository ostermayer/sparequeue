package main

import (
	"context"
	"fmt"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/history"
	"github.com/ostermayer/sparequeue/internal/hub"
	"github.com/ostermayer/sparequeue/internal/queue"
	"github.com/ostermayer/sparequeue/internal/tray"
	"github.com/ostermayer/sparequeue/internal/watch"
)

func (c *iconController) hubAttention(ctx context.Context) (bool, string) {
	store, err := queue.Open(c.paths.State)
	if err != nil {
		return false, ""
	}
	jobs, err := store.List()
	if err != nil {
		return false, ""
	}
	var machines []watch.Machine
	if ms, err := hub.AskStatus(ctx, c.paths); err == nil {
		for _, m := range ms {
			machines = append(machines, watch.Machine{Name: m.Name, Model: m.Model, State: m.State, Detail: m.Detail, Reason: m.Reason, Context: m.Context})
		}
	}
	if att := watch.ComputeAttention(jobs, machines, c.paths.State, time.Now()); att != nil && att.Problem {
		return true, att.Summary
	}
	return false, ""
}

func (c *iconController) historyView() tray.HistoryView {
	isHub := c.cfg != nil && c.cfg.Hub != nil
	var fallback config.History
	if isHub {
		fallback = c.cfg.Hub.History
	}
	hv := tray.HistoryView{Enabled: true, IsHub: isHub}
	settings, err := history.LoadSettings(c.paths.State, fallback)
	if err != nil {
		hv.Err = err.Error()
		return hv
	}
	hv.Settings = settings
	if isHub {
		store, err := queue.Open(c.paths.State)
		if err != nil {
			hv.Err = err.Error()
			return hv
		}
		sum, err := store.HistorySummary(settings)
		if err != nil {
			hv.Err = err.Error()
			return hv
		}
		hv.Count = sum.Count
		hv.Unseen = sum.Unseen
		hv.Bytes = sum.Bytes
		hv.OverLimitUnseen = sum.OverLimitUnseen
		return hv
	}
	ws, err := history.OpenWorker(c.paths.State)
	if err != nil {
		hv.Err = err.Error()
		return hv
	}
	sum, err := ws.Summary(settings)
	if err != nil {
		hv.Err = err.Error()
		return hv
	}
	hv.Count = sum.Count
	hv.Bytes = sum.Bytes
	return hv
}

func (c *iconController) hubOverviewLines(ctx context.Context) []string {
	store, err := queue.Open(c.paths.State)
	if err != nil {
		return nil
	}
	jobs, err := store.List()
	if err != nil {
		return nil
	}
	active := map[string]bool{}
	if ms, err := hub.AskStatus(ctx, c.paths); err == nil {
		for _, m := range ms {
			for _, j := range m.Jobs {
				active[j.Name] = true
			}
		}
	}
	var nowCount, nextCount, done, unseen int
	for _, j := range jobs {
		if j.Phase != queue.Waiting {
			done++
			if !j.Seen {
				unseen++
			}
		} else if active[j.Name] || j.PausedBy != "" {
			nowCount++
		} else {
			nextCount++
		}
	}
	return []string{
		fmt.Sprintf("Now · %d active", nowCount),
		fmt.Sprintf("Next · %d waiting", nextCount),
		fmt.Sprintf("Done · %d ended (%d new)", done, unseen),
	}
}

func (c *iconController) handleHistoryAction(i tray.Item) (bool, error) {
	isHub := c.cfg != nil && c.cfg.Hub != nil
	var fallback config.History
	if isHub {
		fallback = c.cfg.Hub.History
	}
	switch i.Action {
	case "history_keep", "history_limit":
		next, err := c.nextHistorySetting(i.Action, i.Value, fallback)
		if err != nil {
			return true, err
		}
		would, err := c.countWouldPrune(isHub, next)
		if err != nil {
			return true, err
		}
		if would > 0 {
			noun := wordPlural(would, "job", "jobs")
			if !isHub {
				noun = wordPlural(would, "local entry", "local entries")
			}
			c.ask(i, fmt.Sprintf("This will clear %d %s now. Save?", would, noun))
			return true, nil
		}
		if err := history.SaveSettings(c.paths.State, next); err != nil {
			return true, err
		}
		c.notice = "History settings saved."
		return true, nil
	case "history_clear":
		settings, err := history.LoadSettings(c.paths.State, fallback)
		if err != nil {
			c.notice = "Cannot read history settings."
			return true, err
		}
		if isHub {
			store, err := queue.Open(c.paths.State)
			if err != nil {
				return true, err
			}
			sum, err := store.HistorySummary(settings)
			if err != nil {
				return true, err
			}
			c.clearConfirmed = sum.Confirmed
			c.ask(i, fmt.Sprintf("Clear %d %s (%s, %d unopened)?",
				sum.Count, wordPlural(sum.Count, "job", "jobs"), config.FormatBytes(sum.Bytes), sum.Unseen))
			return true, nil
		}
		ws, err := history.OpenWorker(c.paths.State)
		if err != nil {
			return true, err
		}
		sum, err := ws.Summary(settings)
		if err != nil {
			return true, err
		}
		c.clearConfirmed = sum.Confirmed
		c.ask(i, fmt.Sprintf("Clear %d local %s (%s)?",
			sum.Count, wordPlural(sum.Count, "entry", "entries"), config.FormatBytes(sum.Bytes)))
		return true, nil
	default:
		return false, nil
	}
}

func (c *iconController) confirmHistoryAction(pending tray.Item) (bool, error) {
	isHub := c.cfg != nil && c.cfg.Hub != nil
	var fallback config.History
	if isHub {
		fallback = c.cfg.Hub.History
	}
	switch pending.Action {
	case "history_keep", "history_limit":
		next, err := c.nextHistorySetting(pending.Action, pending.Value, fallback)
		if err != nil {
			return true, err
		}
		if err := history.SaveSettings(c.paths.State, next); err != nil {
			return true, err
		}
		c.notice = "History settings saved."
		return true, nil
	case "history_clear":
		refs := c.clearConfirmed
		if isHub {
			store, err := queue.Open(c.paths.State)
			if err != nil {
				return true, err
			}
			cleared, err := store.ClearHistoryConfirmed(refs, false)
			if err != nil {
				return true, err
			}
			c.notice = fmt.Sprintf("Cleared %d ended %s. Model counts kept.", len(cleared), wordPlural(len(cleared), "job", "jobs"))
			return true, nil
		}
		ws, err := history.OpenWorker(c.paths.State)
		if err != nil {
			return true, err
		}
		n, err := ws.ClearConfirmed(refs)
		if err != nil {
			return true, err
		}
		c.notice = fmt.Sprintf("Cleared %d local %s.", n, wordPlural(n, "entry", "entries"))
		return true, nil
	default:
		return false, nil
	}
}

func (c *iconController) nextHistorySetting(action, value string, fallback config.History) (config.History, error) {
	cur, err := history.LoadSettings(c.paths.State, fallback)
	if err != nil {
		cur = fallback
	}
	if action == "history_keep" {
		days, err := config.ParseHistoryKeep(value)
		if err != nil {
			return cur, err
		}
		cur.KeepDays = days
		return cur, nil
	}
	limit, err := config.ParseHistoryLimit(value)
	if err != nil {
		return cur, err
	}
	cur.LimitBytes = limit
	return cur, nil
}

func (c *iconController) countWouldPrune(isHub bool, next config.History) (int, error) {
	if isHub {
		store, err := queue.Open(c.paths.State)
		if err != nil {
			return 0, err
		}
		return store.CountWouldPrune(next)
	}
	ws, err := history.OpenWorker(c.paths.State)
	if err != nil {
		return 0, err
	}
	return ws.CountWouldPrune(next)
}
