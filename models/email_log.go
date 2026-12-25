package models

import "time"

// Status eines Mailversands. Bei "unconfirmed" ist die Nachricht übertragen,
// aber vom Mailserver nicht bestätigt - sie kann angekommen sein.
const (
	EmailStatusSent        = "sent"
	EmailStatusUnconfirmed = "unconfirmed"
	EmailStatusFailed      = "failed"
)

type EmailLog struct {
	ID              int       `json:"id"`
	ParzelleID      int       `json:"parzelle_id"`
	Recipient       string    `json:"recipient"`
	Subject         string    `json:"subject"`
	Message         string    `json:"message"`
	AttachmentTypes string    `json:"attachment_types"`
	Monat           int       `json:"monat,omitempty"` // Rechnungszeitraum, 0 = keiner oder nicht bekannt
	Jahr            int       `json:"jahr,omitempty"`
	Status          string    `json:"status"`
	ErrorMessage    string    `json:"error_message"`
	CreatedBy       string    `json:"created_by"`
	CreatedAt       time.Time `json:"created_at"`
}

func (l *EmailLog) Save() error {
	query := `INSERT INTO email_logs (parzelle_id, recipient, subject, message, attachment_types, monat, jahr, status, error_message, created_by)
	          VALUES (?, ?, ?, ?, ?, NULLIF(?, 0), NULLIF(?, 0), ?, ?, ?)`
	result, err := DB.Exec(query, l.ParzelleID, l.Recipient, l.Subject, l.Message, l.AttachmentTypes, l.Monat, l.Jahr, l.Status, l.ErrorMessage, l.CreatedBy)
	if err != nil {
		return err
	}

	id, _ := result.LastInsertId()
	l.ID = int(id)
	return nil
}

func GetEmailLogsByParzelleID(parzelleID int) ([]EmailLog, error) {
	return queryEmailLogs(`parzelle_id = ?`, parzelleID)
}

// GetVersendeteEmailLogs liefert die Mails, die eine Parzelle zu einem
// Rechnungszeitraum erhalten hat oder erhalten haben kann, neueste zuerst.
// Einträge aus der Zeit vor Schema-Version 6 kennen keinen Zeitraum und fehlen.
func GetVersendeteEmailLogs(parzelleID, monat, jahr int) ([]EmailLog, error) {
	return queryEmailLogs(`parzelle_id = ? AND monat = ? AND jahr = ? AND status IN (?, ?)`,
		parzelleID, monat, jahr, EmailStatusSent, EmailStatusUnconfirmed)
}

func queryEmailLogs(where string, args ...interface{}) ([]EmailLog, error) {
	query := `SELECT id, parzelle_id, recipient, subject, COALESCE(message, ''), COALESCE(attachment_types, ''), COALESCE(monat, 0), COALESCE(jahr, 0), status, COALESCE(error_message, ''), COALESCE(created_by, ''), created_at
		FROM email_logs
		WHERE ` + where + `
		ORDER BY created_at DESC`

	rows, err := DB.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	logs := make([]EmailLog, 0)
	for rows.Next() {
		var logEntry EmailLog
		if err := rows.Scan(&logEntry.ID, &logEntry.ParzelleID, &logEntry.Recipient, &logEntry.Subject, &logEntry.Message, &logEntry.AttachmentTypes, &logEntry.Monat, &logEntry.Jahr, &logEntry.Status, &logEntry.ErrorMessage, &logEntry.CreatedBy, &logEntry.CreatedAt); err != nil {
			return nil, err
		}
		logs = append(logs, logEntry)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	return logs, nil
}
