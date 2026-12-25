package services

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/bl0rb/gartenamt/models"
	"github.com/bl0rb/gartenamt/services/smtptest"
)

func mailSettings(server *smtptest.Server, mode string) *models.OrganizationSettings {
	return &models.OrganizationSettings{SMTPHost: "127.0.0.1", SMTPPort: server.Port, SMTPTLSMode: mode,
		SMTPFromAddr: "kasse@verein.example", SMTPFromName: "KGV Abendruh, e.V."}
}

func testMailService(server *smtptest.Server) *EmailService {
	return &EmailService{DialTimeout: 5 * time.Second, SessionTimeout: 5 * time.Second, RootCAs: server.RootCAs}
}

func warteAufTrennung(t *testing.T, server *smtptest.Server) {
	t.Helper()
	select {
	case <-server.Closed:
	case <-time.After(5 * time.Second):
		t.Error("Verbindung zum Mailserver blieb offen")
	}
}

// leseMail zerlegt eine Nachricht so, wie es ein Mailprogramm tut: Kopf, Text-
// und HTML-Teil, Anhänge nach Dateiname.
func leseMail(t *testing.T, data []byte) (header mail.Header, text, html string, attachments map[string][]byte) {
	t.Helper()
	for i, line := range bytes.Split(data, []byte("\r\n")) {
		if len(line) > 100 { // erlaubt sind 998
			t.Errorf("Zeile %d hat %d Zeichen", i+1, len(line))
		}
		if bytes.ContainsFunc(line, func(r rune) bool { return r > 126 || r == '\n' || r == '\r' }) {
			t.Errorf("Zeile %d ist nicht reines ASCII: %q", i+1, line)
		}
	}
	message, err := mail.ReadMessage(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("Nachricht nicht lesbar: %v", err)
	}
	parts := func(contentType string, body io.Reader) *multipart.Reader {
		_, params, err := mime.ParseMediaType(contentType)
		if err != nil {
			t.Fatalf("Content-Type %q: %v", contentType, err)
		}
		return multipart.NewReader(body, params["boundary"])
	}

	attachments = map[string][]byte{}
	mixed := parts(message.Header.Get("Content-Type"), message.Body)
	for i := 0; ; i++ {
		part, err := mixed.NextRawPart()
		if err == io.EOF {
			return message.Header, text, html, attachments
		}
		if err != nil {
			t.Fatalf("Teil %d: %v", i, err)
		}
		if i > 0 {
			if got := part.Header.Get("Content-Transfer-Encoding"); got != "base64" {
				t.Errorf("Anhang mit Kodierung %q", got)
			}
			content, err := io.ReadAll(base64.NewDecoder(base64.StdEncoding, part))
			if err != nil {
				t.Fatal(err)
			}
			_, params, err := mime.ParseMediaType(part.Header.Get("Content-Disposition"))
			if err != nil {
				t.Fatal(err)
			}
			attachments[params["filename"]] = content
			continue
		}
		alternative := parts(part.Header.Get("Content-Type"), part)
		for _, target := range []*string{&text, &html} {
			body, err := alternative.NextRawPart()
			if err != nil {
				t.Fatalf("Textteil: %v", err)
			}
			if got := body.Header.Get("Content-Transfer-Encoding"); got != "quoted-printable" {
				t.Errorf("Textteil mit Kodierung %q", got)
			}
			content, err := io.ReadAll(quotedprintable.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			*target = strings.ReplaceAll(string(content), "\r\n", "\n")
		}
	}
}

func TestMailIstRueckLesbarAufgebaut(t *testing.T) {
	const (
		betreff = "Verwarnung für Parzelle 12ä: Rückschnitt der Hecke an der Südseite, zweite Aufforderung nach der Begehung"
		absatz  = "Sehr geehrte Damen und Herren, bitte schneiden Sie die Hecke zurück – spätestens bis Ende März. "
	)
	lang := strings.Repeat(absatz, 30) // eine einzige Zeile weit über 998 Oktetten
	pdf := bytes.Repeat([]byte("%PDF\x00\xff"), 500)

	server := smtptest.Start(t, smtptest.Options{})
	err := testMailService(server).SendMail(context.Background(), mailSettings(server, "starttls"), MailRequest{
		To: []string{"erika@example.org"}, Subject: betreff, TextBody: lang + "\n.\nEnde", HTMLBody: "<p>" + lang + "</p>",
		Attachments: []MailAttachment{{Filename: "wasserrechnung_12ä_03_2026.pdf", ContentType: "application/pdf", Data: pdf}},
	})
	if err != nil {
		t.Fatal(err)
	}
	messages := server.Messages()
	if len(messages) != 1 || !messages[0].Encrypted || messages[0].To != "erika@example.org" {
		t.Fatalf("Zustellung: %d Nachrichten, %+v", len(messages), messages[0].To)
	}

	header, text, html, attachments := leseMail(t, messages[0].Data)
	if text != lang+"\n.\nEnde" || html != "<p>"+lang+"</p>" {
		t.Errorf("Inhalt verändert: %q", text)
	}
	if len(attachments) != 1 || !bytes.Equal(attachments["wasserrechnung_12ä_03_2026.pdf"], pdf) {
		t.Errorf("Anhang fehlt oder ist verändert (%d Anhänge)", len(attachments))
	}

	from, err := header.AddressList("From")
	if err != nil || len(from) != 1 || from[0].Name != "KGV Abendruh, e.V." || from[0].Address != "kasse@verein.example" {
		t.Errorf("Absender %q: %v, %v", header.Get("From"), from, err)
	}
	if got, err := new(mime.WordDecoder).DecodeHeader(header.Get("Subject")); err != nil || got != betreff {
		t.Errorf("Betreff = %q, %v", got, err)
	}
	if date, err := header.Date(); err != nil || time.Since(date) > time.Minute {
		t.Errorf("Date = %v, %v", date, err)
	}
	id := header.Get("Message-ID")
	if !regexp.MustCompile(`^<[0-9a-f]{32}@verein\.example>$`).MatchString(id) {
		t.Errorf("Message-ID = %q", id)
	}
	if hostname, _ := os.Hostname(); hostname != "" && bytes.Contains(messages[0].Data, []byte(hostname)) {
		t.Errorf("Nachricht nennt den lokalen Rechnernamen %q", hostname)
	}
}

// Betreff und Absendername sind Eingaben und dürfen keine Kopfzeilen erzeugen.
func TestMailKopfzeilenLassenSichNichtEinschleusen(t *testing.T) {
	server := smtptest.Start(t, smtptest.Options{ImplicitTLS: true})
	settings := mailSettings(server, "tls")
	settings.SMTPFromName = "Verein\r\nBcc: dritte@example.org"
	service := testMailService(server)

	if err := service.SendMail(context.Background(), settings, MailRequest{To: []string{"erika@example.org"}, Subject: "Hallo\r\nBcc: dritte@example.org"}); err != nil {
		t.Fatal(err)
	}
	header, _, _, _ := leseMail(t, server.Messages()[0].Data)
	if header.Get("Bcc") != "" {
		t.Errorf("Kopfzeile eingeschleust: %v", header)
	}

	if err := service.SendMail(context.Background(), settings, MailRequest{To: []string{"erika@example.org\r\nBcc: dritte@example.org"}}); err == nil || len(server.Messages()) != 1 {
		t.Errorf("ungültige Empfängeradresse angenommen (err=%v)", err)
	}
}

func TestSMTPFristGegenStummenServer(t *testing.T) {
	for _, mode := range []string{"tls", "starttls"} {
		t.Run(mode, func(t *testing.T) {
			server := smtptest.Start(t, smtptest.Options{Silent: true})
			service := testMailService(server)
			service.SessionTimeout = 50 * time.Millisecond

			result := make(chan error, 1)
			go func() {
				result <- service.SendMail(context.Background(), mailSettings(server, mode), MailRequest{To: []string{"erika@example.org"}})
			}()
			select {
			case err := <-result:
				if !errors.Is(err, os.ErrDeadlineExceeded) || !strings.Contains(err.Error(), "Verbindung zum Mailserver") {
					t.Errorf("Fehler = %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("Versand hängt ohne Frist")
			}
			warteAufTrennung(t, server)
		})
	}
}

func TestSMTPVerbindungWirdBeiFehlernGeschlossen(t *testing.T) {
	for name, c := range map[string]struct {
		opts    smtptest.Options
		mode    string
		trusted bool
		want    string
	}{
		"Zertifikat unbekannt, TLS":      {smtptest.Options{ImplicitTLS: true}, "tls", false, "certificate"},
		"Zertifikat unbekannt, STARTTLS": {smtptest.Options{}, "starttls", false, "certificate"},
		"Empfänger abgelehnt":            {smtptest.Options{Reject: "erika@example.org"}, "starttls", true, "Postfach unbekannt"},
		"kein STARTTLS":                  {smtptest.Options{NoStartTLS: true}, "starttls", true, "STARTTLS"},
		"unbekannter Altwert":            {smtptest.Options{NoStartTLS: true}, "none", true, "STARTTLS"},
	} {
		t.Run(name, func(t *testing.T) {
			server := smtptest.Start(t, c.opts)
			service := testMailService(server)
			if !c.trusted {
				service.RootCAs = nil
			}
			err := service.SendMail(context.Background(), mailSettings(server, c.mode), MailRequest{To: []string{"erika@example.org"}, Subject: "geheim"})
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("Fehler = %v, erwartet %q", err, c.want)
			}
			if n := len(server.Messages()); n != 0 {
				t.Errorf("%d Nachrichten übertragen", n)
			}
			warteAufTrennung(t, server)
		})
	}
}

// Nach der Annahme gilt die Mail als gesendet, egal wie QUIT ausgeht.
func TestMailGiltNachAnnahmeAlsGesendet(t *testing.T) {
	server := smtptest.Start(t, smtptest.Options{DropOnQuit: true})
	if err := testMailService(server).SendMail(context.Background(), mailSettings(server, "starttls"), MailRequest{To: []string{"erika@example.org"}}); err != nil {
		t.Errorf("angenommene Mail als Fehler gemeldet: %v", err)
	}
	if len(server.Messages()) != 1 {
		t.Error("Mail nicht angekommen")
	}

	// Bleibt schon die Annahme unbestätigt, ist der Ausgang offen.
	server = smtptest.Start(t, smtptest.Options{DropAfterData: true})
	err := testMailService(server).SendMail(context.Background(), mailSettings(server, "starttls"), MailRequest{To: []string{"erika@example.org"}})
	if !errors.Is(err, ErrVersandUnbestaetigt) {
		t.Errorf("Fehler = %v, erwartet ErrVersandUnbestaetigt", err)
	}
}
