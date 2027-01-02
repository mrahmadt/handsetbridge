package gateway

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	maxContactsPerSnapshot = 20000
	maxContactChannels     = 20
	maxContactDigest       = 64
	defaultContactPage     = 25
	maxContactPage         = 100
	maxContactQuery        = 256
	maxContactCandidates   = 5
	// matchTailDigits is how many trailing digits index a phone number for
	// lookups; shorter numbers are indexed whole.
	matchTailDigits = 7
	// minSuffixMatchDigits is the shortest local number that may match the tail
	// of an international one, so short codes never collide with real numbers.
	minSuffixMatchDigits = 7
	lookupChunk          = 400
)

var (
	errContactNotFound  = errors.New("CONTACT_NOT_FOUND")
	errAmbiguousContact = errors.New("AMBIGUOUS_CONTACT")
	errAmbiguousNumber  = errors.New("AMBIGUOUS_NUMBER")

	contactIDPattern = regexp.MustCompile(`^ct_[0-9a-f]{32}$`)
)

// PhoneContactNumber, PhoneContactEmail and PhoneContact are the wire form of a
// contact in a contacts.snapshot frame.
type PhoneContactNumber struct {
	Number string `json:"number"`
	Label  string `json:"label"`
}

type PhoneContactEmail struct {
	Address string `json:"address"`
	Label   string `json:"label"`
}

type PhoneContact struct {
	ContactKey   string               `json:"contact_key"`
	DisplayName  string               `json:"display_name"`
	GivenName    string               `json:"given_name"`
	FamilyName   string               `json:"family_name"`
	Nickname     string               `json:"nickname"`
	Organization string               `json:"organization"`
	JobTitle     string               `json:"job_title"`
	Numbers      []PhoneContactNumber `json:"numbers"`
	Emails       []PhoneContactEmail  `json:"emails"`
}

type contactsSnapshotFrame struct {
	Version    int            `json:"v"`
	Type       string         `json:"type"`
	SnapshotID string         `json:"snapshot_id"`
	Chunk      int            `json:"chunk"`
	Final      bool           `json:"final"`
	Digest     string         `json:"digest"`
	Contacts   []PhoneContact `json:"contacts"`
}

type contactsAckFrame struct {
	Version    int    `json:"v"`
	Type       string `json:"type"`
	SnapshotID string `json:"snapshot_id"`
	Digest     string `json:"digest"`
	Count      int    `json:"count"`
}

type contactsFeature struct {
	Digest string `json:"digest"`
}

type helloAckFeatures struct {
	Contacts     *contactsFeature `json:"contacts,omitempty"`
	ContactEdits *struct{}        `json:"contact_edits,omitempty"`
}

func validDigest(digest string) bool {
	if len(digest) > maxContactDigest {
		return false
	}
	for _, char := range digest {
		if char < 0x21 || char > 0x7e {
			return false
		}
	}
	return true
}

func (frame contactsSnapshotFrame) validate() error {
	if frame.Version != 1 || frame.Type != "contacts.snapshot" || !uuidPattern.MatchString(frame.SnapshotID) ||
		frame.Chunk < 0 || frame.Chunk > maxContactsPerSnapshot ||
		len(frame.Contacts) > maxContactsPerSnapshot || !validDigest(frame.Digest) ||
		!frame.Final && frame.Digest != "" {
		return errInvalidFrame
	}
	for _, contact := range frame.Contacts {
		if !contact.valid() {
			return errInvalidFrame
		}
	}
	return nil
}

func (contact PhoneContact) valid() bool {
	if !messageKeyPattern.MatchString(contact.ContactKey) ||
		strings.TrimSpace(contact.DisplayName) == "" || !cleanText(contact.DisplayName, 256) ||
		!cleanText(contact.GivenName, 128) || !cleanText(contact.FamilyName, 128) ||
		!cleanText(contact.Nickname, 128) || !cleanText(contact.Organization, 256) ||
		!cleanText(contact.JobTitle, 128) ||
		len(contact.Numbers) > maxContactChannels || len(contact.Emails) > maxContactChannels ||
		len(contact.Numbers)+len(contact.Emails) == 0 {
		return false
	}
	for _, number := range contact.Numbers {
		if strings.TrimSpace(number.Number) == "" || !cleanText(number.Number, 64) || !cleanText(number.Label, 64) {
			return false
		}
	}
	for _, email := range contact.Emails {
		if strings.TrimSpace(email.Address) == "" || !cleanText(email.Address, 320) || !cleanText(email.Label, 64) {
			return false
		}
	}
	return true
}

func contactIDForKey(userID, deviceID, contactKey string) string {
	digest := sha256.Sum256([]byte(userID + "\x00" + deviceID + "\x00" + contactKey))
	return "ct_" + hex.EncodeToString(digest[:16])
}

// foldText lowercases and collapses whitespace so names compare the way a
// person reads them. SQLite's lower() is ASCII-only, hence this runs in Go.
func foldText(value string) string {
	return strings.Join(strings.Fields(strings.ToLower(value)), " ")
}

// phoneNumberKey is a number reduced to what identifies the line. International
// numbers (leading + or 00) keep every digit; local ones drop leading zeros,
// which are trunk prefixes.
type phoneNumberKey struct {
	International bool
	Digits        string
}

func (key phoneNumberKey) canon() string {
	if key.International {
		return "+" + key.Digits
	}
	return key.Digits
}

func (key phoneNumberKey) tail() string {
	if len(key.Digits) <= matchTailDigits {
		return key.Digits
	}
	return key.Digits[len(key.Digits)-matchTailDigits:]
}

func parseCanon(canon string) (phoneNumberKey, bool) {
	if canon == "" {
		return phoneNumberKey{}, false
	}
	if strings.HasPrefix(canon, "+") {
		return phoneNumberKey{International: true, Digits: canon[1:]}, true
	}
	return phoneNumberKey{Digits: canon}, true
}

// parsePhoneNumber rejects anything that is not a plain dialable number, such as
// alphanumeric sender IDs, so those never acquire a contact name.
func parsePhoneNumber(raw string) (phoneNumberKey, bool) {
	var digits strings.Builder
	international := false
	raw = strings.TrimSpace(raw)
	for index, char := range raw {
		switch {
		case char >= '0' && char <= '9':
			digits.WriteRune(char)
		case char >= '\u0660' && char <= '\u0669':
			digits.WriteRune('0' + (char - '\u0660'))
		case char >= '\u06f0' && char <= '\u06f9':
			digits.WriteRune('0' + (char - '\u06f0'))
		case char == '+' && index == 0:
			international = true
		case char == ' ' || char == '-' || char == '.' || char == '(' || char == ')' || char == '\u00a0':
		default:
			return phoneNumberKey{}, false
		}
	}
	all := digits.String()
	if !international && strings.HasPrefix(all, "00") {
		international, all = true, all[2:]
	}
	if international {
		if len(all) < 5 {
			return phoneNumberKey{}, false
		}
		return phoneNumberKey{International: true, Digits: all}, true
	}
	local := strings.TrimLeft(all, "0")
	if len(local) < 3 {
		return phoneNumberKey{}, false
	}
	return phoneNumberKey{Digits: local}, true
}

// numbersMatch reports whether two numbers are the same line. A local number
// matches an international one only when it is long enough to be a national
// number and is the tail of the international digits.
func numbersMatch(a, b phoneNumberKey) bool {
	if a.International == b.International {
		return a.Digits == b.Digits
	}
	local, international := a, b
	if a.International {
		local, international = b, a
	}
	return len(local.Digits) >= minSuffixMatchDigits && strings.HasSuffix(international.Digits, local.Digits)
}

func digitsOnly(value string) string {
	var out strings.Builder
	for _, char := range value {
		switch {
		case char >= '0' && char <= '9':
			out.WriteRune(char)
		case char >= '\u0660' && char <= '\u0669':
			out.WriteRune('0' + (char - '\u0660'))
		case char >= '\u06f0' && char <= '\u06f9':
			out.WriteRune('0' + (char - '\u06f0'))
		}
	}
	return out.String()
}

func phonePunctuationOnly(token string) bool {
	if token == "" {
		return false
	}
	for _, char := range token {
		if !(char >= '0' && char <= '9' || strings.ContainsRune("+-().", char)) {
			return false
		}
	}
	return true
}

func (contact PhoneContact) searchText() string {
	parts := []string{
		contact.DisplayName, contact.GivenName, contact.FamilyName, contact.Nickname,
		contact.Organization, contact.JobTitle,
	}
	for _, email := range contact.Emails {
		parts = append(parts, email.Address)
	}
	text := foldText(strings.Join(parts, " "))
	for _, number := range contact.Numbers {
		if digits := digitsOnly(number.Number); digits != "" {
			text += " " + digits
		}
	}
	return text
}

// replaceContacts stores a complete snapshot for the phone. An empty snapshot
// removes everything the gateway holds for it.
func (v *Vault) replaceContacts(ctx context.Context, phone DevicePrincipal, digest string, contacts []PhoneContact) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	tx, err := v.conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := activeDeviceTx(ctx, tx, phone); err != nil {
		return err
	}
	if err := deleteContactsTx(ctx, tx, phone.UserID, phone.DeviceID); err != nil {
		return err
	}
	if len(contacts) > 0 {
		if err := insertContactsTx(ctx, tx, phone, contacts); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO vault.contact_syncs
			(user_id, device_id, digest, contact_count, synced_at) VALUES(?, ?, ?, ?, ?)`,
			phone.UserID, phone.DeviceID, digest, len(contacts), time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func deleteContactsTx(ctx context.Context, tx *sql.Tx, userID, deviceID string) error {
	for _, table := range []string{"contact_numbers", "contact_emails", "contacts", "contact_syncs"} {
		if _, err := tx.ExecContext(ctx, `DELETE FROM vault.`+table+` WHERE user_id=? AND device_id=?`,
			userID, deviceID); err != nil {
			return err
		}
	}
	return nil
}

func insertContactsTx(ctx context.Context, tx *sql.Tx, phone DevicePrincipal, contacts []PhoneContact) error {
	insertContact, err := tx.PrepareContext(ctx, `INSERT INTO vault.contacts
		(user_id, device_id, contact_id, contact_key, display_name, given_name, family_name, nickname,
		organization, job_title, name_key, nickname_key, search_text)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer insertContact.Close()
	insertNumber, err := tx.PrepareContext(ctx, `INSERT INTO vault.contact_numbers
		(user_id, device_id, contact_id, position, number, label, canon, tail) VALUES(?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer insertNumber.Close()
	insertEmail, err := tx.PrepareContext(ctx, `INSERT INTO vault.contact_emails
		(user_id, device_id, contact_id, position, address, label) VALUES(?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer insertEmail.Close()
	for _, contact := range contacts {
		id := contactIDForKey(phone.UserID, phone.DeviceID, contact.ContactKey)
		name := strings.TrimSpace(contact.DisplayName)
		if _, err := insertContact.ExecContext(ctx, phone.UserID, phone.DeviceID, id, contact.ContactKey, name,
			strings.TrimSpace(contact.GivenName), strings.TrimSpace(contact.FamilyName),
			strings.TrimSpace(contact.Nickname), strings.TrimSpace(contact.Organization),
			strings.TrimSpace(contact.JobTitle), foldText(name), foldText(contact.Nickname),
			contact.searchText()); err != nil {
			return err
		}
		for position, number := range contact.Numbers {
			var canon, tail string
			if key, ok := parsePhoneNumber(number.Number); ok {
				canon, tail = key.canon(), key.tail()
			}
			if _, err := insertNumber.ExecContext(ctx, phone.UserID, phone.DeviceID, id, position,
				strings.TrimSpace(number.Number), strings.TrimSpace(number.Label), canon, tail); err != nil {
				return err
			}
		}
		for position, email := range contact.Emails {
			if _, err := insertEmail.ExecContext(ctx, phone.UserID, phone.DeviceID, id, position,
				strings.TrimSpace(email.Address), strings.TrimSpace(email.Label)); err != nil {
				return err
			}
		}
	}
	return nil
}

func contactsDigestTx(ctx context.Context, tx *sql.Tx, phone DevicePrincipal) (string, error) {
	var digest string
	err := tx.QueryRowContext(ctx, `SELECT digest FROM vault.contact_syncs WHERE user_id=? AND device_id=?`,
		phone.UserID, phone.DeviceID).Scan(&digest)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return digest, err
}

// Views returned to API clients.

type ContactNumber struct {
	Number string `json:"number"`
	Label  string `json:"label,omitempty"`
}

type ContactEmail struct {
	Address string `json:"address"`
	Label   string `json:"label,omitempty"`
}

type ContactView struct {
	ContactID    string          `json:"contact_id"`
	DeviceID     string          `json:"device_id"`
	DisplayName  string          `json:"display_name"`
	GivenName    string          `json:"given_name,omitempty"`
	FamilyName   string          `json:"family_name,omitempty"`
	Nickname     string          `json:"nickname,omitempty"`
	Organization string          `json:"organization,omitempty"`
	JobTitle     string          `json:"job_title,omitempty"`
	Numbers      []ContactNumber `json:"numbers"`
	Emails       []ContactEmail  `json:"emails"`
}

type ContactSync struct {
	DeviceID     string    `json:"device_id"`
	ContactCount int       `json:"contact_count"`
	SyncedAt     time.Time `json:"synced_at"`
}

type ContactPage struct {
	Items      []ContactView `json:"items"`
	NextCursor *string       `json:"next_cursor"`
	Sync       []ContactSync `json:"sync"`
}

type ContactSearchFilter struct {
	Query    string
	DeviceID string
}

// ContactLookup asks which contact owns an address on a device.
type ContactLookup struct {
	DeviceID string
	Address  string
}

type ContactRef struct {
	ContactID   string
	DisplayName string
}

// ContactTarget is the contact and number a name-based send resolved to.
type ContactTarget struct {
	ContactID   string
	DisplayName string
	Number      string
	Label       string
}

type ContactRepository interface {
	SearchContacts(context.Context, string, string, ContactSearchFilter, string, int) (ContactPage, error)
	GetContact(context.Context, string, string, string) (ContactView, error)
	ResolveContact(context.Context, string, string, string, string, string) (ContactTarget, error)
	ContactNames(context.Context, string, string, []ContactLookup) (map[ContactLookup]ContactRef, error)
}

type rowsQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func (scope accessScope) coversDevice(deviceID string) bool {
	if scope == nil {
		return true
	}
	return slices.ContainsFunc(scope, func(target AccessTarget) bool { return target.DeviceID == deviceID })
}

// constrainContacts limits a query to the phones the key may see. Contacts
// belong to a phone, so a grant for any of its SIMs covers them.
func (scope accessScope) constrainContacts(query string, args []any, column string) (string, []any) {
	if scope == nil {
		return query, args
	}
	if len(scope) == 0 {
		return query + ` AND 0`, args
	}
	seen := make(map[string]bool, len(scope))
	marks := make([]string, 0, len(scope))
	for _, target := range scope {
		if !seen[target.DeviceID] {
			seen[target.DeviceID] = true
			marks = append(marks, "?")
			args = append(args, target.DeviceID)
		}
	}
	return query + ` AND ` + column + ` IN (` + strings.Join(marks, ",") + `)`, args
}

func contactAccess(ctx context.Context, q keyQueryer, userID, clientID string, filter any) (accessScope, string, error) {
	key, err := currentKey(ctx, q, userID, clientID, "contacts")
	if err != nil {
		return nil, "", err
	}
	data, err := json.Marshal(struct {
		KeyID  string
		Scope  []AccessTarget
		Filter any
	}{key.KeyID, key.Scope, filter})
	if err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(data)
	return key.Scope, hex.EncodeToString(sum[:]), nil
}

type contactRow struct {
	view    ContactView
	nameKey string
}

const contactColumns = `c.contact_id, c.device_id, c.display_name, c.given_name, c.family_name, c.nickname,
	c.organization, c.job_title, c.name_key`

func queryContactRows(ctx context.Context, q rowsQueryer, userID, query string, args []any) ([]contactRow, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	var result []contactRow
	for rows.Next() {
		var row contactRow
		view := &row.view
		if err := rows.Scan(&view.ContactID, &view.DeviceID, &view.DisplayName, &view.GivenName, &view.FamilyName,
			&view.Nickname, &view.Organization, &view.JobTitle, &row.nameKey); err != nil {
			rows.Close()
			return nil, err
		}
		view.Numbers, view.Emails = []ContactNumber{}, []ContactEmail{}
		result = append(result, row)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	return result, attachContactChannels(ctx, q, userID, result)
}

func attachContactChannels(ctx context.Context, q rowsQueryer, userID string, result []contactRow) error {
	if len(result) == 0 {
		return nil
	}
	index := make(map[string]*ContactView, len(result))
	args := []any{userID}
	marks := make([]string, 0, len(result))
	for i := range result {
		index[result[i].view.ContactID] = &result[i].view
		args = append(args, result[i].view.ContactID)
		marks = append(marks, "?")
	}
	in := strings.Join(marks, ",")
	rows, err := q.QueryContext(ctx, `SELECT contact_id, number, label FROM vault.contact_numbers
		WHERE user_id=? AND contact_id IN (`+in+`) ORDER BY contact_id, position`, args...)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id string
		var number ContactNumber
		if err := rows.Scan(&id, &number.Number, &number.Label); err != nil {
			rows.Close()
			return err
		}
		index[id].Numbers = append(index[id].Numbers, number)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	rows, err = q.QueryContext(ctx, `SELECT contact_id, address, label FROM vault.contact_emails
		WHERE user_id=? AND contact_id IN (`+in+`) ORDER BY contact_id, position`, args...)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id string
		var email ContactEmail
		if err := rows.Scan(&id, &email.Address, &email.Label); err != nil {
			rows.Close()
			return err
		}
		index[id].Emails = append(index[id].Emails, email)
	}
	return errors.Join(rows.Err(), rows.Close())
}

func normalizeContactPageSize(limit int) (int, error) {
	if limit == 0 {
		return defaultContactPage, nil
	}
	if limit < 1 || limit > maxContactPage {
		return 0, codedError(errInvalidArgument, "page size must be between 1 and 100")
	}
	return limit, nil
}

func escapeLike(value string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(value)
}

func validContactText(value string, max int) bool {
	return utf8.ValidString(value) && utf8.RuneCountInString(value) <= max
}

// SearchContacts lists contacts by name, organisation, email or number. An
// empty query lists everything the key may see.
func (v *Vault) SearchContacts(
	ctx context.Context,
	userID, clientID string,
	filter ContactSearchFilter,
	cursor string,
	limit int,
) (ContactPage, error) {
	filter.Query = strings.TrimSpace(filter.Query)
	if userID == "" || clientID == "" || !validContactText(filter.Query, maxContactQuery) ||
		len(filter.DeviceID) > 128 || !utf8.ValidString(filter.DeviceID) {
		return ContactPage{}, codedError(errInvalidArgument, "invalid contact search")
	}
	limit, err := normalizeContactPageSize(limit)
	if err != nil {
		return ContactPage{}, err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	scope, filterHash, err := contactAccess(ctx, v.conn, userID, clientID, filter)
	if err != nil {
		return ContactPage{}, err
	}
	state, err := v.decodeMessageCursor(cursor, "contacts", userID, clientID, filterHash)
	if err != nil {
		return ContactPage{}, err
	}
	empty := ContactPage{Items: []ContactView{}, Sync: []ContactSync{}}
	if filter.DeviceID != "" && !scope.coversDevice(filter.DeviceID) {
		return empty, nil
	}

	query := `SELECT ` + contactColumns + ` FROM vault.contacts c WHERE c.user_id=?`
	args := []any{userID}
	query, args = scope.constrainContacts(query, args, "c.device_id")
	if filter.DeviceID != "" {
		query += ` AND c.device_id=?`
		args = append(args, filter.DeviceID)
	}
	matchClause, matchArgs, err := v.contactMatchClause(ctx, userID, filter)
	if err != nil {
		return ContactPage{}, err
	}
	query, args = query+matchClause, append(args, matchArgs...)
	if state != nil {
		query += ` AND (c.name_key > ? OR (c.name_key = ? AND c.contact_id > ?))`
		args = append(args, state.LastTime, state.LastTime, state.LastID)
	}
	query += ` ORDER BY c.name_key, c.contact_id LIMIT ?`
	args = append(args, limit+1)
	rows, err := queryContactRows(ctx, v.conn, userID, query, args)
	if err != nil {
		return ContactPage{}, err
	}

	page := ContactPage{Items: make([]ContactView, 0, len(rows)), Sync: []ContactSync{}}
	for _, row := range rows {
		page.Items = append(page.Items, row.view)
	}
	more := len(page.Items) > limit
	if more {
		page.Items = page.Items[:limit]
	}
	if page.Sync, err = v.contactSyncs(ctx, userID, scope, filter.DeviceID); err != nil {
		return ContactPage{}, err
	}
	for {
		page.NextCursor = nil
		if more && len(page.Items) > 0 {
			last := rows[len(page.Items)-1]
			token, err := v.encodeMessageCursor(messageCursor{
				Kind: "contacts", UserID: userID, ClientID: clientID, FilterHash: filterHash,
				LastTime: last.nameKey, LastID: last.view.ContactID, LastDevice: last.view.DeviceID, HighWater: "1",
			})
			if err != nil {
				return ContactPage{}, err
			}
			page.NextCursor = &token
		}
		data, err := json.Marshal(page)
		if err != nil {
			return ContactPage{}, err
		}
		if len(data) <= maxMessageResponseSize {
			return page, nil
		}
		if len(page.Items) <= 1 {
			return ContactPage{}, errors.New("contact response exceeds response limit")
		}
		page.Items, more = page.Items[:len(page.Items)-1], true
	}
}

// contactMatchClause turns the query into an AND clause. Every word must occur
// in a contact's searchable text; a query that is a full phone number also
// matches numbers written in another format.
func (v *Vault) contactMatchClause(ctx context.Context, userID string, filter ContactSearchFilter) (string, []any, error) {
	tokens := strings.Fields(foldText(filter.Query))
	if len(tokens) == 0 {
		return "", nil, nil
	}
	var clauses []string
	var args []any
	for _, token := range tokens {
		needle := token
		if phonePunctuationOnly(token) {
			if needle = digitsOnly(token); needle == "" {
				needle = token
			}
		}
		clauses = append(clauses, `c.search_text LIKE ? ESCAPE '\'`)
		args = append(args, "%"+escapeLike(needle)+"%")
	}
	clause := `(` + strings.Join(clauses, ` AND `) + `)`
	if key, ok := parsePhoneNumber(filter.Query); ok && len(key.Digits) >= minSuffixMatchDigits {
		ids, err := v.matchingNumberContacts(ctx, userID, filter.DeviceID, key)
		if err != nil {
			return "", nil, err
		}
		if len(ids) > 0 {
			marks := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
			clause = `(` + clause + ` OR c.contact_id IN (` + marks + `))`
			for _, id := range ids {
				args = append(args, id)
			}
		}
	}
	return ` AND ` + clause, args, nil
}

func (v *Vault) matchingNumberContacts(ctx context.Context, userID, deviceID string, key phoneNumberKey) ([]string, error) {
	query := `SELECT contact_id, canon FROM vault.contact_numbers WHERE user_id=? AND tail=?`
	args := []any{userID, key.tail()}
	if deviceID != "" {
		query += ` AND device_id=?`
		args = append(args, deviceID)
	}
	rows, err := v.conn.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id, canon string
		if err := rows.Scan(&id, &canon); err != nil {
			rows.Close()
			return nil, err
		}
		if stored, ok := parseCanon(canon); ok && numbersMatch(key, stored) && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids, errors.Join(rows.Err(), rows.Close())
}

func (v *Vault) contactSyncs(ctx context.Context, userID string, scope accessScope, deviceID string) ([]ContactSync, error) {
	query := `SELECT device_id, contact_count, synced_at FROM vault.contact_syncs c WHERE c.user_id=?`
	args := []any{userID}
	query, args = scope.constrainContacts(query, args, "c.device_id")
	if deviceID != "" {
		query += ` AND c.device_id=?`
		args = append(args, deviceID)
	}
	rows, err := v.conn.QueryContext(ctx, query+` ORDER BY c.device_id`, args...)
	if err != nil {
		return nil, err
	}
	result := []ContactSync{}
	for rows.Next() {
		var sync ContactSync
		var syncedAt string
		if err := rows.Scan(&sync.DeviceID, &sync.ContactCount, &syncedAt); err != nil {
			rows.Close()
			return nil, err
		}
		if sync.SyncedAt, err = time.Parse(time.RFC3339Nano, syncedAt); err != nil {
			rows.Close()
			return nil, err
		}
		result = append(result, sync)
	}
	return result, errors.Join(rows.Err(), rows.Close())
}

func (v *Vault) GetContact(ctx context.Context, userID, clientID, contactID string) (ContactView, error) {
	if userID == "" || clientID == "" || !contactIDPattern.MatchString(contactID) {
		return ContactView{}, codedError(errInvalidArgument, "contact_id is invalid")
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	scope, _, err := contactAccess(ctx, v.conn, userID, clientID, nil)
	if err != nil {
		return ContactView{}, err
	}
	rows, err := queryContactRows(ctx, v.conn, userID,
		`SELECT `+contactColumns+` FROM vault.contacts c WHERE c.user_id=? AND c.contact_id=?`,
		[]any{userID, contactID})
	if err != nil {
		return ContactView{}, err
	}
	if len(rows) == 0 || !scope.coversDevice(rows[0].view.DeviceID) {
		return ContactView{}, codedError(errContactNotFound, "no such contact")
	}
	return rows[0].view, nil
}

// ContactNames finds the single contact that owns each address. An address that
// matches more than one contact, or none, gets no entry.
func (v *Vault) ContactNames(
	ctx context.Context, userID, clientID string, lookups []ContactLookup,
) (map[ContactLookup]ContactRef, error) {
	names := make(map[ContactLookup]ContactRef)
	if len(lookups) == 0 {
		return names, nil
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	scope, _, err := contactAccess(ctx, v.conn, userID, clientID, nil)
	if err != nil {
		return nil, err
	}
	type wanted struct {
		lookup ContactLookup
		key    phoneNumberKey
	}
	byDevice := make(map[string][]wanted)
	for _, lookup := range lookups {
		if key, ok := parsePhoneNumber(lookup.Address); ok && scope.coversDevice(lookup.DeviceID) {
			byDevice[lookup.DeviceID] = append(byDevice[lookup.DeviceID], wanted{lookup, key})
		}
	}
	for deviceID, items := range byDevice {
		tails := make([]string, 0, len(items))
		for _, item := range items {
			if tail := item.key.tail(); !slices.Contains(tails, tail) {
				tails = append(tails, tail)
			}
		}
		type stored struct {
			key phoneNumberKey
			ref ContactRef
		}
		var candidates []stored
		for start := 0; start < len(tails); start += lookupChunk {
			chunk := tails[start:min(start+lookupChunk, len(tails))]
			args := []any{userID, deviceID}
			for _, tail := range chunk {
				args = append(args, tail)
			}
			rows, err := v.conn.QueryContext(ctx, `SELECT n.canon, c.contact_id, c.display_name
				FROM vault.contact_numbers n JOIN vault.contacts c
				ON c.user_id=n.user_id AND c.device_id=n.device_id AND c.contact_id=n.contact_id
				WHERE n.user_id=? AND n.device_id=? AND n.tail IN (`+
				strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",")+`)`, args...)
			if err != nil {
				return nil, err
			}
			for rows.Next() {
				var canon string
				var ref ContactRef
				if err := rows.Scan(&canon, &ref.ContactID, &ref.DisplayName); err != nil {
					rows.Close()
					return nil, err
				}
				if key, ok := parseCanon(canon); ok {
					candidates = append(candidates, stored{key: key, ref: ref})
				}
			}
			if err := errors.Join(rows.Err(), rows.Close()); err != nil {
				return nil, err
			}
		}
		for _, item := range items {
			var found ContactRef
			count := 0
			seen := map[string]bool{}
			for _, candidate := range candidates {
				if numbersMatch(item.key, candidate.key) && !seen[candidate.ref.ContactID] {
					seen[candidate.ref.ContactID] = true
					found = candidate.ref
					count++
				}
			}
			if count == 1 {
				names[item.lookup] = found
			}
		}
	}
	return names, nil
}

// ResolveContact picks the one contact and number a send by name should use.
// It never guesses: an unknown or shared name, or a contact with several
// numbers and no way to tell which is meant, is an error listing the options.
func (v *Vault) ResolveContact(
	ctx context.Context, userID, clientID, deviceID, contact, numberSelector string,
) (ContactTarget, error) {
	contact, numberSelector = strings.TrimSpace(contact), strings.TrimSpace(numberSelector)
	if userID == "" || clientID == "" || deviceID == "" || len(deviceID) > 128 ||
		contact == "" || !validContactText(contact, 256) || !validContactText(numberSelector, 64) {
		return ContactTarget{}, codedError(errInvalidArgument, "invalid contact")
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	scope, _, err := contactAccess(ctx, v.conn, userID, clientID, nil)
	if err != nil {
		return ContactTarget{}, err
	}
	if !scope.coversDevice(deviceID) {
		return ContactTarget{}, errCommandNotFound
	}
	var synced int
	err = v.conn.QueryRowContext(ctx, `SELECT contact_count FROM vault.contact_syncs
		WHERE user_id=? AND device_id=?`, userID, deviceID).Scan(&synced)
	if errors.Is(err, sql.ErrNoRows) {
		return ContactTarget{}, codedError(errContactNotFound,
			"this phone has not shared its contacts; turn on Share contacts in the phone app or use recipient")
	}
	if err != nil {
		return ContactTarget{}, err
	}

	base := `SELECT ` + contactColumns + ` FROM vault.contacts c WHERE c.user_id=? AND c.device_id=?`
	var matches []contactRow
	if contactIDPattern.MatchString(contact) {
		matches, err = queryContactRows(ctx, v.conn, userID, base+` AND c.contact_id=?`, []any{userID, deviceID, contact})
	} else {
		folded := foldText(contact)
		matches, err = queryContactRows(ctx, v.conn, userID,
			base+` AND (c.name_key=? OR c.nickname_key=?) ORDER BY c.name_key, c.contact_id LIMIT ?`,
			[]any{userID, deviceID, folded, folded, maxContactCandidates + 1})
	}
	if err != nil {
		return ContactTarget{}, err
	}
	switch {
	case len(matches) == 0:
		similar, err := queryContactRows(ctx, v.conn, userID,
			base+` AND c.search_text LIKE ? ESCAPE '\' ORDER BY c.name_key, c.contact_id LIMIT ?`,
			[]any{userID, deviceID, "%" + escapeLike(foldText(contact)) + "%", maxContactCandidates})
		if err != nil {
			return ContactTarget{}, err
		}
		detail := fmt.Sprintf("no contact named %q on this phone", contact)
		if len(similar) > 0 {
			detail += "; similar contacts: " + describeContacts(similar) + ". Retry with the exact name or a contact_id"
		}
		return ContactTarget{}, codedError(errContactNotFound, detail)
	case len(matches) > 1:
		return ContactTarget{}, codedError(errAmbiguousContact, fmt.Sprintf(
			"%d contacts are named %q: %s. Retry with the contact_id of the one you mean",
			len(matches), contact, describeContacts(matches)))
	}
	return chooseContactNumber(matches[0].view, numberSelector)
}

func describeContacts(rows []contactRow) string {
	parts := make([]string, 0, len(rows))
	for _, row := range rows {
		parts = append(parts, fmt.Sprintf("%s (%s; %s)", row.view.DisplayName, row.view.ContactID,
			describeNumbers(row.view.Numbers)))
	}
	return strings.Join(parts, ", ")
}

func describeNumbers(numbers []ContactNumber) string {
	if len(numbers) == 0 {
		return "no numbers"
	}
	parts := make([]string, 0, len(numbers))
	for _, number := range numbers {
		if number.Label != "" {
			parts = append(parts, number.Label+" "+number.Number)
		} else {
			parts = append(parts, number.Number)
		}
	}
	return strings.Join(parts, ", ")
}

// chooseContactNumber applies the strict number rules: an explicit selector
// (label or number), else the only number, else the only mobile number.
func chooseContactNumber(contact ContactView, selector string) (ContactTarget, error) {
	var unique []ContactNumber
	seen := make(map[string]bool)
	for _, number := range contact.Numbers {
		identity := strings.TrimSpace(number.Number)
		if key, ok := parsePhoneNumber(number.Number); ok {
			identity = key.canon()
		}
		if !seen[identity] {
			seen[identity] = true
			unique = append(unique, number)
		}
	}
	target := func(number ContactNumber) ContactTarget {
		return ContactTarget{
			ContactID: contact.ContactID, DisplayName: contact.DisplayName, Number: number.Number, Label: number.Label,
		}
	}
	ambiguous := func(reason string) error {
		return codedError(errAmbiguousNumber, fmt.Sprintf("%s has %s: %s. Retry with contact_number set to a label or number",
			contact.DisplayName, reason, describeNumbers(unique)))
	}
	if len(unique) == 0 {
		return ContactTarget{}, codedError(errInvalidArgument, contact.DisplayName+" has no phone number")
	}
	if selector != "" {
		var byLabel []ContactNumber
		for _, number := range unique {
			if number.Label != "" && foldText(number.Label) == foldText(selector) {
				byLabel = append(byLabel, number)
			}
		}
		if len(byLabel) == 1 {
			return target(byLabel[0]), nil
		}
		if len(byLabel) > 1 {
			return ContactTarget{}, ambiguous("several " + foldText(selector) + " numbers")
		}
		wantKey, wantOK := parsePhoneNumber(selector)
		for _, number := range unique {
			if strings.TrimSpace(number.Number) == selector {
				return target(number), nil
			}
			if key, ok := parsePhoneNumber(number.Number); ok && wantOK && numbersMatch(wantKey, key) {
				return target(number), nil
			}
		}
		return ContactTarget{}, codedError(errInvalidArgument, fmt.Sprintf(
			"contact_number %q matches none of %s's numbers: %s", selector, contact.DisplayName, describeNumbers(unique)))
	}
	if len(unique) == 1 {
		return target(unique[0]), nil
	}
	var mobiles []ContactNumber
	for _, number := range unique {
		if foldText(number.Label) == "mobile" {
			mobiles = append(mobiles, number)
		}
	}
	if len(mobiles) == 1 {
		return target(mobiles[0]), nil
	}
	return ContactTarget{}, ambiguous("several numbers")
}

func messagePointers(page MessagePage) []*MessageView {
	views := make([]*MessageView, len(page.Items))
	for i := range page.Items {
		views[i] = &page.Items[i]
	}
	return views
}

// nameMessages adds contact names to results. Names are a convenience, so a
// failed lookup leaves the messages exactly as the repository returned them.
func nameMessages(ctx context.Context, contacts ContactRepository, principal Principal, messages []*MessageView) {
	if contacts == nil || !principal.HasGrant("contacts") || len(messages) == 0 {
		return
	}
	lookups := make([]ContactLookup, 0, len(messages))
	for _, message := range messages {
		lookups = append(lookups, ContactLookup{DeviceID: message.DeviceID, Address: message.AddressOriginal})
	}
	names, err := contacts.ContactNames(ctx, principal.UserID, principal.ClientID, lookups)
	if err != nil {
		return
	}
	for _, message := range messages {
		if ref, found := names[ContactLookup{DeviceID: message.DeviceID, Address: message.AddressOriginal}]; found {
			message.ContactName, message.ContactID = ref.DisplayName, ref.ContactID
		}
	}
}

// resolveRecipient turns a send request's addressing into the number to
// dial. A contact request fails rather than guess; a plain recipient is
// passed through and only labelled with a contact when exactly one matches.
func resolveRecipient(
	ctx context.Context, contacts ContactRepository, principal Principal, input sendSMSInput,
) (string, *SendContact, error) {
	contact, selector := strings.TrimSpace(input.Contact), strings.TrimSpace(input.ContactNumber)
	switch {
	case contact == "" && selector != "":
		return "", nil, codedError(errInvalidArgument, "contact_number requires contact")
	case contact != "" && strings.TrimSpace(input.Recipient) != "":
		return "", nil, codedError(errInvalidArgument, "provide either recipient or contact, not both")
	case contact == "" && strings.TrimSpace(input.Recipient) == "":
		return "", nil, codedError(errInvalidArgument, "recipient or contact is required")
	case contact == "":
		return input.Recipient, recipientContact(ctx, contacts, principal, input), nil
	case !principal.HasGrant("contacts"):
		return "", nil, missingGrant("contacts")
	case contacts == nil:
		return "", nil, codedError(errInvalidArgument, "contacts are not available on this gateway")
	}
	target, err := contacts.ResolveContact(ctx, principal.UserID, principal.ClientID, input.DeviceID, contact, selector)
	if err != nil {
		return "", nil, err
	}
	return target.Number, &SendContact{
		ContactID: target.ContactID, DisplayName: target.DisplayName, Number: target.Number, Label: target.Label,
	}, nil
}

func recipientContact(ctx context.Context, contacts ContactRepository, principal Principal, input sendSMSInput) *SendContact {
	if contacts == nil || !principal.HasGrant("contacts") {
		return nil
	}
	lookup := ContactLookup{DeviceID: input.DeviceID, Address: input.Recipient}
	names, err := contacts.ContactNames(ctx, principal.UserID, principal.ClientID, []ContactLookup{lookup})
	if err != nil {
		return nil
	}
	ref, found := names[lookup]
	if !found {
		return nil
	}
	return &SendContact{ContactID: ref.ContactID, DisplayName: ref.DisplayName, Number: input.Recipient}
}
