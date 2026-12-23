package surrealdb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/surrealdb/surrealdb.go/v2"
	"github.com/surrealdb/surrealdb.go/v2/pkg/connection"
	"github.com/surrealdb/surrealdb.go/v2/pkg/models"
	"gorm.io/gorm"
)

// liveKillTimeout bounds the KILL sent to the server when a live query is
// closed, including when it is closed because its context was cancelled.
const liveKillTimeout = 10 * time.Second

// LiveAction says what happened to the record in a [LiveNotification].
type LiveAction string

// The actions a live query reports.
const (
	// LiveCreate: a record was created.
	LiveCreate LiveAction = "CREATE"
	// LiveUpdate: a record was updated.
	LiveUpdate LiveAction = "UPDATE"
	// LiveDelete: a record was deleted; Result holds the record as it was.
	LiveDelete LiveAction = "DELETE"
	// LiveKilled: the server ended the live query. It is the last notification;
	// the channel is closed right after it.
	LiveKilled LiveAction = "KILLED"
)

// LiveOptions configures [Live].
type LiveOptions struct {
	// Diff makes notifications carry the JSON Patch operations that changed
	// each record (in [LiveNotification.Patch]) instead of the whole record.
	Diff bool
}

// LiveNotification is one change reported by a live query.
type LiveNotification struct {
	// Action is what happened: LiveCreate, LiveUpdate, LiveDelete or LiveKilled.
	Action LiveAction
	// Result is the record, as SurrealDB returned it. It is nil in diff mode
	// and for LiveKilled.
	Result map[string]any
	// Patch holds the JSON Patch operations of the change in diff mode
	// (LiveOptions.Diff); it is nil otherwise.
	Patch []map[string]any

	raw any
}

// Decode decodes the notification's payload into v, the same way query
// results are decoded into models: the record (e.g. a *User) normally, or the
// patch operations in diff mode (e.g. a *[]map[string]any).
func (n LiveNotification) Decode(v any) error {
	if n.raw == nil {
		return fmt.Errorf("surrealdb: live notification (%s) has no payload to decode", n.Action)
	}
	b, err := json.Marshal(n.raw)
	if err != nil {
		return fmt.Errorf("surrealdb: decode live notification: %w", err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("surrealdb: decode live notification: %w", err)
	}
	return nil
}

// newLiveNotification converts an SDK notification.
func newLiveNotification(n connection.Notification) LiveNotification {
	out := LiveNotification{Action: LiveAction(n.Action), raw: n.Result}
	switch r := n.Result.(type) {
	case map[string]any:
		out.Result = r
	case []any:
		for _, op := range r {
			if m, ok := op.(map[string]any); ok {
				out.Patch = append(out.Patch, m)
			}
		}
	}
	return out
}

// LiveQuery is a running live query started by [Live]. Read changes from
// Notifications and call Close when done.
type LiveQuery struct {
	id  string
	out chan LiveNotification

	kill  func(context.Context) error // ends the query on the server
	ctx   context.Context
	stop  chan struct{} // closed by shutdown
	done  chan struct{} // closed once out is closed
	once  sync.Once
	err   error
	mu    sync.Mutex
	ended bool // the server already ended the query (KILLED, connection closed)
}

// Live starts a live query on table and returns it. Changes to the table's
// records arrive on Notifications until Close is called, the context of db
// (db.WithContext(ctx)) is cancelled, or the server ends the query. Requires a
// WebSocket connection.
//
//	live, err := surrealdb.Live(db.WithContext(ctx), "users", surrealdb.LiveOptions{})
//	if err != nil { ... }
//	defer live.Close()
//	for n := range live.Notifications() {
//		var u User
//		_ = n.Decode(&u)
//	}
func Live(db *gorm.DB, table string, opts LiveOptions) (*LiveQuery, error) {
	if db == nil || db.Config == nil {
		return nil, errors.New("surrealdb: Live: db is nil")
	}
	dialector, ok := db.Dialector.(*Dialector)
	if !ok {
		return nil, errors.New("surrealdb: Live: db is not using the surrealdb dialector")
	}
	sdb := dialector.Conn
	if sdb == nil {
		return nil, errors.New("surrealdb: Live: connection is nil")
	}
	if table == "" {
		return nil, errors.New("surrealdb: Live: table is empty")
	}
	ctx := context.Background()
	if db.Statement != nil && db.Statement.Context != nil {
		ctx = db.Statement.Context
	}

	uuid, err := surrealdb.Live(ctx, sdb, models.Table(table), opts.Diff)
	if err != nil {
		return nil, fmt.Errorf("surrealdb: Live %s: %w", table, err)
	}
	if uuid == nil {
		return nil, fmt.Errorf("surrealdb: Live %s: server returned no live query id", table)
	}
	id := uuid.String()
	kill := func(ctx context.Context) error { return surrealdb.Kill(ctx, sdb, id) }

	src, err := sdb.LiveNotifications(id)
	if err != nil {
		killCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), liveKillTimeout)
		defer cancel()
		_ = kill(killCtx)
		return nil, fmt.Errorf("surrealdb: Live %s: %w", table, err)
	}
	return startLiveQuery(ctx, id, src, kill), nil
}

// startLiveQuery wires a live query to its SDK notification channel and
// starts forwarding.
func startLiveQuery(ctx context.Context, id string, src <-chan connection.Notification, kill func(context.Context) error) *LiveQuery {
	l := &LiveQuery{
		id:   id,
		out:  make(chan LiveNotification),
		kill: kill,
		ctx:  ctx,
		stop: make(chan struct{}),
		done: make(chan struct{}),
	}
	go l.forward(src)
	return l
}

// ID returns the live query's ID on the server.
func (l *LiveQuery) ID() string { return l.id }

// Notifications returns the channel changes arrive on. It is the same channel
// on every call, and it is closed when the live query ends: after Close, after
// the context is cancelled, after a LiveKilled notification, or when the
// connection closes.
func (l *LiveQuery) Notifications() <-chan LiveNotification { return l.out }

// Close stops the live query on the server and closes the notifications
// channel. It is safe to call more than once and from several goroutines;
// later calls return the result of the first.
func (l *LiveQuery) Close() error {
	l.shutdown()
	<-l.done
	return l.err
}

// shutdown kills the query on the server (unless the server already ended
// it) and stops forwarding. It does not wait for the forwarder, so the
// forwarder itself may call it.
func (l *LiveQuery) shutdown() {
	l.once.Do(func() {
		close(l.stop)
		l.mu.Lock()
		ended := l.ended
		l.mu.Unlock()
		if ended {
			return
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(l.ctx), liveKillTimeout)
		defer cancel()
		if err := l.kill(ctx); err != nil {
			l.err = fmt.Errorf("surrealdb: kill live query %s: %w", l.id, err)
		}
	})
}

// forward converts SDK notifications and delivers them until the query ends.
func (l *LiveQuery) forward(src <-chan connection.Notification) {
	defer close(l.done)
	defer close(l.out)
	for {
		select {
		case <-l.stop:
			return
		case <-l.ctx.Done():
			l.shutdown()
			return
		case sn, ok := <-src:
			if !ok {
				// The SDK closed the channel: the query was killed or the
				// connection closed. Nothing is left to kill.
				l.markEnded()
				return
			}
			n := newLiveNotification(sn)
			if n.Action == LiveKilled {
				l.markEnded()
			}
			select {
			case l.out <- n:
			case <-l.stop:
				return
			case <-l.ctx.Done():
				l.shutdown()
				return
			}
			if n.Action == LiveKilled {
				return
			}
		}
	}
}

func (l *LiveQuery) markEnded() {
	l.mu.Lock()
	l.ended = true
	l.mu.Unlock()
}
