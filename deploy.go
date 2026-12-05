package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type DeployStatus struct {
	State       string `json:"state"` // idle, building, success, failed
	Stage       string `json:"stage"` // idle, queued, fetching, building, swapping, restarting, failed
	ErrorMsg    string `json:"error_msg,omitempty"`
	Trigger     string `json:"trigger"`
	Commit      string `json:"commit"`
	StartedAt   string `json:"started_at"`
	FinishedAt  string `json:"finished_at"`
	Log         string `json:"log"`
}

type AutoDeployer struct {
	mu     sync.Mutex
	store  *VaultStore
	status DeployStatus
}

func NewAutoDeployer(store *VaultStore) *AutoDeployer {
	return &AutoDeployer{
		store: store,
		status: DeployStatus{
			State: "idle",
			Stage: "idle",
		},
	}
}

func (d *AutoDeployer) GetStatus() DeployStatus {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.status
}

func verifyGitHubSignature(secret string, body []byte, sigHeader string) bool {
	if secret == "" || !strings.HasPrefix(sigHeader, "sha256=") {
		return false
	}
	gotHex := strings.TrimPrefix(sigHeader, "sha256=")
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	expectedHex := hex.EncodeToString(mac.Sum(nil))
	return hmac.Equal([]byte(gotHex), []byte(expectedHex))
}

func (d *AutoDeployer) TriggerAsync(trigger string) (bool, string) {
	d.mu.Lock()
	if d.status.State == "building" {
		d.mu.Unlock()
		return false, "build already in progress"
	}
	d.status = DeployStatus{
		State:     "building",
		Stage:     "queued",
		Trigger:   trigger,
		StartedAt: time.Now().Format(time.RFC3339),
		Log:       fmt.Sprintf("[%s] Auto-build triggered (%s)...\n", time.Now().Format("15:04:05"), trigger),
	}
	d.mu.Unlock()

	go d.runBuildPipeline()
	return true, "build started"
}

func (d *AutoDeployer) setStage(st string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.status.Stage = st
}

func (d *AutoDeployer) appendLog(line string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.status.Log += line
	if len(d.status.Log) > 16000 {
		d.status.Log = d.status.Log[len(d.status.Log)-16000:]
	}
}

func (d *AutoDeployer) failBuild(errMsg string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.status.State = "failed"
	d.status.Stage = "failed"
	d.status.ErrorMsg = errMsg
	d.status.FinishedAt = time.Now().Format(time.RFC3339)
	d.status.Log += fmt.Sprintf("\n[ERROR] %s\n", errMsg)
}

func (d *AutoDeployer) runCmd(ctx context.Context, dir string, extraEnv []string, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), extraEnv...)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	return out.String(), err
}

func (d *AutoDeployer) runBuildPipeline() {
	cfg := d.store.GetSettings()
	repoDir := strings.TrimSpace(cfg.GitRepoDir)
	branch := strings.TrimSpace(cfg.GitBranch)
	binPath := strings.TrimSpace(cfg.GitBinaryPath)
	if branch == "" {
		branch = "main"
	}
	if repoDir == "" || binPath == "" {
		d.failBuild("git_repo_dir or git_binary_path is empty in Control Panel settings")
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	// 1. Fetch & hard reset to GitHub branch
	d.setStage("fetching")
	d.appendLog(fmt.Sprintf("$ git fetch origin %s\n", branch))
	if out, err := d.runCmd(ctx, repoDir, nil, "git", "fetch", "origin", branch); err != nil {
		d.appendLog(out)
		d.failBuild("git fetch failed: " + err.Error())
		return
	} else if out != "" {
		d.appendLog(out)
	}

	d.appendLog(fmt.Sprintf("$ git reset --hard origin/%s\n", branch))
	if out, err := d.runCmd(ctx, repoDir, nil, "git", "reset", "--hard", "origin/"+branch); err != nil {
		d.appendLog(out)
		d.failBuild("git reset failed: " + err.Error())
		return
	} else {
		d.appendLog(out)
	}

	commitOut, _ := d.runCmd(ctx, repoDir, nil, "git", "rev-parse", "--short", "HEAD")
	commitHash := strings.TrimSpace(commitOut)

	// 2. Compile with GOMAXPROCS=1 so 1 GB VPS never hits OOM
	d.setStage("building")
	tmpBin := binPath + ".new"
	if err := os.MkdirAll(filepath.Dir(binPath), 0755); err != nil {
		d.failBuild("mkdir binary dir failed: " + err.Error())
		return
	}
	d.appendLog(fmt.Sprintf("$ CGO_ENABLED=0 GOMAXPROCS=1 go build -ldflags=\"-s -w\" -o %s .\n", tmpBin))
	buildEnv := []string{"CGO_ENABLED=0", "GOMAXPROCS=1", "HOME=/tmp", "GOCACHE=/tmp/medico-gocache", "GOPATH=/tmp/medico-gopath", "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:/snap/bin:/usr/local/go/bin"}
	if out, err := d.runCmd(ctx, repoDir, buildEnv, "go", "build", "-ldflags=-s -w", "-o", tmpBin, "."); err != nil {
		d.appendLog(out)
		_ = os.Remove(tmpBin)
		d.failBuild("go build failed: " + err.Error())
		return
	} else if out != "" {
		d.appendLog(out)
	}

	// 3. Atomic swap binary
	d.setStage("swapping")
	if err := os.Chmod(tmpBin, 0755); err != nil {
		_ = os.Remove(tmpBin)
		d.failBuild("chmod failed: " + err.Error())
		return
	}
	if err := os.Rename(tmpBin, binPath); err != nil {
		_ = os.Remove(tmpBin)
		d.failBuild("atomic binary swap failed: " + err.Error())
		return
	}

	d.mu.Lock()
	d.status.State = "success"
	d.status.Stage = "restarting"
	d.status.Commit = commitHash
	d.status.FinishedAt = time.Now().Format(time.RFC3339)
	d.status.Log += fmt.Sprintf("\n[OK] Build %s swapped atomically! Restarting service in 2s...\n", commitHash)
	d.mu.Unlock()

	// 4. Clean exit after 2s so systemd (Restart=always) boots the new binary immediately
	go func() {
		time.Sleep(2 * time.Second)
		log.Printf("Auto-deploy succeeded (commit %s). Exiting cleanly for systemd restart...", commitHash)
		os.Exit(0)
	}()
}

func (s *Server) handleGitHubWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	cfg := s.store.GetSettings()
	if !cfg.GitAutoDeploy {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "github auto-deploy is disabled in CP"})
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "failed to read payload"})
		return
	}

	sig := r.Header.Get("X-Hub-Signature-256")
	if !verifyGitHubSignature(cfg.GitWebhookSecret, body, sig) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid webhook signature"})
		return
	}

	event := r.Header.Get("X-GitHub-Event")
	if event == "ping" {
		writeJSON(w, http.StatusOK, map[string]string{"ok": "pong"})
		return
	}
	if event != "push" {
		writeJSON(w, http.StatusOK, map[string]string{"ignored": event})
		return
	}

	var payload struct {
		Ref string `json:"ref"`
	}
	_ = json.Unmarshal(body, &payload)
	wantRef := "refs/heads/" + strings.TrimSpace(cfg.GitBranch)
	if cfg.GitBranch != "" && payload.Ref != "" && payload.Ref != wantRef {
		writeJSON(w, http.StatusOK, map[string]string{"ignored_ref": payload.Ref})
		return
	}

	ok, msg := s.deployer.TriggerAsync("github-webhook")
	if !ok {
		writeJSON(w, http.StatusConflict, map[string]string{"error": msg})
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "message": msg})
}

func (s *Server) handleDeployStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.deployer.GetStatus())
}

func (s *Server) handleDeployTrigger(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	ok, msg := s.deployer.TriggerAsync("manual-cp")
	if !ok {
		writeJSON(w, http.StatusConflict, map[string]string{"error": msg})
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "message": msg})
}
