package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/history"
	"github.com/ostermayer/sparequeue/internal/queue"
)

func (c *command) historyArgs(args []string) error {
	if len(args) == 0 {
		return nil
	}
	c.sub, args = args[0], args[1:]
	switch c.sub {
	case "keep", "limit":
		var vals []string
		for _, arg := range args {
			if arg == "--yes" {
				c.yes = true
				continue
			}
			vals = append(vals, arg)
		}
		if len(vals) != 1 || vals[0] == "" || strings.HasPrefix(vals[0], "-") {
			return fmt.Errorf("use sq history %s VALUE [--yes]", c.sub)
		}
		c.name = vals[0]
		return nil
	case "clear":
		for _, arg := range args {
			switch arg {
			case "--yes":
				c.yes = true
			case "--all":
				c.all = true
			default:
				return errors.New("use sq history clear [--all] [--yes]")
			}
		}
		return nil
	default:
		return errors.New("use sq history [keep VALUE | limit VALUE | clear]")
	}
}

func (c command) runHistory(ctx context.Context, p config.Paths, cfg *config.Config, out io.Writer) error {
	isHub := cfg != nil && cfg.Hub != nil
	var fallback config.History
	if isHub {
		fallback = cfg.Hub.History
	}
	var store *queue.Store
	var ws *history.WorkerStore
	var err error
	if isHub {
		store, err = queue.Open(p.State)
		if err != nil {
			return err
		}
	} else {
		ws, err = history.OpenWorker(p.State)
		if err != nil {
			return err
		}
	}

	switch c.sub {
	case "":
		return printHistory(out, p.State, fallback, store, ws)
	case "keep", "limit":
		return c.updateHistorySetting(ctx, out, p.State, fallback, store, ws)
	case "clear":
		return c.clearHistoryCmd(ctx, out, store, ws)
	default:
		return errors.New("use sq history [keep VALUE | limit VALUE | clear]")
	}
}

func printHistory(out io.Writer, stateDir string, fallback config.History, store *queue.Store, ws *history.WorkerStore) error {
	settings, err := history.LoadSettings(stateDir, fallback)
	if err != nil {
		return fmt.Errorf("history settings error: %w", err)
	}
	fmt.Fprintf(out, "Keep:   %s\n", config.FormatHistoryKeep(settings.KeepDays))
	fmt.Fprintf(out, "Limit:  %s\n", config.FormatHistoryLimit(settings.LimitBytes))
	if store != nil {
		sum, err := store.HistorySummary(settings)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Used:   %s\n", config.FormatBytes(sum.Bytes))
		fmt.Fprintf(out, "Ended:  %d %s (%d unopened)\n", sum.Count, wordPlural(sum.Count, "job", "jobs"), sum.Unseen)
		if sum.OverLimitUnseen > 0 {
			fmt.Fprintf(out, "Over the limit: %d new results are kept until you open them or for 24 hours.\n", sum.OverLimitUnseen)
		}
		return nil
	}
	sum, err := ws.Summary(settings)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "Used:   %s\n", config.FormatBytes(sum.Bytes))
	fmt.Fprintf(out, "Entries: %d local %s\n", sum.Count, wordPlural(sum.Count, "entry", "entries"))
	return nil
}

func (c command) updateHistorySetting(ctx context.Context, out io.Writer, stateDir string, fallback config.History, store *queue.Store, ws *history.WorkerStore) error {
	cur, err := history.LoadSettings(stateDir, fallback)
	if err != nil {
		// Allow repairing a damaged settings file with an explicit setting.
		cur = fallback
	}
	next := cur
	if c.sub == "keep" {
		days, err := config.ParseHistoryKeep(c.name)
		if err != nil {
			return err
		}
		next.KeepDays = days
	} else {
		limit, err := config.ParseHistoryLimit(c.name)
		if err != nil {
			return err
		}
		next.LimitBytes = limit
	}

	var would int
	if store != nil {
		would, err = store.CountWouldPrune(next)
	} else {
		would, err = ws.CountWouldPrune(next)
	}
	if err != nil {
		return err
	}
	if would > 0 && !c.yes {
		noun := wordPlural(would, "job", "jobs")
		if store == nil {
			noun = wordPlural(would, "local history entry", "local history entries")
		}
		if !interactive(out) {
			return fmt.Errorf("this will clear %d %s now; confirm with sq history %s %s --yes", would, noun, c.sub, c.name)
		}
		ok, err := dialog(os.Stdin, out).confirm(ctx, fmt.Sprintf("This will clear %d %s now. Save?", would, noun), false)
		if err != nil || !ok {
			return err
		}
	}
	if err := history.SaveSettings(stateDir, next); err != nil {
		return err
	}
	fmt.Fprintf(out, "History settings saved: keep %s, limit %s.\n",
		config.FormatHistoryKeep(next.KeepDays), config.FormatHistoryLimit(next.LimitBytes))
	return nil
}

func (c command) clearHistoryCmd(ctx context.Context, out io.Writer, store *queue.Store, ws *history.WorkerStore) error {
	if store != nil {
		sum, err := store.HistorySummary(config.History{})
		if err != nil {
			return err
		}
		prompt := fmt.Sprintf("Clear %d %s (%s, %d unopened)?",
			sum.Count, wordPlural(sum.Count, "job", "jobs"), config.FormatBytes(sum.Bytes), sum.Unseen)
		if c.all {
			prompt = fmt.Sprintf("Clear %d %s (%s, %d unopened) and reset archived model counts?",
				sum.Count, wordPlural(sum.Count, "job", "jobs"), config.FormatBytes(sum.Bytes), sum.Unseen)
		}
		if !c.yes {
			if !interactive(out) {
				return fmt.Errorf("%s Confirm with sq history clear --yes", prompt)
			}
			ok, err := dialog(os.Stdin, out).confirm(ctx, prompt, false)
			if err != nil || !ok {
				return err
			}
		}
		var cleared []queue.ClearedJob
		if c.yes {
			cleared, err = store.ClearHistory(c.all)
		} else {
			cleared, err = store.ClearHistoryConfirmed(sum.Confirmed, c.all)
		}
		if err != nil {
			return err
		}
		if c.all {
			fmt.Fprintf(out, "Cleared %d ended %s and reset archived model counts.\n", len(cleared), wordPlural(len(cleared), "job", "jobs"))
		} else {
			fmt.Fprintf(out, "Cleared %d ended %s. Model counts kept.\n", len(cleared), wordPlural(len(cleared), "job", "jobs"))
		}
		return nil
	}

	if c.all {
		return errors.New("--all is only used on the hub")
	}
	sum, err := ws.Summary(config.History{})
	if err != nil {
		return err
	}
	prompt := fmt.Sprintf("Clear %d local history %s (%s)?",
		sum.Count, wordPlural(sum.Count, "entry", "entries"), config.FormatBytes(sum.Bytes))
	if !c.yes {
		if !interactive(out) {
			return fmt.Errorf("%s Confirm with sq history clear --yes", prompt)
		}
		ok, err := dialog(os.Stdin, out).confirm(ctx, prompt, false)
		if err != nil || !ok {
			return err
		}
	}
	var n int
	if c.yes {
		n, err = ws.Clear()
	} else {
		n, err = ws.ClearConfirmed(sum.Confirmed)
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "Cleared %d local history %s.\n", n, wordPlural(n, "entry", "entries"))
	return nil
}

func wordPlural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
