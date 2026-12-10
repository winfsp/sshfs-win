package sshfs

import (
	"path"
	"strings"
	"sync"
	"time"

	"github.com/winfsp/cgofuse/fuse"
)

type dirent struct {
	name string
	stat fuse.Stat_t
}

type attrEntry struct {
	stat    fuse.Stat_t
	expires time.Time
}

type dirEntry struct {
	list    []dirent
	expires time.Time
}

// cache holds attributes and directory listings keyed by remote path. Only
// positive results are cached.
type cache struct {
	enabled bool
	ttl     time.Duration
	now     func() time.Time

	mu    sync.Mutex
	gen   uint64
	attrs map[string]attrEntry
	dirs  map[string]dirEntry
}

func newCache(enabled bool, ttl time.Duration) *cache {
	return &cache{
		enabled: enabled && ttl > 0,
		ttl:     ttl,
		now:     time.Now,
		attrs:   map[string]attrEntry{},
		dirs:    map[string]dirEntry{},
	}
}

// setGen clears the cache when the connection generation changes.
func (c *cache) setGen(gen uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.gen != gen {
		c.gen = gen
		clear(c.attrs)
		clear(c.dirs)
	}
}

func (c *cache) getAttr(p string) (fuse.Stat_t, bool) {
	if !c.enabled {
		return fuse.Stat_t{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.attrs[p]
	if !ok || c.now().After(e.expires) {
		delete(c.attrs, p)
		return fuse.Stat_t{}, false
	}
	return e.stat, true
}

func (c *cache) putAttr(gen uint64, p string, st *fuse.Stat_t) {
	if !c.enabled {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if gen != c.gen {
		return
	}
	c.attrs[p] = attrEntry{stat: *st, expires: c.now().Add(c.ttl)}
}

func (c *cache) getDir(p string) ([]dirent, bool) {
	if !c.enabled {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.dirs[p]
	if !ok || c.now().After(e.expires) {
		delete(c.dirs, p)
		return nil, false
	}
	return e.list, true
}

func (c *cache) putDir(gen uint64, p string, list []dirent) {
	if !c.enabled {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if gen != c.gen {
		return
	}
	exp := c.now().Add(c.ttl)
	c.dirs[p] = dirEntry{list: list, expires: exp}
	for i := range list {
		c.attrs[path.Join(p, list[i].name)] = attrEntry{stat: list[i].stat, expires: exp}
	}
}

// invalidateAttr drops the attributes of p and the listing of its parent
// (which carries the same attributes for readdir-plus).
func (c *cache) invalidateAttr(p string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.attrs, p)
	delete(c.dirs, path.Dir(p))
}

// invalidateEntry is used when p is created or removed.
func (c *cache) invalidateEntry(p string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.attrs, p)
	delete(c.dirs, p)
	delete(c.dirs, path.Dir(p))
}

// invalidateTree drops p, everything below p and p's parent listing.
func (c *cache) invalidateTree(p string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	prefix := strings.TrimSuffix(p, "/") + "/"
	for k := range c.attrs {
		if k == p || strings.HasPrefix(k, prefix) {
			delete(c.attrs, k)
		}
	}
	for k := range c.dirs {
		if k == p || strings.HasPrefix(k, prefix) {
			delete(c.dirs, k)
		}
	}
	delete(c.dirs, path.Dir(p))
}
