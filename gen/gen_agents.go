//go:build ignore

// Command gen_agents generates internal/agents/table.go from
// gen/upstream/agents.ts. Vendored upstream sources are the single source of
// truth (SPEC.md, Decision 16). The generated file is committed; the binary
// embeds the table and never fetches at runtime. Regeneration must be
// byte-stable for the same vendored input.
//
// Usage: go run gen/gen_agents.go
package main

import (
	"fmt"
	"go/format"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var (
	root = mustRoot()
	src  = filepath.Join(root, "gen", "upstream", "agents.ts")
	out  = filepath.Join(root, "internal", "agents", "table.go")
)

func mustRoot() string {
	// The generator is run from the repo root via `go run gen/gen_agents.go`.
	wd, err := os.Getwd()
	if err != nil {
		fatal("getwd: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wd, "gen", "upstream", "agents.ts")); err != nil {
		fatal("gen/upstream/agents.ts not found relative to %s; run from the repo root", wd)
	}
	return wd
}

func fatal(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "gen_agents: "+format+"\n", args...)
	os.Exit(1)
}

// pathSub maps a TS path expression to a template string. Longer expressions
// first.
var pathSubs = []struct{ pat, tpl string }{
	{"join(configHome, 'agents/skills')", "{configHome}/agents/skills"},
	{"join(xdgConfig ?? join(home, '.config'), 'agents/skills')", "{configHome}/agents/skills"},
	{"join(zedFlatpakConfigHome, 'zed')", "{flatpakConfig}/zed"},
	{"join(zedAppDataHome, 'Zed')", "{appData}/Zed"},
	{"join(codexHome, 'skills')", "{env:CODEX_HOME|.codex}/skills"},
	{"join(claudeHome, 'skills')", "{env:CLAUDE_CONFIG_DIR|.claude}/skills"},
	{"join(vibeHome, 'skills')", "{env:VIBE_HOME|.vibe}/skills"},
	{"join(hermesHome, 'skills')", "{env:HERMES_HOME|.hermes}/skills"},
	{"join(autohandHome, 'skills')", "{env:AUTOHAND_HOME|.autohand}/skills"},
	{"join(grokHome, 'skills')", "{env:GROK_HOME|.grok}/skills"},
	{"join(sarvamHome, 'skills')", "{env:SARVAM_HOME|.sarvam}/skills"},
	{"join(reasonixHome, 'skills')", "{env:REASONIX_HOME|.reasonix}/skills"},
}

// helperDetects maps upstream's named detection helpers to their path lists.
var helperDetects = map[string][]string{
	"isZCodeInstalled":          {"{home}/.zcode", "/Applications/ZCode.app"},
	"isKimchiInstalled":         {"{home}/.config/kimchi"},
	"isMiniMaxCodeInstalled":    {"{home}/.minimax", "/Applications/MiniMax Code.app"},
	"isPositAssistantInstalled": {"{home}/.positai"},
}

// specHelperDetects maps helpers whose arguments moved into AGENT_SPECS.
var specHelperDetects = map[string][]string{
	"isAstrBotInstalled":        {"{home}/.astrbot", "{cwd}/astrbot", "{cwd}/data/plugins"},
	"isZCodeInstalled":          {"{home}/.zcode", "/Applications/ZCode.app"},
	"isKimchiInstalled":         {"{home}/.config/kimchi"},
	"isMiniMaxCodeInstalled":    {"{home}/.minimax", "/Applications/MiniMax Code.app"},
	"isPositAssistantInstalled": {"{home}/.posit/assistant", "{home}/.positai"},
}

func tsString(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if len(s) >= 2 {
		if (s[0] == '\'' && s[len(s)-1] == '\'') || (s[0] == '"' && s[len(s)-1] == '"') {
			return s[1 : len(s)-1], true
		}
	}
	return "", false
}

var (
	reJoinCwd       = regexp.MustCompile(`^join\(cwd, (['"].+['"])\)$`)
	reJoinHome      = regexp.MustCompile(`^join\(home, (['"].+['"])\)$`)
	reJoinConfig    = regexp.MustCompile(`^join\(configHome, (['"].+['"])\)$`)
	reJoinNamedHome = regexp.MustCompile(`^join\((\w+Home), (['"].+['"])\)$`)
	reBareHome      = regexp.MustCompile(`^(codexHome|claudeHome|vibeHome|hermesHome|autohandHome|grokHome|sarvamHome|reasonixHome)$`)
	reEnvHome       = regexp.MustCompile(`^envHome\('([^']+)', '([^']+)', home\)$`)
	reJoinEnvHome   = regexp.MustCompile(`^join\(envHome\('([^']+)', '([^']+)', home\), (['"].+['"])\)$`)
)

func convertPath(expr string, cwdOK bool) *string {
	expr = strings.TrimSpace(expr)
	if expr == "undefined" {
		return nil
	}
	if cwdOK {
		if m := reJoinCwd.FindStringSubmatch(expr); m != nil {
			lit, _ := tsString(m[1])
			return new("{cwd}/" + lit)
		}
	}
	if lit, ok := tsString(expr); ok {
		return new(lit)
	}
	if expr == "getOpenClawGlobalSkillsDir()" {
		// Runtime pick: first existing of these, else the .openclaw default.
		return new("{pickExisting:{home}/.openclaw/skills|{home}/.clawdbot/skills|{home}/.moltbot/skills}")
	}
	if expr == "getReasonixHome(home)" {
		return new("{env:REASONIX_HOME|.reasonix}")
	}
	if m := reEnvHome.FindStringSubmatch(expr); m != nil {
		return new("{env:" + m[1] + "|" + m[2] + "}")
	}
	if m := reBareHome.FindStringSubmatch(expr); m != nil {
		return new("{" + m[1] + "}")
	}
	for _, ps := range pathSubs {
		if expr == ps.pat {
			return new(ps.tpl)
		}
	}
	if m := reJoinHome.FindStringSubmatch(expr); m != nil {
		lit, _ := tsString(m[1])
		return new("{home}/" + lit)
	}
	if m := reJoinConfig.FindStringSubmatch(expr); m != nil {
		lit, _ := tsString(m[1])
		return new("{configHome}/" + lit)
	}
	if m := reJoinNamedHome.FindStringSubmatch(expr); m != nil {
		lit, _ := tsString(m[2])
		return new("{env:" + m[1] + "}/" + lit)
	}
	return new("UNPARSED:" + expr)
}

func convertSpecPath(expr string) *string {
	expr = strings.TrimSpace(expr)
	if lit, ok := tsString(expr); ok {
		return new("{home}/" + lit)
	}
	if arrow := strings.Index(expr, "=>"); arrow >= 0 {
		expr = strings.TrimSpace(expr[arrow+2:])
	}
	expr = strings.Replace(expr, "getOpenClawGlobalSkillsDir(home)", "getOpenClawGlobalSkillsDir()", 1)
	if m := reJoinEnvHome.FindStringSubmatch(expr); m != nil {
		lit, _ := tsString(m[3])
		return new("{env:" + m[1] + "|" + m[2] + "}/" + lit)
	}
	return convertPath(expr, false)
}

type entry struct {
	key          string
	fields       map[string]string
	bools        map[string]bool
	detect       string
	detectIsExpr bool
	spec         bool
}

var reEntryStart = regexp.MustCompile(`^  ('?[\w-]+'?): \{$`)

func splitEntries(body string) [][2]string {
	var entries [][2]string
	lines := strings.Split(body, "\n")
	depth := 0
	key := ""
	start := 0
	for lineno, line := range lines {
		if depth == 0 {
			if m := reEntryStart.FindStringSubmatch(line); m != nil {
				key = strings.Trim(m[1], "'")
				start = lineno
				depth = 1
				continue
			}
		} else if key != "" {
			depth += strings.Count(line, "{") - strings.Count(line, "}")
			if depth == 0 {
				entries = append(entries, [2]string{key, strings.Join(lines[start:lineno+1], "\n")})
				key = ""
			}
		}
	}
	return entries
}

var boolFields = []string{"showInUniversalList", "showInUniversalPrompt", "globalReadsCanonical", "createProjectSkillsDirByDefault"}

var (
	reDetectBlock     = regexp.MustCompile(`(?s)detectInstalled:\s*async \((\w*)[^)]*\)[^=]*=>\s*\{(.*?)\n    \}`)
	reDetectExpr      = regexp.MustCompile(`(?m)detectInstalled:\s*async \(\)\s*=>\s*(.+?),?$`)
	reSpecDetectText  = regexp.MustCompile(`(?m)^\s+detect:\s*('[^']+'),?\s*$`)
	reSpecDetectBlock = regexp.MustCompile(`(?s)detect:\s*\([^)]*\)\s*=>\s*\{(.*?)\n    \}`)
	reSpecDetectExpr  = regexp.MustCompile(`(?ms)^\s+detect:\s*\([^)]*\)\s*=>\s*(.*?),?\n  \},?$`)
)

func parseEntry(key, text string) entry {
	e := entry{key: key, fields: map[string]string{}, bools: map[string]bool{}}
	e.spec = !strings.Contains(text, "detectInstalled:")
	fields := []string{"name", "displayName", "skillsDir", "globalSkillsDir"}
	if e.spec {
		e.fields["name"] = goStr(key)
		fields = []string{"displayName", "skillsDir", "globalSkillsDir"}
	}
	for _, field := range fields {
		re := regexp.MustCompile(`(?m)^\s+` + field + `: (.+?),?$`)
		m := re.FindStringSubmatch(text)
		if m == nil {
			if e.spec && field == "globalSkillsDir" {
				e.fields[field] = "undefined"
				continue
			}
			fatal("entry %s: missing %s", key, field)
		}
		e.fields[field] = strings.TrimRight(strings.TrimSpace(m[1]), ",")
	}
	for _, field := range boolFields {
		re := regexp.MustCompile(`(?m)^\s+` + field + `: (true|false)`)
		if m := re.FindStringSubmatch(text); m != nil {
			e.bools[field] = m[1] == "true"
		}
	}
	if !e.spec {
		if dm := reDetectBlock.FindStringSubmatch(text); dm != nil {
			e.detect = dm[2]
			return e
		}
		if dm := reDetectExpr.FindStringSubmatch(text); dm != nil {
			e.detect = "return " + strings.TrimRight(strings.TrimSpace(dm[1]), ",")
			e.detectIsExpr = true
			return e
		}
		fatal("entry %s: missing detectInstalled", key)
	}
	if dm := reSpecDetectText.FindStringSubmatch(text); dm != nil {
		e.detect = "return existsSync(join(home, " + dm[1] + "))"
		return e
	}
	if dm := reSpecDetectBlock.FindStringSubmatch(text); dm != nil {
		e.detect = dm[1]
		return e
	}
	if dm := reSpecDetectExpr.FindStringSubmatch(text); dm != nil {
		e.detect = "return " + strings.TrimSpace(dm[1])
		e.detectIsExpr = true
		return e
	}
	fatal("entry %s: missing detect", key)
	return e
}

var (
	reHelperCall  = regexp.MustCompile(`return\s+(is\w+Installed)\([^)]*\)`)
	rePkgDep      = regexp.MustCompile(`packageJsonHasDependency\(((?:[^()]|\([^()]*\))+), ('[^']+')\)`)
	reExistsSync  = regexp.MustCompile(`existsSync\(((?:[^()]|\([^()]*\))*)\)`)
	reReturnFalse = regexp.MustCompile(`return\s+false`)
)

type detectRule struct {
	kind  string
	paths []string
	dep   string
}

func parseDetect(e entry) detectRule {
	key, body := e.key, e.detect
	if reReturnFalse.MatchString(body) && key == "universal" {
		return detectRule{kind: "never"}
	}
	if m := reHelperCall.FindStringSubmatch(body); m != nil {
		name := m[1]
		paths, ok := helperDetects[name]
		if e.spec {
			paths, ok = specHelperDetects[name]
		}
		if !ok {
			fatal("entry %s: unknown helper %s", key, name)
		}
		return detectRule{kind: "anyPathExists", paths: paths}
	}
	if strings.Contains(body, "packageJsonHasDependency") {
		m := rePkgDep.FindStringSubmatch(body)
		if m == nil {
			fatal("entry %s: unparsable packageJsonHasDependency", key)
		}
		p := convertPath(strings.TrimSpace(m[1]), true)
		dep, _ := tsString(m[2])
		if p == nil || strings.HasPrefix(*p, "UNPARSED:") {
			fatal("entry %s: unparsable packageJsonHasDependency path %q", key, m[1])
		}
		return detectRule{kind: "packageJsonHasDependency", paths: []string{*p}, dep: dep}
	}
	var paths []string
	for _, m := range reExistsSync.FindAllStringSubmatch(body, -1) {
		p := convertPath(m[1], strings.Contains(body, "cwd"))
		if p == nil {
			continue
		}
		if strings.HasPrefix(*p, "UNPARSED:") {
			fatal("entry %s: %s", key, *p)
		}
		paths = append(paths, *p)
	}
	if len(paths) == 0 {
		fatal("entry %s: unparsable detectInstalled body:\n%s", key, body)
	}
	kind := "anyPathExists"
	if strings.Contains(body, "&&") {
		kind = "allPathsExist"
	}
	return detectRule{kind: kind, paths: paths}
}

func goStr(s string) string {
	return `"` + strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), `"`, `\"`) + `"`
}

func main() {
	data, err := os.ReadFile(src)
	if err != nil {
		fatal("read %s: %v", src, err)
	}
	srcText := string(data)
	pinBytes, err := os.ReadFile(filepath.Join(root, "gen", "upstream", "PIN"))
	if err != nil {
		fatal("read PIN: %v", err)
	}
	pin := strings.TrimSpace(string(pinBytes))

	specs := strings.Contains(srcText, "const AGENT_SPECS")
	ai := strings.Index(srcText, "export const agents")
	if specs {
		ai = strings.Index(srcText, "const AGENT_SPECS")
	}
	if ai < 0 {
		fatal("agents record not found")
	}
	body := srcText[ai:]
	if ei := strings.Index(body, "\n};"); ei >= 0 {
		body = body[:ei]
	}
	entries := splitEntries(body)
	if len(entries) == 0 {
		fatal("no agent entries parsed")
	}

	var legacyDirs []string
	if specs {
		legacyRe := regexp.MustCompile(`(?s)legacySkillsDirs:\s*\[(.*?)\]`)
		seen := map[string]bool{}
		for _, kv := range entries {
			for _, lm := range legacyRe.FindAllStringSubmatch(kv[1], -1) {
				for _, m := range regexp.MustCompile(`'[^']+'`).FindAllString(lm[1], -1) {
					if d, ok := tsString(m); ok && !seen[d] {
						seen[d] = true
						legacyDirs = append(legacyDirs, d)
					}
				}
			}
		}
	} else {
		legacyRe := regexp.MustCompile(`(?s)LEGACY_AGENT_PROJECT_SKILL_DIRS = \[(.*?)\]`)
		lm := legacyRe.FindStringSubmatch(srcText)
		if lm == nil {
			fatal("LEGACY_AGENT_PROJECT_SKILL_DIRS not found")
		}
		for _, m := range regexp.MustCompile(`'[^']+'`).FindAllString(lm[1], -1) {
			if d, ok := tsString(m); ok {
				legacyDirs = append(legacyDirs, d)
			}
		}
	}
	sort.Strings(legacyDirs)

	var b strings.Builder
	b.WriteString("// Code generated by gen/gen_agents.go from gen/upstream/agents.ts @ " + pin + ". DO NOT EDIT.\n\n")
	b.WriteString("package agents\n\n")
	b.WriteString("// Agent is one row of the embedded upstream agent table.\n")
	b.WriteString("type Agent struct {\n")
	b.WriteString("\tName string\n")
	b.WriteString("\tDisplayName string\n")
	b.WriteString("\t// SkillsDir is the project-relative skills directory.\n")
	b.WriteString("\tSkillsDir string\n")
	b.WriteString("\t// GlobalSkillsDir is a path template ({home}, {configHome}, {env:VAR|default});\n")
	b.WriteString("\t// empty means the agent does not support global installs.\n")
	b.WriteString("\tGlobalSkillsDir string\n")
	b.WriteString("\tDetect DetectRule\n")
	b.WriteString("\tShowInUniversalList bool\n")
	b.WriteString("\tShowInUniversalPrompt bool\n")
	b.WriteString("\tGlobalReadsCanonical bool\n")
	b.WriteString("\tCreateProjectSkillsDirByDefault bool\n")
	b.WriteString("}\n\n")
	b.WriteString("// DetectRule is the embedded form of upstream's detectInstalled.\n")
	b.WriteString("type DetectRule struct {\n")
	b.WriteString("\tKind string // \"never\", \"anyPathExists\", \"allPathsExist\", \"packageJsonHasDependency\"\n")
	b.WriteString("\tPaths []string\n")
	b.WriteString("\tDependency string\n")
	b.WriteString("}\n\n")
	b.WriteString("// Table maps agent name to config. Key order is sorted for stable output.\n")
	b.WriteString("var Table = map[string]Agent{\n")

	// Sort entries by key for stable output.
	keys := make([]string, 0, len(entries))
	texts := map[string]string{}
	for _, kv := range entries {
		keys = append(keys, kv[0])
		texts[kv[0]] = kv[1]
	}
	sort.Strings(keys)

	for _, key := range keys {
		e := parseEntry(key, texts[key])
		name, _ := tsString(e.fields["name"])
		if name != key {
			fatal("entry %s: name field %q != key", key, name)
		}
		disp, _ := tsString(e.fields["displayName"])
		skills, _ := tsString(e.fields["skillsDir"])
		gsd := convertPath(e.fields["globalSkillsDir"], false)
		if specs {
			gsd = convertSpecPath(e.fields["globalSkillsDir"])
		}
		if gsd != nil && strings.HasPrefix(*gsd, "UNPARSED:") {
			fatal("entry %s: %s", key, *gsd)
		}
		dr := parseDetect(e)

		b.WriteString("\t" + goStr(key) + ": {\n")
		b.WriteString("\t\tName: " + goStr(name) + ",\n")
		b.WriteString("\t\tDisplayName: " + goStr(disp) + ",\n")
		b.WriteString("\t\tSkillsDir: " + goStr(skills) + ",\n")
		if gsd != nil {
			b.WriteString("\t\tGlobalSkillsDir: " + goStr(*gsd) + ",\n")
		}
		var plist []string
		for _, p := range dr.paths {
			plist = append(plist, goStr(p))
		}
		if dr.dep != "" {
			b.WriteString("\t\tDetect: DetectRule{Kind: " + goStr(dr.kind) + ", Paths: []string{" + strings.Join(plist, ", ") + "}, Dependency: " + goStr(dr.dep) + "},\n")
		} else {
			b.WriteString("\t\tDetect: DetectRule{Kind: " + goStr(dr.kind) + ", Paths: []string{" + strings.Join(plist, ", ") + "}},\n")
		}
		boolField := func(field string, def bool) string {
			if v, ok := e.bools[field]; ok {
				if v {
					return "true"
				}
				return "false"
			}
			if def {
				return "true"
			}
			return "false"
		}
		b.WriteString("\t\tShowInUniversalList: " + boolField("showInUniversalList", true) + ",\n")
		b.WriteString("\t\tShowInUniversalPrompt: " + boolField("showInUniversalPrompt", true) + ",\n")
		b.WriteString("\t\tGlobalReadsCanonical: " + boolField("globalReadsCanonical", true) + ",\n")
		b.WriteString("\t\tCreateProjectSkillsDirByDefault: " + boolField("createProjectSkillsDirByDefault", false) + ",\n")
		b.WriteString("\t},\n")
	}

	// Local addition: omp is not an upstream agent. Emitted as a literal so the
	// generated file stays byte-stable without touching vendored agents.ts.
	b.WriteString("\t\"omp\": {\n")
	b.WriteString("\t\tName: \"omp\",\n")
	b.WriteString("\t\tDisplayName: \"omp\",\n")
	b.WriteString("\t\tSkillsDir: \".agents/skills\",\n")
	b.WriteString("\t\tGlobalSkillsDir: \"{home}/.omp/agent/skills\",\n")
	b.WriteString("\t\tDetect: DetectRule{Kind: \"anyPathExists\", Paths: []string{\"{home}/.omp/agent\"}},\n")
	b.WriteString("\t\tShowInUniversalList: true,\n")
	b.WriteString("\t\tShowInUniversalPrompt: true,\n")
	b.WriteString("\t\tGlobalReadsCanonical: false,\n")
	b.WriteString("\t\tCreateProjectSkillsDirByDefault: false,\n")
	b.WriteString("\t},\n")

	b.WriteString("}\n\n")
	b.WriteString("// LegacyProjectSkillDirs are project skill dirs from before agents moved to\n")
	b.WriteString("// the universal .agents/skills; upstream keeps them searchable.\n")
	b.WriteString("var LegacyProjectSkillDirs = []string{\n")
	for _, d := range legacyDirs {
		b.WriteString("\t" + goStr(d) + ",\n")
	}
	b.WriteString("}\n")

	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		fatal("mkdir: %v", err)
	}
	// Format before writing so regeneration is byte-stable (gofmt-aligned)
	// without a manual gofmt pass.
	formatted, err := format.Source([]byte(b.String()))
	if err != nil {
		fatal("format generated source: %v", err)
	}
	if err := os.WriteFile(out, formatted, 0o644); err != nil {
		fatal("write %s: %v", out, err)
	}
	fmt.Printf("gen_agents: wrote %s (%d agents + omp, %d legacy dirs)\n", out, len(entries), len(legacyDirs))
}
