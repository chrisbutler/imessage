package main

import (
	"path/filepath"
	"testing"

	"github.com/rs/zerolog"
	"go.mau.fi/mautrix-imessage/config"
	"go.mau.fi/mautrix-imessage/database"
	"go.mau.fi/mautrix-imessage/imessage"
	"go.mau.fi/util/dbutil"
	log "maunium.net/go/maulogger/v2"
	"maunium.net/go/mautrix/bridge"
	"maunium.net/go/mautrix/id"
)

type nativeDirectChatTestAPI struct {
	pickerTestAPI
	info imessage.ChatInfo
}

func (api nativeDirectChatTestAPI) GetChatInfo(string, string) (*imessage.ChatInfo, error) {
	return &api.info, nil
}

func TestUnifiedDirectChatReusesVerifiedRoomAndPreservesExistingDuplicates(t *testing.T) {
	for _, testcase := range []struct {
		name         string
		nativeMember string
		unifiedMXID  id.RoomID
		wantLegacy   bool
	}{
		{"uncreated unified identifier", "+12025550123", "", true},
		{"unverified native participant", "+12025550124", "", false},
		{"previously created unified room", "+12025550123", "!existing:test", false},
	} {
		t.Run(testcase.name, func(t *testing.T) {
			raw, err := dbutil.NewWithDialect(filepath.Join(t.TempDir(), "bridge.db"), "sqlite3")
			if err != nil {
				t.Fatal(err)
			}
			defer raw.RawDB.Close()
			db := database.New(raw, log.Create())
			if err = db.Upgrade(); err != nil {
				t.Fatal(err)
			}
			const unified, legacy = "any;-;+12025550123", "SMS;-;+12025550123"
			for guid, room := range map[string]id.RoomID{unified: testcase.unifiedMXID, legacy: "!legacy:test"} {
				p := db.Portal.New()
				p.GUID, p.MXID, p.ThreadID = guid, room, "one-native-thread"
				p.Insert(nil)
			}
			saved := db.Message.New()
			saved.PortalGUID, saved.GUID, saved.MXID = legacy, "old-message", "$old"
			saved.Insert(nil)
			api := nativeDirectChatTestAPI{info: imessage.ChatInfo{
				JSONChatGUID: unified, Members: []string{testcase.nativeMember}, ThreadID: "one-native-thread",
			}}
			logger := zerolog.Nop()
			br := &IMBridge{
				Bridge: bridge.Bridge{ZLog: &logger},
				DB:     db, Config: &config.Config{IMessage: imessage.PlatformConfig{Platform: "bluebubbles"}}, IM: api,
			}
			br.linkBlueBubblesDirectChat(unified)
			br.linkBlueBubblesDirectChat(unified)
			newMapping := db.Portal.GetByGUID(unified)
			if (newMapping.GUID == legacy) != testcase.wantLegacy {
				t.Fatalf("unified identity unexpectedly uses %s", newMapping.GUID)
			}
			if old := db.Portal.GetByGUID(legacy); old == nil || old.MXID != "!legacy:test" || db.Message.GetLastByGUID(legacy, "old-message") == nil {
				t.Fatal("legacy room or existing message was changed")
			}
			if testcase.unifiedMXID != "" && newMapping.MXID != testcase.unifiedMXID {
				t.Fatal("unified conversation lost its current Beeper room")
			}
		})
	}
}
