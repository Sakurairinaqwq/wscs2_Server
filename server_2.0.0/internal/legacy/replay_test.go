package legacy

import (
	"context"
	"encoding/binary"
	"net/http/httptest"
	"testing"
	"time"

	"wscs2/internal/protocol"
)

func TestReplayWindowContinuesBeyondCapacityAndRejectsEvictedFlow(t *testing.T) {
	cache := newReplayCache()
	cache.limit = 32
	const operations = 5000 // Exceeds the old 4096-record global write stall.
	mutations := 0
	for flow := uint32(1); flow <= operations; flow++ {
		body := binary.BigEndian.AppendUint32(nil, flow)
		entry, owner, accepted := cache.acquire(context.Background(), "same-verified-token", flow, "upgradeCar", body)
		if !accepted || !owner {
			t.Fatalf("fresh mutation %d was blocked after only %d writes", flow, mutations)
		}
		mutations++
		cache.complete(entry, body)
	}
	if len(cache.entries) != 32 || len(cache.sessions) != 1 || cache.completed.Len() != 32 {
		t.Fatalf("replay storage is not bounded: entries=%d sessions=%d fifo=%d", len(cache.entries), len(cache.sessions), cache.completed.Len())
	}
	if _, _, accepted := cache.acquire(context.Background(), "same-verified-token", 1, "upgradeCar", binary.BigEndian.AppendUint32(nil, 1)); accepted {
		t.Fatal("evicted mutation could execute again")
	}
	entry, owner, accepted := cache.acquire(context.Background(), "same-verified-token", operations, "upgradeCar", binary.BigEndian.AppendUint32(nil, operations))
	if !accepted || owner || binary.BigEndian.Uint32(entry.Frame) != operations || mutations != operations {
		t.Fatal("recent duplicate did not retain its original receipt")
	}
}

func TestEvictedHTTPMutationCannotChargeAgain(t *testing.T) {
	f := newFixture(t, true)
	f.handler.(*handler).replay.limit = 2
	upgrade := f.request(100)
	upgrade.AddUint(2, 1)
	id, _ := frame(t, call(f.handler, "upgradeCar", upgrade))
	if id != 1106 {
		t.Fatal("first upgrade failed")
	}
	icon := f.request(101)
	icon.AddUint(2, 1)
	frame(t, call(f.handler, "changeIcon", icon))
	name := f.request(102)
	name.AddString(2, "窗口测试")
	frame(t, call(f.handler, "changeName", name))
	assertError(t, call(f.handler, "upgradeCar", upgrade), 100, 14)
	p, _ := f.service.Get(f.player.ID)
	if p.Coin != f.player.Coin-500 || p.Cars["golfgti"].Level != 2 {
		t.Fatal("evicted receipt caused an additional upgrade charge")
	}
}

func TestPendingOutOfOrderFlowKeepsItsReceipt(t *testing.T) {
	cache := newReplayCache()
	cache.limit = 2
	ctx := context.Background()
	first, _, _ := cache.acquire(ctx, "token", 10, "changeName", []byte("a"))
	second, _, _ := cache.acquire(ctx, "token", 11, "changeName", []byte("b"))
	cache.complete(second, []byte("response-b"))
	third, owner, ok := cache.acquire(ctx, "token", 12, "changeName", []byte("c"))
	if !ok || !owner {
		t.Fatal("completed record could not be evicted while an older flow was pending")
	}
	cache.complete(third, []byte("response-c"))
	cache.complete(first, []byte("response-a"))
	entry, owner, ok := cache.acquire(ctx, "token", 10, "changeName", []byte("a"))
	if !ok || owner || string(entry.Frame) != "response-a" {
		t.Fatal("pending older flow was confused with an evicted replay")
	}
}

func TestSessionWatermarkBoundDoesNotBlockKnownSessions(t *testing.T) {
	cache := newReplayCache()
	cache.limit, cache.sessionLimit = 2, 2
	ctx := context.Background()
	for _, token := range []string{"token-1", "token-2"} {
		entry, _, ok := cache.acquire(ctx, token, 1, "changeIcon", []byte("1"))
		if !ok {
			t.Fatal("fixture token rejected")
		}
		cache.complete(entry, []byte("done"))
	}
	if _, _, ok := cache.acquire(ctx, "token-3", 1, "changeIcon", []byte("1")); ok {
		t.Fatal("session watermark limit was not enforced")
	}
	entry, owner, ok := cache.acquire(ctx, "token-1", 2, "changeIcon", []byte("2"))
	if !ok || !owner {
		t.Fatal("new-token capacity blocked an existing session's fresh mutation")
	}
	cache.complete(entry, protocol.Message{}.Marshal())
}

func TestPanicAfterCommitReleasesDuplicateAndNeverChargesAgain(t *testing.T) {
	f := newFixture(t, true)
	h := f.handler.(*handler)
	entered, release := make(chan struct{}), make(chan struct{})
	h.now = func() time.Time {
		close(entered)
		<-release
		panic("injected reply clock failure")
	}
	body := f.request(400)
	body.AddUint(2, 1)
	ownerRecovered := make(chan any, 1)
	go func() {
		defer func() { ownerRecovered <- recover() }()
		call(h, "upgradeCar", body)
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("owner did not reach response encoding")
	}
	duplicate := make(chan *httptest.ResponseRecorder, 1)
	go func() { duplicate <- call(h, "upgradeCar", body) }()
	close(release)
	select {
	case failure := <-ownerRecovered:
		if failure == nil {
			t.Fatal("unexpected panic did not propagate to outer recovery")
		}
	case <-time.After(time.Second):
		t.Fatal("owner did not unwind")
	}
	h.now = time.Now
	select {
	case response := <-duplicate:
		assertError(t, response, 400, 10017)
	case <-time.After(time.Second):
		t.Fatal("same-flow duplicate waited forever after owner panic")
	}
	assertError(t, call(h, "upgradeCar", body), 400, 10017)
	p, _ := f.service.Get(f.player.ID)
	if p.Coin != f.player.Coin-500 || p.Cars["golfgti"].Level != 2 {
		t.Fatal("retry after reply panic caused an additional charge")
	}
}
