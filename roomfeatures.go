package main

import (
	"fmt"
	"sort"

	"go.mau.fi/mautrix-imessage/imessage"
	"maunium.net/go/mautrix/event"
)

var roomFeaturesEvent = event.Type{Type: "com.beeper.room_features", Class: event.StateEventType}

// This is the client-facing capability event used by current Beeper clients.
// It is distinct from the connector's capabilities and BlueBubbles server info.
func blueBubblesRoomFeatures(caps imessage.ConnectorCapabilities, unicodeEmoji bool, service string) map[string]any {
	// macOS unified chats use "any" as their transport identifier. They must
	// retain connector capabilities. SMS reaction support is supplied by the
	// caller, separately from iMessage-only editing/reply features.
	if service == "SMS" {
		caps.EditMessages = false
		caps.UnsendMessages = false
		caps.SendCaptions = false
		caps.SendReadReceipts = false
		caps.SendTypingNotifications = false
	}
	level := func(supported bool) int {
		if supported {
			return 2
		}
		return -2
	}
	files := make(map[string]any)
	for _, kind := range []string{"m.image", "m.audio", "m.video", "m.file", "org.matrix.msc3245.voice", "fi.mau.gif", "m.sticker"} {
		files[kind] = map[string]any{"mime_types": map[string]int{"*/*": 2}, "caption": level(caps.SendCaptions)}
	}
	features := map[string]any{
		"id":              fmt.Sprintf("fi.mau.imessage.bluebubbles.v2.%t.%t.%t.%t.%t", unicodeEmoji, caps.SendTapbacks, caps.SendCaptions, caps.EditMessages, caps.UnsendMessages),
		"file":            files,
		"max_text_length": 20000,
		"reply":           level(caps.SendTapbacks && service != "SMS"),
		"edit":            level(caps.EditMessages),
		"delete":          level(caps.UnsendMessages),
		"reaction":        level(caps.SendTapbacks),
		"reaction_count":  1,
		// This field means uploaded/custom image emoji, not arbitrary Unicode emoji.
		"custom_emoji_reactions": false,
		"read_receipts":          caps.SendReadReceipts,
		"typing_notifications":   caps.SendTypingNotifications,
	}
	if !unicodeEmoji || !caps.SendTapbacks {
		features["allowed_reactions"] = []string{"❤️", "👍️", "👎️", "😂", "‼️", "❓"}
	}
	return features
}

func (portal *Portal) getRoomFeatures() map[string]any {
	if portal.bridge.Config.IMessage.Platform != "bluebubbles" {
		return nil
	}
	service := portal.Identifier.Service
	unicodeEmoji := imessage.SupportsEmojiTapbacks(portal.bridge.IM)
	if service == "SMS" || portal.hasSMSEmojiOptIn() {
		service = "SMS"
		unicodeEmoji = unicodeEmoji && portal.hasSMSEmojiOptIn()
	}
	return blueBubblesRoomFeatures(portal.bridge.IM.Capabilities(), unicodeEmoji, service)
}

func roomFeatureStateEvents(bridgeInfoStateKey string, features map[string]any) []*event.Event {
	// Current bridge SDKs use the m.bridge state key. Android 4.60.0's room
	// state refresh looks up only the empty key, so publish the same capabilities
	// under both keys. Neither event changes room identity or message routing.
	keys := []string{bridgeInfoStateKey, ""}
	if bridgeInfoStateKey == "" {
		keys = keys[:1]
	}
	events := make([]*event.Event, 0, len(keys))
	for _, key := range keys {
		stateKey := key
		events = append(events, &event.Event{
			Type: roomFeaturesEvent, StateKey: &stateKey,
			Content: event.Content{Parsed: features},
		})
	}
	return events
}

func (portal *Portal) UpdateRoomFeatures() {
	features := portal.getRoomFeatures()
	if portal.MXID == "" || features == nil {
		return
	}
	featureID := features["id"].(string)
	for _, evt := range roomFeatureStateEvents(portal.getBridgeInfoStateKey(), features) {
		cachePrefix := "bluebubbles_room_features:"
		if *evt.StateKey == "" {
			cachePrefix = "bluebubbles_room_features_android:"
		}
		cacheKey := cachePrefix + string(portal.MXID)
		if portal.bridge.DB.KV.Get(cacheKey) == featureID {
			continue
		}
		_, err := portal.bridge.Bot.SendStateEvent(portal.MXID, evt.Type, *evt.StateKey, evt.Content.Parsed)
		if err != nil {
			portal.log.Warnln("Failed to update Beeper room features:", err)
		} else {
			portal.bridge.DB.KV.Set(cacheKey, featureID)
			portal.log.Debugln("Updated Beeper room features")
		}
	}
}

func (br *IMBridge) refreshRoomFeatures() {
	if br.Config.IMessage.Platform != "bluebubbles" {
		return
	}
	portals := br.GetAllPortals()
	// Repair unified chats before refreshing unaffected historical portals.
	sort.SliceStable(portals, func(i, j int) bool {
		if left, right := portals[i].hasSMSEmojiOptIn(), portals[j].hasSMSEmojiOptIn(); left != right {
			return left
		}
		return portals[i].Identifier.Service == "any" && portals[j].Identifier.Service != "any"
	})
	for _, portal := range portals {
		portal.UpdateRoomFeatures()
		portal.syncReactionPickerProtocol()
	}
	br.Log.Infoln("Beeper room feature refresh complete")
	for _, portal := range br.GetAllPortals() {
		if portal.Identifier.Service != "any" {
			continue
		}
		var received map[string]any
		err := br.Bot.StateEvent(portal.MXID, roomFeaturesEvent, "", &received)
		if err != nil {
			br.Log.Warnln("Could not verify published room features:", err)
			continue
		}
		_, restricted := received["allowed_reactions"]
		if received["reaction"] == float64(2) && !restricted {
			br.Log.Infoln("Verified unrestricted Unicode reactions in Android-compatible room state")
		}
		var info CustomBridgeInfoContent
		if err := br.Bot.StateEvent(portal.MXID, event.StateBridge, portal.getBridgeInfoStateKey(), &info); err == nil {
			br.Log.Infofln("Unified chat bridge protocol: %s, service: %s", info.Protocol.ID, info.Channel.Service)
		}
		if levels, err := br.Bot.PowerLevels(portal.MXID); err == nil {
			br.Log.Infofln("Unified chat reaction power: user=%d required=%d", levels.GetUserLevel(br.user.MXID), levels.GetEventLevel(event.EventReaction))
		}
		break
	}
}
