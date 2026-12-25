package handlers

import (
	"bytes"
	"fmt"
	"log"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bl0rb/gartenamt/middleware"
	"github.com/bl0rb/gartenamt/models"
	"github.com/bl0rb/gartenamt/services"

	"golang.org/x/crypto/bcrypt"
)

func sitzungExec(t *testing.T, query string, args ...interface{}) {
	t.Helper()
	if _, err := models.DB.Exec(query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

func sitzungBenutzer(t *testing.T, username string, role models.UserRole) (*models.User, *services.Session) {
	t.Helper()
	createTestUser(t, username, role)
	session, err := services.GlobalAuth.Login(username, testPasswort, "127.0.0.1", "Test")
	if err != nil {
		t.Fatalf("Anmeldung %s: %v", username, err)
	}
	user, err := models.GetUserByID(session.UserID)
	if err != nil {
		t.Fatal(err)
	}
	return user, session
}

// auditEintraege zählt die Einträge einer Aktion.
func auditEintraege(t *testing.T, aktion string) []models.AuditLog {
	t.Helper()
	alle, err := models.GetAuditLogs(1000)
	if err != nil {
		t.Fatal(err)
	}
	var treffer []models.AuditLog
	for _, eintrag := range alle {
		if eintrag.Aktion == aktion {
			treffer = append(treffer, eintrag)
		}
	}
	return treffer
}

func sitzungCookie(rec *httptest.ResponseRecorder) *http.Cookie {
	for _, cookie := range rec.Result().Cookies() {
		if cookie.Name == "session_id" {
			return cookie
		}
	}
	return nil
}

func zumLogin(rec *httptest.ResponseRecorder) bool {
	return rec.Code == http.StatusSeeOther && strings.HasPrefix(rec.Header().Get("Location"), "/login")
}

// Wer deaktiviert oder herabgestuft wird, verliert den Zugriff sofort - egal,
// über welchen Weg sich der Datensatz geändert hat.
func TestSitzungFolgtDemKontoInDerDatenbank(t *testing.T) {
	e := newTestEnv(t)
	kasse, session := sitzungBenutzer(t, "kasse", models.RoleKassenwart)
	bearbeiten := fmt.Sprintf("/admin/users/%d/edit", kasse.ID)

	if rec := e.request(t, "/abrechnung", nil, session); rec.Code != http.StatusOK {
		t.Fatalf("Vorbedingung: Status %d", rec.Code)
	}

	// Haken "Konto aktiv" im Bearbeiten-Formular entfernt, Rolle unverändert.
	rec := e.request(t, bearbeiten, url.Values{"action": {"update"}, "username": {"kasse"},
		"email": {"kasse@example.org"}, "role": {"kassenwart"}}, e.session)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("Aktualisieren: Status %d", rec.Code)
	}
	if rec := e.request(t, "/abrechnung", nil, session); !zumLogin(rec) {
		t.Errorf("Sitzung lebt nach dem Deaktivieren weiter: Status %d", rec.Code)
	}

	// Eine beendete Sitzung kommt mit dem Reaktivieren nicht zurück.
	e.request(t, bearbeiten, url.Values{"action": {"reactivate"}}, e.session)
	if rec := e.request(t, "/abrechnung", nil, session); !zumLogin(rec) {
		t.Errorf("Sitzung nach dem Reaktivieren wieder gültig: Status %d", rec.Code)
	}

	// Änderungen an der Sitzungsverwaltung vorbei.
	_, session = sitzungBenutzer(t, "vera", models.RoleVorstand)
	sitzungExec(t, `UPDATE users SET role = 'user' WHERE username = 'vera'`)
	if rec := e.request(t, "/admin/users", nil, session); rec.Code != http.StatusForbidden {
		t.Errorf("herabgestufte Rolle: Status %d, erwartet 403", rec.Code)
	}
	sitzungExec(t, `UPDATE users SET active = 0 WHERE username = 'vera'`)
	if rec := e.request(t, "/profile", nil, session); !zumLogin(rec) {
		t.Errorf("deaktiviertes Konto: Status %d", rec.Code)
	}

	// Steht unter der ID ein anderer Name (Umbenennung, fremder Datenbestand),
	// gehört die Sitzung nicht mehr dazu.
	_, session = sitzungBenutzer(t, "wera", models.RoleKassenwart)
	sitzungExec(t, `UPDATE users SET username = 'andere', role = 'admin' WHERE username = 'wera'`)
	if rec := e.request(t, "/admin/users", nil, session); !zumLogin(rec) {
		t.Errorf("fremdes Konto unter derselben ID: Status %d", rec.Code)
	}
}

// Lässt sich das Konto gerade nicht prüfen, bleibt die Tür zu - die Sitzung
// übersteht die Störung aber.
func TestDatenbankfehlerBeiDerSitzungspruefung(t *testing.T) {
	e := newTestEnv(t)
	sitzungExec(t, `ALTER TABLE users RENAME TO users_weg`)

	rec := e.request(t, "/api/bauindex", nil, e.session)
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("Status %d, erwartet 503", rec.Code)
	}
	if cookie := sitzungCookie(rec); cookie != nil {
		t.Errorf("Sitzungs-Cookie wurde angefasst: %v", cookie)
	}
	// Seiten mit freiwilliger Anmeldung behandeln den Besucher als Gast.
	if rec := e.request(t, "/login", nil, e.session); rec.Code != http.StatusOK || sitzungCookie(rec) != nil {
		t.Errorf("/login: Status %d, Cookie %v", rec.Code, sitzungCookie(rec))
	}

	sitzungExec(t, `ALTER TABLE users_weg RENAME TO users`)
	if rec := e.request(t, "/api/bauindex", nil, e.session); rec.Code != http.StatusOK {
		t.Errorf("Sitzung überstand die Störung nicht: Status %d", rec.Code)
	}
}

// Ein Restore tauscht die Benutzertabelle aus. Alte Sitzungen verweisen dann
// auf Konten, die es nicht gibt oder die jemand anderem gehören.
func TestRestoreBeendetSitzungenUndStehtImAuditLog(t *testing.T) {
	e := newTestEnv(t)
	backup, err := models.CreateDatabaseBackup()
	if err != nil {
		t.Fatal(err)
	}
	inhalt, err := os.ReadFile(filepath.Join("backups", backup))
	if err != nil {
		t.Fatal(err)
	}
	// Dieses Konto fehlt im Backup.
	_, session := sitzungBenutzer(t, "vera", models.RoleVorstand)

	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	form.WriteField("action", "database_restore")
	part, err := form.CreateFormFile("backup_file", backup)
	if err != nil {
		t.Fatal(err)
	}
	part.Write(inhalt)
	form.Close()
	req := httptest.NewRequest(http.MethodPost, "/admin/backup", &body)
	req.Header.Set("Content-Type", form.FormDataContentType())
	req.AddCookie(&http.Cookie{Name: "session_id", Value: session.ID})
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	t.Cleanup(func() { models.DB.Close() })

	if !zumLogin(rec) {
		t.Fatalf("Restore: Status %d nach %q", rec.Code, rec.Header().Get("Location"))
	}
	if cookie := sitzungCookie(rec); cookie == nil || cookie.MaxAge >= 0 || len(rec.Result().Cookies()) != 1 {
		t.Errorf("Sitzungs-Cookie nicht gelöscht: %v", rec.Result().Cookies())
	}
	if rec := e.request(t, rec.Header().Get("Location"), nil, nil); !strings.Contains(rec.Body.String(), "wiederhergestellt") {
		t.Error("Login-Seite erklärt die erneute Anmeldung nicht")
	}

	for name, s := range map[string]*services.Session{"Auslöser": session, "Admin": e.session} {
		if rec := e.request(t, "/profile", nil, s); !zumLogin(rec) {
			t.Errorf("Sitzung %s überlebt den Restore: Status %d", name, rec.Code)
		}
	}

	eintraege := auditEintraege(t, "BACKUP_WIEDERHERGESTELLT")
	if len(eintraege) != 1 || eintraege[0].Benutzer != "vera" || eintraege[0].BenutzerID != nil {
		t.Errorf("Audit-Eintrag in der neuen Datenbank: %+v", eintraege)
	}
}

// Alle parallel eintreffenden Versuche zählen, bevor ihr Passwort geprüft wird.
func TestParalleleFehlversucheUmgehenDieSperreNicht(t *testing.T) {
	e := newTestEnv(t)
	hash, err := bcrypt.GenerateFromPassword([]byte(testPasswort), 8)
	if err != nil {
		t.Fatal(err)
	}
	sitzungExec(t, `INSERT INTO users (username, email, password_hash, role) VALUES ('kasse', 'k@example.org', ?, 'kassenwart')`, string(hash))

	const parallel = 30
	antworten := make([]string, parallel)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range antworten {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			rec := e.request(t, "/login", url.Values{"username": {"kasse"}, "password": {"falsch" + strconv.Itoa(i)}}, nil)
			antworten[i] = rec.Body.String()
		}()
	}
	close(start)
	wg.Wait()

	geprueft := 0
	for _, body := range antworten {
		if strings.Contains(body, "Ungültige Anmeldedaten") {
			geprueft++
		}
	}
	// Der fünfte Versuch löst die Sperre aus und meldet sie bereits.
	if geprueft > 4 {
		t.Errorf("%d von %d parallelen Versuchen wurden ausgewertet", geprueft, parallel)
	}
	if rec := e.request(t, "/login", url.Values{"username": {"kasse"}, "password": {testPasswort}}, nil); rec.Code != http.StatusOK {
		t.Errorf("Konto nicht gesperrt: Status %d", rec.Code)
	}

	// Eine Sperre ergibt einen Eintrag, die übrigen Fehlversuche keinen.
	sperren := auditEintraege(t, "ANMELDUNG_GESPERRT")
	if len(sperren) != 1 || !strings.Contains(sperren[0].Beschreibung, `"kasse"`) {
		t.Errorf("Audit-Einträge zur Sperre: %+v", sperren)
	}
	if alle, _ := models.GetAuditLogs(1000); len(alle) != len(sperren) {
		t.Errorf("Fehlversuche fluten das Audit-Log: %d Einträge", len(alle))
	}
}

func TestLoginBenutzernameBegrenzt(t *testing.T) {
	e := newTestEnv(t)
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	for name, username := range map[string]string{
		"Zeilenumbruch": "x\nErfolgreiche Anmeldung: admin",
		"zu lang":       strings.Repeat("ü", 200000),
	} {
		t.Run(name, func(t *testing.T) {
			logs.Reset()
			rec := e.request(t, "/login", url.Values{"username": {username}, "password": {"falsch"}}, nil)
			if !strings.Contains(rec.Body.String(), "Benutzername ist ungültig") {
				t.Error("Meldung fehlt")
			}
			if strings.Contains(logs.String(), "\nErfolgreiche") || logs.Len() > 1000 {
				t.Errorf("Name gelangt unbereinigt ins Log (%d Bytes)", logs.Len())
			}
		})
	}
}

func TestClientIPHinterProxy(t *testing.T) {
	t.Setenv("TRUSTED_PROXY_IPS", "10.0.0.1, 10.0.0.2,::1")
	vorher := trustedProxyIPs
	trustedProxyIPs = loadTrustedProxyIPs
	t.Cleanup(func() { trustedProxyIPs = vorher })

	for _, c := range []struct {
		name, peer, realIP string
		xff                []string
		want               string
	}{
		{"kein Proxy", "203.0.113.9:1", "198.51.100.1", []string{"198.51.100.1"}, "203.0.113.9"},
		{"Proxy hängt an, linker Eintrag gefälscht", "10.0.0.1:1", "", []string{"1.2.3.4, 203.0.113.9"}, "203.0.113.9"},
		{"Kette vertrauenswürdiger Proxys", "10.0.0.1:1", "", []string{"1.2.3.4, 203.0.113.9, 10.0.0.2"}, "203.0.113.9"},
		{"Header auf mehrere Zeilen verteilt", "10.0.0.1:1", "", []string{"1.2.3.4", "203.0.113.9"}, "203.0.113.9"},
		{"IPv6 in anderer Schreibweise", "[::1]:1", "", []string{"2001:DB8:0::7"}, "2001:db8::7"},
		{"IPv4 als IPv6 abgebildet", "[::ffff:10.0.0.1]:1", "", []string{"203.0.113.9"}, "203.0.113.9"},
		{"keine IP-Adresse", "10.0.0.1:1", "", []string{"203.0.113.9, unbekannt"}, "10.0.0.1"},
		{"nur vertrauenswürdige Proxys", "10.0.0.1:1", "", []string{"10.0.0.2"}, "10.0.0.1"},
		{"X-Real-IP ohne X-Forwarded-For", "10.0.0.1:1", " 203.0.113.9 ", nil, "203.0.113.9"},
		{"X-Real-IP ist keine Adresse", "10.0.0.1:1", "a\"b", nil, "10.0.0.1"},
		{"X-Forwarded-For hat Vorrang", "10.0.0.1:1", "1.2.3.4", []string{"203.0.113.9"}, "203.0.113.9"},
	} {
		t.Run(c.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.RemoteAddr = c.peer
			for _, wert := range c.xff {
				req.Header.Add("X-Forwarded-For", wert)
			}
			if c.realIP != "" {
				req.Header.Set("X-Real-IP", c.realIP)
			}
			if got := getClientIP(req); got != c.want {
				t.Errorf("getClientIP = %q, erwartet %q", got, c.want)
			}
		})
	}
}

func TestLoginWeiterleitungBehaeltQuery(t *testing.T) {
	e := newTestEnv(t)
	const ziel = "/parzellen/1/invoice/history?month=3&year=2026"

	rec := e.request(t, ziel, nil, nil)
	loginURL := rec.Header().Get("Location")
	if want := "/login?redirect=" + url.QueryEscape(ziel); loginURL != want {
		t.Fatalf("Weiterleitung nach %q, erwartet %q", loginURL, want)
	}
	rec = e.request(t, loginURL, url.Values{"username": {"chefin"}, "password": {testPasswort}}, nil)
	if got := rec.Header().Get("Location"); got != ziel {
		t.Errorf("nach der Anmeldung %q, erwartet %q", got, ziel)
	}

	// Ein abgelaufener POST darf nicht per GET auf derselben Adresse landen.
	rec = e.request(t, "/change-password", url.Values{"current_password": {"x"}}, nil)
	if got := rec.Header().Get("Location"); got != "/login" {
		t.Errorf("POST ohne Sitzung führt nach %q", got)
	}
}

// Das Cookie läuft mit der Aktivität mit, aber nie über die Höchstdauer hinaus.
func TestSitzungsCookieWirdVerlaengert(t *testing.T) {
	e := newTestEnv(t)
	tag := int((24 * time.Hour).Seconds())

	cookie := sitzungCookie(e.request(t, "/profile", nil, e.session))
	if cookie == nil || cookie.Value != e.session.ID || cookie.MaxAge < tag-60 || cookie.MaxAge > tag {
		t.Fatalf("Cookie nach Aktivität: %v", cookie)
	}

	e.session.CreatedAt = time.Now().Add(-7*24*time.Hour + 30*time.Minute)
	rec := e.request(t, "/profile", nil, e.session)
	if cookie := sitzungCookie(rec); cookie == nil || cookie.MaxAge < 28*60 || cookie.MaxAge > 30*60 {
		t.Errorf("Cookie kurz vor der Höchstdauer: %v", cookie)
	}
	// Weniger als eine Stunde übrig: die Warnung erscheint sofort.
	if !strings.Contains(strings.Join(strings.Fields(rec.Body.String()), " "), "insertAdjacentElement('afterend', banner); }, 0 );") {
		t.Error("Ablaufwarnung richtet sich nicht nach der Restlaufzeit")
	}
}

func TestPasswortregeln(t *testing.T) {
	e := newTestEnv(t)
	meldung := func(rec *httptest.ResponseRecorder, want string) {
		t.Helper()
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("Status %d, Meldung %q fehlt", rec.Code, want)
		}
	}
	aendern := func(neu string) *httptest.ResponseRecorder {
		return e.request(t, "/change-password", url.Values{"current_password": {testPasswort},
			"new_password": {neu}, "confirm_password": {neu}}, e.session)
	}

	// Das Initialpasswort lässt sich nicht durch sich selbst ersetzen.
	sitzungExec(t, `UPDATE users SET must_change_password = 1`)
	meldung(aendern(testPasswort), "muss sich vom aktuellen unterscheiden")
	if user, err := models.GetUserByUsername("chefin"); err != nil || !user.MustChangePassword {
		t.Error("Pflicht zur Passwortänderung ist entfallen")
	}
	sitzungExec(t, `UPDATE users SET must_change_password = 0`)

	// bcrypt verarbeitet höchstens 72 Bytes: 40 Umlaute sind 80.
	zuLang := strings.Repeat("äö", 20)
	meldung(aendern(zuLang), "höchstens 72")
	createTestUser(t, "kasse", models.RoleKassenwart)
	meldung(e.request(t, "/admin/users/2/edit", url.Values{"action": {"reset_password"},
		"new_password": {zuLang}, "confirm_password": {zuLang}}, e.session), "höchstens 72")

	// Nach einem Fehler stehen die Eingaben noch da, das Passwort nicht.
	rec := e.request(t, "/admin/users", url.Values{"username": {"neu-hier"}, "email": {"neu@example.org"},
		"password": {"zu-kurz!"}, "role": {"kassenwart"}}, e.session)
	meldung(rec, "mindestens 10 Zeichen")
	for _, want := range []string{`value="neu-hier"`, `value="neu@example.org"`, `value="kassenwart" selected`} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("Eingabe %s fehlt", want)
		}
	}
	if strings.Contains(rec.Body.String(), "zu-kurz!") {
		t.Error("Passwort steht in der Seite")
	}

	for _, path := range []string{"/profile", "/admin/users", "/admin/users/2/edit"} {
		body := e.request(t, path, nil, e.session).Body.String()
		if strings.Contains(body, `minlength="6"`) || strings.Contains(body, "indestens 6 Zeichen") || !strings.Contains(body, `minlength="10"`) {
			t.Errorf("%s nennt andere Regeln als der Server", path)
		}
	}
}

func TestLetzterAdministratorBleibt(t *testing.T) {
	e := newTestEnv(t)
	const gesperrt = "Das Konto kann nicht deaktiviert werden"
	liste := func() string { return e.request(t, "/admin/users", nil, e.session).Body.String() }

	// Einziger Administrator: beide Seiten bieten die Aktion nicht an.
	if strings.Contains(liste(), `confirmDeactivateUser('chefin'`) {
		t.Error("Liste bietet das Deaktivieren des letzten Administrators an")
	}
	if body := e.request(t, "/admin/users/1/edit", nil, e.session).Body.String(); !strings.Contains(body, gesperrt) || strings.Contains(body, `value="deactivate"`) {
		t.Error("Bearbeiten-Seite bietet das Deaktivieren des letzten Administrators an")
	}

	// Ein zweites Administratorkonto ist nicht mehr das letzte, auch wenn es
	// "admin" heißt: Liste und Bearbeiten-Seite sagen dasselbe.
	createTestUser(t, "admin", models.RoleAdmin)
	if !strings.Contains(liste(), `confirmDeactivateUser('admin'`) {
		t.Error("Liste sperrt das Konto nach dem Namen statt nach der Regel")
	}
	if body := e.request(t, "/admin/users/2/edit", nil, e.session).Body.String(); !strings.Contains(body, `value="deactivate"`) || strings.Contains(body, gesperrt) {
		t.Error("Bearbeiten-Seite weicht von der Liste ab")
	}

	// Zwei Administratoren sperren sich gegenseitig: nur einer kommt durch.
	admin2, err := services.GlobalAuth.Login("admin", testPasswort, "127.0.0.1", "Test")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for id, session := range map[int]*services.Session{admin2.UserID: e.session, e.session.UserID: admin2} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			e.request(t, fmt.Sprintf("/admin/users/%d/edit", id), url.Values{"action": {"deactivate"}}, session)
		}()
	}
	wg.Wait()
	if n := lesefehlerZaehlen(t, `SELECT COUNT(*) FROM users WHERE role = 'admin' AND active = 1`); n != 1 {
		t.Errorf("%d aktive Administratoren, erwartet 1", n)
	}
}

func TestAnmeldeereignisseImAuditLog(t *testing.T) {
	e := newTestEnv(t)
	rec := e.request(t, "/login", url.Values{"username": {"chefin"}, "password": {testPasswort}}, nil)
	cookie := sitzungCookie(rec)
	if cookie == nil {
		t.Fatalf("Anmeldung: Status %d", rec.Code)
	}
	session := &services.Session{ID: cookie.Value}
	const neu = "Rosenkohl!2027"
	if rec := e.request(t, "/change-password", url.Values{"current_password": {testPasswort},
		"new_password": {neu}, "confirm_password": {neu}}, session); rec.Code != http.StatusSeeOther {
		t.Fatalf("Passwortänderung: Status %d", rec.Code)
	}
	e.request(t, "/logout", url.Values{}, session)
	// Abmelden ohne Sitzung ist kein Ereignis.
	e.request(t, "/logout", url.Values{}, session)

	for _, aktion := range []string{"ANMELDUNG", "PASSWORT_GEAENDERT", "ABMELDUNG"} {
		eintraege := auditEintraege(t, aktion)
		if len(eintraege) != 1 || eintraege[0].Benutzer != "chefin" || eintraege[0].BenutzerID == nil || *eintraege[0].BenutzerID != 1 {
			t.Errorf("%s: %+v", aktion, eintraege)
		}
	}
}

// Die Middleware reicht Sitzungen an parallele Anfragen weiter, während andere
// sie verlängern (schlägt nur mit -race an).
func TestSitzungParallelNutzbar(t *testing.T) {
	e := newTestEnv(t)
	handler := middleware.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		session := middleware.GetSessionFromContext(r.Context())
		fmt.Fprint(w, session.LastSeen, session.Role, session.MustChangePassword)
		for _, s := range services.GlobalAuth.GetActiveSessions() {
			fmt.Fprint(w, s.LastSeen)
		}
	})
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 10 {
				req := httptest.NewRequest(http.MethodGet, "/", nil)
				req.AddCookie(&http.Cookie{Name: "session_id", Value: e.session.ID})
				handler(httptest.NewRecorder(), req)
			}
		}()
	}
	wg.Wait()
}
