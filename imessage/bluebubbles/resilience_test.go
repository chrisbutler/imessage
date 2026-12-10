package bluebubbles

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/rs/zerolog"
	"go.mau.fi/mautrix-imessage/imessage"
)

func TestAPIRejectsFailuresAndBoundsRequests(t *testing.T) {
	for _, method := range []string{"GET", "POST", "MULTIPART"} {
		for _, tc := range []struct {
			name, body string
			status     int
		}{
			{"http", `{"status":200,"data":{}}`, 500},
			{"json", `{"status":500,"error":"failed"}`, 200},
			{"invalid", `no JSON`, 200},
		} {
			t.Run(method+"/"+tc.name, func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(tc.status); io.WriteString(w, tc.body) }))
				defer server.Close()
				bb := &blueBubbles{bridge: &testBridge{cfg: imessage.PlatformConfig{BlueBubblesURL: server.URL}}, log: zerolog.Nop()}
				var target map[string]any
				var err error
				switch method {
				case "GET":
					err = bb.apiGet("/test", nil, &target)
				case "POST":
					err = bb.apiPost("/test", nil, &target)
				default:
					err = bb.apiPostAsFormData("/test", nil, &target)
				}
				if err == nil {
					t.Fatal("accepted failed response")
				}
			})
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer server.Close()
	bb := &blueBubbles{bridge: &testBridge{cfg: imessage.PlatformConfig{BlueBubblesURL: server.URL, BlueBubblesPassword: "do-not-log-me"}}, httpClient: &http.Client{Timeout: 30 * time.Millisecond}}
	started := time.Now()
	err := bb.apiGet("/test", nil, nil)
	if err == nil || time.Since(started) > time.Second || strings.Contains(err.Error(), "do-not-log-me") {
		t.Fatalf("unsafe or unbounded error: %v", err)
	}
}
func TestMalformedEventsAndMissingChats(t *testing.T) {
	bb := &blueBubbles{log: zerolog.Nop()}
	for _, payload := range []string{`42[]`, `42["new-message"]`, `42[12,{}]`, `42not-json`, `42["new-message",{}]`} {
		if err := bb.dispatchEvent([]byte(payload)); err == nil {
			t.Errorf("accepted malformed event %s", payload)
		}
	}
	if _, err := bb.convertBBMessageToiMessage(Message{GUID: "no-chat"}); err == nil {
		t.Fatal("accepted message without chat")
	}
}
func TestAsyncSendFailureIsReported(t *testing.T) {
	bb := &blueBubbles{messageStatusChan: make(chan *imessage.SendMessageStatus, 1)}
	if err := bb.handleMessageSendError([]byte(`{"guid":"sent-guid","error":4,"chats":[{"guid":"iMessage;-;test"}]}`)); err != nil {
		t.Fatal(err)
	}
	status := <-bb.messageStatusChan
	if status.GUID != "sent-guid" || status.ChatGUID != "iMessage;-;test" || status.Status != "failed" || status.StatusCode != "bluebubbles_4" {
		t.Fatalf("wrong status: %+v", status)
	}
}

type recoveryTestBridge struct {
	testBridge
	since     time.Time
	completed time.Time
	known     map[string]bool
}

func (b *recoveryTestBridge) BlueBubblesRecoverySince() time.Time          { return b.since }
func (b *recoveryTestBridge) BlueBubblesRecoveryComplete(at time.Time)     { b.completed = at }
func (b *recoveryTestBridge) BlueBubblesHasPortal(string) bool             { return true }
func (b *recoveryTestBridge) BlueBubblesHasMessage(chat, guid string) bool { return b.known[guid] }
func TestRecoveryFindsHoleBeforeNewestAndWaitsForDurableMapping(t *testing.T) {
	var downloads int
	mediaFailure := true
	now := time.Now()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/chat/query":
			json.NewEncoder(w).Encode(map[string]any{"status": 200, "metadata": map[string]int{"total": 1, "limit": 1000}, "data": []any{map[string]any{"guid": "chat", "lastMessage": map[string]any{"dateCreated": now.UnixMilli()}}}})
		case "/api/v1/chat/chat/message":
			json.NewEncoder(w).Encode(map[string]any{"status": 200, "metadata": map[string]int{"total": 2, "limit": 1000}, "data": []Message{{GUID: "hole", Text: "missing", DateCreated: now.Add(-time.Minute).UnixMilli(), Chats: []Chat{{GUID: "chat"}}, Attachments: []Attachment{{GUID: "photo"}}}, {GUID: "latest", Text: "already saved", DateCreated: now.UnixMilli(), Chats: []Chat{{GUID: "chat"}}}}})
		case "/api/v1/attachment/photo":
			io.WriteString(w, `{"status":200,"data":{"guid":"photo","mimeType":"image/jpeg","transferName":"photo.jpg"}}`)
		case "/api/v1/attachment/photo/download":
			downloads++
			if mediaFailure {
				w.WriteHeader(500)
				return
			}
			io.WriteString(w, "photo bytes")
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	}))
	defer server.Close()
	bridge := &recoveryTestBridge{testBridge: testBridge{cfg: imessage.PlatformConfig{BlueBubblesURL: server.URL}}, since: now, known: map[string]bool{"latest": true}}
	bb := &blueBubbles{bridge: bridge, log: zerolog.Nop(), messageChan: make(chan *imessage.Message, 10)}
	pending := map[string]time.Time{}
	if err := bb.reconcileHistory(pending, nil); err == nil || !bridge.completed.IsZero() || len(bb.messageChan) != 0 {
		t.Fatal("failed media was treated as recovered")
	}
	mediaFailure = false
	if err := bb.reconcileHistory(pending, nil); err != nil {
		t.Fatal(err)
	}
	msg := <-bb.messageChan
	defer msg.Attachments[0].Delete()
	if msg.GUID != "hole" || !bridge.completed.IsZero() || bb.Health().MissingMessages != 1 {
		t.Fatal("cursor advanced before persistence")
	}
	if err := bb.reconcileHistory(pending, nil); err != nil || len(bb.messageChan) != 0 || downloads != 2 {
		t.Fatal("requeued in-flight recovery")
	}
	bridge.known["hole"] = true
	if err := bb.reconcileHistory(pending, nil); err != nil || bridge.completed.IsZero() || bb.Health().MissingMessages != 0 || downloads != 2 {
		t.Fatalf("did not verify durable mapping: %v", err)
	}
}
func TestSlowMediaDoesNotBlockWebsocketHeartbeat(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	downloading := make(chan struct{})
	release := make(chan struct{})
	pong := make(chan error, 1)
	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/socket.io/":
			ws, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer ws.Close()
			ws.ReadMessage() // namespace connect
			ws.WriteMessage(websocket.TextMessage, []byte(`42["new-message",{"guid":"media","dateCreated":1000,"chats":[{"guid":"chat"}],"attachments":[{"guid":"photo"}]}]`))
			<-downloading
			ws.WriteMessage(websocket.TextMessage, []byte("2"))
			ws.SetReadDeadline(time.Now().Add(time.Second))
			_, data, err := ws.ReadMessage()
			if err == nil && string(data) != "3" {
				err = io.ErrUnexpectedEOF
			}
			pong <- err
			<-ctx.Done()
		case "/api/v1/attachment/photo":
			io.WriteString(w, `{"status":200,"data":{"mimeType":"image/jpeg"}}`)
		case "/api/v1/attachment/photo/download":
			close(downloading)
			select {
			case <-release:
				io.WriteString(w, "image")
			case <-r.Context().Done():
			}
		}
	}))
	defer server.Close()
	bb := &blueBubbles{bridge: &testBridge{cfg: imessage.PlatformConfig{BlueBubblesURL: server.URL}}, ctx: ctx, cancel: cancel, log: zerolog.Nop(), eventQueue: make(chan []byte, 10), messageChan: make(chan *imessage.Message, 10)}
	go bb.processEvents()
	if err := bb.connectAndListen(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-pong:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("heartbeat blocked behind download")
	}
	bb.Stop()
	close(release)
}
func TestReconnectAndStop(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var lock sync.Mutex
	attempts := 0
	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lock.Lock()
		attempts++
		n := attempts
		lock.Unlock()
		if n < 3 {
			w.WriteHeader(503)
			return
		}
		ws, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer ws.Close()
		<-ctx.Done()
	}))
	defer server.Close()
	bb := &blueBubbles{bridge: &testBridge{cfg: imessage.PlatformConfig{BlueBubblesURL: server.URL}}, ctx: ctx, cancel: cancel, log: zerolog.Nop()}
	if err := bb.reconnect(); err != nil || !bb.Health().Connected {
		t.Fatalf("reconnect failed: %v", err)
	}
	bb.Stop()
	if bb.Health().Connected {
		t.Fatal("stop left healthy connection")
	}
	started := time.Now()
	if err := bb.reconnect(); err == nil || time.Since(started) > time.Second {
		t.Fatal("reconnect did not respect stop")
	}
}
