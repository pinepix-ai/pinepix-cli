package cli

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/pinepix-ai/pinepix-cli/internal/schema"
)

type positionalArgSpec struct {
	name     string
	required bool
	variadic bool
}

var (
	reqPositionalRe = regexp.MustCompile(`^<([^>]+)>$`)
	optPositionalRe = regexp.MustCompile(`^\[([^\]]+)\]$`)
)

func parseUsePositionalArgs(use string) []positionalArgSpec {
	fields := strings.Fields(use)
	if len(fields) <= 1 {
		return nil
	}
	var args []positionalArgSpec
	seen := make(map[string]struct{})
	for _, tok := range fields[1:] {
		var spec positionalArgSpec
		if m := reqPositionalRe.FindStringSubmatch(tok); m != nil {
			spec.name = strings.TrimSuffix(m[1], "...")
			spec.required = true
			spec.variadic = strings.HasSuffix(m[1], "...")
		} else if m := optPositionalRe.FindStringSubmatch(tok); m != nil {
			spec.name = strings.TrimSuffix(m[1], "...")
			spec.required = false
			spec.variadic = strings.HasSuffix(m[1], "...")
		} else {
			continue
		}
		if _, dup := seen[spec.name]; dup {
			continue
		}
		seen[spec.name] = struct{}{}
		args = append(args, spec)
	}
	return args
}

func matchesVariadicPositionalParam(cmdPath, argName string, params map[string]schema.ParamSchema) bool {
	if cmdPath == "media stage" && argName == "file-or-url" {
		_, ok := params["args"]
		return ok
	}
	return false
}

func isVariadicPositionalAlias(cmdPath, paramName string, posArgs []positionalArgSpec) bool {
	if cmdPath == "media stage" && paramName == "args" && len(posArgs) > 0 {
		return true
	}
	return false
}

func schemaDefaultMatchesFlag(schemaDef any, f *pflag.Flag) bool {
	switch f.Value.Type() {
	case "duration":
		gotDur, err1 := time.ParseDuration(f.DefValue)
		wantStr, ok := schemaDef.(string)
		if !ok {
			return false
		}
		wantDur, err2 := time.ParseDuration(wantStr)
		return err1 == nil && err2 == nil && gotDur == wantDur
	case "bool":
		gotBool, err := strconv.ParseBool(f.DefValue)
		wantBool, ok := schemaDef.(bool)
		return err == nil && ok && gotBool == wantBool
	case "int", "int64":
		gotInt, err := strconv.ParseInt(f.DefValue, 10, 64)
		if err != nil {
			return false
		}
		switch v := schemaDef.(type) {
		case int:
			return gotInt == int64(v)
		case int64:
			return gotInt == v
		case float64:
			return float64(gotInt) == v
		default:
			return false
		}
	case "float64":
		gotF, err := strconv.ParseFloat(f.DefValue, 64)
		if err != nil {
			return false
		}
		switch v := schemaDef.(type) {
		case float64:
			return gotF == v
		case int:
			return gotF == float64(v)
		default:
			return false
		}
	case "stringSlice", "stringArray":
		sv, ok := f.Value.(pflag.SliceValue)
		if !ok {
			return false
		}
		wantSlice, ok := schemaDef.([]string)
		if !ok {
			return false
		}
		return reflect.DeepEqual(sv.GetSlice(), wantSlice)
	default:
		return fmt.Sprint(schemaDef) == f.DefValue
	}
}

var (
	inlineCodeRe = regexp.MustCompile("`([^`\n]+)`")
	shellTokRe   = regexp.MustCompile(`"((?:[^"\\]|\\.)*)"|'([^']*)'|(\S+)`)
)

func TestSkillsCommandsMatchCLI(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}

	var docFiles []string
	readmePath := filepath.Join(repoRoot, "README.md")
	if _, err := os.Stat(readmePath); err == nil {
		docFiles = append(docFiles, readmePath)
	}
	skillsDir := filepath.Join(repoRoot, "skills")
	err = filepath.WalkDir(skillsDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !d.IsDir() && strings.HasSuffix(d.Name(), ".md") {
			docFiles = append(docFiles, path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk skills dir: %v", err)
	}
	if len(docFiles) == 0 {
		t.Fatal("expected README.md and skills/**/*.md files to validate")
	}

	app, _, _, _, _ := newTestApp(t, "http://127.0.0.1:1")
	root := app.NewRootCmd()

	checked := 0
	for _, docPath := range docFiles {
		raw, err := os.ReadFile(docPath)
		if err != nil {
			t.Fatalf("read %s: %v", docPath, err)
		}
		rel, _ := filepath.Rel(repoRoot, docPath)
		invocations := extractPinepixInvocations(string(raw))
		for _, inv := range invocations {
			checked++
			validateDocInvocation(t, root, rel, inv)
		}
	}
	if checked < 20 {
		t.Fatalf("expected to validate at least 20 documented pinepix invocations, got %d", checked)
	}
}

type docInvocation struct {
	line   int
	raw    string
	inline bool
}

func extractPinepixInvocations(markdown string) []docInvocation {
	lines := strings.Split(markdown, "\n")
	var out []docInvocation
	inFence := false
	fenceLang := ""
	var pendingLine string
	pendingStart := 0

	flushPending := func() {
		if strings.TrimSpace(pendingLine) == "" {
			return
		}
		for _, seg := range splitShellSegments(pendingLine) {
			if cmd := trimToPinepixCommand(seg); cmd != "" {
				out = append(out, docInvocation{line: pendingStart, raw: cmd})
			}
		}
		pendingLine = ""
		pendingStart = 0
	}

	for idx, rawLine := range lines {
		lineNo := idx + 1
		trimmed := strings.TrimSpace(rawLine)
		if strings.HasPrefix(trimmed, "```") {
			if inFence {
				flushPending()
				inFence = false
				fenceLang = ""
			} else {
				inFence = true
				fenceLang = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(trimmed, "```")))
			}
			continue
		}

		if inFence {
			if fenceLang != "" && fenceLang != "bash" && fenceLang != "sh" && fenceLang != "shell" && fenceLang != "zsh" {
				continue
			}
			if pendingLine == "" && (trimmed == "" || strings.HasPrefix(trimmed, "#")) {
				continue
			}
			if pendingLine == "" {
				pendingStart = lineNo
			}
			if strings.HasSuffix(trimmed, `\`) {
				pendingLine += " " + strings.TrimSpace(strings.TrimSuffix(trimmed, `\`))
				continue
			}
			pendingLine += " " + trimmed
			flushPending()
			continue
		}

		// Outside fenced blocks, scan inline backtick spans that look like `pinepix ...`.
		for _, m := range inlineCodeRe.FindAllStringSubmatch(rawLine, -1) {
			span := strings.TrimSpace(m[1])
			for _, seg := range splitShellSegments(span) {
				if cmd := trimToPinepixCommand(seg); cmd != "" {
					out = append(out, docInvocation{line: lineNo, raw: cmd, inline: true})
				}
			}
		}
	}
	flushPending()
	return out
}

func splitShellSegments(line string) []string {
	// Cut heredocs/redirects/comments and split pipelines (`|` / `&&` / `;`) while respecting quotes.
	var segs []string
	var cur strings.Builder
	inSingle, inDouble := false, false
	for i := 0; i < len(line); i++ {
		c := line[i]
		if c == '\'' && !inDouble {
			inSingle = !inSingle
			cur.WriteByte(c)
			continue
		}
		if c == '"' && !inSingle {
			inDouble = !inDouble
			cur.WriteByte(c)
			continue
		}
		if !inSingle && !inDouble {
			if c == '#' && (i == 0 || line[i-1] == ' ' || line[i-1] == '\t') {
				break
			}
			if c == ';' {
				segs = append(segs, cur.String())
				cur.Reset()
				continue
			}
			if c == '&' && i+1 < len(line) && line[i+1] == '&' {
				segs = append(segs, cur.String())
				cur.Reset()
				i++
				continue
			}
			if c == '|' && (i == 0 || line[i-1] == ' ') && (i+1 >= len(line) || line[i+1] == ' ' || line[i+1] == '|') {
				segs = append(segs, cur.String())
				cur.Reset()
				if i+1 < len(line) && line[i+1] == '|' {
					i++
				}
				continue
			}
		}
		cur.WriteByte(c)
	}
	if cur.Len() > 0 {
		segs = append(segs, cur.String())
	}
	return segs
}

func trimToPinepixCommand(seg string) string {
	s := strings.TrimSpace(seg)
	if s == "" {
		return ""
	}
	// Strip leading env assignments or `printf ...` left-hand side already split.
	fields := strings.Fields(s)
	start := -1
	for i, f := range fields {
		if f == "pinepix" {
			start = i
			break
		}
		if strings.Contains(f, "=") {
			continue
		}
		return ""
	}
	if start < 0 || start+1 >= len(fields) {
		return ""
	}
	// Skip prose/template references that aren't concrete subcommands.
	next := fields[start+1]
	if strings.HasPrefix(next, "<") || strings.HasPrefix(next, "[") || strings.HasPrefix(next, "-") || next == "..." {
		return ""
	}
	// Skip non-command notices like `pinepix 0.7.0 is available`.
	if len(next) > 0 && next[0] >= '0' && next[0] <= '9' {
		return ""
	}
	idx := strings.Index(s, "pinepix ")
	if idx < 0 {
		return ""
	}
	return strings.TrimSpace(s[idx:])
}

func validateDocInvocation(t *testing.T, root *cobra.Command, file string, inv docInvocation) {
	t.Helper()
	// Strip heredoc markers like `<<'EOF'` and optional bracket wrappers `[--flag <v>]`.
	cleaned := inv.raw
	if idx := strings.Index(cleaned, "<<"); idx >= 0 {
		cleaned = strings.TrimSpace(cleaned[:idx])
	}
	cleaned = strings.ReplaceAll(cleaned, "[", " ")
	cleaned = strings.ReplaceAll(cleaned, "]", " ")

	var tokens []string
	for _, m := range shellTokRe.FindAllStringSubmatch(cleaned, -1) {
		tok := m[1] + m[2] + m[3]
		if tok == "" || tok == "..." || tok == "|" {
			continue
		}
		tokens = append(tokens, tok)
	}
	if len(tokens) < 2 || tokens[0] != "pinepix" {
		return
	}
	args := tokens[1:]

	// Handle compact shorthand in docs like `pinepix media list|get|promote|delete` or `pinepix remake list|status`.
	expanded := expandPipeSubcommandShorthand(args)
	for _, variant := range expanded {
		validateSingleDocCommand(t, root, file, inv.line, inv.raw, variant)
	}
}

func expandPipeSubcommandShorthand(args []string) [][]string {
	for i, tok := range args {
		if strings.HasPrefix(tok, "-") || strings.HasPrefix(tok, "<") {
			break
		}
		if strings.Contains(tok, "|") && !strings.Contains(tok, "=") {
			parts := strings.Split(tok, "|")
			out := make([][]string, 0, len(parts))
			for _, p := range parts {
				p = strings.TrimSpace(p)
				if p == "" {
					continue
				}
				cp := append([]string(nil), args...)
				cp[i] = p
				out = append(out, cp)
			}
			if len(out) > 0 {
				return out
			}
		}
	}
	return [][]string{args}
}

func validateSingleDocCommand(t *testing.T, root *cobra.Command, file string, line int, raw string, args []string) {
	t.Helper()
	// Walk Cobra command tree consuming subcommand tokens before flags/positional args.
	cur := root
	consumed := 0
	for consumed < len(args) {
		tok := args[consumed]
		if strings.HasPrefix(tok, "-") || strings.HasPrefix(tok, "<") {
			break
		}
		var next *cobra.Command
		for _, sub := range cur.Commands() {
			if sub.Name() == tok || sub.HasAlias(tok) {
				next = sub
				break
			}
		}
		if next == nil {
			break
		}
		cur = next
		consumed++
	}
	if cur == root {
		t.Errorf("%s:%d: unknown pinepix subcommand in %q", file, line, raw)
		return
	}
	// If cur is a non-runnable group and the next token is a plain word (not flag/placeholder), it's a typo'd subcommand.
	if cur.HasSubCommands() && consumed < len(args) {
		nextTok := args[consumed]
		if !strings.HasPrefix(nextTok, "-") && !strings.HasPrefix(nextTok, "<") && !strings.HasPrefix(nextTok, "$") && !strings.Contains(nextTok, "/") {
			t.Errorf("%s:%d: unknown subcommand %q under %q in %q", file, line, nextTok, cur.CommandPath(), raw)
			return
		}
	}

	// Validate every --flag / -x referenced in this command invocation exists on cur (local or inherited).
	allFlags := cur.Flags()
	inherited := cur.InheritedFlags()
	for i := consumed; i < len(args); i++ {
		tok := args[i]
		if tok == "--" {
			break
		}
		if strings.HasPrefix(tok, "--") {
			name := strings.TrimPrefix(tok, "--")
			if eq := strings.IndexByte(name, '='); eq >= 0 {
				name = name[:eq]
			}
			// Skip wildcard documentation tokens like `--ref*` or placeholder `--<flag>`.
			if name == "" || strings.ContainsAny(name, "*<>") {
				continue
			}
			f := allFlags.Lookup(name)
			if f == nil {
				f = inherited.Lookup(name)
			}
			if f == nil {
				t.Errorf("%s:%d: unknown flag --%s for %q in %q", file, line, name, cur.CommandPath(), raw)
				continue
			}
			// Skip separate value token for non-bool flags.
			if !strings.Contains(tok, "=") && f.Value.Type() != "bool" && i+1 < len(args) {
				i++
			}
		} else if strings.HasPrefix(tok, "-") && len(tok) == 2 && tok != "-" {
			short := tok[1:]
			f := allFlags.ShorthandLookup(short)
			if f == nil {
				f = inherited.ShorthandLookup(short)
			}
			if f == nil {
				t.Errorf("%s:%d: unknown shorthand flag -%s for %q in %q", file, line, short, cur.CommandPath(), raw)
				continue
			}
			if f.Value.Type() != "bool" && i+1 < len(args) {
				i++
			}
		}
	}
}
