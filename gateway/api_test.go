package gateway

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type apiTestClient struct {
	h     *gatewayHarness
	token string
	keyID string
}

func (h *gatewayHarness) apiClient(user, client string, grants ...string) apiTestClient {
	h.t.Helper()
	record, token := testKey(h.t, user, client, grants, nil)
	if err := h.vault.StoreAPIKey(h.ctx, record); err != nil {
		h.t.Fatal(err)
	}
	return apiTestClient{h, token, record.KeyID}
}

func (c apiTestClient) viaMCP() *gatewayHarness {
	h := *c.h
	h.t.Helper()
	client := &http.Client{Transport: authRoundTripper{base: h.server.Client().Transport, token: c.token}}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "api-parity-test", Version: "0"}, nil).
		Connect(h.ctx, &mcp.StreamableClientTransport{Endpoint: h.server.URL + "/mcp", HTTPClient: client},
			&mcp.ClientSessionOptions{ProtocolVersion: protocolRevision})
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { _ = session.Close() })
	h.session = session
	return &h
}

func (c apiTestClient) request(method, operation, body string, headers http.Header, status int, code string) []byte {
	t := c.h.t
	t.Helper()
	req, err := http.NewRequestWithContext(c.h.ctx, method, c.h.server.URL+"/api/v1/"+operation, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("Authorization", "Bearer "+c.token)
	for name, values := range headers {
		req.Header[name] = values
	}
	res, err := c.h.server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != status || res.Header.Get("Cache-Control") != "no-store" ||
		res.Header.Get("Content-Type") != "application/json" || !json.Valid(raw) {
		t.Fatalf("%s %s: status %d, expected %d with non-cacheable JSON", method, operation, res.StatusCode, status)
	}
	if status == http.StatusMethodNotAllowed && res.Header.Get("Allow") != "POST" {
		t.Fatal("missing Allow: POST")
	}
	if code != "" && string(bytes.TrimSpace(raw)) != `{"error":{"code":"`+code+`"}}` {
		t.Fatalf("%s: expected only the public error code %s", operation, code)
	}
	return raw
}

func (c apiTestClient) post(operation string, input, out any) []byte {
	c.h.t.Helper()
	body, err := json.Marshal(input)
	if err != nil {
		c.h.t.Fatal(err)
	}
	raw := c.request("POST", operation, string(body), nil, 200, "")
	if err := json.Unmarshal(raw, out); err != nil {
		c.h.t.Fatal(err)
	}
	return raw
}

func (c apiTestClient) reject(operation string, input any, status int, code string) {
	c.h.t.Helper()
	body, err := json.Marshal(input)
	if err != nil {
		c.h.t.Fatal(err)
	}
	c.request("POST", operation, string(body), nil, status, code)
}

func TestJSONAPIReadsRespectGrantsAndMatchMCP(t *testing.T) {
	h := newHarness(t)
	phone, ack := h.connectedPhone(simKey(0))
	for _, text := range []string{"synthetic first", "synthetic second"} {
		frame := phone.upsertFrame(text)
		phone.write(frame)
		phone.awaitAck(frame.Sequence)
	}
	reader := h.apiClient(testUser, "reader", "metadata", "bodies")
	metadata := h.apiClient(testUser, "metadata", "metadata")
	var devices devicePage
	metadata.post("list_devices", struct{}{}, &devices)
	if len(devices.Items) != 1 || !devices.Items[0].Online || !reflect.DeepEqual(devices.Items, h.devices()) {
		t.Fatal("JSON and MCP did not expose the same live phone inventory")
	}
	scope := map[string]any{"device_id": phone.pairing.DeviceID, "sim_id": nil}
	var conversations ConversationPage
	raw := metadata.post("list_conversations", scope, &conversations)
	if len(conversations.Items) != 1 || conversations.Items[0].MessageCount != 2 ||
		conversations.Items[0].LatestMessage.BodyAccess != "not_granted" || bytes.Contains(raw, []byte("synthetic")) {
		t.Fatal("unknown-SIM conversation listing failed or leaked a body")
	}
	read := map[string]any{"conversation_id": conversations.Items[0].ConversationID, "limit": 1}
	var page MessagePage
	raw = metadata.post("read_messages", read, &page)
	if len(page.Items) != 1 || page.Items[0].Body != nil || page.NextCursor == nil || bytes.Contains(raw, []byte("synthetic")) {
		t.Fatal("metadata-only read leaked a body or did not paginate")
	}
	read["cursor"] = *page.NextCursor
	reader.reject("read_messages", read, 400, "INVALID_ARGUMENT")
	metadata.post("read_messages", read, &page)
	if len(page.Items) != 1 || page.NextCursor != nil {
		t.Fatal("second page missing or incomplete")
	}
	search := map[string]any{"query": "synthetic", "direction": "incoming"}
	metadata.reject("search_messages", search, 403, "BODIES_GRANT_REQUIRED")
	reader.post("search_messages", search, &page)
	var viaMCP MessagePage
	h.mustTool("handsetbridge_search_messages", search, &viaMCP)
	if len(page.Items) != 2 || page.Items[0].Body == nil || *page.Items[0].Body != "synthetic second" ||
		!reflect.DeepEqual(page, viaMCP) {
		t.Fatal("authorized search should match MCP, newest first")
	}
	key, token := testKey(t, testUser, "one-sim", []string{"metadata", "bodies"}, nil)
	key.Scope = []AccessTarget{{DeviceID: phone.pairing.DeviceID, SIMID: ack.SIMs[0].SIMID}}
	if err := h.vault.StoreAPIKey(h.ctx, key); err != nil {
		t.Fatal(err)
	}
	restricted := apiTestClient{h, token, key.KeyID}
	restricted.post("search_messages", search, &page)
	if len(page.Items) != 0 {
		t.Fatal("a key scoped to one SIM accessed messages with unknown SIMs")
	}
	if err := h.vault.CreateUser(h.ctx, "another"); err != nil {
		t.Fatal(err)
	}
	other := h.apiClient("another", "reader", "metadata", "bodies")
	other.post("search_messages", search, &page)
	if len(page.Items) != 0 || len(page.Freshness) != 0 {
		t.Fatal("cross-user search exposed messages or devices")
	}
}

func TestJSONAPISendOwnershipAndIdempotencyAcrossMCP(t *testing.T) {
	h := newHarness(t, WithMaxSendsPerHour(1))
	device, sim := h.offlineDevice(simKey(0))
	owner := h.apiClient(testUser, testClient, "send")
	other := h.apiClient(testUser, "another", "send")
	metadata := h.apiClient(testUser, "metadata", "metadata")
	owner.reject("list_devices", struct{}{}, 403, "METADATA_GRANT_REQUIRED")
	owner.reject("send_sms", sendArgs(device.DeviceID, sim, "synthetic", nil), 409, "DEVICE_OFFLINE")
	args := queueArgs(device.DeviceID, sim, "synthetic private text")
	args["idempotency_key"] = "synthetic-key"
	metadata.reject("send_sms", args, 403, "SEND_GRANT_REQUIRED")
	var command SendCommand
	raw := owner.post("send_sms", args, &command)
	if command.State != "queued" || command.CommandID == "" || bytes.Contains(raw, []byte("synthetic")) ||
		bytes.Contains(raw, []byte("recipient")) {
		t.Fatal("expected a queued ledger entry without private send arguments")
	}
	var replay SendCommand
	owner.viaMCP().mustTool("handsetbridge_send_sms", args, &replay)
	if replay.CommandID != command.CommandID {
		t.Fatal("MCP replay created another command")
	}
	args["text"] = "changed"
	owner.reject("send_sms", args, 409, "IDEMPOTENCY_CONFLICT")
	args["idempotency_key"] = "another-key"
	owner.reject("send_sms", args, 429, "RATE_LIMITED")
	id := map[string]string{"command_id": command.CommandID}
	for _, op := range []string{"get_send_status", "cancel_send"} {
		other.reject(op, id, 404, "NOT_FOUND")
		metadata.reject(op, id, 403, "SEND_GRANT_REQUIRED")
		expectCode(t, h.tool("handsetbridge_"+op, map[string]any{"command_id": command.CommandID}, nil), "NOT_FOUND")
	}
	owner.post("get_send_status", id, &command)
	if command.State != "queued" {
		t.Fatal("another client changed the command")
	}
	owner.post("cancel_send", id, &command)
	if command.State != "cancelled" || len(command.History) != 2 || h.status(command.CommandID).State != "cancelled" {
		t.Fatal("cancellation was not durable")
	}
}

func TestJSONAPIUsesLivePhoneAndMCPReports(t *testing.T) {
	h := newHarness(t)
	phone, ack := h.connectedPhone(simKey(0))
	owner := h.apiClient(testUser, testClient, "send")
	args := sendArgs(phone.pairing.DeviceID, ack.SIMs[0].SIMID, "synthetic", nil)
	var command SendCommand
	owner.post("send_sms", args, &command)
	frame := phone.command()
	if frame.CommandID != command.CommandID || command.State != "dispatched" {
		t.Fatal("send did not dispatch over the live phone connection")
	}
	report := phone.report(frame, "submitted", false, "", submittedParts(time.Now().UTC()))
	phone.expectCommandAck(report, "submitted")
	id := map[string]any{"command_id": command.CommandID}
	owner.viaMCP().mustTool("handsetbridge_get_send_status", id, &command)
	if command.State != "submitted" || len(command.Parts) != 1 {
		t.Fatal("MCP did not see the phone report for the JSON command")
	}
	owner.reject("cancel_send", id, 409, "TOO_LATE")
}

func TestJSONAPIRequestBoundary(t *testing.T) {
	h := newHarness(t)
	client := h.apiClient(testUser, "app", "metadata", "bodies", "send")
	client.request("GET", "list_devices", "", nil, 405, "METHOD_NOT_ALLOWED")
	client.request("POST", "missing", "{}", nil, 404, "NOT_FOUND")
	client.request("POST", "list_devices?query=secret", "{}", nil, 400, "INVALID_ARGUMENT")
	client.request("POST", "list_devices", "{}", http.Header{"Origin": {"null"}}, 403, "ORIGIN_FORBIDDEN")
	client.request("POST", "list_devices", "{}", http.Header{"Authorization": nil}, 401, "UNAUTHORIZED")
	client.request("POST", "list_devices", "{}", http.Header{"Authorization": {"Bearer invalid"}}, 401, "UNAUTHORIZED")
	client.request("POST", "list_devices", "{}", http.Header{"Authorization": {"Bearer " + client.token, "Bearer invalid"}}, 401, "UNAUTHORIZED")
	client.request("POST", "list_devices", "{}"+strings.Repeat(" ", 256<<10), nil, 413, "REQUEST_TOO_LARGE")
	for _, headers := range []http.Header{
		{"Content-Type": nil}, {"Content-Type": {"text/plain"}}, {"Content-Type": {"application/json; charset=latin1"}},
		{"Content-Encoding": {"gzip"}},
	} {
		client.request("POST", "list_devices", "{}", headers, 415, "UNSUPPORTED_MEDIA_TYPE")
	}
	for _, body := range []string{"", "{", `null`, "[]", `{} {}`, `{"sensitive-field":true}`} {
		client.request("POST", "list_devices", body, nil, 400, "INVALID_ARGUMENT")
	}
	for _, body := range []string{
		`{}`, `{"query":null}`, `{"Query":"secret"}`, `{"query":"first","query":"second"}`,
		`{"query":"secret","limit":null}`, `{"query":"secret","limit":201}`,
		`{"query":"secret","after":"not-a-timestamp"}`, "{\"query\":\"\xff\"}",
	} {
		client.request("POST", "search_messages", body, nil, 400, "INVALID_ARGUMENT")
	}
	client.request("POST", "list_conversations", `{"device_id":"test"}`, nil, 400, "INVALID_ARGUMENT")
	client.request("POST", "get_send_status", `{}`, nil, 400, "INVALID_ARGUMENT")
	send := sendArgs("test", "test", "synthetic", nil)
	delete(send, "allow_queue")
	client.reject("send_sms", send, 400, "INVALID_ARGUMENT")
	send["allow_queue"] = nil
	client.reject("send_sms", send, 400, "INVALID_ARGUMENT")
	send["allow_queue"] = false
	send["wait_ms"] = 1 << 60
	client.reject("send_sms", send, 400, "INVALID_ARGUMENT")

	r := httptest.NewRequest("POST", "/api/v1/list_devices", strings.NewReader("{}"))
	r.Header.Set("Authorization", "Bearer "+client.token)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.server.Config.Handler.ServeHTTP(w, r)
	if w.Code != 400 || !strings.Contains(w.Body.String(), "TLS_REQUIRED") {
		t.Fatal("plaintext HTTP request accepted")
	}
	if err := h.vault.RevokeAPIKey(h.ctx, testUser, client.keyID); err != nil {
		t.Fatal(err)
	}
	client.request("POST", "list_devices", "{}", nil, 401, "UNAUTHORIZED")
	if err := h.vault.Close(); err != nil {
		t.Fatal(err)
	}
	client.request("POST", "list_devices", "{}", nil, 503, "UNAVAILABLE")
}
