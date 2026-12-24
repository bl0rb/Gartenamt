package models

import (
	"database/sql"
	"strings"
	"time"
)

type Parzelle struct {
	ID              int        `json:"id"`
	Nummer          string     `json:"nummer"`
	Groesse         float64    `json:"groesse"`
	Verein          string     `json:"verein"`
	PaechterName    string     `json:"paechter_name"`
	Email           string     `json:"email"`
	Telefon         string     `json:"telefon"`
	PaechterStrasse string     `json:"paechter_strasse"`
	PaechterHausnr  string     `json:"paechter_hausnr"`
	PaechterPLZ     string     `json:"paechter_plz"`
	PaechterOrt     string     `json:"paechter_ort"`
	PaechterAdress  string     `json:"paechter_adress"`
	Notizen         string     `json:"notizen"`
	KuendigungDatum *time.Time `json:"kuendigung_datum"`
	PaechterSeit    *time.Time `json:"paechter_seit"` // letzter erfasster Pächterwechsel, nil = keiner bekannt
	ErstelltAm      time.Time  `json:"erstellt_am"`
}

// hasAddressFields meldet, ob mindestens eines der vier Adressfelder gefüllt ist.
func (p *Parzelle) hasAddressFields() bool {
	return strings.TrimSpace(p.PaechterStrasse+p.PaechterHausnr+p.PaechterPLZ+p.PaechterOrt) != ""
}

func (p *Parzelle) SyncInvoiceAddress() {
	streetLine := strings.TrimSpace(strings.TrimSpace(p.PaechterStrasse) + " " + strings.TrimSpace(p.PaechterHausnr))
	cityLine := strings.TrimSpace(strings.TrimSpace(p.PaechterPLZ) + " " + strings.TrimSpace(p.PaechterOrt))

	parts := make([]string, 0, 2)
	if streetLine != "" {
		parts = append(parts, streetLine)
	}
	if cityLine != "" {
		parts = append(parts, cityLine)
	}

	if len(parts) > 0 {
		p.PaechterAdress = strings.Join(parts, ", ")
	}
}

func (p *Parzelle) Save() error {
	p.SyncInvoiceAddress()

	// Wurden die Adressfelder geleert, war die Rechnungsadresse daraus
	// abgeleitet und gehört womöglich zum Vorpächter. Waren sie schon vorher
	// leer, ist sie eine alte Freitextadresse und bleibt stehen.
	if p.ID != 0 && !p.hasAddressFields() && p.PaechterAdress != "" {
		stored, err := GetParzelleByID(p.ID)
		if err != nil {
			return err
		}
		if stored.hasAddressFields() {
			p.PaechterAdress = ""
		}
	}

	if p.ID == 0 {
		query := `INSERT INTO parzellen (nummer, groesse, verein, paechter_name, email, telefon, paechter_strasse, paechter_hausnr, paechter_plz, paechter_ort, paechter_adress, notizen, kuendigung_datum, paechter_seit)
	                  VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
		result, err := DB.Exec(query, p.Nummer, p.Groesse, p.Verein, p.PaechterName, p.Email, p.Telefon, p.PaechterStrasse, p.PaechterHausnr, p.PaechterPLZ, p.PaechterOrt, p.PaechterAdress, p.Notizen, p.KuendigungDatum, p.PaechterSeit)
		if err != nil {
			return err
		}
		id, _ := result.LastInsertId()
		p.ID = int(id)
	} else {
		query := `UPDATE parzellen SET nummer=?, groesse=?, verein=?, paechter_name=?, email=?, telefon=?, paechter_strasse=?, paechter_hausnr=?, paechter_plz=?, paechter_ort=?, paechter_adress=?, notizen=?, kuendigung_datum=?, paechter_seit=? WHERE id=?`
		_, err := DB.Exec(query, p.Nummer, p.Groesse, p.Verein, p.PaechterName, p.Email, p.Telefon, p.PaechterStrasse, p.PaechterHausnr, p.PaechterPLZ, p.PaechterOrt, p.PaechterAdress, p.Notizen, p.KuendigungDatum, p.PaechterSeit, p.ID)
		return err
	}
	return nil
}

// parzelleColumns liest die nullbaren Textspalten als leeren Text: Altbestände
// und extern veränderte Datenbanken können dort NULL enthalten.
const parzelleColumns = `id, nummer, groesse, verein, COALESCE(paechter_name, ''), COALESCE(email, ''), COALESCE(telefon, ''),
	COALESCE(paechter_strasse, ''), COALESCE(paechter_hausnr, ''), COALESCE(paechter_plz, ''), COALESCE(paechter_ort, ''),
	COALESCE(paechter_adress, ''), COALESCE(notizen, ''), kuendigung_datum, paechter_seit, erstellt_am`

// scanParzelle liest eine mit parzelleColumns abgefragte Zeile. Fehlt das
// Anlagedatum, bleibt ErstelltAm der Nullwert von time.Time.
func scanParzelle(scan func(dest ...interface{}) error) (*Parzelle, error) {
	var p Parzelle
	var kuendigungDatum, paechterSeit, erstelltAm sql.NullTime
	err := scan(&p.ID, &p.Nummer, &p.Groesse, &p.Verein, &p.PaechterName,
		&p.Email, &p.Telefon, &p.PaechterStrasse, &p.PaechterHausnr, &p.PaechterPLZ, &p.PaechterOrt, &p.PaechterAdress, &p.Notizen, &kuendigungDatum, &paechterSeit, &erstelltAm)
	if err != nil {
		return nil, err
	}
	if kuendigungDatum.Valid {
		p.KuendigungDatum = &kuendigungDatum.Time
	}
	if paechterSeit.Valid {
		p.PaechterSeit = &paechterSeit.Time
	}
	p.ErstelltAm = erstelltAm.Time
	return &p, nil
}

func GetAllParzellen() ([]Parzelle, error) {
	rows, err := DB.Query(`SELECT ` + parzelleColumns + ` FROM parzellen ORDER BY nummer`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var parzellen []Parzelle
	for rows.Next() {
		p, err := scanParzelle(rows.Scan)
		if err != nil {
			return nil, err
		}
		parzellen = append(parzellen, *p)
	}
	return parzellen, rows.Err()
}

func GetParzelleByID(id int) (*Parzelle, error) {
	return scanParzelle(DB.QueryRow(`SELECT `+parzelleColumns+` FROM parzellen WHERE id=?`, id).Scan)
}
