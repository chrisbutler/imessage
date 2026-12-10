package bluebubbles

import (
	"errors"
	"fmt"
	"time"
)

// Recovery compares ordinary text/media messages with durable Matrix mappings.
// A cursor advances only after a subsequent scan sees every eligible GUID saved.
// Reactions and chat-state changes remain handled by their live event handlers.
type recoveryBridge interface {
	BlueBubblesRecoverySince() time.Time
	BlueBubblesRecoveryComplete(time.Time)
	BlueBubblesHasPortal(string) bool
	BlueBubblesHasMessage(string, string) bool
}

type TransportHealth struct {
	Connected       bool      `json:"connected"`
	LastFrame       time.Time `json:"last_frame"`
	WorkerStarted   time.Time `json:"worker_started"`
	QueueLength     int       `json:"queue_length"`
	QueueOverflows  uint64    `json:"queue_overflows"`
	LastScan        time.Time `json:"last_scan"`
	LastIndexed     time.Time `json:"last_indexed"`
	LastVerified    time.Time `json:"last_verified"`
	MissingMessages int       `json:"missing_messages"`
	RecoveryError   string    `json:"recovery_error,omitempty"`
	RecoveryScope   string    `json:"recovery_scope"`
}

func (bb *blueBubbles) Health() TransportHealth {
	bb.healthLock.Lock()
	defer bb.healthLock.Unlock()
	h := bb.health
	h.QueueLength = len(bb.eventQueue)
	h.RecoveryScope = "text_and_media"
	return h
}
func (bb *blueBubbles) setConnected(connected bool) {
	bb.healthLock.Lock()
	bb.health.Connected = connected
	bb.healthLock.Unlock()
}
func (bb *blueBubbles) requestRecovery() {
	if bb.recoveryWake != nil {
		select {
		case bb.recoveryWake <- struct{}{}:
		default:
		}
	}
}
func (bb *blueBubbles) processEvents() {
	for {
		select {
		case <-bb.requestContext().Done():
			return
		case payload := <-bb.eventQueue:
			bb.healthLock.Lock()
			bb.health.WorkerStarted = time.Now()
			bb.healthLock.Unlock()
			if err := bb.dispatchEvent(payload); err != nil {
				bb.log.Warn().Err(err).Msg("Event processing failed; scheduling reconciliation")
				bb.requestRecovery()
			}
			bb.healthLock.Lock()
			bb.health.WorkerStarted = time.Time{}
			bb.healthLock.Unlock()
		}
	}
}
func (bb *blueBubbles) recoverHistory() {
	// Allow the main bridge's event consumers to start before the first replay.
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case <-bb.requestContext().Done():
		return
	case <-timer.C:
	}
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	pending := map[string]time.Time{}
	const parallelRecoveries = 4
	jobs := make(chan rowRecoveryJob, parallelRecoveries)
	done := make(chan rowRecoveryResult, parallelRecoveries)
	activeChats := make(map[string]bool)
	for range parallelRecoveries {
		go bb.runRowRecovery(jobs, done)
	}
	schedule := func(job rowRecoveryJob) bool {
		if activeChats[job.item.ChatGUID] || len(activeChats) >= parallelRecoveries {
			return false
		}
		activeChats[job.item.ChatGUID] = true
		jobs <- job
		return true
	}
	for {
		err := bb.reconcileHistory(pending, schedule)
		if err != nil {
			bb.log.Warn().Err(err).Msg("Text/media reconciliation incomplete; will retry")
		}
		select {
		case <-bb.requestContext().Done():
			return
		case result := <-done:
			delete(activeChats, result.item.ChatGUID)
			pending[result.item.key()] = time.Now()
			if result.err != nil {
				bb.log.Warn().Err(result.err).Str("message_guid", result.item.GUID).Msg("Could not recover message; retry pending")
			}
		case <-ticker.C:
		case <-bb.recoveryWake:
		}
	}
}
func (bb *blueBubbles) reconcileHistory(pending map[string]time.Time, schedule rowRecoverySchedule) error {
	bridge, ok := bb.bridge.(recoveryBridge)
	if !ok {
		return nil
	}
	started := time.Now()
	missing := 0
	var scanErr error
	defer func() {
		bb.healthLock.Lock()
		defer bb.healthLock.Unlock()
		bb.health.LastScan = time.Now()
		bb.health.MissingMessages = missing
		if scanErr != nil {
			bb.health.RecoveryError = scanErr.Error()
		} else {
			bb.health.RecoveryError = ""
		}
		if scanErr == nil && missing == 0 {
			bb.health.LastVerified = started
		}
	}()
	if rowBridge, ok := bridge.(rowRecoveryBridge); ok {
		var supported bool
		supported, missing, scanErr = bb.reconcileMessageRows(rowBridge, pending, started, schedule)
		if supported || scanErr != nil {
			if scanErr == nil && missing == 0 {
				bridge.BlueBubblesRecoveryComplete(started)
			}
			return scanErr
		}
	}
	since := bridge.BlueBubblesRecoverySince().Add(-24 * time.Hour)
	chats, err := bb.GetChatsWithMessagesAfter(since)
	if err != nil {
		scanErr = err
		return err
	}
	for _, chat := range chats {
		if bb.requestContext().Err() != nil {
			scanErr = bb.requestContext().Err()
			return scanErr
		}
		if !bridge.BlueBubblesHasPortal(chat.ChatGUID) {
			missing++
			scanErr = errors.New("active native chat has no Beeper room yet")
			continue
		}
		after := since.UnixMilli()
		query := MessageQueryRequest{ChatGUID: chat.ChatGUID, Limit: 1000, After: &after, Sort: MessageQuerySortAsc, With: []MessageQueryWith{MessageQueryWith(MessageQueryWithChatParticipants), MessageQueryWith(MessageQueryWithAttachment), MessageQueryWith(MessageQueryWithHandle), MessageQueryWith(MessageQueryWithAttributeBody), MessageQueryWith(MessageQueryWithMessageSummary), MessageQueryWith(MessageQueryWithPayloadData)}}
		messages, err := bb.queryChatMessages(query, nil, true)
		if err != nil {
			scanErr = err
			continue
		}
		for _, raw := range messages {
			if !recoverableMessage(raw) {
				continue
			}
			key := chat.ChatGUID + "/" + raw.GUID
			if bridge.BlueBubblesHasMessage(chat.ChatGUID, raw.GUID) {
				delete(pending, key)
				continue
			}
			missing++
			if when, queued := pending[key]; queued && time.Since(when) < 2*time.Minute {
				continue
			}
			if len(raw.Chats) == 0 {
				raw.Chats = []Chat{{GUID: chat.ChatGUID}}
			}
			msg, err := bb.convertBBMessageToiMessage(raw)
			if err != nil {
				scanErr = fmt.Errorf("message conversion failed: %w", err)
				continue
			}
			select {
			case bb.messageChan <- msg:
				pending[key] = time.Now()
			case <-bb.requestContext().Done():
				scanErr = bb.requestContext().Err()
				return scanErr
			}
		}
	}
	if scanErr == nil && missing == 0 {
		bridge.BlueBubblesRecoveryComplete(started)
	}
	return scanErr
}
