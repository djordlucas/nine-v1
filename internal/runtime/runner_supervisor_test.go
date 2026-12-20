package runtime

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeChild is one fake runner process: it counts spawns, stays alive until
// stopped, and reports exits on the returned channel.
func fakeChild(n *atomic.Int32) (func(), chan error, error) {
	n.Add(1)
	stopped := &atomic.Bool{}
	exitCh := make(chan error, 1)
	stop := func() {
		if stopped.CompareAndSwap(false, true) {
			exitCh <- errors.New("stopped")
		}
	}
	return stop, exitCh, nil
}

// spawnCounter hands out a stable spawn fn per key whose call count is tracked.
type spawnCounter struct {
	mu   sync.Mutex
	byKey map[string]*atomic.Int32
}

func newSpawnCounter() *spawnCounter {
	return &spawnCounter{byKey: map[string]*atomic.Int32{}}
}

func (c *spawnCounter) forKey(key string) runnerSpawnFn {
	c.mu.Lock()
	defer c.mu.Unlock()
	n, ok := c.byKey[key]
	if !ok {
		n = &atomic.Int32{}
		c.byKey[key] = n
	}
	return func() (func(), chan error, error) { return fakeChild(n) }
}

func (c *spawnCounter) spawns(key string) int32 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.byKey[key].Load()
}

// P2 (adr/wasm-agent-tools.md §10): killing one agent's runner process leaves
// the other agents' runners serving, and the dead one is respawned by the
// supervision loop.
func TestRunnerSupervisorKillOneLeavesOthersServing(t *testing.T) {
	s := newRunnerSupervisor()
	spawns := newSpawnCounter()

	ha, err := s.acquire("agent-a", spawns.forKey("agent-a"))
	if err != nil {
		t.Fatal(err)
	}
	hb, err := s.acquire("agent-b", spawns.forKey("agent-b"))
	if err != nil {
		t.Fatal(err)
	}
	if s.count() != 2 {
		t.Fatalf("expected 2 supervised runners, got %d", s.count())
	}
	// Every acquire spawns a fresh supervised runner — the agent module serves
	// one task per process, so handles are not shared across calls.
	ha2, err := s.acquire("agent-a", spawns.forKey("agent-a"))
	if err != nil || ha2 == ha {
		t.Fatalf("re-acquire should spawn a fresh runner: %v %v", ha2, err)
	}
	if got := spawns.spawns("agent-a"); got != 2 {
		t.Fatalf("expected 2 spawns, got %d", got)
	}

	// Kill agent-a's current runner: the supervisor must respawn it and must
	// not touch agent-b's.
	s.mu.Lock()
	ra := s.runners["agent-a"]
	s.mu.Unlock()
	ra.exitCh <- errors.New("killed")

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if spawns.spawns("agent-a") >= 3 && s.alive("agent-a") && s.alive("agent-b") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := spawns.spawns("agent-a"); got < 3 {
		t.Fatalf("agent-a's runner was not respawned (spawns=%d)", got)
	}
	if !s.alive("agent-b") {
		t.Fatal("agent-b's runner was affected by agent-a's crash")
	}
	if got := spawns.spawns("agent-b"); got != 1 {
		t.Fatalf("agent-b's runner should be untouched, spawns=%d", got)
	}
	// The exit event reached the driving handle of the killed (current) runner.
	select {
	case <-ha2.exitCh:
	case <-time.After(time.Second):
		t.Fatal("handle did not observe the runner exit")
	}
	select {
	case <-hb.exitCh:
		t.Fatal("agent-b's handle saw an exit it should not have")
	default:
	}

	s.release("agent-a")
	s.release("agent-b")
	if s.count() != 0 {
		t.Fatalf("expected 0 runners after release, got %d", s.count())
	}
}

// A crash-looping runner is given up on after the restart budget, not spun
// forever.
func TestRunnerSupervisorGivesUpAfterMaxRestarts(t *testing.T) {
	s := newRunnerSupervisor()
	var spawns atomic.Int32
	_, err := s.acquire("looper", func() (func(), chan error, error) {
		spawns.Add(1)
		exitCh := make(chan error, 1)
		exitCh <- errors.New("boom") // exits immediately
		return func() {}, exitCh, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if !s.alive("looper") && spawns.Load() >= runnerMaxRestarts+1 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("supervisor did not give up: alive=%v spawns=%d", s.alive("looper"), spawns.Load())
}
