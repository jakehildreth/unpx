package agents

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestGeneratorSupportsAgentSpecs runs the generator against upstream's
// declarative AGENT_SPECS format and checks the paths used at runtime.
func TestGeneratorSupportsAgentSpecs(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "gen", "upstream"), 0o755); err != nil {
		t.Fatal(err)
	}
	generator, err := os.ReadFile(filepath.Join("..", "..", "gen", "gen_agents.go"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "gen", "gen_agents.go"), generator, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "gen", "upstream", "PIN"), []byte("test-pin\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	source := `const AGENT_SPECS: Record<AgentType, AgentSpec> = {
  'home-agent': {
    displayName: 'Home Agent',
    skillsDir: '.agents/skills',
    globalSkillsDir: '.agents/skills',
    legacySkillsDirs: ['.legacy/skills', '.home/skills'],
    detect: '.home-agent',
  },
  'env-agent': {
    displayName: 'Env Agent',
    skillsDir: '.env/skills',
    globalSkillsDir: ({ home }) => join(envHome('TEST_HOME', '.test-home', home), 'skills'),
    detect: ({ home }) => existsSync(envHome('TEST_HOME', '.test-home', home)),
  },
};

export const agents = new Proxy({});
`
	if err := os.WriteFile(filepath.Join(root, "gen", "upstream", "agents.ts"), []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("go", "run", "gen/gen_agents.go")
	cmd.Dir = root
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("generator failed: %v\n%s", err, output)
	}
	if !strings.Contains(string(output), "(2 agents + omp,") {
		t.Errorf("generator did not emit both specs: %s", output)
	}
	generated, err := os.ReadFile(filepath.Join(root, "internal", "agents", "table.go"))
	if err != nil {
		t.Fatal(err)
	}
	normalized := strings.Join(strings.Fields(string(generated)), " ")
	for _, want := range []string{
		`Name: "home-agent"`,
		`GlobalSkillsDir: "{home}/.agents/skills"`,
		`Paths: []string{"{home}/.home-agent"}`,
		`GlobalSkillsDir: "{env:TEST_HOME|.test-home}/skills"`,
		`Paths: []string{"{env:TEST_HOME|.test-home}"}`,
		`".home/skills",`,
		`".legacy/skills",`,
	} {
		if !strings.Contains(normalized, want) {
			t.Errorf("generated table does not contain %q", want)
		}
	}
}
