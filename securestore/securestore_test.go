package securestore

import (
	"bytes"
	"encoding/base64"
	"log"
	"os"
	"strings"
	"sync"
	"testing"
)

// neuStarten verwirft den geladenen Schlüssel wie ein Programmstart in dir.
func neuStarten(t *testing.T, dir string) *bytes.Buffer {
	t.Helper()
	t.Setenv("APP_SECRET_KEY", "")
	t.Setenv("APP_SECRET_KEY_FILE", "")
	t.Chdir(dir)
	keyOnce, keyData, keyErr, keySrc = sync.Once{}, nil, nil, ""
	var ausgabe bytes.Buffer
	log.SetOutput(&ausgabe)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	if _, err := loadKey(); err != nil {
		t.Fatal(err)
	}
	return &ausgabe
}

func TestVerschluesselungUndSchluesselwechsel(t *testing.T) {
	dir := t.TempDir()
	if ausgabe := neuStarten(t, dir); !strings.Contains(ausgabe.String(), "neuer Schlüssel") {
		t.Error("neuer Schlüssel entsteht ohne Hinweis im Log")
	}
	if info, err := os.Stat(".app_secret"); err != nil || info.Mode().Perm() != 0600 {
		t.Errorf("Schlüsseldatei: %v", err)
	}

	klartext := []byte("Pächterdaten")
	verschluesseln := func() []byte {
		buf := make([]byte, NonceSize+len(klartext), NonceSize+len(klartext)+16)
		copy(buf[NonceSize:], klartext)
		payload, err := EncryptInPlace(buf)
		if err != nil {
			t.Fatal(err)
		}
		if &payload[0] != &buf[0] {
			t.Error("Verschlüsseln hat eine zweite Kopie angelegt")
		}
		return payload
	}
	payload, zweites := verschluesseln(), verschluesseln()
	if bytes.Contains(payload, klartext) || bytes.Equal(payload, zweites) {
		t.Error("Chiffretext enthält Klartext oder wiederholt sich")
	}
	text, err := EncryptString("Passwort")
	if err != nil {
		t.Fatal(err)
	}

	// Nach einem Neustart mit derselben Datei bleibt alles lesbar, ohne Hinweis.
	if ausgabe := neuStarten(t, dir); ausgabe.Len() != 0 {
		t.Errorf("Hinweis trotz vorhandenem Schlüssel: %s", ausgabe)
	}
	if got, err := DecryptString(text); err != nil || got != "Passwort" {
		t.Errorf("DecryptString = %q, %v", got, err)
	}
	if got, err := DecryptBytes(bytes.Clone(payload)); err != nil || !bytes.Equal(got, klartext) {
		t.Errorf("DecryptBytes = %q, %v", got, err)
	}
	veraendert := bytes.Clone(payload)
	veraendert[len(veraendert)-1] ^= 1
	for name, daten := range map[string][]byte{"verändert": veraendert, "zu kurz": payload[:5], "leer": nil} {
		if _, err := DecryptBytes(daten); err == nil {
			t.Errorf("%s: ohne Fehler entschlüsselt", name)
		}
	}

	fingerprint, _ := KeyFingerprint()
	neuStarten(t, t.TempDir())
	if anderer, _ := KeyFingerprint(); anderer == fingerprint {
		t.Error("anderer Schlüssel mit demselben Fingerprint")
	}
	if _, err := DecryptBytes(bytes.Clone(payload)); err == nil {
		t.Error("mit fremdem Schlüssel entschlüsselt")
	}
}

func TestSchluesselAusDerUmgebung(t *testing.T) {
	neuStarten(t, t.TempDir())
	schluessel := bytes.Repeat([]byte{9}, 32)
	t.Setenv("APP_SECRET_KEY", base64.StdEncoding.EncodeToString(schluessel))
	keyOnce = sync.Once{}
	if got, err := loadKey(); err != nil || !bytes.Equal(got, schluessel) {
		t.Errorf("Schlüssel = %x, %v", got, err)
	}
	t.Setenv("APP_SECRET_KEY", "zu kurz")
	keyOnce = sync.Once{}
	if _, err := loadKey(); err == nil {
		t.Error("ungültiger Schlüssel angenommen")
	}
}
