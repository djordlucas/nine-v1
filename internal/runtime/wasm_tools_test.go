package runtime

import (
	"context"
	"strings"
	"testing"

	"nine/internal/agent"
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
