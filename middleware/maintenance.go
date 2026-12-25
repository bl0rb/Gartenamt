package middleware

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"
)

var (
	// ErrMaintenanceRunning meldet, dass bereits ein exklusiver Vorgang läuft.
	ErrMaintenanceRunning = errors.New("Es läuft bereits eine Wiederherstellung.")
	// ErrRequestsRunning meldet, dass andere Anfragen nicht rechtzeitig fertig wurden.
	ErrRequestsRunning = errors.New("Andere Vorgänge (zum Beispiel ein Mailversand oder ein Upload) sind noch nicht abgeschlossen. Bitte versuchen Sie es später erneut.")
)

type gateContextKey struct{}

// gate zählt die laufenden Anfragen. Ist es geschlossen, kommt keine neue mehr
// hinzu. Der Mutex ordnet zugleich die Speicherzugriffe: Was während der Sperre
// ausgetauscht wird (models.DB), sehen alle späteren Anfragen vollständig.
var gate struct {
	mu      sync.Mutex
	running int
	closed  bool
	drained chan struct{} // nur bei geschlossenem Tor gesetzt, schließt bei running == 0
}

func leaveGate() {
	gate.mu.Lock()
	defer gate.mu.Unlock()
	gate.running--
	if gate.closed && gate.running == 0 {
		close(gate.drained)
	}
}

// MaintenanceGate beantwortet Anfragen mit 503, solange RunExclusive die
// Anwendung für sich beansprucht. Statische Dateien brauchen keine Datenbank
// und bleiben erreichbar.
func MaintenanceGate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/static/") {
			next.ServeHTTP(w, r)
			return
		}

		gate.mu.Lock()
		if gate.closed {
			gate.mu.Unlock()
			w.Header().Set("Retry-After", "30")
			unavailable(w, r, "Die Datenbank wird gerade wiederhergestellt. Bitte versuchen Sie es in einer Minute noch einmal.")
			return
		}
		gate.running++
		gate.mu.Unlock()
		defer leaveGate()

		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), gateContextKey{}, true)))
	})
}

// RunExclusive führt task aus, während keine andere Anfrage bearbeitet wird.
// Neue Anfragen werden sofort abgewiesen, laufende höchstens maxWait lang
// abgewartet. Werden sie nicht fertig, läuft task nicht und die Anwendung
// arbeitet normal weiter. ctx ist der Context der aufrufenden Anfrage, die sich
// so nicht selbst abwartet.
func RunExclusive(ctx context.Context, maxWait time.Duration, task func() error) error {
	own := 0
	if ctx.Value(gateContextKey{}) != nil {
		own = 1
	}

	gate.mu.Lock()
	if gate.closed {
		gate.mu.Unlock()
		return ErrMaintenanceRunning
	}
	drained := make(chan struct{})
	gate.closed, gate.drained = true, drained
	gate.running -= own
	if gate.running == 0 {
		close(drained)
	}
	gate.mu.Unlock()

	defer func() {
		gate.mu.Lock()
		gate.closed, gate.drained = false, nil
		gate.running += own
		gate.mu.Unlock()
	}()

	timeout := time.NewTimer(maxWait)
	defer timeout.Stop()
	select {
	case <-drained:
		return task()
	case <-timeout.C:
		return ErrRequestsRunning
	case <-ctx.Done():
		return ctx.Err()
	}
}
