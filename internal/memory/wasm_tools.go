package memory

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
)

// Agent-generated Wasm tools, stored hash-addressed and immutable in the KV
// store (adr/wasm-agent-tools.md §4.1):
//
//	tools:<hash>         base64 compiled module
//	toolsrc:<hash>       tool source text
//	toolmeta:<hash>      JSON ToolMeta (format, size, author, created, revoked)
//
// Revocation is a tombstone: toolmeta:<hash>.revoked is set and the entries
// are never reused (adr/wasm-agent-tools.md §4 step 5).

// ToolModuleMaxBytes caps a pushed module at 10 MB (adr/wasm-agent-tools.md §9.1).
const ToolModuleMaxBytes = 10 << 20

// WasmToolHash returns the content hash of a module: hex sha256.
func WasmToolHash(module []byte) string {
	sum := sha256.Sum256(module)
	return hex.EncodeToString(sum[:])
}

// ToolMeta is one generated tool's metadata (toolmeta:<hash>).
type ToolMeta struct {
	Hash      string `json:"hash"`
	Format    string `json:"format"` // "wasip1" | "wasip2"
	Size      int    `json:"size"`   // module bytes
	Author    string `json:"author"` // caller session/agent id that pushed it
	CreatedAt string `json:"created_at"`
	Revoked   bool   `json:"revoked,omitempty"`
	Runs      int    `json:"runs"`
}

// ErrToolExists is returned when pushing a hash that is already stored:
// entries are immutable, a change is a new hash.
var ErrToolExists = errors.New("tool entry already exists (entries are immutable; a change is a new hash)")

// ErrToolRevoked is returned when pulling or running a tombstoned tool.
var ErrToolRevoked = errors.New("tool is revoked (tombstoned)")

// ToolPush stores module and source under their content hash, refusing to
// overwrite an existing or revoked entry. Returns the hash.
func (s *Store) ToolPush(author, source string, module []byte, format string) (string, error) {
	if len(module) > ToolModuleMaxBytes {
		return "", fmt.Errorf("tool module too large: %d bytes (cap %d)", len(module), ToolModuleMaxBytes)
	}
	hash := WasmToolHash(module)
	metaKey := "toolmeta:" + hash
	if _, ok, err := s.Get(metaKey); err != nil {
		return "", err
	} else if ok {
		return "", fmt.Errorf("%w: tools:%s", ErrToolExists, hash)
	}
	meta := ToolMeta{Hash: hash, Format: format, Size: len(module), Author: author, CreatedAt: nowText()}
	mb, err := json.Marshal(meta)
	if err != nil {
		return "", err
	}
	if err := s.Set("tools:"+hash, base64.StdEncoding.EncodeToString(module)); err != nil {
		return "", err
	}
	if err := s.Set("toolsrc:"+hash, source); err != nil {
		return "", err
	}
	if err := s.Set(metaKey, string(mb)); err != nil {
		return "", err
	}
	return hash, nil
}

// ToolMetaGet returns the metadata for a hash, or false if absent.
func (s *Store) ToolMetaGet(hash string) (ToolMeta, bool, error) {
	if !validToolHash(hash) {
		return ToolMeta{}, false, fmt.Errorf("bad tool hash %q", hash)
	}
	raw, ok, err := s.Get("toolmeta:" + hash)
	if err != nil || !ok {
		return ToolMeta{}, ok, err
	}
	var m ToolMeta
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return ToolMeta{}, false, err
	}
	return m, true, nil
}

// ToolPull returns the verified module for a hash: the stored bytes must hash
// to the key and the entry must not be tombstoned.
func (s *Store) ToolPull(hash string) ([]byte, error) {
	if !validToolHash(hash) {
		return nil, fmt.Errorf("bad tool hash %q", hash)
	}
	meta, ok, err := s.ToolMetaGet(hash)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("no tool tools:%s", hash)
	}
	if meta.Revoked {
		return nil, fmt.Errorf("%w: tools:%s", ErrToolRevoked, hash)
	}
	b64, ok, err := s.Get("tools:" + hash)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("tool module missing for tools:%s (meta only)", hash)
	}
	module, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return nil, fmt.Errorf("tool module corrupt for tools:%s: %w", hash, err)
	}
	if WasmToolHash(module) != hash {
		return nil, fmt.Errorf("tool module fails hash verification for tools:%s", hash)
	}
	return module, nil
}

// ToolSource returns the source for a hash (toolsrc:<hash>).
func (s *Store) ToolSource(hash string) (string, error) {
	if !validToolHash(hash) {
		return "", fmt.Errorf("bad tool hash %q", hash)
	}
	src, ok, err := s.Get("toolsrc:" + hash)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("no tool source toolsrc:%s", hash)
	}
	return src, nil
}

// ToolList returns every tool's metadata, newest first.
func (s *Store) ToolList() ([]ToolMeta, error) {
	keys, err := s.List("toolmeta:")
	if err != nil {
		return nil, err
	}
	var out []ToolMeta
	for _, k := range keys {
		raw, ok, err := s.Get(k)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		var m ToolMeta
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			continue
		}
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt > out[j].CreatedAt })
	return out, nil
}

// ToolRevoke tombstones a tool: the hash is kept for audit and never reused.
func (s *Store) ToolRevoke(hash string) error {
	if !validToolHash(hash) {
		return fmt.Errorf("bad tool hash %q", hash)
	}
	meta, ok, err := s.ToolMetaGet(hash)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("no tool tools:%s", hash)
	}
	meta.Revoked = true
	mb, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	return s.Set("toolmeta:"+hash, string(mb))
}

// ToolRecordRun increments the run count on a tool's metadata (best-effort).
func (s *Store) ToolRecordRun(hash string) {
	meta, ok, err := s.ToolMetaGet(hash)
	if err != nil || !ok {
		return
	}
	meta.Runs++
	if mb, err := json.Marshal(meta); err == nil {
		_ = s.Set("toolmeta:"+hash, string(mb))
	}
}

// validToolHash accepts exactly what WasmToolHash produces: 64 lowercase hex
// chars. Tightening beyond length/charset keeps a caller-controlled hash from
// ever naming anything but a tools: entry.
func validToolHash(hash string) bool {
	if len(hash) != 64 {
		return false
	}
	for _, c := range hash {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
