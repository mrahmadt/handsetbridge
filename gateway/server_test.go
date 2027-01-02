package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type testStore struct {
	mu      sync.RWMutex
	keys    map[string]APIKeyRecord
	devices map[string][]Device
}

func (s *testStore) LookupAPIKey(_ context.Context, keyID string) (APIKeyRecord, bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	record, ok := s.keys[keyID]
	return record, ok, nil
}

func (s *testStore) ListDevices(_ context.Context, userID string) ([]Device, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]Device(nil), s.devices[userID]...), nil
}

func (s *testStore) revoke(keyID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	record := s.keys[keyID]
	record.Revoked = true
	s.keys[keyID] = record
}

func testKey(t *testing.T, userID, clientID string, grants []string, expiry *time.Time) (APIKeyRecord, string) {
	t.Helper()
	record, token, err := NewAPIKey(userID, clientID, grants, expiry)
	if err != nil {
		t.Fatal(err)
	}
	keyID, raw, ok := parseAPIKey(token)
	if !ok || keyID != record.KeyID {
		t.Fatal("generated API key token failed parsing")
	}
	if record.SecretHash != sha256.Sum256(raw) {
		t.Fatal("API key record did not store only the secret hash")
	}
	return record, token
}

func TestAPIKeyMCPPrincipalScopeAndRevocation(t *testing.T) {
	expired := time.Now().Add(-time.Minute)
	a, tokenA := testKey(t, "user-a", "client-a", []string{"metadata"}, nil)
	b, tokenB := testKey(t, "user-b", "client-b", []string{"metadata"}, nil)
	noMetadata, tokenNoMetadata := testKey(t, "user-a", "client-no-metadata", nil, nil)
	old, tokenExpired := testKey(t, "user-a", "client-expired", []string{"metadata"}, &expired)
	store := &testStore{
		keys: map[string]APIKeyRecord{
			a.KeyID: a, b.KeyID: b, noMetadata.KeyID: noMetadata, old.KeyID: old,
		},
		devices: map[string][]Device{
			"user-a": {{DeviceID: "device-a", Name: "A's phone", SyncState: "ready"}},
			"user-b": {{DeviceID: "device-b", Name: "B's phone", SyncState: "never-synced"}},
		},
	}
	if _, ok, err := authenticateAPIKey(context.Background(), store, tokenA, time.Now()); err != nil || !ok {
		t.Fatalf("generated API key did not authenticate: ok=%v err=%v", ok, err)
	}
	server := httptest.NewTLSServer(NewHandler(store, store, nil, nil, nil))
	defer server.Close()
	req, _ := http.NewRequest(http.MethodPost, server.URL+"/mcp", strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer "+tokenA)
	req.Header.Set("Content-Type", "application/json")
	res, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode == http.StatusUnauthorized {
		t.Fatal("direct authenticated MCP request was rejected")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	connect := func(token string) *mcp.ClientSession {
		t.Helper()
		endpoint, err := url.Parse(server.URL + "/mcp")
		if err != nil {
			t.Fatal(err)
		}
		client := &http.Client{Transport: authRoundTripper{
			base:  server.Client().Transport,
			token: token,
		}}
		session, err := mcp.NewClient(&mcp.Implementation{Name: "handsetbridge-test-client", Version: "0"}, nil).
			Connect(ctx, &mcp.StreamableClientTransport{Endpoint: endpoint.String(), HTTPClient: client},
				&mcp.ClientSessionOptions{ProtocolVersion: protocolRevision})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = session.Close() })
		return session
	}
	call := &mcp.CallToolParams{Name: "handsetbridge_list_devices", Arguments: map[string]any{}}
	readDevice := func(session *mcp.ClientSession, expectedID string) {
		t.Helper()
		result, err := session.CallTool(ctx, call)
		if err != nil || result.IsError {
			t.Fatalf("authorized list failed: result=%v err=%v", result, err)
		}
		data, err := json.Marshal(result.StructuredContent)
		if err != nil {
			t.Fatal(err)
		}
		var page devicePage
		if err := json.Unmarshal(data, &page); err != nil {
			t.Fatal(err)
		}
		if len(page.Items) != 1 || page.Items[0].DeviceID != expectedID ||
			len(page.Freshness) != 1 || page.Freshness[0].DeviceID != expectedID {
			t.Fatalf("principal scope or freshness leaked: %s", data)
		}
	}
	sessionA, sessionB := connect(tokenA), connect(tokenB)
	readDevice(sessionA, "device-a")
	readDevice(sessionB, "device-b")

	denied := connect(tokenNoMetadata)
	result, err := denied.CallTool(ctx, call)
	if err != nil || !result.IsError {
		t.Fatalf("metadata grant omission must deny list: result=%v err=%v", result, err)
	}

	store.revoke(a.KeyID)
	if _, err := sessionA.CallTool(ctx, call); err == nil {
		t.Fatal("revoked API key made another successful tool call")
	}
	readDevice(sessionB, "device-b")

	for _, token := range []string{"", "not-a-handsetbridge-key", tokenExpired} {
		req, _ := http.NewRequest(http.MethodPost, server.URL+"/mcp", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusUnauthorized {
			t.Fatalf("invalid credential status=%d", res.StatusCode)
		}
	}
}

func TestMCPRejectsBrowserOriginAndUnsupportedMethod(t *testing.T) {
	record, token := testKey(t, "user-a", "client-a", []string{"metadata"}, nil)
	store := &testStore{keys: map[string]APIKeyRecord{record.KeyID: record}}
	server := httptest.NewTLSServer(NewHandler(store, store, nil, nil, nil))
	defer server.Close()

	req, _ := http.NewRequest(http.MethodPost, server.URL+"/mcp", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Origin", "https://untrusted.example")
	res, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("browser Origin status=%d", res.StatusCode)
	}

	req, _ = http.NewRequest(http.MethodGet, server.URL+"/mcp", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	res, err = server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET /mcp status=%d", res.StatusCode)
	}
}

func TestAPIKeyParserAcceptsURLSafeUnderscores(t *testing.T) {
	const id = "0011223344556677"
	secret := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{0xff}, 32))
	token := apiKeyPrefix + "." + id + "." + secret
	parsedID, parsedSecret, ok := parseAPIKey(token)
	if !ok || parsedID != id || !bytes.Equal(parsedSecret, bytes.Repeat([]byte{0xff}, 32)) {
		t.Fatal("API key parser rejected a valid URL-safe secret containing underscores")
	}
}

type authRoundTripper struct {
	base  http.RoundTripper
	token string
}

func (rt authRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	next := req.Clone(req.Context())
	next.Header.Set("Authorization", "Bearer "+rt.token)
	return rt.base.RoundTrip(next)
}

type mcpAppTestMessages struct{ page MessagePage }

func (m mcpAppTestMessages) ListConversations(context.Context, string, string, ConversationFilter, bool, string, int) (ConversationPage, error) {
	return ConversationPage{}, nil
}

func (m mcpAppTestMessages) ReadMessages(context.Context, string, string, MessageReadFilter, bool, string, int) (MessagePage, error) {
	return m.page, nil
}

func (m mcpAppTestMessages) SearchMessages(context.Context, string, string, MessageSearchFilter, bool, string, int) (MessagePage, error) {
	return m.page, nil
}

func TestMCPAppsArePerClientOptInAndKeepToolFallback(t *testing.T) {
	enabledKey, enabledToken := testKey(t, "user-a", "search-agent", []string{"metadata", "bodies"}, nil)
	enabledKey.MCPAppsEnabled = true
	disabledKey, disabledToken := testKey(t, "user-a", "plain-agent", []string{"metadata", "bodies"}, nil)
	body := "The invoice is ready."
	simID := "sim-a"
	page := MessagePage{Items: []MessageView{{
		MessageID: "message-a", DeviceID: "device-a", SIMID: &simID,
		ConversationID: "conversation-a", AddressOriginal: "+15550000001",
		Direction: "incoming", Body: &body, Channel: channelSMS,
	}}}
	store := &testStore{keys: map[string]APIKeyRecord{
		enabledKey.KeyID: enabledKey, disabledKey.KeyID: disabledKey,
	}}
	messages := mcpAppTestMessages{page: page}
	server := httptest.NewTLSServer(NewHandler(store, store, nil, messages, nil))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	connect := func(token string, advertiseUI bool) *mcp.ClientSession {
		t.Helper()
		endpoint, err := url.Parse(server.URL + "/mcp")
		if err != nil {
			t.Fatal(err)
		}
		clientOptions := &mcp.ClientOptions{Capabilities: &mcp.ClientCapabilities{}}
		if advertiseUI {
			clientOptions.Capabilities.AddExtension("io.modelcontextprotocol/ui", nil)
		}
		client := &http.Client{Transport: authRoundTripper{
			base: server.Client().Transport, token: token,
		}}
		session, err := mcp.NewClient(
			&mcp.Implementation{Name: "handsetbridge-app-test", Version: "0"},
			clientOptions,
		).Connect(ctx, &mcp.StreamableClientTransport{Endpoint: endpoint.String(), HTTPClient: client},
			&mcp.ClientSessionOptions{ProtocolVersion: protocolRevision})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = session.Close() })
		return session
	}

	enabled := connect(enabledToken, true)
	tools, err := enabled.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var appMetadataFound bool
	for _, tool := range tools.Tools {
		if tool.Name == "handsetbridge_search_messages" {
			ui, ok := tool.Meta["ui"].(map[string]any)
			appMetadataFound = ok && ui["resourceUri"] == mcpAppResourceURI
		}
	}
	if !appMetadataFound {
		t.Fatal("enabled client did not receive the search UI resource metadata")
	}
	resource, err := enabled.ReadResource(ctx, &mcp.ReadResourceParams{URI: mcpAppResourceURI})
	if err != nil || len(resource.Contents) != 1 ||
		resource.Contents[0].MIMEType != mcpAppMIMEType ||
		!strings.Contains(resource.Contents[0].Text, "Conversation") {
		t.Fatalf("enabled client could not read the app resource: result=%v err=%v", resource, err)
	}

	enabledWithoutCapability := connect(enabledToken, false)
	if _, err := enabledWithoutCapability.ReadResource(ctx, &mcp.ReadResourceParams{URI: mcpAppResourceURI}); err == nil {
		t.Fatal("client without the MCP Apps capability read the UI resource")
	}

	disabled := connect(disabledToken, true)
	tools, err = disabled.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools.Tools {
		if tool.Name == "handsetbridge_search_messages" {
			if _, ok := tool.Meta["ui"]; ok {
				t.Fatal("disabled client received UI metadata")
			}
		}
	}
	if _, err := disabled.ReadResource(ctx, &mcp.ReadResourceParams{URI: mcpAppResourceURI}); err == nil {
		t.Fatal("disabled client read the MCP App resource")
	}
	result, err := disabled.CallTool(ctx, &mcp.CallToolParams{
		Name: "handsetbridge_search_messages", Arguments: map[string]any{"query": "invoice"},
	})
	if err != nil || result.IsError {
		t.Fatalf("disabled client lost ordinary search fallback: result=%v err=%v", result, err)
	}
	raw, err := json.Marshal(result.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var fallback MessagePage
	if err := json.Unmarshal(raw, &fallback); err != nil || len(fallback.Items) != 1 ||
		fallback.Items[0].Body == nil || *fallback.Items[0].Body != body {
		t.Fatalf("ordinary search result was not preserved: data=%s err=%v", raw, err)
	}

	store.mu.Lock()
	enabledKey.MCPAppsEnabled = false
	store.keys[enabledKey.KeyID] = enabledKey
	store.mu.Unlock()
	if _, err := enabled.ReadResource(ctx, &mcp.ReadResourceParams{URI: mcpAppResourceURI}); err == nil {
		t.Fatal("resource remained available after the admin disabled MCP Apps")
	}
}
