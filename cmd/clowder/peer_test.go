package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/meow-club/clowder-ai-air/internal/engine"
	"github.com/meow-club/clowder-ai-air/internal/runtime"
	"github.com/meow-club/clowder-ai-air/internal/server"
	"github.com/meow-club/clowder-ai-air/internal/store"
)

func startPeerCLI(t *testing.T, handler func(context.Context, runtime.RunRequest, func(runtime.Event))) (*engine.Engine, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "peer-cli.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })

	ctx := context.Background()
	for _, a := range []store.Agent{
		{ID: "claude", Name: "Claude", DisplayName: "Claude", Adapter: "mock", Available: true},
		{ID: "codex", Name: "Codex", DisplayName: "Codex", Adapter: "mock", Available: true},
	} {
		if _, err := st.CreateAgent(ctx, a); err != nil {
			t.Fatal(err)
		}
	}

	reg := runtime.NewDefaultRegistry()
	reg.Register("mock", &runtime.MockRunner{Handler: handler})
	eng := engine.New(st, reg)
	srv := server.New(st, eng, reg)
	t.Cleanup(func() { srv.Close() })
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { eng.CancelAll(); eng.Wait() })
	eng.SetCLIEnv(ts.URL, "clowder", "")
	t.Setenv("CLOWDER_API_URL", ts.URL)
	return eng, st
}

func TestPeerCLIListPeekSend(t *testing.T) {
	eng, st := startPeerCLI(t, func(_ context.Context, _ runtime.RunRequest, emit func(runtime.Event)) {
		emit(runtime.Event{Kind: runtime.EventTextDelta, Text: "收到，已处理"})
	})
	ctx := t.Context()

	proj, _ := st.EnsureProject(ctx, "clowder-ai", t.TempDir())
	topicA, _ := st.CreateTopic(ctx, store.Topic{Title: "话题A"}, []string{proj.ID})
	topicB, _ := st.CreateTopic(ctx, store.Topic{Title: "话题B"}, []string{proj.ID})
	_, _ = st.CreateMessage(ctx, store.Message{TopicID: topicB.ID, SenderType: store.SenderUser, Content: "请帮忙检查登录模块"})

	t.Setenv("CLOWDER_TOPIC_ID", topicA.ID)
	t.Setenv("CLOWDER_AGENT_ID", "claude")

	// 1. peer list (human-readable + JSON)
	var listOut bytes.Buffer
	if err := runPeerCLI([]string{"list", "--same-project"}, "", nil, &listOut); err != nil {
		t.Fatalf("peer list failed: %v", err)
	}
	if !strings.Contains(listOut.String(), topicB.ID) || !strings.Contains(listOut.String(), "话题B") {
		t.Fatalf("unexpected peer list output:\n%s", listOut.String())
	}

	var listJSON bytes.Buffer
	if err := runPeerCLI([]string{"list", "--json"}, "", nil, &listJSON); err != nil {
		t.Fatalf("peer list --json failed: %v", err)
	}
	var parsedList struct {
		Topics []engine.PeerTopicSummary `json:"topics"`
	}
	if err := json.Unmarshal(listJSON.Bytes(), &parsedList); err != nil || len(parsedList.Topics) != 1 {
		t.Fatalf("unexpected peer list json: %s (err=%v)", listJSON.String(), err)
	}

	// 2. peer peek (flag placed after positional topicId)
	var peekOut bytes.Buffer
	if err := runPeerCLI([]string{"peek", topicB.ID, "--limit", "5"}, "", nil, &peekOut); err != nil {
		t.Fatalf("peer peek failed: %v", err)
	}
	if !strings.Contains(peekOut.String(), "话题B") || !strings.Contains(peekOut.String(), "登录模块") {
		t.Fatalf("unexpected peer peek output:\n%s", peekOut.String())
	}

	// 3. peer send cross-topic (flag placed after <toAgent>)
	var sendOut bytes.Buffer
	if err := runPeerCLI([]string{"send", "codex", "--topic", topicB.ID, "跨话题同步一下接口"}, "", nil, &sendOut); err != nil {
		t.Fatalf("peer send cross-topic failed: %v", err)
	}
	if !strings.Contains(sendOut.String(), topicB.ID) || !strings.Contains(sendOut.String(), "@codex") {
		t.Fatalf("unexpected peer send output:\n%s", sendOut.String())
	}
	eng.Wait()

	msgsA, _ := st.ListMessages(ctx, topicA.ID, 0)
	if len(msgsA) != 2 || msgsA[0].PeerTopicID != topicB.ID || msgsA[1].PeerDirection != store.PeerDirIn {
		t.Fatalf("expected outbound + mirrored inbound DM in Topic A, got %+v", msgsA)
	}

	// 4. Error handling for unknown topic / empty message
	var errOut bytes.Buffer
	if err := runPeerCLI([]string{"peek", "nonexistent-id"}, "", nil, &errOut); err == nil {
		t.Fatal("expected peer peek on missing topic to fail")
	}
	if err := runPeerCLI([]string{"send", "codex", "   "}, "", strings.NewReader(""), &errOut); err == nil {
		t.Fatal("expected peer send with blank message to fail")
	}
}

func TestPeerPeekOutputsSilentDurationHintOnlyWhenPastThreshold(t *testing.T) {
	now := time.Now().UTC()
	silentAt := now.Add(-5 * time.Minute)
	recentAt := now.Add(-30 * time.Second)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/peers/topics/topic-silent":
			_ = json.NewEncoder(w).Encode(engine.TopicPeek{
				TopicID: "topic-silent",
				Title:   "长任务排查",
				Status:  store.TopicWorking,
				ActiveAgents: []engine.ActiveAgentSnapshot{
					{
						AgentID:     "pi",
						DisplayName: "派派",
						Channel:     store.ChannelPublic,
						Activity:    "调用 bash: node verify.js",
						StartedAt:   now.Add(-6 * time.Minute),
						LastEventAt: &silentAt,
					},
					{
						AgentID:     "codex",
						DisplayName: "砚砚",
						Channel:     store.ChannelPublic,
						Activity:    "调用 shell: go test",
						StartedAt:   now.Add(-4 * time.Minute),
						LastEventAt: &recentAt,
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	t.Setenv("CLOWDER_API_URL", ts.URL)

	var out bytes.Buffer
	if err := runPeerCLI([]string{"peek", "topic-silent"}, "", nil, &out); err != nil {
		t.Fatalf("peer peek failed: %v", err)
	}
	text := out.String()
	if !strings.Contains(text, "派派 (pi)：调用 bash: node verify.js · 已 5m 无新输出") {
		t.Fatalf("expected silent hint for silent agent, got:\n%s", text)
	}
	if strings.Contains(text, "砚砚 (codex)：调用 shell: go test · 已 ") {
		t.Fatalf("expected NO silent hint for recently active agent, got:\n%s", text)
	}

	var jsonOut bytes.Buffer
	if err := runPeerCLI([]string{"peek", "topic-silent", "--json"}, "", nil, &jsonOut); err != nil {
		t.Fatalf("peer peek --json failed: %v", err)
	}
	var parsed engine.TopicPeek
	if err := json.Unmarshal(jsonOut.Bytes(), &parsed); err != nil {
		t.Fatalf("decode peek json: %v", err)
	}
	if len(parsed.ActiveAgents) != 2 || parsed.ActiveAgents[0].LastEventAt == nil {
		t.Fatalf("expected lastEventAt in peek json, got %+v", parsed.ActiveAgents)
	}
}

func TestPeerSendCLIDoubleDashPreservesDashMessage(t *testing.T) {
	var gotContents []string
	var gotTo []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ToAgentID string `json:"toAgentId"`
			Content   string `json:"content"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode dm body: %v", err)
		}
		gotTo = append(gotTo, body.ToAgentID)
		gotContents = append(gotContents, body.Content)
		w.Header().Set("Content-Type", "application/json")
		delivery := map[string]string{"- 进展 1": "queued", "--help": "steered", "hello": "woken"}[body.Content]
		_ = json.NewEncoder(w).Encode(map[string]string{"delivered": delivery, "toAgentId": body.ToAgentID})
	}))
	defer ts.Close()

	t.Setenv("CLOWDER_API_URL", ts.URL)
	t.Setenv("CLOWDER_TOPIC_ID", "topic-1")
	t.Setenv("CLOWDER_AGENT_ID", "claude")

	for _, tc := range []struct {
		state string
		args  []string
	}{
		{"queued", []string{"send", "codex", "--", "- 进展 1"}},
		{"steered", []string{"send", "--topic", "topic-2", "--", "codex", "--help"}},
		{"woken", []string{"send", "codex", "hello"}},
	} {
		state, args := tc.state, tc.args
		var out bytes.Buffer
		if err := runPeerCLI(args, "", nil, &out); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), state) {
			t.Errorf("missing %s in %s", state, out.String())
		}
	}
	if len(gotContents) != 3 || gotTo[0] != "codex" || gotContents[0] != "- 进展 1" || gotTo[1] != "codex" || gotContents[1] != "--help" {
		t.Fatalf("unexpected peer send payloads: to=%v contents=%v", gotTo, gotContents)
	}
}

func TestPeerInboxCLIActiveTurn(t *testing.T) {
	ready, release := make(chan string, 1), make(chan struct{})
	eng, st := startPeerCLI(t, func(ctx context.Context, req runtime.RunRequest, emit func(runtime.Event)) {
		ready <- req.Env["CLOWDER_MESSAGE_ID"]
		select {
		case <-ctx.Done():
			return
		case <-release:
		}
		emit(runtime.Event{Kind: runtime.EventTextDelta, Text: "done"})
	})
	topic, err := st.CreateTopic(t.Context(), store.Topic{Title: "inbox"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.PostUserMessage(t.Context(), engine.PostInput{TopicID: topic.ID, Content: "@codex start"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLOWDER_TOPIC_ID", topic.ID)
	t.Setenv("CLOWDER_AGENT_ID", "codex")
	select {
	case turn := <-ready:
		t.Setenv("CLOWDER_MESSAGE_ID", turn)
	case <-time.After(5 * time.Second):
		t.Fatal("turn not started")
	}
	dm, err := eng.SendPeerDM(t.Context(), engine.PeerDMInput{TopicID: topic.ID, FromAgentID: "claude", ToAgentID: "codex", Content: "pause rollout"})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := runPeerCLI([]string{"inbox"}, "", nil, &out); err != nil || !strings.Contains(out.String(), dm.Message.ID) || !strings.Contains(out.String(), "pause rollout") {
		t.Fatalf("%v: %s", err, out.String())
	}
	out.Reset()
	if err := runPeerCLI([]string{"inbox", "--ack", dm.Message.ID}, "", nil, &out); err != nil || !strings.Contains(out.String(), "acknowledged") {
		t.Fatalf("%v: %s", err, out.String())
	}
	for _, id := range []string{"", dm.Message.ID} {
		if err := runPeerCLI([]string{"inbox", "--ack", id}, "", nil, &out); err == nil {
			t.Fatal("blank or stale acknowledgement accepted")
		}
	}
	close(release)
	eng.Wait()
	if len(ready) != 0 {
		t.Fatal("acknowledged DM started another turn")
	}
}
