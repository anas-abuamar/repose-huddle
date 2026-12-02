// huddle: several people watch every agent window on one machine and take
// turns prompting them, and the agents can message each other. Messages
// are queued per agent, delivered one at a time when that agent is quiet,
// and each is prefixed with its sender's name.
//
// A prototype of the shape in repose's parked proposal "Two people, one
// agent". It runs beside repose on the machine and changes nothing in it.
package main

import (
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

//go:embed page.html
var page []byte

// The three faces repose's pages use, with their OFL licences, served from
// here so the page asks no third party for a font.
//
//go:embed fonts
var fonts embed.FS

const (
	roleOwner  = "owner"
	rolePrompt = "prompt"
	roleWatch  = "watch"

	maxText     = 4000
	maxPerUser  = 10
	keepRecent  = 40
	cookieName  = "huddle"
	pollEvery   = 400 * time.Millisecond
	pasteBuffer = "huddle"
)

// ---- invites: who may come in, and as what ----

type invite struct {
	Name    string    `json:"name"`
	Role    string    `json:"role"`
	Token   string    `json:"token"`
	Created time.Time `json:"created"`
	// Approve: what this person sends waits for the owner's yes.
	Approve bool `json:"approve,omitempty"`
	// Agents: the only agents this person sees and reaches; empty is all.
	Agents []string `json:"agents,omitempty"`
}

// may says whether this person sees and reaches an agent.
func (in *invite) may(a *agent) bool {
	if len(in.Agents) == 0 || in.Role == roleOwner {
		return true
	}
	for _, n := range in.Agents {
		if strings.EqualFold(n, a.Name) {
			return true
		}
	}
	return false
}

// held says whether what this person sends waits for approval.
func (in *invite) held() bool { return in.Approve && in.Role != roleOwner }

type store struct{ dir string }

func (s store) path() string { return filepath.Join(s.dir, "invites.json") }

func (s store) load() ([]invite, error) {
	b, err := os.ReadFile(s.path())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var v []invite
	return v, json.Unmarshal(b, &v)
}

func (s store) save(v []invite) error {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(v, "", "  ")
	tmp := s.path() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path())
}

func (s store) byToken(tok string) *invite {
	if tok == "" {
		return nil
	}
	v, _ := s.load()
	for i := range v {
		if subtle.ConstantTimeCompare([]byte(v[i].Token), []byte(tok)) == 1 {
			return &v[i]
		}
	}
	return nil
}

var nameOK = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 _.-]{0,31}$`)

func newToken() string {
	b := make([]byte, 20)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// ---- the shared room: every agent window on the machine ----

type message struct {
	ID     int       `json:"id"`
	From   string    `json:"from"`
	To     string    `json:"to"`     // the agent's id, SESSION:WINDOW
	ToName string    `json:"toName"` // its window name
	Text   string    `json:"text"`
	At     time.Time `json:"at"`
	Agent  bool      `json:"agent"` // sent by another agent, not a person
	TaskID int       `json:"taskId,omitempty"`
	Held   bool      `json:"held,omitempty"` // waiting for the owner to approve
}

// agent is one tmux window with a coding agent in it.
type agent struct {
	ID   string
	Name string
	Cmd  string

	screen     string
	lastChange time.Time
	idle       bool
	queue      []message
}

type room struct {
	st      store
	session string // "" for every session
	shells  bool   // also share windows that are a plain shell
	quiet   time.Duration
	ready   *regexp.Regexp // nil: a still screen is enough

	mu      sync.Mutex
	agents  map[string]*agent
	order   []string
	recent  []message
	nextID  int
	viewers map[string]int
	version int

	tasks    []*task
	nextTask int
	dirty    bool // tasks changed since they were last written
	routes   []rule
	labels   map[string]string
	cfgKey   string
}

func tmux(args ...string) (string, error) {
	out, err := exec.Command("tmux", args...).CombinedOutput()
	return string(out), err
}

// A message typed into a plain shell would run as a command, which is a
// far larger grant than prompting an agent. Shell windows are not shared.
var shellCmds = map[string]bool{"bash": true, "sh": true, "zsh": true, "fish": true, "dash": true, "ksh": true, "tmux": true}

type window struct{ id, name, cmd string }

func (r *room) windows() []window {
	out, err := tmux("list-windows", "-a", "-F", "#{session_name}:#{window_index}\t#{window_name}\t#{pane_current_command}")
	if err != nil {
		return nil
	}
	var ws []window
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.SplitN(line, "\t", 3)
		if len(f) != 3 {
			continue
		}
		if r.session != "" && !strings.HasPrefix(f[0], r.session+":") {
			continue
		}
		if shellCmds[f[2]] && !r.shells {
			continue
		}
		ws = append(ws, window{f[0], f[1], f[2]})
	}
	return ws
}

// clean drops every control character but newline and tab, so a message
// cannot carry an escape sequence (the end of a bracketed paste, say) into
// the agent's terminal.
func clean(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r == '\n' || r == '\t' || (r >= 0x20 && r != 0x7f && !(r >= 0x80 && r < 0xa0)) {
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}

func deliver(m message) error {
	text := fmt.Sprintf("[from %s] %s", m.From, m.Text)
	if m.TaskID != 0 {
		text = fmt.Sprintf("[task #%d from %s] %s", m.TaskID, m.From, m.Text)
	}
	if out, err := tmux("set-buffer", "-b", pasteBuffer, "--", text); err != nil {
		return fmt.Errorf("set-buffer: %v: %s", err, out)
	}
	if out, err := tmux("paste-buffer", "-p", "-d", "-b", pasteBuffer, "-t", m.To); err != nil {
		return fmt.Errorf("paste-buffer: %v: %s", err, out)
	}
	time.Sleep(200 * time.Millisecond)
	if out, err := tmux("send-keys", "-t", m.To, "Enter"); err != nil {
		return fmt.Errorf("send-keys: %v: %s", err, out)
	}
	return nil
}

// tick reads every agent window, decides which agents are quiet, and hands
// each quiet one the next message waiting for it.
func (r *room) tick() {
	ws := r.windows()
	screens := make(map[string]string, len(ws))
	for _, w := range ws {
		if out, err := tmux("capture-pane", "-p", "-t", w.id); err == nil {
			screens[w.id] = strings.TrimRight(out, "\n")
		}
	}
	now := time.Now()

	invites, _ := r.st.load()
	live := map[string]bool{}
	for _, in := range invites {
		if in.Role != roleWatch {
			live[in.Name] = true
		}
	}

	var routes []rule
	labels := map[string]string{}
	r.st.readJSON("routes.json", &routes)
	r.st.readJSON("labels.json", &labels)
	key := fmt.Sprint(routes, labels)

	r.mu.Lock()
	defer r.mu.Unlock()
	defer func() {
		if r.dirty {
			r.st.writeJSON("tasks.json", r.tasks)
			r.dirty = false
		}
	}()
	if key != r.cfgKey {
		r.routes, r.labels, r.cfgKey = routes, labels, key
		r.version++
	}

	// Windows come and go: a closed one takes its waiting messages with it.
	seen := map[string]bool{}
	var order []string
	for _, w := range ws {
		scr, ok := screens[w.id]
		if !ok {
			continue
		}
		seen[w.id] = true
		order = append(order, w.id)
		a := r.agents[w.id]
		if a == nil {
			a = &agent{ID: w.id, lastChange: now}
			r.agents[w.id] = a
			r.version++
		}
		if a.Name != w.name || a.Cmd != w.cmd {
			a.Name, a.Cmd = w.name, w.cmd
			r.version++
		}
		if scr != a.screen {
			a.screen, a.lastChange = scr, now
			r.version++
		}
	}
	for id := range r.agents {
		if !seen[id] {
			r.agentGone(id)
			delete(r.agents, id)
			r.version++
		}
	}
	r.order = order

	for _, id := range order {
		a := r.agents[id]
		// A revoked person's waiting messages leave with them.
		kept := a.queue[:0]
		for _, m := range a.queue {
			if m.Agent || live[m.From] {
				kept = append(kept, m)
			}
		}
		if len(kept) != len(a.queue) {
			r.version++
		}
		a.queue = kept

		// A still screen is not always a waiting agent: a dialog stands
		// still too, and Enter would answer it. --ready names what the
		// agent's own prompt looks like.
		idle := now.Sub(a.lastChange) >= r.quiet && (r.ready == nil || r.ready.MatchString(a.screen))
		if idle != a.idle {
			a.idle = idle
			r.version++
		}
		if !idle || len(a.queue) == 0 {
			continue
		}
		// The first message that is not waiting for approval; held ones do
		// not block the rest.
		next := -1
		for i := range a.queue {
			if !a.queue[i].Held {
				next = i
				break
			}
		}
		if next < 0 {
			continue
		}
		m := a.queue[next]
		a.queue = append(a.queue[:next:next], a.queue[next+1:]...)
		// The message text is never logged: only who, to whom and when.
		if err := deliver(m); err != nil {
			log.Printf("delivery failed for message %d from %s to %s: %v", m.ID, m.From, m.ToName, err)
		} else {
			log.Printf("delivered message %d from %s to %s", m.ID, m.From, m.ToName)
			m.At = now
			if m.TaskID != 0 {
				r.setState(m.TaskID, m.To, stWorking)
			}
			r.recent = append(r.recent, m)
			if len(r.recent) > keepRecent {
				r.recent = r.recent[len(r.recent)-keepRecent:]
			}
		}
		// The agent now has a turn to run: wait for its next quiet stretch.
		a.lastChange, a.idle = time.Now(), false
		r.version++
	}
}

type agentView struct {
	ID     string    `json:"id"`
	Name   string    `json:"name"`
	Cmd    string    `json:"cmd"`
	Model  string    `json:"model"`
	State  string    `json:"state"`
	Screen string    `json:"screen"`
	Queue  []message `json:"queue"`
}

type snapshot struct {
	Agents  []agentView `json:"agents"`
	Recent  []message   `json:"recent"`
	Tasks   []task      `json:"tasks"`
	Routes  []rule      `json:"routes"`
	Viewers []string    `json:"viewers"`
	Name    string      `json:"name"`
	Role    string      `json:"role"`
	Approve bool        `json:"approve"` // this person's messages wait for the owner
	Limited bool        `json:"limited"` // this person sees only some agents
}

func (r *room) snap(in *invite) (snapshot, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := snapshot{Name: in.Name, Role: in.Role, Agents: []agentView{}, Recent: []message{},
		Tasks: []task{}, Routes: append([]rule{}, r.routes...), Approve: in.held(),
		Limited: len(in.Agents) > 0 && in.Role != roleOwner}
	// A person limited to some agents sees nothing of the others: not
	// their screens, their queues, their tasks or their messages.
	seen := map[string]bool{}
	for _, id := range r.order {
		if in.may(r.agents[id]) {
			seen[id] = true
		}
	}
	for _, m := range r.recent {
		if !s.Limited || seen[m.To] || (!m.Agent && m.From == in.Name) {
			s.Recent = append(s.Recent, m)
		}
	}
	for _, t := range r.copyTasks() {
		if s.Limited {
			kept := t.Assignees[:0]
			for _, as := range t.Assignees {
				if seen[as.Agent] {
					kept = append(kept, as)
				}
			}
			if t.Assignees = kept; len(kept) == 0 {
				continue
			}
		}
		s.Tasks = append(s.Tasks, t)
	}
	for _, id := range r.order {
		a := r.agents[id]
		if !seen[id] {
			continue
		}
		v := agentView{ID: a.ID, Name: a.Name, Cmd: a.Cmd, Model: r.modelOf(a), State: "working", Screen: a.screen, Queue: append([]message{}, a.queue...)}
		if a.idle {
			v.State = "idle"
		}
		s.Agents = append(s.Agents, v)
	}
	for n, c := range r.viewers {
		if c > 0 {
			s.Viewers = append(s.Viewers, n)
		}
	}
	sort.Strings(s.Viewers)
	return s, r.version
}

func (r *room) presence(name string, d int) {
	r.mu.Lock()
	r.viewers[name] += d
	r.version++
	r.mu.Unlock()
}

// ---- http ----

func (r *room) who(req *http.Request) *invite {
	c, err := req.Cookie(cookieName)
	if err != nil {
		return nil
	}
	return r.st.byToken(c.Value)
}

func (r *room) handleIndex(w http.ResponseWriter, req *http.Request) {
	if req.URL.Path != "/" {
		http.NotFound(w, req)
		return
	}
	// An invite link carries the token once; it moves into a cookie so it
	// does not stay in the address bar or the history.
	if t := req.URL.Query().Get("t"); t != "" {
		if r.st.byToken(t) != nil {
			http.SetCookie(w, &http.Cookie{Name: cookieName, Value: t, Path: "/",
				HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: 30 * 24 * 3600})
		}
		http.Redirect(w, req, "/", http.StatusSeeOther)
		return
	}
	if r.who(req) == nil {
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprintln(w, "This huddle needs an invite link. Ask the owner for one; if you had one, it was revoked.")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Write(page)
}

func (r *room) handleEvents(w http.ResponseWriter, req *http.Request) {
	in := r.who(req)
	fl, ok := w.(http.Flusher)
	if in == nil || !ok {
		http.Error(w, "no invite", http.StatusUnauthorized)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	r.presence(in.Name, 1)
	defer r.presence(in.Name, -1)

	tok := in.Token
	sent := -1
	t := time.NewTicker(pollEvery)
	defer t.Stop()
	beat := 0
	for {
		// Revocation ends the stream at the next tick.
		cur := r.st.byToken(tok)
		if cur == nil {
			fmt.Fprint(w, "event: revoked\ndata: {}\n\n")
			fl.Flush()
			return
		}
		s, v := r.snap(cur)
		if v != sent {
			b, _ := json.Marshal(s)
			fmt.Fprintf(w, "data: %s\n\n", b)
			fl.Flush()
			sent, beat = v, 0
		} else if beat++; beat >= 50 {
			fmt.Fprint(w, ": keep-alive\n\n")
			fl.Flush()
			beat = 0
		}
		select {
		case <-req.Context().Done():
			return
		case <-t.C:
		}
	}
}

// post guards the two routes that change something: a valid invite, and a
// header a cross-site form cannot set.
func (r *room) post(w http.ResponseWriter, req *http.Request, v any) *invite {
	in := r.who(req)
	if in == nil {
		http.Error(w, "no invite", http.StatusUnauthorized)
		return nil
	}
	if req.Method != http.MethodPost || req.Header.Get("X-Huddle") != "1" {
		http.Error(w, "bad request", http.StatusBadRequest)
		return nil
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, req.Body, 64<<10)).Decode(v); err != nil {
		http.Error(w, "bad body", http.StatusBadRequest)
		return nil
	}
	return in
}

// handleSay queues a message for one agent, or for every agent with "*".
// The owner's own processes (the `huddle tell` an agent runs) may name the
// agent the message comes from.
func (r *room) handleSay(w http.ResponseWriter, req *http.Request) {
	var body struct{ To, Text, As, Skip string }
	in := r.post(w, req, &body)
	if in == nil {
		return
	}
	if in.Role == roleWatch {
		http.Error(w, "Your invite is watch-only.", http.StatusForbidden)
		return
	}
	text := clean(body.Text)
	if text == "" || len(text) > maxText {
		http.Error(w, fmt.Sprintf("A message is 1 to %d characters.", maxText), http.StatusBadRequest)
		return
	}
	from, fromAgent := in.Name, false
	if body.As != "" {
		if in.Role != roleOwner || !nameOK.MatchString(body.As) {
			http.Error(w, "Only the machine itself sends as an agent.", http.StatusForbidden)
			return
		}
		from, fromAgent = "agent "+body.As, true
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	var to []*agent
	for _, id := range r.order {
		a := r.agents[id]
		if id == body.Skip || !in.may(a) {
			continue
		}
		if body.To == "*" || body.To == id || strings.EqualFold(body.To, a.Name) {
			to = append(to, a)
		}
	}
	if len(to) == 0 {
		var names []string
		for _, id := range r.order {
			if in.may(r.agents[id]) {
				names = append(names, r.agents[id].Name)
			}
		}
		http.Error(w, fmt.Sprintf("No agent is called %q. Here: %s.", body.To, strings.Join(names, ", ")), http.StatusNotFound)
		return
	}
	for _, a := range to {
		n := 0
		for _, m := range a.queue {
			if m.From == from {
				n++
			}
		}
		if n >= maxPerUser {
			http.Error(w, fmt.Sprintf("%s already has %d of your messages waiting.", a.Name, maxPerUser), http.StatusTooManyRequests)
			return
		}
	}
	for _, a := range to {
		r.nextID++
		a.queue = append(a.queue, message{ID: r.nextID, From: from, To: a.ID, ToName: a.Name, Text: text, At: time.Now(), Agent: fromAgent, Held: in.held()})
		log.Printf("queued message %d from %s to %s", r.nextID, from, a.Name)
	}
	r.version++
	w.WriteHeader(http.StatusNoContent)
}

func (r *room) handleCancel(w http.ResponseWriter, req *http.Request) {
	var body struct{ ID int }
	in := r.post(w, req, &body)
	if in == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, a := range r.agents {
		for i, m := range a.queue {
			if m.ID != body.ID {
				continue
			}
			if in.Role != roleOwner && (m.Agent || m.From != in.Name) {
				http.Error(w, "Only the owner or the sender can remove this.", http.StatusForbidden)
				return
			}
			a.queue = append(a.queue[:i], a.queue[i+1:]...)
			r.version++
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- commands ----

func stateDir() string {
	if d := os.Getenv("HUDDLE_DIR"); d != "" {
		return d
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".huddle")
}

func baseURL(st store) string {
	if b, err := os.ReadFile(filepath.Join(st.dir, "addr")); err == nil {
		return strings.TrimSpace(string(b))
	}
	return "http://localhost:7400"
}

func link(st store, in invite) string { return baseURL(st) + "/?t=" + in.Token }

func addInvite(st store, name, role string) (invite, error) {
	if !nameOK.MatchString(name) {
		return invite{}, errors.New("a name is 1 to 32 letters, digits, spaces, dots, dashes or underscores")
	}
	v, err := st.load()
	if err != nil {
		return invite{}, err
	}
	for _, in := range v {
		if strings.EqualFold(in.Name, name) {
			return invite{}, fmt.Errorf("%s already has an invite; revoke it first", in.Name)
		}
	}
	in := invite{Name: name, Role: role, Token: newToken(), Created: time.Now().UTC()}
	return in, st.save(append(v, in))
}

func cmdServe(st store, args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	session := fs.String("session", "", "share only this tmux session's windows (default: every session)")
	shells := fs.Bool("shells", false, "also share windows running a plain shell; a message there runs as a command")
	addr := fs.String("addr", "127.0.0.1:7400", "address to listen on")
	quiet := fs.Duration("quiet", 3*time.Second, "how long an agent's screen must stand still before its next message goes in")
	ready := fs.String("ready", "", "regular expression a screen must match before a message goes in, for example the agent's prompt footer")
	owner := fs.String("owner", os.Getenv("USER"), "your name in the huddle")
	fs.Parse(args)

	var readyRE *regexp.Regexp
	if *ready != "" {
		re, err := regexp.Compile(*ready)
		if err != nil {
			return fmt.Errorf("--ready: %v", err)
		}
		readyRE = re
	}
	if err := os.MkdirAll(st.dir, 0o700); err != nil {
		return err
	}
	port := (*addr)[strings.LastIndex(*addr, ":")+1:]
	os.WriteFile(filepath.Join(st.dir, "addr"), []byte("http://localhost:"+port+"\n"), 0o600)

	v, err := st.load()
	if err != nil {
		return err
	}
	var me *invite
	for i := range v {
		if v[i].Role == roleOwner {
			me = &v[i]
		}
	}
	if me == nil {
		in, err := addInvite(st, *owner, roleOwner)
		if err != nil {
			return err
		}
		me = &in
	}

	r := &room{st: st, session: *session, shells: *shells, quiet: *quiet, ready: readyRE,
		agents: map[string]*agent{}, viewers: map[string]int{}}
	r.loadTasks()
	ws := r.windows()
	go func() {
		for {
			r.tick()
			time.Sleep(pollEvery)
		}
	}()

	mux := http.NewServeMux()
	mux.HandleFunc("/", r.handleIndex)
	mux.HandleFunc("/events", r.handleEvents)
	mux.Handle("/fonts/", http.FileServerFS(fonts))
	mux.HandleFunc("/say", r.handleSay)
	mux.HandleFunc("/cancel", r.handleCancel)
	mux.HandleFunc("/approve", r.handleApprove)
	mux.HandleFunc("/task", r.handleTask)
	mux.HandleFunc("/report", r.handleReport)
	mux.HandleFunc("/task/delete", r.handleTaskDelete)

	if len(ws) == 0 {
		fmt.Println("No agent window yet: start an agent in a tmux window and it appears.")
	}
	for _, w := range ws {
		fmt.Printf("Sharing %-12s %s (%s)\n", w.name, w.id, w.cmd)
	}
	fmt.Printf("Your link (owner, %s): %s\nInvite someone: huddle invite NAME [--role watch]\n", me.Name, link(st, *me))
	return http.ListenAndServe(*addr, mux)
}

// cmdTell is how an agent talks to another agent: `huddle tell research
// "what did you find?"` from inside a tmux window. The message joins the
// same visible queue as a person's, signed with the sending window's name.
func cmdTell(st store, args []string) error {
	if len(args) < 2 {
		return errors.New("usage: huddle tell AGENT|all MESSAGE")
	}
	v, _ := st.load()
	var owner *invite
	for i := range v {
		if v[i].Role == roleOwner {
			owner = &v[i]
		}
	}
	if owner == nil {
		return errors.New("no huddle is set up here; run huddle serve first")
	}
	body := map[string]string{"to": args[0], "text": strings.Join(args[1:], " ")}
	if body["to"] == "all" {
		body["to"] = "*"
	}
	if pane := os.Getenv("TMUX_PANE"); pane != "" {
		if out, err := tmux("display-message", "-p", "-t", pane, "#{session_name}:#{window_index}\t#{window_name}"); err == nil {
			if f := strings.SplitN(strings.TrimSpace(out), "\t", 2); len(f) == 2 {
				body["skip"], body["as"] = f[0], f[1]
			}
		}
	}
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest(http.MethodPost, baseURL(st)+"/say", strings.NewReader(string(b)))
	req.Header.Set("X-Huddle", "1")
	req.AddCookie(&http.Cookie{Name: cookieName, Value: owner.Token})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return errors.New("the huddle is not running; start it with huddle serve")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		msg, _ := io.ReadAll(resp.Body)
		return errors.New(strings.TrimSpace(string(msg)))
	}
	fmt.Println("Queued. It goes in when the agent is ready; the answer comes in its own window.")
	return nil
}

func cmdInvite(st store, args []string) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return errors.New("usage: huddle invite NAME [--role prompt|watch] [--approve] [--agents A,B]")
	}
	fs := flag.NewFlagSet("invite", flag.ExitOnError)
	role := fs.String("role", rolePrompt, "prompt (watch and send messages) or watch")
	approve := fs.Bool("approve", false, "hold what they send until you approve it")
	agents := fs.String("agents", "", "the only agents they see and reach, comma-separated (default: all)")
	fs.Parse(args[1:])
	if *role != rolePrompt && *role != roleWatch {
		return errors.New("a role is prompt or watch")
	}
	in, err := addInvite(st, args[0], *role)
	if err != nil {
		return err
	}
	in.Approve = *approve && *role == rolePrompt
	for _, n := range strings.Split(*agents, ",") {
		if n = strings.TrimSpace(n); n != "" {
			in.Agents = append(in.Agents, n)
		}
	}
	if in.Approve || len(in.Agents) > 0 {
		v, _ := st.load()
		for i := range v {
			if v[i].Token == in.Token {
				v[i] = in
			}
		}
		if err := st.save(v); err != nil {
			return err
		}
	}
	fmt.Printf("%s may %s.\n", in.Name, describe(in))
	fmt.Printf("Send them this link; anyone who has it comes in as %s:\n%s\n", in.Name, link(st, in))
	return nil
}

func cmdRevoke(st store, args []string) error {
	if len(args) != 1 {
		return errors.New("usage: huddle revoke NAME")
	}
	v, err := st.load()
	if err != nil {
		return err
	}
	for i, in := range v {
		if strings.EqualFold(in.Name, args[0]) {
			if in.Role == roleOwner {
				return errors.New("that is the owner's own invite")
			}
			if err := st.save(append(v[:i], v[i+1:]...)); err != nil {
				return err
			}
			fmt.Printf("%s is out: their page closes and their waiting messages are dropped.\n", in.Name)
			return nil
		}
	}
	return fmt.Errorf("nobody named %s has an invite", args[0])
}

// describe says in words what an invite allows.
func describe(in invite) string {
	if in.Role == roleOwner {
		return "do everything"
	}
	what := "watch"
	if in.Role == rolePrompt {
		what = "watch and send"
		if in.Approve {
			what = "watch, and send once you approve each message"
		}
	}
	if len(in.Agents) > 0 {
		return what + ", only " + strings.Join(in.Agents, " and ")
	}
	return what + ", every agent"
}

func cmdList(st store) error {
	v, err := st.load()
	if err != nil {
		return err
	}
	if len(v) == 0 {
		fmt.Println("No invites yet. Start with: huddle serve")
		return nil
	}
	for _, in := range v {
		fmt.Printf("%-16s %-7s since %s  %s\n", in.Name, in.Role, in.Created.Local().Format("2006-01-02 15:04"), describe(in))
	}
	return nil
}

func main() {
	log.SetFlags(log.Ltime)
	st := store{dir: stateDir()}
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: huddle serve | invite NAME | revoke NAME | list | link NAME | tell AGENT MESSAGE | task TITLE | report TASK TEXT | route | label AGENT MODEL")
		os.Exit(2)
	}
	var err error
	switch cmd, args := os.Args[1], os.Args[2:]; cmd {
	case "serve":
		err = cmdServe(st, args)
	case "invite":
		err = cmdInvite(st, args)
	case "revoke":
		err = cmdRevoke(st, args)
	case "task":
		err = cmdTask(st, args)
	case "report":
		err = cmdReport(st, args)
	case "route":
		err = cmdRoute(st, args)
	case "label":
		err = cmdLabel(st, args)
	case "tell":
		err = cmdTell(st, args)
	case "list":
		err = cmdList(st)
	case "link":
		err = errors.New("usage: huddle link NAME")
		if len(args) == 1 {
			v, _ := st.load()
			err = fmt.Errorf("nobody named %s has an invite", args[0])
			for _, in := range v {
				if strings.EqualFold(in.Name, args[0]) {
					fmt.Println(link(st, in))
					err = nil
				}
			}
		}
	default:
		err = fmt.Errorf("unknown command %q", cmd)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "huddle:", err)
		os.Exit(1)
	}
}
