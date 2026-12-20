package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestWasmRunSourceFlow(t *testing.T) {
	d := New()
	var pushedSource, pushedFormat string
	var ranHash, ranInput, ranCaller string
	var ranAllowed []string
	deps := WasmRunDeps{
		Compile: func(ctx context.Context, source string) ([]byte, string, error) {
			return []byte("wasm-bytes-for:" + source), "wasip1", nil
		},
		Push: func(ctx context.Context, author, source string, module []byte, format string) (string, error) {
			pushedSource, pushedFormat = source, format
			return "abc123hash", nil
		},
		Pull: func(ctx context.Context, hash string) ([]byte, string, error) {
			if hash != "abc123hash" {
				t.Fatalf("pull hash = %q", hash)
			}
			return []byte("module"), "wasip1", nil
		},
		Run: func(ctx context.Context, run WasmToolRun) (string, error) {
			ranHash, ranInput, ranCaller, ranAllowed = run.Hash, run.Input, run.Caller, run.Allowed
			return "tool output", nil
		},
	}
	RegisterWasmRun(d, deps, func(ctx context.Context) (string, []string) {
		return "session-9", []string{"read_file", "gap_report"}
	})
	args, _ := json.Marshal(map[string]any{"source": "package main", "input": `{"x":1}`})
	out, err := d.Dispatch(context.Background(), "wasm_run", args)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.Output, "tool output") || !strings.Contains(out.Output, "abc123hash") {
		t.Fatalf("out = %q", out.Output)
	}
	if pushedSource != "package main" || pushedFormat != "wasip1" {
		t.Fatalf("push got %q %q", pushedSource, pushedFormat)
	}
	if ranHash != "abc123hash" || ranInput != `{"x":1}` || ranCaller != "session-9" || len(ranAllowed) != 2 {
		t.Fatalf("run hash=%q input=%q caller=%q allowed=%v", ranHash, ranInput, ranCaller, ranAllowed)
	}
}

func TestWasmRunHashFlowAndRefusals(t *testing.T) {
	d := New()
	deps := WasmRunDeps{
		Push: func(ctx context.Context, author, source string, module []byte, format string) (string, error) {
			return "h", nil
		},
		Pull: func(ctx context.Context, hash string) ([]byte, string, error) {
			if hash == "deadbeef" {
				return nil, "", context.DeadlineExceeded
			}
			return []byte("m"), "wasip1", nil
		},
		Run: func(ctx context.Context, run WasmToolRun) (string, error) {
			return "ok", nil
		},
	}
	RegisterWasmRun(d, deps, nil)
	// No source and no hash: refusal.
	if _, err := d.Dispatch(context.Background(), "wasm_run", json.RawMessage(`{}`)); err == nil {
		t.Fatalf("expected refusal without source/hash")
	}
	// Hash flow works.
	out, err := d.Dispatch(context.Background(), "wasm_run", json.RawMessage(`{"hash":"cafe"}`))
	if err != nil || !strings.Contains(out.Output, "ok") {
		t.Fatalf("hash flow: %q %v", out.Output, err)
	}
	// Pull failure surfaces.
	if _, err := d.Dispatch(context.Background(), "wasm_run", json.RawMessage(`{"hash":"deadbeef"}`)); err == nil {
		t.Fatalf("expected pull error")
	}
	// Source without a compile seam refuses.
	d2 := New()
	RegisterWasmRun(d2, WasmRunDeps{Push: deps.Push, Pull: deps.Pull, Run: deps.Run}, nil)
	if _, err := d2.Dispatch(context.Background(), "wasm_run", json.RawMessage(`{"source":"x"}`)); err == nil {
		t.Fatalf("expected no-toolchain refusal")
	}
}

func TestWasmRunUnavailable(t *testing.T) {
	d := New()
	RegisterWasmRun(d, WasmRunDeps{}, nil)
	if _, err := d.Dispatch(context.Background(), "wasm_run", json.RawMessage(`{"hash":"x"}`)); err == nil {
		t.Fatalf("expected unavailable refusal")
	}
}
