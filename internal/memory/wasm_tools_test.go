package memory_test

import (
	"encoding/base64"
	"strings"
	"testing"

	"nine/internal/memory"
	"nine/internal/memory/memtest"
)

func TestToolPushPullVerify(t *testing.T) {
	st, err := memtest.Open(t)
	if err != nil {
		t.Fatal(err)
	}
	module := []byte("\x00asm fake module bytes")
	hash, err := st.ToolPush("session-1", "package main", module, "wasip1")
	if err != nil {
		t.Fatal(err)
	}
	if hash != memory.WasmToolHash(module) {
		t.Fatalf("hash mismatch")
	}
	got, err := st.ToolPull(hash)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(module) {
		t.Fatalf("pulled module differs")
	}
	src, err := st.ToolSource(hash)
	if err != nil || src != "package main" {
		t.Fatalf("source: %q %v", src, err)
	}
	// Immutable: pushing the same bytes again must fail.
	if _, err := st.ToolPush("session-1", "package main", module, "wasip1"); err == nil {
		t.Fatalf("expected ErrToolExists")
	}
	// Tampered module fails hash verification.
	if err := st.Set("tools:"+hash, "dGFtcGVyZWQ="); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ToolPull(hash); err == nil || !strings.Contains(err.Error(), "hash verification") {
		t.Fatalf("expected hash verification failure, got %v", err)
	}
}

func TestToolRevokeTombstone(t *testing.T) {
	st, err := memtest.Open(t)
	if err != nil {
		t.Fatal(err)
	}
	hash, err := st.ToolPush("session-1", "src", []byte("module-v1"), "wasip1")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ToolRevoke(hash); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ToolPull(hash); err == nil {
		t.Fatalf("expected revoked error")
	}
	meta, ok, err := st.ToolMetaGet(hash)
	if err != nil || !ok || !meta.Revoked {
		t.Fatalf("meta not revoked: %+v %v", meta, err)
	}
	// A revoked hash is never reused: pushing identical bytes fails.
	if _, err := st.ToolPush("session-1", "src", []byte("module-v1"), "wasip1"); err == nil {
		t.Fatalf("expected exists/revoked error on re-push")
	}
}

func TestToolListAndRuns(t *testing.T) {
	st, err := memtest.Open(t)
	if err != nil {
		t.Fatal(err)
	}
	for i, m := range []string{"m1", "m2", "m3"} {
		if _, err := st.ToolPush("s", "src", []byte(m), "wasip2"); err != nil {
			t.Fatal(err)
		}
		_ = i
	}
	list, err := st.ToolList()
	if err != nil || len(list) != 3 {
		t.Fatalf("list: %d %v", len(list), err)
	}
	h := list[0].Hash
	st.ToolRecordRun(h)
	st.ToolRecordRun(h)
	meta, _, _ := st.ToolMetaGet(h)
	if meta.Runs != 2 {
		t.Fatalf("runs = %d, want 2", meta.Runs)
	}
}

func TestToolPushSizeCap(t *testing.T) {
	st, err := memtest.Open(t)
	if err != nil {
		t.Fatal(err)
	}
	big := make([]byte, memory.ToolModuleMaxBytes+1)
	if _, err := st.ToolPush("s", "src", big, "wasip1"); err == nil {
		t.Fatalf("expected size cap error")
	}
}

func TestToolHashValidation(t *testing.T) {
	st, err := memtest.Open(t)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "abc", "../etc", strings.Repeat("g", 64), "ABCDEF0123456789012345678901234567890123456789012345678901234"} {
		if _, err := st.ToolPull(bad); err == nil {
			t.Errorf("ToolPull(%q) should fail", bad)
		}
		if _, _, err := st.ToolMetaGet(bad); err == nil {
			t.Errorf("ToolMetaGet(%q) should fail", bad)
		}
		if err := st.ToolRevoke(bad); err == nil {
			t.Errorf("ToolRevoke(%q) should fail", bad)
		}
		if _, err := st.ToolSource(bad); err == nil {
			t.Errorf("ToolSource(%q) should fail", bad)
		}
	}
}

// ADR §10 storage: a tampered module fails hash verification on pull.
func TestToolPullTamperedFailsHashVerification(t *testing.T) {
	st, err := memtest.Open(t)
	if err != nil {
		t.Fatal(err)
	}
	hash, err := st.ToolPush("s", "src", []byte("module-bytes"), "wasip1")
	if err != nil {
		t.Fatal(err)
	}
	// Tamper: flip the stored module without changing the key.
	if err := st.Set("tools:"+hash, base64.StdEncoding.EncodeToString([]byte("EVIL"))); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ToolPull(hash); err == nil || !strings.Contains(err.Error(), "hash verification") {
		t.Fatalf("expected hash-verification failure, got %v", err)
	}
}
