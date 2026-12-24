package models

import (
	"database/sql"
	"errors"
	"math"
	"path/filepath"
	"testing"
)

func lesefehlerTestDB(t *testing.T, path string) {
	t.Helper()
	db, err := InitDB(path)
	if err != nil {
		t.Fatalf("InitDB: %v", err)
	}
	t.Cleanup(func() { db.Close() })
}

func lesefehlerExec(t *testing.T, query string, args ...interface{}) {
	t.Helper()
	if _, err := DB.Exec(query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

// altbestandAnlegen erzeugt eine Datenbank aus der Zeit vor den Adress- und
// SMTP-Spalten. Die Spalten ergänzt erst die Migration - ohne Werte.
func altbestandAnlegen(t *testing.T, path string) {
	t.Helper()
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, stmt := range []string{
		`CREATE TABLE parzellen (id INTEGER PRIMARY KEY AUTOINCREMENT, nummer TEXT NOT NULL UNIQUE, groesse REAL NOT NULL, verein TEXT NOT NULL,
			paechter_name TEXT, email TEXT, telefon TEXT, notizen TEXT, kuendigung_datum DATETIME, erstellt_am DATETIME DEFAULT CURRENT_TIMESTAMP)`,
		`INSERT INTO parzellen (id, nummer, groesse, verein, paechter_name, telefon) VALUES (1, 'A1', 100, 'KGV', 'Muster', '123')`,
		`CREATE TABLE organization_settings (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, strasse TEXT, hausnummer TEXT, plz TEXT, ort TEXT,
			telefon TEXT, email TEXT, website TEXT, iban TEXT, bic TEXT, kontoinhaber TEXT, steuernummer TEXT, registernummer TEXT, logo_path TEXT,
			updated_at DATETIME DEFAULT CURRENT_TIMESTAMP, created_at DATETIME DEFAULT CURRENT_TIMESTAMP)`,
		`INSERT INTO organization_settings (name, iban) VALUES ('KGV Nord', 'DE00')`,
		`CREATE TABLE email_logs (id INTEGER PRIMARY KEY AUTOINCREMENT, parzelle_id INTEGER, recipient TEXT NOT NULL, subject TEXT NOT NULL,
			attachment_types TEXT, status TEXT NOT NULL, error_message TEXT, created_by TEXT, created_at DATETIME DEFAULT CURRENT_TIMESTAMP)`,
		`INSERT INTO email_logs (parzelle_id, recipient, subject, attachment_types, status, error_message, created_by) VALUES (1, 'a@b.de', 'x', '', 'sent', '', '')`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
}

func pruefeAltbestandLesbar(t *testing.T) {
	t.Helper()
	parzellen, err := GetAllParzellen()
	if err != nil || len(parzellen) != 1 || parzellen[0].PaechterName != "Muster" || parzellen[0].PaechterStrasse != "" {
		t.Errorf("GetAllParzellen = %+v, %v", parzellen, err)
	}
	if p, err := GetParzelleByID(1); err != nil || p.Telefon != "123" {
		t.Errorf("GetParzelleByID = %+v, %v", p, err)
	}
	if stats, err := GetAllParzellenMitStatistiken(); err != nil || len(stats) != 1 {
		t.Errorf("GetAllParzellenMitStatistiken = %+v, %v", stats, err)
	}
	org, err := GetOrganizationSettings()
	if err != nil || org.Name != "KGV Nord" || org.IBAN != "DE00" || org.SMTPPort != 465 || org.SMTPTLSMode != "tls" {
		t.Errorf("GetOrganizationSettings = %+v, %v", org, err)
	}
	if logs, err := GetEmailLogsByParzelleID(1); err != nil || len(logs) != 1 {
		t.Errorf("GetEmailLogsByParzelleID = %+v, %v", logs, err)
	}
}

func TestAltbestandOhneAdressspaltenBleibtLesbar(t *testing.T) {
	path := filepath.Join(t.TempDir(), "alt.db")
	altbestandAnlegen(t, path)
	lesefehlerTestDB(t, path)
	pruefeAltbestandLesbar(t)

	for _, query := range []string{
		`SELECT COUNT(*) FROM parzellen WHERE paechter_strasse IS NULL OR paechter_hausnr IS NULL OR paechter_plz IS NULL OR paechter_ort IS NULL OR paechter_adress IS NULL OR email IS NULL OR notizen IS NULL`,
		`SELECT COUNT(*) FROM organization_settings WHERE strasse IS NULL OR smtp_host IS NULL OR smtp_password_enc IS NULL OR logo_path IS NULL`,
		`SELECT COUNT(*) FROM email_logs WHERE message IS NULL`,
	} {
		var n int
		if err := DB.QueryRow(query).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s = %d, %v", query, n, err)
		}
	}
	var iban string
	if err := DB.QueryRow(`SELECT iban FROM organization_settings`).Scan(&iban); err != nil || iban != "DE00" {
		t.Errorf("Migration hat vorhandene Werte verändert: %q, %v", iban, err)
	}
}

// Die Lesepfade müssen auch dann halten, wenn nach der Migration wieder NULL
// auftaucht (z.B. durch extern veränderte Datenbanken).
func TestLesepfadeSindNullSicher(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	altbestandAnlegen(t, path)
	lesefehlerTestDB(t, path)
	lesefehlerExec(t, `UPDATE parzellen SET email=NULL, notizen=NULL, paechter_strasse=NULL, paechter_hausnr=NULL, paechter_plz=NULL, paechter_ort=NULL, paechter_adress=NULL, erstellt_am=NULL`)
	lesefehlerExec(t, `UPDATE organization_settings SET strasse=NULL, smtp_host=NULL, smtp_port=NULL, smtp_tls_mode=NULL, imap_port=NULL, imap_secure=NULL, updated_at=NULL`)
	lesefehlerExec(t, `UPDATE email_logs SET message=NULL, attachment_types=NULL, error_message=NULL, created_by=NULL`)
	lesefehlerExec(t, `INSERT INTO wasser (parzelle_id, monat, jahr, verbrauch, kosten) VALUES (1, 1, 2024, 1, 2)`)
	lesefehlerExec(t, `INSERT INTO strom (parzelle_id, monat, jahr, verbrauch, kosten) VALUES (1, 1, 2024, 1, 2)`)
	lesefehlerExec(t, `INSERT INTO inspektionen (id, parzelle_id, datum) VALUES (1, 1, '2024-01-01')`)
	lesefehlerExec(t, `INSERT INTO wertermittlungen (id, parzelle_id, datum) VALUES (1, 1, '2024-01-01')`)

	pruefeAltbestandLesbar(t)
	if records, err := GetWasserByParzelle(1); err != nil || len(records) != 1 {
		t.Errorf("GetWasserByParzelle = %+v, %v", records, err)
	}
	if records, err := GetStromByParzelle(1); err != nil || len(records) != 1 {
		t.Errorf("GetStromByParzelle = %+v, %v", records, err)
	}
	if _, err := GetInspektionByParzelleID(1); err != nil {
		t.Errorf("GetInspektionByParzelleID: %v", err)
	}
	if _, err := GetWertermittlungByParzelleID(1); err != nil {
		t.Errorf("GetWertermittlungByParzelleID: %v", err)
	}
	if _, err := GetAllInspektionen(); err != nil {
		t.Errorf("GetAllInspektionen: %v", err)
	}
	if _, err := GetAllWertermittlungen(); err != nil {
		t.Errorf("GetAllWertermittlungen: %v", err)
	}
}

func TestOrganizationSettingsMeldenLesefehler(t *testing.T) {
	lesefehlerTestDB(t, filepath.Join(t.TempDir(), "test.db"))

	// Noch nichts gespeichert: leere Einstellungen, kein Fehler.
	if org, err := GetOrganizationSettings(); err != nil || org.ID != 0 {
		t.Fatalf("ohne Datensatz: %+v, %v", org, err)
	}

	lesefehlerExec(t, `INSERT INTO organization_settings (name, iban, smtp_port, smtp_password_enc, imap_password_enc) VALUES ('KGV Nord', 'DE00', 'kaputt', NULL, 'geheim')`)
	if org, err := GetOrganizationSettings(); err == nil {
		t.Errorf("Lesefehler als leere Einstellungen gemeldet: %+v", org)
	}

	// Speichern behält das nicht übermittelte IMAP-Passwort auch dann, wenn
	// das SMTP-Passwort NULL ist.
	if err := (&OrganizationSettings{Name: "KGV Nord", IBAN: "DE00", SMTPPort: 465, IMAPPort: 993}).Save(); err != nil {
		t.Fatal(err)
	}
	var enc string
	if err := DB.QueryRow(`SELECT imap_password_enc FROM organization_settings`).Scan(&enc); err != nil || enc != "geheim" {
		t.Errorf("IMAP-Passwort nach dem Speichern = %q, %v", enc, err)
	}
}

func TestWertermittlungMeldetDefekteDetails(t *testing.T) {
	lesefehlerTestDB(t, filepath.Join(t.TempDir(), "test.db"))
	lesefehlerExec(t, `INSERT INTO parzellen (id, nummer, groesse, verein) VALUES (1, 'A1', 1, 'KGV')`)

	if _, err := GetWertermittlungByParzelleID(1); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("ohne Datensatz: %v, erwartet sql.ErrNoRows", err)
	}

	for _, wert := range []float64{math.Inf(1), math.NaN()} {
		w := &Wertermittlung{ParzelleID: 1, LaubeWert: 100}
		w.Details.Baulichkeiten = []BaulichkeitDetail{{Typ: "wege", Flaeche: wert}}
		if err := w.Save(); err == nil {
			t.Errorf("Details mit %v gespeichert", wert)
		}
		if err := (&Wertermittlung{ParzelleID: 1, LaubeWert: wert}).Save(); err == nil {
			t.Errorf("Laubewert %v gespeichert", wert)
		}
	}
	var n int
	if err := DB.QueryRow(`SELECT COUNT(*) FROM wertermittlungen`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d Wertermittlungen gespeichert, %v", n, err)
	}

	lesefehlerExec(t, `INSERT INTO wertermittlungen (id, parzelle_id, datum, details) VALUES (1, 1, '2024-01-01', '{kaputt')`)
	if _, err := GetWertermittlungByParzelleID(1); err == nil {
		t.Error("defekte Details ohne Fehlermeldung gelesen")
	}
	if _, err := GetWertermittlungByID(1); err == nil {
		t.Error("defekte Details ohne Fehlermeldung gelesen (ByID)")
	}

	lesefehlerExec(t, `INSERT INTO inspektionen (id, parzelle_id, datum, maengel) VALUES (1, 1, '2024-01-01', '[kaputt')`)
	if _, err := GetInspektionByParzelleID(1); err == nil {
		t.Error("defekte Mängelliste ohne Fehlermeldung gelesen")
	}
}

// Schlägt die Prüfung auf vorhandene Stammdaten fehl, muss der Start abbrechen.
func TestInsertDefaultDataMeldetLesefehler(t *testing.T) {
	lesefehlerTestDB(t, filepath.Join(t.TempDir(), "test.db"))
	lesefehlerExec(t, `DROP TABLE zieranpflanzungen`)
	if err := insertDefaultData(); err == nil {
		t.Error("fehlende Tabelle nicht gemeldet")
	}
}
