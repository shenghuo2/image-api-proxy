package proxy

import (
	"encoding/json"
	"path/filepath"
	"testing"
)

func TestLedgerWritesOnlyChangedRowsAndRollsBack(t *testing.T) {
	h, err := NewManaged(ManagedConfig{AdminKey: testAdminKey, StatePath: filepath.Join(t.TempDir(), "keys.json")})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.updateWithOpus(func(_ []clientKey, accounts map[string]opusAccountState) ([]clientKey, error) {
		accounts["active"] = opusAccountState{Projected: 20}
		accounts["untouched"] = opusAccountState{Projected: 30}
		return []clientKey{{ID: "active"}, {ID: "untouched"}}, nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		"CREATE TRIGGER protect_key_update BEFORE UPDATE ON keys WHEN OLD.id='untouched' BEGIN SELECT RAISE(ABORT, 'unrelated key changed'); END",
		"CREATE TRIGGER protect_key_delete BEFORE DELETE ON keys WHEN OLD.id='untouched' BEGIN SELECT RAISE(ABORT, 'unrelated key deleted'); END",
		"CREATE TRIGGER protect_opus_update BEFORE UPDATE ON opus_accounts WHEN OLD.account_id='untouched' BEGIN SELECT RAISE(ABORT, 'unrelated account changed'); END",
		"CREATE TRIGGER protect_opus_delete BEFORE DELETE ON opus_accounts WHEN OLD.account_id='untouched' BEGIN SELECT RAISE(ABORT, 'unrelated account deleted'); END",
	} {
		if _, err := h.db.db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	debit := func(keys []clientKey, accounts map[string]opusAccountState) ([]clientKey, error) {
		keys[0].FixedSpent++
		state := accounts["active"]
		state.Projected--
		accounts["active"] = state
		return keys, nil
	}
	if err := h.store.updateWithOpus(debit); err != nil {
		t.Fatalf("single debit touched unrelated records: %v", err)
	}
	var before, after int
	if err := h.db.db.QueryRow("SELECT total_changes()").Scan(&before); err != nil {
		t.Fatal(err)
	}
	if err := h.store.update(func(keys []clientKey) ([]clientKey, error) { return keys, nil }); err != nil {
		t.Fatal(err)
	}
	if err := h.db.db.QueryRow("SELECT total_changes()").Scan(&after); err != nil || before != after {
		t.Fatalf("no-op wrote records: before=%d after=%d err=%v", before, after, err)
	}
	if _, err := h.db.db.Exec("CREATE TRIGGER fail_opus BEFORE UPDATE ON opus_accounts WHEN OLD.account_id='active' BEGIN SELECT RAISE(ABORT, 'test failure'); END"); err != nil {
		t.Fatal(err)
	}
	if err := h.store.updateWithOpus(debit); err == nil {
		t.Fatal("expected failed Opus write")
	}
	if h.store.snapshot()[0].FixedSpent != 1 || h.store.opusSnapshot()["active"].Projected != 19 {
		t.Fatal("failed transaction changed the in-memory ledger")
	}
	var data []byte
	if err := h.db.db.QueryRow("SELECT data FROM keys WHERE id='active'").Scan(&data); err != nil {
		t.Fatal(err)
	}
	var persisted clientKey
	if err := json.Unmarshal(data, &persisted); err != nil || persisted.FixedSpent != 1 {
		t.Fatalf("failed transaction partially persisted debit: key=%+v err=%v", persisted, err)
	}
}
