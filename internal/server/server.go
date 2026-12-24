package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"hex/internal/auth"
	"hex/internal/engine"
	"hex/internal/schedule"
)

const (
	request_body_bytes_max  int64  = 1 << 20
	read_header_timeout_sec uint32 = 5
	shutdown_timeout_sec    uint32 = 5
	client_timeout_sec      uint32 = 30
	socket_dir_mode                = 0o700
	socket_file_mode               = 0o600
)

type HealthResponse struct {
	OK             bool   `json:"ok"`
	PID            int    `json:"pid"`
	AuthUnlocked   bool   `json:"auth_unlocked"`
	DefaultProfile string `json:"default_profile,omitempty"`
}

type Server struct {
	engine          *engine.Engine
	vault           *auth.Vault
	schedules       *schedule.Store
	scheduler       *schedule.Scheduler
	default_profile string
	mux             *http.ServeMux
}

func New(eng *engine.Engine, vault *auth.Vault) *Server {
	srv := &Server{
		engine:          eng,
		vault:           vault,
		default_profile: eng.Snapshot().Session.Profile,
		mux:             http.NewServeMux(),
	}
	srv.mux.HandleFunc("GET /health", srv.handleHealth)
	srv.mux.HandleFunc("GET /state", srv.handleState)
	srv.mux.HandleFunc("POST /command", srv.handleCommand)
	srv.mux.HandleFunc("POST /auth/unlock", srv.handleAuthUnlock)
	srv.mux.HandleFunc("POST /auth/lock", srv.handleAuthLock)
	srv.mux.HandleFunc("GET /schedules", srv.handleScheduleList)
	srv.mux.HandleFunc("POST /schedules", srv.handleScheduleAdd)
	srv.mux.HandleFunc("DELETE /schedules/{id}", srv.handleScheduleDelete)
	srv.mux.HandleFunc("POST /schedules/{id}/run", srv.handleScheduleRun)
	return srv
}

func (srv *Server) SetScheduler(store *schedule.Store, sched *schedule.Scheduler) {
	srv.schedules = store
	srv.scheduler = sched
}

func (srv *Server) Handler() http.Handler {
	return srv.mux
}

func (srv *Server) ServeUnix(ctx context.Context, socket_path string) error {
	dir := filepath.Dir(socket_path)
	if err := os.MkdirAll(dir, socket_dir_mode); err != nil {
		return fmt.Errorf("create socket dir: %w", err)
	}
	if err := removeStaleSocket(socket_path); err != nil {
		return err
	}

	listener, err := net.Listen("unix", socket_path)
	if err != nil {
		return fmt.Errorf("listen unix %q: %w", socket_path, err)
	}
	if err := os.Chmod(socket_path, socket_file_mode); err != nil {
		_ = listener.Close()
		_ = os.Remove(socket_path)
		return err
	}
	defer func() { _ = os.Remove(socket_path) }()
	return srv.serveListener(ctx, listener)
}

func (srv *Server) ServeTCP(ctx context.Context, listen_addr string) error {
	if err := validateLoopbackAddr(listen_addr); err != nil {
		return err
	}
	listener, err := net.Listen("tcp", listen_addr)
	if err != nil {
		return fmt.Errorf("listen tcp %q: %w", listen_addr, err)
	}
	return srv.serveListener(ctx, listener)
}

func (srv *Server) serveListener(ctx context.Context, listener net.Listener) error {
	http_server := &http.Server{
		Handler:           srv.mux,
		ReadHeaderTimeout: time.Duration(read_header_timeout_sec) * time.Second,
	}

	err_ch := make(chan error, 1)
	go func() {
		err_ch <- http_server.Serve(listener)
	}()

	select {
	case <-ctx.Done():
		shutdown_ctx, cancel := context.WithTimeout(
			context.Background(),
			time.Duration(shutdown_timeout_sec)*time.Second,
		)
		defer cancel()
		_ = http_server.Shutdown(shutdown_ctx)
		return nil
	case err := <-err_ch:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

func (srv *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	unlocked := srv.vault != nil && srv.vault.IsUnlocked()
	writeJSON(w, http.StatusOK, HealthResponse{
		OK:             true,
		PID:            os.Getpid(),
		AuthUnlocked:   unlocked,
		DefaultProfile: srv.default_profile,
	})
}

func (srv *Server) handleState(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, srv.engine.Snapshot())
}

func (srv *Server) handleCommand(w http.ResponseWriter, r *http.Request) {
	var cmd engine.Command
	if err := decodeBoundedJSON(r.Body, &cmd); err != nil {
		writeJSON(w, http.StatusBadRequest, engine.CommandResult{OK: false, Message: err.Error()})
		return
	}
	result, err := srv.engine.DispatchCommand(r.Context(), cmd)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, result)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (srv *Server) handleAuthUnlock(w http.ResponseWriter, r *http.Request) {
	if srv.vault == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"ok": false, "message": "auth vault not configured",
		})
		return
	}
	var req struct {
		Passphrase string `json:"passphrase"`
	}
	if err := decodeBoundedJSON(r.Body, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "message": err.Error()})
		return
	}
	pass_bytes := []byte(req.Passphrase)
	defer clear(pass_bytes)

	if err := srv.vault.Unlock(pass_bytes); err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "auth_unlocked": true})
}

func (srv *Server) handleAuthLock(w http.ResponseWriter, _ *http.Request) {
	if srv.vault != nil {
		srv.vault.Lock()
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "auth_unlocked": false})
}

func (srv *Server) handleScheduleList(w http.ResponseWriter, _ *http.Request) {
	if srv.schedules == nil {
		writeJSON(w, http.StatusOK, map[string]any{"jobs": []schedule.Job{}})
		return
	}
	_ = srv.schedules.Reload()
	writeJSON(w, http.StatusOK, map[string]any{"jobs": srv.schedules.List()})
}

func (srv *Server) handleScheduleAdd(w http.ResponseWriter, r *http.Request) {
	if srv.schedules == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"ok": false, "message": "scheduler unavailable",
		})
		return
	}
	var job schedule.Job
	if err := decodeBoundedJSON(r.Body, &job); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "message": err.Error()})
		return
	}
	created, err := srv.schedules.Add(job)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "job": created})
}

func (srv *Server) handleScheduleDelete(w http.ResponseWriter, r *http.Request) {
	if srv.schedules == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"ok": false, "message": "scheduler unavailable",
		})
		return
	}
	id := r.PathValue("id")
	if err := srv.schedules.Delete(id); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (srv *Server) handleScheduleRun(w http.ResponseWriter, r *http.Request) {
	if srv.scheduler == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"ok": false, "message": "scheduler unavailable",
		})
		return
	}
	summary, err := srv.scheduler.RunNow(r.Context(), r.PathValue("id"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "summary": summary})
}

func validateLoopbackAddr(addr string) error {
	host, _, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil {
		return fmt.Errorf("invalid listen address %q: %w", addr, err)
	}
	if host == "localhost" {
		return nil
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("server TCP listener must bind to loopback, got %q", host)
	}
	return nil
}

func removeStaleSocket(socket_path string) error {
	_, err := os.Stat(socket_path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	conn, dial_err := net.DialTimeout("unix", socket_path, 200*time.Millisecond)
	if dial_err == nil {
		_ = conn.Close()
		return fmt.Errorf("hex server is already listening on %s", socket_path)
	}
	return os.Remove(socket_path)
}

func decodeBoundedJSON(body io.Reader, target any) error {
	data, err := io.ReadAll(io.LimitReader(body, request_body_bytes_max+1))
	if err != nil {
		return err
	}
	if int64(len(data)) > request_body_bytes_max {
		return errors.New("request body exceeds size limit")
	}
	return json.Unmarshal(data, target)
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

type Client struct {
	http_client *http.Client
	base_url    string
}

func NewUnixClient(socket_path string) *Client {
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _ string, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, "unix", socket_path)
		},
	}
	return &Client{
		http_client: &http.Client{
			Transport: transport,
			Timeout:   time.Duration(client_timeout_sec) * time.Second,
		},
		base_url: "http://hex.local",
	}
}

func (client *Client) Health(ctx context.Context) (HealthResponse, error) {
	var resp HealthResponse
	err := client.doJSON(ctx, http.MethodGet, "/health", nil, &resp)
	return resp, err
}

func (client *Client) State(ctx context.Context) (engine.StateSnapshot, error) {
	var snap engine.StateSnapshot
	err := client.doJSON(ctx, http.MethodGet, "/state", nil, &snap)
	return snap, err
}

func (client *Client) SendCommand(
	ctx context.Context,
	cmd engine.Command,
) (engine.CommandResult, error) {
	var result engine.CommandResult
	err := client.doJSON(ctx, http.MethodPost, "/command", cmd, &result)
	return result, err
}

func (client *Client) RunSchedule(ctx context.Context, id string) (string, error) {
	var out struct {
		OK      bool   `json:"ok"`
		Summary string `json:"summary"`
		Message string `json:"message"`
	}
	err := client.doJSON(ctx, http.MethodPost, "/schedules/"+id+"/run", nil, &out)
	if err != nil {
		return "", err
	}
	if !out.OK {
		return "", errors.New(out.Message)
	}
	return out.Summary, nil
}

func (client *Client) UnlockAuth(ctx context.Context, passphrase string) error {
	var out struct {
		OK      bool   `json:"ok"`
		Message string `json:"message"`
	}
	err := client.doJSON(ctx, http.MethodPost, "/auth/unlock", map[string]string{
		"passphrase": passphrase,
	}, &out)
	if err != nil {
		return err
	}
	if !out.OK {
		return errors.New(out.Message)
	}
	return nil
}

func (client *Client) doJSON(
	ctx context.Context,
	method string,
	path string,
	payload any,
	out any,
) error {
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, client.base_url+path, body)
	if err != nil {
		return err
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.http_client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	if err := decodeBoundedJSON(resp.Body, out); err != nil {
		return fmt.Errorf("HTTP %d: %w", resp.StatusCode, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("server returned HTTP %d", resp.StatusCode)
	}
	return nil
}
