package gateway

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

type backupManifest struct {
	FormatVersion int       `json:"format_version"`
	SchemaVersion int       `json:"schema_version"`
	CreatedAt     time.Time `json:"created_at"`
	SHA256        string    `json:"sha256"`
}

// Backup writes a new private directory, not a copy of a potentially live WAL.
// The key is supplied separately and is never included in the snapshot.
func (v *Vault) Backup(ctx context.Context, directory string, key []byte) (err error) {
	if len(key) != 32 {
		return errors.New("backup key must be exactly 32 bytes")
	}
	directory, err = filepath.Abs(directory)
	if err != nil {
		return err
	}
	if err := os.Mkdir(directory, 0700); err != nil {
		return err
	}
	path := filepath.Join(directory, "vault.db")
	defer func() {
		if err != nil {
			err = errors.Join(err, removeSnapshotFiles(path),
				removeIfPresent(filepath.Join(directory, "manifest.json")), os.Remove(directory))
		}
	}()
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if _, err := v.conn.ExecContext(ctx, "ATTACH DATABASE ? AS snapshot KEY ?", path, hex.EncodeToString(key)); err != nil {
		return errors.New("cannot attach encrypted snapshot")
	}
	attached := true
	defer func() {
		if attached {
			cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, detachErr := v.conn.ExecContext(cleanupCtx, "DETACH DATABASE snapshot")
			err = errors.Join(err, detachErr)
		}
	}()
	tx, err := v.conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err := tx.QueryRowContext(ctx, "PRAGMA vault.user_version").Scan(&version); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "SELECT sqlcipher_export('snapshot', 'vault')"); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA snapshot.user_version=%d", version)); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if err := checkDatabaseIntegrity(ctx, v.conn, "snapshot"); err != nil {
		return err
	}
	if _, err := v.conn.ExecContext(ctx, "DETACH DATABASE snapshot"); err != nil {
		return err
	}
	attached = false
	file, err = os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	digest := sha256.New()
	_, copyErr := io.Copy(digest, file)
	err = errors.Join(copyErr, file.Sync(), file.Close())
	if err != nil {
		return err
	}
	manifest, err := json.Marshal(backupManifest{
		FormatVersion: 1, SchemaVersion: version, CreatedAt: time.Now().UTC(),
		SHA256: hex.EncodeToString(digest.Sum(nil)),
	})
	if err != nil {
		return err
	}
	file, err = os.OpenFile(filepath.Join(directory, "manifest.json"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(manifest)
	if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
		return err
	}
	return errors.Join(syncDirectory(directory), syncDirectory(filepath.Dir(directory)))
}

func RestoreVault(ctx context.Context, directory, destination string, key []byte) (err error) {
	if len(key) != 32 {
		return errors.New("database key must be exactly 32 bytes")
	}
	manifestFile, err := os.Open(filepath.Join(directory, "manifest.json"))
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(io.LimitReader(manifestFile, 4097))
	decoder.DisallowUnknownFields()
	var manifest backupManifest
	decodeErr := decoder.Decode(&manifest)
	var extra any
	if decodeErr == nil && !errors.Is(decoder.Decode(&extra), io.EOF) {
		decodeErr = errors.New("invalid backup manifest")
	}
	if err := errors.Join(decodeErr, manifestFile.Close()); err != nil {
		return err
	}
	checksum, err := hex.DecodeString(manifest.SHA256)
	if err != nil || len(checksum) != sha256.Size || manifest.FormatVersion != 1 ||
		manifest.SchemaVersion < 1 || manifest.SchemaVersion > vaultSchemaVersion || manifest.CreatedAt.IsZero() {
		return errors.New("unsupported or invalid backup manifest")
	}
	sourcePath := filepath.Join(directory, "vault.db")
	info, err := os.Lstat(sourcePath)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("snapshot must be a regular file")
	}
	for _, suffix := range []string{"-wal", "-journal"} {
		if _, err := os.Lstat(sourcePath + suffix); !os.IsNotExist(err) {
			return errors.New("snapshot has a journal or could not be inspected")
		}
	}
	source, err := os.Open(sourcePath)
	if err != nil {
		return err
	}
	defer source.Close()
	destination, err = filepath.Abs(destination)
	if err != nil {
		return err
	}
	if err := checkRestoreDestination(destination); err != nil {
		return err
	}
	stagingDir, err := os.MkdirTemp(filepath.Dir(destination), ".handsetbridge-restore-")
	if err != nil {
		return err
	}
	stagingPath := filepath.Join(stagingDir, "vault.db")
	defer func() {
		err = errors.Join(err, removeSnapshotFiles(stagingPath), os.Remove(stagingDir))
	}()
	file, err := os.OpenFile(stagingPath, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	digest := sha256.New()
	_, copyErr := io.Copy(io.MultiWriter(file, digest), source)
	if err := errors.Join(copyErr, file.Sync(), file.Close()); err != nil {
		return err
	}
	if !equalHash(checksum, digest.Sum(nil)) {
		return errors.New("backup checksum mismatch")
	}
	vault, err := openVault(ctx, stagingPath, key, false)
	if err != nil {
		return err
	}
	closed := false
	defer func() {
		if !closed {
			err = errors.Join(err, vault.Close())
		}
	}()
	if err := checkDatabaseIntegrity(ctx, vault.conn, "vault"); err != nil {
		return err
	}
	var version int
	if err := vault.conn.QueryRowContext(ctx, "PRAGMA vault.user_version").Scan(&version); err != nil {
		return err
	}
	if version != manifest.SchemaVersion {
		return errors.New("snapshot schema does not match manifest")
	}
	if err := migrateVault(ctx, vault.conn); err != nil {
		return err
	}
	if err := vault.reconcileRestoredAuthority(ctx); err != nil {
		return err
	}
	err = vault.Close()
	closed = true
	if err != nil {
		return err
	}
	file, err = os.OpenFile(stagingPath, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	if err := errors.Join(file.Sync(), file.Close()); err != nil {
		return err
	}
	if err := checkRestoreDestination(destination); err != nil {
		return err
	}
	// Publish only after authority reconciliation is durable. A crash before
	// this no-clobber link leaves no database at the requested destination.
	if err := os.Link(stagingPath, destination); err != nil {
		return err
	}
	return syncDirectory(filepath.Dir(destination))
}

func checkRestoreDestination(path string) error {
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		if _, err := os.Lstat(path + suffix); !os.IsNotExist(err) {
			return errors.New("restore requires a new destination without database sidecars")
		}
	}
	return nil
}

func (v *Vault) reconcileRestoredAuthority(ctx context.Context) error {
	tx, err := v.conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT command_id, state FROM vault.send_commands
		WHERE state IN ('queued', 'dispatched', 'submitted')`)
	if err != nil {
		return err
	}
	type pending struct{ id, state string }
	var commands []pending
	for rows.Next() {
		var command pending
		if err := rows.Scan(&command.id, &command.state); err != nil {
			rows.Close()
			return err
		}
		commands = append(commands, command)
	}
	err = errors.Join(rows.Err(), rows.Close())
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	for _, command := range commands {
		if err := transitionCommand(ctx, tx, command.id, command.state, "outcome-unknown",
			"restored snapshot; execution cannot be inferred; no automatic retry", now); err != nil {
			return err
		}
	}
	if err := settleContactEditsTx(ctx, tx, "restored snapshot; outcome cannot be inferred", now, ""); err != nil {
		return err
	}
	for _, query := range []string{
		"DELETE FROM vault.admin",
		"UPDATE vault.api_keys SET revoked=1",
		"UPDATE vault.device_credentials SET revoked=1",
		"UPDATE vault.send_commands SET dispatch_token_hash=NULL",
		"UPDATE vault.devices SET sync_state='restore-required'",
	} {
		if _, err := tx.ExecContext(ctx, query); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE vault.pairing_codes SET consumed_at=?
		WHERE consumed_at IS NULL`, now.Format(time.RFC3339Nano)); err != nil {
		return err
	}
	return tx.Commit()
}

func checkDatabaseIntegrity(ctx context.Context, conn *sql.Conn, schema string) error {
	if schema != "vault" && schema != "snapshot" {
		return errors.New("invalid integrity-check schema")
	}
	for _, check := range []string{"cipher_integrity_check", "integrity_check", "foreign_key_check"} {
		rows, err := conn.QueryContext(ctx, "PRAGMA "+schema+"."+check)
		if err != nil {
			return err
		}
		count := 0
		for rows.Next() {
			count++
			var result string
			if check != "integrity_check" || rows.Scan(&result) != nil || result != "ok" {
				rows.Close()
				return errors.New("encrypted database integrity check failed")
			}
		}
		err = errors.Join(rows.Err(), rows.Close())
		if err != nil {
			return err
		}
		if check == "integrity_check" && count != 1 {
			return errors.New("encrypted database integrity check returned no confirmation")
		}
	}
	return nil
}

func removeSnapshotFiles(path string) error {
	var err error
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		err = errors.Join(err, removeIfPresent(path+suffix))
	}
	return err
}

func removeIfPresent(path string) error {
	err := os.Remove(path)
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

func syncDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}
