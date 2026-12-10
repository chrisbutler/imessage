package main

import (
	"testing"
	"time"

	"go.mau.fi/mautrix-imessage/database"
	"go.mau.fi/mautrix-imessage/imessage"
	"maunium.net/go/mautrix/appservice"
	"maunium.net/go/mautrix/bridge/bridgeconfig"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

func TestNewRoomHistoryLeavesTriggerAndLaterMessagesForLiveDelivery(t *testing.T) {
	now := time.Now()
	older := &imessage.Message{GUID: "history", Time: now.Add(-time.Hour), RowID: 12}
	sameTime := &imessage.Message{GUID: "earlier-row", Time: now, RowID: 13}
	trigger := &imessage.Message{GUID: "incoming", Time: now, RowID: 14}
	laterRow := &imessage.Message{GUID: "later-row", Time: now, RowID: 15}
	later := &imessage.Message{GUID: "later", Time: now.Add(time.Minute), RowID: 16}
	got := historyBeforeLiveMessage([]*imessage.Message{older, sameTime, trigger, laterRow, later}, trigger, 2)
	if len(got) != 2 || got[0] != older || got[1] != sameTime {
		t.Fatalf("wrong messages reserved for history: %v", got)
	}
}

func TestBeeperHistoryOldReadTapbackCannotReplaceUnreadText(t *testing.T) {
	p := pickerTestPortal()
	p.bridge.Config.Homeserver.Software = bridgeconfig.SoftwareHungry
	p.bridge.Config.Bridge.Backfill.UnreadHoursThreshold = 720
	p.bridge.user = &User{User: &database.User{MXID: "@owner:example.org"}, DoublePuppetIntent: &appservice.IntentAPI{UserID: "@owner:example.org"}}
	now := time.Now()
	previous := &imessage.Message{GUID: "old-message", Text: "previous", Time: now.AddDate(-1, 0, 0), IsRead: true}
	tapback := &imessage.Message{
		GUID: "old-reaction", Time: previous.Time.Add(time.Minute), IsFromMe: true,
		Tapback: &imessage.Tapback{TargetGUID: previous.GUID},
	}
	incoming := &imessage.Message{GUID: "incoming", Text: "unread", Time: now}
	// A read record can arrive after a newer unread record in a history query.
	messages := []*imessage.Message{incoming, previous, tapback}
	evts, metas, _, read, err := p.convertBackfill(messages)
	if err != nil || read || len(evts) != 2 {
		t.Fatalf("unexpected text conversion, read=%v count=%d err=%v", read, len(evts), err)
	}
	evts, metas = p.addTapbacksToBeeperBatch(evts, metas, messages)
	want := []string{previous.GUID, tapback.GUID, incoming.GUID}
	if len(metas) != len(want) {
		t.Fatalf("got %d backfill events", len(metas))
	}
	for i, meta := range metas {
		if meta.GUID != want[i] || evts[i].ID != p.deterministicEventID(want[i], 0) {
			t.Fatalf("event or database mapping was reordered incorrectly at %d", i)
		}
	}
	relation := evts[1].Content.Parsed.(*event.ReactionEventContent).RelatesTo
	if relation.EventID != evts[0].ID || metas[1].TapbackTarget.MXID == id.EventID("") {
		t.Fatal("reaction lost its same-batch target")
	}
}
