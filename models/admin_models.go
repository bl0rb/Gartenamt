package models

import (
	"database/sql"
	"errors"
	"time"
)

// rowQuerier ist DB oder eine laufende Transaktion.
type rowQuerier interface {
	QueryRow(query string, args ...interface{}) *sql.Row
}

// ErrNameVergeben meldet einen Namenskonflikt mit einem aktiven Stammdatensatz.
var ErrNameVergeben = errors.New("Ein Eintrag mit diesem Namen ist bereits vorhanden.")

// nameBelegen macht name in table für den Datensatz id (0 = neu) verfügbar und
// liefert die ID, unter der gespeichert wird. Gelöschte Einträge bleiben
// deaktiviert in der Tabelle und belegen dort weiter ihren Namen (UNIQUE): Beim
// Neuanlegen wird ein solcher Eintrag wieder verwendet, beim Umbenennen gibt er
// den Namen ab.
func nameBelegen(tx *sql.Tx, table, name string, id int) (int, error) {
	var andereID int
	var aktiv bool
	err := tx.QueryRow(`SELECT id, aktiv FROM `+table+` WHERE name = ? AND id != ?`, name, id).Scan(&andereID, &aktiv)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return id, nil
	case err != nil:
		return 0, err
	case aktiv:
		return 0, ErrNameVergeben
	case id == 0:
		return andereID, nil
	}
	_, err = tx.Exec(`UPDATE `+table+` SET name = name || ' (gelöscht ' || id || ')' WHERE id = ?`, andereID)
	return id, err
}

// deaktivieren löscht einen Stammdatensatz aus den Listen. sql.ErrNoRows, wenn
// es ihn nicht (mehr) gibt.
func deaktivieren(table string, id int) error {
	result, err := DB.Exec(`UPDATE `+table+` SET aktiv = FALSE WHERE id = ? AND aktiv = TRUE`, id)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n == 0 {
		return errors.Join(err, sql.ErrNoRows)
	}
	return nil
}

// Bauindex Model
type Bauindex struct {
	Jahr     int     `json:"jahr"`
	Bauindex float64 `json:"bauindex"`
}

// Obstarten Model (erweitert)
type ObstArt struct {
	ID            int       `json:"id"`
	Name          string    `json:"name"`
	Kategorie     string    `json:"kategorie"`
	Einheit       string    `json:"einheit"`
	Standardpreis float64   `json:"standardpreis"`
	MaxAnzahl     int       `json:"max_anzahl"`
	Beschreibung  string    `json:"beschreibung"`
	Aktiv         bool      `json:"aktiv"`
	ErstelltAm    time.Time `json:"erstellt_am"`
}

// Zieranpflanzungen Model (erweitert)
type Zieranpflanzung struct {
	ID           int       `json:"id"`
	Name         string    `json:"name"`
	Kategorie    string    `json:"kategorie"`
	PreisProQM   float64   `json:"preis_pro_qm"`
	Beschreibung string    `json:"beschreibung"`
	MaxFlaeche   *int      `json:"max_flaeche"`
	Aktiv        bool      `json:"aktiv"`
	ErstelltAm   time.Time `json:"erstellt_am"`
}

// CRUD-Funktionen für Obstarten
func GetAllObstarten() ([]ObstArt, error) {
	query := `SELECT id, name, kategorie, einheit, standardpreis, max_anzahl, 
              COALESCE(beschreibung, ''), aktiv, erstellt_am 
              FROM obstarten WHERE aktiv = TRUE ORDER BY kategorie, name`
	rows, err := DB.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var obstarten []ObstArt
	for rows.Next() {
		var o ObstArt
		err := rows.Scan(&o.ID, &o.Name, &o.Kategorie, &o.Einheit,
			&o.Standardpreis, &o.MaxAnzahl, &o.Beschreibung, &o.Aktiv, &o.ErstelltAm)
		if err != nil {
			return nil, err
		}
		obstarten = append(obstarten, o)
	}
	return obstarten, rows.Err()
}

func GetObstartByID(id int) (*ObstArt, error) {
	return getObstart(DB, id)
}

func getObstart(db rowQuerier, id int) (*ObstArt, error) {
	query := `SELECT id, name, kategorie, einheit, standardpreis, max_anzahl, 
              COALESCE(beschreibung, ''), aktiv, erstellt_am 
              FROM obstarten WHERE id = ?`
	row := db.QueryRow(query, id)

	var o ObstArt
	err := row.Scan(&o.ID, &o.Name, &o.Kategorie, &o.Einheit,
		&o.Standardpreis, &o.MaxAnzahl, &o.Beschreibung, &o.Aktiv, &o.ErstelltAm)
	if err != nil {
		return nil, err
	}
	return &o, nil
}

// Save legt die Obstart an (ID 0) oder ändert sie und liefert den vorherigen
// Stand: nil bei einer neuen, bei einer reaktivierten den gelöschten.
// sql.ErrNoRows, wenn der zu ändernde Eintrag nicht mehr aktiv ist.
func (o *ObstArt) Save() (*ObstArt, error) {
	tx, err := DB.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	id, err := nameBelegen(tx, "obstarten", o.Name, o.ID)
	if err != nil {
		return nil, err
	}
	var vorher *ObstArt
	if id == 0 {
		err = tx.QueryRow(`INSERT INTO obstarten (name, kategorie, einheit, standardpreis, max_anzahl, beschreibung)
			VALUES (?, ?, ?, ?, ?, ?) RETURNING id`,
			o.Name, o.Kategorie, o.Einheit, o.Standardpreis, o.MaxAnzahl, o.Beschreibung).Scan(&id)
	} else {
		if vorher, err = getObstart(tx, id); err != nil {
			return nil, err
		}
		if !vorher.Aktiv && id == o.ID {
			return nil, sql.ErrNoRows
		}
		_, err = tx.Exec(`UPDATE obstarten SET name=?, kategorie=?, einheit=?, standardpreis=?,
			max_anzahl=?, beschreibung=?, aktiv=TRUE WHERE id=?`,
			o.Name, o.Kategorie, o.Einheit, o.Standardpreis, o.MaxAnzahl, o.Beschreibung, id)
	}
	if err != nil {
		return nil, err
	}

	gespeichert, err := getObstart(tx, id)
	if err != nil {
		return nil, err
	}
	*o = *gespeichert
	return vorher, tx.Commit()
}

// DeactivateObstart löscht eine Obstart aus den Listen.
func DeactivateObstart(id int) error {
	return deaktivieren("obstarten", id)
}

// CRUD-Funktionen für Zieranpflanzungen
func GetAllZieranpflanzungen() ([]Zieranpflanzung, error) {
	query := `SELECT id, name, kategorie, preis_pro_qm, 
              COALESCE(beschreibung, ''), max_flaeche, aktiv, erstellt_am 
              FROM zieranpflanzungen WHERE aktiv = TRUE ORDER BY kategorie, name`
	rows, err := DB.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var zieranpflanzungen []Zieranpflanzung
	for rows.Next() {
		var z Zieranpflanzung
		var maxFlaeche *int
		err := rows.Scan(&z.ID, &z.Name, &z.Kategorie, &z.PreisProQM,
			&z.Beschreibung, &maxFlaeche, &z.Aktiv, &z.ErstelltAm)
		if err != nil {
			return nil, err
		}
		z.MaxFlaeche = maxFlaeche
		zieranpflanzungen = append(zieranpflanzungen, z)
	}
	return zieranpflanzungen, rows.Err()
}

func GetZieranpflanzungByID(id int) (*Zieranpflanzung, error) {
	return getZieranpflanzung(DB, id)
}

func getZieranpflanzung(db rowQuerier, id int) (*Zieranpflanzung, error) {
	query := `SELECT id, name, kategorie, preis_pro_qm, 
              COALESCE(beschreibung, ''), max_flaeche, aktiv, erstellt_am 
              FROM zieranpflanzungen WHERE id = ?`
	row := db.QueryRow(query, id)

	var z Zieranpflanzung
	var maxFlaeche *int
	err := row.Scan(&z.ID, &z.Name, &z.Kategorie, &z.PreisProQM,
		&z.Beschreibung, &maxFlaeche, &z.Aktiv, &z.ErstelltAm)
	if err != nil {
		return nil, err
	}
	z.MaxFlaeche = maxFlaeche
	return &z, nil
}

// Save entspricht ObstArt.Save.
func (z *Zieranpflanzung) Save() (*Zieranpflanzung, error) {
	tx, err := DB.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	id, err := nameBelegen(tx, "zieranpflanzungen", z.Name, z.ID)
	if err != nil {
		return nil, err
	}
	var vorher *Zieranpflanzung
	if id == 0 {
		err = tx.QueryRow(`INSERT INTO zieranpflanzungen (name, kategorie, preis_pro_qm, beschreibung, max_flaeche)
			VALUES (?, ?, ?, ?, ?) RETURNING id`,
			z.Name, z.Kategorie, z.PreisProQM, z.Beschreibung, z.MaxFlaeche).Scan(&id)
	} else {
		if vorher, err = getZieranpflanzung(tx, id); err != nil {
			return nil, err
		}
		if !vorher.Aktiv && id == z.ID {
			return nil, sql.ErrNoRows
		}
		_, err = tx.Exec(`UPDATE zieranpflanzungen SET name=?, kategorie=?, preis_pro_qm=?,
			beschreibung=?, max_flaeche=?, aktiv=TRUE WHERE id=?`,
			z.Name, z.Kategorie, z.PreisProQM, z.Beschreibung, z.MaxFlaeche, id)
	}
	if err != nil {
		return nil, err
	}

	gespeichert, err := getZieranpflanzung(tx, id)
	if err != nil {
		return nil, err
	}
	*z = *gespeichert
	return vorher, tx.Commit()
}

// DeactivateZieranpflanzung löscht eine Zieranpflanzung aus den Listen.
func DeactivateZieranpflanzung(id int) error {
	return deaktivieren("zieranpflanzungen", id)
}

// CRUD-Funktionen für Bauindex
func GetAllBauindexEintraege() ([]Bauindex, error) {
	query := `SELECT jahr, bauindex FROM bauindex_tabelle ORDER BY jahr DESC`
	rows, err := DB.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var bauindexEintraege []Bauindex
	for rows.Next() {
		var b Bauindex
		err := rows.Scan(&b.Jahr, &b.Bauindex)
		if err != nil {
			return nil, err
		}
		bauindexEintraege = append(bauindexEintraege, b)
	}
	return bauindexEintraege, rows.Err()
}

func GetBauindexByJahr(jahr int) (*Bauindex, error) {
	query := `SELECT jahr, bauindex FROM bauindex_tabelle WHERE jahr = ?`
	row := DB.QueryRow(query, jahr)

	var b Bauindex
	err := row.Scan(&b.Jahr, &b.Bauindex)
	if err != nil {
		return nil, err
	}
	return &b, nil
}

func CreateBauindex(jahr int, bauindex float64) error {
	query := `INSERT OR REPLACE INTO bauindex_tabelle (jahr, bauindex) VALUES (?, ?)`
	_, err := DB.Exec(query, jahr, bauindex)
	return err
}

func UpdateBauindex(jahr int, bauindex float64) error {
	query := `UPDATE bauindex_tabelle SET bauindex = ? WHERE jahr = ?`
	_, err := DB.Exec(query, bauindex, jahr)
	return err
}

func DeleteBauindex(jahr int) error {
	query := `DELETE FROM bauindex_tabelle WHERE jahr = ?`
	_, err := DB.Exec(query, jahr)
	return err
}
