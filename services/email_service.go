package services

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"strconv"
	"strings"
	"time"

	"github.com/bl0rb/gartenamt/models"
)

type MailAttachment struct {
	Filename    string
	ContentType string
	Data        []byte
}

type MailRequest struct {
	To          []string
	Subject     string
	HTMLBody    string
	TextBody    string
	Attachments []MailAttachment
}

// EmailService versendet Mails über den in den Einstellungen hinterlegten
// SMTP-Server. Ohne Fristen blockiert ein stummer Server die Anfrage dauerhaft.
type EmailService struct {
	DialTimeout    time.Duration  // Verbindungsaufbau und abschließendes QUIT
	SessionTimeout time.Duration  // gesamte SMTP-Sitzung samt TLS-Handshake
	RootCAs        *x509.CertPool // nil = Zertifizierungsstellen des Systems
}

func NewEmailService() *EmailService {
	return &EmailService{DialTimeout: 10 * time.Second, SessionTimeout: 60 * time.Second}
}

// ErrVersandUnbestaetigt heißt: Die Nachricht ist vollständig übertragen, die
// Bestätigung des Servers fehlt aber. Ob sie zugestellt wird, ist offen.
var ErrVersandUnbestaetigt = errors.New("der Mailserver hat die Annahme nicht bestätigt, die E-Mail kann trotzdem zugestellt worden sein")

// SendMail liefert nil, sobald der Mailserver die Nachricht angenommen hat. ctx
// begrenzt nur den Verbindungsaufbau: Eine begonnene Übertragung läuft bis zu
// ihrer Frist weiter, damit ihr Ergebnis bekannt ist.
func (s *EmailService) SendMail(ctx context.Context, settings *models.OrganizationSettings, request MailRequest) error {
	fromAddress := settings.SMTPFromAddr
	if fromAddress == "" {
		fromAddress = settings.Email
	}
	if fromAddress == "" {
		return fmt.Errorf("keine Absenderadresse konfiguriert")
	}
	if settings.SMTPHost == "" || settings.SMTPPort == 0 {
		return fmt.Errorf("SMTP-Konfiguration unvollständig")
	}

	from, err := mail.ParseAddress(fromAddress)
	if err != nil {
		return fmt.Errorf("Absenderadresse %q ist ungültig: %w", fromAddress, err)
	}
	from.Name = settings.SMTPFromName
	recipients := make([]*mail.Address, 0, len(request.To))
	for _, to := range request.To {
		recipient, err := mail.ParseAddress(to)
		if err != nil {
			return fmt.Errorf("Empfängeradresse %q ist ungültig: %w", to, err)
		}
		recipients = append(recipients, recipient)
	}

	message, err := buildMIMEMessage(from, recipients, request)
	if err != nil {
		return err
	}

	client, conn, err := s.connect(ctx, settings)
	if err != nil {
		return err
	}
	defer client.Close()

	if settings.SMTPUsername != "" {
		auth := smtp.PlainAuth("", settings.SMTPUsername, settings.SMTPPassword, settings.SMTPHost)
		if err := client.Auth(auth); err != nil {
			return err
		}
	}

	if err := client.Mail(from.Address); err != nil {
		return err
	}
	for _, recipient := range recipients {
		if err := client.Rcpt(recipient.Address); err != nil {
			return err
		}
	}

	writer, err := client.Data()
	if err != nil {
		return err
	}
	if _, err := writer.Write(message); err != nil {
		return err
	}
	if err := writer.Close(); err != nil {
		var rejected *textproto.Error
		if errors.As(err, &rejected) {
			return err
		}
		return fmt.Errorf("%w (%v)", ErrVersandUnbestaetigt, err)
	}

	// Ab hier hat der Server die Nachricht angenommen. Ein Fehler beim Abmelden
	// ändert daran nichts und darf nicht zum erneuten Versand führen.
	_ = conn.SetDeadline(time.Now().Add(s.DialTimeout))
	if err := client.Quit(); err != nil {
		log.Printf("WARNUNG: E-Mail angenommen, Abmeldung am Mailserver fehlgeschlagen: %v", err)
	}
	return nil
}

// connect öffnet eine verschlüsselte SMTP-Sitzung. Alle Schritte unterliegen
// den Fristen des Dienstes; bei jedem Fehler ist die Verbindung geschlossen.
func (s *EmailService) connect(ctx context.Context, settings *models.OrganizationSettings) (*smtp.Client, net.Conn, error) {
	addr := net.JoinHostPort(settings.SMTPHost, strconv.Itoa(settings.SMTPPort))
	tlsConfig := &tls.Config{ServerName: settings.SMTPHost, MinVersion: tls.VersionTLS12, RootCAs: s.RootCAs}

	conn, err := (&net.Dialer{Timeout: s.DialTimeout}).DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, nil, fmt.Errorf("Mailserver %s ist nicht erreichbar: %w", addr, err)
	}
	var client *smtp.Client
	if err = conn.SetDeadline(time.Now().Add(s.SessionTimeout)); err == nil {
		client, err = startSession(conn, tlsConfig, models.NormalizeSMTPTLSMode(settings.SMTPTLSMode))
	}
	if err != nil {
		conn.Close()
		return nil, nil, fmt.Errorf("Verbindung zum Mailserver %s fehlgeschlagen: %w", addr, err)
	}
	return client, conn, nil
}

// startSession verschlüsselt die Verbindung und liest die Begrüßung. Einen
// Rückfall auf Klartext gibt es nicht.
func startSession(conn net.Conn, tlsConfig *tls.Config, mode string) (*smtp.Client, error) {
	if mode == "tls" {
		tlsConn := tls.Client(conn, tlsConfig)
		if err := tlsConn.Handshake(); err != nil {
			return nil, err
		}
		return smtp.NewClient(tlsConn, tlsConfig.ServerName)
	}

	client, err := smtp.NewClient(conn, tlsConfig.ServerName)
	if err != nil {
		return nil, err
	}
	// Ausdrücklich begrüßen: Extension verschluckt Fehler der Begrüßung.
	if err := client.Hello("localhost"); err != nil {
		return nil, err
	}
	if ok, _ := client.Extension("STARTTLS"); !ok {
		return nil, errors.New("der Server bietet kein STARTTLS an, es wurde nichts unverschlüsselt gesendet")
	}
	if err := client.StartTLS(tlsConfig); err != nil {
		return nil, err
	}
	return client, nil
}

// foldHeader baut eine Headerzeile und bricht sie an Leerzeichen um, damit
// lange Betreffzeilen und Namen die Zeilenlänge nach RFC 5322 einhalten.
func foldHeader(name, value string) string {
	var b strings.Builder
	b.WriteString(name + ":")
	length := b.Len()
	for _, word := range strings.Split(value, " ") {
		if word != "" && length > len(name)+1 && length+1+len(word) > 76 {
			b.WriteString("\r\n")
			length = 0
		}
		b.WriteString(" " + word)
		length += 1 + len(word)
	}
	return b.String() + "\r\n"
}

// newMessageID verwendet die Domain der Absenderadresse, nie den Namen des
// Rechners, auf dem die Anwendung läuft.
func newMessageID(fromAddress string) (string, error) {
	id := make([]byte, 16)
	if _, err := rand.Read(id); err != nil {
		return "", err
	}
	return fmt.Sprintf("<%x@%s>", id, fromAddress[strings.LastIndex(fromAddress, "@")+1:]), nil
}

func buildMIMEMessage(from *mail.Address, recipients []*mail.Address, request MailRequest) ([]byte, error) {
	var message bytes.Buffer
	mixedWriter := multipart.NewWriter(&message)
	alternativeBoundary := fmt.Sprintf("alt-%d", time.Now().UnixNano())

	messageID, err := newMessageID(from.Address)
	if err != nil {
		return nil, err
	}
	to := make([]string, 0, len(recipients))
	for _, recipient := range recipients {
		to = append(to, recipient.String())
	}

	for _, header := range [][2]string{
		{"Date", time.Now().Format(time.RFC1123Z)},
		{"Message-ID", messageID},
		{"From", from.String()},
		{"To", strings.Join(to, ", ")},
		{"Subject", mime.QEncoding.Encode("utf-8", request.Subject)},
		{"MIME-Version", "1.0"},
		{"Content-Type", "multipart/mixed; boundary=" + mixedWriter.Boundary()},
	} {
		message.WriteString(foldHeader(header[0], header[1]))
	}
	message.WriteString("\r\n")

	altHeader := textproto.MIMEHeader{}
	altHeader.Set("Content-Type", fmt.Sprintf("multipart/alternative; boundary=%s", alternativeBoundary))
	altPart, err := mixedWriter.CreatePart(altHeader)
	if err != nil {
		return nil, err
	}

	altWriter := multipart.NewWriter(altPart)
	_ = altWriter.SetBoundary(alternativeBoundary)

	for _, body := range [][2]string{{"text/plain", request.TextBody}, {"text/html", request.HTMLBody}} {
		header := textproto.MIMEHeader{}
		header.Set("Content-Type", body[0]+"; charset=utf-8")
		header.Set("Content-Transfer-Encoding", "quoted-printable")
		part, err := altWriter.CreatePart(header)
		if err != nil {
			return nil, err
		}
		encoder := quotedprintable.NewWriter(part)
		if _, err := encoder.Write([]byte(body[1])); err != nil {
			return nil, err
		}
		if err := encoder.Close(); err != nil {
			return nil, err
		}
	}

	if err := altWriter.Close(); err != nil {
		return nil, err
	}

	for _, attachment := range request.Attachments {
		attachmentHeader := textproto.MIMEHeader{}
		attachmentHeader.Set("Content-Type", mime.FormatMediaType(attachment.ContentType, map[string]string{"name": attachment.Filename}))
		attachmentHeader.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": attachment.Filename}))
		attachmentHeader.Set("Content-Transfer-Encoding", "base64")

		attachmentPart, err := mixedWriter.CreatePart(attachmentHeader)
		if err != nil {
			return nil, err
		}

		encoded := make([]byte, base64.StdEncoding.EncodedLen(len(attachment.Data)))
		base64.StdEncoding.Encode(encoded, attachment.Data)
		for len(encoded) > 76 {
			if _, err := attachmentPart.Write(encoded[:76]); err != nil {
				return nil, err
			}
			if _, err := attachmentPart.Write([]byte("\r\n")); err != nil {
				return nil, err
			}
			encoded = encoded[76:]
		}
		if len(encoded) > 0 {
			if _, err := attachmentPart.Write(encoded); err != nil {
				return nil, err
			}
			if _, err := attachmentPart.Write([]byte("\r\n")); err != nil {
				return nil, err
			}
		}
	}

	if err := mixedWriter.Close(); err != nil {
		return nil, err
	}

	return message.Bytes(), nil
}
