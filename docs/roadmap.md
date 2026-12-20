# agentpad roadmap

Written 2026-12-20, after reviewing [One](https://getone.one) (`com.kyzo.one`
0.5.11): its site, its docs, and the installed app's bundled skill, scripts
and interface text.

## Where we stand

One is an inbox for CLI coding agents on Mac, iPhone and Linux. It reads the
agents' files, types into their terminals, and adds a cloud layer on top:
recaps, routing, memory and bots. agentpad and Nod already cover the core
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
- **A detailed phone view.** Nod has push notifications, Live Activities,
  Claude Code's recap, the pull request, files touched, cost and ports.

**Ground rule for everything below:** no agentpad server, and no third-party
model provider. When agentpad needs a model, it runs a headless Claude Code
on the user's own subscription.

## The gap

| Area | One has | agentpad today |
| --- | --- | --- |
| Turn cards | 1–4 point recap, up to 2 replies you can send with one tap, "how likely done", small visuals | Claude Code's own `away_summary`, the start of the last reply |
| Sending | Reply to any agent or start one, from the Mac inbox or the phone; 1.5 s undo | Chat surface only; Nod answers requests and surface actions |
| Inbox | One list of what needs you and what finished; 1/2/3 answers | Board (state first), sheets |
| Persistence | Bots (named, pinned, wake up), working memory, "watch" check-ins, scheduled tasks, auto-continue after a usage limit | Sessions come and go |
| Routing | Type or say one message; it goes to the right agent or starts one | None |
| Reach | Codex, OpenCode, Pi, Grok, Antigravity, Omp; herdr, Rex, Orca, CMUX; Linux connector (outbound, end-to-end encrypted); cloud computers | Claude Code in Rex; Tailscale to the Mac |
| Polish | Screen-edge dots, groups, worktree picker, global shortcut, MCP approval prompts, iPhone terminal and screen share | Board docked or floating |
| Voice | Mic, plus drag over the screen and say what should happen | None |

Skipped on purpose: cloud computers, ad tracking, a split between paid and
free features, and the third-party "Executor" accounts layer.

## Plan

Each step can ship on its own. Steps 1–4 need no new model provider. Voice
is last, at the user's choice.

### 1. Turn cards: recap and next steps
After each finished turn, a short card: what happened, what's open, and up to
two replies ready to send. It shows on the board, under the turn in chat, and
in Nod and its push notification. Written by a headless Claude Code (Haiku)
from the reply plus a turn digest (edits, commands and their results, git
status), and skipped while you are watching the agent. **Spec: [spec-turn-cards.md](spec-turn-cards.md).**

### 2. Send and start from anywhere
- `POST /v1/agents/{session}/send` for free text, not only suggestions, from
  Nod and the board.
- `POST /v1/agents` starts a Claude Code in a folder, in a new Rex session
  (the same engine `agentpad chat` uses), with a worktree choice.
- Every send waits 1.5 s with an Undo: Esc on the Mac, a button in Nod.
- A send waits while the agent is asking something (as chat already does).

### 3. Inbox
`agentpad inbox` (docked, floating, or as a live surface): requests and
finished cards in one list, newest first. 1/2/3 answer a question or send a
suggestion, `e` clears, `j`/`k` move, Enter goes to the pane. Nod gets the
same list as its home tab. A global Rex shortcut opens it.

### 4. Agents that stay
- **Pinned agents.** Name a session and give it an icon. It stays at the top,
  is restarted by rexurrect, and resumes with `--continue`.
- **Follow-ups.** "Tell me when it finishes", "check the deploy in 20 min":
  a notice when the state changes, or a check-in prompt sent at a set time.
- **Usage limits.** When Claude says it hit its limit, the card says when it
  resets, and agentpad sends "continue" then, if you turn that on.

### 5. Router and memory
One message, from the inbox or Nod, with no agent picked. A small headless
Claude Code reads the board (folders, last prompts, cards) and a memory
file, then sends the message to an agent or proposes a new one. The choice
is shown and can be undone, the same as a send. Memory is a plain Markdown
file you can edit; the router adds lines only when you confirm them.

### 6. More agents, more machines
- **Codex first.** Its hooks and session files fill the same `Agent` record,
  and the board, cards and Nod stay agent-neutral.
- **Linux.** `agentpad serve` already runs under systemd. Add pairing that
  works without Tailscale (an outbound relay, end-to-end encrypted), only if
  Tailscale turns out to be a real barrier.

### 7. Voice (last)
- **Nod:** hold to talk. Speech to text runs on the device (Apple Speech),
  then the text goes through the step 2 send, or the step 5 router.
- **Mac:** a Rex shortcut records; drag over a region to attach a screenshot
  (already supported as an attachment in chat).
- Nothing leaves the device but the text. No cloud transcription unless the
  user adds their own key.

### Small things, any time
Screen-edge dots for each agent (a thin Rex layer), grouping by machine and
folder on the board, and an MCP server approval sheet.
