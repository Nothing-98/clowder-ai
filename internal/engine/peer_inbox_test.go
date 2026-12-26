package engine

import (
	"context"
	"testing"
	"time"

	"github.com/meow-club/clowder-ai-air/internal/runtime"
	"github.com/meow-club/clowder-ai-air/internal/store"
)

func TestPeerInboxDuringNonSteerableTurn(t *testing.T) {
	t.Parallel()
	started, release := make(chan string, 1), make(chan struct{})
	calls := 0
	e, st := setupTestEngine(t, func(ctx context.Context, req runtime.RunRequest, emit func(runtime.Event)) {
		calls++
		if calls == 1 {
			started <- req.Env["CLOWDER_MESSAGE_ID"]
			select {
			case <-release:
			case <-ctx.Done():
				return
			}
		}
		emit(runtime.Event{Kind: runtime.EventTextDelta, Text: "ok"})
	})
	e.SetCLIEnv("http://localhost", "clowder", "")
	tp := mustTopicTitle(t, st, "inbox")
	other := mustTopicTitle(t, st, "origin")
	mustPost(t, e, tp.ID, "@codex work")
	var turn string
	select {
	case turn = <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("turn not started")
	}
	send := func(origin, content string) string {
		t.Helper()
		res, err := e.SendPeerDM(t.Context(), PeerDMInput{TopicID: tp.ID, FromTopicID: origin, FromAgentID: "claude", ToAgentID: "codex", Content: content})
		if err != nil || res.Delivered != "queued" {
			t.Fatalf("DM fallback: %+v %v", res, err)
		}
		return res.Message.ID
	}
	a := send(tp.ID, "change plan")
	b := send(other.ID, "check assumption")
	read := func(acks ...string) PeerInboxResult {
		t.Helper()
		got, err := e.PeerInbox(t.Context(), tp.ID, "codex", turn, acks)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	for _, tc := range []struct{ topic, agent, turn string }{
		{other.ID, "codex", turn}, {tp.ID, "claude", turn}, {tp.ID, "codex", "stale"}, {tp.ID, "codex", ""},
	} {
		if _, err := e.PeerInbox(t.Context(), tc.topic, tc.agent, tc.turn, []string{a}); err == nil {
			t.Fatal("foreign or stale turn accepted")
		}
	}
	for range 2 {
		got := read()
		if len(got.Pending) != 2 || got.Pending[0].ID != a || got.Pending[1].ID != b || got.Pending[1].FromTopicID != other.ID || got.Pending[0].Content != "change plan" {
			t.Fatalf("unexpected inbox: %+v", got)
		}
	}
	if _, err := e.PeerInbox(t.Context(), tp.ID, "codex", turn, []string{a, "stale"}); err == nil {
		t.Fatal("accepted mixed invalid batch")
	}
	if len(read().Pending) != 2 {
		t.Fatal("partially consumed a stale batch")
	}
	if got := read(a); got.Acknowledged != 1 || len(got.Pending) != 0 {
		t.Fatalf("unexpected ack: %+v", got)
	}
	if got := read(); len(got.Pending) != 1 || got.Pending[0].ID != b {
		t.Fatalf("wrong survivor: %+v", got)
	}
	seen, err := st.ListSeenMessageIDs(t.Context(), tp.ID, "codex")
	if err != nil || !seen[a] || seen[b] {
		t.Fatalf("unexpected seen ids %v %v", seen, err)
	}
	close(release)
	e.Wait()
	if calls != 2 {
		t.Fatalf("want original turn + only unacknowledged DM, got %d", calls)
	}
	if _, err := e.PeerInbox(t.Context(), tp.ID, "codex", turn, nil); err == nil {
		t.Fatal("finished turn still usable")
	}
	count := 0
	for _, m := range mustMessages(t, st, tp.ID) {
		if m.Channel == store.ChannelDM && m.AgentID == "codex" {
			count++
			if m.TriggerMessageID != b {
				t.Fatalf("replayed handled DM: %+v", m)
			}
		}
	}
	if count != 1 {
		t.Fatalf("unexpected DM responses: %d", count)
	}
}
