package main

import (
	"archive/zip"
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

var vaultMagic = []byte("MEDVAULT1")

type ShopSettings struct {
	ShopName            string  `json:"shop_name"`
	Tagline             string  `json:"tagline"`
	WhatsAppNumber      string  `json:"whatsapp_number"`
	Address             string  `json:"address"`
	DLNumber            string  `json:"dl_number"`
	GSTIN               string  `json:"gstin"`
	StoreOpen           bool    `json:"store_open"`
	DeliveryEnabled     bool    `json:"delivery_enabled"`
	PrescriptionEnabled bool    `json:"prescription_enabled"`
	EncryptionEnabled   bool    `json:"encryption_enabled"`
	AutoBackupEnabled   bool    `json:"auto_backup_enabled"`
	DefaultRefillDays   int     `json:"default_refill_days"`
	DefaultLang         string  `json:"default_lang"`
	// Sovereign Self-Hosted MeeraPay UPI Gateway settings
	UpiEnabled         bool    `json:"upi_enabled"`
	CodEnabled         bool    `json:"cod_enabled"`
	UpiVpa             string  `json:"upi_vpa"`
	UpiMcc             string  `json:"upi_mcc"`
	UpiMerchantName    string  `json:"upi_merchant_name"`
	UpiTimerMins       int     `json:"upi_timer_mins"`
	UpiAutoVerify      bool    `json:"upi_auto_verify"`
	UpiAutoMatchAmount bool    `json:"upi_auto_match_amount"`
	UpiWebhookToken    string  `json:"upi_webhook_token"`
	GatewayApiKey      string  `json:"gateway_api_key"`
	// Channel 2: Gmail / Bank-Email IMAP Auto-Verifier
	ImapEnabled        bool    `json:"imap_enabled"`
	ImapHost           string  `json:"imap_host"`
	ImapEmail          string  `json:"imap_email"`
	ImapAppPass        string  `json:"imap_app_pass"`
	DeliveryFee        float64 `json:"delivery_fee"`
	FreeDeliveryAbove  float64 `json:"free_delivery_above"`
	// GitHub Auto-Build & Deploy controls
	GitAutoDeploy    bool   `json:"git_auto_deploy"`
	GitRepoDir       string `json:"git_repo_dir"`
	GitBranch        string `json:"git_branch"`
	GitBinaryPath    string `json:"git_binary_path"`
	GitWebhookSecret string `json:"git_webhook_secret"`
	AdminPinSalt     string `json:"admin_pin_salt"`
	Categories       []string `json:"categories"`
	GeminiApiKey     string   `json:"gemini_api_key"`
	AdminPinHash     string   `json:"admin_pin_hash"`
	StaffName        string   `json:"staff_name"`
	StaffPinSalt     string   `json:"staff_pin_salt"`
	StaffPinHash     string   `json:"staff_pin_hash"`
	Coupons          []Coupon `json:"coupons"`
	UpdatedAt        string   `json:"updated_at"`
}

type Coupon struct {
	Code        string  `json:"code"`
	Type        string  `json:"type"` // percent, flat
	Value       float64 `json:"value"`
	MinOrder    float64 `json:"min_order"`
	MaxDiscount float64 `json:"max_discount"`
	Active      bool    `json:"active"`
	UsedCount   int     `json:"used_count"`
	Note        string  `json:"note"`
}

type OrderItem struct {
	MedID      string  `json:"med_id"`
	Name       string  `json:"name"`
	PackSize   string  `json:"pack_size,omitempty"`
	Qty        int     `json:"qty"`
	MRP        float64 `json:"mrp"`
	SalePrice  float64 `json:"sale_price"`
	RequiresRx bool    `json:"requires_rx,omitempty"`
}

type Order struct {
	ID              string      `json:"id"`
	CustomerName    string      `json:"customer_name"`
	Phone           string      `json:"phone"`
	Address         string      `json:"address"`
	Notes           string      `json:"notes"`
	PrescriptionImg string      `json:"prescription_img"`
	Items           []OrderItem `json:"items"`
	Subtotal        float64     `json:"subtotal"`
	DeliveryFee     float64     `json:"delivery_fee"`
	CouponCode      string      `json:"coupon_code,omitempty"`
	DiscountAmount  float64     `json:"discount_amount,omitempty"`
	BillAmount      float64     `json:"bill_amount"`
	PaymentMethod   string      `json:"payment_method"`
	PaymentStatus   string      `json:"payment_status"`
	PaymentID       string      `json:"payment_id,omitempty"`
	UTR             string      `json:"utr,omitempty"`
	Status          string      `json:"status"`
	CreatedAt       string      `json:"created_at"`
	UpdatedAt       string      `json:"updated_at"`
}

type PaymentSession struct {
	ID           string  `json:"id"`
	OrderID      string  `json:"order_id"`
	CustomerName string  `json:"customer_name"`
	Phone        string  `json:"phone"`
	Note         string  `json:"note,omitempty"`
	Amount       float64 `json:"amount"`
	UpiVpa       string  `json:"upi_vpa"`
	MerchantName string  `json:"merchant_name"`
	UTR          string  `json:"utr"`
	Status       string  `json:"status"` // pending, submitted, verified, rejected, expired
	VerifiedBy   string  `json:"verified_by,omitempty"`
	Reconciled   bool    `json:"reconciled"`
	ExpiresAt    int64   `json:"expires_at"`
	CreatedAt    string  `json:"created_at"`
	UpdatedAt    string  `json:"updated_at"`
}

type UpiCreditLog struct {
	ID             string  `json:"id"`
	UTR            string  `json:"utr"`
	Amount         float64 `json:"amount"`
	Sender         string  `json:"sender"`
	Snippet        string  `json:"snippet"`
	MatchedOrderID string  `json:"matched_order_id,omitempty"`
	MatchedPayID   string  `json:"matched_pay_id,omitempty"`
	ReceivedAt     string  `json:"received_at"`
}

type RefillRecord struct {
	ID           string `json:"id"`
	PatientName  string `json:"patient_name"`
	Phone        string `json:"phone"`
	Condition    string `json:"condition"`
	Medicines    string `json:"medicines"`
	CycleDays    int    `json:"cycle_days"`
	LastFillDate string `json:"last_fill_date"`
	NextDueDate  string `json:"next_due_date"`
	LastReminded string `json:"last_reminded"`
	Notes        string `json:"notes"`
	Active       bool   `json:"active"`
	CreatedAt    string `json:"created_at"`
}

type Medicine struct {
	ID           string  `json:"id"`
	Name         string  `json:"name"`
	Category     string  `json:"category"`
	Composition  string  `json:"composition"`
	Manufacturer string  `json:"manufacturer"`
	PackSize     string  `json:"pack_size"`
	Description  string  `json:"description"`
	ImageFile    string  `json:"image_file"`
	Rack         string  `json:"rack"`
	Batch        string  `json:"batch"`
	Qty          int     `json:"qty"`
	MRP          float64 `json:"mrp"`
	SalePrice    float64 `json:"sale_price"`
	ExpiryDate   string  `json:"expiry_date"`
	RequiresRx   bool    `json:"requires_rx"`
	ShowInOTC    bool    `json:"show_in_otc"`
	UpdatedAt    string  `json:"updated_at"`
}

type VaultStore struct {
	mu       sync.RWMutex
	dataDir  string
	key      [32]byte
	settings ShopSettings
	orders   []Order
	payments []PaymentSession
	upiInbox []UpiCreditLog
	refills  []RefillRecord
	meds     []Medicine
}

func NewVaultStore(dataDir string, rawKey string) (*VaultStore, error) {
	for _, sub := range []string{"prescriptions", "products", "backups"} {
		if err := os.MkdirAll(filepath.Join(dataDir, sub), 0700); err != nil {
			return nil, err
		}
	}

	keyBytes, err := resolveVaultKey(dataDir, rawKey)
	if err != nil {
		return nil, err
	}

	s := &VaultStore{
		dataDir:  dataDir,
		key:      keyBytes,
		orders:   []Order{},
		payments: []PaymentSession{},
		upiInbox: []UpiCreditLog{},
		refills:  []RefillRecord{},
		meds:     []Medicine{},
	}

	if err := s.loadAll(); err != nil {
		return nil, err
	}
	return s, nil
}

func resolveVaultKey(dataDir, envKey string) ([32]byte, error) {
	var out [32]byte
	if strings.TrimSpace(envKey) != "" {
		out = sha256.Sum256([]byte(envKey))
		return out, nil
	}
	keyPath := filepath.Join(dataDir, ".vault.key")
	if b, err := os.ReadFile(keyPath); err == nil && len(bytes.TrimSpace(b)) >= 32 {
		out = sha256.Sum256(bytes.TrimSpace(b))
		return out, nil
	}
	hexKey := randomHex(32)
	if err := atomicWriteFile(keyPath, []byte(hexKey+"\n"), 0600); err != nil {
		return out, err
	}
	out = sha256.Sum256([]byte(hexKey))
	return out, nil
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func hashPin(salt, pin string) string {
	sum := sha256.Sum256([]byte(salt + ":" + pin))
	return hex.EncodeToString(sum[:])
}

func randomID(prefix string) string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return fmt.Sprintf("%s-%s-%s", prefix, time.Now().Format("060102"), strings.ToUpper(hex.EncodeToString(b)))
}

func (s *VaultStore) encrypt(plain []byte) ([]byte, error) {
	block, err := aes.NewCipher(s.key[:])
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	ct := gcm.Seal(nil, nonce, plain, nil)
	out := make([]byte, 0, len(vaultMagic)+len(nonce)+len(ct))
	out = append(out, vaultMagic...)
	out = append(out, nonce...)
	out = append(out, ct...)
	return out, nil
}

func (s *VaultStore) decrypt(raw []byte) ([]byte, error) {
	if !bytes.HasPrefix(raw, vaultMagic) {
		return raw, nil
	}
	payload := raw[len(vaultMagic):]
	block, err := aes.NewCipher(s.key[:])
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	if len(payload) < gcm.NonceSize() {
		return nil, errors.New("corrupted encrypted vault file")
	}
	nonce := payload[:gcm.NonceSize()]
	ct := payload[gcm.NonceSize():]
	return gcm.Open(nil, nonce, ct, nil)
}

func atomicWriteFile(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmpFile, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmpFile.Chmod(perm); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if _, err := tmpFile.Write(data); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := tmpFile.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func (s *VaultStore) readJSONFile(filename string, dst any) (bool, error) {
	path := filepath.Join(s.dataDir, filename)
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	plain, err := s.decrypt(raw)
	if err != nil {
		return false, fmt.Errorf("decrypt %s: %w", filename, err)
	}
	if err := json.Unmarshal(plain, dst); err != nil {
		return false, fmt.Errorf("parse %s: %w", filename, err)
	}
	return true, nil
}

func (s *VaultStore) writeJSONFile(filename string, src any, encrypt bool) error {
	plain, err := json.MarshalIndent(src, "", "  ")
	if err != nil {
		return err
	}
	out := plain
	if encrypt {
		out, err = s.encrypt(plain)
		if err != nil {
			return err
		}
	}
	return atomicWriteFile(filepath.Join(s.dataDir, filename), out, 0600)
}

func (s *VaultStore) loadAll() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	found, err := s.readJSONFile("settings.json", &s.settings)
	if err != nil {
		return err
	}
	if !found {
		salt := randomHex(12)
		defaultPin := os.Getenv("ADMIN_PIN")
		if strings.TrimSpace(defaultPin) == "" {
			defaultPin = "1234"
		}
		webhookSecret := os.Getenv("GITHUB_WEBHOOK_SECRET")
		if strings.TrimSpace(webhookSecret) == "" {
			webhookSecret = randomHex(16)
		}
		upiToken := os.Getenv("UPI_WEBHOOK_TOKEN")
		if strings.TrimSpace(upiToken) == "" {
			upiToken = randomHex(16)
		}
		gwKey := "mpay_live_" + randomHex(16)
		repoDir := os.Getenv("GIT_REPO_DIR")
		if strings.TrimSpace(repoDir) == "" {
			repoDir = "/opt/medico/src"
		}
		binPath := os.Getenv("GIT_BINARY_PATH")
		if strings.TrimSpace(binPath) == "" {
			binPath = "/opt/medico/medico"
		}

		s.settings = ShopSettings{
			ShopName:            "Meera Medicose",
			Tagline:             "30-Min Local Delivery & Genuine Medicines",
			WhatsAppNumber:      "",
			Address:             "",
			StoreOpen:           true,
			DeliveryEnabled:     true,
			PrescriptionEnabled: true,
			EncryptionEnabled:   true,
			AutoBackupEnabled:   true,
			DefaultRefillDays:   30,
			DefaultLang:         "hi",
			UpiEnabled:          true,
			CodEnabled:          true,
			UpiVpa:              "",
			UpiMerchantName:     "Meera Medicose",
			UpiTimerMins:        10,
			UpiAutoVerify:       true,
			UpiAutoMatchAmount:  true,
			UpiWebhookToken:     upiToken,
			GatewayApiKey:       gwKey,
			ImapEnabled:         false,
			ImapHost:            "imap.gmail.com:993",
			DeliveryFee:         0,
			FreeDeliveryAbove:   300,
			GitAutoDeploy:       true,
			GitRepoDir:          repoDir,
			GitBranch:           "main",
			GitBinaryPath:       binPath,
			GitWebhookSecret:    webhookSecret,
			AdminPinSalt:        salt,
			AdminPinHash:        hashPin(salt, defaultPin),
			UpdatedAt:           time.Now().Format(time.RFC3339),
		}
		if err := s.writeJSONFile("settings.json", s.settings, s.settings.EncryptionEnabled); err != nil {
			return err
		}
	} else {
		changed := false
		if s.settings.UpiTimerMins <= 0 {
			s.settings.UpiTimerMins = 10
			changed = true
		}
		if s.settings.UpiMerchantName == "" {
			s.settings.UpiMerchantName = s.settings.ShopName
			changed = true
		}
		if s.settings.UpiWebhookToken == "" {
			s.settings.UpiWebhookToken = randomHex(16)
			s.settings.UpiAutoVerify = true
			s.settings.UpiAutoMatchAmount = true
			changed = true
		}
		if s.settings.GatewayApiKey == "" {
			s.settings.GatewayApiKey = "mpay_live_" + randomHex(16)
			changed = true
		}
		if s.settings.ImapHost == "" {
			s.settings.ImapHost = "imap.gmail.com:993"
			changed = true
		}
		if s.settings.GitBranch == "" {
			s.settings.GitBranch = "main"
			changed = true
		}
		if s.settings.GitRepoDir == "" {
			s.settings.GitRepoDir = "/opt/medico/src"
			changed = true
		}
		if s.settings.GitBinaryPath == "" {
			s.settings.GitBinaryPath = "/opt/medico/medico"
			changed = true
		}
		if s.settings.GitWebhookSecret == "" {
			s.settings.GitWebhookSecret = randomHex(16)
			changed = true
		}
		if changed {
			_ = s.writeJSONFile("settings.json", s.settings, s.settings.EncryptionEnabled)
		}
	}

	if _, err := s.readJSONFile("orders.json", &s.orders); err != nil {
		return err
	}
	if _, err := s.readJSONFile("payments.json", &s.payments); err != nil {
		return err
	}
	if _, err := s.readJSONFile("upi_inbox.json", &s.upiInbox); err != nil {
		return err
	}
	if _, err := s.readJSONFile("refills.json", &s.refills); err != nil {
		return err
	}
	if _, err := s.readJSONFile("medicines.json", &s.meds); err != nil {
		return err
	}
	return nil
}

func defaultCategories() []string {
	return []string{"Medicines", "Wellness", "Baby Care", "Personal Care", "Devices", "Chronic Care"}
}

func (s *VaultStore) GetSettings() ShopSettings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := s.settings
	if len(out.Categories) == 0 {
		out.Categories = defaultCategories()
	} else {
		cp := make([]string, len(out.Categories))
		copy(cp, out.Categories)
		out.Categories = cp
	}
	return out
}

func (s *VaultStore) VerifyAdminPin(pin string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return hashPin(s.settings.AdminPinSalt, pin) == s.settings.AdminPinHash
}

func (s *VaultStore) UpdateSettings(fn func(*ShopSettings)) (ShopSettings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	prevEnc := s.settings.EncryptionEnabled
	fn(&s.settings)
	if s.settings.DefaultRefillDays <= 0 {
		s.settings.DefaultRefillDays = 30
	}
	if s.settings.UpiTimerMins <= 0 {
		s.settings.UpiTimerMins = 10
	}
	s.settings.UpdatedAt = time.Now().Format(time.RFC3339)

	enc := s.settings.EncryptionEnabled
	if err := s.writeJSONFile("settings.json", s.settings, enc); err != nil {
		return s.settings, err
	}
	if prevEnc != enc {
		for _, fnWrite := range []struct {
			name string
			data any
		}{
			{"orders.json", s.orders},
			{"payments.json", s.payments},
			{"upi_inbox.json", s.upiInbox},
			{"refills.json", s.refills},
			{"medicines.json", s.meds},
		} {
			if err := s.writeJSONFile(fnWrite.name, fnWrite.data, enc); err != nil {
				return s.settings, err
			}
		}
	}
	return s.settings, nil
}

func (s *VaultStore) ListOrders() []Order {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Order, len(s.orders))
	copy(out, s.orders)
	return out
}

func (s *VaultStore) GetOrderByID(id string) (Order, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, o := range s.orders {
		if strings.EqualFold(o.ID, id) {
			return o, true
		}
	}
	return Order{}, false
}

func (s *VaultStore) allocateUniqueAmountLocked(base float64, nowUnix int64) float64 {
	base = math.Round(base*100) / 100
	if !s.settings.UpiAutoMatchAmount || base <= 1.0 {
		return base
	}
	inUse := func(v float64) bool {
		for _, p := range s.payments {
			if (p.Status == "pending" || p.Status == "submitted") && nowUnix <= p.ExpiresAt && amountsMatch(p.Amount, v) {
				return true
			}
		}
		return false
	}
	if !inUse(base) {
		return base
	}
	for step := 1; step <= 49; step++ {
		cand := math.Round((base-float64(step)*0.01)*100) / 100
		if cand > 0 && !inUse(cand) {
			return cand
		}
	}
	return base
}

func (s *VaultStore) AddOrderWithPayment(o Order) (Order, *PaymentSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now()
	nowStr := now.Format(time.RFC3339)
	o.ID = randomID("ORD")
	if o.Status == "" {
		o.Status = "pending"
	}
	o.CreatedAt = nowStr
	o.UpdatedAt = nowStr

	var pay *PaymentSession
	if o.PaymentMethod == "upi" && s.settings.UpiEnabled && strings.TrimSpace(s.settings.UpiVpa) != "" && o.BillAmount > 0 {
		mins := s.settings.UpiTimerMins
		if mins <= 0 {
			mins = 10
		}
		merchant := s.settings.UpiMerchantName
		if merchant == "" {
			merchant = s.settings.ShopName
		}
		payAmt := s.allocateUniqueAmountLocked(o.BillAmount, now.Unix())
		o.BillAmount = payAmt
		p := PaymentSession{
			ID:           randomID("PAY"),
			OrderID:      o.ID,
			CustomerName: o.CustomerName,
			Phone:        o.Phone,
			Amount:       payAmt,
			UpiVpa:       strings.TrimSpace(s.settings.UpiVpa),
			MerchantName: merchant,
			Status:       "pending",
			ExpiresAt:    now.Add(time.Duration(mins) * time.Minute).Unix(),
			CreatedAt:    nowStr,
			UpdatedAt:    nowStr,
		}
		o.PaymentID = p.ID
		o.PaymentStatus = "unpaid"
		s.payments = append([]PaymentSession{p}, s.payments...)
		pay = &p
		if err := s.writeJSONFile("payments.json", s.payments, s.settings.EncryptionEnabled); err != nil {
			return o, nil, err
		}
	} else {
		if o.PaymentMethod == "" {
			o.PaymentMethod = "cod"
		}
		if o.PaymentMethod == "cod" {
			o.PaymentStatus = "cod"
		} else {
			o.PaymentStatus = "unpaid"
		}
	}

	// Auto-deduct stock for ordered catalog items
	if len(o.Items) > 0 {
		medChanged := false
		for _, it := range o.Items {
			for idx := range s.meds {
				if s.meds[idx].ID == it.MedID && s.meds[idx].Qty > 0 {
					s.meds[idx].Qty -= it.Qty
					if s.meds[idx].Qty < 0 {
						s.meds[idx].Qty = 0
					}
					medChanged = true
					break
				}
			}
		}
		if medChanged {
			_ = s.writeJSONFile("medicines.json", s.meds, s.settings.EncryptionEnabled)
		}
	}
	s.orders = append([]Order{o}, s.orders...)
	if err := s.writeJSONFile("orders.json", s.orders, s.settings.EncryptionEnabled); err != nil {
		return o, pay, err
	}
	return o, pay, nil
}

// CreateStandalonePayment creates a direct payment link from /pay-panel or external /api/v1/create-order
func (s *VaultStore) CreateStandalonePayment(customerName, phone, orderRef, note string, amount float64) (PaymentSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if strings.TrimSpace(s.settings.UpiVpa) == "" {
		return PaymentSession{}, errors.New("Merchant UPI ID (VPA) is not configured yet")
	}
	if amount < 1 || amount > 100000 {
		return PaymentSession{}, errors.New("amount must be between ₹1 and ₹1,00,000")
	}
	now := time.Now()
	nowStr := now.Format(time.RFC3339)
	mins := s.settings.UpiTimerMins
	if mins <= 0 {
		mins = 10
	}
	merchant := s.settings.UpiMerchantName
	if merchant == "" {
		merchant = s.settings.ShopName
	}
	if strings.TrimSpace(orderRef) == "" {
		orderRef = randomID("LNK")
	}
	payAmt := s.allocateUniqueAmountLocked(amount, now.Unix())
	p := PaymentSession{
		ID:           randomID("PAY"),
		OrderID:      orderRef,
		CustomerName: strings.TrimSpace(customerName),
		Phone:        strings.TrimSpace(phone),
		Note:         strings.TrimSpace(note),
		Amount:       payAmt,
		UpiVpa:       strings.TrimSpace(s.settings.UpiVpa),
		MerchantName: merchant,
		Status:       "pending",
		ExpiresAt:    now.Add(time.Duration(mins) * time.Minute).Unix(),
		CreatedAt:    nowStr,
		UpdatedAt:    nowStr,
	}
	s.payments = append([]PaymentSession{p}, s.payments...)
	if err := s.writeJSONFile("payments.json", s.payments, s.settings.EncryptionEnabled); err != nil {
		return p, err
	}
	return p, nil
}

func (s *VaultStore) CreatePaymentForOrder(orderID string) (PaymentSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if strings.TrimSpace(s.settings.UpiVpa) == "" {
		return PaymentSession{}, errors.New("UPI VPA is not configured in settings")
	}
	for i := range s.orders {
		if s.orders[i].ID == orderID {
			if s.orders[i].BillAmount <= 0 {
				return PaymentSession{}, errors.New("order bill amount must be greater than 0")
			}
			now := time.Now()
			mins := s.settings.UpiTimerMins
			if mins <= 0 {
				mins = 10
			}
			merchant := s.settings.UpiMerchantName
			if merchant == "" {
				merchant = s.settings.ShopName
			}
			payAmt := s.allocateUniqueAmountLocked(s.orders[i].BillAmount, now.Unix())
			p := PaymentSession{
				ID:           randomID("PAY"),
				OrderID:      s.orders[i].ID,
				CustomerName: s.orders[i].CustomerName,
				Phone:        s.orders[i].Phone,
				Amount:       payAmt,
				UpiVpa:       strings.TrimSpace(s.settings.UpiVpa),
				MerchantName: merchant,
				Status:       "pending",
				ExpiresAt:    now.Add(time.Duration(mins) * time.Minute).Unix(),
				CreatedAt:    now.Format(time.RFC3339),
				UpdatedAt:    now.Format(time.RFC3339),
			}
			s.payments = append([]PaymentSession{p}, s.payments...)
			s.orders[i].BillAmount = payAmt
			s.orders[i].PaymentMethod = "upi"
			s.orders[i].PaymentID = p.ID
			s.orders[i].PaymentStatus = "unpaid"
			s.orders[i].UpdatedAt = now.Format(time.RFC3339)
			if err := s.writeJSONFile("payments.json", s.payments, s.settings.EncryptionEnabled); err != nil {
				return p, err
			}
			if err := s.writeJSONFile("orders.json", s.orders, s.settings.EncryptionEnabled); err != nil {
				return p, err
			}
			return p, nil
		}
	}
	return PaymentSession{}, errors.New("order not found")
}

func (s *VaultStore) UpdateOrder(id string, status string, billAmount *float64) (Order, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.orders {
		if s.orders[i].ID == id {
			if status != "" {
				s.orders[i].Status = status
			}
			if billAmount != nil {
				s.orders[i].BillAmount = *billAmount
			}
			s.orders[i].UpdatedAt = time.Now().Format(time.RFC3339)
			if err := s.writeJSONFile("orders.json", s.orders, s.settings.EncryptionEnabled); err != nil {
				return s.orders[i], err
			}
			return s.orders[i], nil
		}
	}
	return Order{}, errors.New("order not found")
}

func (s *VaultStore) DeleteOrder(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.orders {
		if s.orders[i].ID == id {
			if s.orders[i].PrescriptionImg != "" {
				_ = os.Remove(filepath.Join(s.dataDir, "prescriptions", filepath.Base(s.orders[i].PrescriptionImg)))
			}
			s.orders = append(s.orders[:i], s.orders[i+1:]...)
			return s.writeJSONFile("orders.json", s.orders, s.settings.EncryptionEnabled)
		}
	}
	return errors.New("order not found")
}

func (s *VaultStore) ListPayments() []PaymentSession {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]PaymentSession, len(s.payments))
	copy(out, s.payments)
	return out
}

func (s *VaultStore) ListUpiInbox() []UpiCreditLog {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]UpiCreditLog, len(s.upiInbox))
	copy(out, s.upiInbox)
	return out
}

func (s *VaultStore) GetPaymentByID(id string) (PaymentSession, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, p := range s.payments {
		if p.ID == id {
			if p.Status == "pending" && time.Now().Unix() > p.ExpiresAt {
				p.Status = "expired"
			}
			return p, true
		}
	}
	return PaymentSession{}, false
}

func amountsMatch(a, b float64) bool {
	return math.Abs(a-b) < 0.005
}

func (s *VaultStore) markOrderPaidLocked(orderID, utr, nowStr string) {
	for j := range s.orders {
		if s.orders[j].ID == orderID {
			if utr != "" {
				s.orders[j].UTR = utr
			}
			s.orders[j].PaymentStatus = "paid"
			if s.orders[j].Status == "pending" {
				s.orders[j].Status = "billed"
			}
			s.orders[j].UpdatedAt = nowStr
			break
		}
	}
}

func (s *VaultStore) ProcessIncomingUpiCredit(utr string, amount float64, sender, rawText string) (UpiCreditLog, *PaymentSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now()
	nowStr := now.Format(time.RFC3339)

	if utr != "" {
		for _, ex := range s.upiInbox {
			if ex.UTR == utr {
				return ex, nil, nil
			}
		}
	}

	snip := strings.TrimSpace(rawText)
	if len(snip) > 160 {
		snip = snip[:160] + "..."
	}
	entry := UpiCreditLog{
		ID:         randomID("SMS"),
		UTR:        utr,
		Amount:     amount,
		Sender:     sender,
		Snippet:    snip,
		ReceivedAt: nowStr,
	}

	matchedIdx := -1
	if utr != "" {
		for i := range s.payments {
			p := s.payments[i]
			if p.Status == "submitted" && p.UTR == utr {
				if amount <= 0 || amountsMatch(p.Amount, amount) {
					matchedIdx = i
					break
				}
			}
		}
	}

	if matchedIdx == -1 && s.settings.UpiAutoMatchAmount && amount > 0 {
		candidate := -1
		matches := 0
		for i := range s.payments {
			p := s.payments[i]
			if (p.Status == "pending" || p.Status == "submitted") && now.Unix() <= p.ExpiresAt && amountsMatch(p.Amount, amount) {
				candidate = i
				matches++
			}
		}
		if matches == 1 {
			matchedIdx = candidate
		}
	}

	var matchedPay *PaymentSession
	if matchedIdx != -1 {
		if utr != "" {
			s.payments[matchedIdx].UTR = utr
		}
		s.payments[matchedIdx].Status = "verified"
		if sender == "Gmail-IMAP" {
			s.payments[matchedIdx].VerifiedBy = "auto-gmail-imap"
		} else {
			s.payments[matchedIdx].VerifiedBy = "auto-sms-webhook"
		}
		s.payments[matchedIdx].UpdatedAt = nowStr
		entry.MatchedOrderID = s.payments[matchedIdx].OrderID
		entry.MatchedPayID = s.payments[matchedIdx].ID
		s.markOrderPaidLocked(s.payments[matchedIdx].OrderID, s.payments[matchedIdx].UTR, nowStr)
		cp := s.payments[matchedIdx]
		matchedPay = &cp
	}

	s.upiInbox = append([]UpiCreditLog{entry}, s.upiInbox...)
	if len(s.upiInbox) > 200 {
		s.upiInbox = s.upiInbox[:200]
	}

	if err := s.writeJSONFile("upi_inbox.json", s.upiInbox, s.settings.EncryptionEnabled); err != nil {
		return entry, matchedPay, err
	}
	if matchedIdx != -1 {
		if err := s.writeJSONFile("payments.json", s.payments, s.settings.EncryptionEnabled); err != nil {
			return entry, matchedPay, err
		}
		if err := s.writeJSONFile("orders.json", s.orders, s.settings.EncryptionEnabled); err != nil {
			return entry, matchedPay, err
		}
	}
	return entry, matchedPay, nil
}

type ReconcileRow struct {
	UTR    string  `json:"utr"`
	Amount float64 `json:"amount"`
}

func (s *VaultStore) ReconcilePayments(rows []ReconcileRow) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	nowStr := time.Now().Format(time.RFC3339)
	matched := 0
	for _, row := range rows {
		utr := strings.TrimSpace(row.UTR)
		if len(utr) != 12 {
			continue
		}
		for i := range s.payments {
			if s.payments[i].UTR == utr && !s.payments[i].Reconciled {
				if row.Amount <= 0 || amountsMatch(s.payments[i].Amount, row.Amount) {
					s.payments[i].Reconciled = true
					if s.payments[i].Status != "verified" {
						s.payments[i].Status = "verified"
						s.payments[i].VerifiedBy = "bank-csv"
						s.markOrderPaidLocked(s.payments[i].OrderID, utr, nowStr)
					}
					s.payments[i].UpdatedAt = nowStr
					matched++
					break
				}
			}
		}
	}
	if matched > 0 {
		if err := s.writeJSONFile("payments.json", s.payments, s.settings.EncryptionEnabled); err != nil {
			return matched, err
		}
		if err := s.writeJSONFile("orders.json", s.orders, s.settings.EncryptionEnabled); err != nil {
			return matched, err
		}
	}
	return matched, nil
}

func (s *VaultStore) SubmitUTR(payID, utr string) (PaymentSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	utr = strings.TrimSpace(utr)
	if len(utr) != 12 {
		return PaymentSession{}, errors.New("UTR must be exactly 12 digits")
	}
	for _, r := range utr {
		if r < '0' || r > '9' {
			return PaymentSession{}, errors.New("UTR must contain only digits")
		}
	}
	for _, existing := range s.payments {
		if existing.ID != payID && existing.UTR == utr && (existing.Status == "submitted" || existing.Status == "verified") {
			return PaymentSession{}, errors.New("this UTR number has already been used")
		}
	}

	nowStr := time.Now().Format(time.RFC3339)
	for i := range s.payments {
		if s.payments[i].ID == payID {
			if s.payments[i].Status == "verified" {
				return s.payments[i], nil
			}
			if s.payments[i].Status == "pending" && time.Now().Unix() > s.payments[i].ExpiresAt {
				s.payments[i].Status = "expired"
				_ = s.writeJSONFile("payments.json", s.payments, s.settings.EncryptionEnabled)
				return s.payments[i], errors.New("payment session expired, please create a fresh payment")
			}

			s.payments[i].UTR = utr
			s.payments[i].UpdatedAt = nowStr

			autoVerified := false
			if s.settings.UpiAutoVerify {
				for k := range s.upiInbox {
					if s.upiInbox[k].UTR == utr && s.upiInbox[k].MatchedPayID == "" {
						if s.upiInbox[k].Amount <= 0 || amountsMatch(s.upiInbox[k].Amount, s.payments[i].Amount) {
							s.payments[i].Status = "verified"
							s.payments[i].VerifiedBy = "auto-inbox-match"
							s.upiInbox[k].MatchedOrderID = s.payments[i].OrderID
							s.upiInbox[k].MatchedPayID = s.payments[i].ID
							s.markOrderPaidLocked(s.payments[i].OrderID, utr, nowStr)
							autoVerified = true
							break
						}
					}
				}
			}

			if !autoVerified {
				s.payments[i].Status = "submitted"
				for j := range s.orders {
					if s.orders[j].ID == s.payments[i].OrderID {
						s.orders[j].UTR = utr
						s.orders[j].PaymentStatus = "submitted"
						s.orders[j].UpdatedAt = nowStr
						break
					}
				}
			} else {
				if err := s.writeJSONFile("upi_inbox.json", s.upiInbox, s.settings.EncryptionEnabled); err != nil {
					return s.payments[i], err
				}
			}

			if err := s.writeJSONFile("payments.json", s.payments, s.settings.EncryptionEnabled); err != nil {
				return s.payments[i], err
			}
			if err := s.writeJSONFile("orders.json", s.orders, s.settings.EncryptionEnabled); err != nil {
				return s.payments[i], err
			}
			return s.payments[i], nil
		}
	}
	return PaymentSession{}, errors.New("payment session not found")
}

func (s *VaultStore) VerifyPayment(payID, action string) (PaymentSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	nowStr := time.Now().Format(time.RFC3339)
	for i := range s.payments {
		if s.payments[i].ID == payID {
			if action == "approve" {
				s.payments[i].Status = "verified"
				s.payments[i].VerifiedBy = "manual-panel"
				s.markOrderPaidLocked(s.payments[i].OrderID, s.payments[i].UTR, nowStr)
			} else if action == "reject" {
				s.payments[i].Status = "rejected"
				for j := range s.orders {
					if s.orders[j].ID == s.payments[i].OrderID {
						s.orders[j].PaymentStatus = "rejected"
						s.orders[j].UpdatedAt = nowStr
						break
					}
				}
			} else {
				return s.payments[i], errors.New("invalid action")
			}
			s.payments[i].UpdatedAt = nowStr
			if err := s.writeJSONFile("payments.json", s.payments, s.settings.EncryptionEnabled); err != nil {
				return s.payments[i], err
			}
			if err := s.writeJSONFile("orders.json", s.orders, s.settings.EncryptionEnabled); err != nil {
				return s.payments[i], err
			}
			return s.payments[i], nil
		}
	}
	return PaymentSession{}, errors.New("payment session not found")
}

func (s *VaultStore) ListRefills() []RefillRecord {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]RefillRecord, len(s.refills))
	copy(out, s.refills)
	sort.Slice(out, func(i, j int) bool {
		return out[i].NextDueDate < out[j].NextDueDate
	})
	return out
}

func (s *VaultStore) SaveRefill(r RefillRecord) (RefillRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.CycleDays <= 0 {
		r.CycleDays = s.settings.DefaultRefillDays
		if r.CycleDays <= 0 {
			r.CycleDays = 30
		}
	}
	if r.LastFillDate == "" {
		r.LastFillDate = time.Now().Format("2006-01-02")
	}
	if t, err := time.Parse("2006-01-02", r.LastFillDate); err == nil {
		r.NextDueDate = t.AddDate(0, 0, r.CycleDays).Format("2006-01-02")
	}
	if r.ID == "" {
		r.ID = randomID("RFL")
		r.Active = true
		r.CreatedAt = time.Now().Format(time.RFC3339)
		s.refills = append([]RefillRecord{r}, s.refills...)
	} else {
		updated := false
		for i := range s.refills {
			if s.refills[i].ID == r.ID {
				r.CreatedAt = s.refills[i].CreatedAt
				s.refills[i] = r
				updated = true
				break
			}
		}
		if !updated {
			return r, errors.New("refill record not found")
		}
	}
	if err := s.writeJSONFile("refills.json", s.refills, s.settings.EncryptionEnabled); err != nil {
		return r, err
	}
	return r, nil
}

func (s *VaultStore) MarkRefillAction(id, action string) (RefillRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	today := time.Now().Format("2006-01-02")
	for i := range s.refills {
		if s.refills[i].ID == id {
			switch action {
			case "reminded":
				s.refills[i].LastReminded = today
			case "refilled":
				s.refills[i].LastFillDate = today
				days := s.refills[i].CycleDays
				if days <= 0 {
					days = 30
				}
				s.refills[i].NextDueDate = time.Now().AddDate(0, 0, days).Format("2006-01-02")
			case "toggle":
				s.refills[i].Active = !s.refills[i].Active
			}
			if err := s.writeJSONFile("refills.json", s.refills, s.settings.EncryptionEnabled); err != nil {
				return s.refills[i], err
			}
			return s.refills[i], nil
		}
	}
	return RefillRecord{}, errors.New("refill record not found")
}

func (s *VaultStore) DeleteRefill(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.refills {
		if s.refills[i].ID == id {
			s.refills = append(s.refills[:i], s.refills[i+1:]...)
			return s.writeJSONFile("refills.json", s.refills, s.settings.EncryptionEnabled)
		}
	}
	return errors.New("refill record not found")
}

func (s *VaultStore) ListMedicines(onlyStorefront bool) []Medicine {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Medicine, 0, len(s.meds))
	for _, m := range s.meds {
		if onlyStorefront && !m.ShowInOTC {
			continue
		}
		if m.SalePrice <= 0 {
			m.SalePrice = m.MRP
		}
		if m.Category == "" {
			m.Category = "Medicines"
		}
		out = append(out, m)
	}
	return out
}

func (s *VaultStore) SaveMedicine(m Medicine) (Medicine, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if m.Category == "" {
		m.Category = "Medicines"
	}
	if m.SalePrice <= 0 {
		m.SalePrice = m.MRP
	}
	m.UpdatedAt = time.Now().Format(time.RFC3339)
	if m.ID == "" {
		m.ID = randomID("MED")
		s.meds = append([]Medicine{m}, s.meds...)
	} else {
		updated := false
		for i := range s.meds {
			if s.meds[i].ID == m.ID {
				if m.ImageFile == "" {
					m.ImageFile = s.meds[i].ImageFile
				}
				s.meds[i] = m
				updated = true
				break
			}
		}
		if !updated {
			return m, errors.New("medicine not found")
		}
	}
	if err := s.writeJSONFile("medicines.json", s.meds, s.settings.EncryptionEnabled); err != nil {
		return m, err
	}
	return m, nil
}

func (s *VaultStore) DeleteMedicine(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.meds {
		if s.meds[i].ID == id {
			if s.meds[i].ImageFile != "" {
				_ = os.Remove(filepath.Join(s.dataDir, "products", filepath.Base(s.meds[i].ImageFile)))
			}
			s.meds = append(s.meds[:i], s.meds[i+1:]...)
			return s.writeJSONFile("medicines.json", s.meds, s.settings.EncryptionEnabled)
		}
	}
	return errors.New("medicine not found")
}

func (s *VaultStore) CreateBackupZip() ([]byte, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	files := []string{"settings.json", "orders.json", "payments.json", "upi_inbox.json", "refills.json", "medicines.json"}
	for _, name := range files {
		p := filepath.Join(s.dataDir, name)
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		w, err := zw.Create(name)
		if err != nil {
			_ = zw.Close()
			return nil, err
		}
		if _, err := w.Write(b); err != nil {
			_ = zw.Close()
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (s *VaultStore) SaveDailyBackup() error {
	if !s.GetSettings().AutoBackupEnabled {
		return nil
	}
	zipBytes, err := s.CreateBackupZip()
	if err != nil {
		return err
	}
	name := fmt.Sprintf("vault-backup-%s.zip", time.Now().Format("2006-01-02"))
	backupDir := filepath.Join(s.dataDir, "backups")
	if err := atomicWriteFile(filepath.Join(backupDir, name), zipBytes, 0600); err != nil {
		return err
	}
	entries, err := os.ReadDir(backupDir)
	if err != nil {
		return nil
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".zip") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	if len(names) > 7 {
		for _, old := range names[:len(names)-7] {
			_ = os.Remove(filepath.Join(backupDir, old))
		}
	}
	return nil
}

func (s *VaultStore) SeedStarterCatalog() (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().Format(time.RFC3339)
	exp := time.Now().AddDate(1, 6, 0).Format("2006-01-02")
	existing := make(map[string]bool, len(s.meds))
	for _, m := range s.meds {
		existing[strings.ToLower(strings.TrimSpace(m.Name))] = true
	}
	starter := []Medicine{
		{Name: "Dolo 650 Tablet", Category: "Medicines", Composition: "Paracetamol 650mg", Manufacturer: "Micro Labs", PackSize: "Strip of 15", Description: "Trusted relief for fever, headache, and body pain.", Rack: "A-01", Qty: 50, MRP: 34, SalePrice: 30, ExpiryDate: exp, ShowInOTC: true},
		{Name: "Electral ORS Powder", Category: "Wellness", Composition: "Oral Rehydration Salts IP", Manufacturer: "FDC Ltd", PackSize: "21.8g Sachet", Description: "Restores body fluids and electrolytes during dehydration.", Rack: "B-02", Qty: 60, MRP: 22, SalePrice: 20, ExpiryDate: exp, ShowInOTC: true},
		{Name: "Digene Acidity Gel Mint", Category: "Medicines", Composition: "Magnesium Hydroxide + Simethicone", Manufacturer: "Abbott", PackSize: "200ml Bottle", Description: "Fast relief from acidity, gas, and heartburn.", Rack: "A-04", Qty: 25, MRP: 168, SalePrice: 152, ExpiryDate: exp, ShowInOTC: true},
		{Name: "Dettol Antiseptic Liquid", Category: "Personal Care", Composition: "Chloroxylenol 4.8% w/v", Manufacturer: "Reckitt", PackSize: "250ml Bottle", Description: "First-aid antiseptic protection for cuts and wounds.", Rack: "C-01", Qty: 30, MRP: 155, SalePrice: 145, ExpiryDate: exp, ShowInOTC: true},
		{Name: "Volini Pain Relief Spray", Category: "Personal Care", Composition: "Diclofenac + Methyl Salicylate", Manufacturer: "Sun Pharma", PackSize: "60g Spray", Description: "Quick relief for backache, sprains, and joint pain.", Rack: "C-03", Qty: 20, MRP: 230, SalePrice: 205, ExpiryDate: exp, ShowInOTC: true},
		{Name: "Zincovit Multivitamin", Category: "Wellness", Composition: "Multivitamins + Minerals + Grape Seed", Manufacturer: "Apex Labs", PackSize: "Strip of 15", Description: "Daily immunity and energy supplement.", Rack: "B-05", Qty: 40, MRP: 110, SalePrice: 99, ExpiryDate: exp, ShowInOTC: true},
		{Name: "Shelcal 500 Tablet", Category: "Chronic Care", Composition: "Calcium 500mg + Vitamin D3 250 IU", Manufacturer: "Torrent Pharma", PackSize: "Strip of 15", Description: "Supports bone and joint strength.", Rack: "D-01", Qty: 35, MRP: 144, SalePrice: 129, ExpiryDate: exp, ShowInOTC: true},
		{Name: "Accu-Chek Active Strips", Category: "Devices", Composition: "Blood Glucose Test Strips", Manufacturer: "Roche", PackSize: "Box of 50", Description: "Accurate sugar monitoring strips for Accu-Chek Active.", Rack: "E-02", Qty: 15, MRP: 1099, SalePrice: 990, ExpiryDate: exp, ShowInOTC: true},
		{Name: "Omron HEM-7120 BP Monitor", Category: "Devices", Composition: "Automatic Digital BP Machine", Manufacturer: "Omron", PackSize: "1 Unit", Description: "Clinically validated upper-arm blood pressure monitor.", Rack: "E-01", Qty: 5, MRP: 2490, SalePrice: 2150, ExpiryDate: "", ShowInOTC: true},
		{Name: "Pampers Active Baby Pants (M)", Category: "Baby Care", Composition: "Aloe Vera Diaper Pants", Manufacturer: "P&G", PackSize: "Pack of 20", Description: "Overnight dryness and rash protection for babies.", Rack: "F-01", Qty: 18, MRP: 349, SalePrice: 315, ExpiryDate: exp, ShowInOTC: true},
	}
	added := 0
	for _, m := range starter {
		if existing[strings.ToLower(m.Name)] {
			continue
		}
		m.ID = randomID("MED")
		m.UpdatedAt = now
		s.meds = append(s.meds, m)
		added++
	}
	if added > 0 {
		if err := s.writeJSONFile("medicines.json", s.meds, s.settings.EncryptionEnabled); err != nil {
			return added, err
		}
	}
	return added, nil
}

func (s *VaultStore) RestoreBackupZip(zipData []byte) (int, error) {
	zr, err := zip.NewReader(bytes.NewReader(zipData), int64(len(zipData)))
	if err != nil {
		return 0, errors.New("invalid zip archive")
	}
	allowed := map[string]bool{
		"settings.json":  true,
		"orders.json":    true,
		"payments.json":  true,
		"upi_inbox.json": true,
		"refills.json":   true,
		"medicines.json": true,
	}
	s.mu.Lock()
	restored := 0
	for _, f := range zr.File {
		base := filepath.Base(f.Name)
		if !allowed[base] {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			continue
		}
		b, err := io.ReadAll(io.LimitReader(rc, 20<<20))
		_ = rc.Close()
		if err != nil {
			continue
		}
		// Validate that the file is readable (plain JSON or decryptable with current key)
		plain, decErr := s.decrypt(b)
		if decErr != nil || !json.Valid(plain) {
			s.mu.Unlock()
			return restored, fmt.Errorf("cannot verify %s (wrong vault key or corrupted JSON)", base)
		}
		if err := atomicWriteFile(filepath.Join(s.dataDir, base), b, 0600); err != nil {
			s.mu.Unlock()
			return restored, err
		}
		restored++
	}
	s.mu.Unlock()
	if restored == 0 {
		return 0, errors.New("no valid vault JSON files found in zip")
	}
	if err := s.loadAll(); err != nil {
		return restored, err
	}
	return restored, nil
}

func (s *VaultStore) ensureCategoriesLocked() {
	if len(s.settings.Categories) == 0 {
		s.settings.Categories = defaultCategories()
	}
}

func (s *VaultStore) addCategoryIfMissingLocked(cat string) bool {
	cat = strings.TrimSpace(cat)
	if cat == "" {
		return false
	}
	s.ensureCategoriesLocked()
	for _, c := range s.settings.Categories {
		if strings.EqualFold(c, cat) {
			return false
		}
	}
	s.settings.Categories = append(s.settings.Categories, cat)
	return true
}

func (s *VaultStore) BulkSaveMedicines(items []Medicine) (int, int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureCategoriesLocked()
	now := time.Now().Format(time.RFC3339)
	imported, skipped := 0, 0
	catsChanged := false

	for _, m := range items {
		m.Name = strings.TrimSpace(m.Name)
		if m.Name == "" {
			skipped++
			continue
		}
		m.Category = strings.TrimSpace(m.Category)
		if m.Category == "" {
			m.Category = "Medicines"
		}
		if s.addCategoryIfMissingLocked(m.Category) {
			catsChanged = true
		}
		if m.SalePrice <= 0 {
			m.SalePrice = m.MRP
		}
		m.UpdatedAt = now

		updated := false
		for i := range s.meds {
			if strings.EqualFold(s.meds[i].Name, m.Name) && strings.EqualFold(strings.TrimSpace(s.meds[i].PackSize), strings.TrimSpace(m.PackSize)) {
				m.ID = s.meds[i].ID
				if m.ImageFile == "" {
					m.ImageFile = s.meds[i].ImageFile
				}
				s.meds[i] = m
				updated = true
				break
			}
		}
		if !updated {
			m.ID = randomID("MED")
			s.meds = append([]Medicine{m}, s.meds...)
		}
		imported++
	}
	if imported > 0 {
		if err := s.writeJSONFile("medicines.json", s.meds, s.settings.EncryptionEnabled); err != nil {
			return 0, skipped, err
		}
	}
	if catsChanged {
		_ = s.writeJSONFile("settings.json", s.settings, s.settings.EncryptionEnabled)
	}
	return imported, skipped, nil
}

func (s *VaultStore) ManageCategory(action, name, newName string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureCategoriesLocked()
	name = strings.TrimSpace(name)
	newName = strings.TrimSpace(newName)
	medsChanged := false

	switch action {
	case "add":
		if name == "" {
			return s.settings.Categories, errors.New("category name required")
		}
		for _, c := range s.settings.Categories {
			if strings.EqualFold(c, name) {
				return s.settings.Categories, errors.New("category already exists")
			}
		}
		s.settings.Categories = append(s.settings.Categories, name)
	case "rename":
		if name == "" || newName == "" {
			return s.settings.Categories, errors.New("old and new category names required")
		}
		found := false
		for i, c := range s.settings.Categories {
			if strings.EqualFold(c, name) {
				s.settings.Categories[i] = newName
				found = true
				break
			}
		}
		if !found {
			return s.settings.Categories, errors.New("category not found")
		}
		for i := range s.meds {
			if strings.EqualFold(s.meds[i].Category, name) {
				s.meds[i].Category = newName
				medsChanged = true
			}
		}
	case "delete":
		if len(s.settings.Categories) <= 1 {
			return s.settings.Categories, errors.New("cannot delete the last category")
		}
		idx := -1
		for i, c := range s.settings.Categories {
			if strings.EqualFold(c, name) {
				idx = i
				break
			}
		}
		if idx < 0 {
			return s.settings.Categories, errors.New("category not found")
		}
		s.settings.Categories = append(s.settings.Categories[:idx], s.settings.Categories[idx+1:]...)
		fallback := s.settings.Categories[0]
		for i := range s.meds {
			if strings.EqualFold(s.meds[i].Category, name) {
				s.meds[i].Category = fallback
				medsChanged = true
			}
		}
	default:
		return s.settings.Categories, errors.New("invalid action")
	}

	if err := s.writeJSONFile("settings.json", s.settings, s.settings.EncryptionEnabled); err != nil {
		return s.settings.Categories, err
	}
	if medsChanged {
		if err := s.writeJSONFile("medicines.json", s.meds, s.settings.EncryptionEnabled); err != nil {
			return s.settings.Categories, err
		}
	}
	cp := make([]string, len(s.settings.Categories))
	copy(cp, s.settings.Categories)
	return cp, nil
}

func (s *VaultStore) VerifyStaffPin(pin string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if strings.TrimSpace(s.settings.StaffPinHash) == "" || strings.TrimSpace(pin) == "" {
		return false
	}
	return hashPin(s.settings.StaffPinSalt, pin) == s.settings.StaffPinHash
}

func (s *VaultStore) SetStaffPin(pin string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	pin = strings.TrimSpace(pin)
	if pin == "" {
		s.settings.StaffPinSalt = ""
		s.settings.StaffPinHash = ""
	} else {
		salt := randomHex(12)
		s.settings.StaffPinSalt = salt
		s.settings.StaffPinHash = hashPin(salt, pin)
	}
	return s.writeJSONFile("settings.json", s.settings, s.settings.EncryptionEnabled)
}

func (s *VaultStore) ValidateCoupon(code string, subtotal float64, consume bool) (Coupon, float64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	code = strings.ToUpper(strings.TrimSpace(code))
	if code == "" {
		return Coupon{}, 0, errors.New("enter a coupon code")
	}
	for i := range s.settings.Coupons {
		c := &s.settings.Coupons[i]
		if strings.ToUpper(strings.TrimSpace(c.Code)) == code {
			if !c.Active {
				return Coupon{}, 0, errors.New("coupon is currently paused")
			}
			if c.MinOrder > 0 && subtotal < c.MinOrder {
				return Coupon{}, 0, fmt.Errorf("minimum order ₹%.0f required for %s", c.MinOrder, c.Code)
			}
			disc := 0.0
			if c.Type == "percent" {
				disc = subtotal * (c.Value / 100.0)
				if c.MaxDiscount > 0 && disc > c.MaxDiscount {
					disc = c.MaxDiscount
				}
			} else {
				disc = c.Value
			}
			if disc > subtotal {
				disc = subtotal
			}
			disc = math.Round(disc*100) / 100
			if consume && disc > 0 {
				c.UsedCount++
				_ = s.writeJSONFile("settings.json", s.settings, s.settings.EncryptionEnabled)
			}
			return *c, disc, nil
		}
	}
	return Coupon{}, 0, errors.New("invalid coupon code")
}

func (s *VaultStore) ManageCoupon(action string, cp Coupon) ([]Coupon, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp.Code = strings.ToUpper(strings.TrimSpace(cp.Code))
	if cp.Code == "" {
		return s.settings.Coupons, errors.New("coupon code required")
	}
	switch action {
	case "save":
		if cp.Type != "percent" && cp.Type != "flat" {
			cp.Type = "percent"
		}
		if cp.Value <= 0 {
			return s.settings.Coupons, errors.New("discount value must be > 0")
		}
		updated := false
		for i := range s.settings.Coupons {
			if strings.ToUpper(s.settings.Coupons[i].Code) == cp.Code {
				cp.UsedCount = s.settings.Coupons[i].UsedCount
				s.settings.Coupons[i] = cp
				updated = true
				break
			}
		}
		if !updated {
			s.settings.Coupons = append([]Coupon{cp}, s.settings.Coupons...)
		}
	case "toggle":
		for i := range s.settings.Coupons {
			if strings.ToUpper(s.settings.Coupons[i].Code) == cp.Code {
				s.settings.Coupons[i].Active = !s.settings.Coupons[i].Active
				break
			}
		}
	case "delete":
		for i := range s.settings.Coupons {
			if strings.ToUpper(s.settings.Coupons[i].Code) == cp.Code {
				s.settings.Coupons = append(s.settings.Coupons[:i], s.settings.Coupons[i+1:]...)
				break
			}
		}
	default:
		return s.settings.Coupons, errors.New("invalid coupon action")
	}
	if err := s.writeJSONFile("settings.json", s.settings, s.settings.EncryptionEnabled); err != nil {
		return s.settings.Coupons, err
	}
	out := make([]Coupon, len(s.settings.Coupons))
	copy(out, s.settings.Coupons)
	return out, nil
}

func (s *VaultStore) LoadFullDemoPack() (map[string]int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureCategoriesLocked()
	now := time.Now()
	nowISO := now.Format(time.RFC3339)
	expGood := now.AddDate(1, 4, 0).Format("2006-01-02")
	expSoon := now.AddDate(0, 0, 28).Format("2006-01-02")
	dueSoon := now.AddDate(0, 0, 2).Format("2006-01-02")
	dueOver := now.AddDate(0, 0, -1).Format("2006-01-02")
	lastFill := now.AddDate(0, 0, -28).Format("2006-01-02")

	// Remove any previous demo entries first so Load is idempotent
	s.clearDemoLocked()

	demoMeds := []Medicine{
		{ID: "MED-DEMO-01", Name: "Dolo 650 Tablet", Category: "Medicines", Composition: "Paracetamol 650mg", Manufacturer: "Micro Labs", PackSize: "Strip of 15", Description: "Fever and mild-to-moderate body pain relief.", Rack: "A-1", Batch: "DL650A", Qty: 60, MRP: 34, SalePrice: 30, ExpiryDate: expGood, RequiresRx: false, ShowInOTC: true, UpdatedAt: nowISO},
		{ID: "MED-DEMO-02", Name: "Zandu Balm", Category: "Wellness", Composition: "Menthol, Gaultheria Oil", Manufacturer: "Emami", PackSize: "25 ml Bottle", Description: "Fast relief from headache, body ache and cold.", Rack: "B-2", Batch: "ZB25M", Qty: 25, MRP: 95, SalePrice: 88, ExpiryDate: expGood, RequiresRx: false, ShowInOTC: true, UpdatedAt: nowISO},
		{ID: "MED-DEMO-03", Name: "Parachute 100% Pure Coconut Oil", Category: "Personal Care", Composition: "Pure Coconut Oil", Manufacturer: "Marico", PackSize: "200 ml Bottle", Description: "Natural nourishment for healthy hair and scalp.", Rack: "C-4", Batch: "PC200", Qty: 18, MRP: 99, SalePrice: 92, ExpiryDate: expGood, RequiresRx: false, ShowInOTC: true, UpdatedAt: nowISO},
		{ID: "MED-DEMO-04", Name: "Himalaya Gentle Baby Shampoo", Category: "Baby Care", Composition: "Hibiscus & Chickpea", Manufacturer: "Himalaya", PackSize: "200 ml Bottle", Description: "No-tears mild shampoo for soft baby hair.", Rack: "D-1", Batch: "HB200", Qty: 14, MRP: 185, SalePrice: 169, ExpiryDate: expGood, RequiresRx: false, ShowInOTC: true, UpdatedAt: nowISO},
		{ID: "MED-DEMO-05", Name: "Dettol Antiseptic Liquid", Category: "Personal Care", Composition: "Chloroxylenol 4.8%", Manufacturer: "Reckitt", PackSize: "250 ml Bottle", Description: "Trusted antiseptic protection for cuts and first aid.", Rack: "C-1", Batch: "DT250", Qty: 22, MRP: 158, SalePrice: 145, ExpiryDate: expGood, RequiresRx: false, ShowInOTC: true, UpdatedAt: nowISO},
		{ID: "MED-DEMO-06", Name: "Electral ORS Powder", Category: "Wellness", Composition: "WHO Oral Rehydration Salts", Manufacturer: "FDC", PackSize: "21.8 g Sachet", Description: "Restores body fluids and electrolytes quickly.", Rack: "B-1", Batch: "EL218", Qty: 50, MRP: 22, SalePrice: 20, ExpiryDate: expGood, RequiresRx: false, ShowInOTC: true, UpdatedAt: nowISO},
		{ID: "MED-DEMO-07", Name: "Volini Pain Relief Spray", Category: "Wellness", Composition: "Diclofenac & Methyl Salicylate", Manufacturer: "Sun Pharma", PackSize: "60 g Spray", Description: "Instant relief from back pain, joint pain and sprains.", Rack: "B-4", Batch: "VL60S", Qty: 12, MRP: 215, SalePrice: 195, ExpiryDate: expGood, RequiresRx: false, ShowInOTC: true, UpdatedAt: nowISO},
		{ID: "MED-DEMO-08", Name: "Dabur Chyawanprash", Category: "Wellness", Composition: "Amla & 40+ Ayurvedic Herbs", Manufacturer: "Dabur", PackSize: "500 g Jar", Description: "Daily immunity booster for the whole family.", Rack: "B-6", Batch: "DC500", Qty: 10, MRP: 245, SalePrice: 225, ExpiryDate: expGood, RequiresRx: false, ShowInOTC: true, UpdatedAt: nowISO},
		{ID: "MED-DEMO-09", Name: "Omron HEM-7120 BP Monitor", Category: "Devices", Composition: "Automatic Digital Arm Monitor", Manufacturer: "Omron", PackSize: "1 Unit + Cuff", Description: "Clinically validated home blood pressure monitor.", Rack: "E-1", Batch: "OM712", Qty: 6, MRP: 2350, SalePrice: 2099, ExpiryDate: expGood, RequiresRx: false, ShowInOTC: true, UpdatedAt: nowISO},
		{ID: "MED-DEMO-10", Name: "Accu-Chek Active Test Strips", Category: "Devices", Composition: "Blood Glucose Strips", Manufacturer: "Roche", PackSize: "Box of 50", Description: "Accurate sugar testing strips (demo near-expiry alert).", Rack: "E-2", Batch: "AC50E", Qty: 8, MRP: 999, SalePrice: 899, ExpiryDate: expSoon, RequiresRx: false, ShowInOTC: true, UpdatedAt: nowISO},
		{ID: "MED-DEMO-11", Name: "Telma 40 Tablet", Category: "Chronic Care", Composition: "Telmisartan 40mg", Manufacturer: "Glenmark", PackSize: "Strip of 15", Description: "Prescription blood pressure medicine (Rx required).", Rack: "A-8", Batch: "TM40R", Qty: 30, MRP: 235, SalePrice: 212, ExpiryDate: expGood, RequiresRx: true, ShowInOTC: true, UpdatedAt: nowISO},
		{ID: "MED-DEMO-12", Name: "Moov Pain Relief Cream", Category: "Wellness", Composition: "Wintergreen Oil & Turpentine", Manufacturer: "Reckitt", PackSize: "50 g Tube", Description: "Ayurvedic fast pain relief cream (demo low stock).", Rack: "B-5", Batch: "MV50L", Qty: 3, MRP: 189, SalePrice: 175, ExpiryDate: expGood, RequiresRx: false, ShowInOTC: true, UpdatedAt: nowISO},
	}
	s.meds = append(demoMeds, s.meds...)

	demoOrders := []Order{
		{ID: "ORD-DEMO-101", CustomerName: "Ramesh Sharma (Demo)", Phone: "919829000101", Address: "Ward 4, Main Market, Palsana", Notes: "Please send fast", Items: []OrderItem{{MedID: "MED-DEMO-02", Name: "Zandu Balm", PackSize: "25 ml", Qty: 1, MRP: 95, SalePrice: 88}, {MedID: "MED-DEMO-03", Name: "Parachute Coconut Oil", PackSize: "200 ml", Qty: 1, MRP: 99, SalePrice: 92}}, Subtotal: 180, DeliveryFee: 0, BillAmount: 180, PaymentMethod: "upi", PaymentStatus: "paid", PaymentID: "PAY-DEMO-101", UTR: "432198765432", Status: "billed", CreatedAt: nowISO, UpdatedAt: nowISO},
		{ID: "ORD-DEMO-102", CustomerName: "Sunita Devi (Demo)", Phone: "919829000102", Address: "Near Bus Stand, Palsana", Notes: "Call before delivery", Items: []OrderItem{{MedID: "MED-DEMO-04", Name: "Himalaya Baby Shampoo", PackSize: "200 ml", Qty: 1, MRP: 185, SalePrice: 169}}, Subtotal: 169, DeliveryFee: 0, BillAmount: 169, PaymentMethod: "upi", PaymentStatus: "submitted", PaymentID: "PAY-DEMO-102", UTR: "432198765999", Status: "pending", CreatedAt: nowISO, UpdatedAt: nowISO},
		{ID: "ORD-DEMO-103", CustomerName: "Mahesh Ji (Demo)", Phone: "919829000103", Address: "Station Road, Palsana", Notes: "Used DEMO10 coupon", Items: []OrderItem{{MedID: "MED-DEMO-08", Name: "Dabur Chyawanprash", PackSize: "500 g", Qty: 1, MRP: 245, SalePrice: 225}}, Subtotal: 225, DeliveryFee: 0, CouponCode: "DEMO10", DiscountAmount: 22.5, BillAmount: 202.5, PaymentMethod: "cod", PaymentStatus: "cod", Status: "delivered", CreatedAt: nowISO, UpdatedAt: nowISO},
	}
	s.orders = append(demoOrders, s.orders...)

	vpa := s.settings.UpiVpa
	if vpa == "" {
		vpa = "demo@upi"
	}
	demoPays := []PaymentSession{
		{ID: "PAY-DEMO-101", OrderID: "ORD-DEMO-101", CustomerName: "Ramesh Sharma (Demo)", Phone: "919829000101", Note: "Demo verified UPI", Amount: 180.00, UpiVpa: vpa, MerchantName: s.settings.ShopName, UTR: "432198765432", Status: "verified", VerifiedBy: "sms-auto", Reconciled: true, ExpiresAt: now.Add(10 * time.Minute).Unix(), CreatedAt: nowISO, UpdatedAt: nowISO},
		{ID: "PAY-DEMO-102", OrderID: "ORD-DEMO-102", CustomerName: "Sunita Devi (Demo)", Phone: "919829000102", Note: "Demo UTR waiting verify", Amount: 169.00, UpiVpa: vpa, MerchantName: s.settings.ShopName, UTR: "432198765999", Status: "submitted", ExpiresAt: now.Add(10 * time.Minute).Unix(), CreatedAt: nowISO, UpdatedAt: nowISO},
	}
	s.payments = append(demoPays, s.payments...)

	demoInbox := []UpiCreditLog{
		{ID: "UPI-DEMO-101", UTR: "432198765432", Amount: 180.00, Sender: "Demo-SMS-Webhook", Snippet: "Rs. 180.00 credited to a/c via UPI Ref No 432198765432", MatchedOrderID: "ORD-DEMO-101", MatchedPayID: "PAY-DEMO-101", ReceivedAt: nowISO},
	}
	s.upiInbox = append(demoInbox, s.upiInbox...)

	demoRefills := []RefillRecord{
		{ID: "RF-DEMO-01", PatientName: "Shyam Lal Ji (Demo)", Phone: "919829000201", Condition: "BP / Sugar", Medicines: "Telma 40, Glycomet GP1", CycleDays: 30, LastFillDate: lastFill, NextDueDate: dueSoon, Active: true, CreatedAt: nowISO},
		{ID: "RF-DEMO-02", PatientName: "Kamla Devi (Demo)", Phone: "919829000202", Condition: "Thyroid", Medicines: "Thyronorm 50mcg", CycleDays: 30, LastFillDate: lastFill, NextDueDate: dueOver, Active: true, CreatedAt: nowISO},
	}
	s.refills = append(demoRefills, s.refills...)

	demoCoupons := []Coupon{
		{Code: "DEMO10", Type: "percent", Value: 10, MinOrder: 100, MaxDiscount: 100, Active: true, UsedCount: 1, Note: "Demo 10% OFF"},
		{Code: "DEMO50", Type: "flat", Value: 50, MinOrder: 300, MaxDiscount: 50, Active: true, UsedCount: 0, Note: "Demo ₹50 OFF"},
	}
	s.settings.Coupons = append(demoCoupons, s.settings.Coupons...)

	enc := s.settings.EncryptionEnabled
	_ = s.writeJSONFile("medicines.json", s.meds, enc)
	_ = s.writeJSONFile("orders.json", s.orders, enc)
	_ = s.writeJSONFile("payments.json", s.payments, enc)
	_ = s.writeJSONFile("upi_inbox.json", s.upiInbox, enc)
	_ = s.writeJSONFile("refills.json", s.refills, enc)
	_ = s.writeJSONFile("settings.json", s.settings, enc)

	return map[string]int{
		"products": len(demoMeds),
		"orders":   len(demoOrders),
		"payments": len(demoPays),
		"refills":  len(demoRefills),
		"coupons":  len(demoCoupons),
	}, nil
}

func (s *VaultStore) clearDemoLocked() int {
	removed := 0
	keepMeds := s.meds[:0]
	for _, m := range s.meds {
		if strings.HasPrefix(m.ID, "MED-DEMO-") {
			removed++
			continue
		}
		keepMeds = append(keepMeds, m)
	}
	s.meds = keepMeds

	keepOrds := s.orders[:0]
	for _, o := range s.orders {
		if strings.HasPrefix(o.ID, "ORD-DEMO-") {
			removed++
			continue
		}
		keepOrds = append(keepOrds, o)
	}
	s.orders = keepOrds

	keepPays := s.payments[:0]
	for _, p := range s.payments {
		if strings.HasPrefix(p.ID, "PAY-DEMO-") {
			removed++
			continue
		}
		keepPays = append(keepPays, p)
	}
	s.payments = keepPays

	keepInbox := s.upiInbox[:0]
	for _, c := range s.upiInbox {
		if strings.HasPrefix(c.ID, "UPI-DEMO-") {
			removed++
			continue
		}
		keepInbox = append(keepInbox, c)
	}
	s.upiInbox = keepInbox

	keepRefills := s.refills[:0]
	for _, r := range s.refills {
		if strings.HasPrefix(r.ID, "RF-DEMO-") {
			removed++
			continue
		}
		keepRefills = append(keepRefills, r)
	}
	s.refills = keepRefills

	keepCoupons := s.settings.Coupons[:0]
	for _, cp := range s.settings.Coupons {
		if strings.HasPrefix(strings.ToUpper(cp.Code), "DEMO") {
			removed++
			continue
		}
		keepCoupons = append(keepCoupons, cp)
	}
	s.settings.Coupons = keepCoupons
	return removed
}

func (s *VaultStore) ClearDemoData() (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	removed := s.clearDemoLocked()
	enc := s.settings.EncryptionEnabled
	_ = s.writeJSONFile("medicines.json", s.meds, enc)
	_ = s.writeJSONFile("orders.json", s.orders, enc)
	_ = s.writeJSONFile("payments.json", s.payments, enc)
	_ = s.writeJSONFile("upi_inbox.json", s.upiInbox, enc)
	_ = s.writeJSONFile("refills.json", s.refills, enc)
	_ = s.writeJSONFile("settings.json", s.settings, enc)
	return removed, nil
}
