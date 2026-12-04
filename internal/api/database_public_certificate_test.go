package api

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hakopod/hakopod/internal/database"
	"github.com/hakopod/hakopod/internal/store"
)

type publicCertificateWorkerRuntime struct {
	*publicEndpointWorkerRuntime
	certificateErr error
	calls          []bool
	certificates   []string
}

func (r *publicCertificateWorkerRuntime) ReconcileDatabasePublicEndpointCertificate(_ context.Context, _ database.Resource, endpoint database.PublicEndpoint, present bool, before func() error) error {
	if err := before(); err != nil {
		return err
	}
	r.calls = append(r.calls, present)
	r.certificates = append(r.certificates, endpoint.Spec.Certificate)
	return r.certificateErr
}

func publicCertificateWorkerFixture(t *testing.T) (*Server, store.Principal, string, *publicEndpointWorkerRuntime) {
	t.Helper()
	s, _, owner, d := databasePublicEndpointAPIFixture(t, "postgresql")
	ctx := context.Background()
	d.Observation = database.Observation{Status: "ready", Revision: d.Revision, ObservedAt: time.Now().UTC(), TopologyFingerprint: "synthetic-reviewed-topology", Endpoints: []database.Endpoint{{Purpose: "read_write", Port: 5432}}, TLS: &database.TLSObservation{Verified: true, PlaintextRejected: true, Fingerprint: "synthetic-reviewed-leaf"}}
	if err := s.ObserveDatabase(ctx, d.ID, d.Revision, d.Observation); err != nil {
		t.Fatal(err)
	}
	endpoint := database.PublicEndpoint{ID: store.NewID(), DatabaseID: d.ID, Revision: 1, Spec: database.PublicEndpointSpec{Purpose: "read_write", SourceCIDRs: []string{"192.0.2.0/24"}, MaxConnections: 8, Certificate: database.PublicEndpointCertificatePublic}, Allocation: database.PublicEndpointAllocation{ID: "allocation", Host: "database.example.test", Address: "192.0.2.10", Port: 15432}, Status: "pending"}
	review, err := database.PlanPublicEndpoint(d, endpoint.Spec, endpoint.Allocation, endpoint.ID, 0, time.Now())
	if err != nil || len(review.BlockedReasons) != 0 || review.Route == nil || review.Route.Certificate != database.PublicEndpointCertificatePublic || review.Route.BackendService != "database-public-tls-rw" {
		t.Fatal("invalid public certificate review", review.Route, review.BlockedReasons, err)
	}
	if _, err := s.Pool.Exec(ctx, "INSERT INTO managed_database_public_endpoints(id,database_id,revision,spec,allocation,status) VALUES($1,$2,$3,$4,$5,$6)", endpoint.ID, d.ID, endpoint.Revision, store.JSON(endpoint.Spec), store.JSON(endpoint.Allocation), endpoint.Status); err != nil {
		t.Fatal(err)
	}
	id := store.NewID()
	if _, err := s.Pool.Exec(ctx, "INSERT INTO managed_database_public_endpoint_operations(id,endpoint_id,database_id,revision,identity_id,key_id,idempotency_key,request_hash,kind,review,status,phase) VALUES($1,$2,$3,$4,$5,$6,$7,$8,'publish',$9,'queued','identity')", id, endpoint.ID, d.ID, 1, owner.ID, owner.KeyID, "synthetic-certificate-operation", []byte("synthetic-request"), store.JSON(review)); err != nil {
		t.Fatal(err)
	}
	return &Server{Store: s}, owner, id, &publicEndpointWorkerRuntime{observation: d.Observation}
}

func TestDatabasePublicCertificateBlocksPublicationUntilIssuedAndLoaded(t *testing.T) {
	server, owner, id, base := publicCertificateWorkerFixture(t)
	runtime := &publicCertificateWorkerRuntime{publicEndpointWorkerRuntime: base, certificateErr: errors.New("waiting for cert-manager to issue the public certificate")}
	op := runPublicEndpointWorker(t, server, owner, id, runtime)
	if op.Phase != "identity" || op.Status != "queued" || base.published != 0 || base.backends != 0 || !strings.Contains(op.Message, "waiting for cert-manager") {
		t.Fatal("route advanced before the public certificate was ready", op.Status, op.Phase, op.Message)
	}
	if len(runtime.calls) != 1 || !runtime.calls[0] || runtime.certificates[0] != database.PublicEndpointCertificatePublic {
		t.Fatal("certificate reconcile did not receive the reviewed public request", runtime.calls, runtime.certificates)
	}
	runtime.certificateErr = nil
	for _, phase := range []string{"tls", "publishing", "observing", "configured"} {
		op = runPublicEndpointWorker(t, server, owner, id, runtime)
		if op.Phase != phase {
			t.Fatal("public certificate endpoint did not converge", phase, op.Status, op.Phase, op.Message)
		}
	}
	if op.Status != "succeeded" || base.published != 1 || base.backends != 3 {
		t.Fatal("public certificate endpoint skipped checks", op.Status, base.published, base.backends)
	}
}

func TestDatabasePublicCertificateRequiresRuntimeSupport(t *testing.T) {
	server, owner, id, base := publicCertificateWorkerFixture(t)
	op := runPublicEndpointWorker(t, server, owner, id, base)
	if op.Phase != "identity" || op.Status != "queued" || base.published != 0 || !strings.Contains(op.Message, "unavailable in this runtime") {
		t.Fatal("public certificate request published without certificate support", op.Status, op.Phase, op.Message)
	}
}
