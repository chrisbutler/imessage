package main

import (
	"go.mau.fi/mautrix-imessage/imessage"
	"time"
)

// Process the native app's most recently active conversations before cleaning
// up old portals. Otherwise messages received while offline can wait behind
// hundreds of stale rooms and contact profile requests after a restart.
func prioritizePortalsForSync(portals []*Portal, chats []imessage.ChatIdentifier) []*Portal {
	byGUID := make(map[string]*Portal, len(portals))
	for _, portal := range portals {
		byGUID[portal.GUID] = portal
	}
	ordered := make([]*Portal, 0, len(portals))
	seen := make(map[string]bool, len(portals))
	for _, chat := range chats {
		if portal := byGUID[chat.ChatGUID]; portal != nil && !seen[portal.GUID] {
			ordered = append(ordered, portal)
			seen[portal.GUID] = true
		}
	}
	for _, portal := range portals {
		if !seen[portal.GUID] {
			ordered = append(ordered, portal)
			seen[portal.GUID] = true
		}
	}
	return ordered
}

// Native inventory is authoritative for metadata refreshes. Keep obsolete Matrix
// rooms and their history, but don't repeatedly sync/invite/backfill their GUIDs.
func (br *IMBridge) nativeSyncPortals(portals []*Portal) []*Portal {
	if br.Config.IMessage.Platform != "bluebubbles" {
		return portals
	}
	chats, err := br.IM.GetChatsWithMessagesAfter(time.Unix(0, 0))
	if err != nil {
		br.ZLog.Warn().Err(err).Msg("Native chat inventory unavailable; deferring metadata sync")
		return nil
	}
	return filterNativePortals(portals, br.withNativeAliases(chats))
}

func (br *IMBridge) withNativeAliases(chats []imessage.ChatIdentifier) []imessage.ChatIdentifier {
	result := make([]imessage.ChatIdentifier, 0, len(chats))
	for _, chat := range chats {
		if portal := br.DB.Portal.GetByGUID(chat.ChatGUID); portal != nil && portal.GUID != chat.ChatGUID {
			result = append(result, imessage.ChatIdentifier{ChatGUID: portal.GUID, ThreadID: chat.ThreadID})
		}
		result = append(result, chat)
	}
	return result
}
func filterNativePortals(portals []*Portal, chats []imessage.ChatIdentifier) []*Portal {
	native := make(map[string]bool, len(chats))
	for _, chat := range chats {
		native[chat.ChatGUID] = true
	}
	out := make([]*Portal, 0, len(portals))
	for _, portal := range portals {
		if native[portal.GUID] {
			out = append(out, portal)
		}
	}
	return out
}
