package models

import (
	"path/filepath"
	"testing"
)

func TestRechnungsadresseFolgtDenEinzelfeldern(t *testing.T) {
	lesefehlerTestDB(t, filepath.Join(t.TempDir(), "test.db"))
	speichern := func(p *Parzelle) string {
		t.Helper()
		if err := p.Save(); err != nil {
			t.Fatal(err)
		}
		stored, err := GetParzelleByID(p.ID)
		if err != nil {
			t.Fatal(err)
		}
		*p = *stored
		return stored.PaechterAdress
	}

	p := &Parzelle{Nummer: "1", PaechterStrasse: "Am Weg", PaechterHausnr: "3", PaechterPLZ: "22301", PaechterOrt: "Hamburg"}
	if got := speichern(p); got != "Am Weg 3, 22301 Hamburg" {
		t.Errorf("abgeleitet: %q", got)
	}
	p.PaechterStrasse, p.PaechterHausnr = "", ""
	if got := speichern(p); got != "22301 Hamburg" {
		t.Errorf("teilweise geleert: %q", got)
	}
	p.PaechterPLZ, p.PaechterOrt = "", " "
	if got := speichern(p); got != "" {
		t.Errorf("ganz geleert: %q", got)
	}

	// Alte Freitextadresse ohne Einzelfelder: bloßes Speichern erhält sie.
	alt := &Parzelle{Nummer: "2", PaechterAdress: "Postfach 12, Hamburg"}
	speichern(alt)
	alt.Telefon = "040"
	if got := speichern(alt); got != "Postfach 12, Hamburg" || alt.Telefon != "040" {
		t.Errorf("Freitextadresse nach dem Speichern: %q", got)
	}
}

// Einträge aus der Zeit vor dem Rechnungszeitraum bleiben lesbar und zählen
// nicht als Versand für einen Zeitraum.
func TestMailverlaufAusAltbestand(t *testing.T) {
	path := filepath.Join(t.TempDir(), "alt.db")
	altbestandAnlegen(t, path)
	lesefehlerTestDB(t, path)

	neu := EmailLog{ParzelleID: 1, Recipient: "a@b.de", Subject: "x", AttachmentTypes: "wasser", Monat: 3, Jahr: 2026, Status: EmailStatusSent}
	if err := neu.Save(); err != nil {
		t.Fatal(err)
	}
	neu.Status = EmailStatusFailed
	if err := neu.Save(); err != nil {
		t.Fatal(err)
	}
	if logs, err := GetEmailLogsByParzelleID(1); err != nil || len(logs) != 3 {
		t.Errorf("Mailverlauf: %+v, %v", logs, err)
	}
	if logs, err := GetVersendeteEmailLogs(1, 3, 2026); err != nil || len(logs) != 1 || logs[0].Status != EmailStatusSent {
		t.Errorf("versendet für 03/2026: %+v, %v", logs, err)
	}
	if logs, err := GetVersendeteEmailLogs(1, 0, 0); err != nil || len(logs) != 0 {
		t.Errorf("Altbestand einem Zeitraum zugeordnet: %+v, %v", logs, err)
	}
}
