package bluebubbles

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"go.mau.fi/mautrix-imessage/imessage"
)

func TestRecoveryCanDeliverTextWhileAttachmentIsWaiting(t *testing.T) {
	ctx, stop := context.WithCancel(context.Background())
	waiting := make(chan struct{})
	photo, text := RecoveryMessage{"any;-;+12025550123", "photo"}, RecoveryMessage{"any;-;+12025550124", "text"}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/message/photo":
			close(waiting)
			<-r.Context().Done()
		case "/api/v1/message/text":
			json.NewEncoder(w).Encode(map[string]any{"status": 200, "data": Message{
				GUID: text.GUID, Chats: []Chat{{GUID: text.ChatGUID}}, Text: "ready",
			}})
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	defer stop()
	bb := &blueBubbles{
		bridge: &testBridge{cfg: imessage.PlatformConfig{BlueBubblesURL: server.URL}}, ctx: ctx,
		log: zerolog.Nop(), messageChan: make(chan *imessage.Message, 1),
	}
	jobs, results := make(chan rowRecoveryJob, 2), make(chan rowRecoveryResult, 2)
	go bb.runRowRecovery(jobs, results)
	go bb.runRowRecovery(jobs, results)
	jobs <- rowRecoveryJob{photo, time.Now()}
	select {
	case <-waiting:
	case <-time.After(2 * time.Second):
		t.Fatal("attachment recovery never started")
	}
	jobs <- rowRecoveryJob{text, time.Now()}
	select {
	case msg := <-bb.messageChan:
		if msg.GUID != text.GUID {
			t.Fatalf("wrong message recovered: %s", msg.GUID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("attachment blocked an unrelated text")
	}
}

type rowRecoveryTestBridge struct {
	*recoveryTestBridge
	state RowRecoveryState
}

func (b *rowRecoveryTestBridge) LoadBlueBubblesRowRecovery() (RowRecoveryState, error) {
	return b.state, nil
}

func (b *rowRecoveryTestBridge) SaveBlueBubblesRowRecovery(state RowRecoveryState) error {
	b.state = state
	b.state.Pending = append([]RecoveryMessage(nil), state.Pending...)
	return nil
}

func TestRowRecoveryFindsLateMessagesDespiteRetryingAnOlderAttachment(t *testing.T) {
	now := time.Now()
	chat := "any;-;+12025550123"
	photo := Message{
		OriginalROWID: 950, GUID: "photo-message", DateCreated: now.Add(-time.Hour).UnixMilli(),
		Chats: []Chat{{GUID: chat}}, Attachments: []Attachment{{GUID: "photo"}},
	}
	late := Message{
		OriginalROWID: 1400, GUID: "late", DateCreated: now.AddDate(0, 0, -40).UnixMilli(),
		Chats: []Chat{{GUID: chat}}, Text: "eventually synced",
	}
	arrived := false
	photoFailure := true
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/message/query":
			var q struct {
				AfterRowID int              `json:"afterRowId"`
				After      int64            `json:"after"`
				Sort       MessageQuerySort `json:"sort"`
			}
			if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
				t.Error(err)
			}
			rows := []Message{photo}
			if arrived && q.AfterRowID < late.OriginalROWID && late.DateCreated >= q.After {
				rows = append(rows, late)
			}
			if q.Sort == MessageQuerySortDesc {
				rows = rows[len(rows)-1:]
			} else if q.AfterRowID >= photo.OriginalROWID {
				rows = rows[1:]
			}
			json.NewEncoder(w).Encode(map[string]any{
				"status": 200, "data": rows, "metadata": map[string]string{"orderBy": "rowId"},
			})
		case "/api/v1/message/photo-message", "/api/v1/message/late":
			msg := photo
			if r.URL.Path == "/api/v1/message/late" {
				msg = late
			}
			json.NewEncoder(w).Encode(map[string]any{"status": 200, "data": msg})
		case "/api/v1/attachment/photo":
			io.WriteString(w, `{"status":200,"data":{"guid":"photo","mimeType":"image/png","transferName":"photo.png"}}`)
		case "/api/v1/attachment/photo/download":
			if photoFailure {
				w.WriteHeader(500)
				return
			}
			io.WriteString(w, "photo bytes")
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	bridge := &rowRecoveryTestBridge{recoveryTestBridge: &recoveryTestBridge{
		testBridge: testBridge{cfg: imessage.PlatformConfig{BlueBubblesURL: server.URL}}, known: map[string]bool{},
	}}
	bb := &blueBubbles{bridge: bridge, log: zerolog.Nop(), messageChan: make(chan *imessage.Message, 10)}
	var lastFailure error
	schedule := func(job rowRecoveryJob) bool {
		if err := bb.replayRecoveryMessage(job.item, job.started); err != nil {
			lastFailure = err
		}
		return true
	}
	if err := bb.reconcileHistory(map[string]time.Time{}, schedule); err != nil || lastFailure == nil || bridge.state.RowID != photo.OriginalROWID || len(bridge.state.Pending) != 1 {
		t.Fatalf("failed photo did not leave a durable retry and usable cursor: %v %v", err, bridge.state)
	}

	// A fresh retry map simulates restarting while the photo is still broken.
	arrived = true
	lastFailure = nil
	if err := bb.reconcileHistory(map[string]time.Time{}, schedule); err != nil || lastFailure == nil || bridge.state.RowID != late.OriginalROWID || len(bridge.state.Pending) != 2 {
		t.Fatalf("late row was not discovered while retrying the photo: %v %v", err, bridge.state)
	}
	select {
	case msg := <-bb.messageChan:
		if msg.GUID != late.GUID || !msg.HistoricalRecovery {
			t.Fatalf("wrong message recovered: %s", msg.GUID)
		}
	default:
		t.Fatal("failed photo prevented recovery of the late text")
	}
	bridge.known[late.GUID] = true
	photoFailure = false
	if err := bb.reconcileHistory(map[string]time.Time{}, schedule); err != nil || len(bridge.state.Pending) != 1 || !bridge.completed.IsZero() {
		t.Fatalf("unconfirmed photo was treated as delivered: %v %v", err, bridge.state)
	}
	select {
	case msg := <-bb.messageChan:
		defer msg.Attachments[0].Delete()
		if msg.GUID != photo.GUID {
			t.Fatalf("wrong message retried: %s", msg.GUID)
		}
	default:
		t.Fatal("photo was not retried")
	}
	bridge.known[photo.GUID] = true
	if err := bb.reconcileHistory(map[string]time.Time{}, schedule); err != nil || len(bridge.state.Pending) != 0 || bridge.completed.IsZero() || len(bb.messageChan) != 0 {
		t.Fatalf("recovered items were not settled: %v %v", err, bridge.state)
	}
}
