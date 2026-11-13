package main

import (
	"encoding/json"
	"testing"

	"go.mau.fi/mautrix-imessage/imessage"
	"maunium.net/go/mautrix/appservice"
	"maunium.net/go/mautrix/id"
)

func TestDirectRoomMetadataIncludesBeeperClassification(t *testing.T) {
	for _, tc := range []struct {
		service string
		group   bool
	}{{"any", false}, {"SMS", false}, {"iMessage", false}, {"any", true}} {
		t.Run(tc.service+map[bool]string{true: "/group", false: "/direct"}[tc.group], func(t *testing.T) {
			p := pickerTestPortal()
			p.Identifier = imessage.Identifier{Service: tc.service, LocalID: "contact", IsGroup: tc.group}
			p.bridge.puppets = map[string]*Puppet{"contact": {Intent: &appservice.IntentAPI{UserID: id.UserID("@contact:example.org")}}}
			_, info := p.getBridgeInfo()
			wire, err := json.Marshal(info)
			if err != nil {
				t.Fatal(err)
			}
			var data map[string]any
			if err := json.Unmarshal(wire, &data); err != nil {
				t.Fatal(err)
			}
			if tc.group {
				if _, ok := data["com.beeper.room_type"]; ok {
					t.Fatal("real group marked as a DM")
				}
				if _, ok := data["com.beeper.room_type.v2"]; ok {
					t.Fatal("real group marked as a DM")
				}
			} else if data["com.beeper.room_type"] != "dm" || data["com.beeper.room_type.v2"] != "dm" {
				t.Fatal("direct room missing client classification")
			}
			channel := data["channel"].(map[string]any)
			if channel["fi.mau.imessage.guid"] != p.GUID || channel["fi.mau.imessage.service"] != tc.service {
				t.Fatal("room classification changed native routing metadata")
			}
		})
	}
}
