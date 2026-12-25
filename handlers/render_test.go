package handlers

import (
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bl0rb/gartenamt/middleware"
	"github.com/bl0rb/gartenamt/models"
	"github.com/bl0rb/gartenamt/services"

	"github.com/gorilla/mux"
	"golang.org/x/crypto/bcrypt"
)

const testPasswort = "Gruenkohl!2026"

// testEnv ist eine laufende Anwendung mit echter SQLite-Datei, echten Vorlagen
// und angemeldetem Admin.
type testEnv struct {
	router  http.Handler
	session *services.Session
}

// newTestEnv legt Datenbank und Laufzeitdateien in einem eigenen Verzeichnis
// an. Das Arbeitsverzeichnis wechselt dorthin, weil Backup- und Systemseite
// relative Pfade verwenden (backups/, exports/, .app_secret).
func newTestEnv(t *testing.T) *testEnv {
	t.Helper()

	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	SetEmbeddedFS(os.DirFS(repoRoot))
	t.Cleanup(func() { SetEmbeddedFS(nil) })

	dir := t.TempDir()
	t.Chdir(dir)

	db, err := models.InitDB(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatalf("Datenbank: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	services.InitAuth()

	createTestUser(t, "chefin", models.RoleAdmin)
	session, err := services.GlobalAuth.Login("chefin", testPasswort, "127.0.0.1", "Mozilla/5.0 Chrome/140")
	if err != nil {
		t.Fatalf("Anmeldung: %v", err)
	}
	return &testEnv{router: testRouter(), session: session}
}

// createTestUser legt ein Konto mit der kleinsten bcrypt-Stufe an. Die echte
// Stufe aus models.CreateUser kostet unter dem Race-Detektor Sekunden je Test.
func createTestUser(t *testing.T, username string, role models.UserRole) {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte(testPasswort), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := models.DB.Exec(`INSERT INTO users (username, email, password_hash, role) VALUES (?, ?, ?, ?)`,
		username, username+"@example.org", string(hash), string(role)); err != nil {
		t.Fatalf("Benutzer %s: %v", username, err)
	}
}

// testRouter bildet die Seiten-Routen aus main.go samt Berechtigungen nach.
func testRouter() http.Handler {
	r := mux.NewRouter()
	r.PathPrefix("/static/").Handler(http.StripPrefix("/static/", http.FileServer(http.FS(GetEmbeddedStaticFS()))))
	r.HandleFunc("/login", middleware.CheckLoginStatus(LoginHandler))
	r.HandleFunc("/logout", LogoutHandler)
	for _, route := range []struct {
		path, permission string
		handler          http.HandlerFunc
	}{
		{"/dashboard", "dashboard.access", AdminDashboardHandler},
		{"/parzellen", "parzellen.manage", ParzellenListHandler},
		{"/parzellen/neu", "parzellen.manage", ParzelleNeuHandler},
		{"/parzellen/{id}/edit", "parzellen.manage", ParzelleEditHandler},
		{"/parzellen/{id}", "parzellen.manage", ParzelleDetailHandler},
		{"/parzellen/{parzelle_id}/wasser", "invoices.manage", WasserHandler},
		{"/parzellen/{parzelle_id}/strom", "invoices.manage", StromHandler},
		{"/parzellen/{parzelle_id}/invoice", "invoices.manage", InvoicePreviewHandler},
		{"/parzellen/{parzelle_id}/invoice/history", "invoices.manage", InvoiceHistoryHandler},
		{"/parzellen/{parzelle_id}/invoice/pdf", "invoices.manage", InvoicePDFDownloadHandler},
		{"/parzellen/{parzelle_id}/invoice/assign", "invoices.manage", AblesungZuordnenHandler},
		{"/parzellen/{parzelle_id}/email/send", "invoices.manage", SendParzelleEmailHandler},
		{"/parzellen/{parzelle_id}/email/info", "mail.send", SendParzelleInfoMailHandler},
		{"/parzellen/{parzelle_id}/email/history", "mail.send", ParzelleEmailHistoryHandler},
		{"/wasser/{id}/delete", "invoices.manage", DeleteWasserHandler},
		{"/strom/{id}/delete", "invoices.manage", DeleteStromHandler},
		{"/abrechnung", "invoices.manage", AdminInvoiceManagementHandler},
		{"/abrechnung/emails/send-bulk", "invoices.manage", SendBulkParzelleEmailHandler},
		{"/protokolle", "protokolle.manage", AdminProtokollVerwaltungHandler},
		{"/protokolle/inspektionen/{id}/delete", "protokolle.manage", AdminInspektionLoeschenHandler},
		{"/inspektion/{parzelle_id}", "protokolle.manage", InspektionHandler},
		{"/wertermittlung/{parzelle_id}", "protokolle.manage", WertermittlungHandler},
		{"/admin/verwaltung", "settings.manage", AdminVerwaltungHandler},
		{"/admin/organization-settings", "settings.manage", OrganizationSettingsHandler},
		{"/admin/obstarten", "stammdaten.manage", AdminObstartenHandler},
		{"/admin/obstarten/{id}/delete", "stammdaten.manage", AdminObstartenLoeschenHandler},
		{"/admin/zieranpflanzungen", "stammdaten.manage", AdminZieranpflanzungenHandler},
		{"/admin/zieranpflanzungen/{id}/delete", "stammdaten.manage", AdminZieranpflanzungenLoeschenHandler},
		{"/admin/bauindex", "stammdaten.manage", AdminBauindexHandler},
		{"/admin/bauindex/{jahr}/delete", "stammdaten.manage", AdminBauindexLoeschenHandler},
		{"/admin/parzellenstruktur", "parzellen.manage", AdminParzellenVerwaltungHandler},
		{"/admin/parzellenstruktur/{id}/delete", "parzellen.manage", AdminParzellenLoeschenHandler},
		{"/admin/backup", "backup.manage", AdminBackupHandler},
		{"/admin/exports/{filename}", "backup.manage", AdminExportDownloadHandler},
		{"/admin/exports/{filename}/delete", "backup.manage", AdminExportDeleteHandler},
		{"/admin/audit-log", "audit.view", AdminAuditLogHandler},
		{"/admin/system-info", "system.settings", AdminSystemInfoHandler},
		{"/admin/users", "users.manage", AdminUsersHandlerEnhanced},
		{"/admin/users/{id}/edit", "users.manage", AdminUserEditHandler},
		{"/api/parzellen", "parzellen.manage", APIParzellenHandler},
	} {
		r.HandleFunc(route.path, middleware.RequirePermission(route.permission, route.handler))
	}
	r.HandleFunc("/profile", middleware.RequireAuth(ProfileHandler))
	r.HandleFunc("/change-password", middleware.RequireAuth(ChangePasswordHandler))
	r.HandleFunc("/api/obstarten/preise", middleware.RequireAuth(APIObstartenPreiseHandler))
	r.HandleFunc("/api/zieranpflanzungen/preise", middleware.RequireAuth(APIZieranpflanzungsPreiseHandler))
	r.HandleFunc("/api/gemuese/preise", middleware.RequireAuth(APIGemusePreiseHandler))
	r.HandleFunc("/api/bauindex", middleware.RequireAuth(APIBauindexHandler))
	return middleware.MaintenanceGate(r)
}

// request schickt eine Anfrage über den Router; form != nil ergibt einen POST.
func (e *testEnv) request(t *testing.T, path string, form url.Values, session *services.Session) *httptest.ResponseRecorder {
	t.Helper()
	method, body := http.MethodGet, io.Reader(nil)
	if form != nil {
		method, body = http.MethodPost, strings.NewReader(form.Encode())
	}
	req := httptest.NewRequest(method, path, body)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if session != nil {
		req.AddCookie(&http.Cookie{Name: "session_id", Value: session.ID})
	}
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	return rec
}

func assertVollstaendigeSeite(t *testing.T, rec *httptest.ResponseRecorder, wantStatus int) {
	t.Helper()
	body := strings.TrimSpace(rec.Body.String())
	if rec.Code != wantStatus {
		t.Errorf("Status = %d, erwartet %d", rec.Code, wantStatus)
	}
	if !strings.HasSuffix(body, "</html>") {
		t.Errorf("Seite bricht ab, letzte Zeichen: %q", body[max(0, len(body)-160):])
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("Content-Type = %q", ct)
	}
}

// seedAll legt in jeder fachlichen Tabelle mindestens einen Datensatz an.
func seedAll(t *testing.T, e *testEnv) {
	t.Helper()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	must((&models.OrganizationSettings{Name: "Gartenfreunde e.V.", IBAN: "DE00"}).Save())

	kuendigung := time.Now().AddDate(0, 0, -20)
	parzelle := &models.Parzelle{Nummer: "12a", Groesse: 312.5, Verein: "Gartenfreunde e.V.",
		PaechterName: "Erika Muster", Email: "erika@example.org", PaechterStrasse: "Am Weg", PaechterHausnr: "3",
		PaechterPLZ: "22301", PaechterOrt: "Hamburg", Notizen: "Notiz", KuendigungDatum: &kuendigung}
	must(parzelle.Save())
	must((&models.Parzelle{Nummer: "13", Verein: "Gartenfreunde e.V."}).Save())

	frist := time.Now().AddDate(0, 1, 0)
	inspektion := &models.Inspektion{ParzelleID: parzelle.ID, Datum: time.Now(), Frist: &frist,
		Maengel: models.VordefinierteManagel[:2]}
	must(inspektion.Save())
	_, err := models.DB.Exec(`INSERT INTO maengel (inspektion_id, nr, beschreibung, rechtsgrundlage) VALUES (?, 1, 'Mangel', 'Diverses')`, inspektion.ID)
	must(err)

	jahr := time.Now().Year()
	must((&models.Wasser{ParzelleID: parzelle.ID, Monat: 3, Jahr: jahr, Verbrauch: 4.5, Kosten: 12.3}).Save())
	must((&models.Strom{ParzelleID: parzelle.ID, Monat: 3, Jahr: jahr, Verbrauch: 80, Kosten: 31.2}).Save())
	must((&models.EmailLog{ParzelleID: parzelle.ID, Recipient: "erika@example.org", Subject: "Hinweis",
		Message: "Text", Status: "sent", CreatedBy: "chefin"}).Save())

	must((&models.Wertermittlung{ParzelleID: parzelle.ID, Datum: time.Now(),
		LaubeWert: 4200.5, BaulichkeitenWert: 310, GemuseWert: 12.5, ObstWert: 50, ZierWert: 68, GesamtWert: 4641,
		Details: models.WertermittlungDetails{
			Laube: models.LaubeDetails{Bauklasse: "A4", Erstellungsjahr: 2010, Grundflaeche: 20, HerstellungswertProQM: 18,
				Bauindex: 44.3, AbschreibungProzent: 3, Zeitwert: 4200.5, ManuellEingegeben: true, RestwertProzent: 10, Begruendung: "Zustand"},
			Baulichkeiten: []models.BaulichkeitDetail{
				{Typ: "wege", Flaeche: 10, Qualitaet: 7.5, Aktiv: true, Restwert: 75},
				{Typ: "pforte", Herstellungswert: 75, Aktiv: true, Restwert: 75},
				{Typ: "strom", Herstellungswert: 950, Baujahr: 2015, Aktiv: true, Bewertungsgrund: "belegbasiert", Restwert: 122.5},
				{Typ: "wasser", Herstellungswert: 37.5, Aktiv: true, Restwert: 37.5}},
			Obst:    []models.ObstDetail{{ID: 1, Kategorie: "E1", Art: "Apfel", Anzahl: 2, Einheit: "Stück", EinzelPreis: 25, GesamtWert: 50}},
			Gemuese: []models.GemuseDetail{{Art: "G1", Menge: 4, Wert: 12.5}},
			Zier:    models.ZierDetail{F1: 5, F8: 40, TeichFlaeche: 4, TeichTyp: "7"},
		}}).Save())

	// Tabellen ohne eigenen Schreibpfad in den Modellen.
	_, err = models.DB.Exec(`INSERT INTO sessions (id, user_id) VALUES ('alt', ?)`, e.session.UserID)
	must(err)
	_, err = models.DB.Exec(`INSERT INTO restore_history (backup_file, status) VALUES ('alt.kgbak', 'success')`)
	must(err)

	writeAudit(httptest.NewRequest(http.MethodGet, "/", nil), "TEST", "Beschreibung", nil, nil)
	must(models.AcknowledgeBackupKeySaved(models.AuditLog{Benutzer: "chefin"}))

	// Backup und Export für die Dateilisten der Backup-Seite.
	if _, err := models.CreateDatabaseBackup(); err != nil {
		t.Fatal(err)
	}
	must(os.MkdirAll("exports", 0o755))
	must(os.WriteFile("exports/parzellen.csv", []byte("ID\n"), 0o600))

	// Ein zweites Konto und eine länger laufende Sitzung, damit auch der
	// Stunden-Zweig der Sitzungsliste gerendert wird.
	createTestUser(t, "kasse", models.RoleKassenwart)
	e.session.CreatedAt = e.session.CreatedAt.Add(-3 * time.Hour)
}

func wertermittlungForm() url.Values {
	return url.Values{
		"laube_vorhanden": {"true"}, "laube_bauklasse": {"A4"}, "laube_erstellungsjahr": {"2010"},
		"laube_grundflaeche": {"20"}, "laube_herstellungswert": {"18"}, "laube_material": {"holz"},
		"wege_flaeche": {"10"}, "wege_qualitaet": {"7.5"}, "pforte_vorhanden": {"true"}, "pforte_wert": {"75"},
		"strom_vorhanden": {"true"}, "strom_variante": {"ohne_beleg"}, "wasser_vorhanden": {"true"},
		"obst_art[]": {"Apfel"}, "obst_anzahl[]": {"2"}, "obst_einheit[]": {"Stück"}, "obst_einzelpreis[]": {"25"},
		"gemuese_einzelpflanzen_anzahl": {"4"}, "gemuese_reihen_meter": {"3"}, "kraeuter_flaeche": {"1"},
		"zier_f1": {"5"}, "rasen": {"40"}, "teich_flaeche": {"4"}, "teich_typ": {"F6"},
	}
}

// Jede Seite muss sich mit gefüllter Datenbank vollständig rendern lassen. Ein
// Laufzeitfehler im Template (z.B. ein Vergleich float64 gegen int) bricht die
// Ausgabe sonst mitten in der Seite ab, ohne dass es irgendwo auffällt.
func TestSeitenMitDatenVollstaendig(t *testing.T) {
	e := newTestEnv(t)
	seedAll(t, e)

	// Die Aussage "mit Daten" gilt nur, wenn wirklich jede Tabelle gefüllt ist.
	tables := []string{"parzellen", "users", "inspektionen", "maengel", "wertermittlungen", "obstarten",
		"zieranpflanzungen", "bauindex_tabelle", "sessions", "audit_log", "wasser", "strom",
		"organization_settings", "email_logs", "app_security_state", "restore_history"}
	for _, table := range tables {
		var count int
		if err := models.DB.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&count); err != nil || count == 0 {
			t.Errorf("Tabelle %s ist im Testbestand leer (err=%v)", table, err)
		}
	}

	for _, path := range []string{
		"/dashboard", "/parzellen", "/parzellen/neu", "/parzellen/1", "/parzellen/2", "/parzellen/1/edit",
		"/inspektion/1", "/inspektion/2", "/wertermittlung/1", "/wertermittlung/2",
		"/abrechnung", "/protokolle", "/profile", "/profile?success=password_changed",
		"/admin/verwaltung", "/admin/obstarten", "/admin/zieranpflanzungen", "/admin/bauindex",
		"/admin/parzellenstruktur", "/admin/backup", "/admin/backup?success=import&table=parzellen",
		"/admin/audit-log", "/admin/system-info", "/admin/users", "/admin/users?success=user_created",
		"/admin/users/1/edit", "/admin/users/2/edit",
	} {
		t.Run(path, func(t *testing.T) {
			rec := e.request(t, path, nil, e.session)
			assertVollstaendigeSeite(t, rec, http.StatusOK)
			// Angemeldete sehen Navigation und Abmelden, nicht den Gast-Hinweis.
			body := rec.Body.String()
			if !strings.Contains(body, `action="/logout"`) || strings.Contains(body, "Anmeldung erforderlich") {
				t.Error("Seite behandelt den angemeldeten Admin wie einen Gast")
			}
		})
	}
}

func TestSeitenLeereDatenbankVollstaendig(t *testing.T) {
	e := newTestEnv(t)
	for _, path := range []string{
		"/dashboard", "/parzellen", "/parzellen/neu", "/abrechnung", "/protokolle", "/profile",
		"/admin/verwaltung", "/admin/parzellenstruktur", "/admin/backup",
		"/admin/audit-log", "/admin/system-info", "/admin/users", "/admin/users/1/edit",
	} {
		t.Run(path, func(t *testing.T) {
			assertVollstaendigeSeite(t, e.request(t, path, nil, e.session), http.StatusOK)
		})
	}

	// Stammdaten, die beim ersten Start angelegt wurden, können ebenfalls fehlen.
	for _, table := range []string{"obstarten", "zieranpflanzungen", "bauindex_tabelle"} {
		if _, err := models.DB.Exec("DELETE FROM " + table); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{"/admin/obstarten", "/admin/zieranpflanzungen", "/admin/bauindex"} {
		t.Run(path, func(t *testing.T) {
			assertVollstaendigeSeite(t, e.request(t, path, nil, e.session), http.StatusOK)
		})
	}

	t.Run("/login", func(t *testing.T) {
		assertVollstaendigeSeite(t, e.request(t, "/login", nil, nil), http.StatusOK)
	})
	t.Run("404 im Layout", func(t *testing.T) {
		assertVollstaendigeSeite(t, e.request(t, "/parzellen/999", nil, e.session), http.StatusNotFound)
	})
}

// Fehler-Neuanzeigen nach einem abgewiesenen Formular nutzen dieselben Templates
// mit anderen Daten.
func TestFehlerNeuanzeigenVollstaendig(t *testing.T) {
	e := newTestEnv(t)
	seedAll(t, e)

	// Der Speicherversuch von Inspektion und Wertermittlung soll am
	// Datenbankzugriff scheitern.
	for _, table := range []string{"inspektionen", "wertermittlungen"} {
		for _, op := range []string{"INSERT", "UPDATE"} {
			if _, err := models.DB.Exec("CREATE TRIGGER sperre_" + table + op + " BEFORE " + op + " ON " + table +
				" BEGIN SELECT RAISE(ABORT, 'gesperrt'); END"); err != nil {
				t.Fatal(err)
			}
		}
	}

	for _, c := range []struct {
		path string
		form url.Values
	}{
		{"/parzellen/neu", url.Values{"nummer": {"99"}, "paechter_plz": {"abc"}}},
		{"/parzellen/1/edit", url.Values{"nummer": {"13"}, "groesse": {"100"}}},
		{"/inspektion/1", url.Values{"mangel_1": {"true"}, "frist": {"2030-01-31"}}},
		{"/wertermittlung/1", wertermittlungForm()},
		{"/admin/users", url.Values{"username": {"neu"}}},
		{"/admin/users/2/edit", url.Values{"action": {"update"}}},
		{"/change-password", url.Values{"current_password": {"x"}}},
	} {
		t.Run(c.path, func(t *testing.T) {
			rec := e.request(t, c.path, c.form, e.session)
			assertVollstaendigeSeite(t, rec, http.StatusOK)
			if !strings.Contains(rec.Body.String(), "alert-danger") {
				t.Error("Fehlermeldung fehlt")
			}
		})
	}

	t.Run("/login", func(t *testing.T) {
		assertVollstaendigeSeite(t, e.request(t, "/login", url.Values{"username": {"x"}}, nil), http.StatusOK)
	})
}

// layoutMitFehler ersetzt ein Inhalts-Template durch eines, das mitten in der
// Ausgabe scheitert.
type layoutMitFehler struct {
	fs.FS
	kaputt string
}

func (l layoutMitFehler) ReadFile(name string) ([]byte, error) {
	if name == l.kaputt {
		return []byte(`{{define "content"}}ANFANG{{if gt 1.5 1}}x{{end}}{{end}}`), nil
	}
	return fs.ReadFile(l.FS, name)
}

// Scheitert ein Template doch einmal zur Laufzeit, darf keine halbe Seite mit
// Status 200 hinausgehen.
func TestTemplateFehlerLiefert500(t *testing.T) {
	e := newTestEnv(t)
	original := GetEmbeddedFS()

	for name, kaputt := range map[string]string{
		"Fehlerseite im Layout":      "templates/dashboard.html",
		"auch Fehlerseite scheitert": "templates/error.html",
	} {
		t.Run(name, func(t *testing.T) {
			SetEmbeddedFS(layoutMitFehler{original, kaputt})
			defer SetEmbeddedFS(original)

			path := "/dashboard"
			if kaputt == "templates/error.html" {
				path = "/parzellen/999"
			}
			rec := e.request(t, path, nil, e.session)
			if strings.Contains(rec.Body.String(), "ANFANG") {
				t.Error("abgebrochene Teilausgabe wurde ausgeliefert")
			}
			if kaputt == "templates/dashboard.html" {
				assertVollstaendigeSeite(t, rec, http.StatusInternalServerError)
			} else if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "nicht gefunden") {
				t.Errorf("Klartext-Ersatz fehlt: %d %q", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestLoginSeiteAbmeldemeldungUndWeiterleitung(t *testing.T) {
	e := newTestEnv(t)
	const meldung = "Sie wurden erfolgreich abgemeldet"

	if rec := e.request(t, "/login", nil, nil); strings.Contains(rec.Body.String(), meldung) {
		t.Error("Abmeldemeldung ohne vorherige Abmeldung")
	}

	// Angemeldete brauchen das Formular nicht.
	rec := e.request(t, "/login", nil, e.session)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/admin" {
		t.Errorf("Angemeldeter Admin auf /login: %d nach %q", rec.Code, rec.Header().Get("Location"))
	}

	// Abmelden und dem Redirect mit dem alten Cookie folgen.
	rec = e.request(t, "/logout", url.Values{}, e.session)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("Abmelden: Status %d", rec.Code)
	}
	rec = e.request(t, rec.Header().Get("Location"), nil, e.session)
	assertVollstaendigeSeite(t, rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), meldung) {
		t.Error("Abmeldemeldung fehlt nach dem Abmelden")
	}
}
