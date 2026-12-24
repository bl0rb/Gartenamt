package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	htmltemplate "html/template"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/bl0rb/gartenamt/middleware"
	"github.com/bl0rb/gartenamt/models"
	"github.com/bl0rb/gartenamt/services"

	"github.com/gorilla/mux"
)

// mailService versendet alle Mails der Anwendung.
var mailService = services.NewEmailService()

// versandLaeuft hält die Parzellen, an die gerade Unterlagen gehen. Ohne diese
// Sperre fänden zwei gleichzeitige Anfragen beide noch keinen Eintrag im
// Mailverlauf und würden dieselbe Rechnung doppelt versenden.
var versandLaeuft sync.Map

// statusAlreadySent steht nur in der Antwort, nicht im Mailverlauf: Es wurde
// nichts gesendet, weil der Empfänger die Rechnung schon hat.
const statusAlreadySent = "already_sent"

type sendParzelleEmailRequest struct {
	Month           int      `json:"month"`
	Year            int      `json:"year"`
	Subject         string   `json:"subject"`
	Message         string   `json:"message"`
	AttachmentTypes []string `json:"attachment_types"`
	Resend          bool     `json:"resend"` // ausdrücklich bestätigter erneuter Versand
}

type sendParzelleInfoRequest struct {
	Subject string `json:"subject"`
	Message string `json:"message"`
}

type bulkSendParzelleEmailRequest struct {
	ParzelleIDs []int `json:"parzelle_ids"`
	sendParzelleEmailRequest
}

type parzelleEmailResult struct {
	ParzelleID int    `json:"parzelle_id"`
	Recipient  string `json:"recipient"`
	Status     string `json:"status"`
	Error      string `json:"error,omitempty"`
	Warning    string `json:"warning,omitempty"`
}

func SendParzelleEmailHandler(w http.ResponseWriter, r *http.Request) {
	if !middleware.HasPermission(r, "invoices.manage") {
		http.Error(w, "Zugriff verweigert - Berechtigung fehlt", http.StatusForbidden)
		return
	}

	vars := mux.Vars(r)
	parzelleID, err := strconv.Atoi(vars["parzelle_id"])
	if err != nil {
		http.Error(w, "Invalid parzelle ID", http.StatusBadRequest)
		return
	}

	var request sendParzelleEmailRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	result := sendParzelleMail(r.Context(), parzelleID, request, currentUsername(r))
	if result.Error != "" {
		status := http.StatusBadRequest
		if result.Status == statusAlreadySent {
			status = http.StatusConflict
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(result)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(result)
}

func SendBulkParzelleEmailHandler(w http.ResponseWriter, r *http.Request) {
	if !middleware.HasPermission(r, "invoices.manage") {
		http.Error(w, "Zugriff verweigert - Berechtigung fehlt", http.StatusForbidden)
		return
	}

	var request bulkSendParzelleEmailRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	results := make([]parzelleEmailResult, 0, len(request.ParzelleIDs))
	successCount := 0
	for _, parzelleID := range request.ParzelleIDs {
		// Hat der Browser abgebrochen, sieht niemand mehr die Ergebnisse. Die
		// laufende Mail wird noch abgeschlossen, weitere gehen nicht hinaus.
		if err := r.Context().Err(); err != nil {
			log.Printf("Sammelversand nach %d von %d Parzellen abgebrochen: %v", len(results), len(request.ParzelleIDs), err)
			return
		}
		result := sendParzelleMail(r.Context(), parzelleID, request.sendParzelleEmailRequest, currentUsername(r))
		if result.Error == "" {
			successCount++
		}
		results = append(results, result)
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"results":       results,
		"success_count": successCount,
		"total_count":   len(results),
	})
}

func SendParzelleInfoMailHandler(w http.ResponseWriter, r *http.Request) {
	// Eigentuemer-Entscheidung 23.08.2026: Info-/Verwarnungsmails sind Vorstandsarbeit,
	// eigene Permission "mail.send" statt der Rechnungs-Berechtigung "invoices.manage".
	if !middleware.HasPermission(r, "mail.send") {
		http.Error(w, "Zugriff verweigert - Berechtigung fehlt", http.StatusForbidden)
		return
	}

	vars := mux.Vars(r)
	parzelleID, err := strconv.Atoi(vars["parzelle_id"])
	if err != nil {
		http.Error(w, "Invalid parzelle ID", http.StatusBadRequest)
		return
	}

	var request sendParzelleInfoRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	request.Subject = strings.TrimSpace(request.Subject)
	request.Message = strings.TrimSpace(request.Message)
	if request.Subject == "" || request.Message == "" {
		http.Error(w, "subject und message sind erforderlich", http.StatusBadRequest)
		return
	}

	result := sendParzelleInfoMail(r.Context(), parzelleID, request.Subject, request.Message, currentUsername(r))
	if result.Error != "" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(result)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(result)
}

func ParzelleEmailHistoryHandler(w http.ResponseWriter, r *http.Request) {
	// Eigentuemer-Entscheidung 23.08.2026: siehe SendParzelleInfoMailHandler oben.
	if !middleware.HasPermission(r, "mail.send") {
		http.Error(w, "Zugriff verweigert - Berechtigung fehlt", http.StatusForbidden)
		return
	}

	vars := mux.Vars(r)
	parzelleID, err := strconv.Atoi(vars["parzelle_id"])
	if err != nil {
		http.Error(w, "Invalid parzelle ID", http.StatusBadRequest)
		return
	}

	logs, err := models.GetEmailLogsByParzelleID(parzelleID)
	if err != nil {
		http.Error(w, "Fehler beim Laden des Mailverlaufs", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"logs": logs,
	})
}

func sendParzelleMail(ctx context.Context, parzelleID int, request sendParzelleEmailRequest, createdBy string) parzelleEmailResult {
	parzelle, result := loadMailParzelle(parzelleID)
	if parzelle == nil {
		return result
	}

	request.AttachmentTypes = normalizeAttachmentTypes(request.AttachmentTypes)
	entry := models.EmailLog{
		ParzelleID:      parzelleID,
		Subject:         request.Subject,
		Message:         request.Message,
		AttachmentTypes: strings.Join(request.AttachmentTypes, ","),
		Monat:           request.Month,
		Jahr:            request.Year,
		CreatedBy:       createdBy,
	}

	if parzelle.Email == "" {
		return result.finish(entry, errKeineMailadresse)
	}
	if len(request.AttachmentTypes) == 0 {
		return result.finish(entry, fmt.Errorf("Keine Anhänge ausgewählt"))
	}

	if _, laeuft := versandLaeuft.LoadOrStore(parzelleID, true); laeuft {
		result.Error = "Ein Versand an diese Parzelle läuft bereits"
		return result
	}
	defer versandLaeuft.Delete(parzelleID)

	if !request.Resend {
		treffer, err := bereitsVersendet(parzelleID, request)
		if err != nil {
			log.Printf("ERROR: Mailverlauf der Parzelle %d: %v", parzelleID, err)
			return result.finish(entry, fmt.Errorf("Der Mailverlauf konnte nicht geprüft werden, es wurde nichts gesendet"))
		}
		if treffer != "" {
			result.Status, result.Error = statusAlreadySent, treffer
			return result
		}
	}

	settings, err := models.GetOrganizationSettingsWithSecrets()
	if err != nil {
		return result.finish(entry, errMailKonfiguration)
	}

	attachments, attachmentLabels, err := buildAttachments(parzelleID, request.Month, request.Year, request.Subject, request.Message, request.AttachmentTypes)
	if err != nil {
		return result.finish(entry, err)
	}

	htmlBody, textBody := buildMailBody(parzelle, settings, request.Subject, request.Message, request.Month, request.Year, attachmentLabels)
	return result.finish(entry, mailService.SendMail(ctx, settings, services.MailRequest{
		To:          []string{parzelle.Email},
		Subject:     request.Subject,
		HTMLBody:    htmlBody,
		TextBody:    textBody,
		Attachments: attachments,
	}))
}

func sendParzelleInfoMail(ctx context.Context, parzelleID int, subject, message, createdBy string) parzelleEmailResult {
	parzelle, result := loadMailParzelle(parzelleID)
	if parzelle == nil {
		return result
	}
	entry := models.EmailLog{ParzelleID: parzelleID, Subject: subject, Message: message, CreatedBy: createdBy}

	if parzelle.Email == "" {
		return result.finish(entry, errKeineMailadresse)
	}

	settings, err := models.GetOrganizationSettingsWithSecrets()
	if err != nil {
		return result.finish(entry, errMailKonfiguration)
	}

	htmlBody, textBody := buildInfoMailBody(parzelle, settings, subject, message)
	return result.finish(entry, mailService.SendMail(ctx, settings, services.MailRequest{
		To:       []string{parzelle.Email},
		Subject:  subject,
		HTMLBody: htmlBody,
		TextBody: textBody,
	}))
}

var (
	errKeineMailadresse  = errors.New("Keine E-Mail-Adresse für Parzelle hinterlegt")
	errMailKonfiguration = errors.New("Mail-Konfiguration konnte nicht geladen werden")
)

// loadMailParzelle lädt den Empfänger. Ohne Parzelle ist das Ergebnis bereits
// die fertige Fehlermeldung.
func loadMailParzelle(parzelleID int) (*models.Parzelle, parzelleEmailResult) {
	result := parzelleEmailResult{ParzelleID: parzelleID, Status: models.EmailStatusFailed}
	parzelle, err := models.GetParzelleByID(parzelleID)
	if err != nil {
		result.Error = "Parzelle nicht gefunden"
		if lesefehler(err) != nil {
			result.Error = "Parzelle konnte nicht geladen werden"
			log.Printf("ERROR: Parzelle %d: %v", parzelleID, err)
		}
		return nil, result
	}
	result.Recipient = parzelle.Email
	return parzelle, result
}

// finish trägt den Ausgang eines Versands in Ergebnis und Mailverlauf ein.
// Scheitert nur das Protokollieren, bleibt der Ausgang bestehen und die
// Oberfläche bekommt eine Warnung.
func (result parzelleEmailResult) finish(entry models.EmailLog, sendErr error) parzelleEmailResult {
	switch {
	case sendErr == nil:
		result.Status = models.EmailStatusSent
	case errors.Is(sendErr, services.ErrVersandUnbestaetigt):
		result.Status, result.Error = models.EmailStatusUnconfirmed, sendErr.Error()
	default:
		result.Status, result.Error = models.EmailStatusFailed, sendErr.Error()
	}

	entry.Recipient, entry.Status, entry.ErrorMessage = result.Recipient, result.Status, result.Error
	if err := entry.Save(); err != nil {
		log.Printf("ERROR: Mailverlauf der Parzelle %d (%s): %v", result.ParzelleID, result.Status, err)
		result.Warning = "Der Vorgang konnte nicht im Mailverlauf protokolliert werden."
	}
	return result
}

func buildAttachments(parzelleID, month, year int, subject, message string, attachmentTypes []string) ([]services.MailAttachment, []string, error) {
	parzelle, err := models.GetParzelleByID(parzelleID)
	if err != nil {
		return nil, nil, err
	}
	org, err := models.GetOrganizationSettings()
	if err != nil {
		return nil, nil, err
	}

	attachments := make([]services.MailAttachment, 0, len(attachmentTypes))
	labels := make([]string, 0, len(attachmentTypes))

	for _, attachmentType := range attachmentTypes {
		switch attachmentType {
		case "info":
			pdfBytes, err := services.GenerateInfoPDF(parzelle, org, subject, message)
			if err != nil {
				return nil, nil, err
			}
			attachments = append(attachments, services.MailAttachment{Filename: fmt.Sprintf("info_parzelle_%s.pdf", parzelle.Nummer), ContentType: "application/pdf", Data: pdfBytes})
			labels = append(labels, "Info")
		case "wasser":
			data, err := services.LoadInvoiceDocumentData(parzelleID, month, year, "wasser")
			if err != nil {
				return nil, nil, err
			}
			if data.Wasser == nil {
				return nil, nil, fmt.Errorf("keine Wasserrechnung für %02d/%d vorhanden", month, year)
			}
			pdfBytes, err := services.GenerateInvoicePDF(data)
			if err != nil {
				return nil, nil, err
			}
			attachments = append(attachments, services.MailAttachment{Filename: fmt.Sprintf("wasserrechnung_%s_%02d_%d.pdf", parzelle.Nummer, month, year), ContentType: "application/pdf", Data: pdfBytes})
			labels = append(labels, "Wasserrechnung")
		case "strom":
			data, err := services.LoadInvoiceDocumentData(parzelleID, month, year, "strom")
			if err != nil {
				return nil, nil, err
			}
			if data.Strom == nil {
				return nil, nil, fmt.Errorf("keine Stromrechnung für %02d/%d vorhanden", month, year)
			}
			pdfBytes, err := services.GenerateInvoicePDF(data)
			if err != nil {
				return nil, nil, err
			}
			attachments = append(attachments, services.MailAttachment{Filename: fmt.Sprintf("stromrechnung_%s_%02d_%d.pdf", parzelle.Nummer, month, year), ContentType: "application/pdf", Data: pdfBytes})
			labels = append(labels, "Stromrechnung")
		case "inspektion":
			inspektion, err := models.GetInspektionByParzelleID(parzelleID)
			if lesefehler(err) != nil {
				return nil, nil, err
			}
			if err != nil {
				return nil, nil, fmt.Errorf("kein Inspektionsprotokoll vorhanden")
			}
			pdfBytes, err := services.GenerateInspektionPDFBytes(inspektion.ID)
			if err != nil {
				return nil, nil, err
			}
			attachments = append(attachments, services.MailAttachment{Filename: fmt.Sprintf("inspektion_%s.pdf", parzelle.Nummer), ContentType: "application/pdf", Data: pdfBytes})
			labels = append(labels, "Inspektion")
		case "wertermittlung":
			wertermittlung, err := models.GetWertermittlungByParzelleID(parzelleID)
			if lesefehler(err) != nil {
				return nil, nil, err
			}
			if err != nil {
				return nil, nil, fmt.Errorf("kein Wertermittlungsprotokoll vorhanden")
			}
			pdfBytes, err := services.GenerateWertermittlungPDFBytes(wertermittlung.ID)
			if err != nil {
				return nil, nil, err
			}
			attachments = append(attachments, services.MailAttachment{Filename: fmt.Sprintf("wertermittlung_%s.pdf", parzelle.Nummer), ContentType: "application/pdf", Data: pdfBytes})
			labels = append(labels, "Wertermittlung")
		}
	}

	return attachments, labels, nil
}

func buildMailBody(parzelle *models.Parzelle, org *models.OrganizationSettings, subject, message string, month, year int, labels []string) (string, string) {
	escapedMessage := strings.ReplaceAll(htmltemplate.HTMLEscapeString(message), "\n", "<br>")
	attachmentList := ""
	for _, label := range labels {
		attachmentList += fmt.Sprintf("<li>%s</li>", htmltemplate.HTMLEscapeString(label))
	}

	htmlBody := fmt.Sprintf(`<!DOCTYPE html>
<html lang="de">
<body style="font-family: Arial, sans-serif; line-height: 1.5; color: #1f2937;">
  <h2>%s</h2>
  <p>Hallo %s,</p>
  <p>für Ihre Parzelle %s wurden neue Unterlagen bereitgestellt.</p>
  <p><strong>Zeitraum:</strong> %02d/%d</p>
  <p>%s</p>
  <p><strong>Anhänge:</strong></p>
  <ul>%s</ul>
  <p>Mit freundlichen Grüßen<br>%s</p>
</body>
</html>`, htmltemplate.HTMLEscapeString(subject), htmltemplate.HTMLEscapeString(parzelle.PaechterName), htmltemplate.HTMLEscapeString(parzelle.Nummer), month, year, escapedMessage, attachmentList, htmltemplate.HTMLEscapeString(org.Name))

	textBody := fmt.Sprintf("%s\n\nHallo %s,\n\nfür Ihre Parzelle %s wurden neue Unterlagen bereitgestellt.\nZeitraum: %02d/%d\n\n%s\n\nAnhänge: %s\n\nMit freundlichen Grüßen\n%s",
		subject, parzelle.PaechterName, parzelle.Nummer, month, year, message, strings.Join(labels, ", "), org.Name)

	return htmlBody, textBody
}

func buildInfoMailBody(parzelle *models.Parzelle, org *models.OrganizationSettings, subject, message string) (string, string) {
	escapedMessage := strings.ReplaceAll(htmltemplate.HTMLEscapeString(message), "\n", "<br>")

	htmlBody := fmt.Sprintf(`<!DOCTYPE html>
<html lang="de">
<body style="font-family: Arial, sans-serif; line-height: 1.5; color: #1f2937;">
  <h2>%s</h2>
  <p>Hallo %s,</p>
  <p>%s</p>
  <p>Mit freundlichen Grüßen<br>%s</p>
</body>
</html>`, htmltemplate.HTMLEscapeString(subject), htmltemplate.HTMLEscapeString(parzelle.PaechterName), escapedMessage, htmltemplate.HTMLEscapeString(org.Name))

	textBody := fmt.Sprintf("%s\n\nHallo %s,\n\n%s\n\nMit freundlichen Grüßen\n%s", subject, parzelle.PaechterName, message, org.Name)

	return htmlBody, textBody
}

func normalizeAttachmentTypes(values []string) []string {
	allowed := map[string]bool{"info": true, "wasser": true, "strom": true, "inspektion": true, "wertermittlung": true}
	seen := make(map[string]bool)
	result := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(strings.ToLower(value))
		if !allowed[value] || seen[value] {
			continue
		}
		seen[value] = true
		result = append(result, value)
	}
	return result
}

// bereitsVersendet prüft anhand des Mailverlaufs, ob die Parzelle eine der
// angeforderten Rechnungen für den Zeitraum schon erhalten hat, und beschreibt
// den Treffer für die Rückfrage. Ohne Rechnung im Anhang zählt nur eine
// vollständig gleiche Mail - verschiedene Infos im selben Monat sind üblich.
func bereitsVersendet(parzelleID int, request sendParzelleEmailRequest) (string, error) {
	logs, err := models.GetVersendeteEmailLogs(parzelleID, request.Month, request.Year)
	if err != nil {
		return "", err
	}

	rechnungen := map[string]string{"wasser": "Wasserrechnung", "strom": "Stromrechnung"}
	angefordert := make([]string, 0, len(rechnungen))
	for _, attachmentType := range request.AttachmentTypes {
		if rechnungen[attachmentType] != "" {
			angefordert = append(angefordert, attachmentType)
		}
	}

	for _, frueher := range logs {
		doppelt := make([]string, 0, len(angefordert))
		for _, attachmentType := range angefordert {
			if slices.Contains(strings.Split(frueher.AttachmentTypes, ","), attachmentType) {
				doppelt = append(doppelt, rechnungen[attachmentType])
			}
		}
		if len(angefordert) == 0 && frueher.AttachmentTypes == strings.Join(request.AttachmentTypes, ",") &&
			frueher.Subject == request.Subject && frueher.Message == request.Message {
			doppelt = append(doppelt, "Dieselbe E-Mail")
		}
		if len(doppelt) == 0 {
			continue
		}
		ausgang := "versendet"
		if frueher.Status == models.EmailStatusUnconfirmed {
			ausgang = "übertragen, aber vom Mailserver nicht bestätigt"
		}
		return fmt.Sprintf("%s für %02d/%d wurde bereits am %s an %s %s", strings.Join(doppelt, " und "),
			request.Month, request.Year, frueher.CreatedAt.Local().Format("02.01.2006"), frueher.Recipient, ausgang), nil
	}
	return "", nil
}

func currentUsername(r *http.Request) string {
	session := middleware.GetSessionFromContext(r.Context())
	if session == nil {
		return "system"
	}
	return session.Username
}
