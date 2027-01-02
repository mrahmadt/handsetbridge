package gateway

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func (p *testPhone) contactSettings(enabled bool) {
	p.t.Helper()
	p.write(map[string]any{"v": 1, "type": "contacts.settings", "edits_enabled": enabled})
	p.barrier()
}

func (p *testPhone) contactEdit() contactEditFrame {
	p.t.Helper()
	var frame contactEditFrame
	p.expect("contact.edit", &frame)
	if frame.Version != 1 || frame.Type != "contact.edit" {
		p.t.Fatalf("malformed contact.edit %#v", frame)
	}
	return frame
}

func (p *testPhone) editResult(editID, state, contactKey, reason string) {
	p.t.Helper()
	p.write(contactEditResultFrame{
		Version: 1, Type: "contact.edit.result", EditID: editID, State: state, ContactKey: contactKey, Reason: reason,
	})
}

func (p *testPhone) expectEditAck(editID, state string) {
	p.t.Helper()
	var ack contactEditAckFrame
	p.expect("contact.edit.ack", &ack)
	if ack.Version != 1 || ack.EditID != editID || ack.State != state {
		p.t.Fatalf("got %#v, want an ack of %s for %s", ack, state, editID)
	}
}

func (p *testPhone) expectEditRejected(editID string) {
	p.t.Helper()
	var frame errorFrame
	p.expect("error", &frame)
	if frame.Code != "INVALID_REPORT" || frame.EditID != editID || frame.CommandID != "" {
		p.t.Fatalf("got %#v, want a non-fatal INVALID_REPORT for edit %s", frame, editID)
	}
}

// editsFixture is a connected phone sharing one contact, John Smyth, and an
// app allowed to edit contacts.
type editsFixture struct {
	contactsFixture
	writer apiTestClient
	john   ContactView
}

func newEditsFixture(t *testing.T) editsFixture {
	t.Helper()
	f := newContactsFixture(t)
	john := testContact("c1", "John Smyth", "mobile=+966561234567", "home=0500000000")
	john.GivenName, john.FamilyName = "John", "Smyth"
	john.Emails = []PhoneContactEmail{{Address: "Old@Example.com", Label: "work"}}
	f.phone.syncContacts("d1", john)
	return editsFixture{
		contactsFixture: f,
		writer:          f.h.apiClient(testUser, "Claude", "contacts", "contacts_write"),
		john:            f.search("john").Items[0],
	}
}

func TestContactEditRoundTrip(t *testing.T) {
	f := newEditsFixture(t)
	if f.ack.Features.ContactEdits == nil {
		t.Fatal("hello_ack does not advertise contact edits")
	}
	update := map[string]any{
		"contact_id": f.john.ContactID, "family_name": " Smith ", "job_title": "CTO", "nickname": "",
		"add_numbers":     []map[string]any{{"number": "+966 50 111 2222", "label": "Work"}},
		"remove_numbers":  []string{"050 000 0000"},
		"add_emails":      []map[string]any{{"address": "john@example.com"}},
		"remove_emails":   []string{"old@example.com"},
		"idempotency_key": "rename-1",
	}

	// Nothing is recorded until the phone says it allows edits.
	f.writer.reject("update_contact", update, 409, "CONTACT_EDITS_DISABLED")
	f.phone.contactSettings(false)
	f.writer.reject("update_contact", update, 409, "CONTACT_EDITS_DISABLED")
	if f.h.device(f.phone.pairing.DeviceID).ContactEditsEnabled {
		t.Fatal("list_devices reports edits enabled while the phone disallows them")
	}
	f.phone.contactSettings(true)
	if !f.h.device(f.phone.pairing.DeviceID).ContactEditsEnabled {
		t.Fatal("list_devices does not report edits enabled")
	}
	if n := queryInt(t, f.h.vault, `SELECT count(*) FROM vault.contact_edits`); n != 0 {
		t.Fatalf("refused requests recorded %d edits", n)
	}

	var edit ContactEdit
	f.writer.post("update_contact", update, &edit)
	// The nickname was already empty, so only real changes remain.
	wantSet := map[string]string{"family_name": "Smith", "job_title": "CTO"}
	if edit.State != "dispatched" || edit.Kind != "update" || edit.ContactID != f.john.ContactID ||
		edit.ContactName != "John Smyth" || edit.DeviceID != f.phone.pairing.DeviceID ||
		!maps.Equal(edit.Changes.Set, wantSet) ||
		!maps.Equal(edit.Changes.Previous, map[string]string{"family_name": "Smyth", "job_title": ""}) {
		t.Fatalf("unexpected edit %#v", edit)
	}

	frame := f.phone.contactEdit()
	if frame.EditID != edit.EditID || frame.Kind != "update" || frame.ClientName != "Claude" || frame.ContactKey != "c1" ||
		!maps.Equal(frame.Set, wantSet) || !maps.Equal(frame.Base, map[string]string{"family_name": "Smyth", "job_title": ""}) ||
		!reflect.DeepEqual(frame.AddNumbers, []PhoneContactNumber{{Number: "+966 50 111 2222", Label: "work"}}) ||
		!reflect.DeepEqual(frame.RemoveNumbers, []string{"0500000000"}) ||
		!reflect.DeepEqual(frame.AddEmails, []PhoneContactEmail{{Address: "john@example.com", Label: "other"}}) ||
		!reflect.DeepEqual(frame.RemoveEmails, []string{"Old@Example.com"}) {
		t.Fatalf("unexpected contact.edit frame %#v", frame)
	}
	if until := time.Until(frame.ExpiresAt); until < time.Minute || until > contactEditWindow {
		t.Fatalf("edit expires in %s, want about two minutes", until)
	}

	// A retry returns the same edit (and re-sends it); reusing the key for
	// another change conflicts.
	var again ContactEdit
	f.writer.post("update_contact", update, &again)
	if again.EditID != edit.EditID {
		t.Fatalf("idempotent retry created edit %s", again.EditID)
	}
	if f.phone.contactEdit().EditID != edit.EditID {
		t.Fatal("retry re-sent another edit")
	}
	changed := maps.Clone(update)
	changed["job_title"] = "CEO"
	f.writer.reject("update_contact", changed, 409, "IDEMPOTENCY_CONFLICT")

	f.phone.editResult(edit.EditID, "applied", "c1", "")
	f.phone.expectEditAck(edit.EditID, "applied")
	f.writer.post("get_contact_edit", map[string]any{"edit_id": edit.EditID}, &edit)
	if edit.State != "applied" || edit.CompletedAt == nil || edit.ContactID != f.john.ContactID {
		t.Fatalf("applied result not recorded: %#v", edit)
	}

	// A repeated result is acknowledged again; a different one, or one for an
	// unknown edit, is refused without closing the connection.
	f.phone.editResult(edit.EditID, "applied", "c1", "")
	f.phone.expectEditAck(edit.EditID, "applied")
	f.phone.editResult(edit.EditID, "failed", "", "conflict: changed on the phone")
	f.phone.expectEditRejected(edit.EditID)
	unknown := "00000000-0000-4000-8000-00000000e0e0"
	f.phone.editResult(unknown, "failed", "", "not_found")
	f.phone.expectEditRejected(unknown)
	f.phone.barrier()

	// Other keys cannot see the edit; keys without the write grant cannot edit.
	other := f.h.apiClient(testUser, "Other", "contacts", "contacts_write")
	other.reject("get_contact_edit", map[string]any{"edit_id": edit.EditID}, 404, "NOT_FOUND")
	f.api.reject("update_contact", update, 403, "CONTACTS_WRITE_GRANT_REQUIRED")
	expectCode(t, f.client.tool("handsetbridge_update_contact", update, nil), "contacts_write grant required")
}

func TestContactEditGrantRequiresContacts(t *testing.T) {
	h := newHarness(t)
	record, _ := testKey(t, testUser, "writer", []string{"contacts_write"}, nil)
	if err := h.vault.StoreAPIKey(h.ctx, record); err == nil {
		t.Fatal("contacts_write was accepted without contacts")
	}
	record, _ = testKey(t, testUser, "writer", []string{"contacts", "contacts_write"}, nil)
	if err := h.vault.StoreAPIKey(h.ctx, record); err != nil {
		t.Fatalf("contacts with contacts_write rejected: %v", err)
	}
}

func TestContactUpdateIsCheckedAgainstTheSharedCopy(t *testing.T) {
	f := newEditsFixture(t)
	f.phone.contactSettings(true)
	id := f.john.ContactID
	numbers := func(n int) []map[string]any {
		out := []map[string]any{}
		for i := range n {
			out = append(out, map[string]any{"number": fmt.Sprintf("+155501%02d", i)})
		}
		return out
	}
	for _, input := range []map[string]any{
		{"contact_id": id},
		{"contact_id": id, "given_name": "John", "add_numbers": []map[string]any{{"number": "0561234567"}}},
		{"contact_id": id, "remove_numbers": []string{"+15550199"}},
		{"contact_id": id, "given_name": "", "family_name": ""},
		{"contact_id": id, "remove_numbers": []string{"0561234567", "0500000000"}, "remove_emails": []string{"old@example.com"}},
		{"contact_id": id, "add_numbers": numbers(11)},
		{"contact_id": id, "add_numbers": []map[string]any{{"number": "12"}}},
		{"contact_id": id, "add_emails": []map[string]any{{"address": "not an email"}}},
		{"contact_id": id, "add_numbers": []map[string]any{{"number": "+15550100"}}, "remove_numbers": []string{"+1 555 0100"}},
		{"contact_id": id, "add_numbers": []map[string]any{{"number": "+15550100"}, {"number": "+1-555-0100"}}},
		{"contact_id": id, "job_title": "CTO", "wait_ms": 20000},
		{"contact_id": "nope", "job_title": "CTO"},
	} {
		f.writer.reject("update_contact", input, 400, "INVALID_ARGUMENT")
	}
	f.writer.reject("update_contact", map[string]any{"contact_id": "ct_" + strings.Repeat("0", 32), "job_title": "CTO"},
		404, "CONTACT_NOT_FOUND")
	// Removing the last number is fine while an email remains.
	var edit ContactEdit
	f.writer.post("update_contact", map[string]any{"contact_id": id, "remove_numbers": []string{"+966561234567", "0500000000"}}, &edit)
	if frame := f.phone.contactEdit(); !reflect.DeepEqual(frame.RemoveNumbers, []string{"+966561234567", "0500000000"}) {
		t.Fatalf("unexpected removals %#v", frame.RemoveNumbers)
	}
	// Twenty numbers is the most a contact can hold.
	big := testContact("c2", "Big Family")
	for i := range 15 {
		big.Numbers = append(big.Numbers, PhoneContactNumber{Number: fmt.Sprintf("+447000000%02d", i), Label: "other"})
	}
	john := testContact("c1", "John Smyth", "mobile=+966561234567", "home=0500000000")
	john.Emails = []PhoneContactEmail{{Address: "Old@Example.com", Label: "work"}}
	f.phone.syncContacts("d2", john, big)
	bigID := f.search("big").Items[0].ContactID
	f.writer.reject("update_contact", map[string]any{"contact_id": bigID, "add_numbers": numbers(6)}, 400, "INVALID_ARGUMENT")
	f.writer.post("update_contact", map[string]any{"contact_id": bigID, "add_numbers": numbers(5)}, &edit)
	if frame := f.phone.contactEdit(); len(frame.AddNumbers) != 5 {
		t.Fatalf("unexpected additions %#v", frame.AddNumbers)
	}
	if n := queryInt(t, f.h.vault, `SELECT count(*) FROM vault.contact_edits`); n != 2 {
		t.Fatalf("invalid requests recorded edits: %d", n)
	}
}

func TestCreateContactRefusesDuplicateNamesUnlessAllowed(t *testing.T) {
	f := newEditsFixture(t)
	f.phone.contactSettings(true)
	device := f.phone.pairing.DeviceID
	create := map[string]any{
		"device_id": device, "given_name": "John", "family_name": "SMYTH",
		"numbers": []map[string]any{{"number": "+15550123"}}, "emails": []map[string]any{{"address": "js@example.com", "label": "home"}},
	}
	f.writer.reject("create_contact", create, 409, "CONTACT_EXISTS")
	if text := f.writer.viaMCP().tool("handsetbridge_create_contact", create, nil); !strings.Contains(text, f.john.ContactID) {
		t.Fatalf("CONTACT_EXISTS does not list the existing contact: %s", text)
	}
	for _, input := range []map[string]any{
		{"device_id": device, "job_title": "CTO", "numbers": []map[string]any{{"number": "+15550123"}}},
		{"device_id": device, "given_name": "Jane"},
		{"device_id": "unknown-phone", "given_name": "Jane", "numbers": []map[string]any{{"number": "+15550123"}}},
	} {
		if input["device_id"] == device {
			f.writer.reject("create_contact", input, 400, "INVALID_ARGUMENT")
		} else {
			f.writer.reject("create_contact", input, 404, "NOT_FOUND")
		}
	}

	create["allow_duplicate_name"] = true
	var edit ContactEdit
	f.writer.post("create_contact", create, &edit)
	frame := f.phone.contactEdit()
	if edit.Kind != "create" || edit.ContactID != "" || edit.ContactName != "John SMYTH" ||
		frame.Kind != "create" || frame.ContactKey != "" || frame.Base != nil || frame.RemoveNumbers != nil ||
		!maps.Equal(frame.Set, map[string]string{"given_name": "John", "family_name": "SMYTH"}) ||
		!reflect.DeepEqual(frame.AddNumbers, []PhoneContactNumber{{Number: "+15550123", Label: "mobile"}}) ||
		!reflect.DeepEqual(frame.AddEmails, []PhoneContactEmail{{Address: "js@example.com", Label: "home"}}) {
		t.Fatalf("unexpected create %#v / %#v", edit, frame)
	}
	f.phone.editResult(edit.EditID, "applied", "c99", "")
	f.phone.expectEditAck(edit.EditID, "applied")
	f.writer.post("get_contact_edit", map[string]any{"edit_id": edit.EditID}, &edit)
	if edit.ContactID != contactIDForKey(testUser, device, "c99") {
		t.Fatalf("the new contact's ID is %q", edit.ContactID)
	}
}

func TestPendingContactEditsAreResentAfterReconnect(t *testing.T) {
	f := newEditsFixture(t)
	f.phone.contactSettings(true)
	var edit ContactEdit
	f.writer.post("update_contact", map[string]any{"contact_id": f.john.ContactID, "job_title": "CTO"}, &edit)
	f.phone.contactEdit()
	f.phone.disconnect()
	f.h.waitOnline(f.phone.pairing.DeviceID, false)
	f.writer.reject("update_contact", map[string]any{"contact_id": f.john.ContactID, "job_title": "CEO"}, 409, "DEVICE_OFFLINE")

	phone := f.h.connect(f.phone.pairing)
	phone.hello(helloOptions{SendingEnabled: true, SIMs: []helloSIM{simKey(0)}})
	// Nothing is sent until the phone shows it understands edits, then every
	// edit without a result is, even though edits are now off.
	phone.expectSilence(100 * time.Millisecond)
	phone.write(map[string]any{"v": 1, "type": "contacts.settings", "edits_enabled": false})
	if phone.contactEdit().EditID != edit.EditID {
		t.Fatal("the pending edit was not re-sent")
	}
	phone.contactSettings(true)
	phone.editResult(edit.EditID, "failed", "", "edits_disabled: Allow contact edits was off")
	phone.expectEditAck(edit.EditID, "failed")
	f.writer.post("get_contact_edit", map[string]any{"edit_id": edit.EditID}, &edit)
	if edit.State != "failed" || !strings.HasPrefix(edit.Reason, "edits_disabled") {
		t.Fatalf("failure not recorded: %#v", edit)
	}

	// outcome-unknown may later be settled, but never changed once settled.
	f.writer.post("update_contact", map[string]any{"contact_id": f.john.ContactID, "job_title": "CEO"}, &edit)
	phone.contactEdit()
	phone.editResult(edit.EditID, "outcome-unknown", "", "restart_after_attempt")
	phone.expectEditAck(edit.EditID, "outcome-unknown")
	phone.editResult(edit.EditID, "applied", "c1", "")
	phone.expectEditAck(edit.EditID, "applied")
	phone.editResult(edit.EditID, "outcome-unknown", "", "restart_after_attempt")
	phone.expectEditRejected(edit.EditID)
}

func TestRevokingAPhoneSettlesItsPendingEdits(t *testing.T) {
	f := newEditsFixture(t)
	f.phone.contactSettings(true)
	var edit ContactEdit
	f.writer.post("update_contact", map[string]any{"contact_id": f.john.ContactID, "job_title": "CTO"}, &edit)
	if err := f.h.vault.RevokeDevice(f.h.ctx, testUser, f.phone.pairing.DeviceID); err != nil {
		t.Fatal(err)
	}
	f.writer.post("get_contact_edit", map[string]any{"edit_id": edit.EditID}, &edit)
	if edit.State != "outcome-unknown" || edit.CompletedAt == nil {
		t.Fatalf("revocation left the edit %#v", edit)
	}
}

func TestContactEditsFollowScopeAndBudget(t *testing.T) {
	f := newEditsFixture(t)
	f.phone.contactSettings(true)
	record, token := testKey(t, testUser, "scoped", []string{"contacts", "contacts_write"}, nil)
	record.Scope = []AccessTarget{{DeviceID: "another-phone"}}
	if err := f.h.vault.StoreAPIKey(f.h.ctx, record); err != nil {
		t.Fatal(err)
	}
	scoped := apiTestClient{f.h, token, record.KeyID}
	scoped.reject("update_contact", map[string]any{"contact_id": f.john.ContactID, "job_title": "CTO"}, 404, "CONTACT_NOT_FOUND")
	scoped.reject("create_contact", map[string]any{
		"device_id": f.phone.pairing.DeviceID, "given_name": "Jane", "numbers": []map[string]any{{"number": "+15550123"}},
	}, 404, "NOT_FOUND")

	for i := range defaultMaxContactEditsPerHour {
		if _, err := f.h.vault.conn.ExecContext(f.h.ctx, `INSERT INTO vault.contact_edits
			(edit_id, user_id, client_id, device_id, client_name, kind, contact_id, contact_key, contact_name,
			request_json, intent_hash, state, reason, created_at, created_unix, expires_at)
			VALUES(?, ?, 'old', ?, 'old', 'update', '', '', '', '{}', x'00', 'applied', '', ?, ?, ?)`,
			fmt.Sprintf("00000000-0000-4000-8000-%012d", 900000+i),
			testUser, f.phone.pairing.DeviceID, time.Now().UTC().Format(time.RFC3339Nano), time.Now().Unix(),
			time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			t.Fatal(err)
		}
	}
	f.writer.reject("update_contact", map[string]any{"contact_id": f.john.ContactID, "job_title": "CTO"}, 429, "RATE_LIMITED")

	f.h.vault.mu.Lock()
	audit, err := listContactEditsLocked(f.h.ctx, f.h.vault.conn, testUser)
	f.h.vault.mu.Unlock()
	if err != nil || len(audit) != defaultMaxContactEditsPerHour || audit[0].App != "old" {
		t.Fatalf("audit list: %v %d", err, len(audit))
	}
}

func TestContactEditFramesAreStrict(t *testing.T) {
	for _, data := range []string{
		`{"v":1,"type":"contacts.settings"}`,
		`{"v":1,"type":"contacts.settings","edits_enabled":true,"extra":1}`,
		`{"v":1,"type":"contact.edit.result","edit_id":"00000000-0000-4000-8000-000000000001","state":"applied","contact_key":"","reason":""}`,
		`{"v":1,"type":"contact.edit.result","edit_id":"00000000-0000-4000-8000-000000000001","state":"failed","contact_key":"c1","reason":"x"}`,
		`{"v":1,"type":"contact.edit.result","edit_id":"00000000-0000-4000-8000-000000000001","state":"dispatched","contact_key":"","reason":""}`,
		`{"v":1,"type":"contact.edit.result","edit_id":"not-a-uuid","state":"failed","contact_key":"","reason":"x"}`,
		`{"v":1,"type":"contact.edit.result","edit_id":"00000000-0000-4000-8000-000000000001","state":"failed","contact_key":"","reason":"` +
			strings.Repeat("x", 201) + `"}`,
	} {
		if _, err := parsePhoneFrame([]byte(data)); err == nil {
			t.Errorf("accepted %s", data)
		}
	}
	for _, data := range []string{
		`{"v":1,"type":"contacts.settings","edits_enabled":false}`,
		`{"v":1,"type":"contact.edit.result","edit_id":"00000000-0000-4000-8000-000000000001","state":"applied","contact_key":"c1","reason":""}`,
		`{"v":1,"type":"contact.edit.result","edit_id":"00000000-0000-4000-8000-000000000001","state":"expired"}`,
	} {
		if _, err := parsePhoneFrame([]byte(data)); err != nil {
			t.Errorf("rejected %s", data)
		}
	}
	f := newEditsFixture(t)
	f.phone.write(map[string]any{"v": 1, "type": "contacts.settings", "edits_enabled": "yes"})
	f.phone.expectFatal("INVALID_FRAME")
	if !slices.Contains(apiKeyGrants, "contacts_write") {
		t.Fatal("contacts_write is not a known grant")
	}
}
