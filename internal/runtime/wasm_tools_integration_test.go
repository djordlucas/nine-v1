package runtime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nine/internal/agent"
	"nine/internal/mcp"
	"nine/internal/memory/memtest"
	"nine/internal/plugin"
)

// End-to-end P0 test (adr/wasm-agent-tools.md §10): a generated tool compiles
// via the real go-toolset MCP plugin, lands in the hash-addressed store, runs
// in a real wasm-runner child, and is journaled. Skips when the gotoolset
// binary or the runner binary is not built (CI builds without them).
func TestWasmRunEndToEndCompileStoreRunJournal(t *testing.T) {
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	gotoolset := filepath.Join(repo, "gotoolset")
	runner := filepath.Join(repo, "dist", "nine-wasm-runner")
	if _, err := os.Stat(gotoolset); err != nil {
		t.Skip("gotoolset binary not built")
	}
	if _, err := os.Stat(runner); err != nil {
		t.Skip("nine-wasm-runner not built")
	}
	t.Setenv("NINE_WASM_RUNNER_BIN", runner)

	mgr := plugin.NewManager("")
	t.Cleanup(func() { mgr.StopAll() })
	if _, err := mgr.StartMCPServer(mcp.ServerSpec{Name: "go-toolset", Command: gotoolset}); err != nil {
		t.Fatalf("start go-toolset: %v", err)
	}

	st, err := memtest.Open(t)
	if err != nil {
		t.Fatal(err)
	}

	source := `package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
)

func main() {
	var in struct {
		N int ` + "`json:\"n\"`" + `
	}
	_ = json.Unmarshal([]byte(os.Getenv("NINE_TOOL_INPUT")), &in)
	f := 1
	for i := 2; i <= in.N; i++ {
		f *= i
	}
	// One tool→tool call over the NDJSON bridge: memory_get on a fixed key.
	call, _ := json.Marshal(map[string]any{"id": 1, "call": map[string]any{"name": "memory_get", "args": map[string]string{"key": "probe"}}})
	fmt.Println(string(call))
	var reply struct {
		OK     bool   ` + "`json:\"ok\"`" + `
		Result string ` + "`json:\"result\"`" + `
	}
	_ = json.NewDecoder(bufio.NewReader(os.Stdin)).Decode(&reply)
	fmt.Printf("factorial: %d; memory_get ok=%v result=%s\n", f, reply.OK, reply.Result)
}
`
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	// The full wasm_run deps stack, as the builder wires it.
	deps := wasmRunDeps(st, nil, goCompileViaToolset(mgr), 256, journalToolRun(st))
	var runErr error
	out, runErr := deps.Run(ctx, agent.WasmToolRun{
		Hash:    mustPush(t, ctx, deps, source),
		Input:   `{"n": 6}`,
		Caller:  "integration-test",
		Allowed: []string{"memory_get"},
		OnCall: func(c2 context.Context, call agent.WasmToolCall) (string, error) {
			if call.Name != "memory_get" {
				t.Errorf("unexpected tool call %q", call.Name)
			}
			return "bridged-ok", nil
		},
	})
	if runErr != nil {
		t.Fatalf("run: %v", runErr)
	}
	if !strings.Contains(out, "factorial: 720") || !strings.Contains(out, "bridged-ok") {
		t.Fatalf("output = %q, want factorial: 720 and bridged-ok", out)
	}

	// Journaled as tool_run with provenance.
	evs, err := st.SessionEventsByAgent("integration-test")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range evs {
		if e.Type == "tool_run" && strings.Contains(string(e.Payload), "tool:") {
			found = true
		}
	}
	if !found {
		t.Fatalf("no tool_run journal event: %+v", evs)
	}

	// Listed through the operator surface.
	list, err := st.ToolList()
	if err != nil || len(list) != 1 {
		t.Fatalf("ToolList = %+v err=%v", list, err)
	}
	if list[0].Runs != 1 {
		t.Fatalf("runs = %d, want 1", list[0].Runs)
	}
}

// ADR §10: a refused tool→tool call is journaled (tool_event/tool_call_refused),
// and a timeout kills only that run's runner child — later runs still work.
func TestWasmRunRefusedCallJournaledAndTimeoutIsolated(t *testing.T) {
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	gotoolset := filepath.Join(repo, "gotoolset")
	runner := filepath.Join(repo, "dist", "nine-wasm-runner")
	if _, err := os.Stat(gotoolset); err != nil {
		t.Skip("gotoolset binary not built")
	}
	if _, err := os.Stat(runner); err != nil {
		t.Skip("nine-wasm-runner not built")
	}
	t.Setenv("NINE_WASM_RUNNER_BIN", runner)

	mgr := plugin.NewManager("")
	t.Cleanup(func() { mgr.StopAll() })
	if _, err := mgr.StartMCPServer(mcp.ServerSpec{Name: "go-toolset", Command: gotoolset}); err != nil {
		t.Fatalf("start go-toolset: %v", err)
	}
	st, err := memtest.Open(t)
	if err != nil {
		t.Fatal(err)
	}
	deps := wasmRunDeps(st, nil, goCompileViaToolset(mgr), 256, journalToolRun(st))
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()

	// A tool that calls shell — outside the caller's allowlist — and one that sleeps.
	refusedSrc := `package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
)

func main() {
	call, _ := json.Marshal(map[string]any{"id": 1, "call": map[string]any{"name": "shell", "args": map[string]string{"cmd": "id"}}})
	fmt.Println(string(call))
	var reply struct {
		OK    bool   ` + "`json:\"ok\"`" + `
		Error string ` + "`json:\"error\"`" + `
	}
	_ = json.NewDecoder(bufio.NewReader(os.Stdin)).Decode(&reply)
	fmt.Printf("reply ok=%v err=%s\n", reply.OK, reply.Error)
}
`
	sleepSrc := `package main

import (
	"fmt"
	"time"
)

func main() {
	time.Sleep(30 * time.Second)
	fmt.Println("slept")
}
`
	hRefused := mustPush(t, ctx, deps, refusedSrc)
	hSleep := mustPush(t, ctx, deps, sleepSrc)

	// 1. Refused call: run reports the refusal, journal has tool_event.
	out, err := deps.Run(ctx, agent.WasmToolRun{
		Hash: hRefused, Caller: "refuse-test", Allowed: []string{"memory_get"},
		OnCall: func(c2 context.Context, call agent.WasmToolCall) (string, error) { return "should-not-happen", nil },
	})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !strings.Contains(out, "outside the caller's grants") {
		t.Fatalf("output = %q, want grant refusal", out)
	}
	evs, _ := st.SessionEventsByAgent("refuse-test")
	found := false
	for _, e := range evs {
		if e.Type == "tool_event" && strings.Contains(string(e.Payload), "tool_call_refused") {
			found = true
		}
	}
	if !found {
		t.Fatalf("no tool_call_refused journal event: %+v", evs)
	}

	// 2. Timeout: a 30s module under a 3s ctx fails, and a later run still works.
	sctx, scancel := context.WithTimeout(ctx, 3*time.Second)
	defer scancel()
	if _, err := deps.Run(sctx, agent.WasmToolRun{Hash: hSleep, Caller: "timeout-test", Allowed: []string{}}); err == nil {
		t.Fatal("sleeping module should have timed out")
	}
	out2, err := deps.Run(ctx, agent.WasmToolRun{Hash: hRefused, Caller: "timeout-test", Allowed: []string{"memory_get"},
		OnCall: func(c2 context.Context, call agent.WasmToolCall) (string, error) { return "x", nil }})
	if err != nil || !strings.Contains(out2, "reply ok=") {
		t.Fatalf("run after timeout failed: out=%q err=%v", out2, err)
	}
}

func mustPush(t *testing.T, ctx context.Context, deps agent.WasmRunDeps, source string) string {
	t.Helper()
	module, format, err := deps.Compile(ctx, source)
	if err != nil {
		t.Fatalf("compile via go-toolset: %v", err)
	}
	if len(module) == 0 || format == "" {
		t.Fatalf("compile returned empty module/format: %d %q", len(module), format)
	}
	hash, err := deps.Push(ctx, "integration-test", source, module, format)
	if err != nil {
		t.Fatalf("push: %v", err)
	}
	return hash
}
