# agentpad roadmap

Written 2026-12-20, after reviewing [One](https://getone.one) (`com.kyzo.one`
0.5.11): its site, its docs, and the installed app's bundled skill, scripts
and interface text.

## Where we stand

One is an inbox for CLI coding agents on Mac, iPhone and Linux. It reads the
agents' files, types into their terminals, and adds a cloud layer on top:
recaps, routing, memory and bots. agentpad and Gadwall already cover the core
loop, and in some places do it better:

- **Safer approvals.** A sheet shows the diff, Allow waits until you've read
  to the end, and agentpad never decides on its own. One presses keys in the
  terminal and often says "answer this in the terminal".
- **Nothing leaves your machines.** One sends prompts, screenshots and
  terminal lines through its own server to OpenAI, Anthropic and OpenRouter,
  and it has analytics that can't be turned off.
- **Native to Rex.** Live surfaces, sheets that float to the screen you're
  looking at, tab markers, and drawn rendering. In One, Rex is "beta, must
  be open".
- **A detailed phone view.** Gadwall has push notifications, Live Activities,
  Claude Code's recap, the pull request, files touched, cost and ports.

**Ground rule for everything below:** no agentpad server, and no third-party
model provider. When agentpad needs a model, it runs a headless Claude Code
on the user's own subscription.

## The gap

| Area | One has | agentpad today |
| --- | --- | --- |
| Turn cards | 1–4 point recap, up to 2 replies you can send with one tap, "how likely done", small visuals | Claude Code's own `away_summary`, the start of the last reply |
| Sending | Reply to any agent or start one, from the Mac inbox or the phone; 1.5 s undo | Chat surface only; Gadwall answers requests and surface actions |
| Inbox | One list of what needs you and what finished; 1/2/3 answers | Board (state first), sheets |
| Persistence | Bots (named, pinned, wake up), working memory, "watch" check-ins, scheduled tasks, auto-continue after a usage limit | Sessions come and go |
| Routing | Type or say one message; it goes to the right agent or starts one | None |
| Reach | Codex, OpenCode, Pi, Grok, Antigravity, Omp; herdr, Rex, Orca, CMUX; Linux connector (outbound, end-to-end encrypted); cloud computers | Claude Code in Rex; Tailscale to the Mac |
| Polish | Screen-edge dots, groups, worktree picker, global shortcut, MCP approval prompts, iPhone terminal and screen share | Board docked or floating |
| Voice | Mic, plus drag over the screen and say what should happen | None |

Skipped on purpose: cloud computers, ad tracking, a split between paid and
free features, and the third-party "Executor" accounts layer.

## Engines

agentpad reaches Claude Code in two ways, and keeps both.

**Watched agents** are the ones you start yourself, in a terminal. agentpad
sees them through hooks and the transcript, and types into their pane. This
is the only way to see an agent agentpad didn't start, so it stays as it is.

**Owned agents** are the ones agentpad starts itself: chat, agents started
from Gadwall or the inbox, and the router. These run on the Agent SDK, the way
T3 Code runs Claude. agentpad owns the process, so it gets typed events
instead of terminal text, and calls instead of keystrokes.

### Why: the conversation becomes data
With an owned engine, the conversation is a stream of structured events:

- messages and their streaming text
- tool calls and their results
- permission requests and questions (through `canUseTool`)
- status and usage

What you can do to it are calls: send, interrupt, approve or deny, answer,
set the model or the permission mode, resume, fork.

agentpad keeps one chat model built from those events, and any view can
draw it. Today that means a live surface for Rune in a Rex pane, the Go and
tui renderers, and Gadwall. Later it can mean whatever block types Superlogical
adds to Rex. The chat experience is designed once, in the model and its
actions, not separately for each view. And none of it depends on what
Claude Code's terminal interface happens to show.

This also does away with chat's terminal workarounds: waiting until a
question is answered before typing, "show the terminal" for commands that
open their own screen, and approvals through a result file.

### How
- **A small helper, `agentpad-engine`.** It is written in TypeScript on
  `@anthropic-ai/claude-agent-sdk` and compiled with Bun to one binary that
  ships beside `agentpad`. It talks to agentpad over stdio, one JSON event
  per line in each direction. The SDK, which T3's adapter shows has many
  edge cases (resume, interrupts, deadlocks), stays behind this one boundary.
- **Go stays in charge.** State, the chat model, surfaces, the bridge and
  Gadwall all stay in agentpad. The helper only turns SDK calls into events and
  events into SDK calls.
- **Considered and not chosen:** speaking the SDK's stream-json control
  protocol directly from Go. It would mean one binary, but that protocol
  isn't a documented interface.

### Auth rules
- The helper runs the user's own installed `claude`
  (`pathToClaudeCodeExecutable`), with their own settings and sign-in.
- agentpad never reads, stores or sends Claude credentials, and has no
  sign-in flow of its own. If `claude auth status` says you're signed out,
  agentpad tells you to sign in through Claude Code.
- Owned agents load the same settings sources as Claude Code (user, project
  and local), so permissions, skills and slash commands behave the same.

### What an owned agent gives up
There is no Claude Code terminal behind it, so no Ctrl+O to the terminal,
and no slash commands that open their own screen (`/config`, `/model`).
agentpad offers its own versions of the ones that matter: model, permission
mode, effort. "Open in terminal" runs `claude --resume` on the same session
in a new pane, which turns the owned agent into a watched one.

## Plan

Each step can ship on its own. Steps 1–4 need no new model provider. Voice
is last, at the user's choice.

### 1. Turn cards: recap and next steps
After each finished turn, a short card: what happened, what's open, and up to
two replies ready to send. It shows on the board, under the turn in chat, and
in Gadwall and its push notification. Written by a headless Claude Code (Haiku)
from the reply plus a turn digest (edits, commands and their results, git
status), and skipped while you are watching the agent. **Spec: [spec-turn-cards.md](spec-turn-cards.md).**

### 1b. Engine test (before step 2)
Build `agentpad-engine` far enough to drive one chat end to end: send, stream
the reply, a tool call, an approval through `canUseTool`, a multiple-choice
question, interrupt, and resume after restarting agentpad. The chat model
feeds the existing live chat surface in Rune. Measure:

- start-up time and memory, compared with the current engine terminal
- binary size, and whether the Homebrew formula stays simple
- whether a watched-agent session and an owned one can share one board
  and Gadwall without either noticing

The same test also answers the language question (2026-12-20: agentpad
isn't tied to Go). It measures:

- how long a Bun-compiled `agentpad hook` takes to start, next to the Go
  one (it runs on every tool call, so it must stay at a few milliseconds)
- where the chat model is easier to keep: in TypeScript next to the SDK's
  types, or in Go
- how much of agentpad would move if the TypeScript side grew to be the
  whole of it

**Done when** we choose to move chat to the owned engine, or write down why
not, and decide how much of agentpad stays in Go.

### 2. Send and start from anywhere
- `POST /v1/agents/{session}/send` for free text, not only suggestions, from
  Gadwall and the board. For a watched agent it types into the pane; for an
  owned one it streams input to the engine.
- `POST /v1/agents` starts an owned agent in a folder, with a worktree
  choice. It needs no Rex pane, so starting one from the phone works even
  when nothing is open on the Mac.
- Every send waits 1.5 s with an Undo: Esc on the Mac, a button in Gadwall.
- A send waits while the agent is asking something (as chat already does).

Status (2026-12-20, branch `owned-agents`): the bridge side is built.
`GET /v1/folders` lists where agents have worked lately; `POST /v1/agents`
starts an owned agent in one of them, from a trusted device only. Its
approvals and questions become ordinary request files, so the phone and push
work unchanged, and sends to it go to its engine, resuming the session if
the engine was stopped (after 30 minutes idle, or a bridge restart). Not yet:
the worktree choice, and an interrupt from the phone.

### 3. Inbox
`agentpad inbox` (docked, floating, or as a live surface): requests and
finished cards in one list, newest first. 1/2/3 answer a question or send a
suggestion, `e` clears, `j`/`k` move, Enter goes to the pane. Gadwall gets the
same list as its home tab. A global Rex shortcut opens it.

### 4. Agents that stay
- **Pinned agents.** Name a session and give it an icon. It stays at the top,
  is restarted by rexurrect, and resumes with `--continue`.
- **Follow-ups.** "Tell me when it finishes", "check the deploy in 20 min":
  a notice when the state changes, or a check-in prompt sent at a set time.
- **Usage limits.** Claude Code (2.1.234 and later) waits in its open session
  and carries on by itself after the reset, so agentpad doesn't send
  "continue": the board says the agent is paused and when the limit resets.
  Still to find out: whether an owned agent (`agentpad-engine`) waits too.

### 5. Router and memory
One message, from the inbox or Gadwall, with no agent picked. A long-running
owned agent reads the board (folders, last prompts, cards) and a memory
file, then sends the message to an agent or proposes a new one. The choice
is shown and can be undone, the same as a send. Memory is a plain Markdown
file you can edit; the router adds lines only when you confirm them.

### 6. More agents, more machines
- **Codex first.** Its hooks and session files fill the same `Agent` record,
  and the board, cards and Gadwall stay agent-neutral.
- **Linux.** `agentpad serve` already runs under systemd. Add pairing that
  works without Tailscale (an outbound relay, end-to-end encrypted), only if
  Tailscale turns out to be a real barrier.

### 7. Voice (last)
- **Gadwall:** hold to talk. Speech to text runs on the device (Apple Speech),
  then the text goes through the step 2 send, or the step 5 router.
- **Mac:** a Rex shortcut records; drag over a region to attach a screenshot
  (already supported as an attachment in chat).
- Nothing leaves the device but the text. No cloud transcription unless the
  user adds their own key.

### Small things, any time
Screen-edge dots for each agent (a thin Rex layer), grouping by machine and
folder on the board, and an MCP server approval sheet.
