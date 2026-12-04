package main

import (
	"bufio"
	"crypto/tls"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"
)

type ImapStatus struct {
	Enabled    bool   `json:"enabled"`
	LastCheck  string `json:"last_check"`
	LastError  string `json:"last_error"`
	LastParsed int    `json:"last_parsed"`
}

type ImapObserver struct {
	mu     sync.Mutex
	store  *VaultStore
	broker *PayEventBroker
	status ImapStatus
	seen   map[string]struct{}
}

func NewImapObserver(store *VaultStore, broker *PayEventBroker) *ImapObserver {
	return &ImapObserver{
		store:  store,
		broker: broker,
		seen:   make(map[string]struct{}),
	}
}

func (o *ImapObserver) GetStatus() ImapStatus {
	o.mu.Lock()
	defer o.mu.Unlock()
	cfg := o.store.GetSettings()
	st := o.status
	st.Enabled = cfg.ImapEnabled
	return st
}

func (o *ImapObserver) Start() {
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for range ticker.C {
			cfg := o.store.GetSettings()
			if !cfg.ImapEnabled || cfg.ImapEmail == "" || cfg.ImapAppPass == "" {
				continue
			}
			o.pollOnce(cfg)
		}
	}()
}

func (o *ImapObserver) setStatus(errStr string, count int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.status.LastCheck = time.Now().Format(time.RFC3339)
	o.status.LastError = errStr
	o.status.LastParsed = count
}

func imapQuote(s string) string {
	s = strings.ReplaceAll(s, "\\", "\\\\")
	s = strings.ReplaceAll(s, "\"", "\\\"")
	return "\"" + s + "\""
}

func readUntilTag(r *bufio.Reader, tag string) ([]string, error) {
	var lines []string
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return lines, err
		}
		line = strings.TrimRight(line, "\r\n")
		lines = append(lines, line)
		if strings.HasPrefix(line, tag+" ") {
			if strings.HasPrefix(line, tag+" OK") {
				return lines, nil
			}
			return lines, fmt.Errorf("imap command failed: %s", line)
		}
	}
}

// pollOnce connects to IMAP over TLS (e.g. imap.gmail.com:993) using pure Go stdlib,
// checks UNSEEN emails, parses Indian bank UPI credit alerts, and auto-verifies matching payments.
func (o *ImapObserver) pollOnce(cfg ShopSettings) {
	host := strings.TrimSpace(cfg.ImapHost)
	if host == "" {
		host = "imap.gmail.com:993"
	}
	if !strings.Contains(host, ":") {
		host += ":993"
	}
	serverName, _, _ := net.SplitHostPort(host)

	dialer := &net.Dialer{Timeout: 12 * time.Second}
	conn, err := tls.DialWithDialer(dialer, "tcp", host, &tls.Config{ServerName: serverName, MinVersion: tls.VersionTLS12})
	if err != nil {
		o.setStatus("connect failed: "+err.Error(), 0)
		return
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(25 * time.Second))

	r := bufio.NewReader(conn)
	// Read server greeting
	if _, err := r.ReadString('\n'); err != nil {
		o.setStatus("greeting failed: "+err.Error(), 0)
		return
	}

	send := func(tag, cmd string) ([]string, error) {
		if _, err := fmt.Fprintf(conn, "%s %s\r\n", tag, cmd); err != nil {
			return nil, err
		}
		return readUntilTag(r, tag)
	}

	if _, err := send("A1", fmt.Sprintf("LOGIN %s %s", imapQuote(cfg.ImapEmail), imapQuote(cfg.ImapAppPass))); err != nil {
		o.setStatus("login failed (use Gmail App Password)", 0)
		return
	}
	defer send("A9", "LOGOUT")

	if _, err := send("A2", "EXAMINE INBOX"); err != nil {
		o.setStatus("examine inbox failed", 0)
		return
	}

	lines, err := send("A3", "SEARCH UNSEEN")
	if err != nil {
		o.setStatus("search failed", 0)
		return
	}

	var ids []string
	for _, l := range lines {
		if strings.HasPrefix(l, "* SEARCH") {
			parts := strings.Fields(strings.TrimPrefix(l, "* SEARCH"))
			ids = append(ids, parts...)
		}
	}

	// Check at most the latest 10 unseen emails to stay ultra-light on 1 GB VPS
	if len(ids) > 10 {
		ids = ids[len(ids)-10:]
	}

	parsedCount := 0
	for idx, id := range ids {
		o.mu.Lock()
		_, already := o.seen[id]
		o.mu.Unlock()
		if already {
			continue
		}

		tag := fmt.Sprintf("F%d", idx+1)
		fetchLines, fErr := send(tag, fmt.Sprintf("FETCH %s (BODY.PEEK[HEADER.FIELDS (FROM SUBJECT)] BODY.PEEK[TEXT]<0.2048>)", id))
		if fErr != nil {
			continue
		}
		rawBody := strings.Join(fetchLines, " ")
		parsed := parseIndianUpiNotification(rawBody, "", 0)
		if parsed.IsCredit && (parsed.UTR != "" || parsed.Amount > 0) {
			_, matchedPay, pErr := o.store.ProcessIncomingUpiCredit(parsed.UTR, parsed.Amount, "Gmail-IMAP", rawBody)
			if pErr == nil {
				parsedCount++
				if matchedPay != nil {
					o.broker.Publish(*matchedPay)
				}
			}
		}

		o.mu.Lock()
		if len(o.seen) > 500 {
			o.seen = make(map[string]struct{})
		}
		o.seen[id] = struct{}{}
		o.mu.Unlock()
	}

	o.setStatus("", parsedCount)
}
