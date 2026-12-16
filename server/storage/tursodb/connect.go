package tursodb

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"strings"

	"github.com/pocketbase/dbx"
	turso "turso.tech/database/tursogo"
)

// Connect opens a Pebble database using Turso's Go driver. CDC is enabled on
// every physical pooled connection so writes made through any Pebble path are
// visible to the realtime change feed.
func Connect(path string) (*dbx.DB, error) {
	connector, err := newConnector(path)
	if err != nil {
		return nil, err
	}
	return dbx.NewFromDB(sql.OpenDB(cdcConnector{inner: connector}), "turso"), nil
}

// OpenInternal opens the same Turso database for derived state and CDC reads.
func OpenInternal(path string) (*sql.DB, error) {
	connector, err := newConnector(path)
	if err != nil {
		return nil, err
	}
	db := sql.OpenDB(internalConnector{connector})
	db.SetMaxOpenConns(1)
	return db, nil
}

type internalConnector struct{ driver.Connector }

func (c internalConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	internal, ok := conn.(internalDriverConn)
	if !ok {
		_ = conn.Close()
		return nil, fmt.Errorf("Turso connection does not support internal transactions")
	}
	return internalConn{internal}, nil
}

type internalDriverConn interface {
	driver.Conn
	driver.ConnBeginTx
	driver.ConnPrepareContext
	driver.ExecerContext
	driver.QueryerContext
	driver.Pinger
}

type internalConn struct{ internalDriverConn }

func (c internalConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Let database/sql own cancellation of the transaction once BEGIN has run.
	// The Turso driver can otherwise cancel BEGIN while stepping the statement.
	return c.internalDriverConn.BeginTx(context.WithoutCancel(ctx), opts)
}

func newConnector(path string) (driver.Connector, error) {
	if strings.Contains(path, "?") {
		return nil, fmt.Errorf("database path contains unsupported '?' character")
	}
	return turso.NewConnector(path + "?_busy_timeout=10000")
}

type cdcConnector struct{ inner driver.Connector }

func (c cdcConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.inner.Connect(ctx)
	if err != nil {
		return nil, err
	}
	execer, ok := conn.(driver.ExecerContext)
	if !ok {
		_ = conn.Close()
		return nil, fmt.Errorf("Turso connection does not support CDC initialization")
	}
	// Full images are needed to recover Pebble's text record ID (Turso's CDC
	// id column is SQLite rowid) and to detect rows leaving a subscription.
	if _, err := execer.ExecContext(ctx, "PRAGMA capture_data_changes_conn('full,turso_cdc')", nil); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("enable Turso CDC on database connection: %w", err)
	}
	return conn, nil
}

func (c cdcConnector) Driver() driver.Driver { return c.inner.Driver() }
