package gateway

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

const (
	maxPhoneFrameBytes = 256 << 10
	maxUpsertBatch     = 100
	closeReplaced      = websocket.StatusCode(4001)
)

// phoneSession is the persistence surface the live phone connection needs.
type phoneSession interface {
	processHello(context.Context, DevicePrincipal, helloFrame) (helloResult, error)
	ingestFrames(context.Context, DevicePrincipal, []PhoneFrame) (int64, error)
	completeSync(context.Context, DevicePrincipal, time.Time) error
	replaceContacts(context.Context, DevicePrincipal, string, []PhoneContact) error
	recordReceived(context.Context, DevicePrincipal, string) error
	recordDeliveryReportDetailed(context.Context, DevicePrincipal, string, string, deliveryReport, reportDetails) (SendCommand, error)
	backlog(context.Context, DevicePrincipal) (deviceBacklog, error)
	claimQueued(context.Context, DevicePrincipal, string, *string) (commandDelivery, error)
	redeliverUnconfirmed(context.Context, DevicePrincipal, string) (commandDelivery, error)
	contactEditFrames(context.Context, DevicePrincipal, string) ([]contactEditFrame, error)
	recordContactEditResult(context.Context, DevicePrincipal, contactEditResultFrame) (string, error)
}

type hubConfig struct {
	seen               func(context.Context, DevicePrincipal) error
	maxSendsPerHour    int
	logger             *slog.Logger
	baseCtx            context.Context
	pingInterval       time.Duration
	pongTimeout        time.Duration
	revocationInterval time.Duration
	writeTimeout       time.Duration
	helloTimeout       time.Duration
}

func defaultHubConfig() hubConfig {
	return hubConfig{
		maxSendsPerHour:    defaultMaxSendsPerHour,
		logger:             slog.New(slog.DiscardHandler),
		pingInterval:       30 * time.Second,
		pongTimeout:        15 * time.Second,
		revocationInterval: 10 * time.Second,
		writeTimeout:       5 * time.Second,
		helloTimeout:       15 * time.Second,
	}
}

type phoneKey struct{ userID, deviceID string }

// deviceSlot serializes everything that decides whether a command frame is
// written for one device: the hello backlog, immediate dispatch, cancels and
// connection replacement. conn is guarded by phoneHub.mu.
type deviceSlot struct {
	dispatchMu sync.Mutex
	conn       *phoneConn
}

// phoneHub tracks the single live connection per device and routes dispatch
// and cancel requests to it.
type phoneHub struct {
	repo  phoneSession
	creds DeviceCredentialRepository
	cfg   hubConfig
	mu    sync.Mutex
	slots map[phoneKey]*deviceSlot
}

func newPhoneHub(repo PhoneRepository, cfg hubConfig) *phoneHub {
	return &phoneHub{repo: repo, creds: repo, cfg: cfg, slots: make(map[phoneKey]*deviceSlot)}
}

func (h *phoneHub) slot(key phoneKey) *deviceSlot {
	h.mu.Lock()
	defer h.mu.Unlock()
	slot := h.slots[key]
	if slot == nil {
		slot = &deviceSlot{}
		h.slots[key] = slot
	}
	return slot
}

func (h *phoneHub) existingSlot(key phoneKey) *deviceSlot {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.slots[key]
}

func (h *phoneHub) current(slot *deviceSlot) *phoneConn {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slot.conn
}

// online reports whether the device has a registered live socket. A nil hub
// has no phones.
func (h *phoneHub) online(userID, deviceID string) bool {
	if h == nil {
		return false
	}
	slot := h.existingSlot(phoneKey{userID, deviceID})
	return slot != nil && h.current(slot) != nil
}

// register installs c as the device's connection and closes its predecessor.
// The caller holds slot.dispatchMu.
func (h *phoneHub) register(c *phoneConn) {
	h.mu.Lock()
	previous := c.slot.conn
	c.slot.conn = c
	h.mu.Unlock()
	if previous != nil {
		h.cfg.logger.Info("phone connection replaced", "device_id", c.principal.DeviceID)
		go previous.terminate(closeReplaced, "replaced")
	}
}

func (h *phoneHub) unregister(c *phoneConn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if c.slot.conn == c {
		c.slot.conn = nil
	}
}

// dispatch hands a freshly created queued command to the device's live
// connection, if it has one that is ready and allowed to send.
func (h *phoneHub) dispatch(ctx context.Context, userID, deviceID, commandID string) {
	if h == nil {
		return
	}
	slot := h.existingSlot(phoneKey{userID, deviceID})
	if slot == nil {
		return
	}
	slot.dispatchMu.Lock()
	defer slot.dispatchMu.Unlock()
	c := h.current(slot)
	if c == nil || !c.ready || !c.sendingEnabled {
		return
	}
	c.dispatchQueued(ctx, commandID)
}

// cancel forwards a recorded cancellation request to the phone that holds the
// command. Whether the phone honours it is its decision.
func (h *phoneHub) cancel(userID, deviceID, commandID string) {
	if h == nil {
		return
	}
	slot := h.existingSlot(phoneKey{userID, deviceID})
	if slot == nil {
		return
	}
	slot.dispatchMu.Lock()
	defer slot.dispatchMu.Unlock()
	c := h.current(slot)
	if c == nil || !c.ready {
		return
	}
	_ = c.write(cancelFrame{Version: 1, Type: "command.cancel", CommandID: commandID})
}

// contactEditState reports whether the device is connected and, if so,
// whether the phone currently allows contact edits.
func (h *phoneHub) contactEditState(userID, deviceID string) (online, enabled bool) {
	if h == nil {
		return false, false
	}
	slot := h.existingSlot(phoneKey{userID, deviceID})
	if slot == nil {
		return false, false
	}
	c := h.current(slot)
	return c != nil, c != nil && c.contactEditsEnabled.Load()
}

// dispatchContactEdit writes a recorded edit to the device's connection once
// the phone has shown, with contacts.settings, that it understands edits. An
// edit that is not written now is re-sent after the phone's next
// contacts.settings.
func (h *phoneHub) dispatchContactEdit(ctx context.Context, userID, deviceID, editID string) {
	if h == nil {
		return
	}
	slot := h.existingSlot(phoneKey{userID, deviceID})
	if slot == nil {
		return
	}
	slot.dispatchMu.Lock()
	defer slot.dispatchMu.Unlock()
	c := h.current(slot)
	if c == nil || !c.ready || !c.editSettingsSeen {
		return
	}
	frames, err := h.repo.contactEditFrames(ctx, c.principal, editID)
	if err != nil {
		c.log.Error("contact edit dispatch failed", "device_id", deviceID, "edit_id", editID)
		return
	}
	for _, frame := range frames {
		if c.write(frame) != nil {
			return
		}
		c.log.Info("contact edit dispatched", "device_id", deviceID, "edit_id", editID)
	}
}

// serve owns one phone WebSocket from upgrade to close.
func (h *phoneHub) serve(w http.ResponseWriter, r *http.Request, principal DevicePrincipal) {
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		return
	}
	defer ws.CloseNow()
	ws.SetReadLimit(maxPhoneFrameBytes)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	c := &phoneConn{
		hub: h, slot: h.slot(phoneKey{principal.UserID, principal.DeviceID}), principal: principal,
		ws: ws, ctx: ctx, cancel: cancel, log: h.cfg.logger,
	}
	frames := make(chan inbound, maxUpsertBatch+28)
	go c.readLoop(frames)
	go c.pingLoop()
	if h.cfg.baseCtx != nil {
		go func() {
			select {
			case <-h.cfg.baseCtx.Done():
				c.terminate(websocket.StatusGoingAway, "server shutting down")
			case <-ctx.Done():
			}
		}()
	}
	if c.handshake(frames) {
		c.run(frames)
	}
	h.unregister(c)
	if spec := c.exit.Load(); spec != nil {
		c.terminate(spec.status, spec.reason)
	} else {
		c.terminate(websocket.StatusNormalClosure, "")
	}
	c.log.Info("phone disconnected", "device_id", principal.DeviceID)
}

type closeSpec struct {
	status websocket.StatusCode
	reason string
}

// drop closes the connection asynchronously with the given status unless a
// close was already decided.
func (c *phoneConn) drop(status websocket.StatusCode, reason string) {
	c.exit.CompareAndSwap(nil, &closeSpec{status, reason})
	go c.terminate(status, reason)
}

type phoneConn struct {
	hub       *phoneHub
	slot      *deviceSlot
	principal DevicePrincipal
	ws        *websocket.Conn
	ctx       context.Context
	cancel    context.CancelFunc
	log       *slog.Logger

	writeMu   sync.Mutex
	closeOnce sync.Once
	// exit is the close status chosen by whoever first decided to drop the
	// connection, so the owning goroutine's final terminate cannot replace it
	// with a normal close.
	exit atomic.Pointer[closeSpec]

	// Guarded by slot.dispatchMu.
	ready            bool
	sendingEnabled   bool
	editSettingsSeen bool

	// contactEditsEnabled is read without locks so listings never wait on a
	// busy connection. Only contacts.settings, after the handshake, sets it.
	contactEditsEnabled atomic.Bool

	// Touched only by the connection's own goroutine.
	streamID string
	ackSeq   int64
	contacts *contactStage
}

// contactStage buffers the chunks of one contacts.snapshot until its final
// chunk arrives; a dropped connection discards it.
type contactStage struct {
	snapshotID string
	next       int
	keys       map[string]struct{}
	contacts   []PhoneContact
}

// terminate performs the close handshake once and stops the connection. The
// device stops counting as online immediately: a phone that is being dropped
// must not receive commands while its close handshake drags on. Callers other
// than the connection's own goroutine run it with go; the goroutine that owns
// the connection calls it last and so also waits for any close already in
// flight.
func (c *phoneConn) terminate(status websocket.StatusCode, reason string) {
	c.closeOnce.Do(func() {
		c.hub.unregister(c)
		_ = c.ws.Close(status, reason)
		c.cancel()
	})
}

func (c *phoneConn) write(frame any) error {
	data, err := marshalFrame(frame)
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	ctx, cancel := context.WithTimeout(c.ctx, c.hub.cfg.writeTimeout)
	defer cancel()
	if err := c.ws.Write(ctx, websocket.MessageText, data); err != nil {
		c.log.Info("phone write failed", "device_id", c.principal.DeviceID)
		c.drop(websocket.StatusInternalError, "write failed")
		return err
	}
	return nil
}

// fatal sends a protocol error and closes the socket with 1008.
func (c *phoneConn) fatal(code, message string) {
	_ = c.write(errorFrame{Version: 1, Type: "error", Code: code, Message: message})
	c.log.Info("phone connection closed on protocol error", "device_id", c.principal.DeviceID, "code", code)
	c.drop(websocket.StatusPolicyViolation, code)
}

// failure maps a storage or validation error to the right wire behaviour and
// reports whether the connection may continue.
func (c *phoneConn) failure(err error) bool {
	switch {
	case err == nil:
		return true
	case errors.Is(err, errStreamMismatch):
		c.fatal("STREAM_MISMATCH", "stream_id does not match the paired stream")
	case errors.Is(err, errSequenceGap):
		c.fatal("SEQUENCE_GAP", "message sequence is not contiguous")
	case errors.Is(err, errInvalidFrame):
		c.fatal("INVALID_FRAME", "frame rejected")
	case errors.Is(err, errDeviceRevoked):
		c.fatal("DEVICE_REVOKED", "device credential revoked")
	default:
		c.log.Error("phone storage failure", "device_id", c.principal.DeviceID)
		c.drop(websocket.StatusInternalError, "storage unavailable")
	}
	return false
}

func (c *phoneConn) stillAuthorized() bool {
	credential, found, err := c.hub.creds.LookupDeviceCredential(c.ctx, c.principal.DeviceID)
	if err != nil {
		c.log.Warn("revocation check failed", "device_id", c.principal.DeviceID)
		return true
	}
	if !found || credential.Revoked || credential.UserID != c.principal.UserID {
		c.fatal("DEVICE_REVOKED", "device credential revoked")
		return false
	}
	return true
}

func (c *phoneConn) pingLoop() {
	ticker := time.NewTicker(c.hub.cfg.pingInterval)
	defer ticker.Stop()
	for {
		select {
		case <-c.ctx.Done():
			return
		case <-ticker.C:
			ctx, cancel := context.WithTimeout(c.ctx, c.hub.cfg.pongTimeout)
			err := c.ws.Ping(ctx)
			cancel()
			if err != nil {
				if c.ctx.Err() == nil {
					c.log.Info("phone ping timeout", "device_id", c.principal.DeviceID)
					c.terminate(websocket.StatusGoingAway, "ping timeout")
				}
				return
			}
			c.noteSeen()
		}
	}
}

func (c *phoneConn) noteSeen() {
	if c.hub.cfg.seen != nil && c.hub.cfg.seen(c.ctx, c.principal) != nil && c.ctx.Err() == nil {
		c.log.Warn("could not save last seen time", "device_id", c.principal.DeviceID)
	}
}

type inbound struct {
	data   []byte
	binary bool
	err    error
}

func (c *phoneConn) readLoop(frames chan<- inbound) {
	defer close(frames)
	for {
		kind, data, err := c.ws.Read(c.ctx)
		in := inbound{data: data, binary: kind != websocket.MessageText, err: err}
		select {
		case frames <- in:
		case <-c.ctx.Done():
			return
		}
		if err != nil {
			return
		}
	}
}

// handshake processes the mandatory first frame, registers the connection and
// dispatches the device's backlog. It returns whether the main loop may run.
func (c *phoneConn) handshake(frames <-chan inbound) bool {
	timer := time.NewTimer(c.hub.cfg.helloTimeout)
	defer timer.Stop()
	var in inbound
	select {
	case got, ok := <-frames:
		if !ok {
			return false
		}
		in = got
	case <-timer.C:
		c.drop(websocket.StatusPolicyViolation, "hello timeout")
		return false
	case <-c.ctx.Done():
		return false
	}
	if in.err != nil {
		return false
	}
	if in.binary {
		c.fatal("INVALID_FRAME", "text frames required")
		return false
	}
	parsed, err := parsePhoneFrame(in.data)
	hello, isHello := parsed.(helloFrame)
	if err != nil || !isHello {
		c.fatal("INVALID_FRAME", "hello must be the first frame")
		return false
	}

	c.slot.dispatchMu.Lock()
	defer c.slot.dispatchMu.Unlock()
	result, err := c.hub.repo.processHello(c.ctx, c.principal, hello)
	if !c.failure(err) {
		return false
	}
	c.streamID, c.ackSeq, c.sendingEnabled = hello.StreamID, result.Ack, hello.SendingEnabled
	c.hub.register(c)
	c.noteSeen()
	err = c.write(helloAckFrame{
		Version: 1, Type: "hello_ack", StreamID: hello.StreamID, Ack: result.Ack,
		ServerTime: time.Now().UTC(), WindowStart: result.WindowStart, SIMs: result.SIMs,
		Limits: helloLimits{MaxSendsPerHour: c.hub.cfg.maxSendsPerHour},
		Features: helloAckFeatures{
			Contacts:     &contactsFeature{Digest: result.ContactsDigest},
			ContactEdits: &struct{}{},
		},
	})
	if err != nil {
		return false
	}
	c.log.Info("phone connected", "device_id", c.principal.DeviceID, "sending_enabled", hello.SendingEnabled)
	if !c.dispatchBacklog() {
		return false
	}
	c.ready = true
	return true
}

// dispatchBacklog sends everything the phone should act on after a hello.
// The caller holds slot.dispatchMu.
func (c *phoneConn) dispatchBacklog() bool {
	backlog, err := c.hub.repo.backlog(c.ctx, c.principal)
	if err != nil {
		return c.failure(err)
	}
	for _, id := range backlog.Unconfirmed {
		if c.sendingEnabled && !c.dispatchCommand(id, true) {
			return false
		}
	}
	for _, id := range backlog.Queued {
		if c.sendingEnabled && !c.dispatchCommand(id, false) {
			return false
		}
	}
	for _, id := range backlog.CancelPending {
		if c.write(cancelFrame{Version: 1, Type: "command.cancel", CommandID: id}) != nil {
			return false
		}
	}
	return true
}

func (c *phoneConn) dispatchQueued(ctx context.Context, commandID string) {
	c.dispatchCommandWith(ctx, commandID, false)
}

func (c *phoneConn) dispatchCommand(commandID string, redelivery bool) bool {
	return c.dispatchCommandWith(c.ctx, commandID, redelivery)
}

// dispatchCommandWith claims (or, for redelivery, re-tokens) a command and
// writes it. It returns false only when the connection can no longer be used.
// Commands that cannot be dispatched are skipped and stay as they are.
func (c *phoneConn) dispatchCommandWith(ctx context.Context, commandID string, redelivery bool) bool {
	var delivery commandDelivery
	var err error
	if redelivery {
		delivery, err = c.hub.repo.redeliverUnconfirmed(ctx, c.principal, commandID)
	} else {
		delivery, err = c.hub.repo.claimQueued(ctx, c.principal, commandID, nil)
	}
	switch {
	case err == nil:
	case errors.Is(err, errDeviceRevoked):
		c.fatal("DEVICE_REVOKED", "device credential revoked")
		return false
	case errors.Is(err, errCommandNotDispatchable), errors.Is(err, errDispatchNotAuthorized),
		errors.Is(err, errCommandNotFound):
		return true
	default:
		c.log.Error("dispatch claim failed", "device_id", c.principal.DeviceID, "command_id", commandID)
		return true
	}
	if c.write(commandFrame{
		Version: 1, Type: "command", CommandID: delivery.CommandID, DeliveryToken: delivery.Token,
		SIMID: delivery.SIMID, SIMKey: delivery.SIMKey, SIMEpoch: delivery.SIMEpoch,
		Recipient: delivery.Recipient, Text: delivery.Text, ExpiresAt: delivery.ExpiresAt,
	}) != nil {
		// The claim is committed; the command stays dispatched and is
		// redelivered after the next hello only if the phone never confirms it.
		return false
	}
	c.log.Info("command dispatched", "device_id", c.principal.DeviceID, "command_id", commandID,
		"redelivery", redelivery)
	if delivery.CancelRequested {
		return c.write(cancelFrame{Version: 1, Type: "command.cancel", CommandID: commandID}) == nil
	}
	return true
}

func (c *phoneConn) run(frames <-chan inbound) {
	revocation := time.NewTicker(c.hub.cfg.revocationInterval)
	defer revocation.Stop()
	lastCheck := time.Now()
	var pending *inbound
	for {
		var in inbound
		if pending != nil {
			in, pending = *pending, nil
		} else {
			select {
			case <-c.ctx.Done():
				return
			case <-revocation.C:
				if !c.stillAuthorized() {
					return
				}
				lastCheck = time.Now()
				continue
			case got, ok := <-frames:
				if !ok {
					return
				}
				in = got
			}
		}
		if in.err != nil {
			return
		}
		if time.Since(lastCheck) >= time.Second {
			if !c.stillAuthorized() {
				return
			}
			lastCheck = time.Now()
		}
		if in.binary {
			c.fatal("INVALID_FRAME", "text frames required")
			return
		}
		parsed, err := parsePhoneFrame(in.data)
		if err != nil {
			c.fatal("INVALID_FRAME", "frame rejected")
			return
		}
		switch frame := parsed.(type) {
		case PhoneFrame:
			batch := []PhoneFrame{frame}
		drain:
			for len(batch) < maxUpsertBatch {
				select {
				case next, ok := <-frames:
					if !ok {
						break drain
					}
					upsert, isUpsert := PhoneFrame{}, false
					if next.err == nil && !next.binary {
						if nextParsed, parseErr := parsePhoneFrame(next.data); parseErr == nil {
							upsert, isUpsert = nextParsed.(PhoneFrame)
						}
					}
					if !isUpsert {
						pending = &next
						break drain
					}
					batch = append(batch, upsert)
				default:
					break drain
				}
			}
			if !c.handleUpserts(batch) {
				return
			}
		case syncCompleteFrame:
			if !c.failure(c.hub.repo.completeSync(c.ctx, c.principal, frame.ScannedThrough)) {
				return
			}
		case commandReceivedFrame:
			if !c.failure(c.hub.repo.recordReceived(c.ctx, c.principal, frame.CommandID)) {
				return
			}
		case commandReportFrame:
			if !c.handleReport(frame) {
				return
			}
		case contactsSnapshotFrame:
			if !c.handleContacts(frame) {
				return
			}
		case contactsSettingsFrame:
			if !c.handleContactSettings(*frame.EditsEnabled) {
				return
			}
		case contactEditResultFrame:
			if !c.handleContactEditResult(frame) {
				return
			}
		default:
			c.fatal("INVALID_FRAME", "unexpected frame")
			return
		}
	}
}

func (c *phoneConn) handleUpserts(batch []PhoneFrame) bool {
	ack, err := c.hub.repo.ingestFrames(c.ctx, c.principal, batch)
	if err == nil || ack > c.ackSeq {
		c.ackSeq = max(c.ackSeq, ack)
		if c.write(ackFrame{Version: 1, Type: "ack", StreamID: c.streamID, Ack: ack}) != nil {
			return false
		}
	}
	return c.failure(err)
}

func (c *phoneConn) handleContacts(frame contactsSnapshotFrame) bool {
	if frame.Chunk == 0 {
		c.contacts = &contactStage{snapshotID: frame.SnapshotID, keys: make(map[string]struct{})}
	}
	stage := c.contacts
	if stage == nil || stage.snapshotID != frame.SnapshotID || frame.Chunk != stage.next {
		c.fatal("INVALID_FRAME", "contact snapshot chunks are out of order")
		return false
	}
	stage.next++
	for _, contact := range frame.Contacts {
		if _, duplicate := stage.keys[contact.ContactKey]; duplicate || len(stage.contacts) >= maxContactsPerSnapshot {
			c.fatal("INVALID_FRAME", "contact snapshot rejected")
			return false
		}
		stage.keys[contact.ContactKey] = struct{}{}
		stage.contacts = append(stage.contacts, contact)
	}
	if !frame.Final {
		return true
	}
	c.contacts = nil
	digest := frame.Digest
	if len(stage.contacts) == 0 {
		digest = ""
	} else if digest == "" {
		c.fatal("INVALID_FRAME", "contact snapshot digest is required")
		return false
	}
	if !c.failure(c.hub.repo.replaceContacts(c.ctx, c.principal, digest, stage.contacts)) {
		return false
	}
	c.log.Info("contacts synced", "device_id", c.principal.DeviceID, "count", len(stage.contacts))
	return c.write(contactsAckFrame{
		Version: 1, Type: "contacts.ack", SnapshotID: frame.SnapshotID, Digest: digest, Count: len(stage.contacts),
	}) == nil
}

// handleContactSettings records whether the phone allows edits. The first
// contacts.settings on a connection also re-sends every edit still awaiting a
// result, whatever the value, so the phone can report on each of them.
func (c *phoneConn) handleContactSettings(enabled bool) bool {
	c.slot.dispatchMu.Lock()
	defer c.slot.dispatchMu.Unlock()
	first := !c.editSettingsSeen
	c.editSettingsSeen = true
	c.contactEditsEnabled.Store(enabled)
	c.log.Info("contact edit settings", "device_id", c.principal.DeviceID, "edits_enabled", enabled)
	if !first {
		return true
	}
	frames, err := c.hub.repo.contactEditFrames(c.ctx, c.principal, "")
	if err != nil {
		return c.failure(err)
	}
	for _, frame := range frames {
		if c.write(frame) != nil {
			return false
		}
		c.log.Info("contact edit re-sent", "device_id", c.principal.DeviceID, "edit_id", frame.EditID)
	}
	return true
}

func (c *phoneConn) handleContactEditResult(frame contactEditResultFrame) bool {
	state, err := c.hub.repo.recordContactEditResult(c.ctx, c.principal, frame)
	switch {
	case err == nil:
		c.log.Info("contact edit result recorded", "device_id", c.principal.DeviceID,
			"edit_id", frame.EditID, "state", state)
		return c.write(contactEditAckFrame{
			Version: 1, Type: "contact.edit.ack", EditID: frame.EditID, State: state,
		}) == nil
	case errors.Is(err, errInvalidEditResult):
		c.log.Info("contact edit result rejected", "device_id", c.principal.DeviceID, "edit_id", frame.EditID)
		return c.write(errorFrame{
			Version: 1, Type: "error", Code: "INVALID_REPORT", Message: "contact edit result rejected",
			EditID: frame.EditID,
		}) == nil
	default:
		return c.failure(err)
	}
}

func (c *phoneConn) handleReport(frame commandReportFrame) bool {
	command, err := c.hub.repo.recordDeliveryReportDetailed(c.ctx, c.principal, frame.CommandID,
		frame.DeliveryToken, frame.Report, reportDetails{Reason: frame.Reason, Parts: frame.Parts})
	switch {
	case err == nil:
		c.log.Info("command report recorded", "device_id", c.principal.DeviceID,
			"command_id", frame.CommandID, "state", command.State)
		return c.write(commandAckFrame{
			Version: 1, Type: "command.ack", CommandID: frame.CommandID,
			EventID: frame.Report.EventID, State: command.State,
		}) == nil
	case errors.Is(err, errInvalidDeliveryReport), errors.Is(err, errIdempotencyConflict),
		errors.Is(err, errCommandNotFound), errors.Is(err, errCommandNotDispatchable):
		c.log.Info("command report rejected", "device_id", c.principal.DeviceID, "command_id", frame.CommandID)
		return c.write(errorFrame{
			Version: 1, Type: "error", Code: "INVALID_REPORT", Message: "report rejected",
			CommandID: frame.CommandID,
		}) == nil
	default:
		return c.failure(err)
	}
}
