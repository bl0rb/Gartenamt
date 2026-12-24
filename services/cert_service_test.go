package services

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// newTestCertManager liefert einen CertManager mit eigenem Verzeichnis, so wie
// ihn main.go über HOME bekommt.
func newTestCertManager(t *testing.T, extraHosts string) *CertManager {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("TLS_EXTRA_HOSTS", extraHosts)
	return NewCertManager()
}

// writeTestPair legt ein passendes Schlüsselpaar für localhost mit frei
// wählbarem Ablauf ab.
func writeTestPair(t *testing.T, cm *CertManager, notAfter time.Time, dnsNames ...string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: "localhost"},
		NotBefore:    time.Now().AddDate(0, -7, 0),
		NotAfter:     notAfter,
		DNSNames:     append([]string{"localhost"}, dnsNames...),
	}
	certDER, err := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cm.CertDir, 0700); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, cm.CertFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER}))
	writeTestFile(t, cm.KeyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}))
}

func writeTestFile(t *testing.T, path string, content []byte) {
	t.Helper()
	if err := os.WriteFile(path, content, 0600); err != nil {
		t.Fatal(err)
	}
}

func readTestFile(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}

// startLikeMain durchläuft dieselben Aufrufe wie main.go und liefert die
// Adresse eines echten HTTPS-Servers mit dieser Konfiguration.
func startLikeMain(t *testing.T, cm *CertManager) string {
	t.Helper()
	if err := cm.EnsureCertificate(); err != nil {
		t.Fatalf("EnsureCertificate: %v", err)
	}
	return serveTLS(t, cm)
}

func serveTLS(t *testing.T, cm *CertManager) string {
	t.Helper()
	tlsConfig, err := cm.GetTLSConfig()
	if err != nil {
		t.Fatalf("GetTLSConfig: %v", err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{
		Handler:   http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}),
		TLSConfig: tlsConfig,
		ErrorLog:  log.New(io.Discard, "", 0),
	}
	go server.ServeTLS(listener, "", "")
	t.Cleanup(func() { server.Close() })
	return listener.Addr().String()
}

// servedCertificate holt das Zertifikat, das ein Client tatsächlich bekommt.
func servedCertificate(t *testing.T, addr string) *x509.Certificate {
	t.Helper()
	conn, err := tls.Dial("tcp", addr, &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		t.Fatalf("TLS-Verbindung: %v", err)
	}
	defer conn.Close()
	return conn.ConnectionState().PeerCertificates[0]
}

func TestZertifikatDecktExtraHostsAb(t *testing.T) {
	cm := newTestCertManager(t, "nas.local, 192.168.1.10,fd00::10")
	cert := servedCertificate(t, startLikeMain(t, cm))

	for _, host := range []string{"localhost", "127.0.0.1", "::1", "nas.local", "192.168.1.10", "fd00::10"} {
		if err := cert.VerifyHostname(host); err != nil {
			t.Errorf("Zertifikat gilt nicht für %s: %v", host, err)
		}
	}
}

func TestZertifikatWirdBeiNeuenExtraHostsNeuAusgestellt(t *testing.T) {
	cm := newTestCertManager(t, "")
	if err := cm.EnsureCertificate(); err != nil {
		t.Fatal(err)
	}
	first := readTestFile(t, cm.CertFile)

	// Unveränderte Konfiguration: Zertifikat bleibt, sonst käme bei jedem
	// Neustart eine neue Browser-Warnung.
	if err := cm.EnsureCertificate(); err != nil {
		t.Fatal(err)
	}
	if readTestFile(t, cm.CertFile) != first {
		t.Fatal("Zertifikat wurde ohne Anlass neu ausgestellt")
	}

	t.Setenv("TLS_EXTRA_HOSTS", "nas.local,192.168.1.10")
	cert := servedCertificate(t, startLikeMain(t, NewCertManager()))
	for _, host := range []string{"nas.local", "192.168.1.10"} {
		if err := cert.VerifyHostname(host); err != nil {
			t.Errorf("Zertifikat nicht neu ausgestellt: %v", err)
		}
	}
}

// Im Container ist der Rechnername die Container-ID und wechselt bei jedem
// Neuerstellen. Ein persistiertes Zertifikat muss das überstehen.
func TestZertifikatBleibtBeiAnderemRechnernamen(t *testing.T) {
	cm := newTestCertManager(t, "")
	writeTestPair(t, cm, time.Now().AddDate(0, 3, 0), "alte-container-id")
	before := readTestFile(t, cm.CertFile)
	if err := cm.EnsureCertificate(); err != nil {
		t.Fatal(err)
	}
	if readTestFile(t, cm.CertFile) != before {
		t.Error("Zertifikat wurde nur wegen eines anderen Rechnernamens neu ausgestellt")
	}
}

func TestUngueltigeExtraHostsBlockierenDenStartNicht(t *testing.T) {
	cm := newTestCertManager(t, "gärten.local,https://nas.local:8080,a..b,*.nas.local,nas.local")
	cert := servedCertificate(t, startLikeMain(t, cm))
	if err := cert.VerifyHostname("nas.local"); err != nil {
		t.Error(err)
	}
	before := readTestFile(t, cm.CertFile)
	if err := cm.EnsureCertificate(); err != nil {
		t.Fatal(err)
	}
	if readTestFile(t, cm.CertFile) != before {
		t.Error("Übersprungene Einträge führen bei jedem Start zu einem neuen Zertifikat")
	}
}

func TestDefektesSchluesselpaarWirdNeuErzeugt(t *testing.T) {
	cases := map[string]func(t *testing.T, cm *CertManager){
		"Schlüssel leer": func(t *testing.T, cm *CertManager) {
			writeTestFile(t, cm.KeyFile, nil)
		},
		"Schlüssel abgeschnitten": func(t *testing.T, cm *CertManager) {
			writeTestFile(t, cm.KeyFile, []byte(readTestFile(t, cm.KeyFile)[:200]))
		},
		"Schlüssel gehört zu anderem Zertifikat": func(t *testing.T, cm *CertManager) {
			certPEM := readTestFile(t, cm.CertFile)
			writeTestPair(t, cm, time.Now().AddDate(0, 3, 0))
			writeTestFile(t, cm.CertFile, []byte(certPEM))
		},
		"Zertifikat abgeschnitten": func(t *testing.T, cm *CertManager) {
			writeTestFile(t, cm.CertFile, []byte(readTestFile(t, cm.CertFile)[:200]))
		},
	}
	for name, damage := range cases {
		t.Run(name, func(t *testing.T) {
			cm := newTestCertManager(t, "")
			if err := cm.EnsureCertificate(); err != nil {
				t.Fatal(err)
			}
			damage(t, cm)
			servedCertificate(t, startLikeMain(t, NewCertManager()))
		})
	}
}

// Schlägt die Neuausstellung fehl, darf kein halbes Paar zurückbleiben: das
// noch gültige alte Paar läuft weiter.
func TestFehlgeschlagenesSchreibenLaesstAltesPaarIntakt(t *testing.T) {
	cm := newTestCertManager(t, "")
	writeTestPair(t, cm, time.Now().Add(2*time.Hour))
	// Der Schlüssel lässt sich nicht schreiben, weder direkt noch über eine
	// temporäre Datei; das Zertifikat schon.
	if err := os.Chmod(cm.KeyFile, 0400); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(cm.KeyFile+".tmp", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cm.KeyFile+".tmp", "x"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	before := readTestFile(t, cm.CertFile)

	servedCertificate(t, startLikeMain(t, cm))
	if readTestFile(t, cm.CertFile) != before {
		t.Error("Zertifikat wurde ersetzt, obwohl der Schlüssel nicht geschrieben werden konnte")
	}
}

func TestPrivaterSchluesselNurFuerEigentuemerLesbar(t *testing.T) {
	cm := newTestCertManager(t, "")
	if err := cm.EnsureCertificate(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(cm.KeyFile)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Errorf("Schlüsseldatei hat Modus %o, erwartet 600", info.Mode().Perm())
	}
	entries, err := os.ReadDir(cm.CertDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Errorf("Zertifikatsverzeichnis enthält %d Dateien, erwartet nur Zertifikat und Schlüssel", len(entries))
	}
}

// Der Server läuft auf einem NAS länger als die Laufzeit des Zertifikats. Wird
// es fällig, muss der laufende Server ohne Neustart ein neues ausliefern.
func TestLaufenderServerErneuertFaelligesZertifikat(t *testing.T) {
	cm := newTestCertManager(t, "nas.local")
	writeTestPair(t, cm, time.Now().Add(time.Hour), "nas.local")
	addr := serveTLS(t, cm)

	served := servedCertificate(t, addr)
	if time.Until(served.NotAfter) < 30*24*time.Hour {
		t.Fatalf("Server liefert weiter das ablaufende Zertifikat (gültig bis %s)", served.NotAfter)
	}
	if again := servedCertificate(t, addr); !again.Equal(served) {
		t.Error("Zertifikat wird bei jeder Verbindung neu ausgestellt")
	}
	if stored, err := tls.LoadX509KeyPair(cm.CertFile, cm.KeyFile); err != nil {
		t.Errorf("gespeichertes Paar unbrauchbar: %v", err)
	} else if !stored.Leaf.Equal(served) {
		t.Error("erneuertes Zertifikat wurde nicht gespeichert")
	}
}

// Lässt sich das neue Paar nicht speichern, bleibt der Server erreichbar.
func TestLaufenderServerBleibtBeiFehlgeschlagenerErneuerungErreichbar(t *testing.T) {
	cm := newTestCertManager(t, "")
	writeTestPair(t, cm, time.Now().Add(time.Hour))
	addr := serveTLS(t, cm)
	if err := os.RemoveAll(cm.CertDir); err != nil {
		t.Fatal(err)
	}
	if served := servedCertificate(t, addr); time.Until(served.NotAfter) > time.Hour {
		t.Error("erwartet wurde das bisherige Zertifikat")
	}
}
