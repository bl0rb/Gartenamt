package models

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"strings"
	"time"
)

type Wertermittlung struct {
	ID                int                   `json:"id"`
	ParzelleID        int                   `json:"parzelle_id"`
	InspektionID      *int                  `json:"inspektion_id"`
	Datum             time.Time             `json:"datum"`
	LaubeWert         float64               `json:"laube_wert"`
	BaulichkeitenWert float64               `json:"baulichkeiten_wert"`
	GemuseWert        float64               `json:"gemuese_wert"`
	ObstWert          float64               `json:"obst_wert"`
	ZierWert          float64               `json:"zier_wert"`
	GesamtWert        float64               `json:"gesamt_wert"`
	Details           WertermittlungDetails `json:"details"`
	ErstelltAm        time.Time             `json:"erstellt_am"`
	Paechter          *PaechterStand        `json:"paechter"` // Pächter bei der Erfassung, nil = nicht erfasst
	Version           int                   `json:"version"`  // zählt Korrekturen, siehe Save
	Vorgang           string                `json:"-"`        // Kennung des Speichervorgangs, siehe Save
}

type WertermittlungDetails struct {
	Laube         LaubeDetails        `json:"laube"`
	Baulichkeiten []BaulichkeitDetail `json:"baulichkeiten"`
	Obst          []ObstDetail        `json:"obst"`
	Gemuese       []GemuseDetail      `json:"gemuese"`
	Zier          ZierDetail          `json:"zier"`
	// Überschreitungen der Richtwerte. Sie werden nicht abgelehnt, sondern
	// gehören zum Protokoll (Eigentümer-Entscheidung).
	Hinweise []string `json:"hinweise,omitempty"`
	// Was beim Anlegen an Kündigung, Inspektion oder Mängelbeseitigung fehlte.
	// Auch das sperrt nicht, sondern steht im Protokoll (Eigentümer-Entscheidung).
	Voraussetzungen []string `json:"voraussetzungen,omitempty"`
}

// ERWEITERTE LaubeDetails mit manueller Eingabe
type LaubeDetails struct {
	Vorhanden             bool    `json:"vorhanden"` // fehlt in Altbeständen, siehe detailsLesen
	Bauklasse             string  `json:"bauklasse"`
	Erstellungsjahr       int     `json:"erstellungsjahr"`
	Grundflaeche          float64 `json:"grundflaeche"`
	HerstellungswertProQM float64 `json:"herstellungswert_pro_qm"`
	Bauindex              float64 `json:"bauindex"`
	AbschreibungProzent   float64 `json:"abschreibung_prozent"`
	AbschreibungJahre     int     `json:"abschreibung_jahre"`
	Zeitwert              float64 `json:"zeitwert"`

	// NEU: Manuelle Eingabe-Funktionen
	ManuellEingegeben bool    `json:"manuell_eingegeben"`
	RestwertProzent   float64 `json:"restwert_prozent"` // Richtwert max. 15%, siehe Hinweise
	ManuellZeitwert   float64 `json:"manuell_zeitwert"`
	Begruendung       string  `json:"begruendung"` // Grund für manuelle Eingabe

	UeberschreitungBestaetigt bool `json:"ueberschreitung_bestaetigt,omitempty"` // Wert bewusst über der 15%-Grenze
}

// Material liefert den Auswahlwert des Formulars zum gespeicherten Abschreibungssatz.
func (l LaubeDetails) Material() string {
	if l.AbschreibungProzent > 0 && l.AbschreibungProzent <= 2.5 {
		return "stein"
	}
	return "holz"
}

type BaulichkeitDetail struct {
	Typ                 string  `json:"typ"`
	Anzahl              int     `json:"anzahl"`
	Flaeche             float64 `json:"flaeche"`
	Qualitaet           float64 `json:"qualitaet"`
	Baujahr             int     `json:"baujahr"`
	Aktiv               bool    `json:"aktiv"`
	Herstellungswert    float64 `json:"herstellungswert"`
	BelegVorhanden      bool    `json:"beleg_vorhanden"`
	Quelle              string  `json:"quelle"`
	Bewertungsgrund     string  `json:"bewertungsgrund"`
	AbschreibungProzent float64 `json:"abschreibung_prozent"`
	Restwert            float64 `json:"restwert"`
}

// KORRIGIERTE ObstDetail mit EinzelPreis
type ObstDetail struct {
	ID          int     `json:"id"`
	Kategorie   string  `json:"kategorie"`
	Art         string  `json:"art"`
	Anzahl      float64 `json:"anzahl"` // auch laufende Meter und m², daher mit Nachkommastellen
	Einheit     string  `json:"einheit"`
	EinzelPreis float64 `json:"einzel_preis"` // KORRIGIERT: richtige Feldname
	GesamtWert  float64 `json:"gesamt_wert"`
	Zustand     string  `json:"zustand"`
}

type GemuseDetail struct {
	Art   string  `json:"art"`
	Menge float64 `json:"menge"`
	Wert  float64 `json:"wert"`
}

type ZierDetail struct {
	Flaeche      float64 `json:"flaeche"`
	Kategorie    string  `json:"kategorie"`
	EuroProQM    float64 `json:"euro_pro_qm"`
	Gesamtwert   float64 `json:"gesamtwert"`
	F1           float64 `json:"f1"`
	F2           float64 `json:"f2"`
	F3           float64 `json:"f3"`
	F4           float64 `json:"f4"`
	F8           float64 `json:"f8"`
	TeichFlaeche float64 `json:"teich_flaeche"`
	TeichTyp     string  `json:"teich_typ"` // Kategorie F5, F6 oder F7
}

// HINZUGEFÜGTE ObstPreisTabelle Variable
var ObstPreisTabelle = map[string]ObstArt{
	// E1 - Obstbäume
	"Apfel": {
		Kategorie:     "E1",
		Einheit:       "Stück",
		Standardpreis: 25.0,
		MaxAnzahl:     999,
	},
	"Birne": {
		Kategorie:     "E1",
		Einheit:       "Stück",
		Standardpreis: 25.0,
		MaxAnzahl:     999,
	},
	"Kirsche süß": {
		Kategorie:     "E1",
		Einheit:       "Stück",
		Standardpreis: 30.0,
		MaxAnzahl:     999,
	},
	"Kirsche sauer": {
		Kategorie:     "E1",
		Einheit:       "Stück",
		Standardpreis: 25.0,
		MaxAnzahl:     999,
	},
	"Pflaume": {
		Kategorie:     "E1",
		Einheit:       "Stück",
		Standardpreis: 25.0,
		MaxAnzahl:     999,
	},
	"Zwetschge": {
		Kategorie:     "E1",
		Einheit:       "Stück",
		Standardpreis: 25.0,
		MaxAnzahl:     999,
	},
	"Quitte": {
		Kategorie:     "E1",
		Einheit:       "Stück",
		Standardpreis: 20.0,
		MaxAnzahl:     999,
	},
	"Pfirsich": {
		Kategorie:     "E1",
		Einheit:       "Stück",
		Standardpreis: 30.0,
		MaxAnzahl:     999,
	},
	"Aprikose": {
		Kategorie:     "E1",
		Einheit:       "Stück",
		Standardpreis: 35.0,
		MaxAnzahl:     999,
	},
	"Nektarine": {
		Kategorie:     "E1",
		Einheit:       "Stück",
		Standardpreis: 30.0,
		MaxAnzahl:     999,
	},
	"Walnuss": {
		Kategorie:     "E1",
		Einheit:       "Stück",
		Standardpreis: 50.0,
		MaxAnzahl:     999,
	},
	"Haselnuss": {
		Kategorie:     "E1",
		Einheit:       "Stück",
		Standardpreis: 20.0,
		MaxAnzahl:     999,
	},

	// E2 - Beerensträucher
	"Johannisbeeren rot": {
		Kategorie:     "E2",
		Einheit:       "Stück",
		Standardpreis: 10.0,
		MaxAnzahl:     999,
	},
	"Johannisbeeren schwarz": {
		Kategorie:     "E2",
		Einheit:       "Stück",
		Standardpreis: 10.0,
		MaxAnzahl:     999,
	},
	"Stachelbeeren": {
		Kategorie:     "E2",
		Einheit:       "Stück",
		Standardpreis: 10.0,
		MaxAnzahl:     999,
	},
	"Josta": {
		Kategorie:     "E2",
		Einheit:       "Stück",
		Standardpreis: 10.0,
		MaxAnzahl:     999,
	},
	"Cranberry": {
		Kategorie:     "E2",
		Einheit:       "Stück",
		Standardpreis: 10.0,
		MaxAnzahl:     999,
	},

	// E3 - Hochstämme
	"Stachelbeeren Hochstamm": {
		Kategorie:     "E3",
		Einheit:       "Stück",
		Standardpreis: 20.0,
		MaxAnzahl:     999,
	},
	"Johannisbeeren Hochstamm": {
		Kategorie:     "E3",
		Einheit:       "Stück",
		Standardpreis: 20.0,
		MaxAnzahl:     999,
	},

	// E4 - Beeren-/Wildobst
	"Blaubeeren": {
		Kategorie:     "E4",
		Einheit:       "Stück",
		Standardpreis: 15.0,
		MaxAnzahl:     999,
	},
	"Heidelbeeren": {
		Kategorie:     "E4",
		Einheit:       "Stück",
		Standardpreis: 15.0,
		MaxAnzahl:     999,
	},
	"Aronia": {
		Kategorie:     "E4",
		Einheit:       "Stück",
		Standardpreis: 12.0,
		MaxAnzahl:     999,
	},
	"Sanddorn": {
		Kategorie:     "E4",
		Einheit:       "Stück",
		Standardpreis: 12.0,
		MaxAnzahl:     999,
	},
	"Holunder": {
		Kategorie:     "E4",
		Einheit:       "Stück",
		Standardpreis: 10.0,
		MaxAnzahl:     999,
	},

	// E5 - Kulturbrombeeren (max 5 Stück)
	"Brombeeren kultiviert": {
		Kategorie:     "E5",
		Einheit:       "Stück",
		Standardpreis: 10.0,
		MaxAnzahl:     5,
	},
	"Taybeeren": {
		Kategorie:     "E5",
		Einheit:       "Stück",
		Standardpreis: 10.0,
		MaxAnzahl:     5,
	},

	// E6 - Weinreben/Kiwi (max 5 Stück)
	"Weinreben": {
		Kategorie:     "E6",
		Einheit:       "Stück",
		Standardpreis: 20.0,
		MaxAnzahl:     5,
	},
	"Kiwi": {
		Kategorie:     "E6",
		Einheit:       "Stück",
		Standardpreis: 20.0,
		MaxAnzahl:     5,
	},
	"Mini-Kiwi": {
		Kategorie:     "E6",
		Einheit:       "Stück",
		Standardpreis: 18.0,
		MaxAnzahl:     5,
	},

	// E7 - Rhabarber (max 10 Stück)
	"Rhabarber": {
		Kategorie:     "E7",
		Einheit:       "Stück",
		Standardpreis: 5.0,
		MaxAnzahl:     10,
	},

	// E8 - Erdbeeren (max 15 m²)
	"Erdbeeren": {
		Kategorie:     "E8",
		Einheit:       "m²",
		Standardpreis: 5.0,
		MaxAnzahl:     15,
	},

	// E10 - Himbeeren (max 10 lfm)
	"Himbeeren": {
		Kategorie:     "E10",
		Einheit:       "lfm",
		Standardpreis: 8.0,
		MaxAnzahl:     10,
	},

	// E11 - Spargel (max 15 lfm)
	"Spargel": {
		Kategorie:     "E11",
		Einheit:       "lfm",
		Standardpreis: 10.0,
		MaxAnzahl:     15,
	},
}

// ERWEITERTE Lauben-Berechnung mit manueller Option
func (w *Wertermittlung) BerechneLaubeWert(laube LaubeDetails, aktuellerBauindex float64) float64 {
	// Falls manuell eingegeben, verwende manuellen Wert
	if laube.ManuellEingegeben {
		if laube.RestwertProzent < 0.0 {
			laube.RestwertProzent = 0.0
		}

		// Manueller Zeitwert direkt verwenden falls angegeben
		if laube.ManuellZeitwert > 0 {
			return laube.ManuellZeitwert
		}

		// Oder aus Restwert-Prozent berechnen
		grundwert := laube.HerstellungswertProQM * laube.Grundflaeche * aktuellerBauindex
		return grundwert * laube.RestwertProzent / 100
	}

	// AUTOMATISCHE Berechnung (bestehende Logik, korrigiert)
	grundwert := laube.HerstellungswertProQM * laube.Grundflaeche * aktuellerBauindex

	aktuellesJahr := w.Bewertungsjahr()

	// KORRIGIERT: Abschreibung beginnt im Jahr NACH Erstellung
	abschreibungsjahre := aktuellesJahr - laube.Erstellungsjahr - 1
	if abschreibungsjahre < 0 {
		abschreibungsjahre = 0
	}

	// Erwartete Lebensdauer nach Material
	var maxLebensdauer int
	var minRestwertProzent float64 = 15.0

	if laube.AbschreibungProzent <= 2.0 { // Steinlaube
		maxLebensdauer = 50
	} else { // Holzlaube
		maxLebensdauer = 33
	}

	// Abschreibung berechnen
	gesamtabschreibung := float64(abschreibungsjahre) * laube.AbschreibungProzent

	// Nach max. Lebensdauer: max. 15% Restwert
	if abschreibungsjahre >= maxLebensdauer {
		gesamtabschreibung = 85.0
	} else if gesamtabschreibung > 85.0 {
		gesamtabschreibung = 85.0
	}

	abschreibungsbetrag := grundwert * gesamtabschreibung / 100
	zeitwert := grundwert - abschreibungsbetrag

	// Mindestens 15% Restwert
	mindestRestwert := grundwert * minRestwertProzent / 100

	return math.Max(zeitwert, mindestRestwert)
}

// Bewertungsjahr ist das Jahr, bis zu dem abgeschrieben wird. Eine Korrektur
// behält das Datum ihrer Wertermittlung und rechnet deshalb nicht bis heute.
func (w *Wertermittlung) Bewertungsjahr() int {
	if w.Datum.IsZero() {
		return time.Now().Year()
	}
	return w.Datum.Year()
}

// NEU: Validierungsfunktion für manuelle Eingabe
func (l *LaubeDetails) ValidiereManuellEingabe() []string {
	var fehler []string

	if l.ManuellEingegeben {
		if l.RestwertProzent < 0.0 {
			fehler = append(fehler, "Restwert kann nicht negativ sein")
		}
		if l.ManuellZeitwert < 0.0 {
			fehler = append(fehler, "Manueller Zeitwert kann nicht negativ sein")
		}
		if strings.TrimSpace(l.Begruendung) == "" {
			fehler = append(fehler, "Begründung für manuelle Eingabe ist erforderlich")
		}
	}

	return fehler
}

func (w *Wertermittlung) BerechneGesamtwert() {
	w.GesamtWert = w.LaubeWert + w.BaulichkeitenWert + w.GemuseWert + w.ObstWert + w.ZierWert
}

var errUngueltigeZahl = errors.New("die Eingaben enthalten eine ungültige oder zu große Zahl")

// ErrWertermittlungVeraltet meldet eine Korrektur auf Grundlage eines Stands,
// den inzwischen jemand geändert oder gelöscht hat.
var ErrWertermittlungVeraltet = errors.New("diese Wertermittlung wurde inzwischen geändert; öffnen Sie sie erneut und übernehmen Sie Ihre Eingaben")

// Save legt ohne ID eine neue Wertermittlung samt Momentaufnahme des Pächters an.
// Mit ID korrigiert es die vorhandene, aber nur in der geladenen Version; Pächter
// und Inspektion bleiben dabei stehen. Vorgang ist in der Tabelle eindeutig: Ein
// zweites Speichern mit derselben Kennung scheitert, statt zu verdoppeln.
func (w *Wertermittlung) Save() error {
	w.BerechneGesamtwert()

	// Überlaufende Eingaben (z.B. "1e999") ergeben Inf bzw. NaN. Solche Werte
	// machen Protokoll und Summen unbrauchbar und lassen sich nicht als
	// Details ablegen. Ist ein Teilwert nicht endlich, ist es auch die Summe.
	if math.IsInf(w.GesamtWert, 0) || math.IsNaN(w.GesamtWert) {
		return errUngueltigeZahl
	}
	detailsJSON, err := json.Marshal(w.Details)
	if err != nil {
		log.Printf("ERROR: Wertermittlung der Parzelle %d: %v", w.ParzelleID, err)
		return errUngueltigeZahl
	}

	if w.ID == 0 {
		paechter, err := heutigerPaechterStand(w.ParzelleID)
		if err != nil {
			return err
		}
		w.Paechter, w.Version = paechter, 1
		name, adresse, email := paechter.werte()
		query := `INSERT INTO wertermittlungen (parzelle_id, inspektion_id, datum, laube_wert, 
                  baulichkeiten_wert, gemuese_wert, obst_wert, zier_wert, gesamt_wert, details,
                  paechter_name, paechter_adresse, paechter_email, vorgang)
                  VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULLIF(?, ''))`
		result, err := DB.Exec(query, w.ParzelleID, w.InspektionID, w.Datum, w.LaubeWert,
			w.BaulichkeitenWert, w.GemuseWert, w.ObstWert, w.ZierWert, w.GesamtWert, string(detailsJSON),
			name, adresse, email, w.Vorgang)
		if err != nil {
			return err
		}
		id, _ := result.LastInsertId()
		w.ID = int(id)
	} else {
		query := `UPDATE wertermittlungen SET datum=?, laube_wert=?, baulichkeiten_wert=?, 
                  gemuese_wert=?, obst_wert=?, zier_wert=?, gesamt_wert=?, details=?,
                  version=version+1, vorgang=NULLIF(?, '') WHERE id=? AND parzelle_id=? AND version=?`
		result, err := DB.Exec(query, w.Datum, w.LaubeWert, w.BaulichkeitenWert, w.GemuseWert,
			w.ObstWert, w.ZierWert, w.GesamtWert, string(detailsJSON), w.Vorgang, w.ID, w.ParzelleID, w.Version)
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return ErrWertermittlungVeraltet
		}
		w.Version++
	}
	return nil
}

// detailsLesen liest die gespeicherten Einzelangaben ein. Ein leeres Feld
// steht für "keine Einzelangaben", alles andere Unlesbare ist ein Fehler.
func (w *Wertermittlung) detailsLesen(detailsJSON string) error {
	if detailsJSON != "" {
		if err := json.Unmarshal([]byte(detailsJSON), &w.Details); err != nil {
			return fmt.Errorf("einzelangaben der Wertermittlung %d sind unlesbar: %w", w.ID, err)
		}
	}

	// Altbestand: Das Vorhandensein der Laube wurde nicht gespeichert. Angaben
	// zur Laube gab es aber nur, wenn sie als vorhanden erfasst war.
	if w.LaubeWert > 0 || w.Details.Laube != (LaubeDetails{}) {
		w.Details.Laube.Vorhanden = true
	}
	// Altbestand: Beim Teich stand der Preis statt der Kategorie. Der damals
	// gespeicherte Betrag bleibt, wie er ist.
	if kategorie, ok := teichTypAltbestand[w.Details.Zier.TeichTyp]; ok {
		w.Details.Zier.TeichTyp = kategorie
	}
	return nil
}

var teichTypAltbestand = map[string]string{"5": "F5", "7": "F6", "15": "F7"}

const wertermittlungColumns = `id, parzelle_id, inspektion_id, datum, laube_wert, baulichkeiten_wert,
	gemuese_wert, obst_wert, zier_wert, gesamt_wert, COALESCE(details, ''), erstellt_am, paechter_name, paechter_adresse, paechter_email,
	version, COALESCE(vorgang, '')`

// scanWertermittlung liest eine mit wertermittlungColumns abgefragte Zeile.
func scanWertermittlung(scan func(dest ...interface{}) error) (*Wertermittlung, error) {
	var w Wertermittlung
	var detailsJSON string
	var inspektionID sql.NullInt64
	var paechter paechterSpalten

	err := scan(&w.ID, &w.ParzelleID, &inspektionID, &w.Datum, &w.LaubeWert,
		&w.BaulichkeitenWert, &w.GemuseWert, &w.ObstWert, &w.ZierWert, &w.GesamtWert,
		&detailsJSON, &w.ErstelltAm, &paechter.name, &paechter.adresse, &paechter.email, &w.Version, &w.Vorgang)
	if err != nil {
		return nil, err
	}

	if inspektionID.Valid {
		id := int(inspektionID.Int64)
		w.InspektionID = &id
	}
	w.Paechter = paechter.stand()
	if err := w.detailsLesen(detailsJSON); err != nil {
		return nil, err
	}

	return &w, nil
}

func GetWertermittlungByParzelleID(parzelleID int) (*Wertermittlung, error) {
	return scanWertermittlung(DB.QueryRow(`SELECT `+wertermittlungColumns+`
              FROM wertermittlungen WHERE parzelle_id=? ORDER BY datum DESC, id DESC LIMIT 1`, parzelleID).Scan)
}

// WertermittlungGespeichert meldet, ob ein Speichervorgang schon ausgeführt ist.
func WertermittlungGespeichert(vorgang string) (bool, error) {
	var vorhanden bool
	err := DB.QueryRow(`SELECT EXISTS(SELECT 1 FROM wertermittlungen WHERE vorgang = ?)`, vorgang).Scan(&vorhanden)
	return vorhanden, err
}
