package main

import (
	"errors"
	"fmt"
	"strings"
)

const help = `SpareQueue is a multi-machine queue for local models.
Each computer with a free GPU takes the next job and reports its work
back to the hub. Run sq to open the menu.

Set Up
  sq invite [NAME]      Add a computer to this hub
  sq join               Paste an invite on the other computer
Send Work
  sq review "TEXT"      Review the current Git commit
  sq ask "TEXT"         Ask a question without sending code
See Results
  sq list               Show jobs and computers
  sq show [NAME]        Read a result (default: newest job)
This Computer
  sq start | stop | pause | resume | status | setup
  sq workers | machines | models | model NAME|ID | leave
More
  sq help COMMAND       Options for any command
  sq add | wait | retry | mark | remove | history | kinds | watch | ui
  sq hub listen | hub run | worker run | worker power | worker login
  sq hub login | accept | desktop | tray | version

Examples: sq invite   ·   sq join   ·   sq review "Check the retry logic"
`

var usage = map[string]string{
	"help":     "help [COMMAND]\nShow an overview or details for one command.",
	"invite":   "invite [NAME]\nStart the hub and issue a single-use invite for ten minutes.\nA worker sees the code of the jobs it claims. Pipe output for the token alone.",
	"join":     "join [--name NAME] [--public] [-]\nPaste a private invite. Use sq join - to read one from standard input.\nPass --public only when you intend to join a public IP or host name.\nJobs from the hub run on this computer's model.",
	"workers":  "workers\n  sq workers accept NAME CODE\n  sq workers refuse NAME\n  sq workers remove NAME [--yes]\n  sq workers models NAME [MODEL ...]\n  sq workers resume NAME\nList computers and pending join requests, approve or refuse a pending computer,\nremove or resume a computer, or set its trusted model names.\nOmit the model names to clear the pins.",
	"machines": "machines\n  sq machines first NAME\nShow the hub's machine priority order, or move NAME to the top.",
	"review":   "review [OPTIONS] \"TEXT\"\nReview a Git commit from this folder. --rev REV defaults to HEAD.",
	"ask":      "ask [OPTIONS] \"TEXT\"\nSend a text task without code.",
	"list":     "list\nShow the local queue or worker. Short form: sq ls.",
	"show":     "show [--json] [NAME]\nRead one job. Omit NAME for the newest job.",
	"history":  "history\n  sq history keep 7d|forever [--yes]\n  sq history limit 5GB|off [--yes]\n  sq history clear [--all] [--yes]\nShow usage, change retention limits, or clear ended history.",
	"start":    "start\nStart this computer's configured roles in the background.",
	"stop":     "stop\nStop the local worker and hub. The queue stays on disk.",
	"status":   "status\nShow local state and the next step.",
	"pause":    "pause\nPause the local worker. The hub stops taking new jobs until sq resume.",
	"resume":   "resume\nResume local work, subject to battery limits.",
	"leave":    "leave\nDisconnect the worker and forget the hub. The owner must remove it there.",
	"ui":       "ui\nOpen the terminal interface. Closing it leaves services running.",
	"setup":    "setup [--yes]\nInstall missing dependencies (llama.cpp and system packages). --yes never runs sudo.",
	"models":   "models\n  sq models remove NAME [--yes]\nShow local GGUF files with sizes and fit, or remove a downloaded model.",
	"model":    "model NAME|/path/file.gguf|/path/folder|ORG/NAME[:QUANT]|github:OWNER/REPO [--yes]\nSelect a local model, use an existing GGUF file or folder, or download from Hugging Face or GitHub.",
	"add":      "add [--kind KIND] [--model MODEL] [--on WORKER] NAME [REPO REVISION] BRIEF\nQueue a job from a brief file or - for standard input. Review is the default.",
	"wait":     "wait NAME\nWait for a result. A failed job returns exit code 3.",
	"retry":    "retry NAME [--on WORKER] [--model MODEL]\nTry a job again and keep earlier sessions.",
	"mark":     "mark NAME FINDING real|wrong [NOTE]\n  sq mark NAME good|bad [NOTE]\nUse a finding ID from sq show, such as 1.2.",
	"remove":   "remove NAME\nDelete a job and its files.",
	"kinds":    "kinds\nList built-in and user-defined job kinds.",
	"watch":    "watch --json\nFollow the queue or worker as JSON lines.",
	"accept":   "accept NAME\nServe one configured worker as a forced SSH command.",
	"hub":      "hub run\n  sq hub listen [--public] ADDRESS:PORT [ADDRESS:PORT ...] | off\n  sq hub login on|off\nRun the hub in the foreground or choose up to four addresses.\nWarning: --public allows anyone who can reach the port to attempt a join.",
	"worker":   "worker run | test | inactive | control\n  sq worker login on|off\n  sq worker power [SETTING=VALUE ...]\n  sq worker answer ID continue|pause|always-continue|always-pause\nRun in the foreground, check the sandbox or change power rules.",
	"login":    "worker login on|off\n  sq hub login on|off\nChange startup for the next login.",
	"power":    "worker power [SETTING=VALUE ...]\nSet on_battery, on_power, start_on_battery, min_battery or ask_seconds.",
	"desktop":  "desktop install|remove\nManage the Linux launcher entry and icon.",
	"tray":     "tray\nOpen the Linux tray icon.",
	"version":  "version\nShow the installed version.",
}

func details(name string) (string, error) {
	if name == "" {
		return help, nil
	}
	if name == "ls" {
		name = "list"
	}
	line, ok := usage[name]
	if !ok {
		return "", suggest(name)
	}
	if name == "ask" || name == "review" {
		line += "\nOptions: --wait, --name NAME, --model MODEL, --on WORKER, --file PATH instead of TEXT.\nUse --file - for standard input."
	}
	return "Usage: sq " + line + "\n", nil
}

func suggest(word string) error {
	best, n := "help", 4
	if len(word) <= 32 {
		for k := range usage {
			if k == "login" || k == "power" {
				continue
			}
			if d := distance(word, k); d < n || d == n && k < best && d < 4 {
				best, n = k, d
			}
		}
	}
	if best == "help" {
		return errors.New("choose a command from sq help")
	}
	return fmt.Errorf("did you mean sq %s?", best)
}

func distance(a, b string) int {
	row := make([]int, len(b)+1)
	for j := range row {
		row[j] = j
	}
	for i := range len(a) {
		prev := row[0]
		row[0]++
		for j := range len(b) {
			cost := 1
			if strings.EqualFold(a[i:i+1], b[j:j+1]) {
				cost = 0
			}
			prev, row[j+1] = row[j+1], min(prev+cost, row[j]+1, row[j+1]+1)
		}
	}
	return row[len(b)]
}
