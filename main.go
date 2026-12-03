package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

//go:embed ui/dist
var assets embed.FS

type message struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  json.RawMessage `json:"error,omitempty"`
}
type rpcFailure struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *rpcFailure) Error() string { return e.Message }

type bridge struct {
	in       io.WriteCloser
	cmd      *exec.Cmd
	write    sync.Mutex
	mu       sync.Mutex
	next     atomic.Int64
	pending  map[string]chan message
	clients  map[chan streamEvent]struct{}
	requests map[string]string
	replays  map[string]*eventReplay
	eventSeq int64
}

type streamEvent struct {
	seq int64
	raw []byte
}

type eventReplay struct {
	events []streamEvent
	size   int
}

const maxReplayBytes = 16 << 20

func (b *bridge) send(v any) error {
	data, e := json.Marshal(v)
	if e != nil {
		return e
	}
	b.write.Lock()
	defer b.write.Unlock()
	_, e = b.in.Write(append(data, '\n'))
	return e
}
func (b *bridge) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := strconv.FormatInt(b.next.Add(1), 10)
	ch := make(chan message, 1)
	b.mu.Lock()
	b.pending[id] = ch
	b.mu.Unlock()
	defer func() { b.mu.Lock(); delete(b.pending, id); b.mu.Unlock() }()
	if e := b.send(map[string]any{"id": id, "method": method, "params": params}); e != nil {
		return nil, e
	}
	select {
	case m := <-ch:
		if len(m.Error) > 0 {
			var remote rpcFailure
			if json.Unmarshal(m.Error, &remote) == nil && remote.Message != "" {
				return nil, &remote
			}
			return nil, fmt.Errorf("codex: %s", m.Error)
		}
		return m.Result, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
func (b *bridge) recordLocked(event streamEvent, m *message) {
	if m == nil || (m.Method != "turn/started" && m.Method != "turn/completed" && m.Method != "item/started" && m.Method != "item/completed" && m.Method != "item/agentMessage/delta") {
		return
	}
	var params struct {
		ThreadID string `json:"threadId"`
	}
	if json.Unmarshal(m.Params, &params) != nil || params.ThreadID == "" {
		return
	}
	if m.Method == "turn/completed" {
		delete(b.replays, params.ThreadID)
		return
	}
	if m.Method == "turn/started" {
		b.replays[params.ThreadID] = &eventReplay{}
	}
	replay := b.replays[params.ThreadID]
	if replay == nil || len(event.raw) > maxReplayBytes {
		return
	}
	for replay.size+len(event.raw) > maxReplayBytes && len(replay.events) > 0 {
		replay.size -= len(replay.events[0].raw)
		replay.events[0] = streamEvent{}
		replay.events = replay.events[1:]
	}
	replay.events = append(replay.events, event)
	replay.size += len(event.raw)
}
func (b *bridge) publish(raw []byte, m *message) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.eventSeq++
	event := streamEvent{seq: b.eventSeq, raw: append([]byte(nil), raw...)}
	b.recordLocked(event, m)
	for ch := range b.clients {
		select {
		case ch <- event:
		default:
			close(ch)
			delete(b.clients, ch)
		}
	}
}
func (b *bridge) read(out io.Reader) {
	s := bufio.NewScanner(out)
	s.Buffer(make([]byte, 64*1024), 32*1024*1024)
	for s.Scan() {
		raw := append([]byte(nil), s.Bytes()...)
		var m message
		if json.Unmarshal(raw, &m) != nil {
			continue
		}
		if len(m.ID) > 0 && m.Method == "" {
			b.mu.Lock()
			ch := b.pending[strings.Trim(string(m.ID), `"`)]
			b.mu.Unlock()
			if ch != nil {
				ch <- m
			}
			continue
		}
		if len(m.ID) > 0 && m.Method != "" {
			b.mu.Lock()
			b.requests[strings.Trim(string(m.ID), `"`)] = m.Method
			b.mu.Unlock()
		}
		b.publish(raw, &m)
	}
	if e := s.Err(); e != nil {
		log.Printf("app-server read: %v", e)
	}
	b.publish([]byte(`{"method":"bridge/disconnected"}`), nil)
}
func newBridge(ctx context.Context) (*bridge, error) {
	cmd := exec.CommandContext(ctx, "codex", "app-server", "--stdio")
	in, e := cmd.StdinPipe()
	if e != nil {
		return nil, e
	}
	out, e := cmd.StdoutPipe()
	if e != nil {
		return nil, e
	}
	cmd.Stderr = os.Stderr
	if e = cmd.Start(); e != nil {
		return nil, e
	}
	b := &bridge{in: in, cmd: cmd, pending: map[string]chan message{}, clients: map[chan streamEvent]struct{}{}, requests: map[string]string{}, replays: map[string]*eventReplay{}}
	go b.read(out)
	initCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	_, e = b.call(initCtx, "initialize", map[string]any{"clientInfo": map[string]string{"name": "codex_web", "title": "Codex Web", "version": "0.1.0"}, "capabilities": map[string]any{}})
	if e != nil {
		cmd.Process.Kill()
		return nil, e
	}
	if e = b.send(map[string]any{"method": "initialized"}); e != nil {
		return nil, e
	}
	return b, nil
}
func jsonReply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}
func apiError(w http.ResponseWriter, status int, e error) { http.Error(w, e.Error(), status) }

const maxImageSize = 20 << 20

func uploadDir() (string, error) {
	root := os.Getenv("CODEX_HOME")
	if root == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		root = filepath.Join(home, ".codex")
	}
	return filepath.Abs(filepath.Join(root, "codex-web", "uploads"))
}

func handleUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxImageSize+(1<<20))
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			http.Error(w, "Изображение слишком большое (максимум 20 МБ).", http.StatusRequestEntityTooLarge)
		} else {
			http.Error(w, "Не удалось прочитать изображение.", http.StatusBadRequest)
		}
		return
	}
	defer r.MultipartForm.RemoveAll()
	file, header, err := r.FormFile("image")
	if err != nil {
		http.Error(w, "Выберите изображение.", http.StatusBadRequest)
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxImageSize+1))
	if err != nil {
		apiError(w, http.StatusBadRequest, err)
		return
	}
	if len(data) > maxImageSize {
		http.Error(w, "Изображение слишком большое (максимум 20 МБ).", http.StatusRequestEntityTooLarge)
		return
	}
	extension := map[string]string{"image/png": ".png", "image/jpeg": ".jpg", "image/webp": ".webp"}[http.DetectContentType(data)]
	if extension == "" {
		http.Error(w, "Поддерживаются PNG, JPEG и WebP.", http.StatusUnsupportedMediaType)
		return
	}
	dir, err := uploadDir()
	if err != nil {
		apiError(w, http.StatusInternalServerError, err)
		return
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		apiError(w, http.StatusInternalServerError, err)
		return
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		apiError(w, http.StatusInternalServerError, err)
		return
	}
	path := filepath.Join(dir, hex.EncodeToString(id[:])+extension)
	out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		apiError(w, http.StatusInternalServerError, err)
		return
	}
	_, writeErr := out.Write(data)
	closeErr := out.Close()
	if writeErr != nil || closeErr != nil {
		os.Remove(path)
		apiError(w, http.StatusInternalServerError, errors.New("Не удалось сохранить изображение."))
		return
	}
	jsonReply(w, map[string]any{"path": path, "name": filepath.Base(header.Filename), "size": len(data)})
}

func main() {
	addr := flag.String("listen", "127.0.0.1:8765", "local listen address")
	flag.Parse()
	host, _, e := net.SplitHostPort(*addr)
	if e != nil {
		log.Fatal(e)
	}
	if host != "127.0.0.1" && host != "localhost" && host != "::1" {
		log.Fatal("only loopback addresses are allowed")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b, e := newBridge(ctx)
	if e != nil {
		log.Fatal(e)
	}
	defer b.cmd.Process.Kill()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/upload", handleUpload)
	mux.HandleFunc("/api/rpc", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" {
			http.Error(w, "method not allowed", 405)
			return
		}
		var q struct {
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if e := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20)).Decode(&q); e != nil {
			apiError(w, 400, e)
			return
		}
		allowed := map[string]bool{"thread/list": true, "thread/start": true, "thread/read": true, "thread/resume": true, "thread/fork": true, "thread/archive": true, "thread/unarchive": true, "thread/compact/start": true, "turn/start": true, "turn/steer": true, "turn/interrupt": true, "model/list": true, "config/read": true, "account/rateLimits/read": true}
		if !allowed[q.Method] {
			apiError(w, 400, errors.New("unsupported method"))
			return
		}
		var p any = map[string]any{}
		if len(q.Params) > 0 {
			if e := json.Unmarshal(q.Params, &p); e != nil {
				apiError(w, 400, e)
				return
			}
		}
		c, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
		defer cancel()
		res, e := b.call(c, q.Method, p)
		if e != nil {
			var remote *rpcFailure
			if errors.As(e, &remote) && remote.Code == -32600 && strings.Contains(remote.Message, "already has an active writer") {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusConflict)
				jsonReply(w, map[string]string{"code": "thread_in_use", "message": "Чат открыт для записи в другом клиенте Codex."})
				return
			}
			apiError(w, 502, e)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write(res)
	})
	mux.HandleFunc("/api/respond", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" {
			http.Error(w, "method not allowed", 405)
			return
		}
		var q struct {
			ID       json.RawMessage `json:"id"`
			Decision string          `json:"decision"`
		}
		if e := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&q); e != nil {
			apiError(w, 400, e)
			return
		}
		id := strings.Trim(string(q.ID), `"`)
		b.mu.Lock()
		method, ok := b.requests[id]
		if ok {
			delete(b.requests, id)
		}
		b.mu.Unlock()
		if !ok {
			apiError(w, 404, errors.New("request not found"))
			return
		}
		if q.Decision != "accept" && q.Decision != "decline" {
			apiError(w, 400, errors.New("invalid decision"))
			return
		}
		decision := q.Decision
		if strings.Contains(method, "execCommand") || strings.Contains(method, "applyPatch") {
			if decision == "accept" {
				decision = "approved"
			} else {
				decision = "denied"
			}
		}
		if e := b.send(map[string]any{"id": q.ID, "result": map[string]string{"decision": decision}}); e != nil {
			apiError(w, 502, e)
			return
		}
		jsonReply(w, map[string]bool{"ok": true})
	})
	mux.HandleFunc("/api/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Accel-Buffering", "no")
		f, ok := w.(http.Flusher)
		if !ok {
			apiError(w, 500, errors.New("streaming unavailable"))
			return
		}
		ch := make(chan streamEvent, 1024)
		threadID := r.URL.Query().Get("threadId")
		lastID, _ := strconv.ParseInt(r.Header.Get("Last-Event-ID"), 10, 64)
		b.mu.Lock()
		b.clients[ch] = struct{}{}
		var replay []streamEvent
		if state := b.replays[threadID]; state != nil {
			for _, event := range state.events {
				if event.seq > lastID {
					replay = append(replay, event)
				}
			}
		}
		b.mu.Unlock()
		defer func() {
			b.mu.Lock()
			if _, ok := b.clients[ch]; ok {
				delete(b.clients, ch)
				close(ch)
			}
			b.mu.Unlock()
		}()
		fmt.Fprint(w, ": connected\n\n")
		for _, event := range replay {
			fmt.Fprintf(w, "id: %d\ndata: %s\n\n", event.seq, event.raw)
		}
		f.Flush()
		tick := time.NewTicker(20 * time.Second)
		defer tick.Stop()
		for {
			select {
			case event, ok := <-ch:
				if !ok {
					return
				}
				fmt.Fprintf(w, "id: %d\ndata: %s\n\n", event.seq, event.raw)
				f.Flush()
			case <-tick.C:
				fmt.Fprint(w, ": ping\n\n")
				f.Flush()
			case <-r.Context().Done():
				return
			}
		}
	})
	sub, e := fs.Sub(assets, "ui/dist")
	if e != nil {
		log.Fatal(e)
	}
	files := http.FileServer(http.FS(sub))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			http.NotFound(w, r)
			return
		}
		if r.URL.Path != "/" {
			if _, e := fs.Stat(sub, strings.TrimPrefix(r.URL.Path, "/")); e == nil {
				files.ServeHTTP(w, r)
				return
			}
		}
		r.URL.Path = "/"
		files.ServeHTTP(w, r)
	})
	server := &http.Server{Addr: *addr, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil || (host != "127.0.0.1" && host != "localhost" && host != "::1") {
			http.Error(w, "invalid host", http.StatusForbidden)
			return
		}
		if r.Method == http.MethodPost {
			origin := r.Header.Get("Origin")
			if origin != "" && origin != "http://"+r.Host {
				http.Error(w, "invalid origin", http.StatusForbidden)
				return
			}
		}
		mux.ServeHTTP(w, r)
	}), ReadHeaderTimeout: 5 * time.Second}
	log.Printf("Codex Web: http://%s", *addr)
	log.Fatal(server.ListenAndServe())
}
