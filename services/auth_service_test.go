package services

import (
	"errors"
	"strconv"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

// Die Kontosperre schützt ein einzelnes Konto vor gezieltem Raten. Die
// IP-Sperre darf dagegen nicht schon nach wenigen Fehlversuchen greifen:
// hinter NAT oder einem Reverse-Proxy teilen sich alle Mitglieder eine
// Adresse, und eine strenge IP-Sperre wäre dort ein Denial of Service.
func TestLoginThrottleThresholds(t *testing.T) {
	service := &AuthService{
		sessions:     map[string]*Session{},
		failedLogins: map[string]*failedLoginState{},
	}

	keys := throttleKeys("anna", "203.0.113.7")

	for i := 0; i < maxFailedLoginsPerAccount; i++ {
		lockErr, err := service.reserveLoginAttempt(keys)
		if err != nil {
			t.Fatalf("Sperre griff bereits nach %d Fehlversuchen", i)
		}
		// Genau der letzte erlaubte Versuch meldet die Sperre.
		if (lockErr == ErrAccountLocked) != (i == maxFailedLoginsPerAccount-1) {
			t.Errorf("Versuch %d: lockErr = %v", i+1, lockErr)
		}
	}

	if _, err := service.reserveLoginAttempt(keys); err == nil {
		t.Fatalf("Konto nach %d Fehlversuchen nicht gesperrt", maxFailedLoginsPerAccount)
	}

	// Ein anderes Konto von derselben IP muss sich weiterhin anmelden können.
	other := throttleKeys("bernd", "203.0.113.7")
	if _, err := service.reserveLoginAttempt(other); err != nil {
		t.Fatal("Kontosperre hat die gesamte IP mitgesperrt")
	}
}

func TestLoginThrottleIPLocksOnlyAfterManyAttempts(t *testing.T) {
	service := &AuthService{
		sessions:     map[string]*Session{},
		failedLogins: map[string]*failedLoginState{},
	}

	// Viele verschiedene Konten von derselben IP: jedes bleibt unter seiner
	// eigenen Schwelle, die IP-Schwelle wird erst am Ende erreicht.
	ip := "198.51.100.4"
	for i := 0; i < maxFailedLoginsPerIP; i++ {
		keys := throttleKeys(string(rune('a'+i%26))+string(rune('0'+i/26)), ip)
		service.reserveLoginAttempt(keys)
	}

	if _, err := service.reserveLoginAttempt(throttleKeys("neuer-nutzer", ip)); err == nil {
		t.Fatalf("IP nach %d Fehlversuchen nicht gesperrt", maxFailedLoginsPerIP)
	}

	if maxFailedLoginsPerIP <= maxFailedLoginsPerAccount {
		t.Fatal("IP-Schwelle muss über der Kontoschwelle liegen")
	}
}

// Ein erfolgreicher Login setzt den Kontozähler zurück. Vom IP-Zähler verschwindet
// nur der eigene Versuch - sonst hebt jedes gültige Konto die IP-Sperre auf.
func TestErfolgreicherLoginLaesstFremdeFehlversucheStehen(t *testing.T) {
	csvTestDB(t)
	authTestBenutzer(t, "clara")
	service := NewAuthService()
	const ip = "192.0.2.9"

	// Vier Fehlversuche auf dem eigenen Konto, der Rest auf fremden.
	for i := 0; i < maxFailedLoginsPerIP-1; i++ {
		name := "clara"
		if i >= maxFailedLoginsPerAccount-1 {
			name = "fremd" + strconv.Itoa(i)
		}
		if _, err := service.reserveLoginAttempt(throttleKeys(name, ip)); err != nil {
			t.Fatal(err)
		}
	}

	// Der Versuch erreicht beide Schwellen, die Anmeldung hebt die Sperren wieder auf.
	for range 2 {
		if _, err := service.Login("clara", authTestPasswort, ip, ""); err != nil {
			t.Fatalf("Anmeldung: %v", err)
		}
	}
	if _, exists := service.failedLogins["user:clara"]; exists {
		t.Error("Kontozähler wurde nicht zurückgesetzt")
	}
	if state := service.failedLogins["ip:"+ip]; state == nil || state.Count != maxFailedLoginsPerIP-1 {
		t.Errorf("IP-Zähler = %+v, erwartet %d", state, maxFailedLoginsPerIP-1)
	}
	if lockErr, err := service.reserveLoginAttempt(throttleKeys("fremd", ip)); lockErr != ErrIPLocked || err != nil {
		t.Errorf("nächster Fehlversuch sperrt die IP nicht: %v, %v", lockErr, err)
	}
}

// Ist kein Platz für die Passwortprüfung frei, endet das Warten nach der Frist,
// ohne als Fehlversuch zu zählen.
func TestLoginWartetNichtUnbegrenztAufPasswortpruefung(t *testing.T) {
	csvTestDB(t)
	authTestBenutzer(t, "clara")
	service := NewAuthService()
	service.passwordSlotWait = time.Millisecond
	for range cap(service.passwordSlots) {
		service.passwordSlots <- struct{}{}
	}

	for range maxFailedLoginsPerAccount + 1 {
		if _, err := service.Login("clara", authTestPasswort, "192.0.2.9", ""); !errors.Is(err, ErrLoginBusy) {
			t.Fatalf("Fehler = %v, erwartet ErrLoginBusy", err)
		}
	}
	if len(service.failedLogins) != 0 {
		t.Errorf("Wartende Anmeldungen zählen als Fehlversuch: %d Einträge", len(service.failedLogins))
	}

	<-service.passwordSlots
	if _, err := service.Login("clara", authTestPasswort, "192.0.2.9", ""); err != nil {
		t.Errorf("Anmeldung mit freiem Platz: %v", err)
	}
}

func TestSitzungEndetNachInaktivitaetUndHoechstdauer(t *testing.T) {
	csvTestDB(t)
	authTestBenutzer(t, "clara")
	service := NewAuthService()

	for name, altern := range map[string]func(*Session){
		"Inaktivität": func(s *Session) { s.LastSeen = time.Now().Add(-sessionIdleTimeout - time.Minute) },
		"Höchstdauer": func(s *Session) { s.CreatedAt = time.Now().Add(-sessionMaxLifetime - time.Minute) },
	} {
		session, err := service.Login("clara", authTestPasswort, "192.0.2.9", "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := service.ValidateSession(session.ID); err != nil {
			t.Fatalf("frische Sitzung: %v", err)
		}
		altern(session)
		if _, err := service.ValidateSession(session.ID); err == nil || service.GetSessionInfo(session.ID) != nil {
			t.Errorf("%s: Sitzung lebt weiter (err=%v)", name, err)
		}
	}
}

const authTestPasswort = "Gruenkohl!2026"

func authTestBenutzer(t *testing.T, username string) {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte(authTestPasswort), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	csvTestExec(t, `INSERT INTO users (username, email, password_hash, role) VALUES (?, 'x@example.org', ?, 'admin')`, username, string(hash))
}

// Die Tabelle darf nicht unbegrenzt wachsen - ihre Schlüssel enthalten den
// frei wählbaren Benutzernamen.
func TestFailedLoginTableIsBounded(t *testing.T) {
	service := &AuthService{
		sessions:     map[string]*Session{},
		failedLogins: map[string]*failedLoginState{},
	}

	for i := 0; i < maxThrottleEntries+500; i++ {
		service.reserveLoginAttempt([]throttleKey{{key: "user:muell" + time.Duration(i).String(), limit: 5}})
	}

	if len(service.failedLogins) > maxThrottleEntries {
		t.Fatalf("Tabelle wuchs auf %d Einträge (Grenze %d)", len(service.failedLogins), maxThrottleEntries)
	}
}
