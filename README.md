# huddle

Several people and several coding agents work on one machine together:
everyone sees every agent, anyone with the right invite can message any
agent, and the agents can message each other.

A prototype for [repose](https://repose.run), built to try out the shape
in its parked proposal "Two people, one agent"
(`docs/proposals/2026-11-11-two-people-one-agent.md` in `Heracraft/repose`)
and to take it one step further, to many agents. It runs beside repose on
a project's machine and changes nothing in it.

![The huddle page: a rail of agents, the selected agent's screen, the message box, the queue and the shared activity list](docs/screenshot.png)

The second picture is a watch-only invite in the dark theme, from the
earlier one-agent version:

![A watch-only person's page, dark theme](docs/screenshot-dark.png)

The page follows repose's design language (`docs/DESIGN-LANGUAGE.md`): its
colour tokens, serif headings, hairline rows, inverted-ink primary button
and near-black pane, in light and dark. The three typefaces in `fonts/`
are the ones repose serves, each under the SIL Open Font License (the
licence texts sit beside them). It does not use repose's logo or name
itself repose.

## What it does

- **Every agent, one page.** Each tmux window that runs an agent is a row
  in the rail, named after its window (`research`, `dev`), with a dot for
  working or ready and a count of the messages waiting for it.
- **Shared view.** Everyone with an invite sees the selected agent's
  screen live, and who else is there.
- **Turns, not typing over each other.** A message waits in that agent's
  queue, which all can see. It is typed in only when the agent's screen
  has stood still (3 s by default), one message per turn, in order.
- **Attribution.** Each message reaches the agent as
  `[from Ana] add a login page`, so the agent and the others read who asked.
- **One message to every agent.** "Send to every agent" queues it for each.
- **Agents message each other.** Inside its window an agent runs
  `huddle tell dev "Findings: …"`. The message joins the same visible
  queue, signed `[from agent research]`. Only the machine itself can send
  as an agent; an invited person cannot.
- **One activity list.** Who sent what to which agent, people and agents
  alike, newest first.
- **A grant per person, smaller than a team.** `prompt` may watch and send;
  `watch` may only watch. Nobody but the owner gets a shell or secrets.
  Windows running a plain shell are not shared, since a message typed
  there would run as a command.
- **Revocation at once.** A revoked person's page closes within a second
  and their waiting messages are dropped.

## Use

```
go build -o huddle .

# one tmux window per agent, named for its job
tmux new-window -n research claude
tmux new-window -n dev claude

./huddle serve                         # shares every agent window; prints your owner link
./huddle invite Ana                    # prints Ana's link (watch and send)
./huddle invite Sam --role watch
./huddle list
./huddle revoke Ana

./huddle tell dev "what is the status?"   # from an agent's window: agent to agent
./huddle tell all "stop and commit"
```

Tell each agent once that `huddle tell NAME "message"` reaches the others;
after that a research agent can hand its findings to a development agent
by itself, and everyone watching sees the handoff.

It listens on `127.0.0.1:7400`. On a repose machine that port shows up on
the owner's laptop while they are attached. A teammate elsewhere needs a
way in, and that is the part only repose itself can do properly; a
`cloudflared` quick tunnel works for a trial, and then the invite link is
the only thing between the internet and the agents.

## How it answers the proposal's open questions

| Open question | What this prototype does |
|---|---|
| 1. Who the second person is | A named bearer link. Instant, but not an account: repose would want its own sign-in here |
| 2. What they may do | Watch, or watch and queue messages. No terminal at all, and no shell windows |
| 3. Presence hold | Viewers never attach to tmux, so they do not make the owner look present |
| 4. Attribution | The name the owner typed at `huddle invite`, as a `[from NAME]` prefix; `[from agent WINDOW]` for an agent |
| 5. What the owner sees | Every queue and the last 40 delivered messages, in memory only. Logs carry who, to whom and when, never the text |
| 6. Revocation mid-turn | Stream closes, queued messages dropped; a message already delivered stays delivered |

## Limits

- "Ready" is a guess from the screen standing still, not the agent's real
  state. repose's guestd already knows `working`, `idle` and `needs_input`
  and would replace this.
- A still screen is not always a waiting agent: a dialog (Claude Code's
  "trust this folder?", a permission question) stands still too, and the
  Enter that follows a message would answer it. `--ready PATTERN` holds
  messages until the screen matches, for example
  `--ready 'bypass permissions on|\? for shortcuts'` for Claude Code.
- An agent's answer stays in its own window. `huddle tell` carries a
  message one way; the reply comes back only if that agent runs
  `huddle tell` in turn.
- Any process on the machine can send as any agent. That matches repose,
  where agents on one machine already trust each other.
- The view is plain text: no colour, and only what fits in the window.
- State is lost when the server stops.
- Tested with stand-in scripts for two agents and three people, and
  against a real Claude Code 2.1 window for delivery only: multi-line
  messages paste whole, submit, and arrive in order with their prefix.
  That Claude was not logged in, so no real turn has run through it and
  real agents have not yet messaged each other.
