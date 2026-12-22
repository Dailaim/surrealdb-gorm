package surrealdb

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/surrealdb/surrealdb.go/v2/pkg/connection"
	"gorm.io/gorm"
)

// Unit tests for live.go — no database required.

func TestLiveNotificationConvert(t *testing.T) {
	rec := connection.Notification{Action: connection.CreateAction, Result: map[string]any{"name": "Ann", "age": float64(3)}}
	n := newLiveNotification(rec)
	if n.Action != LiveCreate || n.Result["name"] != "Ann" || n.Patch != nil {
		t.Fatalf("record notification converted wrong: %+v", n)
	}
	var u struct {
		Name string `json:"name"`
		Age  int    `json:"age"`
	}
	if err := n.Decode(&u); err != nil || u.Name != "Ann" || u.Age != 3 {
		t.Fatalf("Decode = %+v, %v", u, err)
	}

	diff := connection.Notification{Action: connection.UpdateAction, Result: []any{
		map[string]any{"op": "replace", "path": "/name", "value": "Bob"},
	}}
	n = newLiveNotification(diff)
	if n.Action != LiveUpdate || n.Result != nil || len(n.Patch) != 1 || n.Patch[0]["op"] != "replace" {
		t.Fatalf("diff notification converted wrong: %+v", n)
	}

	n = newLiveNotification(connection.Notification{Action: connection.KilledAction})
	if n.Action != LiveKilled {
		t.Fatalf("action = %q", n.Action)
	}
	if err := n.Decode(&u); err == nil {
		t.Fatal("Decode of a KILLED notification without payload should fail")
	}
}

func TestLiveRejectsNonSurrealDB(t *testing.T) {
	if _, err := Live(nil, "users", LiveOptions{}); err == nil {
		t.Fatal("expected error for nil db")
	}
	if _, err := Live(&gorm.DB{Config: &gorm.Config{}}, "users", LiveOptions{}); err == nil {
		t.Fatal("expected error for a db without the surrealdb dialector")
	}
}

type fakeKill struct {
	calls atomic.Int32
	err   error
}

func (f *fakeKill) kill(context.Context) error {
	f.calls.Add(1)
	return f.err
}

func waitClosed(t *testing.T, ch <-chan LiveNotification) {
	t.Helper()
	timeout := time.After(2 * time.Second)
	for {
		select {
		case _, ok := <-ch:
			if !ok {
				return
			}
		case <-timeout:
			t.Fatal("notifications channel was not closed")
		}
	}
}

func TestLiveQueryForwardsAndCloseIsIdempotent(t *testing.T) {
	src := make(chan connection.Notification, 1)
	k := &fakeKill{err: errors.New("boom")}
	l := startLiveQuery(context.Background(), "id-1", src, k.kill)

	src <- connection.Notification{Action: connection.DeleteAction, Result: map[string]any{"id": "x"}}
	select {
	case n := <-l.Notifications():
		if n.Action != LiveDelete || n.Result["id"] != "x" {
			t.Fatalf("got %+v", n)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no notification forwarded")
	}

	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := l.Close(); err == nil {
				t.Error("Close should report the kill error")
			}
		}()
	}
	wg.Wait()
	if got := k.calls.Load(); got != 1 {
		t.Fatalf("kill called %d times, want 1", got)
	}
	waitClosed(t, l.Notifications())
	if l.ID() != "id-1" {
		t.Fatalf("ID = %q", l.ID())
	}
}

func TestLiveQueryCloseUnblocksPendingSend(t *testing.T) {
	src := make(chan connection.Notification, 1)
	k := &fakeKill{}
	l := startLiveQuery(context.Background(), "id", src, k.kill)
	src <- connection.Notification{Action: connection.CreateAction, Result: map[string]any{}}
	time.Sleep(20 * time.Millisecond) // forwarder now blocked sending; nobody reads
	done := make(chan error, 1)
	go func() { done <- l.Close() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Close blocked on an unread notification")
	}
}

func TestLiveQueryContextCancelKills(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	k := &fakeKill{}
	l := startLiveQuery(ctx, "id", make(chan connection.Notification), k.kill)
	cancel()
	waitClosed(t, l.Notifications())
	if got := k.calls.Load(); got != 1 {
		t.Fatalf("kill called %d times after cancel, want 1", got)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if got := k.calls.Load(); got != 1 {
		t.Fatalf("Close after cancel killed again (%d calls)", got)
	}
}

func TestLiveQueryServerKilledEnds(t *testing.T) {
	src := make(chan connection.Notification, 1)
	k := &fakeKill{}
	l := startLiveQuery(context.Background(), "id", src, k.kill)
	src <- connection.Notification{Action: connection.KilledAction}
	close(src)
	n, ok := <-l.Notifications()
	if !ok || n.Action != LiveKilled {
		t.Fatalf("want KILLED notification, got %+v ok=%v", n, ok)
	}
	waitClosed(t, l.Notifications())
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if got := k.calls.Load(); got != 0 {
		t.Fatalf("Close killed a query the server had already ended (%d calls)", got)
	}
}
