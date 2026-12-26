package engine

import (
	"context"
	"errors"
	"slices"

	"github.com/meow-club/clowder-ai-air/internal/store"
)

// PeerInboxItem contains only the DM body and the routing fields needed for a reply.
type PeerInboxItem struct {
	ID          string `json:"id"`
	FromAgentID string `json:"fromAgentId"`
	FromTopicID string `json:"fromTopicId,omitempty"`
	Content     string `json:"content"`
}

type PeerInboxResult struct {
	Pending      []PeerInboxItem `json:"pending,omitempty"`
	Acknowledged int             `json:"acknowledged,omitempty"`
}

// PeerInbox lets a running CLI check for failed live deliveries at a safe boundary.
// Reading never consumes work. Only explicit acknowledgements retire follow-up turns.
// Queue access and dequeue share e.mu; never hold it over SQLite or response writes.
func (e *Engine) PeerInbox(ctx context.Context, topicID, agentID, turnID string, ack []string) (PeerInboxResult, error) {
	var result PeerInboxResult
	wanted := make(map[string]bool, len(ack))
	for _, id := range ack {
		wanted[id] = true
	}
	e.mu.Lock()
	s := e.slots[slotKey{topicID: topicID, agentID: agentID}]
	if turnID == "" || s == nil || !s.busy || s.activeSeg == nil || s.activeSeg.initialMessageID != turnID || s.handle == nil || s.cancelReason != "" {
		e.mu.Unlock()
		return result, errors.New("peer inbox requires the current active turn")
	}
	queuedDM := func(q queuedTask) bool {
		m := q.trigger
		return q.replyChannel == store.ChannelDM && m.Channel == store.ChannelDM && m.TopicID == topicID &&
			m.RecipientAgentID == agentID && m.PeerDirection != store.PeerDirOut && m.ID != "" && m.SenderType == store.SenderAgent
	}
	for _, q := range s.queue {
		if !queuedDM(q) {
			continue
		}
		m := q.trigger
		if len(ack) == 0 {
			result.Pending = append(result.Pending, PeerInboxItem{ID: m.ID, FromAgentID: m.AgentID, FromTopicID: m.PeerTopicID, Content: m.Content})
		} else if wanted[m.ID] {
			result.Acknowledged++
		}
	}
	if result.Acknowledged != len(wanted) {
		e.mu.Unlock()
		return PeerInboxResult{}, errors.New("DM no longer pending in this turn; check peer inbox again")
	}
	if len(ack) > 0 {
		s.queue = slices.DeleteFunc(s.queue, func(q queuedTask) bool { return queuedDM(q) && wanted[q.trigger.ID] })
	}
	e.mu.Unlock()
	if len(ack) > 0 {
		// As with native Steer, the seen marker is a best-effort history optimization.
		_ = e.store.MarkMessagesSeen(context.WithoutCancel(ctx), topicID, agentID, ack)
	}
	return result, nil
}
