package surrealdb

import (
	"context"
	"fmt"
	"net/url"
	"time"

	"github.com/dailaim/surrealdb-gorm/v2/types"
	"github.com/surrealdb/surrealdb.go/v2"
	sdkModels "github.com/surrealdb/surrealdb.go/v2/pkg/models"
	"gorm.io/gorm"
)

// Open returns a new SurrealDB dialector for GORM from a DSN string, e.g.
// "ws://localhost:8000/rpc?namespace=test&database=test&username=root&password=root".
func Open(dsn string) gorm.Dialector {
	return &Dialector{DSN: dsn}
}

// Config describes a SurrealDB connection with explicit fields instead of a DSN
// query string, so credentials aren't embedded in a URL that may leak into logs.
type Config struct {
	// Endpoint is the SurrealDB RPC endpoint, e.g. "ws://localhost:8000/rpc".
	Endpoint string
	// Namespace and Database select the working namespace/database (USE).
	Namespace string
	Database  string
	// Username and Password are the signin credentials.
	Username string
	Password string
	// ReconnectInterval tunes the auto-reconnecting WebSocket connection: 0 uses
	// the default (5s), a positive value sets the reconnect check interval, and a
	// negative value disables reconnection.
	ReconnectInterval time.Duration
}

// New returns a GORM dialector from an explicit Config. Prefer this over Open
// when you don't want credentials embedded in a DSN string.
//
//	db, err := gorm.Open(surrealdb.New(surrealdb.Config{
//	    Endpoint:  "ws://localhost:8000/rpc",
//	    Namespace: "test",
//	    Database:  "test",
//	    Username:  "root",
//	    Password:  "root",
//	}), &gorm.Config{})
func New(cfg Config) gorm.Dialector {
	return &Dialector{DSN: cfg.dsn(), ReconnectInterval: cfg.ReconnectInterval}
}

// dsn assembles the DSN string that Dialector.Initialize expects, URL-encoding
// the credentials. Namespace/database/username/password are carried as query
// parameters, matching the format accepted by Open.
func (c Config) dsn() string {
	u, err := url.Parse(c.Endpoint)
	if err != nil || u.Scheme == "" {
		// Best-effort fallback: Initialize will surface a clear parse/connect error.
		u = &url.URL{Path: c.Endpoint}
	}
	q := u.Query()
	q.Set("namespace", c.Namespace)
	q.Set("database", c.Database)
	q.Set("username", c.Username)
	q.Set("password", c.Password)
	u.RawQuery = q.Encode()
	return u.String()
}

// DialectorOf returns the SurrealDB *Dialector behind db, for the few
// operations that need it directly (ExplainQuery, raw SDK calls via its Conn).
// It works on any *gorm.DB derived from a gorm.Open(surrealdb.Open(...)) call,
// including transaction handles. It panics if db was not opened with this
// driver.
//
//	plan, err := surrealdb.DialectorOf(db).ExplainQuery(ctx, "SELECT * FROM users")
func DialectorOf(db *gorm.DB) *Dialector {
	d, err := dialectorOf(db)
	if err != nil {
		panic(err)
	}
	return d
}

// dialectorOf is the non-panicking form of DialectorOf.
func dialectorOf(db *gorm.DB) (*Dialector, error) {
	if db == nil {
		return nil, fmt.Errorf("surrealdb: nil *gorm.DB")
	}
	d, ok := db.Dialector.(*Dialector)
	if !ok || d == nil {
		return nil, fmt.Errorf("surrealdb: *gorm.DB was not opened with the SurrealDB driver (dialector is %T); use gorm.Open(surrealdb.Open(dsn), ...)", db.Dialector)
	}
	return d, nil
}

// MigratorOf returns db's migrator with all the SurrealDB-specific helpers
// (DefineEvent, AlterField, DefineBucket, DefineAnalyzer, ...), bound to db's
// context. It panics if db was not opened with this driver.
//
//	m := surrealdb.MigratorOf(db.WithContext(ctx))
//	err := m.DefineEvent("users", "audit", surrealdb.EventOptions{...})
func MigratorOf(db *gorm.DB) Migrator {
	if _, err := dialectorOf(db); err != nil {
		panic(err)
	}
	m, ok := db.Migrator().(Migrator)
	if !ok {
		panic(fmt.Sprintf("surrealdb: unexpected migrator type %T; was db opened with surrealdb.Open?", db.Migrator()))
	}
	return m
}

// Relate creates the edge from -> edge -> to with SurrealDB's native RELATE
// statement and returns the created edge record. data sets fields on the edge
// and may be nil; its values are converted like any other bound parameter
// (time.Time, types.Duration, ... nested in maps and slices included).
//
// The context comes from db (db.WithContext(ctx)). Called with the tx handle
// inside db.Transaction(...), the edge is created inside that transaction.
//
//	err := db.Transaction(func(tx *gorm.DB) error {
//		_, err := surrealdb.Relate(tx, alice.ID, "follows", bob.ID,
//			map[string]any{"since": time.Now()})
//		return err
//	})
func Relate(db *gorm.DB, from *types.RecordID, edge string, to *types.RecordID, data map[string]any) (map[string]any, error) {
	d, err := dialectorOf(db)
	if err != nil {
		return nil, err
	}
	if from == nil || to == nil {
		return nil, fmt.Errorf("surrealdb: Relate needs non-nil from and to record ids")
	}
	if edge == "" {
		return nil, fmt.Errorf("surrealdb: Relate needs an edge table name")
	}
	var payload map[string]any
	if data != nil {
		payload = make(map[string]any, len(data))
		for k, v := range data {
			payload[k] = types.ToSDKValue(v)
		}
	}
	rel := &surrealdb.Relationship{
		In:       from.RecordID,
		Out:      to.RecordID,
		Relation: sdkModels.Table(edge),
		Data:     payload,
	}

	ctx := context.Background()
	if db.Statement != nil && db.Statement.Context != nil {
		ctx = db.Statement.Context
	}
	var res *map[string]any
	if txConn, ok := txFromStatement(db); ok {
		res, err = surrealdb.Relate[map[string]any](ctx, txConn.SDKTx(), rel)
	} else {
		if d.Conn == nil {
			return nil, fmt.Errorf("surrealdb: connection not initialized")
		}
		res, err = surrealdb.Relate[map[string]any](ctx, d.Conn, rel)
	}
	if err != nil {
		return nil, err
	}
	if res == nil {
		return nil, nil
	}
	return *res, nil
}
