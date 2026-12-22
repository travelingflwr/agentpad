# Engine test (roadmap step 1b), 2026-12-20

The question: should chat, and agents started from Gadwall, run on an engine
agentpad owns (the Agent SDK) instead of a Claude Code terminal in a Rex
pane? And is Go a limit?

## What was built

- `engine/`: `agentpad-engine`, about 200 lines of TypeScript on
  `@anthropic-ai/claude-agent-sdk` 0.3.353, compiled with Bun. It speaks one
  JSON object per line over stdio. Commands in: start, send, interrupt,
  decide, answer, stop. Events out: session, text (streamed), assistant,
  tool, tool_result, permission, question, result, exit.
- `agentpad engine-probe DIR`: a Go driver that scripts one chat through it
  and times each step.

## Results

Run against Claude Code 2.1.353 and Opus 5.5, with the user's own settings
and sign-in. Every step passed.

| Step | Time | Notes |
| --- | --- | --- |
| Helper ready | 0.6 s | Bun start-up |
| Session started | 10.6 s | 10.1 s of it is one mod (see below) |
| First reply | 13.4 s | streamed as text deltas |
| Permission asked, approved, ran | 6.9 s, 8.1 s | Write, through `canUseTool` |
| Question asked, answered | 2.4 s, 3.8 s | `AskUserQuestion` through `canUseTool`, answered "Blue" |
| Interrupt | 0.01 s | cut off mid-reply |
| Restart and resume | 12.7 s | same session; it recalled the file and "Blue" |

| Measure | Owned engine | Today |
| --- | --- | --- |
| Memory, helper and its `claude` | 327–340 MB | one interactive `claude`: 354 MB |
| Shipped size | +88 MB (Bun binary) | `agentpad` is 10 MB |
| Hook start-up, read and parse stdin | Bun: 14.5 ms median | Go: 5.6 ms median |

## Findings

1. **It works, and the hard parts are small.** Approvals, questions,
   interrupt and resume each took a few lines. The conversation arrives as
   typed events, which is the whole point: chat can be drawn from data,
   not terminal text.
2. **Slow start-up isn't the engine's.** With hooks off, a headless turn
   takes 3.8 s instead of 13.4 s. All shell hooks finish in under 80 ms
   (agentpad's in 26 ms). The 10 s is the rex-sky mod waiting for
   `rex hosts check` at `session.start`, which waits out two machines that
   can't be reached. It slows every headless Claude Code start, owned or not.
   With rex-sky disabled (done the same day), the same turn takes 5.2 s.
3. **An owned session inherits the user's hooks, and that matters.**
   - Started from a Rex pane, it inherited `REX_BLOCK` and renamed that pane's
     Rex session. The engine now drops every `REX_*` variable.
   - agentpad's own PermissionRequest hook took the first approval and sent it
     to the phone, before `canUseTool` saw it. The engine now sets
     `AGENTPAD_ENGINE=1`, and `agentpad hook` leaves approvals and questions
     to the engine when it's set (released hooks: `AGENTPAD_APPROVALS=off`
     and `AGENTPAD_QUESTIONS=off`, set too).
   - The user's permission rules still apply: an allowed `echo` never asked.
4. **`stop` must close the query.** Closing the input stream alone left the
   helper running. Fixed with `query.close()`.
5. **Cost.** A one-word reply cost $0.32 at API prices on Opus, because the
   session carries the user's full setup (skills, MCP servers, agents). The
   same is true of any Claude Code session; on a subscription it counts
   against limits, not a bill.
6. **Language.** Bun is fine for the long-running helper but almost 3× slower
   than Go to start and 9× larger, so the hook, which runs on every tool
   call, stays in Go. Go stays in charge of state, the chat model, surfaces
   and the bridge; TypeScript is only the SDK boundary, as planned. Nothing
   found here makes Go a limit.

## Recommendation

Move chat to the owned engine, and use it for agents started from Gadwall
(step 2's `POST /v1/agents`). Watched agents keep hooks and the terminal.

Before that:
- rex-sky is disabled. If it comes back, it should start its first fleet
  check without waiting for it.
- Ship `agentpad-engine` beside `agentpad`: a second binary in the release
  and the Homebrew formula, or a download on first use to keep the formula
  small.
- An owned session shows on the board like any other (its hooks still record
  it); mark it as owned so Enter opens chat, not a pane.
