package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

type PayEventBroker struct {
	mu      sync.Mutex
	clients map[string]map[chan string]struct{}
}

func NewPayEventBroker() *PayEventBroker {
	return &PayEventBroker{
		clients: make(map[string]map[chan string]struct{}),
	}
}

func (b *PayEventBroker) Subscribe(payID string) chan string {
	ch := make(chan string, 4)
	b.mu.Lock()
	if b.clients[payID] == nil {
		b.clients[payID] = make(map[chan string]struct{})
	}
	b.clients[payID][ch] = struct{}{}
	b.mu.Unlock()
	return ch
}

func (b *PayEventBroker) Unsubscribe(payID string, ch chan string) {
	b.mu.Lock()
	if subs, ok := b.clients[payID]; ok {
		delete(subs, ch)
		if len(subs) == 0 {
			delete(b.clients, payID)
		}
	}
	b.mu.Unlock()
	close(ch)
}

func (b *PayEventBroker) Publish(p PaymentSession) {
	raw, err := json.Marshal(p)
	if err != nil {
		return
	}
	msg := string(raw)
	b.mu.Lock()
	defer b.mu.Unlock()
	for ch := range b.clients[p.ID] {
		select {
		case ch <- msg:
		default:
		}
	}
}

// handlePayStream streams instant real-time payment updates via Server-Sent Events (SSE)
func (s *Server) handlePayStream(w http.ResponseWriter, r *http.Request) {
	payID := strings.TrimSpace(r.URL.Query().Get("id"))
	if payID == "" {
		http.Error(w, "id required", http.StatusBadRequest)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	ch := s.broker.Subscribe(payID)
	defer s.broker.Unsubscribe(payID, ch)

	// Send initial snapshot immediately
	if p, found := s.store.GetPaymentByID(payID); found {
		if raw, err := json.Marshal(p); err == nil {
			fmt.Fprintf(w, "data: %s\n\n", raw)
			flusher.Flush()
		}
	}

	keepAlive := time.NewTicker(15 * time.Second)
	defer keepAlive.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case msg := <-ch:
			fmt.Fprintf(w, "data: %s\n\n", msg)
			flusher.Flush()
		case <-keepAlive.C:
			fmt.Fprintf(w, ": ping\n\n")
			flusher.Flush()
		}
	}
}
