package main

// The board: a task is asked once, routed to one agent or to several side
// by side, and each agent reports back on the task instead of leaving its
// answer in a terminal.

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	stQueued  = "queued"  // waiting in the agent's queue
	stWorking = "working" // typed into the agent
	stDone    = "done"    // the agent reported
	stNeeds   = "needs"   // the agent asked a person something
	stGone    = "gone"    // the agent's window closed first
	stHeld    = "held"    // waiting for the owner to approve

	maxTitle = 200
	maxTasks = 200
)

type report struct {
	Text  string    `json:"text"`
	At    time.Time `json:"at"`
	Needs bool      `json:"needs"`
}

type assignee struct {
	Agent  string  `json:"agent"` // the window's id
	Name   string  `json:"name"`
	Model  string  `json:"model"`
	State  string  `json:"state"`
	Report *report `json:"report,omitempty"`
}

type task struct {
	ID        int        `json:"id"`
	Title     string     `json:"title"`
	Body      string     `json:"body"`
	By        string     `json:"by"`
	ByAgent   bool       `json:"byAgent"`
	Created   time.Time  `json:"created"`
	Mode      string     `json:"mode"` // auto, pick, compare
	Why       string     `json:"why"`  // why these agents
	Assignees []assignee `json:"assignees"`
}

// rule sends a task whose text matches Pattern to the agents in To. The
// first rule that matches and has an agent present wins.
type rule struct {
	Pattern string   `json:"pattern"`
	To      []string `json:"to"`
}

func (s store) readJSON(name string, v any) {
	if b, err := os.ReadFile(filepath.Join(s.dir, name)); err == nil {
		json.Unmarshal(b, v)
	}
}

func (s store) writeJSON(name string, v any) error {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(v, "", "  ")
	tmp := filepath.Join(s.dir, name+".tmp")
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(s.dir, name))
}

// What a window's command says about the model behind it, until the owner
// labels it with `huddle label`.
var knownAgents = map[string]string{
	"claude": "Claude Code", "codex": "Codex", "gemini": "Gemini CLI",
	"opencode": "opencode", "agy": "Antigravity", "pi": "pi",
}

func (r *room) modelOf(a *agent) string {
	if l := r.labels[strings.ToLower(a.Name)]; l != "" {
		return l
	}
	if m := knownAgents[a.Cmd]; m != "" {
		return m
	}
	return a.Cmd
}

// route picks who answers. Called with the lock held.
func (r *room) route(text, skip string, ok func(*agent) bool) ([]*agent, string) {
	byName := map[string]*agent{}
	var all []*agent
	for _, id := range r.order {
		a := r.agents[id]
		if id == skip || !ok(a) {
			continue
		}
		byName[strings.ToLower(a.Name)] = a
		all = append(all, a)
	}
	for _, ru := range r.routes {
		re, err := regexp.Compile("(?i)" + ru.Pattern)
		if err != nil || !re.MatchString(text) {
			continue
		}
		var to []*agent
		for _, n := range ru.To {
			if a := byName[strings.ToLower(n)]; a != nil {
				to = append(to, a)
			}
		}
		if len(to) > 0 {
			return to, fmt.Sprintf("rule “%s”", ru.Pattern)
		}
	}
	// No rule: whoever is ready with the least waiting.
	var best *agent
	for _, a := range all {
		if best == nil || len(a.queue) < len(best.queue) || (len(a.queue) == len(best.queue) && a.idle && !best.idle) {
			best = a
		}
	}
	if best == nil {
		return nil, ""
	}
	return []*agent{best}, "no rule matched, least busy"
}

func (r *room) taskByID(id int) *task {
	for _, t := range r.tasks {
		if t.ID == id {
			return t
		}
	}
	return nil
}

// setState moves one agent's part of a task along. Lock held.
func (r *room) setState(taskID int, agentID, state string) {
	if t := r.taskByID(taskID); t != nil {
		for i := range t.Assignees {
			if t.Assignees[i].Agent == agentID && t.Assignees[i].Report == nil {
				t.Assignees[i].State = state
				r.dirty = true
				r.version++
			}
		}
	}
}

// agentGone marks the unfinished work of a window that closed. Lock held.
func (r *room) agentGone(agentID string) {
	for _, t := range r.tasks {
		for i := range t.Assignees {
			as := &t.Assignees[i]
			if as.Agent == agentID && (as.State == stQueued || as.State == stWorking || as.State == stHeld) {
				as.State = stGone
				r.dirty = true
			}
		}
	}
}

func (r *room) loadTasks() {
	r.st.readJSON("tasks.json", &r.tasks)
	for _, t := range r.tasks {
		if t.ID > r.nextTask {
			r.nextTask = t.ID
		}
		// The queues did not survive the restart.
		for i := range t.Assignees {
			if t.Assignees[i].State == stQueued || t.Assignees[i].State == stHeld {
				t.Assignees[i].State = stGone
			}
		}
	}
}

func (r *room) copyTasks() []task {
	out := make([]task, 0, len(r.tasks))
	for i := len(r.tasks) - 1; i >= 0; i-- {
		t := *r.tasks[i]
		t.Assignees = append([]assignee{}, t.Assignees...)
		out = append(out, t)
	}
	return out
}

func (r *room) handleTask(w http.ResponseWriter, req *http.Request) {
	var body struct {
		Title, Body, Mode, As, Skip string
		To                          []string
	}
	in := r.post(w, req, &body)
	if in == nil {
		return
	}
	if in.Role == roleWatch {
		http.Error(w, "Your invite is watch-only.", http.StatusForbidden)
		return
	}
	title, text := clean(body.Title), clean(body.Body)
	title = strings.Join(strings.Fields(title), " ")
	if title == "" || len(title) > maxTitle || len(text) > maxText {
		http.Error(w, fmt.Sprintf("A task needs a title of 1 to %d characters.", maxTitle), http.StatusBadRequest)
		return
	}
	by, byAgent := in.Name, false
	if body.As != "" {
		if in.Role != roleOwner || !nameOK.MatchString(body.As) {
			http.Error(w, "Only the machine itself posts as an agent.", http.StatusForbidden)
			return
		}
		by, byAgent = "agent "+body.As, true
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	var to []*agent
	why := ""
	switch body.Mode {
	case "compare":
		for _, id := range r.order {
			if id != body.Skip && in.may(r.agents[id]) {
				to = append(to, r.agents[id])
			}
		}
		why = "every agent, side by side"
	case "pick":
		for _, id := range r.order {
			a := r.agents[id]
			for _, n := range body.To {
				if id != body.Skip && in.may(a) && (n == id || strings.EqualFold(n, a.Name)) {
					to = append(to, a)
					break
				}
			}
		}
		why = "chosen by " + by
	default:
		body.Mode = "auto"
		to, why = r.route(title+"\n"+text, body.Skip, in.may)
	}
	if len(to) == 0 {
		http.Error(w, "No agent you can reach is here to take it.", http.StatusConflict)
		return
	}

	r.nextTask++
	t := &task{ID: r.nextTask, Title: title, Body: text, By: by, ByAgent: byAgent,
		Created: time.Now(), Mode: body.Mode, Why: why}
	exe, _ := os.Executable()
	if exe == "" {
		exe = "huddle"
	}
	for _, a := range to {
		t.Assignees = append(t.Assignees, assignee{Agent: a.ID, Name: a.Name, Model: r.modelOf(a), State: map[bool]string{false: stQueued, true: stHeld}[in.held()]})
		msg := title
		if text != "" {
			msg += "\n" + text
		}
		msg += fmt.Sprintf("\nWhen you finish, report back by running: %s report %d \"what you did or found\"  (if you need a person to decide something first: %s report %d --needs \"your question\")", exe, t.ID, exe, t.ID)
		r.nextID++
		a.queue = append(a.queue, message{ID: r.nextID, From: by, To: a.ID, ToName: a.Name, Text: msg,
			At: time.Now(), Agent: byAgent, TaskID: t.ID, Held: in.held()})
	}
	r.tasks = append(r.tasks, t)
	if len(r.tasks) > maxTasks {
		r.tasks = r.tasks[len(r.tasks)-maxTasks:]
	}
	r.dirty = true
	r.version++
	log.Printf("task %d from %s routed to %d agent(s): %s", t.ID, by, len(to), why)
	w.Header().Set("Content-Type", "text/plain")
	fmt.Fprintf(w, "%d", t.ID)
}

// handleApprove is the owner's yes to one held message, or to every held
// message of one task. The owner's no is the ordinary remove.
func (r *room) handleApprove(w http.ResponseWriter, req *http.Request) {
	var body struct{ ID, Task int }
	in := r.post(w, req, &body)
	if in == nil {
		return
	}
	if in.Role != roleOwner {
		http.Error(w, "Only the owner approves.", http.StatusForbidden)
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, a := range r.agents {
		for i := range a.queue {
			m := &a.queue[i]
			if !m.Held || !(m.ID == body.ID || (body.Task != 0 && m.TaskID == body.Task)) {
				continue
			}
			m.Held = false
			if m.TaskID != 0 {
				r.setState(m.TaskID, a.ID, stQueued)
			}
			log.Printf("owner approved message %d from %s to %s", m.ID, m.From, m.ToName)
			r.version++
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleReport is an agent reaching back: its answer lands on the task.
func (r *room) handleReport(w http.ResponseWriter, req *http.Request) {
	var body struct {
		ID         int
		Text, Skip string
		Needs      bool
	}
	in := r.post(w, req, &body)
	if in == nil {
		return
	}
	if in.Role != roleOwner {
		http.Error(w, "Reports come from the agents on the machine.", http.StatusForbidden)
		return
	}
	text := clean(body.Text)
	if text == "" || len(text) > 4*maxText {
		http.Error(w, "A report is 1 to 16000 characters.", http.StatusBadRequest)
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	t := r.taskByID(body.ID)
	if t == nil {
		http.Error(w, fmt.Sprintf("There is no task %d.", body.ID), http.StatusNotFound)
		return
	}
	for i := range t.Assignees {
		as := &t.Assignees[i]
		if as.Agent != body.Skip {
			continue
		}
		as.Report = &report{Text: text, At: time.Now(), Needs: body.Needs}
		as.State = stDone
		if body.Needs {
			as.State = stNeeds
		}
		r.recent = append(r.recent, message{From: "agent " + as.Name, ToName: fmt.Sprintf("task #%d", t.ID),
			Text: text, At: time.Now(), Agent: true, TaskID: t.ID})
		if len(r.recent) > keepRecent {
			r.recent = r.recent[len(r.recent)-keepRecent:]
		}
		r.dirty = true
		r.version++
		log.Printf("report on task %d from agent %s", t.ID, as.Name)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Error(w, fmt.Sprintf("Task %d was not given to this window.", body.ID), http.StatusNotFound)
}

func (r *room) handleTaskDelete(w http.ResponseWriter, req *http.Request) {
	var body struct{ ID int }
	in := r.post(w, req, &body)
	if in == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, t := range r.tasks {
		if t.ID != body.ID {
			continue
		}
		if in.Role != roleOwner && (t.ByAgent || t.By != in.Name) {
			http.Error(w, "Only the owner or whoever asked can remove a task.", http.StatusForbidden)
			return
		}
		r.tasks = append(r.tasks[:i], r.tasks[i+1:]...)
		for _, a := range r.agents {
			kept := a.queue[:0]
			for _, m := range a.queue {
				if m.TaskID != body.ID {
					kept = append(kept, m)
				}
			}
			a.queue = kept
		}
		r.dirty = true
		r.version++
		break
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- commands the owner and the agents run on the machine ----

// paneIdentity says which agent window this process is in, if any.
func paneIdentity() (id, name string) {
	pane := os.Getenv("TMUX_PANE")
	if pane == "" {
		return "", ""
	}
	out, err := tmux("display-message", "-p", "-t", pane, "#{session_name}:#{window_index}\t#{window_name}")
	if err != nil {
		return "", ""
	}
	if f := strings.SplitN(strings.TrimSpace(out), "\t", 2); len(f) == 2 {
		return f[0], f[1]
	}
	return "", ""
}

func ownerPost(st store, path string, body any) (string, error) {
	v, _ := st.load()
	var owner *invite
	for i := range v {
		if v[i].Role == roleOwner {
			owner = &v[i]
		}
	}
	if owner == nil {
		return "", errors.New("no huddle is set up here; run huddle serve first")
	}
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest(http.MethodPost, baseURL(st)+path, strings.NewReader(string(b)))
	req.Header.Set("X-Huddle", "1")
	req.AddCookie(&http.Cookie{Name: cookieName, Value: owner.Token})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", errors.New("the huddle is not running; start it with huddle serve")
	}
	defer resp.Body.Close()
	msg, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		return "", errors.New(strings.TrimSpace(string(msg)))
	}
	return strings.TrimSpace(string(msg)), nil
}

func cmdTask(st store, args []string) error {
	fs := flag.NewFlagSet("task", flag.ExitOnError)
	to := fs.String("to", "", "agents to give it to, comma-separated (default: route it)")
	compare := fs.Bool("compare", false, "give it to every agent and set their answers side by side")
	fs.Parse(args)
	if fs.NArg() < 1 {
		return errors.New("usage: huddle task [--to AGENT,AGENT | --compare] TITLE [DETAILS]")
	}
	id, name := paneIdentity()
	body := map[string]any{"title": fs.Arg(0), "body": strings.Join(fs.Args()[1:], " "), "as": name, "skip": id, "mode": "auto"}
	if *compare {
		body["mode"] = "compare"
	} else if *to != "" {
		body["mode"], body["to"] = "pick", strings.Split(*to, ",")
	}
	n, err := ownerPost(st, "/task", body)
	if err != nil {
		return err
	}
	fmt.Printf("Task %s is on the board.\n", n)
	return nil
}

func cmdReport(st store, args []string) error {
	needs := false
	var rest []string
	for _, a := range args {
		if a == "--needs" {
			needs = true
		} else {
			rest = append(rest, a)
		}
	}
	if len(rest) < 2 {
		return errors.New("usage: huddle report TASK [--needs] TEXT")
	}
	n, err := strconv.Atoi(strings.TrimPrefix(rest[0], "#"))
	if err != nil {
		return errors.New("the first word is the task's number")
	}
	id, _ := paneIdentity()
	if id == "" {
		return errors.New("run huddle report from the agent's own window")
	}
	if _, err := ownerPost(st, "/report", map[string]any{"id": n, "text": strings.Join(rest[1:], " "), "needs": needs, "skip": id}); err != nil {
		return err
	}
	fmt.Printf("Reported on task %d.\n", n)
	return nil
}

func cmdRoute(st store, args []string) error {
	var rules []rule
	st.readJSON("routes.json", &rules)
	switch {
	case len(args) == 0:
		if len(rules) == 0 {
			fmt.Println("No rules: a task goes to the least busy agent. Add one: huddle route 'research|compare|why' research")
		}
		for i, ru := range rules {
			fmt.Printf("%d. %-40s -> %s\n", i+1, ru.Pattern, strings.Join(ru.To, ", "))
		}
		return nil
	case args[0] == "rm" && len(args) == 2:
		n, err := strconv.Atoi(args[1])
		if err != nil || n < 1 || n > len(rules) {
			return errors.New("usage: huddle route rm NUMBER")
		}
		return st.writeJSON("routes.json", append(rules[:n-1], rules[n:]...))
	case len(args) == 2:
		if _, err := regexp.Compile("(?i)" + args[0]); err != nil {
			return fmt.Errorf("that pattern does not parse: %v", err)
		}
		rules = append(rules, rule{Pattern: args[0], To: strings.Split(args[1], ",")})
		if err := st.writeJSON("routes.json", rules); err != nil {
			return err
		}
		fmt.Printf("A task that matches %q goes to %s.\n", args[0], strings.Join(rules[len(rules)-1].To, " and "))
		return nil
	}
	return errors.New("usage: huddle route | huddle route PATTERN AGENT[,AGENT] | huddle route rm NUMBER")
}

func cmdLabel(st store, args []string) error {
	if len(args) < 2 {
		return errors.New(`usage: huddle label AGENT MODEL   (huddle label research "Opus 5.5")`)
	}
	labels := map[string]string{}
	st.readJSON("labels.json", &labels)
	labels[strings.ToLower(args[0])] = strings.Join(args[1:], " ")
	return st.writeJSON("labels.json", labels)
}
