package sshfs

import (
	"sync"

	"github.com/pkg/sftp"
)

type handle struct {
	file *sftp.File
	gen  uint64
	path string // remote path
}

// handleTable maps FUSE file handles to open remote files.
type handleTable struct {
	mu   sync.Mutex
	next uint64
	m    map[uint64]*handle
}

func newHandleTable() *handleTable {
	return &handleTable{m: map[uint64]*handle{}}
}

func (t *handleTable) add(h *handle) uint64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.next++
	t.m[t.next] = h
	return t.next
}

func (t *handleTable) get(fh uint64) *handle {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.m[fh]
}

func (t *handleTable) remove(fh uint64) *handle {
	t.mu.Lock()
	defer t.mu.Unlock()
	h := t.m[fh]
	delete(t.m, fh)
	return h
}

func (t *handleTable) len() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.m)
}
