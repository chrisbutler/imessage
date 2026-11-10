package bluebubbles

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/rs/zerolog"
	"go.mau.fi/mautrix-imessage/imessage"
)

func TestLegacySMSSendsUseVerifiedUnifiedConversation(t *testing.T) {
	for _, unified := range []string{"any;-;+12025550123", "any;-;+12025550999", ""} {
		for _, media := range []bool{false, true} {
			t.Run(unified+map[bool]string{true: "/attachment", false: "/text"}[media], func(t *testing.T) {
				const legacy = "SMS;-;+12025550123"
				const current = "any;-;+12025550123"
				sends, lookups := 0, 0
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodGet {
						lookups++
						if r.URL.Path != "/api/v1/chat/"+current {
							t.Errorf("wrong lookup %s", r.URL.Path)
						}
						if unified == "" {
							w.WriteHeader(404)
							_, _ = io.WriteString(w, `{"status":404}`)
							return
						}
						_ = json.NewEncoder(w).Encode(map[string]any{"status": 200, "data": map[string]string{"guid": unified}})
						return
					}
					sends++
					var target string
					if media {
						if err := r.ParseMultipartForm(1024 * 1024); err != nil {
							t.Fatal(err)
						}
						target = r.FormValue("chatGuid")
					} else {
						var body SendTextRequest
						if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
							t.Fatal(err)
						}
						target = body.ChatGUID
					}
					want := legacy
					if unified == current {
						want = current
					}
					if target != want {
						t.Errorf("send target %s, want %s", target, want)
					}
					_, _ = io.WriteString(w, `{"status":200,"data":{"guid":"native-guid","handle":{"service":"RCS"}}}`)
				}))
				defer server.Close()
				bb := &blueBubbles{bridge: &testBridge{cfg: imessage.PlatformConfig{BlueBubblesURL: server.URL}}, log: zerolog.Nop(), usingPrivateAPI: true}
				var err error
				if media {
					path := filepath.Join(t.TempDir(), "image.png")
					if err := os.WriteFile(path, []byte("test image"), 0600); err != nil {
						t.Fatal(err)
					}
					_, err = bb.SendFile(legacy, "", "image.png", path, "", 0, "image/png", false, nil)
				} else {
					_, err = bb.SendMessage(legacy, "test", "", 0, nil, nil)
				}
				if err != nil || sends != 1 || lookups != 1 {
					t.Fatalf("err=%v sends=%d lookups=%d", err, sends, lookups)
				}
			})
		}
	}
}
