package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unpx/internal/fetch"
	"unpx/internal/lock"
	"unpx/internal/prompt"
	"unpx/internal/uplock"
)

func writeAdoptSkill(t *testing.T, root, name, content string) string {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestAdoptNoninteractiveGuards(t *testing.T) {
	for _, tt := range []struct {
		name string
		args []string
		code string
	}{
		{name: "selection", args: []string{"adopt", "-p", "-y", "--json"}, code: "missing-selection"},
		{name: "scope", args: []string{"adopt", "--all", "-y", "--json"}, code: "missing-scope"},
		{name: "confirmation", args: []string{"adopt", "--all", "-p", "--json"}, code: "missing-confirmation"},
		{name: "conflict", args: []string{"adopt", "--all", "pdf", "-p", "-y", "--json"}, code: "conflicting-selection"},
		{name: "flag", args: []string{"adopt", "pdf", "-p", "-y", "--json", "--bogus"}, code: "unknown-flag"},
		{name: "selector", args: []string{"adopt", "bad:selector", "-p", "-y", "--json"}, code: "invalid-selector"},
		{name: "unknown", args: []string{"adopt", "missing", "-p", "-y", "--json"}, code: "unknown-selector"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			isolateGlobal(t)
			chdir(t, t.TempDir())
			var out, errOut bytes.Buffer
			if code := Main(tt.args, &out, &errOut); code != ExitUsage {
				t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
			}
			var envelope struct {
				Plan    []json.RawMessage `json:"plan"`
				Results []json.RawMessage `json:"results"`
				Errors  []struct {
					Code    string         `json:"code"`
					Details map[string]any `json:"details"`
				} `json:"errors"`
				Summary map[string]int `json:"summary"`
			}
			if err := json.Unmarshal(out.Bytes(), &envelope); err != nil {
				t.Fatal(err)
			}
			if len(envelope.Plan) != 0 || len(envelope.Results) != 0 || len(envelope.Errors) != 1 || envelope.Errors[0].Code != tt.code {
				t.Errorf("envelope = %s", out.String())
			}
			if envelope.Errors[0].Details == nil || len(envelope.Summary) != 3 || errOut.Len() != 0 {
				t.Errorf("usage shape = %s, stderr = %q", out.String(), errOut.String())
			}
		})
	}
}

func TestAdoptNoCandidates(t *testing.T) {
	isolateGlobal(t)
	chdir(t, t.TempDir())
	var out, errOut bytes.Buffer
	if code := Main([]string{"adopt", "--all", "-p", "-y"}, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}
	if out.String() != "no adoption candidates found\n" || errOut.Len() != 0 {
		t.Errorf("stdout = %q, stderr = %q", out.String(), errOut.String())
	}
}

func writeAdoptLocalNpx(t *testing.T, project, name, skillMD string) {
	t.Helper()
	writeAdoptSkill(t, filepath.Join(project, ".agents", "skills"), name, skillMD)
	body := fmt.Sprintf(`{"version":2,"skills":{%q:{"source":"../original","sourceType":"local","computedHash":"legacy"}}}`, name)
	if err := os.WriteFile(filepath.Join(project, "skills-lock.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func decodeAdoptTestEnvelope(t *testing.T, data []byte) adoptEnvelope {
	t.Helper()
	var envelope adoptEnvelope
	if err := json.Unmarshal(data, &envelope); err != nil {
		t.Fatalf("invalid adoption envelope: %v\n%s", err, data)
	}
	return envelope
}

func TestAdoptNoCandidatesJSONEnvelope(t *testing.T) {
	isolateGlobal(t)
	chdir(t, t.TempDir())
	var out, errOut bytes.Buffer
	if code := Main([]string{"adopt", "--all", "-p", "-y", "--json"}, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
	}
	envelope := decodeAdoptTestEnvelope(t, out.Bytes())
	if envelope.Version != 1 || envelope.Command != "adopt" || envelope.Plan == nil || envelope.Results == nil || envelope.Errors == nil ||
		len(envelope.Plan) != 0 || len(envelope.Results) != 0 || len(envelope.Errors) != 0 ||
		envelope.Summary.Adopted != 0 || envelope.Summary.Skipped != 0 || envelope.Summary.Failed != 0 || errOut.Len() != 0 {
		t.Errorf("empty envelope = %+v, stderr = %q", envelope, errOut.String())
	}
}

func TestAdoptImportAliasAndRetry(t *testing.T) {
	isolateGlobal(t)
	project := t.TempDir()
	chdir(t, project)
	const skillMD = "---\nname: pdf\ndescription: PDF tools\n---\n"
	writeAdoptLocalNpx(t, project, "pdf", skillMD)

	var out, errOut bytes.Buffer
	if code := Main([]string{"import", "pdf", "-p", "-y", "--json"}, &out, &errOut); code != ExitOK {
		t.Fatalf("import exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	first := decodeAdoptTestEnvelope(t, out.Bytes())
	if first.Command != "adopt" || len(first.Results) != 1 || first.Results[0].Status != "adopted" {
		t.Fatalf("import result = %+v", first)
	}
	lockPath := filepath.Join(project, "unpx-lock.json")
	before, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatal(err)
	}

	out.Reset()
	errOut.Reset()
	if code := Main([]string{"adopt", "pdf", "-p", "-y", "--json"}, &out, &errOut); code != ExitOK {
		t.Fatalf("retry exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	retry := decodeAdoptTestEnvelope(t, out.Bytes())
	if len(retry.Plan) != 0 || len(retry.Results) != 1 || retry.Results[0].Status != "skipped" ||
		retry.Results[0].SkipReason == nil || *retry.Results[0].SkipReason != "already-adopted" ||
		retry.Results[0].OwnershipResult == nil || *retry.Results[0].OwnershipResult != "already-unpx" {
		t.Errorf("retry result = %+v", retry)
	}
	after, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Error("idempotent retry rewrote the unpx lock")
	}

	out.Reset()
	errOut.Reset()
	if code := Main([]string{"adopt", "pdf", "-p", "-y"}, &out, &errOut); code != ExitOK {
		t.Fatalf("text retry exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
	}
	want := "[i] skipped project:unpx:pdf: already adopted\nadoption summary: 0 adopted, 1 skipped, 0 failed\n"
	if out.String() != want || errOut.Len() != 0 {
		t.Errorf("all-skipped output = %q, want %q, stderr = %q", out.String(), want, errOut.String())
	}
}

func TestAdoptDualTrackedRemovesOnlyNpx(t *testing.T) {
	isolateGlobal(t)
	project := t.TempDir()
	chdir(t, project)
	const skillMD = "---\nname: pdf\ndescription: PDF tools\n---\n"
	writeAdoptLocalNpx(t, project, "pdf", skillMD)
	unpxPath := filepath.Join(project, "unpx-lock.json")
	unpxBefore := []byte(`{"version":2,"skills":{"pdf":{"source":"../original","sourceType":"local","computedHash":"keep","unknownField":true}},"unknownTopLevel":true}`)
	if err := os.WriteFile(unpxPath, unpxBefore, 0o644); err != nil {
		t.Fatal(err)
	}

	var out, errOut bytes.Buffer
	if code := Main([]string{"adopt", "pdf", "-p", "-y", "--json"}, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	envelope := decodeAdoptTestEnvelope(t, out.Bytes())
	if len(envelope.Results) != 1 || envelope.Results[0].Status != "adopted" ||
		envelope.Results[0].OwnershipResult == nil || *envelope.Results[0].OwnershipResult != "npx-removed" {
		t.Errorf("dual result = %+v", envelope)
	}
	unpxAfter, err := os.ReadFile(unpxPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(unpxBefore, unpxAfter) {
		t.Errorf("dual reconciliation rewrote unpx:\nbefore %s\nafter %s", unpxBefore, unpxAfter)
	}
	npx, err := uplock.ReadProject(filepath.Join(project, "skills-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := npx.Skills["pdf"]; ok {
		t.Error("dual npx record remains")
	}
}

func TestAdoptInvalidCanonicalContinues(t *testing.T) {
	isolateGlobal(t)
	project := t.TempDir()
	chdir(t, project)
	const skillMD = "---\nname: good\ndescription: Good tools\n---\n"
	writeAdoptLocalNpx(t, project, "good", skillMD)
	npxBody := `{"version":2,"skills":{
		"good":{"source":"../original","sourceType":"local","computedHash":"legacy"},
		"missing":{"source":"../missing","sourceType":"local","computedHash":"legacy"}
	}}`
	if err := os.WriteFile(filepath.Join(project, "skills-lock.json"), []byte(npxBody), 0o644); err != nil {
		t.Fatal(err)
	}

	var out, errOut bytes.Buffer
	code := Main([]string{"adopt", "missing", "good", "-p", "-y", "--json"}, &out, &errOut)
	if code != ExitError {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	envelope := decodeAdoptTestEnvelope(t, out.Bytes())
	if len(envelope.Results) != 2 || envelope.Results[0].Name != "missing" || envelope.Results[0].Status != "failed" ||
		envelope.Results[0].Error == nil || envelope.Results[0].Error.Code != "invalid-canonical-skill" ||
		envelope.Results[1].Name != "good" || envelope.Results[1].Status != "adopted" ||
		envelope.Summary.Adopted != 1 || envelope.Summary.Failed != 1 {
		t.Errorf("partial result = %+v", envelope)
	}
	npx, err := uplock.ReadProject(filepath.Join(project, "skills-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := npx.Skills["missing"]; !ok {
		t.Error("invalid skill lost npx ownership")
	}
	if _, ok := npx.Skills["good"]; ok {
		t.Error("valid skill was not adopted")
	}
}

type fakeAdoptPicker struct {
	scope         string
	selections    []string
	selectErr     error
	selectAnswers []string
	selectCalls   []string
	inputAnswers  []string
	inputCalls    []string
	confirmed     bool
	confirmErr    error
	options       []prompt.Option
	confirmText   string
	onSelect      func()
}

func (f *fakeAdoptPicker) Select(message string, _ []prompt.Option) (string, error) {
	f.selectCalls = append(f.selectCalls, message)
	if len(f.selectCalls) == 1 && f.onSelect != nil {
		f.onSelect()
	}
	if message == "adoption scope" {
		return f.scope, nil
	}
	if len(f.selectAnswers) == 0 {
		if strings.HasPrefix(message, "content resolution for ") {
			return f.scope, nil
		}
		return "", errors.New("unexpected select: " + message)
	}
	answer := f.selectAnswers[0]
	f.selectAnswers = f.selectAnswers[1:]
	return answer, nil
}

func (f *fakeAdoptPicker) Input(message string) (string, error) {
	f.inputCalls = append(f.inputCalls, message)
	if len(f.inputAnswers) == 0 {
		return "", errors.New("unexpected input: " + message)
	}
	answer := f.inputAnswers[0]
	f.inputAnswers = f.inputAnswers[1:]
	return answer, nil
}

func (f *fakeAdoptPicker) MultiSelect(_ string, options []prompt.Option) ([]string, error) {
	f.options = append([]prompt.Option(nil), options...)
	return f.selections, f.selectErr
}

func (f *fakeAdoptPicker) Confirm(message string, _ bool) (bool, error) {
	f.confirmText = message
	return f.confirmed, f.confirmErr
}

func useFakeAdoptInteraction(t *testing.T, picker *fakeAdoptPicker) {
	t.Helper()
	original := adoptInteraction
	adoptInteraction = func() (bool, adoptPicker) { return true, picker }
	t.Cleanup(func() { adoptInteraction = original })
}

func TestFakeAdoptPickerLifecycleFallbackIsContentOnly(t *testing.T) {
	picker := &fakeAdoptPicker{scope: "preserve"}
	for _, message := range []string{
		"select source for project:untracked:pdf",
		"select repository path for project:untracked:pdf",
	} {
		if _, err := picker.Select(message, nil); err == nil || !strings.Contains(err.Error(), "unexpected select: "+message) {
			t.Errorf("Select(%q) error = %v, want unexpected-select", message, err)
		}
	}
	if got, err := picker.Select("content resolution for pdf", nil); err != nil || got != "preserve" {
		t.Errorf("lifecycle content resolution = %q, %v; want preserve", got, err)
	}
}

func TestAdoptInteractiveCombinedDiscovery(t *testing.T) {
	isolateGlobal(t)
	project := t.TempDir()
	chdir(t, project)
	writeAdoptLocalNpx(t, project, "tracked", "---\nname: tracked\ndescription: Tracked\n---\n")
	writeAdoptSkill(t, filepath.Join(project, ".agents", "skills"), "manual", "---\nname: manual\ndescription: Manual\n---\n")
	writeAdoptSkill(t, filepath.Join(project, ".agents", "skills"), "broken", "not frontmatter")
	unpxBody := `{"version":2,"skills":{"owned":{"source":"../owned","sourceType":"local","computedHash":"abc"}}}`
	if err := os.WriteFile(filepath.Join(project, "unpx-lock.json"), []byte(unpxBody), 0o644); err != nil {
		t.Fatal(err)
	}
	picker := &fakeAdoptPicker{scope: "project"}
	useFakeAdoptInteraction(t, picker)

	var out, errOut bytes.Buffer
	if code := Main([]string{"adopt"}, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	if out.String() != "no adoption candidates found\n" {
		t.Errorf("stdout = %q", out.String())
	}
	if len(picker.options) != 2 || picker.options[0].Value != "project:npx:tracked" || picker.options[1].Value != "project:untracked:manual" {
		t.Errorf("discovery options = %+v", picker.options)
	}
}

func TestAdoptInteractiveSelectionCancellation(t *testing.T) {
	isolateGlobal(t)
	project := t.TempDir()
	chdir(t, project)
	writeAdoptLocalNpx(t, project, "pdf", "---\nname: pdf\ndescription: PDF\n---\n")
	picker := &fakeAdoptPicker{scope: "project", selectErr: prompt.ErrCancelled}
	useFakeAdoptInteraction(t, picker)

	var out, errOut bytes.Buffer
	if code := Main([]string{"adopt"}, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stderr = %q", code, errOut.String())
	}
	if out.String() != "no adoption candidates found\n" {
		t.Errorf("stdout = %q", out.String())
	}
	if _, err := os.Stat(filepath.Join(project, "unpx-lock.json")); !os.IsNotExist(err) {
		t.Errorf("cancellation wrote a lock: %v", err)
	}
}

func TestAdoptInteractiveSelectionFailure(t *testing.T) {
	isolateGlobal(t)
	project := t.TempDir()
	chdir(t, project)
	writeAdoptLocalNpx(t, project, "pdf", "---\nname: pdf\ndescription: PDF\n---\n")
	picker := &fakeAdoptPicker{scope: "project", selectErr: errors.New("injected selection I/O failure")}
	useFakeAdoptInteraction(t, picker)

	var out, errOut bytes.Buffer
	if code := Main([]string{"adopt"}, &out, &errOut); code != ExitError {
		t.Fatalf("exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
	}
	if out.Len() != 0 || errOut.String() != "injected selection I/O failure\n" {
		t.Errorf("selection failure channels: stdout = %q, stderr = %q", out.String(), errOut.String())
	}

	candidate := &adoptCandidate{Name: "pdf", Scope: "project", Origin: "npx", Valid: true}
	_, _, selectErr := selectAdoptCandidates(&adoptOptions{}, []*adoptCandidate{candidate}, picker)
	if selectErr == nil {
		t.Fatal("expected selection error")
	}
	out.Reset()
	errOut.Reset()
	if code := finishAdoptSelectionError(true, selectErr, &out, &errOut); code != ExitError {
		t.Fatalf("JSON exit = %d", code)
	}
	envelope := decodeAdoptTestEnvelope(t, out.Bytes())
	if len(envelope.Errors) != 1 || envelope.Errors[0].Code != "interaction-failed" ||
		envelope.Errors[0].Message != "injected selection I/O failure" || errOut.Len() != 0 {
		t.Errorf("JSON selection failure = %+v, stderr = %q", envelope, errOut.String())
	}
}

func TestAdoptInteractiveDecline(t *testing.T) {
	isolateGlobal(t)
	project := t.TempDir()
	chdir(t, project)
	writeAdoptLocalNpx(t, project, "pdf", "---\nname: pdf\ndescription: PDF\n---\n")
	npxBefore, err := os.ReadFile(filepath.Join(project, "skills-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	picker := &fakeAdoptPicker{scope: "project", selections: []string{"project:npx:pdf"}, confirmed: false}
	useFakeAdoptInteraction(t, picker)

	var out, errOut bytes.Buffer
	if code := Main([]string{"adopt"}, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	want := "adoption plan\n\n" +
		"[>] project:npx:pdf\n" +
		"    source: ../original\n" +
		"    content: unchanged\n" +
		"    ownership: npx -> unpx\n" +
		"[i] skipped project:npx:pdf: skipped by user\n" +
		"adoption summary: 0 adopted, 1 skipped, 0 failed\n"
	if out.String() != want {
		t.Errorf("stdout:\n%s\nwant:\n%s", out.String(), want)
	}
	if picker.confirmText != "apply this adoption plan? [y/N]" {
		t.Errorf("confirmation = %q", picker.confirmText)
	}
	npxAfter, err := os.ReadFile(filepath.Join(project, "skills-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(npxBefore, npxAfter) {
		t.Error("declining changed npx ownership")
	}
	if _, err := os.Stat(filepath.Join(project, "unpx-lock.json")); !os.IsNotExist(err) {
		t.Errorf("declining wrote a lock: %v", err)
	}
}

func TestAdoptDuplicateSelectorsAcrossScopes(t *testing.T) {
	isolateGlobal(t)
	home := os.Getenv("HOME")
	project := t.TempDir()
	chdir(t, project)
	const skillMD = "---\nname: pdf\ndescription: PDF\n---\n"
	writeAdoptLocalNpx(t, project, "pdf", skillMD)
	writeAdoptSkill(t, filepath.Join(home, ".agents", "skills"), "pdf", skillMD)
	globalNpxDir := filepath.Join(home, "xdg", "skills")
	if err := os.MkdirAll(globalNpxDir, 0o755); err != nil {
		t.Fatal(err)
	}
	globalNpx := `{"version":3,"skills":{"pdf":{"source":"../original","sourceType":"local","sourceUrl":"","skillFolderHash":"legacy"}}}`
	if err := os.WriteFile(filepath.Join(globalNpxDir, ".skill-lock.json"), []byte(globalNpx), 0o644); err != nil {
		t.Fatal(err)
	}

	var out, errOut bytes.Buffer
	if code := Main([]string{"adopt", "pdf", "-g", "-p", "-y", "--json"}, &out, &errOut); code != ExitUsage {
		t.Fatalf("ambiguous exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	ambiguous := decodeAdoptTestEnvelope(t, out.Bytes())
	if len(ambiguous.Errors) != 1 || ambiguous.Errors[0].Code != "ambiguous-selector" {
		t.Fatalf("ambiguous result = %+v", ambiguous)
	}
	candidates, ok := ambiguous.Errors[0].Details["candidates"].([]any)
	if !ok || len(candidates) != 2 || candidates[0] != "global:npx:pdf" || candidates[1] != "project:npx:pdf" {
		t.Errorf("ambiguity details = %#v", ambiguous.Errors[0].Details)
	}

	out.Reset()
	errOut.Reset()
	args := []string{"adopt", "global:npx:pdf", "project:npx:pdf", "-g", "-p", "-y", "--json"}
	if code := Main(args, &out, &errOut); code != ExitOK {
		t.Fatalf("qualified exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	envelope := decodeAdoptTestEnvelope(t, out.Bytes())
	if envelope.Summary.Adopted != 2 || len(envelope.Results) != 2 ||
		envelope.Results[0].Selector != "global:npx:pdf" || envelope.Results[1].Selector != "project:npx:pdf" {
		t.Errorf("qualified results = %+v", envelope)
	}
	for _, path := range []string{filepath.Join(project, "unpx-lock.json"), filepath.Join(home, "xdg", "unpx", ".unpx-lock.json")} {
		adopted, err := lockReadForTest(path)
		if err != nil {
			t.Fatal(err)
		}
		if adopted.Version != 2 || adopted.Skills["pdf"].ComputedHash == "" || adopted.Skills["pdf"].RemoteHash != "" {
			t.Errorf("local adoption at %s = %+v", path, adopted)
		}
	}
}

func TestAdoptInteractiveUntrackedSourceSelection(t *testing.T) {
	isolateGlobal(t)
	project := t.TempDir()
	chdir(t, project)
	const skillMD = "---\nname: pdf\ndescription: PDF tools\n---\n"
	writeAdoptSkill(t, filepath.Join(project, ".agents", "skills"), "pdf", skillMD)
	payload := tarGzForAdd(t, "repo-main", map[string]string{"skills/pdf/SKILL.md": skillMD})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/search":
			_, _ = w.Write([]byte(`{"skills":[{"id":"one","name":"pdf","source":"owner/repo"},{"id":"two","name":"pdf","source":"other/repo"}]}`))
		case "/owner/repo/tar.gz/HEAD", "/other/repo/tar.gz/HEAD":
			_, _ = w.Write(payload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	defer stubFindAPI(t, server.URL)()
	defer stubFetchClient(server)()
	picker := &fakeAdoptPicker{
		scope: "project", selections: []string{"project:untracked:pdf"},
		selectAnswers: []string{"owner/repo"}, confirmed: true,
	}
	useFakeAdoptInteraction(t, picker)

	var out, errOut bytes.Buffer
	if code := Main([]string{"adopt"}, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	if len(picker.selectCalls) != 2 || picker.selectCalls[1] != "select source for project:untracked:pdf" {
		t.Errorf("source select calls = %v", picker.selectCalls)
	}
	if !strings.Contains(out.String(), "[+] adopted project:untracked:pdf (content exact content match; ownership untracked -> unpx)") {
		t.Errorf("interactive source output = %q", out.String())
	}
}

func TestAdoptInteractiveUntrackedPathSelection(t *testing.T) {
	_, _ = setupAdoptDuplicatePathProject(t)
	picker := &fakeAdoptPicker{
		scope: "project", selections: []string{"project:untracked:pdf"},
		selectAnswers: []string{"other/pdf"}, confirmed: true,
	}
	useFakeAdoptInteraction(t, picker)

	var out, errOut bytes.Buffer
	if code := Main([]string{"adopt"}, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	if len(picker.selectCalls) != 2 || picker.selectCalls[1] != "select repository path for project:untracked:pdf" {
		t.Errorf("path select calls = %v", picker.selectCalls)
	}
	if !strings.Contains(out.String(), "    path: other/pdf\n") {
		t.Errorf("interactive path output = %q", out.String())
	}
}

func TestAdoptInteractiveUntrackedManualSource(t *testing.T) {
	isolateGlobal(t)
	project := t.TempDir()
	chdir(t, project)
	const skillMD = "---\nname: pdf\ndescription: PDF tools\n---\n"
	writeAdoptSkill(t, filepath.Join(project, ".agents", "skills"), "pdf", skillMD)
	payload := tarGzForAdd(t, "repo-main", map[string]string{"skills/pdf/SKILL.md": skillMD})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/search":
			_, _ = w.Write([]byte(`{"skills":[]}`))
		case "/owner/repo/tar.gz/HEAD":
			_, _ = w.Write(payload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	defer stubFindAPI(t, server.URL)()
	defer stubFetchClient(server)()
	picker := &fakeAdoptPicker{
		scope: "project", selections: []string{"project:untracked:pdf"},
		selectAnswers: []string{"manual"}, inputAnswers: []string{"owner/repo", "skills/pdf"}, confirmed: true,
	}
	useFakeAdoptInteraction(t, picker)

	var out, errOut bytes.Buffer
	if code := Main([]string{"adopt"}, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	if len(picker.inputCalls) != 2 || picker.inputCalls[0] != "GitHub source for project:untracked:pdf" ||
		picker.inputCalls[1] != "repository path for project:untracked:pdf (optional)" {
		t.Errorf("manual input calls = %v", picker.inputCalls)
	}
	adopted, err := lockReadForTest(filepath.Join(project, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	if adopted.Skills["pdf"].Source != "owner/repo" || adopted.Skills["pdf"].SkillPath != "skills/pdf" {
		t.Errorf("manual interactive entry = %+v", adopted.Skills["pdf"])
	}
}

func TestAdoptInteractiveUntrackedSkip(t *testing.T) {
	isolateGlobal(t)
	project := t.TempDir()
	chdir(t, project)
	writeAdoptSkill(t, filepath.Join(project, ".agents", "skills"), "pdf", "---\nname: pdf\ndescription: PDF\n---\n")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"skills":[]}`))
	}))
	defer server.Close()
	defer stubFindAPI(t, server.URL)()
	picker := &fakeAdoptPicker{
		scope: "project", selections: []string{"project:untracked:pdf"}, selectAnswers: []string{"skip"},
	}
	useFakeAdoptInteraction(t, picker)

	var out, errOut bytes.Buffer
	if code := Main([]string{"adopt"}, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	if !strings.Contains(out.String(), "[i] skipped project:untracked:pdf: skipped by user") ||
		!strings.Contains(out.String(), "adoption summary: 0 adopted, 1 skipped, 0 failed") {
		t.Errorf("interactive skip output = %q", out.String())
	}
	if _, err := os.Stat(filepath.Join(project, "unpx-lock.json")); !os.IsNotExist(err) {
		t.Errorf("interactive skip wrote a lock: %v", err)
	}
}

func TestAdoptRenamedSkillPreservesInstalledIdentityAndAgentCopy(t *testing.T) {
	isolateGlobal(t)
	project := t.TempDir()
	chdir(t, project)
	const originalMD = "---\nname: original\ndescription: Original\n---\n"
	writeAdoptSkill(t, filepath.Join(project, ".agents", "skills"), "installed", originalMD)
	npxBody := `{"version":2,"skills":{"installed":{
		"source":"../original","sourceType":"local","skillName":"original","computedHash":"legacy","installMode":"copy"
	}}}`
	if err := os.WriteFile(filepath.Join(project, "skills-lock.json"), []byte(npxBody), 0o644); err != nil {
		t.Fatal(err)
	}
	agentDir, err := agentSkillsDir("claude-code", false)
	if err != nil {
		t.Fatal(err)
	}
	agentCopy := writeAdoptSkill(t, agentDir, "installed", "---\nname: original\ndescription: Divergent copy\n---\n")
	agentBefore, err := os.ReadFile(filepath.Join(agentCopy, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}

	var out, errOut bytes.Buffer
	if code := Main([]string{"adopt", "original", "-p", "-y", "--json"}, &out, &errOut); code != ExitUsage {
		t.Fatalf("original-name selector exit = %d", code)
	}
	out.Reset()
	errOut.Reset()
	if code := Main([]string{"adopt", "installed", "-p", "-y", "--json"}, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	adopted, err := lockReadForTest(filepath.Join(project, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	entry, ok := adopted.Skills["installed"]
	if !ok || entry.SkillName != "original" || entry.RemoteHash != "" {
		t.Fatalf("renamed entry = %+v", entry)
	}
	agentHash, err := computeHash(agentCopy)
	if err != nil {
		t.Fatal(err)
	}
	if entry.AgentHashes["claude-code"] != agentHash || len(entry.Agents) != 1 || entry.Agents[0] != "claude-code" {
		t.Errorf("agent baselines = %+v, agents = %v", entry.AgentHashes, entry.Agents)
	}
	agentAfter, err := os.ReadFile(filepath.Join(agentCopy, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(agentBefore, agentAfter) {
		t.Error("adoption rewrote the independent agent copy")
	}
}

func TestAdoptUnpxWriteFailurePreservesSoleOwnerWhenNpxAbsent(t *testing.T) {
	isolateGlobal(t)
	project := t.TempDir()
	chdir(t, project)
	writeAdoptLocalNpx(t, project, "pdf", "---\nname: pdf\ndescription: PDF\n---\n")
	originalWrites := adoptLockWrites
	t.Cleanup(func() { adoptLockWrites = originalWrites })
	unpxCalls := 0
	adoptLockWrites.unpx = func(path string, file *lock.File) error {
		unpxCalls++
		if err := originalWrites.unpx(path, file); err != nil {
			return err
		}
		npxPath := filepath.Join(project, "skills-lock.json")
		npx, err := uplock.ReadRaw(npxPath, false)
		if err != nil {
			return err
		}
		delete(npx.Skills, "pdf")
		if err := originalWrites.npx(npxPath, npx); err != nil {
			return err
		}
		return errors.New("injected unpx post-apply failure with npx absent")
	}

	var out, errOut bytes.Buffer
	if code := Main([]string{"adopt", "pdf", "-p", "-y", "--json"}, &out, &errOut); code != ExitError {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	envelope := decodeAdoptTestEnvelope(t, out.Bytes())
	if len(envelope.Results) != 1 || envelope.Results[0].Error == nil {
		t.Fatalf("sole-owner result = %+v", envelope)
	}
	result := envelope.Results[0]
	wantMessage := `failed to verify ownership for "project:npx:pdf": unpx write returned an error after npx ownership was removed`
	if result.Error.Code != "ownership-verification-failed" || result.Error.Message != wantMessage ||
		result.OwnershipResult == nil || *result.OwnershipResult != "transferred" {
		t.Errorf("sole-owner error = %+v", result)
	}
	adopted, err := lockReadForTest(filepath.Join(project, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := adopted.Skills["pdf"]; !ok {
		t.Error("recovery removed sole unpx ownership")
	}
	npx, err := uplock.ReadProject(filepath.Join(project, "skills-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := npx.Skills["pdf"]; ok {
		t.Error("npx record unexpectedly remains")
	}
	if unpxCalls != 1 {
		t.Errorf("unpx write calls = %d, want no rollback without confirmed npx ownership", unpxCalls)
	}
}

func TestAdoptUnpxWriteAfterApplyRecovery(t *testing.T) {
	for _, rollbackFails := range []bool{false, true} {
		t.Run(fmt.Sprintf("rollbackFails=%t", rollbackFails), func(t *testing.T) {
			isolateGlobal(t)
			project := t.TempDir()
			chdir(t, project)
			writeAdoptLocalNpx(t, project, "pdf", "---\nname: pdf\ndescription: PDF\n---\n")
			originalWrites := adoptLockWrites
			t.Cleanup(func() { adoptLockWrites = originalWrites })
			unpxCalls := 0
			adoptLockWrites.unpx = func(path string, file *lock.File) error {
				unpxCalls++
				if unpxCalls == 1 {
					if err := originalWrites.unpx(path, file); err != nil {
						return err
					}
					return errors.New("injected unpx post-apply failure")
				}
				if rollbackFails {
					return errors.New("injected unpx rollback failure")
				}
				return originalWrites.unpx(path, file)
			}

			var out, errOut bytes.Buffer
			if code := Main([]string{"adopt", "pdf", "-p", "-y", "--json"}, &out, &errOut); code != ExitError {
				t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
			}
			envelope := decodeAdoptTestEnvelope(t, out.Bytes())
			if len(envelope.Results) != 1 || envelope.Results[0].Error == nil {
				t.Fatalf("write-after-apply result = %+v", envelope)
			}
			result := envelope.Results[0]
			adopted, err := lockReadForTest(filepath.Join(project, "unpx-lock.json"))
			if err != nil {
				t.Fatal(err)
			}
			_, unpxOwned := adopted.Skills["pdf"]
			npx, err := uplock.ReadProject(filepath.Join(project, "skills-lock.json"))
			if err != nil {
				t.Fatal(err)
			}
			_, npxOwned := npx.Skills["pdf"]
			if rollbackFails {
				if result.Error.Code != "ownership-rollback-failed" || result.OwnershipResult == nil ||
					*result.OwnershipResult != "dual-tracked" || !unpxOwned || !npxOwned {
					t.Errorf("rollback failure = %+v, unpx %t, npx %t", result, unpxOwned, npxOwned)
				}
				inconsistencies, ok := result.Error.Details["inconsistencies"].([]any)
				if !ok || len(inconsistencies) != 1 {
					t.Errorf("rollback inconsistencies = %#v", result.Error.Details["inconsistencies"])
				}
			} else {
				if result.Error.Code != "lock-write-failed" || result.OwnershipResult == nil ||
					*result.OwnershipResult != "rolled-back" || unpxOwned || !npxOwned {
					t.Errorf("successful rollback = %+v, unpx %t, npx %t", result, unpxOwned, npxOwned)
				}
				inconsistencies, ok := result.Error.Details["inconsistencies"].([]any)
				if !ok || len(inconsistencies) != 0 {
					t.Errorf("successful rollback inconsistencies = %#v", result.Error.Details["inconsistencies"])
				}
			}
			if unpxCalls != 2 {
				t.Errorf("unpx write calls = %d, want write plus rollback", unpxCalls)
			}
		})
	}
}

func TestAdoptNpxWriteFailureRollsBackUnpx(t *testing.T) {
	isolateGlobal(t)
	project := t.TempDir()
	chdir(t, project)
	writeAdoptLocalNpx(t, project, "pdf", "---\nname: pdf\ndescription: PDF\n---\n")
	originalWrites := adoptLockWrites
	adoptLockWrites.npx = func(string, *uplock.RawFile) error {
		return errors.New("injected npx write failure")
	}
	t.Cleanup(func() { adoptLockWrites = originalWrites })

	var out, errOut bytes.Buffer
	if code := Main([]string{"adopt", "pdf", "-p", "-y", "--json"}, &out, &errOut); code != ExitError {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	envelope := decodeAdoptTestEnvelope(t, out.Bytes())
	if len(envelope.Results) != 1 || envelope.Results[0].Error == nil ||
		envelope.Results[0].Error.Code != "lock-write-failed" ||
		envelope.Results[0].OwnershipResult == nil || *envelope.Results[0].OwnershipResult != "rolled-back" {
		t.Errorf("rollback result = %+v", envelope)
	}
	inconsistencies, ok := envelope.Results[0].Error.Details["inconsistencies"].([]any)
	if !ok || len(inconsistencies) != 0 {
		t.Errorf("rollback inconsistencies = %#v, want []", envelope.Results[0].Error.Details["inconsistencies"])
	}
	adopted, err := lockReadForTest(filepath.Join(project, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := adopted.Skills["pdf"]; ok {
		t.Error("failed transfer left an unpx record")
	}
	npx, err := uplock.ReadProject(filepath.Join(project, "skills-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := npx.Skills["pdf"]; !ok {
		t.Error("failed transfer lost npx ownership")
	}
}

func TestAdoptUnchangedFailureUsesEmptyInconsistenciesArray(t *testing.T) {
	isolateGlobal(t)
	project := t.TempDir()
	chdir(t, project)
	writeAdoptLocalNpx(t, project, "pdf", "---\nname: pdf\ndescription: PDF\n---\n")
	unpxBody := `{"version":2,"skills":{"pdf":{"source":"../original","sourceType":"local","computedHash":"keep"}}}`
	if err := os.WriteFile(filepath.Join(project, "unpx-lock.json"), []byte(unpxBody), 0o644); err != nil {
		t.Fatal(err)
	}
	originalWrites := adoptLockWrites
	t.Cleanup(func() { adoptLockWrites = originalWrites })
	adoptLockWrites.npx = func(string, *uplock.RawFile) error {
		return errors.New("injected npx write failure")
	}

	var out, errOut bytes.Buffer
	if code := Main([]string{"adopt", "pdf", "-p", "-y", "--json"}, &out, &errOut); code != ExitError {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	envelope := decodeAdoptTestEnvelope(t, out.Bytes())
	if len(envelope.Results) != 1 || envelope.Results[0].Error == nil ||
		envelope.Results[0].Error.Code != "lock-write-failed" ||
		envelope.Results[0].OwnershipResult == nil || *envelope.Results[0].OwnershipResult != "unchanged" {
		t.Errorf("unchanged failure = %+v", envelope)
	}
	inconsistencies, ok := envelope.Results[0].Error.Details["inconsistencies"].([]any)
	if !ok || len(inconsistencies) != 0 {
		t.Errorf("unchanged inconsistencies = %#v, want []", envelope.Results[0].Error.Details["inconsistencies"])
	}
}

func TestAdoptRollbackFailurePreservesDualTrackingAndRetries(t *testing.T) {
	isolateGlobal(t)
	project := t.TempDir()
	chdir(t, project)
	writeAdoptLocalNpx(t, project, "pdf", "---\nname: pdf\ndescription: PDF\n---\n")
	originalWrites := adoptLockWrites
	t.Cleanup(func() { adoptLockWrites = originalWrites })
	unpxCalls := 0
	adoptLockWrites.unpx = func(path string, file *lock.File) error {
		unpxCalls++
		if unpxCalls > 1 {
			return errors.New("injected rollback failure")
		}
		return originalWrites.unpx(path, file)
	}
	adoptLockWrites.npx = func(string, *uplock.RawFile) error {
		return errors.New("injected npx write failure")
	}

	var out, errOut bytes.Buffer
	if code := Main([]string{"adopt", "pdf", "-p", "-y", "--json"}, &out, &errOut); code != ExitError {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	envelope := decodeAdoptTestEnvelope(t, out.Bytes())
	if len(envelope.Results) != 1 || envelope.Results[0].Error == nil ||
		envelope.Results[0].Error.Code != "ownership-rollback-failed" ||
		envelope.Results[0].OwnershipResult == nil || *envelope.Results[0].OwnershipResult != "dual-tracked" {
		t.Errorf("dual-tracked result = %+v", envelope)
	}
	inconsistencies, ok := envelope.Results[0].Error.Details["inconsistencies"].([]any)
	if !ok || len(inconsistencies) != 1 {
		t.Errorf("rollback details = %#v", envelope.Results[0].Error.Details)
	}
	adopted, err := lockReadForTest(filepath.Join(project, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := adopted.Skills["pdf"]; !ok {
		t.Error("rollback failure did not preserve the unpx owner")
	}
	npx, err := uplock.ReadProject(filepath.Join(project, "skills-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := npx.Skills["pdf"]; !ok {
		t.Error("rollback failure lost the npx owner")
	}

	adoptLockWrites = originalWrites
	out.Reset()
	errOut.Reset()
	if code := Main([]string{"adopt", "pdf", "-p", "-y", "--json"}, &out, &errOut); code != ExitOK {
		t.Fatalf("retry exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	retry := decodeAdoptTestEnvelope(t, out.Bytes())
	if len(retry.Results) != 1 || retry.Results[0].Status != "adopted" ||
		retry.Results[0].OwnershipResult == nil || *retry.Results[0].OwnershipResult != "npx-removed" {
		t.Errorf("retry result = %+v", retry)
	}
}

func TestAdoptUnknownNpxVersion(t *testing.T) {
	isolateGlobal(t)
	project := t.TempDir()
	chdir(t, project)
	if err := os.WriteFile(filepath.Join(project, "skills-lock.json"), []byte(`{"version":99,"skills":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := Main([]string{"adopt", "--all", "-p", "-y", "--json"}, &out, &errOut); code != ExitError {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	envelope := decodeAdoptTestEnvelope(t, out.Bytes())
	if len(envelope.Errors) != 1 || envelope.Errors[0].Code != "lock-read-failed" ||
		!strings.Contains(envelope.Errors[0].Message, "99") {
		t.Errorf("unknown version result = %+v", envelope)
	}
}

func TestAdoptTextPlanAndPartialResults(t *testing.T) {
	isolateGlobal(t)
	project := t.TempDir()
	chdir(t, project)
	writeAdoptLocalNpx(t, project, "good", "---\nname: good\ndescription: Good\n---\n")
	npxBody := `{"version":2,"skills":{
		"good":{"source":"../original","sourceType":"local","computedHash":"legacy"},
		"missing":{"source":"../missing","sourceType":"local","computedHash":"legacy"}
	}}`
	if err := os.WriteFile(filepath.Join(project, "skills-lock.json"), []byte(npxBody), 0o644); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := Main([]string{"adopt", "missing", "good", "-p", "-y"}, &out, &errOut); code != ExitError {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	want := "adoption plan\n\n" +
		"[>] project:npx:good\n" +
		"    source: ../original\n" +
		"    content: unchanged\n" +
		"    ownership: npx -> unpx\n" +
		"[x] failed project:npx:missing [invalid-canonical-skill]: canonical skill for \"project:npx:missing\" is missing or invalid: skill directory does not exist\n" +
		"    ownership: unchanged\n" +
		"[+] adopted project:npx:good (content unchanged; ownership npx -> unpx)\n" +
		"adoption summary: 1 adopted, 0 skipped, 1 failed\n"
	if out.String() != want || errOut.Len() != 0 {
		t.Errorf("stdout:\n%s\nwant:\n%s\nstderr: %q", out.String(), want, errOut.String())
	}
}

func TestAdoptNpxDirectorySkillPath(t *testing.T) {
	isolateGlobal(t)
	project := t.TempDir()
	chdir(t, project)
	const localMD = "---\nname: pdf\ndescription: PDF\n---\n"
	canonical := writeAdoptSkill(t, filepath.Join(project, ".agents", "skills"), "pdf", localMD)
	remoteMD := localMD + "\nremote content\n"
	payload := tarGzForAdd(t, "repo-main", map[string]string{"skills/pdf/SKILL.md": remoteMD})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(payload)
	}))
	defer server.Close()
	defer stubFetchClient(server)()
	npxBody := `{"version":2,"skills":{"pdf":{
		"source":"owner/repo","sourceUrl":"https://github.com/owner/repo","sourceType":"github",
		"ref":"main","skillPath":"skills/pdf","computedHash":"legacy"
	}}}`
	if err := os.WriteFile(filepath.Join(project, "skills-lock.json"), []byte(npxBody), 0o644); err != nil {
		t.Fatal(err)
	}

	var out, errOut bytes.Buffer
	if code := Main([]string{"adopt", "pdf", "-p", "-y", "--json"}, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	adopted, err := lockReadForTest(filepath.Join(project, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	entry := adopted.Skills["pdf"]
	localHash, err := computeHash(canonical)
	if err != nil {
		t.Fatal(err)
	}
	if entry.ComputedHash != localHash || entry.RemoteHash == "" || entry.RemoteHash == localHash || entry.SkillPath != "skills/pdf" {
		t.Errorf("directory path baselines = %+v", entry)
	}
}

func TestAdoptLocalSymlinkCanonical(t *testing.T) {
	isolateGlobal(t)
	project := t.TempDir()
	chdir(t, project)
	sourceDir := writeAdoptSkill(t, filepath.Join(project, "original"), "pdf", "---\nname: pdf\ndescription: PDF\n---\n")
	canonical := filepath.Join(project, ".agents", "skills", "pdf")
	if err := os.MkdirAll(filepath.Dir(canonical), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(sourceDir, canonical); err != nil {
		t.Skipf("directory symlinks unavailable: %v", err)
	}
	npxBody := `{"version":2,"skills":{"pdf":{"source":"../original","sourceType":"local","computedHash":"legacy"}}}`
	if err := os.WriteFile(filepath.Join(project, "skills-lock.json"), []byte(npxBody), 0o644); err != nil {
		t.Fatal(err)
	}

	var out, errOut bytes.Buffer
	if code := Main([]string{"adopt", "pdf", "-p", "-y", "--json"}, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	adopted, err := lockReadForTest(filepath.Join(project, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	wantHash, err := computeHash(sourceDir)
	if err != nil {
		t.Fatal(err)
	}
	if adopted.Skills["pdf"].ComputedHash != wantHash || adopted.Skills["pdf"].RemoteHash != "" {
		t.Errorf("local symlink baselines = %+v, want hash %q", adopted.Skills["pdf"], wantHash)
	}
}

func TestAdoptRejectsConcurrentChangesBeforeWrite(t *testing.T) {
	for _, tt := range []struct {
		name   string
		mutate func(project string) error
	}{
		{name: "npx record removed", mutate: func(project string) error {
			return os.WriteFile(filepath.Join(project, "skills-lock.json"), []byte(`{"version":2,"skills":{}}`), 0o644)
		}},
		{name: "npx metadata modified", mutate: func(project string) error {
			body := `{"version":2,"skills":{"pdf":{"source":"other/repo","sourceType":"github","computedHash":"changed"}}}`
			return os.WriteFile(filepath.Join(project, "skills-lock.json"), []byte(body), 0o644)
		}},
		{name: "canonical content modified", mutate: func(project string) error {
			path := filepath.Join(project, ".agents", "skills", "pdf", "SKILL.md")
			return os.WriteFile(path, []byte("---\nname: pdf\ndescription: Changed\n---\n"), 0o644)
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			isolateGlobal(t)
			project := t.TempDir()
			chdir(t, project)
			writeAdoptSkill(t, filepath.Join(project, ".agents", "skills"), "pdf", "---\nname: pdf\ndescription: PDF\n---\n")
			npxBody := `{"version":2,"skills":{"pdf":{
				"source":"owner/repo","sourceUrl":"https://github.com/owner/repo","sourceType":"github",
				"ref":"main","skillPath":"skills/pdf/SKILL.md","computedHash":"legacy"
			}}}`
			if err := os.WriteFile(filepath.Join(project, "skills-lock.json"), []byte(npxBody), 0o644); err != nil {
				t.Fatal(err)
			}
			payload := tarGzForAdd(t, "repo-main", map[string]string{"skills/pdf/SKILL.md": "---\nname: pdf\ndescription: PDF\n---\n"})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if err := tt.mutate(project); err != nil {
					t.Errorf("mutate fixture: %v", err)
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
				_, _ = w.Write(payload)
			}))
			defer server.Close()
			defer stubFetchClient(server)()

			var out, errOut bytes.Buffer
			if code := Main([]string{"adopt", "pdf", "-p", "-y", "--json"}, &out, &errOut); code != ExitError {
				t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
			}
			envelope := decodeAdoptTestEnvelope(t, out.Bytes())
			if len(envelope.Results) != 1 || envelope.Results[0].Status != "failed" ||
				envelope.Results[0].Error == nil || envelope.Results[0].Error.Code != "ownership-verification-failed" ||
				envelope.Results[0].OwnershipResult == nil || *envelope.Results[0].OwnershipResult != "unchanged" {
				t.Errorf("concurrent-change result = %+v", envelope)
			}
			adopted, err := lockReadForTest(filepath.Join(project, "unpx-lock.json"))
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := adopted.Skills["pdf"]; ok {
				t.Error("concurrent change still wrote unpx ownership")
			}
			npx, err := uplock.ReadProject(filepath.Join(project, "skills-lock.json"))
			if err != nil {
				t.Fatal(err)
			}
			switch tt.name {
			case "npx record removed":
				if _, ok := npx.Skills["pdf"]; ok {
					t.Error("removed npx record was resurrected")
				}
			case "npx metadata modified":
				if npx.Skills["pdf"].Source != "other/repo" {
					t.Errorf("modified npx record = %+v", npx.Skills["pdf"])
				}
			default:
				if npx.Skills["pdf"].Source != "owner/repo" {
					t.Errorf("canonical-change npx record = %+v", npx.Skills["pdf"])
				}
			}
		})
	}
}

func TestAdoptAgentValidationIOFailurePreventsOwnershipMutation(t *testing.T) {
	for _, tt := range []struct {
		name   string
		inject func(agentCopy string)
		cause  func(agentCopy string) string
	}{
		{name: "directory read", inject: func(agentCopy string) {
			adoptReadDir = func(path string) ([]os.DirEntry, error) {
				if path == agentCopy {
					return nil, errors.New("injected directory permission failure")
				}
				return os.ReadDir(path)
			}
		}, cause: func(agentCopy string) string {
			return fmt.Sprintf("read %s: injected directory permission failure", agentCopy)
		}},
		{name: "SKILL.md read", inject: func(agentCopy string) {
			adoptReadFile = func(path string) ([]byte, error) {
				if path == filepath.Join(agentCopy, "SKILL.md") {
					return nil, errors.New("injected SKILL.md permission failure")
				}
				return os.ReadFile(path)
			}
		}, cause: func(agentCopy string) string {
			return fmt.Sprintf("read %s: injected SKILL.md permission failure", filepath.Join(agentCopy, "SKILL.md"))
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			isolateGlobal(t)
			project := t.TempDir()
			chdir(t, project)
			writeAdoptLocalNpx(t, project, "pdf", "---\nname: pdf\ndescription: PDF\n---\n")
			agentDir, err := agentSkillsDir("claude-code", false)
			if err != nil {
				t.Fatal(err)
			}
			agentCopy := writeAdoptSkill(t, agentDir, "pdf", "---\nname: pdf\ndescription: PDF\n---\n")
			originalReadDir, originalReadFile := adoptReadDir, adoptReadFile
			t.Cleanup(func() { adoptReadDir, adoptReadFile = originalReadDir, originalReadFile })
			tt.inject(agentCopy)

			var out, errOut bytes.Buffer
			if code := Main([]string{"adopt", "pdf", "-p", "-y", "--json"}, &out, &errOut); code != ExitError {
				t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
			}
			envelope := decodeAdoptTestEnvelope(t, out.Bytes())
			wantMessage := fmt.Sprintf(`failed to verify ownership for "project:npx:pdf": %s`, tt.cause(agentCopy))
			if len(envelope.Results) != 1 || envelope.Results[0].Error == nil ||
				envelope.Results[0].Error.Code != "ownership-verification-failed" ||
				envelope.Results[0].Error.Message != wantMessage {
				t.Errorf("agent I/O failure = %+v, want message %q", envelope, wantMessage)
			}
			adopted, err := lockReadForTest(filepath.Join(project, "unpx-lock.json"))
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := adopted.Skills["pdf"]; ok {
				t.Error("agent I/O failure wrote unpx ownership")
			}
			npx, err := uplock.ReadProject(filepath.Join(project, "skills-lock.json"))
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := npx.Skills["pdf"]; !ok {
				t.Error("agent I/O failure removed npx ownership")
			}
		})
	}
}

func TestAdoptAgentHashFailurePreventsOwnershipMutation(t *testing.T) {
	isolateGlobal(t)
	project := t.TempDir()
	chdir(t, project)
	writeAdoptLocalNpx(t, project, "pdf", "---\nname: pdf\ndescription: PDF\n---\n")
	agentDir, err := agentSkillsDir("claude-code", false)
	if err != nil {
		t.Fatal(err)
	}
	agentCopy := writeAdoptSkill(t, agentDir, "pdf", "---\nname: pdf\ndescription: PDF\n---\n")
	if err := os.WriteFile(filepath.Join(agentCopy, "support.txt"), []byte("support"), 0o644); err != nil {
		t.Fatal(err)
	}
	originalHash := adoptAgentHash
	t.Cleanup(func() { adoptAgentHash = originalHash })
	adoptAgentHash = func(path string) (string, error) {
		if path == agentCopy {
			return "", errors.New("injected unreadable support file")
		}
		return computeHash(path)
	}

	var out, errOut bytes.Buffer
	if code := Main([]string{"adopt", "pdf", "-p", "-y", "--json"}, &out, &errOut); code != ExitError {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	envelope := decodeAdoptTestEnvelope(t, out.Bytes())
	wantMessage := fmt.Sprintf(`failed to verify ownership for "project:npx:pdf": hash %s: injected unreadable support file`, agentCopy)
	if len(envelope.Results) != 1 || envelope.Results[0].Error == nil ||
		envelope.Results[0].Error.Code != "ownership-verification-failed" ||
		envelope.Results[0].Error.Message != wantMessage ||
		envelope.Results[0].OwnershipResult == nil || *envelope.Results[0].OwnershipResult != "unchanged" {
		t.Errorf("agent hash failure = %+v, want message %q", envelope, wantMessage)
	}
	adopted, err := lockReadForTest(filepath.Join(project, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := adopted.Skills["pdf"]; ok {
		t.Error("agent hash failure wrote unpx ownership")
	}
	npx, err := uplock.ReadProject(filepath.Join(project, "skills-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := npx.Skills["pdf"]; !ok {
		t.Error("agent hash failure removed npx ownership")
	}
}

func TestAdoptUntrackedUniqueExactContent(t *testing.T) {
	isolateGlobal(t)
	project := t.TempDir()
	chdir(t, project)
	const skillMD = "---\nname: pdf\ndescription: PDF tools\n---\n"
	canonical := writeAdoptSkill(t, filepath.Join(project, ".agents", "skills"), "pdf", skillMD)
	if err := os.WriteFile(filepath.Join(canonical, "support.txt"), []byte("support"), 0o644); err != nil {
		t.Fatal(err)
	}
	agentDir, err := agentSkillsDir("claude-code", false)
	if err != nil {
		t.Fatal(err)
	}
	agentCopy := writeAdoptSkill(t, agentDir, "pdf", "---\nname: pdf\ndescription: Agent-specific\n---\n")
	agentBefore, err := os.ReadFile(filepath.Join(agentCopy, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	payload := tarGzForAdd(t, "repo-main", map[string]string{
		"skills/pdf/SKILL.md":    skillMD,
		"skills/pdf/support.txt": "support",
	})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/search":
			_, _ = w.Write([]byte(`{"skills":[{"id":"catalog-pdf","name":"pdf","source":"owner/repo","installs":1},{"id":"fuzzy","name":"pdf-tools","source":"other/repo","installs":9999}]}`))
		case "/owner/repo/tar.gz/HEAD":
			_, _ = w.Write(payload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	defer stubFindAPI(t, server.URL)()
	defer stubFetchClient(server)()

	var out, errOut bytes.Buffer
	if code := Main([]string{"adopt", "pdf", "-p", "-y", "--json"}, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	envelope := decodeAdoptTestEnvelope(t, out.Bytes())
	if len(envelope.Plan) != 1 || len(envelope.Results) != 1 {
		t.Fatalf("exact envelope = %+v", envelope)
	}
	plan := envelope.Plan[0]
	if plan.Selector != "project:untracked:pdf" || plan.Source == nil || *plan.Source != "owner/repo" ||
		plan.Path == nil || *plan.Path != "skills/pdf" || plan.ContentAction == nil || *plan.ContentAction != "exact" ||
		plan.OwnershipAction == nil || *plan.OwnershipAction != "record" {
		t.Errorf("exact plan = %+v", plan)
	}
	result := envelope.Results[0]
	if result.Status != "adopted" || result.OwnershipResult == nil || *result.OwnershipResult != "recorded" ||
		envelope.Summary.Adopted != 1 || envelope.Summary.Failed != 0 {
		t.Errorf("exact result = %+v, summary = %+v", result, envelope.Summary)
	}
	adopted, err := lockReadForTest(filepath.Join(project, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	entry := adopted.Skills["pdf"]
	wantHash, err := computeHash(canonical)
	if err != nil {
		t.Fatal(err)
	}
	agentHash, err := computeHash(agentCopy)
	if err != nil {
		t.Fatal(err)
	}
	if entry.Source != "owner/repo" || entry.SourceType != "github" || entry.SkillPath != "skills/pdf" ||
		entry.ComputedHash != wantHash || entry.RemoteHash != wantHash ||
		entry.AgentHashes["claude-code"] != agentHash {
		t.Errorf("exact lock entry = %+v", entry)
	}
	canonicalAfter, err := os.ReadFile(filepath.Join(canonical, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	agentAfter, err := os.ReadFile(filepath.Join(agentCopy, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(canonicalAfter) != skillMD || !bytes.Equal(agentBefore, agentAfter) {
		t.Error("exact adoption changed canonical or agent-specific content")
	}
	if _, err := os.Stat(filepath.Join(project, "skills-lock.json")); !os.IsNotExist(err) {
		t.Errorf("untracked adoption wrote an npx lock: %v", err)
	}
}

func setupAdoptDuplicatePathProject(t *testing.T) (string, string) {
	t.Helper()
	isolateGlobal(t)
	project := t.TempDir()
	chdir(t, project)
	const skillMD = "---\nname: pdf\ndescription: PDF tools\n---\n"
	canonical := writeAdoptSkill(t, filepath.Join(project, ".agents", "skills"), "pdf", skillMD)
	payload := tarGzForAdd(t, "repo-main", map[string]string{
		"skills/pdf/SKILL.md": skillMD,
		"other/pdf/SKILL.md":  skillMD,
	})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/search":
			_, _ = w.Write([]byte(`{"skills":[{"id":"catalog-pdf","name":"pdf","source":"owner/repo"}]}`))
		case "/owner/repo/tar.gz/HEAD":
			_, _ = w.Write(payload)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	t.Cleanup(stubFindAPI(t, server.URL))
	t.Cleanup(stubFetchClient(server))
	return project, canonical
}

func TestAdoptUntrackedDuplicatePaths(t *testing.T) {
	t.Run("path required", func(t *testing.T) {
		project, _ := setupAdoptDuplicatePathProject(t)
		var out, errOut bytes.Buffer
		if code := Main([]string{"adopt", "pdf", "-p", "-y", "--json"}, &out, &errOut); code != ExitError {
			t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
		}
		envelope := decodeAdoptTestEnvelope(t, out.Bytes())
		wantMessage := `repository path required for "project:untracked:pdf"; use --path <skill>=<repo/path>`
		if len(envelope.Results) != 1 || envelope.Results[0].Error == nil ||
			envelope.Results[0].Error.Code != "path-required" || envelope.Results[0].Error.Message != wantMessage {
			t.Errorf("duplicate path result = %+v", envelope)
		}
		if _, err := os.Stat(filepath.Join(project, "unpx-lock.json")); !os.IsNotExist(err) {
			t.Errorf("ambiguous adoption wrote a lock: %v", err)
		}
	})

	t.Run("keyed source and path", func(t *testing.T) {
		project, canonical := setupAdoptDuplicatePathProject(t)
		var out, errOut bytes.Buffer
		args := []string{"adopt", "pdf", "-p", "-y", "--json", "--source", "pdf=owner/repo", "--path", "pdf=other/pdf"}
		if code := Main(args, &out, &errOut); code != ExitOK {
			t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
		}
		envelope := decodeAdoptTestEnvelope(t, out.Bytes())
		if len(envelope.Results) != 1 || envelope.Results[0].Status != "adopted" ||
			envelope.Results[0].Path == nil || *envelope.Results[0].Path != "other/pdf" {
			t.Errorf("keyed path result = %+v", envelope)
		}
		adopted, err := lockReadForTest(filepath.Join(project, "unpx-lock.json"))
		if err != nil {
			t.Fatal(err)
		}
		wantHash, err := computeHash(canonical)
		if err != nil {
			t.Fatal(err)
		}
		entry := adopted.Skills["pdf"]
		if entry.Source != "owner/repo" || entry.SkillPath != "other/pdf" || entry.ComputedHash != wantHash || entry.RemoteHash != wantHash {
			t.Errorf("keyed path entry = %+v", entry)
		}
	})
}

func TestAdoptUntrackedSourceAmbiguousAfterPathSelection(t *testing.T) {
	isolateGlobal(t)
	project := t.TempDir()
	chdir(t, project)
	const skillMD = "---\nname: pdf\ndescription: PDF tools\n---\n"
	writeAdoptSkill(t, filepath.Join(project, ".agents", "skills"), "pdf", skillMD)
	payload := tarGzForAdd(t, "repo-main", map[string]string{
		"skills/a/pdf/SKILL.md": skillMD,
		"skills/b/pdf/SKILL.md": skillMD,
	})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(payload)
	}))
	defer server.Close()
	defer stubFetchClient(server)()

	var out, errOut bytes.Buffer
	args := []string{"adopt", "pdf", "-p", "-y", "--json", "--source", "pdf=owner/repo", "--path", "pdf=skills"}
	if code := Main(args, &out, &errOut); code != ExitError {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	envelope := decodeAdoptTestEnvelope(t, out.Bytes())
	wantMessage := `source "owner/repo" has multiple matching skills for "project:untracked:pdf"; use --path <skill>=<repo/path>`
	if len(envelope.Results) != 1 || envelope.Results[0].Error == nil ||
		envelope.Results[0].Error.Code != "source-ambiguous" || envelope.Results[0].Error.Message != wantMessage {
		t.Errorf("source-ambiguous result = %+v", envelope)
	}
}

func TestAdoptUntrackedUnresolvedAlternate(t *testing.T) {
	isolateGlobal(t)
	project := t.TempDir()
	chdir(t, project)
	const skillMD = "---\nname: pdf\ndescription: PDF tools\n---\n"
	writeAdoptSkill(t, filepath.Join(project, ".agents", "skills"), "pdf", skillMD)
	payload := tarGzForAdd(t, "repo-main", map[string]string{"skills/pdf/SKILL.md": skillMD})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/search":
			_, _ = w.Write([]byte(`{"skills":[{"id":"one","name":"pdf","source":"owner/repo"},{"id":"two","name":"pdf","source":"other/repo"}]}`))
		case "/owner/repo/tar.gz/HEAD":
			_, _ = w.Write(payload)
		case "/other/repo/tar.gz/HEAD":
			http.Error(w, "unavailable", http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	defer stubFindAPI(t, server.URL)()
	defer stubFetchClient(server)()

	var out, errOut bytes.Buffer
	if code := Main([]string{"adopt", "pdf", "-p", "-y", "--json"}, &out, &errOut); code != ExitError {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	envelope := decodeAdoptTestEnvelope(t, out.Bytes())
	wantMessage := `source selection required for "project:untracked:pdf"; use --source <skill>=<owner/repo>`
	if len(envelope.Results) != 1 || envelope.Results[0].Error == nil ||
		envelope.Results[0].Error.Code != "source-required" || envelope.Results[0].Error.Message != wantMessage {
		t.Errorf("unresolved alternate result = %+v", envelope)
	}
	if _, err := os.Stat(filepath.Join(project, "unpx-lock.json")); !os.IsNotExist(err) {
		t.Errorf("unresolved alternate wrote a lock: %v", err)
	}
}

func TestAdoptUntrackedManualSourceWithoutSearchMatch(t *testing.T) {
	isolateGlobal(t)
	project := t.TempDir()
	chdir(t, project)
	const skillMD = "---\nname: pdf\ndescription: PDF tools\n---\n"
	writeAdoptSkill(t, filepath.Join(project, ".agents", "skills"), "pdf", skillMD)
	payload := tarGzForAdd(t, "repo-main", map[string]string{"skills/pdf/SKILL.md": skillMD})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/search":
			http.Error(w, "search unavailable", http.StatusServiceUnavailable)
		case "/owner/repo/tar.gz/HEAD":
			_, _ = w.Write(payload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	defer stubFindAPI(t, server.URL)()
	defer stubFetchClient(server)()

	var out, errOut bytes.Buffer
	args := []string{"adopt", "pdf", "-p", "-y", "--json", "--source", "pdf=owner/repo"}
	if code := Main(args, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	envelope := decodeAdoptTestEnvelope(t, out.Bytes())
	if len(envelope.Results) != 1 || envelope.Results[0].Status != "adopted" ||
		envelope.Results[0].Source == nil || *envelope.Results[0].Source != "owner/repo" {
		t.Errorf("manual source result = %+v", envelope)
	}
}

func TestAdoptKeyedInputValidation(t *testing.T) {
	for _, tt := range []struct {
		name    string
		args    []string
		code    string
		message string
	}{
		{name: "missing value", args: []string{"--source"}, code: "missing-flag-value", message: "--source requires a value"},
		{name: "malformed", args: []string{"--source", "pdf"}, code: "invalid-assignment", message: `invalid --source assignment "pdf"; use <skill>=<owner/repo>`},
		{name: "invalid source", args: []string{"--source", "pdf=https://gitlab.com/owner/repo"}, code: "invalid-assignment", message: `invalid --source assignment "pdf=https://gitlab.com/owner/repo"; use <skill>=<owner/repo>`},
		{name: "source selector", args: []string{"--source", "pdf=owner/repo@main"}, code: "invalid-assignment", message: `invalid --source assignment "pdf=owner/repo@main"; use <skill>=<owner/repo>`},
		{name: "invalid path", args: []string{"--path", "pdf=../outside"}, code: "invalid-assignment", message: `invalid --path assignment "pdf=../outside"; use <skill>=<repo/path>`},
		{name: "unknown key", args: []string{"--source", "other=owner/repo"}, code: "unknown-input-key", message: `unknown skill key "other" for --source`},
		{name: "duplicate key", args: []string{"--source", "pdf=owner/repo", "--source", "pdf=other/repo"}, code: "duplicate-input-key", message: `duplicate --source assignment for "pdf"`},
		{name: "duplicate resolved key", args: []string{"--source", "pdf=owner/repo", "--source", "project:untracked:pdf=other/repo"}, code: "duplicate-input-key", message: `duplicate --source assignment for "project:untracked:pdf"`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			isolateGlobal(t)
			project := t.TempDir()
			chdir(t, project)
			writeAdoptSkill(t, filepath.Join(project, ".agents", "skills"), "pdf", "---\nname: pdf\ndescription: PDF\n---\n")
			args := append([]string{"adopt", "pdf", "-p", "-y", "--json"}, tt.args...)
			var out, errOut bytes.Buffer
			if code := Main(args, &out, &errOut); code != ExitUsage {
				t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
			}
			envelope := decodeAdoptTestEnvelope(t, out.Bytes())
			if len(envelope.Errors) != 1 || envelope.Errors[0].Code != tt.code || envelope.Errors[0].Message != tt.message ||
				len(envelope.Plan) != 0 || len(envelope.Results) != 0 {
				t.Errorf("validation envelope = %+v", envelope)
			}
			if _, err := os.Stat(filepath.Join(project, "unpx-lock.json")); !os.IsNotExist(err) {
				t.Errorf("validation failure wrote a lock: %v", err)
			}
		})
	}
}

func TestAdoptInputFlagsInapplicableToTrackedAndUnpx(t *testing.T) {
	for _, origin := range []string{"npx", "unpx"} {
		t.Run(origin, func(t *testing.T) {
			isolateGlobal(t)
			project := t.TempDir()
			chdir(t, project)
			writeAdoptSkill(t, filepath.Join(project, ".agents", "skills"), "pdf", "---\nname: pdf\ndescription: PDF\n---\n")
			if origin == "npx" {
				writeAdoptLocalNpx(t, project, "pdf", "---\nname: pdf\ndescription: PDF\n---\n")
			} else {
				body := `{"version":2,"skills":{"pdf":{"source":"owner/repo","sourceType":"github","computedHash":"abc"}}}`
				if err := os.WriteFile(filepath.Join(project, "unpx-lock.json"), []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			var out, errOut bytes.Buffer
			args := []string{"adopt", "pdf", "-p", "-y", "--json", "--source", "pdf=owner/repo"}
			if code := Main(args, &out, &errOut); code != ExitUsage {
				t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
			}
			envelope := decodeAdoptTestEnvelope(t, out.Bytes())
			if len(envelope.Errors) != 1 || envelope.Errors[0].Code != "inapplicable-input-key" ||
				envelope.Errors[0].Message != `--source is not applicable to "pdf"` {
				t.Errorf("inapplicable envelope = %+v", envelope)
			}
		})
	}
}

func TestAdoptSameNamedCandidatesRequireQualifiedInputKeys(t *testing.T) {
	isolateGlobal(t)
	project := t.TempDir()
	chdir(t, project)
	writeAdoptSkill(t, filepath.Join(project, ".agents", "skills"), "pdf", "---\nname: pdf\ndescription: PDF\n---\n")
	writeAdoptSkill(t, filepath.Join(os.Getenv("HOME"), ".agents", "skills"), "pdf", "---\nname: pdf\ndescription: PDF\n---\n")
	var out, errOut bytes.Buffer
	args := []string{"adopt", "--all", "-g", "-p", "-y", "--json", "--source", "pdf=owner/repo"}
	if code := Main(args, &out, &errOut); code != ExitUsage {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	envelope := decodeAdoptTestEnvelope(t, out.Bytes())
	if len(envelope.Errors) != 1 || envelope.Errors[0].Code != "inapplicable-input-key" ||
		envelope.Errors[0].Message != `--source is not applicable to "pdf"` {
		t.Errorf("same-name key envelope = %+v", envelope)
	}
}

func TestAdoptUntrackedUniqueHashAcrossRepositories(t *testing.T) {
	isolateGlobal(t)
	project := t.TempDir()
	chdir(t, project)
	const skillMD = "---\nname: pdf\ndescription: PDF tools\n---\n"
	writeAdoptSkill(t, filepath.Join(project, ".agents", "skills"), "pdf", skillMD)
	matching := tarGzForAdd(t, "repo-main", map[string]string{"skills/pdf/SKILL.md": skillMD})
	different := tarGzForAdd(t, "repo-main", map[string]string{"skills/pdf/SKILL.md": "---\nname: pdf\ndescription: Different\n---\n"})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/search":
			_, _ = w.Write([]byte(`{"skills":[{"id":"one","name":"pdf","source":"owner/repo"},{"id":"two","name":"pdf","source":"other/repo"}]}`))
		case "/owner/repo/tar.gz/HEAD":
			_, _ = w.Write(matching)
		case "/other/repo/tar.gz/HEAD":
			_, _ = w.Write(different)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	defer stubFindAPI(t, server.URL)()
	defer stubFetchClient(server)()

	var out, errOut bytes.Buffer
	if code := Main([]string{"adopt", "pdf", "-p", "-y", "--json"}, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	envelope := decodeAdoptTestEnvelope(t, out.Bytes())
	if len(envelope.Results) != 1 || envelope.Results[0].Status != "adopted" ||
		envelope.Results[0].Source == nil || *envelope.Results[0].Source != "owner/repo" {
		t.Errorf("unique cross-repository match = %+v", envelope)
	}
}

func TestAdoptUntrackedExactTextAndIdempotence(t *testing.T) {
	isolateGlobal(t)
	project := t.TempDir()
	chdir(t, project)
	const skillMD = "---\nname: pdf\ndescription: PDF tools\n---\n"
	writeAdoptSkill(t, filepath.Join(project, ".agents", "skills"), "pdf", skillMD)
	payload := tarGzForAdd(t, "repo-main", map[string]string{"skills/pdf/SKILL.md": skillMD})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/search" {
			_, _ = w.Write([]byte(`{"skills":[{"id":"one","name":"pdf","source":"owner/repo"}]}`))
			return
		}
		_, _ = w.Write(payload)
	}))
	defer server.Close()
	defer stubFindAPI(t, server.URL)()
	defer stubFetchClient(server)()

	var out, errOut bytes.Buffer
	if code := Main([]string{"adopt", "pdf", "-p", "-y"}, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	want := "adoption plan\n\n" +
		"[>] project:untracked:pdf\n" +
		"    source: owner/repo\n" +
		"    path: skills/pdf\n" +
		"    content: exact content match\n" +
		"    ownership: untracked -> unpx\n" +
		"[+] adopted project:untracked:pdf (content exact content match; ownership untracked -> unpx)\n" +
		"adoption summary: 1 adopted, 0 skipped, 0 failed\n"
	if out.String() != want || errOut.Len() != 0 {
		t.Errorf("exact text = %q, want %q; stderr = %q", out.String(), want, errOut.String())
	}
	lockPath := filepath.Join(project, "unpx-lock.json")
	before, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errOut.Reset()
	if code := Main([]string{"adopt", "pdf", "-p", "-y"}, &out, &errOut); code != ExitOK {
		t.Fatalf("retry exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	if out.String() != "[i] skipped project:unpx:pdf: already adopted\nadoption summary: 0 adopted, 1 skipped, 0 failed\n" {
		t.Errorf("retry output = %q", out.String())
	}
	after, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Error("idempotent retry rewrote the lock")
	}
}

func TestAdoptSameNamedQualifiedInputKeys(t *testing.T) {
	isolateGlobal(t)
	project := t.TempDir()
	chdir(t, project)
	const skillMD = "---\nname: pdf\ndescription: PDF tools\n---\n"
	writeAdoptSkill(t, filepath.Join(project, ".agents", "skills"), "pdf", skillMD)
	writeAdoptSkill(t, filepath.Join(os.Getenv("HOME"), ".agents", "skills"), "pdf", skillMD)
	payload := tarGzForAdd(t, "repo-main", map[string]string{"skills/pdf/SKILL.md": skillMD})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(payload)
	}))
	defer server.Close()
	defer stubFetchClient(server)()

	var out, errOut bytes.Buffer
	args := []string{
		"adopt", "--all", "-g", "-p", "-y", "--json",
		"--source", "global:untracked:pdf=owner/repo",
		"--source", "project:untracked:pdf=owner/repo",
	}
	if code := Main(args, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	envelope := decodeAdoptTestEnvelope(t, out.Bytes())
	if len(envelope.Results) != 2 || envelope.Results[0].Selector != "global:untracked:pdf" ||
		envelope.Results[1].Selector != "project:untracked:pdf" || envelope.Summary.Adopted != 2 {
		t.Errorf("qualified-key envelope = %+v", envelope)
	}
	globalLock, err := lock.GlobalLockPath()
	if err != nil {
		t.Fatal(err)
	}
	global, err := lockReadForTest(globalLock)
	if err != nil {
		t.Fatal(err)
	}
	projectLock, err := lockReadForTest(filepath.Join(project, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	if global.Skills["pdf"].Source != "owner/repo" || projectLock.Skills["pdf"].Source != "owner/repo" {
		t.Errorf("qualified-key locks = global %+v, project %+v", global.Skills["pdf"], projectLock.Skills["pdf"])
	}
}

func TestAdoptUntrackedSourceFailures(t *testing.T) {
	const skillMD = "---\nname: pdf\ndescription: PDF tools\n---\n"
	for _, tt := range []struct {
		name        string
		handler     func(payload []byte) http.HandlerFunc
		code        string
		message     string
		messagePref string
	}{
		{name: "search HTTP", handler: func(_ []byte) http.HandlerFunc {
			return func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
			}
		}, code: "source-search-failed", message: `skills.sh search failed for "project:untracked:pdf": HTTP 503`},
		{name: "search JSON", handler: func(_ []byte) http.HandlerFunc {
			return func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{`)) }
		}, code: "source-search-failed", messagePref: `skills.sh search failed for "project:untracked:pdf": invalid JSON: `},
		{name: "unsupported source", handler: func(_ []byte) http.HandlerFunc {
			return func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"skills":[{"id":"one","name":"pdf","source":"https://gitlab.com/owner/repo"}]}`))
			}
		}, code: "source-unsupported", message: `unsupported source "https://gitlab.com/owner/repo" for "project:untracked:pdf": source type "gitlab" is not supported for adoption`},
		{name: "fetch HTTP", handler: func(_ []byte) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/search" {
					_, _ = w.Write([]byte(`{"skills":[{"id":"one","name":"pdf","source":"owner/repo"}]}`))
					return
				}
				http.Error(w, "unavailable", http.StatusInternalServerError)
			}
		}, code: "source-fetch-failed", messagePref: `failed to fetch source "owner/repo" for "project:untracked:pdf": `},
		{name: "discovery", handler: func(payload []byte) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/search" {
					_, _ = w.Write([]byte(`{"skills":[{"id":"one","name":"pdf","source":"owner/repo"}]}`))
					return
				}
				_, _ = w.Write(payload)
			}
		}, code: "source-discovery-failed", message: `failed to discover skill "pdf" in source "owner/repo": installed skill not found`},
		{name: "content mismatch", handler: func(payload []byte) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/search" {
					_, _ = w.Write([]byte(`{"skills":[{"id":"one","name":"pdf","source":"owner/repo"}]}`))
					return
				}
				_, _ = w.Write(payload)
			}
		}, code: "content-required", message: `remote content differs for "project:untracked:pdf"; use --content <skill>=<replace|preserve>`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			isolateGlobal(t)
			project := t.TempDir()
			chdir(t, project)
			writeAdoptSkill(t, filepath.Join(project, ".agents", "skills"), "pdf", skillMD)
			var payload []byte
			switch tt.name {
			case "discovery":
				payload = tarGzForAdd(t, "repo-main", map[string]string{"skills/other/SKILL.md": "---\nname: other\ndescription: Other\n---\n"})
			case "content mismatch":
				payload = tarGzForAdd(t, "repo-main", map[string]string{"skills/pdf/SKILL.md": "---\nname: pdf\ndescription: Different\n---\n"})
			default:
				payload = tarGzForAdd(t, "repo-main", map[string]string{"skills/pdf/SKILL.md": skillMD})
			}
			server := httptest.NewServer(tt.handler(payload))
			defer server.Close()
			defer stubFindAPI(t, server.URL)()
			defer stubFetchClient(server)()

			var out, errOut bytes.Buffer
			if code := Main([]string{"adopt", "pdf", "-p", "-y", "--json"}, &out, &errOut); code != ExitError {
				t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
			}
			envelope := decodeAdoptTestEnvelope(t, out.Bytes())
			if len(envelope.Results) != 1 || envelope.Results[0].Error == nil || envelope.Results[0].Error.Code != tt.code {
				t.Fatalf("source failure = %+v", envelope)
			}
			result := envelope.Results[0]
			if tt.message != "" && result.Error.Message != tt.message {
				t.Errorf("message = %q, want %q", result.Error.Message, tt.message)
			}
			if tt.messagePref != "" && !strings.HasPrefix(result.Error.Message, tt.messagePref) {
				t.Errorf("message = %q, want prefix %q", result.Error.Message, tt.messagePref)
			}
			if result.OwnershipResult == nil || *result.OwnershipResult != "unchanged" {
				t.Errorf("source failure ownership = %+v", result)
			}
			if tt.name == "search HTTP" || tt.name == "search JSON" {
				if result.Source != nil || result.Path != nil {
					t.Errorf("unresolved search fields = %+v", result)
				}
			}
			if tt.code == "content-required" {
				if result.Error.Details["source"] != "owner/repo" || result.Error.Details["path"] != "skills/pdf" {
					t.Errorf("content details = %+v", result.Error.Details)
				}
				if result.Source == nil || *result.Source != "owner/repo" || result.Path == nil || *result.Path != "skills/pdf" {
					t.Errorf("content result fields = %+v", result)
				}
			}
			if _, err := os.Stat(filepath.Join(project, "unpx-lock.json")); !os.IsNotExist(err) {
				t.Errorf("source failure wrote a lock: %v", err)
			}
		})
	}
}

func TestAdoptUntrackedSourceFailureContinues(t *testing.T) {
	isolateGlobal(t)
	project := t.TempDir()
	chdir(t, project)
	const goodMD = "---\nname: good\ndescription: Good\n---\n"
	writeAdoptSkill(t, filepath.Join(project, ".agents", "skills"), "good", goodMD)
	writeAdoptSkill(t, filepath.Join(project, ".agents", "skills"), "bad", "---\nname: bad\ndescription: Bad\n---\n")
	payload := tarGzForAdd(t, "repo-main", map[string]string{"skills/good/SKILL.md": goodMD})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/search" && r.URL.Query().Get("q") == "good":
			_, _ = w.Write([]byte(`{"skills":[{"id":"good","name":"good","source":"owner/repo"}]}`))
		case r.URL.Path == "/api/search" && r.URL.Query().Get("q") == "bad":
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		case r.URL.Path == "/owner/repo/tar.gz/HEAD":
			_, _ = w.Write(payload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	defer stubFindAPI(t, server.URL)()
	defer stubFetchClient(server)()

	var out, errOut bytes.Buffer
	if code := Main([]string{"adopt", "good", "bad", "-p", "-y", "--json"}, &out, &errOut); code != ExitError {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	envelope := decodeAdoptTestEnvelope(t, out.Bytes())
	if len(envelope.Results) != 2 || envelope.Results[0].Name != "good" || envelope.Results[0].Status != "adopted" ||
		envelope.Results[1].Name != "bad" || envelope.Results[1].Status != "failed" ||
		envelope.Results[1].Error == nil || envelope.Results[1].Error.Code != "source-search-failed" ||
		envelope.Summary.Adopted != 1 || envelope.Summary.Failed != 1 {
		t.Errorf("continuation envelope = %+v", envelope)
	}
	adopted, err := lockReadForTest(filepath.Join(project, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := adopted.Skills["good"]; !ok {
		t.Error("independent good skill was not adopted")
	}
	if _, ok := adopted.Skills["bad"]; ok {
		t.Error("failed bad skill was recorded")
	}
}

func TestAdoptSourceNotFoundExactMessage(t *testing.T) {
	isolateGlobal(t)
	project := t.TempDir()
	chdir(t, project)
	writeAdoptSkill(t, filepath.Join(project, ".agents", "skills"), "manual", "---\nname: manual\ndescription: Manual\n---\n")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"skills":[]}`))
	}))
	defer server.Close()
	defer stubFindAPI(t, server.URL)()

	var out, errOut bytes.Buffer
	if code := Main([]string{"adopt", "manual", "-p", "-y", "--json"}, &out, &errOut); code != ExitError {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	envelope := decodeAdoptTestEnvelope(t, out.Bytes())
	wantMessage := `no skills.sh source found for "project:untracked:manual"; use --source <skill>=<owner/repo>`
	if len(envelope.Results) != 1 || envelope.Results[0].Error == nil ||
		envelope.Results[0].Error.Code != "source-not-found" || envelope.Results[0].Error.Message != wantMessage {
		t.Errorf("source-not-found result = %+v, want message %q", envelope, wantMessage)
	}
	if errOut.Len() != 0 {
		t.Errorf("JSON stderr = %q", errOut.String())
	}
}

func TestAdoptExplicitInvalidUntrackedSelection(t *testing.T) {
	isolateGlobal(t)
	project := t.TempDir()
	chdir(t, project)
	canonical := filepath.Join(project, ".agents", "skills", "broken")
	if err := os.MkdirAll(filepath.Dir(canonical), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(project, "missing"), canonical); err != nil {
		t.Skipf("directory symlinks unavailable: %v", err)
	}

	var out, errOut bytes.Buffer
	if code := Main([]string{"adopt", "broken", "-p", "-y", "--json"}, &out, &errOut); code != ExitError {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	envelope := decodeAdoptTestEnvelope(t, out.Bytes())
	if len(envelope.Results) != 1 || envelope.Results[0].Error == nil ||
		envelope.Results[0].Error.Code != "invalid-canonical-skill" ||
		envelope.Results[0].OwnershipResult == nil || *envelope.Results[0].OwnershipResult != "unchanged" {
		t.Errorf("invalid untracked result = %+v", envelope)
	}

	out.Reset()
	errOut.Reset()
	if code := Main([]string{"adopt", "--all", "-p", "-y", "--json"}, &out, &errOut); code != ExitOK {
		t.Fatalf("--all exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	all := decodeAdoptTestEnvelope(t, out.Bytes())
	if len(all.Plan) != 0 || len(all.Results) != 0 || all.Summary.Adopted != 0 || all.Summary.Failed != 0 {
		t.Errorf("invalid untracked entered --all: %+v", all)
	}
}

func TestAdoptJSONDoesNotPromptForOversizedArchive(t *testing.T) {
	isolateGlobal(t)
	project := t.TempDir()
	chdir(t, project)
	writeAdoptSkill(t, filepath.Join(project, ".agents", "skills"), "pdf", "---\nname: pdf\ndescription: PDF\n---\n")
	npxBody := `{"version":2,"skills":{"pdf":{
		"source":"owner/repo","sourceUrl":"https://github.com/owner/repo","sourceType":"github",
		"ref":"main","skillPath":"skills/pdf/SKILL.md","computedHash":"legacy"
	}}}`
	if err := os.WriteFile(filepath.Join(project, "skills-lock.json"), []byte(npxBody), 0o644); err != nil {
		t.Fatal(err)
	}
	payload := tarGzForAdd(t, "repo-main", map[string]string{
		"skills/pdf/SKILL.md":    "---\nname: pdf\ndescription: PDF\n---\n",
		"skills/pdf/support.txt": "support",
	})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(payload)
	}))
	defer server.Close()
	defer stubFetchClient(server)()
	t.Setenv("SKILLS_EXTRACT_MAX_FILES", "1")
	originalOptions := sourceFetchOptions
	t.Cleanup(func() { sourceFetchOptions = originalOptions })
	prompted := false
	sourceFetchOptions = func() fetch.Options {
		return fetch.Options{ConfirmExtraction: func(string, bool) (bool, error) {
			prompted = true
			return true, nil
		}}
	}

	var out, errOut bytes.Buffer
	if code := Main([]string{"adopt", "pdf", "-p", "-y", "--json"}, &out, &errOut); code != ExitError {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	envelope := decodeAdoptTestEnvelope(t, out.Bytes())
	if len(envelope.Results) != 1 || envelope.Results[0].Error == nil ||
		envelope.Results[0].Error.Code != "source-fetch-failed" ||
		!strings.Contains(envelope.Results[0].Error.Message, "interactive confirmation required") {
		t.Errorf("oversized archive result = %+v", envelope)
	}
	if prompted {
		t.Error("JSON adoption invoked the interactive archive confirmation")
	}
	npx, err := uplock.ReadProject(filepath.Join(project, "skills-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := npx.Skills["pdf"]; !ok {
		t.Error("oversized archive failure removed npx ownership")
	}
}

func TestAdoptProjectV1TransfersOwnership(t *testing.T) {
	isolateGlobal(t)
	project := t.TempDir()
	chdir(t, project)
	canonical := writeAdoptSkill(t, filepath.Join(project, ".agents", "skills"), "pdf", "---\nname: pdf\ndescription: PDF\n---\n")
	npxBody := `{"version":1,"skills":{"pdf":{"source":"../original","sourceType":"local","computedHash":"legacy"}}}`
	if err := os.WriteFile(filepath.Join(project, "skills-lock.json"), []byte(npxBody), 0o644); err != nil {
		t.Fatal(err)
	}

	var out, errOut bytes.Buffer
	if code := Main([]string{"adopt", "pdf", "-p", "-y", "--json"}, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	envelope := decodeAdoptTestEnvelope(t, out.Bytes())
	if len(envelope.Results) != 1 || envelope.Results[0].Status != "adopted" {
		t.Errorf("project-v1 result = %+v", envelope)
	}
	adopted, err := lockReadForTest(filepath.Join(project, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	wantHash, err := computeHash(canonical)
	if err != nil {
		t.Fatal(err)
	}
	if adopted.Version != 2 || adopted.Skills["pdf"].ComputedHash != wantHash || adopted.Skills["pdf"].RemoteHash != "" {
		t.Errorf("project-v1 v2 output = %+v", adopted)
	}
	npx, err := uplock.ReadProject(filepath.Join(project, "skills-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := npx.Skills["pdf"]; ok {
		t.Error("project-v1 npx record remains")
	}
}

func TestAdoptTypedErrorClassification(t *testing.T) {
	_, err := fetchSourceWithOptions("https://example.com/repo.git", fetch.Options{})
	if !errors.Is(err, errSourceUnsupported) {
		t.Errorf("unsupported source error = %v, want errSourceUnsupported", err)
	}
	if !errors.Is(err, fetch.ErrGitNotSupported) {
		t.Errorf("generic git error = %v, want fetch.ErrGitNotSupported", err)
	}
	for _, err := range []error{
		fmt.Errorf("wrapped: %w", lock.ErrHeld),
		fmt.Errorf("wrapped: %w", uplock.ErrMutexHeld),
	} {
		if got := adoptLockCause(err); got != "another unpx process is running" {
			t.Errorf("adoptLockCause(%v) = %q", err, got)
		}
	}
	plain := errors.New("prefix another unpx process is running suffix")
	if got := adoptLockCause(plain); got != plain.Error() {
		t.Errorf("substring-only contention was misclassified: %q", got)
	}
}

func TestAdoptGlobalWellKnownUsesSourceBaseURL(t *testing.T) {
	isolateGlobal(t)
	chdir(t, t.TempDir())
	const skillMD = "---\nname: pdf\ndescription: PDF tools\n---\n"
	canonical := writeAdoptSkill(t, filepath.Join(os.Getenv("HOME"), ".agents", "skills"), "pdf", skillMD)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/nested/.well-known/agent-skills/index.json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"skills":[{"name":"pdf","description":"PDF tools","files":["SKILL.md"]}]}`))
		case "/nested/.well-known/agent-skills/pdf/SKILL.md":
			_, _ = w.Write([]byte(skillMD))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	npxPath, err := uplock.GlobalLockPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(npxPath), 0o755); err != nil {
		t.Fatal(err)
	}
	npxBody := fmt.Sprintf(`{"version":3,"skills":{"pdf":{
		"source":%q,"sourceUrl":%q,"sourceBaseUrl":%q,"sourceType":"well-known",
		"skillFolderHash":"legacy","wellKnownDigest":"sha256:deadbeef"
	}}}`, server.URL+"/nested", server.URL+"/wrong", server.URL+"/nested")
	if err := os.WriteFile(npxPath, []byte(npxBody), 0o644); err != nil {
		t.Fatal(err)
	}

	var out, errOut bytes.Buffer
	if code := Main([]string{"adopt", "pdf", "-g", "-y", "--json"}, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	unpxPath, err := lock.GlobalLockPath()
	if err != nil {
		t.Fatal(err)
	}
	adopted, err := lockReadForTest(unpxPath)
	if err != nil {
		t.Fatal(err)
	}
	wantHash, err := computeHash(canonical)
	if err != nil {
		t.Fatal(err)
	}
	entry := adopted.Skills["pdf"]
	if entry.ComputedHash != wantHash || entry.RemoteHash != wantHash {
		t.Errorf("well-known baselines = %+v, want %q", entry, wantHash)
	}
	npx, err := uplock.ReadRaw(npxPath, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := npx.Skills["pdf"]; ok {
		t.Error("well-known npx record remains")
	}
}

func TestAdoptProjectDownloadRecordsRemoteBaseline(t *testing.T) {
	isolateGlobal(t)
	project := t.TempDir()
	chdir(t, project)
	const skillMD = "---\nname: pdf\ndescription: PDF tools\n---\n"
	canonical := writeAdoptSkill(t, filepath.Join(project, ".agents", "skills"), "pdf", skillMD)
	payload := tarGzForAdd(t, "pdf", map[string]string{"SKILL.md": skillMD})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/pdf.tar.gz" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(payload)
	}))
	defer server.Close()
	npxBody := fmt.Sprintf(`{"version":2,"skills":{"pdf":{
		"source":%q,"sourceUrl":%q,"sourceType":"download","computedHash":"legacy"
	}}}`, server.URL+"/pdf.tar.gz", server.URL+"/pdf.tar.gz")
	if err := os.WriteFile(filepath.Join(project, "skills-lock.json"), []byte(npxBody), 0o644); err != nil {
		t.Fatal(err)
	}

	var out, errOut bytes.Buffer
	if code := Main([]string{"adopt", "pdf", "-p", "-y", "--json"}, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	adopted, err := lockReadForTest(filepath.Join(project, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	wantHash, err := computeHash(canonical)
	if err != nil {
		t.Fatal(err)
	}
	entry := adopted.Skills["pdf"]
	if entry.ComputedHash != wantHash || entry.RemoteHash != wantHash {
		t.Errorf("download baselines = %+v, want %q", entry, wantHash)
	}
	npx, err := uplock.ReadProject(filepath.Join(project, "skills-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := npx.Skills["pdf"]; ok {
		t.Error("download npx record remains")
	}
}

func TestAdoptUntrackedUsesLocalDisplayName(t *testing.T) {
	for _, manual := range []bool{false, true} {
		name := "skills.sh"
		if manual {
			name = "manual source"
		}
		t.Run(name, func(t *testing.T) {
			isolateGlobal(t)
			project := t.TempDir()
			chdir(t, project)
			const skillMD = "---\nname: remote-name\ndescription: Renamed skill\n---\n"
			writeAdoptSkill(t, filepath.Join(project, ".agents", "skills"), "local-name", skillMD)
			payload := tarGzForAdd(t, "repo-main", map[string]string{"skills/remote-name/SKILL.md": skillMD})
			var queries []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/search":
					queries = append(queries, r.URL.Query().Get("q"))
					_, _ = w.Write([]byte(`{"skills":[{"id":"remote","name":"remote-name","source":"owner/repo"},{"id":"installed","name":"local-name","source":"other/repo"}]}`))
				case "/owner/repo/tar.gz/HEAD":
					_, _ = w.Write(payload)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			defer stubFindAPI(t, server.URL)()
			defer stubFetchClient(server)()

			args := []string{"adopt", "local-name", "-p", "-y", "--json"}
			if manual {
				args = append(args, "--source", "local-name=owner/repo")
			}
			var out, errOut bytes.Buffer
			if code := Main(args, &out, &errOut); code != ExitOK {
				t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
			}
			envelope := decodeAdoptTestEnvelope(t, out.Bytes())
			if len(envelope.Results) != 1 || envelope.Results[0].Status != "adopted" ||
				envelope.Results[0].Path == nil || *envelope.Results[0].Path != "skills/remote-name" {
				t.Errorf("renamed result = %+v", envelope)
			}
			if !manual && (len(queries) != 1 || queries[0] != "remote-name") {
				t.Errorf("search queries = %v, want remote-name", queries)
			}
			adopted, err := lockReadForTest(filepath.Join(project, "unpx-lock.json"))
			if err != nil {
				t.Fatal(err)
			}
			if adopted.Skills["local-name"].SkillPath != "skills/remote-name" {
				t.Errorf("renamed lock entry = %+v", adopted.Skills["local-name"])
			}
		})
	}
}

func TestAdoptInteractiveManualBlankPathPreservesKeyedPath(t *testing.T) {
	isolateGlobal(t)
	project := t.TempDir()
	chdir(t, project)
	const skillMD = "---\nname: pdf\ndescription: PDF tools\n---\n"
	writeAdoptSkill(t, filepath.Join(project, ".agents", "skills"), "pdf", skillMD)
	payload := tarGzForAdd(t, "repo-main", map[string]string{
		"skills/pdf/SKILL.md": skillMD,
		"other/pdf/SKILL.md":  skillMD,
	})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/search":
			_, _ = w.Write([]byte(`{"skills":[]}`))
		case "/owner/repo/tar.gz/HEAD":
			_, _ = w.Write(payload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	defer stubFindAPI(t, server.URL)()
	defer stubFetchClient(server)()
	picker := &fakeAdoptPicker{
		scope: "project", selections: []string{"project:untracked:pdf"}, selectAnswers: []string{"manual"},
		inputAnswers: []string{"owner/repo", ""}, confirmed: true,
	}
	useFakeAdoptInteraction(t, picker)

	var out, errOut bytes.Buffer
	args := []string{"adopt", "--path", "pdf=other/pdf"}
	if code := Main(args, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	if !strings.Contains(out.String(), "other/pdf") || !strings.Contains(out.String(), "untracked -> unpx") {
		t.Errorf("blank manual path output = %q", out.String())
	}
	adopted, err := lockReadForTest(filepath.Join(project, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	if adopted.Skills["pdf"].SkillPath != "other/pdf" {
		t.Errorf("blank manual path entry = %+v", adopted.Skills["pdf"])
	}
	if len(picker.inputCalls) != 2 {
		t.Errorf("manual input calls = %v", picker.inputCalls)
	}
}

func TestAdoptUntrackedCanonicalOnlySerializesSymlinkMode(t *testing.T) {
	project, _ := setupAdoptDuplicatePathProject(t)
	var out, errOut bytes.Buffer
	args := []string{"adopt", "pdf", "-p", "-y", "--json", "--source", "pdf=owner/repo", "--path", "pdf=other/pdf"}
	if code := Main(args, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	raw, err := os.ReadFile(filepath.Join(project, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"mode":"symlink"`) {
		t.Errorf("canonical-only lock omitted symlink mode: %s", raw)
	}
}

func TestAdoptInteractiveCancellationPrecedesKeyedValidation(t *testing.T) {
	for _, args := range [][]string{{"--source", "pdf=owner/repo"}, {"--path", "pdf=skills/pdf"}} {
		t.Run(args[0], func(t *testing.T) {
			isolateGlobal(t)
			project := t.TempDir()
			chdir(t, project)
			writeAdoptSkill(t, filepath.Join(project, ".agents", "skills"), "pdf", "---\nname: pdf\ndescription: PDF\n---\n")
			picker := &fakeAdoptPicker{scope: "project"}
			useFakeAdoptInteraction(t, picker)
			var out, errOut bytes.Buffer
			if code := Main(append([]string{"adopt"}, args...), &out, &errOut); code != ExitOK {
				t.Fatalf("exit = %d, stdout = %q, stderr = %q", code, out.String(), errOut.String())
			}
			if out.String() != "no adoption candidates found\n" || errOut.Len() != 0 {
				t.Errorf("cancellation output: stdout = %q, stderr = %q", out.String(), errOut.String())
			}
			if _, err := os.Stat(filepath.Join(project, "unpx-lock.json")); !os.IsNotExist(err) {
				t.Errorf("cancellation wrote a lock: %v", err)
			}
		})
	}
}

func TestAdoptUntrackedPathNarrowsSourcesToContentDecision(t *testing.T) {
	isolateGlobal(t)
	project := t.TempDir()
	chdir(t, project)
	writeAdoptSkill(t, filepath.Join(project, ".agents", "skills"), "pdf", "---\nname: pdf\ndescription: Local\n---\n")
	ownerPayload := tarGzForAdd(t, "repo-main", map[string]string{"skills/pdf/SKILL.md": "---\nname: pdf\ndescription: Remote\n---\n"})
	otherPayload := tarGzForAdd(t, "repo-main", map[string]string{"other/pdf/SKILL.md": "---\nname: pdf\ndescription: Other\n---\n"})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/search":
			_, _ = w.Write([]byte(`{"skills":[{"id":"one","name":"pdf","source":"owner/repo"},{"id":"two","name":"pdf","source":"other/repo"}]}`))
		case "/owner/repo/tar.gz/HEAD":
			_, _ = w.Write(ownerPayload)
		case "/other/repo/tar.gz/HEAD":
			_, _ = w.Write(otherPayload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	defer stubFindAPI(t, server.URL)()
	defer stubFetchClient(server)()

	var out, errOut bytes.Buffer
	args := []string{"adopt", "pdf", "-p", "-y", "--json", "--path", "pdf=skills/pdf"}
	if code := Main(args, &out, &errOut); code != ExitError {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	envelope := decodeAdoptTestEnvelope(t, out.Bytes())
	if len(envelope.Results) != 1 || envelope.Results[0].Error == nil || envelope.Results[0].Error.Code != "content-required" {
		t.Errorf("path-narrowed result = %+v", envelope)
	}
}

func TestAdoptUntrackedSuppliedPathWithResidualCandidatesIsSourceAmbiguous(t *testing.T) {
	isolateGlobal(t)
	project := t.TempDir()
	chdir(t, project)
	const skillMD = "---\nname: pdf\ndescription: PDF tools\n---\n"
	writeAdoptSkill(t, filepath.Join(project, ".agents", "skills"), "pdf", skillMD)
	payload := tarGzForAdd(t, "repo-main", map[string]string{
		"skills/a/pdf/SKILL.md": skillMD,
		"skills/b/pdf/SKILL.md": skillMD,
	})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/search":
			_, _ = w.Write([]byte(`{"skills":[{"id":"one","name":"pdf","source":"owner/repo"}]}`))
		case "/owner/repo/tar.gz/HEAD":
			_, _ = w.Write(payload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	defer stubFindAPI(t, server.URL)()
	defer stubFetchClient(server)()

	var out, errOut bytes.Buffer
	args := []string{"adopt", "pdf", "-p", "-y", "--json", "--path", "pdf=skills"}
	if code := Main(args, &out, &errOut); code != ExitError {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	envelope := decodeAdoptTestEnvelope(t, out.Bytes())
	result := envelope.Results[0]
	if result.Error == nil || result.Error.Code != "source-ambiguous" ||
		result.Error.Details["source"] != "owner/repo" || result.Error.Details["path"] != "skills" {
		t.Errorf("residual path result = %+v", result)
	}
}

func TestAdoptUntrackedDeepDuplicatePaths(t *testing.T) {
	const deepPath = "a/b/c/d/e/f/pdf"
	setup := func(t *testing.T) {
		isolateGlobal(t)
		project := t.TempDir()
		chdir(t, project)
		const skillMD = "---\nname: pdf\ndescription: PDF tools\n---\n"
		writeAdoptSkill(t, filepath.Join(project, ".agents", "skills"), "pdf", skillMD)
		payload := tarGzForAdd(t, "repo-main", map[string]string{
			"skills/pdf/SKILL.md":  skillMD,
			deepPath + "/SKILL.md": skillMD,
		})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/search":
				_, _ = w.Write([]byte(`{"skills":[{"id":"one","name":"pdf","source":"owner/repo"}]}`))
			case "/owner/repo/tar.gz/HEAD":
				_, _ = w.Write(payload)
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(server.Close)
		t.Cleanup(stubFindAPI(t, server.URL))
		t.Cleanup(stubFetchClient(server))
	}

	t.Run("deep duplicate prevents shallow auto selection", func(t *testing.T) {
		setup(t)
		var out, errOut bytes.Buffer
		if code := Main([]string{"adopt", "pdf", "-p", "-y", "--json"}, &out, &errOut); code != ExitError {
			t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
		}
		envelope := decodeAdoptTestEnvelope(t, out.Bytes())
		if len(envelope.Results) != 1 || envelope.Results[0].Error == nil || envelope.Results[0].Error.Code != "path-required" {
			t.Errorf("deep duplicate result = %+v", envelope)
		}
	})

	t.Run("explicit deep path", func(t *testing.T) {
		setup(t)
		var out, errOut bytes.Buffer
		args := []string{"adopt", "pdf", "-p", "-y", "--json", "--path", "pdf=" + deepPath}
		if code := Main(args, &out, &errOut); code != ExitOK {
			t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
		}
		envelope := decodeAdoptTestEnvelope(t, out.Bytes())
		if len(envelope.Results) != 1 || envelope.Results[0].Status != "adopted" ||
			envelope.Results[0].Path == nil || *envelope.Results[0].Path != deepPath {
			t.Errorf("deep path result = %+v", envelope)
		}
	})
}

func TestAdoptInteractiveDiscoveryFailurePreservesKeyedPath(t *testing.T) {
	isolateGlobal(t)
	project := t.TempDir()
	chdir(t, project)
	writeAdoptSkill(t, filepath.Join(project, ".agents", "skills"), "pdf", "---\nname: pdf\ndescription: PDF\n---\n")
	payload := tarGzForAdd(t, "repo-main", map[string]string{"skills/other/SKILL.md": "---\nname: other\ndescription: Other\n---\n"})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/search":
			_, _ = w.Write([]byte(`{"skills":[{"id":"one","name":"pdf","source":"owner/repo"}]}`))
		case "/owner/repo/tar.gz/HEAD":
			_, _ = w.Write(payload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	defer stubFindAPI(t, server.URL)()
	defer stubFetchClient(server)()
	picker := &fakeAdoptPicker{scope: "project", selections: []string{"project:untracked:pdf"}, confirmed: true}
	useFakeAdoptInteraction(t, picker)

	var out, errOut bytes.Buffer
	args := []string{"adopt", "--path", "pdf=skills/pdf"}
	if code := Main(args, &out, &errOut); code != ExitError {
		t.Fatalf("interactive exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	if !strings.Contains(out.String()+errOut.String(), `failed to discover skill "pdf" in source "owner/repo"`) {
		t.Errorf("interactive discovery channels: stdout = %q, stderr = %q", out.String(), errOut.String())
	}

	out.Reset()
	errOut.Reset()
	args = []string{"adopt", "pdf", "-p", "-y", "--json", "--path", "pdf=skills/pdf"}
	if code := Main(args, &out, &errOut); code != ExitError {
		t.Fatalf("JSON exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	envelope := decodeAdoptTestEnvelope(t, out.Bytes())
	result := envelope.Results[0]
	if result.Error == nil || result.Error.Code != "source-discovery-failed" ||
		result.Error.Details["source"] != "owner/repo" || result.Error.Details["path"] != "skills/pdf" ||
		result.Source == nil || *result.Source != "owner/repo" || result.Path == nil || *result.Path != "skills/pdf" {
		t.Errorf("discovery failure JSON = %+v", result)
	}
}

func TestAdoptUntrackedValidatedDisplayIdentity(t *testing.T) {
	isolateGlobal(t)
	project := t.TempDir()
	chdir(t, project)
	const skillMD = "---\n# YAML comment\nname: \"remote-name\" # inline comment\ndescription: 'Quoted description'\n---\n"
	canonical := filepath.Join(project, ".agents", "skills", "local-name")
	if err := os.MkdirAll(canonical, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(canonical, "skill.md"), []byte(skillMD), 0o644); err != nil {
		t.Fatal(err)
	}
	payload := tarGzForAdd(t, "repo-main", map[string]string{"skills/remote-name/skill.md": skillMD})
	var queries []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/search":
			queries = append(queries, r.URL.Query().Get("q"))
			_, _ = w.Write([]byte(`{"skills":[{"id":"remote","name":"remote-name","source":"owner/repo"}]}`))
		case "/owner/repo/tar.gz/HEAD":
			_, _ = w.Write(payload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	defer stubFindAPI(t, server.URL)()
	defer stubFetchClient(server)()

	var out, errOut bytes.Buffer
	if code := Main([]string{"adopt", "local-name", "-p", "-y", "--json"}, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	envelope := decodeAdoptTestEnvelope(t, out.Bytes())
	if len(envelope.Results) != 1 || envelope.Results[0].Status != "adopted" ||
		envelope.Results[0].Selector != "project:untracked:local-name" ||
		envelope.Results[0].Path == nil || *envelope.Results[0].Path != "skills/remote-name" {
		t.Errorf("validated identity result = %+v", envelope)
	}
	if len(queries) != 1 || queries[0] != "remote-name" {
		t.Errorf("validated identity queries = %v", queries)
	}
}

func TestAdoptUntrackedFilteredTieCountsRepresentedSources(t *testing.T) {
	isolateGlobal(t)
	project := t.TempDir()
	chdir(t, project)
	const skillMD = "---\nname: pdf\ndescription: PDF tools\n---\n"
	writeAdoptSkill(t, filepath.Join(project, ".agents", "skills"), "pdf", skillMD)
	ownerPayload := tarGzForAdd(t, "repo-main", map[string]string{
		"skills/a/pdf/SKILL.md": skillMD,
		"skills/b/pdf/SKILL.md": skillMD,
	})
	otherPayload := tarGzForAdd(t, "repo-main", map[string]string{"other/pdf/SKILL.md": skillMD})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/search":
			_, _ = w.Write([]byte(`{"skills":[{"id":"one","name":"pdf","source":"owner/repo"},{"id":"two","name":"pdf","source":"other/repo"}]}`))
		case "/owner/repo/tar.gz/HEAD":
			_, _ = w.Write(ownerPayload)
		case "/other/repo/tar.gz/HEAD":
			_, _ = w.Write(otherPayload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	defer stubFindAPI(t, server.URL)()
	defer stubFetchClient(server)()

	var out, errOut bytes.Buffer
	args := []string{"adopt", "pdf", "-p", "-y", "--json", "--path", "pdf=skills"}
	if code := Main(args, &out, &errOut); code != ExitError {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	envelope := decodeAdoptTestEnvelope(t, out.Bytes())
	result := envelope.Results[0]
	if result.Error == nil || result.Error.Code != "source-ambiguous" ||
		result.Error.Details["source"] != "owner/repo" || result.Error.Details["path"] != "skills" {
		t.Errorf("filtered tie result = %+v", result)
	}
}

func TestAdoptInteractiveFilteredEmptyPreservesKnownSourceAndPath(t *testing.T) {
	isolateGlobal(t)
	project := t.TempDir()
	chdir(t, project)
	canonical := writeAdoptSkill(t, filepath.Join(project, ".agents", "skills"), "pdf", "---\nname: pdf\ndescription: PDF\n---\n")
	payload := tarGzForAdd(t, "repo-main", map[string]string{"other/pdf/SKILL.md": "---\nname: pdf\ndescription: PDF\n---\n"})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/search":
			_, _ = w.Write([]byte(`{"skills":[{"id":"one","name":"pdf","source":"owner/repo"}]}`))
		case "/owner/repo/tar.gz/HEAD":
			_, _ = w.Write(payload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	defer stubFindAPI(t, server.URL)()
	defer stubFetchClient(server)()
	candidate := &adoptCandidate{Name: "pdf", Scope: "project", Origin: "untracked", CanonicalPath: canonical, Valid: true}
	envelope := &adoptEnvelope{Version: 1, Command: "adopt"}
	prepareAdoptCandidate(candidate, envelope, map[string]adoptPrepared{}, fetch.Options{}, nil,
		map[string]string{candidate.Selector(): "skills/pdf"}, nil, true, &fakeAdoptPicker{})
	if len(envelope.Results) != 1 {
		t.Fatalf("filtered-empty results = %+v", envelope.Results)
	}
	result := envelope.Results[0]
	if result.Error == nil || result.Error.Code != "source-discovery-failed" ||
		result.Error.Details["source"] != "owner/repo" || result.Error.Details["path"] != "skills/pdf" ||
		result.Source == nil || *result.Source != "owner/repo" || result.Path == nil || *result.Path != "skills/pdf" {
		t.Errorf("filtered-empty result = %+v", result)
	}
}

func TestAdoptEarlySourceFailuresPreserveKeyedPath(t *testing.T) {
	for _, tt := range []struct {
		name       string
		searchBody string
		searchCode int
		twoSources bool
		wantCode   string
	}{
		{name: "search failed", searchCode: http.StatusInternalServerError, wantCode: "source-search-failed"},
		{name: "not found", searchBody: `{"skills":[]}`, searchCode: http.StatusOK, wantCode: "source-not-found"},
		{name: "source required", searchBody: `{"skills":[{"id":"one","name":"pdf","source":"owner/repo"},{"id":"two","name":"pdf","source":"other/repo"}]}`, searchCode: http.StatusOK, twoSources: true, wantCode: "source-required"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			isolateGlobal(t)
			project := t.TempDir()
			chdir(t, project)
			const skillMD = "---\nname: pdf\ndescription: PDF\n---\n"
			writeAdoptSkill(t, filepath.Join(project, ".agents", "skills"), "pdf", skillMD)
			payload := tarGzForAdd(t, "repo-main", map[string]string{"skills/pdf/SKILL.md": skillMD})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/search":
					w.WriteHeader(tt.searchCode)
					_, _ = w.Write([]byte(tt.searchBody))
				case "/owner/repo/tar.gz/HEAD", "/other/repo/tar.gz/HEAD":
					if !tt.twoSources {
						http.NotFound(w, r)
						return
					}
					_, _ = w.Write(payload)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			defer stubFindAPI(t, server.URL)()
			defer stubFetchClient(server)()

			var out, errOut bytes.Buffer
			args := []string{"adopt", "pdf", "-p", "-y", "--json", "--path", "pdf=skills/pdf"}
			if code := Main(args, &out, &errOut); code != ExitError {
				t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
			}
			envelope := decodeAdoptTestEnvelope(t, out.Bytes())
			result := envelope.Results[0]
			if result.Error == nil || result.Error.Code != tt.wantCode ||
				result.Error.Details["source"] != nil || result.Error.Details["path"] != "skills/pdf" ||
				result.Source != nil || result.Path == nil || *result.Path != "skills/pdf" {
				t.Errorf("early source failure = %+v", result)
			}
		})
	}
}

func TestAdoptInteractiveBlankManualSourcePreservesKeyedPath(t *testing.T) {
	isolateGlobal(t)
	project := t.TempDir()
	chdir(t, project)
	canonical := writeAdoptSkill(t, filepath.Join(project, ".agents", "skills"), "pdf", "---\nname: pdf\ndescription: PDF\n---\n")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"skills":[]}`))
	}))
	defer server.Close()
	defer stubFindAPI(t, server.URL)()
	candidate := &adoptCandidate{Name: "pdf", Scope: "project", Origin: "untracked", CanonicalPath: canonical, Valid: true}
	picker := &fakeAdoptPicker{selectAnswers: []string{"manual"}, inputAnswers: []string{""}}
	envelope := &adoptEnvelope{Version: 1, Command: "adopt"}
	prepareAdoptCandidate(candidate, envelope, map[string]adoptPrepared{}, fetch.Options{}, nil,
		map[string]string{candidate.Selector(): "skills/pdf"}, nil, true, picker)
	if len(envelope.Results) != 1 {
		t.Fatalf("blank manual source results = %+v", envelope.Results)
	}
	result := envelope.Results[0]
	if result.Error == nil || result.Error.Code != "source-not-found" ||
		result.Error.Details["source"] != nil || result.Error.Details["path"] != "skills/pdf" ||
		result.Source != nil || result.Path == nil || *result.Path != "skills/pdf" {
		t.Errorf("blank manual source result = %+v", result)
	}
}

func TestAdoptUntrackedDistBuildDuplicates(t *testing.T) {
	setup := func(t *testing.T) string {
		isolateGlobal(t)
		project := t.TempDir()
		chdir(t, project)
		const skillMD = "---\nname: pdf\ndescription: PDF tools\n---\n"
		writeAdoptSkill(t, filepath.Join(project, ".agents", "skills"), "pdf", skillMD)
		payload := tarGzForAdd(t, "repo-main", map[string]string{
			"skills/pdf/SKILL.md": skillMD,
			"dist/pdf/SKILL.md":   skillMD,
			"build/pdf/SKILL.md":  skillMD,
		})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/search":
				_, _ = w.Write([]byte(`{"skills":[{"id":"one","name":"pdf","source":"owner/repo"}]}`))
			case "/owner/repo/tar.gz/HEAD":
				_, _ = w.Write(payload)
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(server.Close)
		t.Cleanup(stubFindAPI(t, server.URL))
		t.Cleanup(stubFetchClient(server))
		return project
	}

	t.Run("dist and build duplicates prevent shallow auto selection", func(t *testing.T) {
		setup(t)
		var out, errOut bytes.Buffer
		if code := Main([]string{"adopt", "pdf", "-p", "-y", "--json"}, &out, &errOut); code != ExitError {
			t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
		}
		envelope := decodeAdoptTestEnvelope(t, out.Bytes())
		if len(envelope.Results) != 1 || envelope.Results[0].Error == nil || envelope.Results[0].Error.Code != "path-required" {
			t.Errorf("dist/build duplicate result = %+v", envelope)
		}
	})

	for _, path := range []string{"dist/pdf", "build/pdf"} {
		t.Run("explicit "+path, func(t *testing.T) {
			project := setup(t)
			var out, errOut bytes.Buffer
			args := []string{"adopt", "pdf", "-p", "-y", "--json", "--source", "pdf=owner/repo", "--path", "pdf=" + path}
			if code := Main(args, &out, &errOut); code != ExitOK {
				t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
			}
			envelope := decodeAdoptTestEnvelope(t, out.Bytes())
			if len(envelope.Results) != 1 || envelope.Results[0].Status != "adopted" ||
				envelope.Results[0].Path == nil || *envelope.Results[0].Path != path {
				t.Errorf("explicit %s result = %+v", path, envelope)
			}
			adopted, err := lockReadForTest(filepath.Join(project, "unpx-lock.json"))
			if err != nil {
				t.Fatal(err)
			}
			if adopted.Skills["pdf"].SkillPath != path {
				t.Errorf("explicit %s lock entry = %+v", path, adopted.Skills["pdf"])
			}
		})
	}
}

func setupAdoptContentMismatchProject(t *testing.T) (string, string, string) {
	t.Helper()
	isolateGlobal(t)
	project := t.TempDir()
	chdir(t, project)
	const localMD = "---\nname: pdf\ndescription: Local\n---\n"
	const remoteMD = "---\nname: pdf\ndescription: Remote\n---\n"
	canonical := writeAdoptSkill(t, filepath.Join(project, ".agents", "skills"), "pdf", localMD)
	agentDir, err := agentSkillsDir("claude-code", false)
	if err != nil {
		t.Fatal(err)
	}
	agentCopy := writeAdoptSkill(t, agentDir, "pdf", "---\nname: pdf\ndescription: Agent\n---\n")
	payload := tarGzForAdd(t, "repo-main", map[string]string{"skills/pdf/SKILL.md": remoteMD})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/search":
			_, _ = w.Write([]byte(`{"skills":[{"id":"one","name":"pdf","source":"owner/repo"}]}`))
		case "/owner/repo/tar.gz/HEAD":
			_, _ = w.Write(payload)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	t.Cleanup(stubFindAPI(t, server.URL))
	t.Cleanup(stubFetchClient(server))
	return project, canonical, agentCopy
}

func TestAdoptUntrackedPreserveContentMismatch(t *testing.T) {
	project, canonical, agentCopy := setupAdoptContentMismatchProject(t)
	localBefore, err := os.ReadFile(filepath.Join(canonical, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	agentBefore, err := os.ReadFile(filepath.Join(agentCopy, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	args := []string{"adopt", "pdf", "-p", "-y", "--json", "--content", "pdf=preserve"}
	if code := Main(args, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	envelope := decodeAdoptTestEnvelope(t, out.Bytes())
	if len(envelope.Plan) != 1 || envelope.Plan[0].ContentAction == nil || *envelope.Plan[0].ContentAction != "preserve" ||
		len(envelope.Results) != 1 || envelope.Results[0].Status != "adopted" {
		t.Errorf("preserve envelope = %+v", envelope)
	}
	localAfter, err := os.ReadFile(filepath.Join(canonical, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	agentAfter, err := os.ReadFile(filepath.Join(agentCopy, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(localAfter, localBefore) || !bytes.Equal(agentAfter, agentBefore) {
		t.Error("preserve changed canonical or agent-specific content")
	}
	adopted, err := lockReadForTest(filepath.Join(project, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	localHash, err := computeHash(canonical)
	if err != nil {
		t.Fatal(err)
	}
	entry := adopted.Skills["pdf"]
	if entry.ComputedHash != localHash || entry.RemoteHash == "" || entry.RemoteHash == localHash {
		t.Errorf("preserve baselines = %+v, local %q", entry, localHash)
	}
}

func TestAdoptUntrackedReplaceContentMismatch(t *testing.T) {
	project, canonical, agentCopy := setupAdoptContentMismatchProject(t)
	agentBefore, err := os.ReadFile(filepath.Join(agentCopy, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	args := []string{"adopt", "pdf", "-p", "-y", "--json", "--content", "pdf=replace"}
	if code := Main(args, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	envelope := decodeAdoptTestEnvelope(t, out.Bytes())
	if len(envelope.Plan) != 1 || envelope.Plan[0].ContentAction == nil || *envelope.Plan[0].ContentAction != "replace" ||
		len(envelope.Results) != 1 || envelope.Results[0].Status != "adopted" {
		t.Errorf("replace envelope = %+v", envelope)
	}
	canonicalAfter, err := os.ReadFile(filepath.Join(canonical, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(canonicalAfter), "description: Remote") {
		t.Errorf("canonical was not replaced: %q", canonicalAfter)
	}
	agentAfter, err := os.ReadFile(filepath.Join(agentCopy, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(agentAfter, agentBefore) {
		t.Error("replace modified the independent agent copy")
	}
	adopted, err := lockReadForTest(filepath.Join(project, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	remoteHash, err := computeHash(canonical)
	if err != nil {
		t.Fatal(err)
	}
	entry := adopted.Skills["pdf"]
	if entry.ComputedHash != remoteHash || entry.RemoteHash != remoteHash {
		t.Errorf("replace baselines = %+v, remote %q", entry, remoteHash)
	}
	backupRoot := filepath.Join(filepath.Dir(canonical), adoptBackupDirName)
	entries, err := os.ReadDir(backupRoot)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err == nil && len(entries) != 0 {
		t.Errorf("replacement backups remain: %v", entries)
	}
}

func TestAdoptInteractivePreserveContentMismatch(t *testing.T) {
	project, canonical, _ := setupAdoptContentMismatchProject(t)
	localBefore, err := os.ReadFile(filepath.Join(canonical, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	picker := &fakeAdoptPicker{
		scope: "project", selections: []string{"project:untracked:pdf"},
		selectAnswers: []string{"preserve"}, confirmed: true,
	}
	useFakeAdoptInteraction(t, picker)
	var out, errOut bytes.Buffer
	if code := Main([]string{"adopt"}, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	if !strings.Contains(out.String(), "content: preserve local content") {
		t.Errorf("interactive preserve plan = %q", out.String())
	}
	localAfter, err := os.ReadFile(filepath.Join(canonical, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(localAfter, localBefore) {
		t.Error("interactive preserve changed canonical content")
	}
	adopted, err := lockReadForTest(filepath.Join(project, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	if adopted.Skills["pdf"].ComputedHash == adopted.Skills["pdf"].RemoteHash {
		t.Errorf("interactive preserve baselines = %+v", adopted.Skills["pdf"])
	}
}

func TestAdoptContentAssignmentValidation(t *testing.T) {
	for _, tt := range []struct {
		name    string
		args    []string
		code    string
		message string
	}{
		{name: "missing value", args: []string{"--content"}, code: "missing-flag-value", message: "--content requires a value"},
		{name: "malformed", args: []string{"--content", "pdf"}, code: "invalid-assignment", message: `invalid --content assignment "pdf"; use <skill>=<replace|preserve>`},
		{name: "invalid decision", args: []string{"--content", "pdf=replace-all"}, code: "invalid-assignment", message: `invalid --content assignment "pdf=replace-all"; use <skill>=<replace|preserve>`},
		{name: "unknown key", args: []string{"--content", "other=preserve"}, code: "unknown-input-key", message: `unknown skill key "other" for --content`},
		{name: "duplicate key", args: []string{"--content", "pdf=replace", "--content", "pdf=preserve"}, code: "duplicate-input-key", message: `duplicate --content assignment for "pdf"`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			isolateGlobal(t)
			project := t.TempDir()
			chdir(t, project)
			writeAdoptSkill(t, filepath.Join(project, ".agents", "skills"), "pdf", "---\nname: pdf\ndescription: PDF\n---\n")
			args := append([]string{"adopt", "pdf", "-p", "-y", "--json"}, tt.args...)
			var out, errOut bytes.Buffer
			if code := Main(args, &out, &errOut); code != ExitUsage {
				t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
			}
			envelope := decodeAdoptTestEnvelope(t, out.Bytes())
			if len(envelope.Errors) != 1 || envelope.Errors[0].Code != tt.code || envelope.Errors[0].Message != tt.message ||
				len(envelope.Plan) != 0 || len(envelope.Results) != 0 {
				t.Errorf("content validation envelope = %+v", envelope)
			}
		})
	}
}

func TestAdoptInteractiveReplaceContentMismatch(t *testing.T) {
	_, canonical, _ := setupAdoptContentMismatchProject(t)
	picker := &fakeAdoptPicker{
		scope: "project", selections: []string{"project:untracked:pdf"},
		selectAnswers: []string{"replace"}, confirmed: true,
	}
	useFakeAdoptInteraction(t, picker)
	var out, errOut bytes.Buffer
	if code := Main([]string{"adopt"}, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	if !strings.Contains(out.String(), "content: replace with remote content") {
		t.Errorf("interactive replace plan = %q", out.String())
	}
	data, err := os.ReadFile(filepath.Join(canonical, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "description: Remote") {
		t.Errorf("interactive replace canonical = %q", data)
	}
}

func TestAdoptReplaceStageAndApplyFailures(t *testing.T) {
	t.Run("stage", func(t *testing.T) {
		project, canonical, _ := setupAdoptContentMismatchProject(t)
		originalOps := adoptContentOps
		t.Cleanup(func() { adoptContentOps = originalOps })
		adoptContentOps.stage = func(string, string) (string, error) { return "", errors.New("injected stage failure") }
		var out, errOut bytes.Buffer
		args := []string{"adopt", "pdf", "-p", "-y", "--json", "--content", "pdf=replace"}
		if code := Main(args, &out, &errOut); code != ExitError {
			t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
		}
		envelope := decodeAdoptTestEnvelope(t, out.Bytes())
		if envelope.Results[0].Error == nil || envelope.Results[0].Error.Code != "content-stage-failed" {
			t.Errorf("stage failure = %+v", envelope.Results[0])
		}
		data, err := os.ReadFile(filepath.Join(canonical, "SKILL.md"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), "description: Local") {
			t.Errorf("stage failure changed canonical: %q", data)
		}
		if _, err := os.Stat(filepath.Join(project, "unpx-lock.json")); !os.IsNotExist(err) {
			t.Errorf("stage failure wrote a lock: %v", err)
		}
	})

	t.Run("apply", func(t *testing.T) {
		project, canonical, _ := setupAdoptContentMismatchProject(t)
		originalOps := adoptContentOps
		t.Cleanup(func() { adoptContentOps = originalOps })
		renameCalls := 0
		adoptContentOps.rename = func(oldPath, newPath string) error {
			renameCalls++
			if renameCalls == 2 {
				return errors.New("injected apply failure")
			}
			return os.Rename(oldPath, newPath)
		}
		var out, errOut bytes.Buffer
		args := []string{"adopt", "pdf", "-p", "-y", "--json", "--content", "pdf=replace"}
		if code := Main(args, &out, &errOut); code != ExitError {
			t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
		}
		envelope := decodeAdoptTestEnvelope(t, out.Bytes())
		if envelope.Results[0].Error == nil || envelope.Results[0].Error.Code != "content-apply-failed" {
			t.Errorf("apply failure = %+v", envelope.Results[0])
		}
		data, err := os.ReadFile(filepath.Join(canonical, "SKILL.md"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), "description: Local") {
			t.Errorf("apply failure did not restore canonical: %q", data)
		}
		if _, err := os.Stat(filepath.Join(project, "unpx-lock.json")); !os.IsNotExist(err) {
			t.Errorf("apply failure wrote a lock: %v", err)
		}
	})
}

func TestAdoptReplaceLockWriteFailureRollsBackContent(t *testing.T) {
	project, canonical, _ := setupAdoptContentMismatchProject(t)
	originalWrites := adoptLockWrites
	t.Cleanup(func() { adoptLockWrites = originalWrites })
	adoptLockWrites.unpx = func(string, *lock.File) error { return errors.New("injected lock write failure") }
	var out, errOut bytes.Buffer
	args := []string{"adopt", "pdf", "-p", "-y", "--json", "--content", "pdf=replace"}
	if code := Main(args, &out, &errOut); code != ExitError {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	envelope := decodeAdoptTestEnvelope(t, out.Bytes())
	if envelope.Results[0].Error == nil || envelope.Results[0].Error.Code != "lock-write-failed" {
		t.Errorf("lock write failure = %+v", envelope.Results[0])
	}
	data, err := os.ReadFile(filepath.Join(canonical, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "description: Local") {
		t.Errorf("lock failure did not restore canonical: %q", data)
	}
	if _, err := os.Stat(filepath.Join(project, "unpx-lock.json")); !os.IsNotExist(err) {
		t.Errorf("lock failure left an unpx lock: %v", err)
	}
}

func TestAdoptReplaceRollbackFailurePreservesRecoveryState(t *testing.T) {
	project, canonical, _ := setupAdoptContentMismatchProject(t)
	originalWrites := adoptLockWrites
	t.Cleanup(func() { adoptLockWrites = originalWrites })
	calls := 0
	adoptLockWrites.unpx = func(path string, file *lock.File) error {
		calls++
		if calls == 1 {
			if err := lock.Write(path, file); err != nil {
				return err
			}
			return errors.New("injected write-after-apply")
		}
		return errors.New("injected rollback failure")
	}
	var out, errOut bytes.Buffer
	args := []string{"adopt", "pdf", "-p", "-y", "--json", "--content", "pdf=replace"}
	if code := Main(args, &out, &errOut); code != ExitError {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	envelope := decodeAdoptTestEnvelope(t, out.Bytes())
	result := envelope.Results[0]
	if result.Error == nil || result.Error.Code != "ownership-rollback-failed" ||
		result.OwnershipResult == nil || *result.OwnershipResult != "recorded" {
		t.Errorf("rollback failure = %+v", result)
	}
	data, err := os.ReadFile(filepath.Join(canonical, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "description: Remote") {
		t.Errorf("rollback failure changed applied content: %q", data)
	}
	adopted, err := lockReadForTest(filepath.Join(project, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := adopted.Skills["pdf"]; !ok {
		t.Error("rollback failure removed the only recorded owner")
	}
}

func TestAdoptInterruptedReplacementRetry(t *testing.T) {
	project, canonical, _ := setupAdoptContentMismatchProject(t)
	localHash, err := computeHash(canonical)
	if err != nil {
		t.Fatal(err)
	}
	remoteDir := writeAdoptSkill(t, t.TempDir(), "pdf", "---\nname: pdf\ndescription: Remote\n---\n")
	remoteHash, err := computeHash(remoteDir)
	if err != nil {
		t.Fatal(err)
	}
	resolution := adoptResolution{Source: "owner/repo", Path: "skills/pdf", LocalHash: localHash, Hash: remoteHash}
	replacement, err := adoptReplacementPaths(&adoptCandidate{Name: "pdf", CanonicalPath: canonical}, resolution)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(replacement.backupPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(canonical, replacement.backupPath); err != nil {
		t.Fatal(err)
	}
	metadata, err := json.Marshal(replacement.metadata)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(replacement.metadataPath, metadata, 0o600); err != nil {
		t.Fatal(err)
	}

	var out, errOut bytes.Buffer
	args := []string{"adopt", "pdf", "-p", "-y", "--json", "--content", "pdf=replace"}
	if code := Main(args, &out, &errOut); code != ExitOK {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	data, err := os.ReadFile(filepath.Join(canonical, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "description: Remote") {
		t.Errorf("interrupted retry canonical = %q", data)
	}
	adopted, err := lockReadForTest(filepath.Join(project, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	if adopted.Skills["pdf"].ComputedHash != adopted.Skills["pdf"].RemoteHash {
		t.Errorf("interrupted retry baselines = %+v", adopted.Skills["pdf"])
	}
}

func TestAdoptCrashLeftDualTrackingRetry(t *testing.T) {
	project, canonical, _ := setupAdoptContentMismatchProject(t)
	localHash, err := computeHash(canonical)
	if err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	args := []string{"adopt", "pdf", "-p", "-y", "--json", "--content", "pdf=replace"}
	if code := Main(args, &out, &errOut); code != ExitOK {
		t.Fatalf("initial replace exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	remoteHash, err := computeHash(canonical)
	if err != nil {
		t.Fatal(err)
	}
	resolution := adoptResolution{Source: "owner/repo", Path: "skills/pdf", LocalHash: localHash, Hash: remoteHash}
	replacement, err := adoptReplacementPaths(&adoptCandidate{Name: "pdf", CanonicalPath: canonical}, resolution)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(replacement.backupPath, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(replacement.backupPath, "SKILL.md"), []byte("---\nname: pdf\ndescription: Local\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	currentLock, err := lockReadForTest(filepath.Join(project, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	expectedEntry := currentLock.Skills["pdf"]
	replacement.metadata.Entry = &expectedEntry
	metadata, err := json.Marshal(replacement.metadata)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(replacement.metadataPath, metadata, 0o600); err != nil {
		t.Fatal(err)
	}
	npxBody := `{"version":2,"skills":{"pdf":{"source":"owner/repo","sourceType":"github","computedHash":"legacy"}}}`
	if err := os.WriteFile(filepath.Join(project, "skills-lock.json"), []byte(npxBody), 0o644); err != nil {
		t.Fatal(err)
	}

	out.Reset()
	errOut.Reset()
	if code := Main([]string{"adopt", "pdf", "-p", "-y", "--json"}, &out, &errOut); code != ExitOK {
		t.Fatalf("dual retry exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	npx, err := uplock.ReadProject(filepath.Join(project, "skills-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := npx.Skills["pdf"]; ok {
		t.Error("dual retry left npx ownership")
	}
	adopted, err := lockReadForTest(filepath.Join(project, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := adopted.Skills["pdf"]; !ok {
		t.Error("dual retry removed unpx ownership")
	}
	if _, err := os.Stat(replacement.metadataPath); !os.IsNotExist(err) {
		t.Errorf("dual retry left backup metadata: %v", err)
	}
}

func TestAdoptContentResolutionPartialSuccess(t *testing.T) {
	isolateGlobal(t)
	project := t.TempDir()
	chdir(t, project)
	good := writeAdoptSkill(t, filepath.Join(project, ".agents", "skills"), "good", "---\nname: good\ndescription: Local good\n---\n")
	bad := writeAdoptSkill(t, filepath.Join(project, ".agents", "skills"), "bad", "---\nname: bad\ndescription: Local bad\n---\n")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/search":
			name := r.URL.Query().Get("q")
			_, _ = fmt.Fprintf(w, `{"skills":[{"id":"one","name":%q,"source":"owner/repo"}]}`, name)
		case "/owner/repo/tar.gz/HEAD":
			payload := tarGzForAdd(t, "repo-main", map[string]string{
				"skills/good/SKILL.md": "---\nname: good\ndescription: Remote good\n---\n",
				"skills/bad/SKILL.md":  "---\nname: bad\ndescription: Remote bad\n---\n",
			})
			_, _ = w.Write(payload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	defer stubFindAPI(t, server.URL)()
	defer stubFetchClient(server)()

	var out, errOut bytes.Buffer
	args := []string{"adopt", "good", "bad", "-p", "-y", "--json", "--content", "good=replace"}
	if code := Main(args, &out, &errOut); code != ExitError {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	envelope := decodeAdoptTestEnvelope(t, out.Bytes())
	if len(envelope.Results) != 2 || envelope.Results[0].Status != "adopted" ||
		envelope.Results[1].Status != "failed" || envelope.Results[1].Error == nil || envelope.Results[1].Error.Code != "content-required" ||
		envelope.Summary.Adopted != 1 || envelope.Summary.Failed != 1 {
		t.Errorf("partial content envelope = %+v", envelope)
	}
	goodData, err := os.ReadFile(filepath.Join(good, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	badData, err := os.ReadFile(filepath.Join(bad, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(goodData), "Remote good") || !strings.Contains(string(badData), "Local bad") {
		t.Errorf("partial content files: good = %q, bad = %q", goodData, badData)
	}
}

func TestAdoptContentAssignmentInapplicable(t *testing.T) {
	t.Run("exact untracked", func(t *testing.T) {
		project, _ := setupAdoptDuplicatePathProject(t)
		var out, errOut bytes.Buffer
		args := []string{"adopt", "pdf", "-p", "-y", "--json", "--source", "pdf=owner/repo", "--path", "pdf=other/pdf", "--content", "pdf=preserve"}
		if code := Main(args, &out, &errOut); code != ExitUsage {
			t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
		}
		envelope := decodeAdoptTestEnvelope(t, out.Bytes())
		if len(envelope.Errors) != 1 || envelope.Errors[0].Code != "inapplicable-input-key" ||
			envelope.Errors[0].Message != `--content is not applicable to "pdf"` {
			t.Errorf("exact content assignment = %+v", envelope)
		}
		if _, err := os.Stat(filepath.Join(project, "unpx-lock.json")); !os.IsNotExist(err) {
			t.Errorf("inapplicable content wrote a lock: %v", err)
		}
	})

	for _, origin := range []string{"npx", "unpx"} {
		t.Run(origin, func(t *testing.T) {
			isolateGlobal(t)
			project := t.TempDir()
			chdir(t, project)
			writeAdoptSkill(t, filepath.Join(project, ".agents", "skills"), "pdf", "---\nname: pdf\ndescription: PDF\n---\n")
			if origin == "npx" {
				writeAdoptLocalNpx(t, project, "pdf", "---\nname: pdf\ndescription: PDF\n---\n")
			} else {
				body := `{"version":2,"skills":{"pdf":{"source":"owner/repo","sourceType":"github","computedHash":"abc"}}}`
				if err := os.WriteFile(filepath.Join(project, "unpx-lock.json"), []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			var out, errOut bytes.Buffer
			args := []string{"adopt", "pdf", "-p", "-y", "--json", "--content", "pdf=preserve"}
			if code := Main(args, &out, &errOut); code != ExitUsage {
				t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
			}
			envelope := decodeAdoptTestEnvelope(t, out.Bytes())
			if len(envelope.Errors) != 1 || envelope.Errors[0].Code != "inapplicable-input-key" ||
				envelope.Errors[0].Message != `--content is not applicable to "pdf"` {
				t.Errorf("%s content assignment = %+v", origin, envelope)
			}
		})
	}
}

func TestAdoptNpxTransfersOwnership(t *testing.T) {
	isolateGlobal(t)
	project := t.TempDir()
	chdir(t, project)
	const skillMD = "---\nname: pdf\ndescription: PDF tools\n---\n"
	canonical := writeAdoptSkill(t, filepath.Join(project, ".agents", "skills"), "pdf", skillMD)

	payload := tarGzForAdd(t, "repo-main", map[string]string{
		"skills/pdf/SKILL.md": skillMD,
	})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/owner/repo/tar.gz/main" {
			t.Errorf("fetch path = %q", r.URL.Path)
		}
		_, _ = w.Write(payload)
	}))
	defer server.Close()
	defer stubFetchClient(server)()

	npxLock := `{
		"version": 2,
		"skills": {
			"pdf": {
				"source": "owner/repo",
				"sourceUrl": "https://github.com/owner/repo",
				"sourceType": "github",
				"ref": "main",
				"skillPath": "skills/pdf/SKILL.md",
				"computedHash": "incompatible-npx-hash"
			},
			"unrelated": {
				"source": "owner/other",
				"sourceType": "github",
				"computedHash": "keep",
				"unknownField": {"retained": true}
			}
		},
		"unknownTopLevel": {"retained": true}
	}`
	if err := os.WriteFile(filepath.Join(project, "skills-lock.json"), []byte(npxLock), 0o644); err != nil {
		t.Fatal(err)
	}

	var out, errOut bytes.Buffer
	code := Main([]string{"adopt", "pdf", "-p", "-y", "--json"}, &out, &errOut)
	if code != ExitOK {
		t.Fatalf("exit = %d, stdout = %s, stderr = %s", code, out.String(), errOut.String())
	}
	if errOut.Len() != 0 {
		t.Errorf("stderr = %q", errOut.String())
	}
	var envelope struct {
		Version int    `json:"version"`
		Command string `json:"command"`
		Plan    []struct {
			Selector        string  `json:"selector"`
			Source          *string `json:"source"`
			Path            *string `json:"path"`
			ContentAction   *string `json:"contentAction"`
			OwnershipAction *string `json:"ownershipAction"`
		} `json:"plan"`
		Results []struct {
			Selector        string          `json:"selector"`
			Status          string          `json:"status"`
			OwnershipResult *string         `json:"ownershipResult"`
			Error           json.RawMessage `json:"error"`
		} `json:"results"`
		Errors  []json.RawMessage `json:"errors"`
		Summary struct {
			Adopted int `json:"adopted"`
			Skipped int `json:"skipped"`
			Failed  int `json:"failed"`
		} `json:"summary"`
	}
	if err := json.Unmarshal(out.Bytes(), &envelope); err != nil {
		t.Fatalf("invalid JSON envelope: %v\n%s", err, out.String())
	}
	if envelope.Version != 1 || envelope.Command != "adopt" || len(envelope.Errors) != 0 {
		t.Errorf("envelope = %+v", envelope)
	}
	if len(envelope.Plan) != 1 || envelope.Plan[0].Selector != "project:npx:pdf" ||
		envelope.Plan[0].ContentAction == nil || *envelope.Plan[0].ContentAction != "unchanged" ||
		envelope.Plan[0].OwnershipAction == nil || *envelope.Plan[0].OwnershipAction != "transfer" {
		t.Errorf("plan = %+v", envelope.Plan)
	}
	if len(envelope.Results) != 1 || envelope.Results[0].Status != "adopted" ||
		envelope.Results[0].OwnershipResult == nil || *envelope.Results[0].OwnershipResult != "transferred" ||
		envelope.Summary.Adopted != 1 || envelope.Summary.Failed != 0 {
		t.Errorf("results = %+v, summary = %+v", envelope.Results, envelope.Summary)
	}

	adopted, err := lockReadForTest(filepath.Join(project, "unpx-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	entry := adopted.Skills["pdf"]
	localHash, err := computeHash(canonical)
	if err != nil {
		t.Fatal(err)
	}
	if adopted.Version != 2 || entry.ComputedHash != localHash || entry.RemoteHash != localHash {
		t.Errorf("adopted entry = %+v, local hash = %q", entry, localHash)
	}
	if entry.ComputedHash == "incompatible-npx-hash" || entry.SkillPath != "skills/pdf/SKILL.md" {
		t.Errorf("source metadata changed: %+v", entry)
	}

	npx, err := os.ReadFile(filepath.Join(project, "skills-lock.json"))
	if err != nil {
		t.Fatal(err)
	}
	var raw struct {
		Skills map[string]struct {
			UnknownField map[string]bool `json:"unknownField"`
		} `json:"skills"`
		UnknownTopLevel map[string]bool `json:"unknownTopLevel"`
	}
	if err := json.Unmarshal(npx, &raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw.Skills["pdf"]; ok {
		t.Error("npx ownership remains")
	}
	if !raw.Skills["unrelated"].UnknownField["retained"] || !raw.UnknownTopLevel["retained"] {
		t.Errorf("unrelated npx data lost: %s", npx)
	}
}
