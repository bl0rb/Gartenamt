package models

import (
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// PaechterNichtErfasst steht überall dort, wo ein Vorgang keinen Pächter
// kennt: im Altbestand und bei Parzellen, die gerade keinen Pächter haben.
const PaechterNichtErfasst = "Pächter nicht erfasst"

// PaechterStand ist die Momentaufnahme der Pächterdaten, die Ablesungen,
// Inspektionen und Wertermittlungen beim Anlegen mitspeichern. Rechnungen,
// Protokolle und Mails richten sich danach und nicht nach dem heutigen Pächter
// der Parzelle (Eigentümer-Entscheidung). nil heißt "nicht erfasst" und wird nie
// stillschweigend durch den heutigen Pächter ersetzt.
type PaechterStand struct {
	Name    string `json:"name"`
	Adresse string `json:"adresse"`
	Email   string `json:"email"`
}

// Anzeige liefert den Namen oder den Hinweis, dass keiner erfasst ist.
func (s *PaechterStand) Anzeige() string {
	if s == nil {
		return PaechterNichtErfasst
	}
	return s.Name
}

// Zeile ist Anzeige samt Beschriftung für den Druck.
func (s *PaechterStand) Zeile() string {
	if s == nil {
		return PaechterNichtErfasst
	}
	return "Pächter: " + s.Name
}

// PaechterStand liefert die heutigen Pächterdaten, nil ohne eingetragenen Pächter.
func (p *Parzelle) PaechterStand() *PaechterStand {
	if strings.TrimSpace(p.PaechterName) == "" {
		return nil
	}
	kopie := *p
	kopie.SyncInvoiceAddress()
	return &PaechterStand{Name: p.PaechterName, Adresse: kopie.PaechterAdress, Email: p.Email}
}

// BetrifftHeutigenPaechter meldet, ob ein Vorgang zum laufenden
// Pachtverhältnis gehört. Ohne erfassten Wechsel zählt alles.
func (p *Parzelle) BetrifftHeutigenPaechter(zeitpunkt time.Time) bool {
	return p.PaechterSeit == nil || !zeitpunkt.Before(*p.PaechterSeit)
}

// abPaechterwechsel ist BetrifftHeutigenPaechter als SQL-Bedingung; die Abfrage
// führt die Parzelle als p. julianday gleicht unterschiedliche Zeitzonen aus.
func abPaechterwechsel(zeitspalte string) string {
	return `(p.paechter_seit IS NULL OR julianday(` + zeitspalte + `) >= julianday(p.paechter_seit))`
}

// heutigerPaechterStand lädt die Momentaufnahme für einen neuen Vorgang.
func heutigerPaechterStand(parzelleID int) (*PaechterStand, error) {
	p, err := GetParzelleByID(parzelleID)
	if err != nil {
		return nil, fmt.Errorf("parzelle %d ist nicht lesbar: %w", parzelleID, err)
	}
	return p.PaechterStand(), nil
}

// werte liefert die drei Spalten der Momentaufnahme, NULL wenn nicht erfasst.
func (s *PaechterStand) werte() (name, adresse, email interface{}) {
	if s == nil {
		return nil, nil, nil
	}
	return s.Name, s.Adresse, s.Email
}

// paechterSpalten nimmt die drei Spalten beim Lesen auf.
type paechterSpalten struct {
	name, adresse, email sql.NullString
}

func (s paechterSpalten) stand() *PaechterStand {
	if !s.name.Valid {
		return nil
	}
	return &PaechterStand{Name: s.name.String, Adresse: s.adresse.String, Email: s.email.String}
}

// PaechterZuordnen ersetzt die Momentaufnahme eines gespeicherten Vorgangs nach
// ausdrücklicher Bestätigung. Hat sie sich seit dem Laden geändert, bleibt sie
// stehen und es gibt einen Fehler.
func PaechterZuordnen(tabelle string, id int, alt, neu *PaechterStand) error {
	altName, _, altEmail := alt.werte()
	name, adresse, email := neu.werte()
	result, err := DB.Exec(`UPDATE `+tabelle+` SET paechter_name=?, paechter_adresse=?, paechter_email=?
		WHERE id=? AND paechter_name IS ? AND paechter_email IS ?`, name, adresse, email, id, altName, altEmail)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n == 1 {
		return err
	}
	return fmt.Errorf("Der Pächter wurde inzwischen anderweitig zugeordnet. Bitte laden Sie die Seite neu.")
}
