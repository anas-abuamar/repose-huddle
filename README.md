# huddle

Several people and several coding agents, on different models, work on
one machine together. A shared board takes a task once, routes it to the
agent whose rule it matches or to several side by side, and collects each
agent's report. Everyone also sees every agent's screen, can message any
agent, and the agents can message each other.

A prototype for [repose](https://repose.run), built to try out the shape
in its parked proposal "Two people, one agent"
(`docs/proposals/2026-11-11-two-people-one-agent.md` in `Heracraft/repose`)
and to take it one step further, to many agents. It runs beside repose on
a project's machine and changes nothing in it.

![The board: a new-task form, a task waiting on a person, one in progress, and a finished task with three agents' answers side by side; agents and routing rules on the right](docs/screenshot.png)

The Agents tab shows each agent's live screen and its message queue:

![The Agents tab: a rail of agents, the selected agent's screen, the message box, the queue and the activity list](docs/screenshot-agents.png)

A watch-only invite in the dark theme, from the earlier one-agent version:

![A watch-only person's page, dark theme](docs/screenshot-dark.png)

The page follows repose's design language (`docs/DESIGN-LANGUAGE.md`): its
colour tokens, serif headings, hairline rows, inverted-ink primary button
and near-black pane, in light and dark. The three typefaces in `fonts/`
are the ones repose serves, each under the SIL Open Font License (the
licence texts sit beside them). It does not use repose's logo or name
itself repose.

## The board

- **Ask once.** A task has a title and optional details. Anyone who may
  send can add one; so can an agent (`huddle task "…"`), and any message
  in the activity list turns into a task with "Make task".
- **Routing.** "Route it by the rules" sends the task to the first rule
  whose pattern matches its text; with no match it goes to the least busy
  agent. The task shows why it went where it did.
- **Side by side.** "Every agent, side by side" gives the same task to
  all of them and lays their answers next to each other, each under its
  agent's name and model.
- **Or pick one** agent by name.
- **Reporting back.** The agent is told to finish with
  `huddle report 12 "what I found"`. The answer lands on the task, not in
  a terminal. `huddle report 12 --needs "staging or production?"` moves
  the task to "Needs a person".
- **Models.** Each agent carries a model label: guessed from its command
  (`claude`, `codex`, `gemini`, `opencode`), or set by the owner with
  `huddle label research "Opus 5.5"`.
- Tasks are kept in `~/.huddle/tasks.json` and survive a restart;
  `…/#task-12` links to one.

```
huddle route 'compare|research|why' research    # first match wins
huddle route 'test|bug|implement' dev
huddle route                                    # list; huddle route rm 2
huddle label dev "Sonnet 5.5"
huddle task --compare "Which password hash should we use?"
huddle task --to dev "Fix the failing cookie test"
```

`demo/standin.py NAME` is a stand-in agent that pretends to work and
reports a canned answer, for trying the board with no agent logged in.

## Guests: approval and limits

Whoever may prompt an agent can have it do anything the agent can do:
read files and secrets, run commands, push as the owner. So an invite can
be narrowed in two ways.

- **Approval.** `huddle invite Ana --approve`: what Ana sends, messages
  and tasks alike, waits in "Waiting for your approval" on the owner's
  board. Nothing reaches an agent until the owner approves it; a decline
  removes it. Held messages do not block the rest of an agent's queue.
- **Agent limits.** `huddle invite Guest --agents review`: Guest sees and
  reaches only the `review` agent. The others' screens, queues, tasks and
  messages are not sent to Guest's browser at all.

```
huddle invite Guest --approve --agents review
huddle list        # says in words what each invite allows
```

Pair the two with an agent started for guests with its own permission
prompts on and no secrets in its folder. Approval controls what is asked;
it cannot see what an approved request will make the agent do.

![The owner's board with four held requests, each with Approve and Decline](docs/screenshot-approval.png)

## Messages and screens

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
- Routing is by pattern on the task's text, set by hand. It does not
  judge which model is better at what, and it knows nothing of cost.
- An agent reports only if it follows the instruction at the end of its
  task. One that forgets leaves the task "working".
- Tested with stand-in scripts for three agents and three people, and
  against a real Claude Code 2.1 window for delivery only: multi-line
  messages paste whole, submit, and arrive in order with their prefix.
  That Claude was not logged in, so no real turn has run through it and
  real agents have not yet messaged each other.
