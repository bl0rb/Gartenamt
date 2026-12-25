package main

import (
	"context"
	"database/sql"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/bl0rb/gartenamt/middleware"
	"github.com/bl0rb/gartenamt/models"
	"github.com/bl0rb/gartenamt/services"
)

func startDaten(t *testing.T, dbPath string) {
	t.Helper()
	db, err := models.InitDB(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := services.CreateDefaultAdmin(); err != nil {
		t.Fatal(err)
	}
}

func adminHash(t *testing.T, dbPath string) string {
	t.Helper()
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var hash string
	if err := db.QueryRow(`SELECT password_hash FROM users WHERE username = 'admin'`).Scan(&hash); err != nil {
		t.Fatal(err)
	}
	return hash
}

// Ein zweiter Start vor der ersten Anmeldung darf das Initialpasswort nicht
// ändern, das die laufende Instanz anzeigt.
func TestZweiterStartLaesstInitialpasswortUnveraendert(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "test.db")
	erste, err := listenThenInit("127.0.0.1:0", func() { startDaten(t, dbPath) })
	if err != nil {
		t.Fatal(err)
	}
	defer erste.Close()
	vorher := adminHash(t, dbPath)

	zweite, err := listenThenInit(erste.Addr().String(), func() { startDaten(t, dbPath) })
	if err == nil {
		zweite.Close()
		t.Fatal("zweiter Start hat den belegten Port erhalten")
	}
	if adminHash(t, dbPath) != vorher {
		t.Error("zweiter Start hat das Initialpasswort geändert")
	}
}

// Beim Beenden muss eine laufende Anfrage fertig werden, bevor der Prozess endet.
func TestServerWartetAufLaufendeAnfragen(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	laeuft, weiter, herunterfahren := make(chan struct{}), make(chan struct{}), make(chan struct{})
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(laeuft)
		<-weiter
		io.WriteString(w, "fertig")
	})}
	server.RegisterOnShutdown(func() { close(herunterfahren) })

	antwort := make(chan string, 1)
	go func() {
		resp, err := http.Get("http://" + listener.Addr().String())
		if err != nil {
			antwort <- err.Error()
			return
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		antwort <- string(body)
	}()

	serveEnde, ende := make(chan struct{}), make(chan error, 1)
	sigChan := make(chan os.Signal, 1)
	go func() {
		ende <- serveUntilSignal(server, sigChan, func() error {
			defer close(serveEnde)
			return server.Serve(listener)
		})
	}()

	<-laeuft
	sigChan <- syscall.SIGTERM
	<-herunterfahren
	<-serveEnde
	select {
	case err := <-ende:
		t.Errorf("beendet, während eine Anfrage läuft: %v", err)
		close(weiter)
	default:
		close(weiter)
		if err := <-ende; err != nil {
			t.Errorf("geordnetes Ende meldet einen Fehler: %v", err)
		}
	}
	if got := <-antwort; got != "fertig" {
		t.Errorf("laufende Anfrage abgebrochen: %q", got)
	}
}

// Im Desktop-Modus zählt nur localhost, im Server-Modus jeder Name.
func TestHostPruefungNurImDesktopModus(t *testing.T) {
	router := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "Seite") })
	for host, desktopErlaubt := range map[string]bool{
		"localhost:8080": true, "LOCALHOST:8080": true, "127.0.0.1:8080": true, "[::1]:8080": true, "localhost": true, "[::1]": true,
		"angreifer.tld:8080": false, "localhost.angreifer.tld": false, "192.168.1.10:8080": false, "": false,
	} {
		for _, desktop := range []bool{true, false} {
			req := httptest.NewRequest(http.MethodGet, "/login", nil)
			req.Host = host
			rec := httptest.NewRecorder()
			wrapRouter(router, desktop).ServeHTTP(rec, req)

			erlaubt := rec.Code == http.StatusOK && strings.Contains(rec.Body.String(), "Seite")
			if want := desktopErlaubt || !desktop; erlaubt != want {
				t.Errorf("Host %q, Desktop %v: Status %d, erlaubt = %v, erwartet %v", host, desktop, rec.Code, erlaubt, want)
			}
			if rec.Header().Get("X-Frame-Options") != "DENY" {
				t.Errorf("Host %q, Desktop %v: Schutz-Header fehlen", host, desktop)
			}
		}
	}
}

// Während eines Restores erreicht keine Anfrage den Router.
func TestRestoreSperrtDieAnwendung(t *testing.T) {
	handler := wrapRouter(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "Seite") }), false)
	status := func() int {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/dashboard", nil))
		return rec.Code
	}
	if err := middleware.RunExclusive(context.Background(), time.Second, func() error {
		if got := status(); got != http.StatusServiceUnavailable {
			t.Errorf("während des Restores: Status %d", got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := status(); got != http.StatusOK {
		t.Errorf("nach dem Restore: Status %d", got)
	}
}
