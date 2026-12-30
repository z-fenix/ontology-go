package action

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// partlyListedStore returns its jobs together with an error, as when one of the organizations cannot be read.
type partlyListedStore struct{ *memActionJobStore }

func (s partlyListedStore) ListClaimableJobs(ctx context.Context, limit int) ([]actionJobStored, error) {
	jobs, _ := s.memActionJobStore.ListClaimableJobs(ctx, limit)
	return jobs, errors.New("organization unreadable: connection reset")
}

func TestActionJobWorkerRunsListedJobsDespiteUnreadableOrganization(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := partlyListedStore{newMemActionJobStore()}
		job, err := store.CreateJob(t.Context(), actionJobStored{
			Job:     ActionJob{OrgID: "acme", Ontology: "kinetic_unit", ActionType: "absent", Mode: ActionJobModeChunked, Status: ActionJobStatusQueued},
			Payload: actionJobPayload{Items: []map[string]any{{"order": "ORD-1"}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		w := NewActionJobWorker(&Engine{Ontologies: fakeOnt{compileKineticTestOntology(t, "http://127.0.0.1")}}, store)
		ctx, cancel := context.WithCancel(t.Context())
		go w.Run(ctx)
		time.Sleep(2 * w.Interval)
		cancel()
		synctest.Wait()
		// The action type does not exist, so the job fails; what matters is that it no longer waits.
		if done, _ := store.GetJob(t.Context(), "", job.ID); done.Job.Status != ActionJobStatusFailed || done.Job.ProcessedItems != 1 {
			t.Fatalf("job = %+v, want it processed", done.Job)
		}
	})
}

func TestActionJobKeepsOntologyVersionOfItsCreation(t *testing.T) {
	ont := compileKineticTestOntology(t, "http://127.0.0.1")
	ont.Version = 7
	store := newMemActionJobStore()
	h := &Handler{Engine: &Engine{Ontologies: fakeOnt{ont}}, Ontology: ont.APIName, JobStore: store,
		Identity: func(*http.Request) (Actor, error) { return Actor{ID: "alice", Kind: ActorUser}, nil }}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/ontologies/"+ont.APIName+"/actions/closeOneOrder/jobs",
		strings.NewReader(`{"items": [{"order": "ORD-1", "newStatus": "CLOSED"}]}`))
	rec := httptest.NewRecorder()
	h.Routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	jobs, _ := store.ListClaimableJobs(t.Context(), 10)
	if len(jobs) != 1 || jobs[0].Payload.OntologyVersion == nil || *jobs[0].Payload.OntologyVersion != 7 {
		t.Fatalf("jobs = %+v, want one that keeps to version 7", jobs)
	}
}

func TestActionJobErrorsCSVRoundTrip(t *testing.T) {
	want := []jobErrorRow{{Index: 3, ObjectRef: "a,b", Code: "X", Message: "says \"no\"\nin two lines"}, {Index: 12, Code: "Y"}}
	got, err := parseActionJobErrorsCSV(formatActionJobErrorsCSV(want))
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("got %+v, %v; want %+v", got, err, want)
	}
	if got, err := parseActionJobErrorsCSV(""); err != nil || got != nil {
		t.Fatalf("no errors: got %+v, %v", got, err)
	}
	if _, err := parseActionJobErrorsCSV("item_index,object_ref,error_code,message\nx,a,b,c\n"); err == nil {
		t.Fatal("a broken index is accepted")
	}
}
