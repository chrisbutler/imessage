package main

import (
	"reflect"
	"testing"

	"go.mau.fi/mautrix-imessage/database"
	"go.mau.fi/mautrix-imessage/imessage"
)

func TestStartupCatchupPrioritizesNativeActivityOverStalePortals(t *testing.T) {
	var portals []*Portal
	for _, guid := range []string{"stale-first", "older-active", "stale-middle", "latest-active"} {
		portals = append(portals, &Portal{Portal: &database.Portal{GUID: guid}})
	}
	chats := []imessage.ChatIdentifier{
		{ChatGUID: "new-unbridged-chat"}, {ChatGUID: "latest-active"},
		{ChatGUID: "older-active"}, {ChatGUID: "latest-active"},
	}
	ordered := prioritizePortalsForSync(portals, chats)
	var got []string
	for _, p := range ordered {
		got = append(got, p.GUID)
	}
	want := []string{"latest-active", "older-active", "stale-first", "stale-middle"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("sync order %v, want %v", got, want)
	}
	if portals[0].GUID != "stale-first" {
		t.Fatal("priority calculation mutated the cached portal list")
	}
	if !reflect.DeepEqual(prioritizePortalsForSync(portals, nil), portals) {
		t.Fatal("failed activity lookup must retain all existing portals")
	}
}

func TestNativeInventoryKeepsHistoryButSkipsObsoleteMetadata(t *testing.T) {
	old := &Portal{Portal: &database.Portal{GUID: "obsolete"}}
	live := &Portal{Portal: &database.Portal{GUID: "native"}}
	portals := []*Portal{old, live}
	got := filterNativePortals(portals, []imessage.ChatIdentifier{{ChatGUID: "native"}})
	if len(got) != 1 || got[0] != live || len(portals) != 2 || portals[0] != old {
		t.Fatal("native filtering changed cached history or included stale GUID")
	}
}
