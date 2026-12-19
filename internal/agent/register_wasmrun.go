package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"nine/internal/llm"
)

// WasmRunToolName is the MCP front through which agents generate and run their
// own tools as Wasm (adr/wasm-agent-tools.md §1): one uniform call path, every
// run going through the dispatcher.
const WasmRunToolName = "wasm_run"

// WasmToolCall is one tool→tool call a running Wasm tool makes through the
// dispatcher (adr/wasm-agent-tools.md §3, nine:runtime/tools bridged to the
// daemon). The caller's grants are applied per call, daemon-side.
type WasmToolCall struct {
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

// WasmToolRun describes one execution of a stored tool module.
type WasmToolRun struct {
	Hash      string // content hash of the module in tools:<hash>
	Input     string // JSON args passed to the tool's run
	Caller    string // agent/session id whose grants apply
	Allowed   []string
	OnCall    func(ctx context.Context, call WasmToolCall) (string, error) // authorized dispatch
	// Check reports whether a capability kind (network/fs/store/llm/journal/hitl)
	// is granted to the caller right now; nil means all granted.
	Check     func(kind string) bool
	OnJournal func(payload any) // host-boundary journal hook
}

// WasmRunDeps are the seams wasm_run needs. Nil compile means source→module
// compilation is unavailable (hash-only runs still work).
type WasmRunDeps struct {
	// Compile turns Go source into a Wasm module (toolchain MCP plugin).
	Compile func(ctx context.Context, source string) (wasm []byte, format string, err error)
	// Push stores module+source under their hash (tools:/toolsrc: namespaces).
	Push func(ctx context.Context, author, source string, module []byte, format string) (hash string, err error)
	// Pull returns the verified module for a hash.
	Pull func(ctx context.Context, hash string) (module []byte, format string, err error)
	// Run executes a stored tool in the wasm-runner, bridging tool→tool calls
	// through OnCall, and returns the tool's output.
	Run func(ctx context.Context, run WasmToolRun) (output string, err error)
}

var wasmRunToolDef = llm.ToolDef{
	Name:        "wasm_run",
	DisplayName: "Wasm Run",
	Description: "Generate and run your own tool as a Wasm module: pass Go source to compile it via the toolchain, push it to the shared tools store, and run it sandboxed in the wasm-runner — or pass the hash of a stored tool to run it. Tool→tool calls go through the dispatcher with your grants. Every run is journaled. Granted only to roles that list wasm_run.",
	InputSchema: json.RawMessage(`{"type":"object","properties":{"source":{"type":"string","description":"Go source of the tool (package main). Compiled, hashed, stored, then run."},{"hash":{"type":"string","description":"sha256 hex of an already-stored tool to run."},{"input":{"type":"string","description":"JSON string passed to the tool as its run input."}},{"timeout_seconds":{"type":"integer","description":"Wall-clock cap for compile+run (default 60)."}}}`),
}

// shortHash renders a hash for logs/messages without panicking on short input.
func shortHash(h string) string {
	if len(h) <= 12 {
		return h
	}
	return h[:12]
}

// WasmRunToolDef returns the wasm_run tool definition for role-gated advertisement.
func WasmRunToolDef() llm.ToolDef { return wasmRunToolDef }

// RegisterWasmRun registers the wasm_run front (adr/wasm-agent-tools.md P0). A
// nil deps field means that path refuses at call time rather than running
// unconfigured. Registration is the gate: only roles that grant wasm_run get
// the handler.
func RegisterWasmRun(d *Dispatcher, deps WasmRunDeps, callerOf func(ctx context.Context) (callerID string, allowed []string)) {
	d.handlers[WasmRunToolName] = func(ctx context.Context, args json.RawMessage) (string, error) {
		if deps.Push == nil || deps.Pull == nil || deps.Run == nil {
			return "", fmt.Errorf("wasm_run is not available: tool store or wasm-runner not configured")
		}
		var in struct {
			Source         string `json:"source"`
			Hash           string `json:"hash"`
			Input          string `json:"input"`
			TimeoutSeconds int    `json:"timeout_seconds"`
		}
		if err := json.Unmarshal(args, &in); err != nil {
			return "", fmt.Errorf("bad wasm_run args: %w", err)
		}
		if in.Source == "" && in.Hash == "" {
			return "", fmt.Errorf("wasm_run: pass source (to compile, push and run) or hash (to run a stored tool)")
		}
		if in.TimeoutSeconds <= 0 {
			in.TimeoutSeconds = 60
		}
		cctx, cancel := context.WithTimeout(ctx, time.Duration(in.TimeoutSeconds)*time.Second)
		defer cancel()

		hash := in.Hash
		if in.Source != "" {
			if deps.Compile == nil {
				return "", fmt.Errorf("wasm_run: no toolchain configured, cannot compile source (add the go-toolset MCP server)")
			}
			module, format, err := deps.Compile(cctx, in.Source)
			if err != nil {
				return "", fmt.Errorf("compile: %w", err)
			}
			caller := ""
			if callerOf != nil {
				caller, _ = callerOf(cctx)
			}
			h, err := deps.Push(cctx, caller, in.Source, module, format)
			if err != nil {
				return "", fmt.Errorf("push: %w", err)
			}
			hash = h
		}
		module, format, err := deps.Pull(cctx, hash)
		if err != nil {
			return "", fmt.Errorf("pull tools:%s: %w", shortHash(hash), err)
		}
		caller, allowed := "", []string(nil)
		if callerOf != nil {
			caller, allowed = callerOf(cctx)
		}
		out, err := deps.Run(cctx, WasmToolRun{
			Hash:    hash,
			Input:   in.Input,
			Caller:  caller,
			Allowed: allowed,
			OnCall: func(cctx2 context.Context, call WasmToolCall) (string, error) {
				res, derr := d.Dispatch(cctx2, call.Name, call.Args)
				if derr != nil {
					return "", derr
				}
				return res.Output, nil
			},
		})
		if err != nil {
			return "", fmt.Errorf("wasm tool %s: %w", shortHash(hash), err)
		}
		_ = module
		_ = format
		const maxOut = 8000
		if len(out) > maxOut {
			out = out[:maxOut] + fmt.Sprintf("\n… [truncated %d bytes]", len(out)-maxOut)
		}
		return fmt.Sprintf("tool %s ran.\n%s", shortHash(hash), out), nil
	}
}
