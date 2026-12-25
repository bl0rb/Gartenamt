package services

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"log"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	// certRenewBefore: so lange vor Ablauf wird ein neues Zertifikat ausgestellt.
	certRenewBefore = 24 * time.Hour
	// certRetryInterval: Abstand zwischen zwei Versuchen, wenn die Erneuerung
	// im laufenden Betrieb fehlschlägt.
	certRetryInterval = time.Hour
)

// CertManager handles self-signed certificate generation and validation
type CertManager struct {
	CertDir  string
	CertFile string
	KeyFile  string

	// Zertifikat des laufenden Servers, siehe currentCertificate.
	mu        sync.Mutex
	current   *tls.Certificate
	nextRenew time.Time
}

// NewCertManager creates a new certificate manager
func NewCertManager() *CertManager {
	certDir := filepath.Join(os.Getenv("HOME"), ".gartenamt", "certs")
	return &CertManager{
		CertDir:  certDir,
		CertFile: filepath.Join(certDir, "server.crt"),
		KeyFile:  filepath.Join(certDir, "server.key"),
	}
}

// EnsureCertificate checks if a valid certificate exists, creates one if needed
func (cm *CertManager) EnsureCertificate() error {
	// Create cert directory if it doesn't exist
	if err := os.MkdirAll(cm.CertDir, 0700); err != nil {
		return fmt.Errorf("failed to create certificate directory: %w", err)
	}

	// Check if certificates exist and are valid
	if cm.isCertificateValid() {
		log.Println("✅ Gültiges Zertifikat gefunden")
		return nil
	}

	log.Println("🔐 Erstelle neues selbstsigniertes Zertifikat...")
	if err := cm.generateSelfSignedCert(); err != nil {
		// Ein noch gültiges Paar weiterverwenden, statt den Start zu blockieren.
		if cert, loadErr := tls.LoadX509KeyPair(cm.CertFile, cm.KeyFile); loadErr == nil && time.Now().Before(cert.Leaf.NotAfter) {
			log.Printf("⚠️  Neues Zertifikat nicht möglich, bisheriges bleibt in Betrieb: %v", err)
			return nil
		}
		return err
	}
	return nil
}

// isCertificateValid checks if the key pair is usable, not about to expire and
// covers all configured hosts
func (cm *CertManager) isCertificateValid() bool {
	cert, err := tls.LoadX509KeyPair(cm.CertFile, cm.KeyFile)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Printf("⚠️  Vorhandenes Zertifikat ist nicht verwendbar: %v", err)
		}
		return false
	}

	if certificateDue(cert.Leaf) {
		log.Printf("⚠️  Zertifikat läuft bald ab: %s", cert.Leaf.NotAfter)
		return false
	}

	// Der Rechnername zählt hier bewusst nicht: Im Container ist er die
	// Container-ID, jedes Neuerstellen ergäbe sonst ein neues Zertifikat und
	// damit eine neue Browser-Warnung.
	dnsNames, ips := configuredCertHosts()
	for _, ip := range ips {
		dnsNames = append(dnsNames, ip.String())
	}
	for _, host := range dnsNames {
		if err := cert.Leaf.VerifyHostname(host); err != nil {
			log.Printf("⚠️  Zertifikat gilt nicht für %s", host)
			return false
		}
	}

	return true
}

// certificateDue meldet, ob das Zertifikat abgelaufen ist oder bald abläuft.
func certificateDue(leaf *x509.Certificate) bool {
	return time.Now().Add(certRenewBefore).After(leaf.NotAfter)
}

// generateSelfSignedCert creates a new self-signed certificate valid for 6 months
func (cm *CertManager) generateSelfSignedCert() error {
	// Generate RSA private key
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return fmt.Errorf("failed to generate private key: %w", err)
	}

	dnsNames, ips := configuredCertHosts()
	ips = append(ips, net.ParseIP("127.0.0.1"), net.ParseIP("::1"))
	if hostname, err := os.Hostname(); err == nil && certDNSName.MatchString(hostname) {
		dnsNames = append(dnsNames, hostname)
	}

	// Create certificate template
	serialNumber, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return fmt.Errorf("failed to generate serial number: %w", err)
	}

	notBefore := time.Now()
	notAfter := notBefore.AddDate(0, 6, 0) // Valid for 6 months

	template := x509.Certificate{
		SerialNumber: serialNumber,
		Subject: pkix.Name{
			Organization: []string{"Gartenamt"},
			CommonName:   "localhost",
		},
		NotBefore: notBefore,
		NotAfter:  notAfter,

		KeyUsage:              x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,

		DNSNames:    dnsNames,
		IPAddresses: ips,
	}

	// Create certificate
	derBytes, err := x509.CreateCertificate(rand.Reader, &template, &template, &privateKey.PublicKey, privateKey)
	if err != nil {
		return fmt.Errorf("failed to create certificate: %w", err)
	}

	privBytes, err := x509.MarshalPKCS8PrivateKey(privateKey)
	if err != nil {
		return fmt.Errorf("failed to marshal private key: %w", err)
	}

	// Erst beide Dateien vollständig schreiben, dann umbenennen: Ein Abbruch
	// (volle Platte, Stromausfall) lässt das bisherige Paar unberührt. Trifft er
	// genau zwischen die beiden Umbenennungen, passt das Paar nicht zusammen und
	// wird beim nächsten Start neu erzeugt.
	keyTmp, certTmp := cm.KeyFile+".tmp", cm.CertFile+".tmp"
	defer os.Remove(keyTmp)
	defer os.Remove(certTmp)
	if err := writePEMFile(keyTmp, "PRIVATE KEY", privBytes, 0600); err != nil {
		return fmt.Errorf("failed to write private key: %w", err)
	}
	if err := writePEMFile(certTmp, "CERTIFICATE", derBytes, 0644); err != nil {
		return fmt.Errorf("failed to write certificate: %w", err)
	}
	if err := os.Rename(keyTmp, cm.KeyFile); err != nil {
		return fmt.Errorf("failed to replace private key: %w", err)
	}
	if err := os.Rename(certTmp, cm.CertFile); err != nil {
		return fmt.Errorf("failed to replace certificate: %w", err)
	}

	log.Printf("✅ Zertifikat erstellt: %s", cm.CertFile)
	log.Printf("   Gültig bis: %s", notAfter.Format("02.01.2006 15:04:05"))

	return nil
}

// writePEMFile schreibt einen PEM-Block und stellt sicher, dass er wirklich auf
// der Platte liegt.
func writePEMFile(path, blockType string, der []byte, perm os.FileMode) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	err = pem.Encode(file, &pem.Block{Type: blockType, Bytes: der})
	if err == nil {
		err = file.Sync()
	}
	return errors.Join(err, file.Close())
}

// certDNSName beschreibt, was als DNS-Name ins Zertifikat darf. Andere Einträge
// (Umlaute, URL statt Hostname) ließen das Ausstellen scheitern.
var certDNSName = regexp.MustCompile(`^(\*\.)?([A-Za-z0-9_-]+\.)*[A-Za-z0-9_-]+$`)

// configuredCertHosts liefert die Namen und Adressen, für die das Zertifikat
// gelten muss: localhost sowie die Einträge aus TLS_EXTRA_HOSTS (kommagetrennt),
// damit LAN-Zugriffe keinen Hostname-Mismatch erzeugen. IP-Adressen gehören
// getrennt ins Zertifikat, Browser akzeptieren sie nicht als DNS-Namen.
func configuredCertHosts() (dnsNames []string, ips []net.IP) {
	dnsNames = []string{"localhost"}

	for _, extra := range strings.Split(os.Getenv("TLS_EXTRA_HOSTS"), ",") {
		extra = strings.TrimSpace(extra)
		if extra == "" {
			continue
		}
		if ip := net.ParseIP(extra); ip != nil {
			ips = append(ips, ip)
		} else if certDNSName.MatchString(extra) {
			dnsNames = append(dnsNames, extra)
		} else {
			log.Printf("⚠️  TLS_EXTRA_HOSTS: %q ist weder Hostname noch IP-Adresse und wird ignoriert", extra)
		}
	}

	return dnsNames, ips
}

// GetTLSConfig returns the TLS configuration for the server
func (cm *CertManager) GetTLSConfig() (*tls.Config, error) {
	cert, err := tls.LoadX509KeyPair(cm.CertFile, cm.KeyFile)
	if err != nil {
		return nil, fmt.Errorf("failed to load certificates: %w", err)
	}

	cm.mu.Lock()
	cm.current = &cert
	cm.mu.Unlock()

	return &tls.Config{
		GetCertificate: cm.currentCertificate,
	}, nil
}

// currentCertificate liefert das Zertifikat für eine neue Verbindung und
// erneuert es im laufenden Betrieb rechtzeitig vor Ablauf - ein NAS-Container
// läuft länger ohne Neustart, als das Zertifikat gültig ist.
func (cm *CertManager) currentCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	cm.mu.Lock()
	defer cm.mu.Unlock()

	if !certificateDue(cm.current.Leaf) || time.Now().Before(cm.nextRenew) {
		return cm.current, nil
	}

	log.Printf("🔐 Zertifikat läuft ab (%s), wird erneuert...", cm.current.Leaf.NotAfter)
	err := cm.generateSelfSignedCert()
	if err == nil {
		var cert tls.Certificate
		if cert, err = tls.LoadX509KeyPair(cm.CertFile, cm.KeyFile); err == nil {
			cm.current = &cert
			return cm.current, nil
		}
	}

	log.Printf("⚠️  Zertifikat konnte nicht erneuert werden: %v", err)
	cm.nextRenew = time.Now().Add(certRetryInterval)
	return cm.current, nil
}
