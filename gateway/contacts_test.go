package gateway

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestPhoneNumberMatching(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"+971 56 123 4567", "0561234567", true},
		{"+971561234567", "00971561234567", true},
		{"+15551234567", "(555) 123-4567", true},
		{"+15551234567", "(555) 123-4568", false},
		{"+971561234567", "+971561234568", false},
		{"0561234567", "561234567", true},
		{"+15551234567", "1234567", true},
		{"12345", "12345", true},
		{"+1234567890", "67890", false},
		{"٠٥٦١٢٣٤٥٦٧", "0561234567", true},
	} {
		a, okA := parsePhoneNumber(tc.a)
		b, okB := parsePhoneNumber(tc.b)
		if !okA || !okB || numbersMatch(a, b) != tc.want || numbersMatch(b, a) != tc.want {
			t.Errorf("%q vs %q: parsed %v/%v, want match=%v", tc.a, tc.b, okA, okB, tc.want)
		}
	}
	for _, address := range []string{"ACME", "Bank-Alert", "", "+12", "0", "555;ext=1"} {
		if key, ok := parsePhoneNumber(address); ok {
			t.Errorf("%q parsed as a dialable number: %#v", address, key)
		}
	}
}

func testContact(key, name string, numbers ...string) PhoneContact {
	contact := PhoneContact{ContactKey: key, DisplayName: name, Numbers: []PhoneContactNumber{}, Emails: []PhoneContactEmail{}}
	for _, number := range numbers {
		label, value, _ := strings.Cut(number, "=")
		contact.Numbers = append(contact.Numbers, PhoneContactNumber{Number: value, Label: label})
	}
	return contact
}

var contactSnapshotCounter int

// syncContacts sends a one-chunk snapshot and returns the gateway's ack.
func (p *testPhone) syncContacts(digest string, contacts ...PhoneContact) contactsAckFrame {
	p.t.Helper()
	if contacts == nil {
		contacts = []PhoneContact{}
	}
	contactSnapshotCounter++
	id := fmt.Sprintf("00000000-0000-4000-8000-%012d", contactSnapshotCounter)
	p.write(contactsSnapshotFrame{
		Version: 1, Type: "contacts.snapshot", SnapshotID: id, Chunk: 0, Final: true, Digest: digest, Contacts: contacts,
	})
	var ack contactsAckFrame
	p.expect("contacts.ack", &ack)
	if ack.Version != 1 || ack.SnapshotID != id {
		p.t.Fatalf("unexpected contacts ack %#v", ack)
	}
	return ack
}

type contactsFixture struct {
	h      *gatewayHarness
	phone  *testPhone
	ack    helloAckFrame
	client *gatewayHarness
	api    apiTestClient
}

func newContactsFixture(t *testing.T) contactsFixture {
	t.Helper()
	h := newHarness(t)
	phone, ack := h.connectedPhone(simKey(0))
	api := h.apiClient(testUser, "contacts", "metadata", "bodies", "send", "contacts")
	return contactsFixture{h: h, phone: phone, ack: ack, client: api.viaMCP(), api: api}
}

func (f contactsFixture) search(query string) ContactPage {
	f.h.t.Helper()
	var page ContactPage
	f.client.mustTool("handsetbridge_search_contacts", map[string]any{"query": query}, &page)
	return page
}

func names(page ContactPage) []string {
	out := []string{}
	for _, item := range page.Items {
		out = append(out, item.DisplayName)
	}
	return out
}

func TestContactSnapshotReplacesAndClears(t *testing.T) {
	f := newContactsFixture(t)
	if f.ack.Features.Contacts == nil || f.ack.Features.Contacts.Digest != "" {
		t.Fatalf("a gateway without contacts must still advertise the feature: %#v", f.ack.Features)
	}

	// A snapshot may span chunks; nothing is visible until the final one.
	first := testContact("c1", "Zed Last", "mobile=+15550001")
	second := testContact("c2", "John Smith", "mobile=+971561234567", "home=+97145550100")
	second.Emails = []PhoneContactEmail{{Address: "john@example.com", Label: "work"}}
	second.Organization = "Acme"
	id := "00000000-0000-4000-8000-0000000000aa"
	f.phone.write(contactsSnapshotFrame{Version: 1, Type: "contacts.snapshot", SnapshotID: id, Chunk: 0, Contacts: []PhoneContact{first}})
	if page := f.search(""); len(page.Items) != 0 {
		t.Fatalf("a partial snapshot became visible: %v", names(page))
	}
	f.phone.write(contactsSnapshotFrame{
		Version: 1, Type: "contacts.snapshot", SnapshotID: id, Chunk: 1, Final: true, Digest: "digest-one",
		Contacts: []PhoneContact{second},
	})
	var ack contactsAckFrame
	f.phone.expect("contacts.ack", &ack)
	if ack.SnapshotID != id || ack.Digest != "digest-one" || ack.Count != 2 {
		t.Fatalf("unexpected ack %#v", ack)
	}

	page := f.search("")
	if got := names(page); len(got) != 2 || got[0] != "John Smith" || got[1] != "Zed Last" {
		t.Fatalf("contacts are not listed by name: %v", got)
	}
	if len(page.Sync) != 1 || page.Sync[0].ContactCount != 2 || page.Sync[0].DeviceID != f.phone.pairing.DeviceID {
		t.Fatalf("sync status missing: %#v", page.Sync)
	}
	john := page.Items[0]
	if len(john.Numbers) != 2 || john.Numbers[1].Label != "home" || john.Emails[0].Address != "john@example.com" ||
		john.Organization != "Acme" || !contactIDPattern.MatchString(john.ContactID) {
		t.Fatalf("contact details were not stored: %#v", john)
	}

	// The next connection is told the digest it last committed.
	f.phone.disconnect()
	f.h.waitOnline(f.phone.pairing.DeviceID, false)
	again := f.h.connect(f.phone.pairing)
	if ack := again.hello(helloOptions{SendingEnabled: true, SIMs: []helloSIM{simKey(0)}}); ack.Features.Contacts == nil ||
		ack.Features.Contacts.Digest != "digest-one" {
		t.Fatalf("hello_ack lost the contacts digest: %#v", ack.Features)
	}

	// A new snapshot replaces everything, and the contact keeps its ID.
	renamed := testContact("c2", "John Smith-Jones", "mobile=+971561234567")
	if ack := again.syncContacts("digest-two", renamed); ack.Count != 1 || ack.Digest != "digest-two" {
		t.Fatalf("unexpected ack %#v", ack)
	}
	if page := f.search(""); len(page.Items) != 1 || page.Items[0].ContactID != john.ContactID ||
		len(page.Items[0].Numbers) != 1 || page.Items[0].Emails == nil {
		t.Fatalf("replacement kept stale data: %#v", page.Items)
	}

	if ack := again.syncContacts(""); ack.Count != 0 || ack.Digest != "" {
		t.Fatalf("unexpected clearing ack %#v", ack)
	}
	if page := f.search(""); len(page.Items) != 0 || len(page.Sync) != 0 {
		t.Fatalf("clearing left contacts behind: %#v", page)
	}
	if left := queryInt(t, f.h.vault, `SELECT (SELECT count(*) FROM vault.contacts) +
		(SELECT count(*) FROM vault.contact_numbers) + (SELECT count(*) FROM vault.contact_emails)`); left != 0 {
		t.Fatalf("clearing left %d rows", left)
	}
}

func TestContactSnapshotRejectsInvalidFrames(t *testing.T) {
	valid := func() contactsSnapshotFrame {
		return contactsSnapshotFrame{
			Version: 1, Type: "contacts.snapshot", SnapshotID: "00000000-0000-4000-8000-0000000000bb",
			Final: true, Digest: "d", Contacts: []PhoneContact{testContact("c1", "John", "mobile=+15550001")},
		}
	}
	for name, mutate := range map[string]func(*contactsSnapshotFrame){
		"chunk skips ahead":   func(f *contactsSnapshotFrame) { f.Chunk = 1 },
		"bad snapshot id":     func(f *contactsSnapshotFrame) { f.SnapshotID = "nope" },
		"missing digest":      func(f *contactsSnapshotFrame) { f.Digest = "" },
		"digest on non-final": func(f *contactsSnapshotFrame) { f.Final = false },
		"duplicate keys": func(f *contactsSnapshotFrame) {
			f.Contacts = append(f.Contacts, testContact("c1", "Other", "mobile=+15550002"))
		},
		"blank name":   func(f *contactsSnapshotFrame) { f.Contacts[0].DisplayName = "  " },
		"no numbers":   func(f *contactsSnapshotFrame) { f.Contacts[0].Numbers = nil },
		"bad key":      func(f *contactsSnapshotFrame) { f.Contacts[0].ContactKey = "has space" },
		"control char": func(f *contactsSnapshotFrame) { f.Contacts[0].DisplayName = "John\nSmith" },
		"long name":    func(f *contactsSnapshotFrame) { f.Contacts[0].DisplayName = strings.Repeat("x", 257) },
		"too many nums": func(f *contactsSnapshotFrame) {
			f.Contacts[0].Numbers = nil
			for i := 0; i < 21; i++ {
				f.Contacts[0].Numbers = append(f.Contacts[0].Numbers, PhoneContactNumber{Number: fmt.Sprintf("+1555%04d", i)})
			}
		},
		"blank number": func(f *contactsSnapshotFrame) { f.Contacts[0].Numbers[0].Number = "" },
		"long digest":  func(f *contactsSnapshotFrame) { f.Digest = strings.Repeat("a", 65) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newContactsFixture(t)
			frame := valid()
			mutate(&frame)
			f.phone.write(frame)
			f.phone.expectFatal("INVALID_FRAME")
			if page := f.search(""); len(page.Items) != 0 {
				t.Fatalf("a rejected snapshot stored contacts: %v", names(page))
			}
		})
	}

	t.Run("unknown field", func(t *testing.T) {
		f := newContactsFixture(t)
		f.phone.writeRaw(websocket.MessageText, []byte(`{"v":1,"type":"contacts.snapshot","snapshot_id":"00000000-0000-4000-8000-0000000000cc",`+
			`"chunk":0,"final":true,"digest":"d","notes":"x","contacts":[]}`))
		f.phone.expectFatal("INVALID_FRAME")
	})
	t.Run("a chunk of another snapshot", func(t *testing.T) {
		f := newContactsFixture(t)
		first := valid()
		first.Final, first.Digest = false, ""
		f.phone.write(first)
		second := valid()
		second.SnapshotID = "00000000-0000-4000-8000-0000000000dd"
		second.Chunk = 1
		f.phone.write(second)
		f.phone.expectFatal("INVALID_FRAME")
	})
}

func TestContactGrantGatesEveryContactFeature(t *testing.T) {
	f := newContactsFixture(t)
	f.phone.syncContacts("d", testContact("c1", "John Smith", "mobile=+15550101"))
	john := f.search("john").Items[0]

	plain := f.h.apiClient(testUser, "plain", "metadata", "bodies", "send")
	plain.reject("search_contacts", map[string]any{}, 403, "CONTACTS_GRANT_REQUIRED")
	plain.reject("get_contact", map[string]any{"contact_id": john.ContactID}, 403, "CONTACTS_GRANT_REQUIRED")
	args := sendArgs(f.phone.pairing.DeviceID, f.ack.SIMs[0].SIMID, "hi", map[string]any{"contact": "John Smith"})
	delete(args, "recipient")
	plain.reject("send_sms", args, 403, "CONTACTS_GRANT_REQUIRED")

	frame := f.phone.upsertFrame("from john")
	frame.Message.AddressOriginal = "+15550101"
	f.phone.write(frame)
	f.phone.awaitAck(1)
	var withGrant, without MessagePage
	f.api.post("search_messages", map[string]any{"query": "john"}, &withGrant)
	plain.post("search_messages", map[string]any{"query": "john"}, &without)
	if len(withGrant.Items) != 1 || withGrant.Items[0].ContactName != "John Smith" || withGrant.Items[0].ContactID != john.ContactID {
		t.Fatalf("contacts grant did not name the sender: %#v", withGrant.Items)
	}
	if len(without.Items) != 1 || without.Items[0].ContactName != "" || without.Items[0].ContactID != "" {
		t.Fatalf("a key without the contacts grant saw a contact name: %#v", without.Items)
	}
}

func TestContactNamesOnMessagesAndConversations(t *testing.T) {
	f := newContactsFixture(t)
	sim := f.ack.SIMs[0].SIMID
	f.phone.syncContacts("d",
		testContact("c1", "John Smith", "mobile=0561234567"),
		testContact("c2", "Sara Office", "work=+971 4 555 0100"),
		testContact("c3", "Twin One", "mobile=+15550777"),
		testContact("c4", "Twin Two", "home=+1 555 0777"),
		testContact("c5", "Short Code", "other=12345"),
	)
	send := func(address, body string) {
		frame := f.phone.upsertFrame(body)
		frame.Message.AddressOriginal, frame.Message.SIMID = address, sim
		f.phone.write(frame)
		f.phone.awaitAck(f.phone.seq)
	}
	send("+971561234567", "from john")
	send("+97145550100", "from sara")
	send("+15550777", "from twins")
	send("12345", "from short code")
	send("ACME", "from alphanumeric")
	send("+971500000000", "from stranger")

	want := map[string]string{
		"+971561234567": "John Smith", "+97145550100": "Sara Office", "12345": "Short Code",
		"+15550777": "", "ACME": "", "+971500000000": "",
	}
	var page MessagePage
	f.client.mustTool("handsetbridge_search_messages", map[string]any{"query": "from"}, &page)
	if len(page.Items) != len(want) {
		t.Fatalf("got %d messages", len(page.Items))
	}
	for _, item := range page.Items {
		if item.ContactName != want[item.AddressOriginal] {
			t.Errorf("%s: contact_name %q, want %q", item.AddressOriginal, item.ContactName, want[item.AddressOriginal])
		}
	}

	var conversations ConversationPage
	f.client.mustTool("handsetbridge_list_conversations", map[string]any{"device_id": f.phone.pairing.DeviceID, "sim_id": sim}, &conversations)
	named := 0
	for _, conversation := range conversations.Items {
		message := conversation.LatestMessage
		if message.ContactName != want[message.AddressOriginal] {
			t.Errorf("conversation %s: contact_name %q", message.AddressOriginal, message.ContactName)
		}
		if message.ContactName != "" {
			named++
		}
	}
	if named != 3 {
		t.Fatalf("expected three named conversations, got %d", named)
	}
	var read MessagePage
	f.client.mustTool("handsetbridge_read_messages", map[string]any{"conversation_id": page.Items[0].ConversationID}, &read)
	if len(read.Items) == 0 || read.Items[0].ContactName != want[read.Items[0].AddressOriginal] {
		t.Fatalf("read_messages did not carry names: %#v", read.Items)
	}
}

func TestSearchContactsMatchesNamesEmailsAndNumbersWithPaging(t *testing.T) {
	f := newContactsFixture(t)
	john := testContact("c1", "John Smith", "mobile=0561234567")
	john.Emails = []PhoneContactEmail{{Address: "jsmith@example.com"}}
	john.Organization = "Acme Trading"
	f.phone.syncContacts("d", john,
		testContact("c2", "Johnny 100%", "mobile=+15550002"),
		testContact("c3", "Mary Jones", "mobile=+15550003"),
		testContact("c4", "Adam West", "mobile=+15550004"),
	)
	for query, want := range map[string][]string{
		"john":                 {"John Smith", "Johnny 100%"},
		"SMITH john":           {"John Smith"},
		"acme":                 {"John Smith"},
		"jsmith@example":       {"John Smith"},
		"+971 56 123 4567":     {"John Smith"},
		"056 123":              {"John Smith"},
		"100%":                 {"Johnny 100%"},
		"%":                    {"Johnny 100%"},
		"nobody at all":        {},
		"":                     {"Adam West", "John Smith", "Johnny 100%", "Mary Jones"},
		"  ADAM\u00a0west  ":   {"Adam West"},
		"+15550003":            {"Mary Jones"},
		"\\":                   {},
		"john'; DROP TABLE x;": {},
	} {
		if got := names(f.search(query)); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("query %q: got %v, want %v", query, got, want)
		}
	}

	var first, second ContactPage
	f.client.mustTool("handsetbridge_search_contacts", map[string]any{"limit": 3}, &first)
	if len(first.Items) != 3 || first.NextCursor == nil {
		t.Fatalf("first page: %v next=%v", names(first), first.NextCursor)
	}
	f.client.mustTool("handsetbridge_search_contacts", map[string]any{"limit": 3, "cursor": *first.NextCursor}, &second)
	if got := names(second); len(got) != 1 || got[0] != "Mary Jones" || second.NextCursor != nil {
		t.Fatalf("second page: %v", got)
	}
	expectCode(t, f.client.tool("handsetbridge_search_contacts", map[string]any{"limit": 101}, nil), "INVALID_ARGUMENT")
	expectCode(t, f.client.tool("handsetbridge_search_contacts", map[string]any{"query": "x", "cursor": *first.NextCursor}, nil), "INVALID_ARGUMENT")

	var details ContactView
	f.client.mustTool("handsetbridge_get_contact", map[string]any{"contact_id": first.Items[1].ContactID}, &details)
	if details.DisplayName != "John Smith" || details.Organization != "Acme Trading" || len(details.Emails) != 1 {
		t.Fatalf("get_contact returned %#v", details)
	}
	expectCode(t, f.client.tool("handsetbridge_get_contact", map[string]any{"contact_id": "ct_" + strings.Repeat("0", 32)}, nil), "CONTACT_NOT_FOUND")
	expectCode(t, f.client.tool("handsetbridge_get_contact", map[string]any{"contact_id": "nope"}, nil), "INVALID_ARGUMENT")
}

func TestSendByContactNameIsStrict(t *testing.T) {
	f := newContactsFixture(t)
	jane := testContact("c2", "Jane Doe", "home=+15550201", "work=+1 555 0202")
	nick := testContact("c6", "Nick Nolan", "mobile=+15550501")
	nick.Nickname = "Nicky"
	f.phone.syncContacts("d",
		testContact("c1", "John Smith", "mobile=+15550101"),
		jane,
		testContact("c3", "Alex Kim", "mobile=+15550301"),
		testContact("c4", "alex  kim", "mobile=+15550302"),
		testContact("c5", "Mia Park", "home=+15550401", "mobile=+15550402"),
		nick,
	)
	device, sim := f.phone.pairing.DeviceID, f.ack.SIMs[0].SIMID
	send := func(extra map[string]any) (SendCommand, string) {
		args := sendArgs(device, sim, "hello there", extra)
		if _, ok := extra["recipient"]; !ok {
			delete(args, "recipient")
		}
		var command SendCommand
		text := f.client.tool("handsetbridge_send_sms", args, &command)
		return command, text
	}

	command, text := send(map[string]any{"contact": "john SMITH"})
	if text != "" {
		t.Fatalf("send by name failed: %s", text)
	}
	frame := f.phone.command()
	if frame.Recipient != "+15550101" || frame.CommandID != command.CommandID {
		t.Fatalf("the phone was told to text %q", frame.Recipient)
	}
	if command.Contact == nil || command.Contact.DisplayName != "John Smith" || command.Contact.Number != "+15550101" ||
		command.Contact.Label != "mobile" {
		t.Fatalf("result does not name who was texted: %#v", command.Contact)
	}

	// A nickname, and a contact_id, are exact selectors too.
	if _, text := send(map[string]any{"contact": "nicky"}); text != "" {
		t.Fatalf("nickname send failed: %s", text)
	}
	if got := f.phone.command().Recipient; got != "+15550501" {
		t.Fatalf("nickname texted %q", got)
	}

	// Mobile is the tie-break between several numbers; nothing else is.
	if _, text := send(map[string]any{"contact": "Mia Park"}); text != "" {
		t.Fatalf("mobile tie-break failed: %s", text)
	}
	if got := f.phone.command().Recipient; got != "+15550402" {
		t.Fatalf("texted %q, want the mobile number", got)
	}
	_, text = send(map[string]any{"contact": "Jane Doe"})
	expectCode(t, text, "AMBIGUOUS_NUMBER")
	if !strings.Contains(text, "home +15550201") || !strings.Contains(text, "work +1 555 0202") {
		t.Fatalf("the error should list the numbers to choose from: %s", text)
	}
	for _, selector := range []string{"work", "+1 555 0202", "15550202", "Work"} {
		if _, text := send(map[string]any{"contact": "Jane Doe", "contact_number": selector}); text != "" {
			t.Fatalf("contact_number %q failed: %s", selector, text)
		}
		if got := f.phone.command().Recipient; got != "+1 555 0202" {
			t.Fatalf("contact_number %q texted %q", selector, got)
		}
	}
	_, text = send(map[string]any{"contact": "Jane Doe", "contact_number": "+15559999"})
	expectCode(t, text, "INVALID_ARGUMENT")

	// A shared name is never resolved by guessing.
	_, text = send(map[string]any{"contact": "Alex Kim"})
	expectCode(t, text, "AMBIGUOUS_CONTACT")
	alex := f.search("alex").Items
	for _, item := range alex {
		if !strings.Contains(text, item.ContactID) {
			t.Fatalf("ambiguity error omits candidate %s: %s", item.ContactID, text)
		}
	}
	if _, text := send(map[string]any{"contact": alex[1].ContactID}); text != "" {
		t.Fatalf("contact_id send failed: %s", text)
	}
	if got := f.phone.command().Recipient; got != alex[1].Numbers[0].Number {
		t.Fatalf("contact_id texted %q", got)
	}

	_, text = send(map[string]any{"contact": "Jon Smith"})
	expectCode(t, text, "CONTACT_NOT_FOUND")
	_, text = send(map[string]any{"contact": "Smith"})
	expectCode(t, text, "CONTACT_NOT_FOUND")
	if !strings.Contains(text, "John Smith") {
		t.Fatalf("not-found error should suggest similar contacts: %s", text)
	}

	for name, extra := range map[string]map[string]any{
		"recipient and contact": {"contact": "John Smith", "recipient": "+15550999"},
		"number without name":   {"contact_number": "mobile", "recipient": "+15550999"},
		"neither":               {},
		"blank contact":         {"contact": "   "},
	} {
		if _, text := send(extra); !strings.HasPrefix(text, "INVALID_ARGUMENT") {
			t.Errorf("%s: got %q", name, text)
		}
	}
	f.phone.expectSilence(200 * time.Millisecond)

	f.api.reject("send_sms", map[string]any{
		"device_id": device, "sim_id": sim, "text": "x", "allow_queue": false, "contact": "Alex Kim",
	}, 409, "AMBIGUOUS_CONTACT")
	f.api.reject("send_sms", map[string]any{
		"device_id": device, "sim_id": sim, "text": "x", "allow_queue": false, "contact": "Nobody",
	}, 404, "CONTACT_NOT_FOUND")
	f.api.reject("send_sms", map[string]any{
		"device_id": device, "sim_id": sim, "text": "x", "allow_queue": false, "contact": "Jane Doe",
	}, 409, "AMBIGUOUS_NUMBER")
}

func TestSendToANumberNamesTheContactOnlyWhenExactlyOneMatches(t *testing.T) {
	f := newContactsFixture(t)
	f.phone.syncContacts("d", testContact("c1", "John Smith", "mobile=0555010101"))
	args := sendArgs(f.phone.pairing.DeviceID, f.ack.SIMs[0].SIMID, "hi", map[string]any{"recipient": "+971555010102"})
	var command SendCommand
	f.client.mustTool("handsetbridge_send_sms", args, &command)
	if command.Contact != nil {
		t.Fatalf("a non-matching number was labelled: %#v", command.Contact)
	}
	f.phone.command()

	args["recipient"] = "+971555010101"
	f.client.mustTool("handsetbridge_send_sms", args, &command)
	if command.Contact == nil || command.Contact.DisplayName != "John Smith" || command.Contact.Number != "+971555010101" {
		t.Fatalf("a plain recipient should still be labelled when exactly one contact matches: %#v", command.Contact)
	}
	if got := f.phone.command().Recipient; got != "+971555010101" {
		t.Fatalf("recipient was rewritten to %q", got)
	}
}

func TestSendByContactNeedsSharedContacts(t *testing.T) {
	f := newContactsFixture(t)
	args := sendArgs(f.phone.pairing.DeviceID, f.ack.SIMs[0].SIMID, "hi", map[string]any{"contact": "John"})
	delete(args, "recipient")
	text := f.client.tool("handsetbridge_send_sms", args, nil)
	expectCode(t, text, "CONTACT_NOT_FOUND")
	if !strings.Contains(text, "Share contacts") {
		t.Fatalf("the error should tell the user how to fix it: %s", text)
	}
}

func TestContactsFollowKeyScopeAndDeviceRevocation(t *testing.T) {
	f := newContactsFixture(t)
	f.phone.syncContacts("d", testContact("c1", "John Smith", "mobile=+15550101"))
	john := f.search("john").Items[0]

	record, token := testKey(t, testUser, "scoped", []string{"contacts", "send"}, nil)
	record.Scope = []AccessTarget{{DeviceID: "another-phone"}}
	if err := f.h.vault.StoreAPIKey(f.h.ctx, record); err != nil {
		t.Fatal(err)
	}
	scoped := apiTestClient{f.h, token, record.KeyID}
	var page ContactPage
	scoped.post("search_contacts", map[string]any{}, &page)
	if len(page.Items) != 0 || len(page.Sync) != 0 {
		t.Fatalf("a key scoped to another phone saw contacts: %#v", page)
	}
	scoped.reject("get_contact", map[string]any{"contact_id": john.ContactID}, 404, "CONTACT_NOT_FOUND")
	scoped.reject("send_sms", map[string]any{
		"device_id": f.phone.pairing.DeviceID, "sim_id": f.ack.SIMs[0].SIMID, "text": "x",
		"allow_queue": false, "contact": "John Smith",
	}, 404, "NOT_FOUND")

	// A SIM-level grant on the phone covers its contacts.
	record, token = testKey(t, testUser, "one-sim", []string{"contacts"}, nil)
	record.Scope = []AccessTarget{{DeviceID: f.phone.pairing.DeviceID, SIMID: f.ack.SIMs[0].SIMID}}
	if err := f.h.vault.StoreAPIKey(f.h.ctx, record); err != nil {
		t.Fatal(err)
	}
	apiTestClient{f.h, token, record.KeyID}.post("search_contacts", map[string]any{}, &page)
	if len(page.Items) != 1 {
		t.Fatalf("a SIM-scoped key should see its phone's contacts: %#v", page)
	}

	if err := f.h.vault.RevokeDevice(f.h.ctx, testUser, f.phone.pairing.DeviceID); err != nil {
		t.Fatal(err)
	}
	if left := queryInt(t, f.h.vault, `SELECT (SELECT count(*) FROM vault.contacts) +
		(SELECT count(*) FROM vault.contact_numbers) + (SELECT count(*) FROM vault.contact_syncs)`); left != 0 {
		t.Fatalf("revoking the phone left %d contact rows", left)
	}
}

// The exact byte layout the Android app's FrameCodec emits.
func TestGatewayAcceptsTheAndroidSnapshotLayout(t *testing.T) {
	data := `{"v":1,"type":"contacts.snapshot","snapshot_id":"00000000-0000-4000-8000-0000000000ff","chunk":0,"final":true,` +
		`"digest":"` + strings.Repeat("ab", 32) + `","contacts":[{"contact_key":"c7","display_name":"علي أحمد","given_name":"",` +
		`"family_name":"","nickname":"","organization":"","job_title":"","numbers":[{"number":"0561234567","label":"mobile"}],` +
		`"emails":[]}]}`
	parsed, err := parsePhoneFrame([]byte(data))
	if frame, ok := parsed.(contactsSnapshotFrame); err != nil || !ok || len(frame.Contacts) != 1 {
		t.Fatalf("Android layout rejected: %v %#v", err, parsed)
	}
	if _, err := parsePhoneFrame([]byte(strings.Replace(data, `"digest"`, `"digest":"","x"`, 1))); err == nil {
		t.Fatal("malformed frame accepted")
	}
}

func TestContactGrantIsValidated(t *testing.T) {
	h := newHarness(t)
	record, _ := testKey(t, testUser, "contacts-only", []string{"contacts"}, nil)
	if err := h.vault.StoreAPIKey(h.ctx, record); err != nil {
		t.Fatalf("contacts is a valid grant: %v", err)
	}
	record, _ = testKey(t, testUser, "unknown", []string{"contact"}, nil)
	if err := h.vault.StoreAPIKey(h.ctx, record); err == nil {
		t.Fatal("an unknown grant was accepted")
	}
}
