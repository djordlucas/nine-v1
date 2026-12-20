package runtime

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"nine/internal/agent"
	"nine/internal/memory"
)

// Agent-generated Wasm tools (adr/wasm-agent-tools.md): the wasm_run front's
// runtime half — push/pull in the store, run in a per-call wasm-runner child,
// tool→tool calls bridged back to the dispatcher with the caller's grants,
// every run journaled as tool_run with provenance.

// wasmRunDeps builds the wasm_run seams (adr/wasm-agent-tools.md P0): compile
// via the go-toolset MCP plugin, push/pull in tools:/toolsrc:, run in the
// runner. journal appends the tool_run provenance event.
func wasmRunDeps(store *memory.Store, caps *CapabilityService, compile agent.GoCompileFn, maxMemoryMB int64, journal func(agentID, typ string, payload any)) agent.WasmRunDeps {
	return agent.WasmRunDeps{
		Compile: compile,
		Push: func(ctx context.Context, author, source string, module []byte, format string) (string, error) {
			return store.ToolPush(author, source, module, format)
		},
		Pull: func(ctx context.Context, hash string) ([]byte, string, error) {
			module, err := store.ToolPull(hash)
			if err != nil {
				return nil, "", err
			}
			meta, _, err := store.ToolMetaGet(hash)
			if err != nil {
				return nil, "", err
			}
			return module, meta.Format, nil
		},
		Run: func(ctx context.Context, run agent.WasmToolRun) (string, error) {
			if run.Check == nil && caps != nil {
				run.Check = grantChecker(caps)
			}
			run.OnJournal = func(payload any) {
				if journal != nil {
					journal(run.Caller, "tool_event", payload)
				}
			}
			out, err := runWasmTool(ctx, store, run, maxMemoryMB)
			if journal != nil {
				journal(run.Caller, "tool_run", map[string]any{
					"provenance": "tool:" + run.Hash + "#run",
					"hash":       run.Hash,
					"caller":     run.Caller,
					"grants":     run.Allowed,
					"ok":         err == nil,
					"error":      fmt.Sprint(err),
				})
			}
			if err == nil {
				store.ToolRecordRun(run.Hash)
			}
			return out, err
		},
	}
}

// toolCallReq is one NDJSON line a tool module sends on the bridged socket:
// a tool→tool call. Anything else the module prints is its output.
type toolCallReq struct {
	ID   int               `json:"id"`
	Call agent.WasmToolCall `json:"call"`
}

type toolCallReply struct {
	ID     int    `json:"id"`
	OK     bool   `json:"ok"`
	Result string `json:"result,omitempty"`
	Error  string `json:"error,omitempty"`
}

// runWasmTool runs a stored tool module once in a per-call wasm-runner child
// (--socket --tool mode) and bridges the module's NDJSON tool calls back to
// the daemon, each authorized against the caller's grants before dispatch.
// The runner has no preopened dirs and no network, so fs/network gates are
// structural (adr/wasm-agent-tools.md §2); the timeout kills only this
// runner child, never the daemon.
func runWasmTool(ctx context.Context, store *memory.Store, run agent.WasmToolRun, maxMemoryMB int64) (string, error) {
	// Verify the module (and tombstone) before touching the runner.
	module, err := store.ToolPull(run.Hash)
	if err != nil {
		return "", err
	}
	runnerBin, cleanup, err := resolveRunnerBin()
	if err != nil {
		return "", err
	}
	defer cleanup()

	dir, err := os.MkdirTemp("", "nine-wasmtool-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	sockPath := filepath.Join(dir, "tool.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return "", err
	}
	defer ln.Close()

	// Cap the tool input: it rides the handshake and the env, both of which
	// should stay small.
	const maxToolInput = 1 << 20
	if len(run.Input) > maxToolInput {
		return "", fmt.Errorf("tool input too large: %d bytes (cap %d)", len(run.Input), maxToolInput)
	}
	hs, _ := json.Marshal(map[string]any{
		"module_b64":    base64.StdEncoding.EncodeToString(module),
		"format":        "wasip1",
		"max_memory_mb": maxMemoryMB,
		"tool_input":    run.Input,
	})
	cmd := exec.CommandContext(ctx, runnerBin, "--socket", sockPath, "--tool") //nolint:gosec // Nine-resolved runner binary
	cmd.Stdin = newLineReader(append(hs, '\n'))
	cmd.Env = sanitizedRunnerEnv(map[string]string{"NINE_TOOL_INPUT": run.Input})
	stderr := &strings.Builder{}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("spawn wasm-runner: %w", err)
	}

	conn, err := ln.Accept()
	if err != nil {
		_ = cmd.Process.Kill()
		return "", fmt.Errorf("accept tool bridge: %w", err)
	}
	defer conn.Close()

	var out strings.Builder
	enc := json.NewEncoder(conn)
	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 1024*1024), 4*1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		var req toolCallReq
		if err := json.Unmarshal(line, &req); err != nil || req.Call.Name == "" {
			// Plain output line from the module.
			out.Write(line)
			out.WriteByte('\n')
			continue
		}
		reply := toolCallReply{ID: req.ID}
		if !callGranted(run, req.Call.Name) {
			reply.Error = fmt.Sprintf("call %q is outside the caller's grants", req.Call.Name)
			slog.Warn("wasm tool call refused", "tool", shortToolHash(run.Hash), "call", req.Call.Name, "caller", run.Caller)
			// ADR §10: a refused call is journaled, not just logged.
			if run.OnJournal != nil {
				run.OnJournal(map[string]any{
					"type": "tool_call_refused", "tool": run.Hash, "call": req.Call.Name, "caller": run.Caller,
				})
			}
		} else if run.OnCall == nil {
			reply.Error = "no dispatcher bound for tool calls"
		} else {
			res, derr := run.OnCall(ctx, req.Call)
			if derr != nil {
				reply.Error = derr.Error()
			} else {
				reply.OK = true
				reply.Result = res
			}
		}
		if err := enc.Encode(reply); err != nil {
			break
		}
	}
	waitErr := cmd.Wait()
	if ctx.Err() != nil {
		return out.String(), ctx.Err()
	}
	if waitErr != nil {
		return out.String(), fmt.Errorf("wasm-runner: %v: %s", waitErr, strings.TrimSpace(stderr.String()))
	}
	return out.String(), nil
}

// runnerEnvAllowlist is what a wasm-runner child may see of the daemon's
// environment. The runner speaks the daemon over a socket passed by flag, so
// it needs almost nothing — and since modules inherit the runner's env (WASI
// has no other channel), anything here is readable by untrusted model-written
// code. Secrets (NINE_LLM_API_KEY, NINE_API_AUTH_TOKEN, …) must never be in
// this list; an allowlist, not a denylist, so a new secret env var is safe by
// default.
var runnerEnvAllowlist = []string{
	"PATH", "HOME", "TMPDIR", "LANG", "LC_ALL", "LC_CTYPE", "TZ",
	"NINE_TOOL_INPUT",
}

// sanitizedRunnerEnv builds the runner child's environment: the allowlisted
// vars from the daemon's env plus any extras (e.g. NINE_TOOL_INPUT for a tool
// run). Everything else — credentials above all — is dropped.
func sanitizedRunnerEnv(extras map[string]string) []string {
	out := make([]string, 0, len(runnerEnvAllowlist)+len(extras))
	seen := map[string]bool{}
	// Extras first so they win over the inherited value (NINE_TOOL_INPUT).
	for k, v := range extras {
		out = append(out, k+"="+v)
		seen[k] = true
	}
	for _, k := range runnerEnvAllowlist {
		if !seen[k] {
			if v, ok := os.LookupEnv(k); ok {
				out = append(out, k+"="+v)
			}
		}
	}
	return out
}

// shortToolHash renders a hash for logs without panicking on short input.
func shortToolHash(h string) string {
	if len(h) <= 12 {
		return h
	}
	return h[:12]
}

// allowedCall reports whether a tool→tool call is within the caller's grants:
// the call must be on the caller's allowlist.
func allowedCall(allowed []string, name string) bool {
	for _, a := range allowed {
		if a == name || a == "*" {
			return true
		}
	}
	return false
}

// toolCallCapability maps a tool name to the capability kind a wasm tool needs
// granted to make that call (adr/wasm-agent-tools.md §5). Empty means no
// capability gate beyond the allowlist.
func toolCallCapability(name string) string {
	switch {
	case name == "llm_complete":
		return "llm"
	case strings.HasPrefix(name, "journal"):
		return "journal"
	case name == "ask_human":
		return "hitl"
	case name == "shell" || strings.HasPrefix(name, "net_") || strings.HasPrefix(name, "http"):
		return "network"
	}
	return ""
}

// callGranted applies both gates: the caller's allowlist, then the live grant
// rows (per-call, daemon-side — adr/wasm-agent-tools.md §5 step 4).
func callGranted(run agent.WasmToolRun, name string) bool {
	if !allowedCall(run.Allowed, name) {
		return false
	}
	kind := toolCallCapability(name)
	if kind == "" {
		return true
	}
	if run.Check == nil {
		return true
	}
	return run.Check(kind)
}

// grantChecker reports whether a capability kind is granted right now, from
// the live grant rows (adr/capability-grants.md); an approved grant takes
// effect on the running daemon with no restart.
func grantChecker(caps *CapabilityService) func(kind string) bool {
	return func(kind string) bool {
		st, err := caps.State()
		if err != nil {
			return false
		}
		for _, g := range st.Grants {
			if g.Capability == kind {
				return true // revoked rows are deleted, so presence means in force
			}
		}
		return false
	}
}

// journalToolRun appends a tool_run event to the caller's session journal.
func journalToolRun(store *memory.Store) func(agentID, typ string, payload any) {
	return func(agentID, typ string, payload any) {
		if agentID == "" {
			agentID = "wasm-tools"
		}
		b, err := json.Marshal(payload)
		if err != nil {
			return
		}
		_ = store.SessionEventsAppend([]memory.SessionEvent{{
			AgentID: agentID,
			Type:    typ,
			Payload: b,
		}})
	}
}

