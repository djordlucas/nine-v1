# Design note — Agent-generated Wasm tools, capability-gated

**Status:** **Proposed** (2026-12-18) · **Related:** `adr/wasm-agents.md`,
`adr/modular_nine.md`, `adr/capability-grants.md`, `adr/orchestrator-board.md`,
`spec/contracts/dispatcher.md`, `cmd/agentwasm/wit/agent.wit` · **Amends:**
`adr/wasm-agents.md` — adds a tool tier to the Wasm model; the hard rule (the
daemon never links a Wasm runtime) is unchanged

The daemon stays **single-node**: one process, one SQLite store, the single
policy point — no Raft, no multi-instance control plane, no storage decoupling
(those live in the dropped `adr/runtime-platform.md` draft). Agents already run
as Wasm modules in a wasm-runner child (`adr/wasm-agents.md`). This note adds the
missing piece: **models can generate and run their own tools as Wasm**, safely,
because tool code is untrusted. Tools are fronted by an MCP tool (`wasm_run`)
so agents have one uniform call path — everything goes through the dispatcher —
and a Wasm tool can call **other MCP tools and built-ins** through the same
dispatcher, with the caller's grants applied.

**Recommendation:** keep the daemon single-node; run each agent in its own
wasm-runner process for fault isolation; run agent-generated tools as Wasm
instances under per-call capability gates, fronted by `wasm_run`.

---

## 1. Decision

Invariants (all inherited, none bent):

1. The daemon never links a Wasm runtime — every instance lives in a runner child.
2. The daemon is the single policy point: grants and the authorizer are applied
   daemon-side on every capability call; a world import is a grant of *access*,
   not of *permission*.
3. Tool code is untrusted: it runs only as a Wasm instance with a granted world.

Non-goals (explicitly out of scope here): distributed/multi-node anything,
storage decoupling, long-lived tool-provider modules — those were explored in the
dropped `adr/runtime-platform.md` draft and are not part of this note.

| Piece | Shape |
|---|---|
| Agents | Wasm modules, as today — **one runner process per agent** (default): a hung or crashed runner kills only its agent; the daemon supervises N runner children instead of 1 |
| Agent-generated tools | Wasm modules run on demand via the `wasm_run` MCP tool in the calling agent's runner, instantiated with a world built from the caller's grants |
| Tool code sharing | Compiled module (or source + hash) pushed to a `tools` namespace in the store; any agent can pull and run it |
| Tool → tool calls | The tool's world imports `nine:runtime/tools`; the runner forwards to the daemon dispatcher, which routes to MCP servers **and built-ins**, per-call authorized with the caller's grants. A Wasm tool never opens a socket directly |
| Compilation | Existing toolchain MCP plugin (Go → wasip1/wasip2), so the toolchain stays out of the Nine image. `wasm_run` generalizes the existing gated `go_run` tool (`adr/wasm-agents.md` P4): write → compile → push → run, with gates |

## 2. Capability gating

A tool instance gets exactly the capabilities its grant allows, enforced at two
levels — structurally at instantiation, per call daemon-side:

| Capability | Default | Enforcement | Grant mechanism |
|---|---|---|---|
| Network | **Not granted** (no `wasi:sockets` import, no proxy); any network need is a mediated daemon-side import, per grant | link-time + per call | explicit capability request (`adr/capability-grants.md`) |
| Filesystem | Preopened directories only, scoped per grant | link-time (preopen) + per call (path check daemon-side) | world `fs` import |
| Store | Scoped namespace handle (`nine:runtime/store` WIT resource) | link-time (handle) + per call (authorizer) | grant row in the store |
| LLM / journal / HITL | `nine:runtime/llm`, `journal`, `hitl` imports as granted | per call | grant rows |
| Timeouts | Host-side deadline on every capability call and on the run itself; expiry kills only the instance | runner watchdog | runner, not the module |
| Memory / CPU | Per-instance linear-memory cap; trap kills the instance only | wasmtime | runner `MaxMemoryMB` |
| Output size | Capped; oversized output spilled to the store and returned by reference (`adr/tool-output-spill.md`) | dispatcher | always on |

Tool results fed back to the model pass the injection-framing guards of
`adr/orchestrator-board.md`. Every run is journaled at the host boundary with
provenance (`tool:<hash>#run`), so the audit trail exists in one place even
though WIT calls are not line-inspectable like the NDJSON bridge.

## 3. WIT sketch

```wit
package nine:runtime@0.1.0;

interface tools {
  // reaches MCP servers and built-ins via the daemon dispatcher,
  // with the caller's grants; large outputs spilled by reference
  call: func(name: string, input: tool-input) -> result<tool-output, tool-error>;
}
interface store {
  resource kv { get: func(ns: string, key: string) -> result<list<u8>, _>;
                put: func(ns: string, key: string, val: list<u8>) -> result<_, _>; }
}

world wasm-tool {
  import tools;          // granted per run
  import store;          // scoped namespace, optional
  // fs preopens, network proxy — only if granted
  export run: func(input: tool-input) -> result<tool-output, tool-error>;
}
```

## 4. Lifecycle

1. **Write** — the model writes tool code; the toolchain MCP plugin compiles it
   to wasip1/wasip2.
2. **Push** — module + content hash stored in the shared `tools` namespace;
   entries are immutable (a change is a new hash), so a run is reproducible and
   provenance is exact.
3. **Pull + run** — `wasm_run` pulls by hash from the store, instantiates in the
   runner with the caller's grants as the world, applies the timeout.
4. **Call** — inside the tool, `tools.call` reaches MCP tools and built-ins via
   the dispatcher, authorized per call with the caller's grants.

## 5. Phasing

| Phase | Work | Done when |
|---|---|---|
| P0 | `wasm_run` MCP front in the dispatcher; WIT `nine:runtime/tools` import bridged to the dispatcher (MCP + built-ins); per-call authorization; host-boundary journaling | a generated tool runs via `wasm_run` and calls an MCP tool and a built-in; the `go_run` eval cases pass through the new front |
| P1 | Capability gates: fs preopens, memory cap, timeouts, scoped store namespaces; grant requests per `adr/capability-grants.md` | every gate in §2 has a failing-then-passing test |
| P2 | Flip the agent runner topology from one shared runner to one runner process per agent; supervision loops over N children. The shared runner remains for tools spawned ad hoc | killing one agent's runner leaves the others serving |

## 6. Test plan

- P0: a generated tool runs via `wasm_run`, calls an MCP tool and a built-in
  through the dispatcher, and is refused when outside the caller's grants; every
  run journaled with provenance; the existing `go_run` eval case set passes
  through the new front (parity gate).
- P1: a tool with no network grant fails at link time if it imports sockets;
  fs access outside preopened dirs fails; timeout expiry kills only the
  instance, not the runner; an ungranted store namespace is refused daemon-side;
  a tool attempting to call a built-in above the caller's grants is refused and
  journaled; oversized output is spilled by reference, never inlined.
- P2: killing one agent's runner process leaves other agents' runners serving.
