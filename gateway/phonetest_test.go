package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	testUser   = "user"
	testClient = "client"
	waitFor    = 5 * time.Second
)

// gatewayHarness is a real TLS gateway (NewHandler over a vault) with an MCP
// client authenticated for the whole grant set.
type gatewayHarness struct {
	t       *testing.T
	ctx     context.Context
	vault   *Vault
	server  *httptest.Server
	session *mcp.ClientSession
}

func newHarness(t *testing.T, options ...HandlerOption) *gatewayHarness {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	vault, err := OpenVault(ctx, filepath.Join(t.TempDir(), "gateway.db"), bytes.Repeat([]byte{0x5a}, 32))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = vault.Close() })
	if err := vault.CreateUser(ctx, testUser); err != nil {
		t.Fatal(err)
	}
	record, token := testKey(t, testUser, testClient, []string{"metadata", "bodies", "send"}, nil)
	if err := vault.StoreAPIKey(ctx, record); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewTLSServer(NewHandler(vault, vault, vault, vault, vault,
		append([]HandlerOption{WithContacts(vault), WithContactEdits(vault)}, options...)...))
	t.Cleanup(server.Close)
	endpoint, err := url.Parse(server.URL + "/mcp")
	if err != nil {
		t.Fatal(err)
	}
	httpClient := &http.Client{Transport: authRoundTripper{base: server.Client().Transport, token: token}}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "handsetbridge-phone-test", Version: "0"}, nil).
		Connect(ctx, &mcp.StreamableClientTransport{Endpoint: endpoint.String(), HTTPClient: httpClient},
			&mcp.ClientSessionOptions{ProtocolVersion: protocolRevision})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return &gatewayHarness{t: t, ctx: ctx, vault: vault, server: server, session: session}
}

// tool calls an MCP tool. It returns the error text of a failed call ("" on
// success) and decodes the structured result into out when given.
func (h *gatewayHarness) tool(name string, args map[string]any, out any) string {
	h.t.Helper()
	result, err := h.session.CallTool(h.ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		h.t.Fatalf("%s: transport error: %v", name, err)
	}
	if result.IsError {
		var text []string
		for _, content := range result.Content {
			if part, ok := content.(*mcp.TextContent); ok {
				text = append(text, part.Text)
			}
		}
		return strings.Join(text, " ")
	}
	if out != nil {
		raw, err := json.Marshal(result.StructuredContent)
		if err != nil {
			h.t.Fatal(err)
		}
		if err := json.Unmarshal(raw, out); err != nil {
			h.t.Fatalf("%s: undecodable result %s: %v", name, raw, err)
		}
	}
	return ""
}

func (h *gatewayHarness) mustTool(name string, args map[string]any, out any) {
	h.t.Helper()
	if text := h.tool(name, args, out); text != "" {
		h.t.Fatalf("%s failed: %s", name, text)
	}
}

func (h *gatewayHarness) devices() []Device {
	h.t.Helper()
	var page devicePage
	h.mustTool("handsetbridge_list_devices", map[string]any{}, &page)
	return page.Items
}

func (h *gatewayHarness) device(id string) Device {
	h.t.Helper()
	for _, device := range h.devices() {
		if device.DeviceID == id {
			return device
		}
	}
	h.t.Fatalf("device %s is not listed", id)
	return Device{}
}

func (h *gatewayHarness) waitOnline(deviceID string, want bool) {
	h.t.Helper()
	deadline := time.Now().Add(waitFor)
	for time.Now().Before(deadline) {
		online, listed := false, false
		for _, device := range h.devices() {
			if device.DeviceID == deviceID {
				online, listed = device.Online, true
			}
		}
		// A revoked device is unlisted, which is as offline as it gets.
		if online == want && (listed || !want) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	h.t.Fatalf("device %s never became online=%v", deviceID, want)
}

func (h *gatewayHarness) postPair(request phonePairRequest) (*http.Response, PairingResult) {
	h.t.Helper()
	body, err := json.Marshal(request)
	if err != nil {
		h.t.Fatal(err)
	}
	response, err := h.server.Client().Post(h.server.URL+"/phone/pair", "application/json", bytes.NewReader(body))
	if err != nil {
		h.t.Fatal(err)
	}
	defer response.Body.Close()
	var result PairingResult
	if response.StatusCode == http.StatusOK {
		if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
			h.t.Fatal(err)
		}
	}
	return response, result
}

func (h *gatewayHarness) newCode() string {
	h.t.Helper()
	code, err := h.vault.CreatePairingCode(h.ctx, testUser, time.Now().Add(time.Minute))
	if err != nil {
		h.t.Fatal(err)
	}
	return code
}

func (h *gatewayHarness) pair(name string) PairingResult {
	h.t.Helper()
	response, result := h.postPair(phonePairRequest{PairingCode: h.newCode(), DeviceName: name, HistoryDays: 90})
	if response.StatusCode != http.StatusOK {
		h.t.Fatalf("pairing returned %d", response.StatusCode)
	}
	return result
}

func (h *gatewayHarness) status(commandID string) SendCommand {
	h.t.Helper()
	command, err := h.vault.GetSendStatus(h.ctx, testUser, testClient, commandID)
	if err != nil {
		h.t.Fatal(err)
	}
	return command
}

func (h *gatewayHarness) dispatchCount(commandID string) int {
	h.t.Helper()
	return queryInt(h.t, h.vault, `SELECT dispatch_count FROM vault.send_commands WHERE command_id=?`, commandID)
}

func (h *gatewayHarness) send(args map[string]any) (SendCommand, string) {
	h.t.Helper()
	var command SendCommand
	text := h.tool("handsetbridge_send_sms", args, &command)
	return command, text
}

func sendArgs(deviceID, simID, text string, extra map[string]any) map[string]any {
	args := map[string]any{
		"device_id": deviceID, "sim_id": simID, "recipient": "+15550100", "text": text, "allow_queue": false,
	}
	for key, value := range extra {
		args[key] = value
	}
	return args
}

func queueArgs(deviceID, simID, text string) map[string]any {
	return sendArgs(deviceID, simID, text, map[string]any{
		"allow_queue": true, "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
	})
}

type received struct {
	kind string
	data []byte
	err  error
}

// testPhone is an in-process phone speaking protocol v1 over a real WSS
// connection. A reader goroutine keeps the socket draining so timeouts in the
// test never cancel a websocket read (which would close the connection).
type testPhone struct {
	t       *testing.T
	h       *gatewayHarness
	conn    *websocket.Conn
	pairing PairingResult
	frames  chan received
	seq     int64
}

func (h *gatewayHarness) dial(pairing PairingResult) (*testPhone, *http.Response, error) {
	h.t.Helper()
	conn, response, err := websocket.Dial(h.ctx, "wss"+strings.TrimPrefix(h.server.URL, "https")+"/phone/ws",
		&websocket.DialOptions{
			HTTPClient: h.server.Client(),
			HTTPHeader: http.Header{"Authorization": {"Bearer " + pairing.DeviceToken}},
		})
	if err != nil {
		return nil, response, err
	}
	conn.SetReadLimit(1 << 20)
	phone := &testPhone{t: h.t, h: h, conn: conn, pairing: pairing, frames: make(chan received, 512)}
	go phone.pump()
	h.t.Cleanup(func() { _ = conn.CloseNow() })
	return phone, response, nil
}

func (h *gatewayHarness) connect(pairing PairingResult) *testPhone {
	h.t.Helper()
	phone, _, err := h.dial(pairing)
	if err != nil {
		h.t.Fatal(err)
	}
	return phone
}

func (p *testPhone) pump() {
	defer close(p.frames)
	for {
		_, data, err := p.conn.Read(p.h.ctx)
		if err != nil {
			p.frames <- received{err: err}
			return
		}
		var envelope struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal(data, &envelope)
		p.frames <- received{kind: envelope.Type, data: data}
	}
}

func (p *testPhone) write(frame any) {
	p.t.Helper()
	data, err := json.Marshal(frame)
	if err != nil {
		p.t.Fatal(err)
	}
	p.writeRaw(websocket.MessageText, data)
}

func (p *testPhone) writeRaw(kind websocket.MessageType, data []byte) {
	p.t.Helper()
	if err := p.conn.Write(p.h.ctx, kind, data); err != nil {
		p.t.Fatalf("phone write: %v", err)
	}
}

// next returns the next gateway frame or fails after waitFor.
func (p *testPhone) next() received {
	p.t.Helper()
	select {
	case frame, ok := <-p.frames:
		if !ok {
			p.t.Fatal("phone socket already closed")
		}
		if frame.err != nil {
			p.t.Fatalf("phone socket closed while waiting for a frame: %v", frame.err)
		}
		return frame
	case <-time.After(waitFor):
		p.t.Fatal("timed out waiting for a gateway frame")
	}
	return received{}
}

func (p *testPhone) expect(kind string, out any) {
	p.t.Helper()
	frame := p.next()
	if frame.kind != kind {
		p.t.Fatalf("got %q frame %s, want %q", frame.kind, frame.data, kind)
	}
	if out != nil {
		if err := json.Unmarshal(frame.data, out); err != nil {
			p.t.Fatal(err)
		}
	}
}

// expectSilence fails if any frame or close arrives within d.
func (p *testPhone) expectSilence(d time.Duration) {
	p.t.Helper()
	select {
	case frame, ok := <-p.frames:
		if !ok || frame.err != nil {
			p.t.Fatalf("socket closed during expected silence: %v", frame.err)
		}
		p.t.Fatalf("unexpected %q frame: %s", frame.kind, frame.data)
	case <-time.After(d):
	}
}

// expectClose waits for the socket to close and returns the close code.
func (p *testPhone) expectClose() websocket.StatusCode {
	p.t.Helper()
	deadline := time.After(waitFor)
	for {
		select {
		case frame, ok := <-p.frames:
			if !ok {
				p.t.Fatal("socket ended without a close status")
			}
			if frame.err != nil {
				status := websocket.CloseStatus(frame.err)
				if status == -1 {
					p.t.Fatalf("socket failed without a close frame: %v", frame.err)
				}
				return status
			}
		case <-deadline:
			p.t.Fatal("socket was not closed")
		}
	}
}

func (p *testPhone) expectFatal(code string) {
	p.t.Helper()
	var frame errorFrame
	p.expect("error", &frame)
	if frame.Code != code || frame.Version != 1 {
		p.t.Fatalf("got error %#v, want %s", frame, code)
	}
	if status := p.expectClose(); status != websocket.StatusPolicyViolation {
		p.t.Fatalf("fatal error closed with %d, want 1008", status)
	}
}

func (p *testPhone) disconnect() {
	_ = p.conn.Close(websocket.StatusNormalClosure, "")
}

type helloOptions struct {
	SendingEnabled  bool
	BackfillPending bool
	SIMs            []helloSIM
	Known           []string
	StreamID        string
}

func simKey(slot int) helloSIM {
	return helloSIM{
		Key: fmt.Sprintf("slot%d-carrier-test", slot), Slot: slot, SubscriptionID: slot + 1,
		Carrier: "Synthetic carrier", DisplayName: fmt.Sprintf("SIM %d", slot+1),
	}
}

func (p *testPhone) sendHello(options helloOptions) {
	p.t.Helper()
	streamID := options.StreamID
	if streamID == "" {
		streamID = p.pairing.StreamID
	}
	known := options.Known
	if known == nil {
		known = []string{}
	}
	sims := options.SIMs
	if sims == nil {
		sims = []helloSIM{}
	}
	p.write(helloFrame{
		Version: 1, Type: "hello", StreamID: streamID, AppVersion: "0.2.0-test", AndroidSDK: 34,
		Clock: time.Now().UTC(), SendingEnabled: options.SendingEnabled,
		BackfillPending: options.BackfillPending, SIMs: sims, KnownCommands: known,
	})
}

func (p *testPhone) hello(options helloOptions) helloAckFrame {
	p.t.Helper()
	p.sendHello(options)
	var ack helloAckFrame
	p.expect("hello_ack", &ack)
	p.seq = ack.Ack
	return ack
}

func (p *testPhone) upsertFrame(body string) PhoneFrame {
	p.t.Helper()
	p.seq++
	return PhoneFrame{
		Version: 1, Type: "message.upsert", StreamID: p.pairing.StreamID, Sequence: p.seq,
		EventID: fmt.Sprintf("00000000-0000-4000-8000-%012d", p.seq),
		Message: PhoneMessage{
			MessageKey: fmt.Sprintf("p%d", p.seq), AddressOriginal: "+15550101", Direction: "incoming",
			OccurredAt: time.Date(2026, 12, 1, 0, 0, int(p.seq), 0, time.UTC), Read: true, Body: body,
		},
	}
}

// upsertKeyed is upsertFrame for a message whose identity the test controls.
// Every call still gets a fresh seq and event_id, like a real re-upload.
func (p *testPhone) upsertKeyed(key, body string) PhoneFrame {
	p.t.Helper()
	frame := p.upsertFrame(body)
	frame.Message.MessageKey = key
	return frame
}

// awaitAck reads acknowledgements until one covers seq.
func (p *testPhone) awaitAck(seq int64) {
	p.t.Helper()
	for {
		var ack ackFrame
		p.expect("ack", &ack)
		if ack.Type != "ack" || ack.Version != 1 || ack.StreamID != p.pairing.StreamID {
			p.t.Fatalf("malformed ack %#v", ack)
		}
		if ack.Ack >= seq {
			if ack.Ack != seq {
				p.t.Fatalf("ack %d overshot %d", ack.Ack, seq)
			}
			return
		}
	}
}

func (p *testPhone) command() commandFrame {
	p.t.Helper()
	var command commandFrame
	p.expect("command", &command)
	if command.Version != 1 || len(command.DeliveryToken) != 64 {
		p.t.Fatalf("malformed command frame %#v", command)
	}
	return command
}

func (p *testPhone) received(commandID string) {
	p.t.Helper()
	p.write(commandReceivedFrame{Version: 1, Type: "command.received", CommandID: commandID})
}

var reportCounter int

func (p *testPhone) report(command commandFrame, state string, notAttempted bool, reason string, parts []CommandPart) commandReportFrame {
	p.t.Helper()
	reportCounter++
	frame := commandReportFrame{
		Version: 1, Type: "command.report", CommandID: command.CommandID, DeliveryToken: command.DeliveryToken,
		Report: deliveryReport{
			EventID: fmt.Sprintf("11111111-0000-4000-8000-%012d", reportCounter), State: state, NotAttempted: notAttempted,
		},
		Reason: reason, Parts: parts,
	}
	p.write(frame)
	return frame
}

func (p *testPhone) expectCommandAck(frame commandReportFrame, wantState string) {
	p.t.Helper()
	var ack commandAckFrame
	p.expect("command.ack", &ack)
	if ack.CommandID != frame.CommandID || ack.EventID != frame.Report.EventID || ack.State != wantState {
		p.t.Fatalf("command.ack %#v does not match report %#v (want state %s)", ack, frame.Report, wantState)
	}
}

func (p *testPhone) expectInvalidReport(commandID string) {
	p.t.Helper()
	var frame errorFrame
	p.expect("error", &frame)
	if frame.Code != "INVALID_REPORT" || frame.CommandID != commandID {
		p.t.Fatalf("got %#v, want a non-fatal INVALID_REPORT for %s", frame, commandID)
	}
}

// barrier returns once the gateway has processed every frame sent so far: it
// reads frames strictly in order, so the ack of one more upsert proves it.
func (p *testPhone) barrier() {
	p.t.Helper()
	frame := p.upsertFrame("barrier")
	p.write(frame)
	p.awaitAck(frame.Sequence)
}

// connectedPhone pairs a new device and completes a hello with sending on.
func (h *gatewayHarness) connectedPhone(sims ...helloSIM) (*testPhone, helloAckFrame) {
	h.t.Helper()
	phone := h.connect(h.pair("Synthetic phone"))
	ack := phone.hello(helloOptions{SendingEnabled: true, SIMs: sims})
	return phone, ack
}

// offlineDevice pairs a device, registers its SIM inventory and disconnects,
// leaving a device that can queue sends.
func (h *gatewayHarness) offlineDevice(sims ...helloSIM) (PairingResult, string) {
	h.t.Helper()
	phone, ack := h.connectedPhone(sims...)
	if len(ack.SIMs) == 0 {
		h.t.Fatal("hello_ack carried no SIMs")
	}
	phone.disconnect()
	h.waitOnline(phone.pairing.DeviceID, false)
	return phone.pairing, ack.SIMs[0].SIMID
}

type sendOutcome struct {
	command SendCommand
	text    string
	err     error
}

// sendAsync runs a send_sms call whose result the test reads later, so the
// test goroutine stays free to act as the phone while the call waits.
func (h *gatewayHarness) sendAsync(args map[string]any) <-chan sendOutcome {
	done := make(chan sendOutcome, 1)
	go func() {
		result, err := h.session.CallTool(h.ctx, &mcp.CallToolParams{Name: "handsetbridge_send_sms", Arguments: args})
		outcome := sendOutcome{err: err}
		if err == nil && result.IsError {
			for _, content := range result.Content {
				if part, ok := content.(*mcp.TextContent); ok {
					outcome.text += part.Text
				}
			}
		} else if err == nil {
			raw, marshalErr := json.Marshal(result.StructuredContent)
			if marshalErr == nil {
				marshalErr = json.Unmarshal(raw, &outcome.command)
			}
			outcome.err = marshalErr
		}
		done <- outcome
	}()
	return done
}
