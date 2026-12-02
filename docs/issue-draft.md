<!-- Draft of an issue for github.com/Heracraft/repose. Replace HUDDLE_REPO_URL before posting. -->

**Title:** Sharing a machine's agents with invited people: a working prototype for "Two people, one agent"

Your parked proposal `docs/proposals/2026-11-11-two-people-one-agent.md` describes two people watching one agent and taking turns prompting it. I wanted this for my own team, so I built a prototype of that shape to see how it holds up, and took it one step further to several agents. It runs beside repose on a project's machine and changes nothing in repose.

Code, README and screenshots: HUDDLE_REPO_URL

## What it does

- **Shared view.** Invited people see each agent's tmux window live in a browser. They never attach to tmux.
- **Turns.** A message waits in a visible per-agent queue and is typed in only when that agent's screen has stood still, one per turn, prefixed `[from NAME]`.
- **A grant per person.** An invite is `prompt` (watch and send) or `watch`. Revoking closes their page within a second and drops their waiting messages.
- **A task board.** A task is asked once and goes to the agent a rule names, to one picked by name, or to every agent side by side. Agents report back on the task with a command, or ask a person a question.
- **Agent to agent.** An agent can queue a message or a task for another agent through the same visible queue.

The page follows `docs/DESIGN-LANGUAGE.md` so it can be judged as a repose screen. It uses your token values and the three OFL typefaces, not your logo or name. Your repository has no licence, so tell me if you would rather I restyle it.

## What I learned that bears on your open questions

| Your open question | What the prototype found |
|---|---|
| 1. Who the second person is | I used a named bearer link. It works for a trial and is the weakest part: it needs your sign-in to be real |
| 2. What they may do | Watch, or watch and queue. No terminal. Windows running a plain shell must be hidden, since a message typed there runs as a command |
| 3. Presence hold | Viewers who never attach to tmux do not make the owner look present |
| 4. Attribution | The name the owner typed at invite time, as a text prefix. Agents read it without trouble |
| 5. What the owner sees | Every queue and delivered message; logs carry who and when, never the text |
| 6. Revocation mid-turn | Stream closes, queued messages dropped, a delivered message stays delivered |

Two findings your proposal does not have yet:

- **A still screen is not an idle agent.** Claude Code's "trust this folder?" dialog stands still, and the Enter after a pasted message would answer it. I guard with a pattern on the screen; guestd's `idle` / `needs_input` state is the right source.
- **A prompt grant is close to a machine grant.** Agents run with full permissions, so whoever may prompt one can have it read secrets or push as the owner. Section 4 says the second person "does not read or write secrets"; that holds only directly. The prototype now has both an owner-approval step (a guest's messages wait for the owner's yes) and per-invite agent limits (a guest sees and reaches only the agents named). Something like them seems necessary before this is safe for anyone the owner does not fully trust.

## What it has not shown

Tested with stand-in scripts for the agents and with one real Claude Code window for delivery only. No real agent has run a full turn through it yet.

## What I am asking

1. Is this a direction you would take up, and would the per-project grant (`repose share NAME --with EMAIL`) be the way in?
2. Would you expose the agent state guestd already tracks to a tool on the machine, so the idle guess can go?
3. Would you want any of this as a pull request, and against what? I have not opened one because the repository has no licence or contributing guide and your proposal says nothing is to be built now.

Beyond one machine: I would also like agents on two people's machines to hand tasks to each other. Your agent relay works within one machine; reaching across machines is the part only repose can do.
