package services

import (
	"database/sql"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/bl0rb/gartenamt/models"
)

// Obergrenzen der Richtlinie. Überschreitungen lehnt die Anwendung nicht ab,
// sondern hält sie fest (siehe RichtwertHinweise). Das Formular bekommt
// dieselben Werte, damit seine Vorschau nicht davon abweicht.
type Richtwerte struct {
	LaubeFlaeche    float64 `json:"laube_flaeche"`    // m²
	RestwertProzent float64 `json:"restwert_prozent"` // manueller Restwert der Laube
	WegeFlaeche     float64 `json:"wege_flaeche"`     // m²
	StromBetrag     float64 `json:"strom_betrag"`     // €, höhere Belege werden gekappt
	ZierFlaeche     float64 `json:"zier_flaeche"`     // m², zugleich höchstens 1/3 der Parzelle
	TeichFlaeche    float64 `json:"teich_flaeche"`    // m², mehr wird nicht bewertet
}

var HamburgerRichtwerte = Richtwerte{LaubeFlaeche: 24, RestwertProzent: 15, WegeFlaeche: 40,
	StromBetrag: 1900, ZierFlaeche: 200, TeichFlaeche: 15}

type BerechnungsService struct {
	db *sql.DB
}

type PreisInfo struct {
	ID            int     `json:"id"`
	Name          string  `json:"name"`
	Kategorie     string  `json:"kategorie"`
	Einheit       string  `json:"einheit"`
	Standardpreis float64 `json:"standardpreis"`
	MaxAnzahl     int     `json:"max_anzahl"`
	MaxFlaeche    *int    `json:"max_flaeche,omitempty"`
}

func NewBerechnungsService(db *sql.DB) *BerechnungsService {
	return &BerechnungsService{db: db}
}

// Obstarten-Berechnungen
func (s *BerechnungsService) GetAllObstartenPreise() (map[string]PreisInfo, error) {
	query := `SELECT id, name, kategorie, einheit, standardpreis, max_anzahl 
              FROM obstarten WHERE aktiv = TRUE ORDER BY kategorie, name`
	rows, err := s.db.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	preise := make(map[string]PreisInfo)
	for rows.Next() {
		var p PreisInfo
		err := rows.Scan(&p.ID, &p.Name, &p.Kategorie, &p.Einheit, &p.Standardpreis, &p.MaxAnzahl)
		if err != nil {
			return nil, err
		}
		preise[p.Name] = p
	}
	return preise, rows.Err()
}

func (s *BerechnungsService) GetObstartPreis(obstart string) (PreisInfo, error) {
	query := `SELECT id, name, kategorie, einheit, standardpreis, max_anzahl 
              FROM obstarten WHERE name = ? AND aktiv = TRUE`
	row := s.db.QueryRow(query, obstart)

	var p PreisInfo
	err := row.Scan(&p.ID, &p.Name, &p.Kategorie, &p.Einheit, &p.Standardpreis, &p.MaxAnzahl)
	if err != nil {
		return PreisInfo{}, err
	}
	return p, nil
}

// BerechneObstWert summiert dieselben Werte, die auch in den Detailzeilen
// stehen. Der Einzelpreis ist je Position überschreibbar; ohne eigenen Preis
// gilt der aus den Stammdaten.
func (s *BerechnungsService) BerechneObstWert(obstEintraege []models.ObstDetail) (float64, error) {
	var gesamtwert float64

	for _, eintrag := range obstEintraege {
		preis := eintrag.EinzelPreis
		if preis <= 0 {
			preisInfo, err := s.GetObstartPreis(eintrag.Art)
			if errors.Is(err, sql.ErrNoRows) {
				return 0, fmt.Errorf("für die Obstart %s ist kein Preis hinterlegt", eintrag.Art)
			}
			if err != nil {
				return 0, err
			}
			preis = preisInfo.Standardpreis
		}
		gesamtwert += eintrag.Anzahl * preis
	}

	return gesamtwert, nil
}

// Zieranpflanzungen-Berechnungen

// GetAllZieranpflanzungsPreise liefert den Preis je Kategorie - für die API wie
// für die Berechnung auf dem Server. Sind in einem Altbestand mehrere Einträge
// einer Kategorie aktiv, gilt der älteste; neue Doppel lässt die Verwaltung
// nicht mehr zu.
func (s *BerechnungsService) GetAllZieranpflanzungsPreise() (map[string]PreisInfo, error) {
	query := `SELECT id, name, kategorie, preis_pro_qm, max_flaeche 
              FROM zieranpflanzungen WHERE aktiv = TRUE ORDER BY id DESC`
	rows, err := s.db.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	preise := make(map[string]PreisInfo)
	for rows.Next() {
		var p PreisInfo
		var maxFlaeche sql.NullInt64
		err := rows.Scan(&p.ID, &p.Name, &p.Kategorie, &p.Standardpreis, &maxFlaeche)
		if err != nil {
			return nil, err
		}

		p.Einheit = "m²"
		if maxFlaeche.Valid {
			val := int(maxFlaeche.Int64)
			p.MaxFlaeche = &val
		}

		preise[p.Kategorie] = p
	}
	return preise, rows.Err()
}

func (s *BerechnungsService) BerechneZierWert(zierEintraege map[string]float64) (float64, error) {
	preise, err := s.GetAllZieranpflanzungsPreise()
	if err != nil {
		return 0, err
	}

	// Feste Reihenfolge, damit gleiche Eingaben immer dieselbe Summe ergeben.
	kategorien := make([]string, 0, len(zierEintraege))
	for kategorie, flaeche := range zierEintraege {
		if flaeche > 0 {
			kategorien = append(kategorien, kategorie)
		}
	}
	sort.Strings(kategorien)

	var gesamtwert float64
	for _, kategorie := range kategorien {
		preis, ok := preise[kategorie]
		if !ok {
			return 0, fmt.Errorf("für die Zieranpflanzung %s ist kein Preis hinterlegt (Stammdaten, Zieranpflanzungen)", kategorie)
		}
		gesamtwert += zierEintraege[kategorie] * preis.Standardpreis
	}

	return gesamtwert, nil
}

// Gemüse-Berechnungen

// GetGemusePreise liefert die festen Preise der Richtlinie. Anders als Obst und
// Zieranpflanzungen sind sie nicht Teil der Stammdaten.
func (s *BerechnungsService) GetGemusePreise() map[string]float64 {
	return map[string]float64{
		"G1": 0.75, // Einzelpflanzen
		"G2": 1.00, // Reihenpflanzungen
		"E9": 5.00, // Kräuter
	}
}

func (s *BerechnungsService) BerechneGemuseWert(einzelpflanzen int, reihenMeter, kraeuterFlaeche float64) float64 {
	preise := s.GetGemusePreise()
	return float64(einzelpflanzen)*preise["G1"] + reihenMeter*preise["G2"] + kraeuterFlaeche*preise["E9"]
}

// Baulichkeiten-Berechnungen
type BaulichkeitInfo struct {
	Name                string  `json:"name"`
	Kategorie           string  `json:"kategorie"`
	Standardpreis       float64 `json:"standardpreis"`
	Einheit             string  `json:"einheit"`
	AbschreibungProzent float64 `json:"abschreibung_prozent"`
	LebensdauerJahre    int     `json:"lebensdauer_jahre"`
}

func (s *BerechnungsService) GetBaulichkeitenPreise() (map[string]BaulichkeitInfo, error) {
	query := `SELECT name, kategorie, standardpreis, einheit, abschreibung_prozent, lebensdauer_jahre 
              FROM baulichkeiten_arten WHERE aktiv = TRUE`
	rows, err := s.db.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	infos := make(map[string]BaulichkeitInfo)
	for rows.Next() {
		var info BaulichkeitInfo
		err := rows.Scan(&info.Name, &info.Kategorie, &info.Standardpreis,
			&info.Einheit, &info.AbschreibungProzent, &info.LebensdauerJahre)
		if err != nil {
			continue
		}
		infos[info.Kategorie] = info
	}
	return infos, nil
}

// Bauindex-Berechnungen

// GetAktuellerBauindex liefert den jüngsten Bauindex der Stammdaten. Ohne
// Eintrag gibt es keinen Ersatzwert: eine Laube wäre damit falsch bewertet,
// ohne dass es jemand merkt.
func (s *BerechnungsService) GetAktuellerBauindex() (float64, error) {
	var bauindex float64
	err := s.db.QueryRow(`SELECT bauindex FROM bauindex_tabelle ORDER BY jahr DESC LIMIT 1`).Scan(&bauindex)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, errors.New("es ist kein Bauindex hinterlegt (Stammdaten, Bauindex)")
	}
	if err != nil {
		return 0, fmt.Errorf("der Bauindex ist nicht lesbar: %w", err)
	}
	return bauindex, nil
}

// Vollständige Wertermittlungs-Berechnung
func (s *BerechnungsService) BerechneGesamtWertermittlung(
	laubeWert, wegeWert, pforteWert, stromWert, wasserWert float64,
	obstEintraege []models.ObstDetail,
	einzelpflanzen int, reihenMeter, kraeuterFlaeche float64,
	zierEintraege map[string]float64) (models.Wertermittlung, error) {

	var wertermittlung models.Wertermittlung

	// Baulichkeiten
	wertermittlung.BaulichkeitenWert = wegeWert + pforteWert + stromWert + wasserWert

	// Obst
	obstWert, err := s.BerechneObstWert(obstEintraege)
	if err != nil {
		return wertermittlung, err
	}
	wertermittlung.ObstWert = obstWert

	// Gemüse
	wertermittlung.GemuseWert = s.BerechneGemuseWert(einzelpflanzen, reihenMeter, kraeuterFlaeche)

	// Zier
	zierWert, err := s.BerechneZierWert(zierEintraege)
	if err != nil {
		return wertermittlung, err
	}
	wertermittlung.ZierWert = zierWert

	// Laube (wird separat berechnet)
	wertermittlung.LaubeWert = laubeWert

	// Gesamtwert
	wertermittlung.BerechneGesamtwert()

	return wertermittlung, nil
}

// RichtwertHinweise listet auf, wo die Angaben die Obergrenzen der Richtlinie
// oder der Stammdaten überschreiten. stromBeleg ist der Rechnungsbetrag vor der
// Kappung. templates/wertermittlung.html zeigt dieselben Hinweise schon bei der
// Eingabe (grenzwertHinweise) - Änderungen gehören an beide Stellen.
func (s *BerechnungsService) RichtwertHinweise(d models.WertermittlungDetails, stromBeleg, parzellenGroesse float64) ([]string, error) {
	obstPreise, err := s.GetAllObstartenPreise()
	if err != nil {
		return nil, err
	}
	zierPreise, err := s.GetAllZieranpflanzungsPreise()
	if err != nil {
		return nil, err
	}

	grenzen := HamburgerRichtwerte
	var hinweise []string
	hinweis := func(format string, args ...interface{}) {
		hinweise = append(hinweise, fmt.Sprintf(format, args...))
	}

	laube := d.Laube
	if laube.Grundflaeche > grenzen.LaubeFlaeche {
		hinweis("Laube: Grundfläche %s m² über der Obergrenze von %s m²", mengeText(laube.Grundflaeche), mengeText(grenzen.LaubeFlaeche))
	}
	if laube.ManuellEingegeben {
		bestaetigung := "ohne Bestätigung"
		if laube.UeberschreitungBestaetigt {
			bestaetigung = "bewusst bestätigt"
		}
		grundwert := laube.HerstellungswertProQM * laube.Grundflaeche * laube.Bauindex
		grenze := grundwert * grenzen.RestwertProzent / 100
		switch {
		case laube.ManuellZeitwert > 0 && grundwert <= 0:
			hinweis("Laube: fester Zeitwert %s €, die Grenze von %s %% ist ohne Herstellungswert nicht prüfbar",
				betragText(laube.ManuellZeitwert), mengeText(grenzen.RestwertProzent))
		case laube.ManuellZeitwert > grenze+0.005:
			hinweis("Laube: fester Zeitwert %s € über der Grenze von %s %% des Grundwerts (%s €), %s",
				betragText(laube.ManuellZeitwert), mengeText(grenzen.RestwertProzent), betragText(grenze), bestaetigung)
		case laube.ManuellZeitwert <= 0 && laube.RestwertProzent > grenzen.RestwertProzent:
			hinweis("Laube: Restwert %s %% über der Grenze von %s %%, %s",
				mengeText(laube.RestwertProzent), mengeText(grenzen.RestwertProzent), bestaetigung)
		}
	}

	for _, b := range d.Baulichkeiten {
		if b.Typ == "wege" && b.Flaeche > grenzen.WegeFlaeche {
			hinweis("Wege/Terrassen: %s m² über der Obergrenze von %s m²", mengeText(b.Flaeche), mengeText(grenzen.WegeFlaeche))
		}
	}
	if stromBeleg > grenzen.StromBetrag {
		hinweis("Elektroanschluss: Rechnungsbetrag %s € über dem Höchstbetrag, angesetzt sind %s €", betragText(stromBeleg), betragText(grenzen.StromBetrag))
	}

	// Die Höchstmenge gilt je Obstart, auch wenn sie auf mehrere Zeilen verteilt ist.
	mengen := map[string]float64{}
	var arten []string
	for _, o := range d.Obst {
		if _, ok := mengen[o.Art]; !ok {
			arten = append(arten, o.Art)
		}
		mengen[o.Art] += o.Anzahl
	}
	for _, art := range arten {
		if info, ok := obstPreise[art]; ok && info.MaxAnzahl > 0 && mengen[art] > float64(info.MaxAnzahl) {
			hinweis("Obstgehölze: %s %s %s über der Höchstmenge von %d %s", mengeText(mengen[art]), info.Einheit, art, info.MaxAnzahl, info.Einheit)
		}
	}

	zier := []struct {
		kategorie string
		flaeche   float64
	}{{"F1", d.Zier.F1}, {"F2", d.Zier.F2}, {"F3", d.Zier.F3}, {"F4", d.Zier.F4}, {"F8", d.Zier.F8}, {d.Zier.TeichTyp, d.Zier.TeichFlaeche}}
	summe := 0.0
	for i, z := range zier {
		summe += z.flaeche
		istTeich := i == len(zier)-1
		if istTeich && z.flaeche > grenzen.TeichFlaeche {
			hinweis("Gartenteich: %s m² über der Obergrenze, bewertet sind %s m²", mengeText(z.flaeche), mengeText(grenzen.TeichFlaeche))
		} else if hoechst := zierPreise[z.kategorie].MaxFlaeche; hoechst != nil && *hoechst > 0 && z.flaeche > float64(*hoechst) {
			hinweis("Zieranpflanzungen %s: %s m² über der Obergrenze von %d m²", z.kategorie, mengeText(z.flaeche), *hoechst)
		}
	}
	grenze := grenzen.ZierFlaeche
	if parzellenGroesse > 0 {
		grenze = math.Min(grenze, parzellenGroesse/3)
	}
	if summe > grenze+0.005 {
		hinweis("Zieranpflanzungen: insgesamt %s m² über der Obergrenze von %s m² (1/3 der Parzelle, höchstens %s m²)",
			mengeText(summe), mengeText(grenze), mengeText(grenzen.ZierFlaeche))
	}
	return hinweise, nil
}

// mengeText schreibt eine Menge mit höchstens zwei Nachkommastellen und Komma.
func mengeText(v float64) string {
	return strings.ReplaceAll(strconv.FormatFloat(math.Round(v*100)/100, 'f', -1, 64), ".", ",")
}

func betragText(v float64) string {
	return strings.ReplaceAll(strconv.FormatFloat(v, 'f', 2, 64), ".", ",")
}
