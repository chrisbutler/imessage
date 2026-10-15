package main

import (
	"go.mau.fi/mautrix-imessage/imessage"
	"maunium.net/go/mautrix/event"
)

// Android 4.60.0 inherits the six-emoji imessagego preset even when room
// capabilities allow arbitrary Unicode. An unknown protocol selects its
// generic picker. This opt-in changes no identifiers used for message routing.
const blueBubblesPickerProtocol = "imessage-bluebubbles"

func (portal *Portal) hasSMSEmojiOptIn() bool {
	if portal.MXID == "" {
		return false
	}
	for _, roomID := range portal.bridge.Config.IMessage.BlueBubblesSMSEmojiReactionRooms {
		if roomID == portal.MXID {
			return true
		}
	}
	return false
}

func (portal *Portal) useGenericReactionPicker() bool {
	if portal.bridge.Config.IMessage.Platform != "bluebubbles" || portal.MXID == "" ||
		(portal.Identifier.Service != "iMessage" && portal.Identifier.Service != "any" &&
			!(portal.Identifier.Service == "SMS" && portal.hasSMSEmojiOptIn())) ||
		!imessage.SupportsEmojiTapbacks(portal.bridge.IM) || !portal.bridge.IM.Capabilities().SendTapbacks {
		return false
	}
	for _, roomID := range portal.bridge.Config.IMessage.BlueBubblesAndroidPickerCompatRooms {
		if roomID == portal.MXID {
			return true
		}
	}
	return false
}

func (portal *Portal) pickerProtocolMatches(expected CustomBridgeInfoContent) bool {
	for _, evt := range []event.Type{event.StateBridge, event.StateHalfShotBridge} {
		var actual CustomBridgeInfoContent
		if err := portal.bridge.Bot.StateEvent(portal.MXID, evt, portal.getBridgeInfoStateKey(), &actual); err != nil ||
			actual.Protocol.ID != expected.Protocol.ID || actual.BridgeBot != expected.BridgeBot ||
			actual.Creator != expected.Creator || actual.Channel.GUID != expected.Channel.GUID ||
			actual.Channel.ID != expected.Channel.ID || actual.Channel.Service != expected.Channel.Service {
			return false
		}
	}
	return true
}

func (portal *Portal) syncReactionPickerProtocol() {
	if portal.MXID == "" {
		return
	}
	cacheKey := "bluebubbles_picker_compat_protocol:" + string(portal.MXID)
	enabled := portal.useGenericReactionPicker()
	if !enabled && portal.bridge.DB.KV.Get(cacheKey) == "" {
		return
	}
	if enabled {
		// Do not expose a generic picker until Android can read the correct
		// per-room capabilities, including one reaction per sender.
		var features map[string]any
		err := portal.bridge.Bot.StateEvent(portal.MXID, roomFeaturesEvent, "", &features)
		allowed, restricted := features["allowed_reactions"]
		if err != nil || features["reaction"] != float64(2) || features["reaction_count"] != float64(1) ||
			(restricted && allowed != nil) {
			portal.bridge.Log.Warnln("Picker compatibility deferred: unrestricted room capabilities were not verified")
			return
		}
	}
	_, expected := portal.getBridgeInfo()
	if !portal.pickerProtocolMatches(expected) {
		// Record intent before either event write, so removing the setting can
		// roll back a partial publication or an interrupted startup.
		portal.bridge.DB.KV.Set(cacheKey, "pending")
		portal.UpdateBridgeInfo()
		if !portal.pickerProtocolMatches(expected) {
			portal.bridge.Log.Warnln("Picker compatibility publication could not be verified; retrying on next startup")
			return
		}
	}
	if enabled {
		portal.bridge.DB.KV.Set(cacheKey, blueBubblesPickerProtocol)
		portal.bridge.Log.Infoln("Verified generic reaction picker protocol in both bridge state events")
	} else {
		portal.bridge.DB.KV.Delete(cacheKey)
		portal.bridge.Log.Infoln("Verified restoration of original reaction picker protocol")
	}
}
