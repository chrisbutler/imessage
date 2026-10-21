package bluebubbles

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"go.mau.fi/mautrix-imessage/imessage"
)

func TestSendFileHTTP(t *testing.T) {
	for _, tc := range []struct {
		name, reply, body, wantError string
		status                       int
	}{
		{"image", "", `{"status":200,"data":{"guid":"sent","handle":{"service":"iMessage"},"dateCreated":1000}}`, "", 200},
		{"reply", "original", `{"status":200,"data":{"guid":"sent","handle":{"service":"iMessage"},"dateCreated":1000}}`, "", 200},
		{"helper exception", "", `{"status":500,"message":"Attachment Send Error","error":{"message":"NSInvalidArgumentException"}}`, "NSInvalidArgumentException", 500},
		{"JSON failure", "", `{"status":500,"message":"Attachment Send Error","error":"helper unavailable"}`, "helper unavailable", 200},
		{"empty success", "", `{"status":200,"data":{}}`, "message GUID", 200},
		{"non-JSON failure", "", `upstream unavailable`, "HTTP 502", 502},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/api/v1/message/attachment" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				}
				if err := r.ParseMultipartForm(1 << 20); err != nil {
					t.Error(err)
					return
				}
				defer r.MultipartForm.RemoveAll()
				if r.FormValue("chatGuid") != "chat" || r.FormValue("name") != "image.png" || r.FormValue("method") != "private-api" {
					t.Error("missing attachment fields")
				}
				if tc.reply == "" {
					if _, ok := r.MultipartForm.Value["selectedMessageGuid"]; ok {
						t.Error("non-reply attachment includes a reply target")
					}
					if _, ok := r.MultipartForm.Value["partIndex"]; ok {
						t.Error("non-reply attachment includes a reply part")
					}
				} else if r.FormValue("selectedMessageGuid") != tc.reply || r.FormValue("partIndex") != "2" {
					t.Error("attachment lost reply target")
				}
				file, _, err := r.FormFile("attachment")
				if err != nil {
					t.Error(err)
					return
				}
				defer file.Close()
				data, err := io.ReadAll(file)
				if err != nil || string(data) != "image bytes" {
					t.Error("attachment bytes changed")
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			bb := &blueBubbles{bridge: &testBridge{cfg: imessage.PlatformConfig{BlueBubblesURL: server.URL}}, log: zerolog.Nop(), usingPrivateAPI: true}
			file := filepath.Join(t.TempDir(), "image.png")
			if err := os.WriteFile(file, []byte("image bytes"), 0600); err != nil {
				t.Fatal(err)
			}
			resp, err := bb.SendFile("chat", "", "image.png", file, tc.reply, 2, "image/png", false, nil)
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) || resp != nil {
					t.Fatalf("expected failure containing %q, got response %+v, error %v", tc.wantError, resp, err)
				}
			} else if err != nil || resp == nil || resp.GUID != "sent" || resp.Service != "iMessage" || resp.Time.UnixMilli() != 1000 {
				t.Fatalf("expected sent image, got response %+v, error %v", resp, err)
			}
		})
	}
}

func TestDownloadAttachmentHTTP(t *testing.T) {
	for _, tc := range []struct {
		name, body, wantError, servedType string
		status                            int
	}{
		{"image", "actual image bytes", "", "image/heic", 200},
		{"converted image", "converted image bytes", "", "image/jpeg", 200},
		{"missing native file", `{"status":500,"error":"Attachment does not exist in disk!"}`, "HTTP 500", "application/json", 500},
		{"empty file", "", "empty file", "image/heic", 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/download") {
					w.Header().Set("Content-Type", tc.servedType)
					w.Header().Set("Content-Disposition", `attachment; filename="downloaded-image"`)
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, tc.body)
				} else {
					_, _ = io.WriteString(w, `{"status":200,"data":{"guid":"photo","transferName":"photo.heic","mimeType":"image/heic"}}`)
				}
			}))
			defer server.Close()
			bb := &blueBubbles{bridge: &testBridge{cfg: imessage.PlatformConfig{BlueBubblesURL: server.URL}}, log: zerolog.Nop()}
			attachment, err := bb.downloadAttachment("photo")
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) || attachment != nil {
					t.Fatalf("expected %q, got %+v / %v", tc.wantError, attachment, err)
				}
				// Conversion must return the failure without dereferencing nil or
				// leaving a nil attachment for the portal to process.
				_, err = bb.convertBBMessageToiMessage(Message{Chats: []Chat{{GUID: "chat"}}, Attachments: []Attachment{{GUID: "photo"}}})
				if err == nil {
					t.Fatal("failed download was converted to an image")
				}
			} else {
				if err != nil || attachment == nil {
					t.Fatalf("image download failed: %v", err)
				}
				defer os.Remove(attachment.PathOnDisk)
				data, err := os.ReadFile(attachment.PathOnDisk)
				if err != nil || string(data) != tc.body || attachment.MimeType != tc.servedType || attachment.FileName != "downloaded-image" {
					t.Fatal("download changed the image bytes or metadata")
				}
			}
		})
	}
}
