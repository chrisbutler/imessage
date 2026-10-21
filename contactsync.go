package main

import (
	"fmt"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/id"
)

// Refresh existing contact profiles independently of per-room chat sync. This also
// updates group participants whose old native chat is no longer available.
// Contact records never create new rooms or ghost identities here.
func (br *IMBridge) syncBlueBubblesContactProfiles() {
	if br.Config.IMessage.Platform != "bluebubbles" {
		return
	}
	matched := 0
	var contacts []*Puppet
	for _, puppet := range br.GetAllPuppets() {
		if puppet == nil {
			continue
		}
		contact, err := br.IM.GetContactInfo(puppet.ID)
		if err != nil || contact == nil {
			continue
		}
		puppet.SyncWithContact(contact)
		// A matching local cache does not prove the homeserver profile matches.
		// Android can use that sender profile even when the room title is correct.
		if _, err := reconcileContactDisplayName(puppet.Intent.Client, puppet.MXID, puppet.Displayname); err != nil {
			br.ZLog.Warn().Err(err).Str("user_id", puppet.MXID.String()).Msg("Failed to reconcile contact display name")
		}
		contacts = append(contacts, puppet)
		matched++
	}
	br.ZLog.Info().Int("matched_profiles", matched).Msg("BlueBubbles contact profile sync complete")
	br.syncBlueBubblesRoomProfiles(contacts)
}

func reconcileContactDisplayName(client *mautrix.Client, user id.UserID, name string) (bool, error) {
	if name == "" {
		return false, nil
	}
	if client.UserID != user {
		return false, fmt.Errorf("contact profile client does not match the ghost user")
	}
	current, err := client.GetDisplayName(user)
	if err != nil {
		return false, err
	}
	if current.DisplayName == name {
		return false, nil
	}
	if err := client.SetDisplayName(name); err != nil {
		return false, err
	}
	actual, err := client.GetDisplayName(user)
	if err != nil {
		return false, err
	}
	if actual.DisplayName != name {
		return false, fmt.Errorf("contact display name readback did not match")
	}
	return true, nil
}
