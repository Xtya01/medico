# Medico — Deploy Guide (Oracle Free Micro + GitHub + Cloudflare Tunnel)

Zero-dependency Pure Go single-binary Pharmacy & Self-Hosted UPI Gateway app (`medico`) for **Meera Medicose** (`https://medicoa.pp.ua`).

---

## 1. GitHub Par Code Upload Karo
Is ZIP ko extract karke saari files apne GitHub repo me push kar do:
```bash
git init
git add .
git commit -m "Initial Medico v3.2 release"
git branch -M main
git remote add origin https://github.com/<TUMHARA_USER>/<TUMHARA_REPO>.git
git push -u origin main
```

---

## 2. Oracle Free Micro (1 GB RAM) VPS Setup
SSH se Oracle Ubuntu VPS me login karke ye commands chalao:

```bash
# 2.1 Permanent 1 GB Swap (taaki Go build kabhi RAM crash na kare)
sudo fallocate -l 1G /swapfile && sudo chmod 600 /swapfile
sudo mkswap /swapfile && sudo swapon /swapfile
echo '/swapfile none swap sw 0 0' | sudo tee -a /etc/fstab

# 2.2 Git aur Go install karo
sudo apt update && sudo apt install -y git curl
sudo snap install go --classic
go version
```

---

## 3. GitHub Se Pull, Build & 24x7 Service Start
```bash
sudo mkdir -p /opt/medico
sudo git clone https://github.com/<TUMHARA_USER>/<TUMHARA_REPO>.git /opt/medico/src
cd /opt/medico/src

# Safe single-core build (1 GB VPS friendly)
CGO_ENABLED=0 GOMAXPROCS=1 go build -ldflags="-s -w" -o /opt/medico/medico .

# Systemd service install & start
sudo cp /opt/medico/src/medico.service /etc/systemd/system/medico.service
sudo systemctl daemon-reload
sudo systemctl enable --now medico
sudo systemctl status medico
```

---

## 4. Cloudflare Tunnel Connect Karo (`https://medicoa.pp.ua`)
Oracle me koi bhi port open karne ki zaroorat nahi hai:

1. **Cloudflare Zero Trust Dashboard** → **Networks → Tunnels → Create a tunnel → Cloudflared** → Name: `medico` → **Save**.
2. **Debian / Ubuntu (64-bit)** select karke jo 2 commands dikhen (`cloudflared` install + `sudo cloudflared service install <TOKEN>`), unhe VPS terminal me run karo.
3. **Public Hostname** tab me add karo:
   - **Domain:** `medicoa.pp.ua` (Subdomain blank)
   - **Service Type:** `HTTP`
   - **URL:** `localhost:8080`
4. Cloudflare Dashboard → **SSL/TLS → Overview** ko **Flexible** ya **Full** rakho aur **Always Use HTTPS** ON kar do.

---

## 5. Live URLs & First-Time Setup
- **Customer Storefront:** `https://medicoa.pp.ua/`
- **Admin Control Panel:** `https://medicoa.pp.ua/cp` (Default PIN: `1234` — turant change karein)
- **Payment Gateway Panel:** `https://medicoa.pp.ua/pay-panel`

### GitHub Auto-Deploy Connect Karo
1. `https://medicoa.pp.ua/cp` → **GitHub Auto-Deploy** tab se **Webhook URL** (`https://medicoa.pp.ua/api/webhook/github`) aur **Secret** copy karo.
2. GitHub Repo → **Settings → Webhooks → Add webhook** → Content type `application/json` → **Just the `push` event** → Save.
3. Ab jab bhi GitHub par code push karoge, server khud `git pull` + `go build` + restart ho jayega!

### Payment Gateway Setup (`/pay-panel`)
1. `/cp` → **Settings & UPI** me apna **Merchant UPI ID (VPA)** aur **WhatsApp Number** save karo.
2. `/pay-panel` → **Dual Auto-Verify** me **Android SMS Webhook** (`https://medicoa.pp.ua/api/webhook/upi-sms?token=...`) ya **24x7 Gmail IMAP** (Gmail App Password) on kar lo.
