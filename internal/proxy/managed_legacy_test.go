package proxy

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestLegacyLedgerImportSurvivesSQLiteRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "keys.json")
	raw := "legacy-client-secret"
	record := fmt.Sprintf(`{"id":"legacy","name":"existing","hash":%q,"allocated":30,"spent":7,"pending":2}`, hexHash(raw))
	if err := os.WriteFile(path, []byte("["+record+"]"), 0600); err != nil {
		t.Fatal(err)
	}
	open := func() *ManagedHandler {
		t.Helper()
		h, err := NewManaged(ManagedConfig{AdminKey: testAdminKey, StatePath: path})
		if err != nil {
			t.Fatal(err)
		}
		key, ok := h.store.find(raw)
		if !ok || key.PolicyVersion != 1 || key.FixedLimit != 30 || key.FixedSpent != 7 || key.FixedPending != 2 || !key.AllowFixed || key.AllowPurchased || key.AllowOpus {
			t.Fatalf("legacy authentication or accounting changed: %+v", key)
		}
		return h
	}
	open()
	restarted := open()
	if err := restarted.store.update(func(keys []clientKey) ([]clientKey, error) {
		keys[0].Name = "renamed"
		return keys, nil
	}); err != nil {
		t.Fatal(err)
	}
	open()
}
