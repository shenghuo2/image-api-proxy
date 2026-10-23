package proxy

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"

	_ "modernc.org/sqlite"
)

type stateDB struct{ db *sql.DB }

const stateSchemaVersion = 4

var stateTables = []string{
	"CREATE TABLE meta (name TEXT PRIMARY KEY, value TEXT NOT NULL)",
	"CREATE TABLE keys (id TEXT PRIMARY KEY, data BLOB NOT NULL)",
	"CREATE TABLE accounts (id TEXT PRIMARY KEY, data BLOB NOT NULL)",
	"CREATE TABLE settings (id INTEGER PRIMARY KEY CHECK(id=1), data BLOB NOT NULL)",
	"CREATE TABLE jobs (id TEXT PRIMARY KEY, data BLOB NOT NULL)",
	"CREATE TABLE archive_work (id TEXT PRIMARY KEY, data BLOB NOT NULL, created_at INTEGER NOT NULL)",
	"CREATE TABLE images (id TEXT PRIMARY KEY, group_id TEXT NOT NULL, key_id TEXT NOT NULL, key_name TEXT NOT NULL, ip TEXT NOT NULL, created_at INTEGER NOT NULL, bytes INTEGER NOT NULL, original TEXT NOT NULL, thumbnail TEXT NOT NULL)",
	"CREATE TABLE usage_quarters (quarter_start INTEGER PRIMARY KEY, generations INTEGER NOT NULL, images INTEGER NOT NULL)",
	"CREATE TABLE opus_accounts (account_id TEXT PRIMARY KEY, data BLOB NOT NULL)",
}

var stateIndexes = []string{
	"CREATE INDEX IF NOT EXISTS images_created ON images(created_at, id)",
	"CREATE INDEX IF NOT EXISTS images_group ON images(group_id)",
	"CREATE INDEX IF NOT EXISTS images_key_created ON images(key_id, created_at, id)",
	"CREATE INDEX IF NOT EXISTS images_ip_created ON images(ip, created_at, id)",
}

var stateColumns = map[string][]string{
	"meta":         {"name", "value"},
	"keys":         {"id", "data"},
	"accounts":     {"id", "data"},
	"settings":     {"id", "data"},
	"jobs":         {"id", "data"},
	"archive_work": {"id", "data", "created_at"},
	"images":       {"id", "group_id", "key_id", "key_name", "ip", "created_at", "bytes", "original", "thumbnail"},
}

func checkStateSchema(db *sql.DB, version int) error {
	for table, required := range stateColumns {
		rows, err := db.Query("PRAGMA table_info(" + table + ")")
		if err != nil {
			return err
		}
		columns := make(map[string]bool)
		for rows.Next() {
			var cid, notNull, primary int
			var name, kind string
			var fallback sql.NullString
			if err := rows.Scan(&cid, &name, &kind, &notNull, &fallback, &primary); err != nil {
				_ = rows.Close()
				return err
			}
			columns[name] = true
		}
		err = rows.Err()
		_ = rows.Close()
		if err != nil {
			return err
		}
		for _, column := range required {
			if !columns[column] {
				return fmt.Errorf("incomplete SQLite schema: %s.%s is missing", table, column)
			}
		}
	}
	if version >= 2 {
		rows, err := db.Query("PRAGMA table_info(usage_quarters)")
		if err != nil {
			return err
		}
		columns := map[string]bool{}
		for rows.Next() {
			var cid, notNull, primary int
			var name, kind string
			var fallback sql.NullString
			if err := rows.Scan(&cid, &name, &kind, &notNull, &fallback, &primary); err != nil {
				_ = rows.Close()
				return err
			}
			columns[name] = true
		}
		err = rows.Err()
		_ = rows.Close()
		if err != nil {
			return err
		}
		for _, name := range []string{"quarter_start", "generations", "images"} {
			if !columns[name] {
				return fmt.Errorf("incomplete SQLite schema: usage_quarters.%s is missing", name)
			}
		}
	}
	if version >= 3 {
		rows, err := db.Query("PRAGMA table_info(opus_accounts)")
		if err != nil {
			return err
		}
		columns := map[string]bool{}
		for rows.Next() {
			var cid, notNull, primary int
			var name, kind string
			var fallback sql.NullString
			if err := rows.Scan(&cid, &name, &kind, &notNull, &fallback, &primary); err != nil {
				_ = rows.Close()
				return err
			}
			columns[name] = true
		}
		err = rows.Err()
		_ = rows.Close()
		if err != nil {
			return err
		}
		if !columns["account_id"] || !columns["data"] {
			return errors.New("incomplete SQLite schema: opus_accounts")
		}
	}
	return nil
}

func checkStateIntegrity(db *sql.DB) error {
	var result string
	if err := db.QueryRow("PRAGMA integrity_check").Scan(&result); err != nil {
		return fmt.Errorf("database integrity check: %w", err)
	}
	if result != "ok" {
		return fmt.Errorf("database integrity check: %s", result)
	}
	return nil
}

func databaseMigrated(path string) (bool, error) {
	if _, err := os.Stat(path + ".sqlite"); errors.Is(err, os.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	db, err := sql.Open("sqlite", path+".sqlite")
	if err != nil {
		return false, err
	}
	defer db.Close()
	var marker string
	var exists int
	if err := db.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='meta'").Scan(&exists); err != nil {
		return false, err
	}
	if exists == 0 {
		return false, errors.New("incomplete SQLite migration; restore legacy backup and remove the incomplete database")
	}
	err = db.QueryRow("SELECT value FROM meta WHERE name='migrated'").Scan(&marker)
	if errors.Is(err, sql.ErrNoRows) {
		return false, errors.New("incomplete SQLite migration; restore legacy backup and remove the incomplete database")
	}
	if err != nil {
		return false, err
	}
	if marker != "1" {
		return false, errors.New("unknown database migration version")
	}
	return true, nil
}

func openStateDB(path string, keys *keyStore, accounts *accountStore, settings *settingsStore, jobs *jobStore, vault keyVault) (*stateDB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	_, statErr := os.Stat(path + ".sqlite")
	existing := statErr == nil
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return nil, statErr
	}
	f, err := os.OpenFile(path+".sqlite", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := f.Chmod(0600); err != nil {
		_ = f.Close()
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path+".sqlite")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	fail := func(err error) (*stateDB, error) { _ = db.Close(); return nil, err }
	for _, statement := range []string{"PRAGMA journal_mode=WAL", "PRAGMA synchronous=FULL", "PRAGMA busy_timeout=5000"} {
		if _, err := db.Exec(statement); err != nil {
			return fail(err)
		}
	}
	if existing {
		if err := checkStateIntegrity(db); err != nil {
			return fail(err)
		}
		var version int
		if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
			return fail(err)
		}
		if version < 0 || version > stateSchemaVersion {
			return fail(fmt.Errorf("unsupported SQLite schema version %d", version))
		}
		if err := checkStateSchema(db, version); err != nil {
			return fail(err)
		}
		var marker string
		if err := db.QueryRow("SELECT value FROM meta WHERE name='migrated'").Scan(&marker); err != nil || marker != "1" {
			return fail(errors.New("incomplete SQLite migration; restore the legacy backup before retrying"))
		}
		if version < stateSchemaVersion {
			tx, err := db.Begin()
			if err != nil {
				return fail(err)
			}
			rollback := func(err error) (*stateDB, error) {
				_ = tx.Rollback()
				return fail(fmt.Errorf("SQLite schema upgrade: %w", err))
			}
			if version == 0 {
				var data []byte
				if err := tx.QueryRow("SELECT data FROM settings WHERE id=1").Scan(&data); err != nil {
					return rollback(err)
				}
				value, err := decodeProxySettings(data)
				if err != nil {
					return rollback(err)
				}
				data, err = json.Marshal(value)
				if err != nil {
					return rollback(err)
				}
				if _, err := tx.Exec("UPDATE settings SET data=? WHERE id=1", data); err != nil {
					return rollback(err)
				}
			}
			for _, statement := range stateIndexes {
				if _, err := tx.Exec(statement); err != nil {
					return rollback(err)
				}
			}
			if _, err := tx.Exec("CREATE TABLE IF NOT EXISTS usage_quarters (quarter_start INTEGER PRIMARY KEY, generations INTEGER NOT NULL, images INTEGER NOT NULL)"); err != nil {
				return rollback(err)
			}
			if _, err := tx.Exec("CREATE TABLE IF NOT EXISTS opus_accounts (account_id TEXT PRIMARY KEY, data BLOB NOT NULL)"); err != nil {
				return rollback(err)
			}
			if _, err := tx.Exec("INSERT INTO meta(name,value) SELECT 'archive_ever','1' WHERE EXISTS(SELECT 1 FROM images LIMIT 1) ON CONFLICT(name) DO NOTHING"); err != nil {
				return rollback(err)
			}
			if _, err := tx.Exec(fmt.Sprintf("PRAGMA user_version=%d", stateSchemaVersion)); err != nil {
				return rollback(err)
			}
			if err := tx.Commit(); err != nil {
				return fail(err)
			}
		}
	} else {
		if err := validateLegacy(keys, accounts, settings, jobs, vault); err != nil {
			return fail(fmt.Errorf("legacy migration: %w", err))
		}
		tx, err := db.Begin()
		if err != nil {
			return fail(err)
		}
		rollback := func(err error) (*stateDB, error) {
			_ = tx.Rollback()
			return fail(fmt.Errorf("legacy migration: %w", err))
		}
		for _, statement := range append(stateTables, stateIndexes...) {
			if _, err := tx.Exec(statement); err != nil {
				return rollback(err)
			}
		}
		for _, k := range keys.keys {
			if err := putJSON(tx, "keys", k.ID, k); err != nil {
				return rollback(err)
			}
		}
		for _, a := range accounts.accounts {
			if err := putJSON(tx, "accounts", a.ID, a); err != nil {
				return rollback(err)
			}
		}
		data, err := json.Marshal(settings.data)
		if err != nil {
			return rollback(err)
		}
		if _, err = tx.Exec("INSERT INTO settings(id,data) VALUES(1,?)", data); err != nil {
			return rollback(err)
		}
		for _, j := range jobs.jobs {
			if err := putJSON(tx, "jobs", j.ID, j); err != nil {
				return rollback(err)
			}
		}
		if _, err = tx.Exec("INSERT INTO meta(name,value) VALUES('migrated','1')"); err != nil {
			return rollback(err)
		}
		if _, err = tx.Exec(fmt.Sprintf("PRAGMA user_version=%d", stateSchemaVersion)); err != nil {
			return rollback(err)
		}
		if err = tx.Commit(); err != nil {
			return fail(err)
		}
	}
	if err := checkStateIntegrity(db); err != nil {
		return fail(err)
	}
	if err := checkStateSchema(db, stateSchemaVersion); err != nil {
		return fail(err)
	}
	s := &stateDB{db: db}
	if err := s.load(keys, accounts, settings, jobs); err != nil {
		return fail(err)
	}
	keys.db, accounts.db, settings.db, jobs.db = s, s, s, s
	return s, nil
}

func validateLegacy(keys *keyStore, accounts *accountStore, settings *settingsStore, jobs *jobStore, vault keyVault) error {
	seen := map[string]bool{}
	for _, k := range keys.keys {
		decoded, err := hex.DecodeString(k.Hash)
		if k.ID == "" || len(decoded) != 32 || err != nil || seen[k.ID] {
			return errors.New("invalid or duplicate key")
		}
		if k.KeyCiphertext != "" {
			raw, err := vault.open(k.KeyCiphertext)
			if err != nil || hexHash(raw) != k.Hash {
				return errors.New("invalid encrypted key")
			}
		}
		seen[k.ID] = true
	}
	seen = map[string]bool{}
	for _, a := range accounts.accounts {
		if a.ID == "" || a.TokenCiphertext == "" || seen[a.ID] {
			return errors.New("invalid or duplicate account")
		}
		if _, err := vault.open(a.TokenCiphertext); err != nil {
			return errors.New("invalid encrypted account")
		}
		seen[a.ID] = true
	}
	for _, j := range jobs.jobs {
		if !validJobID(j.ID) || j.KeyID == "" {
			return errors.New("invalid job metadata")
		}
		if j.State == "waiting" {
			body, err := os.ReadFile(jobs.path(j.ID, ".body"))
			if err != nil {
				return err
			}
			hash := sha256.Sum256(body)
			if hex.EncodeToString(hash[:]) != j.BodyHash {
				return errors.New("waiting job body hash mismatch")
			}
		}
		if j.State == "done" {
			if _, err := os.Stat(jobs.path(j.ID, ".result")); err != nil {
				return err
			}
		}
	}
	if settings.data.ArchiveDays < -1 || settings.data.ArchiveDays > 36500 || settings.data.ArchiveMaxBytes < 1<<20 || settings.data.ArchiveMaxBytes > 1<<40 || !validAdminUIPath(settings.data.AdminUIPath) {
		return errors.New("invalid proxy settings")
	}
	return nil
}

func putJSON(tx *sql.Tx, table, id string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = tx.Exec("INSERT INTO "+table+"(id,data) VALUES(?,?) ON CONFLICT(id) DO UPDATE SET data=excluded.data", id, data)
	return err
}

type keyChanges struct {
	upserts []clientKey
	deleted []string
}

func changedKeys(before, after []clientKey) keyChanges {
	previous := make(map[string]clientKey, len(before))
	for _, key := range before {
		previous[key.ID] = key
	}
	var changes keyChanges
	for _, key := range after {
		if old, ok := previous[key.ID]; !ok || !reflect.DeepEqual(old, key) {
			changes.upserts = append(changes.upserts, key)
		}
		delete(previous, key.ID)
	}
	for id := range previous {
		changes.deleted = append(changes.deleted, id)
	}
	return changes
}

func saveKeyChanges(tx *sql.Tx, changes keyChanges) error {
	for _, id := range changes.deleted {
		if _, err := tx.Exec("DELETE FROM keys WHERE id=?", id); err != nil {
			return err
		}
	}
	for _, key := range changes.upserts {
		if err := putJSON(tx, "keys", key.ID, key); err != nil {
			return err
		}
	}
	return nil
}

func (s *stateDB) updateKeysAndOpus(before, after []clientKey, previous, accounts map[string]opusAccountState) error {
	changes := changedKeys(before, after)
	upserts := make(map[string]opusAccountState)
	var deleted []string
	for id, account := range accounts {
		if old, ok := previous[id]; !ok || old != account {
			upserts[id] = account
		}
	}
	for id := range previous {
		if _, ok := accounts[id]; !ok {
			deleted = append(deleted, id)
		}
	}
	if len(changes.upserts)+len(changes.deleted)+len(upserts)+len(deleted) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := saveKeyChanges(tx, changes); err != nil {
		return err
	}
	for _, id := range deleted {
		if _, err := tx.Exec("DELETE FROM opus_accounts WHERE account_id=?", id); err != nil {
			return err
		}
	}
	for id, account := range upserts {
		data, err := json.Marshal(account)
		if err != nil {
			return err
		}
		if _, err := tx.Exec("INSERT INTO opus_accounts(account_id,data) VALUES(?,?) ON CONFLICT(account_id) DO UPDATE SET data=excluded.data", id, data); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *stateDB) replaceAccounts(accounts []upstreamAccount) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec("DELETE FROM accounts"); err != nil {
		return err
	}
	for _, a := range accounts {
		if err := putJSON(tx, "accounts", a.ID, a); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *stateDB) saveSettings(value proxySettings) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = s.db.Exec("UPDATE settings SET data=? WHERE id=1", data)
	return err
}

func (s *stateDB) saveSettingsAndKeys(value proxySettings, before, after []clientKey) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if _, err := tx.Exec("UPDATE settings SET data=? WHERE id=1", data); err != nil {
		return err
	}
	if err := saveKeyChanges(tx, changedKeys(before, after)); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *stateDB) saveJob(job durableJob) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := putJSON(tx, "jobs", job.ID, job); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *stateDB) deleteJob(id string) error {
	_, err := s.db.Exec("DELETE FROM jobs WHERE id=?", id)
	return err
}

func (s *stateDB) load(keys *keyStore, accounts *accountStore, settings *settingsStore, jobs *jobStore) error {
	load := func(table string, callback func([]byte) error) error {
		rows, err := s.db.Query("SELECT data FROM " + table + " ORDER BY id")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var data []byte
			if err := rows.Scan(&data); err != nil {
				return err
			}
			if err := callback(data); err != nil {
				return fmt.Errorf("decode %s: %w", table, err)
			}
		}
		return rows.Err()
	}
	keys.keys = []clientKey{}
	keys.opusAccounts = map[string]opusAccountState{}
	if err := load("keys", func(data []byte) error {
		var k clientKey
		if err := json.Unmarshal(data, &k); err != nil {
			return err
		}
		keys.keys = append(keys.keys, k)
		return nil
	}); err != nil {
		return err
	}
	rows, err := s.db.Query("SELECT account_id,data FROM opus_accounts")
	if err != nil {
		return err
	}
	for rows.Next() {
		var id string
		var data []byte
		if err := rows.Scan(&id, &data); err != nil {
			_ = rows.Close()
			return err
		}
		var account opusAccountState
		if err := json.Unmarshal(data, &account); err != nil {
			_ = rows.Close()
			return fmt.Errorf("decode opus account: %w", err)
		}
		keys.opusAccounts[id] = account
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		return err
	}
	accounts.accounts = []upstreamAccount{}
	if err := load("accounts", func(data []byte) error {
		var a upstreamAccount
		if err := json.Unmarshal(data, &a); err != nil {
			return err
		}
		accounts.accounts = append(accounts.accounts, a)
		return nil
	}); err != nil {
		return err
	}
	var settingsData []byte
	if err := s.db.QueryRow("SELECT data FROM settings WHERE id=1").Scan(&settingsData); err != nil {
		return err
	}
	value, err := decodeProxySettings(settingsData)
	if err != nil {
		return err
	}
	settings.data = value
	jobs.jobs = make(map[string]durableJob)
	return load("jobs", func(data []byte) error {
		var j durableJob
		if err := json.Unmarshal(data, &j); err != nil {
			return err
		}
		jobs.jobs[j.ID] = j
		return nil
	})
}
