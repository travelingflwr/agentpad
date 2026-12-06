package main

// A Tofu (or Terraform) apply of a saved plan gets a sheet that shows the
// plan itself: what will be created, changed, replaced and destroyed. The
// sheet reads the plan file with `tofu show -json`, so what you approve
// comes from the plan, not from the agent's description of it, and
// `tofu apply PLANFILE` applies exactly that plan (or refuses, if the
// world moved on since it was made).

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// tofuCommand is a command line that runs tofu or terraform.
type tofuCommand struct {
	bin      string // as written: tofu, terraform or a path to one
	cd       string // a leading `cd DIR &&`, if there was one
	chdir    string // -chdir=DIR, if given
	verb     string // apply, destroy, plan, ...
	planfile string // apply's one argument, if it has one
}

// parseTofu reads a simple tofu or terraform command line. Anything with
// shell syntax in it (pipes, ;, &&, substitutions, redirections) isn't
// simple, and gets the ordinary command sheet.
// readOnlyFilters may take a tofu command's output: they only read it.
var readOnlyFilters = map[string]bool{"grep": true, "egrep": true, "head": true, "tail": true}

// trimFilters takes off what agents put after a command to trim its output,
// `2>&1 | grep -E '^Apply|destroyed'` and the like, so the sheet can still
// read the command. Only grep, head and tail, each a plain command (quoted
// patterns welcome); anything more and it gives up.
func trimFilters(cmd string) (string, bool) {
	parts := strings.Split(cmd, " | ")
	for _, p := range parts[1:] {
		f := strings.Fields(p)
		if len(f) == 0 || !readOnlyFilters[f[0]] || !plainArgs(p) {
			return "", false
		}
	}
	head := strings.TrimSpace(parts[0])
	return strings.TrimSpace(strings.TrimSuffix(head, " 2>&1")), true
}

// plainArgs: no shell at work outside quotes, and no expansion inside them.
func plainArgs(s string) bool {
	var q rune
	for _, c := range s {
		switch {
		case c == '\n':
			return false
		case q == '\'':
			if c == '\'' {
				q = 0
			}
		case q == '"':
			if c == '"' {
				q = 0
			} else if strings.ContainsRune("$`\\", c) {
				return false
			}
		case c == '\'' || c == '"':
			q = c
		case strings.ContainsRune(";&|$`<>()\\", c):
			return false
		}
	}
	return q == 0
}

func parseTofu(cmd string) (tofuCommand, bool) {
	cmd = strings.TrimSpace(cmd)
	// Agents often start with `cd DIR && `: allow exactly one of those.
	cd := ""
	if rest, ok := strings.CutPrefix(cmd, "cd "); ok {
		d, after, found := strings.Cut(rest, "&&")
		d = strings.TrimSpace(d)
		if !found || d == "" || strings.ContainsAny(d, " \t") {
			return tofuCommand{}, false
		}
		if strings.HasPrefix(d, "~/") {
			if home, err := os.UserHomeDir(); err == nil {
				d = filepath.Join(home, d[2:])
			}
		}
		cd, cmd = d, strings.TrimSpace(after)
	}
	cmd, ok := trimFilters(cmd)
	if !ok || cmd == "" || strings.ContainsAny(cmd, ";&|$`<>()\n\\'\"") {
		return tofuCommand{}, false
	}
	f := strings.Fields(cmd)
	tc := tofuCommand{bin: f[0], cd: cd}
	if b := filepath.Base(f[0]); b != "tofu" && b != "terraform" {
		return tofuCommand{}, false
	}
	i := 1
	for ; i < len(f) && strings.HasPrefix(f[i], "-"); i++ {
		if d, ok := strings.CutPrefix(f[i], "-chdir="); ok {
			tc.chdir = d
		}
	}
	if i == len(f) {
		return tofuCommand{}, false
	}
	tc.verb = f[i]
	var args []string
	for _, a := range f[i+1:] {
		if !strings.HasPrefix(a, "-") {
			args = append(args, a)
		}
	}
	if tc.verb == "apply" && len(args) == 1 {
		tc.planfile = args[0]
	}
	return tc, true
}

// changesState is whether the command can change real things, so the
// sheet never offers to always allow it.
func (tc tofuCommand) changesState() bool {
	switch tc.verb {
	case "apply", "destroy", "import", "taint", "untaint", "state", "force-unlock":
		return true
	}
	return false
}

type planChange struct {
	Address string `json:"address"`
	Mode    string `json:"mode"`
	Change  struct {
		Actions      []string        `json:"actions"`
		Before       json.RawMessage `json:"before"`
		After        json.RawMessage `json:"after"`
		AfterUnknown json.RawMessage `json:"after_unknown"`
		ReplacePaths [][]any         `json:"replace_paths"`
	} `json:"change"`
}

type planJSON struct {
	Errored         bool         `json:"errored"`
	ResourceChanges []planChange `json:"resource_changes"`
	OutputChanges   map[string]struct {
		Actions []string `json:"actions"`
	} `json:"output_changes"`
}

// planSummary is a plan as the sheet shows it.
type planSummary struct {
	counts   string   // "2 to add · 1 to replace"
	destroys int      // destroyed or replaced
	gone     []string // their addresses
	lines    []codeLine
	err      error
}

var planCache struct {
	sync.Mutex
	m map[string]planSummary
}

// readPlan summarises the plan file a tofu apply will use. The serve
// bridge asks often, so results are kept per file and modification time.
func readPlan(tc tofuCommand, cwd string) planSummary {
	dir := cwd
	if tc.cd != "" {
		dir = tc.cd
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(cwd, dir)
		}
	}
	if tc.chdir != "" {
		base := dir
		dir = tc.chdir
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(base, dir)
		}
	}
	path := tc.planfile
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}
	fi, err := os.Stat(path)
	if err != nil {
		return planSummary{err: fmt.Errorf("no plan file at %s", path)}
	}
	key := fmt.Sprintf("%s|%d|%d", path, fi.ModTime().UnixNano(), fi.Size())
	planCache.Lock()
	if s, ok := planCache.m[key]; ok {
		planCache.Unlock()
		return s
	}
	planCache.Unlock()

	s := showPlan(tc, dir, path)
	planCache.Lock()
	if planCache.m == nil {
		planCache.m = map[string]planSummary{}
	}
	planCache.m[key] = s
	planCache.Unlock()
	return s
}

// findTool finds tofu or terraform even when PATH is launchd's bare one,
// as it is for `agentpad serve`, by also trying where they're usually
// installed.
func findTool(name string) (string, error) {
	if p, err := exec.LookPath(name); err == nil || strings.Contains(name, "/") {
		return p, err
	}
	dirs := []string{"/opt/homebrew/bin", "/usr/local/bin"}
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(home, ".local", "bin"), filepath.Join(home, "bin"))
	}
	for _, d := range dirs {
		p := filepath.Join(d, name)
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() && fi.Mode()&0o111 != 0 {
			return p, nil
		}
	}
	return "", exec.ErrNotFound
}

func showPlan(tc tofuCommand, dir, path string) planSummary {
	bin, err := findTool(tc.bin)
	if err != nil {
		return planSummary{err: fmt.Errorf("%s isn't installed here", tc.bin)}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "show", "-json", "-no-color", path)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		msg := err.Error()
		if ee, ok := err.(*exec.ExitError); ok && len(ee.Stderr) > 0 {
			msg = strings.TrimSpace(string(ee.Stderr))
		}
		return planSummary{err: fmt.Errorf("couldn't read the plan: %s", firstLine(msg))}
	}
	var p planJSON
	if err := json.Unmarshal(out, &p); err != nil {
		return planSummary{err: fmt.Errorf("couldn't read the plan: %v", err)}
	}
	return summarise(p)
}

func firstLine(s string) string {
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(strings.Trim(l, "│╷╵ ")); l != "" {
			return l
		}
	}
	return s
}

// summarise lists the changes, the destructive ones first.
func summarise(p planJSON) planSummary {
	type group struct {
		name  string
		kind  lineKind
		lines []string
	}
	var destroy, replace, update, create, read group
	destroy = group{name: "to destroy", kind: lnDel}
	replace = group{name: "to replace", kind: lnDel}
	update = group{name: "to change", kind: lnPlain}
	create = group{name: "to add", kind: lnAdd}
	read = group{name: "to read", kind: lnNote}
	for _, rc := range p.ResourceChanges {
		a := rc.Change.Actions
		switch {
		case len(a) == 2: // delete then create, or the other way round
			why := ""
			if ps := pathNames(rc.Change.ReplacePaths); ps != "" {
				why = " (" + ps + " changed)"
			}
			replace.lines = append(replace.lines, "replace "+rc.Address+why)
		case has(a, "delete"):
			destroy.lines = append(destroy.lines, "destroy "+rc.Address)
		case has(a, "update"):
			what := ""
			if ks := changedKeys(rc.Change.Before, rc.Change.After, rc.Change.AfterUnknown); ks != "" {
				what = ": " + ks
			}
			update.lines = append(update.lines, "~ change "+rc.Address+what)
		case has(a, "create"):
			create.lines = append(create.lines, "add "+rc.Address)
		case has(a, "read"):
			read.lines = append(read.lines, "read "+rc.Address)
		}
	}
	var s planSummary
	s.destroys = len(destroy.lines) + len(replace.lines)
	for _, rc := range p.ResourceChanges {
		if a := rc.Change.Actions; len(a) == 2 || has(a, "delete") {
			s.gone = append(s.gone, rc.Address)
		}
	}
	var counts []string
	for _, g := range []group{create, update, replace, destroy} {
		if n := len(g.lines); n > 0 {
			counts = append(counts, fmt.Sprintf("%d %s", n, g.name))
		}
	}
	for _, g := range []group{destroy, replace, update, create, read} {
		for _, l := range g.lines {
			s.lines = append(s.lines, codeLine{g.kind, l})
		}
	}
	var outs []string
	for name, oc := range p.OutputChanges {
		if !has(oc.Actions, "no-op") {
			outs = append(outs, name)
		}
	}
	sort.Strings(outs)
	if len(outs) > 0 {
		s.lines = append(s.lines, codeLine{lnNote, "outputs: " + strings.Join(outs, ", ")})
	}
	switch {
	case p.Errored:
		s.err = fmt.Errorf("the plan has errors and can't be applied")
	case len(counts) == 0 && len(outs) == 0:
		s.counts = "No changes"
	case len(counts) == 0:
		s.counts = "Only outputs change"
	default:
		s.counts = strings.Join(counts, " · ")
	}
	return s
}

func has(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// pathNames turns replace_paths ([["layout"], ["tags", "a"]]) into
// "layout, tags".
func pathNames(paths [][]any) string {
	seen := map[string]bool{}
	var out []string
	for _, p := range paths {
		if len(p) == 0 {
			continue
		}
		if k, ok := p[0].(string); ok && !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	return strings.Join(out, ", ")
}

// changedKeys names the top-level attributes an update changes, at most
// three of them.
func changedKeys(before, after, unknown json.RawMessage) string {
	var b, a, u map[string]any
	json.Unmarshal(before, &b)
	json.Unmarshal(after, &a)
	json.Unmarshal(unknown, &u)
	var keys []string
	for k, v := range a {
		if !reflect.DeepEqual(b[k], v) {
			keys = append(keys, k)
		}
	}
	for k, v := range u {
		if v == true && !has(keys, k) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	if len(keys) > 3 {
		keys = append(keys[:3], fmt.Sprintf("+%d more", len(keys)-3))
	}
	return strings.Join(keys, ", ")
}

// tofuSheet fills in the sheet for a command that runs tofu or terraform.
// It reports false when the command doesn't, and the ordinary command
// sheet should be used. Anything that could change real things and can't
// be read as a plan gets more caution, not less.
func tofuSheet(sh *sheet, command, description, cwd string) bool {
	tc, ok := parseTofu(command)
	careful := func(title, act, why string) {
		sh.title, sh.act, sh.danger = title, act, true
		sh.warning = warnText(why)
		sh.detail = ""
		sh.code = []codeLine{{lnPlain, command}}
	}
	switch {
	case ok && tc.verb == "apply" && tc.planfile != "":
		sh.title = "Apply a plan"
		ps := readPlan(tc, cwd)
		if ps.err != nil {
			careful("Apply a plan", "Run it", "The sheet couldn't read this plan, so read the command closely")
			sh.sure = "a plan the sheet couldn't read"
			sh.detail = ps.err.Error()
			break
		}
		sh.detail = ps.counts + " · " + filepath.Base(tc.planfile)
		sh.code = append(append([]codeLine{}, ps.lines...), codeLine{lnNote, command})
		if ps.destroys > 0 {
			// Destroying things is where a habit of tapping Allow does harm,
			// so this sheet looks and acts differently.
			sh.danger = true
			sh.act = fmt.Sprintf("Destroy %d", ps.destroys)
			sh.title = fmt.Sprintf("Apply a plan · destroys %d", ps.destroys)
			sh.warning = warnText("Read this closely before approving")
			sh.sure = listOf(ps.gone)
		}
	case ok && tc.verb == "destroy":
		careful("Destroy what Tofu made here", "Destroy all", "This destroys everything in this configuration")
		sh.sure = "everything in this configuration"
	case ok && tc.verb == "apply":
		careful("Apply without a saved plan", "Run it", "There's no saved plan to show, so read the command closely")
		sh.sure = "an apply with no saved plan"
	case ok && tc.changesState():
		careful("Change Tofu's state", "Run it", "This changes what Tofu tracks, so read the command closely")
		sh.sure = "a change to what Tofu tracks"
	case !ok && tofuChange.MatchString(command):
		careful("Run a command that changes infrastructure", "Run it", "The sheet can't read this command, so read it closely")
		sh.sure = "a command the sheet couldn't read"
	default:
		return false
	}
	sh.prose = description
	return true
}

// tofuChange finds tofu or terraform changing things anywhere in a command
// the sheet can't read.
var tofuChange = regexp.MustCompile(`\b(tofu|terraform)\b[^;&|\n]*\b(apply|destroy|import|state|taint|force-unlock)\b`)

// warnText addresses the warning to the person, when we know their name.
func warnText(s string) string {
	if n := firstName(); n != "" {
		s += ", " + n
	}
	return s + "."
}

// firstName is who the warning speaks to: AGENTPAD_NAME, or the first word
// of the account's full name.
func firstName() string {
	if n := strings.TrimSpace(os.Getenv("AGENTPAD_NAME")); n != "" {
		return n
	}
	if u, err := user.Current(); err == nil {
		if f := strings.Fields(u.Name); len(f) > 0 {
			return f[0]
		}
	}
	return ""
}

// showsMore is whether the sheet shows something Claude Code's own prompt
// doesn't: a tofu or terraform command that changes things gets the plan or
// a warning, so it floats even over the agent's own pane.
func showsMore(in hookInput) bool {
	if in.ToolName != "Bash" {
		return false
	}
	var input struct {
		Command string `json:"command"`
	}
	json.Unmarshal(in.ToolInput, &input)
	if tc, ok := parseTofu(input.Command); ok {
		return tc.changesState()
	}
	return tofuChange.MatchString(input.Command)
}

// listOf names up to two things and counts the rest: "a, b and 3 more".
func listOf(names []string) string {
	switch len(names) {
	case 0:
		return ""
	case 1:
		return names[0]
	case 2:
		return names[0] + " and " + names[1]
	}
	return fmt.Sprintf("%s, %s and %d more", names[0], names[1], len(names)-2)
}
