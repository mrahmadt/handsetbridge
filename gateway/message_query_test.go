package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestVaultMessageSearchAndReadUseScopedStableCursors(t *testing.T) {
	ctx := context.Background()
	vault, err := OpenVault(ctx, filepath.Join(t.TempDir(), "gateway.db"), bytes.Repeat([]byte{0x64}, 32))
	if err != nil {
		t.Fatal(err)
	}
	defer vault.Close()
	for _, userID := range []string{"user-a", "user-b"} {
		if err := vault.CreateUser(ctx, userID); err != nil {
			t.Fatal(err)
		}
	}
	if err := vault.UpsertDevice(ctx, "user-a", Device{DeviceID: "device-a", Name: "A"}); err != nil {
		t.Fatal(err)
	}
	if err := vault.UpsertDevice(ctx, "user-b", Device{DeviceID: "device-b", Name: "B"}); err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 11, 0, 0, 0, 100, time.UTC)
	t1 := time.Date(2026, 12, 11, 0, 0, 0, 120, time.UTC)
	if err := vault.UpsertMessages(ctx, "user-a", "device-a", []Message{
		{MessageID: "m-a", DeviceID: "device-a", SIMID: "sim-a", ConversationID: "conv-a",
			AddressOriginal: "+15550000001", Direction: "incoming", OccurredAt: t0, Body: "needle alpha", Source: "provider"},
		{MessageID: "m-b", DeviceID: "device-a", SIMID: "sim-a", ConversationID: "conv-a",
			AddressOriginal: "+15550000001", Direction: "outgoing", OccurredAt: t1, Body: "needle beta", Source: "provider"},
		{MessageID: "m-c", DeviceID: "device-a", SIMID: "sim-a", ConversationID: "conv-a",
			AddressOriginal: "+15550000001", Direction: "incoming", OccurredAt: t1, Body: "needle gamma", Source: "provider"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := vault.UpsertMessages(ctx, "user-b", "device-b", []Message{
		{MessageID: "m-secret", DeviceID: "device-b", SIMID: "sim-b", ConversationID: "conv-b",
			AddressOriginal: "+15550000002", Direction: "incoming", OccurredAt: t1, Body: "needle private", Source: "provider"},
	}); err != nil {
		t.Fatal(err)
	}

	filter := MessageSearchFilter{Query: "needle"}
	page, err := vault.SearchMessages(ctx, "user-a", "client-a", filter, true, "", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].MessageID != "m-c" ||
		page.Items[0].Body == nil || *page.Items[0].Body != "needle gamma" ||
		page.Items[0].BodyAccess != "granted" || page.NextCursor == nil {
		t.Fatalf("unexpected first search page: %#v", page)
	}
	t2 := t1.Add(time.Second)
	if err := vault.UpsertMessages(ctx, "user-a", "device-a", []Message{{
		MessageID: "m-d", DeviceID: "device-a", SIMID: "sim-a", ConversationID: "conv-a",
		AddressOriginal: "+15550000001", Direction: "incoming", OccurredAt: t2,
		Body: "needle inserted after page one", Source: "provider",
	}}); err != nil {
		t.Fatal(err)
	}
	next, err := vault.SearchMessages(ctx, "user-a", "client-a", filter, true, *page.NextCursor, 1)
	if err != nil || len(next.Items) != 1 || next.Items[0].MessageID != "m-b" {
		t.Fatalf("search cursor did not preserve stable ordering: page=%#v err=%v", next, err)
	}
	last, err := vault.SearchMessages(ctx, "user-a", "client-a", filter, true, *next.NextCursor, 1)
	if err != nil || len(last.Items) != 1 || last.Items[0].MessageID != "m-a" || last.NextCursor != nil {
		t.Fatalf("final search page is incorrect: page=%#v err=%v", last, err)
	}
	if _, err := vault.SearchMessages(ctx, "user-a", "client-b", filter, true, *page.NextCursor, 1); err == nil {
		t.Fatal("search cursor was reusable by another client")
	}
	tampered := *page.NextCursor + "x"
	if _, err := vault.SearchMessages(ctx, "user-a", "client-a", filter, true, tampered, 1); err == nil {
		t.Fatal("tampered search cursor was accepted")
	}
	if _, err := vault.SearchMessages(ctx, "user-a", "client-a",
		MessageSearchFilter{Query: `needle" OR *`}, true, "", 10); err != nil {
		t.Fatalf("quoted search treated user text as FTS syntax: %v", err)
	}

	readFilter := MessageReadFilter{ConversationID: "conv-a"}
	readPage, err := vault.ReadMessages(ctx, "user-a", "client-a", readFilter, false, "", 1)
	if err != nil || len(readPage.Items) != 1 || readPage.Items[0].MessageID != "m-a" ||
		readPage.Items[0].Body != nil || readPage.Items[0].BodyAccess != "not_granted" ||
		readPage.NextCursor == nil {
		t.Fatalf("metadata-only read leaked body or failed pagination: page=%#v err=%v", readPage, err)
	}
	readNext, err := vault.ReadMessages(ctx, "user-a", "client-a", readFilter, false, *readPage.NextCursor, 2)
	if err != nil || len(readNext.Items) != 2 || readNext.Items[0].MessageID != "m-b" ||
		readNext.Items[1].MessageID != "m-c" {
		t.Fatalf("read cursor did not preserve timestamp/ID order: page=%#v err=%v", readNext, err)
	}
	if len(readPage.Freshness) != 1 || readPage.Freshness[0].DeviceID != "device-a" {
		t.Fatalf("read page freshness did not match tenant scope: %#v", readPage.Freshness)
	}

	after := t1
	filter.After = &after
	filter.Before = &t2
	filter.DeviceID = "device-a"
	scoped, err := vault.SearchMessages(ctx, "user-a", "client-a", filter, true, "", 10)
	if err != nil || len(scoped.Items) != 2 {
		t.Fatalf("inclusive after filter or tenant-scoped search failed: items=%#v err=%v", scoped.Items, err)
	}
}

func TestMCPMessageToolsEnforceBodyGrantAndTenantScope(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	vault, err := OpenVault(ctx, filepath.Join(t.TempDir(), "gateway.db"), bytes.Repeat([]byte{0x65}, 32))
	if err != nil {
		t.Fatal(err)
	}
	defer vault.Close()
	for _, userID := range []string{"user-a", "user-b"} {
		if err := vault.CreateUser(ctx, userID); err != nil {
			t.Fatal(err)
		}
	}
	if err := vault.UpsertDevice(ctx, "user-a", Device{DeviceID: "device-a", Name: "A"}); err != nil {
		t.Fatal(err)
	}
	if err := vault.UpsertMessages(ctx, "user-a", "device-a", []Message{{
		MessageID: "message-a", DeviceID: "device-a", SIMID: "sim-a", ConversationID: "conv-a",
		AddressOriginal: "+15550000001", Direction: "incoming",
		OccurredAt: time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC),
		Body:       "private gateway search phrase", Source: "provider",
	}}); err != nil {
		t.Fatal(err)
	}
	metadataKey, metadataToken := testKey(t, "user-a", "metadata-client", []string{"metadata"}, nil)
	bodyKey, bodyToken := testKey(t, "user-a", "body-client", []string{"metadata", "bodies"}, nil)
	otherKey, otherToken := testKey(t, "user-b", "other-client", []string{"metadata", "bodies"}, nil)
	noMetadataKey, noMetadataToken := testKey(t, "user-a", "no-metadata-client", []string{"send"}, nil)
	for _, record := range []APIKeyRecord{metadataKey, bodyKey, otherKey, noMetadataKey} {
		if err := vault.StoreAPIKey(ctx, record); err != nil {
			t.Fatal(err)
		}
	}
	server := httptest.NewTLSServer(NewHandler(vault, vault, nil, vault, vault))
	defer server.Close()
	connect := func(token string) *mcp.ClientSession {
		t.Helper()
		endpoint, err := url.Parse(server.URL + "/mcp")
		if err != nil {
			t.Fatal(err)
		}
		client := &http.Client{Transport: authRoundTripper{base: server.Client().Transport, token: token}}
		session, err := mcp.NewClient(&mcp.Implementation{Name: "handsetbridge-query-test", Version: "0"}, nil).
			Connect(ctx, &mcp.StreamableClientTransport{Endpoint: endpoint.String(), HTTPClient: client},
				&mcp.ClientSessionOptions{ProtocolVersion: protocolRevision})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = session.Close() })
		return session
	}
	search := &mcp.CallToolParams{
		Name: "handsetbridge_search_messages", Arguments: map[string]any{"query": "private gateway search phrase"},
	}
	metadataSession := connect(metadataToken)
	result, err := metadataSession.CallTool(ctx, search)
	if err != nil || !result.IsError {
		t.Fatalf("metadata-only client was allowed to body-search: result=%v err=%v", result, err)
	}
	read := &mcp.CallToolParams{
		Name: "handsetbridge_read_messages", Arguments: map[string]any{"conversation_id": "conv-a"},
	}
	result, err = metadataSession.CallTool(ctx, read)
	if err != nil || result.IsError {
		t.Fatalf("metadata-only message read failed: result=%v err=%v", result, err)
	}
	serialized, err := json.Marshal(result.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var redacted MessagePage
	if err := json.Unmarshal(serialized, &redacted); err != nil {
		t.Fatal(err)
	}
	if len(redacted.Items) != 1 || redacted.Items[0].Body != nil ||
		redacted.Items[0].BodyAccess != "not_granted" {
		t.Fatalf("metadata-only read exposed SMS body: %s", serialized)
	}

	bodySession := connect(bodyToken)
	result, err = bodySession.CallTool(ctx, search)
	if err != nil || result.IsError {
		t.Fatalf("authorized body search failed: result=%v err=%v", result, err)
	}
	serialized, err = json.Marshal(result.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var found MessagePage
	if err := json.Unmarshal(serialized, &found); err != nil {
		t.Fatal(err)
	}
	if len(found.Items) != 1 || found.Items[0].Body == nil ||
		*found.Items[0].Body != "private gateway search phrase" {
		t.Fatalf("authorized search result missing body: %s", serialized)
	}

	otherSession := connect(otherToken)
	result, err = otherSession.CallTool(ctx, search)
	if err != nil || result.IsError {
		t.Fatalf("other tenant search failed instead of returning an empty scoped page: result=%v err=%v", result, err)
	}
	serialized, err = json.Marshal(result.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(serialized, &found); err != nil {
		t.Fatal(err)
	}
	if len(found.Items) != 0 {
		t.Fatalf("cross-tenant search exposed messages: %s", serialized)
	}

	list := &mcp.CallToolParams{
		Name: "handsetbridge_list_conversations", Arguments: map[string]any{"device_id": "device-a", "sim_id": "sim-a"},
	}
	for _, test := range []struct {
		session *mcp.ClientSession
		count   int
		body    bool
	}{
		{metadataSession, 1, false},
		{bodySession, 1, true},
		{otherSession, 0, true},
	} {
		result, err := test.session.CallTool(ctx, list)
		if err != nil || result.IsError {
			t.Fatalf("authorized conversation listing failed: result=%v err=%v", result, err)
		}
		serialized, err := json.Marshal(result.StructuredContent)
		if err != nil {
			t.Fatal(err)
		}
		var page ConversationPage
		if err := json.Unmarshal(serialized, &page); err != nil || len(page.Items) != test.count {
			t.Fatalf("wrong conversation tenant scope: %s err=%v", serialized, err)
		}
		if len(page.Items) > 0 && (page.Items[0].LatestMessage.Body != nil) != test.body {
			t.Fatalf("wrong conversation body grant: %s", serialized)
		}
		allContent, err := json.Marshal(result)
		if err != nil || !test.body && bytes.Contains(allContent, []byte("private gateway search phrase")) {
			t.Fatalf("metadata-only conversation response exposed body in content: %s err=%v", allContent, err)
		}
	}
	result, err = connect(noMetadataToken).CallTool(ctx, list)
	if err != nil || !result.IsError {
		t.Fatalf("conversation listing without metadata grant was not denied: result=%v err=%v", result, err)
	}
	result, err = metadataSession.CallTool(ctx, &mcp.CallToolParams{
		Name: "handsetbridge_list_conversations", Arguments: map[string]any{"device_id": "device-a"},
	})
	if err == nil && !result.IsError {
		t.Fatal("conversation listing did not require an explicit SIM scope")
	}
	result, err = metadataSession.CallTool(ctx, &mcp.CallToolParams{
		Name: "handsetbridge_list_conversations", Arguments: map[string]any{"device_id": "device-a", "sim_id": nil},
	})
	if err != nil || result.IsError {
		t.Fatalf("explicit unknown-SIM conversation listing failed: result=%v err=%v", result, err)
	}
	serialized, err = json.Marshal(result.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var unknownSIMPage ConversationPage
	if err := json.Unmarshal(serialized, &unknownSIMPage); err != nil ||
		len(unknownSIMPage.Items) != 0 || len(unknownSIMPage.Freshness) != 1 {
		t.Fatalf("unknown-SIM listing leaked another SIM or lost freshness: %s err=%v", serialized, err)
	}
}
