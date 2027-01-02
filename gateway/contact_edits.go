package gateway

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
)

const (
	contactEditWindow             = 2 * time.Minute
	maxContactEditEntries         = 10
	defaultMaxContactEditsPerHour = 60
	maxContactEditReason          = 200
	maxContactEditClientName      = 64
	maxContactEditAudit           = 200
)

var (
	errContactEditsDisabled = errors.New("CONTACT_EDITS_DISABLED")
	errContactExists        = errors.New("CONTACT_EXISTS")
	errInvalidEditResult    = errors.New("invalid contact edit result")
)

// contactEditableFields are the fields an edit may set, with the snapshot
// length limits.
var contactEditableFields = []struct {
	name string
	max  int
}{{"given_name", 128}, {"family_name", 128}, {"nickname", 128}, {"organization", 256}, {"job_title", 128}}

// contactNameFields are the fields that can name a contact.
var contactNameFields = []string{"given_name", "family_name", "nickname", "organization"}

func editableFieldLimit(name string) int {
	for _, field := range contactEditableFields {
		if field.name == name {
			return field.max
		}
	}
	return 0
}

func contactField(contact ContactView, name string) string {
	switch name {
	case "given_name":
		return contact.GivenName
	case "family_name":
		return contact.FamilyName
	case "nickname":
		return contact.Nickname
	case "organization":
		return contact.Organization
	case "job_title":
		return contact.JobTitle
	}
	return ""
}

// contactEditPayload is the change an edit carries in its wire form. It is
// stored as the edit's request_json and embedded in contact.edit frames.
type contactEditPayload struct {
	Set           map[string]string    `json:"set,omitempty"`
	Base          map[string]string    `json:"base,omitempty"`
	AddNumbers    []PhoneContactNumber `json:"add_numbers,omitempty"`
	RemoveNumbers []string             `json:"remove_numbers,omitempty"`
	AddEmails     []PhoneContactEmail  `json:"add_emails,omitempty"`
	RemoveEmails  []string             `json:"remove_emails,omitempty"`
}

func (p contactEditPayload) empty() bool {
	return len(p.Set)+len(p.AddNumbers)+len(p.RemoveNumbers)+len(p.AddEmails)+len(p.RemoveEmails) == 0
}

type contactEditFrame struct {
	Version    int       `json:"v"`
	Type       string    `json:"type"`
	EditID     string    `json:"edit_id"`
	Kind       string    `json:"kind"`
	ClientName string    `json:"client_name"`
	ContactKey string    `json:"contact_key,omitempty"`
	ExpiresAt  time.Time `json:"expires_at"`
	contactEditPayload
}

type contactsSettingsFrame struct {
	Version      int    `json:"v"`
	Type         string `json:"type"`
	EditsEnabled *bool  `json:"edits_enabled"`
}

type contactEditResultFrame struct {
	Version    int    `json:"v"`
	Type       string `json:"type"`
	EditID     string `json:"edit_id"`
	State      string `json:"state"`
	ContactKey string `json:"contact_key"`
	Reason     string `json:"reason"`
}

type contactEditAckFrame struct {
	Version int    `json:"v"`
	Type    string `json:"type"`
	EditID  string `json:"edit_id"`
	State   string `json:"state"`
}

func (frame contactEditResultFrame) validate() error {
	if !uuidPattern.MatchString(frame.EditID) || !cleanText(frame.Reason, maxContactEditReason) {
		return errInvalidFrame
	}
	switch frame.State {
	case "applied":
		if !messageKeyPattern.MatchString(frame.ContactKey) {
			return errInvalidFrame
		}
	case "failed", "expired", "outcome-unknown":
		if frame.ContactKey != "" {
			return errInvalidFrame
		}
	default:
		return errInvalidFrame
	}
	return nil
}

// ContactEditChanges is what an edit changes. Previous holds, for each field
// in Set, the value the gateway's copy of the contact had when the edit was
// requested.
type ContactEditChanges struct {
	Set           map[string]string `json:"set,omitempty"`
	Previous      map[string]string `json:"previous,omitempty"`
	AddNumbers    []ContactNumber   `json:"add_numbers,omitempty"`
	RemoveNumbers []string          `json:"remove_numbers,omitempty"`
	AddEmails     []ContactEmail    `json:"add_emails,omitempty"`
	RemoveEmails  []string          `json:"remove_emails,omitempty"`
}

// ContactEdit is the durable state of one requested contact change.
type ContactEdit struct {
	EditID      string             `json:"edit_id"`
	DeviceID    string             `json:"device_id"`
	Kind        string             `json:"kind"`
	State       string             `json:"state"`
	ContactID   string             `json:"contact_id,omitempty"`
	ContactName string             `json:"contact_name"`
	Changes     ContactEditChanges `json:"changes"`
	Reason      string             `json:"reason,omitempty"`
	CreatedAt   time.Time          `json:"created_at"`
	ExpiresAt   time.Time          `json:"expires_at"`
	CompletedAt *time.Time         `json:"completed_at,omitempty"`
}

// ContactEditRequest asks a phone to change a shared contact (Kind "update",
// ContactID) or add one (Kind "create"). DeviceID is the phone: for an update,
// the one that shares the contact. DeviceOnline and EditsEnabled describe that
// phone's live connection and come from the hub.
type ContactEditRequest struct {
	UserID, ClientID           string
	Kind                       string
	ContactID                  string
	DeviceID                   string
	Set                        map[string]string
	AddNumbers                 []ContactNumber
	RemoveNumbers              []string
	AddEmails                  []ContactEmail
	RemoveEmails               []string
	AllowDuplicateName         bool
	IdempotencyKey             string
	DeviceOnline, EditsEnabled bool
	MaxPerHour                 int
}

type ContactEditRepository interface {
	CreateContactEdit(context.Context, ContactEditRequest) (ContactEdit, error)
	GetContactEdit(context.Context, string, string, string) (ContactEdit, error)
}

// contactEditIntent is a request after validation. Its JSON is the idempotency
// fingerprint.
type contactEditIntent struct {
	Kind               string               `json:"kind"`
	Target             string               `json:"target"`
	Set                map[string]string    `json:"set"`
	AddNumbers         []PhoneContactNumber `json:"add_numbers"`
	RemoveNumbers      []string             `json:"remove_numbers"`
	AddEmails          []PhoneContactEmail  `json:"add_emails"`
	RemoveEmails       []string             `json:"remove_emails"`
	AllowDuplicateName bool                 `json:"allow_duplicate_name"`
}

func editNumber(raw string) (string, bool) {
	value := strings.TrimSpace(raw)
	return value, cleanText(value, 64) && len(digitsOnly(value)) >= 3
}

func editEmail(raw string) (string, bool) {
	value := strings.TrimSpace(raw)
	local, domain, found := strings.Cut(value, "@")
	return value, found && local != "" && domain != "" && cleanText(value, 320) &&
		!strings.ContainsFunc(value, unicode.IsSpace)
}

func editLabel(raw, fallback string) (string, bool) {
	label := strings.TrimSpace(raw)
	if label == "" {
		return fallback, true
	}
	for _, standard := range []string{"mobile", "home", "work", "other"} {
		if strings.EqualFold(label, standard) {
			return standard, true
		}
	}
	return label, cleanText(label, 64)
}

// sameNumber compares numbers the way name lookups do; values that are not
// dialable numbers (such as short codes with symbols) must match exactly.
func sameNumber(a, b string) bool {
	keyA, okA := parsePhoneNumber(a)
	keyB, okB := parsePhoneNumber(b)
	if okA && okB {
		return numbersMatch(keyA, keyB)
	}
	return strings.TrimSpace(a) == strings.TrimSpace(b)
}

func sameEmail(a, b string) bool {
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

func invalidEdit(format string, args ...any) error {
	return codedError(errInvalidArgument, fmt.Sprintf(format, args...))
}

func (req ContactEditRequest) normalize() (contactEditIntent, error) {
	intent := contactEditIntent{Kind: req.Kind, Set: map[string]string{}, AllowDuplicateName: req.AllowDuplicateName}
	switch {
	case req.UserID == "" || req.ClientID == "":
		return intent, invalidEdit("missing principal")
	case req.DeviceID == "" || len(req.DeviceID) > 128:
		return intent, invalidEdit("device_id is required")
	case !validIdempotencyKey(req.IdempotencyKey):
		return intent, invalidEdit("idempotency_key is invalid")
	case max(len(req.AddNumbers), len(req.RemoveNumbers), len(req.AddEmails), len(req.RemoveEmails)) > maxContactEditEntries:
		return intent, invalidEdit("add or remove at most %d numbers and %d emails at once", maxContactEditEntries, maxContactEditEntries)
	}
	switch req.Kind {
	case "update":
		if !contactIDPattern.MatchString(req.ContactID) {
			return intent, invalidEdit("contact_id is invalid")
		}
		intent.Target = req.ContactID
	case "create":
		if req.ContactID != "" || len(req.RemoveNumbers)+len(req.RemoveEmails) > 0 {
			return intent, invalidEdit("a new contact has nothing to remove")
		}
		intent.Target = req.DeviceID
	default:
		return intent, invalidEdit("unknown edit kind")
	}
	for name, value := range req.Set {
		limit := editableFieldLimit(name)
		if limit == 0 {
			return intent, invalidEdit("%s cannot be edited", name)
		}
		value = strings.TrimSpace(value)
		if !cleanText(value, limit) {
			return intent, invalidEdit("%s must be at most %d characters without control characters", name, limit)
		}
		if value != "" || req.Kind == "update" {
			intent.Set[name] = value
		}
	}
	for _, number := range req.AddNumbers {
		value, ok := editNumber(number.Number)
		label, labelOK := editLabel(number.Label, "mobile")
		if !ok || !labelOK {
			return intent, invalidEdit("each number to add needs at least 3 digits, at most 64 characters, and a label of at most 64 characters")
		}
		if slices.ContainsFunc(intent.AddNumbers, func(n PhoneContactNumber) bool { return sameNumber(n.Number, value) }) {
			return intent, invalidEdit("%q is listed twice", value)
		}
		intent.AddNumbers = append(intent.AddNumbers, PhoneContactNumber{Number: value, Label: label})
	}
	for _, raw := range req.RemoveNumbers {
		value := strings.TrimSpace(raw)
		if value == "" || !cleanText(value, 64) {
			return intent, invalidEdit("each number to remove must be 1 to 64 characters")
		}
		if slices.ContainsFunc(intent.AddNumbers, func(n PhoneContactNumber) bool { return sameNumber(n.Number, value) }) {
			return intent, invalidEdit("%q is both added and removed", value)
		}
		if !slices.ContainsFunc(intent.RemoveNumbers, func(n string) bool { return sameNumber(n, value) }) {
			intent.RemoveNumbers = append(intent.RemoveNumbers, value)
		}
	}
	for _, email := range req.AddEmails {
		value, ok := editEmail(email.Address)
		label, labelOK := editLabel(email.Label, "other")
		if !ok || !labelOK {
			return intent, invalidEdit("each email to add needs an address with @ of at most 320 characters and a label of at most 64 characters")
		}
		if slices.ContainsFunc(intent.AddEmails, func(e PhoneContactEmail) bool { return sameEmail(e.Address, value) }) {
			return intent, invalidEdit("%q is listed twice", value)
		}
		intent.AddEmails = append(intent.AddEmails, PhoneContactEmail{Address: value, Label: label})
	}
	for _, raw := range req.RemoveEmails {
		value := strings.TrimSpace(raw)
		if value == "" || !cleanText(value, 320) {
			return intent, invalidEdit("each email to remove must be 1 to 320 characters")
		}
		if slices.ContainsFunc(intent.AddEmails, func(e PhoneContactEmail) bool { return sameEmail(e.Address, value) }) {
			return intent, invalidEdit("%q is both added and removed", value)
		}
		if !slices.ContainsFunc(intent.RemoveEmails, func(e string) bool { return sameEmail(e, value) }) {
			intent.RemoveEmails = append(intent.RemoveEmails, value)
		}
	}
	if req.Kind == "create" {
		if intent.Set["given_name"]+intent.Set["family_name"]+intent.Set["organization"] == "" {
			return intent, invalidEdit("a new contact needs a given_name, family_name or organization")
		}
		if len(intent.AddNumbers)+len(intent.AddEmails) == 0 {
			return intent, invalidEdit("a new contact needs at least one number or email")
		}
	} else if len(intent.Set)+len(intent.AddNumbers)+len(intent.RemoveNumbers)+
		len(intent.AddEmails)+len(intent.RemoveEmails) == 0 {
		return intent, invalidEdit("nothing to change")
	}
	return intent, nil
}

// planUpdate turns an update into the change the phone applies, checked
// against the gateway's copy of the contact. Values the contact already has
// are dropped, so the phone is never asked for a no-op.
func planUpdate(contact ContactView, intent contactEditIntent) (contactEditPayload, error) {
	var payload contactEditPayload
	after := make(map[string]string, len(contactEditableFields))
	for _, field := range contactEditableFields {
		after[field.name] = contactField(contact, field.name)
	}
	clearsName := false
	for _, field := range contactEditableFields {
		value, requested := intent.Set[field.name]
		if !requested || value == after[field.name] {
			continue
		}
		if payload.Set == nil {
			payload.Set, payload.Base = map[string]string{}, map[string]string{}
		}
		payload.Set[field.name], payload.Base[field.name] = value, after[field.name]
		after[field.name] = value
		clearsName = clearsName || value == "" && slices.Contains(contactNameFields, field.name)
	}
	if clearsName && after["given_name"]+after["family_name"]+after["nickname"]+after["organization"] == "" {
		return payload, invalidEdit("a contact needs a name; keep a given_name, family_name, nickname or organization")
	}

	numbers, removedNumber := len(contact.Numbers), make([]bool, len(contact.Numbers))
	for _, value := range intent.RemoveNumbers {
		first := ""
		for i, stored := range contact.Numbers {
			if !sameNumber(stored.Number, value) {
				continue
			}
			if first == "" {
				first = stored.Number
			}
			if !removedNumber[i] {
				removedNumber[i] = true
				numbers--
			}
		}
		if first == "" {
			return payload, invalidEdit("%q is not one of this contact's numbers (%s)", value, describeNumbers(contact.Numbers))
		}
		if !slices.Contains(payload.RemoveNumbers, first) {
			payload.RemoveNumbers = append(payload.RemoveNumbers, first)
		}
	}
	for _, number := range intent.AddNumbers {
		if !slices.ContainsFunc(contact.Numbers, func(n ContactNumber) bool { return sameNumber(n.Number, number.Number) }) {
			payload.AddNumbers = append(payload.AddNumbers, number)
			numbers++
		}
	}

	emails, removedEmail := len(contact.Emails), make([]bool, len(contact.Emails))
	for _, value := range intent.RemoveEmails {
		first := ""
		for i, stored := range contact.Emails {
			if !sameEmail(stored.Address, value) {
				continue
			}
			if first == "" {
				first = stored.Address
			}
			if !removedEmail[i] {
				removedEmail[i] = true
				emails--
			}
		}
		if first == "" {
			return payload, invalidEdit("%q is not one of this contact's emails", value)
		}
		if !slices.Contains(payload.RemoveEmails, first) {
			payload.RemoveEmails = append(payload.RemoveEmails, first)
		}
	}
	for _, email := range intent.AddEmails {
		if !slices.ContainsFunc(contact.Emails, func(e ContactEmail) bool { return sameEmail(e.Address, email.Address) }) {
			payload.AddEmails = append(payload.AddEmails, email)
			emails++
		}
	}

	switch {
	case numbers > maxContactChannels || emails > maxContactChannels:
		return payload, invalidEdit("a contact can have at most %d numbers and %d emails", maxContactChannels, maxContactChannels)
	case numbers+emails == 0:
		return payload, invalidEdit("a contact must keep at least one number or email")
	case payload.empty():
		return payload, invalidEdit("nothing to change: the contact already has these details")
	}
	return payload, nil
}

// newContactName is the display name Android derives for a new contact.
func newContactName(set map[string]string) string {
	if name := strings.TrimSpace(set["given_name"] + " " + set["family_name"]); name != "" {
		return name
	}
	if set["nickname"] != "" {
		return set["nickname"]
	}
	return set["organization"]
}

func editClientName(clientID string) string {
	name := []rune(strings.TrimSpace(clientID))
	if len(name) > maxContactEditClientName {
		name = name[:maxContactEditClientName]
	}
	return strings.TrimSpace(string(name))
}

// CreateContactEdit records an edit for a phone that is connected with edits
// enabled; the caller then hands it to the phone. Nothing is queued for a phone
// that cannot take the edit now.
func (v *Vault) CreateContactEdit(ctx context.Context, req ContactEditRequest) (ContactEdit, error) {
	intent, err := req.normalize()
	if err != nil {
		return ContactEdit{}, err
	}
	intentJSON, err := json.Marshal(intent)
	if err != nil {
		return ContactEdit{}, err
	}
	intentHash := sha256.Sum256(intentJSON)
	clientName := editClientName(req.ClientID)
	if clientName == "" || !cleanText(clientName, maxContactEditClientName) {
		return ContactEdit{}, invalidEdit("the app name cannot be shown on the phone")
	}
	editID, err := randomUUID()
	if err != nil {
		return ContactEdit{}, err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	tx, err := v.conn.BeginTx(ctx, nil)
	if err != nil {
		return ContactEdit{}, err
	}
	defer tx.Rollback()
	key, err := currentKey(ctx, tx, req.UserID, req.ClientID, "contacts", "contacts_write")
	if err != nil {
		return ContactEdit{}, err
	}
	if !accessScope(key.Scope).coversDevice(req.DeviceID) {
		if req.Kind == "update" {
			return ContactEdit{}, codedError(errContactNotFound, "no such contact")
		}
		return ContactEdit{}, codedError(errCommandNotFound, "device not found")
	}
	if req.IdempotencyKey != "" {
		var existingID string
		var existingHash []byte
		var existingKey sql.NullString
		err := tx.QueryRowContext(ctx, `SELECT edit_id, intent_hash, key_id FROM vault.contact_edits
			WHERE user_id=? AND client_id=? AND idempotency_key=?`,
			req.UserID, req.ClientID, req.IdempotencyKey).Scan(&existingID, &existingHash, &existingKey)
		if err == nil {
			if key.KeyID != "" && existingKey.Valid && existingKey.String != key.KeyID {
				return ContactEdit{}, errCommandNotFound
			}
			if !equalHash(existingHash, intentHash[:]) {
				return ContactEdit{}, codedError(errIdempotencyConflict, "the key was used with a different request")
			}
			return readContactEdit(ctx, tx, `edit_id=?`, existingID)
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return ContactEdit{}, err
		}
	}
	var known int
	err = tx.QueryRowContext(ctx, `SELECT 1 FROM vault.devices d WHERE d.user_id=? AND d.device_id=? AND `+
		deviceNotRevoked, req.UserID, req.DeviceID).Scan(&known)
	if errors.Is(err, sql.ErrNoRows) {
		return ContactEdit{}, codedError(errCommandNotFound, "device not found")
	}
	if err != nil {
		return ContactEdit{}, err
	}

	var payload contactEditPayload
	var contactID, contactKey, contactName string
	switch req.Kind {
	case "update":
		rows, err := queryContactRows(ctx, tx, req.UserID, `SELECT `+contactColumns+`
			FROM vault.contacts c WHERE c.user_id=? AND c.device_id=? AND c.contact_id=?`,
			[]any{req.UserID, req.DeviceID, req.ContactID})
		if err != nil {
			return ContactEdit{}, err
		}
		if len(rows) == 0 {
			return ContactEdit{}, codedError(errContactNotFound, "no such contact")
		}
		if err := tx.QueryRowContext(ctx, `SELECT contact_key FROM vault.contacts
			WHERE user_id=? AND device_id=? AND contact_id=?`, req.UserID, req.DeviceID, req.ContactID).
			Scan(&contactKey); err != nil {
			return ContactEdit{}, err
		}
		if payload, err = planUpdate(rows[0].view, intent); err != nil {
			return ContactEdit{}, err
		}
		contactID, contactName = req.ContactID, rows[0].view.DisplayName
	case "create":
		contactName = newContactName(intent.Set)
		if !intent.AllowDuplicateName {
			rows, err := queryContactRows(ctx, tx, req.UserID, `SELECT `+contactColumns+`
				FROM vault.contacts c WHERE c.user_id=? AND c.device_id=? AND c.name_key=?
				ORDER BY c.contact_id LIMIT ?`, []any{req.UserID, req.DeviceID, foldText(contactName), maxContactCandidates})
			if err != nil {
				return ContactEdit{}, err
			}
			if len(rows) > 0 {
				return ContactEdit{}, codedError(errContactExists, fmt.Sprintf(
					"this phone already has a contact named %q: %s. Change it with handsetbridge_update_contact, or retry with allow_duplicate_name=true to add another",
					contactName, describeContacts(rows)))
			}
		}
		payload = contactEditPayload{AddNumbers: intent.AddNumbers, AddEmails: intent.AddEmails}
		if len(intent.Set) > 0 {
			payload.Set = intent.Set
		}
	}

	if !req.DeviceOnline {
		return ContactEdit{}, codedError(errDeviceOffline, "the phone is not connected; contact edits are never queued")
	}
	if !req.EditsEnabled {
		return ContactEdit{}, codedError(errContactEditsDisabled,
			"contact edits are off on this phone; the user can turn on Allow contact edits in the HandsetBridge app")
	}
	now := time.Now().UTC()
	budget := req.MaxPerHour
	if budget < 1 {
		budget = defaultMaxContactEditsPerHour
	}
	var recent int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM vault.contact_edits
		WHERE user_id=? AND created_unix >= ?`, req.UserID, now.Add(-time.Hour).Unix()).Scan(&recent); err != nil {
		return ContactEdit{}, err
	}
	if recent >= budget {
		return ContactEdit{}, codedError(errRateLimited, fmt.Sprintf("hourly contact edit budget of %d reached", budget))
	}
	requestJSON, err := json.Marshal(payload)
	if err != nil {
		return ContactEdit{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO vault.contact_edits
		(edit_id, user_id, client_id, key_id, device_id, client_name, kind, contact_id, contact_key, contact_name,
		request_json, intent_hash, idempotency_key, state, reason, created_at, created_unix, expires_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'dispatched', '', ?, ?, ?)`,
		editID, req.UserID, req.ClientID, nullIfEmpty(key.KeyID), req.DeviceID, clientName, req.Kind,
		contactID, contactKey, contactName, string(requestJSON), intentHash[:], nullIfEmpty(req.IdempotencyKey),
		now.Format(time.RFC3339Nano), now.Unix(), now.Add(contactEditWindow).Format(time.RFC3339Nano)); err != nil {
		return ContactEdit{}, err
	}
	edit, err := readContactEdit(ctx, tx, `edit_id=?`, editID)
	if err != nil {
		return ContactEdit{}, err
	}
	return edit, tx.Commit()
}

const contactEditColumns = `edit_id, device_id, kind, state, contact_id, contact_name, request_json, reason,
	created_at, expires_at, completed_at, client_name, key_id`

type contactEditRecord struct {
	edit       ContactEdit
	clientName string
	keyID      sql.NullString
}

type scanner interface {
	Scan(...any) error
}

func scanContactEdit(row scanner) (contactEditRecord, error) {
	var record contactEditRecord
	edit := &record.edit
	var requestJSON, createdAt, expiresAt string
	var completedAt sql.NullString
	if err := row.Scan(&edit.EditID, &edit.DeviceID, &edit.Kind, &edit.State, &edit.ContactID, &edit.ContactName,
		&requestJSON, &edit.Reason, &createdAt, &expiresAt, &completedAt, &record.clientName, &record.keyID); err != nil {
		return record, err
	}
	var payload contactEditPayload
	if err := json.Unmarshal([]byte(requestJSON), &payload); err != nil {
		return record, err
	}
	edit.Changes = ContactEditChanges{
		Set: payload.Set, Previous: payload.Base, RemoveNumbers: payload.RemoveNumbers, RemoveEmails: payload.RemoveEmails,
	}
	for _, number := range payload.AddNumbers {
		edit.Changes.AddNumbers = append(edit.Changes.AddNumbers, ContactNumber(number))
	}
	for _, email := range payload.AddEmails {
		edit.Changes.AddEmails = append(edit.Changes.AddEmails, ContactEmail(email))
	}
	var err error
	if edit.CreatedAt, err = time.Parse(time.RFC3339Nano, createdAt); err != nil {
		return record, err
	}
	if edit.ExpiresAt, err = time.Parse(time.RFC3339Nano, expiresAt); err != nil {
		return record, err
	}
	if completedAt.Valid {
		at, err := time.Parse(time.RFC3339Nano, completedAt.String)
		if err != nil {
			return record, err
		}
		edit.CompletedAt = &at
	}
	return record, nil
}

func readContactEdit(ctx context.Context, q keyQueryer, where string, args ...any) (ContactEdit, error) {
	record, err := scanContactEdit(q.QueryRowContext(ctx, `SELECT `+contactEditColumns+
		` FROM vault.contact_edits WHERE `+where, args...))
	return record.edit, err
}

// GetContactEdit returns an edit this API key requested.
func (v *Vault) GetContactEdit(ctx context.Context, userID, clientID, editID string) (ContactEdit, error) {
	if userID == "" || clientID == "" || !uuidPattern.MatchString(editID) {
		return ContactEdit{}, invalidEdit("edit_id is invalid")
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	key, err := currentKey(ctx, v.conn, userID, clientID, "contacts", "contacts_write")
	if err != nil {
		return ContactEdit{}, err
	}
	record, err := scanContactEdit(v.conn.QueryRowContext(ctx, `SELECT `+contactEditColumns+
		` FROM vault.contact_edits WHERE edit_id=? AND user_id=? AND client_id=?`, editID, userID, clientID))
	if errors.Is(err, sql.ErrNoRows) ||
		err == nil && (key.KeyID != "" && record.keyID.Valid && record.keyID.String != key.KeyID ||
			!accessScope(key.Scope).coversDevice(record.edit.DeviceID)) {
		return ContactEdit{}, codedError(errCommandNotFound, "no such contact edit")
	}
	return record.edit, err
}

// contactEditFrames returns the phone's edits that still await a result,
// oldest first, or only editID when it is given.
func (v *Vault) contactEditFrames(ctx context.Context, phone DevicePrincipal, editID string) ([]contactEditFrame, error) {
	query := `SELECT edit_id, kind, client_name, contact_key, expires_at, request_json FROM vault.contact_edits
		WHERE user_id=? AND device_id=? AND state='dispatched'`
	args := []any{phone.UserID, phone.DeviceID}
	if editID != "" {
		query += ` AND edit_id=?`
		args = append(args, editID)
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	rows, err := v.conn.QueryContext(ctx, query+` ORDER BY created_unix, rowid`, args...)
	if err != nil {
		return nil, err
	}
	var frames []contactEditFrame
	for rows.Next() {
		frame := contactEditFrame{Version: 1, Type: "contact.edit"}
		var expiresAt, requestJSON string
		if err := rows.Scan(&frame.EditID, &frame.Kind, &frame.ClientName, &frame.ContactKey, &expiresAt,
			&requestJSON); err != nil {
			rows.Close()
			return nil, err
		}
		if frame.ExpiresAt, err = time.Parse(time.RFC3339Nano, expiresAt); err != nil {
			rows.Close()
			return nil, err
		}
		if err := json.Unmarshal([]byte(requestJSON), &frame.contactEditPayload); err != nil {
			rows.Close()
			return nil, err
		}
		frames = append(frames, frame)
	}
	return frames, errors.Join(rows.Err(), rows.Close())
}

// recordContactEditResult stores the phone's outcome for an edit and returns
// the edit's state. A repeat of the recorded result is accepted, as is a
// result that settles outcome-unknown; anything else is errInvalidEditResult.
func (v *Vault) recordContactEditResult(ctx context.Context, phone DevicePrincipal, frame contactEditResultFrame) (string, error) {
	if frame.validate() != nil {
		return "", errInvalidEditResult
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	tx, err := v.conn.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	var state, contactID, contactKey string
	err = tx.QueryRowContext(ctx, `SELECT state, contact_id, contact_key FROM vault.contact_edits
		WHERE edit_id=? AND user_id=? AND device_id=?`, frame.EditID, phone.UserID, phone.DeviceID).
		Scan(&state, &contactID, &contactKey)
	if errors.Is(err, sql.ErrNoRows) {
		return "", errInvalidEditResult
	}
	if err != nil {
		return "", err
	}
	switch {
	case state == frame.State && (state != "applied" || contactKey == frame.ContactKey):
		return state, nil
	case state != "dispatched" && state != "outcome-unknown":
		return "", errInvalidEditResult
	}
	if frame.State == "applied" {
		contactKey, contactID = frame.ContactKey, contactIDForKey(phone.UserID, phone.DeviceID, frame.ContactKey)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE vault.contact_edits
		SET state=?, reason=?, contact_id=?, contact_key=?, completed_at=?
		WHERE edit_id=? AND user_id=? AND device_id=?`,
		frame.State, frame.Reason, contactID, contactKey, time.Now().UTC().Format(time.RFC3339Nano),
		frame.EditID, phone.UserID, phone.DeviceID); err != nil {
		return "", err
	}
	return frame.State, tx.Commit()
}

// settleContactEditsTx marks edits that never got a result as outcome-unknown,
// for a phone that can no longer report.
func settleContactEditsTx(ctx context.Context, tx *sql.Tx, reason string, now time.Time, where string, args ...any) error {
	_, err := tx.ExecContext(ctx, `UPDATE vault.contact_edits SET state='outcome-unknown', reason=?, completed_at=?
		WHERE state='dispatched'`+where, append([]any{reason, now.Format(time.RFC3339Nano)}, args...)...)
	return err
}

// ContactEditAudit is an edit as the owner portal lists it.
type ContactEditAudit struct {
	ContactEdit
	App string `json:"app"`
}

// listContactEditsLocked returns the newest edits for the owner. The caller
// holds v.mu.
func listContactEditsLocked(ctx context.Context, q rowsQueryer, userID string) ([]ContactEditAudit, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+contactEditColumns+` FROM vault.contact_edits
		WHERE user_id=? ORDER BY created_unix DESC, rowid DESC LIMIT ?`, userID, maxContactEditAudit)
	if err != nil {
		return nil, err
	}
	edits := []ContactEditAudit{}
	for rows.Next() {
		record, err := scanContactEdit(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		edits = append(edits, ContactEditAudit{ContactEdit: record.edit, App: record.clientName})
	}
	return edits, errors.Join(rows.Err(), rows.Close())
}
