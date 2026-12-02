// huddle: several people watch one agent's tmux window and take turns
// prompting it. Prompts are queued, delivered one at a time when the agent
// is quiet, and each is prefixed with its sender's name.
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
	keepRecent  = 20
	cookieName  = "huddle"
	pollEvery   = 300 * time.Millisecond
	pasteBuffer = "huddle"
)

// ---- invites: who may come in, and as what ----

type invite struct {
	Name    string    `json:"name"`
	Role    string    `json:"role"`
	Token   string    `json:"token"`
	Created time.Time `json:"created"`
}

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

// ---- the shared room ----

type message struct {
	ID   int       `json:"id"`
	From string    `json:"from"`
	Text string    `json:"text"`
	At   time.Time `json:"at"`
}

type room struct {
	st     store
	target string
	quiet  time.Duration
	ready  *regexp.Regexp // nil: a still screen is enough

	mu         sync.Mutex
	screen     string
	gone       bool
	lastChange time.Time
	idle       bool
	queue      []message
	recent     []message
	nextID     int
	viewers    map[string]int
	version    int
}

func tmux(args ...string) (string, error) {
	out, err := exec.Command("tmux", args...).CombinedOutput()
	return string(out), err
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

func (r *room) deliver(m message) error {
	text := fmt.Sprintf("[from %s] %s", m.From, m.Text)
	if out, err := tmux("set-buffer", "-b", pasteBuffer, "--", text); err != nil {
		return fmt.Errorf("set-buffer: %v: %s", err, out)
	}
	if out, err := tmux("paste-buffer", "-p", "-d", "-b", pasteBuffer, "-t", r.target); err != nil {
		return fmt.Errorf("paste-buffer: %v: %s", err, out)
	}
	time.Sleep(200 * time.Millisecond)
	if out, err := tmux("send-keys", "-t", r.target, "Enter"); err != nil {
		return fmt.Errorf("send-keys: %v: %s", err, out)
	}
	return nil
}

// tick reads the window, decides whether the agent is quiet, and hands it
// the next queued message when it is.
func (r *room) tick() {
	out, err := tmux("capture-pane", "-p", "-t", r.target)
	now := time.Now()

	invites, _ := r.st.load()
	live := map[string]bool{}
	for _, in := range invites {
		if in.Role != roleWatch {
			live[in.Name] = true
		}
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	// A revoked person's queued messages leave with them.
	kept := r.queue[:0]
	for _, m := range r.queue {
		if live[m.From] {
			kept = append(kept, m)
		}
	}
	if len(kept) != len(r.queue) {
		r.version++
	}
	r.queue = kept

	if err != nil {
		if !r.gone {
			r.gone, r.idle, r.version = true, false, r.version+1
			r.screen = "The window " + r.target + " is not there."
		}
		return
	}
	out = strings.TrimRight(out, "\n")
	if r.gone || out != r.screen {
		r.gone, r.screen, r.lastChange = false, out, now
		r.version++
	}
	// A still screen is not always a waiting agent: a dialog stands still
	// too, and Enter would answer it. --ready names what the agent's own
	// prompt looks like.
	idle := now.Sub(r.lastChange) >= r.quiet && (r.ready == nil || r.ready.MatchString(out))
	if idle != r.idle {
		r.idle = idle
		r.version++
	}
	if !idle || len(r.queue) == 0 {
		return
	}
	m := r.queue[0]
	r.queue = r.queue[1:]
	// The message text is never logged: only who and when.
	if err := r.deliver(m); err != nil {
		log.Printf("delivery failed for message %d from %s: %v", m.ID, m.From, err)
	} else {
		log.Printf("delivered message %d from %s", m.ID, m.From)
		m.At = now
		r.recent = append(r.recent, m)
		if len(r.recent) > keepRecent {
			r.recent = r.recent[len(r.recent)-keepRecent:]
		}
	}
	// The agent now has a turn to run: wait for the next quiet stretch.
	r.lastChange, r.idle = time.Now(), false
	r.version++
}

type snapshot struct {
	Target  string    `json:"target"`
	State   string    `json:"state"`
	Screen  string    `json:"screen"`
	Queue   []message `json:"queue"`
	Recent  []message `json:"recent"`
	Viewers []string  `json:"viewers"`
	Name    string    `json:"name"`
	Role    string    `json:"role"`
}

func (r *room) snap(in *invite) (snapshot, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := snapshot{Target: r.target, Screen: r.screen, Name: in.Name, Role: in.Role,
		Queue: append([]message{}, r.queue...), Recent: append([]message{}, r.recent...)}
	switch {
	case r.gone:
		s.State = "gone"
	case r.idle:
		s.State = "idle"
	default:
		s.State = "working"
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

func (r *room) handleSay(w http.ResponseWriter, req *http.Request) {
	var body struct{ Text string }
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
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, m := range r.queue {
		if m.From == in.Name {
			n++
		}
	}
	if n >= maxPerUser {
		http.Error(w, "You already have 10 messages waiting.", http.StatusTooManyRequests)
		return
	}
	r.nextID++
	r.queue = append(r.queue, message{ID: r.nextID, From: in.Name, Text: text, At: time.Now()})
	r.version++
	log.Printf("queued message %d from %s", r.nextID, in.Name)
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
	for i, m := range r.queue {
		if m.ID != body.ID {
			continue
		}
		if in.Role != roleOwner && m.From != in.Name {
			http.Error(w, "Only the owner or the sender can remove this.", http.StatusForbidden)
			return
		}
		r.queue = append(r.queue[:i], r.queue[i+1:]...)
		r.version++
		break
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
	target := fs.String("target", "", "tmux window to share, as SESSION:WINDOW (default: the first window)")
	addr := fs.String("addr", "127.0.0.1:7400", "address to listen on")
	quiet := fs.Duration("quiet", 3*time.Second, "how long the screen must stand still before the next message goes in")
	ready := fs.String("ready", "", "regular expression the screen must match before a message goes in, for example the agent's prompt footer")
	owner := fs.String("owner", os.Getenv("USER"), "your name in the huddle")
	fs.Parse(args)

	if *target == "" {
		out, err := tmux("list-windows", "-a", "-F", "#{session_name}:#{window_index}")
		if err != nil || strings.TrimSpace(out) == "" {
			return errors.New("no tmux window found; pass --target SESSION:WINDOW")
		}
		*target = strings.Fields(out)[0]
	}
	if _, err := tmux("capture-pane", "-p", "-t", *target); err != nil {
		return fmt.Errorf("tmux has no window %q", *target)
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

	var readyRE *regexp.Regexp
	if *ready != "" {
		re, err := regexp.Compile(*ready)
		if err != nil {
			return fmt.Errorf("--ready: %v", err)
		}
		readyRE = re
	}
	r := &room{st: st, target: *target, quiet: *quiet, ready: readyRE, viewers: map[string]int{}, lastChange: time.Now()}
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

	fmt.Printf("Sharing tmux window %s\nYour link (owner, %s): %s\nInvite someone: huddle invite NAME [--role watch]\n",
		*target, me.Name, link(st, *me))
	return http.ListenAndServe(*addr, mux)
}

func cmdInvite(st store, args []string) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return errors.New("usage: huddle invite NAME [--role prompt|watch]")
	}
	fs := flag.NewFlagSet("invite", flag.ExitOnError)
	role := fs.String("role", rolePrompt, "prompt (watch and send messages) or watch")
	fs.Parse(args[1:])
	if *role != rolePrompt && *role != roleWatch {
		return errors.New("a role is prompt or watch")
	}
	in, err := addInvite(st, args[0], *role)
	if err != nil {
		return err
	}
	fmt.Printf("%s may %s. Send them this link; anyone who has it comes in as %s:\n%s\n",
		in.Name, map[string]string{rolePrompt: "watch and send messages", roleWatch: "watch"}[in.Role], in.Name, link(st, in))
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
		fmt.Printf("%-20s %-7s since %s\n", in.Name, in.Role, in.Created.Local().Format("2006-01-02 15:04"))
	}
	return nil
}

func main() {
	log.SetFlags(log.Ltime)
	st := store{dir: stateDir()}
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: huddle serve | invite NAME | revoke NAME | list | link NAME")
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
