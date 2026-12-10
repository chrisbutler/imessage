package bluebubbles

import (
	"errors"
	"fmt"
	"net/url"
	"time"
)

type RecoveryMessage struct {
	ChatGUID string `json:"chat_guid"`
	GUID     string `json:"guid"`
}

func (item RecoveryMessage) key() string { return item.ChatGUID + "/" + item.GUID }

type rowRecoveryJob struct {
	item    RecoveryMessage
	started time.Time
}

type rowRecoveryResult struct {
	item RecoveryMessage
	err  error
}

type rowRecoverySchedule func(rowRecoveryJob) bool

type RowRecoveryState struct {
	RowID   int               `json:"row_id"`
	Pending []RecoveryMessage `json:"pending,omitempty"`
}

type rowRecoveryBridge interface {
	recoveryBridge
	LoadBlueBubblesRowRecovery() (RowRecoveryState, error)
	SaveBlueBubblesRowRecovery(RowRecoveryState) error
}

const (
	recoveryPageSize = 256
	// A message can become visible just after its row is inserted, when its
	// chat association is saved. Recheck a small window behind the cursor.
	recoveryRowOverlap = 32
)

func recoverableMessage(raw Message) bool {
	return raw.GUID != "" && raw.ItemType == 0 && raw.AssociatedMessageGUID == "" &&
		!raw.IsSystemMessage && !raw.IsServiceMessage && !raw.IsSpam && raw.Error == 0 && raw.DateRetracted == 0 &&
		(raw.Text != "" || len(raw.Attachments) > 0 || len(raw.AttributedBody) > 0 || raw.HasPayloadData)
}

func (bb *blueBubbles) recoveryRows(afterRowID, limit int, afterTime int64, sort MessageQuerySort) ([]Message, bool, error) {
	request := struct {
		AfterRowID int              `json:"afterRowId"`
		Limit      int              `json:"limit"`
		After      int64            `json:"after,omitempty"`
		Sort       MessageQuerySort `json:"sort"`
		With       []string         `json:"with"`
	}{afterRowID, limit, afterTime, sort, []string{"chats", "attachments", "attributedBody", "payloadData"}}
	var response struct {
		Data     []Message `json:"data"`
		Metadata struct {
			OrderBy string `json:"orderBy"`
		} `json:"metadata"`
	}
	err := bb.apiPost("/api/v1/message/query", request, &response)
	return response.Data, response.Metadata.OrderBy == "rowId", err
}

func (bb *blueBubbles) reconcileMessageRows(bridge rowRecoveryBridge, queued map[string]time.Time, started time.Time, schedule rowRecoverySchedule) (bool, int, error) {
	state, err := bridge.LoadBlueBubblesRowRecovery()
	if err != nil {
		return true, 0, err
	}
	cursor := max(0, state.RowID-recoveryRowOverlap)
	highWater, afterTime := state.RowID, int64(0)
	if state.RowID == 0 {
		last, supported, err := bb.recoveryRows(0, 1, 0, MessageQuerySortDesc)
		if err != nil || !supported || len(last) == 0 {
			return supported, len(state.Pending), err
		}
		// Audit recent history once. Capture the high-water row first so
		// messages observed later get scanned regardless of their timestamp.
		highWater = last[0].OriginalROWID
		afterTime = started.AddDate(0, 0, -30).UnixMilli()
	}
	pending := make(map[RecoveryMessage]bool, len(state.Pending))
	for _, item := range state.Pending {
		pending[item] = true
	}
	changed := false
	for {
		rows, supported, err := bb.recoveryRows(cursor, recoveryPageSize, afterTime, MessageQuerySortAsc)
		if err != nil || !supported {
			return supported, len(state.Pending), err
		}
		for _, raw := range rows {
			if raw.OriginalROWID <= cursor {
				return true, len(state.Pending), errors.New("BlueBubbles row query returned unordered messages")
			}
			cursor = raw.OriginalROWID
			if !recoverableMessage(raw) {
				continue
			}
			for _, chat := range raw.Chats {
				item := RecoveryMessage{ChatGUID: chat.GUID, GUID: raw.GUID}
				if chat.GUID != "" && !pending[item] && !bridge.BlueBubblesHasMessage(chat.GUID, raw.GUID) {
					state.Pending = append(state.Pending, item)
					pending[item] = true
					changed = true
				}
			}
		}
		if len(rows) < recoveryPageSize {
			break
		}
	}
	newCursor := max(cursor, highWater)
	if changed || newCursor != state.RowID {
		state.RowID = newCursor
		if err := bridge.SaveBlueBubblesRowRecovery(state); err != nil {
			return true, len(state.Pending), err
		}
	}
	bb.healthLock.Lock()
	bb.health.LastIndexed = started
	bb.healthLock.Unlock()

	remaining := state.Pending[:0]
	for _, item := range state.Pending {
		key := item.key()
		if bridge.BlueBubblesHasMessage(item.ChatGUID, item.GUID) {
			delete(queued, key)
			continue
		}
		remaining = append(remaining, item)
		if time.Since(queued[key]) < 2*time.Minute {
			continue
		}
		if schedule(rowRecoveryJob{item, started}) {
			queued[key] = time.Now()
		}
	}
	if len(remaining) < len(state.Pending) {
		state.Pending = remaining
		if err := bridge.SaveBlueBubblesRowRecovery(state); err != nil {
			return true, len(state.Pending), err
		}
	}
	return true, len(remaining), nil
}

func (bb *blueBubbles) runRowRecovery(jobs <-chan rowRecoveryJob, done chan<- rowRecoveryResult) {
	ctx := bb.requestContext()
	for {
		select {
		case <-ctx.Done():
			return
		case job := <-jobs:
			err := bb.replayRecoveryMessage(job.item, job.started)
			select {
			case <-ctx.Done():
				return
			case done <- rowRecoveryResult{job.item, err}:
			}
		}
	}
}

func (bb *blueBubbles) replayRecoveryMessage(item RecoveryMessage, started time.Time) error {
	var response MessageResponse
	params := map[string]string{"with": "chats,attachments,attributedBody,messageSummaryInfo,payloadData"}
	if err := bb.apiGet("/api/v1/message/"+url.PathEscape(item.GUID), params, &response); err != nil {
		return err
	}
	raw := response.Data
	for _, chat := range raw.Chats {
		if chat.GUID == item.ChatGUID && raw.GUID == item.GUID {
			raw.Chats = []Chat{chat}
			msg, err := bb.convertBBMessageToiMessage(raw)
			if err != nil {
				return fmt.Errorf("message conversion failed: %w", err)
			}
			msg.HistoricalRecovery = msg.Time.Before(started.Add(-24 * time.Hour))
			select {
			case bb.messageChan <- msg:
				return nil
			case <-bb.requestContext().Done():
				return bb.requestContext().Err()
			}
		}
	}
	return errors.New("BlueBubbles recovery message no longer has its original chat")
}
