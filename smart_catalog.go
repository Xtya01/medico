package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var (
	reBarcodeDigits = regexp.MustCompile(`^\d{8,14}$`)
	reJSONFence     = regexp.MustCompile("(?s)```(?:json)?\\s*(\\{.*?\\})\\s*```")
)

type ProductLookupItem struct {
	Name         string `json:"name"`
	Manufacturer string `json:"manufacturer"`
	PackSize     string `json:"pack_size"`
	Category     string `json:"category"`
	ImageURL     string `json:"image_url"`
	Barcode      string `json:"barcode"`
	Source       string `json:"source"`
}

func isSafePublicImageURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return false
	}
	h := strings.ToLower(u.Hostname())
	if h == "localhost" || strings.HasPrefix(h, "127.") || strings.HasPrefix(h, "10.") ||
		strings.HasPrefix(h, "192.168.") || strings.HasPrefix(h, "169.254.") || strings.HasPrefix(h, "172.16.") ||
		h == "::1" {
		return false
	}
	return true
}

func downloadAndCacheProductImage(dataDir, rawURL string) (string, error) {
	if !isSafePublicImageURL(rawURL) {
		return "", fmt.Errorf("invalid or non-HTTPS image URL")
	}
	client := &http.Client{Timeout: 8 * time.Second}
	req, err := http.NewRequest(http.MethodGet, strings.TrimSpace(rawURL), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "MedicoPharmacy/5.2 (+https://medicoa.pp.ua)")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("image fetch HTTP %d", resp.StatusCode)
	}
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if !strings.HasPrefix(ct, "image/") {
		return "", fmt.Errorf("URL did not return an image")
	}
	ext := ".jpg"
	if strings.Contains(ct, "png") {
		ext = ".png"
	} else if strings.Contains(ct, "webp") {
		ext = ".webp"
	}
	imgBytes, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil || len(imgBytes) < 100 {
		return "", fmt.Errorf("failed to read image bytes")
	}
	fname := randomID("PRD") + ext
	if err := atomicWriteFile(filepath.Join(dataDir, "products", fname), imgBytes, 0644); err != nil {
		return "", err
	}
	return fname, nil
}

// POST /api/admin/products/fetch-image — downloads a real HTTPS product image and caches it locally
func (s *Server) handleProductFetchImage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var body struct {
		ImageURL string `json:"image_url"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	fname, err := downloadAndCacheProductImage(s.store.dataDir, body.ImageURL)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "image_file": fname})
}

// POST /api/admin/products/lookup — Free Barcode (EAN-13) or Name lookup across Open Beauty/Products/Food Facts
func (s *Server) handleProductLookup(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var body struct {
		Query string `json:"query"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	q := strings.TrimSpace(body.Query)
	if q == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "enter barcode or product name"})
		return
	}

	client := &http.Client{Timeout: 8 * time.Second}
	results := make([]ProductLookupItem, 0, 8)
	seen := make(map[string]bool)

	if reBarcodeDigits.MatchString(q) {
		endpoints := []struct {
			name string
			url  string
		}{
			{"OpenBeautyFacts", "https://world.openbeautyfacts.org/api/v2/product/" + q + ".json"},
			{"OpenProductsFacts", "https://world.openproductsfacts.org/api/v2/product/" + q + ".json"},
			{"OpenFoodFacts", "https://world.openfoodfacts.org/api/v2/product/" + q + ".json"},
		}
		for _, ep := range endpoints {
			req, _ := http.NewRequest(http.MethodGet, ep.url, nil)
			req.Header.Set("User-Agent", "MedicoPharmacy/5.2")
			resp, err := client.Do(req)
			if err != nil {
				continue
			}
			var parsed struct {
				Status  int `json:"status"`
				Product struct {
					ProductName string `json:"product_name"`
					Brands      string `json:"brands"`
					Quantity    string `json:"quantity"`
					ImageFront  string `json:"image_front_url"`
					ImageURL    string `json:"image_url"`
				} `json:"product"`
			}
			_ = json.NewDecoder(io.LimitReader(resp.Body, 512<<10)).Decode(&parsed)
			resp.Body.Close()
			if parsed.Status == 1 && strings.TrimSpace(parsed.Product.ProductName) != "" {
				img := strings.TrimSpace(parsed.Product.ImageFront)
				if img == "" {
					img = strings.TrimSpace(parsed.Product.ImageURL)
				}
				results = append(results, ProductLookupItem{
					Name:         strings.TrimSpace(parsed.Product.ProductName),
					Manufacturer: strings.TrimSpace(parsed.Product.Brands),
					PackSize:     strings.TrimSpace(parsed.Product.Quantity),
					Category:     "Personal Care",
					ImageURL:     img,
					Barcode:      q,
					Source:       ep.name,
				})
				break
			}
		}
	} else {
		enc := url.QueryEscape(q)
		searchEndpoints := []struct {
			name string
			cat  string
			url  string
		}{
			{"OpenBeautyFacts", "Personal Care", "https://world.openbeautyfacts.org/cgi/search.pl?search_terms=" + enc + "&search_simple=1&action=process&json=1&page_size=6"},
			{"OpenProductsFacts", "Wellness", "https://world.openproductsfacts.org/cgi/search.pl?search_terms=" + enc + "&search_simple=1&action=process&json=1&page_size=4"},
		}
		for _, ep := range searchEndpoints {
			req, _ := http.NewRequest(http.MethodGet, ep.url, nil)
			req.Header.Set("User-Agent", "MedicoPharmacy/5.2")
			resp, err := client.Do(req)
			if err != nil {
				continue
			}
			var parsed struct {
				Products []struct {
					Code        string `json:"code"`
					ProductName string `json:"product_name"`
					Brands      string `json:"brands"`
					Quantity    string `json:"quantity"`
					ImageFront  string `json:"image_front_small_url"`
					ImageURL    string `json:"image_url"`
				} `json:"products"`
			}
			_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&parsed)
			resp.Body.Close()
			for _, p := range parsed.Products {
				name := strings.TrimSpace(p.ProductName)
				img := strings.TrimSpace(p.ImageFront)
				if img == "" {
					img = strings.TrimSpace(p.ImageURL)
				}
				if name == "" || img == "" || seen[img] {
					continue
				}
				seen[img] = true
				results = append(results, ProductLookupItem{
					Name:         name,
					Manufacturer: strings.TrimSpace(p.Brands),
					PackSize:     strings.TrimSpace(p.Quantity),
					Category:     ep.cat,
					ImageURL:     img,
					Barcode:      p.Code,
					Source:       ep.name,
				})
				if len(results) >= 8 {
					break
				}
			}
			if len(results) >= 8 {
				break
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "results": results})
}

// POST /api/admin/ai/scan-product — Saves real camera photo + calls Gemini Vision to auto-fill all product fields
func (s *Server) handleAIScanProduct(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 3<<20)
	if err := r.ParseMultipartForm(3 << 20); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "photo too large (max 3MB)"})
		return
	}
	file, header, err := r.FormFile("image")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "image file required"})
		return
	}
	defer file.Close()

	ext := strings.ToLower(filepath.Ext(header.Filename))
	mimeType := "image/jpeg"
	if ext == ".png" {
		mimeType = "image/png"
	} else if ext == ".webp" {
		mimeType = "image/webp"
	} else {
		ext = ".jpg"
	}

	imgBytes, err := io.ReadAll(io.LimitReader(file, 3<<20))
	if err != nil || len(imgBytes) < 100 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "failed to read photo"})
		return
	}

	// Always save the real camera photo locally first so it attaches to the product immediately
	fname := randomID("PRD") + ext
	if err := atomicWriteFile(filepath.Join(s.store.dataDir, "products", fname), imgBytes, 0644); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to save photo"})
		return
	}

	cfg := s.store.GetSettings()
	apiKey := strings.TrimSpace(cfg.GeminiApiKey)
	if apiKey == "" {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":         true,
			"ai_used":    false,
			"image_file": fname,
			"message":    "Photo saved! Add your free Gemini API Key in Settings & Vault to enable automatic AI field reading.",
		})
		return
	}

	catsStr := strings.Join(cfg.Categories, ", ")
	prompt := fmt.Sprintf(`You are an Indian pharmacy & retail product catalog assistant. Read this product photo (medicine strip, balm, shampoo, hair oil, syrup, wellness or baby care pack) and return ONLY valid JSON with these exact keys:
{
  "name": "full product brand & name as printed",
  "category": "pick the closest match from: [%s]",
  "composition": "active salt or key ingredients if printed, else empty string",
  "manufacturer": "brand or pharma company name",
  "pack_size": "e.g. 100ml, 25g, Strip of 15",
  "mrp": 0,
  "batch": "batch number if visible, else empty string",
  "expiry_date": "YYYY-MM-DD if visible (use day 28 if only MM/YYYY), else empty string",
  "description": "short 1-line helpful use description in simple English",
  "requires_rx": false
}
Do not guess invisible MRP or batch numbers (use 0 or empty string if not readable). Output raw JSON only.`, catsStr)

	payload := map[string]any{
		"contents": []map[string]any{
			{
				"parts": []map[string]any{
					{"text": prompt},
					{
						"inline_data": map[string]string{
							"mime_type": mimeType,
							"data":      base64.StdEncoding.EncodeToString(imgBytes),
						},
					},
				},
			},
		},
		"generationConfig": map[string]any{
			"temperature":      0.1,
			"responseMimeType": "application/json",
		},
	}
	reqBytes, _ := json.Marshal(payload)
	endpoint := "https://generativelanguage.googleapis.com/v1beta/models/gemini-2.5-flash:generateContent?key=" + url.QueryEscape(apiKey)
	client := &http.Client{Timeout: 20 * time.Second}
	resp, err := client.Post(endpoint, "application/json", bytes.NewReader(reqBytes))
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":         true,
			"ai_used":    false,
			"image_file": fname,
			"message":    "Photo saved, but Gemini AI call failed: " + err.Error(),
		})
		return
	}
	defer resp.Body.Close()

	var gemResp struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text string `json:"text"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&gemResp)
	if gemResp.Error != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":         true,
			"ai_used":    false,
			"image_file": fname,
			"message":    "Photo saved, Gemini API error: " + gemResp.Error.Message,
		})
		return
	}

	rawText := ""
	if len(gemResp.Candidates) > 0 && len(gemResp.Candidates[0].Content.Parts) > 0 {
		rawText = strings.TrimSpace(gemResp.Candidates[0].Content.Parts[0].Text)
	}
	if m := reJSONFence.FindStringSubmatch(rawText); len(m) == 2 {
		rawText = m[1]
	}

	var extracted struct {
		Name         string  `json:"name"`
		Category     string  `json:"category"`
		Composition  string  `json:"composition"`
		Manufacturer string  `json:"manufacturer"`
		PackSize     string  `json:"pack_size"`
		MRP          float64 `json:"mrp"`
		Batch        string  `json:"batch"`
		ExpiryDate   string  `json:"expiry_date"`
		Description  string  `json:"description"`
		RequiresRx   bool    `json:"requires_rx"`
	}
	if err := json.Unmarshal([]byte(rawText), &extracted); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":         true,
			"ai_used":    false,
			"image_file": fname,
			"message":    "Photo saved, could not parse AI response cleanly.",
		})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"ai_used":    true,
		"image_file": fname,
		"product":    extracted,
	})
}

// POST /api/admin/help/chat — Context-aware Admin Help Assistant (Gemini AI + Built-in Local Fallback)
func (s *Server) handleAdminHelpChat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var body struct {
		Message string `json:"message"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	msg := strings.TrimSpace(body.Message)
	if msg == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "message required"})
		return
	}

	cfg := s.store.GetSettings()
	localReply := localMedicoHelpAnswer(msg, cfg)
	apiKey := strings.TrimSpace(cfg.GeminiApiKey)
	if apiKey == "" {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "mode": "local", "reply": localReply})
		return
	}

	sysPrompt := fmt.Sprintf(`You are the built-in Admin Help Assistant inside Medico v5.5 Control Panel (/cp) for "%s".
Answer concisely in friendly Hinglish (max 5-6 short lines or bullets). Help the pharmacy owner/staff use their app.
Live Store State:
- Store Open: %v | UPI Enabled: %v | Merchant VPA set: %v | UPI Auto-Verify Webhook: %v | Gmail IMAP Enabled: %v
- Categories: %s
Key Features in /cp:
1. Overview Bento: Today/Month UPI stats, quick Store Open/Closed pill in topbar.
2. Live Orders: View parchi photo, set Bill amount, Save, print GST Bill (/invoice/<id>), generate UPI Pay Link, send WhatsApp update.
3. MeeraPay Gateway (3 sub-tabs): Quick Instant UPI Link & Ledger, Dual Auto-Verify (Android SMS Forwarder Webhook + 24x7 Gmail IMAP 16-char App Password), Bank CSV Reconcile & External Merchant API (X-API-Key).
4. Products & Stock (3 sub-tabs): Single Product + AI Photo Scan (camera photo auto-fills fields via Gemini) + Free Barcode/Name Auto-Image Fetch, Bulk Products CSV/Excel paste (with optional ImageURL), Category Manager.
5. 30-Day Refills: Track BP/Sugar/Thyroid patients and send WhatsApp reminders.
6. GitHub Auto-Deploy: Upload files to GitHub and tap Pull & Rebuild (or enable webhook).
7. Settings & Vault: AES-256-GCM JSON vault in /opt/medico/data/, change Admin PIN (default 1234), Gemini API Key, Backup/Restore .zip.
8. Real-world UPI tip: Use Merchant VPA (PhonePe/Paytm/GPay Business), and if a customer's direct app button fails due to UPI risk policy, tell them to tap "Save QR" and scan from gallery.

User Question: %s`, cfg.ShopName, cfg.StoreOpen, cfg.UpiEnabled, strings.TrimSpace(cfg.UpiVpa) != "", cfg.UpiAutoVerify, cfg.ImapEnabled, strings.Join(cfg.Categories, ", "), msg)

	payload := map[string]any{
		"contents": []map[string]any{
			{"parts": []map[string]any{{"text": sysPrompt}}},
		},
		"generationConfig": map[string]any{"temperature": 0.2},
	}
	reqBytes, _ := json.Marshal(payload)
	endpoint := "https://generativelanguage.googleapis.com/v1beta/models/gemini-2.5-flash:generateContent?key=" + url.QueryEscape(apiKey)
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Post(endpoint, "application/json", bytes.NewReader(reqBytes))
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "mode": "local", "reply": localReply})
		return
	}
	defer resp.Body.Close()

	var gemResp struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text string `json:"text"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 512<<10)).Decode(&gemResp)
	if len(gemResp.Candidates) > 0 && len(gemResp.Candidates[0].Content.Parts) > 0 {
		aiTxt := strings.TrimSpace(gemResp.Candidates[0].Content.Parts[0].Text)
		if aiTxt != "" {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "mode": "gemini", "reply": aiTxt})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "mode": "local", "reply": localReply})
}

func localMedicoHelpAnswer(q string, cfg ShopSettings) string {
	l := strings.ToLower(q)
	switch {
	case strings.Contains(l, "upi") || strings.Contains(l, "payment") || strings.Contains(l, "webhook") || strings.Contains(l, "macrodroid") || strings.Contains(l, "fail"):
		return "UPI Setup & Fix:
1) Settings & Vault mein apna Merchant UPI ID (PhonePe/Paytm/GPay Business) save karein.
2) Auto-Verify ke liye MeeraPay -> Dual Auto-Verify mein Android SMS Forwarder URL copy karke MacroDroid/SMS Forwarder app mein POST karein, ya Channel 2 (Gmail IMAP) ON karein.
3) Agar kisi customer ka direct App button risk-policy se fail ho, to checkout page par 'Save QR' dabakar PhonePe/GPay/Paytm -> Scan from Gallery se pay karne ko bolein."
	case strings.Contains(l, "imap") || strings.Contains(l, "gmail") || strings.Contains(l, "email"):
		return "24x7 Gmail IMAP Setup:
1) Apne Google Account -> Security -> 2-Step Verification ON karein.
2) 'App Passwords' search karke 16-character password generate karein.
3) MeeraPay -> Dual Auto-Verify -> Channel 2 mein imap.gmail.com:993, apna Gmail aur 16-char App Password save karke toggle ON kar dein. Phone band hone par bhi bank credit emails se auto-verify chalega."
	case strings.Contains(l, "csv") || strings.Contains(l, "bulk") || strings.Contains(l, "excel"):
		return "Bulk Product Import:
1) Products & Stock -> Bulk Products Entry tab kholein.
2) 'Sample CSV' download karke Excel/Google Sheets mein products bharein (14th column mein optional https:// ImageURL bhi daal sakte hain).
3) CSV upload karein ya direct rows paste karke 'Import All Products' daba dein."
	case strings.Contains(l, "photo") || strings.Contains(l, "image") || strings.Contains(l, "ai") || strings.Contains(l, "gemini") || strings.Contains(l, "barcode"):
		return "Product Photo & AI Scan:
1) Free Barcode/Name lookup ke liye 'Auto-Find Photo' mein barcode ya naam likhein (no API key needed).
2) Camera se photo khinch kar auto-fill ke liye Settings & Vault mein free Google AI Studio (Gemini) API Key save karein, fir Products -> 'AI Photo Scan' dabakar photo lein."
	case strings.Contains(l, "pin") || strings.Contains(l, "password") || strings.Contains(l, "backup") || strings.Contains(l, "database") || strings.Contains(l, "vault"):
		return "Database, PIN & Backup:
1) Saara data /opt/medico/data/ mein AES-256-GCM encrypted JSON files mein safe rehta hai.
2) Admin PIN change karne ke liye Settings & Vault -> New Admin PIN daal kar Save Profile karein.
3) Backup (.zip) button se kabhi bhi full backup download ya Restore (.zip) se wapas restore kar sakte hain."
	case strings.Contains(l, "deploy") || strings.Contains(l, "github") || strings.Contains(l, "update") || strings.Contains(l, "rebuild"):
		return "GitHub Auto-Deploy:
1) Nayi files GitHub repo (main branch) par upload karein.
2) /cp -> GitHub Auto-Deploy tab mein 'Pull & Rebuild' dabayein (ya Webhook ON karein) — 10 second mein binary build hokar live restart ho jayegi, data safe rahega."
	case strings.Contains(l, "category") || strings.Contains(l, "cat"):
		return "Category Manager:
Products & Stock -> Category Manager tab mein nayi category (jaise Ayurveda, Surgical, Skin Care) add, rename ya delete kar sakte hain. Ye automatically storefront par bhi sync ho jati hain."
	default:
		return "Main aapki Medico CP mein madad ke liye ready hoon! Aap mujhse in topics par pooch sakte hain:
- UPI Auto-Verify & Risk-Policy Fix
- 24x7 Gmail IMAP App Password setup
- AI Photo Scan / Barcode Auto-Image / Bulk CSV
- Category Manager, PIN Change, Backup & GitHub Auto-Deploy
(Tip: Settings mein free Gemini API Key daalne par main full AI mode mein bhi jawab dunga!)"
	}
}
