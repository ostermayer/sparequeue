package tray

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ostermayer/sparequeue/internal/pool"
	"github.com/ostermayer/sparequeue/internal/setup"
	"github.com/ostermayer/sparequeue/internal/text"
	"github.com/ostermayer/sparequeue/internal/worker"
)

const SetupGuide = "https://github.com/ostermayer/sparequeue/blob/main/docs/desktop.md"

// PendingItem is a safe hub-side summary of a pending join request (never includes the code).
type PendingItem struct {
	Name    string
	Address string
}

// Local is nil on a hub without a worker.
type View struct {
	Local                       *worker.Status
	NeedsJoin, Login, Hub       bool
	FirstOffer                  bool
	HubProblem                  bool
	HubSummary                  string
	InstallLlamaMB              int
	SetupCommand                string
	Fingerprint                 string
	PublicWarning               string
	Workers                     []string
	Pending                     []PendingItem
	Overview                    []string
	History                     HistoryView
	Notice, Confirm, ConfirmKey string
}

type Item struct {
	Label, Action, Value string
	Checked, Toggle      bool
	Children             []Item
	id                   uint32
}

func label(s string) string {
	s = strings.NewReplacer("_", " ", "&", "＋", "<", "‹", ">", "›").Replace(text.Line(s))
	return text.Fit(s, 72)
}
func button(name, action, value string) Item {
	return Item{Label: label(name), Action: action, Value: value}
}
func choice(name, action, value string, on bool) Item {
	i := button(name, action, value)
	i.Checked, i.Toggle = on, true
	return i
}
func group(name string, items []Item) Item { return Item{Label: label(name), Children: items} }
func line(s string) Item                   { return button(s, "", "") }

func summary(v View) string {
	s := v.Local
	if s == nil {
		if v.HubProblem {
			if v.HubSummary != "" {
				return "Problem · " + v.HubSummary
			}
			return "Problem · Open Details"
		}
		return "SpareQueue Hub"
	}
	name := map[string]string{"working": "Working", "available": "Available", "inactive": "Inactive", "loading": "Loading", "paused": "Paused", "problem": "Problem"}[s.Phase]
	if name == "" {
		name = "Inactive"
	}
	if s.Phase == "problem" {
		name += " · Open Details"
	}
	if s.Phase == "working" && len(s.Jobs) > 0 {
		j := s.Jobs[0]
		return fmt.Sprintf("Working · %s · %s", text.Fit(j.Name, 40), max(time.Second, time.Since(j.Since)).Truncate(time.Second))
	}
	if s.Detail != "" {
		return name + " · " + s.Detail
	}
	return name
}

func models(s *worker.Status) []Item {
	var items []Item
	for _, m := range s.Models {
		fit := "does not fit"
		if m.Fits {
			fit = "fits"
		}
		title := text.Fit(m.Name, 44) + " · " + fit
		if m.Place != "" {
			title = text.Fit(m.Name, 28) + " · " + text.Fit(m.Place, 24) + " · " + fit
		}
		val := m.Path
		if val == "" {
			val = m.Name
		}
		items = append(items, choice(title, "model", val, m.Selected))
	}
	if len(items) == 0 {
		items = append(items, line("No GGUF models found"))
	}
	return items
}

func power(p worker.PowerState) []Item {
	s := p.Settings
	var items []Item
	add := func(name, key, current string, values ...string) {
		var opts []Item
		if current != "" && !slices.Contains(values, current) {
			values = append(values, current)
		}
		for _, v := range values {
			opts = append(opts, choice(strings.ToUpper(v[:1])+v[1:], "power", key+"="+v, current == v))
		}
		items = append(items, group(name, opts))
	}
	add("On Battery", "on_battery", s.OnBattery, "ask", "pause", "continue")
	add("On Power", "on_power", s.OnPower, "resume", "ask", "wait")
	add("Start on Battery", "start_on_battery", s.StartOnBattery, "ask", "no", "yes")
	var levels []string
	for n := 10; n <= 100; n += 5 {
		levels = append(levels, strconv.Itoa(n))
	}
	add("Minimum Battery (%)", "min_battery", strconv.Itoa(s.MinBattery), levels...)
	add("Answer Time (Seconds)", "ask_seconds", strconv.Itoa(s.AskSeconds), "10", "30", "60", "120", "300")
	return items
}

func menu(v View) []Item {
	if v.Confirm != "" {
		items := []Item{line(v.Confirm)}
		if v.Fingerprint != "" {
			items = append(items, line("SHA256 "+v.Fingerprint), line("This hub's jobs will run on your model."))
		}
		if v.PublicWarning != "" {
			items = append(items,
				line("Warning: this hub address is not on your private network: "+v.PublicWarning),
				line("A public address or host name may point to a computer you do not control."),
			)
		}
		return append(items, button("Confirm", "confirm", v.ConfirmKey), button("Cancel", "cancel", ""))
	}
	s := v.Local
	var items, network []Item
	if v.Notice != "" {
		items = append(items, line(v.Notice))
	}
	if s != nil && !v.Hub && (s.Phase == "inactive" || s.Phase == "") {
		switch {
		case s.Setup != nil && s.Setup.Active:
			return append(items, line(setup.FormatProgress(*s.Setup)), button("Cancel Setup", "setup_cancel", ""))
		case s.Pending != nil && s.Joined == nil:
			return append(items, line("Type this code on your hub: "+pool.FormatJoinCode(s.Pending.Code)), line("Waiting for approval on the hub"))
		case v.NeedsJoin && s.Joined == nil:
			return append(items, button("Join with Invite", "join", ""))
		case len(s.Models) > 0 && !slices.ContainsFunc(s.Models, func(m worker.Model) bool { return m.Selected }):
			if v.InstallLlamaMB > 0 {
				items = append(items, button(fmt.Sprintf("Install llama.cpp (%d MB)", v.InstallLlamaMB), "setup_server", ""))
			}
			return append(items, group("Select Model", models(s)))
		case len(s.Missing) > 0:
			if v.InstallLlamaMB > 0 {
				items = append(items, button(fmt.Sprintf("Install llama.cpp (%d MB)", v.InstallLlamaMB), "setup_server", ""))
			}
			if v.SetupCommand != "" {
				items = append(items, line("Run in terminal: "+v.SetupCommand))
			}
			step, _, _ := strings.Cut(s.Missing[0], " See docs/")
			return append(items, button(step, "setup", ""), button(SetupGuide, "setup", ""))
		case v.FirstOffer:
			if v.InstallLlamaMB > 0 {
				items = append(items, button(fmt.Sprintf("Install llama.cpp (%d MB)", v.InstallLlamaMB), "setup_server", ""))
			}
			return append(items, choice("Available", "available", "true", false))
		}
	}
	items = append([]Item{line(summary(v))}, items...)
	if v.HubProblem && s != nil && v.HubSummary != "" {
		items = append(items, line("Hub problem · "+v.HubSummary))
	}
	if s != nil {
		if s.Setup != nil && s.Setup.Active {
			items = append(items, line(setup.FormatProgress(*s.Setup)), button("Cancel Setup", "setup_cancel", ""))
		} else {
			if v.InstallLlamaMB > 0 {
				items = append(items, button(fmt.Sprintf("Install llama.cpp (%d MB)", v.InstallLlamaMB), "setup_server", ""))
			}
			if v.SetupCommand != "" {
				items = append(items, line("Run in terminal: "+v.SetupCommand))
			}
		}
		if q := s.Power.Question; q != nil {
			items = append(items, line(q.Prompt))
			for _, a := range []struct{ label, option string }{{"Continue", "continue"}, {"Pause", "pause"}, {"Always Continue", "always-continue"}, {"Always Pause", "always-pause"}} {
				items = append(items, button(a.label, "answer", q.ID+" "+a.option))
			}
		}
		active := s.Phase != "inactive"
		items = append(items, choice("Available", "available", strconv.FormatBool(!active), active))
		if active {
			if s.Phase == "paused" {
				items = append(items, button("Resume", "resume", ""))
			} else {
				items = append(items, button("Pause", "pause", ""))
			}
		}
		items = append(items, group("Model", models(s)), group("Power", power(s.Power)))
		if s.Joined != nil {
			network = append(network, line("Hub · "+s.Joined.HubAddress), line("SHA256 "+s.Joined.HubFingerprint), button("Leave", "leave", ""))
		} else if s.Pending != nil {
			network = append(network, line("Code: "+pool.FormatJoinCode(s.Pending.Code)), line("Waiting for hub approval"), button("Leave", "leave", ""))
		} else {
			network = append(network, button("Join with Invite", "join", ""))
		}
	}
	if v.Hub {
		if len(v.Pending) > 0 {
			items = append(items, button(v.Pending[0].Name+" wants to join · Approve", "open", ""))
			var pend []Item
			for _, p := range v.Pending {
				label := p.Name
				if p.Address != "" {
					label += " · " + p.Address
				}
				pend = append(pend, group(label, []Item{
					button("Approve in Terminal", "open", ""),
					button("Refuse", "refuse", p.Name),
				}))
			}
			network = append(network, group("Pending Approval", pend))
		}
		network = append(network, button("Invite a Computer", "invite", ""))
		var workers []Item
		for _, name := range v.Workers {
			workers = append(workers, group(name, []Item{button("Remove", "remove", name)}))
		}
		if len(workers) == 0 {
			workers = []Item{line("No joined workers")}
		}
		network = append(network, group("Workers", workers))
	}
	if len(v.Overview) > 0 {
		var ov []Item
		for _, textLine := range v.Overview {
			ov = append(ov, line(textLine))
		}
		items = append(items, group("Overview", ov))
	}
	if v.History.Enabled {
		items = append(items, group("History", historyItems(v.History)))
	}
	return append(items, group("Pool", network), choice("Start at Login", "login", strconv.FormatBool(!v.Login), v.Login), button("Open Details", "open", ""), button("Quit", "quit", ""))
}
