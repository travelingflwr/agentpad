// agentpad-engine: one owned Claude Code session, driven over stdio.
//
// agentpad (Go) writes commands to stdin and reads events from stdout, one
// JSON object per line each way. The Agent SDK stays behind this boundary:
// agentpad never sees an SDK type, only the events below.
//
// Commands in:
//   {"type":"start","cwd":DIR,"claude":PATH?,"resume":SESSION?,"model":M?,"worktree":NAME?}
//   {"type":"send","text":T}
//   {"type":"interrupt"}
//   {"type":"decide","id":ID,"allow":BOOL,"always":BOOL?,"message":M?}   answers a "permission"
//   {"type":"answer","id":ID,"answers":{QUESTION:LABEL}}   answers a "question"
//   {"type":"stop"}
//
// Events out:
//   ready, session, text (a streamed delta), assistant (a whole message),
//   tool, tool_result, permission, question, result, error, exit
//
// Auth: the session runs the user's own `claude`, with their own settings
// and sign-in. This helper never reads or passes credentials.

import { query, type PermissionUpdate, type CanUseTool, type PermissionResult, type Query, type SDKMessage, type SDKUserMessage } from "@anthropic-ai/claude-agent-sdk";
import { createInterface } from "node:readline";

type Cmd =
  | { type: "start"; cwd: string; claude?: string; resume?: string; model?: string; worktree?: string }
  | { type: "send"; text: string }
  | { type: "interrupt" }
  | { type: "decide"; id: string; allow: boolean; always?: boolean; message?: string }
  | { type: "answer"; id: string; answers: Record<string, string> }
  | { type: "stop" };

const t0 = performance.now();
const emit = (ev: Record<string, unknown>) => process.stdout.write(JSON.stringify(ev) + "\n");
const ms = () => Math.round(performance.now() - t0);

// The user's messages, fed to the SDK as one long-lived stream.
class Inbox implements AsyncIterable<SDKUserMessage> {
  private queue: SDKUserMessage[] = [];
  private wake?: () => void;
  private closed = false;
  push(text: string) {
    this.queue.push({ type: "user", message: { role: "user", content: text }, parent_tool_use_id: null });
    this.wake?.();
  }
  close() {
    this.closed = true;
    this.wake?.();
  }
  async *[Symbol.asyncIterator]() {
    while (true) {
      while (this.queue.length) yield this.queue.shift()!;
      if (this.closed) return;
      await new Promise<void>((r) => (this.wake = r));
      this.wake = undefined;
    }
  }
}

// Permission requests and questions wait here for agentpad's answer.
const waiting = new Map<string, (r: PermissionResult) => void>();
const inputs = new Map<string, Record<string, unknown>>();
const suggested = new Map<string, PermissionUpdate[]>();
let nextID = 1;

const canUseTool: CanUseTool = (tool, input, opts) =>
  new Promise<PermissionResult>((resolve) => {
    const id = String(nextID++);
    waiting.set(id, resolve);
    inputs.set(id, input);
    if (opts.suggestions?.length) suggested.set(id, opts.suggestions);
    opts.signal.addEventListener("abort", () => {
      inputs.delete(id);
      suggested.delete(id);
      if (waiting.delete(id)) emit({ type: "cancelled", id });
    });
    if (tool === "AskUserQuestion") {
      emit({ type: "question", id, questions: (input as { questions?: unknown }).questions ?? [] });
    } else {
      emit({ type: "permission", id, tool, input, suggestions: opts.suggestions ?? [], reason: opts.decisionReason, path: opts.blockedPath });
    }
  });

// Claude Code runs without the Rex identity of whoever started this helper,
// so its hooks and `rex` commands can't act on that pane, and with
// AGENTPAD_ENGINE=1 so agentpad's hook leaves approvals and questions here.
function ownedEnv(): Record<string, string | undefined> {
  const env: Record<string, string | undefined> = {};
  for (const [k, v] of Object.entries(process.env)) if (!k.startsWith("REX_")) env[k] = v;
  env.AGENTPAD_ENGINE = "1";
  // The same, for agentpad releases from before AGENTPAD_ENGINE.
  env.AGENTPAD_APPROVALS = "off";
  env.AGENTPAD_QUESTIONS = "off";
  return env;
}

let q: Query | undefined;
let inbox: Inbox | undefined;

function start(c: Extract<Cmd, { type: "start" }>) {
  if (q) return emit({ type: "error", message: "already started" });
  inbox = new Inbox();
  q = query({
    prompt: inbox,
    options: {
      cwd: c.cwd,
      resume: c.resume,
      model: c.model,
      pathToClaudeCodeExecutable: c.claude,
      settingSources: ["user", "project", "local"],
      permissionMode: "default",
      includePartialMessages: true,
      canUseTool,
      env: ownedEnv(),
      // Claude Code makes the worktree and works in it (claude --worktree NAME).
      extraArgs: c.worktree ? { worktree: c.worktree } : undefined,
      stderr: (s) => process.stderr.write(s),
    },
  });
  pump(q).catch((e) => emit({ type: "error", message: String(e?.message ?? e) }));
}

async function pump(q: Query) {
  for await (const m of q) forward(m);
  emit({ type: "exit", at_ms: ms() });
  process.exit(0);
}

function forward(m: SDKMessage) {
  switch (m.type) {
    case "system":
      if (m.subtype === "init") emit({ type: "session", id: m.session_id, model: m.model, cwd: m.cwd, mode: m.permissionMode, version: m.claude_code_version, at_ms: ms() });
      return;
    case "stream_event": {
      const e = m.event as { type: string; delta?: { type: string; text?: string } };
      if (m.parent_tool_use_id === null && e.type === "content_block_delta" && e.delta?.type === "text_delta") emit({ type: "text", delta: e.delta.text });
      return;
    }
    case "assistant": {
      let text = "";
      for (const b of m.message.content as Array<{ type: string; text?: string; id?: string; name?: string; input?: Record<string, unknown> }>) {
        if (b.type === "text") text += b.text;
        if (b.type === "tool_use") {
          emit({ type: "tool", id: b.id, name: b.name, input: b.input, sub: m.parent_tool_use_id !== null });
        }
      }
      if (text) emit({ type: "assistant", text, sub: m.parent_tool_use_id !== null });
      return;
    }
    case "user": {
      const content = m.message.content;
      if (typeof content === "string") return;
      for (const b of content as Array<{ type: string; tool_use_id?: string; is_error?: boolean; content?: unknown }>) {
        if (b.type !== "tool_result") continue;
        const c = b.content;
        const text = typeof c === "string" ? c : Array.isArray(c) ? c.map((x: { text?: string }) => x.text ?? "").join("") : "";
        emit({ type: "tool_result", id: b.tool_use_id, error: !!b.is_error, text: text.slice(0, 2000) });
      }
      return;
    }
    case "result":
      emit({ type: "result", ok: m.subtype === "success" && !m.is_error, subtype: m.subtype, session: m.session_id, duration_ms: m.duration_ms, cost_usd: m.total_cost_usd, at_ms: ms() });
      return;
  }
}

function settle(id: string, r: PermissionResult) {
  const resolve = waiting.get(id);
  if (!resolve) return emit({ type: "error", message: `nothing waiting for ${id}` });
  waiting.delete(id);
  inputs.delete(id);
  suggested.delete(id);
  emit({ type: "settled", id });
  resolve(r);
}

async function handle(c: Cmd) {
  switch (c.type) {
    case "start":
      return start(c);
    case "send":
      if (!inbox) return emit({ type: "error", message: "not started" });
      return inbox.push(c.text);
    case "interrupt":
      if (!q) return;
      await q.interrupt();
      return emit({ type: "interrupted", at_ms: ms() });
    case "decide":
      if (!c.allow) return settle(c.id, { behavior: "deny", message: c.message ?? "The user said no." });
      // "Always" keeps what Claude Code suggested, as its own prompt would.
      return settle(c.id, c.always && suggested.has(c.id) ? { behavior: "allow", updatedPermissions: suggested.get(c.id) } : { behavior: "allow" });
    case "answer": {
      // The answers ride along in the tool's input, as Claude Code's own question dialog sends them.
      return settle(c.id, { behavior: "allow", updatedInput: { ...inputs.get(c.id), answers: c.answers } });
    }
    case "stop":
      inbox?.close();
      q?.close();
      emit({ type: "exit", at_ms: ms() });
      process.exit(0);
  }
}

emit({ type: "ready", at_ms: ms() });
const rl = createInterface({ input: process.stdin });
rl.on("line", (line) => {
  if (!line.trim()) return;
  let c: Cmd;
  try {
    c = JSON.parse(line);
  } catch {
    return emit({ type: "error", message: "bad JSON" });
  }
  handle(c).catch((e) => emit({ type: "error", message: String(e?.message ?? e) }));
});
// agentpad went away: so does this session.
rl.on("close", () => {
  inbox?.close();
  q?.close();
  process.exit(0);
});
