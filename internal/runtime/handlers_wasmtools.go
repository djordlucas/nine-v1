package runtime

import (
	"context"
	"encoding/json"
	"fmt"

	"nine/internal/agent"
	"nine/internal/memory"
	"nine/internal/protocol"
)

// Operator surface for agent-generated Wasm tools (adr/wasm-agent-tools.md §6):
// one wasm_tools verb with ops list|get|source|run|revoke over the
// hash-addressed tools:/toolsrc:/toolmeta: store. run is a sandboxed test
// invocation in a per-call wasm-runner child whose tool→tool calls go through
// the core dispatcher pruned to a safe read-only set.

// wasmToolSandbox is the allowlist for the operator's "Run test" path: read-only
// core tools only, no llm/journal/hitl/network kinds.
var wasmToolSandbox = []string{
	"read_file", "list_files", "tool_list", "doc_read", "doc_search", "memory_get", "gap_report",
}

// toolStore resolves the concrete *memory.Store behind the daemon's query
// backend (per-agent router or direct), nil when there is none.
func (d *Daemon) toolStore() *memory.Store {
	if s, ok := d.store.(*memory.Store); ok {
		return s
	}
	return d.registry
}

func (d *Daemon) handleWasmTools(ctx context.Context, enc *json.Encoder, r protocol.WasmToolsReq) {
	reply := func(v any) {
		b, err := json.Marshal(v)
		if err != nil {
			enc.Encode(protocol.NewErrorMsg(err.Error())) //nolint:errcheck
			return
		}
		enc.Encode(protocol.NewTextMsg(protocol.TypeWasmTools, string(b))) //nolint:errcheck
	}
	fail := func(err error) {
		enc.Encode(protocol.NewErrorMsg(err.Error())) //nolint:errcheck
	}
	store := d.toolStore()
	if store == nil {
		fail(fmt.Errorf("no tool store configured"))
		return
	}
	switch r.Op {
	case "list":
		list, err := store.ToolList()
		if err != nil {
			fail(err)
			return
		}
		reply(map[string]any{"tools": list})
	case "get":
		meta, ok, err := store.ToolMetaGet(r.Hash)
		if err != nil {
			fail(err)
			return
		}
		if !ok {
			fail(fmt.Errorf("no tool tools:%s", r.Hash))
			return
		}
		reply(meta)
	case "source":
		src, err := store.ToolSource(r.Hash)
		if err != nil {
			fail(err)
			return
		}
		reply(map[string]string{"hash": r.Hash, "source": src})
	case "revoke":
		if err := store.ToolRevoke(r.Hash); err != nil {
			fail(err)
			return
		}
		journalToolRun(store)("operator", "tool_revoke", map[string]any{"hash": r.Hash})
		reply(map[string]any{"hash": r.Hash, "revoked": true})
	case "run":
		out, err := d.runStoredToolSandboxed(ctx, store, r.Hash, r.Input)
		if err != nil {
			fail(err)
			return
		}
		// The model-facing path spills over-cap output via the dispatcher
		// (adr/tool-output-spill.md); the operator JSON reply is capped inline
		// so one chatty tool cannot balloon the response.
		const maxRunReply = 64 * 1024
		truncated := false
		if len(out) > maxRunReply {
			out = out[:maxRunReply]
			truncated = true
		}
		reply(map[string]any{"hash": r.Hash, "output": out, "truncated": truncated})
	default:
		fail(fmt.Errorf("unknown wasm_tools op %q", r.Op))
	}
}

// runStoredToolSandboxed runs a stored tool once for the operator's "Run test"
// (adr/wasm-agent-tools.md §6): a per-call runner child, tool→tool calls through
// the core dispatcher, allowlisted to the read-only sandbox set and gated by the
// live capability grants, journaled as tool_run.
func (d *Daemon) runStoredToolSandboxed(ctx context.Context, store *memory.Store, hash, input string) (string, error) {
	if d.core == nil {
		return "", fmt.Errorf("no core dispatcher bound for tool calls")
	}
	deps := wasmRunDeps(store, d.grants, nil, d.wasmToolMaxMemoryMB, journalToolRun(store))
	allowed := append([]string(nil), wasmToolSandbox...)
	return deps.Run(ctx, agent.WasmToolRun{
		Hash:    hash,
		Input:   input,
		Caller:  "operator",
		Allowed: allowed,
		OnCall: func(c2 context.Context, call agent.WasmToolCall) (string, error) {
			if !d.core.Has(call.Name) {
				return "", fmt.Errorf("tool %q is outside the sandbox set", call.Name)
			}
			res, derr := d.core.Dispatch(c2, call.Name, call.Args)
			if derr != nil {
				return "", derr
			}
			return res.Output, nil
		},
	})
}
