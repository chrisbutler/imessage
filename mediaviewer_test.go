package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"go.mau.fi/mautrix-imessage/database"
	"go.mau.fi/mautrix-imessage/imessage"
	log "maunium.net/go/maulogger/v2"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/appservice"
	"maunium.net/go/mautrix/crypto/attachment"
	"maunium.net/go/mautrix/event"
)

type mediaFallbackAPI struct {
	imessage.API
	files, texts             int
	data                     []byte
	caption, filename, reply string
	part                     int
}

func (a *mediaFallbackAPI) Capabilities() imessage.ConnectorCapabilities {
	return imessage.ConnectorCapabilities{}
}
func (a *mediaFallbackAPI) SendFile(chat, caption, filename, path, reply string, part int, mime string, voice bool, metadata imessage.MessageMetadata) (*imessage.SendResponse, error) {
	a.files++
	a.caption, a.filename, a.reply, a.part = caption, filename, reply, part
	var err error
	a.data, err = os.ReadFile(path)
	return &imessage.SendResponse{GUID: "native-file"}, err
}
func (a *mediaFallbackAPI) SendFileCleanup(dir string) { _ = os.RemoveAll(dir) }
func (a *mediaFallbackAPI) SendMessage(chat, text, reply string, part int, link *imessage.RichLink, metadata imessage.MessageMetadata) (*imessage.SendResponse, error) {
	a.texts++
	return &imessage.SendResponse{GUID: "native-text"}, nil
}

func TestEncryptedSMSMediaViewerRouting(t *testing.T) {
	for _, tc := range []struct {
		name, platform, response string
		status, files, texts     int
		fail                     bool
	}{
		{"removed viewer falls back", "bluebubbles", "not found", 404, 1, 0, false},
		{"invalid success falls back", "bluebubbles", `{}`, 200, 1, 0, false},
		{"working viewer keeps link behavior", "bluebubbles", `{"file_id":"file123"}`, 200, 0, 1, false},
		{"other connectors retain size policy", "mac-nosip", "not found", 404, 0, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original := bytes.Repeat([]byte("attachment payload"), 30000)
			encrypted := append([]byte(nil), original...)
			crypto := attachment.NewEncryptedFile()
			crypto.EncryptInPlace(encrypted)
			// Incoming events contain decoded JSON, without the encryptor's key cache.
			wire, _ := json.Marshal(crypto)
			crypto = &attachment.EncryptedFile{}
			if err := json.Unmarshal(wire, crypto); err != nil {
				t.Fatal(err)
			}
			creates, downloads := 0, 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/create" {
					creates++
					w.WriteHeader(tc.status)
					_, _ = fmt.Fprint(w, tc.response)
				} else if strings.Contains(r.URL.Path, "/download/") {
					downloads++
					_, _ = w.Write(encrypted)
				} else {
					t.Errorf("unexpected request %s", r.URL.Path)
					w.WriteHeader(404)
				}
			}))
			defer server.Close()
			client, err := mautrix.NewClient(server.URL, "@bridge:example.org", "test")
			if err != nil {
				t.Fatal(err)
			}
			p := pickerTestPortal()
			api := &mediaFallbackAPI{}
			p.bridge.IM = api
			p.bridge.Bot = &appservice.IntentAPI{Client: client}
			p.bridge.user = &User{User: &database.User{MXID: "@user:example.org"}}
			p.bridge.Config.IMessage.Platform = tc.platform
			p.bridge.Config.Bridge.MediaViewer.URL = server.URL
			p.bridge.Config.Bridge.MediaViewer.Homeserver = "example.org"
			p.bridge.Config.Bridge.MediaViewer.SMSMinSize = 409600
			p.bridge.Config.Bridge.MediaViewer.Template = "%s"
			p.Identifier.Service = "SMS"
			p.log = log.Create().Sub("test")
			msg := &event.MessageEventContent{MsgType: event.MsgImage, Body: "original caption", FileName: "photo.png", Info: &event.FileInfo{Size: len(original)}, File: &event.EncryptedFileInfo{EncryptedFile: *crypto, URL: "mxc://example.org/original"}}
			evt := &event.Event{ID: "$image", Sender: p.bridge.user.MXID, Content: event.Content{Parsed: msg}}
			resp, err := p.handleMatrixMedia(msg, evt, "reply-guid", 2, nil)
			if (err != nil) != tc.fail {
				t.Fatalf("unexpected error: %v", err)
			}
			if creates != 1 || api.files != tc.files || api.texts != tc.texts || downloads != tc.files {
				t.Fatalf("creates=%d downloads=%d files=%d texts=%d", creates, downloads, api.files, api.texts)
			}
			if tc.files == 1 && (resp == nil || resp.GUID != "native-file" || !bytes.Equal(api.data, original) || api.caption != msg.Body || api.filename != msg.FileName || api.reply != "reply-guid" || api.part != 2) {
				t.Fatal("fallback changed the decrypted attachment, caption or reply")
			}
		})
	}
}
