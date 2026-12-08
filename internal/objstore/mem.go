package objstore

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"time"
)

// DefaultPageSize is the page size used when a List caller passes limit <= 0.
const DefaultPageSize = 1000

// Mem is an in-memory Store for tests and fakes.
type Mem struct {
	mu   sync.Mutex
	objs map[string]memObj
}

type memObj struct {
	data []byte
	mod  time.Time
}

// NewMem returns an empty in-memory store.
func NewMem() *Mem { return &Mem{objs: map[string]memObj{}} }

func readExact(r io.Reader, size int64) ([]byte, error) {
	if size < 0 {
		return nil, fmt.Errorf("objstore: negative size")
	}
	b, err := io.ReadAll(io.LimitReader(r, size+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) != size {
		return nil, fmt.Errorf("objstore: body is %d bytes, declared %d", len(b), size)
	}
	return b, nil
}

func (m *Mem) Put(ctx context.Context, key string, r io.Reader, size int64) error {
	if err := ValidKey(key); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	b, err := readExact(r, size)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.objs[key] = memObj{data: b, mod: time.Now()}
	m.mu.Unlock()
	return nil
}

// PutIfAbsent implements ConditionalPutter.
func (m *Mem) PutIfAbsent(ctx context.Context, key string, r io.Reader, size int64) error {
	if err := ValidKey(key); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	b, err := readExact(r, size)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.objs[key]; ok {
		return ErrExists
	}
	m.objs[key] = memObj{data: b, mod: time.Now()}
	return nil
}

func (m *Mem) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := ValidKey(key); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	o, ok := m.objs[key]
	m.mu.Unlock()
	if !ok {
		return nil, ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(o.data)), nil
}

func (m *Mem) Head(ctx context.Context, key string) (Info, error) {
	if err := ValidKey(key); err != nil {
		return Info{}, err
	}
	if err := ctx.Err(); err != nil {
		return Info{}, err
	}
	m.mu.Lock()
	o, ok := m.objs[key]
	m.mu.Unlock()
	if !ok {
		return Info{}, ErrNotFound
	}
	return Info{Key: key, Size: int64(len(o.data)), ModTime: o.mod}, nil
}

func (m *Mem) Delete(ctx context.Context, key string) error {
	if err := ValidKey(key); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	delete(m.objs, key)
	m.mu.Unlock()
	return nil
}

func (m *Mem) List(ctx context.Context, prefix, token string, limit int) (Page, error) {
	if err := ValidPrefix(prefix); err != nil {
		return Page{}, err
	}
	if err := ctx.Err(); err != nil {
		return Page{}, err
	}
	m.mu.Lock()
	keys := make([]string, 0, len(m.objs))
	for k := range m.objs {
		if strings.HasPrefix(k, prefix) && k > token {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	infos := make([]Info, 0, len(keys))
	for _, k := range keys {
		o := m.objs[k]
		infos = append(infos, Info{Key: k, Size: int64(len(o.data)), ModTime: o.mod})
	}
	m.mu.Unlock()
	return paginate(infos, limit), nil
}

// paginate cuts sorted infos (already after the token) into one page.
func paginate(infos []Info, limit int) Page {
	if limit <= 0 {
		limit = DefaultPageSize
	}
	if len(infos) <= limit {
		return Page{Items: infos}
	}
	return Page{Items: infos[:limit], Next: infos[limit-1].Key}
}
