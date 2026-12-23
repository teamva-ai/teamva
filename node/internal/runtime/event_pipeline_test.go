package runtime

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/teamva-ai/teamva/node/internal/localstore"
	adapter "github.com/teamva-ai/teamva/node/provider"
	nodeprotocol "github.com/teamva-ai/teamva/protocol/node"
	_ "modernc.org/sqlite"
)

type pipelineAdapter struct {
	fakeAdapter
	emit    []adapter.Event
	failure error
}

func (a *pipelineAdapter) Start(ctx context.Context, _ adapter.RunRequest, sink adapter.Sink) (adapter.NativeSession, error) {
	a.sink = sink
	for _, e := range a.emit {
		if err := sink(ctx, e); err != nil {
			return adapter.NativeSession{}, err
		}
	}
	return adapter.NativeSession{ID: "session"}, a.failure
}

func TestEventPipelineSessionPersistenceExitSettlesAndRejectsLateOutput(t *testing.T) {
	path := filepath.Join(t.TempDir(), "runtime.db")
	store, err := localstore.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	installRuntimeSessionFailureTrigger(t, path, "native_sessions")
	a := &pipelineAdapter{emit: []adapter.Event{{Type: "context.compaction", Payload: map[string]any{"id": "compact", "status": "running"}}}}
	engine := New("cmp", store, nil, t.TempDir(), nil)
	defer engine.Close()
	engine.RegisterTestAdapter("fake", a)
	payload, _ := json.Marshal(nodeprotocol.StartRunPayload{RunID: "run", ProjectID: "project", IssueAgentInstanceID: "instance", IssueAgentGenerationID: "generation", Provider: "fake", LeaseEpoch: 1, Prompt: "work", DisableTools: true})
	now := time.Now().UTC()
	_, _, err = engine.Handle(t.Context(), nodeprotocol.CommandEnvelope{ProtocolVersion: nodeprotocol.Version, MessageID: "command", Name: "run.start", ComputerID: "cmp", SentAt: now, ExpiresAt: now.Add(time.Minute), Payload: payload})
	if err == nil {
		t.Fatal("expected native session persistence failure")
	}
	if err := a.sink(t.Context(), adapter.Event{Type: "output.delta", Payload: map[string]any{"text": "must not survive terminal"}}); err != nil {
		t.Fatal(err)
	}
	events, err := store.UnackedEvents(t.Context(), 10)
	if err != nil || len(events) != 3 || events[1].Type != "context.compaction" || events[1].Payload["status"] != "failed" || events[2].Type != "run.finished" {
		t.Fatalf("post-provider failure left a dangling activity or late output: %+v err=%v", events, err)
	}
}

func TestEventPipelineRetainsSafeFailureAndSettlesCompactionBeforeTerminal(t *testing.T) {
	for _, terminal := range []string{"failed", "cancelled", "completed", "transport", "compaction-failed-run-completed"} {
		t.Run(terminal, func(t *testing.T) {
			store, err := localstore.Open(t.Context(), filepath.Join(t.TempDir(), "runtime.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			a := &pipelineAdapter{emit: []adapter.Event{
				{Type: "context.compaction", Payload: map[string]any{"id": "compact", "status": "running"}},
				{Type: "run.error", Payload: map[string]any{"willRetry": true, "error": map[string]any{"message": "Gateway 503 retrying; API_KEY=fixture-only-retry"}}},
				{Type: "output.delta", Payload: map[string]any{"text": "after retry"}},
			}}
			if terminal == "transport" {
				a.failure = errors.New("Gateway stream disconnected; Authorization: Bearer fixture-only-transport")
			} else {
				status := terminal
				if terminal == "compaction-failed-run-completed" {
					a.emit = append(a.emit, adapter.Event{Type: "context.compaction", Payload: map[string]any{"id": "compact", "status": "failed", "message": "Compaction gateway rejected summary"}})
					status = "completed"
				}
				a.emit = append(a.emit, adapter.Event{Type: "run.finished", Payload: map[string]any{"status": status, "error": map[string]any{"data": map[string]any{"message": "Gateway detail preserved; password=fixture-only-password"}}}})
			}
			engine := New("cmp-pipeline", store, nil, t.TempDir(), nil)
			defer engine.Close()
			engine.RegisterTestAdapter("fake", a)
			payload, _ := json.Marshal(nodeprotocol.StartRunPayload{RunID: "run", ProjectID: "project", IssueAgentInstanceID: "instance", IssueAgentGenerationID: "generation", Provider: "fake", LeaseEpoch: 1, Prompt: "work", DisableTools: true})
			now := time.Now().UTC()
			record, _, _ := engine.Handle(t.Context(), nodeprotocol.CommandEnvelope{ProtocolVersion: nodeprotocol.Version, MessageID: "command", Name: "run.start", ComputerID: "cmp-pipeline", SentAt: now, ExpiresAt: now.Add(time.Minute), Payload: payload})
			events, err := store.UnackedEvents(t.Context(), 20)
			if err != nil {
				t.Fatal(err)
			}
			encoded, _ := json.Marshal(events)
			if strings.Contains(string(encoded)+string(record.Result), "fixture-only-") {
				t.Fatal("raw diagnostic credential entered durable storage")
			}
			t.Logf("pre-persistence: diagnostic credential canaries injected (not logged); durable events: %s; command result: %s", encoded, record.Result)
			if len(events) != 5 || events[1].Type != "provider.event" || events[2].Type != "output.delta" {
				t.Fatalf("retry ended the run or terminal cleanup missing: %+v", events)
			}
			want := "failed"
			if terminal == "cancelled" || terminal == "completed" {
				want = "cancelled"
			}
			if events[3].Type != "context.compaction" || events[3].Payload["status"] != want {
				t.Fatalf("unfinished compaction not settled before terminal: %+v", events)
			}
			message, _ := events[4].Payload["message"].(string)
			if !strings.Contains(message, "Gateway") {
				t.Fatalf("terminal lost provider/transport failure detail: %+v", events[4])
			}
		})
	}
}

type outboxFullCompactionAdapter struct {
	fakeAdapter
	onAfterCompaction func()
}

func (a *outboxFullCompactionAdapter) Start(ctx context.Context, _ adapter.RunRequest, sink adapter.Sink) (adapter.NativeSession, error) {
	if err := sink(ctx, adapter.Event{Type: "context.compaction", Payload: map[string]any{"id": "compact-1", "status": "running"}}); err != nil {
		return adapter.NativeSession{}, err
	}
	if a.onAfterCompaction != nil {
		a.onAfterCompaction()
	}
	if err := sink(ctx, adapter.Event{Type: "run.finished", Payload: map[string]any{"status": "succeeded"}}); err != nil {
		return adapter.NativeSession{}, err
	}
	return adapter.NativeSession{ID: "session-priority"}, nil
}

func TestEventPipelinePersistsTerminalViaPrioritySlotWhenCompactionSettleHitsOutboxFull(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "runtime.db")
	store, err := localstore.Open(t.Context(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	filler, err := store.AppendEvent(t.Context(), "other-run", 1, adapter.Event{
		Type: "output.delta", Payload: map[string]any{"text": "filler"},
	})
	if err != nil {
		t.Fatal(err)
	}

	a := &outboxFullCompactionAdapter{
		onAfterCompaction: func() {
			// Push unacked_bytes to the 256 MiB soft limit via event_log's trigger so
			// non-terminal compaction settlement hits ErrEventOutboxFull while priority
			// terminal events remain admissible.
			rawDB, openErr := sql.Open("sqlite", dbPath+"?_pragma=busy_timeout(5000)")
			if openErr != nil {
				t.Fatal(openErr)
			}
			defer rawDB.Close()
			if _, execErr := rawDB.Exec(`UPDATE event_log SET wire_bytes = ? WHERE id = ?`, int64(256<<20), filler.ID); execErr != nil {
				t.Fatal(execErr)
			}
		},
	}

	engine := New("cmp-outbox-full", store, nil, t.TempDir(), nil)
	defer engine.Close()
	engine.RegisterTestAdapter("fake", a)
	payload, _ := json.Marshal(nodeprotocol.StartRunPayload{
		RunID: "run-priority-terminal", ProjectID: "project",
		IssueAgentInstanceID: "instance", IssueAgentGenerationID: "generation",
		Provider: "fake", LeaseEpoch: 1, Prompt: "work", DisableTools: true,
	})
	now := time.Now().UTC()
	_, _, err = engine.Handle(t.Context(), nodeprotocol.CommandEnvelope{
		ProtocolVersion: nodeprotocol.Version, MessageID: "cmd-priority", Name: "run.start",
		ComputerID: "cmp-outbox-full", SentAt: now, ExpiresAt: now.Add(time.Minute), Payload: payload,
	})
	if err != nil {
		t.Fatalf("expected run.start to succeed using priority terminal slot, got %v", err)
	}
	events, err := store.UnackedEvents(t.Context(), 10)
	if err != nil {
		t.Fatal(err)
	}
	var sawTerminal bool
	for _, ev := range events {
		if ev.RunID == "run-priority-terminal" && ev.Type == "run.finished" {
			sawTerminal = true
		}
	}
	if !sawTerminal {
		t.Fatalf("expected durable run.finished persisted via priority reserve, got %+v", events)
	}
}

func TestManagerWriteProviderConfigPrunesUnboundSkillsIncludingZeroSkills(t *testing.T) {
	base := t.TempDir()
	runtimeRoot := filepath.Join(base, "agent-runtime")
	skillsInstallRoot := filepath.Join(base, "skills")
	for _, slug := range []string{"skill-a", "skill-b"} {
		dir := filepath.Join(skillsInstallRoot, slug)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("# "+slug+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	mgr := &Manager{rootDir: runtimeRoot}
	cfgDir := filepath.Join(runtimeRoot, "inst-1")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// Bind both skills
	if err := mgr.writeProviderConfig(cfgDir, InstanceConfig{
		Skills: []nodeprotocol.SkillPayload{{Slug: "skill-a"}, {Slug: "skill-b"}},
	}); err != nil {
		t.Fatal(err)
	}
	// Unbind skill-b -> only skill-a remains
	if err := mgr.writeProviderConfig(cfgDir, InstanceConfig{
		Skills: []nodeprotocol.SkillPayload{{Slug: "skill-a"}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(cfgDir, "skills", "skill-b")); !os.IsNotExist(err) {
		t.Fatal("stale skill-b directory remained after partial unbind")
	}
	if _, err := os.Stat(filepath.Join(cfgDir, "skills", "skill-a", "SKILL.md")); err != nil {
		t.Fatalf("bound skill-a missing: %v", err)
	}

	// Unbind all skills (len == 0) -> zero stale skill directories remain
	if err := mgr.writeProviderConfig(cfgDir, InstanceConfig{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(cfgDir, "skills", "skill-a")); !os.IsNotExist(err) {
		t.Fatal("stale skill-a directory remained when len(config.Skills) == 0")
	}
}
