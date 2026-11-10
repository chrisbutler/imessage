package main

import (
	"path/filepath"
	"testing"

	"go.mau.fi/mautrix-imessage/config"
	"go.mau.fi/mautrix-imessage/database"
	"go.mau.fi/mautrix-imessage/imessage"
	"go.mau.fi/util/dbutil"
	log "maunium.net/go/maulogger/v2"
	"maunium.net/go/mautrix/id"
)

func TestSendStatusReturnsToLegacyRoomOwningEvent(t *testing.T) {
	raw, err := dbutil.NewWithDialect(filepath.Join(t.TempDir(), "bridge.db"), "sqlite3")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.RawDB.Close()
	db := database.New(raw, log.Create())
	if err := db.Upgrade(); err != nil {
		t.Fatal(err)
	}
	br := &IMBridge{DB: db, Config: &config.Config{}, portalsByGUID: make(map[string]*Portal)}
	for _, guid := range []string{"SMS;-;+12025550123", "any;-;+12025550123"} {
		record := db.Portal.New()
		record.GUID, record.MXID = guid, id.RoomID("!"+guid+":test")
		record.Insert(nil)
		br.portalsByGUID[guid] = &Portal{Portal: record, MessageStatuses: make(chan *imessage.SendMessageStatus, 2)}
	}
	msg := db.Message.New()
	msg.PortalGUID, msg.GUID, msg.MXID = "SMS;-;+12025550123", "sent-guid", "$original"
	msg.Insert(nil)
	handler := &iMessageHandler{bridge: br, log: log.Create()}
	failed := &imessage.SendMessageStatus{GUID: msg.GUID, ChatGUID: "any;-;+12025550123", Status: "failed"}
	handler.HandleMessageStatus(failed)
	if len(br.portalsByGUID[msg.PortalGUID].MessageStatuses) != 1 || len(br.portalsByGUID[failed.ChatGUID].MessageStatuses) != 0 {
		t.Fatal("failure routed away from original Matrix event")
	}
	unknown := &imessage.SendMessageStatus{GUID: "unmapped", ChatGUID: failed.ChatGUID, Status: "sent"}
	handler.HandleMessageStatus(unknown)
	if len(br.portalsByGUID[unknown.ChatGUID].MessageStatuses) != 1 {
		t.Fatal("unmapped status lost native chat routing")
	}
}
