package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"testing"

	"go.mau.fi/mautrix-imessage/config"
	"go.mau.fi/mautrix-imessage/database"
	"go.mau.fi/util/dbutil"
	"gopkg.in/yaml.v3"
	log "maunium.net/go/maulogger/v2"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/appservice"
	"maunium.net/go/mautrix/bridge/bridgeconfig"
	"maunium.net/go/mautrix/id"
)

func TestDirectChatSyncRepairsLegacyAndUnifiedRooms(t *testing.T) {
	raw, err := dbutil.NewWithDialect(filepath.Join(t.TempDir(), "bridge.db"), "sqlite3")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.RawDB.Close()
	db := database.New(raw, log.Create())
	if err := db.Upgrade(); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{BaseConfig: &bridgeconfig.BaseConfig{}}
	if err := yaml.Unmarshal([]byte("homeserver:\n  domain: test\nbridge:\n  username_template: sh-imessage_{{.}}\n  sync_direct_chat_list: true\n"), cfg); err != nil {
		t.Fatal(err)
	}
	cfg.BaseConfig.Bridge = &cfg.Bridge
	br := &IMBridge{DB: db, Config: cfg}
	for guid, room := range map[string]id.RoomID{
		"SMS;-;+12025550123": "!sms:test", "iMessage;-;+12025550123": "!imessage:test", "any;-;+12025550123": "!unified:test",
		"any;+;group": "!group:test", "any;-;+12025550999": "",
	} {
		p := db.Portal.New()
		p.GUID, p.MXID = guid, room
		p.Insert(nil)
	}
	remote := map[id.UserID][]id.RoomID{"@otherbridge:test": {"!foreign:test"}, "@alice:test": {"!alice:test"}}
	foreign := map[id.UserID][]id.RoomID{"@otherbridge:test": {"!foreign:test"}, "@alice:test": {"!alice:test"}}
	writes := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/_matrix/client/v3/user/@owner:test/account_data/m.direct" {
			t.Errorf("wrong path %s", r.URL.Path)
		}
		if r.Method == http.MethodPut {
			writes++
			if err := json.NewDecoder(r.Body).Decode(&remote); err != nil {
				t.Error(err)
			}
			_, _ = w.Write([]byte(`{}`))
		} else {
			_ = json.NewEncoder(w).Encode(remote)
		}
	}))
	defer server.Close()
	client, err := mautrix.NewClient(server.URL, "@owner:test", "test")
	if err != nil {
		t.Fatal(err)
	}
	u := &User{User: &database.User{MXID: "@owner:test"}, bridge: br, log: log.Create(), DoublePuppetIntent: &appservice.IntentAPI{Client: client}}
	previousRegex := userIDRegex
	userIDRegex = nil
	defer func() { userIDRegex = previousRegex }()
	u.UpdateDirectChats(nil)
	const ghost id.UserID = "@sh-imessage_12025550123:test"
	want := []id.RoomID{"!imessage:test", "!sms:test", "!unified:test"}
	if !reflect.DeepEqual(remote[ghost], want) || len(remote) != 3 || writes != 1 {
		t.Fatalf("incorrect direct map: %v writes=%d", remote, writes)
	}
	for user, rooms := range foreign {
		if !reflect.DeepEqual(remote[user], rooms) {
			t.Fatal("changed another account's direct chats")
		}
	}
	u.UpdateDirectChats(nil)
	if writes != 1 {
		t.Fatal("unchanged sync rewrote account data")
	}
	u.UpdateDirectChats(map[id.UserID][]id.RoomID{ghost: {"!new:test"}})
	if !reflect.DeepEqual(remote[ghost], []id.RoomID{"!imessage:test", "!new:test", "!sms:test", "!unified:test"}) {
		t.Fatal("new room replaced the contact's existing rooms")
	}
	u.UpdateDirectChats(map[id.UserID][]id.RoomID{ghost: {"!new:test"}})
	if writes != 2 {
		t.Fatal("duplicate room caused another write")
	}
}
