package runtime

import (
	"log/slog"
	"sync"
	"time"
)

// runnerSupervisor owns the daemon's agent wasm-runner children — one runner
// process per agent (adr/wasm-agent-tools.md P2) — and runs a supervision loop
// over the set of N children: each child's exit is watched, an unexpected exit
// restarts that agent's runner after a bounded backoff, and one agent's runner
// dying never touches the others. Killing one agent's runner leaves the rest
// serving. Ad-hoc tool runs keep their own per-call runner (runWasmTool in
// wasm_tools.go), so the supervised set is exactly the agents' runners.

// runnerSpawnFn starts one runner child for key and returns its stop func and
// exit channel.
type runnerSpawnFn func() (stop func(), exitCh chan error, err error)

const (
	// runnerMaxRestarts bounds how often one agent's runner is respawned
	// before the supervisor gives up on it (a crash-looping module must not
	// spin forever).
	runnerMaxRestarts = 3
	// runnerRestartBackoff is the wait before respawning a crashed runner.
	runnerRestartBackoff = 500 * time.Millisecond
)

// runnerHandle is what a caller holds while it drives one agent's runner: the
// fan-out channel receives every exit of that runner, across restarts.
type runnerHandle struct {
	exitCh chan error
}

type supervisedRunner struct {
	key      string
	spawn    runnerSpawnFn
	handle   *runnerHandle
	stop     func()       // stops the current child
	exitCh   chan error   // current child's exit
	stopping bool         // intentional stop: no respawn
	restarts int
}

type runnerSupervisor struct {
	mu      sync.Mutex
	runners map[string]*supervisedRunner
}

func newRunnerSupervisor() *runnerSupervisor {
	return &runnerSupervisor{runners: make(map[string]*supervisedRunner)}
}

// acquire returns the live runner handle for key, spawning (and supervising) a
// runner child on first use. Re-acquiring while the runner lives returns the
// same handle — the runner process is per agent, not per call.
func (s *runnerSupervisor) acquire(key string, spawn runnerSpawnFn) (*runnerHandle, error) {
	s.mu.Lock()
	if r, ok := s.runners[key]; ok && !r.stopping {
		s.mu.Unlock()
		return r.handle, nil
	}
	r := &supervisedRunner{key: key, spawn: spawn, handle: &runnerHandle{exitCh: make(chan error, 16)}}
	s.mu.Unlock()

	stop, exitCh, err := spawn()
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	r.stop, r.exitCh = stop, exitCh
	s.runners[key] = r
	s.mu.Unlock()
	go s.watch(r)
	return r.handle, nil
}

// release stops the runner for key intentionally (no respawn) and forgets it.
func (s *runnerSupervisor) release(key string) {
	s.mu.Lock()
	r, ok := s.runners[key]
	if ok {
		r.stopping = true
		delete(s.runners, key)
	}
	stop := r.stop
	s.mu.Unlock()
	if ok && stop != nil {
		stop()
	}
}

// alive reports whether key has a supervised runner currently registered.
func (s *runnerSupervisor) alive(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.runners[key]
	return ok
}

// count reports how many agent runners the supervisor currently owns.
func (s *runnerSupervisor) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.runners)
}

// stopAll releases every runner (daemon shutdown).
func (s *runnerSupervisor) stopAll() {
	s.mu.Lock()
	rs := s.runners
	s.runners = make(map[string]*supervisedRunner)
	for _, r := range rs {
		r.stopping = true
	}
	s.mu.Unlock()
	for _, r := range rs {
		if r.stop != nil {
			r.stop()
		}
	}
}

// watch is the per-child supervision loop: it waits on the current child's
// exit, reports it on the handle, and respawns unless the stop was intentional
// or the restart budget is spent. Only this goroutine mutates r.stop/r.exitCh
// after registration, under s.mu.
func (s *runnerSupervisor) watch(r *supervisedRunner) {
	for {
		s.mu.Lock()
		exitCh := r.exitCh
		s.mu.Unlock()
		if exitCh == nil {
			return
		}
		err := <-exitCh
		// Fan the exit out to the caller driving this runner.
		select {
		case r.handle.exitCh <- err:
		default:
		}

		s.mu.Lock()
		if r.stopping || s.runners[r.key] != r {
			s.mu.Unlock()
			return
		}
		if r.restarts >= runnerMaxRestarts {
			slog.Warn("wasm-runner gave up after repeated crashes", "agent", r.key, "restarts", r.restarts)
			delete(s.runners, r.key)
			s.mu.Unlock()
			return
		}
		r.restarts++
		s.mu.Unlock()

		time.Sleep(runnerRestartBackoff)

		s.mu.Lock()
		if r.stopping || s.runners[r.key] != r {
			s.mu.Unlock()
			return
		}
		s.mu.Unlock()
		stop, nextExit, serr := r.spawn()
		s.mu.Lock()
		if r.stopping || s.runners[r.key] != r {
			s.mu.Unlock()
			if stop != nil {
				stop()
			}
			return
		}
		if serr != nil {
			slog.Warn("wasm-runner respawn failed", "agent", r.key, "err", serr)
			delete(s.runners, r.key)
			s.mu.Unlock()
			return
		}
		r.stop, r.exitCh = stop, nextExit
		s.mu.Unlock()
		slog.Info("wasm-runner restarted", "agent", r.key, "restarts", r.restarts)
	}
}
