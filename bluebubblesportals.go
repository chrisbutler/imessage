package main

import (
	"strings"

	"go.mau.fi/mautrix-imessage/database"
)

// BlueBubbles reports unified direct chats when macOS consolidates the older
// service-specific identifiers. Reuse a room only after checking the native
// participant and either the thread ID or a message from the old room.
func (br *IMBridge) linkBlueBubblesDirectChat(guid string) {
	address, unified := strings.CutPrefix(guid, "any;-;")
	if !unified || address == "" || br.Config.IMessage.Platform != "bluebubbles" {
		return
	}
	if existing := br.DB.Portal.GetByGUID(guid); existing != nil && existing.MXID != "" {
		return
	}
	var candidates []*database.Portal
	for _, service := range []string{"iMessage", "SMS", "RCS"} {
		legacy := service + ";-;" + address
		portal := br.DB.Portal.GetByGUID(legacy)
		if portal != nil && portal.GUID == legacy && portal.MXID != "" {
			candidates = append(candidates, portal)
		}
	}
	if len(candidates) == 0 {
		return
	}
	info, err := br.IM.GetChatInfo(guid, "")
	if err != nil || info == nil || info.JSONChatGUID != guid || len(info.Members) != 1 || info.Members[0] != address {
		return
	}

	var best *database.Portal
	var bestTimestamp int64
	for _, candidate := range candidates {
		last := br.DB.Message.GetLastInChat(candidate.GUID)
		sameThread := info.ThreadID != "" && candidate.ThreadID == info.ThreadID
		if !sameThread {
			connector, ok := br.IM.(interface{ MessageInChat(string, string) bool })
			if !ok || last == nil || !connector.MessageInChat(last.GUID, guid) {
				continue
			}
		}
		var timestamp int64
		if last != nil {
			timestamp = last.Timestamp
		}
		if best == nil || timestamp > bestTimestamp {
			best, bestTimestamp = candidate, timestamp
		}
	}
	if best == nil {
		return
	}

	br.portalsLock.Lock()
	defer br.portalsLock.Unlock()
	// A portal already in memory can be in the middle of room creation.
	// Let its existing worker finish instead of taking over its identifier.
	if br.portalsByGUID[guid] != nil {
		return
	}
	if linked, err := br.DB.MergedChat.LinkUncreated(guid, best.GUID); err != nil {
		br.ZLog.Warn().Err(err).Msg("Failed to link unified direct chat")
	} else if linked {
		br.ZLog.Info().Str("native_chat", guid).Str("portal_guid", best.GUID).Msg("Linked unified direct chat to its existing Beeper room")
	}
}

func (portal *Portal) nativeChatGUID() string {
	if portal.bridge.Config.IMessage.Platform == "bluebubbles" && portal.IsPrivateChat() && portal.Identifier.Service != "any" {
		unified := "any;-;" + portal.Identifier.LocalID
		if portal.bridge.DB != nil && portal.bridge.DB.MergedChat.Get(unified) == portal.GUID {
			return unified
		}
	}
	return portal.GUID
}
