package handlers

import (
	"errors"
	"fmt"
	"html/template"
	"log"
	"net/http"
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
const stromMaxBetrag = 1900.0
const fallbackBauindex = 44.3 // Fallback 2026, falls der Bauindex-Service nicht erreichbar ist

const wertermittlungHinweisText = "Gutachterliche Wertermittlung erstattet unabhängig davon, ob ein Rechtsanspruch auf Entschädigung besteht.\n" +
	"Der scheidende Pächter hat das Recht, binnen 2 Wochen nach Erhalt gegen die Wertermittlung des Vereins Einspruch beim Vereinsvorstand einzulegen und eine erneute Wertermittlung durch die Bezirks-Wertermittler zu verlangen (Satzung)."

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

	if r.Method == "POST" {
		if err := handleWertermittlungPostMitService(w, r, parzelleID); err != nil {
			log.Printf("Fehler bei Wertermittlung POST: %v", err)
			renderWertermittlungFehler(w, r, parzelle, err)
			return
		}
		http.Redirect(w, r, parzellenBasePath(r)+"/"+strconv.Itoa(parzelleID), http.StatusSeeOther)
		return
	}

	handleWertermittlungGet(w, r, parzelle)
}

func handleWertermittlungPostMitService(w http.ResponseWriter, r *http.Request, parzelleID int) error {
	// Berechnungs-Service initialisieren
	berechnungsService := services.NewBerechnungsService(models.DB)

	wertermittlung := &models.Wertermittlung{
		ParzelleID: parzelleID,
		Datum:      time.Now(),
	}
	existing, err := models.GetWertermittlungByParzelleID(parzelleID)
	if lesefehler(err) != nil {
		// Ohne die vorhandene ID entstünde sonst ein zweiter Datensatz.
		return fmt.Errorf("die vorhandene Wertermittlung ist nicht lesbar: %w", err)
	}
	if existing != nil {
		wertermittlung.ID = existing.ID
	}

	var laubeWert float64 = 0

	// A. LAUBE - mit Service-Integration für Bauindex
	if r.FormValue("laube_vorhanden") == "true" {
		laubeDetails := models.LaubeDetails{}

		// Grundlegende Laube-Daten
		if erstellungsjahr := r.FormValue("laube_erstellungsjahr"); erstellungsjahr != "" {
			if jahr, err := strconv.Atoi(erstellungsjahr); err == nil {
				laubeDetails.Erstellungsjahr = jahr
			}
		}

		if grundflaeche := r.FormValue("laube_grundflaeche"); grundflaeche != "" {
			if gf, err := strconv.ParseFloat(grundflaeche, 64); err == nil {
				laubeDetails.Grundflaeche = gf
			}
		}

		if herstellungswert := r.FormValue("laube_herstellungswert"); herstellungswert != "" {
			if hw, err := strconv.ParseFloat(herstellungswert, 64); err == nil {
				laubeDetails.HerstellungswertProQM = hw
			}
		}

		laubeDetails.Bauklasse = r.FormValue("laube_bauklasse")

		// Material und Abschreibung
		laubeDetails.AbschreibungProzent = 3.0 // Standard für Holzlauben
		if r.FormValue("laube_material") == "stein" {
			laubeDetails.AbschreibungProzent = 2.0
		}

		// DATENBANKBASIERTER Bauindex
		aktuellerBauindex, err := berechnungsService.GetAktuellerBauindex()
		if err != nil {
			aktuellerBauindex = fallbackBauindex
		}
		laubeDetails.Bauindex = aktuellerBauindex

		// Manuelle Eingabe prüfen
		if r.FormValue("laube_manuell") == "true" {
			laubeDetails.ManuellEingegeben = true
			laubeDetails.Begruendung = r.FormValue("laube_begruendung")

			// Restwert-Prozent verarbeiten
			if restwertProzent := r.FormValue("laube_restwert_prozent"); restwertProzent != "" {
				if rp, err := strconv.ParseFloat(restwertProzent, 64); err == nil {
					if rp > 15.0 {
						return errors.New("restwert darf maximal 15% betragen")
					}
					laubeDetails.RestwertProzent = rp
				}
			}

			// Alternativer manueller Zeitwert
			if manuellZeitwert := r.FormValue("laube_manuell_zeitwert"); manuellZeitwert != "" {
				if mz, err := strconv.ParseFloat(manuellZeitwert, 64); err == nil {
					laubeDetails.ManuellZeitwert = mz
				}
			}

			// Validierung der manuellen Eingabe
			if fehler := laubeDetails.ValidiereManuellEingabe(); len(fehler) > 0 {
				return errors.New("Validierungsfehler: " + strings.Join(fehler, ", "))
			}
		}

		// Laube-Wert berechnen (automatisch oder manuell)
		laubeWert = wertermittlung.BerechneLaubeWert(laubeDetails, aktuellerBauindex)
		wertermittlung.Details.Laube = laubeDetails
	}

	// B. SONSTIGE BAULICHKEITEN - vereinfacht
	var baulichkeitenWert float64 = 0
	var wegeWert float64 = 0

	// Wege
	wegeFlaecheValue := parseFloatSafe(r.FormValue("wege_flaeche"))
	wegeQualitaetValue := parseFloatSafe(r.FormValue("wege_qualitaet"))
	if wegeFlaecheValue > 0 {
		wegeWert = wegeFlaecheValue * wegeQualitaetValue
		baulichkeitenWert += wegeWert
	}

	// Pforte
	var pforteWert float64 = 0
	if r.FormValue("pforte_vorhanden") == "true" {
		if pforteWertStr := r.FormValue("pforte_wert"); pforteWertStr != "" {
			if wert, err := strconv.ParseFloat(pforteWertStr, 64); err == nil {
				pforteWert = wert
			}
		}
	}

	// Strom- und Wasserversorgung
	var stromWert float64 = 0
	var wasserWert float64 = 0
	stromBaujahr := 0
	stromHerstellungswert := 0.0
	stromAbschreibungProzent := 3.0
	stromBelegVorhanden := false
	stromBewertungsgrund := ""

	if r.FormValue("strom_vorhanden") == "true" {
		stromVariante := strings.TrimSpace(r.FormValue("strom_variante"))
		if stromVariante == "" {
			stromVariante = "ohne_beleg"
		}
		switch stromVariante {
		case "manuell_80":
			stromWert = stromManuellFestwert
			stromHerstellungswert = stromManuellFestwert
			stromBewertungsgrund = "manuell_80"
		case "mit_beleg":
			belegWert := parseFloatSafe(r.FormValue("strom_rechnung_betrag"))
			if rechnungsJahr := strings.TrimSpace(r.FormValue("strom_rechnung_jahr")); rechnungsJahr != "" {
				if jahr, err := strconv.Atoi(rechnungsJahr); err == nil {
					stromBaujahr = jahr
				}
			}
			if stromBaujahr == 0 {
				stromBaujahr = time.Now().Year()
			}
			stromHerstellungswert = belegWert
			if stromHerstellungswert > stromMaxBetrag {
				stromHerstellungswert = stromMaxBetrag
			}
			stromAbschreibungProzent = 3.0
			stromBelegVorhanden = true
			stromWert = berechneStromRestwert(stromHerstellungswert, stromBaujahr, 3.0, 10.0)
			stromBewertungsgrund = "belegbasiert"
		default: // ohne_beleg
			stromHerstellungswert = stromMaxBetrag / 2 // 950.0
			laubeJahr := wertermittlung.Details.Laube.Erstellungsjahr
			if laubeJahr == 0 {
				laubeJahr = time.Now().Year()
			}
			stromBaujahr = laubeJahr
			laubeAbschreibung := wertermittlung.Details.Laube.AbschreibungProzent
			if laubeAbschreibung <= 0 {
				laubeAbschreibung = 3.0
			}
			stromAbschreibungProzent = laubeAbschreibung
			stromWert = berechneStromRestwert(stromHerstellungswert, stromBaujahr, laubeAbschreibung, 10.0)
			stromBewertungsgrund = "ohne_beleg"
		}
	}

	if r.FormValue("wasser_vorhanden") == "true" {
		wasserWert = 37.50
	}

	baulichkeitenWert += pforteWert + stromWert + wasserWert
	wertermittlung.Details.Baulichkeiten = []models.BaulichkeitDetail{
		{Typ: "wege", Flaeche: wegeFlaecheValue, Qualitaet: wegeQualitaetValue, Aktiv: wegeFlaecheValue > 0, Restwert: wegeWert},
		{Typ: "pforte", Herstellungswert: parseFloatSafe(r.FormValue("pforte_wert")), Aktiv: r.FormValue("pforte_vorhanden") == "true", Restwert: pforteWert},
		{Typ: "strom", Herstellungswert: stromHerstellungswert, Baujahr: stromBaujahr, Aktiv: r.FormValue("strom_vorhanden") == "true", BelegVorhanden: stromBelegVorhanden, Bewertungsgrund: stromBewertungsgrund, AbschreibungProzent: stromAbschreibungProzent, Restwert: stromWert},
		{Typ: "wasser", Herstellungswert: 37.50, Aktiv: r.FormValue("wasser_vorhanden") == "true", Restwert: wasserWert},
	}

	// D. OBSTGEHÖLZE - MIT SERVICE
	var obstDetails []models.ObstDetail
	obstID := 1

	if err := r.ParseForm(); err == nil {
		obstArten := r.Form["obst_art[]"]
		obstAnzahlen := r.Form["obst_anzahl[]"]
		obstEinheiten := r.Form["obst_einheit[]"]
		obstEinzelpreise := r.Form["obst_einzelpreis[]"]

		for i := 0; i < len(obstArten) && i < len(obstAnzahlen); i++ {
			if obstArten[i] == "" {
				continue
			}

			anzahl, _ := strconv.ParseFloat(obstAnzahlen[i], 64)
			einzelpreis, _ := strconv.ParseFloat(obstEinzelpreise[i], 64)

			if anzahl > 0 && einzelpreis > 0 {
				// DATENBANKBASIERTE Kategorie-Ermittlung
				preisInfo, err := berechnungsService.GetObstartPreis(obstArten[i])
				kategorie := "E1" // Default
				if err == nil {
					kategorie = preisInfo.Kategorie
				}

				einheit := "Stück"
				if i < len(obstEinheiten) {
					einheit = obstEinheiten[i]
				}

				obstDetail := models.ObstDetail{
					ID:          obstID,
					Kategorie:   kategorie,
					Art:         obstArten[i],
					Anzahl:      int(anzahl),
					Einheit:     einheit,
					EinzelPreis: einzelpreis,
					GesamtWert:  anzahl * einzelpreis,
				}

				obstDetails = append(obstDetails, obstDetail)
				obstID++
			}
		}
	}

	wertermittlung.Details.Obst = obstDetails

	// E. GEMÜSE - MIT SERVICE
	einzelpflanzen, _ := strconv.Atoi(r.FormValue("gemuese_einzelpflanzen_anzahl"))
	reihenMeter, _ := strconv.ParseFloat(r.FormValue("gemuese_reihen_meter"), 64)
	kraeuterFlaeche, _ := strconv.ParseFloat(r.FormValue("kraeuter_flaeche"), 64)
	wertermittlung.Details.Gemuese = []models.GemuseDetail{
		{Art: "G1", Menge: float64(einzelpflanzen)},
		{Art: "G2", Menge: reihenMeter},
		{Art: "E9", Menge: kraeuterFlaeche},
	}

	// F. ZIERANPFLANZUNGEN - MIT SERVICE
	zierEintraege := map[string]float64{
		"F1": parseFloatSafe(r.FormValue("zier_f1")),
		"F2": parseFloatSafe(r.FormValue("zier_f2")),
		"F3": parseFloatSafe(r.FormValue("zier_f3")),
		"F4": parseFloatSafe(r.FormValue("zier_f4")),
		"F8": parseFloatSafe(r.FormValue("rasen")),
	}

	// Gartenteich
	if teichFlaeche := parseFloatSafe(r.FormValue("teich_flaeche")); teichFlaeche > 0 {
		if teichFlaeche > 15 {
			teichFlaeche = 15 // Max 15 m²
		}
		teichTyp := r.FormValue("teich_typ")
		zierEintraege[teichTyp] = teichFlaeche
	}
	wertermittlung.Details.Zier = models.ZierDetail{
		F1:           zierEintraege["F1"],
		F2:           zierEintraege["F2"],
		F3:           zierEintraege["F3"],
		F4:           zierEintraege["F4"],
		F8:           zierEintraege["F8"],
		TeichFlaeche: parseFloatSafe(r.FormValue("teich_flaeche")),
		TeichTyp:     r.FormValue("teich_typ"),
	}

	// GESAMTE WERTERMITTLUNG MIT SERVICE BERECHNEN
	berechnet, err := berechnungsService.BerechneGesamtWertermittlung(
		laubeWert, wegeWert, pforteWert, stromWert, wasserWert,
		obstDetails,
		einzelpflanzen, reihenMeter, kraeuterFlaeche,
		zierEintraege)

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

	// Speichern
	return wertermittlung.Save()
}

// wertermittlungFuncMap liefert die Template-Funktionen, die sowohl die
// normale Anzeige (handleWertermittlungGet) als auch die Fehler-Neuanzeige
// nach einem gescheiterten Speicherversuch (renderWertermittlungFehler)
// benötigen.
func wertermittlungFuncMap() template.FuncMap {
	return template.FuncMap{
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

func handleWertermittlungGet(w http.ResponseWriter, r *http.Request, parzelle *models.Parzelle) {
	// Bestehende Wertermittlung laden falls vorhanden
	wertermittlung, err := models.GetWertermittlungByParzelleID(parzelle.ID)
	if lesefehler(err) != nil {
		renderLadefehler(w, r, err, "")
		return
	}

	// Template laden und ausführen
	tmpl, err := LoadTemplateWithFuncs(wertermittlungFuncMap(), "templates/layout.html", "templates/wertermittlung.html")
	if err != nil {
		log.Printf("Template Parse Error: %v", err)
		http.Error(w, "Template-Fehler", http.StatusInternalServerError)
		return
	}

	data := map[string]interface{}{
		"Title":             "Wertermittlung - Parzelle " + parzelle.Nummer,
		"Parzelle":          parzelle,
		"Wertermittlung":    wertermittlung,
		"BauindexTabelle":   models.BauindexTabelle,
		"ParzellenBasePath": parzellenBasePath(r),
	}

	err = tmpl.ExecuteTemplate(w, "layout.html", data)
	if err != nil {
		log.Printf("Template Execute Error: %v", err)
		http.Error(w, "Template-Rendering-Fehler: "+err.Error(), http.StatusInternalServerError)
		return
	}
}

// renderWertermittlungFehler zeigt das Wertermittlung-Formular nach einem
// gescheiterten Speicherversuch erneut an, statt die Nutzerin/den Nutzer mit
// http.Error aus dem Layout zu werfen. Die skalaren Felder (Laube, B/C/E/F)
// werden best-effort aus r.Form rekonstruiert, damit nicht alles neu
// eingegeben werden muss; siehe wertermittlungFromForm.
func renderWertermittlungFehler(w http.ResponseWriter, r *http.Request, parzelle *models.Parzelle, formErr error) {
	berechnungsService := services.NewBerechnungsService(models.DB)
	aktuellerBauindex, err := berechnungsService.GetAktuellerBauindex()
	if err != nil {
		aktuellerBauindex = fallbackBauindex
	}

	wertermittlung := wertermittlungFromForm(r, parzelle.ID, aktuellerBauindex)

	tmpl, tmplErr := LoadTemplateWithFuncs(wertermittlungFuncMap(), "templates/layout.html", "templates/wertermittlung.html")
	if tmplErr != nil {
		log.Printf("Template Parse Error: %v", tmplErr)
		http.Error(w, "Template-Fehler", http.StatusInternalServerError)
		return
	}

	data := map[string]interface{}{
		"Title":             "Wertermittlung - Parzelle " + parzelle.Nummer,
		"Parzelle":          parzelle,
		"Wertermittlung":    wertermittlung,
		"BauindexTabelle":   models.BauindexTabelle,
		"ParzellenBasePath": parzellenBasePath(r),
		"Error":             "Die Wertermittlung konnte nicht gespeichert werden: " + formErr.Error(),
	}

	if execErr := tmpl.ExecuteTemplate(w, "layout.html", data); execErr != nil {
		log.Printf("Template Execute Error: %v", execErr)
	}
}

// wertermittlungFromForm rekonstruiert eine Wertermittlung best-effort aus
// r.Form, um das Formular nach einem Speicherfehler mit den bereits
// eingegebenen Werten erneut anzuzeigen, statt die Nutzerin/den Nutzer alles
// neu eingeben zu lassen. Es liest dieselben Feldnamen wie
// handleWertermittlungPostMitService, validiert dabei aber nichts - diese
// Rekonstruktion dient ausschließlich der Anzeige, nie dem Speichern.
func wertermittlungFromForm(r *http.Request, parzelleID int, aktuellerBauindex float64) *models.Wertermittlung {
	w := &models.Wertermittlung{ParzelleID: parzelleID, Datum: time.Now()}

	// A. Laube
	if r.FormValue("laube_vorhanden") == "true" {
		laube := models.LaubeDetails{}
		if jahr, err := strconv.Atoi(r.FormValue("laube_erstellungsjahr")); err == nil {
			laube.Erstellungsjahr = jahr
		}
		laube.Grundflaeche = parseFloatSafe(r.FormValue("laube_grundflaeche"))
		laube.HerstellungswertProQM = parseFloatSafe(r.FormValue("laube_herstellungswert"))
		laube.Bauklasse = r.FormValue("laube_bauklasse")
		laube.AbschreibungProzent = 3.0
		if r.FormValue("laube_material") == "stein" {
			laube.AbschreibungProzent = 2.0
		}
		laube.Bauindex = aktuellerBauindex

		if r.FormValue("laube_manuell") == "true" {
			laube.ManuellEingegeben = true
			laube.Begruendung = r.FormValue("laube_begruendung")
			laube.RestwertProzent = parseFloatSafe(r.FormValue("laube_restwert_prozent"))
			laube.ManuellZeitwert = parseFloatSafe(r.FormValue("laube_manuell_zeitwert"))
		}
		w.Details.Laube = laube
	}

	// B. Wege + Pforte
	wegeFlaeche := parseFloatSafe(r.FormValue("wege_flaeche"))
	wegeQualitaet := parseFloatSafe(r.FormValue("wege_qualitaet"))
	pforteAktiv := r.FormValue("pforte_vorhanden") == "true"
	pforteWert := parseFloatSafe(r.FormValue("pforte_wert"))

	// C. Strom + Wasser
	stromAktiv := r.FormValue("strom_vorhanden") == "true"
	stromVariante := strings.TrimSpace(r.FormValue("strom_variante"))
	if stromVariante == "" {
		stromVariante = "ohne_beleg"
	}
	stromHerstellungswert := 0.0
	stromBaujahr := 0
	stromBewertungsgrund := stromVariante
	switch stromVariante {
	case "manuell_80":
		stromHerstellungswert = stromManuellFestwert
	case "mit_beleg":
		stromBewertungsgrund = "belegbasiert"
		stromHerstellungswert = parseFloatSafe(r.FormValue("strom_rechnung_betrag"))
		if jahr, err := strconv.Atoi(strings.TrimSpace(r.FormValue("strom_rechnung_jahr"))); err == nil {
			stromBaujahr = jahr
		}
	default: // ohne_beleg
		stromHerstellungswert = stromMaxBetrag / 2
		stromBaujahr = w.Details.Laube.Erstellungsjahr
		if stromBaujahr == 0 {
			stromBaujahr = time.Now().Year()
		}
	}

	wasserAktiv := r.FormValue("wasser_vorhanden") == "true"

	w.Details.Baulichkeiten = []models.BaulichkeitDetail{
		{Typ: "wege", Flaeche: wegeFlaeche, Qualitaet: wegeQualitaet, Aktiv: wegeFlaeche > 0},
		{Typ: "pforte", Herstellungswert: pforteWert, Aktiv: pforteAktiv},
		{Typ: "strom", Herstellungswert: stromHerstellungswert, Baujahr: stromBaujahr, Aktiv: stromAktiv, Bewertungsgrund: stromBewertungsgrund},
		{Typ: "wasser", Herstellungswert: 37.50, Aktiv: wasserAktiv},
	}

	// D. Obstgehölze (best effort; Kategorie wird erst beim erneuten Speichern
	// über den Berechnungs-Service neu ermittelt, hier für die Anzeige nicht nötig)
	if err := r.ParseForm(); err == nil {
		obstArten := r.Form["obst_art[]"]
		obstAnzahlen := r.Form["obst_anzahl[]"]
		obstEinheiten := r.Form["obst_einheit[]"]
		obstEinzelpreise := r.Form["obst_einzelpreis[]"]

		var obstDetails []models.ObstDetail
		obstID := 1
		for i := 0; i < len(obstArten) && i < len(obstAnzahlen); i++ {
			if obstArten[i] == "" {
				continue
			}
			anzahl, _ := strconv.ParseFloat(obstAnzahlen[i], 64)
			var einzelpreis float64
			if i < len(obstEinzelpreise) {
				einzelpreis, _ = strconv.ParseFloat(obstEinzelpreise[i], 64)
			}
			if anzahl <= 0 || einzelpreis <= 0 {
				continue
			}
			einheit := "Stück"
			if i < len(obstEinheiten) {
				einheit = obstEinheiten[i]
			}
			obstDetails = append(obstDetails, models.ObstDetail{
				ID:          obstID,
				Art:         obstArten[i],
				Anzahl:      int(anzahl),
				Einheit:     einheit,
				EinzelPreis: einzelpreis,
				GesamtWert:  anzahl * einzelpreis,
			})
			obstID++
		}
		w.Details.Obst = obstDetails
	}

	// E. Gemüse
	einzelpflanzen, _ := strconv.Atoi(r.FormValue("gemuese_einzelpflanzen_anzahl"))
	reihenMeter := parseFloatSafe(r.FormValue("gemuese_reihen_meter"))
	kraeuterFlaeche := parseFloatSafe(r.FormValue("kraeuter_flaeche"))
	w.Details.Gemuese = []models.GemuseDetail{
		{Art: "G1", Menge: float64(einzelpflanzen)},
		{Art: "G2", Menge: reihenMeter},
		{Art: "E9", Menge: kraeuterFlaeche},
	}

	// F. Zieranpflanzungen
	w.Details.Zier = models.ZierDetail{
		F1:           parseFloatSafe(r.FormValue("zier_f1")),
		F2:           parseFloatSafe(r.FormValue("zier_f2")),
		F3:           parseFloatSafe(r.FormValue("zier_f3")),
		F4:           parseFloatSafe(r.FormValue("zier_f4")),
		F8:           parseFloatSafe(r.FormValue("rasen")),
		TeichFlaeche: parseFloatSafe(r.FormValue("teich_flaeche")),
		TeichTyp:     r.FormValue("teich_typ"),
	}

	return w
}

func berechneStromRestwert(herstellungswert float64, baujahr int, abschreibungProzent float64, minRestwertProzent float64) float64 {
	if herstellungswert <= 0 {
		return 0
	}
	if baujahr <= 0 {
		return herstellungswert * 0.5
	}
	alter := time.Now().Year() - baujahr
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

// parseFloatSafe liest unlesbare Eingaben als 0. Ein Überlauf bleibt als ±Inf
// erhalten, damit Wertermittlung.Save ihn ablehnt statt still 0 zu speichern.
func parseFloatSafe(s string) float64 {
	if s == "" {
		return 0
	}
	f, _ := strconv.ParseFloat(s, 64)
	return f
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
	tr := pdf.UnicodeTranslatorFromDescriptor("")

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
	pdf.Cell(22, 5, tr("Pächter:"))
	pdf.SetFont("Arial", "", 9)
	pdf.Cell(65, 5, tr(parzelle.PaechterName))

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
			pdf.CellFormat(35, 7, tr(fmt.Sprintf("%d %s", obst.Anzahl, obst.Einheit)), "1", 0, "C", true, 0, "")
			pdf.CellFormat(35, 7, tr(fmt.Sprintf("%.2f €", obst.EinzelPreis)), "1", 0, "R", true, 0, "")
			pdf.CellFormat(35, 7, tr(fmt.Sprintf("%.2f €", obst.GesamtWert)), "1", 1, "R", true, 0, "")
			obstUebertrag += obst.GesamtWert
			obstRowIdx++
		}
	}

	// ── Unterschriften-Block ───────────────────────────────────────
	// Kompakter 5-Linien-Platzhalter auf aktueller Seite, wenn genug Platz vorhanden,
	// sonst vollständiger Block auf neuer Seite.
	const kompaktSignaturHoehe = 90.0
	if pdf.GetY()+kompaktSignaturHoehe <= pageBreakY {
		// ── Kompakter Unterschriften-Block (5 Linien) ──────────────
		pdf.Ln(5)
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
		pdf.SetY(wertermittlerY + 22)

		// Stempel-Feld links, Unterschrift Vorsitzende/r rechts
		stempelY := pdf.GetY()
		pdf.SetDrawColor(150, 150, 150)
		pdf.Rect(leftX, stempelY, 60, 25, "D")
		pdf.SetFont("Arial", "I", 8)
		pdf.SetTextColor(150, 150, 150)
		pdf.SetXY(leftX+2, stempelY+9)
		pdf.Cell(56, 5, tr("Vereins-Stempel"))
		pdf.SetDrawColor(80, 80, 80)
		pdf.Line(leftX+75, stempelY+20, leftX+180, stempelY+20)
		pdf.SetFont("Arial", "", 8)
		pdf.SetTextColor(80, 80, 80)
		pdf.SetXY(leftX+75, stempelY+25)
		pdf.Cell(105, 4, tr("Datum, Unterschrift Vorsitzende/r"))
	} else {
		// ── Vollständiger Unterschriften-Block auf neuer Seite ─────
		pdf.AddPage()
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
		hinweisText := wertermittlungHinweisText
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
	}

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
