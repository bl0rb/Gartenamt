package models

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mattn/go-sqlite3"
)

var appStartedAt = time.Now()

// ParzelleStatistik für Admin-Übersicht
type ParzelleStatistik struct {
	Parzelle               *Parzelle  `json:"parzelle"`
	AnzahlInspektionen     int        `json:"anzahl_inspektionen"`
	AnzahlWertermittlungen int        `json:"anzahl_wertermittlungen"`
	AnzahlWasser           int        `json:"anzahl_wasser"`
	AnzahlStrom            int        `json:"anzahl_strom"`
	LetzteAktivitaet       *time.Time `json:"letzte_aktivitaet"`
	GesamtWert             float64    `json:"gesamt_wert"`
}

// AuditLog für Nachverfolgung von Admin-Aktionen.
// Die Feldnamen sind deutsch, die Spalten der Tabelle englisch - das Mapping
// steht in Save() und GetAuditLogs().
type AuditLog struct {
	ID           int         `json:"id"`
	Aktion       string      `json:"aktion"`
	Beschreibung string      `json:"beschreibung"`
	DatenVorher  interface{} `json:"daten_vorher"`
	DatenNachher interface{} `json:"daten_nachher"`
	Zeitstempel  time.Time   `json:"zeitstempel"`
	IPAdresse    string      `json:"ip_adresse"`
	BenutzerID   *int        `json:"benutzer_id,omitempty"`
	Benutzer     string      `json:"benutzer,omitempty"`
	UserAgent    string      `json:"user_agent,omitempty"`
}

// SystemInfo für Admin-Dashboard
type SystemInfo struct {
	DatabaseSize            int64      `json:"database_size"`
	AnzahlParzellen         int        `json:"anzahl_parzellen"`
	AnzahlInspektionen      int        `json:"anzahl_inspektionen"`
	AnzahlWertermittlungen  int        `json:"anzahl_wertermittlungen"`
	AnzahlObstarten         int        `json:"anzahl_obstarten"`
	AnzahlZieranpflanzungen int        `json:"anzahl_zieranpflanzungen"`
	LetztesBackup           *time.Time `json:"letztes_backup"`
	SystemStart             time.Time  `json:"system_start"`
}

// GetAllParzellenMitStatistiken lädt alle Parzellen samt Zahl der abhängigen
// Datensätze. Der Gesamtwert ist der der jüngsten Wertermittlung.
func GetAllParzellenMitStatistiken() ([]ParzelleStatistik, error) {
	query := `
		SELECT p.id, p.nummer, p.groesse, p.verein, COALESCE(p.paechter_name, ''), p.kuendigung_datum, p.erstellt_am,
		       (SELECT COUNT(*) FROM inspektionen i WHERE i.parzelle_id = p.id),
		       (SELECT COUNT(*) FROM wertermittlungen w WHERE w.parzelle_id = p.id),
		       (SELECT COUNT(*) FROM wasser wa WHERE wa.parzelle_id = p.id),
		       (SELECT COUNT(*) FROM strom st WHERE st.parzelle_id = p.id),
		       (SELECT i.datum FROM inspektionen i WHERE i.parzelle_id = p.id ORDER BY i.datum DESC, i.id DESC LIMIT 1),
		       (SELECT w.datum FROM wertermittlungen w WHERE w.parzelle_id = p.id ORDER BY w.datum DESC, w.id DESC LIMIT 1),
		       COALESCE((SELECT w.gesamt_wert FROM wertermittlungen w WHERE w.parzelle_id = p.id ORDER BY w.datum DESC, w.id DESC LIMIT 1), 0)
		FROM parzellen p
		ORDER BY p.nummer`

	rows, err := DB.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var parzellen []ParzelleStatistik
	for rows.Next() {
		var ps ParzelleStatistik
		var p Parzelle
		var kuendigungDatum, erstelltAm sql.NullTime
		// Unterabfragen haben keinen Spaltentyp, der Treiber liefert die
		// Datumswerte deshalb als Text.
		var letzteInspektion, letzteWertermittlung sql.NullString

		err := rows.Scan(&p.ID, &p.Nummer, &p.Groesse, &p.Verein, &p.PaechterName,
			&kuendigungDatum, &erstelltAm, &ps.AnzahlInspektionen, &ps.AnzahlWertermittlungen,
			&ps.AnzahlWasser, &ps.AnzahlStrom, &letzteInspektion, &letzteWertermittlung, &ps.GesamtWert)
		if err != nil {
			return nil, err
		}

		if kuendigungDatum.Valid {
			p.KuendigungDatum = &kuendigungDatum.Time
		}
		p.ErstelltAm = erstelltAm.Time

		for _, text := range []sql.NullString{letzteInspektion, letzteWertermittlung} {
			if !text.Valid {
				continue
			}
			datum, err := parseSQLiteTime(text.String)
			if err != nil {
				log.Printf("ERROR: Datum eines Protokolls der Parzelle %d ist nicht lesbar: %v", p.ID, err)
				continue
			}
			if ps.LetzteAktivitaet == nil || datum.After(*ps.LetzteAktivitaet) {
				ps.LetzteAktivitaet = &datum
			}
		}

		ps.Parzelle = &p
		parzellen = append(parzellen, ps)
	}
	return parzellen, rows.Err()
}

// parseSQLiteTime liest einen Zeitwert in den Schreibweisen, die der
// SQLite-Treiber selbst schreibt und versteht.
func parseSQLiteTime(text string) (time.Time, error) {
	text = strings.TrimSuffix(text, "Z")
	for _, format := range sqlite3.SQLiteTimestampFormats {
		if t, err := time.Parse(format, text); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("unbekanntes Zeitformat %q", text)
}

// InspektionUebersicht ist eine Zeile der Protokollübersicht.
type InspektionUebersicht struct {
	Inspektion     *Inspektion `json:"inspektion"`
	ParzelleNummer string      `json:"parzelle_nummer"`
	// AnzahlWertermittlungen zählt die verknüpften, die mit gelöscht werden.
	AnzahlWertermittlungen int `json:"anzahl_wertermittlungen"`
}

// Inspektionen-Funktionen erweitern
func GetAllInspektionen() ([]InspektionUebersicht, error) {
	query := `
		SELECT i.id, i.parzelle_id, i.datum, COALESCE(i.maengel, ''), i.auflagen_erfuellt, i.frist, COALESCE(i.weitere_auflagen, ''), i.keine_toiletten, i.erstellt_am,
		       p.nummer as parzelle_nummer, (SELECT COUNT(*) FROM wertermittlungen w WHERE w.inspektion_id = i.id)
		FROM inspektionen i
		JOIN parzellen p ON i.parzelle_id = p.id
		ORDER BY i.datum DESC`

	rows, err := DB.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var inspektionen []InspektionUebersicht

	for rows.Next() {
		var i Inspektion
		var maengelJSON string
		var frist sql.NullTime
		var parzelleNummer string
		var anzahlWertermittlungen int

		err := rows.Scan(&i.ID, &i.ParzelleID, &i.Datum, &maengelJSON,
			&i.AuflagenErfuellt, &frist, &i.WeitereAuflagen, &i.KeineToiletten, &i.ErstelltAm, &parzelleNummer, &anzahlWertermittlungen)
		if err != nil {
			return nil, err
		}

		if err := i.maengelLesen(maengelJSON); err != nil {
			// Die Übersicht bleibt benutzbar, ein defektes Protokoll darf
			// nicht alle anderen verdecken.
			log.Printf("ERROR: %v", err)
		}
		if frist.Valid {
			i.Frist = &frist.Time
		}

		inspektionen = append(inspektionen, InspektionUebersicht{
			Inspektion:             &i,
			ParzelleNummer:         parzelleNummer,
			AnzahlWertermittlungen: anzahlWertermittlungen,
		})
	}
	return inspektionen, rows.Err()
}

// Wertermittlungen-Funktionen erweitern
func GetAllWertermittlungen() ([]struct {
	Wertermittlung *Wertermittlung `json:"wertermittlung"`
	ParzelleNummer string          `json:"parzelle_nummer"`
}, error) {
	query := `
		SELECT w.id, w.parzelle_id, w.inspektion_id, w.datum, w.laube_wert, w.baulichkeiten_wert,
		       w.gemuese_wert, w.obst_wert, w.zier_wert, w.gesamt_wert, COALESCE(w.details, ''), w.erstellt_am,
		       p.nummer as parzelle_nummer
		FROM wertermittlungen w
		JOIN parzellen p ON w.parzelle_id = p.id
		ORDER BY w.datum DESC`

	rows, err := DB.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var wertermittlungen []struct {
		Wertermittlung *Wertermittlung `json:"wertermittlung"`
		ParzelleNummer string          `json:"parzelle_nummer"`
	}

	for rows.Next() {
		var w Wertermittlung
		var detailsJSON string
		var inspektionID sql.NullInt64
		var parzelleNummer string

		err := rows.Scan(&w.ID, &w.ParzelleID, &inspektionID, &w.Datum, &w.LaubeWert,
			&w.BaulichkeitenWert, &w.GemuseWert, &w.ObstWert, &w.ZierWert, &w.GesamtWert,
			&detailsJSON, &w.ErstelltAm, &parzelleNummer)
		if err != nil {
			return nil, err
		}

		if inspektionID.Valid {
			id := int(inspektionID.Int64)
			w.InspektionID = &id
		}
		if err := w.detailsLesen(detailsJSON); err != nil {
			// siehe GetAllInspektionen
			log.Printf("ERROR: %v", err)
		}

		wertermittlungen = append(wertermittlungen, struct {
			Wertermittlung *Wertermittlung `json:"wertermittlung"`
			ParzelleNummer string          `json:"parzelle_nummer"`
		}{
			Wertermittlung: &w,
			ParzelleNummer: parzelleNummer,
		})
	}
	return wertermittlungen, rows.Err()
}

// Lösch-Funktionen
func GetInspektionByID(id int) (*Inspektion, error) {
	query := `SELECT id, parzelle_id, datum, COALESCE(maengel, ''), auflagen_erfuellt, frist, COALESCE(weitere_auflagen, ''), keine_toiletten, erstellt_am
              FROM inspektionen WHERE id = ?`
	row := DB.QueryRow(query, id)

	var i Inspektion
	var maengelJSON string
	var frist sql.NullTime

	err := row.Scan(&i.ID, &i.ParzelleID, &i.Datum, &maengelJSON, &i.AuflagenErfuellt, &frist, &i.WeitereAuflagen, &i.KeineToiletten, &i.ErstelltAm)
	if err != nil {
		return nil, err
	}

	if err := i.maengelLesen(maengelJSON); err != nil {
		return nil, err
	}
	if frist.Valid {
		i.Frist = &frist.Time
	}

	return &i, nil
}

func GetWertermittlungByID(id int) (*Wertermittlung, error) {
	query := `SELECT id, parzelle_id, inspektion_id, datum, laube_wert, baulichkeiten_wert, 
              gemuese_wert, obst_wert, zier_wert, gesamt_wert, COALESCE(details, ''), erstellt_am
              FROM wertermittlungen WHERE id = ?`
	row := DB.QueryRow(query, id)

	var w Wertermittlung
	var detailsJSON string
	var inspektionID sql.NullInt64

	err := row.Scan(&w.ID, &w.ParzelleID, &inspektionID, &w.Datum, &w.LaubeWert,
		&w.BaulichkeitenWert, &w.GemuseWert, &w.ObstWert, &w.ZierWert, &w.GesamtWert,
		&detailsJSON, &w.ErstelltAm)
	if err != nil {
		return nil, err
	}

	if inspektionID.Valid {
		id := int(inspektionID.Int64)
		w.InspektionID = &id
	}
	if err := w.detailsLesen(detailsJSON); err != nil {
		return nil, err
	}

	return &w, nil
}

func GetWertermittlungenByInspektionID(inspektionID int) ([]Wertermittlung, error) {
	query := `SELECT id, parzelle_id, inspektion_id, datum, laube_wert, baulichkeiten_wert, 
              gemuese_wert, obst_wert, zier_wert, gesamt_wert, COALESCE(details, ''), erstellt_am
              FROM wertermittlungen WHERE inspektion_id = ?`
	rows, err := DB.Query(query, inspektionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var wertermittlungen []Wertermittlung
	for rows.Next() {
		var w Wertermittlung
		var detailsJSON string
		var inspektionIDNull sql.NullInt64

		err := rows.Scan(&w.ID, &w.ParzelleID, &inspektionIDNull, &w.Datum, &w.LaubeWert,
			&w.BaulichkeitenWert, &w.GemuseWert, &w.ObstWert, &w.ZierWert, &w.GesamtWert,
			&detailsJSON, &w.ErstelltAm)
		if err != nil {
			return nil, err
		}

		if inspektionIDNull.Valid {
			id := int(inspektionIDNull.Int64)
			w.InspektionID = &id
		}
		if err := w.detailsLesen(detailsJSON); err != nil {
			return nil, err
		}
		wertermittlungen = append(wertermittlungen, w)
	}
	return wertermittlungen, rows.Err()
}

// GeloeschteDaten beschreibt, was zusammen mit einem Datensatz gelöscht wurde.
type GeloeschteDaten struct {
	Inspektionen         int     `json:"inspektionen"`
	Wertermittlungen     int     `json:"wertermittlungen"`
	WertermittlungenWert float64 `json:"wertermittlungen_wert"`
	Wasser               int     `json:"wasser"`
	WasserKosten         float64 `json:"wasser_kosten"`
	Strom                int     `json:"strom"`
	StromKosten          float64 `json:"strom_kosten"`
}

// deleteReturning löscht und liefert Anzahl und Betragssumme genau der
// gelöschten Zeilen. query muss mit RETURNING einen Betrag je Zeile liefern.
func deleteReturning(tx *sql.Tx, anzahl *int, summe *float64, query string, id int) error {
	rows, err := tx.Query(query, id)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var betrag float64
		if err := rows.Scan(&betrag); err != nil {
			return err
		}
		*anzahl++
		*summe += betrag
	}
	return rows.Err()
}

// DeleteParzelle löscht eine Parzelle samt Protokollen und Abrechnungsdaten in
// einer Transaktion. sql.ErrNoRows, wenn es sie nicht gibt.
func DeleteParzelle(id int) (GeloeschteDaten, error) {
	var g GeloeschteDaten
	tx, err := DB.Begin()
	if err != nil {
		return g, err
	}
	defer tx.Rollback()

	var ohneBetrag float64
	for _, step := range []struct {
		query  string
		anzahl *int
		summe  *float64
	}{
		{"DELETE FROM wasser WHERE parzelle_id = ? RETURNING kosten", &g.Wasser, &g.WasserKosten},
		{"DELETE FROM strom WHERE parzelle_id = ? RETURNING kosten", &g.Strom, &g.StromKosten},
		{"DELETE FROM wertermittlungen WHERE parzelle_id = ? RETURNING gesamt_wert", &g.Wertermittlungen, &g.WertermittlungenWert},
		{"DELETE FROM inspektionen WHERE parzelle_id = ? RETURNING 0", &g.Inspektionen, &ohneBetrag},
	} {
		if err := deleteReturning(tx, step.anzahl, step.summe, step.query, id); err != nil {
			return g, err
		}
	}
	if err := tx.QueryRow("DELETE FROM parzellen WHERE id = ? RETURNING id", id).Scan(new(int)); err != nil {
		return g, err
	}
	return g, tx.Commit()
}

// DeleteInspektion löscht eine Inspektion samt der mit ihr verknüpften
// Wertermittlungen in einer Transaktion. sql.ErrNoRows, wenn es sie nicht gibt.
func DeleteInspektion(id int) (GeloeschteDaten, error) {
	var g GeloeschteDaten
	tx, err := DB.Begin()
	if err != nil {
		return g, err
	}
	defer tx.Rollback()

	if err := deleteReturning(tx, &g.Wertermittlungen, &g.WertermittlungenWert,
		"DELETE FROM wertermittlungen WHERE inspektion_id = ? RETURNING gesamt_wert", id); err != nil {
		return g, err
	}
	if err := tx.QueryRow("DELETE FROM inspektionen WHERE id = ? RETURNING id", id).Scan(new(int)); err != nil {
		return g, err
	}
	return g, tx.Commit()
}

func DeleteWertermittlung(id int) error {
	query := `DELETE FROM wertermittlungen WHERE id = ?`
	_, err := DB.Exec(query, id)
	return err
}

// Audit-Log Funktionen
func (a *AuditLog) Save() error {
	return a.insert(DB)
}

// insert speichert den Eintrag über DB oder innerhalb einer Transaktion.
func (a *AuditLog) insert(db interface {
	Exec(query string, args ...interface{}) (sql.Result, error)
}) error {
	datenVorherJSON, _ := json.Marshal(a.DatenVorher)
	datenNachherJSON, _ := json.Marshal(a.DatenNachher)

	query := `INSERT INTO audit_log (user_id, username, action, description, old_values, new_values, ip_address, user_agent, timestamp)
              VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`
	result, err := db.Exec(query, a.BenutzerID, a.Benutzer, a.Aktion, a.Beschreibung,
		string(datenVorherJSON), string(datenNachherJSON), a.IPAdresse, a.UserAgent, a.Zeitstempel)
	if err != nil {
		return err
	}
	id, _ := result.LastInsertId()
	a.ID = int(id)
	return nil
}

func GetAuditLogs(limit int) ([]AuditLog, error) {
	query := `SELECT id, action, COALESCE(description, ''), COALESCE(old_values, ''), COALESCE(new_values, ''),
                     timestamp, COALESCE(ip_address, ''), user_id, COALESCE(username, ''), COALESCE(user_agent, '')
              FROM audit_log ORDER BY timestamp DESC, id DESC LIMIT ?`
	rows, err := DB.Query(query, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var auditLogs []AuditLog
	for rows.Next() {
		var a AuditLog
		var datenVorherJSON, datenNachherJSON string
		var benutzerID sql.NullInt64

		err := rows.Scan(&a.ID, &a.Aktion, &a.Beschreibung, &datenVorherJSON,
			&datenNachherJSON, &a.Zeitstempel, &a.IPAdresse, &benutzerID, &a.Benutzer, &a.UserAgent)
		if err != nil {
			return nil, err
		}

		json.Unmarshal([]byte(datenVorherJSON), &a.DatenVorher)
		json.Unmarshal([]byte(datenNachherJSON), &a.DatenNachher)
		if benutzerID.Valid {
			id := int(benutzerID.Int64)
			a.BenutzerID = &id
		}

		auditLogs = append(auditLogs, a)
	}
	return auditLogs, rows.Err()
}

// Backup-Funktionen
func CreateDatabaseBackup() (string, error) {
	backupFile, err := CreateEncryptedDatabaseBackup()
	if err != nil {
		return "", err
	}

	log.Printf("Verschluesseltes Backup erstellt: %s", backupFile)
	return backupFile, nil
}

// System-Informations-Funktionen
func GetSystemInfo() (SystemInfo, error) {
	var info SystemInfo
	info.SystemStart = appStartedAt

	// Datenbank-Größe
	if stat, err := os.Stat(databaseFilePath()); err == nil {
		info.DatabaseSize = stat.Size()
	}

	// Anzahl Einträge zählen
	for _, zaehler := range []struct {
		query string
		ziel  *int
	}{
		{"SELECT COUNT(*) FROM parzellen", &info.AnzahlParzellen},
		{"SELECT COUNT(*) FROM inspektionen", &info.AnzahlInspektionen},
		{"SELECT COUNT(*) FROM wertermittlungen", &info.AnzahlWertermittlungen},
		{"SELECT COUNT(*) FROM obstarten WHERE aktiv = TRUE", &info.AnzahlObstarten},
		{"SELECT COUNT(*) FROM zieranpflanzungen WHERE aktiv = TRUE", &info.AnzahlZieranpflanzungen},
	} {
		if err := DB.QueryRow(zaehler.query).Scan(zaehler.ziel); err != nil {
			return SystemInfo{}, err
		}
	}

	// Letztes Backup prüfen
	files := []string{}
	if encryptedFiles, err := filepath.Glob("backups/kleingarten_backup_*.kgbak"); err == nil {
		files = append(files, encryptedFiles...)
	}
	if legacyFiles, err := filepath.Glob("backups/kleingarten_backup_*.db"); err == nil {
		files = append(files, legacyFiles...)
	}

	if len(files) > 0 {
		// Neueste Backup-Datei finden
		var neuesteDatei string
		var neuesteZeit time.Time
		for _, file := range files {
			if stat, err := os.Stat(file); err == nil {
				if stat.ModTime().After(neuesteZeit) {
					neuesteZeit = stat.ModTime()
					neuesteDatei = file
				}
			}
		}
		if neuesteDatei != "" {
			info.LetztesBackup = &neuesteZeit
		}
	}

	return info, nil
}
