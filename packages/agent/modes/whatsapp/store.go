package whatsapp

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"

	_ "github.com/ncruces/go-sqlite3/driver"
	_ "github.com/ncruces/go-sqlite3/embed"
	"go.mau.fi/whatsmeow/store/sqlstore"
	waLog "go.mau.fi/whatsmeow/util/log"
)

// StoreDir returns the directory holding the whatsmeow session store.
func StoreDir(zotHome string) string {
	return filepath.Join(zotHome, "whatsapp")
}

// StorePath returns the path to the session database. It holds the
// device identity keys, so it must stay private (mode 0600).
func StorePath(zotHome string) string {
	return filepath.Join(StoreDir(zotHome), "store.db")
}

// OpenStore opens (creating if needed) the whatsmeow SQL store backed
// by the pure-Go sqlite driver zot already ships
// (github.com/ncruces/go-sqlite3 — no CGO, so release builds stay
// static). The caller owns the returned *sql.DB and must Close it;
// the container keeps using it for the lifetime of the client.
func OpenStore(ctx context.Context, zotHome string, log waLog.Logger) (*sql.DB, *sqlstore.Container, error) {
	if err := os.MkdirAll(StoreDir(zotHome), 0o700); err != nil {
		return nil, nil, fmt.Errorf("create whatsapp store dir: %w", err)
	}
	db, err := sql.Open("sqlite3", "file:"+StorePath(zotHome)+"?_foreign_keys=on")
	if err != nil {
		return nil, nil, fmt.Errorf("open whatsapp store: %w", err)
	}
	// Single connection: whatsmeow's store is not safe under concurrent
	// writers from several pooled connections, and one connection is
	// plenty for a single-device bot.
	db.SetMaxOpenConns(1)
	container := sqlstore.NewWithDB(db, "sqlite3", log)
	if err := container.Upgrade(ctx); err != nil {
		_ = db.Close()
		return nil, nil, fmt.Errorf("upgrade whatsapp store: %w", err)
	}
	// The store holds long-term identity keys; keep it private even if
	// the process umask is permissive.
	_ = os.Chmod(StorePath(zotHome), 0o600)
	return db, container, nil
}
