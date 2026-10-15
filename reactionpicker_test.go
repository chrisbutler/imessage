package main

import (
	"reflect"
	"testing"

	"go.mau.fi/mautrix-imessage/config"
	"go.mau.fi/mautrix-imessage/database"
	"go.mau.fi/mautrix-imessage/imessage"
	"maunium.net/go/mautrix/appservice"
	"maunium.net/go/mautrix/bridge"
	"maunium.net/go/mautrix/bridge/bridgeconfig"
	"maunium.net/go/mautrix/id"
)

type pickerTestAPI struct {
	imessage.API
	imessage.EmojiTapbackAPI
	unicode, tapbacks bool
}

func (a pickerTestAPI) SupportsEmojiTapbacks() bool { return a.unicode }
func (a pickerTestAPI) Capabilities() imessage.ConnectorCapabilities {
	return imessage.ConnectorCapabilities{SendTapbacks: a.tapbacks}
}

func pickerTestPortal() *Portal {
	return &Portal{
		Portal:     &database.Portal{GUID: "any;+;test", MXID: "!selected:example.org", Name: "Test", ThreadID: "thread"},
		Identifier: imessage.Identifier{Service: "any", LocalID: "test", IsGroup: true},
		bridge: &IMBridge{
			Bridge: bridge.Bridge{Bot: &appservice.IntentAPI{UserID: "@bridge:example.org"}},
			Config: &config.Config{
				BaseConfig: &bridgeconfig.BaseConfig{},
				IMessage: imessage.PlatformConfig{
					Platform:                            "bluebubbles",
					BlueBubblesAndroidPickerCompatRooms: []id.RoomID{"!selected:example.org"},
				},
			},
			IM: pickerTestAPI{unicode: true, tapbacks: true},
		},
	}
}

func TestPickerCompatibilityScope(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Portal)
		want   bool
	}{
		{"selected unified room", func(*Portal) {}, true},
		{"selected iMessage room", func(p *Portal) { p.Identifier.Service = "iMessage" }, true},
		{"different room", func(p *Portal) { p.MXID = "!other:example.org" }, false},
		{"uncreated room", func(p *Portal) { p.MXID = "" }, false},
		{"SMS keeps classic reactions", func(p *Portal) { p.Identifier.Service = "SMS" }, false},
		{"verified SMS opts in", func(p *Portal) {
			p.Identifier.Service = "SMS"
			p.bridge.Config.IMessage.BlueBubblesSMSEmojiReactionRooms = []id.RoomID{p.MXID}
		}, true},
		{"RCS not opted in implicitly", func(p *Portal) { p.Identifier.Service = "RCS" }, false},
		{"other connector", func(p *Portal) { p.bridge.Config.IMessage.Platform = "mac-nosip" }, false},
		{"Unicode disabled", func(p *Portal) { p.bridge.IM = pickerTestAPI{tapbacks: true} }, false},
		{"private API disabled", func(p *Portal) { p.bridge.IM = pickerTestAPI{unicode: true} }, false},
		{"opt-in removed", func(p *Portal) { p.bridge.Config.IMessage.BlueBubblesAndroidPickerCompatRooms = nil }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := pickerTestPortal()
			tc.change(p)
			if p.useGenericReactionPicker() != tc.want {
				t.Fatal("incorrect compatibility selection")
			}
		})
	}
}

func TestSMSEmojiOptInKeepsTransportRestrictions(t *testing.T) {
	for _, service := range []string{"SMS", "any"} {
		t.Run(service, func(t *testing.T) {
			p := pickerTestPortal()
			p.Identifier.Service = service
			p.GUID = service + ";+;test"
			p.bridge.Config.IMessage.BlueBubblesAndroidPickerCompatRooms = nil
			key, original := p.getBridgeInfo()
			p.bridge.Config.IMessage.BlueBubblesSMSEmojiReactionRooms = []id.RoomID{p.MXID}
			p.bridge.Config.IMessage.BlueBubblesAndroidPickerCompatRooms = []id.RoomID{p.MXID}
			newKey, info := p.getBridgeInfo()
			if info.Protocol.ID != blueBubblesPickerProtocol {
				t.Fatal("mixed room did not select generic picker")
			}
			info.Protocol.ID = original.Protocol.ID
			if key != newKey || !reflect.DeepEqual(info, original) {
				t.Fatal("mixed picker changed identity, routing or display metadata")
			}
			features := p.getRoomFeatures()
			if _, restricted := features["allowed_reactions"]; restricted || features["reaction"] != 2 || features["reaction_count"] != 1 {
				t.Fatal("verified SMS room must allow one arbitrary Unicode reaction")
			}
			for _, name := range []string{"reply", "edit", "delete"} {
				if features[name] != -2 {
					t.Fatalf("SMS room incorrectly advertises %s", name)
				}
			}
			if features["read_receipts"] != false || features["typing_notifications"] != false {
				t.Fatal("SMS room incorrectly advertises read/typing support")
			}
			p.bridge.Config.IMessage.BlueBubblesSMSEmojiReactionRooms = nil
			p.bridge.Config.IMessage.BlueBubblesAndroidPickerCompatRooms = nil
			restoredKey, restored := p.getBridgeInfo()
			if restoredKey != key || !reflect.DeepEqual(restored, original) {
				t.Fatal("removing pilot failed to restore original metadata")
			}
			if service == "SMS" && len(p.getRoomFeatures()["allowed_reactions"].([]string)) != 6 {
				t.Fatal("unselected SMS room must retain classic reactions")
			}
		})
	}
}

func TestPickerCompatibilityPreservesIdentityAndRollsBack(t *testing.T) {
	p := pickerTestPortal()
	p.bridge.Config.IMessage.BlueBubblesAndroidPickerCompatRooms = nil
	originalKey, original := p.getBridgeInfo()
	originalFeatures := p.getRoomFeatures()
	p.bridge.Config.IMessage.BlueBubblesAndroidPickerCompatRooms = []id.RoomID{p.MXID}
	compatKey, compat := p.getBridgeInfo()
	if compat.Protocol.ID != blueBubblesPickerProtocol || original.Protocol.ID != "imessagego" {
		t.Fatal("incorrect protocol classification")
	}
	compat.Protocol.ID = original.Protocol.ID
	if compatKey != originalKey || !reflect.DeepEqual(compat, original) ||
		!reflect.DeepEqual(p.getRoomFeatures(), originalFeatures) {
		t.Fatal("compatibility mode changed routing, identity, display metadata or capabilities")
	}
	p.bridge.Config.IMessage.BlueBubblesAndroidPickerCompatRooms = nil
	restoredKey, restored := p.getBridgeInfo()
	if restoredKey != originalKey || !reflect.DeepEqual(restored, original) {
		t.Fatal("removing the opt-in failed to restore original bridge metadata")
	}
}
