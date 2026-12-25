package models

import (
	"time"
)

// toTimePointer konvertiert SQLite-Zeitwerte (string/[]byte/time.Time) in *time.Time.
func toTimePointer(value interface{}) (*time.Time, bool) {
	switch v := value.(type) {
	case string:
		if v == "" {
			return nil, false
		}
		if parsed, err := time.Parse(time.RFC3339, v); err == nil {
			return &parsed, true
		}
		if parsed, err := time.Parse("2006-01-02 15:04:05", v); err == nil {
			return &parsed, true
		}
	case []byte:
		return toTimePointer(string(v))
	case time.Time:
		copy := v
		return &copy, true
	}
	return nil, false
}

// Wasser - Water consumption record per Parzelle
type Wasser struct {
	ID         int            `json:"id"`
	ParzelleID int            `json:"parzelle_id"`
	Monat      int            `json:"monat"` // 1-12
	Jahr       int            `json:"jahr"`
	Verbrauch  float64        `json:"verbrauch"` // in m³
	Kosten     float64        `json:"kosten"`    // in EUR
	Noten      string         `json:"noten"`
	ErstelltAm time.Time      `json:"erstellt_am"`
	Paechter   *PaechterStand `json:"paechter"` // Pächter bei der Erfassung, nil = nicht erfasst
}

// Strom - Electricity consumption record per Parzelle
type Strom struct {
	ID         int            `json:"id"`
	ParzelleID int            `json:"parzelle_id"`
	Monat      int            `json:"monat"` // 1-12
	Jahr       int            `json:"jahr"`
	Verbrauch  float64        `json:"verbrauch"` // in kWh
	Kosten     float64        `json:"kosten"`    // in EUR
	Noten      string         `json:"noten"`
	ErstelltAm time.Time      `json:"erstellt_am"`
	Paechter   *PaechterStand `json:"paechter"` // Pächter bei der Erfassung, nil = nicht erfasst
}

// SaveWasser saves a water consumption record
func (w *Wasser) Save() error {
	if w.ID == 0 {
		paechter, err := heutigerPaechterStand(w.ParzelleID)
		if err != nil {
			return err
		}
		w.Paechter, w.ErstelltAm = paechter, time.Now().UTC()
		name, adresse, email := paechter.werte()
		query := `INSERT INTO wasser (parzelle_id, monat, jahr, verbrauch, kosten, noten, erstellt_am, paechter_name, paechter_adresse, paechter_email)
                  VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
		result, err := DB.Exec(query, w.ParzelleID, w.Monat, w.Jahr, w.Verbrauch, w.Kosten, w.Noten, w.ErstelltAm, name, adresse, email)
		if err != nil {
			return err
		}
		id, _ := result.LastInsertId()
		w.ID = int(id)
	} else {
		query := `UPDATE wasser SET parzelle_id=?, monat=?, jahr=?, verbrauch=?, kosten=?, noten=? WHERE id=?`
		_, err := DB.Exec(query, w.ParzelleID, w.Monat, w.Jahr, w.Verbrauch, w.Kosten, w.Noten, w.ID)
		return err
	}
	return nil
}

// SaveStrom saves an electricity consumption record
func (s *Strom) Save() error {
	if s.ID == 0 {
		paechter, err := heutigerPaechterStand(s.ParzelleID)
		if err != nil {
			return err
		}
		s.Paechter, s.ErstelltAm = paechter, time.Now().UTC()
		name, adresse, email := paechter.werte()
		query := `INSERT INTO strom (parzelle_id, monat, jahr, verbrauch, kosten, noten, erstellt_am, paechter_name, paechter_adresse, paechter_email)
                  VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
		result, err := DB.Exec(query, s.ParzelleID, s.Monat, s.Jahr, s.Verbrauch, s.Kosten, s.Noten, s.ErstelltAm, name, adresse, email)
		if err != nil {
			return err
		}
		id, _ := result.LastInsertId()
		s.ID = int(id)
	} else {
		query := `UPDATE strom SET parzelle_id=?, monat=?, jahr=?, verbrauch=?, kosten=?, noten=? WHERE id=?`
		_, err := DB.Exec(query, s.ParzelleID, s.Monat, s.Jahr, s.Verbrauch, s.Kosten, s.Noten, s.ID)
		return err
	}
	return nil
}

const ablesungColumns = `id, parzelle_id, monat, jahr, verbrauch, kosten, COALESCE(noten, ''), erstellt_am, paechter_name, paechter_adresse, paechter_email`

func scanWasser(scan func(dest ...interface{}) error) (*Wasser, error) {
	var w Wasser
	var paechter paechterSpalten
	if err := scan(&w.ID, &w.ParzelleID, &w.Monat, &w.Jahr, &w.Verbrauch, &w.Kosten, &w.Noten, &w.ErstelltAm,
		&paechter.name, &paechter.adresse, &paechter.email); err != nil {
		return nil, err
	}
	w.Paechter = paechter.stand()
	return &w, nil
}

func scanStrom(scan func(dest ...interface{}) error) (*Strom, error) {
	w, err := scanWasser(scan)
	if err != nil {
		return nil, err
	}
	s := Strom(*w)
	return &s, nil
}

// GetWasserByParzelle gets all water records for a parzelle
func GetWasserByParzelle(parzelleID int) ([]Wasser, error) {
	query := `SELECT ` + ablesungColumns + `
              FROM wasser WHERE parzelle_id=? ORDER BY jahr DESC, monat DESC`
	rows, err := DB.Query(query, parzelleID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var records []Wasser
	for rows.Next() {
		w, err := scanWasser(rows.Scan)
		if err != nil {
			return nil, err
		}
		records = append(records, *w)
	}
	return records, rows.Err()
}

// GetStromByParzelle gets all electricity records for a parzelle
func GetStromByParzelle(parzelleID int) ([]Strom, error) {
	query := `SELECT ` + ablesungColumns + `
              FROM strom WHERE parzelle_id=? ORDER BY jahr DESC, monat DESC`
	rows, err := DB.Query(query, parzelleID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var records []Strom
	for rows.Next() {
		s, err := scanStrom(rows.Scan)
		if err != nil {
			return nil, err
		}
		records = append(records, *s)
	}
	return records, rows.Err()
}

// GetLetzteWasserablesung liefert die neueste Wasserablesung einer Parzelle
// (sql.ErrNoRows, falls keine existiert) - für die kompakte "Zählerstände"-
// Karte in der Parzellen-Akte reicht der letzte Eintrag; die volle Historie
// liefert GetWasserByParzelle.
func GetLetzteWasserablesung(parzelleID int) (*Wasser, error) {
	query := `SELECT ` + ablesungColumns + `
              FROM wasser WHERE parzelle_id=? ORDER BY jahr DESC, monat DESC LIMIT 1`
	return scanWasser(DB.QueryRow(query, parzelleID).Scan)
}

// GetLetzteStromablesung liefert analog zu GetLetzteWasserablesung die
// neueste Stromablesung einer Parzelle.
func GetLetzteStromablesung(parzelleID int) (*Strom, error) {
	query := `SELECT ` + ablesungColumns + `
              FROM strom WHERE parzelle_id=? ORDER BY jahr DESC, monat DESC LIMIT 1`
	return scanStrom(DB.QueryRow(query, parzelleID).Scan)
}

// GetWasserByID retrieves a single water record
func GetWasserByID(id int) (*Wasser, error) {
	query := `SELECT ` + ablesungColumns + ` FROM wasser WHERE id=?`
	return scanWasser(DB.QueryRow(query, id).Scan)
}

// GetStromByID retrieves a single electricity record
func GetStromByID(id int) (*Strom, error) {
	query := `SELECT ` + ablesungColumns + ` FROM strom WHERE id=?`
	return scanStrom(DB.QueryRow(query, id).Scan)
}

// DeleteWasser deletes a water record
func DeleteWasser(id int) error {
	_, err := DB.Exec("DELETE FROM wasser WHERE id=?", id)
	return err
}

// DeleteStrom deletes an electricity record
func DeleteStrom(id int) error {
	_, err := DB.Exec("DELETE FROM strom WHERE id=?", id)
	return err
}
