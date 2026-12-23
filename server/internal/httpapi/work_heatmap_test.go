package httpapi

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/teamva-ai/teamva/server/internal/domain"
)

func TestWorkRecordHeatmapEndpoint(t *testing.T) {
	f := newWorkRequestPresenceFixture(t)

	now := time.Now().UTC()
	today := now.Format(time.RFC3339Nano)
	yesterday := now.AddDate(0, 0, -1).Format(time.RFC3339Nano)

	if err := f.repo.AppendWorkRecord(t.Context(), f.userID, domain.WorkRecord{
		ID: "http-hm-1", Kind: "operation", Action: "issue.create", ActorType: "user", ActorID: f.userID,
		ObjectType: "issue", ObjectID: "iss-1", ProjectID: f.project.ID, Outcome: "succeeded",
		OccurredAt: today,
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.repo.AppendWorkRecord(t.Context(), f.userID, domain.WorkRecord{
		ID: "http-hm-2", Kind: "operation", Action: "issue.update", ActorType: "user", ActorID: f.userID,
		ObjectType: "issue", ObjectID: "iss-2", ProjectID: f.project.ID, Outcome: "succeeded",
		OccurredAt: yesterday,
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.repo.AppendWorkRecord(t.Context(), f.userID, domain.WorkRecord{
		ID: "http-hm-change", Kind: "change", Action: "issue.updated", ActorType: "user", ActorID: f.userID,
		ObjectType: "issue", ObjectID: "iss-1", ProjectID: f.project.ID, Outcome: "succeeded",
		OccurredAt: today,
	}); err != nil {
		t.Fatal(err)
	}

	// Default query (exclude changes), filtered by project_id.
	path := fmt.Sprintf("/v1/work-records/heatmap?days=30&tz_offset=0&project_id=%s", f.project.ID)
	hm := decodeData[domain.WorkHeatmap](t, f.request(t, http.MethodGet, path, nil, http.StatusOK).testResponse)
	if hm.ActiveDays < 2 || hm.CurrentStreak < 2 {
		t.Fatalf("expected at least 2 active days and streak >= 2, got %+v", hm)
	}
	baseTotal := hm.Total

	// Including changes must count the additional change record.
	hmInc := decodeData[domain.WorkHeatmap](t, f.request(t, http.MethodGet, path+"&include_changes=true", nil, http.StatusOK).testResponse)
	if hmInc.Total <= baseTotal {
		t.Fatalf("expected include_changes=true to increase total (%d -> %d)", baseTotal, hmInc.Total)
	}

	// Filtering by an unknown project returns an empty non-nil days slice.
	hmEmpty := decodeData[domain.WorkHeatmap](t, f.request(t, http.MethodGet, "/v1/work-records/heatmap?project_id=nonexistent-project", nil, http.StatusOK).testResponse)
	if hmEmpty.Total != 0 || hmEmpty.ActiveDays != 0 || hmEmpty.CurrentStreak != 0 || hmEmpty.Days == nil || len(hmEmpty.Days) != 0 {
		t.Fatalf("expected empty heatmap for nonexistent project, got %+v", hmEmpty)
	}

	// Invalid query parameters return 400.
	f.request(t, http.MethodGet, "/v1/work-records/heatmap?days=not-a-number", nil, http.StatusBadRequest)
	f.request(t, http.MethodGet, "/v1/work-records/heatmap?tz_offset=abc", nil, http.StatusBadRequest)
}
