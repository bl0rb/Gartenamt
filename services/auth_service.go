package services

import (
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/bl0rb/gartenamt/models"
)

// Schwellwerte für die Login-Drosselung und die Session-Laufzeit
const (
	// maxFailedLoginsPerAccount schützt ein einzelnes Konto vor gezieltem
	// Raten. maxFailedLoginsPerIP liegt bewusst deutlich höher: hinter NAT
	// oder einem Reverse-Proxy teilen sich alle Mitglieder eine Adresse -
	// eine gleich strenge IP-Sperre würde dort nach fünf Tippfehlern den
	// gesamten Verein aussperren.
	maxFailedLoginsPerAccount = 5
	maxFailedLoginsPerIP      = 50
	loginLockoutTime          = 15 * time.Minute

	// maxThrottleEntries deckelt die Fehlversuchs-Tabelle. Ihre Schlüssel
	// enthalten den frei wählbaren Benutzernamen - ohne Obergrenze könnte ein
	// Skript darüber den Speicher füllen.
	maxThrottleEntries = 5000

	// sessionIdleTimeout beendet Sitzungen ohne Aktivität, sessionMaxLifetime
	// begrenzt sie unabhängig von der Aktivität. Ohne die zweite Grenze lässt
	// sich eine Sitzung durch regelmäßige Aufrufe unbegrenzt verlängern.
	sessionIdleTimeout = 24 * time.Hour
	sessionMaxLifetime = 7 * 24 * time.Hour

	// passwordSlotWait begrenzt, wie lange eine Anmeldung auf einen freien
	// Platz für die rechenintensive Passwortprüfung wartet.
	passwordSlotWait = 5 * time.Second
)

type failedLoginState struct {
	Count       int
	LastAttempt time.Time
	LockedUntil time.Time
}

// ErrLoginThrottled signalisiert eine aktive Login-Sperre nach zu vielen Fehlversuchen.
var ErrLoginThrottled = errors.New("zu viele fehlgeschlagene Anmeldeversuche - bitte später erneut versuchen")

// ErrAccountLocked und ErrIPLocked meldet der Fehlversuch, der die jeweilige
// Sperre auslöst. Weitere Versuche erhalten nur noch ErrLoginThrottled.
var (
	ErrAccountLocked = fmt.Errorf("konto gesperrt: %w", ErrLoginThrottled)
	ErrIPLocked      = fmt.Errorf("IP-Adresse gesperrt: %w", ErrLoginThrottled)
)

// ErrLoginBusy signalisiert, dass zu viele Passwortprüfungen gleichzeitig laufen.
var ErrLoginBusy = errors.New("zu viele gleichzeitige Anmeldungen - bitte gleich erneut versuchen")

// ErrSessionUnverified signalisiert, dass sich eine Sitzung wegen eines
// Datenbankfehlers gerade nicht prüfen lässt. Sie ist damit weder gültig noch
// beendet.
var ErrSessionUnverified = errors.New("sitzung kann gerade nicht geprüft werden")

// Session repräsentiert eine Benutzersitzung
type Session struct {
	ID                 string
	UserID             int
	Username           string
	Role               string
	CreatedAt          time.Time
	LastSeen           time.Time
	IPAddress          string
	UserAgent          string
	MustChangePassword bool
}

// ExpiresAt ist der Zeitpunkt, zu dem die Sitzung ohne weitere Aktivität endet.
func (s *Session) ExpiresAt() time.Time {
	idle, lifetime := s.LastSeen.Add(sessionIdleTimeout), s.CreatedAt.Add(sessionMaxLifetime)
	if lifetime.Before(idle) {
		return lifetime
	}
	return idle
}

// WarnDelayMillis liefert die Zeit bis zur Ablaufwarnung im Layout: eine Stunde
// vor dem Ende der Sitzung, bei kürzerer Restlaufzeit sofort.
func (s *Session) WarnDelayMillis() int64 {
	return max(0, time.Until(s.ExpiresAt().Add(-time.Hour)).Milliseconds())
}

// AuthService verwaltet Authentifizierung und Sessions
type AuthService struct {
	sessions     map[string]*Session
	failedLogins map[string]*failedLoginState
	mutex        sync.RWMutex

	// passwordSlots begrenzt gleichzeitige bcrypt-Läufe, damit Anmeldeversuche
	// nicht alle Kerne belegen.
	passwordSlots    chan struct{}
	passwordSlotWait time.Duration
}

// NewAuthService erstellt einen neuen Auth-Service
func NewAuthService() *AuthService {
	service := &AuthService{
		sessions:         make(map[string]*Session),
		failedLogins:     make(map[string]*failedLoginState),
		passwordSlots:    make(chan struct{}, max(1, runtime.GOMAXPROCS(0)/2)),
		passwordSlotWait: passwordSlotWait,
	}

	// Cleanup-Routine für abgelaufene Sessions
	go service.cleanupExpiredSessions()

	return service
}

// Login authentifiziert einen Benutzer und erstellt eine Session. Die
// zurückgegebene Session ist der gespeicherte Eintrag: solange der Client ihre
// ID nicht kennt, greift keine andere Anfrage darauf zu.
func (as *AuthService) Login(username, password, ipAddress, userAgent string) (*Session, error) {
	// Vor Zählern und Logs: der Name ist ohne Anmeldung frei wählbar.
	if err := models.ValidateUsername(username); err != nil {
		return nil, err
	}

	// Zwei getrennte Zähler: einer pro Konto, einer pro Absender-IP. Eine
	// Sperre allein pro Kombination ließe sich umgehen, indem der Angreifer
	// die Quelladresse wechselt - im LAN ist das trivial.
	keys := throttleKeys(username, ipAddress)
	lockErr, err := as.reserveLoginAttempt(keys)
	if err != nil {
		return nil, err
	}

	user, err := as.checkCredentials(username, password)
	switch {
	case errors.Is(err, ErrLoginBusy):
		// Ohne Passwortprüfung war es kein Fehlversuch.
		as.releaseLoginAttempt(keys)
		return nil, err
	case err != nil && lockErr != nil:
		return nil, lockErr
	case err != nil:
		return nil, err
	}

	as.settleSuccessfulLogin(keys)

	// Bestehende Sessions für diesen Benutzer löschen
	as.InvalidateUserSessions(user.ID)

	// Neue Session erstellen
	sessionID, err := generateSessionID()
	if err != nil {
		return nil, err
	}

	session := &Session{
		ID:                 sessionID,
		UserID:             user.ID,
		Username:           user.Username,
		Role:               user.Role,
		CreatedAt:          time.Now(),
		LastSeen:           time.Now(),
		IPAddress:          ipAddress,
		UserAgent:          userAgent,
		MustChangePassword: user.MustChangePassword,
	}

	// Session speichern
	as.mutex.Lock()
	as.sessions[sessionID] = session
	as.mutex.Unlock()

	// Last-Login in Datenbank aktualisieren
	user.UpdateLastLogin()

	log.Printf("Erfolgreicher Login: %q (Session: %s)", user.Username, sessionID[:8])
	return session, nil
}

// checkCredentials lädt den Benutzer und prüft sein Passwort. Ist innerhalb der
// Wartezeit kein Platz für die Prüfung frei, liefert es ErrLoginBusy.
func (as *AuthService) checkCredentials(username, password string) (*models.User, error) {
	timer := time.NewTimer(as.passwordSlotWait)
	defer timer.Stop()
	select {
	case as.passwordSlots <- struct{}{}:
		defer func() { <-as.passwordSlots }()
	case <-timer.C:
		return nil, ErrLoginBusy
	}

	// Benutzer aus Datenbank laden
	user, err := models.GetUserByUsername(username)
	if err != nil {
		// Ohne diesen Vergleich antwortet die Anmeldung bei unbekanntem
		// Benutzer sofort, bei bekanntem erst nach dem bcrypt-Durchlauf -
		// die Antwortzeit verrät damit, welche Konten existieren.
		models.ConsumeDummyPasswordTime(password)
		log.Printf("Login-Versuch fehlgeschlagen für Benutzer: %q - %v", username, err)
		return nil, errors.New("ungültige Anmeldedaten")
	}

	// Passwort validieren
	if !user.ValidatePassword(password) {
		log.Printf("Falsches Passwort für Benutzer: %q", username)
		return nil, errors.New("ungültige Anmeldedaten")
	}

	return user, nil
}

// ValidateSession überprüft eine Session, gleicht sie mit dem Konto in der
// Datenbank ab und verlängert sie. Deaktivierte Konten verlieren den Zugriff
// damit sofort, geänderte Rollen gelten ab der nächsten Anfrage. Der Name muss
// ebenfalls passen: nach einem Restore kann unter derselben ID jemand anderes
// stehen. Geliefert wird eine Kopie, weil parallele Anfragen derselben Sitzung
// den Eintrag ändern.
func (as *AuthService) ValidateSession(sessionID string) (*Session, error) {
	if sessionID == "" {
		return nil, errors.New("keine Session-ID")
	}

	session := as.GetSessionInfo(sessionID)
	if session == nil {
		return nil, errors.New("session nicht gefunden")
	}

	// Inaktivität und absolute Laufzeit prüfen
	if time.Since(session.LastSeen) > sessionIdleTimeout {
		as.InvalidateSession(sessionID)
		return nil, errors.New("session abgelaufen")
	}

	if time.Since(session.CreatedAt) > sessionMaxLifetime {
		as.InvalidateSession(sessionID)
		return nil, errors.New("session hat die maximale Laufzeit erreicht")
	}

	user, err := models.GetUserByID(session.UserID)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && (!user.Active || user.Username != session.Username)) {
		as.InvalidateSession(sessionID)
		return nil, errors.New("konto nicht vorhanden, deaktiviert oder umbenannt")
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrSessionUnverified, err)
	}

	as.mutex.Lock()
	defer as.mutex.Unlock()

	// Die Sitzung kann während der Datenbankabfrage beendet worden sein.
	stored, exists := as.sessions[sessionID]
	if !exists {
		return nil, errors.New("session nicht gefunden")
	}
	stored.Role = user.Role
	stored.MustChangePassword = user.MustChangePassword
	stored.LastSeen = time.Now()

	current := *stored
	return &current, nil
}

// InvalidateSession beendet eine Session
func (as *AuthService) InvalidateSession(sessionID string) {
	as.mutex.Lock()
	defer as.mutex.Unlock()

	if session, exists := as.sessions[sessionID]; exists {
		log.Printf("Session beendet: %s (Benutzer: %q)", sessionID[:8], session.Username)
		delete(as.sessions, sessionID)
	}
}

// Logout beendet die Benutzersitzung
func (as *AuthService) Logout(sessionID string) {
	as.InvalidateSession(sessionID)
}

// GetSessionInfo gibt eine Kopie der Session zurück, nil wenn es sie nicht gibt
func (as *AuthService) GetSessionInfo(sessionID string) *Session {
	as.mutex.RLock()
	defer as.mutex.RUnlock()

	if session, exists := as.sessions[sessionID]; exists {
		current := *session
		return &current
	}
	return nil
}

// GetActiveSessions gibt Kopien aller aktiven Sessions zurück (für Admin)
func (as *AuthService) GetActiveSessions() []*Session {
	as.mutex.RLock()
	defer as.mutex.RUnlock()

	var sessions []*Session
	for _, session := range as.sessions {
		current := *session
		sessions = append(sessions, &current)
	}
	return sessions
}

// InvalidateUserSessions beendet alle Sessions eines Benutzers.
func (as *AuthService) InvalidateUserSessions(userID int) {
	as.mutex.Lock()
	defer as.mutex.Unlock()

	for sessionID, session := range as.sessions {
		if session.UserID == userID {
			log.Printf("Session invalidiert: %s (Benutzer-ID: %d)", sessionID[:8], userID)
			delete(as.sessions, sessionID)
		}
	}
}

// InvalidateAllSessions beendet alle Sessions, z.B. nach einem Restore, der die
// Benutzertabelle ersetzt.
func (as *AuthService) InvalidateAllSessions() {
	as.mutex.Lock()
	defer as.mutex.Unlock()

	log.Printf("Alle Sessions beendet: %d", len(as.sessions))
	clear(as.sessions)
}

// InvalidateOtherUserSessions beendet alle Sessions eines Benutzers außer der
// angegebenen (z.B. nach einer Passwortänderung die aktuelle Sitzung behalten).
func (as *AuthService) InvalidateOtherUserSessions(userID int, keepSessionID string) {
	as.mutex.Lock()
	defer as.mutex.Unlock()

	for sessionID, session := range as.sessions {
		if session.UserID == userID && sessionID != keepSessionID {
			log.Printf("Session invalidiert: %s (Benutzer-ID: %d)", sessionID[:8], userID)
			delete(as.sessions, sessionID)
		}
	}
}

// Private Hilfsfunktionen

// throttleKey ist ein Zähler-Schlüssel mit eigener Schwelle.
type throttleKey struct {
	key     string
	limit   int
	lockErr error // Fehler des Versuchs, der die Sperre auslöst
}

// throttleKeys liefert die Zähler eines Anmeldeversuchs: zuerst den für das
// Konto, dann den für die Absender-IP, jeweils mit eigener Schwelle.
func throttleKeys(username, ipAddress string) []throttleKey {
	return []throttleKey{
		{"user:" + strings.ToLower(strings.TrimSpace(username)), maxFailedLoginsPerAccount, ErrAccountLocked},
		{"ip:" + ipAddress, maxFailedLoginsPerIP, ErrIPLocked},
	}
}

// reserveLoginAttempt blockiert Logins, solange eine der Sperren aktiv ist, und
// zählt den Versuch sonst sofort als Fehlversuch. Beides geschieht in einem
// Schritt vor der Passwortprüfung: würde erst danach gezählt, kämen beliebig
// viele parallele Versuche an der Sperre vorbei. Erreicht der Versuch eine
// Schwelle, liefert lockErr den Fehler, der gilt, wenn er tatsächlich scheitert.
func (as *AuthService) reserveLoginAttempt(keys []throttleKey) (lockErr, err error) {
	as.mutex.Lock()
	defer as.mutex.Unlock()

	now := time.Now()
	for _, k := range keys {
		if state, exists := as.failedLogins[k.key]; exists && now.Before(state.LockedUntil) {
			return nil, ErrLoginThrottled
		}
	}

	for _, k := range keys {
		state, exists := as.failedLogins[k.key]
		// Zähler nur neu beginnen, wenn der letzte Fehlversuch länger als das
		// Sperrfenster zurückliegt (und keine aktive Sperre mehr besteht).
		if !exists || (now.Sub(state.LastAttempt) > loginLockoutTime && now.After(state.LockedUntil)) {
			state = &failedLoginState{}
			as.failedLogins[k.key] = state
		}

		state.Count++
		state.LastAttempt = now
		if state.Count >= k.limit && now.After(state.LockedUntil) {
			state.LockedUntil = now.Add(loginLockoutTime)
			lockErr = k.lockErr
		}
	}

	as.pruneFailedLoginsLocked(now)
	return lockErr, nil
}

// releaseLoginAttempt nimmt einen gezählten Versuch zurück, samt einer Sperre,
// die nur seinetwegen besteht.
func (as *AuthService) releaseLoginAttempt(keys []throttleKey) {
	as.mutex.Lock()
	defer as.mutex.Unlock()

	for _, k := range keys {
		state, exists := as.failedLogins[k.key]
		if !exists {
			continue
		}
		state.Count--
		if state.Count < k.limit {
			state.LockedUntil = time.Time{}
		}
		if state.Count <= 0 {
			delete(as.failedLogins, k.key)
		}
	}
}

// pruneFailedLoginsLocked hält die Tabelle klein: zuerst fallen abgelaufene
// Einträge weg, danach - falls immer noch zu viele - die ältesten.
// Der Aufrufer hält bereits den Schreib-Lock.
func (as *AuthService) pruneFailedLoginsLocked(now time.Time) {
	if len(as.failedLogins) <= maxThrottleEntries {
		return
	}

	for key, state := range as.failedLogins {
		if now.Sub(state.LastAttempt) > loginLockoutTime && now.After(state.LockedUntil) {
			delete(as.failedLogins, key)
		}
	}

	for len(as.failedLogins) > maxThrottleEntries {
		oldestKey := ""
		var oldest time.Time
		for key, state := range as.failedLogins {
			if oldestKey == "" || state.LastAttempt.Before(oldest) {
				oldestKey, oldest = key, state.LastAttempt
			}
		}
		if oldestKey == "" {
			return
		}
		delete(as.failedLogins, oldestKey)
	}
}

// settleSuccessfulLogin setzt nach einer Anmeldung den Zähler des Kontos
// zurück. Der IP-Zähler verliert nur den eigenen Versuch: sonst könnte jeder mit
// einem gültigen Konto die IP-Sperre beliebig oft aufheben.
func (as *AuthService) settleSuccessfulLogin(keys []throttleKey) {
	as.releaseLoginAttempt(keys)

	as.mutex.Lock()
	defer as.mutex.Unlock()
	delete(as.failedLogins, keys[0].key)
}

func (as *AuthService) cleanupExpiredSessions() {
	ticker := time.NewTicker(1 * time.Hour)
	defer ticker.Stop()

	for range ticker.C {
		as.mutex.Lock()
		now := time.Now()
		expired := make([]string, 0)

		for sessionID, session := range as.sessions {
			if now.Sub(session.LastSeen) > sessionIdleTimeout || now.Sub(session.CreatedAt) > sessionMaxLifetime {
				expired = append(expired, sessionID)
			}
		}

		for _, sessionID := range expired {
			delete(as.sessions, sessionID)
		}

		if len(expired) > 0 {
			log.Printf("Abgelaufene Sessions bereinigt: %d", len(expired))
		}

		// Veraltete Fehlversuchs-Einträge aufräumen (letzter Versuch älter als
		// das Sperrfenster und keine aktive Sperre mehr)
		for key, state := range as.failedLogins {
			if now.Sub(state.LastAttempt) > loginLockoutTime && now.After(state.LockedUntil) {
				delete(as.failedLogins, key)
			}
		}
		as.mutex.Unlock()
	}
}

func generateSessionID() (string, error) {
	bytes := make([]byte, 32)
	if _, err := rand.Read(bytes); err != nil {
		return "", err
	}
	return hex.EncodeToString(bytes), nil
}

// Globale Auth-Service Instanz
var GlobalAuth *AuthService

// InitAuth initialisiert den Auth-Service
func InitAuth() {
	GlobalAuth = NewAuthService()
	log.Println("🔐 Auth-Service initialisiert")
}

// Initial-Zugangsdaten des automatisch erzeugten Standard-Admins. Solange das
// Initialpasswort noch nicht geändert wurde, werden sie auf der Login-Seite
// angezeigt (die Konsolenausgabe ist z.B. beim Start als macOS-App unsichtbar).
var (
	initialCredsMutex    sync.RWMutex
	initialAdminUsername string
	initialAdminPassword string
)

// InitialAdminCredentials liefert die Initial-Zugangsdaten für die Anzeige auf
// der Login-Seite, solange das Initialpasswort noch nicht geändert wurde.
func InitialAdminCredentials() (username, password string, ok bool) {
	initialCredsMutex.RLock()
	defer initialCredsMutex.RUnlock()
	return initialAdminUsername, initialAdminPassword, initialAdminPassword != ""
}

// ClearInitialAdminCredentials entfernt die Initial-Zugangsdaten aus der Anzeige
// (aufzurufen, sobald das Initialpasswort geändert wurde).
func ClearInitialAdminCredentials() {
	initialCredsMutex.Lock()
	defer initialCredsMutex.Unlock()
	initialAdminUsername = ""
	initialAdminPassword = ""
}

func setInitialAdminCredentials(username, password string) {
	initialCredsMutex.Lock()
	defer initialCredsMutex.Unlock()
	initialAdminUsername = username
	initialAdminPassword = password
}

// CreateDefaultAdmin erstellt einen Standard-Administrator falls noch keiner
// existiert. Das Passwort wird zufällig generiert, auf der Konsole ausgegeben
// und bis zur ersten Passwortänderung auf der Login-Seite angezeigt. Wurde die
// App neu gestartet, bevor das Initialpasswort geändert wurde, wird es neu
// generiert, damit die Anzeige auf der Login-Seite gültig bleibt.
func CreateDefaultAdmin() error {
	const defaultUsername = "admin"

	if count := models.CountUsers(); count > 0 {
		// Initialpasswort noch nie geändert? Dann neu generieren, damit es
		// auf der Login-Seite angezeigt werden kann. Nur solange der
		// automatisch erzeugte Admin der einzige Benutzer ist - ein per
		// Admin-Reset gesetztes Flag darf keine Anzeige auslösen.
		if count > 1 {
			return nil
		}
		admin, err := models.GetUserByUsername(defaultUsername)
		if err != nil {
			return nil
		}
		// Regenerieren, wenn die Passwortänderung noch aussteht - oder das
		// Konto noch nie benutzt wurde (Upgrade von Versionen, die das
		// Initialpasswort nur auf der Konsole ausgaben: es ist dann faktisch
		// verloren, z.B. beim Start als macOS-App ohne sichtbare Konsole).
		if !admin.MustChangePassword && admin.LastLogin != nil {
			return nil
		}

		password, err := generateInitialPassword()
		if err != nil {
			return fmt.Errorf("konnte kein Initial-Passwort generieren: %w", err)
		}
		if err := models.SetInitialPassword(admin.ID, password); err != nil {
			return fmt.Errorf("initial-Passwort konnte nicht gesetzt werden: %w", err)
		}
		setInitialAdminCredentials(defaultUsername, password)
		printInitialCredentials(defaultUsername, password, "Das Initialpasswort wurde noch nicht geändert und daher neu generiert:")
		return nil
	}

	defaultPassword, err := generateInitialPassword()
	if err != nil {
		return fmt.Errorf("konnte kein Initial-Passwort generieren: %w", err)
	}

	user, err := models.CreateUser(defaultUsername, "admin@kleingarten.local", defaultPassword, models.RoleAdmin)
	if err != nil {
		return err
	}
	if err := models.SetMustChangePassword(user.ID, true); err != nil {
		return err
	}
	setInitialAdminCredentials(defaultUsername, defaultPassword)
	printInitialCredentials(defaultUsername, defaultPassword, "Da noch keine Benutzer vorhanden waren, wurde ein Standard-Administrator erstellt:")

	log.Printf("Standard-Administrator erstellt: ID=%d, Username=%s", user.ID, user.Username)
	return nil
}

func printInitialCredentials(username, password, reason string) {
	fmt.Println("\n" + strings.Repeat("=", 80))
	fmt.Println("🔧 STANDARD-ADMINISTRATOR")
	fmt.Println(strings.Repeat("=", 80))
	fmt.Println(reason)
	fmt.Println()
	fmt.Printf("Benutzername: %s\n", username)
	fmt.Printf("Passwort:     %s\n", password)
	fmt.Println()
	fmt.Println("⚠️  WICHTIGE SICHERHEITSHINWEISE:")
	fmt.Println("- Die Zugangsdaten werden bis zur ersten Passwortänderung auch auf der Login-Seite angezeigt")
	fmt.Println("- Nach dem ersten Login muss das Passwort geändert werden")
	fmt.Println("- Erstellen Sie weitere Benutzer nach Bedarf")
	fmt.Println(strings.Repeat("=", 80))
	fmt.Println()
}

// generateInitialPassword erzeugt ein zufälliges, URL-sicheres Passwort.
func generateInitialPassword() (string, error) {
	bytes := make([]byte, 12)
	if _, err := rand.Read(bytes); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(bytes), nil
}
