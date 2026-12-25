package handlers

import (
	"errors"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/bl0rb/gartenamt/models"
	"github.com/bl0rb/gartenamt/services"

	"github.com/gorilla/mux"
)

// eingabeFehler ist eine Meldung für die Person am Formular. Alle übrigen
// Fehler sind technisch und stehen nur im Log.
type eingabeFehler string

func (e eingabeFehler) Error() string { return string(e) }

// stammdatenFehler liefert die Formularmeldung zu err. Technische Fehler
// beantwortet sie selbst mit einer Fehlerseite, dann ist ok false.
func stammdatenFehler(w http.ResponseWriter, r *http.Request, err error) (meldung string, ok bool) {
	var eingabe eingabeFehler
	switch {
	case errors.As(err, &eingabe):
		return eingabe.Error(), true
	case errors.Is(err, models.ErrNameVergeben), isUniqueConstraintViolation(err):
		return models.ErrNameVergeben.Error(), true
	case lesefehler(err) == nil:
		return "Der Eintrag wurde inzwischen gelöscht.", true
	}
	log.Printf("ERROR: %s: %v", r.URL.Path, err)
	RenderErrorPage(w, r, http.StatusInternalServerError, "Es ist ein Fehler aufgetreten", "Der Eintrag konnte nicht gespeichert werden.", r.URL.Path)
	return "", false
}

// stammdatenAudit protokolliert das Speichern eines Stammdatensatzes. vorher
// ist nil bei einem neuen Eintrag und nicht aktiv bei einem zuvor gelöschten.
func stammdatenAudit(r *http.Request, aktion, bezeichnung string, vorher, nachher interface{}) {
	felder := auditFelder(vorher)
	switch {
	case felder == nil:
		writeAudit(r, aktion+"_ANGELEGT", bezeichnung+" angelegt", nil, nachher)
	case felder["aktiv"] == false:
		writeAudit(r, aktion+"_REAKTIVIERT", bezeichnung+" nach Löschung wieder angelegt ("+auditAenderungen(vorher, nachher)+")", vorher, nachher)
	default:
		writeAudit(r, aktion+"_GEAENDERT", bezeichnung+" geändert ("+auditAenderungen(vorher, nachher)+")", vorher, nachher)
	}
}

// AdminDashboardHandler zeigt die fachliche Arbeitsübersicht (Handlungsbedarf,
// Kennzahlen, Letzte Aktivitäten, Schnellzugriff). Seit der Eigentümer-
// Entscheidung vom 26.08.2026 ist die App eine Arbeitsoberfläche für die
// Vereinsverwaltung: dieses Dashboard liegt darum top-level unter /dashboard
// und nicht mehr unter /admin - /admin ist seither nur noch technische und
// strukturelle Administration. Die Kennzahlen, der Handlungsbedarf- und der
// Aktivitäten-Block kommen aus models/dashboard_stats.go.
func AdminDashboardHandler(w http.ResponseWriter, r *http.Request) {
	stats, statsErr := models.GetDashboardStats()
	handlungsbedarf, handlungsbedarfErr := models.GetDashboardHandlungsbedarf()
	aktivitaeten, aktivitaetenErr := models.GetLetzteAktivitaeten(8)
	if err := errors.Join(statsErr, handlungsbedarfErr, aktivitaetenErr); err != nil {
		// Nullwerte würden als "Kein Handlungsbedarf" erscheinen und
		// überschrittene Fristen verdecken.
		log.Printf("ERROR: Dashboard konnte nicht geladen werden: %v", err)
		RenderErrorPage(w, r, http.StatusInternalServerError, "Es ist ein Fehler aufgetreten", "Das Dashboard konnte nicht geladen werden.", "/")
		return
	}

	tmpl := template.Must(LoadTemplate("templates/layout.html", "templates/dashboard.html"))
	renderTemplate(w, r, tmpl, AddSessionToData(r, map[string]interface{}{
		"Title":              "Dashboard",
		"Stats":              stats,
		"Handlungsbedarf":    handlungsbedarf,
		"LetzteAktivitaeten": aktivitaeten,
	}))
}

// AdminVerwaltungHandler shows central organization and mail server settings.
func AdminVerwaltungHandler(w http.ResponseWriter, r *http.Request) {
	tmpl := template.Must(LoadTemplate("templates/layout.html", "templates/admin_verwaltung.html"))
	renderTemplate(w, r, tmpl, AddSessionToData(r, map[string]interface{}{
		"Title": "Vereins- und Maileinstellungen",
	}))
}

// AdminObstartenHandler - CRUD für Obstarten
func AdminObstartenHandler(w http.ResponseWriter, r *http.Request) {
	meldung := ""
	if r.Method == "POST" {
		// Neue Obstart hinzufügen/bearbeiten
		err := handleObstartenPost(r)
		if err == nil {
			http.Redirect(w, r, "/admin/obstarten", http.StatusSeeOther)
			return
		}
		var ok bool
		if meldung, ok = stammdatenFehler(w, r, err); !ok {
			return
		}
	}

	// GET oder abgelehnte Eingabe - Alle Obstarten anzeigen
	obstarten, err := models.GetAllObstarten()
	if err != nil {
		http.Error(w, "Fehler beim Laden der Obstarten: "+err.Error(), http.StatusInternalServerError)
		return
	}

	tmpl := template.Must(LoadTemplate("templates/layout.html", "templates/admin_obstarten.html"))
	renderTemplate(w, r, tmpl, AddSessionToData(r, map[string]interface{}{
		"Title":     "Obstarten verwalten",
		"Obstarten": obstarten,
		"Error":     meldung,
	}))
}

// AdminZieranpflanzungenHandler - CRUD für Zieranpflanzungen
func AdminZieranpflanzungenHandler(w http.ResponseWriter, r *http.Request) {
	meldung := ""
	if r.Method == "POST" {
		// Neue Zieranpflanzung hinzufügen/bearbeiten
		err := handleZieranpflanzungenPost(r)
		if err == nil {
			http.Redirect(w, r, "/admin/zieranpflanzungen", http.StatusSeeOther)
			return
		}
		var ok bool
		if meldung, ok = stammdatenFehler(w, r, err); !ok {
			return
		}
	}

	// GET oder abgelehnte Eingabe - Alle Zieranpflanzungen anzeigen
	zieranpflanzungen, err := models.GetAllZieranpflanzungen()
	if err != nil {
		http.Error(w, "Fehler beim Laden der Zieranpflanzungen: "+err.Error(), http.StatusInternalServerError)
		return
	}

	tmpl := template.Must(LoadTemplate("templates/layout.html", "templates/admin_zieranpflanzungen.html"))
	renderTemplate(w, r, tmpl, AddSessionToData(r, map[string]interface{}{
		"Title":             "Zieranpflanzungen verwalten",
		"Zieranpflanzungen": zieranpflanzungen,
		"Error":             meldung,
	}))
}

// AdminObstartenLoeschenHandler - Einzelne Obstart löschen
func AdminObstartenLoeschenHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "Nur POST erlaubt", http.StatusMethodNotAllowed)
		return
	}

	vars := mux.Vars(r)
	id, err := strconv.Atoi(vars["id"])
	if err != nil {
		http.Error(w, "Ungültige ID", http.StatusBadRequest)
		return
	}

	obstart, err := models.GetObstartByID(id)
	if err == nil {
		// Obstart deaktivieren (soft delete)
		err = models.DeactivateObstart(id)
	}
	if err != nil {
		httpLoeschfehler(w, r, err, "Obstart nicht gefunden")
		return
	}
	writeAudit(r, "OBSTART_GELOESCHT", fmt.Sprintf("Obstart %q gelöscht", obstart.Name), obstart, nil)

	http.Redirect(w, r, "/admin/obstarten?success=deleted", http.StatusSeeOther)
}

// AdminZieranpflanzungenLoeschenHandler - Einzelne Zieranpflanzung löschen
func AdminZieranpflanzungenLoeschenHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "Nur POST erlaubt", http.StatusMethodNotAllowed)
		return
	}

	vars := mux.Vars(r)
	id, err := strconv.Atoi(vars["id"])
	if err != nil {
		http.Error(w, "Ungültige ID", http.StatusBadRequest)
		return
	}

	zier, err := models.GetZieranpflanzungByID(id)
	if err == nil {
		// Zieranpflanzung deaktivieren (soft delete)
		err = models.DeactivateZieranpflanzung(id)
	}
	if err != nil {
		httpLoeschfehler(w, r, err, "Zieranpflanzung nicht gefunden")
		return
	}
	writeAudit(r, "ZIERANPFLANZUNG_GELOESCHT", fmt.Sprintf("Zieranpflanzung %q gelöscht", zier.Name), zier, nil)

	http.Redirect(w, r, "/admin/zieranpflanzungen?success=deleted", http.StatusSeeOther)
}

// Hilfsfunktionen

func handleObstartenPost(r *http.Request) error {
	// Formulardaten verarbeiten
	name := r.FormValue("name")
	kategorie := r.FormValue("kategorie")
	einheit := r.FormValue("einheit")
	standardpreis, err := services.ParseLocalizedFloat(r.FormValue("standardpreis"))
	if err != nil || standardpreis < 0 {
		return eingabeFehler("Bitte einen gültigen Preis ab 0 eingeben.")
	}
	maxAnzahl, err := strconv.Atoi(strings.TrimSpace(r.FormValue("max_anzahl")))
	if err != nil || maxAnzahl < 0 {
		return eingabeFehler("Bitte eine gültige maximale Anzahl ab 0 eingeben.")
	}
	id, err := formularID(r)
	if err != nil {
		return err
	}

	obstart := &models.ObstArt{ID: id, Name: name, Kategorie: kategorie, Einheit: einheit,
		Standardpreis: standardpreis, MaxAnzahl: maxAnzahl, Beschreibung: r.FormValue("beschreibung")}
	vorher, err := obstart.Save()
	if err != nil {
		return err
	}
	stammdatenAudit(r, "OBSTART", fmt.Sprintf("Obstart %q", obstart.Name), vorher, obstart)
	return nil
}

// formularID liefert die ID des zu ändernden Eintrags, 0 beim Anlegen.
func formularID(r *http.Request) (int, error) {
	if r.FormValue("id") == "" {
		return 0, nil
	}
	id, err := strconv.Atoi(r.FormValue("id"))
	if err != nil || id <= 0 {
		return 0, eingabeFehler("Der zu ändernde Eintrag fehlt.")
	}
	return id, nil
}

func handleZieranpflanzungenPost(r *http.Request) error {
	// Formulardaten verarbeiten
	name := r.FormValue("name")
	kategorie := r.FormValue("kategorie")
	preisProQM, err := services.ParseLocalizedFloat(r.FormValue("preis_pro_qm"))
	if err != nil || preisProQM < 0 {
		return eingabeFehler("Bitte einen gültigen Preis je Quadratmeter ab 0 eingeben.")
	}
	beschreibung := r.FormValue("beschreibung")

	var maxFlaeche *int
	if maxFlaecheStr := r.FormValue("max_flaeche"); maxFlaecheStr != "" {
		mf, err := strconv.Atoi(strings.TrimSpace(maxFlaecheStr))
		if err != nil || mf < 0 {
			return eingabeFehler("Bitte eine gültige maximale Fläche ab 0 eingeben.")
		}
		maxFlaeche = &mf
	}

	// Die Wertermittlung hat je Kategorie ein Feld und damit genau einen Preis.
	id, err := formularID(r)
	if err != nil {
		return err
	}
	var vorhanden string
	err = models.DB.QueryRow(`SELECT name FROM zieranpflanzungen WHERE kategorie = ? AND aktiv = TRUE AND id != ? ORDER BY id`,
		kategorie, id).Scan(&vorhanden)
	if err == nil {
		return eingabeFehler(fmt.Sprintf("Für die Kategorie %s ist bereits %q aktiv. Bitte diesen Eintrag bearbeiten oder löschen.", kategorie, vorhanden))
	}
	if lesefehler(err) != nil {
		return err
	}

	zier := &models.Zieranpflanzung{ID: id, Name: name, Kategorie: kategorie,
		PreisProQM: preisProQM, Beschreibung: beschreibung, MaxFlaeche: maxFlaeche}
	vorher, err := zier.Save()
	if err != nil {
		return err
	}
	stammdatenAudit(r, "ZIERANPFLANZUNG", fmt.Sprintf("Zieranpflanzung %q", zier.Name), vorher, zier)
	return nil
}

// AdminBauindexHandler - CRUD für Bauindex
func AdminBauindexHandler(w http.ResponseWriter, r *http.Request) {
	meldung := ""
	if r.Method == "POST" {
		// Neue/aktualisierte Bauindex hinzufügen/bearbeiten
		err := handleBauindexPost(r)
		if err == nil {
			http.Redirect(w, r, "/admin/bauindex", http.StatusSeeOther)
			return
		}
		var ok bool
		if meldung, ok = stammdatenFehler(w, r, err); !ok {
			return
		}
	}

	// GET oder abgelehnte Eingabe - Alle Bauindex-Einträge anzeigen
	bauindexEintraege, err := models.GetAllBauindexEintraege()
	if err != nil {
		http.Error(w, "Fehler beim Laden der Bauindex-Einträge: "+err.Error(), http.StatusInternalServerError)
		return
	}

	tmpl := template.Must(LoadTemplate("templates/layout.html", "templates/admin_bauindex.html"))
	renderTemplate(w, r, tmpl, AddSessionToData(r, map[string]interface{}{
		"Title":             "Bauindex verwalten",
		"BauindexEintraege": bauindexEintraege,
		"Error":             meldung,
	}))
}

// AdminBauindexLoeschenHandler - Einzelnen Bauindex-Eintrag löschen
func AdminBauindexLoeschenHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "Nur POST erlaubt", http.StatusMethodNotAllowed)
		return
	}

	vars := mux.Vars(r)
	jahr, err := strconv.Atoi(vars["jahr"])
	if err != nil {
		http.Error(w, "Ungültige Jahr", http.StatusBadRequest)
		return
	}

	// Bauindex-Eintrag löschen
	vorher, err := models.GetBauindexByJahr(jahr)
	if err == nil {
		err = models.DeleteBauindex(jahr)
	}
	if err != nil {
		httpLoeschfehler(w, r, err, "Bauindex nicht gefunden")
		return
	}
	writeAudit(r, "BAUINDEX_GELOESCHT", fmt.Sprintf("Bauindex %d gelöscht (Wert %v)", jahr, vorher.Bauindex), vorher, nil)

	http.Redirect(w, r, "/admin/bauindex?success=deleted", http.StatusSeeOther)
}

// handleBauindexPost bedient sowohl das "Neu"-Formular als auch das
// Bearbeiten-Modal in admin_bauindex.html - beide posten ohne eigenes
// action auf dieselbe /admin/bauindex-Route. models.CreateBauindex arbeitet
// per INSERT OR REPLACE (siehe models/admin_models.go), verhält sich für ein
// bereits vorhandenes Jahr also bereits wie ein Update; eine eigene
// Update-Route war daher nicht nötig. models.UpdateBauindex existiert
// separat und bleibt für Aufrufer nutzbar, die explizit kein Anlegen wollen.
func handleBauindexPost(r *http.Request) error {
	// Formulardaten verarbeiten
	jahr, err := strconv.Atoi(strings.TrimSpace(r.FormValue("jahr")))
	if err != nil || jahr <= 0 {
		return eingabeFehler("Bitte ein gültiges Jahr eingeben.")
	}

	bauindex, err := services.ParseLocalizedFloat(r.FormValue("bauindex"))
	if err != nil || bauindex <= 0 {
		return eingabeFehler("Bitte einen gültigen Bauindex größer als 0 eingeben.")
	}

	vorher, err := models.GetBauindexByJahr(jahr)
	if lesefehler(err) != nil {
		return err
	}
	// Bauindex erstellen oder aktualisieren
	if err := models.CreateBauindex(jahr, bauindex); err != nil {
		return err
	}
	stammdatenAudit(r, "BAUINDEX", fmt.Sprintf("Bauindex %d", jahr), vorher, models.Bauindex{Jahr: jahr, Bauindex: bauindex})
	return nil
}
