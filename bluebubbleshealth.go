package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"go.mau.fi/mautrix-imessage/imessage"
	"go.mau.fi/mautrix-imessage/imessage/bluebubbles"
)

const (
	recoveryCursorKey = "bluebubbles_text_media_verified_at"
	recoveryRowKey    = "bluebubbles_text_media_row_recovery"
)

func (br *IMBridge) LoadBlueBubblesRowRecovery() (state bluebubbles.RowRecoveryState, err error) {
	if value := br.DB.KV.Get(recoveryRowKey); value != "" {
		err = json.Unmarshal([]byte(value), &state)
	}
	return
}

func (br *IMBridge) SaveBlueBubblesRowRecovery(state bluebubbles.RowRecoveryState) error {
	value, err := json.Marshal(state)
	if err != nil {
		return err
	}
	_, err = br.DB.Exec(`
		INSERT INTO kv_store (key, value) VALUES ($1, $2)
		ON CONFLICT (key) DO UPDATE SET value=excluded.value
	`, recoveryRowKey, string(value))
	return err
}

func (br *IMBridge) BlueBubblesRecoverySince() time.Time {
	ts, err := strconv.ParseInt(br.DB.KV.Get(recoveryCursorKey), 10, 64)
	if err != nil {
		now := time.Now()
		br.BlueBubblesRecoveryComplete(now)
		return now
	}
	return time.UnixMilli(ts)
}
func (br *IMBridge) BlueBubblesRecoveryComplete(at time.Time) {
	br.DB.KV.Set(recoveryCursorKey, strconv.FormatInt(at.UnixMilli(), 10))
}
func (br *IMBridge) BlueBubblesHasPortal(chat string) bool {
	portal := br.DB.Portal.GetByGUID(chat)
	return portal != nil && portal.MXID != ""
}
func (br *IMBridge) BlueBubblesHasMessage(chat, guid string) bool {
	if known := br.DB.Message.GetLastByGUID(chat, guid); known != nil && known.MXID != "" {
		return true
	}
	// A native GUID already bridged to an older copy of the same direct chat
	// is accounted for even if Messages now reports a unified chat ID.
	native := imessage.ParseIdentifier(chat)
	if native.IsGroup || native.LocalID == "" {
		return false
	}
	mapped := br.DB.Message.FindChatByGUID(guid)
	if mapped == "" {
		return false
	}
	other := imessage.ParseIdentifier(mapped)
	return !other.IsGroup && other.LocalID == native.LocalID
}
func (br *IMBridge) writeBlueBubblesHealth() {
	connector, ok := br.IM.(interface {
		Health() bluebubbles.TransportHealth
	})
	if !ok {
		return
	}
	path := filepath.Join(filepath.Dir(br.ConfigPath), "bluebubbles-health.json")
	var lastPing, lastPingSuccess time.Time
	for {
		if br.Websocket && time.Since(lastPing) > 30*time.Second {
			_, server, _ := br.PingServer()
			lastPing = time.Now()
			if !server.IsZero() {
				lastPingSuccess = lastPing
			}
		}
		data, err := json.Marshal(struct {
			BeeperPing time.Time                   `json:"beeper_last_ping_success"`
			Build      string                      `json:"build"`
			PID        int                         `json:"pid"`
			UpdatedAt  time.Time                   `json:"updated_at"`
			Transport  bluebubbles.TransportHealth `json:"transport"`
		}{lastPingSuccess, BuildTime, os.Getpid(), time.Now(), connector.Health()})
		if err == nil {
			stage := path + ".tmp"
			if err = os.WriteFile(stage, data, 0600); err == nil {
				err = os.Rename(stage, path)
			}
		}
		if err != nil {
			br.ZLog.Warn().Err(err).Msg("Failed to write bridge health snapshot")
		}
		time.Sleep(10 * time.Second)
	}
}
