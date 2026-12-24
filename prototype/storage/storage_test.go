package storage_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/mattn/go-sqlite3"
)

// Keep the driver's pre-key initialization off disk. Pin the connection:
// SQLite attachments and their keys are connection-local, not pool-wide.
func connection(t *testing.T) *sql.Conn {
	t.Helper()
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func TestEncryptedFTSWALAndOfflineRestore(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "vault.db")
	key := rand.Text()
	conn := connection(t)
	var version string
	if err := conn.QueryRowContext(ctx, "PRAGMA cipher_version").Scan(&version); err != nil {
		t.Fatalf("SQLCipher required; plain SQLite is not a fallback: %v", err)
	}
	if !strings.HasPrefix(version, "4.21.0 ") && version != "4.21.0" {
		t.Fatalf("unexpected SQLCipher build: %s", version)
	}
	var fts5, tempOnly int
	if err := conn.QueryRowContext(ctx, `SELECT sqlite_compileoption_used('ENABLE_FTS5'),
		sqlite_compileoption_used('TEMP_STORE=3')`).Scan(&fts5, &tempOnly); err != nil || fts5 != 1 || tempOnly != 1 {
		t.Fatalf("required options: FTS5=%d TEMP_STORE=3:%d, err=%v", fts5, tempOnly, err)
	}
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := conn.ExecContext(ctx, statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("ATTACH DATABASE ? AS vault KEY ?", path, key)
	var journal string
	if err := conn.QueryRowContext(ctx, "PRAGMA vault.journal_mode=WAL").Scan(&journal); err != nil || journal != "wal" {
		t.Fatalf("journal mode=%s err=%v", journal, err)
	}
	exec("PRAGMA wal_autocheckpoint=0")
	exec("CREATE VIRTUAL TABLE vault.messages USING fts5(owner UNINDEXED, body)")
	canary := "unmistakable" + strings.ToLower(rand.Text())
	exec("INSERT INTO vault.messages(owner,body) VALUES(?,?), (?,?)",
		"a", "household "+canary, "b", "household unrelated")
	checkSearch := func(c *sql.Conn) {
		t.Helper()
		var text string
		err := c.QueryRowContext(ctx,
			"SELECT body FROM vault.messages WHERE messages MATCH ? AND owner=?", "household", "a").Scan(&text)
		if err != nil || text != "household "+canary {
			t.Fatalf("fixture search/restore mismatch, err=%v", err)
		}
		var count int
		err = c.QueryRowContext(ctx,
			"SELECT count(*) FROM vault.messages WHERE messages MATCH ? AND owner=?", canary, "b").Scan(&count)
		if err != nil || count != 0 {
			t.Fatalf("foreign fixture search returned %d, err=%v", count, err)
		}
	}
	checkSearch(conn)
	readSealed := func(file string) []byte {
		t.Helper()
		data, err := os.ReadFile(file)
		if err != nil || len(data) < 64 || bytes.Contains(data, []byte(canary)) ||
			bytes.HasPrefix(data, []byte("SQLite format 3\x00")) {
			t.Fatalf("expected nonempty sealed %s without plaintext canary, err=%v", filepath.Base(file), err)
		}
		return data
	}
	readSealed(path)
	readSealed(path + "-wal")
	exec("DETACH DATABASE vault")
	// Offline copy of a closed DB only. Never copy a live DB without its WAL.
	backup := filepath.Join(dir, "restored.db")
	if err := os.WriteFile(backup, readSealed(path), 0600); err != nil {
		t.Fatal(err)
	}
	restored := connection(t)
	_, err := restored.ExecContext(ctx, "ATTACH DATABASE ? AS vault KEY ?", backup, rand.Text())
	var sqliteError sqlite3.Error
	if !errors.As(err, &sqliteError) || sqliteError.Code != sqlite3.ErrNotADB {
		t.Fatalf("expected wrong-key rejection, got %v", err)
	}
	if _, err := restored.ExecContext(ctx, "ATTACH DATABASE ? AS vault KEY ?", backup, key); err != nil {
		t.Fatal(err)
	}
	checkSearch(restored)
	t.Logf("%s/%s SQLCipher %s: encrypted FTS5, live WAL and keyed offline restore passed",
		runtime.GOOS, runtime.GOARCH, version)
}
