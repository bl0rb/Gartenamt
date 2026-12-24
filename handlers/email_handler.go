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
	"time"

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

// Diese Status stehen nur in der Antwort, nicht im Mailverlauf: Es wurde nichts
// gesendet, die Oberfläche fragt nach und schickt die Anfrage mit dem
// zugehörigen Kennzeichen noch einmal.
const (
	// Der Empfänger hat die Rechnung schon.
	statusAlreadySent = "already_sent"
	// Für die Unterlagen ist kein Pächter oder keine Mailadresse erfasst.
	statusTenantUnassigned = "tenant_unassigned"
	// Die Unterlagen gehören nicht dem heute eingetragenen Pächter.
	statusTenantChanged = "tenant_changed"
)

type sendParzelleEmailRequest struct {
	Month           int      `json:"month"`
	Year            int      `json:"year"`
	Subject         string   `json:"subject"`
	Message         string   `json:"message"`
	AttachmentTypes []string `json:"attachment_types"`
	Resend          bool     `json:"resend"`         // ausdrücklich bestätigter erneuter Versand
	AssignTenant    bool     `json:"assign_tenant"`  // Unterlagen ohne Pächter dem heutigen fest zuordnen
	ConfirmTenant   bool     `json:"confirm_tenant"` // Versand an einen anderen als den heutigen Pächter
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

	result := sendParzelleMail(r, parzelleID, request)
	if result.Error != "" {
		status := http.StatusBadRequest
		switch result.Status {
		case statusAlreadySent, statusTenantUnassigned, statusTenantChanged:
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
		result := sendParzelleMail(r, parzelleID, request.sendParzelleEmailRequest)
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

func sendParzelleMail(r *http.Request, parzelleID int, request sendParzelleEmailRequest) parzelleEmailResult {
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
		CreatedBy:       currentUsername(r),
	}

	if len(request.AttachmentTypes) == 0 {
		return result.finish(entry, fmt.Errorf("Keine Anhänge ausgewählt"))
	}

	if _, laeuft := versandLaeuft.LoadOrStore(parzelleID, true); laeuft {
		result.Error = "Ein Versand an diese Parzelle läuft bereits"
		return result
	}
	defer versandLaeuft.Delete(parzelleID)

	unterlagen, err := ladeUnterlagen(parzelle, request.Month, request.Year, request.AttachmentTypes)
	if err != nil {
		return result.finish(entry, err)
	}
	empfaenger, offen, err := empfaengerBestimmen(parzelle, unterlagen)
	if err != nil {
		result.Recipient = ""
		return result.finish(entry, err)
	}
	result.Recipient = empfaenger.Email
	if empfaenger.Email == "" {
		return result.finish(entry, errKeineMailadresse)
	}
	if len(offen) > 0 && !request.AssignTenant {
		result.Status, result.Error = statusTenantUnassigned, zuordnungsfrage(parzelle, offen)
		return result
	}
	if (empfaenger.Name != parzelle.PaechterName || empfaenger.Email != parzelle.Email) && !request.ConfirmTenant {
		heute := "kein Pächter"
		if stand := parzelle.PaechterStand(); stand != nil {
			heute = stand.Name + " (" + mailadresse(stand) + ")"
		}
		result.Status = statusTenantChanged
		result.Error = fmt.Sprintf("%s: erfasst für %s, der Versand geht an %s. Heute eingetragen ist %s",
			unterlagenNamen(unterlagen), empfaenger.Name, empfaenger.Email, heute)
		return result
	}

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

	for _, u := range offen {
		if err := paechterZuordnen(r, parzelle, u); err != nil {
			return result.finish(entry, err)
		}
	}

	// Anschreiben und Info-PDF nennen den Empfänger, nicht den heutigen Pächter.
	adressat := *parzelle
	adressat.PaechterName = empfaenger.Name
	attachments, attachmentLabels, err := buildAttachments(&adressat, unterlagen, settings, request)
	if err != nil {
		return result.finish(entry, err)
	}

	htmlBody, textBody := buildMailBody(&adressat, settings, request.Subject, request.Message, request.Month, request.Year, attachmentLabels)
	return result.finish(entry, mailService.SendMail(r.Context(), settings, services.MailRequest{
		To:          []string{empfaenger.Email},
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

// unterlage ist ein Anhang zu einem gespeicherten Vorgang. Er gehört dem
// Pächter, der bei der Erfassung eingetragen war.
type unterlage struct {
	name     string // für Rückfragen und Audit-Log
	label    string // für die Anhangsliste der Mail
	datei    string
	tabelle  string
	id       int
	erfasst  time.Time
	paechter *models.PaechterStand
	pdf      func() ([]byte, error)
}

// ladeUnterlagen sucht zu den Anhangstypen die gespeicherten Vorgänge. Das
// Info-PDF gehört nicht dazu, es entsteht erst beim Versand.
func ladeUnterlagen(parzelle *models.Parzelle, month, year int, attachmentTypes []string) ([]unterlage, error) {
	unterlagen := make([]unterlage, 0, len(attachmentTypes))
	for _, art := range attachmentTypes {
		u := unterlage{tabelle: art}
		switch art {
		case "wasser", "strom":
			data, err := services.LoadInvoiceDocumentData(parzelle.ID, month, year, art)
			if err != nil {
				return nil, err
			}
			u.label = map[string]string{"wasser": "Wasserrechnung", "strom": "Stromrechnung"}[art]
			switch {
			case art == "wasser" && data.Wasser != nil:
				u.id, u.erfasst = data.Wasser.ID, data.Wasser.ErstelltAm
			case art == "strom" && data.Strom != nil:
				u.id, u.erfasst = data.Strom.ID, data.Strom.ErstelltAm
			default:
				return nil, fmt.Errorf("keine %s für %02d/%d vorhanden", u.label, month, year)
			}
			u.paechter = data.Paechter
			u.name = fmt.Sprintf("%s für %02d/%d", u.label, month, year)
			u.datei = fmt.Sprintf("%s_%s_%02d_%d.pdf", strings.ToLower(u.label), parzelle.Nummer, month, year)
			// Erst beim Versand geladen, damit eine Zuordnung schon enthalten ist.
			u.pdf = func() ([]byte, error) {
				data, err := services.LoadInvoiceDocumentData(parzelle.ID, month, year, art)
				if err != nil {
					return nil, err
				}
				return services.GenerateInvoicePDF(data)
			}
		case "inspektion":
			inspektion, err := models.GetInspektionByParzelleID(parzelle.ID)
			if lesefehler(err) != nil {
				return nil, err
			}
			if err != nil {
				return nil, fmt.Errorf("kein Inspektionsprotokoll vorhanden")
			}
			u.tabelle, u.id, u.erfasst, u.paechter = "inspektionen", inspektion.ID, inspektion.Datum, inspektion.Paechter
			u.label, u.name = "Inspektion", "Inspektionsprotokoll vom "+inspektion.Datum.Format("02.01.2006")
			u.datei = fmt.Sprintf("inspektion_%s.pdf", parzelle.Nummer)
			u.pdf = func() ([]byte, error) { return services.GenerateInspektionPDFBytes(inspektion.ID) }
		case "wertermittlung":
			wertermittlung, err := models.GetWertermittlungByParzelleID(parzelle.ID)
			if lesefehler(err) != nil {
				return nil, err
			}
			if err != nil {
				return nil, fmt.Errorf("kein Wertermittlungsprotokoll vorhanden")
			}
			u.tabelle, u.id, u.erfasst, u.paechter = "wertermittlungen", wertermittlung.ID, wertermittlung.Datum, wertermittlung.Paechter
			u.label, u.name = "Wertermittlung", "Wertermittlungsprotokoll vom "+wertermittlung.Datum.Format("02.01.2006")
			u.datei = fmt.Sprintf("wertermittlung_%s.pdf", parzelle.Nummer)
			u.pdf = func() ([]byte, error) { return services.GenerateWertermittlungPDFBytes(wertermittlung.ID) }
		default:
			continue
		}
		unterlagen = append(unterlagen, u)
	}
	return unterlagen, nil
}

// zuordnung liefert die Momentaufnahme, die ein Vorgang nach ausdrücklicher
// Zuordnung erhält, oder nil, wenn es nichts zuzuordnen gibt. Ohne Pächter sind
// das die heutigen Pächterdaten. Fehlte demselben Pächter nur die Mailadresse,
// kommt allein sie hinzu, Name und Anschrift des Vorgangs bleiben.
func zuordnung(parzelle *models.Parzelle, erfasst *models.PaechterStand) *models.PaechterStand {
	heute := parzelle.PaechterStand()
	if heute == nil || erfasst == nil {
		return heute
	}
	if erfasst.Email == "" && heute.Email != "" && erfasst.Name == heute.Name {
		return &models.PaechterStand{Name: erfasst.Name, Adresse: erfasst.Adresse, Email: heute.Email}
	}
	return nil
}

// empfaengerBestimmen liefert den einen Pächter, dem alle Unterlagen gehören.
// offen sind die Unterlagen, die ihm dafür erst zugeordnet werden müssen.
func empfaengerBestimmen(parzelle *models.Parzelle, unterlagen []unterlage) (empfaenger *models.PaechterStand, offen []unterlage, err error) {
	for _, u := range unterlagen {
		stand := u.paechter
		if neu := zuordnung(parzelle, u.paechter); neu != nil {
			stand, offen = neu, append(offen, u)
		}
		if stand == nil {
			return nil, nil, fmt.Errorf("%s: %s, und bei der Parzelle ist heute kein Pächter eingetragen", u.name, models.PaechterNichtErfasst)
		}
		if empfaenger != nil && (stand.Name != empfaenger.Name || stand.Email != empfaenger.Email) {
			var angaben []string
			for _, u := range unterlagen {
				angabe := u.name + ": " + u.paechter.Anzeige()
				if u.paechter != nil {
					angabe += " (" + mailadresse(u.paechter) + ")"
				}
				angaben = append(angaben, angabe)
			}
			return nil, nil, fmt.Errorf("Die Unterlagen gehören zu verschiedenen Pächtern oder Mailadressen, bitte senden Sie sie einzeln (%s)", strings.Join(angaben, "; "))
		}
		empfaenger = stand
	}
	if empfaenger == nil { // nur das Info-PDF, es gehört zu keinem Vorgang
		empfaenger = &models.PaechterStand{Name: parzelle.PaechterName, Email: parzelle.Email}
	}
	return empfaenger, offen, nil
}

func mailadresse(stand *models.PaechterStand) string {
	if stand.Email == "" {
		return "ohne E-Mail-Adresse"
	}
	return stand.Email
}

func unterlagenNamen(unterlagen []unterlage) string {
	namen := make([]string, 0, len(unterlagen))
	for _, u := range unterlagen {
		namen = append(namen, u.name)
	}
	return strings.Join(namen, ", ")
}

// zuordnungsfrage beschreibt, was dem heutigen Pächter zugeordnet würde.
func zuordnungsfrage(parzelle *models.Parzelle, offen []unterlage) string {
	fehlt := make([]string, 0, len(offen))
	for _, u := range offen {
		if u.paechter == nil {
			fehlt = append(fehlt, u.name+": "+models.PaechterNichtErfasst)
		} else {
			fehlt = append(fehlt, u.name+": für "+u.paechter.Name+" ist keine E-Mail-Adresse erfasst")
		}
	}
	frage := strings.Join(fehlt, "; ") + fmt.Sprintf(". Heute eingetragen ist %s (%s)", parzelle.PaechterName, mailadresse(parzelle.PaechterStand()))
	for _, u := range offen {
		if !parzelle.BetrifftHeutigenPaechter(u.erfasst) {
			return frage + fmt.Sprintf(". Achtung: Der Vorgang stammt aus der Zeit vor dem Pächterwechsel vom %s", parzelle.PaechterSeit.Local().Format("02.01.2006"))
		}
	}
	return frage
}

// paechterZuordnen speichert die bestätigte Zuordnung zum heutigen Pächter.
func paechterZuordnen(r *http.Request, parzelle *models.Parzelle, u unterlage) error {
	neu := zuordnung(parzelle, u.paechter)
	if err := models.PaechterZuordnen(u.tabelle, u.id, u.paechter, neu); err != nil {
		return err
	}
	writeAudit(r, "PAECHTER_ZUGEORDNET", fmt.Sprintf("%s, Parzelle %s: %s zugeordnet", u.name, parzelle.Nummer, neu.Name), u.paechter, neu)
	return nil
}

// AblesungZuordnenHandler ordnet die Ablesungen eines Zeitraums, für die kein
// Pächter erfasst ist, ohne Mailversand dem heutigen Pächter zu. Den braucht,
// wer Rechnungen aus dem Altbestand druckt.
func AblesungZuordnenHandler(w http.ResponseWriter, r *http.Request) {
	if !middleware.HasPermission(r, "invoices.manage") {
		http.Error(w, "Zugriff verweigert - Berechtigung fehlt", http.StatusForbidden)
		return
	}

	parzelleID, err := strconv.Atoi(mux.Vars(r)["parzelle_id"])
	if err != nil {
		http.Error(w, "Invalid parzelle ID", http.StatusBadRequest)
		return
	}
	var request struct {
		Month int `json:"month"`
		Year  int `json:"year"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		http.Error(w, "Die Anfrage enthält ungültige Werte.", http.StatusBadRequest)
		return
	}
	parzelle, err := models.GetParzelleByID(parzelleID)
	if err != nil {
		httpLadefehler(w, r, err, "Parzelle nicht gefunden")
		return
	}
	if parzelle.PaechterStand() == nil {
		http.Error(w, "Bei der Parzelle ist kein Pächter eingetragen.", http.StatusConflict)
		return
	}

	history, err := buildInvoiceHistory(parzelleID)
	if err != nil {
		httpLadefehler(w, r, err, "")
		return
	}
	var arten []string
	for _, entry := range history {
		if entry.Month == request.Month && entry.Year == request.Year {
			if entry.HasWasser {
				arten = append(arten, "wasser")
			}
			if entry.HasStrom {
				arten = append(arten, "strom")
			}
		}
	}
	unterlagen, err := ladeUnterlagen(parzelle, request.Month, request.Year, arten)
	if err != nil {
		httpLadefehler(w, r, err, "")
		return
	}
	zugeordnet := 0
	for _, u := range unterlagen {
		if u.paechter != nil {
			continue
		}
		if err := paechterZuordnen(r, parzelle, u); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		zugeordnet++
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]int{"assigned": zugeordnet})
}

// buildAttachments erzeugt die PDFs, ein gewünschtes Info-PDF zuerst.
func buildAttachments(adressat *models.Parzelle, unterlagen []unterlage, org *models.OrganizationSettings, request sendParzelleEmailRequest) ([]services.MailAttachment, []string, error) {
	attachments := make([]services.MailAttachment, 0, len(request.AttachmentTypes))
	labels := make([]string, 0, len(request.AttachmentTypes))
	if slices.Contains(request.AttachmentTypes, "info") {
		unterlagen = append([]unterlage{{label: "Info", datei: fmt.Sprintf("info_parzelle_%s.pdf", adressat.Nummer), pdf: func() ([]byte, error) {
			return services.GenerateInfoPDF(adressat, org, request.Subject, request.Message)
		}}}, unterlagen...)
	}
	for _, u := range unterlagen {
		pdfBytes, err := u.pdf()
		if err != nil {
			return nil, nil, err
		}
		attachments = append(attachments, services.MailAttachment{Filename: u.datei, ContentType: "application/pdf", Data: pdfBytes})
		labels = append(labels, u.label)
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
