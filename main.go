package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"context"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
	"strings"
	"time"
)

//go:embed customer.html admin.html pay.html pay_panel.html invoice.html
var uiFS embed.FS

type Server struct {
	store      *VaultStore
	deployer   *AutoDeployer
	broker     *PayEventBroker
	imapObs    *ImapObserver
	sessionKey   []byte
	loginLimiter *RateLimiter
	orderLimiter *RateLimiter
	startedAt    time.Time
}

func main() {
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	dataDir := os.Getenv("DATA_DIR")
	if dataDir == "" {
		dataDir = "./data"
	}
	vaultKey := os.Getenv("VAULT_KEY")

	store, err := NewVaultStore(dataDir, vaultKey)
	if err != nil {
		log.Fatalf("Failed to initialize JSON vault: %v", err)
	}

	broker := NewPayEventBroker()
	imapObs := NewImapObserver(store, broker)
	imapObs.Start()

	sKey := sha256.Sum256(append([]byte("session:"), store.key[:]...))
	srv := &Server{
		store:      store,
		deployer:   NewAutoDeployer(store),
		broker:     broker,
		imapObs:    imapObs,
		sessionKey:   sKey[:],
		loginLimiter: NewRateLimiter(8, 10*time.Minute),
		orderLimiter: NewRateLimiter(25, 5*time.Minute),
		startedAt:    time.Now(),
	}

	go func() {
		_ = store.SaveDailyBackup()
		ticker := time.NewTicker(24 * time.Hour)
		defer ticker.Stop()
		for range ticker.C {
			if err := store.SaveDailyBackup(); err != nil {
				log.Printf("Daily backup error: %v", err)
			}
		}
	}()

	mux := http.NewServeMux()

	// Embedded UI routes
	mux.HandleFunc("/", srv.handleCustomerUI)
	mux.HandleFunc("/cp", srv.handleAdminUI)
	mux.HandleFunc("/pay-panel", srv.handlePayPanelUI)
	mux.HandleFunc("/pay/", srv.handlePayUI)
	mux.HandleFunc("/invoice/", srv.handleInvoiceUI)
	mux.HandleFunc("/healthz", srv.handleHealthz)
	mux.HandleFunc("/manifest.json", srv.handleManifest)
	mux.HandleFunc("/icon.svg", srv.handleAppIcon)

	// Public storefront, Live SSE UPI checkout & Webhooks
	mux.HandleFunc("/api/public/info", srv.handlePublicInfo)
	mux.HandleFunc("/api/public/qr", srv.handleLocalQR)
	mux.HandleFunc("/api/public/product-img/", srv.handleProductImage)
	mux.HandleFunc("/api/public/order", srv.handleCreateOrder)
	mux.HandleFunc("/api/public/order/track", srv.handleTrackOrder)
	mux.HandleFunc("/api/public/coupon/validate", srv.handleValidateCoupon)
	mux.HandleFunc("/api/public/pay/status", srv.handlePayStatus)
	mux.HandleFunc("/api/public/pay/stream", srv.handlePayStream)
	mux.HandleFunc("/api/public/pay/utr", srv.handlePaySubmitUTR)
	mux.HandleFunc("/api/webhook/github", srv.handleGitHubWebhook)
	mux.HandleFunc("/api/webhook/upi-sms", srv.handleUpiSmsWebhook)

	// Sovereign MeeraPay External Merchant API (X-API-Key protected — reuse on any other site!)
	mux.HandleFunc("/api/v1/create-order", srv.handleGatewayCreateOrder)
	mux.HandleFunc("/api/v1/order-status", srv.handleGatewayOrderStatus)

	// Admin Auth APIs
	mux.HandleFunc("/api/admin/login", srv.handleAdminLogin)
	mux.HandleFunc("/api/admin/logout", srv.handleAdminLogout)
	mux.HandleFunc("/api/admin/me", srv.requireAuth(srv.handleAdminMe))

	// Admin Control Panel & Dedicated Payment Panel APIs
	mux.HandleFunc("/api/admin/dashboard", srv.requireAuth(srv.handleDashboard))
	mux.HandleFunc("/api/admin/orders", srv.requireAuth(srv.handleOrders))
	mux.HandleFunc("/api/admin/orders/update", srv.requireAuth(srv.handleOrderUpdate))
	mux.HandleFunc("/api/admin/orders/paylink", srv.requireAuth(srv.handleOrderPayLink))
	mux.HandleFunc("/api/admin/orders/delete", srv.requireAdminOnly(srv.handleOrderDelete))
	mux.HandleFunc("/api/admin/prescription/", srv.requireAuth(srv.handlePrescriptionImage))

	mux.HandleFunc("/api/admin/payments", srv.requireAuth(srv.handlePayments))
	mux.HandleFunc("/api/admin/payments/create", srv.requireAuth(srv.handleAdminCreatePayLink))
	mux.HandleFunc("/api/admin/payments/verify", srv.requireAdminOnly(srv.handlePaymentVerify))
	mux.HandleFunc("/api/admin/payments/reconcile", srv.requireAdminOnly(srv.handlePaymentReconcile))
	mux.HandleFunc("/api/admin/upi/test", srv.requireAuth(srv.handleAdminTestUpiWebhook))

	mux.HandleFunc("/api/admin/refills", srv.requireAuth(srv.handleRefills))
	mux.HandleFunc("/api/admin/refills/action", srv.requireAuth(srv.handleRefillAction))
	mux.HandleFunc("/api/admin/refills/delete", srv.requireAuth(srv.handleRefillDelete))

	mux.HandleFunc("/api/admin/medicines", srv.requireAuth(srv.handleMedicines))
	mux.HandleFunc("/api/admin/medicines/upload", srv.requireAuth(srv.handleProductUpload))
	mux.HandleFunc("/api/admin/medicines/bulk", srv.requireAuth(srv.handleMedicinesBulk))
	mux.HandleFunc("/api/admin/medicines/delete", srv.requireAdminOnly(srv.handleMedicineDelete))
	mux.HandleFunc("/api/admin/categories", srv.requireAdminOnly(srv.handleCategories))
	mux.HandleFunc("/api/admin/ai/scan-product", srv.requireAuth(srv.handleAIScanProduct))
	mux.HandleFunc("/api/admin/products/lookup", srv.requireAuth(srv.handleProductLookup))
	mux.HandleFunc("/api/admin/products/fetch-image", srv.requireAuth(srv.handleProductFetchImage))
	mux.HandleFunc("/api/admin/help/chat", srv.requireAuth(srv.handleAdminHelpChat))
	mux.HandleFunc("/api/admin/coupons", srv.requireAdminOnly(srv.handleAdminCoupons))
	mux.HandleFunc("/api/admin/demo/load", srv.requireAdminOnly(srv.handleDemoLoad))
	mux.HandleFunc("/api/admin/demo/clear", srv.requireAdminOnly(srv.handleDemoClear))

	mux.HandleFunc("/api/admin/settings", srv.requireAdminOnly(srv.handleSettings))
	mux.HandleFunc("/api/admin/invoice", srv.requireAuth(srv.handleAdminInvoice))
	mux.HandleFunc("/api/admin/medicines/seed", srv.requireAuth(srv.handleSeedCatalog))
	mux.HandleFunc("/api/admin/backup", srv.requireAdminOnly(srv.handleBackupDownload))
	mux.HandleFunc("/api/admin/restore", srv.requireAdminOnly(srv.handleBackupRestore))

	// Auto-Deploy Control Panel APIs
	mux.HandleFunc("/api/admin/deploy/status", srv.requireAuth(srv.handleDeployStatus))
	mux.HandleFunc("/api/admin/deploy/trigger", srv.requireAdminOnly(srv.handleDeployTrigger))

	httpSrv := &http.Server{
		Addr:              ":" + port,
		Handler:           withSecurityHeaders(mux),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	go func() {
		log.Printf("Medico v4.0 Production Server running on :%s | Store: / | CP: /cp | Payment Panel: /pay-panel | Health: /healthz", port)
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("HTTP server error: %v", err)
		}
	}()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit
	log.Println("Shutting down Medico cleanly...")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(ctx)
}

func withSecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) signSession(role string, exp int64) string {
	if role != "staff" {
		role = "admin"
	}
	payload := fmt.Sprintf("%s:%d", role, exp)
	mac := hmac.New(sha256.New, s.sessionKey)
	mac.Write([]byte(payload))
	sig := hex.EncodeToString(mac.Sum(nil))
	return base64.RawURLEncoding.EncodeToString([]byte(payload + "|" + sig))
}

func (s *Server) verifySessionRole(token string) (string, bool) {
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return "", false
	}
	parts := strings.Split(string(raw), "|")
	if len(parts) != 2 {
		return "", false
	}
	payload, sig := parts[0], parts[1]
	mac := hmac.New(sha256.New, s.sessionKey)
	mac.Write([]byte(payload))
	expected := hex.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(sig), []byte(expected)) {
		return "", false
	}
	role := "admin"
	var exp int64
	if _, err := fmt.Sscanf(payload, "admin:%d", &exp); err == nil {
		role = "admin"
	} else if _, err := fmt.Sscanf(payload, "staff:%d", &exp); err == nil {
		role = "staff"
	} else {
		return "", false
	}
	return role, time.Now().Unix() < exp
}

func (s *Server) sessionRole(r *http.Request) (string, bool) {
	c, err := r.Cookie("medshop_session")
	if err != nil {
		return "", false
	}
	return s.verifySessionRole(c.Value)
}

func (s *Server) isAdminSession(r *http.Request) bool {
	_, ok := s.sessionRole(r)
	return ok
}

func (s *Server) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := s.sessionRole(r); !ok {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		next(w, r)
	}
}

func (s *Server) requireAdminOnly(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		role, ok := s.sessionRole(r)
		if !ok {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		if role != "admin" {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "owner admin permission required"})
			return
		}
		next(w, r)
	}
}

func (s *Server) handleCustomerUI(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	b, err := uiFS.ReadFile("customer.html")
	if err != nil {
		http.Error(w, "UI missing", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(b)
}

func (s *Server) handleAdminUI(w http.ResponseWriter, r *http.Request) {
	b, err := uiFS.ReadFile("admin.html")
	if err != nil {
		http.Error(w, "Admin UI missing", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(b)
}

func (s *Server) handlePayPanelUI(w http.ResponseWriter, r *http.Request) {
	b, err := uiFS.ReadFile("pay_panel.html")
	if err != nil {
		http.Error(w, "Payment Panel UI missing", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(b)
}

func (s *Server) handlePayUI(w http.ResponseWriter, r *http.Request) {
	b, err := uiFS.ReadFile("pay.html")
	if err != nil {
		http.Error(w, "Payment UI missing", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(b)
}

// Sovereign External Merchant API: POST /api/v1/create-order (X-API-Key auth)
func (s *Server) handleGatewayCreateOrder(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	cfg := s.store.GetSettings()
	if !secureTokenMatch(cfg.GatewayApiKey, r.Header.Get("X-API-Key")) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_api_key"})
		return
	}
	var body struct {
		Amount       float64 `json:"amount"`
		CustomerName string  `json:"customer_name"`
		Phone        string  `json:"phone"`
		OrderID      string  `json:"order_id"`
		Note         string  `json:"note"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	p, err := s.store.CreateStandalonePayment(body.CustomerName, body.Phone, body.OrderID, body.Note, body.Amount)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	scheme := "https"
	if r.TLS == nil && r.Header.Get("X-Forwarded-Proto") != "https" {
		scheme = "http"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"payment_id":     p.ID,
		"order_id":       p.OrderID,
		"amount":         p.Amount,
		"payable_amount": p.Amount,
		"status":         p.Status,
		"expires_at":     p.ExpiresAt,
		"payment_url":    fmt.Sprintf("%s://%s/pay/%s", scheme, r.Host, p.ID),
	})
}

// Sovereign External Merchant API: GET /api/v1/order-status?payment_id=PAY-...
func (s *Server) handleGatewayOrderStatus(w http.ResponseWriter, r *http.Request) {
	cfg := s.store.GetSettings()
	if !secureTokenMatch(cfg.GatewayApiKey, r.Header.Get("X-API-Key")) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_api_key"})
		return
	}
	id := strings.TrimSpace(r.URL.Query().Get("payment_id"))
	if id == "" {
		id = strings.TrimSpace(r.URL.Query().Get("order_id"))
	}
	p, ok := s.store.GetPaymentByID(id)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not_found"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "payment": p})
}

func (s *Server) handleAdminCreatePayLink(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var body struct {
		CustomerName string  `json:"customer_name"`
		Phone        string  `json:"phone"`
		Note         string  `json:"note"`
		Amount       float64 `json:"amount"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	p, err := s.store.CreateStandalonePayment(body.CustomerName, body.Phone, "", body.Note, body.Amount)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "payment": p, "pay_url": "/pay/" + p.ID})
}

func (s *Server) handlePaymentReconcile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var body struct {
		Rows []ReconcileRow `json:"rows"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	count, err := s.store.ReconcilePayments(body.Rows)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "reconciled_count": count})
}

func (s *Server) handleProductImage(w http.ResponseWriter, r *http.Request) {
	name := filepath.Base(strings.TrimPrefix(r.URL.Path, "/api/public/product-img/"))
	if name == "" || name == "." || name == "/" {
		http.NotFound(w, r)
		return
	}
	full := filepath.Join(s.store.dataDir, "products", name)
	http.ServeFile(w, r, full)
}

func (s *Server) handlePublicInfo(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store, private")
	cfg := s.store.GetSettings()
	catalog := s.store.ListMedicines(true)
	writeJSON(w, http.StatusOK, map[string]any{
		"is_admin":             s.isAdminSession(r),
		"shop_name":            cfg.ShopName,
		"tagline":              cfg.Tagline,
		"whatsapp_number":      cfg.WhatsAppNumber,
		"address":              cfg.Address,
		"store_open":           cfg.StoreOpen,
		"delivery_enabled":     cfg.DeliveryEnabled,
		"prescription_enabled": cfg.PrescriptionEnabled,
		"default_lang":         cfg.DefaultLang,
		"upi_enabled":          cfg.UpiEnabled && strings.TrimSpace(cfg.UpiVpa) != "",
		"cod_enabled":          cfg.CodEnabled,
		"delivery_fee":         cfg.DeliveryFee,
		"free_delivery_above":  cfg.FreeDeliveryAbove,
		"categories":           cfg.Categories,
		"catalog":              catalog,
	})
}

func (s *Server) handleCreateOrder(w http.ResponseWriter, r *http.Request) {
	if !s.orderLimiter.Allow(clientIP(r)) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many requests, please wait a minute"})
		return
	}
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	cfg := s.store.GetSettings()
	if !cfg.StoreOpen {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "store is currently closed"})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 4<<20)
	if err := r.ParseMultipartForm(4 << 20); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid or oversized upload (max 4MB)"})
		return
	}

	name := strings.TrimSpace(r.FormValue("customer_name"))
	phone := strings.TrimSpace(r.FormValue("phone"))
	address := strings.TrimSpace(r.FormValue("address"))
	notes := strings.TrimSpace(r.FormValue("notes"))
	payMethod := strings.TrimSpace(r.FormValue("payment_method"))
	itemsJSON := r.FormValue("items")

	if name == "" || phone == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "name and phone are required"})
		return
	}

	var items []OrderItem
	if itemsJSON != "" {
		_ = json.Unmarshal([]byte(itemsJSON), &items)
	}

	var imgFilename string
	file, header, err := r.FormFile("prescription")
	if err == nil {
		defer file.Close()
		if !cfg.PrescriptionEnabled {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "prescription uploads are disabled"})
			return
		}
		ext := strings.ToLower(filepath.Ext(header.Filename))
		if ext != ".jpg" && ext != ".jpeg" && ext != ".png" && ext != ".webp" {
			ext = ".jpg"
		}
		imgBytes, readErr := io.ReadAll(io.LimitReader(file, 3<<20))
		if readErr != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "failed to read image"})
			return
		}
		imgFilename = randomID("RX") + ext
		imgPath := filepath.Join(s.store.dataDir, "prescriptions", imgFilename)
		if writeErr := atomicWriteFile(imgPath, imgBytes, 0600); writeErr != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to save prescription"})
			return
		}
	}

	if imgFilename == "" && len(items) == 0 && notes == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "upload prescription, select items, or add medicine notes"})
		return
	}

	catalog := s.store.ListMedicines(false)
	catMap := make(map[string]Medicine, len(catalog))
	for _, m := range catalog {
		catMap[m.ID] = m
	}

	var subtotal float64
	needsRx := false
	verifiedItems := make([]OrderItem, 0, len(items))
	for _, it := range items {
		if it.Qty <= 0 {
			continue
		}
		if m, ok := catMap[it.MedID]; ok {
			price := m.SalePrice
			if price <= 0 {
				price = m.MRP
			}
			subtotal += price * float64(it.Qty)
			if m.RequiresRx {
				needsRx = true
			}
			verifiedItems = append(verifiedItems, OrderItem{
				MedID:      m.ID,
				Name:       m.Name,
				PackSize:   m.PackSize,
				Qty:        it.Qty,
				MRP:        m.MRP,
				SalePrice:  price,
				RequiresRx: m.RequiresRx,
			})
		}
	}

	if needsRx && imgFilename == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "prescription photo is required for Rx medicines in your cart"})
		return
	}

	delFee := 0.0
	if subtotal > 0 && cfg.DeliveryFee > 0 {
		if cfg.FreeDeliveryAbove <= 0 || subtotal < cfg.FreeDeliveryAbove {
			delFee = cfg.DeliveryFee
		}
	}
	couponCode := strings.ToUpper(strings.TrimSpace(r.FormValue("coupon_code")))
	discAmt := 0.0
	if couponCode != "" && subtotal > 0 {
		if _, d, err := s.store.ValidateCoupon(couponCode, subtotal, true); err == nil {
			discAmt = d
		} else {
			couponCode = ""
		}
	}
	total := subtotal + delFee - discAmt
	if total < 0 {
		total = 0
	}

	if payMethod != "upi" && payMethod != "cod" {
		payMethod = "cod"
	}

	order, pay, err := s.store.AddOrderWithPayment(Order{
		CustomerName:    name,
		Phone:           phone,
		Address:         address,
		Notes:           notes,
		PrescriptionImg: imgFilename,
		Items:           verifiedItems,
		Subtotal:        subtotal,
		DeliveryFee:     delFee,
		CouponCode:      couponCode,
		DiscountAmount:  discAmt,
		BillAmount:      total,
		PaymentMethod:   payMethod,
		Status:          "pending",
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not save order"})
		return
	}

	resp := map[string]any{"ok": true, "order": order}
	if pay != nil {
		resp["payment_id"] = pay.ID
		resp["pay_url"] = "/pay/" + pay.ID
	}
	writeJSON(w, http.StatusCreated, resp)
}

func (s *Server) handleTrackOrder(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "order id required"})
		return
	}
	ord, ok := s.store.GetOrderByID(id)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "order not found"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id":             ord.ID,
		"customer_name":  ord.CustomerName,
		"status":         ord.Status,
		"payment_method": ord.PaymentMethod,
		"payment_status": ord.PaymentStatus,
		"payment_id":     ord.PaymentID,
		"utr":            ord.UTR,
		"bill_amount":    ord.BillAmount,
		"items":          ord.Items,
		"created_at":     ord.CreatedAt,
		"updated_at":     ord.UpdatedAt,
	})
}

func buildUpiURI(p PaymentSession, mcc string) string {
	q := url.Values{}
	q.Set("pa", p.UpiVpa)
	q.Set("pn", p.MerchantName)
	q.Set("am", fmt.Sprintf("%.2f", p.Amount))
	q.Set("cu", "INR")
	q.Set("tr", p.ID)
	q.Set("tn", fmt.Sprintf("%s %s", p.MerchantName, p.OrderID))
	if m := strings.TrimSpace(mcc); m != "" {
		q.Set("mc", m)
	}
	return "upi://pay?" + strings.ReplaceAll(q.Encode(), "+", "%20")
}

func (s *Server) handlePayStatus(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	p, ok := s.store.GetPaymentByID(id)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "payment session not found"})
		return
	}
	cfg := s.store.GetSettings()
	rem := p.ExpiresAt - time.Now().Unix()
	if rem < 0 {
		rem = 0
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"payment":           p,
		"upi_uri":           buildUpiURI(p, cfg.UpiMcc),
		"remaining_seconds": rem,
		"shop_name":         cfg.ShopName,
		"whatsapp_number":   cfg.WhatsAppNumber,
		"auto_match":        cfg.UpiAutoVerify && cfg.UpiAutoMatchAmount,
	})
}

func (s *Server) handlePaySubmitUTR(w http.ResponseWriter, r *http.Request) {
	if !s.orderLimiter.Allow(clientIP(r)) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many attempts, wait a moment"})
		return
	}
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var body struct {
		PaymentID string `json:"payment_id"`
		UTR       string `json:"utr"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	p, err := s.store.SubmitUTR(strings.TrimSpace(body.PaymentID), strings.TrimSpace(body.UTR))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	s.broker.Publish(p)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "payment": p})
}

func (s *Server) handleAdminLogin(w http.ResponseWriter, r *http.Request) {
	if !s.loginLimiter.Allow(clientIP(r)) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many login attempts, try again in 10 minutes"})
		return
	}
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var body struct {
		Pin string `json:"pin"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request"})
		return
	}
	pin := strings.TrimSpace(body.Pin)
	role := ""
	if s.store.VerifyAdminPin(pin) {
		role = "admin"
	} else if s.store.VerifyStaffPin(pin) {
		role = "staff"
	} else {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid pin"})
		return
	}
	exp := time.Now().Add(7 * 24 * time.Hour).Unix()
	http.SetCookie(w, &http.Cookie{
		Name:     "medshop_session",
		Value:    s.signSession(role, exp),
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   7 * 24 * 3600,
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "role": role})
}

func (s *Server) handleAdminLogout(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: "medshop_session", Value: "", Path: "/", HttpOnly: true, MaxAge: -1})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleAdminMe(w http.ResponseWriter, r *http.Request) {
	role, _ := s.sessionRole(r)
	writeJSON(w, http.StatusOK, map[string]any{"authenticated": true, "role": role})
}

func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request) {
	role, _ := s.sessionRole(r)
	isOwner := role == "admin"
	orders := s.store.ListOrders()
	payments := s.store.ListPayments()
	upiInbox := s.store.ListUpiInbox()
	refills := s.store.ListRefills()
	meds := s.store.ListMedicines(false)
	cfg := s.store.GetSettings()

	today := time.Now()
	todayPrefix := today.Format("2006-01-02")
	monthPrefix := today.Format("2006-01")
	dueCutoff := today.AddDate(0, 0, 3).Format("2006-01-02")
	expiryCutoff := today.AddDate(0, 0, 60).Format("2006-01-02")

	pendingOrders := 0
	for _, o := range orders {
		if o.Status == "pending" || o.Status == "billed" {
			pendingOrders++
		}
	}

	pendingPayments, verifiedCount, autoVerifiedCount := 0, 0, 0
	todayAmt, monthAmt := 0.0, 0.0
	todayCnt, monthCnt := 0, 0
	for _, p := range payments {
		if p.Status == "submitted" || (p.Status == "pending" && today.Unix() <= p.ExpiresAt) {
			pendingPayments++
		}
		if p.Status == "verified" {
			verifiedCount++
			if strings.HasPrefix(p.VerifiedBy, "auto-") {
				autoVerifiedCount++
			}
			if strings.HasPrefix(p.UpdatedAt, todayPrefix) {
				todayAmt += p.Amount
				todayCnt++
			}
			if strings.HasPrefix(p.UpdatedAt, monthPrefix) {
				monthAmt += p.Amount
				monthCnt++
			}
		}
	}

	dueRefills := 0
	for _, rf := range refills {
		if rf.Active && rf.NextDueDate != "" && rf.NextDueDate <= dueCutoff {
			dueRefills++
		}
	}
	expiringMeds, lowStock := 0, 0
	for _, m := range meds {
		if m.ExpiryDate != "" && m.ExpiryDate <= expiryCutoff {
			expiringMeds++
		}
		if m.Qty <= 5 {
			lowStock++
		}
	}

	if !isOwner {
		cfg.UpiWebhookToken = ""
		cfg.GatewayApiKey = ""
		cfg.GitWebhookSecret = ""
		cfg.ImapAppPass = ""
		cfg.GeminiApiKey = ""
		todayAmt = 0
		monthAmt = 0
		payments = []PaymentSession{}
		upiInbox = []UpiCreditLog{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"stats": map[string]any{
			"pending_orders":      pendingOrders,
			"total_orders":        len(orders),
			"pending_payments":    pendingPayments,
			"verified_payments":   verifiedCount,
			"auto_verified_count": autoVerifiedCount,
			"today_collection":    todayAmt,
			"today_count":         todayCnt,
			"month_collection":    monthAmt,
			"month_count":         monthCnt,
			"due_refills":         dueRefills,
			"total_refills":       len(refills),
			"expiring_meds":       expiringMeds,
			"low_stock":           lowStock,
			"total_meds":          len(meds),
		},
		"settings": map[string]any{
			"shop_name":             cfg.ShopName,
			"tagline":               cfg.Tagline,
			"whatsapp_number":       cfg.WhatsAppNumber,
			"address":               cfg.Address,
			"dl_number":             cfg.DLNumber,
			"gstin":                 cfg.GSTIN,
			"store_open":            cfg.StoreOpen,
			"delivery_enabled":      cfg.DeliveryEnabled,
			"prescription_enabled":  cfg.PrescriptionEnabled,
			"encryption_enabled":    cfg.EncryptionEnabled,
			"auto_backup_enabled":   cfg.AutoBackupEnabled,
			"default_refill_days":   cfg.DefaultRefillDays,
			"default_lang":          cfg.DefaultLang,
			"upi_enabled":           cfg.UpiEnabled,
			"cod_enabled":           cfg.CodEnabled,
			"upi_vpa":               cfg.UpiVpa,
			"upi_merchant_name":     cfg.UpiMerchantName,
			"upi_timer_mins":        cfg.UpiTimerMins,
			"upi_auto_verify":       cfg.UpiAutoVerify,
			"upi_auto_match_amount": cfg.UpiAutoMatchAmount,
			"upi_webhook_token":     cfg.UpiWebhookToken,
			"gateway_api_key":       cfg.GatewayApiKey,
			"imap_enabled":          cfg.ImapEnabled,
			"imap_host":             cfg.ImapHost,
			"imap_email":            cfg.ImapEmail,
			"imap_has_pass":         cfg.ImapAppPass != "",
			"delivery_fee":          cfg.DeliveryFee,
			"free_delivery_above":   cfg.FreeDeliveryAbove,
			"git_auto_deploy":       cfg.GitAutoDeploy,
			"git_repo_dir":          cfg.GitRepoDir,
			"git_branch":            cfg.GitBranch,
			"git_binary_path":       cfg.GitBinaryPath,
			"git_webhook_secret":    cfg.GitWebhookSecret,
			"upi_mcc":               cfg.UpiMcc,
			"categories":            cfg.Categories,
			"staff_name":            cfg.StaffName,
			"staff_enabled":         cfg.StaffPinHash != "",
		},
		"role":        role,
		"coupons":     cfg.Coupons,
		"imap_status": s.imapObs.GetStatus(),
		"deploy":      s.deployer.GetStatus(),
		"orders":      orders,
		"payments":    payments,
		"upi_inbox":   upiInbox,
		"refills":     refills,
		"medicines":   meds,
	})
}

func (s *Server) handleOrders(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.store.ListOrders())
}

func (s *Server) handleOrderUpdate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var body struct {
		ID         string   `json:"id"`
		Status     string   `json:"status"`
		BillAmount *float64 `json:"bill_amount"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	ord, err := s.store.UpdateOrder(body.ID, body.Status, body.BillAmount)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, ord)
}

func (s *Server) handleOrderPayLink(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var body struct {
		OrderID string `json:"order_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	p, err := s.store.CreatePaymentForOrder(body.OrderID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "payment": p, "pay_url": "/pay/" + p.ID})
}

func (s *Server) handleOrderDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var body struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if err := s.store.DeleteOrder(body.ID); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handlePayments(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.store.ListPayments())
}

func (s *Server) handlePaymentVerify(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var body struct {
		ID     string `json:"id"`
		Action string `json:"action"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	p, err := s.store.VerifyPayment(body.ID, body.Action)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	s.broker.Publish(p)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "payment": p})
}

func (s *Server) handlePrescriptionImage(w http.ResponseWriter, r *http.Request) {
	name := filepath.Base(strings.TrimPrefix(r.URL.Path, "/api/admin/prescription/"))
	if name == "" || name == "." || name == "/" {
		http.NotFound(w, r)
		return
	}
	full := filepath.Join(s.store.dataDir, "prescriptions", name)
	http.ServeFile(w, r, full)
}

func (s *Server) handleRefills(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		writeJSON(w, http.StatusOK, s.store.ListRefills())
		return
	}
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var rec RefillRecord
	if err := json.NewDecoder(r.Body).Decode(&rec); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if strings.TrimSpace(rec.PatientName) == "" || strings.TrimSpace(rec.Phone) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "patient_name and phone are required"})
		return
	}
	saved, err := s.store.SaveRefill(rec)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) handleRefillAction(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var body struct {
		ID     string `json:"id"`
		Action string `json:"action"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	rec, err := s.store.MarkRefillAction(body.ID, body.Action)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

func (s *Server) handleRefillDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var body struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if err := s.store.DeleteRefill(body.ID); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleMedicines(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		writeJSON(w, http.StatusOK, s.store.ListMedicines(false))
		return
	}
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var m Medicine
	if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if strings.TrimSpace(m.Name) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "medicine name required"})
		return
	}
	saved, err := s.store.SaveMedicine(m)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) handleProductUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
	if err := r.ParseMultipartForm(2 << 20); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "image too large (max 2MB)"})
		return
	}
	file, header, err := r.FormFile("image")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "image file required"})
		return
	}
	defer file.Close()
	ext := strings.ToLower(filepath.Ext(header.Filename))
	if ext != ".jpg" && ext != ".jpeg" && ext != ".png" && ext != ".webp" {
		ext = ".jpg"
	}
	imgBytes, err := io.ReadAll(io.LimitReader(file, 2<<20))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "read failed"})
		return
	}
	fname := randomID("PRD") + ext
	if err := atomicWriteFile(filepath.Join(s.store.dataDir, "products", fname), imgBytes, 0644); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "save failed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"ok": "true", "image_file": fname})
}

func (s *Server) handleMedicineDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var body struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if err := s.store.DeleteMedicine(body.ID); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var body struct {
		ShopName            *string  `json:"shop_name"`
		Tagline             *string  `json:"tagline"`
		WhatsAppNumber      *string  `json:"whatsapp_number"`
		Address             *string  `json:"address"`
		DLNumber            *string  `json:"dl_number"`
		GSTIN               *string  `json:"gstin"`
		StoreOpen           *bool    `json:"store_open"`
		DeliveryEnabled     *bool    `json:"delivery_enabled"`
		PrescriptionEnabled *bool    `json:"prescription_enabled"`
		EncryptionEnabled   *bool    `json:"encryption_enabled"`
		AutoBackupEnabled   *bool    `json:"auto_backup_enabled"`
		DefaultRefillDays   *int     `json:"default_refill_days"`
		DefaultLang         *string  `json:"default_lang"`
		UpiEnabled          *bool    `json:"upi_enabled"`
		CodEnabled          *bool    `json:"cod_enabled"`
		UpiVpa              *string  `json:"upi_vpa"`
		UpiMerchantName     *string  `json:"upi_merchant_name"`
		UpiTimerMins        *int     `json:"upi_timer_mins"`
		UpiAutoVerify       *bool    `json:"upi_auto_verify"`
		UpiAutoMatchAmount  *bool    `json:"upi_auto_match_amount"`
		UpiWebhookToken     *string  `json:"upi_webhook_token"`
		ImapEnabled         *bool    `json:"imap_enabled"`
		ImapHost            *string  `json:"imap_host"`
		ImapEmail           *string  `json:"imap_email"`
		ImapAppPass         *string  `json:"imap_app_pass"`
		DeliveryFee         *float64 `json:"delivery_fee"`
		FreeDeliveryAbove   *float64 `json:"free_delivery_above"`
		GitAutoDeploy       *bool    `json:"git_auto_deploy"`
		GitRepoDir          *string  `json:"git_repo_dir"`
		GitBranch           *string  `json:"git_branch"`
		GitBinaryPath       *string  `json:"git_binary_path"`
		GitWebhookSecret    *string  `json:"git_webhook_secret"`
		GeminiApiKey        *string  `json:"gemini_api_key"`
		NewPin              string   `json:"new_pin"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	cfg, err := s.store.UpdateSettings(func(c *ShopSettings) {
		if body.ShopName != nil {
			c.ShopName = strings.TrimSpace(*body.ShopName)
		}
		if body.Tagline != nil {
			c.Tagline = strings.TrimSpace(*body.Tagline)
		}
		if body.WhatsAppNumber != nil {
			c.WhatsAppNumber = strings.TrimSpace(*body.WhatsAppNumber)
		}
		if body.Address != nil {
			c.Address = strings.TrimSpace(*body.Address)
		}
		if body.DLNumber != nil {
			c.DLNumber = strings.TrimSpace(*body.DLNumber)
		}
		if body.GSTIN != nil {
			c.GSTIN = strings.TrimSpace(*body.GSTIN)
		}
		if body.StoreOpen != nil {
			c.StoreOpen = *body.StoreOpen
		}
		if body.DeliveryEnabled != nil {
			c.DeliveryEnabled = *body.DeliveryEnabled
		}
		if body.PrescriptionEnabled != nil {
			c.PrescriptionEnabled = *body.PrescriptionEnabled
		}
		if body.EncryptionEnabled != nil {
			c.EncryptionEnabled = *body.EncryptionEnabled
		}
		if body.AutoBackupEnabled != nil {
			c.AutoBackupEnabled = *body.AutoBackupEnabled
		}
		if body.DefaultRefillDays != nil {
			c.DefaultRefillDays = *body.DefaultRefillDays
		}
		if body.DefaultLang != nil && (*body.DefaultLang == "en" || *body.DefaultLang == "hi") {
			c.DefaultLang = *body.DefaultLang
		}
		if body.UpiEnabled != nil {
			c.UpiEnabled = *body.UpiEnabled
		}
		if body.CodEnabled != nil {
			c.CodEnabled = *body.CodEnabled
		}
		if body.UpiVpa != nil {
			c.UpiVpa = strings.TrimSpace(*body.UpiVpa)
		}
		if body.UpiMerchantName != nil {
			c.UpiMerchantName = strings.TrimSpace(*body.UpiMerchantName)
		}
		if body.UpiTimerMins != nil {
			c.UpiTimerMins = *body.UpiTimerMins
		}
		if body.UpiAutoVerify != nil {
			c.UpiAutoVerify = *body.UpiAutoVerify
		}
		if body.UpiAutoMatchAmount != nil {
			c.UpiAutoMatchAmount = *body.UpiAutoMatchAmount
		}
		if body.UpiWebhookToken != nil && strings.TrimSpace(*body.UpiWebhookToken) != "" {
			c.UpiWebhookToken = strings.TrimSpace(*body.UpiWebhookToken)
		}
		if body.ImapEnabled != nil {
			c.ImapEnabled = *body.ImapEnabled
		}
		if body.ImapHost != nil && strings.TrimSpace(*body.ImapHost) != "" {
			c.ImapHost = strings.TrimSpace(*body.ImapHost)
		}
		if body.ImapEmail != nil {
			c.ImapEmail = strings.TrimSpace(*body.ImapEmail)
		}
		if body.ImapAppPass != nil && strings.TrimSpace(*body.ImapAppPass) != "" {
			c.ImapAppPass = strings.TrimSpace(*body.ImapAppPass)
		}
		if body.DeliveryFee != nil {
			c.DeliveryFee = *body.DeliveryFee
		}
		if body.FreeDeliveryAbove != nil {
			c.FreeDeliveryAbove = *body.FreeDeliveryAbove
		}
		if body.GitAutoDeploy != nil {
			c.GitAutoDeploy = *body.GitAutoDeploy
		}
		if body.GitRepoDir != nil {
			c.GitRepoDir = strings.TrimSpace(*body.GitRepoDir)
		}
		if body.GitBranch != nil {
			c.GitBranch = strings.TrimSpace(*body.GitBranch)
		}
		if body.GitBinaryPath != nil {
			c.GitBinaryPath = strings.TrimSpace(*body.GitBinaryPath)
		}
		if body.GitWebhookSecret != nil && strings.TrimSpace(*body.GitWebhookSecret) != "" {
			c.GitWebhookSecret = strings.TrimSpace(*body.GitWebhookSecret)
		}
		if body.GeminiApiKey != nil && strings.TrimSpace(*body.GeminiApiKey) != "" {
			c.GeminiApiKey = strings.TrimSpace(*body.GeminiApiKey)
		}
		if len(strings.TrimSpace(body.NewPin)) >= 4 {
			c.AdminPinHash = hashPin(c.AdminPinSalt, strings.TrimSpace(body.NewPin))
		}
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                 true,
		"encryption_enabled": cfg.EncryptionEnabled,
		"store_open":         cfg.StoreOpen,
		"upi_enabled":        cfg.UpiEnabled,
		"upi_auto_verify":    cfg.UpiAutoVerify,
		"imap_enabled":       cfg.ImapEnabled,
		"git_auto_deploy":    cfg.GitAutoDeploy,
	})
}

func (s *Server) handleBackupDownload(w http.ResponseWriter, r *http.Request) {
	zipBytes, err := s.store.CreateBackupZip()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "backup failed"})
		return
	}
	fname := fmt.Sprintf("meera-medicose-vault-%s.zip", time.Now().Format("20060102-1504"))
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", "attachment; filename="+fname)
	_, _ = w.Write(zipBytes)
}

func (s *Server) handleInvoiceUI(w http.ResponseWriter, r *http.Request) {
	b, err := uiFS.ReadFile("invoice.html")
	if err != nil {
		http.Error(w, "Invoice UI missing", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(b)
}

func (s *Server) handleAdminInvoice(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	ord, ok := s.store.GetOrderByID(id)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "order not found"})
		return
	}
	cfg := s.store.GetSettings()
	writeJSON(w, http.StatusOK, map[string]any{
		"order": ord,
		"shop": map[string]string{
			"shop_name":       cfg.ShopName,
			"address":         cfg.Address,
			"dl_number":       cfg.DLNumber,
			"gstin":           cfg.GSTIN,
			"whatsapp_number": cfg.WhatsAppNumber,
		},
	})
}

func (s *Server) handleSeedCatalog(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	added, err := s.store.SeedStarterCatalog()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "added": added})
}

func (s *Server) handleBackupRestore(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 25<<20)
	if err := r.ParseMultipartForm(25 << 20); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "zip file too large or invalid"})
		return
	}
	file, _, err := r.FormFile("backup")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "backup zip file required"})
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 25<<20))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "failed to read zip"})
		return
	}
	n, err := s.store.RestoreBackupZip(data)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "restored_files": n})
}

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	cfg := s.store.GetSettings()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"app":          "Medico",
		"version":      "4.3.0",
		"shop_name":    cfg.ShopName,
		"uptime_sec":   int64(time.Since(s.startedAt).Seconds()),
		"alloc_mb":     fmt.Sprintf("%.2f", float64(ms.Alloc)/(1024*1024)),
		"goroutines":   runtime.NumGoroutine(),
		"vault_locked": cfg.EncryptionEnabled,
	})
}

func (s *Server) handleManifest(w http.ResponseWriter, r *http.Request) {
	cfg := s.store.GetSettings()
	name := cfg.ShopName
	if name == "" {
		name = "Meera Medicose"
	}
	w.Header().Set("Content-Type", "application/manifest+json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"name":             name,
		"short_name":       "Medico",
		"start_url":        "/",
		"display":          "standalone",
		"background_color": "#f1f5f9",
		"theme_color":      "#0f766e",
		"icons": []map[string]string{
			{"src": "/icon.svg", "sizes": "any", "type": "image/svg+xml"},
		},
	})
}

func (s *Server) handleAppIcon(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = w.Write([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 128 128"><rect width="128" height="128" rx="28" fill="#0f766e"/><path d="M54 28h20v26h26v20H74v26H54V74H28V54h26z" fill="#ffffff"/></svg>`))
}

func (s *Server) handleMedicinesBulk(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var body struct {
		Items []struct {
			Medicine
			ImageURL string `json:"image_url"`
		} `json:"items"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if len(body.Items) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "no products provided"})
		return
	}
	meds := make([]Medicine, 0, len(body.Items))
	downloaded := 0
	for _, row := range body.Items {
		m := row.Medicine
		if m.ImageFile == "" && strings.TrimSpace(row.ImageURL) != "" {
			if fname, err := downloadAndCacheProductImage(s.store.dataDir, row.ImageURL); err == nil {
				m.ImageFile = fname
				downloaded++
			}
		}
		meds = append(meds, m)
	}
	imp, skip, err := s.store.BulkSaveMedicines(meds)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "imported": imp, "skipped": skip, "images_cached": downloaded})
}

func (s *Server) handleCategories(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var body struct {
		Action  string `json:"action"`
		Name    string `json:"name"`
		NewName string `json:"new_name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	cats, err := s.store.ManageCategory(body.Action, body.Name, body.NewName)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "categories": cats})
}

func (s *Server) handleValidateCoupon(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var body struct {
		Code     string  `json:"code"`
		Subtotal float64 `json:"subtotal"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	cp, disc, err := s.store.ValidateCoupon(body.Code, body.Subtotal, false)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "code": cp.Code, "discount": disc, "note": cp.Note})
}

func (s *Server) handleAdminCoupons(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var body struct {
		Action string `json:"action"`
		Coupon Coupon `json:"coupon"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	list, err := s.store.ManageCoupon(body.Action, body.Coupon)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "coupons": list})
}

func (s *Server) handleDemoLoad(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	counts, err := s.store.LoadFullDemoPack()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "counts": counts})
}

func (s *Server) handleDemoClear(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	removed, err := s.store.ClearDemoData()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "removed": removed})
}
