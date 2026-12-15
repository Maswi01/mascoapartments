package sms

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
)

const (
	StatusSent   = "Sent"
	StatusFailed = "Failed"
)

var eastAfrica = time.FixedZone("EAT", 3*60*60)

// Invoice reminders go out relative to the due date (days overdue, so negative
// means before it); contract notices go out this many days before the end date.
var (
	invoiceOffsets  = []int{14, 7, 1, 0, -3}
	contractOffsets = []int{60, 30, 7}
)

type Log struct {
	ID         uint64    `json:"id"`
	TenantID   uint64    `json:"tenant_id"`
	TenantName string    `json:"tenant_name"`
	Phone      string    `json:"phone"`
	Kind       string    `json:"kind"`
	Message    string    `json:"message"`
	Status     string    `json:"status"`
	Error      string    `json:"error,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
}

type Service struct {
	db           *sql.DB
	client       *Client
	reminderHour int
}

func NewService(db *sql.DB, client *Client, reminderHour int) (*Service, error) {
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS sms_log (
		id BIGINT UNSIGNED AUTO_INCREMENT PRIMARY KEY,
		tenant_id BIGINT UNSIGNED NULL,
		phone VARCHAR(20) NOT NULL,
		kind VARCHAR(30) NOT NULL,
		dedupe_key VARCHAR(100) NULL,
		message TEXT NOT NULL,
		status VARCHAR(20) NOT NULL,
		provider_response TEXT NULL,
		error VARCHAR(255) NULL,
		created_at DATETIME NOT NULL,
		UNIQUE KEY uq_sms_dedupe (dedupe_key),
		INDEX idx_sms_created (created_at)
	)`); err != nil {
		return nil, fmt.Errorf("ensure sms_log table: %w", err)
	}
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS sms_templates (
		kind VARCHAR(30) PRIMARY KEY,
		body TEXT NOT NULL,
		updated_at DATETIME NOT NULL
	)`); err != nil {
		return nil, fmt.Errorf("ensure sms_templates table: %w", err)
	}
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS sms_settings (
		name VARCHAR(40) PRIMARY KEY,
		value VARCHAR(100) NOT NULL
	)`); err != nil {
		return nil, fmt.Errorf("ensure sms_settings table: %w", err)
	}
	if reminderHour < 0 || reminderHour > 23 {
		reminderHour = 8
	}
	return &Service{db: db, client: client, reminderHour: reminderHour}, nil
}

func (s *Service) Enabled() bool { return s.client.Enabled() }

// deliver records and sends one message. A non-empty dedupeKey guarantees the
// same event is never texted twice; a failed attempt is retried on the next run.
func (s *Service) deliver(tenantID uint64, rawPhone, kind, dedupeKey, message string) error {
	phone, ok := NormalizePhone(rawPhone)
	if !ok {
		return errors.New("tenant has no valid phone number")
	}
	if !s.Enabled() {
		return errors.New("sms is not configured")
	}
	var key interface{}
	if dedupeKey != "" {
		key = dedupeKey
		var existing string
		err := s.db.QueryRow(`SELECT status FROM sms_log WHERE dedupe_key = ?`, dedupeKey).Scan(&existing)
		if err == nil && existing == StatusSent {
			return nil
		}
		if err == nil {
			_, _ = s.db.Exec(`DELETE FROM sms_log WHERE dedupe_key = ?`, dedupeKey)
		}
	}
	response, sendErr := s.client.Send(phone, message, kind)
	status, errText := StatusSent, ""
	if sendErr != nil {
		status, errText = StatusFailed, sendErr.Error()
	}
	if _, err := s.db.Exec(`INSERT INTO sms_log (tenant_id, phone, kind, dedupe_key, message, status, provider_response, error, created_at) VALUES (NULLIF(?, 0), ?, ?, ?, ?, ?, ?, NULLIF(?, ''), ?)`, tenantID, phone, kind, key, message, status, response, errText, time.Now()); err != nil {
		log.Printf("sms log: %v", err)
	}
	return sendErr
}

func (s *Service) tenantContact(tenantID uint64) (name, phone string, err error) {
	err = s.db.QueryRow(`SELECT COALESCE(NULLIF(full_name, ''), company_name, ''), COALESCE(phone, '') FROM tenants WHERE id = ?`, tenantID).Scan(&name, &phone)
	return
}

func money(value float64) string {
	whole := fmt.Sprintf("%.0f", value)
	var out strings.Builder
	for i, digit := range whole {
		if i > 0 && (len(whole)-i)%3 == 0 {
			out.WriteByte(',')
		}
		out.WriteRune(digit)
	}
	return "TSh " + out.String()
}

// Settings control the automatic messages. They start switched off so that
// importing existing contracts and invoices never texts tenants unexpectedly.
type Settings struct {
	AutoEnabled bool   `json:"auto_enabled"`
	StartDate   string `json:"start_date"`
}

func (s *Service) GetSettings() Settings {
	settings := Settings{}
	rows, err := s.db.Query(`SELECT name, value FROM sms_settings`)
	if err != nil {
		return settings
	}
	defer rows.Close()
	for rows.Next() {
		var name, value string
		if rows.Scan(&name, &value) != nil {
			continue
		}
		switch name {
		case "auto_enabled":
			settings.AutoEnabled = value == "1"
		case "start_date":
			settings.StartDate = value
		}
	}
	return settings
}

func (s *Service) SaveSettings(settings Settings) error {
	if settings.StartDate != "" {
		if _, err := time.Parse("2006-01-02", settings.StartDate); err != nil {
			return errors.New("start date must look like 2026-01-31")
		}
	}
	enabled := "0"
	if settings.AutoEnabled {
		enabled = "1"
	}
	for name, value := range map[string]string{"auto_enabled": enabled, "start_date": settings.StartDate} {
		if _, err := s.db.Exec(`INSERT INTO sms_settings (name, value) VALUES (?, ?) ON DUPLICATE KEY UPDATE value = VALUES(value)`, name, value); err != nil {
			return fmt.Errorf("save sms settings: %w", err)
		}
	}
	return nil
}

// PaymentReceived texts a receipt for a just-recorded payment.
func (s *Service) PaymentReceived(paymentID uint64) {
	if !s.Enabled() || !s.GetSettings().AutoEnabled {
		return
	}
	var (
		tenantID, invoiceID   uint64
		amount, invoiceAmount float64
		unit, invoiceNumber   string
	)
	err := s.db.QueryRow(`SELECT p.tenant_id, p.invoice_id, p.amount, i.amount, u.unit_number, i.invoice_number
		FROM payments p JOIN invoices i ON i.id = p.invoice_id JOIN units u ON u.id = p.unit_id WHERE p.id = ?`, paymentID).Scan(&tenantID, &invoiceID, &amount, &invoiceAmount, &unit, &invoiceNumber)
	if err != nil {
		log.Printf("sms receipt lookup: %v", err)
		return
	}
	var paid float64
	if err := s.db.QueryRow(`SELECT COALESCE(SUM(amount), 0) FROM payments WHERE invoice_id = ?`, invoiceID).Scan(&paid); err != nil {
		log.Printf("sms receipt balance: %v", err)
		return
	}
	name, phone, err := s.tenantContact(tenantID)
	if err != nil {
		return
	}
	message := s.render("receipt", map[string]string{"name": name, "amount": money(amount), "room": unit, "invoice": invoiceNumber, "balance": money(invoiceAmount - paid)})
	if err := s.deliver(tenantID, phone, "receipt", fmt.Sprintf("receipt-%d", paymentID), message); err != nil {
		log.Printf("sms receipt: %v", err)
	}
}

// RunReminders sends any invoice and contract reminders that are due today.
func (s *Service) RunReminders() {
	settings := s.GetSettings()
	if !s.Enabled() || !settings.AutoEnabled {
		return
	}
	now := time.Now().In(eastAfrica)
	if now.Hour() < s.reminderHour {
		return
	}
	today := now.Format("2006-01-02")
	s.invoiceReminders(today, settings.StartDate)
	s.contractReminders(today, settings.StartDate)
}

// pickOffset matches a reminder step that is reached today or was missed by at
// most a day, so downtime doesn't back-fill every earlier step at once.
func pickOffset(days int, offsets []int) (int, bool) {
	for _, offset := range offsets {
		if days >= offset && days <= offset+1 {
			return offset, true
		}
	}
	return 0, false
}

func dateOnly(value string) string {
	if len(value) > 10 {
		return value[:10]
	}
	return value
}

// startFilter limits reminders to records created on or after the go-live date.
func startFilter(column, startDate string) (string, []interface{}) {
	if startDate == "" {
		return "", nil
	}
	return " AND " + column + " >= ?", []interface{}{startDate}
}

func (s *Service) invoiceReminders(today, startDate string) {
	filter, extra := startFilter("i.created_at", startDate)
	rows, err := s.db.Query(`SELECT i.id, i.tenant_id, i.invoice_number, i.amount, DATEDIFF(?, i.due_date), CAST(i.due_date AS CHAR), u.unit_number,
		COALESCE((SELECT SUM(p.amount) FROM payments p WHERE p.invoice_id = i.id), 0)
		FROM invoices i JOIN units u ON u.id = i.unit_id WHERE i.status <> 'Paid' AND i.status <> 'Cancelled'`+filter, append([]interface{}{today}, extra...)...)
	if err != nil {
		log.Printf("sms invoice reminders: %v", err)
		return
	}
	type item struct {
		id, tenantID      uint64
		number, due, unit string
		amount, paid      float64
		overdue           int
	}
	var items []item
	for rows.Next() {
		var it item
		if rows.Scan(&it.id, &it.tenantID, &it.number, &it.amount, &it.overdue, &it.due, &it.unit, &it.paid) == nil {
			items = append(items, it)
		}
	}
	rows.Close()
	for _, it := range items {
		balance := it.amount - it.paid
		offset, ok := pickOffset(it.overdue, invoiceOffsets)
		if balance <= 0 || !ok {
			continue
		}
		name, phone, err := s.tenantContact(it.tenantID)
		if err != nil {
			continue
		}
		due := dateOnly(it.due)
		kind := "invoice_overdue"
		switch {
		case offset < 0:
			kind = "invoice_before"
		case offset == 0:
			kind = "invoice_due"
		}
		message := s.render(kind, map[string]string{"name": name, "invoice": it.number, "room": it.unit, "balance": money(balance), "due_date": due})
		if err := s.deliver(it.tenantID, phone, "invoice", fmt.Sprintf("inv-%d-%d", it.id, offset), message); err != nil {
			log.Printf("sms invoice %d: %v", it.id, err)
		}
	}
}

func (s *Service) contractReminders(today, startDate string) {
	filter, extra := startFilter("c.created_at", startDate)
	rows, err := s.db.Query(`SELECT c.id, c.tenant_id, DATEDIFF(c.end_date, ?), CAST(c.end_date AS CHAR), u.unit_number
		FROM contracts c JOIN units u ON u.id = c.unit_id WHERE c.status = 'Active' AND c.end_date IS NOT NULL`+filter, append([]interface{}{today}, extra...)...)
	if err != nil {
		log.Printf("sms contract reminders: %v", err)
		return
	}
	type item struct {
		id, tenantID uint64
		daysLeft     int
		end, unit    string
	}
	var items []item
	for rows.Next() {
		var it item
		if rows.Scan(&it.id, &it.tenantID, &it.daysLeft, &it.end, &it.unit) == nil {
			items = append(items, it)
		}
	}
	rows.Close()
	for _, it := range items {
		threshold := 0
		for _, offset := range contractOffsets {
			if it.daysLeft <= offset && it.daysLeft >= offset-1 {
				threshold = offset
				break
			}
		}
		if threshold == 0 {
			continue
		}
		name, phone, err := s.tenantContact(it.tenantID)
		if err != nil {
			continue
		}
		message := s.render("contract_expiry", map[string]string{"name": name, "room": it.unit, "end_date": dateOnly(it.end), "days": fmt.Sprint(it.daysLeft)})
		if err := s.deliver(it.tenantID, phone, "contract", fmt.Sprintf("con-%d-%d", it.id, threshold), message); err != nil {
			log.Printf("sms contract %d: %v", it.id, err)
		}
	}
}

// SendNotice texts a custom message to the given tenants, or to every tenant in
// a building when tenantIDs is empty. It returns how many messages were queued.
func (s *Service) SendNotice(buildingID uint64, tenantIDs []uint64, message string) (int, error) {
	message = strings.TrimSpace(message)
	if message == "" {
		return 0, errors.New("message is required")
	}
	if len(message) > 600 {
		return 0, errors.New("message is too long (max 600 characters)")
	}
	if !s.Enabled() {
		return 0, errors.New("sms is not configured")
	}
	if buildingID == 0 && len(tenantIDs) == 0 {
		return 0, errors.New("choose a building or tenants")
	}
	query := `SELECT id, COALESCE(phone, '') FROM tenants WHERE 1 = 1`
	args := []interface{}{}
	if buildingID != 0 {
		query += ` AND building_id = ?`
		args = append(args, buildingID)
	}
	if len(tenantIDs) > 0 {
		query += ` AND id IN (?` + strings.Repeat(`,?`, len(tenantIDs)-1) + `)`
		for _, id := range tenantIDs {
			args = append(args, id)
		}
	}
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return 0, fmt.Errorf("load tenants: %w", err)
	}
	type target struct {
		id    uint64
		phone string
	}
	var targets []target
	for rows.Next() {
		var t target
		if rows.Scan(&t.id, &t.phone) == nil {
			if _, ok := NormalizePhone(t.phone); ok {
				targets = append(targets, t)
			}
		}
	}
	rows.Close()
	if len(targets) == 0 {
		return 0, errors.New("no recipients with a valid phone number")
	}
	go func() {
		for _, t := range targets {
			if err := s.deliver(t.id, t.phone, "notice", "", message); err != nil {
				log.Printf("sms notice to tenant %d: %v", t.id, err)
			}
		}
	}()
	return len(targets), nil
}

func (s *Service) ListLogs(limit int) ([]Log, error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	rows, err := s.db.Query(`SELECT l.id, COALESCE(l.tenant_id, 0), COALESCE(NULLIF(t.full_name, ''), t.company_name, ''), l.phone, l.kind, l.message, l.status, COALESCE(l.error, ''), l.created_at
		FROM sms_log l LEFT JOIN tenants t ON t.id = l.tenant_id ORDER BY l.created_at DESC, l.id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("list sms log: %w", err)
	}
	defer rows.Close()
	logs := make([]Log, 0)
	for rows.Next() {
		var entry Log
		if err := rows.Scan(&entry.ID, &entry.TenantID, &entry.TenantName, &entry.Phone, &entry.Kind, &entry.Message, &entry.Status, &entry.Error, &entry.CreatedAt); err != nil {
			return nil, err
		}
		logs = append(logs, entry)
	}
	return logs, rows.Err()
}

// Template describes one automatic message the admin can reword in any language.
type Template struct {
	Kind         string   `json:"kind"`
	Label        string   `json:"label"`
	Body         string   `json:"body"`
	Placeholders []string `json:"placeholders"`
}

type templateDefault struct {
	label        string
	body         string
	placeholders []string
}

var templateOrder = []string{"receipt", "invoice_before", "invoice_due", "invoice_overdue", "contract_expiry"}

var templateDefaults = map[string]templateDefault{
	"receipt":         {"Payment receipt", "Masco Real Estate: Dear {name}, we received {amount} for room {room} (invoice {invoice}). Balance: {balance}. Thank you.", []string{"name", "amount", "room", "invoice", "balance"}},
	"invoice_before":  {"Rent reminder (before due date)", "Masco Real Estate: Dear {name}, rent invoice {invoice} for room {room} of {balance} is due on {due_date}. Kindly pay on time.", []string{"name", "invoice", "room", "balance", "due_date"}},
	"invoice_due":     {"Rent reminder (due today)", "Masco Real Estate: Dear {name}, rent invoice {invoice} for room {room} of {balance} is due today. Kindly pay today.", []string{"name", "invoice", "room", "balance"}},
	"invoice_overdue": {"Overdue invoice", "Masco Real Estate: Dear {name}, rent invoice {invoice} for room {room} is overdue since {due_date}. Outstanding: {balance}. Please pay as soon as possible.", []string{"name", "invoice", "room", "balance", "due_date"}},
	"contract_expiry": {"Lease expiry notice", "Masco Real Estate: Dear {name}, your lease for room {room} ends on {end_date} ({days} days left). Please contact us to renew.", []string{"name", "room", "end_date", "days"}},
}

func (s *Service) templateBody(kind string) string {
	var body string
	if err := s.db.QueryRow(`SELECT body FROM sms_templates WHERE kind = ?`, kind).Scan(&body); err == nil && strings.TrimSpace(body) != "" {
		return body
	}
	return templateDefaults[kind].body
}

func (s *Service) render(kind string, values map[string]string) string {
	body := s.templateBody(kind)
	for key, value := range values {
		body = strings.ReplaceAll(body, "{"+key+"}", value)
	}
	return body
}

func (s *Service) ListTemplates() []Template {
	templates := make([]Template, 0, len(templateOrder))
	for _, kind := range templateOrder {
		def := templateDefaults[kind]
		templates = append(templates, Template{Kind: kind, Label: def.label, Body: s.templateBody(kind), Placeholders: def.placeholders})
	}
	return templates
}

// SaveTemplate stores new wording; an empty body restores the default.
func (s *Service) SaveTemplate(kind, body string) error {
	if _, ok := templateDefaults[kind]; !ok {
		return errors.New("unknown message type")
	}
	body = strings.TrimSpace(body)
	if len(body) > 600 {
		return errors.New("message is too long (max 600 characters)")
	}
	if body == "" {
		_, err := s.db.Exec(`DELETE FROM sms_templates WHERE kind = ?`, kind)
		return err
	}
	_, err := s.db.Exec(`INSERT INTO sms_templates (kind, body, updated_at) VALUES (?, ?, ?) ON DUPLICATE KEY UPDATE body = VALUES(body), updated_at = VALUES(updated_at)`, kind, body, time.Now())
	return err
}
