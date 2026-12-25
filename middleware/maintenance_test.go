package middleware

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Der exklusive Vorgang wartet auf andere Anfragen, aber nicht auf die, die ihn
// auslöst. Ein zweiter wird sofort abgewiesen.
func TestRunExclusive(t *testing.T) {
	laeuft, weiter := make(chan struct{}), make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("/langsam", func(w http.ResponseWriter, r *http.Request) {
		close(laeuft)
		<-weiter
	})
	gestartet, zweiter := false, error(nil)
	var ergebnis error
	mux.HandleFunc("/exklusiv", func(w http.ResponseWriter, r *http.Request) {
		wartezeit := time.Minute
		if r.URL.RawQuery == "kurz" {
			wartezeit = time.Millisecond
		}
		ergebnis = RunExclusive(r.Context(), wartezeit, func() error {
			gestartet = true
			zweiter = RunExclusive(context.Background(), wartezeit, func() error { return nil })
			return nil
		})
	})
	handler := MaintenanceGate(mux)
	get := func(pfad string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, pfad, nil)
		req.Header.Set("Accept", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	ende := make(chan struct{})
	go func() { get("/langsam"); close(ende) }()
	<-laeuft
	if get("/exklusiv?kurz"); !errors.Is(ergebnis, ErrRequestsRunning) || gestartet {
		t.Errorf("Ergebnis %v, gestartet %v", ergebnis, gestartet)
	}

	fertig := make(chan struct{})
	go func() { get("/exklusiv"); close(fertig) }()
	for {
		rec := get("/andere")
		if rec.Code == http.StatusServiceUnavailable {
			if !strings.Contains(rec.Body.String(), `"error"`) {
				t.Errorf("Antwort für Skripte: %s", rec.Body)
			}
			break
		}
	}
	close(weiter)
	<-ende
	<-fertig
	if ergebnis != nil || !gestartet || !errors.Is(zweiter, ErrMaintenanceRunning) {
		t.Errorf("Ergebnis %v, gestartet %v, zweiter %v", ergebnis, gestartet, zweiter)
	}
	if rec := get("/andere"); rec.Code != http.StatusNotFound {
		t.Errorf("nach dem Vorgang: Status %d", rec.Code)
	}

	// Ein Absturz des Vorgangs darf die Anwendung nicht gesperrt lassen.
	func() {
		defer func() { recover() }()
		RunExclusive(context.Background(), time.Minute, func() error { panic("Test") })
	}()
	if rec := get("/andere"); rec.Code != http.StatusNotFound {
		t.Errorf("nach einem Absturz: Status %d", rec.Code)
	}
}

// Ein Backup von 192 MiB Datenbank muss durchpassen, ohne dass die Grenze für
// gewöhnliche Formulare steigt.
func TestUploadGrenzeReichtFuerGrosseBackups(t *testing.T) {
	status := func(pfad string, laenge int64) int {
		req := httptest.NewRequest(http.MethodPost, pfad, nil)
		req.ContentLength = laenge
		rec := httptest.NewRecorder()
		LimitRequestBody(okHandler()).ServeHTTP(rec, req)
		return rec.Code
	}
	const mib = 1 << 20
	if got := status("/admin/backup", 255*mib); got != http.StatusOK {
		t.Errorf("255 MiB auf der Backup-Seite: Status %d", got)
	}
	if got := status("/admin/backup", 257*mib); got != http.StatusRequestEntityTooLarge {
		t.Errorf("257 MiB auf der Backup-Seite: Status %d", got)
	}
	if got := status("/parzellen/neu", 5*mib); got != http.StatusRequestEntityTooLarge {
		t.Errorf("5 MiB auf anderer Seite: Status %d", got)
	}
}
