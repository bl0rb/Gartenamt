package handlers

import (
	"bytes"
	"database/sql"
	"errors"
	"html/template"
	"log"
	"net/http"
	"net/mail"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/bl0rb/gartenamt/middleware"
	"github.com/bl0rb/gartenamt/models"
	"github.com/bl0rb/gartenamt/services"

	"github.com/gorilla/mux"
	"github.com/mattn/go-sqlite3"
)

var plzPattern = regexp.MustCompile(`^\d+$`)
var errInvalidPLZ = errors.New("invalid plz")
var errInvalidEmail = errors.New("invalid email")
var errMissingNummer = errors.New("missing nummer")
var errInvalidGroesse = errors.New("invalid groesse")
var errInvalidKuendigung = errors.New("invalid kuendigung_datum")

// init registriert RenderErrorPage bei der middleware, damit dortige
// http.Error-Pfade (403 bei fehlenden Berechtigungen) über dieselbe
// Fehlerseite im Layout laufen. Die Zuweisung passiert hier statt in
// middleware, weil middleware bereits von handlers importiert wird - ein
// Rückimport middleware -> handlers wäre ein Zyklus.
func init() {
	middleware.ErrorRenderer = RenderErrorPage
}

// RenderErrorPage rendert templates/error.html im Standard-Layout (Titel,
// Meldung, Zurück-Link) - für 403/404/500 und alle sonstigen Fehlerpfade, die
// keinen rohen Plaintext mehr ausgeben sollen. AddSessionToData füllt Session/
// IsBackoffice korrekt, auch wenn kein Nutzer eingeloggt ist (Session=nil).
func RenderErrorPage(w http.ResponseWriter, r *http.Request, status int, title, message, backURL string) {
	if backURL == "" {
		backURL = "/"
	}

	tmpl, err := LoadTemplate("templates/layout.html", "templates/error.html")
	if err != nil || tmpl == nil {
		// Fallback, falls die Templates nicht geladen werden können - besser
		// eine Plaintext-Meldung als eine leere/kaputte Antwort.
		http.Error(w, message, status)
		return
	}

	// Nicht über renderTemplate: das greift im Fehlerfall selbst hierauf zurück.
	var page bytes.Buffer
	if err := tmpl.Execute(&page, AddSessionToData(r, map[string]interface{}{
		"Title":    title,
		"ErrTitle": title,
		"Message":  message,
		"BackURL":  backURL,
	})); err != nil {
		log.Printf("ERROR: Fehlerseite für %q konnte nicht gerendert werden: %v", r.URL.Path, err)
		http.Error(w, message, status)
		return
	}
	writePage(w, status, &page)
}

// lesefehler unterscheidet "nicht vorhanden" (sql.ErrNoRows, kein Fehler) von
// einem echten Datenbank- oder Datenfehler. Nur Ersteres darf in der
// Oberfläche als leerer Stand erscheinen.
func lesefehler(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	return err
}

// renderLadefehler zeigt die Fehlerseite für einen nicht ladbaren Datensatz:
// 404 mit der übergebenen Meldung nur, wenn es ihn wirklich nicht gibt, sonst
// 500 samt Logeintrag.
func renderLadefehler(w http.ResponseWriter, r *http.Request, err error, nichtGefunden string) {
	if lesefehler(err) == nil {
		RenderErrorPage(w, r, http.StatusNotFound, "Nicht gefunden", nichtGefunden, parzellenBasePath(r))
		return
	}
	log.Printf("ERROR: %s: %v", r.URL.Path, err)
	RenderErrorPage(w, r, http.StatusInternalServerError, "Es ist ein Fehler aufgetreten", "Die Daten konnten nicht geladen werden.", parzellenBasePath(r))
}

// httpLadefehler ist das Gegenstück zu renderLadefehler für Endpunkte, die
// keine HTML-Seite ausliefern.
func httpLadefehler(w http.ResponseWriter, r *http.Request, err error, nichtGefunden string) {
	if lesefehler(err) == nil {
		http.Error(w, nichtGefunden, http.StatusNotFound)
		return
	}
	log.Printf("ERROR: %s: %v", r.URL.Path, err)
	http.Error(w, "Die Daten konnten nicht geladen werden", http.StatusInternalServerError)
}

// isUniqueConstraintViolation erkennt eine SQLite-UNIQUE-Verletzung (z.B.
// doppelte Parzellennummer), damit der Handler dafür eine sprechende Meldung
// statt der rohen DB-Fehlermeldung zeigen kann.
func isUniqueConstraintViolation(err error) bool {
	var sqliteErr sqlite3.Error
	if errors.As(err, &sqliteErr) {
		return sqliteErr.Code == sqlite3.ErrConstraint && sqliteErr.ExtendedCode == sqlite3.ErrConstraintUnique
	}
	return strings.Contains(err.Error(), "UNIQUE constraint failed")
}

// parzelleSaveErrorMessage übersetzt einen Speicherfehler in eine für die
// Oberfläche verständliche Meldung, ohne die rohe DB-Fehlermeldung zu zeigen.
func parzelleSaveErrorMessage(err error) string {
	if isUniqueConstraintViolation(err) {
		return "Parzellennummer bereits vergeben."
	}
	return "Die Parzelle konnte nicht gespeichert werden. Bitte versuchen Sie es erneut."
}

// parzelleFormErrorMessage übersetzt die Validierungsfehler des Formulars in
// eine Meldung für die Oberfläche.
func parzelleFormErrorMessage(err error) string {
	switch {
	case errors.Is(err, errInvalidEmail):
		return "Die E-Mail-Adresse ist ungültig."
	case errors.Is(err, errInvalidPLZ):
		return "Die PLZ darf nur aus Zahlen bestehen."
	case errors.Is(err, errMissingNummer):
		return "Bitte geben Sie eine Parzellennummer an."
	case errors.Is(err, errInvalidGroesse):
		return "Die Größe muss eine Zahl größer als 0 sein."
	case errors.Is(err, errInvalidKuendigung):
		return "Das Kündigungsdatum ist kein gültiges Datum."
	default:
		return "Die Eingaben sind unvollständig oder ungültig."
	}
}

// parzellenBasePath liefert den Basis-Pfad für Parzellen-Links im Template.
// Eigentümer-Entscheidung 26.08.2026 (ersetzt die Konsolidierung vom
// 23.08.2026): Die App ist eine Arbeitsoberfläche für die Vereinsverwaltung -
// die Parzellenverwaltung liegt darum wieder fachlich top-level unter
// /parzellen, /admin ist nur noch technische und strukturelle Administration.
// Die alten /admin/parzellen*-URLs sind in main.go nur noch 301-Redirects
// (GET) bzw. Alias-Routen (POST) auf ihr /parzellen-Pendant. Es gibt damit
// keinen Admin-Scope mehr zu unterscheiden; der Parameter bleibt erhalten,
// damit die bestehenden Aufrufer (hier und in inspektion_handler.go,
// wertermittlung_handler.go) unverändert bleiben.
func parzellenBasePath(r *http.Request) string {
	return "/parzellen"
}

func populateParzelleFromForm(parzelle *models.Parzelle, r *http.Request) error {
	parzelle.Nummer = strings.TrimSpace(r.FormValue("nummer"))
	parzelle.Verein = strings.TrimSpace(r.FormValue("verein"))
	parzelle.PaechterName = strings.TrimSpace(r.FormValue("paechter_name"))
	parzelle.Email = strings.TrimSpace(r.FormValue("email"))
	parzelle.Telefon = strings.TrimSpace(r.FormValue("telefon"))
	parzelle.PaechterStrasse = strings.TrimSpace(r.FormValue("paechter_strasse"))
	parzelle.PaechterHausnr = strings.TrimSpace(r.FormValue("paechter_hausnr"))
	parzelle.PaechterPLZ = strings.TrimSpace(r.FormValue("paechter_plz"))
	parzelle.PaechterOrt = strings.TrimSpace(r.FormValue("paechter_ort"))
	parzelle.Notizen = strings.TrimSpace(r.FormValue("notizen"))

	if parzelle.PaechterPLZ != "" && !plzPattern.MatchString(parzelle.PaechterPLZ) {
		return errInvalidPLZ
	}

	// Die Adresse wird später ungeprüft als SMTP-Empfänger verwendet - bislang
	// wurde die PLZ strenger geprüft als die E-Mail.
	if parzelle.Email != "" {
		address, err := mail.ParseAddress(parzelle.Email)
		if err != nil || address.Address != parzelle.Email {
			return errInvalidEmail
		}
	}

	if parzelle.Nummer == "" {
		return errMissingNummer
	}

	groesse, err := services.ParseLocalizedFloat(r.FormValue("groesse"))
	if err != nil || groesse <= 0 {
		return errInvalidGroesse
	}
	parzelle.Groesse = groesse

	parzelle.KuendigungDatum = nil
	if kuendigung := r.FormValue("kuendigung_datum"); kuendigung != "" {
		t, err := time.Parse("2006-01-02", kuendigung)
		if err != nil {
			return errInvalidKuendigung
		}
		parzelle.KuendigungDatum = &t
	}

	return nil
}

func getConfiguredVerein() (string, error) {
	org, err := models.GetOrganizationSettings()
	if err != nil {
		return "", err
	}

	return strings.TrimSpace(org.Name), nil
}

// Antworten auf die Frage, was eine Änderung des Pächternamens bedeutet.
const (
	paechterWechsel   = "wechsel"
	paechterKorrektur = "korrektur"
)

// paechterdaten ist der Teil der Parzelle, dessen Änderung im Audit-Log steht.
type paechterdaten struct {
	Name, Email, Telefon, Strasse, Hausnr, PLZ, Ort, Adresse, PaechterSeit string
}

func paechterdatenVon(p *models.Parzelle) paechterdaten {
	d := paechterdaten{Name: p.PaechterName, Email: p.Email, Telefon: p.Telefon, Strasse: p.PaechterStrasse,
		Hausnr: p.PaechterHausnr, PLZ: p.PaechterPLZ, Ort: p.PaechterOrt, Adresse: p.PaechterAdress}
	if p.PaechterSeit != nil {
		d.PaechterSeit = p.PaechterSeit.Format(time.RFC3339)
	}
	return d
}

func renderParzelleForm(w http.ResponseWriter, r *http.Request, title string, parzelle models.Parzelle, isEdit bool, errMsg string) {
	organizationName, err := getConfiguredVerein()
	if err != nil {
		log.Printf("ERROR: Vereinsname konnte nicht geladen werden: %v", err)
	}
	// Größe und Kündigungsdatum stehen nach einer Ablehnung so im Formular, wie
	// sie eingegeben wurden - auch wenn sie sich nicht lesen ließen.
	groesse, kuendigung := zahlFuerFeld(parzelle.Groesse), ""
	if parzelle.KuendigungDatum != nil {
		kuendigung = parzelle.KuendigungDatum.Format("2006-01-02")
	}
	if r.Method == http.MethodPost {
		groesse, kuendigung = r.FormValue("groesse"), r.FormValue("kuendigung_datum")
	}
	// Weicht der Name vom gespeicherten ab, fragt das Formular nach dem Grund.
	bisher, nameGeaendert := "", false
	if isEdit && r.Method == http.MethodPost {
		stored, err := models.GetParzelleByID(parzelle.ID)
		if err != nil {
			renderLadefehler(w, r, err, "Diese Parzelle wurde nicht gefunden.")
			return
		}
		bisher, nameGeaendert = stored.PaechterName, stored.PaechterName != parzelle.PaechterName
	}

	tmpl := template.Must(LoadTemplate("templates/layout.html", "templates/parzelle_neu.html"))
	renderTemplate(w, r, tmpl, AddSessionToData(r, map[string]interface{}{
		"Title":             title,
		"Parzelle":          parzelle,
		"Groesse":           groesse,
		"KuendigungDatum":   kuendigung,
		"IsEdit":            isEdit,
		"NameGeaendert":     nameGeaendert,
		"BisherigerName":    bisher,
		"PaechterAenderung": r.FormValue("paechter_aenderung"),
		"Error":             errMsg,
		"OrganizationName":  organizationName,
		"ParzellenBasePath": parzellenBasePath(r),
	}))
}

// HomeHandler leitet GET / auf den passenden Einstiegspunkt weiter.
// Eigentümer-Entscheidung 26.08.2026: statt des pauschalen Backoffice-
// Sonderfalls (jede Verwaltungsrolle -> /admin) entscheiden jetzt dieselben
// Permission-Gates wie die Zielrouten selbst - konsistent mit der
// Kontrakt-Reihenfolge dashboard.access -> parzellen.manage -> Fallback.
func HomeHandler(w http.ResponseWriter, r *http.Request) {
	switch {
	case middleware.HasPermission(r, "dashboard.access"):
		http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
	case middleware.HasPermission(r, "parzellen.manage"):
		http.Redirect(w, r, "/parzellen", http.StatusSeeOther)
	default:
		http.Redirect(w, r, "/profile", http.StatusSeeOther)
	}
}

func ParzellenListHandler(w http.ResponseWriter, r *http.Request) {
	parzellen, err := models.GetAllParzellen()
	if err != nil {
		RenderErrorPage(w, r, http.StatusInternalServerError, "Es ist ein Fehler aufgetreten", "Die Parzellen konnten nicht geladen werden.", "/")
		return
	}

	// Für die Spalte "Nächste Aktion": je eine Query für die gesamte Liste
	// statt einer Abfrage pro Zeile (siehe models/parzelle_lifecycle.go).
	parzellenMitInspektion, err := models.GetParzellenIDsMitInspektion()
	if err != nil {
		RenderErrorPage(w, r, http.StatusInternalServerError, "Es ist ein Fehler aufgetreten", "Die Parzellen konnten nicht geladen werden.", "/")
		return
	}

	parzellenMitWertermittlung, err := models.GetParzellenIDsMitWertermittlung()
	if err != nil {
		RenderErrorPage(w, r, http.StatusInternalServerError, "Es ist ein Fehler aufgetreten", "Die Parzellen konnten nicht geladen werden.", "/")
		return
	}

	tmpl := template.Must(LoadTemplate("templates/layout.html", "templates/parzellen.html"))
	renderTemplate(w, r, tmpl, AddSessionToData(r, map[string]interface{}{
		"Title":                      "Parzellen",
		"Parzellen":                  parzellen,
		"ParzellenBasePath":          parzellenBasePath(r),
		"ParzellenMitInspektion":     parzellenMitInspektion,
		"ParzellenMitWertermittlung": parzellenMitWertermittlung,
		// Eigentümer-Entscheidung 26.08.2026: Der Sekundär-Link "Parzellenstruktur"
		// im Listenkopf führt auf die technische/strukturelle Administration unter
		// /admin/parzellenstruktur (vormals /admin/parzellen/verwalten). Der
		// Feldname IsAdminParzellen bleibt aus Kompatibilität mit
		// templates/parzellen.html erhalten, gated aber weiterhin direkt auf die
		// Permission der Zielroute ("parzellen.manage") statt auf einen URL-Scope.
		"IsAdminParzellen": middleware.HasPermission(r, "parzellen.manage"),
	}))
}

func ParzelleNeuHandler(w http.ResponseWriter, r *http.Request) {
	vereinName, err := getConfiguredVerein()
	if err != nil {
		RenderErrorPage(w, r, http.StatusInternalServerError, "Es ist ein Fehler aufgetreten", "Die Vereinseinstellungen konnten nicht geladen werden.", parzellenBasePath(r))
		return
	}

	if vereinName == "" {
		renderParzelleForm(w, r, "Neue Parzelle", models.Parzelle{}, false, "Bitte zuerst in der Verwaltung einen Vereinsnamen speichern.")
		return
	}

	if r.Method == "POST" {
		parzelle := models.Parzelle{}
		if err := populateParzelleFromForm(&parzelle, r); err != nil {
			renderParzelleForm(w, r, "Neue Parzelle", parzelle, false, parzelleFormErrorMessage(err))
			return
		}

		parzelle.Verein = vereinName

		if err := parzelle.Save(); err != nil {
			// DB-Fehler (z.B. doppelte Parzellennummer) darf das Formular nicht
			// mit http.Error zerstören - stattdessen erneut mit Meldung und
			// allen eingegebenen Werten rendern.
			renderParzelleForm(w, r, "Neue Parzelle", parzelle, false, parzelleSaveErrorMessage(err))
			return
		}

		http.Redirect(w, r, parzellenBasePath(r), http.StatusSeeOther)
		return
	}

	renderParzelleForm(w, r, "Neue Parzelle", models.Parzelle{Verein: vereinName}, false, "")
}

func ParzelleEditHandler(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	id, _ := strconv.Atoi(vars["id"])

	parzelle, err := models.GetParzelleByID(id)
	if err != nil {
		renderLadefehler(w, r, err, "Diese Parzelle wurde nicht gefunden.")
		return
	}

	if r.Method == "POST" {
		vorher := *parzelle
		if err := populateParzelleFromForm(parzelle, r); err != nil {
			renderParzelleForm(w, r, "Parzelle bearbeiten", *parzelle, true, parzelleFormErrorMessage(err))
			return
		}

		// Ein neuer Name kann ein neuer Pächter sein oder ein Tippfehler. Das
		// entscheidet, welche Vorgänge zum laufenden Pachtverhältnis zählen.
		aktion := "PAECHTERDATEN_GEAENDERT"
		if parzelle.PaechterName != vorher.PaechterName {
			switch r.FormValue("paechter_aenderung") {
			case paechterWechsel:
				jetzt := time.Now()
				parzelle.PaechterSeit = &jetzt
				aktion = "PAECHTERWECHSEL"
			case paechterKorrektur:
			default:
				renderParzelleForm(w, r, "Parzelle bearbeiten", *parzelle, true, "Der Pächtername ist geändert. Bitte geben Sie an, ob ein Pächterwechsel oder eine Korrektur der Schreibweise vorliegt.")
				return
			}
		}

		if strings.TrimSpace(parzelle.Verein) == "" {
			if vereinName, cfgErr := getConfiguredVerein(); cfgErr == nil && vereinName != "" {
				parzelle.Verein = vereinName
			}
		}

		if saveErr := parzelle.Save(); saveErr != nil {
			// DB-Fehler (z.B. doppelte Parzellennummer) darf das Formular nicht
			// mit http.Error zerstören - stattdessen erneut mit Meldung und
			// allen eingegebenen Werten rendern.
			renderParzelleForm(w, r, "Parzelle bearbeiten", *parzelle, true, parzelleSaveErrorMessage(saveErr))
			return
		}
		if alt, neu := paechterdatenVon(&vorher), paechterdatenVon(parzelle); alt != neu {
			writeAudit(r, aktion, "Pächterdaten der Parzelle "+parzelle.Nummer+" geändert", alt, neu)
		}

		http.Redirect(w, r, parzellenBasePath(r)+"/"+strconv.Itoa(parzelle.ID), http.StatusSeeOther)
		return
	}

	renderParzelleForm(w, r, "Parzelle bearbeiten", *parzelle, true, "")
}

func ParzelleDetailHandler(w http.ResponseWriter, r *http.Request) {
	vars := mux.Vars(r)
	id, _ := strconv.Atoi(vars["id"])

	parzelle, err := models.GetParzelleByID(id)
	if err != nil {
		renderLadefehler(w, r, err, "Diese Parzelle wurde nicht gefunden.")
		return
	}

	// Inspektion und Wertermittlung des laufenden Pachtverhältnisses laden
	inspektion, err := aktuelleInspektion(parzelle)
	if err != nil {
		renderLadefehler(w, r, err, "")
		return
	}
	wertermittlung, err := models.GetWertermittlungByParzelleID(id)
	if lesefehler(err) != nil {
		renderLadefehler(w, r, err, "")
		return
	}
	if wertermittlung != nil && !parzelle.BetrifftHeutigenPaechter(wertermittlung.Datum) {
		wertermittlung = nil
	}
	// Auch die Protokolle früherer Pächter bleiben in der Akte abrufbar.
	protokolle, err := models.GetProtokolleByParzelleID(id)
	if err != nil {
		renderLadefehler(w, r, err, "")
		return
	}
	// Für die Prozess-Checkliste der Akte: erledigt, sobald mindestens ein
	// Wasser- oder Stromeintrag existiert (siehe models/parzelle_lifecycle.go).
	// Ein Fehler hier (z.B. eine leere Historie) darf die Akte nicht
	// verhindern - dann bleibt der Punkt einfach offen, der Fehler steht im Log.
	hatRechnungshistorie, err := models.HatRechnungshistorie(id)
	if err != nil {
		log.Printf("ERROR: Rechnungshistorie der Parzelle %d: %v", id, err)
	}

	// Für die "Zählerstände"-Karte der Akte (Eigentümer-Entscheidung
	// 26.08.2026, Punkt 5: Kopf -> Pächter -> Zählerstände -> Prozess): nur
	// die jeweils letzte Ablesung, nicht die volle Historie - die liegt unter
	// /abrechnung. Ein Fehler (z.B. noch keine Ablesung vorhanden,
	// sql.ErrNoRows) darf die Akte nicht verhindern - die Karte zeigt dann
	// "keine Ablesung erfasst".
	letzteWasser, err := models.GetLetzteWasserablesung(id)
	if lesefehler(err) != nil {
		log.Printf("ERROR: Letzte Wasserablesung der Parzelle %d: %v", id, err)
	}
	letzterStrom, err := models.GetLetzteStromablesung(id)
	if lesefehler(err) != nil {
		log.Printf("ERROR: Letzte Stromablesung der Parzelle %d: %v", id, err)
	}

	// Template-Funktionen definieren (für parzelle_detail.html)
	funcMap := template.FuncMap{
		"add": func(a, b float64) float64 {
			return a + b
		},
		"sub": func(a, b float64) float64 {
			return a - b
		},
	}

	tmpl := template.Must(LoadTemplateWithFuncs(funcMap, "templates/layout.html", "templates/parzelle_detail.html"))
	renderTemplate(w, r, tmpl, AddSessionToData(r, map[string]interface{}{
		"Title":                "Parzelle " + parzelle.Nummer,
		"Parzelle":             parzelle,
		"Inspektion":           inspektion,
		"Wertermittlung":       wertermittlung,
		"Protokolle":           protokolle,
		"HatRechnungshistorie": hatRechnungshistorie,
		"LetzteWasser":         letzteWasser,
		"LetzterStrom":         letzterStrom,
		"ParzellenBasePath":    parzellenBasePath(r),
	}))
}
