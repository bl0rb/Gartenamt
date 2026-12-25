package handlers

import (
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jung-kurt/gofpdf"

	"github.com/bl0rb/gartenamt/models"
	"github.com/bl0rb/gartenamt/services"

	"github.com/gorilla/mux"
)

const lghOrgName = "Landesbund der Gartenfreunde in Hamburg e.V."
const stromManuellFestwert = 80.0
const fruehestesJahr = 1800 // davor ist ein Baujahr ein Tippfehler

const wertermittlungEmpfangText = "Ich habe die Wertermittlung vor dem Kauf zur Einsicht erhalten. Mir ist bekannt, dass ich das Inventar nicht mit zu übernehmen brauche und die Laube auch leergeräumt zum ermittelten Wert übernehmen kann."

func WertermittlungHandler(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	parzelleID, err := strconv.Atoi(vars["parzelle_id"])
	if err != nil {
		// Gestylte Fehlerseite statt Plaintext — identisches Muster wie
		// InspektionHandler, damit ein veralteter/kaputter Link nicht aus
		// dem Layout fällt.
		RenderErrorPage(w, r, http.StatusBadRequest, "Ungültige Anfrage", "Die Parzellen-ID ist ungültig.", parzellenBasePath(r))
		return
	}

	parzelle, err := models.GetParzelleByID(parzelleID)
	if err != nil {
		renderLadefehler(w, r, err, "Diese Parzelle wurde nicht gefunden.")
		return
	}

	// Ohne diese Angabe legt das Speichern immer eine neue Wertermittlung an.
	var korrektur *models.Wertermittlung
	if eingabe := r.FormValue("korrektur_id"); eingabe != "" {
		id, _ := strconv.Atoi(eingabe)
		korrektur, err = models.GetWertermittlungByID(id)
		if err != nil {
			renderLadefehler(w, r, err, "Diese Wertermittlung wurde nicht gefunden.")
			return
		}
		if korrektur.ParzelleID != parzelle.ID {
			RenderErrorPage(w, r, http.StatusNotFound, "Nicht gefunden", "Diese Wertermittlung gehört nicht zu Parzelle "+parzelle.Nummer+".", parzellenBasePath(r))
			return
		}
	}

	if r.Method == "POST" {
		if err := handleWertermittlungPostMitService(r, parzelle, korrektur); err != nil {
			log.Printf("Fehler bei Wertermittlung POST: %v", err)
			renderWertermittlungForm(w, r, parzelle, nil, korrektur, "Die Wertermittlung konnte nicht gespeichert werden: "+err.Error())
			return
		}
		http.Redirect(w, r, parzellenBasePath(r)+"/"+strconv.Itoa(parzelleID), http.StatusSeeOther)
		return
	}

	handleWertermittlungGet(w, r, parzelle, korrektur)
}

// formularEingaben liest die Zahlen eines Formulars und sammelt Verstöße mit
// der Bezeichnung des Felds, damit alle Fehler auf einmal gemeldet werden.
// Leere Felder gelten als "keine Angabe" (0).
type formularEingaben struct {
	form   url.Values
	fehler []string
}

func (f *formularEingaben) melde(format string, args ...interface{}) {
	f.fehler = append(f.fehler, fmt.Sprintf(format, args...))
}

func (f *formularEingaben) text(feld string) string {
	return strings.TrimSpace(f.form.Get(feld))
}

func (f *formularEingaben) zahl(feld, bezeichnung string) float64 {
	return f.zahlAus(f.form.Get(feld), bezeichnung)
}

func (f *formularEingaben) zahlAus(eingabe, bezeichnung string) float64 {
	if strings.TrimSpace(eingabe) == "" {
		return 0
	}
	wert, err := services.ParseLocalizedFloat(eingabe)
	if err != nil {
		f.melde("%s: %q ist keine gültige Zahl", bezeichnung, eingabe)
		return 0
	}
	if wert < 0 {
		f.melde("%s darf nicht negativ sein", bezeichnung)
		return 0
	}
	return wert
}

// pflichtZahl ist zahlAus für Angaben, ohne die nicht gerechnet werden kann.
func (f *formularEingaben) pflichtZahl(eingabe, bezeichnung string) float64 {
	vorher := len(f.fehler)
	wert := f.zahlAus(eingabe, bezeichnung)
	if wert == 0 && len(f.fehler) == vorher {
		f.melde("%s fehlt", bezeichnung)
	}
	return wert
}

// jahr liest eine Jahreszahl bis einschließlich dieses Jahres.
func (f *formularEingaben) jahr(feld, bezeichnung string) int {
	eingabe := f.text(feld)
	if eingabe == "" {
		return 0
	}
	jahr, err := strconv.Atoi(eingabe)
	if heute := time.Now().Year(); err != nil || jahr < fruehestesJahr || jahr > heute {
		f.melde("%s muss eine Jahreszahl von %d bis %d sein", bezeichnung, fruehestesJahr, heute)
		return 0
	}
	return jahr
}

// auswahl prüft ein Feld mit festen Antworten; leer liefert die erste.
func (f *formularEingaben) auswahl(feld, bezeichnung string, erlaubt ...string) string {
	eingabe := f.text(feld)
	if eingabe == "" {
		return erlaubt[0]
	}
	if !slices.Contains(erlaubt, eingabe) {
		f.melde("%s: %q steht nicht zur Auswahl", bezeichnung, eingabe)
		return erlaubt[0]
	}
	return eingabe
}

// preisAuswahl ist auswahl für Felder, deren Antworten feste Preise sind.
func (f *formularEingaben) preisAuswahl(feld, bezeichnung string, erlaubt ...string) float64 {
	if f.text(feld) == "" {
		f.melde("%s fehlt", bezeichnung)
		return 0
	}
	preis, _ := strconv.ParseFloat(f.auswahl(feld, bezeichnung, erlaubt...), 64)
	return preis
}

// obstZeilen liest die Obstliste. Ganz leere Zeilen sind nicht benutzte
// Formularfelder, unvollständige werden abgelehnt.
func (f *formularEingaben) obstZeilen() []models.ObstDetail {
	var zeilen []models.ObstDetail
	for i, z := range obstEingaben(f.form) {
		if z.Art == "" && z.Anzahl == "" && z.EinzelPreis == "" {
			continue
		}
		name := fmt.Sprintf("Obst, Zeile %d", i+1)
		if z.Art == "" {
			f.melde("%s: Obstart fehlt", name)
			continue
		}
		name += " (" + z.Art + ")"
		anzahl := f.pflichtZahl(z.Anzahl, name+": Anzahl/Menge")
		einzelpreis := f.pflichtZahl(z.EinzelPreis, name+": Einzelpreis")
		zeilen = append(zeilen, models.ObstDetail{
			ID:          len(zeilen) + 1,
			Art:         z.Art,
			Anzahl:      anzahl,
			Einheit:     z.Einheit,
			EinzelPreis: einzelpreis,
			GesamtWert:  anzahl * einzelpreis,
		})
	}
	return zeilen
}

// obstEingabe ist eine Obstzeile, wie sie im Formular steht.
type obstEingabe struct {
	ID                                        int
	Art, Anzahl, Einheit, EinzelPreis, Gesamt string
}

// obstEingaben stellt die parallelen Listen des Formulars zu Zeilen zusammen.
// Fehlt in einer Liste ein Eintrag, bleibt das Feld der Zeile leer.
func obstEingaben(form url.Values) []obstEingabe {
	laenge := 0
	for _, feld := range []string{"obst_art[]", "obst_anzahl[]", "obst_einzelpreis[]"} {
		laenge = max(laenge, len(form[feld]))
	}
	wert := func(feld string, i int) string {
		if i < len(form[feld]) {
			return strings.TrimSpace(form[feld][i])
		}
		return ""
	}
	zeilen := make([]obstEingabe, laenge)
	for i := range zeilen {
		zeilen[i] = obstEingabe{ID: i + 1, Art: wert("obst_art[]", i), Anzahl: wert("obst_anzahl[]", i),
			Einheit: wert("obst_einheit[]", i), EinzelPreis: wert("obst_einzelpreis[]", i)}
		if zeilen[i].Einheit == "" {
			zeilen[i].Einheit = "Stück"
		}
	}
	return zeilen
}

// fehlendeVoraussetzungen nennt, was die Richtlinie vor einer Wertermittlung
// verlangt und hier noch fehlt. Das sperrt nicht, sondern wird angezeigt und im
// Protokoll festgehalten (Eigentümer-Entscheidung).
func fehlendeVoraussetzungen(parzelle *models.Parzelle, inspektion *models.Inspektion) []string {
	var fehlt []string
	if parzelle.KuendigungDatum == nil {
		fehlt = append(fehlt, "Für die Parzelle ist keine Kündigung eingetragen.")
	}
	if inspektion == nil {
		return append(fehlt, "Für den eingetragenen Pächter liegt keine Inspektion vor.")
	}
	if !inspektion.AuflagenErfuellt {
		offen := 0
		for _, m := range inspektion.Maengel {
			if !m.Erfuellt {
				offen++
			}
		}
		umfang := fmt.Sprintf("offene Mängel: %d", offen)
		if inspektion.WeitereAuflagen != "" {
			umfang += ", dazu weitere Auflagen"
		}
		fehlt = append(fehlt, fmt.Sprintf("Die Mängelbeseitigung nach der Inspektion vom %s ist nicht erfasst (%s).", inspektion.Datum.Format("02.01.2006"), umfang))
	}
	return fehlt
}

// vorgangsKennung bildet aus dem abgeschickten Formular die Kennung, mit der ein
// doppelter Klick auf Speichern erkannt wird. formular_id ist je geöffnetem
// Formular zufällig, geänderte Eingaben ergeben eine andere Kennung.
func vorgangsKennung(form url.Values) string {
	if form.Get("formular_id") == "" {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(form.Encode())))
}

func handleWertermittlungPostMitService(r *http.Request, parzelle *models.Parzelle, korrektur *models.Wertermittlung) error {
	if err := r.ParseForm(); err != nil {
		return fmt.Errorf("das Formular ist nicht lesbar: %w", err)
	}

	// Berechnungs-Service initialisieren
	berechnungsService := services.NewBerechnungsService(models.DB)

	wertermittlung := &models.Wertermittlung{
		ParzelleID: parzelle.ID,
		Datum:      time.Now(),
	}
	if korrektur != nil {
		// Eine Korrektur ändert die Angaben, nicht Anlass, Zeitpunkt und Pächter.
		wertermittlung.ID = korrektur.ID
		wertermittlung.Datum = korrektur.Datum
		wertermittlung.ErstelltAm = korrektur.ErstelltAm
		wertermittlung.InspektionID = korrektur.InspektionID
		wertermittlung.Paechter = korrektur.Paechter
		wertermittlung.Details.Voraussetzungen = korrektur.Details.Voraussetzungen
		wertermittlung.Version, _ = strconv.Atoi(r.FormValue("korrektur_version"))
	} else {
		if _, err := models.GetWertermittlungByParzelleID(parzelle.ID); lesefehler(err) != nil {
			return fmt.Errorf("die vorhandene Wertermittlung ist nicht lesbar: %w", err)
		}
		inspektion, err := aktuelleInspektion(parzelle)
		if err != nil {
			return fmt.Errorf("die Inspektion ist nicht lesbar: %w", err)
		}
		if inspektion != nil {
			wertermittlung.InspektionID = &inspektion.ID
		}
		wertermittlung.Details.Voraussetzungen = fehlendeVoraussetzungen(parzelle, inspektion)
	}
	wertermittlung.Vorgang = vorgangsKennung(r.PostForm)
	bewertungsjahr := wertermittlung.Bewertungsjahr()
	var err error

	eingaben := &formularEingaben{form: r.Form}
	var laubeWert float64 = 0

	// A. LAUBE - mit Service-Integration für Bauindex
	if r.FormValue("laube_vorhanden") == "true" {
		laubeDetails := models.LaubeDetails{
			Vorhanden:           true,
			Bauklasse:           eingaben.auswahl("laube_bauklasse", "Laube: Bauklasse", "", "A1", "A2", "A3", "A4", "A5", "A6"),
			Erstellungsjahr:     eingaben.jahr("laube_erstellungsjahr", "Laube: Erstellungsjahr"),
			Grundflaeche:        eingaben.pflichtZahl(r.FormValue("laube_grundflaeche"), "Laube: Grundfläche"),
			AbschreibungProzent: 3.0, // Standard für Holzlauben
		}
		if laubeDetails.Bauklasse == "" {
			eingaben.melde("Laube: Bauklasse fehlt")
		}
		if eingaben.text("laube_erstellungsjahr") == "" {
			eingaben.melde("Laube: Erstellungsjahr fehlt")
		}
		if eingaben.auswahl("laube_material", "Laube: Material", "holz", "stein") == "stein" {
			laubeDetails.AbschreibungProzent = 2.0
		}

		// Manuelle Eingabe prüfen
		if r.FormValue("laube_manuell") == "true" {
			laubeDetails.ManuellEingegeben = true
			laubeDetails.Begruendung = r.FormValue("laube_begruendung")
			laubeDetails.RestwertProzent = eingaben.zahl("laube_restwert_prozent", "Laube: Restwert in %")
			laubeDetails.ManuellZeitwert = eingaben.zahl("laube_manuell_zeitwert", "Laube: fester Zeitwert")
			laubeDetails.UeberschreitungBestaetigt = r.FormValue("laube_ueberschreitung_bestaetigt") == "true"
			if eingaben.text("laube_restwert_prozent") == "" && eingaben.text("laube_manuell_zeitwert") == "" {
				eingaben.melde("Laube: Restwert in %% oder fester Zeitwert fehlt")
			}
			for _, fehler := range laubeDetails.ValidiereManuellEingabe() {
				eingaben.melde("Laube: %s", fehler)
			}
		}

		// Ohne Herstellungswert ergäbe die Rechnung still 0 €. Nur ein fester
		// Zeitwert kommt ohne ihn aus.
		if laubeDetails.ManuellZeitwert > 0 {
			laubeDetails.HerstellungswertProQM = eingaben.zahl("laube_herstellungswert", "Laube: Herstellungswert")
		} else {
			laubeDetails.HerstellungswertProQM = eingaben.pflichtZahl(r.FormValue("laube_herstellungswert"), "Laube: Herstellungswert")
		}

		// DATENBANKBASIERTER Bauindex
		if laubeDetails.Bauindex = korrekturBauindex(korrektur); laubeDetails.Bauindex == 0 {
			laubeDetails.Bauindex, err = berechnungsService.GetAktuellerBauindex()
			if err != nil {
				return err
			}
		}

		// Laube-Wert berechnen (automatisch oder manuell)
		laubeWert = wertermittlung.BerechneLaubeWert(laubeDetails, laubeDetails.Bauindex)
		wertermittlung.Details.Laube = laubeDetails
	}

	// B. SONSTIGE BAULICHKEITEN - vereinfacht
	// Wege
	wegeFlaecheValue := eingaben.zahl("wege_flaeche", "Wege/Terrassen: Fläche")
	wegeQualitaetValue := 0.0
	if wegeFlaecheValue > 0 {
		wegeQualitaetValue = eingaben.preisAuswahl("wege_qualitaet", "Wege/Terrassen: Ausführung", "5", "7.5", "10")
	}
	wegeWert := wegeFlaecheValue * wegeQualitaetValue

	// Pforte
	pforteAktiv := r.FormValue("pforte_vorhanden") == "true"
	var pforteWert float64 = 0
	if pforteAktiv {
		pforteWert = eingaben.preisAuswahl("pforte_wert", "Pforte: Ausführung", "50", "75", "100")
	}

	// Strom- und Wasserversorgung
	var stromWert float64 = 0
	var wasserWert float64 = 0
	stromMaxBetrag := services.HamburgerRichtwerte.StromBetrag
	stromBeleg := 0.0
	stromBaujahr := 0
	stromHerstellungswert := 0.0
	stromAbschreibungProzent := 3.0
	stromBelegVorhanden := false
	stromBewertungsgrund := ""

	if r.FormValue("strom_vorhanden") == "true" {
		switch eingaben.auswahl("strom_variante", "Elektroanschluss: Bewertung", "ohne_beleg", "mit_beleg", "manuell_80") {
		case "manuell_80":
			stromWert = stromManuellFestwert
			stromHerstellungswert = stromManuellFestwert
			stromBewertungsgrund = "manuell_80"
		case "mit_beleg":
			stromBeleg = eingaben.zahl("strom_rechnung_betrag", "Elektroanschluss: Rechnungsbetrag")
			stromBaujahr = eingaben.jahr("strom_rechnung_jahr", "Elektroanschluss: Rechnungsjahr")
			if stromBaujahr == 0 {
				stromBaujahr = bewertungsjahr
			}
			stromHerstellungswert = min(stromBeleg, stromMaxBetrag)
			stromAbschreibungProzent = 3.0
			stromBelegVorhanden = true
			stromWert = berechneStromRestwert(stromHerstellungswert, stromBaujahr, bewertungsjahr, 3.0, 10.0)
			stromBewertungsgrund = "belegbasiert"
		default: // ohne_beleg
			stromHerstellungswert = stromMaxBetrag / 2 // 950.0
			laubeJahr := wertermittlung.Details.Laube.Erstellungsjahr
			if laubeJahr == 0 {
				laubeJahr = bewertungsjahr
			}
			stromBaujahr = laubeJahr
			laubeAbschreibung := wertermittlung.Details.Laube.AbschreibungProzent
			if laubeAbschreibung <= 0 {
				laubeAbschreibung = 3.0
			}
			stromAbschreibungProzent = laubeAbschreibung
			stromWert = berechneStromRestwert(stromHerstellungswert, stromBaujahr, bewertungsjahr, laubeAbschreibung, 10.0)
			stromBewertungsgrund = "ohne_beleg"
		}
	}

	if r.FormValue("wasser_vorhanden") == "true" {
		wasserWert = 37.50
	}

	wertermittlung.Details.Baulichkeiten = []models.BaulichkeitDetail{
		{Typ: "wege", Flaeche: wegeFlaecheValue, Qualitaet: wegeQualitaetValue, Aktiv: wegeFlaecheValue > 0, Restwert: wegeWert},
		{Typ: "pforte", Herstellungswert: pforteWert, Aktiv: pforteAktiv, Restwert: pforteWert},
		{Typ: "strom", Herstellungswert: stromHerstellungswert, Baujahr: stromBaujahr, Aktiv: r.FormValue("strom_vorhanden") == "true", BelegVorhanden: stromBelegVorhanden, Bewertungsgrund: stromBewertungsgrund, AbschreibungProzent: stromAbschreibungProzent, Restwert: stromWert},
		{Typ: "wasser", Herstellungswert: 37.50, Aktiv: r.FormValue("wasser_vorhanden") == "true", Restwert: wasserWert},
	}

	// D. OBSTGEHÖLZE - MIT SERVICE
	obstDetails := eingaben.obstZeilen()
	for i := range obstDetails {
		// DATENBANKBASIERTE Kategorie-Ermittlung
		preisInfo, err := berechnungsService.GetObstartPreis(obstDetails[i].Art)
		if lesefehler(err) != nil {
			return fmt.Errorf("die Obstarten sind nicht lesbar: %w", err)
		}
		obstDetails[i].Kategorie = "E1" // Default
		if err == nil {
			obstDetails[i].Kategorie = preisInfo.Kategorie
		}
	}
	wertermittlung.Details.Obst = obstDetails

	// E. GEMÜSE - MIT SERVICE
	einzelpflanzenZahl := eingaben.zahl("gemuese_einzelpflanzen_anzahl", "Gemüse: Einzelpflanzen")
	einzelpflanzen := int(einzelpflanzenZahl)
	if float64(einzelpflanzen) != einzelpflanzenZahl {
		eingaben.melde("Gemüse: Einzelpflanzen muss eine ganze Zahl sein")
	}
	reihenMeter := eingaben.zahl("gemuese_reihen_meter", "Gemüse: Reihenpflanzungen")
	kraeuterFlaeche := eingaben.zahl("kraeuter_flaeche", "Kräuter: Fläche")
	wertermittlung.Details.Gemuese = []models.GemuseDetail{
		{Art: "G1", Menge: float64(einzelpflanzen)},
		{Art: "G2", Menge: reihenMeter},
		{Art: "E9", Menge: kraeuterFlaeche},
	}

	// F. ZIERANPFLANZUNGEN - MIT SERVICE
	zier := models.ZierDetail{
		F1:           eingaben.zahl("zier_f1", "Zieranpflanzungen F1"),
		F2:           eingaben.zahl("zier_f2", "Zieranpflanzungen F2"),
		F3:           eingaben.zahl("zier_f3", "Zieranpflanzungen F3"),
		F4:           eingaben.zahl("zier_f4", "Zieranpflanzungen F4"),
		F8:           eingaben.zahl("rasen", "Rasenflächen F8"),
		TeichFlaeche: eingaben.zahl("teich_flaeche", "Gartenteich: Fläche"),
		TeichTyp:     eingaben.auswahl("teich_typ", "Gartenteich: Art", "F5", "F6", "F7"),
	}
	wertermittlung.Details.Zier = zier

	if len(eingaben.fehler) > 0 {
		return errors.New(strings.Join(eingaben.fehler, "; "))
	}

	// GESAMTE WERTERMITTLUNG MIT SERVICE BERECHNEN
	berechnet, err := berechnungsService.BerechneGesamtWertermittlung(
		laubeWert, wegeWert, pforteWert, stromWert, wasserWert,
		obstDetails,
		einzelpflanzen, reihenMeter, kraeuterFlaeche,
		map[string]float64{
			"F1": zier.F1, "F2": zier.F2, "F3": zier.F3, "F4": zier.F4, "F8": zier.F8,
			// Bewertet werden höchstens 15 m² Teich.
			zier.TeichTyp: min(zier.TeichFlaeche, services.HamburgerRichtwerte.TeichFlaeche),
		})

	if err != nil {
		return err
	}

	// Werte in finale Wertermittlung übertragen
	wertermittlung.LaubeWert = berechnet.LaubeWert
	wertermittlung.BaulichkeitenWert = berechnet.BaulichkeitenWert
	wertermittlung.ObstWert = berechnet.ObstWert
	wertermittlung.GemuseWert = berechnet.GemuseWert
	wertermittlung.ZierWert = berechnet.ZierWert
	wertermittlung.GesamtWert = berechnet.GesamtWert

	// Überschreitungen der Richtwerte werden nicht abgelehnt, sondern im
	// Protokoll und im Audit-Log festgehalten (Eigentümer-Entscheidung).
	wertermittlung.Details.Hinweise, err = berechnungsService.RichtwertHinweise(wertermittlung.Details, stromBeleg, parzelle.Groesse)
	if err != nil {
		return err
	}

	// Speichern
	if err := wertermittlung.Save(); err != nil {
		// Doppelter Klick: Derselbe Vorgang ist bereits gespeichert.
		if gespeichert, pruefErr := models.WertermittlungGespeichert(wertermittlung.Vorgang); pruefErr == nil && gespeichert {
			return nil
		}
		return err
	}
	if korrektur != nil {
		writeAudit(r, "WERTERMITTLUNG_KORRIGIERT",
			fmt.Sprintf("Wertermittlung %d vom %s, Parzelle %s", korrektur.ID, korrektur.Datum.Format("02.01.2006"), parzelle.Nummer), korrektur, wertermittlung)
	}
	if hinweise := wertermittlung.Details.Hinweise; len(hinweise) > 0 {
		writeAudit(r, "WERTERMITTLUNG_RICHTWERT_UEBERSCHRITTEN",
			fmt.Sprintf("Wertermittlung %d, Parzelle %s: %s", wertermittlung.ID, parzelle.Nummer, strings.Join(hinweise, "; ")), nil, hinweise)
	}
	return nil
}

// wertermittlungFuncMap liefert die Template-Funktionen der Wertermittlung.
// form sind die abgeschickten Eingaben nach einem gescheiterten Speicherversuch,
// sonst nil.
func wertermittlungFuncMap(form url.Values) template.FuncMap {
	return template.FuncMap{
		// feld liefert den Inhalt eines Formularfelds: nach einem
		// Speicherversuch unverändert die Eingabe, auch eine abgelehnte, sonst
		// den gespeicherten Wert. Nicht erfasste Zahlen (0) bleiben leer.
		"feld": func(name string, gespeichert interface{}) string {
			if form != nil {
				return form.Get(name)
			}
			switch wert := gespeichert.(type) {
			case float64:
				return zahlFuerFeld(wert)
			case int:
				return zahlFuerFeld(float64(wert))
			}
			return fmt.Sprint(gespeichert)
		},
		"div": func(a, b float64) float64 {
			if b == 0 {
				return 0
			}
			return a / b
		},
		"add": func(a, b float64) float64 {
			return a + b
		},
		"sub": func(a, b float64) float64 {
			return a - b
		},
		"printf": func(format string, args ...interface{}) string {
			return fmt.Sprintf(format, args...)
		},
		"baulichkeitByTyp": func(items []models.BaulichkeitDetail, typ string) models.BaulichkeitDetail {
			for _, item := range items {
				if item.Typ == typ {
					return item
				}
			}
			return models.BaulichkeitDetail{Typ: typ}
		},
		"gemueseMenge": func(items []models.GemuseDetail, art string) float64 {
			for _, item := range items {
				if item.Art == art {
					return item.Menge
				}
			}
			return 0
		},
	}
}

// zahlFuerFeld schreibt eine Zahl ungerundet für ein Eingabefeld.
func zahlFuerFeld(wert float64) string {
	if wert == 0 {
		return ""
	}
	return strconv.FormatFloat(wert, 'f', -1, 64)
}

// korrekturBauindex liefert den Bauindex, mit dem eine zu korrigierende
// Wertermittlung gerechnet wurde, 0 wenn es keinen gibt.
func korrekturBauindex(korrektur *models.Wertermittlung) float64 {
	if korrektur == nil {
		return 0
	}
	return korrektur.Details.Laube.Bauindex
}

func handleWertermittlungGet(w http.ResponseWriter, r *http.Request, parzelle *models.Parzelle, korrektur *models.Wertermittlung) {
	if korrektur != nil {
		renderWertermittlungForm(w, r, parzelle, korrektur, korrektur, "")
		return
	}
	// Bestehende Wertermittlung laden falls vorhanden
	wertermittlung, err := models.GetWertermittlungByParzelleID(parzelle.ID)
	if lesefehler(err) != nil {
		renderLadefehler(w, r, err, "")
		return
	}
	renderWertermittlungForm(w, r, parzelle, wertermittlung, nil, "")
}

// renderWertermittlungForm zeigt das Formular mit der gespeicherten
// Wertermittlung (nil, wenn es noch keine gibt) oder, mit errMsg, nach einem
// gescheiterten Speicherversuch mit genau den abgeschickten Eingaben. korrektur
// ist die ausdrücklich zur Korrektur gewählte Wertermittlung, sonst nil.
func renderWertermittlungForm(w http.ResponseWriter, r *http.Request, parzelle *models.Parzelle, wertermittlung, korrektur *models.Wertermittlung, errMsg string) {
	var form url.Values
	if errMsg != "" {
		form = r.Form
	}

	eingabe := models.Wertermittlung{}
	if wertermittlung != nil {
		eingabe = *wertermittlung
	}
	obst := obstEingaben(form)
	for i, o := range eingabe.Details.Obst {
		obst = append(obst, obstEingabe{ID: i + 1, Art: o.Art, Anzahl: zahlFuerFeld(o.Anzahl), Einheit: o.Einheit, EinzelPreis: zahlFuerFeld(o.EinzelPreis)})
	}
	for i := range obst {
		// Wie im Skript: Menge mal Preis der Zeile, unlesbare Angaben zählen 0.
		anzahl, _ := services.ParseLocalizedFloat(obst[i].Anzahl)
		preis, _ := services.ParseLocalizedFloat(obst[i].EinzelPreis)
		obst[i].Gesamt = fmt.Sprintf("%.2f", anzahl*preis)
	}

	// Kennung und Version stammen nach einem Fehler aus dem Formular: Eine
	// veraltete Korrektur bleibt veraltet, bis sie neu geöffnet wird.
	formularID, version, bewertungsjahr := rand.Text(), "", time.Now().Year()
	var voraussetzungen []string
	if korrektur != nil {
		version, bewertungsjahr = strconv.Itoa(korrektur.Version), korrektur.Bewertungsjahr()
		voraussetzungen = korrektur.Details.Voraussetzungen
	} else {
		inspektion, err := aktuelleInspektion(parzelle)
		if err != nil {
			renderLadefehler(w, r, err, "")
			return
		}
		voraussetzungen = fehlendeVoraussetzungen(parzelle, inspektion)
	}
	if form != nil {
		formularID, version = form.Get("formular_id"), form.Get("korrektur_version")
	}

	// Template laden und ausführen
	tmpl, err := LoadTemplateWithFuncs(wertermittlungFuncMap(form), "templates/layout.html", "templates/wertermittlung.html")
	if err != nil {
		log.Printf("Template Parse Error: %v", err)
		http.Error(w, "Template-Fehler", http.StatusInternalServerError)
		return
	}

	renderTemplate(w, r, tmpl, AddSessionToData(r, map[string]interface{}{
		"Title":             "Wertermittlung - Parzelle " + parzelle.Nummer,
		"Parzelle":          parzelle,
		"Wertermittlung":    wertermittlung,
		"Eingabe":           eingabe,
		"ObstEingaben":      obst,
		"Korrektur":         korrektur,
		"KorrekturVersion":  version,
		"FormularID":        formularID,
		"Voraussetzungen":   voraussetzungen,
		"Bewertungsjahr":    bewertungsjahr,
		"KorrekturBauindex": korrekturBauindex(korrektur),
		"Richtwerte":        services.HamburgerRichtwerte,
		"FruehestesJahr":    fruehestesJahr,
		"ParzellenBasePath": parzellenBasePath(r),
		"Error":             errMsg,
	}))
}

func berechneStromRestwert(herstellungswert float64, baujahr, bewertungsjahr int, abschreibungProzent float64, minRestwertProzent float64) float64 {
	if herstellungswert <= 0 {
		return 0
	}
	if baujahr <= 0 {
		return herstellungswert * 0.5
	}
	alter := bewertungsjahr - baujahr
	abschreibung := float64(alter) * abschreibungProzent / 100
	if abschreibung > 1.0 {
		abschreibung = 1.0
	}
	if abschreibung < 0 {
		abschreibung = 0
	}
	restwert := herstellungswert * (1 - abschreibung)
	if minRestwertProzent > 0 {
		minimum := herstellungswert * minRestwertProzent / 100
		if restwert < minimum {
			restwert = minimum
		}
	}
	return restwert
}

// Update the ProtokollHandler in wertermittlung_handler.go to handle both types
func ProtokollHandler(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	typ := vars["typ"]
	id, _ := strconv.Atoi(vars["id"])

	switch typ {
	case "wertermittlung":
		generateWertermittlungPDF(w, r, id)
	case "inspektion":
		generateInspektionPDF(w, r, id)
	default:
		// Gestylte Fehlerseite statt Plaintext - identisches Muster wie
		// WertermittlungHandler/InspektionHandler.
		RenderErrorPage(w, r, http.StatusBadRequest, "Ungültige Anfrage", "Unbekannter Protokoll-Typ.", parzellenBasePath(r))
	}
}

func generateWertermittlungPDF(w http.ResponseWriter, r *http.Request, id int) {
	wertermittlung, err := models.GetWertermittlungByID(id)
	if err != nil {
		renderLadefehler(w, r, err, "Diese Wertermittlung wurde nicht gefunden.")
		return
	}

	parzelle, err := models.GetParzelleByID(wertermittlung.ParzelleID)
	if err != nil {
		renderLadefehler(w, r, err, "Diese Parzelle wurde nicht gefunden.")
		return
	}

	pdf := gofpdf.New("P", "mm", "A4", "")
	tr := services.PDFTranslator(pdf)

	// Footer-Funktion registrieren
	pdf.SetFooterFunc(func() {
		pdf.SetY(-15)
		pdf.SetFont("Arial", "I", 8)
		pdf.SetTextColor(120, 120, 120)
		pdf.CellFormat(0, 5, tr(fmt.Sprintf("%s   |   Seite %d", lghOrgName, pdf.PageNo())), "", 0, "C", false, 0, "")
	})

	pdf.AddPage()

	pageW := 190.0
	leftX := 10.0
	// Seitenumbruch-Grenzwert und Zeilenhöhe für alle Tabellen
	const pageBreakY = 265.0
	const tableRowH = 7.0

	// ── Header-Balken ──────────────────────────────────────────────
	pdf.SetFillColor(35, 84, 133)
	pdf.Rect(leftX, 10, pageW, 18, "F")
	pdf.SetTextColor(255, 255, 255)
	pdf.SetFont("Arial", "B", 16)
	pdf.SetXY(leftX+2, 13)
	pdf.Cell(130, 9, tr("Wertermittlungsprotokoll"))
	pdf.SetFont("Arial", "", 10)
	pdf.SetXY(leftX+130, 14)
	pdf.Cell(58, 7, tr(wertermittlung.Datum.Format("02.01.2006")))

	// Unterzeile
	pdf.SetXY(leftX+2, 22)
	pdf.SetFont("Arial", "", 8)
	pdf.Cell(pageW-4, 5, tr(lghOrgName+" — Wertermittlung nach den Hamburger Richtlinien"))

	// ── Stammdaten-Block (grau hinterlegt, 2-spaltig) ──────────────
	pdf.SetFillColor(240, 244, 248)
	pdf.SetDrawColor(180, 195, 210)
	pdf.Rect(leftX, 32, pageW, 20, "FD")
	pdf.SetTextColor(35, 35, 35)

	// Linke Spalte
	pdf.SetFont("Arial", "B", 9)
	pdf.SetXY(leftX+3, 35)
	pdf.Cell(22, 5, tr("Parzelle:"))
	pdf.SetFont("Arial", "", 9)
	pdf.Cell(65, 5, tr(parzelle.Nummer))

	pdf.SetFont("Arial", "B", 9)
	pdf.SetXY(leftX+3, 41)
	pdfPaechter(pdf, tr, wertermittlung.Paechter)

	// Rechte Spalte
	pdf.SetFont("Arial", "B", 9)
	pdf.SetXY(leftX+97, 35)
	pdf.Cell(22, 5, tr("Verein:"))
	pdf.SetFont("Arial", "", 9)
	pdf.Cell(70, 5, tr(parzelle.Verein))

	pdf.SetFont("Arial", "B", 9)
	pdf.SetXY(leftX+97, 41)
	pdf.Cell(22, 5, tr("Datum:"))
	pdf.SetFont("Arial", "", 9)
	pdf.Cell(70, 5, tr(wertermittlung.Datum.Format("02.01.2006")))

	// ── Abschnittsüberschrift ──────────────────────────────────────
	pdf.SetXY(leftX, 56)
	pdf.SetFont("Arial", "B", 11)
	pdf.SetTextColor(35, 84, 133)
	pdf.Cell(pageW, 6, tr("Wertübersicht"))
	// Blaue Linie unter der Überschrift
	pdf.SetDrawColor(35, 84, 133)
	pdf.Line(leftX, 63, leftX+pageW, 63)
	pdf.SetDrawColor(180, 195, 210)

	// ── Tabellenkopf ──────────────────────────────────────────────
	pdf.SetXY(leftX, 65)
	pdf.SetFillColor(35, 84, 133)
	pdf.SetTextColor(255, 255, 255)
	pdf.SetFont("Arial", "B", 10)
	pdf.CellFormat(130, 8, tr("  Kategorie"), "1", 0, "L", true, 0, "")
	pdf.CellFormat(60, 8, tr("Wert ( \u20ac )"), "1", 1, "R", true, 0, "")

	// ── Tabellenzeilen (abwechselnd weiß/hellblau) ─────────────────
	pdf.SetTextColor(35, 35, 35)
	pdf.SetFont("Arial", "", 10)
	kategorien := []struct {
		Name string
		Wert float64
	}{
		{tr("Laube"), wertermittlung.LaubeWert},
		{tr("Baulichkeiten"), wertermittlung.BaulichkeitenWert},
		{tr("Obstgehölze"), wertermittlung.ObstWert},
		{tr("Gemüse/Kräuter"), wertermittlung.GemuseWert},
		{tr("Ziergehölze"), wertermittlung.ZierWert},
	}
	for i, kat := range kategorien {
		if i%2 == 0 {
			pdf.SetFillColor(255, 255, 255)
		} else {
			pdf.SetFillColor(235, 244, 253)
		}
		pdf.CellFormat(130, 7, tr("  ")+kat.Name, "1", 0, "L", true, 0, "")
		pdf.CellFormat(60, 7, tr(fmt.Sprintf("%.2f €", kat.Wert)), "1", 1, "R", true, 0, "")
	}

	// Gesamtwert-Zeile
	pdf.SetFillColor(35, 84, 133)
	pdf.SetTextColor(255, 255, 255)
	pdf.SetFont("Arial", "B", 11)
	pdf.SetDrawColor(35, 84, 133)
	pdf.CellFormat(130, 9, tr("  Gesamtwert"), "1", 0, "L", true, 0, "")
	pdf.CellFormat(60, 9, tr(fmt.Sprintf("%.2f €", wertermittlung.GesamtWert)), "1", 1, "R", true, 0, "")
	pdf.SetDrawColor(180, 195, 210)
	pdf.SetTextColor(35, 35, 35)

	// ── Baulichkeiten-Details ──────────────────────────────────────
	hasBaulichkeiten := false
	for _, b := range wertermittlung.Details.Baulichkeiten {
		if b.Restwert > 0 {
			hasBaulichkeiten = true
			break
		}
	}
	if hasBaulichkeiten {
		pdf.Ln(5)
		pdf.SetFont("Arial", "B", 11)
		pdf.SetTextColor(35, 84, 133)
		pdf.Cell(pageW, 6, tr("Baulichkeiten (Details)"))
		pdf.SetDrawColor(35, 84, 133)
		y := pdf.GetY() + 7
		pdf.Line(leftX, y, leftX+pageW, y)
		pdf.SetDrawColor(180, 195, 210)
		pdf.Ln(9)

		pdf.SetFillColor(35, 84, 133)
		pdf.SetTextColor(255, 255, 255)
		pdf.SetFont("Arial", "B", 10)
		pdf.CellFormat(130, 7, tr("  Position"), "1", 0, "L", true, 0, "")
		pdf.CellFormat(60, 7, tr("Wert ( \u20ac )"), "1", 1, "R", true, 0, "")
		pdf.SetTextColor(35, 35, 35)
		pdf.SetFont("Arial", "", 10)

		rowIdx := 0
		baulichkeitLabels := map[string]string{
			"wege":   "Wege/Terrassen",
			"pforte": "Pforte",
			"strom":  "Elektroanschluss",
			"wasser": "Wasserversorgung",
		}
		var bauUebertrag float64 = 0
		for _, b := range wertermittlung.Details.Baulichkeiten {
			if b.Restwert <= 0 {
				continue
			}
			// Seitenumbruch-Prüfung mit Übertrag
			if pdf.GetY()+tableRowH > pageBreakY {
				pdf.SetFillColor(220, 235, 252)
				pdf.SetTextColor(35, 35, 35)
				pdf.SetFont("Arial", "B", 10)
				pdf.CellFormat(130, 7, tr("  Übertrag"), "1", 0, "L", true, 0, "")
				pdf.CellFormat(60, 7, tr(fmt.Sprintf("%.2f €", bauUebertrag)), "1", 1, "R", true, 0, "")
				pdf.AddPage()
				pdf.SetFont("Arial", "B", 11)
				pdf.SetTextColor(35, 84, 133)
				pdf.Cell(pageW, 6, tr("Baulichkeiten (Details, Fortsetzung)"))
				bFortY := pdf.GetY() + 7
				pdf.SetDrawColor(35, 84, 133)
				pdf.Line(leftX, bFortY, leftX+pageW, bFortY)
				pdf.SetDrawColor(180, 195, 210)
				pdf.Ln(9)
				pdf.SetFillColor(35, 84, 133)
				pdf.SetTextColor(255, 255, 255)
				pdf.SetFont("Arial", "B", 10)
				pdf.CellFormat(130, 7, tr("  Position"), "1", 0, "L", true, 0, "")
				pdf.CellFormat(60, 7, tr("Wert ( \u20ac )"), "1", 1, "R", true, 0, "")
				pdf.SetFillColor(220, 235, 252)
				pdf.SetTextColor(35, 35, 35)
				pdf.SetFont("Arial", "B", 10)
				pdf.CellFormat(130, 7, tr("  Übertrag von voriger Seite"), "1", 0, "L", true, 0, "")
				pdf.CellFormat(60, 7, tr(fmt.Sprintf("%.2f €", bauUebertrag)), "1", 1, "R", true, 0, "")
				rowIdx = 0
			}
			label := baulichkeitLabels[b.Typ]
			if label == "" {
				label = capitalizeFirst(b.Typ)
			}
			if rowIdx%2 == 0 {
				pdf.SetFillColor(255, 255, 255)
			} else {
				pdf.SetFillColor(235, 244, 253)
			}
			pdf.SetFont("Arial", "", 10)
			pdf.SetTextColor(35, 35, 35)
			pdf.CellFormat(130, 7, tr("  ")+tr(label), "1", 0, "L", true, 0, "")
			pdf.CellFormat(60, 7, tr(fmt.Sprintf("%.2f €", b.Restwert)), "1", 1, "R", true, 0, "")
			bauUebertrag += b.Restwert
			rowIdx++
		}
	}

	// ── Laube-Berechnungsdetails ──────────────────────────────────
	laube := wertermittlung.Details.Laube
	if laube.Grundflaeche > 0 || laube.ManuellEingegeben {
		pdf.Ln(5)
		pdf.SetFont("Arial", "B", 11)
		pdf.SetTextColor(35, 84, 133)
		pdf.Cell(pageW, 6, tr("Laube (Berechnungsdetails)"))
		y := pdf.GetY() + 7
		pdf.SetDrawColor(35, 84, 133)
		pdf.Line(leftX, y, leftX+pageW, y)
		pdf.SetDrawColor(180, 195, 210)
		pdf.Ln(9)

		pdf.SetFillColor(35, 84, 133)
		pdf.SetTextColor(255, 255, 255)
		pdf.SetFont("Arial", "B", 10)
		pdf.CellFormat(130, 7, tr("  Parameter"), "1", 0, "L", true, 0, "")
		pdf.CellFormat(60, 7, tr("Wert"), "1", 1, "R", true, 0, "")
		pdf.SetTextColor(35, 35, 35)
		pdf.SetFont("Arial", "", 10)

		laubeRows := []struct {
			Label string
			Value string
		}{}

		if laube.ManuellEingegeben {
			laubeRows = append(laubeRows,
				struct{ Label, Value string }{tr("Bewertungsmethode"), tr("Manuelle Eingabe")},
			)
			if laube.Grundflaeche > 0 {
				laubeRows = append(laubeRows,
					struct{ Label, Value string }{tr("Grundfläche"), fmt.Sprintf("%.1f m²", laube.Grundflaeche)},
				)
			}
			if laube.HerstellungswertProQM > 0 {
				laubeRows = append(laubeRows,
					struct{ Label, Value string }{tr("Herstellungswert/m²"), fmt.Sprintf("%.2f \u20ac", laube.HerstellungswertProQM)},
				)
			}
			if laube.Bauindex > 0 {
				laubeRows = append(laubeRows,
					struct{ Label, Value string }{tr("Bauindex"), fmt.Sprintf("%.1f", laube.Bauindex)},
				)
			}
			if laube.ManuellZeitwert > 0 {
				laubeRows = append(laubeRows,
					struct{ Label, Value string }{tr("Manueller Zeitwert"), fmt.Sprintf("%.2f \u20ac", laube.ManuellZeitwert)},
				)
			} else if laube.RestwertProzent > 0 {
				laubeRows = append(laubeRows,
					struct{ Label, Value string }{tr("Restwert-Prozentsatz"), fmt.Sprintf("%.1f %%", laube.RestwertProzent)},
				)
			}
		} else {
			laubeRows = append(laubeRows,
				struct{ Label, Value string }{tr("Bewertungsmethode"), tr("Automatische Berechnung (Richtlinie)")},
			)
			if laube.Grundflaeche > 0 {
				laubeRows = append(laubeRows,
					struct{ Label, Value string }{tr("Grundfläche"), fmt.Sprintf("%.1f m²", laube.Grundflaeche)},
				)
			}
			if laube.HerstellungswertProQM > 0 {
				laubeRows = append(laubeRows,
					struct{ Label, Value string }{tr("Herstellungswert/m²"), fmt.Sprintf("%.2f \u20ac", laube.HerstellungswertProQM)},
				)
			}
			if laube.Bauindex > 0 {
				laubeRows = append(laubeRows,
					struct{ Label, Value string }{tr("Bauindex"), fmt.Sprintf("%.1f", laube.Bauindex)},
				)
			}
			if laube.Erstellungsjahr > 0 {
				laubeRows = append(laubeRows,
					struct{ Label, Value string }{tr("Erstellungsjahr"), fmt.Sprintf("%d", laube.Erstellungsjahr)},
				)
			}
			if laube.AbschreibungProzent > 0 {
				laubeRows = append(laubeRows,
					struct{ Label, Value string }{tr("Abschreibung p. a."), fmt.Sprintf("%.1f %%", laube.AbschreibungProzent)},
				)
			}
			if laube.AbschreibungJahre > 0 {
				laubeRows = append(laubeRows,
					struct{ Label, Value string }{tr("Abschreibungsjahre"), fmt.Sprintf("%d Jahre", laube.AbschreibungJahre)},
				)
			}
			if laube.Grundflaeche > 0 && laube.HerstellungswertProQM > 0 && laube.Bauindex > 0 {
				grundwert := laube.HerstellungswertProQM * laube.Grundflaeche * laube.Bauindex
				laubeRows = append(laubeRows,
					struct{ Label, Value string }{tr("Grundwert (Herstellungswert × Fläche × Bauindex)"), fmt.Sprintf("%.2f \u20ac", grundwert)},
				)
			}
		}

		laubeRowIdx := 0
		for _, row := range laubeRows {
			// Seitenumbruch-Prüfung (Laube zeigt Parameter, keinen summierten Übertragswert)
			if pdf.GetY()+tableRowH > pageBreakY {
				pdf.SetFillColor(220, 235, 252)
				pdf.SetTextColor(35, 35, 35)
				pdf.SetFont("Arial", "B", 10)
				pdf.CellFormat(130, 7, tr("  Fortsetzung auf nächster Seite"), "1", 0, "L", true, 0, "")
				pdf.CellFormat(60, 7, tr(""), "1", 1, "R", true, 0, "")
				pdf.AddPage()
				pdf.SetFont("Arial", "B", 11)
				pdf.SetTextColor(35, 84, 133)
				pdf.Cell(pageW, 6, tr("Laube (Berechnungsdetails, Fortsetzung)"))
				lFortY := pdf.GetY() + 7
				pdf.SetDrawColor(35, 84, 133)
				pdf.Line(leftX, lFortY, leftX+pageW, lFortY)
				pdf.SetDrawColor(180, 195, 210)
				pdf.Ln(9)
				pdf.SetFillColor(35, 84, 133)
				pdf.SetTextColor(255, 255, 255)
				pdf.SetFont("Arial", "B", 10)
				pdf.CellFormat(130, 7, tr("  Parameter"), "1", 0, "L", true, 0, "")
				pdf.CellFormat(60, 7, tr("Wert"), "1", 1, "R", true, 0, "")
				laubeRowIdx = 0
			}
			if laubeRowIdx%2 == 0 {
				pdf.SetFillColor(255, 255, 255)
			} else {
				pdf.SetFillColor(235, 244, 253)
			}
			pdf.SetFont("Arial", "", 10)
			pdf.SetTextColor(35, 35, 35)
			pdf.CellFormat(130, 7, tr("  ")+row.Label, "1", 0, "L", true, 0, "")
			pdf.CellFormat(60, 7, tr(row.Value), "1", 1, "R", true, 0, "")
			laubeRowIdx++
		}

		// Begründung anzeigen (für manuelle Eingabe)
		if len(laube.Begruendung) > 0 {
			pdf.Ln(3)
			pdf.SetFont("Arial", "B", 10)
			pdf.SetTextColor(35, 84, 133)
			pdf.Cell(pageW, 6, tr("Begründung:"))
			pdf.Ln(6)
			pdf.SetFont("Arial", "", 10)
			pdf.SetTextColor(35, 35, 35)
			pdf.SetFillColor(248, 248, 248)
			pdf.MultiCell(pageW, 6, tr(laube.Begruendung), "1", "", true)
		}
	}

	// ── Obstgehölze-Tabelle ────────────────────────────────────────
	if len(wertermittlung.Details.Obst) > 0 {
		pdf.Ln(5)
		pdf.SetFont("Arial", "B", 11)
		pdf.SetTextColor(35, 84, 133)
		pdf.Cell(pageW, 6, tr("Obstgehölze"))
		y := pdf.GetY() + 7
		pdf.SetDrawColor(35, 84, 133)
		pdf.Line(leftX, y, leftX+pageW, y)
		pdf.SetDrawColor(180, 195, 210)
		pdf.Ln(9)

		pdf.SetFillColor(35, 84, 133)
		pdf.SetTextColor(255, 255, 255)
		pdf.SetFont("Arial", "B", 10)
		pdf.CellFormat(85, 7, tr("  Art"), "1", 0, "L", true, 0, "")
		pdf.CellFormat(35, 7, tr("Menge"), "1", 0, "C", true, 0, "")
		pdf.CellFormat(35, 7, tr("Einzelpreis"), "1", 0, "R", true, 0, "")
		pdf.CellFormat(35, 7, tr("Gesamt"), "1", 1, "R", true, 0, "")
		pdf.SetTextColor(35, 35, 35)
		pdf.SetFont("Arial", "", 10)

		var obstUebertrag float64 = 0
		obstRowIdx := 0
		for _, obst := range wertermittlung.Details.Obst {
			// Seitenumbruch-Prüfung mit Übertrag
			if pdf.GetY()+tableRowH > pageBreakY {
				pdf.SetFillColor(220, 235, 252)
				pdf.SetTextColor(35, 35, 35)
				pdf.SetFont("Arial", "B", 10)
				pdf.CellFormat(155, 7, tr("  Übertrag"), "1", 0, "L", true, 0, "")
				pdf.CellFormat(35, 7, tr(fmt.Sprintf("%.2f €", obstUebertrag)), "1", 1, "R", true, 0, "")
				pdf.AddPage()
				pdf.SetFont("Arial", "B", 11)
				pdf.SetTextColor(35, 84, 133)
				pdf.Cell(pageW, 6, tr("Obstgehölze (Fortsetzung)"))
				oFortY := pdf.GetY() + 7
				pdf.SetDrawColor(35, 84, 133)
				pdf.Line(leftX, oFortY, leftX+pageW, oFortY)
				pdf.SetDrawColor(180, 195, 210)
				pdf.Ln(9)
				pdf.SetFillColor(35, 84, 133)
				pdf.SetTextColor(255, 255, 255)
				pdf.SetFont("Arial", "B", 10)
				pdf.CellFormat(85, 7, tr("  Art"), "1", 0, "L", true, 0, "")
				pdf.CellFormat(35, 7, tr("Menge"), "1", 0, "C", true, 0, "")
				pdf.CellFormat(35, 7, tr("Einzelpreis"), "1", 0, "R", true, 0, "")
				pdf.CellFormat(35, 7, tr("Gesamt"), "1", 1, "R", true, 0, "")
				pdf.SetFillColor(220, 235, 252)
				pdf.SetTextColor(35, 35, 35)
				pdf.SetFont("Arial", "B", 10)
				pdf.CellFormat(155, 7, tr("  Übertrag von voriger Seite"), "1", 0, "L", true, 0, "")
				pdf.CellFormat(35, 7, tr(fmt.Sprintf("%.2f €", obstUebertrag)), "1", 1, "R", true, 0, "")
				obstRowIdx = 0
			}
			if obstRowIdx%2 == 0 {
				pdf.SetFillColor(255, 255, 255)
			} else {
				pdf.SetFillColor(235, 244, 253)
			}
			pdf.SetFont("Arial", "", 10)
			pdf.SetTextColor(35, 35, 35)
			pdf.CellFormat(85, 7, tr("  ")+tr(obst.Art), "1", 0, "L", true, 0, "")
			pdf.CellFormat(35, 7, tr(strings.ReplaceAll(strconv.FormatFloat(obst.Anzahl, 'f', -1, 64), ".", ",")+" "+obst.Einheit), "1", 0, "C", true, 0, "")
			pdf.CellFormat(35, 7, tr(fmt.Sprintf("%.2f €", obst.EinzelPreis)), "1", 0, "R", true, 0, "")
			pdf.CellFormat(35, 7, tr(fmt.Sprintf("%.2f €", obst.GesamtWert)), "1", 1, "R", true, 0, "")
			obstUebertrag += obst.GesamtWert
			obstRowIdx++
		}
	}

	// ── Fehlende Voraussetzungen und überschrittene Richtwerte ─────
	for _, block := range []struct {
		titel     string
		eintraege []string
	}{
		{"Fehlende Voraussetzungen bei der Wertermittlung", wertermittlung.Details.Voraussetzungen},
		{"Abweichungen von den Richtwerten", wertermittlung.Details.Hinweise},
	} {
		if len(block.eintraege) == 0 {
			continue
		}
		pdf.Ln(5)
		if pdf.GetY()+25 > pageBreakY {
			pdf.AddPage()
		}
		pdf.SetFont("Arial", "B", 11)
		pdf.SetTextColor(35, 84, 133)
		pdf.Cell(pageW, 6, tr(block.titel))
		pdf.Ln(7)
		pdf.SetFont("Arial", "", 10)
		pdf.SetTextColor(35, 35, 35)
		pdf.SetFillColor(255, 243, 205)
		pdf.MultiCell(pageW, 6, tr("- "+strings.Join(block.eintraege, "\n- ")), "1", "L", true)
	}

	// ── Unterschriften-Block ───────────────────────────────────────
	// Immer vollständig: Einspruchshinweis, Erklärungen und alle
	// Unterschriften. Reicht der Platz nicht, beginnt der Block auf einer
	// neuen Seite, damit er nicht zerrissen wird.
	const unterschriftenHoehe = 180.0
	if pdf.GetY()+unterschriftenHoehe > pageBreakY {
		pdf.AddPage()
	}
	pdf.Ln(5)

	// Abschnitt: Wertermittlungskommission + drei Unterschriften
	pdf.SetFont("Arial", "B", 11)
	pdf.SetTextColor(35, 84, 133)
	pdf.Cell(pageW, 6, tr("Wertermittlungskommission"))
	pdf.SetDrawColor(35, 84, 133)
	yLine := pdf.GetY() + 7
	pdf.Line(leftX, yLine, leftX+pageW, yLine)
	pdf.SetDrawColor(180, 195, 210)
	pdf.Ln(12)

	// "Hamburg, den ___" Zeile
	pdf.SetFont("Arial", "", 10)
	pdf.SetTextColor(35, 35, 35)
	pdf.SetXY(leftX, pdf.GetY())
	pdf.Cell(60, 6, tr("Hamburg, den"))
	pdf.SetDrawColor(80, 80, 80)
	pdf.Line(leftX+35, pdf.GetY()+5, leftX+120, pdf.GetY()+5)
	pdf.Ln(15)

	// Drei Unterschrift-Zeilen für Wertermittler
	wertermittlerY := pdf.GetY()
	lineSpacing := 20.0
	colW := 55.0
	gap := 10.0

	for i := 0; i < 3; i++ {
		x := leftX + float64(i)*(colW+gap)
		pdf.Line(x, wertermittlerY, x+colW, wertermittlerY)
		pdf.SetXY(x, wertermittlerY+5)
		pdf.SetFont("Arial", "", 8)
		pdf.SetTextColor(80, 80, 80)
		pdf.Cell(colW, 4, tr(fmt.Sprintf("Wertermittler/in %d", i+1)))
	}
	pdf.Ln(lineSpacing)

	// Rechtlicher Hinweis-Block
	pdf.Ln(5)
	pdf.SetFont("Arial", "I", 9)
	pdf.SetTextColor(60, 60, 60)
	hinweisText := services.WertermittlungHinweisText
	pdf.MultiCell(pageW, 5, tr(hinweisText), "1", "", false)
	pdf.Ln(8)

	// "Ich erkläre mich einverstanden" + Vereinsstempel + Vorsitzende/r
	pdf.SetFont("Arial", "", 10)
	pdf.SetTextColor(35, 35, 35)
	pdf.MultiCell(pageW, 5, tr("Ich erkläre mich der vorstehenden Wertermittlung einverstanden."), "", "", false)
	pdf.Ln(6)

	// Stempel-Feld links, Unterschrift Vorsitzende/r rechts
	stempelY := pdf.GetY()
	pdf.SetDrawColor(150, 150, 150)
	pdf.Rect(leftX, stempelY, 60, 25, "D")
	pdf.SetFont("Arial", "I", 8)
	pdf.SetTextColor(150, 150, 150)
	pdf.SetXY(leftX+2, stempelY+9)
	pdf.Cell(56, 5, tr("Vereins-Stempel"))
	pdf.SetDrawColor(80, 80, 80)
	pdf.Line(leftX+75, stempelY+24, leftX+180, stempelY+24)
	pdf.SetFont("Arial", "", 8)
	pdf.SetTextColor(80, 80, 80)
	pdf.SetXY(leftX+75, stempelY+29)
	pdf.Cell(105, 4, tr("Datum, Unterschrift Vorsitzende/r"))
	pdf.SetY(stempelY + 35)

	// "Ich habe die Wertermittlung ..." Text
	pdf.Ln(5)
	pdf.SetFont("Arial", "", 10)
	pdf.SetTextColor(35, 35, 35)
	empfangText := wertermittlungEmpfangText
	pdf.MultiCell(pageW, 5, tr(empfangText), "", "", false)
	pdf.Ln(10)

	// Unterschriftszeilen: scheidende/r Pächter/in + Nachfolgepächter/in
	paechterSignY := pdf.GetY()
	paechterColW := 85.0
	paechterGap := 20.0
	pdf.SetDrawColor(80, 80, 80)
	pdf.Line(leftX, paechterSignY, leftX+paechterColW, paechterSignY)
	pdf.Line(leftX+paechterColW+paechterGap, paechterSignY, leftX+paechterColW+paechterGap+paechterColW, paechterSignY)
	pdf.SetFont("Arial", "", 8)
	pdf.SetTextColor(80, 80, 80)
	pdf.SetXY(leftX, paechterSignY+5)
	pdf.Cell(paechterColW, 4, tr("Datum, Unterschrift, scheidende/r Pächter/in"))
	pdf.SetXY(leftX+paechterColW+paechterGap, paechterSignY+5)
	pdf.Cell(paechterColW, 4, tr("Datum, Unterschrift, Nachfolgepächter/in"))

	// ── Ausgabe ────────────────────────────────────────────────────
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition",
		fmt.Sprintf("attachment; filename=wertermittlung_%d_%s.pdf",
			id, time.Now().Format("2006-01-02")))

	if err = pdf.Output(w); err != nil {
		// Header (Content-Type/Content-Disposition) sind hier bereits gesendet
		// und der PDF-Stream hat begonnen - RenderErrorPage kann keine
		// html/Layout-Antwort mehr aufsetzen, deshalb bleibt es bei http.Error.
		http.Error(w, "Fehler beim Generieren des PDFs", http.StatusInternalServerError)
		return
	}
}

// capitalizeFirst gibt s mit großgeschriebenem ersten Rune zurück.
func capitalizeFirst(s string) string {
	if s == "" {
		return s
	}
	r, size := utf8.DecodeRuneInString(s)
	return string(unicode.ToUpper(r)) + s[size:]
}
