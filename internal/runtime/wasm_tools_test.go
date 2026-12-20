package runtime

import (
	"context"
	"strings"
	"testing"

	"nine/internal/agent"
	"nine/internal/memory"
	"nine/internal/memory/memtest"
)

func TestAllowedCall(t *testing.T) {
	allow := []string{"read_file", "gap_report"}
	if !allowedCall(allow, "read_file") {
		t.Fatal("read_file should be allowed")
	}
	if allowedCall(allow, "shell") {
		t.Fatal("shell must be refused")
	}
	if !allowedCall([]string{"*"}, "anything") {
		t.Fatal("wildcard should allow")
	}
}

func TestRunWasmToolRevokedRefused(t *testing.T) {
	st, err := memtest.Open(t)
	if err != nil {
		t.Fatal(err)
	}
	hash, err := st.ToolPush("s", "src", []byte("module"), "wasip1")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ToolRevoke(hash); err != nil {
		t.Fatal(err)
	}
	_, err = runWasmTool(context.Background(), st, agent.WasmToolRun{Hash: hash, Caller: "s"}, 0)
	if err == nil || !strings.Contains(err.Error(), "revoked") {
		t.Fatalf("expected revoked refusal, got %v", err)
	}
}

func TestJournalToolRunAppends(t *testing.T) {
	st, err := memtest.Open(t)
	if err != nil {
		t.Fatal(err)
	}
	journalToolRun(st)("session-7", "tool_run", map[string]any{"hash": "abc", "ok": true})
	evs, err := st.SessionEventsByAgent("session-7")
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 1 || evs[0].Type != "tool_run" || !strings.Contains(string(evs[0].Payload), "abc") {
		t.Fatalf("events = %+v", evs)
	}
}

func TestCallGranted(t *testing.T) {
	run := agent.WasmToolRun{Allowed: []string{"read_file", "llm_complete"}, Check: func(kind string) bool { return kind == "llm" }}
	if !callGranted(run, "read_file") {
		t.Fatal("allowlisted plain call should pass")
	}
	if !callGranted(run, "llm_complete") {
		t.Fatal("llm_complete should pass with llm grant")
	}
	run.Check = func(kind string) bool { return false }
	if callGranted(run, "llm_complete") {
		t.Fatal("llm_complete must fail without the llm grant")
	}
	if callGranted(run, "shell") {
		t.Fatal("non-allowlisted call must fail")
	}
}

func TestGrantCheckerLiveRows(t *testing.T) {
	st, err := memtest.Open(t)
	if err != nil {
		t.Fatal(err)
	}
	caps := NewCapabilityService(st)
	check := grantChecker(caps)
	if check("network") {
		t.Fatal("network must be off by default")
	}
	// An approved grant row takes effect live, no restart (adr/wasm-agent-tools.md §5).
	if err := st.CapabilityGrantsReconcile([]memory.CapabilityGrant{{ID: "g1", Source: "approved", Capability: "network", Params: `{"mode":"proxy"}`}}); err != nil {
		t.Fatal(err)
	}
	if !check("network") {
		t.Fatal("network must be granted after the row lands")
	}
}

// The runner child must never see daemon secrets: modules inherit the
// runner's env, so the env is an allowlist, not a denylist.
func TestSanitizedRunnerEnvDropsSecrets(t *testing.T) {
	t.Setenv("NINE_LLM_API_KEY", "sk-secret")
	t.Setenv("NINE_API_AUTH_TOKEN", "tok-secret")
	t.Setenv("PATH", "/usr/bin")
	t.Setenv("NINE_TOOL_INPUT", `{"n":1}`)
	env := sanitizedRunnerEnv(map[string]string{"NINE_TOOL_INPUT": `{"n":2}`})
	joined := strings.Join(env, "\n")
	if strings.Contains(joined, "sk-secret") || strings.Contains(joined, "tok-secret") {
		t.Fatalf("secrets leaked into runner env: %v", env)
	}
	if !strings.Contains(joined, "NINE_TOOL_INPUT="+`{"n":2}`) {
		t.Fatalf("extra NINE_TOOL_INPUT should win: %v", env)
	}
	if !strings.Contains(joined, "PATH=/usr/bin") {
		t.Fatalf("PATH should pass through: %v", env)
	}
}
