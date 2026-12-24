package gateway

import (
	"context"
	"testing"
	"time"
)

// seedSIM adds an active SIM to a device's inventory without a phone
// connection, for tests that exercise the ledger directly.
func seedSIM(t *testing.T, vault *Vault, userID, deviceID, simID string) {
	t.Helper()
	vault.mu.Lock()
	defer vault.mu.Unlock()
	_, err := vault.conn.ExecContext(context.Background(), `INSERT INTO vault.device_sims
		(user_id, device_id, sim_id, sim_key, slot, subscription_id, carrier, display_name, epoch, active, updated_at)
		VALUES (?, ?, ?, ?, 0, 1, 'Synthetic carrier', 'Synthetic SIM', 1, 1, ?)`,
		userID, deviceID, simID, "key-"+simID, time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		t.Fatal(err)
	}
}
