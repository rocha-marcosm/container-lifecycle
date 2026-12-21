package lifecycle

import (
	"errors"
	"sync"
)

// ErrContainerBusy is returned immediately when a mutating call targets a
// container that already has a mutation in flight.
var ErrContainerBusy = errors.New("container operation already in progress")

// LockSet is the in-flight mutation guard: a single mutex guarding a set
// of held keys. TryLock is non-blocking and all-or-nothing.
type LockSet struct {
	mu       sync.Mutex
	inFlight map[string]struct{}
}

func NewLockSet() *LockSet {
	return &LockSet{inFlight: map[string]struct{}{}}
}

func lockKey(key string) string {
	return normalizeName(key)
}

// TryLock atomically acquires all keys (the canonical container ID and
// normalized name). If any key is already held it returns
// ErrContainerBusy immediately and holds nothing. The returned unlock
// releases the keys; it is idempotent and a stale unlock cannot release
// a later holder's lock.
func (l *LockSet) TryLock(keys ...string) (func(), error) {
	var held []string
	seen := map[string]struct{}{}
	for _, k := range keys {
		if k = lockKey(k); k != "" {
			if _, dup := seen[k]; !dup {
				seen[k] = struct{}{}
				held = append(held, k)
			}
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, k := range held {
		if _, busy := l.inFlight[k]; busy {
			return nil, ErrContainerBusy
		}
	}
	for _, k := range held {
		l.inFlight[k] = struct{}{}
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			l.mu.Lock()
			defer l.mu.Unlock()
			for _, k := range held {
				delete(l.inFlight, k)
			}
		})
	}, nil
}
