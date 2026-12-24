package gateway

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"
)

func accessContext(t *testing.T, vault *Vault, key APIKeyRecord, token string) context.Context {
	t.Helper()
	if err := vault.StoreAPIKey(t.Context(), key); err != nil {
		t.Fatal(err)
	}
	var ctx context.Context
	req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	apiKeyMiddleware(vault, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		ctx = r.Context()
	})).ServeHTTP(httptest.NewRecorder(), req)
	if ctx == nil {
		t.Fatal("valid API key was rejected")
	}
	return ctx
}

func TestAccessMCPScopesMessagesBeforePaginationAndFiltersSIMs(t *testing.T) {
	h := newHarness(t)
	for _, device := range []string{"a", "b", "c"} {
		if err := h.vault.UpsertDevice(h.ctx, testUser, Device{DeviceID: device, Name: device}); err != nil {
			t.Fatal(err)
		}
		for _, sim := range []string{"one", "two"} {
			seedSIM(t, h.vault, testUser, device, sim)
		}
	}
	// Message IDs are unique within each device, not across devices.
	for _, m := range []struct {
		device, sim, id string
		at              int64
	}{
		{"a", "", "unknown-a", 1}, {"a", "one", "same", 3}, {"a", "two", "other-sim", 2},
		{"b", "", "same", 3}, {"c", "one", "other-device", 5},
	} {
		err := h.vault.UpsertMessages(h.ctx, testUser, m.device, []Message{{
			DeviceID: m.device, SIMID: m.sim, MessageID: m.id, ConversationID: "shared",
			Direction: "incoming", Body: "synthetic", Source: "provider", OccurredAt: time.Unix(m.at, 0),
		}})
		if err != nil {
			t.Fatal(err)
		}
	}
	execRaw(t, h.vault, `UPDATE vault.api_keys SET scope_json='[{"device_id":"a","sim_id":"one"},{"device_id":"b"}]'`)
	checkDevices := func(devices []Device) {
		t.Helper()
		if len(devices) != 2 || devices[0].DeviceID != "a" || len(devices[0].SIMs) != 1 ||
			devices[0].SIMs[0].SIMID != "one" || devices[1].DeviceID != "b" || len(devices[1].SIMs) != 2 {
			t.Fatalf("unscoped devices or SIMs: %#v", devices)
		}
	}
	var devices devicePage
	h.mustTool("handsetbridge_list_devices", map[string]any{}, &devices)
	checkDevices(devices.Items)
	checkDevices(devices.Freshness)
	for _, filter := range []struct {
		device string
		sim    any
		want   int
	}{{"a", nil, 0}, {"a", "two", 0}, {"c", "one", 0}, {"b", nil, 1}, {"a", "one", 1}} {
		page := listConversations(t, h, filter.device, filter.sim)
		if len(page.Items) != filter.want || len(page.Freshness) != filter.want {
			t.Fatalf("unexpected listing for %#v: %#v", filter, page)
		}
		if filter.device == "a" && filter.want == 1 && !reflect.DeepEqual(page.Freshness[0], devices.Items[0]) {
			t.Fatal("conversation freshness leaked another SIM")
		}
	}
	var searchCursor string
	for _, op := range []struct{ name, field, value string }{
		{"handsetbridge_search_messages", "query", "synthetic"},
		{"handsetbridge_read_messages", "conversation_id", "shared"},
	} {
		args := map[string]any{op.field: op.value, "limit": 1}
		var page MessagePage
		h.mustTool(op.name, args, &page)
		checkDevices(page.Freshness)
		if len(page.Items) != 1 || page.Items[0].MessageID != "same" || page.NextCursor == nil {
			t.Fatalf("wrong first %s page: %#v", op.name, page)
		}
		first := page.Items[0].DeviceID
		if op.field == "query" {
			searchCursor = *page.NextCursor
		} else {
			// A hidden message at t=5 must not extend this cursor's high-water mark.
			if err := h.vault.UpsertMessages(h.ctx, testUser, "a", []Message{{
				DeviceID: "a", SIMID: "one", MessageID: "later", ConversationID: "shared",
				Direction: "incoming", Body: "synthetic", Source: "provider", OccurredAt: time.Unix(4, 0),
			}}); err != nil {
				t.Fatal(err)
			}
		}
		args["cursor"] = *page.NextCursor
		h.mustTool(op.name, args, &page)
		checkDevices(page.Freshness)
		if len(page.Items) != 1 || page.Items[0].DeviceID == first || page.Items[0].MessageID != "same" || page.NextCursor != nil {
			t.Fatalf("wrong last %s page after %s: %#v", op.name, first, page.Items)
		}
	}
	var empty MessagePage
	h.mustTool("handsetbridge_search_messages", map[string]any{"query": "synthetic", "device_id": "a", "sim_id": "two"}, &empty)
	if len(empty.Items) != 0 || len(empty.Freshness) != 0 {
		t.Fatal("explicit SIM filter escaped scope")
	}
	h.mustTool("handsetbridge_search_messages", map[string]any{"query": "missing"}, &empty)
	checkDevices(empty.Freshness)
	execRaw(t, h.vault, `UPDATE vault.api_keys SET scope_json='[]'`)
	if h.tool("handsetbridge_search_messages", map[string]any{"query": "synthetic", "cursor": searchCursor}, nil) == "" {
		t.Fatal("cursor survived a change in access scope")
	}
	h.mustTool("handsetbridge_search_messages", map[string]any{"query": "synthetic"}, &empty)
	if len(empty.Items) != 0 || len(empty.Freshness) != 0 || len(h.devices()) != 0 {
		t.Fatal("empty scope widened to unrestricted access")
	}
}

func TestAccessKeyPolicyStorageAndStaleRequests(t *testing.T) {
	vault, phone, _, _ := deliveryFixture(t)
	for _, scope := range [][]AccessTarget{nil, {}, {{DeviceID: phone.DeviceID, SIMID: "sim-approved"}}} {
		key, token := testKey(t, testUser, testClient, []string{"metadata"}, nil)
		key.Scope, key.MaxPerHour = scope, 3
		ctx := accessContext(t, vault, key, token)
		got, found, err := vault.LookupAPIKey(t.Context(), key.KeyID)
		if err != nil || !found || !reflect.DeepEqual(got.Scope, scope) || got.MaxPerHour != 3 {
			t.Fatalf("policy round trip: scope=%#v limit=%d found=%t err=%v", got.Scope, got.MaxPerHour, found, err)
		}
		if err := vault.RevokeAPIKey(t.Context(), testUser, key.KeyID); err != nil {
			t.Fatal(err)
		}
		if _, err := vault.ListDevices(ctx, testUser); !errors.Is(err, errAccessDenied) {
			t.Fatalf("revoked key listed devices: %v", err)
		}
	}
	key, token := testKey(t, testUser, testClient, []string{"metadata"}, nil)
	if err := vault.StoreAPIKey(t.Context(), key); err != nil {
		t.Fatal(err)
	}
	for _, malformed := range []string{`null`, `[{}]`, `[{"device_id":"a","sim_id":null}]`, `[{"device_id":"a","sim":"one"}]`} {
		execRaw(t, vault, `UPDATE vault.api_keys SET scope_json='`+malformed+`'`)
		if _, ok, _ := authenticateAPIKey(t.Context(), vault, token, time.Now()); ok {
			t.Fatalf("accepted malformed policy %s", malformed)
		}
	}
}

func TestAccessRevocationCannotBorrowAnotherKeyOfSameClient(t *testing.T) {
	vault, pairing, _, _ := deliveryFixture(t)
	phone := DevicePrincipal{UserID: testUser, DeviceID: pairing.DeviceID}
	key, token := testKey(t, testUser, testClient, []string{"send"}, nil)
	ctx := accessContext(t, vault, key, token)
	expiry := time.Now().Add(time.Hour)
	req := SendRequest{
		UserID: testUser, ClientID: testClient, DeviceID: pairing.DeviceID, SIMID: "sim-approved",
		Recipient: "+15550100", Text: "Synthetic", AllowQueue: true, ExpiresAt: &expiry,
	}
	queued, err := vault.CreateSend(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	dispatched, err := vault.CreateSend(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := vault.claimQueued(t.Context(), phone, dispatched.CommandID, nil); err != nil {
		t.Fatal(err)
	}
	if err := vault.RevokeAPIKey(t.Context(), testUser, key.KeyID); err != nil {
		t.Fatal(err)
	}
	if _, err := vault.claimQueued(t.Context(), phone, queued.CommandID, nil); !errors.Is(err, errDispatchNotAuthorized) {
		t.Errorf("queued work used a different active key: %v", err)
	}
	if _, err := vault.redeliverUnconfirmed(t.Context(), phone, dispatched.CommandID); !errors.Is(err, errDispatchNotAuthorized) {
		t.Errorf("redelivery used a different active key: %v", err)
	}
	if _, err := vault.CreateSend(ctx, req); err == nil {
		t.Error("revoked key created a new command from an already authenticated request")
	}
	if _, err := vault.GetSendStatus(ctx, testUser, testClient, queued.CommandID); err == nil {
		t.Error("revoked key read status")
	}
	if _, err := vault.CancelSend(ctx, testUser, testClient, queued.CommandID); err == nil {
		t.Error("revoked key cancelled a command")
	}
}

func TestAccessSendsRecheckScopeIncludingLegacyCommands(t *testing.T) {
	vault, pairing, _, legacy := deliveryFixture(t)
	phone := DevicePrincipal{UserID: testUser, DeviceID: pairing.DeviceID}
	seedSIM(t, vault, testUser, pairing.DeviceID, "other")
	key, token := testKey(t, testUser, testClient, []string{"send"}, nil)
	key.Scope = []AccessTarget{{DeviceID: pairing.DeviceID, SIMID: "sim-approved"}}
	ctx := accessContext(t, vault, key, token)
	req := SendRequest{
		UserID: testUser, ClientID: testClient, DeviceID: pairing.DeviceID, SIMID: "other",
		Recipient: "+15550100", Text: "Synthetic", AllowQueue: true, ExpiresAt: timePtr(time.Now().Add(time.Hour)),
		IdempotencyKey: "scoped-send",
	}
	if _, err := vault.CreateSend(ctx, req); !errors.Is(err, errCommandNotFound) {
		t.Fatalf("sent to another active SIM: %v", err)
	}
	req.SIMID = "sim-approved"
	queued, err := vault.CreateSend(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := vault.GetSendStatus(ctx, testUser, testClient, legacy.CommandID); err != nil {
		t.Fatalf("authorized legacy status: %v", err)
	}
	other, secret := testKey(t, testUser, testClient, []string{"send"}, nil)
	sibling := accessContext(t, vault, other, secret)
	if _, err := vault.CreateSend(sibling, req); !errors.Is(err, errCommandNotFound) {
		t.Fatalf("different key replayed command: %v", err)
	}
	execRaw(t, vault, `UPDATE vault.api_keys SET scope_json='[]' WHERE key_id='`+key.KeyID+`'`)
	if _, err := vault.CreateSend(ctx, req); !errors.Is(err, errCommandNotFound) {
		t.Fatalf("replay ignored reduced scope: %v", err)
	}
	for _, id := range []string{queued.CommandID, legacy.CommandID} {
		if _, err := vault.GetSendStatus(ctx, testUser, testClient, id); !errors.Is(err, errCommandNotFound) {
			t.Fatalf("status ignored reduced scope: %v", err)
		}
		if _, err := vault.CancelSend(ctx, testUser, testClient, id); !errors.Is(err, errCommandNotFound) {
			t.Fatalf("cancellation ignored reduced scope: %v", err)
		}
	}
	if _, err := vault.claimQueued(t.Context(), phone, queued.CommandID, nil); !errors.Is(err, errDispatchNotAuthorized) {
		t.Fatalf("dispatch ignored reduced scope: %v", err)
	}
	execRaw(t, vault, `UPDATE vault.api_keys SET scope_json='[]'`)
	if _, err := vault.claimQueued(t.Context(), phone, legacy.CommandID, nil); !errors.Is(err, errDispatchNotAuthorized) {
		t.Fatalf("legacy dispatch ignored scopes: %v", err)
	}
}

func TestAccessConcurrentSendBudgetsAndReplay(t *testing.T) {
	vault, pairing, _, _ := deliveryFixture(t) // one legacy send already counts against the user budget
	key, token := testKey(t, testUser, testClient, []string{"send"}, nil)
	key.MaxPerHour = 2
	ctx := accessContext(t, vault, key, token)
	req := SendRequest{
		UserID: testUser, ClientID: testClient, DeviceID: pairing.DeviceID, SIMID: "sim-approved",
		Recipient: "+15550100", Text: "Synthetic", AllowQueue: true, ExpiresAt: timePtr(time.Now().Add(time.Hour)),
		MaxPerHour: 4, IdempotencyKey: "budget-retry",
	}
	first, err := vault.CreateSend(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	another := req
	another.IdempotencyKey = ""
	results := make(chan error, 10)
	for range cap(results) {
		go func() {
			_, err := vault.CreateSend(ctx, another)
			results <- err
		}()
	}
	accepted := 0
	for range cap(results) {
		if err := <-results; err == nil {
			accepted++
		} else if !errors.Is(err, errRateLimited) {
			t.Fatal(err)
		}
	}
	if accepted != 1 {
		t.Fatalf("accepted %d concurrent sends with one remaining allowance", accepted)
	}
	if replay, err := vault.CreateSend(ctx, req); err != nil || replay.CommandID != first.CommandID {
		t.Fatalf("idempotent replay consumed budget: %v", err)
	}
	other, secret := testKey(t, testUser, testClient, []string{"send"}, nil)
	sibling := accessContext(t, vault, other, secret)
	if _, err := vault.CreateSend(sibling, another); err != nil {
		t.Fatalf("keys shared the per-key budget: %v", err)
	}
	if _, err := vault.CreateSend(sibling, another); !errors.Is(err, errRateLimited) {
		t.Fatalf("key bypassed user budget: %v", err)
	}
	execRaw(t, vault, `UPDATE vault.send_commands SET created_at='2000-01-01T00:00:00Z' WHERE key_id='`+key.KeyID+`'`)
	if _, err := vault.CreateSend(ctx, another); err != nil {
		t.Fatalf("old sends still counted: %v", err)
	}
}
