// agentpad's chat surface, drawn in terminal cells with tui.
//
//   node chat.ts DOC.json
//
// agentpad keeps the conversation in DOC.json (a live-surfaces/1 document,
// rewritten whole on each change) and reads what you do from DOC.events, one
// A2UI action per line: send (with the text), stop, mode and trust. rexpane
// draws the same document in pixels with Rune; this draws it as text, so it
// works in any terminal, over SSH, and the terminal's own selection copies it.
//
// It knows the chat's data (messages, status, meta) rather than reading the
// view's components, which is enough to judge how the chat feels in cells.

import { appendFileSync, readFileSync, statSync } from "node:fs"
import {
  type Color,
  createMarkdown,
  defaultTheme,
  drawBox,
  drawLines,
  drawMeter,
  type Frame,
  type Line,
  matchesShortcut,
  runApp,
  ScrollArea,
  type StyleInput,
  split,
  Textarea,
  text,
  truncate,
  widthOf,
  wrap,
} from "tui"

const docPath = process.argv[2]
if (!docPath) {
  process.stderr.write("usage: node chat.ts DOC.json\n")
  process.exit(2)
}
const eventsPath = docPath.replace(/\.json$/, "") + ".events"

// The colours rexpane uses, so the two read as one chat.
const ink = "#dcdde3"
const dim = "#8b8e9c"
const claude = "#d97757" // Claude's orange
const warmLine = "#6a4a40"
const tones: Record<string, string> = {
  success: "#7fc79a",
  warning: "#e0b25c",
  error: "#e07a7a",
  muted: dim,
  accent: claude,
  attention: claude,
}

type Msg = {
  user?: boolean
  claude?: boolean
  tool?: boolean
  note?: boolean
  card?: boolean
  points?: { kind: string; text: string }[]
  text?: string
  title?: string
  tone?: string
  lines?: { op: string; text: string }[]
}
type Meta = Record<string, string | number | boolean>
type Data = {
  title?: string
  messages?: Msg[]
  status?: string
  statusTone?: string
  hasStatus?: boolean
  busy?: boolean
  trustAsk?: boolean
  suggestions?: { index: number; text: string }[]
  hasSugs?: boolean
  queued?: boolean
  meta?: Meta
}

// Tab puts the finished turn's suggestions in the box, one after another.
function nextSuggestion(): string | null {
  const sugs = doc.data?.hasSugs ? (doc.data.suggestions ?? []) : []
  if (sugs.length === 0) return null
  const at = sugs.findIndex((s) => s.text === draft)
  if (draft !== "" && at < 0) return null
  return sugs[(at + 1) % sugs.length].text
}

let doc: { id?: string; data?: Data } = {}
let stamp = 0
function load() {
  try {
    const m = statSync(docPath).mtimeMs
    if (m === stamp) return false
    stamp = m
    doc = JSON.parse(readFileSync(docPath, "utf8"))
    return true
  } catch {
    return false // between rewrites, or closed: keep what we have
  }
}

function emit(name: string, context: Record<string, unknown> = {}) {
  const msg = {
    version: "1.0",
    action: { name, surfaceId: doc.id ?? "", timestamp: new Date().toISOString(), context },
  }
  appendFileSync(eventsPath, JSON.stringify(msg) + "\n")
}

let draft = ""
let markdown: ReturnType<typeof createMarkdown> | null = null
// Rendered messages, kept while the text and width stay the same: the
// Markdown layout is the costly part of a frame.
const cache = new Map<string, Line[]>()
const SPIN = ["⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"]

function view(frame: Frame) {
  markdown ??= createMarkdown(frame.styles, frame.theme)
  const md = markdown
  const st = (fg: string, extra: StyleInput = {}) => frame.styles.style({ ...extra, fg: fg as Color })
  const d = doc.data ?? {}
  const meta = d.meta ?? {}
  const W = frame.rect.columns
  const pad = 2
  const inner = Math.max(10, W - pad * 2)

  Textarea.Root(
    frame,
    {
      id: "composer",
      label: "Message",
      value: draft,
      placeholder: "Message Claude",
      onValueChange: (v) => {
        draft = v
      },
      onSubmit: (v) => {
        const t = v.trim()
        if (t) emit("send", { text: t })
        draft = ""
        frame.redraw()
      },
    },
    (root) => {
      const fieldRows = Math.min(6, Math.max(1, root.api.rows(inner - 4)))
      const statusRows = d.hasStatus || d.trustAsk ? 1 : 0
      const sugs = d.hasSugs && (draft === "" || (d.suggestions ?? []).some((s) => s.text === draft)) ? (d.suggestions ?? []) : []
      const [head, log, status, sugRow, box, meta1, meta2] = split(frame.rect, "rows", [
        1,
        -1,
        statusRows,
        sugs.length > 0 ? 1 : 0,
        fieldRows + 2,
        1,
        1,
      ])

      text(frame, pad, head.y, truncate(d.title ?? "Claude Code", inner), st(dim))

      // The composer, in a box that warms toward Claude's orange. Drawn
      // before the conversation: the first focusable part drawn takes the
      // focus, and typing belongs here.
      const field = drawBox(frame.cells, { ...box, x: pad, columns: inner }, { style: st(warmLine) })
      text(frame, field.x + 1, field.y, "❯", st(claude, { bold: true }))
      Textarea.Field(root, { x: field.x + 3, y: field.y, columns: field.columns - 4, rows: fieldRows })

      // The conversation.
      const lines: Line[] = []
      for (const [i, m] of (d.messages ?? []).entries()) {
        if (i > 0) lines.push([])
        const key = `${inner}|${JSON.stringify(m)}`
        let ls = cache.get(key)
        if (!ls) {
          ls = render(m, inner, md, st)
          cache.set(key, ls)
        }
        lines.push(...ls)
      }
      if (cache.size > 600) cache.clear()
      if (lines.length === 0) {
        const hint = "Ask Claude anything. Enter sends, Shift+Enter starts a new line, Ctrl+D closes."
        lines.push(...wrap(hint, inner).map((l): Line => [{ text: l, style: st(dim) }]))
      }
      ScrollArea.Root(
        frame,
        { id: "log", label: "Conversation", total: lines.length, stickToEnd: true, anchor: "end" },
        (area) =>
          ScrollArea.Viewport(area, { ...log, x: pad, columns: inner + 1 }, (vp) =>
            drawLines(frame, vp.rect, lines, vp.api.offset()),
          ),
      )

      // Status, or the trust question.
      if (d.trustAsk) {
        text(frame, pad, status.y, "Trust this folder?  ctrl+y trusts it", st(tones.warning))
      } else if (d.hasStatus) {
        const tone = tones[d.statusTone ?? "muted"] ?? dim
        const spin = d.busy ? SPIN[Math.floor(Date.now() / 80) % SPIN.length] + " " : ""
        text(frame, pad, status.y, truncate(spin + (d.status ?? ""), inner), st(tone))
      }

      // The suggestions, Tab to take one.
      if (sugs.length > 0) {
        let sx = text(frame, pad, sugRow.y, "tab ", st(dim))
        for (const s of sugs) {
          const on = s.text === draft
          const label = ` ${truncate(s.text, 40)} `
          if (sx + widthOf(label) > pad + inner) break
          sx = text(frame, sx, sugRow.y, label, st(on ? claude : ink, { bold: on, inverse: on }))
          sx += 1
        }
      }

      // Claude Code's status line: model, effort and context; machine and limits.
      let x = text(frame, pad, meta1.y, "✱ ", st(claude))
      x = text(frame, x, meta1.y, String(meta.model ?? ""), st(claude, { bold: true }))
      x = text(frame, x, meta1.y, " " + String(meta.effort ?? ""), st(dim))
      if (meta.hasCtx) {
        const right = `${meta.ctxPct}  ${meta.ctxTokens}`
        const rx = pad + inner - widthOf(right)
        const tone = tones[String(meta.ctxTone)] ?? dim
        drawMeter(frame, { x: rx - 12, y: meta1.y, columns: 10, rows: 1 }, Number(meta.ctx) || 0, {
          style: st(tone),
          track: st("#3a3c48"),
        })
        text(frame, rx, meta1.y, String(meta.ctxPct), st(tone, { bold: true }))
        text(frame, rx + widthOf(String(meta.ctxPct)) + 2, meta1.y, String(meta.ctxTokens), st(dim))
      }
      text(frame, pad + 2, meta2.y, String(meta.host ?? ""), st(dim))
      const hint = d.busy ? "esc stops" : String(meta.limits ?? "")
      text(frame, pad + inner - widthOf(hint), meta2.y, hint, st(dim))
    },
  )
}

// One message as lines: yours with a dot, Claude's as Markdown, a tool call
// as its title and a few lines under it, a note dimmed.
function render(
  m: Msg,
  width: number,
  md: ReturnType<typeof createMarkdown>,
  st: (fg: string, extra?: StyleInput) => number,
): Line[] {
  if (m.user) {
    return wrap(m.text ?? "", width - 2).map((l, i) => [
      { text: i === 0 ? "● " : "  ", style: st(claude) },
      { text: l, style: st(ink, { bold: true }) },
    ])
  }
  if (m.claude) return md.lines(m.text ?? "", width)
  if (m.card) {
    const kind: Record<string, string> = {
      done: tones.success, error: tones.error, question: tones.warning,
      action: tones.warning, warning: tones.warning, waiting: claude,
    }
    const out: Line[] = []
    for (const p of m.points ?? []) {
      for (const [i, l] of wrap(p.text, width - 4).entries()) {
        out.push([
          { text: i === 0 ? "  ◆ " : "    ", style: st(kind[p.kind] ?? dim) },
          { text: l, style: st(p.kind === "done" || p.kind === "info" ? dim : ink) },
        ])
      }
    }
    return out
  }
  if (m.tool) {
    const out: Line[] = [
      [
        { text: "● ", style: st(tones[m.tone ?? "muted"] ?? dim) },
        { text: truncate(m.title ?? "", width - 2), style: st(ink) },
      ],
    ]
    for (const [i, l] of (m.lines ?? []).entries()) {
      const lead = i === 0 ? "  ⎿ " : "    "
      const style =
        l.op === "+" ? st(tones.success) : l.op === "-" ? st(tones.error) : l.op === "…" ? st(dim) : st(ink)
      const mark = l.op === "+" || l.op === "-" ? l.op + " " : ""
      out.push([
        { text: lead, style: st(dim) },
        { text: truncate(mark + l.text, width - 4), style },
      ])
    }
    return out
  }
  return wrap(m.text ?? "", width).map((l) => [{ text: l, style: st(dim) }])
}

load()
const app = runApp({
  view,
  theme: { ...defaultTheme, primary: { fg: claude }, muted: { fg: dim }, code: { fg: "#e5c07b" } },
  keys: (key) => {
    if (matchesShortcut(key, "ctrl+d") || (matchesShortcut(key, "ctrl+c") && draft === "")) {
      app.exit(0)
      return true
    }
    if (matchesShortcut(key, "ctrl+c")) {
      draft = ""
      return true
    }
    if (matchesShortcut(key, "escape") && doc.data?.queued) {
      emit("undo")
      return true
    }
    if (matchesShortcut(key, "tab")) {
      const next = nextSuggestion()
      if (next !== null) {
        draft = next
        app.redraw()
        return true
      }
    }
    if (matchesShortcut(key, "escape") && doc.data?.busy) {
      emit("stop")
      return true
    }
    if (matchesShortcut(key, "shift+tab")) {
      emit("mode")
      return true
    }
    if (matchesShortcut(key, "ctrl+y") && doc.data?.trustAsk) {
      emit("trust")
      return true
    }
    return false
  },
})

// The document changes underneath: look for a new one, and keep the spinner
// turning while Claude works.
setInterval(() => {
  if (load() || doc.data?.busy) app.redraw()
}, 100)
