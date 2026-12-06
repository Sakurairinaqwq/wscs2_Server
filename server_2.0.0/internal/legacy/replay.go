package legacy

import (
	"container/list"
	"context"
	"crypto/sha256"
	"sync"
)

type replayKey struct {
	Token [32]byte
	Flow  uint32
}

type replayEntry struct {
	Key    replayKey
	Digest [32]byte
	Done   chan struct{}
	Frame  []byte
}

type replaySession struct {
	EvictedFlow uint32
	HasEvicted  bool
}

// replayCache coalesces concurrent mutation retries. It is bounded, and never
// holds a mutex while executing game operations or writing network responses.
// Race receipts are independently durable in game; this cache is not a durable
// idempotency guarantee for other operations across a server restart.
type replayCache struct {
	mu      sync.Mutex
	entries map[replayKey]*replayEntry
	limit   int
	// A completed FIFO allows constant-time eviction. Its session watermark
	// prevents a discarded receipt from ever being executed a second time.
	completed    list.List
	sessions     map[[32]byte]*replaySession
	sessionLimit int
}

func newReplayCache() *replayCache {
	return &replayCache{entries: make(map[replayKey]*replayEntry), limit: 4096,
		sessions: make(map[[32]byte]*replaySession), sessionLimit: 100000}
}

// acquire returns an entry owned by this caller, or a completed duplicate.
// A changed request under the same token/flow ID is rejected.
func (c *replayCache) acquire(ctx context.Context, token string, flow uint32, route string, body []byte) (*replayEntry, bool, bool) {
	key := replayKey{Token: sha256.Sum256([]byte(token)), Flow: flow}
	hash := sha256.New()
	hash.Write([]byte(route))
	hash.Write([]byte{0})
	hash.Write(body)
	var digest [32]byte
	copy(digest[:], hash.Sum(nil))
	c.mu.Lock()
	if entry, ok := c.entries[key]; ok {
		if entry.Digest != digest {
			c.mu.Unlock()
			return nil, false, false
		}
		c.mu.Unlock()
		select {
		case <-entry.Done:
			return entry, false, true
		case <-ctx.Done():
			return nil, false, false
		}
	}
	session, knownSession := c.sessions[key.Token]
	if knownSession && session.HasEvicted && flow <= session.EvictedFlow {
		c.mu.Unlock()
		return nil, false, false
	}
	if !knownSession && len(c.sessions) >= c.sessionLimit {
		// Existing sessions can continue at full throughput. Forgetting an
		// unexpired token's watermark would permit a stale mutation replay.
		c.mu.Unlock()
		return nil, false, false
	}
	if len(c.entries) >= c.limit {
		oldest := c.completed.Front()
		if oldest == nil {
			// The capacity is entirely in-flight requests, not retained receipts.
			c.mu.Unlock()
			return nil, false, false
		}
		victim := oldest.Value.(*replayEntry)
		c.completed.Remove(oldest)
		delete(c.entries, victim.Key)
		state := c.sessions[victim.Key.Token]
		if !state.HasEvicted || victim.Key.Flow > state.EvictedFlow {
			state.EvictedFlow, state.HasEvicted = victim.Key.Flow, true
		}
		// Evicting a higher completed flow for this very token may close the
		// old concurrent/out-of-order request's acceptable replay window.
		if knownSession && session.HasEvicted && flow <= session.EvictedFlow {
			c.mu.Unlock()
			return nil, false, false
		}
	}
	if !knownSession {
		c.sessions[key.Token] = &replaySession{}
	}
	entry := &replayEntry{Key: key, Digest: digest, Done: make(chan struct{})}
	c.entries[key] = entry
	c.mu.Unlock()
	return entry, true, true
}

func (c *replayCache) complete(entry *replayEntry, frame []byte) {
	c.mu.Lock()
	entry.Frame = frame
	c.completed.PushBack(entry)
	close(entry.Done)
	c.mu.Unlock()
}
