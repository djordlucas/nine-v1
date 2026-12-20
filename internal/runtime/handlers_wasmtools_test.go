package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"nine/internal/memory"
	"nine/internal/memory/memtest"
	"nine/internal/protocol"
)

// handleWasmToolsReply runs one wasm_tools op against a daemon backed by a test
// store and returns the decoded reply text (or the error text).
func handleWasmToolsReply(t *testing.T, d *Daemon, r protocol.WasmToolsReq) (string, bool) {
	t.Helper()
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	d.handleWasmTools(context.Background(), enc, r)
	var msg protocol.Msg
	if err := json.NewDecoder(&buf).Decode(&msg); err != nil {
		t.Fatalf("decode reply: %v", err)
	}
	if msg.Type == protocol.TypeError {
		return msg.Text, false
	}
	if msg.Type != protocol.TypeWasmTools {
		t.Fatalf("reply type = %q", msg.Type)
	}
	return msg.Text, true
}

func TestHandleWasmToolsListGetSourceRevoke(t *testing.T) {
	st, err := memtest.Open(t)
	if err != nil {
		t.Fatal(err)
	}
	d := &Daemon{}
	d.ConfigureMemory(st)

	// Empty list first.
	text, ok := handleWasmToolsReply(t, d, protocol.WasmToolsReq{Op: "list"})
	if !ok {
		t.Fatalf("list failed: %s", text)
	}
	var listReply struct {
		Tools []memory.ToolMeta `json:"tools"`
	}
	if err := json.Unmarshal([]byte(text), &listReply); err != nil {
		t.Fatal(err)
	}
	if len(listReply.Tools) != 0 {
		t.Fatalf("expected empty list, got %+v", listReply.Tools)
	}

	hash, err := st.ToolPush("session-1", "package main", []byte("module-bytes"), "wasip1")
	if err != nil {
		t.Fatal(err)
	}

	text, ok = handleWasmToolsReply(t, d, protocol.WasmToolsReq{Op: "list"})
	if !ok {
		t.Fatalf("list failed: %s", text)
	}
	if err := json.Unmarshal([]byte(text), &listReply); err != nil {
		t.Fatal(err)
	}
	if len(listReply.Tools) != 1 || listReply.Tools[0].Hash != hash {
		t.Fatalf("list = %+v", listReply.Tools)
	}

	text, ok = handleWasmToolsReply(t, d, protocol.WasmToolsReq{Op: "get", Hash: hash})
	if !ok {
		t.Fatalf("get failed: %s", text)
	}
	var meta memory.ToolMeta
	if err := json.Unmarshal([]byte(text), &meta); err != nil {
		t.Fatal(err)
	}
	if meta.Hash != hash || meta.Author != "session-1" || meta.Size != len("module-bytes") {
		t.Fatalf("meta = %+v", meta)
	}

	text, ok = handleWasmToolsReply(t, d, protocol.WasmToolsReq{Op: "source", Hash: hash})
	if !ok || !strings.Contains(text, "package main") {
		t.Fatalf("source = %q ok=%v", text, ok)
	}

	// Unknown hash is an error.
	if _, ok := handleWasmToolsReply(t, d, protocol.WasmToolsReq{Op: "get", Hash: "deadbeef"}); ok {
		t.Fatal("get of unknown hash should fail")
	}

	// Revoke tombstones and journals.
	text, ok = handleWasmToolsReply(t, d, protocol.WasmToolsReq{Op: "revoke", Hash: hash})
	if !ok || !strings.Contains(text, `"revoked":true`) {
		t.Fatalf("revoke = %q ok=%v", text, ok)
	}
	meta, _, err = st.ToolMetaGet(hash)
	if err != nil || !meta.Revoked {
		t.Fatalf("meta after revoke = %+v err=%v", meta, err)
	}
	evs, err := st.SessionEventsByAgent("operator")
	if err != nil || len(evs) != 1 || evs[0].Type != "tool_revoke" {
		t.Fatalf("journal events = %+v err=%v", evs, err)
	}

	// Unknown op is an error.
	if _, ok := handleWasmToolsReply(t, d, protocol.WasmToolsReq{Op: "explode"}); ok {
		t.Fatal("unknown op should fail")
	}
}

func TestHandleWasmToolsRunRequiresCoreDispatcher(t *testing.T) {
	st, err := memtest.Open(t)
	if err != nil {
		t.Fatal(err)
	}
	d := &Daemon{}
	d.ConfigureMemory(st)
	hash, err := st.ToolPush("s", "src", []byte("m"), "wasip1")
	if err != nil {
		t.Fatal(err)
	}
	text, ok := handleWasmToolsReply(t, d, protocol.WasmToolsReq{Op: "run", Hash: hash, Input: "{}"})
	if ok || !strings.Contains(text, "no core dispatcher") {
		t.Fatalf("run without core dispatcher = %q ok=%v", text, ok)
	}
}
