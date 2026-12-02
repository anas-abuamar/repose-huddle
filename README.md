# huddle

Several people watch one coding agent and take turns prompting it.

A prototype for [repose](https://repose.run), built to try out the shape
in its parked proposal "Two people, one agent"
(`docs/proposals/2026-11-11-two-people-one-agent.md` in `Heracraft/repose`).
It runs beside repose on a project's machine and changes nothing in it.

![The huddle page: the agent's screen on the left, the message box, queue and delivered list on the right](docs/screenshot.png)

The second picture is a watch-only invite in the dark theme:

![The same page for a watch-only person, dark theme](docs/screenshot-dark.png)

The page follows repose's design language (`docs/DESIGN-LANGUAGE.md`): its
colour tokens, serif headings, hairline rows, inverted-ink primary button
and near-black pane, in light and dark. The three typefaces in `fonts/`
are the ones repose serves, each under the SIL Open Font License (the
licence texts sit beside them). It does not use repose's logo or name
itself repose.

## What it does

- **Shared view.** Everyone with an invite sees the agent's tmux window
  live in a browser, and who else is there.
- **Turns, not typing over each other.** A message waits in a queue all
  can see. It is typed into the agent only when the agent's screen has
  stood still (3 s by default), one message per turn, in the order sent.
- **Attribution.** Each message reaches the agent as
  `[from Ana] add a login page`, so the agent and the others read who asked.
- **A grant per person, smaller than a team.** `prompt` may watch and send;
  `watch` may only watch. Nobody but the owner gets a shell, secrets, or
  anything outside this one window.
- **Revocation at once.** A revoked person's page closes within a second
  and their waiting messages are dropped.

## Use

```
go build -o huddle .
./huddle serve --target fix8:1        # the agent's tmux window; prints your owner link
./huddle invite Ana                   # prints Ana's link (watch and send)
./huddle invite Sam --role watch
./huddle list
./huddle revoke Ana
```

It listens on `127.0.0.1:7400`. On a repose machine that port shows up on
the owner's laptop while they are attached. A teammate elsewhere needs a
way in, and that is the part only repose itself can do properly; a
`cloudflared` quick tunnel works for a trial, and then the invite link is
the only thing between the internet and the agent.

## How it answers the proposal's open questions

| Open question | What this prototype does |
|---|---|
| 1. Who the second person is | A named bearer link. Instant, but not an account: repose would want its own sign-in here |
| 2. What they may do | Watch, or watch and queue messages. No terminal at all |
| 3. Presence hold | Viewers never attach to tmux, so they do not make the owner look present |
| 4. Attribution | The name the owner typed at `huddle invite`, as a `[from NAME]` prefix |
| 5. What the owner sees | The queue and the last 20 delivered messages, in memory only. Logs carry who and when, never the text |
| 6. Revocation mid-turn | Stream closes, queued messages dropped; a message already delivered stays delivered |

## Limits

- "Quiet" is a guess from the screen standing still, not the agent's real
  state. repose's guestd already knows `working`, `idle` and `needs_input`
  and would replace this.
- The view is plain text: no colour, and only what fits in the window.
- One window per server. State is lost when the server stops.
- A still screen is not always a waiting agent: a dialog (Claude Code's
  "trust this folder?", a permission question) stands still too, and the
  Enter that follows a message would answer it. `--ready PATTERN` holds
  messages until the screen matches, for example
  `--ready 'bypass permissions on|\? for shortcuts'` for Claude Code.
- Tested against a stand-in script, and against a real Claude Code 2.1
  window for delivery only: multi-line messages paste whole, submit, and
  arrive in order with their `[from NAME]` prefix. That Claude was not
  logged in, so no real turn ran and the quiet check is untested on one.
