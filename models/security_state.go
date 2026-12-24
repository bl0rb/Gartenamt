package models

import (
	"database/sql"
	"errors"
	"time"

	"github.com/bl0rb/gartenamt/securestore"
)

const maxKeyReveals = 3

// Diese beiden Audit-Einträge halten den Fingerprint des betroffenen Schlüssels
// fest und binden damit Zähler und Bestätigung in app_security_state an ihn.
const (
	auditKeyRevealed     = "BACKUP_SCHLUESSEL_ANGEZEIGT"
	auditKeyAcknowledged = "BACKUP_SCHLUESSEL_GESICHERT"
)

// ErrRevealLimit meldet, dass der Schlüssel nicht noch einmal angezeigt wird.
var ErrRevealLimit = errors.New("anzeigelimit erreicht")

type BackupKeyState struct {
	Fingerprint      string
	Source           string
	RevealCount      int
	RevealsRemaining int
	Acknowledged     bool
	LastRevealAt     *time.Time
	// PreviousFingerprint ist gesetzt, wenn zuletzt ein anderer als der
	// hinterlegte Schlüssel angezeigt oder als gesichert bestätigt wurde.
	PreviousFingerprint string
}

// GetBackupKeyState liefert den Stand für den hinterlegten Schlüssel. Zähler und
// Bestätigung eines früheren Schlüssels gelten für ihn nicht.
func GetBackupKeyState() (*BackupKeyState, error) {
	return backupKeyState(DB)
}

func backupKeyState(db rowQuerier) (*BackupKeyState, error) {
	fingerprint, err := securestore.KeyFingerprint()
	if err != nil {
		return nil, err
	}
	state := &BackupKeyState{Fingerprint: fingerprint, Source: securestore.KeySource()}

	var lastReveal interface{}
	err = db.QueryRow(`SELECT key_reveal_count, key_acknowledged, key_last_reveal_at FROM app_security_state WHERE id = 1`).
		Scan(&state.RevealCount, &state.Acknowledged, &lastReveal)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}

	// Einträge ohne Fingerprint gibt es nicht; fehlt jeder Eintrag (Zähler aus
	// der Zeit vor dem Audit-Log), gilt der Stand für den hinterlegten Schlüssel.
	var recorded string
	err = db.QueryRow(`SELECT COALESCE(json_extract(new_values, '$.fingerprint'), '') FROM audit_log
		WHERE action IN (?, ?) ORDER BY id DESC LIMIT 1`, auditKeyRevealed, auditKeyAcknowledged).Scan(&recorded)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if recorded != "" && recorded != fingerprint {
		state.PreviousFingerprint = recorded
		state.RevealCount, state.Acknowledged, lastReveal = 0, false, nil
	}

	state.RevealsRemaining = max(0, maxKeyReveals-state.RevealCount)
	if ts, ok := toTimePointer(lastReveal); ok {
		state.LastRevealAt = ts
	}
	return state, nil
}

// updateBackupKeyState ändert den Stand und schreibt den Audit-Eintrag dazu in
// einer Transaktion: Ohne ihn wäre der Zähler keinem Schlüssel zuzuordnen.
func updateBackupKeyState(entry AuditLog, change func(*BackupKeyState) error) (*BackupKeyState, error) {
	tx, err := DB.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	// Der Schreibzugriff zuerst sperrt gleichzeitige Änderungen bis zum Commit
	// aus, sonst könnten zwei Anfragen denselben Zählerstand lesen.
	if _, err := tx.Exec(`INSERT INTO app_security_state (id, updated_at) VALUES (1, CURRENT_TIMESTAMP)
		ON CONFLICT(id) DO UPDATE SET updated_at = CURRENT_TIMESTAMP`); err != nil {
		return nil, err
	}
	state, err := backupKeyState(tx)
	if err != nil {
		return nil, err
	}
	if err := change(state); err != nil {
		return state, err
	}
	state.RevealsRemaining = max(0, maxKeyReveals-state.RevealCount)
	state.PreviousFingerprint = ""

	if _, err := tx.Exec(`UPDATE app_security_state SET key_reveal_count = ?, key_acknowledged = ?, key_last_reveal_at = ? WHERE id = 1`,
		state.RevealCount, state.Acknowledged, state.LastRevealAt); err != nil {
		return nil, err
	}
	entry.DatenNachher = map[string]interface{}{
		"fingerprint":          state.Fingerprint,
		"anzeigen_verbleibend": state.RevealsRemaining,
	}
	if err := entry.insert(tx); err != nil {
		return nil, err
	}
	return state, tx.Commit()
}

// RevealBackupKey zählt eine Anzeige und liefert den Schlüssel. entry trägt
// Akteur und Beschreibung des Audit-Eintrags. Bei ErrRevealLimit ist der
// unveränderte Stand gesetzt.
func RevealBackupKey(entry AuditLog) (string, *BackupKeyState, error) {
	keyValue, err := securestore.KeyBase64()
	if err != nil {
		return "", nil, err
	}

	entry.Aktion = auditKeyRevealed
	state, err := updateBackupKeyState(entry, func(state *BackupKeyState) error {
		if state.RevealCount >= maxKeyReveals {
			return ErrRevealLimit
		}
		now := time.Now().UTC()
		state.RevealCount++
		state.LastRevealAt = &now
		return nil
	})
	if err != nil {
		return "", state, err
	}
	return keyValue, state, nil
}

// AcknowledgeBackupKeySaved vermerkt, dass der hinterlegte Schlüssel gesichert ist.
func AcknowledgeBackupKeySaved(entry AuditLog) error {
	entry.Aktion = auditKeyAcknowledged
	_, err := updateBackupKeyState(entry, func(state *BackupKeyState) error {
		state.Acknowledged = true
		return nil
	})
	return err
}
