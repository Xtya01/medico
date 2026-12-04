package main

import (
	"crypto/subtle"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
)

var (
	reExplicitUTR = regexp.MustCompile(`(?i)(?:utr|rrn|ref(?:\s*no\.?)?|upi\s*ref(?:\s*no\.?)?|upi\/cr\/|txn\s*id)[\s:#/-]*([0-9]{12})\b`)
	reAny12Digit  = regexp.MustCompile(`\b([0-9]{12})\b`)
	reAmount      = regexp.MustCompile(`(?i)(?:rs\.?|inr|₹)\s*([0-9][0-9,]*(?:\.[0-9]{1,2})?)`)
)

type ParsedUpiSMS struct {
	IsCredit bool
	UTR      string
	Amount   float64
}

func parseIndianUpiNotification(text string, explicitUTR string, explicitAmount float64) ParsedUpiSMS {
	low := strings.ToLower(text)

	debitWords := []string{"debited", "sent to", "paid to", "withdrawn", "spent on", "purchase of", "dr from"}
	creditWords := []string{"credited", "received", "paid you", "deposited", "cr to", "received from", "payment of"}

	isDebit := false
	for _, w := range debitWords {
		if strings.Contains(low, w) {
			isDebit = true
			break
		}
	}
	isCredit := false
	for _, w := range creditWords {
		if strings.Contains(low, w) {
			isCredit = true
			break
		}
	}

	if strings.TrimSpace(text) == "" && explicitUTR != "" {
		isCredit = true
	}
	if isDebit && !isCredit {
		return ParsedUpiSMS{IsCredit: false}
	}

	utr := strings.TrimSpace(explicitUTR)
	if utr == "" {
		if m := reExplicitUTR.FindStringSubmatch(text); len(m) == 2 {
			utr = m[1]
		} else if m := reAny12Digit.FindStringSubmatch(text); len(m) == 2 {
			utr = m[1]
		}
	}

	amt := explicitAmount
	if amt <= 0 {
		if m := reAmount.FindStringSubmatch(text); len(m) == 2 {
			clean := strings.ReplaceAll(m[1], ",", "")
			if v, err := strconv.ParseFloat(clean, 64); err == nil {
				amt = v
			}
		}
	}

	valid := !isDebit && (isCredit || (len(utr) == 12 && amt > 0))
	return ParsedUpiSMS{
		IsCredit: valid,
		UTR:      utr,
		Amount:   amt,
	}
}

func secureTokenMatch(expected, provided string) bool {
	expected = strings.TrimSpace(expected)
	provided = strings.TrimSpace(provided)
	if expected == "" || len(expected) != len(provided) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(expected), []byte(provided)) == 1
}

func extractWebhookToken(r *http.Request) string {
	if t := r.Header.Get("X-Webhook-Token"); t != "" {
		return t
	}
	if auth := r.Header.Get("Authorization"); strings.HasPrefix(strings.ToLower(auth), "bearer ") {
		return strings.TrimSpace(auth[7:])
	}
	return r.URL.Query().Get("token")
}

func (s *Server) handleUpiSmsWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	cfg := s.store.GetSettings()
	if !cfg.UpiAutoVerify {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "UPI auto-verify webhook is disabled in CP"})
		return
	}
	if !secureTokenMatch(cfg.UpiWebhookToken, extractWebhookToken(r)) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid webhook token"})
		return
	}

	var text, title, sender, explicitUTR string
	var explicitAmt float64

	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.Contains(ct, "application/json") {
		var body struct {
			Text    string  `json:"text"`
			Message string  `json:"message"`
			Body    string  `json:"body"`
			Title   string  `json:"title"`
			Sender  string  `json:"sender"`
			From    string  `json:"from"`
			UTR     string  `json:"utr"`
			Amount  float64 `json:"amount"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json payload"})
			return
		}
		text = firstNonEmpty(body.Text, body.Message, body.Body)
		title = body.Title
		sender = firstNonEmpty(body.Sender, body.From)
		explicitUTR = body.UTR
		explicitAmt = body.Amount
	} else {
		_ = r.ParseForm()
		text = firstNonEmpty(r.FormValue("text"), r.FormValue("message"), r.FormValue("body"))
		title = r.FormValue("title")
		sender = firstNonEmpty(r.FormValue("sender"), r.FormValue("from"))
		explicitUTR = r.FormValue("utr")
		if a := r.FormValue("amount"); a != "" {
			explicitAmt, _ = strconv.ParseFloat(strings.ReplaceAll(a, ",", ""), 64)
		}
	}

	combined := strings.TrimSpace(title + " " + text)
	parsed := parseIndianUpiNotification(combined, explicitUTR, explicitAmt)
	if !parsed.IsCredit {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "ignored": true, "reason": "not an incoming UPI credit alert"})
		return
	}
	if parsed.UTR == "" && parsed.Amount <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "could not extract 12-digit UTR or amount from message"})
		return
	}

	entry, matchedPay, err := s.store.ProcessIncomingUpiCredit(parsed.UTR, parsed.Amount, sender, combined)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if matchedPay != nil {
		s.broker.Publish(*matchedPay)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"parsed_utr":    parsed.UTR,
		"parsed_amount": parsed.Amount,
		"matched":       matchedPay != nil,
		"matched_order": entry.MatchedOrderID,
		"credit_log":    entry,
	})
}

func (s *Server) handleAdminTestUpiWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var body struct {
		Text   string `json:"text"`
		Sender string `json:"sender"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	parsed := parseIndianUpiNotification(body.Text, "", 0)
	if !parsed.IsCredit {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Message ignored: debit alert or missing credit/UTR/amount pattern"})
		return
	}
	if parsed.UTR == "" && parsed.Amount <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Could not parse 12-digit UTR or ₹ amount"})
		return
	}
	entry, matchedPay, err := s.store.ProcessIncomingUpiCredit(parsed.UTR, parsed.Amount, firstNonEmpty(body.Sender, "CP-Test"), body.Text)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if matchedPay != nil {
		s.broker.Publish(*matchedPay)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"parsed_utr":    parsed.UTR,
		"parsed_amount": parsed.Amount,
		"matched":       matchedPay != nil,
		"matched_order": entry.MatchedOrderID,
		"credit_log":    entry,
	})
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
