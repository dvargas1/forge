package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	_ "modernc.org/sqlite"

	"github.com/dvargas1/forge/internal/model"
	"github.com/dvargas1/forge/internal/store"
)

const timeFormat = time.RFC3339Nano

// Store implements store.Store backed by embedded pure-Go SQLite.
type Store struct {
	db *sql.DB
}

// Open opens (or creates) a SQLite database at path and applies schema migrations.
func Open(path string) (*Store, error) {
	if path == "" {
		return nil, errors.New("sqlite db path must not be empty")
	}
	if path != ":memory:" {
		dir := filepath.Dir(path)
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return nil, fmt.Errorf("create sqlite dir %s: %w", dir, err)
		}
	}

	dsn := path
	if !strings.Contains(dsn, "?") {
		dsn += "?_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)&_pragma=busy_timeout(5000)"
	}

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite %s: %w", path, err)
	}
	// Keep single writer pool to avoid SQLITE_BUSY under concurrent calls.
	db.SetMaxOpenConns(1)

	s := &Store{db: db}
	if err := s.migrate(context.Background()); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate sqlite: %w", err)
	}
	return s, nil
}

// Close closes the underlying database handle.
func (s *Store) Close() error {
	return s.db.Close()
}

var migrations = []struct {
	version int
	sql     string
}{
	{
		version: 1,
		sql: `
CREATE TABLE IF NOT EXISTS meta (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS destinations (
	id            TEXT PRIMARY KEY,
	name          TEXT NOT NULL UNIQUE,
	river_label   TEXT NOT NULL UNIQUE,
	type          TEXT NOT NULL,
	url           TEXT NOT NULL,
	protocol      TEXT NOT NULL DEFAULT '',
	auth_type     TEXT NOT NULL DEFAULT 'none',
	username      TEXT NOT NULL DEFAULT '',
	secret_path   TEXT NOT NULL DEFAULT '',
	secret_sha256 TEXT NOT NULL DEFAULT '',
	tls_insecure  INTEGER NOT NULL DEFAULT 0,
	headers_json  TEXT NOT NULL DEFAULT '{}',
	created_at    TEXT NOT NULL,
	updated_at    TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS integrations (
	id          TEXT PRIMARY KEY,
	name        TEXT NOT NULL UNIQUE,
	type        TEXT NOT NULL,
	enabled     INTEGER NOT NULL DEFAULT 1,
	target_expr TEXT NOT NULL DEFAULT '*',
	params_json TEXT NOT NULL,
	created_at  TEXT NOT NULL,
	updated_at  TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS raw_blocks (
	id          TEXT PRIMARY KEY,
	name        TEXT NOT NULL UNIQUE,
	enabled     INTEGER NOT NULL DEFAULT 1,
	target_expr TEXT NOT NULL DEFAULT '*',
	content     TEXT NOT NULL,
	created_at  TEXT NOT NULL,
	updated_at  TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS opaque_blocks (
	id          TEXT PRIMARY KEY,
	position    INTEGER NOT NULL,
	content     TEXT NOT NULL,
	source_note TEXT NOT NULL DEFAULT '',
	updated_at  TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS revisions (
	id              INTEGER PRIMARY KEY AUTOINCREMENT,
	created_at      TEXT NOT NULL,
	action          TEXT NOT NULL,
	status          TEXT NOT NULL,
	message         TEXT NOT NULL DEFAULT '',
	rendered_config TEXT NOT NULL,
	sha256          TEXT NOT NULL,
	snapshot_json   TEXT NOT NULL,
	backup_path     TEXT NOT NULL DEFAULT '',
	error_message   TEXT NOT NULL DEFAULT ''
);
`,
	},
}

func (s *Store) migrate(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version    INTEGER PRIMARY KEY,
			applied_at TEXT NOT NULL
		);
	`); err != nil {
		return err
	}

	for _, m := range migrations {
		var count int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM schema_migrations WHERE version = ?`, m.version).Scan(&count); err != nil {
			return err
		}
		if count > 0 {
			continue
		}
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, m.sql); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("apply migration %d: %w", m.version, err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(version, applied_at) VALUES(?, ?)`, m.version, time.Now().UTC().Format(timeFormat)); err != nil {
			_ = tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

func mapConstraintErr(err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	if strings.Contains(msg, "UNIQUE constraint failed") || strings.Contains(msg, "constraint failed: UNIQUE") {
		return fmt.Errorf("%w: %v", store.ErrAlreadyExists, err)
	}
	return err
}

func (s *Store) GetMeta(ctx context.Context, key string) (string, error) {
	var val string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, key).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) {
		return "", store.ErrNotFound
	}
	return val, err
}

func (s *Store) SetMeta(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO meta(key, value) VALUES(?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value
	`, key, value)
	return err
}

func (s *Store) CreateDestination(ctx context.Context, d *model.Destination) error {
	now := time.Now().UTC()
	if d.ID == "" {
		d.ID = uuid.NewString()
	}
	if d.CreatedAt.IsZero() {
		d.CreatedAt = now
	}
	d.UpdatedAt = now
	headersJSON, err := marshalHeaders(d.Headers)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO destinations(
			id, name, river_label, type, url, protocol, auth_type, username,
			secret_path, secret_sha256, tls_insecure, headers_json, created_at, updated_at
		) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, d.ID, d.Name, d.RiverLabel, string(d.Type), d.URL, string(d.Protocol), string(d.AuthType),
		d.Username, d.SecretPath, d.SecretSHA256, boolToInt(d.TLSInsecure), headersJSON,
		d.CreatedAt.UTC().Format(timeFormat), d.UpdatedAt.UTC().Format(timeFormat))
	return mapConstraintErr(err)
}

func (s *Store) UpdateDestination(ctx context.Context, d *model.Destination) error {
	d.UpdatedAt = time.Now().UTC()
	headersJSON, err := marshalHeaders(d.Headers)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE destinations SET
			river_label = ?, type = ?, url = ?, protocol = ?, auth_type = ?, username = ?,
			secret_path = ?, secret_sha256 = ?, tls_insecure = ?, headers_json = ?, updated_at = ?
		WHERE name = ?
	`, d.RiverLabel, string(d.Type), d.URL, string(d.Protocol), string(d.AuthType),
		d.Username, d.SecretPath, d.SecretSHA256, boolToInt(d.TLSInsecure), headersJSON,
		d.UpdatedAt.UTC().Format(timeFormat), d.Name)
	if err != nil {
		return mapConstraintErr(err)
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if rows == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (s *Store) DeleteDestination(ctx context.Context, name string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM destinations WHERE name = ?`, name)
	if err != nil {
		return err
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if rows == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (s *Store) GetDestinationByName(ctx context.Context, name string) (*model.Destination, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, name, river_label, type, url, protocol, auth_type, username,
		       secret_path, secret_sha256, tls_insecure, headers_json, created_at, updated_at
		FROM destinations WHERE name = ?
	`, name)
	d, err := scanDestination(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return d, nil
}

func (s *Store) ListDestinations(ctx context.Context) ([]model.Destination, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, river_label, type, url, protocol, auth_type, username,
		       secret_path, secret_sha256, tls_insecure, headers_json, created_at, updated_at
		FROM destinations ORDER BY name ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []model.Destination
	for rows.Next() {
		d, err := scanDestination(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *d)
	}
	return out, rows.Err()
}

func (s *Store) CreateIntegration(ctx context.Context, i *model.Integration) error {
	now := time.Now().UTC()
	if i.ID == "" {
		i.ID = uuid.NewString()
	}
	if i.TargetExpr == "" {
		i.TargetExpr = "*"
	}
	if i.CreatedAt.IsZero() {
		i.CreatedAt = now
	}
	i.UpdatedAt = now
	params := string(i.Params)
	if params == "" {
		params = "{}"
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO integrations(id, name, type, enabled, target_expr, params_json, created_at, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?)
	`, i.ID, i.Name, i.Type, boolToInt(i.Enabled), i.TargetExpr, params,
		i.CreatedAt.UTC().Format(timeFormat), i.UpdatedAt.UTC().Format(timeFormat))
	return mapConstraintErr(err)
}

func (s *Store) UpdateIntegration(ctx context.Context, i *model.Integration) error {
	i.UpdatedAt = time.Now().UTC()
	if i.TargetExpr == "" {
		i.TargetExpr = "*"
	}
	params := string(i.Params)
	if params == "" {
		params = "{}"
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE integrations SET type = ?, enabled = ?, target_expr = ?, params_json = ?, updated_at = ?
		WHERE name = ?
	`, i.Type, boolToInt(i.Enabled), i.TargetExpr, params, i.UpdatedAt.UTC().Format(timeFormat), i.Name)
	if err != nil {
		return mapConstraintErr(err)
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if rows == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (s *Store) DeleteIntegration(ctx context.Context, name string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM integrations WHERE name = ?`, name)
	if err != nil {
		return err
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if rows == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (s *Store) GetIntegrationByName(ctx context.Context, name string) (*model.Integration, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, name, type, enabled, target_expr, params_json, created_at, updated_at
		FROM integrations WHERE name = ?
	`, name)
	i, err := scanIntegration(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return i, nil
}

func (s *Store) ListIntegrations(ctx context.Context) ([]model.Integration, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, type, enabled, target_expr, params_json, created_at, updated_at
		FROM integrations ORDER BY name ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []model.Integration
	for rows.Next() {
		i, err := scanIntegration(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *i)
	}
	return out, rows.Err()
}

func (s *Store) CreateRawBlock(ctx context.Context, b *model.RawBlock) error {
	now := time.Now().UTC()
	if b.ID == "" {
		b.ID = uuid.NewString()
	}
	if b.TargetExpr == "" {
		b.TargetExpr = "*"
	}
	if b.CreatedAt.IsZero() {
		b.CreatedAt = now
	}
	b.UpdatedAt = now
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO raw_blocks(id, name, enabled, target_expr, content, created_at, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?)
	`, b.ID, b.Name, boolToInt(b.Enabled), b.TargetExpr, b.Content,
		b.CreatedAt.UTC().Format(timeFormat), b.UpdatedAt.UTC().Format(timeFormat))
	return mapConstraintErr(err)
}

func (s *Store) UpdateRawBlock(ctx context.Context, b *model.RawBlock) error {
	b.UpdatedAt = time.Now().UTC()
	if b.TargetExpr == "" {
		b.TargetExpr = "*"
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE raw_blocks SET enabled = ?, target_expr = ?, content = ?, updated_at = ?
		WHERE name = ?
	`, boolToInt(b.Enabled), b.TargetExpr, b.Content, b.UpdatedAt.UTC().Format(timeFormat), b.Name)
	if err != nil {
		return mapConstraintErr(err)
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if rows == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (s *Store) DeleteRawBlock(ctx context.Context, name string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM raw_blocks WHERE name = ?`, name)
	if err != nil {
		return err
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if rows == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (s *Store) GetRawBlockByName(ctx context.Context, name string) (*model.RawBlock, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, name, enabled, target_expr, content, created_at, updated_at
		FROM raw_blocks WHERE name = ?
	`, name)
	b, err := scanRawBlock(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return b, nil
}

func (s *Store) ListRawBlocks(ctx context.Context) ([]model.RawBlock, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, enabled, target_expr, content, created_at, updated_at
		FROM raw_blocks ORDER BY name ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []model.RawBlock
	for rows.Next() {
		b, err := scanRawBlock(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *b)
	}
	return out, rows.Err()
}

func (s *Store) ReplaceOpaqueBlocks(ctx context.Context, blocks []model.OpaqueBlock) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM opaque_blocks`); err != nil {
		_ = tx.Rollback()
		return err
	}
	now := time.Now().UTC().Format(timeFormat)
	for idx, b := range blocks {
		id := b.ID
		if id == "" {
			id = uuid.NewString()
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO opaque_blocks(id, position, content, source_note, updated_at)
			VALUES(?, ?, ?, ?, ?)
		`, id, idx, b.Content, b.SourceNote, now); err != nil {
			_ = tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) ListOpaqueBlocks(ctx context.Context) ([]model.OpaqueBlock, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, position, content, source_note, updated_at
		FROM opaque_blocks ORDER BY position ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []model.OpaqueBlock
	for rows.Next() {
		var b model.OpaqueBlock
		var updatedStr string
		if err := rows.Scan(&b.ID, &b.Position, &b.Content, &b.SourceNote, &updatedStr); err != nil {
			return nil, err
		}
		b.UpdatedAt = parseTime(updatedStr)
		out = append(out, b)
	}
	return out, rows.Err()
}

func (s *Store) CreateRevision(ctx context.Context, r *model.Revision) (int64, error) {
	if r.CreatedAt.IsZero() {
		r.CreatedAt = time.Now().UTC()
	}
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO revisions(
			created_at, action, status, message, rendered_config, sha256,
			snapshot_json, backup_path, error_message
		) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, r.CreatedAt.UTC().Format(timeFormat), string(r.Action), string(r.Status),
		r.Message, r.RenderedConfig, r.SHA256, r.SnapshotJSON, r.BackupPath, r.ErrorMessage)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	r.ID = id
	return id, nil
}

func (s *Store) GetRevision(ctx context.Context, id int64) (*model.Revision, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, created_at, action, status, message, rendered_config, sha256,
		       snapshot_json, backup_path, error_message
		FROM revisions WHERE id = ?
	`, id)
	r, err := scanRevision(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return r, nil
}

func (s *Store) ListRevisions(ctx context.Context, limit int) ([]model.Revision, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, created_at, action, status, message, rendered_config, sha256,
		       snapshot_json, backup_path, error_message
		FROM revisions ORDER BY id DESC LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []model.Revision
	for rows.Next() {
		r, err := scanRevision(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

func (s *Store) GetLatestAppliedRevision(ctx context.Context) (*model.Revision, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, created_at, action, status, message, rendered_config, sha256,
		       snapshot_json, backup_path, error_message
		FROM revisions WHERE status = ? ORDER BY id DESC LIMIT 1
	`, string(model.RevisionStatusApplied))
	r, err := scanRevision(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return r, nil
}

func (s *Store) RestoreSnapshot(ctx context.Context, snap model.StateSnapshot) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		if tx != nil {
			_ = tx.Rollback()
		}
	}()

	for _, tbl := range []string{"destinations", "integrations", "raw_blocks", "opaque_blocks"} {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+tbl); err != nil {
			return err
		}
	}

	now := time.Now().UTC()
	for _, d := range snap.Destinations {
		id := d.ID
		if id == "" {
			id = uuid.NewString()
		}
		created := d.CreatedAt
		if created.IsZero() {
			created = now
		}
		updated := d.UpdatedAt
		if updated.IsZero() {
			updated = now
		}
		headersJSON, err := marshalHeaders(d.Headers)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO destinations(
				id, name, river_label, type, url, protocol, auth_type, username,
				secret_path, secret_sha256, tls_insecure, headers_json, created_at, updated_at
			) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, id, d.Name, d.RiverLabel, string(d.Type), d.URL, string(d.Protocol), string(d.AuthType),
			d.Username, d.SecretPath, d.SecretSHA256, boolToInt(d.TLSInsecure), headersJSON,
			created.UTC().Format(timeFormat), updated.UTC().Format(timeFormat)); err != nil {
			return mapConstraintErr(err)
		}
	}

	for _, i := range snap.Integrations {
		id := i.ID
		if id == "" {
			id = uuid.NewString()
		}
		target := i.TargetExpr
		if target == "" {
			target = "*"
		}
		params := string(i.Params)
		if params == "" {
			params = "{}"
		}
		created := i.CreatedAt
		if created.IsZero() {
			created = now
		}
		updated := i.UpdatedAt
		if updated.IsZero() {
			updated = now
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO integrations(id, name, type, enabled, target_expr, params_json, created_at, updated_at)
			VALUES(?, ?, ?, ?, ?, ?, ?, ?)
		`, id, i.Name, i.Type, boolToInt(i.Enabled), target, params,
			created.UTC().Format(timeFormat), updated.UTC().Format(timeFormat)); err != nil {
			return mapConstraintErr(err)
		}
	}

	for _, b := range snap.RawBlocks {
		id := b.ID
		if id == "" {
			id = uuid.NewString()
		}
		target := b.TargetExpr
		if target == "" {
			target = "*"
		}
		created := b.CreatedAt
		if created.IsZero() {
			created = now
		}
		updated := b.UpdatedAt
		if updated.IsZero() {
			updated = now
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO raw_blocks(id, name, enabled, target_expr, content, created_at, updated_at)
			VALUES(?, ?, ?, ?, ?, ?, ?)
		`, id, b.Name, boolToInt(b.Enabled), target, b.Content,
			created.UTC().Format(timeFormat), updated.UTC().Format(timeFormat)); err != nil {
			return mapConstraintErr(err)
		}
	}

	for idx, o := range snap.OpaqueBlocks {
		id := o.ID
		if id == "" {
			id = uuid.NewString()
		}
		updated := o.UpdatedAt
		if updated.IsZero() {
			updated = now
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO opaque_blocks(id, position, content, source_note, updated_at)
			VALUES(?, ?, ?, ?, ?)
		`, id, idx, o.Content, o.SourceNote, updated.UTC().Format(timeFormat)); err != nil {
			return err
		}
	}

	if err := tx.Commit(); err != nil {
		return err
	}
	tx = nil
	return nil
}

type scanner interface {
	Scan(dest ...any) error
}

func scanDestination(row scanner) (*model.Destination, error) {
	var d model.Destination
	var typ, proto, auth, headersJSON, createdStr, updatedStr string
	var tlsInt int
	if err := row.Scan(
		&d.ID, &d.Name, &d.RiverLabel, &typ, &d.URL, &proto, &auth, &d.Username,
		&d.SecretPath, &d.SecretSHA256, &tlsInt, &headersJSON, &createdStr, &updatedStr,
	); err != nil {
		return nil, err
	}
	d.Type = model.DestinationType(typ)
	d.Protocol = model.OTLPProtocol(proto)
	d.AuthType = model.AuthType(auth)
	d.TLSInsecure = tlsInt != 0
	if headersJSON != "" && headersJSON != "{}" {
		if err := json.Unmarshal([]byte(headersJSON), &d.Headers); err != nil {
			return nil, fmt.Errorf("unmarshal destination headers: %w", err)
		}
	}
	d.CreatedAt = parseTime(createdStr)
	d.UpdatedAt = parseTime(updatedStr)
	return &d, nil
}

func scanIntegration(row scanner) (*model.Integration, error) {
	var i model.Integration
	var enabledInt int
	var paramsStr, createdStr, updatedStr string
	if err := row.Scan(&i.ID, &i.Name, &i.Type, &enabledInt, &i.TargetExpr, &paramsStr, &createdStr, &updatedStr); err != nil {
		return nil, err
	}
	i.Enabled = enabledInt != 0
	i.Params = json.RawMessage(paramsStr)
	i.CreatedAt = parseTime(createdStr)
	i.UpdatedAt = parseTime(updatedStr)
	return &i, nil
}

func scanRawBlock(row scanner) (*model.RawBlock, error) {
	var b model.RawBlock
	var enabledInt int
	var createdStr, updatedStr string
	if err := row.Scan(&b.ID, &b.Name, &enabledInt, &b.TargetExpr, &b.Content, &createdStr, &updatedStr); err != nil {
		return nil, err
	}
	b.Enabled = enabledInt != 0
	b.CreatedAt = parseTime(createdStr)
	b.UpdatedAt = parseTime(updatedStr)
	return &b, nil
}

func scanRevision(row scanner) (*model.Revision, error) {
	var r model.Revision
	var createdStr, actionStr, statusStr string
	if err := row.Scan(
		&r.ID, &createdStr, &actionStr, &statusStr, &r.Message, &r.RenderedConfig,
		&r.SHA256, &r.SnapshotJSON, &r.BackupPath, &r.ErrorMessage,
	); err != nil {
		return nil, err
	}
	r.CreatedAt = parseTime(createdStr)
	r.Action = model.RevisionAction(actionStr)
	r.Status = model.RevisionStatus(statusStr)
	return &r, nil
}

func marshalHeaders(h map[string]string) (string, error) {
	if len(h) == 0 {
		return "{}", nil
	}
	b, err := json.Marshal(h)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func parseTime(s string) time.Time {
	t, err := time.Parse(timeFormat, s)
	if err != nil {
		return time.Time{}
	}
	return t
}
