package notify

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"html"
	"net"
	"net/smtp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// sendSMTP delivers one sanitized notification email via standard library net/smtp.
// Egress allowlist is checked BEFORE resolving credentials; TCP dialing routes through Egress.DialContext.
func (s *Service) sendSMTP(ctx context.Context, ch *Channel, d Delivery) error {
	host := strings.TrimSpace(cfgString(ch.Config, "host"))
	port := cfgInt(ch.Config, "port", 587)
	tlsMode := strings.ToLower(strings.TrimSpace(cfgString(ch.Config, "tlsMode")))
	if tlsMode == "" {
		tlsMode = "starttls"
	}
	username := strings.TrimSpace(cfgString(ch.Config, "username"))
	fromAddr := strings.TrimSpace(cfgString(ch.Config, "fromAddress"))
	fromName := strings.TrimSpace(cfgString(ch.Config, "fromName"))
	toAddr := strings.TrimSpace(d.RecipientTarget)
	if toAddr == "" {
		toAddr = strings.TrimSpace(cfgString(ch.Config, "defaultTo"))
	}
	if host == "" || port <= 0 || fromAddr == "" || toAddr == "" {
		return permanentErr("incomplete SMTP configuration or empty recipient email")
	}
	addr := net.JoinHostPort(host, strconv.Itoa(port))

	// 1. Enforce tenant egress allowlist BEFORE touching secrets.
	if s.Egress != nil {
		if err := s.Egress.AllowURL(ctx, "https://"+addr); err != nil {
			return err
		}
	}

	// 2. Resolve SMTP password from OMS Secrets (when configured).
	var password string
	if ch.SecretRef != "" {
		var err error
		password, err = s.resolveSecret(ctx, ch.SecretRef)
		if err != nil {
			return err
		}
	}

	// 3. Dial TCP connection through tenant egress policy (prevents SSRF / private IP bypass).
	dialCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var conn net.Conn
	var err error
	if s.Egress != nil {
		conn, err = s.Egress.DialContext(dialCtx, "tcp", addr)
	} else {
		var dialer net.Dialer
		conn, err = dialer.DialContext(dialCtx, "tcp", addr)
	}
	if err != nil {
		if IsPermanent(err) {
			return err
		}
		return retryableErr("smtp dial %s: %v", addr, err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))

	tlsCfg := &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
	if tlsMode == "tls" {
		tlsConn := tls.Client(conn, tlsCfg)
		if err := tlsConn.HandshakeContext(dialCtx); err != nil {
			return retryableErr("smtp tls handshake: %v", err)
		}
		conn = tlsConn
	}

	client, err := smtp.NewClient(conn, host)
	if err != nil {
		return classifySMTPError("smtp greeting", err)
	}
	defer func() { _ = client.Close() }()

	if tlsMode == "starttls" {
		ok, _ := client.Extension("STARTTLS")
		if !ok {
			return permanentErr("smtp server %s does not advertise STARTTLS (set tlsMode=none explicitly if unencrypted local relay is intended)", addr)
		}
		if err := client.StartTLS(tlsCfg); err != nil {
			return retryableErr("smtp starttls: %v", err)
		}
	}

	if username != "" && password != "" {
		if ok, _ := client.Extension("AUTH"); ok {
			if err := client.Auth(smtp.PlainAuth("", username, password, host)); err != nil {
				return classifySMTPError("smtp auth", err)
			}
		}
	}

	if err := client.Mail(fromAddr); err != nil {
		return classifySMTPError("smtp MAIL FROM", err)
	}
	if err := client.Rcpt(toAddr); err != nil {
		return classifySMTPError("smtp RCPT TO", err)
	}
	wc, err := client.Data()
	if err != nil {
		return classifySMTPError("smtp DATA", err)
	}
	msg := buildSanitizedMIMEMessage(fromName, fromAddr, toAddr, d.Subject, d.Payload)
	if _, err := wc.Write(msg); err != nil {
		_ = wc.Close()
		return retryableErr("smtp write body: %v", err)
	}
	if err := wc.Close(); err != nil {
		return classifySMTPError("smtp commit DATA", err)
	}
	_ = client.Quit()
	return nil
}

func classifySMTPError(step string, err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	// RFC 5321 5xx responses are permanent rejections; 4xx / network errors are retryable.
	if strings.HasPrefix(msg, "5") || strings.Contains(msg, " 535 ") || strings.Contains(msg, " 550 ") || strings.Contains(msg, " 554 ") {
		return permanentErr("%s: %v", step, err)
	}
	return retryableErr("%s: %v", step, err)
}

func encodeMIMEHeader(s string) string {
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r", ""), "\n", " ")
	return "=?UTF-8?B?" + base64.StdEncoding.EncodeToString([]byte(s)) + "?="
}

func buildSanitizedMIMEMessage(fromName, fromAddr, toAddr, subject string, payload map[string]any) []byte {
	boundary := "onto-notify-boundary-7f9a3e"
	title := cfgString(payload, "title")
	if title == "" {
		title = subject
	}
	body := cfgString(payload, "body")
	ontology := cfgString(payload, "ontology")
	category := cfgString(payload, "category")
	severity := cfgString(payload, "severity")
	resourceID := cfgString(payload, "resourceId")
	requester := cfgString(payload, "requesterId")
	consoleURL := cfgString(payload, "consoleUrl")

	var fieldLines []string
	var htmlRows bytes.Buffer
	if ontology != "" {
		fieldLines = append(fieldLines, "Ontology: "+ontology)
		htmlRows.WriteString("<tr><td style=\"padding:4px 8px;color:#64748b;\">Ontology</td><td style=\"padding:4px 8px;font-weight:600;\">" + html.EscapeString(ontology) + "</td></tr>")
	}
	if category != "" {
		fieldLines = append(fieldLines, "Category: "+category)
		htmlRows.WriteString("<tr><td style=\"padding:4px 8px;color:#64748b;\">Category</td><td style=\"padding:4px 8px;\">" + html.EscapeString(category) + "</td></tr>")
	}
	if severity != "" {
		fieldLines = append(fieldLines, "Severity: "+severity)
		htmlRows.WriteString("<tr><td style=\"padding:4px 8px;color:#64748b;\">Severity</td><td style=\"padding:4px 8px;\">" + html.EscapeString(severity) + "</td></tr>")
	}
	if resourceID != "" {
		fieldLines = append(fieldLines, "Resource ID: "+resourceID)
		htmlRows.WriteString("<tr><td style=\"padding:4px 8px;color:#64748b;\">Resource ID</td><td style=\"padding:4px 8px;font-family:monospace;\">" + html.EscapeString(resourceID) + "</td></tr>")
	}
	if requester != "" {
		fieldLines = append(fieldLines, "Requester: "+requester)
		htmlRows.WriteString("<tr><td style=\"padding:4px 8px;color:#64748b;\">Requester</td><td style=\"padding:4px 8px;\">" + html.EscapeString(requester) + "</td></tr>")
	}
	if sf, ok := payload["summaryFields"].(map[string]string); ok {
		keys := make([]string, 0, len(sf))
		for k := range sf {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fieldLines = append(fieldLines, fmt.Sprintf("%s: %s", k, sf[k]))
			htmlRows.WriteString("<tr><td style=\"padding:4px 8px;color:#64748b;\">" + html.EscapeString(k) + "</td><td style=\"padding:4px 8px;\">" + html.EscapeString(sf[k]) + "</td></tr>")
		}
	} else if sfAny, ok := payload["summaryFields"].(map[string]any); ok {
		keys := make([]string, 0, len(sfAny))
		for k := range sfAny {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			val := fmt.Sprint(sfAny[k])
			fieldLines = append(fieldLines, fmt.Sprintf("%s: %s", k, val))
			htmlRows.WriteString("<tr><td style=\"padding:4px 8px;color:#64748b;\">" + html.EscapeString(k) + "</td><td style=\"padding:4px 8px;\">" + html.EscapeString(val) + "</td></tr>")
		}
	}

	var plain bytes.Buffer
	plain.WriteString(title + "\n\n")
	if body != "" {
		plain.WriteString(body + "\n\n")
	}
	for _, fl := range fieldLines {
		plain.WriteString("- " + fl + "\n")
	}
	if consoleURL != "" {
		plain.WriteString("\nOpen in Ontology Console: " + consoleURL + "\n")
	}

	var htmlBody bytes.Buffer
	htmlBody.WriteString("<!doctype html><html><body style=\"font-family:sans-serif;color:#0f172a;line-height:1.5;\">")
	htmlBody.WriteString("<div style=\"max-width:600px;border:1px solid #e2e8f0;border-radius:10px;padding:20px;\">")
	htmlBody.WriteString("<h2 style=\"margin:0 0 8px 0;font-size:17px;\">" + html.EscapeString(title) + "</h2>")
	if body != "" {
		htmlBody.WriteString("<p style=\"margin:0 0 14px 0;color:#334155;\">" + html.EscapeString(body) + "</p>")
	}
	if htmlRows.Len() > 0 {
		htmlBody.WriteString("<table style=\"border-collapse:collapse;width:100%;font-size:13px;margin-bottom:16px;\">")
		htmlBody.WriteString(htmlRows.String())
		htmlBody.WriteString("</table>")
	}
	if consoleURL != "" {
		htmlBody.WriteString("<a href=\"" + html.EscapeString(consoleURL) + "\" style=\"display:inline-block;background:#2563eb;color:#ffffff;padding:8px 14px;border-radius:6px;text-decoration:none;font-size:13px;font-weight:600;\">Review in Ontology Console</a>")
	}
	htmlBody.WriteString("</div></body></html>")

	fromHeader := fromAddr
	if fromName != "" {
		fromHeader = fmt.Sprintf("%s <%s>", encodeMIMEHeader(fromName), fromAddr)
	}

	pdfB64 := strings.TrimSpace(cfgString(payload, "pdfAttachmentBase64"))
	pdfName := strings.TrimSpace(cfgString(payload, "pdfAttachmentFilename"))
	if pdfName == "" {
		pdfName = "live-report.pdf"
	}
	pdfName = strings.NewReplacer("\r", "", "\n", "", "\"", "", "/", "_", "\\", "_").Replace(pdfName)

	var buf bytes.Buffer
	buf.WriteString("From: " + fromHeader + "\r\n")
	buf.WriteString("To: " + strings.ReplaceAll(strings.ReplaceAll(toAddr, "\r", ""), "\n", "") + "\r\n")
	buf.WriteString("Subject: " + encodeMIMEHeader(title) + "\r\n")
	buf.WriteString("MIME-Version: 1.0\r\n")

	if pdfB64 != "" {
		mixedBoundary := "onto-notify-mixed-4c2b8a"
		buf.WriteString("Content-Type: multipart/mixed; boundary=\"" + mixedBoundary + "\"\r\n\r\n")
		buf.WriteString("--" + mixedBoundary + "\r\n")
		buf.WriteString("Content-Type: multipart/alternative; boundary=\"" + boundary + "\"\r\n\r\n")
		buf.WriteString("--" + boundary + "\r\n")
		buf.WriteString("Content-Type: text/plain; charset=\"UTF-8\"\r\n\r\n")
		buf.Write(plain.Bytes())
		buf.WriteString("\r\n--" + boundary + "\r\n")
		buf.WriteString("Content-Type: text/html; charset=\"UTF-8\"\r\n\r\n")
		buf.Write(htmlBody.Bytes())
		buf.WriteString("\r\n--" + boundary + "--\r\n")
		buf.WriteString("--" + mixedBoundary + "\r\n")
		buf.WriteString("Content-Type: application/pdf; name=\"" + pdfName + "\"\r\n")
		buf.WriteString("Content-Disposition: attachment; filename=\"" + pdfName + "\"\r\n")
		buf.WriteString("Content-Transfer-Encoding: base64\r\n\r\n")
		for i := 0; i < len(pdfB64); i += 76 {
			end := i + 76
			if end > len(pdfB64) {
				end = len(pdfB64)
			}
			buf.WriteString(pdfB64[i:end] + "\r\n")
		}
		buf.WriteString("--" + mixedBoundary + "--\r\n")
		return buf.Bytes()
	}

	buf.WriteString("Content-Type: multipart/alternative; boundary=\"" + boundary + "\"\r\n")
	buf.WriteString("\r\n")
	buf.WriteString("--" + boundary + "\r\n")
	buf.WriteString("Content-Type: text/plain; charset=\"UTF-8\"\r\n\r\n")
	buf.Write(plain.Bytes())
	buf.WriteString("\r\n--" + boundary + "\r\n")
	buf.WriteString("Content-Type: text/html; charset=\"UTF-8\"\r\n\r\n")
	buf.Write(htmlBody.Bytes())
	buf.WriteString("\r\n--" + boundary + "--\r\n")
	return buf.Bytes()
}
