package main

import (
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

//go:embed ui/index.html
var indexHTML []byte

const appName = "Faxina"
const appVersion = "1.0.0"

var (
	token    string
	lastPing atomic.Int64
	appURL   string
)

func main() {
	noWindow := flag.Bool("no-window", false, "não abrir janela (modo de teste)")
	port := flag.Int("port", 0, "porta local")
	flag.Parse()

	if t := os.Getenv("FAXINA_TOKEN"); t != "" {
		token = t
	} else {
		b := make([]byte, 16)
		_, _ = rand.Read(b)
		token = hex.EncodeToString(b)
	}
	setupLog()

	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", *port))
	if err != nil {
		showError("Não foi possível iniciar o Faxina: " + err.Error())
		os.Exit(1)
	}
	app := newApp()
	mux := http.NewServeMux()
	mux.HandleFunc("/", app.handleIndex)
	mux.HandleFunc("/api/", app.handleAPI)
	go func() { _ = http.Serve(ln, mux) }()

	appURL = fmt.Sprintf("http://%s/?t=%s", ln.Addr().String(), token)
	if *noWindow {
		fmt.Println(appURL)
		select {}
	}

	lastPing.Store(time.Now().Unix())
	app.setWindow(openWindow(appURL, false))
	app.monitor()
}

func setupLog() {
	dir := dataDir()
	_ = os.MkdirAll(dir, 0o755)
	f, err := os.OpenFile(filepath.Join(dir, "faxina.log"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err == nil {
		log.SetOutput(f)
	}
	log.Printf("%s %s iniciado", appName, appVersion)
}

// window is the app window (a browser in app mode). done is closed when it exits.
type window struct {
	done    chan struct{}
	kill    func()
	started time.Time
}

type App struct {
	mu      sync.Mutex
	state   string // idle, scanning, done, cleaning
	scanner *Scanner
	res     *Results
	clean   *CleanState
	win     *window
	winMu   sync.Mutex
	nextID  int
}

func newApp() *App { return &App{state: "idle"} }

func (a *App) setWindow(w *window) {
	a.winMu.Lock()
	a.win = w
	a.winMu.Unlock()
}

// monitor exits the process when the window is closed.
func (a *App) monitor() {
	for {
		time.Sleep(2 * time.Second)
		a.winMu.Lock()
		w := a.win
		a.winMu.Unlock()
		if w != nil && w.done != nil {
			select {
			case <-w.done:
				if time.Since(w.started) < 6*time.Second {
					// The browser handed the window to an existing process: fall back to heartbeat.
					a.winMu.Lock()
					if a.win == w {
						a.win = &window{started: w.started}
					}
					a.winMu.Unlock()
					continue
				}
				a.waitIdle()
				os.Exit(0)
			default:
			}
			continue
		}
		if time.Now().Unix()-lastPing.Load() > 180 {
			a.waitIdle()
			os.Exit(0)
		}
	}
}

func (a *App) waitIdle() {
	for {
		a.mu.Lock()
		s := a.state
		a.mu.Unlock()
		if s != "cleaning" {
			return
		}
		time.Sleep(time.Second)
	}
}

func (a *App) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/favicon.ico" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if r.URL.Query().Get("t") != token {
		http.Error(w, "Acesso negado", http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(indexHTML)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}

func (a *App) handleAPI(w http.ResponseWriter, r *http.Request) {
	host := r.Host
	if !strings.HasPrefix(host, "127.0.0.1:") || r.Header.Get("X-Token") != token {
		http.Error(w, "Acesso negado", http.StatusForbidden)
		return
	}
	var body struct {
		Drives  []string `json:"drives"`
		Dups    bool     `json:"dups"`
		LargeMB int64    `json:"largeMB"`
		IDs     []int    `json:"ids"`
		Recycle bool     `json:"recycle"`
		ID      int      `json:"id"`
		Idx     int      `json:"idx"`
	}
	if r.Method == http.MethodPost {
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&body)
	}
	switch strings.TrimPrefix(r.URL.Path, "/api/") {
	case "info":
		writeJSON(w, map[string]any{
			"drives":  listDrives(),
			"admin":   isAdmin(),
			"version": appVersion,
		})
	case "ping":
		lastPing.Store(time.Now().Unix())
		writeJSON(w, map[string]any{"ok": true})
	case "scan":
		a.startScan(w, body.Drives, body.Dups, body.LargeMB)
	case "cancel":
		a.mu.Lock()
		if a.scanner != nil {
			a.scanner.cancel.Store(true)
		}
		a.mu.Unlock()
		writeJSON(w, map[string]any{"ok": true})
	case "status":
		writeJSON(w, a.status())
	case "results":
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.res == nil {
			writeJSON(w, map[string]any{"items": []any{}})
			return
		}
		items := make([]*Item, 0, len(a.res.Items))
		for _, it := range a.res.Items {
			if !it.Done {
				items = append(items, it)
			}
		}
		writeJSON(w, map[string]any{
			"items":     items,
			"overview":  a.res.Overview,
			"elapsed":   a.res.Elapsed,
			"cancelled": a.res.Cancelled,
			"denied":    a.res.Denied,
		})
	case "clean":
		a.startClean(w, body.IDs, body.Recycle)
	case "open":
		a.mu.Lock()
		it := a.findItem(body.ID)
		var p string
		if it != nil {
			p = it.Path
			if body.Idx >= 0 && body.Idx < len(it.Paths) {
				p = it.Paths[body.Idx]
			}
		}
		a.mu.Unlock()
		if p == "" {
			http.Error(w, "item não encontrado", http.StatusNotFound)
			return
		}
		openInExplorer(p)
		writeJSON(w, map[string]any{"ok": true})
	case "tool":
		a.mu.Lock()
		it := a.findItem(body.ID)
		tool := ""
		if it != nil {
			tool = it.Tool
		}
		a.mu.Unlock()
		if tool == "" {
			http.Error(w, "ferramenta desconhecida", http.StatusBadRequest)
			return
		}
		if err := runTool(tool); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	case "elevate":
		a.mu.Lock()
		busy := a.state == "scanning" || a.state == "cleaning"
		a.mu.Unlock()
		if busy {
			http.Error(w, "Aguarde terminar a operação atual.", http.StatusConflict)
			return
		}
		writeJSON(w, map[string]any{"ok": true})
		go a.elevate()
	default:
		http.NotFound(w, r)
	}
}

func (a *App) elevate() {
	time.Sleep(300 * time.Millisecond)
	a.winMu.Lock()
	w := a.win
	a.win = nil
	a.winMu.Unlock()
	if w != nil && w.kill != nil {
		w.kill()
		time.Sleep(800 * time.Millisecond)
	}
	if err := relaunchAdmin(); err != nil {
		log.Printf("elevação recusada: %v", err)
		lastPing.Store(time.Now().Unix())
		a.setWindow(openWindow(appURL, false))
		return
	}
	os.Exit(0)
}

func (a *App) findItem(id int) *Item {
	if a.res == nil {
		return nil
	}
	for _, it := range a.res.Items {
		if it.ID == id {
			return it
		}
	}
	return nil
}

func (a *App) startScan(w http.ResponseWriter, drives []string, dups bool, largeMB int64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.state == "scanning" || a.state == "cleaning" {
		http.Error(w, "Já existe uma operação em andamento.", http.StatusConflict)
		return
	}
	valid := map[string]Drive{}
	for _, d := range listDrives() {
		valid[strings.ToLower(d.Root)] = d
	}
	var sel []Drive
	for _, r := range drives {
		if d, ok := valid[strings.ToLower(r)]; ok {
			sel = append(sel, d)
		}
	}
	if len(sel) == 0 {
		http.Error(w, "Escolha pelo menos uma unidade.", http.StatusBadRequest)
		return
	}
	if largeMB < 100 {
		largeMB = 1024
	}
	s := newScanner(sel, dups, largeMB<<20)
	a.scanner = s
	a.state = "scanning"
	a.clean = nil
	go func() {
		res := s.Run()
		a.mu.Lock()
		a.res = res
		a.nextID = len(res.Items) + 1
		a.state = "done"
		a.mu.Unlock()
	}()
	writeJSON(w, map[string]any{"ok": true})
}

func (a *App) status() map[string]any {
	a.mu.Lock()
	defer a.mu.Unlock()
	st := map[string]any{"state": a.state}
	if a.scanner != nil && a.state == "scanning" {
		s := a.scanner
		s.mu.Lock()
		st["phase"] = s.phase
		st["current"] = s.current
		s.mu.Unlock()
		st["files"] = s.files.Load()
		st["bytes"] = s.bytes.Load()
		st["hashDone"] = s.hashDone.Load()
		st["hashTotal"] = s.hashTotal.Load()
		st["elapsed"] = time.Since(s.start).Seconds()
	}
	if a.clean != nil {
		c := a.clean
		c.mu.Lock()
		st["clean"] = map[string]any{
			"total": c.Total, "done": c.Done, "current": c.Current,
			"freed": c.Freed, "moved": c.Moved, "failed": c.Failed, "finished": c.Finished,
		}
		c.mu.Unlock()
	}
	return st
}
